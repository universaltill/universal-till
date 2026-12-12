// Find address on the customer form (ut-docs#8123 follow-up): type a postcode,
// pick a row, it fills the postcode and the address box. The lookup is an aid;
// the address can always be typed. Row text is written with textContent.
(function () {
  var root = document.querySelector('[data-cust-address]');
  if (!root) return;
  var form = root.closest('form');
  var pc = form.elements.postcode, addr = form.elements.address;
  var find = root.querySelector('[data-cust-find]');
  var box = root.querySelector('[data-cust-results]');
  var list = root.querySelector('[data-cust-list]');
  var attr = root.querySelector('[data-cust-attribution]');
  var note = root.querySelector('[data-cust-note]');
  var defaultNote = note.textContent;
  var t = function (k) { return root.getAttribute('data-t-' + k) || defaultNote; };
  list.addEventListener('keydown', function (e) {
    var rows = UTAddressList.visibleRows(list), i = rows.indexOf(document.activeElement);
    if (i < 0) return;
    var n = e.key === 'ArrowDown' ? Math.min(rows.length - 1, i + 1) : e.key === 'ArrowUp' ? Math.max(0, i - 1) : -1;
    if (n < 0) return;
    e.preventDefault(); rows[i].tabIndex = -1; rows[n].tabIndex = 0; rows[n].focus();
  });
  function close() { box.hidden = true; list.textContent = ''; var b = box.querySelector('[data-al-bar]'); if (b) b.remove(); var n = box.querySelector('[data-al-none]'); if (n) n.remove(); }
  function say(k) { note.textContent = t(k); }
  var numberAfter = false;
  function street(a, num) { var n = a.number || num || ''; return (numberAfter ? [a.street || '', n] : [n, a.street || '']).filter(Boolean).join(' ').trim(); }
  function line(a, num) { return [street(a, num), a.city].filter(Boolean).join(', '); }
  find.addEventListener('click', function () {
    close();
    if (!pc.value.trim()) { pc.focus(); return; }
    if (navigator.onLine === false) { say('offline'); return; }
    find.disabled = true;
    var body = new URLSearchParams();
    body.set('postcode', pc.value.trim());
    body.set('country', root.getAttribute('data-country') || '');
    fetch(root.getAttribute('data-lookup-endpoint'), { method: 'POST', credentials: 'same-origin', cache: 'no-store', headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' }, body: body })
      .then(function (res) { return res.json().catch(function () { return {}; }).then(function (j) { return { ok: res.ok, j: j }; }); })
      .then(function (r) {
        var d = r.j && r.j.data;
        if (!r.ok || !d || !d.addresses || !d.addresses.length) {
          var code = (r.j && r.j.error && r.j.error.code) || 'unavailable';
          say(code === 'not_found' ? 'not-found' : code); return;
        }
        numberAfter = !!d.number_after;
        d.addresses.forEach(function (a) {
          var b = document.createElement('button');
          b.type = 'button'; b.className = 'btn secondary'; b.setAttribute('role', 'option'); b.setAttribute('data-has-number', a.number ? '1' : '0');
          b.style.minBlockSize = '44px'; b.style.textAlign = 'start'; b.style.justifyContent = 'flex-start'; b.setAttribute('tabindex', list.children.length ? '-1' : '0');
          b.textContent = a.postcode ? line(a) + ' ' + a.postcode : line(a);
          b.addEventListener('click', function () {
            var num = a.number ? '' : UTAddressList.houseValue(box);
            addr.value = line(a, num);
            pc.value = a.postcode || d.postcode || pc.value;
            close(); say(a.number || num ? 'filled' : 'filled-street'); addr.focus();
          });
          list.appendChild(b);
        });
        attr.textContent = d.attribution || ''; attr.hidden = !d.attribution;
        box.hidden = false; say(d.exact ? 'pick' : 'nearby');
        var filter = window.UTAddressList && UTAddressList.decorate(box, list, { fallback: !!d.fallback, streetOnly: !!d.street_only, t: { house: t('list-house'), filter: t('list-filter'), count: t('list-count'), count_one: t('list-count-one'), none: t('list-none'), fallback: t('list-fallback') } });
        var first = list.querySelector('[role=option]'); if (filter && list.querySelectorAll('[role=option]').length > 8) filter.focus(); else if (first) first.focus();
      }).catch(function () { say('unavailable'); })
      .then(function () { find.disabled = false; });
  });
  root.querySelector('[data-cust-manual]').addEventListener('click', function () { close(); addr.focus(); });
})();
