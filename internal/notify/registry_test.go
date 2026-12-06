package notify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// Guard 2 of ut-docs#6386 (ADR-0193 decision 10): the registry is the only
// door. Every kind's message keys exist in en.json and en.meta.json, every
// target is registered, every permission is real, and only cloud.join may
// raise the Dot.

func loadKeys(t *testing.T, rel string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

// checkKinds returns one message per problem. Pure, so a fixture can prove it
// fails.
func checkKinds(ks []Kind, locale, meta map[string]bool, targets map[string]Target, actions map[string]bool) []string {
	var p []string
	for _, k := range ks {
		if strings.HasPrefix(k.Name, "test.") {
			continue
		}
		if k.Source != SourceCloudNotice {
			var keys []string
			if k.TitleKey == "" || k.BodyKey == "" {
				p = append(p, k.Name+": title and body key stems are required")
			}
			keys = append(keys, k.TitleKey)
			if len(k.Variants) == 0 {
				keys = append(keys, k.BodyKey)
			}
			for _, v := range k.Variants {
				keys = append(keys, k.BodyKey+"."+v)
			}
			for _, key := range keys {
				if key == "" {
					continue
				}
				if !locale[key] {
					p = append(p, k.Name+": key "+key+" missing from en.json")
				}
				if !meta[key] {
					p = append(p, k.Name+": key "+key+" missing from en.meta.json")
				}
			}
		}
		for _, tg := range k.Targets {
			if _, ok := targets[tg]; !ok {
				p = append(p, k.Name+": target "+tg+" is not in Targets()")
			}
		}
		if k.Permission == "" {
			p = append(p, k.Name+": Permission is empty")
		} else if k.Permission != ViewPermission && !actions[k.Permission] {
			p = append(p, k.Name+": permission "+k.Permission+" is not a seeded permission action")
		}
		if k.Dot && k.Name != "cloud.join" {
			p = append(p, k.Name+": only cloud.join may set Dot")
		}
		if k.Source == SourcePlugin && k.MaxSeverity.rank() > SevImportant.rank() {
			p = append(p, k.Name+": plugin kinds are capped at important")
		}
		if k.Severity.rank() > k.MaxSeverity.rank() {
			p = append(p, k.Name+": default severity above MaxSeverity")
		}
	}
	return p
}

func migratedActions(t *testing.T) map[string]bool {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.DB.Query(`SELECT action FROM permission_actions`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		out[a] = true
	}
	return out
}

func TestRegistry_EveryKindIsComplete(t *testing.T) {
	locale := loadKeys(t, "web/locales/en.json")
	meta := loadKeys(t, "web/i18n-meta/en.meta.json")
	if problems := checkKinds(Kinds(), locale, meta, Targets(), migratedActions(t)); len(problems) > 0 {
		t.Fatalf("registry problems:\n%s", strings.Join(problems, "\n"))
	}
	for _, want := range []string{KindCloudNotice, KindUpdateAvailable, KindUpdateReleaseNotes, KindUpdatePlugins} {
		if _, ok := Lookup(want); !ok {
			t.Fatalf("batch-1 kind %s is not registered", want)
		}
	}
}

func TestCheckKinds_FailsOnAKindMissingItsBodyKey(t *testing.T) {
	k := Kind{Name: "fix.kind", Source: SourceSystem, Severity: SevInfo, MaxSeverity: SevInfo,
		TitleKey: "fix.title", BodyKey: "fix.body", Targets: []string{"nope"}, Permission: ViewPermission, Dismissible: true}
	loc := map[string]bool{"fix.title": true}
	meta := map[string]bool{"fix.title": true}
	got := checkKinds([]Kind{k}, loc, meta, map[string]Target{}, map[string]bool{})
	joined := strings.Join(got, "|")
	for _, want := range []string{"key fix.body missing from en.json", "key fix.body missing from en.meta.json", "target nope is not in Targets()"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("problems %q lack %q", joined, want)
		}
	}
	dot := Kind{Name: "fix.dot", Source: SourcePlugin, Severity: SevInfo, MaxSeverity: SevCritical, TitleKey: "a", BodyKey: "b", Permission: "ghost", Dot: true}
	joined = strings.Join(checkKinds([]Kind{dot}, map[string]bool{"a": true, "b": true}, map[string]bool{"a": true, "b": true}, nil, map[string]bool{}), "|")
	for _, want := range []string{"only cloud.join may set Dot", "capped at important", "permission ghost is not a seeded"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("problems %q lack %q", joined, want)
		}
	}
}

