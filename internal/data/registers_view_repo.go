package data

import (
	"context"
	"fmt"
)

// RegisterViewRow is one row of shop.registers.v1 (ut-docs#7467): a till
// register and the stock location it belongs to. Text is "" when unset.
// Nothing here is a device credential, a fiscal setting or a sale.
type RegisterViewRow struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Active          bool   `json:"active"`
	LocationID      string `json:"location_id"`
	LocationName    string `json:"location_name"`
	AddressStreet   string `json:"address_street"`
	AddressPostcode string `json:"address_postcode"`
	AddressCity     string `json:"address_city"`
}

// ListRegisterViewRows returns every register (active or not), by name,
// case-insensitive, with its location's name and address.
func (r *POSRepo) ListRegisterViewRows(ctx context.Context) ([]RegisterViewRow, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT g.id, g.name, g.is_active, COALESCE(l.id, ''), COALESCE(l.name, ''),
		       COALESCE(l.address_street, ''), COALESCE(l.address_postcode, ''), COALESCE(l.address_city, '')
		FROM registers g
		LEFT JOIN stock_locations l ON l.id = g.location_id
		ORDER BY g.name COLLATE NOCASE, g.id`)
	if err != nil {
		return nil, fmt.Errorf("list register view rows: %w", err)
	}
	defer rows.Close()
	out := []RegisterViewRow{}
	for rows.Next() {
		var v RegisterViewRow
		var active int
		if err := rows.Scan(&v.ID, &v.Name, &active, &v.LocationID, &v.LocationName,
			&v.AddressStreet, &v.AddressPostcode, &v.AddressCity); err != nil {
			return nil, fmt.Errorf("scan register view row: %w", err)
		}
		v.Active = active != 0
		v.Name = stripRetireMangle(v.ID, v.Name)
		v.LocationName = stripRetireMangle(v.LocationID, v.LocationName)
		out = append(out, v)
	}
	return out, rows.Err()
}
