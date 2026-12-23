package pages

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7047 (ADR-0136 D9.8): the refund screen warns about an earlier
// refund of the sale that was sent (captured / warned refund_no_return) or is
// unconfirmed (warned, any other reason). Asked/unknown keep the 7692 prefill notice.

var pageBanner = regexp.MustCompile(`data-testid="(refund-open-(?:sent|unconfirmed))"`)

func bannerOf(page string) string {
	if m := pageBanner.FindStringSubmatch(page); m != nil {
		return m[1]
	}
	return ""
}

func TestRefundOpenBanner_StateMapping_7047(t *testing.T) {
	leg := func(state, reason string) data.LegEntry { return data.LegEntry{State: state, Reason: reason} }
	for _, c := range []struct {
		name string
		open []data.LegEntry
		want string
	}{
		{"captured", []data.LegEntry{leg(data.LegCaptured, "")}, "sent"},
		{"warned no return", []data.LegEntry{leg(data.LegWarned, data.LegReasonRefundNoReturn)}, "sent"},
		{"warned restart", []data.LegEntry{leg(data.LegWarned, data.LegReasonRestart)}, "unconfirmed"},
		{"warned empty reason", []data.LegEntry{leg(data.LegWarned, "")}, "unconfirmed"},
		{"asked", []data.LegEntry{leg(data.LegAsked, "")}, ""},
		{"unknown", []data.LegEntry{leg(data.LegUnknown, "")}, ""},
		{"nil", nil, ""},
		{"empty", []data.LegEntry{}, ""},
		{"asked then warned", []data.LegEntry{leg(data.LegAsked, ""), leg(data.LegWarned, data.LegReasonRestart)}, "unconfirmed"},
		{"captured then warned", []data.LegEntry{leg(data.LegCaptured, ""), leg(data.LegWarned, data.LegReasonRestart)}, "sent"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := refundOpenBanner(c.open); got != c.want {
				t.Fatalf("refundOpenBanner = %q, want %q", got, c.want)
			}
		})
	}
}

// moveOpenLeg walks the open refund leg of sale nth through the given states.
func moveOpenLeg(t *testing.T, rig *refCardRig, nth int, steps ...[2]string) {
	t.Helper()
	repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
	open, err := repo.OpenRefundLegs(context.Background(), rig.saleID(t, nth))
	if err != nil || len(open) != 1 {
		t.Fatalf("open legs = %+v, %v", open, err)
	}
	next := open[0]
	for _, s := range steps {
		next.State, next.Reason = s[0], s[1]
		if err := repo.Append(context.Background(), next); err != nil {
			t.Fatalf("append %s: %v", s[0], err)
		}
	}
}

func TestRefundPage_OpenLegBanner_7047(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps [][2]string
		want  string
		text  string
		title string
	}{
		{"captured", [][2]string{{data.LegAsked, ""}, {data.LegCaptured, ""}}, "refund-open-sent", "refund.notice.open_refund_sent", "refund.notice.open_refund_sent_title"},
		{"warned no return", [][2]string{{data.LegAsked, ""}, {data.LegCaptured, ""}, {data.LegWarned, data.LegReasonRefundNoReturn}}, "refund-open-sent", "refund.notice.open_refund_sent", "refund.notice.open_refund_sent_title"},
		{"warned restart", [][2]string{{data.LegWarned, data.LegReasonRestart}}, "refund-open-unconfirmed", "refund.notice.open_refund_unconfirmed", "refund.notice.open_refund_unconfirmed_title"},
		{"asked", [][2]string{{data.LegAsked, ""}}, "", "", ""},
		{"unknown", nil, "", "", ""},
		{"resolved", [][2]string{{data.LegWarned, data.LegReasonRestart}, {data.LegResolved, ""}}, "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig, receipt, _ := openTwoLine(t, "")
			moveOpenLeg(t, rig, 1, c.steps...)
			page := getRefundPage(t, rig, receipt)
			if got := bannerOf(page); got != c.want {
				t.Fatalf("banner = %q, want %q", got, c.want)
			}
			if c.want == "" {
				return
			}
			unescaped := html.UnescapeString(page)
			for _, k := range []string{c.text, c.title} {
				if !strings.Contains(unescaped, enText(t, k)) {
					t.Fatalf("page lacks %s text", k)
				}
			}
			if id, _ := noticeOf(page); id != "" {
				t.Fatalf("prefill notice %q next to the banner", id)
			}
			if f := formFromPage(t, page, receipt); f.Get("refund_attempt_id") != "att-A" {
				t.Fatalf("attempt id = %q, want att-A kept", f.Get("refund_attempt_id"))
			}
		})
	}
}

