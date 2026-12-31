package pages

// The till's notification centre (ADR-0193, ut-docs#6385): the page, the bell,
// the critical strip and the important toast. Everything here reads local data
// only and sits beside the sale path, never on it. A failed render is an empty
// fragment, never a modal, and no handler touches the basket or tender.
//
// Gates (ADR-0193, ADR-0176 §7, cashier is sale-only):
//   - the per-till flag notifications.enabled (default off) hides all of it: the
//     routes answer 404 and the mounts are not rendered;
//   - the permission notifications.view gates the page, the bell and every
//     write, server-side first; a row is shown only to a viewer who also holds
//     the row's own required permission;
//   - the strip is the one exception: an unacknowledged critical platform
//     notice shows to every signed-in role, read-only without the permission.

import (
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/cloudnotice"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
)

const (
	// notifUndoMS is the client undo bar's length (UX: 8 s, paused while the
	// bar has focus or a pointer is down). The server accepts an undo for
	// notify.UndoServerWindow.
	notifUndoMS = 8000
	// notifLongRunes / notifLongBreaks: a body over this gets "Show more".
	notifLongRunes  = 180
	notifLongBreaks = 2
)

// notifRowView is one row of the list.
type notifRowView struct {
	ID, Severity, Tab string
	Title             template.HTML
	TitlePlain        string
	Body              template.HTML
	Sender            string
	Partner           bool
	Href, Label       string
	External          bool
	Update            bool // the button opens the update popup
	NoTarget          bool
	Long              bool
	Open              bool
	Unread            bool
	Pinned            bool
	Archive           bool
	HasExpiry         bool
	CanAck            bool
	CanDismiss        bool
	CreatedAt         time.Time
	ExpiresAt         time.Time
}

// notifGate is the server-side check of every centre route and write: the
// flag, then notifications.view. 404 with the flag off (the routes do not
// exist), 403 without the permission.
func notifGate(d *common.Deps, w http.ResponseWriter, r *http.Request, page bool) bool {
	if !notify.CenterOn() || d.Notify == nil {
		http.NotFound(w, r)
		return false
	}
	if canPerform(d, r, noticesViewAction) {
		return true
	}
	if page {
		httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
	} else {
		common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required") // page-error:allow htmx fragment/POST routes: 4xx is not swapped, base.html #pos-alert reports it; the page route renders the rail error above
	}
	return false
}

// viewerFor is the set of row permissions the current operator holds.
func viewerFor(d *common.Deps, r *http.Request) notify.Viewer {
	return notify.Viewer{Allowed: allowedOf(d, r, notify.Permissions())}
}

// allowedOf filters actions to those the operator holds. The range over a
// parameter keeps the permission page guard able to see the callers' literals.
func allowedOf(d *common.Deps, r *http.Request, actions []string) []string {
	var out []string
	for _, a := range actions {
		if canPerform(d, r, a) {
			out = append(out, a)
		}
	}
	return out
}

// fillS replaces the %s placeholders of a locale string with vals in order,
// escaping everything; wrap decorates each value (the bell's <bdi> isolation
// keeps a version string left-to-right inside RTL text).
func fillS(format string, vals []string, wrap func(string) string) string {
	parts := strings.Split(format, "%s")
	var b strings.Builder
	for i, p := range parts {
		b.WriteString(html.EscapeString(p))
		if i < len(parts)-1 {
			v := ""
			if i < len(vals) {
				v = vals[i]
			}
			b.WriteString(wrap(html.EscapeString(v)))
		}
	}
	return b.String()
}

func sortedValues(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}

func bdi(s string) string   { return "<bdi>" + s + "</bdi>" }
func plain(s string) string { return s }

func isLong(body string) bool {
	return utf8.RuneCountInString(body) > notifLongRunes || strings.Count(body, "\n") > notifLongBreaks
}

