package data

// The plain Card button beside a connected card terminal (ut-docs#8985).
const (
	// PlainCardButtonKey is the shop-wide switch for the plain Card button on a
	// till with a connected card terminal, where it is called "Card (other
	// device)". Unset = shown there; only "0" hides it.
	PlainCardButtonKey = "payments.plain_card_button"

	// PaymentMethodCard is the built-in card tender: it only records a payment,
	// no terminal is asked.
	PaymentMethodCard = "card"

	// AuditCardByHand is the audit row of a sale whose one card payment a manager
	// entered by hand (entity sale, id = receipt number), written in the sale's
	// transaction. It is the only mark: no text a request can carry sets it.
	AuditCardByHand = "card_by_hand"
)
