package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// A tax file that the till cannot fetch or store (ut-docs#8977): the admin sees
// one sentence in the status bar, and the next check-in tells the cloud why, so
// our staff know the same day. Selling never waits for it. It ends by itself
// when the file is stored.

// The two files, by their names in the check-in's tax_files.
const (
	taxFileClosing = "closing"
	taxFileDevice  = "device_log"
)

// The reasons. The cloud knows the same list.
const (
	taxFileProduct     = "needs_product" // the account lacks the paid product for it
	taxFileNoAccess    = "no_access"
	taxFileRefused     = "refused"
	taxFileEmpty       = "empty" // an answer without the file
	taxFileUnreachable = "unreachable"
	taxFileArchive     = "archive" // our cloud did not take it
	taxFileTill        = "till"
)

// Such trouble often ends by itself, so it is said only when it lasts: after the
// second try, and for a file the service has not made yet after some hours. A
// refusal is said at once.
const (
	taxFileLasts      = 50 * time.Minute
	taxFileEmptyLasts = 6 * time.Hour
)

type taxFileError struct {
	code string
	err  error
}

func (e *taxFileError) Error() string { return e.err.Error() }
func (e *taxFileError) Unwrap() error { return e.err }

// taxFault names the reason of err, unless something closer to it already did.
func taxFault(code string, err error) error {
	var known *taxFileError
	var refused *plugins.DownloadRefused
	if err == nil || errors.As(err, &known) || errors.As(err, &refused) {
		return err
	}
	return &taxFileError{code, err}
}

// taxFileCode is "" for no error.
func taxFileCode(err error) string {
	var known *taxFileError
	var refused *plugins.DownloadRefused
	switch {
	case err == nil:
		return ""
	case errors.As(err, &refused):
		switch s := refused.Status; {
		case s == http.StatusUnauthorized:
			return taxFileNoAccess
		case s == http.StatusNotFound: // whatever its text says: most likely not made yet
			return taxFileEmpty
		case s == http.StatusPaymentRequired, s == http.StatusForbidden, refused.Product:
			return taxFileProduct
		case s == http.StatusRequestTimeout, s == http.StatusTooManyRequests, s >= 500:
			return taxFileUnreachable
		}
		return taxFileRefused
	case errors.As(err, &known):
		return known.code
	}
	return taxFileTill
}

type taxFileProblem struct {
	Code  string `json:"code"`
	Since string `json:"since"`
}

func taxFileKey(file string) string { return "sync.tax_file_" + file } // "sync.": this till's own, never copied to another

func readTaxFile(ctx context.Context, d *common.Deps, file string) (p taxFileProblem) {
	_ = json.Unmarshal([]byte(settingTrim(ctx, d, taxFileKey(file))), &p)
	return p
}

// noteTaxFile keeps why a file is missing and since when; code "" ends it.
func noteTaxFile(ctx context.Context, d *common.Deps, file, code string, now time.Time) {
	old := readTaxFile(ctx, d, file)
	if old.Code == code {
		return
	}
	v := ""
	if code != "" {
		p := taxFileProblem{Code: code, Since: old.Since}
		if old.Code == "" {
			p.Since = stampUTC(now)
		}
		raw, _ := json.Marshal(p)
		v = string(raw)
	}
	// settings-write:allow a "sync." key: this till's own note about its own files, per-till by prefix and never synced
	if err := d.Settings.Set(ctx, taxFileKey(file), v); err != nil {
		logging.L().Warnf("fiscal export: note a missing tax file: %v", err)
	}
}

// taxFileProblems is what is worth saying now, by file; never nil.
func taxFileProblems(ctx context.Context, d *common.Deps, now time.Time) map[string]taxFileProblem {
	out := map[string]taxFileProblem{}
	for _, file := range []string{taxFileClosing, taxFileDevice} {
		p := readTaxFile(ctx, d, file)
		if p.Code == "" {
			continue
		}
		wait := taxFileLasts
		switch p.Code {
		case taxFileProduct, taxFileNoAccess, taxFileRefused:
			wait = 0
		case taxFileEmpty:
			wait = taxFileEmptyLasts
		}
		if since, err := time.Parse(time.RFC3339, p.Since); err != nil || !now.Before(since.Add(wait)) {
			out[file] = p
		}
	}
	return out
}

// addTaxFiles puts the state into every check-in of a main till, an empty one
// too: that ends the alarm. A change forces a check-in, like addSigningState.
func addTaxFiles(ctx context.Context, d *common.Deps, extra map[string]any) {
	if entitlement.AsksSetupReport(ctx, d.Settings, "tax_files") && !isJoinedTill(ctx, d) {
		extra["tax_files"] = taxFileProblems(ctx, d, time.Now())
	}
}

// taxFileChipCode is what the status-bar chip of report_archive_status.go says
// about these files; "" = nothing. The closing's file goes first.
func taxFileChipCode(ctx context.Context, d *common.Deps, now time.Time) string {
	if isJoinedTill(ctx, d) {
		return ""
	}
	problems := taxFileProblems(ctx, d, now)
	if p, ok := problems[taxFileClosing]; ok {
		return p.Code
	}
	return problems[taxFileDevice].Code
}
