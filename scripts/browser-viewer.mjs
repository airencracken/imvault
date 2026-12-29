// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

// The full-screen photo viewer in a real browser, by touch at phone size and
// by keyboard at desktop size, for a member and for a share link's guest. The
// page must be signed in as a member with an empty library.
//
// IMVAULT_BROWSER_SCREENSHOTS=<directory> keeps pictures of it.
const screenshots = process.env.IMVAULT_BROWSER_SCREENSHOTS;

const total = 53;
const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
const phone = {width: 390, height: 844, deviceScaleFactor: 2, mobile: true};
const desktop = {width: 1280, height: 800, deviceScaleFactor: 1, mobile: false};

async function shoot(page, name) {
  if (!screenshots) return;
  const shot = await page.send('Page.captureScreenshot', {format: 'png'});
  await writeFile(join(screenshots, name + '.png'), Buffer.from(shot.data, 'base64'));
}

async function size(page, metrics) {
  await page.send('Emulation.setDeviceMetricsOverride', metrics);
  await page.send('Emulation.setTouchEmulationEnabled', {enabled: metrics.mobile, maxTouchPoints: 5});
}

async function key(page, name, code, modifiers = 0) {
  for (const type of ['keyDown', 'keyUp']) {
    await page.send('Input.dispatchKeyEvent', {type, key: name, code: name, windowsVirtualKeyCode: code, modifiers,
      ...(type === 'keyDown' && name === 'Enter' ? {text: '\r'} : {})});
  }
}

// touch plays the positions of one or more fingers, a frame apart.
async function touch(page, frames, {hold = 0} = {}) {
  for (let i = 0; i < frames.length; i++) {
    const touchPoints = frames[i].map(([x, y], id) => ({x, y, id}));
    await page.send('Input.dispatchTouchEvent', {type: i ? 'touchMove' : 'touchStart', touchPoints});
    await sleep(16);
  }
  await sleep(hold);
  await page.send('Input.dispatchTouchEvent', {type: 'touchEnd', touchPoints: []});
}

function line(from, to, steps = 8) {
  return Array.from({length: steps + 1}, (_, i) => [[from[0] + (to[0] - from[0]) * i / steps, from[1] + (to[1] - from[1]) * i / steps]]);
}

const swipe = (page, from, to, options) => touch(page, line(from, to), options);
const tap = (page, x, y) => touch(page, [[[x, y]]]);

// state is what the viewer shows, or null while it is closed.
const read = `(() => {
  const dialog = document.querySelector('[data-viewer-dialog]');
  if (!dialog || !dialog.open) return null;
  const slide = dialog.querySelector('.viewer-slide:not([inert])');
  const media = slide.querySelector('video, .viewer-photo:not([alt=""]), .viewer-photo');
  const box = media && media.getBoundingClientRect();
  return {
    place: dialog.querySelector('[data-viewer-place]').textContent,
    caption: dialog.querySelector('[data-viewer-caption]').textContent,
    status: dialog.querySelector('[data-viewer-status]').textContent,
    notice: dialog.querySelector('[data-viewer-notice]').textContent,
    bare: dialog.classList.contains('is-bare'),
    zoomed: dialog.classList.contains('is-zoomed'),
    link: dialog.querySelector('[data-viewer-link]').getAttribute('href'),
    linkText: dialog.querySelector('[data-viewer-link]').textContent,
    src: media ? media.currentSrc || media.src : '', tag: media ? media.tagName : '',
    loaded: !!media && (media.complete ? media.naturalWidth > 0 : media.readyState > 0),
    left: box ? Math.round(box.left) : 0, width: box ? Math.round(box.width) : 0,
    slides: dialog.querySelectorAll('.viewer-slide').length,
    waiting: dialog.querySelectorAll('.viewer-slide.is-loading').length,
  };
})()`;

const state = (page) => page.evaluate(`return ${read};`);

async function until(page, condition, label) {
  try {
    await page.waitFor(`((v) => ${condition})(${read})`, 10000, label || condition);
  } catch (error) {
    throw new Error(error.message + '\n' + JSON.stringify(await state(page).catch(() => 'no page')));
  }
}

