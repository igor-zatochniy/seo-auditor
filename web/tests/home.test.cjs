const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const source = fs.readFileSync(path.join(__dirname, "../static/home.js"), "utf8");
const example = vm.runInNewContext(`(${source.match(/const EXAMPLE = (\{[\s\S]*?\n {2}\});/)[1]})`);

test("the example on the first screen adds up to its score", () => {
  const all = example.fixes.flatMap(fix => [...fix.own]);
  assert.equal(new Set(all).size, all.length, "a page shows one problem");
  for (const fix of example.fixes) assert.ok(fix.title.includes(` ${fix.own.length} сторін`), fix.title);
  for (const page of [...all, ...example.links.flat()]) assert.ok(page >= 0 && page < example.pages);
  const lost = example.fixes.reduce((sum, fix) => sum + fix.weight * fix.own.length / example.pages, 0);
  assert.equal(Math.round(100 - lost), 88);
});
