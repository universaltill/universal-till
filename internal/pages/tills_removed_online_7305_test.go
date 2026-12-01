package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7305: a till the account lists as removed but that this till still
// saw within 24 h stays in Other tills, warned, with no Remove; unseen for
// longer it is an Old entry instead. A linked till never disappears silently.
func TestOthers_RemovedOnlineButSeenStaysListedWarned(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	live := seedTill(t, dp, "counter-2", time.Minute)
	gone := seedTill(t, dp, "old-tablet", 48*time.Hour)
	stubFleet(t, nil, []enroll.RemovedTill{{DeviceID: "d-live", TillID: live}, {DeviceID: "d-gone", TillID: gone}})

	others := othersBody(t, mux, nil)
	if !strings.Contains(others, `data-till-id="`+live+`"`) || !strings.Contains(others, "Linked, removed online") {
		t.Fatalf("a seen removed till must stay in Other tills with the warning: %s", others)
	}
	if strings.Contains(others, `data-till-id="`+gone+`"`) {
		t.Fatalf("the long-unseen removed till belongs to Old entries only: %s", others)
	}
	old := oldBody(t, mux)
	if strings.Contains(old, `data-till-id="`+live+`"`) || !strings.Contains(old, `data-till-id="`+gone+`"`) {
		t.Fatalf("Old entries: only the long-unseen one: %s", old)
	}
}

// Review M4: the roster of a main till offers Revoke (and its PIN panel) on a
// working till but not on one the account removed that is still seen: the Old
// entry path removes it after a day unseen.
func TestOthers_RemovedOnlineRowHasNoRevokeButton(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	ok := seedTill(t, dp, "counter-3", time.Minute)
	warned := seedTill(t, dp, "counter-2", time.Minute)
	stubFleet(t, []enroll.Device{{DeviceID: "d-ok", TillID: ok, Name: "counter-3"}}, []enroll.RemovedTill{{DeviceID: "d-w", TillID: warned}})
	body := othersBody(t, mux, nil)
	if !strings.Contains(body, `data-testid="till-revoke-`+ok+`"`) {
		t.Fatalf("a working till keeps its Revoke button: %s", body)
	}
	if strings.Contains(body, `data-testid="till-revoke-`+warned+`"`) || strings.Contains(body, "pin-"+warned+"-revoke") {
		t.Fatalf("a removed-online till must offer neither Revoke nor its PIN panel: %s", body)
	}
	if !strings.Contains(body, "Linked, removed online") {
		t.Fatalf("the warning tag must stay: %s", body)
	}
}

// Review L1: the banner must not say "Nothing needed" above a warned row.
func TestOthers_RemovedOnlineOnlyDoesNotSayNothingNeeded(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	warned := seedTill(t, dp, "counter-2", time.Minute)
	stubFleet(t, nil, []enroll.RemovedTill{{DeviceID: "d-w", TillID: warned}})
	body := othersBody(t, mux, nil)
	if strings.Contains(body, "tills-nothing-needed") || strings.Contains(body, "Nothing needed") {
		t.Fatalf("banner contradicts the warned row: %s", body)
	}
	// With nothing warned the calm banner stays.
	mux2, dp2 := tillsTabsMux(t, nil, nil)
	live := seedTill(t, dp2, "counter-4", time.Minute)
	stubFleet(t, []enroll.Device{{DeviceID: "d4", TillID: live, Name: "counter-4"}}, nil)
	if body := othersBody(t, mux2, nil); !strings.Contains(body, "tills-nothing-needed") {
		t.Fatalf("calm banner expected when nothing is warned: %s", body)
	}
}

// Review L2: the hint never claims "seen" for a till that only just joined,
// stays plain and short.
func TestOthers_RemovedOnlineHintWording(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	warned := seedTill(t, dp, "counter-2", time.Minute)
	stubFleet(t, nil, []enroll.RemovedTill{{DeviceID: "d-w", TillID: warned}})
	body := othersBody(t, mux, nil)
	if !strings.Contains(body, "joined or was seen here in the last day") || strings.Contains(body, "seen here recently") {
		t.Fatalf("hint wording: %s", body)
	}
	if strings.Contains(body, "no Remove") {
		t.Fatalf("hint must not promise what the row does not show: %s", body)
	}
}

// Bulk "Remove old entries" refuses a till the account removed but that is
// still seen: only entries unseen for the window go, even when its id is posted.
func TestRevokeStale_RefusesRemovedOnlineTill(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	warned := seedTill(t, dp, "counter-2", time.Minute)
	stubFleet(t, nil, []enroll.RemovedTill{{DeviceID: "d-w", TillID: warned}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/tills/revoke-stale", strings.NewReader(url.Values{"id": {warned}, "override_pin": {dataAPITestManagerPIN}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke-stale: %d %s", rec.Code, rec.Body.String())
	}
	list, err := data.NewTillsRepo(dp.Db).ListTills(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range list {
		found = found || l.ID == warned
	}
	if !found {
		t.Fatal("bulk revoke removed a till the account removed but that is still seen")
	}
}

// Review (#7304 poll): ?poll=1 renders exactly like the plain section, and a
// poll (no refresh=1) reads the cached account list instead of calling the cloud.
func TestSectionsPollParamRendersIdenticallyAndUsesCache(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	live := seedTill(t, dp, "counter-2", time.Minute)
	gone := seedTill(t, dp, "old-tablet", 48*time.Hour)
	calls := 0
	stubFleet(t, []enroll.Device{{DeviceID: "d-l", TillID: live, Name: "counter-2"}}, []enroll.RemovedTill{{DeviceID: "d-g", TillID: gone}})
	inner := tillsFleetFetch
	tillsFleetFetch = func(ctx context.Context, d *common.Deps) ([]enroll.Device, error) { calls++; return inner(ctx, d) }
	resetFleetCache()
	for _, sec := range []string{"others", "old"} {
		plain := tabsGet(mux, "/ui/tills/section/"+sec).Body.String()
		polled := tabsGet(mux, "/ui/tills/section/"+sec+"?poll=1").Body.String()
		if plain != polled || plain == "" {
			t.Errorf("%s: poll=1 must render identically\nplain:  %s\npolled: %s", sec, plain, polled)
		}
	}
	if calls != 1 {
		t.Errorf("account list fetched %d times for 4 reads, want 1 (cache; only refresh=1 bypasses it)", calls)
	}
}
