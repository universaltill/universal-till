package issuereport

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/logging"
)

func setPrivateValues(t *testing.T, fn func(string) (PrivateValues, error)) {
	t.Helper()
	orig := PrivateValuesLookup
	t.Cleanup(func() { PrivateValuesLookup = orig })
	PrivateValuesLookup = fn
}

func maskOne(msg string) string {
	return MaskLogs([]logging.Problem{{Level: "ERROR", Msg: msg}})[0].Msg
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
