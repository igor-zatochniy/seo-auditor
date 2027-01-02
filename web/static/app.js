"use strict";
(() => {
  const $ = id => document.getElementById(id);
  const labels = {running:"Виконується",pending:"Очікує",completed:"Завершено",completed_with_errors:"З помилками",failed:"Помилка",canceled:"Скасовано",abandoned:"Перервано",redirect:"Редирект",blocked_by_robots:"Закрито в robots.txt",file:"Файл"};
  const defaults = ["safe_url","status_code","scan_status","title","title_width_px","title_status","description","description_width_px","description_status","description_mobile_status","h1","canonical_url","meta_robots","links_count","images_missing_alt","word_count","own_words","response_ms"];
  const filters = {all:"Усі сторінки",errors:"Помилки", "4xx":"HTTP 4xx", "5xx":"HTTP 5xx",redirects:"Редиректи",robots_blocked:"Закриті в robots.txt",title_missing:"Без title",title_recommended:"Title поміститься",title_borderline:"Title на межі",title_high_risk:"Title обріжеться",description_missing:"Без description",description_mobile_risk:"Description обріжеться на телефоні",description_desktop_risk:"Description обріжеться на комп'ютері",h1_missing:"H1 відсутній",h1_multiple:"Декілька H1",canonical_missing:"Canonical відсутній",canonical_other:"Canonical на іншу сторінку",noindex:"Noindex / none",images_alt:"Зображення без alt",json_ld_absent:"JSON-LD відсутній",viewport_absent:"Viewport відсутній",truncated:"Обрізані метадані"};
  const runID = location.pathname.match(/^\/audits\/([a-f0-9-]{36})$/i)?.[1];
  defaults.push("html_raw_bytes", "googlebot_2mb_status");
  filters.googlebot_size_risk = "HTML від 2 МіБ";
	filters.jsonld_issues = "JSON-LD: застереження";
	defaults.push("rendering_status");
	filters.rendering_issues="JavaScript: неповна перевірка";
	filters.javascript_changes="Зміни після JavaScript";
	filters.main_content_js_risk="Основний вміст залежить від JavaScript";
  Object.assign(filters,{deep_pages:"Понад 3 кліки",orphan_candidates:"Без вхідних посилань",broken_internal:"Биті внутрішні посилання",redirecting_internal:"Внутрішні редиректи"});
  let fields = [], columns = defaults.slice(), rows = [], cursors = [""], next = "", resultRequest = 0;
  const notice = message => { $("notice").textContent = message; $("notice").hidden = !message; };
  const text = value => value == null || value === "" ? "—" : typeof value === "boolean" ? (value ? "Так" : "Ні") : typeof value === "object" ? "Докладніше у звіті сторінки" : String(value);
	const htmlFields = new Set("title title_char_count title_width_px title_status description description_char_count description_width_px description_status description_mobile_status serp_width_model serp_width_approximate h1 h1_count h2_to_h6_status canonical_url is_self_canonical meta_robots og_title og_description og_image twitter_card internal_links_count external_links_count links_count total_images images_empty_alt own_words microdata rdfa images_missing_alt has_json_ld structured_data has_viewport word_count".split(" "));
	const fieldText = (record, key) => record.html_parsed === false && htmlFields.has(key) || key === "robots_allowed" && record[key] == null ? "Не перевірено" : key === "soft_404_status" ? ({possible:"Можливий soft 404 — перевірте вручну",not_detected:"Сигнал не виявлено",not_checked:"Не перевірено"}[record[key]] || text(record[key])) : key === "crawl_depth" && record[key] != null && record.crawl_depth_provisional ? `${record[key]} · попередня оцінка` : text(record[key]);
	Object.assign(filters, {title_short:"Title закороткий",thin_content:"Мало власного тексту",images_empty_alt:"Порожній alt",canonical_conflict:"Canonical: HTML і заголовок різні",slow_response:"Повільна відповідь сервера",files:"Файли, не HTML"});
	Object.assign(filters, {possible_soft_404:"Можливий soft 404",unchecked_internal:"Є неперевірені внутрішні цілі"});
  const el = (tag, value, cls) => { const node = document.createElement(tag); if(value != null) node.textContent = value; if(cls) node.className = cls; return node; };
  const statusBadge = (status, label) => el("span", label || labels[status] || status, "badge " + (status === "completed" ? "success" : status === "failed" ? "error" : ["redirect","blocked_by_robots","completed_with_errors","abandoned"].includes(status) ? "warning" : ""));
  const metricStatusKeys = new Set(["title_status", "description_status", "description_mobile_status"]);
  metricStatusKeys.add("googlebot_2mb_status");
  // Ті самі слова, що й у файлах експорту (report_words.go).
  const statusWords = {Missing:"Немає","Too Short":"Закороткий","Too Long":"Задовгий",Recommended:"Поміститься",Borderline:"На межі","High truncation risk":"Кінець обріжеться",Safe:"Поміститься","May truncate":"Може обрізатися","Likely truncate":"Імовірно, обріжеться",OK:"Менше 2 МіБ","Googlebot cutoff risk":"Понад 2 МіБ: Google прочитає не все","Unknown (incomplete HTML)":"Невідомо: HTML прочитано не повністю"};
  const metricBadge = value => el("span", statusWords[value] || text(value), "badge " + (["Recommended","Safe","OK"].includes(value) ? "success" : ["Too Short","Borderline","May truncate","Unknown (incomplete HTML)"].includes(value) ? "warning" : ["High truncation risk","Likely truncate","Missing","Googlebot cutoff risk"].includes(value) ? "error" : ""));
  async function api(path, body, token, method = body === undefined ? "GET" : "POST") {
    const headers = {"X-SEO-Auditor-Request":"1"};
    if(method !== "GET") headers["Content-Type"] = "application/json";
    if(token) headers.Authorization = "Bearer " + token;
    const response = await fetch(path, {method, headers, credentials:"same-origin",body:body === undefined ? undefined : JSON.stringify(body)});
    const data = await response.json();
    if(!response.ok) throw new Error(data.error?.message || "Запит не виконано");
    return data;
  }
  function renderSummary(p, analytics) {
    const run = p.run; const summary = $("summary"); summary.replaceChildren();
    const outcomes = analytics?.groups.find(g=>g.label==="Результати")?.buckets || [];
    for(const [name,value] of [["Вибрано URL",run.total],["Оброблено завдань",p.counts.completed+p.counts.failed],["Завдання без збою (не лише 200)",p.counts.completed],["Збої виконання",p.counts.failed],...["Редиректи","Файли","Закрито в robots.txt"].map(name=>[name,outcomes.find(b=>b.label===name)?.value ?? "—"])]) {
      const item=el("div",null,"summary-item"); item.append(el("span",name,"summary-label"),el("strong",value,"summary-value")); summary.append(item);
    }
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
  const views = ["overview","pages","graph","international","duplicates","resources","routes","coverage","facets","rules","landing","structure","types","cdn"];
  const lazy = views.filter(view=>!["overview","pages","graph"].includes(view));
  function openView(view) {
    for(const name of views) { $(name).hidden=name!==view; $("tab-"+name).setAttribute("aria-selected",String(name===view)); }
    if(lazy.includes(view)) document.dispatchEvent(new Event("seo:"+view+"-open"));
  }
  function wire() {
    for(const [key,label] of Object.entries(filters)){ const option=el("option",label);option.value=key;$("filter").append(option); }
    document.querySelectorAll("[data-close]").forEach(button=>button.onclick=()=>$(button.dataset.close).close());
    for(const view of views) $("tab-"+view).onclick=()=>openView(view);
    $("graph-filter").onchange=safely(resetGraph);$("graph-target").onchange=safely(resetGraph);
    $("graph-reset").onclick=safely(()=>{$("graph-target").value="";$("graph-filter").value="all";return resetGraph();});
    $("graph-next").onclick=safely(()=>{if(graphNext)graphCursors.push(graphNext);return graph();});
    $("graph-previous").onclick=safely(()=>{if(graphCursors.length>1)graphCursors.pop();return graph();});
    $("columns-button").onclick=()=>{columnOptions();$("columns-dialog").showModal();}; $("reset-columns").onclick=()=>{columns=defaults.slice();try{localStorage.removeItem("seo-columns");}catch{}columnOptions();renderTable();};
    const reset=()=>{cursors=[""];return results();}; $("filter").onchange=safely(reset);$("page-size").onchange=safely(reset);
    let searchTimer; $("search").oninput=()=>{clearTimeout(searchTimer);searchTimer=setTimeout(safely(reset),300);};
    $("next").onclick=safely(()=>{cursors.push(next);return results();});$("previous").onclick=safely(()=>{cursors.pop();return results();});
  }
  // Таблиці завантажуються, коли користувач відкрив «Усі дані», а не разом із планом.
  let loading;
  async function load() {
    const schema=await api("/api/schema"); fields=schema.fields;
    try{const saved=JSON.parse(localStorage.getItem("seo-columns"));if(Array.isArray(saved)&&saved.length) columns=saved.filter(key=>fields.some(f=>f.key===key));}catch{}
    if(!columns.length) columns=defaults.slice();
    wire();
    const p=await api(`/api/audits/${runID}/progress`), site=p.run.mode==="site";
    for(const view of ["graph","resources","coverage","facets"]) $("tab-"+view).hidden=!site;
    $("target-states").replaceChildren();
    for(const [status,n] of Object.entries(p.counts)){ const span=el("span",labels[status]+" "); span.append(el("strong",n)); $("target-states").append(span); }
    await analytics(); renderSummary(p,analyticsData); await results(); if(site) await graph();
  }
  window.seoData={open(view){ loading??=load().catch(error=>{loading=undefined;notice(error.message);}); return view?loading.then(()=>openView(view)):loading; }};
})();
