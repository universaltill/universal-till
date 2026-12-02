//go:build wasip1

// Test guest for the device_call host function (ADR-0229 D1): sends one raw
// request to a device and records the host's return code and the answer in
// plugin storage. Generic names only.
package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/universaltill/universal-till/sdk/plugin"
)

type payload struct {
	Device string          `json:"device"`
	Body   json.RawMessage `json:"body"`
}

func main() { plugin.Run(plugin.Handlers{"*": handle}) }

func handle(ev plugin.Event) (any, error) {
	var p payload
	_ = ev.Decode(&p)
	out, err := plugin.DeviceCall(p.Device, p.Body)
	res := map[string]any{"code": 0, "answer": string(out)}
	var pe *plugin.Error
	if errors.As(err, &pe) {
		res["code"] = pe.Code
	} else if err != nil {
		res["code"] = -3
	}
	b, _ := json.Marshal(res)
	if serr := plugin.StorageSet("results", b); serr != nil {
		return nil, fmt.Errorf("store: %w", serr)
	}
	return nil, nil
}
