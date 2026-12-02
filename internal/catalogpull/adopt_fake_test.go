package catalogpull

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/data"
)

// adoptFake is a stand-in for ut-cloud's POST /v1/stores/catalog/adoption and
// /adoption/complete (contract cloud-catalog-changes.md 1.4.0) over the same
// rows the fake feed serves: idempotent on (kind, local_id), a hint that names
// a live row links with match "link", a preexisting cloud row of the same SKU
// links with match "sku" (the cloud's values win), refusals by local id, and a
// complete that checks the till's totals against the links it handed out.
type adoptFake struct {
	mu   sync.Mutex
	feed *fakeFeed

	calls         [][]AdoptRow
	completeCalls []map[string]int

	answers map[string]AdoptAnswer // kind|local_id → first answer
	linked  map[string]int         // kind → created+linked answers (the cloud's own links)

	refuse   map[string]string // local_id → refusal code
	existing map[string]string // sku → cloud_id of a cloud item to link to

	// beforeAnswer runs with the call number (1-based) and rows, before the
	// answers are built: a till edit "between read and answer".
	beforeAnswer func(call int, rows []AdoptRow)
	// stop scripts a stop for a call (1-based; complete calls count apart).
	stop         func(call int, complete bool) error
	completeLost bool // the next complete is applied but its answer is lost
	completed    bool
}

func newAdoptFake(feed *fakeFeed) *adoptFake {
	return &adoptFake{feed: feed, answers: map[string]AdoptAnswer{}, linked: map[string]int{},
		refuse: map[string]string{}, existing: map[string]string{}}
}

func (f *adoptFake) latest(kind, id string) *feedRow {
	f.feed.mu.Lock()
	defer f.feed.mu.Unlock()
	for i := len(f.feed.rows) - 1; i >= 0; i-- {
		if f.feed.rows[i].Kind == kind && f.feed.rows[i].CloudID == id {
			r := f.feed.rows[i]
			if r.Deleted {
				return nil
			}
			return &r
		}
	}
	return nil
}

func (f *adoptFake) current(kind, id string) []Row {
	r := f.latest(kind, id)
	if r == nil {
		return []Row{}
	}
	rows := []feedRow{*r}
	if kind == kindItem {
		f.feed.mu.Lock()
		for _, fr := range f.feed.rows {
			if fr.Kind == kindItemBarcode && !fr.Deleted && fr.Data["item_cloud_id"] == id {
				rows = append(rows, fr)
			}
		}
		f.feed.mu.Unlock()
	}
	out := make([]Row, len(rows))
	for i, fr := range rows {
		raw, _ := json.Marshal(fr.Data)
		out[i] = Row{Kind: fr.Kind, CloudID: fr.CloudID, Version: fr.Version, Data: raw}
	}
	return out
}

func (f *adoptFake) nextVersion() int64 {
	f.feed.mu.Lock()
	defer f.feed.mu.Unlock()
	return f.feed.high + 1
}

// create mints a cloud row from an adopted row's data.
func (f *adoptFake) create(r AdoptRow) string {
	id := uuid.NewString()
	var d map[string]any
	switch r.Kind {
	case kindItem:
		d = itemRowData("", 0)
		d["sku"] = ""
	case kindCategory:
		d = catRow(id, 0, "", nil).Data
	default:
		d = map[string]any{"name": "", "rate_basis_points": 0, "takeaway_rate_basis_points": nil, "active": true}
	}
	var codes []string
	for k, raw := range r.Data {
		if k == "barcodes" {
			var list []struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(raw, &list)
			for _, b := range list {
				codes = append(codes, b.Code)
			}
			continue
		}
		var x any
		_ = json.Unmarshal(raw, &x)
		d[k] = x
	}
	v := f.nextVersion()
	f.feed.add(feedRow{Kind: r.Kind, CloudID: id, Version: v, Data: d})
	for i, c := range codes {
		f.feed.add(feedRow{Kind: kindItemBarcode, CloudID: uuid.NewString(), Version: v, Data: map[string]any{
			"barcode": c, "item_cloud_id": id, "variant_cloud_id": nil, "barcode_type": "CODE128", "is_primary": i == 0}})
	}
	return id
}

