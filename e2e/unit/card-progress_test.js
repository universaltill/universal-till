// ut-docs#8548: after the cashier's Cancel, a machine that never took the
// payment gets its own line at once (it does not answer), never a claim that
// nothing was charged.
// Run: node --test e2e/unit/card-progress_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
global.window = { __utCardReaderPicker: true }; // the picker itself stays off
const { progressAttr, progressTracker } = require('../../web/public/card-reader-picker.js');

test('a cancel the machine never got has its own line', () => {
  assert.strictEqual(progressAttr('not_on_machine', true), 'data-cancel-not-on-machine');
});

test('the other words keep their lines', () => {
  assert.strictEqual(progressAttr('not_on_machine', false), 'data-progress-not-on-machine');
  assert.strictEqual(progressAttr('cancelling', true), 'data-progress-cancelling');
  assert.strictEqual(progressAttr('on_machine', false), 'data-progress-on-machine');
  assert.strictEqual(progressAttr('', true), '');
});

test('a cancel the machine has gets the cancel line, never "the customer can pay now"', () => {
  assert.strictEqual(progressAttr('on_machine', true), 'data-cancel-on-machine');
});

// Independent review M1: after Cancel the plugins answer "cancelling", also
// while the machine is off. What the machine said before decides the line.
test('cancelling a payment the machine never took keeps its own line', () => {
  const line = progressTracker();
  assert.strictEqual(line('not_on_machine', false), 'data-progress-not-on-machine');
  assert.strictEqual(line('cancelling', true), 'data-cancel-not-on-machine');
  assert.strictEqual(line('', true), '');
  assert.strictEqual(line('cancelling', true), 'data-cancel-not-on-machine');
  assert.strictEqual(line('on_machine', true), 'data-cancel-on-machine');
  assert.strictEqual(line('cancelling', true), 'data-progress-cancelling');
});

test('cancelling a payment the machine has, or a new one, says it is stopping', () => {
  const line = progressTracker();
  line('not_on_machine', false);
  line('on_machine', false);
  assert.strictEqual(line('cancelling', true), 'data-progress-cancelling');
  assert.strictEqual(progressTracker()('cancelling', true), 'data-progress-cancelling');
});

// The page's own waits, run with a small stand-in for the browser: the second
// payment must not inherit what the machine said about the first.
test('a new wait does not remember the machine of the wait before', async () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const vm = require('node:vm');
  const el = (id, attrs) => ({
    id, hidden: true, disabled: false, textContent: '', attrs: attrs || {},
    getAttribute(n) { return n in this.attrs ? this.attrs[n] : null; },
    setAttribute(n, v) { this.attrs[n] = v; },
    removeAttribute(n) { delete this.attrs[n]; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    closest(sel) { return sel === '#' + id ? this : null; },
  });
  const els = {};
  const add = (id, attrs) => { els[id] = el(id, attrs); };
  add('card-reader-form');
  add('card-reader-waiting');
  add('card-reader-cancel', { 'data-label': 'Cancel' });
  add('card-reader-waiting-progress', {
    'data-progress-not-on-machine': 'SENDING',
    'data-progress-cancelling': 'STOPPING',
    'data-cancel-not-on-machine': 'NO ANSWER',
  });
  const handlers = {};
  const fire = (type, ev) => (handlers[type] || []).forEach((h) => h(ev));
  let timers = [];
  let word = '';
  const answer = (data) => Promise.resolve({ ok: true, json: () => Promise.resolve({ data }) });
  const window = {
    setTimeout(fn) { timers.push(fn); return fn; },
    clearTimeout(fn) { timers = timers.filter((t) => t !== fn); },
    setInterval() { return 0; },
    clearInterval() {},
    addEventListener() {},
  };
  const document = {
    readyState: 'complete',
    getElementById: (id) => els[id] || null,
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener(type, fn) { (handlers[type] = handlers[type] || []).push(fn); },
  };
  const fetch = (url) => answer(url === '/pay/card/cancel' ? { requested: true } : { progress: word, poll: true });
  const src = fs.readFileSync(path.join(__dirname, '../../web/public/card-reader-picker.js'), 'utf8');
  vm.runInNewContext(src, { window, document, fetch, Promise, JSON });
  const settle = () => new Promise((r) => setImmediate(r));
  const tick = async () => { const due = timers; timers = []; due.forEach((f) => f()); await settle(); };
  const line = () => els['card-reader-waiting-progress'].textContent;
  const form = els['card-reader-form'];
  const start = async () => { fire('htmx:beforeRequest', { detail: { elt: form }, preventDefault() {} }); await tick(); };
  const cancel = async () => { fire('click', { target: els['card-reader-cancel'] }); await settle(); };

  word = 'not_on_machine';
  await start();
  assert.strictEqual(line(), 'SENDING');
  word = 'cancelling';
  await cancel();
  assert.strictEqual(line(), 'NO ANSWER');
  fire('htmx:afterRequest', { detail: { elt: form } });
  assert.strictEqual(line(), '');

  await start();
  await cancel();
  assert.strictEqual(line(), 'STOPPING');
});
