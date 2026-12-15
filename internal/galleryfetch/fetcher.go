package galleryfetch

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/memavail"
	"github.com/universaltill/universal-till/internal/paths"
)

// Bounds of the gallery cache (binding rule ut-docs#2224: every cache is
// bounded, and switches OFF, not smaller, below a floor).
const (
	// MemFloorBytes: one decode is at most imaging.MaxPixels x 4 bytes x 2
	// (source + scaled copy), about 48 MiB, on top of the sell-screen cache's
	// own 64 MiB floor. Below it nothing is fetched; unreadable memory (not
	// Linux) means no floor, the one-at-a-time decode bound still holds.
	MemFloorBytes uint64 = 160 << 20
	// BudgetMaxBytes caps the disk the extras may use.
	BudgetMaxBytes int64 = 512 << 20
	// BudgetFlatBytes is the budget when free space cannot be measured.
	BudgetFlatBytes int64 = 256 << 20
	// remeasureEvery is how often the free space is probed again.
	remeasureEvery = 60 * time.Second
	// evictTargetPct: over budget, evict down to this share of it.
	evictTargetPct = 90
	// maxAttempts failed downloads of one file before it waits for a new
	// directive or a retry from the viewer.
	maxAttempts = 3
	// unreachableWait is how long the fetcher rests after the cloud could not
	// be reached (no attempt is counted: offline is not the picture's fault).
	unreachableWait = 60 * time.Second
	// requestEvery limits a viewer-triggered re-download of one picture.
	requestEvery = 30 * time.Second
)

// Reasons the cache is off.
const (
	ReasonLowDisk   = "low_disk"
	ReasonLowMemory = "low_memory"
)

// Status is what the status chip and the diagnostics row show.
type Status struct {
	On     bool
	Reason string // "" when On
	Budget int64
	// Disk totals from the state table.
	Files, Bytes, Pending, Failed int64
	// Done of Total pictures in the current download run (Total 0 = idle).
	Done, Total int64
	// Offline: the cloud could not be reached on the last attempt.
	Offline bool
}

// DefaultBudget is min(512 MiB, 10 % of the data volume's free bytes).
func DefaultBudget(u diskspace.Usage) int64 {
	return min(BudgetMaxBytes, int64(u.Free/10))
}

// Fetcher drains pending gallery pictures one at a time and keeps the
// downloaded ones within the disk budget. All fields except Repo and Fetch
// have working defaults; tests replace them.
type Fetcher struct {
	Repo *data.CatalogRepo
	// Fetch downloads one catalogue image by SHA-256 (cloudsync.FetchGalleryImage).
	Fetch func(ctx context.Context, sha string) ([]byte, error)
	// Unreachable reports a transport failure (cloudsync.IsImageUnreachable).
	Unreachable func(error) bool

	MemAvailable func() (uint64, bool)
	Probe        func(path string) (diskspace.Usage, error)
	Low          func(diskspace.Usage) bool
	Budget       func(diskspace.Usage) int64
	Now          func() time.Time
	// Gap rests between two downloads so the till's other work is never starved.
	Gap time.Duration

	wake chan struct{}

	mu         sync.Mutex
	cooldown   map[string]time.Time // path -> do not retry before
	requested  map[string]time.Time // path -> last viewer request
	measuredAt time.Time
	usage      diskspace.Usage
	usageErr   error
	status     Status
	runDone    int64
	runTotal   int64
	lastLogged string
}

// New returns a Fetcher with production defaults.
func New(repo *data.CatalogRepo, fetch func(context.Context, string) ([]byte, error), unreachable func(error) bool) *Fetcher {
	return &Fetcher{
		Repo: repo, Fetch: fetch, Unreachable: unreachable,
		MemAvailable: memavail.Available, Probe: diskspace.Probe, Low: diskspace.Low,
		Budget: DefaultBudget, Now: time.Now, Gap: 250 * time.Millisecond,
		wake: make(chan struct{}, 1), cooldown: map[string]time.Time{}, requested: map[string]time.Time{},
	}
}

// Nudge wakes the fetcher (a directive queued new pictures). Never blocks.
func (f *Fetcher) Nudge() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Status returns the last computed status (cheap: no I/O).
func (f *Fetcher) Status() Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

// measure probes the data volume at most once a minute.
func (f *Fetcher) measure() (diskspace.Usage, error) {
	now := f.Now()
	if !f.measuredAt.IsZero() && now.Sub(f.measuredAt) < remeasureEvery {
		return f.usage, f.usageErr
	}
	f.usage, f.usageErr = f.Probe(paths.DataDir())
	f.measuredAt = now
	return f.usage, f.usageErr
}

// gate decides whether the cache may grow now: the budget in bytes, and the
// reason it is off ("" = on).
func (f *Fetcher) gate() (budget int64, reason string) {
	u, err := f.measure()
	switch {
	case err != nil:
		budget = BudgetFlatBytes
	case f.Low(u):
		return 0, ReasonLowDisk
	default:
		budget = f.Budget(u)
	}
	if mem, ok := f.MemAvailable(); ok && mem < MemFloorBytes {
		return budget, ReasonLowMemory
	}
	return budget, ""
}

