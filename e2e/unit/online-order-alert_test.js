// ut-docs#4947: a new online order sounds once, never again on the next page.
// Run: node --test e2e/unit/online-order-alert_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const d = require('../../web/public/delivery.js');

// A till's browser: what it stores outlives a page, and a page may be barred from sounding.
function till() {
  const kept = {};
  const store = { getItem: (k) => (k in kept ? kept[k] : null), setItem: (k, v) => { kept[k] = String(v); } };
  const t = { rings: 0, blocked: false, page: () => d.onlineOrderAlert(store) };
  t.ring = () => { if (t.blocked) return false; t.rings++; return true; };
  return t;
}

test('a new order is announced and sounds once, on this page and on the next one', () => {
  const t = till();
  const page = t.page();
  assert.strictEqual(page(['a'], true, t.ring), true);
  assert.strictEqual(page(['a'], true, t.ring), false);
  assert.strictEqual(t.rings, 1);
  assert.strictEqual(t.page()(['a'], true, t.ring), false);
  assert.strictEqual(t.rings, 1);
});

test('a second order sounds again; handling one does not', () => {
  const t = till();
  const page = t.page();
  page(['a'], true, t.ring);
  assert.strictEqual(page(['b', 'a'], true, t.ring), true);
  assert.strictEqual(t.rings, 2);
  assert.strictEqual(page(['a'], true, t.ring), false);
  assert.strictEqual(page([], true, t.ring), false);
  assert.strictEqual(t.rings, 2);
});

test('no clock is asked: an order after one dated in the future still sounds', () => {
  const t = till();
  t.page()(['dated-2099'], true, t.ring);
  t.page()(['dated-2026'], true, t.ring);
  assert.strictEqual(t.rings, 2);
});

test('a browser that blocks sound rings later, and announces only once', () => {
  const t = till();
  t.blocked = true;
  const page = t.page();
  assert.strictEqual(page(['a'], true, t.ring), true);
  assert.strictEqual(page(['a'], true, t.ring), false);
  t.blocked = false; // the first touch of the screen
  page(['a'], true, t.ring);
  page(['a'], true, t.ring);
  assert.strictEqual(t.rings, 1);
});

test('with the sound off it stays silent, also when the sound is switched on later', () => {
  const t = till();
  const page = t.page();
  assert.strictEqual(page(['a'], false, t.ring), true);
  page(['a'], true, t.ring);
  assert.strictEqual(t.rings, 0);
});

test('an order that waits again after a refused accept sounds again', () => {
  const t = till();
  const page = t.page();
  page(['a'], true, t.ring);
  page([], true, t.ring);
  page(['a'], true, t.ring);
  assert.strictEqual(t.rings, 2);
});

test('a browser that stores nothing still sounds once per page', () => {
  const none = { getItem() { throw new Error('denied'); }, setItem() { throw new Error('denied'); } };
  const t = till();
  const page = d.onlineOrderAlert(none);
  page(['a'], true, t.ring);
  page(['a'], true, t.ring);
  assert.strictEqual(t.rings, 1);
});
