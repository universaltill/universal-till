package pages

import (
	"context"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// How this till signs its sales, for my. (ut-docs#8963): state only. No host,
// environment, account, proof, serial number, certificate or counter. Nothing
// here can be changed from the cloud.

type signingCheckReport struct {
	// At is "" when no check was ever pressed and only NeedsRecover is known.
	At          string `json:"at"`
	OK          bool   `json:"ok"`
	Step        string `json:"step"`
	QueueState  string `json:"queue_state"`
	QueueReason string `json:"queue_reason"`
	FailedMode  bool   `json:"failed_mode"`
	// NeedsRecover only where this till offers the recovery receipt.
	NeedsRecover bool `json:"needs_recover"`
}

type signingStateReport struct {
	Provider string `json:"provider"` // "" = this till cannot say
	// Ready: the cloud account is proven for real signing. Nil = this till
	// cannot say (a signing card, an additional till, a read error).
	Ready     *bool               `json:"ready"`
	RealSales *bool               `json:"real_sales"`
	Signing   string              `json:"signing"` // on | off | paused | failing | unknown
	LastCheck *signingCheckReport `json:"last_check"`
	// DeviceState is the signing card's state, only when the shop uses one.
	DeviceState string `json:"device_state"`
	// Additional: this till follows a main till and holds no signing account.
	Additional bool `json:"additional"`
}

const signingStateName = "fiscal_signing"

// addSigningState puts the state into every device report, outside the config
// lists' gate: the cloud reads a report without it as "not known", so an old
// "ready" cannot outlive what this till can say. A change forces a check-in,
// because the key is part of the state hash.
func addSigningState(ctx context.Context, d *common.Deps, extra map[string]any) {
	if !entitlement.AsksSetupReport(ctx, d.Settings, signingStateName) {
		return
	}
	if v := remoteSigningStateReport(ctx, d); v != nil {
		extra[signingStateName] = v
	}
}

// remoteSigningStateReport is this till's `fiscal_signing`; nil in a market
// where a shop does not choose its signer.
func remoteSigningStateReport(ctx context.Context, d *common.Deps) any {
	country, s := d.CurrentState().Country, fiscalSettingsReader(d)
	if !fiscal.SupportsSigningProviderChoice(country) || s == nil {
		return nil
	}
	provider, err := fiscal.ActiveProvider(ctx, s, country)
	if err != nil {
		logging.L().Warnf("cloudsync: signing state report: %v", err)
		return signingStateReport{Signing: "unknown"}
	}
	rep := signingStateReport{Provider: provider, Signing: "on", Additional: tillFollowsMain(ctx, d)}
	if provider == fiscal.ProviderHardware {
		rep.DeviceState = string(signingdevice.Default().Status().State)
	} else if !rep.Additional {
		if ready, err := fiscal.ProvenForRealSigning(ctx, s, country); err == nil {
			rep.Ready = &ready
		}
	}
	if v, _, err := s.Get(ctx, fiscal.KeySystemOfRecord); err == nil {
		on := settingIsTrue(v)
		rep.RealSales = &on
	}
	switch _, reason := fiscalSigningSkip(ctx, d); reason {
	case fiscalBreakerReasonSwitch:
		rep.Signing = "off"
	case fiscalBreakerReasonOpen:
		rep.Signing = "paused"
	default:
		// Selling goes on as if it were on; my. must not claim that it is.
		if _, _, err := s.Get(ctx, fiscalSigningSwitchKey); err != nil {
			rep.Signing = "unknown"
		}
	}
	// A failing device blocks sales whatever the switch says.
	if since, _, err := s.Get(ctx, fiscal.SigningDeviceFailingSinceKey(country)); err != nil {
		rep.Signing = "unknown"
	} else if strings.TrimSpace(since) != "" {
		rep.Signing = "failing"
	}
	if last, ok := fiscalStatusLast(ctx, d); ok {
		rep.LastCheck = &signingCheckReport{
			OK: last.OK(), Step: last.Step, QueueState: last.QueueState, QueueReason: last.QueueReason,
			FailedMode: last.FailedMode, NeedsRecover: last.needsRecover() && fiscalRecoverReachable(ctx, d),
		}
		if !last.At.IsZero() {
			rep.LastCheck.At = last.At.UTC().Format(time.RFC3339)
		}
	}
	return rep
}
