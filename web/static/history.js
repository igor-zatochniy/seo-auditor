"use strict";
(() => {
  const {h, api, ready, guard, fail, count, at, confirmDelete} = window.seo;
  const $ = id => document.getElementById(id);
  const STATUS = {running: "Триває", completed: "Завершено", completed_with_errors: "Завершено, є збої", failed: "Не вдався", canceled: "Скасовано", abandoned: "Перервано"};
  let next = "";

  function row(run) {
    const label = run.label || (run.mode === "site" ? "Сайт" : "Список адрес"), score = run.score;
    const stopped = run.status === "canceled" && run.resumable;
    const remove = h("button", {type: "button", class: "quiet", disabled: run.status === "running" && !run.resumable, "aria-label": `Видалити аудит ${label} від ${at(run.started_at)}`, onclick: guard(() => confirmDelete({...run, label}, load.bind(null, true)))}, "Видалити");
    return h("div", {class: "site"}, h("a", {href: "/audits/" + run.id}, h("strong", {class: "score"}, score == null ? "—" : String(score < 100 ? Math.min(99, Math.round(score)) : 100)), h("span", {class: "site-name"}, h("b", null, label), h("small", null, `${at(run.started_at)}, ${run.recheck ? "повторна перевірка, " : ""}${count(run.total, "адреса", "адреси", "адрес")}`)), h("span", {class: "site-plan"}, stopped ? "Зупинено, можна продовжити" : STATUS[run.status] || run.status)), remove);
  }
  async function load(reset) {
    if (reset) next = "";
    const page = await api("/api/audits?cursor=" + encodeURIComponent(next));
    const rows = page.runs.map(row);
    if (reset) $("history-list").replaceChildren(...rows); else $("history-list").append(...rows);
    if (!$("history-list").children.length) $("history-list").append(h("p", {class: "empty"}, "Аудитів ще немає. Почніть із головної сторінки."));
    next = page.next;
    $("history-next").hidden = !next;
  }
  $("history-next").onclick = guard(() => load(false));
  ready.then(() => load(true)).catch(fail);
})();
