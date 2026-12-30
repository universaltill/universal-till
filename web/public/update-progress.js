/* The update box: after a person presses "Update now" (Settings or the
 * status bar) the page behind is blocked and #update-progress (base.html)
 * shows the step and a bar until the new version answers. Owner decision
 * 2026-12-29. Non-modal .show() over #ut-scrim, so the status bar and Lock
 * stay reachable, and "Keep selling" hides it while the download goes on.
 * Never opened for a nightly update: nobody asked for that one.
 * Every string rides in the dialog's data-t-* attributes.
 * UT.updateBar draws the same bar inside the Power panel.
 */
(function () {
  'use strict';
  var UT = window.UT = window.UT || {};
  var POLL_MS = 700, SLOW_POLLS = 260; // about three minutes without an answer
  var run = null; // {target, hidden, active, misses, timer}

  function dlg() { return document.getElementById('update-progress'); }
  function t(key) { var d = dlg(); return (d && d.getAttribute('data-t-' + key)) || ''; }
  function fill(tpl, v) { return tpl.replace('%s', String(v)); }
  function nf(n, opts) {
    try { return new Intl.NumberFormat(document.documentElement.lang || undefined, opts).format(n); }
    catch (e) { return String(n); }
  }
  function mb(n) { return fill(t('megabytes'), nf(n / 1e6, { maximumFractionDigits: 1, minimumFractionDigits: 1 })); }

  function stepText(st) {
    if (st.retrying && (st.step === 'checking' || st.step === 'downloading')) return fill(t('retrying'), st.attempt);
    return t(st.step) || t('checking');
  }
  // Draws one state into el: the step, the bar, and percent plus megabytes.
  // Without a known size the bar only moves, it claims no amount.
  UT.updateBar = function (el, st) {
    if (!el) return;
    if (!el.firstChild) {
      var p = document.createElement('p'), b = document.createElement('progress'), a = document.createElement('p');
      p.className = 'update-step'; p.setAttribute('role', 'status');
      a.className = 'muted update-amount';
      b.max = 100;
      el.append(p, b, a);
    }
    var step = el.children[0], bar = el.children[1], amount = el.children[2], text = stepText(st);
    if (step.textContent !== text) step.textContent = text; // announced once per step
    bar.setAttribute('aria-label', text);
    if (st.step === 'downloading' && st.bytes_total > 0) {
      var pct = Math.min(100, Math.floor(st.bytes_done * 100 / st.bytes_total));
      bar.value = pct;
      amount.textContent = nf(pct / 100, { style: 'percent' }) + ' · ' + mb(st.bytes_done) + ' / ' + mb(st.bytes_total);
    } else {
      bar.removeAttribute('value');
      amount.textContent = st.step === 'downloading' && st.bytes_done > 0 ? mb(st.bytes_done) : '';
    }
  };

  function part(name) { var d = dlg(); return d && d.querySelector('[data-update-' + name + ']'); }
  function show() {
    var d = dlg();
    if (d && !d.open && !(run && run.hidden)) d.show();
  }
  function paint(st) {
    var d = dlg();
    if (!d) return;
    part('error').textContent = '';
    part('bar').hidden = false;
    part('hide').hidden = st.step === 'restarting';
    part('close').hidden = true;
    UT.updateBar(part('bar'), st);
    show();
  }
  function stop() { if (run) clearTimeout(run.timer); run = null; }
  // The end of a try that changed nothing: the reason, and a way out.
  function end(text) {
    stop();
    var d = dlg();
    if (!d) return;
    part('bar').hidden = true;
    part('error').textContent = text || t('failed');
    part('hide').hidden = true;
    part('close').hidden = false;
    if (!d.open) d.show();
    part('close').focus({ preventScroll: true });
  }
  function reload() { stop(); if (UT.reload) UT.reload('update-restarted'); else location.reload(); }

  function poll() {
    var mine = run;
    if (!mine) return;
    function again() { if (run === mine) mine.timer = setTimeout(poll, POLL_MS); }
    fetch('/api/update/status', { cache: 'no-store', credentials: 'same-origin' }).then(function (r) {
      if (run !== mine) return null;
      // Signed out by the restart, or a version without this route.
      if (r.redirected || (r.status >= 400 && r.status < 500)) { reload(); return null; }
      if (!r.ok) throw new Error('status');
      return r.json();
    }).then(function (j) {
      if (run !== mine) return;
      var st = j && j.data;
      if (!st) throw new Error('status');
      mine.misses = 0;
      if (st.step === 'failed') { end(st.error); return; }
      if (st.step === 'idle') {
        if (mine.target && st.running_version === mine.target) { reload(); return; }
        if (mine.active) { end(t('uptodate')); return; }
      } else {
        mine.active = true;
        if (st.step === 'restarting') {
          mine.restarts = (mine.restarts || 0) + 1;
          if (mine.restarts > SLOW_POLLS) { end(t('pending')); return; }
        }
        paint(st);
      }
      again();
    }).catch(function () { // the till is down while it restarts
      if (run !== mine) return;
      if (++mine.misses > SLOW_POLLS) { end(t('pending')); return; }
      if (mine.active) paint({ step: 'restarting' });
      again();
    });
  }

  // pressed: the request is on its way; started: the till has accepted it.
  UT.updateBox = {
    pressed: function () { stop(); paint({ step: 'checking' }); },
    started: function (version) {
      stop();
      run = { target: version || '', hidden: false, active: true, misses: 0 };
      paint({ step: 'checking' });
      poll();
    },
    failed: end
  };

  function isApply(e) {
    var d = e.detail || {}, c = d.requestConfig || {}, p = d.pathInfo || {};
    return String(c.path || p.requestPath || '').split('?')[0] === '/api/update/apply';
  }
  document.addEventListener('htmx:beforeRequest', function (e) { if (isApply(e)) UT.updateBox.pressed(); });
  document.addEventListener('htmx:afterRequest', function (e) {
    if (!isApply(e)) return;
    var res = null;
    try { res = JSON.parse(e.detail.xhr.responseText); } catch (err) { /* not our envelope */ }
    var data = res && res.data;
    if (data && data.started) UT.updateBox.started(data.version);
    else if (data && data.already_current) end(data.message);
    else end(res && typeof res.error === 'string' ? res.error : '');
  });

  document.addEventListener('click', function (e) {
    var b = e.target && e.target.closest && e.target.closest('#update-progress button');
    if (!b) return;
    if (run) run.hidden = true;
    dlg().close();
  });
})();
