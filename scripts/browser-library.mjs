// SPDX-License-Identifier: AGPL-3.0-or-later
import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { join } from 'node:path';

export async function checkDuplicates(page, base, fileID) {
  const copy = await page.evaluate(`
    const original = await fetch('/f/${fileID}/raw');
    const form = new FormData();
    form.append('csrf_token', document.querySelector('meta[name="csrf-token"]').content);
    form.append('visibility', 'private');
    form.append('files', await original.blob(), 'second-copy.png');
    const uploaded = await fetch('/upload', { method: 'POST', body: form, headers: { 'HX-Request': 'true' } });
    return (await uploaded.text()).match(/id="file-([A-Za-z0-9]+)"/)?.[1];
  `);
  assert.ok(copy && copy !== fileID, 'The test uploaded a second copy');
  const stackPath = await page.evaluate(`
    const data = new URLSearchParams({csrf_token: document.querySelector('meta[name="csrf-token"]').content, action: 'create', cover: '${fileID}'});
    data.append('file', '${fileID}'); data.append('file', '${copy}');
    const saved = await fetch('/photo-stacks', {method: 'POST', body: data});
    return new URL(saved.url).pathname;
  `);
  assert.match(stackPath, /^\/photo-stacks\/\d+$/);
  await page.goto(base + stackPath);
  await page.waitFor(`document.querySelectorAll('[data-photo-compare] img').length === 2`);
  assert.equal(await page.evaluate(`
    const zoom = document.querySelector('[data-compare-zoom]');
    if (zoom.closest('label').hidden) return false;
    zoom.value = 200;
    zoom.dispatchEvent(new Event('input', {bubbles:true}));
    return [...document.querySelectorAll('[data-photo-compare] img')].every(image => getComputedStyle(image).minWidth === '200%');
  `), true, 'The single zoom control applies to both photos');
  await page.evaluate(`document.querySelector('button[value="remove"]').click();`);
  await page.waitFor(`location.pathname === '/photo-stacks'`);

  await page.goto(base + '/gallery');
  await page.evaluate(`document.querySelector('.library-nav a[href="/duplicates"]').click();`);
  const reviewLink = `[...document.querySelectorAll('.card .caption a')].find(a => a.textContent === 'Review 2 copies')`;
  await page.waitFor(`location.pathname === '/duplicates' && !!${reviewLink}`, 15000, 'the duplicate group to be listed');
  await page.evaluate(`${reviewLink}.click();`);
  await page.waitFor(`!!document.getElementById('file-${copy}') && !!document.getElementById('file-${fileID}')`);
  await page.send('Emulation.setDeviceMetricsOverride', {width: 320, height: 900, deviceScaleFactor: 1, mobile: false});
  assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'The review fits a small screen');
  await page.send('Emulation.clearDeviceMetricsOverride');
  await page.evaluate(`document.querySelector('#file-${copy} .name').click();`);
  await page.waitFor(`location.pathname === '/f/${copy}'`);
  await page.evaluate(`document.querySelector('form[action$="/delete"] button').click();`);
  await page.waitFor(`location.pathname === '/duplicates' && document.querySelector('.flash.ok')?.textContent.includes('Moved to Trash')`);
  assert.equal(await page.evaluate(`return !!document.querySelector('.empty')?.textContent.includes('No duplicate uploads');`), true);
}

