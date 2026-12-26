"use strict";
// Розрахунки плану без доступу до сторінки: прогноз оцінки, набори правок, карта, тексти завдань.
(() => {
  const RANK = {critical: 0, high: 1, medium: 2, low: 3};
  const LEVEL = {critical: "Критична", high: "Висока", medium: "Середня", low: "Низька"};

  const num = value => Number(value).toLocaleString("uk-UA");
  const plural = (n, one, few, many) => { const last = n % 10, tens = n % 100; return `${num(n)} ${last === 1 && tens !== 11 ? one : last >= 2 && last <= 4 && (tens < 12 || tens > 14) ? few : many}`; };
  const fixes = n => plural(n, "правка", "правки", "правок");
  const fixesTaken = n => plural(n, "правку", "правки", "правок");
  const balls = n => plural(n, "бал", "бали", "балів");
  const pageWord = n => plural(n, "сторінка", "сторінки", "сторінок");

  // Прогноз рахує та сама формула, що й сервер: 100 мінус втрати за тим, що лишилося.
  function forecast(issues, done) {
    const fixed = new Set(done);
    const lost = issues.reduce((sum, issue) => sum + (fixed.has(issue.id) ? 0 : issue.points), 0);
    return Math.max(0, 100 - lost);
  }
  // Оцінка 100 означає, що виправляти нічого: 99,6 до неї не округлюємо.
  const whole = value => value < 100 ? Math.min(99, Math.round(value)) : 100;
  function gain(points) {
    if (!(points > 0)) return "";
    if (points < 0.05) return "<0,1";
    return "+" + (Math.round(points * 10) / 10).toLocaleString("uk-UA");
  }

  function presets(issues) {
    const real = issues.filter(issue => !issue.review);
    const ids = list => list.map(issue => issue.id);
    const quick = real.filter(issue => issue.once && issue.priority !== "low"), main = real.filter(issue => issue.main);
    return [
      {id: "quick", ids: ids(quick), label: plural(quick.length, "швидка", "швидкі", "швидких")},
      {id: "main", ids: ids(main), label: plural(main.length, "головна", "головні", "головних")},
      {id: "all", ids: ids(real), label: real.length === 1 ? "Одна правка" : `Усі ${num(real.length)}`},
    ].filter((preset, i, all) => preset.ids.length && all.findIndex(other => other.ids.length === preset.ids.length && other.ids.every(id => preset.ids.includes(id))) === i);
  }

  function meta(issue) {
    if (issue.once === "setting") return "Одне налаштування сервера або сайту";
    if (issue.once === "template") return `Схоже на одну правку в шаблоні, ${pageWord(issue.pages)}`;
    const where = issue.pages > 0 ? pageWord(issue.pages) : plural(issue.count, "адреса", "адреси", "адрес");
    return `${LEVEL[issue.priority]} важливість, ${where}`;
  }

  // Карта: на невеликому сайті квадрат — сторінка, на великому — кілька сусідніх сторінок розділу.
  function tiles(sections, limit = 260) {
    const total = sections.reduce((sum, section) => sum + section.pages.length, 0);
    const size = Math.max(1, Math.ceil(total / limit));
    const cols = total <= 130 ? 13 : total <= 260 ? 20 : 26;
    return {size, cols, rows: sections.map(section => {
      const chunks = [];
      for (let i = 0; i < section.pages.length; i += size) chunks.push(section.pages.slice(i, i + size));
      return {name: section.name, tiles: chunks};
    })};
  }
  // Файл із шаблону стоїть на всіх сторінках, хоча перелік сторінок для нього обмежено.
  const everywhere = issue => Boolean(issue.site && issue.once === "template" && issue.share >= 1);
  // worst повертає найвищу важливість проблем кожної сторінки; правки з done уже не рахуються.
  function worst(issues, done = [], all = []) {
    const fixed = new Set(done), result = new Map();
    for (const issue of issues) {
      if (issue.review || fixed.has(issue.id)) continue;
      for (const page of everywhere(issue) ? all : issue.targets || []) if (!result.has(page) || RANK[issue.priority] < RANK[result.get(page)]) result.set(page, issue.priority);
    }
    return result;
  }
  // Колір квадрата — найгірша проблема, насиченість — частка сторінок, які її мають.
  function tileTone(tile, levels) {
    let tone = "good", same = 0;
    for (const page of tile) {
      let level = levels.get(page[0]);
      if (level === "critical") level = "high"; // на карті обидві червоні
      if (level && (tone === "good" || RANK[level] < RANK[tone])) { tone = level; same = 0; }
      if (level === tone) same++;
    }
    return {tone, share: tone === "good" ? 1 : same / tile.length};
  }

  // Завдання для виконавця: зрозуміле без програми, з прикладами адрес.
  function task(label, issues, notes = {}, heading = "") {
    const blocks = issues.map((issue, i) => {
      const lines = [`${i + 1}. ${issue.act}`, issue.why, `Що зробити: ${issue.fix}`];
      const found = firstLine(issue);
      if (found) lines.push(`Зараз: ${found}`);
      lines.push(`Має бути: ${issue.want}`);
      if (notes[issue.id]) lines.push(`Нотатка: ${notes[issue.id]}`);
      const rows = [...new Set((issue.rows || []).map(row => row.url).filter(Boolean))];
      if (issue.once === "setting" && rows.length <= 1) return lines.join("\n");
      const shown = rows.slice(0, issue.once === "template" ? 5 : 20), rest = issue.count - shown.length;
      if (shown.length) lines.push(`Адреси:\n${shown.map(url => "- " + url).join("\n")}${rest > 0 ? `\n- та ще ${num(rest)}, повний список у CSV` : ""}`);
      return lines.join("\n");
    });
    return `${heading || "Правки для сайту"} ${label}\n\n${blocks.join("\n\n")}\n`;
  }
  // Для битих адрес найкоротший доказ — сама адреса та її відповідь.
  const BY_ADDRESS = new Set(["http_5xx", "http_4xx", "broken_links", "broken_resources", "broken_external", "traffic_loss"]);
  const WITH_ADDRESS = new Set(["sitemap_errors", "redirect_chain"]);
  function path(url) {
    try { const parsed = new URL(url); return decodeURI(parsed.pathname) + parsed.search; } catch { return url || ""; }
  }
  function firstLine(issue) {
    const row = (issue.rows || [])[0];
    if (issue.now) return issue.now;
    if (!row) return "";
    if (BY_ADDRESS.has(issue.key) && row.url) return `${issue.key === "broken_external" ? row.url : path(row.url)} → ${row.http || "не відповідає"}`;
    if (issue.key === "host_variants" && row.url) return row.http ? `${row.url} → ${row.http}` : `${row.url}: ${((row.found || "").split("\n")[1] || "не відповідає").trim()}`;
    const line = (row.found || "").split("\n")[0].trim();
    if (WITH_ADDRESS.has(issue.key) && row.url && line) return `${path(row.url)}: ${line.charAt(0).toLocaleLowerCase("uk")}${line.slice(1)}`;
    return line || (row.http ? `HTTP ${row.http}` : "");
  }

  // Чи досить перевірити лише змінені сторінки. Ті самі межі, що й на сервері.
  function recheckScope(overview, ids) {
    const pages = new Set();
    for (const id of ids) {
      const issue = overview.issues.find(item => item.id === id);
      if (!issue || !issue.local) return {quick: false};
      for (const page of issue.targets || []) pages.add(page);
    }
    return pages.size && pages.size <= 300 && pages.size * 2 <= overview.checked ? {quick: true, pages: pages.size} : {quick: false};
  }

  // Адресу можна вставити без https://, а список — рядками, через пробіл або кому.
  function parseAddresses(text) {
    const good = [], bad = [];
    for (const part of text.split(/[\s,;]+/).filter(Boolean)) {
      try {
        const url = new URL(/^[a-z][a-z0-9+.-]*:/i.test(part) && !/^[^/]*:\d+(\/|$)/.test(part) ? part : "https://" + part);
        if (!["http:", "https:"].includes(url.protocol) || url.username || url.password || !/[.:]|^localhost$/.test(url.hostname)) throw Error();
        url.hash = "";
        if (!good.includes(url.href)) good.push(url.href);
      } catch { bad.push(part); }
    }
    return {good, bad};
  }

  const api = {parseAddresses, RANK, LEVEL, num, plural, fixes, fixesTaken, balls, pageWord, forecast, whole, gain, presets, meta, tiles, everywhere, worst, tileTone, task, firstLine, path, recheckScope};
  if (typeof window !== "undefined") window.seoPlan = api;
  if (typeof module !== "undefined") module.exports = api;
})();
