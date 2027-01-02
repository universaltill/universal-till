// ADR-0287 review R4 and round 3: a changing request that waits 2 s may be
// waiting for an urgent payment plugin switch (the till holds changing
// requests back for its few seconds). Every changing request counts: htmx
// ones (below) and raw fetch() calls such as the Pay button's tender and the
// plugin camera identify (this wrapper). After 2 s the page asks the till; if
// a switch runs, #pos-alert says so. The request goes on by itself.
(function(){
  if (typeof window === 'undefined' || typeof window.fetch !== 'function' || window.fetch.__utSwitchAware) return;
  var plainFetch = window.fetch;
  function pathOf(u) {
    try { return new URL(u, window.location.href).pathname; } catch (e) { return String(u || ''); }
  }
  window.utIsChangingRequest = function (verb, url) {
    var v = String(verb || 'GET').toUpperCase();
    var p = pathOf(url);
    if (p === '/api/plugin-switch') return false;
    return (v !== 'GET' && v !== 'HEAD') || p.indexOf('/api/pos/') === 0;
  };
  window.utAskPluginSwitch = function () {
    plainFetch.call(window, '/api/plugin-switch', {credentials: 'same-origin', cache: 'no-store'})
      .then(function(r){ return r.ok ? r.json() : null; })
      .then(function(s){
        if (!s || !s.switching || !s.message) return;
        var box = document.getElementById('pos-alert');
        var span = box && box.querySelector('.notice-text');
        if (!span) return;
        delete box.dataset.sticky;
        box.hidden = false;
        span.textContent = s.message;
      })
      .catch(function(){});
  };
  var aware = function (input, init) {
    var url = typeof input === 'string' ? input : (input && input.url) || '';
    var verb = (init && init.method) || (input && typeof input === 'object' && input.method) || 'GET';
    var p = plainFetch.apply(this, arguments);
    if (!window.utIsChangingRequest(verb, url)) return p;
    var timer = setTimeout(window.utAskPluginSwitch, 2000);
    var stop = function () { clearTimeout(timer); };
    p.then(stop, stop);
    return p;
  };
  aware.__utSwitchAware = true;
  window.fetch = aware;
})();

// Currency metadata comes from <body data-currency-*> (set by base.html from
// the configured currency). Decimals drive the major<->minor conversion:
// GBP=2 (pence), IRR/IRT=0 (no subunit). data-currency-suffix="1" puts the
// sign after the number and data-currency-gap is the space between them; the
// server decides both from the currency and the page's language. data-number-thousands/-decimal (same
// convention as server-side httpx.FormatMoney, ut-docs#1130) keep this
// client-rendered money agreeing with server-rendered money on the same
// screen (e.g. the payment overlay's pills next to the server-rendered
// basket total) — a de-DE till shows "1.234,56" everywhere, not "1.234,56"
// server-side and "1,234.56" here. Digit SHAPE (fa/ar numerals) follows
// data-number-digits (the locale's ten glyphs from the server's `digitset`
// func, "" for Latin locales; ut-docs#2679): format() applies the same
// substitution as Go's httpx.LocalizeDigits to the NUMBER part only
// (digits, ',' -> U+066C, '.' -> U+066B), never to the currency symbol, so
// a fee hint or voucher button matches the server-rendered basket. The
// prefill helper (toMajor) writes 0-9: it feeds editable inputs; the readers
// (parseMinor/toMinor) also take typed Arabic and Persian digits
// (ut-docs#9013, latinDigits). data-number-grouping="indian" (en-IN, ur-PK; the server's
// `numbergrouping` func) groups the integer part like Go's groupIndianStyle
// -- last 3 digits, then pairs ("10,00,000") -- instead of in threes
// (ut-docs#4071).
window.utCurrency = (function(){
  var d = document.body ? document.body.dataset : {};
  var decimals = parseInt(d.currencyDecimals || '2', 10);
  if (isNaN(decimals) || decimals < 0) decimals = 2;
  var factor = Math.pow(10, decimals);
  var display = d.currencyDisplay || '£';
  var suffix = d.currencySuffix === '1';
  // ut-docs#8976: the server says what stands between sign and number for
  // this page's language ("4,32\u00a0€"); no attribute means nothing.
  var gap = d.currencyGap || '';
  var thousandsSep = d.numberThousands || ',';
  var decimalSep = d.numberDecimal || '.';
  // ut-docs#2679: exactly 10 code points or no shaping at all.
  var digitGlyphs = Array.from(d.numberDigits || '');
  if (digitGlyphs.length !== 10) digitGlyphs = null;
  var indianGrouping = d.numberGrouping === 'indian';
  // ut-docs#4071: twin of Go's groupIndianStyle.
  function groupDigits(s){
    if (!indianGrouping) return s.replace(/\B(?=(\d{3})+(?!\d))/g, thousandsSep);
    if (s.length <= 3) return s;
    var out = s.slice(-3), head = s.slice(0, -3);
    while (head.length > 2) {
      out = head.slice(-2) + thousandsSep + out;
      head = head.slice(0, -2);
    }
    return head + thousandsSep + out;
  }
  function shapeDigits(num){
    if (!digitGlyphs) return num;
    return num.replace(/[0-9,.]/g, function(c){
      if (c === ',') return '\u066C';
      if (c === '.') return '\u066B';
      return digitGlyphs[c.charCodeAt(0) - 48];
    });
  }
  function formatMinor(units){
    var neg = units < 0; if (neg) units = -units;
    var major = Math.floor(units / factor);
    var num = groupDigits(major.toString());
    if (decimals > 0) num += decimalSep + String(units % factor).padStart(decimals, '0');
    num = shapeDigits(num);
    // The twin of Go's formatMoneyCurrency; the place of the sign and the gap
    // come from the server (moneyPlacement).
    var word = display.trim();
    var out = suffix ? num + gap + word : word + gap + num;
    var rtl = document.documentElement && document.documentElement.dir === 'rtl';
    // ut-docs#5410: a positive word/code prefix ("AED 12.50") is isolated in
    // RTL too, twin of Go's FormatMoneyDisplay; one-rune symbols stay bare.
    // ut-docs#8976: a sign after the number is one right-to-left isolate, twin
    // of Go's rtlIsolate; a word in Arabic script stays bare.
    if (rtl && suffix) {
      if (neg) out = '-' + out;
      return /[\u0600-\u077F\uFB50-\uFEFF]/.test(word) ? out : '\u2067' + out + '\u2069';
    }
    if (!neg) return (rtl && Array.from(word).length > 1) ? '\u2066' + out + '\u2069' : out;
    // ut-docs#3880, the twin of Go's formatMoney/FormatMoneyDisplay: the
    // sign leads the whole amount ("-£42.50", never "£-42.50"), and on an
    // RTL page a prefix-symbol negative is one left-to-right isolate so
    // the sign stays left of the symbol.
    out = '-' + out;
    return rtl ? '\u2066' + out + '\u2069' : out;
  }
  // ut-docs#9013, the twin of Go's numtext.Latin: typed ٠-٩ and ۰-۹ read as
  // 0-9, and ٫ (U+066B) becomes mark; left out, it stays. Everything else, ٬
  // (U+066C) and ، (U+060C) included, stays, so the reader refuses it.
  function latinDigits(text, mark){
    return String(text == null ? '' : text).replace(/[\u0660-\u0669\u06F0-\u06F9\u066B]/g, function(c){
      var n = c.charCodeAt(0);
      if (n === 0x066B) return mark || c;
      return String(n - (n >= 0x06F0 ? 0x06F0 : 0x0660));
    });
  }
  // ut-docs#2819: strict grammar, the client twin of Go's
  // httpx.ParseMoneyMajor (plus an optional leading minus for the payout/
  // adjustment fields). Number() used to accept "0x10" (1600), "1e3"
  // (100000), "19.999" (rounded to 2000) and "5.5" on a 0-decimal currency
  // (6). The field patterns refuse all of those today, but toMinor also
  // serves the tender and shift fields, so the parser must not rely on them.
  var amountRe = decimals > 0
    ? new RegExp('^(-?)([0-9]+)(?:([.,])([0-9]{1,' + decimals + '}))?$')
    : /^(-?)([0-9]+)$/;
  // signed: the field allows a leading minus (a pattern starting "-?": the
  // shift adjustment). Without it a minus is refused, as the server's
  // ParseMoneyMajorIn refuses it.
  function parseMinor(v, signed){
    // A Number (basketTotal's text fallback) is already a parsed amount:
    // keep the long-standing rounding for it; only text is held to the
    // grammar.
    if (typeof v === 'number') return isFinite(v) ? Math.round(v * factor) : NaN;
    var m = amountRe.exec(latinDigits(String(v == null ? '' : v).trim(), decimalSep));
    if (!m) return NaN;
    var frac = (m[4] || '');
    // A separator followed by exactly three digits (a three-decimal
    // currency only) is the decimal separator when it is this till's own
    // (data-number-decimal: "1,250" on a French till, "1.250" on an English
    // one); the other one is the thousands form there and is refused, as
    // ParseMoneyMajorIn does on the server. toMajor's prefill always reads
    // back.
    if (frac.length === 3 && m[3] !== decimalSep) return NaN;
    while (frac.length < decimals) frac += '0';
    var units = parseInt(m[2] + frac, 10);
    if (!isFinite(units) || units > Number.MAX_SAFE_INTEGER) return NaN;
    if (m[1] && !signed) return NaN;
    return m[1] ? -units : units;
  }
  return {
    decimals: decimals, factor: factor, display: display, suffix: suffix,
    // ut-docs#2815: a decimal COMMA ("3,50" -- German/Turkish keyboards,
    // the de/tr OSK) is a decimal separator, not garbage: it used to parse
    // as NaN and silently become 0. Only a single comma followed by at most
    // `decimals` digits is read that way, so an en-style thousands "1,234"
    // is still refused rather than misread as 1.234. parseMinor returns NaN
    // for anything unreadable, so a caller can refuse it instead of saving 0.
    parseMinor: parseMinor,
    latinDigits: latinDigits,
    toMinor: function(v, signed){
      var n = parseMinor(v, signed);
      return isNaN(n) ? 0 : n;
    },
    // ut-docs#2818: an editable field's prefill, in the shop language's
    // decimal separator ("4,00" on a German till) -- every caller's field
    // is read back by parseMinor/toMinor or the server's ParseMoneyMajor,
    // which accept either separator. No grouping: parseMinor refuses it.
    toMajor: function(units){
      var s = (units / factor).toFixed(decimals);
      return decimalSep === ',' ? s.replace('.', ',') : s;
    },
    format: formatMinor
  };
})();

// ut-docs#2819: a money field that accepts either decimal separator
// (httpx.MoneyPatternLocalAttr emits data-money-local) gets the shop-
// language message from <body data-money-invalid> instead of the browser's
// "Please match the requested format", which is in the device's OS
// language and doesn't say a comma is fine. Capture-phase listeners on the
// document run before any page's own `invalid` listener (the item dialog
// mirrors validationMessage into its notice area), so that page sees the
// localized text. The custom message is re-checked on every edit and on
// every submit-button click (Enter's implicit submission is a click too):
// a script can refill a field without an input event -- the item dialog
// loads the next item's price into the same input -- and a stale custom
// message would keep a now-valid field blocking the Save. This assumes a
// money form submits through a submit-button click; a form submitted by
// requestSubmit() or hx-trigger="change" after a script refill would lose
// its first submit to the stale message and needs its own re-check.
(function(){
  function applyMoneyValidity(el){
    if (!el || !el.hasAttribute || !el.hasAttribute('data-money-local')) return;
    el.setCustomValidity('');
    if (el.validity.patternMismatch) {
      // ut-docs#2954: a percent field (data-money-local="percent") always
      // takes decimals, so it never gets the 0-decimal shop's "whole
      // number" money message.
      var ds = (document.body && document.body.dataset) || {};
      var msg = el.getAttribute('data-money-local') === 'percent' ? ds.percentInvalid : ds.moneyInvalid;
      el.setCustomValidity(msg || '');
    }
  }
  document.addEventListener('input', function(ev){ applyMoneyValidity(ev.target); }, true);
  document.addEventListener('invalid', function(ev){ applyMoneyValidity(ev.target); }, true);
  document.addEventListener('click', function(ev){
    var btn = ev.target && ev.target.closest ? ev.target.closest('button, input[type="submit"]') : null;
    var form = btn && btn.form;
    if (!form) return;
    for (var i = 0; i < form.elements.length; i++) applyMoneyValidity(form.elements[i]);
  }, true);
})();

// ut-docs#2364: below 480px .nav reverts from the fixed-height rail to a
// horizontal top bar that WRAPS (app.css), so its real height varies with
// content/locale -- currently 3 rows at 360px -- and nothing CSS-only can
// track that. Same pattern as public/osk.js's updateReservedHeight(): measure
// the real element and publish it as a CSS custom property so anything that
// needs to sit below the bar (currently just .bugreport-panel) reads the
// true value instead of a guessed rem. Guarded to the <=480px matchMedia
// only -- above that breakpoint .nav is a full fixed-height rail and
// measuring it would publish a meaningless value nothing then uses (the var
// is only referenced inside app.css's own <=480px block).
(function(){
  var nav = document.querySelector('.nav');
  if (!nav) return;
  var mq = window.matchMedia('(max-width: 480px)');
  var last = 0;
  function updateTopbarHeight(){
    if (!mq.matches) return;
    var h = nav.getBoundingClientRect().height;
    if (h > 0 && h !== last) {
      document.documentElement.style.setProperty('--topbar-h', h + 'px');
      last = h;
    }
  }
  updateTopbarHeight();
  window.addEventListener('resize', updateTopbarHeight);
})();

(function(){
  var buf = "";
  var gaps = [];
  var last = 0;
  var timeout = null;
  // ut-docs#4342: a Bluetooth HID scanner sends one key per report slot
  // (62.5 ms on the Netum L8BL Pro, measured with getevent) and now and then
  // skips one (a single ~124 ms gap). Resetting on any gap over 100 ms
  // submitted only the digits after the hiccup ("9" for voucher
  // 5000000000029). A burst now survives gaps up to BURST_RESET_MS, and is
  // a scanner read when its median gap is under SCAN_GAP_MS with at most
  // one slower gap — a person typing (~150-250 ms per key) is not. 120, not
  // 100: a scanner on its slow Bluetooth transmit setting sends ~100 ms per
  // character and is still a scanner (review finding).
  var SCAN_GAP_MS = 120;
  var BURST_RESET_MS = 300;
  function resetBurst(){ buf = ""; gaps = []; }
  function isScannerBurst(){
    if (!buf || !gaps.length) return false;
    var sorted = gaps.slice().sort(function(a, b){ return a - b; });
    var median = sorted[Math.floor(sorted.length / 2)];
    var slow = 0;
    for (var i = 0; i < gaps.length; i++) { if (gaps[i] > SCAN_GAP_MS) slow++; }
    return median < SCAN_GAP_MS && slow <= 1;
  }
  function scanCodeInput(){
    var form = document.querySelector('form[action="/api/pos/scan"], form[hx-post="/api/pos/scan"]');
    return form ? form.querySelector('input[name="code"]') : null;
  }
  // src tells /api/pos/scan where the code came from (ut-docs#4342):
  // "scanner" or "camera" reads resolve items by exact code only; typed
  // entry ("") may still search by name.
  function submit(code, codeInput, src){
    var form = codeInput && codeInput.form;
    if(!form || !codeInput) return;
    var srcInput = form.querySelector('input[name="src"]');
    codeInput.value = code;
    if (srcInput) srcInput.value = src || "";
    if (window.htmx) { window.htmx.trigger(form, 'submit'); } else { form.submit(); }
    setTimeout(function(){
      // ut-docs#6909: the tender gate refused this scan; keep the code visible.
      if (document.body.dataset.utTender === '1' || (window.utTenderPending && window.utTenderPending())) return;
      codeInput.value = "";
      if (srcInput) srcInput.value = "";
    }, 0);
  }
  // A wedge scanner "types" its scan as fast keystrokes into whatever has
  // focus (ut-docs#423) — e.g. the sale screen's products-search box, which
  // has no scan handling of its own. The buffer above already recognizes
  // and submits the scan regardless of focus; this only cleans up the
  // stray characters the scanner left behind in a non-scan field, so they
  // don't survive as a corrupted filter query (search box) or a corrupted
  // quantity (the scan row's own qty input — "1" plus a 13-digit barcode
  // rang up as twelve trillion units).
  //
  // It strips the scanned code as a SUFFIX rather than blanking the field,
  // so whatever the cashier had already typed there survives. If the code
  // isn't the field's trailing text (caret was mid-string, a number input
  // rejected the value, focus is on a checkbox, …) nothing is touched at
  // all. Never touches the real scan input.
  //
  // MIN_SCAN_CLEANUP guards the cleanup — NOT the submit — against the
  // buffer's false positives: one fast keystroke followed by Enter within
  // 100ms is enough for `buf` to look like a scan, which is exactly what a
  // human typing a query into the search box and hitting Enter produces.
  // Submitting that as a bogus barcode is pre-existing behaviour and harmless
  // (the item is simply not found); silently eating the last character of
  // what they typed would not be. Every real scan — EAN-8/13, UPC, Code-128
  // SKUs, 4-5 digit PLUs — clears this floor comfortably. Deliberately does
  // not gate the submit itself: that would risk breaking a till already
  // scanning short internal codes today.
  var MIN_SCAN_CLEANUP = 4;
  function clearStrayScanTarget(target, code, codeInput){
    if (!target || target === codeInput || !code) return;
    if (code.length < MIN_SCAN_CLEANUP) return;
    if (target.tagName !== 'INPUT' && target.tagName !== 'TEXTAREA') return;
    var v = target.value;
    if (typeof v !== 'string' || v.slice(-code.length) !== code) return;
    target.value = v.slice(0, v.length - code.length);
    target.dispatchEvent(new Event('input', { bubbles: true }));
  }
  window.addEventListener('keydown', function(e){
    if (e.isComposing || e.metaKey || e.ctrlKey || e.altKey) return;
    var now = Date.now();
    var gap = now - last;
    if (gap > BURST_RESET_MS) { resetBurst(); }
    last = now;
    if (e.key === 'Enter') {
      // ut-docs#4214: a field that takes a scan itself (data-scan-own — the
      // Gift voucher popup's card number) keeps it: its Enter submits that
      // field's own form, never the sale screen's scan row.
      var own = document.activeElement;
      if (own && own.closest && own.closest('[data-scan-own]')) {
        resetBurst();
        return;
      }
      if (buf) gaps.push(gap);
      var scanned = isScannerBurst();
      var codeInput = scanCodeInput();
      var code = scanned ? buf : "";
      if (!code && codeInput && document.activeElement === codeInput) {
        code = (codeInput.value || '').trim();
      }
      if (code && codeInput) {
        e.preventDefault();
        clearStrayScanTarget(document.activeElement, code, codeInput);
        submit(code, codeInput, scanned ? 'scanner' : '');
      }
      resetBurst();
      return;
    }
    if (e.key.length === 1) {
      if (buf) gaps.push(gap);
      buf += e.key;
    }
    clearTimeout(timeout);
    timeout = setTimeout(resetBurst, BURST_RESET_MS);
  });

  // Clear the scan code field after ANY submission of the scan form, not
  // only the hardware/wedge path above (ut-docs#1177). osk.js's own '↵' key
  // (press('↵') -> form.requestSubmit()) and a direct tap on the visible
  // "Add" submit button both bypass submit() entirely, so neither cleared
  // the field — the next scan concatenated onto the stale value instead of
  // replacing it (reproduced live: two OSK-driven scans in a row produced
  // a garbled 27-digit code and "item not found", exactly the reported
  // symptom — SSH-injecting a real Enter keydown always took the hardware
  // path above and cleared the field, which is why that reproduction
  // step alone never showed the bug). Delegated at the document level on
  // the native 'submit' event so it fires regardless of trigger (a plain
  // click, htmx.trigger(), form.requestSubmit()) with no per-trigger-path
  // wiring needed — matches submit()'s own setTimeout(...,0): after the
  // value has already been read and sent, never before. A harmless no-op
  // duplicate of submit()'s own clear on the hardware/wedge/camera paths,
  // all of which already go through submit() above.
  document.addEventListener('submit', function (e) {
    var input = scanCodeInput();
    if (input && e.target === input.form) {
      setTimeout(function(){
        // ut-docs#6909: the gate refused it
        if (document.body.dataset.utTender === '1' || (window.utTenderPending && window.utTenderPending())) return;
        input.value = "";
      }, 0);
    }
  });

  // Exposed so other on-page scan sources (ut-docs#548's camera scan) submit
  // through the exact same path a wedge scan does, rather than duplicating
  // scanCodeInput()/submit()'s form-lookup and focus-safe-clear logic.
  window.utScan = { input: scanCodeInput, submit: submit };
})();

(function(){
  function toMinor(value){
    return window.utCurrency.toMinor(value);
  }

  function escapeHtml(str){
    return String(str || '').replace(/[&<>"']/g, function(ch){
      switch (ch) {
        case '&': return '&amp;';
        case '<': return '&lt;';
        case '>': return '&gt;';
        case '"': return '&quot;';
        case "'": return '&#39;';
        default: return ch;
      }
    });
  }

  function ready(fn){
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', fn, { once: true });
    } else {
      fn();
    }
  }

  function initSplitTender(){
    var card = document.getElementById('split-tender-card');
    if (!card || card.dataset.bound === '1') {
      return;
    }
    card.dataset.bound = '1';

    var form = card.querySelector('#split-tender-form');
    var addBtn = card.querySelector('#split-tender-add');
    var submitBtn = card.querySelector('#split-tender-submit');
    var clearBtn = card.querySelector('#split-tender-clear');
    var fillBtn = card.querySelector('#split-tender-fill');
    var paymentsList = card.querySelector('#split-tender-payments');
    var statusEl = card.querySelector('#split-tender-status');
    // ut-docs#1832: voucher redemption (a voucher_id on a "voucher"-method
    // payment). Optional — the panel keeps working without it. Selling a
    // voucher is a gift_voucher item's basket line since ut-docs#4214, so
    // this panel has no voucher-issue form any more.
    var methodSelect = form ? form.querySelector('[name="method"]') : null;
    var voucherField = card.querySelector('#split-tender-voucher-field');
    var voucherCheckBtn = card.querySelector('#split-tender-voucher-check');
    var changeField = card.querySelector('#split-tender-change-field');
    // ut-docs#1037: the Redeem row under the voucher-id field (a
    // specific-item voucher is handed over, never taken as tender).
    var redeemRow = card.querySelector('#split-tender-voucher-redeem');
    var redeemInfo = card.querySelector('#split-tender-voucher-redeem-info');
    var redeemBtn = card.querySelector('#split-tender-voucher-redeem-btn');
    // ut-docs#6566: which registry card reader takes a leg of a method that has
    // several (a registry row id, never a provider reader id).
    var readerField = card.querySelector('#split-tender-reader-field');
    var readerSelect = card.querySelector('#split-tender-reader');
    var readerAuto = '';
    var readerNames = new WeakMap();

    if (!form || !addBtn || !submitBtn || !clearBtn || !paymentsList) {
      return;
    }

    // ut-docs#925: this panel's own status/validation copy is user-facing and
    // must localize, but app.js is a shipped static file with no template
    // rendering, so it can't use CLAUDE.md's inline-<script> `var T = {...}`
    // pattern. It rides on data-msg-* attributes instead — the same bridge
    // #barcode-scan-overlay already uses in this template, keeping app.js
    // locale-free. Placeholders are `%s`, matching the Go-side locale strings
    // -- but ONLY the plain `%s` verb: this is not a Sprintf, so `%d` and
    // indexed `%[1]s` (both legal in Go-rendered keys) would pass through
    // literally. TestSplitTenderKeysUseOnlyPlainStringVerb pins these keys to
    // that subset so a translator reordering a sentence can't quietly ship a
    // literal `%[2]s` to an operator.
    var msg = card.dataset;
    function fmt(template){
      var args = Array.prototype.slice.call(arguments, 1);
      var i = 0;
      return String(template || '').replace(/%s/g, function(){
        return i < args.length ? args[i++] : '';
      });
    }

    var payments = [];
    function formatMoney(units){
      return window.utCurrency.format(units);
    }

    // Only the built-in "voucher" method carries a tracked redemption —
    // pos.CompleteSale honours voucher_id on that MethodID alone; the legacy
    // 'gift' method stays a generic, untracked tender and gets no id field.
    function isVoucherMethod(){
      return !!methodSelect && String(methodSelect.value || '').trim().toLowerCase() === 'voucher';
    }

    // Reveal the voucher-id field for the voucher method and hide Change
    // (a voucher redemption can't give change — sales.go rejects it — so
    // it's forced to 0 rather than left for the operator to trip over).
    function syncVoucherField(){
      var voucher = isVoucherMethod();
      if (voucherField) voucherField.hidden = !voucher;
      if (changeField) changeField.hidden = voucher;
      if (voucher) {
        var changeInput = form.querySelector('input[name="change"]');
        if (changeInput) changeInput.value = window.utCurrency.toMajor(0);
      }
      hideRedeem();
    }

    // ut-docs#1037: the Redeem row is only ever shown by a fresh Check
    // balance result — any change of method or code hides it again, so a
    // stale "Redeem" can never apply to a different voucher than the one
    // the cashier last checked.
    function hideRedeem(){
      if (redeemRow) redeemRow.hidden = true;
      if (redeemInfo) redeemInfo.textContent = '';
      if (redeemRow) redeemRow.removeAttribute('data-voucher-id');
    }

    // ut-docs#8465: whether the selected method is drawer cash
    // (payment_methods.type = 'cash', data-cash on its option).
    function isCashMethod(){
      if (!methodSelect || isVoucherMethod()) return false;
      var opt = methodSelect.options[methodSelect.selectedIndex];
      return !!(opt && opt.getAttribute('data-cash') === '1');
    }

    // How much this leg pays above what is still due (0 when it does not):
    // the change a cash leg must give, in minor units.
    function autoChange(amountMinor, tipMinor, changeMinor){
      var due = amountDue();
      if (!due) return 0;
      var remaining = due - netPayments();
      if (remaining < 0) remaining = 0;
      var over = amountMinor - (changeMinor || 0) - (tipMinor || 0) - remaining;
      return over > 0 ? over : 0;
    }

    // Keep the Change box showing the change as the amount is typed.
    function syncChangeBox(){
      var changeInput = form.querySelector('input[name="change"]');
      var amountInput = form.querySelector('input[name="amount"]');
      if (!changeInput || !amountInput) return;
      if (!isCashMethod()) { changeInput.value = window.utCurrency.toMajor(0); return; }
      var amountMinor = toMinor(amountInput.value);
      var tipInput = form.querySelector('input[name="tip"]');
      var tipMinor = tipInput ? Math.max(0, toMinor(tipInput.value)) : 0;
      changeInput.value = window.utCurrency.toMajor(amountMinor > 0 ? autoChange(amountMinor, tipMinor, 0) : 0);
    }

    function setStatus(message, level){
      if (!statusEl) return;
      statusEl.textContent = message || '';
      statusEl.classList.remove('error', 'success', 'info');
      if (message) {
        statusEl.classList.add(level || 'info');
      }
    }

    // Ask the picker endpoint (JSON) which readers the selected method has.
    // No readers (a legacy method): no field, no `reader` on the leg. Exactly
    // one ready: it is used without asking. Several: a select of the ready
    // ones, the last used pre-selected. A failed check never blocks the leg.
    function syncReaderField(){
      if (!readerField || !readerSelect || !methodSelect) return;
      var method = String(methodSelect.value || '').trim().toLowerCase();
      readerField.hidden = true;
      readerSelect.replaceChildren();
      readerAuto = '';
      if (!method) return;
      fetch('/api/pos/card-readers?source=pos&method=' + encodeURIComponent(method), { headers: { 'Accept': 'application/json' }, credentials: 'same-origin' })
        .then(function (r) { return r.ok ? r.json() : null; })
        .then(function (p) {
          var d = p && p.data;
          if (!d || !d.readers || !d.readers.length) return;
          if (String(methodSelect.value || '').trim().toLowerCase() !== method) return;
          var ready = d.readers.filter(function (x) { return x.selectable; });
          if (ready.length === 1) { readerAuto = ready[0].id; return; }
          if (ready.length < 2) return;
          var first = document.createElement('option');
          first.value = '';
          first.textContent = readerSelect.getAttribute('data-choose') || '';
          readerSelect.appendChild(first);
          ready.forEach(function (x) {
            var o = document.createElement('option');
            o.value = x.id;
            o.textContent = x.name;
            if (x.id === d.default) o.selected = true;
            readerSelect.appendChild(o);
          });
          readerField.hidden = false;
        })
        .catch(function () { /* offline or unreachable: the tender itself answers if a reader is needed */ });
    }

    function clearForm(){
      form.reset();
      var methodInput = form.querySelector('[name="method"]');
      if (methodInput) {
        if (methodInput.dataset && methodInput.dataset.default) {
          methodInput.value = methodInput.dataset.default;
        } else if (methodInput.tagName === 'SELECT' && methodInput.options.length) {
          methodInput.selectedIndex = 0;
        }
      }
      var changeInput = form.querySelector('input[name="change"]');
      if (changeInput) {
        changeInput.value = window.utCurrency.toMajor(0);
      }
      syncVoucherField();
      syncReaderField();
    }

    function renderPayments(){
      if (!payments.length) {
        paymentsList.classList.add('empty');
        paymentsList.innerHTML = '<p>' + escapeHtml(msg.msgNoPending) + '</p>';
        return;
      }
      paymentsList.classList.remove('empty');
      var html = payments.map(function(payment, idx){
        var net = payment.amount - (payment.change || 0) - (payment.tip || 0);
        var details = formatMoney(net);
        if (payment.tip) {
          details += ' <small>' + escapeHtml(fmt(msg.msgTipNote, formatMoney(payment.tip))) + '</small>';
        }
        if (payment.change) {
          details += ' ' + escapeHtml(fmt(msg.msgChangeNote, formatMoney(payment.change)));
        }
        if (payment.voucher_id) {
          details += '<br><small class="pill-code">' + escapeHtml(payment.voucher_id) + '</small>';
        }
        if (payment.reference) {
          details += '<br><small>' + escapeHtml(payment.reference) + '</small>';
        }
        if (payment.reader && readerNames.get(payment)) {
          details += '<br><small>' + escapeHtml(readerNames.get(payment)) + '</small>';
        }
        return '<div class="payment-pill"><div><strong>' + escapeHtml(methodLabel(payment.method)) + '</strong><div class="pill-meta">' + details + '</div></div><button type="button" class="pill-remove" data-remove-payment="' + idx + '">&times;</button></div>';
      }).join('');
      paymentsList.innerHTML = html;
    }

    function netPayments(){
      return payments.reduce(function(sum, payment){
        return sum + (payment.amount - (payment.change || 0) - (payment.tip || 0));
      }, 0);
    }

    // What the customer owes right now: the server-rendered basket total
    // (a gift voucher being sold is a basket line, ut-docs#4214, so it is
    // already in there).
    function amountDue(){
      return basketTotal();
    }

    function basketTotal(){
      var basket = document.getElementById('basket');
      if (!basket) return 0;
      var totalEl = basket.querySelector('.total');
      if (!totalEl) return 0;
      // Rendered text may use localized digits (fa/ar) — the raw minor units
      // ride on a data attribute instead.
      var minor = parseInt(totalEl.getAttribute('data-minor') || '', 10);
      if (!isNaN(minor)) return minor;
      var text = (totalEl.textContent || '').replace(/[^0-9.,-]/g, '').replace(/,/g, '');
      var num = Number(text);
      if (!text || Number.isNaN(num)) return 0;
      return window.utCurrency.toMinor(num);
    }

    // ut-docs#4626: pills and the "added" status show the method's visible
    // option text (translated), not its id. Display only: the payment object
    // POSTed to the server keeps just the id.
    function methodLabel(id){
      if (methodSelect) {
        for (var i = 0; i < methodSelect.options.length; i++) {
          if (methodSelect.options[i].value === id) {
            return (methodSelect.options[i].textContent || '').trim() || id;
          }
        }
      }
      return id;
    }

    function addPayment(){
      var data = new FormData(form);
      var method = (data.get('method') || '').trim();
      if (!method) {
        setStatus(msg.msgSelectMethod, 'error');
        return false;
      }
      var amountMinor = toMinor(data.get('amount'));
      if (amountMinor <= 0) {
        setStatus(msg.msgAmountPositive, 'error');
        return false;
      }
      var voucherID = '';
      if (isVoucherMethod()) {
        voucherID = String(data.get('voucher_id') || '').trim();
        if (!voucherID) {
          setStatus(msg.msgVoucherIdRequired, 'error');
          return false;
        }
      }
      var changeMinor = voucherID ? 0 : toMinor(data.get('change'));
      if (changeMinor < 0) changeMinor = 0;
      if (changeMinor > amountMinor) {
        setStatus(msg.msgChangeExceeds, 'error');
        return false;
      }
      // The tip is part of the amount handed over (core's convention); it is
      // never counted toward the bill. Voucher legs cannot carry one.
      var tipMinor = voucherID ? 0 : toMinor(data.get('tip'));
      if (tipMinor < 0) tipMinor = 0;
      // ut-docs#8465: cash above what is still due gives change, worked out
      // here (the server does the same, so a typed 0.00 never loses it); a
      // card or other non-cash leg above what is due is refused.
      var over = autoChange(amountMinor, tipMinor, changeMinor);
      if (over > 0 && !isCashMethod()) {
        setStatus(msg.msgNoncashOver, 'error');
        return false;
      }
      if (over > 0) changeMinor += over;
      if (tipMinor > amountMinor - changeMinor) {
        setStatus(msg.msgTipExceeds, 'error');
        return false;
      }
      // Slip guard, the same as the quick-pay tip row and the server: the
      // tips of all legs together are at most the bill (500 typed for 5.00).
      var tipsSoFar = payments.reduce(function(sum, p){ return sum + (p.tip || 0); }, 0);
      if (tipMinor > 0 && amountDue() > 0 && tipsSoFar + tipMinor > amountDue()) {
        setStatus(msg.msgTipTooLarge, 'error');
        return false;
      }
      var payment = { method: method, amount: amountMinor };
      if (changeMinor > 0) {
        payment.change = changeMinor;
      }
      if (tipMinor > 0) {
        payment.tip = tipMinor;
      }
      // ut-docs#6566: the chosen registry card reader (several ready), or the
      // one ready reader; absent for a method with no registry readers.
      if (readerField && !readerField.hidden) {
        var readerVal = String(readerSelect.value || '');
        if (!readerVal) {
          setStatus(msg.msgReaderRequired, 'error');
          return false;
        }
        payment.reader = readerVal;
        readerNames.set(payment, (readerSelect.selectedOptions[0] || {}).textContent || '');
      } else if (readerAuto) {
        payment.reader = readerAuto;
      }
      if (voucherID) {
        payment.voucher_id = voucherID;
      }
      var reference = (data.get('reference') || '').trim();
      if (reference) {
        payment.reference = reference;
      }
      payments.push(payment);
      renderPayments();
      clearForm();
      setStatus(fmt(msg.msgAdded, methodLabel(method), formatMoney(payment.amount - (payment.change || 0) - (payment.tip || 0))), 'success');
      return true;
    }

    // Best-effort balance preview (ut-docs#1832) via the existing
    // GET /api/vouchers/{id}. Never gates Add Payment: offline, a 404 or a
    // malformed body just reports and leaves the real verdict to the tender
    // POST. When the amount box is still empty, it's pre-filled with the
    // lesser of the balance and what's still due, the natural redemption.
    async function checkVoucherBalance(){
      var input = form.querySelector('input[name="voucher_id"]');
      var id = input ? String(input.value || '').trim() : '';
      if (!id) {
        setStatus(msg.msgVoucherIdRequired, 'error');
        return;
      }
      try {
        var response = await fetch('/api/vouchers/' + encodeURIComponent(id), { headers: { 'Accept': 'application/json' } });
        if (response.status === 404) {
          setStatus(msg.msgVoucherInvalid, 'error');
          return;
        }
        if (!response.ok) {
          setStatus(msg.msgVoucherCheckUnavailable, 'error');
          return;
        }
        var payload = await response.json();
        var voucher = payload && payload.data;
        if (!voucher || voucher.status !== 'active' || typeof voucher.balance !== 'number') {
          setStatus(msg.msgVoucherInvalid, 'error');
          return;
        }
        if (voucher.purpose === 'single_purpose') {
          // ut-docs#1037: a specific-item voucher was taxed when sold and
          // is never tender — instead of pre-filling the Amount box, offer
          // the deliberate second tap: Redeem (hands the item over, drains
          // the voucher at once). The row names the value and holder so
          // the cashier sees exactly what they are committing to.
          if (redeemRow && redeemInfo) {
            var info = formatMoney(voucher.original_amount);
            if (voucher.holder_label) info += ' · ' + voucher.holder_label;
            redeemInfo.textContent = info;
            redeemRow.setAttribute('data-voucher-id', voucher.id);
            redeemRow.hidden = false;
          }
          setStatus(msg.msgVoucherSinglePurpose, 'info');
          return;
        }
        hideRedeem();
        var amountInput = form.querySelector('input[name="amount"]');
        if (amountInput && !amountInput.value) {
          var remaining = amountDue() - netPayments();
          var suggested = Math.min(voucher.balance, remaining > 0 ? remaining : voucher.balance);
          if (suggested > 0) amountInput.value = window.utCurrency.toMajor(suggested);
        }
        setStatus(fmt(msg.msgVoucherBalance, formatMoney(voucher.balance)), 'info');
      } catch (err) {
        console.error('voucher balance check failed:', err);
        setStatus(msg.msgVoucherCheckUnavailable, 'error');
      }
    }

    // ut-docs#1037: the single-purpose hand-over. Irreversible on success
    // (the server drains the voucher in one step), so the button is
    // disabled while the request is in flight to swallow a double tap. A
    // 404/409 (unknown, already redeemed, or not a specific-item voucher
    // after all) gets the same invalid-voucher wording the balance check
    // uses; anything else is a "could not reach the till" retry prompt.
    async function redeemSinglePurposeVoucher(){
      if (!redeemRow || !redeemBtn) return;
      var id = redeemRow.getAttribute('data-voucher-id') || '';
      if (!id) {
        setStatus(msg.msgVoucherIdRequired, 'error');
        return;
      }
      redeemBtn.disabled = true;
      try {
        var response = await fetch('/api/vouchers/' + encodeURIComponent(id) + '/redeem', {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Accept': 'application/json' },
          body: '{}'
        });
        if (response.status === 401) {
          window.location.href = '/login';
          return;
        }
        if (response.status === 404 || response.status === 409) {
          setStatus(msg.msgVoucherInvalid, 'error');
          hideRedeem();
          return;
        }
        if (!response.ok) {
          setStatus(msg.msgNetworkError, 'error');
          return;
        }
        var payload = await response.json();
        var voucher = payload && payload.data;
        var amount = voucher && typeof voucher.original_amount === 'number' ? formatMoney(voucher.original_amount) : '';
        hideRedeem();
        var input = form.querySelector('input[name="voucher_id"]');
        if (input) input.value = '';
        setStatus(fmt(msg.msgVoucherRedeemedSingle, amount), 'success');
      } catch (err) {
        console.error('single-purpose voucher redeem failed:', err);
        setStatus(msg.msgNetworkError, 'error');
      } finally {
        redeemBtn.disabled = false;
      }
    }

    function fillRemaining(){
      var total = amountDue();
      if (!total) {
        setStatus(msg.msgBasketUnavailable, 'error');
        return;
      }
      var remaining = total - netPayments();
      if (remaining <= 0) {
        setStatus(msg.msgAlreadyCovered, 'info');
        return;
      }
      var amountInput = form.querySelector('input[name="amount"]');
      // The amount to hand over also covers the tip typed for this leg.
      var tipInput = form.querySelector('input[name="tip"]');
      var tipNow = tipInput ? toMinor(tipInput.value) : 0;
      if (tipNow < 0) tipNow = 0;
      if (amountInput) {
        amountInput.value = window.utCurrency.toMajor(remaining + tipNow);
        amountInput.focus();
      }
      var changeInput = form.querySelector('input[name="change"]');
      if (changeInput) {
        changeInput.value = window.utCurrency.toMajor(0);
      }
      setStatus(fmt(msg.msgFilled, formatMoney(remaining)), 'info');
    }

    async function submitPayments(){
      if (!payments.length) {
        var autoAdded = false;
        var amountInput = form.querySelector('input[name="amount"]');
        if (amountInput && amountInput.value) {
          autoAdded = addPayment();
        }
        if (!autoAdded) {
          setStatus(msg.msgNeedPayment, 'error');
          return;
        }
      }

      // ut-docs#8076: while the till is still being asked about a tender whose
      // answer was lost, a second tender could charge twice. Refuse before any
      // fetch; the check line (same text) is already on screen.
      if (window.utTenderPending && window.utTenderPending()) {
        var chkEl = document.getElementById('payment-check');
        setStatus((chkEl && chkEl.dataset.msgChecking) || '', 'info');
        return;
      }
      var tenderReq = window.utTenderBegin ? window.utTenderBegin() : '';
      submitBtn.disabled = true;
      setStatus(msg.msgSubmitting, 'info');
      // ut-docs#6909: the raw fetch is not an htmx xhr; the flag lets the
      // basket-request gate (utTenderGate) hold scans and taps while it runs.
      document.body.dataset.utTender = '1';
      var lostResponse = false; // ut-docs#6925
      try {
        var response = await fetch('/api/pos/tender', {
          method: 'POST',
          headers: {
            'Content-Type': 'application/json',
            'Accept': 'text/html',
            'X-UT-Tender-Request': tenderReq
          },
          body: JSON.stringify({ payments: payments, offline: offlineOverrideEnabled() || !navigator.onLine })
        });
        // ut-docs#2144: unlike hold/resume/scan (hx-post forms, fixed at the
        // auth-middleware level), this is a raw fetch() with no HX-Request
        // header, so an expired session's 401 reaches here directly. Without
        // this check, the branch below would render the raw, hardcoded-
        // English JSON error body ({"data":null,"error":{...}}) as the
        // payment status line — worse than the generic banner it was meant
        // to replace. Redirect the same way every other expired-session path
        // already does; nothing to roll back, the middleware short-circuits
        // BEFORE completeTender ever runs, so no payment was taken.
        if (response.status === 401) {
          window.location.href = '/login';
          return;
        }
        // ut-docs#8740: the browser resent the POST after a drop and this 409
        // is the copy's; the payment itself still runs or its answer is lost.
        if (response.headers.get('X-UT-Tender-Resent') === '1') {
          setStatus('', 'info');
          lostResponse = true;
          return;
        }
        var text = await response.text();
        if (window.utTenderAnswered) window.utTenderAnswered(); // ut-docs#8076: headers AND body arrived, so it was answered
        var genericFailure = msg.msgPaymentFailed;
        if (!response.ok) {
          // ut-docs#6566: a refused reader choice answers the JSON envelope
          // with a localized message (nothing was charged); show that text.
          var shown = text;
          try {
            var envelope = JSON.parse(text);
            if (envelope && envelope.error && envelope.error.message) {
              shown = envelope.error.message;
              syncReaderField();
            }
          } catch (parseErr) { /* plain text body */ }
          setStatus(shown || genericFailure, 'error');
          return;
        }
        var basket = document.getElementById('basket');
        if (basket) {
          basket.outerHTML = text;
          // Raw swap, not htmx: no afterSettle, so re-apply the tile badges (ut-docs#3241).
          if (window.UT && typeof window.UT.applyTileBadges === 'function') window.UT.applyTileBadges();
        }
        // ut-docs#921 review finding: a rejected tender (underpayment,
        // insufficient stock, the fiscal hard gate, ...) renders as a 200
        // with an in-basket error toast, not a 4xx -- same htmx-partial
        // contract every other tender control on this page already uses
        // (the pos_api.go handler never blockingly errors on a rejection,
        // it re-renders the basket in place so the operator's items
        // survive). Checking response.ok alone read that as success here,
        // wiping the operator's pending split payments and declaring "Sale
        // completed." on a sale that did not happen. #toast-message only
        // exists in the swapped markup at all when the server actually set
        // a ToastMessage, and only carries the "error" class when
        // ToastLevel is "error" (web/ui/partials/basket.html) -- re-query
        // the DOM the swap just wrote, don't trust the HTTP status alone.
        var rejection = document.getElementById('toast-message');
        if (rejection && rejection.classList.contains('error')) {
          var rejectionText = (rejection.querySelector('.notice-text') || rejection).textContent.trim();
          setStatus(rejectionText || genericFailure, 'error');
          return;
        }
        payments = [];
        renderPayments();
        clearForm();
        setStatus(msg.msgSaleCompleted, 'success');
        // ut-docs#1252: the split-tender card now lives inside the
        // #payment-overlay dialog (opened by the .payment-trigger button)
        // instead of always being on screen -- close it on an actually-
        // completed sale, same "checked the rejection branch above already
        // returned" guarantee the pay-grid buttons' own hx-on::after-request
        // close handler relies on (basket.html's #toast-message.error).
        var overlay = document.getElementById('payment-overlay');
        if (overlay && overlay.open) { overlay.close(); }
      } catch (err) {
        // ut-docs#925: err.message is raw, always-English browser text
        // ("Failed to fetch", ...) — the same leak class this card is about,
        // so it stays out of the operator-facing status and goes to the
        // console for diagnostics instead.
        console.error('split tender submit failed:', err);
        // ut-docs#8076: the Pay overlay's status line speaks (one live region).
        setStatus('', 'info');
        lostResponse = true;
      } finally {
        submitBtn.disabled = false;
        delete document.body.dataset.utTender;
        if (window.utTenderGateRelease) window.utTenderGateRelease();
        // ut-docs#6925: the request may have reached the till and committed
        // the sale; ask for its receipt (after the gate released above).
        if (lostResponse) {
          if (window.utTenderLost) window.utTenderLost();
          else if (window.utBasketResync) window.utBasketResync({ tenderLost: true });
        }
      }
    }

    // ut-docs#8076: the gate's re-read found the recovered receipt.
    document.body.addEventListener('ut:tender-check', function (e) {
      if (e.detail && e.detail.state === 'recovered') {
        payments = [];
        renderPayments();
        clearForm();
        setStatus(msg.msgSaleCompleted, 'success');
      }
    });

    addBtn.addEventListener('click', addPayment);
    ['input', 'change'].forEach(function(ev){
      var amountInput = form.querySelector('input[name="amount"]');
      var tipInput = form.querySelector('input[name="tip"]');
      if (amountInput) amountInput.addEventListener(ev, syncChangeBox);
      if (tipInput) tipInput.addEventListener(ev, syncChangeBox);
    });
    clearBtn.addEventListener('click', function(){
      payments = [];
      renderPayments();
      clearForm();
      setStatus(msg.msgCleared, 'info');
    });
    if (methodSelect) {
      methodSelect.addEventListener('change', syncVoucherField);
      methodSelect.addEventListener('change', syncReaderField);
      methodSelect.addEventListener('change', syncChangeBox);
    }
    if (voucherCheckBtn) {
      voucherCheckBtn.addEventListener('click', checkVoucherBalance);
    }
    var voucherIdInput = form.querySelector('input[name="voucher_id"]');
    if (voucherIdInput) {
      voucherIdInput.addEventListener('input', hideRedeem);
    }
    if (redeemBtn) {
      redeemBtn.addEventListener('click', redeemSinglePurposeVoucher);
    }
    if (fillBtn) {
      fillBtn.addEventListener('click', fillRemaining);
    }
    submitBtn.addEventListener('click', submitPayments);
    paymentsList.addEventListener('click', function(e){
      var target = e.target.closest('[data-remove-payment]');
      if (!target) return;
      var idx = Number(target.getAttribute('data-remove-payment'));
      if (Number.isNaN(idx)) return;
      payments.splice(idx, 1);
      renderPayments();
      setStatus(msg.msgRemoved, 'info');
    });

    renderPayments();
    syncVoucherField();
    syncReaderField();
  }

  // Tip row of the payment panel (payments.tips_enabled). "No tip" is the
  // default; a preset posts tip_bp (the server rounds the percent against the
  // real total, half up), a typed amount posts tip in minor units. The preview
  // amounts below use the same integer half-up rule as pos.TipForPercentBP, so
  // the figure on the button is the figure charged. Pure client state: it
  // never touches the network, so a tip never blocks a sale.
  function initTipRow(){
    var row = document.getElementById('tip-row');
    if (!row || row.dataset.bound === '1') return;
    row.dataset.bound = '1';
    var bpField = document.getElementById('tip-bp');
    var minorField = document.getElementById('tip-minor');
    var customField = document.getElementById('tip-custom-field');
    var customInput = document.getElementById('tip-custom-input');
    var totalEl = document.getElementById('tip-total');
    var kind = 'none';
    var bp = 0;

    function billTotal(){
      var el = document.querySelector('.basket .total');
      var minor = el ? parseInt(el.getAttribute('data-minor') || '', 10) : NaN;
      return isNaN(minor) ? 0 : minor;
    }
    function percentTip(total, basisPoints){
      if (total <= 0 || basisPoints <= 0) return 0;
      return Math.floor((total * basisPoints + 5000) / 10000);
    }
    function fmt(template, arg){
      return String(template || '').replace('%s', arg);
    }
    function currentTip(total){
      if (kind === 'percent') return percentTip(total, bp);
      if (kind === 'custom') {
        var n = window.utCurrency.parseMinor(customInput ? customInput.value : '');
        return isNaN(n) || n < 0 ? 0 : n;
      }
      return 0;
    }
    function refresh(){
      var total = billTotal();
      row.querySelectorAll('[data-tip-kind="percent"]').forEach(function(btn){
        var amt = btn.querySelector('.tip-opt-amt');
        var t = percentTip(total, parseInt(btn.getAttribute('data-tip-bp'), 10));
        if (amt) amt.textContent = total > 0 ? window.utCurrency.format(t) : '';
      });
      bpField.value = kind === 'percent' ? String(bp) : '';
      var tip = currentTip(total);
      minorField.value = kind === 'custom' && tip > 0 ? String(tip) : '';
      var tooLarge = tip > total && total > 0;
      // card-reader-picker.js (utCardCharge): the card Pay button and waiting panel add this tip.
      row.dataset.tipMinor = tooLarge ? '0' : String(tip);
      if (customInput) customInput.setAttribute('aria-invalid', tooLarge ? 'true' : 'false');
      if (tooLarge) {
        totalEl.hidden = false;
        totalEl.setAttribute('role', 'alert');
        totalEl.classList.add('error');
        totalEl.textContent = row.dataset.msgTooLarge || '';
      } else if (tip > 0) {
        totalEl.hidden = false;
        totalEl.removeAttribute('role');
        totalEl.classList.remove('error');
        totalEl.textContent = fmt(row.dataset.msgTotal, window.utCurrency.format(total + tip));
      } else {
        totalEl.hidden = true;
        totalEl.textContent = '';
      }
    }
    function choose(btn){
      kind = btn.getAttribute('data-tip-kind');
      bp = kind === 'percent' ? parseInt(btn.getAttribute('data-tip-bp'), 10) : 0;
      row.querySelectorAll('.tip-opt').forEach(function(o){
        var on = o === btn;
        o.classList.toggle('active', on);
        o.setAttribute('aria-pressed', on ? 'true' : 'false');
      });
      if (customField) customField.hidden = kind !== 'custom';
      if (kind === 'custom' && customInput) customInput.focus();
      refresh();
    }
    row.addEventListener('click', function(e){
      var btn = e.target.closest('.tip-opt');
      if (btn && row.contains(btn)) choose(btn);
    });
    if (customInput) customInput.addEventListener('input', refresh);
    // A tip above the bill never leaves the till: the tap on a method button
    // (or the card-reader form's submit) is stopped before htmx sees it, and
    // the message under the field says why. The server refuses it too, but
    // only with the generic failure notice.
    function stopOverTip(e){
      var elt = e.target && e.target.closest ? e.target.closest('[hx-include*="#tip-minor"]') : null;
      if (!elt) return;
      var total = billTotal();
      if (total > 0 && currentTip(total) > total) {
        e.preventDefault();
        e.stopPropagation();
        if (customInput) customInput.focus();
      }
    }
    document.addEventListener('click', stopOverTip, true);
    document.addEventListener('submit', stopOverTip, true);
    // A new basket total re-prices the preset amounts; an emptied basket
    // (the sale just completed, or was cleared) goes back to "No tip".
    document.body.addEventListener('htmx:afterSwap', function(){
      if (billTotal() === 0 && kind !== 'none') {
        if (customInput) customInput.value = '';
        choose(row.querySelector('[data-tip-kind="none"]'));
        return;
      }
      refresh();
    });
    refresh();
  }

  ready(initSplitTender);
  document.addEventListener('htmx:afterSwap', initSplitTender);
  ready(initTipRow);
  document.addEventListener('htmx:load', initSplitTender);
})();

