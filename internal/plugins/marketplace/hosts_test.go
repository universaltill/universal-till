package marketplace

import (
	"encoding/json"
	"testing"
)

// ut-docs#7769: a cloud-hosted listing is recognised from the catalogue's
// hosts, with the channel type as the fallback for an older catalogue or
// cached snapshot that lacks the field.
func TestPluginSummary_IsCloudHosted(t *testing.T) {
	cases := []struct {
		name string
		json string
		want bool
	}{
		{"hosts cloud", `{"id":"a","type":"channel","hosts":["cloud"]}`, true},
		{"hosts till", `{"id":"a","type":"payment","hosts":["till"]}`, false},
		{"hosts both", `{"id":"a","type":"payment","hosts":["till","cloud"]}`, false},
		{"no hosts, channel type", `{"id":"a","type":"channel"}`, true},
		{"no hosts, other type", `{"id":"a","type":"theme"}`, false},
		{"hosts till beats channel type", `{"id":"a","type":"channel","hosts":["till"]}`, false},
		{"snake canonical channel", `{"id":"a","canonical_type":"channel"}`, true},
	}
	for _, c := range cases {
		var p PluginSummary
		if err := json.Unmarshal([]byte(c.json), &p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := p.IsCloudHosted(); got != c.want {
			t.Errorf("%s: IsCloudHosted = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPluginSummary_ChannelKindAndSnapshotRoundTrip(t *testing.T) {
	var p PluginSummary
	if err := json.Unmarshal([]byte(`{"id":"a","type":"channel","hosts":["cloud"],"channel_kind":"web_shop"}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.ChannelKind != "web_shop" || len(p.Hosts) != 1 {
		t.Fatalf("decoded = %+v", p)
	}
	raw, err := json.Marshal(CatalogSnapshot{Plugins: []PluginSummary{p}})
	if err != nil {
		t.Fatal(err)
	}
	var back CatalogSnapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Plugins[0]; got.ChannelKind != "web_shop" || !got.IsCloudHosted() {
		t.Fatalf("snapshot lost the fields: %+v", got)
	}
	// An old snapshot written before the field existed still decodes.
	var old CatalogSnapshot
	if err := json.Unmarshal([]byte(`{"plugins":[{"id":"s","canonical_type":"channel"}]}`), &old); err != nil {
		t.Fatal(err)
	}
	if !old.Plugins[0].IsCloudHosted() {
		t.Error("old snapshot of a channel listing must read as cloud")
	}
}
