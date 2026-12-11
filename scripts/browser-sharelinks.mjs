// SPDX-License-Identifier: AGPL-3.0-or-later

import assert from 'node:assert/strict';

// Album share links in a real browser: the owner makes one and copies it, a
// visitor without an account opens it and plays its slideshow, the owner
// revokes it, and the administrator turns links off for the instance and on
// again, and the member stops all their links from Your share links. The
// page must be signed in as an administrator who manages the
// album, with at least one photo in it.

const unavailable = 'This link has expired or is no longer available';

// makeLink fills in the album's share link form and returns the address the
// copy panel shows.
async function makeLink(page, base, album, label, lifetime) {
  await page.goto(base + album);
  await page.evaluate(`
    document.querySelector('#share-links').open = true;
    const form = document.querySelector('#share-links form.album-link-form');
    form.querySelector('input[name="label"]').value = ${JSON.stringify(label)};
    form.querySelector('select[name="lifetime"]').value = ${JSON.stringify(lifetime)};
    form.querySelector('button[type="submit"]').click();
  `);
  await page.waitFor(`document.querySelector('#comfy-share-copy-url')?.value`, 10000, 'the copy panel');
  return page.evaluate(`return document.querySelector('#comfy-share-copy-url').value;`);
}

// asVisitor runs fn with the browser's cookies put aside, so every request is
// a visitor's without an account, and puts them back afterwards.
async function asVisitor(page, fn) {
  const {cookies} = await page.send('Network.getAllCookies');
  await page.send('Network.clearBrowserCookies');
  try {
    return await fn();
  } finally {
    await page.send('Network.clearBrowserCookies');
    if (cookies.length) await page.send('Network.setCookies', {cookies});
  }
}

// status fetches a link without credentials, as a visitor would.
async function visitorStatus(page, link) {
  return page.evaluate(`
    const response = await fetch(${JSON.stringify(link)}, {credentials: 'omit'});
    return {status: response.status, unavailable: (await response.text()).includes(${JSON.stringify(unavailable)})};
  `);
}

export async function checkShareLinks(page, base, slug) {
  const album = '/a/' + slug;
  const {identifier} = await page.send('Page.addScriptToEvaluateOnNewDocument', {source: `
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__cspViolations.push(e.violatedDirective + ' ' + e.blockedURI));
  `});
  try {
    await checkCreateCopyVisitRevoke(page, base, album);
    await checkOwnerSwitch(page, base, album);
    await checkMemberPage(page, base, album);
  } finally {
    await page.send('Page.removeScriptToEvaluateOnNewDocument', {identifier});
  }
}

