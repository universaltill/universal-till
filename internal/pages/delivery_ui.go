package pages

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The till's delivery UI (ut-docs#7486, T3 of epic #6988; UX spec
// ux.md of 2026-11-30). Three surfaces, all server-rendered HTMX over the
// state the delivery API (delivery_api.go) already exposes:
//
//   - the alert strip, a mount after #notices-strip in base.html that polls
//     GET /ui/delivery/strip on every screen (5 s while an order waits, 30 s
//     otherwise). Never a modal, never blocks checkout, never shows note text;
//   - the board, /channel-orders?view=delivery: New | Preparing | Ready |
//     Collected columns plus an Ended list, refreshed by GET /ui/delivery/board;
//   - kitchen display rows (accepted orders only) in the shared
//     orders_list.html, through the delivery_kds_row template.
//
// A tap posts POST /ui/delivery/orders/{id}/actions, the same gate and queue
// as the JSON API: it only queues an outbox row; the card shows "Sending"
// until the cloud answers. Every response that can carry a customer note is
// Cache-Control: no-store; #ut-page is already hx-history="false". Notes are
// never written to a log line, a title/aria-label attribute or a URL.

// deliveryUINow is the delivery UI's clock; tests pin it.
var deliveryUINow = time.Now

const (
	// deliveryUrgentBelow: under this much time left the countdown turns
	// urgent (text + icon, never colour alone).
	deliveryUrgentBelow = 60 * time.Second
	// deliveryNotAnsweringAfter: an action still unsent/unanswered after this
	// long shows "The platform is not answering".
	deliveryNotAnsweringAfter = 60 * time.Second
	// deliveryCollectedFor: a collected order stays in its column this long,
	// then moves to the Ended list.
	deliveryCollectedFor = 20 * time.Minute
	// deliveryEndedMax caps the Ended list.
	deliveryEndedMax = 20
	// deliveryMaxShownLines: more lines fold into a "+N more" disclosure.
	deliveryMaxShownLines = 4
	// deliveryFallbackPrepMinutes is the Accept button's minutes when neither
	// the order nor the store service state carries any.
	deliveryFallbackPrepMinutes = 20
	// deliverySoundKey is this till's chime setting: "off" silences it;
	// anything else (unset included) is on.
	deliverySoundKey = "delivery.sound"
)

// deliveryPrepPresets are the Change time panel's preset minutes.
var deliveryPrepPresets = []int64{15, 20, 30, 45}

// deliveryContractState is the order state the ADR-0215 amendment of
// 2026-11-30 adds to the channel order contract: delivery.writeback
// (pending|confirmed|failed), delivery.expired_by_platform and the top-level
// redacted flag (ut-docs PR #7410).
type deliveryContractState struct {
	Writeback         string
	ExpiredByPlatform bool
	Redacted          bool
}

// deliveryContractStateOf reads those fields for one order from the columns
// T2's migration 136 stores (ut-docs#6988). A variable so tests can render a
// state the cloud has not sent.
var deliveryContractStateOf = func(o data.ChannelOrder) deliveryContractState {
	return deliveryContractState{Writeback: o.Writeback, ExpiredByPlatform: o.ExpiredByPlatform, Redacted: o.Redacted}
}

// deliveryCard is one order as the board, the strip target and a kitchen row
// draw it.
type deliveryCard struct {
	deliveryOrderView
	Column            string
	StatusKey         string
	Ended             bool
	HasNote           bool
	NoteErased        bool
	NoteErasedHours   int // > 0 only when the shop's retention cap erased it
	AcceptByMS        int64
	RemainingText     string
	Urgent            bool
	TimeUp            bool
	NoDeadline        bool
	ScheduledText     string
	NotDue            bool
	ReadyByText       string
	ShownLines        []deliveryLineView
	MoreLines         []deliveryLineView
	Can               map[string]bool
	Sending           bool
	NotAnswering      bool
	RetryAction       string
	DefaultMinutes    int64
	Presets           []int64
	Writeback         string
	ExpiredByPlatform bool
	Redacted          bool
	ReadOnly          bool
	Blocked           bool
	// CanReprint: the kitchen ticket already went (or failed) and this main
	// till prints kitchen tickets (ut-docs#6988 T2 reprint).
	CanReprint bool
	// RejectReasons are the staff reasons the Reject panel offers (never a
	// cloud-only reason); RejectReasonKey names a staff reason already given.
	RejectReasons   []string
	RejectReasonKey string
	MaxMinutes      int64
	// Platform is the name shown for the order's platform (deliveryPlatformName).
	Platform string
}

