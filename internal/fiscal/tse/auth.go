package tse

import (
	"context"
	"errors"
)

// WithAuth runs fn with user authenticated and always logs out afterwards
// (ADR-0229 Decision 4 rule 8): the driver authenticates per operation, runs
// the privileged call immediately and never assumes a session survives.
//
// Retry policy (rule 5): fn is retried once, with a fresh login, only when it
// fails with KindAuthExpired. A KindPinBlocked (or any other authentication
// failure) stops everything; WithAuth never retries a login.
func WithAuth(ctx context.Context, d Device, user UserID, pin Secret, fn func() error) error {
	run := func() error {
		if _, err := d.AuthenticateUser(ctx, user, pin); err != nil {
			return err
		}
		defer func() { _ = d.LogOut(ctx, user) }()
		return fn()
	}
	err := run()
	var e *Error
	if errors.As(err, &e) && e.Kind == KindAuthExpired {
		err = run()
	}
	return err
}