// ut-docs#1629 (found reviewing #1625): #1625 gave the ORIGINAL Hold Sale /
// New Sale buttons in .tender-default-footer their own unambiguous
// accessible NAME while #payment-overlay is open, but did not (and, per
// its own review, correctly did not) address focus VISIBILITY — a
// different defect class. At desktop viewports where the overlay's fixed,
// right-anchored 26rem panel geometrically covers that footer (measured
// live up to ~1440px, see payment-overlay-footer-reachable-1542.spec.ts),
// the originals stay in the keyboard tab order with no visible focus
// indicator anywhere on screen: WCAG 2.2 SC 2.4.11 (Focus Not Obscured).
//
// A blanket `inert` on .tender-default-footer while the overlay is open
// was already considered and rejected by #1625's own review: the overlay
// opens non-modally (`.show()`, ut-docs#1385 — the on-screen keyboard must
// stay usable while it's open), so nothing outside it becomes inert today,
// and at WIDE viewports the originals are never covered at all and are
// driven directly by an existing spec
// (new-sale-closes-payment-overlay-1386.spec.ts, 1920x1080) — `inert`-ing
// the whole footer would silently break that already-legitimate path too,
// not just the genuinely-covered narrow one.
//
// Fix, narrower than that: `tabindex="-1"` on just these two originals,
// applied only while the overlay is open AND only while they are actually
// covered. Rather than re-encode the "~1440px" figure as a second,
// driftable magic breakpoint, this reuses the exact same center-point
// hit-test payment-overlay-footer-reachable-1542.spec.ts's own e2e spec
// already uses to prove coverage — so it tracks the real, current geometry
// (this file's responsive grid, the overlay's own CSS, RTL) instead of a
// number someone has to remember to update if any of those ever change.
// ut-docs#1674 (found by #1629's own review, same coverage sweep): the
// third footer button (Payment, the overlay's own trigger),
// `.tender-quickpay`'s one-tap charge button, and the phone-width New Sale
// duplicate (kiosk-checkout-start-phone) all measurably stayed focusable
// while 100%-covered too — #1629 deliberately left them out as beyond
// #1542/#1625's original two-button scope, not because they don't apply.
// quick-pay is the most urgent of the three: unlike Payment (activating it
// while already open is a no-op) it POSTs /api/pos/tender directly, so a
// keyboard operator could complete a charge on a control they can't see.
// All three share the exact same isCoveredByOverlay() hit-test and
// tabindex save/restore below — no new mechanism, just three more targets.
// quick-pay and the phone duplicate live outside .tender-default-footer
// (`.tender-quickpay` and `.kiosk-header.phone-fallback-only` respectively)
// so they're queried from `document`, not `footer`. (ut-docs#2702 removed
// the quick-pay row; candidates() below never named it specifically.)
//
// ut-docs#1702 (found by #1674's own review, same coverage sweep, with
// #1674's fix already applied): the hand-maintained targets array above
// doesn't generalize — the reviewer measured 11 (1024x600) / 8 (1280x800)
// / 4 (1920x1080) OTHER focusable controls on the sale screen (the scan
// input, products-add-link, the active category tab, product tiles, the
// scan-row Add button, .osk-toggle, …) still geometrically covered by the
// open overlay and still reachable, none of them in the array. Rather than
// a 6th/7th/... hardcoded entry, `candidates()` below queries every
// normally-focusable element outside `#payment-overlay` FRESH on each
// run (not a load-time snapshot like the old `targets` — the product grid
// is dynamic) and feeds it through the identical isCoveredByOverlay() hit-
// test. The old `targets` array and its `.filter(Boolean)` guard are gone;
// candidates() subsumes it (the 5 elements it named all match the broad
// selector below and are outside the overlay, so behavior for them is
// unchanged) and its own tests keep passing unmodified.
(function () {
  var overlay = document.getElementById('payment-overlay');
  if (!overlay) return;

  var SAVED_ATTR = 'data-a11y-tabindex-saved';
  // Deliberately broad — anything that can normally receive focus.
  // Elements this misses (a bare div with a click handler and no role/
  // tabindex, say) were never keyboard-reachable to begin with, so
  // leaving them out is correct, not a gap.
  var FOCUSABLE_SELECTOR = 'a[href], area[href], button, input, select, textarea, [tabindex]';

  function isCoveredByOverlay(el) {
    if (!overlay.open) return false;
    var r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) return false; // not rendered
    var at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return !!at && (at === overlay || overlay.contains(at));
  }

  // Queried fresh on every updateFocusability() call — the product grid,
  // held-sales list, etc. can change between one overlay-open and the
  // next, so a cached NodeList would silently stop covering new controls.
  function candidates() {
    return Array.prototype.filter.call(document.querySelectorAll(FOCUSABLE_SELECTOR), function (el) {
      if (overlay.contains(el)) return false; // never touch the overlay's own controls
      if (el.disabled) return false;
      var tabindex = el.getAttribute('tabindex');
      // tabindex="-1" with no SAVED_ATTR means something else (e.g. the
      // roving-tabindex ARIA-tabs pattern on inactive category tabs)
      // deliberately made this unfocusable on purpose — leave it alone,
      // don't fold it into our own save/restore bookkeeping.
      if (tabindex === '-1' && !el.hasAttribute(SAVED_ATTR)) return false;
      return true;
    });
  }

  function updateFocusability() {
    candidates().forEach(function (el) {
      if (isCoveredByOverlay(el)) {
        if (!el.hasAttribute(SAVED_ATTR)) {
          el.setAttribute(SAVED_ATTR, el.getAttribute('tabindex') || '');
        }
        el.setAttribute('tabindex', '-1');
      } else if (el.hasAttribute(SAVED_ATTR)) {
        var saved = el.getAttribute(SAVED_ATTR);
        if (saved) {
          el.setAttribute('tabindex', saved);
        } else {
          el.removeAttribute('tabindex');
        }
        el.removeAttribute(SAVED_ATTR);
      }
    });
  }

  // Every close path (.close() from the header ✕ button, every tender
  // hx-on::after-request success handler) removes the `open` attribute the
  // same native way — observing it, rather than hooking each call site
  // individually, catches all of them uniformly including any future one.
  // (Escape does NOT close this dialog — it's .show()n, not
  // .showModal()'d, ut-docs#1385, so Escape-to-dismiss only applies to the
  // top-layer/modal case and isn't a path here at all.) `.show()` sets the
  // same attribute to open, so this also covers the single .payment-trigger
  // open path with no separate hook.
  new MutationObserver(updateFocusability).observe(overlay, { attributes: true, attributeFilter: ['open'] });
  // The overlay never moves once open, but the covered/not-covered
  // boundary is a real, live viewport width, not a one-time computation —
  // a kiosk browser window can resize (or an operator can rotate/resize a
  // desktop window) while it's open. ut-docs#1702: a full-DOM sweep is
  // more work per call than the old 5-element array, and a drag-resize can
  // fire many `resize` events per second — coalesce to at most one sweep
  // per animation frame rather than one per event.
  var resizeRafId = null;
  window.addEventListener('resize', function () {
    if (!overlay.open) return;
    if (resizeRafId) return;
    resizeRafId = requestAnimationFrame(function () {
      resizeRafId = null;
      updateFocusability();
    });
  });
})();

// Sale-screen notification surface (ut-docs#213,
// docs/sale-screen-notifications.md): info/success notices
// auto-expire; error notices persist until the operator dismisses them.
//
// ut-docs#238 generalizes this from the single hardcoded #toast-message id
// to every .pos-notice currently in the document — the pattern now also
// covers non-sale-screen spots (catalog's export-save/labels-print
// handlers, and its own client-JS notices). Each element tracks its own
// dismissed state via its own dataset (was a single module-level flag,
// which could only ever track one notice at a time) — #toast-message's own
// timing/behaviour is unchanged by this, it's simply one of however many
// .pos-notice elements this now iterates.

// Shared client-JS .pos-notice builder (ut-docs#918) — extracted from the
// page-local copy ut-docs#238 first wrote inline in catalog.html, which
// only had 5 call sites; settings.html's ~9 ad-hoc-textContent spots made a
// 6th copy-paste not worth it. catalog.html keeps its own local copy for
// now (out of scope for #918 — no functional difference, just unmerged
// duplication tracked for a later cleanup pass) rather than risk touching
// its already-shipped behaviour in this change.
//
// level: "error" | "success" | "info" — error gets role="alert" and
// persists until dismissed; anything else gets role="status" and
// auto-expires (scheduleToastDismiss below).
//
// Built with DOM calls, never an innerHTML string: `text` is routinely NOT
// ours to trust (a server error message, user input echoed back), so it
// goes in via textContent, which cannot produce markup at all — see
// catalog.html's identical comment for the innerHTML/String.replace pitfall
// this avoids.
//
// The dismiss button's aria-label comes from <body data-notice-dismiss>
// (set by base.html via {{ T "notice.dismiss" }}) rather than a parameter —
// app.js is a static, non-templated asset, so it can't call {{ T }} itself;
// this is the same data-attribute convention utCurrency (top of this file)
// and base.html's data-conn-online/offline already use for the same reason.
function renderNotice(el, level, text, persist){
  if (!el) return;
  el.textContent = '';
  if (!text) return;
  var notice = document.createElement('div');
  notice.className = 'pos-notice ' + level;
  notice.setAttribute('role', level === 'error' ? 'alert' : 'status');
  // ut-docs#8142: persist=true marks page state that scheduleToastDismiss keeps.
  if (persist) notice.setAttribute('data-persist', '');
  var body = document.createElement('span');
  body.className = 'notice-text';
  body.textContent = text;
  var dismiss = document.createElement('button');
  dismiss.type = 'button';
  dismiss.className = 'notice-dismiss';
  dismiss.setAttribute('aria-label', (document.body && document.body.dataset.noticeDismiss) || '✕');
  dismiss.textContent = '✕';
  notice.appendChild(body);
  notice.appendChild(dismiss);
  el.appendChild(notice);
  if (typeof scheduleToastDismiss === 'function') scheduleToastDismiss();
}

function scheduleToastDismiss(){
  document.querySelectorAll('.pos-notice').forEach(function(toast){
    if (toast.dataset.dismissed === '1') return;
    // ut-docs#6154: a reusable notice (shown again by later actions) is never
    // auto-removed, hidden or not; only its own dismiss button hides it.
    if (toast.hasAttribute('data-reusable') || toast.hidden) return;
    // ut-docs#8142: data-persist marks page state (a notice describing the
    // page's current condition, e.g. the shadow-documents banner) rather than
    // a toast: never auto-removed. Unlike data-reusable it is not a slot that
    // later actions show again, so its dismiss button removes it.
    if (toast.hasAttribute('data-persist')) return;
    // errors persist until dismissed; a critical notice (ADR-0176) stays until
    // a manager acknowledges it -- it never auto-expires.
    if (toast.classList.contains('error') || toast.classList.contains('critical')) return;
    toast.dataset.dismissed = '1';
    // ADR-0176: a notice toast carries its own duration (data-dismiss-ms) and
    // pauses while hovered, focused or touched.
    var ms = parseInt(toast.dataset.dismissMs, 10);
    if (ms > 0) { utPausableDismiss(toast, ms); return; }
    setTimeout(function(){
      toast.classList.add('hide');
      setTimeout(function(){
        if (toast && toast.parentNode) {
          toast.parentNode.removeChild(toast);
        }
      }, 250);
    }, 2500);
  });
}

// utPausableDismiss removes a notice toast after ms, pausing the countdown
// while the pointer, keyboard focus or a finger is on it (ut-docs#5366: an
// operator reading it or reaching for Open must never lose it mid-tap).
function utPausableDismiss(toast, ms) {
  var left = ms, started = 0, timer = 0;
  toast.style.setProperty('--notice-ms', ms + 'ms');
  function gone() {
    toast.classList.add('hide');
    setTimeout(function(){ if (toast.parentNode) toast.parentNode.removeChild(toast); }, 250);
  }
  function run() { started = Date.now(); timer = setTimeout(gone, left); toast.classList.remove('paused'); }
  function pause() {
    if (!timer) return;
    clearTimeout(timer); timer = 0;
    left = Math.max(1000, left - (Date.now() - started));
    toast.classList.add('paused');
  }
  ['mouseenter', 'focusin', 'touchstart'].forEach(function(ev){ toast.addEventListener(ev, pause, { passive: true }); });
  ['mouseleave', 'focusout', 'touchend', 'touchcancel'].forEach(function(ev){
    toast.addEventListener(ev, function(){ if (!timer) run(); }, { passive: true });
  });
  run();
}

// Page notices: a notice above the page (data-page-notice, base.html) must not
// move the page under a finger. When an answer may take its place:
//   - as a page opens (within 2 s, before any touch);
//   - after the person's own press on the notice;
//   - after a quiet minute: no touch, no sale and no dialog open;
//   - an "urgent" one also at any time the hand has been off for a second.
// An answer that may not yet is kept, and takes its place at the first such
// moment: a slow till shows it as the next page opens. An answer that says a
// notice is over makes it blank in its place at once; its room closes later.
// Asked again: as a page opens, if it shows or its answer is older than
// data-max-age (so quick rail taps cost nothing); while it shows; and when quiet.
(function () {
  var FRESH_MS = 2000, QUIET_MS = 60000, HAND_OFF_MS = 1000, KEEP_MS = 300000, PRESS_MS = 30000;
  var loaded = document.readyState === 'complete';
  var shownAt = Date.now(), lastTouch = shownAt;
  var touched = false, down = false;
  var lastXhr = null;
  var askedAt = {}; // notice id -> when it was last asked
  var kept = {};    // notice id -> { html, over, at }: an answer waiting for its moment
  var shows = {};   // notice id -> the answer it shows

  function kindOf(el) { return el && el.getAttribute && el.getAttribute('data-page-notice'); }
  function boxes() { return document.querySelectorAll('[data-page-notice]'); }
  function notHere(box) {
    return (box.getAttribute('data-not-on') || '').split(' ').indexOf(location.pathname) >= 0;
  }
  function fresh() { return !touched && (!loaded || Date.now() - shownAt <= FRESH_MS); }
  // The end of a touch can get lost when the pressed control is swapped away.
  function pressed() { return down && Date.now() - lastTouch < PRESS_MS; }
  function quiet() {
    if (pressed() || Date.now() - lastTouch < QUIET_MS) return false;
    if (document.querySelector('#basket-lines .line-item')) return false;
    return !Array.prototype.some.call(document.querySelectorAll('dialog[open], [role=dialog]'), function (d) {
      return d.getClientRects().length > 0;
    });
  }
  // Nothing to see: empty, or only the pairing stream's hidden marker.
  function isOver(html) {
    var t = document.createElement('template');
    t.innerHTML = html;
    return !t.content.querySelector(':not(script):not([hidden])');
  }
  function mayChange(box, over) {
    if (fresh() || quiet()) return true;
    return kindOf(box) === 'urgent' && !over && !pressed() && Date.now() - lastTouch > HAND_OFF_MS;
  }
  // Used by android-update.js, whose notice is asked for only once.
  window.utPageSettled = function () { return !fresh() && !quiet(); };

  // On the contents, never the box: htmx starts an element again (and asks
  // twice) when its own attributes change.
  function blank(box, on) {
    Array.prototype.forEach.call(box.children, function (el) {
      el.style.visibility = on ? 'hidden' : '';
      el.inert = on;
    });
  }
  function show(box, html) {
    delete kept[box.id];
    blank(box, false);
    if (shows[box.id] === html && (html || !box.firstChild)) return;
    shows[box.id] = html;
    box.textContent = '';
    // A contextual fragment runs the notice's own script, as htmx's swap does.
    var range = document.createRange();
    range.selectNodeContents(box);
    box.appendChild(range.createContextualFragment(html));
    Array.prototype.forEach.call(box.children, function (el) { window.htmx.process(el); });
    window.htmx.trigger(box, 'htmx:afterSettle', { elt: box, target: box });
  }
  function settle() {
    boxes().forEach(function (box) {
      var k = kept[box.id];
      if (!k) return;
      // Too old to trust: it is asked again instead.
      if (!k.over && Date.now() - k.at > KEEP_MS) { delete kept[box.id]; delete askedAt[box.id]; return; }
      if (!notHere(box) && mayChange(box, k.over)) show(box, k.html);
    });
  }
  function ask(opened) {
    var idle = quiet();
    document.querySelectorAll('[data-page-notice][hx-get]').forEach(function (box) {
      if (notHere(box)) return;
      var age = Number(box.getAttribute('data-max-age')) * 1000;
      var showing = box.offsetHeight > 0;
      var old = age > 0 && Date.now() - (askedAt[box.id] || 0) > age;
      if (opened ? showing || old : old && (showing || idle)) window.htmx.trigger(box, 'ut:page-shown');
    });
  }

  function touch(e) {
    lastTouch = Date.now();
    touched = true;
    if (e.type === 'pointerdown' || e.type === 'touchstart') down = true;
    else if (e.type === 'pointerup') down = false;
    else if (e.type === 'touchend' || e.type === 'touchcancel') down = e.touches.length > 0;
    // A press on the notice itself decides: an older answer may not undo it.
    var box = e.type === 'pointerdown' && e.target && e.target.closest && e.target.closest('[data-page-notice]');
    if (box) delete kept[box.id];
  }
  ['pointerdown', 'pointerup', 'touchstart', 'touchend', 'touchcancel', 'keydown', 'wheel'].forEach(function (n) {
    document.addEventListener(n, touch, { capture: true, passive: true });
  });
  // A mouse released outside the window sends no pointerup.
  window.addEventListener('blur', function () { down = false; });
  window.addEventListener('load', function () { loaded = true; shownAt = Date.now(); });

  document.addEventListener('htmx:afterSettle', function (e) {
    var d = e.detail || {};
    if (!d.requestConfig || !d.requestConfig.boosted || !d.xhr || d.xhr === lastXhr) return;
    lastXhr = d.xhr; // htmx fires once per settled element
    shownAt = lastTouch = Date.now();
    touched = down = false;
    boxes().forEach(function (box) {
      if (!box.hasAttribute('hx-preserve')) delete shows[box.id]; // a new, empty box
      if (notHere(box)) show(box, '');
    });
    settle();
    ask(true);
  });
  // News pushed from outside (pairing-stream.js): ask at the next moment.
  document.addEventListener('tills-changed', function (e) {
    if (e.detail && e.detail.pushed) delete askedAt['pairing-notice-mount'];
  });
  document.addEventListener('htmx:beforeRequest', function (e) {
    var el = (e.detail || {}).elt;
    if (kindOf(el)) askedAt[el.id] = Date.now();
  });
  document.addEventListener('htmx:beforeSwap', function (e) {
    var d = e.detail || {};
    var box = d.target;
    if (!kindOf(box) || !d.shouldSwap) return;
    var html = String(d.serverResponse || '').trim();
    var rc = d.requestConfig || {};
    // A control inside the notice, or the event its answer fires.
    var own = (rc.elt && rc.elt !== box && box.contains(rc.elt)) ||
      (rc.elt === box && rc.triggeringEvent && rc.triggeringEvent.type !== 'ut:page-shown');
    if (own) { delete kept[box.id]; shows[box.id] = html; blank(box, false); return; }
    d.shouldSwap = false;
    var over = isOver(html);
    if (mayChange(box, over)) { show(box, html); return; }
    if (shows[box.id] === html) { delete kept[box.id]; blank(box, false); return; }
    kept[box.id] = { html: html, over: over, at: Date.now() };
    if (over) blank(box, true);
  });
  var ticks = 0;
  setInterval(function () {
    settle();
    if (++ticks % 5 === 0 && !document.hidden && window.htmx) ask(false);
  }, 1000);
})();

// ADR-0176 (ut-docs#5366) notices glue. (1) A toast is never shown while the
// payment overlay is open: the poll is cancelled, so the notice simply stays
// queued on the server (it is only marked shown when it renders), and the
// poll is re-run the moment the overlay closes. (2) The phone burger's label
// is count-aware while something is unread.
document.addEventListener('htmx:beforeRequest', function (evt) {
  var el = evt.detail && evt.detail.elt;
  if (!el || (el.id !== 'notices-toast' && el.id !== 'notifications-toast')) return; // ADR-0193: both mount ids until the legacy slice is deleted
  var po = document.getElementById('payment-overlay');
  if (po && po.open) evt.preventDefault();
});
document.addEventListener('close', function (evt) {
  if (evt.target && evt.target.id === 'payment-overlay' && window.htmx) htmx.trigger(document.body, 'notices-check');
}, true);
function utNoticesBurgerLabel() {
  var badge = document.getElementById('notifications-burger-badge') || document.getElementById('notices-burger-badge');
  var btn = document.querySelector('.nav-drawer-toggle');
  if (!badge || !btn) return;
  if (!btn.dataset.labelOpenBase) btn.dataset.labelOpenBase = btn.getAttribute('data-label-open') || '';
  var label = badge.dataset.label || btn.dataset.labelOpenBase;
  btn.setAttribute('data-label-open', label); // utNavDrawer reads it when the drawer closes
  if (btn.getAttribute('aria-expanded') !== 'true') btn.setAttribute('aria-label', label);
}
document.addEventListener('htmx:oobAfterSwap', function (evt) {
  var t = evt.detail && evt.detail.target;
  if (t && (t.id === 'notices-burger-badge' || t.id === 'notifications-burger-badge')) utNoticesBurgerLabel();
});
document.addEventListener('htmx:afterSwap', function (evt) {
  var t = evt.detail && evt.detail.target;
  if (t && (t.id === 'notices-bell' || t.id === 'notifications-bell')) utNoticesBurgerLabel();
});

// ADR-0193 (ut-docs#6385) notification centre glue. (1) The bell sends the
// change token its last answer carried (data-g) so an unchanged store answers
// 204 and htmx swaps nothing. (2) A refused dismiss (409: pinned or critical)
// answers the unchanged row, which htmx would otherwise drop as an error.
// (3) The undo bar collapses after data-undo-ms, paused while it has focus or
// a pointer is down on it. (4) Focus never falls to <body> after Dismiss, Undo
// or Mark all read.
document.addEventListener('htmx:configRequest', function (evt) {
  var el = evt.detail && evt.detail.elt;
  if (!el || el.id !== 'notifications-bell') return;
  var g = el.querySelector('[data-g]');
  if (g && g.getAttribute('data-g')) evt.detail.parameters.g = g.getAttribute('data-g');
});
document.addEventListener('htmx:beforeSwap', function (evt) {
  var d = evt.detail || {};
  if (d.xhr && d.xhr.status === 409 && d.requestConfig && String(d.requestConfig.path || '').indexOf('/notifications/') === 0) {
    d.shouldSwap = true;
    d.isError = false;
  }
});
function utNotifArmUndo(bar) {
  if (bar.dataset.armed) return;
  bar.dataset.armed = '1';
  var li = bar.closest('li') || bar;
  var ms = parseInt(bar.getAttribute('data-undo-ms'), 10) || 8000;
  var timer = null, held = false;
  function run() { if (timer) clearTimeout(timer); timer = setTimeout(function () { if (!held) li.classList.add('is-collapsing'); }, ms); }
  function hold() { held = true; if (timer) { clearTimeout(timer); timer = null; } }
  function release() { held = false; run(); }
  // Hold only for keyboard focus: after a tap app.js moves focus to Undo
  // programmatically (not :focus-visible), which must not freeze the timer.
  li.addEventListener('focusin', function (e) {
    var kb = true;
    try { kb = e.target.matches(':focus-visible'); } catch (err) { kb = true; }
    if (kb) hold();
  });
  li.addEventListener('pointerdown', hold);
  li.addEventListener('focusout', release);
  li.addEventListener('pointerup', release);
  li.addEventListener('pointercancel', release);
  run();
}
document.addEventListener('htmx:afterSettle', function (evt) {
  var cfg = (evt.detail && evt.detail.requestConfig) || {};
  var path = String(cfg.path || '');
  if (path.indexOf('/notifications/') !== 0) return;
  document.querySelectorAll('[data-undo-ms]').forEach(utNotifArmUndo);
  if (document.activeElement && document.activeElement !== document.body) return;
  var f = null;
  if (/\/dismiss(\?|$)/.test(path)) f = document.querySelector('.notif-undo [data-testid="notification-undo-btn"]');
  else if (/\/undo(\?|$)/.test(path)) f = document.querySelector('.notif-row [data-testid="notification-dismiss"]');
  else if (path.indexOf('/notifications/read-all') === 0) f = document.getElementById('notif-readall') || document.getElementById('notif-tab-inbox');
  if (f) f.focus();
});