// deliveryColumn is one board column.
type deliveryColumn struct {
	Key, TitleKey string
	Cards         []deliveryCard
}

// deliveryBoard is everything the board fragment renders.
type deliveryBoard struct {
	ServerNowMS int64
	MainTill    bool
	CanAct      bool
	Blocked     bool
	Offline     bool
	Columns     []deliveryColumn
	Ended       []deliveryCard
	Empty       bool
	SoundOn     bool
	CanSetSound bool
	NewCount    int
	JS          deliveryJSText
}

// deliveryJSText are the strings delivery.js needs, rendered once into data-
// attributes of the strip/board root (the page-local T pattern of the
// i18n rules, as attributes because the fragments are swapped by htmx).
type deliveryJSText struct {
	Remaining, Urgent, Expired, AcceptPattern, MinutesPattern string
}

func deliveryJSTextFor(locale string) deliveryJSText {
	return deliveryJSText{
		Remaining:      httpx.T(locale, "delivery.countdown.remaining"),
		Urgent:         httpx.T(locale, "delivery.countdown.urgent"),
		Expired:        httpx.T(locale, "delivery.countdown.expired"),
		AcceptPattern:  httpx.T(locale, "delivery.action.accept"),
		MinutesPattern: httpx.T(locale, "delivery.action.minutes"),
	}
}

// deliveryCountdown is the server's first rendering of a countdown; the
// browser recomputes it every second from the server time in the payload,
// so a wrong till clock cannot show a wrong time.
func deliveryCountdown(locale, acceptBy string, now time.Time) (ms int64, text string, urgent, timeUp, none bool) {
	t, ok := httpx.ParseStoredTime(acceptBy)
	if !ok {
		return 0, httpx.T(locale, "delivery.countdown.none"), false, false, true
	}
	left := t.Sub(now)
	switch {
	case left <= 0:
		return t.UnixMilli(), httpx.T(locale, "delivery.countdown.expired"), true, true, false
	case left < deliveryUrgentBelow:
		urgent = true
	}
	secs := int(left / time.Second)
	mmss := httpx.LocalizeDigits(fmt.Sprintf("%02d:%02d", secs/60, secs%60), locale)
	return t.UnixMilli(), httpx.TM(locale, "delivery.countdown.remaining", map[string]any{"time": mmss}), urgent, false, false
}

// deliveryClock renders a stored instant as the short local clock.
func deliveryClock(locale, stored string, now time.Time) (string, time.Time, bool) {
	t, ok := httpx.ParseStoredTime(stored)
	if !ok {
		return "", time.Time{}, false
	}
	return httpx.FormatShortDateTime(t.Local(), now.Local(), locale), t, true
}

// deliveryStatusKey is the i18n key of an order's status pill.
func deliveryStatusKey(status string, cs deliveryContractState) string {
	if cs.ExpiredByPlatform {
		return "delivery.expired_by_platform"
	}
	switch status {
	case "new", "accepted", "preparing", "ready", "collected", "cancelled", "rejected", "refunded":
		return "channel_orders.status." + status
	case "expired":
		return "delivery.expired"
	}
	return "delivery.status.failed"
}

// deliveryColumnOf places an order on the board ("ended" = the Ended list).
func deliveryColumnOf(o data.ChannelOrder, cs deliveryContractState, now time.Time) string {
	if cs.ExpiredByPlatform || o.RejectReason != "" {
		return "ended"
	}
	switch o.Status {
	case "new":
		return "new"
	case "accepted", "preparing":
		return "preparing"
	case "ready":
		return "ready"
	case "collected":
		if t, ok := httpx.ParseStoredTime(o.StatusChangedAt); ok && now.Sub(t) < deliveryCollectedFor {
			return "collected"
		}
	}
	return "ended"
}

// deliveryUIEnv is the per-request context the cards are built in.
type deliveryUIEnv struct {
	locale         string
	now            time.Time
	canAct         bool // main till, linked to the cloud, nothing blocked
	mainTill       bool
	blocked        bool
	retentionHours int
	defaultMinutes int64
	kitchenPrint   bool // kitchen printing is on (the reprint button)
	erasures       map[string]data.DeliveryNoteErasure
}

