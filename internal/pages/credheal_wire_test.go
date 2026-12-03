package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/credheal"
)

func TestReplicaRecover_NotEligibleStates(t *testing.T) {
	cases := []struct {
		st   credheal.State
		why  string
		want bool
	}{
		{credheal.StateOK, "", false},
		{credheal.StateNeedsPerson, credheal.ReasonRemoved, false},
		{credheal.StateNeedsPerson, credheal.ReasonRoleConflict, false},
		{credheal.StateNeedsPerson, credheal.ReasonPairAgain, false},
		{credheal.StateWaiting, credheal.ReasonRecoverLimit, false},
		{credheal.StateHealing, credheal.ReasonReconnecting, false},
		{credheal.StateNeedsPerson, credheal.ReasonCannotProve, true},
		{credheal.StateWaiting, credheal.ReasonKeyQuarantined, true},
	}
	for _, c := range cases {
		if got := replicaRecoverEligible(credheal.Status{State: c.st, Reason: c.why}); got != c.want {
			t.Errorf("%s/%s eligible = %v, want %v", c.st, c.why, got, c.want)
		}
	}
}
