package httpx

import (
	"html/template"
	"testing"
)

func TestBdihostEscapesAndIsolatesTheHost(t *testing.T) {
	f := baseFuncs["bdihost"].(func(string, string) template.HTML)
	if got := string(f("Go to a.b.com <x> now", "a.b.com")); got != "Go to <bdi>a.b.com</bdi> &lt;x&gt; now" {
		t.Errorf("got %q", got)
	}
	if got := string(f("abc", "")); got != "abc" {
		t.Errorf("empty host must leave the sentence alone, got %q", got)
	}
}
