//go:build tsecryptovision || tsesim

package tse

import (
	"errors"
	"fmt"
	"testing"
)

func TestFromTransportCode_Table(t *testing.T) {
	cases := map[int]Kind{
		0x8000: KindTransportFailure, 0x8005: KindStorageFull, 0x8006: KindDisabled,
		0x8007: KindNotAuthorized, 0x8008: KindNotAuthenticated, 0x8009: KindNotInitialized,
		0x800D: KindCertificateExpired, 0x800E: KindNoTransaction, 0x8011: KindClockNotSet,
		0x8017: KindUnexportedData, 0x8018: KindParameterMismatch, 0x801B: KindDisabled,
		0x801C: KindTransportFailure, 0x801D: KindNoStartup, 0x801E: KindStorageFull,
		0x801F: KindSelfTestFailed, 0x4005: KindTransportFailure, 0x40FF: KindTransportFailure,
		0x8FFF: KindDeviceError,
	}
	for code, want := range cases {
		if got := FromTransportCode(code); got != want {
			t.Errorf("code 0x%04X: got %s, want %s", code, got, want)
		}
	}
	e := NewTransportError("op", 0x8008)
	if e.Code != 0x8008 || e.Kind != KindNotAuthenticated {
		t.Fatalf("unexpected %+v", e)
	}
}

func TestError_IsNotImplemented(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", NotImplemented("GetCurrentSeTime", "no TL command"))
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatal("errors.Is(ErrNotImplemented) must match")
	}
	if KindOf(err) != KindNotImplemented {
		t.Fatalf("KindOf = %q", KindOf(err))
	}
	if errors.Is(NewTransportError("x", 0x8007), ErrNotImplemented) {
		t.Fatal("not_authorized must not match ErrNotImplemented")
	}
	if !errors.Is(NewTransportError("x", 0x8007), &Error{Kind: KindNotAuthorized}) {
		t.Fatal("kind-only target should match")
	}
}
