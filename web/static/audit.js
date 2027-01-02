"use strict";
// Сторінка аудиту: хід обходу, план правок, робота, результат і всі дані.
(() => {
  const {h, api, ready, guard, toast, fail, copy, count, number, form, at, confirmDelete} = window.seo;
  const M = window.seoPlan;
  const id = location.pathname.match(/^\/audits\/([a-f0-9-]{36})$/i)?.[1];
  const root = document.getElementById("audit"), data = document.getElementById("data");
  const STAGES = ["plan", "work", "result", "data"];
  const PRIORITIES = ["critical", "high", "medium", "low"];
  const state = {run: null, overview: null, plan: new Map(), since: null, checking: null, newer: null, stage: "plan", picked: new Set(), notes: {}, sel: "", tile: null, map: false, whole: false, open: new Set(), rows: null, compare: null, undo: null, check: null, values: null, byValue: false};
  const parts = {};
  let board = {items: [], working: [], groups: {}};

  const issues = () => state.overview.issues;
  // Правка на екрані може закривати кілька знахідок звіту: ids перелічує їх усі.
  const issue = key => board.items.find(item => item.id === key);
  const real = () => board.items.filter(item => !item.review && item.id !== "gone");
  const inWork = item => M.isActive(item, state.plan);
  const working = () => board.working;
  const free = () => M.order(board.groups);
  const picked = () => free().filter(item => state.picked.has(item.id));
  const idsOf = items => [...new Set(items.flatMap(item => item.ids))];
  const setPlan = list => {
    state.plan = new Map(list.map(item => [item.id, item]));
    board = M.board({issues: issues(), plan: state.plan, since: state.since, started: state.run.started_at, values: state.values, byValue: state.byValue});
    window.seo.currentSite(state.overview.site_key, state.newer ? null : {score: state.overview.score, fresh: board.groups.fresh.length > 0, running: false});
  };
  // Стан правки визначає та її частина, що далі від завершення.
  const STEPS = ["left", "todo", "unverified", "fixed"];
  function taken(item) {
    const entries = item.ids.map(key => state.plan.get(key)).filter(entry => entry && STEPS.includes(entry.state)).sort((a, b) => STEPS.indexOf(a.state) - STEPS.indexOf(b.state));
    return entries.length ? {...entries[0], left: entries.reduce((sum, entry) => sum + entry.left, 0), note: entries.find(entry => entry.note)?.note || ""} : null;
  }
  const isFixed = item => ["fixed", "unverified"].includes(taken(item).state);
  const score = value => value == null ? "—" : String(M.whole(value));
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

  async function follow(screen) {
    for (;;) {
      const [p, live] = await Promise.all([api(`/api/audits/${id}/progress`), api(`/api/audits/${id}/live`)]);
      screen.draw(p, live);
      if (p.run.status !== "running") return;
      await window.seo.wait(1000);
    }
  }

  // ---------- Завантаження підсумку ----------
  async function load() {
    const answer = await api(`/api/audits/${id}/overview`);
    if (answer.parent) { location.replace(`/audits/${answer.parent}#work`); return false; }
    state.run = answer.run; state.overview = answer.overview; state.since = answer.since; state.checking = answer.checking; state.newer = answer.newer; state.compare = null;
    state.values = answer.values || null; state.byValue = Boolean(state.values) && savedOrder() === "value";
    setPlan(answer.plan);
    state.picked = new Set((savedPicks() || M.starters(board.groups)).filter(key => free().some(item => item.id === key)));
    document.title = `${state.overview.label} · SEO Auditor`;
    return true;
  }
  const PICKS = "seo-picks-" + id;
  function savedPicks() { try { return JSON.parse(sessionStorage.getItem(PICKS)); } catch { return null; } }
  // Порядок плану — звичка людини, а не властивість аудиту.
  const ORDER = "seo-plan-order";
  function savedOrder() { try { return localStorage.getItem(ORDER); } catch { return null; } }
  function orderBy(byValue) {
    if (state.byValue === byValue) return;
    try { localStorage.setItem(ORDER, byValue ? "value" : "points"); } catch {}
    const chosen = new Set(idsOf(picked()));
    state.byValue = byValue;
    setPlan([...state.plan.values()]);
    // Набір вибраних правок лишається тим самим, хоча зниклі сторінки в іншому порядку стоять інакше.
    state.picked = new Set(free().filter(item => item.ids.some(key => chosen.has(key))).map(item => item.id));
    savePicks(); draw();
  }
  function savePicks() { try { sessionStorage.setItem(PICKS, JSON.stringify([...state.picked])); } catch {} }

  // ---------- Каркас ----------
  function skeleton() {
    const o = state.overview, run = state.run;
    const exports = [["issues-html", "Список проблем, HTML"], ["issues-csv", "Список проблем, CSV"], ["html", "Усі дані, HTML"], ["csv", "Усі дані, CSV"]];
    const menu = (label, name, items) => h("details", {class: "menu", name: "audit-menu"}, h("summary", {class: "button", "aria-label": name}, label), h("div", null, items));
    parts.tabs = h("nav", {class: "stages", "aria-label": "Розділи аудиту"});
    parts.notes = h("div", {class: "notes"});
    parts.band = band();
    parts.list = h("section", {class: "fixes", "aria-label": "Список правок"});
    parts.detail = h("div", {class: "detail", "aria-live": "off"});
    parts.map = h("div", {class: "map"});
    parts.board = h("div", {class: "board"}, parts.list, h("section", {class: "side-panel", "aria-label": "Подробиці"}, parts.detail, parts.map));
    parts.result = h("section", {class: "result"});
    root.replaceChildren(
      h("header", {class: "audit-head"}, h("h1", null, o.label), parts.tabs, h("p", null, `${M.pageWord(o.checked)}, ${window.seo.ago(run.started_at)}`),
        h("div", {class: "actions"}, menu("Експорт", "Експорт", [button("Звіт для клієнта, PDF", guard(clientReport)), exports.map(([format, label]) => h("a", {href: exportAddress(format), download: ""}, label))].flat()),
          menu("⋯", "Інші дії", [button("Копіювати завдання", copyTask), button("Повторити аудит", guard(repeat)), button("Як рахується оцінка", explainScore), button("Видалити аудит", () => confirmDelete({...run, label: o.label}, () => location.assign("/")), "danger")]))),
      parts.notes, parts.band.node, parts.board, parts.result);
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

  // Оцінка живе весь час, щоб після перевірки число змінилося плавно.
  function band() {
    const now = h("strong", {class: "score"}), was = h("span", {class: "was"}), title = h("p", {class: "headline"}), about = h("p", {class: "about"}), act = h("button", {type: "button", class: "primary big", onclick: () => primary()});
    const node = h("section", {class: "band", "aria-label": "Оцінка й наступна дія"}, h("div", {class: "scores"}, now, was), h("div", {class: "band-text", "aria-live": "polite"}, title, about), act);
    let primary = () => {};
    const set = value => {
      const to = value == null ? null : M.whole(value), from = Number(now.dataset.value);
      if (to == null) { now.textContent = "—"; return; }
      now.dataset.value = to;
      cancelAnimationFrame(now.frame);
      if (!Number.isFinite(from) || now.textContent === "" || from === to || matchMedia("(prefers-reduced-motion: reduce)").matches) { now.textContent = to; return; }
      const started = performance.now();
      const step = time => { const k = Math.min(1, (time - started) / 350); now.textContent = Math.round(from + (to - from) * (1 - (1 - k) ** 3)); if (k < 1) now.frame = requestAnimationFrame(step); };
      now.frame = requestAnimationFrame(step);
    };
    return {node, draw({current, before, text, note, label, run}) {
      set(current);
      was.textContent = before != null && current != null && M.whole(before) !== M.whole(current) ? `було ${M.whole(before)}` : "";
      title.textContent = text; about.textContent = note || ""; about.hidden = !note;
      act.textContent = label || ""; act.hidden = !label; act.disabled = !run; primary = run || (() => {});
    }};
  }

  function draw() {
    const stage = state.stage, checked = [...state.plan.values()].filter(item => item.state === "confirmed").length;
    const tabs = [["plan", "План", free().length], ["work", "У роботі", working().length], ["result", "Результат", checked], ["data", "Усі дані", 0]];
    keepFocus(parts.tabs, () => parts.tabs.replaceChildren(...tabs.map(([key, label, n]) => button([label, n > 0 && h("span", null, number(n))], () => go(key), "", {"aria-pressed": String(key === stage), "data-key": "stage-" + key}))));
    data.hidden = stage !== "data";
    parts.band.node.hidden = stage === "data";
    parts.board.hidden = stage !== "plan" && stage !== "work";
    parts.result.hidden = stage !== "result";
    if (stage === "data") { window.seoData.open(); return; }
    drawBand();
    if (stage === "result") { drawResult(); return; }
    const shown = visible();
    if (!shown.includes(state.sel)) state.sel = shown[0] || "";
    drawList(); drawPanel();
  }
  function drawPanel() { drawDetail(); drawMap(); }
  function go(stage, quiet) {
    state.stage = stage; state.tile = null; state.rows = null;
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
    const now = state.overview.score, stage = state.stage, check = state.check, work = working(), chosen = stage === "plan" ? picked() : [];
    const planned = work.length ? M.forecast(issues(), idsOf(work)) : null, after = M.forecast(issues(), idsOf([...work, ...chosen]));
    const show = (text, note, label, run) => parts.band.draw({current: now, before: state.since?.score, text, note, label, run});
    if (check) return show("Перевіряємо виправлене", check.total ? `${number(check.done)} з ${M.pageWord(check.total)}` : "Починаємо", "Зупинити перевірку", guard(() => api(`/api/audits/${check.id}/cancel`, {})));
    if (stage === "result") return state.compare?.before ? show(resultLine(), "", "Скопіювати підсумок клієнту", copyResult) : show(state.compare ? "Поки немає з чим порівняти" : "", "");
    if (stage === "work") {
      if (!work.length) return show("У роботі поки нічого", "");
      const fixed = work.filter(isFixed), scope = M.recheckScope(state.overview, idsOf(fixed)), rise = now != null && M.whole(planned) > M.whole(now);
      return show(`У роботі ${M.fixes(work.length)}${rise ? `, оцінка стане ${M.whole(planned)}` : ""}`,
        !fixed.length ? "Позначайте виправлене, а програма це перевірить." : scope.quick ? `Перевіримо лише змінене: ${M.pageWord(scope.pages)}.` : "Пройдемо весь сайт ще раз і звіримо кожну правку.",
        fixed.length ? `Перевірити ${M.fixesTaken(fixed.length)}` : "Перевірити виправлене", fixed.length ? recheck : null);
    }
    if (!free().length) return show(work.length ? "Усі правки вже в роботі" : board.groups.off.length || board.groups.review.length ? "Виправляти нічого" : "Проблем не знайдено", "");
    const {title, about} = M.headline({now, working: planned, after, picked: chosen, groups: board.groups, partial: Boolean(state.overview.partial || state.run.resumable), since: state.since, date: state.since ? new Date(state.since.at).toLocaleDateString("uk-UA") : "", byValue: state.byValue});
    show(title, about, chosen.length ? "Взяти в роботу" : "Виберіть правки", chosen.length ? take : null);
  }

  // ---------- Список ----------
  const FOLDED = ["small", "review", "off"];
  function groups() {
    if (state.stage === "work") return [["dev", "Розробнику"], ["content", "Контент-менеджеру"]].map(([who, title]) => {
      const items = working().filter(item => item.who === who);
      return {key: who, title, items, open: true, action: ["Копіювати завдання", () => copyFor(items, `Завдання скопійовано: ${M.fixes(items.length)}`)]};
    }).filter(group => group.items.length);
    const g = board.groups, sum = items => M.gain(M.total(items));
    return [["fresh", "Нове з минулого аудиту", ""], ["hot", "Серйозне", sum(g.hot)], ["spot", "Точкові помилки", sum(g.spot)], ["best", state.byValue ? "Найцінніше" : "Покращення", state.byValue ? "" : sum(g.best)], ["small", `${state.byValue ? "Решта" : "Дрібниці"}, ${g.small.length}`, state.byValue ? "" : sum(g.small)], ["review", `Перевірте намір, ${g.review.length}`, ""], ["off", `Не критично, ${g.off.length}`, ""]]
      .map(([key, title, value]) => ({key, title, value, items: g[key], fold: FOLDED.includes(key), open: !FOLDED.includes(key) || state.open.has(key),
        about: key === "review" ? "Це може бути правильним налаштуванням, тому на оцінку не впливає." : key === "off" ? "Ви вирішили цього не виправляти. В оцінці ці знахідки враховано." : ""})).filter(group => group.items.length);
  }
  const visible = () => groups().filter(group => group.open).flatMap(group => group.items.map(item => item.id));

  const STATUS = {todo: ["", "Ще не зроблено"], fixed: ["wait", "Чекає перевірки"], unverified: ["wait", "Не вдалося перевірити"], confirmed: ["ok", "Підтверджено"]};
  function status(item) {
    const entry = taken(item);
    if (entry.state === "left") return ["bad", entry.reason || (item.once === "setting" ? "Ще не виправлено" : `Ще є на ${count(entry.left, "сторінці", "сторінках", "сторінках")}`)];
    return STATUS[entry.state];
  }
  function row(item, group) {
    const work = state.stage === "work", current = item.id === state.sel && !state.tile, plain = group.key === "review" || group.key === "off";
    const [tone, text] = work ? status(item) : ["", group.key === "fresh" || plain ? "" : !state.byValue ? M.gain(item.points) : item.value > 0 || !item.site ? M.worth(state.values, item.value) : "весь сайт"];
    return h("div", {class: "fix" + (current ? " current" : "")}, plain ? h("span", {class: "fix-check"}) : h("label", {class: "fix-check"}, h("input", {type: "checkbox", checked: work ? isFixed(item) : state.picked.has(item.id), "data-key": "check-" + item.id, "aria-label": `${work ? "Виправлено" : "Додати до плану"}: ${item.act}`, onchange: () => toggle(item.id)})),
      h("button", {type: "button", "data-key": "fix-" + item.id, "aria-current": current ? "true" : null, onclick: () => select(item.id)}, h("span", {class: "fix-text"}, h("b", null, item.act), h("span", null, M.where(item))), h("span", {class: "fix-value " + tone}, text)));
  }
  function drawList() {
    const o = state.overview, list = [], found = groups();
    if (state.values && state.stage === "plan") list.push(h("div", {class: "order", role: "group", "aria-label": "Порядок правок"},
      button("За балами", () => orderBy(false), "", {"aria-pressed": String(!state.byValue), "data-key": "order-points"}),
      button(state.values.basis === "money" ? "За грошима" : "За кліками", () => orderBy(true), "", {"aria-pressed": String(state.byValue), "data-key": "order-value"}),
      state.byValue && h("p", {class: "group-about"}, `Число — скільки сторінки з цією проблемою приносять із Google за місяць. Дані від ${new Date(state.values.imported_at).toLocaleDateString("uk-UA")}.`)));
    const fold = key => { if (!state.open.delete(key)) state.open.add(key); draw(); };
    for (const group of found) {
      const name = [h("span", null, group.title), group.value && h("span", {class: "sum"}, group.value)];
      list.push(h("div", {class: `group group-${group.key}`}, h("div", {class: "group-head"}, h("h2", null, group.fold ? button([name[0], window.seo.icon("M7 5 L11 9 L7 13", 14), name[1]], () => fold(group.key), "fold", {"data-key": "group-" + group.key, "aria-expanded": String(group.open)}) : name), group.action && button(group.action[0], group.action[1], "quiet", {"data-key": "copy-" + group.key})),
        group.open && group.about && h("p", {class: "group-about"}, group.about), group.open && group.items.map(item => row(item, group))));
    }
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
    state.sel = key; state.tile = null; state.rows = null; state.whole = false; drawList(); drawPanel();
    // Нова правка починається із заголовка, а не там, де закінчили читати попередню.
    const panel = parts.detail.parentElement, above = panel.getBoundingClientRect().top - parts.detail.getBoundingClientRect().top;
    if (changed && above > 0) panel.scrollTop -= above + 14;
  }
  function pick(keys) {
    const before = new Set(state.picked), allowed = new Set(free().map(item => item.id));
    state.picked = new Set(keys.filter(key => allowed.has(key)));
    state.undo = () => { state.picked = before; savePicks(); draw(); };
    savePicks(); draw();
  }
  async function save(items) {
    const answer = await api(`/api/audits/${id}/plan`, {items});
    setPlan(answer.plan);
    draw();
  }
  // restore запам'ятовує рішення щодо знахідок і повертає функцію, яка їх відновить.
  function restore(ids) {
    const before = ids.map(key => {
      const entry = state.plan.get(key), known = entry && entry.state !== "confirmed";
      return {id: key, state: !known ? "none" : ["fixed", "ignored"].includes(entry.state) ? entry.state : "todo", ...(entry?.note ? {note: entry.note} : {})};
    });
    return guard(() => save(before));
  }
  function toggle(key) {
    const item = issue(key);
    state.sel = key; state.tile = null;
    if (state.stage === "plan") {
      const on = state.picked.has(key);
      pick(on ? [...state.picked].filter(other => other !== key) : [...state.picked, key]);
      if (on) toast(`Прибрано з плану: ${item.act}`, undo);
      return;
    }
    const next = isFixed(item) ? "todo" : "fixed", back = restore(item.ids);
    for (const one of item.ids) if (state.plan.has(one)) state.plan.get(one).state = next;
    draw();
    state.undo = back;
    guard(save)(item.ids.map(one => ({id: one, state: next})));
  }
  // Відкладене не повертається щомісяця, доки серед нього не з'явиться нове.
  const dismiss = guard(async item => {
    const back = restore(item.ids), off = board.groups.off.includes(item), at = visible().indexOf(item.id);
    await save(item.ids.map(key => ({id: key, state: off ? "none" : "ignored"})));
    if (!off) { state.sel = visible()[Math.min(at, visible().length - 1)] || ""; state.rows = null; draw(); }
    state.undo = back;
    toast(off ? `Повернуто до плану: ${item.act}` : item.review ? "Більше про це не питатимемо" : `Не критично: ${item.act}`, undo);
  });
  function undo() { const back = state.undo; state.undo = null; toast(""); if (back) back(); }

  const take = guard(async () => {
    const items = picked(), keys = items.map(item => item.id), ids = idsOf(items), notes = Object.fromEntries(items.flatMap(item => item.ids.map(key => [key, state.notes[item.id]])));
    await api(`/api/audits/${id}/plan`, {items: ids.map(key => ({id: key, state: "todo", ...(notes[key] ? {note: notes[key]} : {})}))}).then(answer => setPlan(answer.plan));
    state.picked.clear(); savePicks();
    state.sel = working().find(item => item.ids.includes(ids[0]))?.id || "";
    go("work");
    state.undo = guard(async () => { await save(ids.map(key => ({id: key, state: "none"}))); state.picked = new Set(keys); savePicks(); go("plan"); });
    toast(`У роботі ${M.fixes(working().length)}`, undo);
  });

  // ---------- Повторна перевірка ----------
  const recheck = guard(async () => {
    const waiting = idsOf(working().filter(isFixed)).filter(key => state.plan.has(key));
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
    const next = left && board.items.find(item => item.ids.includes(left.id));
    if (next) state.sel = next.id;
    notes(); draw();
    toast(ok === results.length ? `Підтверджено ${M.fixesTaken(ok)}` : ok ? `Підтверджено ${ok} з ${results.length}. Решта ще потребує уваги` : left?.state === "unverified" ? left.reason : "Поки не виправлено: проблема лишилася на сторінках");
  }
  const WHOLE_SITE = 20000;
  async function repeat(pages) { const run = await api(`/api/audits/${id}/repeat`, pages > 0 ? {max_pages: pages} : {}); location.assign("/audits/" + run.id); }

  // ---------- Карта ----------
  function drawMap() {
    parts.map.hidden = !state.map;
    if (!state.map) return;
    const o = state.overview, current = issue(state.sel), whole = state.whole || !current, grid = parts.grid?.overview === o ? parts.grid : buildMap();
    const targets = new Set(current?.targets || []), levels = M.worst(real(), [], grid.all);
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
  function showMap(on) {
    state.map = on;
    if (!on) { state.tile = null; state.whole = false; }
    drawList(); drawPanel();
    if (on) parts.map.scrollIntoView({block: "nearest"});
  }
  function buildMap() {
    const o = state.overview, model = M.tiles(o.sections), tiles = [];
    const title = h("h2"), flip = button("", () => { state.whole = !state.whole; drawMap(); }, "quiet");
    const rows = model.rows.map(section => h("div", {class: "map-row"}, h("span", {title: section.name}, section.name), h("div", {class: `cols-${model.cols}`}, section.tiles.map(pages => {
      const name = pages.length === 1 ? pages[0][1] : `${pages[0][1]} … ${pages.at(-1)[1]}, ${M.pageWord(pages.length)}`;
      const tile = {pages, node: h("button", {type: "button", title: name, "aria-label": name, onclick: () => { state.tile = state.tile === tile ? null : tile; drawList(); drawPanel(); }})};
      tiles.push(tile);
      return tile.node;
    }))));
    fill(parts.map, h("div", {class: "map-head"}, title, flip, button("Сховати", () => showMap(false), "quiet")), h("div", {class: "map-rows"}, rows), model.size > 1 && h("p", {class: "muted"}, `Один квадрат — ${count(model.size, "сторінка", "сторінки", "сторінок")} поспіль`), !tiles.length && h("p", {class: "muted"}, "Жодної сторінки не перевірено."));
    parts.grid = {overview: o, title, flip, tiles, all: o.sections.flatMap(section => section.pages.map(page => page[0]))};
    return parts.grid;
  }

  // ---------- Подробиці ----------
  const link = (url, text) => /^https?:/i.test(url) ? h("a", {class: "address", href: url, target: "_blank", rel: "noopener noreferrer"}, text) : h("span", {class: "address"}, text);
  // Адреса іншого сайту або іншої версії цього без домену нічого не каже.
  const place = url => !state.overview.origin || url.startsWith(state.overview.origin + "/") ? M.path(url) : url;
  function pageURL(path) { const o = state.overview; return o.origin ? o.origin + path : /^[^/]+\//.test(path) ? "https://" + path : ""; }

  // Доказ показуємо так, як його бачать люди й боти: маршрутом адреси, виглядом у Google, числами або кодом.
  function chain(steps, want) {
    const own = steps.every(step => !/^https?:/i.test(step.text) || !state.overview.origin || step.text.startsWith(state.overview.origin + "/"));
    const tone = code => want ? "" : code >= "400" && code < "600" ? "bad" : code >= "300" && code < "400" ? "warn" : "";
    return h("div", {class: "route-line"}, h("span", null, want ? "Має бути" : "Зараз"), h("ol", null, steps.map(step => h("li", {class: step.bad ? "wrong" : null}, h("span", null, own ? place(step.text) : step.text, step.code && h("b", {class: tone(step.code)}, " " + step.code))))));
  }
  function crumbs(url) { try { const parsed = new URL(url); return [parsed.host.replace(/^www\./, ""), ...decodeURI(parsed.pathname).split("/").filter(Boolean)].join(" › "); } catch { return url; } }
  function snippet(item) {
    const s = item.snippet, title = s.field === "title", empty = !s.shown && !s.cut, text = empty ? (title ? "Без title" : "Без опису") : [s.shown, s.cut && h("mark", null, s.cut)];
    const twins = item.key.endsWith("_duplicate") ? item.rows.filter(entry => entry.found === item.rows[0].found).length : 0;
    const note = empty ? (title ? "Заголовок Google підбере сам." : "Опис Google збере сам із тексту сторінки.") : twins > 1 ? `Такий самий ${title ? "title" : "опис"} мають ${M.pageWord(twins)}.` : s.cut ? `Приблизно ${number(s.width)} px, у видачі видно ${s.limit}. Виділене не поміститься.` : `Приблизно ${number(s.width)} px із ${s.limit}.`;
    return [h("div", {class: "proof serp"}, h("span", {class: "serp-url"}, crumbs(s.url)), h("p", {class: "serp-title"}, title ? text : s.title || "Без title"), title ? s.description && h("p", {class: "serp-text"}, s.description) : h("p", {class: "serp-text"}, text), h("p", {class: "proof-note"}, note)),
      s.tails?.length > 0 && h("table", {class: "tails"}, h("thead", null, h("tr", null, h("th", null, "Однаковий кінець із шаблону"), h("th", null, "сторінок"), h("th", null, "поміститься без нього"))), h("tbody", null, s.tails.map(tail => h("tr", null, h("td", {title: tail.text}, h("span", null, tail.text)), h("td", null, number(tail.pages)), h("td", null, number(tail.fit))))))];
  }
  function numbers(item) {
    const lines = item.rows.slice(0, 5).map(entry => [entry.url, Number(/\d+/.exec(entry.found || "")?.[0] || 0)]);
    return h("div", {class: "proof"}, h("ul", {class: "numbers"}, lines.map(([url, n]) => h("li", null, h("span", null, place(url)), h("div", {class: "bar", "aria-hidden": "true"}, h("i", {style: {width: Math.min(100, n) + "%"}})), h("b", null, number(n))))), h("p", {class: "proof-note"}, "Власні слова сторінки, без меню й підвалу. Орієнтир від 100."));
  }
  function proof(item) {
    if (item.route) return h("div", {class: "proof route"}, chain(item.route.now), chain(item.route.want, true), item.route.note && h("p", {class: "proof-note"}, item.route.note));
    if (item.snippet) return snippet(item);
    if (item.key === "thin_content" && item.rows?.length) return numbers(item);
    const found = M.firstLine(item);
    return h("div", {class: "proof pair"}, found && [h("span", null, "Зараз"), h("code", {class: "now"}, found)], h("span", null, "Має бути"), h("code", null, item.want));
  }

  function drawDetail() {
    if (state.tile) { drawPage(); return; }
    const item = issue(state.sel);
    parts.detail.hidden = !item;
    if (!item) return;
    const entry = inWork(item) ? taken(item) : null, off = board.groups.off.includes(item), plain = item.review || off, limit = state.rows ?? (item.snippet?.template ? 0 : 5);
    const rows = (item.rows || []).filter(row => row.url), shown = rows.slice(0, limit), alike = rows.length > 1 && rows.every(row => row.url === rows[0].url);
    const evidence = row => { const lines = (row.found || "").split("\n").filter(Boolean); return lines.slice(0, 4).join("\n") + (lines.length > 4 ? "\n…" : ""); };
    const note = h("input", {type: "text", maxLength: 1000, value: entry?.note || state.notes[item.id] || "", placeholder: "Додасться до завдання", onchange: () => { state.notes[item.id] = note.value; if (entry) guard(async () => { const answer = await api(`/api/audits/${id}/plan`, {items: item.ids.map(key => ({id: key, state: "", note: note.value}))}); setPlan(answer.plan); })(); }});
    const more = item.count > 50 ? `Показати 50 із ${number(item.count)}` : limit ? `Показати ще ${number(rows.length - shown.length)}` : `Показати сторінки, ${number(rows.length)}`;
    fill(parts.detail, h("div", null, h("h2", null, item.act), h("p", {class: "why"}, item.why)),
      proof(item), entry?.state === "unverified" && h("p", {class: "warn"}, entry.reason), h("p", null, item.fix), item.summary && h("p", {class: "muted"}, item.summary),
      state.values && item.value > 0 && h("p", {class: "muted"}, `Ці сторінки приносять із Google ${M.worth(state.values, item.value)} за місяць, ${M.worthShare(state.values, item.value)} цінності сайту. Це не прогноз прибутку від правки.`),
      h("div", null, shown.length > 0 && h("ul", {class: "where", "aria-label": "Де саме"}, shown.map(row => h("li", null, !alike && link(row.url, place(row.url)), !alike && row.http && row.http !== "200" && h("b", null, row.http), evidence(row) && h("small", null, evidence(row))))),
        rows.length > shown.length ? button(more, () => { state.rows = 50; drawDetail(); }, "quiet") : item.count > rows.length && h("a", {class: "more", href: `/api/audits/${id}/export/issues-csv`}, `Усі ${number(item.count)} у CSV`)),
      !plain && h("label", {class: "note-field"}, "Нотатка для виконавця", note),
      h("div", {class: "detail-actions"}, !plain && button([window.seo.icon("M6 6 H14 V15 H6 Z M4 12 V3 H11", 16), item.who === "dev" ? "Завдання розробнику" : "Завдання контент-менеджеру"], () => copyFor([item], "Завдання скопійовано")),
        state.stage === "work" ? button("Прибрати з роботи", guard(async () => { const back = restore(item.ids); await save(item.ids.map(key => ({id: key, state: "none"}))); state.undo = back; toast(`Прибрано з роботи: ${item.act}`, undo); }), "ghost")
          : button(off ? "Повернути до плану" : item.review ? "Це свідомо" : "Не критично", () => dismiss(item), "ghost", {title: off ? "" : "Більше не показувати в плані цього сайту"}),
        !state.map && (item.targets?.length > 0 || M.everywhere(item)) && button("Показати на карті", () => showMap(true), "ghost")));
  }

  function drawPage() {
    const tile = state.tile, current = issue(state.sel), on = page => real().filter(item => M.everywhere(item) || item.targets?.includes(page));
    parts.detail.hidden = false;
    const back = current && button("← До правки", () => { state.tile = null; drawList(); drawPanel(); }, "quiet");
    if (tile.pages.length > 1) {
      const bad = tile.pages.map(page => [page, on(page[0])]).filter(([, list]) => list.length);
      fill(parts.detail, h("div", null, h("h2", null, M.pageWord(tile.pages.length)), h("p", {class: "why"}, bad.length ? `З проблемами: ${bad.length}` : "Проблем не знайдено")),
        ...bad.slice(0, 40).map(([page, list]) => button([h("i", {class: "dot " + list[0].priority}), h("span", null, page[1]), h("b", null, number(list.length))], () => { state.tile = {pages: [page], group: tile}; drawDetail(); }, "page-issue")), back);
      return;
    }
    const [key, path, code] = tile.pages[0], list = on(key), url = pageURL(path);
    fill(parts.detail, h("div", null, h("p", {class: "why"}, code ? `Відповідь сервера ${code}` : "Сервер не відповів"), h("h2", {class: "page-path"}, path)), h("p", null, list.length ? `На сторінці ${count(list.length, "проблема", "проблеми", "проблем")}` : "Проблем не знайдено"),
      ...list.map(item => button([h("i", {class: "dot " + item.priority}), h("span", null, item.act)], () => openFix(item), "page-issue")),
      h("div", {class: "actions"}, url && link(url, "Відкрити сторінку"), tile.group ? button("← До сторінок", () => { state.tile = tile.group; drawDetail(); }, "quiet") : back));
  }
  function openFix(item) {
    // Зниклі сторінки зведено в одну правку, тож шукаємо ту, де знахідка справді стоїть.
    const holds = other => other.ids.some(key => item.ids.includes(key)), [name, items] = [["work", board.working], ...Object.entries(board.groups)].find(([, list]) => list.some(holds)) || ["", [item]];
    if (name !== "work") state.open.add(name);
    state.stage = name === "work" ? "work" : "plan"; state.sel = items.find(holds).id; state.tile = null; state.rows = null; state.whole = false;
    draw();
    parts.list.querySelector(".current")?.scrollIntoView({block: "center"});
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
    const d = c.diff, left = PRIORITIES.reduce((sum, key) => sum + (d.left[key] || 0), 0), total = d.closed + left, unit = Math.max(1, Math.ceil(total / 400));
    const serious = (d.left.critical || 0) + (d.left.high || 0), medium = d.left.medium || 0, small = d.left.low || 0;
    const squares = [["closed", d.closed], ["high", serious], ["medium", medium], ["low", small]].flatMap(([tone, n]) => Array.from({length: n ? Math.max(1, Math.round(n / unit)) : 0}, () => h("i", {class: tone})));
    const title = d.closed ? `Закрито ${number(d.closed)} із ${count(total, "зауваження", "зауважень", "зауважень")}` : d.fresh ? `Нових зауважень: ${number(d.fresh)}` : "Змін поки немає";
    const closed = d.issues.filter(item => item.closed && !item.after), part = d.issues.filter(item => item.closed && item.after), fresh = d.issues.filter(item => item.fresh && !item.closed), next = free().slice(0, 5);
    const line = (tone, text, value, cls) => h("li", null, h("i", {class: "dot " + tone}), h("span", null, text), h("b", {class: cls}, value));
    const card = (name, items, about, cls) => h("div", {class: "card " + (cls || "")}, h("h3", null, name), h("ul", null, items), about && h("p", null, about));
    const pick = h("select", {"aria-label": "З яким аудитом порівняти", onchange: () => guard(loadCompare)(pick.value)}, c.candidates.map(side => h("option", {value: side.id, selected: side.id === c.before.id}, side.before_fixes ? `цей аудит до правок, ${score(side.score)}` : `${at(side.at)}, ${score(side.score)}`)));
    fill(box, h("div", {class: "result-head"}, h("h2", null, title), h("div", {class: "legend"}, [["closed", "Закрито", d.closed], ["high", "Важливі", serious], ["medium", "Середні", medium], ["low", "Дрібні", small]].map(([tone, name, n]) => h("span", null, h("i", {class: tone}), `${name} ${number(n)}`)))),
      h("div", {class: "squares", role: "img", "aria-label": `${title}. Лишилося ${number(left)}`}, squares), unit > 1 && h("p", {class: "muted"}, `Один квадрат — ${count(unit, "зауваження", "зауваження", "зауважень")}`),
      h("div", {class: "result-cards"},
        card("Підтверджено", [...closed.map(item => line("good", item.act, M.gain(item.points), "gain")), ...part.map(item => line("medium", item.act, `${number(item.closed)} з ${number(item.before)}`)), !closed.length && !part.length && h("li", {class: "muted"}, "Поки нічого не закрито")], d.fresh ? null : "Нових проблем не з’явилося.", "navy"),
        fresh.length > 0 && card("З’явилося нове", fresh.map(item => line(item.priority, item.title, "+" + number(item.fresh), "bad"))),
        card("Наступні", [...next.map(item => line(item.priority, item.act, M.gain(item.points), "gain")), !next.length && h("li", {class: "muted"}, "Виправляти нічого")], next.length && state.overview.score != null ? `Разом піднімуть оцінку до ${score(M.forecast(issues(), idsOf(next)))}.` : null)),
      d.unseen > 0 && h("p", {class: "muted"}, `Ще ${count(d.unseen, "зауваження", "зауваження", "зауважень")} із попереднього аудиту цього разу не вдалося звірити, тому закритими вони не вважаються.`),
      h("label", {class: "compare-with"}, "Порівняно з", c.candidates.length > 1 ? pick : h("span", null, c.before.before_fixes ? "цим аудитом до правок" : `аудитом ${at(c.before.at)}`)));
  }
  function copyResult() {
    const c = state.compare, d = c.diff, left = PRIORITIES.reduce((sum, key) => sum + (d.left[key] || 0), 0), closed = d.issues.filter(item => item.closed && !item.after), next = free().slice(0, 5);
    const text = [`${state.overview.label}: оцінка ${score(c.before.score)} → ${score(c.after.score)}`, `Закрито ${number(d.closed)} із ${count(d.closed + left, "зауваження", "зауважень", "зауважень")}.`, closed.length ? "\nВиправлено й перевірено:\n" + closed.map(item => "- " + item.act).join("\n") : "", next.length ? "\nДалі:\n" + next.map(item => "- " + item.act).join("\n") : ""].filter(Boolean).join("\n");
    copy(text + "\n", "Підсумок скопійовано");
  }

  // ---------- Завдання, пояснення, команди ----------
  const noteMap = () => Object.fromEntries(board.items.map(item => [item.id, state.notes[item.id] || item.ids.map(key => state.plan.get(key)?.note).find(Boolean)]));
  function copyFor(list, said) { if (!list.length) { toast("Спершу виберіть правки"); return; } copy(M.task(state.overview.label, list, noteMap()), said); }
  function copyTask() {
    const list = state.stage === "plan" && picked().length ? picked() : working();
    copyFor(list, `Завдання скопійовано: ${M.fixes(list.length)}`);
  }
  // Звіт для клієнта підписує той, хто робив аудит. Підпис запам'ятовує програма, тому питаємо раз.
  const exportAddress = format => `/api/audits/${id}/export/${format}`;
  const REPORT_LANGUAGE = "seo-report-language";
  async function clientReport() {
    const saved = await api("/api/report-author");
    let spoken = "uk";
    try { spoken = localStorage.getItem(REPORT_LANGUAGE) === "en" ? "en" : "uk"; } catch {}
    const language = h("select", {name: "language"}, [["uk", "Українська"], ["en", "English"]].map(([value, text]) => h("option", {value, selected: value === spoken}, text)));
    const field = (label, name, limit, hint) => { const input = h("input", {name, value: saved[name], maxlength: limit, placeholder: hint, autocomplete: "off"}); return {input, node: h("label", {class: "note-field"}, label, input)}; };
    const name = field("Ім'я або компанія", "name", 80, "Олена Коваль, SEO"), contact = field("Контакт", "contact", 120, "t.me/…, пошта або телефон");
    const send = h("button", {type: "submit", class: "primary"}, "Завантажити PDF"), dialog = h("dialog", {class: "ask", "aria-label": "Звіт для клієнта"}, h("h2", null, "Звіт для клієнта"),
      h("p", null, "Оцінка, карта сайту, план правок і доступ для AI-пошуку. Ваш підпис стоятиме на кожній сторінці."),
      h("form", {onsubmit: event => { event.preventDefault(); save(); }}, h("label", {class: "note-field"}, "Мова звіту", language), name.node, contact.node,
        h("p", {class: "muted"}, "Запити, на які на сайті немає сторінки, звіт візьме з розділу ", h("a", {href: "/geo"}, "AI-видимість"), ", якщо ви перевірили їх за цим аудитом."), h("div", {class: "actions"}, button("Скасувати", () => dialog.close()), send)));
    const save = guard(async () => {
      await api("/api/report-author", {name: name.input.value, contact: contact.input.value});
      try { localStorage.setItem(REPORT_LANGUAGE, language.value); } catch {}
      const link = h("a", {href: `${exportAddress("pdf")}?lang=${language.value}`, download: ""});
      document.body.append(link); link.click(); link.remove(); dialog.close();
    });
    dialog.addEventListener("close", () => dialog.remove());
    document.body.append(dialog); dialog.showModal(); (saved.name ? send : name.input).focus();
  }
  function explainScore() {
    const dialog = h("dialog", {class: "ask", "aria-label": "Як рахується оцінка"}, h("h2", null, "Як рахується оцінка"), h("p", null, "Спершу сайт має 100 балів. Кожна проблема забирає частину: чим вона важливіша й чим більше сторінок зачіпає, тим більшу."),
      h("ul", null, h("li", null, "Проблема на всіх сторінках забирає 15, 10, 5 або 2 бали залежно від важливості."), h("li", null, "Головна, категорії й послуги важать як 10 звичайних сторінок: закрита категорія забирає з пошуку цілий розділ."), h("li", null, "Сторінка, якої Google не може отримати, втрачається повністю: якщо не відповідає половина сайту, це мінус 50."), h("li", null, "Перевірки, для яких бракує даних, на оцінку не впливають.")),
      h("p", null, "Прогноз після плану рахує та сама формула. Це робоча оцінка програми, а не оцінка Google."), h("div", {class: "actions"}, button("Зрозуміло", () => dialog.close(), "primary")));
    dialog.addEventListener("close", () => dialog.remove());
    document.body.append(dialog); dialog.showModal();
  }
  window.seo.commands(() => {
    if (!state.overview) return [];
    const mine = who => [...picked(), ...working()].filter(item => item.who === who);
    const map = () => { if (state.stage !== "plan" && state.stage !== "work") go("plan"); state.whole = true; showMap(!state.map); };
    const commands = [picked().length && ["Взяти вибране в роботу", take], ["Звіт для клієнта, PDF", guard(clientReport)], working().some(isFixed) && ["Перевірити виправлене", recheck], ["Скопіювати завдання розробнику", () => copyFor(mine("dev"), "Завдання розробнику скопійовано")],
      ["Скопіювати завдання контент-менеджеру", () => copyFor(mine("content"), "Завдання контент-менеджеру скопійовано")], ["Повторити аудит цього сайту", guard(repeat)], [state.map ? "Сховати карту сайту" : "Показати карту сайту", map],
      state.values && [state.byValue ? "Упорядкувати план за балами" : `Упорядкувати план за ${state.values.basis === "money" ? "грошима" : "кліками"}`, () => { go("plan"); orderBy(!state.byValue); }]].filter(Boolean).map(([title, run]) => ({title, run, kind: "Команда"}));
    for (const [title, keys] of [["Вибрати рекомендовані правки", M.starters(board.groups)], ["Вибрати всі правки", free().map(item => item.id)], ["Зняти вибір з усіх правок", []]]) commands.push({title, kind: "Команда", run: () => { go("plan"); pick(keys); }, quiet: true});
    for (const [key, title] of [["plan", "Показати план"], ["work", "Показати роботу"], ["result", "Показати результат"], ["data", "Показати всі дані"]]) if (key !== state.stage) commands.push({title, kind: "Перехід", run: () => go(key)});
    for (const item of [...Object.values(board.groups).flat(), ...working()]) commands.push({title: item.act, words: `${item.title} ${item.key} ${item.key.replaceAll("_", " ")} ${(item.rows || []).slice(0, 5).map(entry => entry.http).join(" ")}`, kind: "Правка", run: () => openFix(item), quiet: true});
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
      const shown = visible(), next = shown[shown.indexOf(state.sel) + (event.key === "ArrowDown" ? 1 : -1)];
      if (!shown.length) return;
      event.preventDefault();
      if (next) select(next);
      const node = parts.list.querySelector(`[data-key="fix-${CSS.escape(state.sel)}"]`);
      node?.focus({preventScroll: true}); node?.scrollIntoView({block: "nearest"});
    } else if (event.code === "Space" && (target === document.body || target.dataset.key?.startsWith("fix-"))) {
      const key = target.dataset.key?.slice(4) || state.sel;
      if (key && [...free(), ...working()].some(item => item.id === key)) { event.preventDefault(); toggle(key); }
    }
  });
  window.addEventListener("hashchange", () => { const stage = location.hash.slice(1); if (state.overview && STAGES.includes(stage)) go(stage, true); });

  async function start() {
    const wanted = location.hash.slice(1).split("&")[0];
    await ready;
    if (!id) return;
    const run = await api(`/api/audits/${id}`);
    let screen = null;
    try {
      if (run.status === "running" && !run.resumable) { screen = window.seoRunning.mount(root, id, NOTICES); await follow(screen); }
      else root.replaceChildren(h("section", {class: "running"}, h("p", {class: "run-label", role: "status"}, "Відкриваємо аудит…")));
      if (!await load()) return;
      // Оцінку показуємо на карті, лише якщо обхід дійшов до кінця: зупинений аудит оцінює частину сайту.
      if (screen && state.overview.score != null && state.run.status.startsWith("completed")) {
        const chosen = await screen.finish(M.whole(state.overview.score), free().slice(0, 4), state.overview.checked);
        if (chosen) state.sel = chosen.id;
      }
    } finally { screen?.destroy(); }
    skeleton();
    state.stage = STAGES.includes(wanted) ? wanted : working().length ? "work" : "plan";
    draw();
    if (state.checking) guard(watchCheck)(state.checking, 0, idsOf(working().filter(isFixed)));
  }
  start().catch(error => { root.replaceChildren(h("div", {class: "blank"}, h("h2", null, "Не вдалося відкрити аудит"), h("p", null, error.message), h("a", {class: "button", href: "/"}, "На головну"))); });
})();
