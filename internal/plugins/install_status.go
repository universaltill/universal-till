package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

type InstallLifecycleState string

const (
	InstallStateRequested   InstallLifecycleState = "requested"
	InstallStateDownloading InstallLifecycleState = "downloading"
	InstallStateInstalling  InstallLifecycleState = "installing"
	InstallStateActive      InstallLifecycleState = "active"
	InstallStateFailed      InstallLifecycleState = "failed"
)

type InstallStatusRecord struct {
	ListingID      string                `json:"listing_id"`
	PluginID       string                `json:"plugin_id,omitempty"`
	PluginName     string                `json:"plugin_name,omitempty"`
	TargetVersion  string                `json:"target_version,omitempty"`
	CurrentVersion string                `json:"current_version,omitempty"`
	State          InstallLifecycleState `json:"state"`
	MessageKey     string                `json:"message_key,omitempty"`
	Retryable      bool                  `json:"retryable,omitempty"`
	UpdatedAt      string                `json:"updated_at"`
}

type InstallFailure struct {
	MessageKey string
	Message    string
	Retryable  bool
	// Status is the HTTP status the store download handler answers with; set
	// only by MarketplaceCodeFailure and artifactFailure (zero elsewhere).
	Status int
}

// InstallStatusStore keeps the marketplace installer's bookkeeping — one
// record per listing — in the plugin_install_status table (migration 007
// moved them out of the settings KV store).
type InstallStatusStore struct {
	repo *data.InstallStatusRepo
}

func NewInstallStatusStore(db *sql.DB) *InstallStatusStore {
	return &InstallStatusStore{repo: data.NewInstallStatusRepo(db)}
}

func recordFromRow(row data.InstallStatusRow) InstallStatusRecord {
	return InstallStatusRecord{
		ListingID:      row.ListingID,
		PluginID:       row.PluginID,
		PluginName:     row.PluginName,
		TargetVersion:  row.TargetVersion,
		CurrentVersion: row.CurrentVersion,
		State:          InstallLifecycleState(row.State),
		MessageKey:     row.MessageKey,
		Retryable:      row.Retryable,
		UpdatedAt:      row.UpdatedAt,
	}
}

func (s *InstallStatusStore) Save(ctx context.Context, record InstallStatusRecord) error {
	record.ListingID = strings.TrimSpace(record.ListingID)
	if s == nil || s.repo == nil || record.ListingID == "" {
		return nil
	}
	record.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return s.repo.Upsert(ctx, data.InstallStatusRow{
		ListingID:      record.ListingID,
		PluginID:       record.PluginID,
		PluginName:     record.PluginName,
		TargetVersion:  record.TargetVersion,
		CurrentVersion: record.CurrentVersion,
		State:          string(record.State),
		MessageKey:     record.MessageKey,
		Retryable:      record.Retryable,
		UpdatedAt:      record.UpdatedAt,
	})
}

func (s *InstallStatusStore) Get(ctx context.Context, listingID string) (InstallStatusRecord, bool, error) {
	if s == nil || s.repo == nil {
		return InstallStatusRecord{}, false, nil
	}
	row, ok, err := s.repo.Get(ctx, strings.TrimSpace(listingID))
	if err != nil || !ok {
		return InstallStatusRecord{}, ok, err
	}
	return recordFromRow(row), true, nil
}

func (s *InstallStatusStore) List(ctx context.Context) (map[string]InstallStatusRecord, error) {
	if s == nil || s.repo == nil {
		return map[string]InstallStatusRecord{}, nil
	}
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	result := make(map[string]InstallStatusRecord, len(rows))
	for _, row := range rows {
		result[row.ListingID] = recordFromRow(row)
	}
	return result, nil
}

// ClearForPlugin removes install-status records that refer to the given plugin
// ID (records are keyed by listing ID, so match on the stored PluginID). Called
// on uninstall so the plugins page doesn't keep showing a stale "active" state.
func (s *InstallStatusStore) ClearForPlugin(ctx context.Context, pluginID string) error {
	pluginID = strings.TrimSpace(pluginID)
	if s == nil || s.repo == nil || pluginID == "" {
		return nil
	}
	return s.repo.DeleteForPlugin(ctx, pluginID)
}

// DeleteListing removes one listing's record only while it still names
// pluginID (the sync re-keys a relisted plugin's record, ut-docs#7034). Unlike
// ClearForPlugin it never touches another listing's record for the plugin.
func (s *InstallStatusStore) DeleteListing(ctx context.Context, listingID, pluginID string) error {
	listingID, pluginID = strings.TrimSpace(listingID), strings.TrimSpace(pluginID)
	if s == nil || s.repo == nil || listingID == "" || pluginID == "" {
		return nil
	}
	return s.repo.DeleteForListing(ctx, listingID, pluginID)
}

