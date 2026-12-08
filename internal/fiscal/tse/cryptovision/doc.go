// Package cryptovision is a pure-Go driver for the cryptovision TSE v2.1,
// reached through the mounted card's single TSE-IO.bin file (ADR-0229
// Decision 2). It implements tse.Device over the vendor's public Transport
// Layer and Mass Storage Class transport adapter documentation.
//
// The package compiles only under the build tag `tsecryptovision`. Until the
// licence review (ADR-0229 O-5) is recorded, no release build or store
// package may set that tag; release_guard.go turns a tagged release build
// into a compile error.
//
// Nothing in this package says a till or card is compliant, certified or
// "TSE-ready" (ADR-0040).
//
// Provenance. The wire layouts in this package were written from the public
// cryptovision SE-API-Docs-C HTML (Transport Layer, MSC adapter and command
// pages, V.3.1.3). The platform-specific unbuffered-open code (fileio_*.go)
// follows the behaviour of the vendor's MIT-licensed se_msc_transport_ex.c
// and carries the vendor's copyright and permission notice. Vendor hex
// vectors used in tests are attributed in THIRD-PARTY-NOTICES.md.
package cryptovision // core-neutral:allow vendor-named package, moves to the fiscal module repo with #7471
