package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Till roles (ut-docs#2781): a joined till is an "additional" till (works
// offline, rings up sales like any other) or a "satellite" (kiosk,
// table-QR or order station that needs the main till). The role is chosen
// at pairing time, can be changed later by a manager on the main till's
// Tills page, and gates this till's device profile (settings_page.go's
// POST /api/settings/display-mode). Until ut-docs#1154 a satellite has no
// other runtime behaviour — the role is a label plus that gate.
//
// The main till's tills.role column is authoritative. A joined till learns
// its own role from the admin pull (adminBundleResponse.Role, sync_admin.go)
// and keeps it in the per-till setting tillRoleSettingsKey.

// tillRoleSettingsKey is a joined till's own role, as the main till last
// reported it. sync.* is per-till (never admin-synced) and cleared by
// promote (SettingsRepo.ClearReplicaIdentity).
const tillRoleSettingsKey = "sync.till_role"

// tillRoleSyncClient is the joined till's client for reporting its own new
// role to the main till — a seam so tests can point it at an httptest
// server (same shape as userSyncProxyClient).
var tillRoleSyncClient = lantls.NewPeerClient(10 * time.Second)

// tillRoleFromForm validates a submitted role. Blank means
// TillRoleAdditional — every pre-#2781 sender (an older till joining, a
// form without the field) asked for an additional till.
func tillRoleFromForm(raw string) (string, bool) {
	role := strings.TrimSpace(raw)
	if role == "" {
		return data.TillRoleAdditional, true
	}
	// ADR-0235 5a: the on-reader app joins as an additional till only. A
	// satellite reader could never take a payment, so the server refuses
	// any other role whatever the form said.
	if buildinfo.OnReaderApp() && role != data.TillRoleAdditional {
		return role, false
	}
	return role, data.ValidTillRole(role)
}

// ownTillRole is THIS till's role: "" on a main or standalone till (the
// role belongs to joined tills only), otherwise what the main till last
// reported, falling back to this till's own row in the synced roster and
// then to additional.
func ownTillRole(ctx context.Context, d *common.Deps) string {
	if d.SyncPrimaryURL(ctx) == "" {
		return ""
	}
	if v, _, _ := d.Settings.Get(ctx, tillRoleSettingsKey); data.ValidTillRole(strings.TrimSpace(v)) {
		return strings.TrimSpace(v)
	}
	if id, _, _ := d.Settings.Get(ctx, "sync.till_id"); strings.TrimSpace(id) != "" {
		if role, ok, err := data.NewTillsRepo(d.Db).RoleByID(ctx, strings.TrimSpace(id)); err == nil && ok {
			return role
		}
	}
	return data.TillRoleAdditional
}

// tapJoinedRole is this joined till's role ONLY when it is explicitly recorded
// (setting sync.till_role, else this till's row in the synced roster). Unlike
// ownTillRole there is no fallback to additional: it gates money (Tap to Pay),
// so an unreadable role answers explicit=false and the caller refuses.
func tapJoinedRole(ctx context.Context, d *common.Deps) (role string, explicit bool) {
	if d.Settings == nil || d.SyncPrimaryURL(ctx) == "" {
		return "", false
	}
	// A till in kiosk mode takes no tap whatever its role (ADR-0251 section
	// 7). The cloud is told the mode beside the real role (self_order next to
	// till_role, ut-docs#8614) and refuses the tap ops while it lasts, so the
	// till must not offer a tap the cloud will refuse. "kiosk" here is this
	// function's answer for the mode, not a role sent anywhere.
	if dm, _, _ := d.Settings.Get(ctx, "display.mode"); strings.TrimSpace(dm) == "self_order" {
		return "kiosk", true
	}
	if v, _, _ := d.Settings.Get(ctx, tillRoleSettingsKey); data.ValidTillRole(strings.TrimSpace(v)) {
		return strings.TrimSpace(v), true
	}
	if id, _, _ := d.Settings.Get(ctx, "sync.till_id"); strings.TrimSpace(id) != "" {
		if role, ok, err := data.NewTillsRepo(d.Db).RoleByID(ctx, strings.TrimSpace(id)); err == nil && ok && data.ValidTillRole(role) {
			return role, true
		}
	}
	return "", false
}

// mainTillHostPort is the host[:port] of the main till's URL, scheme and
// path stripped, for display ("192.168.1.10:8080"). An unparseable value is
// returned trimmed rather than hidden.
func mainTillHostPort(raw string) string {
	raw = strings.TrimSpace(raw)
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	// No scheme: keep only the authority — drop any path and any
	// "user:pass@" so a malformed setting never puts credentials on screen.
	host := strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	return host
}

// validDisplayMode reports whether v is a device profile a generic setter
// (POST /api/settings/upsert, the cloud set_setting directive) may store:
// "" or "register" (the default register profile), "backoffice" or
// "self_order" — the values the dedicated display-mode handler accepts.
func validDisplayMode(v string) bool {
	switch v {
	case "", "register", "backoffice", "self_order":
		return true
	}
	return false
}

// modeAnyRoleSetting is the per-till dark switch of ADR-0251 section 2 (mode
// is independent of role). Default off; only "1" turns it on, and only "",
// "0" or "1" may be stored. Read on every call, so it can be switched at
// runtime without a redeploy: in practice by the Settings upsert at the till
// (POST /api/settings/upsert). The cloud set_setting directive accepts it
// too, but ut-cloud sends set_setting to main tills only, so a joined till
// does not get it from there yet (ut-docs#7357). A "display." key, so it is
// this till's own and never synced from the main till. While it is off, the
// ut-docs#2781 / #4307 role rules below hold unchanged.
const modeAnyRoleSetting = "display.mode_any_role_enabled"

// validModeAnyRoleValue: the switch stores only "", "0" or "1" (Fable review
// S2); "true", "yes" or "on" would read as off and mislead whoever set it.
func validModeAnyRoleValue(v string) bool {
	return v == "" || v == "0" || v == "1"
}

// modeAnyRole reports whether the ADR-0251 switch is on for this till.
func modeAnyRole(ctx context.Context, d *common.Deps) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	v, ok, err := d.Settings.Get(ctx, modeAnyRoleSetting)
	return err == nil && ok && strings.TrimSpace(v) == "1"
}

