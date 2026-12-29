  async function arg(key, fallback) {
    try {
      const v = await api.getArgument(key);
      return v === undefined || v === null || v === "" ? fallback : v;
    } catch (_) {
      return fallback;
    }
  }

  // The address is kept per device (each device may reach the backend by
  // another address). The access token is the host's plugin storage, which
  // PocketRisu keeps on its server for every device on it (a phone on the
  // same PocketRisu must not be asked again); this device's own copy and the
  // plugin arguments serve when it has none. The backend checks the token on
  // every request.
  const CONN_KEY = "ac2_conn_v1";
  const SHARED_TOKEN_KEY = "ac2_token_v1";
  const TOKEN_HEADER = "X-AC2-Token";
  let connCache = null;
  async function conn() {
    if (connCache) return connCache;
    let saved = null, shared = null;
    try { saved = JSON.parse((await api.safeLocalStorage.getItem(CONN_KEY)) || "null"); } catch (_) { saved = null; }
    try { shared = store ? await store.getItem(SHARED_TOKEN_KEY) : null; } catch (_) { shared = null; }
    connCache = {
      url: String((saved && saved.url) || (await arg("ac2_url", "http://127.0.0.1:28190"))).replace(/\/+$/, ""),
      token: String((typeof shared === "string" ? shared : null) ?? ((saved && saved.token) || (await arg("ac2_token", "")))),
    };
    // a token this device kept before the shared one existed is shared once
    if (typeof shared !== "string" && saved && saved.token && store) try { await store.setItem(SHARED_TOKEN_KEY, saved.token); } catch (_) {}
    return connCache;
  }
  // Returns whether it was kept; the values are used for this session
  // either way.
  let connWrites = Promise.resolve();
  function saveConn(next) {
    const before = connCache;
    const saved = connCache = { url: String(next.url || "").trim().replace(/\/+$/, ""), token: String(next.token || "").trim() };
    if (!before || before.url !== saved.url || before.token !== saved.token) {
      relay.runningAware = false; relay.error = ""; relay.conns++; // maybe another version's backend
      // the poll of the old connection, or the wait after its failure, ends
      try { if (relay.abort) relay.abort.abort(); } catch (_) {}
      if (relay.sleep) { clearTimeout(relay.sleep.timer); relay.sleep.done(); relay.sleep = null; }
    }
    offlineReset(); // a new address or token is tried at once
    connWrites = connWrites.then(async () => {
      let kept = false;
      try { if (store) { await store.setItem(SHARED_TOKEN_KEY, saved.token); kept = true; } } catch (_) {}
      try {
        await api.safeLocalStorage.setItem(CONN_KEY, JSON.stringify(saved));
        return true;
      } catch (_) {
        return kept;
      }
    });
    return connWrites;
  }

  // Short content fingerprint for comparing rows across hooks without sending text.
  // Text as the backend will read it: a lone surrogate cannot cross JSON
  // intact (it arrives as U+FFFD), so it is replaced here first.
  function wellFormed(text) {
    const s = typeof text === "string" ? text : JSON.stringify(text ?? "");
    if (typeof s.isWellFormed === "function" && s.isWellFormed()) return s;
    return s.replace(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/g, "\uFFFD");
  }

  // 64-bit fingerprint (djb2 and FNV-1a over UTF-16 code units); the Go
  // backend computes the same (ingest.Fingerprint).
  function fingerprint(text) {
    const s = wellFormed(text);
    let a = 5381;
    let b = 0x811c9dc5;
    for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i);
      a = (Math.imul(a, 33) + c) >>> 0;
      b = Math.imul(b ^ c, 0x01000193) >>> 0;
    }
    return { len: s.length, h: a.toString(16).padStart(8, "0") + b.toString(16).padStart(8, "0") };
  }

  // The capture setting is read once per hook, not per row (each host call
  // is a round trip out of the plugin sandbox).
  // the hosts set an int argument to 0 until the user changes it, so 0 is
  // the default: the text is sent
  async function captureText() {
    try { return Number(await api.getArgument("ac2_hash_only")) !== 1; } catch (_) { return false; }
  }

  function textField(text, capture) {
    const fp = fingerprint(text);
    return capture ? { ...fp, text: wellFormed(text) } : fp;
  }

  // UTF-8 size of a string (the request size limit is in bytes).
  function utf8Bytes(s) {
    if (typeof TextEncoder === "function") return new TextEncoder().encode(s).length;
    let n = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i);
      if (c < 0x80) n += 1;
      else if (c < 0x800) n += 2;
      else if (c >= 0xd800 && c < 0xdc00 && i + 1 < s.length) { n += 4; i++; }
      else n += 3;
    }
    return n;
  }

  // A chat row's (or translation record's) text is sent only when it differs
  // from the text the backend last acknowledged for that row (compared
  // exactly); otherwise only the fingerprint goes. The backend keeps the texts
  // it received and asks for a full resend when it does not have one
  // (resend_text).
  // Each chat has its own map: ids may hold any character, so a chat's
  // texts are never told from another's by how a joined key starts.
  const lastSent = new Map(); // chat -> Map("<chat>|<row or var>" -> { raw, len, h }) acknowledged
  const pendingSent = new Map(); // event id -> [[chat, key, { raw, len, h }]]
  // Acknowledged texts are kept for the current and the previous chat only;
  // a chat visited again sends its texts once more.
  let recentChats = [];
  // 2.1 M-106: the same entries under the same keys, for the texts each kept
  // chat showed last: an acknowledgement coming late, after the row was
  // changed or deleted, does not bring its older text back into lastSent
  const shownTexts = new Map();
  // 2.1 delta observation (wireOf): a chat's last whole snapshot the backend
  // acknowledged, as what a later one is compared with (no texts), for the
  // kept chats: { seq, shape, deltas: sent since the last whole one }
  const deltaBases = new Map();
  let deltaReady = false; // the backend's last /observe answer said it reads deltas
  let wholeNext = false; // the next batch goes whole (the backend knew no base, or an event was dropped)
  const DELTA_FULL_EVERY = 25;
  function keepTextsOf(chatKey) {
    if (recentChats[0] === chatKey) return;
    recentChats = [chatKey, recentChats[0]].filter((c) => c !== undefined);
    for (const kept of [lastSent, shownTexts]) {
      for (const [c, texts] of kept) if (!recentChats.includes(c)) { texts.clear(); kept.delete(c); }
    }
    for (const c of deltaBases.keys()) if (!recentChats.includes(c)) deltaBases.delete(c);
  }
  // one chat's texts in lastSent or shownTexts
  function textsOf(kept, chatKey) {
    let texts = kept.get(chatKey);
    if (!texts) kept.set(chatKey, (texts = new Map()));
    return texts;
  }
  // the backend lost texts it had: every chat's go once more
  function forgetSent() {
    for (const texts of lastSent.values()) texts.clear();
  }

  function chatText(chatKey, key, text, pending, capture) {
    const raw = typeof text === "string" ? text : JSON.stringify(text ?? "");
    const last = textsOf(lastSent, chatKey).get(key);
    const shown = textsOf(shownTexts, chatKey);
    // unchanged since acknowledged: the stored fingerprint, no rehash
    if (capture && last && last.raw === raw) { shown.set(key, last); return { len: last.len, h: last.h }; }
    // already carried by this same event (event chat and re-read): once.
    // The two may be different chats: the length tells where the chat ends.
    const own = chatKey.length + ":" + key;
    const carried = capture && pending.byKey.get(own)?.get(raw);
    if (carried) { shown.set(key, carried); return { len: carried.len, h: carried.h }; }
    const field = textField(raw, capture);
    if (field.text === undefined) {
      shown.delete(key); // sent without its text: nothing to acknowledge
    } else {
      const entry = { raw, len: field.len, h: field.h };
      shown.set(key, entry);
      if (!pending.byKey.has(own)) pending.byKey.set(own, new Map());
      pending.byKey.get(own).set(raw, entry);
      pending.list.push([chatKey, key, entry]);
    }
    return field;
  }

  async function coords() {
    const out = {};
    try { out.character_index = await api.getCurrentCharacterIndex(); } catch (e) { recordPluginError(e); }
    try { out.chat_index = await api.getCurrentChatIndex(); } catch (e) { recordPluginError(e); out.chat_index_error = String(e); }
    return out;
  }

  // Stored chat snapshot, read now by coordinates (not an event snapshot).
  async function chatSnapshot(charIndex, chatIndex, pending, capture) {
    let chat;
    try {
      chat = await api.getChatFromIndex(charIndex, chatIndex);
    } catch (e) { recordPluginError(e);
      return { error: String(e) };
    }
    return snapshotFromChat(chat, pending, capture, charIndex);
  }

  // The character's name for the chat list, read only for the open
  // character ({{char}} names that one); null when it cannot be read.
  async function charNameAt(charIndex) {
    try {
      if (charIndex === undefined || charIndex !== await api.getCurrentCharacterIndex()) return null;
      const v = await api.parseRisuChat("{{char}}", { runVar: false, processRegex: false });
      return typeof v === "string" && v ? v : null;
    } catch (_) {
      return null;
    }
  }

  // Chat variable values are sent like row texts (only when changed); the
  // backend reads translation originals (Yumi records) and date values from
  // them.
  const TRANSLATION_VAR_PREFIX = "$__yumi_tr.";

  // Every row with its observable fields; all fields are optional on the host.
  async function snapshotFromChat(chat, pending, capture, charIndex) {
    if (!chat) return { missing: true };
    const rows = [];
    const messages = Array.isArray(chat.message) ? chat.message : [];
    const chatKey = String(chat.id ?? "");
    keepTextsOf(chatKey);
    // the rows and variables this chat has now; texts acknowledged for ones
    // since deleted are let go (lastSent only spares resending a text)
    const live = new Set();
    const keyOf = (k) => { const key = chatKey + "|" + k; live.add(key); return key; };
    for (let i = 0; i < messages.length; i++) {
      const m = messages[i] || {};
      rows.push({
        i,
        role: m.role,
        chat_id: m.chatId ?? null,
        time: m.time ?? null,
        disabled: m.disabled ?? null,
        is_comment: m.isComment ?? null,
        name: m.name ?? null,
        saying: m.saying ?? null,
        generation_id: m.generationInfo && m.generationInfo.generationId ? m.generationInfo.generationId : null,
        data: chatText(chatKey, keyOf(m.chatId ? "c:" + m.chatId : "i:" + i), m.data, pending, capture),
      });
    }
    const vars = {};
    const ss = chat.scriptstate || {};
    for (const k of Object.keys(ss)) {
      vars[k] = { type: typeof ss[k], ...(k.startsWith(TRANSLATION_VAR_PREFIX) ? { translation_record: true } : {}), ...chatText(chatKey, keyOf("v:" + k), ss[k], pending, capture) };
    }
    for (const kept of [lastSent, shownTexts]) {
      const texts = textsOf(kept, chatKey);
      for (const k of texts.keys()) if (!live.has(k)) texts.delete(k);
    }
    return {
      chat_id: chat.id ?? null,
      name: typeof chat.name === "string" ? chat.name : null,
      char_name: await charNameAt(charIndex),
      last_date: chat.lastDate ?? null,
      rows,
      scriptstate: vars,
    };
  }

  // an event's JSON size, counted once (an event is not changed after it is recorded)
  function eventBytes(e) {
    let n = eventSizes.get(e);
    if (n === undefined) { n = utf8Bytes(JSON.stringify(e)); eventSizes.set(e, n); }
    return n;
  }

  async function record(hook, extra, pending) {
    seq += 1;
    const ev = { boot_id: BOOT_ID, seq, hook, plugin_version: PLUGIN_VERSION, ...extra };
    if (pending && pending.list.length) pendingSent.set(eventId(ev), pending.list);
    if (pending) pending.byKey.clear();
    queue.push(ev);
    queueBytes += eventBytes(ev);
    let excess = queue.length - OUTBOX_MAX;
    let over = queueBytes - OUTBOX_MAX_BYTES;
    if (excess > 0 || over > 0) {
      // drop the oldest events not sent yet; the gap is reported as a count.
      // Output events go last: a later snapshot shows the chat again, but an
      // output is the only signal that a reply completed. Neither limit
      // drops the newest event (the one just recorded).
      const newest = queue[queue.length - 1];
      for (const keepOutputs of [true, false]) {
        queue = queue.filter((e) => {
          if ((excess > 0 || over > 0) && e !== newest && !attempted.has(eventId(e)) && !carrying.has(eventId(e)) && !(keepOutputs && e.hook === "output")) {
            wholeNext = true; // after a gap the chats go whole again
            excess--;
            over -= eventBytes(e);
            queueBytes -= eventBytes(e);
            dropped++;
            pendingSent.delete(eventId(e));
            return false;
          }
          return true;
        });
      }
    }
    persistOutbox();
    // a batch the backend cannot take (too large) waits for its retry
    // instead of going again with every new event; other failures (an
    // outage) try again at once
    if (!(retryTimer && (observePacketTooLarge || observeFailBytes > BATCH_BYTES))) flush();
    return ev;
  }

  // over: an address and token to try before saving them (settings screen)
  async function bridge(path, init, over) {
    const res = await bridgeOnce(path, init, over);
    if (over) { if (res.ok) offlineReset(); } // an address only being tried tells nothing of the saved one
    else offlineSeen(path, res, init);
    return res;
  }
  async function bridgeOnce(path, init, over) {
    const c = over || (await conn());
    const base = c.url;
    // abort: a signal that ends the request early (the host relay's poll on
    // unload, or when a slot is free); ended so, it is no error to record
    const { timeoutMs = FETCH_TIMEOUT_MS, abort, ...request } = init || {};
    const ctrl = typeof AbortController === "function" ? new AbortController() : null;
    if (abort && ctrl) {
      if (abort.aborted) ctrl.abort();
      else abort.addEventListener("abort", () => ctrl.abort(), { once: true });
    }
    let timer;
    const timeout = timeoutMs ? new Promise((_, reject) => {
      timer = setTimeout(() => { if (ctrl) ctrl.abort(); reject(new Error("timeout")); }, timeoutMs);
    }) : null;
    try {
      const run = (async () => {
        let res;
        try {
          res = await api.nativeFetch(base + path, {
            ...request,
            headers: { "Content-Type": "application/json", [TOKEN_HEADER]: c.token, ...request.headers },
            signal: ctrl ? ctrl.signal : undefined,
          });
        } catch (e) {
          if (!(abort && abort.aborted)) recordPluginError(e);
          return { ok: false, kind: "connect_failed", detail: String(e) };
        }
        let text;
        try { text = await res.text(); } catch (e) { if (!(abort && abort.aborted)) recordPluginError(e); return { ok: false, kind: "body_read_failed", status: res.status, detail: String(e) }; }
        let json = null;
        try { json = text ? JSON.parse(text) : null; } catch (_) {
          return { ok: false, kind: "decode_failed", status: res.status };
        }
        if (!res.ok) return { ok: false, kind: "http_error", status: res.status, code: json && (json.code || json.error), json };
        return { ok: true, status: res.status, json };
      })();
      return await (timeout ? Promise.race([run, timeout]) : run);
    } catch (e) {
      recordPluginError(e);
      return { ok: false, kind: "timeout", detail: String(e) };
    } finally {
      clearTimeout(timer);
    }
  }

  // 1.11 offline circuit: a backend that cannot be reached (connection
  // refused, network gone) would hold every chat turn for the memory
  // request's long timeout. After two such failures in a row (or one of the
  // memory request itself) a memory request first reads /version with a
  // short timeout; when that fails too, memory requests skip the backend for
  // a while (15 s, then 30 s, then 60 s) before the next such read. Any
  // answer from the backend (even an error status) closes it at once. Only a
  // timed-out /version read counts as unreachable: a slow answer elsewhere
  // (the memory request's long preprocessing, an observation upload, a
  // settings read) does not, so a held /observe never stops memory requests.
  const OFFLINE_WAIT_MS = [15000, 30000, 60000];
  const OFFLINE_PROBE_MS = 2500;
  const INJECT_TIMEOUT_MS = 100000; // a preprocessing mode may take up to 90 s in the backend
  const offline = { open: false, fails: 0, step: 0, until: 0 };
  let onReachable = null; // told of every answer from the backend (set below)
  function offlineReset() { offline.open = false; offline.fails = 0; offline.step = 0; offline.until = 0; }
  function offlineSeen(path, res, init) {
    if (res.ok || res.status) { offlineReset(); if (onReachable) onReachable(); return; }
    const unreachable = res.kind === "connect_failed" || (res.kind === "timeout" && path === "/version");
    if (!unreachable || (init && init.abort && init.abort.aborted)) return;
    offline.fails++;
    if (offline.fails >= 2 || (path === "/memory/inject" && res.kind === "connect_failed")) offline.open = true;
  }
  // the short read failed: memory requests skip the backend for the next wait
  function offlineWait() {
    offline.open = true;
    offline.until = Date.now() + OFFLINE_WAIT_MS[Math.min(offline.step, OFFLINE_WAIT_MS.length - 1)];
    offline.step++;
  }
  // "online", "open" (skip the backend) or "probe" (read /version first)
  const offlineState = () => (!offline.open ? "online" : Date.now() < offline.until ? "open" : "probe");

  // Events the backend stored and applied (an /observe success, or a memory
  // request's observation_ack): only these leave the outbox (2.0 M-19).
  function acknowledge(ids, resend) {
    // remove exactly the events that were sent (the queue may have
    // changed while sending)
    queue = queue.filter((e) => {
      if (!ids.has(eventId(e))) return true;
      queueBytes -= eventBytes(e);
      return false;
    });
    if (resend) {
      forgetSent();
    } else {
      for (const id of ids) {
        // only for chats still kept (an acknowledgement may come after
        // the user moved on) and texts they still show (2.1 M-106)
        for (const [chat, k, t] of pendingSent.get(id) || []) {
          const now = shownTexts.get(chat)?.get(k);
          if (now && now.raw === t.raw) textsOf(lastSent, chat).set(k, now);
        }
      }
    }
    for (const id of ids) {
      pendingSent.delete(id);
      attempted.delete(id);
    }
    persistOutbox();
  }

  // ---- 2.1 delta observation ----
  // The outbox keeps every chat snapshot whole. On its way to /observe a
  // snapshot goes as what changed since the chat's last acknowledged one (or
  // the one before it in the same request), once the backend said it reads
  // that (ingest.eventDelta; the format is described there). Every
  // DELTA_FULL_EVERY deltas, and whenever the backend's side of the base is
  // not certain (a failed request, a dropped event, another backend), the
  // whole snapshot goes. A memory request always carries whole ones.

  // what two snapshots are compared by: each row and variable without its
  // text and place, and the digest the backend checks a delta's result with
  function snapshotShape(snap) {
    const rows = [], at = new Map(), vars = new Map();
    let all = "";
    for (const { i, data, ...rest } of snap.rows) {
      const row = JSON.stringify([rest, data.len, data.h]);
      if (!at.has(row)) at.set(row, rows.length);
      rows.push(row);
      all += (rest.role ?? "") + "|" + (rest.chat_id ?? "") + "|" + data.len + "|" + data.h + "\n";
    }
    for (const [k, { text, ...rest }] of Object.entries(snap.scriptstate || {})) vars.set(k, JSON.stringify(rest));
    return { rows, at, vars, digest: fingerprint(all + "vars:" + vars.size + "\n").h };
  }

  // the snapshot as what changed since base, or null when that saves
  // nothing. A row or variable with its text always goes itself.
  function deltaOf(snap, shape, base) {
    const from = base.shape;
    const order = [], rows = [], vars = {};
    let saved = 0;
    snap.rows.forEach((r, i) => {
      const last = order[order.length - 1];
      const next = last && last[0] >= 0 ? last[0] + last[1] : -1;
      const at = r.data.text !== undefined ? undefined : next >= 0 && from.rows[next] === shape.rows[i] ? next : from.at.get(shape.rows[i]);
      if (at === undefined) {
        rows.push(r);
        if (last && last[0] < 0) last[1]++; else order.push([-1, 1]);
      } else {
        saved += shape.rows[i].length;
        if (at === next) last[1]++; else order.push([at, 1]);
      }
    });
    for (const [k, v] of Object.entries(snap.scriptstate || {})) {
      if (v.text === undefined && from.vars.get(k) === shape.vars.get(k)) saved += k.length + shape.vars.get(k).length;
      else vars[k] = v;
    }
    const delta = { base_seq: base.seq, order, count: snap.rows.length, vars_removed: [...from.vars.keys()].filter((k) => !shape.vars.has(k)), digest: shape.digest };
    if (delta.count > from.rows.length + rows.length || saved <= JSON.stringify(delta).length) return null;
    return { ...snap, error: "delta", delta, rows, scriptstate: vars };
  }

  // the chat snapshots the backend reads of this load's events
  const DELTA_PARTS = { load: ["stored_chat"], beforeRequest: ["stored_chat"], output: ["event_chat", "reread_chat"] };
  function deltaParts(e) {
    if (e.boot_id !== BOOT_ID) return [];
    return (DELTA_PARTS[e.hook] || []).filter((p) => {
      const s = e[p];
      return s && !s.missing && !s.error && typeof s.chat_id === "string" && s.chat_id && Array.isArray(s.rows);
    });
  }

  // The events as they go to /observe (whole: unchanged), with the bases
  // they make once acknowledged. Both snapshots of an output event are
  // compared with the base from before the event; the later one is the next
  // base. An auxiliary request's snapshot is never one (the backend only
  // learns its texts), and an older event does not replace a newer base.
  function wireOf(events, whole) {
    const made = new Map();
    const baseOf = (chat) => made.get(chat) || deltaBases.get(chat);
    let deltas = 0;
    const out = events.map((e) => {
      const parts = deltaParts(e).map((name) => {
        const snap = e[name], shape = snapshotShape(snap), base = baseOf(snap.chat_id);
        const delta = whole || !base || base.deltas >= DELTA_FULL_EVERY ? null : deltaOf(snap, shape, base);
        return { name, chat: snap.chat_id, shape, delta, deltas: delta ? base.deltas + 1 : 0 };
      });
      if (e.hook !== "beforeRequest" || isMainType(e.type)) {
        for (const p of parts) {
          const old = baseOf(p.chat);
          if (!old || old.seq <= e.seq) made.set(p.chat, { seq: e.seq, shape: p.shape, deltas: p.deltas });
        }
      }
      const changed = parts.filter((p) => p.delta);
      deltas += changed.length;
      return changed.length ? { ...e, ...Object.fromEntries(changed.map((p) => [p.name, p.delta])) } : e;
    });
    return { events: out, deltas, made };
  }

  function keepBases(made) {
    for (const [chat, base] of made) {
      const old = deltaBases.get(chat);
      if (recentChats.includes(chat) && (!old || old.seq <= base.seq)) deltaBases.set(chat, base);
    }
  }

  // 2.1 M-105: whether a memory request's answer tells what became of the
  // events it carried and did not acknowledge: an answer that says of each
  // batch carried whether it was taken (the backend always does), or a
  // refusal with its code, given before anything is applied (4xx). No answer,
  // one cut short, a server error, one that says nothing of a batch ({}, []:
  // another program's or an older backend's), or one saying they were not
  // applied (a part of them may be) leaves it open.
  function carriedSettled(res, carried) {
    const said = res && res.json;
    if (!said || typeof said !== "object" || Array.isArray(said)) return false;
    // the body's own code: res.code may be another program's error text (bridge)
    if (!res.ok) return res.status >= 400 && res.status < 500 && typeof said.code === "string" && said.code.trim() !== "";
    return said.observation !== "observation_not_applied"
      && (!carried.observation || typeof said.observation_ack === "boolean")
      && (!carried.current || typeof said.current_observation_ack === "boolean");
  }

  // 2.1 M-105: the batches of a memory request, within what may be protected
  // this way. While /observe fails and memory requests leave the fate of what
  // they carry open, each would add protected events, which the outbox's
  // limits do not drop. Once these take half of a limit (or would pass a
  // whole one) no new event goes along: it stays an ordinary one in the
  // outbox, for /observe. Those protected already go again. A batch is only
  // cut at its end, so no event goes ahead of an older one of its batch.
  function carriable({ observation, current }) {
    const held = (e) => attempted.has(eventId(e)) || carrying.has(eventId(e));
    let count = 0, bytes = 0, full = false;
    for (const e of queue) if (held(e)) { count++; bytes += eventBytes(e); }
    const room = count < OUTBOX_MAX / 2 && bytes < OUTBOX_MAX_BYTES / 2;
    const fits = (e) => {
      if (held(e)) return true;
      count++;
      bytes += eventBytes(e);
      return room && count <= OUTBOX_MAX && bytes <= OUTBOX_MAX_BYTES;
    };
    const within = (batch) => {
      if (!batch || full) return null;
      const end = batch.events.findIndex((e) => !fits(e));
      if (end < 0) return batch;
      full = true;
      return end ? { ...batch, events: batch.events.slice(0, end) } : null;
    };
    return { observation: within(observation), current: within(current) };
  }

  // 2.1 M-105: a memory request carries these batches from now until the
  // returned function is told whether its answer settled them
  // (carriedSettled). If not, their events may have been applied and count
  // as sent once.
  function carry(batches) {
    const ids = batches.flatMap((b) => (b ? b.events.map(eventId) : []));
    const marked = ids.every((id) => attempted.has(id) || carrying.has(id));
    for (const id of ids) carrying.set(id, (carrying.get(id) || 0) + 1);
    if (!marked) persistOutbox(); // not waited for: this runs in a hook
    return (settled) => {
      const waiting = new Set(settled ? [] : queue.map(eventId));
      for (const id of ids) {
        const left = carrying.get(id) - 1;
        if (left > 0) carrying.set(id, left); else carrying.delete(id);
        if (waiting.has(id)) attempted.add(id);
      }
    };
  }

  // Sending never blocks or alters the host flow. Unsent observations stay
  // in order in the outbox and are retried; the host output is never held.
  async function flush() {
    if (flushing || queue.length === 0) return;
    flushing = true;
    const gap = dropped;
    const boot = bootOf(queue);
    const envelope = (events) => ({ contract: CONTRACT, plugin_version: PLUGIN_VERSION, ...boot, dropped_before: gap, events });
    const batch = [];
    let bytes = utf8Bytes(JSON.stringify(envelope([]))); // the request around the events
    for (const e of queue) {
      const size = eventBytes(e) + (batch.length ? 1 : 0);
      if (batch.length && (batch.length >= observeBatchLimit || bytes + size > Math.min(BATCH_BYTES, MAX_EVENT_BYTES))) break;
      batch.push(e);
      bytes += size;
    }
    inflight = new Set(batch.map(eventId));
    const oversized = bytes > MAX_EVENT_BYTES;
    let res = { ok: false };
    let wire = { events: batch, deltas: 0, made: null };
    if (!oversized) {
      for (const id of inflight) attempted.add(id);
      // the mark is saved before the request leaves (this runs in the
      // background, not in a hook), so a reload never forgets a sent event
      await persistOutbox();
      if (deltaReady && !wholeNext) wire = wireOf(batch, false);
      wholeNext = false;
      res = await bridge("/observe", {
        method: "POST",
        body: JSON.stringify(envelope(wire.events)),
        timeoutMs: uploadTimeoutMs(bytes),
      });
    }
    const reply = (res.ok && res.json) || {};
    // deltas the backend knew no base for, or cannot read (another, older
    // backend at the address): nothing is acknowledged, the batch goes whole
    const refused = res.ok && wire.deltas > 0 && (reply.need_full === true || reply.delta !== 1);
    if (reply.need_full === true && !refused) res = { ok: false, kind: "need_full", status: res.status };
    if (!res.ok || refused) deltaBases.clear();
    const invalid = res.status === 400 && res.code === "bad_request" &&
      [res.json?.message, res.json?.detail, res.detail].some((s) => typeof s === "string" && s.trim().toLowerCase() === "invalid json");
    const isolate = invalid && batch.length > 1;
    const discard = batch.length === 1 && (oversized || invalid);
    if (discard) {
      const id = eventId(batch[0]);
      queue = queue.filter((e) => {
        if (eventId(e) !== id) return true;
        queueBytes -= eventBytes(e);
        return false;
      });
      pendingSent.delete(id);
      attempted.delete(id);
      dropped++;
      const reason = oversized ? "256 MiB 초과" : res.code;
      recordPluginError("보낼 수 없는 관찰 이벤트를 제외했어요. " + reason);
      await persistOutbox();
    } else if (isolate) {
      observeBatchLimit = Math.ceil(batch.length / 2);
    } else if (refused) {
      wholeNext = true;
      dropped -= gap; // the gap before the batch is stored with it
      persistOutbox();
    } else if (res.ok) {
      observeBatchLimit = BATCH_EVENTS;
      observeFailCount = 0;
      observeBackoffStep = 0;
      observeLastError = "";
      observePacketTooLarge = false;
      observeFailBytes = 0;
      observeLastRecordedError = "";
      dropped -= gap;
      acknowledge(inflight, res.json && res.json.resend_text);
      deltaReady = reply.delta === 1;
      if (!deltaReady || reply.resend_text) deltaBases.clear();
      else keepBases(wire.made || wireOf(batch, true).made);
    } else {
      observeFailCount++;
      observeFailBytes = bytes;
      let token = "";
      try { token = (await conn()).token || ""; } catch (_) {}
      // what the backend said, else how the request failed (errText's
      // texts are set up later in the load, so they are not used here)
      const said = (res.json && (res.json.message || res.json.detail)) || res.detail || [res.kind, res.status, res.code].filter(Boolean).join(", ");
      const issue = res.code === "unsupported_contract" ? "플러그인과 백엔드의 관찰 규격이 맞지 않아요. (unsupported_contract)" : said;
      observeLastError = maskCredentials(String(issue || ""), token).slice(0, 500);
      observePacketTooLarge = !!(res.json && res.json.packet_too_large) || isPacketTooLargeText(observeLastError);
      // only what the panel shows (masked), not the whole response
      console.warn("[AC2] observe send failed", { status: res.status, kind: res.kind, code: maskCredentials(String(res.code || ""), token).slice(0, 100), message: observeLastError });
      // a retry failing the same way is not logged again (the log keeps 40)
      if (observeFailCount === 1 || observeLastError !== observeLastRecordedError) {
        recordPluginError("observe send failed: " + observeLastError);
        observeLastRecordedError = observeLastError;
      }
    }
    inflight = new Set();
    flushing = false;
    // a reply observed may start a turn's generation: the chip asks again
    // once the backend has applied it (the chip is set up later in the load)
    if (res.ok && !refused && batch.some((e) => e.hook === "output" && e.event_chat?.chat_id === runtimeChat)) { try { refreshChip(); } catch (_) {} }
    if (queue.length) {
      if (res.ok || discard || isolate) flush();
      else if (!retryTimer && !unloaded) {
        // failures in a row wait longer: 10 s, 20 s, 40 s, then 60 s
        const retryDelay = Math.min(60000, RETRY_MS * Math.pow(2, Math.min(observeBackoffStep, 3)));
        observeBackoffStep++;
        retryTimer = setTimeout(() => { retryTimer = null; flush(); }, retryDelay);
      }
    }
  }

  // 2.0 M-46: the backend answers again (a memory request, any read): host
  // relay roles not read before are read now, at once after it was
  // unreachable, else at most every 30 s; known roles are kept and
  // relaySync never starts a second poll
  onReachable = () => {
    if (relay.unknown && !unloaded && (relay.unknown === "unreachable" || Date.now() - relay.unknownAt >= 30000)) relayRefresh().catch(recordPluginError);
  };

  // Observation send failures (Issue 7): a large batch gets a longer
  // request time, and what failed is shown to the user.
  // Up to 1 MiB the usual request time; larger batches 2 s more per MiB
  // from 20 s, at most 120 s (a multi-MB snapshot over a remote link).
  function uploadTimeoutMs(bodyBytes) {
    if (!(bodyBytes > (1 << 20))) return FETCH_TIMEOUT_MS;
    return Math.min(120000, 20000 + Math.ceil(bodyBytes / (1 << 20)) * 2000);
  }
  function isPacketTooLargeText(text) {
    return /max_allowed_packet|packet for query is too large|error 1153|er_net_packet_too_large/i.test(String(text || ""));
  }
  // The backend's observation failure (its /status "observation", optional)
  // together with this device's own sending failures; null when neither fails.
  function observeFailureView(backendObs) {
    const backend = backendObs && backendObs.failing ? backendObs : null;
    if (!backend && !(observeFailCount > 0)) return null;
    const backendCount = backend ? Number(backend.consecutive_failures || backend.write_failures || 0) || 0 : 0;
    const error = backend && backend.last_error ? maskCredentials(String(backend.last_error), "").slice(0, 500) : observeLastError;
    return {
      count: Math.max(observeFailCount, backendCount, 1),
      error,
      packetTooLarge: !!(backend && backend.packet_too_large) || observePacketTooLarge || isPacketTooLargeText(error),
      largeBatch: observeFailBytes > BATCH_BYTES,
      queued: queue.length,
    };
  }
  // the chat snapshots an outbox event carries for this chat: load's
  // stored_chat, beforeRequest's event_chat, output's reread_chat
  function eventSnapshotsForChat(e, chat) {
    const id = String(chat ?? "");
    const out = [];
    for (const s of [e && e.stored_chat, e && e.event_chat, e && e.reread_chat]) {
      if (s && String(s.chat_id ?? "") === id) out.push(s);
    }
    return out;
  }
  // whether a raw snapshot of this chat (from any hook) still waits in the outbox
  function outboxPendingForChat(chat) {
    return queue.some((e) => eventSnapshotsForChat(e, chat).length > 0);
  }
  // "send now": the waiting retry goes at once
  async function resendObservations() {
    if (retryTimer) clearTimeout(retryTimer);
    retryTimer = null;
    await flush();
  }

