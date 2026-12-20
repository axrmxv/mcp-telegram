// Executed inside Telegram Web K. Keep references local to the page and return
// only the fields needed by MCP. No cookies, storage or session keys are read.
export function createReader() {
  const account = window.rootScope?.myId;
  const refs = new Map();
  const unavailable = 'telegram_reader_unavailable';
  const incompatible = 'telegram_web_incompatible';
  const denied = 'telegram_source_unavailable';
  const missing = 'telegram_attachment_unavailable';

  const safe = s => s?.replace(/[\u0000-\u001f\u007f-\u009f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, '');
  const iso = seconds => new Date(seconds * 1000).toISOString().replace('.000Z', 'Z');

  function allowed(id, req) {
    if (id === 'user:777000') return false;
    if (id.startsWith('user:')) return req.policy?.dm && req.sources?.[id] === true;
    return /^(channel|chat):[1-9][0-9]{0,15}$/.test(id) &&
      (!req.sources || req.sources['*'] || req.sources[id]);
  }

  function userVisible(u, req) {
    return u?._ === 'user' && peerID(u.id) !== '777000' && !u.pFlags?.deleted &&
      !u.pFlags?.min && (!u.pFlags?.bot || req.policy?.bots);
  }

  function profile(u) {
    return {
      name: safe([u.first_name, u.last_name].filter(Boolean).join(' ').trim()),
      username: username(u), usernames: (u.usernames ?? []).filter(a => a.pFlags?.active).map(a => a.username),
      bot: !!u.pFlags?.bot, verified: !!u.pFlags?.verified
    };
  }

  function folders(filters, item, dialog, res) {
    const matches = p => (p.channel_id ? 'channel:' + p.channel_id :
      p.chat_id ? 'chat:' + p.chat_id : 'user:' + p.user_id) === item.source_id;
    const contact = res.users?.some(u => u.pFlags?.contact && 'user:' + u.id === item.source_id);
    const category = { bot: 'bots', group: 'groups', channel: 'broadcasts', user: contact ? 'contacts' : 'non_contacts' }[item.kind];
    return filters.filter(f => {
      if (!f.id || f.exclude_peers?.some(matches)) return false;
      if (f.include_peers?.some(matches) || f.pinned_peers?.some(matches)) return true;
      const flags = f.pFlags ?? {};
      return flags[category] && !(flags.exclude_archived && item.archived) &&
        !(flags.exclude_read && !item.unread_count && !dialog.pFlags?.unread_mark) &&
        !(flags.exclude_muted && dialog.notify_settings?.mute_until > Date.now() / 1000);
    }).map(f => ({ id: f.id, title: safe(f.title?.text ?? f.title) }));
  }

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
        author_name: safe(chat.title) || fallback?.author_name,
        author_username: username(chat) || fallback?.author_username
      });
    }
    for (const user of array(result.users ?? [])) {
      if (user._ !== 'user') continue;
      const name = [user.first_name, user.last_name].map(s => s?.trim()).filter(Boolean).join(' ');
      const author = { author_name: safe(name) || undefined, author_username: username(user) };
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
    // Personal chats are also valid pagination anchors.
    const u = array(result.users ?? []).find(u => peerID(u.id) === peerID(peer.user_id));
    return { _: 'inputPeerUser', user_id: peer.user_id, access_hash: u?.access_hash ?? '0' };
  }

  function source(d, result, req) {
    if (d._ !== 'dialog') return;
    const peer = d.peer;
    const source_id = key(peer);
    if (!allowed(source_id, req)) return;
    const common = { source_id, archived: d.folder_id === 1, pinned: !!d.pFlags?.pinned, unread_count: d.unread_count };
    if (peer._ === 'peerUser') {
      const u = array(result.users).find(u => u._ === 'user' && peerID(u.id) === peerID(peer.user_id));
      if (!userVisible(u, req) || u.access_hash == null) return;
      refs.set(source_id, inputPeer(peer, result));
      return { ...common, title: profile(u).name || username(u) || source_id, kind: u.pFlags?.bot ? 'bot' : 'user', username: username(u) };
    }
    const channel = peer._ === 'peerChannel';
    if (!channel && peer._ !== 'peerChat') return;
    const id = peerID(channel ? peer.channel_id : peer.chat_id);
    const c = array(result.chats).find(c => c._ === (channel ? 'channel' : 'chat') && peerID(c.id) === id);
    if (!c || !c.pFlags || c.migrated_to || c.banned_rights?.pFlags?.view_messages) return;
    const flags = c.pFlags;
    if (flags.kicked || flags.left || flags.deactivated || flags.noforwards || flags.min || flags.monoforum) return;
    if (channel && c.access_hash == null) return;
    refs.set(source_id, inputPeer(peer, result));
    return { ...common, forum: !!flags.forum, title: safe(c.title), kind: flags.broadcast ? 'channel' : 'group', username: username(c) };
  }

  async function scan(req, target) {
    const found = new Map();
    const filters = !target && req.include_folders ? array((await invoke('messages.getDialogFilters', {})).filters) : [];
    const q = (req.query || '').trim().toLowerCase();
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
          if (target && id !== target) continue;
          const item = source(dialog, res, req);
          if (!item) continue;
          item.archived = folder_id === 1;
          if (filters.length) item.folders = folders(filters, item, dialog, res);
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

  async function resolve(id, req) {
    if (!allowed(id, req)) throw denied;
    const peer = refs.get(id);
    if (!peer) return scan(req, id);
    const res = await invoke('messages.getPeerDialogs', { peers: [{ _: 'inputDialogPeer', peer }] });
    const dialog = array(res.dialogs).find(d => d._ === 'dialog' && key(d.peer) === id);
    const item = dialog && source(dialog, res, req);
    if (!item) {
      refs.delete(id);
      throw denied;
    }
    return item;
  }

  function media(m) {
    if (!m || m.ttl_seconds) return;
    let subtype, width, height, duration;
    let file, kind, size, thumb = '', mime, name;
    if (m._ === 'messageMediaPhoto' && m.photo?._ === 'photo') {
      file = m.photo;
      kind = subtype = 'photo';
      mime = 'image/jpeg';
      let area = 0;
      for (const s of array(file.sizes)) {
        const n = s._ === 'photoSizeProgressive' ? Math.max(...array(s.sizes)) : s._ === 'photoSize' ? s.size : 0;
        if (n > 0 && s.w * s.h > area) {
          area = s.w * s.h;
          size = n;
          thumb = s.type;
          width = s.w;
          height = s.h;
        }
      }
    } else if (m._ === 'messageMediaDocument' && m.document?._ === 'document') {
      file = m.document;
      kind = subtype = 'document';
      for (const a of file.attributes ?? []) {
        if (a._ === 'documentAttributeAudio') subtype = a.pFlags?.voice ? 'voice' : 'audio';
        if (a._ === 'documentAttributeVideo') subtype = a.pFlags?.round_message ? 'video_note' : 'video';
        width ??= a.w;
        height ??= a.h;
        duration ??= a.duration;
      }
      if (file.attributes?.some(a => a._ === 'documentAttributeAnimated')) subtype = 'animation';
      if (file.attributes?.some(a => a._ === 'documentAttributeSticker')) subtype = 'sticker';
      size = Number(file.size);
      mime = file.mime_type || 'application/octet-stream';
      name = array(file.attributes ?? []).find(a => a._ === 'documentAttributeFilename')?.file_name;
    } else return;
    if (!Number.isSafeInteger(size) || size <= 0) return;
    if (typeof file.id === 'number' && !Number.isSafeInteger(file.id)) throw incompatible;
    return {
      attachment: { attachment_id: kind + ':' + file.id, kind, subtype, width, height, duration, size_bytes: size, mime_type: mime, name: safe(name) },
      dcId: file.dc_id,
      location: {
        _: kind === 'photo' ? 'inputPhotoFileLocation' : 'inputDocumentFileLocation',
        id: file.id, access_hash: file.access_hash, file_reference: file.file_reference, thumb_size: thumb
      }
    };
  }

  function visible(m, id, req, res) {
    if (!m || key(m.from_id) === 'user:777000' || key(m.fwd_from?.from_id) === 'user:777000' ||
        key(m.reply_to?.reply_to_peer_id) === 'user:777000' || String(m.via_bot_id) === '777000') return false;
    if (!req.policy?.bots && (m.via_bot_id || (m.from_id?._ === 'peerUser' &&
        res.users?.some(u => u.pFlags?.bot && peerID(u.id) === peerID(m.from_id.user_id))))) return false;
    return (m._ === 'message' || req.policy?.service && m._ === 'messageService') && key(m.peer_id) === id && !!m.pFlags &&
      !m.pFlags.noforwards && !m.pFlags.ephemeral && !m.ttl_period && !m.media?.ttl_seconds;
  }

  async function download(m, req, res) {
    const f = req.file;
    if (!visible(m, req.source_id, req, res) || m.id !== f.message_id) throw missing;
    const ref = media(m.media);
    const offset = f.offset || 0;
    if (!ref || ref.attachment.attachment_id !== f.attachment_id || offset >= ref.attachment.size_bytes) throw missing;
    if (req.policy?.max_file_bytes && ref.attachment.size_bytes > req.policy.max_file_bytes) throw 'telegram_file_too_large';
    const { bytes } = await invoke('upload.getFile', {
      location: ref.location, offset, limit: req.chunk_size
    }, { dcId: ref.dcId, fileDownload: true });
    if (!bytes || bytes.length !== Math.min(req.chunk_size, ref.attachment.size_bytes - offset)) throw missing;
    const data = typeof bytes.toBase64 === 'function' ? bytes.toBase64() : encode(bytes);
    return { attachment: ref.attachment, data, account_id: String(account) };
  }

  function encode(bytes) {
    let binary = '';
    const b = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
    for (let i = 0; i < b.length; i += 8192) {
      binary += String.fromCharCode.apply(null, b.subarray(i, i + 8192));
    }
    return btoa(binary);
  }

  function describe(media, includePhone) {
    if (!media || media.ttl_seconds) return;
    switch (media._) {
      case 'messageMediaContact':
        if (String(media.user_id) === '777000') return;
        return { subtype: 'contact', title: safe([media.first_name, media.last_name].filter(Boolean).join(' ')),
          phone: includePhone ? media.phone_number : undefined };
      case 'messageMediaGeo':
      case 'messageMediaGeoLive':
      case 'messageMediaVenue':
        return { subtype: media._ === 'messageMediaVenue' ? 'venue' : 'location',
          title: safe(media.title), description: media.address, latitude: media.geo?.lat, longitude: media.geo?.long };
      case 'messageMediaWebPage':
        return { subtype: 'web_preview', url: media.webpage?.url, title: safe(media.webpage?.title),
          description: media.webpage?.description };
      case 'messageMediaGame':
        return { subtype: 'game', title: safe(media.game?.title), description: media.game?.description };
      case 'messageMediaPoll': {
        const poll = media.poll;
        const options = array(poll.answers).map(a => ({
          text: a.text.text ?? a.text,
          voters: media.results?.results?.find(r => String(r.option) === String(a.option))?.voters
        }));
        return { subtype: 'poll', title: poll.question.text ?? poll.question, options, total_voters: media.results?.total_voters };
      }
    }
  }

  function details(msg, m, req) {
    msg.media = describe(m.media, req.include_author_phone);
    msg.service = m.action?._;
    msg.pinned = m.pFlags.pinned;
    msg.post_author = safe(m.post_author);
    if (m.via_bot_id && req.policy?.bots) msg.via_bot_id = 'user:' + peerID(m.via_bot_id);
    if (m.edit_date) msg.edited_at = iso(m.edit_date);
    if (m.fwd_from) {
      msg.forwarded = true;
      if (m.fwd_from.date) msg.forward_date = iso(m.fwd_from.date);
    }
    const reply = m.reply_to;
    if (reply && (!reply.reply_to_peer_id || key(reply.reply_to_peer_id) === key(m.peer_id))) {
      msg.reply_to = reply.reply_to_msg_id;
      if (reply.pFlags?.forum_topic) msg.topic_id = reply.reply_to_top_id || reply.reply_to_msg_id;
    }
    msg.views = m.views;
    msg.forwards = m.forwards;
    msg.comments = m.replies?.replies;
    msg.reactions = m.reactions?.results?.map(r => ({
      emoji: r.reaction.emoticon ?? (r.reaction.document_id ? 'custom:' + r.reaction.document_id : 'paid'), count: r.count
    }));
    msg.entities = m.entities?.map(e => ({
      type: e._ === 'messageEntityTextUrl' ? 'text_url' : e._.replace(/^messageEntity/, '').toLowerCase(),
      offset: e.offset, length: e.length, url: e._ === 'messageEntityTextUrl' ? e.url : undefined
    }));
  }

  function channelRef(peer) {
    return { _: 'inputChannel', channel_id: peer.channel_id, access_hash: peer.access_hash };
  }

  async function byID(id, ids) {
    const peer = refs.get(id);
    const params = { id: ids.map(id => ({ _: 'inputMessageID', id })) };
    if (peer._ === 'inputPeerChannel') return invoke('channels.getMessages', { ...params, channel: channelRef(peer) });
    return invoke('messages.getMessages', params);
  }

  async function getThreadRoot(item, req) {
    const id = item.source_id;
    const original = await byID(id, [req.thread_id]);
    const root = array(original.messages).find(m => m.id === req.thread_id && visible(m, id, req, original));
    if (!root) throw denied;
    if (item.kind !== 'channel') return { item, msg_id: root.id };
    if (!root.replies?.channel_id) throw denied;
    const linked = 'channel:' + peerID(root.replies.channel_id);
    const discussion = await resolve(linked, req);
    const res = await invoke('messages.getDiscussionMessage', { peer: refs.get(id), msg_id: req.thread_id });
    const copy = array(res.messages).find(m => visible(m, linked, req, res) &&
      key(m.fwd_from?.from_id) === id && m.fwd_from?.channel_post === root.id);
    if (!copy) throw denied;
    return { item: discussion, msg_id: copy.id };
  }

  async function topics(item, req) {
    if (!item.forum) throw denied;
    const { query, offset_date, offset_id, offset_topic, limit } = req.topics;
    const result = await invoke('messages.getForumTopics', {
      peer: refs.get(item.source_id), q: query || undefined, offset_date: offset_date || 0,
      offset_id: offset_id || 0, offset_topic: offset_topic || 0, limit
    });
    const raw = array(result.topics);
    const topics = raw.filter(t => t._ === 'forumTopic' && !t.pFlags?.hidden).map(t => ({
      topic_id: t.id, title: safe(t.title), closed: t.pFlags?.closed, pinned: t.pFlags?.pinned
    }));
    const last = raw.at(-1);
    const date = result.pFlags?.order_by_create_date ? last?.date :
      result.messages?.find(m => m.id === last?.top_message)?.date;
    const next = last && raw.length >= limit && last.id !== offset_topic ?
      { offset_date: date ?? last.date, offset_id: last.top_message, offset_topic: last.id } : undefined;
    return { topics, next };
  }

  async function chat(item, req) {
    const { members, offset = 0, limit } = req.chat;
    const result = { source: item };
    if (!members) return result;
    if (!req.policy?.members) throw denied;
    const peer = refs.get(item.source_id);
    let list, users;
    if (peer._ === 'inputPeerChannel') {
      const res = await invoke('channels.getParticipants', { channel: channelRef(peer), offset, limit, hash: '0',
        filter: { _: members === 'admins' ? 'channelParticipantsAdmins' : 'channelParticipantsRecent' } });
      list = array(res.participants);
      users = array(res.users);
    } else if (peer._ === 'inputPeerChat') {
      const res = await invoke('messages.getFullChat', { chat_id: peer.chat_id });
      if (!res.full_chat?.participants?.participants) throw denied;
      list = array(res.full_chat.participants.participants)
        .filter(p => members !== 'admins' || ['chatParticipantCreator', 'chatParticipantAdmin'].includes(p._))
        .slice(offset, offset + limit);
      users = array(res.users);
    } else throw denied;
    result.members = [];
    for (const p of list) {
      const u = users.find(u => String(u.id) === String(p.user_id));
      if (userVisible(u, req)) result.members.push({ id: 'user:' + peerID(u.id), profile: profile(u) });
    }
    if (list.length === limit) result.next_offset = offset + limit;
    return result;
  }

  async function user(id, req) {
    const extended = req.user.include_about || req.user.include_common_chats;
    if (extended && !req.policy?.members) throw denied;
    const res = await byID(id, [req.user.message_id]);
    const m = array(res.messages).find(m => m.id === req.user.message_id && visible(m, id, req, res));
    if (m?.from_id?._ !== 'peerUser') throw denied;
    const u = array(res.users).find(u => peerID(u.id) === peerID(m.from_id.user_id));
    if (!userVisible(u, req)) throw denied;
    const member = { id: key(m.from_id), profile: profile(u) };
    if (extended && u.access_hash != null) {
      const input = { _: 'inputUser', user_id: u.id, access_hash: u.access_hash };
      if (req.user.include_about) {
        const info = await invoke('users.getFullUser', { id: input });
        if (String(info.full_user?.id) !== String(u.id)) throw denied;
        member.profile.about = info.full_user.about;
      }
      if (req.user.include_common_chats) {
        const common = await invoke('messages.getCommonChats', { user_id: input, max_id: '0', limit: 100 });
        const ids = new Set(array(common.chats).filter(c => c._ === 'channel' || c._ === 'chat')
          .map(c => c._ + ':' + peerID(c.id)));
        const listed = await scan(req);
        member.common_chats = listed.sources.filter(s => ids.has(s.source_id));
      }
    }
    return member;
  }

  async function history(item, req) {
    let root;
    if (req.thread_id) ({ item, msg_id: root } = await getThreadRoot(item, req));
    if (req.topic_id) {
      if (!item.forum) throw denied;
      root = req.topic_id;
    }
    const id = item.source_id;
    const peer = refs.get(id);
    const params = { peer, offset_id: req.before_id || 0, offset_date: req.before_id ? 0 : req.end,
      limit: req.limit, min_id: 0, max_id: 0, add_offset: 0, hash: '0' };
    const page = { source: item, messages: [], account_id: String(account) };
    const incremental = req.after_id != null;
    const fetch = p => root ? invoke('messages.getReplies', { ...p, msg_id: root }) : invoke('messages.getHistory', p);
    let res;
    if (req.message_ids) {
      res = await byID(id, req.message_ids);
    } else if (req.query) {
      delete params.offset_date;
      res = await invoke('messages.search', { ...params, q: req.query, filter: { _: 'inputMessagesFilterEmpty' },
        min_date: Math.max(0, req.start - 1), max_date: req.end, top_msg_id: root });
    } else {
      if (incremental) {
        params.offset_date = 0;
        page.upper_id = req.upper_id;
        if (!page.upper_id) {
          const latest = await fetch({ ...params, limit: 1 });
          page.upper_id = Math.max(req.after_id, array(latest.messages)[0]?.id || 0);
        }
        page.last_id = req.after_id;
        if (req.after_id >= page.upper_id) return page;
        // A negative add_offset requests the nearest newer IDs. The upper
        // bound is also enforced locally in case a driver ignores max_id.
        params.offset_id = req.after_id + 1;
        params.add_offset = -req.limit;
        params.min_id = req.after_id;
        params.max_id = Math.min(2147483647, page.upper_id + 1);
      }
      res = await fetch(params);
    }
    const raw = array(res.messages);
    const authors = messageAuthors(res, item, req.include_author_phone === true);
    const messages = incremental ? raw.filter(m => m.id > req.after_id && m.id <= page.upper_id).sort((a,b) => a.id - b.id) :
      req.message_ids ? raw.filter(m => req.message_ids.includes(m.id)).sort((a,b) => b.id - a.id) : raw;
    if (incremental && !messages.length) page.last_id = page.upper_id;
    for (const m of messages) {
      if (m.id <= 0 || (req.before_id && m.id >= req.before_id)) continue;
      if (incremental) page.last_id = m.id;
      else if (!req.message_ids) page.next_before_id = m.id;
      if (key(m.peer_id) !== id) continue;
      if (!incremental && !req.message_ids && m.date < req.start) {
        delete page.next_before_id;
        break;
      }
      if (!visible(m, id, req, res) || (!incremental && !req.message_ids && m.date >= req.end)) continue;
      const author_id = authorID(m, item);
      const msg = {
        message_id: m.id, author_id, ...authors.get(author_id), date: iso(m.date),
        text: m.message || '', attachment: media(m.media)?.attachment
      };
      if (m.grouped_id) msg.album_id = String(m.grouped_id);
      if (id.startsWith('channel:')) msg.url = 'https://t.me/' + (item.username || 'c/' + id.slice(8)) + '/' + m.id;
      if (req.detail === 'full') details(msg, m, req);
      else if (m.action) msg.service = m.action._;
      page.messages.push(msg);
    }
    // Never return quoted content based solely on a reply header.
    const quoted = page.messages.filter(m => m.reply_to && raw.some(r => r.id === m.message_id && r.reply_to?.quote_text));
    if (quoted.length) {
      const originals = await byID(id, [...new Set(quoted.map(m => m.reply_to))]);
      for (const msg of quoted) {
        const quote = raw.find(m => m.id === msg.message_id).reply_to.quote_text;
        if (array(originals.messages).some(m => m.id === msg.reply_to && visible(m, id, req, originals) &&
            m.message?.includes(quote))) msg.quote = quote;
      }
    }
    return page;
  }

  async function read(req) {
    checkSession();
    if (req.op === 'login') return true;
    if (req.op === 'list') return scan(req);
    if (!['history', 'file', 'topics', 'chat', 'user'].includes(req.op)) throw incompatible;
    const id = req.source_id;
    const item = await resolve(id, req);
    if (req.op === 'topics') return topics(item, req);
    if (req.op === 'chat') return chat(item, req);
    if (req.op === 'user') return user(id, req);
    if (req.op === 'file') {
      const res = await byID(id, [req.file.message_id]);
      return download(array(res.messages).find(m => m.id === req.file.message_id), req, res);
    }
    return history(item, req);
  }

  return async req => {
    try {
      return { result: await read(req), account: String(account) };
    } catch (e) {
      if ([unavailable, incompatible, denied, missing, 'telegram_reader_login_required', 'telegram_file_too_large'].includes(e)) return { error: e };
      if (e?.code === 401) return { error: 'telegram_reader_login_required' };
      if (e?.code === 420 || e?.type?.startsWith('FLOOD_WAIT')) {
        const seconds = /^FLOOD_WAIT_([0-9]{1,9})$/.exec(e.type)?.[1];
        return seconds ? { error: 'telegram_reader_rate_limited', retry_after: Number(seconds) } : { error: 'telegram_reader_rate_limited' };
      }
      if (['CHANNEL_PRIVATE', 'CHAT_FORBIDDEN', 'PEER_ID_INVALID', 'CHAT_ADMIN_REQUIRED'].includes(e?.type)) return { error: denied };
      return { error: unavailable };
    }
  };
}
