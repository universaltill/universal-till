package tse

import (
	"context"
	"encoding/binary"
	"time"
)

// DeviceProvider implements SigningProvider over a Device. It keeps no sale
// state: the transaction number comes from the caller in SaleRef. The client
// id is the one this provider was built with, so a caller cannot sign as
// another client.
type DeviceProvider struct {
	dev      Device
	clientID string
	sync     *TimeSync // optional
}

// NewDeviceProvider builds the adapter. sync may be nil (then SyncTime is a
// no-op error and NoteSigned is skipped).
func NewDeviceProvider(dev Device, clientID string, sync *TimeSync) *DeviceProvider {
	return &DeviceProvider{dev: dev, clientID: clientID, sync: sync}
}

var _ SigningProvider = (*DeviceProvider)(nil)

// LogTimeOf decodes a card log time. The simulator and the vendor's TLV carry
// a 4-byte big-endian unix time; any other shape is unverified and reported
// as not decodable rather than guessed.
func LogTimeOf(b []byte) (time.Time, bool) {
	if len(b) != 4 {
		return time.Time{}, false
	}
	return time.Unix(int64(binary.BigEndian.Uint32(b)), 0).UTC(), true
}

func (p *DeviceProvider) note(r TransactionResult) {
	if p.sync == nil {
		return
	}
	if t, ok := LogTimeOf(r.LogTime); ok {
		p.sync.NoteSigned(t)
	}
}

func (p *DeviceProvider) Start(ctx context.Context, s SaleRef) (TransactionResult, error) {
	r, err := p.dev.StartTransaction(ctx, p.clientID, s.ProcessData, s.ProcessType, s.AdditionalData)
	if err == nil {
		p.note(r)
	}
	return r, err
}

func (p *DeviceProvider) Update(ctx context.Context, s SaleRef) (TransactionResult, error) {
	r, err := p.dev.UpdateTransaction(ctx, s.TxNumber, p.clientID, s.ProcessData, s.ProcessType)
	if err == nil {
		p.note(r)
	}
	return r, err
}

func (p *DeviceProvider) Finish(ctx context.Context, s SaleRef) (TransactionResult, error) {
	r, err := p.dev.FinishTransaction(ctx, s.TxNumber, p.clientID, s.ProcessData, s.ProcessType, s.AdditionalData)
	if err == nil {
		p.note(r)
	}
	return r, err
}

// Cancel closes the transaction with the caller's cancel data.
func (p *DeviceProvider) Cancel(ctx context.Context, s SaleRef) error {
	_, err := p.Finish(ctx, s)
	return err
}

func (p *DeviceProvider) Status(ctx context.Context) (Health, error) { return p.dev.Health(ctx) }

func (p *DeviceProvider) SyncTime(ctx context.Context) error {
	if p.sync == nil {
		return &Error{Kind: KindNotSupported, Op: "SyncTime", RemainingTries: -1}
	}
	return p.sync.SyncNow(ctx)
}

func (p *DeviceProvider) Capabilities() Capabilities { return p.dev.Capabilities() }
