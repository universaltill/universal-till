// ut-docs#7722 (ADR-0238 d6): Settings > Shop details "Use my current
// location". The browser reads the device position ONCE, on a press, and
// posts it to this till, which asks ut-cloud for the address (the browser
// never talks to a geocoding service). The position is held in two local
// variables for that one request: it is not stored, not put in a URL, not
// written to the page and not logged. The result only fills the form's
// address fields for the manager to check and edit; nothing is saved until
// the card's own Save.
//
// The button is always shown; a press that cannot work says why (no secure
// connection, offline, permission refused, no position, timeout, no address).
// The OS or WebView picks GPS or Wi-Fi/network location: we ask for a coarse
// position first (enableHighAccuracy false) and only then for a precise one.
// The address is always typeable instead. No modal, no blocking.
(function () {
  'use strict';
  // Again after a save drew the card anew in place: its scripts do not run then.
  function init() {
  var box = document.getElementById('shop-locate');
  if (!box || box.getAttribute('data-wired')) return;
  box.setAttribute('data-wired', '1');
  var btn = box.querySelector('[data-locate-button]');
  var msg = box.querySelector('[data-locate-unavailable]');
  var form = box.closest('form');
  if (!btn || !msg || !form) return;
  var url = box.getAttribute('data-endpoint');

  function say(key) {
    msg.textContent = box.getAttribute('data-msg-' + key) || box.getAttribute('data-msg-failed') || '';
    msg.hidden = false;
    done();
  }
  function done() {
    btn.disabled = false;
    btn.removeAttribute('aria-busy');
  }
  function setField(name, value) {
    var el = form.elements[name];
    if (!el) return;
    el.value = value || '';
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }
  // Position errors: 1 denied, 2 unavailable, 3 timeout.
  function posError(err) {
    if (err && err.code === 1) return say('denied');
    if (err && err.code === 3) return say('timeout');
    say('position');
  }
  function lookup(pos) {
    var body = new URLSearchParams();
    body.set('lat', String(pos.coords.latitude));
    body.set('lon', String(pos.coords.longitude));
    body.set('lang', document.documentElement.lang || '');
    fetch(url, {
      method: 'POST',
      credentials: 'same-origin',
      cache: 'no-store',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' },
      body: body
    }).then(function (res) {
      if (res.status === 404) { say('noaddress'); return null; }
      if (!res.ok) throw new Error('lookup');
      return res.json();
    }).then(function (j) {
      if (j === null) return;
      var a = j && j.data;
      if (!a) throw new Error('lookup');
      setField('city', a.city);
      setField('details_line1', a.line1 || [a.number, a.street].filter(Boolean).join(' '));
      setField('details_postcode', a.postcode);
      done();
      var city = form.elements.city;
      if (city && city.focus) city.focus();
    }).catch(function () { say('failed'); });
  }

  btn.addEventListener('click', function () {
    msg.hidden = true;
    if (!navigator.geolocation || !window.isSecureContext) return say('insecure');
    if (navigator.onLine === false) return say('offline');
    btn.disabled = true;
    btn.setAttribute('aria-busy', 'true');
    // Coarse first (network/Wi-Fi is enough for an address and is quick), then precise.
    navigator.geolocation.getCurrentPosition(lookup, function (err) {
      if (err && err.code === 1) return posError(err);
      navigator.geolocation.getCurrentPosition(lookup, posError, { enableHighAccuracy: true, maximumAge: 0, timeout: 20000 });
    }, { enableHighAccuracy: false, maximumAge: 0, timeout: 10000 });
  });
  }
  init();
  document.addEventListener('ut:region-refreshed', init);
})();
