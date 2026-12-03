package catalogpull

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7443 (ADR-0162 §6, contract cloud-catalog-changes.md 1.4.0): the
// adoption upload of a main till whose store goes cloud-master.

func fixClock(t *testing.T, at time.Time) *time.Time {
	t.Helper()
	cur := at
	old := adoptNow
	adoptNow = func() time.Time { return cur }
	t.Cleanup(func() { adoptNow = old })
	return &cur
}

func taxCount(h *adoptHarness) int { return h.count(`SELECT COUNT(*) FROM tax_codes`) }

// T2: a missing mode_seen is initialised from the cached mode, never from the
// cursor: a till with a cursor whose cache says till has nothing to hand over.
func TestModeSeen_InitFromCachedMode(t *testing.T) {
	cases := []struct{ cached, want, stored string }{
		{"cloud", ModeCloud, ModeCloud},
		{"till", ModeTill, ModeTill},
		{"adopting", ModeTill, ""}, // not stored: the dispatch starts the adoption
	}
	for _, c := range cases {
		h := newHarness(t)
		h.db.Exec(`INSERT INTO settings (key, value) VALUES (?, '42')`, KeyCursor)
		got, err := ModeSeen(context.Background(), data.NewSettingsRepo(h.db), c.cached)
		if err != nil || got != c.want {
			t.Fatalf("ModeSeen(cached %s) = %q, %v; want %q", c.cached, got, err, c.want)
		}
		if v := h.setting(KeyModeSeen); v != c.stored {
			t.Fatalf("cached %s stored mode_seen %q, want %q", c.cached, v, c.stored)
		}
	}
}

// T3: tax codes, then categories parents first, then items; a chunk never
// mixes kinds or depths (a reference is the cloud_id an EARLIER answer gave);
// items go 100 per call; an item names the cloud_id its category was given.
func TestAdopt_OrderAndChunking(t *testing.T) {
	h := newAdoptHarness(t)
	h.addCat("c-a", "A", "")
	h.addCat("c-b", "B", "c-a")
	h.addCat("c-c", "C", "c-b")
	for n := 1; n <= 480; n++ {
		cat := ""
		if n%2 == 0 {
			cat = "c-c"
		}
		h.addItem(n, fmt.Sprintf("Item %d", n), int64(100+n), cat)
	}
	h.start()
	res := h.adopt()
	if !res.Completed {
		t.Fatalf("result = %+v, want Completed", res)
	}
	var kinds []string
	var itemSizes []int
	for _, call := range h.fake.calls {
		k := kindsSent(call)
		if strings.Contains(strings.ReplaceAll(k, call[0].Kind, ""), ",") && strings.Trim(strings.ReplaceAll(k, call[0].Kind, ""), ",") != "" {
			t.Fatalf("a call mixes kinds: %s", k)
		}
		kinds = append(kinds, call[0].Kind)
		if call[0].Kind == kindItem {
			itemSizes = append(itemSizes, len(call))
		}
	}
	want := strings.Repeat("tax_code,", 1) + "category,category,category," + "item,item,item,item,item"
	if got := strings.Join(kinds, ","); got != want {
		t.Fatalf("call kinds = %s, want %s", got, want)
	}
	if fmt.Sprint(itemSizes) != "[100 100 100 100 80]" {
		t.Fatalf("item chunk sizes = %v, want [100 100 100 100 80]", itemSizes)
	}
	cloudOf := func(kind, local string) string { return h.fake.answers[kind+"|"+local].CloudID }
	for _, call := range h.fake.calls {
		for _, r := range call {
			switch {
			case r.Kind == kindCategory && r.LocalID == "c-b":
				if string(r.Data["parent_cloud_id"]) != `"`+cloudOf(kindCategory, "c-a")+`"` {
					t.Fatalf("c-b parent_cloud_id = %s, want c-a's answered cloud_id", r.Data["parent_cloud_id"])
				}
			case r.Kind == kindItem && r.LocalID == "item-0002":
				if string(r.Data["category_cloud_id"]) != `"`+cloudOf(kindCategory, "c-c")+`"` {
					t.Fatalf("item-0002 category_cloud_id = %s, want c-c's answered cloud_id", r.Data["category_cloud_id"])
				}
			case r.Kind == kindItem && r.LocalID == "item-0001":
				if string(r.Data["category_cloud_id"]) != "null" {
					t.Fatalf("item-0001 category_cloud_id = %s, want null", r.Data["category_cloud_id"])
				}
			}
		}
	}
	tot := h.fake.completeCalls[0]
	if tot["tax_code"] != taxCount(h) || tot["category"] != 3 || tot["item"] != 480 {
		t.Fatalf("complete totals = %v, want tax_code %d, category 3, item 480", tot, taxCount(h))
	}
	if h.setting(KeyModeSeen) != ModeCloud || h.setting("entitlement.catalog_master") != "cloud" || h.cursor() != 0 {
		t.Fatalf("after complete: mode_seen %q cached %q cursor %d, want cloud cloud 0", h.setting(KeyModeSeen), h.setting("entitlement.catalog_master"), h.cursor())
	}
}

