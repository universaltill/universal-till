package catalogpull

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7452: every uploaded change the cloud answered "conflict" is
// counted once, durably, in the same transaction that applies the answer.

func (h *pushHarness) conflictCount() int {
	h.t.Helper()
	n, _, err := data.NewSettingsRepo(h.db).CatalogConflicts(context.Background())
	if err != nil {
		h.t.Fatalf("CatalogConflicts: %v", err)
	}
	return n
}

func TestPushCountsEachConflictAnswerOnce(t *testing.T) {
	h := newPushHarness(t)
	var ids []string
	for i := 1; i <= 5; i++ {
		ids = append(ids, h.seedPulled(i, "Item", 250))
	}
	for i, id := range ids {
		if i < 3 { // the cloud changed these meanwhile: conflict
			h.myEdit("item", id, map[string]any{"price_minor": 300})
		}
		h.saveItem(data.ItemPatch{ID: id, PriceMinor: ptrTo(int64(280))})
	}
	p := h.push()
	if p.Conflicts != 3 || p.Accepted != 2 {
		t.Fatalf("push = %+v, want 3 conflicts and 2 accepted", p)
	}
	if got := h.conflictCount(); got != 3 {
		t.Fatalf("stored conflict count = %d, want 3 (accepted never count)", got)
	}
	if p := h.push(); p.Conflicts != 0 {
		t.Fatalf("empty outbox push = %+v", p)
	}
	if got := h.conflictCount(); got != 3 {
		t.Fatalf("count after an empty push = %d, want 3", got)
	}
}

// A lost answer re-sends the same change; the cloud answers it from its
// first verdict and the till counts it once, not once per attempt.
func TestPushConflictRetryDoesNotDoubleCount(t *testing.T) {
	h := newPushHarness(t)
	id := h.seedPulled(1, "Latte", 250)
	h.myEdit("item", id, map[string]any{"price_minor": 300})
	h.saveItem(data.ItemPatch{ID: id, PriceMinor: ptrTo(int64(280))})
	h.failUpload(true)
	if got := h.conflictCount(); got != 0 {
		t.Fatalf("count after a lost answer = %d, want 0 (nothing applied)", got)
	}
	if h.marks() == 0 {
		t.Fatal("the failed upload dropped the outbox mark")
	}
	if p := h.push(); p.Conflicts != 1 {
		t.Fatalf("retry push = %+v", p)
	}
	if got := h.conflictCount(); got != 1 {
		t.Fatalf("count after the retry = %d, want 1", got)
	}
	h.push()
	if got := h.conflictCount(); got != 1 {
		t.Fatalf("count after a further push = %d, want 1", got)
	}
}

func TestPushAcceptedAndRejectedNeverCount(t *testing.T) {
	h := newPushHarness(t)
	id := h.seedPulled(1, "Latte", 250)
	h.saveItem(data.ItemPatch{ID: id, PriceMinor: ptrTo(int64(280))})
	if p := h.push(); p.Accepted != 1 {
		t.Fatalf("push = %+v", p)
	}
	h.cloud.rejectNextCreate = true
	h.saveItem(data.ItemPatch{ID: "till-made-1", Create: true, Name: ptrTo("Scone"), PriceMinor: ptrTo(int64(300)), SKU: ptrTo("SC-1")})
	if p := h.push(); p.Rejected != 1 {
		t.Fatalf("push = %+v, want one rejected create", p)
	}
	if got := h.conflictCount(); got != 0 {
		t.Fatalf("count = %d, want 0", got)
	}
}

// More conflicts than one upload call carries: the push splits into several
// calls, and the stored count must equal the pushed total (each call adds its
// own conflicts; a cumulative res.Conflicts written per call would overcount).
func TestPushCountsConflictsAcrossSeveralCalls(t *testing.T) {
	h := newPushHarness(t)
	total := MaxChangesPerCall + 1
	var ids []string
	for i := 1; i <= total; i++ {
		ids = append(ids, h.seedPulled(i, "Item", 250))
	}
	for _, id := range ids {
		h.myEdit("item", id, map[string]any{"price_minor": 300})
		h.saveItem(data.ItemPatch{ID: id, PriceMinor: ptrTo(int64(280))})
	}
	p := h.push()
	if p.Conflicts != total {
		t.Fatalf("push = %+v, want %d conflicts", p, total)
	}
	if got := h.conflictCount(); got != total {
		t.Fatalf("stored conflict count = %d, want %d", got, total)
	}
}
