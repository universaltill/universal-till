// Customer page tabs: Info | Visits & notes | Address history. Without
// script every panel is shown. Arrow keys move between tabs (reversed in RTL);
// #visits / #history in the address opens that tab; the "All ..." links open Visits.
(function () {
  var bar = document.getElementById('customer-tabs');
  if (!bar) return;
  var tabs = Array.prototype.slice.call(bar.querySelectorAll('[data-ctab]'));
  var panels = Array.prototype.slice.call(document.querySelectorAll('[data-cpanel]'));
  function open(name, focus) {
    tabs.forEach(function (t) {
      var on = t.getAttribute('data-ctab') === name;
      t.classList.toggle('active', on); t.setAttribute('aria-selected', on ? 'true' : 'false'); t.tabIndex = on ? 0 : -1;
      if (on && focus) t.focus();
    });
    panels.forEach(function (p) { p.hidden = p.getAttribute('data-cpanel') !== name; });
    if (history.replaceState) history.replaceState(null, '', name === 'info' ? location.pathname + location.search : '#' + name);
  }
  tabs.forEach(function (t, i) {
    t.addEventListener('click', function () { open(t.getAttribute('data-ctab')); });
    t.addEventListener('keydown', function (e) {
      var rtl = getComputedStyle(bar).direction === 'rtl';
      var step = e.key === 'ArrowRight' ? (rtl ? -1 : 1) : e.key === 'ArrowLeft' ? (rtl ? 1 : -1) : 0;
      if (e.key === 'Home') step = -i; else if (e.key === 'End') step = tabs.length - 1 - i;
      if (!step) return;
      e.preventDefault();
      open(tabs[(i + step + tabs.length) % tabs.length].getAttribute('data-ctab'), true);
    });
  });
  Array.prototype.forEach.call(document.querySelectorAll('[data-ctab-link]'), function (a) {
    a.addEventListener('click', function (e) {
      e.preventDefault(); open(a.getAttribute('data-ctab-link'), true);
      var then = a.getAttribute('data-then-click'), b = then && document.querySelector(then);
      if (b) b.click();
    });
  });
  var h = (location.hash || '').replace('#', '');
  open(h === 'visits' || h === 'history' ? h : (document.body.hasAttribute('data-customer-open-visits') ? 'visits' : 'info'));
})();
