//go:build wasip1

// Test guest for ut-docs#8740: a payment plugin whose card machine approves
// only after waitSeconds, like a customer who takes minutes to pay. Built by
// e2e/seed_slow_card with -ldflags "-X main.waitSeconds=<n>".
package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/sdk/plugin"
)

var waitSeconds = "12"

func main() {
	plugin.Run(plugin.Handlers{
		"*": func(e plugin.Event) (any, error) {
			if !strings.HasSuffix(e.Type, ".authorize") {
				return nil, nil
			}
			n, err := strconv.Atoi(waitSeconds)
			if err != nil {
				return nil, err
			}
			time.Sleep(time.Duration(n) * time.Second)
			return []byte(`{"outcome":"approved","transaction_ref":"txn_slow_` + e.ID[:8] + `"}` + "\n"), nil
		},
	})
}
