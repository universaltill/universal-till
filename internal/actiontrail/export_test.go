package actiontrail

// SwapDefaultForTest installs r as the default ring and returns a restore func.
// Test-only (export_test.go), so deadcode never sees it in the binary.
func SwapDefaultForTest(r *Ring) (restore func()) {
	defMu.Lock()
	prev := def
	def = r
	defMu.Unlock()
	return func() {
		defMu.Lock()
		def = prev
		defMu.Unlock()
	}
}
