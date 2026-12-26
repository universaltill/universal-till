package pluginview

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"html/template"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
)

// View is the render model web/ui/partials/pluginview/*.html draws: every
// Text already resolved (key through the locale, literal as-is) and every
// number/amount already formatted — plain strings html/template escapes.
type View struct {
	Title      string
	Components []ViewComponent
	// RefreshS: the document asks to be re-asked every RefreshS seconds
	// (0 = never), see Document.Refresh.
	RefreshS int
	// Seen is the view's Fingerprint, set by Seal (never part of it).
	Seen string
}

// Seal records the view's fingerprint in Seen. Call it once the view is
// fully resolved (confirms, before any heading default), the same way on
// every path that draws or re-asks the view, so two draws of one document
// carry one value.
func (v *View) Seal() {
	v.Seen = ""
	v.Seen = v.Fingerprint()
}

// ViewApprove is a button's or form's manager-PIN request as drawn: the
// dialog's summary line and up to two context lines, already resolved.
type ViewApprove struct {
	Summary string
	Context []string
}

// Approvals is every action of the view that asks a manager PIN, by action
// name. Core remembers it per entry (it decides, at post time, which actions
// must carry an approval) and never trusts the post to say so.
func (v View) Approvals() map[string]ViewApprove {
	var out map[string]ViewApprove
	for _, c := range v.Components {
		if c.Approve == nil || c.Action == "" {
			continue
		}
		if out == nil {
			out = map[string]ViewApprove{}
		}
		out[c.Action] = *c.Approve
	}
	return out
}

// Fingerprint identifies what the view draws, so a refresh that finds the
// same value can answer "no change" and leave the screen, focus and screen
// reader alone.
func (v View) Fingerprint() string {
	v.Seen = ""
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	h := fnv.New64a()
	_, _ = h.Write(b)
	return strconv.FormatUint(h.Sum64(), 36)
}

// ViewComponent is one rendered component; only the fields of its Type are
// set.
type ViewComponent struct {
	Type string
	// heading, text, notice, empty_state body
	Text  string
	Level string // notice: info|warn|error
	Tiles []ViewTile
	// table
	Columns []ViewColumn
	Rows    [][]ViewCell
	// RowAction is the table's per-row button (ut-docs#7468); RowKeys and
	// RowNames are parallel to Rows ("" key = no button on that row; the
	// name is the button's accessible name). All empty without a row action.
	RowAction *ViewRowAction
	RowKeys   []string
	RowNames  []string
	// list (Plain: no bullets; Icons parallel to Items, plain only)
	Items []string
	Plain bool
	Icons []string
	// heading extras (actions.go)
	Subtitle, Chip string
	Tone           int
	// actions (ut-docs#8451)
	Actions *ViewActions
	// empty_state
	Title string
	// button / empty_state action / form
	Action string
	Label  string
	Style  string
	Submit string
	Fields []ViewField
	// Approve: this button/form asks a manager PIN first (nil: no).
	Approve *ViewApprove
	// Multipart: the form has a file field, so it posts
	// multipart/form-data (ut-docs#3793).
	Multipart bool
	// suggestions (ut-docs#3873)
	Suggestions []ViewSuggestion
	// qr (ut-docs#3874): a PNG data URI core encoded from the plugin's
	// data (never a plugin-supplied URL), its alt text, and the caption in
	// Label.
	QR     template.URL
	QRSize int // the image's edge in pixels
	Alt    string
	// link: the validated https URL (Label is the button's text).
	Href string
	// wizard_step (ut-docs#3874): Text is "Step n of m".
	Steps []ViewStep
	// table paging (ut-docs#3874)
	Paging *ViewPaging
	// confirm (ut-docs#2838): the proposal id; Confirm is core's own card,
	// filled by ResolveConfirms (nil: no longer valid).
	Proposal string
	Confirm  *ViewConfirm
	// item_list (ut-docs#4128): the ids and gap mask the plugin named;
	// ItemList is core's own drawing, filled by ResolveItemLists (nil:
	// nothing is drawn).
	ItemIDs  []string
	Missing  int
	ItemList *ViewItemList
	// chat (ut-docs#4132)
	Chat *ViewChat
	// calendar components (ADR-0121 s7 addendum 2026-12-17, timegrid.go)
	Toolbar   *ViewToolbar
	TimeGrid  *ViewTimeGrid
	MonthGrid *ViewMonthGrid
}

