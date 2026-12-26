/* ut-docs#6566: behaviour of the "Which reader?" picker in the tender overlay
 * (web/ui/partials/card_reader_picker.html, GET /api/pos/card-readers).
 *
 * - The tender grid's single "Card" button (#pay-card-readers) loads the
 *   picker into #card-reader-mount and the pay grid hides until Back.
 * - Tapping a row only SELECTS it (money is involved); Confirm posts the
 *   existing /api/pos/tender with the registry row id. Rows that cannot be
 *   chosen carry aria-disabled and ignore clicks and keys.
 * - Exactly one selectable reader: the panel submits straight away.
 * - A tender answered 409 reader_required / 400-409 card_reader.* (nothing was
 *   charged) opens the picker; the generic server-error alert is withdrawn.
 * - While open, the panel refreshes every ~10 s (the provider-state cache
 *   TTL) and announces state changes once in the polite live region.
 * Click handlers only: no pointer/drag handlers, so the list scrolls under a
 * finger. No user-facing strings here (guard-i18n scans web/public/**\/*.js):
 * every text comes from the fragment's own markup / data-* attributes. */

/* ut-docs#8548: what the card machine asks for. The picker knows the sale
 * amount (data-total-minor), the tip row the tip chosen on the till
 * (data-tip-minor on #tip-row, written by app.js); the tender adds that tip to
 * the card charge, so the Pay button and the waiting panel show the sum.
 * Tested by e2e/unit/card-charge_test.js. */
(function () {
  'use strict';
  function amountMinor(total, tip) {
    var t = parseInt(total, 10);
    if (isNaN(t)) return NaN;
    var x = parseInt(tip, 10);
    return isNaN(x) || x < 0 ? t : t + x;
  }
  // promptParts splits a translated prompt at its one %s (the amount), so the
  // amount can be set in a <bdi>; null when there is no %s.
  function promptParts(prompt) {
    var s = String(prompt || '');
    var i = s.indexOf('%s');
    return i < 0 ? null : [s.slice(0, i), s.slice(i + 2)];
  }
  var api = { amountMinor: amountMinor, promptParts: promptParts };
  if (typeof module !== 'undefined' && module.exports) { module.exports = api; return; }
  window.utCardCharge = api;
})();