// MarketplaceCodeFailure maps a marketplace.APIError code (found with
// errors.As through any "%w" wrapper) to the till's actionable, non-retryable
// message, and the HTTP status the store download handler answers with. It is
// the one table for these codes (ut-docs#3541), shared by ClassifyInstallError
// and the store download handler. The till-auth codes answer 403, never 401,
// so the UI doesn't read it as the operator's own login expiring.
//
// hasOwner says whether the till's store has an owner (the cloud-auth chip's
// storeHasOwner, which prefers the cloud's own `claimed` signal and only
// infers from the cached plan when the till was never told, ut-docs#3532): an
// unclaimed till whose credential the cloud rejects is told to register as a
// new store, not to pair (ut-docs#5187).
func MarketplaceCodeFailure(err error, hasOwner bool) (InstallFailure, bool) {
	var apiErr *marketplace.APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return InstallFailure{}, false
	}
	switch apiErr.Code {
	case "not_entitled": // ut-docs#673: paid/unapproved listing
		return InstallFailure{MessageKey: "plugins.install.error.not_entitled", Message: "This plugin needs approval before it can be installed.", Status: http.StatusForbidden}, true
	case "listing_not_found": // ut-docs#703: stale catalog / removed listing
		return InstallFailure{MessageKey: "plugins.install.error.not_found", Message: "The selected plugin was not found in the catalog.", Status: http.StatusNotFound}, true
	case "registered_required": // ut-docs#704: anonymous till, registered-tier listing
		return InstallFailure{MessageKey: "plugins.install.error.registered_required", Message: "This plugin requires a claimed store account.", Status: http.StatusForbidden}, true
	case "store_auth_required": // paid plugin from a till that is not paired
		return InstallFailure{MessageKey: "plugins.install.error.pair_required", Message: "Pair this till with your shop to install this plugin.", Status: http.StatusForbidden}, true
	case "device_revoked": // till removed/replaced/moved from the shop (ut-docs#5187: data.reason)
		switch apiErr.Reason {
		case "replaced":
			return InstallFailure{MessageKey: "plugins.install.error.till_replaced", Message: "This till was replaced by another till in your shop.", Status: http.StatusForbidden}, true
		case "moved":
			return InstallFailure{MessageKey: "plugins.install.error.till_moved", Message: "This till was moved to another shop.", Status: http.StatusForbidden}, true
		}
		return InstallFailure{MessageKey: "plugins.install.error.till_removed", Message: "This till was removed from your shop.", Status: http.StatusForbidden}, true
	case "bundle_unavailable": // ut-docs#7996: token issuance, no stored file
		return InstallFailure{MessageKey: "plugins.install.error.bundle_unavailable", Message: msgBundleUnavailable, Status: http.StatusNotFound}, true
	case "bundle_invalid": // ut-docs#7996: stored copy fails the cloud's own check
		// The token endpoint also answers bundle_invalid for an architecture
		// mismatch (ut-cloud ErrIncompatibleArch): not damage, not support.
		if m := strings.ToLower(apiErr.Message); strings.Contains(m, "architecture") || strings.Contains(m, "incompatible") {
			return InstallFailure{MessageKey: "plugins.install.error.incompatible", Message: "This plugin is not compatible with this till.", Status: http.StatusUnprocessableEntity}, true
		}
		return InstallFailure{MessageKey: "plugins.install.error.bundle_invalid", Message: msgBundleInvalid, Status: http.StatusUnprocessableEntity}, true
	case "service_unavailable": // ut-cloud writeCountryRefused: country not served
		return InstallFailure{MessageKey: "plugins.install.error.service_unavailable", Message: "Plugin downloads are not available for this shop.", Status: http.StatusForbidden}, true
	case "unauthorized", "token_retired":
		if !hasOwner {
			return InstallFailure{MessageKey: "plugins.install.error.register_new", Message: "Reconnect this till in Settings → Tills & devices → Shop and sync.", Status: http.StatusForbidden}, true
		}
		return InstallFailure{MessageKey: "plugins.install.error.pair_again", Message: "Pair this till with your shop again.", Status: http.StatusForbidden}, true
	case "device_mismatch":
		return InstallFailure{MessageKey: "plugins.install.error.pair_again", Message: "Pair this till with your shop again.", Status: http.StatusForbidden}, true
	}
	return InstallFailure{}, false
}

