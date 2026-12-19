import test from 'node:test';
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { chromium } from 'playwright-core';
import { connect, webURL } from './browser.mjs';

// Stand-in for the Web K page. No Telegram requests or local profiles.
async function fixture(t, beforeConnect) {
  const browser = await chromium.launch({ channel: process.env.TELEGRAM_WEB_BROWSER || 'msedge', chromiumSandbox: true });
  t.after(() => browser.close());
  const page = await browser.newPage();
  await page.route('**/*', route => route.request().url() === webURL ?
    route.fulfill({ contentType: 'text/html', body: '<body class="has-auth-pages"><div id="page-chats">Chats</div></body>' }) :
    route.abort());
  await page.addInitScript(() => {
    const peer = { _: 'peerChannel', channel_id: 17 };
    const user = { _: 'peerUser', user_id: 17 };
    const chat = { _: 'peerChat', chat_id: 20 };
    const channel = { _: 'channel', id: 17, pFlags: { broadcast: true }, title: 'Вести', username: 'test17', access_hash: 'secret' };
    const dialog = { _: 'dialog', peer, top_message: 3 };
    const group = { _: 'chat', id: 20, pFlags: {}, title: 'Группа' };
    const doc = { _: 'document', id: '8999911112222333344', file_reference: new Uint8Array([9]), access_hash: 'secret',
      dc_id: 4, size: 1048579, mime_type: 'application/pdf', attributes: [{ _: 'documentAttributeFilename', file_name: 'a.pdf' }] };
    const photo = { _: 'photo', id: 81, sizes: [{ _: 'photoSizeProgressive', type: 'y', w: 99, h: 99, sizes: [1,3] }], dc_id: 4 };
    const message = (id, date, data = {}) => ({ _: 'message', id, date, peer_id: peer, message: 'text', pFlags: {}, ...data });
    const data = [
      message(9, 100), message(8, 95, { pFlags: { noforwards: true } }),
      message(7, 91, { peer_id: user }), message(6, 90, { ttl_period: 60 }),
      message(5, 85, { media: { _: 'messageMediaDocument', document: doc } }),
      message(4, 80, { grouped_id: '66', media: { _: 'messageMediaPhoto', photo } }),
      message(3, 79)
    ];
    window.calls = [];
    window.channel = channel;
    window.messages = data;
    window.groupMessages = [message(1, 89, { peer_id: chat })];
    window.users = [];
    window.rootScope = { myId: 7, managers: { apiManager: {
      async invokeApi(method, params, options) {
        window.calls.push(method);
        if (window.failure) throw window.failure;
        if (method === 'messages.getDialogs') {
          if (params.folder_id === 1) return {
            _: 'messages.dialogs', dialogs: [{ _: 'dialog', peer: chat }], chats: [group]
          };
          if (params.offset_id === 0) return {
            _: 'messages.dialogsSlice', count: 3,
            dialogs: [{ _: 'dialog', peer: user, top_message: 1 }],
            chats: [], users: [{ id: 17, access_hash: 'private' }], messages: [message(1, 150, { peer_id: user })]
          };
          if (params.offset_peer.user_id !== 17 || params.offset_date !== 150) throw Error();
          return { _: 'messages.dialogs', dialogs: [dialog, { _: 'dialog', peer: { _: 'peerChannel', channel_id: 18 } }],
            chats: [channel, { ...channel, id: 18, pFlags: { noforwards: true } }] };
        }
        if (method === 'messages.getPeerDialogs') {
          const ref = params.peers[0].peer;
          if (ref.chat_id === 20) return { dialogs: [{ _: 'dialog', peer: chat }], chats: [group] };
          return { dialogs: [dialog], chats: [channel] };
        }
        if (method === 'messages.getHistory') {
          if (params.peer.chat_id === 20) return { messages: window.groupMessages, users: window.users, chats: [channel] };
          if (params.peer.channel_id !== 17 || params.peer.access_hash !== 'secret') throw Error();
          if (!params.offset_id && params.offset_date !== 100) throw Error();
          return { messages: data.filter(m => !params.offset_id || m.id < params.offset_id).slice(0, params.limit), users: window.users };
        }
        if (method === 'upload.getFile' && options.dcId === 4 && options.fileDownload) {
          if (params.location.thumb_size === 'y' || params.offset === 1048576) return { bytes: new Uint8Array([1, 2, 3]) };
          if (params.location.file_reference[0] === 9) return { bytes: new Uint8Array(1048576) };
        }
        throw Error('unexpected request');
      }
    } } };
    window.addEventListener('DOMContentLoaded', () => document.body.classList.remove('has-auth-pages'));
  });
  if (beforeConnect) await page.addInitScript(beforeConnect);
  return { page, run: await connect(page, true) };
}

