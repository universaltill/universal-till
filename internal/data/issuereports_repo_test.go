package data

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

func openIssueReportsTestDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, "issuereports.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// SaveSent + ListSent round-trip: rows come back newest-captured first, with
// every field intact — the /my-reports page renders straight from this.
func TestIssueReportsSaveSentListSentRoundTrip(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()

	older := SentReport{
		ID:         "rep-older",
		Note:       "printer jammed",
		CapturedAt: time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC),
		HadAudio:   true,
		ImageCount: 2,
		Status:     "sent",
	}
	newer := SentReport{
		ID:         "rep-newer",
		Note:       "screen froze",
		CapturedAt: time.Date(2026, 8, 7, 15, 30, 0, 0, time.UTC),
		HadVideo:   true,
		Status:     "sent",
	}
	if err := repo.SaveSent(ctx, older); err != nil {
		t.Fatalf("SaveSent older: %v", err)
	}
	if err := repo.SaveSent(ctx, newer); err != nil {
		t.Fatalf("SaveSent newer: %v", err)
	}

	got, err := repo.ListSent(ctx, 10)
	if err != nil {
		t.Fatalf("ListSent: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListSent returned %d rows, want 2", len(got))
	}
	if got[0].ID != "rep-newer" || got[1].ID != "rep-older" {
		t.Fatalf("order = [%s, %s], want newest-captured first [rep-newer, rep-older]", got[0].ID, got[1].ID)
	}
	if got[0].Note != "screen froze" || !got[0].HadVideo || got[0].HadAudio || got[0].ImageCount != 0 {
		t.Fatalf("newer row fields wrong: %+v", got[0])
	}
	if !got[0].CapturedAt.Equal(newer.CapturedAt) {
		t.Fatalf("newer CapturedAt = %v, want %v", got[0].CapturedAt, newer.CapturedAt)
	}
	if got[1].Note != "printer jammed" || !got[1].HadAudio || got[1].HadVideo || got[1].ImageCount != 2 {
		t.Fatalf("older row fields wrong: %+v", got[1])
	}
	if got[0].Status != "sent" || got[1].Status != "sent" {
		t.Fatalf("statuses = %q/%q, want sent/sent", got[0].Status, got[1].Status)
	}
	if got[0].GithubIssueURL != "" || got[0].LastSyncedAt.Valid {
		t.Fatalf("fresh row must have no github url / last_synced_at: %+v", got[0])
	}
}

