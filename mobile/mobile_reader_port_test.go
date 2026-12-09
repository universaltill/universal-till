package mobile

import (
	"strconv"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/listenport"
)

// ut-docs#7093: Stripe's own reader app serves on 8080 of the S710. The on-reader
// till took 8080 too (its default), so Stripe's app died with "Address already in
// use" every ~10 seconds. The on-reader app therefore stays out of the low
// 8000s, and a port 8080 saved by an earlier version is moved.
func TestChooseListenPort_ReaderStaysClearOfStripesPort(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	for _, saved := range []int{0, 8080, 8081} {
		dir := t.TempDir()
		if saved != 0 {
			if err := listenport.Save(dir, saved); err != nil {
				t.Fatal(err)
			}
		}
		got, err := chooseListenPort(dir)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := strconv.Atoi(got)
		if p < readerListenPort {
			t.Errorf("saved=%d: reader chose port %d, want >= %d", saved, p, readerListenPort)
		}
	}
}

func TestChooseListenPort_OtherChannelsKeepTheirDefault(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelDirect)()
	prev := defaultListenPort
	free, _ := freePort()
	defaultListenPort, _ = strconv.Atoi(free)
	t.Cleanup(func() { defaultListenPort = prev })
	got, err := chooseListenPort(t.TempDir())
	if err != nil || got != free {
		t.Fatalf("got %q, %v; want %q", got, err, free)
	}
}
