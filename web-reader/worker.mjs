import { createInterface } from 'node:readline';
import { connect } from './browser.mjs';

const [channel, profile, mode] = process.argv.slice(2);
const login = mode === 'login';
let browser;

async function start() {
  if (!['chrome', 'msedge'].includes(channel) || !profile) throw 'telegram_web_setup_required';
  try {
    const { chromium } = await import('playwright-core');
    browser = await chromium.launchPersistentContext(profile, {
      channel, headless: !login, chromiumSandbox: true,
      acceptDownloads: false, viewport: { width: 1200, height: 800 }
    });
  } catch {
    throw 'telegram_web_setup_required';
  }
  const page = browser.pages()[0] || await browser.newPage();
  return connect(page, login);
}

const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
// Go closes stdin on cancellation and shutdown, including during a pending call.
lines.on('close', () => void browser?.close().catch(() => {}));
let run;
try {
  for await (const line of lines) {
    const req = JSON.parse(line);
    if ((req.op === 'login') !== login) break;
    run ??= await start();
    const response = await run(req);
    process.stdout.write(JSON.stringify(response) + '\n');
    if (login || response.error === 'telegram_reader_unavailable') break;
  }
} catch (e) {
  const known = ['telegram_web_setup_required', 'telegram_reader_login_required',
    'telegram_web_login_cancelled', 'telegram_web_incompatible'];
  const error = known.includes(e) ? e : 'telegram_reader_unavailable';
  process.stdout.write(JSON.stringify({ error }) + '\n');
} finally {
  lines.close();
  await browser?.close().catch(() => {});
}
