package pages

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/print"
)

// noSaleReasonMaxRunes caps the optional free-text reason on a no-sale.
const noSaleReasonMaxRunes = 200

// noSaleRequest is POST /api/pos/no-sale's JSON body.
type noSaleRequest struct {
	ManagerPIN string `json:"manager_pin"`
	Reason     string `json:"reason"`
	// Approval is the single-use token from a refusal's error.approval
	// (ut-docs#7140); a manager_pin without it approves nothing.
	Approval string `json:"approval"`
}

// registerNoSaleAPI wires POST /api/pos/no-sale (ut-docs#2558): open the cash
// drawer without a sale. Behind the normal session middleware (not
// auth-exempt) and deliberately NOT a self-order/kiosk route — it never
// touches a basket at all.
//
// Order of operations:
//  1. authorize — the cash_adjustment permission, exactly like a cash skim
//     (shifts_api.go): a role holding it opens with no PIN, any other
//     session needs a bound manager approval (ut-docs#7140): the refusal
//     carries a single-use token in error.approval, the retry sends it with
//     the manager PIN. 403 (429 once the PIN lockout trips).
//  2. kick the drawer — print.OpenDrawer sends only the kick pulse over the
//     thermal transport. No printer / a system printer → 409; the printer
//     refusing or unreachable → 503. Nothing is recorded on failure: the
//     drawer did not open.
//  3. record — the no_sale_events row and its audit_log row in one
//     transaction (InsertAuditElevated when a PIN elevated the request).
//  4. publish till.drawer.no_sale (best-effort, after commit and response).
//
// Not a customer document: no receipt is printed, so the ADR-0124
// customer-document suppression does not apply.
func registerNoSaleAPI(mux *http.ServeMux, d *common.Deps) {
	registerNoSaleUI(mux, d)
	mux.HandleFunc("POST /api/pos/no-sale", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		var req noSaleRequest
		// An empty body is an empty request (no PIN, no reason).
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeNoSaleError(w, http.StatusBadRequest, "invalid_request", "request body must be a JSON object")
			return
		}
		reason := strings.TrimSpace(req.Reason)
		if utf8.RuneCountInString(reason) > noSaleReasonMaxRunes {
			writeNoSaleError(w, http.StatusBadRequest, "reason_too_long", "reason must be at most 200 characters")
			return
		}

		// The register the event will record (read-only; the EnsureRegister
		// self-heal write stays after the gate and the kick). The approval is
		// bound to it, the session user and the trimmed reason (ut-docs#7140).
		registerID := tillRegisterIDBestEffort(ctx, d)
		binding := approvalBinding("/api/pos/no-sale", getSessionUserID(r), []string{"cash_adjustment"},
			[]elevationHiddenField{{"reason", reason}}, registerID)
		elev, tok := checkOrElevateApproval(d, r, binding, strings.TrimSpace(req.ManagerPIN), req.Approval, "cash_adjustment")
		actorID, approverID := elev.ActorID, ""
		switch elev.Outcome {
		case needsElevation:
			writeElevationRefusalJSON(w, r, elev, tok, http.StatusTooManyRequests)
			return
		case elevated:
			approverID = elev.ApproverID
		default: // allowed
			if actorID == "" {
				// canPerform can't be true without a session user while
				// auth is on; fail closed if it ever is (the skim's rule).
				writeNoSaleError(w, http.StatusForbidden, "manager_pin_required", "manager PIN required")
				return
			}
		}

		id, ev, fail := openNoSale(ctx, d, actorID, approverID, reason, registerID, elev.Outcome == elevated)
		if fail != nil {
			writeNoSaleError(w, fail.status, fail.code, fail.message)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": map[string]string{"id": id}, "error": nil})
		// Best-effort, after commit and after the response: the drawer
		// never waits on a plugin (ut-docs#5758).
		dispatchTillDrawerNoSale(context.WithoutCancel(ctx), d, id, ev)
	})
}

