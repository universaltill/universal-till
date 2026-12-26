package issuereport

import (
	"testing"
)

// A stored number is found by its digits, also where no shape tells it from
// any other number, and a stored address also without a full domain.
func TestMaskLogsFindsStoredContacts(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{
			Phones: []string{"+44 (0)7700 900123", "030/1234567", "555 0142 / 555 0199", "", "12"},
			Emails: []string{"jane@localhost", "robin.sample+shop@example.test"},
		}, nil
	})
	for in, want := range map[string]string{
		`lookup 7700900123 failed`:                     `lookup [phone] failed`,
		`lookup 447700900123 failed`:                   `lookup [phone] failed`,
		`lookup 0770 090 0123 failed`:                  `lookup [phone] failed`,
		`lookup 7700-900-123 failed`:                   `lookup [phone] failed`,
		`lookup "30 1234567" failed`:                   `lookup "[phone]" failed`,
		`row 5 5550142 and 555-0199 gone`:              `row 5 [phone] and [phone] gone`,
		`mail jane@localhost and JANE%40LOCALHOST bad`: `mail [email] and [email] bad`,
		`q=robin.sample%2Bshop%40example.test`:         `q=[email]`,
		`id 977009001234 and 97700900123 and 12 stay`:  `id 977009001234 and 97700900123 and 12 stay`,
	} {
		if got := maskOne(in); got != want {
			t.Errorf("mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}
