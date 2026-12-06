package issuereport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/actiontrail"
)

func readMetaRaw(t *testing.T, id string) map[string]json.RawMessage {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(PendingDir, id, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSaveIncludeActivityWritesTrail(t *testing.T) {
	withTempPendingDir(t)
	// The ring is process-wide; a unique route proves this entry reached the bundle.
	route := "/ui/x-" + t.Name()
	actiontrail.Record(actiontrail.Entry{At: time.Now().UTC(), Method: "GET", Route: route, Kind: "page", Status: 200})
	id, err := SaveReport(SaveInput{Note: "n", IncludeActivity: true})
	if err != nil {
		t.Fatal(err)
	}
	m := readMetaRaw(t, id)
	raw, ok := m["action_trail"]
	if !ok || !strings.Contains(string(raw), route) {
		t.Fatalf("action_trail missing: %v", m)
	}
	bs, _ := Pending()
	if n := len(bs[0].Meta.ActionTrail); n == 0 || bs[0].Meta.ActionTrail[n-1].Route != route {
		t.Fatalf("meta trail = %+v", bs[0].Meta.ActionTrail)
	}
}

func TestSaveWithoutActivityOmitsKey(t *testing.T) {
	withTempPendingDir(t)
	actiontrail.Record(actiontrail.Entry{Route: "/ui/x"})
	id, err := SaveReport(SaveInput{Note: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := readMetaRaw(t, id)["action_trail"]; ok {
		t.Fatal("action_trail present when not included")
	}
}

func TestOldMetaRoundTripHasNoTrail(t *testing.T) {
	old := `{"id":"a","note":"n","locale":"","logs":null,"created_at":"2026-01-01T00:00:00Z"}`
	var m Meta
	if err := json.Unmarshal([]byte(old), &m); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(m)
	if strings.Contains(string(out), "action_trail") {
		t.Fatalf("round trip added key: %s", out)
	}
}