// ut-docs#6653 slice 3: after a Retry / Resolve answer replaces the "Payments
// needing attention" card, the pressed button no longer exists; move focus to
// the card's flash region (tabindex -1) so a keyboard or screen-reader user
// hears the outcome instead of being dropped at the top of the page. Only when
// the answer carries a flash, so the lazy load of the card never takes focus.
document.addEventListener('htmx:afterSwap', function (evt) {
  var t = evt.detail && evt.detail.target;
  if (!t || t.id !== 'pay-attention') return;
  var msg = t.querySelector('#pay-attention-msg[data-focus-after-action]');
  if (msg && msg.textContent.trim() !== '') msg.focus();
});

// ut-docs#126 (L3): after "Allow card taps" replaces the Tap to Pay card, the pressed button is gone;
// move focus to the new title. Only the grant answer carries the marker, so the 2 s poll never takes focus.
document.addEventListener('htmx:afterSwap', function () {
  var h = document.querySelector('#tap-settings-title[data-focus-after-action]');
  if (!h) return;
  h.removeAttribute('data-focus-after-action');
  h.focus();
});

// ADR-0098: app.js loads once per document (defer) -- the readyState guard
// covers the deferred-script case; boosted arrivals come through afterSwap.
if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scheduleToastDismiss);
else scheduleToastDismiss();
document.addEventListener('htmx:afterSwap', scheduleToastDismiss);

// ut-docs#3879: a failed plugin view action leaves the form in place
// (HX-Reswap: none) and fills #plugin-view-alert out of band. That slot sits
// above the view, so on a long page the operator who tapped a submit button
// at the bottom would never see it — bring it into view. 'nearest' does not
// move a page whose alert is already visible.
document.addEventListener('htmx:oobAfterSwap', function (evt) {
  var t = evt.detail && evt.detail.target;
  if (!t || !t.classList || !t.classList.contains('plugin-view-alert') || !t.firstElementChild || !t.scrollIntoView) return;
  t.scrollIntoView({ block: 'nearest' });
});

// Tester round 3 (2026-12-16): a plugin view answers a posted step with a
// red notice (New booking > Book with nothing picked); on a long page the
// operator who pressed a button low down never saw it. After a POST that
// swapped a plugin view, bring its first error notice into view and give it
// focus (screen readers read it; never a GET, so a page load takes no focus).
document.addEventListener('htmx:afterSettle', function (evt) {
  var d = evt.detail || {};
  var verb = d.requestConfig && d.requestConfig.verb;
  var t = d.target;
  if (!t || !t.querySelector || String(verb || '').toLowerCase() !== 'post') return;
  var n = t.querySelector('.plugin-view-notice.error');
  if (!n) return;
  var r = n.getBoundingClientRect();
  var h = window.innerHeight || document.documentElement.clientHeight;
  if (r.top < 0 || r.bottom > h) n.scrollIntoView({ block: 'center' });
  if (!n.hasAttribute('tabindex')) n.setAttribute('tabindex', '-1');
  try { n.focus({ preventScroll: true }); } catch (e) { /* old engine */ }
});

// ut-docs#4379: a chat question re-renders the whole chat component into its
// target (the thinking bubble, then the answer), which drops focus from the
// question box, so a follow-up meant tapping it again. A question the
// operator sent marks the target; when the swap that ends the thinking
// lands (no thinking bubble left), focus goes back to the question box --
// unless the operator has moved on to another control meanwhile. A first
// load, or a swap nobody asked a question for, never takes focus.
document.addEventListener('htmx:beforeRequest', function (evt) {
  var d = evt.detail || {};
  if (!d.elt || !d.target || !d.elt.classList || !d.elt.classList.contains('plugin-chat-ask')) return;
  d.target.setAttribute('data-ut-chat-refocus', '');
});
// A failed question (#3879: HX-Reswap none, the alert scrolled into view)
// clears the mark and leaves focus alone, so the alert stays on screen;
// so does any request into the target that never swapped (network drop,
// plain-text 5xx) -- afterRequest fires after afterSwap in htmx 1.9.
function chatRefocusFailed(evt) {
  var d = evt.detail || {};
  if (d.target && d.target.removeAttribute && !d.successful) d.target.removeAttribute('data-ut-chat-refocus');
}
document.addEventListener('htmx:afterRequest', chatRefocusFailed);
document.addEventListener('htmx:afterSwap', function (evt) {
  var d = evt.detail || {};
  var t = d.target;
  if (!t || !t.hasAttribute || !t.hasAttribute('data-ut-chat-refocus')) return;
  if (d.xhr && d.xhr.status >= 400) { t.removeAttribute('data-ut-chat-refocus'); return; }
  if (t.querySelector('.plugin-chat-thinking')) return; // still thinking: keep the mark
  t.removeAttribute('data-ut-chat-refocus');
  var a = document.activeElement;
  if (a && a !== document.body && !t.contains(a)) return; // operator moved on
  var q = t.querySelector('.plugin-chat-ask input[name="question"]');
  if (q) q.focus({ preventScroll: true });
});

// ut-docs#5749: hx-disabled-elt disables the control for the length of the
// request, and a disabled element cannot hold focus, so a keyboard operator
// who pressed Enter on a submit button was dropped onto <body> and lost their
// place. When a request starts from (or inside) an hx-disabled-elt scope and
// the focused control is within the requesting element, remember it per xhr.
// htmx 1.9 re-enables the disabled elements just BEFORE htmx:afterRequest
// (afterSwap still sees them disabled), so restore there: back to that
// control, or -- if the swap removed it, or it sits in a dialog that just
// closed -- to the result region (the target's live region, else the target;
// an outerHTML swap that replaced the target is found again by id), so the
// outcome is read out. Only when focus really fell to <body>: a deliberate
// move (the chat refocus above, a dialog, the operator tabbing on
// mid-request) is left alone. A swap delayed past afterRequest (swap:Nms,
// view transitions -- unused today) would undo this restore.
var disabledFocus = new WeakMap();
document.addEventListener('htmx:beforeRequest', function (evt) {
  var d = evt.detail || {};
  var a = document.activeElement;
  if (!d.xhr || !d.elt || !d.elt.closest || !d.elt.closest('[hx-disabled-elt]')) return;
  if (!a || a === document.body || !d.elt.contains(a)) return;
  disabledFocus.set(d.xhr, { el: a, target: d.target, targetId: d.target && d.target.id });
});
document.addEventListener('htmx:afterRequest', function (evt) {
  var d = evt.detail || {};
  var rec = d.xhr && disabledFocus.get(d.xhr);
  if (!rec) return;
  disabledFocus.delete(d.xhr);
  var a = document.activeElement;
  if (a && a !== document.body) return; // focus was moved on purpose
  if (rec.el.isConnected && !rec.el.disabled) {
    rec.el.focus({ preventScroll: true });
    if (document.activeElement === rec.el) return;
  }
  var t = rec.target;
  if ((!t || !t.isConnected) && rec.targetId) t = document.getElementById(rec.targetId);
  if (!t || !t.isConnected) return;
  t = t.closest('[aria-live],[role=status],[role=alert]') || t;
  if (!t.hasAttribute('tabindex')) {
    t.setAttribute('tabindex', '-1');
    t.addEventListener('blur', function () { t.removeAttribute('tabindex'); }, { once: true });
  }
  t.focus({ preventScroll: true });
});

// ut-docs#4114: a paging link inside a content slot panel swaps just that
// panel (innerHTML), so the tapped <a> is destroyed and focus would fall to
// <body>, throwing a keyboard or switch user back above the nav rail. Remember
// the request (per xhr, like disabledFocus), mark the panel busy for a screen
// reader (aria-busy; the visual busy state is .htmx-request via hx-indicator),
// and after a successful swap put focus back inside the panel: the link with
// the same rel (Next stays on Next), else the other link (the last page has no
// Next), else the page indicator, else the panel itself. Only when focus really
// fell to <body> or was removed with the old content: a deliberate move
// mid-request is left alone. A failed request swaps nothing, so focus stays on
// the link (Enter retries) and only the busy mark is cleared. No strings here.
var pagingFocus = new WeakMap();
document.addEventListener('htmx:beforeRequest', function (evt) {
  var d = evt.detail || {};
  if (!d.xhr || !d.elt || !d.elt.matches || !d.elt.matches('.plugin-view-paging a[rel]')) return;
  pagingFocus.set(d.xhr, { rel: d.elt.getAttribute('rel'), panel: d.target, pos: d.elt.getAttribute('aria-describedby') });
  d.elt.setAttribute('data-ut-busy', '1');
  if (d.target && d.target.setAttribute) d.target.setAttribute('aria-busy', 'true');
});
document.addEventListener('htmx:afterSwap', function (evt) {
  var d = evt.detail || {};
  var rec = d.xhr && pagingFocus.get(d.xhr);
  if (!rec || !d.target || d.xhr.status >= 400) return;
  var panel = d.target;
  var a = document.activeElement;
  if (a && a !== document.body && a.isConnected) return; // operator moved on
  var other = rec.rel === 'next' ? 'prev' : 'next';
  // Scope to the table that was paged (its indicator id), not the first nav.
  var posEl = rec.pos ? document.getElementById(rec.pos) : null;
  var nav = (posEl && posEl.parentNode) || panel;
  var el = nav.querySelector('a[rel="' + rec.rel + '"]') ||
    nav.querySelector('a[rel="' + other + '"]') ||
    posEl || panel.querySelector('.plugin-view-paging-pos');
  if (!el) {
    el = panel;
    if (!el.hasAttribute('tabindex')) {
      el.setAttribute('tabindex', '-1');
      el.addEventListener('blur', function () { el.removeAttribute('tabindex'); }, { once: true });
    }
  }
  el.focus({ preventScroll: true });
  if (el.scrollIntoView) el.scrollIntoView({ block: 'nearest' });
});
document.addEventListener('htmx:afterRequest', function (evt) {
  var d = evt.detail || {};
  var rec = d.xhr && pagingFocus.get(d.xhr);
  if (!rec) return;
  // Not deleted here: htmx fires sendError/timeout after afterRequest and the
  // handler below still needs the record. The WeakMap key (xhr) is collected
  // with the request.
  if (d.elt && d.elt.removeAttribute) d.elt.removeAttribute('data-ut-busy');
  if (rec.panel && rec.panel.removeAttribute) rec.panel.removeAttribute('aria-busy');
});

// ut-docs#6687: a network failure or timeout of a paging link swaps nothing
// and, being no HTTP answer, carries no server-rendered notice. The panel's
// nav holds the existing translated plugin.view.page_failed notice in a
// <template> (no string here); copy it into the panel's own alert slot. The
// slot sits outside the panel, so the next successful answer's OOB clear
// removes it. Focus stays on the link, the page stays as it was.
['htmx:sendError', 'htmx:timeout'].forEach(function (name) {
  document.addEventListener(name, function (evt) {
    var d = evt.detail || {};
    var rec = d.xhr && pagingFocus.get(d.xhr);
    if (!rec || !rec.panel || !rec.panel.id || !rec.panel.querySelector) return;
    var tpl = rec.panel.querySelector('.plugin-view-paging-failed');
    var box = document.getElementById(rec.panel.id + '-alert');
    if (tpl && box && tpl.content) box.replaceChildren(tpl.content.cloneNode(true));
    // Backstop if afterRequest has not run yet for this xhr.
    if (rec.panel.removeAttribute) rec.panel.removeAttribute('aria-busy');
    if (d.elt && d.elt.removeAttribute) d.elt.removeAttribute('data-ut-busy');
  });
});

// ut-docs#2162: web/ui/layouts/base.html's own <title> only ever renders
// on a full-page response — an in-panel swap (/items, /admin,
// /help/{topic}) never touches document.title at all, so the browser tab
// kept showing whichever shell's own bare-GET title it started on.
// internal/httpx.RenderContentFragment/RenderPartial (Go side) set the
// X-UT-Page-Title response header (percent-encoded — see that header's own
// comment for why: getResponseHeader() reads bytes as Latin-1, not UTF-8,
// and this product ships ar/fa/tr locales) whenever the swapped fragment's
// template data carries a "title". This is the one place that reads it
// back. Scoped to an explicit swap-target allowlist, NOT "any response
// carrying the header": /import's modal (#import-modal) also renders
// through RenderContentFragment and would otherwise wrongly retitle the
// tab to "Import" while just a dialog is open over the real panel.
document.addEventListener('htmx:afterSwap', function (evt) {
  var target = evt.detail && evt.detail.target;
  if (!target || ['items-panel', 'admin-panel', 'manual-panel'].indexOf(target.id) === -1) return;
  var xhr = evt.detail.xhr;
  var encoded = xhr && xhr.getResponseHeader('X-UT-Page-Title');
  if (!encoded) return;
  try { document.title = decodeURIComponent(encoded); } catch (_) {}
});

// ut-docs#3356: on a phone the manual's tree hides while a topic shows, so a
// tapped topic swaps in with the page still scrolled to where the tree link
// was. Scroll back to the top. The document itself scrolls on this page (no
// inner scroll container) and the fixed top bar already clears the content,
// so scrollTo(0,0) shows the back link and heading; scrollIntoView on
// #manual would tuck the back link under that bar. Typing in the search box
// also swaps #manual-panel; skip that so the page doesn't jump mid-keystroke.
// After settle, not swap: the browser re-anchors the scroll once the hidden
// tree leaves the layout, which undid an afterSwap scroll (see also
// overflow-anchor on .manual in app.css).
document.addEventListener('htmx:afterSettle', function (evt) {
  var target = evt.detail && evt.detail.target;
  if (!target || target.id !== 'manual-panel') return;
  if (!window.matchMedia('(max-width: 52rem)').matches) return;
  // Without :has() (app.css) the tree never hides, so the top of the page is
  // the tree, not the topic — bring the topic into view instead.
  var hasHas = window.CSS && CSS.supports && CSS.supports('selector(:has(*))');
  var trig = evt.detail.requestConfig && evt.detail.requestConfig.triggeringEvent;
  if (trig && trig.type !== 'click') return;
  requestAnimationFrame(function () {
    if (hasHas) window.scrollTo(0, 0); else target.scrollIntoView({ block: 'start' });
  });
});

// ut-docs#2319: the All grid's "load more" button (buttons.html's
// all-more-button, hx-swap="outerHTML" on itself) drops keyboard focus to
// <body> once it retires itself, the same class of bug utTileJiggle's
// exit() already guards against for a different control (this file's own
// comment there: "keep keyboard focus on the screen rather than letting it
// fall to <body>"). Per the verified htmx 1.9.12 outerHTML mechanics
// documented on the fade-in-on-swap listener below, `evt.detail.target` is
// the OLD, detached button by the time this fires, but its `id` attribute
// survives detachment — so a same-id lookup finds the live replacement
// whenever more items remain (AllMore's own fragment re-renders the same
// #buttons-all-more id).
//
// Scope, corrected in independent review (ut-docs#2319 review, verified
// against the vendored htmx.min.js, not assumed):
//
//  1. htmx ALREADY re-focuses a same-id replacement by itself — its swap
//     closure saves document.activeElement before the swap and afterwards,
//     if that element left the document (`se()`/bodyContains) and carries
//     an id, does getElementById(id).focus(). So the "more remain" branch
//     below is defence-in-depth, not the load-bearing fix; the case htmx
//     genuinely cannot handle is EXHAUSTED — no replacement button exists
//     at all — where focus goes to the last tile the response just
//     appended, mirroring exit()'s own "first real tile" fallback rather
//     than leaving focus on a detached node.
//  2. htmx fires htmx:afterSwap once per INSERTED ELEMENT (`oe(n.elts, …)`
//     in the minified source; the outerHTML handler `Ie()` pushes every
//     inserted element node into that list), so one "load more" click
//     dispatches it up to AllTabPageSize + 1 = 201 times, all carrying the
//     same detail.target. Re-running the exhausted branch's
//     querySelectorAll over a fully-loaded All grid 201 times is a real,
//     avoidable hitch on the Raspberry Pi kiosk this card exists to speed
//     up, so the request's own xhr is used as a once-per-swap token. Every
//     dispatch happens after ALL nodes are inserted and after `Ie()` has
//     removed the old button, so acting on the first one is correct.
(function () {
  var lastSwap = null; // the xhr of the swap already handled
  document.addEventListener('htmx:afterSwap', function (evt) {
    var d = evt.detail;
    var oldTarget = d && d.target;
    if (!oldTarget || oldTarget.id !== 'buttons-all-more') return;
    if (d.xhr && d.xhr === lastSwap) return;
    lastSwap = d.xhr || null;
    var next = document.getElementById('buttons-all-more');
    if (next) { next.focus(); return; }
    var grid = document.getElementById('buttons-grid-all');
    var tiles = grid ? grid.querySelectorAll('.btn-tile[data-code]') : [];
    var last = tiles[tiles.length - 1];
    if (last) last.focus();
  });
})();

// ut-docs#5411: a quantity edit that needs a manager's PIN leaves the typed
// number in the qty box while the basket still holds the old one. The server
// sends HX-Trigger-After-Settle: ut-basket-resync with the prompt (ut-docs#5417); re-render the live basket
// so the box shows the real quantity until the approver confirms.
document.addEventListener('ut-basket-resync', function(){
  // ut-docs#5417: the resync replaces #basket, and the prompt's hint lives in
  // it (#shrinkage-hint). Carry the same hint nodes across (not a copy, so the
  // dialog's own reference to them stays valid for Cancel/Escape), but only
  // while the dialog is still open: an approval that already cleared the slot
  // must not get a stale hint back.
  var old = document.getElementById('shrinkage-hint');
  var kept = old ? Array.prototype.slice.call(old.childNodes) : [];
  // ut-docs#5458: deferred, as after a timeout. This event fires while the
  // triggering request still holds #basket's htmx request lock; a resync
  // queued behind it resolves its promise before the swap, so the carry-over
  // would run too early and the swap would then wipe the hint.
  setTimeout(function(){
    var p = window.utBasketResync();
    if (!kept.length || !p || typeof p.then !== 'function') return;
    p.then(function(){
      var slot = document.getElementById('shrinkage-hint');
      var dlg = document.getElementById('elevation-modal');
      if (!slot || slot.childNodes.length || !dlg || !dlg.open) return;
      kept.forEach(function(n){ slot.appendChild(n); });
    });
  }, 0);
});

// ut-docs#3241: phone item tiles show how many of that item are in the sale.
// The counts are computed server-side (pos.Basket.ItemCountsByItem) and ride
// every #basket render as data-item-counts; this only COPIES them onto the
// tiles -- it never adds or subtracts on tap. afterSettle (not afterSwap): the
// settle step restores attributes on an id-matched outerHTML swap. Covers
// basket swaps and grid re-renders alike; coalesced because afterSettle fires
// once per inserted element. The badge is display:none above the phone tier.
(function utTileBasketBadges(){
  var queued = false;
  function apply(){
    var b = document.getElementById('basket');
    if (!b) return;
    var counts = {};
    try { counts = JSON.parse(b.dataset.itemCounts || '{}') || {}; } catch (e) { counts = {}; }
    var fmt = b.dataset.inBasketLabel || '%d';
    var tiles = document.querySelectorAll('.pos-container .tile-cell > .btn-tile[data-item-id]:not([data-testid="designer-tile"])');
    for (var i = 0; i < tiles.length; i++) {
      var tile = tiles[i];
      var n = counts[tile.dataset.itemId] || 0;
      var badge = tile.querySelector(':scope > .tile-qty-badge');
      var sr = tile.querySelector(':scope > .tile-qty-sr');
      if (n > 0) {
        if (!badge) {
          badge = document.createElement('span');
          badge.className = 'tile-qty-badge';
          badge.setAttribute('aria-hidden', 'true');
          tile.appendChild(badge);
        }
        if (!sr) {
          sr = document.createElement('span');
          sr.className = 'tile-qty-sr visually-hidden';
        }
        // Keep the screen-reader text the LAST child ("Latte, 2.50, 2 in basket").
        if (tile.lastElementChild !== sr) tile.appendChild(sr);
        var shown = n > 99 ? '99+' : String(n);
        if (badge.textContent !== shown) badge.textContent = shown;
        var text = fmt.replace('%d', String(n));
        if (sr.textContent !== text) sr.textContent = text;
      } else {
        if (badge) badge.remove();
        if (sr) sr.remove();
      }
    }
  }
  function schedule(){
    if (queued) return;
    queued = true;
    setTimeout(function(){ queued = false; apply(); }, 0);
  }
  window.UT = window.UT || {};
  window.UT.applyTileBadges = schedule;
  document.addEventListener('htmx:afterSettle', schedule);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', schedule);
  else schedule();
})();

// ut-docs#5458: re-render the live basket from the till's own state. source is
// #basket so the xhr sits in the slot hx-sync="#basket:replace" aborts: a newer
// tap always wins over this refresh. utBasketGen / utResyncGen are the belt for
// a mutation that is not hx-synced (htmx:beforeRequest bumps the generation,
// htmx:beforeSwap drops a resync that started before it).
var utBasketGen = 0, utResyncGen = -1;
function utIsResync(d) {
  return !!(d && d.requestConfig && d.requestConfig.headers && d.requestConfig.headers['X-UT-Resync']);
}
// ut-docs#5961/#7398: an element marked data-own-error shows its own failure
// notice, so the global banner stays quiet. A form[data-own-error] also owns
// any request to its own hx-post path sent from elsewhere on the page: the
// manager-PIN dialog re-posts the approved action from its own form.
function utOwnsError(d) {
  if (!d) return false;
  if (d.elt && d.elt.closest && d.elt.closest('[data-own-error]')) return true;
  var path = String((d.requestConfig && d.requestConfig.path) ||
    (d.pathInfo && (d.pathInfo.finalRequestPath || d.pathInfo.requestPath)) || '').split('?')[0];
  if (!path) return false;
  var forms = document.querySelectorAll('form[data-own-error][hx-post]');
  for (var i = 0; i < forms.length; i++) {
    if (forms[i].getAttribute('hx-post') === path) return true;
  }
  return false;
}
// Returns htmx.ajax's promise (null when there is no #basket), so a caller can
// act once the fresh basket has settled (ut-docs#5417's hint carry-over).
window.utBasketResync = function (opts) {
  var b = document.getElementById('basket');
  if (!b || !window.htmx) return null;
  utResyncGen = utBasketGen;
  var headers = { 'X-UT-Resync': '1' };
  // ut-docs#6925: a client that lost a tender's response asks the till to
  // re-show the sale's receipt if the sale went through.
  if (opts && opts.tenderLost) headers['X-UT-Tender-Lost'] = '1';
  // ut-docs#8076: the id the lost tender was sent with, so the till answers
  // for that exact request (ADR-0277).
  if (opts && opts.tenderReq) headers['X-UT-Tender-Request'] = opts.tenderReq;
  return window.htmx.ajax('GET', '/ui/basket', { source: b, target: b, swap: 'outerHTML', headers: headers });
};
document.addEventListener('htmx:beforeRequest', function (ev) {
  var d = ev.detail;
  if (!d || utIsResync(d)) return;
  if (d.target && d.target.id === 'basket') utBasketGen++;
});
document.addEventListener('htmx:beforeSwap', function (ev) {
  var d = ev.detail;
  if (utIsResync(d) && utResyncGen !== utBasketGen) d.shouldSwap = false;
  // ut-docs#8076: a lost-tender re-read is only swapped in when the till
  // answered it (it sets X-UT-Tender-Outcome); a login or proxy page that also
  // says 200 must not replace the basket. The gate keeps asking, then says unknown.
  var h = d && d.requestConfig && d.requestConfig.headers;
  if (utIsResync(d) && h && h['X-UT-Tender-Lost'] === '1') {
    var x = d.xhr, o = x && x.getResponseHeader ? x.getResponseHeader('X-UT-Tender-Outcome') : '';
    if (!o) d.shouldSwap = false;
  }
});

// ut-docs#6909: while a tender request is pending on this till (an htmx xhr to
// /api/pos/tender, or the split modal's raw fetch), no other #basket request
// may start. hx-sync="#basket:replace" would abort the tender's xhr (the sale
// lands but the receipt never swaps in); a scan would add a line the sale's
// final Reset wipes. htmx fires htmx:confirm BEFORE its hx-sync step, so
// cancelling here means the request never reaches the sync slot. The code
// stays in the scan field; a non-modal notice in #basket says why. Status,
// lock, exit and the tap remote cancel/progress are not basket requests.
// Registered on body before till-confirm.js's document listener, so it wins.
(function () {
  var xhr = null;         // the pending tender's xhr
  // ut-docs#8076 (ADR-0277): cur = the tender being sent; chk = the check of a
  // tender whose answer was lost; verdict mirrors body[data-ut-tender-check].
  var cur = null, chk = null, timer = 0, watch = 0;
  // ut-docs#8740: GIVE_UP_MS is how long the till may say nothing. While it
  // answers "pending" the payment still runs (the customer is on the card
  // machine), so the check goes on, up to PENDING_MAX_MS after the loss: the
  // 300 s a card plugin may wait at most, plus time to save the sale.
  var RECHECK_MS = 1500, READ_TIMEOUT_MS = 8000, GIVE_UP_MS = 60000, PENDING_MAX_MS = 330000;
  // Test override, read at use time (like __utPromptTimeoutMs).
  function cfg() {
    var o = window.__utTenderCheckMs || {};
    function pick(v, d) { return (typeof v === 'number' && isFinite(v) && v > 0) ? v : d; }
    return { recheck: pick(o.recheck, RECHECK_MS), read: pick(o.read, READ_TIMEOUT_MS), giveUp: pick(o.giveUp, GIVE_UP_MS),
             pending: pick(o.pending, PENDING_MAX_MS) };
  }
  var OUTCOMES = { recovered: 1, none: 1, unknown: 1, pending: 1 };
  function report(state) {
    if (state) document.body.dataset.utTenderCheck = state;
    else delete document.body.dataset.utTenderCheck;
    document.body.dispatchEvent(new CustomEvent('ut:tender-check', { detail: { state: state } }));
  }
  // 32 lowercase hex chars; crypto.randomUUID is undefined on a plain-http LAN till.
  function mintId() {
    var a = new Uint8Array(16), c = window.crypto || window.msCrypto, h = '';
    if (c && c.getRandomValues) c.getRandomValues(a);
    else for (var k = 0; k < 16; k++) a[k] = Math.floor(Math.random() * 256);
    for (var i = 0; i < 16; i++) h += (a[i] < 16 ? '0' : '') + a[i].toString(16);
    return h;
  }
  function linesNow() {
    var b = document.getElementById('basket');
    return (b && +b.dataset.linesCount) || 0;
  }
  // T1: a tender starts (the htmx POST, or the split modal's fetch).
  function begin() {
    cur = { id: mintId(), lines: linesNow() };
    if (document.body.dataset.utTenderCheck && !chk) report(''); // a final verdict ends here
    document.body.dispatchEvent(new CustomEvent('ut:tender-begin')); // ut-docs#9002
    return cur.id;
  }
  window.utTenderBegin = begin;
  // The split modal's fetch got its answer: this tender is no longer "being sent".
  window.utTenderAnswered = function () { cur = null; };
  function isTenderPath(p) { return String(p || '').split('?')[0] === '/api/pos/tender'; }
  function pendingReal() { return !!xhr || document.body.dataset.utTender === '1'; }
  function pending() { return pendingReal() || chk !== null; }
  window.utTenderPending = pending; // the scan code keep-checks read the gate's own state
  // held: a basket request was refused during this tender/check. Each re-read
  // swaps #basket (and the notice inside it), so paint() puts the reason back
  // until the gate releases (ut-docs#8076, UX S1).
  var held = false;
  function notice(show) {
    if (show) held = true;
    var n = document.getElementById('tender-busy-notice');
    if (n) n.hidden = !(show || (held && pending()));
  }
  function paint() {
    var b = document.getElementById('basket');
    if (!b) return;
    if (pending()) b.setAttribute('aria-busy', 'true'); else b.removeAttribute('aria-busy');
    var n = document.getElementById('tender-busy-notice');
    if (n && held && pending()) n.hidden = false;
  }
  function release() {
    if (!pending()) { held = false; notice(false); }
    paint();
  }
  window.utTenderGateRelease = release;
  function isBasketRequest(d) {
    var path = String(d.path || '').split('?')[0];
    // Only the tap remote cancel/progress pass; /pay/tap/check (Check/Cancel
    // buttons, hx-sync #basket:replace) would abort the running tender xhr.
    if (path.indexOf('/pay/tap/remote/') === 0 || path === '/ui/pay/tap/remote') return false;
    if (d.target && d.target.id === 'basket') return true;
    var carrier = d.elt && d.elt.closest ? d.elt.closest('[hx-sync]') : null;
    var v = carrier ? carrier.getAttribute('hx-sync') : '';
    return !!v && v.indexOf('#basket') !== -1;
  }
  function isResync(d) {
    return !!(d.etc && d.etc.headers && d.etc.headers['X-UT-Resync']);
  }
  // T3: the tender's response may never arrive; ask the till what became of it.
  function lost() {
    xhr = null;
    var c = cur; cur = null;
    chk = { id: c ? c.id : '', lines: c ? c.lines : 0, lostAt: Date.now(), heardAt: Date.now(), reading: false };
    report('checking');
    paint();
    setTimeout(read, 0);
  }
  window.utTenderLost = lost;
  function schedule() {
    if (!chk || timer) return;
    timer = setTimeout(function () { timer = 0; read(); }, cfg().recheck);
  }
  function finish(state) {
    chk = null;
    clearTimeout(timer); timer = 0;
    clearTimeout(watch); watch = 0;
    report(state);
    release();
  }
  function read() {
    if (!chk || chk.reading) return;
    var c = cfg();
    // The deadline is checked only before a read is sent, so no late receipt
    // swap can contradict an "unknown" already shown.
    var now = Date.now();
    if (now - chk.heardAt >= c.giveUp || now - chk.lostAt >= c.pending) { finish('unknown'); return; }
    var mine = chk;
    mine.reading = true;
    var p = window.utBasketResync({ tenderLost: true, tenderReq: mine.id });
    if (!p) { mine.reading = false; schedule(); return; }
    // Backstop: a read that neither answers nor fires an error event.
    clearTimeout(watch);
    watch = setTimeout(function () {
      if (chk === mine && mine.reading) { mine.reading = false; schedule(); }
    }, c.read + 2000);
  }
  function reqIdOf(d) {
    var h = d.requestConfig && d.requestConfig.headers;
    return (h && h['X-UT-Tender-Request']) || '';
  }
  // R0-R4. judge runs one tick after afterRequest so the swap has landed.
  function judge(mine, outcome, skipped) {
    if (chk !== mine) return;
    if (outcome === 'pending') mine.heardAt = Date.now();
    if (!outcome || skipped || outcome === 'pending') { mine.reading = false; schedule(); return; }
    var b = document.getElementById('basket');
    var receipt = !!(b && b.classList.contains('receipt-view'));
    if (outcome === 'recovered') { finish(receipt ? 'recovered' : 'unknown'); return; }
    if (outcome === 'none' && b && !receipt && mine.lines > 0 && linesNow() === mine.lines) { finish('not-through'); return; }
    finish('unknown'); // 'unknown', and a 'none' the screen cannot confirm
  }
  function resyncDone(ev, d) {
    var mine = chk;
    if (!mine || !mine.reading || reqIdOf(d) !== mine.id) return; // not our read
    if (ev.type !== 'htmx:afterRequest') { mine.reading = false; schedule(); return; }
    var x = d.xhr, outcome = null;
    if (x && !d.error && x.status === 200 && x.getResponseHeader) {
      var o = x.getResponseHeader('X-UT-Tender-Outcome');
      if (OUTCOMES[o] === 1) outcome = o;
    }
    var skipped = utResyncGen !== utBasketGen; // the guard dropped the swap (finding 6)
    clearTimeout(watch); watch = 0;
    // reading stays true until judged, so no other read starts meanwhile.
    setTimeout(function () { mine.reading = false; judge(mine, outcome, skipped); }, 0);
  }
  document.body.addEventListener('htmx:confirm', function (ev) {
    var d = ev.detail || {};
    if (!pending()) return;
    if (isResync(d) && !pendingReal()) return; // the post-abort re-read itself
    // A second tender while the first is being checked could charge twice.
    var tenderWhileChecking = chk && isTenderPath(d.path);
    if (!tenderWhileChecking && !isBasketRequest(d)) return;
    ev.preventDefault(); // never call issueRequest: htmx stops before hx-sync
    if (!tenderWhileChecking) notice(true); // while checking, the check line speaks
    paint();
  });
  // T1 for the htmx tender: mint the id and send it.
  document.body.addEventListener('htmx:configRequest', function (ev) {
    var d = ev.detail || {};
    if (isTenderPath(d.path)) {
      if (d.headers) d.headers['X-UT-Tender-Request'] = begin();
      return;
    }
    // Each re-read is bounded, so a hung one cannot stall the check.
    if (d.headers && d.headers['X-UT-Tender-Lost'] === '1' && !(d.timeout > 0)) d.timeout = cfg().read;
  });
  document.body.addEventListener('htmx:beforeRequest', function (ev) {
    var d = ev.detail || {};
    if (!isTenderPath(d.pathInfo && d.pathInfo.requestPath)) return;
    if (!xhr) xhr = d.xhr;
    paint();
  });
  function done(ev) {
    var d = ev.detail || {};
    if (xhr && d.xhr === xhr) {
      // htmx 1.9.12 fires afterRequest first on abort/error/timeout, with
      // detail.error set (never detail.failed) and the xhr at status 0.
      var aborted = ev.type !== 'htmx:afterRequest' || !!d.error || (d.xhr && d.xhr.status === 0);
      // ut-docs#8740: the browser resent the POST after a drop; this is the
      // till's refusal of the copy, not the answer to the payment.
      var copy = !aborted && d.xhr.getResponseHeader('X-UT-Tender-Resent') === '1';
      if (aborted || copy) { lost(); return; }
      xhr = null;
      cur = null;
      release();
      return;
    }
    if (utIsResync(d)) resyncDone(ev, d);
  }
  ['htmx:afterRequest', 'htmx:sendAbort', 'htmx:sendError', 'htmx:timeout'].forEach(function (n) {
    document.body.addEventListener(n, done);
  });
  document.body.addEventListener('htmx:afterSettle', paint);
  // ut-docs#6925: a lost tender whose sale went through swaps the receipt into
  // #basket; the Pay overlay (and its network-error alert) must not stay over
  // it. Same close the split-tender path does on a recovered receipt.
  document.body.addEventListener('htmx:afterSettle', function () {
    if (!document.querySelector('#basket.receipt-view [data-testid="receipt-recovered-notice"]')) return;
    var ov = document.getElementById('payment-overlay');
    if (ov && ov.open) ov.close();
  });
  // The server refused a second tender (another tab / the picker form).
  document.body.addEventListener('tender-in-flight', function () { notice(true); });
})();

// ut-docs#5458: a tapped tile whose request is still pending shows a busy
// outline (CSS keys on aria-busy) after 300 ms, so a fast tap never flashes.
// The delay lives here, not in CSS: fx-light / reduced motion zero transition
// delays. The tile stays enabled: a second tap aborts the first (hx-sync).
(function () {
  function idle(ev) {
    var el = ev.detail && ev.detail.elt;
    if (!el || !el.removeAttribute || !el.matches || !el.matches('.btn-tile')) return;
    if (el.__utBusyT) { clearTimeout(el.__utBusyT); el.__utBusyT = 0; }
    el.removeAttribute('aria-busy');
  }
  document.body.addEventListener('htmx:beforeRequest', function (ev) {
    var el = ev.detail && ev.detail.elt;
    if (!el || !el.matches || !el.matches('.btn-tile')) return;
    if (el.__utBusyT) clearTimeout(el.__utBusyT);
    el.__utBusyT = setTimeout(function () {
      el.__utBusyT = 0;
      if (el.isConnected && el.classList.contains('htmx-request')) el.setAttribute('aria-busy', 'true');
    }, 300);
  });
  ['htmx:afterRequest', 'htmx:sendAbort', 'htmx:timeout', 'htmx:sendError'].forEach(function (n) {
    document.body.addEventListener(n, idle);
  });
})();

// Dismiss control — delegated so it survives every #basket outerHTML swap.
document.addEventListener('click', function(e){
  var btn = e.target.closest ? e.target.closest('.notice-dismiss') : null;
  if (!btn) return;
  var notice = btn.closest('.pos-notice');
  if (!notice) return;
  if (notice.id === 'pos-alert' || notice.hasAttribute('data-reusable')) { notice.hidden = true; delete notice.dataset.sticky; return; } // reusable slot
  notice.classList.add('hide');
  setTimeout(function(){ if (notice.parentNode) notice.parentNode.removeChild(notice); }, 250);
});

