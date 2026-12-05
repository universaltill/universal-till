package businessid

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func vatErr(t *testing.T, in string) []FieldError {
	t.Helper()
	_, errs := Validate("GB", Profile{Identifiers: map[string]string{"vat": in}})
	return errs
}

func TestGBVAT(t *testing.T) {
	valid := map[string]string{
		"GB123456782":    "GB123456782",
		"gb 123 4567 82": "GB123456782",
		"123456782":      "GB123456782",
		"GB 123.456.782": "GB123456782",
		"GB123456727":    "GB123456727", // 9755 scheme: 112+27+55 = 194
		"GB980780684":    "GB980780684", // 207+84 = 291 = 3*97
		"GB123456782001": "GB123456782001",
		"GBGD001":        "GBGD001",
		"GBHA599":        "GBHA599",
		"GBGD499":        "GBGD499",
		"GBHA999":        "GBHA999",
		"XI123456782":    "XI123456782",
	}
	for in, want := range valid {
		got, errs := Validate("GB", Profile{Identifiers: map[string]string{"vat": in}})
		if len(errs) != 0 || got.Identifiers["vat"] != want {
			t.Errorf("%q: got %q %v, want %q", in, got.Identifiers["vat"], errs, want)
		}
	}
	invalid := map[string]string{
		"GB123456783":    CodeChecksum, // 195 and 250 are not multiples of 97
		"GB123456783001": CodeChecksum,
		"GBGD500":        CodeFormat,
		"GBHA001":        CodeFormat,
		"GB12345678":     CodeFormat,
		"GB000000000":    CodeAllZero, // 0 mod 97 passes the arithmetic
		"GB000000000001": CodeAllZero,
		"XI000000000":    CodeAllZero,
		"DE123456789":    CodeFormat,
	}
	for in, code := range invalid {
		errs := vatErr(t, in)
		if len(errs) != 1 || errs[0].Field != "vat" || errs[0].Code != code {
			t.Errorf("%q: got %v, want vat/%s", in, errs, code)
		}
	}
}

func TestMod97(t *testing.T) {
	if !mod97GBVAT("123456782") || !mod97GBVAT("123456727") || !mod97GBVAT("980780684") {
		t.Fatal("known good numbers rejected")
	}
	if mod97GBVAT("123456783") || mod97GBVAT("12345678") {
		t.Fatal("bad number accepted")
	}
}

func TestGBCompanyNumber(t *testing.T) {
	cases := map[string]string{
		"01234567": "01234567", "SC123456": "SC123456", "OC123456": "OC123456",
		"1234567": "01234567", "SC12345": "SC012345", "sc 123456": "SC123456",
		"NI123456": "NI123456", "R0123456": "R0123456", "AC123456": "AC123456",
		"ZC123456": "ZC123456", "SE123456": "SE123456", "FC123456": "FC123456",
		"RC000123": "RC000123", "NO123456": "NO123456", "IC123456": "IC123456",
	}
	for in, want := range cases {
		got, errs := Validate("GB", Profile{Identifiers: map[string]string{"company": in}})
		if len(errs) != 0 || got.Identifiers["company"] != want {
			t.Errorf("%q: got %q %v, want %q", in, got.Identifiers["company"], errs, want)
		}
	}
	for _, in := range []string{"ZZ123456", "123456789", "SC1234567", "SC", "ABCDEFGH", "SC12A456"} {
		_, errs := Validate("GB", Profile{Identifiers: map[string]string{"company": in}})
		if len(errs) != 1 || errs[0].Field != "company" || errs[0].Code != CodeFormat {
			t.Errorf("%q: got %v, want company/format", in, errs)
		}
	}
}

// Every prefix in the Companies House URI Customer Guide v1.1 list.
func TestCompaniesHousePrefixList(t *testing.T) {
	for _, p := range strings.Fields("AC ZC FC GE LP OC SE SA SZ SF GS SL SO SC ES NA NZ NF GN NL NC R0 NI EN IP SP IC SI NP NV RC SR NR NO") {
		_, errs := Validate("GB", Profile{Identifiers: map[string]string{"company": p + "123456"}})
		if len(errs) != 0 {
			t.Errorf("prefix %s refused: %v", p, errs)
		}
	}
}

