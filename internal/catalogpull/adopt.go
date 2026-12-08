package catalogpull

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
)

// The adoption upload (ADR-0162 §6 and its 2026-11-30 amendment, ut-docs#7443;
// contract cloud-catalog-changes.md 1.4.0). When the store's catalogue goes
// cloud-master the main till sends its own tax codes, categories (parents
// first) and items, carrying its local ids; the cloud links each to a cloud
// row or creates one, and the till stores the link. Then it says complete,
// uploads the outbox written meanwhile and pulls the feed from 0.
//
//   - The scan is a checkpointed keyset walk (adoption_scan): tax codes,
//     categories by depth, items. A chunk is at most MaxAdoptRowsPerCall rows
//     and maxAdoptBody bytes and never mixes kinds or depths, because a
//     reference in a row is the cloud_id an EARLIER answer gave: a child is
//     only sent once its parent's answer is stored. The checkpoint moves with
//     the answers, in one transaction; a crash re-sends the chunk, which the
//     cloud answers idempotently.
//   - An answer is applied in one write transaction under outbox.Suppress:
//     the link (every other link of the local row dropped, so a dead hint
//     never lingers), the base the row was sent with, then the cloud's
//     current rows through the ordinary field-wise applier. A field edited
//     since the row was read differs from the sent base and carries an
//     outbox mark, so it is kept; the base then becomes the cloud's current
//     row for every field, so the kept edit uploads after complete as an
//     ordinary change against it.
//   - Nothing here is on the sale path: the caller is the cloudsync tick, and
//     every transaction is at most one chunk.
//   - A stop (404, 503, 403 not_main_till, 409 …) keeps the links, the outbox
//     and the checkpoint; see adoptStop for what each does.

// Settings keys of the adoption and handover state; "cloudsync." is a
// per-till family (data.PerTillSettingPrefixes), never LAN-synced. "" is
// unset.
const (
	// KeyModeSeen is the last catalogue mode this till finished a step for
	// (till | adopting | cloud); it moves only on a completed step.
	KeyModeSeen = "cloudsync.catalog.mode_seen"
	// KeyAdoptionGen is the link generation every link of this adoption run
	// carries.
	KeyAdoptionGen = "cloudsync.catalog.adoption_gen"
	// KeyAdoptionScan is the checkpoint: "", "tax_code:<id>",
	// "category:<depth>:<id>", "item:<id>" or "done".
	KeyAdoptionScan = "cloudsync.catalog.adoption_scan"
	// KeyAdoptionTotal / KeyAdoptionDone are the rows counted at the start and
	// the rows with a final answer this run (the status chip's progress).
	KeyAdoptionTotal = "cloudsync.catalog.adoption_total"
	KeyAdoptionDone  = "cloudsync.catalog.adoption_done"
	// KeyAdoptionRefused / KeyAdoptionRefusedAt are the rows the cloud refused
	// this run and when the last was; KeyAdoptionRefusedDismissed is the stamp
	// the operator hid.
	KeyAdoptionRefused          = "cloudsync.catalog.adoption_refused"
	KeyAdoptionRefusedAt        = "cloudsync.catalog.adoption_refused_at"
	KeyAdoptionRefusedDismissed = "cloudsync.catalog.adoption_refused_dismissed"
	// KeyAdoptionWait is the last stop code that makes the till wait ("" =
	// none); KeyAdoptionRetryAt is the UTC RFC3339 before which no adoption
	// call goes out.
	KeyAdoptionWait    = "cloudsync.catalog.adoption_wait"
	KeyAdoptionRetryAt = "cloudsync.catalog.adoption_retry_at"
	// KeyHandoverAt is the UTC RFC3339 time a handover finished;
	// KeyHandoverDismissed the stamp the operator hid.
	KeyHandoverAt        = "cloudsync.catalog.handover_at"
	KeyHandoverDismissed = "cloudsync.catalog.handover_dismissed"
)

// The catalogue modes this till has finished a step for.
const (
	ModeTill     = "till"
	ModeAdopting = "adopting"
	ModeCloud    = "cloud"
)