const at = (n) => `v && v.place === '${n} of ${total}'`;

async function open(page, selector) {
  await page.evaluate(`document.querySelector(${JSON.stringify(selector)}).scrollIntoView({block: 'center'});`);
  const spot = await page.evaluate(`
    const box = document.querySelector(${JSON.stringify(selector)}).getBoundingClientRect();
    return [box.left + box.width / 2, box.top + box.height / 2];
  `);
  // The browser ignores a tap that comes straight after the end of a drag.
  await sleep(400);
  await tap(page, spot[0], spot[1]);
}

const nth = (n) => `[data-viewer="list"] :is(.card, li):nth-of-type(${n}) [data-viewer-item]`;
const closed = `!document.querySelector('[data-viewer-dialog]').open`;
const focused = `document.activeElement?.dataset.viewerItem`;

// clip makes two seconds of video where ffmpeg is installed. It goes through
// a file, because a clip written to a pipe does not record its length.
async function clip() {
  const directory = await mkdtemp(join(tmpdir(), 'imvault-clip-'));
  const path = join(directory, 'clip.webm');
  try {
    execFileSync('ffmpeg', ['-v', 'error', '-f', 'lavfi', '-i', 'testsrc=size=480x270:rate=12:duration=2', '-c:v', 'libvpx', path]);
    return (await readFile(path)).toString('base64');
  } catch (error) {
    if (error.code === 'ENOENT') return '';
    throw error;
  } finally {
    await rm(directory, {recursive: true, force: true});
  }
}

// fill draws a library: small landscapes, with two larger than any preview.
async function fill(page, base) {
  await page.goto(base + '/upload');
  const video = await clip();
  const ids = await page.evaluate(`
    const token = document.querySelector('meta[name="csrf-token"]').content;
    const draw = async (n) => {
      const large = n >= ${total - 6};
      const canvas = document.createElement('canvas');
      canvas.width = large ? 2400 : 600 + n;
      canvas.height = n % 3 === 0 ? canvas.width * 4 / 3 : canvas.width * 2 / 3;
      const c = canvas.getContext('2d'), w = canvas.width, h = canvas.height, hue = n * 37 % 360;
      const sky = c.createLinearGradient(0, 0, 0, h);
      sky.addColorStop(0, 'hsl(' + hue + ' 55% 42%)'); sky.addColorStop(1, 'hsl(' + (hue + 40) + ' 75% 80%)');
      c.fillStyle = sky; c.fillRect(0, 0, w, h);
      c.fillStyle = '#fff3c4'; c.beginPath(); c.arc(w * .72, h * .3, w * .07, 0, 7); c.fill();
      for (let ridge = 0; ridge < 4; ridge++) {
        c.fillStyle = 'hsl(' + (hue + 150) + ' 30% ' + (46 - ridge * 11) + '%)';
        c.beginPath(); c.moveTo(0, h);
        for (let x = 0; x <= w; x += w / 60) c.lineTo(x, h * (.5 + ridge * .12) + Math.sin(x / w * (5 + ridge * 3) + n + ridge) * h * .06);
        c.lineTo(w, h); c.fill();
      }
      return new Promise((done) => canvas.toBlob(done, 'image/jpeg', .9));
    };
    const ids = [];
    const send = async (files) => {
      const form = new FormData();
      form.append('csrf_token', token);
      form.append('visibility', 'private');
      for (const [blob, name] of files) form.append('files', blob, name);
      const response = await fetch('/upload', {method: 'POST', body: form, headers: {'HX-Request': 'true'}});
      const html = await response.text();
      const found = [...html.matchAll(/id="file-([A-Za-z0-9]+)"/g)].map((m) => m[1]);
      if (found.length !== files.length) throw new Error('uploaded ' + found.length + ' of ' + files.length + ': ' + html.slice(0, 300));
      ids.push(...found);
    };
    const video = ${JSON.stringify(video)};
    const pictures = ${total} - (video ? 1 : 0);
    if (video) await send([[new Blob([Uint8Array.from(atob(video), (c) => c.charCodeAt(0))], {type: 'video/webm'}), 'Waves.webm']]);
    for (let n = 0; n < pictures; n += 9) {
      const files = [];
      for (let i = n; i < Math.min(pictures, n + 9); i++) files.push([await draw(i), 'Lake walk ' + (i + 1) + '.jpg']);
      await send(files);
    }
    const form = new URLSearchParams({csrf_token: token, title: 'Lake week', visibility: 'private', access: 'owner'});
    await fetch('/albums', {method: 'POST', body: form});
    const add = new URLSearchParams({csrf_token: token});
    for (const id of ids) add.append('files', id);
    const added = await fetch('/a/lake-week/files', {method: 'POST', body: add});
    if (!added.ok) throw new Error('album ' + added.status);
    return ids;
  `);
  assert.equal(ids.length, total);
  return {video: video ? ids[0] : ''};
}

