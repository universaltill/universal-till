// ut-docs#7486: the delivery countdown is computed from the server's clock,
// so a till whose own clock is wrong still shows the right time left.
// Run: node --test e2e/unit/delivery-countdown_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const d = require('../../web/public/delivery.js');

const SERVER_NOW = Date.UTC(2031, 0, 1, 12, 0, 0);
const ACCEPT_BY = SERVER_NOW + 90 * 1000; // 1:30 left at fetch time

for (const skewMin of [-30, 0, 30]) {
  test(`till clock ${skewMin} min off still shows 01:30, then 01:20 ten seconds later`, () => {
    const localAtFetch = SERVER_NOW + skewMin * 60 * 1000;
    assert.strictEqual(d.mmss(d.remainingMs(ACCEPT_BY, SERVER_NOW, localAtFetch, localAtFetch)), '01:30');
    assert.strictEqual(d.mmss(d.remainingMs(ACCEPT_BY, SERVER_NOW, localAtFetch, localAtFetch + 10000)), '01:20');
  });
}

test('past the deadline never shows a negative time', () => {
  assert.strictEqual(d.mmss(-5000), '00:00');
  assert.ok(d.remainingMs(ACCEPT_BY, SERVER_NOW, 0, 91000) < 0);
});

test('announces only 2:00, 1:00, 0:30 and 0:00', () => {
  assert.strictEqual(d.crossedThreshold(121, 120), 120);
  assert.strictEqual(d.crossedThreshold(61, 59), 60);
  assert.strictEqual(d.crossedThreshold(31, 30), 30);
  assert.strictEqual(d.crossedThreshold(1, 0), 0);
  assert.strictEqual(d.crossedThreshold(100, 99), null);
  assert.strictEqual(d.crossedThreshold(undefined, 30), null, 'first reading announces nothing');
});

test('chime repeats every 20 s, every 8 s under a minute', () => {
  assert.strictEqual(d.chimeEveryMs(false), 20000);
  assert.strictEqual(d.chimeEveryMs(true), 8000);
});

test('stepper stays within the allowed minutes', () => {
  assert.strictEqual(d.clampMinutes(-4, 1, 180), 1);
  assert.strictEqual(d.clampMinutes(185, 1, 180), 180);
  assert.strictEqual(d.clampMinutes(25, 1, 180), 25);
});

test('fills a {name} placeholder from the en.json pattern', () => {
  assert.strictEqual(d.fill('Accept, ready in {minutes} min', 'minutes', '25'), 'Accept, ready in 25 min');
  assert.strictEqual(d.fill('{time} left', 'time', '01:05'), '01:05 left');
});