// T4: a call's body stays under the cloud's 1 MiB.
func TestAdopt_BodyUnder1MiB(t *testing.T) {
	h := newAdoptHarness(t)
	long := strings.Repeat("x", 20000)
	for n := 1; n <= 100; n++ {
		h.addItem(n, fmt.Sprintf("Item %d", n), 100, "")
		h.exec(`UPDATE items SET description = ? WHERE id = ?`, long, fmt.Sprintf("item-%04d", n))
	}
	h.start()
	h.adopt()
	short := false
	for _, call := range h.fake.calls {
		body, _ := json.Marshal(call)
		if len(body) >= maxAdoptBody {
			t.Fatalf("a call carried %d bytes, want under %d", len(body), maxAdoptBody)
		}
		if call[0].Kind == kindItem && len(call) < 100 {
			short = true
		}
	}
	if !short {
		t.Fatal("no item call was cut short by the body bound")
	}
}

// T5: cloud_id_hint and base go together or not at all.
func TestAdopt_HintAndBaseBothOrNeither(t *testing.T) {
	h := newAdoptHarness(t)
	for n := 1; n <= 3; n++ {
		h.addItem(n, fmt.Sprintf("Item %d", n), 100, "")
	}
	links := data.NewCloudLinkRepo()
	h.start()
	gen, _ := strconv.ParseInt(h.setting(KeyAdoptionGen), 10, 64)
	ctx := context.Background()
	// item 1: kept link of an earlier period; item 3: a link of THIS run.
	_ = links.Upsert(ctx, h.db, data.CloudLink{Entity: kindItem, CloudID: "old-1", LocalID: "item-0001", Version: 4, Gen: gen - 1})
	_ = links.SetBase(ctx, h.db, kindItem, "old-1", `{"name":"Old name","description":"","sku":"SKU-0001","price_minor":90,"category_cloud_id":null,"tax_code_cloud_id":null,"active":true,"barcodes":[]}`)
	h.exec(`UPDATE items SET is_weighed = 1, age_restricted = 1 WHERE id = 'item-0001'`)
	_ = links.Upsert(ctx, h.db, data.CloudLink{Entity: kindItem, CloudID: "new-3", LocalID: "item-0003", Version: 4, Gen: gen})
	_ = links.SetBase(ctx, h.db, kindItem, "new-3", `{"name":"x"}`)
	h.adopt()
	var items []AdoptRow
	for _, call := range h.fake.calls {
		if call[0].Kind == kindItem {
			items = append(items, call...)
		}
	}
	byID := map[string]AdoptRow{}
	for _, r := range items {
		byID[r.LocalID] = r
	}
	r1 := byID["item-0001"]
	if r1.CloudIDHint != "old-1" || len(r1.Base) != len(r1.Data) {
		t.Fatalf("item 1: hint %q, base keys %d, data keys %d; want hint old-1 and base with exactly data's keys", r1.CloudIDHint, len(r1.Base), len(r1.Data))
	}
	for k := range r1.Data {
		if _, ok := r1.Base[k]; !ok {
			t.Fatalf("item 1 base lacks %q", k)
		}
	}
	if string(r1.Base["name"]) != `"Old name"` || string(r1.Base["price_minor"]) != "90" {
		t.Fatalf("item 1 base = %v, want the kept name and price", r1.Base)
	}
	// Contract 1.4.0 A5: a field the kept base lacks is the field's CLOUD
	// DEFAULT, never data's value (item 1 is weighed and age-restricted here).
	if string(r1.Data["is_weighed"]) != "true" || string(r1.Data["age_restricted"]) != "true" {
		t.Fatalf("fixture: data is_weighed %s age_restricted %s, want true true", r1.Data["is_weighed"], r1.Data["age_restricted"])
	}
	for f, want := range map[string]string{"is_weighed": "false", "age_restricted": "false", "net_quantity_value": "null", "net_quantity_unit": "null", "icon": `""`} {
		if got, ok := r1.Base[f]; !ok || string(got) != want {
			t.Fatalf("A5: base[%s] = %s (present %v), want the cloud default %s", f, got, ok, want)
		}
	}
	for _, id := range []string{"item-0002", "item-0003"} {
		if r := byID[id]; r.CloudIDHint != "" || r.Base != nil {
			t.Fatalf("%s sent hint %q base %v, want neither", id, r.CloudIDHint, r.Base)
		}
	}
}