async function checkTouch(page, base) {
  await size(page, phone);
  await page.goto(base + '/gallery');
  // Uploads within a second have no fixed order, so the large photo that the
  // zoom checks need is looked for.
  const n = await page.evaluate(`
    return [...document.querySelectorAll('.card [data-viewer-item]')].findIndex((tile, i) => i > 1 && tile.dataset.viewerWidth === '2400') + 1;
  `);
  await open(page, nth(n));
  await until(page, at(n), 'the photo that was tapped');
  await until(page, `v.loaded && v.waiting === 0 && v.slides === 3`, 'the photo and both neighbors to load');
  const first = await state(page);
  assert.ok(first.src.includes('/preview?v='), 'It should show the resized preview, not ' + first.src);
  assert.equal(first.width, 390, 'The photo should reach both edges');
  assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true);
  assert.ok(first.status.startsWith(`Photo ${n} of ${total}`), 'A screen reader should hear the position: ' + first.status);
  await sleep(250);
  await shoot(page, 'viewer-phone-member');

  await swipe(page, [320, 400], [60, 410]);
  await until(page, at(n + 1), 'a swipe to the next photo');
  await swipe(page, [60, 400], [320, 390]);
  await until(page, at(n), 'a swipe back');
  await swipe(page, [220, 400], [160, 400], {hold: 200});
  await sleep(350);
  const kept = await state(page);
  assert.ok(kept.place.startsWith(`${n} of`) && kept.left === 0, 'A short drag should spring back');

  await tap(page, 195, 300);
  await until(page, 'v.bare', 'a tap to hide the controls');
  await sleep(250);
  assert.equal(await page.evaluate(`return getComputedStyle(document.querySelector('.viewer-caption')).visibility;`), 'hidden');
  await shoot(page, 'viewer-phone-controls-hidden');
  await swipe(page, [320, 400], [60, 400]);
  await until(page, at(n + 1) + ' && v.bare', 'controls to stay hidden from photo to photo');
  await swipe(page, [60, 400], [320, 400]);
  await until(page, at(n));
  await tap(page, 195, 300);
  await until(page, '!v.bare', 'a tap to bring the controls back');

  // Double tap zooms in on the spot; more detail comes from the original.
  await sleep(350);
  await tap(page, 120, 380);
  await tap(page, 120, 380);
  await until(page, `v.zoomed && !v.bare`, 'a double tap to zoom');
  await until(page, `v.src.endsWith('/raw') && v.loaded`, 'the original for a zoomed photo');
  await sleep(350);
  await shoot(page, 'viewer-phone-zoomed');
  const zoomed = await state(page);
  assert.ok(zoomed.width >= 390 * 2.4 && zoomed.left <= 0 && zoomed.left + zoomed.width >= 390);
  await swipe(page, [200, 400], [150, 420]);
  await sleep(100);
  const panned = await state(page);
  assert.ok(panned.place.startsWith(`${n} of`) && panned.left < zoomed.left, 'A drag on a zoomed photo should move it');
  await sleep(350);
  await tap(page, 200, 400);
  await tap(page, 200, 400);
  await until(page, '!v.zoomed', 'a double tap to zoom out');
  await sleep(350);

  // A pinch, and pinching past the smallest size.
  const pinch = (from, to) => touch(page, Array.from({length: 9}, (_, i) => {
    const apart = from + (to - from) * i / 8;
    return [[195 - apart, 400], [195 + apart, 400]];
  }));
  await pinch(40, 120);
  await until(page, 'v.zoomed', 'a pinch to zoom');
  await sleep(350);
  await pinch(150, 30);
  await until(page, '!v.zoomed && v.width === 390 && v.left === 0', 'a pinch to zoom back out');
  assert.ok((await state(page)).place.startsWith(`${n} of`) && !(await state(page)).bare, 'A pinch is neither a swipe nor a tap');

  // A short drag down springs back; a longer one closes, on the same tile.
  await swipe(page, [195, 300], [195, 380], {hold: 200});
  await sleep(350);
  assert.ok(await state(page), 'A short drag down should not close');
  await swipe(page, [320, 400], [60, 400]);
  await until(page, at(n + 1));
  await swipe(page, [195, 300], [200, 620]);
  await page.waitFor(closed, 5000, 'a swipe down to close');
  await checkTile(page, n + 1);

  // Back closes it too.
  await open(page, nth(n + 6));
  await until(page, at(n + 6));
  await page.evaluate(`history.back();`);
  await page.waitFor(closed, 5000, 'Back to close');
  await checkTile(page, n + 6);
  assert.equal(await page.evaluate(`return location.pathname + location.search;`), '/gallery');
}

