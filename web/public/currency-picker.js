// Search for a long currency <select> (about 150 ISO 4217 currencies).
// The search reads the code, the name and the ISO country names.
// Markup: <input type="search" data-currency-search="<select id>"> and,
// optionally, a sibling [data-currency-none] line shown when nothing matches.
// Options that do not match are taken out of the list (a hidden <option> is
// still shown by some browsers) and put back when the search is cleared; the
// chosen currency always stays in the list. No text of its own.
(function () {
  'use strict';
  var pickers = [];

  function build(input) {
    var sel = document.getElementById(input.getAttribute('data-currency-search'));
    if (!sel || sel._utCurrencyPicker) return;
    var groups = Array.prototype.map.call(sel.querySelectorAll('optgroup'), function (g) {
      return { el: g, options: Array.prototype.slice.call(g.querySelectorAll('option')) };
    });
    var none = input.parentNode && input.parentNode.parentNode
      ? input.parentNode.parentNode.querySelector('[data-currency-none]') : null;
    var p = { input: input, select: sel, groups: groups, none: none };
    sel._utCurrencyPicker = p;
    pickers.push(p);
    input.addEventListener('input', function () { filter(p, sel.value); });
    // Enter in the search field must not submit the form with the old value.
    input.addEventListener('keydown', function (ev) { if (ev.key === 'Enter') ev.preventDefault(); });
  }

  function filter(p, keep) {
    var q = (p.input.value || '').trim().toLowerCase();
    var shown = 0;
    p.groups.forEach(function (g) {
      while (g.el.firstChild) g.el.removeChild(g.el.firstChild);
      g.options.forEach(function (o) {
        // Code, name, or one of ISO's country names (data-countries).
        var hit = !q || o.value.toLowerCase().indexOf(q) >= 0 || o.textContent.toLowerCase().indexOf(q) >= 0 ||
          (o.getAttribute('data-countries') || '').toLowerCase().indexOf(q) >= 0;
        if (hit) shown++;
        if (hit || o.value === keep) g.el.appendChild(o);
      });
      g.el.hidden = !g.el.firstChild;
    });
    if (keep) p.select.value = keep;
    if (p.none) p.none.hidden = shown > 0;
  }

  // set(select, code): choose a currency from outside (the setup wizard's
  // country tiles). The search is cleared so the option is in the list.
  function set(sel, code) {
    var p = sel && sel._utCurrencyPicker;
    if (!p) { if (sel && code) sel.value = code; return; }
    if (!code) return;
    if (sel.value === code && !p.input.value) return;
    p.input.value = '';
    filter(p, code);
  }

  function init() {
    Array.prototype.forEach.call(document.querySelectorAll('[data-currency-search]'), build);
  }
  window.utCurrencyPicker = { init: init, set: set };
  init();
  // A boosted arrival never fires DOMContentLoaded (ADR-0098): listen only
  // while the document is still loading; init() above covers the rest.
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
  document.body && document.body.addEventListener('htmx:afterSettle', init);
})();
