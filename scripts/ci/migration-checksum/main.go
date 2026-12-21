// Command migration-checksum prints "<checksum>  <path>" for each migration
// file named on the command line, using the till's own migration checksum
// (comment-stripped, whitespace-normalised) so guard-migration-tag-compare.sh
// never reimplements it (ut-docs#8162).
package main

import (
	"fmt"
	"os"

	"github.com/universaltill/universal-till/internal/db"
)

func main() {
	for _, p := range os.Args[1:] {
		b, err := os.ReadFile(p)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("%s  %s\n", db.MigrationChecksum(string(b)), p)
	}
}