func TestRefundPage_OpenLegBannerAbsent_NoLegAndOtherSale_7047(t *testing.T) {
	rig, receipt, _ := prefillRig(t)
	if got := bannerOf(getRefundPage(t, rig, receipt)); got != "" {
		t.Fatalf("banner %q with no refund leg", got)
	}
	// A captured leg of a sale whose id merely starts like this one (S1 vs S10).
	repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
	key := data.RefundLegKey(rig.saleID(t, 1)+"0", "demopay", "att-other")
	for _, s := range []string{data.LegAsked, data.LegCaptured} {
		if err := repo.Append(context.Background(), data.LegEntry{RequestID: key, State: s, MethodID: "demopay", AmountMinor: 120, Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := bannerOf(getRefundPage(t, rig, receipt)); got != "" {
		t.Fatalf("banner %q for another sale's leg", got)
	}
}

func TestRefundPage_OpenLegBannerNoModal_7047(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	moveOpenLeg(t, rig, 1, [2]string{data.LegAsked, ""}, [2]string{data.LegCaptured, ""})
	page := getRefundPage(t, rig, receipt)
	m := regexp.MustCompile(`(?s)<div[^>]*data-testid="refund-open-sent"[^>]*>`).FindString(page)
	if !strings.Contains(m, `role="status"`) || !strings.Contains(m, "data-persist") {
		t.Fatalf("banner tag = %q, want role=status and data-persist", m)
	}
	// The shared shell carries its own dialogs; only what this card adds is checked.
	i := strings.Index(page, `data-testid="refund-open-sent"`)
	block := page[i : i+strings.Index(page[i:], `<div class="card"`)]
	for _, bad := range []string{"<dialog", "showModal", "confirm(", "hx-confirm", "<button", "<script"} {
		if strings.Contains(block, bad) {
			t.Fatalf("banner contains %q", bad)
		}
	}
	if btn := regexp.MustCompile(`<button[^>]*id="refund-submit"[^>]*>`).FindString(page); btn == "" || strings.Contains(btn, "disabled") {
		t.Fatalf("submit button = %q, want present and enabled", btn)
	}
}

func TestRefundPage_OpenLegBannerCashierAndManager_7047(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	moveOpenLeg(t, rig, 1, [2]string{data.LegAsked, ""}, [2]string{data.LegCaptured, ""})
	for _, u := range []auth.User{{ID: "cashier1", Role: "cashier"}, {ID: "mgr1", Role: "manager"}} {
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/refund/"+receipt, nil), u)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, req)
		page := rec.Body.String()
		if rec.Code != http.StatusOK || bannerOf(page) != "refund-open-sent" {
			t.Fatalf("%s: code %d banner %q", u.Role, rec.Code, bannerOf(page))
		}
		if id := pageAttemptID(t, page); id != "att-A" {
			t.Fatalf("%s: attempt id %q", u.Role, id)
		}
	}
}

func TestRefundPage_OpenLegReadFails_NoBanner_7047(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	moveOpenLeg(t, rig, 1, [2]string{data.LegAsked, ""}, [2]string{data.LegCaptured, ""})
	rig.exec(t, `ALTER TABLE payment_leg_journal RENAME TO payment_leg_journal_gone`)
	if got := bannerOf(getRefundPage(t, rig, receipt)); got != "" {
		t.Fatalf("banner %q with an unreadable journal", got)
	}
}

// ux.md point 3: the 409 for a different refund must not tell the cashier to
// repeat the refund when the open leg was already sent / is unconfirmed.
func TestRefund_OtherRefundWhileSentOrWarned_409Text_7047(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps [][2]string
		key   string
	}{
		{"unknown", nil, "refund.error.other_refund_open"},
		{"captured", [][2]string{{data.LegAsked, ""}, {data.LegCaptured, ""}}, "refund.error.other_refund_sent"},
		{"warned no return", [][2]string{{data.LegAsked, ""}, {data.LegCaptured, ""}, {data.LegWarned, data.LegReasonRefundNoReturn}}, "refund.error.other_refund_sent"},
		{"warned restart", [][2]string{{data.LegWarned, data.LegReasonRestart}}, "refund.error.other_refund_unconfirmed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig, receipt, ids, _ := openRig(t)
			moveOpenLeg(t, rig, 1, c.steps...)
			rows := rig.journalRows(t)
			rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay")
			if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, c.key)) {
				t.Fatalf("refund = %d %s, want 409 %s", rec.Code, rec.Body.String(), c.key)
			}
			rig.dp.WaitForAsyncWork()
			if n := len(rig.refunds()); n != 1 {
				t.Fatalf("provider hook calls = %d, want 1 (not asked again)", n)
			}
			if n := rig.journalRows(t); n != rows {
				t.Fatalf("journal rows = %d, want %d", n, rows)
			}
		})
	}
}