// checkPhotoLooks uploads a photo, a smaller copy and a blurry one, answers on
// both lists, takes the answer back and clears one out.
export async function checkPhotoLooks(page, base, shot = async () => {}) {
  await page.goto(base + '/gallery');
  const ids = await page.evaluate(`
    const draw = (seed, width, height, blur) => {
      const canvas = Object.assign(document.createElement('canvas'), {width, height});
      const paint = canvas.getContext('2d');
      const next = () => (seed = seed * 48271 % 2147483647) / 2147483647;
      if (blur) paint.filter = 'blur(' + blur + 'px)';
      paint.scale(width / 1600, height / 1200);
      paint.fillStyle = '#8aa0a8'; paint.fillRect(0, 0, 1600, 1200);
      for (let i = 0; i < 40; i++) {
        paint.fillStyle = 'rgb(' + [next(), next(), next()].map(v => Math.floor(v * 256)) + ')';
        paint.fillRect(next() * 1600, next() * 1200, 60 + next() * 400, 60 + next() * 300);
      }
      return new Promise(done => canvas.toBlob(done, 'image/jpeg', .9));
    };
    const csrf = document.querySelector('meta[name="csrf-token"]').content;
    const ids = {};
    for (const [name, ...options] of [['harbor', 7, 1600, 1200, 0], ['harbor-small', 7, 800, 600, 0], ['shaky', 11, 1600, 1200, 8]]) {
      const form = new FormData();
      form.append('csrf_token', csrf); form.append('visibility', 'private');
      form.append('files', await draw(...options), name + '.jpg');
      const uploaded = await fetch('/upload', { method: 'POST', body: form, headers: { 'HX-Request': 'true' } });
      ids[name] = (await uploaded.text()).match(/id="file-([A-Za-z0-9]+)"/)?.[1];
    }
    return ids;
  `);
  assert.ok(ids.harbor && ids['harbor-small'] && ids.shaky, 'The test uploaded its photos');
  await page.goto(base + '/duplicates');
  const listed = id => `!!document.getElementById('file-${id}')`;
  await page.waitFor(`${listed(ids.harbor)} && ${listed(ids['harbor-small'])} && ${listed(ids.shaky)}`, 15000, 'both lists on the Duplicates page');
  assert.equal(await page.evaluate(`return document.querySelector('#file-${ids.harbor} .look-marks').textContent;`), 'Largest', 'The larger copy is marked in words');
  await shot('duplicates');
  for (const width of [375, 320]) {
    await page.send('Emulation.setDeviceMetricsOverride', {width, height: 900, deviceScaleFactor: 1, mobile: false});
    assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'The lists fit ' + width + ' pixels');
    if (width === 375) await shot('duplicates-phone');
  }
  await page.send('Emulation.clearDeviceMetricsOverride');
  const press = (scope, words) => page.evaluate(`
    [...document.querySelectorAll('${scope} button')].find(b => b.textContent.trim().startsWith('${words}')).click();`);
  const settled = words => page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('${words}')`, 15000, words);
  await page.goto(base + '/duplicates/lookalikes');
  await press('.look-set', 'These are different');
  await settled('show those as copies again');
  assert.equal(await page.evaluate(`return ${listed(ids.harbor)};`), false, 'Photos marked different are no longer listed');
  await press('main', 'Show them again');
  await settled('listed again');
  await press('#file-' + ids['harbor-small'], 'Move to Trash');
  await settled('Moved to Trash');
  assert.equal(await page.evaluate(`return location.pathname + ${listed(ids.harbor)};`), '/duplicates/lookalikesfalse', 'A photo without a copy left is no longer listed');
  await page.goto(base + '/duplicates/blurry');
  await press('#file-' + ids.shaky, 'This one is fine');
  await settled('list that photo as blurry again');
  assert.equal(await page.evaluate(`return ${listed(ids.shaky)};`), false, 'A photo marked fine is no longer listed');
}

// checkPhotoSearch waits until the server looked at two drawings, then searches
// for one by what it shows, opens the other from it and tries the switch.
export async function checkPhotoSearch(page, base, shot = async () => {}) {
  await page.goto(base + '/gallery');
  const ids = await page.evaluate(`
    const csrf = document.querySelector('meta[name="csrf-token"]').content;
    const ids = {};
    for (const [name, color, round] of [['one', '#dc1e1e', true], ['two', '#d2281e', true], ['three', '#1e3cd2', false]]) {
      const canvas = Object.assign(document.createElement('canvas'), {width: 400, height: 400});
      const paint = canvas.getContext('2d');
      paint.fillStyle = '#fafafa'; paint.fillRect(0, 0, 400, 400);
      paint.fillStyle = color;
      if (round) { paint.beginPath(); paint.arc(200, 200, name === 'one' ? 120 : 100, 0, 7); paint.fill(); }
      else paint.fillRect(90, 90, 220, 220);
      const form = new FormData();
      form.append('csrf_token', csrf); form.append('visibility', 'private');
      form.append('files', await new Promise(done => canvas.toBlob(done, 'image/jpeg', .9)), name + '.jpg');
      const uploaded = await fetch('/upload', { method: 'POST', body: form, headers: { 'HX-Request': 'true' } });
      ids[name] = (await uploaded.text()).match(/id="file-([A-Za-z0-9]+)"/)?.[1];
    }
    return ids;
  `);
  const cards = `[...document.querySelectorAll('.grid .card')].map(card => card.id.slice(5))`;
  const results = base + '/gallery?q=red+circle&in=photo';
  for (let tries = 0; ; tries++) {
    await page.goto(results);
    const found = await page.evaluate(`return ${cards};`);
    if (found.includes(ids.one) && found.includes(ids.two)) {
      assert.equal(found.includes(ids.three), false, 'A blue square is not a red circle');
      break;
    }
    assert.ok(tries < 60, 'The server looked at the uploads within a minute');
    await new Promise(done => setTimeout(done, 1000));
  }
  await shot('photo-search');
  await page.goto(base + '/gallery');
  await page.evaluate(`
    document.getElementById('library-search').value = 'red circle';
    document.querySelector('.search-row button').click();`);
  await page.waitFor(`location.search.includes('q=red+circle') && !location.search.includes('in=photo') && ${cards}.includes('${ids.two}')`, 15000, 'photos as the results when no name matches');
  assert.equal(await page.evaluate(`return document.querySelector('.empty') === null && document.querySelectorAll('.library-filters input[type="checkbox"]').length === 0;`), true, 'Nothing reads as a failed search');
  await shot('photo-search-hint');
  // Both pages show their search without scrolling, on a phone and a desktop.
  for (const [path, label] of [['/recent', 'Search shared photos'], ['/gallery', 'Search your gallery']]) {
    for (const [width, height] of [[375, 667], [1280, 800]]) {
      await page.send('Emulation.setDeviceMetricsOverride', {width, height, deviceScaleFactor: 1, mobile: false});
      await page.goto(base + path);
      const seen = await page.evaluate(`
        const box = document.getElementById('library-search'), name = document.querySelector('label[for="library-search"]');
        const [a, b] = [name.getBoundingClientRect(), box.getBoundingClientRect()];
        return {label: name.textContent, top: a.top, bottom: b.bottom, wide: b.width, height: innerHeight, over: document.documentElement.scrollWidth > innerWidth};`);
      assert.equal(seen.label, label);
      assert.ok(seen.top >= 0 && seen.bottom <= seen.height && seen.wide >= 200 && !seen.over, path + ' shows its search at ' + width + ': ' + JSON.stringify(seen));
      await shot('search' + path.replace('/', '-') + '-' + width);
    }
  }
  await page.goto(base + '/recent');
  await page.evaluate(`
    document.getElementById('library-search').value = 'red circle';
    document.querySelector('.search-row button').click();`);
  await page.waitFor(`location.pathname === '/recent' && ${cards}.includes('${ids.two}')`, 15000, 'photos found on Shared');
  assert.equal(await page.evaluate(`return ${cards}.includes('${ids.three}');`), false, 'A blue square is not a red circle on Shared either');
  // A word that also names a file has a row above, with every photo whole.
  await page.evaluate(`
    const body = new URLSearchParams({csrf_token: document.querySelector('meta[name="csrf-token"]').content, name: 'red circle.jpg'});
    const saved = await fetch('/f/${ids.three}/rename', {method: 'POST', body, headers: {'HX-Request': 'true'}});
    if (!saved.ok) throw new Error('Rename: ' + saved.status);`);
  for (const scripts of [true, false]) {
    await page.send('Emulation.setScriptExecutionDisabled', {value: !scripts});
    try {
      for (const [width, height, columns] of [[375, 812, 3], [1280, 800, 6]]) {
        await page.send('Emulation.setDeviceMetricsOverride', {width, height, deviceScaleFactor: 1, mobile: false});
        await page.goto(base + '/gallery?q=red+circle');
        const row = await page.evaluate(`
          const list = document.querySelector('.found-row'), box = list.getBoundingClientRect();
          return {photos: list.children.length, columns: getComputedStyle(list).gridTemplateColumns.split(' ').length, cards: ${cards}, top: box.top,
            whole: list.scrollWidth <= list.clientWidth && [...list.children].every(item => item.getBoundingClientRect().right <= box.right + 1),
            all: document.querySelector('.on-this-day-head a').getAttribute('href'), over: document.documentElement.scrollWidth > innerWidth};`);
        assert.deepEqual([row.photos >= 2 && row.photos <= 6, row.columns, row.whole, row.over, row.cards], [true, columns, true, false, [ids.three]], 'The row fits ' + width + ': ' + JSON.stringify(row));
        assert.ok(row.top < height * 0.75, 'Photos start high at ' + width + ': ' + row.top);
        await shot('photo-search-both-' + width);
        await page.goto(base + row.all);
        assert.equal(await page.evaluate(`return ${cards}.length >= ${row.photos} && location.search.includes('in=photo');`), true, 'See all lists the photos');
      }
    } finally {
      await page.send('Emulation.setScriptExecutionDisabled', {value: false});
    }
  }
  // Tab goes from the box to the button, and on to the ways out of the search.
  await page.goto(base + '/recent?q=red+circle&in=photo');
  await page.evaluate(`document.getElementById('library-search').focus();`);
  const reached = [];
  for (let step = 0; step < 4; step++) {
    await page.send('Input.dispatchKeyEvent', {type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9});
    await page.send('Input.dispatchKeyEvent', {type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9});
    reached.push(await page.evaluate(`return document.activeElement.textContent.trim();`));
  }
  assert.deepEqual(reached.slice(0, 3), ['Search', 'Also show 1 by name', 'Clear search']);
  await page.goto(base + '/gallery?q=red+circle');
  for (const width of [375, 320]) {
    await page.send('Emulation.setDeviceMetricsOverride', {width, height: 900, deviceScaleFactor: 1, mobile: false});
    assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'The search fits ' + width + ' pixels');
    if (width === 375) await shot('photo-search-phone');
  }
  await page.goto(base + '/f/' + ids.one + '/similar');
  assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'Similar photos fit 320 pixels');
  await page.send('Emulation.clearDeviceMetricsOverride');
  await page.goto(base + '/f/' + ids.one);
  await page.evaluate(`[...document.querySelectorAll('.preview-actions a')].find(a => a.textContent === 'More like this').click();`);
  await page.waitFor(`location.pathname.endsWith('/similar') && ${cards}.includes('${ids.two}')`, 15000, 'the other circle');
  await shot('photo-similar');
  await page.goto(base + '/admin/settings');
  assert.equal(await page.evaluate(`return document.querySelector('#photo-search strong').textContent;`), 'On.');
  await page.evaluate(`document.getElementById('photo-search').scrollIntoView();`);
  await shot('photo-search-switch');
}

export async function checkAlbumNavigation(page, base, photos) {
  const albumPath = await page.evaluate(`
    const csrf = document.querySelector('meta[name="csrf-token"]').content;
    const album = new URLSearchParams({ csrf_token: csrf, title: 'Album browsing', visibility: 'private', access: 'owner' });
    const opened = await fetch('/albums', { method: 'POST', body: album });
    const path = new URL(opened.url).pathname;
    const add = new URLSearchParams({ csrf_token: csrf });
    for (const id of ${JSON.stringify(photos)}) add.append('files', id);
    const result = await fetch(path + '/files', { method: 'POST', body: add });
    if (!result.ok) throw new Error('Album files could not be added');
    return path;
  `);
  await page.goto(base + albumPath + '?view=contact-sheet');
  assert.equal(await page.evaluate('return document.querySelectorAll(".contact-photos figure").length;'), 2);
  await page.send('Emulation.setEmulatedMedia', { media: 'print' });
  try {
    assert.equal(await page.evaluate('return getComputedStyle(document.querySelector(".topbar")).display;'), 'none');
    assert.equal(await page.evaluate('return getComputedStyle(document.querySelector(".contact-photos")).display;'), 'grid');
  } finally {
    await page.send('Emulation.setEmulatedMedia', { media: '' });
  }
  for (const enabled of [true, false]) {
    await page.send('Emulation.setScriptExecutionDisabled', { value: !enabled });
    try {
      await page.goto(base + albumPath);
      const links = await page.evaluate(`return [...document.querySelectorAll('.album-media .thumb')].map(link => link.href);`);
      assert.equal(links.length, 2, 'Album fixture should have two photos');
      await page.goto(links[0]);
      assert.equal(await page.evaluate(`return document.querySelector('[data-photo-navigation] a[rel="next"]').href;`), links[1]);
      if (enabled) {
        await page.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' });
        await page.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'ArrowRight', code: 'ArrowRight' });
      } else {
        await page.evaluate(`document.querySelector('[data-photo-navigation] a[rel="next"]').click();`);
      }
      await page.waitFor(`location.href === ${JSON.stringify(links[1])}`);
      assert.equal(await page.evaluate(`return document.querySelector('[data-photo-navigation] a[rel="prev"]').href;`), links[0]);
      const row = new URL(new URL(links[1]).searchParams.get('return_to'), base).hash;
      await page.evaluate(`document.querySelector('[data-photo-navigation] a').click();`);
      await page.waitFor(`location.hash === ${JSON.stringify(row)} && !!document.querySelector(':target')`);
    } finally {
      await page.send('Emulation.setScriptExecutionDisabled', { value: false });
    }
  }
}

async function checkBulkAlbumCreation(page, base, photoID, enabled) {
  const title = enabled ? 'Bulk browser album with scripts' : 'Bulk browser album without scripts';
  if (enabled) {
    assert.equal(await page.evaluate(`return document.querySelector('#bulk-album-create').getBoundingClientRect().height;`), 0, 'New album fields must be visually hidden before choosing creation');
  }
  await page.evaluate(`
    document.querySelector('input[name="files"][value="${photoID}"]').click();
    if (document.querySelector('#bulk-panel').open) throw new Error('Picking a photo should leave the form closed');
    document.querySelector('#bulk-panel').open = true;
    const select = document.querySelector('#bulk-album-select');
    select.value = 'new';
    select.dispatchEvent(new Event('change', {bubbles:true}));
  `);
  assert.equal(await page.evaluate(`return document.querySelector('#bulk-album-create').hidden;`), false);
  assert.ok(await page.evaluate(`return document.querySelector('#bulk-album-create').getBoundingClientRect().height > 0;`), 'New album fields must be visible when creating');
  if (enabled) {
    await page.evaluate(`document.querySelector('#bulk-album').click();`);
    assert.equal(await page.evaluate(`return document.querySelector('#bulk-album-error').hidden;`), false);
    assert.equal(await page.evaluate(`return document.querySelector('input[name="files"][value="${photoID}"]').checked;`), true, 'A missing title keeps the selected photo');
    assert.equal(await page.evaluate(`return document.activeElement.id;`), 'bulk-album-title');
  }
  await page.evaluate(`
    const input = document.querySelector('#bulk-album-title');
    input.value = ${JSON.stringify(title)};
    input.dispatchEvent(new Event('input', {bubbles:true}));
  `);
  for (const width of [320, 390, 768, 1280]) {
    await page.send('Emulation.setDeviceMetricsOverride', {width, height: 900, deviceScaleFactor: 1, mobile: false});
    assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'New album fields overflow at ' + width);
  }
  await page.evaluate(`document.querySelector('#bulk-album').click();`);
  // The flash is near the top of the page and the picker further down, so
  // wait for the picker too rather than reading it while it may still be
  // arriving.
  const newAlbumOption = `[...document.querySelectorAll('#bulk-album-select option')].filter(o => o.textContent === ${JSON.stringify(title)})`;
  await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Updated 1 selected file.') && ${newAlbumOption}.length > 0`, 15000, 'the new album in the picker');
  assert.equal(await page.evaluate(`return new URL(location.href).searchParams.get('year');`), 'unknown');
  assert.equal(await page.evaluate(`return ${newAlbumOption}.length;`), 1, 'New album appears in the picker');
  await page.goto(base + '/albums');
  const path = await page.evaluate(`return [...document.querySelectorAll('.album-card-title')].find(a => a.textContent === ${JSON.stringify(title)})?.getAttribute('href');`);
  assert.ok(path?.startsWith('/a/'), 'New album can be opened');
  await page.waitFor(`[...document.querySelectorAll('.comfy-collage img')].some(img => img.src.includes('/f/${photoID}/thumb') && img.complete && img.naturalWidth > 0)`);
  for (const width of [320, 768, 1280]) {
    await page.send('Emulation.setDeviceMetricsOverride', {width, height: 900, deviceScaleFactor: 1, mobile: false});
    assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'Album collages overflow at ' + width);
    // Every card has a cover running edge to edge, and no tile spills past it.
    const layout = await page.evaluate(`return [...document.querySelectorAll('.album-card')].map(card => {
      const cover = card.querySelector('.comfy-collage');
      if (!cover) return 'missing cover';
      const box = card.getBoundingClientRect(), frame = cover.getBoundingClientRect();
      if (Math.abs(frame.width - (box.width - 2)) > 1 || Math.abs(frame.top - box.top - 1) > 1) return 'cover is not full-bleed';
      for (const tile of cover.querySelectorAll('.comfy-collage-tile')) {
        const t = tile.getBoundingClientRect();
        if (t.width < 8 || t.height < 8 || t.left < frame.left - .5 || t.right > frame.right + .5 || t.bottom > frame.bottom + .5) return 'tile outside cover';
      }
      return 'ok';
    });`);
    assert.deepEqual([...new Set(layout)], ['ok'], 'Album covers lay out at ' + width);
  }
  await page.goto(base + path);
  assert.equal(await page.evaluate(`return !!document.getElementById('file-${photoID}');`), true, 'Selected photo is attached to the new album');
  await page.goto(base + '/gallery?sort=taken&year=unknown');
  if (enabled) {
    await page.evaluate(`
      const select = document.querySelector('#bulk-album-select');
      select.value = 'new'; select.dispatchEvent(new Event('change', {bubbles:true}));
      select.selectedIndex = [...select.options].findIndex(o => o.textContent === ${JSON.stringify(title)});
      select.dispatchEvent(new Event('change', {bubbles:true}));
    `);
    assert.equal(await page.evaluate(`return document.querySelector('#bulk-album-create').getBoundingClientRect().height;`), 0, 'Switching to an existing album hides the creation fields');
  }
}

