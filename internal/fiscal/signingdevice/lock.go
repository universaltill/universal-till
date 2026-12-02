package signingdevice

import "errors"

// ErrAmbiguousVolume is what a VolumeLocator returns when several card
// volumes exist and none is chosen; the service then asks the owner to pick.
var ErrAmbiguousVolume = errors.New("signingdevice: more than one card volume, choose one")