// MaxAdoptRowsPerCall is the most rows one adoption call carries (contract).
const MaxAdoptRowsPerCall = 100

// maxAdoptBody keeps a call under the cloud's 1 MiB body bound.
const maxAdoptBody = 900 << 10

// scanDone is adoption_scan once every row has a final answer.
const scanDone = "done"

var (
	// maxAdoptCallsPerRun bounds one Adopt (a var for tests); the rest
	// continues on the next tick.
	maxAdoptCallsPerRun = 250
	// adoptNow is the clock (tests).
	adoptNow = func() time.Time { return time.Now().UTC() }
	// adoptWaitBackoff is how long a "not now" answer keeps the till quiet.
	adoptWaitBackoff = time.Hour
	// beforeAdoptAnswerCommit, when set (tests only), runs just before an
	// answer transaction commits; an error aborts it as a crash would.
	beforeAdoptAnswerCommit func() error
)

// AdoptRow is one row of an adoption call (contract "Body"). CloudIDHint and
// Base go together or not at all.
type AdoptRow struct {
	Kind        string                     `json:"kind"`
	LocalID     string                     `json:"local_id"`
	CloudIDHint string                     `json:"cloud_id_hint,omitempty"`
	Base        map[string]json.RawMessage `json:"base,omitempty"`
	Data        map[string]json.RawMessage `json:"data"`
}

// AdoptAnswer is the cloud's answer to one row (contract "Response").
type AdoptAnswer struct {
	Kind     string `json:"kind"`
	LocalID  string `json:"local_id"`
	Status   string `json:"status"`
	CloudID  string `json:"cloud_id"`
	Match    string `json:"match"`
	Code     string `json:"code"`
	Conflict bool   `json:"conflict"`
	Current  []Row  `json:"current"`
}

// CompleteAnswer is the cloud's answer to complete.
type CompleteAnswer struct {
	CatalogMaster string `json:"catalog_master"`
	HighWater     int64  `json:"high_water"`
}

// AdoptPoster uploads one call's rows; CompletePoster says the scan is done.
type (
	AdoptPoster    func(ctx context.Context, rows []AdoptRow) ([]AdoptAnswer, error)
	CompletePoster func(ctx context.Context, totals map[string]int) (CompleteAnswer, error)
)

// Adopt answer statuses.
const (
	adoptCreated = "created"
	adoptLinked  = "linked"
	adoptRefused = "refused"
)

// AdoptResult reports one Adopt.
type AdoptResult struct {
	Calls, Sent, Created, Linked, Refused, Retried int
	// Completed is true when complete was accepted: the caller then uploads
	// the outbox and pulls from 0. Changed: an answer changed the catalogue.
	Completed, Changed bool
	// Stopped / StopStatus: the answer that stopped the run (see adoptStop).
	Stopped    string
	StopStatus int
}

// adoptRunKeys are cleared when a run ends or restarts.
var adoptRunKeys = []string{KeyAdoptionScan, KeyAdoptionTotal, KeyAdoptionDone, KeyAdoptionWait, KeyAdoptionRetryAt}

// refusedKeys are the "not copied" notice's keys.
var refusedKeys = []string{KeyAdoptionRefused, KeyAdoptionRefusedAt, KeyAdoptionRefusedDismissed}

// ModeSeen returns the mode this till last finished a step for. A missing
// value is initialised from the cached mode, not from the cursor: a till
// whose cache says till has nothing to hand over whatever its cursor holds.
// cached "adopting" is not stored (the caller starts the adoption, which
// stores it) and reads as till.
func ModeSeen(ctx context.Context, settings *data.SettingsRepo, cached string) (string, error) {
	v, ok, err := settings.Get(ctx, KeyModeSeen)
	if err != nil {
		return "", fmt.Errorf("catalogpull: read %s: %w", KeyModeSeen, err)
	}
	if ok {
		switch v {
		case ModeTill, ModeAdopting, ModeCloud:
			return v, nil
		}
	}
	switch cached {
	case entitlement.CatalogMasterCloud:
		return ModeCloud, settings.Set(ctx, KeyModeSeen, ModeCloud)
	case entitlement.CatalogMasterTill:
		return ModeTill, settings.Set(ctx, KeyModeSeen, ModeTill)
	}
	return ModeTill, nil
}

