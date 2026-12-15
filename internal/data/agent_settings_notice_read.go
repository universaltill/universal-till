package data

import "github.com/universaltill/universal-till/internal/noticeread"

// withNoticeRead appends the "notice read" screen's keys (ut-docs#7716) to
// the catalogue. All are tier never and not remote-writable (same as
// shop.details.cloud_state): the receipt is a manager's click on the
// screen, never an agent's or the cloud's write, and none of it rides the
// full report's till_settings block (legal s.7).
func withNoticeRead(list []AgentSetting) []AgentSetting {
	for _, k := range noticeread.AllKeys() {
		list = append(list, AgentSetting{
			Key: k, Region: "settings-privacy",
			LabelKey: "notice.read.title", Kind: AgentSettingText,
			Type: SettingTypeText, Tier: SettingTierNever,
		})
	}
	return list
}
