package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7738: the Shop details status line says what the cloud answered,
// bound to the digest of the block it answered.

const since7738 = "2029-12-01T10:00:00Z" // fixed-date:ok far future

// answered7738 is the stored settings of a shop sharing one field whose last
// answered POST left the given cloud state.
func answered7738(state, at string) map[string]string {
	all := map[string]string{
		shopdetails.KeySharing:           shopdetails.SharingOn,
		shopdetails.KeyNoticeVersion:     shopdetails.NoticeVersion,
		shopdetails.SettingKey("street"): "Market Street",
	}
	block, _ := shopdetails.Report(func(k string) string { return all[k] })
	all[shopdetails.KeyCloudReport] = shopdetails.Digest(block)
	if state != "" {
		all[shopdetails.KeyCloudState] = state
	}
	if at != "" {
		all[shopdetails.KeyCloudAt] = at
	}
	return all
}

func TestShopDetailsCardStatusFromCloudAnswer(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	r := httptest.NewRequest(http.MethodGet, "/settings", nil)
	const p = "settings.shop_details."
	stale := answered7738(shopdetails.CloudStored, since7738)
	stale[shopdetails.SettingKey("street")] = "Other Street"
	stopped := answered7738(shopdetails.CloudStored, since7738)
	stopped[enroll.KeyStopped] = "true"
	withdrawing := map[string]string{shopdetails.KeySharing: shopdetails.SharingOff, shopdetails.KeyWithdrawPending: "true"}
	off := map[string]string{shopdetails.KeySharing: shopdetails.SharingOff, shopdetails.KeyCloudState: shopdetails.CloudStored}
	never := map[string]string{}
	emptyOn := map[string]string{shopdetails.KeySharing: shopdetails.SharingOn}

	cases := []struct {
		name       string
		all        map[string]string
		status, at string
		stopped    bool
	}{
		{"S1 stored", answered7738(shopdetails.CloudStored, since7738), p + "status_shared", since7738, false},
		{"S2 not collected", answered7738(shopdetails.CloudNotCollected, ""), p + "status_not_collected", "", false},
		{"S2b held older", answered7738(shopdetails.CloudHeldOlder, since7738), p + "status_held_older", since7738, false},
		{"S3 withdrawing", withdrawing, p + "status_withdrawing", "", false},
		{"S4 off", off, p + "status_off", "", false},
		{"S5 waiting", answered7738(shopdetails.CloudWaiting, ""), p + "status_pending", "", false},
		{"S5 digest mismatch", stale, p + "status_pending", "", false},
		{"S6 unconfirmed", answered7738(shopdetails.CloudUnconfirmed, since7738), p + "status_sent", since7738, false},
		{"S7 never decided", never, p + "status_off", "", false},
		{"S7 on but empty", emptyOn, p + "status_off", "", false},
		{"S8 stopped keeps last known", stopped, p + "status_shared", since7738, true},
		{"upgrade: no answer keys", answered7738("", ""), p + "status_pending", "", false},
		{"stored with bad date", answered7738(shopdetails.CloudStored, "yesterday"), p + "status_pending", "", false},
		{"stored with no date", answered7738(shopdetails.CloudStored, ""), p + "status_pending", "", false},
		{"sent with bad date", answered7738(shopdetails.CloudUnconfirmed, "x"), p + "status_pending", "", false},
		{"withdrawn state on a re-ticked shop", answered7738(shopdetails.CloudWithdrawn, ""), p + "status_pending", "", false},
		{"unknown state", answered7738("weird", ""), p + "status_pending", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := shopDetailsCardView(r, d, c.all)
			if v["status"] != c.status {
				t.Fatalf("status = %v, want %s", v["status"], c.status)
			}
			if got, _ := v["statusAt"].(string); got != c.at {
				t.Fatalf("statusAt = %q, want %q", got, c.at)
			}
			if v["stopped"] != c.stopped {
				t.Fatalf("stopped = %v", v["stopped"])
			}
		})
	}
}

// The only statuses paired with a date are the ones whose English has one %s.
func TestShopDetailsCardDatedStatusesTakeOnePlaceholder(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	r := httptest.NewRequest(http.MethodGet, "/settings", nil)
	for _, st := range []string{shopdetails.CloudStored, shopdetails.CloudHeldOlder, shopdetails.CloudUnconfirmed} {
		v := shopDetailsCardView(r, d, answered7738(st, since7738))
		key := v["status"].(string)
		if v["statusAt"] == "" || strings.Count(enLocale7738(t, key), "%s") != 1 {
			t.Errorf("%s: dated status %s needs exactly one %%s", st, key)
		}
	}
}

