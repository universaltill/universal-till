package issuereport

import (
	"fmt"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/logging"
)

// Independent review of #3176: one table of the ways a name, a phone number,
// an email address or an IBAN is written in a log line. All data is made up.
func TestMaskLogsFindsEveryWrittenForm(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{Customers: []string{
			"Jane Doe", "O'Brien Kelly", "王伟", "王小明", "김철수", "علی\u200cرضا کریمی", "محمد علي", "Jean-Luc Picard", "José Núñez",
		}}, nil
	})
	for in, want := range map[string]string{
		// Phone numbers. A short number right after a spaced one goes with it:
		// nothing tells it from more of the number.
		`send sms to 07700900123: timeout`:    `send sms to [phone]: timeout`,
		`{"phone":"07700900123"}`:             `{"phone":"[phone]"}`,
		`sms to 00447700900123 failed`:        `sms to [phone] failed`,
		`sms to 0044 7700 900123 failed`:      `sms to [phone] failed`,
		`GET /c?phone=%2B447700900123 500`:    `GET /c?phone=[phone] 500`,
		`GET /c?q=%2B44%207700%20900123 500`:  `GET /c?q=[phone]`,
		`GET /c?q=07700+900123 500`:           `GET /c?q=[phone]`,
		`tel 030/1234567 bad`:                 `tel [phone] bad`,
		`tel +44.7700.900123 bad`:             `tel [phone] bad`,
		`tel (030) 123 45678 bad`:             `tel [phone] bad`,
		`tel +44 (0)7700 900123 bad`:          `tel [phone] bad`,
		`phone=7700900123 bad`:                `phone=[phone] bad`,
		`phone: 5321234567 bad`:               `phone: [phone] bad`,
		`tel ۰۹۱۲۳۴۵۶۷۸۹ bad`:                 `tel [phone] bad`,
		`map[phone:+447700900123 x:1]`:        `map[phone:[phone] x:1]`,
		"tel +44\u00a07700\u00a0900123 bad":   `tel [phone] bad`,
		"tel +44\u20117700\u2011900123 bad":   `tel [phone] bad`,
		"tel \u202a+44 7700 900123\u202c bad": "tel \u202a[phone]\u202c bad",
		`sale at +44 7700 900123 2026 rows`:   `sale at [phone] rows`,
		// Email addresses.
		`GET /c?email=jane%40example.com 500`:   `GET /c?email=[email] 500`,
		`GET /c?email=jane%2540example.com 500`: `GET /c?email=[email] 500`,
		`{"email":"jane\u0040example.com"}`:     `{"email":"[email]"}`,
		`mail jürgen@example.com bad`:           `mail [email] bad`,
		`mail jane@müller.de bad`:               `mail [email] bad`,
		`mail o'brien@example.com bad`:          `mail [email] bad`,
		`mail "jane roe"@example.com bad`:       `mail [email] bad`,
		`mail علی@example.com bad`:              `mail [email] bad`,
		// IBANs.
		`iban de89370400440532013000 bad`:                `iban [iban] bad`,
		`iban DE89-3704-0044-0532-0130-00 bad`:           `iban [iban] bad`,
		`iban DE89%203704%200044%200532%200130%2000 bad`: `iban [iban] bad`,
		`iban gb82 west 1234 5698 7654 32 bad`:           `iban [iban] bad`,
		// Names: spacing, nesting, quotes.
		`customer jane_doe not found`:                       `customer [name] not found`,
		`customer Jane  Doe not found`:                      `customer [name] not found`,
		`customer Jane-Doe not found`:                       `customer [name] not found`,
		"customer Jane\u00a0Doe bad":                        `customer [name] bad`,
		"customer Jane\nDoe bad":                            `customer [name] bad`,
		`customer Jean Luc Picard bad`:                      `customer [name] bad`,
		`GET /c?q=Jane%2520Doe 500`:                         `GET /c?q=[name] 500`,
		`GET /c?q=Jane%252BDoe 500`:                         `GET /c?q=[name] 500`,
		`{"name":"{\\\"Jos\\u00e9 N\\u00fa\\u00f1ez\\\"}"}`: `{"name":"{\\\"[name]\\\"}"}`,
		`O&#39;Brien Kelly bad`:                             `[name] bad`,
		`O’Brien Kelly bad`:                                 `[name] bad`,
		`O\u0027Brien Kelly bad`:                            `[name] bad`,
		"customer Jose\u0301 Nu\u0301n\u0303ez bad":         `customer [name] bad`,
		// Names in scripts without spaces, and Persian against Arabic letters.
		`customer 王伟 bad`:                 `customer [name] bad`,
		`顾客王小明保存失败`:                       `顾客[name]保存失败`,
		`고객 김철수님 bad`:                     `고객 [name]님 bad`,
		`customer علیرضا کریمی bad`:       `customer [name] bad`,
		"customer علي\u200cرضا كريمي bad": `customer [name] bad`,
		`customer محمد علی bad`:           `customer [name] bad`,
	} {
		got := maskOne(in)
		if got != want {
			t.Errorf("mask(%q)\n got %q\nwant %q", in, got, want)
		}
		if again := maskOne(got); again != got {
			t.Errorf("a second pass changes %q to %q", got, again)
		}
	}
}

// Support needs the rest of the line. A one-word name counts only as a name.
func TestMaskLogsKeepsUsefulText(t *testing.T) {
	setPrivateValues(t, func(string) (PrivateValues, error) {
		return PrivateValues{Customers: []string{"Bill", "Admin", "Test"}, People: []string{"Ali"}}, nil
	})
	for in, want := range map[string]string{
		`GET /admin/customers 500: test failed, bill not printed`:                          ``,
		`db: backup at 2019-12-26T10:00:00+00:00 took 10 20 30`:                            ``,
		`at 03-04-2019 12:00:01 and 01.02.2026 12:30 and 05/06/2026 1234`:                  ``,
		`barcode 0501234567890 not found, order 0000 123 4567`:                             ``,
		`GET /items/by-barcode/0501234567890 404`:                                          ``,
		`diff +12345678 rows, offset +10000000`:                                            ``,
		`version 0.46.1 build 0 1234567890-1`:                                              ``,
		`id 01234567-89ab-4def-8123-456789012345 and 0f8fad5b-d9cb-469f-a165-70867728950e`: ``,
		`till 00000000-0000-0000-0000-000000000001 stock`:                                  ``,
		`sha 0123456789abcdef and text@v0.40.0/unicode`:                                    ``,
		// The name itself, as stored or all in capitals.
		`customer Bill not found`: `customer [name] not found`,
		`login ALI refused`:       `login [name] refused`,
	} {
		if want == "" {
			want = in
		}
		if got := maskOne(in); got != want {
			t.Errorf("mask(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// Many names in a script without spaces, against long lines.
func TestMaskLogsManyCJKNames(t *testing.T) {
	var names []string
	for i := range 20000 {
		names = append(names, string([]rune{rune(0x4e00 + i%5000), rune(0x5e00 + i/5000), rune(0x6e00 + i%977)}))
	}
	setPrivateValues(t, func(string) (PrivateValues, error) { return PrivateValues{Customers: names}, nil })
	var logs []logging.Problem
	for i := range 50 {
		logs = append(logs, logging.Problem{Msg: fmt.Sprintf("顾客%s失败 ", names[i]) + strings.Repeat("goroutine 12 [running]: 错误 x.go:42 ", 200)})
	}
	out, err := MaskLogs(logs)
	if err != nil || !strings.HasPrefix(out[7].Msg, "顾客[name]失败") {
		t.Fatalf("%v %.60q", err, out[7].Msg)
	}
}