const history = { op: 'history', source_id: 'channel:17', start: 80, end: 100, limit: 6, before_id: 0 };
const file = (id, attachment_id, offset = 0) => ({
  op: 'file', source_id: 'channel:17', chunk_size: 1048576, file: { message_id: id, attachment_id, offset }
});

test('Web K sign-in, sources, archive, time range and both forms of attachment', async t => {
  const { page, run } = await fixture(t);
  assert.equal((await run({ op: 'login' })).result, true);
  const all = await run({ op: 'list', sources: { '*': true } });
  assert.deepEqual(all.result.sources.map(s => s.source_id), ['channel:17', 'chat:20']);
  const list = await run({ op: 'list', sources: { 'channel:17': true }, query: 'вес' });
  assert.equal(list.result.sources.length, 1);
  assert.ok(!JSON.stringify(list).includes('secret'));
  const { result } = await run(history);
  assert.deepEqual(result.messages.map(m => m.message_id), [5, 4]);
  assert.equal(result.next_before_id, 4);
  assert.equal(result.messages[1].url, 'https://t.me/test17/4');
  assert.equal(result.messages[1].album_id, '66');
  assert.equal(result.messages[0].attachment.name, 'a.pdf');
  const next = await run({ ...history, before_id: result.next_before_id });
  assert.equal(next.result.next_before_id, undefined);
  assert.equal(next.result.messages.length, 0);
  assert.equal((await run({ ...history, source_id: 'chat:20' })).result.messages[0].url, undefined);
  const doc = result.messages[0].attachment.attachment_id;
  assert.equal(doc, 'document:8999911112222333344');
  assert.equal(Buffer.from((await run(file(5, doc))).result.data, 'base64').length, 1048576);
  assert.equal((await run(file(5, doc, 1048576))).result.data, 'AQID');
  assert.equal((await run(file(4, 'photo:81'))).result.data, 'AQID');
  assert.equal((await run(file(4, 'photo:82'))).error, 'telegram_attachment_unavailable');
  assert.equal((await run(file(7, doc))).error, 'telegram_attachment_unavailable');
  await page.evaluate(() => { window.channel.pFlags.left = true; });
  assert.equal((await run(file(5, doc))).error, 'telegram_source_unavailable');
  assert.equal((await page.evaluate(() => window.calls)).filter(s => s === 'upload.getFile').length, 3);
});

test('History identifies visible senders and only includes their available phone numbers on request', async t => {
  const { page, run } = await fixture(t);
  await page.evaluate(() => {
    const user = user_id => ({ _: 'peerUser', user_id });
    const base = window.groupMessages[0];
    window.groupMessages = [
      { ...base, id: 6, from_id: user(17), fwd_from: { from_id: user(99) } },
      { ...base, id: 5, from_id: user(18) },
      { ...base, id: 4, from_id: { _: 'peerChannel', channel_id: 17 } },
      { ...base, id: 3, from_id: base.peer_id },
      { ...base, id: 2, from_id: user(19) },
      { ...base, fwd_from: { from_id: user(99) } }
    ];
    window.users = [
      { _: 'user', id: '17', first_name: 'Анна', last_name: 'Тестова', username: 'anna_test', phone: '12025550123', access_hash: 'secret' },
      { _: 'user', id: 18, first_name: 'Иван', phone: '' },
      { _: 'user', id: 19, usernames: [
        { username: 'old_name', pFlags: {} }, { username: 'active_name', pFlags: { active: true } }
      ] },
      { _: 'user', id: 99, first_name: 'Original', username: 'original', phone: '12025550199' }
    ];
    window.messages.find(m => m.id === 4).from_id = user(17);
  });
  const req = { ...history, source_id: 'chat:20' };
  const group = (await run(req)).result.messages;
  assert.deepEqual(group.map(m => m.author_id), ['user:17', 'user:18', 'channel:17', 'chat:20', 'user:19', undefined]);
  assert.deepEqual(group.map(m => m.author_name), ['Анна Тестова', 'Иван', 'Вести', 'Группа', undefined, undefined]);
  assert.deepEqual(group.map(m => m.author_username), ['anna_test', undefined, 'test17', undefined, 'active_name', undefined]);
  assert.ok(group.every(m => !('author_phone' in m)));
  const withPhones = (await run({ ...req, include_author_phone: true })).result.messages;
  assert.deepEqual(withPhones, [{ ...group[0], author_phone: '12025550123' }, ...group.slice(1)]);
  assert.ok(!JSON.stringify(withPhones).includes('secret'));
  const posts = (await run({ ...history, include_author_phone: true })).result.messages;
  assert.equal(posts[0].author_id, 'channel:17');
  assert.equal(posts[0].author_name, 'Вести');
  assert.equal(posts[0].author_username, 'test17');
  assert.ok(!('author_phone' in posts[0]));
  assert.equal(posts[1].author_id, 'user:17');
  assert.equal(posts[1].author_phone, '12025550123');
});

