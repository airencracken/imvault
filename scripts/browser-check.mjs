#!/usr/bin/env node
import { findBrowser, temporaryDirectory, reservePort, waitForHTTP, stopProcess } from './browser-runtime.mjs';
// SPDX-License-Identifier: AGPL-3.0-or-later

// Drives a real browser against a throwaway instance to check the behavior
// that only exists once JavaScript runs.
//
// The Go tests cover what the server sends; this covers what the browser then
// does with it — the confirmation dialog standing in front of a submit, and
// the table filter hiding rows without a round trip. Those are
// exactly the things that cannot be verified over HTTP.
//
//   make test-browser
//
// Needs node and a Chromium-family browser. Exits 0 without running anything if
// either is missing, so it is safe to leave in a general check target.

import { spawn, execFileSync } from "node:child_process";
import { mkdtemp, rm, access, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { checkThemes } from "./browser-themes.mjs";
import { checkPhotoRotation } from "./browser-rotation.mjs";
import { checkAlbumNavigation, checkDuplicates, checkLibrary, checkPhotoLooks, checkPhotoSearch, checkUploadQueue } from "./browser-library.mjs";
import { checkAlbumLayout, checkSharedAlbumCard } from "./browser-albums.mjs";
import { checkAlbumSlideshow } from "./browser-slideshow.mjs";
import { checkShareLinks } from "./browser-sharelinks.mjs";
import { checkViewer } from "./browser-viewer.mjs";
import { checkVersionDisplay } from "./browser-version.mjs";
import { checkAvatars } from "./browser-avatars.mjs";
import { checkProfiles } from "./browser-profiles.mjs";
import { checkAccountPages, checkInvitations } from "./browser-invitations.mjs";

const sleep = milliseconds => new Promise(resolve => setTimeout(resolve, milliseconds));

const results = [];
let failures = 0;

// IMVAULT_BROWSER_TRACE=1 prints each check as it is recorded, so a run that
// stops can be seen stopping, rather than only reporting at the end.
const trace = process.env.IMVAULT_BROWSER_TRACE === "1";

function record(name, ok, detail = "") {
  results.push({ name, ok, detail });
  if (!ok) failures++;
  if (trace) console.error(`  [${new Date().toISOString()}] ${ok ? "PASS" : "FAIL"} ${name}`);
}

// commandTimeout bounds one DevTools command. Without it, a command whose
// answer never comes (an evaluation stranded by a navigation, say) would hang
// the run silently instead of failing the check it belongs to.
const commandTimeout = 60000;

const waitForHttp = async (url, timeoutMs=15000) => waitForHTTP(url,{timeout:timeoutMs});
// --- a minimal Chrome DevTools Protocol client ------------------------------

export class Page {
  constructor(socket) {
    this.socket = socket;
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
    this.console = [];
    this.dialogs = [];

    socket.addEventListener("message", (event) => {
      const message = JSON.parse(event.data);

      if (message.id && this.pending.has(message.id)) {
        const { resolve, reject } = this.pending.get(message.id);
        this.pending.delete(message.id);
        if (message.error) reject(new Error(message.error.message));
        else resolve(message.result);
        return;
      }

      if (message.method === "Runtime.consoleAPICalled") {
        this.console.push({
          level: message.params.type,
          text: (message.params.args || [])
            .map((a) => a.value ?? a.description ?? "")
            .join(" "),
        });
      }
      // If window.confirm were still in use this fires, which is precisely the
      // regression worth catching.
      if (message.method === "Page.javascriptDialogOpening") {
        this.dialogs.push(message.params.message);
      }

      const handlers = this.listeners.get(message.method) || [];
      for (const handler of handlers) handler(message.params);
    });
  }

  static async connect(debugPort) {
    const deadline = Date.now() + 15000;
    let target = null;

    while (Date.now() < deadline) {
      try {
        const res = await fetch(`http://127.0.0.1:${debugPort}/json/list`);
        const targets = await res.json();
        target = targets.find((t) => t.type === "page" && t.webSocketDebuggerUrl);
        if (target) break;
      } catch {
        // browser still starting
      }
      await sleep(200);
    }
    if (!target) throw new Error("no debuggable page target appeared");

    const socket = new WebSocket(target.webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {
      socket.addEventListener("open", resolve, { once: true });
      socket.addEventListener("error", () => reject(new Error("CDP socket failed")), { once: true });
    });

    const page = new Page(socket);
    await page.send("Page.enable");
    await page.send("Runtime.enable");
    return page;
  }

  send(method, params = {}) {
    const id = this.nextId++;
    const promise = new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`${method} got no answer in ${commandTimeout / 1000}s`));
      }, commandTimeout);
      this.pending.set(id, {
        resolve: (value) => { clearTimeout(timer); resolve(value); },
        reject: (error) => { clearTimeout(timer); reject(error); },
      });
    });
    // A navigation tears the evaluation context down, which can reject a
    // command whose caller has already moved on. Marking the rejection as
    // observed here keeps that expected outcome from killing the runner; the
    // caller still sees it if it is still awaiting.
    promise.catch(() => {});
    this.socket.send(JSON.stringify({ id, method, params }));
    return promise;
  }

  on(method, handler) {
    const handlers = this.listeners.get(method) || [];
    handlers.push(handler);
    this.listeners.set(method, handlers);
  }

  off(method, handler) {
    this.listeners.set(method, (this.listeners.get(method) || []).filter((h) => h !== handler));
  }

  // evaluate runs an expression in the page, awaiting a promise if it returns
  // one, and hands back the value.
  async evaluate(script) {
    if (trace) console.error(`    evaluate ${script.trim().slice(0, 80).replace(/\s+/g, " ")}`);
    const result = await this.send("Runtime.evaluate", {
      expression: `(async () => { ${script} })()`,
      awaitPromise: true,
      returnByValue: true,
    });
    if (result.exceptionDetails) {
      const text = result.exceptionDetails.exception?.description || result.exceptionDetails.text;
      throw new Error(`page threw: ${text}`);
    }
    return result.result.value;
  }

  // goto navigates and returns once the new document has loaded. Until the
  // navigation commits the old document is still there and still
  // "complete", so waiting on readyState alone could return before the new
  // page existed, which a busy machine made likely. The main frame reports
  // each document it commits with the loader that fetched it, and that is
  // what is waited for.
  async goto(url) {
    if (trace) console.error(`    goto ${url}`);
    const committed = new Set();
    const seen = (params) => {
      if (!params.frame.parentId) committed.add(params.frame.loaderId);
    };
    this.on("Page.frameNavigated", seen);
    try {
      const navigation = await this.send("Page.navigate", { url });
      if (navigation.errorText) throw new Error(`navigate to ${url}: ${navigation.errorText}`);
      // A navigation within the same document has no loader of its own.
      if (navigation.loaderId) {
        const deadline = Date.now() + 15000;
        while (!committed.has(navigation.loaderId)) {
          if (Date.now() > deadline) throw new Error(`timed out waiting for the page at ${url} to load`);
          await sleep(25);
        }
      }
    } finally {
      this.off("Page.frameNavigated", seen);
    }
    await this.waitFor("true", 15000, `the page at ${url} to load`);
    await this.settled();
  }

  // settled waits for the page's scripts to finish what DOMContentLoaded and
  // load started: two animation frames after the load event. The bound is
  // kept out here rather than in the page: with scripts disabled the page's
  // own timers never fire, and an evaluation awaiting them never answers.
  async settled() {
    await this.waitFor("true");
    await Promise.race([
      this.evaluate(`await new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)));`).catch(() => {}),
      sleep(1000),
    ]);
  }

  // waitFor polls an expression until it holds in a document that has
  // finished loading. Requiring the load matters after a click that
  // navigates: the new page's first lines can satisfy a condition while the
  // rest, which the next step reads, is still arriving.
  async waitFor(condition, timeoutMs = 10000, label = condition) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      try {
        if (await this.evaluate(`return document.readyState === 'complete' && !!(${condition});`)) return true;
      } catch {
        // navigation in flight
      }
      await sleep(100);
    }
    throw new Error(`timed out waiting for: ${label}`);
  }
}