// registerNoSaleUI wires POST /ui/pos/no-sale (owner 2026-12-22): the sale
// screen's No Sale, drawn by a plugin button whose target_action is
// plugins.CoreActionNoSale. Same gate, kick and record as the JSON route;
// the answer is an inline notice for #plugin-button-status, or the bound
// manager-PIN prompt (ut-docs#7085) that posts back here.
func registerNoSaleUI(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /ui/pos/no-sale", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		registerID := tillRegisterIDBestEffort(ctx, d)
		elev, tok := checkOrElevateBound(d, r, approvalBinding("/ui/pos/no-sale", getSessionUserID(r),
			[]string{"cash_adjustment"}, nil, registerID), "cash_adjustment")
		approverID := ""
		switch elev.Outcome {
		case needsElevation:
			renderElevationPrompt(w, r, "/ui/pos/no-sale", "#plugin-button-status",
				httpx.T(locale, "elevation.summary.no_sale"),
				[]elevationHiddenField{{Name: "approval", Value: tok}}, elev)
			return
		case elevated:
			approverID = elev.ApproverID
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if elev.ActorID == "" {
			httpx.RenderNotice(w, locale, "error", "common.error.manager_or_admin_required")
			return
		}
		id, ev, fail := openNoSale(ctx, d, elev.ActorID, approverID, "", registerID, elev.Outcome == elevated)
		if fail != nil {
			httpx.RenderNotice(w, locale, "error", fail.noticeKey)
			return
		}
		httpx.RenderNotice(w, locale, "success", "pos.no_sale.opened")
		dispatchTillDrawerNoSale(context.WithoutCancel(ctx), d, id, ev)
	})
}

// noSaleFailure is why a No Sale did not complete: the JSON code and
// message, the status, and the i18n key of the sale screen's notice.
type noSaleFailure struct {
	status        int
	code, message string
	noticeKey     string
}

// openNoSale is steps 2 and 3 of a No Sale once it is authorized (shared by
// POST /api/pos/no-sale and the sale screen's POST /ui/pos/no-sale): kick
// the drawer, then record the event and its audit row. Nothing is recorded
// when the kick fails. The caller publishes till.drawer.no_sale after its
// response.
func openNoSale(ctx context.Context, d *common.Deps, actorID, approverID, reason, registerID string, wasElevated bool) (string, data.NoSaleEvent, *noSaleFailure) {
	cfg, err := printerConfigChecked(ctx, d)
	if err != nil {
		logging.L().Errorf("no-sale: read printer settings: %v", err)
		return "", data.NoSaleEvent{}, &noSaleFailure{http.StatusInternalServerError, "printer_settings_unavailable", "printer settings could not be read", "pos.no_sale.failed"}
	}
	if err := print.OpenDrawer(ctx, cfg); err != nil {
		switch {
		case errors.Is(err, print.ErrNoDrawerPrinter):
			return "", data.NoSaleEvent{}, &noSaleFailure{http.StatusConflict, "no_drawer_printer", "no receipt printer is configured to open the cash drawer", "pos.no_sale.no_printer"}
		case errors.Is(err, print.ErrDrawerUnsupported):
			return "", data.NoSaleEvent{}, &noSaleFailure{http.StatusConflict, "drawer_unsupported", "the configured printer type cannot open a cash drawer", "pos.no_sale.no_printer"}
		default:
			logging.L().Warnf("no-sale: drawer kick failed: %v", err)
			return "", data.NoSaleEvent{}, &noSaleFailure{http.StatusServiceUnavailable, "drawer_kick_failed", "the cash drawer could not be opened", "pos.no_sale.failed"}
		}
	}

	// The drawer is physically open from here on: a client that goes
	// away now must not cancel the record (engine_config.go's
	// WithoutCancel rule for work after an irreversible step).
	ctx = context.WithoutCancel(ctx)

	// The register a sale rung up on this device right now would
	// record (tender: this till's register identity, then the
	// EnsureRegister self-heal), so the open lands in the same
	// (business date, till) cloud-rollup key as that device's sales.
	repo := data.NewPOSRepo(d.Db)
	if registerID == "" {
		if regID, err := repo.EnsureRegister(ctx); err == nil {
			registerID = regID
		}
	}
	ev := data.NoSaleEvent{
		RegisterID: registerID, ActorID: actorID, ApproverID: approverID, Reason: reason,
	}
	id, err := recordNoSale(ctx, d, repo, &ev, wasElevated)
	if err != nil {
		// The drawer is already open; say so rather than pretend.
		logging.L().Errorf("no-sale: drawer opened but not recorded: %v", err)
		return "", ev, &noSaleFailure{http.StatusInternalServerError, "not_recorded", "the drawer opened but the no-sale could not be recorded", "pos.no_sale.not_recorded"}
	}
	return id, ev, nil
}

