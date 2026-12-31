package pages

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// "Updated to version ..." after an Android install. Android can end the app two
// seconds after the press, before its WebView has written the popup's own note to
// disk. So the till notes the version an install starts from, and its next start
// tells the popup once.

// androidSaidFor is how long after the install began it is still news.
const androidSaidFor = 30 * time.Minute

var (
	androidSaidNow     = time.Now // test seams
	androidSaidRunning = func() string { return buildinfo.Version }
)

// noteAndroidUpdate: an install begins now. note false: it did not happen.
func noteAndroidUpdate(d *common.Deps, note bool) {
	if d == nil || d.Settings == nil {
		return
	}
	v := ""
	if note {
		v = fmt.Sprintf("%s@%d", androidSaidRunning(), androidSaidNow().Unix())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := d.Settings.Set(ctx, data.UpdateAndroidStartedSettingsKey, v); err != nil {
		logging.L().Warnf("android update: note for \"Updated\": %v", err) // only the message is lost
	}
}

// sayAndroidUpdate runs at the till's start.
func sayAndroidUpdate(d *common.Deps) {
	if d == nil || d.Settings == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	v, _, err := d.Settings.Get(ctx, data.UpdateAndroidStartedSettingsKey)
	if err != nil || v == "" {
		return
	}
	noteAndroidUpdate(d, false)
	from, stamp, _ := strings.Cut(v, "@")
	unix, err := strconv.ParseInt(stamp, 10, 64)
	now, began := androidSaidNow(), time.Unix(unix, 0)
	if err != nil || from == androidSaidRunning() || now.Before(began) || now.Sub(began) > androidSaidFor {
		return
	}
	httpx.SetUpdatedMark(androidSaidRunning()+"@"+stamp, time.Now().Add(androidSaidFor-now.Sub(began)))
}
