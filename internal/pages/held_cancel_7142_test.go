package pages

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7142 (slice 1): cancelling the order that is open in THIS till's
// basket is refused before the PIN gate (no prompt, approval, PIN attempt,
// lockout tick or primary call is spent on a cancel that can never happen,
// #3582), and the cashier path's bound read is bounded like the other
// cross-till hot paths (ut-docs#2270).

const heldCancel7142ID = "hold-x1"

// openInBasket puts the seeded order into the live basket the way a stale
// surviving row looks (see TestHeldCancel_OrderOpenInBasketIsRefused).
func (e gateEnv) openInBasket(id string) {
	e.dp.Engine.RestoreHeld(pos.BasketSnapshot{}, pos.HeldOrigin{ID: id, Label: "Sarah"})
}

func (e gateEnv) leaveBasket() {
	e.dp.Engine.RestoreHeld(pos.BasketSnapshot{}, pos.HeldOrigin{})
}

// countingPrimary answers 404 to everything and counts the requests.
func countingPrimary(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func TestHeldCancel7142_OpenInBasketRefusedBeforePrompt(t *testing.T) {
	e := bindEnv(t)
	seedCancelHeldOrder(t, e.dp, heldCancel7142ID, "Sarah", "")
	e.openInBasket(heldCancel7142ID)
	live := httpx.T("en", "open_orders.cancel.error.live")

	t.Run("popup", func(t *testing.T) {
		rec := e.post("/api/pos/held/cancel", heldCancelForm(heldCancel7142ID))
		if isElevationPrompt(rec) {
			t.Fatalf("a refused cancel must not prompt for a PIN: %s", rec.Body.String())
		}
		if !strings.Contains(html.UnescapeString(rec.Body.String()), live) {
			t.Fatalf("popup must carry the live-order refusal: %s", rec.Body.String())
		}
		if strings.Contains(rec.Header().Get("HX-Trigger"), "held-changed") {
			t.Fatalf("nothing changed, no held-changed expected, got %q", rec.Header().Get("HX-Trigger"))
		}
	})
	t.Run("page", func(t *testing.T) {
		f := heldCancelForm(heldCancel7142ID)
		f.Set("view", "page")
		rec := e.post("/api/pos/held/cancel", f)
		if isElevationPrompt(rec) {
			t.Fatalf("a refused cancel must not prompt for a PIN: %s", rec.Body.String())
		}
		if got := rec.Header().Get("HX-Redirect"); got != "/open-orders?tab=hold&err=open_orders.cancel.error.live" {
			t.Fatalf("HX-Redirect = %q, want the live-order refusal", got)
		}
	})
	if !heldSaleExists(t, e.dp, heldCancel7142ID) {
		t.Fatal("the refused order's row must be left untouched")
	}
	if n := len(cancelAuditRows(t, e.dp)); n != 0 {
		t.Fatalf("audit rows = %d, want 0", n)
	}
}

func TestHeldCancel7142_OpenInBasketDoesNotSpendApprovalOrPIN(t *testing.T) {
	e := bindEnv(t)
	primary, calls := countingPrimary(t)
	setReplicaSettings(t, e.dp.Settings, primary.URL, "b-7142")
	seedCancelHeldOrder(t, e.dp, heldCancel7142ID, "Sarah", "")

	// Prompt minted while the order is NOT in the basket.
	// view=page: the refusal is a bare redirect; the popup variant re-renders
	// the list, which reads the primary on its own (not part of the gate).
	pageForm := heldCancelForm(heldCancel7142ID)
	pageForm.Set("view", "page")
	retry := promptRetry(t, e, "/api/pos/held/cancel", pageForm, e.cashier)
	callsAfterPrompt := calls.Load()

	e.openInBasket(heldCancel7142ID)
	const liveRedirect = "/open-orders?tab=hold&err=open_orders.cancel.error.live"

	// (a) correct PIN + token while open in the basket: refused.
	rec := e.post("/api/pos/held/cancel", retry)
	if isElevationPrompt(rec) || rec.Header().Get("HX-Redirect") != liveRedirect {
		t.Fatalf("want the live refusal, got: %s", rec.Body.String())
	}
	if !heldSaleExists(t, e.dp, heldCancel7142ID) {
		t.Fatal("row must be kept")
	}
	// (b) maxFailedAttempts (5) wrong PINs: still the refusal, no lockout tick.
	wrong := url.Values{}
	for k, v := range retry {
		wrong[k] = v
	}
	wrong.Set("override_pin", "000000")
	for i := 0; i < 5; i++ {
		rec := e.post("/api/pos/held/cancel", wrong)
		if isElevationPrompt(rec) || rec.Header().Get("HX-Redirect") != liveRedirect {
			t.Fatalf("wrong-PIN post %d: want the live refusal, got: %s", i, rec.Body.String())
		}
	}
	if got := calls.Load(); got != callsAfterPrompt {
		t.Fatalf("refused posts made %d primary calls, want 0", got-callsAfterPrompt)
	}

	// Leave the basket: the ORIGINAL approval must still work (token unspent,
	// manager not locked out).
	e.leaveBasket()
	rec = e.post("/api/pos/held/cancel", retry)
	if isElevationPrompt(rec) {
		t.Fatalf("original approval must still cancel: %s", rec.Body.String())
	}
	if heldSaleExists(t, e.dp, heldCancel7142ID) {
		t.Fatal("order not cancelled with the original, unspent approval")
	}
	got := cancelAuditRows(t, e.dp)
	if len(got) != 1 || got[0].actor.String != e.mgrID {
		t.Fatalf("audit = %+v, want one row approved by the manager", got)
	}
}

func TestHeldCancel7142_BoundReadUnderHotPathTimeout(t *testing.T) {
	if hotPathTestPrimaryDelay <= crossTillHotPathProxyTimeout || hotPathTestPrimaryDelay >= heldSaleProxyClient.Timeout {
		t.Fatalf("test setup: hotPathTestPrimaryDelay (%s) must sit strictly between crossTillHotPathProxyTimeout (%s) and the client Timeout (%s)",
			hotPathTestPrimaryDelay, crossTillHotPathProxyTimeout, heldSaleProxyClient.Timeout)
	}
	primary, _ := newSlowHoldCrossTillPrimary(t, "b-7142", hotPathTestPrimaryDelay)
	e := bindEnv(t)
	setReplicaSettings(t, e.dp.Settings, primary.URL, "b-7142")
	// Local-only row (primary_synced=0): the read falls back to it.
	seedCancelHeldOrder(t, e.dp, heldCancel7142ID, "Sarah", "")

	start := time.Now()
	pageForm := heldCancelForm(heldCancel7142ID)
	pageForm.Set("view", "page") // the retry's binding includes view
	rec := e.post("/api/pos/held/cancel", pageForm)
	elapsed := time.Since(start)
	if !isElevationPrompt(rec) {
		t.Fatalf("want a prompt, got %d: %s", rec.Code, rec.Body.String())
	}
	// Unbounded the read waits the full 700ms; bounded it gives up at ~300ms.
	if max := 2 * crossTillHotPathProxyTimeout; elapsed >= max {
		t.Fatalf("prompt took %s (want < %s): the bound read must use the hot-path timeout (ut-docs#2270)", elapsed, max)
	}

	// Correctness of the retry (no timing assertion: summed hops are too
	// close to any threshold to be robust).
	retry := promptHiddenFields(t, rec.Body.String())
	retry.Set("override_pin", gatePIN)
	rec = e.post("/api/pos/held/cancel", retry)
	if got := rec.Header().Get("HX-Redirect"); got != "/open-orders?tab=hold&msg=open_orders.cancel.done" {
		t.Fatalf("HX-Redirect = %q, want the done message; body %s", got, rec.Body.String())
	}
	if heldSaleExists(t, e.dp, heldCancel7142ID) {
		t.Fatal("local row must be cancelled via the local fallback")
	}
}

// Review L2: a never-parked basket has an empty HeldOrigin id, so the guard's
// `id != ""` is what keeps an empty-id cancel on its not-found answer rather
// than the live-order refusal.
func TestHeldCancel7142_EmptyIDStaysNotFound(t *testing.T) {
	e := bindEnv(t)
	e.leaveBasket()
	notFound := httpx.T("en", "hold.error.not_found")

	t.Run("popup", func(t *testing.T) {
		rec := e.post("/api/pos/held/cancel", heldCancelForm(""))
		if isElevationPrompt(rec) {
			t.Fatalf("an empty id must not prompt for a PIN: %s", rec.Body.String())
		}
		if !strings.Contains(html.UnescapeString(rec.Body.String()), notFound) {
			t.Fatalf("popup must carry the not-found answer: %s", rec.Body.String())
		}
	})
	t.Run("page", func(t *testing.T) {
		f := heldCancelForm("")
		f.Set("view", "page")
		rec := e.post("/api/pos/held/cancel", f)
		if got := rec.Header().Get("HX-Redirect"); got != "/open-orders?tab=hold&err=hold.error.not_found" {
			t.Fatalf("HX-Redirect = %q, want the not-found answer", got)
		}
	})
}

// The PIN prompt for a held-order cancel names the order, how many items it
// holds (ICU plural) and its total formatted as money, all read from the same
// bound row the approval is tied to (ut-docs#7142 line 1).
func TestHeldCancel7142_PromptShowsCountAndTotal(t *testing.T) {
	cases := []struct {
		name       string
		label      string
		lines      int
		totalMinor int64
		wantCount  string
	}{
		{"plural", "Sarah", 3, 1250, "3 items"},
		{"singular", "Corner table", 1, 480, "1 item"},
		{"digits label kept verbatim", "1234", 2, 990, "2 items"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := bindEnv(t)
			id := "hold-cd" + strings.Repeat("x", i+1)
			seedCancelHeldOrder(t, e.dp, id, tc.label, "")
			if _, err := e.dp.Db.Exec(`UPDATE held_sales SET total_minor = ?, line_count = ? WHERE id = ?`, tc.totalMinor, tc.lines, id); err != nil {
				t.Fatalf("set count/total: %v", err)
			}
			rec := e.post("/api/pos/held/cancel", heldCancelForm(id))
			if !isElevationPrompt(rec) {
				t.Fatalf("a cashier's cancel must prompt for a PIN: %s", rec.Body.String())
			}
			body := html.UnescapeString(rec.Body.String())
			money := httpx.FormatMoneyDisplay(tc.totalMinor, "en")
			for _, want := range []string{tc.label, tc.wantCount, money} {
				if !strings.Contains(body, want) {
					t.Errorf("prompt lacks %q: %s", want, body)
				}
			}
			if strings.Contains(body, strconv.FormatInt(tc.totalMinor, 10)) {
				t.Errorf("prompt shows raw minor units %d: %s", tc.totalMinor, body)
			}
		})
	}
}

