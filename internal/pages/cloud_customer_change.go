package pages

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// save_customer / erase_customer from my. (ADR-0276, ADR-0255 s5): the main
// till applies a change request through the same repo calls as its own
// Add / Edit / Erase customer pages (validation, duplicate rules, audit
// under the "system" actor like every cloud directive), and the next
// customers upload carries the new rev back. The result reports ids and the
// new rev, never a customer value, and nothing about the person reaches a
// log.

const maxCustomerChangePlaintext = 16 * 1024

// customerChange is the sealed plaintext of a save_customer.
type customerChange struct {
	Name             string `json:"name"`
	Phone            string `json:"phone"`
	Email            string `json:"email"`
	MarketingConsent bool   `json:"marketing_consent"`
	// BaseRev is the rev my. showed when the owner opened the form (nil =
	// not stated). A different current rev means the till changed the
	// customer meanwhile: the request fails and my. shows the till's copy.
	BaseRev *int `json:"base_rev"`
	// Address is the optional first address of a NEW customer (kind
	// "address"); ignored by an edit, addresses are edited on the till.
	Address *struct {
		Company  string `json:"company"`
		Line1    string `json:"line1"`
		Line2    string `json:"line2"`
		Line3    string `json:"line3"`
		Line4    string `json:"line4"`
		Postcode string `json:"postcode"`
		City     string `json:"city"`
		Region   string `json:"region"`
		Country  string `json:"country"`
	} `json:"address"`
}

var (
	errCustomerChangeBad     = errors.New("The customer change could not be read.")
	errCustomerChangeKeyGone = errors.New("This change was sealed to a till key that no longer exists. Save the customer again.")
	errCustomerChangeStale   = errors.New("The customer was changed on the till since it was opened here. Reload and edit again.")
	errCustomerGone          = errors.New("This customer no longer exists on the till.")
)

func cloudSaveCustomer(ctx context.Context, d *common.Deps, keys *directivekey.Store, dir cloudsync.SaveCustomerDirective) (cloudsync.CustomerChangeResult, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return cloudsync.CustomerChangeResult{}, err
	}
	if len(dir.Sealed) > 2*maxCustomerChangePlaintext {
		return cloudsync.CustomerChangeResult{}, errCustomerChangeBad
	}
	store := enroll.Effective(d.Cfg).Marketplace.StoreID
	pt, err := keys.OpenSealed(dir.Sealed, directivekey.CustomersInfo,
		directivekey.CustomersAAD(store, dir.DirectiveID, "save_customer", dir.RequestID, 0))
	if err != nil {
		if errors.Is(err, directivekey.ErrMalformed) {
			return cloudsync.CustomerChangeResult{}, errCustomerChangeBad
		}
		return cloudsync.CustomerChangeResult{}, errCustomerChangeKeyGone
	}
	defer func() {
		for i := range pt {
			pt[i] = 0
		}
	}()
	var ch customerChange
	if len(pt) > maxCustomerChangePlaintext || json.Unmarshal(pt, &ch) != nil {
		return cloudsync.CustomerChangeResult{}, errCustomerChangeBad // the decoder's error could quote input
	}
	in := data.CustomerInput{Name: ch.Name, Phone: ch.Phone, Email: ch.Email, MarketingConsent: ch.MarketingConsent}
	repo := data.NewPOSRepo(d.Db)
	id := dir.CustomerID
	if id == "" {
		if a := ch.Address; a != nil && a.Line1 != "" {
			in.Address = &data.AddressInput{Kind: data.AddressKindAddress, Addr: data.CustomerAddress{
				Company: a.Company, Line1: a.Line1, Line2: a.Line2, Line3: a.Line3, Line4: a.Line4,
				Postcode: a.Postcode, City: a.City, Region: a.Region, Country: a.Country}}
		}
		id, err = repo.CreateCustomerForRequest(ctx, in, "system", data.CustomerSourceManual, dir.RequestID)
		if err != nil {
			return cloudsync.CustomerChangeResult{}, customerChangeErr(err)
		}
	} else {
		rev, upd, found, err := repo.CustomerCloudVersion(ctx, id)
		if err != nil {
			return cloudsync.CustomerChangeResult{}, err
		}
		if !found {
			return cloudsync.CustomerChangeResult{}, errCustomerGone
		}
		if ch.BaseRev != nil && *ch.BaseRev != rev {
			return cloudsync.CustomerChangeResult{}, errCustomerChangeStale
		}
		if err := repo.UpdateCustomer(ctx, id, in, upd, "system"); err != nil {
			return cloudsync.CustomerChangeResult{}, customerChangeErr(err)
		}
	}
	rev, _, _, err := repo.CustomerCloudVersion(ctx, id)
	if err != nil {
		return cloudsync.CustomerChangeResult{}, err
	}
	return cloudsync.CustomerChangeResult{Message: "customer saved", Data: map[string]any{"customer_id": id, "rev": rev}}, nil
}

func cloudEraseCustomer(ctx context.Context, d *common.Deps, dir cloudsync.EraseCustomerDirective) (cloudsync.CustomerChangeResult, error) {
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return cloudsync.CustomerChangeResult{}, err
	}
	ok, err := data.NewPOSRepo(d.Db).EraseCustomer(ctx, dir.CustomerID, "system", "")
	if err != nil {
		return cloudsync.CustomerChangeResult{}, err
	}
	if !ok {
		// Already gone: erasing twice is the same as once (the tombstone is
		// sent by the upload either way).
		return cloudsync.CustomerChangeResult{Message: "customer already erased", Data: map[string]any{"customer_id": dir.CustomerID}}, nil
	}
	return cloudsync.CustomerChangeResult{Message: "customer erased", Data: map[string]any{"customer_id": dir.CustomerID}}, nil
}

// customerChangeErr turns a validation failure into a result line naming the
// field only (a customer value never rides a result).
func customerChangeErr(err error) error {
	var fe *data.CustomerFieldError
	if errors.As(err, &fe) {
		return errors.New("The customer's " + fe.Field + " is not valid.")
	}
	var ae *data.AddressFieldError
	if errors.As(err, &ae) {
		return errors.New("The customer's address is not valid.")
	}
	if errors.Is(err, data.ErrCustomerChanged) {
		return errCustomerChangeStale
	}
	return err
}