// untilInPage is a snippet for page scripts: it waits, inside the page, until
// a predicate holds or the deadline passes, instead of sleeping for a guess.
const untilInPage = `const until = async (predicate, timeout = 10000) => {
  const deadline = Date.now() + timeout;
  while (!predicate()) {
    if (Date.now() > deadline) return false;
    await new Promise((r) => setTimeout(r, 25));
  }
  return true;
};`;

// --- the checks -------------------------------------------------------------

async function main() {
  const browserPath = await findBrowser();
  if (!browserPath) {
    console.log("no Chromium-family browser found; skipping the browser checks");
    return 0;
  }

  const root = new URL("..", import.meta.url).pathname;
  const dataDir = await temporaryDirectory('imvault');
  const port = await reservePort();
  const debugPort = await reservePort();
  const base = `http://127.0.0.1:${port}`;

  const build = spawn("go", ["build", "-ldflags", "-X main.version=browser-version-test", "-o", join(dataDir, "imvault"), "./cmd/imvault"], {
    cwd: root,
    stdio: "inherit",
  });
  const buildCode = await new Promise((resolve) => build.on("exit", resolve));
  if (buildCode !== 0) {
    console.error("could not build Imvault");
    return 1;
  }

  const serverEnv = {
    ...process.env,
    IMVAULT_DATA_DIR: dataDir,
    IMVAULT_SIGNUP_MODE: "open",
    // One browser signs in as several people from one address in quick
    // succession, past the default budget of 10 at once and 30 an hour.
    IMVAULT_LOGIN_RATE_PER_HOUR: "300",
    IMVAULT_LOGIN_BURST: "100",
    IMVAULT_ADDR: `127.0.0.1:${port}`,
    IMVAULT_BASE_URL: base,
    IMVAULT_LOG_LEVEL: "error",
    // A Folkweave in the Apps menu brings out Share to Folkweave. Nothing
    // contacts it.
    IMVAULT_APPS: JSON.stringify([{ id: "folkweave", url: "https://folkweave.invalid/folk" }]),
  };
  const admin = spawn(join(dataDir, "imvault"), [
    "create-admin", "--username", "boss", "--email", "boss@example.com", "--password-stdin",
  ], { cwd: root, env: serverEnv, stdio: ["pipe", "ignore", "inherit"] });
  admin.stdin.end("hunter2hunter2\n");
  const adminCode = await new Promise((resolve, reject) => {
    admin.on("exit", resolve);
    admin.on("error", reject);
  });
  if (adminCode !== 0) {
    console.error("could not provision the browser-test administrator");
    await rm(dataDir, { recursive: true, force: true });
    return 1;
  }

  const server = spawn(join(dataDir, "imvault"), [], {
    cwd: root,
    env: serverEnv,
    stdio: ["ignore", "ignore", "inherit"],
  });

  const browser = spawn(
    browserPath,
    [
      "--headless=new",
      "--no-sandbox",
      "--disable-gpu",
      "--disable-dev-shm-usage",
      `--user-data-dir=${join(dataDir, "chrome")}`,
      `--remote-debugging-port=${debugPort}`,
      "about:blank",
    ],
    { stdio: ["ignore", "ignore", "ignore"] },
  );

  let page = null;

  try {
    if (!(await waitForHttp(`${base}/healthz`))) throw new Error("the server did not start");

    // The administrator was provisioned locally. Register ordinary accounts
    // for the filter and delete checks through the public form.
    await seed(base, "alice", "alice@example.com");
    await seed(base, "bob", "bob@example.com");
    await seed(base, "carol", "carol@example.com");

    page = await Page.connect(debugPort);
    await checkThemes(page, base);
    record("themes follow the system, persist across pages, and work without JavaScript", true);
    await checkAccountPages(page, base);
    record("sign-in and invitation acceptance use compact forms on mobile and desktop", true);
    await signIn(page, base, "boss");
    await page.goto(`${base}/gallery`);
    record("Jump to includes library sections and searches the gallery", await page.evaluate(`
      document.querySelector('[data-comfy-jump]').click();
      const jump = document.querySelector('dialog.comfy-jump');
      const input = jump.querySelector('input');
      input.value = 'favorites';
      input.dispatchEvent(new Event('input'));
      const results = jump.querySelectorAll('[role="option"]');
      jump.close();
      return results.length === 2 && results[0].pathname === '/favorites' &&
        results[1].pathname === '/gallery' && results[1].search === '?q=favorites';
    `));
    await page.evaluate(`document.querySelector('.comfy-account').open = true;`);
    for (const width of [320, 390, 768]) {
      await page.send("Emulation.setDeviceMetricsOverride", {
        width, height: 844, deviceScaleFactor: 1, mobile: false,
      });
      await page.waitFor(`innerWidth === ${width}`);
      record(`the signed-in theme switch fits at ${width}px`, await page.evaluate(`
        const picker = document.querySelector('[data-theme-select]');
        const bounds = picker.getBoundingClientRect();
        return document.documentElement.scrollWidth <= innerWidth && bounds.width > 0 &&
          bounds.left >= 0 && bounds.right <= innerWidth;
      `));
    }
    await page.evaluate(`document.querySelector('.comfy-account').open = false;`);
    await page.send("Emulation.clearDeviceMetricsOverride");

    await checkInvitations(page, base);
    record("invitations fit at four widths in both themes, with and without JavaScript", true);
    await checkVersionDisplay(page, base, execFileSync(join(dataDir, "imvault"), ["--version"], { encoding: "utf8" }).trim());
    await checkProfiles(page, base);
    await checkAvatars(page, base, dataDir);
    record("avatars upload, respect animation and reduced motion, and remove with and without JavaScript",true);
    record("optional profiles save, link and clear with JavaScript enabled and disabled",true);
    record("optional version footer saves and renders with and without JavaScript", true);

    // --- the admin page loads and wires itself up ---
    await page.goto(`${base}/admin/users`);

    record("the admin page has no empty notice", await page.evaluate(`
      return document.querySelectorAll(".flash").length === 0;
    `));

    record("the confirmation dialog is ready on the admin page", await page.evaluate(`
      return !!document.getElementById("confirm-dialog") && typeof window.imvault === "object";
    `));

    const rows = await page.evaluate(`
      return document.querySelectorAll("tr[data-search]").length;
    `);
    record("the account table rendered", rows === 4, `found ${rows} rows`);

    record("no JavaScript errors on load", !page.console.some((m) => m.level === "error"),
      page.console.filter((m) => m.level === "error").map((m) => m.text).join(" | "));

    // --- the client-side filter ---
    const filtered = await page.evaluate(`
      const input = document.querySelector(".filter-row input");
      input.value = "alice";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      ${untilInPage}
      await until(() => [...document.querySelectorAll("tr[data-search]")].filter((row) => row.offsetParent !== null).length === 1, 3000);
      const visible = [...document.querySelectorAll("tr[data-search]")]
        .filter((row) => row.offsetParent !== null).length;
      return { visible, summary: document.querySelector(".filter-row .muted").textContent.trim() };
    `);
    record("the filter hides rows without a round trip", filtered.visible === 1,
      `${filtered.visible} visible, summary "${filtered.summary}"`);
    record("the filter reports how many are shown", filtered.summary === "1 of 4 shown",
      `summary was "${filtered.summary}"`);

    await page.evaluate(`
      const input = document.querySelector(".filter-row input");
      input.value = "";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      ${untilInPage}
      await until(() => [...document.querySelectorAll("tr[data-search]")].every((row) => row.offsetParent !== null), 3000);
    `);

    // --- the confirmation dialog ---
    const opened = await page.evaluate(`
      const row = [...document.querySelectorAll("tr[data-search]")]
        .find((r) => r.dataset.search.includes("alice"));
      row.querySelector("button.danger").click();
      ${untilInPage}
      await until(() => document.querySelector("dialog.modal")?.open, 3000);
      const dialog = document.querySelector("dialog.modal");
      return { open: dialog.open, text: dialog.textContent.replace(/\\s+/g, " ").trim() };
    `);
    record("clicking Delete opens the dialog", opened.open === true);
    record("the dialog names what is about to happen",
      opened.text.includes("Delete alice") && opened.text.includes("can't be undone"),
      opened.text.slice(0, 90));
    record("no native confirm() was used", page.dialogs.length === 0,
      page.dialogs.join(" | "));

    // --- canceling leaves everything alone ---
    const canceled = await page.evaluate(`
      document.querySelector("dialog.modal .btn:not(.danger)").click();
      ${untilInPage}
      await until(() => !document.querySelector("dialog.modal").open, 3000);
      return {
        open: document.querySelector("dialog.modal").open,
        rows: document.querySelectorAll("tr[data-search]").length,
      };
    `);
    record("Cancel closes the dialog", canceled.open === false);
    record("Cancel deletes nothing", canceled.rows === 4, `${canceled.rows} rows remain`);

    // --- confirming goes through htmx ---
    await page.evaluate(`
      const row = [...document.querySelectorAll("tr[data-search]")]
        .find((r) => r.dataset.search.includes("alice"));
      row.querySelector("button.danger").click();
      ${untilInPage}
      await until(() => document.querySelector("dialog.modal")?.open, 3000);
      document.querySelector("dialog.modal .danger").click();
    `);

    let deleted = false;
    try {
      await page.waitFor(
        `![...document.querySelectorAll("tr[data-search]")].some((r) => r.dataset.search.includes("alice"))`,
        10000,
        "the deleted row to disappear",
      );
      deleted = true;
    } catch {
      deleted = false;
    }
    record("confirming removes the row via htmx", deleted);

    const notice = await page.evaluate(`
      const el = document.getElementById("admin-notice");
      return el ? el.textContent.replace(/\\s+/g, " ").trim() : "";
    `);
    record("the out-of-band notice reports it", notice.includes("Deleted alice"),
      notice.slice(0, 90));

    // --- the three-way visibility control ---
    //
    // Uploaded through the browser so the request carries the page's own CSRF
    // token, then driven the way a person would.
    const fileID = await page.evaluate(`
      const token = document.querySelector('meta[name="csrf-token"]').content;
      const form = new FormData();
      form.append("csrf_token", token);
      form.append("visibility", "members");
      const bytes = Uint8Array.from(atob(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
      ), (c) => c.charCodeAt(0));
      form.append("files", new Blob([bytes], { type: "image/png" }), "pixel.png");
      const resp = await fetch("/upload", {
        method: "POST", body: form, headers: { "HX-Request": "true" },
      });
      const html = await resp.text();
      const match = html.match(/id="file-([A-Za-z0-9]+)"/);
      return match ? match[1] : "";
    `);
    record("a members-level upload succeeds", fileID !== "", "the upload returned no file card");

    await page.goto(`${base}/f/${fileID}`);

    await checkDuplicates(page, base, fileID);
    record("duplicate review opens both copies and returns after Trash", true);
    const shot = async (name) => {
      // Set IMVAULT_SCREENSHOTS to a folder to keep pictures of the lists.
      if (!process.env.IMVAULT_SCREENSHOTS) return;
      const { data } = await page.send("Page.captureScreenshot", { format: "png", captureBeyondViewport: true });
      await writeFile(join(process.env.IMVAULT_SCREENSHOTS, `${name}.png`), Buffer.from(data, "base64"));
    };
    await checkPhotoLooks(page, base, shot);
    record("photos that look alike and blurry photos are listed, answered and cleared out", true);
    await checkPhotoSearch(page, base, shot);
    record("photos are found by what they show and by what they are like", true);
    await page.goto(`${base}/f/${fileID}`);

    const rotatedPhoto = await checkPhotoRotation(page, base);
    record("photo rotation, reset and mobile controls work with and without JavaScript", true);
    await checkLibrary(page, base, fileID);
    record("gallery bulk actions, Trash, restoration and permanent deletion work on mobile and without JavaScript", true);
    await checkAlbumNavigation(page, base, [fileID, rotatedPhoto]);
    record("album photos retain their place through keyboard and plain HTML navigation", true);
    await checkUploadQueue(page, base);
    record("the upload queue batches a large selection, skips duplicates, and copies links", true);
    await page.goto(`${base}/f/${fileID}`);

    // --- rename through the ordinary HTML form ---
    await page.evaluate(`
      const form = document.querySelector('form[action$="/rename"]');
      form.closest('details').open = true;
      form.querySelector('input[name="name"]').value = 'Family picnic.png';
      form.requestSubmit();
    `);
    await page.waitFor(`document.querySelector('h1.filename')?.textContent === 'Family picnic.png'`);
    record("renaming updates the photo page", await page.evaluate(`
      return location.pathname === '/f/${fileID}' && document.title.includes('Family picnic.png');
    `));
    await page.goto(`${base}/gallery?q=picnic`);
    record("the new filename is searchable", await page.evaluate(`
      return !!document.getElementById('file-${fileID}');
    `));

    // Selection checkboxes live outside the form to avoid nesting card delete
    // forms. Verify that an actual browser submits those associated controls.
    await page.evaluate(`
      document.getElementById('bulk-toggle').click();
      document.getElementById('bulk-select-all').click();
    `);
    record("gallery selects photos with a live count", await page.evaluate(`
      return document.getElementById('bulk-count').textContent === '1 selected' &&
        !document.getElementById('bulk-submit').disabled;
    `));
    await page.evaluate(`
      document.getElementById('bulk-clear').click();
    `);
    record("gallery clears its selection", await page.evaluate(`
      return document.getElementById('bulk-submit').disabled &&
        !document.querySelector('input[form="bulk-tags"]').checked;
    `));
    await page.evaluate(`
      document.querySelector('input[form="bulk-tags"]').click();
      const form = document.getElementById('bulk-tags');
      form.elements.tags.value = 'Picnic, Family';
      form.requestSubmit();
    `);
    await page.waitFor(`document.querySelector('.flash.ok')?.textContent.includes('Tags added to 1 file.')`);
    record("bulk tags preserves the gallery search", await page.evaluate(`
      return new URLSearchParams(location.search).get('q') === 'picnic';
    `));
    await page.goto(`${base}/f/${fileID}`);
    record("bulk tags appear on the selected photo", await page.evaluate(`
      const tags = document.getElementById('tag-chips').textContent;
      return tags.includes('Picnic') && tags.includes('Family');
    `));
    record("photos without GPS explain the missing location", await page.evaluate(`
      return document.querySelector('.file-location')?.textContent.includes('No readable GPS coordinates');
    `));

    // --- plain-text descriptions through the ordinary HTML form ---
    const description = 'A day out.\nWith <friends> & family.';
    await page.evaluate(`
      const form = document.querySelector('form[action$="/description"]');
      form.closest('details').open = true;
      form.querySelector('textarea').value = ${JSON.stringify(description)};
      form.requestSubmit();
    `);
    await page.waitFor(`document.querySelector('.file-description')`);
    record("saving a description preserves plain text and line breaks", await page.evaluate(`
      const text = document.querySelector('.file-description');
      return text.textContent === ${JSON.stringify(description)} &&
        text.children.length === 0 && getComputedStyle(text).whiteSpace === 'pre-wrap';
    `));
    await page.goto(`${base}/f/${fileID}`);
    record("the description survives a reload and can be edited", await page.evaluate(`
      return document.querySelector('.file-description').textContent === ${JSON.stringify(description)} &&
        document.querySelector('textarea[name="description"]').value === ${JSON.stringify(description)};
    `));
    await page.evaluate(`
      const form = document.querySelector('form[action$="/description"]');
      form.closest('details').open = true;
      form.querySelector('textarea').value = '';
      form.requestSubmit();
    `);
    await page.waitFor(`!document.querySelector('.file-description')`);
    record("an empty description clears it", await page.evaluate(`
      return document.querySelector('textarea[name="description"]').value === '';
    `));

    const readPressed = `
      const pressed = document.querySelector(".vis-control button[aria-pressed='true']");
      return pressed ? pressed.textContent.trim() : "";
    `;
    const initial = await page.evaluate(readPressed);
    record("the control shows the stored level", initial === "Members", `showed "${initial}"`);

    await page.evaluate(`
      [...document.querySelectorAll(".vis-control button")]
        .find((b) => b.textContent.trim() === "Private").click();
    `);
    await page.waitFor(`document.querySelector(".vis-control button[aria-pressed='true']")?.textContent.trim() === "Private"`)
      .catch(() => {});
    const swapped = await page.evaluate(readPressed);
    record("clicking a level swaps the control in place", swapped === "Private",
      `showed "${swapped}"`);

    // And it persisted, rather than only looking changed.
    await page.goto(`${base}/f/${fileID}`);
    const persisted = await page.evaluate(readPressed);
    record("the new level persisted", persisted === "Private", `showed "${persisted}"`);

    // --- camera details and location ---
    record("the file page offers camera details and location switches", await page.evaluate(`
      return !!document.querySelector('form[action$="/metadata"] button[name="metadata"]') &&
        !!document.querySelector('form[action$="/location"] button[name="location"]');
    `));
    await page.evaluate(`document.querySelector('form[action$="/metadata"] button[name="metadata"][value="hidden"]').click();`);
    await page.waitFor(`document.body.textContent.includes('Camera details are now hidden.')`);
    record("hiding camera details persists", await page.evaluate(`
      return !!document.querySelector('form[action$="/metadata"] button[value="shown"]');
    `));
    await page.evaluate(`document.querySelector('form[action$="/location"] button[name="location"]').click();`);
    await page.waitFor(`document.body.textContent.includes('Location is now')`);
    record("location changes without changing camera details", await page.evaluate(`
      return !!document.querySelector('form[action$="/metadata"] button[value="shown"]');
    `));

    // --- private favorites ---
    record("the photo starts unfavorited", await page.evaluate(`
      return document.querySelector('#favorite-control button').getAttribute('aria-pressed') === 'false';
    `));
    await page.evaluate(`document.querySelector('#favorite-control button').click();`);
    await page.waitFor(`document.querySelector('#favorite-control button[aria-pressed="true"]')`);
    record("favoriting updates the control in place", await page.evaluate(`
      return document.querySelector('#favorite-control button').textContent.trim() === 'Favorited';
    `));
    await page.goto(`${base}/favorites`);
    record("the photo appears in Favorites", await page.evaluate(`
      return !!document.getElementById('file-${fileID}');
    `));
    await page.goto(`${base}/f/${fileID}`);
    record("the favorite survives a reload", await page.evaluate(`
      return document.querySelector('#favorite-control button').getAttribute('aria-pressed') === 'true';
    `));
    await page.evaluate(`document.querySelector('#favorite-control button').click();`);
    await page.waitFor(`document.querySelector('#favorite-control button[aria-pressed="false"]')`);
    await page.goto(`${base}/favorites`);
    record("unfavoriting removes it from Favorites", await page.evaluate(`
      return !document.getElementById('file-${fileID}') && !!document.querySelector('.empty');
    `));

    // --- a shared album ---
    await page.goto(`${base}/albums`);

    // Created by posting the form's own fields, rather than by clicking Submit:
    // a click navigates, which tears down the evaluation context mid-expression.
    // The field names and values are the form's, so this still exercises them.
    const created = await page.evaluate(`
      const token = document.querySelector('meta[name="csrf-token"]').content;
      const form = new FormData();
      form.append("csrf_token", token);
      form.append("title", "Browser Shared");
      form.append("visibility", "members");
      form.append("access", "members");
      const resp = await fetch("/albums", { method: "POST", body: form });
      return { ok: resp.ok, url: resp.url };
    `);
    record("a shared album can be created from the form's fields",
      created.ok && created.url.endsWith("/a/browser-shared"),
      JSON.stringify(created));

    await page.goto(`${base}/a/browser-shared`);

    // Upload one image to put in it, the way the uploader page does.
    const albumFile = await page.evaluate(`
      const token = document.querySelector('meta[name="csrf-token"]').content;
      const form = new FormData();
      form.append("csrf_token", token);
      form.append("visibility", "members");
      const bytes = Uint8Array.from(atob(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
      ), (c) => c.charCodeAt(0));
      form.append("files", new Blob([bytes], { type: "image/png" }), "raid.png");
      const resp = await fetch("/upload", {
        method: "POST", body: form, headers: { "HX-Request": "true" },
      });
      const html = await resp.text();
      const match = html.match(/id="file-([A-Za-z0-9]+)"/);
      return match ? match[1] : "";
    `);
    record("the album's first image uploaded", albumFile !== "");

    await page.goto(`${base}/a/browser-shared`);

    // The owner gets a settings disclosure, which is where sharing is changed.
    const settings = await page.evaluate(`
      const details = document.querySelector("details.album-settings");
      if (!details) return { open: false, hasAccess: false };
      details.querySelector("summary").click();
      ${untilInPage}
      await until(() => details.open, 3000);
      return {
        open: details.open,
        hasAccess: !!details.querySelector('select[name="access"]'),
        shared: details.querySelector('select[name="access"]').value,
      };
    `);
    record("the owner gets an album settings disclosure",
      settings.open && settings.hasAccess, JSON.stringify(settings));
    record("the disclosure shows the album is shared", settings.shared === "members",
      `access select said "${settings.shared}"`);

    // The gallery picker starts closed and lets us add the checked file.
    const candidate = await page.evaluate(`
      const picker = document.querySelector(".album-picker");
      if (!picker || picker.open) return "";
      picker.querySelector("summary").click();
      return picker.querySelector('#album-add input[name="files"]')?.value || "";
    `);
    record("the add form offers the upload as a candidate", candidate === albumFile,
      `offered "${candidate}", expected "${albumFile}"`);

    await page.evaluate(`
      const form = document.getElementById("album-add");
      form.querySelector('input[name="files"]').click();
      form.requestSubmit();
    `);
    await page.waitFor(`document.querySelector(".album-media #file-${albumFile}")`);

    const inAlbum = await page.evaluate(`
      const grid = document.querySelector(".album-media .grid");
      const ids = grid ? [...grid.querySelectorAll(".card")].map((c) => c.id) : [];
      const form = document.getElementById("album-add");
      const stillOffered = form
        ? [...form.querySelectorAll('input[name="files"]')].some((b) => b.value === "${albumFile}")
        : false;
      return { ids, stillOffered };
    `);
    record("the image is in the album's own grid",
      inAlbum.ids.includes("file-" + albumFile), JSON.stringify(inAlbum.ids));
    record("and is no longer offered as a candidate", inAlbum.stillOffered === false,
      JSON.stringify(inAlbum));

    await checkAlbumLayout(page, base, albumFile);
    record("the album grid and management affordances fit desktop and touch widths", true);

    await checkAlbumSlideshow(page, base, "browser-shared");
    record("the slideshow plays, pauses, steps and fits in both themes, with and without JavaScript, under the CSP", true);

    await checkShareLinks(page, base, "browser-shared");
    record("a share link is made, copied, opened and played without an account, and revoked; the owner turns links off and on; a member revokes all their links from Your share links", true);

    await seed(base, "viola", "viola@example.com");
    await signOut(page);
    await signIn(page, base, "viola", "/gallery");
    await checkViewer(page, base);
    record("the full-screen viewer swipes, zooms, pages past the grid, closes to the same tile and plays clips by touch and keyboard, for members and share link guests", true);
    await signOut(page);
    await signIn(page, base, "boss");

    await page.goto(`${base}/albums`);
    record("a shared album is badged as shared", await page.evaluate(`
      const cards = [...document.querySelectorAll(".album-card")];
      const card = cards.find((c) => c.textContent.includes("Browser Shared"));
      return !!card && card.textContent.includes("shared");
    `));

    await switchBrowserUser(page, base, "bob", "/albums");
    await checkSharedAlbumCard(page, base);
    record("shared album borders contain the member name and badges while both links work", true);
    await switchBrowserUser(page, base, "boss", "/admin/users");

    // --- roles ---
    await page.goto(`${base}/admin/users`);
    const role = await page.evaluate(`
      const rowFor = () => [...document.querySelectorAll("tr[data-search]")]
        .find((r) => r.dataset.search.includes("bob"));
      const row = rowFor();
      if (!row) return { error: "no row for bob" };
      const select = row.querySelector('select[name="role"]');
      if (!select) return { error: "no role picker" };
      select.value = "moderator";
      select.closest("form").querySelector('button[type="submit"]').click();
      ${untilInPage}
      await until(() => rowFor()?.textContent.includes("moderator"));
      const after = rowFor();
      return {
        badge: after.textContent.includes("moderator"),
        value: after.querySelector('select[name="role"]').value,
        chips: [...after.querySelectorAll(".badge")].map((b) => b.textContent.trim()),
      };
    `);
    record("the role picker changes a role over htmx",
      role.badge && role.value === "moderator", JSON.stringify(role));

    // --- invitations ---
    await page.goto(`${base}/admin/invites`);
    const invite = await page.evaluate(`
      const form = document.querySelector('#invites form[action="/admin/invites"]');
      if (!form) return { error: "no create form" };
      form.querySelector('input[name="label"]').value = "Browser guest";
      const before = document.querySelectorAll("#invites .invitation-record").length;
      form.querySelector('button[type="submit"]').click();
      ${untilInPage}
      await until(() => document.querySelector('#invites input[aria-label="Invitation code"]')
        && document.querySelectorAll("#invites .invitation-record").length > before);
      const reveal = document.querySelector('#invites input[aria-label="Invitation code"]');
      return {
        revealed: reveal ? reveal.value : "",
        warned: document.body.textContent.includes("cannot be shown again"),
        rows: document.querySelectorAll("#invites .invitation-record").length,
        before,
      };
    `);
    record("an invitation is revealed once",
      invite.revealed.startsWith("inv_") && invite.warned, JSON.stringify(invite));
    record("and it appears in the list", invite.rows === invite.before + 1,
      `${invite.before} rows, now ${invite.rows}`);

    // Reloading keeps the prefix, which is what makes a row identifiable, and
    // not the code.
    await page.goto(`${base}/admin/invites`);
    const prefix = invite.revealed.split("_")[1] || "";
    const listed = await page.evaluate(`
      const text = document.body.textContent;
      return {
        hasPrefix: text.includes(${JSON.stringify(prefix)}),
        hasCode: text.includes(${JSON.stringify(invite.revealed)}),
      };
    `);
    record("the list shows the prefix and not the code",
      listed.hasPrefix && !listed.hasCode, JSON.stringify(listed));
    await checkMemberInvitations(page, base);
    await checkJoinRequests(page, base);
    // --- reporting and moderation ---
    //
    // The whole loop, through a member's eyes first: only they see the report
    // control, since a moderator can simply remove the content.
    const reportTarget = await page.evaluate(`
      const token = document.querySelector('meta[name="csrf-token"]').content;
      const form = new FormData();
      form.append("csrf_token", token);
      form.append("visibility", "public");
      const bytes = Uint8Array.from(atob(
        "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
      ), (c) => c.charCodeAt(0));
      form.append("files", new Blob([bytes], { type: "image/png" }), "reportme.png");
      const resp = await fetch("/upload", {
        method: "POST", body: form, headers: { "HX-Request": "true" },
      });
      const html = await resp.text();
      const match = html.match(/id="file-([A-Za-z0-9]+)"/);
      return match ? match[1] : "";
    `);
    record("a public upload to report", reportTarget !== "");

    await signInBasic(page, base, "carol");
    await page.goto(`${base}/f/${reportTarget}`);
    const control = await page.evaluate(`
      const details = document.querySelector("details.report-form");
      if (!details) return { found: false };
      details.querySelector("summary").click();
      ${untilInPage}
      await until(() => details.open, 3000);
      return {
        found: true,
        open: details.open,
        action: details.querySelector("form").getAttribute("action"),
      };
    `);
    record("a member is offered the report control",
      control.found && control.open && control.action === "/reports", JSON.stringify(control));

    const reported = await page.evaluate(`
      const form = document.querySelector("details.report-form form");
      const body = new URLSearchParams();
      body.set("csrf_token", form.querySelector('input[name="csrf_token"]').value);
      body.set("target_kind", form.querySelector('input[name="target_kind"]').value);
      body.set("target_id", form.querySelector('input[name="target_id"]').value);
      body.set("reason", "abuse");
      body.set("note", "browser check");
      const resp = await fetch("/reports", {
        method: "POST", body,
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
      });
      return resp.ok;
    `);
    record("the report is accepted", reported === true);

    // Back to the administrator, who works the queue.
    await signInBasic(page, base, "boss");
    await page.goto(`${base}/moderation`);
    const queued = await page.evaluate(`
      return {
        note: document.body.textContent.includes("browser check"),
        reason: document.body.textContent.includes("Harassment or abuse"),
        badge: !!document.querySelector('a[href="/moderation"] .badge'),
      };
    `);
    record("the report reaches the queue with its reason and note",
      queued.note && queued.reason, JSON.stringify(queued));
    record("and the navigation badges it", queued.badge, JSON.stringify(queued));

    const dismissed = await page.evaluate(`
      const form = document.querySelector('.report form[action^="/moderation/reports/"]');
      if (!form) return false;
      const body = new URLSearchParams();
      body.set("csrf_token", form.querySelector('input[name="csrf_token"]').value);
      body.set("action", "dismiss");
      body.set("resolution", "fine, actually");
      const resp = await fetch(form.getAttribute("action"), {
        method: "POST", body,
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
      });
      return resp.ok;
    `);
    record("a moderator can dismiss a report", dismissed === true);

    await page.goto(`${base}/moderation`);
    record("the queue is empty afterwards", await page.evaluate(`
      return !document.body.textContent.includes("browser check");
    `));

    await page.goto(`${base}/moderation/log`);
    record("the decision is in the log with its reason", await page.evaluate(`
      const text = document.body.textContent;
      return text.includes("fine, actually") && text.includes("dismissed a report");
    `));

    // --- the guard on deleting your own account ---
    await page.goto(`${base}/settings/account`);

    const guard = await page.evaluate(`
      const form = document.querySelector('form[action="/settings/account/delete"]');
      if (!form) return { error: "the account page has no delete form" };

      // The password has to be filled in, or the browser's own required-field
      // validation blocks the submission and no submit event is ever fired,
      // which would make this check pass without testing anything.
      const password = form.querySelector('input[name="password"]');
      password.value = "hunter2hunter2";

      // Typing the wrong name must stop the submission before it leaves.
      const typed = form.querySelector('input[name="confirm"]');
      typed.value = "not-my-name";
      typed.dispatchEvent(new Event("input", { bubbles: true }));
      await new Promise((r) => setTimeout(r, 60));

      let prevented = null;
      form.addEventListener("submit", (e) => { prevented = e.defaultPrevented; });
      form.querySelector('button[type="submit"]').click();
      await new Promise((r) => setTimeout(r, 200));

      return { prevented, url: location.pathname };
    `);

    record("a mistyped username blocks account deletion", guard.prevented === true,
      JSON.stringify(guard));
    record("and the page does not navigate", guard.url === "/settings/account",
      `landed on ${guard.url}`);

    // The account is still there, which is the outcome that matters.
    await page.goto(`${base}/settings/account`);
    const stillThere = await page.evaluate(`
      return !!document.querySelector('form[action="/settings/account/delete"]');
    `);
    record("the account survived the blocked attempt", stillThere === true);

    record("no JavaScript errors during the interactions",
      !page.console.some((m) => m.level === "error"),
      page.console.filter((m) => m.level === "error").map((m) => m.text).join(" | "));
  } finally {
    if (page) page.socket.close();
    await stopProcess(browser);
    await stopProcess(server);
    await sleep(300);
    await rm(dataDir, { recursive: true, force: true });
  }

  console.log("");
  for (const { name, ok, detail } of results) {
    console.log(`  ${ok ? "PASS" : "FAIL"} ${name}${detail && !ok ? ` — ${detail}` : ""}`);
  }
  console.log(`\n${results.length - failures} passed, ${failures} failed`);
  return failures === 0 ? 0 : 1;
}

