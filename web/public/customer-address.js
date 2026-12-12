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
  function close() { box.hidden = true; list.textContent = ''; }
  function say(k) { note.textContent = t(k); }
  function line(a) { return [((a.number ? a.number + ' ' : '') + (a.street || '')).trim(), a.city].filter(Boolean).join(', '); }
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
        d.addresses.forEach(function (a) {
          var b = document.createElement('button');
          b.type = 'button'; b.className = 'btn secondary'; b.setAttribute('role', 'option');
          b.style.minBlockSize = '44px'; b.style.textAlign = 'start';
          b.textContent = a.postcode ? line(a) + ' ' + a.postcode : line(a);
          b.addEventListener('click', function () {
            addr.value = line(a);
            pc.value = a.postcode || d.postcode || pc.value;
            close(); say(a.number ? 'filled' : 'filled-street'); addr.focus();
          });
          list.appendChild(b);
        });
        attr.textContent = d.attribution || ''; attr.hidden = !d.attribution;
        box.hidden = false; say(d.exact ? 'pick' : 'nearby');
        var first = list.querySelector('[role=option]'); if (first) first.focus();
      }).catch(function () { say('unavailable'); })
      .then(function () { find.disabled = false; });
  });
  root.querySelector('[data-cust-manual]').addEventListener('click', function () { close(); addr.focus(); });
})();
