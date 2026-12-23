package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ErrPermissionConsentRequired: an update of an installed plugin declares
// permissions the installed version did not, and those would be granted
// (ut-docs#8631). Nothing was changed; a manager has to approve the added
// permissions first. A PermissionConsentError carries the list.
var ErrPermissionConsentRequired = errors.New("plugin update asks for new permissions: a manager must approve them")

// PermissionConsentError is the typed form of ErrPermissionConsentRequired.
type PermissionConsentError struct {
	PluginID string
	Version  string   // the version that asks
	Added    []string // the newly requested permissions that would be granted, sorted
}

func (e *PermissionConsentError) Error() string {
	return fmt.Sprintf("%s v%s asks for new permissions (%s): %s", e.PluginID, e.Version,
		strings.Join(e.Added, ", "), ErrPermissionConsentRequired.Error())
}

func (e *PermissionConsentError) Unwrap() error { return ErrPermissionConsentRequired }

// permissionsNeedingConsent is the set an update would newly GRANT: the
// permissions the manifest declares that the installed plugin has no row for,
// and that installGrantsPermission would grant. A permission that is inserted
// ungranted (ADR-0153 Decision 5, ADR-0198) widens nothing until a manager
// grants it on the settings page, so it needs no extra approval. A fresh
// install (installedBefore false) is approved by the install itself, and an
// unreadable permission list (prevErr) grants nothing at all.
func permissionsNeedingConsent(m *Manifest, previouslyDeclared map[string]bool, prevErr error, installedBefore bool) []string {
	if !installedBefore || prevErr != nil {
		return nil
	}
	var added []string
	for _, perm := range m.declaredPermissionRows() {
		if !previouslyDeclared[perm] && installGrantsPermission(m, perm, false) && !slices.Contains(added, perm) {
			added = append(added, perm)
		}
	}
	slices.Sort(added)
	return added
}

// consentCovers reports whether every permission in added was approved.
func consentCovers(added, approved []string) bool {
	for _, p := range added {
		if !slices.Contains(approved, p) {
			return false
		}
	}
	return true
}

// auditPermissionConsent records that a manager approved the added
// permissions of an update (ut-docs#8631). Best effort: the update has
// happened, so a failed audit write is logged, never turned into a failure.
func auditPermissionConsent(ctx context.Context, db *sql.DB, pluginID, from, to string, added []string, preApproved bool) {
	err := data.NewPluginRepo(db).InsertAudit(ctx, nil, "plugin_update_permissions_approved", pluginID, map[string]any{
		"from_version": from,
		"to_version":   to,
		"permissions":  added,
		"source":       map[bool]string{true: "main_till", false: "manager"}[preApproved],
	}, time.Now())
	if err != nil {
		logging.L().Warnf("audit permission consent for %s: %v", pluginID, err)
	}
}
