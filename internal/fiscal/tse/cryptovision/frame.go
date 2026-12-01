//go:build tsecryptovision

package cryptovision

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Wire constants from the vendor's public Transport Layer and MSC adapter
// documentation (V.3.1.3).
const (
	BlockSize          = 8192 // whole communication block, header included
	HeaderSize         = 36   // 32 magic+token, Lc(2), response mode(2)
	SectorSize         = 512  // writes are whole multiples of this
	respOffset         = 34   // response data starts after magic(32) + Lf(2)
	modeNormal         = 0x0000
	modeSuspendDisable = 0x5344 // "SD"
	modeSuspendEnable  = 0x5345 // "SE"
	cmdContinueFrag    = 0xC5
	cmdAbortFrag       = 0xC4

	lfBusy    = 0xFFFF
	lfTimeout = 0xFF45
)

// magic is the 28-byte static part of the header; a 4-byte random token
// follows it.
var magic = []byte{
	0x41, 0x64, 0x56, 0x61, 0x6e, 0x63, 0x45, 0x44, 0x20, 0x53, 0x65, 0x43, 0x75, 0x52, 0x65, 0x20,
	0x53, 0x44, 0x2f, 0x4d, 0x4d, 0x43, 0x20, 0x43, 0x41, 0x72, 0x64, 0x01,
}

// Transport Layer command codes (vendor "Command Codes" table).
const (
	cmdStart            = 0x0000
	cmdGetPinStates     = 0x0001
	cmdInitializePuk    = 0x0002
	cmdAuthenticateUser = 0x0003
	cmdUnblockUser      = 0x0004
	cmdLogout           = 0x0005
	cmdInitialize       = 0x0006
	cmdUpdateTime       = 0x0007
	cmdGetSerialNumbers = 0x0008
	cmdRegisterClient   = 0x0009
	cmdStartTx          = 0x000A
	cmdUpdateTx         = 0x000B
	cmdFinishTx         = 0x000C
	cmdExportData       = 0x000D
	cmdGetCertificates  = 0x000E
	cmdErase            = 0x0010
	cmdGetConfigData    = 0x0011
	cmdGetStatus        = 0x0012
	cmdLock             = 0x0013
	cmdUnlock           = 0x0014
	cmdDisable          = 0x0015
	cmdListClients      = 0x001C
	cmdShutdown         = 0x00FF
)

// GetConfigData selectors (short parameter).
const (
	cfgSigAlgorithm    = 0x0001
	cfgUpdateVariants  = 0x0002
	cfgMaxClients      = 0x0004
	cfgMaxTx           = 0x0005
	cfgTimeSyncInt     = 0x0006
	cfgTimeSyncVar     = 0x0007
	cfgCertificationID = 0x0008
)

// GetStatus selectors (short parameter).
const (
	stClients    = 0x0000
	stCurrentTx  = 0x0001
	stOpenTx     = 0x0002
	stTxCounter  = 0x0003
	stLifeCycle  = 0x0004
	stTotalLog   = 0x0005
	stAvailLog   = 0x0006
	stMinSigCtr  = 0x0007
	stMaxSigCtr  = 0x0008
	stNextSigCtr = 0x0009
)

// TLV data type codes.
const (
	tByte      = 0x01
	tByteArray = 0x02
	tShort     = 0x03
	tString    = 0x04
	tLongArray = 0x05
)

// ---- TLV ------------------------------------------------------------------

func tlv(typ byte, data []byte) []byte {
	out := make([]byte, 3+len(data))
	out[0] = typ
	binary.BigEndian.PutUint16(out[1:3], uint16(len(data)))
	copy(out[3:], data)
	return out
}

func pStr(s string) []byte   { return tlv(tString, []byte(s)) }
func pBytes(b []byte) []byte { return tlv(tByteArray, b) }
func pByte(v byte) []byte    { return tlv(tByte, []byte{v}) }
func pShort(v uint16) []byte {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return tlv(tShort, b[:])
}

type item struct {
	typ  byte
	data []byte
}

// parseTLVs decodes a result sequence strictly: any trailing or truncated
// element is an error.
func parseTLVs(b []byte) ([]item, error) {
	var out []item
	for len(b) > 0 {
		if len(b) < 3 {
			return nil, fmt.Errorf("truncated TLV header (%d bytes left)", len(b))
		}
		l := int(binary.BigEndian.Uint16(b[1:3]))
		if len(b) < 3+l {
			return nil, fmt.Errorf("TLV length %d exceeds remaining %d", l, len(b)-3)
		}
		out = append(out, item{typ: b[0], data: b[3 : 3+l]})
		b = b[3+l:]
	}
	return out, nil
}

