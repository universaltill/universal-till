package pluginview

import (
	"strings"
	"testing"
)

// The calendar components (ADR-0121 s7 addendum 2026-12-17): toolbar,
// time_grid and month_grid. Core lays blocks out from minute offsets; the
// plugin supplies only data, its own texts and action names.

const tgOK = `{"type":"time_grid","label":{"literal":"Calendar"},"minutes":600,"step_min":15,
 "columns":[{"label":{"literal":"Alex"}},{"label":{"literal":"Wed"},"badge":{"literal":"16"},"current":true,"shaded":true,"params":{"view":"day","date":"2031-12-16"},"notes":[{"literal":"Off at 17:00"}]}],
 "marks":[{"at":0,"label":{"literal":"07:00"}},{"at":60,"label":{"literal":"08:00"}},{"at":540,"label":{"literal":"16:00"}}],
 "shades":[{"from":0,"to":60},{"col":1,"from":360,"to":420,"label":{"literal":"Break"}}],
 "blocks":[{"col":0,"from":180,"to":225,"title":{"literal":"Tom"},"subtitle":{"literal":"Haircut"},"time":{"literal":"10:00–10:45"},"tone":1,"key":"b1"},
           {"col":0,"from":210,"to":330,"title":{"literal":"Ravi"},"tone":2,"key":"b2","light_spans":[{"from":240,"to":270}]},
           {"col":1,"from":0,"to":15,"title":{"literal":"<b>x</b>"},"tone":8,"muted":true}],
 "block_action":{"action":"open","label":{"literal":"Open"}},
 "slots":[{"col":0,"at":345,"key":"t1","label":{"literal":"Book 12:45 with Alex"}}],
 "slot_action":{"action":"pick","label":{"literal":"Book"}},
 "now":{"at":530,"label":{"literal":"15:50"},"col":1},
 "all_day":{"literal":"all-day"},"scroll_to":120,"side_panel":true}`

const tbOK = `{"type":"toolbar","title":{"literal":"December"},"subtitle":{"literal":"2026"},"groups":[
 {"kind":"buttons","place":"top_start","label":{"literal":"Add"},"items":[{"label":{"literal":"New booking"},"icon":"add","action":"new"}]},
 {"kind":"segmented","place":"top_center","label":{"literal":"View"},"items":[{"label":{"literal":"Day"},"params":{"view":"day"}},{"label":{"literal":"Week"},"current":true,"params":{"view":"week"}}]},
 {"kind":"buttons","label":{"literal":"Move"},"items":[{"label":{"literal":"Previous"},"icon":"prev","params":{"date":"2026-12-09"}},{"label":{"literal":"Today"},"params":{"date":"2031-12-16"}}]},
 {"kind":"chips","label":{"literal":"Staff"},"items":[{"label":{"literal":"All"},"params":{"staff":"all"}},{"label":{"literal":"Alex"},"badge":{"literal":"AL"},"tone":1,"current":true,"params":{"staff":"s1"}}]}]}`

func mgOK() string {
	days := make([]string, 35)
	for i := range days {
		days[i] = `{"label":{"literal":"` + itoa(i+1) + `"}}`
	}
	days[15] = `{"label":{"literal":"16"},"current":true,"params":{"view":"day","date":"2031-12-16"},"lines":[{"text":{"literal":"10:00 Tom"},"tone":1}],"more":{"literal":"+2 more"}}`
	days[0] = `{"label":{"literal":"30"},"outside":true,"shaded":true}`
	wd := strings.TrimSuffix(strings.Repeat(`{"literal":"D"},`, 7), ",")
	return `{"type":"month_grid","label":{"literal":"December 2026"},"weekdays":[` + wd + `],"days":[` + strings.Join(days, ",") + `]}`
}

func TestDecode_CalendarComponents_Valid(t *testing.T) {
	d, err := DecodeViewAnswer([]byte(doc(tbOK+","+tgOK+","+mgOK())), testCtx)
	if err != nil {
		t.Fatalf("valid calendar document refused: %v", err)
	}
	if len(d.Components) != 3 || d.Components[1].TimeGrid == nil || d.Components[0].Toolbar == nil || d.Components[2].MonthGrid == nil {
		t.Fatalf("components not decoded: %+v", d.Components)
	}
}

