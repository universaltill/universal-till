package plugins

// DisableIdleSweepForTest, when true, makes every WasmRuntime built afterwards
// start no plugin-DB idle-sweep goroutine (NewWasmRuntime sets idleSweep to 0),
// so a test binary that calls plugins.Init many times without closing the
// runtime does not leak one ticker goroutine per Sync that reads the clock
// while tests write time.Local (ut-docs#8065). Sync's own CloseIdle on reload
// stays. Only a test binary's TestMain sets it, before m.Run, and clears it
// after; production never touches it (TestDisableIdleSweepForTest_OnlySetFromTests
// pins that). It is a var, not a setter func, because a func called only from
// _test.go files reads as unreachable to scripts/ci/guard-deadcode-baseline.sh.
var DisableIdleSweepForTest bool
