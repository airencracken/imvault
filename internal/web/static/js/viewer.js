// SPDX-License-Identifier: AGPL-3.0-or-later
// Full-screen photo viewer. Tiles are ordinary links; this opens them over
// the page instead, and moves through the listing they belong to by swipe,
// key and button. It knows only what the page's own tiles say. At the end of
// a page it reads the listing's next page, the same one the pager links to,
// so the server decides what may be seen exactly as it does for the listing.
(function () {
  "use strict";

  var gap = 16;          // pixels between neighboring photos
  var slop = 8;          // how far a touch moves before it is a drag
  var ahead = 5;         // how close to the end the next page is fetched
  var closeUp = 2.5;     // the zoom a double tap gives
  var largest = 26e6;    // pixels; more than this is too much for a phone

  // --- decisions, kept apart from the page so they can be tested ----------

  // settle reads a finished sideways drag: 1 for the next photo, -1 for the
  // previous one, 0 to spring back. Velocity is in pixels per millisecond. A
  // flick back the other way cancels, however far the photo was dragged.
  function settle(dx, width, velocity) {
    if (Math.abs(velocity) > 0.4) return dx * velocity > 0 ? (dx < 0 ? 1 : -1) : 0;
    if (Math.abs(dx) < width / 3) return 0;
    return dx < 0 ? 1 : -1;
  }

  // dismisses reports whether a finished downward drag closes the viewer.
  function dismisses(dy, height, velocity) {
    if (dy <= 0 || velocity < -0.2) return false;
    return dy > height / 5 || (velocity > 0.5 && dy > 30);
  }

  // wayOut is how a request to close the viewer is met. Going back over its
  // history entry takes a moment, and one press can ask twice: as the dialog's
  // cancel and again as its close, or as a held Escape. A second step back
  // would leave the page, so it waits.
  function wayOut(leaving, hasEntry) {
    if (leaving) return "wait";
    return hasEntry ? "back" : "shut";
  }

  // fit is the size a photo takes on the stage at no zoom. A small one grows
  // to at most twice its own size, so it does not turn to mush.
  function fit(stage, photo) {
    if (!photo.width || !photo.height) return { width: stage.width, height: stage.height };
    var scale = Math.min(stage.width / photo.width, stage.height / photo.height, 2);
    return { width: photo.width * scale, height: photo.height * scale };
  }

  // clampPan keeps a zoomed photo's edges from coming inside the stage's.
  function clampPan(view, stage, fitted) {
    var x = Math.max(0, (fitted.width * view.scale - stage.width) / 2);
    var y = Math.max(0, (fitted.height * view.scale - stage.height) / 2);
    return {
      scale: view.scale,
      x: Math.min(x, Math.max(-x, view.x)),
      y: Math.min(y, Math.max(-y, view.y)),
    };
  }

  // zoomAt changes the zoom while the spot at point, measured from the middle
  // of the stage, stays under the finger.
  function zoomAt(view, point, scale) {
    var by = scale / view.scale;
    return { scale: scale, x: point.x - (point.x - view.x) * by, y: point.y - (point.y - view.y) * by };
  }

  // newItems leaves out what is already listed: photos added while somebody
  // is looking push others onto the next page a second time.
  function newItems(items, page) {
    var seen = new Set(items.map(function (item) { return item.id; }));
    return page.filter(function (item) {
      if (seen.has(item.id)) return false;
      seen.add(item.id);
      return true;
    });
  }

  // address resolves a listing's address, and refuses any other site's.
  function address(value, base) {
    if (!value) return "";
    try {
      var url = new URL(value, base);
      return url.origin === new URL(base).origin && /^https?:$/.test(url.protocol) ? url.href : "";
    } catch (error) {
      return "";
    }
  }

  // turned gives an n by n grid of brightness each way a photo can be held.
  function turned(cells, n) {
    var ways = [];
    for (var way = 0; way < 8; way++) {
      var out = [];
      for (var y = 0; y < n; y++) {
        for (var x = 0; x < n; x++) {
          var a = way & 1 ? n - 1 - x : x;
          var b = way & 2 ? n - 1 - y : y;
          out.push(way & 4 ? cells[a * n + b] : cells[b * n + a]);
        }
      }
      ways.push(out);
    }
    return ways;
  }

  // sameWayUp reports whether two copies of a photo are held the same way. An
  // original whose camera details were removed has also lost the note saying
  // which way up it goes, and must not replace a preview that is upright.
  function sameWayUp(preview, original, n) {
    var off = turned(original, n).map(function (cells) {
      return cells.reduce(function (sum, value, i) { return sum + Math.abs(value - preview[i]); }, 0);
    });
    return off[0] / (n * n) < 24 && off.every(function (difference) { return off[0] <= difference; });
  }

  if (typeof module !== "undefined") {
    module.exports = { settle, dismisses, wayOut, fit, clampPan, zoomAt, newItems, address, sameWayUp, turned };
  }
  if (typeof document === "undefined") return;

  var dialog = document.querySelector("[data-viewer-dialog]");
  if (!dialog || typeof dialog.showModal !== "function") return;

  function part(name) { return dialog.querySelector("[data-viewer-" + name + "]"); }
  var stage = part("stage"), track = part("track"), place = part("place"), caption = part("caption");
  var zoomButton = part("zoom"), link = part("link"), notice = part("notice"), status = part("status");
  var steps = Array.prototype.slice.call(dialog.querySelectorAll("[data-viewer-step]"));
  var still = window.matchMedia("(prefers-reduced-motion: reduce)");
  var viewport = document.querySelector('meta[name="viewport"]');
  var viewportContent = viewport ? viewport.content : "";

  // open holds everything about the viewer while it is open, and is null
  // otherwise. Anything that finishes late checks it is still the same one.
  var open = null;

  function current() { return open.items[open.index]; }

  // --- reading listings ----------------------------------------------------

  function readItem(element, base) {
    var data = element.dataset;
    return {
      id: data.viewerItem, kind: data.viewerKind, label: data.viewerLabel || "", list: base,
      src: address(data.viewerSrc, base), thumb: address(data.viewerThumb, base),
      clip: address(data.viewerClip, base), full: address(data.viewerFull, base),
      page: address(data.viewerPage, base), download: address(data.viewerDownload, base),
      width: Number(data.viewerWidth) || 0, height: Number(data.viewerHeight) || 0,
    };
  }

  function readList(root, base) {
    var items = newItems([], Array.prototype.map.call(root.querySelectorAll("[data-viewer-item]"), function (element) {
      return readItem(element, base);
    }));
    return {
      items: items,
      first: Number(root.dataset.viewerFirst) || 1,
      total: Number(root.dataset.viewerTotal) || items.length,
      previous: address(root.dataset.viewerPrev, base),
      next: address(root.dataset.viewerNext, base),
    };
  }

  function fetchList(url) {
    return fetch(url, { credentials: "same-origin", headers: { Accept: "text/html" } }).then(function (response) {
      if (!response.ok) throw new Error("status " + response.status);
      return response.text().then(function (html) {
        var root = new DOMParser().parseFromString(html, "text/html").querySelector('[data-viewer="list"]');
        // A sign-in page, for one, is an answer without a listing in it.
        if (!root) throw new Error("no listing");
        return readList(root, response.url || url);
      });
    });
  }

  function indexOf(items, id) {
    return items.findIndex(function (item) { return item.id === id; });
  }

  // more fetches the page before or after what is loaded, and answers
  // whether there is now something further on that side.
  function more(side) {
    var mine = open;
    if (mine.loading[side]) return mine.loading[side];
    var url = side < 0 ? mine.previous : mine.next;
    if (!url) return Promise.resolve(false);
    mine.loading[side] = fetchList(url).then(function (page) {
      mine.loading[side] = null;
      if (open !== mine) return false;
      var added = newItems(mine.items, page.items);
      if (side < 0) {
        var key = mine.items[0].key;
        added.forEach(function (item, i) { item.key = key - added.length + i; });
        mine.items = added.concat(mine.items);
        mine.index += added.length;
        mine.previous = page.previous;
        mine.first = page.previous ? Math.max(1, mine.first - added.length) : 1;
      } else {
        var last = mine.items[mine.items.length - 1].key;
        added.forEach(function (item, i) { item.key = last + 1 + i; });
        mine.items = mine.items.concat(added);
        mine.next = page.next;
      }
      mine.total = page.total;
      describe();
      fill();
      return added.length > 0 || more(side);
    }).catch(function () {
      mine.loading[side] = null;
      return false;
    });
    return mine.loading[side];
  }

  // --- slides --------------------------------------------------------------

  function element(name, className) {
    var made = document.createElement(name);
    if (className) made.className = className;
    return made;
  }

  function picture(src, alt) {
    var image = new Image();
    image.className = "viewer-photo";
    image.alt = alt;
    image.draggable = false;
    image.decoding = "async";
    image.src = src;
    return image;
  }

  // limit stops a small photo from being blown up past twice its size.
  function limit(slide) {
    var size = measured(slide);
    if (!size.width) return;
    Array.prototype.forEach.call(slide.zoom.querySelectorAll(".viewer-photo"), function (image) {
      image.style.maxWidth = size.width * 2 + "px";
      image.style.maxHeight = size.height * 2 + "px";
    });
  }

  function measured(slide) {
    var item = slide.item;
    if (item.width && item.height) return { width: item.width, height: item.height };
    return { width: slide.photo ? slide.photo.naturalWidth : 0, height: slide.photo ? slide.photo.naturalHeight : 0 };
  }

  function note(slide, text, href, linkText) {
    var box = element("p", "viewer-note");
    box.textContent = text + " ";
    if (href) {
      var anchor = element("a");
      anchor.href = href;
      anchor.textContent = linkText;
      anchor.download = "";
      box.append(anchor);
    }
    slide.el.append(box);
  }

  // load puts the photo over its thumbnail once it has arrived, so moving on
  // never shows an empty stage.
  function load(slide) {
    if (slide.photo) return;
    var item = slide.item;
    var photo = slide.photo = picture(item.src, item.label);
    photo.addEventListener("load", function () {
      slide.zoom.append(photo);
      if (slide.placeholder) slide.placeholder.remove();
      slide.el.classList.remove("is-loading");
      limit(slide);
    });
    photo.addEventListener("error", function () {
      slide.el.classList.remove("is-loading");
      note(slide, "This photo couldn't be loaded.");
    });
  }

  function playButton(slide, label, start) {
    var button = element("button", "viewer-button viewer-play");
    button.type = "button";
    button.setAttribute("aria-label", label);
    button.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M8 5l11 7-11 7z"/></svg>';
    button.addEventListener("click", function () {
      button.remove();
      start();
    });
    slide.el.append(button);
  }

  function play(slide) {
    var item = slide.item;
    var video = slide.video = element("video", "viewer-video");
    video.controls = true;
    video.playsInline = true;
    video.poster = item.thumb;
    video.setAttribute("aria-label", item.label);
    video.addEventListener("error", function () {
      if (!video.isConnected) return;
      video.remove();
      slide.video = null;
      note(slide, "Your browser cannot play this clip.", item.clip, "Download it");
    });
    video.src = item.clip;
    slide.zoom.replaceChildren();
    slide.el.append(video);
    video.focus();
    video.play().catch(function () { /* The controls are there to start it. */ });
  }

  function makeSlide(item) {
    var slide = { item: item, el: element("div", "viewer-slide"), zoom: element("div", "viewer-zoomed"), view: { scale: 1, x: 0, y: 0 } };
    slide.el.dataset.viewerKind = item.kind;
    slide.el.append(slide.zoom);
    slide.el.style.transform = "translate3d(" + offset(item.key) + ", 0, 0)";
    slide.placeholder = picture(item.thumb, item.kind === "photo" ? "" : item.label);
    slide.placeholder.addEventListener("error", function () { slide.placeholder.remove(); });
    slide.zoom.append(slide.placeholder);
    limit(slide);
    if (item.kind === "clip") playButton(slide, "Play clip", function () { play(slide); });
    if (item.kind === "photo") {
      slide.el.classList.add("is-loading");
      load(slide);
    }
    return slide;
  }

  // An animation is served whole, so it is only fetched once it is looked at,
  // and with reduced motion only when asked for.
  function animate(slide) {
    if (slide.item.kind !== "animation" || slide.photo || slide.offered) return;
    if (!still.matches) {
      load(slide);
      return;
    }
    slide.offered = true;
    playButton(slide, "Play animation", function () {
      load(slide);
      dialog.focus();
    });
  }

  function offset(key) { return "calc(" + key * 100 + "% + " + key * gap + "px)"; }

  // fill builds the slides either side of the current one, which is also what
  // fetches them ahead of time, and tidies the rest away once they are out of
  // sight.
  function fill() {
    var wanted = new Set();
    for (var i = open.index - 1; i <= open.index + 1; i++) {
      var item = open.items[i];
      if (!item) continue;
      wanted.add(item.id);
      if (!open.slides.has(item.id)) {
        var slide = makeSlide(item);
        open.slides.set(item.id, slide);
        track.append(slide.el);
      }
    }
    open.slides.forEach(function (slide, id) {
      var here = id === current().id;
      slide.el.inert = !here;
      slide.el.setAttribute("aria-hidden", String(!here));
      if (here) animate(slide);
      else {
        reset(slide);
        if (slide.video) slide.video.pause();
      }
    });
    clearTimeout(open.tidy);
    var mine = open;
    open.tidy = setTimeout(function () {
      if (open !== mine) return;
      open.slides.forEach(function (slide, id) {
        if (wanted.has(id)) return;
        discard(slide);
        open.slides.delete(id);
      });
    }, still.matches ? 0 : 400);
  }

  function discard(slide) {
    if (slide.video) {
      slide.video.pause();
      slide.video.removeAttribute("src");
      slide.video.load();
    }
    slide.el.remove();
  }

  function slideNow() { return open.slides.get(current().id); }

  // --- moving --------------------------------------------------------------

  // position puts the current photo in the middle, dx pixels off while it is
  // being dragged. smooth lets it glide there.
  function position(dx, smooth) {
    track.classList.toggle("is-gliding", smooth && !still.matches);
    track.style.transform = "translate3d(calc(" + -current().key * 100 + "% + " + (dx - current().key * gap) + "px), 0, 0)";
  }

  function hasMore(step) {
    return open.index + step >= 0 && open.index + step < open.items.length || !!(step < 0 ? open.previous : open.next);
  }

  function say(text) {
    notice.textContent = text;
    notice.hidden = !text;
  }

  function go(step) {
    var item = open.items[open.index + step];
    if (item) {
      open.index += step;
      say("");
      show(true);
      return;
    }
    position(0, true);
    if (!hasMore(step)) return;
    var mine = open, from = current();
    status.textContent = "Loading more photos.";
    more(step).then(function (found) {
      // Somebody who has moved on meanwhile is not pulled back.
      if (open !== mine || current() !== from) return;
      if (found) go(step);
      else if (hasMore(step)) say("More photos couldn't be loaded. Try again in a moment.");
      else describe();
    });
  }

  function show(smooth) {
    position(0, smooth);
    fill();
    describe();
    remember();
    if (open.index >= open.items.length - ahead) more(1);
    if (open.index < ahead) more(-1);
  }

  // describe writes the position, caption and links, and says them aloud
  // when they change.
  function describe() {
    var item = current();
    var alone = open.items.length === 1 && !open.previous && !open.next;
    // Once the listing's end is loaded its length is known for certain.
    var total = open.next ? Math.max(open.total, open.first + open.items.length) : open.first + open.items.length - 1;
    place.textContent = alone ? "" : open.first + open.index + " of " + total;
    caption.textContent = item.label;
    steps.forEach(function (button) {
      button.hidden = alone;
      // Kept focusable at either end, so a keyboard does not lose its place.
      button.setAttribute("aria-disabled", String(!hasMore(Number(button.dataset.viewerStep))));
    });
    link.hidden = !item.page && !item.download;
    link.textContent = item.page ? "Photo page" : "Download";
    link.href = item.page || item.download || "#";
    if (item.page) link.removeAttribute("download");
    else link.setAttribute("download", "");
    zoomButton.hidden = item.kind === "clip";
    showZoom();
    var spoken = (alone ? "" : (item.kind === "clip" ? "Clip " : "Photo ") + place.textContent + ". ") + item.label;
    if (status.textContent !== spoken) status.textContent = spoken;
  }

  function hideControls(hide) {
    dialog.classList.toggle("is-bare", hide);
    if (hide && dialog.contains(document.activeElement) && document.activeElement.closest("[data-viewer-controls]")) dialog.focus();
  }

  // --- zoom ----------------------------------------------------------------

  function stageSize() { return { width: stage.clientWidth, height: stage.clientHeight }; }
  function fitted(slide) { return fit(stageSize(), measured(slide)); }

  function furthest(slide) {
    return Math.min(8, Math.max(4, measured(slide).width / fitted(slide).width));
  }

  function apply(slide, view, smooth) {
    slide.view = view;
    slide.zoom.classList.toggle("is-gliding", !!smooth && !still.matches);
    slide.zoom.style.transform = view.scale === 1 && !view.x && !view.y ? "" :
      "translate3d(" + view.x + "px, " + view.y + "px, 0) scale(" + view.scale + ")";
    if (slide === slideNow()) showZoom();
    sharpen(slide);
  }

  function reset(slide) {
    if (slide.view.scale !== 1) apply(slide, { scale: 1, x: 0, y: 0 });
  }

  function showZoom() {
    var slide = slideNow();
    var zoomed = !!slide && slide.view.scale > 1.01;
    var label = zoomed ? "Zoom out" : "Zoom in";
    dialog.classList.toggle("is-zoomed", zoomed);
    zoomButton.setAttribute("aria-label", label);
    zoomButton.title = label;
  }

  function zoomTo(slide, scale, point) {
    if (!slide || slide.item.kind === "clip") return;
    scale = Math.min(furthest(slide), Math.max(1, scale));
    var view = scale === 1 ? { scale: 1, x: 0, y: 0 } : zoomAt(slide.view, point || { x: 0, y: 0 }, scale);
    apply(slide, clampPan(view, stageSize(), fitted(slide)), true);
  }

  function toggleZoom(point) {
    var slide = slideNow();
    zoomTo(slide, slide.view.scale > 1.01 ? 1 : closeUp, point);
  }

  function brightness(image) {
    var n = 16;
    var canvas = element("canvas");
    canvas.width = canvas.height = n;
    var context = canvas.getContext("2d", { willReadFrequently: true });
    context.drawImage(image, 0, 0, n, n);
    var data = context.getImageData(0, 0, n, n).data, cells = [];
    for (var i = 0; i < data.length; i += 4) cells.push((data[i] + data[i + 1] + data[i + 2]) / 3);
    return cells;
  }

  // sharpen fetches the original once the preview has no more detail to give.
  function sharpen(slide) {
    var item = slide.item, photo = slide.photo;
    if (!item.full || slide.sharpened || slide.view.scale <= 1.01 || !photo || !photo.naturalWidth) return;
    if (item.width * item.height > largest || item.width <= photo.naturalWidth * 1.1) return;
    if (fitted(slide).width * slide.view.scale * (window.devicePixelRatio || 1) <= photo.naturalWidth * 1.1) return;
    slide.sharpened = true;
    var full = picture(item.full, item.label);
    full.addEventListener("load", function () {
      if (!photo.isConnected || Math.abs(full.naturalWidth / full.naturalHeight - photo.naturalWidth / photo.naturalHeight) > 0.02) return;
      if (!sameWayUp(brightness(photo), brightness(full), 16)) return;
      slide.zoom.append(full);
      photo.remove();
      slide.photo = full;
      limit(slide);
    });
  }

  // --- touch and mouse -----------------------------------------------------

  var pointers = new Map();
  var gesture = null;
  var lastTap = null;
  var tapTimer = 0;
  var dragged = false;

  // spot is where a pointer is, measured from the middle of the viewer: the
  // stage itself moves under a finger that drags it down.
  function spot(event) {
    var box = dialog.getBoundingClientRect();
    return { x: event.clientX - box.left - box.width / 2, y: event.clientY - box.top - box.height / 2 };
  }

  // onClipControls leaves the bottom of a playing clip to its own controls.
  function onClipControls(event) {
    var video = event.target.closest("video");
    return !!video && event.clientY > video.getBoundingClientRect().bottom - 72;
  }

  function lift(dy) {
    var part = Math.min(1, dy / stage.clientHeight);
    stage.style.transform = dy ? "translate3d(0, " + dy + "px, 0) scale(" + (1 - part * 0.3) + ")" : "";
    dialog.style.setProperty("--viewer-shade", String(1 - part * 0.8));
    dialog.classList.toggle("is-leaving", dy > 0);
  }

  function begin(at, mode) {
    gesture = { mode: mode, from: at, view: slideNow().view, dx: 0, dy: 0, trail: [] };
  }

  function beginPinch() {
    var both = Array.from(pointers.values());
    position(0, false);
    lift(0);
    dragged = true;
    gesture = {
      mode: "pinch", view: slideNow().view, apart: Math.max(1, Math.hypot(both[0].x - both[1].x, both[0].y - both[1].y)),
      from: { x: (both[0].x + both[1].x) / 2, y: (both[0].y + both[1].y) / 2 },
    };
  }

  stage.addEventListener("pointerdown", function (event) {
    if (event.button !== 0) return;
    if (!pointers.size) dragged = false;
    if (onClipControls(event)) return;
    pointers.set(event.pointerId, spot(event));
    if (pointers.size === 1) begin(spot(event), "waiting");
    else if (pointers.size === 2 && current().kind !== "clip") beginPinch();
    else gesture = null;
  });

  function choose(slide, dx, dy) {
    if (slide.view.scale > 1.01) return "pan";
    if (Math.abs(dx) > Math.abs(dy)) return "swipe";
    return dy > 0 ? "dismiss" : "ignore";
  }

  // sideways moves the row of photos, with resistance where there are none.
  function sideways(dx) {
    gesture.dx = dx && !hasMore(dx < 0 ? 1 : -1) ? dx / 3 : dx;
    position(gesture.dx, false);
  }

  function drag(slide, at) {
    var dx = at.x - gesture.from.x, dy = at.y - gesture.from.y;
    gesture.trail.push({ x: at.x, y: at.y, at: performance.now() });
    if (gesture.trail.length > 6) gesture.trail.shift();
    if (gesture.mode === "swipe") sideways(dx);
    if (gesture.mode === "dismiss") {
      gesture.dy = Math.max(0, dy);
      lift(gesture.dy);
    }
    if (gesture.mode === "pan") {
      var wanted = { scale: slide.view.scale, x: gesture.view.x + dx, y: gesture.view.y + dy };
      var kept = clampPan(wanted, stageSize(), fitted(slide));
      apply(slide, kept);
      // Dragging on from an edge of a zoomed photo leads to its neighbor.
      var started = clampPan(gesture.view, stageSize(), fitted(slide));
      var over = wanted.x - kept.x;
      sideways(Math.abs(kept.x - started.x) < 1 ? over : 0);
    }
  }

  function pinch(slide) {
    var both = Array.from(pointers.values());
    var apart = Math.hypot(both[0].x - both[1].x, both[0].y - both[1].y);
    var middle = { x: (both[0].x + both[1].x) / 2, y: (both[0].y + both[1].y) / 2 };
    var scale = Math.min(furthest(slide) * 1.2, Math.max(0.7, gesture.view.scale * apart / gesture.apart));
    var view = zoomAt(gesture.view, gesture.from, scale);
    apply(slide, { scale: scale, x: view.x + middle.x - gesture.from.x, y: view.y + middle.y - gesture.from.y });
  }

  stage.addEventListener("pointermove", function (event) {
    if (!pointers.has(event.pointerId) || !gesture || !open) return;
    var at = spot(event), slide = slideNow();
    pointers.set(event.pointerId, at);
    if (gesture.mode === "pinch") {
      dragged = true;
      pinch(slide);
      return;
    }
    if (gesture.mode === "waiting") {
      var dx = at.x - gesture.from.x, dy = at.y - gesture.from.y;
      if (Math.hypot(dx, dy) < slop) return;
      dragged = true;
      gesture.mode = choose(slide, dx, dy);
      stage.setPointerCapture(event.pointerId);
    }
    drag(slide, at);
  });

  // speed is how fast the last tenth of a second of a drag went. A finger
  // that stopped before letting go has none.
  function speed(axis) {
    var now = performance.now();
    var recent = gesture.trail.filter(function (point) { return now - point.at < 100; });
    if (recent.length < 2) return 0;
    var first = recent[0], last = recent[recent.length - 1];
    return (last[axis] - first[axis]) / Math.max(1, last.at - first.at);
  }

  function release(slide) {
    var step = gesture.mode === "swipe" || gesture.mode === "pan" && gesture.dx ? settle(gesture.dx, stage.clientWidth, speed("x")) : 0;
    if (gesture.mode === "dismiss") {
      if (dismisses(gesture.dy, stage.clientHeight, speed("y"))) return leave();
      stage.classList.add("is-gliding");
      lift(0);
    }
    if (gesture.mode === "pinch") zoomTo(slide, slide.view.scale, { x: 0, y: 0 });
    if (step && hasMore(step)) go(step);
    else position(0, true);
  }

  function tap(event) {
    if (event.target.closest("button, a, video")) return;
    var at = spot(event);
    var again = lastTap && performance.now() - lastTap.at < 300 && Math.hypot(at.x - lastTap.x, at.y - lastTap.y) < 40;
    clearTimeout(tapTimer);
    if (again) {
      lastTap = null;
      toggleZoom(at);
      return;
    }
    lastTap = { x: at.x, y: at.y, at: performance.now() };
    tapTimer = setTimeout(function () {
      if (open) hideControls(!dialog.classList.contains("is-bare"));
    }, 300);
  }

  function lifted(event) {
    if (!pointers.delete(event.pointerId) || !gesture || !open) return;
    var slide = slideNow(), mode = gesture.mode;
    stage.classList.remove("is-gliding");
    if (mode === "waiting" && !dragged && event.type === "pointerup") tap(event);
    else if (mode !== "waiting" && event.type === "pointerup") release(slide);
    else if (event.type === "pointercancel") {
      position(0, true);
      lift(0);
    }
    if (!open) return;
    // One finger left of a pinch goes on to move the photo.
    if (mode === "pinch" && pointers.size === 1) begin(Array.from(pointers.values())[0], "waiting");
    else gesture = null;
  }
  stage.addEventListener("pointerup", lifted);
  stage.addEventListener("pointercancel", lifted);

  // The browser makes nothing of a drag the viewer has taken: no scrolling,
  // and no fling whose tail would swallow the next tap on the page.
  stage.addEventListener("touchmove", function (event) {
    if (event.cancelable) event.preventDefault();
  }, { passive: false });

  // A drag that ends on a button is not a press of it.
  stage.addEventListener("click", function (event) {
    if (!dragged) return;
    event.preventDefault();
    event.stopPropagation();
  }, true);

  // A trackpad pinch arrives as a wheel with the control key.
  stage.addEventListener("wheel", function (event) {
    event.preventDefault();
    if (!event.ctrlKey) return;
    var slide = slideNow();
    zoomTo(slide, slide.view.scale * Math.exp(-event.deltaY / 100), spot(event));
  }, { passive: false });

  // Safari's own page zoom would fight with the pinch.
  dialog.addEventListener("gesturestart", function (event) { event.preventDefault(); });

  // --- keys and buttons ----------------------------------------------------

  function pan(x, y) {
    var slide = slideNow();
    var view = slide.view;
    apply(slide, clampPan({ scale: view.scale, x: view.x + x, y: view.y + y }, stageSize(), fitted(slide)), true);
  }

  var keys = {
    PageUp: function () { go(-1); }, PageDown: function () { go(1); },
    "+": function () { zoomTo(slideNow(), slideNow().view.scale * 1.5); },
    "=": function () { zoomTo(slideNow(), slideNow().view.scale * 1.5); },
    "-": function () { zoomTo(slideNow(), slideNow().view.scale / 1.5); },
    "0": function () { zoomTo(slideNow(), 1); },
    h: function () { hideControls(!dialog.classList.contains("is-bare")); },
  };
  var arrows = { ArrowLeft: [1, 0], ArrowRight: [-1, 0], ArrowUp: [0, 1], ArrowDown: [0, -1] };

  // On the document, since tabbing out to the browser's own controls and back
  // can leave the focus nowhere in particular.
  document.addEventListener("keydown", function (event) {
    if (!open || event.altKey || event.ctrlKey || event.metaKey || event.isComposing) return;
    if (event.key === "Tab" && dialog.classList.contains("is-bare")) hideControls(false);
    var arrow = arrows[event.key];
    // A focused clip keeps the arrow keys for its own controls.
    if (arrow && event.target.closest("video")) return;
    if (arrow && slideNow().view.scale > 1.01) pan(arrow[0] * 80, arrow[1] * 80);
    else if (arrow && arrow[0]) go(-arrow[0]);
    else if (keys[event.key]) keys[event.key]();
    else return;
    event.preventDefault();
  });

  dialog.addEventListener("click", function (event) {
    var step = event.target.closest("[data-viewer-step]");
    if (step && step.getAttribute("aria-disabled") !== "true") go(Number(step.dataset.viewerStep));
    if (event.target.closest("[data-viewer-zoom]")) toggleZoom();
    if (event.target.closest("[data-viewer-close]")) leave();
  });

  // --- opening and closing -------------------------------------------------

  // The viewer has its own history entry, so Back closes it. The entry says
  // which photo is showing and which page lists it, so coming back from the
  // photo's own page, or reloading, opens it again.
  function remember() {
    try {
      history.replaceState({ imvaultViewer: { id: current().id, list: current().list } }, "");
    } catch (error) { /* A browser may refuse many of these in a row. */ }
  }

  function remembered(state) {
    return state && state.imvaultViewer && typeof state.imvaultViewer.id === "string" ? state.imvaultViewer : null;
  }

  function start(root, list, id, opener, fresh) {
    var index = indexOf(list.items, id);
    if (index < 0 || open) return false;
    list.items.forEach(function (item, i) { item.key = i - index; });
    open = {
      root: root, opener: opener, items: list.items, index: index, first: list.first, total: list.total,
      previous: list.previous, next: list.next, loading: {}, slides: new Map(), tidy: 0, paused: [],
    };
    // A tile removed from the page has drawn a later one onto it, so this
    // page is read again before the next.
    var count = list.items.length;
    if (open.next && root.dataset.viewer === "list" && root.dataset.viewerCount && count < Number(root.dataset.viewerCount)) open.next = list.items[0].list;
    document.querySelectorAll("video").forEach(function (video) {
      if (!video.paused) {
        video.pause();
        open.paused.push(video);
      }
    });
    if (viewport) viewport.content = viewportContent + ", viewport-fit=cover";
    if (fresh) history.pushState({ imvaultViewer: { id: id, list: "" } }, "");
    hideControls(false);
    say("");
    dialog.showModal();
    dialog.focus();
    show(false);
    return true;
  }

  // leave closes the viewer by going back over its history entry. If the
  // browser drops that step, asking again a second later works.
  function leave() {
    if (!open) return;
    var mine = open, way = wayOut(mine.leaving, !!remembered(history.state));
    if (way === "shut") shut();
    if (way !== "back") return;
    mine.leaving = true;
    setTimeout(function () { mine.leaving = false; }, 1000);
    history.back();
  }

  function shut() {
    if (!open) return;
    var mine = open, item = current();
    clearTimeout(mine.tidy);
    clearTimeout(tapTimer);
    mine.slides.forEach(discard);
    open = gesture = lastTap = null;
    pointers.clear();
    track.replaceChildren();
    status.textContent = "";
    lift(0);
    stage.classList.remove("is-gliding");
    if (dialog.open) dialog.close();
    if (viewport) viewport.content = viewportContent;
    mine.paused.forEach(function (video) { video.play().catch(function () {}); });
    comeBack(mine, item);
  }

  // comeBack returns to the photo's tile. When the viewer has moved onto
  // another page of the listing, that page is where the tile is.
  function comeBack(mine, item) {
    var target = mine.opener && mine.root.dataset.viewer === "photo" ? mine.opener : tile(mine.root, item.id);
    if (target) {
      reveal(target);
      // The browser puts its own scroll position back after this.
      requestAnimationFrame(function () { if (!open) reveal(target); });
    } else if (mine.root.dataset.viewer === "list" && item.list) {
      var url = new URL(item.list);
      url.hash = "file-" + item.id;
      window.location.replace(url.href);
    }
  }

  function tile(root, id) {
    return Array.prototype.find.call(root.querySelectorAll("[data-viewer-item]"), function (element) {
      return element.dataset.viewerItem === id;
    });
  }

  function reveal(target) {
    target.scrollIntoView({ block: "nearest" });
    target.focus({ preventScroll: true });
  }

  // From a photo's own page the listing it was reached from is fetched, and
  // the open photo takes its place in it.
  function join(url) {
    var mine = open;
    fetchList(url).then(function (list) {
      var index = indexOf(list.items, current().id);
      if (open !== mine || index < 0) return;
      list.items.forEach(function (item, i) { item.key = i - index; });
      open.slides.get(current().id).item = list.items[index];
      open.items = list.items;
      open.index = index;
      open.first = list.first;
      open.total = list.total;
      open.previous = list.previous;
      open.next = list.next;
      show(false);
    }).catch(function () { /* It stays a viewer of the one photo. */ });
  }

  function openFrom(element, fresh) {
    var root = element.closest("[data-viewer]");
    if (!root) return false;
    var item = element.closest("[data-viewer-item]") || root.querySelector("[data-viewer-item]");
    if (!item) return false;
    var base = window.location.href.split("#")[0];
    if (!start(root, readList(root, base), item.dataset.viewerItem, element, fresh)) return false;
    var source = address(root.dataset.viewerSource, base);
    if (source) join(source.split("#")[0]);
    return true;
  }

  document.addEventListener("click", function (event) {
    if (event.defaultPrevented || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    var element = event.target.closest("[data-viewer-item], [data-viewer-open]");
    if (element && openFrom(element, true)) event.preventDefault();
  });

  // Escape, and Android's Back gesture, reach a dialog as a cancel.
  dialog.addEventListener("cancel", function (event) {
    event.preventDefault();
    leave();
  });
  // A browser may close a dialog without asking.
  dialog.addEventListener("close", leave);

  // restore opens the viewer again on an entry that had it open.
  function restore(state) {
    var root = document.querySelector('[data-viewer="list"], [data-viewer="photo"]');
    var here = root && tile(root, state.id) || tile(document, state.id);
    if (here) {
      openFrom(here, false);
      return;
    }
    var list = address(state.list, window.location.href);
    if (!root || !list) return;
    fetchList(list).then(function (page) {
      if (remembered(history.state)) start(root, page, state.id, root.querySelector("[data-viewer-item]"), false);
    }).catch(function () { /* The page underneath is still there. */ });
  }

  window.addEventListener("popstate", function (event) {
    var state = remembered(event.state);
    if (open && !state) shut();
    else if (!open && state) restore(state);
  });

  document.querySelectorAll("[data-viewer-offer]").forEach(function (button) { button.hidden = false; });
  document.querySelectorAll('[data-viewer="list"]').forEach(function (root) {
    root.dataset.viewerCount = String(root.querySelectorAll("[data-viewer-item]").length);
  });

  var was = remembered(history.state);
  var asked = document.querySelector("[data-viewer-start]");
  if (was) restore(was);
  else if (asked) {
    // The address keeps the listing alone, so a reload after closing does not
    // open the photo again.
    var plain = new URL(window.location.href);
    plain.searchParams.delete("open");
    history.replaceState(null, "", plain.pathname + plain.search);
    var wanted = tile(asked, asked.dataset.viewerStart);
    if (wanted) openFrom(wanted, true);
  } else if (/^#file-/.test(window.location.hash)) {
    var returned = document.getElementById(window.location.hash.slice(1));
    var inside = returned && returned.querySelector("[data-viewer] [data-viewer-item]");
    // The browser drops the focus when it scrolls to the tile, once the page
    // has loaded, so this waits until after that.
    if (inside) window.addEventListener("load", function () {
      requestAnimationFrame(function () {
        if (!open && document.activeElement === document.body) inside.focus({ preventScroll: true });
      });
    });
  }
})();
