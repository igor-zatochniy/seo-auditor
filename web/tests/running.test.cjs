const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const source = fs.readFileSync(path.join(__dirname, "../static/running.js"), "utf8");
const form = (n, one, few, many) => n % 10 === 1 && n % 100 !== 11 ? one : n % 10 > 1 && n % 10 < 5 && (n % 100 < 12 || n % 100 > 14) ? few : many;
const window = { seo: { number: String, form, count: (n, ...words) => `${n} ${form(n, ...words)}` } };
vm.runInNewContext(source, { window });
const { boardSize, groupCounts, pageLabel, clock } = window.seoRunning;
const plain = value => JSON.parse(JSON.stringify(value));

test("the board grows with a reserve and becomes exact after the crawl", () => {
  assert.equal(boardSize(0, 0, 1, false), 64);
  assert.equal(boardSize(0, 0, 99, false), 99);
  assert.equal(boardSize(99, 40, 57, false), 99, "a shorter queue keeps cubes in their places");
  assert.equal(boardSize(99, 40, 60, false), 129, "a new page does not rebuild the board every second");
  assert.equal(boardSize(129, 98, 0, true), 98);
  assert.equal(boardSize(500, 450, 4000, false), 600);
  assert.equal(boardSize(0, 5, 0, true), 5);
});

test("the legend counts shown cubes and takes totals from the server for a large site", () => {
  const live = { tiles: [0, 1, 2, 2, 3, 9, 9, 9], levels: [1, 1, 2, 1, 3], checked: 8 };
  assert.deepEqual(plain(groupCounts(live, 8, 5)), [3, 1, 2, 2, 5]);
  assert.deepEqual(plain(groupCounts(live, 3, 5)), [0, 0, 1, 2, 10], "pages on their way are still in the queue");
  assert.deepEqual(plain(groupCounts({ ...live, levels: [2, 9, 40, 0, 849], checked: 900 }, 8, 0)), [849, 0, 40, 11, 0]);
});

test("a cube names its page and the most serious problem", () => {
  const found = [{ title: "Немає H1", priority: "medium", mark: 1 }, { title: "Сторінка повертає 4xx", priority: "high", mark: 2 }, { title: "Повільна відповідь", priority: "medium", mark: 4 }, { title: "Биті файли", priority: "high" }];
  assert.equal(pageLabel("/blog", 0, found), "/blog\nБез помилок");
  assert.equal(pageLabel("/blog", 1, found), "/blog\nНемає H1");
  assert.equal(pageLabel("/blog", 7, found), "/blog\nСторінка повертає 4xx і ще 2");
});

test("duration is readable for short and long audits", () => {
  assert.equal(clock(7.9), "00:07");
  assert.equal(clock(754), "12:34");
  assert.equal(clock(3725), "1:02:05");
  assert.equal(clock(-3), "00:00", "the server clock may be ahead");
});
