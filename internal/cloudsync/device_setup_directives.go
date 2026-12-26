package cloudsync

// Printer set-up and item routing from my. (ut-docs#8963). They run through
// Hooks.ShopSetup like the other shop setup types. A printer belongs to one
// till, a station's printer address too (a till-local column), so those types
// name their till; item routing is shared data and is the main till's.
const (
	// TypeSetPrinter changes the receipt printer and the default kitchen
	// printer of one till: {device_id, mode?, address?, device?, charset?,
	// drawer_pin?, kitchen_address?}. An absent field is left alone.
	TypeSetPrinter = "set_printer"
	// TypeFindPrinters starts a printer search on one till's network:
	// {device_id}. "applied" means started; the result is in the
	// printer_setup report.
	TypeFindPrinters = "find_printers"
	// TypeSetStationPrinter sets the printer one till uses for a kitchen
	// station: {device_id, station_id, address}.
	TypeSetStationPrinter = "set_station_printer"
	// TypeSetItemStations sends one item to its own kitchen stations instead
	// of its category's: {item_id, station_ids (JSON array in a string)}; an
	// empty array goes back to the category's.
	TypeSetItemStations = "set_item_stations"
)
