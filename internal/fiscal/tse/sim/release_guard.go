//go:build tsesim && release

package sim

// The simulator must never be linked into a release build (ADR-0229
// Decision 6). This line does not compile on purpose.
const _ = "the TSE simulator must not be linked into a release build" + 1