// Arrow-key tab switching (WAI-ARIA tabs, ut-docs#2703 review) for a
// server-rendered tablist that opts in with data-arrow-tabs -- the sale
// screen's Open orders popup, whose body htmx re-fetches, so the handler is
// delegated rather than bound to elements a swap replaces. Left/Right move
// to the previous/next tab (mirrored in RTL, like the Alpine tablists'
// focusTab), Home/End to the first/last, wrapping; the tab is selected on
// focus (click -> its hx-get), matching automatic activation.
document.addEventListener('keydown', function(e){
  var tab = e.target.closest ? e.target.closest('[data-arrow-tabs] [role=tab]') : null;
  if (!tab) return;
  var list = tab.closest('[data-arrow-tabs]');
  var tabs = Array.prototype.slice.call(list.querySelectorAll('[role=tab]'));
  var i = tabs.indexOf(tab), n = tabs.length, next;
  var rtl = getComputedStyle(list).direction === 'rtl';
  if (e.key === 'ArrowRight') next = (i + (rtl ? -1 : 1) + n) % n;
  else if (e.key === 'ArrowLeft') next = (i + (rtl ? 1 : -1) + n) % n;
  else if (e.key === 'Home') next = 0;
  else if (e.key === 'End') next = n - 1;
  else return;
  e.preventDefault();
  if (next === i) return;
  tabs[next].focus();
  tabs[next].click();
});

// Copy-to-clipboard buttons (ut-docs#2720: Settings → Diagnostic mode's
// "Copy folder path" / "Copy diagnostics"). Delegated so it survives the
// card's htmx outerHTML swaps. navigator.clipboard needs a secure context
// (127.0.0.1 is one; a till opened over the LAN by IP is not), so fall back
// to a hidden textarea + execCommand('copy'). The button briefly shows its
// data-copied-label (already localized by the template) as confirmation.
document.addEventListener('click', function(e){
  var btn = e.target.closest ? e.target.closest('[data-copy-target]') : null;
  if (!btn) return;
  var src = document.querySelector(btn.getAttribute('data-copy-target'));
  if (!src) return;
  var text = src.textContent || '';
  function done(){
    var label = btn.getAttribute('data-copied-label');
    if (!label) return;
    var orig = btn.textContent;
    btn.textContent = label;
    setTimeout(function(){ btn.textContent = orig; }, 1500);
  }
  function fallback(){
    var ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    try { if (document.execCommand('copy')) done(); } catch (_) {}
    document.body.removeChild(ta);
  }
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(text).then(done, fallback);
  } else {
    fallback();
  }
});

// Shrinkage reason sheet (void/comp/waste, ut-docs#1465, G41) — delegated
// so it survives every #basket outerHTML swap, same reasoning as the
// notice-dismiss handler just above. The sheet is a real <dialog>
// (web/ui/partials/basket.html's own comment on why: a top-layer dialog
// can't be clipped by .basket-scroll's overflow:auto the way an
// absolutely-positioned popover anchored to the row could). .show(), not
// .showModal() — same reasoning as elevation_prompt.html's own dialog
// (showModal() would make the rest of the page, including the on-screen
// keyboard, inert). The toggle opens/closes the dialog client-side only;
// the three reason buttons inside it are plain htmx POSTs.
document.addEventListener('click', function(e){
  var toggle = e.target.closest ? e.target.closest('.shrinkage-remove-toggle') : null;
  if (toggle) {
    var sheet = toggle.nextElementSibling;
    if (!sheet || !sheet.classList.contains('shrinkage-sheet')) return;
    var opening = !sheet.open;
    // Only one sheet open at a time — closing every other one first means
    // a second tap never leaves two dialogs open over two different lines.
    document.querySelectorAll('.shrinkage-sheet').forEach(function(s){ if (s.open) s.close(); });
    document.querySelectorAll('.shrinkage-remove-toggle').forEach(function(b){ b.setAttribute('aria-expanded', 'false'); });
    if (opening) { sheet.show(); toggle.setAttribute('aria-expanded', 'true'); }
    return;
  }
  var cancel = e.target.closest ? e.target.closest('.shrinkage-sheet-cancel') : null;
  if (cancel) {
    var openSheet = cancel.closest('.shrinkage-sheet');
    if (openSheet) openSheet.close();
    return;
  }
  // Tap-elsewhere dismisses without removing (card's own UX requirement) —
  // any click that lands outside every open sheet/toggle closes them all.
  // A non-modal .show() dialog has no backdrop of its own to catch this,
  // so it's handled the same way as everything else here: delegation.
  if (!e.target.closest || !e.target.closest('.shrinkage-remove')) {
    document.querySelectorAll('.shrinkage-sheet').forEach(function(s){ if (s.open) s.close(); });
    document.querySelectorAll('.shrinkage-remove-toggle[aria-expanded="true"]').forEach(function(b){ b.setAttribute('aria-expanded', 'false'); });
  }
});

// Age-restricted ID-check sheet (ut-docs#3340) — the same delegated,
// non-modal <dialog> idiom as the shrinkage sheet just above (basket.html's
// own comment): the per-line .age-check-toggle badge opens its sibling
// .age-check-sheet with .show() (never .showModal(): the status bar and the
// on-screen keyboard must stay reachable), one sheet at a time; Cancel or a
// tap outside closes it. The Accept/Refuse buttons inside are plain htmx
// POSTs that swap the whole basket. A sheet the server wants open (the
// tender gate, or a just-refused line) opens itself from its own script.
document.addEventListener('click', function(e){
  var closeAll = function(){
    document.querySelectorAll('.age-check-sheet').forEach(function(s){ if (s.open) s.close(); });
    document.querySelectorAll('.age-check-toggle[aria-expanded="true"]').forEach(function(b){ b.setAttribute('aria-expanded', 'false'); });
  };
  var toggle = e.target.closest ? e.target.closest('.age-check-toggle') : null;
  if (toggle) {
    var sheet = toggle.nextElementSibling;
    if (!sheet || !sheet.classList.contains('age-check-sheet')) return;
    var opening = !sheet.open;
    closeAll();
    if (opening) { sheet.show(); toggle.setAttribute('aria-expanded', 'true'); }
    return;
  }
  var cancel = e.target.closest ? e.target.closest('.age-check-sheet-cancel') : null;
  if (cancel) {
    closeAll();
    return;
  }
  if (!e.target.closest || !e.target.closest('.age-check')) {
    closeAll();
  }
});

// Request failures surface in the client-side slot (#pos-alert) — a server
// error response or an unreachable server would otherwise fail silently
// (there was no htmx error handler at all before ut-docs#213). Strings come
// from data-* attributes so this file stays locale-free.
(function(){
  function showAlert(kind){
    var alertBox = document.getElementById('pos-alert');
    if (!alertBox) return;
    // ut-docs#5298: the "may not have completed" text is sticky -- a later
    // generic network alert (status polls on an offline till) must not
    // replace it; a server error or explicit new message still does.
    if (kind === 'network' && alertBox.dataset.sticky === '1' && !alertBox.hidden) return;
    var msg;
    if (kind === 'outcome' || kind === 'timeout') {
      // ut-docs#5463: 'timeout' = the till answered too slowly (not a dropped link).
      msg = kind === 'timeout'
        ? (alertBox.dataset.msgOutcomeTimeout || alertBox.dataset.msgOutcomeUnknown)
        : alertBox.dataset.msgOutcomeUnknown;
      alertBox.dataset.sticky = '1';
    }
    else {
      delete alertBox.dataset.sticky;
      msg = kind === 'network' ? alertBox.dataset.msgNetwork : alertBox.dataset.msgServer;
    }
    // Unhide BEFORE writing the text: a role=alert region that changes
    // while display:none doesn't reliably announce to screen readers.
    alertBox.hidden = false;
    alertBox.querySelector('.notice-text').textContent = msg || '';
    // #pos-alert sits at the top of the document: on a scrolled page the
    // outcome message would be off-screen (ut-docs#5298). No smooth scroll.
    if (kind === 'outcome' || kind === 'timeout') {
      try { alertBox.scrollIntoView({ block: 'nearest' }); } catch (e) { /* best effort */ }
    }
  }
  // ut-docs#6962: #payment-overlay covers the whole viewport at <= 900px, so a
  // tender failure shown in #pos-alert or the basket toast is hidden under it.
  // #payment-notice sits inside the overlay; the text is always our own
  // server's translated string and goes in via textContent only.
  function paymentOverlayOpen() {
    var ov = document.getElementById('payment-overlay');
    return !!(ov && ov.open);
  }
  function inPaymentOverlay(el) {
    return !!(el && el.closest && el.closest('#payment-overlay'));
  }
  function isTenderPath(p) {
    return String(p || '').indexOf('/api/pos/tender') === 0;
  }
  function showPaymentNotice(text) {
    var n = document.getElementById('payment-notice');
    if (!n || !text || !paymentOverlayOpen()) return false;
    // Unhide BEFORE writing the text (live region), no focus() call.
    n.hidden = false;
    var t = n.querySelector('.notice-text');
    if (t) t.textContent = text;
    try { n.scrollIntoView({ block: 'nearest' }); } catch (e) { /* best effort */ }
    return true;
  }
  function clearPaymentNotice() {
    var n = document.getElementById('payment-notice');
    if (!n) return;
    n.hidden = true;
    var t = n.querySelector('.notice-text');
    if (t) t.textContent = '';
  }
  // ut-docs#8076 (ADR-0277): the non-modal "checking with the till" line.
  // Two slots, one state: #payment-check inside the Pay window and
  // #tender-check-bar above the sale screen (the window is full-viewport on a
  // phone, so one slot cannot be seen from both). Text goes only into the
  // active slot, so there is one live region. Both are data-reusable.
  function checkSlot(id) { return document.getElementById(id); }
  function resetSlot(el) {
    if (!el) return;
    el.hidden = true;
    el.setAttribute('role', 'status');
    el.setAttribute('aria-live', 'polite');
    el.classList.remove('error');
    el.classList.add('info');
    var t = el.querySelector('.notice-text');
    if (t) t.textContent = '';
  }
  function renderCheck() {
    var inOv = checkSlot('payment-check'), bar = checkSlot('tender-check-bar');
    var st = document.body.dataset.utTenderCheck || '';
    var msgs = inOv && inOv.dataset;
    var text = !msgs ? '' : st === 'checking' ? msgs.msgChecking :
      st === 'not-through' ? msgs.msgNotThrough :
      st === 'unknown' ? msgs.msgUnknown : '';
    resetSlot(inOv); resetSlot(bar);
    if (!text) return;
    var slot = paymentOverlayOpen() ? inOv : bar;
    if (!slot) return;
    if (st === 'checking') clearPaymentNotice();
    if (st === 'unknown') { // the one verdict that must interrupt a screen reader
      slot.setAttribute('role', 'alert');
      slot.setAttribute('aria-live', 'assertive');
      slot.classList.remove('info');
      slot.classList.add('error');
    }
    slot.hidden = false; // unhide before writing (live region)
    var d = slot.querySelector('.notice-dismiss');
    if (d) d.hidden = st === 'checking';
    var t = slot.querySelector('.notice-text');
    if (t) t.textContent = text;
  }
  function endFinalVerdict(onlyNotThrough) {
    var st = document.body.dataset.utTenderCheck;
    if (st === 'not-through' || (st === 'unknown' && !onlyNotThrough)) {
      delete document.body.dataset.utTenderCheck;
      renderCheck();
    }
  }
  document.body.addEventListener('ut:tender-check', renderCheck);
  // The explicit sale boundary (New customer, /api/pos/reset) ends a final
  // verdict: it was about the sale just left. Not an empty basket: a committed
  // sale also shows one, and "unknown" is exactly right there.
  document.body.addEventListener('htmx:afterRequest', function (evt) {
    var d = evt.detail || {};
    var p = (d.pathInfo && d.pathInfo.requestPath) || (d.requestConfig && d.requestConfig.path) || '';
    if (p !== '/api/pos/reset') return;
    var x = d.xhr;
    if (!x || x.status < 200 || x.status >= 300) return;
    if (x.getResponseHeader('X-UT-Response') === 'elevation-prompt') return;
    endFinalVerdict();
  });
  document.addEventListener('click', function (ev) {
    var btn = ev.target && ev.target.closest ? ev.target.closest('.notice-dismiss') : null;
    var n = btn && btn.closest('#payment-check, #tender-check-bar');
    if (n) endFinalVerdict();
  });
  function watchOverlay() {
    var ov = document.getElementById('payment-overlay');
    if (!ov || !window.MutationObserver) return;
    var wasOpen = ov.open;
    new MutationObserver(function () {
      if (ov.open === wasOpen) return;
      wasOpen = ov.open;
      // Opening Pay again clears "not through" (the cashier is about to take
      // payment again); "unknown" stays, moves into the window, and ends on
      // the cashier's dismiss or the next tender. A running check just moves
      // into the window / back to the bar.
      if (ov.open) endFinalVerdict(true);
      renderCheck();
    }).observe(ov, { attributes: true, attributeFilter: ['open'] });
  }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', watchOverlay);
  else watchOverlay();
  document.body.addEventListener('htmx:beforeRequest', function (ev) {
    if (inPaymentOverlay(ev.detail && ev.detail.elt)) clearPaymentNotice();
  });
  // <dialog> close does not bubble: capture it on the document.
  document.addEventListener('close', function (ev) {
    if (ev.target && ev.target.id === 'payment-overlay') clearPaymentNotice();
  }, true);
  // 200 + error toast (journal unavailable, outcome unknown, stock/fiscal
  // gates) re-renders #basket under the overlay: mirror it into the notice.
  document.body.addEventListener('htmx:afterSwap', function (ev) {
    var d = ev.detail;
    if (!d || !d.target || d.target.id !== 'basket' || !paymentOverlayOpen()) return;
    // Only a tender: a scan or other basket swap while the overlay is open
    // keeps its own toast (review finding, ut-docs#6962). htmx 1.9's
    // afterSwap detail carries no triggering element, so the path decides.
    var sp = (d.pathInfo && (d.pathInfo.finalRequestPath || d.pathInfo.requestPath)) || '';
    if (!isTenderPath(sp)) return;
    var toast = document.getElementById('toast-message');
    if (!toast || !toast.classList.contains('error')) return;
    var tt = toast.querySelector('.notice-text');
    showPaymentNotice(tt && tt.textContent.trim());
  });

  // htmx never swaps a non-2xx response into its target by default — it
  // fires htmx:responseError instead and discards the body. That's fine
  // when the generic #pos-alert fallback below is the best available
  // answer, but several admin-page handlers that fail (print/labels,
  // print/test, invoice issue, backup now/restore, sync join/promote, …)
  // still render a real, translated `.muted` fragment straight into their
  // own hx-target — a SPECIFIC answer (which barcode conflicted, why the
  // sync join failed) the operator needs, not a generic "something failed"
  // banner. Even now that #pos-alert exists on every page (ut-docs#2183),
  // discarding that fragment and falling back to the generic banner would
  // still lose the actionable detail, so this still needs a force-swap
  // into the real hx-target rather than the fallback (ut-docs#916).
  //
  // NOT every non-2xx response is safe to force-swap, though (review finding
  // on the first version of this fix): a plain `http.Error(...)` body is
  // `text/plain` and htmx's fragment parser yields zero nodes for it against
  // an outerHTML/innerHTML target — swapping it in wipes the target instead
  // of showing anything (`#catalog-variants`, the 15s-polled `#orders-list`,
  // …). And forcing `isError = false` on one of those unconditionally also
  // defeats every page's own already-working `htmx:responseError` handler
  // (refund.html, catalog.html's item form) and flips `detail.successful` to
  // true in `hx-on::after-request` branches that key off it (settings.html's
  // save handlers reload the page as if a rejected save had succeeded).
  //
  // The discriminator: every handler ut-docs#916 actually targets sets
  // `Content-Type: text/html` before writing its fragment — `http.Error`
  // always answers `text/plain`. So only force the swap for a real,
  // non-empty HTML body; everything else (plaintext, JSON, empty) falls
  // through to htmx:responseError/showAlert exactly as before this fix.
  document.body.addEventListener('htmx:beforeSwap', function(ev){
    var d = ev.detail;
    if (!d || !d.xhr || d.xhr.status < 400) return;
    if (utIsResync(d)) return; // #5458: never swap an error body over the basket
    var path = (d.pathInfo && (d.pathInfo.finalRequestPath || d.pathInfo.requestPath)) || '';
    if (path.indexOf('/api/pos/') === 0) {
      // Sale-screen carve-out (ut-docs#213): only a 400 or 409 whose body is a
      // rendered basket fragment (e.g. modifier validation, or ut-docs#5417's
      // "line changed" refusal) swaps in place
      // of the generic alert — anything else on this path falls through to
      // the #pos-alert banner via htmx:responseError below.
      if ((d.xhr.status === 400 || d.xhr.status === 409) && typeof d.serverResponse === 'string' && d.serverResponse.indexOf('id="basket"') !== -1) {
        d.shouldSwap = true;
        d.isError = false;
      }
      return;
    }
    var contentType = (d.xhr.getResponseHeader && d.xhr.getResponseHeader('Content-Type')) || '';
    if (contentType.indexOf('text/html') === -1) return;
    if (typeof d.serverResponse !== 'string' || d.serverResponse.trim() === '') return;
    // ut-docs#2179: httpx.RenderError (page routes' last-resort error
    // renderer) has no htmx-fragment awareness — it always answers with a
    // full base-templated HTML document (own <head>, own nav), non-2xx,
    // Content-Type text/html, non-empty. That satisfies every check above
    // just like a real targeted `.muted` fragment does, but force-swapping
    // a whole document as innerHTML into a small panel target (#admin-panel/
    // #items-panel) doesn't render anything sane — exactly the "silent
    // no-op" this card reports, one layer deeper than a missing #pos-alert
    // element. A real fragment meant for a swap target is never a full
    // document, so this is a safe, cheap discriminator: fall through to
    // htmx:responseError/showAlert instead, same as a plain-text/empty body.
    if (/^\s*(<!doctype html|<html)/i.test(d.serverResponse)) return;
    d.shouldSwap = true;
    d.isError = false;
  });
  // ADR-0287 review R4: htmx requests (XMLHttpRequest, not fetch) get the
  // same 2 s question as raw fetch() calls (see the wrapper at the top).
  document.body.addEventListener('htmx:beforeRequest', function(ev){
    var d = ev.detail || {};
    var cfg = d.requestConfig || {};
    if (!d.xhr || !window.utIsChangingRequest || !window.utIsChangingRequest(cfg.verb, cfg.path)) return;
    d.xhr.__utSwitchTimer = setTimeout(window.utAskPluginSwitch, 2000);
  });
  document.body.addEventListener('htmx:afterRequest', function(ev){
    var x = ev.detail && ev.detail.xhr;
    if (x && x.__utSwitchTimer) { clearTimeout(x.__utSwitchTimer); x.__utSwitchTimer = null; }
  });
  document.body.addEventListener('htmx:responseError', function(ev){
    if (utIsResync(ev.detail)) return; // #5458: background re-sync fails quietly
    // ut-docs#5961: an element marked data-own-error shows its own inline
    // failure notice (plugin settings Test connection); no global banner too.
    if (utOwnsError(ev.detail)) return;
    // ut-docs#6919: a basket edit refused while a payment runs answers 409
    // with the tender-in-flight trigger, which shows the basket's own
    // "Payment in progress" notice; no generic server-error banner on top.
    var rx = ev.detail && ev.detail.xhr;
    // ADR-0287 review M2: the request waited for an urgent payment plugin
    // switch that was still running, so it did not run. Say so, plainly.
    // The till sends the cashier's text already translated (plain text), so
    // the page markup stays as it was.
    if (rx && rx.status === 503 && rx.getResponseHeader && rx.getResponseHeader('X-UT-Payment-Switch') === '1') {
      showAlert('server');
      var updBody = typeof rx.responseText === 'string' ? rx.responseText.trim() : '';
      var updBox = document.getElementById('pos-alert');
      var updText = updBox && updBox.querySelector('.notice-text');
      if (updText && updBody && updBody.length <= 300) updText.textContent = updBody;
      return;
    }
    if (rx && rx.status === 409 && rx.getResponseHeader &&
        (rx.getResponseHeader('HX-Trigger') || '').indexOf('tender-in-flight') !== -1) return;
    // ut-docs#6962: a tender refused from inside the payment overlay answers
    // in the overlay (no second #pos-alert banner).
    var d = ev.detail || {};
    var rpath = (d.pathInfo && (d.pathInfo.finalRequestPath || d.pathInfo.requestPath)) || '';
    var notice = document.getElementById('payment-notice');
    // A card-reader-needed refusal opens the reader picker, which withdraws the
    // generic #pos-alert itself (card-reader-picker.js); leave it on that path.
    var rtrig = (rx && rx.getResponseHeader && rx.getResponseHeader('HX-Trigger')) || '';
    if (notice && isTenderPath(rpath) && inPaymentOverlay(d.elt) && rx &&
        rtrig.indexOf('card-reader-needed') === -1) {
      var body = typeof rx.responseText === 'string' ? rx.responseText.trim() : '';
      var ctype = (rx.getResponseHeader && rx.getResponseHeader('Content-Type')) || '';
      var text = (rx.status === 402 && ctype.indexOf('text/plain') !== -1 && body && body.length <= 300)
        ? body : notice.dataset.msgServer;
      if (rx.status === 402) {
        // A decline settles the question an earlier "the card may have been
        // charged" notice left open: drop that stale basket notice so the two
        // do not contradict each other (card-terminal sandbox pass 2026-12-19).
        var staleToast = document.querySelector('#toast-message.error');
        if (staleToast && staleToast.parentNode) staleToast.parentNode.removeChild(staleToast);
      }
      if (showPaymentNotice(text)) return;
    }
    showAlert('server');
  });
  // A prompt's form (elevation_prompt.html / confirm_prompt.html carry
  // data-after-request="elevation-done") failing at network level means the
  // confirmed action may or may not have run (ut-docs#5298).
  // ut-docs#5335 / #5404: a prompt's own request (htmx form or
  // utPostWithElevation leg) and, since #5404, every ordinary user-initiated
  // htmx request (see utIsTimedRequest) is abandoned after this long with no
  // response and handled like a network failure (#5298: outcome unknown, no
  // replay). Per request only -- htmx.config.timeout stays 0.
  // Listed paths (UT_UNBOUNDED_PATHS) are exempt on every leg, prompts
  // included (ut-docs#5454): the server owns their deadline.
  var UT_REQUEST_TIMEOUT_MS = 30000;
  // Test-only override: e2e sets window.__utPromptTimeoutMs via
  // page.addInitScript so specs don't wait 30 s. Read at request time.
  window.utRequestTimeoutMs = function () {
    var o = window.__utPromptTimeoutMs;
    return (typeof o === 'number' && isFinite(o) && o > 0) ? o : UT_REQUEST_TIMEOUT_MS;
  };
  window.utPromptTimeoutMs = window.utRequestTimeoutMs; // #5335 name, kept
  function utIsPromptElt(el) {
    return !!(el && el.closest && el.closest('[data-after-request~="elevation-done"]'));
  }
  // ut-docs#5404: user events whose request gets the timeout. Custom events
  // (`x-changed from:body`, `revealed`) are background refreshes: unbounded.
  var UT_USER_EVENTS = { click: 1, dblclick: 1, submit: 1, change: 1, input: 1, keyup: 1, keydown: 1, search: 1 };
  // Legitimately long or restarting endpoints: never timed. Tender, refund
  // and kiosk checkout wait on a card terminal / fiscal device (the server
  // bounds them: paymentGateTimeout is a 30 s floor and a plugin's timeout
  // can be longer, wasm_runtime.go); a join backs up and replaces this till's data
  // behind a 60 s LAN client. A client abort there would show "may not have
  // been done" while the sale or join is still completing.
  // Keep paired with `unboundedRoutes` in internal/pages/unbounded_routes_test.go
  // (TestUnboundedRoutesMatchAppJS reads this list): a new long-running POST
  // route goes in both. A tap check or resolve asks the payment broker (status, cancel,
  // status, then the native release) before it settles (ut-docs#7029).
  var UT_UNBOUNDED_PATHS = ['/api/backup/', '/api/import', '/api/catalog/export-save',
                            '/api/update/apply', '/api/setup/update-apply',
                            '/api/pos/tender', '/api/refund', '/api/self-order/checkout',
                            // ut-docs#9002: cash movements wait behind a day closing
                            '/api/shifts/open', '/api/shifts/close', '/api/shifts/adjustment', '/api/shifts/pfandrueckgabe',
                            '/api/sync/join', '/api/setup/join',
                            '/api/pay/legs/resolve', '/api/pay/legs/check',
                            '/api/fiscal/device/export',
                            '/manager/pay/tap/resolve',
                            '/pay/tap/check',
                            '/api/pay/attempts/attention/resolve'];
  function utPathOf(p) {
    try { return new URL(p || '', window.location.href).pathname; } catch (e) { return String(p || ''); }
  }
  function utIsUnboundedPath(p) {
    var path = utPathOf(p);
    if (/\/pairing-restart$/.test(path)) return true; // till restarts itself
    for (var i = 0; i < UT_UNBOUNDED_PATHS.length; i++) {
      if (path.indexOf(UT_UNBOUNDED_PATHS[i]) === 0) return true;
    }
    return false;
  }
  window.utIsUnboundedPath = utIsUnboundedPath; // #5454: utPostWithElevation (outside this IIFE)
  // True when this ordinary request should be bounded. Opt out a new
  // long-running action with data-ut-no-timeout on it or an ancestor.
  function utIsTimedRequest(d, el) {
    if (!el || !el.closest) return false;
    if (el.closest('[data-ut-no-timeout]')) return false;
    var te = d.triggeringEvent;
    if (!te || !UT_USER_EVENTS[te.type]) return false; // load/every/intersect/htmx.ajax/custom
    if (d.boosted) return false;                       // page navigation, not an action
    if (el.closest('[hx-encoding="multipart/form-data"],form[enctype="multipart/form-data"]')) return false;
    return true;
  }
  // htmx 1.9.12 reads detail.timeout back into xhr.timeout after this event.
  document.body.addEventListener('htmx:configRequest', function(ev){
    var d = ev.detail;
    if (!d) return;
    var el = d.elt || ev.target;
    if (d.timeout > 0) return; // hx-request / etc already set one
    if (utIsUnboundedPath(d.path)) return; // #5404/#5454: server owns the deadline, prompt forms too
    if (utIsPromptElt(el) || utIsTimedRequest(d, el)) d.timeout = window.utRequestTimeoutMs();
  });
  document.body.addEventListener('htmx:sendError', function(ev){
    if (utOwnsError(ev.detail)) return; // ut-docs#5961
    if (utIsResync(ev.detail)) return; // #5458: background re-sync fails quietly
    var sd = ev.detail || {};
    var spath = (sd.pathInfo && (sd.pathInfo.finalRequestPath || sd.pathInfo.requestPath)) || '';
    var abox = document.getElementById('pos-alert');
    if (isTenderPath(spath) && inPaymentOverlay(sd.elt) &&
        document.body.dataset.utTenderCheck === 'checking') return; // ut-docs#8076
    if (isTenderPath(spath) && inPaymentOverlay(sd.elt) && !utIsPromptElt(sd.elt) &&
        showPaymentNotice(abox && abox.dataset.msgNetwork)) return; // ut-docs#6962
    showAlert(utIsPromptElt(ev.detail && ev.detail.elt) ? 'outcome' : 'network');
  });
  // htmx fires afterRequest (elevation-done closes a prompt; fail chains run)
  // then this. Only requests we bounded can reach ontimeout. A GET is safe to
  // repeat (network text); anything else may have applied (sticky timeout text,
  // ut-docs#5463: the till was slow, the link was fine).
  document.body.addEventListener('htmx:timeout', function(ev){
    if (utIsResync(ev.detail)) return; // ut-docs#8076: a timed-out re-read is retried by the check
    if (utOwnsError(ev.detail)) return; // ut-docs#5961
    var d = ev.detail || {};
    var rc = d.requestConfig || {};
    var verb = String(rc.verb || '').toLowerCase();
    showAlert(utIsPromptElt(d.elt) || verb !== 'get' ? 'timeout' : 'network');
    // ut-docs#5458: the action may have applied; show the till's real basket.
    // Deferred so htmx's own request lock on #basket is released first.
    var rpath = utPathOf(rc.path || (d.pathInfo && d.pathInfo.requestPath));
    if (!utIsPromptElt(d.elt) && verb !== 'get' && rpath.indexOf('/api/pos/') === 0 &&
        document.getElementById('basket')) setTimeout(window.utBasketResync, 0);
  });
  // ut-docs#2227: /api/pos/scan retargets a parent-code scan onto
  // #modifier-modal (HX-Retarget/HX-Reswap) when the item has sellable
  // variants, and fires this event via HX-Trigger-After-Swap once the
  // picker markup has actually swapped in -- HX-Trigger alone would fire
  // before the swap, opening a still-empty <dialog>.
  // ut-docs#2097: .show(), never .showModal() -- a showModal() dialog makes
  // the status bar and Lock inert (CLAUDE.md "Offline-first"). app.css gives
  // #modifier-modal its fixed frame; base.html's #ut-scrim blocks the page
  // behind it and its data-ut-escape-close (index.html) keeps Escape.
  document.body.addEventListener('open-modifier-modal', function(){
    var m = document.getElementById('modifier-modal');
    // review finding, non-blocker 4: a wedge/HID scanner submits the scan
    // row programmatically regardless of focus, so a second parent-code
    // scan can fire while the picker from a first one is still open --
    // showModal() on an already-open <dialog> threw InvalidStateError;
    // .show() is a no-op there, the guard stays for clarity. The swapped-in
    // markup (the new item) still replaces the old one first.
    if (m && !m.open) m.show();
  });
  // ut-docs#3000: a modifier/variant product tile (buttons.html
  // product-tile / product-tile-result: sale grid, category popup, search
  // results) GETs its picker into #modifier-modal; open it only when that
  // swap really landed there (ut-docs#2525: a stale tile's answer is
  // retargeted onto #basket). This used to be an identical
  // hx-on::after-request on every such tile -- one delegated listener keeps
  // the grid markup small. Scoped to those tiles exactly (their own
  // hx-target), so the variant-scan retarget above and app.js's own
  // htmx.ajax picker path keep their own openers. It listens for the SWAP,
  // not the request: afterSwap fires on the target (#modifier-modal, always
  // in the document), whereas afterRequest fires on the issuing tile and
  // never reaches body when that tile was swapped out mid-request (a grid
  // refetch, a late search refresh) -- measured in
  // e2e/tests/tap-feedback-3000.spec.ts (review of #3000). The issuer is
  // htmx's requestConfig.elt.
  document.body.addEventListener('htmx:afterSwap', function (ev) {
    var d = ev.detail;
    if (!d || !d.target || d.target.id !== 'modifier-modal') return;
    if (d.xhr && d.xhr.status >= 400) return;
    var src = (d.requestConfig && d.requestConfig.elt) || d.elt;
    if (!src || !src.matches || !src.matches('.btn-tile[hx-target="#modifier-modal"]')) return;
    var m = document.getElementById('modifier-modal');
    if (m && !m.open) m.show();
  });
  // ut-docs#3073 (product owner + pilot café owner): the category_tabs
  // popup (#category-items-modal, buttons.html's openCategoryPopup) closes
  // by itself once the cashier has added an item from it, back to the sale
  // screen with the line in the basket. A tap on one of its tiles ARMS it;
  // the next item add that lands in #basket closes it. That covers both
  // shapes with one rule: a plain tile's own /api/pos/scan, and a modifier/
  // variant tile, whose tap only opens the picker (a #modifier-modal swap,
  // not #basket) -- the popup then closes when the picker's
  // /api/pos/scan-with-modifiers succeeds, and stays open (still armed) if
  // the picker is cancelled. So does the before_item order-type prompt's
  // replayed request (htmx.ajax, no issuing element -- why this is armed by
  // the tap, not matched on requestConfig.elt). Not closed: a refusal --
  // a 4xx, or /api/pos/scan's 200 that re-renders the basket with an error
  // notice (basket.html's .pos-notice.error), or the stale-tile answer
  // below -- so the cashier sees it and picks again. Any close disarms it. dialog.close() fires the `close`
  // event base.html's shared shrink hangs off (ADR-0122/0123), so the
  // zoom-out motion plays as for a Close tap.
  var catPopupArmed = false;
  document.addEventListener('click', function (ev) {
    var t = ev.target;
    if (t && t.closest && t.closest('#category-items-modal-body .btn-tile')) catPopupArmed = true;
  }, true);
  // `close` does not bubble -- capture sees it on the dialog.
  document.addEventListener('close', function (ev) {
    if (ev.target && ev.target.id === 'category-items-modal') catPopupArmed = false;
  }, true);
  document.body.addEventListener('htmx:afterSwap', function (ev) {
    var d = ev.detail;
    if (!catPopupArmed || !d || !d.target || d.target.id !== 'basket') return;
    if (d.xhr && d.xhr.status >= 400) return;
    var p = (d.pathInfo && (d.pathInfo.finalRequestPath || d.pathInfo.requestPath)) || '';
    if (p.indexOf('/api/pos/scan') !== 0) return;
    var basket = document.getElementById('basket');
    if (basket && basket.querySelector('.pos-notice.error')) return;
    // The #2525 stale-tile answer (the tile's item was deactivated/recoded
    // elsewhere): a 200 basket with an info notice that adds nothing, told
    // apart by the grid refetch it triggers (HX-Trigger: buttons-changed).
    var trig = (d.xhr && d.xhr.getResponseHeader && d.xhr.getResponseHeader('HX-Trigger')) || '';
    if (trig.indexOf('buttons-changed') !== -1) return;
    var m = document.getElementById('category-items-modal');
    if (m && m.open) m.close();
  });
  // Self-heal: the first successful request clears a stale alert, so an
  // intermittent-connectivity till doesn't wear a permanent red banner
  // (offline-first: transient failure must not leave persistent chrome).
  document.body.addEventListener('htmx:afterRequest', function(ev){
    if (!ev.detail || !ev.detail.successful) return;
    var alertBox = document.getElementById('pos-alert');
    if (alertBox && !alertBox.hidden && alertBox.dataset.sticky !== '1') alertBox.hidden = true;
  });
})();

function offlineOverrideEnabled(){
  var toggle = document.getElementById('offline-override');
  if (!toggle) return false;
  return !!toggle.checked;
}

function initOfflineOverride(updateFn){
  var toggle = document.getElementById('offline-override');
  if (!toggle) return;
  try {
    var stored = localStorage.getItem('ut_offline_override');
    if (stored === '1') {
      toggle.checked = true;
    }
  } catch (e) {
    // localStorage may be unavailable; continue without persistence
  }
  toggle.addEventListener('change', function(){
    try {
      localStorage.setItem('ut_offline_override', toggle.checked ? '1' : '0');
    } catch (e) {
      // ignore storage failures
    }
    if (typeof updateFn === 'function') {
      updateFn();
    }
  });
}

(function(){
  function updateOfflineFlag(){
    var input = document.getElementById('offline-flag');
    if (!input) return;
    var forcedOffline = offlineOverrideEnabled();
    input.value = (forcedOffline || !navigator.onLine) ? '1' : '0';
  }
  initOfflineOverride(updateOfflineFlag);
  updateOfflineFlag();
  window.addEventListener('online', updateOfflineFlag);
  window.addEventListener('offline', updateOfflineFlag);
  document.addEventListener('htmx:configRequest', updateOfflineFlag);
})();

// ut-docs#3807: the sell page's camera buttons (plugin identify, barcode scan)
// render hidden; the bind functions below unhide and wire them. A menu link
// swaps #ut-page instead of loading a new document (ADR-0098), so a binding
// made once at load was lost on Sell -> Menu -> Sell, and never made when the
// till opened on another page. Each bind runs at load and on every htmx:load
// and returns { btn, close, onNetwork } for the button it wired, or null when
// the page has none. A binding whose button left the document is closed
// first, which releases a camera left open when the cashier navigates away.
function utSellCamera(bind){
  // ADR-0235 (amended 2026-12-09): the on-reader app has the camera for barcodes. A binding whose markup
  // the server left out (the AI identify button on a reader) returns null from bind() and does nothing.
  var current = null;
  function sync(){
    if (current && current.btn.isConnected) return;
    if (current) { current.close(); current = null; }
    current = bind();
  }
  function network(){ if (current && current.onNetwork) current.onNetwork(); }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', sync);
  else sync();
  document.addEventListener('htmx:load', sync);
  window.addEventListener('online', network);
  window.addEventListener('offline', network);
}

