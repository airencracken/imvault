// SPDX-License-Identifier: AGPL-3.0-or-later
// Album slideshow. The page already works as plain links, with a refresh
// that only applies without JavaScript; this keeps the slideshow on one page
// so full screen survives each slide, and adds keys, swipes and the timer.
(function () {
  "use strict";

  // keyAction maps a key to what it does in the slideshow, or "".
  function keyAction(key) {
    switch (key) {
      case "ArrowLeft": case "PageUp": return "prev";
      case "ArrowRight": case "PageDown": return "next";
      case " ": case "Spacebar": case "k": return "toggle";
      case "f": case "F": return "fullscreen";
      default: return "";
    }
  }

  // swipeDirection reads a finished touch: a clear sideways movement steps
  // the slideshow, anything else is left to the browser.
  function swipeDirection(dx, dy) {
    if (Math.abs(dx) < 50 || Math.abs(dx) < Math.abs(dy) * 1.5) return "";
    return dx < 0 ? "next" : "prev";
  }

  // pausedURL turns a slideshow address into the same slide, paused.
  function pausedURL(href) {
    var url = new URL(href, "http://imvault.invalid");
    url.searchParams.delete("play");
    return url.pathname + url.search;
  }

  if (typeof module !== "undefined") module.exports = { keyAction, swipeDirection, pausedURL };
  if (typeof document === "undefined") return;

  var root = document.querySelector("[data-slideshow]");
  if (!root) return;
  var reduced = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  var timer = 0;
  var loading = null;
  var fullscreen = root.querySelector("[data-slide-fullscreen]");

  function control(name) { return root.querySelector('[data-slide-control="' + name + '"]'); }

  function schedule() {
    clearTimeout(timer);
    root.classList.remove("is-counting");
    if (root.dataset.playing !== "true") return;
    var media = root.querySelector("[data-slide-media]");
    if (media && media.tagName === "VIDEO") {
      // A clip plays to its end before the slideshow moves on.
      media.addEventListener("ended", function () { go(control("next")); }, { once: true });
      media.play().catch(function () { timer = setTimeout(function () { go(control("next")); }, interval()); });
      return;
    }
    void root.offsetWidth; // restart the progress line's animation
    root.style.setProperty("--slide-interval", interval() + "ms");
    root.classList.add("is-counting");
    timer = setTimeout(function () { go(control("next")); }, interval());
  }

  function interval() { return (parseInt(root.dataset.interval, 10) || 5) * 1000; }

  function preload() {
    if (root.dataset.nextImage) new Image().src = root.dataset.nextImage;
  }

  // load swaps in the slideshow at href, keeping this element (and so full
  // screen) in place. Anything going wrong falls back to an ordinary visit.
  function load(href) {
    if (loading) loading.abort();
    loading = new AbortController();
    clearTimeout(timer);
    var focused = document.activeElement && document.activeElement.closest && document.activeElement.closest("[data-slide-control]");
    var focusName = focused ? focused.dataset.slideControl : "";
    return fetch(href, { signal: loading.signal, credentials: "same-origin", headers: { Accept: "text/html" } })
      .then(function (response) {
        if (!response.ok) throw new Error("status " + response.status);
        return response.text();
      })
      .then(function (html) {
        var next = new DOMParser().parseFromString(html, "text/html").querySelector("[data-slideshow]");
        if (!next) throw new Error("no slideshow");
        Array.prototype.forEach.call(next.attributes, function (attr) { root.setAttribute(attr.name, attr.value); });
        if (!next.dataset.nextImage) delete root.dataset.nextImage;
        root.replaceChildren.apply(root, Array.prototype.slice.call(next.childNodes).map(function (node) {
          return document.importNode(node, true);
        }));
        history.replaceState(null, "", href);
        fullscreen = root.querySelector("[data-slide-fullscreen]");
        prepare();
        if (focusName && control(focusName)) control(focusName).focus();
        loading = null;
      })
      .catch(function (error) {
        if (error.name !== "AbortError") window.location.assign(href);
      });
  }

  function go(link) {
    if (link) load(link.getAttribute("href"));
  }

  function toggleFullscreen() {
    if (!document.fullscreenEnabled) return;
    if (document.fullscreenElement) document.exitFullscreen().catch(function () {});
    else root.requestFullscreen().catch(function () {});
  }

  function labelFullscreen() {
    if (!fullscreen || !document.fullscreenEnabled) return;
    fullscreen.hidden = false;
    fullscreen.textContent = document.fullscreenElement ? "Leave full screen" : "Full screen";
    fullscreen.setAttribute("aria-pressed", document.fullscreenElement ? "true" : "false");
  }

  function prepare() {
    labelFullscreen();
    var apply = root.querySelector("[data-slide-apply]");
    if (apply) apply.hidden = true;
    preload();
    schedule();
  }

  root.addEventListener("click", function (event) {
    var link = event.target.closest("[data-slide-control]");
    if (link && link.dataset.slideControl !== "exit") {
      event.preventDefault();
      go(link);
      return;
    }
    if (link && document.fullscreenElement) document.exitFullscreen().catch(function () {});
    if (event.target.closest("[data-slide-fullscreen]")) toggleFullscreen();
  });

  root.addEventListener("change", function (event) {
    var form = event.target.closest("[data-slide-interval]");
    if (!form) return;
    var url = new URL(form.getAttribute("action"), window.location.href);
    new FormData(form).forEach(function (value, name) { url.searchParams.set(name, value); });
    load(url.pathname + url.search);
  });

  document.addEventListener("keydown", function (event) {
    if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey || event.isComposing) return;
    var action = keyAction(event.key);
    if (!action) return;
    var target = event.target;
    var typing = target.closest && target.closest("input, select, textarea, [contenteditable]");
    var onControl = target.closest && target.closest("a, button, video");
    // Space and Enter keep their usual meaning on a focused control.
    if (typing || (action === "toggle" && onControl)) return;
    event.preventDefault();
    if (action === "fullscreen") toggleFullscreen();
    else go(control(action));
  });

  var start = null;
  root.addEventListener("touchstart", function (event) {
    if (event.touches.length === 1) start = { x: event.touches[0].clientX, y: event.touches[0].clientY };
  }, { passive: true });
  root.addEventListener("touchend", function (event) {
    if (!start || event.changedTouches.length !== 1) return;
    var direction = swipeDirection(event.changedTouches[0].clientX - start.x, event.changedTouches[0].clientY - start.y);
    start = null;
    if (direction && !event.target.closest("video, form")) go(control(direction));
  }, { passive: true });

  document.addEventListener("fullscreenchange", labelFullscreen);

  // With reduced motion the slideshow never moves on by itself until asked:
  // it opens paused, and Play still works.
  if (reduced && root.dataset.playing === "true") {
    load(pausedURL(window.location.href));
    return;
  }
  prepare();
})();
