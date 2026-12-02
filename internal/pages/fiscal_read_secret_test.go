package pages

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// readSecret hands the value over as a tse.Secret and leaves no copy in the
// parsed forms, whether it came in the body or (wrongly) in the query string,
// so no later reader (template, redirect, log line) can see it.
func TestReadSecret_ScrubsTheValueFromEveryParsedForm(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/fiscal/device/export?admin_pin=11112222", strings.NewReader(url.Values{"admin_pin": {" 12345678 "}, "other": {"keep"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s := readSecret(r, "admin_pin")
	if string(s.Reveal()) != "12345678" {
		t.Fatalf("the secret must carry the trimmed form value, got %d bytes", s.Len())
	}
	for name, vals := range map[string]url.Values{"PostForm": r.PostForm, "Form": r.Form} {
		if _, ok := vals["admin_pin"]; ok {
			t.Errorf("%s still holds admin_pin", name)
		}
		for k, v := range vals {
			if strings.Contains(k+strings.Join(v, ","), "12345678") {
				t.Errorf("%s leaks the secret under %q", name, k)
			}
		}
	}
	if r.PostForm.Get("other") != "keep" {
		t.Fatal("other fields must be untouched")
	}
}
