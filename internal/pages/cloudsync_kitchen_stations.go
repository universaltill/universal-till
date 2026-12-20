package pages

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// --- kitchen stations from my. (ADR-0255 Proposed, class 3b) ---
//
// cloudSaveKitchenStation and cloudSetKitchenStationEnabled are the
// save_kitchen_station / set_kitchen_station_enabled hooks: my.'s kitchen
// stations node, through the same POSRepo calls the /kitchen-stations page
// makes, audited under the "system" actor (entity "kitchen_station", the
// page's own action names). kitchen_stations is primary-wins synced, so
// every real write is gated by requirePrimaryDirective; Tick also only
// applies these types on the main till.
//
// What travels and what does not: the name and the destination type
// (printer, display, both) come from my.; the printer address is the shop's
// LAN topology and stays on this till (a till-local column, never in the
// directive or the report). The /kitchen-stations page documents why that
// matters: an ENABLED printing station with no address silently swallows
// every ticket routed to it. So a station that prints is created DISABLED
// and refuses to be turned on (or switched to print while on) until the
// printer has been chosen on this till.
//
// Stations are only ever soft-disabled, never deleted, so routing rows
// never orphan: a disabled station stops receiving tickets and its lines
// fall back to the default kitchen printer (ResolveKitchenStations).
//
// Directives are at-least-once, so both hooks are idempotent: a create
// whose name an enabled station of the same destination already has, an
// edit that changes nothing and a station already in the asked-for state
// apply with no write and no audit row. Refusals are English, from
// kitchenstations.error.* keys, like every directive result.

func kitchenStationRefusal(key string) error {
	return errors.New(httpx.T("en", key))
}

func findKitchenStation(stations []data.KitchenStation, id string) (data.KitchenStation, bool) {
	for _, s := range stations {
		if s.ID == id {
			return s, true
		}
	}
	return data.KitchenStation{}, false
}

// kitchenStationNamed returns the station — any state — whose name is name
// (case-insensitive), other than selfID ("" for a create).
func kitchenStationNamed(stations []data.KitchenStation, selfID, name string) (data.KitchenStation, bool) {
	for _, s := range stations {
		if s.ID != selfID && strings.EqualFold(strings.TrimSpace(s.Name), name) {
			return s, true
		}
	}
	return data.KitchenStation{}, false
}

func cloudSaveKitchenStation(ctx context.Context, d *common.Deps, id, name, destinationType string) (string, error) {
	id, destinationType = strings.TrimSpace(id), strings.TrimSpace(destinationType)
	name = strings.TrimSpace(name)
	if name == "" {
		return "", kitchenStationRefusal("kitchenstations.error.required")
	}
	clean, err := data.CheckSingleLineName(name)
	if err != nil {
		return "", kitchenStationRefusal("kitchenstations.error.name_invalid")
	}
	name = clean
	if !data.ValidKitchenDestinationType(destinationType) {
		return "", kitchenStationRefusal("kitchenstations.error.destination_invalid")
	}
	repo := data.NewPOSRepo(d.Db)
	stations, err := repo.ListKitchenStations(ctx)
	if err != nil {
		return "", err
	}
	prints := data.KitchenStation{DestinationType: destinationType}.PrintsTickets()

	if id == "" {
		if other, taken := kitchenStationNamed(stations, "", name); taken {
			if other.Enabled && other.DestinationType == destinationType {
				return "kitchen station " + other.Name + " already exists", nil
			}
			return "", kitchenStationRefusal("kitchenstations.error.name_taken")
		}
		if err := requirePrimaryDirective(ctx, d); err != nil {
			return "", err
		}
		newID, err := repo.CreateKitchenStation(ctx, name, destinationType, "")
		if err != nil {
			return "", err
		}
		msg := "created kitchen station " + name
		if prints {
			// No printer address yet: never leave it enabled (see above).
			if err := repo.SetKitchenStationEnabled(ctx, newID, false); err != nil {
				return "", err
			}
			msg += " (turned off: choose the printer on this till, then turn it on)"
		}
		auditCloudDirective(ctx, d, "kitchen_station", newID, "kitchen_station_create", nil)
		return msg, nil
	}

	st, ok := findKitchenStation(stations, id)
	if !ok {
		return "", fmt.Errorf("kitchen station %s not found", id)
	}
	if _, taken := kitchenStationNamed(stations, id, name); taken {
		return "", kitchenStationRefusal("kitchenstations.error.name_taken")
	}
	if st.Name == name && st.DestinationType == destinationType {
		return "kitchen station " + name + " unchanged", nil
	}
	if prints && st.Enabled && strings.TrimSpace(st.PrinterAddress) == "" {
		return "", kitchenStationRefusal("kitchenstations.error.printer_first")
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	// The printer address stays exactly as this till has it.
	if err := repo.UpdateKitchenStation(ctx, id, name, destinationType, st.PrinterAddress); err != nil {
		return "", err
	}
	auditCloudDirective(ctx, d, "kitchen_station", id, "kitchen_station_update", nil)
	return "updated kitchen station " + name, nil
}

func cloudSetKitchenStationEnabled(ctx context.Context, d *common.Deps, id string, enabled bool) (string, error) {
	id = strings.TrimSpace(id)
	repo := data.NewPOSRepo(d.Db)
	stations, err := repo.ListKitchenStations(ctx)
	if err != nil {
		return "", err
	}
	st, ok := findKitchenStation(stations, id)
	if !ok {
		return "", fmt.Errorf("kitchen station %s not found", id)
	}
	if st.Enabled == enabled {
		if enabled {
			return "kitchen station " + st.Name + " already on", nil
		}
		return "kitchen station " + st.Name + " already off", nil
	}
	if enabled && st.PrintsTickets() && strings.TrimSpace(st.PrinterAddress) == "" {
		return "", kitchenStationRefusal("kitchenstations.error.printer_first")
	}
	if err := requirePrimaryDirective(ctx, d); err != nil {
		return "", err
	}
	if err := repo.SetKitchenStationEnabled(ctx, id, enabled); err != nil {
		return "", err
	}
	if enabled {
		auditCloudDirective(ctx, d, "kitchen_station", id, "kitchen_station_activate", nil)
		return "turned on kitchen station " + st.Name, nil
	}
	auditCloudDirective(ctx, d, "kitchen_station", id, "kitchen_station_deactivate", nil)
	return "turned off kitchen station " + st.Name, nil
}
