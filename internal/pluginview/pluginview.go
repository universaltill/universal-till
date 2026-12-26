// Package pluginview is the v1 plugin view document (ADR-0121 §7,
// ut-docs#3160; format: ut-docs reference/plugin-views.md): the JSON a
// plugin answers to ui.view.ask / ui.action.ask, its strict decoder and
// validator, and the render model core's own html/template partials
// (web/ui/partials/pluginview/) draw. A plugin never supplies HTML, script,
// CSS or a URL: only components from a fixed vocabulary, locale keys from
// its own bundle, literals core escapes, and action names core turns into
// posts to the entry's own route.
package pluginview

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skip2/go-qrcode"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Version is the only document version this till renders.
const Version = 1

// Caps (reference/plugin-views.md "Limits"). A document over any of them
// is refused whole, never truncated.
const (
	MaxDocumentBytes = 256 << 10
	MaxComponents    = 200
	MaxStringBytes   = 4 << 10
	MaxTableRows     = 500
	MaxTableCols     = 20
	MaxTiles         = 24
	MaxListItems     = 200
	MaxFormFields    = 50
	MaxSelectOptions = 100
	// ut-docs#3874: a qr's payload (fits a level-M code with room to
	// spare), a wizard_step's steps, and the highest table page.
	MaxQRDataBytes = 1024
	// MaxQRCodes: each code is a PNG encode (~10 ms on a desktop, more on
	// a Pi), done on every draw of the document (ut-docs#3874 review).
	MaxQRCodes = 8
	// MaxLinkBytes: a link component's href.
	MaxLinkBytes = 1024
	// MaxParams: the query keys a view ask forwards (pages'
	// pluginViewParams); a paging link never carries more, so its own
	// param is never the one dropped.
	MaxParams      = 20
	MinWizardSteps = 2
	MaxWizardSteps = 12
	MaxTablePage   = 1_000_000
)