// StartAdoption begins (or restarts) an adoption run: a fresh link generation
// (also stored as the pull's generation, so a later 410 resync counts up from
// it), an empty scan, counters at zero. It clears the handover notice (the
// till is not "master again" any more) and the previous run's refused notice.
func StartAdoption(ctx context.Context, db *sql.DB) error {
	r := newRunner(db, Options{})
	gen, err := loadGen(ctx, r.settings)
	if err != nil {
		return err
	}
	total, err := r.cat.AdoptionRowCount(ctx, db)
	if err != nil {
		return err
	}
	gen++
	kv := map[string]string{
		KeyAdoptionGen: itoa(gen), KeyGen: itoa(gen), KeyAdoptionScan: "", KeyAdoptionTotal: strconv.Itoa(total),
		KeyAdoptionDone: "0", KeyAdoptionWait: "", KeyAdoptionRetryAt: "", KeyModeSeen: ModeAdopting,
		KeyHandoverAt: "", KeyHandoverDismissed: "",
	}
	for _, k := range refusedKeys {
		kv[k] = ""
	}
	kv[KeyAdoptionRefused] = "0"
	if err := r.settings.SetMany(ctx, kv); err != nil {
		return fmt.Errorf("catalogpull: start adoption: %w", err)
	}
	logging.L().Infof("catalogpull: adoption started: %d rows to send (generation %d)", total, gen)
	return nil
}

// adoptState is the persisted position of a run.
type adoptState struct {
	gen         int64
	scan        string
	total, done int
	refused     int
	refusedAt   string
	wait        string
	retryAt     time.Time
	hasRetry    bool
}

func (r *runner) loadAdoptState(ctx context.Context) (adoptState, error) {
	var st adoptState
	kv, err := r.settings.GetByPrefix(ctx, "cloudsync.catalog.")
	if err != nil {
		return st, fmt.Errorf("catalogpull: read adoption state: %w", err)
	}
	num := func(k string) int {
		n, _ := strconv.Atoi(strings.TrimSpace(kv[k]))
		if n < 0 {
			return 0
		}
		return n
	}
	g, _ := strconv.ParseInt(strings.TrimSpace(kv[KeyAdoptionGen]), 10, 64)
	st.gen, st.scan = g, kv[KeyAdoptionScan]
	st.total, st.done, st.refused = num(KeyAdoptionTotal), num(KeyAdoptionDone), num(KeyAdoptionRefused)
	st.refusedAt, st.wait = kv[KeyAdoptionRefusedAt], kv[KeyAdoptionWait]
	if at, err := time.Parse(time.RFC3339, kv[KeyAdoptionRetryAt]); err == nil {
		st.retryAt, st.hasRetry = at, true
	}
	return st, nil
}

// adoptEntry is one row of a chunk with what applying its answer needs.
type adoptEntry struct {
	row  AdoptRow
	pos  string // the checkpoint once this row has a final answer
	sent values // the base the row was sent with (item barcodes as {code,key})
	// keepRefs are the reference fields sent as null although the local row
	// holds a reference (its target was refused or not linked this run): the
	// cloud's null for them is "I never heard of it", not "cleared", so the
	// answer must not overwrite the local reference.
	keepRefs []string
}

func answerKey(kind, local string) string { return kind + "\x00" + local }

