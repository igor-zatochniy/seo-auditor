"use strict";
const test = require("node:test"), assert = require("node:assert/strict");
const plan = require("../static/plan.js");

const issue = (id, points, extra = {}) => ({id, key: id, act: "Дія " + id, why: "Бо", fix: "Зробіть", want: "добре", points, priority: "medium", count: 1, pages: 1, rows: [], targets: [], title: "Проблема " + id, share: 0, ...extra});

test("the forecast is the score of what is left", () => {
  const issues = [issue("a", 10), issue("b", 5.5), issue("c", 0.04)];
  assert.equal(plan.forecast(issues, []), 100 - 15.54);
  assert.deepEqual([0, 84.4, 84.6, 99.6, 99.999, 100].map(value => plan.whole(value)), [0, 84, 85, 99, 99, 100]);
  assert.equal(plan.forecast(issues, ["a", "b", "c"]), 100);
  assert.equal(plan.forecast([issue("a", 80), issue("b", 60)], []), 0);
  assert.deepEqual(["a", "b", "c"].map(id => plan.gain(issues.find(item => item.id === id).points)), ["+10", "+5,5", "<0,1"]);
  assert.equal(plan.gain(0), "");
});

const plans = states => new Map(Object.entries(states).map(([id, state]) => [id, typeof state === "string" ? {id, state, changed_at: "2026-11-02T10:00:00Z"} : {id, ...state}]));
const names = groups => Object.fromEntries(Object.entries(groups).filter(([, items]) => items.length).map(([key, items]) => [key, items.map(item => item.id)]));

test("the plan starts with what matters and folds the rest", () => {
  const issues = [issue("sitemap", 7, {priority: "critical"}), issue("chain", 0.4, {priority: "high"}), issue("viewport", 5), issue("wide", 1.5, {priority: "low", count: 300, pages: 300}), issue("alt", 0.3), issue("tiny", 0.04), issue("noindex-low", 0, {key: "noindex", priority: "low", review: true})];
  const board = plan.board({issues});
  assert.deepEqual(names(board.groups), {hot: ["sitemap", "viewport"], spot: ["chain"], best: ["wide"], small: ["alt", "tiny"], review: ["noindex-review"]});
  assert.deepEqual(plan.starters(board.groups), ["sitemap", "viewport", "chain", "wide"]);
  assert.deepEqual(plan.order(board.groups).length, 6);
  // Багато сторінок або багато балів роблять важливу проблему серйозною, поодинокий випадок лишається точковим.
  assert.deepEqual(names(plan.board({issues: [issue("many", 0.5, {priority: "high", pages: 10}), issue("few", 0.5, {priority: "high", pages: 9})]}).groups), {hot: ["many"], spot: ["few"]});
  const {title, about} = plan.headline({now: 86, after: 99.9, picked: plan.order(board.groups).slice(0, 4), groups: board.groups});
  assert.deepEqual([title, about], ["4 правки піднімуть оцінку з 86 до 99", "Це 98% можливих балів. Решта дрібниці."]);
  assert.equal(plan.headline({now: 86, after: 86, picked: [], groups: board.groups}).title, "Виберіть, що виправите");
  assert.equal(plan.headline({now: 60, working: 80, after: 90, picked: board.groups.hot.slice(0, 1), groups: board.groups}).title, "Ще 1 правка підніме оцінку з 80 до 90");
  assert.equal(plan.headline({now: 98, after: 99.8, partial: true, picked: [...board.groups.spot, ...board.groups.best], groups: {...board.groups, hot: []}}).title, "2 правки піднімуть оцінку з 98 до 99");
  const calm = plan.board({issues: [issue("wide", 1.5), issue("alt", 0.3, {priority: "low"})]});
  assert.deepEqual(plan.headline({now: 98, after: 99.8, picked: calm.groups.best, groups: calm.groups}), {title: "Сайт у порядку", about: "2 правки піднімуть оцінку з 98 до 99."});
});

