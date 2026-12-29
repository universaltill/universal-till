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

## Vazirmatn font (version 33.003, Regular and Bold)

Used by: `internal/print/textraster` (receipts and invoices with Arabic
script, ADR-0294). Embedded in the binary, unmodified.
<https://github.com/rastikerdar/vazirmatn>

Copyright 2015 The Vazirmatn Project Authors
(https://github.com/rastikerdar/vazirmatn). Licensed under the SIL Open Font
License, Version 1.1; the licence text is
`internal/print/textraster/fonts/OFL.txt` and is included in
`web/public/licenses.txt`.

## go-text/typesetting (version 0.3.5)

Used by: `internal/print/textraster` (letter shaping).
<https://github.com/go-text/typesetting>. Offered under "Unlicense OR
BSD-3-Clause"; used here under BSD-3-Clause. The licence text is included in
`web/public/licenses.txt`.

## golang.org/x/text bidirectional algorithm (version 0.45.0, copied source)

Used by: `internal/print/textraster/bidilevel` (`core.go`, `bracket.go`; the
package clause is changed and three unused functions are left out). Copyright 2015 The Go Authors. BSD-3-Clause; the
licence text is `internal/print/textraster/bidilevel/LICENSE`.

The test file `internal/print/textraster/bidilevel/testdata/BidiCharacterTest.txt`
is a trimmed copy of Unicode's (Copyright Unicode, Inc., Unicode License v3);
it is not part of the binary.