// Plugin camera identify (ADR-0121 §7 catalog.identify seam, ut-docs#3873).
// Rendered only when an installed plugin (the AI Assistant, ut-docs#2851) answers
// catalog.identify. The photo is posted once; the till answers at once with
// a poll (htmx re-asks every second) while the plugin works as a job, then
// with the plugin's suggestions — buttons that post the SKU (and the job
// id) to core's pick route, which adds it exactly like a scan and keeps the
// photo as the item's reference photo (ut-docs#4006). The overlay is a plain fixed div, never
// a modal: the cashier can close it any time and keep selling. Closing (or
// retaking) clears the results, which removes the poll, so the job is
// abandoned and a late result dropped. Strings ride on data-* attributes.
utSellCamera(function(){
  var openBtn = document.getElementById('plugin-identify-open');
  var overlay = document.getElementById('plugin-identify-overlay');
  if (!openBtn || !overlay) return null;

  var video = document.getElementById('plugin-identify-video');
  var results = document.getElementById('plugin-identify-results');
  var status = document.getElementById('plugin-identify-status');
  var captureBtn = document.getElementById('plugin-identify-capture');
  var retakeBtn = document.getElementById('plugin-identify-retake');
  var closeBtn = document.getElementById('plugin-identify-close');
  var msgs = overlay.dataset;
  var stream = null;
  // Bumped whenever the results are cleared (close, retake, a new capture):
  // an answer that arrives for an older generation is ignored.
  var gen = 0;

  openBtn.hidden = false;

  function setStatus(text){ status.textContent = text || ''; }

  function clearResults(){
    gen++;
    results.innerHTML = '';
  }

  function showCapture(){
    captureBtn.hidden = false;
    retakeBtn.hidden = true;
    video.hidden = false;
  }

  function open(){
    overlay.hidden = false;
    clearResults();
    setStatus('');
    showCapture();
    // Same non-secure-context guard as the AI overlay (ut-docs#1251).
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
      setStatus(msgs.msgCameraError);
      return;
    }
    navigator.mediaDevices.getUserMedia({ video: { facingMode: 'environment' } })
      .then(function(s){
        if (overlay.hidden) { s.getTracks().forEach(function(t){ t.stop(); }); return; }
        stream = s;
        video.srcObject = s;
      })
      .catch(function(err){
        switch (err && err.name) {
          case 'NotFoundError':
          case 'OverconstrainedError':
            setStatus(msgs.msgCameraNotFound);
            break;
          case 'NotAllowedError':
          case 'SecurityError':
            setStatus(msgs.msgCameraPermissionDenied);
            break;
          case 'NotReadableError':
            setStatus(msgs.msgCameraBusy);
            break;
          default:
            setStatus(msgs.msgCameraError);
        }
      });
  }

  function close(){
    overlay.hidden = true;
    clearResults();
    setStatus('');
    if (stream) { stream.getTracks().forEach(function(t){ t.stop(); }); stream = null; }
    video.srcObject = null;
  }

  // Bound the upload client-side: max 1024px long edge, JPEG.
  function capture(cb){
    var w = video.videoWidth, h = video.videoHeight;
    if (!w || !h) { setStatus(msgs.msgCameraError); return; }
    var scale = Math.min(1, 1024 / Math.max(w, h));
    var canvas = document.createElement('canvas');
    canvas.width = Math.round(w * scale);
    canvas.height = Math.round(h * scale);
    canvas.getContext('2d').drawImage(video, 0, 0, canvas.width, canvas.height);
    canvas.toBlob(cb, 'image/jpeg', 0.85);
  }

  function identify(){
    capture(function(blob){
      if (!blob) { setStatus(msgs.msgError); return; }
      clearResults();
      var mine = gen;
      setStatus('');
      captureBtn.hidden = true;
      retakeBtn.hidden = false;
      // The live picture steps aside for the progress and the matches: at
      // the 1024x600 floor it would push them and Close below the fold.
      // The stream stays open, so Retake shows it again at once.
      video.hidden = true;
      var fd = new FormData();
      fd.append('photo', blob, 'capture.jpg');
      fetch('/api/pos/identify/plugin', { method: 'POST', body: fd, credentials: 'same-origin' })
        .then(function(r){
          // A lost session redirects to /login: never paint that page here.
          if (r.redirected) throw new Error('redirected');
          // Only the seam's own answers (the poll, or its notice for a
          // refused photo, a busy plugin, no plugin, a failed start) are
          // painted; any other body (a proxy or crash page) is an error.
          if (!r.ok && [400, 404, 413, 429, 502, 503].indexOf(r.status) < 0) throw new Error('status ' + r.status);
          return r.text();
        })
        .then(function(html){
          if (mine !== gen || overlay.hidden) return; // closed or retaken meanwhile
          results.innerHTML = html;
          if (window.htmx) window.htmx.process(results);
        })
        .catch(function(){
          if (mine === gen && !overlay.hidden) setStatus(msgs.msgError);
        });
    });
  }

  function retake(){
    clearResults();
    setStatus('');
    showCapture();
  }

  // A poll answer that lands after the overlay closed is never swapped in.
  overlay.addEventListener('htmx:beforeSwap', function(ev){
    if (overlay.hidden && ev.detail) ev.detail.shouldSwap = false;
  });
  // A tapped suggestion added its line through /api/pos/scan: done.
  overlay.addEventListener('htmx:afterRequest', function(ev){
    var t = ev.target;
    // Only once the scan answered: a tap lost to the network leaves the
    // matches on screen to tap again.
    if (t && t.hasAttribute && t.hasAttribute('data-identify-pick') && ev.detail && ev.detail.successful) close();
  });

  openBtn.addEventListener('click', open);
  captureBtn.addEventListener('click', identify);
  retakeBtn.addEventListener('click', retake);
  closeBtn.addEventListener('click', close);
  return { btn: openBtn, close: close };
});

// Camera barcode/QR scan (ut-docs#548): an alternative input mode alongside
// the wedge/HID scanner path above (never disables or steals focus from it —
// this is purely an on-demand overlay, opened and closed by the cashier).
// Decoding is 100% client-side — no frame or image is ever sent anywhere,
// unlike the plugin identify feature above, which uploads a still photo by
// design. The browser's native BarcodeDetector is used when it exists;
// otherwise (WebKit, so every iPhone/iPad including the iOS app, and some
// Android WebViews — ut-docs#696) a vendored zxing-wasm decoder
// (web/public/vendor/barcode-detector/, ADR-0003) is lazy-loaded on the
// first tap. The button therefore always shows: with no camera API at all,
// tapping it explains why instead of the button silently being absent.
(function(){
  if (!window.utScan) return;
  // The decoder lives in qr-scan.js (shared with the setup wizard's pairing
  // scan, ut-docs#3428) and outlives any one sell page (ut-docs#3807). It is
  // cached per document there; `detector` is this page's handle on it.
  var detector = null;
  function getDetector(){
    return window.utGetBarcodeDetector().then(function(d){ detector = d; return d; });
  }

  utSellCamera(function(){
    var openBtn = document.getElementById('barcode-scan-open');
    var overlay = document.getElementById('barcode-scan-overlay');
    if (!openBtn || !overlay) return null;

    var video = document.getElementById('barcode-scan-video');
    var status = document.getElementById('barcode-scan-status');
    var closeBtn = document.getElementById('barcode-scan-close');
    var msgs = overlay.dataset;
    var stream = null;
    var rafID = null;
    var candidate = null; // last decoded value, awaiting a matching read
    if (msgs.decoderV && window.utQrScan) window.utQrScan.setDecoderVersion(msgs.decoderV);

    openBtn.hidden = false;

    function setStatus(text){ status.textContent = text || ''; }

    // Back camera by default; the switch button flips to the front one and the choice is remembered
    // (a counter-top reader like the S710 may only have a usable front camera, ut-docs#7093).
    function facingPref(){
      try { return localStorage.getItem('ut.scan.facing') === 'user' ? 'user' : 'environment'; } catch (e) { return 'environment'; }
    }
    function switchCamera(){
      try { localStorage.setItem('ut.scan.facing', facingPref() === 'user' ? 'environment' : 'user'); } catch (e) { /* storage off */ }
      var wasOpen = !overlay.hidden;
      if (!wasOpen) return;
      close();
      open();
    }

    function open(){
      if (!overlay.hidden) return; // already open (button keeps focus; Space/Enter re-fires it)
      overlay.hidden = false;
      candidate = null;
      setStatus(msgs.msgScanning);
      // ut-docs#1251: same guard as the plugin-identify binding above — a
      // non-secure-context origin leaves `navigator.mediaDevices` undefined,
      // and calling `.getUserMedia` on it throws synchronously, before the
      // .catch() below exists to report anything. Since ut-docs#696 the
      // button always shows, so this is the path a plain-http LAN origin
      // takes: an explanation instead of an uncaught TypeError.
      if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
        setStatus(msgs.msgCameraError);
        return;
      }
      // Native: resolves at once. Vendored: fetched and compiled on the first
      // tap, in parallel with the camera start below. The no-op catch only
      // keeps a failure here from being reported as unhandled when the camera
      // itself fails first; the .then() below still sees the rejection.
      var detectorReady = getDetector();
      detectorReady.catch(function(){});
      // 480x640 (the default) is too coarse for a 1D barcode: ask for full HD and continuous focus.
      navigator.mediaDevices.getUserMedia({ video: { facingMode: facingPref(), width: { ideal: 1920 }, height: { ideal: 1080 } } })
        .then(function(s){
          try {
            var vt = s.getVideoTracks()[0];
            if (vt && vt.applyConstraints) vt.applyConstraints({ advanced: [{ focusMode: 'continuous' }] }).catch(function(){});
          } catch (e) { /* focus control is optional */ }
          // The cashier can close while the permission prompt / camera start is
          // still pending — never leave an orphaned live camera behind a hidden
          // overlay (nor let it scan and ring up a line the cashier can't see).
          if (overlay.hidden) { s.getTracks().forEach(function(t){ t.stop(); }); return; }
          stream = s;
          video.srcObject = s;
          detectorReady.then(function(){
            if (stream !== s) return; // closed (or reopened) meanwhile
            rafID = requestAnimationFrame(scanFrame);
          }, function(){
            if (stream !== s) return;
            // No decoder means no scanning: release the camera rather than
            // leave it running behind an overlay that can never match.
            stream.getTracks().forEach(function(t){ t.stop(); });
            stream = null;
            video.srcObject = null;
            setStatus(msgs.msgCameraError);
          });
        })
        .catch(function(err){
          if (err && err.name) {
            switch (err.name) {
              case 'NotFoundError':
              case 'OverconstrainedError':
                setStatus(msgs.msgCameraNotFound);
                break;
              case 'NotAllowedError':
              case 'SecurityError':
                setStatus(msgs.msgCameraPermissionDenied);
                break;
              case 'NotReadableError':
                setStatus(msgs.msgCameraBusy);
                break;
              default:
                setStatus(msgs.msgCameraError);
            }
          } else {
            setStatus(msgs.msgCameraError);
          }
        });
    }

    function close(){
      overlay.hidden = true;
      if (rafID) { cancelAnimationFrame(rafID); rafID = null; }
      if (stream) { stream.getTracks().forEach(function(t){ t.stop(); }); stream = null; }
      video.srcObject = null;
    }

    function scanFrame(){
      if (!stream) return;
      detector.detect(video)
        .then(function(codes){
          // close() nulls `stream`; a detect() already in flight when the
          // cashier closed must not ring up a line after the overlay is gone.
          if (!stream) return;
          if (codes && codes.length && codes[0].rawValue) {
            // ut-docs#4342: one frame can decode a partial pass over the
            // bars as a short, wrong value; only a code read the same on two
            // reads in a row is submitted.
            var code = codes[0].rawValue;
            if (code !== candidate) {
              candidate = code;
              rafID = requestAnimationFrame(scanFrame);
              return;
            }
            close();
            window.utScan.submit(code, window.utScan.input(), 'camera');
            return;
          }
          rafID = requestAnimationFrame(scanFrame);
        })
        .catch(function(){
          // A transient per-frame decode error shouldn't kill the session —
          // keep scanning until the cashier closes the overlay themselves.
          if (!stream) return;
          rafID = requestAnimationFrame(scanFrame);
        });
    }

    openBtn.addEventListener('click', open);
    closeBtn.addEventListener('click', close);
    var switchBtn = document.getElementById('barcode-scan-switch');
    if (switchBtn) switchBtn.addEventListener('click', switchCamera);
    return { btn: openBtn, close: close };
  });
})();

// Idle auto-lock, client half (docs: pos-auth.md). The server revokes an idle
// session on its own clock; this timer counts real input and, when it fires,
// revokes through POST /api/auth/idle-lock and shows the keypad -- the
// server's clock trails it after a page load (ut-docs#3005). Absent when the
// feature is off.
(function () {
  var secs = parseInt(document.body.dataset.idleLock || '0', 10);
  if (!secs || window.location.pathname === '/login') return;
  var last = Date.now();
  function bump() { last = Date.now(); }
  ['pointerdown', 'keydown', 'touchstart', 'wheel'].forEach(function (ev) {
    document.addEventListener(ev, bump, { passive: true });
  });
  var locking = false;
  setInterval(function () {
    // ADR-0235: while the customer pays on the reader's own screen no input
    // reaches this page; suspend the lock and restart the count on resume.
    // ut-docs#8740: the same while the till waits for a card machine with the
    // tender request still open (card-reader-picker.js).
    if (window.__readerPaying || window.__cardWaiting) { last = Date.now(); return; }
    // ... and for every other tender, a split payment included: this is the
    // gate's own state, so it ends with the request (or its bounded check).
    if (window.utTenderPending && window.utTenderPending()) { last = Date.now(); return; }
    if (locking || (Date.now() - last) / 1000 <= secs) return;
    // ut-docs#2935: a display board (kitchen display, order board) is
    // watched, not touched. It keeps running; the server narrows its idle
    // session to the board, so any other screen asks for the PIN.
    // Checked at fire time: with the boosted shell (ADR-0098) this timer
    // outlives the page it started on.
    if (document.querySelector('[data-display-board]')) return;
    locking = true;
    // ut-docs#2788: a timer-driven jump to /login looks like a refresh on
    // the till. /login is outside base.html, so report it now.
    if (window.UT && UT.noteNav) UT.noteNav('idle-lock', { report: true });
    // ut-docs#3005: revoke the session on THIS timer's verdict first. The
    // server's own idle clock trails ours after a page load (the load's
    // requests touch the session), so a bare jump to /login found the
    // session still fresh, bounced to "/" and reloaded every 10 minutes
    // without ever locking. Whatever the POST answers, go to the keypad --
    // except on a satellite kiosk in maintenance, where the server says "/"
    // so the screen goes back to the kiosk (ut-docs#4307). Only that exact
    // value is followed.
    var go = function (res) {
      var to = res && res.headers ? res.headers.get('X-UT-Lock-To') : null;
      window.location.replace(to === '/' ? '/' : '/login');
    };
    try {
      fetch('/api/auth/idle-lock', { method: 'POST', credentials: 'same-origin', keepalive: true })
        .then(go, function () { go(null); });
    } catch (e) { go(); }
  }, 5000);
})();

// utTileJiggle (ut-docs#2339): iOS-springboard-style edit mode for the
// sell-screen quick-button grid. A long-press (~500ms hold, cancelled by
// >10px movement) or a right-click/contextmenu on a tile puts the WHOLE
// #buttons-grid into .jiggle-mode: every tile wobbles in place (app.css's
// ut-jiggle), grows two corner badges (edit = a plain link into the
// catalog, remove = an hx-post/hx-confirm button), and can be dragged to
// reorder. Entering the mode makes ZERO network calls: on the Designer the
// badges are server-rendered per tile (buttons.html's product-tile); on the
// sale screen (ut-docs#2989) the grid ships them once, as
// <template id="tile-badges-tpl">, and materialiseBadges() below clones it
// into every cell -- they were over half the bytes of a 230-tile grid. Done / Escape /
// a tap outside the grid exits, and THAT is the one moment the new order
// is POSTed to /api/buttons/reorder -- never per drag step.
//
// This replaced the ut-docs#2285 per-tile long-press sheet (#tile-sheet,
// GET /ui/pos/tile-sheet, POST /api/buttons/move -- all gone). The hold
// detection itself is that card's, unchanged: HOLD_MS/MOVE_CANCEL_PX and
// the delegated document-level listeners; only what a successful hold DOES
// changed. Its trailing-click problem is the same too -- a real long-press
// still ends in the SAME native 'click' htmx's own hx-trigger="click" scan
// handler is listening for on the tile (pointerup -> click is the browser's
// standard sequence, hold or not) -- and is solved more simply now: while
// the mode is on, EVERY click on a tile is eaten in the capture phase,
// which covers the hold's own trailing click, a tap on a jiggling tile,
// and a keyboard Enter/Space on a focused one alike. Badges are siblings
// of the tile, not children (see product-tile), so their clicks are never
// matched by that check and go through untouched.
//
// Drag is Pointer Events, never HTML5 drag-and-drop: WebKitGTK (and
// browsers generally) never synthesize dragstart/dragover/drop from a
// touch pointer on the real till hardware -- the reason buttons_admin.html
// abandoned HTML5 DnD (ut-docs#1221). Same shape as tables.html's
// floor-plan editor (pointerdown captures the pointer, pointermove tracks
// it, pointerup/pointercancel commit -- NOT lostpointercapture, see
// capture() below for why that differs from tables.html), adapted from a
// freeform XY canvas to a grid: on every move the pointer is hit-tested
// against the sibling cells of the dragged tile's own .grid, and when it
// crosses a sibling's midpoint (along the reading direction, so RTL flips
// for free) the dragged cell is moved before/after it in the DOM -- the
// siblings reflow live (FLIP-animated on the .tile-cell wrapper, app.css
// .shuffling) so it reads as tiles sliding out of the way, iOS-style.
// Reordering is confined to the tile's own .grid. Moving a tile to ANOTHER
// category (ut-docs#2465) is a different gesture with a different save:
// dragging it onto another category's TAB in the strip (the tab lights up
// as a drop target, .tile-drop-target) or choosing a category in the Move
// to category badge's dialog (#tile-move-dialog -- the keyboard, screen-
// reader and overflow-tab path) changes the ITEM's category right away via
// POST /api/buttons/recategorize (catalog_management, like reorder: the
// route answers a cashier with the PIN prompt, and a Locked session gets no
// badge or dialog at all), after first saving any pending in-grid reorder,
// then re-renders the grid. Each tile's current category is its grid's
// data-grid-cat (buttons.html).
//
// Persisting: /api/buttons/reorder rewrites sort_order = index for EVERY
// code it's given, so it must get the full global list, and this grid's
// DOM order is grouped by category, not global. Each tile carries its
// global index (data-pos, ui.ButtonVM.Pos); orderedCodes() re-deals each
// .grid's tiles, in their new DOM order, into the set of global slots that
// same grid already occupied -- so a drag within one category never moves
// another category's buttons in the Designer's flat list (the outcome the
// retired sheet's server-side "nearest same-category neighbour" Move had).
// Only the SET of slots per grid matters, so a stale data-pos after a
// persisted reorder is harmless; they're refreshed client-side anyway.
//
// The all_filter_chips All grid (#buttons-grid-all, ut-docs#2534) is the
// one grid that is NOT a quick-button grid: every active item, A-Z, or --
// under a category chip -- that category's items in the global quick-button
// order (ButtonsHTTP.AllMore). It arms only when the server marked it
// data-edit-allowed (a catalog_management session; a cashier's long press
// there never arms the mode -- it sells like a plain tap), its cells get the pencil
// badge only (no remove/hide: the All grid lists every item, removed or
// not), and a tile moves (drag or arrow key) only while the grid holds the
// fragment's hidden data-all-filter marker. Plain All is edit-only,
// never dirty. Its save posts just the grid's own tiles in DOM order with
// scope=subset (persistAllGrid), which the server re-deals into the global
// slots those tiles already hold -- orderedCodes()' client-side re-deal
// needs the full list, which the All grid never has. A chip tap while
// editing keeps the mode and saves a pending move before its swap.
//
// Scoped to the sale screen by the #buttons-grid ancestor in every
// selector: the Designer's admin tiles (#buttons-grid-admin) and the
// category-tiles mode's popup tiles (#category-items-modal, outside
// #buttons-grid, ut-docs#2499) never match, and the plugin-contributed
// #plugin-buttons strip is a sibling of the grid, not inside it. The
// category tiles themselves (#browsing-category-tiles, ut-docs#2499) are
// not .btn-tile[data-code] either, so that mode never arms this at all.
(function () {
  var HOLD_MS = 500;
  var MOVE_CANCEL_PX = 10;
  var DRAG_START_PX = 3;      // jitter under a resting finger isn't a drag
  var EDGE_SCROLL_PX = 40;    // auto-scroll band at the products panel's top/bottom
  var EDGE_SCROLL_STEP = 10;

  var active = false;   // edit mode on
  var dirty = false;    // a reorder happened since the last persist
  var hold = null;      // { timer, pointerId, x, y, tile } -- an armed long-press
  var drag = null;      // { tile, cell, pointerId, offX, offY, moved, onLost }

  function grid() { return document.getElementById('buttons-grid'); }
  // ut-docs#4418: on an additional till every edit-mode save travels to
  // the main till (/api/buttons/* in catalogsync.Routes) and is refused
  // while it can't be reached, so the mode doesn't open then: a hold or a
  // right-click shows the lock note instead, and a lock that arrives while
  // editing ends the mode. The live state is base.html's
  // data-main-till-locked on <html>; the Designer's replica also renders
  // it on its own .products root (EditMode knows SyncUnreachable).
  // The refused hold's trailing click must not ring the tile up; only a
  // pointer click is eaten (a keyboard Enter/Space has e.detail 0), and the
  // flag dies right after the gesture's release, click or not.
  var eatLockClick = false;
  function mainTillLocked() {
    var g = grid();
    return document.documentElement.hasAttribute('data-main-till-locked') ||
      !!(g && g.closest('[data-main-till-locked]'));
  }
  function lockNote() { return document.querySelector('.products-finder [data-jiggle-lock-note]'); }
  function refuseLocked() {
    var n = lockNote();
    if (!n) return;
    n.hidden = false;
    // Re-set after a tick so a second refusal is announced again.
    n.textContent = '';
    setTimeout(function () { n.textContent = n.getAttribute('data-msg') || ''; }, 30);
  }
  window.addEventListener('ut-main-till-lock', function (e) {
    if (e.detail && e.detail.locked) { exit(); return; }
    var n = lockNote();
    if (n) n.hidden = true;
  });
  function translateModeOn() { return document.documentElement.classList.contains('ut-translate-mode'); }
  function bar() { return document.querySelector('.products-finder .jiggle-bar'); }
  // ut-docs#2294 fallout: #buttons-grid-all (the All grid, every active
  // catalog item -- not just quick buttons) renders INSIDE #buttons-grid,
  // so a plain '#buttons-grid .btn-tile[data-code]' match also catches
  // every All-grid tile. Since ut-docs#2613 the strip has no All tab, so
  // the All grid exists only as the whole grid of the all_filter_chips
  // browsing mode (ut-docs#2499). ut-docs#2534: it arms edit mode too, but
  // on its own terms (see the header): tileFor/badgeFor match an All-grid
  // tile only when the server marked the grid data-edit-allowed, and the
  // code-gathering helpers of the quick-button grids (orderedCodes/
  // refreshPositions) still skip it -- its save is persistAllGrid's.
  function allGrid() {
    var a = document.getElementById('buttons-grid-all');
    return (a && a.closest('#buttons-grid')) ? a : null;
  }
  function inAllGrid(el) { return !!(el && el.closest && el.closest('#buttons-grid-all')); }
  function allGridEditable() { var a = allGrid(); return !!(a && a.hasAttribute('data-edit-allowed')); }
  // A category chip's page (ButtonsHTTP.AllMore) carries the marker; plain
  // All's does not, so it never lets a tile move.
  function allGridFiltered() { var a = allGrid(); return !!(a && a.querySelector(':scope > [data-all-filter]')); }
  function canMove(tile) { return !inAllGrid(tile) || allGridFiltered(); }
  // app.css keys the All grid's drag affordance (touch-action: none, grab
  // cursor) off this class instead of a :has() test on the marker, so an
  // engine without :has() still lets a finger pan plain All in edit mode.
  // Absent is the safe default (edit-only). Re-synced wherever the marker
  // can come or go: entering the mode, and every settle while it is on (a
  // chip's or load-more's swap into the grid, a full grid re-render).
  function syncAllGridMovable() {
    var a = allGrid();
    if (a) a.classList.toggle('all-grid-movable', allGridFiltered());
  }
  // ---- move to another category (ut-docs#2465) ----
  // The one shared dialog exists only where there is somewhere to move to (a
  // strip with category tabs) and only for a catalog_management session
  // (buttons.html) -- so it doubles as the "recategorising is on" signal.
  function moveDialog() { return document.getElementById('tile-move-dialog'); }
  function recatEnabled() { return !!moveDialog(); }
  // app.css shows the Move to category badge only under this class, so a
  // strip without tabs (one category, or none) never offers a move nowhere.
  function syncRecat() {
    var g = grid();
    if (g) g.classList.toggle('recat-enabled', recatEnabled());
  }
  // A tile's current category: its grid's data-grid-cat ("" = Uncategorised).
  // null when unknown (the All grid) -- then it is never offered a move.
  function tileCategory(tile) {
    var g = tile && tile.closest ? tile.closest('.grid[data-grid-cat]') : null;
    return g ? g.getAttribute('data-grid-cat') : null;
  }
  function catTabs() {
    return Array.prototype.slice.call(document.querySelectorAll('.products-finder .tab-bar .tab[data-cat-tab]'))
      .filter(function (t) { return !t.hidden && t.getClientRects().length > 0; });
  }
  function inRect(r, x, y) { return x >= r.left && x <= r.right && y >= r.top && y <= r.bottom; }
  // Whether (x, y) is over the strip's tab bar at all -- the in-grid reorder
  // never runs there.
  function overTabBar(x, y) {
    var bar = document.querySelector('.products-finder .tab-bar');
    return !!(bar && bar.getClientRects().length && inRect(bar.getBoundingClientRect(), x, y));
  }
  // The category tab under (x, y) that the dragged tile could move to: any
  // visible tab but the tile's own category's.
  function dropTabAt(x, y, tile) {
    if (!recatEnabled()) return null;
    var own = tileCategory(tile);
    if (own === null) return null;
    var tabs = catTabs();
    for (var i = 0; i < tabs.length; i++) {
      if ((tabs[i].getAttribute('data-tab-id') || '') === own) continue;
      if (inRect(tabs[i].getBoundingClientRect(), x, y)) return tabs[i];
    }
    return null;
  }
  function setDropTarget(tab) {
    if (!drag) return;
    if (drag.dropTab === tab) return;
    if (drag.dropTab) drag.dropTab.classList.remove('tile-drop-target');
    drag.dropTab = tab || null;
    if (tab) tab.classList.add('tile-drop-target');
  }
  var moveCtx = null;       // { itemId, cat, badge } while the dialog is open
  var focusDoneAfterSettle = false;
  function moveToCategory(itemId, categoryId) {
    // A pending in-grid reorder is saved first: the recategorize's re-render
    // would otherwise drop it.
    var pending = Promise.resolve();
    if (dirty) { dirty = false; pending = persistOrder(); }
    return pending.then(function () {
      var fd = new FormData();
      fd.append('item_id', itemId);
      fd.append('category_id', categoryId);
      return postButtons('/api/buttons/recategorize', fd, refetchGrid);
    });
  }
  function openMoveDialog(badge) {
    var dlg = moveDialog();
    var cell = badge.closest('.tile-cell');
    var tile = cell ? cell.querySelector(':scope > .btn-tile[data-code]') : null;
    if (!dlg || !tile || dlg.open) return;
    var cat = tileCategory(tile);
    if (cat === null) return;
    moveCtx = { itemId: tile.getAttribute('data-item-id') || '', cat: cat, badge: badge };
    var hint = dlg.querySelector('.tile-move-hint');
    if (hint) hint.textContent = (hint.getAttribute('data-hint') || '').split('%s').join(cell.getAttribute('data-name') || '');
    var first = null;
    Array.prototype.forEach.call(dlg.querySelectorAll('.tile-move-option'), function (o) {
      o.hidden = (o.getAttribute('data-move-cat') || '') === cat;
      if (!o.hidden && !first) first = o;
    });
    // Non-modal, like the overflow sheet: the till's on-screen keyboard stays
    // reachable (buttons.html). Tab is trapped by hand below.
    dlg.show();
    (first || dlg.querySelector('.tile-move-cancel')).focus();
  }
  function closeMoveDialog(restoreFocus) {
    var dlg = moveDialog();
    var ctx = moveCtx;
    moveCtx = null;
    if (dlg && dlg.open) dlg.close();
    if (restoreFocus && ctx && ctx.badge && ctx.badge.isConnected) ctx.badge.focus();
  }
  function trapMoveTab(e) {
    var dlg = moveDialog();
    var list = Array.prototype.filter.call(dlg.querySelectorAll('button'), function (b) {
      return !b.hidden && b.getClientRects().length > 0;
    });
    if (!list.length) { e.preventDefault(); return; }
    var i = list.indexOf(document.activeElement);
    if (e.shiftKey) {
      if (i <= 0) { e.preventDefault(); list[list.length - 1].focus(); }
    } else if (i === -1 || i === list.length - 1) {
      e.preventDefault(); list[0].focus();
    }
  }
  function tileFor(el) {
    var t = el && el.closest ? el.closest('#buttons-grid .btn-tile[data-code]') : null;
    return (t && (!inAllGrid(t) || allGridEditable())) ? t : null;
  }
  function badgeFor(el) {
    var b = el && el.closest ? el.closest('#buttons-grid .tile-badge') : null;
    return (b && (!inAllGrid(b) || allGridEditable())) ? b : null;
  }
  function isRTL(el) { return getComputedStyle(el).direction === 'rtl'; }
  // ut-docs#2698: controls outside #buttons-grid that are part of editing:
  // the category tabs and their '...' sheet, and the sale-screen search
  // (its open/back buttons, input and results). Deliberately NOT the whole
  // strip: its pencil link navigates to /designer, and leaving through the
  // normal exit is what persists an unsaved drag first.
  function stayInEdit(el) {
    // ut-docs#2534: and the all_filter_chips chip row -- switching the
    // category is how another category's order is reached.
    // ut-docs#2465: and the Move to category dialog.
    // ut-docs#5524: and the till's confirm dialog (the remove badge's
    // hx-confirm) -- a native confirm never delivered pointer events to the
    // page, this one does, so answering it must not end the edit session;
    // nor must a stray tap on the scrim behind it.
    if (el.closest('#ut-confirm')) return true;
    if (window.UT && window.UT.confirmOpen && window.UT.confirmOpen() && el.closest('#ut-scrim')) return true;
    return !!el.closest('.products-finder .tab-bar, #category-overflow-dialog, #tile-move-dialog, .products-strip-search, .products-strip-back, #products-search, #search-results, #browsing-category-chips');
  }
  function visibleCells(gridEl) {
    return Array.prototype.filter.call(gridEl.children, function (c) {
      return c.classList.contains('tile-cell') && c.getClientRects().length > 0;
    });
  }

  // ut-docs#2698: .jiggle-active on the .products-finder section mirrors
  // #buttons-grid's .jiggle-mode for what sits OUTSIDE the grid -- a
  // category tab whose tiles are all hidden (shown only while editing, so
  // its greyed tiles can be unhidden) and the search results' "Add to quick
  // buttons" action. The window event lets buttons.html's strip re-measure
  // its tab overflow now that such a tab appeared or went away.
  function markFinder(on) {
    var g = grid();
    var f = g && g.closest ? g.closest('.products-finder') : null;
    if (f) f.classList.toggle('jiggle-active', on);
    // ut-docs#2698 review F2: buttons.html's restoreGridState reads .jiggle
    // to keep a hidden-only tab selected across an edit-mode re-render
    // (the fresh section has no .jiggle-active yet at x-init), and the
    // event's detail tells it an exit happened, so it can move the
    // selection off a tab that just vanished.
    window.utSaleGridState = Object.assign({}, window.utSaleGridState, { jiggle: on });
    window.dispatchEvent(new CustomEvent('ut-jiggle-change', { detail: { active: on } }));
  }
  // ut-docs#2989: fill every #buttons-grid cell that has no badges yet from
  // the sale screen's one <template id="tile-badges-tpl"> (buttons.html
  // "tile-badges-template": lock state and every translated string already
  // resolved server-side). The item id and label come from the cell's own
  // data-item-id/data-name and replace the template's placeholders one
  // attribute at a time via setAttribute -- never innerHTML, so item data is
  // never parsed as markup. A hidden cell (data-hidden) keeps Unhide and
  // drops Hide; a visible one the reverse. The Designer renders its badges
  // server-side (and has no template), so this skips it. Idempotent: run on
  // enter and after any swap while the mode is on (a refetch, a load-more).
  function materialiseBadges() {
    var g = grid();
    var tpl = document.getElementById('tile-badges-tpl');
    if (!g || !tpl || !tpl.content) return;
    var idPH = tpl.getAttribute('data-item-ph');
    var labelPH = tpl.getAttribute('data-label-ph');
    if (!idPH || !labelPH) return;
    Array.prototype.forEach.call(g.querySelectorAll('.tile-cell[data-item-id]'), function (cell) {
      var all = inAllGrid(cell);
      if ((all && !allGridEditable()) || cell.querySelector(':scope > .tile-badges')) return;
      var id = cell.getAttribute('data-item-id') || '';
      var label = cell.getAttribute('data-name') || '';
      var frag = tpl.content.cloneNode(true);
      // ut-docs#2534: an All-grid cell keeps the pencil only -- remove/hide
      // are quick-button actions, and this grid lists every item.
      var drop = all ? '.tile-badge:not(.tile-badge-edit)'
        : cell.hasAttribute('data-hidden') ? '.tile-badge-hide:not(.tile-badge-unhide)' : '.tile-badge-unhide';
      Array.prototype.forEach.call(frag.querySelectorAll(drop), function (n) { n.remove(); });
      Array.prototype.forEach.call(frag.querySelectorAll('*'), function (el) {
        Array.prototype.slice.call(el.attributes).forEach(function (a) {
          var v = a.value;
          if (v.indexOf(idPH) === -1 && v.indexOf(labelPH) === -1) return;
          if (a.name === 'hx-vals') {
            // Parse and fill each string value, so a badge whose hx-vals
            // gains another key keeps it (review of #2989).
            var vals;
            try { vals = JSON.parse(v); } catch (e) { return; }
            Object.keys(vals).forEach(function (k) {
              if (typeof vals[k] === 'string') vals[k] = vals[k].split(idPH).join(id).split(labelPH).join(label);
            });
            el.setAttribute(a.name, JSON.stringify(vals));
          } else if (a.name === 'href') {
            el.setAttribute(a.name, v.split(idPH).join(encodeURIComponent(id)));
          } else {
            el.setAttribute(a.name, v.split(idPH).join(id).split(labelPH).join(label));
          }
        });
      });
      cell.appendChild(frag);
      if (window.htmx) window.htmx.process(cell);
    });
  }
  function enter() {
    var g = grid(), b = bar();
    if (!g) return;
    active = true;
    materialiseBadges();
    syncAllGridMovable();
    syncRecat();
    g.classList.add('jiggle-mode');
    if (b) b.hidden = false;
    markFinder(true);
  }
  function exit() {
    if (!active) return;
    endDrag(null);
    clearHold();
    closeMoveDialog(false);
    active = false;
    var g = grid(), b = bar();
    if (g) g.classList.remove('jiggle-mode');
    markFinder(false);
    if (b) {
      // Done itself is about to be display:none'd; keep keyboard focus on
      // the screen rather than letting it fall to <body>.
      if (b.contains(document.activeElement) && g) {
        // Exclude any #buttons-grid-all tile (all_filter_chips' All grid,
        // ut-docs#2294/#2499) the same way tileFor/badgeFor already do. That
        // alone isn't enough, though: every OTHER category's panel is also
        // present-but-hidden (x-show, only the active tab's panel actually
        // renders), so its own tiles come first in DOM order whenever they
        // precede the active panel -- require real visibility too, the same
        // getClientRects() check visibleCells() already uses above.
        // ut-docs#2534: tileFor() -- an All-grid tile counts once it can edit.
        var candidates = Array.prototype.slice.call(g.querySelectorAll('.btn-tile[data-code]'))
          .filter(function (t) { return tileFor(t) && t.getClientRects().length > 0; });
        var first = candidates[0];
        if (first) first.focus();
      }
      b.hidden = true;
    }
    if (dirty) { dirty = false; persistOrder(); }
  }

  // ---- order + persistence ----
  function orderedCodes() {
    var tiles = Array.prototype.slice.call(document.querySelectorAll('#buttons-grid .btn-tile[data-code]'))
      .filter(function (t) { return !inAllGrid(t); });
    var n = tiles.length;
    var result = new Array(n), ok = true;
    var byGrid = [];
    tiles.forEach(function (t) {
      var g = t.closest('.grid');
      var entry = null;
      for (var i = 0; i < byGrid.length; i++) { if (byGrid[i].grid === g) { entry = byGrid[i]; break; } }
      if (!entry) { entry = { grid: g, tiles: [] }; byGrid.push(entry); }
      entry.tiles.push(t);
    });
    byGrid.forEach(function (entry) {
      var slots = entry.tiles.map(function (t) { return parseInt(t.dataset.pos, 10); });
      if (slots.some(isNaN)) { ok = false; return; }
      slots.sort(function (a, b) { return a - b; });
      entry.tiles.forEach(function (t, i) {
        var slot = slots[i];
        if (slot < 0 || slot >= n || result[slot] !== undefined) { ok = false; return; }
        result[slot] = t.dataset.code;
      });
    });
    for (var i = 0; ok && i < n; i++) { if (result[i] === undefined) ok = false; }
    if (!ok) {
      // A tile without a usable data-pos (shouldn't happen -- every render
      // sets it): fall back to plain DOM order. Still a complete list of
      // every code, just grouped by category in the Designer afterwards.
      return tiles.map(function (t) { return t.dataset.code; });
    }
    return result;
  }
  // After a persisted reorder each .grid's tiles own the same slot SET
  // but in a new order -- re-deal so data-pos stays exact (see the header
  // for why even a stale one would still have been harmless).
  function refreshPositions() {
    var seen = [];
    Array.prototype.forEach.call(document.querySelectorAll('#buttons-grid .btn-tile[data-code]'), function (t) {
      if (inAllGrid(t)) return;
      var g = t.closest('.grid');
      if (seen.indexOf(g) !== -1) return;
      seen.push(g);
      var tiles = Array.prototype.slice.call(g.querySelectorAll(':scope > .tile-cell > .btn-tile[data-code]'));
      var slots = tiles.map(function (x) { return parseInt(x.dataset.pos, 10); });
      if (slots.some(isNaN)) return;
      slots.sort(function (a, b) { return a - b; });
      tiles.forEach(function (x, i) { x.dataset.pos = String(slots[i]); });
    });
  }
  function showAlert(text, kind) {
    var box = document.getElementById('pos-alert');
    if (!box) return;
    // A generic network failure must not replace a visible outcome-unknown message.
    if (!text && kind === 'network' && box.dataset.sticky === '1' && !box.hidden) return;
    delete box.dataset.sticky; // an explicit new message replaces the sticky one (ut-docs#5298)
    var msg = text || (kind === 'network' ? box.dataset.msgNetwork : box.dataset.msgServer);
    box.hidden = false;
    var span = box.querySelector('.notice-text');
    if (span) span.textContent = msg || '';
  }
  function refetchGrid() {
    // buttons.html's root listens for this on body and re-renders itself
    // from the server's (now authoritative) order.
    if (window.htmx) window.htmx.trigger(document.body, 'buttons-changed');
  }
  function persistOrder() {
    // ut-docs#2534: the all_filter_chips mode has no quick-button grid, only
    // the All grid, which saves its own way.
    var ag = allGrid();
    if (ag) return persistAllGrid(ag);
    var codes = orderedCodes();
    if (!codes.length) return Promise.resolve();
    // ut-docs#2312 (found during that card's own merge with this one):
    // /api/buttons/reorder gates on catalog_management (checkOrElevate) --
    // a plain fetch can't tell a real 200 success apart from a 200 carrying
    // the elevation-prompt HTML (needsElevation), so it would have treated
    // "manager approval needed" as success, called refreshPositions(), and
    // left the reorder silently unpersisted with no way for a cashier to
    // ever see the PIN prompt. window.utPostWithElevation (below) is the
    // established raw-fetch counterpart of the htmx OOB-swap dialog flow
    // every other checkOrElevate site gets for free -- buttons_admin.html's
    // own persistOrder uses the identical pattern for the Designer's
    // reorder, which hits this same route. A real success or a real
    // failure both resolve below; a needs-PIN response opens the dialog
    // itself and is handled internally, never reaching onDone until the
    // dialog's own retry resolves it.
    var fd = new FormData();
    codes.forEach(function (c) { fd.append('codes', c); });
    return postReorder(fd, refreshPositions);
  }
  // ut-docs#2534: the All grid under a category chip saves ITS tiles, in DOM
  // order, as scope=subset -- the server re-deals them into the global slots
  // they hold (ButtonStore.UpdateOrderSubset). Only the loaded page is
  // posted; the rest of the category keeps its slots. Plain All never moves
  // a tile, so there is nothing to save there.
  function persistAllGrid(ag) {
    if (!allGridFiltered()) return Promise.resolve();
    var codes = Array.prototype.map.call(ag.querySelectorAll(':scope > .tile-cell > .btn-tile[data-code]'), function (t) { return t.dataset.code; });
    if (!codes.length) return Promise.resolve();
    var fd = new FormData();
    fd.append('scope', 'subset');
    codes.forEach(function (c) { fd.append('codes', c); });
    return postReorder(fd, function () {});
  }
  // ut-docs#2534 review: every reorder save is bracketed for
  // sell-screen-watch.js -- it moves sell_screen_version, and the route
  // answers with the new value (X-UT-Sell-Version), which the watcher then
  // takes as already on screen: this DOM shows exactly what was saved. Left
  // unreported, the watcher's next poll re-rendered the grid as if another
  // till had changed it, dropping an all_filter_chips category chip back to
  // plain All. A failed or cancelled save only releases the hold (its own
  // refetchGrid() re-renders anyway).
  function postReorder(fd, onSaved) { return postButtons('/api/buttons/reorder', fd, onSaved); }
  // ut-docs#2465: /api/buttons/recategorize answers the same way (204 +
  // X-UT-Sell-Version, the PIN prompt for a cashier), so it shares this.
  function postButtons(url, fd, onSaved) {
    var watch = window.utSellScreenWatch;
    var saved = (watch && typeof watch.ownWrite === 'function') ? watch.ownWrite() : function () {};
    return new Promise(function (resolve, reject) {
      window.utPostWithElevation(url, fd, function (res) {
        if (res.ok) { saved(res.headers.get('X-UT-Sell-Version')); onSaved(); resolve(); return; }
        res.text().then(function (text) {
          showAlert((text || '').trim(), 'server');
          refetchGrid(); // the DOM shows an order that never took -- reload it
        }).then(resolve, resolve);
      }, function () {
        // Dialog cancelled: nothing was persisted -- reload so the DOM
        // matches the real, unsaved order rather than the dragged-to
        // one it's still showing.
        refetchGrid();
        resolve();
      }).then(resolve, reject);
    }).catch(function () {
      showAlert('', 'network');
      refetchGrid();
    }).then(function () { saved(null); });
  }

  // ---- long-press ----
  function clearHold() {
    if (hold) { clearTimeout(hold.timer); hold = null; }
  }
  document.addEventListener('pointerdown', function (e) {
    // A new gesture: a refused hold's trailing click (ut-docs#4418) is not
    // coming any more -- released off the tile, the browser sends none.
    eatLockClick = false;
    if (!grid()) return;
    if (e.button !== undefined && e.button !== 0) return; // right-click: see contextmenu below
    if (badgeFor(e.target)) return; // a badge tap is that badge's own action, never a hold or a drag
    var tile = tileFor(e.target);
    if (!tile) {
      // Outside the grid (basket, nav rail, ...) while editing: leave the
      // mode -- except the Done bar, whose own button does that on click. A
      // pointerdown INSIDE the grid but between tiles (a header, a gap) is
      // neither an exit nor a hold. ut-docs#2698: nor is anything in
      // stayInEdit() -- switching category (so another category's greyed
      // tiles can be reached) and the sale-screen search (so a removed item
      // can be added back) are part of editing now.
      if (active && !(e.target.closest && (e.target.closest('#buttons-grid') || e.target.closest('.jiggle-bar') || stayInEdit(e.target)))) exit();
      return;
    }
    if (active) { if (canMove(tile)) startDrag(e, tile); return; }
    clearHold();
    // ut-docs#4370: in translate mode a long press opens the key panel
    // (translate-mode.js); it must not also arm edit mode.
    if (translateModeOn()) return;
    var h = { pointerId: e.pointerId, x: e.clientX, y: e.clientY, tile: tile };
    h.timer = setTimeout(function () {
      hold = null;
      if (mainTillLocked()) { eatLockClick = true; refuseLocked(); return; }
      if (navigator.vibrate) navigator.vibrate(15);
      enter();
      // The finger is still down on this tile: let the very same gesture
      // continue straight into a drag (iOS does exactly this), so a hold-
      // and-slide reorders in one motion instead of hold, lift, press again.
      // ut-docs#2534: not in the plain All grid, which is edit-only.
      if (canMove(tile)) startDrag({ pointerId: h.pointerId, clientX: h.x, clientY: h.y, preventDefault: function () {} }, tile);
    }, HOLD_MS);
    hold = h;
  });
  document.addEventListener('pointermove', function (e) {
    if (hold && e.pointerId === hold.pointerId &&
        (Math.abs(e.clientX - hold.x) > MOVE_CANCEL_PX || Math.abs(e.clientY - hold.y) > MOVE_CANCEL_PX)) {
      clearHold();
    }
    onDragMove(e);
  });
  document.addEventListener('pointerup', function (e) {
    if (hold && e.pointerId === hold.pointerId) clearHold();
    endDrag(e);
    // The trailing click (if any) is dispatched before this timeout runs.
    if (eatLockClick) setTimeout(function () { eatLockClick = false; }, 0);
  });
  document.addEventListener('pointercancel', function (e) {
    if (hold && e.pointerId === hold.pointerId) clearHold();
    endDrag(e);
    eatLockClick = false;
  });
  document.addEventListener('contextmenu', function (e) {
    var tile = tileFor(e.target);
    if (!tile) return;
    if (translateModeOn() && !active) return; // ut-docs#4370: see pointerdown
    e.preventDefault(); // desktop right-click, and Android's own long-press-to-contextmenu
    clearHold();
    if (!active && mainTillLocked()) { eatLockClick = true; refuseLocked(); return; }
    if (!active) enter();
  });

  // Capture phase, deliberately: must run BEFORE the tile's own bubbling
  // hx-trigger="click" handler sees the same click. Eats the hold's
  // trailing click, taps on jiggling tiles, and keyboard activation alike.
  // ut-docs#2698: a search RESULT tile too -- while editing, a tap on a
  // result must not ring it up; its own "Add to quick buttons" action (a
  // sibling, not a .btn-tile) is how a result is used in edit mode.
  document.addEventListener('click', function (e) {
    if (eatLockClick && e.detail !== 0 && tileFor(e.target)) {
      eatLockClick = false;
      e.preventDefault(); e.stopPropagation(); e.stopImmediatePropagation();
      return;
    }
    if (!active) return;
    var result = e.target.closest ? e.target.closest('#search-results .btn-tile') : null;
    if (!tileFor(e.target) && !result) return;
    e.preventDefault(); e.stopPropagation(); e.stopImmediatePropagation();
  }, true);

  // ---- drag ----
  function startDrag(e, tile) {
    if (drag) return;
    e.preventDefault(); // no text selection / native image drag under the finger
    // Offsets are measured against the CELL, never the tile: the tile
    // carries the jiggle rotation and, once .dragging, a scale, both of
    // which skew its own rect; the cell is never transformed and the tile
    // fills it exactly in edit mode (app.css).
    var rect = tile.parentElement.getBoundingClientRect();
    drag = {
      tile: tile, cell: tile.parentElement, pointerId: e.pointerId,
      offX: e.clientX - rect.left, offY: e.clientY - rect.top, moved: false,
      // ut-docs#2465 review: where the cell started and whether an unsaved
      // reorder was already pending, so a drop onto a category tab can undo
      // the shuffles the tile caused on its way to the tab bar.
      home: tile.parentElement.parentElement, homeNext: tile.parentElement.nextSibling, dirtyBefore: dirty
    };
    capture();
  }
  // Pointer capture is a nicety here (keeps moves coming when the finger
  // wanders off the grid or out of the window), NOT what ends the drag:
  // unlike tables.html's node, the dragged cell is moved in the DOM on
  // every reorder, and that momentary detach makes the browser drop the
  // capture (lostpointercapture) -- ending the drag on it, as tables.html
  // does, killed every drag after its first crossing (found by the e2e
  // spec: [A,B,C] dragged past C ended as [B,A,C]). So the drag ends only
  // on pointerup/pointercancel, both delegated on document and delivered
  // whether or not a capture is in effect, and capture is simply
  // re-acquired after each DOM move (the pointer is still active, so the
  // browser allows it).
  function capture() {
    if (!drag || !drag.tile.setPointerCapture) return;
    try { drag.tile.setPointerCapture(drag.pointerId); } catch (err) { /* keep dragging uncaptured */ }
  }
  function positionDragged(x, y) {
    var rect = drag.cell.getBoundingClientRect();
    var dx = x - drag.offX - rect.left, dy = y - drag.offY - rect.top;
    // ut-docs#2465: over a category tab the tile shrinks toward the finger
    // (and fades a little) so the tab it would move to, and its drop-target
    // outline, stay visible instead of being covered by a full-size tile.
    drag.tile.style.transformOrigin = drag.dropTab ? (drag.offX + 'px ' + drag.offY + 'px') : '';
    drag.tile.style.opacity = drag.dropTab ? '.75' : '';
    drag.tile.style.transform = 'translate(' + dx + 'px,' + dy + 'px) scale(' + (drag.dropTab ? '.4' : '1.06') + ')';
  }
  function onDragMove(e) {
    if (!drag || e.pointerId !== drag.pointerId) return;
    var x = e.clientX, y = e.clientY;
    if (!drag.moved) {
      var r = drag.cell.getBoundingClientRect();
      if (Math.abs(x - drag.offX - r.left) < DRAG_START_PX && Math.abs(y - drag.offY - r.top) < DRAG_START_PX) return;
      drag.moved = true;
      drag.tile.classList.add('dragging');
    }
    // ut-docs#2465: over the tab bar the drag is aiming at a category, not
    // a slot -- light up the tab it would move to, and never reorder there.
    setDropTarget(dropTabAt(x, y, drag.tile));
    if (!drag.dropTab && !overTabBar(x, y)) reorderAt(x, y);
    positionDragged(x, y);
    edgeScroll(y);
  }
  // Move the dragged cell before/after the sibling cell under the pointer
  // once the pointer has crossed that sibling's midpoint along the reading
  // direction (a later sibling: past its centre toward the inline-end; an
  // earlier one: past its centre toward the inline-start).
  function reorderAt(x, y) {
    var cell = drag.cell, gridEl = cell.parentElement;
    if (!gridEl) return;
    var cells = visibleCells(gridEl);
    var from = cells.indexOf(cell);
    if (from === -1) return;
    var rtl = isRTL(gridEl);
    for (var i = 0; i < cells.length; i++) {
      var s = cells[i];
      if (s === cell) continue;
      var r = s.getBoundingClientRect();
      if (x < r.left || x > r.right || y < r.top || y > r.bottom) continue;
      var midX = r.left + r.width / 2;
      var towardEnd = rtl ? x < midX : x > midX;
      var later = i > from;
      if (later && towardEnd) { moveCell(cells, cell, function () { s.after(cell); }); }
      else if (!later && !towardEnd) { moveCell(cells, cell, function () { s.before(cell); }); }
      return;
    }
  }
  // FLIP on the sibling CELLS (the tile buttons carry the jiggle animation
  // on transform, which would override a FLIP transform set on them).
  function moveCell(cells, cell, domMove) {
    var before = cells.filter(function (c) { return c !== cell; }).map(function (c) { return { c: c, r: c.getBoundingClientRect() }; });
    domMove();
    dirty = true;
    if (drag && drag.cell === cell) capture();
    // ADR-0119: no FLIP slide under reduced motion or the Light effects
    // level -- the cells just land in their new places.
    if (window.UT && typeof window.UT.motionOff === 'function' && window.UT.motionOff()) return;
    before.forEach(function (b) {
      var r2 = b.c.getBoundingClientRect();
      var dx = b.r.left - r2.left, dy = b.r.top - r2.top;
      if (!dx && !dy) return;
      var c = b.c;
      c.classList.remove('shuffling');
      c.style.transform = 'translate(' + dx + 'px,' + dy + 'px)';
      void c.offsetWidth; // commit the start frame before transitioning
      c.classList.add('shuffling');
      c.style.transform = '';
      c.addEventListener('transitionend', function done() { c.classList.remove('shuffling'); c.removeEventListener('transitionend', done); });
    });
  }
  function edgeScroll(y) {
    var sc = drag.tile.closest('.products');
    if (!sc) return;
    var r = sc.getBoundingClientRect();
    if (y < r.top + EDGE_SCROLL_PX) sc.scrollTop -= EDGE_SCROLL_STEP;
    else if (y > r.bottom - EDGE_SCROLL_PX) sc.scrollTop += EDGE_SCROLL_STEP;
  }
  function endDrag(e) {
    if (!drag || (e && e.pointerId !== undefined && e.pointerId !== drag.pointerId)) return;
    var d = drag; drag = null;
    var dropTab = d.dropTab || null;
    if (dropTab) dropTab.classList.remove('tile-drop-target');
    d.tile.classList.remove('dragging');
    d.tile.style.transform = '';
    d.tile.style.transformOrigin = '';
    d.tile.style.opacity = '';
    if (d.tile.hasPointerCapture && d.tile.hasPointerCapture(d.pointerId)) {
      try { d.tile.releasePointerCapture(d.pointerId); } catch (err) { /* already released */ }
    }
    // ut-docs#2465: released over another category's tab -- move the item
    // there. Only a real release (pointerup), never a cancel or exit().
    if (dropTab && d.moved && e && e.type === 'pointerup' && dropTab.isConnected) {
      // Crossing sibling tiles on the way to the tab bar reshuffled this
      // grid; that was travel, not an intended reorder -- put the cell back
      // and keep only a reorder that was pending before this drag.
      if (d.home && d.cell.parentElement === d.home) {
        d.home.insertBefore(d.cell, (d.homeNext && d.homeNext.parentElement === d.home) ? d.homeNext : null);
        dirty = d.dirtyBefore;
      }
      moveToCategory(d.tile.getAttribute('data-item-id') || '', dropTab.getAttribute('data-tab-id') || '');
    }
  }

  // ---- keyboard: Escape exits; ArrowLeft/ArrowRight on a focused tile
  // moves it one place among its visible siblings (DOM step flipped under
  // RTL, same convention as buttons.html's focusTab), so the reorder the
  // retired sheet offered by keyboard (Move earlier/later) is still there.
  document.addEventListener('keydown', function (e) {
    if (!active) return;
    // ut-docs#5275: a confirm / PIN prompt (dialog[data-ut-prompt]) raised
    // by an edit-mode action owns the keyboard: Escape cancels the prompt
    // (base.html), never edit mode underneath it.
    if (document.querySelector('dialog[data-ut-prompt][open]')) return;
    // ut-docs#2465: inside the Move to category dialog, Escape closes the
    // dialog (focus back on the badge), never edit mode; Tab stays in it.
    if (moveDialog() && moveDialog().open && e.target.closest && e.target.closest('#tile-move-dialog')) {
      if (e.key === 'Escape') { e.preventDefault(); closeMoveDialog(true); }
      else if (e.key === 'Tab') trapMoveTab(e);
      return;
    }
    // ut-docs#2698: Escape in the search box closes the search (its own
    // handler), not edit mode as well.
    if (e.key === 'Escape' && e.target.closest && e.target.closest('#products-search')) return;
    if (e.key === 'Escape') { e.preventDefault(); exit(); return; }
    if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
    var tile = tileFor(e.target);
    if (!tile || !canMove(tile)) return;
    e.preventDefault();
    var cell = tile.parentElement, gridEl = cell.parentElement;
    var cells = visibleCells(gridEl);
    var i = cells.indexOf(cell);
    var step = (e.key === 'ArrowRight') ? 1 : -1;
    if (isRTL(gridEl)) step = -step;
    var target = cells[i + step];
    if (i === -1 || !target) return;
    moveCell(cells, cell, function () { if (step > 0) target.after(cell); else target.before(cell); });
    tile.focus();
  });

  document.addEventListener('click', function (e) {
    var btn = e.target.closest ? e.target.closest('.jiggle-bar .jiggle-done') : null;
    if (btn) exit();
  });

  // ut-docs#2465: the Move to category badge opens the shared dialog; a
  // choice there posts the move, Cancel closes it. The badge is a sibling of
  // the tile, so the capture-phase tile-click swallow above never eats it.
  document.addEventListener('click', function (e) {
    if (!e.target.closest) return;
    var badge = e.target.closest('#buttons-grid .tile-badge-move');
    if (badge && badgeFor(badge)) {
      e.preventDefault();
      if (!active) return;
      openMoveDialog(badge);
      return;
    }
    if (e.target.closest('#tile-move-dialog .tile-move-cancel')) { closeMoveDialog(true); return; }
    var opt = e.target.closest('#tile-move-dialog .tile-move-option');
    if (opt && moveCtx) {
      var ctx = moveCtx;
      closeMoveDialog(false);
      focusDoneAfterSettle = true;
      moveToCategory(ctx.itemId, opt.getAttribute('data-move-cat') || '');
    }
  });
  // A native close (the scrim tap, data-ut-scrim-dismiss) skips
  // closeMoveDialog -- forget the tile and give focus back to its badge.
  document.addEventListener('close', function (e) {
    if (e.target !== moveDialog() || !moveCtx) return;
    var ctx = moveCtx;
    moveCtx = null;
    var a = document.activeElement;
    if ((!a || a === document.body) && ctx.badge.isConnected) ctx.badge.focus();
  }, true);

  // The edit badge is a plain <a href> into the catalog: following it tears
  // this document down, which would silently discard an unsaved reorder --
  // the same hazard the two htmx hooks below already close for the remove
  // badge and for a grid refetch, and the one member of that family a
  // navigation (not an htmx request) takes. Found by independent review,
  // 2026-09-17: drag a tile, then tap the pencil instead of Done, and the
  // drag was lost with ZERO reorder POSTs. Persist first, then navigate.
  // Not in the capture-phase swallow above -- that one is scoped to tiles
  // and must never eat a badge's own click.
  document.addEventListener('click', function (e) {
    var edit = e.target.closest ? e.target.closest('#buttons-grid .tile-badge-edit') : null;
    if (!edit || !badgeFor(edit) || !active || !dirty) return;
    var href = edit.getAttribute('href');
    if (!href) return;
    e.preventDefault();
    dirty = false;
    // Navigate even if the POST failed: persistOrder() surfaces its own
    // error and never rejects, so this resolves either way.
    persistOrder().then(function () { window.location.href = href; });
  });

  // ut-docs#2534: a chip tap while editing stays in the mode (stayInEdit) and
  // swaps the All grid to another category -- a pending move in the current
  // one is saved FIRST: the click is held here (capture phase, before htmx's
  // hx-get and Alpine's @click see it), the order posted, and the click
  // replayed once it settled, so the new page is rendered from the saved
  // order. dirty is already false on the replay, so it passes straight on.
  document.addEventListener('click', function (e) {
    if (!active || !dirty) return;
    var chip = e.target.closest ? e.target.closest('#browsing-category-chips .chip') : null;
    if (!chip) return;
    e.preventDefault(); e.stopPropagation(); e.stopImmediatePropagation();
    dirty = false;
    persistOrder().then(function () { if (chip.isConnected) chip.click(); });
  }, true);

  // ---- htmx interplay ----
  // The remove badge's own hx-confirm/hx-post: if a drag is still
  // unsaved, confirm first (the same question, asked in the same till
  // dialog -- till-confirm.js, ut-docs#5524 -- either way), then persist the order, THEN let htmx issue
  // the remove -- its buttons-changed refresh re-renders the grid from the
  // server, which would otherwise silently drop the unsaved reorder.
  document.body.addEventListener('htmx:confirm', function (e) {
    var elt = e.detail && e.detail.elt;
    if (!elt || !elt.classList || !elt.classList.contains('tile-badge-remove')) return;
    if (!dirty) return; // nothing pending: htmx's own confirm + request as usual
    e.preventDefault();
    var q = e.detail.question;
    var ask = (q && window.UT && window.UT.confirm && document.getElementById('ut-confirm'))
      ? window.UT.confirm(q, {
        opener: elt,
        // Same labels as the till-confirm.js handler gives this opener (ut-docs#6117).
        tone: (elt.closest('[data-confirm-tone]') || elt).getAttribute('data-confirm-tone') === 'neutral' ? 'neutral' : 'danger',
        ok: (elt.closest('[data-confirm-ok]') || elt).getAttribute('data-confirm-ok') || '',
        dismiss: (elt.closest('[data-confirm-dismiss]') || elt).getAttribute('data-confirm-dismiss') || ''
      })
      : Promise.resolve(!q || window.confirm(q)); // native-confirm:allow script/shell missing: native fallback (ut-docs#5524)
    ask.then(function (ok) {
      if (!ok) return; // Cancel: the reorder stays dirty, the tile stays
      dirty = false;
      persistOrder().then(function () { e.detail.issueRequest(true); });
    });
  });
  // Any OTHER refetch of the grid root while a reorder is unsaved (a
  // modifiers-changed from elsewhere): persist first, then re-trigger it.
  document.body.addEventListener('htmx:beforeRequest', function (e) {
    var elt = e.detail && e.detail.elt;
    if (!active || !dirty || !elt || !elt.matches || !elt.matches('.products[hx-get="/ui/buttons"]')) return;
    e.preventDefault();
    dirty = false;
    persistOrder().then(refetchGrid);
  });
  // The grid root outerHTML-swaps itself on buttons-changed (a Remove from
  // inside the mode does exactly that): the fresh render has no
  // .jiggle-mode class and a hidden bar, so put the mode back -- iOS keeps
  // jiggling after a delete too. Idempotent, so any settle is fine.
  // ut-docs#2989: a swap that kept the grid (tiles added into it) still
  // needs badges on its new cells, so materialise either way -- including a
  // chip's or load-more's swap into the All grid (ut-docs#2534).
  document.body.addEventListener('htmx:afterSettle', function () {
    if (!active || !grid()) return;
    if (!grid().classList.contains('jiggle-mode')) enter();
    else { materialiseBadges(); syncAllGridMovable(); syncRecat(); }
    // ut-docs#2465: after a move from the dialog the tile is gone from this
    // tab -- land keyboard focus on Done (the bar is the live region)
    // rather than letting it fall to <body>.
    if (focusDoneAfterSettle) {
      focusDoneAfterSettle = false;
      var done = document.querySelector('.products-finder .jiggle-bar .jiggle-done');
      if (done) done.focus();
    }
  });
})();

