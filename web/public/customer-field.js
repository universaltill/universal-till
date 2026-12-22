// The customer field in plugin forms (owner 2026-12-16; web/ui/partials/
// pluginview/controls.html). Core draws it; this only drives it: search as you
// type (2+ characters), the user's recent picks, picking (writes the id into
// the hidden input, shows the customer card), and "New customer" (the typed
// name, phone and email are posted with the form; core matches or creates on
// save). All text comes from the field's data-t-* attributes; names are set
// with textContent, never innerHTML. Delegated, so fields htmx swaps in work.
(function () {
  // A shell script (base.html <head>, loaded once per document): the
  // delegated listeners below must outlive page swaps. Inside #ut-page the
  // persistent shell dropped them on the first navigation away and this guard
  // then kept them from coming back (owner 2026-12-16: "New customer" did
  // nothing in the sale-screen popup). The guard only stops a double load.
  if (window.UTCustomerField) return;
  window.UTCustomerField = true;
  var timers = new WeakMap(), seqs = new WeakMap();
  function C() { return window.UTCustomers; }
  function el(f, sel) { return f.querySelector(sel); }
  function t(f, k) { return f.getAttribute('data-t-' + k) || ''; }
  function min(f) { return parseInt(f.getAttribute('data-min'), 10) || 2; }

  function clearNew(f) {
    f.querySelectorAll('[data-cust-new] input').forEach(function (i) {
      if (i.type === 'checkbox') i.checked = false; else i.value = '';
    });
    var m = el(f, '[data-cust-matches]'); if (m) m.textContent = '';
    var mt = el(f, '[data-cust-matches-title]'); if (mt) mt.hidden = true;
  }
  function showFind(f) {
    var n = el(f, '[data-cust-new]'); if (n) n.hidden = true;
    el(f, '[data-cust-find]').hidden = false;
  }
  function loadCard(f, id) {
    var card = el(f, '[data-cust-card]');
    if (!card) return;
    card.textContent = '';
    if (!id || !window.htmx) return;
    window.htmx.ajax('GET', '/ui/customer-card/' + encodeURIComponent(id), { target: card, swap: 'innerHTML' })
      .catch(function () { card.textContent = ''; });
  }
  function choose(f, c) {
    el(f, '[data-cust-id]').value = c.id;
    var name = el(f, '[data-cust-chosen-name]');
    name.textContent = '';
    var n = document.createElement('bdi'); n.textContent = c.name; name.appendChild(n);
    if (c.phone_tail) { var p = document.createElement('bdi'); p.dir = 'ltr'; p.className = 'muted'; p.textContent = ' ' + c.phone_tail; name.appendChild(p); }
    clearNew(f);
    el(f, '[data-cust-chosen]').hidden = false;
    el(f, '[data-cust-find]').hidden = true;
    var nw = el(f, '[data-cust-new]'); if (nw) nw.hidden = true;
    C().markPicked(c.id, function () { loadCard(f, c.id); });
  }
  function unchoose(f) {
    el(f, '[data-cust-id]').value = '';
    el(f, '[data-cust-chosen]').hidden = true;
    loadCard(f, '');
    showFind(f);
    var q = el(f, '[data-cust-q]'); if (q) q.focus();
    search(f);
  }
  function search(f) {
    var q = el(f, '[data-cust-q]'), status = el(f, '[data-cust-status]'), list = el(f, '[data-cust-results]');
    var term = q.value.trim();
    var my = (seqs.get(f) || 0) + 1; seqs.set(f, my);
    if (Array.from(term).length < min(f)) {
      list.textContent = ''; status.textContent = t(f, 'hint');
      recent(f);
      return;
    }
    var rt = el(f, '[data-cust-recent-title]'); if (rt) rt.hidden = true;
    var rl = el(f, '[data-cust-recent]'); if (rl) rl.textContent = '';
    C().search(term, function (rows) {
      if (seqs.get(f) !== my) return;
      C().rows(list, rows, function (c) { choose(f, c); });
      status.textContent = rows.length ? '' : t(f, 'empty');
      reveal(list);
    }, function () { if (seqs.get(f) === my) status.textContent = t(f, 'error'); });
  }
  function recent(f) {
    var rl = el(f, '[data-cust-recent]'), rt = el(f, '[data-cust-recent-title]');
    if (!rl) return;
    C().recent(function (rows) {
      C().rows(rl, rows, function (c) { choose(f, c); });
      if (rt) rt.hidden = rows.length === 0;
    });
  }
  // matches: while a new customer's phone or email is typed, list existing
  // customers with that phone (the server's search) so staff can use one.
  function matches(f) {
    var ph = el(f, '[data-cust-new-phone]'), list = el(f, '[data-cust-matches]'), title = el(f, '[data-cust-matches-title]');
    if (!ph || !list) return;
    var digits = ph.value.replace(/[^0-9]/g, '');
    if (digits.length < 6) { list.textContent = ''; title.hidden = true; return; }
    C().search(ph.value.trim(), function (rows) {
      C().rows(list, rows, function (c) { choose(f, c); });
      title.hidden = rows.length === 0;
      reveal(list);
    }, function () {});
  }
  // Keep the results above the on-screen keyboard (tester round 3,
  // 1024x600: they appeared under it). osk.js owns the geometry.
  function reveal(list) {
    if (window.UTOSK && window.UTOSK.reveal && list && list.firstElementChild) window.UTOSK.reveal(list);
  }
  function field(e) { return e.target.closest && e.target.closest('[data-cust-field]'); }

  document.addEventListener('input', function (e) {
    var f = field(e); if (!f) return;
    if (e.target.matches('[data-cust-q]')) {
      clearTimeout(timers.get(f));
      timers.set(f, setTimeout(function () { search(f); }, 250));
    } else if (e.target.matches('[data-cust-new-phone]')) {
      clearTimeout(timers.get(f));
      timers.set(f, setTimeout(function () { matches(f); }, 300));
    }
  });
  document.addEventListener('keydown', function (e) {
    var f = field(e); if (!f || e.key !== 'Enter' || !e.target.matches('[data-cust-q]')) return;
    e.preventDefault(); clearTimeout(timers.get(f)); search(f);
  });
  document.addEventListener('click', function (e) {
    var f = field(e); if (!f) return;
    if (e.target.closest('[data-cust-change]')) { e.preventDefault(); unchoose(f); }
    else if (e.target.closest('[data-cust-add]')) {
      e.preventDefault();
      el(f, '[data-cust-find]').hidden = true;
      var nw = el(f, '[data-cust-new]'); nw.hidden = false;
      var nm = el(f, '[data-cust-new-name]');
      if (!nm.value) nm.value = el(f, '[data-cust-q]').value.trim();
      nm.focus();
    } else if (e.target.closest('[data-cust-back]')) { e.preventDefault(); clearNew(f); showFind(f); }
  });
  function init(root) {
    (root.querySelectorAll ? root : document).querySelectorAll('[data-cust-field]:not([data-cust-ready])').forEach(function (f) {
      f.setAttribute('data-cust-ready', '');
      var id = el(f, '[data-cust-id]').value;
      if (id) { C().markPicked(id, function () { loadCard(f, id); }); return; }
      search(f);
    });
  }
  if (window.UT && UT.ready) UT.ready(function () { init(document); });
  else if (document.readyState !== 'loading') init(document);
  else document.addEventListener('DOMContentLoaded', function () { init(document); }, { once: true });
  document.addEventListener('htmx:load', function (e) { init(e.target); });
})();