// ViewRowAction is a table's row button as drawn. Confirm "" = no
// confirmation step; a danger action always has one.
type ViewRowAction struct{ Action, Label, Style, Confirm string }

// ViewConfirm is core's confirm card for one AI-agent proposal: every
// string comes from core (the action's translated name, the formatted
// before/after values), none from the plugin.
type ViewConfirm struct {
	ID           string
	Title        string
	Rows         []ViewConfirmRow
	ConfirmLabel string
}

// ViewConfirmRow is one before/after row.
type ViewConfirmRow struct{ Item, Field, Before, After string }

// ResolveConfirms fills each confirm component's card through resolve
// (core's proposal store, bound to the signed-in operator); resolve
// returns nil for an unknown, expired or someone else's proposal.
func (v *View) ResolveConfirms(resolve func(id string) *ViewConfirm) {
	for i := range v.Components {
		if c := &v.Components[i]; c.Type == "confirm" && resolve != nil {
			c.Confirm = resolve(c.Proposal)
		}
	}
}

// ViewItemList is core's drawing of an item_list: every field comes from
// core's database or routes, none from the plugin.
type ViewItemList struct {
	Items []ViewListedItem
	// CatalogURL is the catalogue filtered like the list ("" = none).
	CatalogURL string
}

// ViewListedItem is one item: Thumb is a /public/ path ("" = no photo).
type ViewListedItem struct{ Name, EditURL, Thumb string }

// ResolveItemLists fills each item_list through resolve (core's catalogue,
// for the signed-in operator); nil draws nothing.
func (v *View) ResolveItemLists(resolve func(ids []string, missing int) *ViewItemList) {
	for i := range v.Components {
		if c := &v.Components[i]; c.Type == "item_list" && resolve != nil {
			c.ItemList = resolve(c.ItemIDs, c.Missing)
		}
	}
}

// ViewStep is one wizard step; State is done, current or upcoming.
type ViewStep struct{ Label, State string }

// ViewPaging is a paged table's indicator ("Page n of m") and, once
// View.LinkPaging ran, its Previous/Next links ("" = none).
type ViewPaging struct {
	Param            string
	Page, Pages      int64 // Pages 0: unknown total
	HasNext          bool
	Text             string
	PrevURL, NextURL string
	// Target is the content slot panel the links swap into ("" = plain page
	// links, ut-docs#4114).
	Target string
	// PosID is the id of this table's page indicator in a panel: one per
	// table, so focus and aria-describedby never reach another table's.
	PosID string
}

// qrModulePixels: a negative size makes go-qrcode draw each module this
// many pixels wide, so even a 1024-byte code (109 modules) scans cleanly;
// the image is drawn at its own size, shrunk only to fit a narrow screen.
const qrModulePixels = -4

type ViewTile struct{ Label, Value string }

type ViewColumn struct{ Label, Kind string }

type ViewCell struct{ Value, Kind string }

type ViewOption struct {
	Value, Label string
	Selected     bool
}

type ViewField struct {
	Name, Label, Kind string
	Required          bool
	Value             string
	Checked           bool
	Options           []ViewOption
	// a number field's stepper (Field.Step, Min, Max, Presets)
	Step     int
	Min, Max *int
	Presets  []int
	// A customer field (owner 2026-12-16): Query opens the search; Value is
	// the chosen id. The page layer (pages.resolveCustomerFields) fills
	// CustomerName/CustomerTail for a chosen id (and clears an id that names
	// nobody), CanAdd (the operator may add a customer here) and Manager
	// (the offers tick is shown).
	Query                      string
	CustomerName, CustomerTail string
	CanAdd, Manager            bool
}

// Stepper reports whether a number field is drawn with -/+ buttons or
// quick values.
func (f ViewField) Stepper() bool { return f.Kind == "number" && (f.Step > 0 || len(f.Presets) > 0) }

