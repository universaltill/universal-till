package app

import (
	"context"

	"github.com/universaltill/universal-till/internal/db"
)

// BootProgress hears about the database work of a start (ut-docs#8855). After
// an update it can take minutes on a slow device, so a host that waits for the
// server must not count that time as "the server does not answer". Both
// methods run in Run's goroutine and must not block.
type BootProgress interface {
	// DatabaseWork is called with true before a start touches the database
	// (restore, migrations) and with false when it is done or has failed.
	DatabaseWork(active bool)
	// Migration is called with the number of migrations done, 0 of n first.
	Migration(done, total int)
}

type bootProgressKey struct{}

// WithBootProgress returns a ctx whose Run reports to p.
func WithBootProgress(ctx context.Context, p BootProgress) context.Context {
	return context.WithValue(ctx, bootProgressKey{}, p)
}

type noBootProgress struct{}

func (noBootProgress) DatabaseWork(bool)  {}
func (noBootProgress) Migration(int, int) {}

func bootProgress(ctx context.Context) BootProgress {
	if p, ok := ctx.Value(bootProgressKey{}).(BootProgress); ok && p != nil {
		return p
	}
	return noBootProgress{}
}

// openBootDB opens the till's database the live boot way and reports the
// migrations to ctx's BootProgress.
func openBootDB(ctx context.Context, path string) (*db.DB, error) {
	o := bootDBOptions
	o.Progress = bootProgress(ctx).Migration
	return db.OpenWithOptions(path, o)
}
