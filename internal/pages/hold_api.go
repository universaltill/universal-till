package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/iconid"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/ui"
)

// maxHoldLabelRunes bounds a cashier-typed tab name (e.g. "Tab 1") --
// unlike the previous CustomerName/timestamp fallback, this field is now
// free text straight off the request, and it's re-rendered on every sale
// screen load until resumed.
const maxHoldLabelRunes = 64

// crossTillHotPathProxyTimeout bounds EACH individual write-through hop
// specifically on the resume and held/table-move request paths (ut-docs#2270,
// split out of ut-docs#1920/ADR-0093's own review). Those two paths are the
// only callers that stack several independent ~800ms-budgeted proxy calls
// serially on one request:
//   - resume: heldSaleClaimForResume's primary claim, heldSaleWriteThrough
//     (the auto-park, only when the live basket is busy), and
//     claimTableWriteThrough -- up to THREE since ADR-0093 Amendment B
//     (ut-docs#2712) folded the old lookup and trailing delete hops into the
//     one claim, never four: the auto-park
//     branch always ends in d.Engine.Reset(), which clears the engine's
//     table id, so the release call right after (releaseTableClaim(ctx, d,
//     posRepo, prevTable)) always sees an empty tableID and short-circuits
//     before any network call (releaseTableClaimWriteThrough's own `if
//     tableID == "" { return false }`) -- auto-park and a real release are
//     mutually exclusive on this path, they never both cost a hop on the
//     same request. Worst case: ~2.4s (3 x 800ms); ut-docs#2270 measured
//     ~3.2s back when it was four hops.
//   - held/table move: claimTableWriteThrough (new table), heldSaleWriteThrough
//     (the move commit), releaseTableClaim (old table) -- plus TWO more this
//     card's own review caught were still missing their bound: heldSaleForResume's
//     lookup at the top, and fetchTablesFromPrimary (tables_sync_proxy.go),
//     reached via the strip re-render every exit path of this handler ends
//     with (renderHeldStrip / renderHeldStripWithToast). Up to FIVE. Worst
//     case today: ~4s (5 x 800ms).
//
// A single-hop caller (the live basket's own table pick, a manual Hold, the
// Open orders page listing, the floor plan, GET /ui/held on its own) is
// unaffected -- it keeps the full 800ms budget (tableClaimProxyClient /
// heldSaleProxyClient / tablesProxyClient's own Timeout) since stacking
// isn't its problem. This is a pure timeout-budget tightening: the fallback
// behaviour on expiry is identical to a clean refusal or any other failure
// reaching the primary (silently degrade to the local-only read/write, same
// offline-first guarantee as always) -- it does not reorder or parallelize
// the hops, which stay serial on purpose (the move handler's
// claim-new-before-release-old ordering is load-bearing, not incidental,
// per its own comments). 300ms is generous for a genuinely reachable
// primary on a LAN (sub-50ms typical) while bounding the pathological
// dropped-packet case tightly: worst case becomes ~0.9s (resume, 3 x 300ms)
// / ~1.5s (move, 5 x 300ms) -- both well under the pre-ADR-0093 baselines
// the original issue quoted (~2.4s / ~1.6s), though note those two
// baselines predate this comment's own hop recount above and so aren't
// directly comparable hop-for-hop; what matters is both are comfortably
// under 2s, not frozen-feeling.
//
// Trade-off, stated plainly: shortening this budget makes the OTHER
// accepted, pre-existing ADR-0093 divergence window (primary applies a
// write, but the replica's own copy of it stays local-only /
// primary_synced=0 because this till's confirmation round-trip itself
// timed out against a merely-busy, not actually unreachable, primary)
// somewhat more likely to occur -- still bounded and self-healing on this
// till's next successful write-through for the same id, same as the
// pre-existing outage case, just a slightly wider window to hit it in.
const crossTillHotPathProxyTimeout = 300 * time.Millisecond

// crossTillHotPathTimeoutKey is the context key crossTillHotPathNetCtx below
// looks for. Unexported so nothing outside this package can set or collide
// with it.
type crossTillHotPathTimeoutKey struct{}

// withCrossTillHotPathTimeout marks ctx so the write-through/read proxy
// helpers' OWN outbound HTTP call (postTableClaimOnPrimary,
// postHeldSaleOnPrimary, fetchHeldSalesFromPrimary, fetchTablesFromPrimary)
// bounds itself to crossTillHotPathProxyTimeout instead of the full 800ms
// client Timeout. Deliberately NOT a context.WithTimeout on ctx itself:
// every proxy function here falls back to a LOCAL repo call (repo.Upsert /
// repo.Delete / repo.Get / repo.ClaimTableForTill / repo.ReleaseTableClaim /
// the local table list) on that SAME ctx when the network leg fails, and a
// ctx already past its own deadline fails a database/sql call immediately --
// turning what must be a fast local read/write into a spurious error at
// exactly the moment the primary is unreachable, poisoning the very
// offline-first fallback this whole mechanism exists to degrade gracefully
// through. So this only ever attaches a VALUE, never a deadline, to the ctx
// that flows into local calls; only crossTillHotPathNetCtx below derives an
// actual deadline-bound CHILD context, and only for one proxy helper's
// single http.Client.Do call. resumeHeldSale, the held/table move handler
// and the held-order cancel handler (ut-docs#7142) call this once, at the
// top, on the ctx they were handed -- for the two handlers this ALSO means
// rebinding it onto the *http.Request itself (`r = r.WithContext(ctx)`),
// not just the local ctx variable, since their re-render at the end
// (renderHeldStrip / renderHeldStripWithToast, renderParkedOrdersPopup)
// derives its ctx from r.Context() independently, not from this closure.
// Every proxy call nested under either marked ctx (including through
// parkCurrentBasket, and through the re-render's own table-state fetch)
// picks up the marker automatically since it rides the context value, and
// every local DB call downstream keeps using the same, still-undecorated
// ctx for its own (absent) deadline.
func withCrossTillHotPathTimeout(ctx context.Context) context.Context {
	return context.WithValue(ctx, crossTillHotPathTimeoutKey{}, crossTillHotPathProxyTimeout)
}

// crossTillHotPathNetCtx returns a context bounded to
// crossTillHotPathProxyTimeout for a proxy helper's own outbound HTTP call,
// when the caller's ctx was marked by withCrossTillHotPathTimeout above --
// otherwise ctx is returned unchanged (the http.Client's own 800ms Timeout
// still applies as the outer cap either way, so an un-marked caller is
// unaffected). Always call the returned cancel -- a no-op on the unmarked
// path, so it's safe to defer unconditionally.
func crossTillHotPathNetCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if budget, ok := ctx.Value(crossTillHotPathTimeoutKey{}).(time.Duration); ok {
		return context.WithTimeout(ctx, budget)
	}
	return ctx, func() {}
}

// heldSaleMayHaveTable is the table-eligibility predicate over a held
// payload (ut-docs#1181, ADR-0073 Decision 5): a table is allowed while any
// LINE is dine-in — evaluated over the lines, with the legacy header
// fallback (a pre-ADR-0073 "takeaway" header with no line values means every
// line was takeaway). Replaces the header-only `!= Takeaway` check, which
// would have been only accidentally right for a "mixed" header.
func heldSaleMayHaveTable(payload string) bool {
	may, _ := heldSaleTableEligibility(payload)
	return may
}

// heldSaleIsAllTakeaway (ut-docs#1387) is the positive twin of
// heldSaleMayHaveTable that drives the "Takeaway" chip: true only for a
// DECODABLE payload with no dine-in line. An undecodable payload is false
// (no chip) -- unlike heldSaleMayHaveTable, whose fail-closed false would
// otherwise read as "takeaway". A mixed order may still have a table, so it
// gets no chip either.
func heldSaleIsAllTakeaway(payload string) bool {
	may, ok := heldSaleTableEligibility(payload)
	return ok && !may
}

