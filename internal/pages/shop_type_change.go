package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopoverrides"
	"github.com/universaltill/universal-till/internal/shoptemplate"
	"github.com/universaltill/universal-till/internal/uislot"
)

// Shop type change (ADR-0190, ut-docs#6332 S7): pick -> preview -> confirm
// (PIN-elevated, audited) -> a 7 day undo record. The preview is computed
// by the pure shoptemplate.Diff and writes nothing; the confirm rewrites
// shop.type, the template ledger and only the values the manager ticked
// (the server re-checks each one, the form is never trusted); undo puts
// back only what is still exactly what the change wrote. Main or single
// till only: a till that follows a main till shows the lock text and the
// endpoints answer 409.

const (
	shopTypeSettingsPath = "/settings"
	shopTypeMsgTarget    = "#shop-type-msg"
)

// shopTypeTile is one tile of the shared picker (the wizard's step 5 and
// the pick step here).
type shopTypeTile struct {
	ID, Label, Summary string
	Current            bool // the shop's present type: shown, not selectable
	First              bool // the single tab stop while nothing is selected
}

func shopTypeTiles(d *common.Deps, locale, current string) []shopTypeTile {
	tiles := make([]shopTypeTile, 0, len(setupShopTypes))
	first := true
	for _, id := range setupShopTypes {
		t := shopTypeTile{ID: id, Label: httpx.T(locale, "setup.shop_type."+id), Current: id == current}
		if r := shopTemplateFor(d, id); r != nil && r.SummaryKey() != "" {
			t.Summary = httpx.T(locale, r.SummaryKey())
		}
		if first && !t.Current {
			t.First, first = true, false
		}
		tiles = append(tiles, t)
	}
	return tiles
}

// bufResponse is a throwaway ResponseWriter that keeps the body.
type bufResponse struct {
	h   http.Header
	buf bytes.Buffer
}

func (b *bufResponse) Header() http.Header         { return b.h }
func (b *bufResponse) Write(p []byte) (int, error) { return b.buf.Write(p) }
func (b *bufResponse) WriteHeader(int)             {}

// renderShopTypeTiles renders the shared tile group to markup for a page
// that has no shared partial set (the setup wizard renders as one file).
func renderShopTypeTiles(_ http.ResponseWriter, r *http.Request, tiles []shopTypeTile) template.HTML {
	b := &bufResponse{h: http.Header{}}
	httpx.RenderPartial("ui/partials/shop_type_tiles.html", tiles)(b, r)
	return template.HTML(b.buf.String()) // #nosec G203 -- our own partial's output, every value escaped by html/template
}

// shopTypeLabel is the localized tile label, "" for an unset/unknown type.
func shopTypeLabel(locale, id string) string {
	if !isValidShopType(id) {
		return ""
	}
	return httpx.T(locale, "setup.shop_type."+id)
}

// shopTypePanelView is the idle Shop type card body.
type shopTypePanelView struct {
	Label         string
	Satellite     bool
	SatelliteText string
	Tidy          *templateTidyView    // legacy shop: "Tidy my menu for {type}" (S8)
	Review        *templateTidyView    // template already applied, new suggestions waiting: "Review recommended settings" (ut-docs#7941 follow-up)
	Reapply       *templateTidyView    // template applied, some value differs from the template: "Re-apply shop type" (ut-docs#8121)
	UndoSlot      shopTypeUndoSlotView // a dismissed (banner-less) but live undo record
}

// shopTypeUndoSlotView is the Shop type card's Undo slot (ut-docs#7211 A). OOB
// marks the copy the Dismiss answer sends to fill the slot without a reload.
type shopTypeUndoSlotView struct {
	Undo *shopTypeBannerView
	OOB  bool
}

func shopTypePanelFor(ctx context.Context, d *common.Deps, r *http.Request, locale string) shopTypePanelView {
	cur, _, _ := d.Settings.Get(ctx, common.KeyShopType)
	v := shopTypePanelView{Label: shopTypeLabel(locale, cur)}
	if tillFollowsMain(ctx, d) {
		v.Satellite = true
		v.SatelliteText = shopTypeSatelliteText(ctx, d, locale)
	}
	v.Tidy = templateTidyFor(r, d, locale)
	if v.Tidy == nil && !v.Satellite {
		v.Review = shopTypeReviewFor(ctx, d, r, locale, cur)
		v.Reapply = shopTypeReapplyFor(ctx, d, r, locale, cur)
	}
	if !v.Satellite && canPerform(d, r, "settings") {
		if u, ok := shopTypeLiveUndo(d, r); ok && u.Dismissed {
			v.UndoSlot.Undo = shopTypeUndoCardView(locale, u)
		}
	}
	return v
}

func shopTypeSatelliteText(ctx context.Context, d *common.Deps, locale string) string {
	return strings.ReplaceAll(httpx.T(locale, "settings.template.satellite_lock"), "{till}", mainTillHostPort(d.SyncPrimaryURL(ctx)))
}

// shopTypeBannerView is the 7 day undo banner (Settings landing and Menu).
type shopTypeBannerView struct{ Text string }