// ListSent honors its limit against the same newest-first ordering.
func TestIssueReportsListSentLimit(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()
	for i, id := range []string{"a", "b", "c"} {
		if err := repo.SaveSent(ctx, SentReport{
			ID:         id,
			CapturedAt: time.Date(2026, 8, 1+i, 0, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatalf("SaveSent %s: %v", id, err)
		}
	}
	got, err := repo.ListSent(ctx, 2)
	if err != nil {
		t.Fatalf("ListSent: %v", err)
	}
	if len(got) != 2 || got[0].ID != "c" || got[1].ID != "b" {
		t.Fatalf("limited list wrong: %+v", got)
	}
}

// Saving the same id twice must upsert (update in place), never duplicate —
// the upload loop can legitimately re-run for a bundle whose Discard failed.
func TestIssueReportsSaveSentUpsertsById(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()

	rec := SentReport{
		ID:         "rep-1",
		Note:       "first note",
		CapturedAt: time.Date(2026, 8, 5, 10, 0, 0, 0, time.UTC),
	}
	if err := repo.SaveSent(ctx, rec); err != nil {
		t.Fatalf("SaveSent first: %v", err)
	}
	rec.Note = "second note"
	rec.ImageCount = 3
	if err := repo.SaveSent(ctx, rec); err != nil {
		t.Fatalf("SaveSent second: %v", err)
	}

	got, err := repo.ListSent(ctx, 10)
	if err != nil {
		t.Fatalf("ListSent: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d rows after re-save of the same id, want 1", len(got))
	}
	if got[0].Note != "second note" || got[0].ImageCount != 3 {
		t.Fatalf("re-save did not update the row: %+v", got[0])
	}
}

// A record saved without a status defaults to "sent" — the caller shouldn't
// have to know the local-only sentinel value.
func TestIssueReportsSaveSentDefaultsStatus(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()
	if err := repo.SaveSent(ctx, SentReport{
		ID:         "rep-nostatus",
		CapturedAt: time.Date(2026, 8, 5, 10, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("SaveSent: %v", err)
	}
	got, err := repo.ListSent(ctx, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("ListSent: %v (%d rows)", err, len(got))
	}
	if got[0].Status != "sent" {
		t.Fatalf("status = %q, want the %q default", got[0].Status, "sent")
	}
}

// UpdateStatus updates exactly the addressed row and stamps last_synced_at.
func TestIssueReportsUpdateStatusUpdatesRightRow(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()
	for i, id := range []string{"rep-1", "rep-2"} {
		if err := repo.SaveSent(ctx, SentReport{
			ID:         id,
			CapturedAt: time.Date(2026, 8, 1+i, 0, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatalf("SaveSent %s: %v", id, err)
		}
	}

	if err := repo.UpdateStatus(ctx, "rep-1", "filed", "https://github.com/universaltill/ut-docs/issues/999", ""); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}

	got, err := repo.ListSent(ctx, 10)
	if err != nil {
		t.Fatalf("ListSent: %v", err)
	}
	byID := map[string]SentReport{}
	for _, r := range got {
		byID[r.ID] = r
	}
	if byID["rep-1"].Status != "filed" || byID["rep-1"].GithubIssueURL != "https://github.com/universaltill/ut-docs/issues/999" {
		t.Fatalf("rep-1 not updated: %+v", byID["rep-1"])
	}
	if !byID["rep-1"].LastSyncedAt.Valid {
		t.Fatalf("rep-1 last_synced_at not stamped: %+v", byID["rep-1"])
	}
	if byID["rep-2"].Status != "sent" || byID["rep-2"].GithubIssueURL != "" || byID["rep-2"].LastSyncedAt.Valid {
		t.Fatalf("rep-2 must be untouched: %+v", byID["rep-2"])
	}
}

// github_issue_url is external input from the cloud, rendered on
// /my-reports as a trusted-looking "View on GitHub" link (independent
// review, ut-docs#348). Only a real github.com URL may be persisted; a
// lookalike/arbitrary URL is dropped rather than stored and rendered.
func TestIssueReportsUpdateStatusRejectsNonGithubURL(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()
	if err := repo.SaveSent(ctx, SentReport{ID: "rep-x", CapturedAt: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatalf("SaveSent: %v", err)
	}

	if err := repo.UpdateStatus(ctx, "rep-x", "filed", "https://evil.example/looks-legit", ""); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}

	got, err := repo.ListSent(ctx, 10)
	if err != nil {
		t.Fatalf("ListSent: %v", err)
	}
	if got[0].GithubIssueURL != "" {
		t.Fatalf("non-github URL must be dropped, got %q", got[0].GithubIssueURL)
	}
	if got[0].Status != "filed" {
		t.Fatalf("status must still update even when the URL is rejected, got %q", got[0].Status)
	}

	// A real github.com URL is untouched.
	if err := repo.UpdateStatus(ctx, "rep-x", "filed", "https://github.com/universaltill/ut-docs/issues/999", ""); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	got, err = repo.ListSent(ctx, 10)
	if err != nil {
		t.Fatalf("ListSent: %v", err)
	}
	if got[0].GithubIssueURL != "https://github.com/universaltill/ut-docs/issues/999" {
		t.Fatalf("real github URL must be kept, got %q", got[0].GithubIssueURL)
	}
}

// A status pull can reference a report id this till never retained (predates
// the feature, or was purged) — that is NOT an error, just a no-op.
func TestIssueReportsUpdateStatusUnknownIdIsNoop(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	if err := repo.UpdateStatus(context.Background(), "never-seen", "filed", "", ""); err != nil {
		t.Fatalf("UpdateStatus on an unknown id must be a silent no-op, got: %v", err)
	}
}

// CountSent backs the /my-reports "N more not shown" notice (ut-docs#445) —
// it must reflect the TRUE row count, not whatever a capped ListSent
// happens to return.
func TestIssueReportsCountSentEmpty(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	got, err := repo.CountSent(context.Background())
	if err != nil {
		t.Fatalf("CountSent: %v", err)
	}
	if got != 0 {
		t.Fatalf("CountSent on an empty table = %d, want 0", got)
	}
}

func TestIssueReportsCountSentMatchesRowCount(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()
	const n = 5
	for i := 0; i < n; i++ {
		if err := repo.SaveSent(ctx, SentReport{
			ID:         fmt.Sprintf("rep-%d", i),
			CapturedAt: time.Date(2026, 8, 1+i, 0, 0, 0, 0, time.UTC),
			Status:     "sent",
		}); err != nil {
			t.Fatalf("SaveSent %d: %v", i, err)
		}
	}

	got, err := repo.CountSent(ctx)
	if err != nil {
		t.Fatalf("CountSent: %v", err)
	}
	if got != n {
		t.Fatalf("CountSent = %d, want %d", got, n)
	}

	// When N is within ListSent's own row limit, the two must agree exactly.
	listed, err := repo.ListSent(ctx, n+5)
	if err != nil {
		t.Fatalf("ListSent: %v", err)
	}
	if len(listed) != got {
		t.Fatalf("len(ListSent) = %d, CountSent = %d — must match when rowLimit >= N", len(listed), got)
	}
}

// ut-docs#1652: the filed TICKET's own state rides alongside the delivery
// status, on the same cloud sync tick, and comes back out of ListSent.
func TestIssueReportsUpdateStatusStoresGithubIssueState(t *testing.T) {
	ctx := context.Background()
	repo := NewIssueReportsRepo(openIssueReportsTestDB(t).DB)
	if err := repo.SaveSent(ctx, SentReport{ID: "rep-1", Note: "n", CapturedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateStatus(ctx, "rep-1", "filed",
		"https://github.com/universaltill/ut-docs/issues/999", "closed_not_planned"); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.ListSent(ctx, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListSent: %v (%d rows)", err, len(rows))
	}
	if rows[0].GithubIssueState != "closed_not_planned" {
		t.Fatalf("GithubIssueState = %q, want %q", rows[0].GithubIssueState, "closed_not_planned")
	}
	// The delivery status is a separate axis and must be untouched — pending
	// and failing rows still key off it.
	if rows[0].Status != "filed" {
		t.Fatalf("Status = %q, want %q", rows[0].Status, "filed")
	}
}

// A ticket state this build has no translation for must never be persisted:
// it would be picked up as a translation key on the next render. Same
// posture as the non-GitHub-URL rejection above — drop the bad value, keep
// the rest of the update.
func TestIssueReportsUpdateStatusDropsUnknownGithubIssueState(t *testing.T) {
	ctx := context.Background()
	repo := NewIssueReportsRepo(openIssueReportsTestDB(t).DB)
	if err := repo.SaveSent(ctx, SentReport{ID: "rep-1", Note: "n", CapturedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateStatus(ctx, "rep-1", "filed",
		"https://github.com/universaltill/ut-docs/issues/999", "some-future-state"); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.ListSent(ctx, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListSent: %v (%d rows)", err, len(rows))
	}
	if rows[0].GithubIssueState != "" {
		t.Fatalf("GithubIssueState = %q, want it dropped to empty", rows[0].GithubIssueState)
	}
	// The rest of the update still lands — one unrecognised field must not
	// cost the status refresh it arrived with.
	if rows[0].Status != "filed" || rows[0].GithubIssueURL == "" {
		t.Fatalf("the rest of the update was lost: %+v", rows[0])
	}
}

// An older cloud sends no state at all. That must leave the row showing its
// delivery status, not blank an already-known ticket state... and, more to
// the point, not error.
func TestIssueReportsUpdateStatusEmptyGithubIssueStateIsFine(t *testing.T) {
	ctx := context.Background()
	repo := NewIssueReportsRepo(openIssueReportsTestDB(t).DB)
	if err := repo.SaveSent(ctx, SentReport{ID: "rep-1", Note: "n", CapturedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateStatus(ctx, "rep-1", "filed", "", ""); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.ListSent(ctx, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListSent: %v (%d rows)", err, len(rows))
	}
	if rows[0].GithubIssueState != "" {
		t.Fatalf("GithubIssueState = %q, want empty", rows[0].GithubIssueState)
	}
}

// HasOpen (ut-docs#7617): true while any retained report can still change
// state on the cloud; false for the three final shapes (cloud-discarded,
// ticket closed_completed, ticket closed_not_planned) and for an empty table.
func TestIssueReportsHasOpen(t *testing.T) {
	d := openIssueReportsTestDB(t)
	repo := NewIssueReportsRepo(d.DB)
	ctx := context.Background()
	at := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	if got, err := repo.HasOpen(ctx); err != nil || got {
		t.Fatalf("empty table: HasOpen = %v, %v; want false, nil", got, err)
	}
	final := []struct{ id, status, state string }{
		{"r-discarded", "discarded", ""},
		{"r-done", "filed", "closed_completed"},
		{"r-wontfix", "filed", "closed_not_planned"},
	}
	for _, f := range final {
		if err := repo.SaveSent(ctx, SentReport{ID: f.id, CapturedAt: at}); err != nil {
			t.Fatalf("save %s: %v", f.id, err)
		}
		if err := repo.UpdateStatus(ctx, f.id, f.status, "", f.state); err != nil {
			t.Fatalf("update %s: %v", f.id, err)
		}
	}
	if got, _ := repo.HasOpen(ctx); got {
		t.Fatal("only final rows (discarded, closed_completed, closed_not_planned): HasOpen = true, want false")
	}

	// Open shape 1: freshly sent, status "sent", no cloud answer yet.
	if err := repo.SaveSent(ctx, SentReport{ID: "r-sent", CapturedAt: at}); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.HasOpen(ctx); !got {
		t.Fatal("a status-sent row: HasOpen = false, want true")
	}
	// Open shape 2: filed, ticket state open.
	if err := repo.UpdateStatus(ctx, "r-sent", "filed", "", "open"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.HasOpen(ctx); !got {
		t.Fatal("a filed/open row: HasOpen = false, want true")
	}
	if err := repo.UpdateStatus(ctx, "r-sent", "filed", "", "closed_completed"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.HasOpen(ctx); got {
		t.Fatal("after the ticket closed: HasOpen = true, want false")
	}
}