// utPostWithElevation (ut-docs#794): a raw-fetch equivalent of the
// checkOrElevate/elevation_prompt.html dialog (elevation.go, ut-docs#557)
// for the handful of endpoints that can't be driven by htmx at all —
// specifically POST /api/reports/eod/range and POST
// /api/reports/archive/export, both of which trigger a browser file
// download via a Content-Disposition response header, something htmx has
// no way to do (it swaps response bodies as HTML). Every OTHER
// checkOrElevate site is a normal hx-post button/form, so the dialog's own
// OOB swap (hx-swap-oob="true" into the shared #elevation-modal
// placeholder, web/ui/layouts/base.html) is handled by htmx automatically
// — this helper exists ONLY for the sites that bypass htmx (settings resets,
// EOD range/archive export, postButtons).
//
// url/params: the endpoint and its (non-PIN) form fields, exactly what
// would otherwise go straight into a fetch() body.
// onDone(response): called once with the FINAL response — a real success
// or a real error, never another elevation prompt (that case is handled
// internally, recursively). Any dialog this call opened is already closed
// by the time onDone runs, so onDone never needs to close it itself.
// onCancel(): optional — called if the user dismisses the dialog (Cancel,
// or any other way it closes) before a terminal response was ever reached,
// so the caller can undo whatever "request in flight" UI state (disabled
// button, spinner text) it set before calling this. Exactly one of
// onDone / onCancel fires. While the PIN retry is in flight the form carries
// .htmx-request + aria-busy and its buttons are disabled (#5291, mirroring
// #5288), so Cancel/Escape are inert; a close by any other path mid-flight
// defers to the response: a terminal answer goes to onDone, a re-prompt to
// onCancel, and the closed dialog is never re-opened.
//
// Outcome contract (ut-docs#5298). The returned promise settles when the
// whole flow ends, and exactly one of these happens:
//  - onDone(r) runs: the promise resolves with onDone's result, or rejects
//    (untagged) if onDone throws or rejects.
//  - The operator cancels: onCancel() runs, the promise resolves undefined.
//  - A NETWORK failure on either leg (fetch itself rejected, or no response
//    within window.utPromptTimeoutMs(), default 30 s, ut-docs#5335, unless the URL
//    is a utIsUnboundedPath path, ut-docs#5454; the timer
//    is cleared before onDone so body reads are unbounded): neither
//    callback runs, any open dialog is closed, and the promise rejects with
//    the fetch error tagged e.utNetworkError = true. The action may or may
//    not have run, so it is never reported as a cancel; callers show
//    window.utElevationErrorText(e) from their existing .catch. Nothing is
//    retried or replayed. When the leg's own timer fired, the error is also
//    tagged e.utTimeout = true (ut-docs#5484) and utElevationErrorText
//    returns the "did not reply in time" text (common.error.outcome_timeout,
//    as the htmx path does, #5463); other network failures keep the
//    outcome-unknown text.
//
// Detecting "this response IS the elevation prompt" (vs. a real
// success/error): renderElevationPrompt explicitly sets Content-Type:
// text/html for exactly this reason (elevation.go) — a real success here
// always carries Content-Disposition: attachment, and a real error is
// http.Error's text/plain, so text/html is unambiguous.
window.utPostWithElevation = function (url, params, onDone, onCancel) {
 return new Promise(function (resolveAll, rejectAll) {
  var openDialog = null;
  var finished = false; // true once close() was called for it (we closed it ourselves)
  var ended = false; // exactly one of onDone / onCancel / network failure ever happens (#5291, #5298)
  function cancelOnce() { if (ended) return; ended = true; if (onCancel) onCancel(); resolveAll(); }
  function failOnce(e) { if (ended) return; ended = true; rejectAll(e); }
  function doneOnce(r) {
    if (ended) return;
    ended = true;
    var p;
    try { p = onDone(r); } catch (err) { rejectAll(err); return; }
    Promise.resolve(p).then(resolveAll, rejectAll);
  }
  function close() {
    finished = true;
    if (!openDialog) return;
    try { openDialog.close(); } catch (e) { /* already closed */ }
    openDialog = null;
  }
  function showDialog(html) {
    var wrap = document.createElement('div');
    wrap.innerHTML = html;
    var dialog = wrap.querySelector('#elevation-modal');
    if (!dialog) return false; // shouldn't happen — server always renders it on needsElevation
    // Defensive: keeps htmx from processing this manually-inserted
    // instance if anything ever calls htmx.process() on an ancestor later
    // — every htmx-DRIVEN checkOrElevate site still needs its own hx-post
    // form processed normally, so this only touches the one instance we
    // insert by hand here, never the shared template itself.
    dialog.setAttribute('hx-disable', '');
    var old = document.getElementById('elevation-modal');
    if (old) old.replaceWith(dialog); else document.body.appendChild(dialog);
    openDialog = dialog;
    if (typeof dialog.show === 'function') dialog.show();
    var form = dialog.querySelector('form');
    // Fires on Cancel (elevation_prompt.html's button calls
    // this.closest('dialog').close()) and on our own close() above — the
    // `finished` guard means it's a no-op in the latter case, so this is
    // purely the "user backed out" signal. Closed mid-flight by some other
    // path: the response decides (a terminal answer still reaches onDone).
    dialog.addEventListener('close', function () {
      if (finished) return;
      if (form && form.classList.contains('htmx-request')) return;
      cancelOnce();
    }, { once: true });
    if (form) {
      // ut-docs#5291: this form is not htmx-driven, so mark the retry in
      // flight ourselves — the same .htmx-request class, aria-busy and
      // disabled buttons #5288 relies on (base.html Escape, inline-actions
      // closeDialog), so Cancel/Escape are inert while it runs.
      var busyBtns = [];
      var setBusy = function (on) {
        if (on) {
          form.classList.add('htmx-request');
          form.setAttribute('aria-busy', 'true');
          busyBtns = Array.prototype.filter.call(
            dialog.querySelectorAll('button:not([data-osk-toggle])'),
            function (b) { return !b.disabled; });
          busyBtns.forEach(function (b) { b.disabled = true; });
        } else {
          form.classList.remove('htmx-request');
          form.removeAttribute('aria-busy');
          busyBtns.forEach(function (b) { b.disabled = false; });
          busyBtns = [];
        }
      };
      form.addEventListener('submit', function (ev) {
        ev.preventDefault();
        if (form.classList.contains('htmx-request')) return; // like hx-sync="this:drop"
        setBusy(true);
        // The retry's own promise chain is otherwise disconnected from
        // the first send (this listener fires later, asynchronously), so
        // its failure is routed to the returned promise here. A network
        // failure rejects it tagged (outcome unknown, ut-docs#5298); any
        // other failure keeps releasing the caller as a cancel.
        send(new FormData(form), function () { setBusy(false); }).catch(function (e) {
          setBusy(false);
          if (window.console) console.error('utPostWithElevation: retry failed', e);
          close();
          if (e && e.utNetworkError) failOnce(e); else cancelOnce();
        });
      });
    }
    return true;
  }
  function send(bodyParams, settle) {
    var body = new URLSearchParams();
    if (bodyParams instanceof FormData) {
      bodyParams.forEach(function (v, k) { body.append(k, v); });
    } else {
      Object.keys(bodyParams || {}).forEach(function (k) { body.append(k, bodyParams[k]); });
    }
    // ut-docs#5335: per-leg timer, started here so the PIN retry's clock
    // starts at the PIN submit. No AbortController (old WebView): no timeout.
    var ctl = (typeof AbortController === 'function') ? new AbortController() : null;
    var timer = null, timedOut = false;
    function stopTimer() { if (timer !== null) { clearTimeout(timer); timer = null; } }
    function tagNet(e) {
      stopTimer();
      if (e && typeof e === 'object') { e.utNetworkError = true; if (timedOut) e.utTimeout = true; throw e; }
      var n = new Error(String(e));
      n.utNetworkError = true;
      if (timedOut) n.utTimeout = true;
      throw n;
    }
    if (ctl && !window.utIsUnboundedPath(url)) timer = setTimeout(function () { timer = null; timedOut = true; ctl.abort(); }, window.utPromptTimeoutMs());
    var sent = fetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: body.toString(),
      signal: ctl ? ctl.signal : undefined
    });
    if (window.UT && UT.during) UT.during('', sent); // the shared "in progress" window (working.js)
    return sent.catch(function (e) {
      // ut-docs#5298: only fetch()'s own rejection is a network failure
      // (an abort from the #5335 timer included).
      tagNet(e);
    }).then(function (r) {
      if (timedOut) { var t = new Error('timeout'); t.utNetworkError = true; t.utTimeout = true; throw t; }
      // Clear the busy state before every outcome (close, re-prompt,
      // redirect) — on the re-prompt branch only once its body is read, so
      // a second tap can't start a parallel retry in the gap (#5291 review).
      var cd0 = r.headers.get('Content-Disposition') || '';
      var ct0 = r.headers.get('Content-Type') || '';
      var isPrompt = r.status !== 401 && cd0.indexOf('attachment') === -1 && ct0.indexOf('text/html') !== -1;
      if (settle && !isPrompt) settle();
      // ut-docs#2157: the auth middleware's non-htmx 401 (session expired)
      // answers with Content-Type: application/json, never text/html, so it
      // falls straight past the elevation-dialog branch below into
      // onDone(r) — and every caller here (settings.html's customer-erase/
      // cleanup-catalog, reports_tab_eod.html) then parses that body and
      // renders its {code,message} error OBJECT directly, showing the
      // literal string "[object Object]" instead of a way back to sign in.
      // One fix here covers every utPostWithElevation caller.
      if (r.status === 401) { stopTimer(); close(); ended = true; resolveAll(); window.location.href = '/login'; return; }
      var cd = r.headers.get('Content-Disposition') || '';
      var ct = r.headers.get('Content-Type') || '';
      if (cd.indexOf('attachment') === -1 && ct.indexOf('text/html') !== -1) {
        // Read the body ONLY here, and only decide what to do with it
        // afterward — never also hand `r` to onDone from this branch (its
        // body is already consumed by the time showDialog resolves).
        // The timer keeps running across this small body read (#5335).
        return r.text().catch(tagNet).then(function (html) {
          stopTimer();
          if (settle) settle();
          // A re-prompt means the action was NOT done. If the operator's
          // dialog was closed — or removed/replaced by another prompt — by
          // some other path meanwhile, never re-open it.
          if (openDialog && (!openDialog.open || !openDialog.isConnected)) { close(); cancelOnce(); return; }
          if (!showDialog(html)) {
            close();
            // Nothing left to show the caller — this genuinely shouldn't
            // happen (the server always renders the dialog on
            // needsElevation), so surface it AND release the caller's UI
            // state the same way a cancelled dialog would, rather than
            // leaving a disabled button stuck forever.
            if (window.console) console.error('utPostWithElevation: elevation response had no #elevation-modal', html);
            cancelOnce();
          }
        });
      }
      // Cleared BEFORE onDone: a caller's own body read (export blob) must
      // never be aborted by the prompt timeout (#5335).
      stopTimer();
      close();
      doneOnce(r);
    });
  }
  send(params).catch(function (e) {
    close();
    if (e && e.utNetworkError) failOnce(e);
    else if (!ended) { ended = true; rejectAll(e); }
  });
 });
};

// ut-docs#5298: the translated "may not have completed" text (pos_alert.html data attr).
window.utOutcomeUnknownText = function () {
  var b = document.getElementById('pos-alert');
  return (b && b.dataset.msgOutcomeUnknown) || '';
};
// ut-docs#5484: the translated "did not reply in time" text; falls back to
// the outcome-unknown text, as the htmx path does (#5463).
window.utOutcomeTimeoutText = function () {
  var b = document.getElementById('pos-alert');
  return (b && b.dataset.msgOutcomeTimeout) || window.utOutcomeUnknownText();
};
// For a utPostWithElevation .catch: the timeout text when the leg's timer
// fired (e.utTimeout), the outcome-unknown text for any other network
// failure, else e unchanged.
window.utElevationErrorText = function (e) {
  if (e && e.utTimeout) return window.utOutcomeTimeoutText() || e;
  return (e && e.utNetworkError && window.utOutcomeUnknownText()) || e;
};

// ut-docs#2024 (moved here by ut-docs#2173): toggles the two fade classes
// app.css's ::before/::after pseudo-elements key off, for any horizontally-
// scrollable .tab-bar. Math.abs() on scrollLeft (rather than comparing
// against 0/scrollWidth directly) is what makes this correct for BOTH
// scroll-origin conventions at once — Chromium/Firefox/Safari all use "0 at
// the reading start, growing toward the reading end" for LTR and the
// mirrored "0 at the reading start, going NEGATIVE toward the reading end"
// for RTL (verified live, 360px, `dir="fa"`: `el.scrollLeft` ranges from 0
// to -(scrollWidth-clientWidth), never positive) — so a plain
// `scrollLeft > 0` check silently never fires for RTL. No overflow at all
// (fits within its box) clears both classes rather than leaving a stale
// fade from a wider viewport.
//
// Originally a local `function tabBarFade(el)` inside catalog.html's own
// inline script (the catalog item-form tab strip, ≤700px only). ut-docs#2173
// added a second call site — the sale screen's always-single-row category
// strip (index.html) — and the scroll-origin handling above is subtle
// enough that it must not be duplicated, so it moved here once. catalog.html
// keeps a same-named local wrapper that delegates to this, so its own
// comments/call sites didn't need to change. ut-docs#2307 removed index.html's
// own call site again: that strip no longer scrolls at all (a category tab
// that doesn't fit is hidden behind a trailing "..." button instead of
// fading off-screen), so this is back down to catalog.html's one caller —
// left here, not deleted, since nothing about ITS own tab strip changed.
window.utTabBarFade = function (el) {
  if (!el) return;
  var max = el.scrollWidth - el.clientWidth;
  if (max <= 1) {
    el.classList.remove('tab-bar--fade-start', 'tab-bar--fade-end');
    return;
  }
  var pos = Math.abs(el.scrollLeft);
  el.classList.toggle('tab-bar--fade-start', pos > 1);
  el.classList.toggle('tab-bar--fade-end', pos < max - 1);
};

