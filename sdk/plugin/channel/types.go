package channel

import "encoding/json"

// The wire types of the sales-channel contract v1. Money is an integer in
// minor units plus an ISO currency, tax is basis points, time is RFC 3339
// UTC. Every record carries external_id and external_version; cloud_id is
// ours, stored on the channel record where the channel allows it.

// Identity is what every exchanged record carries (contract section 2).
type Identity struct {
	ExternalID      string `json:"external_id"`
	ExternalVersion string `json:"external_version,omitempty"`
	CloudID         string `json:"cloud_id,omitempty"`
}

// Listing is a product with its variants (record kind "listing").
type Listing struct {
	Identity
	Title        string   `json:"title"`
	Description  string   `json:"description,omitempty"`
	Status       string   `json:"status,omitempty"` // active | draft | archived
	CategoryPath []string `json:"category_path,omitempty"`
	// ut-docs#7848 (ADR-0244), additive: where CategoryPath came from
	// (metafield | standard | product_type | collection), the channel's other
	// categories, the path the pre-0.11 rule would give (only when it differs),
	// and stateless notes (code "not_in_collection").
	CategorySource string    `json:"category_source,omitempty"`
	AlsoIn         []string  `json:"also_in,omitempty"`
	CategoryLegacy []string  `json:"category_legacy,omitempty"`
	CategoryNotes  []string  `json:"category_notes,omitempty"`
	Variants       []Variant `json:"variants,omitempty"`
	Images         []Image   `json:"images,omitempty"`
	// Kind is "product" (or empty) or "gift_card" (ut-docs#7099, ADR-0220).
	Kind string `json:"kind,omitempty"`
	// VariantImageIndex is the 0-based index into Images of the variant's own
	// image of a single-variant listing (ut-docs#7101); nil = none.
	VariantImageIndex *int `json:"variant_image_index,omitempty"`
	// Collections are the titles of EVERY collection the product is in on
	// the channel, in the channel's order (ut-docs#7870, ADR-0246; contract
	// section 2). CategoryPath stays the one primary category; the cloud
	// turns the other collections into item tags. At most 50 titles of at
	// most 100 runes each; the cloud drops what is over and never refuses
	// the listing for it. Optional: an adapter that does not send it, and a
	// cloud that does not know it, behave as before.
	Collections []string `json:"collections,omitempty"`
}

// Variant is one sellable variant of a Listing.
type Variant struct {
	ExternalID     string            `json:"external_id"`
	CloudID        string            `json:"cloud_id,omitempty"`
	SKU            string            `json:"sku,omitempty"`
	Barcodes       []string          `json:"barcodes,omitempty"`
	Options        map[string]string `json:"options,omitempty"`
	PriceMinor     int64             `json:"price_minor"`
	Currency       string            `json:"currency"`
	CompareAtMinor int64             `json:"compare_at_minor,omitempty"`
	TaxIncluded    bool              `json:"tax_included,omitempty"`
	// Taxable is whether the channel taxes the variant (ut-docs#7099). nil =
	// true (an older adapter). TaxIncluded is the shop's price basis, not this.
	Taxable *bool `json:"taxable,omitempty"`
	Tracked bool  `json:"tracked,omitempty"`
}

// Image is a product image reference.
type Image struct {
	ExternalID string `json:"external_id"`
	URL        string `json:"url"`
	Position   int    `json:"position,omitempty"`
	Alt        string `json:"alt,omitempty"`
}

// Category (record kind "category").
type Category struct {
	Identity
	Name string   `json:"name"`
	Path []string `json:"path,omitempty"`
}

// StockObserved reports the quantity the channel holds (record kind
// "stock_observed"). The channel's number is an observation; UT decides.
type StockObserved struct {
	Identity
	Variant   string `json:"variant"`
	Location  string `json:"location,omitempty"`
	Available int64  `json:"available"`
}

