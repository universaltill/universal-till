package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pluginview"
)

// The calendar components drawn by core (ADR-0121 s7 addendum 2026-12-17):
// a positioned time grid, never a table; every plugin text escaped; blocks
// and slots post _action + _row to the entry's own route.
const calendarDoc = `{"document":{"version":1,"components":[
{"type":"toolbar","title":{"literal":"December"},"subtitle":{"literal":"2026"},"groups":[
 {"kind":"buttons","place":"top_start","label":{"literal":"Add"},"items":[{"label":{"literal":"New booking"},"icon":"add","action":"new"}]},
 {"kind":"segmented","place":"top_center","label":{"literal":"View"},"items":[{"label":{"literal":"Day"},"params":{"view":"day"}},{"label":{"literal":"Week"},"current":true,"params":{"view":"week"}}]},
 {"kind":"buttons","label":{"literal":"Move"},"items":[{"label":{"literal":"Previous"},"icon":"prev","params":{"date":"2026-12-09"}},{"label":{"literal":"Today"},"params":{"date":"2031-12-16"}}]},
 {"kind":"chips","label":{"literal":"Staff"},"items":[{"label":{"literal":"Alex"},"badge":{"literal":"AL"},"tone":1,"current":true,"params":{"staff":"s1"}}]}]},
{"type":"time_grid","label":{"literal":"Calendar"},"minutes":600,"step_min":15,
 "columns":[{"label":{"literal":"Alex"}},{"label":{"literal":"Wed"},"badge":{"literal":"16"},"current":true,"shaded":true,"params":{"view":"day","date":"2031-12-16"}}],
 "marks":[{"at":0,"label":{"literal":"07:00"}},{"at":60,"label":{"literal":"08:00"}}],
 "shades":[{"col":1,"from":360,"to":420,"label":{"literal":"Break"}}],
 "blocks":[{"col":0,"from":180,"to":225,"title":{"literal":"Tom"},"time":{"literal":"10:00–10:45"},"tone":1,"key":"b1"},
           {"col":0,"from":210,"to":330,"title":{"literal":"<img src=x onerror=alert(1)>"},"tone":2,"key":"b2","light_spans":[{"from":240,"to":270}]}],
 "block_action":{"action":"open","label":{"literal":"Open"}},
 "slots":[{"col":0,"at":345,"key":"t1","label":{"literal":"Book 12:45"}}],
 "slot_action":{"action":"pick","label":{"literal":"Book"}},
 "now":{"at":530,"label":{"literal":"15:50"},"col":1},"all_day":{"literal":"all-day"},"scroll_to":120,"side_panel":true},
{"type":"heading","text":{"literal":"Lee"}},
{"type":"button","action":"close","label":{"literal":"Close"}}]}}`