async function checkCreateCopyVisitRevoke(page, base, album) {
  const link = await makeLink(page, base, album, 'for the browser check', '30');
  assert.match(link, new RegExp('^' + base.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '/s/shr_[a-z0-9]{12}_[a-z0-9]{32}$'),
    'The copy panel should show an absolute share link');
  const listed = await page.evaluate(`
    const row = [...document.querySelectorAll('#share-links .album-link')].find((li) => li.textContent.includes('for the browser check'));
    return row ? {status: row.dataset.status, text: row.textContent.replace(/\\s+/g, ' ')} : null;
  `);
  assert.ok(listed && listed.status === 'working' && listed.text.includes('view only'), 'The new link should be listed as working and view only');

  // Copy: suite.js adds the button to the read-only field.
  await page.waitFor(`document.querySelector('.comfy-share-copy .comfy-copy')`, 5000, 'the copy button');
  const copied = await page.evaluate(`
    const values = [];
    Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: async (value) => values.push(value)}});
    document.querySelector('.comfy-share-copy .comfy-copy').click();
    await new Promise((done) => setTimeout(done, 50));
    delete navigator.clipboard;
    return {values, status: document.querySelector('.comfy-share-copy .comfy-copy-status').textContent};
  `);
  assert.deepEqual(copied.values, [link], 'Copy link should copy exactly the link');
  assert.equal(copied.status, 'Link copied.');

  // A visitor without an account opens it.
  await asVisitor(page, async () => {
    await page.goto(link);
    const guest = await page.evaluate(`
      const images = [...document.querySelectorAll('.shared-grid img')];
      return {
        path: location.pathname,
        scripts: document.querySelectorAll('script').length,
        nav: !!document.querySelector('.nav, form[action="/logout"], meta[name="csrf-token"]'),
        images: images.length,
        loaded: images.every((img) => img.complete && img.naturalWidth > 0),
        expiry: document.body.textContent.includes('This link works until'),
        violations: window.__cspViolations,
      };
    `);
    assert.ok(guest.path.endsWith('/'), 'The link should open the album page at its address with a trailing slash');
    assert.equal(guest.scripts, 0, 'The guest album page should run no script');
    assert.equal(guest.nav, false, 'The guest album page should carry no member chrome');
    assert.ok(guest.images > 0 && guest.loaded, 'The guest should see the album\'s thumbnails');
    assert.ok(guest.expiry, 'The guest should be told when the link stops working');
    assert.deepEqual(guest.violations, [], 'The guest album page broke its policy');

    // The slideshow works through the link, script and all.
    await page.evaluate(`setTimeout(() => document.querySelector('a[href^="slideshow"]').click(), 0);`);
    await page.waitFor(`location.pathname.endsWith('/slideshow') && document.querySelector('[data-slide-media]')?.complete`, 10000, 'the guest slideshow');
    const show = await page.evaluate(`
      const media = document.querySelector('[data-slide-media]');
      return {playing: document.querySelector('[data-slideshow]').dataset.playing, width: media.naturalWidth || media.videoWidth || 0,
        violations: window.__cspViolations};
    `);
    assert.equal(show.playing, 'true', 'Play slideshow should open the slideshow playing');
    assert.ok(show.width > 0, 'The guest slideshow should show the slide');
    assert.deepEqual(show.violations, [], 'The guest slideshow broke its policy');
  });

  // The owner revokes it through the confirmation dialog.
  await page.goto(base + album);
  await page.evaluate(`
    document.querySelector('#share-links').open = true;
    const row = [...document.querySelectorAll('#share-links .album-link')].find((li) => li.textContent.includes('for the browser check'));
    row.querySelector('form[action$="/revoke"] button').click();
  `);
  await page.waitFor(`document.querySelector('dialog.modal')?.open`, 5000, 'the revoke confirmation');
  assert.ok(await page.evaluate(`return document.querySelector('dialog.modal').textContent.includes('Revoke this link?');`));
  await page.evaluate(`document.querySelector('dialog.modal .danger').click();`);
  await page.waitFor(`[...document.querySelectorAll('#share-links .album-link')].some((li) =>
    li.textContent.includes('for the browser check') && li.dataset.status === 'revoked')`, 10000, 'the revoked link');
  const after = await visitorStatus(page, link);
  assert.ok(after.status === 404 && after.unavailable, 'A revoked link should show the neutral page');
}

async function checkOwnerSwitch(page, base, album) {
  const link = await makeLink(page, base, album, 'switch check', '7');
  await page.goto(base + '/admin/share-links');
  const listed = await page.evaluate(`
    const rows = [...document.querySelectorAll('.comfy-share-link')];
    return {
      rows: rows.length,
      working: rows.some((r) => r.dataset.status === 'working' && r.textContent.includes('switch check')),
      checked: document.querySelector('.comfy-share-switch input[name="enabled"]').checked,
    };
  `);
  assert.ok(listed.rows >= 2 && listed.working && listed.checked, 'The owner should see every link and the switch on');

  // Off: the link stops, and the album says so.
  await page.evaluate(`
    document.querySelector('.comfy-share-switch input[name="enabled"]').checked = false;
    setTimeout(() => document.querySelector('.comfy-share-switch button[type="submit"]').click(), 0);
  `);
  await page.waitFor(`document.querySelector('.comfy-share-switch input[name="enabled"]') &&
    !document.querySelector('.comfy-share-switch input[name="enabled"]').checked &&
    document.body.textContent.includes('Share links are off')`, 10000, 'sharing turned off');
  const off = await visitorStatus(page, link);
  assert.ok(off.status === 404 && off.unavailable, 'No link should work while sharing is off');
  await page.goto(base + album);
  assert.ok(await page.evaluate(`
    return !document.querySelector('#share-links form.album-link-form') &&
      document.querySelector('#share-links').textContent.includes('turned off sharing albums by link');
  `), 'The album should say sharing is off and offer no form');

  // On again: the link works again, and the owner revokes it from the list.
  await page.goto(base + '/admin/share-links');
  await page.evaluate(`
    document.querySelector('.comfy-share-switch input[name="enabled"]').checked = true;
    setTimeout(() => document.querySelector('.comfy-share-switch button[type="submit"]').click(), 0);
  `);
  await page.waitFor(`document.querySelector('.comfy-share-switch input[name="enabled"]')?.checked &&
    document.body.textContent.includes('Share links are on')`, 10000, 'sharing turned on');
  const on = await visitorStatus(page, link);
  assert.equal(on.status, 200, 'The link should work again once sharing is back on');
  await page.evaluate(`
    const row = [...document.querySelectorAll('.comfy-share-link')].find((r) => r.textContent.includes('switch check'));
    setTimeout(() => row.querySelector('.comfy-share-revoke').click(), 0);
  `);
  await page.waitFor(`document.body.textContent.includes('Link revoked') &&
    [...document.querySelectorAll('.comfy-share-link')].some((r) => r.textContent.includes('switch check') && r.dataset.status === 'revoked')`,
    10000, 'the owner revoking a link');
  const revoked = await visitorStatus(page, link);
  assert.equal(revoked.status, 404, 'A link the owner revoked should stop working');
}