func TestShopDetailsCardEditAfterStoredIsPending(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	ctx := t.Context()
	if err := d.Settings.SetMany(ctx, answered7738(shopdetails.CloudStored, since7738)); err != nil {
		t.Fatal(err)
	}
	if got := statusAttr7738(t, mux); got != "settings.shop_details.status_shared" {
		t.Fatalf("before edit: %s", got)
	}
	// a field edit through the real save path
	f := shopDetailsForm(url.Values{"details_street": {"New Street"}, "share_details": {"on"}})
	req := httptest.NewRequest(http.MethodPost, "/api/settings/shop-details", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = auth.WithUser(req, mgrUser)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code >= 300 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	if got := statusAttr7738(t, mux); got != "settings.shop_details.status_pending" {
		t.Fatalf("after edit: %s", got)
	}
	if setting7720(t, d, shopdetails.KeyCloudState) != "" || setting7720(t, d, shopdetails.KeyCloudReport) != "" || setting7720(t, d, shopdetails.KeyCloudAt) != "" {
		t.Fatal("a save that writes the sharing decision must clear the cloud answer")
	}
}

func TestShopDetailsSettingsWriterClearsCloudAnswer(t *testing.T) {
	kv := shopDetailsSettings(shopdetails.Details{Street: "A"}, shopdetails.SharingOn, time.Now())
	for _, k := range []string{shopdetails.KeyCloudState, shopdetails.KeyCloudAt, shopdetails.KeyCloudReport} {
		v, ok := kv[k]
		if !ok || v != "" {
			t.Errorf("%s = %q (present %v), want written as empty", k, v, ok)
		}
	}
}

func TestShopDetailsCardRendersStatusLine(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	cases := []struct {
		state, at, status string
		dated, noShared   bool
	}{
		{shopdetails.CloudStored, since7738, "status_shared", true, false},
		{shopdetails.CloudHeldOlder, since7738, "status_held_older", true, true},
		{shopdetails.CloudUnconfirmed, since7738, "status_sent", true, true},
		{shopdetails.CloudNotCollected, "", "status_not_collected", false, true},
		{shopdetails.CloudWaiting, "", "status_pending", false, true},
	}
	for _, c := range cases {
		if err := d.Settings.SetMany(t.Context(), answered7738(c.state, c.at)); err != nil {
			t.Fatal(err)
		}
		line, status := statusLine7738(t, mux)
		if status != "settings.shop_details."+c.status {
			t.Errorf("%s: data-status %q", c.state, status)
		}
		for _, bad := range []string{"%s", "%!", "T10:00:00Z", "{{"} {
			if strings.Contains(line, bad) {
				t.Errorf("%s: line %q contains %q", c.state, line, bad)
			}
		}
		if c.dated && !strings.Contains(line, "2029") { // fixed-date:ok far future
			t.Errorf("%s: line %q lacks the formatted date", c.state, line)
		}
		if !c.dated && strings.Contains(line, "2029") { // fixed-date:ok far future
			t.Errorf("%s: line %q must carry no date", c.state, line)
		}
		if c.noShared && strings.Contains(strings.ToLower(line), "shared with") {
			t.Errorf("%s: line %q claims shared", c.state, line)
		}
	}
}

func enLocale7738(t *testing.T, key string) string {
	t.Helper()
	v := enLocaleKeys(t)[key]
	if v == "" {
		t.Fatalf("en.json lacks %s", key)
	}
	return v
}

// statusLine7738 GETs /settings as a manager and returns the status line's
// text and its data-status.
func statusLine7738(t *testing.T, mux http.Handler) (line, status string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req = auth.WithUser(req, mgrUser)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	i := strings.Index(body, `data-testid="shop-details-status"`)
	if i < 0 {
		t.Fatal("no status line in /settings")
	}
	open := strings.LastIndex(body[:i], "<p")
	end := strings.Index(body[i:], "</p>")
	tag := body[open : i+end]
	gt := strings.Index(tag, ">")
	attr := tag[:gt]
	if j := strings.Index(attr, `data-status="`); j >= 0 {
		rest := attr[j+len(`data-status="`):]
		status = rest[:strings.Index(rest, `"`)]
	}
	return strings.TrimSpace(tag[gt+1:]), status
}

func statusAttr7738(t *testing.T, mux http.Handler) string {
	_, s := statusLine7738(t, mux)
	return s
}