// seed registers an account over HTTP, the way the browser would.
// signInBasic signs in without assuming the account is an administrator, so a
// check can look at the instance through a member's eyes.
async function signInBasic(page, base, username) {
  await page.goto(`${base}/login`);
  await page.evaluate(`
    const match = document.cookie.match(/imvault_csrf=([^;]+)/);
    const body = new URLSearchParams({
      csrf_token: match[1],
      username: ${JSON.stringify(username)},
      password: "hunter2hunter2",
    });
    await fetch("/login", { method: "POST", body, redirect: "manual",
      headers: { "Content-Type": "application/x-www-form-urlencoded" } });
    return "";
  `);
  await page.goto(`${base}/gallery`);
  const ok = await page.evaluate(`return !document.querySelector('form[action="/login"]');`);
  if (!ok) throw new Error(`signing in as ${username} did not take`);
}

async function seed(base, username, email) {
  const jar = new Map();

  const request = async (path, options = {}) => {
    const headers = new Headers(options.headers || {});
    if (jar.size) {
      headers.set("Cookie", [...jar].map(([k, v]) => `${k}=${v}`).join("; "));
    }
    const res = await fetch(base + path, { ...options, headers, redirect: "manual" });

    for (const cookie of res.headers.getSetCookie?.() || []) {
      const [pair] = cookie.split(";");
      const index = pair.indexOf("=");
      jar.set(pair.slice(0, index), pair.slice(index + 1));
    }
    return res;
  };

  await request("/");
  const csrf = jar.get("imvault_csrf");

  const body = new URLSearchParams({
    csrf_token: csrf,
    username,
    password: "hunter2hunter2",
    email,
  });
  const res = await request("/register", {
    method: "POST",
    body,
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
  });
  if (res.status !== 303) {
    throw new Error(`seeding ${username} failed with ${res.status}`);
  }
  return jar;
}

