# Third-party notices

## cryptovision SE-API for C, V.3.1.3 (cv cryptovision GmbH)

Used by: `internal/fiscal/tse/cryptovision` (build tag `tsecryptovision`; not
part of any release build, ADR-0229).

- The unbuffered-open behaviour in `fileio_linux.go`, `fileio_darwin.go` and
  `fileio_windows.go` follows the reference implementation
  `se_msc_transport_ex.c`; each of those files carries the notice below.
- The Android create mode and the ioSize chunking (`ioSize`/`READ_SIZE`: the
  length of every read and the zero-padded length of every create-mode write)
  in `fileio_createmode_linux.go` follow the same reference file; it carries
  the notice below too.
- The hex test vectors in `frame_test.go` are the worked examples printed in
  the vendor's public SE-API-Docs-C documentation (Transport Layer and MSC
  Transport Adapter pages).
- The Transport Layer wire layouts were written from those public pages.
  The vendor's compiled libraries, `.aar`, `.apk` and `.jar` files are not
  committed, not linked and not run.

```
Copyright (c) 2019-2025
cv cryptovision GmbH
Munscheidstr. 14
45886 Gelsenkirchen
Germany

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

The cryptovision Terms of Use for the TSE and the documentation's own terms
have not been legally reviewed for redistribution (ADR-0229 O-5); nothing
ships until that review is recorded.
