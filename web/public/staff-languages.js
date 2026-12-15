// Languages shown to staff: ticking a language whose pack is not on this till
// asks first (the small non-modal confirm, UT.confirm). OK queues the download
// and shows its progress beside the row; Cancel (or a language with no pack
// yet, or being offline) unticks it. Nothing is greyed out; checkout never
// waits on any of this. All strings come from data-* attributes of the form.
(function () {
  var form = document.querySelector('[data-slang-form]');
  if (!form) return;
  function a(k) { return form.getAttribute('data-' + k) || ''; }
  function fmt(s, n) { return s.replace('%s', n); }
  function statusOf(box) { return box.closest('[data-slang-row]').querySelector('[data-slang-status]'); }
  function ask(box, q) {
    if (window.UT && UT.confirm) return UT.confirm(q, { tone: 'neutral', ok: a('t-ok'), dismiss: a('t-cancel'), opener: box });
    return Promise.resolve(false); // no confirm available: never download unasked
  }
  function poll(box, locale, tries) {
    var st = statusOf(box);
    fetch('/ui/settings/staff-language-download?locale=' + encodeURIComponent(locale), { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'text/html' } })
      .then(function (r) { return r.text(); })
      .then(function (html) {
        st.innerHTML = html;
        var state = st.querySelector('[data-state]');
        state = state && state.getAttribute('data-state');
        if (state === 'installing' && tries < 200) setTimeout(function () { poll(box, locale, tries + 1); }, 3000);
        else if (state === 'unavailable') box.checked = false;
        else if (state === 'ready') box.setAttribute('data-slang-state', 'installed');
      }).catch(function () { if (tries < 200) setTimeout(function () { poll(box, locale, tries + 1); }, 5000); });
  }
  function download(box) {
    var st = statusOf(box), body = new URLSearchParams();
    body.set('locale', box.value);
    fetch('/ui/settings/staff-language-download', { method: 'POST', credentials: 'same-origin', cache: 'no-store', headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'text/html' }, body: body })
      .then(function (r) { if (!r.ok) throw new Error('x'); return r.text(); })
      .then(function (html) {
        st.innerHTML = html;
        var state = st.querySelector('[data-state]');
        state = state && state.getAttribute('data-state');
        if (state === 'installing') setTimeout(function () { poll(box, box.value, 0); }, 3000);
        else if (state === 'unavailable') box.checked = false;
        else if (state === 'ready') box.setAttribute('data-slang-state', 'installed');
      }).catch(function () { st.textContent = a('t-failed'); box.checked = false; });
  }
  form.addEventListener('change', function (e) {
    var box = e.target;
    if (!box || box.name !== 'staff_locales') return;
    var st = statusOf(box);
    if (!box.checked) {
      if (box.hasAttribute('data-slang-default')) { box.checked = true; st.textContent = a('t-default-on'); }
      else st.textContent = '';
      return;
    }
    var state = box.getAttribute('data-slang-state'), name = box.getAttribute('data-slang-name');
    if (state === 'installed') return;
    if (navigator.onLine === false) { box.checked = false; ask(box, fmt(a('q-offline'), name)); return; }
    if (state === 'unpublished') { box.checked = false; ask(box, fmt(a('q-unpublished'), name)); return; }
    ask(box, fmt(a('q-download'), name)).then(function (ok) {
      if (ok) download(box); else box.checked = false;
    });
  });
})();
