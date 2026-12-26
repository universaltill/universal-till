package logging

import (
	"math/rand"
	"strings"
	"testing"
)

// A number that its word calls an order, a receipt, a table or an item is no
// phone number; support needs it.
func TestMaskLineKeepsNamedNumbers(t *testing.T) {
	for in, want := range map[string]string{
		"order 0012345678 not printed":     "order 0012345678 not printed",
		"order_id=0012345678 gone":         "order_id=0012345678 gone",
		`receipt no: "0123456789" lost`:    `receipt no: "0123456789" lost`,
		"Table #0123456789 is open":        "Table #0123456789 is open",
		"item number 0123456789 unknown":   "item number 0123456789 unknown",
		"order for 07700900123 failed":     "order for [phone] failed",
		"order 07700 900123 failed":        "order [phone] failed",
		"order phone 07700900123 failed":   "order phone [phone] failed",
		"reorder 07700900123 failed":       "reorder [phone] failed",
		"order 0012345678 for 07700900123": "order 0012345678 for [phone]",
	} {
		if got := MaskLine(in); got != want {
			t.Errorf("MaskLine(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// A UUID is no phone number, whatever stands around it.
func TestMaskLineLeavesUUIDsAlone(t *testing.T) {
	for _, id := range []string{"01234567-89ab-4def-8123-456789012345", "91234567-89ab-4def-8123-456789012345", "00000000-0000-0000-0000-000000000001"} {
		for _, around := range []string{"(%)", "[%]", `"%"`, "+%", "+(%)", "((%))", "(+%)", "%", "0(%", "+44 (%)"} {
			line := "directive " + strings.ReplaceAll(around, "%", id) + " left pending"
			if got := MaskLine(line); got != line {
				t.Errorf("MaskLine(%q)\n got %q", line, got)
			}
			L().Warnf("%s", line)
		}
	}
}

// Whatever a line holds, masking it returns.
func TestMaskLineNeverPanics(t *testing.T) {
	parts := []string{"01234567-89ab-4def-8123-456789012345", "91234567-89ab-4def-8123-456789012345", "0", "00", "4", "123", "0770", "07700900123", "+44", "+", "(", ")", "[", "]", "{", "}", " ", " ",
		"-", ".", "/", ":", "=", "\"", "'", "\\", "\\u0030", "%2B", "%28", "%", "&#40;", "&", "phone", "tel ", "order ", "table #", "barcode ", "voucher_id", "GB82WEST12345698765432", "a@b.example", "@",
		"\xff", "\xc3", "\u200b", "\uff08", "\u0660", "\u6f22", "\n", "x", "user \"", "/Users/"}
	r := rand.New(rand.NewSource(8773))
	for range 30_000 {
		var b strings.Builder
		for range 1 + r.Intn(14) {
			b.WriteString(parts[r.Intn(len(parts))])
		}
		func() {
			defer func() {
				if e := recover(); e != nil {
					t.Fatalf("MaskLine(%q): %v", b.String(), e)
				}
			}()
			MaskLine(b.String())
		}()
	}
}

// Masking runs inside the logger: a fault in it costs the kept line, never the
// till, and the line is not kept as it was.
func TestAFaultInMaskingCostsOnlyTheLine(t *testing.T) {
	was := maskKept
	t.Cleanup(func() { maskKept = was })
	maskKept = func(string) string { panic("index out of range") }
	ResetRecent()
	L().Warnf("call Jane on 07700900123")
	got := Recent()
	if len(got) != 1 || got[0].Msg != maskFailedLine {
		t.Fatalf("kept %+v, want the fixed line", got)
	}
}

// Every warning is masked where it is logged; long runs of digits are the
// slowest lines.
func BenchmarkMaskLineDigits(b *testing.B) {
	for _, part := range []string{"0 ", "+4", "4 "} {
		line := strings.Repeat(part, 5_000)
		b.Run(part, func(b *testing.B) {
			for b.Loop() {
				MaskLine(line)
			}
		})
	}
}
