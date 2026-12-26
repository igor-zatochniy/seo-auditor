"use strict";
// Спільні кроки браузерних перевірок: запустити аудит, дочекатися підсумку, відкрити таблицю.
async function start(page, text, {site = false, pages, depth, sitemaps} = {}) {
  await page.locator("#urls").fill(text);
  await page.locator(".audit-summary button").click();
  await page.locator(`[data-mode="${site ? "site" : "list"}"]`).click();
  if (pages !== undefined) await page.locator("#max-pages").fill(String(pages));
  if (depth !== undefined) await page.locator("#max-depth").fill(String(depth));
  if (sitemaps === false) await page.locator("#use-sitemaps").uncheck();
  await page.locator("#submit").click();
  await page.waitForURL(url => /^\/audits\/[a-f0-9-]{36}$/i.test(url.pathname));
  return new URL(page.url()).pathname.split("/").at(-1);
}
// Етапи з'являються, коли аудит завершено, а оцінку пораховано.
async function finished(page, timeout = 60000) {
  await page.locator('[data-key="stage-data"]').waitFor({timeout});
}
async function openData(page, view) {
  await finished(page);
  await page.locator('[data-key="stage-data"]').click();
  await page.waitForFunction(() => document.querySelector("#results-table thead th"));
  await page.locator("#tab-" + view).click();
}
module.exports = {start, finished, openData};
