// ut-docs#7722 (ADR-0238 d6): Settings > Shop details "Use my current
// location". The browser reads the device position ONCE, on a press, and
// posts it to this till, which asks ut-cloud for the address (the browser
// never talks to a geocoding service). The position is held in two local
// variables for that one request: it is not stored, not put in a URL, not
// written to the page and not logged. The result only fills the form's
// address fields for the manager to check and edit; nothing is saved until
// the card's own Save.
//
// The control is hidden unless the browser can do it (Geolocation API, a
// secure context: https or localhost) and the till is online. Otherwise the
// address is typed, which is always possible. No modal, no blocking.
(function () {
  'use strict';
  var box = document.getElementById('shop-locate');
  if (!box) return;
  var btn = box.querySelector('[data-locate-button]');
  var msg = box.querySelector('[data-locate-unavailable]');
  var form = box.closest('form');
  if (!btn || !msg || !form) return;
  var url = box.getAttribute('data-endpoint');

  function capable() {
    return !!(navigator.geolocation && window.isSecureContext && navigator.onLine !== false);
  }
  function refresh() { box.hidden = !capable(); }
  function fail() {
    btn.disabled = false;
    btn.removeAttribute('aria-busy');
    msg.hidden = false;
  }
  function setField(name, value) {
    var el = form.elements[name];
    if (!el) return;
    el.value = value || '';
    el.dispatchEvent(new Event('input', { bubbles: true }));
  }

  refresh();
  window.addEventListener('online', refresh);
  window.addEventListener('offline', refresh);

  btn.addEventListener('click', function () {
    if (!capable()) { refresh(); return; }
    msg.hidden = true;
    btn.disabled = true;
    btn.setAttribute('aria-busy', 'true');
    navigator.geolocation.getCurrentPosition(function (pos) {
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
        if (!res.ok) throw new Error('lookup');
        return res.json();
      }).then(function (j) {
        var a = j && j.data;
        if (!a) throw new Error('lookup');
        setField('city', a.city);
        setField('details_street', a.street);
        setField('details_number', a.number);
        setField('details_postcode', a.postcode);
        btn.disabled = false;
        btn.removeAttribute('aria-busy');
        var city = form.elements.city;
        if (city && city.focus) city.focus();
      }).catch(fail);
    }, fail, { enableHighAccuracy: false, maximumAge: 0, timeout: 15000 });
  });
})();
