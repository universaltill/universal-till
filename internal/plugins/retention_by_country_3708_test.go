package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db/plugindb"
)

// ut-docs#3708 (ADR-0121 §8 amendment): retention.keep_years stays the longest
// period and the fallback; the optional retention.keep_years_by_country picks
// a shorter one by the shop's country at uninstall time. An unknown or unset
// country takes keep_years, so an older till that ignores the map still
// over-retains and never under-retains.

func TestResolveKeepYears(t *testing.T) {
	m := map[string]int{"DE": 10, "TR": 5, "GB": 6, "*": 6}
	for _, c := range []struct {
		name    string
		keep    int
		byC     map[string]int
		country string
		want    int
	}{
		{"DE", 10, m, "DE", 10},
		{"TR", 10, m, "TR", 5},
		{"GB", 10, m, "GB", 6},
		{"FR falls to *", 10, m, "FR", 6},
		{"lower-case country is normalised", 10, m, "tr", 5},
		{"padded country is normalised", 10, m, " TR ", 5},
		{"unknown country without * takes keep_years", 10, map[string]int{"TR": 5}, "FR", 10},
		{"empty country takes the longest, not *", 10, m, "", 10},
		// Review 2026-12-01: a country that is not an ISO alpha-2 code is
		// unknown, not "any other country": "Germany" must never resolve to
		// "*" (6) for a German shop whose legal period is 10.
		{"free-text country takes the longest, not *", 10, m, "Germany", 10},
		{"locale-style country takes the longest", 10, m, "de-DE", 10},
		{"digits are not a country", 10, m, "49", 10},
		{"a literal * is not a country", 10, m, "*", 10},
		{"no map is today's behaviour", 10, nil, "TR", 10},
		{"empty map is today's behaviour", 10, map[string]int{}, "TR", 10},
		{"zero for a country means none", 6, map[string]int{"GB": 0}, "GB", 0},
	} {
		if got := resolveKeepYears(c.keep, c.byC, c.country); got != c.want {
			t.Errorf("%s: resolveKeepYears(%d, %v, %q) = %d, want %d", c.name, c.keep, c.byC, c.country, got, c.want)
		}
	}
}

func TestRetentionFromTree_ByCountry(t *testing.T) {
	base := t.TempDir()
	id := "com.test.c"
	write := func(v, body string) {
		d := filepath.Join(base, id, "versions", v)
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "manifest.json"), []byte(body), 0o644)
	}
	write("1.0.0", `{"id":"com.test.c","retention":{"keep_years":10,"keep_years_by_country":{"DE":10,"TR":5,"*":6},"reason_key":"r.new"}}`)
	// An older snapshot with the static 10 still wins: a snapshot can never shorten a period.
	write("0.9.0", `{"id":"com.test.c","retention":{"keep_years":10,"reason_key":"r.old"}}`)
	if y, _, err := retentionFromTree(base, id, "TR"); err != nil || y != 10 {
		t.Fatalf("with an older static-10 snapshot present TR = %d, want 10 (longest across manifests wins)", y)
	}
	if err := os.RemoveAll(filepath.Join(base, id, "versions", "0.9.0")); err != nil {
		t.Fatal(err)
	}
	for country, want := range map[string]int{"TR": 5, "DE": 10, "FR": 6, "": 10} {
		if y, r, err := retentionFromTree(base, id, country); err != nil || y != want || r != "r.new" {
			t.Errorf("country %q: got %d %q, want %d r.new", country, y, r, want)
		}
	}
}

// uninstallInCountry installs a retention-by-country fixture, sets the shop
// country, uninstalls and reports the clock/root for the delete checks.
func uninstallInCountry(t *testing.T, country, manifestRetention string) (id string, clk *lifecycleClock, root string) {
	t.Helper()
	db := managerTestDB(t)
	id = "com.test.logbook"
	base, clk, root := lifecycleFixture(t, id, 10, "plugins.retention.logbook")
	mf := `{"id":"` + id + `","name":"X","version":"1.0.0",` + manifestRetention + `}`
	if err := os.WriteFile(filepath.Join(base, id, "versions", "1.0.0", "manifest.json"), []byte(mf), 0o644); err != nil {
		t.Fatal(err)
	}
	seedInstalledPlugin(t, db, id, "LOGBOOK", "1.0.0", "none", true)
	if country != "" {
		if err := data.NewSettingsRepo(db).Set(context.Background(), "store.country", country); err != nil {
			t.Fatal(err)
		}
	}
	if err := UninstallPluginTree(context.Background(), db, base, id); err != nil {
		t.Fatal(err)
	}
	return id, clk, root
}

