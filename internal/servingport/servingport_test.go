package servingport

import "testing"

func TestSetServing(t *testing.T) {
	if Serving() != 0 {
		t.Fatalf("Serving() = %d before Set, want 0", Serving())
	}
	Set("not an address")
	Set("127.0.0.1:80") // privileged: ignored
	if Serving() != 0 {
		t.Fatalf("Serving() = %d after bad input, want 0", Serving())
	}
	Set("0.0.0.0:18090")
	if Serving() != 18090 {
		t.Fatalf("Serving() = %d, want 18090", Serving())
	}
}
