// Executed inside Telegram Web K. Keep references local to the page and return
// only the fields needed by MCP. No cookies, storage or session keys are read.
export function createReader() {
  const account = window.rootScope?.myId;
  const refs = new Map();
  const unavailable = 'telegram_reader_unavailable';
  const incompatible = 'telegram_web_incompatible';
  const denied = 'telegram_source_unavailable';
  const missing = 'telegram_attachment_unavailable';

  function checkSession() {
    if (location.origin !== 'https://web.telegram.org' || location.pathname !== '/k/') throw incompatible;
    if (!account || window.rootScope?.myId !== account ||
        document.body.classList.contains('has-auth-pages') ||
        document.querySelector('.passcode-lock-screen:not(.passcode-lock-screen--hidden)')) {
      throw 'telegram_reader_login_required';
    }
    if (typeof window.rootScope.managers?.apiManager?.invokeApi !== 'function') throw incompatible;
  }

  async function invoke(method, params, options = {}) {
    checkSession();
    const result = await window.rootScope.managers.apiManager.invokeApi(method, params, {
      floodMaxTimeout: 0, noErrorBox: true, ...options
    });
    checkSession();
    if (!result || typeof result !== 'object') throw incompatible;
    return result;
  }

  function array(value) {
    if (!Array.isArray(value)) throw incompatible;
    return value;
  }

  // Web K can expose a peer ID as a decimal string or an integer. Never
  // associate records by a numeric ID that JavaScript has already rounded.
  function peerID(value) {
    if (typeof value !== 'string' && typeof value !== 'bigint' && !Number.isSafeInteger(value)) throw incompatible;
    const id = String(value);
    if (!/^[1-9][0-9]{0,15}$/.test(id)) throw incompatible;
    return id;
  }

  function key(peer) {
    if (peer?._ === 'peerChannel') return 'channel:' + peerID(peer.channel_id);
    if (peer?._ === 'peerChat') return 'chat:' + peerID(peer.chat_id);
    if (peer?._ === 'peerUser') return 'user:' + peerID(peer.user_id);
    return '';
  }

  function authorID(m, item) {
    // A broadcast post can omit from_id when sent as the channel itself.
    if (m.from_id == null && item.kind === 'channel') return item.source_id;
    return key(m.from_id) || undefined;
  }

  function username(peer) {
    return peer.username || array(peer.usernames ?? []).find(u => u.pFlags?.active)?.username;
  }

  function messageAuthors(result, item, includePhone) {
    // Keep only public-facing fields for the sender, never the full Telegram peer.
    const authors = new Map([[item.source_id, { author_name: item.title, author_username: item.username }]]);
    for (const chat of array(result.chats ?? [])) {
      if (chat._ !== 'channel' && chat._ !== 'chat') continue;
      const id = chat._ + ':' + peerID(chat.id);
      const fallback = authors.get(id);
      authors.set(id, {
        author_name: chat.title || fallback?.author_name,
        author_username: username(chat) || fallback?.author_username
      });
    }
    for (const user of array(result.users ?? [])) {
      if (user._ !== 'user') continue;
      const name = [user.first_name, user.last_name].map(s => s?.trim()).filter(Boolean).join(' ');
      const author = { author_name: name || undefined, author_username: username(user) };
      if (includePhone && typeof user.phone === 'string' && /^\+?[0-9]+$/.test(user.phone)) {
        author.author_phone = user.phone;
      }
      authors.set('user:' + peerID(user.id), author);
    }
    return authors;
  }

  function inputPeer(peer, result) {
    if (peer._ === 'peerChat') return { _: 'inputPeerChat', chat_id: peer.chat_id };
    if (peer._ === 'peerChannel') {
      const c = array(result.chats).find(c => c._ === 'channel' && peerID(c.id) === peerID(peer.channel_id));
      return { _: 'inputPeerChannel', channel_id: peer.channel_id, access_hash: c?.access_hash ?? '0' };
    }
    // A personal chat can be the pagination anchor, never a history target.
    const u = array(result.users ?? []).find(u => peerID(u.id) === peerID(peer.user_id));
    return { _: 'inputPeerUser', user_id: peer.user_id, access_hash: u?.access_hash ?? '0' };
  }

  function source(d, result) {
    if (d._ !== 'dialog') return;
    const peer = d.peer;
    const channel = peer._ === 'peerChannel';
    if (!channel && peer._ !== 'peerChat') return;
    const id = peerID(channel ? peer.channel_id : peer.chat_id);
    const c = array(result.chats).find(c => c._ === (channel ? 'channel' : 'chat') && peerID(c.id) === id);
    if (!c || !c.pFlags || c.migrated_to || c.banned_rights?.pFlags?.view_messages) return;
    const flags = c.pFlags;
    if (flags.kicked || flags.left || flags.deactivated || flags.noforwards || flags.min || flags.monoforum) return;
    if (channel && c.access_hash == null) return;
    const source_id = key(peer);
    refs.set(source_id, inputPeer(peer, result));
    return { source_id, title: c.title, kind: flags.broadcast ? 'channel' : 'group', username: username(c) };
  }

  async function scan(allowed, query, target) {
    const found = new Map();
    const q = (query || '').trim().toLowerCase();
    for (const folder_id of [0, 1]) {
      let offset = { offset_id: 0, offset_date: 0, offset_peer: { _: 'inputPeerEmpty' } };
      let excludePinned = false;
      const seen = new Set();
      for (;;) {
        const res = await invoke('messages.getDialogs', {
          folder_id, limit: 100, hash: '0', exclude_pinned: excludePinned, ...offset
        });
        if (!Array.isArray(res.dialogs) || !Array.isArray(res.chats)) throw incompatible;
        for (const dialog of res.dialogs) {
          const id = key(dialog.peer);
          if (!(allowed['*'] || allowed[id])) continue;
          const item = source(dialog, res);
          if (!item) continue;
          if (id === target) return item;
          if (item.title.toLowerCase().includes(q) || (item.username && ('@' + item.username).toLowerCase().includes(q))) {
            found.set(id, item);
          }
        }
        if (res._ === 'messages.dialogs' || !res.dialogs.length) break;
        // A page consisting solely of pinned dialogs has no pagination
        // anchor. Restart once from the first unpinned dialog in this folder.
        if (!excludePinned && res.count > res.dialogs.length && res.dialogs.every(d => d.pFlags?.pinned)) {
          excludePinned = true;
          continue;
        }
        // Anchor at the last unpinned dialog in server order, including
        // personal dialogs that were filtered from the result.
        let next;
        for (const d of res.dialogs.slice().reverse()) {
          if (d._ !== 'dialog' || d.pFlags?.pinned || !d.top_message || !key(d.peer)) continue;
          const top = array(res.messages).find(m => m.id === d.top_message && key(m.peer_id) === key(d.peer));
          if (!top?.date) continue;
          const cursor = key(d.peer) + '/' + d.top_message;
          if (seen.has(cursor)) throw unavailable;
          seen.add(cursor);
          next = { offset_date: top.date, offset_id: top.id, offset_peer: inputPeer(d.peer, res) };
          break;
        }
        if (!next) {
          if (res.count > res.dialogs.length) throw unavailable;
          break;
        }
        offset = next;
        excludePinned = true;
      }
    }
    if (target) throw denied;
    return { sources: [...found.values()] };
  }

  async function resolve(id) {
    if (!/^(channel|chat):[1-9][0-9]{0,15}$/.test(id)) throw denied;
    const peer = refs.get(id);
    if (!peer) return scan({ [id]: true }, '', id);
    const res = await invoke('messages.getPeerDialogs', { peers: [{ _: 'inputDialogPeer', peer }] });
    const dialog = array(res.dialogs).find(d => d._ === 'dialog' && key(d.peer) === id);
    const item = dialog && source(dialog, res);
    if (!item) {
      refs.delete(id);
      throw denied;
    }
    return item;
  }

  function media(m) {
    if (!m || m.ttl_seconds) return;
    let file, kind, size, thumb = '', mime, name;
    if (m._ === 'messageMediaPhoto' && m.photo?._ === 'photo') {
      file = m.photo;
      kind = 'photo';
      mime = 'image/jpeg';
      let area = 0;
      for (const s of array(file.sizes)) {
        const n = s._ === 'photoSizeProgressive' ? Math.max(...array(s.sizes)) : s._ === 'photoSize' ? s.size : 0;
        if (n > 0 && s.w * s.h > area) {
          area = s.w * s.h;
          size = n;
          thumb = s.type;
        }
      }
    } else if (m._ === 'messageMediaDocument' && m.document?._ === 'document') {
      file = m.document;
      kind = 'document';
      size = Number(file.size);
      mime = file.mime_type || 'application/octet-stream';
      name = array(file.attributes ?? []).find(a => a._ === 'documentAttributeFilename')?.file_name;
    } else return;
    if (!Number.isSafeInteger(size) || size <= 0) return;
    if (typeof file.id === 'number' && !Number.isSafeInteger(file.id)) throw incompatible;
    return {
      attachment: { attachment_id: kind + ':' + file.id, kind, size_bytes: size, mime_type: mime, name },
      dcId: file.dc_id,
      location: {
        _: kind === 'photo' ? 'inputPhotoFileLocation' : 'inputDocumentFileLocation',
        id: file.id, access_hash: file.access_hash, file_reference: file.file_reference, thumb_size: thumb
      }
    };
  }

  function visible(m, id) {
    return m?._ === 'message' && key(m.peer_id) === id && !!m.pFlags &&
      !m.pFlags.noforwards && !m.pFlags.ephemeral && !m.ttl_period && !m.media?.ttl_seconds;
  }

  async function download(m, req) {
    const f = req.file;
    if (!visible(m, req.source_id) || m.id !== f.message_id) throw missing;
    const ref = media(m.media);
    const offset = f.offset || 0;
    if (!ref || ref.attachment.attachment_id !== f.attachment_id || offset >= ref.attachment.size_bytes) throw missing;
    const { bytes } = await invoke('upload.getFile', {
      location: ref.location, offset, limit: req.chunk_size
    }, { dcId: ref.dcId, fileDownload: true });
    if (!bytes || bytes.length !== Math.min(req.chunk_size, ref.attachment.size_bytes - offset)) throw missing;
    let binary = '';
    for (let i = 0; i < bytes.length; i += 8192) {
      binary += String.fromCharCode(...bytes.slice(i, i + 8192));
    }
    return { attachment: ref.attachment, data: btoa(binary) };
  }

  async function read(req) {
    checkSession();
    if (req.op === 'login') return true;
    if (req.op === 'list') return scan(req.sources, req.query);
    if (req.op !== 'history' && req.op !== 'file') throw incompatible;
    const id = req.source_id;
    const item = await resolve(id);
    const file = req.op === 'file';
    const res = await invoke('messages.getHistory', {
      peer: refs.get(id), offset_id: file ? req.file.message_id + 1 : req.before_id,
      offset_date: file || req.before_id ? 0 : req.end, limit: file ? 1 : req.limit,
      min_id: 0, max_id: 0, add_offset: 0, hash: '0'
    });
    if (!Array.isArray(res.messages)) throw incompatible;
    if (file) return download(res.messages[0], req);
    const authors = messageAuthors(res, item, req.include_author_phone === true);
    const page = { source: item, messages: [] };
    for (const m of res.messages) {
      if (m.id <= 0 || (req.before_id && m.id >= req.before_id)) continue;
      page.next_before_id = m.id;
      if (key(m.peer_id) !== id) continue;
      if (m.date < req.start) {
        delete page.next_before_id;
        break;
      }
      if (!visible(m, id) || m.date >= req.end) continue;
      const author_id = authorID(m, item);
      const msg = {
        message_id: m.id, author_id, ...authors.get(author_id),
        date: new Date(m.date * 1000).toISOString().replace('.000Z', 'Z'),
        text: m.message || '', attachment: media(m.media)?.attachment
      };
      if (m.grouped_id) msg.album_id = String(m.grouped_id);
      if (id.startsWith('channel:')) {
        msg.url = 'https://t.me/' + (item.username || 'c/' + id.slice(8)) + '/' + m.id;
      }
      page.messages.push(msg);
    }
    return page;
  }

  return async req => {
    try {
      return { result: await read(req) };
    } catch (e) {
      if ([unavailable, incompatible, denied, missing, 'telegram_reader_login_required'].includes(e)) return { error: e };
      if (e?.code === 401) return { error: 'telegram_reader_login_required' };
      if (e?.code === 420 || e?.type?.startsWith('FLOOD_WAIT')) return { error: 'telegram_reader_rate_limited' };
      if (['CHANNEL_PRIVATE', 'CHAT_FORBIDDEN', 'PEER_ID_INVALID'].includes(e?.type)) return { error: denied };
      return { error: unavailable };
    }
  };
}