const logbookRetention = `"retention":{"keep_years":10,"keep_years_by_country":{"DE":10,"TR":5,"GB":6,"*":6},"reason_key":"plugins.retention.logbook"}`

func TestUninstall_UsesTheShopCountryPeriod(t *testing.T) {
	for _, c := range []struct {
		country string
		years   int
	}{{"TR", 5}, {"DE", 10}, {"GB", 6}, {"FR", 6}, {"", 10}, {"tr", 5}} {
		t.Run("country="+c.country, func(t *testing.T) {
			id, clk, _ := uninstallInCountry(t, c.country, logbookRetention)
			start := clk.t
			info, err := DataManager().RemovedInfo(id)
			if err != nil || !info.Retained {
				t.Fatalf("info=%+v err=%v, want retained", info, err)
			}
			// Retention counts from the end of the uninstall year: held through
			// 31 Dec of (year + N), released on 1 Jan of (year + N + 1).
			release := time.Date(start.Year()+c.years+1, time.January, 1, 0, 0, 0, 0, time.UTC)
			wantDate := release.Format("2006-01-02")
			clk.t = start.AddDate(c.years, 0, 1)
			err = DeletePluginDataNow(context.Background(), id)
			if !errors.Is(err, plugindb.ErrRetained) || !strings.Contains(err.Error(), "until "+wantDate) {
				t.Fatalf("%d y plus a day: %v, want ErrRetained until %s", c.years, err, wantDate)
			}
			clk.t = release.Add(-time.Second)
			if err := DeletePluginDataNow(context.Background(), id); !errors.Is(err, plugindb.ErrRetained) {
				t.Fatalf("31 Dec %d 23:59:59: %v, want ErrRetained", release.Year()-1, err)
			}
			clk.t = release
			if err := DeletePluginDataNow(context.Background(), id); err != nil {
				t.Fatalf("1 Jan %d: %v, want allowed", release.Year(), err)
			}
		})
	}
}

func TestUninstall_ManifestWithoutMapIsUnchanged(t *testing.T) {
	// Today's behaviour: keep_years alone, whatever the country.
	id, clk, _ := uninstallInCountry(t, "TR", `"retention":{"keep_years":10,"reason_key":"plugins.retention.logbook"}`)
	clk.t = clk.t.AddDate(9, 11, 0)
	if err := DeletePluginDataNow(context.Background(), id); !errors.Is(err, plugindb.ErrRetained) {
		t.Fatalf("no map, TR, 9y11m: %v, want ErrRetained (10 years)", err)
	}
}

func TestKeepYearsByCountry_SignedBytesAreDeterministicAndOmittedWhenAbsent(t *testing.T) {
	r := ManifestRetention{KeepYears: 10, KeepYearsByCountry: map[string]int{"TR": 5, "DE": 10, "*": 6}, ReasonKey: "k.r"}
	b1, _ := json.Marshal(r)
	b2, _ := json.Marshal(r)
	want := `{"keep_years":10,"reason_key":"k.r","keep_years_by_country":{"*":6,"DE":10,"TR":5}}`
	if string(b1) != want || string(b2) != want {
		t.Fatalf("canonical bytes:\n got  %s\n want %s", b1, want)
	}
	old, _ := json.Marshal(ManifestRetention{KeepYears: 10, ReasonKey: "k.r"})
	if strings.Contains(string(old), "by_country") {
		t.Fatalf("absent map must not appear (older signatures must keep verifying): %s", old)
	}
	_ = strconv.Itoa
	_ = time.Now
}