// T6: a crash after a chunk's answers were received but before they commit
// resumes at that chunk; the cloud's idempotency leaves one link per row.
func TestAdopt_ResumeAfterKill(t *testing.T) {
	h := newAdoptHarness(t)
	for n := 1; n <= 250; n++ {
		h.addItem(n, fmt.Sprintf("Item %d", n), 100, "")
	}
	h.start()
	commits := 0
	old := beforeAdoptAnswerCommit
	beforeAdoptAnswerCommit = func() error {
		commits++
		if commits == 3 { // tax codes, items 1-100, then items 101-200 dies
			return fmt.Errorf("killed")
		}
		return nil
	}
	t.Cleanup(func() { beforeAdoptAnswerCommit = old })
	if _, err := Adopt(context.Background(), h.db, h.fake.Adopt, h.fake.Complete, h.opt); err == nil {
		t.Fatal("Adopt survived the kill")
	}
	beforeAdoptAnswerCommit = old
	if got := h.setting(KeyAdoptionScan); got != "item:item-0100" {
		t.Fatalf("checkpoint after the kill = %q, want item:item-0100", got)
	}
	res := h.adopt()
	if !res.Completed {
		t.Fatalf("resume = %+v", res)
	}
	sent := map[string]int{}
	for _, call := range h.fake.calls {
		for _, r := range call {
			sent[r.LocalID]++
		}
	}
	if sent["item-0001"] != 1 || sent["item-0150"] != 2 || sent["item-0250"] != 1 {
		t.Fatalf("sends item-0001/0150/0250 = %d/%d/%d, want 1/2/1 (only the killed chunk again)", sent["item-0001"], sent["item-0150"], sent["item-0250"])
	}
	if n := h.fake.linked[kindItem]; n != 250 {
		t.Fatalf("the cloud holds %d item links, want 250", n)
	}
	if n := h.count(`SELECT COUNT(*) FROM cloud_links WHERE entity = 'item'`); n != 250 {
		t.Fatalf("local item links = %d, want 250", n)
	}
}

// T7: an edit made at any moment of the adoption survives and uploads once.
func TestAdopt_EditDuringAdoption(t *testing.T) {
	h := newAdoptHarness(t)
	ids := map[string]string{}
	for i, k := range []string{"a", "b", "c", "d"} {
		ids[k] = h.addItem(i+1, "Item "+k, 100, "")
	}
	edit := func(k string, price int64) {
		h.saveItem(data.ItemPatch{ID: ids[k], PriceMinor: ptrTo(price)})
	}
	edit("a", 111) // before the read
	h.start()
	h.fake.beforeAnswer = func(call int, rows []AdoptRow) {
		if rows[0].Kind == kindItem {
			edit("b", 222) // between read and answer
			h.fake.beforeAnswer = nil
		}
	}
	h.fake.stop = func(call int, complete bool) error {
		if complete {
			edit("c", 333) // after its answer, before complete
			h.fake.stop = nil
		}
		return nil
	}
	if res := h.adopt(); !res.Completed {
		t.Fatalf("adopt = %+v", res)
	}
	edit("d", 444) // after complete, before the upload
	prices := map[string]int64{"a": 111, "b": 222, "c": 333, "d": 444}
	check := func(step string) {
		for k, want := range prices {
			if got, _ := h.item(ids[k]); got.Price != want {
				t.Fatalf("%s: item %s local price = %d, want %d", step, k, got.Price, want)
			}
		}
	}
	check("after complete")
	p, _ := h.tick()
	check("after push and pull")
	if p.Conflicts != 0 {
		t.Fatalf("push = %+v, want no conflicts", p)
	}
	perItem := map[string]int{}
	for _, ch := range h.sentChanges() {
		perItem[ch.CloudID]++
	}
	for k, want := range map[string]int{"a": 0, "b": 1, "c": 1, "d": 1} {
		cid := h.fake.answers[kindItem+"|"+ids[k]].CloudID
		if perItem[cid] != want {
			t.Fatalf("item %s: %d updates uploaded, want %d", k, perItem[cid], want)
		}
		if got := h.cloudRow(kindItem, cid); num(got.Data["price_minor"]) != prices[k] {
			t.Fatalf("item %s: cloud price = %v, want %d", k, got.Data["price_minor"], prices[k])
		}
	}
	if h.marks() != 0 {
		t.Fatalf("%d marks left", h.marks())
	}
}

// T8: a matched row is linked and the cloud's values win.
func TestAdopt_LinkedCloudWins(t *testing.T) {
	h := newAdoptHarness(t)
	h.addItem(1, "Coke", 150, "")
	row := itemFeedRow(1, 1, "Cola", 175)
	row.Data["sku"] = "SKU-0001"
	h.feed.add(row)
	h.fake.existing["SKU-0001"] = row.CloudID
	h.start()
	if res := h.adopt(); !res.Completed || res.Linked != 1 {
		t.Fatalf("adopt = %+v, want one linked item", res)
	}
	if it, _ := h.item("item-0001"); it.Name != "Cola" || it.Price != 175 {
		t.Fatalf("local item = %+v, want the cloud's Cola 175", it)
	}
	st, ok := h.linkOf(kindItem, "item-0001")
	if !ok || st.CloudID != row.CloudID || string(parseBase(st.Base)["name"]) != `"Cola"` {
		t.Fatalf("link = %+v %v, want the cloud's row with base name Cola", st, ok)
	}
	if p := h.push(); p.Sent != 0 || h.marks() != 0 {
		t.Fatalf("push sent %d with %d marks, want nothing to upload", p.Sent, h.marks())
	}
}

