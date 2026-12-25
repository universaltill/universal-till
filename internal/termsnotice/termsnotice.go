// Package termsnotice holds the pure parts of the terms change notice: a new
// version of the Merchant Terms or of the Data Processing Agreement is shown
// on the till to a manager or the owner, who presses "I have read this"
// (ADR-0289; Merchant Terms clause 21: "If we have no email address for you,
// we show the notice in the till instead").
//
// A notice reaches the till from the cloud (internal/cloudsync asks for it)
// or in the build (Bundled, for a till that never reaches the cloud). This
// package re-validates everything the cloud sends, decides what may be shown
// now and keeps the receipt. It does no I/O and imports nothing from the rest
// of the till.
//
// A notice never blocks: nothing here decides whether a sale may happen, a
// cashier sees at most one small line, and the page is never opened while a
// basket or a tender is open.
package termsnotice

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kinds of a notice.
const (
	// KindNotice: the change needs no new acceptance; reading is all.
	KindNotice = "notice"
	// KindAcceptance: a new Merchant Terms version. It is shown the same way;
	// the acceptance follows the rule the till already has when it connects
	// to the cloud (internal/enroll.AcceptedTerms), which never blocks a sale.
	KindAcceptance = "acceptance"
)

// Documents a notice can be about.
const (
	DocMerchantTerms = "merchant-terms"
	DocDPA           = "dpa"
)

// FallbackLang is the language every notice carries. A wire language tag.
const FallbackLang = "en-gb" // core-neutral:allow a language tag of the ADR-0289 wire contract, not a country rule

// Limits. The cloud applies the same ones (ut-cloud internal/terms).
const (
	MaxTitle = 120
	MaxBody  = 6000
	MaxURL   = 300
	// MaxItems bounds one answer of the cloud.
	MaxItems = 10
	// MaxAnswerBytes bounds the whole answer.
	MaxAnswerBytes = 256 << 10
	// PeriodDays is the notice period of Merchant Terms clause 22.
	PeriodDays = 30
	// MaxLater: after this many "Later" the page is not opened by itself.
	MaxLater = 3
)

// linkHost is the only host a notice may link to.
const linkHost = "universaltill.com"

// Routes and audit actions.
const (
	PathPage       = "/terms-notice"
	PathRead       = "/api/terms-notice/read"
	PathLater      = "/api/terms-notice/later"
	AuditRead      = "terms_notice_read"
	AuditPostponed = "terms_notice_postponed"
)

// Settings keys. Both sit under "marketplace.terms_", which is per till
// and never copied to a joining till (data.PerTillSettingPrefixes,
// db.TillCloudIdentityPrefixes): each till pulls and reports for itself, and
// the cloud tells the other tills of the shop that the notice was read.
const (
	KeyPulled = "marketplace.terms_notice_pulled" // JSON: the cloud's last answer, cleaned
	KeyState  = "marketplace.terms_notice_state"  // JSON: State
)

// Text is one language's title and body. The body is plain text: paragraphs
// separated by a blank line, list lines starting "- ", and the tokens
// {applies_from}, {last_day} and {url}.
type Text struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Notice is one change notice, as the cloud sends it and as the build
// carries it. ToldAt, LastDay and ReadAt are what the cloud knows about this
// shop; empty in the build and for a shop that was not told yet.
type Notice struct {
	ID            string          `json:"id"`
	Document      string          `json:"document"`
	Version       string          `json:"version"`
	Kind          string          `json:"kind"`
	EffectiveDate string          `json:"effective_date"`
	URL           string          `json:"url"`
	Texts         map[string]Text `json:"texts"`
	ToldAt        string          `json:"told_at"`
	LastDay       string          `json:"last_day"`
	ReadAt        string          `json:"read_at"`
}

