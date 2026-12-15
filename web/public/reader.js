/* On-reader app (ADR-0235, ux.md section 5): loaded ONLY when the server's
   `onreader` template func is true. The page is a view; the server is the
   source of truth for every money state. What this file does:
   - while a card payment is in flight, shows #reader-paying (amount, hint,
     Cancel), hides the method grid and blocks a second submit;
   - sets window.__readerPaying so app.js suspends the idle lock (the cashier
     cannot touch our page while the provider's screen is on top);
   - never touches #basket while the tender request is in flight: that
     request targets #basket, and swapping the node under it throws its
     verdict away (review R1). The request's own answer is the verdict;
   - when the tender request dies with no answer at all, re-reads the basket
     so the cashier sees what the server holds (pending / needs attention),
     never a guess. A recreated page renders the same from the server.
   No payment logic here: Cancel only REQUESTS a cancel; the tender request
   answers with the native verdict. */
(function () {
  'use strict';
  var SLOW_MS = 20000;
  var slowTimer = null;
  // The tender request is out and has not answered (or failed) yet.
  var inFlight = false;

  function panel() { return document.getElementById('reader-paying'); }

  function begin(form) {
    var p = panel();
    if (!p) return;
    inFlight = true;
    window.__readerPaying = true;
    document.body.classList.add('reader-busy');
    var amt = p.querySelector('.reader-paying-amount');
    var btn = document.getElementById('card-reader-confirm');
    if (amt && btn) amt.textContent = btn.getAttribute('data-amount') || '';
    var slow = p.querySelector('.reader-paying-slow');
    if (slow) slow.hidden = true;
    p.hidden = false;
    var submit = form && form.querySelector('button[type=submit]');
    if (submit) submit.disabled = true;
    clearTimeout(slowTimer);
    slowTimer = setTimeout(function () { if (slow) slow.hidden = false; }, SLOW_MS);
  }

  function end() {
    window.__readerPaying = false;
    clearTimeout(slowTimer);
    document.body.classList.remove('reader-busy');
    var p = panel();
    if (p) p.hidden = true;
  }

  function refreshBasket() {
    if (window.htmx) window.htmx.ajax('GET', '/ui/basket', { target: '#basket', swap: 'outerHTML' });
  }

  // Back from the provider's screen (or the screen woke up). While the tender
  // request is in flight there is nothing to do: its answer swaps #basket. A
  // waiting state with no request behind it (it should not happen) is cleared
  // from the server's state.
  function resume() {
    if (inFlight || !window.__readerPaying) return;
    end();
    refreshBasket();
  }

  document.addEventListener('htmx:beforeRequest', function (ev) {
    var el = ev.detail && ev.detail.elt;
    if (el && el.id === 'card-reader-form') begin(el);
  });
  // Any outcome of the tender request ends the waiting state; the swapped-in
  // basket carries the real verdict (#tap-panel).
  document.addEventListener('htmx:afterRequest', function (ev) {
    var el = ev.detail && ev.detail.elt;
    if (!el || el.id !== 'card-reader-form') return;
    inFlight = false;
    end();
    // No HTTP answer at all (status 0: the request was dropped): the outcome
    // is unknown to this page, so show the server's state.
    var xhr = ev.detail.xhr;
    if (!xhr || xhr.status === 0) refreshBasket();
  });
  // A basket swapped in by anything else while the tender is in flight must
  // not hide the panel (and its Cancel).
  document.addEventListener('htmx:afterSwap', function (ev) {
    if (!inFlight && ev.target && ev.target.id === 'basket') end();
  });

  document.addEventListener('click', function (ev) {
    var t = ev.target && ev.target.closest ? ev.target.closest('#reader-paying-cancel') : null;
    if (!t) return;
    t.disabled = true;
    try {
      fetch('/pay/tap/cancel', { method: 'POST', credentials: 'same-origin' })
        .then(function () { t.disabled = false; }, function () { t.disabled = false; });
    } catch (e) { t.disabled = false; }
  });

  document.addEventListener('visibilitychange', function () {
    if (document.visibilityState === 'visible') resume();
  });
  window.addEventListener('pageshow', resume);
  // The shell calls this from onStart (an existing-style JS hook, no payment interface).
  window.utReaderResume = resume;
})();