// Prepare resolves d for locale.
func (d *Document) Prepare(locale string) View {
	t := func(x Text) string {
		if x.Literal != nil {
			return *x.Literal
		}
		return httpx.T(locale, x.Key)
	}
	cell := func(c Cell) string {
		switch c.Kind {
		case "text":
			return c.Text
		case "number":
			return httpx.FormatDecimal(c.Number, locale)
		case "money":
			return httpx.FormatMoneyIn(money.FromMinor(c.Money.Minor).Minor(), c.Money.Currency, locale)
		}
		return ""
	}
	var v View
	if d.Title != nil {
		v.Title = t(*d.Title)
	}
	if d.Refresh != nil {
		v.RefreshS = d.Refresh.EverySeconds
	}
	for ci, c := range d.Components {
		vc := ViewComponent{Type: c.Type}
		switch c.Type {
		case "heading":
			vc.Text = t(c.Heading.Text)
			if h := c.Heading; h.Subtitle != nil {
				vc.Subtitle = t(*h.Subtitle)
			}
			if h := c.Heading; h.Chip != nil {
				vc.Chip = t(*h.Chip)
			}
			vc.Tone = c.Heading.Tone
		case "text":
			vc.Text = t(c.Text.Text)
		case "notice":
			vc.Level, vc.Text = c.Notice.Level, t(c.Notice.Text)
		case "stat_tiles":
			for _, tl := range c.StatTiles.Tiles {
				vc.Tiles = append(vc.Tiles, ViewTile{Label: t(tl.Label), Value: cell(tl.Value)})
			}
		case "table":
			for _, col := range c.Table.Columns {
				vc.Columns = append(vc.Columns, ViewColumn{Label: t(col.Label), Kind: col.Kind})
			}
			for _, row := range c.Table.Rows {
				r := make([]ViewCell, len(row))
				for i, cl := range row {
					r[i] = ViewCell{Value: cell(cl), Kind: c.Table.Columns[i].Kind}
				}
				vc.Rows = append(vc.Rows, r)
			}
			if ra := c.Table.RowAction; ra != nil {
				vc.RowAction = &ViewRowAction{Action: ra.Action, Label: t(ra.Label), Style: ra.Style}
				if ra.Confirm != nil {
					vc.RowAction.Confirm = t(*ra.Confirm)
				}
				nameFmt := httpx.T(locale, "plugin.view.row_action_name")
				for i, k := range c.Table.RowKeys {
					key, name := "", ""
					if k != nil {
						key, name = *k, vc.RowAction.Label
						// "<label>: <first text cell>", so twelve identical
						// buttons are told apart by a screen reader.
						for _, cl := range vc.Rows[i] {
							if cl.Kind == "text" && cl.Value != "" {
								name = fmt.Sprintf(nameFmt, vc.RowAction.Label, cl.Value)
								break
							}
						}
					}
					vc.RowKeys = append(vc.RowKeys, key)
					vc.RowNames = append(vc.RowNames, name)
				}
			}
		case "list":
			for _, it := range c.List.Items {
				vc.Items = append(vc.Items, t(it))
			}
			vc.Plain = c.List.Plain
			vc.Icons = c.List.Icons
		case "actions":
			vc.Actions = prepareActions(c.Actions, t)
		case "empty_state":
			vc.Title = t(c.EmptyState.Title)
			if c.EmptyState.Body != nil {
				vc.Text = t(*c.EmptyState.Body)
			}
			if a := c.EmptyState.Action; a != nil {
				vc.Action, vc.Label = a.Action, t(a.Label)
			}
		case "button":
			vc.Action, vc.Label, vc.Style = c.Button.Action, t(c.Button.Label), c.Button.Style
			if vc.Style == "" {
				vc.Style = "primary"
			}
			vc.Approve = prepareApprove(c.Button.Approval, t)
		case "form":
			vc.Action, vc.Submit = c.Form.Action, t(c.Form.Submit)
			vc.Approve = prepareApprove(c.Form.Approval, t)
			for _, f := range c.Form.Fields {
				vc.Fields = append(vc.Fields, prepareField(f, t, locale))
				if f.Kind == "file" {
					vc.Multipart = true
				}
			}
		case "suggestions":
			vc.Suggestions = prepareSuggestions(c.Suggestions, t)
		case "qr":
			// Encoded by the validator (never re-encoded per draw).
			vc.QR = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(c.QR.png))
			vc.QRSize = pngWidth(c.QR.png)
			vc.Alt = httpx.T(locale, "plugin.view.qr_alt")
			if c.QR.Label != nil {
				vc.Label = t(*c.QR.Label)
			}
		case "link":
			vc.Href, vc.Label = c.Link.Href, t(c.Link.Label)
		case "confirm":
			vc.Proposal = c.Confirm.Proposal
		case "item_list":
			vc.ItemIDs = c.ItemList.Items
			vc.Missing = c.ItemList.Missing
		case "chat":
			vc.Chat = prepareChat(c.Chat, locale, t)
		case "toolbar":
			vc.Toolbar = prepareToolbar(c.Toolbar, t)

		case "time_grid":
			// side_panel only means something when components follow it.
			vc.TimeGrid = prepareTimeGrid(c.TimeGrid, t, c.TimeGrid.SidePanel && ci < len(d.Components)-1)
		case "month_grid":
			vc.MonthGrid = prepareMonthGrid(c.MonthGrid, t)
		case "wizard_step":
			w := c.WizardStep
			for i, st := range w.Steps {
				state := "upcoming"
				switch {
				case i+1 < w.Current:
					state = "done"
				case i+1 == w.Current:
					state = "current"
				}
				vc.Steps = append(vc.Steps, ViewStep{Label: t(st), State: state})
			}
			vc.Text = fmt.Sprintf(httpx.T(locale, "plugin.view.wizard_step_of"), localNumber(int64(w.Current), locale), localNumber(int64(len(w.Steps)), locale))
		}
		if c.Type == "table" && c.Table.Paging != nil {
			vc.Paging = preparePaging(c.Table.Paging, locale)
		}
		v.Components = append(v.Components, vc)
	}
	return v
}