// signIn logs the browser in by posting the form from the page, so the session
// cookie lands in the browser's own jar rather than being injected.
async function signIn(page, base, username, destination = "/admin/users") {
  await page.goto(`${base}/login`);
  const problem = await page.evaluate(`
    const match = document.cookie.match(/imvault_csrf=([^;]+)/);
    if (!match) return "no csrf cookie";
    const body = new URLSearchParams({
      csrf_token: match[1],
      username: ${JSON.stringify(username)},
      password: "hunter2hunter2",
    });
    // The status is unreadable here: redirect "manual" gives an opaque response
    // in a browser, where the spec reports 0. The Set-Cookie still lands, so
    // the check is made by where the next navigation ends up.
    await fetch("/login", {
      method: "POST",
      body,
      redirect: "manual",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
    });
    return "";
  `);
  if (problem) throw new Error(problem);

  await page.goto(`${base}${destination}`);
  const signedIn = await page.evaluate(`
    return !document.querySelector('form[action="/login"]')
      && document.querySelector(".comfy-account")?.textContent.includes(${JSON.stringify(username)});
  `);
  if (!signedIn) {
    const where = await page.evaluate(`return location.pathname + " " + (document.querySelector("main")?.textContent || "").replace(/\\s+/g, " ").slice(0, 300);`);
    throw new Error(`sign in as ${username} did not take; the browser is at ${where}`);
  }
}

