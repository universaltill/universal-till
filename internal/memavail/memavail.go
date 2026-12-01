// Package memavail reads the host's available memory (Linux
// /proc/meminfo MemAvailable). Off Linux, or when the file is unreadable, it
// reports ok=false and callers must treat that as "no floor" (ut-docs#6384,
// ADR-0176 §12).
package memavail

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// Available returns MemAvailable in bytes.
func Available() (uint64, bool) { return AvailableFrom("/proc/meminfo") }

// AvailableFrom parses the "MemAvailable: N kB" line of a /proc/meminfo
// format file, in bytes.
func AvailableFrom(path string) (uint64, bool) {
	f, err := os.Open(path) //nolint:gosec // fixed /proc path (tests pass a temp file)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "MemAvailable:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, false
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, false
		}
		return kb << 10, true
	}
	return 0, false
}