// T9: a refused row stays local and unlinked, is counted, and is left out of
// the totals.
func TestAdopt_Refused(t *testing.T) {
	h := newAdoptHarness(t)
	for n := 1; n <= 5; n++ {
		h.addItem(n, fmt.Sprintf("Item %d", n), 100, "")
	}
	h.fake.refuse["item-0002"], h.fake.refuse["item-0004"] = "sku_taken", "sku_taken"
	h.start()
	if res := h.adopt(); !res.Completed || res.Refused != 2 {
		t.Fatalf("adopt = %+v, want 2 refused", res)
	}
	if h.setting(KeyAdoptionRefused) != "2" || h.setting(KeyAdoptionRefusedAt) == "" {
		t.Fatalf("refused = %q at %q", h.setting(KeyAdoptionRefused), h.setting(KeyAdoptionRefusedAt))
	}
	if _, ok := h.linkOf(kindItem, "item-0002"); ok {
		t.Fatal("a refused row has a link")
	}
	if it, ok := h.item("item-0002"); !ok || it.Name != "Item 2" {
		t.Fatalf("refused row changed: %+v %v", it, ok)
	}
	if got := h.fake.completeCalls[0]["item"]; got != 3 {
		t.Fatalf("complete item total = %d, want 3", got)
	}
}

// T10: what each stop answer does.
func TestAdopt_Stops(t *testing.T) {
	type tc struct {
		name, code          string
		status              int
		wait                string
		retryAfter          bool
		abort, unchangedAll bool
	}
	cases := []tc{
		{name: "404", status: 404, code: "not_found", wait: "not_found", retryAfter: true},
		{name: "503", status: 503, code: "adoption_unavailable", wait: "adoption_unavailable"},
		{name: "not main till", status: 403, code: "not_main_till", wait: "not_main_till", retryAfter: true},
		{name: "other device", status: 409, code: "adoption_other_device", wait: "adoption_other_device", retryAfter: true},
		{name: "till master", status: 409, code: "catalog_master_till", abort: true},
		{name: "not adopting", status: 409, code: "catalog_not_adopting", unchangedAll: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			now := fixClock(t, time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC))
			h := newAdoptHarness(t)
			h.addItem(1, "Item", 100, "")
			h.start()
			h.exec(`INSERT OR IGNORE INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','item-0001','2030-01-01T00:00:00Z')`)
			h.fake.stop = func(call int, complete bool) error { return &StopError{Status: c.status, Code: c.code} }
			res, err := Adopt(context.Background(), h.db, h.fake.Adopt, h.fake.Complete, h.opt)
			if err != nil || res.Stopped != c.code || res.StopStatus != c.status {
				t.Fatalf("Adopt = %+v, %v; want stop %d %s", res, err, c.status, c.code)
			}
			switch {
			case c.abort:
				// A8: the caller (cloudsync) runs AbortAdoption with the feed;
				// Adopt itself keeps the state so the final pull still has it.
				if h.marks() != 1 || h.setting(KeyModeSeen) != ModeAdopting {
					t.Fatalf("till master: marks %d mode_seen %q, want 1 adopting until AbortAdoption", h.marks(), h.setting(KeyModeSeen))
				}
				return
			case c.unchangedAll:
				if h.setting(KeyModeSeen) != ModeAdopting || h.setting(KeyAdoptionWait) != "" || h.marks() != 1 {
					t.Fatalf("not adopting: state changed (mode_seen %q wait %q marks %d)", h.setting(KeyModeSeen), h.setting(KeyAdoptionWait), h.marks())
				}
				return
			}
			if h.setting(KeyAdoptionWait) != c.wait || h.marks() != 1 {
				t.Fatalf("wait = %q marks %d, want %q 1", h.setting(KeyAdoptionWait), h.marks(), c.wait)
			}
			h.fake.stop = nil
			if !c.retryAfter {
				if r := h.adopt(); r.Calls == 0 {
					t.Fatal("503: the next tick must try again at once")
				}
				return
			}
			before := len(h.fake.calls)
			h.adopt()
			if len(h.fake.calls) != before {
				t.Fatalf("a call went out %s inside the hour", c.name)
			}
			*now = now.Add(time.Hour + time.Minute)
			if r := h.adopt(); !r.Completed || len(h.fake.calls) == before {
				t.Fatalf("after the hour: %+v, want it to go on and complete", r)
			}
		})
	}
}

