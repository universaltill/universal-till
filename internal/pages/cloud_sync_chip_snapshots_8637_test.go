package pages

import (
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8637 (ADR-0270 section 4): when a plugin snapshot has not reached
// the cloud (refused, or waiting longer than the grace), the cloud sync chip
// says so. A status chip, never a modal; selling is not affected.

func TestCloudSyncChip_SaysWhenQueuedDataIsNotReachingTheCloud(t *testing.T) {
	mux, d := chipMux(t)
	setLast(t, d, 30*time.Second)
	repo := data.NewCloudSnapshotRepo(d.Db)
	now := time.Now().UTC()

	// Just queued: nothing to say yet.
	if _, _, err := repo.Put(t.Context(), "com.test.one", "feed", []byte(`{"n":1}`), now); err != nil {
		t.Fatal(err)
	}
	body := getAs(mux, "/ui/cloud-sync-chip", &mgrUser).Body.String()
	if strings.Contains(body, "waiting to reach the cloud") || !strings.Contains(body, "is-fresh") {
		t.Fatalf("a fresh queue row changed the chip: %s", body)
	}

	// Refused by the cloud: the chip turns amber and says so.
	if err := repo.MarkRefused(t.Context(), "com.test.one", "feed", 1, "invalid_request", now, time.Time{}); err != nil {
		t.Fatal(err)
	}
	body = getAs(mux, "/ui/cloud-sync-chip", &cashUser).Body.String()
	for _, want := range []string{"is-stale", "Some updates are waiting to reach the cloud", `data-testid="sb-cloud-sync-result"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	if strings.Contains(body, "invalid_request") || strings.Contains(body, "com.test.one") {
		t.Errorf("the chip shows a code or a plugin id: %s", body)
	}
	// Independent review 2026-12-23 D: data the cloud turned down (400/413)
	// is never sent again until the add-on has new data, so the hint must
	// not promise that the till keeps trying.
	if strings.Contains(body, "keeps trying") || !strings.Contains(body, "new data") {
		t.Errorf("the hint must say refused data waits for new data, not that the till keeps trying: %s", body)
	}

	// Sent: back to normal.
	if _, _, err := repo.Put(t.Context(), "com.test.one", "feed", []byte(`{"n":2}`), now); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkSent(t.Context(), "com.test.one", "feed", 2, now); err != nil {
		t.Fatal(err)
	}
	body = getAs(mux, "/ui/cloud-sync-chip", &mgrUser).Body.String()
	if strings.Contains(body, "waiting to reach the cloud") || !strings.Contains(body, "is-fresh") {
		t.Fatalf("the chip did not clear: %s", body)
	}
}

func TestCloudSyncChip_OldUnsentQueueRowCounts(t *testing.T) {
	mux, d := chipMux(t)
	setLast(t, d, 30*time.Second)
	if _, _, err := data.NewCloudSnapshotRepo(d.Db).Put(t.Context(), "com.test.one", "feed", []byte(`{"n":1}`), time.Now().UTC().Add(-cloudSnapshotOverdueAfter-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if body := getAs(mux, "/ui/cloud-sync-chip", &mgrUser).Body.String(); !strings.Contains(body, "Some updates are waiting to reach the cloud") {
		t.Fatalf("an old unsent row is not shown: %s", body)
	}
}
