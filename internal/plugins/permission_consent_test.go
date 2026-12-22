package plugins

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"errors"
	"reflect"
	"testing"
)

// ut-docs#8631: an update that would newly grant a permission waits for a
// manager's approval; nothing changes until then.

func consentFixture(t *testing.T) (*sql.DB, ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	db := openMarketplaceInstallerDB(t)
	t.Cleanup(func() { db.Close() })
	installAIManifest(t, db, pub, priv, "1.0.0", []string{"view:sales", "storage"})
	return db, pub, priv
}

func installedVersion(t *testing.T, db *sql.DB, id string) string {
	t.Helper()
	var v string
	if err := db.QueryRow(`SELECT version FROM plugins WHERE id = ?`, id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPermissionConsent_AddedPermissionHoldsTheUpdate(t *testing.T) {
	db, pub, priv := consentFixture(t)
	err := tryInstallAIManifest(t, db, pub, priv, "1.1.0", []string{"view:sales", "storage", "events:receive"})
	var ce *PermissionConsentError
	if !errors.As(err, &ce) || !errors.Is(err, ErrPermissionConsentRequired) {
		t.Fatalf("err = %v, want a PermissionConsentError", err)
	}
	if !reflect.DeepEqual(ce.Added, []string{"events:receive"}) || ce.Version != "1.1.0" {
		t.Fatalf("consent error %+v, want events:receive for 1.1.0", ce)
	}
	if v := installedVersion(t, db, "com.test.aiagent"); v != "1.0.0" {
		t.Fatalf("version = %s after a held update, want 1.0.0", v)
	}
	if got := grantedPerms(t, db, "com.test.aiagent"); len(got) != 2 || got["events:receive"] {
		t.Fatalf("grants after a held update: %v, want only the old two", got)
	}
}

func TestPermissionConsent_ConsentGrantsExactlyTheNewSetAndIsAudited(t *testing.T) {
	db, pub, priv := consentFixture(t)
	perms := []string{"view:sales", "storage", "events:receive", "http:lan"}

	// Approving only one of two added permissions is not enough.
	if err := tryInstallAIManifest(t, db, pub, priv, "1.1.0", perms, "events:receive"); !errors.Is(err, ErrPermissionConsentRequired) {
		t.Fatalf("partial consent err = %v, want consent required", err)
	}
	if err := tryInstallAIManifest(t, db, pub, priv, "1.1.0", perms, "events:receive", "http:lan"); err != nil {
		t.Fatal(err)
	}
	got := grantedPerms(t, db, "com.test.aiagent")
	for _, p := range []string{"view:sales", "storage", "events:receive", "http:lan"} {
		if !got[p] {
			t.Errorf("%s not granted after consent: %v", p, got)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND action = 'plugin_update_permissions_approved'`, "com.test.aiagent").Scan(&n); err != nil || n != 1 {
		t.Fatalf("approval audit entries = %d (%v), want 1", n, err)
	}
}

func TestPermissionConsent_ReducedOrSameSetUpdatesWithoutAPrompt(t *testing.T) {
	db, pub, priv := consentFixture(t)
	if err := tryInstallAIManifest(t, db, pub, priv, "1.1.0", []string{"view:sales", "storage"}); err != nil {
		t.Fatalf("same set: %v", err)
	}
	if err := tryInstallAIManifest(t, db, pub, priv, "1.2.0", []string{"storage"}); err != nil {
		t.Fatalf("reduced set: %v", err)
	}
	if v := installedVersion(t, db, "com.test.aiagent"); v != "1.2.0" {
		t.Fatalf("version = %s, want 1.2.0", v)
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'plugin_update_permissions_approved'`).Scan(&n)
	if n != 0 {
		t.Fatalf("approval audited %d times without an added permission", n)
	}
}

// A permission that installs ungranted widens nothing, so it is no prompt.
func TestPermissionConsent_UngrantedAdditionNeedsNoConsent(t *testing.T) {
	db, pub, priv := consentFixture(t)
	if err := tryInstallAIManifest(t, db, pub, priv, "1.1.0", []string{"view:sales", "storage", "ai.tools.write:catalog"}); err != nil {
		t.Fatalf("ungranted addition held the update: %v", err)
	}
	if got := grantedPerms(t, db, "com.test.aiagent"); got["ai.tools.write:catalog"] {
		t.Fatal("an ungranted permission was granted")
	}
}

func TestPermissionConsent_FreshInstallNeedsNone(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	db := openMarketplaceInstallerDB(t)
	defer db.Close()
	if err := tryInstallAIManifest(t, db, pub, priv, "1.0.0", []string{"view:sales", "events:receive"}); err != nil {
		t.Fatal(err)
	}
}

func TestPermissionConsent_PreApprovedReplicaSync(t *testing.T) {
	m := &Manifest{ID: "x", Permissions: []string{"storage", "events:receive"}}
	added := permissionsNeedingConsent(m, map[string]bool{"storage": true}, nil, true)
	if !reflect.DeepEqual(added, []string{"events:receive"}) {
		t.Fatalf("added = %v", added)
	}
	if got := permissionsNeedingConsent(m, map[string]bool{"storage": true}, errors.New("read"), true); got != nil {
		t.Fatalf("an unreadable permission list asked for consent: %v", got)
	}
	_ = context.Background()
}
