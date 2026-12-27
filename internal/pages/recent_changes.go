package pages

import (
	"context"
	"fmt"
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
	"github.com/universaltill/universal-till/internal/uislot"
)

// Settings > Recent changes (ADR-0254 decisions 12 to 15, ut-docs#8123): the
// last 7 days of the shop's setting history in a shopkeeper's words, with Undo
// per change and per group. It reads only the local setting_change_log table,
// so it works offline. Manager only (the settings action); an undo is
// PIN-elevated like the other settings changes, runs on the main or a single
// till, writes through the one settings write path (so it records its own
// "undo" rows) and never overwrites a value edited since the change.

const (
	recentChangesDays  = 7 // must equal data.ChangeLogRetention (TestRecentChanges_ListsWhatTheTillKeeps)
	recentChangesLimit = 400
	recentChangesPath  = "/settings/recent-changes"
)

type recentChangeLine struct {
	EntryID string
	Label   string // the shopkeeper's name for the setting or tile
	Change  string // "old → new", or "changed" for a value that is never recorded
	Who     string
	When    string
	Source  string
	Undone  bool
	CanUndo bool
	Stale   bool // the value was changed again since: no Undo here
}

type recentChangeGroup struct {
	Title    string
	GroupID  string
	Lines    []recentChangeLine
	Folded   bool // more than one line: shown as one folded item
	CanUndo  bool
	Delegate bool // the group's Undo is the shop type undo record
	When     string
}

// settingsActionLabel is the shopkeeper's name for a setting key.
func settingsActionLabel(locale, key string) string {
	if key == "shop.type" {
		return httpx.T(locale, "settings.shop_type.title")
	}
	for _, s := range data.AgentSettings {
		if s.Key == key && s.LabelKey != "" {
			return httpx.T(locale, s.LabelKey)
		}
	}
	// No label in the registry: the last part of the key in words, never the raw key.
	name := key
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	name = strings.ReplaceAll(name, "_", " ")
	return strings.ToUpper(name[:1]) + name[1:]
}

func recentChangeValueWords(locale string, kind, v string, isDefault bool) string {
	if isDefault || v == "" {
		return httpx.T(locale, "settings.recent_changes.default")
	}
	if kind == shopoverrides.KindMenu {
		switch v {
		case shopoverrides.TileHidden:
			return httpx.T(locale, "settings.recent_changes.tile_hidden")
		case shopoverrides.TileShown:
			return httpx.T(locale, "settings.recent_changes.tile_shown")
		}
	}
	switch strings.ToLower(v) {
	case "true", "1", "on", "yes":
		return httpx.T(locale, "settings.recent_changes.value_on")
	case "false", "0", "off", "no":
		return httpx.T(locale, "settings.recent_changes.value_off")
	}
	return strings.ReplaceAll(v, "_", " ")
}

func recentChangeSourceWords(locale, src string) string {
	switch src {
	case data.ChangeSourceShopTypeApply, data.ChangeSourceReset, data.ChangeSourceUndo, data.ChangeSourceMigration, data.ChangeSourceTemplate, data.ChangeSourceUser:
		return httpx.T(locale, "settings.recent_changes.source."+src)
	}
	return ""
}

// recentChangeTileLabel is the Menu tile's own label.
func recentChangeTileLabel(locale, tile string) string {
	if e, ok := uislot.CoreMenuEntry(tile); ok && e.LabelKey != "" {
		return httpx.T(locale, e.LabelKey)
	}
	return strings.TrimPrefix(tile, "/")
}

// currentChangeValue reads what is stored now for a history row, in the same
// terms the row recorded it (Menu rows: the tile override state, "" = default).
func currentChangeValue(ctx context.Context, d *common.Deps, row data.ChangeLogRow) string {
	if row.Kind == shopoverrides.KindMenu {
		v, _ := common.OverridesDoc(ctx, d.Settings).Get(shopoverrides.KindMenu, row.Key)
		return v
	}
	v, _, _ := d.Settings.Get(ctx, row.Key)
	return v
}

