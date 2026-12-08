//go:build wasip1

// Test guest for the hardware signing seam (ut-docs#7349, ADR-0229 D1): a
// fiscal.sign.ask answerer that signs through device_call with FIXED process
// data. This is NOT the German provider (ut-plugin-tax-de builds the real
// Kassenbeleg-V1 data, #7285); it only proves the sale path end to end:
// start + finish inside the ask, evidence back to core, the class mapping
// (refused -> cannot-sign, outage/not_ready -> unreachable). Generic names.
package main

import (
	"encoding/base64"
	"encoding/json"

	"github.com/universaltill/universal-till/sdk/plugin"
)

const (
	processType = "Kassenbeleg-V1"
	// Fixed, obviously-not-German process data.
	processData = "test-process-data"
)

type answer struct {
	Class            string `json:"class"`
	Tx               string `json:"tx"`
	SignatureCounter uint64 `json:"signature_counter"`
	LogTime          string `json:"log_time"`
	Signature        string `json:"signature"`
	SerialNumber     string `json:"serial_number"`
}

func call(req map[string]string) (answer, error) {
	out, err := plugin.DeviceCall("signing", req)
	if err != nil {
		return answer{}, err
	}
	var a answer
	if err := json.Unmarshal(out, &a); err != nil {
		return answer{}, err
	}
	return a, nil
}

func main() {
	plugin.Run(plugin.Handlers{"*": func(plugin.Event) (any, error) {
		pd := base64.StdEncoding.EncodeToString([]byte(processData))
		s, err := call(map[string]string{"op": "start", "process_type": processType, "process_data": pd})
		if err != nil {
			return []byte(`{"status":"unreachable"}`), nil
		}
		if s.Class != "ok" {
			return statusFor(s.Class), nil
		}
		f, err := call(map[string]string{"op": "finish", "tx": s.Tx, "process_type": processType, "process_data": pd})
		if err != nil {
			return []byte(`{"status":"unreachable"}`), nil
		}
		if f.Class != "ok" {
			return statusFor(f.Class), nil
		}
		tx := uint64(0)
		for _, c := range f.Tx {
			tx = tx*10 + uint64(c-'0')
		}
		b, _ := json.Marshal(map[string]any{"status": "approved", "tse": map[string]any{
			"transaction_number": tx, "signature_counter": f.SignatureCounter, "serial_number": f.SerialNumber,
			"start_time": s.LogTime, "log_time": f.LogTime, "signature": f.Signature,
		}})
		return b, nil
	}})
}

// statusFor maps a seam class onto the ADR-0136 answers: only "refused" is a
// cannot-sign; a card that is missing, busy or not ready is unreachable.
func statusFor(class string) []byte {
	if class == "refused" {
		return []byte(`{"status":"cannot-sign"}`)
	}
	return []byte(`{"status":"unreachable"}`)
}
