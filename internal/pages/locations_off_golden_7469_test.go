package pages

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
)

// ut-docs#7469: with locations.address_enabled off, GET /locations is
// byte-identical to the page before the address feature. The golden was
// captured from the pre-change template (origin/main acf0f2b9e); build
// stamps are normalised. Regenerate only for an intended change to the page:
// UT_UPDATE_GOLDEN=1.
var (
	reLocGoldenVer   = regexp.MustCompile(`\?v=[0-9a-zA-Z._-]+`)
	reLocGoldenShell = regexp.MustCompile(`(name="ut-shell" content=")[^"]*"`)
)

func TestLocationsPage_OffRenderIsByteIdentical_7469(t *testing.T) {
	mux, _ := newLocationsTestMux(t)
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/locations", nil), auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /locations = %d", rec.Code)
	}
	got := reLocGoldenShell.ReplaceAll(reLocGoldenVer.ReplaceAll(rec.Body.Bytes(), []byte("?v=X")), []byte(`${1}X"`))
	const golden = "internal/pages/testdata/locations_off_7469.golden.html"
	if os.Getenv("UT_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Fatalf("the off render differs from the pre-change page (%d vs %d bytes); first diff near byte %d", len(got), len(want), firstDiff(want, got))
	}
}

func firstDiff(a, b []byte) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}
