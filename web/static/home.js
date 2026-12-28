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

  // Приклад на першому екрані: справжня карта сайту й та сама формула оцінки, що й у плані.
  // Бали правки — її важливість, помножена на частку сторінок із проблемою.
  const EXAMPLE = {
    pages: 98, sections: ["blog", "catalog", "guide", "services", "projects", "docs"],
    fixes: [
      {title: "Полагодити 8 сторінок з помилкою сервера", problem: "Помилка сервера", tone: 0, weight: 100, kind: "high", own: [39, 45, 50, 54, 57, 65, 72, 75]},
      {title: "Відкрити для Google 6 сторінок", problem: "Закрито від Google", tone: 1, weight: 50, kind: "high", own: [24, 27, 30, 38, 40, 41]},
      {title: "Додати опис 7 сторінкам", problem: "Немає опису для Google", tone: 2, weight: 5, kind: "medium", own: [15, 16, 61, 67, 84, 88, 95]},
      {title: "Підписати картинки на 5 сторінках", problem: "Картинки без підпису", tone: 3, weight: 2, kind: "low", own: [3, 26, 68, 78, 85]},
    ],
    links: [[52, 69], [37, 94], [22, 74], [31, 91], [13, 86], [32, 90], [43, 80], [47, 53], [73, 81], [77, 29], [12, 79], [93, 23], [51, 71], [25, 46], [59, 89], [36, 96], [70, 21], [82, 64]],
  };
  const CLEAN = 9, MARKS = {high: "M7 7l10 10M7 17 17 7", medium: "M12 5.5v8M12 18v.1", low: "M7 12h10", done: "M6 12.5l4 4 8-9"};
  function demo(box) {
    const {pages, sections, fixes, links} = EXAMPLE, done = new Set(), calm = matchMedia("(prefers-reduced-motion: reduce)");
    const points = fix => fix.weight * fix.own.length / pages, total = () => fixes.reduce((sum, fix) => done.has(fix) ? sum : sum - points(fix), 100);
    const world = h("div", {class: "demo-map", "aria-hidden": "true"}), field = window.seoCubes?.mount(world, {continuous: true, ambient: true});
    const value = h("strong", {class: "score"}), gained = h("b", {class: "demo-gained"}), spoken = h("span", {class: "visually-hidden", role: "status"});
    // Шкала під оцінкою: скільки вже є і які правки додадуть решту. Кольори ті самі, що в кубиків.
    const parts = fixes.map(fix => h("i", {class: fix.kind, style: {"flex-grow": points(fix)}}));
    const scale = h("div", {class: "demo-scale"}, h("i", {style: {"flex-grow": total()}}), parts);
    let shown = 0, frame = 0, finale = 0, phase = 0, rippled = 0;

    const problem = page => fixes.find(fix => !done.has(fix) && fix.own.includes(page));
    const labels = () => Array.from({length: pages}, (_, page) => `${page ? `/${sections[page % sections.length]}/${page}` : "/"}\n${problem(page)?.problem || "Без помилок"}`);
    // Число доганяє нову оцінку разом із кубиками, а не стрибає.
    function count(to) {
      const from = shown, start = performance.now(), step = now => {
        const part = calm.matches || document.hidden ? 1 : Math.min(1, (now - start) / 700);
        shown = from + (to - from) * (1 - (1 - part) ** 3);
        value.textContent = plan.whole(part < 1 ? Math.min(shown, 99) : to);
        if (part < 1) frame = requestAnimationFrame(step);
      };
      cancelAnimationFrame(frame);
      step(start);
    }
    function draw() {
      const now = total();
      clearTimeout(finale);
      box.classList.remove("perfect");
      field?.update({total: pages, tiles: Array.from({length: pages}, (_, page) => problem(page)?.tone ?? CLEAN), labels: labels(), phase, progress: phase / 2});
      parts.forEach((part, i) => part.classList.toggle("done", done.has(fixes[i])));
      spoken.textContent = `Оцінка ${plan.whole(now)} зі 100`;
      count(now);
      // Коли виправлено все, кубики складаються в оцінку, як наприкінці справжнього аудиту.
      if (done.size === fixes.length && field) finale = setTimeout(() => { box.classList.add("perfect"); field.finish(100); }, calm.matches ? 0 : 1100);
    }
    const light = fix => field?.highlight(fix ? page => fix.own.includes(page) : null);
    function toggle(fix, on) {
      box.classList.add("tried");
      on ? done.add(fix) : done.delete(fix);
      light(null);
      draw();
      if (!on || calm.matches) return;
      gained.textContent = plan.gain(points(fix));
      gained.animate([{opacity: 0, transform: "translateY(18px)"}, {opacity: 1, transform: "none", offset: .3}, {opacity: 1, transform: "translateY(-4px)", offset: .6}, {opacity: 0, transform: "translateY(-22px)"}], {duration: 1200, easing: "ease-out"});
    }
    const rows = fixes.map(fix => {
      const input = h("input", {type: "checkbox", role: "switch", onchange: () => toggle(fix, input.checked), onfocus: () => { if (input.matches(":focus-visible")) light(fix); }, onblur: () => light(null)});
      return h("label", {class: "demo-fix " + fix.kind, onpointerenter: event => { if (event.pointerType !== "touch") light(fix); }, onpointerleave: () => light(null)}, input,
        h("i", {class: "demo-cube", "aria-hidden": "true"}, h("svg", {viewBox: "0 0 24 24"}, h("path", {class: "todo", d: MARKS[fix.kind]}), h("path", {class: "done", d: MARKS.done}))),
        h("span", null, fix.title), h("b", null, plan.gain(points(fix))));
    });
    box.replaceChildren(h("div", {class: "demo-stage"}, world, h("div", {class: "demo-head"}, h("h2", null, "Спробуйте на\u00a0прикладі"), h("div", {class: "demo-score", "aria-hidden": "true"}, gained, value, scale, h("small", null, "зі 100"))), spoken), h("div", {class: "demo-tray"}, rows));
    draw();
    // Спершу кубики стають на місця, а тоді між сторінками починають літати посилання.
    setTimeout(() => { phase = 1; if (!box.classList.contains("perfect")) draw(); field?.setLinks(links); }, 1700);
    document.fonts?.load('600 480px "IBM Plex Sans"', "100").then(() => (window.requestIdleCallback || setTimeout)(() => window.seoCubes?.prepare(100))).catch(() => {});
    // Кожна літера адреси пускає хвилю по кубиках: форма й карта — одне ціле.
    return () => { if (performance.now() - rippled < 260) return; rippled = performance.now(); field?.ripple(Math.floor(Math.random() * pages)); };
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
    if (first) { field.addEventListener("input", demo($("demo"))); field.focus(); return; }
    show(data);
  }
  start().catch(fail);
})();
