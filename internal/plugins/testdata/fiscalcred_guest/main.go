//go:build wasip1

// Test guest for the fiscal_credential_get host function (ADR-0226 amendment
// 2026-12-03): reads the credential once and records the host's return code
// and the answer in plugin storage. Generic names only.
package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/universaltill/universal-till/sdk/plugin"
)

func main() { plugin.Run(plugin.Handlers{"*": handle}) }

func handle(ev plugin.Event) (any, error) {
	out, err := plugin.FiscalCredentialGet()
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
