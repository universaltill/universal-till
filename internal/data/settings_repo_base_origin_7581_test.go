package data

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// coreSettingVectorPath is resolved when the package loads: other tests in
// this package change the working directory (os.Chdir), so a relative path
// read later can miss.
var coreSettingVectorPath, _ = filepath.Abs("testdata/core-setting-version-v1.json")

// The version rule of a conditional core-setting write (ut-docs#7581, contract
// shop-config-v1.md 4.2). The file is byte-identical in ut-docs
// reference/contracts and ut-cloud: change all three together.
const coreSettingVectorSHA = "9c742691881c9a4b23412710cc5e8cd59ffd75c1764362dc32c292a4c1d360d8"

func TestSetFromCloud_ContractVector(t *testing.T) {
	raw, err := os.ReadFile(coreSettingVectorPath)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != coreSettingVectorSHA {
		t.Fatalf("contract vector changed (sha256 %x): update ut-docs, universal-till and ut-cloud together", sum)
	}
	var vec struct {
		Cases []struct {
			Name string
			Till *struct {
				Ver    int64
				Origin string
			}
			Directive struct {
				Ver        *int64
				BaseVer    *int64 `json:"base_ver"`
				BaseOrigin string `json:"base_origin"`
			}
			Want string
		}
	}
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatal(err)
	}
	if len(vec.Cases) < 9 {
		t.Fatalf("only %d cases", len(vec.Cases))
	}
	for _, c := range vec.Cases {
		t.Run(c.Name, func(t *testing.T) {
			r, ctx := metaRepo(t), context.Background()
			before := ""
			if c.Till != nil {
				before = "30"
				if err := r.Set(ctx, metaKey, before); err != nil {
					t.Fatal(err)
				}
				if _, err := r.db.ExecContext(ctx, "UPDATE setting_meta SET ver = ?, origin = ? WHERE key = ?", c.Till.Ver, c.Till.Origin, metaKey); err != nil {
					t.Fatal(err)
				}
			}
			d := c.Directive
			want := map[string]error{"applied": nil, "conflict": ErrSettingConflict, "stale_version": ErrSettingStaleVersion}[c.Want]
			if err := r.CheckCloudVersion(ctx, metaKey, d.Ver, d.BaseVer, d.BaseOrigin); !errors.Is(err, want) {
				t.Fatalf("CheckCloudVersion = %v, want %v", err, want)
			}
			if err := r.SetFromCloud(ctx, metaKey, "60", d.Ver, d.BaseVer, d.BaseOrigin); !errors.Is(err, want) {
				t.Fatalf("SetFromCloud = %v, want %v", err, want)
			}
			got, _, _ := r.Get(ctx, metaKey)
			if want == nil && got != "60" || want != nil && got != before {
				t.Fatalf("value = %q after %s", got, c.Want)
			}
		})
	}
}
