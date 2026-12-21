package plugins

import (
	"context"

	"github.com/tetratelabs/wazero"
)

// SharedCompileCacheForTest, when non-nil, makes every WasmRuntime built
// afterwards in this process share this one in-memory wazero compilation
// cache instead of its own (or the on-disk one), so a test binary compiles
// each distinct guest once (ut-docs#7091). Only a test binary's TestMain sets
// it, before m.Run, and clears it after; production never touches it
// (TestSharedCompileCacheForTest_OnlySetFromTests pins that). It is a var, not
// a setter func, because a func called only from _test.go files reads as
// unreachable to scripts/ci/guard-deadcode-baseline.sh.
var SharedCompileCacheForTest wazero.CompilationCache

// BeforeCompileForTest, when non-nil, runs just before every CompileModule in
// WasmRuntime.compile, with the ctx the compile was given, so a test can hold
// a compile open (a slow first load, ut-docs#7682) or see which ctx reached
// it. Only a test sets it, and clears it on cleanup
// (TestSharedCompileCacheForTest_OnlySetFromTests pins that). A var for the
// same reason as SharedCompileCacheForTest.
var BeforeCompileForTest func(ctx context.Context)