// F11 (review 2026-12-04): prefixes issued since the 2012 guide, each seen as
// a live record on the Companies House register (rules.json "source"):
// CE charitable incorporated organisation (CE004165), CS Scottish CIO
// (CS000534), OE overseas entity (OE013465), PC protected cell company
// (PC000001), FE further education corporation (FE000001).
func TestCompaniesHouseNewerPrefixes(t *testing.T) {
	for _, p := range []string{"CE", "CS", "OE", "PC", "FE"} {
		got, errs := Validate("GB", Profile{Identifiers: map[string]string{"company": p + "004165"}})
		if len(errs) != 0 || got.Identifiers["company"] != p+"004165" {
			t.Errorf("prefix %s refused: %v", p, errs)
		}
	}
	for in, want := range map[string]string{"CE004165": PlaceEnglandWales, "CS000534": PlaceScotland, "OE013465": "", "PC000001": "", "FE000001": ""} {
		if got := PlaceOfRegistration("GB", in); got != want {
			t.Errorf("PlaceOfRegistration(GB,%q) = %q, want %q", in, got, want)
		}
	}
}

// An all-zero company number is not a number (the sibling of the all-zero VAT
// refusal).
func TestGBCompanyNumberAllZeroRefused(t *testing.T) {
	for _, in := range []string{"00000000", "0", "SC000000", "OE000000"} {
		_, errs := Validate("GB", Profile{Identifiers: map[string]string{"company": in}})
		if len(errs) != 1 || errs[0].Field != "company" || errs[0].Code != CodeAllZero {
			t.Errorf("%q: got %v, want company/all_zero", in, errs)
		}
	}
}

func TestPlaceOfRegistration(t *testing.T) {
	cases := []struct{ no, want string }{
		{"SC123456", PlaceScotland}, {"NI123456", PlaceNorthernIreland}, {"R0123456", PlaceNorthernIreland},
		{"01234567", PlaceEnglandWales}, {"OC123456", PlaceEnglandWales}, {"SO123456", PlaceScotland},
		{"NC123456", PlaceNorthernIreland}, {"1234567", PlaceEnglandWales},
		// Overseas companies: the prefix is not the place of registration (#7723 review).
		{"FC123456", ""}, {"SF123456", ""}, {"NF123456", ""},
		{"ZZ123456", ""}, {"", ""},
	}
	for _, c := range cases {
		if got := PlaceOfRegistration("GB", c.no); got != c.want {
			t.Errorf("PlaceOfRegistration(GB,%q) = %q, want %q", c.no, got, c.want)
		}
	}
	if got := PlaceOfRegistration("FR", "SC123456"); got != "" {
		t.Errorf("no row: got %q", got)
	}
}

func TestTypes(t *testing.T) {
	_, errs := Validate("GB", Profile{BusinessType: "partnership"})
	if len(errs) != 1 || errs[0].Field != "business_type" {
		t.Errorf("partnership: %v", errs)
	}
	if got, errs := Validate("GB", Profile{}); len(errs) != 0 || got.BusinessType != "" {
		t.Errorf("empty type: %v", errs)
	}
	_, errs = Validate("GB", Profile{BusinessType: "individual", Identifiers: map[string]string{"vat": "GB123456782"}})
	if len(errs) != 1 || errs[0].Field != "vat" || errs[0].Code != CodeNotAllowedForType {
		t.Errorf("individual+vat: %v", errs)
	}
	_, errs = Validate("GB", Profile{BusinessType: "sole_trader", Identifiers: map[string]string{"company": "01234567"}})
	if len(errs) != 1 || errs[0].Code != CodeNotAllowedForType {
		t.Errorf("sole_trader+company: %v", errs)
	}
	_, errs = Validate("GB", Profile{BusinessType: "limited_company", Identifiers: map[string]string{"utr": "1234567890"}})
	if len(errs) != 1 || errs[0].Field != "utr" || errs[0].Code != CodeUnknownKind {
		t.Errorf("utr is not collected: %v", errs)
	}
	_, errs = Validate("GB", Profile{BusinessType: "limited_company", VATScheme: "bogus"})
	if len(errs) != 1 || errs[0].Field != "vat_scheme" {
		t.Errorf("scheme: %v", errs)
	}
	if _, errs = Validate("GB", Profile{BusinessType: "limited_company", VATScheme: "flat_rate"}); len(errs) != 0 {
		t.Errorf("flat_rate: %v", errs)
	}
}