var (
	// nameRe: an action or form field name. A leading '_' is reserved for
	// core's own form fields (_action, _kind.<name>).
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,63}$`)
	// currencyRe: an ISO-4217 code's shape.
	currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)
	// numberRe: a plain decimal, no exponent (no float round-trip anywhere).
	numberRe = regexp.MustCompile(`^-?[0-9]{1,18}(\.[0-9]{1,9})?$`)
)

// Context is what the validator checks a document against: the answering
// plugin's id (a job event must be in its namespace), its own locale keys
// and its own page-entry routes, and whether the entry accepts uploads.
type Context struct {
	PluginID  string
	OwnKeys   map[string]bool
	OwnRoutes []string
	// Uploads: the entry declared config.upload_max_mb (ut-docs#3793), so
	// its forms may have file fields.
	Uploads bool
	// Seam: the core screen the document renders in (ut-docs#3873); ""
	// is a plugin page or slot. In a seam only text, notice and
	// suggestions are allowed, and never a redirect or job answer.
	Seam Seam
	// ViewSales: the answering plugin holds view:sales (ut-docs#7206); the
	// sell.overlay seam refuses suggestions without it.
	ViewSales bool
	// CustomersPick: the answering plugin holds customers:pick (owner
	// 2026-12-16); a form may then hold a customer field.
	CustomersPick bool
	// LinkHosts: the answering plugin's manifest link_hosts; a `link`
	// component's host must match one. Empty: the plugin may draw no link.
	LinkHosts []string
}

// ValidFieldName reports whether s is a valid form field name (a file
// part's name must be one).
func ValidFieldName(s string) bool { return nameRe.MatchString(s) }

// MaxJobEventBytes caps a job answer's event name (the same bound
// event_publish puts on a published type).
const MaxJobEventBytes = 256

// Text is a locale key from the plugin's own bundle, or a literal core
// escapes — exactly one.
type Text struct {
	Key     string  `json:"key,omitempty"`
	Literal *string `json:"literal,omitempty"`
}

// Money is an amount in minor units with its currency.
type Money struct {
	Minor    int64  `json:"minor"`
	Currency string `json:"currency"`
}

// Cell is one table cell or stat-tile value: a JSON string (text), a JSON
// number (number) or {minor, currency} (money); null in a table is empty.
type Cell struct {
	Kind   string // "", "text", "number", "money"
	Text   string
	Number string
	Money  Money
}

// UnmarshalJSON decodes a cell by its JSON shape.
func (c *Cell) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0:
		return errors.New("empty cell")
	case string(b) == "null":
		*c = Cell{}
	case b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*c = Cell{Kind: "text", Text: s}
	case b[0] == '{':
		var m Money
		if err := strictDecode(b, &m); err != nil {
			return fmt.Errorf("money cell: %w", err)
		}
		*c = Cell{Kind: "money", Money: m}
	case b[0] == '-' || (b[0] >= '0' && b[0] <= '9'):
		if !numberRe.Match(b) {
			return fmt.Errorf("number cell %s must be a plain decimal (no exponent, ≤18 integer and ≤9 fraction digits)", b)
		}
		*c = Cell{Kind: "number", Number: string(b)}
	default:
		return fmt.Errorf("cell %s is not a string, number, money object or null", b)
	}
	return nil
}

// Component is one entry of a document's flat component list. Exactly the
// field matching Type is set.
type Component struct {
	Type        string
	Heading     *Heading
	Text        *TextBlock
	Notice      *Notice
	StatTiles   *StatTiles
	Table       *Table
	List        *List
	EmptyState  *EmptyState
	Button      *Button
	Form        *Form
	Suggestions *Suggestions
	QR          *QR
	Link        *Link
	WizardStep  *WizardStep
	Confirm     *Confirm
	ItemList    *ItemList
	Chat        *Chat
	// Calendar components (ADR-0121 s7 addendum 2026-12-17, timegrid.go).
	Toolbar   *Toolbar
	TimeGrid  *TimeGrid
	MonthGrid *MonthGrid
	Actions   *Actions
}

// Confirm is an AI-agent change awaiting the operator (ADR-0153 Decision
// 3, ut-docs#2838): the plugin names only the proposal id core gave it.
// Core draws every word of the card from its own proposal store
// (View.ResolveConfirms) and its buttons post to core's own routes, never
// to /plugin/... (ADR-0121 §7's one deliberate exception).
type Confirm struct {
	Type     string `json:"type"`
	Proposal string `json:"proposal"`
}

// ItemList is a list of catalogue items for core to draw (ut-docs#4128):
// the plugin names item ids and, optionally, the gaps they were found by
// (a 1..15 bitmask: 1 barcode, 2 image, 4 price, 8 category). Core looks
// the items up itself and draws each one's name, thumbnail and link to its
// edit page, and one link to the catalogue filtered the same way, only for
// an operator who may manage the catalogue. The plugin supplies no word
// and no URL.
type ItemList struct {
	Type    string   `json:"type"`
	Items   []string `json:"items"`
	Missing int      `json:"missing,omitempty"`
}

// MaxItemListItems and MaxItemLists bound item_list components.
const (
	MaxItemListItems = 50
	MaxItemLists     = 3
)

// dateRe is a plain ISO date; ValidDate also requires a real calendar day.
var dateRe = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// ValidDate reports whether s is a real calendar date written YYYY-MM-DD
// (a date form field's value, ut-docs#7468).
func ValidDate(s string) bool {
	if !dateRe.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

var itemIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// MaxConfirms bounds confirm components in one document (core's own
// ceiling on open proposals per request is 3).
const MaxConfirms = 3

var proposalIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

type Heading struct {
	Type string `json:"type"`
	Text Text   `json:"text"`
	// Subtitle is a muted second line, Tone a colour dot (1..8, 0 none),
	// Chip a short status chip (actions.go, ut-docs#8451).
	Subtitle *Text `json:"subtitle,omitempty"`
	Tone     int   `json:"tone,omitempty"`
	Chip     *Text `json:"chip,omitempty"`
}

type TextBlock struct {
	Type string `json:"type"`
	Text Text   `json:"text"`
}

type Notice struct {
	Type  string `json:"type"`
	Level string `json:"level"`
	Text  Text   `json:"text"`
}

type Tile struct {
	Label Text `json:"label"`
	Value Cell `json:"value"`
}

type StatTiles struct {
	Type  string `json:"type"`
	Tiles []Tile `json:"tiles"`
}

type Column struct {
	Label Text   `json:"label"`
	Kind  string `json:"kind"`
}

type Table struct {
	Type    string   `json:"type"`
	Columns []Column `json:"columns"`
	Rows    [][]Cell `json:"rows"`
	Paging  *Paging  `json:"paging,omitempty"`
	// RowAction is the table's one per-row button (ut-docs#7468); RowKeys
	// names, per row, the opaque id the button posts as _row (null = no
	// button on that row). Both or neither.
	RowAction *RowAction `json:"row_action,omitempty"`
	RowKeys   []*string  `json:"row_keys,omitempty"`
}

// RowAction is a table's per-row button. Style "" is the plain button; a
// danger action must carry Confirm (core asks before it posts).
type RowAction struct {
	Action  string `json:"action"`
	Label   Text   `json:"label"`
	Style   string `json:"style,omitempty"` // "" | "secondary" | "danger"
	Confirm *Text  `json:"confirm,omitempty"`
}

// Paging is a table's page position (ut-docs#3874). The plugin serves one
// page per view ask; core draws Previous/Next links to the entry's own
// route with Param (default "page") set, which reach the plugin as
// params.<Param>. Exactly one of Pages (a known total) or HasNext is set.
type Paging struct {
	Page    int64   `json:"page"`
	Pages   *int64  `json:"pages,omitempty"`
	HasNext *bool   `json:"has_next,omitempty"`
	Param   *string `json:"param,omitempty"`
}

// DefaultPagingParam is the query key a table pages with unless it names
// its own.
const DefaultPagingParam = "page"

// ParamName is the query key this table pages with.
func (p *Paging) ParamName() string {
	if p.Param == nil {
		return DefaultPagingParam
	}
	return *p.Param
}

// QR is a QR code core encodes from Data (ut-docs#3874): the plugin never
// supplies an image or a URL. Label is the caption under it.
type QR struct {
	Type  string `json:"type"`
	Data  string `json:"data"`
	Label *Text  `json:"label,omitempty"`
	// png: the code, encoded once by the validator and drawn by Prepare.
	png []byte
}

// Link is an https link core draws as a new-tab button and also as the full
// URL in text underneath. Href must be on one of the plugin's own manifest
// link_hosts (plugins.LinkHostAllowed): a plugin supplies no other target.
type Link struct {
	Type  string `json:"type"`
	Href  string `json:"href"`
	Label Text   `json:"label"`
}

// WizardStep is a multi-step flow's progress header (ut-docs#3874):
// Current is 1-based. Moving between steps is ordinary buttons and forms.
type WizardStep struct {
	Type    string `json:"type"`
	Steps   []Text `json:"steps"`
	Current int    `json:"current"`
}

type List struct {
	Type  string `json:"type"`
	Items []Text `json:"items"`
	// Plain drops the bullets and the card (detail rows).
	Plain bool `json:"plain,omitempty"`
	// Icons (plain lists only) puts one of core's icons before each row:
	// exactly one per item.
	Icons []string `json:"icons,omitempty"`
}

type ActionRef struct {
	Action string `json:"action"`
	Label  Text   `json:"label"`
}

type EmptyState struct {
	Type   string     `json:"type"`
	Title  Text       `json:"title"`
	Body   *Text      `json:"body,omitempty"`
	Action *ActionRef `json:"action,omitempty"`
}

type Button struct {
	Type   string `json:"type"`
	Action string `json:"action"`
	Label  Text   `json:"label"`
	Style  string `json:"style,omitempty"`
	Approval
}

// Approval is the manager-PIN request a button or form may carry (ADR-0121
// s7 amendment, 2026-12-15): core asks the PIN in its own dialog before it
// asks the plugin. Approve is "manager" or empty. ApproveSummary is the
// dialog's line saying what is approved; ApproveContext is up to
// MaxApproveContext more lines (an account name, its last 4 digits).
type Approval struct {
	Approve        string `json:"approve,omitempty"`
	ApproveSummary *Text  `json:"approve_summary,omitempty"`
	ApproveContext []Text `json:"approve_context,omitempty"`
}

// MaxApproveContext is how many context lines an approval may carry.
const MaxApproveContext = 2

// Refresh asks the till to re-ask the view every EverySeconds seconds while
// the document is on screen (3..60).
type Refresh struct {
	EverySeconds int `json:"every_s"`
}

const (
	MinRefreshSeconds = 3
	MaxRefreshSeconds = 60
)

type Option struct {
	Value string `json:"value"`
	Label Text   `json:"label"`
}

type Field struct {
	Name     string          `json:"name"`
	Label    Text            `json:"label"`
	Kind     string          `json:"kind"`
	Required bool            `json:"required,omitempty"`
	Options  []Option        `json:"options,omitempty"`
	Value    json.RawMessage `json:"value,omitempty"`
	// A number field's stepper (ADR-0121 s7 addendum 2026-12-17 part C):
	// Step draws -/+ buttons that change the value by Step, Min/Max clamp
	// them, Presets are quick values drawn as chips. Whole numbers only.
	Step    int   `json:"step,omitempty"`
	Min     *int  `json:"min,omitempty"`
	Max     *int  `json:"max,omitempty"`
	Presets []int `json:"presets,omitempty"`
	// Query (a customer field only): the search the picker opens with, e.g.
	// a first name already on the plugin's record.
	Query string `json:"query,omitempty"`
}

type Form struct {
	Type   string  `json:"type"`
	Action string  `json:"action"`
	Submit Text    `json:"submit"`
	Fields []Field `json:"fields"`
	Approval
}

// Document is a v1 view document.
type Document struct {
	Version    int         `json:"version"`
	Title      *Text       `json:"title,omitempty"`
	Refresh    *Refresh    `json:"refresh,omitempty"`
	Components []Component `json:"-"`
}

// rawDocument is Document as it arrives, components still undecoded.
type rawDocument struct {
	Version    int               `json:"version"`
	Title      *Text             `json:"title,omitempty"`
	Refresh    *Refresh          `json:"refresh,omitempty"`
	Components []json.RawMessage `json:"components"`
}

type answer struct {
	Document *rawDocument `json:"document,omitempty"`
	Redirect *string      `json:"redirect,omitempty"`
	Job      *jobAnswer   `json:"job,omitempty"`
}

// jobAnswer is {"job": {"event": "<plugin-id>.<name>"}} (ADR-0121 §8,
// ut-docs#3908): run the plugin's own event as a job.
type jobAnswer struct {
	Event string `json:"event"`
}

// ActionAnswer is a decoded ui.action.ask answer: exactly one of Document,
// Redirect (one of the plugin's own routes) or Job (an event in the
// plugin's own namespace) is set.
type ActionAnswer struct {
	Document *Document
	Redirect string
	Job      string
}

// strictDecode decodes exactly one JSON value into v, refusing unknown
// fields and trailing data.
func strictDecode(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after JSON value")
	}
	return nil
}

// decodeAnswer decodes one answer; jobOK says whether a job shape is
// allowed (only a ui.action.ask answer may start one).
func decodeAnswer(raw []byte, c Context, jobOK bool) (ActionAnswer, error) {
	if len(raw) > MaxDocumentBytes {
		return ActionAnswer{}, fmt.Errorf("answer exceeds %d bytes (%d)", MaxDocumentBytes, len(raw))
	}
	var a answer
	if err := strictDecode(raw, &a); err != nil {
		return ActionAnswer{}, fmt.Errorf("answer json: %w", err)
	}
	n := 0
	for _, set := range []bool{a.Document != nil, a.Redirect != nil, a.Job != nil} {
		if set {
			n++
		}
	}
	if n > 1 {
		return ActionAnswer{}, errors.New("answer must have exactly one of document, redirect or job")
	}
	if err := checkSeamAnswer(c, a); err != nil {
		return ActionAnswer{}, err
	}
	switch {
	case a.Job != nil:
		if !jobOK {
			return ActionAnswer{}, errors.New("this answer may not start a job")
		}
		if err := checkJobEvent(c.PluginID, a.Job.Event); err != nil {
			return ActionAnswer{}, err
		}
		return ActionAnswer{Job: a.Job.Event}, nil
	case a.Redirect != nil:
		for _, r := range c.OwnRoutes {
			if r != "" && *a.Redirect == r {
				return ActionAnswer{Redirect: r}, nil
			}
		}
		return ActionAnswer{}, fmt.Errorf("redirect %q is not one of this plugin's own page routes", *a.Redirect)
	case a.Document == nil:
		return ActionAnswer{}, errors.New("answer has no document")
	}
	d, err := buildDocument(a.Document, c)
	if err != nil {
		return ActionAnswer{}, err
	}
	return ActionAnswer{Document: d}, nil
}

// checkJobEvent: the job event is in the answering plugin's own namespace
// (ADR-0121 §2, ut-docs#3329) — never a core event, never another
// plugin's.
func checkJobEvent(pluginID, event string) error {
	if pluginID == "" {
		return errors.New("job answer: no plugin id to check the event namespace against")
	}
	if len(event) > MaxJobEventBytes {
		return fmt.Errorf("job event exceeds %d bytes", MaxJobEventBytes)
	}
	if err := plugins.CheckPluginEventName(pluginID, event); err != nil {
		return fmt.Errorf("job event %q: %w", event, err)
	}
	return nil
}

// DecodeViewAnswer decodes and validates a ui.view.ask answer:
// {"document": {...}}.
func DecodeViewAnswer(raw []byte, c Context) (*Document, error) {
	a, err := decodeAnswer(raw, c, false)
	if err != nil {
		return nil, err
	}
	if a.Document == nil {
		return nil, errors.New("a ui.view.ask answer must be a document, not a redirect")
	}
	return a.Document, nil
}

// DecodeActionAnswer decodes and validates a ui.action.ask answer: a
// document, {"redirect": route} where route is exactly one of the same
// plugin's own page-entry routes, or {"job": {"event": name}} where name
// is in the plugin's own event namespace (ADR-0121 §8).
func DecodeActionAnswer(raw []byte, c Context) (ActionAnswer, error) {
	return decodeAnswer(raw, c, true)
}

// DecodeJobResult decodes a job's own answer: a document or a redirect,
// exactly like an action answer, but never another job.
func DecodeJobResult(raw []byte, c Context) (*Document, string, error) {
	a, err := decodeAnswer(raw, c, false)
	if err != nil {
		return nil, "", err
	}
	return a.Document, a.Redirect, nil
}

func buildDocument(rd *rawDocument, c Context) (*Document, error) {
	if rd.Version != Version {
		return nil, fmt.Errorf("document version %d is not supported (want %d)", rd.Version, Version)
	}
	if len(rd.Components) > MaxComponents {
		return nil, fmt.Errorf("document has %d components (max %d)", len(rd.Components), MaxComponents)
	}
	v := validator{c: c}
	d := &Document{Version: rd.Version, Title: rd.Title, Refresh: rd.Refresh}
	if r := rd.Refresh; r != nil && (r.EverySeconds < MinRefreshSeconds || r.EverySeconds > MaxRefreshSeconds) {
		return nil, fmt.Errorf("refresh every_s %d must be %d..%d", r.EverySeconds, MinRefreshSeconds, MaxRefreshSeconds)
	}
	if rd.Title != nil {
		v.text("title", *rd.Title)
	}
	for i, raw := range rd.Components {
		comp, err := decodeComponent(raw)
		if err != nil {
			return nil, fmt.Errorf("components[%d]: %w", i, err)
		}
		v.component(fmt.Sprintf("components[%d]", i), comp)
		d.Components = append(d.Components, comp)
	}
	if v.err != nil {
		return nil, v.err
	}
	return d, nil
}

func decodeComponent(raw json.RawMessage) (Component, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return Component{}, err
	}
	c := Component{Type: head.Type}
	var target any
	switch head.Type {
	case "heading":
		c.Heading = &Heading{}
		target = c.Heading
	case "text":
		c.Text = &TextBlock{}
		target = c.Text
	case "notice":
		c.Notice = &Notice{}
		target = c.Notice
	case "stat_tiles":
		c.StatTiles = &StatTiles{}
		target = c.StatTiles
	case "table":
		c.Table = &Table{}
		target = c.Table
	case "list":
		c.List = &List{}
		target = c.List
	case "empty_state":
		c.EmptyState = &EmptyState{}
		target = c.EmptyState
	case "button":
		c.Button = &Button{}
		target = c.Button
	case "form":
		c.Form = &Form{}
		target = c.Form
	case "suggestions":
		c.Suggestions = &Suggestions{}
		target = c.Suggestions
	case "qr":
		c.QR = &QR{}
		target = c.QR
	case "link":
		c.Link = &Link{}
		target = c.Link
	case "wizard_step":
		c.WizardStep = &WizardStep{}
		target = c.WizardStep
	case "confirm":
		c.Confirm = &Confirm{}
		target = c.Confirm
	case "item_list":
		c.ItemList = &ItemList{}
		target = c.ItemList
	case "chat":
		c.Chat = &Chat{}
		target = c.Chat
	case "toolbar":
		c.Toolbar = &Toolbar{}
		target = c.Toolbar
	case "actions":
		c.Actions = &Actions{}
		target = c.Actions
	case "time_grid":
		c.TimeGrid = &TimeGrid{}
		target = c.TimeGrid
	case "month_grid":
		c.MonthGrid = &MonthGrid{}
		target = c.MonthGrid
	default:
		return Component{}, fmt.Errorf("unknown component type %q", head.Type)
	}
	if err := strictDecode(raw, target); err != nil {
		return Component{}, fmt.Errorf("%s: %w", head.Type, err)
	}
	return c, nil
}

// validator collects the first error.
type validator struct {
	c   Context
	err error
	// wizard: a wizard_step was seen (one per document); pagingParams: the
	// query keys paged tables use (each table its own).
	wizard       bool
	pagingParams map[string]bool
	qrs          int
	confirms     int
	itemLists    int
	chats        int
	// calendar components: at most one of each per document.
	toolbars, timeGrids, monthGrids int
	// approved: per action name, whether its button/form asks a PIN; one
	// action name has one answer (core keeps one approval rule per action).
	approved map[string]bool
}

func (v *validator) fail(format string, a ...any) {
	if v.err == nil {
		v.err = fmt.Errorf(format, a...)
	}
}

func (v *validator) str(where, s string) {
	if len(s) > MaxStringBytes {
		v.fail("%s exceeds %d bytes", where, MaxStringBytes)
	}
}

func (v *validator) text(where string, t Text) {
	switch {
	case (t.Key == "") == (t.Literal == nil):
		v.fail("%s must have exactly one of key or literal", where)
	case t.Literal != nil:
		v.str(where, *t.Literal)
	case !v.c.OwnKeys[t.Key]:
		v.fail("%s key %q is not in this plugin's own locale bundle", where, t.Key)
	}
}

// link validates a `link` component: https only, no user info, the default
// port, and a host the plugin's manifest link_hosts covers.
func (v *validator) link(where string, l *Link) {
	v.text(where+".label", l.Label)
	href := l.Href
	switch {
	case href == "":
		v.fail("%s href is required", where)
		return
	case len(href) > MaxLinkBytes:
		v.fail("%s href is %d bytes (max %d)", where, len(href), MaxLinkBytes)
		return
	case !utf8.ValidString(href) || strings.IndexFunc(href, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0:
		v.fail("%s href must be a URL without spaces or control characters", where)
		return
	}
	u, err := url.Parse(href)
	switch {
	case err != nil:
		v.fail("%s href is not a URL", where)
	case u.Scheme != "https":
		v.fail("%s href must be an https URL", where)
	case u.User != nil:
		v.fail("%s href must not carry user info", where)
	case u.Hostname() == "":
		v.fail("%s href has no host", where)
	case !plugins.LinkPortAllowed(u.Hostname(), u.Port()):
		v.fail("%s href must use the default port", where)
	case len(v.c.LinkHosts) == 0:
		v.fail("%s: the plugin's manifest declares no link_hosts, so it may draw no link", where)
	case !plugins.LinkHostAllowed(u.Hostname(), v.c.LinkHosts):
		v.fail("%s href host %q is not one of the plugin's link_hosts", where, u.Hostname())
	}
}

func (v *validator) name(where, kind, s string) {
	if !nameRe.MatchString(s) {
		v.fail("%s %s %q must match [a-z0-9][a-z0-9_]{0,63}", where, kind, s)
	}
}

func (v *validator) cell(where string, c Cell, want string) {
	switch c.Kind {
	case "":
		return
	case "text":
		v.str(where, c.Text)
	case "money":
		if !currencyRe.MatchString(c.Money.Currency) {
			v.fail("%s currency %q must be an ISO-4217 code (three upper-case letters)", where, c.Money.Currency)
		} else if !httpx.IsKnownCurrency(c.Money.Currency) {
			// An unknown code would be formatted with a guessed 2 decimals
			// (CLF has 4: a 100x display error), so only the till's own
			// currency registry is accepted.
			v.fail("%s currency %q is not one the till knows", where, c.Money.Currency)
		}
	}
	if want != "" && c.Kind != want {
		v.fail("%s is a %s cell in a %s column (kind mismatch)", where, c.Kind, want)
	}
}

func (v *validator) component(where string, c Component) {
	v.seamComponent(where, c.Type)
	switch c.Type {
	case "heading":
		v.heading(where, c.Heading)
	case "text":
		v.text(where+".text", c.Text.Text)
	case "notice":
		switch c.Notice.Level {
		case "info", "warn", "error":
		default:
			v.fail("%s notice level %q must be info, warn or error", where, c.Notice.Level)
		}
		v.text(where+".text", c.Notice.Text)
	case "stat_tiles":
		if len(c.StatTiles.Tiles) > MaxTiles {
			v.fail("%s has %d tiles (max %d)", where, len(c.StatTiles.Tiles), MaxTiles)
		}
		for i, t := range c.StatTiles.Tiles {
			w := fmt.Sprintf("%s.tiles[%d]", where, i)
			v.text(w+".label", t.Label)
			v.cell(w+".value", t.Value, "")
		}
	case "table":
		t := c.Table
		if len(t.Columns) == 0 || len(t.Columns) > MaxTableCols {
			v.fail("%s has %d columns (1..%d)", where, len(t.Columns), MaxTableCols)
		}
		if len(t.Rows) > MaxTableRows {
			v.fail("%s has %d rows (max %d)", where, len(t.Rows), MaxTableRows)
		}
		for i, col := range t.Columns {
			w := fmt.Sprintf("%s.columns[%d]", where, i)
			switch col.Kind {
			case "text", "number", "money":
			default:
				v.fail("%s kind %q must be text, number or money", w, col.Kind)
			}
			v.text(w+".label", col.Label)
		}
		for i, row := range t.Rows {
			if len(row) != len(t.Columns) {
				v.fail("%s.rows[%d] has %d cells for %d columns", where, i, len(row), len(t.Columns))
				continue
			}
			for j, cell := range row {
				v.cell(fmt.Sprintf("%s.rows[%d][%d]", where, i, j), cell, t.Columns[j].Kind)
			}
		}
		if t.Paging != nil {
			v.paging(where+".paging", t.Paging)
		}
		v.rowAction(where, t)
	case "list":
		if len(c.List.Items) > MaxListItems {
			v.fail("%s has %d items (max %d)", where, len(c.List.Items), MaxListItems)
		}
		for i, it := range c.List.Items {
			v.text(fmt.Sprintf("%s.items[%d]", where, i), it)
		}
		if ic := c.List.Icons; len(ic) > 0 {
			if !c.List.Plain || len(ic) != len(c.List.Items) {
				v.fail("%s icons need a plain list and one icon per item", where)
			}
			for i, name := range ic {
				v.actionIcon(fmt.Sprintf("%s.icons[%d]", where, i), name)
			}
		}
	case "empty_state":
		e := c.EmptyState
		v.text(where+".title", e.Title)
		if e.Body != nil {
			v.text(where+".body", *e.Body)
		}
		if e.Action != nil {
			v.name(where+".action", "action", e.Action.Action)
			v.text(where+".action.label", e.Action.Label)
		}
	case "button":
		b := c.Button
		v.name(where, "action", b.Action)
		v.approval(where, b.Action, b.Approval)
		v.text(where+".label", b.Label)
		switch b.Style {
		case "", "primary", "secondary", "danger":
		default:
			v.fail("%s style %q must be primary, secondary or danger", where, b.Style)
		}
	case "form":
		v.form(where, c.Form)
	case "suggestions":
		v.suggestions(where, c.Suggestions)
	case "qr":
		q := c.QR
		switch {
		case q.Data == "" || len(q.Data) > MaxQRDataBytes:
			v.fail("%s data must be 1..%d bytes", where, MaxQRDataBytes)
		case !utf8.ValidString(q.Data) || strings.ContainsRune(q.Data, 0):
			v.fail("%s data must be UTF-8 text without NUL", where)
		case v.qrs >= MaxQRCodes:
			v.fail("%s: a document has at most %d qr components", where, MaxQRCodes)
		case v.err == nil:
			// Encoded once, here; a refused document is never encoded further.
			png, err := qrcode.Encode(q.Data, qrcode.Medium, qrModulePixels)
			if err != nil {
				v.fail("%s data cannot be encoded as a QR code: %v", where, err)
			}
			q.png = png
		}
		v.qrs++
		if q.Label != nil {
			v.text(where+".label", *q.Label)
		}
	case "link":
		v.link(where, c.Link)
	case "confirm":
		if !proposalIDRe.MatchString(c.Confirm.Proposal) {
			v.fail("%s proposal must be a proposal id", where)
		}
		if v.confirms++; v.confirms > MaxConfirms {
			v.fail("%s: a document has at most %d confirm components", where, MaxConfirms)
		}
	case "item_list":
		il := c.ItemList
		if len(il.Items) == 0 || len(il.Items) > MaxItemListItems {
			v.fail("%s needs 1..%d items", where, MaxItemListItems)
		}
		for _, id := range il.Items {
			if !itemIDRe.MatchString(id) {
				v.fail("%s: an item id must match %s", where, itemIDRe)
				break
			}
		}
		if il.Missing < 0 || il.Missing > 15 {
			v.fail("%s missing must be 0..15", where)
		}
		if v.itemLists++; v.itemLists > MaxItemLists {
			v.fail("%s: a document has at most %d item_list components", where, MaxItemLists)
		}
	case "chat":
		v.chat(where, c.Chat)
	case "toolbar":
		v.toolbar(where, c.Toolbar)
	case "actions":
		v.actions(where, c.Actions)
	case "time_grid":
		v.timeGrid(where, c.TimeGrid)
	case "month_grid":
		v.monthGrid(where, c.MonthGrid)
	case "wizard_step":
		w := c.WizardStep
		if v.wizard {
			v.fail("%s: a document has at most one wizard_step", where)
		}
		v.wizard = true
		if len(w.Steps) < MinWizardSteps || len(w.Steps) > MaxWizardSteps {
			v.fail("%s has %d steps (%d..%d)", where, len(w.Steps), MinWizardSteps, MaxWizardSteps)
		}
		if w.Current < 1 || w.Current > len(w.Steps) {
			v.fail("%s current %d must be a step number, 1..%d", where, w.Current, len(w.Steps))
		}
		for i, st := range w.Steps {
			v.text(fmt.Sprintf("%s.steps[%d]", where, i), st)
		}
	}
}

func (v *validator) paging(where string, p *Paging) {
	if p.Page < 1 || p.Page > MaxTablePage {
		v.fail("%s page %d must be 1..%d", where, p.Page, MaxTablePage)
	}
	if (p.Pages == nil) == (p.HasNext == nil) {
		v.fail("%s must give exactly one of pages or has_next", where)
	} else if p.Pages != nil && (*p.Pages < p.Page || *p.Pages > MaxTablePage) {
		v.fail("%s pages %d must be at least page (%d) and at most %d", where, *p.Pages, p.Page, MaxTablePage)
	}
	param := p.ParamName()
	v.name(where, "param", param)
	if v.pagingParams == nil {
		v.pagingParams = map[string]bool{}
	}
	if v.pagingParams[param] {
		v.fail("%s param %q is used by two tables; give each its own", where, param)
	}
	v.pagingParams[param] = true
}

// rowAction validates a table's row_action/row_keys pair (ut-docs#7468).
// Keys are opaque ids, never personal data: they appear in the HTML.
func (v *validator) rowAction(where string, t *Table) {
	if t.RowAction == nil && t.RowKeys == nil {
		return
	}
	switch {
	case t.RowAction == nil:
		v.fail("%s has row_keys but no row_action", where)
		return
	case t.RowKeys == nil:
		v.fail("%s has a row_action but no row_keys", where)
		return
	case v.c.Seam != "":
		v.fail("%s: a row action is not allowed in the %s seam", where, v.c.Seam)
		return
	case len(t.RowKeys) != len(t.Rows):
		v.fail("%s has %d row_keys for %d rows", where, len(t.RowKeys), len(t.Rows))
		return
	}
	ra := t.RowAction
	v.name(where+".row_action", "action", ra.Action)
	v.text(where+".row_action.label", ra.Label)
	switch ra.Style {
	case "", "secondary", "danger":
	default:
		v.fail("%s.row_action style %q must be secondary or danger", where, ra.Style)
	}
	if ra.Style == "danger" && ra.Confirm == nil {
		v.fail("%s.row_action style danger needs a confirm text", where)
	}
	if ra.Confirm != nil {
		v.text(where+".row_action.confirm", *ra.Confirm)
	}
	for i, k := range t.RowKeys {
		if k != nil && !itemIDRe.MatchString(*k) {
			v.fail("%s.row_keys[%d]: a row key must match %s", where, i, itemIDRe)
		}
	}
}

// approval checks a button's or form's manager-PIN request.
func (v *validator) approval(where, action string, a Approval) {
	if a.Approve == "" {
		if a.ApproveSummary != nil || len(a.ApproveContext) > 0 {
			v.fail("%s: approve_summary and approve_context need approve", where)
		}
	} else {
		if a.Approve != "manager" {
			v.fail("%s approve %q must be manager", where, a.Approve)
		}
		if a.ApproveSummary == nil {
			v.fail("%s approve needs an approve_summary", where)
		} else {
			v.text(where+".approve_summary", *a.ApproveSummary)
		}
		if len(a.ApproveContext) > MaxApproveContext {
			v.fail("%s approve_context has %d lines (max %d)", where, len(a.ApproveContext), MaxApproveContext)
		}
		for i, x := range a.ApproveContext {
			v.text(fmt.Sprintf("%s.approve_context[%d]", where, i), x)
		}
	}
	if v.approved == nil {
		v.approved = map[string]bool{}
	}
	if was, seen := v.approved[action]; seen && was != (a.Approve != "") {
		v.fail("%s: action %q is approved on one control and not on another (approve)", where, action)
	}
	v.approved[action] = a.Approve != ""
}

func (v *validator) form(where string, f *Form) {
	v.name(where, "action", f.Action)
	v.approval(where, f.Action, f.Approval)
	if f.Approve != "" {
		for _, fl := range f.Fields {
			if fl.Kind == "file" {
				v.fail("%s: an approve form cannot have a file field", where)
			}
		}
	}
	v.text(where+".submit", f.Submit)
	if len(f.Fields) > MaxFormFields {
		v.fail("%s has %d fields (max %d)", where, len(f.Fields), MaxFormFields)
	}
	seen := map[string]bool{}
	for i, fl := range f.Fields {
		w := fmt.Sprintf("%s.fields[%d]", where, i)
		v.name(w, "name", fl.Name)
		if seen[fl.Name] {
			v.fail("%s name %q used twice in one form", w, fl.Name)
		}
		seen[fl.Name] = true
		v.text(w+".label", fl.Label)
		if len(fl.Options) > 0 && fl.Kind != "select" {
			v.fail("%s options are only for a select field", w)
		}
		if fl.Query != "" && fl.Kind != "customer" {
			v.fail("%s query is only for a customer field", w)
		}
		hasValue := len(fl.Value) > 0 && string(fl.Value) != "null"
		v.stepper(w, fl, hasValue)
		switch fl.Kind {
		case "text", "number":
			if hasValue {
				var s string
				if json.Unmarshal(fl.Value, &s) != nil {
					v.fail("%s value must be a string", w)
				}
				v.str(w+".value", s)
				if fl.Kind == "number" && s != "" && !numberRe.MatchString(s) {
					v.fail("%s value %q must be a plain decimal string", w, s)
				}
			}
		case "money":
			if hasValue {
				var n int64
				if !numberRe.Match(fl.Value) || bytes.ContainsRune(fl.Value, '.') || json.Unmarshal(fl.Value, &n) != nil {
					v.fail("%s value must be an integer amount in minor units", w)
				} else if n < 0 {
					// The money input only accepts an unsigned amount, so a
					// negative pre-fill could never be submitted back.
					v.fail("%s value must not be negative", w)
				}
			}
		case "date":
			if hasValue {
				var s string
				if json.Unmarshal(fl.Value, &s) != nil || !ValidDate(s) {
					v.fail("%s value must be a real date written YYYY-MM-DD", w)
				}
			}
		case "toggle":
			if hasValue {
				var b bool
				if json.Unmarshal(fl.Value, &b) != nil {
					v.fail("%s value must be true or false", w)
				}
			}
		case "secret":
			if hasValue {
				v.fail("%s is a secret field: its value is never sent to the page", w)
			}
		case "file":
			// ut-docs#3793: the operator's file reaches the plugin as an
			// upload handle; only an entry with a declared size cap may ask.
			if !v.c.Uploads {
				v.fail("%s is a file field, but this page entry declares no config.upload_max_mb", w)
			}
			if hasValue {
				v.fail("%s is a file field: it takes no value", w)
			}
		case "select":
			if len(fl.Options) == 0 || len(fl.Options) > MaxSelectOptions {
				v.fail("%s select needs 1..%d options", w, MaxSelectOptions)
			}
			ok := !hasValue
			var val string
			if hasValue && json.Unmarshal(fl.Value, &val) != nil {
				v.fail("%s value must be a string", w)
			}
			for j, o := range fl.Options {
				v.str(fmt.Sprintf("%s.options[%d].value", w, j), o.Value)
				v.text(fmt.Sprintf("%s.options[%d].label", w, j), o.Label)
				if hasValue && o.Value == val {
					ok = true
				}
			}
			if !ok {
				v.fail("%s value %q is not one of its options", w, val)
			}
		case "customer":
			// Owner 2026-12-16 (design S1): core draws the picker; the
			// plugin names only an already-linked id and a search to open with.
			if !v.c.CustomersPick {
				v.fail("%s is a customer field, but the plugin does not hold customers:pick", w)
			}
			if hasValue {
				var id string
				if json.Unmarshal(fl.Value, &id) != nil || !plugins.ValidCustomerID(id) {
					v.fail("%s value must be a customer id (1..64 of A-Z a-z 0-9 -)", w)
				}
			}
			v.str(w+".query", fl.Query)
			if hasControl(fl.Query) || len(fl.Query) > MaxCustomerQueryBytes {
				v.fail("%s query must be one short line", w)
			}
		default:
			v.fail("%s kind %q must be text, number, money, select, toggle, secret, customer, file or date", w, fl.Kind)
		}
	}
}
