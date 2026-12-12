package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8123: the session user is the settings-history actor.
func TestWithUserStampsSettingActor(t *testing.T) {
	r := WithUser(httptest.NewRequest("GET", "/", nil), User{ID: "u7", Role: "manager"})
	c := data.SettingChangeFromContext(r.Context())
	if c.ActorRole != "manager" || c.ActorRef != "u7" || c.Source != data.SettingSourceUser {
		t.Fatalf("change context = %+v", c)
	}
}