async function checkTile(page, n) {
  await sleep(100);
  const back = await page.evaluate(`
    const tile = document.querySelector(${JSON.stringify(nth(n))}), box = tile.getBoundingClientRect();
    return {focus: document.activeElement === tile, top: box.top, bottom: box.bottom, height: innerHeight, state: history.state};
  `);
  assert.ok(back.focus, `Closing should put the focus on tile ${n}`);
  assert.ok(back.top >= 0 && back.bottom <= back.height, `Tile ${n} should be in view`);
}

// The end of a page of the grid is not the end of the viewer.
async function checkPages(page, base) {
  await size(page, phone);
  await page.goto(base + '/gallery');
  await page.evaluate(`document.querySelector(${JSON.stringify(nth(48))}).click();`);
  await until(page, at(48));
  await swipe(page, [320, 400], [60, 400]);
  await until(page, at(49), 'the first photo of the next page');
  const there = await page.evaluate(`return history.state.imvaultViewer;`);
  assert.ok(there.list.endsWith('/gallery?page=2'));
  await page.evaluate(`document.querySelector('[data-viewer-close]').click();`);
  await page.waitFor(`location.search === '?page=2' && location.hash === '#file-${there.id}' && ${focused} === '${there.id}'`, 10000,
    'closing on another page to lead to the tile there');

  await page.evaluate(`document.querySelector(${JSON.stringify(nth(1))}).click();`);
  await until(page, at(49));
  await swipe(page, [60, 400], [320, 400]);
  await until(page, at(48), 'the last photo of the page before');
  await page.evaluate(`history.back();`);
  await page.waitFor(`document.querySelector('[data-viewer-dialog]') && ${closed} && location.pathname === '/gallery'`);

  // The last photo has nothing after it.
  await page.goto(base + '/gallery?page=2');
  await page.evaluate(`document.querySelector(${JSON.stringify(nth(total - 48))}).click();`);
  await until(page, at(total));
  assert.equal(await page.evaluate(`return document.querySelector('.viewer-next').getAttribute('aria-disabled');`), 'true');
  await swipe(page, [320, 400], [60, 400]);
  await sleep(350);
  const end = await state(page);
  assert.ok(end.place === `${total} of ${total}` && end.left === 0 && !end.notice, 'The last photo should spring back');
}