func renderCalendar(t *testing.T, ro bool) string {
	t.Helper()
	doc, err := pluginview.DecodeViewAnswer([]byte(calendarDoc), pluginview.Context{PluginID: "com.example.cal"})
	if err != nil {
		t.Fatal(err)
	}
	view := doc.Prepare("en")
	view.LinkPaging("/plugin/cal", nil)
	rec := httptest.NewRecorder()
	httpx.RenderWith(pluginViewFiles, httpx.FuncsFor("en"))("pluginview_body", pluginViewBody{Route: "/plugin/cal", View: view, ReadOnly: ro})(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("render: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestPluginView_TimeGridRender(t *testing.T) {
	body := renderCalendar(t, false)
	grid := body[strings.Index(body, `class="tg"`):]
	grid = grid[:strings.Index(grid, `</section>`)]
	for _, want := range []string{
		`style="--tg-min:600;--tg-step:15;--tg-cols:2"`,
		// Tom 10:00-10:45 beside Ravi: lane 0 of 2, from 180 for 45 minutes.
		`style="--f:180;--d:45;--l:0;--n:2"`,
		`style="--f:210;--d:120;--l:1;--n:2"`,
		// the processing gap: a lighter span 30 minutes into the block.
		`class="tg-light" style="--lf:30;--ld:30"`,
		`name="_row" value="b1"`, `aria-label="Tom, 10:00–10:45"`,
		`name="_action" value="open"`, `name="_action" value="pick"`,
		`class="tg-slot" name="_row" value="t1"`, `aria-label="Book 12:45"`,
		`class="tg-now-pill" style="--at:530"`, `>15:50<`,
		`class="tg-now is-here"`, `data-scroll-to="120"`,
		`href="/plugin/cal?date=2031-12-16&amp;view=day"`,
		`class="tg-shade is-labelled" style="--f:360;--d:60"`,
		// tester round 3: a time range reads start first in RTL too
		`class="tg-block-time" dir="ltr"`,
	} {
		if !strings.Contains(grid, want) {
			t.Errorf("grid lacks %s", want)
		}
	}
	if strings.Contains(grid, "<table") || strings.Contains(grid, "<tr") {
		t.Error("the time grid is drawn as a table")
	}
	if strings.Contains(body, "<img src=x") || !strings.Contains(body, "&lt;img src=x onerror=alert(1)&gt;") {
		t.Error("a plugin literal is not escaped")
	}
	if !strings.Contains(body, `class="pv-split has-aside"`) || !strings.Contains(body, `<aside class="pv-aside"`) {
		t.Error("side_panel with components after the grid draws no aside")
	}
	if i, j := strings.Index(body, `<aside`), strings.Index(body, ">Lee<"); i < 0 || j < i {
		t.Error("the components after the grid are not inside the aside")
	}
	// toolbar: segmented link with aria-current, icon item with a hidden label, action item posts.
	for _, want := range []string{`href="/plugin/cal?view=week" aria-current="true"`, `class="visually-hidden">Previous<`,
		`name="_action" value="new"`, `class="pv-tb-badge tg-tone-1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("toolbar lacks %s", want)
		}
	}
}

func TestPluginView_TimeGridReadOnly(t *testing.T) {
	body := renderCalendar(t, true)
	if strings.Contains(body, "<form") || strings.Contains(body, "<button") {
		t.Error("a read-only calendar draws controls")
	}
	if !strings.Contains(body, `class="tg-block tg-tone-1 is-mid"`) {
		t.Error("a read-only grid still draws its blocks")
	}
}

// Part C (2026-12-17): a number field with a stepper, a resizable block with
// its grip and hidden resize form, a free slot inside a processing gap drawn
// above its block.
func renderDocBody(t *testing.T, raw string, ro bool) string {
	t.Helper()
	doc, err := pluginview.DecodeViewAnswer([]byte(raw), pluginview.Context{PluginID: "com.example.cal"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	httpx.RenderWith(pluginViewFiles, httpx.FuncsFor("en"))("pluginview_body", pluginViewBody{Route: "/plugin/cal", View: doc.Prepare("en"), ReadOnly: ro})(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("render: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestPluginView_NumberStepperRender(t *testing.T) {
	body := renderDocBody(t, `{"document":{"version":1,"components":[{"type":"form","action":"save","submit":{"literal":"Save"},"fields":[
	 {"name":"len","label":{"literal":"Length (min)"},"kind":"number","value":"45","step":5,"min":5,"max":480,"presets":[15,30,45]}]}]}}`, false)
	for _, want := range []string{
		`name="_kind.len" value="number"`,
		`class="pv-stepper" data-pv-step="5" data-pv-min="5" data-pv-max="480"`,
		`data-pv-delta="-1" aria-label="5 less"`, `data-pv-delta="1" aria-label="5 more"`,
		`name="len" value="45" inputmode="numeric"`,
		`class="pv-preset" data-pv-set="15">15<`, `data-pv-set="45">45<`,
		`<bdi>Length (min)</bdi>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("stepper lacks %s", want)
		}
	}
	plain := renderDocBody(t, `{"document":{"version":1,"components":[{"type":"form","action":"save","submit":{"literal":"Save"},"fields":[
	 {"name":"n","label":{"literal":"N"},"kind":"number","value":"4.5"}]}]}}`, false)
	if strings.Contains(plain, "pv-stepper") || !strings.Contains(plain, `inputmode="decimal"`) {
		t.Error("a plain number field changed")
	}
}

func TestPluginView_TimeGridResizeRender(t *testing.T) {
	raw := `{"document":{"version":1,"components":[{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],
	 "blocks":[{"col":0,"from":60,"to":150,"title":{"literal":"Tom"},"tone":1,"key":"b1","resizable":true,"light_spans":[{"from":90,"to":120}]},
	           {"col":0,"from":300,"to":330,"title":{"literal":"Ravi"},"tone":2,"key":"b2"}],
	 "block_action":{"action":"open","label":{"literal":"Open"}},
	 "resize_action":{"action":"size","label":{"literal":"Change length"}},
	 "slots":[{"col":0,"at":90,"key":"t1","label":{"literal":"Book 08:30"}},{"col":0,"at":180,"key":"t2","label":{"literal":"Book 10:00"}}],
	 "slot_action":{"action":"pick","label":{"literal":"Book"}}}]}}`
	body := renderDocBody(t, raw, false)
	for _, want := range []string{
		`class="tg-resize" data-tg-resize title="Drag to change the length" aria-hidden="true"`,
		`class="tg-resize-form" hidden method="post" action="/plugin/cal"`,
		`name="_action" value="size"`, `name="_kind.minutes" value="number"`, `name="minutes" value=""`,
		`class="tg-slot is-over" name="_row" value="t1"`, `class="tg-slot" name="_row" value="t2"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("resizable grid lacks %s", want)
		}
	}
	if strings.Count(body, "data-tg-resize") != 1 {
		t.Error("a block that is not resizable has a grip")
	}
	ro := renderDocBody(t, raw, true)
	if strings.Contains(ro, "tg-resize") {
		t.Error("a read-only grid draws a grip or the resize form")
	}
}

// Pick anywhere: a grid with select_action carries the hidden select form
// and the ghost's length text; read-only draws neither.
func TestPluginView_TimeGridSelectRender(t *testing.T) {
	raw := `{"document":{"version":1,"components":[{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],
	 "slots":[{"col":0,"at":90,"key":"t1","label":{"literal":"Book 08:30"}}],
	 "slot_action":{"action":"pick","label":{"literal":"Book"}},
	 "select_action":{"action":"sel","label":{"literal":"Drag over free time"}}}]}}`
	body := renderDocBody(t, raw, false)
	for _, want := range []string{
		`data-tg-select="%d min"`,
		`class="tg-select-form" hidden method="post" action="/plugin/cal"`,
		`name="_action" value="sel"`, `name="_kind.minutes" value="number"`,
		`aria-description="Drag over free time"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("select grid lacks %s", want)
		}
	}
	if ro := renderDocBody(t, raw, true); strings.Contains(ro, "tg-select") {
		t.Error("a read-only grid draws the select form")
	}
}

