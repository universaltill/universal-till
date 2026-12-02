package fiscal

import (
	"fmt"
	"strings"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// DeviceCredentialKind marks the hardware-TSE credential in the signing-device
// credential file (ADR-0225 Decision 2 / ADR-0229 Decision 4).
const DeviceCredentialKind = "hardware_time_admin"

// DeviceCredential is the ONLY hardware-TSE secret the till keeps: the
// TimeAdmin PIN that lets the till set the card clock unattended. The Admin
// PIN and both PUKs never reach this record, any file, any setting or any
// log (they live in memory for one wizard session).
type DeviceCredential struct {
	Serial       string
	TimeAdminPIN tse.Secret
}

// SaveDeviceCredential stores the TimeAdmin PIN in the existing credential
// store (0600 file in a 0700 directory, atomic rename).
func SaveDeviceCredential(store *SigningDeviceCredentialStore, c DeviceCredential) error {
	if c.TimeAdminPIN.IsZero() {
		return fmt.Errorf("device credential: empty TimeAdmin PIN")
	}
	return store.Save(map[string]any{
		"kind":           DeviceCredentialKind,
		"serial":         c.Serial,
		"time_admin_pin": string(c.TimeAdminPIN.Reveal()),
	})
}

// LoadDeviceCredential reads it back; ok=false when nothing of this kind is
// stored (a fiskaly credential in the same file is not a hardware one).
func LoadDeviceCredential(store *SigningDeviceCredentialStore) (DeviceCredential, bool, error) {
	m, ok, err := store.Load()
	if err != nil || !ok {
		return DeviceCredential{}, false, err
	}
	if k, _ := m["kind"].(string); k != DeviceCredentialKind {
		return DeviceCredential{}, false, nil
	}
	pin, _ := m["time_admin_pin"].(string)
	if strings.TrimSpace(pin) == "" {
		return DeviceCredential{}, false, nil
	}
	serial, _ := m["serial"].(string)
	return DeviceCredential{Serial: serial, TimeAdminPIN: tse.SecretFromString(pin)}, true, nil
}
