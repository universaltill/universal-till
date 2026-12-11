// Settings > Shop details: the address form's own behaviour.
//  - inline validation per field (no modal): a required field that is empty,
//    or a phone/email/website that is malformed, is marked aria-invalid with
//    its message under the field; Save stays disabled, and the line beside it
//    names what is missing. Only this form's Save asks for these details:
//    nothing in selling depends on them (offline-first).
//  - the country picker: typing a country's name sets its code.
//  - "Find address": the till's server looks the postcode up (an aid only,
//    never required: the address can always be typed). Only the country and
//    the postcode are sent, on the press.
//  - the long consent text is clipped to two lines with a More button.
(function () {
  'use strict';
  var form = document.getElementById('shop-details-form');
  if (!form) return;
  var save = form.querySelector('[data-sd-save]');
  var blocked = form.querySelector('[data-sd-blocked]');
  var required = Array.prototype.slice.call(form.querySelectorAll('[data-required]'));
  var touched = new WeakSet();
  var attempted = false;

  function visibleInput(el) {
    if (el.type === 'hidden') return form.querySelector('[data-sd-country-input]') || el;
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
  function refresh() {
    var missing = [];
    all.forEach(function (el) {
      var p = problem(el);
      if (p && (attempted || touched.has(el))) show(el, p); else if (!p) show(el, '');
      if (p) missing.push(labelText(el) || el.name);
    });
    var ok = missing.length === 0;
    save.disabled = !ok;
    blocked.textContent = ok ? '' : (form.getAttribute('data-missing-text') || '').replace('%s', missing.join(', '));
  }
  all.forEach(function (el) {
    var v = visibleInput(el);
    v.addEventListener('blur', function () { touched.add(el); refresh(); });
    v.addEventListener('input', refresh);
  });

  // Country picker (only present while the shop has no real country).
  var cin = form.querySelector('[data-sd-country-input]');
  var ccode = form.querySelector('[data-sd-country-code]');
  if (cin && ccode) {
    var opts = Array.prototype.slice.call(document.querySelectorAll('#sd-country-list option'));
    cin.addEventListener('input', function () {
      var q = cin.value.trim().toLowerCase(), code = '';
      for (var i = 0; i < opts.length; i++) {
        if (opts[i].value.toLowerCase() === q) { code = opts[i].getAttribute('data-code'); break; }
      }
      ccode.value = code;
      refresh();
    });
  }

  // Find address.
  var find = form.querySelector('[data-sd-find]');
  var note = form.querySelector('[data-sd-find-note]');
  var box = form.querySelector('[data-sd-candidates-box]');
  var list = form.querySelector('[data-sd-candidates]');
  var city = form.elements.city;
  function say(key) { note.textContent = form.getAttribute('data-find-' + key) || note.getAttribute('data-default'); }
  function setCity(c) {
    city.value = c;
    city.dispatchEvent(new Event('input', { bubbles: true }));
    box.hidden = true;
    city.focus();
  }
  if (find && note && city) {
    find.addEventListener('click', function () {
      var pc = form.elements.details_postcode;
      box.hidden = true;
      if (!pc.value.trim()) { touched.add(pc); refresh(); pc.focus(); return; }
      if (navigator.onLine === false) { say('offline'); return; }
      find.disabled = true;
      find.setAttribute('aria-busy', 'true');
      var body = new URLSearchParams();
      body.set('postcode', pc.value.trim());
      body.set('country', ccode ? ccode.value : '');
      fetch(find.closest('form').getAttribute('data-lookup-endpoint'), {
        method: 'POST', credentials: 'same-origin', cache: 'no-store',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' },
        body: body
      }).then(function (res) {
        return res.json().catch(function () { return {}; }).then(function (j) { return { res: res, j: j }; });
      }).then(function (r) {
        var cands = r.j && r.j.data && r.j.data.candidates;
        if (!r.res.ok || !cands || !cands.length) {
          var code = (r.j && r.j.error && r.j.error.code) || 'unavailable';
          say(code);
          return;
        }
        if (cands.length === 1) { setCity(cands[0].city); say('filled'); return; }
        list.textContent = '';
        cands.forEach(function (c) {
          var b = document.createElement('button');
          b.type = 'button';
          b.className = 'btn';
          b.textContent = c.region ? c.city + ' (' + c.region + ')' : c.city;
          b.addEventListener('click', function () { setCity(c.city); say('filled'); });
          list.appendChild(b);
        });
        box.hidden = false;
        say('pick');
      }).catch(function () { say('unavailable'); }).then(function () {
        find.disabled = false;
        find.removeAttribute('aria-busy');
      });
    });
  }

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
      el.value = b.getAttribute('data-value');
      el.dispatchEvent(new Event('input', { bubbles: true }));
      b.closest('.sd-conflict').hidden = true;
    });
  });

  form.addEventListener('submit', function (e) {
    attempted = true;
    refresh();
    if (save.disabled) { e.preventDefault(); e.stopPropagation(); }
  }, true);
  refresh();
})();
