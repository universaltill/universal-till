package fiscal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The proof a cloud signing account must give before a shop may take real
// sales with it (ADR-0226 Decision 4, ut-docs#8922): the provider accepted the
// start receipt AND an ordinary sale came back signed. A connection test, a
// zero receipt or a hand-set "configured" mark is not a proof.

// SigningProviderProofKey is the non-secret till setting holding the proof:
// "fiscal.signing_provider_proof.<cc>". Written only by the till itself (the
// connection test and the tender path), refused in every settings editor.
func SigningProviderProofKey(country string) string {
	return "fiscal.signing_provider_proof." + strings.ToLower(strings.TrimSpace(country))
}

// ProviderProof is the stored record. It names one account in one environment;
// it holds neither the account id nor the token.
type ProviderProof struct {
	Provider    string `json:"provider"`
	Environment string `json:"environment"`
	// AccountRef is AccountRef(account id), so a changed account never
	// inherits the proof of the one before it.
	AccountRef string `json:"account_ref"`
	// StartReceiptAt: a connection test passed and the provider's queue was in
	// service, which needs an accepted start receipt.
	StartReceiptAt string `json:"start_receipt_at,omitempty"`
	// SelfTestAt / SelfTestSale: the first sale signed with complete evidence
	// after StartReceiptAt.
	SelfTestAt   string `json:"self_test_at,omitempty"`
	SelfTestSale string `json:"self_test_sale,omitempty"`
}

// AccountRef is a short one-way reference to an account id.
func AccountRef(accountID string) string {
	id := strings.ToLower(strings.TrimSpace(accountID))
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("signing-account:" + id))
	return hex.EncodeToString(sum[:8])
}

// ProofFor starts an empty proof for a stored account.
func ProofFor(a CloudAccount) ProviderProof {
	return ProviderProof{Provider: a.Provider, Environment: a.Environment, AccountRef: AccountRef(a.AccountID)}
}

// SameAccount reports whether p is about account a in a's environment.
func (p ProviderProof) SameAccount(a CloudAccount) bool {
	return p.AccountRef != "" && p.Provider == a.Provider && p.Environment == a.Environment && p.AccountRef == AccountRef(a.AccountID)
}

// Complete reports whether both halves are there, for a named account.
func (p ProviderProof) Complete() bool {
	return p.Provider != "" && p.AccountRef != "" && proofTime(p.StartReceiptAt) && proofTime(p.SelfTestAt)
}

func proofTime(v string) bool {
	_, err := time.Parse(time.RFC3339, v)
	return err == nil
}

// ReadProviderProof reads country's proof. Nothing stored, or a record that
// does not parse, is the zero proof: it proves nothing.
func ReadProviderProof(ctx context.Context, s SettingsReader, country string) (ProviderProof, error) {
	key := SigningProviderProofKey(country)
	v, _, err := s.Get(ctx, key)
	if err != nil {
		return ProviderProof{}, fmt.Errorf("fiscal gate: read %s: %w", key, err)
	}
	var p ProviderProof
	if json.Unmarshal([]byte(v), &p) != nil {
		return ProviderProof{}, nil
	}
	return p, nil
}

// cloudAccountProven is the gate's extra condition for a country whose active
// provider keeps a cloud account; true for every other shop, whose rules are
// unchanged. A sandbox proof never counts, and the proven environment must be
// the one in use. A read error is returned: the gate never guesses.
func cloudAccountProven(ctx context.Context, s SettingsReader, country string) (bool, error) {
	if !SupportsSigningProviderChoice(country) {
		return true, nil
	}
	provider, err := ActiveProvider(ctx, s, country)
	if err != nil {
		return false, fmt.Errorf("fiscal gate: read %s: %w", SigningProviderKey(country), err)
	}
	if !IsCloudAccountProvider(provider) {
		return true, nil
	}
	if additional, err := AdditionalTill(ctx, s); err != nil || additional {
		return false, err // holds no account, so it cannot sign (ADR-0226 Decision 7)
	}
	env, _, err := s.Get(ctx, SigningProviderEnvKey(country))
	if err != nil {
		return false, fmt.Errorf("fiscal gate: read %s: %w", SigningProviderEnvKey(country), err)
	}
	p, err := ReadProviderProof(ctx, s, country)
	if err != nil {
		return false, err
	}
	return env == CloudEnvProduction && p.Environment == CloudEnvProduction && p.Provider == provider && p.Complete(), nil
}