// Order (record kinds "order", "order_update" and "refund"; contract
// sections 2 and 9.1). It carries no customer name, address, email or phone:
// those are fetched live through AskContact and never stored. Money is
// integer minor units and tax is basis points. Every field except
// CloudID, PaymentState and Customer is required by the cloud intake, so
// none of them uses omitempty: a zero amount, a 0 tax_bp or a false
// tax_included must be on the wire, or the record is rejected
// (invalid_order, bad_amount, bad_tax_rate, ...). Identity is
// shared with the other kinds, so its ExternalVersion keeps omitempty here;
// an order must still set it (the cloud rejects a missing external_version).
type Order struct {
	Identity
	OrderNumber         string       `json:"order_number"`
	PlacedAt            string       `json:"placed_at"`
	Currency            string       `json:"currency"`
	Status              string       `json:"status"` // as the channel reports it; the cloud owns the canonical status
	PaymentState        string       `json:"payment_state,omitempty"`
	Lines               []OrderLine  `json:"lines"`
	ShippingMinor       int64        `json:"shipping_minor"`
	ShippingTaxBP       int64        `json:"shipping_tax_bp"`
	ShippingTaxIncluded bool         `json:"shipping_tax_included"`
	OrderDiscountMinor  int64        `json:"order_discount_minor"`
	TaxAddedMinor       int64        `json:"tax_added_minor"`
	RefundTotalMinor    int64        `json:"refund_total_minor"`
	TotalMinor          int64        `json:"total_minor"`
	Customer            *CustomerRef `json:"customer,omitempty"`
}

// OrderLine is one line of an Order. Name is the product title (the one
// `name` the personal-data gate lets through, section 9.3): keep it at most
// 250 bytes. DiscountLineMinor is the discount on the whole line, not per
// unit. Qty is the quantity ordered and is never lowered by a refund;
// RefundedQuantity and RestockedQuantity are cumulative, and
// RestockedQuantity never exceeds RefundedQuantity, which never exceeds Qty.
type OrderLine struct {
	ExternalID        string `json:"external_id"`
	VariantExternalID string `json:"variant_external_id,omitempty"`
	SKU               string `json:"sku"` // "" when the line is not linked to a SKU
	Name              string `json:"name"`
	Qty               int64  `json:"qty"`
	UnitPriceMinor    int64  `json:"unit_price_minor"`
	TaxBP             int64  `json:"tax_bp"`
	TaxIncluded       bool   `json:"tax_included"`
	DiscountLineMinor int64  `json:"discount_line_minor"`
	RefundedQuantity  int64  `json:"refunded_quantity"`
	RestockedQuantity int64  `json:"restocked_quantity"`
}

// CustomerRef is the only customer data an order carries.
type CustomerRef struct {
	ExternalID string `json:"external_id"`
	Country    string `json:"country,omitempty"`
}

// OrderUpdate (record kind "order_update") is the same full-order shape as
// Order, not a delta (contract 9.1): the kind only says why the plugin sends
// it. Send the whole current order.
type OrderUpdate = Order

// Refund (record kind "refund") is likewise the whole current order with the
// refund fields (RefundTotalMinor, each line's RefundedQuantity and
// RestockedQuantity) filled in (contract 9.1).
type Refund = Order

// Customer (record kind "customer"), only when customer sync is on.
type Customer struct {
	Identity
	Country string `json:"country,omitempty"`
}

// SubmitResult is the host's answer for one record of a Submit batch.
type SubmitResult struct {
	ExternalID string `json:"external_id"`
	Status     string `json:"status"` // ResultAccepted | ResultUnchanged | ResultRejected
	Reason     string `json:"reason,omitempty"`
}

// OutboxOp is one pending outbound operation. ID is its idempotency key:
// the guest passes it back to the channel and to OutboxAck.
type OutboxOp struct {
	ID              string          `json:"id"`
	Kind            string          `json:"kind"`
	ExternalID      string          `json:"external_id,omitempty"`
	ExternalVersion string          `json:"external_version,omitempty"`
	CloudID         string          `json:"cloud_id,omitempty"`
	Expect          *int64          `json:"expect,omitempty"` // stock.set: last known channel value
	Payload         json.RawMessage `json:"payload,omitempty"`
}