func newDeliveryUIEnv(ctx context.Context, d *common.Deps, locale string, orderIDs []string) (deliveryUIEnv, error) {
	env := deliveryUIEnv{locale: locale, now: deliveryUINow(), mainTill: deliveryMainTill(ctx, d)}
	blocked, _, err := data.NewChannelOrderActionsRepo(d.Db).Blocked(ctx)
	if err != nil {
		return env, err
	}
	env.blocked = blocked > 0
	env.canAct = channelActionsHere(ctx, d) && !env.blocked
	env.kitchenPrint = env.mainTill && kitchenPrintingEnabled(ctx, d)
	raw, _, _ := d.Settings.Get(ctx, data.DeliveryNoteRetentionKey)
	env.retentionHours = int(data.DeliveryNoteRetention(raw) / time.Hour)
	env.defaultMinutes = deliveryFallbackPrepMinutes
	if st, err := data.NewDeliveryAvailabilityRepo(d.Db).Service(ctx); err == nil && st.PrepMinutes > 0 {
		env.defaultMinutes = st.PrepMinutes
	}
	env.erasures, err = data.NewChannelOrdersRepo(d.Db).DeliveryNoteErasures(ctx, orderIDs)
	return env, err
}

// deliveryCardOf builds one card. canAct is the till-level permission; the
// order's own allowed_actions (data.DeliveryOrderAllowedActions) decide which
// buttons render, the UI never invents one.
func deliveryCardOf(ctx context.Context, d *common.Deps, env deliveryUIEnv, o data.ChannelOrder) (deliveryCard, error) {
	v, err := deliveryViewOf(ctx, d, o, env.canAct)
	if err != nil {
		return deliveryCard{}, err
	}
	cs := deliveryContractStateOf(o)
	c := deliveryCard{
		deliveryOrderView: v, Column: deliveryColumnOf(o, cs, env.now), StatusKey: deliveryStatusKey(o.Status, cs),
		HasNote: o.Note != "" || hasLineNote(o), Can: map[string]bool{}, Presets: deliveryPrepPresets,
		Writeback: cs.Writeback, ExpiredByPlatform: cs.ExpiredByPlatform, Redacted: cs.Redacted,
		ReadOnly: !env.mainTill, Blocked: env.blocked, RejectReasons: data.DeliveryRejectReasons,
		MaxMinutes: data.DeliveryMaxPrepMinutes, Platform: deliveryPlatformName(env.locale, o.OriginChannel, o.Aggregator),
	}
	if data.ValidDeliveryRejectReason(o.RejectReason) {
		c.RejectReasonKey = "delivery.reject." + o.RejectReason
	}
	c.Ended = c.Column == "ended"
	if e, ok := env.erasures[o.ID]; ok && !c.HasNote {
		c.NoteErased = true
		if e.ErasedBy == data.NoteErasedByCap {
			c.NoteErasedHours = env.retentionHours
		}
	}
	c.DefaultMinutes = o.PrepMinutes
	if c.DefaultMinutes <= 0 {
		c.DefaultMinutes = env.defaultMinutes
	}
	if o.Status == "new" && !c.Ended {
		c.AcceptByMS, c.RemainingText, c.Urgent, c.TimeUp, c.NoDeadline = deliveryCountdown(env.locale, o.AcceptBy, env.now)
	}
	if text, t, ok := deliveryClock(env.locale, o.ScheduledStartAt, env.now); ok {
		c.ScheduledText = text
		c.NotDue = t.After(env.now)
	}
	if (o.Status == "accepted" || o.Status == "preparing") && o.PrepMinutes > 0 {
		if _, t, ok := deliveryClock(env.locale, o.StatusChangedAt, env.now); ok {
			c.ReadyByText = httpx.FormatShortDateTime(t.Add(time.Duration(o.PrepMinutes)*time.Minute).Local(), env.now.Local(), env.locale)
		}
	}
	for i, l := range v.Lines {
		if i < deliveryMaxShownLines {
			c.ShownLines = append(c.ShownLines, l)
		} else {
			c.MoreLines = append(c.MoreLines, l)
		}
	}
	for _, a := range v.AllowedActions {
		c.Can[a] = true
	}
	if c.NotDue {
		delete(c.Can, "preparing")
	}
	if c.Ended || cs.ExpiredByPlatform {
		c.Can = map[string]bool{}
	}
	if v.PendingAction != "" {
		c.Sending = true
		if t, ok := httpx.ParseStoredTime(v.PendingSince); ok && env.now.Sub(t) >= deliveryNotAnsweringAfter {
			c.NotAnswering = true
		}
	}
	if cs.Writeback == "pending" {
		c.Sending = true
	}
	switch o.Status {
	case "accepted", "preparing", "ready":
		c.CanReprint = env.kitchenPrint && !cs.ExpiredByPlatform && (v.TicketPrinted || v.TicketPrintFailed)
	}
	if v.Refused != nil && c.Can[v.Refused.Action] {
		c.RetryAction = v.Refused.Action
	}
	return c, nil
}

