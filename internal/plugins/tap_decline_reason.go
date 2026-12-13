package plugins

import "github.com/universaltill/universal-till/internal/devicepay"

// Decline codes core shows an honest message for (internal/pages
// tenderDeclineKey). The tap plugin forwards only a result's decline_code,
// never its reason, so a refused start (the reader could not connect, the
// device is offline, ...) used to reach the cashier as the bare "declined"
// and as a card decline. Reasons that are NOT a card decision are copied into
// decline_code here; a real card decline keeps whatever the issuer said.
var tapNonCardReasons = map[string]string{
	"not_ready":                  "reader_not_ready",
	"reader_not_found":           "reader_not_ready",
	"reader_connect_failed":      "reader_not_ready",
	"needs_education":            "reader_not_ready",
	"insecure_environment":       "reader_not_ready",
	"not_foreground":             "reader_not_foreground",
	"offline":                    "network_error",
	"not_onboarded":              "not_onboarded",
	"connect_incomplete":         "not_onboarded",
	"not_enrolled":               "not_enrolled",
	"device_role_unconfirmed":    "not_enrolled",
	"device_role_unrecorded":     "not_enrolled",
	"unauthorized":               "not_enrolled",
	"token_retired":              "not_enrolled",
	"device_credential_required": "not_enrolled",
	"reader_unsupported":         "reader_not_ready",
	"connection_token_failed":    "not_enrolled",
	"busy":                       "reader_busy",
	"reader_busy":                "reader_busy",
}

// tapDeclineWithReason returns res with decline_code set from a non-card
// reason when the device refused to start. Other results are unchanged.
func tapDeclineWithReason(res devicepay.Result) devicepay.Result {
	if res.Status != devicepay.StatusDeclined || res.DeclineCode != "" {
		return res
	}
	if code, ok := tapNonCardReasons[res.Reason]; ok {
		res.DeclineCode = code
	}
	return res
}
