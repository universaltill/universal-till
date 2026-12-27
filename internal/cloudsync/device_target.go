package cloudsync

import (
	"strings"

	"github.com/universaltill/universal-till/internal/enroll"
)

// Device-targeted directives (ut-docs#3272 rename_till, ut-docs#2537
// print_report, ut-docs#3466 kiosk_unlock, and set_till_plugin_setting /
// run_plugin_action — shop-config-v1 §4.4, ut-docs#7436 — ADR-0142 D3): each names one
// till in its payload's device_id. The cloud serves one only to that
// device's own sync, and the till checks the target itself too (defence in
// depth): one whose device_id is blank or another till's is skipped
// outright — no apply, no result post — so it stays pending for its real
// target. All five are any-till (none is in mainTillOnlyTypes).
//
// ADR-0142 D3 asked for this check to be generalised rather than copied
// once more per type: a new targeted type joins deviceTargetedTypes, and
// Tick needs no new branch.
var deviceTargetedTypes = map[string]bool{
	"rename_till":  true,
	"print_report": true,
	"kiosk_unlock": true,
	// shop-config-v1 §4.4 (ut-docs#7436): any-till, never main-till only.
	"set_till_plugin_setting": true,
	"run_plugin_action":       true,
	// A test page prints on the named till's own printer.
	TypeTestPrint: true,
	// A till updates itself only.
	TypeStartUpdate: true,
	// A printer, and the printer a station uses, belong to one till.
	TypeSetPrinter: true, TypeFindPrinters: true, TypeSetStationPrinter: true,
	// So does its list of card readers.
	TypeFindCardReaders: true, TypeAddCardReader: true, TypeChangeCardReader: true, TypeRemoveCardReader: true,
}

// optionallyTargetedTypes name one till only when they carry a device_id: a
// set_till_setting for a per-till setting of any one till (ut-docs#8963).
// Without one it is the main till's, as every older cloud sends it.
var optionallyTargetedTypes = map[string]bool{"set_till_setting": true}

// ownDeviceID is the device id this till reports in its heartbeat (the id
// the cloud addresses targeted directives to). A var only so a test can
// swap it.
var ownDeviceID = func() string { return enroll.CurrentStatus().DeviceID }

// targetSkipLog: a targeted directive addressed elsewhere logs once per id.
var targetSkipLog skipOnceLog

func firstTargetSkip(id string) bool { return targetSkipLog.first(id) }

// deviceTargetSkipReason reports why this till must skip d, or "" to apply
// it: a device-targeted directive whose device_id is blank or another
// till's, or one that arrives before this till knows its own id. A type
// that names no device is not this check's business ("").
func deviceTargetSkipReason(d directive) string {
	target, _ := d.Payload["device_id"].(string)
	target = strings.TrimSpace(target)
	if !deviceTargetedTypes[d.Type] && (!optionallyTargetedTypes[d.Type] || target == "") {
		return ""
	}
	self := strings.TrimSpace(ownDeviceID())
	switch {
	case self == "":
		return "this till's own device id is not known yet"
	case target == "" || target != self:
		return "addressed to another till"
	}
	return ""
}
