# Review: log redactor (2026-12-26)

- The till and cloud copies of the log redactor are identical (`TestRedactMirrorsPOS`).
- Versions, decimals, timestamps, ids and hardware pin numbers stay readable.
- Tests: `internal/logging`, and the plugin tests that read the real log line.

Independent review: approved. The local gate passes (builds, vet, lint, guards, Go tests); browser, Android and iOS checks run in CI.