// displayModeRoleRefusal is the device-profile half of the till-role rules
// for every door that sets display.mode without the dedicated handler's
// confirm (ut-docs#2781, #4263, #4295): a satellite can only be a kiosk, and
// an additional till can't become one here — becoming a kiosk makes it a
// satellite, which only Settings → Device profile does (it asks first and
// tells the main till). It returns the locale key of the refusal, or "" when
// mode is allowed for role (a main or standalone till has role "").
// With modeAnyRoleSetting on (ADR-0251) every role may take every mode and
// the answer is always "".
func displayModeRoleRefusal(ctx context.Context, d *common.Deps, role, mode string) string {
	if modeAnyRole(ctx, d) {
		return ""
	}
	switch {
	case role == data.TillRoleSatellite && mode != "self_order":
		return "settings.display.satellite_mode_blocked"
	case role == data.TillRoleAdditional && mode == "self_order":
		return "settings.display.additional_kiosk_use_profile"
	}
	return ""
}

// rememberOwnTillRole stores the role the main till reported for this till
// (the admin pull), writing only on a change. An empty or unknown value —
// an older main till, or garbage — leaves the stored role alone. The write
// is refused with data.ErrNotReplica when this till was promoted to main
// meanwhile (ut-docs#5903); other failures are logged and returned.
func rememberOwnTillRole(ctx context.Context, d *common.Deps, role string) error {
	if !data.ValidTillRole(role) {
		return nil
	}
	if cur, _, _ := d.Settings.Get(ctx, tillRoleSettingsKey); cur == role {
		return nil
	}
	err := d.Settings.SetIfReplica(ctx, map[string]string{tillRoleSettingsKey: role})
	if err != nil && !errors.Is(err, data.ErrNotReplica) {
		logging.L().Errorf("till role: remember own role %q: %v", role, err)
	}
	return err
}

