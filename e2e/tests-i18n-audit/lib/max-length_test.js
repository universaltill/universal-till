// Unit tests for max-length.js (ut-docs#4475) -- plain `node --test`, no
// Playwright, no till:
//
//   node --test e2e/tests-i18n-audit/lib/max-length_test.js
//
// Named *_test.js so Playwright's default testMatch never picks it up.
const test = require('node:test');
const assert = require('node:assert/strict');
const { overLimit } = require('./max-length');

const meta = { 'pay.button': { max_length: 12 } };

test('a value over the limit is reported with its length and limit', () => {
  assert.deepEqual(overLimit('qps', { 'pay.button': 'x'.repeat(13) }, meta), [
    { locale: 'qps', key: 'pay.button', length: 13, limit: 12 },
  ]);
});

test('a value exactly at the limit passes', () => {
  assert.deepEqual(overLimit('de', { 'pay.button': 'x'.repeat(12) }, meta), []);
});

test('length counts code points, not UTF-16 units or bytes', () => {
  assert.deepEqual(overLimit('de', { 'pay.button': 'ü'.repeat(12) }, meta), []);
  assert.deepEqual(overLimit('de', { 'pay.button': '\u{1F44D}'.repeat(12) }, meta), []);
  assert.equal(overLimit('de', { 'pay.button': '\u{1F44D}'.repeat(13) })?.length ?? 0, 0, 'no meta => nothing to check');
  assert.equal(overLimit('de', { 'pay.button': '\u{1F44D}'.repeat(13) }, meta)[0].length, 13);
});

test('an absent key is not reported', () => {
  assert.deepEqual(overLimit('de', {}, meta), []);
});

test('an empty value is not reported', () => {
  assert.deepEqual(overLimit('de', { 'pay.button': '' }, meta), []);
});

test('meta without max_length (or 0) is not checked', () => {
  const long = { 'a.b': 'x'.repeat(500), 'c.d': 'y'.repeat(500) };
  assert.deepEqual(overLimit('de', long, { 'a.b': { description: 'd' }, 'c.d': { max_length: 0 } }), []);
});

test('a non-string value is ignored', () => {
  assert.deepEqual(overLimit('de', { 'pay.button': 42 }, meta), []);
});

test('several findings keep the strings order', () => {
  const m = { a: { max_length: 1 }, b: { max_length: 1 } };
  assert.deepEqual(
    overLimit('es', { b: 'xx', a: 'yy' }, m).map((f) => f.key),
    ['b', 'a'],
  );
});
