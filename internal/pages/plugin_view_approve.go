package pages

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pluginview"
)

// G3 (ADR-0121 s7 amendment, 2026-12-15): a plugin button or form may carry
// approve:"manager". Core remembers, per entry, which actions of the document
// it last drew ask a manager PIN, and decides from that memory (never from
// the post) whether an action post must carry one. The PIN is asked in core's
// own dialog before the plugin is asked; the plugin only ever sees the
// approver's id, never the PIN.

const (
	// viewApprovalTTL bounds how long a drawn document's approval rule is kept.
	viewApprovalTTL = 6 * time.Hour
	// viewApprovalMax bounds the registry (entries x actions).
	viewApprovalMax = 256
	// approvalFormPT is core's own hidden field naming the panel the dialog's
	// retry must answer into; approvalFormPIN is the PIN field.
	approvalFormPT  = "_pt"
	approvalFormPIN = "override_pin"
)

type approvalRule struct {
	pluginview.ViewApprove
	at time.Time
}

var approvals = struct {
	mu    sync.Mutex
	rules map[string]approvalRule // pluginID \x00 route \x00 action
}{rules: map[string]approvalRule{}}

func approvalKey(pluginID, route, action string) string {
	return pluginID + "\x00" + route + "\x00" + action
}

// rememberApprovals replaces the approval rules of entry with those of v (the
// document just drawn): an action the plugin no longer asks approval for
// stops asking.
func rememberApprovals(entry data.PageEntryRow, v pluginview.View) {
	prefix := entry.PluginID + "\x00" + entry.Route + "\x00"
	ap := v.Approvals()
	now := time.Now()
	approvals.mu.Lock()
	defer approvals.mu.Unlock()
	for k := range approvals.rules {
		if strings.HasPrefix(k, prefix) {
			delete(approvals.rules, k)
		}
	}
	for action, a := range ap {
		approvals.rules[prefix+action] = approvalRule{ViewApprove: a, at: now}
	}
	if len(approvals.rules) > viewApprovalMax {
		type kv struct {
			k string
			t time.Time
		}
		all := make([]kv, 0, len(approvals.rules))
		for k, r := range approvals.rules {
			all = append(all, kv{k, r.at})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
		for _, e := range all[:len(all)-viewApprovalMax] {
			delete(approvals.rules, e.k)
		}
	}
}

// approvalFor returns the rule for an action of entry, if the document last
// drawn asked a PIN for it.
func approvalFor(entry data.PageEntryRow, action string) (pluginview.ViewApprove, bool) {
	approvals.mu.Lock()
	defer approvals.mu.Unlock()
	k := approvalKey(entry.PluginID, entry.Route, action)
	r, ok := approvals.rules[k]
	if !ok {
		return pluginview.ViewApprove{}, false
	}
	if time.Since(r.at) > viewApprovalTTL {
		delete(approvals.rules, k)
		return pluginview.ViewApprove{}, false
	}
	return r.ViewApprove, true
}

// takeApprovalFields removes core's own approval fields (the PIN and the
// panel the dialog's retry answers into) from a url-encoded post BEFORE the
// plugin's form is decoded, so neither can reach the plugin as a form value.
// A multipart post has none: an approve action cannot post one.
func takeApprovalFields(w http.ResponseWriter, r *http.Request) (pin, panel string) {
	if isMultipartForm(r) {
		return "", ""
	}
	r.Body = http.MaxBytesReader(w, r.Body, pluginview.MaxFormBytes)
	if err := r.ParseForm(); err != nil {
		return "", "" // readPluginViewForm reports it
	}
	pin = r.PostForm.Get(approvalFormPIN)
	panel = r.PostForm.Get(approvalFormPT)
	r.PostForm.Del(approvalFormPIN)
	r.PostForm.Del(approvalFormPT)
	return pin, panel
}

// approvalGate asks the manager PIN for an approve action. ok=true: approved
// (the approver is in the returned context value); ok=false: the dialog (or a
// refusal) was written and the plugin must not be asked.
func approvalPrompt(w http.ResponseWriter, r *http.Request, d *common.Deps, entry data.PageEntryRow, action string, rule pluginview.ViewApprove, pin, panelTarget string, posted url.Values) (elevationCheck, bool) {
	elev := checkStepUp(d, r, "settings", pin)
	if elev.Outcome == elevated {
		return elev, true
	}
	hidden := []elevationHiddenField{{Name: "_action", Value: action}}
	if panelTarget != "" {
		hidden = append(hidden, elevationHiddenField{Name: approvalFormPT, Value: panelTarget})
	}
	keys := make([]string, 0, len(posted))
	for k := range posted {
		if k != "_action" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range posted[k] {
			hidden = append(hidden, elevationHiddenField{Name: k, Value: v})
		}
	}
	var ctxName, ctxNote string
	if len(rule.Context) > 0 {
		ctxName = rule.Context[0]
	}
	if len(rule.Context) > 1 {
		ctxNote = rule.Context[1]
	}
	// The dialog's own message box is the panel's failure slot, so the panel
	// stays on screen while the PIN is typed.
	box := "plugin-view-alert"
	if panelTarget != "" && panelTarget != "plugin-view" {
		box = panelTarget + "-alert"
	}
	renderElevationPromptCtx(w, r, entry.Route, "#"+box, rule.Summary, hidden, elev, false, ctxName, ctxNote)
	return elev, false
}

// refreshURL is the poll URL of a document that asked to refresh: the entry's
// own route with the asked params and core's _refresh/_seen. "" = none.
func refreshURL(route string, params map[string]string, v pluginview.View) string {
	if v.RefreshS == 0 || v.Seen == "" {
		return ""
	}
	q := url.Values{}
	for k, val := range params {
		q.Set(k, val)
	}
	q.Set(pluginRefreshParam, "1")
	q.Set(pluginSeenParam, v.Seen)
	return route + "?" + q.Encode()
}

// pluginRefreshParam and pluginSeenParam are core's own query parameters of a
// document refresh; they never reach the plugin (pluginViewParams).
const (
	pluginRefreshParam = "_refresh"
	pluginSeenParam    = "_seen"
)