async function switchBrowserUser(page, base, username, destination) {
  await page.evaluate(`
    await fetch("/logout", {
      method: "POST",
      body: new URLSearchParams({csrf_token: document.querySelector('meta[name="csrf-token"]').content}),
      redirect: "manual",
    });
  `);
  await signIn(page, base, username, destination);
}

async function checkMemberInvitations(page, base) {
  await page.goto(`${base}/admin/users`);
  await page.evaluate(`
    const row = [...document.querySelectorAll("tr[data-search]")].find(r => r.dataset.search.includes("bob"));
    row.querySelector('form[action$="/invites"] button').click();
  `);
  await page.waitFor(`
    [...document.querySelectorAll("tr[data-search]")].some(r => r.dataset.search.includes("bob") &&
      [...r.querySelectorAll(".badge")].some(b => b.textContent.trim() === "can invite"))
  `, 10000, "the member's invitation permission badge");
  record("Allow invites updates the member's permission over htmx", true);

  await switchBrowserUser(page, base, "bob", "/invites");
  record("a permitted member has an Invitations link and their own form", await page.evaluate(`
    return !!document.querySelector('.nav a[href="/invites"]') &&
      !!document.querySelector('#invites form[action="/invites"]') &&
      !document.querySelector('.nav a[href="/admin"]');
  `));
  await page.evaluate(`
    const form = document.querySelector('#invites form[action="/invites"]');
    form.elements.label.value = "Member guest";
    form.elements.expires_days.value = "7";
    form.querySelector('button[type="submit"]').click();
  `);
  await page.waitFor(`document.querySelector('#invites input[aria-label="Invitation link"]')?.value.includes('/register?invite=inv_')`, 10000, "the member's ready-to-send invitation link");
  record("a member creates an invitation and sees a shareable link", true);
  record("the member cannot see the administrator's invitation", await page.evaluate(`return !document.querySelector("#invites").textContent.includes("Browser guest");`));

  await page.evaluate(`document.querySelector('#invites form[action$="/revoke"] button').click();`);
  await page.waitFor(`document.querySelector("dialog.modal")?.open`, 5000, "the revoke confirmation");
  record("member revocation uses the shared confirmation dialog", page.dialogs.length === 0 && await page.evaluate(`return document.querySelector("dialog.modal").textContent.includes("Revoke this invitation?");`));
  await page.evaluate(`document.querySelector("dialog.modal .btn:not(.danger)").click();`);
  await page.waitFor(`!document.querySelector("dialog.modal").open`, 5000, "canceled confirmation");
  record("canceling leaves the member's invitation open", await page.evaluate(`return !!document.querySelector('#invites form[action$="/revoke"]');`));
  await page.evaluate(`document.querySelector('#invites form[action$="/revoke"] button').click();`);
  await page.waitFor(`document.querySelector("dialog.modal").open`, 5000, "the second confirmation");
  await page.evaluate(`document.querySelector("dialog.modal .danger").click();`);
  await page.waitFor(`document.querySelector("#invites")?.textContent.includes("revoked") && !document.querySelector('#invites form[action$="/revoke"]')`, 10000, "the member's revoked invitation");
  record("confirming revokes only the member's invitation over htmx", true);

  await switchBrowserUser(page, base, "boss", "/admin/users");
  await page.evaluate(`
    const row = [...document.querySelectorAll("tr[data-search]")].find(r => r.dataset.search.includes("bob"));
    row.querySelector('form[action$="/invites"] button').click();
  `);
  await page.waitFor(`
    [...document.querySelectorAll("tr[data-search]")].some(r => r.dataset.search.includes("bob") &&
      r.querySelector('form[action$="/invites"] input[name="can_invite"]').value === "1" &&
      ![...r.querySelectorAll(".badge")].some(b => b.textContent.trim() === "can invite"))
  `, 10000, "removed invitation permission");
  record("Remove invite access updates the account status over htmx", true);
}

