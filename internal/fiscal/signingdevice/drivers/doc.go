// Package drivers registers the hardware signing-device drivers a build
// links. With no build tag this package registers nothing, so every release
// build has an empty registry and `hardware_tse` is not selectable
// (ADR-0226 Decision 1, ADR-0229 Decision 2). The registration files live
// here and not in package signingdevice because the cryptovision package
// imports signingdevice (its VolumeLocator), which would be a cycle.
package drivers
