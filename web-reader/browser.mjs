import { createReader } from './reader.mjs';

export const webURL = 'https://web.telegram.org/k/';

export async function connect(page, login) {
  await page.goto(webURL, { waitUntil: 'domcontentloaded', timeout: 45000 });
  try {
    await page.waitForFunction(() => {
      if (location.origin !== 'https://web.telegram.org' || location.pathname !== '/k/') return true;
      const chats = document.getElementById('page-chats');
      return chats && chats.getClientRects().length && !document.body.classList.contains('has-auth-pages') &&
        !document.querySelector('.passcode-lock-screen:not(.passcode-lock-screen--hidden)');
    }, undefined, { timeout: login ? 240000 : 20000 });
  } catch {
    if (login) throw 'telegram_web_login_cancelled';
    throw 'telegram_reader_login_required';
  }
  const atWebK = () => page.url().split(/[?#]/, 1)[0] === webURL;
  if (!atWebK()) throw 'telegram_web_incompatible';
  // Web K can render the chat list before the internal API becomes ready.
  try {
    await page.waitForFunction(() => window.rootScope?.myId &&
      typeof window.rootScope.managers?.apiManager?.invokeApi === 'function', undefined, { timeout: 10000 });
  } catch {
    if (login && page.isClosed()) throw 'telegram_web_login_cancelled';
    throw 'telegram_web_incompatible';
  }
  if (!atWebK()) throw 'telegram_web_incompatible';
  const read = await page.evaluateHandle(createReader);
  return request => read.evaluate((fn, args) => fn(args), request);
}
