package plugins

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/tetratelabs/wazero/api"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
)

// FiscalCredentialPermission lets the active signer read the cloud-account
// credential through fiscal_credential_get (ADR-0226 amendment 2026-12-03,
// ut-docs#7296). It names no host and grants no egress: PluginNetworkNeeds
// ignores it, so a holder is not "needs the network" for the known-offline
// short-circuit.
const FiscalCredentialPermission = "fiscal:credential"

// hostFiscalCredentialGet is fiscal_credential_get(dstPtr, dstCap): the seam
// that hands the active signer the record the shop typed at its MAIN till.
// The plugin may keep it in memory for one dispatch only.
//
// Order of refusals (every -2 is audited as permission_denied):
//  1. the plugin holds fiscal:credential (checked per call, a revoke bites at once);
//  2. the plugin is the ACTIVE owner of the exclusive fiscal.sign.ask hook
//     (as device_call): only the one signing plugin ever reads it;
//  3. this till is the main till (no sync.primary_url): a satellite never
//     holds a provider credential (ADR-0226 D7);
//  4. the shop's provider is neither none, hardware_tse nor unset.
//
// Before gates 3 and 4: -1 with no audit row when nothing is stored. After
// them, -2 again when the record belongs to another provider than the active one. -3 internal (a lookup or the store
// failed), -4 bad buffer; a too-small dstCap returns the full length (the
// Buffer ABI). The value and the account id are never logged and never
// cached by the host.
func hostFiscalCredentialGet(ctx context.Context, m api.Module, dstPtr, dstCap uint32) int32 {
	s, ok := stateFrom(ctx)
	if !ok {
		return stateErr(ctx)
	}
	granted, err := CheckPermissionGranted(ctx, s.db, s.pluginID, FiscalCredentialPermission)
	if err != nil {
		logging.L().Errorf("[wasm:%s] fiscal_credential_get: permission lookup failed (%v)", s.pluginID, err)
		return hostErrInternal
	}
	if !granted {
		return hostErrDenied
	}
	deny := func(reason string) int32 {
		if err := auditPermissionDenial(ctx, s.db, s.pluginID, FiscalCredentialPermission, reason); err != nil {
			logging.L().Warnf("[wasm:%s] fiscal_credential_get: audit denial: %v", s.pluginID, err)
		}
		return hostErrDenied
	}
	owner, err := data.NewPluginRepo(s.db).HasActiveHook(ctx, s.pluginID, FiscalSignAskEvent)
	if err != nil {
		logging.L().Errorf("[wasm:%s] fiscal_credential_get: owner lookup failed (%v)", s.pluginID, err)
		return hostErrInternal
	}
	if !owner {
		return deny("fiscal_credential_get: not the active fiscal.sign.ask owner")
	}
	// Nothing stored: answer -1 first, with no audit row. Every German till not
	// using a cloud provider asks once per sale; the later gates guard a stored
	// record, so there is nothing to refuse (and no row to write) before one exists.
	rec, found, err := fiscal.NewCloudAccountCredentialStore().Load()
	if err != nil {
		logging.L().Errorf("[wasm:%s] fiscal_credential_get: credential store unreadable", s.pluginID)
		return hostErrInternal
	}
	if !found {
		return hostErrNotFound
	}
	settings := data.NewSettingsRepo(s.db)
	primary, _, err := settings.Get(ctx, "sync.primary_url")
	if err != nil {
		logging.L().Errorf("[wasm:%s] fiscal_credential_get: till role lookup failed (%v)", s.pluginID, err)
		return hostErrInternal
	}
	if strings.TrimSpace(primary) != "" {
		return deny("fiscal_credential_get: this till is not the main till")
	}
	country, _, err := settings.Get(ctx, data.StoreCountrySettingsKey)
	if err != nil {
		logging.L().Errorf("[wasm:%s] fiscal_credential_get: country lookup failed (%v)", s.pluginID, err)
		return hostErrInternal
	}
	active, err := fiscal.ActiveProvider(ctx, settings, strings.TrimSpace(country))
	if err != nil {
		logging.L().Errorf("[wasm:%s] fiscal_credential_get: provider lookup failed (%v)", s.pluginID, err)
		return hostErrInternal
	}
	if active == fiscal.ProviderNone || active == fiscal.ProviderHardware {
		return deny("fiscal_credential_get: the active provider keeps no cloud credential")
	}
	if rec.Provider != active {
		return deny("fiscal_credential_get: the record belongs to another provider than the active one")
	}
	out, err := recordJSON(rec)
	if err != nil {
		return hostErrInternal
	}
	return writeGuest(m, dstPtr, dstCap, out)
}

// recordJSON is the exact answer shape of the reference
// (plugin-host-functions.md, Fiscal provider credential).
func recordJSON(r fiscal.CloudAccount) ([]byte, error) {
	return json.Marshal(struct {
		Kind        string `json:"kind"`
		Provider    string `json:"provider"`
		AccountID   string `json:"account_id"`
		AccessToken string `json:"access_token"`
		Environment string `json:"environment"`
	}{fiscal.CloudAccountKind, r.Provider, r.AccountID, r.AccessToken, r.Environment})
}
