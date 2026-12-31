package selfupdate

import "context"

// Apply and ApplyVersion run an apply at once, without waiting for a quiet
// till. Only tests do that: the app goes through PrepareApply or
// ApplyVersionWhenIdle.
func Apply(ctx context.Context) error { return ApplyVersion(ctx, "") }

func ApplyVersion(ctx context.Context, version string) error {
	return applyVersion(ctx, version, nil)
}
