//go:build tsecryptovision && windows

package cryptovision

import (
	"context"
	"testing"
)

// The real Win32 calls must run without error on any Windows host and never
// offer the system drive.
func TestRealDriveAPI_ListsWithoutError(t *testing.T) {
	api := realDriveAPI()
	vols, err := windowsVolumes(context.Background(), api)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vols {
		if len(api.SystemDrive) > 0 && v.Path[:2] == api.SystemDrive {
			t.Fatalf("system drive offered: %+v", v)
		}
	}
}

func TestPlatformSourceIsWindows(t *testing.T) {
	if _, ok := platformSource().(winSource); !ok {
		t.Fatal("platformSource must be the Windows source")
	}
}
