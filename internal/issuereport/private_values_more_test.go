package issuereport

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// A name stored with a broken character (an old import in Latin-1) panicked
// in regexp.MustCompile, failed Save and stopped the sync loop (ut-docs#8773).
func TestMaskLogsTakesAnInvalidNameWithoutPanic(t *testing.T) {
	withTempPendingDir(t)
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{People: []string{"Ren\xe9 Dupont", "\xff\xfe"}, Tills: []string{"Bar \xe9"}}, nil
	})
	if got := maskOne("login Ren\xe9 Dupont failed"); got != "login [name] failed" {
		t.Errorf("got %q", got)
	}
	if got := maskOne("printer offline"); got != "printer offline" {
		t.Errorf("got %q", got)
	}
	logging.L().Errorf("odd line")
	if _, err := SaveReport(SaveInput{Note: "x"}); err != nil {
		t.Fatalf("save: %v", err)
	}
}

// Names as other systems write them: without accents, in capitals, with ss
// for ß, Greek in capitals with its accents and final sigma.
func TestMaskLogsFindsOtherSpellings(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{People: []string{"Işık", "Jürgen Groß", "Νίκος", "José Núñez", "Can", "Ana"}}, nil
	})
	for in, want := range map[string]string{
		"ISIK logged in":                           "[name] logged in",
		"isik logged in":                           "[name] logged in",
		"JURGEN GROSS and Jurgen Gross left":       "[name] and [name] left",
		"JÜRGEN GROẞ left":                         "[name] left",
		"ΝΊΚΟΣ signed in, then Νικος":              "[name] signed in, then [name]",
		"JOSE NUNEZ at %4A%6F%73%C3%A9 Nu%C3%B1ez": "[name] at [name]",
		// A short name only with its capital, so that the word stays.
		"the till can not print; Can pressed": "the till can not print; [name] pressed",
		"ANA and ana and Ana":                 "[name] and ana and [name]",
		"Canada and Cancel stay":              "Canada and Cancel stay",
		"Ana's key":                           "[name]'s key",
	} {
		if got := maskOne(in); got != want {
			t.Errorf("mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestMaskLogsRemovesCustomerNames(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{Customers: []string{"Jane Doe", "Bo"}}, nil
	})
	if got := maskOne(`save customer "Jane Doe": UNIQUE constraint failed`); got != `save customer "[name]": UNIQUE constraint failed` {
		t.Errorf("got %q", got)
	}
}

// A shop with many customers and a report full of stack traces stays quick.
func TestMaskLogsManyNamesLongLinesQuick(t *testing.T) {
	var customers []string
	for i := range 20000 {
		customers = append(customers, fmt.Sprintf("Kunde%d Nachname%d", i, i))
	}
	setPrivateValues(t, func(string) (PrivateValues, error) { return PrivateValues{Customers: customers}, nil })
	var logs []logging.Problem
	for i := range 50 {
		logs = append(logs, logging.Problem{Msg: fmt.Sprintf("sale for Kunde%d Nachname%d failed ", i, i) + strings.Repeat("goroutine 12 [running]: x.go:42 iİıI ", 300)})
	}
	start := time.Now()
	out, err := MaskLogs(logs)
	if err != nil || !strings.HasPrefix(out[7].Msg, "sale for [name] failed") {
		t.Fatalf("%v %.60q", err, out[7].Msg)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %s", took)
	}
}