// T11: complete's 409 adoption_incomplete restarts the scan under a new
// generation; the second pass completes with the right totals.
func TestComplete_IncompleteRestarts(t *testing.T) {
	h := newAdoptHarness(t)
	h.addCat("c-a", "A", "")
	h.addItem(1, "Item", 100, "c-a")
	h.start()
	gen0, _ := strconv.ParseInt(h.setting(KeyAdoptionGen), 10, 64)
	once := true
	h.fake.stop = func(call int, complete bool) error {
		if complete && once {
			once = false
			return &StopError{Status: 409, Code: "adoption_incomplete"}
		}
		return nil
	}
	res := h.adopt()
	if res.Completed || res.Stopped != "adoption_incomplete" {
		t.Fatalf("first pass = %+v, want the restart", res)
	}
	if gen1, _ := strconv.ParseInt(h.setting(KeyAdoptionGen), 10, 64); gen1 != gen0+1 || h.setting(KeyAdoptionScan) != "" || h.setting(KeyAdoptionDone) != "0" || h.setting(KeyModeSeen) != ModeAdopting {
		t.Fatalf("restart: gen %s scan %q done %s mode_seen %s; want gen %d, empty scan, 0 done, adopting", h.setting(KeyAdoptionGen), h.setting(KeyAdoptionScan), h.setting(KeyAdoptionDone), h.setting(KeyModeSeen), gen0+1)
	}
	callsBefore := len(h.fake.calls)
	res = h.adopt()
	if !res.Completed || len(h.fake.calls) != callsBefore*2 {
		t.Fatalf("second pass = %+v with %d calls, want a full resend and Completed", res, len(h.fake.calls)-callsBefore)
	}
	want := map[string]int{"tax_code": taxCount(h), "category": 1, "item": 1}
	if got := h.fake.completeCalls[1]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("second complete totals = %v, want %v", got, want)
	}
	if h.setting(KeyModeSeen) != ModeCloud || h.setting("entitlement.catalog_master") != "cloud" {
		t.Fatal("not cloud after the second complete")
	}
}

// T12: a kept link to a dead cloud row never survives an answer, so a later
// resync cannot prune (and delete) the till's row.
func TestAdopt_StaleLinkNoDataLoss(t *testing.T) {
	h := newAdoptHarness(t)
	h.addItem(1, "One", 100, "")
	h.addItem(2, "Two", 100, "")
	links := data.NewCloudLinkRepo()
	ctx := context.Background()
	for _, p := range [][2]string{{"dead-x", "item-0001"}, {"dead-z", "item-0002"}} {
		_ = links.Upsert(ctx, h.db, data.CloudLink{Entity: kindItem, CloudID: p[0], LocalID: p[1], Version: 3, Gen: 0})
		_ = links.SetBase(ctx, h.db, kindItem, p[0], `{"name":"old"}`)
	}
	h.fake.refuse["item-0002"] = "sku_taken"
	h.start()
	h.adopt()
	var cloudIDs []string
	rows, _ := h.db.Query(`SELECT cloud_id FROM cloud_links WHERE entity = 'item' AND local_id = 'item-0001'`)
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		cloudIDs = append(cloudIDs, id)
	}
	rows.Close()
	if len(cloudIDs) != 1 || cloudIDs[0] != h.fake.answers[kindItem+"|item-0001"].CloudID {
		t.Fatalf("item 1 links = %v, want only the answered cloud_id", cloudIDs)
	}
	if _, ok := h.linkOf(kindItem, "item-0002"); ok {
		t.Fatal("the refused item kept a link")
	}
	// A 410 resync whose full pull returns neither dead id.
	h.mustRun()
	h.feed.goneOnce = true
	h.mustRun()
	for _, id := range []string{"item-0001", "item-0002"} {
		if _, ok := h.item(id); !ok {
			t.Fatalf("%s was removed by the resync prune", id)
		}
	}
}

// T17: a re-upgrade sends the kept links as hints; no duplicate row appears;
// a hint the cloud no longer knows ends in one fresh link per row.
func TestReupgrade_KeptLinksAsHints(t *testing.T) {
	h := newAdoptHarness(t)
	for n := 1; n <= 3; n++ {
		h.addItem(n, fmt.Sprintf("Item %d", n), 100, "")
	}
	h.start()
	h.adopt()
	first := map[string]string{}
	for k, a := range h.fake.answers {
		first[k] = a.CloudID
	}
	// Handover, then the store re-upgrades.
	hand := func() {
		fetch := func(ctx context.Context, since int64, limit int) (Page, error) {
			return Page{}, &StopError{Status: 409, Code: "catalog_master_till"}
		}
		if _, err := Handover(context.Background(), h.db, fetch, h.opt); err != nil {
			t.Fatal(err)
		}
		h.exec(`UPDATE settings SET value = 'adopting' WHERE key = 'entitlement.catalog_master'`)
	}
	hand()
	items := h.count(`SELECT COUNT(*) FROM items`)
	h.fake = newAdoptFake(h.feed)
	h.start()
	h.adopt()
	for _, call := range h.fake.calls {
		for _, r := range call {
			if r.Kind != kindItem {
				continue
			}
			if r.CloudIDHint != first["item|"+r.LocalID] || len(r.Base) == 0 {
				t.Fatalf("%s: hint %q base %d keys, want the kept cloud_id %q and a base", r.LocalID, r.CloudIDHint, len(r.Base), first["item|"+r.LocalID])
			}
		}
	}
	if h.count(`SELECT COUNT(*) FROM items`) != items {
		t.Fatal("the re-upgrade changed the till's item count")
	}
	for k, a := range h.fake.answers {
		if a.Status != "linked" || a.Match != "link" || a.CloudID != first[k] {
			t.Fatalf("%s: answer %+v, want linked by hint to %s", k, a, first[k])
		}
	}
	// After the window: the hints name nothing; the cloud creates new rows.
	hand()
	for _, id := range first {
		h.feed.drop(id)
	}
	h.fake = newAdoptFake(h.feed)
	h.start()
	h.adopt()
	for k, a := range h.fake.answers {
		if !strings.HasPrefix(k, "item|") {
			continue
		}
		var ids []string
		rows, _ := h.db.Query(`SELECT cloud_id FROM cloud_links WHERE entity = 'item' AND local_id = ?`, strings.TrimPrefix(k, "item|"))
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			ids = append(ids, id)
		}
		rows.Close()
		sort.Strings(ids)
		if a.Status != "created" || len(ids) != 1 || ids[0] != a.CloudID {
			t.Fatalf("%s: answer %+v links %v, want created with exactly its new link", k, a, ids)
		}
	}
}

