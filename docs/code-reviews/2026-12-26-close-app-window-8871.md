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

**Not tested:** the window on Windows and on Linux (CI compiles both), Update and close with a real newer release on the Mac app, a kiosk window after a crash.

**Independent review:** pending.
