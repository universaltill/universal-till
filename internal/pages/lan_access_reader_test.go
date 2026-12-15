package pages

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/lanaccess"
	"github.com/universaltill/universal-till/internal/lanandroid"
)

// ADR-0235 Decision 5: the on-reader app has no LAN role. A main-till backup
// restored onto a reader (paired tills, no sync.primary_url, lan.access=on,
// marker present) must leave the marker absent, lan.access not on, no restart,
// and no setLanMode(true).
func TestLANReader_RestoredMainTillBackupStaysClosed(t *testing.T) {
	env := newTabletEnv(t, false)
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	env.addPairedTill(t)
	env.set(t, keyLANAccess, "on")
	if err := lanandroid.SetMarker(env.dir, true); err != nil {
		t.Fatal(err)
	}
	env.register(t)

	if lanandroid.MarkerOn(env.dir) {
		t.Fatal("stale marker must be removed on a reader")
	}
	if lanandroid.EffectiveNow() {
		t.Fatal("EffectiveNow must be false on a reader")
	}
	if lanaccess.AndroidAllowed() || lanaccess.Allowed() {
		t.Fatal("no LAN policy may open the gate on a reader")
	}
	if env.restarts != 0 {
		t.Fatalf("no restart expected, got %d", env.restarts)
	}
	if env.get(t, keyLANMigrated) != "" {
		t.Fatal("the LAN migration must not run on a reader")
	}
	for _, rt := range []struct{ m, p string }{
		{"GET", "/ui/settings/lan-access"}, {"POST", "/api/settings/lan-access"},
	} {
		rec := httptest.NewRecorder()
		env.mux.ServeHTTP(rec, httptest.NewRequest(rt.m, rt.p, nil))
		if rec.Code != http.StatusConflict || rec.Body.String() != "reader_build\n" {
			t.Errorf("%s %s = %d %q, want 409 reader_build", rt.m, rt.p, rec.Code, rec.Body.String())
		}
	}
	if lanandroid.MarkerOn(env.dir) || env.restarts != 0 {
		t.Fatal("a refused flip must not write the marker or restart")
	}
}

// The default (not a reader) is unchanged: the flip still works.
func TestLANReader_FlagOffKeepsTheTabletControl(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	rec := env.post("on")
	if rec.Code != http.StatusOK {
		t.Fatalf("non-reader flip = %d", rec.Code)
	}
}