// shopTypeUndoBannerFor returns the banner for a manager on the main or
// single till while an unexpired undo record matches the current type; an
// expired record is pruned here (single row, no timer, no cache).
func shopTypeUndoBannerFor(d *common.Deps, r *http.Request, locale string) *shopTypeBannerView {
	if d == nil || d.Settings == nil || !canPerform(d, r, "settings") || tillFollowsMain(r.Context(), d) {
		return nil
	}
	u, ok := shopTypeLiveUndo(d, r)
	if !ok || u.Dismissed {
		return nil // dismissed: the strip is gone, the record (and Undo) stays
	}
	return shopTypeUndoView(locale, u)
}

func shopTypeUndoView(locale string, u shoptemplate.Undo) *shopTypeBannerView {
	if u.PrevType == u.ToType && u.Reset {
		return &shopTypeBannerView{Text: httpx.T(locale, "settings.template.undo.banner_reset")}
	}
	if u.PrevType == u.ToType { // a review of the shop's own type: only settings were applied
		return &shopTypeBannerView{Text: httpx.T(locale, "settings.template.undo.banner_review")}
	}
	return &shopTypeBannerView{Text: strings.ReplaceAll(httpx.T(locale, "settings.template.undo.banner"), "{type}", shopTypeLabel(locale, u.ToType))}
}

// shopTypeUndoCardView is the Shop type card's own note: it names the last day
// Undo works, not the banner's "changed to X" sentence (ut-docs#7211 A).
func shopTypeUndoCardView(locale string, u shoptemplate.Undo) *shopTypeBannerView {
	exp, err := time.Parse(time.RFC3339, u.ExpiresAt)
	if err != nil {
		return shopTypeUndoView(locale, u)
	}
	return &shopTypeBannerView{Text: strings.ReplaceAll(httpx.T(locale, "settings.template.undo.card_note"), "{date}", httpx.FormatDate(exp.Local(), locale))}
}

// shopTypeLiveUndo is the stored undo record while it is unexpired and still
// matches the current type; an expired one is pruned (single row, no timer).
func shopTypeLiveUndo(d *common.Deps, r *http.Request) (shoptemplate.Undo, bool) {
	return shopTypeLiveUndoCtx(r.Context(), d)
}

func shopTypeLiveUndoCtx(ctx context.Context, d *common.Deps) (shoptemplate.Undo, bool) {
	raw, _, err := d.Settings.Get(ctx, shoptemplate.UndoKey)
	if err != nil || raw == "" {
		return shoptemplate.Undo{}, false
	}
	u, ok := shoptemplate.ParseUndo(raw, time.Now())
	if !ok {
		if err := d.Settings.Set(ctx, shoptemplate.UndoKey, ""); err != nil { // settings-write:allow prune an expired undo record (main/single till only, checked by callers)
			logging.L().Warnf("shop type undo: prune expired record: %v", err)
		}
		return shoptemplate.Undo{}, false
	}
	if cur, _, _ := d.Settings.Get(ctx, common.KeyShopType); cur != u.ToType {
		return shoptemplate.Undo{}, false // the type moved on by another route: nothing to undo here
	}
	return u, true
}

// shopTypeUndoneNotice is the one-line status after an undo (?shop_type_undone=N).
func shopTypeUndoneNotice(ctx context.Context, d *common.Deps, r *http.Request, locale string) string {
	raw := r.URL.Query().Get("shop_type_undone")
	if raw == "" {
		return ""
	}
	n, _ := strconv.Atoi(raw)
	cur, _, _ := d.Settings.Get(ctx, common.KeyShopType)
	msg := strings.ReplaceAll(httpx.T(locale, "settings.template.undo.done"), "{type}", shopTypeLabel(locale, cur))
	switch r.URL.Query().Get("same_type") {
	case "1":
		msg = httpx.T(locale, "settings.template.undo.done_review")
	case "reset":
		msg = httpx.T(locale, "settings.template.undo.done_reset")
	}
	if n > 0 {
		msg += " " + strings.ReplaceAll(httpx.T(locale, "settings.template.undo.left_alone"), "{count}", strconv.Itoa(n))
	}
	return msg
}

// baseClassFor is the row's class before any template, from the core tables.
func baseClassFor(kind shoptemplate.Kind, key string) uislot.Class {
	var (
		e  uislot.Entry
		ok bool
	)
	switch kind {
	case shoptemplate.KindMenu:
		e, ok = uislot.CoreMenuEntry(key)
	case shoptemplate.KindSettings:
		e, ok = uislot.CoreSettingsEntry(key)
	case shoptemplate.KindItems:
		e, ok = uislot.CoreItemsEntry(key)
	}
	if !ok {
		return uislot.ClassCommon
	}
	return e.Class
}

// shopTypePlan is everything a change needs, read once.
type shopTypePlan struct {
	oldType  string
	oldRaw   string // the stored ledger, verbatim (for undo)
	state    common.TemplateState
	ledger   shoptemplate.Ledger
	newT     *shoptemplate.Resolved
	current  map[string]string
	preview  shoptemplate.Preview
	noChange bool // same type and nothing left to apply
	// menuReset: the Menu tiles the shop itself hid or brought back, only in a
	// reset (reapply): the reset puts them back to the shop type's defaults.
	menuReset []menuResetRow
}

