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

	// Card readers of one till. No address, key or pairing code is in any of
	// them; those are the plugin's own settings and sealed actions.

	// TypeFindCardReaders asks the payment provider for its readers, from one
	// till: {device_id, method_key?}. "applied" means started; the result is
	// in the card_reader_setup report.
	TypeFindCardReaders = "find_card_readers"
	// TypeAddCardReader adds a reader the provider lists: {device_id,
	// method_key, reader_ref}; or the shop's own unconnected terminal:
	// {device_id, external: true, name}.
	TypeAddCardReader = "add_card_reader"
	// TypeChangeCardReader: {device_id, reader_id, name?, position?,
	// kiosk_default?}; position counts from 0.
	TypeChangeCardReader = "change_card_reader"
	// TypeRemoveCardReader: {device_id, reader_id}.
	TypeRemoveCardReader = "remove_card_reader"

	// TypeSetShopCurrency changes the shop's currency before its first sale:
	// {currency}. TypeSetReportStorage: {mode: till | cloud | both}. Main till.
	TypeSetShopCurrency  = "set_shop_currency"
	TypeSetReportStorage = "set_report_storage"
)