// newNotifRow builds the view of one row for the current viewer.
func newNotifRow(d *common.Deps, r *http.Request, row notify.Row, open bool, tab string) notifRowView {
	locale := httpx.RequestLocale(r)
	v := notifRowView{
		ID: row.ID, Severity: string(row.Severity), Tab: tab, Open: open, Unread: row.Unread(),
		Pinned: row.Pinned, Archive: tab == "archive", CreatedAt: row.CreatedAt,
		ExpiresAt: row.ExpiresAt, HasExpiry: row.ExpiresAt.Year() < 9000,
	}
	k, _ := notify.Lookup(row.Kind)
	v.CanDismiss = !v.Archive && !row.Pinned && row.Severity != notify.SevCritical && k.Dismissible
	v.CanAck = !v.Archive && row.Severity == notify.SevCritical && row.AckedAt == nil && noticesCanAcknowledge(d, r)

	if row.Cloud != nil {
		c := row.Cloud
		v.Title = template.HTML(html.EscapeString(c.Title))
		v.TitlePlain = c.Title
		v.Body = noticeBody(c.Body)
		v.Long = isLong(c.Body)
		v.Partner = c.SenderKind == cloudnotice.SenderPartner
		if v.Partner {
			v.Sender = fmt.Sprintf(httpx.T(locale, "notifications.sender.partner"), c.SenderName)
		} else {
			v.Sender = httpx.T(locale, "notifications.sender.cloud_notice")
		}
		if l := cloudnotice.ParseLink(c.LinkJSON); l != nil && !(l.Kind == "https" && !accountLinkOutAllowed()) {
			v.Href = l.Target
			if l.Kind == "route" && l.Target == "/notices" {
				v.Href = "/notifications" // the legacy inbox does not exist while the centre is on
			}
			v.External = l.Kind == "https"
			v.Label = strings.TrimSpace(l.Label)
			if v.Label == "" {
				v.Label = httpx.T(locale, "notifications.open")
			}
		}
		return v
	}

	titleKey, bodyKey := notify.MessageKeys(k, row.Variant)
	vals := sortedValues(row.Params)
	v.Title = template.HTML(fillS(httpx.T(locale, titleKey), vals, bdi))
	v.TitlePlain = fillS(httpx.T(locale, titleKey), vals, plain)
	if bodyKey != "" {
		body := httpx.T(locale, bodyKey)
		v.Body = template.HTML(fillS(body, vals, bdi))
		v.Long = isLong(body)
	}
	switch row.Source {
	case notify.SourceUpdate:
		v.Sender = httpx.T(locale, "notifications.sender.update")
	default:
		v.Sender = httpx.T(locale, "notifications.sender.system")
	}
	if row.Target != "" {
		t, known := notify.Targets()[row.Target]
		if href, ok := notify.Href(row.Target, row.TargetParams); ok && known && len(allowedOf(d, r, []string{t.Permission})) == 1 {
			v.Href = href
			v.Label = httpx.T(locale, t.LabelKey)
			// A version this till can take: the one update popup.
			switch row.Variant {
			case "can_update", "android", "download":
				if row.Kind == notify.KindUpdateAvailable {
					v.Update, v.Label = true, httpx.T(locale, "status.update_now")
				}
			}
		} else {
			v.NoTarget = true
		}
	}
	return v
}

// notifToken is the bell's change token: the store generation plus a 5-minute
// bucket so an expiry or start boundary shows within 5 minutes. It says
// nothing about the viewer; it only short-circuits an unchanged client.
func notifToken() string {
	return fmt.Sprintf("%d.%d", notify.Generation(), noticesNow().Unix()/300)
}