test('Direct history lookup and attachment revalidation after edits or access changes', async t => {
  const { page, run } = await fixture(t);
  const first = await run(history);
  assert.equal(first.result.source.source_id, history.source_id);
  const doc = first.result.messages[0].attachment.attachment_id;
  await page.evaluate(() => {
    window.messages.find(m => m.id === 5).media.document.id = '8999911112222333345';
    window.messages.find(m => m.id === 4).media.ttl_seconds = 10;
  });
  assert.equal((await run(file(5, doc, 1048576))).error, 'telegram_attachment_unavailable');
  assert.equal((await run(file(4, 'photo:81'))).error, 'telegram_attachment_unavailable');
  const empty = await run({ ...history, limit: 4 });
  assert.deepEqual(empty.result.messages, []);
  assert.equal(empty.result.next_before_id, 6);
  await page.evaluate(() => { window.channel.pFlags.noforwards = true; });
  assert.equal((await run(history)).error, 'telegram_source_unavailable');
  assert.equal((await run(file(5, doc))).error, 'telegram_source_unavailable');
  assert.ok(!(await page.evaluate(() => window.calls)).includes('upload.getFile'));
});

test('Web K refuses personal chats, changed accounts, locked pages and unsafe errors', async t => {
  const { page, run } = await fixture(t);
  assert.equal((await run({ ...history, source_id: 'user:17' })).error, 'telegram_source_unavailable');
  assert.equal((await run({ op: 'messages.sendMessage' })).error, 'telegram_web_incompatible');
  assert.deepEqual(await page.evaluate(() => window.calls), []);
  await page.evaluate(() => { window.failure = { code: 420, type: 'secret' }; });
  assert.deepEqual(await run(history), { error: 'telegram_reader_rate_limited' });
  await page.evaluate(() => { window.failure = { message: 'private' }; });
  assert.deepEqual(await run(history), { error: 'telegram_reader_unavailable' });
  await page.evaluate(() => { document.body.innerHTML = '<div class="passcode-lock-screen"></div>'; });
  assert.equal((await run(history)).error, 'telegram_reader_login_required');
  await page.evaluate(() => { document.body.innerHTML = ''; window.rootScope.myId++; });
  assert.equal((await run(history)).error, 'telegram_reader_login_required');
});

test('Source lookup uses an active alternate username and matches exact integer IDs across representations', async t => {
  const { page, run } = await fixture(t);
  const list = query => run({ op: 'list', sources: { '*': true }, query });
  await page.evaluate(() => {
    window.channel.id = '17';
    delete window.channel.username;
    window.channel.usernames = [
      { username: 'old', pFlags: {} }, { username: 'alias17', pFlags: { active: true } }
    ];
  });
  const found = (await list('@ALIAS17')).result.sources;
  assert.equal(found.length, 1);
  assert.equal(found[0].username, 'alias17');
  assert.deepEqual((await list('@')).result.sources, found);
  assert.deepEqual((await list('old')).result.sources, []);
  assert.equal((await run(history)).result.messages[0].url, 'https://t.me/alias17/5');
  await page.evaluate(() => { window.channel.id = Number.MAX_SAFE_INTEGER + 1; });
  assert.deepEqual(await run(history), { error: 'telegram_web_incompatible' });
});