func prepareField(f Field, t func(Text) string, locale string) ViewField {
	vf := ViewField{Name: f.Name, Label: t(f.Label), Kind: f.Kind, Required: f.Required,
		Step: f.Step, Min: f.Min, Max: f.Max, Presets: f.Presets}
	hasValue := len(f.Value) > 0 && string(f.Value) != "null"
	switch f.Kind {
	case "text", "number", "select", "date", "customer":
		if hasValue {
			_ = json.Unmarshal(f.Value, &vf.Value)
		}
		vf.Query = f.Query
	case "money":
		if hasValue {
			var n int64
			if json.Unmarshal(f.Value, &n) == nil {
				// Latin digits, the locale's decimal separator: the field is
				// read back with ParseMoneyMajorIn in the same locale, and its
				// pattern ({{ moneypatternlocal }}) is bound to it too.
				vf.Value = httpx.LocalizeMajor(httpx.FormatMajorPlain(money.FromMinor(n).Minor(), httpx.ActiveCurrency().Decimals), locale)
			}
		}
	case "toggle":
		if hasValue {
			_ = json.Unmarshal(f.Value, &vf.Checked)
		}
	case "secret", "file":
		// Never pre-filled (the validator refuses a value anyway).
	}
	for _, o := range f.Options {
		vf.Options = append(vf.Options, ViewOption{Value: o.Value, Label: t(o.Label), Selected: o.Value == vf.Value})
	}
	return vf
}

// Refill writes an operator's posted values back into the form whose
// Action is action, so a failed action re-shows what they typed (no-JS
// path, ut-docs#3879). posted is the raw form post (name -> values), read
// as typed — money and number too, even if invalid. A field the post does
// not name keeps the plugin's value, except a toggle: an unchecked box is
// never posted, so absent means off. A select only takes a value one of
// its options has. Secret and file fields are never refilled.
func (v *View) Refill(action string, posted map[string][]string) {
	if posted == nil {
		return
	}
	for ci := range v.Components {
		c := &v.Components[ci]
		if c.Type == "chat" && c.Chat != nil && c.Chat.Action == action {
			// ut-docs#4132: the question the operator typed.
			if q := posted["question"]; len(q) > 0 {
				c.Chat.Question = q[0]
			}
			continue
		}
		if c.Type != "form" || c.Action != action {
			continue
		}
		for fi := range c.Fields {
			refillField(&c.Fields[fi], posted)
		}
	}
}

func refillField(f *ViewField, posted map[string][]string) {
	vals, ok := posted[f.Name]
	val := ""
	if ok && len(vals) > 0 {
		val = vals[0]
	}
	switch f.Kind {
	case "toggle":
		f.Checked = val == "true"
	case "text", "number", "money", "date", "customer":
		if ok {
			f.Value = val
		}
	case "select":
		if !ok {
			return
		}
		known := false
		for _, o := range f.Options {
			known = known || o.Value == val
		}
		if !known {
			return
		}
		f.Value = val
		for i := range f.Options {
			f.Options[i].Selected = f.Options[i].Value == val
		}
	}
	// secret, file: never written back into the page.
}