// heldSaleTableEligibility is the one decode+logic behind both predicates
// above: (mayHaveTable, ok), ok=false when the payload cannot be decoded.
func heldSaleTableEligibility(payload string) (may bool, ok bool) {
	var snap pos.BasketSnapshot
	if err := json.Unmarshal([]byte(payload), &snap); err != nil {
		log.Printf("heldSaleMayHaveTable: decode held sale payload: %v", err)
		return false, false // fail closed, same as the direct-endpoint gate below
	}
	if len(snap.Lines) == 0 {
		return snap.OrderType != pos.OrderTypeTakeaway, true
	}
	anyTyped := false
	for _, l := range snap.Lines {
		if l.OrderType != "" {
			anyTyped = true
			break
		}
	}
	for _, l := range snap.Lines {
		mode := pos.NormalizeLineOrderType(l.OrderType)
		if !anyTyped && snap.OrderType == pos.OrderTypeTakeaway {
			mode = pos.OrderTypeTakeaway
		}
		if mode != pos.OrderTypeTakeaway {
			return true, true
		}
	}
	return false, true
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

// resumeOutcome is the shared result of attempting to resume a held sale.
// Each caller picks its own way of reporting it: the sale-screen fragment
// (POST /api/pos/resume, this file) renders a #basket toast; the
// /open-orders full page (ut-docs#2138, open_orders_page.go) redirects with
// an ?err= query string, since it has no #basket to swap into.
type resumeOutcome int

const (
	resumeOK resumeOutcome = iota
	// resumeOKParkedPrior is resumeOK's twin for ut-docs#1919: the resume
	// succeeded, but only after auto-parking a busy live basket first. Kept
	// distinct from plain resumeOK so a caller with a toast (POST
	// /api/pos/resume) can tell the cashier their prior sale was held too,
	// not just that the new one loaded -- the UX gap evidence item 1 warns
	// about (a real effect with no on-screen cue is a control nobody finds).
	resumeOKParkedPrior
	resumeNotFound
	resumeFailed
)

// parkCurrentBasket persists the live basket as a held sale -- the same
// upsert-by-origin-or-insert-fresh logic POST /api/pos/hold uses
// (ut-docs#1918), minus the cashier-typed label override, which only that
// handler's own form provides. Extracted for ut-docs#1919: resumeHeldSale
// below calls this to auto-park a busy basket rather than refusing the
// resume outright, and must go through the exact same path a manual Hold
// does -- a second, slightly different parking code path is exactly how the
// #1381 dine-in/takeaway fix or the #1918 stable-identity upsert would end
// up covered on one path and not the other.
func parkCurrentBasket(ctx context.Context, d *common.Deps, repo *data.HeldSalesRepo, typedLabel, locale string, autoPark, offline bool) error {
	snap := d.Engine.Snapshot()
	payload, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	held := data.HeldSale{
		TotalMinor: snap.Total.Minor(),
		LineCount:  len(snap.Lines),
		Payload:    string(payload),
		TableID:    snap.TableID,
	}
	// ut-docs#1918: an order that was resumed from an existing held sale
	// (and not yet re-parked -- Engine.HeldOrigin is set only by the
	// resume handler's RestoreHeld and cleared by every basket reset)
	// goes back under the SAME id and first-parked time it had, via
	// Upsert -- one order, one identity, however many times it is
	// picked up and put down. The label fallback chain (typed label ->
	// customer name -> clock time) runs on a true first park; on a
	// re-park the ORIGINAL label is kept unless the caller explicitly
	// passed a typed rename -- a blank field never re-derives a label
	// from the clock or the customer, but a genuine rename is honoured
	// rather than silently discarded.
	//
	// ADR-0093 (ut-docs#1920): both branches write through
	// heldSaleWriteThrough (held_sale_sync_proxy.go) rather than
	// repo.Upsert / repo.Insert directly, so on a REPLICA the order's
	// CONTENTS reach the primary -- and every other till reading through
	// it -- the moment it is parked. Its local fallback is the same
	// insert-or-update-on-id write both branches always made (a fresh
	// hold-<nanos> id never collides, so the first-park branch's old
	// Insert and this Upsert are the same statement for it), created_at
	// honoured on insert and left alone on update, so the #1918
	// stable-identity / age-from-first-park behaviour is unchanged on
	// every path. A primary refusal (another till already pushed a newer
	// edit of this same order) or any failure reaching the primary keeps
	// the park local-only, silently -- offline-first, never a frozen or
	// failed tap.
	origin := d.Engine.HeldOrigin()
	// ut-docs#3034: origin.Claimed carries through to heldSaleWriteThrough
	// below, so its local-only fallback (the primary unreachable -- a refusal
	// proves the primary holds the id and stays a confirmed mirror) picks the right statement -- a re-park of an order
	// this till claimed off the primary when it resumed it must never let a
	// stale primary_synced=1 row survive that fallback (UpsertLocalOnly); a
	// first park or a re-park that was never claimed keeps the ordinary,
	// MAX-sticky Upsert. False here for a first park (origin is zero).
	claimed := origin.Claimed
	if !origin.IsZero() {
		held.ID = origin.ID
		held.Label = origin.Label
		if typedLabel != "" {
			held.Label = typedLabel
		}
		held.CreatedAt = origin.CreatedAt
		// ut-docs#3621: an order resumed from a confirmed mirror without a
		// claim (the primary was unreachable) is still held by the primary,
		// so a local-only re-park keeps it a confirmed mirror. A claimed
		// order is this till's alone (ut-docs#3034 above). Every path that
		// reaches the primary sets the flag itself.
		held.PrimarySynced = origin.PrimarySynced && !origin.Claimed
	} else {
		label := typedLabel
		if label == "" {
			label = strings.TrimSpace(snap.CustomerName)
		}
		if label == "" {
			if autoPark {
				// ut-docs#2194: an auto-park (resumeHeldSale switching
				// baskets, ut-docs#1919) can fire more than once inside the
				// same clock-minute -- unlike a manual Hold, there's no
				// typing delay separating two such events -- so this path
				// gets seconds resolution and an explicit, translated
				// prefix, keeping two such rows from ever sharing the
				// sale-screen strip's label. A genuine manual Hold below
				// keeps the plain "15:04" it always had.
				label = fmt.Sprintf(httpx.T(locale, "hold.label.auto_parked"), time.Now().Format("15:04:05"))
			} else {
				label = time.Now().Format("15:04")
			}
		}
		held.ID = fmt.Sprintf("hold-%d", time.Now().UnixNano())
		held.Label = label
		// ADR-0138 D2 (ut-docs#3310): a FIRST park is a genuine new gastro
		// order capture (held and table orders alike) — fire
		// fiscal.order.start once, keyed on the freshly minted held.ID.
		// Only in this branch: a re-park (origin non-zero, above) is the
		// same order put down again and never re-fires it, so the order's
		// capture record is never silently overwritten. Non-blocking (a
		// background goroutine) and independent of the write below, the
		// same posture fiscal.sign.start has relative to the authorize loop;
		// offline is the request's declared offline flag (false for an
		// auto-park, whose resume request carries none — the dispatch is
		// background-only either way, so that costs at most a bounded
		// wasted round trip, never a blocked park).
		dispatchFiscalOrderStart(ctx, d, held.ID, fiscalOrderKindHeld, offline)
	}
	if _, err := heldSaleWriteThrough(ctx, d, repo, held, claimed); err != nil {
		return err
	}
	// ut-docs#1704: the live claim the table pick wrote (ut-docs#1390) is
	// deliberately KEPT here, not released -- it's the signal that makes
	// a parked order's table occupancy visible cross-till (and was the
	// ONLY one before ADR-0093 pushed the order's contents through too;
	// table_claims' own sync is untouched by that ADR, an explicit
	// non-goal). Locally this is harmless redundancy (ListTablesWithState
	// already unions held_sales and table_claims, and the held_sales row
	// alone was always enough for THIS till's own view). On a REPLICA
	// it's the whole fix: the claim was already write-through'd to the
	// primary the instant the table was picked (claimTableWriteThrough,
	// pos_api.go), and the primary's own GET /api/sync/tables already
	// serves it to every other till (ut-docs#1392) -- parking the order
	// needs no NEW claim call at all, it just must not throw away the
	// one already made. Resume re-affirms the SAME row
	// (claimTableWriteThrough's own-claim re-take, tables_repo.go)
	// rather than re-claiming from scratch; the held/move handler
	// (below) is the one place that must move the claim explicitly,
	// since that changes WHICH table is occupied.
	d.Engine.ResetBecause(pos.AbandonParked)
	return nil
}

// heldOrderAuditPayload is the one data_json shape every held_sale audit
// row carries (ut-docs#3423 introduced it for the New Sale discard; since
// ut-docs#3582 the explicit Cancel order writes it too): enough to tell an
// auditor which order went, what it was worth and how long it had been
// open, without the full basket. createdAt is the order's held_sales
// created_at ("2006-01-02 15:04:05" UTC text, kept across re-parks since
// ut-docs#1918), re-emitted as ISO-8601 like every other API date (the raw
// value if it ever doesn't parse).
func heldOrderAuditPayload(label, createdAt string, totalMinor int64, lineCount int, snap pos.BasketSnapshot, tableID string) map[string]any {
	firstParked := createdAt
	if t, err := time.Parse("2006-01-02 15:04:05", createdAt); err == nil {
		firstParked = t.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"label":           label,
		"total_minor":     totalMinor,
		"line_count":      lineCount,
		"by_hand_count":   len(snap.AddByHand),
		"table_id":        tableID,
		"display_no":      snap.DisplayNo,
		"first_parked_at": firstParked,
	}
}

// cancelOutcome is cancelHeldSale's result; each surface reports it its own
// way (the sale-screen popup re-renders its body with a toast, /open-orders
// redirects with ?msg= / ?err=).
type cancelOutcome int

const (
	cancelOK cancelOutcome = iota
	cancelNotFound
	// cancelFailed: the order is the one live in the basket right now (a
	// stale held row left behind by a failed delete) -- cancelling the row
	// would leave the live copy tenderable, so it is refused untouched.
	cancelFailed
	// cancelMainTillUnreachable (ut-docs#3621): a replica whose main till
	// can't be reached holds only a mirror (primary_synced) of an order the
	// primary still owns. Cancelling the mirror would let the order come
	// back on reconnect and be cancelled -- audited, fiscal.order.cancel
	// dispatched -- a second time, so it is refused untouched.
	cancelMainTillUnreachable
	// cancelChanged (ut-docs#8099): the order was edited (for example re-held
	// with other items on another till) after the manager PIN approved
	// cancelling it. Nothing is touched on any till -- the local copy, table
	// claim, audit and fiscal dispatch are all left alone.
	cancelChanged
)

// cancelHeldSale is the explicit "Cancel order" for a held, table or
// pay-at-counter order (ut-docs#3582). The caller has already passed the
// void_comp_waste gate (checkOrElevate); elev carries who acted and, when a
// manager PIN cleared the gate, who approved it.
//
// Same authority handling as resumeHeldSale, minus the restore: the order is
// CLAIMED off the shop's authority (heldSaleClaimForResume -- cross-till
// safe whenever the authority answers, and an order resumed or cancelled
// elsewhere since the list was drawn is refused as not found), then dropped
// instead of restored. Unlike resume, cancel does NOT fall back to a
// primary_synced mirror while the main till is unreachable (ut-docs#3621):
// resume must keep a sale moving offline (ADR-0003, ADR-0093's accepted
// bounded-outage limit), but a cancel can wait, and acting on a copy the
// primary still owns would only bring the order back on reconnect. An
// order first parked during the outage (primary_synced=0) exists only here
// and still cancels locally; an order resumed and re-parked during the
// outage keeps its mirror flag (HeldOrigin.PrimarySynced), so it is refused
// too. Its table claim is released (the order
// no longer occupies it), a held_sale/cancel audit row is written in the
// same shape as the #3423 discard row, and fiscal.order.cancel (ADR-0138
// D2) is dispatched from the same place. No stock moves: a held order's
// stock was never committed (the card's own non-goal).
//
// expect (ut-docs#8099) is what an elevated cancel's PIN approval was bound
// to (nil = none, e.g. a manager cancelling): the claim only takes the order
// while it is still that one, else cancelChanged and nothing is touched.
//
// The audit and dispatch are best-effort and never fail the cancel (the
// order is already gone from the authority by then) -- same posture as
// every other audit write on the sale screen.
func cancelHeldSale(ctx context.Context, d *common.Deps, repo *data.HeldSalesRepo, posRepo *data.POSRepo, id string, elev elevationCheck, offline bool, expect *heldSaleExpect) cancelOutcome {
	if id == "" {
		return cancelNotFound
	}
	// Same stacked-hop budget as resume (claim + table release).
	ctx = withCrossTillHotPathTimeout(ctx)
	if d.Engine.HeldOrigin().ID == id {
		return cancelFailed
	}
	held, found, claimed, changed := heldSaleClaim(ctx, d, repo, id, expect)
	if changed {
		return cancelChanged
	}
	if !found {
		return cancelNotFound
	}
	// Found but not claimed, on a primary_synced row: only the fallback for
	// a primary that gave no usable answer returns that (a reachable primary
	// that no longer lists a synced mirror is already refused as not found
	// above). "No usable answer" is mostly a transport failure, but also a
	// non-200 or malformed reply (claimHeldSaleOnPrimaryIf's ok=false) --
	// refusing is the safe direction for all of them; the next successful
	// reconcile settles the mirror either way.
	if !claimed && held.PrimarySynced {
		return cancelMainTillUnreachable
	}
	// The claim already removed the order from the authority; only a
	// replica's local copy is left (a no-op when there is none).
	if err := repo.Delete(ctx, id); err != nil {
		logging.L().Errorf("cancel held order %s: drop local copy: %v", id, err)
	}
	// The held_sales.table_id column is the authoritative table
	// (ut-docs#820), not the payload. Never release a table the live basket
	// itself is sitting on (it cannot be this order's -- IsTableFree keeps
	// two orders off one table -- but the guard costs nothing).
	if held.TableID != "" && held.TableID != d.Engine.TableID() {
		releaseTableClaim(ctx, d, posRepo, held.TableID)
	}
	// A corrupt payload still cancels -- Cancel is exactly how such an
	// order gets cleared -- it only loses the by-hand count / display no.
	var snap pos.BasketSnapshot
	if err := json.Unmarshal([]byte(held.Payload), &snap); err != nil {
		logging.L().Infof("cancel held order %s: decode payload for audit: %v", id, err)
	}
	payload := heldOrderAuditPayload(held.Label, held.CreatedAt, held.TotalMinor, held.LineCount, snap, held.TableID)
	now := time.Now().UTC().Format(time.RFC3339)
	var err error
	if elev.Outcome == elevated {
		err = posRepo.InsertAuditElevated(ctx, nil, elev.ApproverID, elev.ActorID, "held_sale", held.ID, "cancel", payload, now, "")
	} else {
		err = posRepo.InsertAudit(ctx, nil, elev.ActorID, "held_sale", held.ID, "cancel", payload, now, "")
	}
	if err != nil {
		logging.L().Errorf("record cancel of held order %s: %v", held.ID, err)
	}
	dispatchFiscalOrderCancel(ctx, d, held.ID, offline)
	// Review N6(a): a website order's customer is told that the shop
	// cancelled it (its tracking reads "cancelled"). Website orders live on
	// the main till only: on another till this finds nothing.
	if n, err := data.NewOnlineOrdersRepo(d.Db).MarkCancelled(ctx, held.ID, time.Now()); err != nil {
		logging.L().Errorf("cancel held order %s: mark the website order: %v", held.ID, err)
	} else if n > 0 {
		kickCloudSync(d)
	}
	return cancelOK
}

// refreshHeldLinePhotos (ut-docs#4958) sets every item line of a recalled
// held sale to its item's CURRENT thumbnail, or "" when it has none now: the
// snapshot's ImageURL is a hold-time copy, so a photo replaced or removed
// while the sale was parked would otherwise come back (or point at an upload
// file that no longer exists). Same rule as the ut-docs#820 table label in
// resumeHeldSale -- catalogue-derived display data is re-resolved, never
// trusted from the payload. Item photos are per-till local files, so reading
// this till's own item_images is also right for an order parked on another
// till (replica/primary). Each distinct item id is read once, in one query;
// lines without an ItemID keep their value. Best-effort like
// catalog.RefreshBasketPhoto: a read error is logged and the snapshot values
// stay, a resume never fails over a photo (offline-first).
func refreshHeldLinePhotos(ctx context.Context, catRepo *data.CatalogRepo, snap *pos.BasketSnapshot) {
	seen := map[string]bool{}
	var ids []string
	for _, l := range snap.Lines {
		if l.ItemID != "" && !seen[l.ItemID] {
			seen[l.ItemID] = true
			ids = append(ids, l.ItemID)
		}
	}
	if len(ids) == 0 {
		return
	}
	thumbs, err := catRepo.ItemThumbnailsFor(ctx, ids)
	if err != nil {
		log.Printf("resume: refresh held line photos: %v", err)
		return
	}
	// ut-docs#5124: an icon-only item (set on my.) has no thumbnail row.
	icons, err := catRepo.ItemIcons(ctx)
	if err != nil {
		log.Printf("resume: refresh held line icons: %v", err)
		icons = nil
	}
	for i := range snap.Lines {
		if id := snap.Lines[i].ItemID; id != "" {
			if icons == nil && thumbs[id] == "" {
				continue // icon read failed: keep the hold-time picture
			}
			snap.Lines[i].ImageURL = iconid.Picture(thumbs[id], icons[id])
		}
	}
}

// resumeHeldSale resumes held sale `id` into the live basket. ut-docs#1919:
// a busy basket (HasItems()) is no longer refused -- it is auto-parked first
// (parkCurrentBasket, the identical path a manual Hold takes), so switching
// to another order never silently discards whatever the cashier already had
// rung up. The target row is fetched and its payload validated BEFORE the
// live basket is touched, so a not-found or corrupt target costs nothing --
// the current basket is only ever parked once the resume is known to be able
// to proceed -- and since ADR-0093 Amendment B (ut-docs#2712) "fetched" means
// CLAIMED (heldSaleClaimForResume): taken from the shop's authority for the
// order before it is restored, so two tills can never both restore it; any
// early exit after a successful claim hands the order back
// (heldSaleGiveBack). ut-docs#2138: extracted out of the POST /api/pos/resume
// handler below so /open-orders' own resume route (open_orders_page.go)
// shares it rather than duplicating it -- it carries the ut-docs#820 table
// re-resolution and the ut-docs#1390 claim handling, and those must never
// exist in two places that can drift apart.
func resumeHeldSale(ctx context.Context, d *common.Deps, repo *data.HeldSalesRepo, posRepo *data.POSRepo, id, locale string) resumeOutcome {
	if id == "" {
		return resumeNotFound
	}
	// ut-docs#2270: this request can stack up to three independent
	// write-through hops (the order claim, the auto-park, the table
	// re-claim) -- mark ctx once so every one of them bounds its own outbound
	// call tightly, see crossTillHotPathProxyTimeout. The old-table release
	// a few lines below is NOT a fifth hop on this path: it only ever runs
	// after an auto-park, whose own d.Engine.Reset() always clears the
	// engine's table id first, so that release call always sees an empty
	// tableID and short-circuits with no network call at all.
	ctx = withCrossTillHotPathTimeout(ctx)
	// ADR-0093 Amendment B (ut-docs#2712): heldSaleClaimForResume, not a
	// read -- on a replica an order parked at ANOTHER till exists only on
	// the primary and must open here too (ut-docs#1920), and the claim is
	// what makes it this till's alone: a till whose own push reply was lost,
	// or that raced this one to the same order, is refused rather than
	// handed a copy to tender a second time.
	held, found, claimed := heldSaleClaimForResume(ctx, d, repo, id)
	if !found {
		return resumeNotFound
	}
	var snap pos.BasketSnapshot
	if err := json.Unmarshal([]byte(held.Payload), &snap); err != nil {
		if claimed {
			heldSaleGiveBack(ctx, d, repo, held)
		}
		return resumeFailed
	}
	// ut-docs#1919, independent review: the live basket can already BE this
	// exact order (HeldOrigin().ID == id) -- most plausibly when a prior
	// resume's repo.Delete below failed and left the row behind (the
	// resumeHeldSale comment two lines above this function, and
	// HeldSalesRepo.Upsert's own doc comment, both already anticipate that
	// happening). Falling through would auto-park the LIVE basket's current
	// state into the row we are about to delete via Upsert, then delete it
	// -- silently destroying whatever the cashier had added since the
	// stale row was left behind, with no held row left to recover it from.
	// Tapping "resume" on the order you are already on has nothing to do,
	// so treat it as a no-op success rather than reaching HasItems() at all
	// -- handing a claimed row back, so the no-op leaves it exactly as found.
	if origin := d.Engine.HeldOrigin(); origin.ID == id {
		if claimed {
			heldSaleGiveBack(ctx, d, repo, held)
		}
		return resumeOK
	}
	parkedPrior := false
	if d.Engine.HasItemsOrByHand() {
		// ut-docs#1919: park-current-then-open, decided over a true
		// two-basket engine model as the right-sized fix for this
		// pipeline's own scope discipline -- switching to another order
		// must never discard whatever the cashier already had rung up,
		// and this reuses the existing, well-tested Hold path rather
		// than adding a second concurrent-basket concept to the engine.
		// ut-docs#3586: HasItems() alone missed a kiosk pay-at-counter
		// order whose lines are all "add by hand" (zero priced lines) --
		// resuming a second order over it skipped this auto-park and
		// RestoreHeld overwrote it with no held row, no sale and no
		// audit entry.
		if err := parkCurrentBasket(ctx, d, repo, "", locale, true, false); err != nil {
			if claimed {
				heldSaleGiveBack(ctx, d, repo, held)
			}
			return resumeFailed
		}
		parkedPrior = true
	}
	// The held_sales.table_id COLUMN -- not the payload snapshot -- is the
	// authoritative table assignment (ut-docs#820). POST /api/pos/held/table
	// moves a parked order by updating only that column, leaving the payload
	// holding the pre-move table; restoring the snapshot verbatim would
	// silently revert a moved order to its old table and tender the sale,
	// receipt and kitchen ticket against the wrong one. Re-resolve the label
	// here too, so a table renamed while the order was parked resumes under
	// its current name -- same ListTables-at-the-pages-layer choice the strip
	// makes, rather than trusting a label snapshotted at hold time.
	snap.TableID = held.TableID
	snap.TableLabel = ""
	if held.TableID != "" {
		if t, found, err := posRepo.GetTable(ctx, held.TableID); err == nil && found {
			snap.TableLabel = t.Label
		} else {
			snap.TableLabel = held.TableID
		}
	}
	// ut-docs#1390: occupancy moves back from the held_sales row (about
	// to be deleted) to a live claim for the resumed basket -- claimed
	// BEFORE the delete so the table never reads free in between, and
	// read back from the engine rather than held.TableID because
	// Restore itself enforces the Takeaway-clears-table invariant
	// (nothing to claim then). The empty basket being resumed INTO may
	// already have picked a table of its own (a pick needs no items);
	// Restore wipes that assignment, so its claim is released -- unless
	// it is the very table being resumed, in which case the existing
	// row simply stays ours. A failed/lost claim is logged, never fails
	// the resume: the sale is restored either way, same philosophy as
	// the Delete below.
	refreshHeldLinePhotos(ctx, data.NewCatalogRepo(d.Db), &snap)
	prevTable := d.Engine.TableID()
	// ut-docs#1918: RestoreHeld, not Restore -- the resumed basket
	// remembers which row it came from (id, label, first-parked time),
	// so re-parking it lands under the same identity (see the hold
	// handler below). Remembered on the engine, not by skipping the
	// Delete below: the row still goes away while the order is live,
	// exactly as before, and comes back under the same id on re-park.
	d.Engine.RestoreHeld(snap, pos.HeldOrigin{ID: held.ID, Label: held.Label, CreatedAt: held.CreatedAt, Claimed: claimed, PrimarySynced: held.PrimarySynced})
	restoredTable := d.Engine.TableID()
	if restoredTable != "" && restoredTable != prevTable {
		if claimed, err := claimTableWriteThrough(ctx, d, posRepo, restoredTable, false); err != nil || !claimed {
			log.Printf("resume %s: re-claim table %s failed (claimed=%v): %v", id, restoredTable, claimed, err)
		}
	}
	if prevTable != restoredTable {
		releaseTableClaim(ctx, d, posRepo, prevTable)
	}
	// ADR-0093 Amendment B: the claim above already removed the order from
	// the shop's authority (the primary, or this till's own table when it
	// is one), so only a replica's local copy is left to clean up here -- a
	// no-op when there is none.
	if err := repo.Delete(ctx, id); err != nil {
		// The sale is restored either way; a stale row is the lesser evil.
		_ = err
	}
	if parkedPrior {
		return resumeOKParkedPrior
	}
	return resumeOK
}

// registerHoldAPI wires hold/resume: park the current basket so another
// customer can be served, then bring it back. Held sales are persisted
// (held_sales table) so they survive a till restart — offline-first.
func registerHoldAPI(mux *http.ServeMux, d *common.Deps) {
	wireAbandonedTenderReversal(d)
	repo := data.NewHeldSalesRepo(d.Db)
	// posRepo backs table-assignment reads (ut-docs#820): resolving a held
	// sale's table_id to its current display label for the strip, and the
	// free-table check the "move to a different table" handler enforces.
	posRepo := data.NewPOSRepo(d.Db)

	// renderHeldStripWithToast builds the held-sales strip fragment -- the
	// shared body behind both GET /ui/held (first paint / hx-trigger=
	// "held-changed" re-fetch) and POST /api/pos/held/table (re-rendered in
	// place after a move, same as every other mutating handler here
	// re-renders its own fragment). Table labels are resolved via a single
	// ListTables call rather than teaching HeldSalesRepo about `tables` --
	// display-only joins like this stay at the pages layer, same choice
	// kitchenTicketFor makes for order-type text.
	//
	// toast/level (ut-docs#1704, independent review 2026-09-07): a rejected
	// move used to just re-render the strip unchanged -- no toast, no
	// HX-Trigger, nothing the cashier could see, the exact "silent success
	// that's actually a no-op" basket.table.occupied's own toast exists to
	// avoid on the live-basket picker (pos_api.go). Same `.pos-notice`
	// markup basket.html renders, so the shared document-level dismiss
	// handler (app.js) picks it up with no new wiring. renderHeldStrip
	// below is the plain (no-toast) case every other call site uses.
	renderHeldStripWithToast := func(w http.ResponseWriter, r *http.Request, toast, level string) {
		ctx := r.Context()
		locale := httpx.ResolveLocale(w, r)
		items, err := repo.List(ctx)
		if err != nil {
			items = nil
		}
		// tablesWithStateForDisplay (ut-docs#1392/#1704), not the bare
		// posRepo.ListTablesWithState, so the per-order "Move table" control
		// below can offer only tables that are actually free -- cross-till,
		// not just locally. Before this fix (independent review,
		// 2026-09-07) this was the one remaining display site still calling
		// ListTablesWithState directly, so the strip would happily offer a
		// table another till already held (live claim or its own parked
		// order), and the move below refused it with a plain re-render --
		// no toast, no HX-Trigger, nothing the cashier could see. A shop
		// with no tables configured yields an empty map/list, so no table
		// chrome renders at all (ADR-0054 soft-gate).
		labelByTableID := map[string]string{}
		var freeTables []data.TableWithState
		if states, err := tablesWithStateForDisplay(ctx, d, posRepo, time.Now().Add(-tillClaimTTL)); err == nil {
			for _, s := range states {
				if !s.Enabled {
					continue
				}
				labelByTableID[s.ID] = s.Label
				if !s.Occupied {
					freeTables = append(freeTables, s)
				}
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var b strings.Builder
		b.WriteString(`<div id="held-sales" class="held-strip" hx-get="/ui/held" hx-trigger="held-changed from:body" hx-swap="outerHTML">`)
		if toast != "" {
			noticeClass := "info"
			role := "status"
			if level == "error" {
				noticeClass = "error"
				role = "alert"
			} else if level == "success" {
				noticeClass = "success"
			}
			fmt.Fprintf(&b, `<div class="pos-notice %s" id="toast-message" role="%s"><span class="notice-text">%s</span><button type="button" class="notice-dismiss" aria-label="%s">✕</button></div>`,
				noticeClass, role, template.HTMLEscapeString(toast), template.HTMLEscapeString(httpx.T(locale, "notice.dismiss")))
		}
		if len(items) > 0 {
			fmt.Fprintf(&b, `<span class="held-title">%s</span>`, template.HTMLEscapeString(httpx.T(locale, "hold.strip.title")))
			funcs := httpx.FuncsFor(locale)
			moneyFn, _ := funcs["money"].(func(v any) string)
			for _, h := range items {
				total := fmt.Sprintf("%d", h.TotalMinor)
				if moneyFn != nil {
					total = moneyFn(h.TotalMinor)
				}
				tableChip := ""
				if h.TableID != "" {
					label := labelByTableID[h.TableID]
					if label == "" {
						label = h.TableID
					}
					tableChip = fmt.Sprintf(` <span class="held-chip-table">%s</span>`, template.HTMLEscapeString(label))
				}
				fmt.Fprintf(&b, `<span class="held-item">`)
				fmt.Fprintf(&b,
					`<button class="btn secondary held-chip" hx-post="/api/pos/resume" hx-vals='{"id":%q}' hx-target="#basket" hx-swap="outerHTML">%s · %d × · %s%s</button>`,
					h.ID, template.HTMLEscapeString(h.Label), h.LineCount, template.HTMLEscapeString(total), tableChip)
				// Move-table control (ut-docs#820): only when at least one other
				// table is free to move onto -- a parked order can't "move" to a
				// table already occupied, and a shop with no free tables gets no
				// control rather than an empty menu. Posts to the existing,
				// IsTableFree-validated POST /api/pos/held/table; the handler
				// re-renders this whole strip, so the target is #held-sales.
				// Fresh slice per order -- never alias freeTables' backing
				// array, which is reused for every held item in this loop.
				//
				// ut-docs#1381: also hidden for a held Takeaway order, same
				// soft-gate ut-docs#1355 already applies to the live basket's
				// table picker (registerTablePicker) -- a table assignment
				// doesn't make sense for takeaway, and moving one onto a table
				// would just be undone the moment the order resumes (Restore no
				// longer wipes OrderType, so a takeaway order stays takeaway).
				// Reads OrderType from the held sale's own JSON payload -- it
				// has no dedicated held_sales column (unlike TableID), so this
				// is the only place it's currently readable from at this layer.
				moveTargets := make([]data.TableWithState, 0, len(freeTables))
				if heldSaleMayHaveTable(h.Payload) {
					for _, ft := range freeTables {
						if ft.ID == h.TableID {
							// The order's own current table is never a move target.
							continue
						}
						moveTargets = append(moveTargets, ft)
					}
				}
				if len(moveTargets) > 0 {
					fmt.Fprintf(&b, `<details class="held-move"><summary>%s</summary>`, template.HTMLEscapeString(httpx.T(locale, "basket.table.move")))
					for _, ft := range moveTargets {
						fmt.Fprintf(&b,
							`<button type="button" class="btn secondary held-move-option" hx-post="/api/pos/held/table" hx-vals='{"id":%q,"table_id":%q}' hx-target="#held-sales" hx-swap="outerHTML">%s</button>`,
							h.ID, ft.ID, template.HTMLEscapeString(ft.Label))
					}
					b.WriteString(`</details>`)
				}
				b.WriteString(`</span>`)
			}
		}
		b.WriteString(`</div>`)
		_, _ = w.Write([]byte(b.String()))
	}
	renderHeldStrip := func(w http.ResponseWriter, r *http.Request) {
		renderHeldStripWithToast(w, r, "", "")
	}

	renderBasket := func(w http.ResponseWriter, r *http.Request, toast, level string) {
		funcs := httpx.FuncsFor(httpx.ResolveLocale(w, r))
		basketView, _ := ui.NewBasketView(funcs)
		b := d.Engine.Basket()
		b.ToastMessage = toast
		b.ToastLevel = level
		_ = basketView.Render(w, &b)
	}

	// Hold the current sale: snapshot → persist → clear the basket.
	mux.HandleFunc("POST /api/pos/hold", abandonOp(d, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		locale := httpx.ResolveLocale(w, r)
		// ut-docs#3586: HasItems() alone refused to hold a resumed kiosk
		// pay-at-counter order whose lines are all "add by hand" (zero
		// priced lines) -- a cashier tapping Hold on exactly that order
		// got the empty-basket error instead of parking it.
		if !d.Engine.HasItemsOrByHand() {
			renderBasket(w, r, httpx.T(locale, "hold.error.empty"), "error")
			return
		}
		_ = r.ParseForm()
		typed := truncateRunes(strings.TrimSpace(r.Form.Get("label")), maxHoldLabelRunes)
		// ut-docs#1919: shares parkCurrentBasket with resumeHeldSale's
		// auto-park -- see that function for the upsert-by-origin/insert
		// and table-claim-keep reasoning (ut-docs#1918/#1704).
		//
		// Known, accepted limitation (same class as tables_claim_proxy.go's
		// own note): if THIS till goes dark for the full tillClaimTTL window
		// while an order sits parked, another till's claim attempt on the
		// SAME table may reconcile this row as orphaned and take it over --
		// bounded to that outage window, and the same tradeoff #1703 already
		// accepted for a live basket's claim, not a new one. A healthy
		// till's routine ~30s admin-sync poll keeps last_seen_at fresh
		// throughout an ordinary hold, however long the table sits parked.
		// ADR-0138 D2: the hold form hx-includes the sale screen's
		// #offline-flag, read with the same convention /api/pos/tender uses
		// (manual offline_override first, then the navigator.onLine flag),
		// so a known-offline till skips the fiscal.order.start dispatch.
		offline := formFlagTruthy(r.Form.Get("offline_override")) || formFlagTruthy(r.Form.Get("offline"))
		if err := parkCurrentBasket(ctx, d, repo, typed, locale, false, offline); err != nil {
			renderBasket(w, r, httpx.T(locale, "hold.error.failed"), "error")
			return
		}
		w.Header().Set("HX-Trigger", "held-changed")
		if key, ok := abandonToastKey(d.Engine); ok {
			renderBasket(w, r, httpx.T(locale, key), "error")
			return
		}
		renderBasket(w, r, httpx.T(locale, "hold.toast.held"), "success")
	}))

	// Resume a held sale into the (empty) basket.
	mux.HandleFunc("POST /api/pos/resume", abandonOp(d, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		id := strings.TrimSpace(r.Form.Get("id"))
		switch resumeHeldSale(ctx, d, repo, posRepo, id, locale) {
		case resumeNotFound:
			renderBasket(w, r, httpx.T(locale, "hold.error.not_found"), "error")
		case resumeFailed:
			renderBasket(w, r, httpx.T(locale, "hold.error.failed"), "error")
		case resumeOKParkedPrior:
			// ut-docs#1919: tell the cashier BOTH things that just happened --
			// otherwise switching orders looks identical to a plain resume,
			// and their own prior sale went somewhere with no on-screen cue.
			w.Header().Set("HX-Trigger", "held-changed")
			if key, ok := abandonToastKey(d.Engine); ok {
				renderBasket(w, r, httpx.T(locale, key), "error")
				return
			}
			renderBasket(w, r, httpx.T(locale, "hold.toast.parked_and_resumed"), "success")
		default:
			w.Header().Set("HX-Trigger", "held-changed")
			if key, ok := abandonToastKey(d.Engine); ok {
				renderBasket(w, r, httpx.T(locale, key), "error")
				return
			}
			renderBasket(w, r, httpx.T(locale, "hold.toast.resumed"), "success")
		}
	}))

	// Dismiss the basket's "add by hand" notice (ut-docs#2703, reopened):
	// the cashier has rung up (or deliberately skipped) the lines of a legacy
	// counter order the till could not price. Cleared on the engine, so the
	// notice neither comes back on the next basket render nor rides along
	// when this order is parked and resumed again. Any operator, like the
	// resume that showed it. No body: the notice removes itself client-side.
	mux.HandleFunc("POST /api/pos/add-by-hand/dismiss", basketEdit(d, func(w http.ResponseWriter, r *http.Request) {
		d.Engine.DismissAddByHand()
		w.WriteHeader(http.StatusNoContent)
	}))

	// Cancel a held, table or pay-at-counter order (ut-docs#3582) -- from
	// the sale screen's parked-orders popup (view=parked-orders) or the
	// /open-orders page (view=page). Both controls carry a native
	// hx-confirm first (catalog delete's pattern), so this only ever runs
	// after the cashier confirmed. Gated on void_comp_waste through
	// checkOrElevate, the same gate (and the same PIN prompt) voiding a
	// priced basket line uses: a cashier without it gets the existing
	// elevation dialog, which re-POSTs here with override_pin. Both the
	// controls and that retry target a small hint element (#parked-orders-hint
	// / #open-orders-hint), so the prompt's hint never replaces the list;
	// the real answer then re-targets itself -- the popup body re-rendered
	// with a toast, or an htmx redirect back to the page's own tab.
	mux.HandleFunc("POST /api/pos/held/cancel", func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#7142: bound every cross-till hop of this handler (the bound
		// read, the claim, the popup re-render) like resume and table move
		// (ut-docs#2270); each falls back to local on timeout. r is rebound
		// because renderParkedOrdersPopup reads r.Context() on its own.
		ctx := withCrossTillHotPathTimeout(r.Context())
		r = r.WithContext(ctx)
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		id := strings.TrimSpace(r.Form.Get("id"))
		onPage := r.Form.Get("view") == "page"
		tab := openOrdersTabHold
		if r.Form.Get("tab") == openOrdersTabCounter {
			tab = openOrdersTabCounter
		}
		view := "parked-orders"
		if onPage {
			view = "page"
		}
		offline := formFlagTruthy(r.Form.Get("offline_override")) || formFlagTruthy(r.Form.Get("offline"))
		offlineVal := "0"
		if offline {
			offlineVal = "1"
		}
		hint := "#parked-orders-hint"
		if onPage {
			hint = "#open-orders-hint"
		}

		respond := func(outcome cancelOutcome) {
			if onPage {
				switch outcome {
				case cancelOK:
					w.Header().Set("HX-Redirect", "/open-orders?tab="+tab+"&msg=open_orders.cancel.done")
				case cancelNotFound:
					w.Header().Set("HX-Redirect", "/open-orders?tab="+tab+"&err=hold.error.not_found")
				case cancelMainTillUnreachable:
					w.Header().Set("HX-Redirect", "/open-orders?tab="+tab+"&err=open_orders.cancel.error.main_till_unreachable")
				case cancelChanged:
					w.Header().Set("HX-Redirect", "/open-orders?tab="+tab+"&err=open_orders.cancel.error.changed")
				default:
					w.Header().Set("HX-Redirect", "/open-orders?tab="+tab+"&err=open_orders.cancel.error.live")
				}
				w.WriteHeader(http.StatusOK)
				return
			}
			w.Header().Set("HX-Retarget", "#parked-orders-body")
			w.Header().Set("HX-Reswap", "innerHTML")
			switch outcome {
			case cancelOK:
				w.Header().Set("HX-Trigger", "held-changed")
				renderParkedOrdersPopup(w, r, d, repo, posRepo, httpx.T(locale, "open_orders.cancel.done"), "success")
			case cancelNotFound:
				w.Header().Set("HX-Trigger", "held-changed")
				renderParkedOrdersPopup(w, r, d, repo, posRepo, httpx.T(locale, "hold.error.not_found"), "error")
			case cancelMainTillUnreachable:
				renderParkedOrdersPopup(w, r, d, repo, posRepo, httpx.T(locale, "open_orders.cancel.error.main_till_unreachable"), "error")
			case cancelChanged:
				// The list is stale (the order moved on), so it refreshes.
				w.Header().Set("HX-Trigger", "held-changed")
				renderParkedOrdersPopup(w, r, d, repo, posRepo, httpx.T(locale, "open_orders.cancel.error.changed"), "error")
			default:
				renderParkedOrdersPopup(w, r, d, repo, posRepo, httpx.T(locale, "open_orders.cancel.error.live"), "error")
			}
		}

		// ut-docs#7142: the order open in this basket can never be cancelled
		// (#3582); say so before the PIN gate so no prompt, approval, PIN
		// attempt, lockout tick or primary call is spent on it. cancelHeldSale
		// keeps its own check (defence in depth).
		if id != "" && d.Engine.HeldOrigin().ID == id {
			respond(cancelFailed)
			return
		}

		elev := elevationCheck{Outcome: allowed, ActorID: getSessionUserID(r)}
		var bound *heldSaleExpect // ut-docs#8099: the order the approval was bound to
		if !canPerform(d, r, "void_comp_waste") {
			// ut-docs#7096: a held order is mutable under the same id (resume +
			// re-park, UpsertIfNewer from other tills), so the approval binds the
			// order as the approver saw it, read server-side the same
			// non-destructive primary-first way the summary always did.
			held, found, authoritative := heldSaleBoundRead(ctx, d, repo, id)
			if id == "" || !found {
				respond(cancelNotFound) // nothing minted, nothing verified, nothing written
				return
			}
			// ut-docs#8099: the main till gave no answer and this is only a
			// mirror of an order it still owns: the cancel would be refused
			// after the PIN, so refuse now -- no approval, no PIN attempt.
			if !authoritative && held.PrimarySynced {
				respond(cancelMainTillUnreachable)
				return
			}
			hidden := []elevationHiddenField{
				{Name: "id", Value: id}, {Name: "view", Value: view},
				{Name: "tab", Value: tab}, {Name: "offline", Value: offlineVal},
			}
			var tok string
			elev, tok = checkOrElevateBound(d, r, approvalBinding("/api/pos/held/cancel", getSessionUserID(r),
				[]string{"void_comp_waste"}, hidden, heldCancelApprovalExtras(held)...), "void_comp_waste")
			if elev.Outcome == needsElevation {
				label := id
				if held.Label != "" {
					label = held.Label
				}
				hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
				renderElevationPrompt(w, r, "/api/pos/held/cancel", hint,
					httpx.TM(locale, "elevation.summary.cancel_order_detail_plural", map[string]any{
						"label": opaqueCode(label), // verbatim: an all-digit label is not a number
						"count": held.LineCount,
						"total": httpx.FormatMoneyDisplay(held.TotalMinor, locale),
					}), hidden, elev)
				return
			}
			if elev.Outcome == elevated {
				bound = heldSaleExpectOf(held)
			}
		}
		respond(cancelHeldSale(ctx, d, repo, posRepo, id, elev, offline, bound))
	})

	// Held-sales strip: chips the cashier taps to resume.
	mux.HandleFunc("GET /ui/held", renderHeldStrip)

	// Move a held (parked) order onto a different table (ut-docs#820) --
	// distinct from resuming it: the order stays parked, only its table_id
	// changes. Rejects moving onto a table another held sale already
	// occupies (IsTableFree), leaving the held sale untouched; a held sale
	// may move back onto its own current table as a true no-op.
	//
	// ut-docs#1704: since the hold handler now KEEPS the table_claims row a
	// held order's table was originally picked with (instead of releasing
	// it), this handler is the one place that must move that claim
	// explicitly when the table itself changes -- claim the NEW table
	// BEFORE committing the move (same claim-first-then-commit order
	// pos_api.go's own table-pick handler uses, for the identical reason:
	// held_sales must never say a table it hasn't actually secured), then
	// release the OLD one only once the move is confirmed. The self-move
	// case (tableID == held.TableID, including both empty) skips all of
	// this: the existing claim already correctly represents it, and
	// IsTableFree/claimTableWriteThrough must NOT be asked about it --
	// IsTableFree's own doc comment is explicit that any claim it sees is
	// "by construction someone else's" (it excludes a held sale's own
	// held_sales row, never a claim), so asking it about this held sale's
	// OWN claim on its OWN table would wrongly refuse the no-op.
	mux.HandleFunc("POST /api/pos/held/table", func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#2270: this request can stack up to five independent
		// write-through hops (the lookup, the new-table claim, the move
		// commit, the old-table release, and the re-render below's own
		// table-state fetch) -- mark ctx once, and rebind it onto r itself
		// (not just the local ctx variable) so every renderHeldStrip /
		// renderHeldStripWithToast call below -- which each derive their
		// OWN ctx from r.Context(), not from this closure's ctx -- picks up
		// the marker too. GET /ui/held (below) deliberately calls
		// renderHeldStrip directly on ITS OWN, unmarked request instead of
		// through this handler, so it correctly keeps the full 800ms (it is
		// genuinely single-hop, not stacked on anything).
		ctx := withCrossTillHotPathTimeout(r.Context())
		r = r.WithContext(ctx)
		_ = r.ParseForm()
		id := strings.TrimSpace(r.Form.Get("id"))
		tableID := strings.TrimSpace(r.Form.Get("table_id"))
		// ut-docs#2702 review: the held-sales strip this handler used to
		// re-render is gone from the sale screen; the Move table control
		// now lives on the Open orders popup's rows, which post
		// view=parked-orders so the answer is the popup body (same
		// toast-on-refusal contract, #parked-orders-body swapped). Any
		// other value keeps the legacy strip fragment.
		renderHeldStripWithToast := renderHeldStripWithToast
		if r.Form.Get("view") == "parked-orders" {
			renderHeldStripWithToast = func(w http.ResponseWriter, r *http.Request, toast, level string) {
				renderParkedOrdersPopup(w, r, d, repo, posRepo, toast, level)
			}
		}
		renderHeldStrip := func(w http.ResponseWriter, r *http.Request) {
			renderHeldStripWithToast(w, r, "", "")
		}
		if id == "" {
			renderHeldStrip(w, r)
			return
		}
		// ut-docs#1381: this is the actual enforcement point, not just
		// renderHeldStrip's UI soft-gate above -- same "not just the picker's
		// soft-gate" reasoning Service.SetTable's own comment gives, and for
		// the identical reason: this endpoint is reachable directly regardless
		// of what the strip currently renders (a stale pre-refresh page, or a
		// request replayed after the order's type changed). Mirrors
		// Service.SetTable exactly: force tableID to "" for a Takeaway held
		// order rather than rejecting the request outright, so "clear the
		// table" (tableID already "") still succeeds as a no-op either way.
		//
		// independent review (ut-docs#1381): fail CLOSED on a Get error, not
		// open -- the IsTableFree check just below already rejects the move
		// on its own error, and this gate is the actual enforcement point
		// (not just the strip's UI soft-gate), so silently skipping it on an
		// error would let a Takeaway order be assigned a table after all.
		//
		// !found (ut-docs#1704) is now also a hard stop, not a fall-through:
		// once a claim can be taken here, letting a since-resumed/deleted
		// held sale's id reach that far would claim a real table on behalf
		// of nothing that will ever release it. SetTable's own no-op-on-
		// missing-id tolerance is still fine for everything before this
		// point; it just must never be reached.
		//
		// ADR-0093 Amendment A (F10): this lookup goes through
		// heldSaleForResume, the same primary-first read resumeHeldSale
		// uses, NOT repo.Get's local-only row. A move built from the
		// stale local mirror and written through would push THIS till's
		// out-of-date payload/line_count/total_minor onto the primary,
		// silently erasing whatever another till has added to the order
		// since -- the exact F1 harm, reopened via a different call site.
		// heldSaleForResume already drops a mirror the primary has since
		// resolved (F2's ghost case) and falls back to the local row when
		// the primary is unreachable, so this move gets the same
		// offline-first degradation as every other mutation here.
		held, found := heldSaleForResume(ctx, d, repo, id)
		if !found {
			renderHeldStrip(w, r)
			return
		}
		if !heldSaleMayHaveTable(held.Payload) {
			tableID = ""
		}
		if tableID != held.TableID {
			if tableID != "" {
				free, err := posRepo.IsTableFree(ctx, tableID, id)
				if err != nil || !free {
					// ut-docs#1704, independent review 2026-09-07: this used
					// to be a completely silent refusal -- 200, no
					// HX-Trigger, unchanged HTML, nothing a cashier tapping
					// an apparently-free table could see. Same
					// basket.table.occupied toast pos_api.go's own
					// live-basket table pick already renders for the
					// identical outcome.
					renderHeldStripWithToast(w, r, httpx.T(httpx.ResolveLocale(w, r), "basket.table.occupied"), "error")
					return
				}
				claimed, err := claimTableWriteThrough(ctx, d, posRepo, tableID, false)
				if err != nil {
					log.Printf("held table move %s: claim %s failed: %v", id, tableID, err)
				}
				if err != nil || !claimed {
					renderHeldStripWithToast(w, r, httpx.T(httpx.ResolveLocale(w, r), "basket.table.occupied"), "error")
					return
				}
			}
			// ADR-0093 Amendment A (F3): the move commits through
			// heldSaleWriteThrough -- the fetched row with only its TableID
			// changed -- not repo.SetTable's local-only UPDATE, which never
			// reached the primary and never bumped updated_at, leaving every
			// other till's Open orders page and this till's strip permanently
			// disagreeing on a moved order's table. Same fallback stance as
			// park / re-park: any failure reaching the primary, or its
			// refusal, lands the move locally only, silently. Payload /
			// label / created_at ride through untouched (Upsert leaves
			// created_at alone on update).
			//
			// Clearing UpdatedAt is load-bearing, and NOT merely cosmetic
			// (ut-docs#2271): `held` came from heldSaleForResume, so on a
			// replica it carries the PRIMARY's own stored updated_at for
			// this row. Sent as-is that value is honoured verbatim by the
			// primary's upsert handler, and the guard
			// (`held_sales.updated_at <= excluded.updated_at`) would compare
			// EQUAL -- the move would still land, but without advancing
			// updated_at at all, so a concurrent older edit from another
			// till would go on applying over it. Blanking it is what hands
			// the stamp to the primary's own clock, which is the one clock
			// allowed to say "now" for this table; a move IS a write to the
			// order and must advance the row.
			moved := held
			moved.TableID = tableID
			moved.UpdatedAt = ""
			// ut-docs#3034: a table move is never a claimed-id re-park (it
			// never goes through resumeHeldSale's claim), so its local-only
			// fallback keeps the ordinary MAX-sticky Upsert.
			if _, err := heldSaleWriteThrough(ctx, d, repo, moved, false); err != nil {
				if tableID != "" {
					// Commit failed after the claim was already taken -- undo
					// it, mirroring pos_api.go's own "SetTable refused: undo
					// the claim we just took" handling of the same situation.
					releaseTableClaim(ctx, d, posRepo, tableID)
				}
				renderHeldStrip(w, r)
				return
			}
			// Move confirmed -- only now let go of the old table's claim.
			// Logged loudly (Errorf, not the usual silent fire-and-forget)
			// specifically when this IS a replica and the PRIMARY-side
			// release still fails (independent review, ut-docs#1704):
			// unlike a live basket's release sites, nothing else ever
			// revisits this one table again until a manager notices and
			// taps Free table -- a leaked claim here is silent and
			// durable, not self-healing. Gated on isReplica so a
			// standalone/primary till -- releaseTableClaim's ordinary,
			// expected `false` there, every single move -- never logs a
			// false alarm about a primary that was never involved.
			_, _, isReplica := replicaSyncTarget(ctx, d)
			if held.TableID != "" {
				released := releaseTableClaim(ctx, d, posRepo, held.TableID)
				if isReplica && !released {
					log.Printf("held table move %s: table %s claim NOT released on the primary -- it will read occupied on other tills until a manager frees it", id, held.TableID)
				}
			}
		}
		w.Header().Set("HX-Trigger", "held-changed")
		renderHeldStrip(w, r)
	})
}

// heldCancelApprovalExtras (ut-docs#7096): the held row as the approver saw
// it. UpdatedAt has one-second resolution, so the value fields and a hash of
// the payload are bound too (a same-second re-park with other lines differs).
func heldCancelApprovalExtras(h data.HeldSale) []string {
	return []string{"held", h.UpdatedAt, strconv.FormatInt(h.TotalMinor, 10),
		strconv.Itoa(h.LineCount), h.Label, h.TableID, data.HeldPayloadSHA256(h.Payload)}
}
