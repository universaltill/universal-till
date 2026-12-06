// On-screen keyboard for touch tills (kiosk Pis have no OS keyboard at all).
// Self-contained, offline (ADR-0003). Modes via <body data-osk>:
//   auto (default) — only when the device reports a coarse pointer (touch)
//   on / off       — force / disable
// Layouts follow the page locale (<html lang>): en, tr, fa, ar, de, es; a
// numeric pad serves number/tel/numeric-inputmode fields. Keys write into
// the focused input and fire an `input` event so HTMX/Alpine listeners run;
// Enter submits the input's form (requestSubmit → normal submit handlers),
// unless a textarea opts into `data-osk-enter="newline"`: then Enter types a
// line break and the keyboard stays open (ut-docs#6179).
(function () {
  'use strict';

  // Both declared up here, not lower down where they'd read more
  // naturally (next to guardField()/LAYOUTS's own users), because
  // guardSweep() already runs a few lines down (from the enabled/
  // touchstart setup) and, via guardField() → localeSupported(), needs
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
  var LAYOUTS = {
    en: [
      ['1','2','3','4','5','6','7','8','9','0'],
      ['q','w','e','r','t','y','u','i','o','p'],
      ['a','s','d','f','g','h','j','k','l'],
      ['⇧','z','x','c','v','b','n','m','⌫'],
      ['?123','CLEAR',',','SPACE','.','↵']
    ],
    tr: [
      ['1','2','3','4','5','6','7','8','9','0'],
      ['q','w','e','r','t','y','u','ı','o','p','ğ','ü'],
      ['a','s','d','f','g','h','j','k','l','ş','i'],
      ['⇧','z','x','c','v','b','n','m','ö','ç','⌫'],
      ['?123','CLEAR',',','SPACE','.','↵']
    ],
    fa: [
      ['۱','۲','۳','۴','۵','۶','۷','۸','۹','۰'],
      ['ض','ص','ث','ق','ف','غ','ع','ه','خ','ح','ج','چ'],
      ['ش','س','ی','ب','ل','ا','ت','ن','م','ک','گ'],
      ['ظ','ط','ز','ر','ذ','د','پ','و','⌫'],
      ['?123','CLEAR','،','SPACE','.','↵']
    ],
    ar: [
      ['١','٢','٣','٤','٥','٦','٧','٨','٩','٠'],
      ['ض','ص','ث','ق','ف','غ','ع','ه','خ','ح','ج','د'],
      ['ش','س','ي','ب','ل','ا','ت','ن','م','ك','ط'],
      ['ئ','ء','ؤ','ر','لا','ى','ة','و','ز','ظ','⌫'],
      ['?123','CLEAR','،','SPACE','.','↵']
    ],
    // QWERTZ, not QWERTY — z and y are swapped vs `en` (real German physical
    // keyboards), plus ü/ö/ä/ß where the real keyboard has them (ut-docs#1047).
    // Shift+ß has no traditional single-character uppercase: the Unicode
    // default (and 'de'-locale) case mapping is the two-character "SS" —
    // verified directly: 'ß'.toLocaleUpperCase('de') === 'SS' — and insert()
    // already accepts multi-character strings via setRangeText, so the
    // existing `k.toLocaleUpperCase(baseLayout())` call in press()/render()
    // needs no special-casing to produce this correctly.
    de: [
      ['1','2','3','4','5','6','7','8','9','0'],
      ['q','w','e','r','t','z','u','i','o','p','ü'],
      ['a','s','d','f','g','h','j','k','l','ö','ä'],
      ['⇧','y','x','c','v','b','n','m','ß','⌫'],
      ['?123','CLEAR',',','SPACE','.','↵']
    ],
    // QWERTY base + the accented vowels and ñ needed for real Spanish words
    // (ut-docs#1047) — same "append the extra glyphs to the ends of the
    // existing rows" shape `tr` already uses above, not a new dead-key/
    // accent-layer mechanism. toLocaleUpperCase already maps each of these
    // to its own accented uppercase (á → Á, ñ → Ñ, …) with no special-casing.
    // ñ sits directly after l (not after í) — that's its real position on
    // both the physical Spanish ISO keyboard and the ES mobile keyboards,
    // and the single most position-critical key for a Spanish operator
    // (independent review, ut-docs#1047: an earlier draft put í between l
    // and ñ, displacing it).
    es: [
      ['1','2','3','4','5','6','7','8','9','0'],
      // ü appended at the end, same "append to the row" pattern as
      // tr/de above — needed for güe/güi words (pingüino, bilingüe,
      // ut-docs#1147). No dead-key mechanism, so this is the only way
      // to reach it.
      ['q','w','e','r','t','y','u','i','o','p','á','é','ü'],
      ['a','s','d','f','g','h','j','k','l','ñ','í'],
      ['⇧','z','x','c','v','b','n','m','ó','ú','⌫'],
      ['?123','CLEAR',',','SPACE','.','↵']
    ],
    sym: [
      ['1','2','3','4','5','6','7','8','9','0'],
      ['@','#','£','$','€','%','&','*','(',')'],
      ['-','_','+','=','/',':',';','"','\''],
      // ¡/¿ live in the shared sym layer, not the es-specific layout —
      // every locale benefits from inverted punctuation on ?123
      // (ut-docs#1148), placed next to their non-inverted counterparts.
      ['!','¡','?','¿','~','<','>','[',']','⌫'],
      ['ABC','CLEAR',',','SPACE','.','↵']
    ],
    num: NUM_ROWS.concat([['CLEAR','↵']]),
    // Same digits/decimal/backspace rows as `num` (NUM_ROWS, above), plus a
    // literal '-' key (ut-docs#1276) for the subset of numeric fields whose
    // own HTML `pattern` declares they accept a leading minus (see
    // isSigned(), below) — a cash-adjustment/payout amount, a stock-
    // adjustment quantity. Kept as a SEPARATE layout rather than always
    // showing '-' on `num`: most numeric fields (item quantities, tax
    // rates, fee percentages, …) have no legitimate negative value, and a
    // stray minus key there would just be one more way to submit garbage.
    // '-' isn't a special key in press() — it falls through to the same
    // default insert() every digit/`.` already uses, so no press() change
    // is needed to wire it up.
    numSigned: NUM_ROWS.concat([['CLEAR','-','↵']])
  };

  var mode = (document.body.dataset.osk || 'auto');
  if (mode === 'off') return;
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
    // Known residual gap, accepted (ut-docs#1262 review, non-blocking): the
    // enable itself only takes effect inside the deferred timeout, so on
    // the very FIRST tap of a misdetected device, the tapped field is
    // FOCUSED (and the native keyboard's open/closed fate decided at focus
    // time, per this file's own ut-docs#1022/#155 handling above) before
    // guardSweep() has run — that one field can still pop the native
    // keyboard once. Every tap after that first one, on this or any other
    // field, is correctly guarded. Strictly better than the status quo this
    // ticket reports (native keyboard forever), not a regression against
    // any currently-passing case, and the same shape of gap the touchstart
    // path itself carries on a genuinely fresh page's very first touch.
    var enableFallback = function () {
      window.removeEventListener('click', enableFallback);
      setTimeout(function () {
        if (enabled) return; // touchstart's own handler may have already run
        enabled = true;
        guardSweep(document);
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

  var osk = null, current = null, shift = false, layer = '';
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

  function baseLayout() {
    var lang = (document.documentElement.lang || 'en').slice(0, 2);
    return LAYOUTS[lang] ? lang : 'en';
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
    return el.type === 'number' || el.type === 'tel' || im.match(/^(numeric|decimal|tel)$/);
  }

  // Whether LAYOUTS has a real (non-'en'-fallback) entry for the page's own
  // locale — ut-docs#1022 review: LAYOUTS only covers en/tr/fa/ar, but the
  // shop locale can be anything a language plugin ships (de, es, ...).
  // guardField() uses this to decide whether pre-suppressing the native
  // keyboard is actually safe for a given field — see there for why.
  function localeSupported() {
    return !!LAYOUTS[(document.documentElement.lang || 'en').slice(0, 2)];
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
    return el.type !== 'number' && /^\^?-\?/.test(pattern);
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
  // (oskGuarded/LAYOUTS are both declared at the top of the file — see the
  // comment there for why.)
  //
  // Gated on `enabled`, same as guardSweep() below — not just for symmetry:
  // the MutationObserver calls guardField() directly on every added node,
  // bypassing guardSweep()'s own gate, so without this an OSK-able field
  // arriving as a top-level swapped-in node (an htmx outerHTML swap whose
  // response root IS the field, an Alpine x-for clone, an oob swap) would
  // get suppressed even while OSK is fully disabled (ut-docs#1022 review).
  //
  // Non-numeric fields are additionally skipped when localeSupported() is
  // false: LAYOUTS has no layout for every locale a language plugin can
  // ship (e.g. de, es — ut-docs#1022 review), and suppressing the native
  // keyboard there with no usable replacement would trade "both keyboards
  // pop, awkwardly" for "no keyboard at all, ever" — strictly worse for
  // exactly the shops those locales serve. Numeric entry is exempt because
  // the 'num' layer is just digits, which every locale can already use.
  function guardField(el) {
    if (!enabled || !wantsOSK(el) || oskGuarded.has(el)) return;
    if (!isNumeric(el) && !localeSupported()) return;
    oskGuarded.add(el);
    if (el.dataset.oskPrevInputmode === undefined) {
      el.dataset.oskPrevInputmode = el.getAttribute('inputmode') || '';
    }
    el.setAttribute('inputmode', 'none');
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
      // A second finger on any key stops a running repeat (its own key still
      // acts on its pointerup).
      // Its release must then do nothing (it neither repeats nor deletes once
      // more): remember the pointer until its own pointerup/pointercancel.
      if (bsHold) { stopRepeat(); swallowed[bsHold.id] = true; bsHold = null; }
      var bsBtn = ev.target.closest && ev.target.closest('button[data-k="⌫"]');
      if (bsBtn && current) {
        bsHold = { id: ev.pointerId, field: current, btn: bsBtn, fired: false, timer: 0, interval: 0 };
        bsHold.timer = setTimeout(beginRepeat, BS_HOLD_DELAY_MS);
      }
    });
    // Long-press must not open a context menu / callout on touch WebViews.
    osk.addEventListener('contextmenu', function (ev) { ev.preventDefault(); });
    // ut-docs#3274: iOS WebKit ignores the cancelled pointerdown for focus.
    // Its tap gesture moves focus AFTER pointerup, via the synthetic
    // mousedown, so cancel that too; the focusout keep-focus path below
    // covers a WebKit that moves focus without dispatching it.
    osk.addEventListener('mousedown', function (ev) { ev.preventDefault(); });
    osk.addEventListener('pointerup', function (ev) {
      lastKeyTapAt = Date.now();
      if (swallowed[ev.pointerId]) { delete swallowed[ev.pointerId]; return; }
      var h = bsHold;
      if (h && ev.pointerId === h.id) {
        bsHold = null;
        stopTimers(h);
        if (h.fired) return; // the hold already deleted; release adds nothing
      }
      var btn = ev.target.closest('button[data-k]');
      if (btn) press(btn.dataset.k);
    });
    document.body.appendChild(osk);
    // Release/cancel anywhere (a mouse released outside #osk never reaches
    // osk's own listener), a slide off the key, or the page going away all
    // end the repeat. No setPointerCapture: a slide to another key must keep
    // typing that key on release as before (#1219).
    function endHold(ev) {
      if (bsHold && ev.pointerId === bsHold.id) { stopRepeat(); if (ev.type === 'pointercancel') bsHold = null; }
    }
    document.addEventListener('pointerup', function (ev) {
      if (!bsHold || ev.pointerId !== bsHold.id) return;
      // Inside #osk its own listener (after this capture one) decides tap vs
      // hold; a release anywhere else just ends the hold for good.
      if (osk.contains(ev.target)) { stopRepeat(); return; }
      stopRepeat();
      bsHold = null;
    }, true);
    document.addEventListener('pointercancel', endHold, true);
    // Bubble phase: runs after #osk's own pointerup; drops the marker when
    // the cancelled finger lifts anywhere, or the browser cancels it.
    function forgetSwallowed(ev) { delete swallowed[ev.pointerId]; }
    document.addEventListener('pointerup', forgetSwallowed);
    document.addEventListener('pointercancel', forgetSwallowed);
    document.addEventListener('pointermove', function (ev) {
      if (!bsHold || ev.pointerId !== bsHold.id) return;
      var under = document.elementFromPoint(ev.clientX, ev.clientY);
      if (!under || under.closest('button') !== bsHold.btn) stopRepeat();
    }, true);
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState !== 'visible') stopRepeat();
    });
    window.addEventListener('blur', stopRepeat);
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
    if (!current || current.type === 'number' || !current.hasAttribute('data-money-local')) return '.';
    return document.body.dataset.numberDecimal === ',' ? ',' : '.';
  }

  function render() {
    var rows = LAYOUTS[layer];
    var numPad = layer === 'num' || layer === 'numSigned';
    var dec = numPad ? decimalKey() : '.';
    var ds = document.body.dataset;
    stopRepeat(); // a re-render replaces the held button (ut-docs#7828)
    osk.innerHTML = '';
    rows.forEach(function (row) {
      var r = document.createElement('div');
      r.className = 'osk-row';
      row.forEach(function (k) {
        if (numPad && k === '.') k = dec;
        // ut-docs#7828: no Clear on a textarea (one mis-tap would wipe a
        // multi-line note with no undo); the row keeps its other keys.
        if (k === CLEAR_KEY && current && current.tagName === 'TEXTAREA') return;
        var b = document.createElement('button');
        b.type = 'button';
        b.dataset.k = k;
        b.className = 'osk-key' +
          (k === 'SPACE' ? ' osk-space' : '') +
          (k.length > 1 && k !== 'SPACE' && k !== 'لا' ? ' osk-fn' : '') +
          (k === CLEAR_KEY ? ' osk-clear' : '') +
          (k === '⇧' && shiftLatched ? ' osk-caps' : (k === '⇧' && shift ? ' osk-on' : ''));
        var label = k === 'SPACE' ? '' : (shift && k.length === 1 ? k.toLocaleUpperCase(baseLayout()) : k);
        if (k === CLEAR_KEY) {
          // Localized word from <body data-osk-clear>; glyph only if absent.
          label = ds.oskClear || '\u2327';
          b.dir = 'auto';
        } else if (k === '⌫' && ds.oskBackspace) {
          b.setAttribute('aria-label', ds.oskBackspace);
          b.title = ds.oskBackspace;
        }
        b.textContent = label;
        r.appendChild(b);
      });
      osk.appendChild(r);
    });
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
  // layer (LAYOUTS, above) currently renders exactly 5 rows via fixed-height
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

  function insert(text) {
    if (!current) return;
    if (typeof current.setRangeText === 'function' && current.type !== 'number' && current.type !== 'email') {
      current.setRangeText(text, current.selectionStart, current.selectionEnd, 'end');
    } else {
      current.value += text; // number/email inputs don't expose a selection
    }
    current.dispatchEvent(new Event('input', { bubbles: true }));
  }

  // ut-docs#7828: hold-to-repeat backspace + Clear key. Activation stays on
  // pointerup (ut-docs#1219); a hold fires one deletion at BS_HOLD_DELAY_MS,
  // then one every BS_REPEAT_MS, and its release is swallowed.
  var CLEAR_KEY = 'CLEAR';
  var BS_HOLD_DELAY_MS = 500;
  var BS_REPEAT_MS = 75;
  var swallowed = {}; // pointerIds whose hold a second finger cancelled
  var bsHold = null; // { id, field, btn, fired, timer, interval }

  function stopTimers(h) {
    if (h.timer) { clearTimeout(h.timer); h.timer = 0; }
    if (h.interval) { clearInterval(h.interval); h.interval = 0; }
    if (h.btn) h.btn.classList.remove('osk-held');
  }
  // Stops the repeat but keeps bsHold (fired stays true) so the later
  // release is still swallowed instead of deleting once more.
  function stopRepeat() {
    if (bsHold) stopTimers(bsHold);
  }
  function holdValid() {
    return !!bsHold && current === bsHold.field && current.isConnected &&
      osk && osk.classList.contains('osk-open') && document.visibilityState === 'visible';
  }
  function repeatStep() {
    if (!holdValid()) { stopRepeat(); return; }
    backspace();
    lastKeyTapAt = Date.now(); // iOS focus-reclaim window (#3274) over a long hold
    if (current.value === '') stopRepeat();
  }
  function beginRepeat() {
    if (!bsHold) return;
    bsHold.timer = 0;
    if (!holdValid()) { stopRepeat(); return; }
    bsHold.fired = true;
    bsHold.btn.classList.add('osk-held');
    repeatStep();
    if (bsHold && bsHold.fired && holdValid() && current.value !== '' && !bsHold.interval) {
      bsHold.interval = setInterval(repeatStep, BS_REPEAT_MS);
    }
  }
  function clearField() {
    if (!current) return;
    var bad = current.validity && current.validity.badInput; // type=number: text shown, value===''
    if (current.value === '' && !bad) return;
    current.value = '';
    try {
      if (current.type !== 'number' && current.type !== 'email') current.setSelectionRange(0, 0);
    } catch (e) { /* not selectable */ }
    current.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function backspace() {
    if (!current) return;
    if (typeof current.setRangeText === 'function' && current.type !== 'number' && current.type !== 'email') {
      var s = current.selectionStart, e = current.selectionEnd;
      if (s === e && s > 0) s -= 1;
      current.setRangeText('', s, e, 'end');
    } else {
      current.value = current.value.slice(0, -1);
    }
    current.dispatchEvent(new Event('input', { bubbles: true }));
  }

  function press(k) {
    switch (k) {
      case '⌫': backspace(); return;
      case CLEAR_KEY: clearField(); return;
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
      case 'ABC': layer = baseLayout(); render(); updateReservedHeight(); return;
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
        insert(shift && k.length === 1 ? k.toLocaleUpperCase(baseLayout()) : k);
        // Only the momentary one-shot clears after a char; a latch persists
        // until the Shift key itself is tapped again (case '⇧' above).
        if (shift && !shiftLatched) { shift = false; render(); }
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
    stopRepeat();
    current = el;
    // ut-docs#2815: the first tap on a filled numeric field selects it, so
    // the first key REPLACES the amount. Inserting at the tap's caret made
    // "5.00" + 6 = "5.006", which the price pattern refuses — Save then did
    // nothing and the old price stayed. A re-tap (the return above) still
    // places the caret for a partial edit. Not type=number: insert() appends
    // there (no selection API), so a highlight would promise a replace.
    if (isNumeric(el) && el.value && el.type !== 'number') {
      try { el.select(); } catch (e) { /* not selectable: keep the caret */ }
    }
    if (!osk) build();
    shift = false;
    shiftLatched = false;
    layer = isNumeric(el) ? (isSigned(el) ? 'numSigned' : 'num') : baseLayout();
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
    // sweeps by something other than htmx or a DOM mutation), and — via
    // guardField()'s own localeSupported() check — correctly stays a no-op
    // for a non-numeric field on a locale LAYOUTS can't serve, same as the
    // up-front sweep would have. Not duplicated inline here on purpose:
    // an earlier version of this fix did, and that copy silently skipped
    // the locale check, suppressing the native keyboard even where our OSK
    // has nothing to offer instead.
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
        // container's visible top edge (and the viewport's).
        var r = el.getBoundingClientRect();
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
      var top = el.getBoundingClientRect().top;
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
    stopRepeat();
    current = null;
    // Belt-and-braces alongside show()'s own reset above: show() already
    // clears the latch on the next open, but a latch left set across a
    // hide-with-no-reopen (e.g. the operator finishes and walks away)
    // should not silently persist as UI state nothing is showing.
    shift = false;
    shiftLatched = false;
    if (!osk) return;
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
