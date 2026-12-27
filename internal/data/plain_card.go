package data

// The plain Card button beside a connected card terminal (ut-docs#8985).
const (
	// PlainCardButtonKey is the shop-wide switch that keeps the plain Card
	// button on a till with a connected card terminal. Unset = hidden there.
	PlainCardButtonKey = "payments.plain_card_button"

	// PaymentMethodCard is the built-in card tender: it only records a payment,
	// no terminal is asked.
	PaymentMethodCard = "card"

	// PaymentReferenceByHand marks a card payment a manager entered by hand
	// because the connected terminal could not be asked. An internal mark: the
	// journal translates it, the receipt leaves it out.
	PaymentReferenceByHand = "entered_by_hand"

	// AuditCardByHand is that payment's audit row (entity sale, id = receipt number).
	AuditCardByHand = "card_by_hand"
)
