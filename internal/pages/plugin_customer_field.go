package pages

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pluginview"
)

// The customer field in plugin forms (owner 2026-12-16; design
// temp/booking-customers-design-1217.md seams S1 and S4). Core draws the
// picker (the sale screen's bounded search, recent picks, an inline "New
// customer"); the plugin gets only a customer id, verified here before it is
// forwarded. A typed new customer is matched or created here, on saving the
// plugin's form, by the one rule data.ResolveCustomer (same phone or email
// links, none creates, two or more asks the operator to pick). Creating
// follows the sale screen's gates: data_management, or the shop's "staff can
// add customers" switch with 30 an hour per user; never on a replica; the
// offers tick only for data_management. Generic: no screen-specific words.

// customerAdds bounds non-manager customer creation per user per hour, shared
// by the sale screen's quick-add and plugin forms.
var customerAdds quickAddLimiter

// Recent picks: the last few customers this user picked or created, for the
// picker's "Recent" list (no browsing of the base) and the customer card's
// read grant (a customer the user just picked, like the basket's own).
const (
	recentPicksPerUser = 5
	recentPicksUsers   = 500
	recentPicksTTL     = 24 * time.Hour
)

type recentPick struct {
	id string
	at time.Time
}

type recentPicks struct {
	mu sync.Mutex
	m  map[string][]recentPick
}

var customerRecents recentPicks

// add records that user picked id (newest first, bounded per user and in
// users; the oldest user's list is dropped when full).
func (p *recentPicks) add(user, id string, now time.Time) {
	if user == "" || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string][]recentPick{}
	}
	if _, ok := p.m[user]; !ok && len(p.m) >= recentPicksUsers {
		drop, oldest := "", now.Add(time.Hour)
		for u, l := range p.m {
			if len(l) == 0 || l[0].at.Before(oldest) {
				drop = u
				if len(l) == 0 {
					break
				}
				oldest = l[0].at
			}
		}
		delete(p.m, drop)
	}
	list := []recentPick{{id: id, at: now}}
	for _, x := range p.m[user] {
		if x.id != id && len(list) < recentPicksPerUser && now.Sub(x.at) < recentPicksTTL {
			list = append(list, x)
		}
	}
	p.m[user] = list
}

// list is user's recent picks still inside the TTL, newest first.
func (p *recentPicks) list(user string, now time.Time) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, x := range p.m[user] {
		if now.Sub(x.at) < recentPicksTTL {
			out = append(out, x.id)
		}
	}
	return out
}

// has reports whether user picked id inside the TTL.
func (p *recentPicks) has(user, id string, now time.Time) bool {
	for _, x := range p.list(user, now) {
		if x == id {
			return true
		}
	}
	return false
}

// pluginHoldsCustomersPick is a plain read (no audit row per draw): the plugin
// is installed and active and its customers:pick consent is granted.
func pluginHoldsCustomersPick(ctx context.Context, d *common.Deps, pluginID string) bool {
	repo := data.NewPluginRepo(d.Db)
	if _, active, err := repo.GetActivePluginVersion(ctx, pluginID); err != nil || !active {
		return false
	}
	granted, exists, err := repo.CheckPermission(ctx, pluginID, plugins.CustomersPickPermission)
	return err == nil && exists && granted
}

// customerCanAdd: the operator may add a customer on this till.
func customerCanAdd(d *common.Deps, r *http.Request) bool {
	return d.SyncPrimaryURL(r.Context()) == "" && (canPerform(d, r, customersAction) || cashierQuickAddOn(d, r))
}

// resolveCustomerFields fills each customer field of v for drawing: the chosen
// customer's name and phone tail (an id that names nobody is cleared), and the
// operator's rights (CanAdd, Manager).
func resolveCustomerFields(r *http.Request, d *common.Deps, v *pluginview.View) {
	var repo *data.POSRepo
	canAdd, manager, asked := false, false, false
	for ci := range v.Components {
		for fi := range v.Components[ci].Fields {
			f := &v.Components[ci].Fields[fi]
			if f.Kind != "customer" {
				continue
			}
			if !asked {
				repo = data.NewPOSRepo(d.Db)
				canAdd, manager, asked = customerCanAdd(d, r), canPerform(d, r, customersAction), true
			}
			f.CanAdd, f.Manager = canAdd, manager
			if f.Value == "" {
				continue
			}
			c, ok, err := repo.CustomerPickInfo(r.Context(), f.Value)
			if err != nil || !ok {
				f.Value = ""
				continue
			}
			f.CustomerName, f.CustomerTail = c.Name, c.PhoneTail
		}
	}
}

// errCustomerField is a refused customer field; its operator text is the key
// resolvePostedCustomers returned.
var errCustomerField = errors.New("customer field refused")

// resolvePostedCustomers checks every posted customer field before the plugin
// is asked and writes the verified id into sub.Values: a picked id must name a
// live customer (a forged or erased id is refused); a typed new customer is
// matched or created. The plugin must hold customers:pick. It returns "" when
// all is well, or the en.json key to show (nothing is forwarded).
func resolvePostedCustomers(r *http.Request, d *common.Deps, pluginID string, sub *pluginview.Submission) string {
	if len(sub.Customers) == 0 {
		return ""
	}
	if !pluginHoldsCustomersPick(r.Context(), d, pluginID) {
		return "customers.pickfield.not_allowed"
	}
	repo := data.NewPOSRepo(d.Db)
	actor := getSessionUserID(r)
	now := time.Now()
	for _, c := range sub.Customers {
		if c.New == nil {
			info, ok, err := repo.CustomerPickInfo(r.Context(), c.ID)
			if err != nil {
				return "common.error.server"
			}
			if !ok {
				return "customers.pickfield.gone"
			}
			sub.Values[c.Field] = info.ID
			customerRecents.add(actor, info.ID, now)
			continue
		}
		if d.SyncPrimaryURL(r.Context()) != "" {
			return "customers.error.replica_use_primary"
		}
		manager := canPerform(d, r, customersAction)
		if !manager && !cashierQuickAddOn(d, r) {
			return "customers.picker.forbidden"
		}
		in := data.CustomerInput{Name: c.New.Name, Phone: c.New.Phone, Email: c.New.Email, MarketingConsent: c.New.Consent}
		if _, err := in.Clean(); err != nil {
			var fe *data.CustomerFieldError
			if errors.As(err, &fe) {
				return "customers.form.error." + fe.Field
			}
			return "customers.pickfield.invalid"
		}
		if !manager && !customerAdds.allow(actor, now) {
			return "customers.picker.rate_limited"
		}
		res, err := repo.ResolveCustomer(r.Context(), in, data.CustomerSourceDesk, actor, manager)
		if err != nil {
			logging.L().Warnf("plugin %s: customer field: %v", pluginID, err)
			return "common.error.server"
		}
		if res.Status == data.ResolveNeedsReview {
			return "customers.pickfield.needs_review"
		}
		sub.Values[c.Field] = res.ID
		customerRecents.add(actor, res.ID, now)
	}
	return ""
}

// overlayCustomerSig signs a set_customer candidate for exactly (plugin,
// customer); the same per-process key as the basket picks.
func overlayCustomerSig(pluginID, customerID string) string {
	m := hmac.New(sha256.New, overlayPickKey)
	for _, part := range []string{"set_customer", pluginID, customerID} {
		m.Write([]byte(part))
		m.Write([]byte{0})
	}
	return hex.EncodeToString(m.Sum(nil))
}
