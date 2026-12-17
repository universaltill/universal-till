// Shared customer search for core's pickers (owner 2026-12-16): the sale
// screen's picker (customer-picker.js) and the customer field in plugin forms
// (customer-field.js) search, list and remember picks the same way. Bounded by
// the server: name + phone tail only, 2+ characters, 25 rows. Names are
// written with textContent, never innerHTML.
(function () {
  var json = function (r) { return r.json(); };
  var opts = { credentials: 'same-origin', headers: { Accept: 'application/json' } };
  window.UTCustomers = {
    // search calls done(rows, canAdd) or failed() for term.
    search: function (term, done, failed) {
      fetch('/api/customers/search?q=' + encodeURIComponent(term), opts).then(json).then(function (j) {
        if (!j || !j.data) { failed(); return; }
        done(j.data.customers || [], !!j.data.can_add);
      }).catch(failed);
    },
    // recent calls done(rows, canAdd): this user's own last picks.
    recent: function (done) {
      fetch('/api/customers/recent', opts).then(json).then(function (j) {
        done((j && j.data && j.data.customers) || [], !!(j && j.data && j.data.can_add));
      }).catch(function () { done([], false); });
    },
    // markPicked records a pick so the customer card may be read.
    markPicked: function (id, then) {
      var body = new URLSearchParams(); body.set('customer_id', id);
      fetch('/api/customers/recent', { method: 'POST', credentials: 'same-origin', body: body, headers: { Accept: 'application/json' } })
        .then(function () { if (then) then(); }).catch(function () { if (then) then(); });
    },
    // rows fills ul with one 44px button per customer (name + phone tail).
    rows: function (ul, rows, onPick) {
      ul.textContent = '';
      rows.forEach(function (c) {
        var li = document.createElement('li');
        var b = document.createElement('button');
        b.type = 'button'; b.className = 'btn secondary cust-pick-row';
        var n = document.createElement('bdi'); n.textContent = c.name; b.appendChild(n);
        if (c.phone_tail) { var p = document.createElement('bdi'); p.dir = 'ltr'; p.className = 'muted'; p.textContent = ' ' + c.phone_tail; b.appendChild(p); }
        b.addEventListener('click', function () { onPick(c); });
        li.appendChild(b); ul.appendChild(li);
      });
    }
  };
})();
