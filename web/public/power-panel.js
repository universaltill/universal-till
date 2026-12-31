/* The rail's Power panel (next to Lock): restart or close the app, turn the
 * device off where the OS allows it. #power-panel (base.html) is a non-modal
 * <dialog> opened with .show() over the shared #ut-scrim (never the modal
 * API: it would make the status bar and Lock inert). The body is a
 * server-rendered fragment (GET /ui/power-panel, power_panel.html) that lists
 * only what this device can really do; every string rides in its data-t-*
 * attributes, so this file carries no user-facing text.
 *
 * Flow: type a manager PIN, tap an action, confirm in the till's own confirm
 * dialog (UT.confirm), POST /api/power/<action>. A refusal (a sale or payment
 * is open, a wrong PIN) shows inline with the server's own message. After an
 * accepted restart the page polls the restart status route and reloads. A
 * failed panel load shows the dialog's data-t-error string; a 401 (signed
 * out) reloads to the PIN pad. The update buttons open the one update popup
 * instead (update-progress.js), with the PIN typed here.
 */
(function () {
  'use strict';

  function dlg() { return document.getElementById('power-panel'); }
  var opener = null;

  document.addEventListener('click', function (e) {
    var b = e.target && e.target.closest && e.target.closest('[data-power-open]');
    if (!b) return;
    var d = dlg();
    if (!d) return;
    opener = b;
    // The fragment lands via htmx (the button's own hx-get); show the shell now.
    var body = document.getElementById('power-panel-body');
    if (body) body.replaceChildren();
    if (!d.open) d.show();
  }, true);

  // The fragment request failed (the till refused it, or is unreachable):
  // never leave an empty panel, say so with the dialog's own string.
  function fragmentFailed(e) {
    var t = e.detail && e.detail.target;
    if (!t || t.id !== 'power-panel-body') return;
    var d = dlg();
    var p = document.createElement('p');
    p.className = 'power-msg error';
    p.setAttribute('role', 'alert');
    p.setAttribute('data-testid', 'power-load-error');
    p.textContent = (d && d.getAttribute('data-t-error')) || '';
    t.replaceChildren(p);
  }
  document.addEventListener('htmx:responseError', fragmentFailed);
  document.addEventListener('htmx:sendError', fragmentFailed);

  document.addEventListener('htmx:afterSwap', function (e) {
    var t = e.detail && e.detail.target;
    if (!t || t.id !== 'power-panel-body') return;
    var pin = document.getElementById('power-pin');
    if (pin) { try { pin.focus({ preventScroll: true }); } catch (err) { /* focus only */ } }
  });

  document.addEventListener('close', function (e) {
    if (!e.target || e.target.id !== 'power-panel') return;
    var body = document.getElementById('power-panel-body');
    if (body) body.replaceChildren(); // never leave a typed PIN in a hidden DOM
    if (opener && opener.isConnected) { try { opener.focus({ preventScroll: true }); } catch (err) { /* focus only */ } }
    opener = null;
  }, true);

  function root() { return document.getElementById('power-panel-content'); }
  function msgEl() { return document.getElementById('power-msg'); }

  function say(text, kind) {
    var m = msgEl();
    if (!m) return;
    m.textContent = text;
    m.className = 'power-msg ' + (kind || '');
    var c = root(); // while something is under way: only a spinner and what is happening
    if (c) c.classList.toggle('is-working', kind === 'status' && c.getAttribute('aria-busy') === 'true');
    if (kind === 'error') m.setAttribute('role', 'alert'); else m.removeAttribute('role');
    if (text) m.scrollIntoView({ block: 'nearest' }); // a scrolled panel must not hide the answer
  }

  function waitForTill(slowText) {
    var tries = 0;
    function poll() {
      tries++;
      if (tries === 57) say(slowText, 'status');
      fetch('/api/settings/till-restart/status', { cache: 'no-store', credentials: 'same-origin' })
        .then(function (r) { if (!r.ok) { location.href = '/'; return null; } return r.json(); })
        .then(function (j) {
          if (j === null) return;
          if (j && j.data && j.data.restarting === false) {
            if (window.UT && UT.reload) UT.reload('till-restart'); else location.reload();
            return;
          }
          setTimeout(poll, 500);
        })
        .catch(function () { setTimeout(poll, 500); }); // the till is down: keep waiting
    }
    setTimeout(poll, 2500);
  }

  function run(btn) {
    var c = root();
    if (!c) return;
    var action = btn.getAttribute('data-power-action');
    var pinEl = document.getElementById('power-pin');
    var T = {
      pin: c.getAttribute('data-t-pin-required'),
      err: c.getAttribute('data-t-error'),
      restarting: c.getAttribute('data-t-restarting'),
      closing: c.getAttribute('data-t-closing'),
      closingNative: c.getAttribute('data-t-closing-native'),
      off: c.getAttribute('data-t-powering-off'),
      slow: c.getAttribute('data-t-slow'),
      closeStillOpen: c.getAttribute('data-t-close-still-open'),
      closeTryAgain: c.getAttribute('data-t-close-try-again')
    };
    if (pinEl && pinEl.value.trim() === '') {
      say(T.pin, 'error');
      pinEl.focus();
      return;
    }
    say('', '');
    var ask = (window.UT && typeof window.UT.confirm === 'function')
      ? window.UT.confirm(btn.getAttribute('data-confirm-q'), { opener: btn, ok: btn.getAttribute('data-confirm-ok') })
      : Promise.resolve(false); // no confirm dialog: never act unconfirmed
    ask.then(function (ok) {
      if (ok !== true) return;
      var old = c.querySelector('[data-power-old-error]');
      if (old) old.hidden = true; // the last try's reason: this try has its own answer (ut-docs#8849)
      var pin = pinEl ? pinEl.value : '';
      var buttons = c.querySelectorAll('[data-power-action]');
      buttons.forEach(function (x) { x.disabled = true; });
      // Shown at the press, before the till has answered.
      c.setAttribute('aria-busy', 'true'); say(c.getAttribute('data-t-working'), 'status');
      fetch('/api/power/' + encodeURIComponent(action), {
        method: 'POST', credentials: 'same-origin',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: new URLSearchParams({ manager_pin: pin }).toString()
      }).then(function (r) {
        // Signed out (an idle display board's narrowed session is revoked by
        // this request): reload, so the PIN pad asks for sign-in.
        if (r.status === 401) { location.reload(); return { ok: false, j: null, gone: true }; }
        return r.json().catch(function () { return null; }).then(function (j) { return { ok: r.ok, j: j }; });
      }).then(function (res) {
        if (res.gone) return;
        var d = res.ok && res.j && res.j.data;
        if (d) {
          if (pinEl) { pinEl.value = ''; pinEl.disabled = true; }
          c.setAttribute('aria-busy', 'true');
          if (d.restarting === true) { say(T.restarting, 'status'); waitForTill(T.slow); }
          else if (d.closing === true) {
            say(d.mechanism === 'native' ? T.closingNative : T.closing, 'status');
            if (action === 'close') setTimeout(function () {
              fetch('/healthz', { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
                if (!r.ok || !c.isConnected) return;
                c.removeAttribute('aria-busy');
                buttons.forEach(function (x) {
                  var closeButton = x.getAttribute('data-power-action') === 'close';
                  x.disabled = !closeButton;
                  if (closeButton) {
                    var label = x.querySelector('[data-power-label]');
                    if (label) label.textContent = T.closeTryAgain;
                  }
                });
                say(T.closeStillOpen, 'error');
              }).catch(function () {});
            }, 15_000);
          }
          else if (d.powering_off === true) { say(T.off, 'status'); }
          var m = msgEl(); if (m) m.focus();
          return;
        }
        c.removeAttribute('aria-busy');
        buttons.forEach(function (x) { x.disabled = false; });
        var e = res.j && res.j.error;
        if (pinEl) pinEl.value = ''; // never leave a manager PIN in the field
        say((e && e.message) || T.err, 'error');
        if (pinEl && e && (e.code === 'pin_required' || e.code === 'pin_invalid' || e.code === 'pin_not_authorized')) pinEl.focus();
      }).catch(function () {
        c.removeAttribute('aria-busy');
        buttons.forEach(function (x) { x.disabled = false; });
        if (pinEl) pinEl.value = '';
        say(T.err, 'error');
      });
    });
  }

  document.addEventListener('click', function (e) {
    var b = e.target && e.target.closest && e.target.closest('[data-power-action]');
    if (b && !b.disabled) run(b);
  });

  // Tablet keyboards often expose this as Enter, Go, or a tick key. Follow
  // the same close button path, including the till confirmation.
  document.addEventListener('keydown', function (e) {
    var pin = e.target && e.target.closest && e.target.closest('#power-pin');
    if (!pin || (e.key !== 'Enter' && e.key !== 'Go')) return;
    var close = document.querySelector('[data-power-action="close"]');
    if (!close || close.disabled) return;
    e.preventDefault();
    run(close);
  });
})();
