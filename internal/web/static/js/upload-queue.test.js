// SPDX-License-Identifier: AGPL-3.0-or-later
const assert = require("node:assert/strict");
const { test } = require("node:test");
const { batchesFor, reviewRows } = require("./upload-queue.js");

test("review distinguishes library matches, repeated files, and unchecked files", () => {
  const files = ["<private>", "a", "copy", "huge"].map(name => ({name}));
  assert.deepEqual(reviewRows(files, ["old", "new", "new", ""], new Set(["old"])), [
    {name: "<private>", status: "Already in your library"},
    {name: "a", status: "New file"},
    {name: "copy", status: "Duplicate within this selection"},
    {name: "huge", status: "Could not check for duplicates"},
  ]);
});

test("queue batches preserve order and bound each request", () => {
  for (let count = 0; count < 100; count++) {
    const files = Array.from({length: count}, (_, i) => ({name: String(i), size: (i % 10) + 1}));
    const batches = batchesFor(files, 20, 41);
    assert.deepEqual(batches.flat(), files);
    for (const batch of batches) {
      assert.ok(batch.length > 0 && batch.length <= 20);
      assert.ok(batch.reduce((sum, file) => sum + file.size, 0) <= 41);
    }
  }
});

test("a large file goes through the normal server checks on its own", () => {
  const little = {size: 1}, large = {size: 1025};
  assert.deepEqual(batchesFor([little, large, little], 20, 1024), [[little], [large], [little]]);
  assert.equal(batchesFor(Array(21).fill(little), 20, 1024).length, 2);
});

test("a chosen file keeps its key, and choosing it again makes a new one", () => {
  const { uploadKeys } = require("./upload-queue.js");
  const keysFor = uploadKeys(bytes => require("node:crypto").webcrypto.getRandomValues(bytes));
  const files = [{name: "a"}, {name: "a"}];
  const first = keysFor(files);
  assert.deepEqual(keysFor([files[1], files[0]]), [first[1], first[0]]);
  assert.equal(new Set([...first, ...keysFor([{name: "a"}])]).size, 3);
  for (const key of first) assert.match(key, /^[0-9a-f]{32}$/);
});