// ---- commands ---------------------------------------------------------------

// EncodeCommand builds a Transport Layer command: 5C 54, command code, Lc
// (big endian) and the parameters.
func EncodeCommand(cmd uint16, params ...[]byte) []byte {
	body := bytes.Join(params, nil)
	out := make([]byte, 6, 6+len(body))
	out[0], out[1] = 0x5C, 0x54
	binary.BigEndian.PutUint16(out[2:4], cmd)
	binary.BigEndian.PutUint16(out[4:6], uint16(len(body)))
	return append(out, body...)
}

// EncodeBlock builds the block written to TSE-IO.bin: magic, 4-byte token,
// Lc, response mode, command data, zero-padded to a whole 512-byte multiple.
func EncodeBlock(token [4]byte, mode uint16, data []byte) ([]byte, error) {
	if HeaderSize+len(data) > BlockSize {
		return nil, &tse.Error{Kind: tse.KindInvalidRequest, Op: "EncodeBlock", RemainingTries: -1,
			Detail: fmt.Sprintf("command of %d bytes exceeds the 8 KiB block", len(data))}
	}
	n := HeaderSize + len(data)
	padded := (n + SectorSize - 1) / SectorSize * SectorSize
	b := make([]byte, padded)
	copy(b, magic)
	copy(b[28:32], token[:])
	binary.BigEndian.PutUint16(b[32:34], uint16(len(data)))
	binary.BigEndian.PutUint16(b[34:36], mode)
	copy(b[HeaderSize:], data)
	return b, nil
}

// responseStatus is the polling verdict for one read.
type responseStatus int

const (
	respValid responseStatus = iota
	respBusy
	respTimeout
	respNotTSE
	respEchoToken
	respInternal
)

// decodeBlock applies the vendor's polling rules to one 8 KiB read: static
// header must match, the token must differ from the one sent, Lf FFFF = busy
// (read again), FF45 = TSE timeout, FFxx = internal error xx.
func decodeBlock(block []byte, sent [4]byte) (responseStatus, []byte, int) {
	if len(block) < respOffset || !bytes.Equal(block[:28], magic) {
		return respNotTSE, nil, 0
	}
	if bytes.Equal(block[28:32], sent[:]) {
		return respEchoToken, nil, 0
	}
	lf := int(binary.BigEndian.Uint16(block[32:34]))
	switch {
	case lf == lfBusy:
		return respBusy, nil, 0
	case lf == lfTimeout:
		return respTimeout, nil, 0
	case lf>>8 == 0xFF:
		return respInternal, nil, lf & 0xFF
	}
	if respOffset+lf > len(block) {
		return respNotTSE, nil, 0
	}
	return respValid, block[respOffset : respOffset+lf], 0
}

// ---- response framing -------------------------------------------------------

// response is a decoded Transport Layer response fragment.
type response struct {
	results []byte // general response result TLVs (within this fragment)
	// fragmented: the declared length exceeds what this fragment carries.
	fragmented bool
	export     bool
	exportLen  uint64
	exportData []byte
	errCode    int // non-zero for an error response
}

// parseResponse decodes a fragment: general (Lr(2)+TLVs), export (9000 +
// Lr(8) + data) or error (8xxx). Lr above 0x2000 cannot be a length inside an
// 8 KiB block, so the 40xx SD-controller range is read as an error code.
func parseResponse(frag []byte) (response, error) {
	if len(frag) < 2 {
		return response{}, fmt.Errorf("response fragment of %d bytes", len(frag))
	}
	lr := int(binary.BigEndian.Uint16(frag[:2]))
	switch {
	case lr == 0x9000:
		if len(frag) < 10 {
			return response{}, fmt.Errorf("truncated export header")
		}
		total := binary.BigEndian.Uint64(frag[2:10])
		data := frag[10:]
		return response{export: true, exportLen: total, exportData: data,
			fragmented: total > uint64(len(data))}, nil
	case lr >= 0x8000, lr > BlockSize:
		return response{errCode: lr}, nil
	}
	body := frag[2:]
	if lr > len(body) {
		return response{results: body, fragmented: true}, nil
	}
	return response{results: body[:lr]}, nil
}
