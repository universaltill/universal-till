// Sale-screen customer picker (ut-docs#8120, slice 2). Search by name or
// phone, attach, and (when the shop allows it) add a customer. The dialog and
// all its text are rendered by index.html; this only drives it. Names are
// written with textContent, never innerHTML.
(function () {
  var dlg = document.getElementById('customer-picker');
  if (!dlg) return;
  var q = document.getElementById('customer-picker-q');
  var status = document.getElementById('customer-picker-status');
  var list = document.getElementById('customer-picker-results');
  var addBtn = document.getElementById('customer-picker-add');
  var find = document.getElementById('customer-picker-find');
  var form = document.getElementById('customer-picker-form');
  var formMsg = document.getElementById('customer-picker-formmsg');
  var min = parseInt(dlg.getAttribute('data-min'), 10) || 2;
  var t = function (k) { return dlg.getAttribute('data-t-' + k) || ''; };
  var timer = null, seq = 0, canAdd = false;

  function attach(id) {
    window.htmx.ajax('POST', '/api/basket/customer', { target: '#basket', swap: 'outerHTML', values: { customer_id: id } });
    dlg.close();
  }
  function showFind() { form.hidden = true; find.hidden = false; }
  function render(rows) {
    list.textContent = '';
    rows.forEach(function (c) {
      var li = document.createElement('li');
      var b = document.createElement('button');
      b.type = 'button'; b.className = 'btn secondary'; b.style.minBlockSize = '44px';
      b.style.inlineSize = '100%'; b.style.textAlign = 'start';
      var n = document.createElement('bdi'); n.textContent = c.name; b.appendChild(n);
      if (c.phone_tail) { var p = document.createElement('bdi'); p.dir = 'ltr'; p.className = 'muted'; p.textContent = ' ' + c.phone_tail; b.appendChild(p); }
      b.addEventListener('click', function () { attach(c.id); });
      li.appendChild(b); list.appendChild(li);
    });
  }
  function search() {
    var term = q.value.trim();
    if (Array.from(term).length < min) { render([]); status.textContent = t('hint'); return; }
    var my = ++seq;
    fetch('/api/customers/search?q=' + encodeURIComponent(term), { credentials: 'same-origin', headers: { Accept: 'application/json' } })
      .then(function (r) { return r.json(); })
      .then(function (j) {
        if (my !== seq || !j || !j.data) { if (my === seq) status.textContent = t('error'); return; }
        canAdd = !!j.data.can_add;
        render(j.data.customers || []);
        status.textContent = (j.data.customers || []).length ? '' : t('empty');
        addBtn.hidden = !canAdd;
      }).catch(function () { if (my === seq) status.textContent = t('error'); });
  }
  q.addEventListener('input', function () { clearTimeout(timer); timer = setTimeout(search, 250); });
  q.addEventListener('keydown', function (e) { if (e.key === 'Enter') { e.preventDefault(); clearTimeout(timer); search(); } });
  addBtn.addEventListener('click', function () {
    find.hidden = true; form.hidden = false; formMsg.textContent = '';
    var nm = form.elements.name; if (!nm.value) nm.value = q.value.trim();
    nm.focus();
  });
  document.getElementById('customer-picker-back').addEventListener('click', showFind);
  var confirmDup = false;
  form.addEventListener('submit', function (e) {
    e.preventDefault(); formMsg.textContent = '';
    var body = new URLSearchParams(new FormData(form));
    if (confirmDup) body.set('confirm_duplicate', '1');
    fetch('/api/customers/quick-add', { method: 'POST', credentials: 'same-origin', body: body, headers: { Accept: 'application/json' } })
      .then(function (r) { return r.json().then(function (j) { return { s: r.status, j: j }; }); })
      .then(function (x) {
        if (x.s === 200 && x.j.data) { confirmDup = false; form.reset(); attach(x.j.data.id); return; }
        var code = (x.j && x.j.error) || 'error';
        if (code === 'duplicate_customer') { confirmDup = true; formMsg.textContent = t('dup'); return; }
        var map = { invalid_name: 'name', invalid_phone: 'phone', invalid_email: 'email', forbidden: 'forbidden', replica_use_primary: 'replica', rate_limited: 'rate' };
        formMsg.textContent = t(map[code] || 'error');
      }).catch(function () { formMsg.textContent = t('error'); });
  });
  form.addEventListener('input', function () { confirmDup = false; });
  new MutationObserver(function () {
    if (dlg.open) { q.value = ''; render([]); status.textContent = t('hint'); addBtn.hidden = true; confirmDup = false; form.reset(); showFind(); }
  }).observe(dlg, { attributes: true, attributeFilter: ['open'] });
})();
