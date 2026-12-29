package settings

import (
	"context"
	"database/sql"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

type Store struct {
	repo *data.SettingsRepo
}

func NewStore(db *sql.DB) *Store {
	return &Store{repo: data.NewSettingsRepo(db)}
}

// raw helpers

func (s *Store) Get(ctx context.Context, key string) (string, bool, error) {
	return s.repo.Get(ctx, key)
}

func (s *Store) Set(ctx context.Context, key, value string) error {
	return s.repo.Set(ctx, key, value)
}

// Delete removes a key (no-op when absent).
func (s *Store) Delete(ctx context.Context, key string) error {
	return s.repo.Delete(ctx, key)
}

// CatalogConflicts and ClearCatalogConflicts are the data.SettingsRepo
// methods of the same names (ut-docs#7452): the till-local count of
// uploaded catalogue changes the cloud's row replaced, for the status chip.
func (s *Store) CatalogConflicts(ctx context.Context) (int, time.Time, error) {
	return s.repo.CatalogConflicts(ctx)
}

func (s *Store) ClearCatalogConflictsIfLastAt(ctx context.Context, seenLastAt string) (bool, error) {
	return s.repo.ClearCatalogConflictsIfLastAt(ctx, seenLastAt)
}

// DismissCatalogNotice hides the handover / not-copied chip notice whose stamp
// the chip was drawn with (ut-docs#7444); false when the stamp moved on.
func (s *Store) DismissCatalogNotice(ctx context.Context, dismissedKey, stampKey, seen string) (bool, error) {
	return s.repo.DismissCatalogNotice(ctx, dismissedKey, stampKey, seen)
}

func (s *Store) ClearCatalogConflicts(ctx context.Context) error {
	return s.repo.ClearCatalogConflicts(ctx)
}

// SyncBearerPrev, RotateSyncBearer and AdoptPrevSyncBearer are the
// data.SettingsRepo methods of the same names (ut-docs#5203): the replica's
// previous LAN bearer, kept so a main till restored from an older backup can
// still be reached.
func (s *Store) SyncBearerPrev(ctx context.Context) (string, error) {
	return s.repo.SyncBearerPrev(ctx)
}

func (s *Store) RotateSyncBearer(ctx context.Context, old, fresh string) (bool, error) {
	return s.repo.RotateSyncBearer(ctx, old, fresh)
}

func (s *Store) AdoptPrevSyncBearer(ctx context.Context, failed string) (string, bool, error) {
	return s.repo.AdoptPrevSyncBearer(ctx, failed)
}

// GetOrCreate is data.SettingsRepo.GetOrCreate: the stored value, or
// defaultValue persisted atomically when the key is absent. It makes Store an
// enroll.Settings / discovery.SettingsReader (ut-docs#3307).
func (s *Store) GetOrCreate(ctx context.Context, key, defaultValue string) (string, error) {
	return s.repo.GetOrCreate(ctx, key, defaultValue)
}

// GetByPrefix returns every key/value pair whose key starts with prefix, in
// one query — see SettingsRepo.GetByPrefix.
func (s *Store) GetByPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	return s.repo.GetByPrefix(ctx, prefix)
}

// SetMany upserts every pair in one transaction — all or nothing.
func (s *Store) SetMany(ctx context.Context, kv map[string]string) error {
	return s.repo.SetMany(ctx, kv)
}

// SetManyBeforeFirstSale is data.SettingsRepo.SetManyBeforeFirstSale.
func (s *Store) SetManyBeforeFirstSale(ctx context.Context, kv map[string]string) error {
	return s.repo.SetManyBeforeFirstSale(ctx, kv)
}

// SetManyIfSame is data.SettingsRepo.SetManyIfSame.
func (s *Store) SetManyIfSame(ctx context.Context, kv, seen map[string]string) error {
	return s.repo.SetManyIfSame(ctx, kv, seen)
}

// SetIfReplica is data.SettingsRepo.SetIfReplica: the pairs are written in one
// transaction only while this till still has a sync.primary_url, else
// data.ErrNotReplica (ut-docs#5903).
func (s *Store) SetIfReplica(ctx context.Context, kv map[string]string) error {
	return s.repo.SetIfReplica(ctx, kv)
}

// IsReplica is data.SettingsRepo.IsReplica (uncached).
func (s *Store) IsReplica(ctx context.Context) (bool, error) {
	return s.repo.IsReplica(ctx)
}

// All returns all key/value pairs from settings.
func (s *Store) All(ctx context.Context) (map[string]string, error) {
	return s.repo.All(ctx)
}

// PruneChangeLog, ChangeLogSince and MarkChangeUndone are the setting history
// methods of data.SettingsRepo (ADR-0254, ut-docs#8123).
func (s *Store) PruneChangeLog(ctx context.Context, now time.Time) (int64, error) {
	return s.repo.PruneChangeLog(ctx, now)
}

func (s *Store) ChangeLogSince(ctx context.Context, since time.Time, limit int) ([]data.ChangeLogRow, error) {
	return s.repo.ChangeLogSince(ctx, since, limit)
}

// SeedShopTypeDefaults and ApplyCloudShopTypeDefaults maintain the cache of the
// shop-type defaults (ADR-0254).
func (s *Store) SeedShopTypeDefaults(ctx context.Context) error {
	return s.repo.SeedShopTypeDefaults(ctx)
}

func (s *Store) ReplaceCloudShopTypeDefaults(ctx context.Context, rows []data.ShopTypeDefault) (int, error) {
	return s.repo.ReplaceCloudShopTypeDefaults(ctx, rows)
}

// ShopTypeDefaults is the cached defaults of a shop type (code seed filling gaps).
func (s *Store) ShopTypeDefaults(ctx context.Context, shopType string) (map[string]string, error) {
	return s.repo.ShopTypeDefaults(ctx, shopType)
}

func (s *Store) ChangeLogToUpload(ctx context.Context, now time.Time, limit int) ([]data.ChangeLogRow, error) {
	return s.repo.ChangeLogToUpload(ctx, now, limit)
}

func (s *Store) MarkChangeLogSent(ctx context.Context, ids []string, now time.Time) error {
	return s.repo.MarkChangeLogSent(ctx, ids, now)
}

func (s *Store) MarkChangeUndone(ctx context.Context, entryID, undoEntryID string) error {
	return s.repo.MarkChangeUndone(ctx, entryID, undoEntryID)
}

func (s *Store) ChangeLogGroup(ctx context.Context, groupID string) ([]data.ChangeLogRow, error) {
	return s.repo.ChangeLogGroup(ctx, groupID)
}