test("a page that Google or a visitor cannot open comes before mass trifles", () => {
  const board = list => names(plan.board({issues: list}).groups);
  const noindex = issue("noindex", 1.3, {priority: "high", hidden: true, kinds: {category: 1}}), headers = issue("security_headers", 1.6, {priority: "low"}), alt = issue("alt", 0.6, {priority: "low", count: 90, pages: 90});
  const titles = issue("title_missing", 3, {priority: "high", count: 40, pages: 40}), products = issue("canonical_wrong", 0.4, {priority: "high", hidden: true, count: 4, pages: 4});
  assert.deepEqual(board([headers, alt, titles, noindex, products]), {hot: ["noindex", "canonical_wrong", "title_missing"], best: ["alt"], small: ["security_headers"]});
  // Категорія без title важлива, але пошук її бачить, тому закритий товар стоїть вище.
  assert.deepEqual(board([{...noindex, kinds: undefined, points: 0.1}, titles, {...titles, id: "h1", key: "h1", count: 1, pages: 1, points: 0.2, kinds: {category: 1}}]), {hot: ["noindex", "title_missing", "h1"]});
  assert.deepEqual([noindex, {...products, kinds: {home: 1, category: 2}}, {...products, kinds: {service: 2}}, products, {...titles, once: "template", kinds: {category: 3}}].map(plan.where), ["1 сторінка, категорія", "4 сторінки, з них головна і 2 категорії", "4 сторінки, з них 2 послуги", "4 сторінки", "40 сторінок, шаблон"]);
  // Помилка сервера на одній сторінці й биті посилання йдуть перед дорогим покращенням, а сайт без них лишається «в порядку».
  const error = issue("http_5xx", 0.1, {priority: "critical", hidden: true, count: 1, pages: 1}), links = issue("broken_links", 0.2, {priority: "high", count: 3, pages: 3});
  assert.deepEqual(board([issue("viewport", 5), alt, links, error]), {hot: ["broken_links", "http_5xx", "viewport"], best: ["alt"]});
  const fine = plan.board({issues: [links, alt]}).groups;
  assert.equal(plan.headline({now: 99, after: 100, picked: fine.hot, groups: fine}).title, "Сайт у порядку");
  const merged = plan.merge([noindex, {...noindex, id: "noindex-medium", priority: "medium", hidden: false, kinds: {category: 2, home: 1}}])[0];
  assert.deepEqual([merged.kinds, merged.hidden], [{category: 3, home: 1}, true]);
});

// Ті самі приклади перевіряє Go: PDF і HTML мають показувати план у тому порядку, що й екран.
test("the screen and the files share one order of fixes", () => {
  for (const sample of require("./plan-order.json")) {
    const ignored = plans(Object.fromEntries((sample.ignored || []).map(id => [id, "ignored"])));
    const {groups} = plan.board({issues: sample.issues, plan: ignored}), fixes = plan.order(groups);
    assert.deepEqual(fixes.map(item => item.id), sample.order, sample.name);
    assert.equal(plan.starters(groups).length, sample.starters, sample.name);
    assert.deepEqual(groups.review.map(item => item.id), sample.reviews || [], sample.name);
    for (const [id, text] of Object.entries(sample.where || {})) assert.equal(plan.where(fixes.find(item => item.id === id)).replaceAll("\u00a0", " "), text, sample.name);
  }
});

test("one check with two levels is one fix, and an intent question stays apart", () => {
  const issues = [issue("chain-high", 1, {key: "chain", priority: "high", count: 5, pages: 0, rows: [{url: "/b"}], act: "Скоротити"}), issue("chain", 2, {priority: "critical", count: 2, pages: 0, rows: [{url: "/a"}], act: "Скоротити"}),
    issue("noindex", 4, {priority: "high", targets: [1, 2], pages: 2}), issue("noindex-low", 0, {key: "noindex", priority: "low", review: true})];
  const items = plan.merge(issues), chain = items.find(item => item.id === "chain");
  assert.deepEqual(items.map(item => item.id), ["noindex", "chain", "noindex-review"]);
  assert.deepEqual([chain.ids, chain.priority, chain.count, chain.points, chain.rows.map(row => row.url)], [["chain-high", "chain"], "critical", 7, 3, ["/a", "/b"]]);
  assert.equal(plan.board({issues, plan: plans({"chain-high": "todo"})}).working[0].id, "chain");
});

const gone = {count: 14, issues: ["broken_links", "sitemap_errors"], sitemap: true, linked: 3, rows: [{page: 1, url: "https://shop.test/a", http: "404"}]};
test("what is new since the previous audit comes first as one fix", () => {
  const issues = [issue("broken_links", 0.2, {priority: "high", count: 14}), issue("sitemap_errors", 0.1, {priority: "critical", count: 15}), issue("title_missing", 1, {priority: "high", count: 5, title: "Немає title"}), issue("viewport", 5)];
  const since = {fresh: {broken_links: 14, sitemap_errors: 14, title_missing: 2}, gone, closed: 68}, board = plan.board({issues, since, started: "2026-12-01T10:00:00Z"});
  assert.deepEqual(names(board.groups), {fresh: ["gone", "title_missing"], hot: ["viewport"]});
  assert.deepEqual(plan.starters(board.groups), ["gone", "title_missing"]);
  const [lost, title] = board.groups.fresh;
  assert.deepEqual([lost.ids, lost.act, plan.where(lost), plan.where(title)], [["broken_links", "sitemap_errors"], "Повернути 14 сторінок або поставити 301", "14 сторінок", "нових 2 із 5"]);
  assert.equal(lost.why, "Минулого разу вони відкривалися, а тепер відповідають 404. Вони є в sitemap, і на них ведуть посилання.");
  assert.deepEqual(plan.headline({now: 90, after: 91, picked: board.groups.fresh, groups: board.groups, since, date: "01.12.2026"}), {title: "14 сторінок перестали відкриватися", about: "Порівняно з аудитом 01.12.2026. Закрито 68 зауважень."});
  assert.equal(plan.headline({now: 90, after: 91, picked: [], groups: {...board.groups, fresh: [title]}, since: {closed: 0}, date: "01.12.2026"}).title, "Нове: немає title");
  // У роботі це теж одна правка, а не дві.
  const working = plan.board({issues, since, plan: plans({broken_links: "todo", sitemap_errors: "fixed", viewport: "todo"}), started: "2026-12-01T10:00:00Z"});
  assert.deepEqual([working.working.map(item => item.id), names(working.groups)], [["gone", "viewport"], {fresh: ["title_missing"]}]);
});

