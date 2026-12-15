// ut-docs#7101 (ADR-0218): behaviour of the picture gallery viewer
// (web/ui/partials/item_gallery.html). Touch swiping is the browser's own
// scroll-snap strip, so this file only keeps the counter, the Previous/Next
// buttons and dots in step, adds keys and tap-to-advance, and opens/closes the
// sell screen's #gallery-frame (a non-modal .show() dialog). Delegated from
// the document so a viewer swapped in by htmx needs no wiring.
(function () {
  'use strict';
  var doc = document;
  var opener = null;

  function rtl() { return doc.documentElement.getAttribute('dir') === 'rtl'; }
  function reduced() { return !!(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches); }
  function rootOf(el) { return el && el.closest ? el.closest('[data-ig]') : null; }
  function strip(r) { return r.querySelector('[data-ig-strip]'); }
  function total(r) { return parseInt(r.getAttribute('data-total'), 10) || 0; }
  function num(n) {
    try { return new Intl.NumberFormat(doc.documentElement.lang || undefined).format(n); } catch (e) { return String(n); }
  }
  function index(r) {
    var s = strip(r);
    if (!s || !s.clientWidth) return 0;
    return Math.round(Math.abs(s.scrollLeft) / s.clientWidth);
  }
  function sync(r) {
    var n = total(r), i = Math.min(Math.max(index(r), 0), Math.max(n - 1, 0));
    r.setAttribute('data-i', String(i));
    var c = r.querySelector('[data-ig-counter]');
    if (c) c.textContent = (r.getAttribute('data-counter') || '').replace('{position}', num(i + 1)).replace('{total}', num(n));
    var p = r.querySelector('[data-ig-prev]'), nx = r.querySelector('[data-ig-next]');
    if (p) p.hidden = i <= 0;
    if (nx) nx.hidden = i >= n - 1;
    var dots = r.querySelectorAll('.ig-dot');
    for (var d = 0; d < dots.length; d++) dots[d].classList.toggle('is-active', d === i);
  }
  function go(r, i) {
    var s = strip(r), n = total(r);
    if (!s || n < 1) return;
    i = Math.min(Math.max(i, 0), n - 1);
    s.scrollTo({ left: (rtl() ? -1 : 1) * i * s.clientWidth, behavior: reduced() ? 'auto' : 'smooth' });
  }

  var raf = 0;
  doc.addEventListener('scroll', function (ev) {
    var s = ev.target;
    if (!s || !s.matches || !s.matches('[data-ig-strip]')) return;
    var r = rootOf(s);
    if (!r) return;
    if (raf) cancelAnimationFrame(raf);
    raf = requestAnimationFrame(function () { raf = 0; sync(r); });
  }, true);

  // A tap on a picture advances, but not at the end of a swipe or a drag.
  var downX = null;
  doc.addEventListener('pointerdown', function (ev) {
    downX = ev.target && ev.target.closest && ev.target.closest('.ig-img') ? ev.clientX : null;
  }, true);

  doc.addEventListener('click', function (ev) {
    var t = ev.target;
    if (!t || !t.closest) return;
    var op = t.closest('[data-ig-open]');
    if (op) opener = op;
    var r = rootOf(t);
    if (!r) return;
    var b;
    if ((b = t.closest('[data-ig-prev]'))) { go(r, index(r) - 1); return; }
    if ((b = t.closest('[data-ig-next]'))) { go(r, index(r) + 1); return; }
    if ((b = t.closest('[data-ig-go]'))) { go(r, parseInt(b.getAttribute('data-ig-go'), 10) - 1); return; }
    if ((b = t.closest('[data-ig-large]'))) {
      var on = r.classList.toggle('ig-large');
      b.setAttribute('aria-pressed', on ? 'true' : 'false');
      var keep = index(r);
      requestAnimationFrame(function () { go(r, keep); sync(r); });
      return;
    }
    if (t.closest('.ig-img')) {
      var moved = downX !== null && Math.abs(ev.clientX - downX) > 8;
      downX = null;
      if (!moved && index(r) < total(r) - 1) go(r, index(r) + 1);
    }
  });

  doc.addEventListener('keydown', function (ev) {
    var r = rootOf(ev.target);
    if (!r || ev.altKey || ev.ctrlKey || ev.metaKey) return;
    var i = index(r), n = total(r), fwd = rtl() ? 'ArrowLeft' : 'ArrowRight', back = rtl() ? 'ArrowRight' : 'ArrowLeft';
    if (ev.key === fwd) { go(r, i + 1); ev.preventDefault(); }
    else if (ev.key === back) { go(r, i - 1); ev.preventDefault(); }
    else if (ev.key === 'Home') { go(r, 0); ev.preventDefault(); }
    else if (ev.key === 'End') { go(r, n - 1); ev.preventDefault(); }
    else if (ev.key === 'Escape' && r.classList.contains('ig-large')) {
      r.classList.remove('ig-large');
      ev.stopPropagation();
      ev.preventDefault();
    }
  }, true);

  // A picture that cannot be decoded becomes the text tile, never a broken-image icon.
  doc.addEventListener('error', function (ev) {
    var im = ev.target;
    if (!im || im.tagName !== 'IMG' || !im.classList.contains('ig-img') || !rootOf(im)) return;
    var tile = doc.createElement('div');
    tile.className = 'ig-tile';
    var p = doc.createElement('p');
    p.className = 'ig-tile-text';
    p.textContent = im.getAttribute('data-failed') || '';
    tile.appendChild(p);
    im.replaceWith(tile);
  }, true);

  // The sell screen's frame: open when a viewer lands in it, empty it on close.
  doc.addEventListener('htmx:afterSwap', function (ev) {
    var d = ev.detail;
    if (!d || !d.target) return;
    var r = d.target.querySelector ? d.target.querySelector('[data-ig]') : null;
    if (d.target.id === 'gallery-frame-body' && r) {
      var dlg = doc.getElementById('gallery-frame');
      if (dlg && !dlg.open) dlg.show();
      sync(r);
      r.focus({ preventScroll: true });
    }
  });
  doc.addEventListener('close', function (ev) {
    if (!ev.target || ev.target.id !== 'gallery-frame') return;
    var body = doc.getElementById('gallery-frame-body');
    if (body) body.innerHTML = '';
    if (opener && opener.isConnected && opener.focus) opener.focus();
    opener = null;
  }, true);
})();
