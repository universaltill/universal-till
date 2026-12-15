package marketplace

import (
	"strings"
	"testing"
)

// ut-docs#7996: ReadErrorCode reads only the error code of a cloud error
// envelope, from a bounded body, and never anything hostile.
func TestReadErrorCode(t *testing.T) {
	pad := strings.Repeat(" ", 8<<10)
	cases := []struct {
		name string
		body string
		want string
	}{
		{"valid envelope", `{"data":null,"error":{"code":"bundle_unavailable","message":"no file"}}`, "bundle_unavailable"},
		{"html", `<html><body>Blocked by proxy</body></html>`, ""},
		{"empty", ``, ""},
		{"empty object", `{}`, ""},
		{"null error", `{"error":null}`, ""},
		{"oversized body", `{"error":{"code":"bundle_unavailable"}}` + pad, ""},
		{"code with spaces", `{"error":{"code":"bundle unavailable"}}`, ""},
		{"code with newline", `{"error":{"code":"bundle\nunavailable"}}`, ""},
		{"uppercase code", `{"error":{"code":"Bundle_Unavailable"}}`, ""},
		{"65 char code", `{"error":{"code":"` + strings.Repeat("a", 65) + `"}}`, ""},
		{"64 char code", `{"error":{"code":"` + strings.Repeat("a", 64) + `"}}`, strings.Repeat("a", 64)},
		{"empty code", `{"error":{"code":""}}`, ""},
	}
	for _, tc := range cases {
		if got := ReadErrorCode(strings.NewReader(tc.body)); got != tc.want {
			t.Errorf("%s: ReadErrorCode = %q, want %q", tc.name, got, tc.want)
		}
	}
}