// checkMemberPage opens Your share links from the account menu and revokes
// every working link through the confirmation box.
async function checkMemberPage(page, base, album) {
  const first = await makeLink(page, base, album, 'revoke-all one', '7');
  const second = await makeLink(page, base, album, 'revoke-all two', '1');
  assert.ok(await page.evaluate(`return !!document.querySelector('#share-links a.album-links-all[href="/share-links"]');`),
    'The album panel should lead to all your share links');

  await page.evaluate(`
    const menu = document.querySelector('details.comfy-account');
    menu.open = true;
    setTimeout(() => [...menu.querySelectorAll('a')].find((a) => a.textContent.trim() === 'Your share links').click(), 0);
  `);
  await page.waitFor(`location.pathname === '/share-links' && document.querySelector('h1')?.textContent === 'Your share links'`,
    10000, 'Your share links from the account menu');
  const listed = await page.evaluate(`
    const rows = [...document.querySelectorAll('.comfy-share-link')];
    return {
      both: ['revoke-all one', 'revoke-all two'].every((note) => rows.some((r) => r.dataset.status === 'working' && r.textContent.includes(note))),
      current: document.querySelector('details.comfy-account a[href="/share-links"]').getAttribute('aria-current'),
      summary: document.querySelector('.comfy-share-revoke-all-confirm summary')?.textContent,
      open: document.querySelector('.comfy-share-revoke-all-confirm').open,
      violations: window.__cspViolations,
    };
  `);
  assert.ok(listed.both, 'Both new links should be listed as working');
  assert.equal(listed.current, 'page');
  assert.equal(listed.summary, 'Revoke all my links…');
  assert.equal(listed.open, false, 'The revoke-all form should start closed');
  assert.deepEqual(listed.violations, [], 'Your share links broke its policy');

  // Without the box ticked the browser does not send the form.
  const blocked = await page.evaluate(`
    const details = document.querySelector('.comfy-share-revoke-all-confirm');
    details.querySelector('summary').click();
    const form = details.querySelector('form');
    form.querySelector('button[type="submit"]').click();
    await new Promise((done) => setTimeout(done, 300));
    return {open: details.open, valid: form.checkValidity(), path: location.pathname + location.search};
  `);
  assert.ok(blocked.open && !blocked.valid && blocked.path === '/share-links', 'An unticked box should keep the form from posting');
  assert.equal((await visitorStatus(page, first)).status, 200, 'Nothing should be revoked before the box is ticked');

  await page.evaluate(`
    const form = document.querySelector('.comfy-share-revoke-all-form');
    form.querySelector('input[name="confirm"]').checked = true;
    setTimeout(() => form.querySelector('button[type="submit"]').click(), 0);
  `);
  await page.waitFor(`/^Revoked \\d+ links?\\./.test(document.querySelector('.comfy-share-revoke-all [role="status"]')?.textContent || '')`,
    10000, 'the revoke-all notice');
  const after = await page.evaluate(`
    return {
      working: [...document.querySelectorAll('.comfy-share-link')].filter((r) => r.dataset.status === 'working').length,
      form: !!document.querySelector('.comfy-share-revoke-all-form'),
    };
  `);
  assert.deepEqual(after, {working: 0, form: false}, 'No link should be left working, and no form offered');
  for (const link of [first, second]) {
    const status = await visitorStatus(page, link);
    assert.ok(status.status === 404 && status.unavailable, 'A link revoked with all the others should show the neutral page');
  }
}
