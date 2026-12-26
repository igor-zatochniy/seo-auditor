"use strict";
// Сторінка аудиту: хід обходу, план правок, робота, результат і всі дані.
(() => {
  const {h, api, ready, guard, toast, fail, copy, count, number, form, at, span, confirmDelete} = window.seo;
  const M = window.seoPlan;
  const id = location.pathname.match(/^\/audits\/([a-f0-9-]{36})$/i)?.[1];
  const root = document.getElementById("audit"), data = document.getElementById("data");
  const STAGES = ["plan", "work", "result", "data"];
  const PRIORITIES = ["critical", "high", "medium", "low"];
  const state = {run: null, overview: null, plan: new Map(), checking: null, newer: null, stage: "plan", picked: new Set(), notes: {}, sel: "", tile: null, whole: false, later: false, review: false, rows: 5, compare: null, undo: null, check: null};
  const parts = {};
  let polling;

  const issues = () => state.overview.issues;
  const issue = key => issues().find(item => item.id === key);
  const real = () => issues().filter(item => !item.review);
  const working = () => issues().map(item => state.plan.get(item.id)).filter(item => item && item.state !== "confirmed");
  const inWork = key => { const item = state.plan.get(key); return item && item.state !== "confirmed"; };
  const score = value => value == null ? "—" : String(M.whole(value));
  const setPlan = list => { state.plan = new Map(list.map(item => [item.id, item])); };
  const fill = (node, ...children) => node.replaceChildren(...children.flat(2).filter(child => child != null && child !== false && child !== ""));
  const button = (label, onclick, cls, props) => h("button", {type: "button", class: cls, onclick, ...props}, label);

  // ---------- Хід аудиту ----------
  const NOTICES = {
    redirect_followed: info => `Адреса ${info.from} перенаправляє на ${info.to}. Це той самий сайт, тому обхід виконано з кінцевої адреси.`,
    redirect_external: info => `Адреса ${info.from} перенаправляє${info.http ? ` (HTTP ${info.http})` : ""} на інший сайт: ${info.to}. Перевірено лише редирект.`,
    throttled: info => `Сайт ${info.host} обмежує кількість запитів. ${info.pace > 0 ? `Зараз це близько ${info.pace < 10 ? info.pace.toFixed(1).replace(".", ",") : Math.round(info.pace)} за хвилину` : "Програма підбирає темп, який він дозволяє"}: якщо швидше, він відповідає помилками.`,
    rate_limited: () => "Сервер стабільно обмежує запити. Обхід зупинено, щоб не записати хибні помилки. Продовжте аудит пізніше: перевірені сторінки збережено.",
    offline: info => `Немає зв’язку із сайтом ${info.host}. Перевірте інтернет: аудит продовжиться сам, щойно зв’язок з’явиться.`,
    unreachable: () => "Зв’язок із сайтом зник і не відновився за пів години, тому обхід зупинено. Перевірте інтернет і продовжте аудит.",
  };
  const TONES = ["critical", "high", "medium", "low"];

  function runningScreen() {
    const label = h("p", {class: "run-label"}), title = h("h1", {"aria-live": "polite"}, "Починаємо обхід"), percent = h("strong", {class: "score"}, "0%"), eta = h("p", {class: "eta"});
    const line = h("i"), extra = h("i"), second = h("div", {class: "bar thin", hidden: true}, extra);
    const bar = h("div", {class: "run-bars", role: "progressbar", "aria-valuemin": 0, "aria-valuemax": 100, "aria-label": "Хід аудиту"}, h("div", {class: "bar thin"}, line), second);
    const map = h("div", {class: "live-map", role: "img", "aria-label": "Карта сайту заповнюється під час обходу"}), found = h("ul", {class: "live-found"}), note = h("p", {class: "note", role: "status", hidden: true});
    const stop = button("Зупинити", guard(async () => { stop.disabled = true; stop.textContent = "Зупиняємо…"; await api(`/api/audits/${id}/cancel`, {}); }));
    let last = false, marks = [];
    // Темп перевірки файлів залежить від чужих серверів, тому прогноз — за останню хвилину.
    // Довше трьох хвилин програма на цьому кроці не чекає.
    const left = resources => {
      const now = Date.now();
      marks = [...marks.filter(mark => now - mark[0] < 60000), [now, resources.checked]];
      const [since, was] = marks[0], pace = (resources.checked - was) / (now - since);
      return now - since > 8000 && pace > 0 ? Math.min(180, (resources.total - resources.checked) / pace / 1000) : 0;
    };
    root.replaceChildren(h("section", {class: "running"}, h("div", {class: "run-head"}, h("div", null, label, title), h("div", {class: "run-count"}, percent, eta)), bar, note,
      h("div", {class: "run-body"}, map, h("div", {class: "run-found"}, h("h2", null, "Уже знайдено"), found, h("div", {class: "run-actions"}, h("a", {class: "button primary", href: "/"}, "Продовжити у фоні"), stop)))));
    return (p, live) => {
      label.textContent = live.label;
      document.title = `${Math.round(p.percentage)}% · ${live.label}`;
      last = last || Boolean(p.resources);
      const done = last && !p.resources, share = done ? 100 : p.resources ? 100 * p.resources.checked / Math.max(1, p.resources.total) : p.percentage;
      title.textContent = done ? "Рахуємо підсумок" : last ? "Картинки й посилання" : live.checked ? `Перевірено ${count(live.checked, "сторінку", "сторінки", "сторінок")}` : "Починаємо обхід";
      percent.textContent = Math.round(share) + "%";
      line.style.width = (last ? 100 : share) + "%";
      extra.style.width = (last ? share : 0) + "%";
      second.hidden = !live.resources;
      bar.setAttribute("aria-valuenow", Math.round(share));
      const seconds = p.resources ? left(p.resources) : p.remaining_seconds, queue = p.resources ? `${number(p.resources.checked)} з ${number(p.resources.total)}` : p.remaining ? `у черзі ${count(p.remaining, "сторінка", "сторінки", "сторінок")}` : "";
      eta.textContent = done ? "" : [live.resources && (last ? "Крок 2 з 2" : "Крок 1 з 2"), seconds && `ще ${span(seconds)}`, queue].filter(Boolean).join(", ");
      // На другому кроці сторінки вже перевірено: зупинка завершує аудит, а не перериває.
      if (!stop.disabled) stop.textContent = last ? "Пропустити цей крок" : "Зупинити";
      const info = p.offline_host ? {kind: "offline", host: p.offline_host} : p.throttled_host ? {kind: "throttled", host: p.throttled_host, pace: p.pages_per_minute} : null;
      note.hidden = !info;
      note.textContent = info ? NOTICES[info.kind](info) : "";
      const waiting = Math.min(Math.max(0, p.remaining || 0), Math.max(0, 600 - live.tiles.length));
      map.classList.toggle("small", live.tiles.length + waiting > 160);
      while (map.children.length > live.tiles.length + waiting) map.lastChild.remove();
      while (map.children.length < live.tiles.length + waiting) map.append(h("i"));
      live.tiles.forEach((tone, i) => { map.children[i].className = TONES[tone] || "good"; });
      for (let i = live.tiles.length; i < map.children.length; i++) map.children[i].className = "";
      found.replaceChildren(...live.found.map(item => h("li", null, h("i", {class: "dot " + item.priority}), h("span", null, item.title), h("b", null, number(item.count)))));
      if (!live.found.length) found.append(h("li", {class: "muted"}, live.checked ? "На самих сторінках явних помилок немає. Дублікати, картинки й посилання порахуємо наприкінці." : "Перші сторінки ось-ось з’являться"));
    };
  }

  async function follow() {
    const draw = runningScreen();
    for (;;) {
      const [p, live] = await Promise.all([api(`/api/audits/${id}/progress`), api(`/api/audits/${id}/live`)]);
      draw(p, live);
      if (p.run.status !== "running") return;
      await window.seo.wait(1000);
    }
  }

  // ---------- Завантаження підсумку ----------
  async function load() {
    const answer = await api(`/api/audits/${id}/overview`);
    if (answer.parent) { location.replace(`/audits/${answer.parent}#work`); return false; }
    state.run = answer.run; state.overview = answer.overview; state.checking = answer.checking; state.newer = answer.newer; state.compare = null;
    setPlan(answer.plan);
    state.picked = new Set(savedPicks().filter(key => issue(key) && !inWork(key)));
    if (!state.picked.size) for (const item of real()) if (item.main && !inWork(item.id)) state.picked.add(item.id);
    if (!state.picked.size && !working().length) for (const item of real().slice(0, 5)) if (!inWork(item.id)) state.picked.add(item.id);
    state.later = !real().some(item => item.main);
    document.title = `${state.overview.label} · SEO Auditor`;
    return true;
  }
  const PICKS = "seo-picks-" + id;
  function savedPicks() { try { return JSON.parse(sessionStorage.getItem(PICKS)) || []; } catch { return []; } }
  function savePicks() { try { sessionStorage.setItem(PICKS, JSON.stringify([...state.picked])); } catch {} }

  // ---------- Каркас ----------
  function skeleton() {
    const o = state.overview, run = state.run;
    const exports = [["issues-html", "Список проблем, HTML"], ["issues-csv", "Список проблем, CSV"], ["html", "Усі дані, HTML"], ["csv", "Усі дані, CSV"]];
    const menu = (label, name, items) => h("details", {class: "menu", name: "audit-menu"}, h("summary", {class: "button", "aria-label": name}, label), h("div", null, items));
    parts.tabs = h("nav", {class: "stages", "aria-label": "Етапи"});
    parts.notes = h("div", {class: "notes"});
    parts.band = band();
    parts.list = h("section", {class: "fixes", "aria-label": "Список правок"});
    parts.map = h("div", {class: "card map"});
    parts.detail = h("div", {class: "card detail", "aria-live": "off"});
    parts.board = h("div", {class: "board"}, parts.list, h("section", {class: "side-panel", "aria-label": "Подробиці"}, parts.map, parts.detail));
    parts.result = h("section", {class: "result"});
    root.replaceChildren(
      h("header", {class: "audit-head"}, h("div", null, h("h1", null, o.label), h("span", null, `Аудит ${at(run.started_at)}, ${M.pageWord(o.checked)}`)),
        h("div", {class: "actions"}, button("Копіювати завдання", copyTask), menu("Експорт", "Експорт", exports.map(([format, label]) => h("a", {href: `/api/audits/${id}/export/${format}`, download: ""}, label))),
          menu("⋯", "Інші дії", [button("Повторити аудит", guard(repeat)), button("Як рахується оцінка", explainScore), button("Видалити аудит", () => confirmDelete({...run, label: o.label}, () => location.assign("/")), "danger")]))),
      parts.tabs, parts.notes, parts.band.node, parts.board, parts.result);
    notes();
  }
  document.addEventListener("keydown", event => { const menu = event.key === "Escape" && document.querySelector("details.menu[open]"); if (menu) { menu.open = false; menu.querySelector("summary").focus(); } });
  document.addEventListener("click", event => { for (const menu of document.querySelectorAll("details.menu[open]")) if (!menu.contains(event.target) || event.target.closest(".menu>div")) menu.open = false; });

  function notes() {
    const o = state.overview, run = state.run, list = [];
    const line = (text, ...actions) => list.push(h("div", {class: "note"}, h("p", null, text), ...actions));
    if (o.notice && NOTICES[o.notice.kind]) line(NOTICES[o.notice.kind](o.notice), o.notice.kind === "redirect_external" && button("Перевірити кінцевий сайт", guard(async () => { const next = await api(`/api/audits/${id}/continue-redirect`, {}); location.assign("/audits/" + next.id); }), "primary"));
    if (run.resumable) line(run.status === "canceled" ? "Аудит зупинено, тому оцінка враховує лише перевірені сторінки. Протягом 30 днів його можна продовжити." : "Аудит перервано, тому оцінка враховує лише перевірені сторінки.", button("Продовжити аудит", guard(async () => { await api(`/api/audits/${id}/resume`, {}); location.reload(); }), "primary"));
    else if (o.partial) line(`${o.partial} Оцінка враховує лише перевірені сторінки.`, o.page_limit > 0 && o.page_limit < WHOLE_SITE && !state.newer && button("Перевірити весь сайт", guard(() => repeat(WHOLE_SITE))));
    if (o.files_partial && !run.resumable) line("Перевірено не всі картинки й посилання на інші сайти, тому битих може бути більше.");
    if (o.not_checked) line(`Не вдалося перевірити ${count(o.not_checked.count, "сторінку", "сторінки", "сторінок")}: ${reason(o.not_checked.rows)}. На оцінку вони не вплинули.`);
    if (state.newer) line("Є новіший аудит цього сайту.", h("a", {class: "button", href: "/audits/" + state.newer}, "Відкрити новіший"));
    fill(parts.notes, ...list);
  }
  function reason(rows) {
    const tally = new Map();
    for (const row of rows) { const text = (row.found || "причина невідома").split("\n")[0]; tally.set(text, (tally.get(text) || 0) + 1); }
    const top = [...tally].sort((a, b) => b[1] - a[1])[0][0];
    return top.charAt(0).toLocaleLowerCase("uk") + top.slice(1).replace(/\.$/, "");
  }

  // Смуга з оцінкою живе весь час, щоб числа й шкала змінювалися плавно.
  function band() {
    const now = h("strong", {class: "score"}), next = h("strong", {class: "score next"}), arrow = h("svg", {class: "arrow", viewBox: "0 0 34 24", width: 28, height: 20, "aria-hidden": "true"}, h("path", {d: "M2 12 H31 M22 3 L31 12 L22 21"}));
    const first = h("i"), second = h("i", {class: "next"}), bar = h("div", {class: "bar", role: "img"}, first, second), promise = h("span"), act = h("button", {type: "button", class: "primary big", onclick: () => primary()});
    const node = h("section", {class: "band", "aria-label": "Оцінка й наступна дія"}, h("div", {class: "scores", "aria-live": "polite"}, now, arrow, next), h("div", {class: "band-bar"}, bar, promise), act);
    let primary = () => {};
    const set = (target, value) => {
      const to = value == null ? null : M.whole(value), from = Number(target.dataset.value);
      if (to == null) { target.textContent = "—"; return; }
      target.dataset.value = to;
      cancelAnimationFrame(target.frame);
      if (!Number.isFinite(from) || target.textContent === "" || from === to || matchMedia("(prefers-reduced-motion: reduce)").matches) { target.textContent = to; return; }
      const started = performance.now();
      const step = time => { const k = Math.min(1, (time - started) / 350); target.textContent = Math.round(from + (to - from) * (1 - (1 - k) ** 3)); if (k < 1) target.frame = requestAnimationFrame(step); };
      target.frame = requestAnimationFrame(step);
    };
    return {node, draw({current, target, text, label, run, busy}) {
      const ahead = current != null && target != null && M.whole(target) > M.whole(current);
      set(now, current); set(next, ahead ? target : current);
      arrow.style.display = next.style.display = ahead ? "" : "none";
      first.style.width = (current || 0) + "%"; second.style.width = ahead ? target - current + "%" : "0%";
      bar.setAttribute("aria-label", ahead ? `Зараз ${score(current)}, після плану ${score(target)}` : `Оцінка ${score(current)} зі 100`);
      promise.textContent = text; act.textContent = label || ""; act.hidden = !label; act.disabled = Boolean(busy) || !run; primary = run || (() => {});
    }};
  }

  function draw() {
    const o = state.overview, stage = state.stage, checked = [...state.plan.values()].filter(item => item.state === "confirmed").length;
    const tabs = [["plan", "План", real().filter(item => !inWork(item.id)).length], ["work", "У роботі", working().length], ["result", "Результат", checked], ["data", "Усі дані", null]];
    keepFocus(parts.tabs, () => parts.tabs.replaceChildren(...tabs.map(([key, label, n]) => button([label, n != null && h("span", null, number(n))], () => go(key), "", {"aria-pressed": String(key === stage), "data-key": "stage-" + key}))));
    data.hidden = stage !== "data";
    parts.band.node.hidden = stage === "data";
    parts.board.hidden = stage !== "plan" && stage !== "work";
    parts.result.hidden = stage !== "result";
    if (stage === "data") { window.seoData.open(); return; }
    drawBand();
    if (stage === "result") { drawResult(); return; }
    const order = visible();
    if (!order.includes(state.sel)) state.sel = order[0] || "";
    drawList(); drawMap(); drawDetail();
    root.dataset.score = score(o.score);
  }
  function go(stage, quiet) {
    state.stage = stage; state.tile = null; state.rows = 5;
    if (!quiet) history.replaceState(null, "", "#" + stage);
    draw();
  }
  // Після перемальовування фокус лишається на тій самій правці або кнопці.
  function keepFocus(box, change) {
    const key = box.contains(document.activeElement) && document.activeElement.dataset.key;
    change();
    if (key) box.querySelector(`[data-key="${CSS.escape(key)}"]`)?.focus({preventScroll: true});
  }

  function drawBand() {
    const o = state.overview, now = o.score, stage = state.stage, check = state.check;
    const planned = [...working().map(item => item.id), ...(stage === "plan" ? state.picked : [])];
    const target = planned.length ? M.forecast(issues(), planned) : now;
    const rise = now == null ? 0 : M.whole(target) - M.whole(now);
    if (check) { parts.band.draw({current: now, target, text: check.total ? `Перевіряємо ${number(check.done)} з ${M.pageWord(check.total)}` : "Починаємо перевірку", label: "Зупинити перевірку", run: guard(() => api(`/api/audits/${check.id}/cancel`, {}))}); return; }
    if (stage === "result") { parts.band.draw({current: now, target, text: state.compare?.before ? resultLine() : "", label: state.compare?.before ? "Скопіювати підсумок клієнту" : "", run: copyResult}); return; }
    if (stage === "work") {
      const fixed = working().filter(item => item.state === "fixed" || item.state === "unverified").map(item => item.id);
      const scope = M.recheckScope(o, fixed);
      parts.band.draw({current: now, target, label: fixed.length ? `Перевірити ${M.fixesTaken(fixed.length)}` : working().length ? "Перевірити виправлене" : "",
        text: !working().length ? "" : !fixed.length ? "Позначайте виправлене, а програма це перевірить" : scope.quick ? `Перевіримо лише змінене: ${M.pageWord(scope.pages)}` : "Пройдемо весь сайт ще раз і звіримо кожну правку", run: fixed.length ? recheck : null});
      return;
    }
    const n = state.picked.size, gain = n ? M.fixes(n) : "";
    parts.band.draw({current: now, target, text: !real().length ? "Проблем не знайдено" : !n ? (working().length ? "Усе вибране вже в роботі" : "Виберіть, що виправите") : rise > 0 ? `${gain} ${form(n, "підніме", "піднімуть", "піднімуть")} оцінку на ${M.balls(rise)}` : `${gain} ${form(n, "додасть", "додадуть", "додадуть")} менше бала`,
      label: n ? `Взяти ${M.fixesTaken(n)} в роботу` : real().length ? "Взяти в роботу" : "", run: n ? take : null});
  }

  // ---------- Список ----------
  function groups() {
    if (state.stage === "work") {
      const mine = who => working().map(item => issue(item.id)).filter(item => item.who === who);
      return [["dev", "Розробнику"], ["content", "Контент-менеджеру"]].map(([who, title]) => ({key: who, title: `${title}, ${mine(who).length}`, items: mine(who), open: true, action: ["Копіювати завдання", () => copyFor(mine(who), title === "Розробнику" ? "Завдання розробнику скопійовано" : "Завдання контент-менеджеру скопійовано")]})).filter(group => group.items.length);
    }
    const free = issues().filter(item => !inWork(item.id)), main = free.filter(item => item.main), later = free.filter(item => !item.main && !item.review), review = free.filter(item => item.review);
    const all = main.length && main.every(item => state.picked.has(item.id)), points = Math.round(later.reduce((sum, item) => sum + item.points, 0));
    return [main.length && {key: "main", title: "Спершу це", items: main, open: true, action: [all ? "Зняти всі" : "Вибрати всі", () => pick(all ? [...state.picked].filter(key => !main.some(item => item.id === key)) : [...state.picked, ...main.map(item => item.id)])]},
      later.length && {key: "later", title: main.length ? `Можна пізніше: ${M.fixes(later.length)}${points ? `, ще ${M.balls(points)}` : ""}` : "Що можна покращити", items: later, open: state.later, action: main.length > 0 && [state.later ? "Згорнути" : "Показати", () => { state.later = !state.later; draw(); }]},
      review.length && {key: "review", title: `Перевірте намір: ${review.length}`, about: "Це може бути правильним налаштуванням, тому на оцінку не впливає.", items: review, open: state.review, action: [state.review ? "Згорнути" : "Показати", () => { state.review = !state.review; draw(); }]}].filter(Boolean);
  }
  const visible = () => groups().filter(group => group.open).flatMap(group => group.items.map(item => item.id));

  const STATUS = {todo: ["", "Ще не зроблено"], fixed: ["wait", "Чекає перевірки"], unverified: ["wait", "Не вдалося перевірити"], confirmed: ["ok", "Підтверджено"]};
  function status(item) {
    if (item.state === "left") { const now = issue(item.id); return ["bad", item.reason || (now.once === "setting" ? "Ще не виправлено" : `Ще є на ${count(item.left, "сторінці", "сторінках", "сторінках")}`)]; }
    return STATUS[item.state];
  }
  function row(item) {
    const work = state.stage === "work", taken = state.plan.get(item.id), on = work ? taken.state === "fixed" || taken.state === "unverified" : state.picked.has(item.id), current = item.id === state.sel && !state.tile;
    const [tone, text] = work ? status(taken) : ["gain", item.review ? "" : M.gain(item.points)];
    return h("div", {class: "fix" + (current ? " current" : "")}, item.review ? h("span", {class: "fix-check"}) : h("label", {class: "fix-check"}, h("input", {type: "checkbox", checked: on, "data-key": "check-" + item.id, "aria-label": `${work ? "Виправлено" : "Додати до плану"}: ${item.act}`, onchange: () => toggle(item.id)})),
      h("button", {type: "button", "data-key": "fix-" + item.id, "aria-current": current ? "true" : null, onclick: () => select(item.id)}, h("span", {class: "fix-text"}, h("b", null, item.act), h("small", null, h("i", {class: "dot " + item.priority}), M.meta(item))), h("span", {class: "fix-value " + tone}, text)));
  }
  function drawList() {
    const o = state.overview, list = [];
    if (state.stage === "plan") {
      const free = issues().filter(item => !inWork(item.id)), chosen = [...state.picked].sort().join();
      const chips = M.presets(free);
      if (chips.length > 1) list.push(h("div", {class: "chips"}, h("span", null, "Вибрати"), chips.map(chip => button(`${chip.label}, буде ${score(M.forecast(issues(), [...working().map(item => item.id), ...chip.ids]))}`, () => pick(chip.ids), "", {"data-key": "chip-" + chip.id, "aria-pressed": String([...chip.ids].sort().join() === chosen)}))));
    }
    const found = groups();
    for (const group of found) list.push(h("div", {class: "group"}, h("div", {class: "group-head"}, h("h2", null, group.title), group.action && button(group.action[0], group.action[1], "quiet", {"data-key": "group-" + group.key, "aria-expanded": group.key === "later" || group.key === "review" ? String(group.open) : null})), group.open && group.about && h("p", {class: "group-about"}, group.about), group.open && h("div", {class: "fix-list"}, group.items.map(row))));
    if (!found.length) list.push(state.stage === "work" ? h("div", {class: "blank"}, h("h2", null, "Тут будуть правки, які ви взяли в роботу"), h("p", null, "Програма поділить їх між розробником і контентом, а потім перевірить, чи все виправлено."), button("Перейти до плану", () => go("plan"), "primary"))
      : h("div", {class: "blank"}, h("h2", null, working().length ? "Усі правки вже в роботі" : "Проблем не знайдено"), h("p", null, working().length ? "Позначте виправлене й перевірте результат." : "Серед перевірених сторінок помилок немає."), working().length ? button("Перейти до роботи", () => go("work"), "primary") : button("Повторити аудит", guard(repeat))));
    if (state.stage === "plan") {
      const totals = Object.fromEntries(o.states.map(item => [item.key, item.count])), all = o.states.reduce((sum, item) => sum + item.count, 0);
      list.push(h("details", {class: "checks"}, h("summary", null, `Перевірок: ${all}. Без проблем: ${totals.passed + totals.partial}${totals.insufficient ? `, бракує даних: ${totals.insufficient}` : ""}`),
        h("ul", null, o.unknown.filter(check => check.state !== "partial").map(check => h("li", null, h("b", null, check.title), h("span", null, check.detail))),
          totals.partial > 0 && h("li", null, h("b", null, `Без проблем лише на перевірених сторінках: ${totals.partial}`), h("span", null, "На решті сайту вони ще можуть бути. Повний перелік перевірок є в експорті.")), !o.unknown.length && h("li", null, "Даних вистачило для кожної перевірки."))));
    }
    if (visible().length) list.push(h("p", {class: "keys"}, h("kbd", null, "↑"), h("kbd", null, "↓"), h("span", null, "наступна правка"), h("kbd", null, "Пробіл"), h("span", null, state.stage === "work" ? "виправлено" : "відмітити"), h("kbd", null, "Ctrl Z"), h("span", null, "повернути")));
    keepFocus(parts.list, () => fill(parts.list, ...list));
  }

  function select(key) {
    const changed = key !== state.sel;
    state.sel = key; state.tile = null; state.rows = 5; state.whole = false; drawList(); drawMap(); drawDetail();
    // Нова правка починається із заголовка, а не там, де закінчили читати попередню.
    const panel = parts.detail.parentElement, above = panel.getBoundingClientRect().top - parts.detail.getBoundingClientRect().top;
    if (changed && above > 0) panel.scrollTop -= above + 14;
  }
  function pick(keys) {
    const before = new Set(state.picked);
    state.picked = new Set(keys.filter(key => issue(key) && !issue(key).review && !inWork(key)));
    state.undo = () => { state.picked = before; savePicks(); draw(); };
    savePicks(); draw();
  }
  async function save(items) {
    const answer = await api(`/api/audits/${id}/plan`, {items});
    setPlan(answer.plan);
    draw();
  }
  function toggle(key) {
    state.sel = key; state.tile = null;
    if (state.stage === "plan") {
      const on = state.picked.has(key);
      pick(on ? [...state.picked].filter(other => other !== key) : [...state.picked, key]);
      if (on) toast(`Прибрано з плану: ${issue(key).act}`, undo);
      return;
    }
    const item = state.plan.get(key), next = item.state === "fixed" || item.state === "unverified" ? "todo" : "fixed", before = item.state === "fixed" ? "fixed" : "todo";
    item.state = next;
    draw();
    state.undo = guard(() => save([{id: key, state: before}]));
    guard(save)([{id: key, state: next}]);
  }
  function undo() { const back = state.undo; state.undo = null; toast(""); if (back) back(); }

  const take = guard(async () => {
    const keys = issues().map(item => item.id).filter(key => state.picked.has(key));
    await api(`/api/audits/${id}/plan`, {items: keys.map(key => ({id: key, state: "todo", ...(state.notes[key] ? {note: state.notes[key]} : {})}))}).then(answer => setPlan(answer.plan));
    state.picked.clear(); savePicks();
    state.sel = keys[0];
    go("work");
    const back = guard(async () => { await save(keys.map(key => ({id: key, state: "none"}))); state.picked = new Set(keys); savePicks(); go("plan"); });
    state.undo = back;
    toast(`У роботі ${M.fixes(keys.length)}`, undo);
  });

  // ---------- Повторна перевірка ----------
  const recheck = guard(async () => {
    const waiting = working().filter(item => item.state === "fixed" || item.state === "unverified").map(item => item.id);
    const run = await api(`/api/audits/${id}/recheck`, {});
    if (!run.quick) { location.assign(`/audits/${run.id}#result`); return; }
    await watchCheck(run.id, run.pages, waiting);
  });
  async function watchCheck(check, total, waiting) {
    state.check = {id: check, total, done: 0};
    drawBand();
    for (;;) {
      const p = await api(`/api/audits/${check}/progress`);
      if (p.run.status !== "running") break;
      state.check.done = p.counts.completed + p.counts.failed; state.check.total = p.run.total;
      drawBand();
      await window.seo.wait(600);
    }
    state.check = null;
    const before = state.sel;
    await load();
    state.sel = before;
    const results = waiting.map(key => state.plan.get(key)).filter(Boolean), ok = results.filter(item => item.state === "confirmed").length, left = results.find(item => item.state === "left") || results.find(item => item.state === "unverified");
    if (left && issue(left.id)) state.sel = left.id;
    notes(); draw();
    toast(ok === results.length ? `Підтверджено ${M.fixesTaken(ok)}` : ok ? `Підтверджено ${ok} з ${results.length}. Решта ще потребує уваги` : left?.state === "unverified" ? left.reason : "Поки не виправлено: проблема лишилася на сторінках");
  }
  const WHOLE_SITE = 20000;
  async function repeat(pages) { const run = await api(`/api/audits/${id}/repeat`, pages > 0 ? {max_pages: pages} : {}); location.assign("/audits/" + run.id); }

  // ---------- Карта ----------
  function drawMap() {
    const o = state.overview, current = issue(state.sel), whole = state.whole || !current, grid = parts.grid?.overview === o ? parts.grid : buildMap();
    const targets = new Set(current?.targets || []), levels = M.worst(issues(), [], grid.all);
    grid.title.textContent = whole ? "Уся карта сайту" : current.site && !targets.size ? "Стосується всього сайту" : `Де це: ${M.pageWord(current.pages || targets.size)}`;
    grid.flip.textContent = whole ? "Лише ця правка" : "Уся карта";
    grid.flip.hidden = !current;
    const everywhere = !whole && M.everywhere(current);
    for (const tile of grid.tiles) {
      const hits = whole ? 0 : everywhere ? tile.pages.length : tile.pages.filter(page => targets.has(page[0])).length;
      const {tone, share} = whole ? M.tileTone(tile.pages, levels) : {tone: hits ? current.priority : "off", share: hits / tile.pages.length};
      tile.node.className = "tile " + tone + (state.tile === tile ? " on" : "");
      tile.node.style.setProperty("--share", String(0.4 + 0.6 * share));
    }
  }
  function buildMap() {
    const o = state.overview, model = M.tiles(o.sections), tiles = [];
    const title = h("h2"), flip = button("", () => { state.whole = !state.whole; drawMap(); }, "quiet");
    const rows = model.rows.map(section => h("div", {class: "map-row"}, h("span", {title: section.name}, section.name), h("div", {class: `cols-${model.cols}`}, section.tiles.map(pages => {
      const name = pages.length === 1 ? pages[0][1] : `${pages[0][1]} … ${pages.at(-1)[1]}, ${M.pageWord(pages.length)}`;
      const tile = {pages, node: h("button", {type: "button", title: name, "aria-label": name, onclick: () => { state.tile = state.tile === tile ? null : tile; drawList(); drawMap(); drawDetail(); }})};
      tiles.push(tile);
      return tile.node;
    }))));
    fill(parts.map, h("div", {class: "card-head"}, title, flip), h("div", {class: "map-rows"}, rows), model.size > 1 && h("p", {class: "muted"}, `Один квадрат — ${count(model.size, "сторінка", "сторінки", "сторінок")} поспіль`), !tiles.length && h("p", {class: "muted"}, "Жодної сторінки не перевірено."));
    parts.grid = {overview: o, title, flip, tiles, all: o.sections.flatMap(section => section.pages.map(page => page[0]))};
    return parts.grid;
  }

  // ---------- Подробиці ----------
  const link = (url, text) => /^https?:/i.test(url) ? h("a", {class: "address", href: url, target: "_blank", rel: "noopener noreferrer"}, text) : h("span", {class: "address"}, text);
  // Адреса іншого сайту або іншої версії цього без домену нічого не каже.
  const place = url => !state.overview.origin || url.startsWith(state.overview.origin + "/") ? M.path(url) : url;
  function pageURL(path) { const o = state.overview; return o.origin ? o.origin + path : /^[^/]+\//.test(path) ? "https://" + path : ""; }

  function drawDetail() {
    if (state.tile) { drawPage(); return; }
    const item = issue(state.sel);
    parts.detail.hidden = !item;
    if (!item) return;
    const taken = state.plan.get(item.id), rows = (item.rows || []).filter(entry => entry.url), found = M.firstLine(item), shown = rows.slice(0, state.rows);
    const evidence = entry => { const lines = (entry.found || "").split("\n").filter(Boolean); return lines.slice(0, 4).join("\n") + (lines.length > 4 ? "\n…" : ""); };
    const note = h("input", {type: "text", maxLength: 1000, value: taken?.note || state.notes[item.id] || "", placeholder: "Додасться до завдання", onchange: () => { state.notes[item.id] = note.value; if (taken) guard(async () => { const answer = await api(`/api/audits/${id}/plan`, {items: [{id: item.id, state: "", note: note.value}]}); setPlan(answer.plan); })(); }});
    fill(parts.detail, h("div", null, h("h2", null, item.act), h("p", {class: "why"}, item.why)),
      h("div", {class: "pair"}, found && h("div", null, h("span", null, "Зараз"), h("code", {class: "now"}, found)), h("div", null, h("span", null, "Має бути"), h("code", {class: "want"}, item.want))),
      taken?.state === "unverified" && h("p", {class: "warn"}, taken.reason), item.summary && h("p", null, item.summary), h("p", null, item.fix),
      item.review ? null : h("label", {class: "note-field"}, "Нотатка для виконавця", note),
      shown.length > 0 && h("div", {class: "where"}, h("h3", null, item.count === item.pages && !item.site ? "Сторінки" : "Де саме"), h("ul", null, shown.map(entry => h("li", null, link(entry.url, place(entry.url)), entry.http && entry.http !== "200" && h("b", null, entry.http), evidence(entry) && h("small", null, evidence(entry))))),
        rows.length > shown.length ? button(item.count > 50 ? `Показати 50 із ${number(item.count)}` : `Показати ще ${number(rows.length - shown.length)}`, () => { state.rows = 50; drawDetail(); }, "quiet") : item.count > rows.length && h("a", {class: "more", href: `/api/audits/${id}/export/issues-csv`}, `Усі ${number(item.count)} у CSV`)),
      state.stage === "work" && taken && button("Прибрати з роботи", guard(async () => { const before = taken.state === "fixed" ? "fixed" : "todo", text = taken.note; await save([{id: item.id, state: "none"}]); state.undo = guard(() => save([{id: item.id, state: before, note: text}])); toast(`Прибрано з роботи: ${item.act}`, undo); }), "quiet dim"));
  }

  function drawPage() {
    const tile = state.tile, current = issue(state.sel), on = page => real().filter(item => M.everywhere(item) || item.targets?.includes(page));
    parts.detail.hidden = false;
    const back = current && button("← До правки", () => { state.tile = null; drawList(); drawMap(); drawDetail(); }, "quiet");
    if (tile.pages.length > 1) {
      const bad = tile.pages.map(page => [page, on(page[0])]).filter(([, list]) => list.length);
      fill(parts.detail, h("div", null, h("h2", null, M.pageWord(tile.pages.length)), h("p", {class: "why"}, bad.length ? `З проблемами: ${bad.length}` : "Проблем не знайдено")),
        ...bad.slice(0, 40).map(([page, list]) => button([h("i", {class: "dot " + list[0].priority}), h("span", null, page[1]), h("b", null, number(list.length))], () => { state.tile = {pages: [page], group: tile}; drawDetail(); }, "page-issue")), back);
      return;
    }
    const [key, path, code] = tile.pages[0], list = on(key), url = pageURL(path);
    fill(parts.detail, h("div", null, h("p", {class: "why"}, code ? `Відповідь сервера ${code}` : "Сервер не відповів"), h("h2", {class: "page-path"}, path)), h("p", null, list.length ? `На сторінці ${count(list.length, "проблема", "проблеми", "проблем")}` : "Проблем не знайдено"),
      ...list.map(item => button([h("i", {class: "dot " + item.priority}), h("span", null, item.act)], () => { if (inWork(item.id) !== (state.stage === "work")) state.stage = inWork(item.id) ? "work" : "plan"; if (!item.main) state.later = true; state.tile = null; state.sel = item.id; state.rows = 5; draw(); }, "page-issue")),
      h("div", {class: "actions"}, url && link(url, "Відкрити сторінку"), tile.group ? button("← До сторінок", () => { state.tile = tile.group; drawDetail(); }, "quiet") : back));
  }

  // ---------- Результат ----------
  async function loadCompare(other) { state.compare = await api(`/api/audits/${id}/compare${other ? "?with=" + other : ""}`); if (state.stage === "result") draw(); }
  function resultLine() {
    const {before, after} = state.compare, diff = M.whole(after.score) - M.whole(before.score);
    return diff > 0 ? `Оцінка зросла на ${M.balls(diff)}` : diff < 0 ? `Оцінка впала на ${M.balls(-diff)}` : "Оцінка не змінилася";
  }
  function drawResult() {
    const box = parts.result, c = state.compare;
    if (!c) { fill(box, h("p", {class: "muted"}, "Порівнюємо аудити…")); guard(loadCompare)(); return; }
    if (!c.before) {
      fill(box, h("div", {class: "blank"}, h("h2", null, "Тут з’явиться, що змінилося"), h("p", null, "Виправте щось із плану й перевірте ще раз. Програма порівняє обидва аудити й покаже, що закрито, що лишилося і чи не з’явилося нове."),
        working().length ? button("Перейти до роботи", () => go("work"), "primary") : button("Повторити аудит", guard(repeat), "primary")));
      return;
    }
    const d = c.diff, left = PRIORITIES.reduce((sum, key) => sum + (d.left[key] || 0), 0), total = d.closed + left, unit = Math.max(1, Math.ceil(total / 900));
    const serious = (d.left.critical || 0) + (d.left.high || 0), medium = d.left.medium || 0, small = d.left.low || 0;
    const squares = [["closed", d.closed], ["high", serious], ["medium", medium], ["low", small]].flatMap(([tone, n]) => Array.from({length: n ? Math.max(1, Math.round(n / unit)) : 0}, () => h("i", {class: tone})));
    const title = d.closed ? `Закрито ${number(d.closed)} із ${count(total, "зауваження", "зауважень", "зауважень")}` : d.fresh ? `Нових зауважень: ${number(d.fresh)}` : "Змін поки немає";
    const closed = d.issues.filter(item => item.closed && !item.after), part = d.issues.filter(item => item.closed && item.after), fresh = d.issues.filter(item => item.fresh && !item.closed), next = real().slice().sort((a, b) => Number(b.main) - Number(a.main) || b.points - a.points).slice(0, 5);
    const line = (tone, text, value, cls) => h("li", null, h("i", {class: "dot " + tone}), h("span", null, text), h("b", {class: cls}, value));
    const card = (name, items, about, cls) => h("div", {class: "card " + (cls || "")}, h("h3", null, name), h("ul", null, items), about && h("p", null, about));
    const pick = h("select", {"aria-label": "З яким аудитом порівняти", onchange: () => guard(loadCompare)(pick.value)}, c.candidates.map(side => h("option", {value: side.id, selected: side.id === c.before.id}, side.before_fixes ? `цей аудит до правок, ${score(side.score)}` : `${at(side.at)}, ${score(side.score)}`)));
    fill(box, h("div", {class: "result-head"}, h("h2", null, title), h("div", {class: "legend"}, [["closed", "Закрито", d.closed], ["high", "Важливі", serious], ["medium", "Середні", medium], ["low", "Дрібні", small]].map(([tone, name, n]) => h("span", null, h("i", {class: tone}), `${name} ${number(n)}`)))),
      h("div", {class: "squares", role: "img", "aria-label": `${title}. Лишилося ${number(left)}`}, squares), unit > 1 && h("p", {class: "muted"}, `Один квадрат — ${count(unit, "зауваження", "зауваження", "зауважень")}`),
      h("div", {class: "result-cards"},
        card("Підтверджено", [...closed.map(item => line("good", item.act, M.gain(item.points), "gain")), ...part.map(item => line("medium", item.act, `${number(item.closed)} з ${number(item.before)}`)), !closed.length && !part.length && h("li", {class: "muted"}, "Поки нічого не закрито")], d.fresh ? null : "Нових проблем не з’явилося.", "navy"),
        fresh.length > 0 && card("З’явилося нове", fresh.map(item => line(item.priority, item.title, "+" + number(item.fresh), "bad"))),
        card("Наступні", [...next.map(item => line(item.priority, item.act, M.gain(item.points), "gain")), !next.length && h("li", {class: "muted"}, "Виправляти нічого")], next.length && state.overview.score != null ? `Разом піднімуть оцінку до ${score(M.forecast(issues(), next.map(item => item.id)))}.` : null)),
      d.unseen > 0 && h("p", {class: "muted"}, `Ще ${count(d.unseen, "зауваження", "зауваження", "зауважень")} із попереднього аудиту цього разу не вдалося звірити, тому закритими вони не вважаються.`),
      h("label", {class: "compare-with"}, "Порівняно з", c.candidates.length > 1 ? pick : h("span", null, c.before.before_fixes ? "цим аудитом до правок" : `аудитом ${at(c.before.at)}`)));
  }
  function copyResult() {
    const c = state.compare, d = c.diff, left = PRIORITIES.reduce((sum, key) => sum + (d.left[key] || 0), 0), closed = d.issues.filter(item => item.closed && !item.after), next = real().filter(item => item.main).slice(0, 5);
    const text = [`${state.overview.label}: оцінка ${score(c.before.score)} → ${score(c.after.score)}`, `Закрито ${number(d.closed)} із ${count(d.closed + left, "зауваження", "зауважень", "зауважень")}.`, closed.length ? "\nВиправлено й перевірено:\n" + closed.map(item => "- " + item.act).join("\n") : "", next.length ? "\nДалі:\n" + next.map(item => "- " + item.act).join("\n") : ""].filter(Boolean).join("\n");
    copy(text + "\n", "Підсумок скопійовано");
  }

  // ---------- Завдання, пояснення, команди ----------
  const noteMap = () => ({...state.notes, ...Object.fromEntries([...state.plan.values()].filter(item => item.note).map(item => [item.id, item.note]))});
  function copyFor(list, said) { if (!list.length) { toast("Спершу виберіть правки"); return; } copy(M.task(state.overview.label, list, noteMap()), said); }
  function copyTask() {
    const keys = state.stage === "plan" && state.picked.size ? state.picked : new Set(working().map(item => item.id));
    const list = issues().filter(item => keys.has(item.id));
    copyFor(list, `Завдання скопійовано: ${M.fixes(list.length)}`);
  }
  function explainScore() {
    const dialog = h("dialog", {class: "ask", "aria-label": "Як рахується оцінка"}, h("h2", null, "Як рахується оцінка"), h("p", null, "Спершу сайт має 100 балів. Кожна проблема забирає частину: чим вона важливіша й чим більше сторінок зачіпає, тим більшу."),
      h("ul", null, h("li", null, "Проблема на всіх сторінках забирає 15, 10, 5 або 2 бали залежно від важливості."), h("li", null, "Сторінка, якої Google не може отримати, втрачається повністю: якщо не відповідає половина сайту, це мінус 50."), h("li", null, "Перевірки, для яких бракує даних, на оцінку не впливають.")),
      h("p", null, "Прогноз після плану рахує та сама формула. Це робоча оцінка програми, а не оцінка Google."), h("div", {class: "actions"}, button("Зрозуміло", () => dialog.close(), "primary")));
    dialog.addEventListener("close", () => dialog.remove());
    document.body.append(dialog); dialog.showModal();
  }
  window.seo.commands(() => {
    if (!state.overview) return [];
    const open = key => () => { state.stage = inWork(key) ? "work" : "plan"; const item = issue(key); if (item.review) state.review = true; else if (!item.main) state.later = true; state.sel = key; state.tile = null; state.whole = false; draw(); parts.list.querySelector(".current")?.scrollIntoView({block: "center"}); };
    const commands = [state.picked.size && ["Взяти вибране в роботу", take], working().some(item => item.state === "fixed") && ["Перевірити виправлене", recheck], ["Скопіювати завдання розробнику", () => copyFor(issues().filter(item => item.who === "dev" && (state.picked.has(item.id) || inWork(item.id))), "Завдання розробнику скопійовано")],
      ["Скопіювати завдання контент-менеджеру", () => copyFor(issues().filter(item => item.who === "content" && (state.picked.has(item.id) || inWork(item.id))), "Завдання контент-менеджеру скопійовано")], ["Повторити аудит цього сайту", guard(repeat)]].filter(Boolean).map(([title, run]) => ({title, run, kind: "Команда"}));
    for (const chip of M.presets(issues().filter(item => !inWork(item.id)))) commands.push({title: `Вибрати: ${chip.label} ${chip.id === "all" ? form(chip.ids.length, "правка", "правки", "правок") : ""}`.trim(), kind: "Команда", run: () => { go("plan"); pick(chip.ids); }, quiet: true});
    for (const [key, title] of [["plan", "Показати план"], ["work", "Показати роботу"], ["result", "Показати результат"], ["data", "Показати всі дані"]]) if (key !== state.stage) commands.push({title, kind: "Перехід", run: () => go(key)});
    for (const item of issues()) commands.push({title: item.act, words: `${item.title} ${item.key} ${item.key.replaceAll("_", " ")} ${(item.rows || []).slice(0, 5).map(entry => entry.http).join(" ")}`, kind: "Правка", run: open(item.id), quiet: true});
    for (const button of document.querySelectorAll(".view-tabs button:not([hidden])")) commands.push({title: button.textContent, words: "дані таблиця", kind: "Дані", quiet: true, run: () => { go("data"); window.seoData.open(button.id.slice(4)); }});
    for (const section of state.overview.sections) for (const page of section.pages) commands.push({title: page[1], kind: "Сторінка", quiet: true, run: () => { if (state.stage !== "plan" && state.stage !== "work") state.stage = "plan"; state.tile = {pages: [page]}; draw(); }});
    return commands;
  });

  document.addEventListener("keydown", event => {
    if (!state.overview || document.querySelector("dialog[open]") || event.altKey) return;
    const target = event.target, typing = target.matches("input:not([type=checkbox]),textarea,select");
    if ((event.ctrlKey || event.metaKey) && event.code === "KeyZ" && !typing) { if (state.undo) { event.preventDefault(); undo(); } return; }
    if (typing || event.ctrlKey || event.metaKey || state.stage !== "plan" && state.stage !== "work") return;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      const order = visible(), next = order[order.indexOf(state.sel) + (event.key === "ArrowDown" ? 1 : -1)];
      if (!order.length) return;
      event.preventDefault();
      if (next) select(next);
      const node = parts.list.querySelector(`[data-key="fix-${CSS.escape(state.sel)}"]`);
      node?.focus({preventScroll: true}); node?.scrollIntoView({block: "nearest"});
    } else if (event.code === "Space" && (target === document.body || target.dataset.key?.startsWith("fix-"))) {
      const key = target.dataset.key?.slice(4) || state.sel;
      if (key && issue(key) && !issue(key).review) { event.preventDefault(); toggle(key); }
    }
  });
  window.addEventListener("hashchange", () => { const stage = location.hash.slice(1); if (state.overview && STAGES.includes(stage)) go(stage, true); });

  async function start() {
    const wanted = location.hash.slice(1).split("&")[0];
    await ready;
    if (!id) return;
    const run = await api(`/api/audits/${id}`);
    let watched = false;
    if (run.status === "running" && !run.resumable) { watched = true; await follow(); }
    root.replaceChildren(h("section", {class: "running"}, h("p", {class: "run-label", role: "status"}, watched ? "Рахуємо оцінку й складаємо план…" : "Відкриваємо аудит…")));
    if (!await load()) return;
    skeleton();
    state.stage = STAGES.includes(wanted) ? wanted : working().length ? "work" : "plan";
    draw();
    if (state.checking) guard(watchCheck)(state.checking, 0, working().filter(item => item.state === "fixed" || item.state === "unverified").map(item => item.id));
  }
  start().catch(error => { root.replaceChildren(h("div", {class: "blank"}, h("h2", null, "Не вдалося відкрити аудит"), h("p", null, error.message), h("a", {class: "button", href: "/"}, "На головну"))); });
})();
