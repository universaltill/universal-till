// Customer pages: the "+ Add address" toggle, the Delivery | Billing choice,
// inline "Delete? Yes | No" strips (no modal) and revealing an inline form.
(function () {
  function $all(s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); }
  // + Add address on the new-customer form: opens the block and tells the server it is used.
  $all('[data-toggle-block][data-flag]').forEach(function (b) {
    b.addEventListener('click', function () {
      var f = document.querySelector(b.getAttribute('data-flag'));
      if (f) f.value = b.getAttribute('aria-expanded') === 'true' ? '1' : '0';
    });
  });
  // Delivery | Billing: shows the parts of that type.
  $all('[data-kind-root]').forEach(function (root) {
    var radios = $all('[data-kind-radio]', root);
    function apply(kind) {
      $all('[data-kind-show]', root).forEach(function (e) { e.hidden = e.getAttribute('data-kind-show') !== kind; });
    }
    var cur = root.getAttribute('data-kind');
    radios.forEach(function (r) {
      if (r.checked) cur = r.value;
      r.addEventListener('change', function () { apply(r.value); });
    });
    apply(cur);
  });
  // Delete? Yes | No in place.
  $all('[data-ask-wrap]').forEach(function (w) {
    var acts = w.querySelector('[data-ask-actions]'), strip = w.querySelector('[data-ask-strip]');
    function toggle(ask) { acts.hidden = ask; strip.hidden = !ask; var f = ask ? strip.querySelector('button.danger') : acts.querySelector('[data-ask]'); if (f) f.focus(); }
    w.querySelector('[data-ask]').addEventListener('click', function () { toggle(true); });
    w.querySelector('[data-ask-no]').addEventListener('click', function () { toggle(false); });
    strip.addEventListener('keydown', function (e) { if (e.key === 'Escape') toggle(false); });
  });
  // Show an inline form (Edit / + Add note); Cancel hides it again.
  $all('[data-reveal]').forEach(function (b) {
    var t = document.querySelector(b.getAttribute('data-reveal'));
    if (!t) return;
    b.addEventListener('click', function () {
      t.hidden = false;
      if (b.hasAttribute('data-hide-self')) b.hidden = true;
      var f = t.querySelector('textarea'); if (f) f.focus();
      var c = t.querySelector('[data-cancel-reveal]');
      if (c && !c._bound) { c._bound = true; c.addEventListener('click', function () { t.hidden = true; b.hidden = false; b.focus(); }); }
    });
  });
})();
