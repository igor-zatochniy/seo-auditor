"use strict";
// Розрахунки плану без доступу до сторінки: прогноз оцінки, набори правок, карта, тексти завдань.
(() => {
  const RANK = {critical: 0, high: 1, medium: 2, low: 3};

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

  // Цінність сторінок з імпорту: гроші у валюті сайту або кліки за звичайний місяць.
  const worth = (values, value) => values.basis === "money" ? new Intl.NumberFormat("uk-UA", {style: "currency", currency: values.currency, currencyDisplay: "narrowSymbol", maximumFractionDigits: 0}).format(value) : plural(Math.round(value), "клік", "кліки", "кліків");
  function worthShare(values, value) {
    const share = 100 * value / values.total;
    return share > 0 && share < 1 ? "менше 1%" : `${Math.round(share)}%`;
  }

  const lower = text => text.charAt(0).toLocaleLowerCase("uk") + text.slice(1);
  const total = items => items.reduce((sum, item) => sum + item.points, 0);
  const serious = item => item.priority === "critical" || item.priority === "high";
  const ACTIVE = new Set(["todo", "fixed", "left", "unverified"]);

  // Ключові сторінки: одна закрита категорія важить більше за десяток товарів.
  const keyPages = item => Object.values(item.kinds || {}).reduce((sum, count) => sum + count, 0);
  // Google не покаже категорію, послугу або головну: з цього починають.
  const urgent = item => Boolean(item.hidden) && keyPages(item) > 0;
  // Сторінку не бачить Google або відвідувач, хай навіть вона одна.
  const DEAD_ENDS = new Set(["broken_links", "http_4xx", "traffic_loss"]);
  const blocks = item => serious(item) && (Boolean(item.hidden) || DEAD_ENDS.has(item.key) || item.key === "redirect_chain" && item.priority === "critical");
  // Серйозна правка масова, дорога, на ключовій сторінці або ховає сторінки від Google.
  const heavy = item => serious(item) && (item.count >= 10 || item.pages >= 10 || item.points >= 2 || keyPages(item) > 0 || Boolean(item.hidden) && item.pages >= 3);
  const hot = item => blocks(item) || heavy(item) || item.points >= 2;
  // На Google і покупця не впливає, тому завжди стоїть серед дрібниць.
  const minor = item => item.key === "security_headers";
  function addKinds(a = {}, b = {}) {
    const sum = {...a};
    for (const [kind, count] of Object.entries(b)) sum[kind] = (sum[kind] || 0) + count;
    return sum;
  }

  // merge зводить рівні однієї перевірки в одну правку: виконавцеві байдуже, що звіт рахує їх окремо.
  // ids — усі знахідки, які вона закриває: саме їх бере в роботу план.
  function merge(issues) {
    const items = new Map();
    for (const issue of issues) {
      const id = issue.key + (issue.review ? "-review" : ""), same = items.get(id);
      if (!same) { items.set(id, {...issue, id, ids: [issue.id]}); continue; }
      const [first, second] = RANK[issue.priority] < RANK[same.priority] ? [issue, same] : [same, issue];
      const targets = [...new Set([...(first.targets || []), ...(second.targets || [])])];
      items.set(id, {...first, id, ids: [...same.ids, issue.id], count: first.count + second.count, points: first.points + second.points, share: Math.min(1, first.share + second.share), targets,
        ...(first.value == null ? {} : {value: first.value + second.value, worth: first.worth + second.worth, place: Math.min(first.place, second.place)}),
        pages: targets.length ? Math.max(targets.length, first.pages, second.pages) : first.pages + second.pages, rows: [...(first.rows || []), ...(second.rows || [])].slice(0, 50),
        once: first.once || second.once, local: first.local && second.local, site: first.site || second.site, kinds: addKinds(first.kinds, second.kinds), hidden: first.hidden || second.hidden});
    }
    return [...items.values()].sort((a, b) => b.points - a.points);
  }

  // Зниклі сторінки видно в кількох перевірках, але причина одна, тому й правка одна.
  function goneItem(gone, owners) {
    const n = gone.count, one = n === 1, codes = [...new Set(gone.rows.map(row => row.http).filter(Boolean))].join(", "), from = gone.linked && gone.sitemap ? "посилання і sitemap.xml" : gone.linked ? "посилання на сайті" : gone.sitemap ? "sitemap.xml" : "Google";
    const seen = [gone.sitemap && `${one ? "Вона є" : "Вони є"} в sitemap`, gone.linked && `на ${one ? "неї" : "них"} ведуть посилання`].filter(Boolean).join(", і ");
    return {id: "gone", key: "gone", ids: owners.flatMap(item => item.ids), priority: "high", title: "Сторінки перестали відкриватися", act: `Повернути ${plural(n, "сторінку", "сторінки", "сторінок")} або поставити 301`,
      why: `Минулого разу ${one ? "вона відкривалася, а тепер відповідає" : "вони відкривалися, а тепер відповідають"} ${codes || "помилкою"}.${seen ? ` ${seen.charAt(0).toUpperCase()}${seen.slice(1)}.` : ""}`,
      fix: "Якщо сторінка зникла випадково, поверніть її. Якщо назавжди, поставте редирект 301 на найближчу за змістом, а стару адресу приберіть із посилань і sitemap.", want: "HTTP 200 або 301 на сторінку про те саме", who: "dev",
      count: n, pages: n, points: total(owners), share: 0, fresh: n, rows: gone.rows, targets: gone.rows.map(row => row.page).filter(Boolean),
      route: {now: [{text: from}, {text: gone.rows[0]?.url || "", code: gone.rows[0]?.http, bad: true}], want: [{text: from}, {text: gone.rows[0]?.url || "", code: "200"}]}};
  }

  const isActive = (item, plan) => item.ids.some(id => ACTIVE.has(plan.get(id)?.state));
  // board складає план: групи правок у тому порядку, в якому їх варто робити.
  // plan — рішення людини щодо знахідок, since — що змінилося від попереднього аудиту.
  // values — цінність сторінок з імпорту, byValue — складати план за нею, а не за балами.
  function board({issues, plan = new Map(), since = null, started = "", values = null, byValue = false}) {
    if (values) issues = issues.map(issue => { const {value = 0, points = 0, place = 0} = values.issues[issue.id] || {}; return {...issue, value, worth: points, place}; });
    const items = merge(issues), gone = since?.gone, groups = {fresh: [], hot: [], spot: [], best: [], small: [], review: [], off: []};
    byValue = byValue && Boolean(values);
    for (const item of items) item.fresh = item.ids.reduce((sum, id) => sum + (since?.fresh?.[id] || 0), 0);
    const lost = item => Boolean(gone) && item.ids.some(id => gone.issues.includes(id));
    // «Не критично» діє й далі, доки серед відкладеного не з'явиться нове.
    const dismissed = item => {
      const said = item.ids.map(id => plan.get(id)).filter(entry => entry?.state === "ignored");
      return said.length > 0 && !((item.fresh || lost(item)) && said.every(entry => Date.parse(entry.changed_at) < Date.parse(started)));
    };
    const soft = [], owners = [], last = [], dear = [];
    let working = [];
    for (const item of items) {
      if (isActive(item, plan)) working.push(item);
      else if (dismissed(item)) groups.off.push(item);
      else if (item.review) groups.review.push(item);
      else if (byValue) soft.push(item);
      else if (lost(item)) owners.push(item);
      else if (item.fresh) groups.fresh.push(item);
      else if (minor(item)) last.push(item);
      else if (hot(item)) { groups.hot.push(item); if (!serious(item)) dear.push(item); }
      else if (serious(item)) groups.spot.push(item);
      else soft.push(item);
    }
    const rank = item => urgent(item) ? 0 : blocks(item) ? 1 : 2;
    groups.hot.sort((a, b) => rank(a) - rank(b));
    // Зниклі сторінки лишаються однією правкою і в плані, і в роботі.
    const taken = working.filter(lost), one = owners.length ? goneItem(gone, owners) : taken.length ? goneItem(gone, taken) : null;
    if (owners.length) groups.fresh.unshift(one);
    else if (one) working = [one, ...working.filter(item => !taken.includes(item))];
    // За цінністю це один список: порядок у ньому важливіший за рівні.
    if (byValue) soft.sort((a, b) => b.worth - a.worth || a.place - b.place);
    // Покращення разом дають 90% решти балів, далі починаються дрібниці. Найдорожчі вже стоять серед серйозного.
    const all = total(soft) + total(dear);
    let gained = total(dear);
    for (const item of soft) {
      if (byValue ? item.worth >= 0.1 : gained < all * 0.9 && item.points >= 0.1) { groups.best.push(item); gained += item.points; }
      else groups.small.push(item);
    }
    groups.small.push(...last);
    return {items: one ? [...items, one] : items, working, groups};
  }
  // З чого варто почати: нове, а якщо його немає, усе, крім дрібниць.
  const starters = groups => (groups.fresh.length ? groups.fresh : [...groups.hot, ...groups.spot, ...groups.best]).map(item => item.id);
  const order = groups => [...groups.fresh, ...groups.hot, ...groups.spot, ...groups.best, ...groups.small];

  // Головне речення над планом і пояснення під ним. working — прогноз для правок, які вже в роботі.
  function headline({now, working = null, after, picked, groups, since, date = "", partial = false, byValue = false}) {
    const from = working ?? now, more = working == null ? "" : "Ще ";
    const free = order(groups), n = picked.length, rise = now == null ? 0 : whole(after) - whole(from);
    const verb = (one, many) => n % 10 === 1 && n % 100 !== 11 ? one : many;
    const promise = !n ? "Виберіть, що виправите" : rise > 0 ? `${more}${fixes(n)} ${verb("підніме", "піднімуть")} оцінку з ${whole(from)} до ${whole(after)}` : `${more}${fixes(n)} ${verb("додасть", "додадуть")} менше бала`;
    if (!free.length) return {title: "", about: ""};
    if (groups.fresh.length) {
      const closed = since.closed ? ` Закрито ${plural(since.closed, "зауваження", "зауваження", "зауважень")}.` : "", about = `Порівняно з аудитом ${date}.${closed}`;
      const gone = groups.fresh.find(item => item.id === "gone");
      if (gone) return {title: `${pageWord(gone.count)} ${gone.count % 10 === 1 && gone.count % 100 !== 11 ? "перестала" : "перестали"} відкриватися`, about};
      const one = groups.fresh[0];
      return {title: groups.fresh.length === 1 ? `Нове: ${lower(one.title)}` : `Нових проблем: ${num(groups.fresh.length)}`, about};
    }
    if (byValue) return {title: promise, about: "Спершу правки на сторінках, які приносять найбільше з Google."};
    // Про сайт, перевірений частково, такого не скажеш.
    if (now >= 90 && !partial && !free.some(item => heavy(item) || item.points >= 3)) return {title: "Сайт у порядку", about: n ? promise + "." : ""};
    const share = Math.round(100 * total(picked) / Math.max(0.01, total(free))), rest = free.length > n;
    return {title: promise, about: !n ? "Програма одразу покаже нову оцінку." : !rest ? "Це всі знайдені проблеми." : `Це ${share}% можливих балів.${groups.small.length && starters(groups).every(id => picked.some(item => item.id === id)) ? " Решта дрібниці." : ""}`};
  }

  // Де саме правка: одне місце для всього сайту чи сторінки.
  function where(item) {
    if (item.id !== "gone" && item.fresh && item.fresh < item.count) return `нових ${num(item.fresh)} із ${num(item.count)}`;
    if (item.once === "template") return `${pageWord(item.pages)}, шаблон`;
    if (item.once === "setting") return "одна правка";
    return item.pages > 0 ? pageWord(item.pages) + kindWords(item) : plural(item.count, "адреса", "адреси", "адрес");
  }
  // «1 сторінка, категорія» пояснює, чому правка стоїть вище за масові дрібниці.
  function kindWords({pages, kinds = {}}) {
    const {home = 0, category = 0, service = 0} = kinds, one = pages === 1;
    const words = [home && (home === 1 ? "головна" : plural(home, "головна", "головні", "головних")), category && (one ? "категорія" : plural(category, "категорія", "категорії", "категорій")), service && (one ? "послуга" : plural(service, "послуга", "послуги", "послуг"))].filter(Boolean);
    return words.length ? `, ${one ? "" : "з них "}${words.length > 1 ? words.slice(0, -1).join(", ") + " і " + words.at(-1) : words[0]}` : "";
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
      if (issue.snippet?.template) lines.push(`Однаковий кінець:\n${issue.snippet.tails.map(tail => `- ${tail.text} (${pageWord(tail.pages)})`).join("\n")}`);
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
  const BY_ADDRESS = new Set(["gone", "http_5xx", "http_4xx", "broken_links", "broken_resources", "broken_external", "traffic_loss"]);
  const WITH_ADDRESS = new Set(["sitemap_errors", "redirect_chain"]);
  function path(url) {
    try { const parsed = new URL(url); return decodeURI(parsed.pathname) + parsed.search; } catch { return url || ""; }
  }
  function firstLine(issue) {
    const row = (issue.rows || [])[0];
    if (issue.now) return issue.now;
    if (issue.key === "security_headers") return "Немає " + issue.rows.map(row => /^Немає (.+?) —/.exec(row.found)?.[1]).filter(Boolean).join(", ");
    if (!row) return "";
    if (issue.key === "ai_search_blocked") return "Закрито для " + issue.rows.map(entry => entry.found.split(":")[0]).join(", ");
    if (BY_ADDRESS.has(issue.key) && row.url) return `${issue.key === "broken_external" ? row.url : path(row.url)} → ${row.http || "не відповідає"}`;
    if (issue.key === "host_variants" && row.url) return row.http ? `${row.url} → ${row.http}` : `${row.url}: ${((row.found || "").split("\n")[1] || "не відповідає").trim()}`;
    const line = (row.found || "").split("\n")[0].trim();
    if (WITH_ADDRESS.has(issue.key) && row.url && line) return `${path(row.url)}: ${lower(line)}`;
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

  const api = {parseAddresses, RANK, num, plural, fixes, fixesTaken, balls, pageWord, forecast, whole, lower, gain, worth, worthShare, total, merge, isActive, board, starters, order, headline, where, tiles, everywhere, worst, tileTone, task, firstLine, path, recheckScope};
  if (typeof window !== "undefined") window.seoPlan = api;
  if (typeof module !== "undefined") module.exports = api;
})();
