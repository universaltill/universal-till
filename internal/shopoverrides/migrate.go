package shopoverrides

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The pre-overrides Menu keys, read once by Migrate and then removed.
const (
	legacyUserHiddenKey = "menu.user_hidden_keys"
	legacyRestoredKey   = "menu.restored_keys"
)

// Store is the slice of the settings store the migration needs.
type Store interface {
	Get(ctx context.Context, key string) (string, bool, error)
	SetMany(ctx context.Context, kv map[string]string) error
	Delete(ctx context.Context, key string) error
}

// Migrate builds the overrides document from what the shop changed before
// the model existed (ADR-0254 decision 9): each ledger `seeded` value whose
// current value differs becomes a setting override; menu.user_hidden_keys
// entries become hidden tile overrides; menu.restored_keys entries become
// shown ones. Then the two old keys are removed. Idempotent: the marker
// MigratedKey is written in the same transaction as the document, and a
// second run changes nothing. Run on the main or single till only (an
// additional till receives the document with the admin bundle). Returns the
// number of overrides created.
func Migrate(ctx context.Context, st Store, now time.Time) (int, error) {
	if done, _, err := st.Get(ctx, MigratedKey); err != nil {
		return 0, fmt.Errorf("shopoverrides: read marker: %w", err)
	} else if done != "" {
		return 0, nil
	}
	raw, _, err := st.Get(ctx, Key)
	if err != nil {
		return 0, err
	}
	doc := Parse(raw)
	created := 0

	ledgerRaw, _, err := st.Get(ctx, LedgerKey)
	if err != nil {
		return 0, err
	}
	if seeded, ok := LedgerSeeded(ledgerRaw); ok {
		for k, seededVal := range seeded {
			if !IsTemplateDefault(k) {
				continue
			}
			cur, _, err := st.Get(ctx, k)
			if err != nil {
				return 0, err
			}
			if cur != "" && cur != seededVal {
				if _, has := doc.Get(KindSetting, k); !has {
					if err := doc.Set(KindSetting, k, cur, now); err == nil {
						created++
					}
				}
			}
		}
	}
	for _, m := range []struct{ key, state string }{{legacyUserHiddenKey, TileHidden}, {legacyRestoredKey, TileShown}} {
		v, _, err := st.Get(ctx, m.key)
		if err != nil {
			return 0, err
		}
		if strings.TrimSpace(v) == "" {
			continue
		}
		var tiles []string
		if err := json.Unmarshal([]byte(v), &tiles); err != nil {
			continue // a malformed old value hid nothing
		}
		for _, t := range tiles {
			if t == "" {
				continue
			}
			if _, has := doc.Get(KindMenu, t); has {
				continue
			}
			if err := doc.Set(KindMenu, t, m.state, now); err == nil {
				created++
			}
		}
	}
	if err := st.SetMany(ctx, map[string]string{Key: doc.Encode(), MigratedKey: "1"}); err != nil {
		return 0, fmt.Errorf("shopoverrides: write: %w", err)
	}
	for _, k := range []string{legacyUserHiddenKey, legacyRestoredKey} {
		if err := st.Delete(ctx, k); err != nil {
			return created, fmt.Errorf("shopoverrides: remove %s: %w", k, err)
		}
	}
	return created, nil
}
