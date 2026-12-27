//go:build wasip1

// Test guest for ut-docs#8922: a signer whose service needs 3 seconds.
package main

import (
	"time"

	"github.com/universaltill/universal-till/sdk/plugin"
)

func main() {
	plugin.Run(plugin.Handlers{"*": func(plugin.Event) (any, error) {
		time.Sleep(3 * time.Second)
		return []byte(`{"status":"approved"}` + "\n"), nil
	}})
}
