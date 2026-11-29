package tseshell

import (
	"strings"
	"sync"
	"testing"
)

type fakeProvider struct {
	mu   sync.Mutex
	path string
}

func (f *fakeProvider) ResolveTseVolume() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.path
}
func (f *fakeProvider) set(p string) { f.mu.Lock(); f.path = p; f.mu.Unlock() }

type fakeDev struct{ removed int }

func (d *fakeDev) NotifyCardRemoved() { d.removed++ }

func reset(t *testing.T) {
	t.Helper()
	Reset()
	t.Cleanup(Reset)
}

func TestDefaultIsOffAndInert(t *testing.T) {
	reset(t)
	p := &fakeProvider{path: "/storage/ABCD-1234/Android/data/com.universaltill.pos/files"}
	SetProvider(p)
	if Enabled() {
		t.Fatal("flag must default OFF")
	}
	VolumeChanged()
	if path, ok := CardPath(); ok || path != "" {
		t.Fatalf("OFF must not expose a path, got %q %v", path, ok)
	}
	d := &fakeDev{}
	Bind(d)
	CardRemoved()
	if d.removed != 0 {
		t.Fatal("OFF must not drive the device")
	}
	if got := DiagnosticsLine(); got != "tseshell enabled=false" {
		t.Fatalf("got %q", got)
	}
}

func TestVolumeChanged_RecordsValidatedPath(t *testing.T) {
	reset(t)
	SetEnabled(true)
	p := &fakeProvider{path: "/storage/ABCD-1234/Android/data/com.universaltill.pos/files"}
	SetProvider(p)
	VolumeChanged()
	got, ok := CardPath()
	if !ok || got != p.path {
		t.Fatalf("got %q %v", got, ok)
	}
}

func TestVolumeChanged_RejectsUnsafePaths(t *testing.T) {
	for _, bad := range []string{"", "relative/dir", "/storage/x/../../etc", "/a/./b", "/storage/x\x00", "/storage//x"} {
		reset(t)
		SetEnabled(true)
		SetProvider(&fakeProvider{path: bad})
		VolumeChanged()
		if path, ok := CardPath(); ok {
			t.Fatalf("%q accepted as %q", bad, path)
		}
	}
}

func TestVolumeChanged_NoProviderIsNoCard(t *testing.T) {
	reset(t)
	SetEnabled(true)
	VolumeChanged()
	if _, ok := CardPath(); ok {
		t.Fatal("no provider, no card")
	}
}

func TestCardRemoved_FailsTheDeviceClosedAndForgetsThePath(t *testing.T) {
	reset(t)
	SetEnabled(true)
	p := &fakeProvider{path: "/storage/AB/Android/data/x/files"}
	SetProvider(p)
	d := &fakeDev{}
	Bind(d)
	VolumeChanged()
	CardRemoved()
	if d.removed != 1 {
		t.Fatalf("device notified %d times, want 1", d.removed)
	}
	if _, ok := CardPath(); ok {
		t.Fatal("path must be forgotten after removal")
	}
	// A later broadcast while the card is still gone must not resurrect it
	// before the provider says so.
	p.set("")
	VolumeChanged()
	if _, ok := CardPath(); ok {
		t.Fatal("still no card")
	}
}

func TestVolumeChanged_PathGoneOrChangedIsARemoval(t *testing.T) {
	reset(t)
	SetEnabled(true)
	p := &fakeProvider{path: "/storage/AB/Android/data/x/files"}
	SetProvider(p)
	d := &fakeDev{}
	Bind(d)
	VolumeChanged()
	p.set("") // unmounted without an eject event
	VolumeChanged()
	if d.removed != 1 {
		t.Fatalf("gone path: removed=%d", d.removed)
	}
	p.set("/storage/AB/Android/data/x/files")
	VolumeChanged() // re-attached: no removal, path available again
	if d.removed != 1 {
		t.Fatalf("reattach must not notify, removed=%d", d.removed)
	}
	p.set("/storage/CD/Android/data/x/files") // a different card swapped in
	VolumeChanged()
	if d.removed != 2 {
		t.Fatalf("changed path must close the old card: removed=%d", d.removed)
	}
	if got, _ := CardPath(); got != p.path {
		t.Fatalf("got %q", got)
	}
}

func TestVolumeChanged_SamePathIsIdempotent(t *testing.T) {
	reset(t)
	SetEnabled(true)
	p := &fakeProvider{path: "/storage/AB/Android/data/x/files"}
	SetProvider(p)
	d := &fakeDev{}
	Bind(d)
	VolumeChanged()
	VolumeChanged()
	if d.removed != 0 {
		t.Fatal("same path twice is not a removal")
	}
}

func TestDiagnosticsLine_NeverCarriesThePathOrAClaim(t *testing.T) {
	reset(t)
	SetEnabled(true)
	SetProvider(&fakeProvider{path: "/storage/AB/Android/data/x/files"})
	VolumeChanged()
	line := DiagnosticsLine()
	if !strings.Contains(line, "enabled=true") || !strings.Contains(line, "card=present") {
		t.Fatalf("got %q", line)
	}
	if strings.Contains(line, "/storage") || strings.Contains(strings.ToLower(line), "tse ready") {
		t.Fatalf("line leaks or claims: %q", line)
	}
	CardRemoved()
	if got := DiagnosticsLine(); !strings.Contains(got, "card=removed") {
		t.Fatalf("got %q", got)
	}
}
