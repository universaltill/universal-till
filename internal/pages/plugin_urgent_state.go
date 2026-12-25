package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// What this till remembers about urgent payment plugin updates (ADR-0287).
// One settings row of this till's own (data.PerTillSettingPrefixes).
const urgentStateKey = "plugin_urgent.state"

// Why an urgent update waits. The first two pass by themselves; the others
// need a person.
const (
	urgentWaitSale       = "sale_open"
	urgentWaitNetwork    = "retry"
	urgentWaitPayment    = "payment_open"
	urgentWaitPermission = "permissions"
	urgentWaitManager    = "manager"
	urgentWaitTillOld    = "till_too_old"
	urgentWaitFailed     = "failed"
	urgentWaitRolledBack = "rolled_back"
	// urgentWaitQuiet: the till gave up the switch by itself (it was slow, or
	// failed 3 times for another reason than a load failure) and leaves it to
	// a manager, who installs it when the till is quiet (review R2, R3).
	urgentWaitQuiet = "quiet"
	// urgentWaitStuck: a switch did not end; the till must be restarted.
	urgentWaitStuck = "stuck"
)

// urgentNeedsPerson: the status bar speaks up only for these. A version the
// manager went back from is their own decision, so it only shows on Plugins.
func urgentNeedsPerson(code string) bool {
	switch code {
	case urgentWaitSale, urgentWaitNetwork, urgentWaitRolledBack, "":
		return false
	}
	return true
}

type urgentWaiting struct {
	Version string `json:"version"`
	Reason  string `json:"reason"`
	Code    string `json:"code"`
}

type urgentSwitch struct {
	From   string    `json:"from"`
	To     string    `json:"to"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	// Tenders is how many switched-on tenders the plugin had before.
	Tenders int `json:"tenders,omitempty"`
	// GateClosedMS is how long the gate was closed for this switch (audit only).
	GateClosedMS int64 `json:"gate_closed_ms,omitempty"`
	// gateTimeUnknown: a switch finished at start-up has no clock, so the
	// audit row leaves the gate time out instead of saying 0. Never stored.
	gateTimeUnknown bool
	// RestoreMS is how long putting the old version back took (audit only).
	RestoreMS int64 `json:"restore_ms,omitempty"`
}

// urgentRefused is a release this till checked and may not install by itself.
// It counts only for the same installed version and till build: a later till
// may be new enough, or carry the publisher key.
type urgentRefused struct {
	Code string `json:"code"`
	From string `json:"from"`
	Till string `json:"till"`
}

type urgentPlugin struct {
	Name string `json:"name,omitempty"`
	// Held is the version a manager rolled back from: never installed by
	// itself again, nor anything lower.
	Held    string                   `json:"held,omitempty"`
	Refused map[string]urgentRefused `json:"refused,omitempty"`
	// Failed lists versions that did not start here: never tried again.
	Failed map[string]bool `json:"failed,omitempty"`
	// Tries counts switches of a version that were given up for another
	// reason than a load failure (review L3); at urgentMaxTries it is Failed.
	Tries map[string]int `json:"tries,omitempty"`
	// Switching is written right before the files are switched and removed
	// when the switch is known good or undone, so a power cut in between is
	// finished at the next start.
	Switching *urgentSwitch  `json:"switching,omitempty"`
	Last      *urgentSwitch  `json:"last,omitempty"`
	Waiting   *urgentWaiting `json:"waiting,omitempty"`
}

type urgentState map[string]*urgentPlugin

var urgentStateMu sync.Mutex

func readUrgentState(ctx context.Context, d *common.Deps) (urgentState, error) {
	st := urgentState{}
	raw, ok, err := d.Settings.Get(ctx, urgentStateKey)
	if err != nil {
		return nil, fmt.Errorf("urgent updates: read state: %w", err)
	}
	if !ok || raw == "" {
		return st, nil
	}
	if err := json.Unmarshal([]byte(raw), &st); err != nil || st == nil {
		// Never guess: without the memory of a rollback nothing installs.
		return nil, fmt.Errorf("urgent updates: state is unreadable: %v", err)
	}
	return st, nil
}

func lockedUrgentState(ctx context.Context, d *common.Deps) (urgentState, error) {
	urgentStateMu.Lock()
	defer urgentStateMu.Unlock()
	return readUrgentState(ctx, d)
}

// editUrgentPlugin changes one plugin's row and republishes the chip.
func editUrgentPlugin(ctx context.Context, d *common.Deps, pluginID string, edit func(*urgentPlugin)) error {
	urgentStateMu.Lock()
	defer urgentStateMu.Unlock()
	ctx = context.WithoutCancel(ctx) // a shutdown must not lose the marker
	st, err := readUrgentState(ctx, d)
	if err != nil {
		return err
	}
	p := st[pluginID]
	if p == nil {
		p = &urgentPlugin{}
		st[pluginID] = p
	}
	before, _ := json.Marshal(st)
	edit(p)
	after, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("urgent updates: %w", err)
	}
	if string(before) != string(after) {
		if err := d.Settings.Set(ctx, urgentStateKey, string(after)); err != nil {
			return fmt.Errorf("urgent updates: save state: %w", err)
		}
	}
	publishUrgentWaiting(st)
	return nil
}

func publishUrgentWaiting(st urgentState) {
	for _, p := range st {
		if p != nil && p.Waiting != nil && urgentNeedsPerson(p.Waiting.Code) {
			plugins.PublishUrgentWaiting(true)
			return
		}
	}
	plugins.PublishUrgentWaiting(false)
}

// holdUrgentAfterRollback remembers the version a manager went back from
// (ADR-0287 section 5), so it is not installed by itself again.
func holdUrgentAfterRollback(ctx context.Context, d *common.Deps, pluginID, left, target string) {
	if d.Settings == nil || !plugins.VersionNewer(left, target) {
		return
	}
	if err := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) {
		if p.Held == "" || plugins.VersionNewer(left, p.Held) {
			p.Held = left
		}
	}); err != nil {
		logging.L().Errorf("plugin rollback: remember %s@%s: %v", pluginID, left, err)
	}
}
