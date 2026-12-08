//go:build (tsecryptovision || tsesim) && release

package drivers

// Registering a hardware driver or the simulator in a release build is
// refused at compile time, like the two guards beside the packages
// themselves (ADR-0229 Decision 2 and 6). This line does not compile on purpose.
const _ = "a hardware TSE driver or the simulator must not be registered in a release build" + 1
