// Package sim is an in-memory cryptovision-style TSE card for tests and
// development (ADR-0229 Decision 6). It implements the Mass Storage Class
// block transport (cryptovision.BlockIO), so the real driver code (framing,
// TLV codec, polling, error mapping) runs against it unchanged.
//
// EVERY signature value, serial number and exported TAR it produces is
// marked "NOT SIGNED BY A REAL TSE". A simulated signature is never a fiscal
// signature.
//
// It compiles only under the build tags `tsesim` and `tsecryptovision`, a
// release build (tag `release`) fails to compile with it, and New refuses
// to construct in a release build or in any live fiscal mode
// (tse.RefuseSimulator).
package sim

// Marker is stamped into every simulated signature, serial and export.
const Marker = "NOT SIGNED BY A REAL TSE"
