// Command seed_terms gives a throwaway e2e till what the cloud sends when a
// shop uses the cloud service without an acceptance on record (ADR-0289): the
// question of the opening page. It must run before the till starts, because the
// till reads "a question waits" at start.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}

func main() {
	dataDir := os.Getenv("UT_DATA_DIR")
	if dataDir == "" {
		fatalf("UT_DATA_DIR must be set")
	}
	conn, err := db.Open(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		fatalf("open db: %v", err)
	}
	defer conn.Close()

	locked := os.Getenv("UT_E2E_TERMS_LOCKED") == "1"
	ask, err := json.Marshal(map[string]any{"store_id": "", "notices": []map[string]any{{
		"locked": locked, "stop_on": locked, "choice_day": map[bool]string{true: "2026-12-30"}[locked],
		"id": termsnotice.AcceptVersion, "document": termsnotice.DocMerchantTerms, "version": enroll.TermsVersion,
		"kind": termsnotice.KindAcceptance, "effective_date": "2026-11-01", "accept_required": true,
		"url": enroll.TermsURL("en"), "dpa_version": enroll.DPAVersion, "dpa_url": enroll.DPAURL("en", false),
		"texts": map[string]any{"en-gb": map[string]string{"title": "Please accept", "body": "Read {url}."}},
	}}})
	if err != nil {
		fatalf("encode the question: %v", err)
	}
	settings := data.NewSettingsRepo(conn.DB)
	for key, value := range map[string]string{termsnotice.KeyPulled: string(ask), "setup.completed": "true"} {
		if err := settings.Set(context.Background(), key, value); err != nil {
			fatalf("seed %s: %v", key, err)
		}
	}
	fmt.Println("terms question seeded")
}
