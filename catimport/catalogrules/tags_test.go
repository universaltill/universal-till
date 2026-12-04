package catalogrules

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeTagLabel(t *testing.T) {
	forty := strings.Repeat("a", 40)
	fortyOne := strings.Repeat("a", 41)
	cases := []struct {
		name, in, want string
		err            error
	}{
		{"trims and collapses spaces", "  Summer   Sale ", "Summer Sale", nil},
		{"collapses a no-break space run", "Summer\u00a0\u00a0Sale", "Summer Sale", nil},
		{"composes to NFC", "Cafe\u0301", "Caf\u00e9", nil},
		{"forty runes is the limit", forty, forty, nil},
		{"forty-one runes", fortyOne, "", ErrTagTooLong},
		{"forty multi-byte runes pass", strings.Repeat("é", 40), strings.Repeat("é", 40), nil},
		{"empty", "", "", ErrTagEmpty},
		{"only spaces", "   ", "", ErrTagEmpty},
		{"pipe", "a|b", "", ErrTagBadChar},
		{"comma", "a,b", "", ErrTagBadChar},
		{"reserved prefix", "ut:abc", "", ErrTagReserved},
		{"reserved prefix in capitals", "UT:abc", "", ErrTagReserved},
		{"a colon elsewhere is fine", "cut:abc", "cut:abc", nil},
		{"line break", "a\nb", "", ErrTagBadChar},
		{"tab", "a\tb", "", ErrTagBadChar},
		{"bidi override", "a\u202eb", "", ErrTagBadChar},
		{"zero width joiner stays", "a\u200db", "a\u200db", nil},
		{"invalid UTF-8", "a\xffb", "", ErrTagBadChar},
		{"persian label", "تابستان", "تابستان", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeTagLabel(tc.in)
			if !errors.Is(err, tc.err) {
				t.Fatalf("NormalizeTagLabel(%q) error = %v, want %v", tc.in, err, tc.err)
			}
			if got != tc.want {
				t.Errorf("NormalizeTagLabel(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestTagKeyCaseInsensitive(t *testing.T) {
	const wantKey = "kinder"
	for _, label := range []string{"Kinder", "KINDER", "kinder"} {
		if got := TagKey(label); got != wantKey {
			t.Errorf("TagKey(%q) = %q, want %q", label, got, wantKey)
		}
	}
	// Unicode default case folding, not a locale's: the German sharp s
	// folds to "ss", and the Turkish dotless i is NOT folded onto "i".
	if got, want := TagKey("Straße"), TagKey("STRASSE"); got != want {
		t.Errorf("TagKey(Straße) = %q, TagKey(STRASSE) = %q, want equal", got, want)
	}
	if TagKey("ılık") == TagKey("ilik") {
		t.Error("the dotless i folded onto i; the key must be locale-independent")
	}
	if TagKey("Summer") == TagKey("Winter") {
		t.Error("different labels share a key")
	}
}

func TestNormalizeTagSet(t *testing.T) {
	t.Run("keeps the first spelling and the order", func(t *testing.T) {
		got, issues := NormalizeTagSet([]string{" Summer ", "Gifts", "summer", "GIFTS"})
		if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
			t.Errorf("labels = %v, want %v", got, want)
		}
		if len(issues) != 0 {
			t.Errorf("issues = %v, want none (a repeat is not an error)", issues)
		}
	})
	t.Run("reports each refused label and keeps the rest", func(t *testing.T) {
		got, issues := NormalizeTagSet([]string{"Summer", "a|b", "ut:x", "Gifts"})
		if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
			t.Errorf("labels = %v, want %v", got, want)
		}
		if len(issues) != 2 {
			t.Fatalf("issues = %d, want 2", len(issues))
		}
		if issues[0].Label != "a|b" || !errors.Is(issues[0].Err, ErrTagBadChar) {
			t.Errorf("issue 0 = %+v, want a|b refused as a bad character", issues[0])
		}
		if issues[1].Label != "ut:x" || !errors.Is(issues[1].Err, ErrTagReserved) {
			t.Errorf("issue 1 = %+v, want ut:x refused as reserved", issues[1])
		}
	})
	t.Run("the twenty-first tag is an issue", func(t *testing.T) {
		in := make([]string, 0, 21)
		for i := 0; i < 21; i++ {
			in = append(in, "tag "+string(rune('a'+i)))
		}
		got, issues := NormalizeTagSet(in)
		if len(got) != MaxTagsPerItem {
			t.Errorf("kept %d labels, want %d", len(got), MaxTagsPerItem)
		}
		if len(issues) != 1 || !errors.Is(issues[0].Err, ErrTagsTooMany) || issues[0].Label != "tag u" {
			t.Errorf("issues = %+v, want one ErrTagsTooMany for %q", issues, "tag u")
		}
	})
	t.Run("empty input is an empty, non-nil set", func(t *testing.T) {
		got, issues := NormalizeTagSet(nil)
		if got == nil || len(got) != 0 || len(issues) != 0 {
			t.Errorf("got %v (nil=%v), issues %v; want an empty non-nil set", got, got == nil, issues)
		}
	})
}

func TestMergeTagSets(t *testing.T) {
	cases := []struct {
		name                         string
		base, incoming, mine, wanted []string
	}{
		{"the writer adds and removes, the local add stays", []string{"a", "b"}, []string{"a", "c"}, []string{"a", "b", "d"}, []string{"a", "d", "c"}},
		{"removed here and untouched by the writer: stays removed", []string{"a"}, []string{"a"}, []string{}, []string{}},
		{"add against remove of the same tag: the add wins", []string{}, []string{"a"}, []string{}, []string{"a"}},
		{"no base: nothing is removed, everything is added", nil, []string{"x"}, []string{"y"}, []string{"y", "x"}},
		{"case differs only: the local spelling stays", []string{"Sale"}, []string{"SALE", "New"}, []string{"Sale"}, []string{"Sale", "New"}},
		{"the writer clears", []string{"a", "b"}, []string{}, []string{"a", "b", "c"}, []string{"c"}},
		{"nothing changed", []string{"a"}, []string{"a"}, []string{"a"}, []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MergeTagSets(tc.base, tc.incoming, tc.mine)
			if !reflect.DeepEqual(got, tc.wanted) {
				t.Errorf("MergeTagSets(%v, %v, %v) = %v, want %v", tc.base, tc.incoming, tc.mine, got, tc.wanted)
			}
		})
	}
}

func TestSameTagSet(t *testing.T) {
	if !SameTagSet([]string{"Sale", "new"}, []string{"NEW", "sale"}) {
		t.Error("sets equal by key in another order compare different")
	}
	if SameTagSet([]string{"Sale"}, []string{"Sale", "New"}) {
		t.Error("a subset compares equal")
	}
	if !SameTagSet(nil, []string{}) {
		t.Error("nil and empty compare different")
	}
}

func TestTagLimitsAreTheDecidedNumbers(t *testing.T) {
	if MaxTagsPerItem != 20 || MaxTagRunes != 40 || MaxTagsPerShop != 500 {
		t.Errorf("limits = %d/%d/%d, want 20/40/500 (ADR-0245)", MaxTagsPerItem, MaxTagRunes, MaxTagsPerShop)
	}
	if TagSeparator != "|" {
		t.Errorf("TagSeparator = %q, want |", TagSeparator)
	}
}

func TestTagLabelForDisplay(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", " Summer ", "Summer"},
		{"line break and bidi override", "a\u202eb\nc", "a?b?c"},
		{"clipped at forty runes", strings.Repeat("x", 60), strings.Repeat("x", 40) + "..."},
		{"invalid UTF-8", "a\xffb", "a?b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TagLabelForDisplay(tc.in); got != tc.want {
				t.Errorf("TagLabelForDisplay(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
