package recovery

import (
	"fmt"
	"testing"
)

// A start refused because the till cannot tell its currency's decimals goes
// to the boot-failure screen with its own plain message, not to a log line
// only.
func TestClassify_CurrencyDecimalsRefusal(t *testing.T) {
	f, recoverable := Classify(fmt.Errorf("currency decimals: the till cannot tell how many decimals its currency RWF is written with"))
	if !recoverable || f.Kind != KindCurrencyDecimals {
		t.Fatalf("Classify = %+v recoverable %v, want KindCurrencyDecimals, recoverable", f, recoverable)
	}
	if key := messageKey(f.Kind); key != "recovery.currency_decimals_unknown" {
		t.Fatalf("messageKey = %q", key)
	}
	if got := chipKey(f.Kind); got != "recovery.status.start_paused" {
		t.Fatalf("chipKey = %q", got)
	}
}
