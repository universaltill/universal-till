// Plugin-view time grid: the pointer-to-minutes maths behind drag-to-pick,
// its ghost and the resize grip (booking tester round 2, 2026-12-17). A drag
// of exactly one hour must give 60 minutes: the old code measured from the
// column's border box (a 0.7rem transparent border) and scaled by its
// clientHeight, so one hour came out as 75-90 minutes.
// Run: node --test e2e/unit/time-grid-math_test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const g = require('../../web/public/time-grid-math.js');

// A grid of 09:00-19:00 (600 min) at 57px per hour, its column's border box
// starting at y=100 with an 11.2px top border: minute 0 is drawn at 111.2.
const AXIS = 600, HOUR = 57, BORDER = 11.2, BOX_TOP = 100;
const ORIGIN = BOX_TOP + BORDER;
const yAt = (min) => ORIGIN + min * HOUR / 60;
// what the two probes (top: 0 and top: axis minutes) measure in that column
const scale = g.scale(ORIGIN, yAt(AXIS), AXIS);

test('scale comes from where minute 0 and the axis end are really drawn', () => {
  assert.strictEqual(scale.top, ORIGIN);
  assert.ok(Math.abs(scale.ppm - 0.95) < 1e-9, 'ppm ' + scale.ppm);
});

test('scale refuses a column with no height', () => {
  assert.strictEqual(g.scale(10, 10, 600), null);
  assert.strictEqual(g.scale(10, 50, 0), null);
});

test('minuteAt snaps the pointer to the step', () => {
  assert.strictEqual(g.minuteAt(yAt(180), scale, 15), 180);
  assert.strictEqual(g.minuteAt(yAt(186), scale, 15), 180);
  assert.strictEqual(g.minuteAt(yAt(188), scale, 15), 195);
});

const free = { step: 15, axis: AXIS, slots: [], obstacles: [] };
for (let f = 0; f < AXIS; f += 15) free.slots.push(f);

test('dragging 12:00 to the 13:00 line picks exactly 60 minutes', () => {
  // 12:00 is minute 180 on a 09:00 axis; 13:00 is 240
  const r = g.pickRange(Object.assign({ anchor: 180, at: g.minuteAt(yAt(240), scale, 15) }, free));
  assert.deepStrictEqual(r, [180, 240]);
  assert.strictEqual(r[1] - r[0], 60);
});

test('dragging 10:00 to 11:00 picks 60, 11:00 to 12:30 picks 90 (tester saw 75 and 120)', () => {
  assert.deepStrictEqual(g.pickRange(Object.assign({ anchor: 60, at: g.minuteAt(yAt(120), scale, 15) }, free)), [60, 120]);
  assert.deepStrictEqual(g.pickRange(Object.assign({ anchor: 120, at: g.minuteAt(yAt(210), scale, 15) }, free)), [120, 210]);
});

test('the old measurement overshot: same pointer through the border box gives more than 60', () => {
  // the bug, kept as a guard that the test can tell the two apart
  const clientH = AXIS * HOUR / 60 - 2 * BORDER;
  const bad = { top: BOX_TOP, ppm: clientH / AXIS };
  const r = g.pickRange(Object.assign({ anchor: 180, at: g.minuteAt(yAt(240), bad, 15) }, free));
  assert.ok(r[1] - r[0] > 60, 'old maths gave ' + (r[1] - r[0]));
});

test('dragging upwards picks from the pointer to the end of the anchor slot', () => {
  assert.deepStrictEqual(g.pickRange(Object.assign({ anchor: 180, at: 120 }, free)), [120, 195]);
});

test('a short drag never picks less than one step', () => {
  assert.deepStrictEqual(g.pickRange(Object.assign({ anchor: 180, at: 180 }, free)), [180, 195]);
});

test('the pick stops at the next booking, break or closed time', () => {
  const r = g.pickRange({ anchor: 180, at: 300, step: 15, axis: AXIS, slots: free.slots, obstacles: [270, 400] });
  assert.deepStrictEqual(r, [180, 270]);
});

test('upwards the pick starts on a free slot, never on busy time', () => {
  const slots = free.slots.filter((f) => f < 90 || f >= 150); // 10:30-11:30 busy
  assert.deepStrictEqual(g.pickRange({ anchor: 180, at: 60, step: 15, axis: AXIS, slots, obstacles: [90] }), [150, 195]);
});

test('the pick never runs past the axis', () => {
  assert.deepStrictEqual(g.pickRange(Object.assign({ anchor: 570, at: 700 }, free)), [570, 600]);
});

test('resize by exactly one hour of pointer travel adds 60 minutes', () => {
  assert.strictEqual(g.resizeLen({ from: 60, dur: 30, dy: HOUR, ppm: scale.ppm, step: 15, axis: AXIS }), 90);
});

test('resize snaps, keeps at least one step and stops at the axis', () => {
  assert.strictEqual(g.resizeLen({ from: 60, dur: 30, dy: 0.95 * 20, ppm: scale.ppm, step: 15, axis: AXIS }), 45);
  assert.strictEqual(g.resizeLen({ from: 60, dur: 30, dy: -500, ppm: scale.ppm, step: 15, axis: AXIS }), 15);
  assert.strictEqual(g.resizeLen({ from: 570, dur: 15, dy: 500, ppm: scale.ppm, step: 15, axis: AXIS }), 30);
});