// AdditionalTill reports whether this till follows a main till. Such a till gets
// the shop's posture and proof from it, but never the signing account.
func AdditionalTill(ctx context.Context, s SettingsReader) (bool, error) {
	const key = "sync.primary_url"
	v, _, err := s.Get(ctx, key)
	if err != nil {
		return false, fmt.Errorf("fiscal gate: read %s: %w", key, err)
	}
	return strings.TrimSpace(v) != "", nil
}

// LiveForRealSigning reports whether this shop takes real sales and its cloud
// account is proven for them. The one answer for screens that must say "not
// ready for real sales". It stays true while a live signer is failing (that is
// an outage of a live shop, reported by EvaluateGate). It decides no sale: the
// gate does.
func LiveForRealSigning(ctx context.Context, s SettingsReader, country string) (bool, error) {
	if on, err := boolSetting(ctx, s, KeySystemOfRecord); err != nil || !on {
		return false, err
	}
	return ProvenForRealSigning(ctx, s, country)
}

// ProvenForRealSigning reports whether the shop's cloud account is marked
// configured with a complete production proof, also while the shop still
// practises. It is false on an additional till and in a market without
// provider choice.
func ProvenForRealSigning(ctx context.Context, s SettingsReader, country string) (bool, error) {
	if !SupportsSigningProviderChoice(country) {
		return false, nil
	}
	provider, err := ActiveProvider(ctx, s, country)
	if err != nil || !IsCloudAccountProvider(provider) {
		return false, err
	}
	if on, err := boolSetting(ctx, s, SigningDeviceConfiguredKey(country)); err != nil || !on {
		return false, err
	}
	if ok, err := realSigningAllowed(ctx, s, country); err != nil || !ok {
		return false, err
	}
	return cloudAccountProven(ctx, s, country)
}

// The cloud's two answers that real German signing depends on, as
// internal/entitlement stores them. The sale path must not import that package
// (ADR-0060: no plan ever decides about a sale), so the names are repeated
// here; a test there compares them.
const (
	KeyCloudRealSigning = "entitlement.de_fiscal_production"
	KeyCloudTestShop    = "entitlement.test_shop"
)

// realSigningAllowed reports whether this shop may take real sales with real
// signing: the cloud's switch is on AND the shop is known not to be a test shop
// (ADR-0241, ut-docs#8924). Anything unknown is a no; a read error is returned,
// never read as an answer. Markets without provider choice keep their rules.
func realSigningAllowed(ctx context.Context, s SettingsReader, country string) (bool, error) {
	if !SupportsSigningProviderChoice(country) {
		return true, nil
	}
	on, _, err := s.Get(ctx, KeyCloudRealSigning)
	if err != nil {
		return false, fmt.Errorf("fiscal: read %s: %w", KeyCloudRealSigning, err)
	}
	test, _, err := s.Get(ctx, KeyCloudTestShop)
	if err != nil {
		return false, fmt.Errorf("fiscal: read %s: %w", KeyCloudTestShop, err)
	}
	return on == "true" && test == "false", nil
}

// RealSalesAllowed reports whether "real sales" (KeySystemOfRecord) may be
// turned on in country now.
func RealSalesAllowed(ctx context.Context, s SettingsReader, country string) (bool, error) {
	return realSigningAllowed(ctx, s, country)
}
