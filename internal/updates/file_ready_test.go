package updates

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// ut-docs#8981: v0.46.3 was published before its Mac file was built, and Mac
// tills offered it. A release is offered only with this till's own file.

const ownFile = "till-0.2.0-mine.pkg"

func stubReleaseFiles(t *testing.T, names ...string) {
	t.Helper()
	old := releaseFiles
	t.Cleanup(func() { releaseFiles = old })
	SetReleaseFiles(func(version string) []string {
		if version != "0.2.0" {
			t.Errorf("asked for the files of %q, want 0.2.0 (no v)", version)
		}
		return names
	})
}

func TestCheckNow_OfferedOnlyWithThisTillsFile(t *testing.T) {
	const other = `{"name":"till-0.2.0-other.pkg","state":"uploaded"}`
	for _, c := range []struct {
		name, assets string
		files        []string
		ready        bool
	}{
		{"the file is there", `[` + other + `,{"name":"` + ownFile + `","state":"uploaded"}]`, []string{ownFile}, true},
		{"only other systems' files", `[` + other + `]`, []string{ownFile}, false},
		{"no files at all", `[]`, []string{ownFile}, false},
		{"still being uploaded", `[{"name":"` + ownFile + `","state":"starter"}]`, []string{ownFile}, false},
		{"a mirror without states", `[{"name":"` + ownFile + `"}]`, []string{ownFile}, true},
		{"a longer name is another file", `[{"name":"` + ownFile + `.sig","state":"uploaded"}]`, []string{ownFile}, false},
		{"either of two files is enough", `[` + other + `]`, []string{ownFile, "till-0.2.0-other.pkg"}, true},
		{"no file is known for this till", `[` + other + `]`, nil, true},
		{"a mirror that lists no files", `null`, []string{ownFile}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetState(t)
			stubReleaseFiles(t, c.files...)
			withCheckServer(t, "0.1.2", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"u","assets":` + c.assets + `}`))
			})
			got := CheckNow(context.Background())
			if got.Available != c.ready || got.NotReady == c.ready || got.Latest != "0.2.0" {
				t.Fatalf("CheckNow = %+v, want Available=%v NotReady=%v Latest=0.2.0", got, c.ready, !c.ready)
			}
		})
	}
}

// A system the releases have no file for (32-bit Linux on ARM, an Intel Mac)
// is told so. "Not ready yet" would never come true, whatever the list says.
func TestCheckNow_NoFileForThisSystem(t *testing.T) {
	for _, assets := range []string{`[]`, `[{"name":"till-0.2.0-other.pkg"}]`, `null`} {
		resetState(t)
		stubReleaseFiles(t)
		SetReleaseFiles(func(string) []string { return []string{} })
		withCheckServer(t, "0.1.2", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"u","assets":` + assets + `}`))
		})
		got := CheckNow(context.Background())
		if !got.NoFile || got.Available || got.NotReady || got.Latest != "0.2.0" {
			t.Errorf("assets %s: CheckNow = %+v, want only NoFile", assets, got)
		}
		if next := nextCheckIn(got); next != 24*time.Hour {
			t.Errorf("next check in %s, want 24h: nothing is about to arrive", next)
		}
	}
}

// "Not ready" is only for a release this till would otherwise be offered.
func TestCheckNow_NotReadyOnlyForAnOfferableRelease(t *testing.T) {
	for _, c := range []struct {
		name, running string
		heldBack      bool
	}{
		{"same version", "0.2.0", false},
		{"older release", "0.3.0", false},
		{"test build", "0.0.0-6955", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetState(t)
			stubReleaseFiles(t, ownFile)
			withCheckServer(t, c.running, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"u","assets":[]}`))
			})
			got := CheckNow(context.Background())
			if got.Available || got.NotReady || got.NoFile || got.HeldBack != c.heldBack {
				t.Fatalf("CheckNow = %+v, want neither available nor not-ready, HeldBack=%v", got, c.heldBack)
			}
		})
	}
}

// The file usually follows within the hour: do not wait a day to see it.
func TestNextCheckIn(t *testing.T) {
	if got := nextCheckIn(Status{Latest: "0.2.0", NotReady: true}); got != time.Hour {
		t.Errorf("file not ready: next check in %s, want 1h", got)
	}
	if got := nextCheckIn(Status{Latest: "0.2.0", Available: true}); got != 24*time.Hour {
		t.Errorf("offered: next check in %s, want 24h", got)
	}
}
