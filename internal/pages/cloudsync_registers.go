package pages

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Registers added, renamed, retired and activated again from my. (ut-docs#3387), through the
// same POSRepo calls and refusals as the till's own /registers page. Main till
// only: registers are its to change and go to the others from here.

const (
	registerNotFound = "registers.error.not_found"
	registerChanged  = "registers.error.changed"
	registerNameUsed = "registers.error.name_used"
)

// cloudSaveRegister adds ({new_id, name}) or renames ({id, name, expect_name})
// a register. new_id is the cloud's, so a message delivered twice adds one.
func cloudSaveRegister(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	repo, regs, err := registersToChange(ctx, d)
	if err != nil {
		return "", err
	}
	id, newID := payloadText(p, "id"), payloadText(p, "new_id")
	name, err := data.CheckSingleLineName(payloadText(p, "name"))
	if err != nil {
		return "", &cloudsync.ReasonError{Key: "common.error.name_invalid_characters", Message: err.Error()}
	}
	if name == "" || (id == "") == (newID == "") {
		return "", &cloudsync.ReasonError{Key: "registers.error.required", Message: "a register needs a name and either id or new_id"}
	}
	if newID != "" && uuid.Validate(newID) != nil {
		return "", &cloudsync.ReasonError{Key: "registers.error.required", Message: "new_id is not a UUID"}
	}
	i := slices.IndexFunc(regs, func(r data.RegisterAdmin) bool { return r.ID == cmp.Or(id, newID) })
	var reg *data.RegisterAdmin
	if i >= 0 {
		reg = &regs[i]
	}
	action := "register_create"
	switch {
	case reg != nil && reg.Name == name:
		return name + " (no change)", nil
	case newID != "" && reg != nil:
		return reg.Name + " (already added)", nil // renamed at the till since
	case newID != "":
		id, err = newID, repo.CreateRegisterWithID(ctx, newID, name)
	case reg == nil:
		return "", &cloudsync.ReasonError{Key: registerNotFound, Message: "register " + id + " not found"}
	default:
		action, err = "register_update", repo.RenameRegisterFrom(ctx, id, payloadText(p, "expect_name"), name)
	}
	switch {
	case errors.Is(err, data.ErrRegisterNameUsed):
		return "", &cloudsync.ReasonError{Key: registerNameUsed, Message: "another register is called " + name}
	case errors.Is(err, data.ErrRegisterChanged):
		return "", &cloudsync.ReasonError{Key: registerChanged, Message: err.Error()}
	}
	if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "register", id, action, map[string]any{"name": name, "via": "cloud"})
	d.NudgeLink(fleetlink.ScopeAdmin)
	return name, nil
}

// cloudRetireRegister retires {register_id, expect_name}. Its sales and shifts
// stay; the till's own refusals hold (POSRepo.RetireRegister).
func cloudRetireRegister(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	repo, regs, err := registersToChange(ctx, d)
	if err != nil {
		return "", err
	}
	id := payloadText(p, "register_id")
	for _, reg := range regs {
		if reg.ID != id {
			continue
		}
		seen := payloadText(p, "expect_name")
		if seen == "" {
			return "", &cloudsync.ReasonError{Key: registerChanged, Message: "expect_name is missing"}
		}
		if _, err := repo.RetireRegister(ctx, id, data.RetiredManual, "", retireOpts(ctx, d, "system", seen)); err != nil {
			for _, r := range []struct {
				is  error
				key string
			}{
				{data.ErrRegisterChanged, registerChanged},
				{data.ErrRetireSelf, "registers.error.retire_self"}, {data.ErrRetireLast, "registers.error.retire_last"},
				{data.ErrRetireOpenShift, "registers.error.retire_open_shift"}, {data.ErrRetireInUse, "registers.error.retire_in_use"},
				{data.ErrRetireTillUnknown, "registers.error.retire_tills_unknown"}, {data.ErrRetireUnsent, "registers.error.retire_unsent"},
			} {
				if errors.Is(err, r.is) {
					return "", &cloudsync.ReasonError{Key: r.key, Message: err.Error()}
				}
			}
			return "", err
		}
		d.NudgeLink(fleetlink.ScopeAdmin)
		return reg.Name + " retired", nil
	}
	return "", &cloudsync.ReasonError{Key: registerNotFound, Message: "register " + id + " not found"}
}

// cloudActivateRegister takes a retired register back: {register_id,
// expect_name} (ut-docs#9001), like Activate on the till's Registers page.
func cloudActivateRegister(ctx context.Context, d *common.Deps, p cloudsync.ShopSetupPayload) (string, error) {
	repo, regs, err := registersToChange(ctx, d)
	if err != nil {
		return "", err
	}
	id, seen := payloadText(p, "register_id"), payloadText(p, "expect_name")
	i := slices.IndexFunc(regs, func(r data.RegisterAdmin) bool { return r.ID == id })
	switch {
	case i < 0:
		return "", &cloudsync.ReasonError{Key: registerNotFound, Message: "register " + id + " not found"}
	case seen == "":
		return "", &cloudsync.ReasonError{Key: registerChanged, Message: "expect_name is missing"}
	case regs[i].IsActive:
		return regs[i].Name + " (no change)", nil
	}
	if err := repo.ReactivateRegister(ctx, id, seen); errors.Is(err, data.ErrRegisterChanged) {
		return "", &cloudsync.ReasonError{Key: registerChanged, Message: err.Error()}
	} else if err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "register", id, "register_activate", map[string]any{"via": "cloud"})
	d.NudgeLink(fleetlink.ScopeAdmin)
	return regs[i].Name + " active", nil
}

func registersToChange(ctx context.Context, d *common.Deps) (*data.POSRepo, []data.RegisterAdmin, error) {
	if d.SyncPrimaryURL(ctx) != "" {
		return nil, nil, &cloudsync.ReasonError{Key: "registers.error.replica_use_primary", Message: "registers are changed on the main till"}
	}
	repo := data.NewPOSRepo(d.Db)
	regs, err := repo.ListRegistersForAdmin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list registers: %w", err)
	}
	return repo, regs, nil
}

func payloadText(p cloudsync.ShopSetupPayload, key string) string {
	s, _ := p[key].(string)
	return strings.TrimSpace(s)
}