test("a dismissed finding stays away until something new appears in it", () => {
  const issues = [issue("title_missing", 1, {priority: "high", count: 5}), issue("noindex-low", 0, {key: "noindex", priority: "low", review: true})], said = plans({title_missing: "ignored", "noindex-low": "ignored"});
  assert.deepEqual(names(plan.board({issues, plan: said, started: "2026-12-01T10:00:00Z"}).groups), {off: ["title_missing", "noindex-review"]});
  const since = {fresh: {title_missing: 1}, closed: 0};
  assert.deepEqual(names(plan.board({issues, plan: said, since, started: "2026-12-01T10:00:00Z"}).groups), {fresh: ["title_missing"], off: ["noindex-review"]});
  assert.deepEqual(names(plan.board({issues, plan: said, since, started: "2026-11-01T10:00:00Z"}).groups), {off: ["title_missing", "noindex-review"]});
  assert.deepEqual(names(plan.board({issues, plan: plans({title_missing: "confirmed"})}).groups), {spot: ["title_missing"], review: ["noindex-review"]});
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
  const template = plan.task("shop.test", [issue("title_wide", 1, {snippet: {template: true, tails: [{text: "| Купити в Києві", pages: 21}]}})]);
  assert.ok(template.includes("Однаковий кінець:\n- | Купити в Києві (21 сторінка)"), template);
  assert.equal(plan.firstLine({key: "security_headers", rows: [{url: "/", found: "Немає HSTS — захист\nдеталі"}, {url: "/", found: "Немає CSP — інше"}]}), "Немає HSTS, CSP");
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

test("the value of pages gives the plan a second order and leaves the first one as it was", () => {
  const issues = [issue("description", 2, {count: 200, pages: 200}), issue("noindex", 0.1, {priority: "high"}), issue("headers", 0.6, {priority: "low", site: true}), issue("h1", 0.4), issue("noindex-low", 0, {key: "noindex", priority: "low", review: true}), issue("broken_links", 0.2, {priority: "high"})];
  const values = {basis: "money", currency: "USD", total: 1000, issues: {description: {value: 10, points: 0.05, place: 5}, noindex: {value: 400, points: 20, place: 1}, headers: {value: 0, points: 0.6, place: 3}, h1: {value: 300, points: 1.5, place: 2}, "noindex-low": {value: 5, points: 0, place: 6}, broken_links: {value: 50, points: 0.5, place: 4}}};
  const since = {fresh: {broken_links: 1}, gone: {count: 1, issues: ["broken_links"], rows: [{page: 1, url: "https://shop.test/a", http: "404"}]}};
  assert.deepEqual(names(plan.board({issues, values}).groups), names(plan.board({issues}).groups));
  assert.deepEqual(names(plan.board({issues, byValue: true}).groups), names(plan.board({issues}).groups), "без імпорту перемикати нічого");
  const board = plan.board({issues, values, since, byValue: true, started: "2026-12-01T10:00:00Z"});
  assert.deepEqual(plan.order(board.groups).map(item => item.id), ["noindex", "h1", "headers", "broken_links", "description"]);
  assert.deepEqual(names(board.groups), {best: ["noindex", "h1", "headers", "broken_links"], small: ["description"], review: ["noindex-review"]});
  assert.equal(plan.headline({now: 97, after: 97.1, picked: board.groups.best, groups: board.groups, byValue: true}).title, "4 правки додадуть менше бала");
  // Рівні однієї перевірки складаються і в цьому порядку.
  const [chain] = plan.board({issues: [issue("chain", 1, {priority: "critical"}), issue("chain-high", 1, {key: "chain", priority: "high"})], byValue: true, values: {...values, issues: {chain: {value: 100, points: 1, place: 2}, "chain-high": {value: 50, points: 2, place: 1}}}}).items;
  assert.deepEqual([chain.value, chain.worth, chain.place], [150, 3, 1]);
  assert.deepEqual([plan.worth(values, 1234.5).replace(/\s/g, " "), plan.worth({basis: "clicks"}, 1234).replace(/\s/g, " "), plan.worthShare(values, 400), plan.worthShare(values, 4)], ["1 235 $", "1 234 кліки", "40%", "менше 1%"]);
});
