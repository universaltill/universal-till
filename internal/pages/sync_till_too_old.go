package pages

import "sync"

// tillTooOldRefusals remembers listing@version pairs this till refused as
// "needs a newer till" (plugins.ErrTillTooOld), or whose min_pos_version is not
// a version (plugins.ErrBadMinTill, which never changes). The running version cannot
// change without a restart, so the same pair is never downloaded again by
// this process; a restart (a new till version) tries once more.
var tillTooOldRefusals sync.Map

func tillTooOldKey(listing, version string) string { return listing + "@" + version }

func resetTillTooOldRefusals() { tillTooOldRefusals.Clear() }
