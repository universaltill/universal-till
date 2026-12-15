package shoptemplate

// Diff is pure: old and new are the templates in effect before and after
// (nil = none), ledger is what the old template recorded as seeded and
// current the shop's present value for each seed key. Only the menu and the
// settings cards change visibility (advanced = tucked into More settings);
// essential vs common is ordering only and is not a change. items nil (the
// Items demotion switch is off) leaves the Items rows out entirely, which is
// the output this function always had; non-nil appends the Items rows that
// move, after the menu and settings ones.
func Diff(oldT, newT *Resolved, ledger Ledger, current map[string]string, base BaseClass, items *ItemsDiff) Preview {
	return DiffDefaults(oldT, newT, ledger, current, base, items, nil)
}
