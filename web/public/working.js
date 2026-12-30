/* The one "in progress" window for anything that can take a while: a spinner
 * and what is happening, over the shared #ut-scrim. Owner decision 2026-12-29.
 * Non-modal .show(): the status bar and Lock stay reachable.
 *
 *   data-working="text"        on an htmx button or form, or around it
 *   end = UT.working(text)     from a script; end() takes it away again
 *   UT.during(text, promise)   the same until the promise settles
 *
 * It opens after SHOW_MS, so a quick answer never flashes a window, and offers
 * Close after CLOSE_MS, so a dead network never locks the till's page. Close
 * only hides the window, the work goes on. No strings here: base.html's
 * #ut-working carries the translated fallback.
 */
(function () {
  'use strict';
  var UT = window.UT = window.UT || {};
  var SHOW_MS = 350, CLOSE_MS = 12000;
  var jobs = [], showTimer = 0, closeTimer = 0, back = null;

  function dlg() { return document.getElementById('ut-working'); }
  function part(name) { return dlg().querySelector('[data-working-' + name + ']'); }
  function paint() {
    var d = dlg(), job = jobs[jobs.length - 1];
    if (!d || !job) return;
    var text = job.text || d.getAttribute('data-t-wait');
    if (part('text').textContent !== text) part('text').textContent = text;
    if (d.open) return;
    back = document.activeElement;
    part('close').hidden = true;
    d.show();
    part('text').focus({ preventScroll: true });
    clearTimeout(closeTimer);
    closeTimer = setTimeout(function () { part('close').hidden = false; }, CLOSE_MS);
  }
  function hide() {
    var d = dlg();
    clearTimeout(showTimer); showTimer = 0;
    clearTimeout(closeTimer);
    if (!d || !d.open) return;
    var had = d.contains(document.activeElement) || document.activeElement === document.body;
    d.close();
    if (had && back && back.isConnected && !back.disabled) back.focus({ preventScroll: true });
    back = null;
  }
  UT.working = function (text) {
    var job = { text: text || '' };
    jobs.push(job);
    if (dlg() && dlg().open) paint();
    else if (!showTimer) showTimer = setTimeout(function () { showTimer = 0; paint(); }, SHOW_MS);
    return function () {
      var i = jobs.indexOf(job);
      if (i < 0) return;
      jobs.splice(i, 1);
      if (jobs.length) { if (dlg() && dlg().open) paint(); } else hide();
    };
  };
  UT.during = function (text, promise) {
    var end = UT.working(text);
    promise.then(end, end);
    return promise;
  };

  // htmx: keyed by the request itself, so a button swapped away by its own
  // answer still ends its window.
  var open = new Map();
  document.addEventListener('htmx:beforeSend', function (e) {
    var d = e.detail || {}, el = d.elt && d.elt.closest && d.elt.closest('[data-working]');
    if (el && d.xhr) open.set(d.xhr, UT.working(el.getAttribute('data-working')));
  });
  function ended(e) {
    var x = e.detail && e.detail.xhr, end = x && open.get(x);
    if (end) { open.delete(x); end(); }
  }
  // beforeSwap first: the answer may replace the element these events rise from.
  ['htmx:beforeSwap', 'htmx:afterRequest', 'htmx:sendError', 'htmx:sendAbort', 'htmx:timeout'].forEach(function (n) {
    document.addEventListener(n, ended);
  });

  document.addEventListener('click', function (e) {
    if (e.target && e.target.closest && e.target.closest('#ut-working [data-working-close]')) hide();
  });
  // Back to a page the browser kept: its old window must not still be open.
  window.addEventListener('pageshow', function (e) { if (e.persisted) { jobs = []; hide(); } });
})();
