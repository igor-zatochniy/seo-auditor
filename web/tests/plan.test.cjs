"use strict";
const test = require("node:test"), assert = require("node:assert/strict");
const plan = require("../static/plan.js");

const issue = (id, points, extra = {}) => ({id, key: id, act: "Дія " + id, why: "Бо", fix: "Зробіть", want: "добре", points, priority: "medium", count: 1, pages: 1, rows: [], targets: [], main: false, ...extra});

test("the forecast is the score of what is left", () => {
  const issues = [issue("a", 10), issue("b", 5.5), issue("c", 0.04)];
  assert.equal(plan.forecast(issues, []), 100 - 15.54);
  assert.deepEqual([0, 84.4, 84.6, 99.6, 99.999, 100].map(value => plan.whole(value)), [0, 84, 85, 99, 99, 100]);
  assert.equal(plan.forecast(issues, ["a", "b", "c"]), 100);
  assert.equal(plan.forecast([issue("a", 80), issue("b", 60)], []), 0);
  assert.deepEqual(["a", "b", "c"].map(id => plan.gain(issues.find(item => item.id === id).points)), ["+10", "+5,5", "<0,1"]);
  assert.equal(plan.gain(0), "");
});

test("presets skip findings that only ask about the intent", () => {
  const issues = [issue("template", 5, {once: "template", main: true}), issue("high", 1, {priority: "high", main: true}), issue("low", 1, {priority: "low", once: "setting"}), issue("noindex-low", 0, {priority: "low", review: true})];
  assert.deepEqual(plan.presets(issues).map(item => [item.id, item.ids, item.label]), [["quick", ["template"], "1 швидка"], ["main", ["template", "high"], "2 головні"], ["all", ["template", "high", "low"], "Усі 3"]]);
  assert.deepEqual(plan.presets([issue("one", 1, {priority: "high", main: true})]).map(item => item.label), ["1 головна"]);
  assert.deepEqual(plan.presets([issue("x", 0, {review: true})]), []);
});

test("the map keeps every page and shows the worst problem of a square", () => {
  const pages = (n, from) => Array.from({length: n}, (_, i) => [from + i, "/p" + i, 200, 1]);
  const small = plan.tiles([{name: "/", pages: pages(30, 1)}]);
  assert.deepEqual([small.size, small.cols, small.rows[0].tiles.length], [1, 13, 30]);
  const large = plan.tiles([{name: "/a/", pages: pages(5000, 1)}, {name: "/b/", pages: pages(3, 9000)}]);
  assert.equal(large.rows.flatMap(row => row.tiles.flat()).length, 5003);
  assert.ok(large.rows.flatMap(row => row.tiles).length <= 262);
  const issues = [issue("m", 1, {targets: [1, 2]}), issue("h", 1, {priority: "high", targets: [2]}), issue("r", 0, {priority: "critical", review: true, targets: [3]})];
  const levels = plan.worst(issues);
  assert.deepEqual([[1], [2], [3], [1, 2, 3]].map(ids => plan.tileTone(ids.map(id => [id]), levels)), [{tone: "medium", share: 1}, {tone: "high", share: 1}, {tone: "good", share: 1}, {tone: "high", share: 1 / 3}]);
  assert.equal(plan.tileTone([[2]], plan.worst(issues, ["h"])).tone, "medium");
  const template = issue("file", 10, {priority: "high", site: true, once: "template", share: 1, targets: [1]});
  assert.deepEqual([...plan.worst([template], [], [1, 2])], [[1, "high"], [2, "high"]]);
});

test("only the changed pages are checked when that is enough", () => {
  const overview = {checked: 100, issues: [issue("local", 1, {local: true, targets: [1, 2, 3]}), issue("other", 1, {local: true, targets: [3, 4]}), issue("graph", 1, {targets: [5]}), issue("wide", 1, {local: true, targets: Array.from({length: 60}, (_, i) => i)})]};
  assert.deepEqual(plan.recheckScope(overview, ["local", "other"]), {quick: true, pages: 4});
  for (const ids of [["local", "graph"], ["wide"], ["missing"], []]) assert.equal(plan.recheckScope(overview, ids).quick, false);
});

test("a task tells the worker what is wrong, what to do and where", () => {
  const rows = Array.from({length: 30}, (_, i) => ({url: `https://shop.test/%D1%87%D0%B0%D0%B9/${i}`, http: "404", found: "Посилань зі сторінок: 3"}));
  const text = plan.task("shop.test", [issue("broken_links", 2, {act: "Прибрати посилання", count: 30, rows}), issue("title_missing", 1, {now: "<title> порожній", rows: [{url: "https://shop.test/a"}]})], {title_missing: "Спитати маркетолога"});
  for (const part of ["Правки для сайту shop.test", "1. Прибрати посилання", "Зараз: /чай/0 → 404", "та ще 10", "2. Дія title_missing", "Зараз: <title> порожній", "Нотатка: Спитати маркетолога", "- https://shop.test/a"]) assert.ok(text.includes(part), part);
  assert.equal(plan.firstLine({key: "sitemap_errors", rows: [{url: "https://shop.test/x", found: "Закрита від індексації\nдеталі"}]}), "/x: закрита від індексації");
  const twin = {url: "http://www.shop.test/", http: "200", found: "Основна версія: https://www.shop.test\nСторінка відкривається без редиректу.\n• http://www.shop.test/ (200)"};
  assert.equal(plan.firstLine({key: "host_variants", rows: [twin]}), "http://www.shop.test/ → 200");
  assert.equal(plan.firstLine({key: "host_variants", rows: [{...twin, http: ""}]}), "http://www.shop.test/: Сторінка відкривається без редиректу.");
});

test("addresses can be pasted without https and as a list", () => {
  assert.deepEqual(plan.parseAddresses("example.com"), {good: ["https://example.com/"], bad: []});
  assert.deepEqual(plan.parseAddresses("http://a.test/x#y\nb.test:8080/z, b.test:8080/z ; слово").good, ["http://a.test/x", "https://b.test:8080/z"]);
  for (const text of ["слово", "ftp://a.test", "https://user:pass@a.test/", "javascript:alert(1)"]) assert.equal(plan.parseAddresses(text).good.length, 0, text);
  assert.deepEqual(plan.parseAddresses("чай.укр").good, ["https://xn--80as4b.xn--j1amh/"]);
});