// ut-docs#8099 (AC8): the popup re-render after a refused cancel is bounded
// by the hot-path timeout too. Dropping `r = r.WithContext(ctx)` in the
// handler makes renderParkedOrdersPopup read the unmarked request context
// and wait the primary's full delay.
func TestHeldCancel7142_PopupRerenderUnderHotPathTimeout(t *testing.T) {
	primary, _ := newSlowHoldCrossTillPrimary(t, "b-7142", hotPathTestPrimaryDelay)
	e := bindEnv(t)
	setReplicaSettings(t, e.dp.Settings, primary.URL, "b-7142")
	e.openInBasket(heldCancel7142ID) // no held row anywhere: the re-render's only hop is the list fetch

	start := time.Now()
	rec := e.post("/api/pos/held/cancel", heldCancelForm(heldCancel7142ID)) // view=parked-orders
	elapsed := time.Since(start)
	if !strings.Contains(html.UnescapeString(rec.Body.String()), httpx.T("en", "open_orders.cancel.error.live")) {
		t.Fatalf("want the live-order refusal: %s", rec.Body.String())
	}
	if elapsed >= hotPathTestPrimaryDelay {
		t.Fatalf("popup re-render took %s (want < %s): it must use the hot-path timeout", elapsed, hotPathTestPrimaryDelay)
	}
}
