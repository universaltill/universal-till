//go:build tsecryptovision

package cryptovision

import (
	"encoding/binary"
	"fmt"
)

// Exported wire helpers for the in-memory simulator (tse/sim) and the
// conformance tests: they expose the same framing the driver uses, so the
// simulator exercises the real codec.

// Item is one decoded TLV.
type Item struct {
	Type byte
	Data []byte
}

// TLV type codes.
const (
	TypeByte      = tByte
	TypeByteArray = tByteArray
	TypeShort     = tShort
	TypeString    = tString
	TypeLongArray = tLongArray
)

// Command codes and selectors needed by a card implementation.
const (
	CmdStart            = cmdStart
	CmdGetPinStates     = cmdGetPinStates
	CmdInitializePuk    = cmdInitializePuk
	CmdAuthenticateUser = cmdAuthenticateUser
	CmdUnblockUser      = cmdUnblockUser
	CmdLogout           = cmdLogout
	CmdInitialize       = cmdInitialize
	CmdUpdateTime       = cmdUpdateTime
	CmdGetSerialNumbers = cmdGetSerialNumbers
	CmdRegisterClient   = cmdRegisterClient
	CmdStartTx          = cmdStartTx
	CmdUpdateTx         = cmdUpdateTx
	CmdFinishTx         = cmdFinishTx
	CmdExportData       = cmdExportData
	CmdGetCertificates  = cmdGetCertificates
	CmdErase            = cmdErase
	CmdGetConfigData    = cmdGetConfigData
	CmdGetStatus        = cmdGetStatus
	CmdLock             = cmdLock
	CmdUnlock           = cmdUnlock
	CmdDisable          = cmdDisable
	CmdListClients      = cmdListClients
	CmdShutdown         = cmdShutdown

	CfgUpdateVariants = cfgUpdateVariants
	CfgMaxClients     = cfgMaxClients
	CfgMaxTx          = cfgMaxTx
	CfgTimeSyncInt    = cfgTimeSyncInt
	CfgTimeSyncVar    = cfgTimeSyncVar

	StClients    = stClients
	StCurrentTx  = stCurrentTx
	StOpenTx     = stOpenTx
	StTxCounter  = stTxCounter
	StLifeCycle  = stLifeCycle
	StTotalLog   = stTotalLog
	StAvailLog   = stAvailLog
	StMinSigCtr  = stMinSigCtr
	StMaxSigCtr  = stMaxSigCtr
	StNextSigCtr = stNextSigCtr

	ModeNormal         = modeNormal
	ModeSuspendDisable = modeSuspendDisable
	ModeSuspendEnable  = modeSuspendEnable
	FragContinue       = cmdContinueFrag
	FragAbort          = cmdAbortFrag
)

// TLV encoders.
func Str(s string) []byte   { return pStr(s) }
func Bytes(b []byte) []byte { return pBytes(b) }
func Byte(v byte) []byte    { return pByte(v) }
func Short(v uint16) []byte { return pShort(v) }

// LongArray encodes 32-bit big-endian values.
func LongArray(vs ...uint32) []byte {
	b := make([]byte, 0, 4*len(vs))
	for _, v := range vs {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	return tlv(tLongArray, b)
}

// ParseItems decodes a TLV sequence.
func ParseItems(b []byte) ([]Item, error) {
	in, err := parseTLVs(b)
	if err != nil {
		return nil, err
	}
	out := make([]Item, len(in))
	for i, it := range in {
		out[i] = Item{Type: it.typ, Data: it.data}
	}
	return out, nil
}

// ParseCommandBlock decodes a block as written to TSE-IO.bin.
func ParseCommandBlock(b []byte) (token [4]byte, mode uint16, data []byte, err error) {
	if len(b) < HeaderSize || string(b[:28]) != string(magic) {
		return token, 0, nil, fmt.Errorf("not a TSE command block")
	}
	copy(token[:], b[28:32])
	lc := int(binary.BigEndian.Uint16(b[32:34]))
	mode = binary.BigEndian.Uint16(b[34:36])
	if HeaderSize+lc > len(b) {
		return token, 0, nil, fmt.Errorf("Lc %d beyond block", lc)
	}
	return token, mode, b[HeaderSize : HeaderSize+lc], nil
}

// ParseCommand splits TL command data into code and parameters.
func ParseCommand(data []byte) (cmd uint16, params []Item, err error) {
	if len(data) < 6 || data[0] != 0x5C || data[1] != 0x54 {
		return 0, nil, fmt.Errorf("missing 5C 54 command tag")
	}
	cmd = binary.BigEndian.Uint16(data[2:4])
	lc := int(binary.BigEndian.Uint16(data[4:6]))
	if 6+lc != len(data) {
		return cmd, nil, fmt.Errorf("Lc %d does not match %d data bytes", lc, len(data)-6)
	}
	params, err = ParseItems(data[6:])
	return cmd, params, err
}

// EncodeResponseBlock builds the 8 KiB block the TSE leaves in the file: magic,
// the card's own token, the fragment length Lf and the fragment.
func EncodeResponseBlock(token [4]byte, frag []byte) []byte {
	b := make([]byte, BlockSize)
	copy(b, magic)
	copy(b[28:32], token[:])
	binary.BigEndian.PutUint16(b[32:34], uint16(len(frag)))
	copy(b[respOffset:], frag)
	return b
}

// EncodeBusyBlock is a block with Lf = FFFF (card busy, read again).
func EncodeBusyBlock(token [4]byte) []byte { return rawLf(token, lfBusy) }

// EncodeTimeoutBlock is a block with Lf = FF45 (the card's own timeout).
func EncodeTimeoutBlock(token [4]byte) []byte { return rawLf(token, lfTimeout) }

func rawLf(token [4]byte, lf uint16) []byte {
	b := make([]byte, BlockSize)
	copy(b, magic)
	copy(b[28:32], token[:])
	binary.BigEndian.PutUint16(b[32:34], lf)
	return b
}

// EncodeGeneralResponse is Lr(2) + result TLVs.
func EncodeGeneralResponse(results ...[]byte) []byte {
	var body []byte
	for _, r := range results {
		body = append(body, r...)
	}
	out := binary.BigEndian.AppendUint16(nil, uint16(len(body)))
	return append(out, body...)
}

// EncodeErrorResponse is the 2-byte error code response.
func EncodeErrorResponse(code uint16) []byte { return binary.BigEndian.AppendUint16(nil, code) }

// EncodeExportResponse is 90 00 + 64-bit length + data.
func EncodeExportResponse(data []byte) []byte {
	out := []byte{0x90, 0x00}
	out = binary.BigEndian.AppendUint64(out, uint64(len(data)))
	return append(out, data...)
}

// EncodeExportHeaderOnly claims total bytes but carries only part: a
// fragmented export, as used to test the fragmented-read refusal.
func EncodeExportFragment(total uint64, part []byte) []byte {
	out := []byte{0x90, 0x00}
	out = binary.BigEndian.AppendUint64(out, total)
	return append(out, part...)
}
