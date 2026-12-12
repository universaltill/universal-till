// Address lookup result list (Shop details and the Customers form): a small
// fixed-height box that scrolls, with a search box above it that filters the
// rows as you type, client-side (no new request), and the number of rows.
// UTAddressList.decorate(box, list, {fallback, t}) is called after the rows
// (buttons with role=option) were added to list. Row text is read with
// textContent; every string comes from the page's own data-* attributes.
(function () {
  function fold(s) {
    s = String(s || '').toLowerCase();
    try { s = s.normalize('NFD').replace(/[̀-ͯ]/g, ''); } catch (e) { /* old engine: plain compare */ }
    return s;
  }
  function fmt(s, n) { return String(s || '').replace('%d', String(n)); }
  // visibleRows: the rows the filter has not hidden (keyboard navigation uses it).
  function visibleRows(list) {
    return Array.prototype.filter.call(list.querySelectorAll('[role=option]'), function (r) { return !r.hidden; });
  }
  function decorate(box, list, o) {
    var t = o.t || {};
    var rows = Array.prototype.slice.call(list.querySelectorAll('[role=option]'));
    var bar = box.querySelector('[data-al-bar]');
    if (bar) bar.parentNode.removeChild(bar);
    bar = document.createElement('div');
    bar.setAttribute('data-al-bar', '');
    bar.style.cssText = 'display:grid;gap:.3rem;margin-block-end:.4rem';
    var input = document.createElement('input');
    input.type = 'search'; input.autocomplete = 'off'; input.spellcheck = false;
    input.placeholder = t.filter || ''; input.setAttribute('aria-label', t.filter || '');
    input.setAttribute('data-al-filter', ''); input.dir = 'auto'; input.enterKeyHint = 'search';
    input.style.cssText = 'inline-size:100%;box-sizing:border-box;min-block-size:44px';
    var count = document.createElement('p');
    count.className = 'muted'; count.setAttribute('role', 'status'); count.setAttribute('aria-live', 'polite');
    count.setAttribute('data-al-count', ''); count.style.margin = '0';
    bar.appendChild(input); bar.appendChild(count);
    if (o.fallback && t.fallback) {
      var fb = document.createElement('p');
      fb.className = 'muted'; fb.setAttribute('data-al-fallback', ''); fb.style.margin = '0'; fb.textContent = t.fallback;
      bar.appendChild(fb);
    }
    // Streets only, or hardly any house rows: a House number / flat box next
    // to the list, so the cashier can finish the address by typing "124" and
    // picking the street (the page joins them). Never required.
    var withNumber = rows.filter(function (r) { return r.getAttribute('data-has-number') === '1'; }).length;
    if (t.house && (o.streetOnly || withNumber < rows.length || withNumber < 3)) {
      var hl = document.createElement('label');
      hl.style.cssText = 'display:grid;gap:.2rem';
      hl.appendChild(document.createTextNode(t.house));
      var hi = document.createElement('input');
      hi.type = 'text'; hi.autocomplete = 'off'; hi.spellcheck = false; hi.dir = 'auto'; hi.maxLength = 30;
      hi.setAttribute('data-al-house', ''); hi.enterKeyHint = 'done';
      hi.style.cssText = 'inline-size:100%;box-sizing:border-box;min-block-size:44px;max-inline-size:14rem';
      hl.appendChild(hi);
      bar.appendChild(hl);
    }
    list.parentNode.insertBefore(bar, list);
    var none = document.createElement('p');
    none.className = 'muted'; none.hidden = true; none.setAttribute('data-al-none', ''); none.textContent = t.none || '';
    list.parentNode.insertBefore(none, list.nextSibling);
    function apply() {
      var q = fold(input.value).trim().split(/\s+/).filter(Boolean);
      var shown = 0;
      rows.forEach(function (r) {
        var hay = fold(r.textContent);
        var ok = q.every(function (w) { return hay.indexOf(w) >= 0; });
        r.hidden = !ok; r.style.display = ok ? '' : 'none';
        if (ok) shown++;
      });
      var tab = visibleRows(list); rows.forEach(function (r) { r.tabIndex = -1; }); if (tab[0]) tab[0].tabIndex = 0;
      count.textContent = shown === 1 ? (t.count_one || '') : fmt(t.count, shown);
      none.hidden = shown !== 0;
      list.hidden = shown === 0;
    }
    input.addEventListener('input', apply);
    input.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown') { var v = visibleRows(list); if (v[0]) { e.preventDefault(); v[0].focus(); } }
      else if (e.key === 'Enter') { e.preventDefault(); var w = visibleRows(list); if (w.length === 1) w[0].click(); }
    });
    apply();
    return input;
  }
  // houseValue: what was typed in the House number / flat box ('' when absent).
  function houseValue(box) { var h = box && box.querySelector('[data-al-house]'); return h ? h.value.trim() : ''; }
  // typeahead(input, o): one box for an address or a postcode. After three
  // characters, and 350 ms without typing, it POSTs {mode: search, q, country}
  // to o.endpoint; a newer keystroke aborts the older request, and an answer
  // that is no longer current is dropped. o.onRows(data), o.onNone(code) get the
  // result; o.onIdle() when the box is cleared or too short. Offline: o.onNone('offline').
  function typeahead(input, o) {
    var timer = 0, ctl = null, seq = 0;
    function run() {
      var q = input.value.trim();
      if (ctl) { ctl.abort(); ctl = null; }
      if (q.length < 3) { if (o.onIdle) o.onIdle(); return; }
      if (navigator.onLine === false) { o.onNone('offline'); return; }
      var mine = ++seq;
      ctl = (typeof AbortController === 'function') ? new AbortController() : null;
      var body = new URLSearchParams();
      body.set('mode', 'search'); body.set('q', q); body.set('country', o.country ? o.country() : '');
      if (o.onBusy) o.onBusy(true);
      fetch(o.endpoint, { method: 'POST', credentials: 'same-origin', cache: 'no-store', signal: ctl ? ctl.signal : undefined,
        headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }, body: body })
        .then(function (res) { return res.json().catch(function () { return {}; }).then(function (j) { return { ok: res.ok, j: j }; }); })
        .then(function (r) {
          if (mine !== seq) return; // a newer search is running
          var d = r.j && r.j.data;
          if (!r.ok || !d || !d.addresses || !d.addresses.length) { o.onNone((r.j && r.j.error && r.j.error.code) || 'unavailable'); return; }
          o.onRows(d);
        })
        .catch(function (e) { if (mine === seq && !(e && e.name === 'AbortError')) o.onNone('unavailable'); })
        .then(function () { if (mine === seq && o.onBusy) o.onBusy(false); });
    }
    input.addEventListener('input', function () { clearTimeout(timer); timer = setTimeout(run, 350); });
    input.addEventListener('keydown', function (e) { if (e.key === 'Enter') { e.preventDefault(); clearTimeout(timer); run(); } });
    return { run: run };
  }
  window.UTAddressList = { typeahead: typeahead, decorate: decorate, visibleRows: visibleRows, houseValue: houseValue };
})();
