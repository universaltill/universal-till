//go:build tsecryptovision

package cryptovision

import (
	"encoding/binary"
	"fmt"
	"math"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// PIN and PUK lengths fixed by the TSE (Transport Layer pages).
const (
	pinLen = 8
	pukLen = 10
)

// apiVersion is the 3-byte "API version" parameter of the full Start
// encoding (03 01 00 in the vendor page).
var apiVersion = []byte{0x03, 0x01, 0x00}

// cmdStartAlt is the alternative Start encoding without parameters, accepted
// by all firmware versions.
func cmdStartAlt() []byte { return EncodeCommand(cmdStart) }

// cmdStartFull carries maxresult, API version and the v2.1 integrityCheck.
func cmdStartFull(maxResult uint16, integrityCheck bool) []byte {
	ic := byte(0)
	if integrityCheck {
		ic = 1
	}
	return EncodeCommand(cmdStart, pShort(maxResult), pBytes(apiVersion), pByte(ic))
}

func cmdAuthenticate(user string, pin []byte) []byte {
	return EncodeCommand(cmdAuthenticateUser, pStr(user), pBytes(pin))
}

func cmdLogoutUser(user string) []byte { return EncodeCommand(cmdLogout, pStr(user)) }

func cmdUnblock(user string, puk, newPin []byte) []byte {
	return EncodeCommand(cmdUnblockUser, pStr(user), pBytes(puk), pBytes(newPin))
}

// cmdInitPuk is the TSE v2 encoding: user id, PUK.
func cmdInitPuk(user string, puk []byte) []byte {
	return EncodeCommand(cmdInitializePuk, pStr(user), pBytes(puk))
}

func cmdConfig(sel uint16) []byte { return EncodeCommand(cmdGetConfigData, pShort(sel)) }
func cmdStatus(sel uint16) []byte { return EncodeCommand(cmdGetStatus, pShort(sel)) }

// cmdUpdateTimeAt encodes the new time as a 4-byte big-endian Unix time
// (the vendor example 5D94AD38 is 2019-10-02).
func cmdUpdateTimeAt(t time.Time) ([]byte, error) {
	u := t.Unix()
	if u < 0 || u > math.MaxUint32 {
		return nil, &tse.Error{Kind: tse.KindClockImplausible, Op: "UpdateTime", RemainingTries: -1,
			Detail: "time outside the 32-bit Unix range the TSE accepts"}
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(u))
	return EncodeCommand(cmdUpdateTime, pBytes(b[:])), nil
}

func cmdRegister(clientID string, keySerial []byte) []byte {
	return EncodeCommand(cmdRegisterClient, pStr(clientID), pBytes(keySerial))
}

func cmdStartTransaction(clientID string, processData []byte, processType string, additional []byte) []byte {
	return EncodeCommand(cmdStartTx, pStr(clientID), pBytes(processData), pStr(processType), pBytes(additional))
}

func cmdUpdateTransaction(txNumber uint64, clientID string, processData []byte, processType string) []byte {
	return EncodeCommand(cmdUpdateTx, pBytes(beNumber(txNumber)), pStr(clientID), pBytes(processData), pStr(processType))
}

// cmdFinishTransaction omits the additional-data parameter when it is empty:
// the vendor's worked FinishTransaction example (Lc 0x37) has none, while
// the field table lists it. With data present the table layout is used
// (UNVERIFIED on a card).
func cmdFinishTransaction(txNumber uint64, clientID string, processData []byte, processType string, additional []byte) []byte {
	params := [][]byte{pBytes(beNumber(txNumber)), pStr(clientID), pBytes(processData), pStr(processType)}
	if len(additional) > 0 {
		params = append(params, pBytes(additional))
	}
	return EncodeCommand(cmdFinishTx, params...)
}

// buildExportData encodes ExportData with the documented "don't care" values:
// singular transaction number FFFFFFFF, ranges 00000000..FFFFFFFF, maximum
// records FFFFFFFF, client id empty, dates left as the full range.
func buildExportData(clientID string, f tse.ExportFilter) ([]byte, error) {
	if f.StartDate != nil || f.EndDate != nil {
		return nil, tse.NotImplemented("ExportFilteredTransactionLogs",
			"the date encoding of the ExportData date-range parameters is not stated in the public pages (only the unsigned 32-bit don't-care values are)")
	}
	u32 := func(v uint32) []byte { var b [4]byte; binary.BigEndian.PutUint32(b[:], v); return b[:] }
	opt := func(p *uint64, def uint32) ([]byte, error) {
		if p == nil {
			return u32(def), nil
		}
		if *p > math.MaxUint32-1 {
			return nil, &tse.Error{Kind: tse.KindInvalidRequest, Op: "ExportData", RemainingTries: -1, Detail: "transaction number exceeds 32 bits"}
		}
		return u32(uint32(*p)), nil
	}
	tx, err := opt(f.TransactionNumber, 0xFFFFFFFF)
	if err != nil {
		return nil, err
	}
	from, err := opt(f.StartTransaction, 0)
	if err != nil {
		return nil, err
	}
	to, err := opt(f.EndTransaction, 0xFFFFFFFF)
	if err != nil {
		return nil, err
	}
	maxRec := uint32(0xFFFFFFFF)
	if f.MaxRecords != nil {
		maxRec = *f.MaxRecords
	}
	return EncodeCommand(cmdExportData,
		pStr(clientID), pBytes(tx), pBytes(from), pBytes(to),
		pBytes(u32(0)), pBytes(u32(0xFFFFFFFF)), pBytes(u32(maxRec))), nil
}

// beNumber is the minimal big-endian encoding with at least one byte. The
// pages say numeric values wider than short are "byte array in BIG endian
// byte order" but do not fix the width of a transaction number: the width we
// send is UNVERIFIED on a card, and responses are accepted at any width.
func beNumber(v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	i := 0
	for i < 7 && b[i] == 0 {
		i++
	}
	return b[i:]
}

// fromBE reads a big-endian number of 1..8 bytes.
func fromBE(b []byte) (uint64, error) {
	if len(b) == 0 || len(b) > 8 {
		return 0, fmt.Errorf("numeric field of %d bytes", len(b))
	}
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v, nil
}

// ---- response helpers ---------------------------------------------------------

func expect(items []item, op string, types ...byte) error {
	if len(items) < len(types) {
		return fmt.Errorf("%s: %d result items, want %d", op, len(items), len(types))
	}
	for i, t := range types {
		if items[i].typ != t {
			return fmt.Errorf("%s: result %d has type %02X, want %02X", op, i, items[i].typ, t)
		}
	}
	return nil
}

// txResult decodes the Start/Update/Finish responses (byte arrays in the
// documented order). withNumber is true only for StartTransaction.
func txResult(op string, results []byte, withNumber bool) (tse.TransactionResult, error) {
	items, err := parseTLVs(results)
	if err != nil {
		return tse.TransactionResult{}, err
	}
	want := 4
	if withNumber {
		want = 5
	}
	types := make([]byte, want)
	for i := range types {
		types[i] = tByteArray
	}
	if err := expect(items, op, types...); err != nil {
		return tse.TransactionResult{}, err
	}
	var r tse.TransactionResult
	i := 0
	if withNumber {
		if r.TransactionNumber, err = fromBE(items[0].data); err != nil {
			return r, err
		}
		i = 1
	}
	if r.SignatureCounter, err = fromBE(items[i].data); err != nil {
		return r, err
	}
	r.LogTime = append([]byte(nil), items[i+1].data...)
	r.Signature = append([]byte(nil), items[i+2].data...)
	r.SerialNumber = append([]byte(nil), items[i+3].data...)
	return r, nil
}
