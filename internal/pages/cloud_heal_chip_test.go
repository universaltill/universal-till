package pages

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/credheal"
)

// ADR-0222 §4.7 / AC12: the heal engine's states are plain words in the status
// bar, each with at most one link, and "check the internet" never shows for a
// refused credential.

func pinHealStatus(t *testing.T, st credheal.Status) {
	t.Helper()
	orig := healChipStatus
	healChipStatus = func() credheal.Status { return st }
	t.Cleanup(func() { healChipStatus = orig })
}

func TestCloudHealChip_EachStateRendersItsWordsAndExactlyOneButton(t *testing.T) {
	// Pinned to local noon so "+5h" is the same calendar day (no midnight flake).
	n := time.Now()
	noon := time.Date(n.Year(), n.Month(), n.Day(), 12, 0, 0, 0, time.Local)
	origClock := healChipClock
	healChipClock = func() time.Time { return noon }
	t.Cleanup(func() { healChipClock = origClock })
	soon := noon.Add(5 * time.Hour)
	const codeHref = "/settings#pair-details"
	for _, c := range []struct {
		name     string
		st       credheal.Status
		claimed  bool
		short    string // the chip's visible words (ux-notes 2, 3)
		sentence string // the chip's title, HTML-escaped
		button   string // "" = no button
		href     string // where the one link goes
	}{
		{"healing", credheal.Status{State: credheal.StateHealing, Reason: credheal.ReasonReconnecting}, true,
			"Reconnecting…", "This till is reconnecting to your shop. Selling works as normal. Nothing needs doing.", "", "/settings#settings-tills-this"},
		{"waiting", credheal.Status{State: credheal.StateWaiting, Reason: credheal.ReasonKeyQuarantined, Until: soon}, true,
			"Reconnects at ", "This till reconnects to your shop by itself at ", "", "/settings#settings-tills-this"},
		{"cannot prove, owned", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonCannotProve}, true,
			"Needs a code to reconnect", "because it can&#39;t prove who it is. Selling works as normal. To reconnect it: on my.universaltill.com open Tills, choose this till, then Make a code, and type the code here.", "Reconnect with a code", codeHref},
		{"cannot prove, ownerless", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonCannotProve}, false,
			"Can&#39;t reconnect by itself", "its shop has no online account to get a code from.", "Register as a new shop", "/settings#settings-tills-shop"},
		{"removed", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonRemoved}, true,
			"Removed from your shop", "This till was removed from your shop&#39;s account. Its sales are saved on this till, and it can still sell. To connect it again, ask the shop owner for a code and type it here.", "Enter a code", codeHref},
		{"replaced", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonReplaced, Detail: "Back till"}, true,
			"Replaced by \u2068Back till\u2069", "\u2068Back till\u2069 replaced this till and is now the main till of your shop. This till can still sell, but its sales no longer reach your account. To keep using it, join it to \u2068Back till\u2069 as an additional till.", "Join as an additional till", "/settings?need=join#settings-tills-add"},
		{"replaced, no name", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonReplaced}, true,
			"This till was replaced", "Another till replaced this one and is now the main till of your shop.", "Join as an additional till", "/settings?need=join#settings-tills-add"},
		{"moved", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonMoved, Detail: "store-4d5df8a3"}, true,
			"Moved to another shop", "This till now belongs to another shop. Its connection to the old shop has ended.", "Open Shop and sync", "/settings#settings-tills-shop"},
		{"shop deleted", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonStoreDeleted}, true,
			"Shop deleted from its account", "The owner can restore the shop on my.universaltill.com. This till then reconnects by itself within a day.", "Download your data", "/settings#settings-tills-this"},
		{"role conflict", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonRoleConflict}, true,
			"Another till is the main till", "so this till can&#39;t reconnect as the main till.", "Join as an additional till", "/settings?need=join#settings-tills-add"},
		{"in use elsewhere", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonInUseElsewhere}, true,
			"In use on two devices", "Set the other one up again as a new additional till.", "Open Shop and sync", codeHref},
	} {
		t.Run(c.name, func(t *testing.T) {
			mux, d := newCloudAuthChipDeps(t, cloudsync.AuthChip{})
			pinHealStatus(t, c.st)
			if c.claimed {
				claimStore(t, d)
			}
			body := getAs(mux, "/ui/cloud-auth-chip", &mgrUser).Body.String()
			if !strings.Contains(body, `data-cloud-auth="heal"`) {
				t.Fatalf("not a heal chip: %s", body)
			}
			if !strings.Contains(body, `title="`) || !strings.Contains(body, c.sentence) {
				t.Fatalf("title lacks the sentence %q: %s", c.sentence, body)
			}
			// ONE link: the pill itself, carrying the short text and the button label.
			if n := strings.Count(body, "<a "); n != 1 {
				t.Fatalf("%d links, want exactly 1 (the pill is the one control): %s", n, body)
			}
			if !strings.Contains(body, `href="`+c.href+`"`) {
				t.Fatalf("want the link to %s: %s", c.href, body)
			}
			if !strings.Contains(body, `>`+c.short) {
				t.Fatalf("visible text must start with %q: %s", c.short, body)
			}
			if c.button != "" {
				if !strings.Contains(body, `data-testid="sb-cloud-heal-action">`+c.button+`<`) {
					t.Fatalf("button label %q missing: %s", c.button, body)
				}
			} else if strings.Contains(body, "sb-cloud-heal-action") {
				t.Fatalf("this state has no button: %s", body)
			}
			if strings.Contains(body, "internet") {
				t.Fatalf("a refused credential must never say 'internet': %s", body)
			}
			// A cashier gets the words and the ask-a-manager line, never a link.
			cash := getAs(mux, "/ui/cloud-auth-chip", &cashUser).Body.String()
			if strings.Contains(cash, "href=") || strings.Contains(cash, "sb-cloud-heal-action") {
				t.Fatalf("cashier must not get a link: %s", cash)
			}
			if !strings.Contains(cash, "Ask a manager to open Settings.") || !strings.Contains(cash, c.sentence) {
				t.Fatalf("cashier title = sentence + ask-a-manager: %s", cash)
			}
		})
	}
}