// buildDeliveryBoard loads and arranges the board. It erases expired notes
// first (the till enforces the note deadline before it shows one).
func buildDeliveryBoard(ctx context.Context, d *common.Deps, r *http.Request, locale string) (deliveryBoard, error) {
	if _, err := data.EraseExpiredDeliveryNotesNow(ctx, d.Db); err != nil {
		logging.L().Warnf("delivery board: note erasure failed: %v", err)
	}
	repo := data.NewChannelOrdersRepo(d.Db)
	now := deliveryUINow()
	list, err := repo.ListDelivery(ctx, now.Add(-deliveryDoneWindow).UTC().Format(time.RFC3339), 100)
	if err != nil {
		return deliveryBoard{}, err
	}
	ids := make([]string, 0, len(list))
	for _, o := range list {
		ids = append(ids, o.ID)
	}
	env, err := newDeliveryUIEnv(ctx, d, locale, ids)
	if err != nil {
		return deliveryBoard{}, err
	}
	b := deliveryBoard{
		ServerNowMS: env.now.UnixMilli(), MainTill: env.mainTill, CanAct: env.canAct, Blocked: env.blocked,
		SoundOn: deliverySoundOn(ctx, d), CanSetSound: canPerform(d, r, "settings"), JS: deliveryJSTextFor(locale),
		Columns: []deliveryColumn{
			{Key: "new", TitleKey: "delivery.col.new"},
			{Key: "preparing", TitleKey: "delivery.col.preparing"},
			{Key: "ready", TitleKey: "delivery.col.ready"},
			{Key: "collected", TitleKey: "delivery.col.collected"},
		},
	}
	b.Offline = env.mainTill && channelActionsHere(ctx, d) && deliveryTillSilent(ctx, d, env.now)
	for _, o := range list {
		if o.Note != "" || hasLineNote(o) {
			_ = repo.MarkDeliveryNoteViewed(ctx, o.ID, now)
		}
		c, err := deliveryCardOf(ctx, d, env, o)
		if err != nil {
			return deliveryBoard{}, err
		}
		if c.Ended {
			if len(b.Ended) < deliveryEndedMax {
				b.Ended = append(b.Ended, c)
			}
			continue
		}
		for i := range b.Columns {
			if b.Columns[i].Key == c.Column {
				b.Columns[i].Cards = append(b.Columns[i].Cards, c)
			}
		}
		if c.Column == "new" {
			b.NewCount++
		}
	}
	b.Empty = len(list) == 0
	return b, nil
}

// deliveryTillSilent: this till has not heard from the cloud for longer than
// the status bar's stale threshold (or never), so orders may not reach it and
// the cloud may pause the shop on the platform.
func deliveryTillSilent(ctx context.Context, d *common.Deps, now time.Time) bool {
	last := enroll.CurrentCardStatus(ctx, d.Settings).LastCheckin
	return last.IsZero() || now.Sub(last) >= cloudSyncStaleAfter
}

func deliverySoundOn(ctx context.Context, d *common.Deps) bool {
	v, _, _ := d.Settings.Get(ctx, deliverySoundKey)
	return strings.TrimSpace(v) != "off"
}

// deliveryNoStore marks a response that can carry a customer note (or that
// polls state derived from one) as never cached.
func deliveryNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

