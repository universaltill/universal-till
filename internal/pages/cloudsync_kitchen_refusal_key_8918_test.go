package pages

import (
	"errors"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8918: each refusal of a kitchen station change names its own text key.
func TestCloudKitchenStationRefusalsCarryTheirKey(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	repo := data.NewPOSRepo(dp.Db)
	screen, err := repo.CreateKitchenStation(ctx, "Screen", "display", "")
	if err != nil {
		t.Fatal(err)
	}
	save := func(id, name, dest string) error {
		_, err := cloudSaveKitchenStation(ctx, dp, id, name, dest)
		return err
	}
	_, unknown := cloudSetKitchenStationEnabled(ctx, dp, "no-such", true)
	for want, got := range map[string]error{
		"required":            save("", " ", "display"),
		"name_invalid":        save("", "Bad\nname", "display"),
		"name_too_long":       save("", strings.Repeat("x", kitchenStationNameMaxRunes+1), "display"),
		"destination_invalid": save("", "Grill", "teapot"),
		"name_taken":          save("", "SCREEN", "printer"),
		"printer_first":       save(screen, "Screen", "both"),
		"not_found":           unknown,
	} {
		var re *cloudsync.ReasonError
		if !errors.As(got, &re) || re.Key != "kitchenstations.error."+want || re.Message == "" {
			t.Errorf("%s: %#v", want, got)
		}
	}
}
