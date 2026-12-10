// SPDX-License-Identifier: AGPL-3.0-or-later
const assert = require("node:assert/strict");
const { test } = require("node:test");
const { keyAction, swipeDirection, pausedURL } = require("./slideshow.js");

test("keys step, pause and go full screen, and nothing else", () => {
  assert.equal(keyAction("ArrowLeft"), "prev");
  assert.equal(keyAction("PageUp"), "prev");
  assert.equal(keyAction("ArrowRight"), "next");
  assert.equal(keyAction("PageDown"), "next");
  assert.equal(keyAction(" "), "toggle");
  assert.equal(keyAction("k"), "toggle");
  assert.equal(keyAction("f"), "fullscreen");
  assert.equal(keyAction("F"), "fullscreen");
  for (const key of ["Enter", "Tab", "Escape", "a", "ArrowUp", "ArrowDown", "", "Home", "<script>"]) {
    assert.equal(keyAction(key), "", key);
  }
});

test("only a clear sideways swipe steps the slideshow", () => {
  assert.equal(swipeDirection(-80, 5), "next");
  assert.equal(swipeDirection(80, -5), "prev");
  assert.equal(swipeDirection(-49, 0), "");
  assert.equal(swipeDirection(30, 200), "");
  assert.equal(swipeDirection(-100, 80), "");
  assert.equal(swipeDirection(0, 0), "");
  // Property: a swipe never steps when it is more vertical than sideways.
  for (let i = 0; i < 2000; i++) {
    const dx = Math.round((Math.random() - 0.5) * 800), dy = Math.round((Math.random() - 0.5) * 800);
    const direction = swipeDirection(dx, dy);
    if (Math.abs(dy) >= Math.abs(dx)) assert.equal(direction, "", `${dx},${dy}`);
    if (direction) assert.equal(direction, dx < 0 ? "next" : "prev");
  }
});

test("pausing keeps the slide and the interval and drops only play", () => {
  assert.equal(pausedURL("/a/trip/slideshow?every=10&n=3&play=1"), "/a/trip/slideshow?every=10&n=3");
  assert.equal(pausedURL("https://photos.example.org/s/shr_a_b/slideshow?play=1&play=1&n=2"), "/s/shr_a_b/slideshow?n=2");
  assert.equal(pausedURL("/a/trip/slideshow"), "/a/trip/slideshow");
  // It never leaves the site, whatever it is handed.
  assert.equal(pausedURL("https://evil.example/x?play=1").startsWith("/"), true);
});