// deliveryStrip is the alert strip's data.
type deliveryStrip struct {
	Show          bool
	Busy          bool
	Count         int
	Website       int  // how many of Count are website orders (online_orders_ui.go)
	WebsiteHead   bool // Head is a website order
	Head          data.DeliveryStripHead
	Platform      string // deliveryPlatformName of Head
	AcceptByMS    int64
	ServerNowMS   int64
	RemainingText string
	Urgent        bool
	TimeUp        bool
	NoDeadline    bool
	Silent        bool
	SilentSince   string
	MainTill      bool
	SoundOn       bool
	BoardURL      string
	JS            deliveryJSText
	// Web is the online order alert beside the delivery one (ut-docs#4947):
	// zero while this till's switch is off.
	Web    data.OnlineOrdersWaiting
	WebURL string // "" = this person may not open online orders
}

func buildDeliveryStrip(ctx context.Context, d *common.Deps, locale string) (deliveryStrip, error) {
	repo := data.NewChannelOrdersRepo(d.Db)
	now := deliveryUINow()
	s := deliveryStrip{ServerNowMS: now.UnixMilli(), MainTill: deliveryMainTill(ctx, d), SoundOn: deliverySoundOn(ctx, d),
		BoardURL: "/channel-orders?view=delivery", JS: deliveryJSTextFor(locale)}
	n, head, ok, err := repo.DeliveryStripState(ctx)
	if err != nil {
		return s, err
	}
	if ok {
		s.Show, s.Busy, s.Count, s.Head = true, true, n, head
		s.Platform = deliveryPlatformName(locale, head.OriginChannel, head.Aggregator)
		s.AcceptByMS, s.RemainingText, s.Urgent, s.TimeUp, s.NoDeadline = deliveryCountdown(locale, head.AcceptBy, now)
		s.BoardURL += "#delivery-order-" + head.ID
	}
	if err := s.addWebsiteOrders(ctx, d, locale, now); err != nil {
		return s, err
	}
	if s.MainTill && channelActionsHere(ctx, d) {
		if has, _ := repo.HasDeliveryOrders(ctx); has && deliveryTillSilent(ctx, d, now) {
			s.Show, s.Silent = true, true
			if last := enroll.CurrentCardStatus(ctx, d.Settings).LastCheckin; !last.IsZero() {
				s.SilentSince = httpx.FormatShortDateTime(last.Local(), now.Local(), locale)
			}
		}
	}
	return s, nil
}

// deliveryErrKey maps an action error code to the text the card shows.
func deliveryErrKey(code string) string {
	switch code {
	case "invalid_transition":
		return "delivery.err.invalid_transition"
	case "actions_blocked":
		return "delivery.err.actions_blocked"
	case "main_till_required":
		return "delivery.main_only"
	case "print_failed":
		return "delivery.ticket.not_printed"
	}
	return "delivery.err.save_failed"
}

