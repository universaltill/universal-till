// ut-docs#8548: the card waiting panel and the Pay button show what the card
// machine asks for: the sale amount plus the tip chosen on the till.
// Run: node --test e2e/unit/card-charge_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { amountMinor } = require('../../web/public/card-reader-picker.js');

test('the tip chosen on the till is added', () => {
  assert.strictEqual(amountMinor(100, '20'), 120);
  assert.strictEqual(amountMinor('100', '15'), 115);
});

test('no tip, or an unreadable one, adds nothing', () => {
  assert.strictEqual(amountMinor(100, ''), 100);
  assert.strictEqual(amountMinor(100, undefined), 100);
  assert.strictEqual(amountMinor(100, 'abc'), 100);
  assert.strictEqual(amountMinor(100, '-5'), 100);
});

test('an unreadable total is not invented', () => {
  assert.ok(Number.isNaN(amountMinor('', '20')));
});
