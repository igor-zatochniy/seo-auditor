"use strict";
// Головна сторінка: перший запуск, новий аудит, продовження роботи й перелік сайтів.
(() => {
  const {h, api, ready, guard, toast, fail, count, number, ago, span, icon} = window.seo;
  const plan = window.seoPlan;
  const $ = id => document.getElementById(id);
  const SETTINGS = "seo-audit-settings";
  const defaults = {pages: 100, depth: 10, resources: true, sitemaps: true, javascript: false, dom: false, variants: true, careful: false, exclude: ""};

  function readSettings(schema) {
    let saved = {};
    try { saved = JSON.parse(localStorage.getItem(SETTINGS)) || {}; } catch {}
    const settings = {...defaults, careful: schema.crawl_speed === "careful", ...saved};
    if (!schema.rendering_available) settings.javascript = settings.dom = false;
    return settings;
  }

  function auditForm(schema, box) {
    const settings = readSettings(schema);
    let whole = null; // null — програма вирішує сама: одна адреса — увесь сайт, кілька — лише вони
    const field = h("textarea", {id: "urls", rows: 1, spellcheck: false, placeholder: "Адреса сайту", "aria-label": "Адреса сайту або список сторінок", autocomplete: "url", "aria-describedby": "audit-summary"});
    const submit = h("button", {type: "submit", id: "submit", class: "primary"}, "Перевірити сайт");
    const summary = h("span", {id: "audit-summary"}), problem = h("p", {class: "form-problem", role: "alert", hidden: true});
    const change = h("button", {type: "button", class: "quiet", "aria-expanded": "false", "aria-controls": "audit-settings"}, "Змінити");
    const save = () => { try { localStorage.setItem(SETTINGS, JSON.stringify(settings)); } catch {} draw(); };
    const check = (id, key, label, hint, off) => {
      const input = h("input", {type: "checkbox", id, checked: settings[key], disabled: off, onchange: () => { settings[key] = input.checked; if (key === "javascript" && !input.checked) settings.dom = dom.checked = false; save(); }});
      return [input, h("label", {class: "check", for: id}, input, h("span", null, label, hint && h("small", null, hint)))];
    };
    const amount = (id, key, label, min, max) => {
      const input = h("input", {type: "number", id, min, max, value: settings[key], required: true, onchange: () => { settings[key] = Math.min(max, Math.max(min, Math.round(Number(input.value) || defaults[key]))); input.value = settings[key]; save(); }});
      return h("label", {class: "amount", for: id}, label, input);
    };
    const [, resources] = check("check-resources", "resources", "Картинки, файли й посилання на інші сайти", "Без цього аудит завершиться швидше");
    const [, sitemaps] = check("use-sitemaps", "sitemaps", "Адреси із sitemap");
    const [, javascript] = check("render-javascript", "javascript", "JavaScript, LCP і CLS", schema.rendering_available ? "Сторінки відкриються у вашому Chrome або Edge, це довше" : "Потрібен Chrome або Edge", !schema.rendering_available);
    const [dom, domLabel] = check("discover-rendered", "dom", "Шукати посилання, які додає JavaScript");
    const [, variants] = check("skip-variants", "variants", "Пропускати однотипні фільтри й сортування", "Якщо перші 20 закрито від Google");
    const [, careful] = check("speed-careful", "careful", "Обережно, сайт слабкий", "Невелике постійне навантаження");
    const exclude = h("input", {type: "text", id: "exclude", maxLength: 2000, spellcheck: false, placeholder: "/ru/, /filter/, ?", value: settings.exclude, onchange: () => { settings.exclude = exclude.value; save(); }});
    const mode = [["site", "Увесь сайт"], ["list", "Лише ці адреси"]].map(([value, label]) => h("button", {type: "button", "data-mode": value, onclick: () => { whole = value === "site"; draw(); }}, label));
    const siteOnly = h("div", {class: "settings-site"}, h("div", {class: "amounts"}, amount("max-pages", "pages", "Сторінок, не більше", 1, 20000), amount("max-depth", "depth", "Кліків від головної, не більше", 0, 100)),
      resources, sitemaps, variants, domLabel, h("label", {class: "amount wide", for: "exclude"}, "Не перевіряти адреси, що містять", exclude, h("small", null, "Через кому. Наприклад, /ru/ прибирає іншу мовну версію")));
    const panel = h("div", {class: "settings", id: "audit-settings", hidden: true}, h("div", {class: "choice", role: "group", "aria-label": "Що перевірити"}, mode), siteOnly, javascript, careful);
    const form = h("form", {id: "audit-form", class: "audit-form", novalidate: true}, h("div", {class: "audit-line"}, field, submit), h("p", {class: "audit-summary"}, summary, change), problem, panel);
    const grow = () => { field.style.height = "auto"; field.style.height = Math.min(field.scrollHeight + 2, 260) + "px"; };
    const asSite = good => whole ?? good.length <= 1;

    function draw() {
      const {good} = plan.parseAddresses(field.value), site = asSite(good);
      submit.textContent = site ? "Перевірити сайт" : `Перевірити ${count(good.length, "адресу", "адреси", "адрес")}`;
      const extra = [settings.javascript && "з JavaScript", settings.careful && "обережно", site && settings.exclude.trim() && "з винятками"].filter(Boolean).join(", ");
      summary.textContent = (site ? `До ${number(settings.pages)} сторінок сайту` : `Лише ${count(good.length, "адреса", "адреси", "адрес")} зі списку`) + (extra ? `, ${extra}` : "") + (site && !field.value ? ". Можна вставити й список адрес." : ".");
      for (const button of mode) button.setAttribute("aria-pressed", String((button.dataset.mode === "site") === site));
      siteOnly.hidden = !site;
      domLabel.hidden = !settings.javascript;
    }
    field.oninput = () => { problem.hidden = true; grow(); draw(); };
    field.onkeydown = event => { if (event.key === "Enter" && !event.shiftKey && !field.value.includes("\n")) { event.preventDefault(); form.requestSubmit(); } };
    change.onclick = () => { panel.hidden = !panel.hidden; change.textContent = panel.hidden ? "Змінити" : "Згорнути"; change.setAttribute("aria-expanded", String(!panel.hidden)); };
    form.onsubmit = async event => {
      event.preventDefault();
      const {good, bad} = plan.parseAddresses(field.value), site = asSite(good);
      const say = text => { problem.textContent = text; problem.hidden = false; field.focus(); };
      if (!good.length) return say(bad.length ? "Не схоже на адресу сайту. Приклад: example.com" : "Вставте адресу сайту, наприклад example.com");
      if (bad.length && !site) return say(`Це не адреси: ${bad.slice(0, 3).join(", ")}${bad.length > 3 ? ` та ще ${bad.length - 3}` : ""}. Виправте або приберіть їх.`);
      if (!site && good.length > schema.max_urls) return say(`У списку ${number(good.length)} адрес, а за раз можна перевірити ${number(schema.max_urls)}.`);
      const body = {render_javascript: settings.javascript, speed: settings.careful ? "careful" : "max"};
      if (site) Object.assign(body, {mode: "site", site: {root_url: good[0], max_pages: settings.pages, max_depth: settings.depth, use_sitemaps: settings.sitemaps, check_resources: settings.resources, skip_variants: settings.variants, discover_rendered_links: settings.javascript && settings.dom, exclude: settings.exclude.split(",").map(part => part.trim()).filter(Boolean)}});
      else body.urls = good.join("\n");
      submit.disabled = true;
      try { const run = await api("/api/audits", body); location.assign("/audits/" + run.id); }
      catch (error) { say(error.message); submit.disabled = false; }
    };
    draw();
    box.replaceChildren(form);
    return field;
  }

  // Приклад на першому екрані: та сама модель оцінки, що й у справжньому плані.
  const DEMO = {
    codes: [[13, "gBuuyyByByyBu"], [13, "gBuuyyByByyBu"], [13, "yBuuyyByByyBu"], [13, "yBuuyyByByyBu"], [13, "BBuuyyByByyBu"], [9, "ggggggggg"], [7, "yyyyBBB"]],
    fixes: [["Повернути файл i.png", 10], ["Додати viewport у шаблон", 5], ["Прибрати посилання на 3 неіснуючі сторінки", 1.9], ["Відкрити для Google 5 сторінок", 0.6]], score: 69,
  };
  function demo(box) {
    const on = new Set(), score = h("strong", {class: "score", "aria-live": "polite"}), bar = h("i");
    const map = h("div", {class: "tiles", "aria-hidden": "true"}, DEMO.codes.map(([, codes]) => h("div", null, [...codes].map(code => h("i", {"data-code": code})))));
    const draw = () => {
      const total = DEMO.score + [...on].reduce((sum, i) => sum + DEMO.fixes[i][1], 0);
      score.textContent = Math.round(total);
      bar.style.width = total + "%";
      for (const tile of map.querySelectorAll("i")) {
        const code = tile.dataset.code;
        const left = code === "B" && on.has(2) && on.has(3) ? "y" : code;
        tile.className = left === "y" && on.has(0) && on.has(1) ? "good" : {g: "grey", B: "red", y: "amber", u: "good"}[left];
      }
    };
    box.replaceChildren(h("div", {class: "demo-head"}, h("div", null, h("h2", null, "Спробуйте на прикладі"), h("p", null, "Увімкніть правку, оцінка зміниться")), score), h("div", {class: "bar"}, bar), map,
      h("div", null, DEMO.fixes.map(([title, points], i) => h("label", {class: "demo-fix"}, h("input", {type: "checkbox", onchange: event => { event.target.checked ? on.add(i) : on.delete(i); draw(); }}), h("span", null, title), h("b", null, plan.gain(points))))));
    draw();
  }

  function spark(scores) {
    if (scores.length < 2) return null;
    const values = scores.map(run => run.score), low = Math.min(...values, 100) - 4, high = Math.max(...values) + 4, x = i => 4 + i * 92 / (values.length - 1), y = value => 30 - (value - low) / (high - low) * 26;
    return h("svg", {class: "spark", viewBox: "0 0 100 34", role: "img", "aria-label": `Оцінка за ${values.length} аудитів: ${values.map(value => plan.whole(value)).join(", ")}`},
      h("polyline", {points: values.map((value, i) => `${x(i)},${y(value)}`).join(" ")}), h("circle", {cx: x(values.length - 1), cy: y(values.at(-1)), r: 3.4}));
  }
  function change(site) {
    const [before, now] = site.scores.slice(-2);
    if (!now) return null;
    const diff = plan.whole(now.score) - plan.whole(before.score);
    return diff ? h("span", {class: diff > 0 ? "up" : "down"}, (diff > 0 ? "+" : "−") + Math.abs(diff)) : h("span", {class: "same"}, "без змін");
  }
  const score = value => value == null ? "—" : String(plan.whole(value));

  function planLine(site) {
    if (site.fresh) return h("b", {class: "new"}, "Є нове");
    const state = site.plan || {}, open = (state.todo || 0) + (state.fixed || 0) + (state.left || 0) + (state.unverified || 0);
    if (state.fixed) return `${plan.fixes(state.fixed)} ${state.fixed === 1 ? "чекає" : "чекають"} перевірки`;
    if (open) return `У роботі ${plan.fixes(open)}`;
    if (state.confirmed) return `Підтверджено ${plan.fixesTaken(state.confirmed)}`;
    return "";
  }

  function siteRow(site) {
    const run = site.latest || site.active, problems = site.latest ? (site.latest.score == null ? "Відкрийте, щоб побачити підсумок" : site.latest.problems ? `${count(site.latest.problems, "проблема", "проблеми", "проблем")}${site.latest.serious ? `, ${count(site.latest.serious, "важлива", "важливі", "важливих")}` : ""}` : "Проблем не знайдено") : "Аудит не завершено";
    return h("a", {class: "site", href: "/audits/" + run.id}, h("strong", {class: "score"}, score(site.latest?.score)), h("span", {class: "site-name"}, h("b", null, site.label), h("small", null, `${ago(run.at)}, ${problems}`)),
      h("span", {class: "site-plan"}, planLine(site)), spark(site.scores) || h("span"), change(site) || h("span"));
  }

  async function currentCard(site) {
    const run = site.latest, state = site.plan || {}, base = "/audits/" + run.id;
    const left = h("div", {class: "current-score"}, h("h2", null, site.label), h("p", null, ago(run.at) + (run.pages ? ", " + plan.pageWord(run.pages) : "")));
    const right = h("div", {class: "current-next"});
    const card = [left, right];
    $("current").replaceChildren(...card);
    const data = await api(`/api/audits/${run.id}/overview`);
    const overview = data.overview, now = overview.score, issues = overview.issues, chosen = data.plan.filter(item => item.state !== "ignored");
    const board = plan.board({issues, plan: new Map(data.plan.map(item => [item.id, item])), since: data.since, started: data.run.started_at});
    const working = chosen.filter(item => item.state !== "confirmed").map(item => item.id), free = plan.order(board.groups), first = new Set(plan.starters(board.groups));
    const next = plan.forecast(issues, working.length ? working : free.filter(item => first.has(item.id)).flatMap(item => item.ids)), before = data.since?.score;
    if (chosen.length) left.querySelector("p").textContent = `Підтверджено ${plan.fixesTaken(chosen.length - working.length)} з ${chosen.length}`;
    left.append(h("div", {class: "current-number"}, h("strong", {class: "score"}, score(now)), h("span", null, before != null && plan.whole(before) !== plan.whole(now) && h("span", null, "було ", score(before)), now != null && plan.whole(next) > plan.whole(now) && h("b", null, "план ", score(next)))),
      now != null && h("div", {class: "bar", role: "img", "aria-label": `Зараз ${score(now)}, після плану ${score(next)}`}, h("i", {style: {width: now + "%"}}), h("i", {class: "next", style: {width: Math.max(0, next - now) + "%"}})));
    const act = ids => [...new Set(ids.map(id => board.items.find(item => item.ids.includes(id))?.act))].filter(Boolean).slice(0, 2).join(", ");
    const of = name => issues.filter(issue => data.plan.some(item => item.id === issue.id && item.state === name)).map(issue => issue.id);
    const lines = [];
    if (state.fixed) lines.push(["medium", `Час перевірити: ${plan.fixes(state.fixed)}`, act(of("fixed"))]);
    if (state.left) lines.push(["high", `Ще не закрито: ${plan.fixes(state.left)}`, act(of("left"))]);
    if (state.todo || state.unverified) lines.push(["low", `У роботі: ${plan.fixes((state.todo || 0) + (state.unverified || 0))}`, act([...of("todo"), ...of("unverified")])]);
    for (const item of free.slice(0, 3 - lines.length)) lines.push([item.priority, board.groups.fresh.includes(item) ? `Нове: ${plan.lower(item.act)}` : working.length ? `Далі: ${plan.lower(item.act)}` : item.act, plan.where(item)]);
    if (!lines.length) lines.push(["good", "Проблем не знайдено", "Повторіть аудит після змін на сайті"]);
    const stage = state.fixed || state.left || state.todo || state.unverified ? "#work" : "";
    right.append(h("ul", null, lines.map(([tone, title, about]) => h("li", null, h("i", {class: "dot " + tone}), h("span", null, h("b", null, title), about && h("small", null, about))))),
      h("div", {class: "current-actions"}, h("a", {class: "button primary", href: base + stage}, stage ? "Продовжити" : "Відкрити план"), site.scores.length > 1 && h("a", {class: "button", href: base + "#result"}, "Результат"),
        h("button", {type: "button", onclick: guard(async () => { const run2 = await api(base.replace("/audits", "/api/audits") + "/repeat", {}); location.assign("/audits/" + run2.id); })}, "Повний аудит заново")));
  }

  // Аудитів може бути кілька. Стан питаємо по черзі, щоб не заважати їм самим.
  function watch(sites) {
    const rows = sites.map(site => {
      const bar = h("i"), eta = h("span", {class: "eta"});
      return {id: site.active.id, bar, eta, node: h("div", {class: "active-audit"}, h("b", null, `Перевіряємо ${site.label}`), h("div", {class: "bar"}, bar), eta, h("a", {class: "button primary", href: "/audits/" + site.active.id}, "Показати"))};
    });
    $("active").replaceChildren(...rows.map(row => row.node));
    $("active").hidden = !rows.length;
    const poll = async () => {
      for (const row of rows) {
        const p = await api(`/api/audits/${row.id}/progress`).catch(() => null);
        if (!p) continue;
        // Сторінку не перезавантажуємо: людина може саме вводити адресу наступного сайту.
        if (p.run.status !== "running") { show(await window.seo.refreshSites()); return; }
        row.bar.style.width = p.percentage + "%";
        row.eta.textContent = p.remaining_seconds ? `Ще ${span(p.remaining_seconds)}` : `${Math.round(p.percentage)}%`;
      }
      setTimeout(again, 1500);
    };
    const again = () => poll().catch(() => setTimeout(again, 5000));
    if (rows.length) again();
  }

  function show(data) {
    watch(data.sites.filter(site => site.active?.status === "running"));
    const done = data.sites.filter(site => site.latest && (site.mode === "site" || site.latest.pages > 1));
    const current = done[0], rest = [...done.slice(1), ...data.sites.filter(site => !site.latest && site.active && site.active.status !== "running")];
    $("resume-section").hidden = !current;
    if (current) currentCard(current).catch(fail);
    $("sites-section").hidden = !rest.length;
    if (rest.length) {
      $("sites-section").querySelector("h2").textContent = current ? "Інші сайти" : "Сайти";
      const list = all => { $("sites").replaceChildren(...rest.slice(0, all ? rest.length : 8).map(siteRow)); $("sites-more").hidden = all || rest.length <= 8; };
      $("sites-more").textContent = `Показати всі ${number(rest.length)}`;
      $("sites-more").onclick = () => list(true);
      list(false);
    }
  }

  async function start() {
    await ready;
    const [schema, data] = await Promise.all([api("/api/schema"), window.seo.sites()]);
    const forms = document.querySelectorAll("[data-audit-form]");
    const first = !data.sites.length;
    document.body.classList.toggle("wide", first);
    $("start").hidden = !first;
    $("home").hidden = first;
    const field = auditForm(schema, forms[first ? 0 : 1]);
    if (first) { demo($("demo")); field.focus(); return; }
    show(data);
  }
  start().catch(fail);
})();
