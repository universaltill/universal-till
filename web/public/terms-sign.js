/* The terms window (terms_sign.html, ADR-0289, ut-docs#9081). The server leads
 * every page of a manager here until one of the three buttons is pressed; this
 * file keeps the window in front and never lets it hang:
 *   - no key and no scan reaches anything but the window, the other popups,
 *     the status bar, Lock, Power and the on-screen keyboard. A scan never
 *     presses a button and leaves nothing in the name field;
 *   - a press shows a spinner and locks the buttons. No answer, a refusal or
 *     an error is said in the window and the buttons work again;
 *   - after Accept "Accepted, thank you" closes by itself to the page the person
 *     was on;
 *   - answered in another browser window: this one closes too.
 * Every text comes from the server.
 */
(function () {
  'use strict';
  var win = document.getElementById('terms-sign-window');
  if (!win) return;
  var form = document.getElementById('terms-sign-form');
  var SIGNED_MS = 3500, LEAVE_MS = 10000, SCAN_GAP_MS = 50, SCAN_MIN = 4;
  var busy = false, leaving = false, stuck = 0, pressed = null, lost = false;

  function msg() { return document.getElementById('terms-sign-msg'); }
  function t(name) { return win.getAttribute('data-t-' + name) || ''; }
  function home() {
    var h = document.getElementById('terms-sign-title');
    if (h) h.focus({ preventScroll: true });
  }
  function nextLink() { return win.querySelector('[data-terms-next]'); }
  function leave() {
    leaving = true;
    location.replace(nextLink().href);
  }

  // "Open list" and others name a place on the page (/settings#...). A browser
  // keeps it over the redirect; the server never sees it.
  if (form && location.hash && form.elements.next.value.indexOf('#') < 0) {
    form.elements.next.value += location.hash;
    nextLink().setAttribute('href', form.elements.next.value);
  }

  // In front, over the grey layer. The side menu is no way out.
  if (window.UT && UT.popupOpened) UT.popupOpened(win);
  document.querySelectorAll('.nav .logo, .nav .nav-back, .nav .nav-primary').forEach(function (el) { el.inert = true; });
  home();
  if (form) form.addEventListener('submit', function (e) { e.preventDefault(); }); // Enter in the name field

  // --- keys and scans --------------------------------------------------------
  var burst = '', last = 0;
  function free(el) {
    return !!(el && el.closest && el.closest('dialog[open], .statusbar, .session-lock, .btn-power, .nav-drawer-toggle, #osk, #bugreport-panel'));
  }
  // e.timeStamp: when the key was pressed. A busy till hears it later.
  function swallow(e) { e.preventDefault(); e.stopImmediatePropagation(); }
  window.addEventListener('keydown', function (e) {
    if (e.ctrlKey || e.metaKey || e.altKey || e.isComposing) return;
    var enter = e.key === 'Enter';
    if (!enter && e.key.length !== 1) return;
    var now = e.timeStamp, fast = now - last <= SCAN_GAP_MS, el = e.target;
    last = now;
    if (!free(el)) { burst = ''; swallow(e); return; }
    if (!win.contains(el)) { burst = ''; return; }
    var field = el.matches('input[type="text"]');
    if (!enter) {
      burst = fast ? burst + e.key : e.key;
      if (!field && e.key === ' ' && fast) swallow(e); // a space in a code is no press
      return;
    }
    if (fast && burst.length >= SCAN_MIN) {
      swallow(e);
      if (field && el.value.slice(-burst.length) === burst) el.value = el.value.slice(0, -burst.length);
    }
    burst = '';
  }, true);

  // --- sending ----------------------------------------------------------------
  function setBusy(on) {
    busy = on;
    clearTimeout(stuck);
    if (on) win.setAttribute('aria-busy', 'true'); else win.removeAttribute('aria-busy');
    win.querySelectorAll('.terms-sign-answers button, .terms-sign-person input').forEach(function (b) { b.disabled = on; });
  }
  function say(text, error) {
    var p = document.createElement('p');
    p.className = error ? 'error' : 'terms-sign-sending';
    if (error) p.setAttribute('role', 'alert');
    p.dir = 'auto';
    p.textContent = text;
    msg().replaceChildren(p);
  }
  win.addEventListener('htmx:beforeRequest', function (e) {
    if (busy || leaving) { e.preventDefault(); return; } // one press at a time
    pressed = e.detail.elt;
    lost = false;
    nextLink().hidden = true;
    say(t('sending'));
    setBusy(true);
    home();
  });
  win.addEventListener('htmx:afterRequest', function (e) {
    var x = e.detail.xhr, status = x ? x.status : 0;
    if (status === 401) return; // signed out: htmx opens the sign-in
    if (x && x.getResponseHeader('HX-Redirect')) {
      stuck = setTimeout(function () { setBusy(false); say(t('no-answer'), true); }, LEAVE_MS);
      return;
    }
    if (win.querySelector('[data-terms-signed]')) return;
    setBusy(false);
    if (status >= 200 && status < 300) return; // a field is missing: the server said which
    lost = !status;
    var own = status && status < 500 && x.getResponseHeader('X-UT-Response') === 'refused' && x.responseText.trim();
    say(own || t(!status ? 'no-answer' : status >= 500 ? 'not-stored' : status === 429 ? 'wait' : 'refused'), true);
    // The till opens all the same; the window stays until the message is read.
    var open = status >= 500 || !!x && x.getResponseHeader('X-UT-Terms-Open') === '1';
    nextLink().hidden = !open;
    if (open) win.setAttribute('data-passed', '');
  });
  // Signed: shown for a moment, then the page the person was on.
  document.addEventListener('htmx:afterSwap', function () {
    if (leaving || !win.querySelector('[data-terms-signed]')) return;
    leaving = true;
    win.removeAttribute('aria-busy');
    win.classList.add('terms-sign-done');
    home();
    setTimeout(leave, SIGNED_MS);
  });

  // --- answered elsewhere (terms_opening.go pollEvent) ------------------------
  document.addEventListener('ut:terms-answered', function () {
    if (busy || leaving) return;
    // The answer arrived and only the reply got lost: the same press again shows
    // what is on record. It changes nothing.
    if (lost && pressed && pressed.isConnected) { pressed.click(); return; }
    leave();
  });
  document.addEventListener('ut:terms-passed', function () {
    if (!busy && !leaving && !win.hasAttribute('data-passed')) leave();
  });
})();
