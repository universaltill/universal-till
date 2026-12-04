package pages

import (
	"bytes"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#7345: nonces, codes and secrets never reach a log line, on the happy
// path or on a failed reveal.
func TestPairing_NoNonceOrCodeInLogs(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	var buf bytes.Buffer
	defer logging.CaptureForTest(&buf)()
	mux, d, _ := newPairingAPITestDeps(t)

	ans, nj, secret := v2Request(t, mux, "Bar Till", "10.0.0.5:1")
	_ = postJSON(t, mux, "/api/sync/pair-requests/"+ans.ID+"/reveal", "10.0.0.5:2", map[string]string{"nonce": newPairNonce()}) // fails the row
	ans2, nj2, secret2 := v2Request(t, mux, "Bar Till 2", "10.0.0.6:1")
	_ = postJSON(t, mux, "/api/sync/pair-requests/"+ans2.ID+"/reveal", "10.0.0.6:2", map[string]string{"nonce": nj2})
	_ = doPostForm(t, mux, "/api/sync/pair-requests/"+ans2.ID+"/approve", nil)
	row, _, _ := data.NewPairingRepo(d.Db).GetByID(t.Context(), ans2.ID)
	code := derivedVerificationCodeV2(row.Commitment, "x", "", nj2, ans2.MainNonce)
	for _, secretValue := range []string{nj, ans.MainNonce, nj2, ans2.MainNonce, secret, secret2, nonceCommitment(nj), code, row.Token} {
		if secretValue != "" && strings.Contains(buf.String(), secretValue) {
			t.Fatalf("a protocol value reached the log: %q", secretValue)
		}
	}
}
