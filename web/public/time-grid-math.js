// Plugin-view time grid maths (pure, no DOM): turns a pointer's y into grid
// minutes for drag-to-pick, its ghost and the resize grip. One scale for all
// three: measured where minute 0 and the axis end are really drawn (two
// probes inside the column, app.js), never from the column's border box or
// clientHeight; a column's transparent border once made one hour read as
// 75-90 minutes (booking tester round 2, 2026-12-17).
// Unit test: node --test e2e/unit/time-grid-math_test.js
(function (root) {
  'use strict';

  // scale: top0 = y of minute 0, topAxis = y of the axis end, axis = minutes.
  function scale(top0, topAxis, axis) {
    if (!(axis > 0) || !(topAxis > top0)) return null;
    return { top: top0, ppm: (topAxis - top0) / axis };
  }

  // minuteAt: the pointer's y as grid minutes, snapped to the step.
  function minuteAt(y, sc, step) {
    return Math.round((y - sc.top) / sc.ppm / step) * step;
  }

  // pickRange keeps a pick on free time. o: anchor (the pressed slot's
  // minute), at (pointer minute), step, axis, slots (free slot minutes),
  // obstacles (start minutes of blocks/shades). Returns [lo, hi].
  function pickRange(o) {
    var free = {};
    for (var i = 0; i < o.slots.length; i++) free[o.slots[i]] = true;
    var lo = o.anchor;
    // upwards: only over free slots that join the anchor
    while (lo - o.step >= o.at && free[lo - o.step]) lo -= o.step;
    var hi = Math.max(o.anchor + o.step, o.at);
    var lim = o.axis;
    for (var j = 0; j < o.obstacles.length; j++) {
      var f = o.obstacles[j];
      if (f > lo && f < lim) lim = f;
    }
    hi = Math.min(hi, lim);
    if (hi <= lo) hi = Math.min(lo + o.step, o.axis);
    return [lo, hi];
  }

  // resizeLen: a block's new length after the grip moved dy pixels.
  function resizeLen(o) {
    var to = Math.round((o.from + o.dur + o.dy / o.ppm) / o.step) * o.step;
    if (to <= o.from) to = Math.ceil((o.from + 1) / o.step) * o.step;
    return Math.max(1, Math.min(to, o.axis) - o.from);
  }

  var api = { scale: scale, minuteAt: minuteAt, pickRange: pickRange, resizeLen: resizeLen };
  if (typeof module !== 'undefined' && module.exports) { module.exports = api; return; }

  // measure (browser only): the scale of a .tg-col, from two probes placed
  // with the same CSS the blocks use (top in minutes x --tg-hour).
  api.measure = function (col, axis) {
    var doc = col.ownerDocument;
    var a = doc.createElement('div'), b = doc.createElement('div');
    var css = 'position:absolute;inset-inline:0;height:0;visibility:hidden;pointer-events:none;top:';
    a.style.cssText = css + '0';
    b.style.cssText = css + 'calc(' + axis + ' * var(--tg-hour) / 60)';
    col.appendChild(a); col.appendChild(b);
    var sc = scale(a.getBoundingClientRect().top, b.getBoundingClientRect().top, axis);
    a.remove(); b.remove();
    return sc;
  };
  root.UTTimeGrid = api;
})(this);
