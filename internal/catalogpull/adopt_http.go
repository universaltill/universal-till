package catalogpull

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// NewHTTPAdopter posts to POST <endpoint>/v1/stores/catalog/adoption and
// .../adoption/complete (contract cloud-catalog-changes.md 1.4.0) with the
// till's own per-device bearer credential, as NewHTTPPoster does. token is a
// secret: it is never put on an error or a log line. 401, 402, 403, 404, 409
// and 503 are StopErrors (code from the error envelope, http_<n> when it has
// none); any other non-200 is a StatusError and the run resumes next tick.
func NewHTTPAdopter(client *http.Client, endpoint, storeID, token string) (AdoptPoster, CompletePoster) {
	base := strings.TrimRight(endpoint, "/") + "/v1/stores/catalog/adoption"
	do := func(ctx context.Context, url string, payload map[string]any, limit int64, out any) error {
		body, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("catalogpull: encode adoption: %w", err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
			code := errorCode(raw)
			switch resp.StatusCode {
			case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound,
				http.StatusConflict, http.StatusServiceUnavailable:
				if code == "" {
					code = "http_" + strconv.Itoa(resp.StatusCode)
				}
				return &StopError{Status: resp.StatusCode, Code: code}
			}
			return &StatusError{Status: resp.StatusCode, Code: code}
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(out); err != nil {
			return fmt.Errorf("catalogpull: decode adoption answer: %w", err)
		}
		return nil
	}
	up := func(ctx context.Context, rows []AdoptRow) ([]AdoptAnswer, error) {
		var env struct {
			Data *struct {
				Results []AdoptAnswer `json:"results"`
			} `json:"data"`
		}
		if err := do(ctx, base, map[string]any{"store_id": storeID, "rows": rows}, maxAnswerBody, &env); err != nil {
			return nil, err
		}
		if env.Data == nil {
			return nil, errors.New("catalogpull: adoption answers without data")
		}
		return env.Data.Results, nil
	}
	complete := func(ctx context.Context, totals map[string]int) (CompleteAnswer, error) {
		var env struct {
			Data *CompleteAnswer `json:"data"`
		}
		if err := do(ctx, base+"/complete", map[string]any{"store_id": storeID, "totals": totals}, maxErrorBody, &env); err != nil {
			return CompleteAnswer{}, err
		}
		if env.Data == nil {
			return CompleteAnswer{}, errors.New("catalogpull: adoption complete answer without data")
		}
		return *env.Data, nil
	}
	return up, complete
}