// Adopt runs the adoption upload until it completes, stops, or the per-run
// call bound is reached (package doc). A non-nil error means the run stopped
// early; the checkpoint stays and the next Adopt resumes from it.
func Adopt(ctx context.Context, db *sql.DB, up AdoptPoster, complete CompletePoster, opt Options) (res AdoptResult, err error) {
	r := newRunner(db, opt)
	st, err := r.loadAdoptState(ctx)
	if err != nil {
		return res, err
	}
	if st.gen == 0 {
		return res, errors.New("catalogpull: adoption has no generation (StartAdoption first)")
	}
	if st.wait != "" && st.hasRetry && adoptNow().Before(st.retryAt) {
		return res, nil // inside the back-off of a "not now" answer
	}
	if stale, err := r.outbox.ClearStaleSuppress(ctx, db); err != nil {
		return res, err
	} else if stale {
		logging.L().Warnf("catalogpull: removed a committed outbox suppression flag; till edits since were not marked for upload")
	}
	r.refGen = st.gen
	for calls := 0; calls < maxAdoptCallsPerRun; calls++ {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if st.scan == scanDone {
			totals := map[string]int{}
			for _, kind := range []string{kindTaxCode, kindCategory, kindItem} {
				if totals[kind], err = r.links.CountByGen(ctx, db, kind, st.gen); err != nil {
					return res, err
				}
			}
			res.Calls++
			_, err := complete(ctx, totals)
			var stop *StopError
			switch {
			case errors.As(err, &stop):
				return res, r.adoptStop(ctx, &st, stop, &res)
			case err != nil:
				return res, err
			}
			if err := FinishAdoption(ctx, db); err != nil {
				return res, err
			}
			res.Completed = true
			logging.L().Infof("catalogpull: adoption complete: %d created, %d linked, %d refused", res.Created, res.Linked, res.Refused)
			return res, nil
		}
		entries, err := r.readChunk(ctx, st)
		if err != nil {
			return res, err
		}
		if len(entries) == 0 {
			// Every row has been sent and answered: the scan is over.
			if err := r.settings.Set(ctx, KeyAdoptionScan, scanDone); err != nil {
				return res, err
			}
			st.scan = scanDone
			continue
		}
		rows := make([]AdoptRow, len(entries))
		for i, e := range entries {
			rows[i] = e.row
		}
		res.Calls++
		res.Sent += len(rows)
		answers, err := up(ctx, rows)
		var stop *StopError
		switch {
		case errors.As(err, &stop):
			return res, r.adoptStop(ctx, &st, stop, &res)
		case err != nil:
			return res, err
		}
		n, err := r.applyAdoptAnswers(ctx, &st, entries, answers, &res)
		if err != nil {
			return res, err
		}
		res.Retried += len(entries) - n
		if n == 0 {
			// Every row answered retry (or not at all): try again next tick.
			return res, nil
		}
	}
	return res, nil
}