// menuResetRow is one Menu tile change a reset offers. ID is the form value
// of its tick box: "menu.hide:<tile key>" removes the shop's own hide,
// "menu.restore:<tile key>" removes the shop's restore of a tile the shop type
// or a plugin hides (so it is hidden again).
type menuResetRow struct {
	ID, TileKey, LabelKey string
	Restore               bool
}

const (
	menuResetHidePrefix    = "menu.hide:"
	menuResetRestorePrefix = "menu.restore:"
)

// menuResetKeys are the shop-wide settings a reset may write besides the
// seeds; undo may write them back (the stored record is data, so only these).
func isMenuResetKey(k string) bool {
	return k == shopoverrides.Key
}

// planMenuReset lists what a reset would undo in the Menu. Pure reads.
func planMenuReset(ctx context.Context, d *common.Deps) []menuResetRow {
	labels := map[string]string{}
	for _, e := range uislot.Resolve(menuSlotEntries(d.MenuSnapshot()), nil) {
		labels[e.Key] = e.LabelKey
	}
	poolHidden := map[string]bool{}
	for _, a := range menuLayoutPool(d) {
		if a.Slot == uislot.MenuSlot && a.Hide {
			poolHidden[a.Key] = true
		}
	}
	var rows []menuResetRow
	add := func(set map[string]bool, prefix string, restore bool, keep func(string) bool) {
		keys := make([]string, 0, len(set))
		for k := range set {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lk, known := labels[k]
			if !known {
				if e, ok := uislot.CoreMenuEntry(k); ok {
					lk, known = e.LabelKey, true
				}
			}
			if !known || !keep(k) {
				continue // a stale key: no tile to show, nothing to reset
			}
			rows = append(rows, menuResetRow{ID: prefix + k, TileKey: k, LabelKey: lk, Restore: restore})
		}
	}
	add(common.UserHiddenMenuKeys(ctx, d.Settings), menuResetHidePrefix, false, func(k string) bool { return !menuTileProtected(k) && !poolHidden[k] })
	add(common.RestoredMenuKeys(ctx, d.Settings), menuResetRestorePrefix, true, func(k string) bool { return poolHidden[k] })
	return rows
}

// reapply lists every value that differs from the template, the shop's own
// edits included (each still opt-in); otherwise only the values never set.
func planShopTypeChange(ctx context.Context, d *common.Deps, to string, reapply bool) (shopTypePlan, error) {
	p := shopTypePlan{state: d.TemplateState(ctx), newT: shopTemplateFor(d, to)}
	var err error
	if p.oldType, _, err = d.Settings.Get(ctx, common.KeyShopType); err != nil {
		return p, err
	}
	if p.oldRaw, _, err = d.Settings.Get(ctx, shoptemplate.LedgerKey); err != nil {
		return p, err
	}
	if p.oldRaw != "" {
		if err := json.Unmarshal([]byte(p.oldRaw), &p.ledger); err != nil {
			p.ledger = shoptemplate.Ledger{} // unreadable ledger: treat nothing as template-owned (safe: nothing offered over a value)
		}
	}
	keys := map[string]bool{}
	for k := range p.ledger.Seeded {
		keys[k] = true
	}
	for _, s := range p.newT.Seeds() {
		keys[s.Key] = true
	}
	// The full template (owner 2026-12-13): the new type's value for EVERY
	// template key, cloud rows over the code matrix; an unknown type has none.
	td := &shoptemplate.TypeDefaults{Values: map[string]string{}, Overridden: map[string]bool{}}
	if p.newT != nil {
		if vals, derr := d.Settings.ShopTypeDefaults(ctx, to); derr == nil {
			td.Values = vals
		}
		ov := common.OverridesDoc(ctx, d.Settings)
		for k := range td.Values {
			keys[k] = true
			if _, own := ov.Get(shopoverrides.KindSetting, k); own {
				td.Overridden[k] = true
			}
		}
	}
	p.current = make(map[string]string, len(keys))
	for k := range keys {
		v, _, err := d.Settings.Get(ctx, k)
		if err != nil {
			return p, err
		}
		p.current[k] = v
	}
	// ut-docs#7429: Items rows join the preview only with the dark switch on.
	var items *shoptemplate.ItemsDiff
	if v, _, gerr := d.Settings.Get(ctx, shoptemplate.ItemsDemotionKey); gerr == nil && shoptemplate.ItemsDemotionOn(v) {
		items = &shoptemplate.ItemsDiff{InUse: d.ItemsStayInMain(ctx)}
	}
	p.preview = shoptemplate.DiffDefaults(p.state.Effective(), p.newT, p.ledger, p.current, baseClassFor, items, td)
	if reapply && p.newT != nil {
		p.preview = p.preview.WithOwnerValues(p.newT, p.current)
	}
	if reapply && p.newT != nil && p.oldType == to {
		p.menuReset = planMenuReset(ctx, d)
	}
	// Same type and the template already applied: nothing to do unless the
	// template suggests a value this shop does not have (a shop set up before
	// the barber/salon settings existed, or one that wants its values back).
	p.noChange = p.oldType == to && (p.newT == nil || (p.state.Mode == common.TemplateActive && len(p.preview.Values) == 0 && len(p.menuReset) == 0))
	return p, nil
}

