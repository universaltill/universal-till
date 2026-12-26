// Till delivery UI (ut-docs#7486, ux.md 2026-11-30): the countdown, the
// chime and the inline panels of the delivery strip (#delivery-strip, every
// screen) and the boards (.delivery-board: /channel-orders?view=delivery and
// ?view=website).
//
// Countdown: computed from the SERVER time each fragment carries
// (data-server-now-ms) and the cloud's accept_by (data-accept-by-ms), so a
// till with a wrong clock still shows the right time:
//   offset = serverNow - localClockAtFetch; remaining = acceptBy - (localNow + offset)
// Screen readers hear only a new order and the 2:00/1:00/0:30/0:00
// thresholds, through #delivery-announce; the strip itself re-renders every
// few seconds and is not a live region.
//
// Chime: a two-tone Web Audio sound (no audio file), when a new order first
// appears and every 20 s while one waits (8 s under a minute). Off when the
// till's delivery.sound setting is off; Mute silences it until the next new
// order. Chromium blocks audio before a gesture: then the strip shows "Tap to
// turn on sound". Sound is never the only signal.
//
// All user-facing text comes from data-t-* attributes rendered from en.json.
// No note text is ever read or written here.
(function (root) {
  'use strict';

  var THRESHOLDS = [120, 60, 30, 0];
  var URGENT_BELOW_S = 60;

  // remainingMs: time left on the server's clock, whatever the local clock says.
  function remainingMs(acceptByMs, serverNowMs, fetchedLocalMs, localNowMs) {
    var offset = serverNowMs - fetchedLocalMs;
    return acceptByMs - (localNowMs + offset);
  }

  // mmss formats whole seconds left as mm:ss (never negative).
  function mmss(ms) {
    var s = Math.max(0, Math.floor(ms / 1000));
    var m = Math.floor(s / 60);
    var r = s % 60;
    return (m < 10 ? '0' : '') + m + ':' + (r < 10 ? '0' : '') + r;
  }

  // crossedThreshold returns the announcement threshold (seconds) passed
  // between two readings, or null.
  function crossedThreshold(prevS, curS) {
    if (prevS === null || prevS === undefined) return null;
    for (var i = 0; i < THRESHOLDS.length; i++) {
      var t = THRESHOLDS[i];
      if (prevS > t && curS <= t) return t;
    }
    return null;
  }

  function chimeEveryMs(urgent) { return urgent ? 8000 : 20000; }

  // clampMinutes keeps a stepper value within [min, max].
  function clampMinutes(v, min, max) { return Math.min(max, Math.max(min, v)); }

  // onlineOrderAlert (ut-docs#4947) returns the step that tells a page what is
  // new among the ids of the waiting online orders: it answers whether to
  // announce, and rings once. What was rung for is kept in store (every page
  // and window of this till shares it), so the next page stays silent. It is
  // told by the order's id, never its time: a clock that was ahead must not
  // silence later orders. ring() answers false while the browser blocks sound:
  // it is asked again at the next step.
  var WEB_SEEN = 'ut-online-orders-seen';
  function onlineOrderAlert(store) {
    var kept = '';
    function read() {
      try { kept = store.getItem(WEB_SEEN) || ''; } catch (e) { /* private mode: this page remembers */ }
      return kept;
    }
    function write(ids) {
      kept = ids.join(' ');
      try { store.setItem(WEB_SEEN, kept); } catch (e) { /* private mode */ }
    }
    function anyNew(ids, seen) { return ids.some(function (id) { return seen.split(' ').indexOf(id) < 0; }); }
    var said = read();
    return function (ids, soundOn, ring) {
      var tell = anyNew(ids, said);
      said = ids.join(' ');
      if (!anyNew(ids, read()) || !soundOn || ring()) {
        if (kept !== ids.join(' ')) write(ids);
      }
      return tell;
    };
  }

  function fill(pattern, name, value) { return String(pattern || '').split('{' + name + '}').join(value); }

  var api = { remainingMs: remainingMs, mmss: mmss, crossedThreshold: crossedThreshold,
    chimeEveryMs: chimeEveryMs, clampMinutes: clampMinutes, fill: fill, onlineOrderAlert: onlineOrderAlert, URGENT_BELOW_S: URGENT_BELOW_S };
  if (typeof module !== 'undefined' && module.exports) { module.exports = api; return; }
  if (!root.document) return;
  var doc = root.document;

  var lastSecs = {};      // order id -> last whole seconds left (announcements)
  var lastCount = 0;      // strip's waiting count at the last tick
  var muted = false;      // until the next new order
  var lastChimeAt = 0;
  var audio = null;
  var dismissed = {};
  try { dismissed = JSON.parse(root.sessionStorage.getItem('ut-delivery-dismissed') || '{}') || {}; } catch (e) { dismissed = {}; }

  // Reading root.localStorage may itself throw; the step then remembers alone.
  var webAlert = onlineOrderAlert({
    getItem: function (k) { return root.localStorage.getItem(k); },
    setItem: function (k, v) { root.localStorage.setItem(k, v); }
  });

  function rootOf(el) { return el.closest('[data-server-now-ms]'); }

  function localDigits(s) {
    try {
      var lang = doc.documentElement.lang || 'en';
      var nf = new Intl.NumberFormat(lang, { useGrouping: false });
      return s.replace(/\d/g, function (d) { return nf.format(+d); });
    } catch (e) { return s; }
  }

  function announce(text) {
    var a = doc.getElementById('delivery-announce');
    if (a && text) a.textContent = text;
  }

  // One countdown element (card or strip) per tick.
  function updateCountdown(el, now) {
    var r = rootOf(el);
    if (!r) return null;
    if (!r._utFetchedAt) r._utFetchedAt = now;
    var left = remainingMs(+el.getAttribute('data-accept-by-ms'), +r.getAttribute('data-server-now-ms'), r._utFetchedAt, now);
    var secs = Math.max(0, Math.floor(left / 1000));
    var timeUp = left <= 0;
    var urgent = secs < URGENT_BELOW_S;
    var txt = el.querySelector('[data-countdown-text]');
    if (txt) txt.textContent = timeUp ? r.getAttribute('data-t-expired') : fill(r.getAttribute('data-t-remaining'), 'time', localDigits(mmss(left)));
    var u = el.querySelector('[data-countdown-urgent]');
    if (u) u.hidden = !urgent || timeUp;
    var icon = el.querySelector('[data-countdown-icon]');
    if (icon) icon.textContent = urgent ? '⚠' : '⏱'; // i18n:ignore symbols, aria-hidden
    var holder = el.classList.contains('delivery-countdown') ? el : el.querySelector('.delivery-countdown');
    if (holder) holder.classList.toggle('is-urgent', urgent);
    el.classList.toggle('is-urgent', urgent);
    var strip = el.closest('.delivery-strip');
    if (strip) strip.classList.toggle('is-urgent', urgent);
    return { secs: secs, urgent: urgent, timeUp: timeUp, text: txt ? txt.textContent : '' };
  }

  function ensureAudio() {
    if (audio) return audio;
    var Ctx = root.AudioContext || root.webkitAudioContext;
    if (!Ctx) return null;
    try { audio = new Ctx(); } catch (e) { audio = null; }
    return audio;
  }

  function chime() {
    var ctx = ensureAudio();
    if (!ctx) return false;
    if (ctx.state === 'suspended') { ctx.resume().catch(function () {}); }
    if (ctx.state !== 'running') return false;
    [[880, 0], [660, 0.18]].forEach(function (tone) {
      var o = ctx.createOscillator();
      var g = ctx.createGain();
      o.type = 'sine';
      o.frequency.value = tone[0];
      var t0 = ctx.currentTime + tone[1];
      g.gain.setValueAtTime(0.0001, t0);
      g.gain.exponentialRampToValueAtTime(0.2, t0 + 0.02);
      g.gain.exponentialRampToValueAtTime(0.0001, t0 + 0.16);
      o.connect(g); g.connect(ctx.destination);
      o.start(t0); o.stop(t0 + 0.17);
    });
    return true;
  }

  // tickOnlineOrders announces and sounds a new online order once. A browser
  // that blocks sound rings after the first touch of the screen instead.
  function tickOnlineOrders() {
    var sr = doc.querySelector('.delivery-strip-root');
    if (!sr) return;
    var ids = (sr.getAttribute('data-web-ids') || '').split(' ').filter(Boolean);
    if (!webAlert(ids, sr.getAttribute('data-sound') === 'on', chime)) return;
    var title = sr.querySelector('[data-web-title]');
    if (title) announce(title.textContent.trim());
  }

  function tickStrip(now) {
    var sr = doc.querySelector('.delivery-strip-root');
    var count = sr ? +sr.getAttribute('data-count') || 0 : 0;
    var soundOn = sr && sr.getAttribute('data-sound') === 'on';
    var urgent = false;
    if (sr) {
      var cd = sr.querySelector('[data-accept-by-ms]');
      var headId = sr.getAttribute('data-head-id') || '';
      var st = cd ? updateCountdown(cd, now) : null;
      var title = sr.querySelector('[data-strip-title]');
      if (st) {
        urgent = st.urgent;
        var th = crossedThreshold(lastSecs[headId], st.secs);
        if (th !== null && title) announce(title.textContent.trim() + '. ' + st.text);
        lastSecs[headId] = st.secs;
      }
      if (count > lastCount && title) {
        announce(title.textContent.trim());
        muted = false;
        lastChimeAt = 0;
      }
      var mute = sr.querySelector('[data-delivery-mute]');
      if (mute) mute.setAttribute('aria-pressed', muted ? 'true' : 'false');
      var enable = sr.querySelector('[data-delivery-sound-enable]');
      if (enable) {
        var ctx = soundOn && count > 0 ? ensureAudio() : null;
        enable.hidden = !(ctx && ctx.state === 'suspended');
      }
    }
    lastCount = count;
    // Tab title "(N) " prefix for the windowed/browser case, and the nav dot.
    var base = doc.title.replace(/^\(\d+\) /, '');
    doc.title = count > 0 ? '(' + count + ') ' + base : base;
    var links = doc.querySelectorAll('a[href="/channel-orders"]');
    for (var i = 0; i < links.length; i++) links[i].toggleAttribute('data-delivery-waiting', count > 0);
    if (count > 0 && soundOn && !muted && now - lastChimeAt >= chimeEveryMs(urgent)) {
      lastChimeAt = now;
      chime();
    }
  }

  function tickBoard(now) {
    var cards = doc.querySelectorAll('.delivery-board [data-accept-by-ms]');
    for (var i = 0; i < cards.length; i++) updateCountdown(cards[i], now);
  }

  function hideDismissed() {
    var items = doc.querySelectorAll('.delivery-ended-item[data-order-id]');
    for (var i = 0; i < items.length; i++) {
      if (dismissed[items[i].getAttribute('data-order-id')]) items[i].hidden = true;
    }
  }

  function tick() {
    var now = Date.now();
    tickStrip(now);
    tickOnlineOrders();
    tickBoard(now);
  }

  // Panels (<details data-panel>) and focus survive the board's re-render.
  var openPanels = null;
  var focusKey = null;
  doc.addEventListener('htmx:beforeSwap', function (ev) {
    var t = ev.detail && ev.detail.target;
    if (!t || !t.classList || !t.classList.contains('delivery-board')) return;
    openPanels = {};
    var ds = t.querySelectorAll('details[data-panel]');
    for (var i = 0; i < ds.length; i++) openPanels[ds[i].getAttribute('data-panel')] = ds[i].open;
    var a = doc.activeElement;
    focusKey = null;
    if (a && t.contains(a)) {
      var card = a.closest('[data-order-id]');
      var act = a.getAttribute('data-delivery-action') || a.getAttribute('data-delivery-preset') || a.getAttribute('data-delivery-reason');
      if (card && act) focusKey = [card.getAttribute('data-order-id'), act];
    }
  });
  doc.addEventListener('htmx:afterSettle', function () {
    var b = doc.querySelector('.delivery-board');
    if (!b) return;
    if (openPanels) {
      var ds = b.querySelectorAll('details[data-panel]');
      for (var i = 0; i < ds.length; i++) {
        var k = ds[i].getAttribute('data-panel');
        if (Object.prototype.hasOwnProperty.call(openPanels, k)) ds[i].open = openPanels[k];
      }
      openPanels = null;
    }
    if (focusKey) {
      var card = b.querySelector('[data-order-id="' + focusKey[0] + '"]');
      var sel = '[data-delivery-action="' + focusKey[1] + '"],[data-delivery-preset="' + focusKey[1] + '"],[data-delivery-reason="' + focusKey[1] + '"]';
      var el = card && card.querySelector(sel);
      if (el) el.focus();
      focusKey = null;
    }
    hideDismissed();
  });

  doc.addEventListener('click', function (ev) {
    var t = ev.target;
    if (!t || !t.closest) return;
    var close = t.closest('[data-panel-close]');
    if (close) {
      var d = close.closest('details');
      if (d) { d.open = false; var s = d.querySelector('summary'); if (s) s.focus(); }
      return;
    }
    var step = t.closest('[data-step]');
    if (step) {
      var f = step.closest('[data-stepper]');
      var input = f && f.querySelector('[data-stepper-value]');
      if (!input) return;
      var v = clampMinutes((+input.value || 0) + (+step.getAttribute('data-step')), +f.getAttribute('data-min') || 1, +f.getAttribute('data-max') || 180);
      input.value = String(v);
      var label = f.querySelector('[data-stepper-label]');
      if (label) label.textContent = fill(f.getAttribute('data-label-pattern'), 'minutes', localDigits(String(v)));
      return;
    }
    if (t.closest('[data-delivery-mute]')) {
      muted = !muted;
      t.closest('[data-delivery-mute]').setAttribute('aria-pressed', muted ? 'true' : 'false');
      return;
    }
    if (t.closest('[data-delivery-sound-enable]')) {
      var ctx = ensureAudio();
      if (ctx) ctx.resume().then(function () { lastChimeAt = 0; tick(); }).catch(function () {});
      return;
    }
    var dis = t.closest('[data-delivery-dismiss]');
    if (dis) {
      dismissed[dis.getAttribute('data-delivery-dismiss')] = 1;
      try { root.sessionStorage.setItem('ut-delivery-dismissed', JSON.stringify(dismissed)); } catch (e) { /* private mode */ }
      hideDismissed();
    }
  });

  // Escape closes the open inline panel and returns focus to its opener.
  doc.addEventListener('keydown', function (ev) {
    if (ev.key !== 'Escape') return;
    var a = doc.activeElement;
    var d = a && a.closest && a.closest('details.delivery-panel[open]');
    if (!d) return;
    d.open = false;
    var s = d.querySelector('summary');
    if (s) s.focus();
    ev.preventDefault();
  });

  function onBoardLoad() {
    var b = doc.querySelector('.delivery-board');
    if (!b || b._utInit) return;
    b._utInit = true;
    // Narrow screens: columns are an accordion, New open (ux.md Q4).
    if (root.innerWidth < 760) {
      var cols = b.querySelectorAll('details.delivery-col');
      for (var i = 0; i < cols.length; i++) cols[i].open = cols[i].getAttribute('data-col') === 'new';
    }
    // The strip's Open link lands on the nearest-deadline card's heading.
    var h = root.location.hash;
    if (h && /^#(delivery|online)-order-/.test(h)) {
      var card = doc.getElementById(h.slice(1));
      var head = card && card.querySelector('.delivery-card-title');
      if (head) head.focus();
    }
    hideDismissed();
  }

  function start() {
    onBoardLoad();
    doc.addEventListener('htmx:afterSettle', onBoardLoad);
    root.setInterval(tick, 1000);
    tick();
  }
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', start); else start();
})(typeof window !== 'undefined' ? window : globalThis);
