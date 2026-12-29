// On-screen keyboard for touch tills (kiosk Pis have no OS keyboard at all).
// Self-contained, offline (ADR-0003). Modes via <body data-osk>:
//   auto (default) — only when the device reports a coarse pointer (touch)
//   on / off       — force / disable
// Layouts are data (osk-layouts.js); the keyboard opens in the cashier's last
// chosen layout, else the page locale's (<html lang>), and the globe key
// switches language without touching the till's own UI language. A field
// with data-osk-latin (the barcode/scan field) always gets the Latin layout
// and no globe. A numeric pad serves number/tel/numeric-inputmode fields. Keys write into
// the focused input and fire an `input` event so HTMX/Alpine listeners run;
// Enter submits the input's form (requestSubmit → normal submit handlers),
// unless a textarea opts into `data-osk-enter="newline"`: then Enter types a
// line break and the keyboard stays open (ut-docs#6179).
(function () {
  'use strict';

  // Both declared up here, not lower down where they'd read more
  // naturally (next to guardField()/DATA's own users), because
  // guardSweep() already runs a few lines down (from the enabled/
  // touchstart setup) and, via guardField(), needs
  // both. A `var` initializer only runs when its own line executes,
  // unlike a function declaration — leaving either next to its natural
  // neighbor would leave it still `undefined` the first time guardSweep()
  // actually runs.
  var oskGuarded = new WeakSet();
  // Shared digits/decimal/backspace rows for `num`/`numSigned` below — kept
  // as ONE array so the two layouts can't quietly drift (independent
  // review, ut-docs#1276): a future change to the shared keys only has to
  // happen once. The '.' here is swapped per field in render() via
  // decimalKey() (a ',' on comma-decimal tills, ut-docs#2971).
  var NUM_ROWS = [
    ['1','2','3'],
    ['4','5','6'],
    ['7','8','9'],
    ['.','0','⌫']
  ];
  var NUM_LAYERS = {
    num: NUM_ROWS.concat([['↵']]),
    // Same rows as `num`, plus a literal '-' key (ut-docs#1276) for the
    // numeric fields whose own HTML `pattern` accepts a leading minus (see
    // isSigned()). A separate layer: most numeric fields have no legitimate
    // negative value. '-' falls through to press()'s default insert().
    numSigned: NUM_ROWS.concat([['-','↵']])
  };
  // Language layouts are DATA (owner 2026-12-16: the cashier switches the
  // keyboard's language with the globe key, the till's own language stays):
  // web/public/osk-layouts.js, loaded just before this file and checked by
  // web/osk_layouts_test.go. Nothing below knows any language by name.
  var DATA = window.UT_OSK_LAYOUTS || { order: [], aliases: {}, symbols: [], layouts: {} };
  // Keys that do something rather than type themselves.
  var FN_KEYS = { '⇧': 1, '⌫': 1, '?123': 1, 'ABC': 1, '↵': 1, 'SPACE': 1, 'LANG': 1 };
  // The cashier's last layout choice: per till (this browser), not secret.
  var LAYOUT_STORE = 'ut.osk.layout';
  var LONG_PRESS_MS = 450;

  var mode = (document.body.dataset.osk || 'auto');
  // Owner 2026-12-16: tell the Android app whether our keyboard is the one in
  // use, so it can also hold the system keyboard down natively (a no-op in a
  // browser, or an app build without that bridge method).
  function tellNative(blocked) {
    try {
      var k = window.AndroidKiosk;
      if (k && typeof k.setSystemKeyboardBlocked === 'function') k.setSystemKeyboardBlocked(!!blocked);
    } catch (e) { /* bridge gone: the page guard still applies */ }
  }
  if (mode === 'off') { tellNative(false); return; }
  // auto: show on anything that looks like a touch device. `pointer: coarse`
  // alone is unreliable on kiosk setups (a plugged-in mouse makes the PRIMARY
  // pointer fine even with a touchscreen), so also accept touch capability —
  // and if a real touch ever happens, enable from that moment on.
  var touchy = window.matchMedia('(pointer: coarse)').matches ||
    window.matchMedia('(any-pointer: coarse)').matches ||
    (navigator.maxTouchPoints || 0) > 0 || ('ontouchstart' in window);
  var enabled = (mode === 'on') || touchy;
  if (!enabled) {
    window.addEventListener('touchstart', function once() {
      enabled = true;
      guardSweep(document);
      reconsiderFocused();
      tellNative(true);
      updateToggles();
      window.removeEventListener('touchstart', once);
      window.removeEventListener('click', enableFallback);
    }, { passive: true });
    // ut-docs#1262: touchstart alone misses a device whose touch is
    // misreported as mouse input (ut-docs#1238's Android-tablet-in-
    // "desktop site"-mode case) — such a device's real taps dispatch as
    // mouse-compatibility events, never a genuine touchstart, so `enabled`
    // stayed false forever and native-keyboard suppression never ran
    // anywhere on the page. The first `click` of any kind closes the gap at
    // the source rather than per-dialog.
    //
    // `click` specifically, not `pointerdown` (independent review caught a
    // real bug in an earlier draft that used pointerdown): `click` fires
    // only after the whole interaction's hit-testing is already resolved,
    // so mutating the DOM from inside this handler can no longer steal the
    // target out from under an event still in flight. `pointerdown` fires
    // WHILE the interaction is still in flight — mousedown/mouseup/click
    // that follow are each hit-tested independently at a fixed coordinate,
    // no implicit capture the way a real touch tap gets (every event of
    // that tap keeps targeting whatever touchstart hit, even if the page
    // reflows under it). A first draft enabled from pointerdown and
    // deferred the reflow one tick via setTimeout, reasoning that a tick
    // was enough to clear the current interaction — false for any real
    // press longer than about a millisecond (confirmed with an
    // instrumented probe: a 120ms press interleaves the timeout BEFORE
    // mouseup/click, not after), so the exact misdetected-tablet hardware
    // this ticket is about — which holds contact for real, human-scale
    // duration — still hit the reflow mid-press: guardSweep()/
    // updateToggles() reveal the scan-row's OSK toggle button, which sits
    // after the Add button (web/ui/pages/index.html), shifting Add out
    // from under the still-in-flight tap and dropping it silently.
    // `click` has no such window: by the time it fires, this interaction's
    // own hit-testing is already done, so nothing this handler does can
    // retroactively misdirect it.
    //
    // Still deferred one tick via setTimeout even on `click` — not load-
    // bearing for correctness (this event is the last one in its own
    // interaction either way) but keeps this a single code path with
    // touchstart's own handler for the `if (enabled) return` de-dup below,
    // and avoids running the reflow inside the same synchronous dispatch a
    // page's own click-delegated handlers (htmx, Alpine, …) are still
    // executing.
    //
    // Accepted trade-off, deliberately not narrowed further: this also
    // enables (and forces inputmode="none" via guardSweep, next tick) for a
    // genuine mouse-only desktop session on its first click anywhere —
    // there is no reliable signal that distinguishes the two (a
    // misreporting device's synthetic events carry the same mouse-shaped
    // signature a real mouse's do, so filtering on e.g.
    // PointerEvent.pointerType would silently un-fix the exact case this
    // closes). Acceptable here because this product's admin/back-office
    // surfaces run on the same touch-first till hardware as checkout, not a
    // general-purpose office desktop.
    //
    // The first tap of a misdetected device focuses the tapped field before
    // this enable runs (formerly an accepted gap, ut-docs#1262 review):
    // reconsiderFocused() now re-focuses it once guarded (owner 2026-12-16).
    var enableFallback = function () {
      window.removeEventListener('click', enableFallback);
      setTimeout(function () {
        if (enabled) return; // touchstart's own handler may have already run
        enabled = true;
        guardSweep(document);
        reconsiderFocused();
        tellNative(true);
        updateToggles();
      }, 0);
    };
    window.addEventListener('click', enableFallback, { passive: true });
  } else {
    // enabled is already true at parse time (mode="on", or a coarse
    // pointer was already reported) — the touchstart branch above won't
    // fire to trigger the first sweep, so do it here instead.
    // (guardSweep/wantsOSK aren't defined yet lexically, but function
    // declarations are hoisted within this IIFE, so this call is safe.)
    guardSweep(document);
    // A field focused before this deferred script ran (autofocus, a page
    // script's .focus()) was focused unguarded: let the browser decide again.
    reconsiderFocused();
  }
  // ut-docs#1022: keep sweeping as htmx swaps in new content, and as
  // anything else (Alpine, plugin-served fragments) mutates the DOM —
  // same belt-and-braces pattern as autofill.js's suppress()/sweep(),
  // for the same reason: a per-template opt-in silently regresses the
  // moment someone adds a 29th page that forgets it.
  document.addEventListener('htmx:afterSwap', function () { guardSweep(document); });
  if (window.MutationObserver) {
    new MutationObserver(function (mutations) {
      for (var i = 0; i < mutations.length; i++) {
        var m = mutations[i];
        if (m.type === 'attributes') {
          // ut-docs#1050: a field that failed wantsOSK() when first swept
          // (readOnly/disabled/type="hidden" at that moment) can be
          // flipped into an OSK-able state later — via either the
          // `.disabled`/`.readOnly`/`.type` IDL property or the reflected
          // attribute — with no further childList mutation for the
          // observer's own addedNodes branch, below, to ever catch.
          // guardField() is idempotent (no-ops once a field is guarded,
          // and no-ops again if it still isn't OSK-able), so re-running it
          // on every such flip is safe and cheap. Scoped via
          // attributeFilter, not a bare `attributes: true` — that would
          // re-run the sweep on every htmx-driven `hx-swap-oob` attribute
          // tweak anywhere in the app, the cost this same fix originally
          // opted out of paying; `disabled`/`readonly`/`type` firing only
          // on a genuine eligibility flip (independent review, ut-docs#1050)
          // keeps that cost off the table for every other attribute write.
          guardField(m.target);
          continue;
        }
        var added = m.addedNodes;
        for (var j = 0; j < added.length; j++) {
          var node = added[j];
          if (node.nodeType !== 1) continue; // element nodes only
          guardField(node);
          if (node.querySelectorAll) guardSweep(node);
          // ut-docs#5300: hand-inserted dialogs get no htmx:load.
          if (enabled) updateToggles(node);
        }
      }
    }).observe(document.documentElement, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ['disabled', 'readonly', 'type']
    });
  }

  // Owner 2026-12-16 (two keyboards during first-run setup on an Android
  // tablet): the system keyboard must never show while ours is on. The
  // browser picks its keyboard at FOCUS time, so a field focused before it
  // was guarded keeps the system keyboard even after inputmode="none" lands.
  // Ways that happens: dialog.show() focusing a field it was appended with in
  // the same task (the MutationObserver above runs only after), autofocus or
  // a page script's .focus() before this deferred file ran, and the first tap
  // on a device whose touch reads as a mouse (enable flips after it, #1262).
  // reconsiderFocused() blurs and re-focuses such a field once it is guarded,
  // so the browser decides again, now with inputmode="none".
  function reconsiderFocused(el) {
    el = el || document.activeElement;
    if (!enabled || !el || !wantsOSK(el)) return;
    guardField(el);
    if (!oskGuarded.has(el)) return;
    setTimeout(function () {
      if (document.activeElement !== el) return;
      el.blur();
      try { el.focus({ preventScroll: true }); } catch (e) { el.focus(); }
    }, 0);
  }
  // Last resort, capture phase so it runs before any page handler: a field
  // reaching focus unguarded (nothing above caught it) is guarded now and
  // re-focused. composedPath()[0]: a field inside a shadow root.
  document.addEventListener('focusin', function (ev) {
    if (!enabled) return;
    var t = ev.composedPath ? ev.composedPath()[0] : ev.target;
    if (!t || !wantsOSK(t) || oskGuarded.has(t)) return;
    reconsiderFocused(t);
  }, true);
  tellNative(enabled);

  var osk = null, current = null, shift = false, layer = '';
  // `active` is the language layout id (osk-layouts.js); `layer` is what is
  // on screen: 'letters' | 'sym' | 'num' | 'numSigned' | 'menu' (the globe's
  // language list). `latinOnly`: the field has data-osk-latin (no globe).
  var active = '', latinOnly = false;
  // Long press on a key with accents (osk-layouts.js `longpress`) opens a
  // strip of them; `altFired` stops that same press's lift from typing.
  var lpTimer = 0, altFired = false;
  // Caps-lock latch (ut-docs#1835): two Shift taps within SHIFT_LATCH_MS of
  // each other, with no character typed in between, latch `shift` on
  // instead of it clearing after the next char. `shiftLatched` is the
  // latch itself; `shift` still doubles as "uppercase the next/current
  // char" for both the momentary and latched cases, so render()/press()'s
  // casing logic below needs no separate latched-vs-momentary branch —
  // only the two clear/toggle sites (below, and the default case's
  // post-insert clear) care which one is active.
  var shiftLatched = false, lastShiftTap = 0;
  var SHIFT_LATCH_MS = 400;
  // ut-docs#3274: when a key was last pressed/released, and how long after
  // that a blur of the field counts as the tap's own (iOS) focus change.
  var lastKeyTapAt = 0;
  var KEY_TAP_FOCUS_MS = 800;

  // The layout the page's own UI language types in ('' = none: zh until an
  // input method exists, or an unknown locale).
  function localeLayoutId() {
    var lang = (document.documentElement.lang || 'en').toLowerCase().split(/[-_]/)[0];
    if (DATA.layouts[lang]) return lang;
    var alias = DATA.aliases && DATA.aliases[lang];
    return alias && DATA.layouts[alias] ? alias : '';
  }
  function latinLayoutId() {
    return DATA.layouts.en ? 'en' : (DATA.order[0] || '');
  }
  // The cashier's own choice (globe key) wins over the page language.
  function preferredLayoutId() {
    var saved = '';
    try { saved = localStorage.getItem(LAYOUT_STORE) || ''; } catch (e) { /* storage off */ }
    if (saved && DATA.layouts[saved]) return saved;
    return localeLayoutId() || latinLayoutId();
  }

  function isNumeric(el) {
    // guardSweep()/show() may already have overwritten the live inputmode
    // attribute with "none" (ut-docs#1022) — read the saved ORIGINAL value
    // once one exists, never the possibly-overridden live one, or every
    // numeric field would silently fall back to the letter layout the
    // moment it's been swept.
    var im = el.dataset.oskPrevInputmode !== undefined
      ? el.dataset.oskPrevInputmode
      : (el.getAttribute('inputmode') || '');
    return kindOf(el) === 'number' || el.type === 'tel' || im.match(/^(numeric|decimal|tel)$/);
  }

  // Whether a numeric field's own HTML `pattern` declares it accepts a
  // leading '-' (ut-docs#1276). Reuses the exact signal these templates
  // already commit to for "this amount can legitimately be negative"
  // (shifts.html's payout/adjustment amount, inventory.html's stock
  // quantity/override fields all declare pattern="-?[0-9]+(\.[0-9]{1,2})?")
  // rather than adding a second, easy-to-forget opt-in attribute alongside
  // it — every current and future signed field gets the minus key for
  // free. A field with no such pattern (item quantities, tax rates, fee
  // percentages, …) gets the plain 'num' layer with no minus key.
  // The `^?` tolerates an optional leading anchor (pattern="^-?[0-9]…" is
  // an equally legal, equally common way to write the same constraint —
  // independent review, ut-docs#1276) so a future signed field written
  // that way still gets the key; every current field (see the four
  // pattern="-?..." hits under web/ui/) matches either way.
  // Excludes type="number": `pattern` is inert there (native number
  // validation ignores it), so a `type="number"` field could carry this
  // exact pattern with no real intent behind it — and showing the key
  // would let an operator type a value straight into the type="number"
  // decimal-corruption bug this codebase already fixed elsewhere
  // (ut-docs#1249/#1275: insert()'s naive `value += text` path for
  // number/email inputs). No such field exists today; this keeps it that
  // way if one is ever added.
  function isSigned(el) {
    var pattern = el.getAttribute('pattern') || '';
    return kindOf(el) !== 'number' && /^\^?-\?/.test(pattern);
  }

  function wantsOSK(el) {
    if (!el || el.dataset.osk === 'off' || el.readOnly || el.disabled) return false;
    if (el.tagName === 'TEXTAREA') return true;
    if (el.tagName !== 'INPUT') return false;
    return ['text', 'search', 'password', 'email', 'url', 'number', 'tel'].indexOf(el.type) !== -1;
  }

  // Suppress the native OS keyboard on every OSK-able field BEFORE it is
  // ever focused, not reactively inside show() (ut-docs#1022). The browser
  // decides whether to open its own IME at FOCUS time — which, for a
  // click, happens before our click handler (and therefore show()) ever
  // runs — so a guard applied only in show() is always one interaction too
  // late for a field's first tap. This sweeps every OSK-able field up
  // front instead, central rather than per-template, so the fix doesn't
  // need a 29th one-off `{{ if ne (oskmode) "off" }}inputmode="none"{{ end }}`
  // guard in every page that ships one. index.html's scan input keeps its
  // own static template guard on top of this regardless — osk.js is a
  // separate, `defer`-loaded network fetch that can land arbitrarily late
  // (settings-osk.spec.ts deliberately delays it 700ms in one spec, and
  // still expects that field focused and IME-free by then), so a
  // server-rendered guard is the only thing that's actually always there
  // in time for a field focused at load (the scan field's parse-time
  // preventScroll focus, ut-docs#3036), whichever of the two finishes first.
  // (oskGuarded/DATA are both declared at the top of the file — see the
  // comment there for why.)
  //
  // Gated on `enabled`, same as guardSweep() below — not just for symmetry:
  // the MutationObserver calls guardField() directly on every added node,
  // bypassing guardSweep()'s own gate, so without this an OSK-able field
  // arriving as a top-level swapped-in node (an htmx outerHTML swap whose
  // response root IS the field, an Alpine x-for clone, an oob swap) would
  // get suppressed even while OSK is fully disabled (ut-docs#1022 review).
  //
  // Every OSK-able field is guarded, whatever the page language (owner
  // 2026-12-16: "completely block the system keyboard when we have this").
  // This used to skip text fields when the page locale had no layout of its
  // own (ut-docs#1022 review), but show() still opened our keyboard there
  // (Latin layout, globe to switch), so such a page showed BOTH keyboards:
  // the double keyboard of the first-run report. The rule is now one
  // invariant: a field our keyboard opens for is guarded before first focus.
  // A shop that needs the device's own input method (e.g. Chinese) sets the
  // on-screen keyboard to Off for that till.
  //
  // A number/email field is also turned into type="text" here (its real type
  // kept in data-osk-type, read through kindOf). Those two types have no
  // selection API, so the keys edited them with `value += text`; on Android a
  // script write to the value of a focused number/email field restarts the
  // input connection and the WebView asks for the system keyboard on EVERY key
  // (measured on the tablet 2026-12-20: 1 show request per key in an email and
  // a number field, 0 in a text field), which the host then hides again: the
  // keyboard blinks per key. As text, every field takes the setRangeText path.
  // The server still validates; only OSK-driven (enabled) fields are changed.
  function kindOf(el) { return (el && el.dataset && el.dataset.oskType) || (el && el.type) || ''; }
  // THE one field form: every field the keyboard serves is put in it, here and
  // only here (idempotent), so every page and every field type behaves alike.
  function canonicalise(el) {
    if (el.type === 'email' || el.type === 'number') {
      el.dataset.oskType = el.type;
      if (el.type === 'email') {
        el.setAttribute('autocapitalize', 'none');
        el.setAttribute('autocorrect', 'off');
        el.setAttribute('spellcheck', 'false');
      }
      el.type = 'text';
      // Changing the type of a focused field puts its caret at the start; a
      // number/email field only ever appended, so keep the caret at the end
      // (a scanner typing into a just-converted quantity box stays a suffix).
      if (document.activeElement === el) {
        try { el.setSelectionRange(el.value.length, el.value.length); } catch (e) { /* not selectable */ }
      }
      syncValidity(el);
    }
    el.setAttribute('inputmode', 'none');
  }
  // A field typed as text loses the browser's own email / number checks
  // (checkValidity, the submit bubble, min/max/step). Keep them: a detached
  // input of the real type judges the value and the verdict is mirrored with
  // setCustomValidity, so every page script and form that asks the field
  // "are you valid?" gets the answer it got before the conversion. Required
  // stays the field's own (a text input still reports valueMissing).
  function syncValidity(el) {
    var kind = el.dataset && el.dataset.oskType;
    if (kind !== 'email' && kind !== 'number') return;
    var v = el.value;
    if (v === '') { el.setCustomValidity(''); return; }
    var probes = syncValidity.probes || (syncValidity.probes = {});
    var p = probes[kind] || (probes[kind] = document.createElement('input'));
    p.type = kind;
    ['min', 'max', 'step'].forEach(function (a) {
      if (el.hasAttribute(a)) p.setAttribute(a, el.getAttribute(a)); else p.removeAttribute(a);
    });
    p.value = v.trim();
    var bad = false;
    if (kind === 'number') bad = p.value === '' || !p.validity.valid;
    else bad = !p.validity.valid;
    if (!bad) { el.setCustomValidity(''); return; }
    // The probe's own message (range, step, email shape) when it has one; a
    // number probe sanitises "3x7" to "" and has none, so the page's locale
    // text (<body data-osk-invalid-*>, en.json osk.invalid_*) is used. The
    // last fallback is the field's real type: never an empty message, which
    // would make the field valid again.
    var ds = (document.body && document.body.dataset) || {};
    el.setCustomValidity(p.validationMessage || (kind === 'email' ? ds.oskInvalidEmail : ds.oskInvalidNumber) || kind);
  }
  document.addEventListener('input', function (ev) { syncValidity(ev.target); }, true);
  document.addEventListener('change', function (ev) { syncValidity(ev.target); }, true);
  // A page script can set the value without an event; re-judge the form's
  // converted fields just before a submit button acts (click precedes the
  // browser's own validation).
  document.addEventListener('click', function (ev) {
    var b = ev.target && ev.target.closest ? ev.target.closest('button, input[type=submit]') : null;
    var f = b && b.form;
    if (!f) return;
    var els = f.querySelectorAll('[data-osk-type]');
    for (var i = 0; i < els.length; i++) syncValidity(els[i]);
  }, true);
  function guardField(el) {
    if (!enabled || !wantsOSK(el)) return;
    if (oskGuarded.has(el)) {
      // Already guarded, but a page script turned it back into an email/number
      // field (setAttribute('type', 'email')): no selection API again, so
      // setRangeText would throw. The observer's `type` filter lands here.
      if (el.type === 'email' || el.type === 'number') canonicalise(el);
      return;
    }
    oskGuarded.add(el);
    if (el.dataset.oskPrevInputmode === undefined) {
      el.dataset.oskPrevInputmode = el.getAttribute('inputmode') || '';
    }
    canonicalise(el);
  }

  function guardSweep(root) {
    if (!enabled) return;
    var els = (root || document).querySelectorAll('input, textarea');
    for (var i = 0; i < els.length; i++) guardField(els[i]);
  }

  function build() {
    osk = document.createElement('div');
    osk.id = 'osk';
    osk.setAttribute('dir', 'ltr');
    // Keys must never steal focus from the input, so pointerdown is always
    // preventDefault-ed here — but that means activation can't bind to
    // `click`: WebKitGTK (the kiosk's real browser, Wayland/labwc, raw
    // touch) never synthesizes a `click` after a canceled `pointerdown`,
    // even though the Pointer Events spec says it SHOULD (ut-docs#1219,
    // verified live on Pi5-1) — so a click-bound key is dead under touch on
    // the actual device. Desktop Chromium/WebKit both still fire click
    // there, which is why e2e (mouse-driven) and desktop testing never
    // caught this. `pointerup` is the one event that fires reliably for
    // both touch and mouse on every tested engine.
    osk.addEventListener('pointerdown', function (ev) {
      ev.preventDefault();
      lastKeyTapAt = Date.now();
      clearTimeout(lpTimer);
      altFired = false;
      var held = ev.target.closest('button[data-k]');
      if (held && layer === 'letters' && alternates(held.dataset.k)) {
        lpTimer = setTimeout(function () { altFired = true; openAlt(held); }, LONG_PRESS_MS);
      }
    });
    osk.addEventListener('pointercancel', function () { clearTimeout(lpTimer); });
    // A held finger must open the accent strip, not the browser's own menu.
    osk.addEventListener('contextmenu', function (ev) { ev.preventDefault(); });
    // ut-docs#3274: iOS WebKit ignores the cancelled pointerdown for focus.
    // Its tap gesture moves focus AFTER pointerup, via the synthetic
    // mousedown, so cancel that too; the focusout keep-focus path below
    // covers a WebKit that moves focus without dispatching it.
    osk.addEventListener('mousedown', function (ev) { ev.preventDefault(); });
    osk.addEventListener('pointerup', function (ev) {
      lastKeyTapAt = Date.now();
      clearTimeout(lpTimer);
      // The lift of the long press that opened the accent strip types nothing.
      if (altFired) { altFired = false; return; }
      var alt = ev.target.closest('button[data-alt]');
      if (alt) { closeAlt(); typeChar(alt.dataset.alt); return; }
      var lang = ev.target.closest('button[data-lang]');
      if (lang) { chooseLayout(lang.dataset.lang); return; }
      closeAlt();
      var btn = ev.target.closest('button[data-k]');
      if (btn) press(btn.dataset.k);
    });
    document.body.appendChild(osk);
  }

  // ut-docs#2971: the numeric pad's decimal key types the shop language's
  // separator (',' on de/es/fr/it/nl/pt/tr — <body data-number-decimal>)
  // into a field whose reader accepts either: those carry data-money-local
  // (httpx.MoneyPatternLocalAttr / PercentPatternLocalAttr — ParseMoneyMajor,
  // ParsePercentBP, utCurrency.toMinor). Any other numeric field keeps '.',
  // since its reader may be dot-only (strconv.ParseFloat, type=number).
  //
  // ut-docs#7720: a phone field (type="tel" or an original inputmode="tel")
  // gets '+' there instead, so "+44 ..." can be typed on a kiosk Pi with no
  // OS keyboard; it never gets the comma swap.
  function isPhoneField(el) {
    if (!el) return false;
    var im = el.dataset.oskPrevInputmode !== undefined
      ? el.dataset.oskPrevInputmode
      : (el.getAttribute('inputmode') || '');
    return el.type === 'tel' || im === 'tel';
  }

  function decimalKey() {
    if (isPhoneField(current)) return '+';
    if (!current || kindOf(current) === 'number' || !current.hasAttribute('data-money-local')) return '.';
    return document.body.dataset.numberDecimal === ',' ? ',' : '.';
  }

  function layout() {
    return DATA.layouts[active] || DATA.layouts[latinLayoutId()] || null;
  }

  // Shift on a layout whose shift is "upper": letters type upper-case, in the
  // layout's own locale (tr: i -> İ, de: ß -> SS). An explicit shift layer
  // (ar, fa) types its keys as they are.
  function upperCase() {
    var L = layout();
    return layer === 'letters' && shift && L && L.shift === 'upper';
  }
  function cased(k) {
    return upperCase() && !FN_KEYS[k] ? k.toLocaleUpperCase(layout().locale) : k;
  }
  function alternates(k) {
    // The barcode/scan field types plain Latin only: no accents there.
    if (latinOnly) return null;
    var L = layout();
    var a = L && L.longpress && L.longpress[k];
    return a && a.length ? a : null;
  }

  function bottomRow(swapKey, L) {
    var row = [swapKey];
    if (!latinOnly && DATA.order.length > 1) row.push('LANG');
    return row.concat([L.punct[0], 'SPACE', L.punct[1], '↵']);
  }

  function langLabel() {
    return document.body.getAttribute('data-osk-language') || '';
  }

  // Arabic-script combining marks (a range, not \p{Mn}: older kiosk WebKit).
  var COMBINING = /^[\u0610-\u061A\u064B-\u065F\u0670\u06D6-\u06ED]+$/;

  var GLOBE_SVG = '<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true" focusable="false">' +
    '<circle cx="12" cy="12" r="9" fill="none" stroke="currentColor" stroke-width="1.8"/>' +
    '<path d="M3 12h18M12 3c2.5 2.7 3.8 5.7 3.8 9s-1.3 6.3-3.8 9c-2.5-2.7-3.8-5.7-3.8-9S9.5 5.7 12 3z" ' +
    'fill="none" stroke="currentColor" stroke-width="1.8"/></svg>';

  function render() {
    var prevHeight = osk.getBoundingClientRect().height;
    closeAlt();
    osk.innerHTML = '';
    osk.style.minBlockSize = '';
    var L = layout();
    if (layer === 'menu') { renderMenu(prevHeight); return; }
    var numPad = layer === 'num' || layer === 'numSigned';
    var dec = numPad ? decimalKey() : '.';
    var rows;
    if (numPad) rows = NUM_LAYERS[layer];
    else if (!L) rows = [];
    else if (layer === 'sym') rows = DATA.symbols.concat([bottomRow('ABC', L)]);
    else rows = (shift && Array.isArray(L.shift) ? L.shift : L.letters).concat([bottomRow('?123', L)]);
    rows.forEach(function (row) {
      var r = document.createElement('div');
      r.className = 'osk-row' + (numPad ? ' osk-num' : '');
      row.forEach(function (k) {
        if (numPad && k === '.') k = dec;
        var b = document.createElement('button');
        b.type = 'button';
        b.dataset.k = k;
        b.className = 'osk-key' +
          (k === 'SPACE' ? ' osk-space' : '') +
          (FN_KEYS[k] && k !== 'SPACE' ? ' osk-fn' : '') +
          (k === 'LANG' ? ' osk-lang-key' : '') +
          (layer === 'letters' && alternates(k) ? ' osk-has-alt' : '') +
          (k === '⇧' && shiftLatched ? ' osk-caps' : (k === '⇧' && shift ? ' osk-on' : ''));
        if (k === 'SPACE') {
          // Space names the layout in use, as phone keyboards do.
          b.textContent = L && !numPad ? L.name : '';
        } else if (k === 'LANG') {
          b.innerHTML = GLOBE_SVG;
          b.appendChild(document.createTextNode(L.short));
          b.setAttribute('aria-label', langLabel());
          b.setAttribute('aria-haspopup', 'true');
        } else if (L && L.labels && L.labels[k]) {
          b.textContent = L.labels[k];
          b.classList.add('osk-small');
        } else {
          // A lone combining mark (Arabic/Persian harakat) is drawn on a
          // dotted circle so the key is readable; it still types the mark.
          b.textContent = COMBINING.test(k) ? '◌' + k : cased(k);
        }
        r.appendChild(b);
      });
      osk.appendChild(r);
    });
  }

  // The globe's language list, in the keyboard's own space (same height, so
  // nothing on the page moves). A tap on a language switches and goes back
  // to its letters.
  function renderMenu(prevHeight) {
    if (prevHeight > 0) osk.style.minBlockSize = prevHeight + 'px';
    var menu = document.createElement('div');
    menu.className = 'osk-menu';
    menu.setAttribute('role', 'group');
    menu.setAttribute('aria-label', langLabel());
    var title = document.createElement('div');
    title.className = 'osk-menu-title';
    title.textContent = langLabel();
    menu.appendChild(title);
    var grid = document.createElement('div');
    grid.className = 'osk-menu-grid';
    DATA.order.forEach(function (id) {
      var L = DATA.layouts[id];
      if (!L) return;
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'osk-key osk-lang' + (id === active ? ' osk-on' : '');
      b.dataset.lang = id;
      b.setAttribute('aria-pressed', id === active ? 'true' : 'false');
      b.setAttribute('lang', L.locale);
      b.setAttribute('dir', L.dir);
      // The tick, not only the colour, marks the layout in use.
      b.textContent = (id === active ? '✓ ' : '') + L.name;
      grid.appendChild(b);
    });
    menu.appendChild(grid);
    osk.appendChild(menu);
  }

  function chooseLayout(id) {
    if (!DATA.layouts[id]) return;
    active = id;
    try { localStorage.setItem(LAYOUT_STORE, id); } catch (e) { /* storage off: this page only */ }
    layer = 'letters';
    shift = false;
    shiftLatched = false;
    applyFieldDir(current);
    render();
    updateReservedHeight();
  }

  // Typing Arabic or Persian into a field that has no direction of its own:
  // dir="auto" lets the browser put the caret and text right-to-left while
  // the text starts with an RTL letter, and numbers keep their own order
  // (nothing is reversed: insert() writes logical order). Never overrides a
  // field's own dir.
  function applyFieldDir(el) {
    var L = layout();
    if (!el || !L || L.dir !== 'rtl' || el.hasAttribute('dir')) return;
    el.setAttribute('dir', 'auto');
  }

  function closeAlt() {
    if (!osk) return;
    var old = osk.querySelector('.osk-alt');
    if (old) old.remove();
  }

  // The accent strip above a long-pressed key: a separate tap picks one.
  function openAlt(btn) {
    var alts = alternates(btn.dataset.k);
    if (!alts || !btn.isConnected) return;
    closeAlt();
    var strip = document.createElement('div');
    strip.className = 'osk-alt';
    strip.setAttribute('role', 'group');
    alts.forEach(function (a) {
      var ch = cased(a);
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'osk-key';
      b.dataset.alt = ch;
      b.textContent = ch;
      strip.appendChild(b);
    });
    osk.appendChild(strip);
    var kr = btn.getBoundingClientRect(), or = osk.getBoundingClientRect();
    var w = strip.offsetWidth, h = strip.offsetHeight;
    var start = Math.max(4, Math.min(kr.left - or.left, or.width - w - 4));
    strip.style.insetInlineStart = start + 'px';
    strip.style.insetBlockStart = (kr.top - or.top - h - 6) + 'px';
  }

  function typeChar(ch) {
    insert(ch);
    // Only the momentary one-shot clears after a char; a latch persists
    // until the Shift key itself is tapped again (press()'s case '⇧').
    if (shift && !shiftLatched) { shift = false; render(); }
  }

  // ut-docs#1998: the CSS reservations (body.osk-padded, .payment-overlay,
  // .item-form-modal — app.css) used to hardcode 15.5rem, which drifted
  // ~1.45rem short of the keyboard's real rendered height (288px measured
  // at this build's 17px root font-size) — masked only by an unrelated
  // container's own bottom padding absorbing the shortfall. Rather than
  // hardcode a corrected number (which would just drift again the next
  // time the root font-size, #osk's own layout, or env(safe-area-inset-
  // bottom) changes), measure the real thing and let CSS read that.
  // getBoundingClientRect().height already includes #osk's own padding
  // (the safe-area-inset-bottom compensation) and border, so this is the
  // exact space the keyboard occupies, not an approximation of it. Every
  // layer (NUM_LAYERS / osk-layouts.js) currently renders exactly 5 rows via fixed-height
  // keys (.osk-key's min-block-size), so the real height doesn't vary
  // between layers today — but this is still called after every layer
  // switch (press()'s '?123'/'ABC' cases, below), not just once per show(),
  // so that invariant is enforced rather than assumed: a future layer
  // gaining/losing a row re-measures itself automatically instead of
  // silently under/over-reserving. The `h !== lastReservedHeight` guard
  // (also what keeps the resize listener below cheap) means this costs
  // nothing extra when the height hasn't actually changed.
  var lastReservedHeight = 0;
  function updateReservedHeight() {
    if (!osk) return;
    var h = osk.getBoundingClientRect().height;
    // A zero/negative reading means #osk isn't actually laid out yet (e.g.
    // called before osk-open's display:block has taken effect) — leave the
    // previous value (or CSS's own static fallback) rather than reserving
    // no space at all for a keyboard that IS about to show.
    if (h > 0 && h !== lastReservedHeight) {
      document.documentElement.style.setProperty('--osk-reserved-height', h + 'px');
      lastReservedHeight = h;
    }
  }

  // The one edit path: every field is in the canonical form (see canonicalise),
  // so every field has a selection and takes setRangeText. No `value +=`
  // fallback exists any more; a script write to a focused field's value is what
  // restarts Android's input connection.
  // maxlength: setRangeText is a script edit, which the browser's own maxlength
  // check never sees (it only limits what a user types). Without this the keys
  // typed past the limit, which the form then refused or the server cut. The
  // text is trimmed to the room left after the selection it replaces.
  function fitMaxLength(text) {
    var max = current.maxLength;
    if (typeof max !== 'number' || max < 0) return text;
    var room = max - (current.value.length - (current.selectionEnd - current.selectionStart));
    var out = '';
    for (var ch of text) {
      if (out.length + ch.length > room) break;
      out += ch;
    }
    return out;
  }

  function insert(text) {
    if (!current) return;
    guardField(current);
    text = fitMaxLength(text);
    if (text === '') return;
    current.setRangeText(text, current.selectionStart, current.selectionEnd, 'end');
    current.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function backspace() {
    if (!current) return;
    guardField(current);
    var s = current.selectionStart, e = current.selectionEnd;
    if (s === e && s > 0) s -= 1;
    current.setRangeText('', s, e, 'end');
    current.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function press(k) {
    switch (k) {
      case '⌫': backspace(); return;
      case '⇧':
        var nowTap = Date.now();
        if (shiftLatched) {
          // A tap while latched always clears the latch back to no-shift —
          // never back to a fresh one-shot (that would need a third tap to
          // turn off, which reads as broken, not as a keyboard).
          shiftLatched = false;
          shift = false;
        } else if (shift && (nowTap - lastShiftTap) <= SHIFT_LATCH_MS) {
          // Second tap while the first tap's one-shot is still armed (no
          // char typed in between, or this would already be false) and
          // within the window: latch. `shift` is already true.
          shiftLatched = true;
        } else {
          shift = !shift;
        }
        lastShiftTap = nowTap;
        render();
        return;
      case '?123': layer = 'sym'; render(); updateReservedHeight(); return;
      case 'ABC': layer = 'letters'; render(); updateReservedHeight(); return;
      case 'LANG': layer = 'menu'; render(); return;
      case 'SPACE': insert(' '); return;
      case '↵':
        if (current && current.tagName === 'TEXTAREA' && current.dataset.oskEnter === 'newline') {
          insert('\n');
          return;
        }
        if (current) {
          var form = current.form;
          var el = current;
          hide();
          el.blur();
          if (form) implicitSubmit(form);
        }
        return;
      default:
        typeChar(cased(k));
    }
  }

  // ut-docs#6180: ↵ must obey the HTML implicit-submission rule, as a
  // physical keyboard's Enter does. Blindly calling requestSubmit() did a
  // native GET reload on forms that never submit natively (several text
  // fields, no submit button, e.g. the receipt designer), losing edits.
  var BLOCKS_IMPLICIT = /^(text|search|url|tel|email|password|date|month|week|time|datetime-local|number)$/;
  function implicitSubmit(form) {
    var def = null, blockers = 0;
    for (var i = 0; i < form.elements.length; i++) {
      var f = form.elements[i];
      var tag = f.tagName;
      var type = (f.type || '').toLowerCase();
      if (!def && ((tag === 'BUTTON' && (type === 'submit' || type === '')) ||
          (tag === 'INPUT' && (type === 'submit' || type === 'image')))) def = f;
      if (tag === 'INPUT' && BLOCKS_IMPLICIT.test(type)) blockers++;
    }
    if (def) { if (!def.disabled) def.click(); return; }
    if (blockers > 1) return;
    if (typeof form.requestSubmit === 'function') form.requestSubmit();
    else form.submit();
  }

  function show(el) {
    // Re-tapping the field the OSK is already open for (caret placement)
    // must not reset the layer/shift or re-trigger the smooth scroll.
    if (current === el && osk && osk.classList.contains('osk-open')) return;
    current = el;
    // ut-docs#2815: the first tap on a filled numeric field selects it, so
    // the first key REPLACES the amount. Inserting at the tap's caret made
    // "5.00" + 6 = "5.006", which the price pattern refuses — Save then did
    // nothing and the old price stayed. A re-tap (the return above) still
    // places the caret for a partial edit.
    // A former type=number field (data-osk-type="number", typed as text since
    // 1220) keeps what it always did: the first key goes AFTER the value
    // ("12" + 5 = "125", the quantity box), wherever the tap or a script focus
    // left the caret (a tap near the left edge put it at 0: "512", review 1220
    // S5). A re-tap on the open field is a deliberate caret placement and is
    // honoured (the return above), like in any text field.
    if (isNumeric(el) && el.value) {
      try {
        if (kindOf(el) === 'number') el.setSelectionRange(el.value.length, el.value.length);
        else el.select();
      } catch (e) { /* not selectable: keep the caret */ }
    }
    if (!osk) build();
    shift = false;
    shiftLatched = false;
    latinOnly = el.hasAttribute('data-osk-latin');
    active = latinOnly ? latinLayoutId() : preferredLayoutId();
    layer = isNumeric(el) ? (isSigned(el) ? 'numSigned' : 'num') : 'letters';
    if (layer === 'letters') applyFieldDir(el);
    render();
    osk.classList.add('osk-open');
    // Measure AFTER osk-open flips display:none -> block (getBoundingClientRect
    // reads 0 height while display:none) and BEFORE osk-padded starts relying
    // on the custom property it writes — same-tick, so there's no frame where
    // the padding applies against a stale/default reservation.
    updateReservedHeight();
    document.body.classList.add('osk-padded');
    // Suppress the native/OS on-screen keyboard while ours is up. Without
    // this, a real Android WebView shows BOTH: the page has no way to tell
    // Android "don't open your own IME," so it opens anyway on focus —
    // which resizes the WebView's viewport and breaks position:sticky/
    // fixed layout (confirmed live, real device, 2026-07-28: the status
    // bar ended up floating mid-screen, overlapping content) — while this
    // custom keyboard also tries to render in whatever space is left.
    // guardField() (above) already does this for every OSK-able field up
    // front, before it is ever focused (ut-docs#1022) — calling it again
    // here (idempotent: it no-ops once a field is in oskGuarded) is a
    // fallback for a field guardSweep() never reached (inserted between
    // sweeps by something other than htmx or a DOM mutation). The capture-
    // phase focusin guard (below) normally got there first.
    guardField(el);
    // Keep the focused field visible above the keyboard. Instant, not
    // smooth: a smooth scroll animates layout for ~300-500ms after the
    // keyboard opens, and any tap landing mid-animation (a fast operator
    // going straight for a button, or an automated test) hits stale
    // coordinates — with the ut-docs#213 layout that can mean the fixed
    // OSK sheet itself, which swallows the tap silently (caught as a
    // ~40% e2e flake in settings-osk.spec.ts once sale-screen-213.spec.ts
    // ran before it).
    setTimeout(function () {
      el.scrollIntoView({ block: 'center' });
      clearKeyboard(el);
    }, 60);
  }

  // ut-docs#5775: scrollIntoView({block:'center'}) centres the field in the
  // FULL viewport, but the keyboard covers the bottom ~288px, so on a short
  // viewport (1024x600) a ~48px field centred at 300px ends under the sheet
  // (which starts ~312px). Measure the real overlap and scroll it away —
  // instant (see above), vertical only, never past the field's own top edge.
  var OSK_GAP = 8;
  function clearKeyboard(el) {
    // hide() or a focus move inside the 60ms window: a hidden #osk reads
    // top=0, which would scroll the field to the top for nothing.
    if (!osk || !el.isConnected || current !== el || !osk.classList.contains('osk-open')) return;
    liftAbove(el, el);
  }

  // Tester round 3 (2026-12-16, 1024x600): what a field shows under itself
  // while typing (a customer search's results) went under the keyboard.
  // UTOSK.reveal(target) lifts target's bottom above the keyboard too, but
  // never moves the focused field (anchor) past its container's top edge,
  // so the field being typed in stays visible. No-op with the keyboard shut.
  window.UTOSK = window.UTOSK || {};
  window.UTOSK.reveal = function (target) {
    if (!osk || !current || !target || !target.isConnected || !osk.classList.contains('osk-open')) return;
    liftAbove(target, current);
  };

  function liftAbove(el, anchor) {
    var oskTop = osk.getBoundingClientRect().top;
    // A sticky action bar lifted above the keyboard (stock-take, ut-docs#5852)
    // also covers the field: clear whichever edge is higher.
    var bar = document.querySelector('.stocktake-bar');
    if (bar && !bar.contains(el) && bar.offsetParent !== null) {
      var barTop = bar.getBoundingClientRect().top;
      if (barTop > 0 && barTop < oskTop) oskTop = barTop;
    }
    var remaining = el.getBoundingClientRect().bottom - (oskTop - OSK_GAP);
    for (var a = el.parentElement; a && remaining > 0; a = a.parentElement) {
      var cs = getComputedStyle(a);
      var oy = cs.overflowY;
      if ((oy === 'auto' || oy === 'scroll') && a.scrollHeight > a.clientHeight) {
        // A field taller than the free space: keep its top inside this
        // container's visible top edge (and the viewport's). Revealing
        // something under the field: the field's own top is the limit.
        var r = anchor.getBoundingClientRect();
        var step = Math.min(remaining, r.top - Math.max(0, a.getBoundingClientRect().top) - OSK_GAP);
        if (step > 0) {
          var before = a.scrollTop;
          a.scrollTop = before + step;
          remaining -= a.scrollTop - before;
        }
      }
      // Inside a fixed overlay (item-form-modal, record-dialog…) scrolling
      // the page behind it can't move the field.
      if (cs.position === 'fixed') return;
    }
    if (remaining > 0) {
      var top = anchor.getBoundingClientRect().top;
      window.scrollBy(0, Math.min(remaining, top - OSK_GAP));
    }
  }

  function hide() {
    // Deliberately does NOT restore the field's original inputmode
    // (ut-docs#1022): guardField() sets inputmode="none" once, up front,
    // for the life of the page while OSK is enabled. Restoring it here on
    // every blur would reopen the exact race this fix closes — the native
    // keyboard racing ours — for any field a second tap ever lands on.
    // `enabled` can flip false→true mid-page (the touchstart listener,
    // above) — that direction only ever sweeps, never restores, so it
    // doesn't need handling here either. The one way it could go true→
    // false is the settings form's full page reload (web/ui/pages/
    // settings.html), which re-renders from scratch and never applies
    // this override in the first place when the new mode is "off" —
    // nothing left to restore there.
    current = null;
    // Belt-and-braces alongside show()'s own reset above: show() already
    // clears the latch on the next open, but a latch left set across a
    // hide-with-no-reopen (e.g. the operator finishes and walks away)
    // should not silently persist as UI state nothing is showing.
    shift = false;
    shiftLatched = false;
    clearTimeout(lpTimer);
    if (!osk) return;
    closeAlt();
    osk.classList.remove('osk-open');
    document.body.classList.remove('osk-padded');
  }

  // ut-docs#155: the OSK opens ONLY from a deliberate user action — a click/
  // tap on an OSK-able field, or a data-osk-toggle button. Programmatic focus
  // (the sale screen's load-time scan-field focus, the checkout-start button's delayed
  // .focus() for the scanner) must never pop it; this REVERSES the earlier
  // "catch up with the load-focused field at init" behavior, per the field
  // report. Click (not focusin) is the show trigger so that tapping the
  // already-focused scan input — which fires no focusin — still opens it.
  // The toggle must never steal focus (same rule as the OSK's own keys):
  // a button takes focus on pointerdown, which fires focusin -> hide()
  // BEFORE the toggle's own activation handler runs (ut-docs#1219: that
  // handler is now bound to pointerup, not click — see below) — the
  // handler then sees "closed" and re-opens, so the toggle races itself
  // and "close" only wins on lucky timing (caught as an e2e flake in
  // settings-osk.spec.ts once ut-docs#213 moved the tender panel and
  // shifted that timing).
  document.addEventListener('pointerdown', function (ev) {
    var t = ev.target.closest ? ev.target.closest('[data-osk-toggle]') : null;
    if (t) ev.preventDefault();
  });
  // Toggle activation binds to `pointerup`, same reasoning and same
  // WebKitGTK gap as the keys in build() above — its own pointerdown is
  // always preventDefault-ed (just above) so it can never rely on `click`.
  // Field-tap opening deliberately stays on `click` below (ut-docs#155's
  // deliberate-action rule): a plain input's pointerdown is never
  // preventDefault-ed, so its click survives untouched on every platform.
  document.addEventListener('pointerup', function (ev) {
    if (!enabled) return;
    var t = ev.target.closest ? ev.target.closest('[data-osk-toggle]') : null;
    if (!t) return;
    // Note: a toggle outside a <form> has no target and no-ops by design.
    var target = null, els = t.form ? t.form.elements : [];
    for (var i = 0; i < els.length; i++) {
      if (wantsOSK(els[i])) { target = els[i]; break; }
    }
    var open = osk && osk.classList.contains('osk-open');
    // Open for a DIFFERENT field (e.g. the qty pad): retarget to this
    // form's field instead of making the operator tap twice.
    if (open && (!target || current === target)) { hide(); return; }
    // `target.focus()` here fires focusout/focusin synchronously, which
    // calls deferHideCheck() (below) — and `pointerDown` is still true at
    // this point (its own `pointerup` listener, registered before this one,
    // hasn't run yet for THIS event) so it registers a one-shot `pointerup`
    // listener during this same dispatch. Per DOM semantics that listener
    // does not fire for the event currently being dispatched — only the
    // NEXT press flushes it. Benign, not a bug: hideIfFocusLeftOSK()
    // re-reads document.activeElement at fire time regardless of when that
    // is, so the delayed check can only ever hide when focus is genuinely
    // off an OSK field by then (independent review, ut-docs#1306).
    if (target) { target.focus(); show(target); }
  });
  document.addEventListener('click', function (ev) {
    if (!enabled) return;
    // The toggle no longer activates here (moved to pointerup, above) —
    // removing its click binding entirely is what keeps a platform that
    // DOES still fire click after pointerup (Android WebView) from
    // double-toggling; a toggle <button> never matches wantsOSK() anyway,
    // so this guard is really just documentation of that invariant.
    if (wantsOSK(ev.target)) show(ev.target);
  });
  // Re-check at fire time and hide only if focus has genuinely settled off
  // an OSK-able field — shared by both focusin and focusout below. Focus can
  // legitimately move AGAIN before this runs (e.g. the data-osk-toggle path:
  // pointerdown here, pointerup re-focuses an OSK-able field), so this never
  // hides unconditionally.
  function hideIfFocusLeftOSK() {
    var a = document.activeElement;
    if (!wantsOSK(a) && (!osk || !osk.contains(a))) hide();
  }
  // Whether *a* pointer press is currently in flight — down, but not yet
  // released. A single flag, not tracked per `pointerId`: under multi-touch
  // (two fingers down, one lifted) it can read `false` while a different
  // pointer is still genuinely down, falling back to the immediate timer
  // for that narrow window — accepted, because multi-touch is real touch,
  // already shielded from this race by implicit pointer capture (see
  // `enableFallback`'s own comment above). `pointercancel` (a touch scroll
  // gesture taking over mid-press, etc.) also clears it: without this, a
  // canceled press would leave it stuck `true`, and every focus change
  // after that would wait on a `pointerup` that may not arrive again for a
  // while.
  var pointerDown = false;
  document.addEventListener('pointerdown', function (ev) {
    pointerDown = true;
    // ut-docs#3274 review: only a blur whose most recent press was on the
    // keyboard is reclaimed — a tap on Save or the background within
    // KEY_TAP_FOCUS_MS of a key still closes it. A press's pointerdown
    // precedes its focus change on every engine.
    if (!(osk && osk.contains(ev.target))) lastKeyTapAt = 0;
  });
  document.addEventListener('pointerup', function () { pointerDown = false; });
  document.addEventListener('pointercancel', function () { pointerDown = false; });
  // Whether the CURRENT press already has a pending hide-check enqueued
  // (independent review, ut-docs#1306): the flag above only protects the
  // NEXT focus change from starting a fresh wait on a wedged press — it
  // does nothing for a check already waiting on THIS press's `pointerup`
  // once that press instead ends in `pointercancel` (a touch-scroll
  // takeover is routine on this exact touch-till hardware) or never
  // resolves at all (pointer released outside the window/tab, no capture).
  // Either way, a check enqueued below via `deferHideCheck` would otherwise
  // wait forever: `current` keeps pointing at the old field and the
  // `position:fixed` OSK sheet keeps covering the bottom of the screen —
  // which this file's own show() comment already documents as something
  // that "swallows the tap silently" — until some unrelated later press
  // happens to fire a `pointerup` and flush it.
  // Defers hideIfFocusLeftOSK() past whatever pointer press is currently in
  // flight (ut-docs#1306, same race class ut-docs#1262 fixed for the enable
  // path). hide() removes body.osk-padded, which on the sale screen reflows
  // the tender panel enough to matter (ut-docs#1231: confirmed live, tapping
  // the scan-row's "Add" submit button moved it ~200px). A press's
  // mousedown/mouseup/click are each hit-tested independently at a fixed
  // screen coordinate — no implicit capture the way a real touch tap gets —
  // so that reflow landing between mousedown and mouseup can shift the
  // still-in-flight tap's target out from under it and silently drop it.
  // The bug in the code this replaced: focusin/focusout fire as part of
  // mousedown, so scheduling the reflow via `setTimeout(fn, 0)` right then
  // still runs it almost immediately — long before mouseup/click for any
  // real, human-scale press (confirmed: a 120ms held press interleaves the
  // timeout BEFORE mouseup/click, not after — ut-docs#1262 review's own
  // instrumented probe, reproduced here for focusin/focusout specifically).
  // Waiting for THIS press's own `pointerup` instead of a fixed duration
  // closes the race for a press of any length, not just short ones —
  // `pointerup` only ever fires once an interaction's hit-testing is
  // already resolved, the same reasoning #1262 used to move its own trigger
  // from `pointerdown` to `click`. `settleMs` (0 for focusin, 50 for
  // focusout) is applied AFTER the press resolves, not instead of it — it's
  // the original grace window that lets a re-tap onto another OSK-able
  // field preempt the hide, unchanged from before this fix.
  function deferHideCheck(settleMs) {
    if (pointerDown) {
      // Whichever of these fires first flushes the check; `done` stops the
      // other two from running it a second time. `pointerup`/`pointercancel`
      // cover a press that resolves normally or gets cancelled (both are
      // real, ordinary outcomes — not just error paths). The 1s backstop is
      // for the residual case neither event fires for at all (e.g. the
      // pointer released outside the window, which gets no `pointerup`
      // without capture) — 1s is far longer than any real tap or hold this
      // file already reasons about (the review's own 120ms probe), so it
      // never races a still-genuinely-in-flight press, only ever catches
      // one that's already gone silent.
      var done = false;
      var run = function () {
        if (done) return;
        done = true;
        setTimeout(hideIfFocusLeftOSK, settleMs);
      };
      document.addEventListener('pointerup', run, { once: true });
      document.addEventListener('pointercancel', run, { once: true });
      setTimeout(run, 1000);
    } else {
      // No press in flight — this focus change came from something else
      // (keyboard Tab, a programmatic .focus() elsewhere), so nothing is
      // racing this reflow; the original next-tick/50ms defer is safe as-is.
      setTimeout(hideIfFocusLeftOSK, settleMs);
    }
  }
  document.addEventListener('focusin', function (ev) {
    if (!enabled) return;
    // Focus moving somewhere non-OSK-able closes the keyboard; opening is
    // click-only (above).
    if (wantsOSK(ev.target) || (osk && osk.contains(ev.target))) {
      // ut-docs#6980: script moved focus to ANOTHER OSK-able field while the
      // keyboard is open (the Settings grid search hands its query to the
      // sidebar search). Keys must follow the focus, or they keep typing into
      // the old, hidden field and every letter replaces the last.
      if (wantsOSK(ev.target) && ev.target !== current && current &&
          osk && osk.classList.contains('osk-open')) {
        show(ev.target);
      }
      return;
    }
    deferHideCheck(0);
  });
  document.addEventListener('focusout', function (ev) {
    // ut-docs#3274: a tap on one of our keys must never take the field's
    // focus. iOS WebKit blurs it anyway, just after the key's pointerup
    // (focus falls to <body>: iOS buttons aren't focusable), so a blur of
    // the field we're typing into, landing nowhere, right after a key tap,
    // is put back instead of closing the keyboard. hide() clears `current`
    // before the ↵ key's own blur, so that one still closes.
    var field = current;
    var to = ev.relatedTarget;
    if (field && ev.target === field && Date.now() - lastKeyTapAt < KEY_TAP_FOCUS_MS &&
        (!to || (osk && osk.contains(to)))) {
      setTimeout(function () {
        var a = document.activeElement;
        if (current === field && field.isConnected && (!a || a === document.body || (osk && osk.contains(a)))) {
          try { field.focus({ preventScroll: true }); } catch (e) { /* not focusable */ }
        }
      }, 0);
    }
    // If focus lands on another OSK-able field, its click re-shows it.
    deferHideCheck(50);
  });

  // ut-docs#1998: re-measure on resize/rotation while the keyboard is open —
  // a device rotation can change env(safe-area-inset-bottom), and a ui-scale
  // change (settings) changes the root font-size every rem-sized key/gap in
  // #osk resolves against. Both change the keyboard's real height without
  // ever calling show() again, so the reservation set at open-time alone
  // would go stale exactly the way the original hardcoded constant did.
  // No extra throttling needed beyond updateReservedHeight()'s own
  // lastReservedHeight guard (above) — a resize that doesn't actually
  // change #osk's height is already a cheap no-op there, so a `resize`
  // storm (window drag, etc.) doesn't turn into a storm of custom-
  // property writes/restyles.
  window.addEventListener('resize', function () {
    if (osk && osk.classList.contains('osk-open')) updateReservedHeight();
  });

  // On-demand affordance: reveal any data-osk-toggle buttons (they ship
  // hidden) whenever the OSK is available at all. Mode 'off' never reaches
  // here, so the buttons stay hidden there.
  // ut-docs#5300: optional root (also matched itself); the observer calls it
  // for hand-inserted nodes such as the utPostWithElevation PIN dialog.
  function updateToggles(root) {
    root = root || document;
    if (root.matches && root.matches('[data-osk-toggle]')) root.hidden = !enabled;
    var btns = root.querySelectorAll('[data-osk-toggle]');
    for (var i = 0; i < btns.length; i++) btns[i].hidden = !enabled;
  }
  updateToggles();
  // ut-docs#3807: a menu link swaps #ut-page (ADR-0098), bringing the sell
  // page's toggle back hidden; reveal it again on every swap.
  document.addEventListener('htmx:load', function () { updateToggles(); });
})();
