package pages

import "testing"

// ut-docs#8416: the typed acknowledgement of the card set-up warning must be
// the phrase the screen shows. Before, the screen printed an English constant
// and the server accepted English only, while the locale key
// fiscal.device.setup.warning.ack_phrase was translatable and never rendered:
// a translated value was shown nowhere and accepted nowhere.
func TestSDAckPhrase_ShownPhraseIsAcceptedInEveryLanguage(t *testing.T) {
	for _, tc := range []struct{ lang, translated string }{
		{"de", "KEINE WIEDERHERSTELLUNG"},
		{"tr", "KURTARMA YOK"},
	} {
		shown := sdAckShown(func(key string) string {
			if key != sdAckPhraseKey {
				t.Fatalf("%s: asked for key %q", tc.lang, key)
			}
			return tc.translated
		})
		if shown != tc.translated {
			t.Fatalf("%s: screen shows %q, want the localised %q", tc.lang, shown, tc.translated)
		}
		if !sdAckOK(shown, shown) {
			t.Errorf("%s: the phrase on screen %q is refused", tc.lang, shown)
		}
		if !sdAckOK("  "+shown+" ", shown) || !sdAckOK("keine wiederherstellung", "KEINE WIEDERHERSTELLUNG") {
			t.Errorf("%s: spaces and letter case must not matter", tc.lang)
		}
		// The English phrase stays valid everywhere (manuals, support calls).
		if !sdAckOK("no recovery", shown) {
			t.Errorf("%s: the English phrase is refused", tc.lang)
		}
		if sdAckOK("", shown) || sdAckOK("yes", shown) || sdAckOK(sdAckPhraseKey, shown) {
			t.Errorf("%s: a wrong text is accepted", tc.lang)
		}
	}
}

// A locale without the key (T returns the key itself) or with an empty value
// falls back to the English phrase, never to a raw key on screen.
func TestSDAckPhrase_FallsBackToEnglish(t *testing.T) {
	// "OK", ".", "JA JA" and a run of digits are too short or letterless to
	// guard a set-up that cannot be undone: a language pack cannot weaken it.
	for _, v := range []string{"", "   ", sdAckPhraseKey, "OK", ".", "JA JA", "12345678901", "- - - - - - - -"} {
		if got := sdAckShown(func(string) string { return v }); got != sdAckPhrase {
			t.Errorf("translation %q: screen shows %q, want %q", v, got, sdAckPhrase)
		}
	}
	if got := sdAckShown(nil); got != sdAckPhrase {
		t.Errorf("nil translator: %q", got)
	}
}
