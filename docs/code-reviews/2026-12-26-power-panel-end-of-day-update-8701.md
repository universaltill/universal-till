# Power panel: End of day, where the update stands, Update and close (ut-docs#8701, ADR-0290)

Independent review: done by a second agent, which did not write the code. It read the code and ran its own browser and real-update tests; eight findings, listed below, all fixed. Approved at 84358bf85, and again at ef3185ff5 (test-server fix, help pictures). The last commit fixes finding 8 and what CI found.

**What a shop sees**

- **End of day** first, for everybody who may open Reports. A cashier who may not reads that a manager closes the day; the link would end on a refusal page. "Today is not closed yet" stands above it when the till has sales since the last close.
- **One line about the update, always.** 14 states in `power_update_line.go`, each with its own sentence. A test walks all of them and fails on an empty line.
- **Update and close / Update and turn off**, each where the device can do it. The new version starts once, then it closes the app or turns the device off.
- With automatic updates on, a downloaded update is installed by **Close app** and **Turn off the device** themselves (Linux, Raspberry Pi, portable Mac).

**Decisions**

1. **One idle rule.** Nightly install, additional till, Install now, Android install and this panel all use `tillRestartBlocker` plus the switch gate of ADR-0287. Before, the updates looked at the basket and the shift close only, and Install now did not look at the basket at all.
2. An end of day counts as busy while it runs (`eodInFlight`).
3. An install from the panel ends after 12 minutes, so a till that never gets idle sells again. The note for the new version is good for 15.
4. The panel looks for a newer version when the last answered look is older than 15 minutes, and waits 1.5 s at most. A cashier can open the panel, so the look is limited, never per opening.
5. A newer release wins over an older downloaded copy. Found in the container: a broken 0.46.4 on disk hid 0.46.5.
6. With the on-screen keyboard open the panel's top was 152 px above the screen at 1024x600. It is now capped to the space above the keyboard. The panel's messages stand under the PIN instead of at its end.

**Red first**

```
a changing request (a refund) is running, but the till counts as idle for an update
the signing device is in use, but the till counts as idle for an update
end of day runs: idle=true blocker="", want busy with eod_running
open sale: status=202 prepared=true   (Install now under an open sale)
newer release out: offer = {Version:1.1.0 Staged:true ...}
panel top -152 at 1024x600, -160 at 1280x800, -152 at 360x740 with the keyboard open
```

**Real installs** (signed stand-in release server, throwaway key; shop made on the released v0.45.1, then this branch as 0.46.1)

| Case | Result |
|---|---|
| Linux arm64 container, Update and close to 0.46.2 | installed, started once, closed by itself; next start 0.46.2, item still there |
| Linux, plain Close app with 0.46.3 downloaded | the same, with no update button pressed |
| Linux, signed release whose program does not start | refused, till stays open on the old version, item still there |
| Linux, release with another file's signature | refused, the same |
| Linux as root with a stand-in `systemctl`, Update and turn off | 0.46.6 started, then `systemctl poweroff` was called once |
| Linux, sale open | Update and close and Install now both refused with the reason |
| Portable Mac arm64, no connection to the release server, Close app | the downloaded 0.46.2 installed, closed by itself, item still there |

**Not tested**

- A real Raspberry Pi: `sudo` grant, kiosk start, real power-off. The command was only recorded.
- Windows: neither the installer nor its hand-over ran.
- The Mac app (.app) and Android, on a device.
- Two real tills where the additional one follows; covered by Go tests only.
- "The first tap after the PIN is swallowed" (seen twice on 23 December through Chrome automation) did not come back in 22 tries: mouse and touch, press held 150 ms, keyboard on and off, three sizes. Two things that look the same were found and fixed (decision 6). A PIN typed before the panel has loaded is still lost; the panel then says so under the PIN.

**Risks to check**

- An additional till without internet: its panel can wait up to 12 minutes for the answer; it sells meanwhile. After 12 minutes the panel says the update failed. An install that already waits for a quiet moment is not called back and may still come later, as an ordinary follow does.
- The switch gate counts every changing request. A plugin page that posts without a pause can hold an update back; the nightly run then tries again the next night.
- `autoUpdateIdle` is asked again right before the restart, after the files are swapped. A sale started in between keeps the old program running with the new files on disk until it ends (as before this change).
- Other languages: English only here (ADR-0160). Until Weblate has them the new sentences are English on a till in another language.

## Findings on 8e30bb45e and what was done

| # | Finding | Fix and test |
|---|---|---|
| 1 | After today's close, one more sale asked for a second close of the same day | `dayOpen` gives no note when today is closed; `TestDayOpen_OnlyWhenTheDayCanBeClosed` |
| 2 | A promoted till showed the note for sales the previous main till had closed | `dayOpen` uses `eodWindowFrom`; same test (red: "the sale is in the previous main till's close: no note") |
| 3 | Additional till: a second press read the old failure, and the press stayed set and could restart the till later | `powerWatchFollow` waits until the press is taken and clears it at the end; `TestPowerWatchFollow_SecondPress` (red: "the old failure was reported") |
| 4 | The new version ran but did not close: the panel stayed on "Installing" | the panel compares versions, says so and can be used; two browser tests |
| 5 | End of day opened Reports at the top, with the Run button out of sight | the tab is active and its content scrolls into sight; browser test at 1280x720 and 1024x600 (red: tab class "btn secondary") |
| 6 | HIGH. With no internet or a slow line, the till refused sales while the update was fetched (measured by the reviewer: 496 s) | the till sells until the verified file is ready (`powerInstallIdle`), a new sale or Close app stops the download, and no answer in 10 s ends the try (`selfupdate.Attended`). `TestPowerUpdate_SellsUntilTheFileIsReady`, `TestPowerUpdate_ANewSaleStopsIt`, `TestPowerClose_DuringTheDownload`, `TestAttended_NoAnswerFailsFast`, two browser tests (red: "the till refuses sales while the update downloads", "the scan was refused", "close = 409") |
| 7 | Three tests failed after other tests in one process: the harness inherited a stopped context | the harness sets its own; `TestPowerUpdateHarness_IgnoresAStoppedContext` |
| 8 | Low. After a second failed try the older red text stayed above the new one (ut-docs#8849) | hidden at the next confirmed press; browser test |

CI found one more at ef3185ff5: three goroutines without a recover
(`TestNoUnrecoveredGoroutines`). With only the recover, a caught panic left the
update "running" and sales blocked for up to 12 minutes, so it now ends like
any failed update: `TestPowerUpdate_PanicInTheInstall`,
`TestPowerUpdate_PanicInTheFollowWatcher`, `TestPowerAfterUpdate_PanicWhileClosing`
(red: "state:updating", "state:finishing", "sales blocked = true").

The mouse test for the first click failed now and then: it clicked 80 ms after
the keyboard opened, where a digit key still was. The test now waits until the
button is in sight. It is not the swallowed tap the owner saw, which is still
not reproduced.

`TestItemGalleryHandler_CashierGets200ReadOnly` failed once in CI by chance, not
through this change: a picture address ends in its file time in base 36, which
happened to spell "sort". The test now fixes such a stamp (red with the same
message), leaves the stamps out and still finds a planted sort control.
