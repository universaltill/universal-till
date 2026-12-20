package cloudsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A set_catalog_image for an item that the catalogue pull has not brought yet
// must wait, not fail for good: tick applies directives BEFORE the pull, so a
// gallery imported from a sales channel (queued by the cloud in the same
// moment as its item) always met an item that was "not on this till" and the
// cloud recorded the failure (images-1220).
func TestApplySetCatalogImage_ItemNotPulledYetStaysPending(t *testing.T) {
	notYetSeen.Clear()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	notYetNow = func() time.Time { return now }
	t.Cleanup(func() { notYetNow = time.Now; notYetSeen.Clear() })

	calls := 0
	hooks := Hooks{SetCatalogImage: func(ctx context.Context, img CatalogImage) (string, error) {
		calls++
		return "", NotOnTillYet("item i9 is not on this till")
	}}
	d := directive{ID: "dir-1", Type: "set_catalog_image", Payload: map[string]any{"entity": "item", "id": "i9", "clear": true}}

	status, msg := apply(context.Background(), d, hooks)
	if status != statusRetry || msg != "item i9 is not on this till" {
		t.Fatalf("first delivery: %q %q, want retry", status, msg)
	}
	now = now.Add(notYetGrace - time.Minute)
	if status, _ := apply(context.Background(), d, hooks); status != statusRetry {
		t.Fatalf("inside the grace window: %q, want retry", status)
	}
	// An item that never arrives (deleted meanwhile) must not stay pending for
	// ever: it would count against the cloud's pending ceiling.
	now = now.Add(2 * time.Minute)
	status, msg = apply(context.Background(), d, hooks)
	if status != "failed" || msg != "item i9 is not on this till" {
		t.Fatalf("after the grace window: %q %q, want failed", status, msg)
	}
	if calls != 3 {
		t.Fatalf("hook ran %d times", calls)
	}
}

func TestApplySetCatalogImage_OtherErrorsStayFinal(t *testing.T) {
	notYetSeen.Clear()
	hooks := Hooks{SetCatalogImage: func(ctx context.Context, img CatalogImage) (string, error) {
		return "", errors.New("the image from the cloud could not be read as a PNG or JPEG")
	}}
	d := directive{ID: "dir-2", Type: "set_catalog_image", Payload: map[string]any{"entity": "item", "id": "i1", "clear": true}}
	if status, _ := apply(context.Background(), d, hooks); status != "failed" {
		t.Fatalf("status %q, want failed", status)
	}
}

func TestApplySetCatalogImage_ArrivalAfterWaitApplies(t *testing.T) {
	notYetSeen.Clear()
	t.Cleanup(notYetSeen.Clear)
	here := false
	hooks := Hooks{SetCatalogImage: func(ctx context.Context, img CatalogImage) (string, error) {
		if !here {
			return "", NotOnTillYet("item i1 is not on this till")
		}
		return "images removed from item Apple", nil
	}}
	d := directive{ID: "dir-3", Type: "set_catalog_image", Payload: map[string]any{"entity": "item", "id": "i1", "clear": true}}
	if status, _ := apply(context.Background(), d, hooks); status != statusRetry {
		t.Fatalf("before the pull: %q", status)
	}
	here = true
	if status, msg := apply(context.Background(), d, hooks); status != "applied" || msg != "images removed from item Apple" {
		t.Fatalf("after the pull: %q %q", status, msg)
	}
	if _, ok := notYetSeen.Load("dir-3"); ok {
		t.Fatal("an applied directive left its first-seen mark behind")
	}
}
