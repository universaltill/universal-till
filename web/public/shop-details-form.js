// Settings > Shop details: the address form's own behaviour.
//  - inline validation per field (no modal): a required field that is empty,
//    or a phone/email/website that is malformed, is marked aria-invalid with
//    its message under the field; Save stays disabled, and the line beside it
//    names what is missing. Only this form's Save asks for these details:
//    nothing in selling depends on them (offline-first).
//  - the country picker: typing a country's name sets its code.
//  - "Find address": the till's server looks the postcode up (an aid only,
//    never required: the address can always be typed). Only the country and
//    the postcode are sent, on the press.
//  - the long consent text is clipped to two lines with a More button.
(function () {
  'use strict';
  var form = document.getElementById('shop-details-form');
  if (!form) return;
  var save = form.querySelector('[data-sd-save]');
  var blocked = form.querySelector('[data-sd-blocked]');
  var required = Array.prototype.slice.call(form.querySelectorAll('[data-required]'));
  var touched = new WeakSet();
  var attempted = false;

  function visibleInput(el) {
    if (el.type === 'hidden') return form.querySelector('[data-sd-country-input]') || el;
    return el;
  }
  function labelText(el) {
    var v = visibleInput(el);
    var l = v.id ? form.querySelector('label[for="' + v.id + '"]') : null;
    return l ? l.textContent.trim() : '';
  }
  function errBox(el) {
    var box = visibleInput(el).closest('.sd-field');
    return box ? box.querySelector('[data-sd-error]') : null;
  }
  function problem(el) {
    var v = (el.value || '').trim();
    var isReq = el.hasAttribute('data-required');
    if (!v) return isReq ? 'required' : '';
    var kind = el.getAttribute('data-kind');
    if (kind === 'email' && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v)) return 'email';
    if (kind === 'phone' && (!/^[0-9+()\-. ]+$/.test(v) || !/[0-9]/.test(v) || v.length > 32)) return 'phone';
    if (kind === 'website' && (/\s/.test(v) || v.indexOf('.') < 0)) return 'website';
    return '';
  }
  function show(el, p) {
    var box = errBox(el), v = visibleInput(el);
    if (!box) return;
    if (p) {
      box.textContent = form.getAttribute('data-' + p + '-text') || '';
      box.hidden = false;
      v.setAttribute('aria-invalid', 'true');
      v.setAttribute('aria-describedby', (box.id = box.id || 'sd-err-' + (v.id || v.name)));
    } else {
      box.hidden = true;
      v.removeAttribute('aria-invalid');
      v.removeAttribute('aria-describedby');
    }
  }
  var all = Array.prototype.slice.call(form.querySelectorAll('[data-kind="website"], [data-required]'));
  var paid = form.getAttribute('data-paid') === '1';
  var tier2 = ['details_postcode', 'details_company', 'details_line1', 'details_line2', 'details_line3', 'details_line4', 'details_region', 'details_contact_name', 'details_phone', 'details_email', 'details_website'];
  // On the local plan a form with every address and contact field empty is
  // the way to erase them from this till (the card says so): only the town or
  // city is then required. A paid plan always needs every required field.
  function erasing() {
    if (paid) return false;
    return tier2.every(function (n) { var e = form.elements[n]; return !e || !e.value.trim(); });
  }
  function refresh() {
    var missing = [];
    var erase = erasing();
    all.forEach(function (el) {
      var p = problem(el);
      if (erase && el.name !== 'city') p = '';
      if (p && (attempted || touched.has(el))) show(el, p); else if (!p) show(el, '');
      if (p) missing.push(labelText(el) || el.name);
    });
    var ok = missing.length === 0;
    save.disabled = !ok;
    blocked.textContent = ok ? '' : (form.getAttribute('data-missing-text') || '').replace('%s', missing.join(', '));
  }
  all.forEach(function (el) {
    var v = visibleInput(el);
    v.addEventListener('blur', function () { touched.add(el); refresh(); });
    v.addEventListener('input', refresh);
  });

  // Country picker (only present while the shop has no real country).
  var cin = form.querySelector('[data-sd-country-input]');
  var ccode = form.querySelector('[data-sd-country-code]');
  if (cin && ccode) {
    var opts = Array.prototype.slice.call(document.querySelectorAll('#sd-country-list option'));
    cin.addEventListener('input', function () {
      var q = cin.value.trim().toLowerCase(), code = '';
      for (var i = 0; i < opts.length; i++) {
        if (opts[i].value.toLowerCase() === q) { code = opts[i].getAttribute('data-code'); break; }
      }
      ccode.value = code;
      refresh();
    });
  }

  // "Add another line": reveals address lines 3 and 4 (open already when they hold a value).
  var addLine = form.querySelector('[data-sd-add-line]');
  if (addLine) addLine.addEventListener('click', function () {
    Array.prototype.forEach.call(form.querySelectorAll('[data-sd-extra-line]'), function (e) { e.hidden = false; });
    var w = form.querySelector('[data-sd-add-line-wrap]'); if (w) w.hidden = true;
    if (form.elements.details_line3) form.elements.details_line3.focus();
  });

  // Find address: a list of addresses for the postcode (any spelling), a
  // scrollable listbox of 44px rows; a row fills the street, building, town
  // and the postcode in its normal spelling. "Enter the address manually" is
  // always there and never blocks; the lookup is an aid (it needs the internet).
  var find = form.querySelector('[data-sd-find]');
  var note = form.querySelector('[data-sd-find-note]');
  var box = form.querySelector('[data-sd-candidates-box]');
  var list = form.querySelector('[data-sd-candidates]');
  var manual = form.querySelector('[data-sd-manual]');
  var city = form.elements.city;
  function say(key) { note.textContent = form.getAttribute('data-find-' + key) || note.getAttribute('data-default'); }
  function setVal(name, v) {
    var el = form.elements[name];
    if (!el) return;
    el.value = v || '';
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }
  function closeList(focusStreet) {
    var bar = box.querySelector('[data-al-bar]'); if (bar) bar.remove();
    var none = box.querySelector('[data-al-none]'); if (none) none.remove();
    box.hidden = true;
    list.hidden = true;
    list.textContent = '';
    if (focusStreet && form.elements.details_line1) form.elements.details_line1.focus();
  }
  function pick(a, pc, box2) {
    // The standard address: line 1 (number + street, or the building), lines 2-4,
    // city, region, postcode. The House number / flat box completes line 1.
    var num = a.number || (window.UTAddressList ? UTAddressList.houseValue(box2) : '');
    var line1 = a.line1 || [a.number, a.street].filter(Boolean).join(' ');
    if (!a.number && num) line1 = (a.street ? [num, a.street] : [num, a.line1]).filter(Boolean).join(' ');
    setVal('details_line1', line1);
    ['line2', 'line3', 'line4', 'region'].forEach(function (k) { if (a[k]) setVal('details_' + k, a[k]); });
    setVal('city', a.city);
    setVal('details_postcode', a.postcode || pc);
    closeList(false);
    // A street-only row (France lists the streets of a postcode): say the house number is still to add.
    say(num || a.number || a.line ? 'filled' : 'filled_street');
    var l2 = form.elements.details_line2; if (l2) l2.focus();
  }
  function rowText(a) {
    var line = a.line || [a.line1 || ((a.number ? a.number + ' ' : '') + (a.street || '')).trim(), a.city].filter(Boolean).join(', ');
    return a.postcode ? line + ' ' + a.postcode : line;
  }
  function showList(res) {
    list.textContent = '';
    res.addresses.forEach(function (a, i) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'sd-option';
      b.setAttribute('role', 'option');
      b.setAttribute('aria-selected', 'false');
      b.tabIndex = i === 0 ? 0 : -1;
      b.textContent = rowText(a);
      b.setAttribute('data-has-number', a.number ? '1' : '0');
      b.addEventListener('click', function () { pick(a, res.postcode, box); });
      list.appendChild(b);
    });
    list.hidden = false;
    box.hidden = false;
    say(res.exact ? 'pick' : 'nearby');
    // The source's own credit line, shown unaltered under the list.
    var attr = form.querySelector('[data-sd-attribution]');
    if (attr) { attr.textContent = res.attribution || ''; attr.hidden = !res.attribution; }
    // Search box + count (+ the free-map note) above the scrolling list.
    if (window.UTAddressList) {
      var ga = function (k) { return form.getAttribute('data-list-' + k) || ''; };
      UTAddressList.decorate(box, list, { fallback: !!res.fallback, streetOnly: !!res.street_only, t: { house: ga('house'), filter: ga('filter'), count: ga('count'), count_one: ga('count-one'), none: ga('none'), fallback: ga('fallback') } });
    }
  }
  if (list) {
    // Arrow keys move through the rows (one tab stop for the list); Home/End jump.
    list.addEventListener('keydown', function (e) {
      var rows = window.UTAddressList ? UTAddressList.visibleRows(list) : Array.prototype.slice.call(list.querySelectorAll('[role=option]'));
      var i = rows.indexOf(document.activeElement);
      if (i < 0) return;
      var n = -1;
      if (e.key === 'ArrowDown') n = Math.min(rows.length - 1, i + 1);
      else if (e.key === 'ArrowUp') n = Math.max(0, i - 1);
      else if (e.key === 'Home') n = 0;
      else if (e.key === 'End') n = rows.length - 1;
      else if (e.key === 'Escape') { closeList(true); e.preventDefault(); return; }
      if (n < 0) return;
      e.preventDefault();
      rows[i].tabIndex = -1;
      rows[n].tabIndex = 0;
      rows[n].focus();
    });
  }
  if (manual) manual.addEventListener('click', function () { closeList(true); });
  // One box for an address or a postcode: type-ahead after three characters
  // (debounced, stale requests cancelled). Nothing found is a normal outcome:
  // the person fills the fields in (the manual button stays visible).
  var searchBox = form.querySelector('[data-sd-search]');
  if (searchBox && window.UTAddressList && note && city) {
    UTAddressList.typeahead(searchBox, {
      endpoint: form.getAttribute('data-lookup-endpoint'),
      country: function () { return ccode ? ccode.value : ''; },
      onRows: function (d) { showList(d); say('search_pick'); },
      onNone: function (code) { closeList(false); box.hidden = false; say(code === 'offline' ? 'offline' : code === 'busy' ? 'busy' : 'search_none'); },
      onIdle: function () { closeList(false); say('pick') ; note.textContent = note.getAttribute('data-default'); }
    });
  }
  if (find && note && city) {
    find.addEventListener('click', function () {
      var pc = form.elements.details_postcode;
      closeList(false);
      if (!pc.value.trim()) { touched.add(pc); refresh(); pc.focus(); return; }
      if (navigator.onLine === false) { say('offline'); box.hidden = false; return; }
      find.disabled = true;
      find.setAttribute('aria-busy', 'true');
      var body = new URLSearchParams();
      body.set('postcode', pc.value.trim());
      body.set('country', ccode ? ccode.value : '');
      fetch(form.getAttribute('data-lookup-endpoint'), {
        method: 'POST', credentials: 'same-origin', cache: 'no-store',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' },
        body: body
      }).then(function (res) {
        return res.json().catch(function () { return {}; }).then(function (j) { return { res: res, j: j }; });
      }).then(function (r) {
        var d = r.j && r.j.data;
        if (!r.res.ok || !d || !d.addresses || !d.addresses.length) {
          var code = (r.j && r.j.error && r.j.error.code) || 'unavailable';
          say(code);
          box.hidden = false; // the manual way is always offered
          return;
        }
        showList(d);
        var first = list.querySelector('[role=option]');
        var flt = box.querySelector('[data-al-filter]');
        if (flt && list.querySelectorAll('[role=option]').length > 8) flt.focus(); else if (first) first.focus();
      }).catch(function () { say('unavailable'); box.hidden = false; }).then(function () {
        find.disabled = false;
        find.removeAttribute('aria-busy');
      });
    });
  }

  // Long text: two lines and a More button.
  Array.prototype.forEach.call(form.querySelectorAll('[data-sd-clamp]'), function (c) {
    var more = c.parentNode.querySelector('[data-sd-more]');
    if (!more) return;
    c.classList.add('is-clamped');
    if (c.scrollHeight <= c.clientHeight + 2) { c.classList.remove('is-clamped'); return; }
    more.hidden = false;
    more.addEventListener('click', function () {
      var open = c.classList.toggle('is-clamped') === false;
      more.setAttribute('aria-expanded', open ? 'true' : 'false');
      more.textContent = more.getAttribute(open ? 'data-less' : 'data-more');
    });
  });

  // A conflict with the shop account's copy: pressing the account's value
  // puts it in the field (nothing is saved until Save); leaving it keeps this till's.
  Array.prototype.forEach.call(form.querySelectorAll('[data-sd-pick]'), function (b) {
    b.addEventListener('click', function () {
      var f = b.getAttribute('data-sd-pick');
      var el = form.elements[f === 'city' ? 'city' : 'details_' + f];
      if (!el) return;
      el.value = b.getAttribute('data-value');
      el.dispatchEvent(new Event('input', { bubbles: true }));
      b.closest('.sd-conflict').hidden = true;
    });
  });

  form.addEventListener('submit', function (e) {
    attempted = true;
    refresh();
    if (save.disabled) { e.preventDefault(); e.stopPropagation(); }
  }, true);
  refresh();
})();