// appendSecondOpenLeg appends a second open refund leg (a legacy pre-7104 row) to
// sale nth, walking it through the given states.
func appendSecondOpenLeg(t *testing.T, rig *refCardRig, nth int, id string, states ...[2]string) {
	t.Helper()
	repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
	key := data.RefundLegKey(rig.saleID(t, nth), "demopay", id)
	for _, s := range states {
		if err := repo.Append(context.Background(), data.LegEntry{RequestID: key, State: s[0], Reason: s[1], MethodID: "demopay", AmountMinor: 120, Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
	}
}

// ut-docs#7047 review L1: with mixed open legs the banner and the 409 name the
// same (most severe) leg, and the prefill notice is not shown next to a banner.
func TestRefund_MixedOpenLegs_BannerAnd409Agree_7047(t *testing.T) {
	// unknown A (att-A, from openRig) + captured B.
	rig, receipt, ids, _ := openRig(t)
	appendSecondOpenLeg(t, rig, 1, "att-legacy", [2]string{data.LegAsked, ""}, [2]string{data.LegCaptured, ""})
	page := getRefundPage(t, rig, receipt)
	if got := bannerOf(page); got != "refund-open-sent" {
		t.Fatalf("banner = %q, want refund-open-sent", got)
	}
	if id, _ := noticeOf(page); id != "" {
		t.Fatalf("prefill notice %q next to the banner", id)
	}
	rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay")
	if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "refund.error.other_refund_sent")) {
		t.Fatalf("refund = %d %s, want 409 other_refund_sent", rec.Code, rec.Body.String())
	}
}

// ut-docs#7047 review L2: a leg that is only captured is not on Payments
// needing attention yet, so the "sent" texts must not say it is.
func TestRefund_SentTextDoesNotPromiseListing_7047(t *testing.T) {
	for _, k := range []string{"refund.notice.open_refund_sent", "refund.error.other_refund_sent"} {
		txt := enText(t, k)
		if !strings.Contains(txt, "payment provider") || strings.Contains(txt, "check it: Settings") {
			t.Fatalf("%s = %q: want a provider check and no unconditional listing claim", k, txt)
		}
	}
}