var (
	idRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,62}$`)
	langRe  = regexp.MustCompile(`^[a-z]{2,3}(-[a-z0-9]{2,8})?$`)
	tokenRe = regexp.MustCompile(`\{[^{}]*\}`)
	tokens  = map[string]bool{"{applies_from}": true, "{last_day}": true, "{url}": true}
)

func checkText(t Text) error {
	title, body := strings.TrimSpace(t.Title), strings.TrimSpace(t.Body)
	if title == "" || body == "" || utf8.RuneCountInString(title) > MaxTitle || utf8.RuneCountInString(body) > MaxBody {
		return errors.New("title or body missing or too long")
	}
	for _, r := range title + body {
		if r != '\n' && unicode.IsControl(r) {
			return errors.New("control character")
		}
	}
	if strings.ContainsRune(title, '\n') {
		return errors.New("title has a line break")
	}
	for _, tok := range tokenRe.FindAllString(title+" "+body, -1) {
		if !tokens[tok] {
			return fmt.Errorf("unknown token %s", tok)
		}
	}
	return nil
}

func checkURL(raw string) error {
	if raw == "" || len(raw) > MaxURL {
		return errors.New("link missing or too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != linkHost || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("link is not a plain https address on universaltill.com")
	}
	if !strings.Contains(u.Path, "/legal/") || strings.Contains(u.Path, "..") {
		return errors.New("link is not a legal page")
	}
	return nil
}

func validTime(s string) string {
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return ""
	}
	return s
}

// Clean re-checks a notice in full and returns the copy the till keeps. An
// error means the notice is not shown at all. A broken extra language only
// drops that language; the cloud's dates about the shop are kept only when
// they parse. The input is not modified.
func Clean(n Notice) (Notice, error) {
	switch {
	case !idRe.MatchString(n.ID) || !idRe.MatchString(n.Version):
		return Notice{}, errors.New("bad id or version")
	case n.Document != DocMerchantTerms && n.Document != DocDPA:
		return Notice{}, errors.New("unknown document")
	case n.Kind != KindNotice && n.Kind != KindAcceptance:
		return Notice{}, errors.New("unknown kind")
	case n.Kind == KindAcceptance && n.Document != DocMerchantTerms:
		return Notice{}, errors.New("only the Merchant Terms are accepted")
	}
	if _, err := time.Parse("2006-01-02", n.EffectiveDate); err != nil {
		return Notice{}, errors.New("bad effective date")
	}
	if err := checkURL(n.URL); err != nil {
		return Notice{}, err
	}
	en, ok := n.Texts[FallbackLang]
	if !ok {
		return Notice{}, errors.New("no en-gb text")
	}
	if err := checkText(en); err != nil {
		return Notice{}, fmt.Errorf("en-gb: %w", err)
	}
	out := n
	out.Texts = map[string]Text{FallbackLang: en}
	for lang, t := range n.Texts {
		if lang != FallbackLang && langRe.MatchString(lang) && checkText(t) == nil {
			out.Texts[lang] = t
		}
	}
	out.ToldAt, out.ReadAt = validTime(n.ToldAt), validTime(n.ReadAt)
	out.LastDay = ""
	if _, err := time.Parse("2006-01-02", n.LastDay); err == nil && out.ToldAt != "" {
		out.LastDay = n.LastDay
	}
	return out, nil
}

// bundled is the catalogue this build carries, for a till that never reaches
// the cloud. It is empty in the first release: a notice joins it in the
// release that follows the legal approval of its text (ADR-0289 decision 3).
var bundled = []Notice{}

// Bundled lists the notices this build carries.
func Bundled() []Notice { return append([]Notice(nil), bundled...) }

// Merge joins the build's notices and the cloud's. A notice both carry is
// listed once, as the cloud's copy (it knows what the shop was told). Oldest
// version first, so a shop reads the changes in order.
func Merge(build, pulled []Notice) []Notice {
	byID := map[string]Notice{}
	for _, n := range build {
		byID[n.ID] = n
	}
	for _, n := range pulled {
		byID[n.ID] = n
	}
	out := make([]Notice, 0, len(byID))
	for _, n := range byID {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EffectiveDate != out[j].EffectiveDate {
			return out[i].EffectiveDate < out[j].EffectiveDate
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ParsePulled decodes the stored answer of the cloud; each item is cleaned
// again (a stored value is not trusted either). Anything unreadable is an
// empty list.
func ParsePulled(raw string) []Notice {
	var items []Notice
	if raw == "" || len(raw) > MaxAnswerBytes || json.Unmarshal([]byte(raw), &items) != nil {
		return nil
	}
	var out []Notice
	for _, it := range items {
		if c, err := Clean(it); err == nil && len(out) < MaxItems {
			out = append(out, c)
		}
	}
	return out
}

// EncodePulled is the stored form of a cleaned list.
func EncodePulled(items []Notice) string {
	if len(items) == 0 {
		return ""
	}
	b, err := json.Marshal(items)
	if err != nil {
		return ""
	}
	return string(b)
}

// PickText returns the text for a UI locale in any spelling ("de", "de-AT",
// "de_DE"): the exact tag, else a text of the same language, else English.
// It also returns the tag of the text it picked.
func PickText(n Notice, locale string) (string, Text) {
	l := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(locale), "_", "-"))
	if t, ok := n.Texts[l]; ok {
		return l, t
	}
	if primary, _, _ := strings.Cut(l, "-"); primary != "" {
		best := ""
		for tag := range n.Texts {
			if p, _, _ := strings.Cut(tag, "-"); p == primary && (best == "" || tag < best) {
				best = tag
			}
		}
		if best != "" {
			return best, n.Texts[best]
		}
	}
	return FallbackLang, n.Texts[FallbackLang]
}

// Fill replaces the three tokens with this shop's own values. Any other
// brace text stays as it is.
func Fill(s, appliesFrom, lastDay, link string) string {
	return strings.NewReplacer("{applies_from}", appliesFrom, "{last_day}", lastDay, "{url}", link).Replace(s)
}

// Block is one paragraph (Text) or one list (Items) of a body.
type Block struct {
	Text  string
	Items []string
}

// Blocks splits a body into paragraphs and lists for the template, which
// escapes every string: a notice is plain text, never markup.
func Blocks(body string) []Block {
	var out []Block
	for _, para := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n") {
		var text []string
		var items []string
		flush := func() {
			if len(text) > 0 {
				out = append(out, Block{Text: strings.Join(text, " ")})
				text = nil
			}
			if len(items) > 0 {
				out = append(out, Block{Items: items})
				items = nil
			}
		}
		for _, line := range strings.Split(para, "\n") {
			line = strings.TrimSpace(line)
			switch {
			case line == "":
			case strings.HasPrefix(line, "- "):
				if len(text) > 0 {
					flush()
				}
				items = append(items, strings.TrimSpace(line[2:]))
			case len(items) > 0:
				items[len(items)-1] += " " + line // a wrapped list line
			default:
				text = append(text, line)
			}
		}
		flush()
	}
	return out
}

// ukZone is where the last day is counted (the notices say "UK time"). A
// device without zone data counts in UTC, which is at most one hour away.
var ukZone = func() *time.Location {
	if loc, err := time.LoadLocation("Europe/London"); err == nil { // core-neutral:allow the terms' own governing time zone (Merchant Terms, UK time), not a market rule
		return loc
	}
	return time.UTC
}()

// LastDay is the last day (YYYY-MM-DD) on which a shop told at told may end
// the terms without charge: the day it was told plus PeriodDays.
func LastDay(told time.Time) string {
	return told.In(ukZone).AddDate(0, 0, PeriodDays).Format("2006-01-02")
}

// Entry is this till's record for one notice.
type Entry struct {
	Version string `json:"version"`
	// ShownAt is the first time this till showed the full notice to a manager.
	ShownAt string `json:"shown_at,omitempty"`
	// ReadAt, ReadBy, Role, Locale, AppVersion: the press. ReadBy is the
	// local user id (the approver's after a PIN elevation); it never leaves
	// the till.
	ReadAt     string `json:"read_at,omitempty"`
	ReadBy     string `json:"read_by,omitempty"`
	Role       string `json:"role,omitempty"`
	Locale     string `json:"locale,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
	// LaterCount and LastPromptAt drive the cadence.
	LaterCount   int    `json:"later_count,omitempty"`
	LastPromptAt string `json:"last_prompt_at,omitempty"`
	// Reported is what the cloud has confirmed: "", "shown" or "read".
	Reported string `json:"reported,omitempty"`
}

