package tse

// Class is the neutral answer class that crosses the plugin seam (design
// D-6): the core adapter never says "cannot-sign" itself, it says which
// class of problem a device error is and the plugin maps it onto the
// ADR-0136 answers (refused -> cannot-sign, outage -> unreachable).
type Class string

const (
	ClassOK       Class = "ok"
	ClassRefused  Class = "refused"   // the request is wrong; retrying cannot help
	ClassOutage   Class = "outage"    // the card or its transport failed
	ClassNotReady Class = "not_ready" // the card is unusable until a person acts
)

// ClassOf maps a driver error Kind of one operation to a Class. op is the
// seam op name (start, update, finish, cancel, ...). Refused is reserved for
// a request the card rejected as malformed (parameter_mismatch,
// invalid_request) on a transaction op; no device or media kind ever
// yields it.
func ClassOf(op string, k Kind) Class {
	if k == "" {
		return ClassOK
	}
	switch k {
	case KindParameterMismatch, KindInvalidRequest:
		switch op {
		case "start", "update", "finish", "cancel":
			return ClassRefused
		}
		return ClassOutage
	case KindNotInitialized, KindNeedsPinSetup, KindClientNotRegistered:
		return ClassNotReady
	}
	if FailClosed(k) {
		return ClassNotReady
	}
	return ClassOutage
}
