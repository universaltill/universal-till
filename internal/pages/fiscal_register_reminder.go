package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// fiscalRegisterReminder returns the active registers that have no in-service
// fiscal-register entry (ut-docs#8212), so the shop is reminded of its own
// registration duty. Nil unless the same capability gate as the menu tile
// holds (exactly one fiscal.register provider for the shop's market -- no
// country test here). A failed lookup is logged and yields nil: a reminder
// never breaks a page. Local reads only, so it works offline.
func fiscalRegisterReminder(ctx context.Context, d *common.Deps) []data.Register {
	if !fiscalRegisterTileVisible(ctx, d, d.CurrentState().Country) {
		return nil
	}
	regs, err := data.NewFiscalRegisterDEStore(d.Db, taxDePluginID).UnregisteredRegisters(ctx)
	if err != nil {
		logging.L().Warnf("[fiscal] register reminder: %v", err)
		return nil
	}
	return regs
}
