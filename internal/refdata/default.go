package refdata

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/paths"
)

var (
	shared   *Store
	sharedMu sync.Mutex
)

// SharedStore is the till's one pack cache (paths.Data("refdata")); the
// downloader writes it, the address form reads it.
func SharedStore() *Store {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	dir := paths.Data("refdata")
	if shared == nil || shared.Dir != dir {
		shared = &Store{Dir: dir}
	}
	return shared
}

var (
	activity atomic.Int64 // unix nanos of the last changing request
	current  atomic.Pointer[Syncer]
)

// Middleware records the last changing request (POST, PUT, PATCH, DELETE: a
// sale, a save) so the downloader waits for a quiet till.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			activity.Store(time.Now().UnixNano())
		}
		next.ServeHTTP(w, r)
	})
}

// idleFor is true when no changing request came in the last quiet period.
func idleFor(quiet time.Duration) bool {
	return time.Since(time.Unix(0, activity.Load())) >= quiet
}

// Quiet reports that no changing request (a sale, a save) came in the last d:
// background cloud jobs wait for it so they never run during a sale.
func Quiet(d time.Duration) bool { return idleFor(d) }

// CurrentStatus is the running downloader's status (empty when none runs).
func CurrentStatus() Status {
	if s := current.Load(); s != nil {
		return s.Status()
	}
	return Status{}
}

// NewSyncer builds the downloader for this till: the cloud connection is the
// till's own device credential, the countries are the shop's. A demo till, a
// stopped one, or one without a credential gets nil from Conn and does nothing.
func NewSyncer(cfg *config.Config, sqlDB *sql.DB) *Syncer {
	set := data.NewSettingsRepo(sqlDB)
	httpc := netaccess.NewClient(15 * time.Minute) // a pack is at most 10 MiB; the timeout bounds a stalled one
	s := &Syncer{
		Store: SharedStore(),
		Conn: func() *Client {
			if cfg == nil || cfg.Demo {
				return nil
			}
			ctx := context.Background()
			if v, _, _ := set.Get(ctx, enroll.KeyStopped); strings.TrimSpace(v) == "true" {
				return nil
			}
			m := enroll.Effective(cfg).Marketplace
			if !enroll.CredentialsComplete(m) {
				return nil
			}
			return &Client{HTTP: httpc, Endpoint: m.EndpointURL, StoreID: m.StoreID, Token: m.MerchantToken}
		},
		Countries: func() []string {
			ctx := context.Background()
			v, _, _ := set.Get(ctx, data.StoreCountrySettingsKey)
			saved, _ := data.AddressCountries(ctx, sqlDB)
			return append([]string{v}, saved...)
		},
		Validate: data.ValidateRefPack,
		Idle:     func() bool { return idleFor(20 * time.Second) },
	}
	current.Store(s)
	return s
}

// Request queues a country's pack on the running downloader (a form picked
// it). It reports whether a download is queued or on its way; false when there
// is nothing to wait for or no downloader runs (demo, no credential).
func Request(cc string) bool {
	s := current.Load()
	if s == nil || s.Conn == nil || s.Conn() == nil {
		return false
	}
	return s.Request(cc)
}
