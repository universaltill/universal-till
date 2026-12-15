// Cloud-account credential storage (ADR-0226 amendment 2026-12-03, H2;
// ut-docs#7296). The account id and access token a shop typed at its MAIN
// till for a cloud-cashbox signing provider. Same custody and mechanism as
// SigningDeviceCredentialStore (paths.Data/fiscal, dir 0700, file 0600,
// write-tmp-then-rename, never logged, never in a support bundle, never
// synced) but in its OWN file, so a new provider can be prepared while the
// old one is still active (ADR-0226 D5 step 1).
//
// The token lives on the main till only: never in settings (which replicate
// to satellites), never in our cloud, never in a plugin's own storage. The
// only reader is the fiscal_credential_get host function (internal/plugins),
// which hands it to the active signer for one dispatch.
package fiscal

import (
	"fmt"
	"os"
	"strings"

	"github.com/universaltill/universal-till/internal/paths"
)

// cloudAccountCredentialRelPath sits beside, never inside, the
// signing-device file.
var cloudAccountCredentialRelPath = []string{"fiscal", "cloud_account_credential.json"}

// CloudAccountKind tags the record so a different credential kind never loads
// as a cloud account.
const CloudAccountKind = "cloud_account"

// Environment values a cloud account may carry.
const (
	CloudEnvSandbox    = "sandbox"
	CloudEnvProduction = "production"
)

// CloudAccount is the stored record. Neutral names: Provider is the ADR-0226
// provider value the record belongs to.
type CloudAccount struct {
	Provider    string
	AccountID   string
	AccessToken string
	Environment string
}

// CloudAccountCredentialStore is the file store for the record.
type CloudAccountCredentialStore struct {
	inner *SigningDeviceCredentialStore
}

// NewCloudAccountCredentialStore returns the store at the stable production
// path, paths.Data("fiscal", "cloud_account_credential.json").
func NewCloudAccountCredentialStore() *CloudAccountCredentialStore {
	return &CloudAccountCredentialStore{inner: NewSigningDeviceCredentialStoreAt(paths.Data(cloudAccountCredentialRelPath...))}
}

// Path is where the record lives (custody tests).
func (s *CloudAccountCredentialStore) Path() string { return s.inner.Path() }

// Exists reports whether a record is stored.
func (s *CloudAccountCredentialStore) Exists() bool { return s.inner.Exists() }

// Save persists the record. An empty token (or provider) is refused; the
// directory is created first and the write is atomic.
func (s *CloudAccountCredentialStore) Save(a CloudAccount) error {
	if strings.TrimSpace(a.AccessToken) == "" {
		return fmt.Errorf("cloud account credential store: refusing to store an empty token")
	}
	if strings.TrimSpace(a.Provider) == "" {
		return fmt.Errorf("cloud account credential store: refusing to store a record without a provider")
	}
	return s.inner.Save(map[string]any{
		"kind":         CloudAccountKind,
		"provider":     a.Provider,
		"account_id":   a.AccountID,
		"access_token": a.AccessToken,
		"environment":  a.Environment,
	})
}

// Load reads the record. ok=false with a nil error means nothing is stored; a
// file of another kind or without a token is an error, never a record.
func (s *CloudAccountCredentialStore) Load() (CloudAccount, bool, error) {
	m, ok, err := s.inner.Load()
	if err != nil || !ok {
		return CloudAccount{}, false, err
	}
	str := func(k string) string { v, _ := m[k].(string); return v }
	if str("kind") != CloudAccountKind || strings.TrimSpace(str("access_token")) == "" {
		return CloudAccount{}, false, fmt.Errorf("cloud account credential store: file is not a cloud account record")
	}
	return CloudAccount{Provider: str("provider"), AccountID: str("account_id"), AccessToken: str("access_token"), Environment: str("environment")}, true, nil
}

// Delete removes the record; nothing stored is not an error.
func (s *CloudAccountCredentialStore) Delete() error {
	if err := os.Remove(s.Path()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("cloud account credential store: delete: %w", err)
	}
	return nil
}
