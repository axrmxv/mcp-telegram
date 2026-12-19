// Run the Web K adapter with synthetic RPC data in Node, without a browser.
import { createReader } from '../reader.mjs';

const peer = { _: 'peerChannel', channel_id: 17 };
const channel = { _: 'channel', id: 17, pFlags: { broadcast: true }, title: 'sample', access_hash: 'mock' };
const dialogs = { _: 'messages.dialogs', dialogs: [{ _: 'dialog', peer }], chats: [channel] };
const messages = Array.from({ length: 30 }, (_, i) => ({
  _: 'message', id: 30 - i, date: 130 - i, message: 'test', peer_id: peer, pFlags: {}
}));
const bytes = new Uint8Array(1 << 20);
const media = { _: 'messageMediaDocument', document: {
  _: 'document', id: '33', size: bytes.length, dc_id: 4, attributes: []
} };
let rpc = 0;
async function invokeApi(method, params) {
  rpc++;
  switch (method) {
    case 'messages.getDialogs':
    case 'messages.getPeerDialogs': return dialogs;
    case 'messages.getHistory': return params.limit === 1 ? { messages: [{ ...messages[0], media }] } : { messages };
    case 'channels.getMessages': return { messages: [{ ...messages[0], media }] };
    case 'upload.getFile': return { bytes };
    default: throw Error('unexpected RPC');
  }
}
globalThis.window = { rootScope: { myId: 7, managers: { apiManager: { invokeApi } } } };
globalThis.location = { origin: 'https://web.telegram.org', pathname: '/k/' };
globalThis.document = { body: { classList: { contains: () => false } }, querySelector: () => false };

const run = createReader();
const source_id = 'channel:17';
if (process.argv[2] === 'cold') {
  const result = await run({ op: 'history', source_id, start: 0, end: 200, limit: 30, before_id: 0 });
  process.exit(result.result?.messages.length === 30 ? 0 : 1);
}
await run({ op: 'list', sources: { [source_id]: true } });
for (const req of [
  { op: 'history', source_id, start: 0, end: 200, limit: 30, before_id: 0 },
  { op: 'file', source_id, chunk_size: bytes.length, file: { message_id: 30, attachment_id: 'document:33' } }
]) {
  const times = [];
  rpc = 0;
  for (let i = 0; i < 100; i++) {
    const start = performance.now();
    const res = await run(req);
    if (res.error || (req.op === 'history' ? res.result.messages.length !== 30 : res.result.data.length !== 1398104)) {
      throw Error('unexpected result');
    }
    times.push(performance.now() - start);
  }
  times.sort((a, b) => a - b);
  console.log(req.op, { rpc, p50_ms: times[49], p95_ms: times[94], heap: process.memoryUsage().heapUsed });
}
