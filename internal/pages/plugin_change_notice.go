package pages

import (
	"context"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pluginchangenotice"
	"github.com/universaltill/universal-till/internal/pluginsecretapply"
)

// "An important plugin setting was changed" (ADR-0214 D3, ut-docs#7435): a
// plugin manifest marks a setting notify_on_change; a change to it, from the
// cloud or on this till, adds a notice here and an audit row. The notice names
// the plugin, the setting and when; never a value.

const changeNoticeVisible = 5

func changeNoticeService(d *common.Deps) *pluginchangenotice.Service {
	return &pluginchangenotice.Service{Store: data.NewSettingsRepo(d.Db)}
}

// pluginChangeNotifier is the pluginsecretapply.ChangeNotifier of the till
// (and the settings page's own edit hook): add the notice, write the audit
// row. Failures are logged, never returned: a notice must not undo a write.
type pluginChangeNotifier struct{ d *common.Deps }

func (n pluginChangeNotifier) SettingsChanged(ctx context.Context, pluginID string, keys []string, origin string, ver int64) {
	if len(keys) == 0 {
		return
	}
	if err := changeNoticeService(n.d).Add(ctx, pluginID, keys, origin); err != nil {
		logging.L().Warnf("[plugins] change notice for %s: %v", pluginID, err)
	}
	// ver (the applied directive version) is recorded for a cloud change only;
	// never a value.
	audit := map[string]any{"keys": keys, "origin": origin}
	if ver > 0 {
		audit["ver"] = ver
	}
	if err := data.NewPOSRepo(n.d.Db).InsertAudit(ctx, nil, "system", "plugin", pluginID, "plugin_setting_notify_change",
		audit, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Warnf("[plugins] change notice audit for %s: %v", pluginID, err)
	}
}

// changeNoticeLine is one rendered line; Sentence is built from escaped parts.
type changeNoticeLine struct {
	Sentence template.HTML
}

type changeNoticeGroup struct {
	PluginID, PluginName string
	CheckLabel           string // accessible name of the Check settings link
	Visible, More        []changeNoticeLine
}

// changeNoticeView feeds partials/plugin_change_notice.html.
type changeNoticeView struct {
	Groups []changeNoticeGroup
	// ForPlugin is set on a plugin's own settings page: no heading, no Check
	// link, and Dismiss clears only that plugin's notices.
	ForPlugin string
	Named     bool // several plugins: each group has a heading
}

// changeNoticeBanner builds the banner for the Plugins page (pluginID "") or
// one plugin's settings page; nil when nothing is to show. A failure never
// takes the page down.
func changeNoticeBanner(d *common.Deps, r *http.Request, pluginID string) *changeNoticeView {
	ctx := r.Context()
	items, err := changeNoticeService(d).Current(ctx, pluginID)
	if err != nil {
		logging.L().Warnf("[plugins] change notices list: %v", err)
		return nil
	}
	if len(items) == 0 {
		return nil
	}
	locale := httpx.RequestLocale(r)
	names := map[string]string{}
	if pluginID == "" {
		if rows, err := data.NewPluginRepo(d.Db).ListManagedPlugins(ctx); err == nil {
			for _, p := range rows {
				names[p.ID] = p.Name
			}
		}
	}
	v := &changeNoticeView{ForPlugin: pluginID, Named: pluginID == ""}
	idx := map[string]int{}
	for _, it := range items {
		gi, ok := idx[it.PluginID]
		if !ok {
			name := names[it.PluginID]
			if name == "" {
				name = it.PluginID
			}
			v.Groups = append(v.Groups, changeNoticeGroup{
				PluginID: it.PluginID, PluginName: name,
				CheckLabel: fmt.Sprintf(httpx.T(locale, "plugins.change_notice.check_for"), name),
			})
			gi = len(v.Groups) - 1
			idx[it.PluginID] = gi
		}
		g := &v.Groups[gi]
		line := changeNoticeLine{Sentence: changeNoticeSentence(ctx, d, it, locale)}
		if len(g.Visible) < changeNoticeVisible {
			g.Visible = append(g.Visible, line)
		} else {
			g.More = append(g.More, line)
		}
	}
	return v
}

func changeNoticeSentence(ctx context.Context, d *common.Deps, it pluginchangenotice.Item, locale string) template.HTML {
	label := it.Key
	if m := settingsFormManifest(ctx, d, it.PluginID); m != nil {
		if decl := m.SettingDecl(it.Key); decl != nil && decl.Label != "" {
			label = httpx.T(locale, decl.Label)
		} else if id, ok := strings.CutPrefix(it.Key, pluginsecretapply.NoticeActionPrefix); ok && m.Action(id) != nil {
			label = httpx.T(locale, m.Action(id).Label)
		}
	}
	when := it.At
	whenText := it.At
	if t, err := time.Parse(time.RFC3339, it.At); err == nil {
		whenText = httpx.FormatDateTime(t.Local(), locale)
		when = t.UTC().Format(time.RFC3339)
	}
	key := "plugins.change_notice.item_till"
	if it.Origin == pluginchangenotice.OriginCloud {
		key = "plugins.change_notice.item_cloud"
	}
	// html.EscapeString keeps every %s verb intact; the two arguments are
	// escaped separately, so nothing from a manifest or the clock is markup.
	return template.HTML(fmt.Sprintf(html.EscapeString(httpx.T(locale, key)),
		`<strong dir="auto">`+html.EscapeString(label)+`</strong>`,
		`<time datetime="`+html.EscapeString(when)+`" dir="auto">`+html.EscapeString(whenText)+`</time>`))
}

// registerPluginChangeNotice wires the banner's dismiss button.
func registerPluginChangeNotice(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /plugins/change-notices/dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "plugin_management") {
			return
		}
		_ = r.ParseForm()
		if err := changeNoticeService(d).Dismiss(r.Context(), r.FormValue("plugin_id")); err != nil {
			logging.L().Warnf("[plugins] dismiss change notices: %v", err)
			http.Error(w, "dismiss failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