func TestComplete(t *testing.T) {
	p := Profile{BusinessType: "limited_company", LegalName: "Acme Ltd"}
	if err := func() []FieldError { _, e := Validate("GB", p); return e }(); len(err) != 0 {
		t.Fatalf("validate must accept a missing company number: %v", err)
	}
	if got := Complete("GB", p); !reflect.DeepEqual(got, []string{"id:company"}) {
		t.Errorf("Complete = %v", got)
	}
	p.VATRegistered = true
	if got := Complete("GB", p); !reflect.DeepEqual(got, []string{"id:company", "id:vat"}) {
		t.Errorf("Complete vat = %v", got)
	}
	if got := Complete("GB", Profile{BusinessType: "individual"}); len(got) != 0 {
		t.Errorf("individual: %v", got)
	}
	if got := Complete("GB", Profile{BusinessType: "sole_trader"}); !reflect.DeepEqual(got, []string{"legal_name"}) {
		t.Errorf("sole_trader: %v", got)
	}
	if got := Complete("GB", Profile{}); len(got) != 0 {
		t.Errorf("unset type: %v", got)
	}
}

func TestCountryWithoutRow(t *testing.T) {
	got, errs := Validate("FR", Profile{Identifiers: map[string]string{"tax": " FR 123 "}})
	if len(errs) != 0 || got.Identifiers["tax"] != "FR 123" {
		t.Errorf("got %q %v", got.Identifiers["tax"], errs)
	}
	for _, ty := range []string{"", "business", "individual"} {
		if _, errs := Validate("FR", Profile{BusinessType: ty}); len(errs) != 0 {
			t.Errorf("type %q: %v", ty, errs)
		}
	}
	if _, errs := Validate("FR", Profile{BusinessType: "limited_company"}); len(errs) != 1 {
		t.Errorf("limited_company in FR: %v", errs)
	}
	if _, errs := Validate("FR", Profile{Identifiers: map[string]string{"vat": "x"}}); len(errs) != 1 || errs[0].Code != CodeUnknownKind {
		t.Errorf("vat kind in FR: %v", errs)
	}
	if _, errs := Validate("FR", Profile{Identifiers: map[string]string{"tax": strings.Repeat("1", 33)}}); len(errs) != 1 || errs[0].Code != CodeTooLong {
		t.Errorf("33 chars: %v", errs)
	}
	if _, errs := Validate("fr", Profile{Identifiers: map[string]string{"tax": "x"}}); len(errs) != 0 {
		t.Errorf("lowercase country: %v", errs)
	}
}

func TestRefusedCharacters(t *testing.T) {
	bad := []string{"a‮b", "a⁦b", "a\x00b", "a\nb", "a\tb", "a​b", "a b"}
	for _, v := range bad {
		if _, errs := Validate("FR", Profile{Identifiers: map[string]string{"tax": v}}); len(errs) != 1 || errs[0].Code != CodeInvalidChars {
			t.Errorf("tax %q: %v", v, errs)
		}
		if _, errs := Validate("GB", Profile{LegalName: v}); len(errs) != 1 || errs[0].Field != "legal_name" || errs[0].Code != CodeInvalidChars {
			t.Errorf("legal_name %q: %v", v, errs)
		}
		if _, errs := Validate("GB", Profile{Identifiers: map[string]string{"vat": "GB123456782" + v}}); len(errs) != 1 {
			t.Errorf("vat %q: %v", v, errs)
		}
	}
}

