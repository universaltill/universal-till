package pages

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/fleetlink"
)

// ut-docs#7248: the link client's probe and hello writes must not land
// after a promote (sync.main_version, sync.last_contact_at, the hello pins).

const promotedLinkLine = "promoted to main till"

func assertOneLinkSkip(t *testing.T, logs *syncBuffer) {
	t.Helper()
	out := logs.String()
	if n := strings.Count(out, "[INFO] sync link: "); n != 1 || strings.Count(out, promotedLinkLine) != 1 {
		t.Fatalf("want exactly one INFO sync link line, and it the promote skip (%q); got %d INFO lines; log:\n%s", promotedLinkLine, n, out)
	}
	if strings.Contains(out, "[WARN]") || strings.Contains(out, "[ERROR]") {
		t.Fatalf("promote race logged a WARN/ERROR; log:\n%s", out)
	}
}

func pingServer(t *testing.T, onPing func()) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if onPing != nil {
			onPing()
		}
		_, _ = w.Write([]byte(`{"data":{"till_id":"x","link":1,"version":"9.9.9"},"error":null}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestProbeMainTill_PromotedDuringPingWritesNoMainVersion_7248(t *testing.T) {
	logs := captureLogs(t)
	r := newPullTestReplica(t, "http://primary.invalid")
	srv := pingServer(t, func() { promoteNow(t, r) })
	level, err := probeMainTill(context.Background(), r, data.NewPOSRepo(r.Db), srv.Client(),
		fleetlink.Target{BaseURL: srv.URL, Bearer: "token-abc"})
	if level != 0 || err != nil {
		t.Fatalf("probe = (%d, %v), want (0, nil)", level, err)
	}
	assertKeysAbsent(t, r, keyMainVersion)
	assertOneLinkSkip(t, logs)
}

func TestProbeMainTill_ReplicaStoresMainVersion_7248(t *testing.T) {
	r := newPullTestReplica(t, "http://primary.invalid")
	srv := pingServer(t, nil)
	level, err := probeMainTill(context.Background(), r, data.NewPOSRepo(r.Db), srv.Client(),
		fleetlink.Target{BaseURL: srv.URL, Bearer: "token-abc"})
	if level != 1 || err != nil {
		t.Fatalf("probe = (%d, %v), want (1, nil)", level, err)
	}
	if v := settingOf(t, r, keyMainVersion); v != "9.9.9" {
		t.Fatalf("main_version = %q, want 9.9.9", v)
	}
}

func TestLinkOnHello_PromotedWritesNothingAndStops_7248(t *testing.T) {
	r := newPullTestReplica(t, "http://primary.invalid")
	r.SyncPullNow = make(chan struct{}, 1)
	r.SalesMirrorPullNow = make(chan struct{}, 1)
	logs := captureLogs(t)
	before := r.MainContact()
	promoteNow(t, r)
	linkOnHello(context.Background(), r, fleetlink.Hello{TillID: "m", Cursors: fleetlink.Cursors{Admin: "x"}}, "")
	assertKeysAbsent(t, r, "sync.last_contact_at")
	if got := r.MainContact(); !got.Equal(before) {
		t.Errorf("MainContact moved %v -> %v", before, got)
	}
	if len(r.SyncPullNow) != 0 || len(r.SalesMirrorPullNow) != 0 {
		t.Errorf("pull kicks fired after a promote")
	}
	assertOneLinkSkip(t, logs)
	if strings.Contains(logs.String(), "linked to the main till") {
		t.Errorf("logged linked after promote:\n%s", logs.String())
	}
}

func TestApplyMainHelloPins_PromotedLeavesPinsUntouched_7248(t *testing.T) {
	p, n, n2 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	cases := []struct {
		name     string
		verified string
		hello    fleetlink.Hello
	}{
		{"adopt", n, fleetlink.Hello{}},
		{"hold", p, fleetlink.Hello{NextPin: n2}},
		{"drop", p, fleetlink.Hello{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newPullTestReplica(t, "http://primary.invalid")
			ctx := context.Background()
			promoteNow(t, r)
			// The promote deleted sync.%: restore the pins so the function
			// reaches its write; primary_url stays absent.
			if err := r.Settings.Set(ctx, discovery.PrimaryCertPinSettingKey, p); err != nil {
				t.Fatal(err)
			}
			if err := r.Settings.Set(ctx, discovery.PrimaryCertNextPinSettingKey, n); err != nil {
				t.Fatal(err)
			}
			pinSource(t, r)
			logs := captureLogs(t)
			applyMainHelloPins(ctx, r, c.hello, c.verified)
			if v := settingOf(t, r, discovery.PrimaryCertPinSettingKey); v != p {
				t.Errorf("pin = %q, want %q", v, p)
			}
			if v := settingOf(t, r, discovery.PrimaryCertNextPinSettingKey); v != n {
				t.Errorf("next pin = %q, want %q", v, n)
			}
			assertOneLinkSkip(t, logs)
			for _, s := range []string{"new pin adopted", "announced its next", "dropped it"} {
				if strings.Contains(logs.String(), s) {
					t.Errorf("success line %q logged", s)
				}
			}
		})
	}
}

func TestMarkLinkContact_PromotedLeavesNoStampNorMemory_7248(t *testing.T) {
	r := newPullTestReplica(t, "http://primary.invalid")
	before := r.MainContact()
	promoteNow(t, r)
	logs := captureLogs(t)
	err := markLinkContact(context.Background(), r)
	if !errors.Is(err, data.ErrNotReplica) {
		t.Fatalf("err = %v, want ErrNotReplica", err)
	}
	assertKeysAbsent(t, r, "sync.last_contact_at")
	if got := r.MainContact(); !got.Equal(before) {
		t.Errorf("MainContact moved %v -> %v", before, got)
	}
	assertOneLinkSkip(t, logs)
}

func TestMarkLinkContact_ReplicaStampsAndMarks_7248(t *testing.T) {
	r := newPullTestReplica(t, "http://primary.invalid")
	before := r.MainContact()
	if err := markLinkContact(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if !withinLast(settingOf(t, r, "sync.last_contact_at"), time.Minute) {
		t.Errorf("last_contact_at not fresh")
	}
	if !r.MainContact().After(before) {
		t.Errorf("MainContact not marked")
	}
}
