#!/usr/bin/env python3
"""Fails when a plugin bundle says it runs on a till that cannot start it.

A till that lacks one function a plugin imports cannot start the plugin at
all, even when the feature behind it is off (ut-docs#8865). So this reads the
functions from the built .wasm files in the finished bundle and compares them
with min_pos_version in its manifest.

Usage: check-min-till.py <bundle.tar.gz> [till-functions.json]

The original of this file is scripts/plugin-ci/check-min-till.py in
universal-till, and the list is internal/plugins/hostfunctions.json there.
Plugin repositories carry exact copies of both: scripts/check-min-till.py and
scripts/till-functions.json.
"""
import json
import os
import re
import sys
import tarfile

PLACEHOLDER = (1, 0, 0)  # early plugins carry it; it means "any till"
TYPES = {0x7F: "i32", 0x7E: "i64", 0x7D: "f32", 0x7C: "f64"}


class Problem(Exception):
    pass


def version(s):
    """'X', 'X.Y' or 'X.Y.Z', an optional v: the rule of the till."""
    if not isinstance(s, str) or not re.fullmatch(r"\s*v?[0-9]{1,6}(\.[0-9]{1,6}){0,2}\s*", s):
        return None
    parts = [int(p) for p in s.strip().lstrip("v").split(".")]
    return tuple(parts + [0] * (3 - len(parts)))


class Reader:
    def __init__(self, data):
        self.b, self.i = data, 0

    def take(self, n):
        if n < 0 or self.i + n > len(self.b):
            raise Problem("it ends too early")
        self.i += n
        return self.b[self.i - n:self.i]

    def byte(self):
        return self.take(1)[0]

    def num(self):
        out = shift = 0
        while True:
            b = self.byte()
            out |= (b & 0x7F) << shift
            if b < 0x80:
                return out
            shift += 7
            if shift > 63:
                raise Problem("a number is too long")

    def text(self):
        return self.take(self.num()).decode("utf-8", "replace")

    def types(self):
        out = []
        for _ in range(self.num()):
            t = self.byte()
            out.append(TYPES.get(t, "type 0x%02x" % t))
        return out

    def limits(self):
        flags = self.byte()
        self.num()
        if flags & 1:
            self.num()


def till_functions(data):
    """[(name, params, results)] a module imports from the till ("ut")."""
    r = Reader(data)
    if r.take(8) != b"\0asm\x01\0\0\0":
        raise Problem("it is not a WebAssembly module")
    shapes, out = [], []
    while r.i < len(r.b):
        section, body = r.byte(), Reader(r.take(r.num()))
        if section == 1:
            for _ in range(body.num()):
                if body.byte() != 0x60:
                    raise Problem("it has a type this check does not know")
                shapes.append((body.types(), body.types()))
        elif section == 2:
            for _ in range(body.num()):
                module, name, kind = body.text(), body.text(), body.byte()
                if kind == 0:
                    i = body.num()
                    if i >= len(shapes):
                        raise Problem("an import has no type")
                    if module == "ut":
                        out.append((name,) + shapes[i])
                elif kind == 1:
                    body.byte()
                    body.limits()
                elif kind == 2:
                    body.limits()
                elif kind == 3:
                    body.take(2)
                else:
                    raise Problem("it has an import this check does not know")
    return out


def check(bundle, listing):
    with open(listing, encoding="utf-8") as f:
        known = json.load(f)
    with tarfile.open(bundle) as t:
        files = {m.name: t.extractfile(m).read() for m in t.getmembers()
                 if m.isfile() and (m.name == "manifest.json" or m.name.endswith(".wasm"))}
    if "manifest.json" not in files:
        raise Problem("the bundle has no manifest.json")
    manifest = json.loads(files.pop("manifest.json"))

    said = manifest.get("min_pos_version")
    any_till = said is None or (isinstance(said, str) and not said.strip())
    minimum = PLACEHOLDER if any_till else version(said)
    if minimum is None:
        raise Problem("min_pos_version %r is not a version like 0.36.3" % (said,))
    if minimum == PLACEHOLDER:
        any_till, minimum = True, version(known["oldest_counted_till"])

    if manifest.get("runtime") != "wasm" or manifest.get("canonical_type") == "channel":
        return "no till functions to check"
    if not files:
        raise Problem("the manifest says runtime wasm, but the bundle has no .wasm file")

    problems, count = [], set()
    for path in sorted(files):
        try:
            wanted = till_functions(files[path])
        except Problem as e:
            problems.append("%s cannot be read: %s" % (path, e))
            continue
        for name, params, results in wanted:
            count.add(name)
            f = known["functions"].get(name)
            if f is None:
                problems.append("%s: no till in the list has this function. Is the list up to date?" % name)
            elif (params, results) != (f["params"], f["results"]):
                problems.append("%s: the plugin was built for another form of this function" % name)
            elif version(f["since"]) > minimum:
                says = 'any till (min_pos_version is empty or "1.0.0")' if any_till else said.strip()
                problems.append("%s needs till %s, the manifest says %s" % (name, f["since"], says))
    if problems:
        raise Problem("\n  ".join(sorted(set(problems))))
    return "%d till functions, all in till %s" % (len(count), ".".join(map(str, minimum)))


def main(argv):
    if len(argv) not in (2, 3):
        print(__doc__, file=sys.stderr)
        return 2
    here = os.path.dirname(os.path.abspath(__file__))
    listing = argv[2] if len(argv) == 3 else os.path.join(here, "till-functions.json")
    try:
        print("ok: " + check(argv[1], listing))
        return 0
    except (Problem, OSError, ValueError, KeyError, tarfile.TarError) as e:
        print("FAIL: %s:\n  %s" % (os.path.basename(argv[1]), e), file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv))
