package tse

import "testing"

var allKinds = []Kind{KindDeviceNotFound, KindDisconnected, KindTransportFailure, KindBusy, KindTimeout, KindIOBlocked,
	KindNotInitialized, KindNeedsPinSetup, KindClockNotSet, KindClockImplausible, KindStorageFull, KindCertificateExpired,
	KindCountersExhausted, KindSelfTestFailed, KindDisabled, KindLocked, KindNoStartup, KindNotAuthenticated, KindNotAuthorized,
	KindPinBlocked, KindAuthExpired, KindClientNotRegistered, KindClientExists, KindClientLimit, KindNoTransaction,
	KindOpenTransactionFound, KindUnexportedData, KindParameterMismatch, KindInvalidRequest, KindNotSupported,
	KindNotImplemented, KindDeviceError, KindSimulatorRefused}

// Test 1: every Kind x op; no device/media kind ever yields refused.
func TestClassOf_Table(t *testing.T) {
	txOps := []string{"start", "update", "finish", "cancel"}
	allOps := append([]string{"open_transactions", "status", "export"}, txOps...)
	for _, k := range allKinds {
		for _, op := range allOps {
			c := ClassOf(op, k)
			refusedKind := k == KindParameterMismatch || k == KindInvalidRequest
			isTx := false
			for _, o := range txOps {
				isTx = isTx || o == op
			}
			if (c == ClassRefused) != (refusedKind && isTx) {
				t.Errorf("ClassOf(%s,%s) = %s", op, k, c)
			}
			if FailClosed(k) && c != ClassNotReady {
				t.Errorf("fail-closed kind %s must be not_ready, got %s", k, c)
			}
			if c == ClassOK {
				t.Errorf("an error kind %s must never be ok", k)
			}
		}
	}
	for _, k := range []Kind{KindDeviceNotFound, KindDisconnected, KindTransportFailure, KindBusy, KindTimeout, KindIOBlocked, KindStorageFull} {
		if ClassOf("finish", k) == ClassRefused {
			t.Errorf("device/media kind %s read as refused", k)
		}
	}
	if ClassOf("finish", KindTimeout) != ClassOutage || ClassOf("start", KindBusy) != ClassOutage {
		t.Error("timeout and busy are outages")
	}
	for _, k := range []Kind{KindNotInitialized, KindNeedsPinSetup, KindClientNotRegistered} {
		if ClassOf("start", k) != ClassNotReady {
			t.Errorf("%s must be not_ready", k)
		}
	}
	if ClassOf("start", "") != ClassOK {
		t.Error("no error is ok")
	}
}
