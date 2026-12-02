//go:build tsecryptovision && tsesim && linux && !android

package cryptovision_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
	"github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision/cvtest"
	"github.com/universaltill/universal-till/internal/fiscal/tse/sim"
)

// mountinfoFor builds a /proc/self/mountinfo text: noise mounts plus one line
// per (mountpoint, fstype, source).
func mountinfoFor(entries ...[3]string) string {
	s := "22 1 259:2 / / rw,relatime shared:1 - ext4 /dev/nvme0n1p2 rw\n" +
		"23 22 0:21 / /dev/shm rw shared:2 - tmpfs tmpfs rw\n" +
		"24 22 259:1 / /boot/firmware rw shared:3 - vfat /dev/nvme0n1p1 rw\n"
	for i, e := range entries {
		s += fmt.Sprintf("%d 22 8:%d / %s rw,noatime shared:9 - %s %s rw\n", 40+i, i, e[0], e[1], e[2])
	}
	return s
}

// byUUID makes a fake /dev/disk/by-uuid: uuid -> symlink to a fake device node.
func byUUID(t *testing.T, devs map[string]string) (dir string) {
	t.Helper()
	root := t.TempDir()
	dir = filepath.Join(root, "by-uuid")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for uuid, dev := range devs {
		if err := os.WriteFile(dev, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dev, filepath.Join(dir, uuid)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func devNode(t *testing.T, name string) string { return filepath.Join(t.TempDir(), name) }

func TestLinuxSource_ListsOnlyFATFamilyAndDiscoverKeepsTheCard(t *testing.T) {
	card := cvtest.FakeVolume(t)
	plain := t.TempDir() // vfat, but no TSE-IO.bin (like the Pi boot partition)
	info := mountinfoFor([3]string{card, "vfat", "/dev/sdb1"}, [3]string{plain, "vfat", "/dev/sdc1"},
		[3]string{t.TempDir(), "ext4", "/dev/sdd1"})
	src := cv.NewMountinfoSource(info, t.TempDir())
	all, err := src.Volumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// boot partition + card + plain; ext4 and tmpfs are never candidates
	if len(all) != 3 || all[1].Path != card || all[1].FS != "vfat" {
		t.Fatalf("candidates: %+v", all)
	}
	got, err := cv.Discover(context.Background(), src)
	if err != nil || len(got) != 1 || got[0].Path != card {
		t.Fatalf("Discover: %+v %v", got, err)
	}
}

func TestLinuxSource_AcceptsExfatAndMsdos(t *testing.T) {
	a, b := cvtest.FakeVolume(t), cvtest.FakeVolume(t)
	src := cv.NewMountinfoSource(mountinfoFor([3]string{a, "exfat", "/dev/sdb1"}, [3]string{b, "msdos", "/dev/sdc1"}), t.TempDir())
	got, err := cv.Discover(context.Background(), src)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v %v, want exfat and msdos volumes", got, err)
	}
}

func TestLinuxSource_IDIsFilesystemUUIDElseMountPoint(t *testing.T) {
	a, b := cvtest.FakeVolume(t), cvtest.FakeVolume(t)
	devA, devB := devNode(t, "sdb1"), devNode(t, "sdc1")
	dir := byUUID(t, map[string]string{"ABCD-1234": devA}) // devB has no uuid link
	src := cv.NewMountinfoSource(mountinfoFor([3]string{a, "vfat", devA}, [3]string{b, "vfat", devB}), dir)
	got, err := cv.Discover(context.Background(), src)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].ID != "ABCD-1234" || got[1].ID != b {
		t.Fatalf("IDs: %q %q, want ABCD-1234 and %q", got[0].ID, got[1].ID, b)
	}
}

func TestLinuxSource_TwoCardsAreNeverGuessed(t *testing.T) {
	a, b := cvtest.FakeVolume(t), cvtest.FakeVolume(t)
	devA, devB := devNode(t, "sdb1"), devNode(t, "sdc1")
	dir := byUUID(t, map[string]string{"AAAA-0001": devA, "BBBB-0002": devB})
	src := cv.NewMountinfoSource(mountinfoFor([3]string{a, "vfat", devA}, [3]string{b, "vfat", devB}), dir)
	loc := func(want string) (string, error) {
		vols, err := cv.Discover(context.Background(), src)
		if err != nil {
			return "", err
		}
		v, err := cv.Pick(vols, want)
		return v.Path, err
	}
	if _, err := loc(""); !errors.Is(err, cv.ErrAmbiguous) {
		t.Fatalf("no choice made: %v, want ErrAmbiguous", err)
	}
	if p, err := loc("BBBB-0002"); err != nil || p != b {
		t.Fatalf("chosen by uuid: %q %v, want %q", p, err, b)
	}
}

func TestLinuxSource_StackedMountKeepsTheLastOne(t *testing.T) {
	card := cvtest.FakeVolume(t)
	info := mountinfoFor([3]string{card, "vfat", "/dev/sdb1"}, [3]string{card, "vfat", "/dev/sdc1"})
	got, err := cv.Discover(context.Background(), cv.NewMountinfoSource(info, t.TempDir()))
	if err != nil || len(got) != 1 {
		t.Fatalf("a mount point must be listed once: %+v %v", got, err)
	}
}

func TestLinuxSource_BindOfASubdirectoryIsSkipped(t *testing.T) {
	card := cvtest.FakeVolume(t)
	info := fmt.Sprintf("50 22 8:1 /sub %s rw - vfat /dev/sdb1 rw\n", card)
	got, err := cv.NewMountinfoSource(info, t.TempDir()).Volumes(context.Background())
	if err != nil || len(got) != 0 {
		t.Fatalf("got %+v %v; only whole-volume mounts are the card's root", got, err)
	}
}

func TestLinuxSource_CancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cv.NewMountinfoSource(mountinfoFor([3]string{"/x", "vfat", "/dev/sdb1"}), t.TempDir()).Volumes(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestManualSource_OverrideSkipsDiscoveryOfMounts(t *testing.T) {
	card := cvtest.FakeVolume(t)
	for _, set := range []string{card, card + "/", filepath.Join(card, cv.IOFileName), "  " + card + " "} {
		vols, err := cv.Discover(context.Background(), cv.ManualSource(set))
		if err != nil || len(vols) != 1 || vols[0].Path != card || vols[0].ID != card {
			t.Fatalf("override %q: %+v %v", set, vols, err)
		}
	}
	// A wrong path is device_not_found, never a fallback to something else.
	vols, _ := cv.Discover(context.Background(), cv.ManualSource(t.TempDir()))
	if _, err := cv.Pick(vols, ""); tse.KindOf(err) != tse.KindDeviceNotFound {
		t.Fatalf("got %v, want device_not_found", err)
	}
	if vols, err := cv.ManualSource("").Volumes(context.Background()); err != nil || len(vols) != 0 {
		t.Fatalf("empty override lists nothing: %+v %v", vols, err)
	}
}

func TestPlatformDefaults_DirectMode(t *testing.T) {
	if cv.PlatformDefaults().IOMode != cv.IODirect {
		t.Fatal("Linux and the Pi use direct unbuffered I/O")
	}
}

func TestLocator_ReturnsAVolumeTheDriverOpensAgainstTheSimulator(t *testing.T) {
	card := cvtest.FakeVolume(t)
	vols, err := cv.Discover(context.Background(), cv.ManualSource(card))
	if err != nil {
		t.Fatal(err)
	}
	v, err := cv.Pick(vols, "")
	if err != nil {
		t.Fatal(err)
	}
	simCard, err := sim.New(sim.Options{LiveMode: func() bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	d := cv.New(cv.Config{Opener: simCard.Opener()})
	if err := d.Open(context.Background(), v.Path); err != nil {
		t.Fatalf("open through the located volume: %v", err)
	}
	defer d.Close()
	if _, err := d.GetPinStates(context.Background()); err != nil {
		t.Fatalf("a first command over the simulator: %v", err)
	}
}
