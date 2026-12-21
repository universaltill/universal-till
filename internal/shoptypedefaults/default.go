package shoptypedefaults

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/refdata"
	"github.com/universaltill/universal-till/internal/settings"
)

// New builds the syncer for this till: the cloud connection is the till's own
// device credential; a demo till, a stopped one or one without a complete
// credential gets nil from Conn and does nothing. The fetch waits for a quiet
// till (no sale or save in the last 20 seconds).
func New(cfg *config.Config, db *sql.DB) *Syncer {
	st := settings.NewStore(db)
	httpc := netaccess.NewClient(30 * time.Second)
	return &Syncer{
		Store: st,
		Conn: func() *Client {
			if cfg == nil || cfg.Demo {
				return nil
			}
			if v, _, _ := st.Get(context.Background(), enroll.KeyStopped); strings.TrimSpace(v) == "true" {
				return nil
			}
			m := enroll.Effective(cfg).Marketplace
			if !enroll.CredentialsComplete(m) {
				return nil
			}
			return &Client{HTTP: httpc, Endpoint: m.EndpointURL, StoreID: m.StoreID, Token: m.MerchantToken}
		},
		// Local Plus and above with an active subscription (the same gate as the
		// check-in): a free shop's history stays on the till.
		Paid: func(ctx context.Context) bool { return entitlement.SyncAllowed(ctx, st) },
		Idle: func() bool { return refdata.Quiet(20 * time.Second) },
	}
}
