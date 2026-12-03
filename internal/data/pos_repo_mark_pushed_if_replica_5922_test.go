package data

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A promoted till must be told so even when there is nothing to write, so
// the push tick stops POSTing later sub-batches (ut-docs#5922).
func TestMarkSalesPushedIfReplica_EmptyWriteStillGuards_5922(t *testing.T) {
	d := openMigratedDB(t, "markpushed-empty-5922.db")
	err := NewPOSRepo(d.DB).MarkSalesPushedIfReplica(context.Background(), nil, time.Now(), nil)
	if !errors.Is(err, ErrNotReplica) {
		t.Fatalf("err = %v, want ErrNotReplica on a till without sync.primary_url", err)
	}
}
