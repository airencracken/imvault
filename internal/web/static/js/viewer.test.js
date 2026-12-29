// SPDX-License-Identifier: AGPL-3.0-or-later
const assert = require("node:assert/strict");
const { test } = require("node:test");
const { settle, dismisses, wayOut, fit, clampPan, zoomAt, newItems, address, sameWayUp, turned } = require("./viewer.js");

// random is a small repeatable generator, so a failure can be run again.
function random(seed) {
  return () => {
    seed = (seed * 1664525 + 1013904223) % 4294967296;
    return seed / 4294967296;
  };
}

test("a drag moves on only when it goes far or fast enough", () => {
  assert.equal(settle(-200, 390, 0), 1);
  assert.equal(settle(200, 390, 0), -1);
  assert.equal(settle(-100, 390, 0), 0);
  assert.equal(settle(-40, 390, -0.6), 1, "a flick needs little distance");
  assert.equal(settle(40, 390, 0.6), -1);
  assert.equal(settle(-300, 390, 0.6), 0, "flicking back changes the mind");
  assert.equal(settle(0, 390, 0), 0);
});

test("a drag never moves against its own direction, and mirrors", () => {
  const next = random(7);
  for (let i = 0; i < 2000; i++) {
    const dx = (next() - 0.5) * 900, width = 300 + next() * 1200, velocity = (next() - 0.5) * 3;
    const step = settle(dx, width, velocity);
    assert.ok([-1, 0, 1].includes(step));
    assert.ok(step * dx <= 0, `${dx} ${velocity} gave ${step}`);
    assert.equal(settle(-dx, width, -velocity) + step, 0);
  }
});

test("only a clear downward drag closes the viewer", () => {
  assert.equal(dismisses(200, 844, 0), true);
  assert.equal(dismisses(60, 844, 0.8), true);
  assert.equal(dismisses(60, 844, 0), false);
  assert.equal(dismisses(20, 844, 2), false, "a twitch is not a drag");
  assert.equal(dismisses(300, 844, -0.5), false, "pushing back up keeps it open");
  assert.equal(dismisses(-300, 844, 1), false);
});

test("a photo fits the stage, and a small one is not blown up", () => {
  assert.deepEqual(fit({width: 390, height: 844}, {width: 3900, height: 1000}), {width: 390, height: 100});
  assert.deepEqual(fit({width: 1000, height: 1000}, {width: 10, height: 20}), {width: 20, height: 40});
  assert.deepEqual(fit({width: 390, height: 844}, {width: 0, height: 0}), {width: 390, height: 844});
});

test("panning keeps the photo over the stage, and zooming keeps the spot", () => {
  const next = random(11);
  for (let i = 0; i < 2000; i++) {
    const stage = {width: 200 + next() * 1500, height: 200 + next() * 1500};
    const fitted = fit(stage, {width: 1 + next() * 6000, height: 1 + next() * 6000});
    const view = {scale: 1 + next() * 7, x: (next() - 0.5) * 9000, y: (next() - 0.5) * 9000};
    const kept = clampPan(view, stage, fitted);
    assert.equal(kept.scale, view.scale);
    for (const [at, side] of [["x", "width"], ["y", "height"]]) {
      const reach = Math.max(0, (fitted[side] * view.scale - stage[side]) / 2);
      assert.ok(Math.abs(kept[at]) <= reach + 1e-6);
    }
    assert.deepEqual(clampPan(kept, stage, fitted), kept);

    const point = {x: (next() - 0.5) * stage.width, y: (next() - 0.5) * stage.height};
    const zoomed = zoomAt(view, point, 1 + next() * 7);
    const under = (v) => (point.x - v.x) / v.scale;
    assert.ok(Math.abs(under(zoomed) - under(view)) < 1e-6);
  }
});

test("a photo pushed onto the next page is not listed twice", () => {
  const items = (...ids) => ids.map((id) => ({id}));
  assert.deepEqual(newItems(items("a", "b"), items("b", "c", "c", "d")), items("c", "d"));
  assert.deepEqual(newItems([], items("a", "a")), items("a"));
  assert.deepEqual(newItems(items("a"), []), []);
  assert.deepEqual(newItems([], items("__proto__", "constructor")), items("__proto__", "constructor"));
});

test("asking twice to close goes back only once", () => {
  assert.equal(wayOut(false, true), "back");
  assert.equal(wayOut(undefined, true), "back", "a viewer that was just opened");
  assert.equal(wayOut(true, true), "wait");
  assert.equal(wayOut(true, false), "wait");
  assert.equal(wayOut(false, false), "shut");
});

test("addresses stay on this site", () => {
  const base = "https://photos.example/s/shr_a_b/view?page=2";
  assert.equal(address("f/abc/preview?v=1", base), "https://photos.example/s/shr_a_b/f/abc/preview?v=1");
  assert.equal(address("?page=3", base), "https://photos.example/s/shr_a_b/view?page=3");
  assert.equal(address("/f/abc", base), "https://photos.example/f/abc");
  for (const bad of ["", undefined, "//evil.example/x", "https://evil.example/", "javascript:alert(1)", "data:text/html,x",
    "blob:https://photos.example/1", "https://photos.example:444/", "http://photos.example/", "\\\\evil.example\\x", "https://"]) {
    assert.equal(address(bad, base), "", String(bad));
  }
});

test("an original held another way does not replace an upright preview", () => {
  const n = 8, next = random(3);
  for (let round = 0; round < 50; round++) {
    const photo = Array.from({length: n * n}, (_, i) => (i % n) * 9 + Math.floor(i / n) * 17 + next() * 40);
    const ways = turned(photo, n);
    assert.equal(ways.length, 8);
    assert.deepEqual(ways[0], photo);
    assert.equal(sameWayUp(photo, photo.map((value) => value + 2), n), true);
    for (const way of ways.slice(1)) assert.equal(sameWayUp(photo, way, n), false);
  }
  assert.equal(sameWayUp(Array(64).fill(0), Array(64).fill(200), n), false, "a different picture");
});
