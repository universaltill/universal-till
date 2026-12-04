package noticeread

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// KV is the read side of the settings store (enroll.Settings satisfies it).
type KV interface {
	Get(ctx context.Context, key string) (string, bool, error)
}

// State is the shop-wide receipt and cadence record.
type State struct {
	ReadCheckinVersion, ReadDetailsVersion, ReadScreenVersion string
	Locale, ReadAt, Surface                                   string
	ReadBy                                                    string // local only, never sent
	AppVersion, DeviceID                                      string
	PromptFor                                                 string
	FirstShownAt                                              string
	ShownCount, PostponedCount                                int
	LastPostponedAt, LastPromptAt, PostponedUntil             time.Time
}

// Load reads the state; a read error counts as an empty value.
func Load(ctx context.Context, kv KV) State {
	return fromGetter(func(k string) string {
		v, _, err := kv.Get(ctx, k)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(v)
	})
}

func fromGetter(get func(string) string) State {
	ts := func(k string) time.Time {
		t, _ := time.Parse(time.RFC3339, get(k))
		return t
	}
	n := func(k string) int {
		v, _ := strconv.Atoi(get(k))
		if v < 0 {
			return 0
		}
		return v
	}
	return State{
		ReadCheckinVersion: get(KeyReadCheckinVersion), ReadDetailsVersion: get(KeyReadDetailsVersion),
		ReadScreenVersion: get(KeyReadScreenVersion), Locale: get(KeyReadLocale), ReadAt: get(KeyReadAt),
		Surface: get(KeyReadSurface), ReadBy: get(KeyReadBy), AppVersion: get(KeyReadAppVersion),
		DeviceID: get(KeyReadDeviceID), PromptFor: get(KeyPromptFor), FirstShownAt: get(KeyFirstShownAt),
		ShownCount: n(KeyShownCount), PostponedCount: n(KeyPostponedCount),
		LastPostponedAt: ts(KeyLastPostponedAt), LastPromptAt: ts(KeyLastPromptAt), PostponedUntil: ts(KeyPostponedUntil),
	}
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// HasReceipt reports whether a manager's press exists for the CURRENT
// notice-version pair.
func (s State) HasReceipt() bool {
	return s.ReadAt != "" && s.ReadCheckinVersion == CheckinVersion && s.ReadDetailsVersion == DetailsVersion
}

// Changed reports a receipt for an older pair (the screen then says the
// notice changed since it was read).
func (s State) Changed() bool {
	return s.ReadAt != "" && !s.HasReceipt()
}

// Normalized resets the counters when they belong to another version pair
// (a new material version starts the cadence again, legal s.9).
func (s State) Normalized() State {
	if s.PromptFor == Pair() {
		return s
	}
	s.PromptFor = Pair()
	s.ShownCount, s.PostponedCount = 0, 0
	s.LastPostponedAt, s.LastPromptAt, s.PostponedUntil = time.Time{}, time.Time{}, time.Time{}
	s.FirstShownAt = ""
	return s
}

// resetKV writes every cadence counter explicitly when the stored counters
// belong to another version pair, so the reset survives a reload (legal s.9:
// the prompt count starts again). Empty when the pair is current.
func resetKV(s State) map[string]string {
	if s.PromptFor == Pair() {
		return map[string]string{}
	}
	return map[string]string{
		KeyShownCount: "0", KeyPostponedCount: "0", KeyLastPostponedAt: "",
		KeyLastPromptAt: "", KeyPostponedUntil: "", KeyFirstShownAt: "",
	}
}

// Block is the check-in block (exactly seven keys; never who pressed). It is
// nil when there is no receipt for the current pair.
func (s State) Block() map[string]any {
	if !s.HasReceipt() {
		return nil
	}
	role := ActorManager
	if s.Surface == SurfaceWizard || s.ReadBy == ActorSetup {
		role = ActorSetup
	}
	return map[string]any{
		"checkin_notice_version":      s.ReadCheckinVersion,
		"shop_details_notice_version": s.ReadDetailsVersion,
		"screen_text_version":         s.ReadScreenVersion,
		"locale":                      s.Locale,
		"read_at":                     s.ReadAt,
		"surface":                     s.Surface,
		"actor_role":                  role,
	}
}

// ReadInput is one press of "I have read this".
type ReadInput struct {
	Now        time.Time
	Locale     string
	Surface    string
	By         string // the manager's user id (approver if elevated), or ActorSetup
	AppVersion string
	DeviceID   string
}

// Receipt returns the settings to write for a press. A second press for the
// same version pair keeps the first read_at (idempotent): it returns nil.
func Receipt(s State, in ReadInput) map[string]string {
	if s.HasReceipt() {
		return nil
	}
	n := s.Normalized()
	kv := resetKV(s)
	for k, v := range map[string]string{
		KeyReadCheckinVersion: CheckinVersion, KeyReadDetailsVersion: DetailsVersion, KeyReadScreenVersion: ScreenVersion,
		KeyReadLocale: in.Locale, KeyReadAt: fmtTime(in.Now), KeyReadSurface: in.Surface, KeyReadBy: in.By,
		KeyReadAppVersion: in.AppVersion, KeyReadDeviceID: in.DeviceID,
		KeyPromptFor: n.PromptFor, KeyPostponedUntil: "",
	} {
		kv[k] = v
	}
	if n.FirstShownAt == "" {
		kv[KeyFirstShownAt] = fmtTime(in.Now)
	}
	return kv
}

// Shown returns the counters to write when the screen is rendered. Only a
// render opened by the gate (prompt=true) counts as a full prompt, and only
// once per gap: a reload or back/forward inside the gap counts nothing. A
// counted prompt sets the earliest next prompt (24h after the first, 7d after
// the second), so an ignored prompt returns at the same intervals as a
// postponed one, measured from the previous prompt.
func Shown(s State, now time.Time, prompt bool) map[string]string {
	n := s.Normalized()
	kv := resetKV(s)
	kv[KeyPromptFor] = n.PromptFor
	if n.FirstShownAt == "" {
		kv[KeyFirstShownAt] = fmtTime(now)
	}
	if prompt && (n.PostponedUntil.IsZero() || !now.Before(n.PostponedUntil)) &&
		(n.LastPromptAt.IsZero() || !sameDay(n.LastPromptAt.In(now.Location()), now)) {
		count := n.ShownCount + 1
		kv[KeyShownCount] = strconv.Itoa(count)
		kv[KeyLastPromptAt] = fmtTime(now)
		kv[KeyPostponedUntil] = fmtTime(PostponedUntilFor(count, now))
	}
	return kv
}

// PostponedUntilFor is when the next full prompt is not before, after the
// count-th postponement: +24h after the first, +7d after the second, none
// after the third (a quiet item only).
func PostponedUntilFor(count int, now time.Time) time.Time {
	switch count {
	case 1:
		return now.Add(24 * time.Hour)
	case 2:
		return now.Add(7 * 24 * time.Hour)
	}
	return time.Time{}
}

// Postpone returns the settings to write for "Remind me later".
func Postpone(s State, now time.Time) map[string]string {
	n := s.Normalized()
	count := n.PostponedCount + 1
	kv := resetKV(s)
	for k, v := range map[string]string{
		KeyPromptFor: n.PromptFor, KeyPostponedCount: strconv.Itoa(count),
		KeyLastPostponedAt: fmtTime(now), KeyPostponedUntil: fmtTime(PostponedUntilFor(count, now)),
	} {
		kv[k] = v
	}
	if n.FirstShownAt == "" {
		kv[KeyFirstShownAt] = fmtTime(now)
	}
	if n.ShownCount < count { // a postponement is a showing (the wizard never renders the page)
		kv[KeyShownCount] = strconv.Itoa(count)
	}
	return kv
}

// Flags are the facts about the caller the cadence needs.
type Flags struct {
	Manager bool // session holds the settings grant
	Main    bool // not a till that follows a main till
	Demo    bool
}

// Decision is what may be shown now.
type Decision struct {
	Prompt  bool // the full page at the next admin navigation
	Banner  bool // the reminder line between prompts
	Chip    bool // the quiet status-bar item
	Changed bool // the notice changed since a receipt for an older version
}

// Due decides what the screen may show now. Nothing here blocks a sale.
func Due(s State, now time.Time, f Flags) Decision {
	if s.HasReceipt() {
		return Decision{}
	}
	d := Decision{Changed: s.Changed()}
	n := s.Normalized()
	if !f.Manager || f.Demo {
		return Decision{Changed: d.Changed}
	}
	d.Chip = true
	if !f.Main {
		return d
	}
	if n.PostponedCount >= 3 || n.ShownCount >= 3 {
		return d // after the third prompt: the quiet item only
	}
	if !n.PostponedUntil.IsZero() && now.Before(n.PostponedUntil) {
		d.Banner = true
		return d
	}
	if !n.LastPromptAt.IsZero() && sameDay(n.LastPromptAt.In(now.Location()), now) {
		return d // at most one full prompt per calendar day
	}
	d.Prompt = true
	return d
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}
