// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict';
import { writeFile } from 'node:fs/promises';
import { join } from 'node:path';

// IMVAULT_BROWSER_SCREENSHOTS=<directory> keeps a picture of each width and
// theme, for looking at the design rather than only measuring it.
const screenshots = process.env.IMVAULT_BROWSER_SCREENSHOTS;

const widths = [320, 390, 768, 1280];

async function key(page, keyName, code, keyCode, text) {
  for (const type of ['keyDown', 'keyUp']) {
    await page.send('Input.dispatchKeyEvent', {type, key: keyName, code, windowsVirtualKeyCode: keyCode, ...(type === 'keyDown' && text ? {text} : {})});
  }
}

async function media(page, features) {
  await page.send('Emulation.setEmulatedMedia', {features});
}

// The slideshow fits and keeps its controls on screen at every width, in both
// themes.
async function checkSlideshowLayout(page, base, path) {
  try {
    for (const theme of ['light', 'dark']) {
      await media(page, [{name: 'prefers-color-scheme', value: theme}, {name: 'prefers-reduced-motion', value: 'no-preference'}]);
      for (const width of widths) {
        await page.send('Emulation.setDeviceMetricsOverride', {width, height: 700, deviceScaleFactor: 1, mobile: width < 600});
        await page.goto(base + path + '?n=1');
        await page.waitFor(`document.querySelector('[data-slide-media]')?.complete`);
        const layout = await page.evaluate(`
          const bar = document.querySelector('.slideshow-bar').getBoundingClientRect();
          const media = document.querySelector('[data-slide-media]').getBoundingClientRect();
          const stage = document.querySelector('.slideshow-stage').getBoundingClientRect();
          const controls = [...document.querySelectorAll('.slideshow-bar a, .slideshow-bar select, .slideshow-bar button:not([hidden])')]
            .map((c) => c.getBoundingClientRect());
          return {
            overflow: document.documentElement.scrollWidth > innerWidth,
            barOnScreen: bar.bottom <= innerHeight + 1 && bar.top >= 0,
            mediaInStage: media.width > 0 && media.left >= stage.left - 1 && media.right <= stage.right + 1 &&
              media.top >= stage.top - 1 && media.bottom <= stage.bottom + 1,
            controlsOnScreen: controls.every((c) => c.width > 0 && c.left >= 0 && c.right <= innerWidth + 1 && c.bottom <= innerHeight + 1),
            background: getComputedStyle(document.querySelector('.slideshow')).backgroundColor,
          };
        `);
        if (screenshots) {
          const shot = await page.send('Page.captureScreenshot', {format: 'png'});
          await writeFile(join(screenshots, `slideshow-${theme}-${width}.png`), Buffer.from(shot.data, 'base64'));
        }
        assert.equal(layout.overflow, false, `The slideshow overflows at ${width}px in the ${theme} theme`);
        assert.ok(layout.barOnScreen && layout.controlsOnScreen, `The slideshow controls leave the screen at ${width}px in the ${theme} theme`);
        assert.ok(layout.mediaInStage, `The slide spills out of the stage at ${width}px in the ${theme} theme`);
        assert.notEqual(layout.background, 'rgba(0, 0, 0, 0)', 'The slideshow should cover the page');
      }
    }
  } finally {
    await page.send('Emulation.clearDeviceMetricsOverride');
    await media(page, []);
  }
}

export async function checkAlbumSlideshow(page, base, slug) {
  const album = '/a/' + slug;
  const path = album + '/slideshow';
  // Anything the Content Security Policy blocks is recorded where the checks
  // can read it, on every page from here on.
  const {identifier} = await page.send('Page.addScriptToEvaluateOnNewDocument', {source: `
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__cspViolations.push(e.violatedDirective + ' ' + e.blockedURI));
  `});
  try {
    await checkSlideshowPages(page, base, album, path);
  } finally {
    await page.send('Page.removeScriptToEvaluateOnNewDocument', {identifier});
  }
}

async function cspViolations(page) {
  return page.evaluate(`return window.__cspViolations || [];`);
}

