//go:build !(tsecryptovision && tsesim)

package pages

// No simulator in this build: no signature is ever a simulator's.
func isSimulatorSerial(string) bool { return false }
