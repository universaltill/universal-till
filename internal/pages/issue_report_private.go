package pages

import (
	"context"
	"errors"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// maxReportCustomers caps the customers a report reads.
const maxReportCustomers = 50000

// reportPrivateValues reads the names and numbers of this shop that a bug
// report's log lines must not carry (ut-docs#8773). One failed read does not
// stop the others: the caller masks what was found.
func reportPrivateValues(ctx context.Context, d *common.Deps, text string) (issuereport.PrivateValues, error) {
	var pv issuereport.PrivateValues
	posRepo := data.NewPOSRepo(d.Db)

	users, usersErr := data.NewAuthRepo(d.Db).ListUsers(ctx)
	for _, u := range users {
		pv.People = append(pv.People, u.Username, u.DisplayName)
	}

	own, _, ownErr := d.Settings.Get(ctx, "till.name")
	pv.Tills = append(pv.Tills, own)
	pv.Devices = append(pv.Devices, enroll.CurrentStatus().DeviceID)
	tills, tillsErr := data.NewTillsRepo(d.Db).ListTills(ctx)
	for _, t := range tills {
		pv.Tills = append(pv.Tills, t.Name)
		pv.Devices = append(pv.Devices, t.DeviceID)
	}
	registers, registersErr := posRepo.ListRegistersForAdmin(ctx)
	for _, r := range registers {
		pv.Tills = append(pv.Tills, r.Name)
	}

	// Bounded, so that a shop with very many customers still saves its
	// report in time; customers past the limit are masked by shape only.
	customers, customersErr := posRepo.CustomerContacts(ctx, maxReportCustomers)
	for _, c := range customers {
		pv.Customers = append(pv.Customers, c.Name)
		pv.Phones = append(pv.Phones, c.Phone, c.PhoneE164)
		pv.Emails = append(pv.Emails, c.Email)
	}

	var vouchersErr error
	pv.Vouchers, vouchersErr = posRepo.VoucherIDsIn(ctx, text)
	return pv, errors.Join(usersErr, ownErr, tillsErr, registersErr, customersErr, vouchersErr)
}
