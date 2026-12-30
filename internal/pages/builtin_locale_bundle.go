package pages

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/localetag"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// ut-docs#5479 (ADR-0160 §6): Weblate's approved strings reach a till as a
// signed first-party language bundle for EVERY language, including the ones
// compiled into the binary (ar, en, fa, tr). The Language card and the setup
// wizard only offer catalog languages the till does not have, so a till on a
// built-in language never downloaded its bundle; this installs it. The bundle
// is a layer on top of the built-in file (config.I18n: a bundle generated
// after this binary's build date wins, a key it omits falls back to the
// built-in file, then English), so nothing here is needed to render: offline,
// unpublished, or failed, the embedded file stays and the till reads as
// before. Later versions are kept current by the existing language-pack
// auto-update (plugin_update_scheduler.go).

const (
	// KeyBuiltinBundleChecked records the last time the bundle for the shop's
	// built-in language was looked up (format below), so a language with
	// no published bundle (or an offline till) costs at most one catalog
	// look-up a day instead of one per scheduler tick.
	keyBuiltinBundleChecked     = "i18n.builtin_bundle_checked"
	builtinBundleRecheck        = 24 * time.Hour
	builtinBundleAttemptTimeout = 60 * time.Second
	firstPartyLanguagePfx       = plugins.FirstPartyIDPrefix + "language-"
)

// builtinBundleSpec is the language spec to queue for the shop locale, or
// false when it is not a built-in language (setup's country flow and the
// Language card already handle those) or is not a plain language subtag.
func builtinBundleSpec(locale string) (basePluginSpec, bool) {
	lang := baseLang(strings.TrimSpace(locale))
	if !isLanguageSubtag(lang) || !coreBundlesLanguage(lang) {
		return basePluginSpec{}, false
	}
	spec := basePluginSpec{CanonicalType: "language", Locale: lang}
	if tag := localetag.Normalize(strings.TrimSpace(locale)); tag != lang && isPlausibleLocale(tag) {
		spec.Prefer = tag // "ar-QA": the ar-qa bundle when published, else ar
	}
	return spec, true
}

// hasFirstPartyBundle reports whether the first-party language bundle of
// exactly this tag (id <first-party prefix>language-<tag>) is installed. An
// installed ar-qa bundle is not the ar one (ut-docs#8880).
func hasFirstPartyBundle(installedIDs []string, tag string) bool {
	return slices.ContainsFunc(installedIDs, func(id string) bool { return strings.EqualFold(id, firstPartyLanguagePfx+tag) })
}

// builtinBundleInstallFn is indirected for tests.
var builtinBundleInstallFn = resolveAndInstallBasePluginWith

// builtinBundleAccept takes only Universal Till's own listings (an unattended
// install never takes a third-party pack for a built-in language) that carry
// the shop's regional tag or, while wantBase, the plain language. A pack for
// another region would add a language the shop is not using (ut-docs#8880).
func builtinBundleAccept(spec basePluginSpec, wantBase bool) func(*marketplace.PluginSummary) bool {
	return func(p *marketplace.PluginSummary) bool {
		if !strings.EqualFold(p.TrustTier, "official") {
			return false
		}
		return (spec.Prefer != "" && listsExactLocale(p.AvailableLocales, spec.Prefer)) ||
			(wantBase && listsExactLocale(p.AvailableLocales, spec.Locale))
	}
}

// The marker (keyBuiltinBundleChecked) is "<shop tag>@<state>": "done" once
// that tag's bundle arrived (after that the till never reinstalls it by
// itself: a manager who removed it keeps it removed, and only the
// language-pack auto-update touches it), else the unix seconds of the last
// look-up, prefixed "base:" when the plain language's bundle has arrived and
// only the regional one is still being looked for ("base:done": both have).
const (
	builtinBundleDone    = "done"
	builtinBundleHasBase = "base:"
)

// installBuiltinLocaleBundle installs the first-party bundle for the shop's
// built-in language (its region's when published, else the plain language's)
// when none is installed. Main/standalone till only (a joined till takes the
// language from its main till, ut-docs#2998), online only, no pending-list
// entry (so no Settings chip: the language already works), and an answer that
// did not bring the wanted bundle is asked again only after a day. A failed
// or offline attempt is retried on the next tick.
func installBuiltinLocaleBundle(ctx context.Context, d *common.Deps, now time.Time) {
	if d.NetReach != nil && d.NetReach.Status() == netreach.Unreachable {
		return
	}
	locale, _, err := d.Settings.Get(ctx, "store.locale")
	if err != nil {
		return
	}
	spec, ok := builtinBundleSpec(locale)
	if !ok {
		return
	}
	target := spec.Locale
	if spec.Prefer != "" {
		target = spec.Prefer
	}
	hadBase := false
	if raw, _, err := d.Settings.Get(ctx, keyBuiltinBundleChecked); err == nil {
		tag, state, _ := strings.Cut(strings.TrimSpace(raw), "@")
		ts, prefixed := strings.CutPrefix(state, builtinBundleHasBase)
		hadBase = baseLang(tag) == spec.Locale && (prefixed || (tag == spec.Locale && state == builtinBundleDone))
		if tag == target {
			if ts == builtinBundleDone {
				return
			}
			if sec, perr := strconv.ParseInt(ts, 10, 64); perr == nil && now.Sub(time.Unix(sec, 0)) < builtinBundleRecheck {
				return
			}
		}
	}
	installed := func() (ids []string, ok bool) {
		rows, err := data.NewPluginRepo(d.Db).ListInstalledPlugins(ctx)
		if err != nil {
			return nil, false
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		return ids, true
	}
	ids, ok := installed()
	if !ok {
		return
	}
	mark := func(v string) {
		// settings-write:allow local look-up throttle for this main till only (the scheduler skips a replica); nothing shop-wide to send
		if err := d.Settings.Set(ctx, keyBuiltinBundleChecked, target+"@"+v); err != nil {
			logging.L().Warnf("builtin locale bundle: record check: %v", err)
		}
	}
	// done is the marker state once target has arrived; "base:done" keeps
	// that the plain bundle arrived too, for a later switch to it.
	done := func(base bool) string {
		if base && target != spec.Locale {
			return builtinBundleHasBase + builtinBundleDone
		}
		return builtinBundleDone
	}
	hadBase = hadBase || hasFirstPartyBundle(ids, spec.Locale)
	if hasFirstPartyBundle(ids, target) {
		mark(done(hadBase))
		return
	}
	if hadBase && target == spec.Locale {
		mark(builtinBundleDone) // it arrived once and was removed: stays removed
		return
	}
	actx, cancel := context.WithTimeout(ctx, builtinBundleAttemptTimeout)
	defer cancel()
	if err := builtinBundleInstallFn(actx, d, spec, builtinBundleAccept(spec, !hadBase)); err != nil {
		logging.L().Warnf("builtin locale bundle: %s: %v (the built-in file stays in use)", target, err)
		return
	}
	state := strconv.FormatInt(now.Unix(), 10)
	if ids, ok := installed(); ok {
		switch {
		case hasFirstPartyBundle(ids, target):
			state = done(hadBase || hasFirstPartyBundle(ids, spec.Locale))
		case hadBase || hasFirstPartyBundle(ids, spec.Locale):
			state = builtinBundleHasBase + state
		}
	}
	mark(state)
}
