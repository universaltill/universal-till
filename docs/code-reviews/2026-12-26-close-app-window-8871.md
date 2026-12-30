# Close app closes the desktop window (ut-docs#8871)

**Fault:** the desktop shell looked at the end of its till server only while it waited for the first answer. After **Close app** the server was gone and the window stayed on a dead page. Seen on the released v0.46.1 Mac app; older than that release.

**Change:** `cmd/unitill-desktop/child_end.go` waits for the server's end for as long as the window lives.

- Exit code 0 (Close app, a termination signal): the window closes and the shell ends.
- Any other end (a crash): the window stays, leaves kiosk mode and shows "Universal Till has stopped" with the steps and the log folder.
- Restart app and an update of the portable version keep the server's process, so nothing happens to the window.
- The Linux shell stops the server itself before it replaces its own image: marked as expected, so the window is left alone.
- A server that ends before the window exists is remembered; a destroyed window is never touched.

**Test first:** `child_end_test.go`, four of five tests red before the fix (the fifth guards the Linux case and was green with the empty stub). `w.Terminate` goes through `Dispatch`: on Windows it ends only the calling thread's loop.

**Real run** (Mac app built with `build-app.sh`, own data folder, port 8080 blocked so that it could not join a running till): Restart app kept the window and the same server process; Close app ended the app within a second; a killed server showed the new page.

**Linux run by the reviewer** (Debian container, virtual display, desktop build): a killed server showed the new page; SIGTERM to the server closed the window and ended the shell after about 5 seconds; a normal close logged no crash. The whole `cmd/unitill-desktop` test package passed there.

**Not tested:** any Windows window (CI compiles it), the Close app button itself on Linux, Update and close with a real newer release on the Mac app, a crash during a page load, a real failed restart after an upgrade, a kiosk window after a crash.

**Independent review:** afdb8fff2 was not approved: the page promised that completed sales are kept, which is not true when the data folder was deleted or the disk failed. Fixed, with a test. Four low findings fixed too:

- The shell marks its own stop of the server as expected, so a normal close is not logged as a crash.
- Linux: the stopped page ends the WebKit recovery first, which could have loaded the dead address over it.
- Linux: when the shell cannot restart itself after an upgrade and has already stopped the server, it shows the stopped page.
- The comment on `watchChildEnd` covers Windows.

**Known limit:** without a native window (browser fallback) Close app leaves the browser tab open and the shell ends 30 to 40 seconds later; after a crash the tab shows the browser's own error.

Second review: approved at 7d883fd12, no new findings.
