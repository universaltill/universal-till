// Package directivekey holds this till's X25519 directive key: the key
// ut-cloud seals owner-set PINs to, so a PIN crosses the cloud without the
// cloud keeping anything it can open (ADR-0115 amendment 2026-09-25; ut-docs
// reference/till-user-directives.md §1-§2). Every till creates and reports
// one (ut-docs#7436 slice 2); only the main till opens main-till seals (PINs,
// plugin secrets, customers) - the replica refusal is the caller's
// (requirePrimaryDirective), not this package's.
//
// Custody mirrors internal/secrets/keystore.go: 32 raw private-key bytes in
// its own file under paths.Data("secrets", ...), directory 0700, file 0600
// (no-ops on Windows, where the data directory's ACL applies), written
// temp-file-then-rename. It is a file, never a database row, which keeps it
// out of the backup snapshot by construction
// (TestSecretsKeyExcludedFromBackupSnapshot in internal/db pins that).
//
// The key is never rotated in place: a new one appears only when the file
// is gone. A file that exists but cannot be parsed is logged (never its
// bytes), left untouched, and the till reports no key; PIN directives then
// fail with ErrKeyGone.
package directivekey

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/universaltill/universal-till/internal/hpke"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
)

// relPath is the key's location under the data root.
var relPath = []string{"secrets", "directive-x25519.key"}

// Info is the HPKE info string of the till-user PIN seal (contract §2).
const Info = "universaltill/till-user-pin/v1"

// CustomersInfo is the HPKE info string of the import_customers payload seal
// (ADR-0168 §5): same key and wire form as a PIN, a different purpose.
const CustomersInfo = "universaltill/import-customers/v1"

// LANPINInfo is the HPKE info of a new PIN an additional till seals to its
// main till (ADR-0115 §1 amendment 2026-12-05, ut-docs#7417; contract §9).
// Distinct from Info so a LAN seal never opens as a cloud directive.
const LANPINInfo = "universaltill/till-user-pin-lan/v1"

// LANPINAAD is the LAN seal's additional data: the requesting till's id,
// the op and the target user id, joined by "\n".
func LANPINAAD(tillID, op, userID string) string {
	return tillID + "\n" + op + "\n" + userID
}

// keySize is the raw X25519 private-key length.
const keySize = 32

// ErrKeyGone is the owner-readable failure for a PIN this till cannot open:
// no key, another key's kid, or a ciphertext that does not open under this
// key for this directive (contract §4, shown verbatim by the cloud).
var ErrKeyGone = errors.New("This PIN was sent to a till key that no longer exists. Set the PIN again.")

// ErrMalformed is a pin_sealed value that is not the v1 wire form.
var ErrMalformed = errors.New("bad pin_sealed")

// Store is the directive key file. Safe for concurrent use.
type Store struct {
	path string

	mu     sync.Mutex
	warned bool // an unusable key file was logged once already

	reportWarned atomic.Bool // a load/create failure in Report was logged once
}

// NewAt returns a store at an explicit path (tests).
func NewAt(path string) *Store { return &Store{path: path} }

// Path is where the key lives on disk.
func (s *Store) Path() string { return s.path }

// AAD is the seal's additional data: store external id, directive id,
// directive type and user id, joined by "\n" (contract §2).
func AAD(storeExternalID, directiveID, directiveType, userID string) string {
	return storeExternalID + "\n" + directiveID + "\n" + directiveType + "\n" + userID
}

// CustomersAAD is the import_customers seal's additional data: store
// external id, directive id, directive type, job id and chunk index, joined
// by "\n" (ADR-0168 §5).
func CustomersAAD(storeExternalID, directiveID, directiveType, jobID string, chunk int) string {
	return storeExternalID + "\n" + directiveID + "\n" + directiveType + "\n" + jobID + "\n" + strconv.Itoa(chunk)
}

// KID is the key id: the first 16 lowercase hex chars of SHA-256 over the
// 32 raw public-key bytes.
func KID(publicKey []byte) string {
	sum := sha256.Sum256(publicKey)
	return hex.EncodeToString(sum[:])[:16]
}

// ParsePublic decodes a {"kid","public_key"} report: public_key is base64url
// without padding of 32 bytes and kid must equal KID of those bytes. Any
// mismatch is ErrMalformed.
func ParsePublic(kid, publicKeyB64 string) (*ecdh.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(publicKeyB64)
	if err != nil || len(raw) != keySize || kid != KID(raw) {
		return nil, ErrMalformed
	}
	pub, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, ErrMalformed
	}
	return pub, nil
}

// SealTo seals pt to pub with the given HPKE info and aad (random ephemeral
// key) and returns the v1 wire form v1.<KID(pub)>.<b64url enc>.<b64url ct>.
func SealTo(pub *ecdh.PublicKey, info, aad string, pt []byte) (string, error) {
	enc, ct, err := hpke.Seal(pub, []byte(info), []byte(aad), pt)
	if err != nil {
		return "", fmt.Errorf("directive key: seal: %w", err)
	}
	return "v1." + KID(pub.Bytes()) + "." + base64.RawURLEncoding.EncodeToString(enc) + "." +
		base64.RawURLEncoding.EncodeToString(ct), nil
}

