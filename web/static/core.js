"use strict";
// Спільні засоби сторінок: сесія, запити, побудова елементів, числа й дати.
(() => {
  const token = new URLSearchParams(location.hash.slice(1)).get("access_token");
  const wait = ms => new Promise(done => setTimeout(done, ms));

  async function send(path, body, method, auth) {
    const headers = {"X-SEO-Auditor-Request": "1"};
    if (method !== "GET") headers["Content-Type"] = "application/json";
    if (auth) headers.Authorization = "Bearer " + auth;
    const response = await fetch(path, {method, headers, credentials: "same-origin", body: body === undefined ? undefined : JSON.stringify(body)});
    const data = await response.json();
    if (response.ok) return data;
    throw Object.assign(new Error(data.error?.message || "Запит не виконано"), {code: data.error?.code, status: response.status});
  }
  let session = Promise.resolve();
  if (token) {
    const rest = location.hash.slice(1).split("&").filter(part => !part.startsWith("access_token=")).join("&");
    history.replaceState(null, "", location.pathname + location.search + (rest ? "#" + rest : ""));
    session = send("/api/session", {}, "POST", token);
  }
  // Програма виконує кілька запитів одночасно; зайвий просто повторюємо трохи згодом.
  async function api(path, body, method = body === undefined ? "GET" : "POST") {
    await session;
    for (let attempt = 0; ; attempt++) {
      try { return await send(path, body, method); }
      catch (error) { if (error.code !== "busy" || attempt >= 12) throw error; }
      await wait(150 + 150 * attempt);
    }
  }

  const SVG = new Set(["svg", "path", "polyline", "circle", "rect", "line"]);
  // h("button", {class: "primary", onclick}, "Текст", node) створює елемент без innerHTML.
  function h(tag, props, ...children) {
    const node = SVG.has(tag) ? document.createElementNS("http://www.w3.org/2000/svg", tag) : document.createElement(tag);
    for (const [key, value] of Object.entries(props || {})) {
      if (value == null || value === false) continue;
      if (key.startsWith("on")) node.addEventListener(key.slice(2), value);
      else if (key === "style") Object.entries(value).forEach(([name, v]) => node.style.setProperty(name, v));
      else if (key in node && !SVG.has(tag) && !["list", "form", "role"].includes(key) && !key.includes("-")) node[key] = value;
      else node.setAttribute(key === "class" || key === "className" ? "class" : key, value === true ? "" : value);
    }
    node.append(...children.flat(3).filter(child => child != null && child !== false && child !== ""));
    return node;
  }
  const icon = (path, size = 18) => h("svg", {class: "icon", viewBox: "0 0 18 18", width: size, height: size, "aria-hidden": "true"}, h("path", {d: path}));

  const number = value => Number(value).toLocaleString("uk-UA");
  function form(n, one, few, many) {
    const last = n % 10, tens = n % 100;
    return last === 1 && tens !== 11 ? one : last >= 2 && last <= 4 && (tens < 12 || tens > 14) ? few : many;
  }
  const count = (n, one, few, many) => `${number(n)} ${form(n, one, few, many)}`;
  const at = value => new Date(value).toLocaleString("uk-UA", {day: "2-digit", month: "2-digit", year: "numeric", hour: "2-digit", minute: "2-digit"}).replace(",", " о");
  function ago(value) {
    const date = new Date(value), now = new Date(), days = Math.round((new Date(now).setHours(0, 0, 0, 0) - new Date(date).setHours(0, 0, 0, 0)) / 864e5);
    const time = date.toLocaleTimeString("uk-UA", {hour: "2-digit", minute: "2-digit"});
    return days <= 0 ? `сьогодні о ${time}` : days === 1 ? `учора о ${time}` : days < 7 ? count(days, "день", "дні", "днів") + " тому" : date.toLocaleDateString("uk-UA");
  }
  function span(seconds) {
    if (seconds < 60) return "менше хвилини";
    const minutes = Math.round(seconds / 60);
    if (minutes < 60) return minutes + " хв";
    const rounded = Math.round(minutes / 5) * 5;
    return Math.floor(rounded / 60) + " год" + (rounded % 60 ? " " + rounded % 60 + " хв" : "");
  }

  let toastTimer;
  function toast(text, undo) {
    document.querySelector(".toast")?.remove();
    clearTimeout(toastTimer);
    if (!text) return;
    const box = h("div", {class: "toast", role: "status"}, h("span", null, text),
      undo && h("button", {type: "button", onclick: () => { box.remove(); undo(); }}, "Повернути"),
      h("button", {type: "button", class: "close", "aria-label": "Закрити повідомлення", onclick: () => box.remove()}, "×"));
    document.body.append(box);
    toastTimer = setTimeout(() => { if (!box.matches(":hover,:focus-within")) box.remove(); }, undo ? 9000 : 5000);
  }
  const fail = error => toast(error.message || String(error));
  const guard = fn => async (...args) => { try { return await fn(...args); } catch (error) { fail(error); } };
  async function copy(text, said) {
    try { await navigator.clipboard.writeText(text); toast(said); }
    catch { toast("Не вдалося скопіювати. Виділіть текст і натисніть Ctrl C"); }
  }

  // confirmDelete показує, що саме зникне разом з аудитом, і лише тоді дозволяє видалення.
  async function confirmDelete(run, done) {
    const what = h("p", {class: "muted", "aria-live": "polite"}, "Перевіряємо пов’язані дані…"), problem = h("p", {class: "danger", role: "alert"});
    const yes = h("button", {type: "button", class: "danger-action", disabled: true}, "Видалити назавжди");
    const dialog = h("dialog", {class: "ask", "aria-label": "Видалити аудит"}, h("h2", null, "Видалити аудит?"), h("p", null, run.label ? `${run.label}, ${at(run.started_at)}.` : `Аудит від ${at(run.started_at)}.`), what, problem,
      h("div", {class: "actions"}, h("button", {type: "button", onclick: () => dialog.close()}, "Скасувати"), yes));
    dialog.addEventListener("close", () => dialog.remove());
    document.body.append(dialog);
    dialog.showModal();
    try {
      const info = await api(`/api/audits/${run.id}/deletion`);
      if (!info.allowed) { what.textContent = info.reason; return; }
      const extra = [info.geo_reports && `AI-звіти (${info.geo_reports}) разом із відповідями та порівняннями конкурентів`, info.search_imports && `імпорти Google Search Console (${info.search_imports})`, info.scheduled && "запис в історії моніторингу"].filter(Boolean);
      what.textContent = "Зникнуть усі сторінки, посилання й підсумок цього аудиту" + (extra.length ? ", а також " + extra.join(", ") : "") + ". Відновити їх неможливо. Інші аудити не зміняться.";
      yes.disabled = false;
    } catch (error) { what.textContent = ""; problem.textContent = error.message; }
    yes.onclick = async () => {
      yes.disabled = true; yes.textContent = "Видалення…"; problem.textContent = "";
      try { await api(`/api/audits/${run.id}`, undefined, "DELETE"); dialog.close(); done(); }
      catch (error) { problem.textContent = error.message; yes.textContent = "Видалити назавжди"; yes.disabled = false; }
    };
  }

  window.seo = {ready: session, api, h, icon, number, form, count, at, ago, span, toast, fail, guard, copy, wait, confirmDelete};
})();
