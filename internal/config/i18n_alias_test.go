package config

import (
	"testing"
	"testing/fstest"
)

// ut-docs#7663: a renamed key keeps resolving to the translation an installed
// language bundle still carries under the old key, for one release.
func TestI18n_KeyAliasFallsBackToTheOldKeyPerLocale(t *testing.T) {
	fsys := fstest.MapFS{
		"en.json": {Data: []byte(`{"new.key": "Services", "plain": "Plain"}`)},
		"de.json": {Data: []byte(`{"old.key": "Dienstleistungen"}`)},
		"fr.json": {Data: []byte(`{"new.key": "Prestations", "old.key": "Ancien"}`)},
	}
	i, err := NewI18nFS(fsys, "en")
	if err != nil {
		t.Fatal(err)
	}
	if got := i.T("de", "new.key"); got != "Services" {
		t.Fatalf("before aliases: de = %q, want the English fallback", got)
	}
	i.SetKeyAliases(map[string]string{"new.key": "old.key"})
	if got := i.T("de", "new.key"); got != "Dienstleistungen" {
		t.Errorf("de via alias = %q, want the old key's German text", got)
	}
	if got := i.T("fr", "new.key"); got != "Prestations" {
		t.Errorf("fr = %q: the new key's own translation must win over the alias", got)
	}
	if got := i.T("en", "new.key"); got != "Services" {
		t.Errorf("en = %q", got)
	}
	i.SetShopOverrides(map[string]map[string]string{"fr": {"old.key": "Mon texte"}, "en": {"new.key": "Mine"}})
	if got := i.T("fr", "new.key"); got != "Mon texte" {
		t.Errorf("shop override saved under the old key = %q, want it to win over the new key's translation", got)
	}
	if got := i.T("en", "new.key"); got != "Mine" {
		t.Errorf("shop override under the new key = %q", got)
	}
	if got := i.T("de", "plain"); got != "Plain" {
		t.Errorf("an unaliased key must be unaffected, got %q", got)
	}
	if got := i.T("de", "unknown.key"); got != "unknown.key" {
		t.Errorf("unknown key = %q, want the key echoed", got)
	}
}