func registerRecentChanges(mux *http.ServeMux, d *common.Deps, posRepo *data.POSRepo) {
	authRepo := data.NewAuthRepo(d.Db)
	whoFor := func(ctx context.Context, locale string, cache map[string]string, row data.ChangeLogRow) string {
		if row.ActorRef == "" {
			return httpx.T(locale, "settings.recent_changes.who_system")
		}
		if n, ok := cache[row.ActorRef]; ok {
			return n
		}
		name := httpx.T(locale, "settings.recent_changes.who_former")
		if u, found, err := authRepo.GetUser(ctx, row.ActorRef); err == nil && found {
			if name = strings.TrimSpace(u.DisplayName); name == "" {
				name = u.Username
			}
		}
		cache[row.ActorRef] = name
		return name
	}

	build := func(ctx context.Context, locale string) ([]recentChangeGroup, error) {
		since := time.Now().Add(-recentChangesDays * 24 * time.Hour)
		rows, err := d.Settings.ChangeLogSince(ctx, since, recentChangesLimit)
		if err != nil {
			return nil, err
		}
		_, undoLive := shopTypeLiveUndoCtx(ctx, d)
		cache := map[string]string{}
		var groups []recentChangeGroup
		index := map[string]int{}
		for _, row := range rows { // newest first
			line := recentChangeLine{EntryID: row.EntryID, Who: whoFor(ctx, locale, cache, row), Source: recentChangeSourceWords(locale, row.Source), Undone: row.UndoneBy != ""}
			if t, ok := httpx.ParseStoredTime(row.At); ok {
				line.When = httpx.FormatDateTime(t.Local(), locale)
			}
			label := settingsActionLabel(locale, row.Key)
			if row.Kind == shopoverrides.KindMenu {
				label = strings.ReplaceAll(httpx.T(locale, "settings.recent_changes.menu_tile"), "{tile}", recentChangeTileLabel(locale, row.Key))
			}
			line.Label = label
			if row.Redacted {
				line.Change = httpx.T(locale, "settings.recent_changes.changed")
			} else {
				line.Change = strings.NewReplacer("{old}", recentChangeValueWords(locale, row.Kind, row.OldValue, row.OldDefault),
					"{new}", recentChangeValueWords(locale, row.Kind, row.NewValue, row.NewDefault)).Replace(httpx.T(locale, "settings.recent_changes.old_new"))
			}
			if !line.Undone && !row.Redacted && row.Key != "shop.type" && row.Source != data.ChangeSourceUndo {
				if currentChangeValue(ctx, d, row) == row.NewValue {
					line.CanUndo = true
				} else {
					line.Stale = true
				}
			}
			gi, ok := index[row.GroupID]
			if !ok || row.GroupID == "" {
				groups = append(groups, recentChangeGroup{GroupID: row.GroupID, When: line.When})
				gi = len(groups) - 1
				if row.GroupID != "" {
					index[row.GroupID] = gi
				}
			}
			g := &groups[gi]
			g.Lines = append(g.Lines, line)
			if row.Source == data.ChangeSourceShopTypeApply || row.Source == data.ChangeSourceReset {
				g.Delegate = undoLive
				if row.Key == "shop.type" { // resolved below, once the whole group is known
					g.Title = row.Source + "|" + row.NewValue
				} else if g.Title == "" {
					g.Title = row.Source
				}
			}
		}
		for i := range groups {
			g := &groups[i]
			g.Folded = len(g.Lines) > 1 || g.Delegate
			n := strconv.Itoa(len(g.Lines))
			switch {
			case strings.HasPrefix(g.Title, data.ChangeSourceShopTypeApply):
				typ := ""
				if _, v, ok := strings.Cut(g.Title, "|"); ok {
					typ = shopTypeLabel(locale, v)
				}
				key := "settings.recent_changes.group_apply"
				if typ == "" {
					key = "settings.recent_changes.group_apply_same"
				}
				g.Title = strings.NewReplacer("{type}", typ, "{count}", n).Replace(httpx.T(locale, key))
			case strings.HasPrefix(g.Title, data.ChangeSourceReset):
				g.Title = strings.ReplaceAll(httpx.T(locale, "settings.recent_changes.group_reset"), "{count}", n)
			default:
				g.Title = strings.ReplaceAll(httpx.T(locale, "settings.recent_changes.group_generic"), "{count}", n)
			}
			for _, l := range g.Lines {
				if l.CanUndo {
					g.CanUndo = true
				}
			}
			if !g.Delegate && g.Folded && !g.CanUndo {
				g.CanUndo = false
			}
		}
		return groups, nil
	}

	mux.HandleFunc("GET /settings/recent-changes", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		customersNoStore(w)
		groups, err := build(r.Context(), locale)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		notice := ""
		if n := r.URL.Query().Get("undone"); n != "" {
			notice = strings.ReplaceAll(httpx.T(locale, "settings.recent_changes.undone_done"), "{count}", n)
			if k := r.URL.Query().Get("skipped"); k != "" && k != "0" {
				notice += " " + strings.ReplaceAll(httpx.T(locale, "settings.recent_changes.undone_skipped"), "{count}", k)
			}
		}
		httpx.Render("ui/pages/recent_changes.html", map[string]any{
			"title":     httpx.T(locale, "settings.recent_changes.title"),
			"theme":     d.ResolvedTheme(r),
			"groups":    groups,
			"notice":    notice,
			"satellite": tillFollowsMain(r.Context(), d),
			"days":      recentChangesDays,
		})(w, r)
	})

	// Undo one or more changes. The form names entry ids (or one group id);
	// the server reads the rows itself and re-checks each one.
	mux.HandleFunc("POST /api/settings/recent-changes/undo", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if !requirePage(d, w, r, "settings") || !shopTypeMainOnly(w, r, d) {
			return
		}
		_ = r.ParseForm()
		locale := httpx.RequestLocale(r)
		entries, group := r.Form["entry"], strings.TrimSpace(r.Form.Get("group"))
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			hidden := []elevationHiddenField{}
			for _, e := range entries {
				hidden = append(hidden, elevationHiddenField{Name: "entry", Value: e})
			}
			if group != "" {
				hidden = append(hidden, elevationHiddenField{Name: "group", Value: group})
			}
			renderElevationPrompt(w, r, "/api/settings/recent-changes/undo", "#recent-changes-msg",
				httpx.T(locale, "settings.recent_changes.elevation_summary"), hidden, elev)
			return
		}
		since := time.Now().Add(-recentChangesDays * 24 * time.Hour)
		all, err := d.Settings.ChangeLogSince(r.Context(), since, recentChangesLimit)
		if err != nil {
			shopTypeFragmentError(w, http.StatusInternalServerError, httpx.T(locale, "settings.recent_changes.error"))
			return
		}
		want := map[string]bool{}
		for _, e := range entries {
			want[e] = true
		}
		var todo []data.ChangeLogRow
		for i := len(all) - 1; i >= 0; i-- { // oldest first; later undo of a same key wins
			row := all[i]
			if (group != "" && row.GroupID == group) || want[row.EntryID] {
				todo = append(todo, row)
			}
		}
		ctx := r.Context()
		doc := common.OverridesDoc(ctx, d.Settings)
		docBefore := doc.Encode()
		writes := map[string]string{}
		var undone []data.ChangeLogRow
		skipped := 0
		for i := len(todo) - 1; i >= 0; i-- { // newest first: undo in reverse order
			row := todo[i]
			if row.UndoneBy != "" || row.Redacted || row.Key == "shop.type" || row.Source == data.ChangeSourceUndo || shopoverridesDenied(row) {
				skipped++
				continue
			}
			if currentChangeValue(ctx, d, row) != row.NewValue {
				skipped++ // edited since: the newer value wins
				continue
			}
			if row.Kind == shopoverrides.KindMenu {
				if row.OldDefault || row.OldValue == "" {
					doc.Clear(shopoverrides.KindMenu, row.Key)
				} else if err := doc.Set(shopoverrides.KindMenu, row.Key, row.OldValue, time.Now()); err != nil {
					skipped++
					continue
				}
			} else if err := rejectRealSalesOn(ctx, d, row.Key, row.OldValue); err != nil {
				skipped++ // the value that was there before is not allowed now
				continue
			} else {
				writes[row.Key] = row.OldValue // "" for a value that was unset
			}
			undone = append(undone, row)
		}
		if len(undone) == 0 {
			shopTypeFragmentError(w, http.StatusConflict, httpx.T(locale, "settings.recent_changes.nothing_to_undo"))
			return
		}
		if enc := doc.Encode(); enc != docBefore {
			writes[shopoverrides.Key] = enc
		}
		undoGroup := data.NewChangeGroupID()
		if err := d.Settings.SetMany(data.WithChange(ctx, data.ChangeContext{Source: data.ChangeSourceUndo, GroupID: undoGroup}), writes); err != nil { // settings-write:allow undo of recorded changes (main/single till, PIN-elevated, audited below)
			logging.L().Errorf("recent changes undo: write: %v", err)
			shopTypeFragmentError(w, http.StatusInternalServerError, httpx.T(locale, "settings.recent_changes.error"))
			return
		}
		linkUndone(ctx, d, undoGroup, undone)
		d.ReloadTemplate(ctx)
		d.ReloadMenuAmendments(ctx)
		republishSeededState(ctx, d)
		keys := make([]string, 0, len(undone))
		for _, u := range undone {
			keys = append(keys, u.Key)
		}
		sort.Strings(keys)
		settingsAudit(r, posRepo, elev, "settings", "recent_changes", "setting_changes_undone", map[string]any{"keys": keys})
		w.Header().Set("HX-Redirect", recentChangesPath+"?"+url.Values{"undone": {strconv.Itoa(len(undone))}, "skipped": {strconv.Itoa(skipped)}}.Encode())
		settingsRespondSaved(w, r, elev)
	})
}

// shopoverridesDenied: a row the undo must never write, whatever the log says
// (the log is data): the denied families and anything the history withheld.
func shopoverridesDenied(row data.ChangeLogRow) bool {
	if row.Kind == shopoverrides.KindMenu {
		return false
	}
	logged, redacted := data.HistoryPolicy(row.Key)
	return !logged || redacted
}

// linkUndone sets undone_by on each original row to the undo row of the same
// key that the undo just wrote (group undoGroup).
func linkUndone(ctx context.Context, d *common.Deps, undoGroup string, originals []data.ChangeLogRow) {
	rows, err := d.Settings.ChangeLogGroup(ctx, undoGroup)
	if err != nil {
		logging.L().Warnf("recent changes undo: link: %v", err)
		return
	}
	byKey := map[string]string{}
	for _, u := range rows {
		byKey[u.Kind+"|"+u.Key] = u.EntryID
	}
	for _, o := range originals {
		if id, ok := byKey[o.Kind+"|"+o.Key]; ok {
			if err := d.Settings.MarkChangeUndone(ctx, o.EntryID, id); err != nil {
				logging.L().Warnf("recent changes undo: link %s: %v", o.EntryID, err)
			}
		}
	}
}

var _ = fmt.Sprintf
