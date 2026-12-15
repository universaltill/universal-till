package pages

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7429 with the dark switch ON: the rendered Items rail.

var (
	moreDetailsRE = regexp.MustCompile(`(?s)<details class="items-more"[^>]*>.*?</details>`)
	railRowRE     = regexp.MustCompile(`(?s)<nav class="items-rail-list".*?</nav>`)
)

// railHrefs lists the row hrefs of the main list (before the fold-out) and
// inside the fold-out, from the first rail in body.
func railHrefs(body string) (main, more []string) {
	rail := railRowRE.FindString(body)
	hrefRE := regexp.MustCompile(`class="items-row[^"]*"\s+href="([^"]+)"`)
	inMore := moreDetailsRE.FindString(rail)
	for _, m := range hrefRE.FindAllStringSubmatch(strings.Replace(rail, inMore, "", 1), -1) {
		main = append(main, m[1])
	}
	for _, m := range hrefRE.FindAllStringSubmatch(inMore, -1) {
		more = append(more, m[1])
	}
	return
}

func eqStrs(a, b []string) bool { return strings.Join(a, ",") == strings.Join(b, ",") }

func TestItemsRail_SwitchOn_RetailShowsThreeAndMoreTwo(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	on := "1"
	for _, st := range []string{"retail", "market_stall"} {
		mux, _ := itemsDemotionTill(t, st, true, &on)
		body := getAs(mux, "/items", &mgrUser).Body.String()
		main, more := railHrefs(body)
		if want := []string{"/catalog", "/categories", "/inventory"}; !eqStrs(main, want) {
			t.Fatalf("%s main rows = %v, want %v", st, main, want)
		}
		if want := []string{"/modifiers", "/catalog/option-sets"}; !eqStrs(more, want) {
			t.Fatalf("%s fold-out rows = %v, want %v", st, more, want)
		}
		det := moreDetailsRE.FindString(body)
		if strings.Contains(strings.SplitN(det, ">", 2)[0], " open") {
			t.Fatalf("%s: fold-out is open on bare /items", st)
		}
		if !strings.Contains(det, "More item tools (2)") || !strings.Contains(det, `class="items-more-hint"`) {
			t.Fatalf("%s: summary/hint missing: %s", st, det)
		}
		if strings.Contains(det, `class="tag"`) {
			t.Fatalf("%s: no per-row tag inside the fold-out", st)
		}
	}
}

func TestItemsRail_SwitchOn_OtherTypesFiveRowsNoMore(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	on := "1"
	for _, c := range []struct {
		st     string
		ledger bool
	}{{"cafe", true}, {"hospitality", true}, {"service", true}, {"other", true}, {"", false}, {"retail", false}} {
		mux, _ := itemsDemotionTill(t, c.st, c.ledger, &on)
		body := getAs(mux, "/items", &mgrUser).Body.String()
		if strings.Contains(body, "items-more") {
			t.Errorf("type %q ledger %v: fold-out rendered", c.st, c.ledger)
		}
		if main, _ := railHrefs(body); len(main) != 5 {
			t.Errorf("type %q ledger %v: %d main rows, want 5", c.st, c.ledger, len(main))
		}
	}
}

func TestItemsRail_DeepLinkOpensMoreAndMarksCurrent(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	on := "1"
	mux, _ := itemsDemotionTill(t, "retail", true, &on)
	for _, p := range []string{"/modifiers", "/catalog/option-sets"} {
		body := itemsGet(mux, p, &mgrUser, true).Body.String()
		det := moreDetailsRE.FindString(body)
		if !strings.HasPrefix(det, `<details class="items-more" open>`) {
			t.Errorf("%s: fold-out not open: %.80s", p, det)
		}
		if !strings.Contains(det, `href="`+p+`"`) || !strings.Contains(det, `aria-current="page"`) {
			t.Errorf("%s: current row not marked inside the fold-out", p)
		}
	}
	body := itemsGet(mux, "/catalog", &mgrUser, true).Body.String()
	if det := moreDetailsRE.FindString(body); det == "" || strings.Contains(strings.SplitN(det, ">", 2)[0], " open") {
		t.Errorf("/catalog: fold-out must exist and be closed: %.80s", det)
	}
}