// pair_again keeps today's chips; ok shows nothing from the engine.
func TestCloudHealChip_OkAndPairAgainStayOut(t *testing.T) {
	for _, st := range []credheal.Status{
		{State: credheal.StateOK},
		{State: credheal.StateNeedsPerson, Reason: credheal.ReasonPairAgain},
	} {
		mux, _ := newCloudAuthChipDeps(t, cloudsync.AuthChip{})
		pinHealStatus(t, st)
		rec := getAs(mux, "/ui/cloud-auth-chip", &mgrUser)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
			t.Fatalf("state %+v: body %q, want an empty 200", st, rec.Body.String())
		}
	}
}

// AC12: the first refused call (before the third) already shows the chip, and
// the "check the internet connection" chip steps aside.
func TestCloudHealChip_ShowsFromTheFirstRefusedCall(t *testing.T) {
	mux, _ := newCloudAuthChipDeps(t, cloudsync.AuthChip{Show: false}) // fewer than 3 401s
	pinHealStatus(t, credheal.Status{State: credheal.StateHealing, Reason: credheal.ReasonReconnecting})
	body := getAs(mux, "/ui/cloud-auth-chip", &mgrUser).Body.String()
	if !strings.Contains(body, "Reconnecting…") {
		t.Fatalf("no heal chip after one 401: %q", body)
	}
}

// ut-docs#7993 F1: a cashier sees a short "Ask a manager" on a needs-person
// chip; a manager and a self-healing chip do not.
func TestCloudHealChip_CashierSeesAskManagerWords(t *testing.T) {
	mux, d := newCloudAuthChipDeps(t, cloudsync.AuthChip{})
	claimStore(t, d)
	pinHealStatus(t, credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonCannotProve})
	cash := getAs(mux, "/ui/cloud-auth-chip", &cashUser).Body.String()
	if !strings.Contains(cash, `class="sb-cloud-auth-ask" dir="auto">Ask a manager<`) {
		t.Fatalf("cashier must see the visible ask-a-manager words: %s", cash)
	}
	mgr := getAs(mux, "/ui/cloud-auth-chip", &mgrUser).Body.String()
	if strings.Contains(mgr, "sb-cloud-auth-ask") {
		t.Fatalf("manager must not get the ask span: %s", mgr)
	}
	pinHealStatus(t, credheal.Status{State: credheal.StateHealing, Reason: credheal.ReasonReconnecting})
	if w := getAs(mux, "/ui/cloud-auth-chip", &cashUser).Body.String(); strings.Contains(w, "sb-cloud-auth-ask") {
		t.Fatalf("a self-healing chip needs no person: %s", w)
	}
}

// F3: text and action carry dir="auto" so English fallback inside an RTL till
// keeps its punctuation at the right end.
func TestCloudHealChip_TextAndButtonDirAuto(t *testing.T) {
	mux, d := newCloudAuthChipDeps(t, cloudsync.AuthChip{})
	claimStore(t, d)
	pinHealStatus(t, credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonCannotProve})
	body := getAs(mux, "/ui/cloud-auth-chip", &mgrUser).Body.String()
	for _, want := range []string{`class="sb-cloud-auth-text" dir="auto"`, `class="sb-cloud-auth-btn" dir="auto"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s: %s", want, body)
		}
	}
}

// F4/F5 at the view level: names and dates are bidi-isolated; today says "at",
// another day says "on".
func TestHealChip_IsolatesNamesAndWordsTodayVsOtherDay(t *testing.T) {
	n := time.Now()
	noon := time.Date(n.Year(), n.Month(), n.Day(), 12, 0, 0, 0, time.Local)
	orig := healChipClock
	healChipClock = func() time.Time { return noon }
	t.Cleanup(func() { healChipClock = orig })

	v, _ := healChip("en", credheal.Status{State: credheal.StateNeedsPerson, Reason: credheal.ReasonReplaced, Detail: "Till 2 (back)."}, true)
	if !strings.Contains(v.Short, "\u2068Till 2 (back).\u2069") || !strings.Contains(v.Sentence, "\u2068Till 2 (back).\u2069") {
		t.Fatalf("name not FSI/PDI isolated: %q / %q", v.Short, v.Sentence)
	}

	today, _ := healChip("en", credheal.Status{State: credheal.StateWaiting, Reason: credheal.ReasonKeyQuarantined, Until: noon.Add(2 * time.Hour)}, true)
	if !strings.HasPrefix(today.Short, "Reconnects at \u2068") || !strings.Contains(today.Sentence, "by itself at \u2068") || !strings.Contains(today.Short, "14:00") {
		t.Fatalf("today wording: %q / %q", today.Short, today.Sentence)
	}
	later, _ := healChip("en", credheal.Status{State: credheal.StateWaiting, Reason: credheal.ReasonKeyQuarantined, Until: noon.Add(30 * time.Hour)}, true)
	if !strings.HasPrefix(later.Short, "Reconnects on \u2068") || !strings.Contains(later.Sentence, "by itself on \u2068") {
		t.Fatalf("other-day wording: %q / %q", later.Short, later.Sentence)
	}
}
