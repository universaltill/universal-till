package cloudsync

import (
	"database/sql"
	"strings"
	"testing"
)

// After a handover the old main till sends the days on which it was the main
// till, and no others (ut-docs#8977).
func TestDayRecords_AFormerMainTillSendsItsOwnDays(t *testing.T) {
	set := func(t *testing.T, d *sql.DB, kv ...string) {
		t.Helper()
		for i := 0; i < len(kv); i += 2 {
			if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, kv[i], kv[i+1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	own := []map[string]string{{"from": daysAgo(5), "to": daysAgo(0)}}
	for name, c := range map[string]struct {
		kv   []string
		own  []map[string]string
		want string
	}{
		// The day of the handover goes at once: soon the till may be wiped.
		"not joined yet":      {nil, own, daysAgo(4) + " " + daysAgo(0)},
		"follows in place":    {[]string{"sync.primary_url", "http://main", "sync.was_main_device_id", "dev-1", "marketplace.device_id", "dev-1"}, own, daysAgo(4) + " " + daysAgo(0)},
		"the time is over":    {[]string{"sync.primary_url", "http://main", "sync.was_main_device_id", "dev-1", "marketplace.device_id", "dev-1"}, nil, ""},
		"a copy of the main":  {[]string{"sync.primary_url", "http://main", "marketplace.device_id", "dev-1"}, own, ""},
		"another till's mark": {[]string{"sync.primary_url", "http://main", "sync.was_main_device_id", "dev-2", "marketplace.device_id", "dev-1"}, own, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cl, d, push := dayFixture(t, true)
			cl.ownDays = c.own
			signedSale(t, d, "before", daysAgo(9))
			signedSale(t, d, "mine", daysAgo(4))
			signedSale(t, d, "last", daysAgo(0))
			set(t, d, c.kv...)
			push()
			var got []string
			for _, p := range cl.posts {
				got = append(got, p.Period[:10])
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("sent %v, want %q", got, c.want)
			}
		})
	}
}