// shopTypeReviewFor is the Shop type card's "Review recommended settings"
// button: shown to a manager on the main or single till when the shop's own
// type has suggestions it never set. It never overwrites a value the shop set
// itself: the review is the same opt-in list as a type change, nothing ticked.
func shopTypeReviewFor(ctx context.Context, d *common.Deps, r *http.Request, locale, cur string) *templateTidyView {
	return shopTypeOwnTypeButton(ctx, d, r, cur, false, httpx.T(locale, "settings.shop_type.review_button"))
}

// shopTypeReapplyFor is the "Reset settings to this shop type's defaults"
// button (ut-docs#8121): the same flow as the review, but it also lists values
// the shop changed away from the template. It is always on the card while the
// shop's template is applied (an already-default shop gets a "nothing to
// reset" page), so the control is findable before it is needed.
func shopTypeReapplyFor(ctx context.Context, d *common.Deps, r *http.Request, locale, cur string) *templateTidyView {
	return shopTypeOwnTypeButton(ctx, d, r, cur, true, httpx.T(locale, "settings.shop_type.reset_button"))
}

func shopTypeOwnTypeButton(ctx context.Context, d *common.Deps, r *http.Request, cur string, reapply bool, text string) *templateTidyView {
	if cur == "" || !isValidShopType(cur) || !canPerform(d, r, "settings") || tillFollowsMain(ctx, d) {
		return nil
	}
	plan, err := planShopTypeChange(ctx, d, cur, reapply)
	if err != nil || plan.newT == nil || plan.state.Mode != common.TemplateActive {
		return nil
	}
	if !reapply && len(plan.preview.Values) == 0 {
		return nil
	}
	return &templateTidyView{Type: cur, Text: text}
}

// previewMode names the preview flavour for the same-type flows.
func previewMode(plan shopTypePlan, to string, reapply bool) string {
	switch {
	case reapply && plan.oldType == to:
		return "reapply"
	case plan.oldType == to && plan.state.Mode == common.TemplateActive:
		return "review"
	}
	return ""
}

type previewRow struct{ Key, Label string }
type previewValueRow struct{ Key, Label, Now, Suggested, NowSuggested string }

func previewLabel(locale string, it shoptemplate.PreviewItem) string {
	var (
		e  uislot.Entry
		ok bool
	)
	switch it.Kind {
	case shoptemplate.KindMenu:
		e, ok = uislot.CoreMenuEntry(it.Key)
	case shoptemplate.KindSettings:
		e, ok = uislot.CoreSettingsEntry(it.Key)
	case shoptemplate.KindItems:
		e, ok = uislot.CoreItemsEntry(it.Key)
	}
	if !ok || e.LabelKey == "" {
		return it.Key
	}
	return httpx.T(locale, e.LabelKey)
}

func seedKeyLabel(locale, key string) string {
	for _, s := range data.AgentSettings {
		if s.Key == key && s.LabelKey != "" {
			return httpx.T(locale, s.LabelKey)
		}
	}
	return key
}

func kindOf(items []shoptemplate.PreviewItem, k shoptemplate.Kind) []shoptemplate.PreviewItem {
	var out []shoptemplate.PreviewItem
	for _, it := range items {
		if it.Kind == k {
			out = append(out, it)
		}
	}
	return out
}

// itemsInCoreOrder lists Items rows the way the Items rail does
// (uislot.CoreItems order, Modifiers before Option sets; UX notes for
// ut-docs#7429), not in the diff's key order. Sorts in place.
func itemsInCoreOrder(items []shoptemplate.PreviewItem) []shoptemplate.PreviewItem {
	pos := func(key string) int {
		for i, e := range uislot.CoreItems {
			if e.Key == key {
				return i
			}
		}
		return len(uislot.CoreItems)
	}
	sort.SliceStable(items, func(a, b int) bool { return pos(items[a].Key) < pos(items[b].Key) })
	return items
}

func previewRows(locale string, items []shoptemplate.PreviewItem) []previewRow {
	out := make([]previewRow, 0, len(items))
	for _, it := range items {
		out = append(out, previewRow{Key: it.Key, Label: previewLabel(locale, it)})
	}
	return out
}

