package pages

import "testing"

func TestReasonKeyForStateNotReported(t *testing.T) {
	if got := reasonKeyFor("unknown", "state_not_reported"); got != "tap.reason.state_not_reported" {
		t.Fatalf("got %q", got)
	}
	if got := reasonKeyFor("unknown", ""); got != "card_reader.reason.unknown" {
		t.Fatalf("a check that failed keeps its own line, got %q", got)
	}
}
