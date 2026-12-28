// SPDX-License-Identifier: AGPL-3.0-or-later
(function () {
  "use strict";

  function batchesFor(files, maxFiles, maxBytes) {
    const batches = [];
    let batch = [];
    let bytes = 0;
    for (const file of files) {
      if (batch.length && (batch.length >= maxFiles || bytes + file.size > maxBytes)) {
        batches.push(batch);
        batch = [];
        bytes = 0;
      }
      batch.push(file);
      bytes += file.size;
    }
    if (batch.length) batches.push(batch);
    return batches;
  }

  function reviewRows(files, hashes, library) {
    const seen = new Set();
    return files.map((file, index) => {
      const hash = hashes[index];
      const status = !hash ? "Could not check for duplicates" :
        library.has(hash) ? "Already in your library" :
        seen.has(hash) ? "Duplicate within this selection" : "New file";
      if (hash) seen.add(hash);
      return {name: file.name, status};
    });
  }

  // One random key for each chosen file, the same every time it is sent, so
  // the server can tell a resend from a second copy.
  function uploadKeys(random) {
    const keys = new WeakMap();
    return files => Array.from(files, file => {
      if (!keys.has(file)) {
        keys.set(file, Array.from(random(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join(""));
      }
      return keys.get(file);
    });
  }

  if (typeof module !== "undefined") module.exports = { batchesFor, reviewRows, uploadKeys };
  if (typeof document === "undefined" || !window.htmx || typeof DataTransfer === "undefined") return;

  const form = document.querySelector("#upload-form[data-batch-files]");
  if (!form) return;
  const input = document.getElementById("file-input");
  const results = document.getElementById("results");
  const status = document.getElementById("upload-batch-status");
  const maxFiles = Number(form.dataset.batchFiles);
  const maxBytes = Number(form.dataset.batchBytes);
  const keysFor = uploadKeys(bytes => window.crypto.getRandomValues(bytes));
  // A small selection goes through htmx.
  form.addEventListener("htmx:configRequest", event => {
    if (input.files.length) event.detail.parameters.upload_key = keysFor(input.files);
  });
  let uploading = false;
  let paused = null;
  const reviewButton = document.getElementById("review-upload");
  if (reviewButton && window.crypto?.subtle) {
    const review = document.getElementById("upload-review");
    const summary = document.getElementById("upload-review-summary");
    const list = document.getElementById("upload-review-files");
    let generation = 0;
    reviewButton.hidden = false;
    form.addEventListener("change", () => {
      generation++;
      review.hidden = true;
    });
    reviewButton.addEventListener("click", async () => {
      const started = ++generation;
      const files = Array.from(input.files);
      review.hidden = false;
      list.replaceChildren();
      summary.textContent = files.length ? "Checking selected files…" : "Choose files to review.";
      if (!files.length) return;
      const csrf = form.elements.csrf_token.value;
      const album = form.querySelector('[name="album_id"]');
      const visibility = form.querySelector('[name="visibility"]:checked');
      const destination = album?.value ? album.selectedOptions[0].textContent : "No album";
      const audience = visibility?.labels[0]?.querySelector("strong")?.textContent || "Default visibility";
      const library = new Set();
      const hashes = [];
      try {
        for (const file of files) {
          if (started !== generation || uploading) return;
          if (file.size > 128 * 1024 * 1024) {
            hashes.push("");
            continue;
          }
          const hash = new Uint8Array(await window.crypto.subtle.digest("SHA-256", await file.arrayBuffer()));
          hashes.push(Array.from(hash, byte => byte.toString(16).padStart(2, "0")).join(""));
        }
        const unique = Array.from(new Set(hashes.filter(Boolean)));
        for (let index = 0; index < unique.length; index += 100) {
          if (started !== generation || uploading) return;
          const parameters = new URLSearchParams({csrf_token: csrf});
          for (const hash of unique.slice(index, index + 100)) parameters.append("sha256", hash);
          const response = await fetch("/upload/review", {method: "POST", body: parameters});
          if (!response.ok || response.redirected) throw new Error("Review failed");
          const {duplicates} = await response.json();
          for (const hash of duplicates) library.add(hash);
        }
        if (started !== generation || uploading) return;
        summary.textContent = `${files.length} selected. Album: ${destination}. Visibility: ${audience}.`;
        for (const {name, status} of reviewRows(files, hashes, library)) {
          const row = document.createElement("li");
          row.textContent = `${name} · ${status}`;
          list.append(row);
        }
      } catch {
        if (started === generation) summary.textContent = "Could not check for duplicates. You can still upload the selected files.";
      }
    });
  }

  form.addEventListener("submit", function (event) {
    if (uploading) {
      event.preventDefault();
      event.stopImmediatePropagation();
      return;
    }
    const files = Array.from(input.files);
    const resume = paused && paused.files.length === files.length && paused.files.every((file, index) => file === files[index]);
    const batches = batchesFor(files, maxFiles, maxBytes);
    if (!resume) {
      paused = null;
      if (batches.length <= 1) {
        status.hidden = true;
        return;
      }
    }
    event.preventDefault();
    event.stopImmediatePropagation();
    upload(batches);
  }, true);

  // fetch reports a lost connection as a TypeError in the browser's words.
  function pauseReason(error) {
    return error instanceof TypeError ? "The connection dropped. Press Upload to continue; nothing is saved twice." : error.message;
  }

  async function upload(batches) {
    const data = new FormData(form);
    data.delete("files");
    const submit = form.querySelector('button[type="submit"]');
    uploading = true;
    input.disabled = submit.disabled = true;
    if (!paused) results.replaceChildren();
    status.hidden = false;
    let {saved, skipped, failed} = paused || {saved: 0, skipped: 0, failed: 0};
    let completed = 0;
    try {
      for (const batch of batches) {
        status.textContent = `Uploading batch ${completed + 1} of ${batches.length}…`;
        data.delete("files");
        for (const file of batch) data.append("files", file);
        data.delete("upload_key");
        for (const key of keysFor(batch)) data.append("upload_key", key);
        const response = await fetch(form.action, {
          method: "POST", body: data, headers: { "HX-Request": "true" },
        });
        const html = await response.text();
        const parsed = new DOMParser().parseFromString(html, "text/html").body;
        const result = parsed.querySelector(".upload-result[data-saved]");
        if (!response.ok || response.redirected || !result) {
          if (!response.redirected && result) window.htmx.swap(results, result.outerHTML, {swapStyle: "beforeend"});
          const retry = response.headers.get("Retry-After");
          throw new Error(retry ? `Try again in ${retry} seconds.` :
            "Review the gallery or choose Skip files already in your library before retrying.");
        }
        window.htmx.swap(results, result.outerHTML, {swapStyle: "beforeend"});
        saved += Number(result.dataset.saved);
        skipped += Number(result.dataset.skipped);
        failed += Number(result.dataset.failed);
        completed++;
      }
      status.textContent = `${saved} uploaded, ${skipped} already in your library, ${failed} failed.`;
    } catch (error) {
      status.textContent = `Paused after ${completed} of ${batches.length} batches. ${saved} uploaded, ${skipped} skipped, ${failed} failed. ${pauseReason(error)}`;
    } finally {
      const pending = new DataTransfer();
      for (const batch of batches.slice(completed)) {
        for (const file of batch) pending.items.add(file);
      }
      input.files = pending.files;
      paused = completed < batches.length ? {files: Array.from(input.files), saved, skipped, failed} : null;
      input.disabled = submit.disabled = false;
      input.dispatchEvent(new Event("change", {bubbles: true}));
      uploading = false;
    }
  }
})();
