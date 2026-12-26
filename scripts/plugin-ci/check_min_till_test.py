#!/usr/bin/env python3
"""Tests for check-min-till.py (ut-docs#8865). Run: python3 scripts/plugin-ci/check_min_till_test.py"""
import io
import json
import os
import subprocess
import sys
import tarfile
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
CHECK = os.path.join(HERE, "check-min-till.py")
REAL_LIST = os.path.join(HERE, "..", "..", "internal", "plugins", "hostfunctions.json")
I32, I64 = 0x7F, 0x7E

LIST = {
    "oldest_counted_till": "0.10.0",
    "functions": {
        "log_write": {"since": "0.10.0", "params": ["i32", "i32"], "results": []},
        "at_floor": {"since": "0.10.0", "params": [], "results": ["i32"]},
        "after_floor": {"since": "0.10.1", "params": [], "results": ["i32"]},
        "connect": {"since": "0.43.0", "params": ["i32"], "results": ["i32"]},
        "big": {"since": "0.36.10", "params": ["i32"], "results": ["i64"]},
    },
}


def leb(n):
    out = b""
    while True:
        b, n = n & 0x7F, n >> 7
        out += bytes([b | (0x80 if n else 0)])
        if not n:
            return out


def vec(items):
    return leb(len(items)) + b"".join(items)


def text(s):
    return leb(len(s.encode())) + s.encode()


def wasm(*imports):
    """A module that imports (module, name, params, results) and nothing else."""
    types = [b"\x60" + vec([bytes([p]) for p in ps]) + vec([bytes([r]) for r in rs]) for _, _, ps, rs in imports]
    imps = [text(m) + text(n) + b"\x00" + leb(i) for i, (m, n, _, _) in enumerate(imports)]
    # A memory import in between: only functions count.
    imps.insert(0, text("env") + text("memory") + b"\x02\x00\x01")
    sec = lambda i, body: bytes([i]) + leb(len(body)) + body
    return b"\0asm\x01\0\0\0" + sec(0, text("name")) + sec(1, vec(types)) + sec(2, vec(imps))


LOG = ("ut", "log_write", [I32, I32], [])
CONNECT = ("ut", "connect", [I32], [I32])


class CheckMinTill(unittest.TestCase):
    def run_check(self, minimum, *modules, manifest=None, files=None, use=None):
        m = {"id": "com.example.p", "version": "1.2.3", "runtime": "wasm", "canonical_type": "payment"}
        if minimum is not None:
            m["min_pos_version"] = minimum
        m.update(manifest or {})
        with tempfile.TemporaryDirectory() as d:
            bundle, lst = os.path.join(d, "b.tar.gz"), os.path.join(d, "l.json")
            with open(lst, "w") as f:
                json.dump(LIST, f)
            contents = {"manifest.json": json.dumps(m).encode()}
            for i, w in enumerate(modules):
                contents["bin/plugin%d.wasm" % i] = w
            contents.update(files or {})
            with tarfile.open(bundle, "w:gz") as t:
                for name, data in contents.items():
                    info = tarfile.TarInfo(name)
                    info.size = len(data)
                    t.addfile(info, io.BytesIO(data))
            r = subprocess.run([sys.executable, CHECK, bundle, use or lst], capture_output=True, text=True)
        return r.returncode, r.stdout + r.stderr

    def passes(self, *a, **k):
        rc, out = self.run_check(*a, **k)
        self.assertEqual(rc, 0, out)
        return out

    def fails(self, *words_then_args, words=(), **k):
        rc, out = self.run_check(*words_then_args, **k)
        self.assertEqual(rc, 1, out)
        self.assertNotIn("Traceback", out)
        for w in words:
            self.assertIn(w, out)

    def test_minimum_too_old_names_function_and_version(self):
        self.fails("0.36.3", wasm(LOG, CONNECT), words=["connect", "0.43.0", "0.36.3"])

    def test_equal_and_newer_minimum_pass(self):
        self.passes("0.43.0", wasm(LOG, CONNECT))
        self.passes("v0.43", wasm(LOG, CONNECT))
        self.passes("0.44.1", wasm(CONNECT))

    def test_versions_compare_as_numbers(self):
        self.fails("0.36.9", wasm(("ut", "big", [I32], [I64])), words=["0.36.10"])
        self.passes("0.36.11", wasm(("ut", "big", [I32], [I64])))

    def test_every_module_counts(self):
        self.fails("0.36.3", wasm(LOG), wasm(CONNECT), words=["connect"])

    def test_placeholder_and_missing_minimum_mean_any_till(self):
        for m in ("1.0.0", "1", "1.0", "v1.0.0", " 1.0.0 ", "", None):
            self.passes(m, wasm(LOG, ("ut", "at_floor", [], [I32])))
            self.fails(m, wasm(LOG, ("ut", "after_floor", [], [I32])), words=["after_floor", "0.10.1"])

    def test_unknown_function_fails(self):
        self.fails("0.43.0", wasm(("ut", "not_there", [], [])), words=["not_there"])

    def test_other_shape_fails(self):
        self.fails("0.43.0", wasm(("ut", "connect", [I32, I32], [I32])), words=["connect"])

    def test_other_import_modules_do_not_count(self):
        self.passes("0.36.3", wasm(LOG, ("wasi_snapshot_preview1", "fd_write", [I32], [I32])))

    def test_no_code_and_channel_plugins_pass(self):
        self.passes("0.36.3", manifest={"runtime": "none"})
        self.passes("1.0.0", manifest={"runtime": "none"})
        self.passes("0.36.3", wasm(("channel", "send", [], [])), manifest={"canonical_type": "channel"})

    def test_bad_minimum_fails_also_without_code(self):
        for m in ("latest", "0.36.x", "1.2.3.4", 7):
            self.fails(m, wasm(LOG), words=["min_pos_version"])
            self.fails(m, manifest={"runtime": "none"}, words=["min_pos_version"])

    def test_code_plugin_without_module_fails(self):
        self.fails("0.43.0", words=["no .wasm"])

    def test_unreadable_module_fails(self):
        good = wasm(LOG, CONNECT)
        self.fails("0.43.0", b"not wasm at all", words=["plugin0.wasm"])
        self.fails("0.43.0", b"", words=["plugin0.wasm"])
        # Cut between two sections, the rest is a valid, shorter module.
        whole, i = set(), 8
        while i < len(good):
            i += 2 + good[i + 1]  # every section here is shorter than 128 bytes
            whole.add(i)
        self.assertEqual(max(whole), len(good))
        for cut in sorted(set(range(9, len(good))) - whole):
            rc, out = self.run_check("0.10.0", good[:cut])
            self.assertNotIn("Traceback", out)
            self.assertEqual(rc, 1, "cut at %d passed: %s" % (cut, out))

    def test_the_real_list_can_be_read(self):
        self.passes("0.43.0", wasm(LOG, ("ut", "payment_connect", [I32] * 8, [I32])), use=REAL_LIST)
        self.fails("0.36.3", wasm(LOG, ("ut", "payment_connect", [I32] * 8, [I32])), use=REAL_LIST, words=["0.43.0"])


if __name__ == "__main__":
    unittest.main()
