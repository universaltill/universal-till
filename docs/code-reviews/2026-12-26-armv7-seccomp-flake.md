# armv7-seccomp: two causes of false alarms (2026-12-26)

Branch `fix/armv7-seccomp-flake`, from `main` `825465a96`. Independent review:
one finding (empty trace) fixed; approval of the difference pending.

Between 22 and 26 December the job ended 177 times and failed 3 times. None was
a fault in the till.

| Run | Step | Cause |
|---|---|---|
| job 160434639009 (`main`, `a26493a6c`) | guard | marker lost in the mixed output |
| job 159775752161 (`07315eb73`) | guard | the same |
| job 160426086421 (`e3f17f9b1`) | simulator | 30 s start limit under the emulator |

## 1. The guard lost the "OK 200" of a good run

`qemu-arm -strace` writes its trace to stderr without a buffer, piece by piece
(`"%d "`, name, arguments, result; `linux-user/strace.c`). The guard put that
and the program's output into one file, so the marker could land inside a trace
line. Two earlier fixes (ut-docs#6755) each added one more pattern. In both
failed runs the trace ends with `exit_group(0)`, which the smoke reaches only
after it printed the marker. A forbidden syscall could have been torn apart and
missed in the same way.

Now `-D` sends the trace to a file of its own. The marker must be a whole line
of the program's output, and the exit code must be 0 (it was ignored before).
A trace without `exit_group` (empty or cut off) is refused; before, an empty
trace passed (found in review).
The list of allowed syscalls and the proof with the unpatched libc are
unchanged.

## 2. The start limit was too short under the emulator

`mobile.Start` waits 30 s. The unpatched control build listened after about
31 s; a normal run needs about 23 s. The smoke is now built with the tag
`armv7smoke`, which gives it 150 s (below the 180 s of the guard and the 300 s
of the simulator). Without the tag the smoke does not build, so nobody gets the
short limit by accident. The app keeps 30 s. The smoke prints how long the
start took. What a slow start does on a real device is ut-docs#8855.

## Proof

Real `qemu-arm` 10.2.1 in an Ubuntu 26.04 container, as in CI.

- A program that prints the marker 3000 times while other threads make
  syscalls, one finished round: the old pattern lost 27 (0.9 %; CI lost 2 of
  177), for example
  `clock_gettime(OK 200`. With separate files 3000 of 3000 were whole lines and
  no program text was in the trace.
- `guard-armv7-seccomp_test.sh`: 7 cases red before the change, all green now.
- The unpatched build is still refused and names `statx` and `clock_gettime64`.
- The simulator is green: unpatched build killed by the filter, patched build
  and control boot (14 to 15 s on this Mac).
- The real smoke with the new guard on a local disk: 40 of 40 runs passed, 12 to
  22 s each. Old and new way take the same time (16 s and 15 to 18 s).
- An earlier 80 runs wrote the trace to a slow shared folder on an overloaded
  Mac. All 40 runs of the old build missed the 30 s limit, and 8 of 40 of the
  new one missed 150 or 180 s. They say nothing about the lost marker, only that
  a machine many times slower than CI still ends in an error, not in a pass.

Not tested: a run of the changed job in CI itself.
