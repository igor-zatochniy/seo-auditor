"use strict";
// Перелік сайтів у меню: оцінка кожного й позначка, якщо останній аудит знайшов нове.
(() => {
  const {h, api} = window.seo;
  const CACHE = "seo-sites", LIMIT = 12;
  const box = document.getElementById("side-sites");
  let current = {}, known = [], request;

  // Перелік потрібен меню, пошуку й головній сторінці, тому запит один на всіх.
  window.seo.sites = () => request ||= api("/api/sites").catch(error => { request = null; throw error; });
  // Сторінка аудиту знає про свій сайт більше: щойно взяте в роботу чи нову оцінку після перевірки.
  window.seo.currentSite = (key, now) => { current = {key, now}; draw(); };

  function draw() {
    if (!box) return;
    if (current.now) known = known.map(site => site.key === current.key ? {...site, ...current.now} : site);
    try { sessionStorage.setItem(CACHE, JSON.stringify(known)); } catch {}
    box.replaceChildren(...known.map(site => h("a", {href: "/audits/" + site.id, "aria-current": site.key === current.key || location.pathname === "/audits/" + site.id ? "page" : null}, h("span", {class: "side-name", title: site.label}, site.label), site.fresh && !site.running && h("span", {class: "side-new"}, "є нове"), h("span", null, site.running ? "триває" : site.score == null ? "" : String(window.seoPlan.whole(site.score))))));
  }
  // Останній відомий перелік показуємо одразу, щоб меню не стрибало під час переходів.
  try { known = JSON.parse(sessionStorage.getItem(CACHE)) || []; } catch {}
  draw();
  function show(data) {
    known = data.sites.filter(site => (site.latest || site.active) && (site.mode === "site" || !site.key.startsWith("run:"))).slice(0, LIMIT)
      .map(site => ({key: site.key, label: site.label, id: (site.active?.status === "running" ? site.active : site.latest || site.active).id, score: site.latest?.score ?? null, fresh: Boolean(site.fresh), running: site.active?.status === "running"}));
    draw();
    return data;
  }
  // Після завершення аудиту перелік застарів і в меню, і на головній сторінці.
  window.seo.refreshSites = () => { request = null; return window.seo.sites().then(show); };
  window.seo.ready.then(window.seo.sites).then(show).catch(() => {});
})();
