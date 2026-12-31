/* The ONE update popup (owner order 2026-12-31). A press on anything with
 * data-update-open opens #update-progress (partials/update_box.html): it asks
 * GET /api/update/offer what this till can do, says it in one sentence with
 * "Update now" and "Not now", then shows the step and the per cent until the
 * new version answers, "Updated to X", and closes by itself. From the press on
 * "Update now" the page behind is inert and Escape does nothing. While it only
 * downloads there is "Stop, update later"; once the install begins there is no
 * way back. A nightly update never opens it: nobody asked for that one.
 *
 * Who starts it (offer.via): apply = POST /api/update/apply; power =
 * POST /api/power/update (additional till, PIN, "Update and close"); android =
 * utAndroidUpdater + the shell's ut:android-update events. During first setup
 * (data-update-open="setup") the button itself carries the offer.
 *
 * The started run is kept in localStorage, so a reload, a sign-in or the
 * relaunched app shows it again. Every text rides in data-t-* or comes from
 * the server. .show() over #ut-scrim, never the modal API.
 */
(function () {
  'use strict';
  var UT = window.UT = window.UT || {};
  var POLL_MS = 700, SILENT_MS = 3 * 60 * 1000; // by the clock: a till that hangs answers no poll at all
  var KEEP_MS = 30 * 60 * 1000, DONE_MS = 2500, KEY = 'utUpdateRun', SAID = 'utUpdateSaid';
  var run = null;    // the started update: {via, then, version, active, misses, heard, went, timer}
  var offer = null;  // what the popup asks about
  var opener = null; // the pressed element
  var frozen = [];   // what we made inert
  var typed = '';    // a PIN already typed in the Power panel
  var asks = 0;      // the newest question wins
  var quiet = false; // closed while the update goes on by itself: keep it for "Updated"

  function dlg() { return document.getElementById('update-progress'); }
  function t(key) { var d = dlg(); return (d && d.getAttribute('data-t-' + key)) || ''; }
  function part(name) { return dlg().querySelector('[data-update-' + name + ']'); }
  function fill(tpl, v) { return tpl.replace('%s', String(v)); }
  function plain(v) { return String(v || '').replace(/^v/, ''); }
  function nf(n, opts) {
    try { return new Intl.NumberFormat(document.documentElement.lang || undefined, opts).format(n); }
    catch (e) { return String(n); }
  }
  function mb(n) { return fill(t('megabytes'), nf(n / 1e6, { maximumFractionDigits: 1, minimumFractionDigits: 1 })); }

  function stepText(st) {
    if (st.text) return st.text;
    if (st.retrying && (st.step === 'checking' || st.step === 'downloading')) return fill(t('retrying'), st.attempt);
    return t(st.step) || t('checking');
  }
  // The bar with per cent and megabytes. Without a known size it only moves:
  // it claims no amount.
  function bar(st) {
    var el = part('bar');
    if (!el.firstChild) {
      var b = document.createElement('progress'), a = document.createElement('p');
      a.className = 'muted update-amount'; b.max = 100;
      el.append(b, a);
    }
    var p = el.children[0], amount = el.children[1], pct = -1;
    p.setAttribute('aria-label', stepText(st));
    if (st.step === 'downloading') {
      if (st.bytes_total > 0) pct = Math.min(100, Math.floor(st.bytes_done * 100 / st.bytes_total));
      else if (typeof st.percent === 'number') pct = Math.min(100, st.percent);
    }
    if (pct < 0) p.removeAttribute('value'); else p.value = pct;
    amount.textContent = [
      pct < 0 ? '' : nf(pct / 100, { style: 'percent' }),
      st.bytes_total > 0 && pct >= 0 ? mb(st.bytes_done) + ' / ' + mb(st.bytes_total) : (st.step === 'downloading' && st.bytes_done > 0 ? mb(st.bytes_done) : '')
    ].filter(Boolean).join(' · ');
    el.hidden = false;
  }

  // Draws one state: the sentence, an error, and which buttons there are.
  function draw(text, o) {
    var d = dlg(), x = part('text'), shown = o.buttons || [];
    if (x.textContent !== (text || '')) x.textContent = text || ''; // announced once per step
    part('error').textContent = o.error || '';
    part('pin-row').hidden = !o.pin;
    part('keep').hidden = !o.busy || !!o.waiting;
    if (o.bar) bar(o.bar); else part('bar').hidden = true;
    quiet = !!o.waiting || !!o.soft;
    d.querySelectorAll('[data-update-do]').forEach(function (b) {
      b.hidden = shown.indexOf(b.getAttribute('data-testid').replace('update-', '')) < 0;
    });
    if (o.busy) d.setAttribute('aria-busy', 'true'); else d.removeAttribute('aria-busy');
    // Escape is "Not now" / "Close": only where one of them is on offer.
    d.toggleAttribute('data-ut-escape-close', shown.indexOf('later') >= 0 || shown.indexOf('close') >= 0);
    freeze(!!o.busy && !o.waiting);
    if (!d.open) d.show();
    scrim(true);
    focus(o, shown);
  }
  // Focus never rests on "Update now": a scanner's Enter must not start it.
  function focus(o, shown) {
    var d = dlg(), a = document.activeElement;
    if (d.contains(a) && a !== d && a !== part('text') && a.getClientRects().length) return; // show() itself lands on the text
    var el = o.pin ? part('pin') : (shown.length ? d.querySelector('[data-update-do="close"]:not([hidden])') : null);
    (el || part('text')).focus({ preventScroll: true });
  }
  // Nothing behind the popup can be reached while the update runs.
  function freeze(on) {
    if (on) {
      Array.prototype.forEach.call(document.body.children, function (el) {
        if (el === dlg() || el.id === 'ut-scrim' || el.inert) return;
        el.inert = true; frozen.push(el);
      });
    } else { frozen.forEach(function (el) { el.inert = false; }); frozen = []; }
  }

  // ut-motion.js shows the grey layer behind every popup and closes it on
  // Escape. First setup never loads it, so there the popup does both.
  function bare() { return !(window.UT && UT.popupOpened); }
  function scrim(on) {
    var s = document.getElementById('ut-scrim');
    if (s && bare()) s.hidden = !on;
  }

  function keep(over) {
    try { localStorage.setItem(KEY, JSON.stringify(Object.assign({ via: run.via, then: run.then, version: run.version, at: run.at, setup: run.setup }, over))); } catch (e) { /* no storage: no resume */ }
  }
  function kept() {
    try {
      var k = JSON.parse(localStorage.getItem(KEY) || 'null');
      if (k && Date.now() - k.at < KEEP_MS && Date.now() >= k.at) return k;
    } catch (e) { /* nothing kept */ }
    forget();
    return null;
  }
  function forget() { try { localStorage.removeItem(KEY); } catch (e) { /* no storage */ } }
  function stop() { if (run) clearTimeout(run.timer); run = null; }

  function working(st) { draw(stepText(st), { busy: true, bar: st, buttons: st.can_stop ? ['stop'] : [] }); }
  // The try ended and changed nothing: the reason and two ways on.
  function failed(text) {
    stop(); forget();
    draw('', { error: text || t('failed'), buttons: ['close', 'retry'] });
  }
  function reload(why) { stop(); if (UT.reload) UT.reload(why); else location.reload(); }
  // The new version answers. Said for a moment, then the page is loaded anew
  // (stale: false when it already is the new version's page).
  function done(version, stale) {
    stop(); forget(); said(dlg().getAttribute('data-updated'));
    draw('✓ ' + fill(t('updated'), version), { busy: stale, buttons: stale ? [] : ['close'] });
    part('keep').hidden = true;
    setTimeout(function () { if (stale) reload('update-restarted'); else if (!run) close(); }, DONE_MS);
  }
  // The till's own word that this app was just updated (data-updated): the note
  // in kept() may not have reached the disk before Android ended the app. Said
  // once, and only in the app: another browser may look at this till too.
  // true: this mark is new. Without storage nothing is said, or every page would.
  function said(mark) {
    if (!mark || !window.AndroidKiosk) return false;
    try {
      if (localStorage.getItem(SAID) === mark) return false;
      localStorage.setItem(SAID, mark);
      return true;
    } catch (e) { return false; }
  }
  function close() {
    var d = dlg();
    if (d && d.open) d.close();
  }

  // --- asking ---------------------------------------------------------------

  function ask() {
    var mine = ++asks, d = dlg(), b = opener;
    if (!d) return;
    if (run) { working({ step: 'checking' }); return; }
    offer = null;
    draw(t('wait'), { buttons: ['close'], bar: {} });
    if (b && b.getAttribute('data-update-open') === 'setup') {
      show({ kind: b.getAttribute('data-kind'), via: 'setup', version: b.getAttribute('data-version'), url: b.getAttribute('data-url'), text: b.getAttribute('data-text') });
      return;
    }
    var q = new URLSearchParams({ page: location.pathname, then: (b && b.getAttribute('data-update-then')) || '' });
    get('/api/update/offer?' + q).then(function (r) {
      if (r.redirected || r.status === 401) { location.reload(); return null; } // signed out
      if (!r.ok) throw new Error('offer');
      return r.json();
    }).then(function (j) {
      if (mine === asks && d.open && j) show(j.data);
    }).catch(function () { if (mine === asks && d.open) failed(t('noanswer')); });
  }
  function get(url) { return send(url, { cache: 'no-store' }, 10000); }
  function send(url, opts, ms) {
    var c = new AbortController(), timer = setTimeout(function () { c.abort(); }, ms);
    return fetch(url, Object.assign({ credentials: 'same-origin', signal: c.signal }, opts))
      .finally(function () { clearTimeout(timer); });
  }
  function show(o) {
    offer = o;
    if (o.active) { begin(o.via, o.version); poll(); return; }
    if (o.blocked) { draw('', { error: o.blocked, buttons: ['close', 'retry'] }); return; }
    if (o.kind === 'play' || o.kind === 'download') {
      var a = part('do="link"');
      a.href = o.url; a.target = '_blank'; a.textContent = t('open-' + o.kind);
      draw(o.text, { buttons: ['later', 'link'] });
    } else if (o.kind === 'install' || o.kind === 'android') {
      part('pin').value = typed;
      if (o.kind === 'android' && silent()) o.text = fill(t('silent'), plain(o.version));
      draw(o.text, { pin: o.pin && !typed, buttons: ['later', 'go'] });
    } else draw(o.text, { buttons: ['close'] });
  }

  // --- starting -------------------------------------------------------------

  function begin(via, version) {
    stop();
    run = { via: via, version: plain(version), then: (opener && opener.getAttribute('data-update-then')) || 'restart', at: Date.now(), active: false, misses: 0, heard: Date.now() };
    working({ step: 'checking' });
  }
  function go() {
    if (!offer || run) return;
    var o = offer, pin = part('pin').value.trim();
    if (o.pin && !pin) { draw(o.text, { pin: true, error: t('pin'), buttons: ['later', 'go'] }); part('pin').focus(); return; }
    part('pin').value = ''; typed = '';
    begin(o.kind === 'android' ? 'android' : o.via, o.version);
    var mine = run;
    mine.setup = o.via === 'setup'; // nobody can sign in yet, also after a reload
    if (o.kind === 'android') { goAndroid(o, pin); return; }
    var url = { apply: '/api/update/apply', power: '/api/power/update', setup: '/api/setup/update-apply' }[o.via];
    send(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: o.via === 'power' ? new URLSearchParams({ manager_pin: pin, then: mine.then }).toString() : ''
    }, 60000).then(function (r) {
      if (r.redirected || r.status === 401) { location.reload(); return; }
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (run !== mine) return;
        var data = (j && j.data) || {}, err = j && j.error;
        if (data.already_current) { stop(); draw(data.message || t('uptodate'), { buttons: ['close'] }); return; }
        if (data.started || data.updating) {
          mine.version = plain(data.version) || mine.version; mine.active = true;
          keep(); poll();
          return;
        }
        var text = typeof err === 'string' ? err : (err && err.message) || '';
        if (err && /^pin_/.test(err.code || '')) askPIN(o, text); else failed(text);
      });
    }).catch(function () { if (run === mine) failed(t('noanswer')); });
  }
  function askPIN(o, text) {
    stop(); o.pin = true; offer = o;
    draw(o.text, { pin: true, error: text, buttons: ['later', 'go'] });
    part('pin').focus();
  }

  // --- following ------------------------------------------------------------

  function poll() {
    var mine = run;
    if (!mine) return;
    var power = mine.via === 'power', closing = power && mine.then !== 'restart';
    function again() { if (run === mine) mine.timer = setTimeout(poll, POLL_MS); }
    get(power ? '/api/power/update-status' : (mine.via === 'setup' ? '/api/setup/update-status' : '/api/update/status')).then(function (r) {
      if (run !== mine) return null;
      // Signed out by the restart, or a version without this route.
      if (r.redirected || (r.status >= 400 && r.status < 500)) {
        // The sign-in page of a till that is about to close: wait for that.
        if (closing && (mine.out = (mine.out || 0) + 1) < 30) { mine.finishing = true; again(); return null; }
        reload('update-restarted'); return null;
      }
      if (!r.ok) throw new Error('status');
      return r.json();
    }).then(function (j) {
      if (run !== mine || j === null) return;
      var st = j && j.data;
      if (!st) throw new Error('status');
      mine.misses = 0; mine.heard = Date.now();
      if (power) st = fromPower(st);
      if (st.step === 'failed') { failed(st.error); return; }
      if (st.step === 'stopped') { stop(); forget(); close(); return; }
      if (st.step === 'finishing') {
        mine.finishing = true;
        working({ text: t(st.then === 'off' ? 'finishing-off' : 'finishing-close') });
      } else if (st.step === 'idle') {
        if (mine.version && plain(st.running_version) === mine.version) {
          if (!closing) { done(mine.version, true); return; }
          stop(); forget(); // somebody uses the till, so it was not closed
          draw(t('not-closed'), { buttons: ['close'] });
          return;
        }
        // It was installed and the old version answers again, or there was nothing to install.
        if (mine.went) { failed(st.restart_pending ? t('pending') : fill(t('old'), plain(st.running_version))); return; }
        if (mine.active) { stop(); forget(); draw(t('uptodate'), { buttons: ['close'] }); return; }
      } else {
        mine.active = true;
        if (st.step === 'installing' || st.step === 'restarting') mine.went = true;
        if (st.waiting) { // an order or a payment came first: let it finish
          draw(st.waiting, { busy: true, waiting: true, bar: st, buttons: ['close'] });
        } else {
          if (st.step !== 'restarting') mine.since = 0;
          else if (Date.now() - (mine.since = mine.since || Date.now()) > SILENT_MS) { failed(t('pending')); return; }
          working(st);
        }
      }
      again();
    }).catch(function () { // the till is down while it restarts
      if (run !== mine) return;
      mine.misses++;
      if (mine.finishing && mine.misses >= 8) { stop(); forget(); draw(t('gone'), {}); return; }
      if (Date.now() - mine.heard > SILENT_MS) { failed(t('noanswer')); return; }
      if (mine.active && !mine.finishing) working({ step: 'restarting' });
      again();
    });
  }
  function fromPower(d) {
    if (d.state === 'updating') d.step = d.step || 'checking';
    else { d.step = d.state; d.error = d.message; }
    return d;
  }

  // --- Android: the shell downloads, Android's own installer installs --------

  // The shell says how far it is; if it says nothing for minutes, let go.
  function watch() {
    var mine = run;
    clearTimeout(mine.timer);
    mine.timer = setTimeout(function () { if (run === mine) failed(t('android-failed')); }, SILENT_MS);
  }
  function goAndroid(o, pin) {
    var u = window.utAndroidUpdater, k = window.AndroidKiosk, mine = run;
    watch();
    if (o.via === 'setup') { // no manager and no PIN exist yet
      if (!k || !k.installUpdate) { failed(t('android-nobridge')); return; }
      send('/api/setup/update-stop', { method: 'POST', body: new URLSearchParams({ resume: '1' }) }, 10000).catch(function () { /* asked again at the end */ }).then(function () {
        if (run === mine) { mine.active = true; keep(); k.installUpdate(); }
      });
      return;
    }
    if (!u) { failed(t('android-nobridge')); return; }
    u.install(pin).then(function (outcome) {
      if (run !== mine) return;
      if (outcome === 'started') { mine.active = true; keep(); return; }
      if (outcome === 'needs_pin' || outcome === 'wrong_pin') { askPIN(o, t(outcome === 'needs_pin' ? 'pin' : 'android-wrongpin')); return; }
      if (outcome === 'uptodate') { stop(); draw(t('uptodate'), { buttons: ['close'] }); return; }
      failed(t({ locked: 'android-locked', nobridge: 'android-nobridge', busy: 'android-busy' }[outcome] || 'android-failed'));
    });
  }
  // Android 12 and later let the app install without a question once it may show
  // itself again. Should Android ask all the same, the sentence that comes after
  // a while ("If Android still asks ...") is true both ways.
  function silent() {
    try { return window.AndroidKiosk.nightUpdateState() === 'ready'; } catch (e) { return false; }
  }
  var waitingFor = null; // the run that waits for Android's permission
  document.addEventListener('ut:android-update', function (e) {
    var s = e.detail || {};
    if (!run && waitingFor && s.state === 'permission_granted') { opener = waitingFor.opener; offer = waitingFor.offer; waitingFor = null; resumeAndroid(); return; }
    if (!run && waitingFor && s.state === 'needs_permission') { allow(true); return; }
    if (!run && /^(downloading|ready|installing)$/.test(s.state)) { // this page loaded meanwhile
      var k = dlg() && kept();
      if (k && k.via === 'android' && !k.quiet) run = { via: 'android', then: 'restart', version: k.version, at: k.at, setup: k.setup, active: true, misses: 0 };
    }
    // Android's window went away after the grace timer had already let go.
    if (!run && quiet && offer && offer.kind === 'android' && s.state === 'closed' && s.error !== 'timer') { failed(t('installer-closed')); return; }
    if (!run || run.via !== 'android') return;
    watch();
    if (s.state === 'downloading') working({ step: 'downloading', percent: s.percent, can_stop: true });
    else if (s.state === 'ready' || s.state === 'installing') working({ text: t(silent() ? 'installing' : 'installer') });
    else if (s.state === 'closed' && s.error === 'timer') {
      // Only time has passed: Android's window may still be open, so nothing is
      // said about the result, and "Updated" can still come.
      stop();
      draw(t('installer-open'), { soft: true, buttons: ['close', 'retry'] });
    } else if (s.state === 'closed') failed(t('installer-closed'));
    else if (s.state === 'failed') failed(t('android-failed'));
    else if (s.state === 'downloaded' && s.error === 'busy') failed(t('android-busy'));
    else if (s.state === 'needs_permission') {
      waitingFor = { opener: opener, offer: offer };
      stop(); forget();
      allow(s.error === 'still_denied');
    }
  });
  function allow(denied) {
    draw(t('allow'), { error: denied ? t('allow-denied') : '', buttons: ['later', 'allow'] });
  }
  // Nothing is installed yet: end the download and give the till back.
  function stopNow() {
    var mine = run;
    if (!mine) return;
    part('text').textContent = t('wait');
    dlg().querySelector('[data-update-do="stop"]').hidden = true;
    send(mine.via === 'setup' || mine.setup ? '/api/setup/update-stop' : '/api/update/stop', { method: 'POST' }, 15000).then(function (r) {
      if (run !== mine || !r.ok) return; // too late: it installs, and the next report says so
      if (window.utAndroidUpdater) window.utAndroidUpdater.stopped();
      stop(); forget(); close();
    }).catch(function () { /* the next report shows how it stands */ });
  }
  // Allowed: go on without another press. The manager already said yes.
  function resumeAndroid() {
    if (!offer || offer.pin) { ask(); return; } // the PIN is never kept
    go();
  }

  // --- wiring ---------------------------------------------------------------

  document.addEventListener('click', function (e) {
    var near = function (sel) { return e.target && e.target.closest && e.target.closest(sel); };
    var b = near('[data-update-open]');
    if (b) {
      if (!dlg()) return;
      e.preventDefault();
      opener = b; waitingFor = null;
      var pin = b.closest('#power-panel') && document.getElementById('power-pin');
      typed = pin ? pin.value.trim() : '';
      if (b.closest('#power-panel')) document.getElementById('power-panel').close(); // it empties itself
      ask();
      return;
    }
    b = near('#update-progress [data-update-do]');
    if (!b) return;
    switch (b.getAttribute('data-update-do')) {
      case 'go': go(); break;
      case 'retry': ask(); break;
      case 'stop': stopNow(); break;
      case 'allow':
        if (!window.utAndroidUpdater || !window.utAndroidUpdater.openPermissionSettings()) failed(t('android-nobridge'));
        break;
      default: close(); // Not now, Close, or the store / download page opened
    }
  });
  document.addEventListener('keydown', function (e) {
    var d = dlg();
    if (e.key === 'Escape' && bare() && d && d.open && d.hasAttribute('data-ut-escape-close')) { e.preventDefault(); close(); return; }
    if (e.key !== 'Enter' || !e.target || !e.target.matches || !e.target.matches('[data-update-pin]')) return;
    e.preventDefault(); go();
  });
  document.addEventListener('close', function (e) {
    if (!e.target || e.target !== dlg() || e.target.open) return; // open: opened again before this event came
    // Closed while an order holds the install: it goes on by itself, unseen.
    asks++;
    if (!quiet) forget(); else if (run) keep({ quiet: true });
    stop(); freeze(false); scrim(false); quiet = false;
    part('pin').value = ''; typed = ''; waitingFor = null;
    if (opener && opener.isConnected && opener.getClientRects().length) opener.focus({ preventScroll: true });
  }, true);

  // A page that loads while an update runs, or right after it.
  function resume() {
    var d = dlg();
    if (d && !run && said(d.getAttribute('data-updated'))) { done(plain(d.getAttribute('data-running')), false); return; }
    var k = d && kept();
    if (!k || run) return;
    if (plain(dlg().getAttribute('data-running')) === k.version && k.then === 'restart') { done(k.version, false); return; }
    if (k.via === 'android' || k.quiet) return; // the shell's next report shows it; or closed, and it goes on by itself
    run = { via: k.via, then: k.then, version: k.version, at: k.at, active: false, misses: 0, heard: Date.now() };
    var mine = run;
    get(k.via === 'power' ? '/api/power/update-status' : (k.via === 'setup' ? '/api/setup/update-status' : '/api/update/status')).then(function (r) {
      return r.ok && !r.redirected ? r.json() : null;
    }).then(function (j) {
      if (run !== mine) return;
      var st = j && j.data, step = st && (st.step || st.state);
      if (!st || step === 'idle' || step === 'stopped') { stop(); if (st) forget(); return; } // not ours to see, or over
      mine.active = true; poll();
    }).catch(function () { if (run === mine) { mine.active = true; poll(); } });
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', resume);
  else resume();
})();
