// Settings > Shop details: the address form's own behaviour.
//  - inline validation per field (no modal): a required field that is empty,
//    or a phone/email/website that is malformed, is marked aria-invalid with
//    its message under the field; Save stays disabled, and the line beside it
//    names what is missing. Only this form's Save asks for these details:
//    nothing in selling depends on them (offline-first).
//  - a changed country is asked about before the save is sent (tax, receipts and
//    plugins follow it); the server takes only the confirmed one.
//  - the address search, fields and country picker are the shared address form (address-form.js).
//  - the long consent text is clipped to two lines with a More button.
(function () {
  'use strict';
  // Again after a save drew the card anew in place: its scripts do not run then.
  function init() {
  var form = document.getElementById('shop-details-form');
  if (!form || form.getAttribute('data-sd-wired')) return;
  form.setAttribute('data-sd-wired', '1');
  var save = form.querySelector('[data-sd-save]');
  var blocked = form.querySelector('[data-sd-blocked]');
  var required = Array.prototype.slice.call(form.querySelectorAll('[data-required]'));
  var touched = new WeakSet();
  var attempted = false;

  function visibleInput(el) {
    if (el.type === 'hidden') return el.closest('.sd-field').querySelector('[data-country-input]') || el;
    return el;
  }
  function labelText(el) {
    var v = visibleInput(el);
    var l = v.id ? form.querySelector('label[for="' + v.id + '"]') : null;
    return l ? l.textContent.trim() : '';
  }
  function errBox(el) {
    var box = visibleInput(el).closest('.sd-field');
    return box ? box.querySelector('[data-sd-error]') : null;
  }
  function problem(el) {
    var v = (el.value || '').trim();
    var isReq = el.hasAttribute('data-required');
    if (!v) return isReq ? 'required' : '';
    var kind = el.getAttribute('data-kind');
    if (kind === 'email' && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v)) return 'email';
    if (kind === 'phone' && (!/^[0-9+()\-. ]+$/.test(v) || !/[0-9]/.test(v) || v.length > 32)) return 'phone';
    if (kind === 'website' && (/\s/.test(v) || v.indexOf('.') < 0)) return 'website';
    return '';
  }
  function show(el, p) {
    var box = errBox(el), v = visibleInput(el);
    if (!box) return;
    if (p) {
      box.textContent = form.getAttribute('data-' + p + '-text') || '';
      box.hidden = false;
      v.setAttribute('aria-invalid', 'true');
      v.setAttribute('aria-describedby', (box.id = box.id || 'sd-err-' + (v.id || v.name)));
    } else {
      box.hidden = true;
      v.removeAttribute('aria-invalid');
      v.removeAttribute('aria-describedby');
    }
  }
  var all = Array.prototype.slice.call(form.querySelectorAll('[data-kind="website"], [data-required]'));
  var paid = form.getAttribute('data-paid') === '1';
  var tier2 = ['details_postcode', 'details_company', 'details_line1', 'details_line2', 'details_line3', 'details_line4', 'details_region', 'details_contact_name', 'details_phone', 'details_email', 'details_website'];
  // On the local plan a form with every address and contact field empty is
  // the way to erase them from this till (the card says so): only the town or
  // city is then required. A paid plan always needs every required field.
  function erasing() {
    if (paid) return false;
    return tier2.every(function (n) { var e = form.elements[n]; return !e || !e.value.trim(); });
  }
  function refresh() {
    var missing = [];
    var erase = erasing();
    all.forEach(function (el) {
      var p = problem(el);
      if (erase && el.name !== 'city') p = '';
      if (p && (attempted || touched.has(el))) show(el, p); else if (!p) show(el, '');
      if (p) missing.push(labelText(el) || el.name);
    });
    var ok = missing.length === 0;
    save.disabled = !ok;
    blocked.textContent = ok ? '' : (form.getAttribute('data-missing-text') || '').replace('%s', missing.join(', '));
  }
  all.forEach(function (el) {
    var v = visibleInput(el);
    // Left for good, not for a moment: the on-screen keyboard leaves and
    // re-enters a box that was just tapped.
    v.addEventListener('blur', function () {
      setTimeout(function () { if (document.activeElement !== v) { touched.add(el); refresh(); } }, 150);
    });
    v.addEventListener('input', refresh);
    if (v !== el) { el.addEventListener('input', refresh); el.addEventListener('change', refresh); }
  });

  // A yes counts for the country it was given for: another pick asks again.
  ['input', 'change'].forEach(function (n) {
    form.elements.country.addEventListener(n, function () { form.elements.country_confirmed.value = ''; });
  });

  // Long text: two lines and a More button.
  Array.prototype.forEach.call(form.querySelectorAll('[data-sd-clamp]'), function (c) {
    var more = c.parentNode.querySelector('[data-sd-more]');
    if (!more) return;
    c.classList.add('is-clamped');
    if (c.scrollHeight <= c.clientHeight + 2) { c.classList.remove('is-clamped'); return; }
    more.hidden = false;
    more.addEventListener('click', function () {
      var open = c.classList.toggle('is-clamped') === false;
      more.setAttribute('aria-expanded', open ? 'true' : 'false');
      more.textContent = more.getAttribute(open ? 'data-less' : 'data-more');
    });
  });

  // A conflict with the shop account's copy: pressing the account's value
  // puts it in the field (nothing is saved until Save); leaving it keeps this till's.
  Array.prototype.forEach.call(form.querySelectorAll('[data-sd-pick]'), function (b) {
    b.addEventListener('click', function () {
      var f = b.getAttribute('data-sd-pick');
      var el = form.elements[f === 'city' ? 'city' : 'details_' + f];
      if (!el) return;
      var v = b.getAttribute('data-value');
      // A list without the account's value gets it as a row; else the list would go empty.
      if (el.tagName === 'SELECT' && v && !Array.prototype.some.call(el.options, function (o) { return o.value === v; })) {
        var op = document.createElement('option'); op.value = op.textContent = v; el.appendChild(op);
      }
      el.value = v;
      el.dispatchEvent(new Event('input', { bubbles: true }));
      var address = el.closest('[data-address-form]');
      if (address) address.dispatchEvent(new Event('ut:address-filled'));
      b.closest('.sd-conflict').hidden = true;
    });
  });

  form.addEventListener('submit', function (e) {
    attempted = true;
    refresh();
    if (save.disabled) { e.preventDefault(); e.stopPropagation(); return; }
    var code = form.elements.country, was = form.elements.country_was, sure = form.elements.country_confirmed;
    if (!was.value || code.value === was.value || code.value === sure.value) return;
    e.preventDefault(); e.stopPropagation();
    if (!window.UT || !UT.confirm) return; // the server refuses it unconfirmed too
    var to = code.value, shown = form.querySelector('[data-country-input]');
    var q = (form.getAttribute('data-country-text') || '').replace('%s', function () { return shown ? shown.value : to; });
    UT.confirm(q, { opener: save, ok: form.getAttribute('data-country-ok') || '' }).then(function (yes) {
      if (!yes) return;
      sure.value = to;
      form.requestSubmit(save);
    });
  }, true);
  refresh();
  }
  init();
  document.addEventListener('ut:region-refreshed', init);
})();
