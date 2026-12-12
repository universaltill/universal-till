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
  window.UTAddressList = { decorate: decorate, visibleRows: visibleRows, houseValue: houseValue };
})();
