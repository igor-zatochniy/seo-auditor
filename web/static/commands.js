"use strict";
// Швидкі команди (Ctrl K): сторінки програми, сайти та дії відкритої сторінки.
(() => {
  const {h, api, icon} = window.seo;
  const places = [["Перевірити новий сайт", "/"], ["Моніторинг", "/monitoring"], ["AI-видимість", "/geo"], ["Журнали ботів", "/bots"], ["Історія аудитів", "/audits"]];
  const go = path => () => location.assign(path);
  let sites, provider = () => [];
  // Команда: {title, kind, run, words}. words — інші назви, за якими її шукають.
  window.seo.commands = list => { provider = list; };

  const simple = text => text.toLocaleLowerCase("uk").replace(/[’ʼ']/g, "'");
  function search(commands, query) {
    const words = simple(query).split(/\s+/).filter(Boolean);
    const rank = command => { const title = simple(command.title); return title.startsWith(words[0]) ? 0 : title.includes(words[0]) ? 1 : 2; };
    if (!words.length) return commands.filter(command => !command.quiet).slice(0, 9);
    return commands.filter(command => { const all = simple(command.title + " " + (command.words || "")); return words.every(word => all.includes(word)); })
      .sort((a, b) => rank(a) - rank(b)).slice(0, 30);
  }
  window.seo.searchCommands = search;

  let dialog;
  async function open() {
    if (dialog?.open) return;
    const back = document.activeElement;
    const input = h("input", {type: "text", placeholder: "Команда, правка або сторінка", "aria-label": "Команда, правка або сторінка", autocomplete: "off", role: "combobox", "aria-expanded": "true", "aria-controls": "command-list"});
    const list = h("ul", {id: "command-list", role: "listbox", "aria-label": "Команди"}), empty = h("p", {hidden: true}, "Нічого не знайшлося. Спробуйте назву сайту, «404» або адресу сторінки.");
    dialog = h("dialog", {class: "commands", "aria-label": "Знайти або зробити"},
      h("label", null, icon("M8 13 A5 5 0 1 0 8 3 A5 5 0 0 0 8 13 M11.6 11.6 L16 16", 20), input, h("kbd", null, "Esc")), list, empty);
    let hits = [], chosen = 0;
    const all = () => [...provider(), ...(sites || []).map(site => ({title: site.label, kind: "Сайт", run: go("/audits/" + (site.latest || site.active).id)})), ...places.map(([title, path]) => ({title, kind: "Перехід", run: go(path)}))];
    const run = hit => { dialog.close(); hit?.run(); };
    const draw = () => {
      hits = search(all(), input.value);
      chosen = Math.max(0, Math.min(chosen, hits.length - 1));
      list.replaceChildren(...hits.map((hit, i) => h("li", {id: "command-" + i, role: "option", "aria-selected": String(i === chosen), onclick: () => run(hit), onpointermove: () => { if (chosen !== i) { chosen = i; mark(); } }}, h("span", null, hit.title), h("span", null, hit.kind))));
      empty.hidden = hits.length > 0;
      mark();
    };
    const mark = () => { [...list.children].forEach((item, i) => item.setAttribute("aria-selected", String(i === chosen))); input.setAttribute("aria-activedescendant", hits.length ? "command-" + chosen : ""); list.children[chosen]?.scrollIntoView({block: "nearest"}); };
    input.oninput = () => { chosen = 0; draw(); };
    dialog.addEventListener("keydown", event => {
      event.stopPropagation();
      if (event.key === "ArrowDown" || event.key === "ArrowUp") { event.preventDefault(); if (hits.length) { chosen = (chosen + (event.key === "ArrowDown" ? 1 : hits.length - 1)) % hits.length; mark(); } }
      else if (event.key === "Enter") { event.preventDefault(); run(hits[chosen]); }
    });
    dialog.addEventListener("click", event => { if (event.target === dialog) dialog.close(); });
    dialog.addEventListener("close", () => { dialog.remove(); if (back?.isConnected) back.focus(); });
    document.body.append(dialog);
    dialog.showModal();
    draw();
    if (!sites) { try { sites = (await api("/api/sites")).sites.filter(site => site.latest || site.active); if (dialog.open) draw(); } catch {} }
  }
  document.addEventListener("keydown", event => {
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.code === "KeyK") { event.preventDefault(); open(); }
  });
  document.addEventListener("click", event => { if (event.target.closest("[data-commands]")) open(); });
})();