func (f *Fetcher) setStatus(ctx context.Context, budget int64, reason string, offline bool) {
	t, err := f.Repo.GalleryTotals(ctx)
	if err != nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if t.Pending == 0 {
		f.runDone, f.runTotal = 0, 0
	}
	if f.runDone+t.Pending > f.runTotal {
		f.runTotal = f.runDone + t.Pending
	}
	f.status = Status{On: reason == "", Reason: reason, Budget: budget, Files: t.Files, Bytes: t.Bytes,
		Pending: t.Pending, Failed: t.Failed, Done: f.runDone, Total: f.runTotal, Offline: offline && t.Pending > 0}
	line := "gallery cache: on"
	if reason != "" {
		line = "gallery cache: off (" + reason + ")"
	}
	if line != f.lastLogged {
		f.lastLogged = line
		if reason == "" {
			logging.L().Infof("gallery cache: on (budget %d MiB, used %d MiB)", budget>>20, t.Bytes>>20)
		} else {
			logging.L().Infof("%s", line)
		}
	}
}

// Tick makes one pass: enforce the budget, then download pending pictures one
// at a time until none is eligible or the cache is off. It returns how many
// pictures it stored.
func (f *Fetcher) Tick(ctx context.Context) int {
	stored, offline := 0, false
	budget, reason := f.gate()
	defer func() { f.setStatus(ctx, budget, reason, offline) }()
	if reason != ReasonLowDisk {
		f.enforce(ctx, budget)
	}
	for ctx.Err() == nil {
		if budget, reason = f.gate(); reason != "" {
			return stored
		}
		file, ok := f.nextPending(ctx)
		if !ok {
			return stored
		}
		switch f.fetchOne(ctx, file) {
		case outcomeStored:
			stored++
			f.mu.Lock()
			f.runDone++
			f.mu.Unlock()
			f.enforce(ctx, budget)
		case outcomeUnreachable:
			offline = true
			return stored
		}
		if f.Gap > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(f.Gap):
			}
		}
	}
	return stored
}

func (f *Fetcher) nextPending(ctx context.Context) (data.GalleryFileState, bool) {
	list, err := f.Repo.PendingGalleryFiles(ctx, 50)
	if err != nil {
		return data.GalleryFileState{}, false
	}
	now := f.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range list {
		if until, wait := f.cooldown[s.Path]; wait && now.Before(until) {
			continue
		}
		return s, true
	}
	return data.GalleryFileState{}, false
}

type outcome int

const (
	outcomeStored outcome = iota
	outcomeFailed
	outcomeUnreachable
)

func (f *Fetcher) fail(ctx context.Context, s data.GalleryFileState, err error) outcome {
	now := f.Now()
	if f.Unreachable != nil && f.Unreachable(err) {
		f.mu.Lock()
		f.cooldown[s.Path] = now.Add(unreachableWait)
		f.mu.Unlock()
		return outcomeUnreachable
	}
	attempts := s.Attempts + 1
	state := data.GalleryPending
	if attempts >= maxAttempts {
		state = data.GalleryFailed
	}
	f.mu.Lock()
	f.cooldown[s.Path] = now.Add(time.Duration(1<<(attempts-1)) * time.Minute) // 1, 2, 4 min
	f.mu.Unlock()
	if e := f.Repo.SetGalleryState(ctx, s.Path, state, 0, attempts, s.LastUsedAt); e != nil {
		logging.L().Errorf("gallery fetch: record failure: %v", e)
	}
	logging.L().Warnf("gallery fetch: %s attempt %d: %v", s.Path, attempts, err)
	return outcomeFailed
}

func (f *Fetcher) fetchOne(ctx context.Context, s data.GalleryFileState) outcome {
	dst, ok := DiskPath(s.Path)
	if !ok || filepathExt(dst) != ".jpg" {
		_ = f.Repo.SetGalleryState(ctx, s.Path, data.GalleryFailed, 0, maxAttempts, s.LastUsedAt)
		return outcomeFailed
	}
	// The item (or its gallery) may have been deleted since the directive:
	// never download a picture nothing lists, and forget its row.
	if itemID, _, ok := SplitURL(s.Path); ok {
		if listed, err := f.Repo.GalleryPathListed(ctx, itemID, s.Path); err == nil && !listed {
			_ = f.Repo.DropGalleryState(ctx, s.Path)
			return outcomeFailed
		}
	}
	raw, err := f.Fetch(ctx, s.SHA256)
	if err != nil {
		return f.fail(ctx, s, err)
	}
	img, err := imaging.PrepareGallery(raw)
	if err != nil {
		return f.fail(ctx, s, err)
	}
	n, err := imaging.WriteGalleryJPEG(img, dst)
	if err != nil {
		return f.fail(ctx, s, err)
	}
	if err := f.Repo.SetGalleryState(ctx, s.Path, data.GalleryReady, n, 0, f.Now().Unix()); err != nil {
		_ = os.Remove(dst)
		return f.fail(ctx, s, err)
	}
	f.mu.Lock()
	delete(f.cooldown, s.Path)
	f.mu.Unlock()
	return outcomeStored
}

