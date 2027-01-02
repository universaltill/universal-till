package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"golang.org/x/net/http/httpguts"
)

// downloadTimeout bounds one whole download: a device log grows to hundreds of
// megabytes, and a shop's line may be slow.
const downloadTimeout = 30 * time.Minute

// Download is a request a plugin described and the till makes for it.
type Download struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// DownloadRefused: the service answered, but not with the file. Its text stays
// out of the error, because it can name the account.
type DownloadRefused struct {
	Host   string
	Status int
	// Product: the answer speaks of a subscription, a licence or an archive, so
	// the account probably lacks the paid product this file needs.
	Product bool
}

func (e *DownloadRefused) Error() string {
	return fmt.Sprintf("download from %s: status %d", e.Host, e.Status)
}

var productWords = regexp.MustCompile(`(?i)subscription|licen[cs]e|archive`)

// FetchFor makes the request under pluginID's own network permissions and
// writes the answer's body to w (ut-docs#8977): a plugin can hold 256 KB of an
// answer, an export file is far larger. The headers hold a secret, so they are
// never logged, and a redirect is refused, because it would carry them on.
// Never for the sale path: it may take minutes.
func FetchFor(ctx context.Context, db *sql.DB, pluginID string, d Download, w io.Writer, limit int64) (int64, error) {
	return fetchFor(ctx, db, defaultPluginHTTPClient, pluginID, d, w, limit)
}

func fetchFor(ctx context.Context, db *sql.DB, base *http.Client, pluginID string, d Download, w io.Writer, limit int64) (int64, error) {
	s := &hostState{pluginID: pluginID, db: db}
	if httpEgressDemoDenied(s) {
		return 0, errEgressDenied
	}
	// A job waits for its own deadline, not for the 30 s of an ordinary event.
	ctx, cancel := context.WithTimeout(WithJob(withHostState(ctx, s), JobCall{}), downloadTimeout)
	defer cancel()
	u, grants, code := admitHTTPRequest(ctx, s, d.URL)
	if code != 0 {
		return 0, fmt.Errorf("download for %s: the address is not allowed (%d)", pluginID, code)
	}
	req, err := http.NewRequestWithContext(withEgressGrants(ctx, grants), d.Method, u.String(), nil)
	if err != nil {
		return 0, fmt.Errorf("download for %s: the request is not valid", pluginID)
	}
	for k, v := range d.Headers {
		if !httpguts.ValidHeaderFieldName(k) { // net/http's error would show it
			return 0, fmt.Errorf("download for %s: a header name is not valid", pluginID)
		}
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", "UniversalTill-plugin/"+pluginID)
	client := *base
	client.Timeout = downloadTimeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error // its text holds the whole address
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, fmt.Errorf("download from %s: %w", u.Hostname(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		refused := &DownloadRefused{Host: u.Hostname(), Status: resp.StatusCode}
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			text, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			refused.Product = productWords.Match(text)
		}
		return 0, refused
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	switch {
	case err != nil:
		return n, fmt.Errorf("download from %s: %w", u.Hostname(), err)
	case n > limit:
		return n, fmt.Errorf("download from %s: larger than %d bytes", u.Hostname(), limit)
	}
	return n, nil
}