func (f *adoptFake) Adopt(ctx context.Context, rows []AdoptRow) ([]AdoptAnswer, error) {
	f.mu.Lock()
	call := len(f.calls) + 1
	f.calls = append(f.calls, append([]AdoptRow(nil), rows...))
	stop, before := f.stop, f.beforeAnswer
	f.mu.Unlock()
	if stop != nil {
		if err := stop(call, false); err != nil {
			return nil, err
		}
	}
	if before != nil {
		before(call, rows)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]AdoptAnswer, 0, len(rows))
	for _, r := range rows {
		key := r.Kind + "|" + r.LocalID
		if a, ok := f.answers[key]; ok {
			if a.CloudID != "" {
				a.Current = f.current(r.Kind, a.CloudID)
			}
			out = append(out, a)
			continue
		}
		a := AdoptAnswer{Kind: r.Kind, LocalID: r.LocalID}
		if code, ok := f.refuse[r.LocalID]; ok {
			a.Status, a.Code, a.Current = "refused", code, []Row{}
			f.answers[key] = a
			out = append(out, a)
			continue
		}
		var sku string
		if raw, ok := r.Data["sku"]; ok {
			_ = json.Unmarshal(raw, &sku)
		}
		switch {
		case r.CloudIDHint != "" && f.latest(r.Kind, r.CloudIDHint) != nil:
			a.Status, a.CloudID, a.Match = "linked", r.CloudIDHint, "link"
		case r.Kind == kindItem && f.existing[sku] != "":
			a.Status, a.CloudID, a.Match, a.Conflict = "linked", f.existing[sku], "sku", true
		default:
			a.Status = "created"
			a.CloudID = f.create(r)
		}
		f.linked[r.Kind]++
		f.answers[key] = a
		a.Current = f.current(r.Kind, a.CloudID)
		out = append(out, a)
	}
	return out, nil
}

func (f *adoptFake) Complete(ctx context.Context, totals map[string]int) (CompleteAnswer, error) {
	f.mu.Lock()
	call := len(f.completeCalls) + 1
	f.completeCalls = append(f.completeCalls, totals)
	stop := f.stop
	f.mu.Unlock()
	if stop != nil {
		if err := stop(call, true); err != nil {
			return CompleteAnswer{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for kind, n := range f.linked {
		if totals[kind] < 0 || n < totals[kind] {
			return CompleteAnswer{}, &StopError{Status: 409, Code: "adoption_incomplete"}
		}
	}
	f.completed = true
	if f.completeLost {
		f.completeLost = false
		return CompleteAnswer{}, fmt.Errorf("answer lost")
	}
	return CompleteAnswer{CatalogMaster: "cloud", HighWater: f.feed.high}, nil
}

// kindsSent lists the kinds of one call's rows in order.
func kindsSent(rows []AdoptRow) string {
	var k []string
	for _, r := range rows {
		k = append(k, r.Kind)
	}
	return strings.Join(k, ",")
}

// adoptHarness is a push harness whose till is in adoption mode.
type adoptHarness struct {
	*pushHarness
	fake *adoptFake
}

func newAdoptHarness(t *testing.T) *adoptHarness {
	t.Helper()
	ph := newPushHarness(t)
	ph.exec(`UPDATE settings SET value = 'adopting' WHERE key = 'entitlement.catalog_master'`)
	return &adoptHarness{pushHarness: ph, fake: newAdoptFake(ph.feed)}
}

func (h *adoptHarness) start() {
	h.t.Helper()
	if err := StartAdoption(context.Background(), h.db); err != nil {
		h.t.Fatalf("StartAdoption: %v", err)
	}
}

func (h *adoptHarness) adopt() AdoptResult {
	h.t.Helper()
	res, err := Adopt(context.Background(), h.db, h.fake.Adopt, h.fake.Complete, h.opt)
	if err != nil {
		h.t.Fatalf("Adopt: %v", err)
	}
	return res
}

// addItem inserts a till item with no outbox mark (before the mode is set a
// test may also insert in adoption mode: marks then exist).
func (h *adoptHarness) addItem(n int, name string, price int64, cat string) string {
	h.t.Helper()
	id := fmt.Sprintf("item-%04d", n)
	h.exec(`INSERT INTO items (id, sku, name, base_price, category_id) VALUES (?, ?, ?, ?, NULLIF(?, ''))`, id, fmt.Sprintf("SKU-%04d", n), name, price, cat)
	return id
}

func (h *adoptHarness) addCat(id, name, parent string) {
	h.t.Helper()
	h.exec(`INSERT INTO categories (id, name, parent_id) VALUES (?, ?, NULLIF(?, ''))`, id, name, parent)
}

func (h *adoptHarness) linkOf(kind, local string) (data.CloudLinkState, bool) {
	h.t.Helper()
	st, ok, err := data.NewCloudLinkRepo().StateByLocal(context.Background(), h.db, kind, local)
	if err != nil {
		h.t.Fatal(err)
	}
	return st, ok
}
