package fiscal

import (
	"context"
	"strings"
)

// Signing-provider choice per shop (ADR-0226 Decision 1; till-side slice of
// #7294/#7298). The default is "none": nothing here turns a card on by
// itself. A shop reaches the hardware provider only with the build tag, the
// DE_TSE_PROVIDER_CHOICE_ENABLED flag and this setting all on.
const (
	ProviderNone     = "none"
	ProviderHardware = "hardware_tse"
	// Defined so a stored value parses, but never selectable in this phase:
	// fiskaly managed is deferred (ADR-0226 amendment), fiskaltrust is not
	// built. Neither promises a price or a date.
	ProviderFiskalyManaged = "fiskaly_managed" // core-neutral:allow ADR-0226 provider value, deferred and never selectable
	ProviderFiskaltrust    = "fiskaltrust"     // core-neutral:allow ADR-0226 provider value, not built and never selectable
)

// SigningProviderKey is the shop setting naming the active provider for a
// country: "fiscal.signing_provider.<cc>".
func SigningProviderKey(country string) string {
	return "fiscal.signing_provider." + strings.ToLower(strings.TrimSpace(country))
}

// ActiveProvider reads the shop's provider for country; unset or unknown is
// "none" (fail towards off).
func ActiveProvider(ctx context.Context, s SettingsReader, country string) (string, error) {
	v, ok, err := s.Get(ctx, SigningProviderKey(country))
	if err != nil {
		return ProviderNone, err
	}
	v = strings.TrimSpace(v)
	if !ok || v == "" {
		return ProviderNone, nil
	}
	switch v {
	case ProviderNone, ProviderHardware, ProviderFiskalyManaged, ProviderFiskaltrust:
		return v, nil
	}
	return ProviderNone, nil
}

// Selectable reports whether provider may be chosen now. hardware_tse needs
// at least one registered driver (an empty registry is every release build);
// the others are not available in this phase.
func Selectable(provider string, drivers []string) bool {
	switch provider {
	case ProviderNone:
		return true
	case ProviderHardware:
		return len(drivers) > 0
	}
	return false
}
