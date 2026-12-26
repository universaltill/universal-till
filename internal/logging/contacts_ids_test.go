package logging

import (
	"strings"
	"testing"
)

// A sale id can look like an IBAN: this one starts with two letters and two
// digits, and its first groups pass the check digits. An id in the full UUID
// form stays, so that "sale completed UNSIGNED" still names the sale; a real
// IBAN beside it does not.
func TestMaskLineKeepsIDsAndStillMasksIBANs(t *testing.T) {
	const id = "fc2834b6-3bd7-43e6-981e-3e4ad86af128"
	ibans := []string{
		"DE89370400440532013000", "DE89 3704 0044 0532 0130 00", "DE89-3704-0044-0532-0130-00",
		"AT611904300234573201", "AT61 1904 3002 3457 3201", // whole groups of four: the id could be read on
		"NO9386011117947",
	}
	cases := map[string]string{
		"sale " + id + " completed":                  "sale " + id + " completed",
		"sale " + strings.ToUpper(id) + " completed": "sale " + strings.ToUpper(id) + " completed",
		"till-" + id + ": boom":                      "till-" + id + ": boom",
		"ids " + id + "," + id + " " + id:            "ids " + id + "," + id + " " + id,
		`body {\"sale_id\":\"` + id + `\"}`:          `body {\"sale_id\":\"` + id + `\"}`,
		// A payment's request id: the staff look it up at the provider.
		"authorize_request_id cb530e1a-32ac-4349-bb5b-762acb1f1f60:0:f9f30a20af13cfe1: retry": "authorize_request_id cb530e1a-32ac-4349-bb5b-762acb1f1f60:0:f9f30a20af13cfe1: retry",
		// Not a full id: the check digits decide, as for any other text.
		"ref fc2834b6-3bd7-43e6-981e refused": "ref [iban] refused",
	}
	for _, iban := range ibans {
		cases["pay "+iban+" "+id+" refused"] = "pay [iban] " + id + " refused"
		cases["pay "+id+" "+iban+" refused"] = "pay " + id + " [iban] refused"
		cases["pay "+iban+id+" refused"] = "pay [iban]" + id + " refused"
		cases["pay "+id+iban+" refused"] = "pay " + id + "[iban] refused"
		cases["pay "+iban+"-"+id+" refused"] = "pay [iban]-" + id + " refused"
		cases["pay "+id+"-"+iban+" refused"] = "pay " + id + "-[iban] refused"
		cases["pay ("+iban+"), sale "+id] = "pay ([iban]), sale " + id
	}
	for in, want := range cases {
		got := MaskLine(in)
		if got != want {
			t.Errorf("MaskLine(%q)\n got %q\nwant %q", in, got, want)
		}
		if again := MaskLine(got); again != got {
			t.Errorf("a second pass changed %q to %q", got, again)
		}
	}
}