// Ack acknowledges one OutboxOp. An Error with Retryable false dead-letters
// the operation.
type Ack struct {
	ExternalID      string `json:"external_id,omitempty"`
	ExternalVersion string `json:"external_version,omitempty"`
	// RefundedAmountMinor is, on the success of a `refund.create`, the refund
	// money (integer minor units) the channel moved for it, read back from the
	// channel (sales-channel-v1 §8.5, ut-docs#4904). The cloud counts it
	// instead of the operation's whole max_amount_minor when it works out the
	// next refund's ceiling. Optional, and never together with Error. Send it
	// only to a host that lists it: an older host refuses an ack object with
	// an unknown field (-4).
	RefundedAmountMinor *int64    `json:"refunded_amount_minor,omitempty"`
	// Linked is, on the success of a `listing.upsert` that created (no
	// external_id was given), whether the channel already had the product and
	// the adapter only linked it (true) or made it (false) (sales-channel-v1
	// §8.7, ut-docs#7757). A linked product is the shop's own: the cloud
	// manages no status for it, and while the shop starts from the channel's
	// stock it is held until its starting count is in. Absent = an older
	// adapter that does not say; the cloud then takes it as possibly linked.
	// Never with Error. Send it only to a host that lists it: an older host
	// refuses an ack object with an unknown field (-4).
	Linked *bool `json:"linked,omitempty"`
	Error               *AckError `json:"error,omitempty"`
}

// AckError is a failed operation.
type AckError struct {
	Code      string `json:"code"`
	Retryable bool   `json:"retryable"`
	// RetryAfterS is the channel's Retry-After in seconds for a rate_limited
	// answer (sales-channel-v1 section 14.8, ut-docs#6988): the host does not
	// offer the operation again before it. Optional, 0..MaxAckRetryAfterS.
	// Send it only to a host that lists it: an older host refuses an ack
	// object with an unknown field (-4).
	RetryAfterS int `json:"retry_after_s,omitempty"`
}

// MaxAckRetryAfterS bounds AckError.RetryAfterS (an hour), as the cloud host
// does.
const MaxAckRetryAfterS = 3600

// HTTPRequest is a request the host sends on the guest's behalf. URL must be
// https on the connection's own account host; a guest is never told its
// account, so it writes https://{account}/path (that exact prefix, followed by
// "/", "?", "#" or nothing) and the host fills in the verified account before
// its egress rules run. The host adds the credential header, so a guest never
// sets (and cannot read) it. CostHint is optional
// (for example a GraphQL query cost) and only feeds pacing. Throttle is
// optional too: the channel's cost bucket as the guest last observed it, so
// the host can space requests to what the channel will actually allow.
type HTTPRequest struct {
	Method   string            `json:"method,omitempty"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers,omitempty"`
	Body     []byte            `json:"-"`
	CostHint int               `json:"cost_hint,omitempty"`
	Throttle *Throttle         `json:"throttle,omitempty"`
}

// Throttle is a channel's cost bucket as the guest last observed it, for
// example Shopify's extensions.cost.throttleStatus (currentlyAvailable,
// maximumAvailable, restoreRate; round its floats to whole points). Report
// it once, on the next HTTPRequest after the response it was read from, and
// never replay it: each report resets the host's estimate as of now. The
// host spends CostHint against it and waits for the refill instead of
// sending into a THROTTLED answer. The host clamps every value, and ignores a
// report whose Maximum or RestoreRate is not positive. Absent means no report.
type Throttle struct {
	Available   int `json:"available"`    // points available now
	Maximum     int `json:"maximum"`      // size of the bucket
	RestoreRate int `json:"restore_rate"` // points restored per second
}

// HTTPResponse is the proxied answer. The body is capped by the host.
type HTTPResponse struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

// ConnectTestResult answers AskConnectTest (read-only).
type ConnectTestResult struct {
	AccountName string   `json:"account_name"`
	Scopes      []string `json:"scopes,omitempty"`
	Locations   []string `json:"locations,omitempty"`
	Products    int64    `json:"products"`
	Orders      int64    `json:"orders"`
	// LocationList is the channel's own locations as the shop maps them
	// (contract sales-channel-v1 section 4.1, ut-docs#5008). Optional: an
	// adapter that sends none cannot list its locations and the merchant
	// types a location id instead. Locations stays the names-only list.
	LocationList []Location `json:"location_list,omitempty"`
}

// Location is one entry of ConnectTestResult.LocationList. ID is the
// channel's location id, the value an op's payload.location carries; Name is
// for display (the host cuts it to 120 bytes). Active absent counts as true
// on the host side, so adapters should always set it.
type Location struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

