package data

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func seedRestart(t *testing.T, db *sql.DB, id string, at time.Time, payload string) {
	t.Helper()
	var p any
	if payload != "NULL" {
		p = payload
	}
	if _, err := db.Exec(`INSERT INTO audit_log(id, actor_id, entity_type, entity_id, action, data_json, created_at) VALUES (?, NULL, 'settings', '-', 'till_restart', ?, ?)`,
		id, p, at.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func TestLastTillRestartSince_ReturnsNewest(t *testing.T) {
	db := newAuditTestDB(t)
	repo := NewPOSRepo(db)
	now := time.Now().UTC().Truncate(time.Second)
	seedRestart(t, db, "a", now.Add(-3*time.Hour), `{"mechanism":"in_process","platform":"windows"}`)
	seedRestart(t, db, "b", now.Add(-1*time.Hour), `{"mechanism":"reexec","platform":"linux"}`)
	got, ok, err := repo.LastTillRestartSince(context.Background(), now.Add(-24*time.Hour))
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if !got.At.Equal(now.Add(-1*time.Hour)) || got.Mechanism != "reexec" || got.Platform != "linux" {
		t.Fatalf("got %+v", got)
	}
}

func TestLastTillRestartSince_NoneIsNotFoundNoError(t *testing.T) {
	db := newAuditTestDB(t)
	repo := NewPOSRepo(db)
	now := time.Now().UTC()
	if err := repo.InsertAudit(context.Background(), nil, "", "settings", "-", "other_action", nil, now.Format(time.RFC3339), ""); err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertAudit(context.Background(), nil, "", "sale", "-", "till_restart", nil, now.Format(time.RFC3339), ""); err != nil {
		t.Fatal(err)
	}
	_, ok, err := repo.LastTillRestartSince(context.Background(), now.Add(-time.Hour))
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v, want not found", ok, err)
	}
}

func TestLastTillRestartSince_OlderThanSinceIgnored(t *testing.T) {
	db := newAuditTestDB(t)
	repo := NewPOSRepo(db)
	now := time.Now().UTC()
	seedRestart(t, db, "a", now.Add(-30*time.Hour), `{"mechanism":"reexec","platform":"linux"}`)
	_, ok, err := repo.LastTillRestartSince(context.Background(), now.Add(-24*time.Hour))
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestLastTillRestartSince_BadPayloadZeroValues(t *testing.T) {
	for _, payload := range []string{"NULL", "not json", `{"mechanism":5,"platform":["x"]}`} {
		db := newAuditTestDB(t)
		repo := NewPOSRepo(db)
		now := time.Now().UTC()
		seedRestart(t, db, "a", now.Add(-time.Minute), payload)
		got, ok, err := repo.LastTillRestartSince(context.Background(), now.Add(-time.Hour))
		if err != nil || !ok || got.Mechanism != "" || got.Platform != "" {
			t.Fatalf("payload %q: got %+v ok=%v err=%v", payload, got, ok, err)
		}
	}
}

func TestLastTillRestartSince_ClosedDBErrors(t *testing.T) {
	db := newAuditTestDB(t)
	repo := NewPOSRepo(db)
	db.Close()
	if _, _, err := repo.LastTillRestartSince(context.Background(), time.Now().Add(-time.Hour)); err == nil {
		t.Fatal("want error")
	}
}