var (
	sharedMu sync.Mutex
	shared   *Store
)

// Shared is the process-wide store at the current paths.Data root (follows
// it if it changes, tests), so the check-in report, the LAN key endpoint and
// the PIN openers share one mutex and cannot each create a key.
func Shared() *Store {
	p := paths.Data(relPath...)
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if shared == nil || shared.path != p {
		shared = NewAt(p)
	}
	return shared
}

// load reads the key file: (key, true, nil) for a usable key, (nil, false,
// nil) when there is no file, an error for anything else (unreadable, wrong
// length). Caller holds s.mu.
func (s *Store) load() (*ecdh.PrivateKey, bool, error) {
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, s.unusable(fmt.Sprintf("unreadable (%v)", errors.Unwrap(err)))
	}
	if len(raw) != keySize {
		return nil, false, s.unusable(fmt.Sprintf("%d bytes, want %d", len(raw), keySize))
	}
	k, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, false, s.unusable("not an X25519 key")
	}
	return k, true, nil
}

// unusable logs (once per store, never the key's bytes) and returns the
// error for an existing key file that cannot be used.
func (s *Store) unusable(why string) error {
	if !s.warned {
		s.warned = true
		logging.L().Warnf("directive key file %s is unusable (%s): this till reports no directive key and cannot open sealed values sent from the cloud (PINs, secrets, imports); the file is left in place", s.path, why)
	}
	return fmt.Errorf("%w: %s: %s", errUnusable, s.path, why)
}

// errUnusable marks an existing key file that cannot be used (already
// logged once by unusable).
var errUnusable = errors.New("directive key file is unusable")

// LoadOrCreate returns the key, generating and persisting one when there is
// no file. An existing file it cannot parse is an error and is never
// overwritten.
func (s *Store) LoadOrCreate() (*ecdh.PrivateKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, found, err := s.load()
	if err != nil {
		return nil, err
	}
	if found {
		return k, nil
	}
	k, err = ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("directive key: generate: %w", err)
	}
	if err := s.persist(k.Bytes()); err != nil {
		return nil, err
	}
	logging.L().Infof("directive key created (kid %s)", KID(k.PublicKey().Bytes()))
	return k, nil
}

func (s *Store) persist(raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("directive key: create dir: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("directive key: write: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("directive key: commit: %w", err)
	}
	return nil
}

// Report is the device-record form {"kid", "public_key"} (public_key
// base64url without padding, 32 bytes), creating the key on first use. nil
// when the key cannot be loaded or created (already logged): the till then
// reports no key.
func (s *Store) Report() map[string]string {
	k, err := s.LoadOrCreate()
	if err != nil {
		if !errors.Is(err, errUnusable) && s.reportWarned.CompareAndSwap(false, true) {
			// Once per store: Report runs every check-in, and a read-only
			// data dir would otherwise log on every tick (review minor-3).
			logging.L().Warnf("directive key not reported: %v", err)
		}
		return nil
	}
	pub := k.PublicKey().Bytes()
	return map[string]string{
		"kid":        KID(pub),
		"public_key": base64.RawURLEncoding.EncodeToString(pub),
	}
}

// CurrentKID is the kid of the key on disk without creating one: ok is
// false when there is no usable key (never reads the private bytes out).
func (s *Store) CurrentKID() (string, bool) {
	s.mu.Lock()
	k, found, err := s.load()
	s.mu.Unlock()
	if err != nil || !found {
		return "", false
	}
	return KID(k.PublicKey().Bytes()), true
}

// OpenPIN opens a pin_sealed value (v1.<kid>.<b64url enc>.<b64url ct>) for
// the given AAD and returns the PIN's plaintext. It never creates a key:
// no key, an unusable key file, another kid or a ciphertext that does not
// open all return ErrKeyGone. A value that is not the v1 wire form returns
// ErrMalformed. Neither error carries any part of the input.
func (s *Store) OpenPIN(pinSealed, aad string) (string, error) {
	pt, err := s.OpenSealed(pinSealed, Info, aad)
	return string(pt), err
}

// OpenSealed opens a v1 sealed value for the given HPKE info and AAD with
// the same rules as OpenPIN. The caller owns the returned plaintext and
// should not keep it (the import_customers payload is personal data).
func (s *Store) OpenSealed(sealed, info, aad string) ([]byte, error) {
	parts := strings.Split(sealed, ".")
	if len(parts) != 4 || parts[0] != "v1" || len(parts[1]) != 16 {
		return nil, ErrMalformed
	}
	enc, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(enc) != hpke.EncSize {
		return nil, ErrMalformed
	}
	ct, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || len(ct) == 0 {
		return nil, ErrMalformed
	}
	s.mu.Lock()
	k, found, err := s.load()
	s.mu.Unlock()
	if err != nil || !found {
		return nil, ErrKeyGone
	}
	if KID(k.PublicKey().Bytes()) != parts[1] {
		return nil, ErrKeyGone
	}
	pt, err := hpke.Open(k, enc, []byte(info), []byte(aad), ct)
	if err != nil {
		return nil, ErrKeyGone
	}
	return pt, nil
}
