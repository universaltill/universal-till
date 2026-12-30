// ut-docs#4312: the ONE Android in-app update action, shared by every surface
// that starts it — the status-bar chip (base.html #sb-android-update-btn), the
// Settings form (settings.html #android-update-form) and the "Check for
// updates" result's button (update_api.go updateUnavailableHTML,
// [data-android-update-install]). Before this, each surface had its own copy
// of the flow, none knew about the others' download, and the check result was
// a link to the page the operator was already on.
//
// Two halves:
//
// 1. utAndroidUpdater.install(pin) — POST /api/update/android-install (the
//    server's gate: a manager session, or the manager PIN; refuses when the
//    till is already current), then window.AndroidKiosk.installUpdate(). The
//    bridge takes no URL — the native shell resolves the release APK itself —
//    so nothing here chooses what gets installed. Resolves to an outcome
//    string: started | needs_pin | wrong_pin | locked | failed | uptodate |
//    nobridge | busy (409: a sale/order is open, ut-docs#6551). Each surface maps it to its own translated data-* text.
//
// 2. window.utAndroidUpdate(state) — called BY the native shell
//    (MainActivity.reportUpdate, evaluateJavascript) on every transition and
//    once a second while downloading: {state: downloading|ready|downloaded|
//    installing|failed|closed, percent, error}. Re-broadcast as a `ut:android-update`
//    document event; utAndroidUpdater.text(el, state) turns it into the
//    element's own data-progress / data-downloading / data-installing /
//    data-retry / data-again text.
//
// ut-docs#4495: "closed" = Android's installer is no longer in front, or
// never came up, so the operator may tap to open it again. The shell reports
// it from MainActivity.onResume after it launched the installer; this file
// also synthesises it when "installing" gets no answer within
// INSTALLER_GRACE_MS, or when the page becomes visible again. The installer
// is a see-through dialog activity, so the WebView behind it never goes
// hidden and `visibilitychange` alone left the button disabled for ever.
//
// ut-docs#6551: two more shell states. `needs_permission` = Android has not
// allowed this app to install apps (the shell checked canRequestPackageInstalls
// before downloading); error "still_denied" = the manager came back from
// Android's settings with it still off. `permission_granted` = it is on now;
// the operator taps install again (never continued silently). The page asks
// the shell to open the system screen with
// AndroidKiosk.openInstallPermissionSettings() (no argument: the shell owns
// which screen and which package). The state is kept in sessionStorage so
// the Settings page, reached by the status chip, can show the guidance.
//
// ut-docs#6551: `downloaded` = the nightly pre-download finished and passed
// the shell's check; nothing is installing. The text is "Update vX ready — tap
// to install" and one tap installs. The shell does not push it on a page load
// (the chip may render after the event), so announceReady() asks it once via
// AndroidKiosk.updateReady() (a bare boolean) and replays the state.
//
// Deferred shell-head script (httpx.HeadAssets): loaded once per document,
// survives boosted navigations; a no-op on any till without the bridge.
(function () {
  'use strict';
  var last = null;
  var lastAt = 0;
  var graceTimer = null;
  // Android's installer is on screen within a second or two when it comes
  // up at all. Past this, offer to open it again: if it IS up (its staging
  // or Play Protect scan can take a while on a big APK), it covers the page,
  // so a re-enabled button behind it is harmless.
  var INSTALLER_GRACE_MS = 12000;

  function closed() {
    window.utAndroidUpdate({ state: 'closed', percent: null, error: null });
  }

  var PERM_KEY = 'utAndroidNeedsPermission';
  function rememberPermission(state) {
    try {
      if (state.state === 'needs_permission') {
        sessionStorage.setItem(PERM_KEY, state.error === 'still_denied' ? 'denied' : '1');
      } else {
        sessionStorage.removeItem(PERM_KEY);
      }
    } catch (e) { /* storage blocked: the live event still works */ }
  }

  window.utAndroidUpdate = function (state) {
    if (!state || typeof state !== 'object') return;
    last = state;
    rememberPermission(state);
    lastAt = Date.now();
    clearTimeout(graceTimer);
    if (state.state === 'installing') {
      graceTimer = setTimeout(function () { if (last === state) closed(); }, INSTALLER_GRACE_MS);
    }
    try {
      document.dispatchEvent(new CustomEvent('ut:android-update', { detail: state }));
    } catch (e) { /* very old WebView: progress is cosmetic */ }
  };

  // A download is running when the shell reported "downloading" within the
  // last few seconds (it reports every second while it does).
  function busy() {
    return !!last && last.state === 'downloading' && Date.now() - lastAt < 5000;
  }

  function install(pin) {
    if (busy()) {
      // A second tap during a download must not restart it (the shell would
      // not either — this just skips a pointless network round trip).
      return Promise.resolve('started');
    }
    return fetch('/api/update/android-install', {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams(pin ? { manager_pin: pin } : {}).toString()
    }).then(function (res) {
      // 403: this caller needs the PIN (a cashier, or a self-order kiosk where
      // the session is not trusted), or the PIN given was wrong.
      if (res.status === 403) return pin ? 'wrong_pin' : 'needs_pin';
      if (res.status === 429) return 'locked';
      // ut-docs#6551: a sale, self-order or table order (or a shift close) is
      // open; installing restarts the app and would lose it.
      if (res.status === 409) return 'busy';
      if (!res.ok) return 'failed';
      // ut-docs#1545: a 200 is NOT "go ahead and download". The endpoint's
      // freshness re-check answers { data: { already_current: true } } with
      // status 200 (the { data, error } envelope), because the template's
      // `updateavailable` comes from a check up to 24h stale. Treating any 200
      // as authorisation downloaded the running build again.
      return res.json().catch(function () { return {}; }).then(function (payload) {
        var data = payload && payload.data;
        if (data && data.already_current) return 'uptodate';
        if (window.AndroidKiosk && window.AndroidKiosk.installUpdate) {
          window.AndroidKiosk.installUpdate();
          return 'started';
        }
        return 'nobridge';
      });
    }).catch(function () { return 'failed'; });
  }

  // The element's own translated text for a native state. Progress strings are
  // Go-style ("Downloading update… %d%%") so guard-i18n checks their verbs.
  function text(el, s) {
    if (!el || !s) return '';
    var attr = function (k) { return el.getAttribute('data-' + k) || ''; };
    if (s.state === 'permission_granted') return attr('allowgranted');
    if (s.state === 'needs_permission') return s.error === 'still_denied' ? attr('allowdenied') : '';
    if (s.state === 'failed') return attr('retry');
    if (s.state === 'closed') return attr('again') || attr('retry');
    // Downloaded, but a sale was open when it wanted to install.
    if (s.state === 'downloaded' && s.error === 'busy' && attr('busy')) return attr('busy');
    if (s.state === 'downloaded') return attr('downloaded') || attr('again') || attr('retry');
    if (s.state === 'ready' || s.state === 'installing') return attr('installing');
    if (typeof s.percent === 'number' && attr('progress')) {
      return attr('progress').replace('%d', String(s.percent)).replace('%%', '%');
    }
    return attr('downloading');
  }

  // Opens Android's "install unknown apps" screen for this app, via the shell.
  function openPermissionSettings() {
    if (window.AndroidKiosk && window.AndroidKiosk.openInstallPermissionSettings) {
      window.AndroidKiosk.openInstallPermissionSettings();
      return true;
    }
    return false;
  }

  window.utAndroidUpdater = {
    install: install,
    openPermissionSettings: openPermissionSettings,
    clearPermission: function () {
      try { sessionStorage.removeItem(PERM_KEY); } catch (e) { /* ignore */ }
    },
    // The remembered needs_permission state, re-checked against the shell:
    // permission granted outside the app (Android settings, adb) clears it.
    pendingPermission: function () {
      var v = null;
      try { v = sessionStorage.getItem(PERM_KEY); } catch (e) { return null; }
      if (v && window.AndroidKiosk && window.AndroidKiosk.canInstallPackages && window.AndroidKiosk.canInstallPackages()) {
        try { sessionStorage.removeItem(PERM_KEY); } catch (e2) { /* ignore */ }
        return null;
      }
      return v;
    },
    text: text,
    busy: busy,
    state: function () { return last; }
  };

  // The "Check for updates" result's button. On /settings the install form is
  // usually on the page already: drive IT, so the PIN prompt and messages are
  // the form's own. The form is absent when the page rendered before the check
  // found this update (its render-time `updateavailable` was false), so then
  // run the same flow here, on the button itself.
  document.addEventListener('click', function (e) {
    var b = e.target && e.target.closest && e.target.closest('[data-android-update-install]');
    if (!b) return;
    e.preventDefault();
    var form = document.getElementById('android-update-form');
    if (form) {
      form.scrollIntoView({ block: 'center' });
      if (form.requestSubmit) { form.requestSubmit(); } else { form.dispatchEvent(new Event('submit', { cancelable: true })); }
      return;
    }
    b.disabled = true;
    if (!b.hasAttribute('data-orig-label')) { b.setAttribute('data-orig-label', b.textContent); }
    b.textContent = b.getAttribute('data-downloading') || '';
    install('').then(function (outcome) {
      if (outcome === 'started') return; // progress arrives via the event below
      if (outcome === 'needs_pin' || outcome === 'wrong_pin') {
        // Reload Settings so the PIN form renders (the check has updated the
        // server's cache by now). Same path: assigning the same URL would be a
        // fragment-only no-op, so reload explicitly.
        if (window.location.pathname === '/settings') {
          window.location.hash = 'android-update';
          window.location.reload();
        } else {
          window.location.href = '/settings#android-update';
        }
        return;
      }
      b.disabled = false;
      var key = { locked: 'locked', uptodate: 'uptodate', nobridge: 'nobridge', busy: 'busy' }[outcome] || 'failed';
      b.textContent = b.getAttribute('data-' + key) || '';
    });
  });

  // The first-boot wizard's button (setupAndroidInstallHTML): no manager and so
  // no PIN exists yet, and /settings is not reachable, so it runs the native
  // installer directly and shows its progress in place.
  document.addEventListener('click', function (e) {
    var near = function (sel) { return e.target && e.target.closest && e.target.closest(sel); };
    if (near('[data-android-setup-open]')) { openPermissionSettings(); return; }
    var b = near('[data-android-setup-install]');
    if (!b || busy()) return;
    var box = b.closest('[data-android-setup-update]');
    var msg = box.querySelector('[data-android-setup-msg]');
    if (!window.AndroidKiosk || !window.AndroidKiosk.installUpdate) {
      msg.textContent = box.getAttribute('data-nobridge') || '';
      return;
    }
    b.disabled = true;
    box.querySelector('[data-android-setup-allow]').hidden = true;
    msg.textContent = box.getAttribute('data-downloading') || '';
    window.AndroidKiosk.installUpdate();
  });

  document.addEventListener('ut:android-update', function (e) {
    var box = document.querySelector('[data-android-setup-update]');
    var s = e.detail || {};
    if (!box) return;
    var b = box.querySelector('[data-android-setup-install]');
    var allow = box.querySelector('[data-android-setup-allow]');
    allow.hidden = s.state !== 'needs_permission';
    if (s.state === 'permission_granted') { b.disabled = false; b.click(); return; }
    b.disabled = s.state === 'downloading' || s.state === 'ready' || s.state === 'installing';
    box.querySelector('[data-android-setup-msg]').textContent = text(box, s);
  });

  document.addEventListener('ut:android-update', function (e) {
    var s = e.detail;
    var buttons = document.querySelectorAll('[data-android-update-install]');
    if (s.state === 'needs_permission' || s.state === 'permission_granted') {
      // The guidance lives in Settings' #android-update form: the check
      // result's button re-enables and gets its own label back (the click
      // had set "Downloading update...").
      for (var j = 0; j < buttons.length; j++) {
        buttons[j].disabled = false;
        if (buttons[j].hasAttribute('data-orig-label')) { buttons[j].textContent = buttons[j].getAttribute('data-orig-label'); }
      }
      // Settings rendered before the check found the update: no form, so no
      // panel. Reload on the section so it renders and shows the guidance.
      if (s.state === 'needs_permission' && window.location.pathname === '/settings' && !document.getElementById('android-update-form')) {
        window.location.hash = 'android-update';
        window.location.reload();
      }
      return;
    }
    for (var i = 0; i < buttons.length; i++) {
      buttons[i].textContent = text(buttons[i], s);
      // Failed, closed or downloaded: tap to (re)try. Otherwise it stays disabled
      // while the download runs and the installer opens.
      buttons[i].disabled = s.state !== 'failed' && s.state !== 'closed' && s.state !== 'downloaded';
    }
  });

  // ut-docs#6551: replay "downloaded" for a chip that rendered after the
  // shell's event (page load, boosted navigation). Asks the shell a yes/no
  // question only; takes no focus and does not scroll.
  function announceReady() {
    try {
      if (busy() || (last && last.state !== 'downloaded')) return;
      if (window.AndroidKiosk && window.AndroidKiosk.updateReady && window.AndroidKiosk.updateReady()) {
        window.utAndroidUpdate({ state: 'downloaded', percent: 100, error: null });
      }
    } catch (e) { /* no bridge, or an older shell: nothing to announce */ }
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', announceReady);
  } else {
    announceReady();
  }
  document.addEventListener('htmx:afterSettle', function () { setTimeout(announceReady, 0); });

  // Back from Android's installer (or from its "allow this app to install
  // apps" settings, on the first install of a build): the operator may have
  // cancelled. One "closed" report re-enables every surface the same way.
  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState !== 'visible' || !last) return;
    if (last.state === 'installing' || last.state === 'ready') closed();
  });

  // ut-docs#9054: what a night update still needs from Android. Every
  // [data-night-update] block (first setup, the one-time notice, Settings) is
  // filled from the shell's nightUpdateState(): needs_reopen, needs_install,
  // ready, unsupported, or "" in a store build. Nothing here on other platforms.
  function nightState() {
    try { return window.AndroidKiosk.nightUpdateState() || ''; } catch (e) { return ''; }
  }

  function nightPaint(box, state) {
    var needs = state === 'needs_reopen' || state === 'needs_install';
    var was = box.getAttribute('data-night-state');
    if (was === state) return;
    box.setAttribute('data-night-state', state);
    // The one-time notice opens only while something is missing; Settings always says how it stands.
    if (!box.hasAttribute('data-step')) box.hidden = !state || (box.id === 'night-update-notice' && !needs && !was);
    var msg = box.querySelector('[data-night-message]');
    msg.textContent = msg.getAttribute('data-' + state) || '';
    box.querySelector('[data-night-open]').hidden = !needs;
    var grey = box.querySelector('[data-night-grey]');
    grey.hidden = state !== 'needs_reopen' || !window.AndroidKiosk.openAppInfo;
    var later = box.querySelector('[data-night-later]');
    if (later) {
      later.textContent = later.getAttribute(needs ? 'data-later' : 'data-done');
      later.classList.toggle('primary', !needs);
      later.classList.toggle('secondary', needs);
    }
  }

  function nightRefresh() {
    var state = nightState();
    if (!state) return;
    document.querySelectorAll('[data-night-update]').forEach(function (box) { nightPaint(box, state); });
    var mount = document.getElementById('night-update-mount');
    if (!mount || mount.hasAttribute('data-asked') || !/^needs_/.test(state) || !window.htmx || location.pathname === '/') return;
    mount.setAttribute('data-asked', '');
    window.htmx.ajax('GET', '/ui/night-update-notice', { target: mount, swap: 'innerHTML' });
  }

  var nightOpened = false;
  document.addEventListener('click', function (e) {
    var b = e.target && e.target.closest && e.target.closest('[data-night-open], [data-night-info]');
    if (!b) return;
    var k = window.AndroidKiosk || {};
    if (b.hasAttribute('data-night-info')) {
      if (k.openAppInfo) k.openAppInfo();
    } else if (nightState() === 'needs_reopen') {
      nightOpened = true;
      if (k.openReopenSettings) k.openReopenSettings();
    } else if (k.openInstallPermissionSettings) {
      k.openInstallPermissionSettings();
    }
  });

  if (window.AndroidKiosk && typeof window.AndroidKiosk.nightUpdateState === 'function') {
    if (document.readyState === 'complete') nightRefresh();
    else window.addEventListener('load', nightRefresh);
    window.addEventListener('pageshow', nightRefresh);
    document.addEventListener('htmx:afterSettle', nightRefresh);
    document.addEventListener('visibilitychange', function () {
      if (document.hidden) return;
      nightRefresh();
      // Back from Android and still off: most likely the switch was grey.
      if (nightOpened && nightState() === 'needs_reopen') {
        document.querySelectorAll('[data-night-grey]').forEach(function (d) { d.open = true; });
      }
      nightOpened = false;
    });
    // Beside another app (split screen) the page never goes hidden, and Android
    // can answer a moment late after the switch.
    setInterval(function () { if (!document.hidden && document.querySelector('[data-night-update]')) nightRefresh(); }, 2000);
  }
})();
