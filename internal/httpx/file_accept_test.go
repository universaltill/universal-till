package httpx

import "testing"

func TestAnyFileAccept_OnlyOnIOS(t *testing.T) {
	orig := fileAcceptGOOS
	t.Cleanup(func() { fileAcceptGOOS = orig })
	for goos, want := range map[string][2]string{
		"ios":     {"application/octet-stream", "image/*,application/octet-stream"},
		"android": {"", ""}, "linux": {"", ""}, "darwin": {"", ""}, "windows": {"", ""},
	} {
		fileAcceptGOOS = goos
		if got := [2]string{anyFileAccept(""), anyFileAccept("image/*")}; got != want {
			t.Errorf("%s: %q, want %q", goos, got, want)
		}
	}
}