// ut-docs#8451: the compact action row, the More menu with its confirm
// step, the heading's dot/subtitle/chip, plain rows and the panel's round X.
func TestPluginView_ActionsMenuRender(t *testing.T) {
	raw := `{"document":{"version":1,"components":[{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],"side_panel":true,"close_action":{"action":"shut","label":{"literal":"Close"}}},
	 {"type":"heading","text":{"literal":"Mia"},"subtitle":{"literal":"Skin fade · 30 min"},"tone":3,"chip":{"literal":"Booked"}},
	 {"type":"list","plain":true,"items":[{"literal":"10:00–10:30"}]},
	 {"type":"actions","items":[{"action":"go","label":{"literal":"Check in"},"style":"primary","icon":"check"},{"action":"mv","label":{"literal":"Move"}}],
	  "menu":{"label":{"literal":"More"},"items":[{"action":"cx","label":{"literal":"Cancel"},"confirm":{"text":{"literal":"Cancel this?"},"ok":{"literal":"Cancel booking"}}}]}}]}}`
	body := renderDocBody(t, raw, false)
	for _, want := range []string{
		`class="pv-round-x" title="Close" aria-label="Close"`, `data-pv-close`, `name="_action" value="shut"`,
		`<span class="pv-dot tg-tone-3" aria-hidden="true">`, `<p class="pv-head-sub muted" dir="auto">Skin fade · 30 min</p>`, `<span class="pv-chip" dir="auto">Booked</span>`,
		`<ul class="pv-rows"><li><bdi>10:00–10:30</bdi></li></ul>`,
		`class="btn btn-touch pv-act primary"`, `class="btn btn-touch pv-act secondary"`,
		`<details class="pv-menu">`, `hx-confirm="Cancel this?" data-confirm-ok="Cancel booking"`, `role="menuitem"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("render lacks %s", want)
		}
	}
	ro := renderDocBody(t, raw, true)
	if strings.Contains(ro, "pv-actions") || strings.Contains(ro, "pv-round-x") {
		t.Error("read-only draws actions or the close")
	}
}

// Detail rows with icons, and the primary action's own line in a panel
// (the booking popover: the main step right under the info).
func TestPluginView_IconRowsAndPrimaryRender(t *testing.T) {
	raw := `{"document":{"version":1,"components":[
	 {"type":"list","plain":true,"items":[{"literal":"Wed 16 Dec, 10:00–10:30"},{"literal":"<b>Sam</b>"}],"icons":["clock","user"]},
	 {"type":"actions","items":[{"action":"go","label":{"literal":"Start service"},"style":"primary","icon":"clock"},{"action":"mv","label":{"literal":"Move"}}]}]}}`
	body := renderDocBody(t, raw, false)
	for _, want := range []string{
		`<ul class="pv-rows has-icons"><li><span class="pv-row-ico" aria-hidden="true"><svg`,
		`<bdi>&lt;b&gt;Sam&lt;/b&gt;</bdi>`,
		`<form class="is-primary" method="post"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("render lacks %s", want)
		}
	}
	if strings.Count(body, `class="is-primary"`) != 1 {
		t.Error("a secondary action is marked primary")
	}
}

