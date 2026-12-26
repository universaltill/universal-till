// ut-docs#8548: after the cashier's Cancel, a machine that never took the
// payment gets its own line at once (it does not answer), never a claim that
// nothing was charged.
// Run: node --test e2e/unit/card-progress_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
global.window = { __utCardReaderPicker: true }; // the picker itself stays off
const { progressAttr } = require('../../web/public/card-reader-picker.js');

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
