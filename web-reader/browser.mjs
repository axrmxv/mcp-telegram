import { createReader } from './reader.mjs';

export const webURL = 'https://web.telegram.org/k/';

export async function connect(page, login) {
  await page.goto(webURL, { waitUntil: 'domcontentloaded', timeout: 45000 });
  try {
    await page.waitForFunction(() => {
      const chats = document.getElementById('page-chats');
      return chats && chats.getClientRects().length && !document.body.classList.contains('has-auth-pages') &&
        !document.querySelector('.passcode-lock-screen:not(.passcode-lock-screen--hidden)');
    }, undefined, { timeout: login ? 240000 : 20000 });
  } catch {
    if (login) throw 'telegram_web_login_cancelled';
    throw 'telegram_reader_login_required';
  }
  if (!await page.evaluate(() => !!window.rootScope?.myId && !!window.rootScope.managers)) {
    throw 'telegram_web_incompatible';
  }
  const read = await page.evaluateHandle(createReader);
  return request => read.evaluate((fn, args) => fn(args), request);
}
