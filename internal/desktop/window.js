// Працює на кожній сторінці у вікні програми: звичайному браузеру це не потрібно.
(() => {
  const tell = (action, value = "") => window.chrome.webview.postMessage(`${action} ${value}`);

  const follow = event => {
    const link = event.target instanceof Element && event.target.closest("a[href]");
    if (!link || event.button > 1) return;
    const address = new URL(link.href.baseVal ?? link.href, location.href);
    if (address.origin !== location.origin) {
      // Сторінки сайтів відкриває звичайний браузер, у якому вже виконано вхід.
      if (/^https?:$/.test(address.protocol)) tell("open", address.href);
    } else if (address.pathname.startsWith("/api/")) {
      // Файли звітів зберігає вікно Windows «Зберегти як».
      if (link.getAttribute("aria-disabled") !== "true") tell("save", address.href);
    } else {
      return;
    }
    event.preventDefault();
  };
  addEventListener("click", follow, true);
  addEventListener("auxclick", follow, true);

  addEventListener("seo-auditor-saved", event => {
    document.getElementById("saved-file")?.remove();
    const box = document.createElement("div");
    box.id = "saved-file";
    box.setAttribute("role", "status");
    box.style.cssText = "position:fixed;right:24px;bottom:24px;z-index:9999;max-width:min(460px,calc(100vw - 48px));padding:18px 20px;"
      + "border:1px solid var(--line-strong);border-radius:12px;background:var(--surface);color:var(--ink);box-shadow:0 12px 40px var(--shadow);overflow-wrap:anywhere";
    const title = document.createElement("strong");
    title.textContent = "Файл збережено";
    const name = document.createElement("div");
    name.textContent = event.detail;
    name.style.cssText = "margin:4px 0 14px;color:var(--soft)";
    const actions = document.createElement("div");
    actions.style.cssText = "display:flex;flex-wrap:wrap;gap:10px";
    box.append(title, name, actions);
    for (const [label, action, look] of [["Відкрити", "open-saved", "primary"], ["Показати в теці", "show-saved", ""]]) {
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = label;
      button.className = look;
      button.onclick = () => { tell(action); box.remove(); };
      actions.append(button);
    }
    document.body.append(box);
    setTimeout(() => box.remove(), 15000);
  });
})();
