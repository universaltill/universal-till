//go:build tsecryptovision && tsesim

package pages

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
)

// The handlers, not only the helpers: with a German phrase in the locale files
// the warning screen prints it, the start POST accepts it and the English one,
// and refuses anything else. Reverting either handler line to the English
// constant fails this test.
func TestSigningDevice_AckPhraseShownAndAcceptedLocalised(t *testing.T) {
	e := newSDEnv(t)
	const dePhrase = "KEINE WIEDERHERSTELLUNG"
	dir := t.TempDir()
	en, err := os.ReadFile(filepath.Join("web", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "en.json"), en, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "de.json"), []byte(`{"`+sdAckPhraseKey+`": "`+dePhrase+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	i18n, err := config.NewI18n(dir, "en")
	if err != nil {
		t.Fatal(err)
	}
	restore := httpx.SnapshotStateForTests()
	t.Cleanup(restore)
	httpx.InitI18n(i18n, "en")

	page := e.do(t, http.MethodGet, "/ui/fiscal/device/setup?lang=de", nil, true)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "<strong>"+dePhrase+"</strong>") {
		t.Fatalf("German warning screen must print %q: %d %.400s", dePhrase, page.Code, page.Body.String())
	}
	if strings.Contains(page.Body.String(), "<strong>"+sdAckPhrase+"</strong>") {
		t.Fatalf("German warning screen still prints the English constant")
	}
	if rec := e.do(t, http.MethodPost, "/api/fiscal/device/setup/start?lang=de", url.Values{"ack": {"nicht das"}}, true); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong phrase: %d, want 422", rec.Code)
	}
	if rec := e.do(t, http.MethodPost, "/api/fiscal/device/setup/start?lang=de", url.Values{"ack": {"keine wiederherstellung"}}, true); rec.Code != 200 {
		t.Fatalf("the phrase on screen was refused: %d %.300s", rec.Code, rec.Body.String())
	}
	// English page: the German phrase is not the phrase on screen there.
	e2 := e.do(t, http.MethodGet, "/ui/fiscal/device/setup", nil, true)
	if !strings.Contains(e2.Body.String(), "<strong>"+sdAckPhrase+"</strong>") {
		t.Fatalf("English warning screen must print %q", sdAckPhrase)
	}
}
