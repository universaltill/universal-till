// Find address on the customer form: one box to type an address or a postcode
// (type-ahead after 3 characters), a postcode button, a scrolling filtered
// list, a House number / flat box when only streets are listed, and "Enter the
// address manually" always there. Used by the main address and by the Invoice
// and Delivery address blocks (each [data-cust-address] block is independent).
// The lookup is an aid: not finding an address is a normal path, never an
// error. Row text is written with textContent.
(function () {
  Array.prototype.forEach.call(document.querySelectorAll('[data-cust-address]'), function (root) {
    var form = root.closest('form');
    var prefix = root.getAttribute('data-prefix') || 'address';
    function fld(k) { return form.elements[prefix + '_' + k]; }
    var target = fld('line1');
    var pc = fld('postcode');
    var addLine = root.querySelector('[data-cust-add-line]');
    if (addLine) addLine.addEventListener('click', function () {
      Array.prototype.forEach.call(root.querySelectorAll('[data-cust-extra]'), function (e) { e.hidden = false; });
      addLine.hidden = true;
      var l3 = fld('line3'); if (l3) l3.focus();
    });
    var find = root.querySelector('[data-cust-find]');
    var search = root.querySelector('[data-cust-search]');
    var box = root.querySelector('[data-cust-results]');
    var list = root.querySelector('[data-cust-list]');
    var attr = root.querySelector('[data-cust-attribution]');
    var note = root.querySelector('[data-cust-note]');
    var defaultNote = note.textContent;
    var t = function (k) { return root.getAttribute('data-t-' + k) || defaultNote; };
    var numberAfter = false;
    function close() {
      box.hidden = true; list.textContent = '';
      var b = box.querySelector('[data-al-bar]'); if (b) b.remove();
      var n = box.querySelector('[data-al-none]'); if (n) n.remove();
    }
    function say(k) { note.textContent = t(k); }
    function street(a, num) { var n = a.number || num || ''; return (numberAfter ? [a.street || '', n] : [n, a.street || '']).filter(Boolean).join(' ').trim(); }
    function line(a, num) {
      if (!a.street && (a.line || a.line1)) return a.line || [a.line1, a.city].filter(Boolean).join(', ');
      return [street(a, num), a.city].filter(Boolean).join(', ');
    }
    function rowText(a) { return a.line ? a.line : (a.postcode ? line(a) + ' ' + a.postcode : line(a)); }
    list.addEventListener('keydown', function (e) {
      var rows = UTAddressList.visibleRows(list), i = rows.indexOf(document.activeElement);
      if (i < 0) return;
      var n = e.key === 'ArrowDown' ? Math.min(rows.length - 1, i + 1) : e.key === 'ArrowUp' ? Math.max(0, i - 1) : -1;
      if (n < 0) return;
      e.preventDefault(); rows[i].tabIndex = -1; rows[n].tabIndex = 0; rows[n].focus();
    });
    function show(d, fromSearch) {
      close();
      numberAfter = !!d.number_after;
      d.addresses.forEach(function (a) {
        var b = document.createElement('button');
        b.type = 'button'; b.className = 'btn secondary'; b.setAttribute('role', 'option'); b.setAttribute('data-has-number', a.number ? '1' : '0');
        b.style.minBlockSize = '44px'; b.style.textAlign = 'start'; b.style.justifyContent = 'flex-start';
        b.setAttribute('tabindex', list.children.length ? '-1' : '0');
        b.textContent = rowText(a);
        b.addEventListener('click', function () {
          var num = a.number ? '' : UTAddressList.houseValue(box);
          // The standard address: line 1 (number + street, or the building), lines 2-4, city, region, postcode, country.
          var l1 = a.line1 || street(a, num);
          if (!a.number && num && a.line1 === undefined) l1 = street(a, num);
          if (!a.number && num && a.line1) l1 = (numberAfter ? [a.line1, num] : [num, a.line1]).join(' ');
          target.value = l1 || a.line || '';
          ['line2', 'line3', 'line4', 'city', 'region'].forEach(function (k) { var f = fld(k); if (f && (a[k] || k === 'line2' || k === 'city')) f.value = a[k] || ''; });
          var ex = root.querySelectorAll('[data-cust-extra]');
          if ((a.line3 || a.line4) && ex.length) { Array.prototype.forEach.call(ex, function (e) { e.hidden = false; }); if (addLine) addLine.hidden = true; }
          if (pc) pc.value = a.postcode || d.postcode || pc.value;
          var cf = fld('country'); if (cf && (a.country || country())) cf.value = a.country || country();
          close(); say(a.number || num || a.line || a.line1 ? 'filled' : 'filled-street'); target.focus();
        });
        list.appendChild(b);
      });
      attr.textContent = d.attribution || ''; attr.hidden = !d.attribution;
      box.hidden = false; say(fromSearch ? 'search-pick' : (d.exact ? 'pick' : 'nearby'));
      var filter = UTAddressList.decorate(box, list, { fallback: !!d.fallback, streetOnly: !!d.street_only, t: { house: t('list-house'), filter: t('list-filter'), count: t('list-count'), count_one: t('list-count-one'), none: t('list-none'), fallback: t('list-fallback') } });
      var first = list.querySelector('[role=option]');
      // While typing in the search box keep focus there; otherwise move to the list.
      if (!fromSearch) { if (filter && list.querySelectorAll('[role=option]').length > 8) filter.focus(); else if (first) first.focus(); }
    }
    var country = function () { return root.getAttribute('data-country') || ''; };
    var endpoint = root.getAttribute('data-lookup-endpoint');
    if (search) {
      UTAddressList.typeahead(search, {
        endpoint: endpoint, country: country,
        onRows: function (d) { show(d, true); },
        onNone: function (code) {
          close(); box.hidden = false; // the manual button below stays visible
          say(code === 'offline' ? 'offline' : code === 'busy' ? 'busy' : 'search-none');
        },
        onIdle: function () { close(); say('search-hint'); }
      });
    }
    if (find && pc) {
      find.addEventListener('click', function () {
        close();
        if (!pc.value.trim()) { pc.focus(); return; }
        if (navigator.onLine === false) { say('offline'); return; }
        find.disabled = true;
        var body = new URLSearchParams();
        body.set('postcode', pc.value.trim());
        body.set('country', country());
        fetch(endpoint, { method: 'POST', credentials: 'same-origin', cache: 'no-store', headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }, body: body })
          .then(function (res) { return res.json().catch(function () { return {}; }).then(function (j) { return { ok: res.ok, j: j }; }); })
          .then(function (r) {
            var d = r.j && r.j.data;
            if (!r.ok || !d || !d.addresses || !d.addresses.length) {
              var code = (r.j && r.j.error && r.j.error.code) || 'unavailable';
              box.hidden = false; say(code === 'not_found' ? 'search-none' : code); return;
            }
            show(d, false);
          }).catch(function () { box.hidden = false; say('unavailable'); })
          .then(function () { find.disabled = false; });
      });
    }
    root.querySelector('[data-cust-manual]').addEventListener('click', function () { close(); target.focus(); });
  });
})();