// T19: adopting, then the store is till again mid-scan, then adopting again.
func TestAdopt_FlapAdoptingTillAdopting(t *testing.T) {
	h := newAdoptHarness(t)
	for n := 1; n <= 250; n++ {
		h.addItem(n, fmt.Sprintf("Item %d", n), 100, "")
	}
	h.start()
	gen0, _ := strconv.ParseInt(h.setting(KeyAdoptionGen), 10, 64)
	old := maxAdoptCallsPerRun
	maxAdoptCallsPerRun = 2
	h.adopt()
	maxAdoptCallsPerRun = old
	if h.setting(KeyAdoptionScan) == "" {
		t.Fatal("the capped run made no progress")
	}
	h.exec(`UPDATE settings SET value = 'till' WHERE key = 'entitlement.catalog_master'`)
	h.exec(`INSERT OR IGNORE INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','item-0001','2030-01-01T00:00:00Z')`)
	if _, err := AbortAdoption(context.Background(), h.db, func(ctx context.Context, since int64, limit int) (Page, error) {
		return Page{}, &StopError{Status: 409, Code: "catalog_master_till"}
	}, h.opt); err != nil {
		t.Fatal(err)
	}
	if h.marks() != 0 || h.setting(KeyModeSeen) != ModeTill || h.setting(KeyHandoverAt) != "" || h.setting(KeyAdoptionScan) != "" {
		t.Fatalf("abort: marks %d mode_seen %q handover_at %q scan %q", h.marks(), h.setting(KeyModeSeen), h.setting(KeyHandoverAt), h.setting(KeyAdoptionScan))
	}
	h.exec(`UPDATE settings SET value = 'adopting' WHERE key = 'entitlement.catalog_master'`)
	h.start()
	if gen1, _ := strconv.ParseInt(h.setting(KeyAdoptionGen), 10, 64); gen1 != gen0+1 || h.setting(KeyAdoptionScan) != "" {
		t.Fatalf("second adoption: gen %s scan %q, want gen %d and a scan from the first row", h.setting(KeyAdoptionGen), h.setting(KeyAdoptionScan), gen0+1)
	}
}

// UX 7444 §2: a new adoption clears the handover notice; a handover clears
// the refused notice.
func TestAdoption_StampsClearedOnReentry(t *testing.T) {
	h := newAdoptHarness(t)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, '2030-01-01T00:00:00Z'), (?, '2030-01-01T00:00:00Z')`, KeyHandoverAt, KeyHandoverDismissed)
	h.start()
	if h.setting(KeyHandoverAt) != "" || h.setting(KeyHandoverDismissed) != "" {
		t.Fatalf("StartAdoption left handover stamps %q %q", h.setting(KeyHandoverAt), h.setting(KeyHandoverDismissed))
	}
	h.exec(`UPDATE settings SET value = 'cloud' WHERE key = 'entitlement.catalog_master'`)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, KeyModeSeen, ModeCloud)
	for _, k := range []string{KeyAdoptionRefused, KeyAdoptionRefusedAt, KeyAdoptionRefusedDismissed} {
		h.exec(`INSERT INTO settings (key, value) VALUES (?, '2') ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k)
	}
	fetch := func(ctx context.Context, since int64, limit int) (Page, error) {
		return Page{}, &StopError{Status: 409, Code: "catalog_master_till"}
	}
	if _, err := Handover(context.Background(), h.db, fetch, h.opt); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{KeyAdoptionRefused, KeyAdoptionRefusedAt, KeyAdoptionRefusedDismissed} {
		if h.setting(k) != "" {
			t.Fatalf("handover left %s = %q", k, h.setting(k))
		}
	}
	if h.setting(KeyHandoverAt) == "" {
		t.Fatal("handover from cloud did not stamp handover_at")
	}
}