// setSignupMode picks one of the four radio buttons under Instance settings
// and saves the form, as an administrator would.
async function setSignupMode(page, base, mode) {
  await page.goto(`${base}/admin/settings`);
  await page.evaluate(`
    const radio = document.querySelector('input[name="signup_mode"][value=${JSON.stringify(mode)}]');
    radio.checked = true;
    radio.form.requestSubmit();
  `);
  await page.waitFor(`location.pathname === "/admin/settings" &&
    document.querySelector('input[name="signup_mode"][value=${JSON.stringify(mode)}]')?.checked`, 10000, `sign-up mode ${mode}`);
}

// askToJoin fills the request form as a signed-out visitor.
async function askToJoin(page, base, username, message) {
  await page.goto(`${base}/join`);
  await page.evaluate(`
    const form = document.querySelector("form.comfy-join-form");
    form.elements.username.value = ${JSON.stringify(username)};
    form.elements.password.value = "hunter2hunter2";
    form.elements.confirm.value = "hunter2hunter2";
    form.elements.message.value = ${JSON.stringify(message)};
    form.requestSubmit();
  `);
  await page.waitFor(`location.pathname === "/join/waiting" &&
    document.body.textContent.includes("waiting for an owner to approve it")`, 10000, `the waiting page for ${username}`);
}