// ut-docs#2223: after every in-page htmx swap, replay a short opacity ease
// on the swapped-in region (app.css's .ut-swap-fx/@keyframes ut-swap-in) —
// zero latency: no swap delay, no settle-timing dependency, ut-docs#239's
// defaultSettleDelay:0 stays untouched. Compositor-only (opacity); restarts
// on the next swap (interrupting, never queuing); skipped entirely under
// prefers-reduced-motion or the Light effects level (UT.motionOff, ADR-0119).
//
// Which element to animate — verified against the actual vendored
// web/public/vendor/htmx.min.js (1.9.12), not assumed:
// `evt.detail.target` is the element htmx resolved as the swap target
// BEFORE the swap ran. For an "innerHTML"-style swap (the default) that
// element is never removed, so it's still the right, live node afterward.
// But for `hx-swap="outerHTML"` (e.g. #basket) htmx's internal outerHTML
// handler (`Ie()` in the minified source) inserts the new content, drops
// the OLD node from its own settle-info list, and only THEN removes the
// old node from the document — `detail.target` is never repointed at the
// replacement, so by the time "htmx:afterSwap" fires it's a DETACHED
// element (`!isConnected`). Confirmed by tracing `Ie`/`ce`/`Mr` in
// htmx.min.js: `ce()` (the event dispatcher) sets `detail.elt` to whatever
// node the event is actually dispatched ON, which for outerHTML IS the
// live replacement — so that's the fallback once `target.isConnected` is
// false. A same-id lookup is tried first since it's the simplest correct
// answer for the common case (the replacement partial keeps the same root
// id, e.g. basket.html's `id="basket"`).
(function () {
  var mq = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)');
  // ADR-0119: UT.motionOff() (ut-motion.js) is reduced motion OR
  // the Light effects level; the bare media query is only the fallback for
  // a page outside base.html that loads this file without it.
  var PANES = ['items-panel', 'admin-panel', 'manual-panel'];
  function motionOff() {
    return (window.UT && typeof window.UT.motionOff === 'function') ? window.UT.motionOff() : !!(mq && mq.matches);
  }
  // afterSETTLE, not afterSwap (independent review + tester trace,
  // 2026-09-16): for an id-matched target (every outerHTML swap here, e.g.
  // #basket) htmx's settle step clones the OLD element's attributes onto
  // the new one and then restores the new ones -- overwriting `class`. It
  // runs synchronously right after htmx:afterSwap (settleDelay is 0), so a
  // class added in afterSwap was wiped before the first frame: the
  // animation never ran once, and a MutationObserver-based test still saw
  // the transient add and passed. afterSettle fires after that restore,
  // in the same tick -- still zero added latency.
  document.addEventListener('htmx:afterSettle', function (evt) {
    if (motionOff()) return;
    var d = evt.detail || {};
    // Only a swap the OPERATOR caused gets the ease (independent review,
    // 2026-09-16): htmx fires afterSwap identically for `hx-trigger="load"`
    // and `every Ns` polls — the orders list, the customer-facing counter
    // display, the floor plan, and the rail's sync/fiscal/diagnostics chips
    // all re-swap on a timer with unchanged content, and would otherwise
    // dim to 55% and fade back every 15–30 s (inside the rail the card says
    // must read as fixed). htmx 1.9.12 sets requestConfig.triggeringEvent
    // to the DOM event that issued the request (click/submit/keyup/custom
    // events like `buttons-changed from:body`) and leaves it undefined for
    // load/every/htmx.ajax-without-event — exactly the split we want.
    var rc = d.requestConfig;
    if (!rc || !rc.triggeringEvent) return;
    // ADR-0098: a boosted page navigation swaps #ut-page under its own
    // same-document View Transition (the ADR-0097/ADR-0118 root push) -- one motion,
    // not the slide plus this ease on top.
    if (rc.boosted && d.target && d.target.id === 'ut-page') return;
    // `hx-swap="none"` swaps nothing, but htmx still fires afterSwap on the
    // target (its issuing element for every one of the ~45 such sites,
    // e.g. whole settings forms and the catalog delete button) — no
    // content changed, so no ease.
    var issuer = d.elt;
    var swapOwner = issuer && issuer.closest ? issuer.closest('[hx-swap]') : null;
    if (swapOwner && swapOwner.getAttribute('hx-swap') === 'none') return;
    var t = d.target;
    if (t && !t.isConnected) {
      t = (t.id && document.getElementById(t.id)) || d.elt;
    }
    if (!t || !t.classList || t === document.body || t === document.documentElement) return;
    // ADR-0122 §4 (ut-docs#2943): the rail-driven tree panes (same
    // allowlist as the X-UT-Page-Title listener above) are master-detail
    // navigation, not a live update -- the swapped pane zooms out of the
    // tapped tree item instead of the generic opacity ease.
    // Only an activation zooms (a tree tap, a submitted form): a
    // debounced `input`/`change` swap into a pane (the /help search box)
    // keeps the generic ease -- a zoom per keystroke would be noise
    // (ut-docs#2943 review).
    var how = rc.triggeringEvent.type;
    // ut-docs#2988: the rail's response also carries an out-of-band swap
    // of #items-rail (itemsnav.WriteRailOOB), which settles too. htmx
    // fires one "htmx:afterSettle" per settled element but hands every one
    // of them the SAME shared `detail` object (traced in the vendored
    // htmx.min.js: the settle step does `oe(n.elts, function(e){ ...
    // ce(e, "htmx:afterSettle", u) })` -- `u` is one object reused across
    // the loop), so `d.target`/`t` reads as the pane for the OOB rail's
    // settle too. `evt.target` is what THIS event actually fired on --
    // only when that is the pane itself is this a real activation. The
    // OOB duplicate still returns here (never falls through to the
    // generic ease below), it just skips zoomPane.
    if (PANES.indexOf(t.id) !== -1 && (how === 'click' || how === 'submit')) {
      if (evt.target === t) zoomPane(t);
      return;
    }
    // Restart only when an ease is still running (a second swap inside
    // 150 ms) — the forced reflow is not free on the sale screen's basket.
    if (t.classList.contains('ut-swap-fx')) { t.classList.remove('ut-swap-fx'); void t.offsetWidth; }
    t.classList.add('ut-swap-fx');
  });
  document.addEventListener('animationend', function (e) {
    if (e.animationName === 'ut-swap-in' && e.target && e.target.classList) {
      e.target.classList.remove('ut-swap-fx');
    }
  });
  // A pane about to be swapped again finishes its running zoom first
  // (ADR-0122 §4), so the next zoom measures the pane's real box.
  document.addEventListener('htmx:beforeSwap', function (evt) {
    var t = evt.detail && evt.detail.target;
    if (t && PANES.indexOf(t.id) !== -1 && window.UT && UT.finishZooms) UT.finishZooms();
  });

  // ADR-0122 §1/§4: grow the swapped pane from the tapped tree item's box
  // (UT.takeOrigin(), recorded on pointerdown before the request) to its
  // own box with the Web Animations API -- no View Transition, no snapshot,
  // the same in WebView2, Android WebView and WebKitGTK. Uniform scale plus
  // translation (so RTL needs nothing), transform and opacity only, from
  // opacity 0.4, never blank. The transform is TRANSIENT (fill 'none') and
  // registered with UT.trackZoom, so a tap, a popup opening (ut-motion.js's
  // dialog wrapper) or the next pane swap finish() it: a position:fixed
  // dialog inside the pane is never shown inside a transformed ancestor
  // (the #2338 hazard). A pane that settles with a dialog already open
  // gets no zoom at all. Callers have already checked motionOff().
  function zoomPane(el) {
    if (!el.animate || !window.UT || !UT.takeOrigin) return;
    var o = UT.takeOrigin();
    if (el.querySelector('dialog[open]')) return;
    var box = el.getBoundingClientRect();
    if (!box.width || !box.height) return;
    var vw = window.innerWidth, vh = window.innerHeight;
    // ut-docs#2988: Catalog (a real item list) and Inventory (several
    // cards) routinely make the pane far taller than the viewport, so
    // `box`'s centre sits below the fold. `vis` is `box` clipped to the
    // viewport -- what a shop owner can actually see growing -- and the
    // zoom is anchored on ITS centre V. (The window only: a pane inside
    // its own clipping scroller would need that ancestor's box too; none
    // of the three panes is one today.)
    var visLeft = Math.max(box.left, 0);
    var visTop = Math.max(box.top, 0);
    var visRight = Math.min(box.right, vw);
    var visBottom = Math.min(box.bottom, vh);
    var visW = visRight - visLeft;
    var visH = visBottom - visTop;
    if (visW <= 0 || visH <= 0) return; // no part of the pane is on screen
    var r = o && o.rect;
    // No origin, or one that is zero-sized or off screen: the bottom
    // centre of the viewport (ADR-0122 §2).
    if (!r || !r.width || !r.height || r.left + r.width <= 0 || r.top + r.height <= 0 || r.left >= vw || r.top >= vh) {
      r = { left: vw / 2, top: vh, width: 0, height: 0 };
    }
    var s = Math.min(1, Math.max(0.1, r.width / visW));
    // ut-docs#3010: transform-origin is pinned inline, in px, at V (set
    // once, static -- ADR-0122's transform+opacity rule holds), so a pane
    // that grows or shrinks mid-zoom (Inventory's hx-trigger=load cards)
    // cannot move the anchor, as the default 50%/50% origin would. With
    // `translate(d) scale(s)` about V a point P maps to V + d + s(P - V),
    // so V itself lands on the origin centre O when d = O - V.
    var Vx = visLeft + visW / 2, Vy = visTop + visH / 2;
    var Ox = r.left + r.width / 2, Oy = r.top + r.height / 2;
    var dx = Ox - Vx;
    var dy = Oy - Vy;
    var ms = parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--ut-zoom-small-ms')) || 300;
    var anim = null;
    // Only the latest zoom on this pane clears the origin: an earlier zoom
    // finished by htmx:beforeSwap dispatches its 'finish' event a frame
    // later, after this call has set the new origin (ut-docs#3010 review).
    var clear = function () { if (el.utZoomAnim === anim) { el.style.transformOrigin = ''; el.utZoomAnim = null; } };
    try {
      el.style.transformOrigin = (Vx - box.left) + 'px ' + (Vy - box.top) + 'px';
      anim = el.animate([
        { transform: 'translate(' + dx + 'px, ' + dy + 'px) scale(' + s + ')', opacity: 0.4 },
        { transform: 'none', opacity: 1 }
      ], { duration: ms, easing: 'cubic-bezier(.32, .72, 0, 1)', fill: 'none' });
      // Cleared on finish AND cancel (finishZooms/cancel paths); nothing persists.
      el.utZoomAnim = anim;
      anim.addEventListener('finish', clear);
      anim.addEventListener('cancel', clear);
      UT.trackZoom(anim);
    } catch (e) { el.utZoomAnim = null; el.style.transformOrigin = ''; /* motion only -- the pane is already in place */ }
  }
  // ut-docs#7449: the Settings tree and category tiles (settings.html) grow
  // their pane with this same function while display.effects_zoom_extended
  // is on -- one implementation, never a second.
  window.UT = window.UT || {};
  UT.zoomPane = function (el) { if (el && !motionOff()) zoomPane(el); };
})();

// ut-docs#2282: WHEN/WHERE the sale screen asks the cashier dine-in or
// takeaway is a shop setting (Settings → Dine-in/takeaway prompt) with
// three placements -- "top" (today's always-visible toggle, unchanged, the
// default) needs nothing from this file at all. "before_item" and
// "at_pay" both gate on the SAME two pieces of live state, read fresh on
// every check rather than cached, since either can change under this
// script between checks (a #basket swap, a settings change on another
// tab):
//   - <body data-order-type-prompt-mode> (base.html/httpx.InitOrderTypePromptMode)
//     -- WHICH placement is configured. Lives on <body>, not #basket,
//     because it never changes basket-to-basket and #basket gets replaced
//     wholesale (outerHTML) on nearly every action; <body> is the one
//     element that survives every swap.
//   - #basket's data-lines-count/data-order-type-chosen (basket.html) --
//     is the basket empty, and has the cashier already answered THIS sale.
//
// Both gated actions (an item add, the Pay button) are things the cashier
// is already IN THE MIDDLE of doing when the gate fires, so the modal must
// not lose that action -- it must ANSWER, then CONTINUE it, not just answer
// and leave the cashier to repeat the tap.
//
// The item-add case is an htmx request that hasn't been SENT
// yet when the gate fires -- htmx's own htmx:confirm event (fired before
// every request, cancelable) hands back evt.detail.issueRequest, which
// looks tailor-made for "defer, then resume": a closure over the
// already-built request, invokable at any later time. It is NOT used here
// on purpose (tried first, and it real-bug-found itself out): htmx
// resolves hx-target to a concrete DOM node BEFORE htmx:confirm fires, not
// lazily at delivery time. The choice buttons below POST to
// /api/pos/order-type against that SAME #basket first and swap it
// (outerHTML) -- so by the time issueRequest() finally runs, its captured
// target is the ORIGINAL, now-detached #basket node. The deferred
// request's response really does land, but swapping into a detached node
// has NO VISIBLE EFFECT -- exactly ut-docs#1337's failure mode, self-
// inflicted here by deferring across a #basket swap instead of racing two
// live requests. htmx.ajax(verb, path, {target: '#basket', values: ...})
// below is the fix: target is a SELECTOR, re-resolved fresh against the
// CURRENT #basket at the moment it actually runs. Values are read via
// htmx.values(elt, 'post') rather than a {source: elt} option -- tried
// first, and NOT equivalent: source only affects whose hx-headers/
// hx-swap-oob context applies, it does not itself walk elt's own form
// fields/hx-vals/hx-include the way a real trigger's value-gathering does,
// which silently posted an empty body (confirmed live: the item never
// landed, no error either). htmx.values(elt, verb) is the same resolved
// value bag a real trigger on elt would have sent.
//
// at_pay's OTHER entry point, the main Pay button, is a plain onclick
// (posOpenPayment below), not an htmx request at all -- there is no
// request object to defer or replay, so its own resume is simply "open
// #payment-overlay once the modal is answered".
(function () {
  function promptMode() {
    return (document.body && document.body.dataset.orderTypePromptMode) || 'top';
  }
  function basketEmpty() {
    var b = document.getElementById('basket');
    return !b || b.dataset.linesCount === '0' || !b.dataset.linesCount;
  }
  function orderTypeChosen() {
    var b = document.getElementById('basket');
    return !!b && b.dataset.orderTypeChosen === 'true';
  }

  // ut-docs#2371: `dismissedThisSale` tracks whether the CURRENT sale's
  // load-time/sale-start prompt (maybePromptAtSaleStart below) was closed
  // WITHOUT a choice (Cancel, Escape) -- while true, that particular nag
  // is suppressed for the rest of this sale, but it never disables the
  // per-item/per-Pay GATES above and below, which still fire on their own
  // triggers regardless of this flag. Reset to false whenever a genuine
  // sale boundary is crossed (a choice is made, /api/pos/reset or
  // /api/pos/tender goes out, or the basket is observed non-empty/
  // already-answered -- see maybePromptAtSaleStart and the
  // htmx:beforeRequest listener below).
  var dismissedThisSale = false;
  // Sits alongside window.posOrderTypePromptResolve: true once the
  // CURRENTLY open prompt's Dine-in/Takeaway button has actually run its
  // resolve callback, checked by the close-event listener below to tell a
  // real choice apart from Cancel/Escape/any other close with no choice.
  var choiceMade = false;

  // Opens #order-type-prompt-modal and calls onChosen() once a real choice
  // is made (the modal's own Dine-in/Takeaway buttons set
  // window.posOrderTypePromptResolve before closing themselves, per
  // index.html's hx-on::after-request). Tapping Cancel just closes the
  // dialog -- onChosen is never called, so the gated action (item add /
  // Pay) simply does not happen, same as the cashier never having tapped
  // it. No modal in the DOM (a page that doesn't carry the sale screen's
  // markup) is a same-tick passthrough, never a stuck gate.
  //
  // ut-docs#2097: .show(), never .showModal(). ut-docs#2371 had made this
  // a real top-layer modal (backdropped, nothing behind it tappable, never
  // under #modifier-modal); a showModal() dialog also makes the status bar
  // and Lock inert, which the product owner ruled out for every till
  // dialog. The same guarantees now come from the non-modal pattern:
  // base.html's #ut-scrim blocks taps on the sale screen, app.css's fixed
  // frame paints it above #modifier-modal, and its data-ut-escape-close
  // (index.html) keeps Escape. The already-open guard stays: the prompt
  // can open unprompted at sale start (maybePromptAtSaleStart), so a
  // caller racing that with its own gate re-arms the resolve (its action
  // is the one to continue) and skips only the open call.
  function showOrderTypePromptModal(onChosen) {
    var modal = document.getElementById('order-type-prompt-modal');
    // ut-docs#3632: "off" (a shop with no eat-in) never asks -- the modal
    // isn't even rendered then, but a stale DOM must not ask either.
    if (!modal || promptMode() === 'off') { onChosen(); return; }
    choiceMade = false;
    // Arm the resolve BEFORE the already-open guard below (independent
    // review, ut-docs#2371): the prompt now opens unprompted at sale start,
    // and a wedge/camera scan arriving while it is open still reaches the
    // item gate (app.js's window-level keydown buffer submits the scan form
    // regardless of focus). That gate has already cancelled the scan's own
    // request, so if this call bailed without re-arming, the scan would be
    // silently dropped and the cashier's eventual choice would resume the
    // sale-start no-op instead -- "scan first, look at the screen second"
    // is the common sequence, so the LATEST intercepted action is the one a
    // choice must continue. Only the open call itself is skipped.
    window.posOrderTypePromptResolve = function () {
      window.posOrderTypePromptResolve = null;
      choiceMade = true;
      dismissedThisSale = false;
      onChosen();
    };
    if (!modal.open) modal.show();
  }

  // ut-docs#2371: a close WITHOUT a choice (Cancel's onclick, or Escape --
  // ut-motion.js's shared data-ut-escape-close handler since ut-docs#2097)
  // behaves like Cancel for the rest of THIS sale -- suppress the
  // sale-start nag, without touching the per-item/per-Pay gates. `close`
  // does not bubble, so this has to be a capturing document-level
  // listener rather than the usual delegation this file uses elsewhere.
  // Piggybacks the SAME listener to also re-run maybePromptAtSaleStart on
  // every dialog close in the app (trigger (3) below) -- ordering matters:
  // the dismissed-flag update above must happen before that re-check, or
  // a Cancel could see its own stale flag and immediately reopen itself;
  // one listener, run top-to-bottom, is the simplest way to guarantee it.
  document.addEventListener('close', function (evt) {
    if (evt.target && evt.target.id === 'order-type-prompt-modal' && !choiceMade) {
      dismissedThisSale = true;
    }
    maybePromptAtSaleStart();
  }, true);

  // ut-docs#2371: the "before_item" placement's OTHER failure mode -- the
  // prompt never fired at the START of a sale, only lazily on the first
  // add, so a cashier assembling a dine-in order behind the counter (no
  // item added yet) never saw it at all until they scanned something.
  // Fires on every plausible "a new, empty, unanswered basket is now
  // showing" moment; each one is listed on its own registration below so
  // it's obvious which real user action it corresponds to. Cheap by
  // design -- every one of these can fire many times a shift for reasons
  // that have nothing to do with this prompt (a settings save, an
  // unrelated dialog closing), so the function itself does the real
  // filtering and bails in one line the moment any condition doesn't
  // hold.
  function maybePromptAtSaleStart() {
    // The sell screen renders #basket inline (ut-docs#3000), but falls back
    // to a PLACEHOLDER basket (index.html: <div class="basket"
    // hx-get="/ui/basket" hx-trigger="load">) when that render fails, which
    // only becomes #basket, with its data-lines-count/data-order-type-chosen
    // bridge, once that load swap lands. Until then there is nothing to
    // read -- basketEmpty() would answer "empty" for a basket that hasn't
    // arrived, and a prompt opened on that guess stays open even when the
    // real basket then says the choice was already made (found by the
    // Tester's driven run: answer, reload, prompt back). The load swap's
    // own htmx:afterSettle re-runs this once the real basket is in.
    var basket = document.getElementById('basket');
    if (!basket || !('linesCount' in basket.dataset)) return;
    // A non-empty or already-answered basket means a sale is genuinely in
    // progress -- the NEXT time this observes an empty, unanswered basket
    // it's a new sale, so the previous sale's dismissal no longer applies.
    if (!basketEmpty() || orderTypeChosen()) { dismissedThisSale = false; return; }
    if (promptMode() !== 'before_item' || dismissedThisSale) return;
    var modal = document.getElementById('order-type-prompt-modal');
    if (!modal || modal.open) return;
    // Never stack this over another already-open dialog -- the payment
    // overlay showing change due/a receipt, the hold dialog, the modifier
    // or category picker, an admin PIN prompt... none of those should
    // grow this prompt on top of them. The close-event trigger (above)
    // is what catches the sale-start moment once whichever dialog this
    // deferred behind actually closes.
    if (document.querySelector('dialog[open]')) return;
    showOrderTypePromptModal(function () {});
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', maybePromptAtSaleStart);
  } else {
    maybePromptAtSaleStart();
  }
  // Covers every #basket outerHTML swap (New Sale from any of its three
  // buttons, a post-tender reset, New Customer) and a boosted #ut-page
  // navigation onto the sell screen -- maybePromptAtSaleStart itself
  // decides whether any of that actually left an empty, unanswered
  // basket worth asking about.
  document.addEventListener('htmx:afterSettle', function () { maybePromptAtSaleStart(); });
  // /api/pos/reset and /api/pos/tender are sale boundaries the owner
  // explicitly wants New Sale (and the next sale after a tender) to re-ask on, even if
  // this same sale's prompt was dismissed earlier -- reset the flag here,
  // on beforeRequest, not on afterRequest: with this app's global
  // defaultSettleDelay:0 (base.html), the swap+settle for these two
  // requests' own #basket outerHTML response -- and therefore the
  // htmx:afterSettle-driven maybePromptAtSaleStart re-check above, and
  // (for the New Sale buttons that live inside #payment-overlay) that
  // button's own hx-on::after-request closing the overlay and firing the
  // close-event trigger above -- all run to completion BEFORE
  // htmx:afterRequest fires (confirmed against web/public/vendor/
  // htmx.min.js's b.onload: it calls the response handler, which settles
  // synchronously at settleDelay 0, before ever triggering
  // "htmx:afterRequest"). Resetting on afterRequest would run AFTER all
  // of that had already re-checked the still-stale flag and skipped
  // re-prompting.
  document.body.addEventListener('htmx:beforeRequest', function (evt) {
    var d = evt.detail || {};
    var p = (d.pathInfo && d.pathInfo.requestPath) || (d.requestConfig && d.requestConfig.path) || '';
    if (p === '/api/pos/tender') dismissedThisSale = false;
  });
  // ut-docs#5416: New sale on a priced basket first answers with a manager-PIN
  // prompt and clears nothing, so the flag resets only once the clear has
  // actually happened. beforeSwap runs ahead of the swap and settle, same as
  // the ordering above relies on; the approved retry posts here too.
  document.body.addEventListener('htmx:beforeSwap', function (evt) {
    var d = evt.detail || {};
    var p = (d.pathInfo && d.pathInfo.requestPath) || (d.requestConfig && d.requestConfig.path) || '';
    if (p !== '/api/pos/reset') return;
    var x = d.xhr;
    if (!x || x.status < 200 || x.status >= 300) return;
    if (x.getResponseHeader('X-UT-Response') === 'elevation-prompt') return;
    dismissedThisSale = false;
  });
  // The approved retry is submitted from the elevation dialog's own form, so
  // the New sale buttons' close:payment-overlay never runs (#1386 regression).
  // Closed on afterRequest, i.e. after the swap and settle, so a response that
  // carried an error toast keeps the overlay open (#1624) -- the same
  // no-error-toast gate as inline-actions.js.
  document.body.addEventListener('htmx:afterRequest', function (evt) {
    var d = evt.detail || {};
    var p = (d.pathInfo && d.pathInfo.requestPath) || (d.requestConfig && d.requestConfig.path) || '';
    if (p !== '/api/pos/reset') return;
    var x = d.xhr;
    if (!x || x.status < 200 || x.status >= 300) return;
    if (x.getResponseHeader('X-UT-Response') === 'elevation-prompt') return;
    var t = document.getElementById('toast-message');
    if (t && t.classList.contains('error')) return;
    var ov = document.getElementById('payment-overlay');
    if (ov && ov.open) ov.close();
  });

  // "before_item": intercept the very first item landing in an empty
  // basket. Matched by REQUEST PATH, not by the triggering element, so
  // every item-add surface is covered with one listener -- the manual
  // scan-row form, every catalog tile button, the modifier picker's
  // "Add to basket" submit, and the suggestions strip all POST to one of
  // these same two endpoints (web/ui/pages/index.html, buttons.html,
  // modifier_picker.html, suggestions.html) -- PLUS (ut-docs#2371) a
  // modifier/variant tile's OWN hx-get that opens the picker in the first
  // place (buttons.html's "product-tile" define, ~line 658; the same
  // tile inside the category-tiles popup's #category-items-modal body,
  // and any other surface, are covered for free since this listener is
  // delegated on document.body). Before ut-docs#2371 the prompt only ever
  // fired on the picker's own "Add to basket" submit (scan-with-modifiers
  // below), by which point the picker was already open -- and since it
  // opened with .show(), the prompt opened UNDERNEATH it, unreachable.
  // Gating the picker's OWN open means a modifier/variant item now asks
  // BEFORE the picker ever appears, same as a plain tile. scan-with-
  // modifiers stays wired below purely as a fallback for any path that
  // still reaches it with the gate not yet resolved -- now that the
  // prompt is itself a real top-layer modal, it stacks ABOVE #modifier-
  // modal even if that happens, so it can no longer lock the picker shut
  // the way ut-docs#2371's bug report described.
  document.body.addEventListener('htmx:confirm', function (evt) {
    if (evt.defaultPrevented) return; // ut-docs#6909: the tender gate already refused it
    var path = evt.detail.path || '';
    var isItemAdd = path === '/api/pos/scan' || path === '/api/pos/scan-with-modifiers';
    var isModifierOpen = path.indexOf('/ui/pos/modifiers') === 0;
    if ((!isItemAdd && !isModifierOpen) || promptMode() !== 'before_item' || !basketEmpty() || orderTypeChosen()) return;
    evt.preventDefault();
    var elt = evt.detail.elt;
    if (isModifierOpen) {
      // The path already carries ?item=&code= (buttons.html's hx-get) --
      // htmx.values(elt, 'get') is deliberately NOT passed here, so
      // nothing gets double-appended onto the query string. Re-run the
      // exact GET the tile itself would have issued, then open the
      // picker exactly the way the tile's delegated afterRequest opener does.
      showOrderTypePromptModal(function () {
        // ut-docs#2525: a stale tile's GET is retargeted onto #basket, which
        // leaves the (closed) picker holding the PREVIOUS item's markup --
        // empty it first so the innerHTML check below can't open that.
        var prev = document.getElementById('modifier-modal');
        if (prev && !prev.open) prev.innerHTML = '';
        htmx.ajax('get', path, { target: '#modifier-modal', swap: 'innerHTML' }).then(function () {
          // htmx 1.9 resolves this promise even when a 4xx swapped nothing
          // -- don't open an empty picker on it (the tile's delegated opener
          // has the same edge; this path just closes it for free).
          var m = document.getElementById('modifier-modal');
          if (m && !m.open && m.innerHTML.trim()) m.show();
        });
      });
      return;
    }
    // Snapshot NOW, not inside the callback below: this same native
    // 'submit' event ALSO reaches this file's own document-level
    // 'submit' listener (ut-docs#1177, registered earlier, further up
    // this file) that unconditionally clears the scan-row's code field a
    // tick later regardless of whether htmx's own request actually goes
    // ahead -- our evt.preventDefault() above only cancels HTMX's
    // pipeline, not that unrelated sibling listener on the same native
    // event. Confirmed live: reading htmx.values(elt, 'post') from inside
    // the onChosen callback below (i.e. after the modal round-trip) came
    // back with code:"" every time, even though the cashier really did
    // type/tap a real value -- the field was already wiped before the
    // modal was even answered.
    var values = htmx.values(elt, 'post');
    showOrderTypePromptModal(function () {
      htmx.ajax('post', path, { target: '#basket', swap: 'outerHTML', values: values });
    });
  });

  // ut-docs#2702: the other "at_pay" entry point, the sale screen's one-tap
  // quick-pay button (a direct hx-post tender intercepted via htmx:confirm
  // here), is gone -- its job moved inside the payment panel, which is only
  // reachable through posOpenPayment() below, so that is now the single
  // "at_pay" gate.
  // Called by index.html's Pay button (data-testid="payment-open") in
  // place of a bare document.getElementById('payment-overlay').show().
  window.posOpenPayment = function () {
    var overlay = document.getElementById('payment-overlay');
    if (!overlay) return;
    if (promptMode() !== 'at_pay' || orderTypeChosen()) { overlay.show(); return; }
    showOrderTypePromptModal(function () { overlay.show(); });
  };
})();

// ut-docs#2762: refresh only the region a successful write changed, instead
// of window.location.reload() (a full-page flash of the whole shell). The
// region is named declaratively: the nearest ancestor of `el` carrying
// data-ut-refresh="<selector>". The current URL is re-fetched as a plain
// page GET (never cached, no HX-Request, so it is the same document a
// reload would get), the matching element is lifted out of it and swapped
// in place, then handed to htmx.process so its forms work again. The
// triggering action's own message (el, or el's hx-target) is carried over,
// so a "✓ Saved" confirmation survives the swap. Anything unexpected (no
// host, a non-2xx such as an expired session, the region missing from the
// response, a network error) falls back to the old full reload — never
// worse than before. A host inside a lazy fragment carries
// data-ut-refresh-url (the fragment's own URL) so the fresh copy comes from
// the fragment, not from the whole page.
(function () {
  var UT = window.UT = window.UT || {};
  // ut-docs#2788: name the fallback in the till log (UT.reload lives in
  // base.html's head script; guarded because this file is separate).
  function fallbackReload() {
    if (window.UT && UT.reload) UT.reload('refresh-region-fallback'); else window.location.reload();
  }
  UT.refreshRegion = function (el) {
    var host = null;
    try {
      if (typeof el === 'string') el = document.querySelector(el);
      host = el && el.closest ? el.closest('[data-ut-refresh]') : null;
    } catch (e) { host = null; }
    var sel = host && host.getAttribute('data-ut-refresh');
    var cur = sel && document.querySelector(sel);
    if (!cur || !window.fetch || !window.DOMParser) { fallbackReload(); return Promise.resolve(false); }
    // Only the triggering action's own message is carried over (el itself,
    // or el's hx-target): a stale hint or refusal in ANOTHER row is dropped,
    // exactly as a reload dropped it.
    var keep = {};
    var msg = null;
    try {
      msg = el.id && el.matches('[aria-live]') ? el
        : (el.getAttribute && el.getAttribute('hx-target') ? document.querySelector(el.getAttribute('hx-target')) : null);
    } catch (e) { msg = null; }
    if (msg && msg.id && cur.contains(msg) && msg.innerHTML.trim()) keep[msg.id] = msg.innerHTML;
    // ut-docs#7173: a region inside a lazy Settings fragment names the URL that
    // renders it (data-ut-refresh-url); a page-level region has none and
    // re-fetches the current page, as before.
    var refreshURL = host.getAttribute('data-ut-refresh-url') || (window.location.pathname + window.location.search);
    return fetch(refreshURL, { credentials: 'same-origin', cache: 'no-store' })
      .then(function (r) {
        if (!r.ok) throw new Error('status ' + r.status);
        return r.text();
      })
      .then(function (html) {
        var fresh = new DOMParser().parseFromString(html, 'text/html').querySelector(sel);
        var live = document.querySelector(sel);
        if (!fresh || !live) throw new Error('region missing');
        fresh = document.importNode(fresh, true);
        live.replaceWith(fresh);
        Object.keys(keep).forEach(function (id) {
          var m = document.getElementById(id);
          if (m) m.innerHTML = keep[id];
        });
        if (window.htmx) window.htmx.process(fresh);
        // A page whose own script post-processes the region (catalog.html
        // re-applies its search filter) listens for this; htmx:afterSwap
        // never fires for a swap htmx did not make.
        fresh.dispatchEvent(new CustomEvent('ut:region-refreshed', { bubbles: true }));
        return true;
      })
      .catch(function () { fallbackReload(); return false; });
  };
})();

// utNavDrawer / utPhoneSheet (ut-docs#3059): the phone tier's ☰ drawer and
// basket sheet (app.css <= 480px). Both are body classes, so a boosted
// navigation (base.html resets body to data-shell-classes) closes them.
(function () {
  var body = document.body;

  function toggleBtn() { return document.querySelector('.nav-drawer-toggle'); }
  // Scrim going on/off while the drawer is open re-evaluates the dead rows.
  if (window.MutationObserver) {
    new MutationObserver(function () {
      if (body.classList.contains('nav-drawer-open')) syncDeadRows(true);
    }).observe(document.documentElement, { attributes: true, attributeFilter: ['class'] });
  }
  // ut-docs#6118: over a popup every drawer row but Lock is dead (CSS) and
  // must be dead for screen readers too; cleared on close and scrim-off.
  function syncDeadRows(open) {
    var dead = open && document.documentElement.classList.contains('ut-scrim-on');
    document.querySelectorAll('#nav-drawer a, #nav-drawer button').forEach(function (el) {
      if (dead && !el.closest('.session-lock') && !(el.matches('.btn-power') && document.getElementById('terms-sign-window'))) el.setAttribute('aria-disabled', 'true');
      else el.removeAttribute('aria-disabled');
    });
  }
  function setDrawer(open, restoreFocus) {
    var btn = toggleBtn();
    body.classList.toggle('nav-drawer-open', open);
    if (!open) requestAnimationFrame(measureBar);
    if (open) requestAnimationFrame(measureBar);
    if (btn) {
      btn.setAttribute('aria-expanded', open ? 'true' : 'false');
      btn.setAttribute('aria-label', btn.getAttribute(open ? 'data-label-close' : 'data-label-open') || '');
    }
    syncDeadRows(open);
    if (open) {
      var scrimOn = document.documentElement.classList.contains('ut-scrim-on');
      var lock = scrimOn && document.querySelector('#nav-drawer .session-lock button');
      var first = lock || (scrimOn ? null : document.querySelector('#nav-drawer a, #nav-drawer button'));
      if (first) first.focus();
      if (lock) {
        // Lock is the last row and the status foot overlays the drawer's end:
        // scroll to the end (the drawer's end padding reserves the foot) once
        // measureBar has set that padding.
        requestAnimationFrame(function () { requestAnimationFrame(function () {
          var dr = document.getElementById('nav-drawer');
          if (dr && body.classList.contains('nav-drawer-open')) dr.scrollTop = dr.scrollHeight;
        }); });
      }
    } else if (restoreFocus && btn) {
      btn.focus();
    }
  }

  // The bottom bar's height, so the grid's last row scrolls clear of it.
  // The status row counts as 0 while it is hidden (on the phone sale
  // screen it lives in the ☰ drawer unless there is a problem to show).
  // The chips that keep the status row on the phone sale screen (the same list as the
  // `.statusbar:not(:has(...))` rule in app.css). `:has()` needs Chromium 105 and the
  // on-reader terminal ships 95, where that rule is dropped and the row always covered the
  // pay bar (ut-docs#7093); a class set here does the same on every WebView.
  var SB_PROBLEMS = '.sb-conn.is-offline, .sb-main-till, .sb-cloud-auth:not(.is-selfhealing), .sb-move-pending, .sb-report-archive, .sb-disk-low, .sb-shop-currency, .sb-power, .sb-update.is-stuck';
  function syncSbQuiet(sb) {
    if (sb) sb.classList.toggle('sb-quiet', !sb.querySelector(SB_PROBLEMS));
  }
  function measureBar() {
    watchSb();
    var sb = document.querySelector('.statusbar');
    syncSbQuiet(sb);
    // While the drawer is open the row is its foot, not a bar over the
    // grid: keep the last at-rest value of --phone-sb-h.
    var sh = sb ? sb.getBoundingClientRect().height : 0;
    if (!body.classList.contains('nav-drawer-open')) {
      document.documentElement.style.setProperty('--phone-sb-h', sh + 'px');
    } else {
      // ut-docs#3358: the open drawer reserves the row's real open height
      // (--phone-sb-h is its at-rest height, 0 while hidden) so Lock scrolls
      // clear of it; the statusbar observer keeps this current while open.
      document.documentElement.style.setProperty('--phone-drawer-sb-h', sh + 'px');
    }
    var basket = document.getElementById('basket');
    if (!basket || body.classList.contains('pos-sheet-open')) return;
    var h = basket.getBoundingClientRect().height;
    if (h > 0) document.documentElement.style.setProperty('--phone-bar-h', h + 'px');
  }
  function setSheet(open) {
    body.classList.toggle('pos-sheet-open', open);
    var bar = document.querySelector('.basket-phonebar');
    if (bar) bar.setAttribute('aria-expanded', open ? 'true' : 'false');
    var pc = document.querySelector('.pos-container');
    if (pc) pc.scrollTop = 0;
    if (open) {
      var close = document.querySelector('.basket-sheet-close');
      if (close) close.focus();
    } else {
      measureBar();
      if (bar) bar.focus();
    }
  }

  // ut-docs#6118: a row dead over a popup stays dead for AT activation too.
  // Capture phase: htmx's boosted-link listener sits on the anchor itself.
  document.addEventListener('click', function (e) {
    var t = e.target;
    if (t instanceof Element && t.closest('#nav-drawer [aria-disabled="true"]')) {
      e.preventDefault();
      e.stopImmediatePropagation();
    }
  }, true);

  document.addEventListener('click', function (e) {
    var t = e.target;
    if (!(t instanceof Element)) return;
    if (t.closest('.nav-drawer-toggle')) { setDrawer(!body.classList.contains('nav-drawer-open'), true); return; }
    if (t.closest('.nav-drawer-backdrop')) { setDrawer(false, true); return; }
    // A link navigates, a button (bug report, Lock) opens its own panel:
    // either way the drawer closes. page-zoom (ut-docs#2942) has already
    // taken its tap origin at pointerdown, before this click.
    if (t.closest('#nav-drawer a, #nav-drawer button, .statusbar a') && body.classList.contains('nav-drawer-open')) { setDrawer(false, false); return; }
    if (t.closest('.basket-phonebar')) { setSheet(true); return; }
    if (t.closest('.basket-sheet-close, .tender-back')) { setSheet(false); }
  });

  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Escape') return;
    if (body.classList.contains('nav-drawer-open')) { setDrawer(false, true); e.preventDefault(); return; }
    // A dialog (payment, modifiers) owns Escape while it is open.
    if (body.classList.contains('pos-sheet-open') && !document.querySelector('dialog[open]') &&
        !document.documentElement.classList.contains('ut-scrim-on')) {
      setSheet(false);
      e.preventDefault();
    }
  });

  // Every basket swap: keep the new bar's aria-expanded in step, re-measure.
  // A paid sale swaps in the receipt view (pos_api.go, .receipt-view: paper
  // receipt ask, Print, New customer): the sheet must show it in full, so it
  // opens if needed. Leaving the receipt view for a fresh basket (New
  // customer) is the end of the sale: back to the tiles. Emptying a basket
  // any other way (void, remove) keeps the sheet where the cashier left it.
  var lastWasReceipt = false;
  document.addEventListener('htmx:afterSettle', function (e) {
    var basket = document.getElementById('basket');
    // Status-bar chips (release notes, update) load late and can wrap it
    // to a second row: re-measure after any swap.
    // The nav persists across boosted swaps; the body classes don't.
    var btn = toggleBtn();
    var open = body.classList.contains('nav-drawer-open');
    if (btn && btn.getAttribute('aria-expanded') !== String(open)) {
      btn.setAttribute('aria-expanded', open ? 'true' : 'false');
      btn.setAttribute('aria-label', btn.getAttribute(open ? 'data-label-close' : 'data-label-open') || '');
    }
    if (!basket || !(e.target === basket || (e.target instanceof Element && e.target.contains(basket)))) { measureBar(); return; }
    var isReceipt = basket.classList.contains('receipt-view');
    var bar = basket.querySelector('.basket-phonebar');
    if (isReceipt) {
      if (window.matchMedia('(max-width: 480px)').matches && !body.classList.contains('pos-sheet-open')) setSheet(true);
    } else if (lastWasReceipt && body.classList.contains('pos-sheet-open')) {
      setSheet(false);
    } else {
      if (bar) bar.setAttribute('aria-expanded', body.classList.contains('pos-sheet-open') ? 'true' : 'false');
      measureBar();
    }
    lastWasReceipt = isReceipt;
  });
  window.addEventListener('resize', measureBar);
  // The status row shows, hides and wraps on its own (the network light
  // going offline, a chip loading late): follow it. A boosted navigation
  // replaces #ut-page, status bar included, so watchSb (called from every
  // measureBar, i.e. every afterSettle) moves the observer to the new row;
  // offline, the polls that would settle fail, so online/offline measure too.
  var sbRO = window.ResizeObserver ? new ResizeObserver(function () { measureBar(); }) : null;
  var sbWatched = null;
  var sbMO = window.MutationObserver ? new MutationObserver(function () { measureBar(); }) : null;
  function watchSb() {
    if (!sbRO && !window.MutationObserver) return;
    var sb = document.querySelector('.statusbar');
    if (sb === sbWatched) return;
    if (sbWatched && sbRO) sbRO.unobserve(sbWatched);
    if (sbMO) sbMO.disconnect();
    sbWatched = sb;
    if (sb && sbRO) sbRO.observe(sb);
    // A hidden row has no size, so the ResizeObserver cannot see a chip arrive in it.
    if (sb && sbMO) sbMO.observe(sb, { childList: true, subtree: true, attributes: true, attributeFilter: ['class'] });
  }
  function measureNextFrame() { requestAnimationFrame(measureBar); }
  window.addEventListener('online', measureNextFrame);
  window.addEventListener('offline', measureNextFrame);
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', measureBar);
  } else {
    measureBar();
  }
})();