func TestDecode_TimeGrid_Refusals(t *testing.T) {
	grid := func(fields string) string {
		return `{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}]` + fields + `}`
	}
	act := `,"block_action":{"action":"open","label":{"literal":"Open"}},"slot_action":{"action":"pick","label":{"literal":"Book"}}`
	block := func(b string) string { return grid(`,"blocks":[` + b + `]` + act) }
	slot := func(s string) string { return grid(`,"slots":[` + s + `]` + act) }
	cases := []struct{ name, raw, want string }{
		{"no columns", `{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[]}`, "columns"},
		{"minutes too small", strings.Replace(grid(""), `"minutes":600`, `"minutes":10`, 1), "minutes"},
		{"minutes over a 26h day", strings.Replace(grid(""), `"minutes":600`, `"minutes":1561`, 1), "minutes"},
		{"step 0", strings.Replace(grid(""), `"step_min":15`, `"step_min":0`, 1), "step_min"},
		{"block ends before it starts", block(`{"col":0,"from":60,"to":60,"title":{"literal":"x"},"tone":1}`), "from"},
		{"block past the axis", block(`{"col":0,"from":580,"to":601,"title":{"literal":"x"},"tone":1}`), "to"},
		{"block negative", block(`{"col":0,"from":-5,"to":10,"title":{"literal":"x"},"tone":1}`), "from"},
		{"block bad column", block(`{"col":1,"from":0,"to":10,"title":{"literal":"x"},"tone":1}`), "col"},
		{"block tone 9", block(`{"col":0,"from":0,"to":10,"title":{"literal":"x"},"tone":9}`), "tone"},
		{"block bad key", block(`{"col":0,"from":0,"to":10,"title":{"literal":"x"},"tone":1,"key":"a b"}`), "key"},
		{"block key with no block_action", grid(`,"blocks":[{"col":0,"from":0,"to":10,"title":{"literal":"x"},"tone":1,"key":"k"}]`), "block_action"},
		{"block foreign key text", block(`{"col":0,"from":0,"to":10,"title":{"key":"nav.home"},"tone":1}`), "own locale bundle"},
		{"block html field", block(`{"col":0,"from":0,"to":10,"title":{"literal":"x"},"tone":1,"html":"<b>"}`), "unknown field"},
		{"light span outside its block", block(`{"col":0,"from":0,"to":60,"title":{"literal":"x"},"tone":1,"light_spans":[{"from":30,"to":70}]}`), "light_spans"},
		{"slot off the step", slot(`{"col":0,"at":20,"key":"t","label":{"literal":"x"}}`), "step"},
		{"slot past the end", slot(`{"col":0,"at":600,"key":"t","label":{"literal":"x"}}`), "at"},
		{"slot bad column", slot(`{"col":3,"at":15,"key":"t","label":{"literal":"x"}}`), "col"},
		{"slot no key", slot(`{"col":0,"at":15,"label":{"literal":"x"}}`), "key"},
		{"slot with no slot_action", grid(`,"slots":[{"col":0,"at":15,"key":"t","label":{"literal":"x"}}]`), "slot_action"},
		{"two slots, one start", slot(`{"col":0,"at":15,"key":"t","label":{"literal":"x"}},{"col":0,"at":15,"key":"u","label":{"literal":"y"}}`), "twice"},
		{"mark off the axis", grid(`,"marks":[{"at":601,"label":{"literal":"x"}}]`), "mark"},
		{"shade backwards", grid(`,"shades":[{"from":60,"to":30}]`), "shade"},
		{"now off the axis", grid(`,"now":{"at":700,"label":{"literal":"x"}}`), "now"},
		{"column params reserved key", strings.Replace(grid(""), `"columns":[{"label":{"literal":"A"}}]`, `"columns":[{"label":{"literal":"A"},"params":{"_job":"x"}}]`, 1), "param"},
		{"column params control char", strings.Replace(grid(""), `"columns":[{"label":{"literal":"A"}}]`, `"columns":[{"label":{"literal":"A"},"params":{"d":"a\nb"}}]`, 1), "param"},
		{"too many notes", strings.Replace(grid(""), `"columns":[{"label":{"literal":"A"}}]`, `"columns":[{"label":{"literal":"A"},"notes":[{"literal":"1"},{"literal":"2"},{"literal":"3"},{"literal":"4"}]}]`, 1), "notes"},
		{"two grids", grid("") + "," + grid(""), "one time_grid"},
	}
	for _, tc := range cases {
		_, err := DecodeViewAnswer([]byte(doc(tc.raw)), testCtx)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}

func TestDecode_ToolbarMonth_Refusals(t *testing.T) {
	item := func(it string) string {
		return `{"type":"toolbar","title":{"literal":"T"},"groups":[{"kind":"buttons","label":{"literal":"G"},"items":[` + it + `]}]}`
	}
	cases := []struct{ name, raw, want string }{
		{"item with both action and params", item(`{"label":{"literal":"x"},"action":"a","params":{"v":"1"}}`), "exactly one"},
		{"item with neither", item(`{"label":{"literal":"x"}}`), "exactly one"},
		{"bad icon", item(`{"label":{"literal":"x"},"icon":"skull","action":"a"}`), "icon"},
		{"bad group kind", `{"type":"toolbar","title":{"literal":"T"},"groups":[{"kind":"menu","label":{"literal":"G"},"items":[]}]}`, "kind"},
		{"bad place", `{"type":"toolbar","title":{"literal":"T"},"groups":[{"kind":"chips","place":"left","label":{"literal":"G"},"items":[]}]}`, "place"},
		{"param value too long", item(`{"label":{"literal":"x"},"params":{"v":"` + strings.Repeat("a", 129) + `"}}`), "param"},
		{"badge too long", item(`{"label":{"literal":"x"},"badge":{"literal":"ABCDEFGHIJ"},"action":"a"}`), "badge"},
		{"month 30 days", `{"type":"month_grid","label":{"literal":"M"},"weekdays":[{"literal":"a"},{"literal":"a"},{"literal":"a"},{"literal":"a"},{"literal":"a"},{"literal":"a"},{"literal":"a"}],"days":[` + strings.TrimSuffix(strings.Repeat(`{"label":{"literal":"1"}},`, 30), ",") + `]}`, "days"},
		{"month 6 weekdays", strings.Replace(mgOK(), `"weekdays":[{"literal":"D"},`, `"weekdays":[`, 1), "weekdays"},
	}
	for _, tc := range cases {
		_, err := DecodeViewAnswer([]byte(doc(tc.raw)), testCtx)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}

func TestDecode_CalendarComponents_NotInSeam(t *testing.T) {
	c := testCtx
	c.Seam = SeamSellOverlay
	for _, comp := range []string{tgOK, tbOK, mgOK()} {
		if _, err := DecodeViewAnswer([]byte(doc(comp)), c); err == nil {
			t.Errorf("a seam accepted %.40s", comp)
		}
	}
}

// layoutLanes: overlapping blocks in one column sit side by side; a cluster
// of transitively overlapping blocks shares one lane count; a block that
// overlaps nothing gets the whole column.
func TestLayoutLanes(t *testing.T) {
	type b struct{ from, to int }
	cases := []struct {
		name  string
		in    []b
		lane  []int
		lanes []int
	}{
		{"alone", []b{{0, 60}}, []int{0}, []int{1}},
		{"back to back do not overlap", []b{{0, 60}, {60, 120}}, []int{0, 0}, []int{1, 1}},
		{"two overlap, third free", []b{{0, 60}, {30, 90}, {90, 120}}, []int{0, 1, 0}, []int{2, 2, 1}},
		{"chain shares a count, lane reused", []b{{0, 60}, {30, 90}, {60, 120}}, []int{0, 1, 0}, []int{2, 2, 2}},
		{"three at once", []b{{0, 60}, {0, 60}, {10, 20}}, []int{0, 1, 2}, []int{3, 3, 3}},
		{"input order does not matter", []b{{90, 120}, {30, 90}, {0, 60}}, []int{0, 1, 0}, []int{1, 2, 2}},
	}
	for _, tc := range cases {
		spans := make([][2]int, len(tc.in))
		for i, x := range tc.in {
			spans[i] = [2]int{x.from, x.to}
		}
		lane, lanes := layoutLanes(spans)
		for i := range tc.in {
			if lane[i] != tc.lane[i] || lanes[i] != tc.lanes[i] {
				t.Errorf("%s: block %d lane %d/%d, want %d/%d", tc.name, i, lane[i], lanes[i], tc.lane[i], tc.lanes[i])
			}
		}
	}
}

func TestPrepare_TimeGrid_Layout(t *testing.T) {
	v := prepared(t, tbOK+","+tgOK+",{\"type\":\"text\",\"text\":{\"literal\":\"Detail\"}}", "en")
	g := v.Components[1].TimeGrid
	if g == nil {
		t.Fatal("no time grid prepared")
	}
	if g.Minutes != 600 || g.Step != 15 || len(g.Columns) != 2 || !g.SidePanel || g.ScrollTo != 120 || g.AllDay != "all-day" {
		t.Fatalf("grid = %+v", g)
	}
	a := g.Columns[0]
	if len(a.Blocks) != 2 {
		t.Fatalf("column 0 blocks = %d", len(a.Blocks))
	}
	tom, ravi := a.Blocks[0], a.Blocks[1]
	// 10:00-10:45 on a 07:00 axis: from 180, 45 minutes; overlaps Ravi.
	if tom.From != 180 || tom.Dur != 45 || tom.Lane != 0 || tom.Lanes != 2 || tom.Size != "mid" {
		t.Errorf("tom = %+v", tom)
	}
	if ravi.From != 210 || ravi.Dur != 120 || ravi.Lane != 1 || ravi.Lanes != 2 || ravi.Size != "" {
		t.Errorf("ravi = %+v", ravi)
	}
	if len(ravi.Light) != 1 || ravi.Light[0].From != 30 || ravi.Light[0].Dur != 30 {
		t.Errorf("ravi light span (relative to the block) = %+v", ravi.Light)
	}
	if tom.Aria != "Tom, Haircut, 10:00–10:45" || tom.Key != "b1" {
		t.Errorf("tom aria/key = %q / %q", tom.Aria, tom.Key)
	}
	if x := g.Columns[1].Blocks[0]; x.Size != "short" || !x.Muted || x.Title != "<b>x</b>" || x.Key != "" {
		t.Errorf("short block = %+v", x)
	}
	// A shade without col is on every column; one with col only on its own.
	if len(a.Shades) != 1 || len(g.Columns[1].Shades) != 2 || g.Columns[1].Shades[1].Label != "Break" {
		t.Errorf("shades = %+v / %+v", a.Shades, g.Columns[1].Shades)
	}
	if len(a.Slots) != 1 || a.Slots[0].At != 345 || a.Slots[0].Dur != 15 || a.Slots[0].Label != "Book 12:45 with Alex" {
		t.Errorf("slots = %+v", a.Slots)
	}
	// The now line: red in its own column, a hairline elsewhere; the hour
	// label it would cover (16:00, 10 minutes away) is left out.
	if g.Now == nil || g.Now.At != 530 || !g.Columns[1].NowHere || g.Columns[0].NowHere {
		t.Errorf("now = %+v here0=%v here1=%v", g.Now, g.Columns[0].NowHere, g.Columns[1].NowHere)
	}
	for _, m := range g.Marks {
		if m.Label == "16:00" {
			t.Error("the hour label under the now pill is still drawn")
		}
	}
	if len(g.Lines) != 3 {
		t.Errorf("every mark keeps its line: %v", g.Lines)
	}
	if c := g.Columns[1]; !c.Current || !c.Shaded || c.Badge != "16" || len(c.Notes) != 1 {
		t.Errorf("column 1 = %+v", c)
	}
}

// A clock-change day is just a longer or shorter axis: the plugin gives
// elapsed minutes and its own labels (01:00 twice on a fall-back day).
func TestPrepare_TimeGrid_DSTAxis(t *testing.T) {
	g := `{"type":"time_grid","label":{"literal":"C"},"minutes":1500,"step_min":30,"columns":[{"label":{"literal":"Sun"}}],
	 "marks":[{"at":60,"label":{"literal":"01:00 BST"}},{"at":120,"label":{"literal":"01:00 GMT"}},{"at":180,"label":{"literal":"02:00"}}],
	 "blocks":[{"col":0,"from":90,"to":150,"title":{"literal":"x"},"tone":1}]}`
	v := prepared(t, g, "en")
	tg := v.Components[0].TimeGrid
	if tg.Minutes != 1500 || len(tg.Marks) != 3 || tg.Marks[1].Label != "01:00 GMT" {
		t.Fatalf("axis = %+v", tg.Marks)
	}
	if b := tg.Columns[0].Blocks[0]; b.From != 90 || b.Dur != 60 {
		t.Errorf("block across the repeated hour = %+v", b)
	}
}

func TestLinkPaging_CalendarLinks(t *testing.T) {
	v := prepared(t, tbOK+","+tgOK+","+mgOK(), "en")
	v.LinkPaging("/plugin/demo", map[string]string{"page": "3"})
	tb := v.Components[0].Toolbar
	week := tb.TopCenter[0].Items[1]
	if week.Href != "/plugin/demo?view=week" || !week.Current {
		t.Errorf("segmented link = %q (current %v)", week.Href, week.Current)
	}
	if add := tb.TopStart[0].Items[0]; add.Href != "" || add.Action != "new" || add.Icon != "add" {
		t.Errorf("action item = %+v", add)
	}
	if len(tb.TitleEnd) != 1 || len(tb.Below) != 1 || tb.Below[0].Kind != "chips" {
		t.Errorf("default places: title_end %d, below %d", len(tb.TitleEnd), len(tb.Below))
	}
	if col := v.Components[1].TimeGrid.Columns[1]; col.Href != "/plugin/demo?date=2031-12-16&view=day" {
		t.Errorf("column link = %q", col.Href)
	}
	if d := v.Components[2].MonthGrid.Days[15]; d.Href != "/plugin/demo?date=2031-12-16&view=day" || !d.Current || len(d.Lines) != 1 || d.More != "+2 more" {
		t.Errorf("month day = %+v", d)
	}
}
