package pos

import "testing"

// A plugin's per-line ref names one line: picking the same (plugin, ref)
// again while that line is in the basket adds nothing, so a double tap on an
// overlay suggestion never charges a service twice. Removing the line makes
// the ref free again. Another plugin's equal ref is a different line.
func TestScanRefLine_SameRefOncePerBasket(t *testing.T) {
	s := NewServiceWithResolver(Config{}, refTestResolver())
	if _, ok := s.ScanRefLine("SVC", 1, "com.example.page", "visit:1:0"); !ok {
		t.Fatal("first ref line not added")
	}
	b, ok := s.ScanRefLine("SVC", 1, "com.example.page", "visit:1:0")
	if !ok {
		t.Fatal("a repeated pick must report the line as there (ok), not as unknown")
	}
	if len(b.Lines) != 1 || b.Lines[0].Qty != 1 {
		t.Fatalf("lines = %+v, want the one line at qty 1", b.Lines)
	}
	// another plugin may use the same ref text: its own line
	if b, _ = s.ScanRefLine("SVC", 1, "com.example.other", "visit:1:0"); len(b.Lines) != 2 {
		t.Fatalf("another plugin's ref: lines = %d, want 2", len(b.Lines))
	}
	// removed from the basket: the same ref adds again
	s.RemoveLine(b.Lines[0].LineKey)
	if b, _ = s.ScanRefLine("SVC", 1, "com.example.page", "visit:1:0"); len(b.Lines) != 2 {
		t.Fatalf("after removal: lines = %d, want 2", len(b.Lines))
	}
	if !s.HasPluginRef("com.example.page", "visit:1:0") || s.HasPluginRef("com.example.page", "visit:1:1") {
		t.Fatal("HasPluginRef does not match the basket")
	}
}
