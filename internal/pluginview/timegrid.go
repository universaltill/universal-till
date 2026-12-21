package pluginview

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"
)

// Calendar components (ADR-0121 s7 addendum 2026-12-17; format: ut-docs
// reference/plugin-views.md "Toolbar, time grid and month grid"). Vertical
// neutral: a time_grid is columns over a minute axis with blocks, free slots,
// shaded ranges and a now marker; a month_grid is a 7-column calendar month;
// a toolbar is a title over grouped links and actions. Core lays everything
// out (lanes for overlapping blocks included) and draws it with its own
// template and tokens. The plugin supplies data, its own texts, opaque keys
// (posted as _row, like a table row action) and view params core turns into
// links to the entry's own route; never HTML, CSS, a URL or a colour.

// Limits of the calendar components.
const (
	MaxGridColumns   = 20
	MaxGridMinutes   = 1560 // a 26-hour axis: a fall-back day with margin
	MinGridMinutes   = 15
	MinGridStep      = 5
	MaxGridStep      = 240
	MaxGridMarks     = 100
	MaxGridShades    = 500
	MaxGridBlocks    = 500
	MaxGridSlots     = 2000
	MaxGridNotes     = 3
	MaxLightSpans    = 4
	MaxTones         = 8
	MaxToolbarGroups = 6
	MaxToolbarItems  = 24
	MaxBadgeBytes    = 8
	MaxParamValue    = 128
	MaxMonthLines    = 4
	// nowLabelGap: an hour label closer than this to the now pill is left
	// out (the pill sits on the line in its place).
	nowLabelGap = 20
)

// GridAction is the action a grid's blocks or slots post (with _row = key).
type GridAction struct {
	Action string `json:"action"`
	Label  Text   `json:"label"`
}

type GridColumn struct {
	Label   Text              `json:"label"`
	Badge   *Text             `json:"badge,omitempty"`
	Current bool              `json:"current,omitempty"`
	Shaded  bool              `json:"shaded,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
	Notes   []Text            `json:"notes,omitempty"`
	// Reason is said when the column's free-looking time is tapped where
	// there is nothing to book (e.g. "Does not do Colour").
	Reason *Text `json:"reason,omitempty"`
}

type GridMark struct {
	At    int  `json:"at"`
	Label Text `json:"label"`
}

type GridShade struct {
	Col   *int  `json:"col,omitempty"`
	From  int   `json:"from"`
	To    int   `json:"to"`
	Label *Text `json:"label,omitempty"`
	// Reason is said when the shaded time is tapped ("Closed", "Break").
	Reason *Text `json:"reason,omitempty"`
}

type GridSpan struct {
	From int `json:"from"`
	To   int `json:"to"`
}

type GridBlock struct {
	Col        int        `json:"col"`
	From       int        `json:"from"`
	To         int        `json:"to"`
	Title      Text       `json:"title"`
	Subtitle   *Text      `json:"subtitle,omitempty"`
	Time       *Text      `json:"time,omitempty"`
	Tone       int        `json:"tone"`
	Muted      bool       `json:"muted,omitempty"`
	Selected   bool       `json:"selected,omitempty"`
	Key        *string    `json:"key,omitempty"`
	LightSpans []GridSpan `json:"light_spans,omitempty"`
	// Resizable: the operator may drag the block's end (in StepMin steps);
	// the grid's resize_action posts _row=key and minutes=<new length>.
	Resizable bool `json:"resizable,omitempty"`
}

type GridSlot struct {
	Col   int    `json:"col"`
	At    int    `json:"at"`
	Key   string `json:"key"`
	Label Text   `json:"label"`
}

type GridNow struct {
	At    int  `json:"at"`
	Label Text `json:"label"`
	Col   *int `json:"col,omitempty"`
}

// TimeGrid: Minutes is the axis length (elapsed minutes from its top; a
// clock-change day is simply longer or shorter, its labels are the
// plugin's), StepMin the slot length every slot start snaps to.
type TimeGrid struct {
	Type        string       `json:"type"`
	Label       Text         `json:"label"`
	Minutes     int          `json:"minutes"`
	StepMin     int          `json:"step_min"`
	Columns     []GridColumn `json:"columns"`
	Marks       []GridMark   `json:"marks,omitempty"`
	Shades      []GridShade  `json:"shades,omitempty"`
	Blocks      []GridBlock  `json:"blocks,omitempty"`
	BlockAction *GridAction  `json:"block_action,omitempty"`
	Slots       []GridSlot   `json:"slots,omitempty"`
	SlotAction  *GridAction  `json:"slot_action,omitempty"`
	// ResizeAction is posted when a resizable block's end is dragged.
	ResizeAction *GridAction `json:"resize_action,omitempty"`
	// SelectAction is posted when free time is dragged over (pick
	// anywhere): _row is the first slot's key, minutes the dragged length
	// on the axis. A tap still posts slot_action, so it needs one.
	SelectAction *GridAction `json:"select_action,omitempty"`
	// CloseAction draws a round close (X) at the top of the side panel;
	// Escape posts it too.
	CloseAction *GridAction `json:"close_action,omitempty"`
	Now         *GridNow    `json:"now,omitempty"`
	AllDay      *Text       `json:"all_day,omitempty"`
	ScrollTo    *int        `json:"scroll_to,omitempty"`
	SidePanel   bool        `json:"side_panel,omitempty"`
}

type ToolbarItem struct {
	Label   Text              `json:"label"`
	Icon    string            `json:"icon,omitempty"`
	Current bool              `json:"current,omitempty"`
	Badge   *Text             `json:"badge,omitempty"`
	Tone    int               `json:"tone,omitempty"`
	Action  string            `json:"action,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
}

