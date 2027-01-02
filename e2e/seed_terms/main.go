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

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}

// seedUsers adds who signs in on the till of terms-window.spec.ts.
func seedUsers(repo *data.AuthRepo) {
	ctx := context.Background()
	for _, u := range [][3]string{{"terms-manager", "admin", "482913"}, {"terms-cashier", "cashier", "135790"}} {
		id, err := repo.CreateUser(ctx, u[0], u[0], u[1])
		if err != nil {
			fatalf("seed %s: %v", u[0], err)
		}
		hash, err := auth.HashPIN(u[2])
		if err != nil {
			fatalf("hash: %v", err)
		}
		if err := repo.SetUserPIN(ctx, id, hash); err != nil {
			fatalf("pin of %s: %v", u[0], err)
		}
	}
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
	values := map[string]string{termsnotice.KeyPulled: string(ask), "setup.completed": "true"}
	if os.Getenv("UT_E2E_TERMS_USERS") == "1" { // named, so that no other question stands in the way
		values["store.name"], values["till.name"], values["store.city"] = "Demo Shop", "Front till", "Leeds"
	}
	for key, value := range values {
		if err := settings.Set(context.Background(), key, value); err != nil {
			fatalf("seed %s: %v", key, err)
		}
	}
	if os.Getenv("UT_E2E_TERMS_USERS") == "1" {
		seedUsers(data.NewAuthRepo(conn.DB))
	}
	fmt.Println("terms question seeded")
}
