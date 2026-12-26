//go:build armv7smoke

package mobile

import "time"

// readyTimeout for scripts/armv7smoke only, which boots under a CPU emulator:
// there the first start takes 20 to 31 s on a CI runner (run 51889102820
// missed 30 s by about one second). Below the 180 s of guard-armv7-seccomp.sh
// and the 300 s of scripts/armv7sim, so a boot that hangs still says so. Time
// spent on the database does not count (ut-docs#8855): a hang there ends at
// the limit of the script.
const readyTimeout = 150 * time.Second
