package directivekey

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
)

func newLANStore(t *testing.T) *Store {
	t.Helper()
	return NewAt(filepath.Join(t.TempDir(), "secrets", "directive-x25519.key"))
}

func TestSealTo_OpensWithOpenSealed_LANInfo(t *testing.T) {
	s := newLANStore(t)
	rep := s.Report()
	pub, err := ParsePublic(rep["kid"], rep["public_key"])
	if err != nil {
		t.Fatal(err)
	}
	aad := LANPINAAD("till-a", "set_pin", "user-1")
	sealed, err := SealTo(pub, LANPINInfo, aad, []byte("1234"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := s.OpenSealed(sealed, LANPINInfo, aad)
	if err != nil || string(pt) != "1234" {
		t.Fatalf("open: %q %v", pt, err)
	}
	if _, err := s.OpenSealed(sealed, LANPINInfo, LANPINAAD("till-b", "set_pin", "user-1")); !errors.Is(err, ErrKeyGone) {
		t.Fatalf("other till's AAD opened: %v", err)
	}
}

func TestLANSeal_DoesNotOpenAsCloudPIN_AndViceVersa(t *testing.T) {
	s := newLANStore(t)
	rep := s.Report()
	pub, _ := ParsePublic(rep["kid"], rep["public_key"])
	aad := "x"
	lan, err := SealTo(pub, LANPINInfo, aad, []byte("1234"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenPIN(lan, aad); !errors.Is(err, ErrKeyGone) {
		t.Fatalf("LAN seal opened as cloud PIN: %v", err)
	}
	cloud, err := SealTo(pub, Info, aad, []byte("1234"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenSealed(cloud, LANPINInfo, aad); !errors.Is(err, ErrKeyGone) {
		t.Fatalf("cloud seal opened as LAN PIN: %v", err)
	}
}

func TestParsePublic_RejectsKidMismatchAndBadLength(t *testing.T) {
	k, _ := ecdh.X25519().GenerateKey(rand.Reader)
	raw := k.PublicKey().Bytes()
	good := base64.RawURLEncoding.EncodeToString(raw)
	if _, err := ParsePublic(KID(raw), good); err != nil {
		t.Fatalf("good key: %v", err)
	}
	for name, c := range map[string][2]string{
		"kid mismatch": {"0000000000000000", good},
		"short":        {KID(raw[:16]), base64.RawURLEncoding.EncodeToString(raw[:16])},
		"not base64":   {KID(raw), "!!!"},
		"padded":       {KID(raw), good + "="},
		"empty":        {"", ""},
	} {
		if _, err := ParsePublic(c[0], c[1]); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
	// An all-zero (low-order) point parses as a key but can never seal.
	zero := make([]byte, 32)
	pub, err := ParsePublic(KID(zero), base64.RawURLEncoding.EncodeToString(zero))
	if err == nil {
		if _, serr := SealTo(pub, LANPINInfo, "a", []byte("1")); serr == nil {
			t.Error("sealing to the zero point succeeded")
		}
	}
}

func TestShared_ReturnsOneStorePerDataRoot(t *testing.T) {
	paths.Init(t.TempDir())
	a, b := Shared(), Shared()
	if a != b {
		t.Fatal("Shared returned two stores for one data root")
	}
	if _, err := a.LoadOrCreate(); err != nil {
		t.Fatal(err)
	}
	if got := b.Report()["kid"]; got == "" {
		t.Fatal("no kid")
	} else if kid, ok := a.CurrentKID(); !ok || kid != got {
		t.Fatalf("kid %q vs %q", kid, got)
	}
	paths.Init(t.TempDir())
	if Shared() == a {
		t.Fatal("Shared did not follow the data root")
	}
}
