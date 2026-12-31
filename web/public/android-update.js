// ut-docs#4312: the ONE Android in-app update action. The update popup
// (update-progress.js) starts it and shows what the shell reports.
//
// Two halves:
//
// 1. utAndroidUpdater.install(pin) — POST /api/update/android-install (the
//    server's gate: a manager session, or the manager PIN; refuses when the
//    till is already current), then window.AndroidKiosk.installUpdate(). The
//    bridge takes no URL — the native shell resolves the release APK itself —
//    so nothing here chooses what gets installed. Resolves to an outcome
//    string: started | needs_pin | wrong_pin | locked | failed | uptodate |
//    nobridge | busy (409: a sale/order is open, ut-docs#6551). The popup has the words.
//
// 2. window.utAndroidUpdate(state) — called BY the native shell
//    (MainActivity.reportUpdate, evaluateJavascript) on every transition and
//    once a second while downloading: {state: downloading|ready|downloaded|
//    installing|failed|closed, percent, error}. Re-broadcast as a `ut:android-update`
//    document event for the popup.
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
// Android's settings with it still off. `permission_granted` = it is on now,
// and the popup goes on. The page asks the shell to open the system screen with
// AndroidKiosk.openInstallPermissionSettings() (no argument: the shell owns
// which screen and which package). `downloaded` = the nightly pre-download
// finished and passed the shell's check; nothing is installing.
//
// Deferred shell-head script (httpx.HeadAssets): loaded once per document,
// survives boosted navigations; a no-op on any till without the bridge.
(function () {
  'use strict';
  var last = null;
  var lastAt = 0;
  var graceTimer = null;
  var stopped = false;
  // Android's installer is on screen within a second or two when it comes
  // up at all. Past this, offer to open it again: if it IS up (its staging
  // or Play Protect scan can take a while on a big APK), it covers the page,
  // so a re-enabled button behind it is harmless.
  var INSTALLER_GRACE_MS = 12000;

  // why 'timer': only time has passed, nobody saw the installer go.
  function closed(why) {
    window.utAndroidUpdate({ state: 'closed', percent: null, error: why || null });
  }

  window.utAndroidUpdate = function (state) {
    if (!state || typeof state !== 'object') return;
    last = state;
    lastAt = Date.now();
    clearTimeout(graceTimer);
    if (state.state === 'installing') {
      graceTimer = setTimeout(function () { if (last === state) closed('timer'); }, INSTALLER_GRACE_MS);
    }
    try {
      document.dispatchEvent(new CustomEvent('ut:android-update', { detail: state }));
    } catch (e) { /* very old WebView: progress is cosmetic */ }
  };

  // A download is running when the shell reported "downloading" within the
  // last few seconds (it reports every second while it does).
  function busy() {
    return !stopped && !!last && last.state === 'downloading' && Date.now() - lastAt < 5000;
  }

  function install(pin) {
    if (busy()) {
      // A second tap during a download must not restart it (the shell would
      // not either — this just skips a pointless network round trip).
      return Promise.resolve('started');
    }
    stopped = false;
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
    busy: busy,
    // "Stop, update later": the next press asks the till again, even while
    // the shell still downloads.
    stopped: function () { last = null; stopped = true; },
    state: function () { return last; }
  };

  // Back from Android's installer (or from its "allow this app to install
  // apps" settings, on the first install of a build): the operator may have
  // cancelled. One "closed" report tells the popup.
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
