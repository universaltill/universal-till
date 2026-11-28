package pages

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fleetlink"
)

// ut-docs#7304: the 10 s live refresh on a main till reloads the whole tills
// tree (Other tills heading + banner + roster, and Old entries) in one go, so
// no section can go stale next to another. tills-tree.js owns the poll; the
// server marks the section that wants it.

func TestOthers_MainTillMarksTheWholeTreeForOnePoll(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	cfg := fleetlink.DefaultConfig()
	dp.Link = newSyncLinkHub(dp, cfg, registerSyncAdmin(http.NewServeMux(), dp))
	t.Cleanup(dp.Link.Close)
	body := othersBody(t, mux, nil)
	if !strings.Contains(body, `data-tills-poll="10"`) {
		t.Errorf("a main till's Other tills must ask the tree to poll: %s", body)
	}
	if strings.Contains(body, `hx-get="/ui/tills/roster"`) {
		t.Errorf("the roster must not poll alone any more (it left the heading, banner and Old entries stale): %s", body)
	}
}

func TestOthers_NoHubNoPoll(t *testing.T) {
	mux, _ := tillsTabsMux(t, nil, nil)
	if body := othersBody(t, mux, nil); strings.Contains(body, "data-tills-poll") {
		t.Errorf("a till with no link hub has nothing live to poll: %s", body)
	}
}

// The poll must never wipe a manager's half-typed PIN: tills-tree.js skips the
// tick while a PIN panel is open, a PIN field holds text, or focus is inside.
func TestTillsTreeJS_PollSkipsWhileAPinIsBeingTyped(t *testing.T) {
	b, err := os.ReadFile("web/public/tills-tree.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{"data-tills-poll", "[data-pin-panel]:not([hidden])", "[data-pin-input]", "document.activeElement", "removeAttribute('data-requested')", "refresh=1",
		// Review H1: only the two lists, and the pairing-box guard.
		"'tills-others-body': true, 'tills-old-body': true", "window.utPairingBusy",
		// Review H2: one window-level interval, listeners re-bound not stacked.
		"window.__utTillsPoll", "clearInterval(window.__utTillsPoll)", "window.__utTillsOff"} {
		if !strings.Contains(js, want) {
			t.Errorf("tills-tree.js poll guard missing %q", want)
		}
	}
}

// "0 other tills" read as a fault while this till's own row was shown.
func TestOthers_CountHeadingNeverSaysZero(t *testing.T) {
	mux, dp := tillsTabsMux(t, nil, nil)
	body := othersBody(t, mux, nil)
	if strings.Contains(body, "0 other tills") || !strings.Contains(body, "No other tills on this network yet") {
		t.Errorf("empty list: want the plain sentence, not a zero count: %s", body)
	}
	seedTill(t, dp, "tablet", time.Minute)
	body = othersBody(t, mux, nil)
	if !strings.Contains(body, "1 other till<") || strings.Contains(body, "1 other tills") {
		t.Errorf("one till: want singular: %s", body)
	}
}

// RTL: the host name inside the translated sentence is isolated.
func TestOld_AccountOnlyHostNameIsIsolatedForRTL(t *testing.T) {
	mux, _ := tillsTabsMux(t, []enroll.Device{{DeviceID: "dev-oa", TillID: "oa", Name: "old-android"}}, nil)
	body := oldBody(t, mux)
	if !strings.Contains(body, "<bdi>my.universaltill.com</bdi>") {
		t.Errorf("host name must sit in <bdi>: %s", body)
	}
}