func writeDeliveryUIError(w http.ResponseWriter, r *http.Request, e *deliveryErr) {
	locale := httpx.ResolveLocale(w, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	deliveryNoStore(w)
	w.WriteHeader(e.Status)
	_, _ = fmt.Fprintf(w, `<span class="delivery-err" role="alert">%s</span>`, template.HTMLEscapeString(httpx.T(locale, deliveryErrKey(e.Code))))
}

// registerDeliveryUI adds the delivery UI routes (the board page itself is
// /channel-orders?view=delivery, served by registerChannelOrdersPage).
//
//	GET  /ui/delivery/strip                the alert strip (every screen)
//	GET  /ui/delivery/board                the board fragment (poll + push)
//	POST /ui/delivery/orders/{id}/actions  one tap, form-encoded
//	POST /ui/delivery/orders/{id}/reprint  print the kitchen ticket again
//	POST /ui/delivery/sound                this till's chime on/off (settings)
func registerDeliveryUI(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/delivery/strip", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		s, err := buildDeliveryStrip(r.Context(), d, locale)
		if err == nil {
			err = addOnlineOrderAlert(r, d, &s)
		}
		deliveryNoStore(w)
		if err != nil {
			logging.L().Warnf("delivery strip: %v", err)
			s = deliveryStrip{}
		}
		httpx.RenderPartial("ui/partials/delivery_strip.html", s)(w, r)
	})

	mux.HandleFunc("GET /ui/delivery/board", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		b, err := buildDeliveryBoard(r.Context(), d, r, locale)
		deliveryNoStore(w)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", "delivery-board", err)
			return
		}
		httpx.RenderBlock("ui/pages/channel_orders.html", "delivery_board", b)(w, r)
	})

	mux.HandleFunc("POST /ui/delivery/orders/{id}/actions", func(w http.ResponseWriter, r *http.Request) {
		if e := deliveryActionGate(r, d); e != nil {
			writeDeliveryUIError(w, r, e)
			return
		}
		if err := r.ParseForm(); err != nil {
			writeDeliveryUIError(w, r, &deliveryErr{Status: http.StatusBadRequest, Code: "invalid_request"})
			return
		}
		in := deliveryActionBody{Action: r.PostForm.Get("action"), Reason: r.PostForm.Get("reason")}
		if raw := strings.TrimSpace(r.PostForm.Get("prep_minutes")); raw != "" {
			m, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				writeDeliveryUIError(w, r, &deliveryErr{Status: http.StatusBadRequest, Code: "invalid_request"})
				return
			}
			in.PrepMinutes = m
		}
		if _, _, e := deliveryEnqueue(r, d, r.PathValue("id"), in); e != nil {
			writeDeliveryUIError(w, r, e)
			return
		}
		deliveryNoStore(w)
		// The board, the strip and the kitchen rows re-fetch themselves.
		w.Header().Set("HX-Trigger", "delivery-changed")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("POST /ui/delivery/orders/{id}/reprint", func(w http.ResponseWriter, r *http.Request) {
		if e := deliveryReprint(r, d); e != nil {
			writeDeliveryUIError(w, r, e)
			return
		}
		deliveryNoStore(w)
		w.Header().Set("HX-Trigger", "delivery-changed")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
	})

	registerOnlineOrderAlert(mux, d)

	mux.HandleFunc("POST /ui/delivery/sound", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) || !canPerform(d, r, "settings") {
			writeDeliveryUIError(w, r, &deliveryErr{Status: http.StatusForbidden, Code: "permission_required"})
			return
		}
		v := "on"
		if r.FormValue("sound") == "off" {
			v = "off"
		}
		if err := d.Settings.Set(r.Context(), deliverySoundKey, v); err != nil {
			writeDeliveryUIError(w, r, &deliveryErr{Status: http.StatusInternalServerError, Code: "save_failed"})
			return
		}
		w.Header().Set("HX-Trigger", "delivery-changed")
		w.WriteHeader(http.StatusOK)
	})
}

// deliveryKDSCards are the delivery orders a kitchen display shows: accepted
// and further, not yet collected (accepting is front of house, so a new
// order never reaches the kitchen screen). Delivery lines carry no station
// routing yet (T2 data work), so every display-capable station shows them.
func deliveryKDSCards(ctx context.Context, d *common.Deps, locale string) ([]deliveryCard, error) {
	if _, err := data.EraseExpiredDeliveryNotesNow(ctx, d.Db); err != nil {
		logging.L().Warnf("kitchen display: note erasure failed: %v", err)
	}
	repo := data.NewChannelOrdersRepo(d.Db)
	list, err := repo.ListDelivery(ctx, deliveryUINow().UTC().Format(time.RFC3339), 100)
	if err != nil {
		return nil, err
	}
	var open []data.ChannelOrder
	ids := []string{}
	for _, o := range list {
		switch o.Status {
		case "accepted", "preparing", "ready":
			open = append(open, o)
			ids = append(ids, o.ID)
		}
	}
	if len(open) == 0 {
		return nil, nil
	}
	env, err := newDeliveryUIEnv(ctx, d, locale, ids)
	if err != nil {
		return nil, err
	}
	out := make([]deliveryCard, 0, len(open))
	for _, o := range open {
		c, err := deliveryCardOf(ctx, d, env, o)
		if err != nil {
			return nil, err
		}
		if c.ExpiredByPlatform {
			continue
		}
		// The kitchen starts only once the platform confirmed the accept, the
		// same rule as the paper ticket (DueDeliveryTickets): while write-back
		// is pending or failed the row shows its state, without Preparing or
		// Ready (ut-docs#6988 review).
		if c.Writeback == data.DeliveryWritebackPending || c.Writeback == data.DeliveryWritebackFailed {
			c.Can = map[string]bool{}
		}
		out = append(out, c)
	}
	return out, nil
}
