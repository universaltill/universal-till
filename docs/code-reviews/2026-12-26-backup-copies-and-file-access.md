# Review: backup copies and file access (2026-12-26)

- A downloaded or saved backup contains the shop's data. A new machine restored from it must be connected to the cloud in Settings, and says so.
- The till's files are readable only by its own account. When the files are shared on purpose, belong to another account, or sit on a file system that does not take the change, the till leaves the access as it is, writes one line in the log and starts. Nothing changes on Windows.
- A copy put in place by hand is seen as restored data and jumps its receipt numbers.
- A HEAD request for a download makes no copy. A full disk is named in the message.

Tests: `TestBackupCopiesLeaveWithoutTheTillsCloudIdentity`, `TestDatabaseAndBackupsAreOwnerOnly`, `TestBackupThatLeftTheTillRestoresOnANewMachine`, `TestCleanedBackupOverADamagedDatabaseAsksToConnect`, `TestExportedCopyPutInPlaceByHandIsSeenAsRestored`, `TestBackupDownloadHeadMakesNoCopy`, `TestBackupFailureNamesAFullDisk`. Backups from earlier versions restore.

Run on Linux arm64 with separate root, till and desktop accounts, a shared folder, a read-only folder and a FAT disk. Compiled for Windows and Android.

Independent review: approved. The local gate passes (builds, vet, lint, guards, Go tests); browser, Android and iOS checks run in CI.
