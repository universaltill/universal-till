// Package fiscalconnect is the till's side of the easy signing connection
// (ut-docs architecture/fiskaltrust-easy-connect.md): the cloud lists the
// cash boxes of the shop's own provider account, and sends the key of the one
// the shop picked, HPKE-sealed to this till's directive key.
//
// The key is never logged and never part of an error. The log carries the path
// and the HTTP status only.
package fiscalconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
)

const (
	listPath   = "/v1/stores/fiscal/provider-connect/cashboxes"
	selectPath = "/v1/stores/fiscal/provider-connect/select"

	// Info is the HPKE purpose text: a value sealed for something else never opens.
	Info = "universaltill/fiscal-credential/v1"

	// Sandbox is the only environment this version connects.
	Sandbox = "sandbox"

	// StateReady: the list has at least one cash box.
	StateReady     = "ready"
	StateNoCashbox = "no_cashbox"
	StateNotTied   = "not_tied"

	callTimeout  = 15 * time.Second
	maxAnswer    = 256 << 10
	maxCashboxes = 500
	maxText      = 120
	maxPlain     = 6144
	maxToken     = 4096
)

// Codes of Error. The cloud's own codes pass through as they are.
const (
	CodeOffline    = "offline"     // the cloud was not reached
	CodeNotLinked  = "not_linked"  // this till has no cloud credential
	CodeBadAnswer  = "bad_answer"  // an answer this till does not accept
	CodeNotEnabled = "not_enabled" // switched off, or a cloud without it
)

// Error says why a call failed, as a code only.
type Error struct{ Code string }

func (e *Error) Error() string { return "fiscal connect: " + e.Code }

// Target is the cloud endpoint and this till's identity there.
type Target struct{ BaseURL, Bearer, StoreID, DeviceID string }

// Cashbox is one cash box of the shop's provider account.
type Cashbox struct {
	ID, Description string
	Outlet          int64 // 0 = none
}

// List is the answer to "which cash boxes does this shop have".
type List struct {
	State, Company string
	Cashboxes      []Cashbox
}

// Sealed opens a sealed value (directivekey.Store).
type Sealed interface {
	OpenSealed(sealed, info, aad string) ([]byte, error)
}

// Client calls the cloud.
type Client struct{ http *http.Client }

// New returns a client that follows no redirect: the bearer stays with its host.
func New() *Client {
	c := netaccess.NewClient(callTimeout)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{http: c}
}

// List asks for the shop's cash boxes. An entry without a usable id is left out.
func (c *Client) List(ctx context.Context, t Target, provider string) (List, error) {
	var in struct {
		State       string `json:"state"`
		Environment string `json:"environment"`
		Company     string `json:"company_name"`
		Cashboxes   []struct {
			ID          string `json:"cashbox_id"`
			Description string `json:"description"`
			Outlet      *int64 `json:"outlet_number"`
		} `json:"cashboxes"`
	}
	if err := c.post(ctx, t, listPath, map[string]string{"provider": provider}, &in); err != nil {
		return List{}, err
	}
	out := List{State: in.State, Company: plain(in.Company)}
	if in.State != StateReady {
		return out, nil
	}
	if in.Environment != Sandbox {
		return List{}, &Error{CodeBadAnswer}
	}
	for _, b := range in.Cashboxes {
		if ValidID(b.ID) && len(out.Cashboxes) < maxCashboxes {
			box := Cashbox{ID: b.ID, Description: plain(b.Description)}
			if b.Outlet != nil {
				box.Outlet = *b.Outlet
			}
			out.Cashboxes = append(out.Cashboxes, box)
		}
	}
	if len(out.Cashboxes) == 0 {
		out.State = StateNoCashbox
	}
	return out, nil
}