// utNavBack (ut-docs#3352, ADR-0137): the shell Back in nav.html
// (a.nav-back). Back returns to the page the operator came from: when this
// tab has an in-app page before the current one, a tap is history.back();
// otherwise the link's own href — the page's declared parent
// (uislot.ParentOf) — is followed as a normal boosted link.
//
// "Has an in-app page before this one" is the current history entry's
// index, stamped into history.state.utNav: 0 for the first till entry of a
// visit, +1 for each new entry (pushState — htmx's boosted links and pushed
// panels included —, a #fragment link, a full load from another till page).
// A traverse or reload lands on an entry that already carries its index.
// The last index is kept in sessionStorage so a full-page load (a form's
// redirect) knows where it came from.
(function () {
  var KEY = 'ut.navIdx';
  var mem = null; // sessionStorage can throw (private mode, blocked)
  function saved() {
    try { var v = sessionStorage.getItem(KEY); return v === null ? null : parseInt(v, 10); } catch (e) { return mem; }
  }
  function save(i) {
    mem = i;
    try { sessionStorage.setItem(KEY, String(i)); } catch (e) { /* mem only */ }
  }
  function stamped() {
    var s = history.state;
    return s && typeof s.utNav === 'number' ? s.utNav : null;
  }
  function withIdx(state, i) {
    return Object.assign({}, state && typeof state === 'object' ? state : {}, { utNav: i });
  }
  function next() {
    var i = stamped();
    if (i === null) i = saved();
    return i === null ? 0 : i + 1;
  }
  var replace = history.replaceState, push = history.pushState;
  function stamp(i) {
    save(i);
    try { replace.call(history, withIdx(history.state, i), ''); } catch (e) { /* index stays in storage */ }
  }
  // replaceState always targets the current entry, so its index carries
  // over unless the caller sets one — htmx 1.9 rewrites the OUTGOING entry
  // to {htmx:true} right before every push (saveCurrentPageToHistory).
  history.replaceState = function (state) {
    var i = stamped();
    if (i !== null && (state === null || state === undefined || (typeof state === 'object' && !('utNav' in state)))) {
      arguments[0] = withIdx(state, i);
    }
    return replace.apply(history, arguments);
  };
  // pushState makes a new entry, one after the current one — htmx's
  // boosted navigation and hx-push-url as much as a page script's own.
  history.pushState = function (state) {
    var i = next();
    if (state === null || state === undefined || typeof state === 'object') arguments[0] = withIdx(state, i);
    var r = push.apply(history, arguments);
    save(i);
    return r;
  };

  // A full load with no index of its own continues the count only when it
  // came from a till page of this tab (a form's redirect, a fallback link):
  // a typed URL, a bookmark or a page of another site starts at 0, so Back
  // can never walk out of the app. Capped by history.length so a
  // location.replace() can't count an entry that isn't there.
  function arrive() {
    var i = stamped();
    if (i !== null) { save(i); return; }
    var prev = saved(), sameOrigin = false;
    try { sameOrigin = !!document.referrer && new URL(document.referrer).origin === location.origin; } catch (e) { /* no referrer */ }
    if (prev === null || !sameOrigin || history.length <= 1) { stamp(0); return; }
    stamp(Math.min(prev + 1, history.length - 1));
  }
  arrive();
  window.addEventListener('pageshow', function (e) { if (e.persisted) arrive(); });
  // A traverse within the document: a stamped entry restores its index; a
  // new #fragment entry (a plain href="#…" link makes no pushState) gets
  // the next one.
  function onEntry() {
    var i = stamped();
    if (i !== null) save(i); else stamp(next());
  }
  window.addEventListener('popstate', onEntry);
  window.addEventListener('hashchange', function () { if (stamped() === null) onEntry(); });

  document.addEventListener('click', function (e) {
    var a = e.target instanceof Element ? e.target.closest('a.nav-back') : null;
    if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var i = stamped();
    if (!(i > 0) || history.length <= 1) return; // nothing in-app behind: follow href
    // Capture phase on document: htmx's boosted handler on the link never
    // sees this tap.
    e.preventDefault();
    e.stopImmediatePropagation();
    var href = a.href, left = false;
    function gone() { left = true; }
    // popstate: a same-document step; beforeunload/pagehide: a
    // cross-document one has started (before its fetch on a slow till).
    window.addEventListener('popstate', gone, { once: true });
    window.addEventListener('beforeunload', gone, { once: true });
    window.addEventListener('pagehide', gone, { once: true });
    history.back();
    // An index that points at nothing (history.back() did nothing) falls
    // back to the parent.
    setTimeout(function () { if (!left) window.location.assign(href); }, 1500);
  }, true);
})();

// Shop type reset page: "Tick all" / "Untick all" for the value checkboxes
// (nothing is ticked until the manager asks; the form still posts only ticks).
document.addEventListener('click', function (e) {
  var b = e.target.closest ? e.target.closest('[data-check-all]') : null;
  if (!b) return;
  var form = b.closest('form');
  if (!form) return;
  var on = b.getAttribute('data-check-all') === '1';
  form.querySelectorAll('input[type="checkbox"][name="apply_values[]"]').forEach(function (c) { c.checked = on; });
});

// Plugin-view time grid (ADR-0121 s7 addendum 2026-12-17): scroll a grid to
// the minute its plugin asked for (data-scroll-to, e.g. now or the first
// booking) once, when it first appears; a grid redrawn by an action keeps
// the scroll position the operator left it at (same minute asked again).
(function () {
  "use strict";
  var last = {};
  function scroll(root) {
    var els = (root || document).querySelectorAll(".tg-scroll[data-scroll-to]");
    for (var i = 0; i < els.length; i++) {
      var el = els[i];
      if (el.dataset.tgScrolled) continue;
      el.dataset.tgScrolled = "1";
      var grid = el.closest(".tg");
      var min = parseInt(grid && grid.style.getPropertyValue("--tg-min"), 10);
      var col = el.querySelector(".tg-col");
      var at = parseInt(el.dataset.scrollTo, 10);
      if (!col || !min || isNaN(at)) continue;
      var key = location.pathname + "|" + at;
      if (last.key === key && typeof last.top === "number") { el.scrollTop = last.top; continue; }
      // Tester round 3: start on a whole hour, with its label clear of the
      // sticky rows (column heads AND the all-day row), never half hidden.
      var head = el.querySelector(".tg-colhead");
      var allday = el.querySelector(".tg-allday");
      var sticky = (head ? head.offsetHeight : 0) + (allday ? allday.offsetHeight : 0);
      var hourAt = Math.floor(at / 60) * 60;
      var px = col.offsetTop + col.clientTop + (col.clientHeight * hourAt) / min - sticky - 14;
      el.scrollTop = Math.max(0, px);
      last = { key: key, top: el.scrollTop };
    }
  }
  document.addEventListener("scroll", function (e) {
    var t = e.target;
    if (t && t.classList && t.classList.contains("tg-scroll") && last.key) last.top = t.scrollTop;
  }, true);
  document.addEventListener("htmx:afterSettle", function (e) { scroll(e.target); });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", function () { scroll(document); });
  else scroll(document);
})();

// Plugin-view number stepper (ADR-0121 s7 addendum 2026-12-17 part C): the
// -/+ buttons change the box by its step, a quick value sets it; both stay
// inside data-pv-min..data-pv-max. The chip of the current value is pressed.
(function () {
  "use strict";
  // ut-docs#9013: a value typed in Arabic or Persian digits counts as typed.
  function typed(box) { return window.utCurrency.latinDigits(box.value.trim()); }
  function mark(field) {
    var box = field.querySelector(".pv-stepper input");
    if (!box) return;
    var bs = field.querySelectorAll(".pv-preset");
    for (var i = 0; i < bs.length; i++) bs[i].setAttribute("aria-pressed", bs[i].getAttribute("data-pv-set") === typed(box) ? "true" : "false");
  }
  function markAll(root) {
    var fs = (root || document).querySelectorAll(".pv-stepper-field");
    for (var i = 0; i < fs.length; i++) mark(fs[i]);
  }
  document.addEventListener("click", function (e) {
    var b = e.target.closest ? e.target.closest("[data-pv-delta],[data-pv-set]") : null;
    if (!b) return;
    var field = b.closest(".pv-stepper-field");
    var w = field && field.querySelector(".pv-stepper");
    var box = w && w.querySelector("input");
    if (!box) return;
    var n, mn = w.getAttribute("data-pv-min"), mx = w.getAttribute("data-pv-max");
    if (b.hasAttribute("data-pv-set")) {
      n = parseInt(b.getAttribute("data-pv-set"), 10);
    } else {
      var cur = parseInt(typed(box), 10);
      if (isNaN(cur)) cur = mn !== null ? parseInt(mn, 10) : 0;
      n = cur + parseInt(b.getAttribute("data-pv-delta"), 10) * (parseInt(w.getAttribute("data-pv-step"), 10) || 1);
    }
    if (isNaN(n)) return;
    if (mn !== null && n < parseInt(mn, 10)) n = parseInt(mn, 10);
    if (mx !== null && n > parseInt(mx, 10)) n = parseInt(mx, 10);
    box.value = String(n);
    mark(field);
    box.dispatchEvent(new Event("change", { bubbles: true }));
  });
  document.addEventListener("input", function (e) {
    var f = e.target.closest ? e.target.closest(".pv-stepper-field") : null;
    if (f) mark(f);
  });
  document.addEventListener("htmx:afterSettle", function (e) { markAll(e.target); });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", function () { markAll(document); });
  else markAll(document);
})();

// Plugin-view time grid, part C: drag a resizable block's bottom grip to
// change its length, snapped to the grid's step (mouse and touch: pointer
// events, touch-action none on the grip only, so the grid still scrolls).
// The new length in minutes is posted with the block's key through the
// grid's hidden .tg-resize-form; Escape or a cancelled pointer puts it back.
// The click that ends a drag never opens the block; a tap that never moved
// does.
(function () {
  "use strict";
  var drag = null;
  function num(el, v) { return parseInt(el.style.getPropertyValue(v), 10); }
  function end(commit) {
    var d = drag;
    drag = null;
    if (!d) return;
    d.block.classList.remove("is-resizing");
    // a tap on the grip that never moved is a tap on the block: it opens
    // (a 15-minute block is mostly grip, so this is how it is opened)
    if (!d.moved) { d.block.style.setProperty("--d", String(d.dur)); return; }
    var swallow = function (e) { e.preventDefault(); e.stopPropagation(); };
    document.addEventListener("click", swallow, true);
    setTimeout(function () { document.removeEventListener("click", swallow, true); }, 400);
    if (!commit || d.len === d.dur) { d.block.style.setProperty("--d", String(d.dur)); return; }
    d.form.querySelector('input[name="_row"]').value = d.block.value || "";
    d.form.querySelector('input[name="minutes"]').value = String(d.len);
    if (d.form.requestSubmit) d.form.requestSubmit(); else d.form.submit();
  }
  document.addEventListener("pointerdown", function (e) {
    var h = e.target.closest ? e.target.closest("[data-tg-resize]") : null;
    if (!h || drag) return;
    var block = h.closest(".tg-block"), sec = block && block.closest(".tg"), col = block && block.closest(".tg-col");
    var form = sec && sec.querySelector(".tg-resize-form");
    var axis = sec ? parseInt(sec.style.getPropertyValue("--tg-min"), 10) : 0;
    var sc = form && col && axis && window.UTTimeGrid ? window.UTTimeGrid.measure(col, axis) : null;
    if (!sc) return;
    e.preventDefault();
    e.stopPropagation();
    var dur = num(block, "--d");
    // same scale as pick and ghost: where the minutes are really drawn
    drag = { block: block, form: form, from: num(block, "--f"), dur: dur, len: dur, axis: axis,
      step: parseInt(sec.style.getPropertyValue("--tg-step"), 10) || 15, ppm: sc.ppm, y: e.clientY, id: e.pointerId };
    try { h.setPointerCapture(e.pointerId); } catch (_) { /* old WebKit */ }
    block.classList.add("is-resizing");
  }, true);
  document.addEventListener("pointermove", function (e) {
    if (!drag || e.pointerId !== drag.id) return;
    e.preventDefault();
    if (Math.abs(e.clientY - drag.y) > 4) drag.moved = true;
    if (!drag.moved) return;
    drag.len = window.UTTimeGrid.resizeLen({ from: drag.from, dur: drag.dur, dy: e.clientY - drag.y, ppm: drag.ppm, step: drag.step, axis: drag.axis });
    drag.block.style.setProperty("--d", String(drag.len));
  }, true);
  document.addEventListener("pointerup", function (e) { if (drag && e.pointerId === drag.id) end(true); }, true);
  document.addEventListener("pointercancel", function (e) { if (drag && e.pointerId === drag.id) end(false); }, true);
  document.addEventListener("keydown", function (e) { if (drag && e.key === "Escape") end(false); });
})();

// Plugin-view time grid, part C: the now line moves with the clock. The
// plugin drew it at the page's time (pill "HH:MM"); every half minute the
// line and the pill move down by the minutes since the grid appeared and the
// pill's clock is advanced. A pill that is not a plain HH:MM clock is left
// where it was drawn (its label could not follow). Past the axis end the
// line is hidden.
(function () {
  "use strict";
  function tick() {
    var secs = document.querySelectorAll(".tg");
    for (var i = 0; i < secs.length; i++) {
      var sec = secs[i], pill = sec.querySelector(".tg-now-pill");
      if (!pill) continue;
      if (!sec.dataset.tgNowT0) {
        var m = /^(\d{1,2}):(\d{2})$/.exec(pill.textContent.trim());
        sec.dataset.tgNowT0 = String(Date.now());
        sec.dataset.tgNowAt = pill.style.getPropertyValue("--at");
        sec.dataset.tgNowClock = m ? String(parseInt(m[1], 10) * 60 + parseInt(m[2], 10)) : "";
        continue;
      }
      if (!sec.dataset.tgNowClock) continue;
      var gone = Math.floor((Date.now() - parseInt(sec.dataset.tgNowT0, 10)) / 60000);
      var at = parseInt(sec.dataset.tgNowAt, 10) + gone;
      var axis = parseInt(sec.style.getPropertyValue("--tg-min"), 10);
      var els = sec.querySelectorAll(".tg-now, .tg-now-pill");
      for (var j = 0; j < els.length; j++) {
        els[j].style.setProperty("--at", String(at));
        els[j].hidden = at > axis;
      }
      var c = (parseInt(sec.dataset.tgNowClock, 10) + gone) % 1440;
      pill.textContent = (c < 600 ? "0" : "") + Math.floor(c / 60) + ":" + (c % 60 < 10 ? "0" : "") + (c % 60);
    }
  }
  document.addEventListener("htmx:afterSettle", tick);
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", tick);
  else tick();
  setInterval(tick, 30000);
})();

// Plugin-view time grid, pick anywhere (Apple Calendar style): on a grid
// with data-tg-select, dragging over free slots (mouse: press and move;
// touch: long press, then move) shows a ghost snapped to the grid's step
// with its length, clamped at the next booking, break or closed time. On
// release the first slot's key and the length go through the grid's hidden
// .tg-select-form. A plain tap stays the slot's own submit. Arrow keys move
// between slots (Up/Down in a column, Left/Right across columns, mirrored in
// RTL); Enter books the focused one.
(function () {
  "use strict";
  var sel = null;
  function num(el, v) { return parseInt(el.style.getPropertyValue(v), 10); }
  function slotsOf(col) {
    return Array.prototype.slice.call(col.querySelectorAll(".tg-slot")).sort(function (a, b) { return num(a, "--f") - num(b, "--f"); });
  }
  function slotAt(col, at) {
    var s = slotsOf(col);
    for (var i = 0; i < s.length; i++) { if (num(s[i], "--f") === at) return s[i]; }
    return null;
  }
  function mins(col, sel) {
    return Array.prototype.map.call(col.querySelectorAll(sel), function (el) { return num(el, "--f"); });
  }
  // range keeps the ghost on free time (UTTimeGrid.pickRange): it stops at
  // the next block or shade. The column's origin is re-read from its box so
  // a grid scrolled mid-drag keeps the pointer's minute.
  function range(s, y) {
    var sc = { top: s.col.getBoundingClientRect().top + s.off, ppm: s.ppm };
    return window.UTTimeGrid.pickRange({ anchor: s.anchor, at: window.UTTimeGrid.minuteAt(y, sc, s.step), step: s.step, axis: s.axis,
      slots: mins(s.col, ".tg-slot"), obstacles: mins(s.col, ".tg-block, .tg-shade") });
  }
  function draw(s) {
    if (!s.ghost) {
      s.ghost = document.createElement("div");
      s.ghost.className = "tg-ghost";
      s.ghost.setAttribute("aria-hidden", "true");
      s.col.appendChild(s.ghost);
    }
    s.ghost.style.setProperty("--f", String(s.lo));
    s.ghost.style.setProperty("--d", String(s.hi - s.lo));
    s.ghost.textContent = s.fmt.replace("%d", String(s.hi - s.lo));
  }
  function finish(commit) {
    var s = sel;
    sel = null;
    if (!s) return;
    clearTimeout(s.timer);
    if (s.ghost) s.ghost.remove();
    if (!s.on) return;
    var swallow = function (e) { e.preventDefault(); e.stopPropagation(); };
    document.addEventListener("click", swallow, true);
    setTimeout(function () { document.removeEventListener("click", swallow, true); }, 400);
    var first = slotAt(s.col, s.lo);
    if (!commit || !first) return;
    s.form.querySelector('input[name="_row"]').value = first.value || "";
    s.form.querySelector('input[name="minutes"]').value = String(s.hi - s.lo);
    if (s.form.requestSubmit) s.form.requestSubmit(); else s.form.submit();
  }
  function begin(s) {
    s.on = true;
    s.lo = s.anchor;
    s.hi = Math.min(s.anchor + s.step, s.axis);
    draw(s);
  }
  document.addEventListener("pointerdown", function (e) {
    var slot = e.target.closest ? e.target.closest(".tg-slot") : null;
    var sec = slot && slot.closest(".tg[data-tg-select]");
    if (!sec || sel || (e.pointerType === "mouse" && e.button !== 0)) return;
    var col = slot.closest(".tg-col"), form = sec.querySelector(".tg-select-form");
    var axis = parseInt(sec.style.getPropertyValue("--tg-min"), 10);
    var sc = col && form && axis && window.UTTimeGrid ? window.UTTimeGrid.measure(col, axis) : null;
    if (!sc) return;
    sel = { sec: sec, col: col, form: form, axis: axis, fmt: sec.getAttribute("data-tg-select") || "%d",
      step: parseInt(sec.style.getPropertyValue("--tg-step"), 10) || 15, ppm: sc.ppm, off: sc.top - col.getBoundingClientRect().top,
      anchor: num(slot, "--f"), y: e.clientY, id: e.pointerId, touch: e.pointerType !== "mouse", on: false };
    if (sel.touch) {
      var s = sel;
      s.timer = setTimeout(function () { if (sel === s) { begin(s); if (navigator.vibrate) navigator.vibrate(10); } }, 450);
    }
  }, true);
  document.addEventListener("pointermove", function (e) {
    var s = sel;
    if (!s || e.pointerId !== s.id) return;
    if (!s.on) {
      if (Math.abs(e.clientY - s.y) < 6) return;
      if (s.touch) { finish(false); return; } // moved before the long press: a scroll
      begin(s);
    }
    e.preventDefault();
    var r = range(s, e.clientY);
    s.lo = r[0]; s.hi = r[1];
    draw(s);
  }, true);
  // a touch selection must not scroll the grid under the finger
  document.addEventListener("touchmove", function (e) { if (sel && sel.on) e.preventDefault(); }, { passive: false });
  document.addEventListener("pointerup", function (e) { if (sel && e.pointerId === sel.id) finish(true); }, true);
  document.addEventListener("pointercancel", function (e) { if (sel && e.pointerId === sel.id) finish(false); }, true);
  document.addEventListener("contextmenu", function (e) { if (sel && sel.on) e.preventDefault(); }, true);
  document.addEventListener("keydown", function (e) {
    if (sel && e.key === "Escape") { finish(false); return; }
    var slot = e.target.closest ? e.target.closest(".tg-slot") : null;
    if (!slot || ["ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"].indexOf(e.key) < 0) return;
    var col = slot.closest(".tg-col"), at = num(slot, "--f"), next = null;
    if (e.key === "ArrowUp" || e.key === "ArrowDown") {
      var s = slotsOf(col), i = s.indexOf(slot) + (e.key === "ArrowDown" ? 1 : -1);
      next = s[i] || null;
    } else {
      var cols = Array.prototype.slice.call(col.parentNode.querySelectorAll(".tg-col"));
      var rtl = getComputedStyle(col).direction === "rtl";
      var c = cols[cols.indexOf(col) + ((e.key === "ArrowRight") !== rtl ? 1 : -1)];
      if (c) {
        var best = null;
        slotsOf(c).forEach(function (x) { if (!best || Math.abs(num(x, "--f") - at) < Math.abs(num(best, "--f") - at)) best = x; });
        next = best;
      }
    }
    if (next) { e.preventDefault(); next.focus(); }
  });
})();

// Plugin-view time grid: a tap on time that cannot be booked (a break,
// closed time, a column whose person does not do the chosen service, a
// static block) says why in a small hint where it landed, instead of doing
// nothing. The reason is the plugin's own text (data-tg-reason, escaped by
// the template); the hint is a polite live region and fades after a while.
(function () {
  "use strict";
  var hint = null, timer = null;
  function hide() { if (hint) { hint.remove(); hint = null; } clearTimeout(timer); }
  document.addEventListener("click", function (e) {
    var t = e.target;
    if (!t.closest || t.closest(".tg-slot, button.tg-block, .tg-resize")) { hide(); return; }
    var why = t.closest(".tg [data-tg-reason]");
    if (!why) { hide(); return; }
    var col = why.closest(".tg-col");
    if (!col) return;
    hide();
    hint = document.createElement("div");
    hint.className = "tg-hint";
    hint.setAttribute("role", "status");
    hint.setAttribute("aria-live", "polite");
    var r = col.getBoundingClientRect();
    var y = Math.max(16, Math.min(e.clientY - r.top - col.clientTop, col.clientHeight - 16));
    hint.style.top = y + "px";
    col.appendChild(hint);
    // set after insertion so the live region announces it
    hint.textContent = why.getAttribute("data-tg-reason");
    timer = setTimeout(hide, 2600);
  });
  document.addEventListener("htmx:beforeSwap", hide);
})();

// Plugin-view panel (ut-docs#8451): Escape closes an open More menu, else
// the side panel (its round close, data-pv-close); a tap outside closes an
// open menu; opening one menu closes the others.
(function () {
  "use strict";
  function openMenus() { return Array.prototype.slice.call(document.querySelectorAll("details.pv-menu[open]")); }
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape" || e.defaultPrevented) return;
    var m = openMenus();
    if (m.length) { m.forEach(function (d) { d.open = false; d.querySelector("summary").focus(); }); e.preventDefault(); return; }
    if (document.querySelector("#ut-confirm[open], dialog[open]")) return;
    var close = document.querySelector("form[data-pv-close]");
    if (close) { e.preventDefault(); if (close.requestSubmit) close.requestSubmit(); else close.submit(); }
  });
  document.addEventListener("click", function (e) {
    openMenus().forEach(function (d) { if (!d.contains(e.target)) d.open = false; });
  });
  document.addEventListener("toggle", function (e) {
    var d = e.target;
    if (!d.classList || !d.classList.contains("pv-menu") || !d.open) return;
    openMenus().forEach(function (o) { if (o !== d) o.open = false; });
    var first = d.querySelector(".pv-menu-item");
    if (first) first.focus();
  }, true);
})();

// Sell-screen plugin popup (#plugin-overlay) height: as tall as the screen
// allows instead of a fixed band (a 1366x900 till drew ~260px). It ends just
// above the sale's pay panel (.tender) when that sits under it, else above
// the window's foot; never under 14rem. Phones keep the CSS bottom sheet.
(function () {
  "use strict";
  var GAP = 12, FLOOR = 224;
  function fit() {
    var ov = document.getElementById("plugin-overlay");
    if (!ov) return;
    if (ov.hidden || window.matchMedia("(max-width: 480px)").matches) { ov.style.removeProperty("--plugin-overlay-max"); return; }
    var o = ov.getBoundingClientRect();
    var limit = window.innerHeight - 16;
    var t = document.querySelector(".tender");
    if (t && t.offsetParent !== null) {
      var r = t.getBoundingClientRect();
      if (r.left < o.right && r.right > o.left && r.top > o.top) limit = Math.min(limit, r.top - GAP);
    }
    ov.style.setProperty("--plugin-overlay-max", Math.max(FLOOR, Math.floor(limit - o.top)) + "px");
  }
  var queued = false;
  function soon() {
    if (queued) return;
    queued = true;
    (window.requestAnimationFrame || setTimeout)(function () { queued = false; fit(); });
  }
  function watch() {
    var ov = document.getElementById("plugin-overlay");
    if (!ov || !window.MutationObserver) return;
    new MutationObserver(soon).observe(ov, { attributes: true, attributeFilter: ["hidden"] });
    var t = document.querySelector(".tender");
    if (t && window.ResizeObserver) new ResizeObserver(soon).observe(t);
    soon();
  }
  window.addEventListener("resize", soon);
  document.addEventListener("htmx:afterSettle", soon);
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", watch);
  else watch();
})();

// A side panel's secondary step (a form right after its action row, e.g.
// Change length) is brought into view when it opens, so a step opened in a
// scrolling bottom sheet is never left below its edge.
document.addEventListener("htmx:afterSettle", function () {
  var f = document.querySelector(".pv-aside .pv-actions + form.plugin-view-form");
  if (f && f.scrollIntoView) f.scrollIntoView({ block: "nearest" });
});

// Claim-by-email (ADR-0253): after a link was sent, the button stays locked for a
// minute with a countdown, so one tap is one mail (owner 2026-12-20: each tap
// sent a new link and the old one stopped working). Core, provider-free.
// Every answer of the claim endpoint is a 200 (an error sentence too), so the
// lock keys on the X-UT-Claim-Sent header the server sets on the sent answer
// only: a typo, no connection or a rate limit leaves the button free (review
// 1220 S1). The elevation prompt's own request inside the form has no header
// either until it really sent the link.
(function () {
  var COOLDOWN_S = 60;
  document.body.addEventListener('htmx:afterRequest', function (ev) {
    var form = ev.target && ev.target.closest ? ev.target.closest('form.cloud-email') : null;
    var xhr = ev.detail && ev.detail.xhr;
    if (!form || !xhr || !ev.detail.successful || xhr.getResponseHeader('X-UT-Claim-Sent') !== '1') return;
    var btn = form.querySelector('button[type="submit"]');
    if (!btn || btn.dataset.cooling) return;
    var label = btn.textContent;
    var left = COOLDOWN_S;
    btn.dataset.cooling = '1';
    var tick = function () {
      if (left <= 0) {
        btn.disabled = false;
        btn.textContent = label;
        delete btn.dataset.cooling;
        return;
      }
      btn.disabled = true; // set every tick: htmx re-enables its hx-disabled-elt when the request ends
      btn.textContent = label + ' (' + left + ')';
      left -= 1;
      setTimeout(tick, 1000);
    };
    setTimeout(tick, 0);
  });
})();

// Allergen editor (ut-docs#8365, food safety). Its forms sit next to other
// forms with their own Save, so UT.saveAllergens(root) saves every edited one:
// the item form waits for it, and a save in the modifiers list goes through it.
// It resolves true only when nothing is left unsaved.
(function () {
  var saving = false;
  function dirty(form) {
    return Array.prototype.some.call(form.elements, function (e) { return e.type !== 'hidden' && 'defaultChecked' in e && e.checked !== e.defaultChecked; });
  }
  function edited(root) {
    return Array.prototype.filter.call(root ? root.querySelectorAll('form[data-allergen-form]') : [], dirty);
  }
  function save(form) {
    return new Promise(function (resolve) {
      var answer = null;
      function after(ev) { if (ev.detail && ev.detail.elt === form) answer = ev.detail.xhr; }
      document.body.addEventListener('htmx:afterRequest', after);
      function done() { document.body.removeEventListener('htmx:afterRequest', after); resolve(answer); }
      // An error is shown by the page's own htmx:responseError listener.
      window.htmx.ajax('POST', '/api/catalog/allergens', { source: form, target: '#' + form.closest('.allergen-panel').id, swap: 'none' }).then(done, done);
    });
  }
  window.UT = window.UT || {};
  window.UT.saveAllergens = function (root) {
    var forms = edited(root), panels = {}, ok = true;
    if (!forms.length) return Promise.resolve(true);
    if (saving) return Promise.resolve(false);
    saving = true;
    return forms.reduce(function (before, form) {
      return before.then(function () {
        if (!ok) return;
        var id = form.closest('.allergen-panel').id;
        return save(form).then(function (xhr) {
          var result = xhr && xhr.status === 200 ? xhr.getResponseHeader('X-UT-Allergens') : '';
          if (result !== 'saved') ok = false;
          if (result) panels[id] = xhr.responseText;
        });
      });
    }, Promise.resolve()).then(function () {
      // Draw a panel again only when none of its edits is left unsaved.
      Object.keys(panels).forEach(function (id) {
        var panel = document.getElementById(id);
        if (!panel || (!ok && panels[id].indexOf('data-allergen-conflict') < 0)) return;
        var t = document.createElement('template');
        t.innerHTML = panels[id].trim();
        var fresh = t.content.firstElementChild;
        panel.replaceWith(fresh);
        window.htmx.process(fresh);
      });
      saving = false;
      return ok;
    }, function () { saving = false; return false; });
  };
  document.addEventListener('change', function (ev) {
    var box = ev.target, form = box && box.form;
    if (!form || !form.hasAttribute || !form.hasAttribute('data-allergen-form')) return;
    // A ticked allergen answers the question above it.
    if (box.name === 'allergens' && box.checked) form.querySelector('input[name="state"][value="list"]').checked = true;
  });
  document.body.addEventListener('htmx:confirm', function (ev) {
    var d = ev.detail || {}, elt = d.elt;
    if (saving || !elt || !elt.closest || (d.verb || '').toLowerCase() === 'get') return;
    var root = elt.matches('form[data-allergen-form]') ? elt.closest('.allergen-panel') : elt.closest('#modifiers-list');
    if (!edited(root).length) return;
    if (elt.matches('form[data-allergen-form]')) { ev.preventDefault(); window.UT.saveAllergens(root); return; }
    if (d.question) { window.UT.saveAllergens(root); return; } // asks first; the edits are safe meanwhile
    ev.preventDefault();
    window.UT.saveAllergens(root).then(function (ok) { if (ok) d.issueRequest(true); });
  });
})();

/* The small "?" (httpx.hintHTML): opens and closes the explanation after it. */
document.addEventListener('click', function (e) {
  var b = e.target && e.target.closest && e.target.closest('[data-hint]');
  if (!b) return;
  e.preventDefault(); // inside a label or a summary, "?" must not tick or fold it
  var t = b.nextElementSibling;
  if (!t || !t.classList.contains('hint-text')) return;
  t.hidden = !t.hidden;
  b.setAttribute('aria-expanded', String(!t.hidden));
});

// ADR-0289, ut-docs#9081: a question about the terms waits for the manager on
// this open page (the status bar's poll says so, terms_opening.go). The sale is
// finished first: not while a popup is open, somebody types or scans, or a field
// holds typing that is not saved yet; the paid sale stays in sight until it is
// closed, 20 seconds at most.
(function () {
  var touched = 0, paid = 0, typed = new Set();
  // A search or scan field holds nothing that can be lost.
  var NOT_KEPT = '[type="search"], [role="searchbox"], [name="code"], [type="hidden"], [type="button"], [type="submit"]';
  document.addEventListener('input', function (e) {
    var el = e.target;
    if (el && el.matches && el.matches('input, textarea, select') && !el.matches(NOT_KEPT)) typed.add(el);
  }, true);
  function sent(root) {
    typed.forEach(function (el) { if (root === el || root === el.form || root.contains(el)) typed.delete(el); });
  }
  document.addEventListener('htmx:afterRequest', function (e) {
    var d = e.detail || {};
    if (d.successful && d.elt && (d.requestConfig || {}).verb !== 'get') { sent(d.elt); if (d.elt.form) sent(d.elt.form); }
  });
  function differs(el) {
    if (el.type === 'checkbox' || el.type === 'radio') return el.checked !== el.defaultChecked;
    if (el.options) return Array.prototype.some.call(el.options, function (o) { return o.selected !== o.defaultSelected; });
    return el.value !== el.defaultValue;
  }
  function unsaved() {
    var any = false;
    typed.forEach(function (el) {
      if (!el.isConnected) typed.delete(el);
      else if (el.getClientRects().length && differs(el)) any = true;
    });
    return any;
  }
  ['keydown', 'pointerdown', 'input'].forEach(function (n) {
    window.addEventListener(n, function () { touched = Date.now(); }, { capture: true, passive: true });
  });
  document.addEventListener('ut:terms-ask', function () {
    var now = Date.now();
    if (!document.querySelector('.receipt-view')) paid = 0;
    else if (!paid) paid = now;
    if (paid && now - paid < 20000) return;
    if (now - touched < 3000 || unsaved() || document.querySelector('dialog[open]') || document.documentElement.classList.contains('ut-scrim-on')) return;
    window.location.assign('/terms-sign?next=' + encodeURIComponent(location.pathname + location.search + location.hash));
  });
  // A link that names a place on its page (/settings#...): the server hears it,
  // so that the place is not lost when the question comes first.
  document.addEventListener('htmx:configRequest', function (e) {
    var d = e.detail || {}, i = String(d.path || '').indexOf('#');
    if (d.boosted && i >= 0 && /^[\w-]{1,80}$/.test(d.path.slice(i + 1))) d.headers['X-UT-Nav-Hash'] = d.path.slice(i + 1);
  });
})();
