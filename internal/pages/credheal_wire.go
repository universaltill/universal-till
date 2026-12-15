package pages

import (
	"context"
	"sync"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/credheal"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/offsitebackup"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// StartCredHeal wires and starts the till's self-heal engine (ADR-0222): when
// the cloud stops accepting this till's credential it proves its approval key
// and gets a new one by itself, in the background. Headless: no request
// goroutine, no sale-path read. Joined by wg like the other loops.
func StartCredHeal(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	if d == nil || d.Cfg == nil || d.Settings == nil {
		return
	}
	onHealed := func() {
		cloudsync.ClearAuthLockout() // the 3-in-a-row lock-out ended with the old credential
		if d.Db != nil {
			offsitebackup.Shared(d.Cfg, d.Db).OnHealed(context.Background()) // refusal wait cleared, an upload starts
		}
		requestOperatorCheckin(d, operatorCheckinWindow) // also lets the cloud link dial again
	}
	// ut-docs#7460: a replica that cannot prove its own key recovers through
	// its main till. The loop runs on its own goroutine; OnState only nudges it.
	kick := enroll.StartReplicaRecover(ctx, enroll.ReplicaRecoverDeps{
		Cfg:      d.Cfg,
		KV:       d.Settings,
		Eligible: func() bool { return replicaRecoverEligible(credheal.Current()) },
		OnRecovered: func(ctx context.Context) {
			// The state turns ok only after the cloud accepted the new credential.
			if cloudsync.ProbeCredential(ctx, d.Cfg).OK {
				credheal.Working()
				onHealed()
			}
		},
	}, wg)
	credheal.SetHooks(credheal.Hooks{
		Probe:    func(ctx context.Context) credheal.ProbeResult { return cloudsync.ProbeCredential(ctx, d.Cfg) },
		OnHealed: onHealed,
		OnState:  func(credheal.Status) { kick() },
	})
	credheal.Start(ctx, credheal.Deps{Cfg: d.Cfg, KV: d.Settings}, wg)
}

// replicaRecoverEligible reports whether the heal state calls for asking the
// main till for a recover code: the till cannot prove its key, or the cloud
// holds the key in quarantine (ut-docs#7460). Every other state is a person's
// decision (removed, replaced, role conflict) or a timer (recover limit).
func replicaRecoverEligible(st credheal.Status) bool {
	switch {
	case st.State == credheal.StateNeedsPerson && st.Reason == credheal.ReasonCannotProve:
		return true
	case st.State == credheal.StateWaiting && st.Reason == credheal.ReasonKeyQuarantined:
		return true
	}
	return false
}