// readChunk reads the next chunk after the checkpoint: rows of one kind (and
// one depth, for categories), in a read transaction that holds no lock across
// the network.
func (r *runner) readChunk(ctx context.Context, st adoptState) ([]adoptEntry, error) {
	phase, taxAfter, catAfter, itemAfter := parseScan(st.scan)
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("catalogpull: adoption read: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var entries []adoptEntry
	size := 2 // the surrounding [ ]
	add := func(kind, id, pos string) (full bool, err error) {
		e, ok, err := r.adoptEntryFor(ctx, tx, st, kind, id, pos)
		if err != nil || !ok {
			return false, err
		}
		raw, _ := json.Marshal(e.row)
		if len(entries) > 0 && size+len(raw)+1 > maxAdoptBody {
			return true, nil
		}
		size += len(raw) + 1
		entries = append(entries, e)
		return false, nil
	}
	for ; phase < 3 && len(entries) == 0; phase++ {
		switch phase {
		case 0:
			for {
				ids, err := r.cat.AdoptionTaxCodeIDs(ctx, tx, taxAfter, MaxAdoptRowsPerCall)
				if err != nil || len(ids) == 0 {
					if err != nil {
						return nil, err
					}
					break
				}
				for _, id := range ids {
					taxAfter = id
					if full, err := add(kindTaxCode, id, kindTaxCode+":"+id); err != nil {
						return nil, err
					} else if full {
						return entries, nil
					}
				}
				if len(entries) > 0 {
					return entries, nil
				}
			}
		case 1:
			for {
				cats, err := r.cat.AdoptionCategoryIDs(ctx, tx, catAfter, MaxAdoptRowsPerCall)
				if err != nil || len(cats) == 0 {
					if err != nil {
						return nil, err
					}
					break
				}
				depth := cats[0].Depth
				for _, c := range cats {
					if c.Depth != depth {
						break // one depth per chunk: the next depth's parents are answered by then
					}
					catAfter = c
					if full, err := add(kindCategory, c.ID, fmt.Sprintf("%s:%d:%s", kindCategory, c.Depth, c.ID)); err != nil {
						return nil, err
					} else if full {
						return entries, nil
					}
				}
				if len(entries) > 0 {
					return entries, nil
				}
			}
		case 2:
			for {
				ids, err := r.cat.AdoptionItemIDs(ctx, tx, itemAfter, MaxAdoptRowsPerCall)
				if err != nil || len(ids) == 0 {
					if err != nil {
						return nil, err
					}
					break
				}
				for _, id := range ids {
					itemAfter = id
					if full, err := add(kindItem, id, kindItem+":"+id); err != nil {
						return nil, err
					} else if full {
						return entries, nil
					}
				}
				if len(entries) > 0 {
					return entries, nil
				}
			}
		}
	}
	return entries, nil
}

// parseScan decodes the checkpoint into the phase to continue in (0 tax codes,
// 1 categories, 2 items, 3 finished) and the keyset positions.
func parseScan(scan string) (phase int, tax string, cat data.DepthID, item string) {
	switch {
	case scan == scanDone:
		return 3, "", data.DepthID{}, ""
	case strings.HasPrefix(scan, kindTaxCode+":"):
		return 0, strings.TrimPrefix(scan, kindTaxCode+":"), data.DepthID{}, ""
	case strings.HasPrefix(scan, kindCategory+":"):
		rest := strings.TrimPrefix(scan, kindCategory+":")
		if i := strings.Index(rest, ":"); i > 0 {
			if d, err := strconv.Atoi(rest[:i]); err == nil {
				return 1, "", data.DepthID{Depth: d, ID: rest[i+1:]}, ""
			}
		}
	case strings.HasPrefix(scan, kindItem+":"):
		return 2, "", data.DepthID{}, strings.TrimPrefix(scan, kindItem+":")
	}
	return 0, "", data.DepthID{}, ""
}

// adoptEntryFor builds one row: the local values in the contract's create
// shape, and the kept link as hint + base when there is one. ok is false for a
// row deleted since the scan listed it.
func (r *runner) adoptEntryFor(ctx context.Context, tx *sql.Tx, st adoptState, kind, id, pos string) (adoptEntry, bool, error) {
	l, err := r.readLocal(ctx, tx, kind, id, nil)
	if err != nil || !l.exists {
		return adoptEntry{}, false, err
	}
	e := adoptEntry{pos: pos, sent: values{}}
	e.row = AdoptRow{Kind: kind, LocalID: id, Data: map[string]json.RawMessage{}}
	for _, f := range uploadFields[kind] {
		if f == tagsField && l.vals[f] == nil {
			continue // withheld: the cloud does not accept the field
		}
		if f == "barcodes" {
			if len(l.keys) == 0 {
				continue
			}
			list := make([]baseBarcode, len(l.keys))
			for i, k := range l.keys {
				list[i] = baseBarcode{Code: k, Key: k}
			}
			e.sent[f] = rawJSON(list)
		} else {
			e.sent[f] = l.vals[f]
		}
		e.row.Data[f] = l.vals[f]
	}
	if e.keepRefs, err = r.unlinkedRefs(ctx, tx, kind, id, e.sent); err != nil {
		return adoptEntry{}, false, err
	}
	link, linked, err := r.links.StateByLocal(ctx, tx, kind, id)
	if err != nil {
		return adoptEntry{}, false, err
	}
	if kept := parseBase(link.Base); linked && link.Gen != st.gen && link.Version > 0 && baseUsable(kind, kept) {
		e.row.CloudIDHint = link.CloudID
		e.row.Base = map[string]json.RawMessage{}
		for f := range e.row.Data {
			if v, ok := kept[f]; ok {
				e.row.Base[f] = beforeValue(f, v)
			} else {
				// A5: a field mastered after that base was taken is the
				// cloud's default (what the cloud held before it mastered
				// the field), never data's value.
				e.row.Base[f] = cloudDefault(f)
			}
		}
	}
	return e, true, nil
}

// unlinkedRefs lists the reference fields of a row that went out as null while
// the local row holds a reference.
func (r *runner) unlinkedRefs(ctx context.Context, q data.SyncQuerier, kind, id string, sent values) ([]string, error) {
	var out []string
	add := func(field, local string) {
		if local != "" && norm(sent[field]) == "null" {
			out = append(out, field)
		}
	}
	switch kind {
	case kindItem:
		it, _, ok, err := r.outbox.OutboxItemValues(ctx, q, id)
		if err != nil || !ok {
			return nil, err
		}
		add("category_cloud_id", it.CategoryID)
		add("tax_code_cloud_id", it.TaxCodeID)
	case kindCategory:
		c, ok, err := r.outbox.OutboxCategoryValues(ctx, q, id)
		if err != nil || !ok {
			return nil, err
		}
		add("parent_cloud_id", c.ParentID)
	}
	return out, nil
}

// withoutKeptRefs is current with the kept reference fields left out of the
// answered row's data, so the field-wise apply leaves them alone.
func withoutKeptRefs(current []Row, kind, cloudID string, keep []string) []Row {
	if len(keep) == 0 {
		return current
	}
	out := make([]Row, len(current))
	copy(out, current)
	for i := range out {
		if id, err := canonicalID(out[i].CloudID); err != nil || out[i].Kind != kind || id != cloudID {
			continue
		}
		f, err := decodeFields(out[i].Data)
		if err != nil {
			continue
		}
		for _, k := range keep {
			delete(f, k)
		}
		out[i].Data = rawJSON(f)
	}
	return out
}

// frozenFields are each kind's fields of the frozen 1.0.0 list (contract
// 1.4.0 A5): a kept base missing one of them is not usable.
var frozenFields = map[string][]string{
	kindItem:     {"name", "description", "sku", "price_minor", "category_cloud_id", "tax_code_cloud_id", "active", "barcodes"},
	kindCategory: {"name", "parent_cloud_id", "sort_order", "active"},
	kindTaxCode:  {"name", "rate_basis_points", "takeaway_rate_basis_points", "active"},
}

// baseUsable reports whether a kept base can go out as a hint's base: it is
// there and holds every frozen 1.0.0 field of the kind (A5).
func baseUsable(kind string, kept values) bool {
	if kept == nil {
		return false
	}
	for _, f := range frozenFields[kind] {
		if _, ok := kept[f]; !ok {
			return false
		}
	}
	return true
}

// cloudDefault is the value the cloud held for a field before it mastered it
// (contract 1.4.0 A5): the base of a field the kept base lacks.
func cloudDefault(field string) json.RawMessage {
	switch field {
	case "is_weighed", "age_restricted":
		return json.RawMessage("false")
	case "icon":
		return json.RawMessage(`""`)
	case tagsField:
		return json.RawMessage("[]")
	}
	return json.RawMessage("null") // net_quantity_value, net_quantity_unit
}

// applyAdoptAnswers applies the advancing prefix of a call's answers (those
// with a final status) in one transaction and moves the checkpoint with it.
// It returns how many rows advanced.
func (r *runner) applyAdoptAnswers(ctx context.Context, st *adoptState, entries []adoptEntry, answers []AdoptAnswer, res *AdoptResult) (int, error) {
	byKey := make(map[string]AdoptAnswer, len(answers))
	for _, a := range answers {
		byKey[answerKey(a.Kind, a.LocalID)] = a
	}
	n := 0
	var current []Row
	for _, e := range entries {
		a, ok := byKey[answerKey(e.row.Kind, e.row.LocalID)]
		if !ok {
			break
		}
		if a.Status == adoptCreated || a.Status == adoptLinked {
			if _, err := canonicalID(a.CloudID); err != nil {
				break // malformed: as retry
			}
			current = append(current, a.Current...)
		} else if a.Status != adoptRefused {
			break // retry, or a status this build does not know
		}
		n++
	}
	if n == 0 {
		return 0, nil
	}
	// Barcode resolution reads settings through the pool: before the
	// transaction (resolveBarcodes' rule).
	r.barcodes = r.resolveBarcodes(ctx, current)
	defer func() { r.barcodes, r.photos = nil, nil }()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("catalogpull: adoption answers: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := r.outbox.Suppress(ctx, tx); err != nil {
		return 0, err
	}
	next := *st
	var created, linked, refused int
	var applyRes Result
	for _, e := range entries[:n] {
		a := byKey[answerKey(e.row.Kind, e.row.LocalID)]
		if a.Status == adoptRefused {
			if _, err := r.links.DropOtherLinksOfLocal(ctx, tx, e.row.Kind, e.row.LocalID, ""); err != nil {
				return 0, err
			}
			if e.row.Kind == kindItem {
				if err := r.dropItemBarcodeLinks(ctx, tx, e.row.LocalID, nil); err != nil {
					return 0, err
				}
			}
			refused++
			logging.L().Infof("catalogpull: adoption: the cloud refused a %s (%s); it stays on this till only", e.row.Kind, a.Code)
			continue
		}
		if err := r.applyAdoptedRow(ctx, tx, st.gen, e, a, &applyRes); err != nil {
			return 0, err
		}
		if a.Status == adoptCreated {
			created++
		} else {
			linked++
		}
	}
	next.done += n
	next.refused += refused
	kv := map[string]string{
		KeyAdoptionScan: entries[n-1].pos, KeyAdoptionDone: strconv.Itoa(next.done), KeyAdoptionRefused: strconv.Itoa(next.refused),
		KeyAdoptionWait: "", KeyAdoptionRetryAt: "",
	}
	if refused > 0 {
		kv[KeyAdoptionRefusedAt] = adoptNow().Format(time.RFC3339)
	}
	for k, v := range kv {
		if err := r.settings.SetTx(ctx, tx, k, v); err != nil {
			return 0, err
		}
	}
	if err := r.outbox.Unsuppress(ctx, tx); err != nil {
		return 0, err
	}
	if beforeAdoptAnswerCommit != nil {
		if err := beforeAdoptAnswerCommit(); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("catalogpull: adoption answers: commit: %w", err)
	}
	st.scan, st.done, st.refused = kv[KeyAdoptionScan], next.done, next.refused
	st.wait, st.hasRetry = "", false
	res.Created += created
	res.Linked += linked
	res.Refused += refused
	res.Changed = res.Changed || applyRes.Applied > 0
	if r.opt.ItemPhotoReplaced != nil {
		for _, ph := range r.photos {
			r.opt.ItemPhotoReplaced(ph.itemID, ph.path)
		}
	}
	return n, nil
}

// applyAdoptedRow stores a created/linked answer: the link (every other link
// of the local row dropped), the sent base, the cloud's current rows through
// the field-wise applier, then base = current for every field.
func (r *runner) applyAdoptedRow(ctx context.Context, tx *sql.Tx, gen int64, e adoptEntry, a AdoptAnswer, applyRes *Result) error {
	kind, local := e.row.Kind, e.row.LocalID
	cloudID, _ := canonicalID(a.CloudID)
	if _, err := r.links.DropOtherLinksOfLocal(ctx, tx, kind, local, cloudID); err != nil {
		return err
	}
	var version int64
	var own *Row
	for i := range a.Current {
		if id, err := canonicalID(a.Current[i].CloudID); err == nil && a.Current[i].Kind == kind && id == cloudID {
			version, own = a.Current[i].Version, &a.Current[i]
		}
	}
	if err := r.links.Upsert(ctx, tx, data.CloudLink{Entity: kind, CloudID: cloudID, LocalID: local, Version: version, Gen: gen}); err != nil {
		return err
	}
	if err := r.links.SetBase(ctx, tx, kind, cloudID, e.sent.encode()); err != nil {
		return err
	}
	r.answering, r.forced = true, false
	defer func() { r.answering = false }()
	live := map[string]bool{}
	for _, row := range dependencyOrder(withoutKeptRefs(a.Current, kind, cloudID, e.keepRefs)) {
		if _, err := r.applyRow(ctx, tx, row, gen, applyRes, true); err != nil {
			return err
		}
		if id, err := canonicalID(row.CloudID); err == nil {
			live[row.Kind+":"+id] = true
		}
	}
	if own != nil {
		if f, err := decodeFields(own.Data); err == nil {
			st, ok, err := r.links.State(ctx, tx, kind, cloudID)
			if err != nil {
				return err
			}
			if ok {
				base := baseFromRow(kind, f, parseBase(st.Base))
				if err := r.keptSKUBase(ctx, tx, kind, local, f, base); err != nil {
					return err
				}
				if err := r.links.SetBase(ctx, tx, kind, cloudID, base.encode()); err != nil {
					return err
				}
			}
		}
	}
	if kind == kindItem {
		if err := r.dropItemBarcodeLinks(ctx, tx, local, live); err != nil {
			return err
		}
	}
	return nil
}

// adoptStop handles a stop answer from either call (contract "Errors"). All
// of them leave links, outbox and checkpoint as they are, except the restart
// after adoption_incomplete and the abort after catalog_master_till.
func (r *runner) adoptStop(ctx context.Context, st *adoptState, stop *StopError, res *AdoptResult) error {
	res.Stopped, res.StopStatus = stop.Code, stop.Status
	wait := func(code string, backoff bool) error {
		kv := map[string]string{KeyAdoptionWait: code, KeyAdoptionRetryAt: ""}
		if backoff {
			kv[KeyAdoptionRetryAt] = adoptNow().Add(adoptWaitBackoff).Format(time.RFC3339)
		}
		return r.settings.SetMany(ctx, kv)
	}
	switch {
	case stop.Status == 404:
		return wait("not_found", true)
	case stop.Status == 503:
		return wait("adoption_unavailable", false)
	case stop.Status == 403 && stop.Code == "not_main_till", stop.Status == 409 && stop.Code == "adoption_other_device":
		return wait(stop.Code, true)
	case stop.Status == 409 && stop.Code == "adoption_incomplete":
		logging.L().Infof("catalogpull: the cloud holds fewer links than this till sent; scanning again from the first row")
		return StartAdoption(ctx, r.db)
	case stop.Status == 409 && stop.Code == "catalog_master_till":
		return nil
	}
	// 409 catalog_not_adopting (the next block decides), 401, 402, 403
	// device_credential_required (the caller reports them): nothing changes.
	return nil
}

// FinishAdoption ends a run the cloud accepted as complete (or whose complete
// answer was lost but the cloud flipped): the till caches the mode, the cursor
// goes back to 0 (a pull from since=0 — a cursor reset, not a resync, so no
// link is pruned), the run's state is cleared. The refused notice stays for
// the status chip. The caller then uploads the outbox and pulls.
func FinishAdoption(ctx context.Context, db *sql.DB) error {
	r := newRunner(db, Options{})
	if err := r.links.ClearEchoes(ctx, db); err != nil {
		return fmt.Errorf("catalogpull: finish adoption: %w", err)
	}
	kv := map[string]string{
		entitlement.KeyCatalogMaster: entitlement.CatalogMasterCloud, KeyModeSeen: ModeCloud,
		KeyCursor: "0", KeyResyncGen: "", KeyAdoptionGen: "",
	}
	for _, k := range adoptRunKeys {
		kv[k] = ""
	}
	if err := r.settings.SetMany(ctx, kv); err != nil {
		return fmt.Errorf("catalogpull: finish adoption: %w", err)
	}
	return nil
}