func filepathExt(p string) string {
	for i := len(p) - 1; i >= 0 && p[i] != '/' && p[i] != '\\'; i-- {
		if p[i] == '.' {
			return p[i:]
		}
	}
	return ""
}

// enforce evicts least recently used pictures while the extras exceed the
// budget (down to 90 % of it) or the per-till entry cap. Only tracked extras
// are ever candidates: thumb.png and every other photo are not in the table.
// A row and its alt text stay; only the file goes.
func (f *Fetcher) enforce(ctx context.Context, budget int64) {
	t, err := f.Repo.GalleryTotals(ctx)
	if err != nil || (t.Bytes <= budget && t.Files <= data.MaxGalleryExtrasPerTill) {
		return
	}
	target := budget * evictTargetPct / 100
	cands, err := f.Repo.EvictCandidates(ctx, data.MaxGalleryExtrasPerTill+int(t.Files))
	if err != nil {
		return
	}
	files, bytes := t.Files, t.Bytes
	for _, c := range cands {
		if bytes <= target && files <= data.MaxGalleryExtrasPerTill {
			break
		}
		if p, ok := DiskPath(c.Path); ok {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				logging.L().Warnf("gallery cache: remove %s: %v", c.Path, err)
				continue
			}
		}
		if err := f.Repo.SetGalleryState(ctx, c.Path, data.GalleryEvicted, 0, 0, c.LastUsedAt); err != nil {
			continue
		}
		files--
		bytes -= c.Bytes
	}
}

// Request asks for an evicted or failed picture to be downloaded again (the
// viewer calls it when someone looks at one). At most once per picture per 30
// seconds; false when nothing was queued.
func (f *Fetcher) Request(ctx context.Context, path string) bool {
	now := f.Now()
	f.mu.Lock()
	if last, ok := f.requested[path]; ok && now.Sub(last) < requestEvery {
		f.mu.Unlock()
		return false
	}
	if len(f.requested) >= 2*data.MaxGalleryExtrasPerTill {
		f.requested = map[string]time.Time{} // bounded
	}
	f.requested[path] = now
	f.mu.Unlock()
	ok, err := f.Repo.RequeueGalleryFile(ctx, path)
	if err != nil || !ok {
		return false
	}
	f.mu.Lock()
	delete(f.cooldown, path)
	f.mu.Unlock()
	f.Nudge()
	return true
}

// Touch records a view for LRU (throttled to one write an hour per file).
func (f *Fetcher) Touch(ctx context.Context, path string) {
	_ = f.Repo.TouchGalleryFile(ctx, path, f.Now().Unix())
}

// Reconcile runs once at start: rows of deleted items are dropped with their
// files, pictures saved before migration 141 get state
// rows (so the budget covers them) and every gallery item gets its
// gallery.json (so a replica can read it). Idempotent, bounded per call.
func (f *Fetcher) Reconcile(ctx context.Context) {
	const batch = 1000
	// Rows of deleted items go, with the file they downloaded.
	if orphans, err := f.Repo.OrphanGalleryStates(ctx, batch); err == nil {
		for _, p := range orphans {
			if dp, ok := DiskPath(p); ok {
				if err := os.Remove(dp); err != nil && !os.IsNotExist(err) {
					continue
				}
			}
			_ = f.Repo.DropGalleryState(ctx, p)
		}
	} else {
		logging.L().Warnf("gallery reconcile: orphans: %v", err)
	}
	untracked, err := f.Repo.UntrackedGalleryPaths(ctx, batch)
	if err != nil {
		logging.L().Warnf("gallery reconcile: %v", err)
		return
	}
	now := f.Now().Unix()
	for _, p := range untracked {
		dp, ok := DiskPath(p)
		if !ok {
			continue
		}
		if st, err := os.Stat(dp); err == nil && !st.IsDir() {
			_ = f.Repo.RegisterReadyGalleryFile(ctx, p, st.Size(), now)
		}
	}
	ids, err := f.Repo.GalleryItemIDs(ctx)
	if err != nil {
		return
	}
	for _, id := range ids {
		if _, ok := ReadManifest(id); ok {
			continue
		}
		if err := RefreshManifest(ctx, f.Repo, id); err != nil {
			logging.L().Warnf("gallery reconcile: manifest of %s: %v", id, err)
		}
	}
}

// Run is the background loop: reconcile once, then a pass every 30 seconds or
// when nudged, until ctx ends.
func (f *Fetcher) Run(ctx context.Context) {
	f.Reconcile(ctx)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		f.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-f.wake:
		}
	}
}