(function () {
  'use strict';
  if (typeof window === 'undefined' || window.__utCardReaderPicker) return;
  window.__utCardReaderPicker = true;

  var REFRESH_MS = 10000;
  var timer = null;

  function byId(id) { return document.getElementById(id); }
  // ut-docs#8548: the amount the machine asks for, the till's tip included
  // (utCardCharge above). The server's figure (data-amount) when it cannot be read.
  function chargeText(btn) {
    var row = byId('tip-row');
    var cc = window.utCardCharge, cur = window.utCurrency;
    var minor = cc && btn ? cc.amountMinor(btn.getAttribute('data-total-minor'), row ? row.getAttribute('data-tip-minor') : '') : NaN;
    if (isNaN(minor) || !cur) return btn ? btn.getAttribute('data-amount') || '' : '';
    return cur.format(minor);
  }
  function fill(template) {
    var args = Array.prototype.slice.call(arguments, 1), i = 0;
    return String(template || '').replace(/%s/g, function () { return i < args.length ? args[i++] : ''; });
  }
  // The Confirm label is two lines (ut-docs#8262): "Pay %s" (bold) and
  // "on %s" (smaller). The amount and the reader name are wrapped in <bdi> so a
  // right-to-left reader name next to a left-to-right amount (or the reverse)
  // cannot reorder the text. DOM nodes only: the name is shop data and never
  // goes through innerHTML (O4, #6566).
  function confirmLine(cls, template, value) {
    var span = document.createElement('span');
    span.className = cls;
    String(template || '').split(/(%s)/).forEach(function (part) {
      if (part === '%s') {
        var b = document.createElement('bdi');
        b.textContent = value;
        span.appendChild(b);
      } else if (part) {
        span.appendChild(document.createTextNode(part));
      }
    });
    return span;
  }
  function setConfirmLabel(btn, amount, name) {
    btn.replaceChildren(
      confirmLine('card-reader-confirm-pay', btn.getAttribute('data-label-pay'), amount),
      confirmLine('card-reader-confirm-on', btn.getAttribute('data-label-on'), name));
  }
  function options(root) {
    return Array.prototype.slice.call((root || document).querySelectorAll('#card-reader-list .card-reader-option'));
  }
  function selectable(opt) { return opt.getAttribute('aria-disabled') !== 'true'; }
  function picker() { return byId('card-reader-picker'); }
  function say(text) {
    var live = byId('card-reader-live');
    if (!live || !text) return;
    live.textContent = '';
    window.setTimeout(function () { live.textContent = text; }, 30);
  }

  function select(opt) {
    var form = byId('card-reader-form');
    options().forEach(function (o) {
      var on = o === opt;
      o.setAttribute('aria-checked', on ? 'true' : 'false');
      o.tabIndex = on ? 0 : -1;
    });
    if (!form) return;
    form.elements.reader.value = opt.getAttribute('data-reader-id') || '';
    form.elements.method.value = opt.getAttribute('data-method') || '';
    var btn = byId('card-reader-confirm');
    var ext = opt.getAttribute('data-kind') === 'external';
    setExternal(ext);
    if (btn) {
      btn.disabled = false;
      btn.hidden = false;
      if (ext) {
        btn.textContent = btn.getAttribute('data-label-external') || '';
      } else {
        var amount = chargeText(btn);
        setConfirmLabel(btn, amount, opt.getAttribute('data-name') || '');
      }
    }
  }

  // ut-docs#6755: the own-terminal block (auth code, last 4, Declined) shows,
  // and its inputs are enabled (so they post), only for an external row.
  function setExternal(on) {
    var box = byId('card-reader-external');
    if (!box) return;
    box.hidden = !on;
    if (on) setExternalPrompt();
    var eb = byId('card-reader-external-error');
    if (eb) { eb.textContent = ''; eb.hidden = true; }
    Array.prototype.forEach.call(box.querySelectorAll('input'), function (i) {
      i.disabled = !on;
      if (!on) i.value = '';
    });
  }

  // ut-docs#8548: the own-terminal prompt names what the customer pays, the
  // tip chosen on the till included (the same sum as the Pay button).
  function setExternalPrompt() {
    var p = byId('card-reader-external-prompt');
    var cc = window.utCardCharge;
    var parts = p && cc ? cc.promptParts(p.getAttribute('data-prompt')) : null;
    var amount = chargeText(byId('card-reader-confirm'));
    if (!parts || !amount) return;
    var bdi = document.createElement('bdi');
    bdi.textContent = amount;
    p.textContent = '';
    p.appendChild(document.createTextNode(parts[0]));
    p.appendChild(bdi);
    p.appendChild(document.createTextNode(parts[1]));
  }

  // The tender footer and the Offline toggle are hidden while the picker is
  // open so the reader list gets the room (O2, #6566): see .card-reader-picking.
  function setPicking(on) {
    var ov = byId('payment-overlay');
    if (ov) ov.classList.toggle('card-reader-picking', on);
  }
  function showPanel() {
    var grid = document.querySelector('#panel-pay .pay-grid');
    var mount = byId('card-reader-mount');
    setPicking(true);
    if (grid) grid.hidden = true;
    if (mount) mount.hidden = false;
  }
  // Back to the pay grid: the picker (and its amount) is thrown away, so the
  // next Card tap fetches a fresh one with the basket's current total.
  function resetPicker() {
    var grid = document.querySelector('#panel-pay .pay-grid');
    var mount = byId('card-reader-mount');
    stopRefresh();
    setPicking(false);
    if (mount) { mount.replaceChildren(); mount.hidden = true; }
    if (grid) grid.hidden = false;
  }
  function closePanel() {
    resetPicker();
    var card = byId('pay-card-readers');
    if (card && card.focus) card.focus();
  }

  // Tester 2026-12-16 (HIGH): a paid tender closes #payment-overlay
  // (close:payment-overlay) with the picker still mounted, so the next sale's
  // Pay reopened onto the old panel and its Confirm said the PREVIOUS sale's
  // amount. Whatever closes the overlay (paid, New Sale, Escape, X), the
  // picker goes with it. 'close' does not bubble: capture phase.
  document.addEventListener('close', function (ev) {
    if (ev.target && ev.target.id === 'payment-overlay') resetPicker();
  }, true);

  function startRefresh() {
    stopRefresh();
    timer = window.setInterval(refresh, REFRESH_MS);
  }
  function stopRefresh() {
    if (timer) { window.clearInterval(timer); timer = null; }
  }

  // Re-fetch the fragment and copy each row's state onto the live DOM, keeping
  // the selection; announce what changed (names/states come from the markup).
  function refresh() {
    var p = picker();
    if (!p || p.getAttribute('data-pinned') === '1') { if (!p) stopRefresh(); return; }
    var form = byId('card-reader-form');
    if (form && form.getAttribute('aria-busy') === 'true') return;
    var url = '/api/pos/card-readers?source=pos&poll=1'; // poll=1: a timer refresh, not input (idle lock)
    var m = p.getAttribute('data-method-filter');
    if (m) url += '&method=' + encodeURIComponent(m);
    fetch(url, { headers: { 'HX-Request': 'true' }, credentials: 'same-origin' }).then(function (r) {
      return r.ok ? r.text() : null;
    }).then(function (html) {
      if (!html || !picker()) return;
      var doc = new DOMParser().parseFromString(html, 'text/html');
      var tpl = (byId('card-reader-live') || {}).getAttribute && byId('card-reader-live').getAttribute('data-announce');
      var changes = [];
      options(doc).forEach(function (fresh) {
        var id = fresh.getAttribute('data-reader-id');
        var cur = options().filter(function (o) { return o.getAttribute('data-reader-id') === id; })[0];
        if (!cur) return;
        if (cur.getAttribute('data-state') !== fresh.getAttribute('data-state')) {
          var txt = fresh.querySelector('.card-reader-state-text');
          changes.push(fill(tpl, cur.getAttribute('data-name') || '', txt ? txt.textContent.trim() : ''));
        }
        cur.setAttribute('data-state', fresh.getAttribute('data-state'));
        var curState = cur.querySelector('.card-reader-state'), freshState = fresh.querySelector('.card-reader-state');
        if (curState && freshState) curState.replaceWith(freshState);
        var curReason = cur.querySelector('.card-reader-reason'), freshReason = fresh.querySelector('.card-reader-reason');
        if (curReason && freshReason) curReason.textContent = freshReason.textContent;
        if (fresh.getAttribute('aria-disabled') === 'true') {
          cur.setAttribute('aria-disabled', 'true');
          if (cur.getAttribute('aria-checked') === 'true') cur.setAttribute('aria-checked', 'false');
        } else {
          cur.removeAttribute('aria-disabled');
        }
      });
      var chosen = options().filter(function (o) { return o.getAttribute('aria-checked') === 'true'; })[0];
      var btn = byId('card-reader-confirm');
      if (!chosen && btn) btn.disabled = true;
      if (changes.length) say(changes.join('. '));
    }).catch(function () { /* offline: keep what is shown; the tender itself is never blocked by this check */ });
  }

  // A freshly swapped-in picker: show it, then auto-submit / focus the default.
  function onPickerSwapped() {
    var p = picker();
    if (!p) return;
    showPanel();
    startRefresh();
    var cbtn = byId('card-reader-confirm');
    var pre = options().filter(function (o) { return o.getAttribute('aria-checked') === 'true'; })[0];
    if (pre && pre.getAttribute('data-kind') === 'external') select(pre);
    else if (cbtn && pre) setConfirmLabel(cbtn, chargeText(cbtn), pre.getAttribute('data-name') || '');
    var form = byId('card-reader-form');
    if (p.getAttribute('data-auto') === '1' && form) {
      var only = options().filter(selectable)[0];
      // never auto-submit an own-terminal row: the Paid step is the point (#6755)
      if (only && only.getAttribute('data-kind') === 'external') {
        select(only);
        if (only.focus) only.focus();
        return;
      }
      if (only) {
        select(only);
        var live = byId('card-reader-live');
        say(fill(live && live.getAttribute('data-auto-announce'), only.getAttribute('data-name') || ''));
        if (window.htmx) window.htmx.trigger(form, 'submit');
        return;
      }
    }
    var cur = options().filter(function (o) { return o.getAttribute('aria-checked') === 'true'; })[0] || options().filter(selectable)[0];
    if (cur && cur.focus) cur.focus();
  }

  document.addEventListener('htmx:afterSwap', function (ev) {
    var t = ev.detail && ev.detail.target;
    if (t && t.id === 'card-reader-mount') onPickerSwapped();
  });

  document.addEventListener('click', function (ev) {
    var t = ev.target;
    if (!t || !t.closest) return;
    var opt = t.closest('.card-reader-option');
    if (opt && picker() && picker().contains(opt)) {
      if (selectable(opt)) select(opt);
      return;
    }
    if (t.closest('#card-reader-back')) { closePanel(); return; }
    if (t.closest('#card-reader-external-declined')) {
      // Declined: nothing is sent or recorded; back to the pay grid.
      var live = byId('card-reader-live');
      var msg = live ? live.getAttribute('data-declined') : '';
      setExternal(false);
      closePanel();
      // Own always-present live region in the pay panel (outside the mount that
      // closePanel() empties); visible, so the cashier sees it too.
      var payLive = byId('pay-live');
      if (payLive && msg) {
        payLive.hidden = true; payLive.textContent = '';
        window.setTimeout(function () { payLive.textContent = msg; payLive.hidden = false; }, 30);
        window.setTimeout(function () { payLive.hidden = true; }, 8000);
      }
    }
  });

  document.addEventListener('keydown', function (ev) {
    var p = picker();
    if (!p || !p.contains(ev.target)) return;
    if (ev.key === 'Escape') { ev.preventDefault(); closePanel(); return; }
    var opt = ev.target.closest && ev.target.closest('.card-reader-option');
    if (!opt) return;
    var rtl = getComputedStyle(p).direction === 'rtl';
    var step = 0;
    if (ev.key === 'ArrowDown') step = 1;
    else if (ev.key === 'ArrowUp') step = -1;
    else if (ev.key === 'ArrowRight') step = rtl ? -1 : 1;
    else if (ev.key === 'ArrowLeft') step = rtl ? 1 : -1;
    if (!step) return;
    ev.preventDefault();
    var list = options().filter(selectable);
    if (!list.length) return;
    var i = list.indexOf(opt);
    var next = list[(i < 0 ? 0 : i + step + list.length) % list.length];
    select(next);
    next.focus();
  });

  // The Card button: while the provider states are being asked (at most a few
  // seconds, never a blocker: Back works), show a checking line with a Back.
  function showChecking(btn) {
    var mount = byId('card-reader-mount');
    if (!mount) return;
    var wrap = document.createElement('div');
    wrap.className = 'card-reader-picker';
    var line = document.createElement('p');
    line.setAttribute('role', 'status');
    line.setAttribute('data-testid', 'card-reader-checking');
    line.textContent = btn.getAttribute('data-checking') || '';
    var back = document.createElement('button');
    back.type = 'button';
    back.id = 'card-reader-back';
    back.className = 'btn secondary card-reader-back';
    back.setAttribute('data-testid', 'card-reader-back');
    back.textContent = btn.getAttribute('data-back') || '';
    wrap.appendChild(line);
    wrap.appendChild(back);
    mount.replaceChildren(wrap);
    showPanel();
  }

  // Confirm pressed: a second tap is ignored while the tender is in flight.
  document.addEventListener('htmx:beforeRequest', function (ev) {
    var el = ev.detail && ev.detail.elt;
    if (el && el.id === 'pay-card-readers') { showChecking(el); return; }
    if (!el || el.id !== 'card-reader-form') return;
    if (el.getAttribute('aria-busy') === 'true') { ev.preventDefault(); return; }
    el.setAttribute('aria-busy', 'true');
    var btn = byId('card-reader-confirm');
    if (btn) btn.disabled = true;
    startWaiting();
  });

  // The waiting panel with the cashier's Cancel (POST /pay/card/cancel). Shown
  // only if the tender is still open after a short moment, so a record-only
  // (own terminal) confirm never flashes it. Cancel only REQUESTS a cancel: the
  // open tender request answers with the verdict (cancelled, paid or unknown).
  var WAIT_DELAY_MS = 400;
  var waitTimer = null;
  function waitingPanel() { return byId('card-reader-waiting'); }
  function startWaiting() {
    // ut-docs#8740: the customer may be on the card machine for minutes and no
    // input reaches this page; app.js suspends the idle auto-lock meanwhile.
    window.__cardWaiting = true;
    window.clearTimeout(waitTimer);
    waitTimer = window.setTimeout(function () {
      var w = waitingPanel();
      var form = byId('card-reader-form');
      if (!w || !form || form.getAttribute('aria-busy') !== 'true') return;
      resetCancelButton();
      var amt = byId('card-reader-waiting-amount');
      if (amt) amt.textContent = chargeText(byId('card-reader-confirm'));
      w.hidden = false;
      pollProgress(++progressRun);
    }, WAIT_DELAY_MS);
  }
  function stopWaiting() {
    window.__cardWaiting = false;
    window.clearTimeout(waitTimer);
    progressRun++;
    window.clearTimeout(progressTimer);
    showProgress('');
    progressLine = null; // the next wait must not inherit this machine's answers
    var w = waitingPanel();
    if (w) w.hidden = true;
    resetCancelButton();
  }
  // ut-docs#6577: where the payment is, when the plugin can say. One question at
  // a time, 3 s apart; a stopped or newer wait (progressRun) drops the answer.
  var PROGRESS_EVERY_MS = 3000;
  var progressRun = 0;
  var progressTimer = null;
  // ut-docs#8548: the cashier's cancel was asked; a machine that never took the
  // payment then gets its own line (progressAttr below).
  var cancelAsked = false;
  var progressLine = null; // progressTracker of this wait; a new wait gets its own
  function showProgress(word) {
    var p = byId('card-reader-waiting-progress');
    if (!p) return;
    var pa = window.utCardProgress;
    if (pa && !progressLine) progressLine = pa.progressTracker();
    var attr = progressLine ? progressLine(word, cancelAsked) : (word ? 'data-progress-' + word.replace(/_/g, '-') : '');
    var text = attr ? p.getAttribute(attr) || '' : '';
    if (p.textContent !== text) p.textContent = text;
    p.hidden = !text;
  }
  function pollProgress(run) {
    var next = function () {
      if (run === progressRun) progressTimer = window.setTimeout(function () { pollProgress(run); }, PROGRESS_EVERY_MS);
    };
    if (run !== progressRun) return;
    fetch('/api/pay/card/progress', { credentials: 'same-origin', headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (j) {
        if (run !== progressRun) return;
        if (!j || !j.data) { next(); return; }
        showProgress(j.data.progress);
        if (j.data.poll) next();
      })
      .catch(next);
  }
  function resetCancelButton() {
    cancelAsked = false;
    var b = byId('card-reader-cancel');
    if (b) { b.disabled = false; b.textContent = b.getAttribute('data-label') || b.textContent; }
    var n = byId('card-reader-waiting-note');
    if (n) n.hidden = true;
  }
  document.addEventListener('click', function (ev) {
    var b = ev.target && ev.target.closest ? ev.target.closest('#card-reader-cancel') : null;
    if (!b || b.disabled) return;
    b.disabled = true;
    b.textContent = b.getAttribute('data-label-busy') || b.textContent;
    var note = byId('card-reader-waiting-note');
    if (note) note.hidden = true;
    var reset = function (cannot) {
      cancelAsked = false;
      b.disabled = false;
      b.textContent = b.getAttribute('data-label') || b.textContent;
      if (cannot && note) note.hidden = false;
    };
    fetch('/pay/card/cancel', { method: 'POST', credentials: 'same-origin', headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.ok ? r.json() : null; })
      .then(function (j) {
        // Asked: stay on "Cancelling..." until the tender request answers. Not
        // asked (nothing to cancel, or a plugin that cannot): say so.
        if (!j || !j.data || j.data.requested !== true) { reset(true); return; }
        // Asked: look at once where the payment is (ut-docs#8548).
        cancelAsked = true;
        pollProgress(++progressRun);
      })
      .catch(function () { reset(false); });
  });

  document.addEventListener('htmx:afterRequest', function (ev) {
    var d = ev.detail || {};
    var el = d.elt;
    if (el && el.id === 'card-reader-form') {
      el.removeAttribute('aria-busy');
      stopWaiting();
      var btn = byId('card-reader-confirm');
      var chosen = options().filter(function (o) { return o.getAttribute('aria-checked') === 'true'; })[0];
      if (btn) { btn.disabled = !chosen; btn.hidden = !chosen; }
    }
    // A tender that needs a reader choice (nothing was charged): open the picker.
    var xhr = d.xhr;
    // ut-docs#6755: a refused auth code / last 4: keep the panel, show why.
    if (xhr && xhr.status === 422 && el && el.id === 'card-reader-form') {
      var em = null;
      try { var ej = JSON.parse(xhr.responseText); if (ej.error && ej.error.code === 'card_reader.external.invalid') em = ej.error.message; } catch (e) { em = null; }
      if (em) {
        var ab = byId('pos-alert');
        var at = ab && ab.querySelector('.notice-text');
        if (ab && at && at.textContent === (ab.dataset.msgServer || '')) ab.hidden = true;
        var eb = byId('card-reader-external-error');
        if (eb) { eb.textContent = em; eb.hidden = false; }
        var ac = el.querySelector('[name="auth_code"]'), l4 = el.querySelector('[name="last4"]');
        var badAuth = ac && !/^[A-Za-z0-9]{0,12}$/.test(ac.value.trim());
        if (ac) ac.setAttribute('aria-invalid', badAuth ? 'true' : 'false');
        if (l4) l4.setAttribute('aria-invalid', !badAuth ? 'true' : 'false');
        var bad = badAuth ? ac : l4;
        if (bad && bad.focus) bad.focus();
        return;
      }
    }
    if (!xhr || (xhr.status !== 409 && xhr.status !== 400 && xhr.status !== 402)) return;
    var trig = xhr.getResponseHeader && xhr.getResponseHeader('HX-Trigger');
    if (!trig || trig.indexOf('card-reader-needed') === -1) return;
    // withdraw the generic "server error" alert app.js raised for the 4xx
    var alertBox = byId('pos-alert');
    var alertText = alertBox && alertBox.querySelector('.notice-text');
    if (alertBox && alertText && alertText.textContent === (alertBox.dataset.msgServer || '')) alertBox.hidden = true;
    var info = {};
    try { info = JSON.parse(trig)['card-reader-needed'] || {}; } catch (e) { return; }
    var mount = byId('card-reader-mount');
    if (!mount || !window.htmx) return; // split tender handles its own
    window.htmx.ajax('GET', '/api/pos/card-readers?source=pos', { target: '#card-reader-mount', swap: 'innerHTML' }).then(function () {
      var msg = null;
      try { msg = JSON.parse(xhr.responseText).error.message; } catch (e) { msg = null; }
      if (msg && info.code !== 'reader_required') say(msg);
    });
  });
})();

/* ut-docs#8548: which line of the waiting panel a progress word shows. After
 * the cashier's Cancel, a payment the card machine never took means the machine
 * does not answer: its own line says so and what to do, and claims nothing
 * about a charge. Tested by e2e/unit/card-progress_test.js. */
(function () {
  'use strict';
  function progressAttr(word, cancelAsked) {
    if (!word) return '';
    if (cancelAsked && word === 'not_on_machine') return 'data-cancel-not-on-machine';
    if (cancelAsked && word === 'on_machine') return 'data-cancel-on-machine';
    return 'data-progress-' + String(word).replace(/_/g, '-');
  }
  // progressTracker gives the line function of one wait. Plugins answer
  // "cancelling" after Cancel also while the machine is off, so what the machine
  // said before decides: a payment it never took keeps the "does not answer"
  // line until the machine reports it.
  function progressTracker() {
    var last = '';
    return function (word, cancelAsked) {
      if (word === 'not_on_machine' || word === 'on_machine') last = word;
      if (cancelAsked && word === 'cancelling' && last === 'not_on_machine') return progressAttr(last, true);
      return progressAttr(word, cancelAsked);
    };
  }
  // Added to the exports, not in place of them: utCardCharge above has its own.
  if (typeof module !== 'undefined' && module.exports) { module.exports.progressAttr = progressAttr; module.exports.progressTracker = progressTracker; return; }
  window.utCardProgress = { progressAttr: progressAttr, progressTracker: progressTracker };
})();