const (
	msgBundleUnavailable   = "The marketplace has no file to download for this plugin version, so pressing Download again won't help. Contact support; selling is not affected."
	msgBundleInvalid       = "The marketplace's copy of this plugin version is damaged, so pressing Download again won't help. Contact support; selling is not affected."
	msgDownloadUnavailable = "The marketplace can't send downloads right now. Press Download again later; selling is not affected."
	msgDownloadFailed      = "The download didn't finish. Press Download again; selling is not affected."
)

// artifactFailure classifies a non-2xx artifact GET (ut-docs#7996): a missing
// or damaged stored file is permanent, a server-side answer is "unavailable",
// anything else (bad token, bad request, unknown) a retryable failed download.
func artifactFailure(err error) (InstallFailure, bool) {
	var he *ArtifactHTTPError
	if !errors.As(err, &he) || he == nil {
		return InstallFailure{}, false
	}
	switch {
	case he.Code == "bundle_unavailable":
		return InstallFailure{MessageKey: "plugins.install.error.bundle_unavailable", Message: msgBundleUnavailable, Status: http.StatusNotFound}, true
	case he.Code == "bundle_invalid":
		return InstallFailure{MessageKey: "plugins.install.error.bundle_invalid", Message: msgBundleInvalid, Status: http.StatusUnprocessableEntity}, true
	case he.Code == "artifact_unavailable", he.Status >= 500, he.Status == http.StatusTooManyRequests, he.Status == http.StatusRequestTimeout:
		return InstallFailure{MessageKey: "plugins.install.error.download_unavailable", Message: msgDownloadUnavailable, Retryable: true, Status: http.StatusServiceUnavailable}, true
	}
	return InstallFailure{MessageKey: "plugins.install.error.download_failed", Message: msgDownloadFailed, Retryable: true}, true
}

