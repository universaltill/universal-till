package auth

import (
	"context"
	"database/sql"
	"testing"
)

// ADR-0063 amendment 1 / Fable review T1-T3, T21: a row with role payee never
// logs in, elevates or resolves a session, whatever its other columns say.

func seedForcedPayee(t *testing.T, db *sql.DB, id, pin string) {
	t.Helper()
	// Forced: active, with a PIN hash, role payee (a hand-edited or restored DB,
	// an older build). Raw SQL on purpose: no write path can make this row.
	hash, err := HashPIN(pin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, username, display_name, role, is_active, pin_hash) VALUES (?, ?, ?, 'payee', 1, ?)`,
		id, "payee:"+id, id, hash); err != nil {
		t.Fatal(err)
	}
}

func TestPayeeForcedActive_LoginRefused_T1(t *testing.T) {
	db := openAuthTestDB(t)
	svc := NewService(db)
	seedForcedPayee(t, db, "p1", "4242")
	if _, _, err := svc.Login(context.Background(), "4242"); err != ErrInvalidPIN {
		t.Fatalf("Login with a payee's PIN: err = %v, want ErrInvalidPIN", err)
	}
}

func TestPayeeForcedActive_AuthorizeManagerRefused_T2(t *testing.T) {
	db := openAuthTestDB(t)
	svc := NewService(db)
	seedForcedPayee(t, db, "p1", "4242")
	if _, err := svc.AuthorizeManager(context.Background(), "4242"); err != ErrInvalidPIN {
		t.Fatalf("AuthorizeManager with a payee's PIN: err = %v, want ErrInvalidPIN", err)
	}
}

func TestPayeeForcedActive_SessionNotResolved_T3(t *testing.T) {
	db := openAuthTestDB(t)
	svc := NewService(db)
	seedForcedPayee(t, db, "p1", "4242")
	tok, err := svc.CreateSession(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := svc.Resolve(context.Background(), tok); ok {
		t.Fatalf("a payee session must not resolve: %+v", u)
	}
}

func TestPayeesDoNotCountAsLoginCapable_FirstBootStillOffered_T21(t *testing.T) {
	db := openAuthTestDB(t)
	svc := NewService(db)
	seedForcedPayee(t, db, "p1", "4242")
	first, err := svc.NeedsFirstBoot(context.Background())
	if err != nil || !first {
		t.Fatalf("NeedsFirstBoot = %v, %v; want true (payees are not operators)", first, err)
	}
}
