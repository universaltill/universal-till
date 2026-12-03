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
	// Defined so a stored value parses. fiskaly managed is deferred (ADR-0226
	// amendment) and never selectable. fiskaltrust (a cloud-cashbox provider)
	// is selectable only through SelectableCloud: flag on and a signer that
	// answers fiscal.provider.status.ask. Neither promises a price or a date.
	ProviderFiskalyManaged = "fiskaly_managed" // core-neutral:allow ADR-0226 provider value, deferred and never selectable
	ProviderFiskaltrust    = "fiskaltrust"     // core-neutral:allow ADR-0226 provider value, cloud-cashbox, selectable only via SelectableCloud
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

// SigningProviderEnvKey is the non-secret till setting holding the environment
// ("sandbox"/"production") of the stored cloud account, for display:
// "fiscal.signing_provider_env.<cc>". The token itself never goes here.
func SigningProviderEnvKey(country string) string {
	return "fiscal.signing_provider_env." + strings.ToLower(strings.TrimSpace(country))
}

// SigningProviderStatusKey is the non-secret till setting holding the last
// connection-test outcome (time, status, step) for display:
// "fiscal.signing_provider_status.<cc>".
func SigningProviderStatusKey(country string) string {
	return "fiscal.signing_provider_status." + strings.ToLower(strings.TrimSpace(country))
}

// IsCloudAccountProvider reports whether provider keeps a cloud-account
// credential (the connect screen's providers).
func IsCloudAccountProvider(provider string) bool { return provider == ProviderFiskaltrust }

// SelectableCloud reports whether a cloud-account provider may be chosen now:
// the DE_TSE_PROVIDER_CHOICE_ENABLED flag is on and the installed signer
// answers fiscal.provider.status.ask (statusSubscriber), the only mode this
// build knows being the cloud cashbox. Zero plugins or flag off: not
// selectable, so no control is shown that cannot work.
func SelectableCloud(provider string, flagOn, statusSubscriber bool) bool {
	return IsCloudAccountProvider(provider) && flagOn && statusSubscriber
}
