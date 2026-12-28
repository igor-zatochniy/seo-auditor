"use strict";
// Екран перевірки: карта сайту з кубиків, хід, знахідки й оцінка наприкінці.
// Карту малює cubes.js. Тут вона отримує справжні сторінки, їхні проблеми та посилання.
(() => {
  const {h, api, guard, count, number, form, span} = window.seo;
  const LIMIT = 600, START = 64, CLEAN = 9, FLOW = 900, HOLD = 6000, FOUND = 7;
  const PRIORITIES = ["critical", "high", "medium", "low"];
  // Фільтри під картою. tones — тони сторінок з API, levels — місця в його підрахунку.
  const GROUPS = [
    {id: "good", label: "Без помилок", tones: [CLEAN], levels: [4]},
    {id: "low", label: "Дрібниці", tones: [3], levels: [3]},
    {id: "medium", label: "Зауваження", tones: [2], levels: [2]},
    {id: "high", label: "Помилки", tones: [0, 1], levels: [0, 1]},
    {id: "pending", label: "У черзі", tones: [], levels: []},
  ];
  const pages = n => count(n, "сторінка", "сторінки", "сторінок");

  // Кубики міняють місця, коли змінюється їхня кількість. Скільки сторінок має сайт,
  // спершу невідомо, тому дошка росте із запасом, а точною стає після обходу.
  function boardSize(size, checked, waiting, exact) {
    const want = Math.min(LIMIT, checked + waiting);
    if (exact) return want;
    if (!size) return Math.max(START, want);
    return want <= size ? size : Math.min(LIMIT, Math.max(want, Math.ceil(size * 1.3)));
  }
  // Поки кубики доганяють сервер, рахуємо показані. На великому сайті карта вміщує
  // лише перші 600 сторінок, тому числа беремо з підрахунку сервера.
  function groupCounts(live, shown, waiting) {
    const all = shown >= live.tiles.length && live.checked > live.tiles.length, seen = live.tiles.slice(0, shown);
    return GROUPS.map(group => group.id === "pending" ? waiting + live.tiles.length - shown
      : all ? group.levels.reduce((sum, i) => sum + live.levels[i], 0) : seen.filter(tone => group.tones.includes(tone)).length);
  }
  // Підказка кубика: адреса та найсерйозніша проблема сторінки.
  function pageLabel(name, mark, found) {
    const own = found.filter(item => item.mark & mark).sort((a, b) => PRIORITIES.indexOf(a.priority) - PRIORITIES.indexOf(b.priority));
    return `${name}\n${own.length ? own[0].title + (own.length > 1 ? ` і ще ${own.length - 1}` : "") : "Без помилок"}`;
  }
  function clock(seconds) {
    const total = Math.max(0, Math.floor(seconds)), two = n => String(n).padStart(2, "0"), hours = Math.floor(total / 3600);
    return (hours ? hours + ":" : "") + two(Math.floor(total / 60) % 60) + ":" + two(total % 60);
  }

  const ICONS = {
    pages: "M12 2.5 22 8 12 13.5 2 8Z M2 12 12 17.5 22 12 M2 16 12 21.5 22 16", links: "M10 13.5a5 5 0 0 0 7.5 0l3-3a5 5 0 0 0-7-7l-1.7 1.7 M14 10.5a5 5 0 0 0-7.5 0l-3 3a5 5 0 0 0 7 7l1.7-1.7",
    score: "M5 21V4c6-4 8 4 15 0v10c-7 4-9-4-15 0", clock: "M12 3a9 9 0 1 0 0 18a9 9 0 0 0 0-18 M12 7v5l3.5 2", next: "M9 5l7 7-7 7", again: "M3.5 9a8.5 8.5 0 1 1 1.6 8.1 M3.5 4v5.3h5.3",
    cube: "M12 2l9 5v10l-9 5-9-5V7Z M3 7l9 5 9-5 M12 12v10", close: "M6 6l12 12 M6 18 18 6", sound: "M3 9h4l5-4v14l-5-4H3Z M16 8a5.5 5.5 0 0 1 0 8 M19 5a10 10 0 0 1 0 14", mute: "M3 9h4l5-4v14l-5-4H3Z M16.5 9.5l5 5 M21.5 9.5l-5 5",
    high: "M6 6l12 12 M6 18 18 6", medium: "M12 5.5v8.5 M12 18.2v.1", low: "M6 12h12",
  };
  const icon = name => h("svg", {class: "run-icon", viewBox: "0 0 24 24", "aria-hidden": "true"}, h("path", {d: ICONS[name]}));
  const button = (props, ...children) => h("button", {type: "button", ...props}, children);
  const level = priority => priority === "critical" ? "high" : priority;

  // Тихий стук кубика. Вмикається кнопкою, браузер пам’ятає вибір.
  function tapper() {
    const KEY = "seo-sound";
    let on = false, audio = null, noise = null, last = 0;
    try { on = localStorage.getItem(KEY) === "on"; } catch {}
    const wake = () => {
      if (!on || typeof AudioContext === "undefined") return;
      if (!audio) {
        audio = new AudioContext();
        noise = audio.createBuffer(1, Math.round(audio.sampleRate * .11), audio.sampleRate);
        const samples = noise.getChannelData(0);
        for (let i = 0; i < samples.length; i++) samples[i] = 2 * Math.random() - 1;
      }
      audio.resume();
    };
    const tap = heavy => {
      if (!on || audio?.state !== "running" || document.hidden || audio.currentTime - last < .08) return;
      const now = last = audio.currentTime, source = audio.createBufferSource(), gain = audio.createGain(), filter = audio.createBiquadFilter();
      source.buffer = noise; filter.type = "bandpass"; filter.frequency.value = heavy ? 950 : 1850; filter.Q.value = 2.7;
      gain.gain.setValueAtTime(heavy ? .28 : .115, now); gain.gain.exponentialRampToValueAtTime(.001, now + (heavy ? .1 : .058));
      source.connect(filter).connect(gain).connect(audio.destination); source.start();
    };
    const node = button({class: "run-sound", onclick: () => { on = !on; try { localStorage.setItem(KEY, on ? "on" : "off"); } catch {} wake(); show(); }});
    const show = () => { node.replaceChildren(icon(on ? "sound" : "mute")); node.title = on ? "Вимкнути звук" : "Увімкнути звук"; node.setAttribute("aria-label", node.title); node.setAttribute("aria-pressed", String(on)); };
    show();
    // До першого натискання браузер не дозволяє звук, навіть якщо його вмикали раніше.
    const first = () => wake();
    document.addEventListener("pointerdown", first, {once: true});
    return {node, tap, stop() { document.removeEventListener("pointerdown", first); audio?.close(); audio = null; }};
  }

  function pagesDialog(item, list, limited) {
    const dialog = h("dialog", {class: "run-dialog", "aria-label": item.title},
      h("div", {class: "run-dialog-head"}, h("div", null, h("p", null, pages(item.count)), h("h2", null, item.title)), button({class: "run-sound", "aria-label": "Закрити", onclick: () => dialog.close()}, icon("close"))),
      item.fix && h("p", null, item.fix),
      h("ul", null, list.map(page => h("li", null, h("a", {href: page.url, target: "_blank", rel: "noreferrer"}, page.name)))),
      limited && h("p", {class: "muted"}, "Тут адреси з карти. Повний список буде у звіті."));
    dialog.addEventListener("close", () => dialog.remove());
    dialog.addEventListener("click", event => { const box = dialog.getBoundingClientRect(); if (event.target === dialog && (event.clientX < box.left || event.clientX > box.right || event.clientY < box.top || event.clientY > box.bottom)) dialog.close(); });
    document.body.append(dialog);
    dialog.showModal();
  }

  function mount(root, id, notices) {
    const calm = matchMedia("(prefers-reduced-motion: reduce)"), sound = tapper();
    let live = {tiles: [], marks: [], urls: [], levels: [0, 0, 0, 0, 0], found: [], checked: 0}, names = [], labels = [];
    let phase = -1, last = false, done = false, share = 0, waiting = 0, size = 0, shown = 0, from = {}, since = 0, target = {}, told = {}, timer = 0, history = [];
    let pinned = "", peek = "", mark = 0, links = [], linked = true, twice = false, scoring = null;

    // ---------- Розмітка ----------
    const world = h("div", {class: "run-map", role: "img", tabindex: 0}), field = window.seoCubes.mount(world, {pulse: () => sound.tap(true), continuous: true});
    const MAP = "Карта сайту: один кубик — одна сторінка. Виберіть кубик мишею або стрілками";
    const filters = GROUPS.map(group => {
      const amount = h("b");
      const node = button({class: group.id === "good" ? null : group.id, "aria-pressed": "false", hidden: true, onclick: () => { pinned = pinned === group.id ? "" : group.id; peek = ""; focus(); },
        onpointerenter: event => { if (event.pointerType !== "touch") { peek = group.id; focus(); } }, onpointerleave: () => { peek = ""; focus(); }}, group.label, amount);
      return {...group, node, amount};
    });
    const edges = button({class: "cube-edges", hidden: true, onclick: () => { linked = !linked; pinned = peek = ""; focus(); connect(); }}, icon("links"), "Зв’язки");
    const key = h("div", {class: "cube-key", role: "group", "aria-label": "Фільтри карти"}, filters.map(item => item.node), edges);
    const replay = button({onclick: () => { twice = false; crown(false); }}, icon("again"), "Повторити фінал"), swap = button({onclick: () => { twice = !twice; twice ? chart() : crown(true); }});
    const after = h("div", {class: "run-after", hidden: true}, replay, swap);
    const scene = h("div", {class: "cube-group"}, world, key, after);

    const status = h("span", {class: "run-state", "aria-live": "polite"}, "Аудит триває"), time = h("time"), name = h("h1"), task = h("h2", null, "Перевірка сторінок"), value = h("strong", null, "0%"), line = h("i");
    const meter = h("div", {class: "run-meter", role: "progressbar", "aria-valuemin": 0, "aria-valuemax": 100, "aria-label": "Хід поточного етапу"}, line), details = h("p", {class: "run-details"}, "Відкриваємо сайт…"), note = h("p", {class: "note", role: "status", hidden: true});
    const heading = h("h2", null, "Знайдені проблеми"), empty = h("p", {class: "run-empty"}, "Перші сторінки ось-ось з’являться."), list = h("ul");
    const side = h("div", {class: "run-side"}, h("div", {class: "run-top"}, status, h("span", {class: "run-time", title: "Тривалість аудиту"}, icon("clock"), time)), name,
      h("div", {class: "run-task"}, task, value), meter, details, note, h("div", {class: "run-found"}, heading, empty, list));

    const stop = button({onclick: guard(async () => { stop.disabled = true; stop.textContent = "Зупиняємо…"; await api(`/api/audits/${id}/cancel`, {}); })}, "Зупинити");
    const leave = h("a", {class: "button primary", href: "/"}, "Продовжити у фоні"), actions = h("div", {class: "run-actions"}, leave, stop);
    const steps = [["pages", "Сторінки"], ["links", "Посилання"], ["score", "Оцінка"]].map(([sign, label]) => ({node: h("li", null, icon(sign), label), line: h("i")}));
    const stages = h("ol", {class: "run-stages", "aria-label": "Етапи аудиту"}, steps.map((step, i) => [i > 0 && h("li", {class: "run-link", "aria-hidden": "true"}, steps[i - 1].line), step.node]));
    root.replaceChildren(h("section", {class: "running"}, h("div", {class: "run-body"}, scene, side), h("div", {class: "run-foot"}, actions, stages, sound.node)));
    world.setAttribute("aria-label", MAP);

    // ---------- Карта ----------
    function focus() {
      const id = peek || pinned, group = GROUPS.find(item => item.id === id);
      filters.forEach(item => item.node.setAttribute("aria-pressed", String(item.id === pinned)));
      field?.highlight(mark ? i => i < shown && Boolean(live.marks[i] & mark) : !group ? null : group.id === "pending" ? i => i >= shown : i => i < shown && group.tones.includes(live.tiles[i]));
    }
    function legend() {
      const amounts = groupCounts(live, shown, waiting);
      filters.forEach((item, i) => {
        item.amount.textContent = number(amounts[i]);
        item.node.hidden = !amounts[i] && item.id !== "good" || item.id === "pending" && phase !== 0;
        if (item.node.hidden && (pinned === item.id || peek === item.id)) { pinned = peek = ""; focus(); }
      });
      edges.hidden = phase !== 1 || !links.length || scoring !== null;
    }
    function connect() {
      edges.setAttribute("aria-pressed", String(linked));
      edges.title = linked ? "Приховати зв’язки" : "Показати зв’язки";
      field?.setLinks(linked && phase === 1 ? links : []);
    }
    function paint(instant = false) {
      field?.update({total: size, tiles: live.tiles.slice(0, shown), phase: phase === 1 ? 1 : 0, progress: share, labels, instant});
      legend();
    }
    // Сервер віддає сторінки раз на секунду пачкою. Кубики й числа доганяють її разом,
    // поки не прийде наступна.
    function flow() {
      timer = 0;
      const to = live.tiles.length, part = document.hidden || calm.matches ? 1 : Math.min(1, (performance.now() - since) / FLOW), next = from.shown + Math.ceil((to - from.shown) * part);
      if (next !== shown) { shown = next; paint(); sound.tap(false); }
      tell(part);
      if (part < 1) timer = setTimeout(flow, 45);
    }

    // ---------- Знахідки ----------
    const rows = new Map();
    function finding(item) {
      let row = rows.get(item.key);
      if (!row) {
        const amount = h("b"), body = [h("span", {class: "run-mark " + level(item.priority)}, icon(level(item.priority))), h("span", null, item.title), amount];
        const lit = on => { mark = on ? item.mark : 0; focus(); };
        row = {amount, node: h("li", null, item.mark ? button({class: "run-issue", onclick: () => open(item.key), onpointerenter: event => { if (event.pointerType !== "touch") lit(true); }, onpointerleave: () => lit(false), onfocus: () => lit(true), onblur: () => lit(false)}, body, icon("next")) : h("div", {class: "run-issue"}, body))};
        rows.set(item.key, row);
      }
      row.amount.textContent = number(item.count);
      return row.node;
    }
    function open(key) {
      const item = live.found.find(found => found.key === key), own = live.urls.map((url, i) => ({url, name: names[i], mark: live.marks[i]})).filter(page => page.mark & item.mark);
      mark = 0; focus();
      pagesDialog(item, own, item.count > own.length);
    }
    function findings() {
      const order = [...live.found].sort((a, b) => PRIORITIES.indexOf(a.priority) - PRIORITIES.indexOf(b.priority)).slice(0, FOUND).map(finding);
      if (order.length !== list.children.length || order.some((node, i) => list.children[i] !== node)) list.replaceChildren(...order);
      empty.hidden = order.length > 0;
      empty.textContent = live.checked ? "На самих сторінках явних помилок поки немає. Дублікати, картинки й посилання порахуємо наприкінці." : "Перші сторінки ось-ось з’являться.";
    }

    // ---------- Хід ----------
    // Темп перевірки файлів залежить від чужих серверів, тому прогноз — за останню хвилину.
    // Довше трьох хвилин програма на цьому кроці не чекає.
    function left(resources) {
      const now = Date.now();
      history = [...history.filter(point => now - point[0] < 60000), [now, resources.checked]];
      const [start, was] = history[0], pace = (resources.checked - was) / (now - start);
      return now - start > 8000 && pace > 0 ? Math.min(180, (resources.total - resources.checked) / pace / 1000) : 0;
    }
    function stage(at, part) {
      steps.forEach((step, i) => {
        step.node.classList.toggle("finished", i < at); i === at ? step.node.setAttribute("aria-current", "step") : step.node.removeAttribute("aria-current");
        step.line.style.width = (i < at ? 100 : i === at ? 100 * part : 0) + "%";
      });
    }
    function measure(percent, text = percent + "%") {
      value.textContent = text; line.style.width = percent + "%"; meter.setAttribute("aria-valuenow", percent);
    }
    // tell описує хід на частці шляху між минулою та новою відповіддю сервера.
    function tell(part) {
      const between = (a, b) => Math.round(a + (b - a) * part), {closing, done, resources, seconds, total} = target;
      told = {percent: between(from.percent, target.percent), checked: between(from.checked, target.checked)};
      const pagesDone = `Перевірено ${number(told.checked)} ${form(told.checked, "сторінку", "сторінки", "сторінок")}`, last = part >= 1 && closing;
      task.textContent = done ? "Рахуємо оцінку" : last ? "Завершуємо перевірку" : resources ? "Зображення й посилання" : "Перевірка сторінок";
      measure(told.percent);
      details.textContent = done ? pagesDone : last ? pagesDone + ". Лишилися налаштування сайту" : [resources ? `Перевірено ${number(told.checked)} із ${number(total)} ${form(total, "ресурсу", "ресурсів", "ресурсів")}`
        : told.checked ? `Перевірено ${number(told.checked)} із ${number(total)} ${form(total, "сторінки", "сторінок", "сторінок")}` : "Відкриваємо сайт", seconds && `ще ${span(seconds)}`].filter(Boolean).join(", ");
      stage(done ? 2 : resources ? 1 : 0, done ? 0 : told.percent / 100);
    }
    function draw(p, next) {
      const opened = phase < 0;
      last = last || Boolean(p.resources);
      done = p.run.status !== "running" || last && !p.resources;
      live = next; waiting = last ? 0 : Math.max(0, p.remaining || 0);
      share = done ? 1 : p.resources ? p.resources.checked / Math.max(1, p.resources.total) : Math.min(1, p.percentage / 100);
      const percent = Math.round(100 * share);
      name.textContent = live.label; name.style.setProperty("--letters", live.label.length);
      document.title = `${percent}% · ${live.label}`;
      time.textContent = clock((Date.now() - new Date(p.run.started_at)) / 1000);
      // Після останньої сторінки програма ще перевіряє robots.txt, адреси сайту й дублікати.
      const closing = !done && !p.resources && live.checked > 0 && !waiting && percent >= 100;
      target = {percent, done, closing, resources: Boolean(p.resources), checked: p.resources && !done ? p.resources.checked : live.checked, total: p.resources ? p.resources.total : live.checked + waiting, seconds: done ? 0 : p.resources ? left(p.resources) : p.remaining_seconds};
      if (!live.resources) { steps[1].node.hidden = true; steps[1].line.parentNode.hidden = true; }
      // На другому кроці сторінки вже перевірено: зупинка завершує аудит, а не перериває.
      if (!stop.disabled) stop.textContent = last ? "Пропустити цей крок" : "Зупинити";
      const info = p.offline_host ? {kind: "offline", host: p.offline_host} : p.throttled_host ? {kind: "throttled", host: p.throttled_host, pace: p.pages_per_minute} : null;
      note.hidden = !info; note.textContent = info ? notices[info.kind](info) : "";

      names = live.urls.map(url => { try { return (live.origin ? "" : new URL(url).host.replace(/^www\./, "")) + window.seoPlan.path(url); } catch { return url; } });
      size = boardSize(size, live.tiles.length, waiting, last || done || !live.origin);
      labels = Array.from({length: size}, (_, i) => i < names.length ? pageLabel(names[i], live.marks[i], live.found) : i < names.length + waiting ? "Сторінка в черзі\nЩе не перевірено" : "Вільне місце\nЗаповниться, якщо знайдуться нові сторінки");
      const now = last || done ? 1 : 0, turned = phase !== now;
      phase = now;
      clearTimeout(timer);
      if (turned) shown = live.tiles.length;
      from = turned ? {shown, percent, checked: target.checked} : {shown, percent: told.percent, checked: told.checked}; since = performance.now();
      if (!turned) field?.setProgress(share);
      paint(opened);
      flow();
      if (turned && phase === 1) {
        api(`/api/audits/${id}/live/links`).then(answer => { links = answer.links; legend(); connect(); }).catch(() => {});
        (window.requestIdleCallback || setTimeout)(() => window.seoCubes.prepare());
      }
      findings();
    }

    // ---------- Фінал ----------
    function crown(still) {
      swap.replaceChildren(icon("cube"), "Показати карту");
      key.hidden = true;
      field.update({total: size, tiles: live.tiles, phase: 1, progress: 1, labels, instant: true});
      field.finish(scoring, still);
      world.setAttribute("aria-label", `Оцінка сайту ${scoring} зі 100`);
    }
    function chart() {
      swap.replaceChildren(icon("score"), "Показати оцінку");
      key.hidden = false;
      paint(true);
      world.setAttribute("aria-label", MAP);
    }
    // finish показує оцінку й перші правки. Повертає правку, яку відкрили, або null.
    async function finish(score, picks, checked) {
      clearTimeout(timer);
      if (!field || document.hidden || calm.matches || !live.tiles.length) return null;
      scoring = score; shown = live.tiles.length; pinned = peek = ""; mark = 0; focus();
      // Цифри оцінки малюються цим шрифтом, тож він має бути готовим до першого кадру.
      await document.fonts?.load('600 480px "IBM Plex Sans"', String(score)).catch(() => {});
      window.seoCubes.prepare(score);
      status.textContent = "Аудит завершено"; status.classList.add("done");
      task.textContent = "Оцінка сайту"; details.textContent = `Перевірено ${number(checked)} ${form(checked, "сторінку", "сторінки", "сторінок")}`; note.hidden = true;
      heading.textContent = picks.length ? "Що виправити" : "Проблем не знайдено"; empty.hidden = true; stage(2, 1); measure(0, "— / 100"); after.hidden = false;
      crown(false); sound.tap(true);
      return new Promise(resolve => {
        const go = button({class: "primary", onclick: () => close(null)}, "Відкрити план");
        let auto = 0, frame = 0;
        const close = item => { clearTimeout(auto); cancelAnimationFrame(frame); resolve(item); };
        // Далі план відкривається сам, якщо людина не розглядає оцінку або карту.
        const wait = ms => { auto = setTimeout(() => scene.matches(":hover,:focus-within") ? wait(1000) : close(null), ms); };
        list.replaceChildren(...picks.map(item => h("li", null, button({class: "run-issue", onclick: () => close(item)}, h("span", {class: "run-mark " + level(item.priority)}, icon(level(item.priority))), h("span", null, item.act), h("b", null, window.seoPlan.gain(item.points)), icon("next")))));
        actions.replaceChildren(go);
        const start = performance.now(), rise = now => {
          const part = Math.max(0, Math.min(1, (now - start - 660) / 1190)), points = Math.round(score * (1 - (1 - part) ** 3));
          if (part > 0) measure(points, `${points} / 100`);
          if (part < 1) frame = requestAnimationFrame(rise);
        };
        frame = requestAnimationFrame(rise);
        wait(HOLD);
      });
    }
    return {draw, finish, destroy() { clearTimeout(timer); sound.stop(); field?.destroy(); document.querySelector("dialog.run-dialog")?.close(); }};
  }

  window.seoRunning = {mount, boardSize, groupCounts, pageLabel, clock};
})();
