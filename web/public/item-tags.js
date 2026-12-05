// Item tags (ut-docs#7870, ADR-0246): the item form's tag editor and the
// catalogue list's tag filter. Attribute-driven off the markup in
// web/ui/pages/catalog.html and web/ui/partials/tag_filter_popover.html; a
// no-op on any page without it. No text lives here: every message comes
// from a data-msg-* attribute the template filled through {{ T }}.
//
// The rules mirror catimport/catalogrules/tags.go so the operator hears
// about a bad tag while typing. The server checks again and is the only
// authority: what this file lets through can still be refused there.
(function (global) {
  'use strict';

  var SUGGEST_ROWS = 8;       // type-ahead rows shown at once
  var SEARCH_FROM = 12;       // the filter shows its search box above this many tags
  var COUNT_FROM_BELOW = 5;   // the n/max counter appears this close to the limit
  var UP_BELOW_PX = 192;      // 12rem: less room than this under the input opens the list upward

  function fmt(text, a, b) {
    var args = [a, b], i = 0;
    return String(text || '').replace(/%[sd]/g, function () { return String(args[i++]); });
  }

  // normalise: NFC, trimmed, runs of white space collapsed to one space.
  function normalise(raw) {
    var s = String(raw || '');
    if (s.normalize) s = s.normalize('NFC');
    return s.replace(/\s+/g, ' ').replace(/^ | $/g, '');
  }

  // tagKey: how two labels are compared ("Kinder" = "KINDER"). The server
  // uses the full Unicode case fold; lower-casing is the browser's nearest
  // and only decides what counts as "already on this item" here.
  function tagKey(label) { return normalise(label).toLowerCase(); }

  // check: '' when the label passes, else the message key suffix.
  function check(label, maxRunes) {
    if (/[,|]/.test(label)) return 'bad-char';
    // Control characters and invisible formatting (bidi overrides, zero
    // width space); ZWNJ/ZWJ stay, Persian spelling needs them.
    if (/[\u0000-\u001f\u007f-\u009f\u00ad\u061c\u200b\u200e\u200f\u2028-\u202e\u2060-\u2069\ufeff]/.test(label)) return 'bad-char';
    if (/^ut:/i.test(label)) return 'reserved';
    if (Array.from(label).length > maxRunes) return 'too-long';
    return '';
  }

  function parseTags(raw) {
    try {
      var v = JSON.parse(raw || '[]');
      return Array.isArray(v) ? v.filter(function (t) { return typeof t === 'string'; }) : [];
    } catch (e) {
      return [];
    }
  }

  // ---------- editor ----------

  // bindEditor(root) -> { set(tags), get() } | undefined
  //
  // root is the [data-item-tags] block. The hidden [data-item-tags-value]
  // field is what the item form submits: the FULL tag set as a JSON array.
  // It ships disabled, so a page whose script never ran submits no tags at
  // all and the server leaves the item's tags alone. It is enabled only
  // once the operator adds or removes a tag: a save that did not touch the
  // tags must not write the set this card happened to carry, which may be
  // older than the item's (a tag that arrived from the cloud or another
  // till after the page was drawn) or empty because its read failed.
  function bindEditor(root) {
    if (!root) return undefined;
    if (root.utItemTags) return root.utItemTags;
    var list = root.querySelector('[data-item-tags-list]');
    var input = root.querySelector('[data-item-tags-input]');
    var addBtn = root.querySelector('[data-item-tags-add]');
    var suggest = root.querySelector('[data-item-tags-suggest]');
    var msg = root.querySelector('[data-item-tags-msg]');
    var count = root.querySelector('[data-item-tags-count]');
    var value = root.querySelector('[data-item-tags-value]');
    if (!list || !input || !addBtn || !suggest || !value) return undefined;

    var max = parseInt(root.getAttribute('data-max'), 10) || 20;
    var maxRunes = parseInt(root.getAttribute('data-max-runes'), 10) || 40;
    var url = root.getAttribute('data-suggest-url') || '';
    var tags = [];
    var dirty = false;  // the operator changed the set since set()
    var seq = 0;        // drops a type-ahead answer that arrives after a newer one
    var timer = 0;
    var active = -1;    // highlighted suggestion row, -1 = none

    function text(name) { return root.getAttribute('data-msg-' + name) || ''; }
    function say(t) { if (msg) msg.textContent = t || ''; }

    function sync() {
      value.value = JSON.stringify(tags);
      value.disabled = !dirty;
      var full = tags.length >= max;
      input.disabled = full;
      addBtn.disabled = full;
      if (count) {
        count.hidden = tags.length < max - COUNT_FROM_BELOW;
        count.textContent = fmt(text('count'), tags.length, max);
      }
      if (full) say(fmt(text('limit'), max));
    }

    function removeButton(label) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'item-tag-remove';
      b.setAttribute('aria-label', fmt(text('remove'), label));
      b.setAttribute('title', fmt(text('remove'), label));
      b.setAttribute('data-item-tag-remove', '');
      var x = document.createElement('span');
      x.setAttribute('aria-hidden', 'true');
      x.textContent = '\u00d7';
      b.appendChild(x);
      return b;
    }

    function render() {
      list.textContent = '';
      tags.forEach(function (label) {
        var li = document.createElement('li');
        li.className = 'item-tag-chip';
        var name = document.createElement('span');
        name.className = 'item-tag-name';
        name.setAttribute('dir', 'auto');
        name.textContent = label;
        li.appendChild(name);
        li.appendChild(removeButton(label));
        list.appendChild(li);
      });
      list.hidden = tags.length === 0;
      sync();
    }

    function closeSuggest() {
      seq++;
      clearTimeout(timer);
      suggest.hidden = true;
      suggest.textContent = '';
      active = -1;
      input.setAttribute('aria-expanded', 'false');
      input.removeAttribute('aria-activedescendant');
    }

    function has(label) {
      var k = tagKey(label);
      return tags.some(function (t) { return tagKey(t) === k; });
    }

    // add: returns true when the input should be cleared.
    function add(raw) {
      var label = normalise(raw);
      if (label === '') return false;
      var bad = check(label, maxRunes);
      if (bad) { say(text(bad)); return false; }
      if (has(label)) {
        // Not an error: show which chip it already is, by outline.
        var k = tagKey(label);
        Array.prototype.forEach.call(list.children, function (li, i) {
          if (tagKey(tags[i]) !== k) return;
          li.classList.add('is-dup');
          setTimeout(function () { li.classList.remove('is-dup'); }, 1200);
        });
        say('');
        return true;
      }
      if (tags.length >= max) { say(fmt(text('limit'), max)); return false; }
      tags.push(label);
      dirty = true;
      say('');
      render();
      root.dispatchEvent(new Event('input', { bubbles: true }));
      return true;
    }

    // keepClear: with the on-screen keyboard up, hold the add row (and the
    // message line under it) in the part of the form the keyboard leaves
    // visible. A chip added above pushes the row down toward it.
    function keepClear() {
      if (document.activeElement === input && document.body.classList.contains('osk-padded') && input.scrollIntoView) {
        input.scrollIntoView({ block: 'center' });
      }
    }

    function addFromInput(raw) {
      if (add(raw === undefined ? input.value : raw)) input.value = '';
      closeSuggest();
      if (!input.disabled) input.focus();
      keepClear();
    }

    function remove(index) {
      if (index < 0 || index >= tags.length) return;
      tags.splice(index, 1);
      dirty = true;
      say('');
      render();
      root.dispatchEvent(new Event('input', { bubbles: true }));
      var buttons = list.querySelectorAll('[data-item-tag-remove]');
      var next = buttons[index - 1] || buttons[0];
      if (next) { next.focus(); } else { input.focus(); }
    }

    function setActive(i) {
      var rows = suggest.children;
      if (!rows.length) return;
      active = (i + rows.length) % rows.length;
      Array.prototype.forEach.call(rows, function (row, n) {
        row.setAttribute('aria-selected', n === active ? 'true' : 'false');
      });
      input.setAttribute('aria-activedescendant', rows[active].id);
      if (rows[active].scrollIntoView) rows[active].scrollIntoView({ block: 'nearest' });
    }

    function showSuggest(typed, found) {
      suggest.textContent = '';
      active = -1;
      var typedKey = tagKey(typed);
      var exact = false;
      var rows = [];
      found.forEach(function (label) {
        if (tagKey(label) === typedKey) exact = true;
        if (!has(label) && rows.length < SUGGEST_ROWS) rows.push({ label: label, text: label });
      });
      // Nothing in the shop is spelled exactly like this: creating a tag
      // is said out loud. It is the first row when nothing matches at all,
      // and the last one under the shop's own near matches otherwise, so
      // the tag that already exists is the nearer tap.
      if (!exact && !has(typed) && check(typed, maxRunes) === '') {
        if (rows.length >= SUGGEST_ROWS) rows.pop();
        rows.push({ label: typed, text: fmt(text('create'), typed) });
      }
      if (!rows.length) { closeSuggest(); return; }
      rows.forEach(function (row, n) {
        var li = document.createElement('li');
        li.id = suggest.id + '-' + n;
        li.className = 'item-tags-option';
        li.setAttribute('role', 'option');
        li.setAttribute('aria-selected', 'false');
        li.setAttribute('dir', 'auto');
        li.setAttribute('data-tag', row.label);
        li.textContent = row.text;
        suggest.appendChild(li);
      });
      // Open upward when the on-screen keyboard (or the window edge)
      // leaves too little room under the input.
      var floor = global.innerHeight;
      var osk = document.getElementById('osk');
      if (osk && document.body.classList.contains('osk-padded')) {
        var top = osk.getBoundingClientRect().top;
        if (top > 0) floor = top;
      }
      suggest.classList.toggle('is-up', floor - input.getBoundingClientRect().bottom < UP_BELOW_PX);
      suggest.hidden = false;
      input.setAttribute('aria-expanded', 'true');
    }

    function lookup() {
      var typed = normalise(input.value);
      if (typed === '' || !url) { closeSuggest(); return; }
      var mine = ++seq;
      fetch(url + '?q=' + encodeURIComponent(typed), { headers: { 'Accept': 'application/json' }, credentials: 'same-origin' })
        .then(function (res) { return res.ok ? res.json() : { data: { tags: [] } }; })
        .catch(function () { return { data: { tags: [] } }; })
        .then(function (body) {
          // A newer keystroke, a blur or an add already moved on.
          if (mine !== seq || normalise(input.value) !== typed) return;
          var found = body && body.data && Array.isArray(body.data.tags) ? body.data.tags : [];
          showSuggest(typed, found);
        });
    }

    input.addEventListener('input', function (ev) {
      // The form's own listeners must not take typing here for an edit of
      // the item: only an added or removed tag is one (dispatched above).
      ev.stopPropagation();
      if (msg && msg.textContent && tags.length < max) say('');
      clearTimeout(timer);
      timer = setTimeout(lookup, 150);
    });
    input.addEventListener('keydown', function (ev) {
      var open = !suggest.hidden;
      if (ev.key === 'Enter') {
        // Never the item form's submit.
        ev.preventDefault();
        if (open && active >= 0) {
          addFromInput(suggest.children[active].getAttribute('data-tag'));
        } else {
          addFromInput();
        }
      } else if (ev.key === 'ArrowDown' && open) {
        ev.preventDefault();
        setActive(active + 1);
      } else if (ev.key === 'ArrowUp' && open) {
        ev.preventDefault();
        setActive(active < 0 ? suggest.children.length - 1 : active - 1);
      } else if ((ev.key === 'Escape' || ev.key === 'Esc') && open) {
        // Closes the list only; the dialog's own Escape comes next time.
        ev.preventDefault();
        ev.stopPropagation();
        closeSuggest();
      } else if (ev.key === 'Backspace' && input.value === '' && tags.length) {
        var buttons = list.querySelectorAll('[data-item-tag-remove]');
        buttons[buttons.length - 1].focus();
      }
    });
    input.addEventListener('focus', function () {
      // Keep the add row clear of the on-screen keyboard once it is up.
      setTimeout(keepClear, 300);
    });
    input.addEventListener('blur', function () {
      // After the click on a suggestion row has been delivered.
      setTimeout(function () {
        if (document.activeElement !== input) closeSuggest();
      }, 200);
    });
    addBtn.addEventListener('click', function () { addFromInput(); });
    // mousedown would move focus off the input before the click lands and
    // close the list under the finger.
    suggest.addEventListener('mousedown', function (ev) { ev.preventDefault(); });
    suggest.addEventListener('click', function (ev) {
      var row = ev.target.closest ? ev.target.closest('[data-tag]') : null;
      if (row) addFromInput(row.getAttribute('data-tag'));
    });
    list.addEventListener('click', function (ev) {
      var btn = ev.target.closest ? ev.target.closest('[data-item-tag-remove]') : null;
      if (!btn) return;
      var buttons = Array.prototype.slice.call(list.querySelectorAll('[data-item-tag-remove]'));
      remove(buttons.indexOf(btn));
    });

    var api = {
      // set: load an item's tags (or [] for a new item). Clears the input,
      // the list and the message.
      set: function (next) {
        tags = [];
        dirty = false;
        (Array.isArray(next) ? next : []).forEach(function (t) {
          var label = normalise(t);
          if (label !== '' && !has(label) && tags.length < max) tags.push(label);
        });
        input.value = '';
        closeSuggest();
        say('');
        render();
      },
      get: function () { return tags.slice(); }
    };
    root.utItemTags = api;
    render();
    return api;
  }

  // ---------- list filter ----------

  // bindFilter(control, opts) -> { selected(), matches(row), clear() } | undefined
  //
  // control is the [data-tag-filter-control] wrapper. The popover lists the
  // tags the cards on the page carry (their data-tags), read when it opens,
  // so it always shows what the list can actually be narrowed to.
  // opts.rows() returns the cards; opts.onChange(label|null) runs after the
  // selection changed.
  function bindFilter(control, opts) {
    if (!control) return undefined;
    if (control.utTagFilter) return control.utTagFilter;
    var trigger = control.querySelector('[data-tag-filter-trigger]');
    var dialog = control.querySelector('[data-tag-filter-dialog]');
    var closeBtn = control.querySelector('[data-tag-filter-close]');
    var listEl = control.querySelector('[data-tag-filter-list]');
    var searchEl = control.querySelector('[data-tag-filter-search]');
    var emptyEl = control.querySelector('[data-tag-filter-empty]');
    var chip = control.querySelector('[data-tag-filter-chip]');
    var chipLabel = control.querySelector('[data-tag-filter-chip-label]');
    var status = control.querySelector('[data-tag-filter-status]');
    if (!trigger || !dialog || !listEl) return undefined;
    opts = opts || {};
    var selected = null;
    var vocabulary = [];

    function rows() { return opts.rows ? opts.rows() : document.querySelectorAll('[data-tags]'); }

    function collect() {
      var seen = {};
      var out = [];
      Array.prototype.forEach.call(rows(), function (row) {
        parseTags(row.getAttribute('data-tags')).forEach(function (t) {
          if (seen['k' + t]) return;
          seen['k' + t] = true;
          out.push(t);
        });
      });
      out.sort(function (a, b) { return a.localeCompare(b); });
      return out;
    }

    function option(label, text) {
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'tag-filter-option';
      b.setAttribute('aria-pressed', (label === null ? selected === null : selected === label) ? 'true' : 'false');
      b.setAttribute('dir', 'auto');
      if (label !== null) b.setAttribute('data-tag', label);
      b.setAttribute('data-tag-filter-option', '');
      b.textContent = text;
      return b;
    }

    function paintList() {
      var q = searchEl && !searchEl.hidden ? tagKey(searchEl.value) : '';
      listEl.textContent = '';
      if (emptyEl) emptyEl.hidden = vocabulary.length > 0;
      listEl.hidden = vocabulary.length === 0;
      if (!vocabulary.length) return;
      listEl.appendChild(option(null, listEl.getAttribute('data-label-any') || ''));
      vocabulary.forEach(function (label) {
        if (q !== '' && tagKey(label).indexOf(q) === -1) return;
        listEl.appendChild(option(label, label));
      });
    }

    function paintState() {
      var on = selected !== null;
      var badge = trigger.querySelector('.category-filter-badge');
      if (badge) badge.hidden = !on;
      var label = trigger.getAttribute(on ? 'data-label-active' : 'data-label-idle') || '';
      if (on) label = fmt(label, selected);
      trigger.setAttribute('aria-label', label);
      trigger.setAttribute('title', label);
      if (chip) chip.hidden = !on;
      if (chipLabel) chipLabel.textContent = on ? selected : '';
      // Spoken only after a change, never on the first paint.
      if (status) {
        if (status.getAttribute('data-armed') === '1') { status.textContent = label; } else { status.setAttribute('data-armed', '1'); }
      }
    }

    function select(label) {
      if (label === selected) return;
      selected = label;
      paintState();
      paintList();
      if (opts.onChange) opts.onChange(selected);
    }

    function open() {
      if (dialog.open) return;
      vocabulary = collect();
      if (searchEl) {
        searchEl.value = '';
        searchEl.hidden = vocabulary.length <= SEARCH_FROM;
      }
      paintList();
      dialog.show();
      trigger.setAttribute('aria-expanded', 'true');
      // The close button, never the search box: opening must not pop a
      // keyboard the operator did not ask for.
      if (closeBtn) closeBtn.focus();
    }
    function close() {
      if (!dialog.open) return;
      dialog.close();
    }

    trigger.addEventListener('click', function () { if (dialog.open) { close(); } else { open(); } });
    if (closeBtn) closeBtn.addEventListener('click', close);
    dialog.addEventListener('close', function () {
      trigger.setAttribute('aria-expanded', 'false');
      var a = document.activeElement;
      if (!a || a === document.body || dialog.contains(a)) trigger.focus();
    });
    dialog.addEventListener('keydown', function (ev) {
      if (ev.key !== 'Escape' && ev.key !== 'Esc') return;
      ev.preventDefault();
      close();
    });
    listEl.addEventListener('click', function (ev) {
      var b = ev.target.closest ? ev.target.closest('[data-tag-filter-option]') : null;
      if (!b) return;
      select(b.hasAttribute('data-tag') ? b.getAttribute('data-tag') : null);
      close();
    });
    if (searchEl) searchEl.addEventListener('input', paintList);

    var api = {
      selected: function () { return selected; },
      // matches: true when no tag is chosen, or the card carries exactly
      // the chosen label (a shop's tag has one spelling on every item).
      matches: function (row) {
        if (selected === null) return true;
        return parseTags(row.getAttribute('data-tags')).indexOf(selected) !== -1;
      },
      clear: function () { select(null); }
    };
    // The chip's own clear button, and any "clear the tag filter" control
    // elsewhere on the page (the list's no-match line).
    document.addEventListener('click', function (ev) {
      var b = ev.target.closest ? ev.target.closest('[data-tag-filter-clear]') : null;
      if (!b || !control.isConnected) return;
      api.clear();
      if (!document.activeElement || document.activeElement === document.body || !document.activeElement.isConnected || document.activeElement.closest('[hidden]')) trigger.focus();
    });
    control.utTagFilter = api;
    paintState();
    return api;
  }

  global.ItemTags = { bindEditor: bindEditor, bindFilter: bindFilter, parse: parseTags };
})(window);
