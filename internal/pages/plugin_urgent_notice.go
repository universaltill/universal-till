package pages

import (
	"fmt"
	"html"
	"html/template"
	"net/http"
	"sort"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// urgentDoneShown is how long an update that installed itself is shown on
// Plugins. The audit row stays.
const urgentDoneShown = 30 * 24 * time.Hour

// urgentNoticeView feeds partials/plugin_urgent_notice.html (ADR-0287).
type urgentNoticeView struct {
	Waiting, Done []urgentNoticeLine
}

type urgentNoticeLine struct {
	Sentence template.HTML
	Reason   string // the marketplace's own English text
	Why      string
}

// urgentWhyKeys: every urgentWait* code has its sentence (a test pins it).
var urgentWhyKeys = map[string]string{
	urgentWaitSale:       "plugins.urgent.why.sale_open",
	urgentWaitNetwork:    "plugins.urgent.why.retry",
	urgentWaitPayment:    "plugins.urgent.why.payment_open",
	urgentWaitPermission: "plugins.urgent.why.permissions",
	urgentWaitManager:    "plugins.urgent.why.manager",
	urgentWaitTillOld:    "plugins.urgent.why.till_too_old",
	urgentWaitFailed:     "plugins.urgent.why.failed",
	urgentWaitRolledBack: "plugins.urgent.why.rolled_back",
	urgentWaitQuiet:      "plugins.urgent.why.quiet",
	urgentWaitStuck:      "plugins.urgent.why.stuck",
}

// urgentNotice builds the notice, nil when there is nothing to say. A failure
// never takes the page down.
func urgentNotice(d *common.Deps, r *http.Request, now time.Time) *urgentNoticeView {
	if d.Settings == nil {
		return nil
	}
	st, err := lockedUrgentState(r.Context(), d)
	if err != nil {
		logging.L().Warnf("%v", err)
		return nil
	}
	loc := httpx.RequestLocale(r)
	ids := make([]string, 0, len(st))
	for id := range st {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	// The format keeps its %s verbs through EscapeString; every argument is
	// escaped on its own.
	line := func(key string, args ...string) template.HTML {
		esc := make([]any, len(args))
		for i, a := range args {
			esc[i] = `<strong dir="auto">` + html.EscapeString(a) + `</strong>`
		}
		return template.HTML(fmt.Sprintf(html.EscapeString(httpx.T(loc, key)), esc...))
	}
	v := &urgentNoticeView{}
	for _, id := range ids {
		p := st[id]
		if p == nil {
			continue
		}
		name := p.Name
		if name == "" {
			name = id
		}
		if w := p.Waiting; w != nil {
			v.Waiting = append(v.Waiting, urgentNoticeLine{
				Sentence: line("plugins.urgent.waiting_line", name, w.Version), Reason: w.Reason, Why: httpx.T(loc, urgentWhyKeys[w.Code]),
			})
		}
		if l := p.Last; l != nil && now.Sub(l.At) < urgentDoneShown {
			v.Done = append(v.Done, urgentNoticeLine{
				Sentence: line("plugins.urgent.done_line", name, l.From, l.To, httpx.FormatDateTime(l.At.Local(), loc)), Reason: l.Reason,
			})
		}
	}
	if len(v.Waiting)+len(v.Done) == 0 {
		return nil
	}
	return v
}
