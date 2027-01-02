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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata" // the last day is a UK date also on a device without zone data (about 0.4 MB)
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
	AuditShown     = "terms_notice_shown"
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
	// AcceptRequired: the shop has no acceptance on record and is asked to
	// accept Version together with DPAVersion (accept.go). URL and DPAURL are
	// the two texts.
	AcceptRequired bool   `json:"accept_required,omitempty"`
	DPAVersion     string `json:"dpa_version,omitempty"`
	DPAURL         string `json:"dpa_url,omitempty"`
	// ChoiceDay is the day by which the shop chooses between accepting and
	// using the till without the cloud, as the cloud counts it; empty until a
	// till of the shop reported that page.
	ChoiceDay string `json:"choice_day,omitempty"`
	// Locked: that day passed without an answer, and our cloud locked its
	// service for this shop until it accepts. The till sells on.
	Locked bool `json:"locked,omitempty"`
	// StopOn: our cloud stops by itself, at once, when the shop answers "without
	// the cloud". False from a cloud that does not say.
	StopOn bool `json:"stop_on,omitempty"`
	// Build: this copy came with the till's build and the cloud has not
	// served the same id. Never read from the cloud or from a stored value.
	Build bool `json:"-"`
}

var (
	idRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,62}$`)
	langRe = regexp.MustCompile(`^[a-z]{2,3}(-[a-z0-9]{2,8})?$`)
	// linkPathRe: the path of a legal page, plain ASCII. No percent escape and
	// no other character, so nothing invisible (a control or a text direction
	// character) can sit in an address the page prints.
	linkPathRe = regexp.MustCompile(`^/[A-Za-z0-9/._-]+$`)
	tokenRe    = regexp.MustCompile(`\{[^{}]*\}`)
	tokens     = map[string]bool{"{applies_from}": true, "{last_day}": true, "{url}": true}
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
	if !linkPathRe.MatchString(u.Path) || !strings.HasSuffix(raw, u.Path) {
		return errors.New("link has a character a legal page's address never has")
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
	cleanAsk(&out)
	out.ToldAt, out.ReadAt = validTime(n.ToldAt), validTime(n.ReadAt)
	if _, err := time.Parse("2006-01-02", n.ChoiceDay); err != nil || !out.AcceptRequired {
		out.ChoiceDay = ""
	}
	out.Locked = n.Locked && out.AcceptRequired
	out.StopOn = n.StopOn && out.AcceptRequired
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

// ForBuild picks the build's notices this till is owed: only a till that
// accepted the Merchant Terms before the version could be accepted holds an
// older one. A till that never accepted them has nothing that could change,
// and one that accepted after the publication day accepted the new version
// itself. A till that accepted ON the publication day may have accepted
// either: it is shown the notice (one page too many is better than a shop
// that is never told), unless it recorded this very Merchant Terms version.
//
// acceptedVersion and acceptedAt are the till's stored acceptance (the
// Merchant Terms version, RFC 3339): enroll.RecordTermsAcceptance overwrites
// both at every acceptance, so they are the LATEST ones, which decide (pinned
// by TestTheStoredAcceptanceTimeIsTheLatestOne in internal/enroll). The till
// does not store an agreement version. The copies are marked Build.
func ForBuild(build []Notice, acceptedVersion, acceptedAt string) []Notice {
	accepted := parse(acceptedAt)
	if accepted.IsZero() {
		return nil
	}
	var out []Notice
	for _, n := range build {
		published, err := time.ParseInLocation("2006-01-02", n.EffectiveDate, ukZone)
		if err != nil || !accepted.Before(published.AddDate(0, 0, 1)) ||
			(n.Document == DocMerchantTerms && acceptedVersion == n.Version) {
			continue
		}
		n.Build = true
		out = append(out, n)
	}
	return out
}

// Merge joins the build's notices and the cloud's. A notice both carry is
// listed once, as the cloud's copy: the cloud's entry of the same id
// replaces the build's (it knows what the shop was told, and its text is the
// current one). Oldest version first, so a shop reads the changes in order.
func Merge(build, pulled []Notice) []Notice {
	byID := map[string]Notice{}
	for _, n := range build {
		n.Build = true
		byID[n.ID] = n
	}
	for _, n := range pulled {
		n.Build = false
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

// TextHash is the SHA-256 (lower-case hex) of one language's text as shown:
// the title, a NUL byte, the body, tokens unfilled. The cloud computes the
// same value (ut-cloud terms.NoticeTextHash); the till stores it at the
// first showing and sends it, so what a shop was shown can be proven later.
func TextHash(t Text) string {
	sum := sha256.Sum256([]byte(t.Title + "\x00" + t.Body))
	return hex.EncodeToString(sum[:])
}

// stored is how both values are kept: with the id of the shop they belong
// to. What a till showed for one shop, or what that shop's cloud sent, says
// nothing about another shop the till is paired with later.
type stored[T any] struct {
	StoreID string `json:"store_id"`
	Notices T      `json:"notices"`
}

// maxStoredBytes bounds a stored value: one full answer and its store id.
const maxStoredBytes = MaxAnswerBytes + 1<<10

// decodeFor reads a stored value for the shop storeID. ok is false when it
// is unreadable or belongs to another shop. A value without a store id was
// written before this till had a shop; it goes with the till to its first.
func decodeFor[T any](raw, storeID string) (v T, ok bool) {
	var s stored[T]
	if raw == "" || len(raw) > maxStoredBytes || json.Unmarshal([]byte(raw), &s) != nil ||
		(s.StoreID != "" && s.StoreID != storeID) {
		return v, false
	}
	return s.Notices, true
}

// ParsePulled decodes the stored answer of the cloud for the shop storeID;
// each item is cleaned again (a stored value is not trusted either). Anything
// unreadable, or another shop's, is an empty list.
func ParsePulled(raw, storeID string) []Notice {
	items, _ := decodeFor[[]Notice](raw, storeID)
	var out []Notice
	for _, it := range items {
		if c, err := Clean(it); err == nil && len(out) < MaxItems {
			out = append(out, c)
		}
	}
	return out
}

// EncodePulled is the stored form of a cleaned list of the shop storeID.
func EncodePulled(items []Notice, storeID string) string {
	if len(items) == 0 {
		return ""
	}
	b, err := json.Marshal(stored[[]Notice]{storeID, items})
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

// ukZone is where the last day is counted (the notices say "UK time"). The
// build carries the zone data (time/tzdata), so every device has it.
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

// UKDay is the UK calendar day (YYYY-MM-DD) of t: the day told is printed
// on the same clock as the last day, wherever the till stands.
func UKDay(t time.Time) string { return t.In(ukZone).Format("2006-01-02") }

// Entry is this till's record for one notice.
type Entry struct {
	Version string `json:"version"`
	// ShownAt is the first time this till showed the full notice to a
	// manager. ShownBy (the local user id; it never leaves the till),
	// ShownRole, ShownLocale, ShownAppVersion and TextSHA256 (TextHash of the
	// text in that language) are what was shown then, and to whom. FromBuild:
	// the notice came with the build, not from the cloud.
	ShownAt         string `json:"shown_at,omitempty"`
	ShownBy         string `json:"shown_by,omitempty"`
	ShownRole       string `json:"shown_role,omitempty"`
	ShownLocale     string `json:"shown_locale,omitempty"`
	ShownAppVersion string `json:"shown_app_version,omitempty"`
	TextSHA256      string `json:"text_sha256,omitempty"`
	FromBuild       bool   `json:"from_build,omitempty"`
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
	// PromptedEnd and PromptedApplies: the two full pages a till still opens
	// by itself after three times "Later" were opened.
	PromptedEnd     bool `json:"prompted_end,omitempty"`
	PromptedApplies bool `json:"prompted_applies,omitempty"`
	// Reported is what the cloud has confirmed: "", "shown" or "read".
	// StoppedReported: the cloud was told that this till stopped opening
	// the page by itself.
	Reported        string `json:"reported,omitempty"`
	StoppedReported bool   `json:"stopped_reported,omitempty"`
	// Refused is the report (Report.Key) the cloud refused for good. It is
	// not sent again; a later press is another report.
	Refused string `json:"refused,omitempty"`
	// CloudToldAt and CloudReadAt are the shop's stored days as the cloud
	// answered a receipt (WithAnswer). They stand in until the next pull
	// brings them with the notice.
	CloudToldAt string `json:"cloud_told_at,omitempty"`
	CloudReadAt string `json:"cloud_read_at,omitempty"`
	// Accepted*: the acceptance of an ask (accept.go). AcceptedBy is the
	// local user id and never leaves the till. AcceptedSent: the cloud has it.
	AcceptedAt     string `json:"accepted_at,omitempty"`
	AcceptedBy     string `json:"accepted_by,omitempty"`
	AcceptedRole   string `json:"accepted_role,omitempty"`
	AcceptedLocale string `json:"accepted_locale,omitempty"`
	AcceptedApp    string `json:"accepted_app_version,omitempty"`
	AcceptedDPA    string `json:"accepted_dpa_version,omitempty"`
	AcceptedText   string `json:"accepted_text_sha256,omitempty"` // "" = not in the window
	AcceptedSent   bool   `json:"accepted_sent,omitempty"`
	// Choice*: this till showed the page with the choice (choice.go).
	// ChoiceDay is the cloud's day from its answer to that report.
	ChoiceShownAt string `json:"choice_shown_at,omitempty"`
	ChoiceSHA256  string `json:"choice_text_sha256,omitempty"`
	ChoiceSent    bool   `json:"choice_sent,omitempty"`
	ChoiceDay     string `json:"choice_day,omitempty"`
	// Declined*: a manager answered "Use the till without the cloud".
	// DeclinedBy is the local user id and never leaves the till.
	DeclinedAt   string `json:"declined_at,omitempty"`
	DeclinedBy   string `json:"declined_by,omitempty"`
	DeclinedRole string `json:"declined_role,omitempty"`
	DeclinedSent bool   `json:"declined_sent,omitempty"`
	// Undecided*: the first press of "I may not decide this". No answer.
	UndecidedAt   string `json:"undecided_at,omitempty"`
	UndecidedRole string `json:"undecided_role,omitempty"`
	UndecidedSent bool   `json:"undecided_sent,omitempty"`
}

// State is this till's record, by notice id.
type State map[string]Entry

// ParseState decodes the stored state for the shop storeID; anything
// unreadable, or another shop's, is empty.
func ParseState(raw, storeID string) State {
	st, ok := decodeFor[State](raw, storeID)
	if !ok || st == nil {
		return State{}
	}
	return st
}

// Encode is the stored form for the shop storeID (keys sorted by
// encoding/json).
func (s State) Encode(storeID string) string {
	b, err := json.Marshal(stored[State]{storeID, s})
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
// elsewhere (another till, or the owner on my.). An ask is settled only by
// one of its two answers.
func isRead(n Notice, e Entry) bool {
	if n.AcceptRequired {
		return e.AcceptedAt != "" || e.DeclinedAt != ""
	}
	return e.ReadAt != "" || n.ReadAt != ""
}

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

// ToldAt is the day the shop was told. The cloud's day is the shop's day
// (the cloud takes its own receive time, so a till clock that is behind
// cannot shorten the period). Until the cloud has answered, this till's own
// first showing is a provisional day: the cloud's may be earlier (another
// till or my. showed the notice first, or this till's clock runs ahead) or
// later (this till's clock is behind). Zero when neither exists.
func ToldAt(n Notice, e Entry) time.Time {
	if cloud := parse(n.ToldAt); !cloud.IsZero() {
		return cloud
	}
	return parse(e.ShownAt)
}

// Stopped: three times "Later". The page no longer opens by itself, except
// for the two pages of extraDue.
func Stopped(e Entry) bool { return e.ReadAt == "" && e.LaterCount >= MaxLater }

// ReminderDays is how long before the last day a stopped notice is opened
// once more.
const ReminderDays = 7

// extraDue names the full page a stopped notice is still owed now: "end"
// from ReminderDays before the last day up to the last day, "applies" from
// the day after the last day (the first day the version takes the place of
// the earlier one for this shop). "" when none is owed. A page shown after
// the last day settles both.
func extraDue(n Notice, e Entry, now time.Time) string {
	told := ToldAt(n, e)
	if told.IsZero() {
		return ""
	}
	last, err := time.ParseInLocation("2006-01-02", LastDay(told), ukZone)
	if err != nil {
		return ""
	}
	today := now.In(ukZone)
	day := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, ukZone)
	switch {
	case day.After(last):
		if !e.PromptedApplies {
			return "applies"
		}
	case !day.Before(last.AddDate(0, 0, -ReminderDays)):
		if !e.PromptedEnd {
			return "end"
		}
	}
	return ""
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
	if f.Busy || (e.LaterCount >= MaxLater && extraDue(n, e, now) == "") {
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

// ShownInput is one rendering of the full notice to a manager.
type ShownInput struct {
	Now time.Time
	// Prompt: the gate opened the page (only that counts for the cadence).
	Prompt     bool
	By         string // local user id; never leaves the till
	Role       string // the user's role on this till; it has no owner role
	Locale     string // language of the text that was shown
	AppVersion string
}

// Shown records that the full notice was rendered to a manager. The first
// time stays for ever, with what was shown and to whom (the day told must
// not move, and what the shop was told must be provable). first is true for
// that first time: the caller then writes the audit row.
func Shown(st State, n Notice, in ShownInput) (out State, first bool) {
	e := st[n.ID]
	e.Version = n.Version
	if e.ShownAt == "" {
		first = true
		e.ShownAt = stamp(in.Now)
		e.ShownBy, e.ShownRole, e.ShownAppVersion, e.FromBuild = in.By, in.Role, in.AppVersion, n.Build
		lang, text := PickText(n, in.Locale)
		e.ShownLocale, e.TextSHA256 = lang, TextHash(text)
		if n.AcceptRequired {
			// The till's own accept page was shown, not the cloud's text.
			e.ShownLocale, e.TextSHA256 = in.Locale, ""
		}
	}
	if in.Prompt {
		// A page opened by the gate after three times "Later" is one of the
		// two extra pages; one shown after the last day settles both.
		if e.LaterCount >= MaxLater {
			switch extraDue(n, e, in.Now) {
			case "end":
				e.PromptedEnd = true
			case "applies":
				e.PromptedEnd, e.PromptedApplies = true, true
			}
		}
		e.LastPromptAt = stamp(in.Now)
	}
	return st.with(n.ID, e), first
}

// WasShown: this till has stored a showing of the full notice. Without one
// neither "Later" nor "I have read this" counts: a post without the page is
// not a shop that was told.
func WasShown(e Entry) bool { return e.ShownAt != "" }

// Later records one "Later". Refused (false, the state unchanged) when no
// showing is stored.
func Later(st State, n Notice, now time.Time) (State, bool) {
	e := st[n.ID]
	if !WasShown(e) {
		return st, false
	}
	e.Version = n.Version
	e.LaterCount++
	e.LastPromptAt = stamp(now)
	return st.with(n.ID, e), true
}

// ReadInput is one press of "I have read this".
type ReadInput struct {
	Now        time.Time
	By         string // local user id; the approver's after an elevation
	Role       string // as ShownInput.Role; "" after an elevation
	Locale     string // language of the text that was shown
	AppVersion string
}

// MarkRead records the press. A second press keeps the first: first is false
// and the state is returned unchanged. So is a press with no stored showing
// (WasShown), which the caller refuses.
func MarkRead(st State, n Notice, in ReadInput) (out State, first bool) {
	e := st[n.ID]
	if e.ReadAt != "" || !WasShown(e) {
		return st, false
	}
	e.Version = n.Version
	e.ReadAt, e.ReadBy, e.Role, e.Locale, e.AppVersion = stamp(in.Now), in.By, in.Role, in.Locale, in.AppVersion
	return st.with(n.ID, e), true
}

// Report is what the till tells the cloud about one notice: never who.
type Report struct {
	NoticeID string
	Version  string
	ShownAt  string
	ReadAt   string // "" = shown only
	// Role, Locale, AppVersion: of the press for a read report, of the first
	// showing otherwise.
	Role       string
	Locale     string
	AppVersion string
	// TextSHA256 and FromBuild: what was first shown, and whether the notice
	// came with the build.
	TextSHA256 string
	FromBuild  bool
	// Stopped: this till no longer opens the page by itself.
	Stopped bool
	// Choice: the page with the choice was shown. ChoiceSHA256: the
	// text that was answered, of the first showing until then.
	// DeclinedAt: the answer "Use the till without the cloud", "" = none.
	Choice       bool
	ChoiceSHA256 string
	DeclinedAt   string
	// UndecidedAt: "I may not decide this" was pressed, "" = no.
	UndecidedAt string
}

// Key tells one report about a notice from another: the showing, the press
// and the stopped state.
func (r Report) Key() string {
	k := r.ReadAt + "|" + strconv.FormatBool(r.Stopped)
	if r.Choice {
		k += "|choice|" + r.DeclinedAt
		if r.UndecidedAt != "" {
			k += "|undecided|" + r.UndecidedAt
		}
	}
	return k
}

// PendingReports lists what the cloud has not confirmed yet, in id order:
// the first showing, the press, and once the stopped state. A report the
// cloud refused for good is not listed again.
func PendingReports(st State) []Report {
	var out []Report
	for id, e := range st {
		choice := e.ChoiceShownAt != "" && !e.ChoiceSent || e.DeclinedAt != "" && !e.DeclinedSent || e.UndecidedAt != "" && !e.UndecidedSent
		if e.ShownAt == "" || (e.Reported == "read" && !choice) {
			continue
		}
		stopped := Stopped(e)
		if !choice && e.Reported == "shown" && e.ReadAt == "" && (!stopped || e.StoppedReported) {
			continue
		}
		r := Report{NoticeID: id, Version: e.Version, ShownAt: e.ShownAt, ReadAt: e.ReadAt,
			Role: e.ShownRole, Locale: e.ShownLocale, AppVersion: e.ShownAppVersion,
			TextSHA256: e.TextSHA256, FromBuild: e.FromBuild, Stopped: stopped,
			Choice: choice}
		if choice {
			r.ChoiceSHA256, r.DeclinedAt, r.UndecidedAt = e.ChoiceSHA256, e.DeclinedAt, e.UndecidedAt
		}
		if e.ReadAt != "" {
			r.Role, r.Locale, r.AppVersion = e.Role, e.Locale, e.AppVersion
		}
		if r.Key() != e.Refused {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NoticeID < out[j].NoticeID })
	return out
}

// MarkReported records that the cloud confirmed a report. It is applied to
// the record as it is now, which may be newer than the report: a press made
// meanwhile stays unreported, and a confirmation never moves a record back.
func MarkReported(st State, r Report) State {
	e, ok := st[r.NoticeID]
	if !ok {
		return st
	}
	switch {
	case r.ReadAt != "" && e.ReadAt == r.ReadAt:
		e.Reported = "read"
	case e.Reported == "":
		e.Reported = "shown"
	}
	if r.Stopped {
		e.StoppedReported = true
	}
	if r.Choice {
		// A report of the first text says nothing about the one answered since.
		e.ChoiceSent = e.ChoiceSent || r.ChoiceSHA256 == e.ChoiceSHA256
		e.DeclinedSent = e.DeclinedSent || r.DeclinedAt != "" && r.DeclinedAt == e.DeclinedAt
		e.UndecidedSent = e.UndecidedSent || r.UndecidedAt != ""
	}
	return st.with(r.NoticeID, e)
}

// MarkRefused records that the cloud refused this report for good.
func MarkRefused(st State, r Report) State {
	e, ok := st[r.NoticeID]
	if !ok {
		return st
	}
	e.Refused = r.Key()
	return st.with(r.NoticeID, e)
}

// ServedAgain forgets a refusal of the notices the cloud serves now and did
// not serve at the last pull: it knows them now, so the showing is reported
// again. changed is false when there was none.
func ServedAgain(st State, before, now []Notice) (out State, changed bool) {
	had := map[string]bool{}
	for _, n := range before {
		had[n.ID] = true
	}
	for _, n := range now {
		if e := st[n.ID]; e.Refused != "" && !had[n.ID] {
			e.Refused = ""
			st, changed = st.with(n.ID, e), true
		}
	}
	return st, changed
}

// WithAnswer stores the shop's days from the cloud's answer to a receipt, so
// the till shows the confirmed dates at once and not only after the next
// pull. A value that is no RFC 3339 time, or a notice without a record, is
// ignored.
func WithAnswer(st State, id, toldAt, readAt string) State {
	e, ok := st[id]
	if !ok {
		return st
	}
	if v := validTime(toldAt); v != "" {
		e.CloudToldAt = v
	}
	if v := validTime(readAt); v != "" {
		e.CloudReadAt = v
	}
	return st.with(id, e)
}

// withAnswers fills the shop's days the pulled copy does not carry yet from
// the answers stored in the record.
func withAnswers(notices []Notice, st State) []Notice {
	for i, n := range notices {
		e := st[n.ID]
		if n.ToldAt == "" && e.CloudToldAt != "" {
			notices[i].ToldAt, notices[i].LastDay = e.CloudToldAt, LastDay(parse(e.CloudToldAt))
		}
		if n.ReadAt == "" {
			notices[i].ReadAt = e.CloudReadAt
		}
	}
	return notices
}

// waiting counts the open notices, for the gate. In memory, so no
// query runs per page render; set at start and after every pull or press.
var waiting atomic.Int32

// Waiting reports whether a notice waits for a manager.
func Waiting() bool { return waiting.Load() > 0 }

// Publish sets Waiting from the till's current notices and state.
func Publish(notices []Notice, st State) { waiting.Store(int32(len(Open(notices, st)))) }

// KeyTermsVersion and KeyTermsAcceptedAt are where the till stores which
// Merchant Terms its operator accepted and when (written by internal/enroll;
// read here for ForBuild).
const (
	KeyTermsVersion    = "marketplace.terms_version"
	KeyTermsAcceptedAt = "marketplace.terms_accepted_at"
)

// Load reads this till's notices and record for the shop storeID from a
// settings getter: the build's notices it is owed, merged with the cloud's
// last answer, each with the shop's days as far as this till knows them.
func Load(get func(key string) string, storeID string) ([]Notice, State) {
	st := ParseState(get(KeyState), storeID)
	build := ForBuild(Bundled(), get(KeyTermsVersion), get(KeyTermsAcceptedAt))
	return withAnswers(Merge(build, ParsePulled(get(KeyPulled), storeID)), st), st
}

// PublishFrom sets Waiting from a settings getter (called once at start).
func PublishFrom(get func(key string) string, storeID string) { Publish(Load(get, storeID)) }

// recordMu makes every change of the stored record one step. A page and the
// cloud sync both change it; without the lock the later write would put back
// what the other one had just changed (a lost press).
var recordMu sync.Mutex

// Update changes the stored record: it reads the value as it is now, applies
// change and saves, all under one lock. storeID is asked under the lock too.
// change returns false to save nothing. A failed read is an error and nothing
// is written, so a busy database never empties the record. The returned state
// is the changed one, also when only the save failed.
func Update(get func(key string) (string, error), save func(raw string) error, storeID func() string, change func(State) (State, bool)) (State, error) {
	recordMu.Lock()
	defer recordMu.Unlock()
	raw, err := get(KeyState)
	if err != nil {
		return State{}, fmt.Errorf("terms notice: read the record: %w", err)
	}
	id := storeID()
	st, changed := change(ParseState(raw, id))
	if !changed {
		return st, nil
	}
	return st, save(st.Encode(id))
}

// LeaveShop clears both stored values after this till was paired with the
// shop newStore, when they belong to another shop: the one it left (oldStore,
// "" when unknown) or the one a value names. For the same shop both stay: the
// day it was told must not move.
func LeaveShop(get func(key string) string, set func(key, value string), oldStore, newStore string) {
	recordMu.Lock()
	defer recordMu.Unlock()
	for _, key := range []string{KeyState, KeyPulled} {
		raw := get(key)
		if raw == "" {
			continue
		}
		_, ok := decodeFor[json.RawMessage](raw, newStore)
		if (oldStore != "" && oldStore != newStore) || !ok {
			set(key, "")
		}
	}
	Publish(Load(get, newStore))
}