func TestLegalNameLength(t *testing.T) {
	if _, errs := Validate("GB", Profile{LegalName: strings.Repeat("a", 160)}); len(errs) != 0 {
		t.Errorf("160: %v", errs)
	}
	if _, errs := Validate("GB", Profile{LegalName: strings.Repeat("a", 161)}); len(errs) != 1 || errs[0].Code != CodeTooLong {
		t.Errorf("161: %v", errs)
	}
	if _, errs := Validate("GB", Profile{LegalName: strings.Repeat("é", 160)}); len(errs) != 0 {
		t.Errorf("160 runes: %v", errs)
	}
	got, _ := Validate("GB", Profile{LegalName: "  Acme Ltd  "})
	if got.LegalName != "Acme Ltd" {
		t.Errorf("trim: %q", got.LegalName)
	}
}

func TestValidateDoesNotMutateInput(t *testing.T) {
	in := Profile{Identifiers: map[string]string{"vat": "gb 123 4567 82"}}
	Validate("GB", in)
	if in.Identifiers["vat"] != "gb 123 4567 82" {
		t.Error("input map mutated")
	}
}

func TestDeterministic(t *testing.T) {
	in := Profile{BusinessType: "limited_company", LegalName: "A", Identifiers: map[string]string{"vat": "123456782", "company": "1234567", "x": "y", "z": "w"}}
	g1, e1 := Validate("GB", in)
	for i := 0; i < 20; i++ {
		g2, e2 := Validate("GB", in)
		if !reflect.DeepEqual(g1, g2) || !reflect.DeepEqual(e1, e2) {
			t.Fatal("not deterministic")
		}
	}
}

func TestRulesSchema(t *testing.T) {
	r := Rules()
	if r.Version == "" {
		t.Error("no version")
	}
	gb, ok := r.Countries["GB"]
	if !ok {
		t.Fatal("no GB row")
	}
	for _, bt := range gb.BusinessTypes {
		if bt.LabelKey == "" {
			t.Errorf("type %s has no label_key", bt.ID)
		}
	}
	for kind, id := range gb.Identifiers {
		if id.LabelKey == "" {
			t.Errorf("%s has no label_key", kind)
		}
		if len(id.Forms) == 0 {
			t.Errorf("%s has no forms", kind)
		}
		var res []*regexp.Regexp
		for _, f := range id.Forms {
			if _, ok := algorithms[f.Check]; !ok {
				t.Errorf("%s: unknown check %q", kind, f.Check)
			}
			re, err := regexp.Compile(f.Pattern)
			if err != nil {
				t.Fatalf("%s: pattern %q: %v", kind, f.Pattern, err)
			}
			res = append(res, re)
		}
		for prefix := range id.PlaceByPrefix {
			if prefix == "" {
				continue
			}
			covered := false
			for _, re := range res {
				if re.MatchString(prefix + "123456") {
					covered = true
				}
			}
			if !covered {
				t.Errorf("place_by_prefix %q is not covered by any form", prefix)
			}
		}
	}
	for _, s := range gb.VATSchemes {
		if s == "" {
			t.Error("empty scheme")
		}
	}
	for _, p := range []string{"FC", "SF", "NF"} {
		if _, ok := gb.Identifiers["company"].PlaceByPrefix[p]; ok {
			t.Errorf("overseas prefix %s must not map to a UK jurisdiction", p)
		}
	}
}

func TestRulesReturnsCopy(t *testing.T) {
	r := Rules()
	delete(r.Countries, "GB")
	if _, ok := Rules().Countries["GB"]; !ok {
		t.Error("Rules() exposes shared state")
	}
	if _, err := json.Marshal(r); err != nil {
		t.Error(err)
	}
}

func TestImportsNoNetwork(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if p == "net" || strings.HasPrefix(p, "net/") || strings.Contains(p, "/internal/") && strings.Contains(p, "universal-till/internal") {
			t.Errorf("forbidden dependency %s", p)
		}
	}
}