// T23: every new key is per-till, never LAN-synced.
func TestAdoptionKeys_PerTill(t *testing.T) {
	for _, k := range []string{KeyModeSeen, KeyAdoptionGen, KeyAdoptionScan, KeyAdoptionTotal, KeyAdoptionDone, KeyAdoptionRefused,
		KeyAdoptionRefusedAt, KeyAdoptionRefusedDismissed, KeyAdoptionWait, KeyAdoptionRetryAt, KeyHandoverAt, KeyHandoverDismissed} {
		ok := false
		for _, p := range data.PerTillSettingPrefixes {
			ok = ok || strings.HasPrefix(k, p)
		}
		if !ok {
			t.Fatalf("%s is not under a per-till prefix", k)
		}
	}
}

// Contract 1.4.0 A5: a kept base that lacks a field of the frozen 1.0.0 list
// is not usable: the row is sent with neither hint nor base.
func TestAdopt_BaseMissingFrozenFieldIsUnusable(t *testing.T) {
	h := newAdoptHarness(t)
	h.addItem(1, "Item 1", 100, "")
	h.start()
	gen, _ := strconv.ParseInt(h.setting(KeyAdoptionGen), 10, 64)
	ctx := context.Background()
	links := data.NewCloudLinkRepo()
	_ = links.Upsert(ctx, h.db, data.CloudLink{Entity: kindItem, CloudID: "old-1", LocalID: "item-0001", Version: 4, Gen: gen - 1})
	_ = links.SetBase(ctx, h.db, kindItem, "old-1", `{"name":"Old name","price_minor":90}`)
	h.adopt()
	for _, call := range h.fake.calls {
		for _, r := range call {
			if r.LocalID == "item-0001" && (r.CloudIDHint != "" || r.Base != nil) {
				t.Fatalf("A5: sent hint %q base %v for a base missing frozen fields, want neither", r.CloudIDHint, r.Base)
			}
		}
	}
}

// Category-null point (contract 1.4.0, arch-contract-1.4.0 extra finding): an
// item whose category was refused is sent with category_cloud_id null; the
// cloud's current row says null too, and that must not wipe the local
// category the cloud never heard of.
func TestAdopt_RefusedCategoryKeepsLocalReference(t *testing.T) {
	h := newAdoptHarness(t)
	h.addCat("cat-1", "Drinks", "")
	h.addItem(1, "Latte", 250, "cat-1")
	h.fake.refuse["cat-1"] = "invalid_request"
	h.start()
	if res := h.adopt(); !res.Completed || res.Refused != 1 {
		t.Fatalf("adopt = %+v, want complete with the category refused", res)
	}
	if it, ok := h.item("item-0001"); !ok || it.Category != "cat-1" {
		t.Fatalf("local category = %q (exists %v), want cat-1 kept", it.Category, ok)
	}
	if _, ok := h.linkOf(kindItem, "item-0001"); !ok {
		t.Fatal("the item has no link")
	}
}

// Contract 1.4.0 A8: a 409 catalog_master_till during adoption clears the
// outbox and runs the feed's final pull until the feed answers
// catalog_master_till; the my. edit the cloud made meanwhile arrives; no
// notice (the till never cached cloud).
func TestAbortAdoption_FinalPullThenTill(t *testing.T) {
	h := newPushHarness(t)
	b := h.seedPulled(2, "Mocha", 300)
	h.exec(`UPDATE settings SET value = 'till' WHERE key = 'entitlement.catalog_master'`)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyModeSeen, ModeAdopting)
	h.exec(`INSERT INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','x','2030-01-01T00:00:00Z')`)
	h.myEdit("item", b, map[string]any{"name": "Mocha Large"})
	fetch, calls := stopAfter(h.harness, 2)
	res, err := AbortAdoption(context.Background(), h.db, fetch, h.opt)
	if err != nil || !res.Finished {
		t.Fatalf("AbortAdoption = %+v, %v; want Finished", res, err)
	}
	if it, _ := h.item(b); it.Name != "Mocha Large" || *calls < 2 {
		t.Fatalf("final pull: name %q after %d feed calls, want the cloud's edit", it.Name, *calls)
	}
	if h.marks() != 0 || h.setting(KeyModeSeen) != ModeTill || h.setting(KeyHandoverAt) != "" {
		t.Fatalf("marks %d mode_seen %q handover_at %q, want 0 till no notice", h.marks(), h.setting(KeyModeSeen), h.setting(KeyHandoverAt))
	}
}

// A8, the cloud never mastered: the feed answers 409 at once, nothing applied.
func TestAbortAdoption_FeedAnswers409AtOnce(t *testing.T) {
	h := newAdoptHarness(t)
	h.start()
	h.exec(`INSERT OR IGNORE INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','x','2030-01-01T00:00:00Z')`)
	fetch, calls := stopAfter(h.harness, 0)
	res, err := AbortAdoption(context.Background(), h.db, fetch, h.opt)
	if err != nil || !res.Finished || *calls != 1 || h.marks() != 0 || h.setting(KeyModeSeen) != ModeTill || h.setting(KeyAdoptionScan) != "" {
		t.Fatalf("res %+v err %v calls %d marks %d mode_seen %q scan %q", res, err, *calls, h.marks(), h.setting(KeyModeSeen), h.setting(KeyAdoptionScan))
	}
}

