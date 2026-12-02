package mobile

import "github.com/universaltill/universal-till/internal/tseshell"

// New TSE shell exports (cryptovision on Android, ADR-0229 Decision 3). The
// first half of the bridge is TseShellBridge in mobile.go; this file adds the
// storage-volume id, the owner's pick between two removable volumes and the
// runtime "wanted" flag. All of it is ignored while the shell is OFF, and
// nothing here reads or writes the card.

// TseVolumeBridge is implemented by the Kotlin shell next to TseShellBridge
// (one Kotlin object may implement both). Names are gobind-safe: Kotlin sees
// resolveTseVolumeId, tseVolumeChoices, chooseTseVolume.
type TseVolumeBridge interface {
	// ResolveTseVolumeId is the storage volume UUID of the directory
	// ResolveTseVolume last returned, or "".
	ResolveTseVolumeId() string
	// TseVolumeChoices lists the ids of the removable volumes the owner has
	// to choose between, one per line, "" when nothing needs choosing.
	TseVolumeChoices() string
	// ChooseTseVolume stores the owner's pick (device-local, persisted by
	// the shell).
	ChooseTseVolume(id string)
}

// SetTseVolumeBridge registers the Kotlin volume bridge (nil clears; a Kotlin
// null never becomes a typed-nil interface).
func SetTseVolumeBridge(b TseVolumeBridge) {
	if b == nil {
		tseshell.SetVolumeExtras(nil)
		return
	}
	tseshell.SetVolumeExtras(b)
}

// TseVolumeChoicesNow is what the owner has to choose between right now, one
// id per line; "" when nothing needs choosing or the shell is OFF.
func TseVolumeChoicesNow() string {
	out := ""
	for i, c := range tseshell.Choices() {
		if i > 0 {
			out += "\n"
		}
		out += c
	}
	return out
}

// TseChooseVolume records the owner's pick; false when the id was not one of
// the offered volumes.
func TseChooseVolume(id string) bool { return tseshell.Choose(id) }

// TseShellWanted reports whether the shell should be running: the setting is
// on, the provider is the hardware card, and this build has a driver. Default
// false. The Kotlin shell reads it at start and on every TseWantedListener
// call.
func TseShellWanted() bool { return tseshell.Wanted() }

// TseWantedListener is told when TseShellWanted changes.
type TseWantedListener interface {
	OnTseWanted(wanted bool)
}

// SetTseWantedListener registers the Kotlin listener (nil clears).
func SetTseWantedListener(l TseWantedListener) {
	if l == nil {
		tseshell.OnWantedChange(nil)
		return
	}
	tseshell.OnWantedChange(l.OnTseWanted)
}