async function checkSlideshowPages(page, base, album, path) {
  await page.goto(base + album);
  assert.ok(await page.evaluate(`return !!document.querySelector('.album-folkweave form[action="${album}/folkweave"] select[name="lifetime"]');`),
    'The owner should be offered Share to Folkweave when the suite has a Folkweave');
  assert.ok(await page.evaluate(`
    return !!document.querySelector('a[href="${path}?play=1"]') && !!document.querySelector('a[href="${album}/download"]');
  `), 'The album page should offer the slideshow and the zip download');
  assert.ok(await page.evaluate(`
    const box = document.querySelector('#share-links input[name="allow_download"]');
    return !!box && !box.checked;
  `), 'The links panel should offer the download option, unticked');

  await media(page, [{name: 'prefers-reduced-motion', value: 'no-preference'}]);
  await page.goto(base + path + '?play=1&every=20');
  await page.waitFor(`document.querySelector('[data-slide-media]')?.complete`);
  const playing = await page.evaluate(`
    const root = document.querySelector('[data-slideshow]');
    root.__kept = true;
    const fullscreen = document.querySelector('[data-slide-fullscreen]');
    return {
      playing: root.dataset.playing,
      counting: root.classList.contains('is-counting'),
      fullscreenShown: (getComputedStyle(fullscreen).display !== 'none') === !!document.fullscreenEnabled,
      applyHidden: getComputedStyle(document.querySelector('[data-slide-apply]')).display === 'none',
      total: Number(document.querySelector('.slideshow-place').textContent.match(/of (\\d+)/)[1]),
    };
  `);
  assert.equal(playing.playing, 'true');
  assert.ok(playing.counting, 'A playing slideshow should count down');
  assert.ok(playing.fullscreenShown, 'Full screen should be offered exactly when the browser allows it');
  assert.ok(playing.applyHidden, 'The interval applies on change with JavaScript, without a Set button');

  // Space pauses in place: same element (so full screen would survive), and
  // the address follows.
  await key(page, ' ', 'Space', 32, ' ');
  await page.waitFor(`document.querySelector('[data-slideshow]').dataset.playing === 'false'`);
  assert.ok(await page.evaluate(`
    return document.querySelector('[data-slideshow]').__kept === true && !location.search.includes('play=') &&
      !!document.querySelector('[data-slide-control="toggle"]') &&
      document.querySelector('[data-slide-control="toggle"]').textContent.trim() === 'Play' &&
      !document.querySelector('[data-slideshow]').classList.contains('is-counting');
  `), 'Space should pause the slideshow in place');

  // The arrow keys step, wrapping round, without leaving the page.
  await key(page, 'ArrowRight', 'ArrowRight', 39);
  const expected = playing.total > 1 ? 2 : 1;
  await page.waitFor(`new URLSearchParams(location.search).get('n') === '${expected}'`);
  assert.ok(await page.evaluate(`return document.querySelector('[data-slideshow]').__kept === true;`), 'Stepping should not reload the page');
  await key(page, 'ArrowLeft', 'ArrowLeft', 37);
  await page.waitFor(`new URLSearchParams(location.search).get('n') === '1'`);

  // Changing the interval applies at once.
  await page.evaluate(`
    const select = document.querySelector('#slideshow-every');
    select.value = '3';
    select.dispatchEvent(new Event('change', {bubbles: true}));
  `);
  await page.waitFor(`document.querySelector('[data-slideshow]').dataset.interval === '3' && location.search.includes('every=3')`);

  assert.deepEqual(await cspViolations(page), [], 'The slideshow broke the CSP');

  // With reduced motion it opens paused, with no countdown line.
  await media(page, [{name: 'prefers-reduced-motion', value: 'reduce'}]);
  try {
    await page.goto(base + path + '?play=1&every=3');
    await page.waitFor(`document.querySelector('[data-slideshow]').dataset.playing === 'false'`);
    assert.ok(await page.evaluate(`
      return getComputedStyle(document.querySelector('.slideshow-progress')).display === 'none' && !location.search.includes('play=');
    `), 'Reduced motion should open the slideshow paused, without the countdown');
  } finally {
    await media(page, []);
  }

  await checkSlideshowLayout(page, base, path);

  // Without JavaScript the controls are links, and a playing slideshow of more
  // than one file moves on by itself.
  await page.send('Emulation.setScriptExecutionDisabled', {value: true});
  try {
    await page.goto(base + path + '?play=1&every=3');
    const plain = await page.evaluate(`
      const links = [...document.querySelectorAll('[data-slide-control]')].map((a) => a.getAttribute('href'));
      return {
        links: links.every((href) => href && href.startsWith('${path}') || href === '${album}'),
        count: links.length,
        refresh: !!document.querySelector('meta[http-equiv="refresh"]'),
        apply: getComputedStyle(document.querySelector('[data-slide-apply]')).display !== 'none',
        fullscreenHidden: getComputedStyle(document.querySelector('[data-slide-fullscreen]')).display === 'none',
        image: !!document.querySelector('[data-slide-media]'),
      };
    `);
    assert.ok(plain.links && plain.count === 4 && plain.image && plain.apply && plain.fullscreenHidden, 'The slideshow should work as plain links without JavaScript');
    assert.equal(plain.refresh, playing.total > 1, 'A playing slideshow should move on without JavaScript when there is more than one file');
  } finally {
    await page.send('Emulation.setScriptExecutionDisabled', {value: false});
  }

  await page.goto(base + path + '?n=1');
  assert.deepEqual(await cspViolations(page), [], 'The slideshow broke the CSP');
  await page.goto(base + album);
}