// shopTypePreviewData is the preview partial's input.
// mode is "" (a type change), "review" (own type, only never-set values) or
// "reapply" (own type, also values the shop changed).
func shopTypePreviewData(locale, from, to string, p shoptemplate.Preview, mode string, menu []menuResetRow) map[string]any {
	nowKey := "settings.template.preview.now_suggested"
	if mode == "reapply" {
		nowKey = "settings.template.preview.now_default" // reset page: Now vs Default
	}
	vals := make([]previewValueRow, 0, len(p.Values))
	for _, v := range p.Values {
		now := v.Now
		if now == "" {
			now = "—"
		}
		vals = append(vals, previewValueRow{
			Key: v.Key, Label: seedKeyLabel(locale, v.Key), Now: now, Suggested: v.Suggested,
			NowSuggested: strings.NewReplacer("{now}", now, "{suggested}", v.Suggested).Replace(httpx.T(locale, nowKey)),
		})
	}
	for _, m := range menu {
		tile := httpx.T(locale, m.LabelKey)
		label, now, def := "settings.template.preview.menu_hidden_label", "settings.template.preview.state_hidden", "settings.template.preview.state_shown"
		if m.Restore {
			label, now, def = "settings.template.preview.menu_restored_label", "settings.template.preview.state_shown", "settings.template.preview.state_hidden_by_type"
		}
		n, df := httpx.T(locale, now), httpx.T(locale, def)
		vals = append(vals, previewValueRow{
			Key: m.ID, Label: strings.ReplaceAll(httpx.T(locale, label), "{tile}", tile), Now: n, Suggested: df,
			NowSuggested: strings.NewReplacer("{now}", n, "{suggested}", df).Replace(httpx.T(locale, nowKey)),
		})
	}
	kept := make([]string, 0, len(p.Kept))
	for _, k := range p.Kept {
		kept = append(kept, seedKeyLabel(locale, k))
	}
	titleKey := "settings.template.preview.title"
	if from == to || from == "" {
		titleKey = "settings.template.preview.title_apply" // a shop that predates templates accepting its own type
	}
	switch mode {
	case "review":
		titleKey = "settings.template.preview.title_review"
	case "reapply":
		titleKey = "settings.template.preview.title_reset"
	}
	title := strings.NewReplacer("{from}", orDash(shopTypeLabel(locale, from)), "{to}", orDash(shopTypeLabel(locale, to))).Replace(httpx.T(locale, titleKey))
	return map[string]any{
		"To": to, "Title": title,
		"ShownMenu": previewRows(locale, kindOf(p.Shown, shoptemplate.KindMenu)), "ShownSettings": previewRows(locale, kindOf(p.Shown, shoptemplate.KindSettings)),
		"Hidden":     previewRows(locale, append(kindOf(p.Hidden, shoptemplate.KindMenu), kindOf(p.Hidden, shoptemplate.KindSettings)...)),
		"ShownItems": previewRows(locale, itemsInCoreOrder(kindOf(p.Shown, shoptemplate.KindItems))), "HiddenItems": previewRows(locale, itemsInCoreOrder(kindOf(p.Hidden, shoptemplate.KindItems))),
		"Values": vals, "Kept": kept, "KeptHead": firstN(kept, 3), "KeptRest": restAfter(kept, 3),
		"KeptMore":  strings.ReplaceAll(httpx.T(locale, "settings.template.preview.kept_count"), "{count}", strconv.Itoa(len(restAfter(kept, 3)))),
		"LabelOnly": p.LabelOnly() && mode != "reapply",
		"Review":    mode != "", "Reapply": mode == "reapply", "NothingToReset": mode == "reapply" && len(vals) == 0,
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func firstN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func restAfter(s []string, n int) []string {
	if len(s) <= n {
		return nil
	}
	return s[n:]
}

// shopTypeFragmentError answers an htmx fragment with a role=alert line and
// the given status (app.js force-swaps a text/html 4xx into the hx-target).
func shopTypeFragmentError(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<p class="login-error" role="alert">%s</p>`, html.EscapeString(text))
}

// shopTypeMainOnly refuses on a till that follows a main till (409 + the
// lock text naming the main till). Reports whether the request may go on.
func shopTypeMainOnly(w http.ResponseWriter, r *http.Request, d *common.Deps) bool {
	if !tillFollowsMain(r.Context(), d) {
		return true
	}
	shopTypeFragmentError(w, http.StatusConflict, shopTypeSatelliteText(r.Context(), d, httpx.RequestLocale(r)))
	return false
}

// shopTypeWrites builds the one transaction of a type change: the type, the
// ledger of what the template wrote, the menu amendments and the undo record
// (shared by the Settings change and the my. change that arrives at check-in).
func shopTypeWrites(plan shopTypePlan, v string, reapply bool, applied, prev, menuApplied, menuPrev map[string]string) (map[string]string, shoptemplate.Undo) {
	writes := map[string]string{common.KeyShopType: v}
	for k, val := range applied {
		writes[k] = val
	}
	ledgerRaw := ""
	if plan.newT != nil {
		seeded := map[string]string{}
		for k, val := range plan.ledger.Seeded { // still exactly what the template wrote: stays template-owned
			if _, replaced := applied[k]; !replaced && plan.current[k] == val {
				seeded[k] = val
			}
		}
		for k, val := range applied {
			seeded[k] = val
		}
		b, _ := json.Marshal(shoptemplate.Ledger{ID: plan.newT.ID(), Version: plan.newT.Version(), Seeded: seeded, At: time.Now().UTC().Format(time.RFC3339)})
		ledgerRaw = string(b)
	}
	writes[shoptemplate.LedgerKey] = ledgerRaw
	undoApplied, undoPrev := map[string]string{}, map[string]string{}
	for k, val := range applied {
		undoApplied[k], undoPrev[k] = val, prev[k]
	}
	for k, val := range menuApplied {
		writes[k] = val
		undoApplied[k], undoPrev[k] = val, menuPrev[k]
	}
	undoRec := shoptemplate.NewUndo(v, plan.oldType, plan.oldRaw, undoApplied, undoPrev, time.Now())
	undoRec.Reset = reapply && plan.oldType == v
	writes[shoptemplate.UndoKey] = undoRec.Encode()
	return writes, undoRec
}

func registerShopTypeChange(mux *http.ServeMux, d *common.Deps, posRepo *data.POSRepo) {
	// gate: a manager (cashier 403 on every one of these, hidden AND refused).
	gate := func(w http.ResponseWriter, r *http.Request) bool {
		return requirePage(d, w, r, "settings") && shopTypeMainOnly(w, r, d)
	}

	mux.HandleFunc("GET /api/settings/shop-type/panel", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		httpx.RenderPartial("ui/partials/shop_type_panel.html", shopTypePanelFor(r.Context(), d, r, locale))(w, r)
	})

	registerTemplateOffer(mux, d)

	mux.HandleFunc("GET /api/settings/shop-type/pick", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		cur, _, _ := d.Settings.Get(r.Context(), common.KeyShopType)
		// RenderBlock: the pick step includes the shared tile partial by name.
		httpx.RenderBlock("ui/partials/shop_type_pick.html", "shop_type_pick.html", map[string]any{
			"Tiles": shopTypeTiles(d, locale, cur),
		})(w, r)
	})

	mux.HandleFunc("GET /api/settings/shop-type/preview", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		to := strings.TrimSpace(r.URL.Query().Get("to"))
		if to == "" || !isValidShopType(to) {
			http.Error(w, "unknown shop type", http.StatusBadRequest)
			return
		}
		reapply := r.URL.Query().Get("reapply") == "1"
		plan, err := planShopTypeChange(r.Context(), d, to, reapply)
		if err != nil {
			logging.L().Errorf("shop type preview: %v", err)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			httpx.RenderPartial("ui/partials/shop_type_preview.html", map[string]any{"To": to, "Error": true})(w, r)
			return
		}
		httpx.RenderPartial("ui/partials/shop_type_preview.html", shopTypePreviewData(locale, plan.oldType, to, plan.preview, previewMode(plan, to, reapply), plan.menuReset))(w, r)
	})

	// Confirm. Accepts `to` (the preview's form) or the older `shop_type`
	// field; an empty value clears the type. apply_values[] are the keys the
	// manager ticked; only those the server's own diff offers are written.
	mux.HandleFunc("POST /api/settings/shop-type", func(w http.ResponseWriter, r *http.Request) {
		// Validate BEFORE the elevation gate (ut-docs#557 convention) — a
		// bad shop type 400s without burning an approver's live PIN entry.
		_ = r.ParseForm()
		raw := r.Form.Get("shop_type")
		if _, ok := r.Form["to"]; ok {
			raw = r.Form.Get("to")
		}
		v := strings.TrimSpace(raw)
		if v != "" && !isValidShopType(v) {
			http.Error(w, "unknown shop type", http.StatusBadRequest)
			return
		}
		if !shopTypeMainOnly(w, r, d) {
			return
		}
		ticked := r.Form["apply_values[]"]
		reapply := r.Form.Get("reapply") == "1"
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			hidden := []elevationHiddenField{{Name: "to", Value: v}}
			if reapply {
				hidden = append(hidden, elevationHiddenField{Name: "reapply", Value: "1"})
			}
			for _, k := range ticked {
				hidden = append(hidden, elevationHiddenField{Name: "apply_values[]", Value: k})
			}
			renderElevationPrompt(w, r, "/api/settings/shop-type", shopTypeMsgTarget,
				fmt.Sprintf(httpx.T(locale, "elevation.summary.shop_type"), orDash(shopTypeLabel(locale, v))),
				hidden, elev)
			return
		}
		locale := httpx.RequestLocale(r)
		plan, err := planShopTypeChange(r.Context(), d, v, reapply)
		if err != nil {
			logging.L().Errorf("shop type change: plan: %v", err)
			shopTypeFragmentError(w, http.StatusInternalServerError, httpx.T(locale, "settings.template.preview.apply_error"))
			return
		}
		if plan.noChange {
			// A double tap (or a retry): the first call already did it.
			w.Header().Set("HX-Redirect", shopTypeSettingsPath)
			settingsRespondSaved(w, r, elev)
			return
		}

		// Only keys the diff itself offers, never what the form names.
		offered := map[string]string{}
		for _, vc := range plan.preview.Values {
			offered[vc.Key] = vc.Suggested
		}
		applied, prev := map[string]string{}, map[string]string{}
		if plan.oldType != v && plan.newT != nil {
			// A real type change takes every value of the new type that the
			// shop does not own (owner 2026-12-13); the shop's own values stay.
			for k, sv := range offered {
				applied[k], prev[k] = sv, plan.current[k]
			}
		} else {
			for _, k := range ticked {
				if sv, ok := offered[k]; ok {
					applied[k], prev[k] = sv, plan.current[k]
				}
			}
		}

		// Menu rows of a reset: only the tiles the plan itself offers.
		menuApplied, menuPrev := map[string]string{}, map[string]string{}
		if len(plan.menuReset) > 0 {
			tickedSet := map[string]bool{}
			for _, k := range ticked {
				tickedSet[k] = true
			}
			doc := common.OverridesDoc(r.Context(), d.Settings)
			oldDoc, _, _ := d.Settings.Get(r.Context(), shopoverrides.Key)
			changed := false
			for _, m := range plan.menuReset {
				if tickedSet[m.ID] && doc.Clear(shopoverrides.KindMenu, m.TileKey) {
					changed = true
				}
			}
			if changed {
				menuApplied[shopoverrides.Key], menuPrev[shopoverrides.Key] = doc.Encode(), oldDoc
			}
		}
		if plan.oldType == v && plan.state.Mode == common.TemplateActive && len(applied) == 0 && len(menuApplied) == 0 {
			// A review or re-apply of the shop's own type with nothing ticked:
			// nothing to write, and no 7 day undo record for a change that
			// changed nothing.
			w.Header().Set("HX-Redirect", shopTypeSettingsPath)
			settingsRespondSaved(w, r, elev)
			return
		}

		writes, _ := shopTypeWrites(plan, v, reapply, applied, prev, menuApplied, menuPrev)

		// main/single till only (shopTypeMainOnly above), one transaction.
		cc := data.ChangeContext{Source: data.ChangeSourceShopTypeApply, GroupID: data.NewChangeGroupID(), Origin: data.OriginDefault}
		if reapply && plan.oldType == v {
			cc.Source = data.ChangeSourceReset
		}
		if plan.newT != nil {
			cc.TemplateID, cc.TemplateVersion = plan.newT.ID(), plan.newT.Version()
		}
		if err := d.Settings.SetMany(data.WithChange(r.Context(), cc), writes); err != nil { // settings-write:allow shop type change on the main/single till (S7), PIN-elevated and audited below
			logging.L().Errorf("shop type change: write: %v", err)
			shopTypeFragmentError(w, http.StatusInternalServerError, httpx.T(locale, "settings.template.preview.apply_error"))
			return
		}
		d.ReloadTemplate(r.Context())
		if len(menuApplied) > 0 {
			d.ReloadMenuAmendments(r.Context())
		}
		republishSeededState(r.Context(), d) // ticked stock/strip values reach live state (ut-docs#7908)
		if val, ok := applied[data.OrderTypePromptModeKey]; ok {
			httpx.InitOrderTypePromptMode(val)
		}
		keys := make([]string, 0, len(applied))
		for k := range applied {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		settingsAudit(r, posRepo, elev, "settings", common.KeyShopType, "shop_type_changed",
			map[string]any{"shop_type": v, "from": plan.oldType, "values": keys})
		w.Header().Set("HX-Redirect", shopTypeSettingsPath)
		settingsRespondSaved(w, r, elev)
	})

	mux.HandleFunc("POST /api/settings/shop-type/undo", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		_ = r.ParseForm()
		locale := httpx.RequestLocale(r)
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/shop-type/undo", "#shop-type-undo-msg",
				httpx.T(locale, "settings.template.undo.undo"), nil, elev)
			return
		}
		raw, _, err := d.Settings.Get(r.Context(), shoptemplate.UndoKey)
		u, ok := shoptemplate.ParseUndo(raw, time.Now())
		cur, _, _ := d.Settings.Get(r.Context(), common.KeyShopType)
		if err != nil || !ok || cur != u.ToType {
			shopTypeFragmentError(w, http.StatusConflict, httpx.T(locale, "settings.template.undo.error"))
			return
		}
		writes := map[string]string{
			common.KeyShopType:     u.PrevType,
			shoptemplate.LedgerKey: u.PrevLedger,
			shoptemplate.UndoKey:   "",
		}
		left := 0
		for k, applied := range u.Applied {
			if !shoptemplate.IsSeedable(k) && !isMenuResetKey(k) {
				continue // the stored undo record is data: only a seedable key or a Menu reset key is ever written back
			}
			now, _, _ := d.Settings.Get(r.Context(), k)
			if now == applied {
				writes[k] = u.Prev[k]
			} else {
				left++ // edited since: the owner's value stays
			}
		}
		undoGroup := data.NewChangeGroupID()
		if err := d.Settings.SetMany(data.WithChange(r.Context(), data.ChangeContext{Source: data.ChangeSourceUndo, GroupID: undoGroup}), writes); err != nil { // settings-write:allow undo of a shop type change (main/single till, PIN-elevated, audited)
			logging.L().Errorf("shop type undo: write: %v", err)
			shopTypeFragmentError(w, http.StatusInternalServerError, httpx.T(locale, "settings.template.undo.error"))
			return
		}
		linkTypeChangeUndone(r.Context(), d, undoGroup)
		d.ReloadTemplate(r.Context())
		d.ReloadMenuAmendments(r.Context())
		republishSeededState(r.Context(), d) // restored stock/strip values reach live state (ut-docs#7908)
		// A key restored to its pre-change "unset" value falls back to the
		// default in live state (republishSeededState skips an empty row).
		if v, ok := writes[common.KeyAllowNegativeInventory]; ok && v == "" {
			d.UpdateState(func(st *common.RuntimeState) { st.AllowNegativeInventory = false })
		}
		if v, ok := writes[common.KeyBrowsingMode]; ok && strings.TrimSpace(v) == "" {
			d.UpdateState(func(st *common.RuntimeState) { st.BrowsingMode = common.DefaultBrowsingMode })
		}
		if val, ok := writes[data.OrderTypePromptModeKey]; ok {
			httpx.InitOrderTypePromptMode(val) // "" (the pre-change unset value) falls back to "top", as at boot
		}
		settingsAudit(r, posRepo, elev, "settings", common.KeyShopType, "shop_type_undone",
			map[string]any{"shop_type": u.PrevType, "from": u.ToType, "left_alone": left})
		same := ""
		if u.PrevType == u.ToType {
			same = "&same_type=1"
			if u.Reset {
				same = "&same_type=reset"
			}
		}
		w.Header().Set("HX-Redirect", shopTypeSettingsPath+"?shop_type_undone="+strconv.Itoa(left)+same)
		settingsRespondSaved(w, r, elev)
	})

	mux.HandleFunc("POST /api/settings/shop-type/dismiss-banner", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		// Dismiss only hides the banner: the record keeps its 7 days (ut-docs#7193).
		if u, ok := shopTypeLiveUndo(d, r); ok && !u.Dismissed {
			u.Dismissed = true
			if err := d.Settings.Set(r.Context(), shoptemplate.UndoKey, u.Encode()); err != nil { // settings-write:allow mark the undo banner dismissed, record kept (main/single till only, gated above)
				shopTypeFragmentError(w, http.StatusInternalServerError, httpx.T(httpx.RequestLocale(r), "settings.template.undo.error"))
				return
			}
		}
		// The strip is swapped away (nothing in the main content); the Shop type
		// card's Undo slot is filled out of band so Undo shows without a reload.
		// htmx 1.9.12 logs a console error for an out-of-band target that is not in
		// the page, and /menu has no card: send the slot only from the Settings page
		// (no HX-Current-URL, e.g. a plain post, keeps it).
		if cur := r.Header.Get("HX-Current-URL"); cur != "" {
			if cu, err := url.Parse(cur); err != nil || cu.Path != shopTypeSettingsPath {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK) // empty body: htmx swaps the strip away
				return
			}
		}
		slot := shopTypeUndoSlotView{OOB: true}
		if u, ok := shopTypeLiveUndo(d, r); ok && u.Dismissed {
			slot.Undo = shopTypeUndoCardView(httpx.RequestLocale(r), u)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		httpx.RenderPartial("ui/partials/shop_type_undo_slot.html", slot)(w, r)
	})
}

// linkTypeChangeUndone marks the newest shop type apply / reset rows of the
// keys the undo just wrote as undone (their Recent changes lines show "Undone").
func linkTypeChangeUndone(ctx context.Context, d *common.Deps, undoGroup string) {
	undoRows, err := d.Settings.ChangeLogGroup(ctx, undoGroup)
	if err != nil || len(undoRows) == 0 {
		return
	}
	recent, err := d.Settings.ChangeLogSince(ctx, time.Now().Add(-recentChangesDays*24*time.Hour), recentChangesLimit)
	if err != nil {
		return
	}
	for _, u := range undoRows {
		for _, row := range recent { // newest first
			if row.GroupID != undoGroup && row.UndoneBy == "" && row.Kind == u.Kind && row.Key == u.Key &&
				(row.Source == data.ChangeSourceShopTypeApply || row.Source == data.ChangeSourceReset) {
				_ = d.Settings.MarkChangeUndone(ctx, row.EntryID, u.EntryID)
				break
			}
		}
	}
}

// applyShopTypeFromCloud moves this shop to a type chosen in my. (arrives at
// check-in as the save_shop_details directive): the same re-sync as the
// Settings change, every value the shop does not own moves to the new type's
// column, logged as ONE group so "Undo all" restores it. An unknown type or the
// type already in force changes nothing. Main or standalone till only.
func applyShopTypeFromCloud(ctx context.Context, d *common.Deps, to string) (changed bool, err error) {
	to = strings.TrimSpace(to)
	if to == "" || !isValidShopType(to) || d.SyncPrimaryURL(ctx) != "" {
		return false, nil
	}
	plan, err := planShopTypeChange(ctx, d, to, false)
	if err != nil || plan.newT == nil || plan.oldType == to {
		return false, err
	}
	applied, prev := map[string]string{}, map[string]string{}
	for _, vc := range plan.preview.Values {
		applied[vc.Key], prev[vc.Key] = vc.Suggested, plan.current[vc.Key]
	}
	writes, _ := shopTypeWrites(plan, to, false, applied, prev, map[string]string{}, map[string]string{})
	cc := data.ChangeContext{Source: data.ChangeSourceShopTypeApply, GroupID: data.NewChangeGroupID(), Origin: data.OriginDefault,
		TemplateID: plan.newT.ID(), TemplateVersion: plan.newT.Version()}
	if err := d.Settings.SetMany(data.WithChange(ctx, cc), writes); err != nil { // settings-write:allow my. shop type change, main/single till only (checked above)
		return false, err
	}
	d.ReloadTemplate(ctx)
	republishSeededState(ctx, d)
	if val, ok := applied[data.OrderTypePromptModeKey]; ok {
		httpx.InitOrderTypePromptMode(val)
	}
	return true, nil
}
