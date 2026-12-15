//go:build tsecryptovision && release

package cryptovision

// A release build must never link the cryptovision driver before the licence
// review (ADR-0229 O-5, Decision 2). This line does not compile on purpose.
const _ = "cryptovision driver must not be linked into a release build: see ADR-0229" + 1 // core-neutral:allow driver moves to the fiscal module repo with #7471