// marketplaceUnreachable reports a transport-level failure reaching the
// marketplace (refused, DNS, timeout) found with errors.As through any "%w"
// wrapper. A caller cancel is not one, and *url.Error alone is not enough: it
// also wraps scheme/configuration errors. Mirrors netreach.networkDown.
func marketplaceUnreachable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// hasOwner is forwarded to MarketplaceCodeFailure.
func ClassifyInstallError(err error, hasOwner bool) InstallFailure {
	// ut-docs#673/#703/#3541: marketplace codes are typed errors (errors.As
	// through any "%w" wrapper) and none can succeed on retry.
	if f, ok := MarketplaceCodeFailure(err, hasOwner); ok {
		return f
	}

	// ut-docs#7996: the artifact GET's own answer, before the transport check.
	if f, ok := artifactFailure(err); ok {
		return f
	}

	// ADR-0194: the App Store build never installs code plugins.
	if errors.Is(err, ErrCodePluginRefused) {
		return InstallFailure{MessageKey: CodeInstallRefusedMsgID, Message: "This build of the app cannot install this plugin.", Retryable: false, Status: http.StatusForbidden}
	}

	// ADR-0169: a cloud-hosted plugin (type `channel`) can never run on a
	// till, so a retry can never succeed. Nothing is wrong with the till or
	// the plugin: the reason is neutral, never "not compatible" (ut-docs#7769).
	if errors.Is(err, ErrCloudHostedPlugin) {
		return InstallFailure{MessageKey: CloudOnlyMsgID, Message: "This plugin runs in the Universal Till cloud, not on this till.", Retryable: false, Status: http.StatusConflict}
	}
	if errors.Is(err, ErrTestOnlyPlugin) {
		return InstallFailure{MessageKey: "plugins.install.error.incompatible", Message: "This plugin is not compatible with this till.", Retryable: false}
	}

	// ADR-0280: a report plugin below Local Plus; a retry cannot help.
	if errors.Is(err, ErrReportNeedsPlan) {
		return InstallFailure{MessageKey: ReportNeedsPlanMsgID, Message: "Report plugins need the Local Plus plan or above.", Retryable: false, Status: http.StatusForbidden}
	}

	// ut-docs#3288: a retry helps only after the till is updated.
	if errors.Is(err, ErrTillTooOld) {
		return InstallFailure{MessageKey: TillTooOldMsgID, Message: "This plugin version needs a newer version of the till.", Retryable: false, Status: http.StatusConflict}
	}

	// ut-docs#8865: the installed version is newer than anything on offer.
	if errors.Is(err, ErrNoNewerRelease) {
		return InstallFailure{MessageKey: NoNewerReleaseMsgID, Message: "The marketplace has no newer version of this plugin for this till. The version you have stays installed.", Retryable: false, Status: http.StatusConflict}
	}

	// A min_pos_version that is not a version never becomes valid.
	if v, ok := BadMinTillValue(err); ok || errors.Is(err, ErrBadMinTill) {
		return InstallFailure{MessageKey: BadMinTillMsgID, Message: fmt.Sprintf("This plugin version gives its minimum till version as %q, which is not a version number.", v), Retryable: false, Status: http.StatusConflict}
	}

	// ut-docs#5658: a revoked release stays refused until another version is installed.
	if errors.Is(err, ErrRevokedRelease) {
		return InstallFailure{MessageKey: "plugins.install.error.revoked", Message: "The marketplace has withdrawn this plugin version, so it can't be installed. Install another version.", Retryable: false}
	}

	// ut-docs#8631: an update that asks for new permissions waits for a manager.
	if errors.Is(err, ErrPermissionConsentRequired) {
		return InstallFailure{MessageKey: "plugins.install.error.permissions_consent", Message: "This update asks for new permissions. A manager has to approve them first.", Retryable: false, Status: http.StatusConflict}
	}

	// ut-docs#6548: the till could not reach the marketplace at all.
	if marketplaceUnreachable(err) {
		return InstallFailure{MessageKey: "plugins.install.error.unreachable", Message: "Can't reach the plugin marketplace.", Retryable: true}
	}

	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	switch {
	case msg == "":
		return InstallFailure{MessageKey: "plugins.install.error.retryable", Message: "Install failed. You can retry.", Retryable: true}
	case strings.Contains(msg, "incompatible architecture"):
		return InstallFailure{MessageKey: "plugins.install.error.incompatible", Message: "This plugin is not compatible with this till.", Retryable: false}
	case strings.Contains(msg, "public key not configured"), strings.Contains(msg, "not configured"):
		return InstallFailure{MessageKey: "plugins.install.error.configuration", Message: "Marketplace installation is not configured.", Retryable: false}
	case strings.Contains(msg, "signature mismatch"), strings.Contains(msg, "artifact hash"), strings.Contains(msg, "verify manifest"), strings.Contains(msg, "manifest validation"), strings.Contains(msg, "executable not found"), strings.Contains(msg, "incomplete"):
		return InstallFailure{MessageKey: "plugins.install.error.invalid_package", Message: "The plugin package failed verification.", Retryable: false}
	// ut-docs#169: a payment entry key/label collision (with a built-in
	// tender, another installed plugin, or an uninstalled plugin's retained
	// tender row — see validatePaymentEntryKeys in manifest.go) is a
	// permanent failure: retrying with the same manifest always fails the
	// same way until the plugin author picks a different key/label. Scoped
	// to the true collision messages ("collides with"/"belongs to
	// plugin"/"is already provided by plugin"/"is already used by plugin")
	// — deliberately excludes the separate within-manifest-duplicate and
	// malformed-key validation errors, which stay on the generic retryable
	// default below (unrelated bug class, not this ticket's scope).
	case (strings.Contains(msg, "payment entry key") || strings.Contains(msg, "payment entry label")) &&
		(strings.Contains(msg, "collides with") || strings.Contains(msg, "belongs to plugin") ||
			strings.Contains(msg, "is already provided by plugin") || strings.Contains(msg, "is already used by plugin")):
		return InstallFailure{MessageKey: "plugins.install.error.payment_conflict", Message: "This plugin's payment key or label conflicts with an existing one.", Retryable: false}
	// ut-docs#472: a page entry key collision (validatePageEntryKeys in
	// manifest.go) is the same permanent-failure shape as the payment case
	// above — retrying the same manifest against the same till always
	// fails identically until the plugin author picks a different key.
	// Scoped to the true collision message ("is already provided by
	// plugin") so it doesn't also swallow the separate malformed-key
	// validation errors, which stay on the generic retryable default.
	case strings.Contains(msg, "page entry key") && strings.Contains(msg, "is already provided by plugin"):
		return InstallFailure{MessageKey: "plugins.install.error.page_conflict", Message: "This plugin's page key conflicts with an existing one.", Retryable: false}
	// ut-docs#499: a page entry route collision (validatePageEntryRoutes in
	// manifest.go) — same permanent-failure shape as the key case above, a
	// distinct namespace. Scoped to "page entry route" so it never matches
	// the key-collision message above.
	case strings.Contains(msg, "page entry route") && strings.Contains(msg, "is already provided by plugin"):
		return InstallFailure{MessageKey: "plugins.install.error.page_route_conflict", Message: "This plugin's page route conflicts with an existing one.", Retryable: false}
	default:
		return InstallFailure{MessageKey: "plugins.install.error.retryable", Message: "Install failed. You can retry.", Retryable: true}
	}
}
