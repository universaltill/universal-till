package data

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

func TestRecordProgressCountsPerVersion_7241(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	r := NewPluginHandoverRepo(d.DB)
	ctx := context.Background()
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	count := func() int {
		var n int
		if err := d.DB.QueryRow(`SELECT progress_count FROM plugin_handover WHERE plugin_id='p'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := 0; i < 3; i++ {
		if err := r.RecordProgress(ctx, "p", "1.0.0", now, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := count(), 3; got != want {
		t.Fatalf("progress_count for 1.0.0 = %d, want %d", got, want)
	}
	if err := r.RecordProgress(ctx, "p", "1.1.0", now, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, want := count(), 1; got != want {
		t.Fatalf("progress_count for 1.1.0 = %d, want %d", got, want)
	}
}