type ToolbarGroup struct {
	Kind  string        `json:"kind"`
	Place string        `json:"place,omitempty"`
	Label Text          `json:"label"`
	Items []ToolbarItem `json:"items"`
}

type Toolbar struct {
	Type     string         `json:"type"`
	Title    Text           `json:"title"`
	Subtitle *Text          `json:"subtitle,omitempty"`
	Groups   []ToolbarGroup `json:"groups,omitempty"`
}

type MonthLine struct {
	Text Text `json:"text"`
	Tone int  `json:"tone,omitempty"`
}

type MonthDay struct {
	Label   Text              `json:"label"`
	Current bool              `json:"current,omitempty"`
	Outside bool              `json:"outside,omitempty"`
	Shaded  bool              `json:"shaded,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
	Lines   []MonthLine       `json:"lines,omitempty"`
	More    *Text             `json:"more,omitempty"`
}

type MonthGrid struct {
	Type     string     `json:"type"`
	Label    Text       `json:"label"`
	Weekdays []Text     `json:"weekdays"`
	Days     []MonthDay `json:"days"`
}

var toolbarIcons = map[string]bool{"prev": true, "next": true, "add": true}

// params validates a link's view params: they become the query of a link
// to the entry's own route, so the same rules as a view ask's params.
func (v *validator) params(where string, p map[string]string) {
	if len(p) > MaxParams {
		v.fail("%s has %d params (max %d)", where, len(p), MaxParams)
	}
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		val := p[k]
		switch {
		case !nameRe.MatchString(k):
			v.fail("%s param %q must match [a-z0-9][a-z0-9_]{0,63}", where, k)
		case len(val) > MaxParamValue || !utf8.ValidString(val) || strings.IndexFunc(val, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0:
			v.fail("%s param %q value must be ≤ %d bytes of text without control characters", where, k, MaxParamValue)
		}
	}
}

func (v *validator) badge(where string, t *Text) {
	if t == nil {
		return
	}
	v.text(where, *t)
	if t.Literal != nil && len(*t.Literal) > MaxBadgeBytes {
		v.fail("%s badge is %d bytes (max %d)", where, len(*t.Literal), MaxBadgeBytes)
	}
}

func (v *validator) tone(where string, n int, required bool) {
	if (required && n < 1) || n < 0 || n > MaxTones {
		v.fail("%s tone %d must be 1..%d", where, n, MaxTones)
	}
}

func (v *validator) noSeam(where, typ string) {
	if v.c.Seam != "" {
		v.fail("%s: a %s is not allowed in the %s seam", where, typ, v.c.Seam)
	}
}

func (v *validator) gridAction(where string, a *GridAction) {
	if a == nil {
		return
	}
	v.name(where, "action", a.Action)
	v.text(where+".label", a.Label)
}

func (v *validator) timeGrid(where string, g *TimeGrid) {
	v.noSeam(where, "time_grid")
	if v.timeGrids++; v.timeGrids > 1 {
		v.fail("%s: a document has at most one time_grid", where)
	}
	v.text(where+".label", g.Label)
	if g.Minutes < MinGridMinutes || g.Minutes > MaxGridMinutes {
		v.fail("%s minutes %d must be %d..%d", where, g.Minutes, MinGridMinutes, MaxGridMinutes)
	}
	if g.StepMin < MinGridStep || g.StepMin > MaxGridStep {
		v.fail("%s step_min %d must be %d..%d", where, g.StepMin, MinGridStep, MaxGridStep)
	}
	if len(g.Columns) == 0 || len(g.Columns) > MaxGridColumns {
		v.fail("%s has %d columns (1..%d)", where, len(g.Columns), MaxGridColumns)
	}
	for i, c := range g.Columns {
		w := fmt.Sprintf("%s.columns[%d]", where, i)
		v.text(w+".label", c.Label)
		v.badge(w+".badge", c.Badge)
		v.params(w+".params", c.Params)
		if len(c.Notes) > MaxGridNotes {
			v.fail("%s has %d notes (max %d)", w, len(c.Notes), MaxGridNotes)
		}
		for j, n := range c.Notes {
			v.text(fmt.Sprintf("%s.notes[%d]", w, j), n)
		}
		if c.Reason != nil {
			v.text(w+".reason", *c.Reason)
		}
	}
	col := func(w string, c int) {
		if c < 0 || c >= len(g.Columns) {
			v.fail("%s col %d is not a column (0..%d)", w, c, len(g.Columns)-1)
		}
	}
	span := func(w, what string, from, to int) {
		if from < 0 || to <= from {
			v.fail("%s %s from %d to %d: from must be ≥ 0 and before to", w, what, from, to)
		} else if to > g.Minutes {
			v.fail("%s %s to %d is past the axis (%d minutes)", w, what, to, g.Minutes)
		}
	}
	if len(g.Marks) > MaxGridMarks {
		v.fail("%s has %d marks (max %d)", where, len(g.Marks), MaxGridMarks)
	}
	for i, m := range g.Marks {
		w := fmt.Sprintf("%s.marks[%d]", where, i)
		if m.At < 0 || m.At > g.Minutes {
			v.fail("%s mark at %d is off the axis", w, m.At)
		}
		v.text(w+".label", m.Label)
	}
	if len(g.Shades) > MaxGridShades {
		v.fail("%s has %d shades (max %d)", where, len(g.Shades), MaxGridShades)
	}
	for i, s := range g.Shades {
		w := fmt.Sprintf("%s.shades[%d]", where, i)
		if s.Col != nil {
			col(w, *s.Col)
		}
		span(w, "shade", s.From, s.To)
		if s.Label != nil {
			v.text(w+".label", *s.Label)
		}
		if s.Reason != nil {
			v.text(w+".reason", *s.Reason)
		}
	}
	if len(g.Blocks) > MaxGridBlocks {
		v.fail("%s has %d blocks (max %d)", where, len(g.Blocks), MaxGridBlocks)
	}
	for i, b := range g.Blocks {
		w := fmt.Sprintf("%s.blocks[%d]", where, i)
		col(w, b.Col)
		span(w, "block", b.From, b.To)
		v.text(w+".title", b.Title)
		if b.Subtitle != nil {
			v.text(w+".subtitle", *b.Subtitle)
		}
		if b.Time != nil {
			v.text(w+".time", *b.Time)
		}
		v.tone(w, b.Tone, true)
		if b.Key != nil {
			if !itemIDRe.MatchString(*b.Key) {
				v.fail("%s key %q must match %s", w, *b.Key, itemIDRe)
			}
			if g.BlockAction == nil {
				v.fail("%s has a key but the grid has no block_action", w)
			}
		}
		if b.Resizable {
			if b.Key == nil {
				v.fail("%s is resizable but has no key", w)
			}
			if g.ResizeAction == nil {
				v.fail("%s is resizable but the grid has no resize_action", w)
			}
		}
		if len(b.LightSpans) > MaxLightSpans {
			v.fail("%s has %d light_spans (max %d)", w, len(b.LightSpans), MaxLightSpans)
		}
		for _, l := range b.LightSpans {
			if l.From < b.From || l.To > b.To || l.To <= l.From {
				v.fail("%s light_spans %d..%d must lie inside the block %d..%d", w, l.From, l.To, b.From, b.To)
			}
		}
	}
	v.gridAction(where+".block_action", g.BlockAction)
	v.gridAction(where+".resize_action", g.ResizeAction)
	if len(g.Slots) > MaxGridSlots {
		v.fail("%s has %d slots (max %d)", where, len(g.Slots), MaxGridSlots)
	}
	seen := map[[2]int]bool{}
	for i, s := range g.Slots {
		w := fmt.Sprintf("%s.slots[%d]", where, i)
		col(w, s.Col)
		switch {
		case g.StepMin > 0 && s.At%g.StepMin != 0:
			v.fail("%s at %d is not on the %d-minute step", w, s.At, g.StepMin)
		case s.At < 0 || s.At+g.StepMin > g.Minutes:
			v.fail("%s at %d is off the axis", w, s.At)
		case seen[[2]int{s.Col, s.At}]:
			v.fail("%s: column %d has a slot at %d twice", w, s.Col, s.At)
		}
		seen[[2]int{s.Col, s.At}] = true
		if !itemIDRe.MatchString(s.Key) {
			v.fail("%s key %q must match %s", w, s.Key, itemIDRe)
		}
		v.text(w+".label", s.Label)
	}
	if len(g.Slots) > 0 && g.SlotAction == nil {
		v.fail("%s has slots but no slot_action", where)
	}
	v.gridAction(where+".slot_action", g.SlotAction)
	if g.SelectAction != nil && g.SlotAction == nil {
		v.fail("%s has a select_action but no slot_action", where)
	}
	v.gridAction(where+".select_action", g.SelectAction)
	v.gridAction(where+".close_action", g.CloseAction)
	if n := g.Now; n != nil {
		if n.At < 0 || n.At > g.Minutes {
			v.fail("%s now at %d is off the axis", where, n.At)
		}
		if n.Col != nil {
			col(where+".now", *n.Col)
		}
		v.text(where+".now.label", n.Label)
	}
	if g.AllDay != nil {
		v.text(where+".all_day", *g.AllDay)
	}
	if g.ScrollTo != nil && (*g.ScrollTo < 0 || *g.ScrollTo > g.Minutes) {
		v.fail("%s scroll_to %d is off the axis", where, *g.ScrollTo)
	}
}

func (v *validator) toolbar(where string, t *Toolbar) {
	v.noSeam(where, "toolbar")
	if v.toolbars++; v.toolbars > 1 {
		v.fail("%s: a document has at most one toolbar", where)
	}
	v.text(where+".title", t.Title)
	if t.Subtitle != nil {
		v.text(where+".subtitle", *t.Subtitle)
	}
	if len(t.Groups) > MaxToolbarGroups {
		v.fail("%s has %d groups (max %d)", where, len(t.Groups), MaxToolbarGroups)
	}
	for i, g := range t.Groups {
		w := fmt.Sprintf("%s.groups[%d]", where, i)
		switch g.Kind {
		case "segmented", "buttons", "chips":
		default:
			v.fail("%s kind %q must be segmented, buttons or chips", w, g.Kind)
		}
		switch g.Place {
		case "", "top_start", "top_center", "top_end", "title_end", "below":
		default:
			v.fail("%s place %q must be top_start, top_center, top_end, title_end or below", w, g.Place)
		}
		v.text(w+".label", g.Label)
		if len(g.Items) > MaxToolbarItems {
			v.fail("%s has %d items (max %d)", w, len(g.Items), MaxToolbarItems)
		}
		for j, it := range g.Items {
			iw := fmt.Sprintf("%s.items[%d]", w, j)
			v.text(iw+".label", it.Label)
			if it.Icon != "" && !toolbarIcons[it.Icon] {
				v.fail("%s icon %q must be prev, next or add", iw, it.Icon)
			}
			v.badge(iw+".badge", it.Badge)
			v.tone(iw, it.Tone, false)
			if (it.Action == "") == (len(it.Params) == 0) {
				v.fail("%s must have exactly one of action or params", iw)
			}
			if it.Action != "" {
				v.name(iw, "action", it.Action)
				v.approval(iw, it.Action, Approval{})
			}
			v.params(iw+".params", it.Params)
		}
	}
}

func (v *validator) monthGrid(where string, m *MonthGrid) {
	v.noSeam(where, "month_grid")
	if v.monthGrids++; v.monthGrids > 1 {
		v.fail("%s: a document has at most one month_grid", where)
	}
	v.text(where+".label", m.Label)
	if len(m.Weekdays) != 7 {
		v.fail("%s has %d weekdays (want 7)", where, len(m.Weekdays))
	}
	for i, d := range m.Weekdays {
		v.text(fmt.Sprintf("%s.weekdays[%d]", where, i), d)
	}
	if n := len(m.Days); n < 28 || n > 42 || n%7 != 0 {
		v.fail("%s has %d days (28..42, whole weeks)", where, n)
	}
	for i, d := range m.Days {
		w := fmt.Sprintf("%s.days[%d]", where, i)
		v.text(w+".label", d.Label)
		v.params(w+".params", d.Params)
		if len(d.Lines) > MaxMonthLines {
			v.fail("%s has %d lines (max %d)", w, len(d.Lines), MaxMonthLines)
		}
		for j, l := range d.Lines {
			v.text(fmt.Sprintf("%s.lines[%d]", w, j), l.Text)
			v.tone(fmt.Sprintf("%s.lines[%d]", w, j), l.Tone, false)
		}
		if d.More != nil {
			v.text(w+".more", *d.More)
		}
	}
}

// --- render model -------------------------------------------------------

type ViewToolbar struct {
	Title, Subtitle                              string
	TopStart, TopCenter, TopEnd, TitleEnd, Below []ViewTBGroup
}

// HasTop reports whether the toolbar has a top row.
func (t *ViewToolbar) HasTop() bool {
	return len(t.TopStart)+len(t.TopCenter)+len(t.TopEnd) > 0
}

type ViewTBGroup struct {
	Kind, Label string
	Items       []ViewTBItem
}

type ViewTBItem struct {
	Label, Icon, Badge string
	Tone               int
	Current            bool
	Action             string
	Params             map[string]string
	Href               string // set by LinkPaging ("" = no link: drawn as text)
}

type ViewTimeGrid struct {
	Label         string
	Minutes, Step int
	AllDay        string
	ScrollTo      int
	SidePanel     bool
	Columns       []ViewGridCol
	Marks         []ViewMark
	Lines         []int // every mark's line, the ones under the now pill too
	Now           *ViewMark
	BlockAction   *ViewGridAction
	SlotAction    *ViewGridAction
	ResizeAction  *ViewGridAction
	SelectAction  *ViewGridAction
	CloseAction   *ViewGridAction
	HasBlockKeys  bool
	HasSlots      bool
}

type ViewGridAction struct{ Action, Label string }

type ViewGridCol struct {
	Label, Badge    string
	Current, Shaded bool
	Params          map[string]string
	Href            string
	Notes           []string
	Reason          string
	Shades          []ViewShade
	Blocks          []ViewBlock
	Slots           []ViewSlot
	NowHere         bool
}

type ViewMark struct {
	At    int
	Label string
}

type ViewShade struct {
	From, Dur     int
	Label, Reason string
}

type ViewSpan struct{ From, Dur int }

// ViewBlock: From/Dur in axis minutes; Lane of Lanes side by side; Size is
// "short" (≤ 30 min: one line), "mid" (≤ 60: no subtitle) or "".
type ViewBlock struct {
	From, Dur, Lane, Lanes int
	Title, Subtitle, Time  string
	Aria                   string
	Tone                   int
	Muted, Selected        bool
	Resizable              bool
	Key                    string
	Size                   string
	Light                  []ViewSpan
}

// ViewSlot: Over marks a free slot inside a block's light span (a
// processing gap: the person is free), drawn above that block.
type ViewSlot struct {
	At, Dur    int
	Key, Label string
	Over       bool
}

type ViewMonthGrid struct {
	Label    string
	Weekdays []string
	Weeks    [][]ViewMonthDay
	Days     []ViewMonthDay // the same days, flat (Weeks indexes into them)
}

type ViewMonthDay struct {
	Label                    string
	Current, Outside, Shaded bool
	Params                   map[string]string
	Href                     string
	Lines                    []ViewMonthLine
	More                     string
}

type ViewMonthLine struct {
	Text string
	Tone int
}

func prepareToolbar(t *Toolbar, tx func(Text) string) *ViewToolbar {
	out := &ViewToolbar{Title: tx(t.Title)}
	if t.Subtitle != nil {
		out.Subtitle = tx(*t.Subtitle)
	}
	for _, g := range t.Groups {
		vg := ViewTBGroup{Kind: g.Kind, Label: tx(g.Label)}
		for _, it := range g.Items {
			vi := ViewTBItem{Label: tx(it.Label), Icon: it.Icon, Tone: it.Tone, Current: it.Current, Action: it.Action, Params: it.Params}
			if it.Badge != nil {
				vi.Badge = tx(*it.Badge)
			}
			vg.Items = append(vg.Items, vi)
		}
		place := g.Place
		if place == "" {
			place = "title_end"
			if g.Kind == "chips" {
				place = "below"
			}
		}
		switch place {
		case "top_start":
			out.TopStart = append(out.TopStart, vg)
		case "top_center":
			out.TopCenter = append(out.TopCenter, vg)
		case "top_end":
			out.TopEnd = append(out.TopEnd, vg)
		case "below":
			out.Below = append(out.Below, vg)
		default:
			out.TitleEnd = append(out.TitleEnd, vg)
		}
	}
	return out
}

func prepareTimeGrid(g *TimeGrid, tx func(Text) string, sidePanel bool) *ViewTimeGrid {
	out := &ViewTimeGrid{Label: tx(g.Label), Minutes: g.Minutes, Step: g.StepMin, SidePanel: sidePanel}
	if g.AllDay != nil {
		out.AllDay = tx(*g.AllDay)
	}
	if g.ScrollTo != nil {
		out.ScrollTo = *g.ScrollTo
	}
	if g.BlockAction != nil {
		out.BlockAction = &ViewGridAction{Action: g.BlockAction.Action, Label: tx(g.BlockAction.Label)}
	}
	if g.SlotAction != nil {
		out.SlotAction = &ViewGridAction{Action: g.SlotAction.Action, Label: tx(g.SlotAction.Label)}
	}
	if g.CloseAction != nil && sidePanel {
		out.CloseAction = &ViewGridAction{Action: g.CloseAction.Action, Label: tx(g.CloseAction.Label)}
	}
	if g.SelectAction != nil && g.SlotAction != nil {
		out.SelectAction = &ViewGridAction{Action: g.SelectAction.Action, Label: tx(g.SelectAction.Label)}
	}
	if g.ResizeAction != nil {
		out.ResizeAction = &ViewGridAction{Action: g.ResizeAction.Action, Label: tx(g.ResizeAction.Label)}
	}
	for _, c := range g.Columns {
		vc := ViewGridCol{Label: tx(c.Label), Current: c.Current, Shaded: c.Shaded, Params: c.Params}
		if c.Badge != nil {
			vc.Badge = tx(*c.Badge)
		}
		if c.Reason != nil {
			vc.Reason = tx(*c.Reason)
		}
		for _, n := range c.Notes {
			vc.Notes = append(vc.Notes, tx(n))
		}
		out.Columns = append(out.Columns, vc)
	}
	if g.Now != nil {
		out.Now = &ViewMark{At: g.Now.At, Label: tx(g.Now.Label)}
		for i := range out.Columns {
			out.Columns[i].NowHere = g.Now.Col == nil || *g.Now.Col == i
		}
	}
	for _, m := range g.Marks {
		out.Lines = append(out.Lines, m.At)
		if out.Now != nil && abs(m.At-out.Now.At) < nowLabelGap {
			continue
		}
		out.Marks = append(out.Marks, ViewMark{At: m.At, Label: tx(m.Label)})
	}
	for _, s := range g.Shades {
		vs := ViewShade{From: s.From, Dur: s.To - s.From}
		if s.Label != nil {
			vs.Label = tx(*s.Label)
		}
		if s.Reason != nil {
			vs.Reason = tx(*s.Reason)
		}
		for i := range out.Columns {
			if s.Col == nil || *s.Col == i {
				out.Columns[i].Shades = append(out.Columns[i].Shades, vs)
			}
		}
	}
	// Blocks per column, in plugin order, laid out side by side.
	byCol := make([][]int, len(g.Columns))
	for i, b := range g.Blocks {
		byCol[b.Col] = append(byCol[b.Col], i)
	}
	for ci, idx := range byCol {
		spans := make([][2]int, len(idx))
		for k, i := range idx {
			spans[k] = [2]int{g.Blocks[i].From, g.Blocks[i].To}
		}
		lane, lanes := layoutLanes(spans)
		for k, i := range idx {
			b := g.Blocks[i]
			vb := ViewBlock{From: b.From, Dur: b.To - b.From, Lane: lane[k], Lanes: lanes[k], Title: tx(b.Title),
				Tone: b.Tone, Muted: b.Muted, Selected: b.Selected}
			if b.Subtitle != nil {
				vb.Subtitle = tx(*b.Subtitle)
			}
			if b.Time != nil {
				vb.Time = tx(*b.Time)
			}
			if b.Key != nil && g.BlockAction != nil {
				vb.Key = *b.Key
				out.HasBlockKeys = true
				vb.Resizable = b.Resizable && g.ResizeAction != nil
			}
			switch {
			case vb.Dur <= 30:
				vb.Size = "short"
			case vb.Dur <= 60:
				vb.Size = "mid"
			}
			parts := []string{vb.Title}
			for _, p := range []string{vb.Subtitle, vb.Time} {
				if p != "" {
					parts = append(parts, p)
				}
			}
			vb.Aria = strings.Join(parts, ", ")
			for _, l := range b.LightSpans {
				vb.Light = append(vb.Light, ViewSpan{From: l.From - b.From, Dur: l.To - l.From})
			}
			out.Columns[ci].Blocks = append(out.Columns[ci].Blocks, vb)
		}
	}
	for _, s := range g.Slots {
		vs := ViewSlot{At: s.At, Dur: g.StepMin, Key: s.Key, Label: tx(s.Label)}
		for _, b := range g.Blocks {
			for _, l := range b.LightSpans {
				if b.Col == s.Col && s.At >= l.From && s.At+g.StepMin <= l.To {
					vs.Over = true
				}
			}
		}
		out.Columns[s.Col].Slots = append(out.Columns[s.Col].Slots, vs)
		out.HasSlots = true
	}
	return out
}

func prepareMonthGrid(m *MonthGrid, tx func(Text) string) *ViewMonthGrid {
	out := &ViewMonthGrid{Label: tx(m.Label)}
	for _, w := range m.Weekdays {
		out.Weekdays = append(out.Weekdays, tx(w))
	}
	for _, d := range m.Days {
		vd := ViewMonthDay{Label: tx(d.Label), Current: d.Current, Outside: d.Outside, Shaded: d.Shaded, Params: d.Params}
		for _, l := range d.Lines {
			vd.Lines = append(vd.Lines, ViewMonthLine{Text: tx(l.Text), Tone: l.Tone})
		}
		if d.More != nil {
			vd.More = tx(*d.More)
		}
		out.Days = append(out.Days, vd)
	}
	out.weeks()
	return out
}

// weeks re-slices Days into rows of seven (after Days changed).
func (m *ViewMonthGrid) weeks() {
	m.Weeks = nil
	for i := 0; i+7 <= len(m.Days); i += 7 {
		m.Weeks = append(m.Weeks, m.Days[i:i+7])
	}
}

// layoutLanes places blocks [from, to) of one column side by side: each
// block takes the lowest lane free at its start (blocks taken by start, then
// longer first, then input order); a cluster of transitively overlapping
// blocks shares one lane count, so every block of it has the same width.
func layoutLanes(spans [][2]int) (lane, lanes []int) {
	n := len(spans)
	lane, lanes = make([]int, n), make([]int, n)
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		x, y := spans[order[a]], spans[order[b]]
		if x[0] != y[0] {
			return x[0] < y[0]
		}
		return x[1]-x[0] > y[1]-y[0]
	})
	var ends []int    // per lane: the end of its last block
	var cluster []int // blocks of the open cluster
	clusterEnd := -1
	closeCluster := func() {
		w := 0
		for _, i := range cluster {
			if lane[i]+1 > w {
				w = lane[i] + 1
			}
		}
		for _, i := range cluster {
			lanes[i] = w
		}
		cluster, ends = cluster[:0], ends[:0]
	}
	for _, i := range order {
		s := spans[i]
		if len(cluster) > 0 && s[0] >= clusterEnd {
			closeCluster()
		}
		l := -1
		for k, e := range ends {
			if e <= s[0] {
				l = k
				break
			}
		}
		if l < 0 {
			l = len(ends)
			ends = append(ends, 0)
		}
		ends[l] = s[1]
		lane[i] = l
		if len(cluster) == 0 || s[1] > clusterEnd {
			clusterEnd = s[1]
		}
		cluster = append(cluster, i)
	}
	if len(cluster) > 0 {
		closeCluster()
	}
	return lane, lanes
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// linkCalendar fills the hrefs of toolbar items, grid columns and month
// days that carry params: the entry's own route with exactly those params
// (sorted), so a calendar's place lives in its URL and a reload keeps it.
func (v *View) linkCalendar(route string) {
	href := func(p map[string]string) string {
		if len(p) == 0 || route == "" {
			return ""
		}
		q := url.Values{}
		for k, val := range p {
			q.Set(k, val)
		}
		u := url.URL{Path: route, RawQuery: q.Encode()}
		return u.String()
	}
	for i := range v.Components {
		c := &v.Components[i]
		if t := c.Toolbar; t != nil {
			for _, gs := range [][]ViewTBGroup{t.TopStart, t.TopCenter, t.TopEnd, t.TitleEnd, t.Below} {
				for gi := range gs {
					for ii := range gs[gi].Items {
						gs[gi].Items[ii].Href = href(gs[gi].Items[ii].Params)
					}
				}
			}
		}
		if g := c.TimeGrid; g != nil {
			for ci := range g.Columns {
				g.Columns[ci].Href = href(g.Columns[ci].Params)
			}
		}
		if m := c.MonthGrid; m != nil {
			for di := range m.Days {
				m.Days[di].Href = href(m.Days[di].Params)
			}
			m.weeks()
		}
	}
}
