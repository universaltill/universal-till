package signingdevice

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Seam limits (design 1.2). A request over MaxRequestBytes never reaches the
// card.
const (
	MaxRequestBytes     = 128 << 10
	maxProcessTypeBytes = 100
)

type request struct {
	Op          string `json:"op"`
	Tx          string `json:"tx"`
	ProcessType string `json:"process_type"`
	ProcessData string `json:"process_data"`
	Additional  string `json:"additional_data"`
}

// answer is the one JSON shape that crosses the seam. No Detail, no path, no
// vendor code (design 1.2).
type answer struct {
	Class            tse.Class `json:"class"`
	Kind             tse.Kind  `json:"kind,omitempty"`
	Retryable        *bool     `json:"retryable,omitempty"`
	Error            string    `json:"error,omitempty"`
	Tx               string    `json:"tx,omitempty"`
	SignatureCounter uint64    `json:"signature_counter,omitempty"`
	LogTime          string    `json:"log_time,omitempty"`
	LogTimeRaw       string    `json:"log_time_raw,omitempty"`
	Signature        string    `json:"signature,omitempty"`
	SerialNumber     string    `json:"serial_number,omitempty"`
	OpenTx           []string  `json:"open_transactions,omitempty"`
	// status op
	State        State     `json:"state,omitempty"`
	Serial       string    `json:"serial,omitempty"`
	Warnings     []Warning `json:"warnings,omitempty"`
	Capabilities *caps     `json:"capabilities,omitempty"`
}

type caps struct {
	CanSignOffline bool `json:"can_sign_offline"`
	SupportsUpdate bool `json:"supports_update"`
}

func marshal(a answer) []byte {
	b, _ := json.Marshal(a)
	return b
}

func badRequest(why string) []byte {
	return marshal(answer{Class: "error", Error: why})
}

func classAnswer(op string, err error) answer {
	k := tse.KindOf(err)
	if k == "" {
		// A context deadline or other non-driver error: an outage, retryable.
		k = tse.KindTimeout
	}
	t := false
	if e, ok := err.(*tse.Error); ok {
		t = e.Retryable
	}
	return answer{Class: tse.ClassOf(op, k), Kind: k, Retryable: &t}
}

func evidence(r tse.TransactionResult) answer {
	a := answer{Class: tse.ClassOK, SignatureCounter: r.SignatureCounter,
		Signature: base64.StdEncoding.EncodeToString(r.Signature), SerialNumber: hex.EncodeToString(r.SerialNumber)}
	if r.TransactionNumber != 0 {
		a.Tx = strconv.FormatUint(r.TransactionNumber, 10)
	}
	if t, ok := tse.LogTimeOf(r.LogTime); ok {
		a.LogTime = t.Format(time.RFC3339)
	} else if len(r.LogTime) > 0 {
		a.LogTimeRaw = base64.StdEncoding.EncodeToString(r.LogTime)
	}
	return a
}

// Call is the device_call seam (device "signing"): req is the JSON of design
// 1.2, the return is the JSON answer. The caller (the host function) has
// already checked permission, ownership and Enabled; Call never opens the
// card and never waits for maintenance. pluginID is for the caller's log only.
func (s *Service) Call(ctx context.Context, _ string, req []byte) []byte {
	if len(req) > MaxRequestBytes {
		return badRequest("request_too_large")
	}
	var r request
	if err := json.Unmarshal(req, &r); err != nil {
		return badRequest("malformed_request")
	}
	switch r.Op {
	case "status":
		return s.statusAnswer()
	case "start", "update", "finish", "cancel", "open_transactions":
	default:
		return badRequest("unknown_op")
	}
	ref := tse.SaleRef{ProcessType: r.ProcessType}
	if r.Op != "open_transactions" {
		if len(r.ProcessType) > maxProcessTypeBytes {
			return badRequest("process_type_too_long")
		}
		var err error
		if ref.ProcessData, err = base64.StdEncoding.DecodeString(r.ProcessData); err != nil {
			return badRequest("malformed_process_data")
		}
		if ref.AdditionalData, err = base64.StdEncoding.DecodeString(r.Additional); err != nil {
			return badRequest("malformed_additional_data")
		}
		if r.Op != "start" {
			n, err := strconv.ParseUint(r.Tx, 10, 64)
			if err != nil || n == 0 {
				return badRequest("malformed_tx")
			}
			ref.TxNumber = n
		}
	}
	// Claim the card without waiting for maintenance and without outliving
	// the caller's deadline.
	if s.maint.Load() {
		return marshal(answer{Class: tse.ClassNotReady, Kind: tse.KindBusy})
	}
	s.mu.Lock()
	opened, prov, dev := s.opened, s.prov, s.deps.Dev
	s.mu.Unlock()
	if !opened || prov == nil {
		k := s.Status().Kind
		if k == "" {
			k = tse.KindDeviceNotFound
		}
		return marshal(answer{Class: tse.ClassNotReady, Kind: k})
	}
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return marshal(answer{Class: tse.ClassOutage, Kind: tse.KindTimeout})
	}
	defer s.release()
	if !s.isStarted() {
		return marshal(answer{Class: tse.ClassNotReady, Kind: tse.KindDeviceNotFound})
	}
	if s.maint.Load() {
		return marshal(answer{Class: tse.ClassNotReady, Kind: tse.KindBusy})
	}
	var (
		res tse.TransactionResult
		err error
	)
	switch r.Op {
	case "start":
		res, err = prov.Start(ctx, ref)
	case "update":
		res, err = prov.Update(ctx, ref)
	case "finish":
		res, err = prov.Finish(ctx, ref)
	case "cancel":
		err = prov.Cancel(ctx, ref)
	case "open_transactions":
		var open []uint64
		if open, err = dev.GetOpenTransactions(ctx); err == nil {
			a := answer{Class: tse.ClassOK, OpenTx: []string{}}
			for _, n := range open {
				a.OpenTx = append(a.OpenTx, strconv.FormatUint(n, 10))
			}
			return marshal(a)
		}
	}
	if err != nil {
		s.noteError(err)
		return marshal(classAnswer(r.Op, err))
	}
	if r.Op == "cancel" {
		return marshal(answer{Class: tse.ClassOK})
	}
	return marshal(evidence(res))
}

func (s *Service) statusAnswer() []byte {
	st := s.Status()
	return marshal(answer{Class: tse.ClassOK, State: st.State, Serial: st.Serial, Warnings: st.Warnings,
		Capabilities: &caps{CanSignOffline: st.CanSignOffline, SupportsUpdate: st.SupportsUpdate}})
}