async function checkKeyboard(page, base) {
  await size(page, desktop);
  await page.goto(base + '/a/lake-week');
  await page.evaluate(`document.querySelector(${JSON.stringify(nth(3))}).focus();`);
  await key(page, 'Enter', 13);
  await until(page, at(3) + ' && v.loaded', 'Enter to open');
  await sleep(250);
  await shoot(page, 'viewer-desktop');
  const labels = await page.evaluate(`
    const dialog = document.querySelector('[data-viewer-dialog]');
    return {
      modal: dialog.matches(':modal'), name: dialog.getAttribute('aria-label'), focus: document.activeElement === dialog,
      buttons: [...dialog.querySelectorAll('button')].every((b) => (b.getAttribute('aria-label') || b.textContent).trim()),
      hidden: [...dialog.querySelectorAll('.viewer-slide')].filter((s) => !s.inert).length,
    };
  `);
  assert.deepEqual(labels, {modal: true, name: 'Photo viewer', focus: true, buttons: true, hidden: 1});
  for (let i = 0; i < 12; i++) {
    await key(page, 'Tab', 9);
    assert.ok(await page.evaluate(`
      const active = document.activeElement;
      return active === document.body || !!active.closest('[data-viewer-dialog]');
    `), 'Tab should not reach the page underneath');
  }
  await key(page, 'ArrowRight', 39);
  await until(page, at(4));
  await key(page, 'ArrowLeft', 37);
  await key(page, 'ArrowLeft', 37);
  await until(page, at(2));
  await key(page, 'PageDown', 34);
  await until(page, at(3));
  await page.evaluate(`document.querySelector('.viewer-next').click();`);
  await until(page, at(4));
  await page.evaluate(`document.querySelector('[data-viewer-zoom]').click();`);
  await until(page, 'v.zoomed');
  assert.equal(await page.evaluate(`return document.querySelector('[data-viewer-zoom]').getAttribute('aria-label');`), 'Zoom out');
  await key(page, '0', 48);
  await until(page, '!v.zoomed');
  await key(page, 'h', 72);
  await until(page, 'v.bare');
  await key(page, 'Tab', 9);
  await until(page, '!v.bare', 'Tab to bring the controls back');
  await key(page, 'Escape', 27);
  await page.waitFor(closed, 5000, 'Escape to close');
  await checkTile(page, 4);

  // A click with a modifier is still the browser's own.
  assert.equal(await page.evaluate(`
    const tile = document.querySelector(${JSON.stringify(nth(3))});
    const click = new MouseEvent('click', {bubbles: true, cancelable: true, ctrlKey: true});
    let taken;
    window.addEventListener('click', (e) => { taken = e.defaultPrevented; e.preventDefault(); }, {once: true});
    tile.dispatchEvent(click);
    return taken;
  `), false);
}

// From a photo's own page the viewer finds the listing it came from, and Back
// from the photo page finds the viewer again.
async function checkPhotoPage(page, base) {
  await size(page, desktop);
  await page.goto(base + '/a/lake-week');
  const href = await page.evaluate(`return document.querySelector(${JSON.stringify(nth(7))}).href;`);
  await page.goto(href);
  await page.evaluate(`document.querySelector('[data-viewer-offer]').click();`);
  await until(page, at(7), 'the photo to find its place in the album');
  await key(page, 'ArrowRight', 39);
  await until(page, at(8));
  const next = await state(page);
  assert.equal(next.linkText, 'Photo page');
  await page.evaluate(`setTimeout(() => document.querySelector('[data-viewer-link]').click(), 0);`);
  await page.waitFor(`location.href === ${JSON.stringify(next.link)}`, 10000, 'the photo page');
  await page.evaluate(`setTimeout(() => history.back(), 0);`);
  await page.waitFor(`location.href === ${JSON.stringify(href)}`);
  await until(page, at(8), 'the viewer to open again after Back');
  await key(page, 'Escape', 27);
  await page.waitFor(closed);
  assert.ok(await page.evaluate(`return location.href === ${JSON.stringify(href)} && !!document.activeElement.closest('.preview');`));

  // Opened on its own, it is a viewer of one photo.
  await page.goto(href.split('?')[0]);
  await page.evaluate(`document.querySelector('[data-viewer-open]').click();`);
  await until(page, `v && v.place === '' && v.slides === 1`);
  assert.ok(await page.evaluate(`return document.querySelector('.viewer-next').hidden;`));
}

