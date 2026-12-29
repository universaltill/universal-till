package pages

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// rawOtherReceipt is one signed receipt that is not a sale, as a signer hands
// it over (contract 1.27.0).
type rawOtherReceipt struct {
	Ref        string `json:"receipt_ref"`
	Kind       string `json:"kind"`
	ReceiptNo  string `json:"receipt_no"`
	QueueID    string `json:"queue_id"`
	SignedAt   string `json:"signed_at"`
	Signatures []struct {
		Format  uint64 `json:"format"`
		Type    uint64 `json:"type"`
		Caption string `json:"caption"`
		Data    string `json:"data"`
	} `json:"signatures"`
}

var otherReceiptKinds = []string{"start", "check", fiscalRecordDayClose, fiscalRecordCash}

// keepOtherReceipts stores what the signer handed over for the account that was
// asked. A failure is logged and changes nothing else: the receipt is signed.
func keepOtherReceipts(ctx context.Context, d *common.Deps, asked fiscal.CloudAccount, list []rawOtherReceipt) {
	repo := data.NewPOSRepo(d.Db)
	for _, r := range list {
		if r.Ref == "" || !slices.Contains(otherReceiptKinds, r.Kind) {
			logging.L().Warnf("fiscal signer: a receipt without a known kind or reference is not kept")
			continue
		}
		sigs, err := json.Marshal(r.Signatures)
		if err == nil && r.Signatures == nil {
			sigs = []byte("[]")
		}
		if err == nil {
			err = repo.KeepFiscalOtherReceipt(context.WithoutCancel(ctx), data.FiscalOtherReceipt{Ref: r.Ref, Kind: r.Kind,
				Provider: asked.Provider, Environment: asked.Environment, ReceiptNo: r.ReceiptNo, QueueID: r.QueueID, SignedAt: r.SignedAt, Signatures: string(sigs)})
		}
		if err != nil {
			logging.L().Errorf("fiscal signer: %v", err)
		}
	}
}
