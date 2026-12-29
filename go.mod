module github.com/universaltill/universal-till

go 1.27.5

require (
	github.com/coder/websocket v1.8.15
	github.com/go-text/typesetting v0.3.5
	github.com/godbus/dbus/v5 v5.2.2
	github.com/google/uuid v1.6.0
	github.com/hashicorp/mdns v1.0.5
	github.com/joho/godotenv v1.5.1
	github.com/pact-foundation/pact-go/v2 v2.4.2
	github.com/skip2/go-qrcode v0.0.0-20200617195104-da1b6568686e
	github.com/tetratelabs/wazero v1.12.0
	// The shared catalogue parser (ADR-0164 §1, ut-docs#4525): this tree's
	// copy via the replace below, so the till and the module can't drift.
	// ut-cloud will require a published catimport/vX.Y.Z tag instead (#4528).
	github.com/universaltill/universal-till/catimport v0.0.0
	// The shared report engine (ut-docs#7947): this tree's copy via the
	// replace below; ut-cloud will require a reportspec/vX.Y.Z tag (slice 2).
	github.com/universaltill/universal-till/reportspec v0.0.0
	// The Go guest SDK (ADR-0121 F4, ut-docs#3951): host tests build their
	// guests against this tree (replace below), never a published tag.
	// replace is not transitive: a module importing this one's packages
	// needs the same replace (or a real sdk/plugin/vX.Y.Z here).
	github.com/universaltill/universal-till/sdk/plugin v0.0.0
	github.com/webview/webview_go v0.0.0-20240831120633-6173450d4dd6
	github.com/xuri/excelize/v2 v2.11.1
	github.com/yuin/goldmark v1.8.5
	golang.org/x/image v0.45.0
	golang.org/x/net v0.65.0
	golang.org/x/sync v0.25.0
	golang.org/x/sys v0.51.0
	golang.org/x/text v0.45.0
	gopkg.in/yaml.v3 v3.0.1
	// Pinned deliberately, not "whatever is latest" (ut-docs#1718). v1.29.10
	// — the version this line used to carry, with a "// or latest" comment
	// that had clearly outlived whoever wrote it — has a TOCTOU race in
	// interruptOnDone: it checks its "done" flag and calls sqlite3_interrupt
	// as two separate steps, so a cancelled query's watcher goroutine can
	// fire the interrupt after its own statement finished and the connection
	// went back to database/sql's pool. Whoever picks that connection up next
	// dies with SQLITE_INTERRUPT, and on a till that meant every query failing
	// until the Android app was force-stopped — the operator seeing only a
	// blank "auth unavailable" page. Upstream put both steps under one mutex
	// ("donemu prevents a TOCTOU logical race between checking the done flag
	// and calling interrupt"). internal/db/interrupt_race_test.go drives the
	// race directly, so a downgrade past the fix fails the build rather than
	// silently re-breaking tills.
	modernc.org/sqlite v1.58.0
)

require (
	github.com/cpuguy83/go-md2man/v2 v2.0.6 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/hashicorp/go-version v1.7.0 // indirect
	github.com/hashicorp/logutils v1.0.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/miekg/dns v1.1.41 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/nfnt/resize v0.0.0-20180221191011-83c6a9932646 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/richardlehane/mscfb v1.0.9 // indirect
	github.com/richardlehane/msoleps v1.0.6 // indirect
	github.com/russross/blackfriday/v2 v2.1.0 // indirect
	github.com/spf13/afero v1.15.0 // indirect
	github.com/spf13/cobra v1.10.1 // indirect
	github.com/spf13/pflag v1.0.9 // indirect
	github.com/tc-hib/go-winres v0.3.3 // indirect
	github.com/tc-hib/winres v0.2.1 // indirect
	github.com/tiendc/go-deepcopy v1.7.2 // indirect
	github.com/urfave/cli/v2 v2.25.7 // indirect
	github.com/xrash/smetrics v0.0.0-20201216005158-039620a65673 // indirect
	github.com/xuri/efp v0.0.3-0.20260924042702-217b81952dec // indirect
	github.com/xuri/nfp v0.0.2-0.20250530014748-2ddeb826f9a9 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/mobile v0.0.0-20260709172247-6129f5bee9d5 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20250324211829-b45e905df463 // indirect
	google.golang.org/grpc v1.73.0 // indirect
	google.golang.org/protobuf v1.36.10 // indirect
	modernc.org/libc v1.75.6 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)

tool (
	github.com/tc-hib/go-winres
	golang.org/x/mobile/cmd/gobind
)

// ADR-0028: patched fork targeting webkit2gtk-4.1 (upstream hardcodes the
// abandoned webkit2gtk-4.0, which Debian 13 trixie / current Raspberry Pi OS
// dropped entirely).
replace github.com/webview/webview_go => ./internal/thirdparty/webview_go

replace github.com/universaltill/universal-till/sdk/plugin => ./sdk/plugin

// replace is not transitive: a module importing this one's packages needs
// the same replace (or a real catimport/vX.Y.Z here).
replace github.com/universaltill/universal-till/catimport => ./catimport

replace github.com/universaltill/universal-till/reportspec => ./reportspec

// ADR-0188 (ut-docs#6300): modernc.org/libc v1.75.6 plus one reviewed patch so
// the armv7 Android build survives the Android 8-10 app seccomp filter (musl's
// statx / clock_gettime64 first-then-fallback gets SIGSYS, not ENOSYS). The
// -ut.N tag is upstream plus scripts/ci/libc-ut.patch and nothing else
// (scripts/ci/guard-libc-fork.sh). A libc bump = re-fork, never edit the tag.
replace modernc.org/libc => github.com/universaltill/modernc-libc v1.75.6-ut.2
