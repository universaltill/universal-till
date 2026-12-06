package actiontrail

import (
	"strings"
	"testing"
)

func TestSanitizeID(t *testing.T) {
	cases := map[string]string{
		"item-12345":             "item-#",
		"pay btn":                "paybtn",
		`a"b'c`:                  "abc",
		"é-ü-btn":                "--btn",
		"":                       "",
		"   ":                    "",
		strings.Repeat("a", 100): strings.Repeat("a", 48),
	}
	for in, want := range cases {
		if got := sanitizeID(in); got != want {
			t.Errorf("sanitizeID(%q) = %q, want %q", in, got, want)
		}
	}
}

func maxEntry() Entry {
	return Entry{Method: strings.Repeat("M", 300), Route: strings.Repeat("/r", 400), Kind: "call", Status: 599, DurMS: 99999999,
		Trigger: strings.Repeat("t", 300), TriggerName: strings.Repeat("n", 300), LAN: true}
}

func TestLineMaxBytes(t *testing.T) {
	if n := len(maxEntry().Line()); n > MaxLineBytes {
		t.Fatalf("line %d bytes > %d", n, MaxLineBytes)
	}
}

func TestTrailMaxBytes(t *testing.T) {
	total := 0
	for i := 0; i < Cap; i++ {
		total += len(maxEntry().Line()) + 1
	}
	if total > 16*1024 {
		t.Fatalf("trail %d bytes > 16 KiB", total)
	}
}

func TestLineShape(t *testing.T) {
	e := Entry{Method: "GET", Route: "/ui/x/{id}", Kind: "page", Status: 200, DurMS: 34, Trigger: "pay-btn", TriggerName: "tender", LAN: true}
	want := "page GET /ui/x/{id} -> 200 34ms trigger=pay-btn name=tender lan"
	if got := e.Line(); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
