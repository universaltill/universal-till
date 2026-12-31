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
  // An open list goes above the on-screen keyboard: now, and once more after
  // the keyboard of a box just entered has come up (osk.js owns the geometry).
  function reveal(list) {
    function lift() { if (!list.hidden && window.UTOSK && UTOSK.reveal) UTOSK.reveal(list); }
    lift(); setTimeout(lift, 120);
  }
  // Runs over the page, and again over a card drawn anew in place after a save
  // (ut:region-refreshed): scripts inside such a region do not run again.
  function init(scope) {
  Array.prototype.forEach.call(scope.querySelectorAll('[data-address-form]'), function (root) {
    var form = root.closest('form');
    if (!form || !window.UTAddressList) return;
    var prefix = root.getAttribute('data-prefix');
    var cityName = root.getAttribute('data-cityname');
    var search = root.querySelector('[data-addr-search]');
    var list = root.querySelector('[data-addr-list]');
    var attr = root.querySelector('[data-addr-attr]');
    var countryName = root.getAttribute('data-countryname') || prefix + '_country';
    function fld(k) { return form.elements[k === 'city' ? cityName : k === 'country' ? countryName : prefix + '_' + k]; }
    function set(k, v) {
      var el = fld(k); if (!el) return;
      // The region list knows its other names: a found "Bavaria" is its Bayern.
      // A region's own name comes before another region's second name.
      if (el.tagName === 'SELECT' && v && !Array.prototype.some.call(el.options, function (o) { return o.value === v; })) Array.prototype.some.call(el.options, function (o) {
        if (JSON.parse(o.getAttribute('data-also') || '[]').indexOf(v) < 0) return false;
        v = o.value; return true;
      });
      if (el.tagName === 'SELECT' && v && !Array.prototype.some.call(el.options, function (o) { return o.value === v; })) {
        var op = document.createElement('option'); op.value = op.textContent = v; el.appendChild(op);
      }
      el.value = v || '';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    }
    function country() {
      var el = fld('country');
      return (el && el.value) || root.getAttribute('data-country') || '';
    }
    function close() { list.hidden = true; list.textContent = ''; attr.hidden = true; }
    function pick(a) {
      // A flat typed in the search box that the source does not have ("Flat 1, 180 Station
      // Road") goes on line 1, the street moves to line 2 (UTAddressList.placeUnit).
      var u = UTAddressList.placeUnit ? UTAddressList.placeUnit(a, search ? search.value : '') : null;
      if (u) {
        set('line1', u.line1); set('line2', u.line2); set('line3', u.line3); set('line4', u.line4);
        ['region', 'city', 'postcode'].forEach(function (k) { if (a[k]) set(k, a[k]); });
        if (u.line3 || u.line4) showExtra();
      } else {
        set('line1', a.line1 || [a.number, a.street].filter(Boolean).join(' ') || a.line);
        ['line2', 'line3', 'line4', 'region', 'city', 'postcode'].forEach(function (k) { if (a[k] || k === 'line2') set(k, a[k] || ''); });
        if (a.line3 || a.line4) showExtra();
      }
      // The shop's own country has tax effects: a found address never replaces it.
      var cf = fld('country'); if (cf && a.country && !(cf.value && root.hasAttribute('data-country-keep'))) set('country', a.country);
      root.dispatchEvent(new Event('ut:address-filled'));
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
      list.hidden = false; reveal(list);
      attr.textContent = d.attribution || ''; attr.hidden = !d.attribution;
    }
    var add = root.querySelector('[data-addr-add-line]');
    if (add) add.addEventListener('click', function () { showExtra(); var l3 = fld('line3'); if (l3) l3.focus(); });
    if (!search || !list) return; // edited in place: the fields without the search box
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
    root.querySelector('[data-addr-manual]').addEventListener('click', function () { close(); var l = fld('region') || fld('line1'); if (l) l.focus(); });
  });
  // Short "+ ..." buttons that open an optional block of the customer form on demand.
  Array.prototype.forEach.call(scope.querySelectorAll('[data-toggle-block]'), function (b) {
    var blk = document.querySelector(b.getAttribute('data-toggle-block'));
    if (!blk) return;
    b.addEventListener('click', function () {
      blk.hidden = !blk.hidden;
      b.setAttribute('aria-expanded', blk.hidden ? 'false' : 'true');
      if (!blk.hidden) { var f = blk.querySelector('input, textarea'); if (f) f.focus(); }
    });
  });
  // Searchable country list: type to filter by name (or code), arrows + Enter or tap to pick.
  // The visible box holds the name; the hidden input holds the ISO alpha-2 code that is stored.
  function plain(t) { return (t || '').toLowerCase().normalize('NFD').replace(/[\u0300-\u036f]/g, ''); }
  Array.prototype.forEach.call(scope.querySelectorAll('[data-country-pick]'), function (box) {
    var input = box.querySelector('[data-country-input]'), code = box.querySelector('[data-country-code]'), list = box.querySelector('[data-country-list]'), unknown = box.querySelector('[data-country-unknown]');
    var opts = Array.prototype.slice.call(list.querySelectorAll('[role=option]')), order = opts, cur = -1;
    function nameOf(c) { var o = opts.filter(function (x) { return x.getAttribute('data-code') === (c || '').toUpperCase(); })[0]; return o ? o.getAttribute('data-name') : (c || ''); }
    function sync() { input.value = nameOf(code.value); }
    function arrange(rows) { order = rows; rows.forEach(function (o) { list.appendChild(o); }); }
    function shown() { return order.filter(function (o) { return !o.hidden; }); }
    function mark(i) {
      var s = shown(); cur = Math.max(-1, Math.min(s.length - 1, i));
      opts.forEach(function (o) { o.setAttribute('aria-selected', 'false'); });
      if (cur >= 0) { s[cur].setAttribute('aria-selected', 'true'); s[cur].scrollIntoView({ block: 'nearest' }); }
    }
    function open() { list.hidden = false; input.setAttribute('aria-expanded', 'true'); reveal(list); }
    function close() { list.hidden = true; input.setAttribute('aria-expanded', 'false'); cur = -1; }
    function filter() {
      var q = plain(input.value);
      opts.forEach(function (o) { o.hidden = q !== '' && plain(o.getAttribute('data-name')).indexOf(q) < 0 && o.getAttribute('data-code').toLowerCase() !== q; });
      // "ger" lists Germany before Algeria: names that start with the text come first.
      function starts(o) { return plain(o.getAttribute('data-name')).indexOf(q) === 0; }
      arrange(opts.filter(starts).concat(opts.filter(function (o) { return !starts(o); })));
      mark(shown().length ? 0 : -1);
    }
    function pick(o) {
      code.value = o.getAttribute('data-code'); input.value = o.getAttribute('data-name');
      if (unknown) unknown.hidden = true;
      code.dispatchEvent(new Event('change', { bubbles: true })); close();
    }
    // Text left in the box: a country's full name takes that country, anything
    // else is refused in words and the country chosen before stays.
    function settle() {
      var t = plain(input.value.trim());
      if (t && t !== plain(nameOf(code.value))) {
        var hit = opts.filter(function (o) { return plain(o.getAttribute('data-name')) === t; })[0];
        if (hit) { pick(hit); return; }
        if (unknown) unknown.hidden = false;
      }
      sync(); close();
    }
    input.addEventListener('focus', function () { input.select(); opts.forEach(function (o) { o.hidden = false; }); arrange(opts); open(); mark(opts.indexOf(opts.filter(function (o) { return o.getAttribute('data-code') === code.value; })[0])); });
    input.addEventListener('input', function () { if (unknown) unknown.hidden = true; open(); filter(); });
    input.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown') { e.preventDefault(); open(); mark(cur + 1); }
      else if (e.key === 'ArrowUp') { e.preventDefault(); mark(cur - 1); }
      else if (e.key === 'Enter') { if (!list.hidden && cur >= 0) { e.preventDefault(); pick(shown()[cur]); } else if (plain(input.value.trim()) !== plain(nameOf(code.value))) { e.preventDefault(); settle(); } }
      else if (e.key === 'Escape') { if (!list.hidden) { e.preventDefault(); sync(); close(); } }
    });
    list.addEventListener('mousedown', function (e) { e.preventDefault(); });
    list.addEventListener('click', function (e) { var o = e.target.closest('[role=option]'); if (o) pick(o); });
    input.addEventListener('blur', settle);
    // A finder result (or anything else) that sets the code updates the shown name.
    code.addEventListener('input', sync);
  });

  // Suggestions from the reference data packs the till downloaded in the background
  // (GET data-ref, a local read; nothing leaves the till). Region list when the
  // country's pack says so, towns of the chosen country and region (the biggest ones
  // as soon as the box is opened, typing narrows), and
  // postcode -> city/region for fields still empty. Always suggestions, never a rule:
  // free text works without a pack and anything typed is saved as typed.
  Array.prototype.forEach.call(scope.querySelectorAll('[data-address-form][data-ref]'), function (root) {
    var form = root.closest('form'); if (!form) return;
    var url = root.getAttribute('data-ref'), prefix = root.getAttribute('data-prefix'), cityName = root.getAttribute('data-cityname');
    var countryName = root.getAttribute('data-countryname') || prefix + '_country';
    function fld(k) { return form.elements[k === 'city' ? cityName : k === 'country' ? countryName : prefix + '_' + k]; }
    var cityEl = fld('city'), postEl = fld('postcode');
    var cityList = root.querySelector('[data-ref-city-list]');
    // The credit line of the lists: shown as soon as one of them was used in this form.
    var credit = root.querySelector('[data-ref-attr]');
    function showCredit(d) { if (credit && d.attribution) { credit.textContent = d.attribution; credit.hidden = false; } }
    function hideCredit() { if (credit) { credit.hidden = true; credit.textContent = ''; } }
    var regionText = fld('region'), regionSel = null, other = '', freeRegion = false, lastCountry = null, cseq = 0, pseq = 0, rseq = 0, timer = 0, cur = -1;
    function country() {
      var el = fld('country');
      return ((el && el.value) || root.getAttribute('data-country') || '').toUpperCase();
    }
    function get(params) {
      var q = new URLSearchParams(params);
      return fetch(url + '?' + q.toString(), { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' } })
        .then(function (r) { return r.ok ? r.json() : {}; }).then(function (j) { return (j && j.data) || {}; }).catch(function () { return {}; });
    }
    // A region's names: the shown one and the others the till knows ("Bavaria" for Bayern).
    function names(o) { return [o.textContent].concat(JSON.parse(o.getAttribute('data-also') || '[]')).map(fold); }
    // As the till folds names (foldName, internal/data/refpack.go).
    var LETTERS = { '\u0131': 'i', '\u0142': 'l', '\u00f8': 'o', '\u0111': 'd', '\u00f0': 'd', '\u00df': 'ss', '\u00e6': 'ae', '\u0153': 'oe', '\u00fe': 'th', '\u0259': 'e', '\u064a': '\u06cc', '\u0649': '\u06cc', '\u0643': '\u06a9', '\u0640': '', '\u200c': '', '\u200d': '' };
    function fold(s) { return s.normalize('NFD').replace(/\p{Mn}/gu, '').normalize('NFC').toLowerCase().replace(/[^\x00-\x7f]/g, function (c) { return c in LETTERS ? LETTERS[c] : c; }); }
    // The country's last region list; it stays while the region is typed by hand.
    // listed: the region of it that a text names. A region's own name comes before
    // another's second name.
    var regionList = [];
    function listed(v) {
      v = fold(v.trim()); if (!v) return null;
      return regionList.filter(function (r) { return fold(r.name) === v; })[0] || regionList.filter(function (r) { return (r.also || []).map(fold).indexOf(v) >= 0; })[0] || null;
    }
    function put(el, v) {
      if (!el) return;
      if (el.tagName === 'SELECT' && v && !Array.prototype.some.call(el.options, function (o) { return o.value === v; })) {
        var op = document.createElement('option'); op.value = op.textContent = v; el.appendChild(op);
      }
      el.value = v || ''; el.dispatchEvent(new Event('input', { bubbles: true }));
    }
    function regionEl() { return regionSel || regionText; }
    // The code of the region in the box, to narrow the towns: the row picked, or the
    // region a text of the person's own names ("Bavaria" is Bayern). The text itself
    // is never changed.
    function regionCode() {
      if (!regionSel) return '';
      var o = regionSel.options[regionSel.selectedIndex], code = o && o.getAttribute('data-code');
      if (code || !regionSel.value) return code || '';
      var hit = listed(regionSel.value);
      return hit ? hit.code : '';
    }
    // A region that is no row of the list is the person's own text.
    function ownRegion() {
      var o = regionSel && regionSel.options[regionSel.selectedIndex];
      return regionEl().value.trim() !== '' && !(o && o.hasAttribute('data-code'));
    }
    // The row "Not in the list" has no text of its own: the box gets the text from before it.
    var lastRegion = '';
    function isOther() { var o = regionSel.options[regionSel.selectedIndex]; return !!o && o.hasAttribute('data-other'); }
    function remember() { if (regionSel && !isOther()) lastRegion = regionSel.value; }
    function useText() {
      if (!regionSel) return;
      var v = isOther() ? lastRegion : regionSel.value; regionSel.replaceWith(regionText); regionSel = null; regionText.value = v;
    }
    function useSelect(list) {
      var v = regionEl().value;
      if (!regionSel) {
        regionSel = document.createElement('select');
        other = regionText.getAttribute('data-other-text') || '';
        ['id', 'name', 'data-testid', 'data-ref-region', 'autocomplete'].forEach(function (a) { var x = regionText.getAttribute(a); if (x !== null) regionSel.setAttribute(a, x); });
        regionSel.addEventListener('change', onRegion);
        regionSel.addEventListener('keydown', typeRegion);
        regionSel.addEventListener('blur', function () { if (settling) settle(true); });
        regionSel.addEventListener('input', function (e) { say('region', ''); if (!e.isTrusted) remember(); });
        regionText.replaceWith(regionSel);
      }
      regionSel.textContent = '';
      var blank = document.createElement('option'); blank.value = ''; regionSel.appendChild(blank);
      list.forEach(function (r) { var o = document.createElement('option'); o.value = r.name; o.textContent = r.name; o.setAttribute('data-code', r.code); if (r.also) o.setAttribute('data-also', JSON.stringify(r.also)); regionSel.appendChild(o); });
      // Free text stays possible: the last row turns the list back into a box.
      if (other) { var fr = document.createElement('option'); fr.value = ''; fr.textContent = other; fr.setAttribute('data-other', '1'); regionSel.appendChild(fr); }
      if (v && !Array.prototype.some.call(regionSel.options, function (o) { return o.value === v; })) { var own = document.createElement('option'); own.value = own.textContent = v; regionSel.appendChild(own); }
      regionSel.value = v; // as it was typed or saved
      remember();
    }
    // Typing in the list finds a region by any of its names; a pause starts a new word.
    var word = '', wordAt = 0, keyAt = 0, settling = 0;
    function typeRegion(e) {
      keyAt = Date.now(); if (settling) wait();
      if (e.key.length !== 1 || e.ctrlKey || e.metaKey || e.altKey) return;
      if (e.timeStamp - wordAt > 1000) word = '';
      if (e.key === ' ' && !word) return; // opens the list
      e.preventDefault(); wordAt = e.timeStamp; word += fold(e.key);
      var hit = Array.prototype.filter.call(regionSel.options, function (o) { return o.hasAttribute('data-code') && names(o).some(function (n) { return n.indexOf(word) === 0; }); })[0];
      if (!hit || hit.selected) return;
      regionSel.value = hit.value;
      regionSel.dispatchEvent(new Event('input', { bubbles: true })); regionSel.dispatchEvent(new Event('change', { bubbles: true }));
    }
    function onRegion() {
      cseq++; hide(); // a town list of the region before
      stopChecks();
      // By key every step is a change: wait until the choice has settled.
      if (Date.now() - keyAt < 1000) wait(); else settle();
    }
    function wait() { clearTimeout(settling); settling = setTimeout(settle, 1000); }
    function settle(left) {
      clearTimeout(settling); settling = 0;
      if (!regionSel) return;
      remember();
      if (isOther()) { freeRegion = true; useText(); if (left !== true) regionText.focus(); return; }
      check();
    }
    // The form never empties or replaces what was typed or saved. After another
    // country or region was picked, a value that our data knows elsewhere and does not
    // know here gets a note beside its box. No answer means "don't know": no note.
    var eseq = 0, elsewhere = {}; // box -> the text and the country it was in when that country was left
    function boxOf(k) { return k === 'city' ? cityEl : k === 'postcode' ? postEl : regionEl(); }
    function text(k) { var el = boxOf(k); return el ? el.value.trim() : ''; }
    function say(k, what, where) {
      var n = root.querySelector('[data-addr-note="' + k + '"]'); if (!n) return;
      n.textContent = ''; n.hidden = !what; if (!what) return;
      n.getAttribute('data-text').split(/(%\[[12]\]s)/).forEach(function (part) {
        if (!/^%\[/.test(part)) { n.appendChild(document.createTextNode(part)); return; }
        var b = document.createElement('bdi'); b.textContent = part === '%[1]s' ? what : where; n.appendChild(b);
      });
    }
    function stopChecks() { eseq++; clearTimeout(settling); settling = 0; ['region', 'city', 'postcode'].forEach(function (k) { say(k, ''); }); }
    ['city', 'postcode', 'region'].forEach(function (k) { var el = boxOf(k); if (el) el.addEventListener('input', function () { say(k, ''); }); });
    function countryLabel() {
      var box = root.querySelector('[data-country-input]') || root.querySelector('.sd-static');
      return (box && (box.value || box.textContent) || '').trim() || country();
    }
    function known(c, region) {
      return get({ kind: 'known', country: c, region: region, city: text('city'), postcode: text('postcode') }).then(function (d) { return d.known || null; });
    }
    function check() {
      stopChecks();
      var mine = eseq, c = country(), region = regionCode(), asked = { city: text('city'), postcode: text('postcode') };
      var name = region && regionSel ? regionSel.value : '';
      function from(k) { var e = elsewhere[k]; return e && e.text === text(k) && e.country !== c ? e.country : ''; }
      if (from('region') && regionSel && !region) say('region', text('region'), countryLabel());
      if (!asked.city && !asked.postcode) return;
      var none = Promise.resolve(null);
      Promise.all([known(c, region), region ? known(c, '') : none, from('city') ? known(from('city'), '') : none, from('postcode') ? known(from('postcode'), '') : none]).then(function (k) {
        if (mine !== eseq) return;
        var here = k[0], land = k[1];
        if (!here) return;
        ['city', 'postcode'].forEach(function (b, i) {
          var there = k[2 + i];
          if (!asked[b] || text(b) !== asked[b] || here[b] !== false || (b === 'postcode' && here.postcodes !== true)) return;
          if (land && land[b] === true) say(b, asked[b], name);
          else if (there && there[b] === true) say(b, asked[b], countryLabel());
        });
      });
    }
    // unchecked: another country was picked and its data is not there yet to compare with.
    var polls = 0, pollTimer = 0, noPack = false, unchecked = false, answered = ''; // answered: the country whose region list was asked for and came
    // chosen: the person picked another country (not a found address, which fills all fields).
    function loadRegions(force, chosen) {
      var c = country(); if (c === lastCountry && force !== true) return;
      if (c !== lastCountry) {
        stopChecks(); cseq++; pseq++; hide(); // answers for the country before are not for this one
        if (chosen && lastCountry) {
          ['city', 'postcode', 'region'].forEach(function (k) {
            var v = text(k), e = elsewhere[k];
            if (!v || (k === 'region' && !regionCode() && !listed(v))) { if (!e || e.text !== v) delete elsewhere[k]; return; }
            if (!e || e.text !== v) elsewhere[k] = { text: v, country: lastCountry };
          });
        } else elsewhere = {};
        unchecked = !!chosen; regionList = []; answered = '';
        freeRegion = false; polls = 0; clearTimeout(pollTimer); hideCredit();
      }
      lastCountry = c;
      var mine = ++rseq;
      if (!c) { useText(); return; }
      get({ kind: 'regions', country: c }).then(function (d) {
        if (mine !== rseq) return;
        noPack = !(d.regions && d.regions.length); answered = c;
        if (!noPack) regionList = d.regions;
        if (!noPack && !freeRegion && !regionSel && document.activeElement === regionText) {
          noPack = true; return; // somebody types here: the list comes when the next box is entered
        }
        if (!noPack && !freeRegion) { useSelect(d.regions); showCredit(d); } else useText();
        if (unchecked && d.pack) { unchecked = false; check(); }
        // The country's pack is being downloaded in the background: look again
        // in a few seconds (a local read) so the helpers switch on without a reload.
        if (d.pending && polls < 8) { polls++; clearTimeout(pollTimer); pollTimer = setTimeout(function () { loadRegions(true); }, 6000); }
      });
    }
    // Several boxes were filled at once (a found address, the account's value): the notes
    // were about the text before. Compare what is there now, or when the country's data is.
    root.addEventListener('ut:address-filled', function () { stopChecks(); unchecked = true; if (answered === country()) check(); });
    // Also look again when the cursor reaches the city or postcode box (the pack may have landed).
    [cityEl, postEl].forEach(function (el) { if (el) el.addEventListener('focus', function () { if (noPack && country()) loadRegions(true); }); });
    function hide() { if (cityList) { cityList.hidden = true; cityList.textContent = ''; } cur = -1; if (cityEl) cityEl.setAttribute('aria-expanded', 'false'); }
    function mark(i) {
      var rows = cityList.querySelectorAll('[role=option]'); cur = Math.max(-1, Math.min(rows.length - 1, i));
      Array.prototype.forEach.call(rows, function (r, k) { r.setAttribute('aria-selected', k === cur ? 'true' : 'false'); });
    }
    function pickCity(c) {
      put(cityEl, c.name); showCredit(c);
      if (c.region && !ownRegion()) put(regionEl(), c.region);
      else if (c.region && regionList.length) {
        var typed = regionEl().value.trim(), hit = listed(typed);
        if (!hit) say('region', typed, countryLabel()); // no list, no note
        else if (hit.name !== c.region) say('city', c.name, typed);
      }
      hide();
    }
    function showCities(d) {
      if (document.activeElement !== cityEl) return; // left the box meanwhile
      cityList.textContent = '';
      d.cities.forEach(function (c) {
        var li = document.createElement('li'); li.setAttribute('role', 'option'); li.setAttribute('aria-selected', 'false');
        li.textContent = c.region && !regionCode() ? c.name + ', ' + c.region : c.name;
        c.attribution = d.attribution;
        li.addEventListener('mousedown', function (e) { e.preventDefault(); pickCity(c); });
        cityList.appendChild(li);
      });
      if (d.attribution) { var at = document.createElement('li'); at.className = 'ca-attr'; at.setAttribute('role', 'presentation'); at.textContent = d.attribution; cityList.appendChild(at); }
      cityList.hidden = false; cur = -1; cityEl.setAttribute('aria-expanded', 'true'); reveal(cityList);
    }
    function askCities(q) {
      var mine = ++cseq;
      if (!country()) { hide(); return; }
      get({ kind: 'cities', country: country(), region: regionCode(), q: q }).then(function (d) {
        if (mine !== cseq) return;
        if (d.cities && d.cities.length) showCities(d); else hide();
      });
    }
    if (cityEl && cityList) {
      cityEl.setAttribute('role', 'combobox'); cityEl.setAttribute('aria-autocomplete', 'list'); cityEl.setAttribute('aria-expanded', 'false'); cityEl.setAttribute('autocomplete', 'off');
      cityEl.addEventListener('input', function (e) {
        if (e.isTrusted === false) return; // filled by a script (a pick, the finder): no list
        clearTimeout(timer);
        timer = setTimeout(function () { askCities(cityEl.value.trim()); }, 200);
      });
      // Opened: the biggest towns, before anything is typed.
      cityEl.addEventListener('focus', function () { if (!cityEl.value.trim()) askCities(''); });
      cityEl.addEventListener('click', function () { if (cityList.hidden) askCities(''); });
      cityEl.addEventListener('keydown', function (e) {
        if (cityList.hidden) { if (e.key === 'ArrowDown') { e.preventDefault(); askCities(''); } return; }
        var rows = cityList.querySelectorAll('[role=option]');
        if (e.key === 'ArrowDown') { e.preventDefault(); mark(cur + 1); }
        else if (e.key === 'ArrowUp') { e.preventDefault(); mark(cur - 1); }
        else if (e.key === 'Enter' && cur >= 0) { e.preventDefault(); rows[cur].dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true })); }
        else if (e.key === 'Escape') { e.preventDefault(); hide(); }
      });
      cityEl.addEventListener('blur', function () { clearTimeout(timer); cseq++; hide(); });
    }
    function fillFromPostcode() {
      var c = country(), q = postEl && postEl.value.trim();
      if (!c || !q || q.length < 2) return;
      var mine = ++pseq;
      get({ kind: 'postcode', country: c, q: q }).then(function (d) {
        if (mine !== pseq || country() !== c || postEl.value.trim() !== q || !d.places || !d.places.length) return;
        var places = d.places.map(function (p) { return p.place; }).filter(Boolean), regions = d.places.map(function (p) { return p.region; }).filter(Boolean);
        function same(a) { return a.length && a.every(function (x) { return x === a[0]; }); }
        showCredit(d);
        if (cityEl && !cityEl.value.trim() && places.length === 1) put(cityEl, places[0]);
        if (!regionEl().value.trim() && same(regions)) put(regionEl(), regions[0]);
      });
    }
    if (postEl) postEl.addEventListener('change', fillFromPostcode);
    var cEl = fld('country');
    if (cEl) { cEl.addEventListener('change', function () { loadRegions(false, true); }); cEl.addEventListener('input', function () { loadRegions(); }); }
    loadRegions();
  });
  }
  init(document);
  document.addEventListener('ut:region-refreshed', function (e) { init(e.target); });
})();
