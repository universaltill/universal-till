// Back office tree (nav.html "office-tree"): remembers which branches are open,
// filters rows while typing, and marks the settings section the address shows.
(function () {
  'use strict';
  var KEY = 'ut-office-open';
  function saved() { try { return JSON.parse(localStorage.getItem(KEY)) || {}; } catch (e) { return {}; } }
  function save(m) { try { localStorage.setItem(KEY, JSON.stringify(m)); } catch (e) { /* private mode: not remembered */ } }

  function markHash(tree) {
    if (location.pathname !== '/settings') return;
    tree.querySelectorAll('[data-office-branch="settings"] a').forEach(function (a) {
      if (a.hash && a.hash === location.hash) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
    });
  }

  function init() {
    var tree = document.getElementById('office-tree');
    if (!tree || tree.dataset.ready) return;
    tree.dataset.ready = '1';
    var branches = Array.prototype.slice.call(tree.querySelectorAll('details[data-office-branch]'));
    var open = saved();
    branches.forEach(function (d) {
      var k = d.dataset.officeBranch;
      if (!d.hasAttribute('data-office-here')) d.open = k in open ? open[k] : k === 'catalog' || k === 'sales';
      d.querySelector('summary').addEventListener('click', function () {
        var m = saved(); m[k] = !d.open; save(m);
      });
    });
    markHash(tree);
    var here = tree.querySelector('[aria-current="page"]');
    if (here) here.scrollIntoView({ block: 'nearest' });

    var box = tree.querySelector('[data-office-filter]');
    var none = tree.querySelector('[data-office-none]');
    var before = null;
    box.addEventListener('input', function () {
      var q = box.value.trim().toLocaleLowerCase();
      if (q && !before) before = branches.map(function (d) { return d.open; });
      var hits = 0;
      tree.querySelectorAll('.office-top').forEach(function (a) { a.hidden = !!q && a.textContent.toLocaleLowerCase().indexOf(q) < 0; if (!a.hidden) hits++; });
      branches.forEach(function (d, i) {
        var whole = d.querySelector('summary').textContent.toLocaleLowerCase().indexOf(q) >= 0, n = 0;
        d.querySelectorAll('.office-leaf').forEach(function (a) {
          a.hidden = !!q && !whole && a.textContent.toLocaleLowerCase().indexOf(q) < 0;
          if (!a.hidden) n++;
        });
        d.hidden = !n; hits += n;
        d.open = q ? n > 0 : before ? before[i] : d.open;
      });
      if (!q) before = null;
      none.hidden = hits > 0;
    });
  }

  window.addEventListener('hashchange', function () { var t = document.getElementById('office-tree'); if (t) markHash(t); });
  document.addEventListener('htmx:afterSettle', init);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init); else init();
})();
