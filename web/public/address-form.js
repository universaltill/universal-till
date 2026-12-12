// The shared address form (Shop details and every customer address): one
// search box with type-ahead (3 characters, debounced, stale answers dropped),
// a short scrolling list, and the standard fields. Picking a row fills the
// fields; "Enter the address manually" just focuses them. Finding nothing is a
// normal outcome and shows nothing. Row text is written with textContent.
(function () {
  function rowText(a) {
    var line = a.line || [a.line1 || [a.number, a.street].filter(Boolean).join(' '), a.city].filter(Boolean).join(', ');
    return a.postcode && line.indexOf(a.postcode) < 0 ? line + ' ' + a.postcode : line;
  }
  Array.prototype.forEach.call(document.querySelectorAll('[data-address-form]'), function (root) {
    var form = root.closest('form');
    if (!form || !window.UTAddressList) return;
    var prefix = root.getAttribute('data-prefix');
    var cityName = root.getAttribute('data-cityname');
    var search = root.querySelector('[data-addr-search]');
    var list = root.querySelector('[data-addr-list]');
    var attr = root.querySelector('[data-addr-attr]');
    function fld(k) { return k === 'city' ? form.elements[cityName] : form.elements[prefix + '_' + k]; }
    function set(k, v) {
      var el = fld(k); if (!el) return;
      el.value = v || '';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    }
    function country() {
      var sel = root.getAttribute('data-country-sel');
      var el = sel ? document.querySelector(sel) : fld('country');
      return (el && el.value) || root.getAttribute('data-country') || '';
    }
    function close() { list.hidden = true; list.textContent = ''; attr.hidden = true; }
    function pick(a) {
      set('line1', a.line1 || [a.number, a.street].filter(Boolean).join(' ') || a.line);
      ['line2', 'line3', 'line4', 'region', 'city', 'postcode'].forEach(function (k) { if (a[k] || k === 'line2') set(k, a[k] || ''); });
      if (a.line3 || a.line4) showExtra();
      var cf = fld('country'); if (cf && a.country) set('country', a.country);
      close();
      var l2 = fld('line2'); if (l2) l2.focus();
    }
    function showExtra() {
      Array.prototype.forEach.call(root.querySelectorAll('[data-addr-extra]'), function (e) { e.hidden = false; });
      var w = root.querySelector('[data-addr-add]'); if (w) w.hidden = true;
    }
    function show(d) {
      list.textContent = '';
      d.addresses.forEach(function (a, i) {
        var b = document.createElement('button');
        b.type = 'button'; b.className = 'sd-option'; b.setAttribute('role', 'option'); b.setAttribute('aria-selected', 'false');
        b.tabIndex = i === 0 ? 0 : -1; b.textContent = rowText(a);
        b.addEventListener('click', function () { pick(a); });
        list.appendChild(b);
      });
      list.hidden = false;
      attr.textContent = d.attribution || ''; attr.hidden = !d.attribution;
    }
    list.addEventListener('keydown', function (e) {
      var rows = Array.prototype.slice.call(list.querySelectorAll('[role=option]')), i = rows.indexOf(document.activeElement);
      if (i < 0) return;
      var n = e.key === 'ArrowDown' ? Math.min(rows.length - 1, i + 1) : e.key === 'ArrowUp' ? Math.max(0, i - 1) : -1;
      if (e.key === 'Escape') { close(); search.focus(); e.preventDefault(); return; }
      if (n < 0) return;
      e.preventDefault(); rows[i].tabIndex = -1; rows[n].tabIndex = 0; rows[n].focus();
    });
    search.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown') { var f = list.querySelector('[role=option]'); if (f) { e.preventDefault(); f.focus(); } }
    });
    UTAddressList.typeahead(search, { endpoint: root.getAttribute('data-endpoint'), country: country, onRows: show, onNone: close, onIdle: close });
    var add = root.querySelector('[data-addr-add-line]');
    if (add) add.addEventListener('click', function () { showExtra(); var l3 = fld('line3'); if (l3) l3.focus(); });
    root.querySelector('[data-addr-manual]').addEventListener('click', function () { close(); var l = fld('line1'); if (l) l.focus(); });
  });
  // Short "+ ..." buttons that open an optional block of the customer form on demand.
  Array.prototype.forEach.call(document.querySelectorAll('[data-toggle-block]'), function (b) {
    var blk = document.querySelector(b.getAttribute('data-toggle-block'));
    if (!blk) return;
    b.addEventListener('click', function () {
      blk.hidden = !blk.hidden;
      b.setAttribute('aria-expanded', blk.hidden ? 'false' : 'true');
      if (!blk.hidden) { var f = blk.querySelector('input, textarea'); if (f) f.focus(); }
    });
  });
  // A tick that hides a block while ticked (Billing "same as delivery address").
  Array.prototype.forEach.call(document.querySelectorAll('[data-hide-when-checked]'), function (cb) {
    var t = document.querySelector(cb.getAttribute('data-hide-when-checked'));
    if (!t) return;
    cb.addEventListener('change', function () { t.hidden = cb.checked; });
  });
})();