// OAuthCallbackInput is the AskOAuthCallback payload: parameters the host
// already verified. It never carries the client secret or a code.
type OAuthCallbackInput struct {
	Params map[string]string `json:"params"`
}

// OAuthCallbackResult is what the guest returns: the account and the
// granted scopes. The host checks the account against the manifest's pattern
// and suffix again.
type OAuthCallbackResult struct {
	Account string   `json:"account"`
	Scopes  []string `json:"scopes,omitempty"`
}

// WebhookInput is the AskWebhook payload: headers and the raw body of a
// webhook the HOST has already verified.
type WebhookInput struct {
	Headers map[string]string `json:"headers"`
	Body    []byte            `json:"body"`
}

// WebhookResult is what the guest returns. Event is one of the Event*
// constants. The host takes the tenant from its own verification, never from
// this output. OrderIDs is for EventCustomerRedact only: the external order
// ids the channel says belong to the erased customer, so the host can flag
// orders that carry no customer id (ut-docs#4929).
type WebhookResult struct {
	Account     string   `json:"account"`
	DedupeID    string   `json:"dedupe_id"`
	Event       string   `json:"event"`
	ResourceIDs []string `json:"resource_ids,omitempty"`
	OrderIDs    []string `json:"order_ids,omitempty"`
	// OrderIDsTruncated is for EventCustomerRedact only: the channel named
	// more than the host's 10,000 order ids; OrderIDs holds the first 10,000
	// distinct ones (ut-docs#5002).
	OrderIDsTruncated bool `json:"order_ids_truncated,omitempty"`

	// Delivery fields (ADR-0215 amendment, ut-docs#6988); all additive and
	// used only with EventOrderMapped. Order is the platform's order mapped to
	// the contract Order (the host re-validates it; the tenant stays
	// host-derived). Refused is the alternative: the order was refused at
	// intake (never both). StoreRef is the platform's location id, REQUIRED
	// and non-empty on EventOrderMapped: the host compares it with the pinned
	// value and a mismatch is the identical 401. NeverAutoAccept marks an
	// order that must wait for a person (a note is present).
	// ExternalOrderID names the order for a refusal record.
	Order           json.RawMessage `json:"order,omitempty"`
	StoreRef        string          `json:"store_ref,omitempty"`
	NeverAutoAccept bool            `json:"never_auto_accept,omitempty"`
	Refused         *Refusal        `json:"refused,omitempty"`
	ExternalOrderID string          `json:"external_order_id,omitempty"`
	// OccurredAt (optional, any event): the event's own RFC 3339 UTC time, so
	// the host can drop an event older than its dedupe window (a captured
	// request replayed later; ADR-0215 Decision 5). Additive, ut-docs#6988.
	OccurredAt string `json:"occurred_at,omitempty"`
}

// WebhookRegisterInput is the AskWebhookRegister payload. CallbackURL is the
// host's public hook address for this connection (it contains the
// connection's opaque ref: an adapter never logs it). Topics are the
// channel's own topic names from the manifest; Mode is WebhookModeEnsure or
// WebhookModeRemove.
type WebhookRegisterInput struct {
	CallbackURL string   `json:"callback_url"`
	Topics      []string `json:"topics"`
	Mode        string   `json:"mode"`
}

// WebhookRegisterResult answers AskWebhookRegister: one TopicState per asked
// topic. A failure is a stable Code, never the channel's own error text.
type WebhookRegisterResult struct {
	Topics map[string]TopicState `json:"topics"`
}

// TopicState is the outcome for one topic: State is a Topic* constant; Code is
// set for TopicFailed and TopicUnsupported (scope_missing, topic_not_allowed,
// throttled, shopify_error style stable codes).
type TopicState struct {
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
}

// ContactInput / ContactResult: AskContact returns an order's customer
// contact details for display only; the host never stores or logs them.
type ContactInput struct {
	OrderExternalID string `json:"order_external_id"`
}

// ContactResult is shown to the person who opened the order.
type ContactResult struct {
	Name    string `json:"name,omitempty"`
	Email   string `json:"email,omitempty"`
	Phone   string `json:"phone,omitempty"`
	Address string `json:"address,omitempty"`
}

// FetchInput names the resources AskFetch re-fetches.
type FetchInput struct {
	Event       string   `json:"event,omitempty"`
	ResourceIDs []string `json:"resource_ids"`
}
