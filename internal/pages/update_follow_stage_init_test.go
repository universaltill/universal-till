package pages

import "context"

// The follow tests drive followTick, which now stages early. Without a
// stub the stage would reach the real network and the real stage folder.
func init() {
	autoUpdateStageVersion = func(context.Context, string) (string, error) { return "", nil }
}
