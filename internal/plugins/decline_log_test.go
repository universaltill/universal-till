package plugins

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

// A payment plugin declines by exiting 2 with {"decline_code":...}: that is its
// answer, and the cashier is told the reason. It must not be logged as a plugin
// error (the live till logged "[ERROR] wasm ... module closed with exit_code(2)"
// for every cancelled sale).
func TestIsDeclineAnswer(t *testing.T) {
	decline := &HandlerExitError{Code: 2, Stdout: json.RawMessage(`{"outcome":"declined","decline_code":"cancelled"}`)}
	if !isDeclineAnswer(decline) || !isDeclineAnswer(fmt.Errorf("wrapped: %w", decline)) {
		t.Error("a written decline is an answer")
	}
	for name, err := range map[string]error{
		"exit with no answer": &HandlerExitError{Code: 2},
		"exit with no code":   &HandlerExitError{Code: 1, Stdout: json.RawMessage(`{"outcome":"declined"}`)},
		"not json":            &HandlerExitError{Code: 2, Stdout: json.RawMessage(`boom`)},
		"another error":       errors.New("context deadline exceeded"),
	} {
		if isDeclineAnswer(err) {
			t.Errorf("%s must stay an error", name)
		}
	}
}

// ADR-0198 amendment (owner 2026-12-23): a store install grants
// net:payment_broker to a plugin that declares a payment entry (a card machine
// or provider plugin), and to no other plugin. device:tap_to_pay is never
// granted at install: a manager grants it in Settings > Tap to Pay. This pins
// the one switch (installGrantsPermission).
func TestInstallGrantsPermission_BrokerGrantedOnlyWithAPaymentEntry(t *testing.T) {
	perms := []string{BrokerNetPermission, TapDevicePermission, "storage"}
	pay := &Manifest{Permissions: perms, Entries: []ManifestEntry{{Type: "page", Key: "setup"}, {Type: "payment", Key: "card"}}}
	other := &Manifest{Permissions: perms, Entries: []ManifestEntry{{Type: "page", Key: "setup"}}}
	if !installGrantsPermission(pay, BrokerNetPermission, false) {
		t.Error("a plugin with a payment entry gets net:payment_broker at install")
	}
	if installGrantsPermission(other, BrokerNetPermission, false) {
		t.Error("a plugin with no payment entry must keep net:payment_broker ungranted")
	}
	if installGrantsPermission(pay, BrokerNetPermission, true) {
		t.Error("a row that was already there (ungranted or revoked) is never granted by an update")
	}
	for _, m := range []*Manifest{pay, other} {
		if installGrantsPermission(m, TapDevicePermission, false) {
			t.Error("device:tap_to_pay must be stored ungranted at install")
		}
		if !installGrantsPermission(m, "storage", false) {
			t.Error("an ordinary permission is granted at install")
		}
	}
}
