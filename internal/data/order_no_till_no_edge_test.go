package data

import (
	"context"
	"testing"
)

// Tester edge cases for ut-docs#8210.

func TestNextOfflineDisplayNo_StoredGarbageFallsBackToLegacy(t *testing.T) {
	for _, v := range []string{"abc", "1", "0", "-3", "10000", "", "5x"} {
		t.Run("v_"+v, func(t *testing.T) {
			dbx := newPOSLifecycleTestDB(t)
			setRestoreSetting(t, dbx, "sync.receipt_prefix", "M1a2b3c4d-")
			setRestoreSetting(t, dbx, OrderNoTillNoKey, v)
			got := offlineNo(t, dbx)
			twin := newPOSLifecycleTestDB(t)
			setRestoreSetting(t, twin, "sync.receipt_prefix", "M1a2b3c4d-")
			want, err := twin.repo.NextDisplayNo(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("stored %q: got %q, want legacy %q", v, got, want)
			}
		})
	}
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, "sync.receipt_prefix", "")
	setRestoreSetting(t, dbx, OrderNoTillNoKey, " 7 ")
	if got := offlineNo(t, dbx); got != "G1" {
		t.Fatalf("padded 7: got %q, want G1", got)
	}
}

func TestGrantOrderNoTillNo_MaxTillNoReached(t *testing.T) {
	r, exec := grantDB(t, "grant-max.db")
	exec(`INSERT INTO settings (key, value) VALUES (?, '9999')`, TillNoHighWaterSettingsKey)
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('m','M','x','additional','M1a2b3c4d-')`)
	n, err := r.GrantOrderNoTillNo(context.Background(), "m")
	if err == nil || n != 0 {
		t.Fatalf("got %d, %v; want an error at the cap", n, err)
	}
	var c int
	_ = r.db.QueryRow(`SELECT COUNT(*) FROM number_series WHERE kind = 'order_till_no'`).Scan(&c)
	if c != 0 || hwOf(t, r) != "9999" {
		t.Fatalf("rows %d, hw %q after a refused grant", c, hwOf(t, r))
	}
	// 9998 -> exactly 9999 is still allowed.
	exec(`UPDATE settings SET value = '9998' WHERE key = ?`, TillNoHighWaterSettingsKey)
	if n, err := r.GrantOrderNoTillNo(context.Background(), "m"); err != nil || n != 9999 {
		t.Fatalf("got %d, %v; want 9999", n, err)
	}
}

func TestGrantOrderNoTillNo_UnknownTillErrors(t *testing.T) {
	r, _ := grantDB(t, "grant-unknown.db")
	if n, err := r.GrantOrderNoTillNo(context.Background(), "nope"); err == nil || n != 0 {
		t.Fatalf("got %d, %v; want an error", n, err)
	}
}

func TestGrantOrderNoTillNo_FirstTillPrefixGetsGrant(t *testing.T) {
	r, exec := grantDB(t, "grant-one.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('o','O','x','additional','1-'), ('e','E','y','additional','')`)
	for _, id := range []string{"o", "e"} {
		if n, err := r.GrantOrderNoTillNo(context.Background(), id); err != nil || n < 2 {
			t.Fatalf("%s: got %d, %v; want >= 2", id, n, err)
		}
	}
}

// The MAX(last) floor: a high-water mark that went back down (an older admin
// bundle restored) still never hands a granted number out twice.
func TestGrantOrderNoTillNo_HighWaterLoweredStillDistinct(t *testing.T) {
	r, exec := grantDB(t, "grant-hwlow.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('a','A','x','additional','M1a2b3c4d-'), ('b','B','y','additional','Maabbccdd-')`)
	ctx := context.Background()
	a, err := r.GrantOrderNoTillNo(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE settings SET value = '1' WHERE key = ?`, TillNoHighWaterSettingsKey)
	b, err := r.GrantOrderNoTillNo(ctx, "b")
	if err != nil || b <= a {
		t.Fatalf("second grant %d after first %d with hw lowered, %v", b, a, err)
	}
}