func registerNotificationsPages(mux *http.ServeMux, d *common.Deps) {
	locale := func(r *http.Request) string { return httpx.RequestLocale(r) }
	empty := func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }
	changed := func(w http.ResponseWriter) { w.Header().Set("HX-Trigger", "notifications-changed") }
	tabOf := func(r *http.Request) (notify.Tab, string) {
		if r.URL.Query().Get("tab") == "archive" {
			return notify.Archive, "archive"
		}
		return notify.Inbox, "inbox"
	}
	get := func(r *http.Request, id string) (notify.Row, bool) {
		row, ok, err := d.Notify.Get(r.Context(), viewerFor(d, r), id)
		if err != nil {
			logging.L().Warnf("notifications: get: %v", err)
			return row, false
		}
		return row, ok
	}
	markRead := func(r *http.Request, row notify.Row) {
		if !row.Unread() {
			return
		}
		if err := d.Notify.MarkRead(r.Context(), row.ID); err != nil {
			logging.L().Warnf("notifications: mark read: %v", err)
			return
		}
		if fn := onNotificationRead(row.Kind); fn != nil {
			fn(r.Context(), d, row)
		}
	}
	rowFragment := func(w http.ResponseWriter, r *http.Request, id string, open bool) {
		changed(w)
		row, ok := get(r, id)
		if !ok {
			empty(w) // gone (expired or withdrawn) between render and tap
			return
		}
		_, tab := tabOf(r)
		httpx.RenderBlock("ui/pages/notifications.html", "notification_row", newNotifRow(d, r, row, open, tab))(w, r)
	}
	viewData := func(r *http.Request, tab notify.Tab, tabName string, openID string) (map[string]any, error) {
		vw := viewerFor(d, r)
		list, err := d.Notify.List(r.Context(), vw, tab)
		if err != nil {
			return nil, err
		}
		rows := make([]notifRowView, 0, len(list))
		canReadAll := false
		for _, row := range list {
			open := row.ID == openID
			if open {
				markRead(r, row)
				now := noticesNow()
				row.ReadAt = &now
			}
			rv := newNotifRow(d, r, row, open, tabName)
			if rv.Unread && !rv.Pinned && tab == notify.Inbox {
				canReadAll = true
			}
			rows = append(rows, rv)
		}
		badge, _ := d.Notify.Count(r.Context(), vw)
		return map[string]any{"Rows": rows, "Tab": tabName, "Unread": badge.Unread, "CanReadAll": canReadAll}, nil
	}

	mux.HandleFunc("GET /notifications", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, true) {
			return
		}
		tab, tabName := tabOf(r)
		vd, err := viewData(r, tab, tabName, r.URL.Query().Get("open"))
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		vd["title"] = httpx.T(locale(r), "page.title.notifications")
		vd["theme"] = d.ResolvedTheme(r)
		vd["menuItems"] = d.MenuSnapshot()
		httpx.Render("ui/pages/notifications.html", vd)(w, r)
	})

	// Bell + burger badge. Order: centre off -> empty; below the memory floor
	// -> empty, no query; unchanged token -> 204 (htmx keeps the mount); no
	// permission -> empty, no count query; else the mount.
	mux.HandleFunc("GET /notifications/bell", func(w http.ResponseWriter, r *http.Request) {
		if !notify.CenterOn() || d.Notify == nil {
			empty(w)
			return
		}
		if bf, ok := d.Notify.(interface{ BelowFloor() bool }); ok && bf.BelowFloor() {
			empty(w)
			return
		}
		token := notifToken()
		if g := r.URL.Query().Get("g"); g != "" && g == token {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !canPerform(d, r, noticesViewAction) {
			empty(w)
			return
		}
		b, err := d.Notify.Count(r.Context(), viewerFor(d, r))
		if err != nil {
			empty(w)
			return
		}
		count := ""
		if b.Unread > 9 {
			count = "9+"
		} else if b.Unread > 0 {
			count = string(rune('0' + b.Unread))
		}
		httpx.RenderBlock("ui/pages/notifications.html", "notifications_bell", map[string]any{
			"Unread": b.Unread, "Count": count, "Critical": b.Critical, "Dot": b.Dot, "Token": token,
		})(w, r)
	})

	mux.HandleFunc("GET /notifications/{id}/row", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, false) {
			return
		}
		rowFragment(w, r, r.PathValue("id"), false)
	})

	// Detail: the inline expanded row. Writes nothing (Show more is the read).
	mux.HandleFunc("GET /notifications/{id}/detail", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, false) {
			return
		}
		rowFragment(w, r, r.PathValue("id"), true)
	})

	// Open / Show more / Mark read. go=1 answers HX-Redirect to the stored
	// target (built by notify.Href, never from the request).
	mux.HandleFunc("POST /notifications/{id}/read", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, false) {
			return
		}
		id := r.PathValue("id")
		row, ok := get(r, id)
		if !ok {
			changed(w)
			empty(w)
			return
		}
		markRead(r, row)
		changed(w)
		if r.URL.Query().Get("go") == "1" {
			_, tab := tabOf(r)
			if rv := newNotifRow(d, r, row, false, tab); rv.Href != "" && !rv.External {
				w.Header().Set("HX-Redirect", rv.Href)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		rowFragment(w, r, id, r.URL.Query().Get("expand") == "1")
	})

	mux.HandleFunc("POST /notifications/{id}/dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, false) {
			return
		}
		id := r.PathValue("id")
		row, ok := get(r, id)
		if !ok {
			changed(w)
			empty(w)
			return
		}
		_, tab := tabOf(r)
		if err := d.Notify.Dismiss(r.Context(), id); err != nil {
			if errors.Is(err, notify.ErrNotDismissible) {
				// A pinned or critical row (or a race): the unchanged row goes
				// back, no error banner (UX §3).
				w.WriteHeader(http.StatusConflict)
				httpx.RenderBlock("ui/pages/notifications.html", "notification_row", newNotifRow(d, r, row, false, tab))(w, r)
				return
			}
			logging.L().Warnf("notifications: dismiss: %v", err)
			common.LocalizedError(w, r, http.StatusInternalServerError, "common.error.server")
			return
		}
		markReadHook(r, d, row)
		changed(w)
		httpx.RenderBlock("ui/pages/notifications.html", "notification_undo", map[string]any{"ID": id, "Tab": tab, "UndoMS": notifUndoMS})(w, r)
	})

	mux.HandleFunc("POST /notifications/{id}/undo", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, false) {
			return
		}
		id := r.PathValue("id")
		// Viewer-scoped like every other write: a row this operator may not
		// see cannot be undismissed (review 2026-12-01).
		if _, ok := get(r, id); !ok {
			changed(w)
			empty(w)
			return
		}
		if err := d.Notify.Undismiss(r.Context(), id); err != nil {
			logging.L().Warnf("notifications: undo: %v", err)
		}
		rowFragment(w, r, id, false)
	})

	mux.HandleFunc("POST /notifications/{id}/ack", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, false) {
			return
		}
		if !noticesCanAcknowledge(d, r) {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		id := r.PathValue("id")
		row, ok := get(r, id)
		if !ok || row.Severity != notify.SevCritical {
			common.LocalizedError(w, r, http.StatusNotFound, "common.error.server")
			return
		}
		if err := d.Notify.Acknowledge(r.Context(), id); err != nil {
			common.LocalizedError(w, r, http.StatusNotFound, "common.error.server")
			return
		}
		if r.URL.Query().Get("from") == "strip" {
			changed(w)
			notificationsStrip(w, r, d)
			return
		}
		rowFragment(w, r, id, true)
	})

	// Mark all read: never dismisses, never touches pinned rows.
	mux.HandleFunc("POST /notifications/read-all", func(w http.ResponseWriter, r *http.Request) {
		if !notifGate(d, w, r, false) {
			return
		}
		if err := d.Notify.MarkAllRead(r.Context(), viewerFor(d, r)); err != nil {
			logging.L().Warnf("notifications: read all: %v", err)
		}
		changed(w)
		vd, err := viewData(r, notify.Inbox, "inbox", "")
		if err != nil {
			common.LocalizedError(w, r, http.StatusInternalServerError, "common.error.server")
			return
		}
		httpx.RenderBlock("ui/pages/notifications.html", "notif_view", vd)(w, r)
	})

	mux.HandleFunc("GET /notifications/strip", func(w http.ResponseWriter, r *http.Request) {
		notificationsStrip(w, r, d)
	})

	// The important toast: at most one, never twice for the same id+rev,
	// notifications.view only. The client skips the poll while the payment
	// overlay is open, so a held toast stays queued (it is only marked shown
	// when it is actually rendered).
	mux.HandleFunc("GET /notifications/toast", func(w http.ResponseWriter, r *http.Request) {
		if !notify.CenterOn() || d.Db == nil || !accountLinkOutAllowed() || !canPerform(d, r, noticesViewAction) {
			empty(w)
			return
		}
		repo := data.NewNotificationRepo(d.Db)
		now := noticesNow()
		n, ok, err := repo.NextToast(r.Context(), now)
		if err != nil || !ok {
			empty(w)
			return
		}
		if err := repo.MarkToasted(r.Context(), n.ID, now); err != nil {
			empty(w)
			return
		}
		httpx.RenderBlock("ui/pages/notifications.html", "notifications_toast", map[string]any{
			"N": n, "Body": noticeBody(n.Body), "DismissMS": noticesToastMS,
		})(w, r)
	})
}

// markReadHook runs the kind's on-read callback for a row that was unread when
// it was dismissed (dismissing counts as reading it).
func markReadHook(r *http.Request, d *common.Deps, row notify.Row) {
	if row.Unread() {
		if fn := onNotificationRead(row.Kind); fn != nil {
			fn(r.Context(), d, row)
		}
	}
}

// notificationsStrip is the critical strip: every role, read-only without
// notifications.view. Cloud rows only, and never on a store channel.
func notificationsStrip(w http.ResponseWriter, r *http.Request, d *common.Deps) {
	if !notify.CenterOn() || d.Db == nil || !accountLinkOutAllowed() {
		w.WriteHeader(http.StatusOK)
		return
	}
	list, err := data.NewNotificationRepo(d.Db).Strip(r.Context(), noticesNow())
	if err != nil || len(list) == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	canView := canPerform(d, r, noticesViewAction)
	httpx.RenderBlock("ui/pages/notifications.html", "notifications_strip", map[string]any{
		"N": list[0], "More": len(list) - 1, "CanView": canView,
		"CanAck": canView && noticesCanAcknowledge(d, r),
	})(w, r)
}