async function checkClip(page, base, id) {
  await size(page, phone);
  await page.goto(base + '/gallery?q=Waves');
  await page.evaluate(`document.querySelector('[data-viewer-item="${id}"]').click();`);
  await until(page, `v && v.place === '1 of 1' || v && v.place === ''`);
  await sleep(200);
  await tap(page, 195, 422);
  await until(page, `v.tag === 'VIDEO' && v.loaded`, 'the clip to load');
  await page.waitFor(`document.querySelector('.viewer-video').currentTime > 0`, 10000, 'the clip to play');
  await page.evaluate(`history.back();`);
  await page.waitFor(closed);
}

// One press can ask to close twice, as a cancel and as a close, and a held
// Escape asks more often. The viewer goes back once and stays on the page.
async function checkClosesOnce(page, base) {
  await size(page, desktop);
  await page.goto(base + '/upload');
  await page.goto(base + '/gallery');
  for (const ask of [
    `const d = document.querySelector('[data-viewer-dialog]'); d.dispatchEvent(new Event('cancel', {cancelable: true})); d.dispatchEvent(new Event('close'));`,
    `const b = document.querySelector('[data-viewer-close]'); b.click(); b.click(); b.click();`,
  ]) {
    await page.evaluate(`document.querySelector(${JSON.stringify(nth(2))}).click();`);
    await until(page, at(2));
    await page.evaluate(ask);
    await page.waitFor(closed);
    await sleep(500);
    assert.equal(await page.evaluate(`return location.pathname;`), '/gallery', 'Closing the viewer should stay on the page');
  }
}

async function checkMotion(page, base) {
  await size(page, phone);
  const glides = async () => {
    await page.goto(base + '/gallery');
    await page.evaluate(`document.querySelector(${JSON.stringify(nth(2))}).click();`);
    await until(page, at(2));
    const gliding = await page.evaluate(`
      document.querySelector('.viewer-next').click();
      const track = document.querySelector('[data-viewer-track]');
      return track.classList.contains('is-gliding') && getComputedStyle(track).transitionDuration !== '0s';
    `);
    await key(page, 'Escape', 27);
    await page.waitFor(closed);
    return gliding;
  };
  await page.send('Emulation.setEmulatedMedia', {features: [{name: 'prefers-reduced-motion', value: 'no-preference'}]});
  assert.equal(await glides(), true);
  await page.send('Emulation.setEmulatedMedia', {features: [{name: 'prefers-reduced-motion', value: 'reduce'}]});
  assert.equal(await glides(), false, 'Reduced motion should change photos at once');
  await page.send('Emulation.setEmulatedMedia', {features: []});
}

// Nothing is lost when the next page can't be read.
async function checkFailure(page, base) {
  await size(page, desktop);
  await page.send('Network.enable');
  await page.goto(base + '/gallery');
  await page.send('Network.setBlockedURLs', {urls: ['*gallery?page=2*']});
  try {
    await page.evaluate(`document.querySelector(${JSON.stringify(nth(48))}).click();`);
    await until(page, at(48));
    await key(page, 'ArrowRight', 39);
    await until(page, `v.notice.includes("couldn't be loaded") && v.place === '48 of ${total}'`, 'a message about the next page');
  } finally {
    await page.send('Network.setBlockedURLs', {urls: []});
  }
  await key(page, 'ArrowRight', 39);
  await until(page, at(49) + ` && !v.notice`, 'a second try');
}

