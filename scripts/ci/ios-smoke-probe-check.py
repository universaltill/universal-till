#!/usr/bin/env python3
"""Assert the iOS smoke's SmokeProbe report (ut-docs#7448).

usage: ios-smoke-probe-check.py <report.json> [expected_inner_width]

The report is what ios/UniversalTill/SmokeProbe.swift writes: the page the
web view shows must be the sell screen ("/", body.sale-screen) with no
horizontal overflow; on the iPhone SE the layout width must be the expected
375 pt. Exit 0 = ok, 1 = a named failure on stderr.
"""
import json
import sys


def fail(msg):
    print("::error::" + msg, file=sys.stderr)
    sys.exit(1)


def is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


def main(argv):
    if len(argv) not in (2, 3):
        fail("usage: ios-smoke-probe-check.py <report.json> [expected_inner_width]")
    try:
        with open(argv[1], encoding="utf-8") as f:
            r = json.load(f)
    except (OSError, ValueError) as e:
        fail("smoke probe report unreadable: %s" % e)
    if not isinstance(r, dict):
        fail("smoke probe report is not an object")
    for k in ("path", "sale_screen", "inner_width", "scroll_width"):
        if k not in r:
            fail("smoke probe report lacks %r" % k)
    if r["path"] != "/":
        fail("expected the sell screen at '/', the web view shows %r" % (r["path"],))
    if r["sale_screen"] is not True:
        fail("the page at '/' is not the sell screen (body.sale-screen missing)")
    if not is_int(r["inner_width"]) or not is_int(r["scroll_width"]):
        fail("inner_width and scroll_width must be integers")
    if r["scroll_width"] > r["inner_width"]:
        fail("horizontal overflow: scrollWidth %d > innerWidth %d" % (r["scroll_width"], r["inner_width"]))
    if len(argv) == 3:
        want = int(argv[2])
        if r["inner_width"] != want:
            fail("expected layout width %d, got %d" % (want, r["inner_width"]))
    print("probe ok: path=%s innerWidth=%d scrollWidth=%d" % (r["path"], r["inner_width"], r["scroll_width"]))


main(sys.argv)
