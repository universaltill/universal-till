package paybroker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// The till's client for the cloud's provider connect routes (ADR-0260
// amendment 2b): the shop's main or standalone till connects its provider
// account with no my. account. Same enrolment, same device Bearer and same
// transport as the payment ops; core only (a plugin reaches these through the
// payment_connect host function). One generic route family, the provider id in
// the path:
//
//	POST   .../integrations/{provider}/app/till/start    -> install_url
//	GET    .../integrations/{provider}/app/till/status?flow_id=
//	POST   .../integrations/{provider}/app/till/confirm {flow_id}
//	DELETE .../integrations/{provider}/app/till?mode=pending&flow_id=  -> cancel the open flow only
//	DELETE .../integrations/{provider}/app/till?mode=disconnect
//
// start returns an opaque flow_id the till keeps and sends with status,
// confirm and cancel. The install URL carries a single-use state: it is shown
// (QR, link) and never logged. The manager PIN is checked by core before start,
// confirm or disconnect.

// ErrNotSupported: the cloud has no connect flow for this provider (it
// answered 404 or 501 to a start). Which providers the cloud supports is the
// cloud's data; the till knows no provider by name.
var ErrNotSupported = errors.New("paybroker: provider has no connect flow")

// providerIDRe is the shape of a provider id (a payment plugin's payment
// entry key). It is only a path-safety check: core carries no list of
// providers.
var providerIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidProvider reports whether provider can be spliced into a cloud route.
func ValidProvider(provider string) bool { return providerIDRe.MatchString(provider) }

// tillRoute is the cloud route of provider's connect flow ("" = invalid id).
func tillRoute(provider string) string {
	if !ValidProvider(provider) {
		return ""
	}
	return "/v1/integrations/" + provider + "/app/till"
}

// TillStartAnswer is the start answer: where the owner installs the app.
type TillStartAnswer struct {
	FlowID     string // opaque; sent back with status, confirm and cancel
	InstallURL string // "" for a pairing_code flow
	// UserCode is the short code of a pairing_code flow, shown to the owner to
	// type on the device; "" for a flow that uses an install link.
	UserCode  string
	ExpiresIn int       // seconds; 0 when the cloud sent none
	ExpiresAt time.Time // zero when the cloud sent none
}