test('Pinned-only archive page resumes once without pins and kicked groups are excluded on revalidation', async t => {
  const { page, run } = await fixture(t);
  await page.evaluate(() => {
    const api = window.rootScope.managers.apiManager;
    const invoke = api.invokeApi;
    window.archiveRequests = [];
    api.invokeApi = async (method, params) => {
      if (method === 'messages.getDialogs' && params.folder_id === 1) {
        window.archiveRequests.push([params.offset_id, params.exclude_pinned]);
        if (window.archiveRequests.length > 2) throw Error();
        if (!params.exclude_pinned || window.repeatPinned) {
          return {
            _: 'messages.dialogsSlice', count: 2,
            dialogs: [{ _: 'dialog', peer: { _: 'peerChat', chat_id: 21 }, pFlags: { pinned: true } }],
            chats: [{ _: 'chat', id: 21, pFlags: {}, title: 'Pinned' }]
          };
        }
      }
      const data = await invoke(method, params);
      if (window.kicked) {
        for (const chat of data.chats ?? []) if (chat._ === 'chat') chat.pFlags.kicked = true;
      }
      return data;
    };
  });
  const list = { op: 'list', sources: { '*': true } };
  assert.deepEqual((await run(list)).result.sources.map(s => s.source_id), ['channel:17', 'chat:21', 'chat:20']);
  assert.deepEqual(await page.evaluate(() => window.archiveRequests), [[0, false], [0, true]]);
  await page.evaluate(() => { window.kicked = true; });
  assert.equal((await run({ ...history, source_id: 'chat:20' })).error, 'telegram_source_unavailable');
  await page.evaluate(() => { window.archiveRequests = []; window.repeatPinned = true; });
  assert.deepEqual(await run(list), { error: 'telegram_reader_unavailable' });
  assert.equal(await page.evaluate(() => window.archiveRequests.length), 2);
});

test('Malformed Web K lists fail without exposing raw errors', async t => {
  const { page, run } = await fixture(t);
  await page.evaluate(() => { window.users = {}; });
  assert.deepEqual(await run(history), { error: 'telegram_web_incompatible' });
  await page.evaluate(() => {
    window.rootScope.managers.apiManager.invokeApi = async () => ({ dialogs: 'unexpected', chats: [] });
  });
  assert.deepEqual(await run(history), { error: 'telegram_web_incompatible' });
});

test('Connection waits for the delayed Web K API after chats are visible', async t => {
  const { run } = await fixture(t, () => {
    window.addEventListener('DOMContentLoaded', () => {
      const root = window.rootScope;
      delete window.rootScope;
      setTimeout(() => { window.rootScope = root; }, 250);
    });
  });
  assert.equal((await run({ op: 'login' })).result, true);
});

test('Navigation to Web A is diagnosed as incompatible', async t => {
  await assert.rejects(fixture(t, () => {
    window.addEventListener('DOMContentLoaded', () => {
      document.body.innerHTML = '';
      window.history.replaceState(null, '', '/a/');
    });
  }), e => e === 'telegram_web_incompatible');
});

test('Worker closes a browser that finishes launching after EOF without navigating', { timeout: 10000 }, async t => {
  const worker = spawn(process.execPath, ['--input-type=module', '-e', `
    import { chromium } from 'playwright-core';
    import { once } from 'node:events';
    chromium.launchPersistentContext = async () => {
      process.stdout.write('launching');
      await once(process.stdin, 'end');
      return {
        pages() { process.stdout.write('navigated'); throw Error(); },
        async close() { process.stdout.write('closed'); }
      };
    };
    process.argv.push('worker.mjs', 'chrome', 'mock-profile');
    await import('./worker.mjs');
  `], { cwd: new URL('.', import.meta.url) });
  t.after(() => worker.kill());
  const completed = once(worker, 'close');
  let output = '';
  worker.stdout.on('data', chunk => {
    output += chunk;
    if (output === 'launching') worker.stdin.end();
  });
  worker.stdin.write('{"op":"list"}\n');
  assert.equal((await completed)[0], 0);
  assert.equal(output, 'launchingclosed');
});
