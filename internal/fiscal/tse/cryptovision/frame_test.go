//go:build tsecryptovision

package cryptovision

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Vectors in this file are the worked examples of the cryptovision SE-API-C
// Transport Layer / MSC adapter documentation (V.3.1.3); see
// THIRD-PARTY-NOTICES.md.

func h(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var vendorToken = [4]byte{0xde, 0xad, 0xbe, 0xef}

func TestEncodeBlock_VendorSuspendDisableVector(t *testing.T) {
	got, err := EncodeBlock(vendorToken, modeSuspendDisable, []byte{0, 0})
	if err != nil {
		t.Fatal(err)
	}
	want := h(t, `41 64 56 61 6e 63 45 44 20 53 65 43 75 52 65 20 53 44 2f 4d 4d 43 20 43 41 72 64 01 de ad be ef
		00 02 53 44 00 00`)
	if !bytes.HasPrefix(got, want) {
		t.Fatalf("header mismatch:\n got %x\nwant %x", got[:len(want)], want)
	}
	if len(got)%SectorSize != 0 || len(got) != 512 {
		t.Fatalf("block must be padded to 512, len=%d", len(got))
	}
	if !bytes.Equal(got[len(want):], make([]byte, len(got)-len(want))) {
		t.Fatal("padding must be zero")
	}
}

func TestEncodeBlock_VendorStartVector(t *testing.T) {
	got, err := EncodeBlock(vendorToken, modeNormal, cmdStartAlt())
	if err != nil {
		t.Fatal(err)
	}
	want := h(t, `41 64 56 61 6e 63 45 44 20 53 65 43 75 52 65 20 53 44 2f 4d 4d 43 20 43 41 72 64 01 de ad be ef
		00 06 00 00 5c 54 00 00 00 00`)
	if !bytes.HasPrefix(got, want) {
		t.Fatalf("got %x want %x", got[:len(want)], want)
	}
}

func TestEncodeBlock_RejectsOversize(t *testing.T) {
	_, err := EncodeBlock(vendorToken, 0, make([]byte, BlockSize))
	if tse.KindOf(err) != tse.KindInvalidRequest {
		t.Fatalf("got %v", err)
	}
	if _, err := EncodeBlock(vendorToken, 0, make([]byte, BlockSize-HeaderSize)); err != nil {
		t.Fatalf("exactly 8 KiB is allowed: %v", err)
	}
}

func startResponseBlock(t *testing.T) []byte {
	t.Helper()
	valid := h(t, `41 64 56 61 6e 63 45 44 20 53 65 43 75 52 65 20 53 44 2f 4d 4d 43 20 43 41 72 64 01 00 00 00 00
		00 33 00 31 04 00 1b 32 34 30 33 34 36 20 4d 61 72 20 33 30 20 32 30 32 30 20 32 31 3a 34 37 3a
		30 31 02 00 10 01 04 10 46 f5 00 1b 82 59 ef c8 09 aa f5 4c 67`)
	blk := make([]byte, BlockSize)
	copy(blk, valid)
	return blk
}

func TestDecodeBlock_VendorStartResponse(t *testing.T) {
	// The vendor prints the valid part of the response only (".. 67 ..."):
	// pad it with the 16-byte serial's missing tail so the TLV is whole.
	blk := startResponseBlock(t)
	copy(blk[0x2e+16:], []byte{}) // no-op: tail bytes zero
	st, frag, _ := decodeBlock(blk, vendorToken)
	if st != respValid {
		t.Fatalf("status %v", st)
	}
	if len(frag) != 0x33 {
		t.Fatalf("Lf = %d, want 0x33", len(frag))
	}
	r, err := parseResponse(frag)
	if err != nil || r.errCode != 0 || r.fragmented {
		t.Fatalf("parse: %+v %v", r, err)
	}
	items, err := parseTLVs(r.results)
	if err != nil {
		t.Fatal(err)
	}
	if err := expect(items, "Start", tString, tByteArray); err != nil {
		t.Fatal(err)
	}
	if string(items[0].data) != "240346 Mar 30 2020 21:47:01" {
		t.Fatalf("version %q", items[0].data)
	}
	if len(items[1].data) != 16 {
		t.Fatalf("serial length %d", len(items[1].data))
	}
}

func TestDecodeBlock_PollingRules(t *testing.T) {
	mk := func(mut func(b []byte)) []byte {
		b := make([]byte, BlockSize)
		copy(b, magic)
		copy(b[28:], []byte{1, 2, 3, 4})
		mut(b)
		return b
	}
	cases := []struct {
		name string
		blk  []byte
		want responseStatus
	}{
		{"valid empty", mk(func(b []byte) {}), respValid},
		{"foreign magic", mk(func(b []byte) { b[3] ^= 0xFF }), respNotTSE},
		{"token echoed", mk(func(b []byte) { copy(b[28:], vendorToken[:]) }), respEchoToken},
		{"busy FFFF", mk(func(b []byte) { b[32], b[33] = 0xFF, 0xFF }), respBusy},
		{"timeout FF45", mk(func(b []byte) { b[32], b[33] = 0xFF, 0x45 }), respTimeout},
		{"internal FF07", mk(func(b []byte) { b[32], b[33] = 0xFF, 0x07 }), respInternal},
	}
	for _, c := range cases {
		st, _, x := decodeBlock(c.blk, vendorToken)
		if st != c.want {
			t.Errorf("%s: got %v want %v", c.name, st, c.want)
		}
		if c.want == respInternal && x != 7 {
			t.Errorf("internal code %d", x)
		}
	}
}

func TestParseResponse_ErrorExportAndFragmentation(t *testing.T) {
	r, _ := parseResponse([]byte{0x80, 0x08})
	if r.errCode != 0x8008 {
		t.Fatalf("error code %x", r.errCode)
	}
	r, _ = parseResponse([]byte{0x40, 0x05})
	if r.errCode != 0x4005 {
		t.Fatalf("sd-controller code %x", r.errCode)
	}
	exp := append([]byte{0x90, 0x00, 0, 0, 0, 0, 0, 0, 0, 5}, 'a', 'b', 'c')
	r, _ = parseResponse(exp)
	if !r.export || !r.fragmented || r.exportLen != 5 || string(r.exportData) != "abc" {
		t.Fatalf("export: %+v", r)
	}
	r, _ = parseResponse([]byte{0x00, 0x09, 1, 0, 1, 0})
	if !r.fragmented {
		t.Fatal("Lr larger than the fragment must be flagged fragmented")
	}
}

func TestCommandVectors(t *testing.T) {
	pin := h(t, "0102030405060708")
	cases := []struct {
		name string
		got  []byte
		want string
	}{
		{"AuthenticateUser", cmdAuthenticate("Admin", pin), "5c54 0003 0013 04 0005 41646d696e 02 0008 0102030405060708"},
		{"GetTimeSyncInterval", cmdConfig(cfgTimeSyncInt), "5c54 0011 0005 03 0002 0006"},
		{"StartTransaction", cmdStartTransaction("clientId", []byte("processData"), "whateverProcessType", []byte("additionalData")),
			`5c54 000a 0040 04 0008 636c69656e744964 02 000b 70726f6365737344617461
			 04 0013 776861746576657250726f6365737354797065 02 000e 6164646974696f6e616c44617461`},
		{"FinishTransaction", cmdFinishTransaction(1, "clientId", []byte("lastData"), "maybeYetAnotherProcessType", nil),
			`5c54 000c 0037 02 0001 01 04 0008 636c69656e744964 02 0008 6c61737444617461
			 04 001a 6d61796265596574416e6f7468657250726f6365737354797065`},
	}
	for _, c := range cases {
		if want := h(t, c.want); !bytes.Equal(c.got, want) {
			t.Errorf("%s:\n got %x\nwant %x", c.name, c.got, want)
		}
	}
	got, err := cmdUpdateTimeAt(time.Unix(0x5d94ad38, 0))
	if err != nil || !bytes.Equal(got, h(t, "5c54 0007 0007 02 0004 5d94ad38")) {
		t.Errorf("UpdateTime: %x %v", got, err)
	}
}

func TestCommandLayoutsFromTables(t *testing.T) {
	// Full Start encoding: Lc = 15 (0x0F).
	st := cmdStartFull(4096, false)
	if !bytes.Equal(st, h(t, "5c54 0000 000f 03 0002 1000 02 0003 030100 01 0001 00")) {
		t.Errorf("Start full: %x", st)
	}
	// Parameterless commands: 6 bytes in total.
	for name, c := range map[string][]byte{
		"Initialize": EncodeCommand(cmdInitialize), "Lock": EncodeCommand(cmdLock),
		"GetSerialNumbers": EncodeCommand(cmdGetSerialNumbers),
	} {
		if len(c) != 6 || c[4] != 0 || c[5] != 0 {
			t.Errorf("%s: %x", name, c)
		}
	}
	// RegisterClient deregistration: key serial length zero.
	dereg := cmdRegister("kasse1", nil)
	if !bytes.HasSuffix(dereg, h(t, "02 0000")) {
		t.Errorf("deregister: %x", dereg)
	}
	// ExportData with all "don't care" values.
	exp, err := buildExportData("", tse.ExportFilter{})
	if err != nil {
		t.Fatal(err)
	}
	want := h(t, `5c54 000d 002d 04 0000 02 0004 ffffffff 02 0004 00000000 02 0004 ffffffff
		02 0004 00000000 02 0004 ffffffff 02 0004 ffffffff`)
	if !bytes.Equal(exp, want) {
		t.Errorf("export dont-care:\n got %x\nwant %x", exp, want)
	}
	// Date filters are not guessed.
	now := time.Now()
	if _, err := buildExportData("", tse.ExportFilter{StartDate: &now}); !errorsIsNotImpl(err) {
		t.Errorf("date filter must be stubbed, got %v", err)
	}
}

func errorsIsNotImpl(err error) bool { return tse.KindOf(err) == tse.KindNotImplemented }

func TestUpdateTime_RejectsOutOfRange(t *testing.T) {
	if _, err := cmdUpdateTimeAt(time.Unix(1<<33, 0)); tse.KindOf(err) != tse.KindClockImplausible {
		t.Fatalf("got %v", err)
	}
}

func TestBeNumberRoundTrip(t *testing.T) {
	for _, v := range []uint64{0, 1, 255, 256, 65535, 1 << 40} {
		got, err := fromBE(beNumber(v))
		if err != nil || got != v {
			t.Errorf("%d -> %d %v", v, got, err)
		}
	}
}