// Booking tester round 2 (2026-12-17): a tap on a break, closed time, a
// column that cannot be booked or a static block said nothing. A shade or a
// column with a reason carries it for app.js to show on tap; a static block
// says its own label; read-only draws no reason.
func TestPluginView_TimeGridTapReasonsRender(t *testing.T) {
	raw := `{"document":{"version":1,"components":[{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,
	 "columns":[{"label":{"literal":"A"}},{"label":{"literal":"B"},"shaded":true,"reason":{"literal":"Does not do <Colour>"}}],
	 "shades":[{"col":0,"from":0,"to":60,"reason":{"literal":"Closed"}},{"col":0,"from":240,"to":300,"label":{"literal":"Break"},"reason":{"literal":"Break"}},{"col":0,"from":500,"to":520}],
	 "blocks":[{"col":0,"from":120,"to":150,"title":{"literal":"Tom"},"tone":1}],
	 "slots":[{"col":0,"at":90,"key":"t1","label":{"literal":"Book 08:30"}}],
	 "slot_action":{"action":"pick","label":{"literal":"Book"}}}]}}`
	body := renderDocBody(t, raw, false)
	for _, want := range []string{
		`class="tg-shade is-why" style="--f:0;--d:60" data-tg-reason="Closed"`,
		`class="tg-shade is-labelled is-why" style="--f:240;--d:60" data-tg-reason="Break"`,
		`class="tg-shade" style="--f:500;--d:20">`,
		`data-tg-reason="Does not do &lt;Colour&gt;"`,
		`role="note" aria-label="Tom" data-tg-reason="Tom"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("tap reasons lack %s", want)
		}
	}
	if ro := renderDocBody(t, raw, true); strings.Contains(ro, "data-tg-reason") {
		t.Error("a read-only grid carries tap reasons")
	}
}
