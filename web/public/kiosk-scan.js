// Barcode reader on the self-order kiosk (owner 2026-12-29). A reader types
// its code as fast keys and ends with Enter; app.js's reader on the sale
// screen does the same, but the customer pages never load app.js.
// On the start screen a scan starts the order; in the shop it adds the item.
(function () {
  var SCAN_GAP_MS = 120, RESET_MS = 300, MIN = 4, PENDING = 'ut-kiosk-scan';
  var buf = '', gaps = [], last = 0, queue = [], busy = false;
  var shop = !!document.getElementById('selforder-modal');

  function isScan() {
    if (buf.length < MIN) return false;
    var s = gaps.slice().sort(function (a, b) { return a - b; });
    return s[Math.floor(s.length / 2)] < SCAN_GAP_MS && gaps.filter(function (g) { return g > SCAN_GAP_MS; }).length <= 1;
  }
  function take(code) {
    if (!shop) {
      try { sessionStorage.setItem(PENDING, code); } catch (e) { return; }
      var start = document.querySelector('.selforder-start');
      if (start) location.href = start.href; // the first question comes first
      return;
    }
    queue.push(code);
    next();
  }
  // One scan at a time: a quick second one must not lose the first's answer.
  function next() {
    if (busy || !queue.length) return;
    // Choosing options, paying or the finished order: not a moment to add.
    if (document.querySelector('dialog[open]')) { queue = []; return; }
    busy = true;
    var body = new URLSearchParams(); body.set('code', queue.shift());
    fetch('/api/self-order/barcode', { method: 'POST', body: body }).then(function (r) {
      var trigger = r.headers.get('HX-Trigger');
      return r.text().then(function (html) {
        var cart = document.getElementById('selforder-cart');
        if (cart && html) { cart.outerHTML = html; htmx.process(document.getElementById('selforder-cart')); }
        if (trigger) options(JSON.parse(trigger)['ut-kiosk-options'] || {});
      });
    }).catch(function () { queue = []; }).then(function () { busy = false; next(); });
  }
  // The item has options: the same window its tile opens.
  function options(d) {
    var m = document.getElementById('selforder-modal');
    htmx.ajax('GET', '/api/self-order/modifiers?item=' + encodeURIComponent(d.item) + '&code=' + encodeURIComponent(d.code), { source: '#selforder-grid', target: '#selforder-modal', swap: 'innerHTML' })
      .then(function () { if (m.children.length && !m.open) m.showModal(); }); // showmodal:allow self-order kiosk dialog (customer screen, no status bar or Lock)
  }
  document.addEventListener('keydown', function (e) {
    if (e.ctrlKey || e.altKey || e.metaKey || e.isComposing) return;
    var now = Date.now(), gap = now - last;
    if (e.key === 'Enter' || (e.key === 'Tab' && isScan())) {
      if (gap <= RESET_MS && isScan()) {
        // Else Enter also presses the tile the customer touched last.
        e.preventDefault(); e.stopPropagation();
        take(buf);
      }
      buf = ''; gaps = [];
      return;
    }
    if (e.key.length !== 1) return; // Shift and friends
    if (buf && gap > RESET_MS) { buf = ''; gaps = []; }
    if (buf) gaps.push(gap);
    if (e.key === ' ' && buf) e.preventDefault(); // Space presses buttons too
    buf += e.key; last = now;
  }, true);

  if (!shop) return;
  // A scan on the start screen waits for the shop's own basket to load first.
  document.body.addEventListener('htmx:afterSettle', function loaded(e) {
    if (((e.detail || {}).pathInfo || {}).requestPath !== '/api/self-order/cart') return;
    document.body.removeEventListener('htmx:afterSettle', loaded);
    var code = null;
    try { code = sessionStorage.getItem(PENDING); sessionStorage.removeItem(PENDING); } catch (e) { /* no storage */ }
    if (code) take(code);
  });
})();
