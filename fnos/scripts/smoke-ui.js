'use strict';
// Browser smoke test for a deployed ZTEPlus URL (fnOS verification helper).
// Usage:
//   PW_PATH=<playwright-core> CHROME_PATH=<msedge.exe> node fnos/scripts/smoke-ui.js <url> <screenshot.png>

const fs = require('node:fs');
const path = require('node:path');

function loadPlaywright() {
  const cands = [
    process.env.PW_PATH,
    path.resolve(__dirname, '..', '..', '..', '.browser-tool', 'node_modules', 'playwright-core'),
    'playwright-core'
  ].filter(Boolean);
  for (const c of cands) {
    try { return require(c); } catch { /* next */ }
  }
  throw new Error('playwright-core not found (set PW_PATH)');
}

const pw = loadPlaywright();
const EDGE = process.env.CHROME_PATH || 'C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe';
const url = process.argv[2] || 'http://192.168.5.3:9099/';
const shot = process.argv[3] || path.join(process.cwd(), 'smoke.png');

(async () => {
  const browser = await pw.chromium.launch({ executablePath: EDGE, headless: true });
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 820 }, locale: 'zh-CN', ignoreHTTPSErrors: true });
  const page = await ctx.newPage();
  const consoleErrors = [];
  const failed = [];
  page.on('console', m => { if (m.type() === 'error') consoleErrors.push(m.text().slice(0, 300)); });
  page.on('pageerror', e => consoleErrors.push('pageerror: ' + String(e).slice(0, 300)));
  page.on('response', r => { if (r.status() >= 400) failed.push(`${r.status()} ${r.url()}`); });

  const resp = await page.goto(url, { waitUntil: 'networkidle', timeout: 30000 });
  await page.waitForTimeout(1200);
  await page.screenshot({ path: shot, fullPage: false });

  const info = await page.evaluate(() => ({
    title: document.title,
    text: (document.body.innerText || '').replace(/\s+/g, ' ').slice(0, 400),
    passwordInputs: document.querySelectorAll('input[type=password]').length,
    buttons: Array.from(document.querySelectorAll('button')).map(b => (b.innerText || '').trim()).filter(Boolean).slice(0, 12),
    scripts: document.querySelectorAll('script[src]').length
  }));

  console.log(JSON.stringify({
    status: resp ? resp.status() : 0,
    url: page.url(),
    title: info.title,
    text: info.text,
    passwordInputs: info.passwordInputs,
    buttons: info.buttons,
    scripts: info.scripts,
    consoleErrors,
    failedRequests: failed.slice(0, 10),
    screenshot: shot
  }, null, 2));

  await browser.close();
  const ok = resp && resp.status() === 200 && info.title.includes('ZTEPlus') && info.scripts > 0 && failed.length === 0;
  process.exit(ok ? 0 : 2);
})().catch(e => { console.error('SMOKE ERROR', e); process.exit(3); });