// State is this till's record, by notice id.
type State map[string]Entry

// ParseState decodes the stored state; anything unreadable is empty.
func ParseState(raw string) State {
	st := State{}
	if raw == "" || len(raw) > MaxAnswerBytes || json.Unmarshal([]byte(raw), &st) != nil {
		return State{}
	}
	return st
}

// Encode is the stored form (keys sorted by encoding/json).
func (s State) Encode() string {
	b, err := json.Marshal(s)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func (s State) with(id string, e Entry) State {
	out := make(State, len(s)+1)
	for k, v := range s {
		out[k] = v
	}
	out[id] = e
	return out
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func parse(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// isRead: a manager pressed on this till, or the cloud says the shop read it
// elsewhere (another till, or the owner on my.).
func isRead(n Notice, e Entry) bool { return e.ReadAt != "" || n.ReadAt != "" }

// Open lists the notices nobody of the shop has read yet.
func Open(notices []Notice, st State) []Notice {
	var out []Notice
	for _, n := range notices {
		if !isRead(n, st[n.ID]) {
			out = append(out, n)
		}
	}
	return out
}

// ToldAt is the day the shop was told: the earlier of the cloud's day and
// this till's first showing. Zero when neither exists.
func ToldAt(n Notice, e Entry) time.Time {
	cloud, local := parse(n.ToldAt), parse(e.ShownAt)
	switch {
	case cloud.IsZero():
		return local
	case local.IsZero() || cloud.Before(local):
		return cloud
	}
	return local
}

// Flags are the facts about the caller and the till the decision needs.
type Flags struct {
	Manager bool // the session holds the settings grant
	Demo    bool
	// Busy: a basket holds a line or a tender is pending on this till.
	Busy bool
}

// Decision is what may be shown now.
type Decision struct {
	// Prompt: open the notice page at this manager's admin navigation.
	Prompt bool
	// Chip: a manager may be reminded quietly (the notification centre row).
	Chip bool
	// Line: the caller is not a manager. The till shows such a person
	// nothing: the centre row needs the "settings" action (ADR-0193).
	Line bool
	// NoticeID is the notice to show (the oldest open one).
	NoticeID string
}

// Due decides what may be shown now. Nothing here blocks a sale.
func Due(notices []Notice, st State, now time.Time, f Flags) Decision {
	open := Open(notices, st)
	if len(open) == 0 || f.Demo {
		return Decision{}
	}
	n := open[0]
	d := Decision{NoticeID: n.ID}
	if !f.Manager {
		d.Line = true
		return d
	}
	d.Chip = true
	e := st[n.ID]
	if f.Busy || e.LaterCount >= MaxLater {
		return d
	}
	if last := parse(e.LastPromptAt); !last.IsZero() && sameDay(last.In(now.Location()), now) {
		return d // at most one full page per calendar day
	}
	d.Prompt = true
	return d
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// Shown records that the full notice was rendered to a manager. The first
// time stays for ever (the day told must not move). prompt is true when the
// gate opened the page: only that counts for the once-a-day cadence.
func Shown(st State, n Notice, now time.Time, prompt bool) State {
	e := st[n.ID]
	e.Version = n.Version
	if e.ShownAt == "" {
		e.ShownAt = stamp(now)
	}
	if prompt {
		e.LastPromptAt = stamp(now)
	}
	return st.with(n.ID, e)
}

// Later records one "Later".
func Later(st State, n Notice, now time.Time) State {
	e := st[n.ID]
	e.Version = n.Version
	if e.ShownAt == "" {
		e.ShownAt = stamp(now)
	}
	e.LaterCount++
	e.LastPromptAt = stamp(now)
	return st.with(n.ID, e)
}

// ReadInput is one press of "I have read this".
type ReadInput struct {
	Now        time.Time
	By         string // local user id; the approver's after an elevation
	Role       string // "manager" or "owner"
	Locale     string // language of the text that was shown
	AppVersion string
}

// MarkRead records the press. A second press keeps the first: first is false
// and the state is returned unchanged.
func MarkRead(st State, n Notice, in ReadInput) (out State, first bool) {
	e := st[n.ID]
	if e.ReadAt != "" {
		return st, false
	}
	e.Version = n.Version
	if e.ShownAt == "" {
		e.ShownAt = stamp(in.Now)
	}
	e.ReadAt, e.ReadBy, e.Role, e.Locale, e.AppVersion = stamp(in.Now), in.By, in.Role, in.Locale, in.AppVersion
	return st.with(n.ID, e), true
}

// Report is what the till tells the cloud about one notice: never who.
type Report struct {
	NoticeID   string
	Version    string
	ShownAt    string
	ReadAt     string // "" = shown only
	Role       string
	Locale     string
	AppVersion string
}

func (r Report) level() string {
	if r.ReadAt != "" {
		return "read"
	}
	return "shown"
}

// PendingReports lists what the cloud has not confirmed yet, in id order.
func PendingReports(st State) []Report {
	var out []Report
	for id, e := range st {
		if e.ShownAt == "" || e.Reported == "read" || (e.Reported == "shown" && e.ReadAt == "") {
			continue
		}
		out = append(out, Report{NoticeID: id, Version: e.Version, ShownAt: e.ShownAt, ReadAt: e.ReadAt, Role: e.Role, Locale: e.Locale, AppVersion: e.AppVersion})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NoticeID < out[j].NoticeID })
	return out
}

// MarkReported records that the cloud confirmed a report.
func MarkReported(st State, r Report) State {
	e, ok := st[r.NoticeID]
	if !ok {
		return st
	}
	e.Reported = r.level()
	return st.with(r.NoticeID, e)
}

// waiting counts the open notices, for the gate. In memory, so no
// query runs per page render; set at start and after every pull or press.
var waiting atomic.Int32

// Waiting reports whether a notice waits for a manager.
func Waiting() bool { return waiting.Load() > 0 }

// Publish sets Waiting from the till's current notices and state.
func Publish(notices []Notice, st State) { waiting.Store(int32(len(Open(notices, st)))) }

// PublishFrom sets Waiting from a settings getter (called once at start).
func PublishFrom(get func(key string) string) {
	Publish(Merge(Bundled(), ParsePulled(get(KeyPulled))), ParseState(get(KeyState)))
}