// recordNoSale writes the event row and its audit row atomically; an empty
// e.CreatedAt is stamped (and written back) after the write lock is held.
func recordNoSale(ctx context.Context, d *common.Deps, repo *data.POSRepo, e *data.NoSaleEvent, wasElevated bool) (string, error) {
	tx, err := d.Db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	// ut-docs#5831 (review B1): stamp after the write lock is held (BeginTx).
	if e.CreatedAt == "" {
		e.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	id, err := repo.InsertNoSaleEvent(ctx, tx, *e)
	if err != nil {
		return "", err
	}
	payload := map[string]any{"reason": e.Reason, "register_id": e.RegisterID}
	if wasElevated {
		// Approver of record is the PIN owner; the blocked session user
		// rides along (InsertAuditElevated's convention).
		err = repo.InsertAuditElevated(ctx, tx, e.ApproverID, e.ActorID, "cash_drawer", id, "no_sale", payload, e.CreatedAt, "")
	} else {
		err = repo.InsertAudit(ctx, tx, e.ActorID, "cash_drawer", id, "no_sale", payload, e.CreatedAt, "")
	}
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

// writeNoSaleError writes the repo's JSON error envelope.
func writeNoSaleError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"data": nil, "error": map[string]string{"code": code, "message": msg}})
}

const tillDrawerNoSaleEvent = plugins.TillDrawerNoSaleEvent

// publishTillDrawerNoSale is a test seam.
var publishTillDrawerNoSale = func(ctx context.Context, bus *plugins.EventBus, ev plugins.TillDrawerNoSalePayload) (string, error) {
	return bus.PublishTillDrawerNoSale(ctx, ev)
}

// dispatchTillDrawerNoSale publishes till.drawer.no_sale (ut-docs#5758).
// HasSubscribers first: zero subscribers = one map lookup under RLock, no
// payload, no Publish, no event_published audit row, no DB read.
func dispatchTillDrawerNoSale(ctx context.Context, d *common.Deps, id string, e data.NoSaleEvent) {
	bus := plugins.SharedBus(d.Db)
	if !bus.HasSubscribers(tillDrawerNoSaleEvent) {
		return
	}
	sendTillDrawerNoSale(ctx, bus, plugins.TillDrawerNoSalePayload{
		NoSaleID: id, RegisterID: e.RegisterID, TillID: e.TillID,
		ActorID: e.ActorID, ApproverID: e.ApproverID, CreatedAt: e.CreatedAt,
	})
}

// sendTillDrawerNoSale is split out so its defer/recover never touches the
// zero-plugin path.
func sendTillDrawerNoSale(ctx context.Context, bus *plugins.EventBus, ev plugins.TillDrawerNoSalePayload) {
	defer logging.RecoverAndLog("pages.tillDrawerNoSale")
	// The row is committed and the drawer open: a client that hangs up
	// after the 200 must not cancel the permission check / enqueue.
	ctx = context.WithoutCancel(ctx)
	if _, err := publishTillDrawerNoSale(ctx, bus, ev); err != nil {
		logging.L().Warnf("no-sale: publish %s for %s: %v", tillDrawerNoSaleEvent, ev.NoSaleID, err) // id only: no reason, no payload
	}
}
