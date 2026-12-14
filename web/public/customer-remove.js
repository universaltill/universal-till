// Remove customer (ut-docs#8120): confirm in the till dialog, then the existing
// erase path with its manager PIN step-up. A customer's sales stay, anonymous.
(function () {
  document.addEventListener('click', function (ev) {
    var b = ev.target && ev.target.closest ? ev.target.closest('[data-customer-remove]') : null;
    if (!b) return;
    ev.preventDefault();
    var msg = document.getElementById('customer-remove-msg');
    function say(t) { if (msg) msg.textContent = t || ''; }
    var ask = window.UT && window.UT.confirm
      ? window.UT.confirm(b.getAttribute('data-question') || '', { opener: b, tone: 'danger', ok: b.getAttribute('data-ok') || '', dismiss: b.getAttribute('data-dismiss') || '' })
      : Promise.resolve(false);
    ask.then(function (ok) {
      if (!ok) return;
      b.disabled = true; say('');
      window.utPostWithElevation('/api/data/customers/erase', { id: b.getAttribute('data-customer-remove') }, function (r) {
        return r.json().catch(function () { return {}; }).then(function (j) {
          if (r.ok) {
            var row = b.closest('tr');
            if (b.getAttribute('data-after') === 'row' && row) { row.remove(); say(b.getAttribute('data-done') || ''); }
            else { window.location.href = '/customers'; }
            return;
          }
          b.disabled = false;
          say((j && j.error) || ('HTTP ' + r.status));
        });
      }, function () { b.disabled = false; }).catch(function (e) { b.disabled = false; say(window.utElevationErrorText ? window.utElevationErrorText(e) : String(e)); });
    });
  });
})();
