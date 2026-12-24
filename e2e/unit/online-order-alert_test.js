// ut-docs#4947: a new online order chimes once, never again on the next page.
// Run: node --test e2e/unit/online-order-alert_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const d = require('../../web/public/delivery.js');

test('an order newer than the last one announced is new', () => {
  assert.strictEqual(d.isNewer('2031-01-01T10:00:00Z', ''), true);
  assert.strictEqual(d.isNewer('2031-01-01T10:00:01Z', '2031-01-01T10:00:00Z'), true);
});

test('the same order on the next page, an older one left waiting, or none is not', () => {
  assert.strictEqual(d.isNewer('2031-01-01T10:00:00Z', '2031-01-01T10:00:00Z'), false);
  assert.strictEqual(d.isNewer('2031-01-01T09:00:00Z', '2031-01-01T10:00:00Z'), false);
  assert.strictEqual(d.isNewer('', '2031-01-01T10:00:00Z'), false);
});
