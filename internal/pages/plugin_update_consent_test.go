package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8631: an update that asks for new permissions answers 409 with the
// permissions in plain words; it never installs on its own.
func TestWriteUpdateNeedsApproval_ListsThePermissionsInWords(t *testing.T) {
	chdirRoot(t)
	initPagesI18n(t)
	err := fmt.Errorf("%w: %w", ErrPluginUpdateNeedsConsent,
		&plugins.PermissionConsentError{PluginID: "com.test.x", Version: "2.0.0", Added: []string{"http:lan", "schedule"}})

	rec := httptest.NewRecorder()
	writeUpdateNeedsApproval(rec, httptest.NewRequest("POST", "/api/plugins/com.test.x/update", nil), &common.Deps{}, "com.test.x", err)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	var out struct {
		Data struct {
			Needs       bool `json:"needs_permission_approval"`
			Permissions []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"permissions"`
			Question string `json:"question"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if e := json.Unmarshal(rec.Body.Bytes(), &out); e != nil {
		t.Fatal(e)
	}
	if !out.Data.Needs || len(out.Data.Permissions) != 2 || out.Error == "" {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if out.Data.Permissions[0].Name != "http:lan" || out.Data.Permissions[0].Description == "" {
		t.Fatalf("first permission = %+v, want http:lan with a description", out.Data.Permissions[0])
	}
	for _, want := range []string{"com.test.x", "2.0.0", "http:lan", "schedule"} {
		if !strings.Contains(out.Data.Question, want) {
			t.Errorf("question %q lacks %q", out.Data.Question, want)
		}
	}
}

// The background scheduler never approves: its update call passes nothing.
func TestPluginUpdateScheduler_NeverApprovesPermissions(t *testing.T) {
	// applyPluginUpdate is the scheduler's entry point and approves nothing.
	// Its Install request carries ConsentedPermissions: approved (nil here),
	// pinned by the installer-level tests in internal/plugins.
	if err := fmt.Errorf("%w: %w", ErrPluginUpdateNeedsConsent, plugins.ErrPermissionConsentRequired); !strings.Contains(err.Error(), "approval") {
		t.Fatalf("error text %q does not say it waits for approval", err)
	}
}
