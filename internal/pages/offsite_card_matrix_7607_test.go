package pages

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/offsitebackup"
)

// ut-docs#7607 design §5: every combination of entitled × blocked × choice ×
// held × hasKey × needs_link, checked against the wording and controls the card
// and the key chip may show. A not-entitled card discloses a possibly held copy
// when the copy is held, or when the owner chose On and it is unconfirmed.
func TestOffsite_CardStatesMatrix(t *testing.T) {
	const (
		restore    = "Cloud copies are encrypted on this till before they leave it."
		keyHere    = "also keeps the backup key"
		privCopy   = "Universal Till holds a wrapped copy"
		lapsed     = "may still hold a wrapped copy"
		statusOn   = "copy of your backup key is kept in the cloud."
		pending    = "no confirmation yet"
		statusOff  = "This till does not send a copy of your backup key"
		offHeld    = "no longer sends a copy"
		blockedTxt = "switched off the cloud copy"
		uploads    = "Backups still go to the cloud, encrypted"
	)
	dump := os.Getenv("MATRIX_DUMP")
	n := 0
	for _, entitled := range []bool{true, false} {
		for _, blocked := range []bool{false, true} {
			for _, choice := range []string{"", "on", "off"} {
				for _, held := range []bool{false, true} {
					for _, hasKey := range []bool{false, true} {
						for _, needsLink := range []bool{false, true} {
							name := fmt.Sprintf("ent=%v_blk=%v_ch=%q_held=%v_key=%v_nl=%v", entitled, blocked, choice, held, hasKey, needsLink)
							mux, d, _ := offsiteMux(t, entitled)
							ctx := context.Background()
							set := func(k, v string) {
								if err := d.Settings.Set(ctx, k, v); err != nil {
									t.Fatal(err)
								}
							}
							if hasKey {
								if _, _, err := offsitebackup.Shared(d.Cfg, d.Db).Uploader.Keys.Generate("st_1"); err != nil {
									t.Fatal(err)
								}
							}
							if choice != "" {
								set(data.OffsiteKeyInCloudKey, choice)
							}
							if blocked {
								set(data.OffsiteEscrowBlockedKey, "1")
							}
							if held {
								set(data.OffsiteCopyHeldKey, "1")
							}
							if needsLink {
								set(data.OffsiteRefusedReasonKey, offsitebackup.ReasonNeedsLink)
							}
							b := getAs(mux, "/ui/backup-cloud-card", &mgrUser).Body.String()
							chip := getAs(mux, "/ui/backup-copy-chip", &mgrUser).Body.String()
							n++
							nl := entitled && needsLink
							has := func(s string) bool { return strings.Contains(b, s) }
							want := map[string]bool{
								restore:                       true,
								keyHere:                       hasKey && !nl,
								privCopy:                      entitled && !blocked && held,
								lapsed:                        !entitled && (held || choice == "on"),
								blockedTxt:                    entitled && blocked,
								uploads:                       entitled && blocked && hasKey && !nl,
								pending:                       entitled && !blocked && choice == "on" && !held,
								`data-pending="true"`:         entitled && !blocked && choice == "on" && !held,
								statusOn:                      entitled && !blocked && choice == "on" && held,
								offHeld:                       entitled && !blocked && choice == "off" && held,
								`data-held="true"`:            entitled && !blocked && choice == "off" && held,
								statusOff:                     entitled && !blocked && choice == "off" && !held,
								`data-testid="cloud-key-ask"`: entitled && !blocked && choice == "" && hasKey,
								"cloud-key-choose-on":         entitled && !blocked && choice == "" && hasKey,
								"cloud-key-change":            entitled && !blocked && choice != "" && hasKey,
								"backup-cloud-now":            entitled,
								"backup-cloud-restore-link":   true,
							}
							for s, w := range want {
								if has(s) != w {
									t.Errorf("%s: %q present=%v want %v", name, s, has(s), w)
								}
							}
							if !entitled && strings.Contains(b, "cloud-key-") {
								t.Errorf("%s: lapsed card shows a cloud-key control", name)
							}
							// one key line at most
							if c := strings.Count(b, `data-testid="cloud-key-status"`); c > 1 {
								t.Errorf("%s: %d key lines", name, c)
							}
							// disclosure never contradicts the status line
							if has(pending) && (has(privCopy) || has(statusOn)) {
								t.Errorf("%s: pending yet claims a copy", name)
							}
							wantChip := entitled && hasKey && choice == "" && !blocked
							if gotChip := strings.Contains(chip, "sb-backup-key-ask"); gotChip != wantChip {
								t.Errorf("%s: chip=%v want %v", name, gotChip, wantChip)
							}
							if dump != "" {
								_ = os.WriteFile(filepath.Join(dump, strings.NewReplacer(`"`, "", "=", "-").Replace(name)+".html"), []byte(b), 0o644)
							}
						}
					}
				}
			}
		}
	}
	t.Logf("%d states checked", n)
}
