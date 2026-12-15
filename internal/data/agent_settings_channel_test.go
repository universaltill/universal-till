package data

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

// ut-docs#7481 (till half): the assistant's settings catalogue must not
// describe the cloud-notices setting on store channels, where the card is
// hidden (account link-out is not allowed there).

func describedKeys(t *testing.T, ch buildinfo.InstallChannel) map[string]bool {
	t.Helper()
	t.Cleanup(buildinfo.OverrideChannelForTest(ch))
	d := openMigratedDB(t, "describe.db")
	out, err := runSettingsDescribe(context.Background(), d.DB, nil)
	if err != nil {
		t.Fatalf("describe on %s: %v", ch, err)
	}
	keys := map[string]bool{}
	for _, r := range out.([]AgentSettingViewRow) {
		keys[r.Key] = true
	}
	return keys
}

func TestSettingsDescribe_NoticesEnabledByChannel_7481(t *testing.T) {
	counts := map[buildinfo.InstallChannel]int{}
	for _, tc := range []struct {
		ch   buildinfo.InstallChannel
		want bool
	}{
		{buildinfo.ChannelSideload, true},
		{buildinfo.ChannelDirect, true},
		{buildinfo.ChannelPlay, false},
		{buildinfo.ChannelAppStore, false},
	} {
		keys := describedKeys(t, tc.ch)
		counts[tc.ch] = len(keys)
		if got := keys["notices.enabled"]; got != tc.want {
			t.Errorf("%s: notices.enabled described = %v, want %v", tc.ch, got, tc.want)
		}
	}
	if d := counts[buildinfo.ChannelSideload] - counts[buildinfo.ChannelAppStore]; d != 1 {
		t.Errorf("sideload minus appstore rows = %d, want 1", d)
	}
}

func TestLookupAgentSetting_NoticesEnabledStaysChannelIndependent_7481(t *testing.T) {
	t.Cleanup(buildinfo.OverrideChannelForTest(buildinfo.ChannelAppStore))
	if _, ok := LookupAgentSetting("notices.enabled"); !ok {
		t.Fatal("LookupAgentSetting(notices.enabled) not found on appstore, want found (registry is channel-independent)")
	}
}
