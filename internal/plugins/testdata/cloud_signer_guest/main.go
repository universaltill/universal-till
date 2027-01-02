//go:build wasip1

// Test guest for the easy connection's browser test: a cloud signer whose
// connection test always passes. It signs nothing.
package main

import "github.com/universaltill/universal-till/sdk/plugin"

func main() {
	plugin.Run(plugin.Handlers{"*": func(plugin.Event) (any, error) {
		return map[string]any{"status": "ok", "environments": []string{"sandbox"}}, nil
	}})
}
