package logging

import (
	"errors"
	"strings"
	"testing"
)

func TestMaskVoucher(t *testing.T) {
	for in, want := range map[string]string{
		"GS-2026-004711": "…4711",
		"12345":          "…2345",
		"1234":           "…", // the last 4 would be the whole number
		"7":              "…",
		"":               "",
		"…4711":          "…4711", // masking twice changes nothing
		"GÜTSCHEIN-ÄÖÜß": "…ÄÖÜß",
	} {
		if got := MaskVoucher(in); got != want {
			t.Errorf("MaskVoucher(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMaskPath(t *testing.T) {
	for in, want := range map[string]string{
		"/vouchers/GS-2026-004711/adjust":          "/vouchers/…4711/adjust",
		"/api/sync/vouchers/GS-2026-004711/redeem": "/api/sync/vouchers/…4711/redeem",
		"/vouchers/GS 2026 004711":                 "/vouchers/…4711",
		"/vouchers":                                "/vouchers",
		"/api/vouchers/import":                     "/api/vouchers/import",
		"/api/vouchers/export":                     "/api/vouchers/export",
		"/items/42":                                "/items/42",
		// A decoded path: the number's own slashes are not the route's.
		"/vouchers/GS/2026/004711/adjust": "/vouchers/…4711/adjust",
		"/api/vouchers/GS/2026/004711":    "/api/vouchers/…4711",
		"/items?voucher=GS-2026-004711":   "/items?voucher=…4711",
	} {
		if got := MaskPath(in); got != want {
			t.Errorf("MaskPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// Lines as released tills write them, and the errors our own code wraps.
func TestMaskLine(t *testing.T) {
	const num = "GS-2026-004711"
	for in, want := range map[string]string{
		`voucher overdrawn: "GS-2026-004711" balance went to -12.50 after journaled sale R-7 from till t1 — offline`:         `voucher overdrawn: "…4711" balance went to [amount] after journaled sale R-7 from till t1 — offline`,
		`voucher top-up over the limit: "GS-2026-004711" balance is 1,250.00 after x, above the maximum voucher balance — a`: `voucher top-up over the limit: "…4711" balance is [amount] after x, above the maximum voucher balance — a`,
		`voucher top-up on a void voucher: "GS-2026-004711" was topped up by x (balance now 25.00, status still void)`:       `voucher top-up on a void voucher: "…4711" was topped up by x (balance now [amount], status still void)`,
		`voucher "GS-2026-004711" (balance 1250, tendered 2000): voucher balance is too low`:                                 `voucher "…4711" (balance [amount], tendered [amount]): voucher balance is too low`,
		`sync voucher redeem GS-2026-004711 for sale s-1: boom`:                                                              `sync voucher redeem …4711 for sale s-1: boom`,
		`voucher slip GS-2026-004711: print failed: out of paper`:                                                            `voucher slip …4711: print failed: out of paper`,
		`Post "https://10.0.0.5:8443/api/sync/vouchers/GS-2026-004711/redeem": EOF`:                                          `Post "https://10.0.0.5:8443/api/sync/vouchers/…4711/redeem": EOF`,
		`gift voucher: check number "GS-2026-004711": boom`:                                                                  `gift voucher: check number "…4711": boom`,
		`[vouchers-import] preview existence check for "GS-2026-004711": boom`:                                               `[vouchers-import] preview existence check for "…4711": boom`,
		`reserve voucher redemption "GS-2026-004711" for sale s-1 (recorded 500, retried at 700): x`:                         `reserve voucher redemption "…4711" for sale s-1 (recorded [amount], retried at [amount]): x`,
		`create user "anna.schmidt": UNIQUE constraint failed: users.username`:                                               `create user "[name]": UNIQUE constraint failed: users.username`,
		`find payee: username "anna": key held by a login`:                                                                   `find payee: username "[name]": key held by a login`,
		`till name "Bar Anna" already in use`:                                                                                `till name "[till]" already in use`,
		`enrolment: ignored a cloud credential for device "till-aa"; this till is "till-bb" (ADR-0116 D4)`:                   `enrolment: ignored a cloud credential for device "[device]"; this till is "[device]" (ADR-0116 D4)`,
		`enrolment: the cloud's redeem code for replica device till-aa is malformed (length 3)`:                              `enrolment: the cloud's redeem code for replica device [device] is malformed (length 3)`,
		`open /Users/anna/Library/till.db: denied`:                                                                           `open /Users/[name]/Library/till.db: denied`,
		`open /home/anna: denied`:                            `open /home/[name]: denied`,
		`open C:\Users\Anna Schmidt\AppData\till.db: denied`: `open C:\Users\[name]\AppData\till.db: denied`,
		`open "C:\\Users\\Anna\\AppData\\till.db": denied`:   `open "C:\\Users\\[name]\\AppData\\till.db": denied`,
		`open C:\Users\Anna Schmidt`:                         `open C:\Users\[name]`,
		// JSON keeps its form.
		`body {"vouchers":[{"id":"GS-2026-004711","n":1},{"n":2,"id":"GS-2026-009999"}],"sale_id":"s-12345"}`: `body {"vouchers":[{"id":"…4711","n":1},{"n":2,"id":"…9999"}],"sale_id":"s-12345"}`,
		`body {"voucher_ids":["GS-2026-004711","GS-2026-009999", "GS-2026-008888"],"note":"plain"}`:           `body {"voucher_ids":["…4711","…9999", "…8888"],"note":"plain"}`,
		`reply "{\"voucher_ids\":[\"GS-2026-004711\",\"GS-2026-009999\"]}"`:                                   `reply "{\"voucher_ids\":[\"…4711\",\"…9999\"]}"`,
		`body {"voucher_id":"GS\"2026\"004711"}`:                                                              `body {"voucher_id":"…4711"}`,
		`body {"voucher_ids":["GS-2026-004711","GS-2026-0099`:                                                 `body {"voucher_ids":["…4711","…0099`,
		`GET /x?q=%7B%22voucher_id%22%3A%22GS-2026-004711%22%7D&a=1 500`:                                      `GET /x?q=%7B%22voucher_id%22%3A%22%E2%80%A64711%22%7D&a=1 500`,
		`GET /x?q=%7b%22vouchers%22%3a%5b%7b%22id%22%3a%22GS-2026-004711%22%7d%5d%7d 500`:                     `GET /x?q=%7B%22vouchers%22%3A%5B%7B%22id%22%3A%22%E2%80%A64711%22%7D%5D%7D 500`,
		`GET /x?q=%7B%22item%22%3A%22A-2026-004711%22%7d 500`:                                                 `GET /x?q=%7B%22item%22%3A%22A-2026-004711%22%7d 500`,
		`body {"voucher_id":"GS-2026-004711","amount":5}`:                                                     `body {"voucher_id":"…4711","amount":5}`,
		`body {"voucher": {"id": "GS-2026-004711"}}`:                                                          `body {"voucher": {"id": "…4711"}}`,
		`reply "{\"voucher_code\":\"GS-2026-004711\"}"`:                                                       `reply "{\"voucher_code\":\"…4711\"}"`,
		`Get "https://10.0.0.5/x?voucher=GS-2026-004711&a=1": EOF`:                                            `Get "https://10.0.0.5/x?voucher=…4711&a=1": EOF`,
		`lookup voucher_id=GS-2026-004711: boom`:                                                              `lookup voucher_id=…4711: boom`,
		`voucher "GS/2026/004711" is void`:                                                                    `voucher "…4711" is void`,
		`sync voucher redeem GS/2026/004711 for sale s-1: boom`:                                               `sync voucher redeem …4711 for sale s-1: boom`,
		`GET /api/sync/vouchers/GS/2026/004711/redeem 500`:                                                    `GET /api/sync/vouchers/…4711/redeem 500`,
		`voucher import "/var/lib/till/list.csv": denied`:                                                     `voucher import "/var/lib/till/list.csv": denied`,
		`voucher call "https://10.0.0.5/api/x": EOF`:                                                          `voucher call "https://10.0.0.5/api/x": EOF`,
		`open /Users/Jane Doe/Library/till.db: denied`:                                                        `open /Users/[name]/Library/till.db: denied`,
		`open "/home/jane van doe/till.db": denied`:                                                           `open "/home/[name]/till.db": denied`,
		`copy /home/anna to /tmp/x`:                                                                           `copy /home/[name] to /tmp/x`,
		// Personal data by its shape (second review).
		`customer lookup failed for jane.doe+x@example.co.uk: boom`:             `customer lookup failed for [email]: boom`,
		`call +44 7700 900123 or 07700 900123 or +49 (30) 1234567`:              `call [phone] or [phone] or [phone]`,
		`iban GB82WEST12345698765432 and GB82 WEST 1234 5698 7654 32`:           `iban [iban] and [iban]`,
		`redeem: {"voucher_id":123456789012,"amount":5}`:                        `redeem: {"voucher_id":…9012,"amount":5}`,
		`voucher_id: IIII-888888 not found`:                                     `voucher_id: …8888 not found`,
		`map[voucher_id:MMMM-343434 amount:5]`:                                  `map[voucher_id:…3434 amount:5]`,
		`{VoucherID:NNNN-565656 Amount:5}`:                                      `{VoucherID:…5656 Amount:5}`,
		`gift card KKKK-000000 not found`:                                       `gift card …0000 not found`,
		`voucher number LLLL-121212 not found`:                                  `voucher number …1212 not found`,
		`GET /x?f=%257B%2522voucher_id%2522%253A%2522CCCC-333333%2522%257D 500`: `GET /x?f=%257B%2522voucher_id%2522%253A%2522%25E2%2580%25A63333%2522%257D 500`,
		// A message under a voucher key is not a number.
		`{"voucher_error":"balance too low for this sale","voucher_status":"active"}`: `{"voucher_error":"balance too low for this sale","voucher_status":"active"}`,
		// Untouched: nothing here names a person or a voucher.
		`sync: main till unreachable since 10:00`:                           `sync: main till unreachable since 10:00`,
		`stock went to -3 after sale R-7, expected 4`:                       `stock went to -3 after sale R-7, expected 4`,
		`[page-error] GET /items/42 500: load item: locked`:                 `[page-error] GET /items/42 500: load item: locked`,
		`printer device "/dev/usb/lp0" is busy`:                             `printer device "/dev/usb/lp0" is busy`,
		`list users: database is locked`:                                    `list users: database is locked`,
		`backup at 2026-12-24 12:00:01 took 1234 ms, order 100245, v0.45.1`: `backup at 2026-12-24 12:00:01 took 1234 ms, order 100245, v0.45.1`,
		`sale R-7 total 12.50 at 0x1f00 tid 4096 8192 16384`:                `sale R-7 total 12.50 at 0x1f00 tid 4096 8192 16384`,
		`the gift card was refused`:                                         `the gift card was refused`,
	} {
		got := MaskLine(in)
		if got != want {
			t.Errorf("MaskLine(%q)\n got %q\nwant %q", in, got, want)
		}
		if again := MaskLine(got); again != got {
			t.Errorf("a second pass changed %q to %q", got, again)
		}
		if strings.Contains(got, num) {
			t.Errorf("the whole voucher number is still in %q", got)
		}
	}
}

// The ring is what a bug report and the cloud heartbeat read, so an error
// that names a voucher is masked before it gets there.
func TestProblemsRingHoldsMaskedLines(t *testing.T) {
	ResetRecent()
	t.Cleanup(ResetRecent)
	L().Errorf("sale failed: %v", errors.New(`voucher "GS-2026-004711" (balance 1250, tendered 2000): too low`))
	got := Recent()
	if len(got) != 1 || strings.Contains(got[0].Msg, "GS-2026") || strings.Contains(got[0].Msg, "1250") || !strings.Contains(got[0].Msg, "…4711") {
		t.Fatalf("ring holds %+v", got)
	}
}
