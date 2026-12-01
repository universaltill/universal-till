package httpx

import "testing"

// ut-docs#7449 (ADR-0122 §4/§5): the extended zoom (Settings tree and tiles,
// the six overlays) is dark behind the per-till display.effects_zoom_extended
// switch. Off is the default and must leave the rendered shell untouched.
func TestZoomExtendedDefaultsOff(t *testing.T) {
	InitZoomExtended(false)
	fn, ok := FuncsFor("en")["zoomext"].(func() bool)
	if !ok {
		t.Fatalf("zoomext func missing or wrong shape: %T", FuncsFor("en")["zoomext"])
	}
	if fn() {
		t.Errorf("zoomext() = true by default, want false")
	}
}

func TestZoomExtendedFollowsInit(t *testing.T) {
	defer InitZoomExtended(false)
	InitZoomExtended(true)
	if !FuncsFor("en")["zoomext"].(func() bool)() {
		t.Errorf("zoomext() = false after InitZoomExtended(true), want true")
	}
	InitZoomExtended(false)
	if FuncsFor("en")["zoomext"].(func() bool)() {
		t.Errorf("zoomext() = true after InitZoomExtended(false), want false")
	}
}

// Switch off: the signature must equal what it was before the switch existed
// (no suffix); switch on: it differs, so the next boosted navigation is one
// full load and the <html data-zoom-ext> attribute is picked up.
func TestShellSignature_ChangesOnlyWhenZoomExtendedIsOn(t *testing.T) {
	defer InitZoomExtended(false)
	InitZoomExtended(false)
	off := ShellSignature("en", "default")
	InitZoomExtended(true)
	on := ShellSignature("en", "default")
	if off == on {
		t.Errorf("signature does not follow the zoom switch: off=%s on=%s", off, on)
	}
	InitZoomExtended(false)
	if again := ShellSignature("en", "default"); again != off {
		t.Errorf("signature after switching off = %s, want %s (the pre-switch value)", again, off)
	}
}
