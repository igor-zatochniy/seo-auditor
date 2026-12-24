"use strict";
(() => {
  const $ = id => document.getElementById(id);
  const labels = {running:"Виконується",pending:"Очікує",completed:"Завершено",completed_with_errors:"З помилками",failed:"Помилка",canceled:"Скасовано",abandoned:"Перервано",redirect:"Редирект",blocked_by_robots:"Robots blocked",file:"Файл"};
  const defaults = ["safe_url","status_code","scan_status","title","title_width_px","title_status","description","description_width_px","description_status","description_mobile_status","h1","canonical_url","meta_robots","links_count","images_missing_alt","word_count","own_words","response_ms"];
  const filters = {all:"Усі сторінки",errors:"Помилки", "4xx":"HTTP 4xx", "5xx":"HTTP 5xx",redirects:"Редиректи",robots_blocked:"Robots blocked",title_missing:"Title відсутній",title_recommended:"Title: Recommended",title_borderline:"Title: Borderline",title_high_risk:"Title: High truncation risk",description_missing:"Description відсутній",description_mobile_risk:"Description: Mobile risk",description_desktop_risk:"Description: Desktop risk",h1_missing:"H1 відсутній",h1_multiple:"Декілька H1",canonical_missing:"Canonical відсутній",canonical_other:"Non-self canonical",noindex:"Noindex / none",images_alt:"Зображення без alt",json_ld_absent:"JSON-LD відсутній",viewport_absent:"Viewport відсутній",truncated:"Обрізані метадані"};
  const runID = location.pathname.match(/^\/audits\/([a-f0-9-]{36})$/i)?.[1];
  defaults.push("html_raw_bytes", "googlebot_2mb_status");
  filters.googlebot_size_risk = "Googlebot: HTML ≥2 MiB";
	filters.jsonld_issues = "JSON-LD: застереження";
	defaults.push("rendering_status");
	filters.rendering_issues="JavaScript: неповна перевірка";
	filters.javascript_changes="Зміни після JavaScript";
	filters.main_content_js_risk="Основний вміст залежить від JavaScript";
  Object.assign(filters,{deep_pages:"Понад 3 кліки",orphan_candidates:"Orphan candidates",broken_internal:"Биті внутрішні посилання",redirecting_internal:"Внутрішні редиректи"});
  let fields = [], columns = defaults.slice(), rows = [], cursors = [""], next = "", historyNext = "", historyCursor = "", pollTimer, refreshCount = 0, lastStatus = "", resultRequest = 0;
  const notice = message => { $("notice").textContent = message; $("notice").hidden = !message; };
  const text = value => value == null || value === "" ? "—" : typeof value === "boolean" ? (value ? "Так" : "Ні") : typeof value === "object" ? "Докладніше у звіті сторінки" : String(value);
	const htmlFields = new Set("title title_char_count title_width_px title_status description description_char_count description_width_px description_status description_mobile_status serp_width_model serp_width_approximate h1 h1_count h2_to_h6_status canonical_url is_self_canonical meta_robots og_title og_description og_image twitter_card internal_links_count external_links_count links_count total_images images_empty_alt own_words microdata rdfa images_missing_alt has_json_ld structured_data has_viewport word_count".split(" "));
	const fieldText = (record, key) => record.html_parsed === false && htmlFields.has(key) || key === "robots_allowed" && record[key] == null ? "Не перевірено" : key === "soft_404_status" ? ({possible:"Можливий soft 404 — перевірте вручну",not_detected:"Сигнал не виявлено",not_checked:"Не перевірено"}[record[key]] || text(record[key])) : key === "crawl_depth" && record[key] != null && record.crawl_depth_provisional ? `${record[key]} · попередня оцінка` : text(record[key]);
	Object.assign(filters, {title_short:"Title: Too Short",thin_content:"Мало власного тексту",images_empty_alt:"Порожній alt",canonical_conflict:"Canonical: HTML і заголовок різні",slow_response:"Повільна відповідь сервера",files:"Файли, не HTML"});
	Object.assign(filters, {possible_soft_404:"Можливий soft 404",unchecked_internal:"Є неперевірені внутрішні цілі"});
  const el = (tag, value, cls) => { const node = document.createElement(tag); if(value != null) node.textContent = value; if(cls) node.className = cls; return node; };
  const statusText = run => run.status === "canceled" && run.resumable ? "Зупинено" : labels[run.status] || run.status;
  const statusBadge = (status, label) => el("span", label || labels[status] || status, "badge " + (status === "completed" ? "success" : status === "failed" ? "error" : ["redirect","blocked_by_robots","completed_with_errors","abandoned"].includes(status) ? "warning" : ""));
  const metricStatusKeys = new Set(["title_status", "description_status", "description_mobile_status"]);
  metricStatusKeys.add("googlebot_2mb_status");
  const metricBadge = value => el("span", text(value), "badge " + (["Recommended","Safe","OK"].includes(value) ? "success" : ["Too Short","Borderline","May truncate","Unknown (incomplete HTML)"].includes(value) ? "warning" : ["High truncation risk","Likely truncate","Missing","Googlebot cutoff risk"].includes(value) ? "error" : ""));
  async function api(path, body, token, method = body === undefined ? "GET" : "POST") {
    const headers = {"X-SEO-Auditor-Request":"1"};
    if(method !== "GET") headers["Content-Type"] = "application/json";
    if(token) headers.Authorization = "Bearer " + token;
    const response = await fetch(path, {method, headers, credentials:"same-origin",body:body === undefined ? undefined : JSON.stringify(body)});
    const data = await response.json();
    if(!response.ok) throw new Error(data.error?.message || "Запит не виконано");
    return data;
  }
  function formatDate(value) { return value ? new Date(value).toLocaleString("uk-UA") : "—"; }
  function elapsed(start, finish) { const s = Math.max(0,Math.round(((finish ? new Date(finish) : new Date()) - new Date(start))/1000)); return s < 60 ? s+" с" : s < 3600 ? Math.floor(s/60)+" хв "+s%60+" с" : Math.floor(s/3600)+" год "+Math.floor(s%3600/60)+" хв"; }
  function roughTime(seconds) { const minutes = Math.max(1,Math.round(seconds/60)); if(minutes < 60) return minutes+" хв"; const rounded = Math.round(minutes/5)*5; return Math.floor(rounded/60)+" год"+(rounded%60 ? " "+rounded%60+" хв" : ""); }
  async function loadHistory() {
    const data = await api("/api/audits?cursor="+encodeURIComponent(historyCursor));
    const list = $("history-list"); list.replaceChildren(); historyNext = data.next;
    for(const run of data.runs) {
      const link = el("a",null,"history-row"); link.href = "/audits/"+run.id;
      for(const [label,value] of [["Початок",formatDate(run.started_at)],["Аудит",run.id.slice(0,8)],["Статус",run.status],["URL",run.total],["Завдання без збою",run.successful],["Збої виконання",run.failed]]) {
        const cell = el("span"); cell.append(el("small",label)); cell.append(label === "Статус" ? statusBadge(value,statusText(run)) : el("span",value));
        if(label === "Початок") cell.append(el("small",elapsed(run.started_at,run.finished_at)));
        link.append(cell);
      }
      link.title = "Тривалість: "+elapsed(run.started_at,run.finished_at); link.append(el("span","→"));
      const item = el("div",null,"history-item"), remove = el("button","Видалити","danger history-delete"); remove.type = "button";
      remove.disabled = !deletable(run); remove.title = remove.disabled ? "Спочатку зупиніть аудит" : "Видалити аудит";
      remove.setAttribute("aria-label",`Видалити аудит ${run.id.slice(0,8)} від ${formatDate(run.started_at)}`);
      remove.onclick = safely(()=>askDelete(run)); item.append(link,remove); list.append(item);
    }
    if(!data.runs.length) list.append(el("div","Аудитів ще немає","empty"));
    $("history-next").hidden = !historyNext;
  }
  // Після аварії запуск лишається running, але вже придатний до відновлення.
  const deletable = run => run.status !== "running" || run.resumable;
  let deleteRun = null;
  async function askDelete(run) {
    deleteRun = run; $("delete-status").textContent = ""; $("delete-confirm").disabled = true; $("delete-confirm").textContent = "Видалити назавжди";
    $("delete-summary").textContent = `Аудит ${run.id.slice(0,8)} від ${formatDate(run.started_at)}, URL: ${run.total}.`;
    $("delete-details").textContent = "Перевіряємо пов’язані дані…"; $("delete-dialog").showModal();
    try {
      const info = await api(`/api/audits/${run.id}/deletion`);
      if(deleteRun !== run) return;
      if(!info.allowed) { $("delete-details").textContent = info.reason; return; }
      const extra = [info.geo_reports ? `GEO-звіти (${info.geo_reports}) разом із відповідями та порівняннями конкурентів` : "", info.search_imports ? `імпорти Google Search Console (${info.search_imports})` : "", info.scheduled ? "запис в історії моніторингу" : ""].filter(Boolean);
      $("delete-details").textContent = "Буде видалено всі сторінки, посилання й звіт цього аудиту" + (extra.length ? ", а також " + extra.join(", ") : "") + ". Відновити їх неможливо. Інші аудити не зміняться.";
      $("delete-confirm").disabled = false;
    } catch(error) { if(deleteRun === run) { $("delete-details").textContent = ""; $("delete-status").textContent = error.message; } }
  }
  async function confirmDelete() {
    const run = deleteRun; $("delete-confirm").disabled = true; $("delete-confirm").textContent = "Видалення…"; $("delete-status").textContent = "";
    try {
      await api(`/api/audits/${run.id}`, undefined, undefined, "DELETE");
      if(runID) { location.assign("/audits"); return; }
      $("delete-dialog").close(); await loadHistory();
      if(historyCursor && !$("history-list").querySelector(".history-item")) { historyCursor = ""; await loadHistory(); }
    } catch(error) { $("delete-status").textContent = error.message; $("delete-confirm").textContent = "Видалити назавжди"; $("delete-confirm").disabled = false; }
  }
  function countURLs() {
    const lines = $("urls").value.split(/\r?\n/).map(s=>s.trim()).filter(Boolean); const set = new Set(); let duplicates=0,invalid=0;
    for(const line of lines) { try { const u = new URL(line); u.hash=""; if(!["http:","https:"].includes(u.protocol)||u.username||u.password) throw Error(); if(set.has(u.href)) duplicates++; else set.add(u.href); } catch { invalid++; } }
    $("url-count").textContent=set.size; $("duplicate-count").textContent=duplicates; $("invalid-count").textContent=invalid;
  }
  async function submit(event) {
    event.preventDefault(); notice(""); $("submit").disabled=true;
    const site=document.querySelector('input[name="mode"]:checked').value==="site";
    const body=site?{mode:"site",site:{root_url:$("root-url").value,max_pages:Number($("max-pages").value),max_depth:Number($("max-depth").value),use_sitemaps:$("use-sitemaps").checked,exclude:$("exclude").value.split(",").map(s=>s.trim()).filter(Boolean),skip_variants:$("skip-variants").checked,check_resources:$("check-resources").checked}}:{urls:$("urls").value};
	if(site)body.site.discover_rendered_links=$("render-javascript").checked&&$("discover-rendered").checked;
	body.render_javascript=$("render-javascript").checked;
	body.speed=document.querySelector('input[name="speed"]:checked').value;
    try { const run = await api("/api/audits",body); $("urls").value=""; location.assign("/audits/"+run.id); }
    catch(error) { notice(error.message); $("submit").disabled=false; }
  }
  function renderSummary(p, analytics) {
    const run = p.run; const summary = $("summary"); summary.replaceChildren();
    const outcomes = analytics?.groups.find(g=>g.label==="Результати")?.buckets || [];
    for(const [name,value] of [["Вибрано URL",run.total],["Оброблено завдань",p.counts.completed+p.counts.failed],["Завдання без збою (не лише 200)",p.counts.completed],["Збої виконання",p.counts.failed],...["Редиректи","Файли","Robots blocked"].map(name=>[name,outcomes.find(b=>b.label===name)?.value ?? "—"])]) {
      const item=el("div",null,"summary-item"); item.append(el("span",name,"summary-label"),el("strong",value,"summary-value")); summary.append(item);
    }
  }
  function renderNotice(info) {
    const texts={
      redirect_followed:()=>`Адреса ${info.from} перенаправляє на ${info.to}. Це той самий сайт, тому обхід виконано з кінцевої адреси.`,
      redirect_external:()=>`Стартова адреса ${info.from} перенаправляє${info.http?" (HTTP "+info.http+")":""} на інший сайт: ${info.to}. Перевірено лише редирект, сторінки кінцевого сайту не обходились.`,
      throttled:()=>`Сайт ${info.host} обмежує кількість запитів (HTTP 429/503)${info.pace>0?`: зараз це близько ${info.pace<10?info.pace.toFixed(1).replace(".",","):Math.round(info.pace)} сторінок за хвилину`:"; програма підбирає темп, який він дозволяє"}. Швидше замість сторінок були б помилки. Щоб прискорити, попросіть адміністратора сайту додати вашу IP-адресу у винятки або виключіть зайві розділи в новому аудиті.`,
      rate_limited:()=>"Сервер стабільно обмежує запити (HTTP 429/503). Обхід зупинено, щоб не записати хибні помилки. Відновіть аудит пізніше: уже перевірені сторінки збережено.",
      offline:()=>`Немає зв’язку із сайтом ${info.host}. Перевірте інтернет: аудит продовжиться сам, щойно зв’язок з’явиться, а сторінки не позначаються як помилкові.`,
      unreachable:()=>"Зв’язок із сайтом зник і не відновився за пів години, тому обхід зупинено. Перевірте інтернет і натисніть «Відновити аудит»: уже перевірені сторінки збережено."
    };
    const known=Boolean(info&&texts[info.kind]);
    $("run-notice").hidden=!known; $("run-notice-text").textContent=known?texts[info.kind]():"";
    $("continue-redirect").hidden=!known||info.kind!=="redirect_external";
  }
  function renderEstimate(p) {
    const stopped=p.run.status==="canceled"&&p.run.resumable, show=stopped||p.run.status==="running"&&(p.remaining>0||p.resources); $("run-estimate").hidden=!show; if(!show) return;
    if(stopped) { $("run-estimate").textContent="Аудит зупинено. Протягом 30 днів його можна продовжити кнопкою «Відновити аудит»: перевірені сторінки вдруге не скануються."; return; }
    if(p.resources) { $("run-estimate").textContent=`Усі сторінки перевірено. Перевіряємо картинки, файли та посилання на інші сайти: ${p.resources.checked.toLocaleString("uk-UA")} із ${p.resources.total.toLocaleString("uk-UA")}. Якщо зупинити аудит зараз, результати сторінок залишаться.`; return; }
    const pages=p.remaining.toLocaleString("uk-UA");
    $("run-estimate").textContent=p.remaining_seconds?`Залишилося приблизно ${roughTime(p.remaining_seconds)} · сторінок у черзі: ${pages}. Аудит можна зупинити й продовжити пізніше.`:`Сторінок у черзі: ${pages}. Прогноз часу з’явиться, коли стане відомий темп.`;
  }
  let analyticsData;
  async function analytics() {
    analyticsData = await api(`/api/audits/${runID}/analytics`);
    $("parsed-count").textContent = `${analyticsData.parsed} HTML сторінок · ${analyticsData.total} результатів`;
    const charts=$("analytics"); charts.replaceChildren();
    for(const group of analyticsData.groups) {
      const chart=el("section",null,"chart"); chart.append(el("h3",group.label)); const max=Math.max(1,...group.buckets.map(b=>b.value));
      for(const bucket of group.buckets) {
        const row=el("div",null,"chart-row"), label=el("div",null,"chart-label"), bar=el("progress");
        label.append(el("span",bucket.label),el("strong",Number(bucket.value.toFixed(1)).toLocaleString("uk-UA")));
        bar.max=max; bar.value=bucket.value; bar.setAttribute("aria-label",bucket.label); row.append(label,bar); chart.append(row);
      }
      if(!group.buckets.length) chart.append(el("span","Немає","muted")); charts.append(chart);
    }
  }
  async function progress() {
    clearTimeout(pollTimer);
    try {
      const p=await api(`/api/audits/${runID}/progress`); const run=p.run;
      $("tab-graph").hidden=run.mode!=="site";$("tab-resources").hidden=run.mode!=="site";
      $("tab-coverage").hidden=run.mode!=="site";$("tab-facets").hidden=run.mode!=="site";
      const badge=statusBadge(run.status,statusText(run)); badge.id="run-status"; $("run-status").replaceWith(badge);
      $("run-reference").textContent="АУДИТ / "+run.id;
      $("run-time").textContent=`${formatDate(run.started_at)} · ${elapsed(run.started_at,run.finished_at)}`;
      $("run-progress").value=p.percentage; $("percentage").textContent=Math.round(p.percentage)+"%";
      $("target-states").replaceChildren();
      for(const [status,n] of Object.entries(p.counts)){ const span=el("span",labels[status]+" "); span.append(el("strong",n)); $("target-states").append(span); }
      $("cancel").hidden=run.status!=="running"; $("resume").hidden=!run.resumable; $("delete").hidden=!deletable(run); $("delete").onclick=safely(()=>askDelete(run));
      for(const format of ["issues-html","issues-csv","html","csv"]) { $(format+"-export").setAttribute("aria-disabled",String(run.status==="running")); }
      if(refreshCount++%10===0 || lastStatus!==run.status) { await analytics(); await results(); if(run.mode==="site") await graph(); }
      lastStatus=run.status; renderSummary(p,analyticsData); renderNotice(run.status!=="running"?p.notice:p.offline_host?{kind:"offline",host:p.offline_host}:p.throttled_host?{kind:"throttled",host:p.throttled_host,pace:p.pages_per_minute}:null); renderEstimate(p);
      if(run.status==="running") pollTimer=setTimeout(progress,1000);
    } catch(error) { notice(error.message); pollTimer=setTimeout(progress,3000); }
  }
  async function results() {
    const serial=++resultRequest;
    const query=new URLSearchParams({filter:$("filter").value,search:$("search").value,limit:$("page-size").value,after:cursors[cursors.length-1]});
    const data=await api(`/api/audits/${runID}/results?${query}`);
    if(serial!==resultRequest) return;
    rows=data.rows; next=data.next; renderTable(); $("next").disabled=!next; $("previous").disabled=cursors.length===1;
    $("page-number").textContent=cursors.length; $("row-count").textContent=rows.length+" результатів на сторінці";
  }
  function renderTable() {
    const selected=fields.filter(f=>columns.includes(f.key)); const header=el("tr");
    for(const field of selected) header.append(el("th",field.label)); $("results-table").querySelector("thead").replaceChildren(header);
    const body=$("results-table").querySelector("tbody"); body.replaceChildren();
    for(const record of rows) {
      const row=el("tr"); row.tabIndex=0;
      for(const field of selected) { const td=el("td"); td.append(field.key==="rendering_status" ? window.seoRendering.badge(record[field.key]) : field.key==="rendering" ? el("span",["completed","partial","failed"].includes(record.rendering_status) ? "HTML → DOM" : "—") : field.key==="scan_status" ? statusBadge(record[field.key]) : metricStatusKeys.has(field.key) && record.html_parsed !== false ? metricBadge(record[field.key]) : el("span",fieldText(record,field.key),"cell-text")); row.append(td); }
      row.addEventListener("click",()=>details(record)); row.addEventListener("keydown",e=>{if(e.key==="Enter") details(record);}); body.append(row);
    }
    if(!rows.length) { const row=el("tr"),td=el("td","Результатів за цим фільтром немає","empty"); td.colSpan=Math.max(1,selected.length); row.append(td); body.append(row); }
  }
	let detailRequest=0;
  async function details(record) {
	const serial=++detailRequest;
    $("detail-url").textContent=text(record.safe_url); const content=$("detail-content"); content.replaceChildren();
    let group="",list;
    for(const field of fields) { if(field.key==="rendering"||field.key==="rendering_status"||field.key==="geo_signals"||field.key==="structured_data")continue; if(group!==field.group) { group=field.group; list=el("dl"); content.append(el("h3",group),list); } const value=el("dd"); value.append(metricStatusKeys.has(field.key) && record.html_parsed !== false ? metricBadge(record[field.key]) : document.createTextNode(fieldText(record,field.key))); list.append(el("dt",field.label),value); }
	if(record.html_parsed !== false) content.append(window.seoStructuredData.details(record.structured_data));
	content.append(window.seoCrux.details(runID,record));
	const recrawl=el("button","Перевірити сторінку повторно");recrawl.type="button";recrawl.onclick=async()=>{recrawl.disabled=true;try{const body={};if(record.safe_url?.includes("?")){const original=window.prompt("Оригінальний URL сторінки","");if(!original)return;body.url=original;}const run=await api(`/api/audits/${runID}/results/${record.target_id}/recrawl`,body);location.assign("/audits/"+run.id);}catch(error){notice(error.message);}finally{recrawl.disabled=false;}};content.append(recrawl);
	content.append(window.seoDiagnostics.details(record.geo_signals));
	const rendering=window.seoRendering.details(record);content.prepend(rendering);
    $("details-dialog").showModal();
	if(["completed","partial","failed"].includes(record.rendering_status)) {
	 try {const data=await api(`/api/audits/${runID}/results/${encodeURIComponent(record.target_id)}/rendering`);if(serial===detailRequest&&$("details-dialog").open)rendering.replaceWith(window.seoRendering.details({...record,rendering:data}));}
	 catch(error){if(serial===detailRequest)rendering.append(el("p",error.message,"error"));}
	}
  }
  function columnOptions() {
    const container=$("column-options"); container.replaceChildren();
    for(const field of fields) {
      const label=el("label"), input=el("input"); input.type="checkbox"; input.checked=columns.includes(field.key);
      input.addEventListener("change",()=>{ if(input.checked) columns.push(field.key); else columns=columns.filter(k=>k!==field.key); if(!columns.length) { columns=["safe_url"]; columnOptions(); } try{localStorage.setItem("seo-columns",JSON.stringify(columns));}catch{} renderTable(); });
      label.append(input,document.createTextNode(field.label)); container.append(label);
    }
  }
  let graphCursors=[{after:0,ordinal:0}], graphNext=null, graphRequest=0;
  async function graph() {
    const serial=++graphRequest, cursor=graphCursors[graphCursors.length-1];
    const params=new URLSearchParams({...cursor,filter:$("graph-filter").value,target:$("graph-target").value});
    const data=await api(`/api/audits/${runID}/graph?${params}`);
    if(serial!==graphRequest||!data.site)return;
    const s=data.site;
    $("graph-root").textContent=s.root;
    $("graph-status").textContent=s.ready?(s.coverage?.graph_partial?"Частковий граф збережено":"Метрики графа обчислено"):"Збір графа";
    $("graph-summary").replaceChildren();
    for(const [name,value] of [["Сторінки",s.nodes],["Посилання",s.edges],["Без відомих inlinks (кандидати)",s.ready?s.orphans:"—"],["Понад 3 кліки за відомими шляхами",s.ready?s.deep:"—"],["Цілі без перевіреного HTTP",s.unresolved],["Sitemap",s.sitemap_state]]) {
      const item=el("span",name+" ");item.append(el("strong",value));$("graph-summary").append(item);
    }
    const coverage=s.coverage;
    $("graph-warning").textContent=[s.warning,s.limited?"Досягнуто ліміт обходу.":"",s.truncated?`Неповний набір посилань: ${s.truncated} сторінок.`:"",s.unresolved?"Нуль знайдених редиректів не виключає редиректів серед неперевірених цілей.":"",coverage?.sitemap_known?`HTTP перевірено для ${coverage.sitemap_checked} із ${coverage.sitemap_known} відомих URL sitemap (${coverage.sitemap_percent.toFixed(1)}%).`:"",coverage?.graph_partial?`Обхід неповний: ${(coverage.reasons||[]).join("; ")}. Глибина попередня; вхідні посилання не знайдені лише серед перевірених сторінок.`:"",s.discover_rendered_links?"HTML + DOM":"HTML"].filter(Boolean).join(" ");
    const body=$("graph-table").querySelector("tbody");body.replaceChildren();
    for(const edge of data.edges) {
      const row=el("tr");
      for(const [id,url] of [[edge.from,edge.source],[edge.to,edge.destination]]) {
        const cell=el("td");
        if(id){const button=el("button",url,"node-link");button.type="button";button.title="Target "+id;button.onclick=safely(()=>{$("graph-target").value=id;return resetGraph();});cell.append(button,el("small","#"+id,"muted"));}
        else cell.append(el("span",url));row.append(cell);
      }
      row.append(el("td",text(edge.anchor)));
      const result=el("td");result.append(edge.http==null?el("span",edge.status||"Не перевірено","muted"):el("span",String(edge.http),"badge "+(edge.http>=400?"error":edge.http>=300?"warning":"success")));row.append(result);
      const kind=el("td",edge.kind==="redirect"?"Редирект":edge.internal?"Внутрішнє":"Зовнішнє");kind.append(el("small",{html:"HTML",rendered:"DOM",both:"HTML + DOM"}[edge.discovery_source]||"HTML","muted"));row.append(kind,el("td",edge.nofollow?"Так":"Ні"));body.append(row);
    }
    if(!data.edges.length){const row=el("tr"),cell=el("td","Посилань за цим фільтром немає","empty");cell.colSpan=6;row.append(cell);body.append(row);}
    const last=data.edges[data.edges.length-1];graphNext=data.more&&last?{after:last.from,ordinal:last.ordinal}:null;
    $("graph-previous").disabled=graphCursors.length===1;$("graph-next").disabled=!graphNext;$("graph-page").textContent=`Сторінка ${graphCursors.length} · ${data.edges.length} посилань`;
  }
  function resetGraph(){graphCursors=[{after:0,ordinal:0}];return graph();}
  const safely = fn => async (...args) => { try { await fn(...args); } catch(error) { notice(error.message); } };
  async function init() {
    const fragment=new URLSearchParams(location.hash.slice(1)); const token=fragment.get("access_token");
    if(token) { window.history.replaceState(null,"",location.pathname+location.search); await api("/api/session",{},token); }
    const schema=await api("/api/schema"); fields=schema.fields;
	$("render-javascript").disabled=!schema.rendering_available;
	for(const input of document.querySelectorAll('input[name="speed"]')) input.checked=input.value===schema.crawl_speed;
	$("render-availability").textContent=schema.rendering_available?"":"Chromium не налаштовано";
	const discoveryControl=()=>{const site=document.querySelector('input[name="mode"]:checked').value==="site";$("discover-rendered").disabled=!site||!$("render-javascript").checked;};
	$("render-javascript").onchange=discoveryControl;
    try{const saved=JSON.parse(localStorage.getItem("seo-columns"));if(Array.isArray(saved)&&saved.length) columns=saved.filter(key=>fields.some(f=>f.key===key));}catch{}
    if(!columns.length) columns=defaults.slice();
    $("limit-label").textContent="До "+schema.max_urls.toLocaleString("uk-UA")+" URL";
    $("home").hidden=Boolean(runID)||location.pathname==="/audits"; $("report").hidden=!runID; $("history-section").hidden=Boolean(runID);
    $(runID||location.pathname==="/audits"?"history-nav":"new-nav").classList.add("active");
    for(const [key,label] of Object.entries(filters)){ const option=el("option",label);option.value=key;$("filter").append(option); }
    $("urls").addEventListener("input",countURLs); $("clear").onclick=()=>{$("urls").value="";countURLs();$("urls").focus();}; $("audit-form").onsubmit=submit;
    document.querySelectorAll('input[name="mode"]').forEach(input=>input.onchange=()=>{
      const site=document.querySelector('input[name="mode"]:checked').value==="site";
      $("limit-label").textContent="До "+(site?Number($("max-pages").max):schema.max_urls).toLocaleString("uk-UA")+" URL";
      $("list-input").hidden=site;$("site-input").hidden=!site;$("urls").disabled=site;$("urls").required=!site;$("root-url").required=site;
      for(const id of ["root-url","max-pages","max-depth","use-sitemaps","skip-variants","check-resources","exclude"])$(id).disabled=!site;
	  discoveryControl();
      $("clear").hidden=site;document.querySelector(".input-counts").hidden=site;
    });
    $("history-refresh").onclick=safely(()=>{historyCursor="";return loadHistory();}); $("history-next").onclick=safely(()=>{historyCursor=historyNext;return loadHistory();});
    document.querySelectorAll("[data-close]").forEach(button=>button.onclick=()=>$(button.dataset.close).close());
    $("delete-confirm").onclick=safely(confirmDelete);
    if(!runID) { await loadHistory(); return; }
    for(const format of ["issues-html","issues-csv","html","csv"]) $(format+"-export").href=`/api/audits/${runID}/export/${format}`;
    for(const view of ["overview","pages","graph","international","duplicates","resources","routes","coverage","facets","rules","landing","structure","types","cdn"]) $("tab-"+view).onclick=()=>{for(const name of ["overview","pages","graph","international","duplicates","resources","routes","coverage","facets","rules","landing","structure","types","cdn"]) { $(name).hidden=name!==view; $("tab-"+name).setAttribute("aria-selected",String(name===view)); } if(["international","duplicates","resources","routes","coverage","facets","rules","landing","structure","types","cdn"].includes(view)) document.dispatchEvent(new Event("seo:"+view+"-open")); };
    $("graph-filter").onchange=safely(resetGraph);$("graph-target").onchange=safely(resetGraph);
    $("graph-reset").onclick=safely(()=>{$("graph-target").value="";$("graph-filter").value="all";return resetGraph();});
    $("graph-next").onclick=safely(()=>{if(graphNext)graphCursors.push(graphNext);return graph();});
    $("graph-previous").onclick=safely(()=>{if(graphCursors.length>1)graphCursors.pop();return graph();});
    $("columns-button").onclick=()=>{columnOptions();$("columns-dialog").showModal();}; $("reset-columns").onclick=()=>{columns=defaults.slice();try{localStorage.removeItem("seo-columns");}catch{}columnOptions();renderTable();};
    $("cancel").onclick=safely(async()=>{ $("cancel").disabled=true; try{await api(`/api/audits/${runID}/cancel`,{});$("cancel").textContent="Завершення…";await progress();}finally{$("cancel").disabled=false;$("cancel").textContent="Зупинити аудит";} });
    $("resume").onclick=safely(async()=>{ $("resume").disabled=true;try{await api(`/api/audits/${runID}/resume`,{});await progress();}finally{$("resume").disabled=false;} });
    $("continue-redirect").onclick=safely(async()=>{ $("continue-redirect").disabled=true;try{const run=await api(`/api/audits/${runID}/continue-redirect`,{});location.assign("/audits/"+run.id);}finally{$("continue-redirect").disabled=false;} });
    const reset=()=>{cursors=[""];return results();}; $("filter").onchange=safely(reset);$("page-size").onchange=safely(reset);
    let searchTimer; $("search").oninput=()=>{clearTimeout(searchTimer);searchTimer=setTimeout(safely(reset),300);};
    $("next").onclick=safely(()=>{cursors.push(next);return results();});$("previous").onclick=safely(()=>{cursors.pop();return results();});
    await progress();
  }
  init().catch(error=>notice(error.message));
})();