// Key asks for the key of one cash box and opens it. requestID is made by this
// till for this one question. The value is opened only with what this till
// asked: its shop, its device, its request, its cash box, the sandbox.
// directiveID is the message from my. that is carried out, "" for a tap.
func (c *Client) Key(ctx context.Context, t Target, keys Sealed, provider, cashboxID, requestID, directiveID string) (string, error) {
	var in struct {
		Provider    string `json:"provider"`
		Environment string `json:"environment"`
		CashboxID   string `json:"cashbox_id"`
		RequestID   string `json:"request_id"`
		Sealed      string `json:"credential_sealed"`
	}
	ask := map[string]string{"provider": provider, "cashbox_id": cashboxID, "request_id": requestID}
	if directiveID != "" {
		ask["directive_id"] = directiveID
	}
	if err := c.post(ctx, t, selectPath, ask, &in); err != nil {
		return "", err
	}
	if in.Provider != provider || in.Environment != Sandbox || in.CashboxID != cashboxID || in.RequestID != requestID {
		return "", &Error{CodeBadAnswer}
	}
	return Open(keys, in.Sealed, t, provider, cashboxID, requestID)
}

// Open opens one sealed key and checks that the inside says the same.
func Open(keys Sealed, sealed string, t Target, provider, cashboxID, requestID string) (string, error) {
	aad := strings.Join([]string{t.StoreID, t.DeviceID, requestID, provider, Sandbox, cashboxID}, "\n")
	pt, err := keys.OpenSealed(sealed, Info, aad)
	if err != nil {
		return "", &Error{CodeBadAnswer}
	}
	defer clear(pt)
	var in struct {
		V           int    `json:"v"`
		Provider    string `json:"provider"`
		Environment string `json:"environment"`
		AccountID   string `json:"account_id"`
		AccessToken string `json:"access_token"`
	}
	if len(pt) > maxPlain || json.Unmarshal(pt, &in) != nil || in.V != 1 || in.Provider != provider ||
		in.Environment != Sandbox || in.AccountID != cashboxID {
		return "", &Error{CodeBadAnswer}
	}
	token := strings.TrimSpace(in.AccessToken)
	if token == "" || len(token) > maxToken || strings.ContainsFunc(token, unicode.IsControl) {
		return "", &Error{CodeBadAnswer}
	}
	return token, nil
}

// ValidID reports whether id is a UUID in its 36 character form.
func ValidID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, r := range id {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
	}
	return true
}

// plain keeps the printable part of a text that came from outside, on one
// line and at a length that fits a button. Direction marks go: they could turn
// the text around it.
func plain(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxText {
		s = string(r[:maxText]) + "…"
	}
	return s
}

func (c *Client) post(ctx context.Context, t Target, path string, body, out any) error {
	if t.Bearer == "" || t.StoreID == "" || t.DeviceID == "" || !secureBase(t.BaseURL) {
		return &Error{CodeNotLinked}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return &Error{CodeBadAnswer}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return &Error{CodeNotLinked}
	}
	req.Header.Set("Authorization", "Bearer "+t.Bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		logging.L().Warnf("fiscal connect: %s not reached", path)
		return &Error{CodeOffline}
	}
	defer resp.Body.Close()
	logging.L().Infof("fiscal connect: %s status=%d", path, resp.StatusCode)
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	defer clear(answer)
	if err != nil {
		return &Error{CodeOffline}
	}
	if resp.StatusCode != http.StatusOK {
		code := errorCode(answer)
		if resp.StatusCode == http.StatusNotFound && code != "cashbox_not_found" {
			code = CodeNotEnabled // a cloud that does not know the path yet, too
		}
		if code == "" {
			code = CodeBadAnswer
		}
		return &Error{code}
	}
	env := struct {
		Data any `json:"data"`
	}{Data: out}
	if len(answer) > maxAnswer || json.Unmarshal(answer, &env) != nil {
		return &Error{CodeBadAnswer}
	}
	return nil
}

func secureBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())))
}

// errorCode reads {"error":{"code":...}}, only when it looks like a code.
func errorCode(raw []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || len(e.Error.Code) > 64 || strings.Trim(e.Error.Code, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		return ""
	}
	return e.Error.Code
}
