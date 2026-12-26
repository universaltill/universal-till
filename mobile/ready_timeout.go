//go:build !armv7smoke

package mobile

import "time"

// readyTimeout is how long Start waits for the server on a real device.
const readyTimeout = 30 * time.Second