export async function checkLibrary(page, base, photoID) {
  await page.goto(base + '/albums');
  const albumPath = await page.evaluate(`
    const form = new URLSearchParams({csrf_token: document.querySelector('meta[name="csrf-token"]').content, title: 'Library browser album', visibility: 'private', access: 'owner'});
    const response = await fetch('/albums', {method: 'POST', body: form});
    return new URL(response.url).pathname;
  `);
  assert.ok(albumPath.startsWith('/a/'));
  for (const enabled of [true, false]) {
    await page.send('Emulation.setScriptExecutionDisabled', {value: !enabled});
    try {
      await page.goto(base + '/moments?mode=uploads');
      assert.ok(await page.evaluate(`return document.querySelectorAll('[data-moment] input[name=files]:checked').length >= 1`));
      await page.evaluate(`document.querySelector('[data-moment] details').open=true`);
      await page.send('Emulation.setDeviceMetricsOverride', {width:320,height:900,deviceScaleFactor:1,mobile:false});
      assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth`),true,'Moments at 320px');
      if (enabled) {
        assert.equal(await page.evaluate(`
          const form=document.querySelector('[data-moment]');
          form.querySelector('button[value=none]').click();
          if (!form.querySelector('button[type=submit]').disabled) return false;
          form.querySelector('button[value=suggested]').click();
          return !form.querySelector('button[type=submit]').disabled && !!form.querySelector('.moment-preview img');
        `),true,'restore highlights');
      }
      await page.send('Emulation.clearDeviceMetricsOverride');
      await page.goto(base + '/gallery?sort=taken&year=unknown');
      if (enabled) {
        await page.waitFor(`!document.querySelector('#bulk-toggle').hidden`);
        assert.equal(await page.evaluate(`return getComputedStyle(document.querySelector('#gallery-photos .pick')).display;`), 'none');
        await page.evaluate(`document.querySelector('#bulk-toggle').click();`);
        assert.equal(await page.evaluate(`return document.querySelector('#bulk-toggle').getAttribute('aria-expanded');`), 'true');
        assert.equal(await page.evaluate(`
          const tile = document.querySelector('#gallery-photos a.thumb');
          const count = document.querySelector('#bulk-count');
          tile.click();
          if (count.textContent !== '1 selected') return false;
          document.querySelector('#bulk-invert').click();
          document.querySelector('#bulk-undo').click();
          if (count.textContent !== '1 selected') return false;
          tile.click();
          return count.textContent === '0 selected';
        `), true, 'Tapping thumbnails in selection mode, inverting and undoing preserve the gallery');
      }
      assert.notEqual(await page.evaluate(`return getComputedStyle(document.querySelector('#gallery-photos .pick')).display;`), 'none');
      await checkBulkAlbumCreation(page, base, photoID, enabled);
      await page.evaluate(`document.querySelector('input[name="files"][value="${photoID}"]').click();`);
      if (enabled) {
        assert.equal(await page.evaluate(`return document.querySelector('#bulk-count').textContent;`), '1 selected');
        assert.equal(await page.evaluate(`return document.querySelector('#bulk-album').disabled;`), false);
      }
      await page.evaluate(`
        const form = document.querySelector('#bulk-tags');
        form.closest('details').open = true;
        form.elements.album.selectedIndex = [...form.elements.album.options].findIndex(o => o.textContent === 'Library browser album');
        document.querySelector('#bulk-album').click();
      `);
      await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Updated 1 selected file.')`);
      assert.equal(await page.evaluate(`return new URL(location.href).searchParams.get('year');`), 'unknown');
      await page.goto(base + albumPath);
      assert.ok(await page.evaluate(`return !!document.getElementById('file-${photoID}');`));
      await page.evaluate(`document.querySelector('#file-${photoID} a.name[href*="return_to"]').click();`);
      await page.waitFor(`document.querySelector('a[href="${albumPath}#file-${photoID}"]')`);
      await page.evaluate(`document.querySelector('a[href="${albumPath}#file-${photoID}"]').click();`);
      await page.waitFor(`location.hash === '#file-${photoID}' && !!document.querySelector(':target')`);

      await page.goto(base + '/gallery?sort=taken&year=unknown');
      await page.evaluate(`
        document.querySelector('input[name="files"][value="${photoID}"]').click();
        document.querySelector('#bulk-panel').open = true;
        document.querySelector('select[name="visibility"]').value = 'private';
        document.querySelector('#bulk-visibility').click();
      `);
      await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Updated 1 selected file.')`);
      for (const width of [320, 390, 768, 1280]) {
        await page.send('Emulation.setDeviceMetricsOverride', {width, height: 900, deviceScaleFactor: 1, mobile: false});
        assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'gallery controls overflow at ' + width);
      }
      if (process.env.IMVAULT_SCREENSHOT_DIR) {
        await mkdir(process.env.IMVAULT_SCREENSHOT_DIR, {recursive:true});
        const shot = await page.send('Page.captureScreenshot', {captureBeyondViewport:true});
        await writeFile(join(process.env.IMVAULT_SCREENSHOT_DIR, 'library-gallery-' + (enabled ? 'js' : 'plain') + '.png'), Buffer.from(shot.data, 'base64'));
      }
      await page.goto(base + '/f/' + photoID);
      await page.evaluate(`document.querySelector('form[action$="/delete"] button').click();`);
      await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Moved to Trash')`);
      await page.goto(base + '/trash');
      await page.waitFor(`document.querySelector('img[src="/trash/${photoID}/thumb"]')?.naturalWidth > 0`);
      for (const width of [320, 390, 1280]) {
        await page.send('Emulation.setDeviceMetricsOverride', {width, height: 900, deviceScaleFactor: 1, mobile: false});
        assert.equal(await page.evaluate(`return document.documentElement.scrollWidth <= innerWidth;`), true, 'Trash overflows at ' + width);
      }
      if (process.env.IMVAULT_SCREENSHOT_DIR) {
        const shot = await page.send('Page.captureScreenshot', {captureBeyondViewport:true});
        await writeFile(join(process.env.IMVAULT_SCREENSHOT_DIR, 'library-trash-' + (enabled ? 'js' : 'plain') + '.png'), Buffer.from(shot.data, 'base64'));
      }
      await page.evaluate(`document.querySelector('form[action="/trash/${photoID}/restore"] button').click();`);
      await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Restored with its previous sharing settings')`);
      await page.goto(base + '/f/' + photoID);
      assert.ok(await page.evaluate(`return !!document.querySelector('.preview');`));
    } finally {
      await page.send('Emulation.setScriptExecutionDisabled', {value: false});
      await page.send('Emulation.clearDeviceMetricsOverride');
    }
  }
  // Explicit confirmation must remain functional with scripting disabled.
  const disposable = await page.evaluate(`
    const canvas = document.createElement('canvas'); canvas.width=3; canvas.height=3;
    const bytes=Uint8Array.from(atob(canvas.toDataURL('image/png').split(',')[1]),c=>c.charCodeAt(0));
    const form = new FormData(); form.append('csrf_token',document.querySelector('meta[name="csrf-token"]').content); form.append('files',new Blob([bytes],{type:'image/png'}),'permanent-delete.png');
    const response=await fetch('/upload',{method:'POST',body:form,headers:{'HX-Request':'true'}});
    return (await response.text()).match(/id="file-([a-z0-9]+)"/)?.[1];
  `);
  assert.ok(disposable);
  await page.send('Emulation.setScriptExecutionDisabled', {value:true});
  try {
    await page.goto(base+'/f/'+disposable);
    await page.evaluate(`document.querySelector('form[action$="/delete"] button').click();`);
    await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Moved to Trash')`);
    await page.goto(base+'/trash');
    await page.evaluate(`document.querySelector('form[action="/trash/${disposable}/purge"] input[name="confirm"]').click(); document.querySelector('form[action="/trash/${disposable}/purge"] button').click();`);
    await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Permanently deleted.')`);
    assert.equal(await page.evaluate(`return !!document.querySelector('form[action="/trash/${disposable}/purge"]');`),false);
  } finally { await page.send('Emulation.setScriptExecutionDisabled', {value:false}); }
  // Leave the existing fixture at its original sharing level for later checks.
  await page.goto(base+'/f/'+photoID);
  await page.evaluate(`
    const form=new URLSearchParams({csrf_token:document.querySelector('meta[name="csrf-token"]').content,visibility:'members'});
    await fetch('/f/${photoID}/visibility',{method:'POST',body:form});
  `);
}