// changeTillRole is the one role-change path (the Tills page's Change role
// and a joined till's own report): set the role and, when it really
// changed, write the plain role_changed audit row ({"from","to"}, entity
// till). ok is false for an unknown till.
func changeTillRole(ctx context.Context, tills *data.TillsRepo, posRepo *data.POSRepo, actorID, tillID, role string) (old string, ok bool, err error) {
	old, ok, err = tills.SetRole(ctx, tillID, role)
	if err != nil || !ok || old == role {
		return old, ok, err
	}
	auditRoleChange(ctx, posRepo, actorID, tillID, old, role)
	return old, true, nil
}

// auditRoleChange writes the role_changed audit row — best-effort like
// every settings audit: the change itself already happened.
func auditRoleChange(ctx context.Context, posRepo *data.POSRepo, actorID, tillID, from, to string) {
	if err := posRepo.InsertAudit(ctx, nil, actorID, "till", tillID, "role_changed",
		map[string]any{"from": from, "to": to}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Errorf("till role: audit role_changed for %s failed: %v", tillID, err)
	}
}

// reportOwnRoleToMain asks the main till to set THIS joined till's role
// (POST /api/sync/till-role) — the main till's roster is authoritative, so
// a role a joined till takes on for itself (Settings → make this a
// satellite) has to land there or the next admin pull would undo it. Any
// failure is an error: the caller refuses the change rather than letting
// the two disagree.
func reportOwnRoleToMain(ctx context.Context, d *common.Deps, role string) error {
	base, bearer, ok := replicaSyncTarget(ctx, d)
	if !ok {
		return fmt.Errorf("this till has no sync bearer for its main till")
	}
	body, err := json.Marshal(map[string]string{"role": role})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/sync/till-role", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := tillRoleSyncClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("main till answered %s", resp.Status)
	}
	return nil
}

// registerTillRole wires the role-change endpoints (ut-docs#2781).
func registerTillRole(mux *http.ServeMux, d *common.Deps) {
	tills := data.NewTillsRepo(d.Db)
	posRepo := data.NewPOSRepo(d.Db)

	// The Tills page's Change role (tills_roster.html). Same manager gate
	// as every sibling on that page (sync_management), and — like revoke —
	// a main-till-authoritative write: a joined till's roster is a synced
	// copy its next admin pull would overwrite.
	mux.HandleFunc("POST /api/tills/{id}/role", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "sync_management") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		if d.SyncPrimaryURL(r.Context()) != "" {
			http.Error(w, "change a till's role on the main till", http.StatusConflict)
			return
		}
		_ = r.ParseForm()
		// No blank-means-additional default here: a role change names the
		// role it changes to.
		role := strings.TrimSpace(r.Form.Get("role"))
		if !data.ValidTillRole(role) {
			http.Error(w, "role must be additional or satellite", http.StatusBadRequest)
			return
		}
		_, found, err := changeTillRole(r.Context(), tills, posRepo, settingsActorID(r), r.PathValue("id"), role)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "till_role", err)
			return
		}
		if !found {
			http.Error(w, "till not found", http.StatusNotFound)
			return
		}
		// Same as revoke: the button refreshes only #tills-roster
		// ("ok refresh-region"); tills-changed re-fetches the nav sync chip.
		w.Header().Set("HX-Trigger", "tills-changed")
		w.WriteHeader(http.StatusNoContent)
	})

	// A joined till reports its own new role (reportOwnRoleToMain). The
	// bearer is the auth, and it can only ever change the caller's OWN row.
	mux.HandleFunc("POST /api/sync/till-role", func(w http.ResponseWriter, r *http.Request) {
		till, ok := syncTill(w, r, tills)
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "unauthorized"})
			return
		}
		var in struct {
			Role string `json:"role"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		role := strings.TrimSpace(in.Role)
		if !data.ValidTillRole(role) {
			http.Error(w, "role must be additional or satellite", http.StatusBadRequest)
			return
		}
		if _, _, err := changeTillRole(r.Context(), tills, posRepo, "system", till.ID, role); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "sync.error.server", "till_role", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"role": role}, "error": nil})
	})
}
