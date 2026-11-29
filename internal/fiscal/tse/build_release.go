//go:build release

package tse

// ReleaseBuild is true when the binary is built with the `release` tag. A
// simulator must refuse to open in a release build (ADR-0229 Decision 6).
const ReleaseBuild = true
