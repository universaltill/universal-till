package pages

import (
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
)

// The screen said "sent, not yet confirmed" and "accepted" about the same
// start receipt, and kept the first line after a sale was signed.
func TestConnect_QueueLineAgreesWithTheSteps(t *testing.T) {
	e := newPFEnv(t)
	e.status = `{"status":"ok","environments":["sandbox"],"queue_state":"initial_operation_sent"}`
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	page := func() string { return e.do(t, "GET", connectPath, nil).Body.String() }
	started, ready := en("settings.fiscal_connect.queue.state.initial_operation_sent"), en("settings.fiscal_connect.queue.state.ready")
	if b := page(); strings.Contains(b, "not yet confirmed") || !strings.Contains(b, started) || !strings.Contains(b, "Start receipt accepted.") {
		t.Error("the queue line contradicts the accepted start receipt")
	}
	e.sell(t)
	if b := page(); strings.Contains(b, started) || !strings.Contains(b, ready) {
		t.Error("after the signed sale the queue is still not shown as ready")
	}
}