// A8: a feed failure keeps the state so the next tick pulls again: mode_seen
// stays adopting and the pending marks stay too (they are dropped only with
// the 409 that finishes, as in the plain handover; Reviewer F3).
func TestAbortAdoption_FeedFailureRetries(t *testing.T) {
	h := newAdoptHarness(t)
	h.start()
	h.exec(`INSERT OR IGNORE INTO cloud_outbox (entity, local_id, created_at) VALUES ('item','x','2030-01-01T00:00:00Z')`)
	h.feed.status, h.feed.code = 503, "catalog_unavailable"
	res, err := AbortAdoption(context.Background(), h.db, h.fetch, h.opt)
	if res.Finished || err == nil || h.setting(KeyModeSeen) != ModeAdopting {
		t.Fatalf("res %+v err %v mode_seen %q, want not finished, error, adopting", res, err, h.setting(KeyModeSeen))
	}
	if h.marks() != 1 {
		t.Fatalf("marks %d after the failed final pull, want 1 (kept until the handover finishes)", h.marks())
	}
}

// A8 + ADR-0162 §6 (Reviewer F3): the handover rule keeps a pending till edit
// "applied locally" through the final pull. A till whose complete answer was
// lost (the cloud mastered the store) and whose plan then lapsed edits a
// price; my. changed the same price meanwhile. The final pull must not
// replace the till's edit, exactly as the plain handover (T14) does not; the
// outbox is dropped only once the feed says catalog_master_till.
func TestAbortAdoption_PendingEditSurvivesFinalPull(t *testing.T) {
	h := newPushHarness(t)
	a := h.seedPulled(1, "Latte", 250)
	h.exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, KeyModeSeen, ModeAdopting)
	h.saveItem(data.ItemPatch{ID: a, PriceMinor: ptrTo(int64(280))}) // till edit, never uploaded
	if h.marks() == 0 {
		t.Fatalf("setup: the till edit wrote no outbox mark")
	}
	h.myEdit("item", a, map[string]any{"price_minor": 300}) // my. edit the till never pulled
	h.exec(`UPDATE settings SET value = 'till' WHERE key = 'entitlement.catalog_master'`)
	fetch, _ := stopAfter(h.harness, 2)
	res, err := AbortAdoption(context.Background(), h.db, fetch, h.opt)
	if err != nil || !res.Finished {
		t.Fatalf("AbortAdoption = %+v, %v; want Finished", res, err)
	}
	if it, _ := h.item(a); it.Price != 280 {
		t.Fatalf("price %d after the final pull, want the till's pending 280 (ADR-0162 §6: pending changes stay applied locally)", it.Price)
	}
	if h.marks() != 0 || h.setting(KeyModeSeen) != ModeTill || len(h.sentChanges()) != 0 {
		t.Fatalf("marks %d mode_seen %q uploads %d, want 0 till 0", h.marks(), h.setting(KeyModeSeen), len(h.sentChanges()))
	}
}

// Contract 1.4.0 "Body": a reference is the cloud_id an EARLIER answer of
// this upload gave, or null; a link kept from an earlier cloud period is never
// sent as one (Reviewer, 2026-12-01: disabling base.go's refGen guard went
// unnoticed). A category below the scan's depth bound is never answered, so
// only its kept link could name it: the item must go out with null and keep
// its local category.
func TestAdopt_ReferenceNeverAKeptLink(t *testing.T) {
	h := newAdoptHarness(t)
	parent := ""
	for d := 0; d <= 9; d++ { // c-0 .. c-9: c-9 sits at depth 9, past the bound of 8
		id := fmt.Sprintf("c-%d", d)
		h.addCat(id, id, parent)
		parent = id
	}
	h.addItem(1, "Deep", 100, "c-9")
	links := data.NewCloudLinkRepo()
	if err := links.Upsert(context.Background(), h.db, data.CloudLink{Entity: kindCategory, CloudID: "0b6f1d4e-0000-4000-8000-00000000c9c9", LocalID: "c-9", Version: 3, Gen: 0}); err != nil {
		t.Fatal(err)
	}
	h.start()
	h.adopt()
	var sent json.RawMessage
	for _, call := range h.fake.calls {
		for _, r := range call {
			if r.Kind == kindItem && r.LocalID == "item-0001" {
				sent = r.Data["category_cloud_id"]
			}
		}
	}
	if string(sent) != "null" {
		t.Fatalf("item sent with category_cloud_id %s, want null (a kept link is never a reference)", sent)
	}
	var cat string
	_ = h.db.QueryRow(`SELECT COALESCE(category_id, '') FROM items WHERE id = 'item-0001'`).Scan(&cat)
	if cat != "c-9" {
		t.Fatalf("local category %q after the answer, want c-9 kept", cat)
	}
}
