// Command fake_signing_cloud stands in for the cloud's two fiscal connect
// routes (ut-docs architecture/fiskaltrust-easy-connect.md) in
// fiscal-easy-connect.spec.ts. It is in Go and not in node because the key must
// be sealed to the till (HPKE); the real cloud learns the till's public key from
// a check-in, this one reads it from the till's data folder. Every other route
// answers 404, as an older cloud.
//
// Usage: UT_DATA_DIR=<the till's> fake_signing_cloud <port>
package main

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/hpke"
)

func main() {
	if len(os.Args) != 2 || os.Getenv("UT_DATA_DIR") == "" {
		log.Fatal("usage: UT_DATA_DIR=<dir> fake_signing_cloud <port>")
	}
	keys := directivekey.NewAt(filepath.Join(os.Getenv("UT_DATA_DIR"), "secrets", "directive-x25519.key"))
	answer := func(w http.ResponseWriter, data map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/stores/fiscal/provider-connect/cashboxes", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"state": "ready", "environment": "sandbox", "company_name": "Example GmbH", "cashboxes": []map[string]any{
			{"cashbox_id": "3f2b8c1a-0d4e-4a7b-9c11-000000000001", "description": "Counter 1", "outlet_number": 1},
			{"cashbox_id": "3f2b8c1a-0d4e-4a7b-9c11-000000000002", "description": "Counter 2", "outlet_number": 1},
			{"cashbox_id": "3f2b8c1a-0d4e-4a7b-9c11-000000000003", "description": "Garden", "outlet_number": 2},
		}})
	})
	mux.HandleFunc("POST /v1/stores/fiscal/provider-connect/select", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Provider  string `json:"provider"`
			CashboxID string `json:"cashbox_id"`
			RequestID string `json:"request_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		time.Sleep(300 * time.Millisecond) // long enough to see "Connecting"
		rep := keys.Report()
		raw, _ := base64.RawURLEncoding.DecodeString(rep["public_key"])
		pub, err := ecdh.X25519().NewPublicKey(raw)
		if err != nil {
			http.Error(w, "no till key", http.StatusConflict)
			return
		}
		pt, _ := json.Marshal(map[string]any{"v": 1, "provider": in.Provider, "environment": "sandbox", "account_id": in.CashboxID, "access_token": "e2e-fake-value"})
		aad := strings.Join([]string{os.Getenv("UT_MARKETPLACE_STORE_ID"), os.Getenv("UT_MARKETPLACE_DEVICE_ID"), in.RequestID, in.Provider, "sandbox", in.CashboxID}, "\n")
		enc, ct, err := hpke.Seal(pub, []byte("universaltill/fiscal-credential/v1"), []byte(aad), pt)
		if err != nil {
			http.Error(w, "seal", http.StatusInternalServerError)
			return
		}
		b64 := base64.RawURLEncoding.EncodeToString
		answer(w, map[string]any{"provider": in.Provider, "environment": "sandbox", "cashbox_id": in.CashboxID, "request_id": in.RequestID,
			"credential_sealed": "v1." + rep["kid"] + "." + b64(enc) + "." + b64(ct)})
	})
	log.Fatal(http.ListenAndServe("127.0.0.1:"+os.Args[1], mux))
}