// localNumber is n in the locale's digits and grouping.
func localNumber(n int64, locale string) string {
	return httpx.FormatDecimal(strconv.FormatInt(n, 10), locale)
}

func preparePaging(p *Paging, locale string) *ViewPaging {
	vp := &ViewPaging{Param: p.ParamName(), Page: p.Page}
	if p.Pages != nil {
		vp.Pages = *p.Pages
		vp.HasNext = p.Page < *p.Pages
		vp.Text = fmt.Sprintf(httpx.T(locale, "plugin.view.page_n_of"), localNumber(p.Page, locale), localNumber(*p.Pages, locale))
	} else {
		vp.HasNext = *p.HasNext
		vp.Text = fmt.Sprintf(httpx.T(locale, "plugin.view.page_n"), localNumber(p.Page, locale))
	}
	return vp
}

// SlotParam is the params key core sets to a content slot panel's slot
// (ut-docs#3872); a panel's paging link always keeps it (ut-docs#4114).
const SlotParam = "slot"

// LinkPaging gives every paged table its Previous/Next links: route (the
// entry's own) with params (the query the view was asked with, already
// bounded by the caller) and the table's own param set to the page
// before/after. A view drawn where a link has nowhere to go (the read-only
// setup wizard, the overlay, an action's answer in a panel) skips this and
// shows the indicator alone; a content slot panel uses LinkPagingPanel.
//
// A link never carries a reserved "_" key (core's own, such as the job
// poll's _job) and holds at most MaxParams keys: the table's param plus
// the first MaxParams-1 others by sorted key, so the next ask still
// forwards the page.
func (v *View) LinkPaging(route string, params map[string]string) {
	v.linkPaging(route, params, nil, "")
}

// LinkPagingPanel is LinkPaging for a table in content slot panel target
// of slot (ut-docs#4114): the links carry params (the host query the panel
// was asked with) plus core's "slot", and htmx swaps the answer into the
// panel. A table whose own param is "slot" gets the indicator alone.
func (v *View) LinkPagingPanel(route string, params map[string]string, slot, target string) {
	v.linkPaging(route, params, map[string]string{SlotParam: slot}, target)
}

func (v *View) linkPaging(route string, params, pinned map[string]string, target string) {
	v.linkCalendar(route)
	link := func(param string, page int64) string {
		keys := make([]string, 0, len(params))
		for k := range params {
			if _, pin := pinned[k]; k != param && !pin && k != "" && !strings.HasPrefix(k, "_") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if room := MaxParams - 1 - len(pinned); len(keys) > room {
			keys = keys[:room]
		}
		q := url.Values{}
		for _, k := range keys {
			q.Set(k, params[k])
		}
		for k, val := range pinned {
			q.Set(k, val)
		}
		q.Set(param, strconv.FormatInt(page, 10))
		u := url.URL{Path: route, RawQuery: q.Encode()}
		return u.String()
	}
	for i := range v.Components {
		p := v.Components[i].Paging
		if p == nil {
			continue
		}
		p.PrevURL, p.NextURL = "", ""
		p.Target = target
		p.PosID = ""
		if target != "" {
			p.PosID = target + "-pos" + strconv.Itoa(i)
		}
		if _, pin := pinned[p.Param]; pin {
			continue
		}
		if p.Page > 1 {
			p.PrevURL = link(p.Param, p.Page-1)
		}
		if p.HasNext {
			p.NextURL = link(p.Param, p.Page+1)
		}
	}
}

// pngWidth reads a PNG's width from its IHDR chunk (0 if b is not one).
func pngWidth(b []byte) int {
	if len(b) < 24 || string(b[1:4]) != "PNG" {
		return 0
	}
	return int(b[16])<<24 | int(b[17])<<16 | int(b[18])<<8 | int(b[19])
}

// prepareApprove resolves a button's or form's approval request (nil: none).
func prepareApprove(a Approval, t func(Text) string) *ViewApprove {
	if a.Approve == "" || a.ApproveSummary == nil {
		return nil
	}
	out := &ViewApprove{Summary: t(*a.ApproveSummary)}
	for _, x := range a.ApproveContext {
		out.Context = append(out.Context, t(x))
	}
	return out
}