// userCodeRe is the shape of a pairing code the till shows: short, printable.
var userCodeRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 -]{3,31}$`)

// TillStatusAnswer is one poll. State is the cloud's: none, waiting,
// exchanging (the cloud is finishing the grant: still waiting), pending_confirm,
// connected, not_connected, mode_mismatch, failed, cancelled or expired. Account fields are set for pending_confirm and connected.
type TillStatusAnswer struct {
	State         string
	AccountLabel  string
	AccountSuffix string // last 4 characters of the provider account id
	Mode          string // "test", "live" or ""
	ExpiresAt     time.Time
	InstallState  string // the shop's install: connected, not_connected, needs_reconnect, mode_mismatch
	// ConfirmedBy is the local user id the confirm of this flow carried
	// (approved_by), echoed by the cloud for a connected flow so an adopted
	// connection is audited with its original approver (ADR-0266 E266-4).
	// "" when the cloud sends none or one of the wrong shape.
	ConfirmedBy string
}

// approverIDRE is the shape of a local user id the till sends and accepts
// back (opaque ids only; anything else is dropped).
var approverIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// TillConfirmAnswer is what a confirm returns.
type TillConfirmAnswer struct {
	AccountLabel  string
	AccountSuffix string
	Mode          string
	Livemode      bool
}

// TillStart asks the cloud for the install link of this till's flow.
func TillStart(ctx context.Context, provider string) (TillStartAnswer, error) {
	if tillRoute(provider) == "" {
		return TillStartAnswer{}, ErrNotAllowed
	}
	out, err := send(ctx, CallerCore, http.MethodPost, tillRoute(provider)+"/start", "app_till_start", []byte(`{}`))
	if err != nil {
		var he *HTTPError
		if errors.As(err, &he) && (he.Status == http.StatusNotFound || he.Status == http.StatusNotImplemented) {
			return TillStartAnswer{}, ErrNotSupported // a start has no flow to be "gone": the cloud has no such provider
		}
		return TillStartAnswer{}, err
	}
	var a struct {
		FlowID     string `json:"flow_id"`
		InstallURL string `json:"install_url"`
		UserCode   string `json:"user_code"`
		ExpiresIn  int    `json:"expires_in"`
		ExpiresAt  string `json:"expires_at"`
	}
	if json.Unmarshal(out, &a) != nil || a.FlowID == "" || len(a.FlowID) > 128 {
		return TillStartAnswer{}, ErrCredentialUnavailable
	}
	res := TillStartAnswer{FlowID: a.FlowID, ExpiresIn: a.ExpiresIn}
	if t, err := time.Parse(time.RFC3339, a.ExpiresAt); err == nil {
		res.ExpiresAt = t
		if res.ExpiresIn <= 0 {
			if d := int(time.Until(t).Seconds()); d > 0 {
				res.ExpiresIn = d
			}
		}
	}
	if a.InstallURL != "" {
		// A flow with an install link: only a plain https link is ever shown or opened.
		if u, err := url.Parse(a.InstallURL); err != nil || u.Scheme != "https" || u.Host == "" || len(a.InstallURL) > 2048 {
			return TillStartAnswer{}, ErrCredentialUnavailable
		}
		res.InstallURL = a.InstallURL
		return res, nil
	}
	// A pairing_code flow: no link, a short code instead.
	if !userCodeRe.MatchString(a.UserCode) {
		return TillStartAnswer{}, ErrCredentialUnavailable
	}
	res.UserCode = a.UserCode
	return res, nil
}

// TillStatus reads the state of this till's flow.
func TillStatus(ctx context.Context, provider, flowID string) (TillStatusAnswer, error) {
	if tillRoute(provider) == "" {
		return TillStatusAnswer{}, ErrNotAllowed
	}
	out, err := send(ctx, CallerCore, http.MethodGet, tillRoute(provider)+"/status?flow_id="+url.QueryEscape(flowID), "app_till_status", nil)
	if err != nil {
		return TillStatusAnswer{}, err
	}
	var a struct {
		State         string `json:"state"`
		AccountLabel  string `json:"account_label"`
		AccountSuffix string `json:"account_suffix"`
		Mode          string `json:"mode"`
		ExpiresAt     string `json:"expires_at"`
		Install       *struct {
			State string `json:"state"`
		} `json:"install"`
		ConfirmedBy string `json:"confirmed_by"`
	}
	if json.Unmarshal(out, &a) != nil || a.State == "" {
		return TillStatusAnswer{}, ErrCredentialUnavailable
	}
	res := TillStatusAnswer{State: a.State, AccountLabel: clip(a.AccountLabel, maxLabelLen), AccountSuffix: clip(a.AccountSuffix, 8), Mode: a.Mode}
	if res.Mode != "test" && res.Mode != "live" {
		res.Mode = ""
	}
	if t, err := time.Parse(time.RFC3339, a.ExpiresAt); err == nil {
		res.ExpiresAt = t
	}
	if a.Install != nil {
		res.InstallState = a.Install.State
	}
	noteRelayInstall(provider, res.InstallState)
	if approverIDRE.MatchString(a.ConfirmedBy) {
		res.ConfirmedBy = a.ConfirmedBy
	}
	return res, nil
}

// TillConfirm turns the pending grant of this till into the shop's install.
// approvedBy is the local id of the manager whose PIN approved the confirm;
// it is sent so the cloud can echo it on status (ADR-0266 E266-4), and left
// out when empty or not an opaque id.
func TillConfirm(ctx context.Context, provider, flowID, approvedBy string) (TillConfirmAnswer, error) {
	if tillRoute(provider) == "" {
		return TillConfirmAnswer{}, ErrNotAllowed
	}
	req := map[string]string{"flow_id": flowID}
	if approverIDRE.MatchString(approvedBy) {
		req["approved_by"] = approvedBy
	}
	body, _ := json.Marshal(req)
	out, err := send(ctx, CallerCore, http.MethodPost, tillRoute(provider)+"/confirm", "app_till_confirm", body)
	if err != nil {
		return TillConfirmAnswer{}, err
	}
	var a struct {
		AccountLabel  string `json:"account_label"`
		AccountSuffix string `json:"account_suffix"`
		Mode          string `json:"mode"`
		Livemode      bool   `json:"livemode"`
	}
	if json.Unmarshal(out, &a) != nil {
		return TillConfirmAnswer{}, ErrCredentialUnavailable
	}
	return TillConfirmAnswer{AccountLabel: clip(a.AccountLabel, maxLabelLen), AccountSuffix: clip(a.AccountSuffix, 8), Mode: a.Mode, Livemode: a.Livemode}, nil
}

// TillDisconnect deletes the shop's sealed token in the cloud and ends any
// open flow.
func TillDisconnect(ctx context.Context, provider string) error {
	if tillRoute(provider) == "" {
		return ErrNotAllowed
	}
	_, err := send(ctx, CallerCore, http.MethodDelete, tillRoute(provider)+"?mode=disconnect", "app_till_disconnect", nil)
	return err
}

// TillCancel ends this till's open flow only (the install is untouched).
func TillCancel(ctx context.Context, provider, flowID string) error {
	if tillRoute(provider) == "" {
		return ErrNotAllowed
	}
	_, err := send(ctx, CallerCore, http.MethodDelete, tillRoute(provider)+"?mode=pending&flow_id="+url.QueryEscape(flowID), "app_till_cancel", nil)
	return err
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n])
	}
	return s
}
