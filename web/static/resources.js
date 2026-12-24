"use strict";
(() => {
  const id = location.pathname.match(/^\/audits\/([a-f0-9-]{36})$/i)?.[1];
  if (!id) return;
  const $ = name => document.getElementById("resources-" + name);
  const el = (tag, text, cls) => { const n = document.createElement(tag); if (text != null) n.textContent = String(text); if (cls) n.className = cls; return n; };
  const kinds = {image:"Картинка",script:"Скрипт",style:"Стиль",file:"Файл",external:"Посилання на інший сайт"};
  const states = {ok:["Працює","success"],redirect:["Працює через редирект","warning"],broken:["Не відкривається","error"],unverified:["Не підтверджено",""],blocked:["Закрито robots.txt",""],pending:["Ще не перевірено",""]};
  const phases = {
    disabled:"У цьому аудиті картинки, файли та посилання на інші сайти не перевірялися. Увімкніть «Перевіряти картинки, файли та зовнішні посилання» в новому аудиті.",
    pending:"Перевірка триває: вона починається після обходу всіх сторінок.",
    partial:"Перевірено не все: етап зупинено або вичерпано його ліміт — 3 хвилини чи 20 000 різних адрес.",
    done:""
  };
  const size = bytes => bytes == null ? "—" : bytes < 1024 ? bytes + " Б" : bytes < 1048576 ? Math.round(bytes / 1024) + " КБ" : (bytes / 1048576).toFixed(1).replace(".", ",") + " МБ";
  let cursors = [""], next = "", version = 0;
  async function load() {
    const request = ++version;
    $("status").textContent = "Завантаження…";
    $("next").disabled = true;
    try {
      const query = new URLSearchParams({filter:$("filter").value,after:cursors.at(-1)});
      const response = await fetch(`/api/audits/${id}/resources?${query}`, {headers:{"X-SEO-Auditor-Request":"1"},credentials:"same-origin"});
      const data = await response.json();
      if (!response.ok) throw Error(data.error?.message || "Не вдалося завантажити перелік");
      if (request !== version) return;
      const s = data.summary; next = data.next;
      $("summary").replaceChildren(...[["Усього",s.total],...Object.entries(states).map(([key,[label]]) => [label,s.counts[key] || 0])].map(([label,value]) => { const n = el("span",label+": "); n.append(el("strong",Number(value).toLocaleString("uk-UA"))); return n; }));
      $("rows").replaceChildren();
      for (const item of data.items) {
        const row = document.createElement("tr"), address = document.createElement("td"), state = document.createElement("td"), pages = document.createElement("td");
        address.append(el("div",item.url,"cell-text"),el("small",kinds[item.kind] + (item.anchor ? ` · «${item.anchor}»` : ""),"muted"));
        const [label, tone] = states[item.state];
        state.append(el("span",label + (item.http ? " · " + item.http : ""),"badge " + tone));
        if (item.reason) state.append(el("small",item.reason,"muted"));
        pages.append(el("div",item.pages.toLocaleString("uk-UA")));
        for (const page of item.samples.slice(0,3)) pages.append(el("small",page,"muted"));
        row.append(address,state,el("td",size(item.content_length)),pages);
        $("rows").append(row);
      }
      if (!data.items.length) { const row = document.createElement("tr"), cell = el("td","За цим фільтром нічого немає","empty"); cell.colSpan = 4; row.append(cell); $("rows").append(row); }
      $("status").textContent = phases[s.state] || "";
      $("previous").disabled = cursors.length === 1; $("next").disabled = !next;
    } catch (error) { if (request === version) $("status").textContent = error.message; }
  }
  const reset = () => { cursors = [""]; load(); };
  $("filter").onchange = reset; $("refresh").onclick = reset;
  $("next").onclick = () => { if (next) { cursors.push(next); load(); } };
  $("previous").onclick = () => { if (cursors.length > 1) { cursors.pop(); load(); } };
  document.addEventListener("seo:resources-open", reset);
})();
