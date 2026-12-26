package issuereport

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/logging"
)

func setPrivateValues(t *testing.T, fn func(string) (PrivateValues, error)) {
	t.Helper()
	orig := PrivateValuesLookup
	t.Cleanup(func() { PrivateValuesLookup = orig })
	PrivateValuesLookup = fn
}

func maskOne(msg string) string {
	out, _ := MaskLogs([]logging.Problem{{Level: "ERROR", Msg: msg}})
	return out[0].Msg
}

func TestMaskLogsRemovesTheShopsOwnValues(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{
			People:   []string{"anna", "Anna Schmidt", "admin", "x"},
			Tills:    []string{"Main till", "Bar Süd"},
			Devices:  []string{"till-aabbccdd"},
			Vouchers: []string{"GS-1", "GS-2026-004711", "777"},
		}, nil
	})
	for in, want := range map[string]string{
		"sync apply R-7 from Bar Süd: boom":        "sync apply R-7 from [till]: boom",
		"actor Anna Schmidt refused, login ANNA":   "actor [name] refused, login [name]",
		"cloud said till-aabbccdd is unknown":      "cloud said [device] is unknown",
		"slip for GS-2026-004711 not printed":      "slip for …4711 not printed",
		"code gs-2026-004711 refused":              "code …4711 refused",
		"code GS-1 refused":                        "code … refused",
		"open /home/kioskuser/till.db: denied":     "open /home/[name]/till.db: denied",
		"voucher \"UNKNOWN-9912\" (balance 5): no": "voucher \"…9912\" (balance [amount]): no",
		// Part of a longer word, a role word, and the ordinary phrase stay.
		"annapurna and GS-2026-0047112 stay":       "annapurna and GS-2026-0047112 stay",
		"[page-error] GET /admin 500: main till x": "[page-error] GET /admin 500: main till x",
		"777 items and 1777 rows":                  "… items and 1777 rows",
	} {
		if got := maskOne(in); got != want {
			t.Errorf("mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// Without the shop's records the recognisable shapes are still masked, and
// the report is still made: a till with a broken database must be able to
// report it.
func TestMaskLogsStillMasksWhenTheLookupFails(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) { return PrivateValues{}, errors.New("database is locked") })
	if got := maskOne(`create user "anna": locked`); got != `create user "[name]": locked` {
		t.Errorf("got %q", got)
	}
}

// What was read before the failure is used, and the caller hears of it.
func TestMaskLogsUsesAPartialResult(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{People: []string{"anna"}}, errors.New("out of time")
	})
	out, err := MaskLogs([]logging.Problem{{Msg: "login anna"}})
	if err == nil {
		t.Error("the failed lookup was not reported")
	}
	if out[0].Msg != "login [name]" {
		t.Errorf("got %q", out[0].Msg)
	}
}