async function signOut(page) {
  await page.evaluate(`
    await fetch("/logout", {
      method: "POST",
      body: new URLSearchParams({csrf_token: document.querySelector('meta[name="csrf-token"]').content}),
      redirect: "manual",
    });
  `);
}

// decideRequest presses Approve or Decline beside a request in the queue.
async function decideRequest(page, base, username, decision) {
  await page.goto(`${base}/admin/requests`);
  await page.evaluate(`
    const row = [...document.querySelectorAll(".comfy-join-request")]
      .find(r => r.querySelector(".comfy-join-username").textContent === ${JSON.stringify(username)});
    row.querySelector('button[value=${JSON.stringify(decision)}]').click();
  `);
  const word = decision === "approve" ? "Approved" : "Declined";
  await page.waitFor(`location.pathname === "/admin/requests" &&
    document.body.textContent.includes(${JSON.stringify(word + " " + username)})`, 10000, `${decision} ${username}`);
}

async function checkJoinRequests(page, base) {
  await setSignupMode(page, base, "requests");
  record("an administrator chooses the requests mode with the radio buttons", true);

  await signOut(page);
  await askToJoin(page, base, "asker1", "Bob's cousin <b>Ana</b>");
  record("the request form sends a request and shows the waiting page", true);

  await page.goto(`${base}/gallery`);
  record("a pending account on a member page sees the waiting page", await page.evaluate(`
    return location.pathname === "/join/waiting" && !document.querySelector(".comfy-account");
  `));

  // Forget the ticket, then sign in with the password.
  await page.evaluate(`document.querySelector('form[action="/join/leave"] button').click();`);
  await page.waitFor(`location.pathname !== "/join/waiting"`, 10000, "leaving the waiting page");
  await page.goto(`${base}/login`);
  await page.evaluate(`
    const form = document.querySelector('form[action="/login"]');
    form.elements.username.value = "asker1";
    form.elements.password.value = "hunter2hunter2";
    form.requestSubmit();
  `);
  try {
    await page.waitFor(`location.pathname === "/join/waiting"`, 10000, "the waiting page after signing in");
  } catch (error) {
    const where = await page.evaluate(`return location.pathname + " " + document.querySelector("main")?.textContent.replace(/\\s+/g, " ").slice(0, 300);`);
    throw new Error(`${error.message}; the browser is at ${where}`);
  }
  record("signing in while pending shows the waiting page, not a session", await page.evaluate(`
    return document.body.textContent.includes("waiting for an owner") && !document.querySelector(".comfy-account");
  `));

  await signIn(page, base, "boss", "/gallery");
  record("the administrator sees the request count beside the Admin link", await page.evaluate(`
    const link = document.querySelector('a[href="/admin/requests"] .comfy-join-badge');
    return !!link && link.textContent.includes("1");
  `));
  await page.goto(`${base}/admin/requests`);
  record("the queue shows the message as plain text", await page.evaluate(`
    const row = document.querySelector(".comfy-join-request");
    return row.querySelector(".comfy-join-message").textContent === "Bob's cousin <b>Ana</b>" && !row.querySelector(".comfy-join-message b");
  `));
  await decideRequest(page, base, "asker1", "approve");
  record("approving a request answers with a notice", true);

  // The limits form.
  await page.evaluate(`
    const form = document.querySelector('form[action="/admin/requests/limits"]');
    form.elements.waiting_limit.value = "20";
    form.elements.hourly_limit.value = "10";
    form.requestSubmit();
  `);
  await page.waitFor(`location.pathname === "/admin/requests" && document.body.textContent.includes("Limits saved.")`, 10000, "saved limits");
  await page.goto(`${base}/admin/requests`);
  record("the limits form saves both limits", await page.evaluate(`
    const form = document.querySelector('form[action="/admin/requests/limits"]');
    return form.elements.waiting_limit.value === "20" && form.elements.hourly_limit.value === "10";
  `));

  // A second request, declined.
  await signOut(page);
  await askToJoin(page, base, "asker2", "");
  await signIn(page, base, "boss", "/admin/requests");
  await decideRequest(page, base, "asker2", "decline");
  record("declining deletes the request", await page.evaluate(`
    return !document.querySelector(".comfy-join-request") && !document.querySelector(".comfy-join-badge");
  `));
  await page.goto(`${base}/admin/users`);
  record("the approved member's admin entry records how they joined", await page.evaluate(`
    const row = [...document.querySelectorAll("tr[data-search]")].find(r => r.dataset.search.includes("asker1"));
    return !!row && row.textContent.includes("Joined by request") &&
      ![...document.querySelectorAll("tr[data-search]")].some(r => r.dataset.search.includes("asker2"));
  `));

  // The approved member uses the app.
  await switchBrowserUser(page, base, "asker1", "/gallery");
  record("the approved member signs in and uses the app", await page.evaluate(`
    return location.pathname === "/gallery" && !!document.querySelector('a[href="/upload"]');
  `));

  await switchBrowserUser(page, base, "boss", "/admin/settings");
  await setSignupMode(page, base, "open");
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  process.exit(await main());
}

export { findBrowser };
