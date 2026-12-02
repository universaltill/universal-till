package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// ut-docs#7468: a table row action posts _action + _row; the plugin gets
// "row" as a top-level payload key (never inside "form").

const rowActionDocument = `{"document":{"version":1,"title":{"key":"plugin.views.hello"},"components":[
	{"type":"table","columns":[{"label":{"literal":"Register"},"kind":"text"}],"rows":[["Front"],["Back"],["Old"]],
	 "row_action":{"action":"decommission","label":{"literal":"Decommission"},"style":"danger","confirm":{"literal":"Decommission this register?"}},
	 "row_keys":["r1",null,"r3"]},
	{"type":"form","action":"pick","submit":{"literal":"Go"},"fields":[{"name":"day","label":{"literal":"Day"},"kind":"date","value":"2031-12-31"}]}]}}`

func TestPluginView_RowActionRenders_7468(t *testing.T) {
	h := newViewHarness(t)
	h.answerWith(rowActionDocument)
	rec := h.do(http.MethodGet, "/plugin/views", nil, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d:\n%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<th class="plugin-view-row-action" aria-label="Actions"></th>`, `plugin-view-table-row-action`,
		`<input type="hidden" name="_row" value="r1">`,
		`<input type="hidden" name="_row" value="r3">`,
		`aria-label="Decommission: Front"`,
		`aria-label="Decommission: Old"`,
		`hx-confirm="Decommission this register?" data-confirm-ok="Decommission"`,
		`class="btn btn-touch danger"`,
		`type="date"`, `value="2031-12-31"`, `name="_kind.day" value="date"`, `placeholder="YYYY-MM-DD"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
	// The header has no text (table-cards.js would turn text into a labelled,
	// collapsed line on a phone); its name is the aria-label.
	if strings.Contains(body, `class="visually-hidden">Actions`) {
		t.Errorf("the action header must carry no text, only an aria-label")
	}
	// The null-key row has no button and no name.
	if strings.Contains(body, `Decommission: Back`) || strings.Count(body, `name="_row"`) != 2 {
		t.Errorf("a null-key row drew a button (or a key is missing):\n%s", body)
	}
}

func TestPluginView_RowActionPostReachesPlugin_7468(t *testing.T) {
	h := newViewHarness(t)
	h.answerWith(rowActionDocument)
	rec := h.do(http.MethodPost, "/plugin/views", url.Values{"_action": {"decommission"}, "_row": {"r1"}}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST = %d:\n%s", rec.Code, rec.Body.String())
	}
	h.mu.Lock()
	pay := h.lastPay
	h.mu.Unlock()
	if pay["row"] != "r1" || pay["action"] != "decommission" {
		t.Fatalf("payload = %v, want action decommission and row r1", pay)
	}
	if form, _ := pay["form"].(map[string]any); len(form) != 0 {
		t.Fatalf("_row leaked into form: %v", form)
	}

	// A post without _row carries no "row" key.
	h.do(http.MethodPost, "/plugin/views", url.Values{"_action": {"pick"}}, true)
	h.mu.Lock()
	_, has := h.lastPay["row"]
	h.mu.Unlock()
	if has {
		t.Fatal("a post without _row carried a row key")
	}

	// A malformed _row refuses the whole post before the plugin is asked.
	h.mu.Lock()
	h.lastPay = nil
	h.mu.Unlock()
	h.do(http.MethodPost, "/plugin/views", url.Values{"_action": {"decommission"}, "_row": {"../x"}}, true)
	h.mu.Lock()
	asked := h.lastPay != nil
	h.mu.Unlock()
	if asked {
		t.Fatal("the plugin was asked after a malformed _row")
	}
}

// A paged table keeps its row buttons and its paging links.
func TestPluginView_RowActionWithPaging_7468(t *testing.T) {
	h := newViewHarness(t)
	h.answerWith(`{"document":{"version":1,"components":[{"type":"table","columns":[{"label":{"literal":"R"},"kind":"text"}],"rows":[["A"]],"paging":{"page":1,"pages":3},
	 "row_action":{"action":"open","label":{"literal":"Open"}},"row_keys":["a1"]}]}}`)
	body := h.do(http.MethodGet, "/plugin/views", nil, false).Body.String()
	if !strings.Contains(body, `name="_row" value="a1"`) || !strings.Contains(body, `rel="next"`) {
		t.Fatalf("paged table lost its row button or its paging link:\n%s", body)
	}
}