// A value inside a URL or a quoted string is written differently.
func TestMaskLogsKnowsTheEscapedForms(t *testing.T) {
	var asked string
	setPrivateValues(t, func(text string) (PrivateValues, error) {
		asked = text
		return PrivateValues{People: []string{"Jürgen Example"}, Tills: []string{`Bar "Süd"`}, Vouchers: []string{"GS/2026/004711"}}, nil
	})
	for in, want := range map[string]string{
		"GET /x?u=J%C3%BCrgen%20Example&a=1 failed": "GET /x?u=[name]&a=1 failed",
		"GET /x?u=j%c3%bcrgen+example failed":       "GET /x?u=[name] failed",
		"GET /x?q=for%20J%C3%BCrgen%20Example bad":  "GET /x?q=for%20[name] bad",
		`till "Bar \"Süd\"" gone`:                   `till "[till]" gone`,
		`body "a\nJürgen Example"`:                  `body "a\n[name]"`,
		`body "J\u00fcrgen Example"`:                `body "[name]"`,
		"code GS%2F2026%2F004711 refused":           "code …4711 refused",
	} {
		if got := maskOne(in); got != want {
			t.Errorf("mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
	if maskOne("code GS%2F2026%2F004711 refused"); !strings.Contains(asked, "GS/2026/004711") {
		t.Errorf("the lookup cannot find an escaped number in %q", asked)
	}
}

// Turkish writes i and I with and without a dot, and lower-casing "İ" gives
// "i", "i" with a combining dot, or itself, depending on who does it.
func TestMaskLogsFindsATurkishNameInAnyCase(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{People: []string{"İbrahim", "Işık Example"}}, nil
	})
	for in, want := range map[string]string{
		"login ibrahim refused":                      "login [name] refused",
		"login İBRAHİM refused":                      "login [name] refused",
		"login IBRAHIM refused":                      "login [name] refused",
		"login i\u0307brahim refused":                "login [name] refused",
		"login ışık example refused":                 "login [name] refused",
		"login IŞIK EXAMPLE refused":                 "login [name] refused",
		"GET /x?u=%C4%B0brahim bad":                  "GET /x?u=[name] bad",
		"GET /x?u=i%C5%9F%C4%B1k%20example":          "GET /x?u=[name]",
		"GET /x?u=%C4%B1%C5%9F%C4%B1k%20example bad": "GET /x?u=[name] bad",
		"ibrahimova stays":                           "ibrahimova stays",
	} {
		if got := maskOne(in); got != want {
			t.Errorf("mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// A very long line is cut, and the cut leaves no half of a name behind.
func TestMaskLogsCutsALongLine(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) { return PrivateValues{People: []string{"Jordan Example"}}, nil })
	for shift := range 20 {
		for _, at := range []int{maxLineBytes, maxLineBytes + cutMargin} {
			got := maskOne(strings.Repeat("ü", (at-shift)/2) + " Jordan Example " + strings.Repeat("y ", 2000))
			if len(got) > maxLineBytes+len("…") || !strings.HasSuffix(got, "…") || !utf8.ValidString(got) {
				t.Fatalf("shift %d: %d bytes, valid %v", shift, len(got), utf8.ValidString(got))
			}
			if strings.Contains(got, "Jord") {
				t.Fatalf("shift %d: half a name is left", shift)
			}
		}
	}
}

func TestMaskFailuresCountAndClear(t *testing.T) {
	withTempPendingDir(t)
	id, err := SaveReport(SaveInput{Note: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if a, b := RecordMaskFailure(id), RecordMaskFailure(id); a != 1 || b != 2 {
		t.Fatalf("counts %d %d", a, b)
	}
	maskFailMemory.clear(id) // a restarted till reads the file
	if n := RecordMaskFailure(id); n != 3 {
		t.Fatalf("after a restart: %d", n)
	}
	orig := writeMeta
	writeMeta = func(string, Meta) error { return errors.New("disk full") }
	if a, b := RecordMaskFailure(id), RecordMaskFailure(id); a != 4 || b != 5 {
		t.Fatalf("on a full disk: %d %d", a, b)
	}
	writeMeta = orig
	ClearMaskFailure(id)
	if n := RecordMaskFailure(id); n != 1 {
		t.Fatalf("after clearing: %d", n)
	}
}

func TestMaskLogsLeavesTheGivenLinesAlone(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) { return PrivateValues{People: []string{"anna"}}, nil })
	in := []logging.Problem{{Msg: "login anna"}}
	if MaskLogs(in); in[0].Msg != "login anna" {
		t.Errorf("the caller's slice was changed: %q", in[0].Msg)
	}
}

func TestSavedReportCarriesNoPrivateValue(t *testing.T) {
	withTempPendingDir(t)
	logging.ResetRecent()
	t.Cleanup(logging.ResetRecent)
	var asked string
	setPrivateValues(t, func(text string) (PrivateValues, error) {
		asked = text
		return PrivateValues{People: []string{"anna"}, Vouchers: []string{"GS-2026-004711"}}, nil
	})
	logging.L().Errorf("something with GS-2026-004711 by anna failed")
	id, err := SaveReport(SaveInput{Note: "it broke"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(PendingDir, id, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "something with …4711 by [name] failed") {
		t.Errorf("meta.json = %s", raw)
	}
	if !strings.Contains(asked, "GS-2026-004711") {
		t.Errorf("the lookup was given %q, not the log text", asked)
	}
}