async function checkGuest(page, base, link) {
  await size(page, phone);
  const requests = [];
  const seen = ({request}) => requests.push(request.url);
  page.on('Network.requestWillBeSent', seen);
  try {
    await page.goto(link);
    assert.equal(await page.evaluate(`return document.querySelectorAll('script').length;`), 0, 'The album page should still run no script');
    await open(page, '.shared-grid li:nth-child(4) a');
    await until(page, at(4) + ' && v.loaded', 'the guest viewer');
    const first = await state(page);
    assert.equal(first.linkText, 'Download');
    assert.equal(first.caption, 'Photo 4');
    await until(page, 'v.waiting === 0');
    await sleep(200);
    await shoot(page, 'viewer-phone-guest');
    await swipe(page, [320, 400], [60, 400]);
    await until(page, at(5));
    await swipe(page, [195, 300], [200, 620]);
    await page.waitFor(closed);
    await checkTile(page, 5);
    assert.ok(await page.evaluate(`return location.pathname.endsWith('/view') && !location.search;`));

    await page.evaluate(`document.querySelector(${JSON.stringify(nth(48))}).click();`);
    await until(page, at(48));
    await swipe(page, [320, 400], [60, 400]);
    await until(page, at(49), 'the guest to reach the next page');
    await page.evaluate(`history.back();`);
    await page.waitFor(`location.search === '?page=2' && location.pathname.endsWith('/view') && !!${focused}`, 10000, 'the guest to return to the next page');
    assert.deepEqual(await page.evaluate(`return window.__cspViolations;`), [], 'The guest viewer broke its policy');
    const own = new URL(link).pathname;
    const strays = requests.map((url) => new URL(url)).filter((url) => /^https?:$/.test(url.protocol) &&
      !(url.origin === base && (url.pathname.startsWith(own) || url.pathname.startsWith('/static/') || url.pathname.startsWith('/branding/'))));
    assert.deepEqual(strays.map(String), [], 'A guest should ask for nothing outside the link');
  } finally {
    page.off('Network.requestWillBeSent', seen);
  }

  await page.send('Emulation.setScriptExecutionDisabled', {value: true});
  try {
    await page.goto(link);
    const href = await page.evaluate(`return document.querySelector('.shared-grid a').href;`);
    await page.goto(href);
    assert.ok(await page.evaluate(`
      const image = document.querySelector('.shared-open img');
      return !!image && image.naturalWidth > 0 && getComputedStyle(document.querySelector('.viewer')).display === 'none';
    `), 'Without JavaScript a tile should still show its photo');
  } finally {
    await page.send('Emulation.setScriptExecutionDisabled', {value: false});
  }
}

export async function checkViewer(page, base) {
  const {identifier} = await page.send('Page.addScriptToEvaluateOnNewDocument', {source: `
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__cspViolations.push(e.violatedDirective + ' ' + e.blockedURI));
  `});
  try {
    const {video} = await fill(page, base);
    await checkTouch(page, base);
    await checkPages(page, base);
    await checkKeyboard(page, base);
    await checkPhotoPage(page, base);
    if (video) await checkClip(page, base, video);
    await checkClosesOnce(page, base);
    await checkMotion(page, base);
    await checkFailure(page, base);

    await page.goto(base + '/a/lake-week');
    assert.deepEqual(await page.evaluate(`return window.__cspViolations;`), []);
    await page.evaluate(`
      const form = document.querySelector('#share-links form.album-link-form');
      form.closest('details').open = true;
      form.requestSubmit();
    `);
    await page.waitFor(`document.querySelector('#comfy-share-copy-url')?.value`, 10000, 'the share link');
    const link = await page.evaluate(`return document.querySelector('#comfy-share-copy-url').value;`);
    const {cookies} = await page.send('Network.getAllCookies');
    await page.send('Network.clearBrowserCookies');
    try {
      await checkGuest(page, base, link + '/');
    } finally {
      await page.send('Network.clearBrowserCookies');
      await page.send('Network.setCookies', {cookies});
    }
  } finally {
    await page.send('Page.removeScriptToEvaluateOnNewDocument', {identifier});
    await page.send('Emulation.setTouchEmulationEnabled', {enabled: false});
    await page.send('Emulation.clearDeviceMetricsOverride');
    await page.send('Emulation.setEmulatedMedia', {features: []});
  }
  await page.goto(base + '/gallery');
}