func TestItemsDemotion_RoutesNeverDisabledAndCashier403(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for _, sw := range []string{"0", "1"} {
		sw := sw
		for _, st := range []string{"retail", "market_stall", "cafe", "other"} {
			t.Setenv("UT_AUTH", "off")
			mux, d := itemsDemotionTill(t, st, true, &sw)
			for _, p := range []string{"/modifiers", "/catalog/option-sets"} {
				for _, frag := range []bool{false, true} {
					if rec := itemsGet(mux, p, &mgrUser, frag); rec.Code != http.StatusOK {
						t.Errorf("%s %s sw=%s frag=%v = %d, want 200", st, p, sw, frag, rec.Code)
					}
				}
			}
			t.Setenv("UT_AUTH", "on") // the permission gate only answers with auth on
			d.AuthSvc = auth.NewService(d.Db)
			for _, p := range []string{"/items", "/modifiers", "/catalog/option-sets"} {
				rec := itemsGet(mux, p, &cashUser, false)
				if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "items-more") {
					t.Errorf("cashier %s %s sw=%s = %d", st, p, sw, rec.Code)
				}
			}
		}
	}
}

func TestItemsRail_InUseKeepsRow(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	on := "1"
	mux, d := itemsDemotionTill(t, "retail", true, &on)
	name := "Size"
	vals := []data.OptionSetValueInput{{ID: "v-s", Value: "S"}}
	if _, err := data.NewOptionSetRepo(d.Db).SaveOptionSet(t.Context(), data.OptionSetSave{ID: "set-1", Create: true, Name: &name, Values: &vals}); err != nil {
		t.Fatal(err)
	}
	body := getAs(mux, "/items", &mgrUser).Body.String()
	main, more := railHrefs(body)
	if want := []string{"/catalog", "/categories", "/inventory", "/catalog/option-sets"}; !eqStrs(main, want) {
		t.Fatalf("main = %v, want %v", main, want)
	}
	if want := []string{"/modifiers"}; !eqStrs(more, want) {
		t.Fatalf("more = %v, want %v", more, want)
	}
	if !strings.Contains(body, "More item tools (1)") {
		t.Fatal("count should be 1")
	}
}

func TestShopTypePreview_ItemsRows(t *testing.T) {
	on := "1"
	preview := func(from, to string) string {
		mux, _, d := newFullAuthDeps(t)
		useRealShopTemplates(t, d)
		stChange(t, mux, from)
		stSet(t, d, itemsDemotionSwitch, on)
		rec := getAs(mux, "/api/settings/shop-type/preview?to="+to, &mgrUser)
		if rec.Code != http.StatusOK {
			t.Fatalf("preview %s->%s: %d", from, to, rec.Code)
		}
		return rec.Body.String()
	}
	hid := "Will move under More item tools on the Items page (still there, one tap away)"
	shown := "Will move back to the main list on the Items page"
	b := preview("cafe", "retail")
	if !strings.Contains(b, hid) || !strings.Contains(b, "<li>Modifiers</li>") || !strings.Contains(b, "<li>Option sets</li>") || strings.Contains(b, shown) {
		t.Errorf("cafe->retail: %s", b)
	}
	// UX notes 5: Items rows are listed in core order, Modifiers first, as
	// the rail shows them (not the diff's key order).
	if want := "<li>Modifiers</li><li>Option sets</li>"; !strings.Contains(b, want) {
		t.Errorf("cafe->retail: Items rows not in core order, want %q in: %s", want, b)
	}
	b = preview("retail", "cafe")
	if !strings.Contains(b, shown) || strings.Contains(b, hid) || !strings.Contains(b, "<li>Modifiers</li>") {
		t.Errorf("retail->cafe: %s", b)
	}
	if want := "<li>Modifiers</li><li>Option sets</li>"; !strings.Contains(b, want) {
		t.Errorf("retail->cafe: Items rows not in core order, want %q in: %s", want, b)
	}
	b = preview("retail", "market_stall")
	if strings.Contains(b, hid) || strings.Contains(b, shown) {
		t.Errorf("retail->market_stall must have no Items heading")
	}
}