export async function checkUploadQueue(page, base) {
  await page.goto(base + '/upload');
  await page.evaluate(`
    const fetch = window.fetch;
    let requests = 0;
    window.fetch = function (url, options) {
      if (url === '/upload/review') {
        window.reviewPayload = [...options.body];
      }
      if (options.body instanceof FormData && ++requests === 2) {
        return Promise.resolve(new Response('', {status: 429, headers: {'Retry-After': '1'}}));
      }
      return fetch(url, options);
    };
    const canvas = document.createElement('canvas');
    canvas.width = 21;
    canvas.height = 17;
    const context = canvas.getContext('2d');
    context.fillStyle = '#335577';
    context.fillRect(0, 0, 21, 17);
    const image = await new Promise(resolve => canvas.toBlob(resolve));
    const files = new DataTransfer();
    for (let i = 0; i < 21; i++) files.items.add(new File([image], 'queued-' + i + '.png', {type: 'image/png'}));
    const form = document.getElementById('upload-form');
    form.elements.files.files = files.files;
    form.elements.skip_duplicates.checked = true;
    document.getElementById('review-upload').click();
  `);
  await page.waitFor(`document.getElementById('upload-review-summary')?.textContent.includes('21 selected.')`);
  assert.equal(await page.evaluate(`
    return [...document.querySelectorAll('#upload-review-files li')]
      .filter(item => item.textContent.includes('Duplicate within this selection')).length;
  `), 20);
  assert.deepEqual(await page.evaluate(`
    return window.reviewPayload.map(([key, value]) =>
      [key, key === 'sha256' ? /^[a-f0-9]{64}$/.test(value) : Boolean(value)]);
  `), [['csrf_token', true], ['sha256', true]]);
  await page.evaluate(`document.getElementById('upload-form').requestSubmit();`);
  await page.waitFor(`document.getElementById('upload-batch-status')?.textContent.includes('Paused after 1 of 2 batches')`);
  assert.equal(await page.evaluate(`return document.getElementById('file-input').files.length;`), 1);
  await page.evaluate(`document.getElementById('upload-form').requestSubmit();`);
  await page.waitFor(`document.getElementById('upload-batch-status')?.textContent.includes('1 uploaded, 20 already in your library, 0 failed.')`);
  assert.deepEqual(await page.evaluate(`
    return [...document.querySelectorAll('#results .upload-result')].map(result => Number(result.dataset.skipped));
  `), [19, 1]);
  assert.equal(await page.evaluate(`return document.getElementById('file-input').files.length;`), 0);
  const links = '#results .upload-share-links';
  await page.waitFor(`document.querySelector('${links} .comfy-copy')`);
  const copied = await page.evaluate(`
    const card = document.querySelector('${links}');
    const values = [];
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: async value => values.push(value) }
    });
    card.querySelector('.comfy-copy').click();
    const preview = card.querySelector('details');
    preview.querySelector('summary').click();
    preview.querySelector('.comfy-copy').click();
    delete navigator.clipboard;
    return { values, open: preview.open, audience: card.querySelector('.muted').textContent };
  `);
  assert.equal(copied.open, true);
  assert.equal(copied.values.length, 2);
  const [file, preview] = copied.values.map(value => new URL(value));
  assert.equal(file.origin, base);
  assert.match(file.pathname, /^\/f\/[^/]+$/);
  assert.equal(preview.origin, base);
  assert.equal(preview.pathname, file.pathname + '/preview');
  assert.match(preview.searchParams.get('v'), /^[a-f0-9]{16}$/);
  assert.match(copied.audience, /Who can open these links\?/);
}
