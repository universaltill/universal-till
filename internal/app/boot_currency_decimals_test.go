package app

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/pages"
	"github.com/universaltill/universal-till/internal/recovery"
)

// A till that cannot read how its currency is written does not start: the
// refusal goes to the boot-failure screen (which the operator sees on the
// till and can retry from), with its own kind, not only to the log.
func TestRun_CurrencyDecimalsRefusalReachesTheBootFailureScreen(t *testing.T) {
	bootEnv(t)
	origCheck, origServe := currencyDecimalsAtStart, recoveryServe
	t.Cleanup(func() { currencyDecimalsAtStart, recoveryServe = origCheck, origServe })
	currencyDecimalsAtStart = func(context.Context, *sql.DB, *config.Config) error {
		return fmt.Errorf("%w: the till cannot tell how many decimals its currency RWF is written with", pages.ErrCurrencyDecimalsUnknown)
	}
	var got recovery.Failure
	shown := 0
	recoveryServe = func(ctx context.Context, cfg *config.Config, failure recovery.Failure) (recovery.Result, error) {
		shown++
		got = failure
		return recovery.Shutdown, nil
	}
	if err := Run(context.Background()); err != nil {
		t.Fatalf("Run = %v, want nil after the operator shuts the boot-failure screen", err)
	}
	if shown != 1 || got.Kind != recovery.KindCurrencyDecimals {
		t.Fatalf("boot-failure screen shown %d time(s) with kind %q, want once with %q", shown, got.Kind, recovery.KindCurrencyDecimals)
	}
}
