package tse

import "context"

// SigningProvider is the adapter seam of ADR-0229 Decision 1 / ADR-0226
// Decision 3: the hardware provider implements the per-shop provider
// interface on top of Device. It builds process type and process data, maps
// Kinds to the four answers and keeps no device state.
//
// DeviceProvider (provider_device.go) implements it over a Device. The sale
// path reaches it only through the signingdevice service behind the
// device_call host function, never directly (ADR-0229 Decision 1).
type SigningProvider interface {
	Start(ctx context.Context, sale SaleRef) (TransactionResult, error)
	Update(ctx context.Context, sale SaleRef) (TransactionResult, error)
	Finish(ctx context.Context, sale SaleRef) (TransactionResult, error)
	Cancel(ctx context.Context, sale SaleRef) error
	Status(ctx context.Context) (Health, error)
	SyncTime(ctx context.Context) error
	Capabilities() Capabilities
}

// SaleRef is what the provider needs from a sale; fields are filled by the
// provider adapter, not by the driver.
type SaleRef struct {
	ClientID    string
	TxNumber    uint64
	ProcessType string
	ProcessData []byte
	// AdditionalData is the optional TR-03153 additionalData of start/finish.
	AdditionalData []byte
}
