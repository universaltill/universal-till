package httpx

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
)

// ut-docs#7831: base.html's <body data-ut-operator> is an opaque marker of
// who is signed in; bugreport-draft.js binds the draft to it.
func TestOperatorMarker(t *testing.T) {
	anon := httptest.NewRequest(http.MethodGet, "/", nil)
	a := httptest.NewRequest(http.MethodGet, "/", nil)
	a = a.WithContext(auth.WithSessionKey(a.Context(), "token-a"))
	b := httptest.NewRequest(http.MethodGet, "/", nil)
	b = b.WithContext(auth.WithSessionKey(b.Context(), "token-b"))

	if got := OperatorMarker(anon); got != "anon" || OperatorMarker(nil) != "anon" {
		t.Fatalf("no session must give the constant %q, got %q", "anon", got)
	}
	ma, mb := OperatorMarker(a), OperatorMarker(b)
	if ma == "anon" || ma == mb || ma != OperatorMarker(a) {
		t.Fatalf("markers must be stable per session and differ between sessions: %q %q", ma, mb)
	}
	if strings.Contains(ma, "token-a") {
		t.Fatalf("marker must not carry the session token: %q", ma)
	}
}

func TestWithHelpHref_BindsOperatorMarker(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r = r.WithContext(auth.WithSessionKey(r.Context(), "token-a"))
	out := withHelpHref(FuncsFor("en"), r)
	tpl := template.Must(template.New("x").Funcs(out).Parse(`{{ operatormarker }}`))
	var sb strings.Builder
	if err := tpl.Execute(&sb, nil); err != nil {
		t.Fatal(err)
	}
	if sb.String() != OperatorMarker(r) {
		t.Fatalf("got %q want %q", sb.String(), OperatorMarker(r))
	}
}
