package pages

import (
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/enroll"
)

// ut-docs#7097: one ghost, one list. Old entries is the place a left-over
// entry is listed and removed; Other tills never repeats it.
func TestOthers_NeverRepeatsATillThatOldEntriesLists(t *testing.T) {
	mux, dp := tillsTabsMux(t, []enroll.Device{{DeviceID: "dev-live", TillID: "live", Name: "android-till"}}, nil)
	ghost := seedTill(t, dp, "phone till", 60*24*time.Hour)
	live := seedTill(t, dp, "android-till", time.Minute)
	recent := seedTill(t, dp, "new tablet", time.Minute)

	old := oldBody(t, mux)
	if !strings.Contains(old, `data-till-id="`+ghost+`"`) {
		t.Fatalf("the ghost must be in Old entries: %s", old)
	}
	others := othersBody(t, mux, nil)
	if strings.Contains(others, `data-till-id="`+ghost+`"`) {
		t.Fatalf("Other tills repeats the ghost Old entries lists: %s", others)
	}
	for _, id := range []string{live, recent} {
		if !strings.Contains(others, `data-till-id="`+id+`"`) {
			t.Errorf("Other tills must keep the working till %s: %s", id, others)
		}
	}
	// The live refresh (tills-tree.js polls this same section every 10 s)
	// must not bring it back.
	roster := tabsGet(mux, "/ui/tills/section/others").Body.String()
	if strings.Contains(roster, `data-till-id="`+ghost+`"`) || !strings.Contains(roster, `data-till-id="`+live+`"`) {
		t.Fatalf("roster refresh must follow the same rule: %s", roster)
	}
	// The count says how many working tills are listed, not the ghost.
	if !strings.Contains(others, "2 other tills") {
		t.Errorf("count must exclude the ghost: %s", others)
	}
}

// With the account list unreadable nothing is an old entry, so nothing is hidden.
func TestOthers_AccountDownHidesNothing(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, errTest("down"))
	id := seedTill(t, dp, "phone till", 60*24*time.Hour)
	if body := othersBody(t, mux, nil); !strings.Contains(body, `data-till-id="`+id+`"`) {
		t.Fatalf("account unknown: the till must stay listed: %s", body)
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

// An account-only ghost while the shop's removal is off says what the owner can
// do now, in plain words, with a link to my.universaltill.com; never "Nothing to do".
func TestOld_AccountOnlyGhostSaysWhatTheOwnerCanDoNow(t *testing.T) {
	mux, _ := tillsTabsMux(t, []enroll.Device{{DeviceID: "dev-oa", TillID: "oa", Name: "old-android"}}, nil)
	body := tabsGet(mux, "/ui/tills/section/old").Body.String()
	for _, want := range []string{"old-android", `data-testid="tills-cloud-pending"`, "my.universaltill.com", "Until the next update", `href="https://my.universaltill.com"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "Nothing to do") || strings.Contains(body, "data-pin-open") {
		t.Fatalf("no 'Nothing to do' and no Remove button while removal is off: %s", body)
	}
}

// ut-docs#6401 (Fable review): a store build never names or links the account
// site, even in the account-only old-entry sentence.
func TestOld_AccountOnlyGhostNeverLinksOutOnStoreChannels(t *testing.T) {
	for _, c := range allChannels {
		t.Run(string(c), func(t *testing.T) {
			withChannel(t, c)
			mux, _ := tillsTabsMux(t, []enroll.Device{{DeviceID: "dev-oa", TillID: "oa", Name: "old-android"}}, nil)
			body := tabsGet(mux, "/ui/tills/section/old").Body.String()
			if !strings.Contains(body, `data-testid="tills-cloud-pending"`) {
				t.Fatalf("missing the account-only sentence: %s", body)
			}
			has := strings.Contains(body, "my.universaltill.com") || strings.Contains(body, "tills-cloud-pending-link")
			if has != c.AccountLinkOutAllowed() {
				t.Fatalf("channel %s: link/name present=%v, want %v: %s", c, has, c.AccountLinkOutAllowed(), body)
			}
		})
	}
}
