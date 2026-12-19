import { createInterface } from 'node:readline';
import { connect } from './browser.mjs';

const [channel, profile, mode] = process.argv.slice(2);
const login = mode === 'login';
let browser, closePromise;
let closing = false;

function closeBrowser() {
  closing = true;
  if (browser) closePromise ??= browser.close().catch(() => {});
  return closePromise;
}

async function start() {
  if (!['chrome', 'msedge', 'chromium'].includes(channel) || !profile) throw 'telegram_web_setup_required';
  try {
    const { chromium } = await import('playwright-core');
    if (closing) return;
    browser = await chromium.launchPersistentContext(profile, {
      ...(channel === 'chromium' ? { executablePath: '/usr/bin/chromium' } : { channel }),
      headless: !login, chromiumSandbox: true,
      acceptDownloads: false, viewport: { width: 1200, height: 800 }
    });
  } catch {
    throw 'telegram_web_setup_required';
  }
  // EOF may arrive before launchPersistentContext resolves. The finally
  // block will close the newly created context without navigating the page.
  if (closing) return;
  const page = browser.pages()[0] || await browser.newPage();
  return connect(page, login);
}

const lines = createInterface({ input: process.stdin, crlfDelay: Infinity });
// Go closes stdin on cancellation and shutdown, including during a pending call.
lines.on('close', closeBrowser);
process.once('SIGINT', () => lines.close());
process.once('SIGTERM', () => lines.close());
let run;
try {
  for await (const line of lines) {
    if (closing) break;
    const req = JSON.parse(line);
    if ((req.op === 'login') !== login) break;
    run ??= await start();
    if (closing) break;
    const response = await run(req);
    if (closing) break;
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
  await closeBrowser();
}