func TestValidate_TargetsAndSeverity(t *testing.T) {
	cases := []struct {
		name string
		it   Item
		ok   bool
	}{
		{"default", Item{Kind: KindUpdateAvailable, Key: "1.0.0"}, true},
		{"target override", Item{Kind: KindUpdateAvailable, Key: "1.0.0", Target: "help.updates"}, true},
		{"target not in kind", Item{Kind: KindUpdateAvailable, Key: "1.0.0", Target: "settings.about"}, false},
		{"severity above cap", Item{Kind: KindUpdateAvailable, Key: "1.0.0", Severity: SevCritical}, false},
		{"pin not allowed", Item{Kind: KindUpdateAvailable, Key: "1.0.0", Pinned: true}, false},
		{"target params without pattern", Item{Kind: KindUpdateAvailable, Key: "1.0.0", TargetParams: map[string]string{"a": "b"}}, false},
		{"key too long", Item{Kind: KindUpdateAvailable, Key: strings.Repeat("a", 65)}, false},
		{"plugins default", Item{Kind: KindUpdatePlugins, Key: "p0123456789abcdef", Variant: "install"}, true},
		{"plugins joined target", Item{Kind: KindUpdatePlugins, Key: "p0123456789abcdef", Variant: "from_main", Target: "settings.tills_others"}, true},
		{"plugins foreign target", Item{Kind: KindUpdatePlugins, Key: "p0123456789abcdef", Target: "settings.update"}, false},
		{"plugins bad variant", Item{Kind: KindUpdatePlugins, Key: "p0123456789abcdef", Variant: "nope"}, false},
	}
	for _, c := range cases {
		_, err := Validate(c.it)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestHref_HostileInputsAreRefused(t *testing.T) {
	if h, ok := Href("settings.update", nil); !ok || h != "/settings#settings-update" {
		t.Fatalf("Href(settings.update) = %q,%v, want /settings#settings-update", h, ok)
	}
	if h, ok := Href("settings.tills_others", nil); !ok || h != "/settings#settings-tills-others" {
		t.Fatalf("Href(settings.tills_others) = %q,%v", h, ok)
	}
	if h, ok := Href("help.updates", nil); !ok || h != "/help/updates" {
		t.Fatalf("Href(help.updates) = %q,%v", h, ok)
	}
	for _, key := range []string{"nope", "javascript:alert(1)", "//evil.example", "https://evil.example"} {
		if h, ok := Href(key, nil); ok {
			t.Errorf("Href(%q) = %q, want refused", key, h)
		}
	}
	if _, ok := Href("settings.update", map[string]string{"a": "b"}); ok {
		t.Error("params on a target without a pattern must be refused")
	}
	for _, p := range []string{"javascript:alert(1)", "data:text/html,x", "//evil.example", `/\evil.example`, "https://evil.example", "/settings/../x", "/settings\r\nX: y"} {
		if safePath(p) {
			t.Errorf("safePath(%q) = true, want false", p)
		}
	}
	SetAvailable("plugins.updates", func() bool { return false })
	defer SetAvailable("plugins.updates", nil)
	if _, ok := Href("plugins.updates", nil); ok {
		t.Error("an unavailable target must be refused")
	}
}

// UX C2 (ut-docs#6385): every registered target names its destination on the
// button, and the key exists in en.json and en.meta.json.
func TestTargets_EveryLabelKeyExists(t *testing.T) {
	locale := loadKeys(t, "web/locales/en.json")
	meta := loadKeys(t, "web/i18n-meta/en.meta.json")
	for name, tg := range Targets() {
		if tg.LabelKey == "" {
			t.Errorf("target %s has no LabelKey", name)
			continue
		}
		if !locale[tg.LabelKey] || !meta[tg.LabelKey] {
			t.Errorf("target %s: label key %s missing from en.json or en.meta.json", name, tg.LabelKey)
		}
	}
}
