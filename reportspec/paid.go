package reportspec

// PaidFloor is the lowest plan that may run a definition from any source but
// the built-in templates (ADR-0280): a shop's own report from my. or a report
// plugin. "all", "local" and an empty value become "local_plus"; a higher
// plan is kept.
func PaidFloor(plans string) string {
	switch plans {
	case "", PlansAll, "local":
		return "local_plus"
	}
	return plans
}
