//@name archive_center_2
//@display-name Archive Center 2 2.4.0
//@api 3.0
//@version 2.4.0
//@update-url https://raw.githubusercontent.com/Flazer31/archive-center-2/main/plugin/archive-center-2.js
//@arg ac2_url string Backend URL until this device saves its own in the settings screen (default http://127.0.0.1:28190)
//@arg ac2_token string Access token until this device saves its own (token.txt in the backend's shared data directory)
//@arg ac2_hash_only int 1 = send only hash and length (no memories can be made), 0 = send message text (default)

// A bridge to the Go backend: it observes and records, and puts the memory
// the backend chooses into the request. It never changes the response or
// the chat. Decisions belong to the backend.
(async () => {
  const PLUGIN_VERSION = "2.4.0";
  const CONTRACT = "observation.v1";
  const FETCH_TIMEOUT_MS = 8000;
  const api = Risuai;
  let runtime = null; // only the runtime information already observed at load
  const pluginErrors = [];
  function recordPluginError(error) {
    pluginErrors.push({ message: String(error && (error.stack || error.message) || error).slice(0, 8000), time: new Date().toISOString() });
    if (pluginErrors.length > 40) pluginErrors.splice(0, pluginErrors.length - 40);
  }
  // 1.11: the last main memory request that failed (the status tab tells
  // it), until one succeeds
  let injectFailure = null;

  // Each plugin load gets a boot id; (boot_id, seq) orders observations.
  const BOOT_ID = Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 8);
  let OUTBOX_KEY = "ac2_outbox_v1";
  const OUTBOX_MAX = 2000;
  // 1.11: the outbox's size (its events' JSON) is held under this too, so a
  // long offline stretch of large snapshots cannot outgrow device storage.
  // Over either limit the oldest events never sent go first (outputs last);
  // events sent once (fate unknown) and the newest event are always kept, so
  // one snapshot larger than this (a cold start over 8 MiB, Issue 7) still
  // waits to be sent and a new snapshot is not lost behind 2,000 outputs
  const OUTBOX_MAX_BYTES = 24 << 20;
  // a request carries at most this much JSON (the backend accepts 256 MiB);
  // a single larger event still goes alone
  const BATCH_BYTES = 8 << 20;
  const MAX_EVENT_BYTES = 256 << 20;
  const BATCH_EVENTS = 200;
  const RETRY_MS = 10000;
  let seq = 0;
  let queue = [];
  let queueBytes = 0;
  const eventSizes = new WeakMap();
  let dropped = 0;
  let flushing = false;
  let observeBatchLimit = BATCH_EVENTS;
  let inflight = new Set(); // ids of the batch being sent
  // ids sent at least once and not yet acknowledged: their fate is unknown
  // (a timed-out request may still be applied), so overflow never drops them
  const attempted = new Set();
  // 2.1 M-105: ids a memory request carries now, with how many carry them:
  // protected the same way until its answer tells their fate
  const carrying = new Map();
  let retryTimer = null;
  // /observe failures in a row as this device saw them (reset by a sent
  // batch); the status tab and the cold start panel show them with the
  // backend's own count, and the retry waits longer while they last
  let observeFailCount = 0;
  let observeLastError = "";
  let observePacketTooLarge = false;
  let observeFailBytes = 0; // the failed request's size
  // retries scheduled since the last sent batch: the wait doubles per
  // scheduled retry, not per failure (sends on a new event fail too)
  let observeBackoffStep = 0;
  let observeLastRecordedError = ""; // told to the error log once per new error
  let unloaded = false;
  const cleanups = [];
  // the turn HUD's two entry points, set by hudStart (declared here: the
  // hooks may run before the HUD's part of the file)
  let hudSee = () => {};
  let hudSettingsChanged = () => {};
  let hudPlaceReset = async () => {}; // puts the HUD back where it starts (this device)
  // the last memory request's reach to the backend (host-local: only the
  // host sees a request that never arrived); the HUD shows a failed one
  let hudLink = () => {};
  let hudChat = null; // the chat the last request was for
  // 1.10: the backend's cache guard (a placement estimate, not measured
  // tokens) of the last main request, and the HUD's way to show it (set by
  // hudStart; called with no argument it only draws again)
  const chatCacheGuards = new Map();
  const cacheGuardFor = (chat) => chatCacheGuards.get(chat)?.guard;
  let cacheGuardSequence = 0;
  let hudCache = () => {};

  // Device-local storage (not the save file), so unsent observations survive
  // a reload without causing save-file writes on the host.
  let store = null;
  try { store = await api.getLocalPluginStorage(); } catch (_) { store = null; }
  // PocketRisu keeps plugin storage on its server, shared by every device
  // on it (pluginSafeClass.ts:101-161): the outbox key names this device,
  // whose id lives in the browser (safeLocalStorage is localStorage).
  try {
    let device = await api.safeLocalStorage.getItem("ac2_device_id");
    if (!device) {
      device = Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 10);
      await api.safeLocalStorage.setItem("ac2_device_id", device);
    }
    OUTBOX_KEY += ":" + device;
  } catch (_) {}

  // Saves run one after another (an older save never lands last) and the
  // hooks do not wait for them, so slow storage never holds the host.
  let saving = Promise.resolve();
  // 2.0 M-18: tabs of one browser share the device key, so each load writes
  // only its own key (named by its boot) and lists it under TABS_KEY; a
  // later load takes over every listed outbox (and the pre-2.0 one).
  const TAB_KEY = () => OUTBOX_KEY + "@" + BOOT_ID;
  const TABS_KEY = () => OUTBOX_KEY + "@tabs";
  function persistOutbox() {
    if (!store) return saving;
    saving = saving.then(async () => {
      try { await store.setItem(TAB_KEY(), { queue, dropped, attempted: [...new Set([...attempted, ...carrying.keys()])] }); } catch (_) {}
      // listed again when another tab's write lost this one (no lock)
      try { const tabs = await store.getItem(TABS_KEY()); if (!Array.isArray(tabs) || !tabs.includes(BOOT_ID)) await store.setItem(TABS_KEY(), [...(Array.isArray(tabs) ? tabs : []), BOOT_ID]); } catch (_) {}
    });
    return saving;
  }
  const eventId = (e) => e.boot_id + ":" + e.seq;
  // 2.0 M-33: a batch carrying an earlier boot's events names this boot
  const bootOf = (events) => (events.some((e) => e.boot_id !== BOOT_ID) ? { active_boot_id: BOOT_ID } : {});

  async function restoreOutbox() {
    if (!store) return;
    try {
      const tabs = await store.getItem(TABS_KEY());
      const keys = [OUTBOX_KEY, ...(Array.isArray(tabs) ? tabs.filter((b) => b !== BOOT_ID).map((b) => OUTBOX_KEY + "@" + b) : [])];
      const seen = new Set(queue.map(eventId));
      const taken = [];
      for (const key of keys) {
        const saved = await store.getItem(key);
        if (!saved || !Array.isArray(saved.queue)) continue;
        taken.push(key);
        // an event two outboxes hold (a tab taken over while still open) goes once
        const fresh = saved.queue.filter((e) => !seen.has(eventId(e)) && seen.add(eventId(e)));
        queue = queue.concat(fresh);
        for (const e of fresh) queueBytes += eventBytes(e);
        dropped += Number(saved.dropped || 0);
        // sent before the reload with unknown fate: still protected
        const ids = new Set(fresh.map(eventId));
        for (const id of Array.isArray(saved.attempted) ? saved.attempted : []) if (ids.has(id)) attempted.add(id);
      }
      // this load's key holds them before the others are emptied
      if (taken.length) await store.setItem(TAB_KEY(), { queue, dropped, attempted: [...attempted] });
      if (keys.length > 1) {
        const left = await store.getItem(TABS_KEY());
        await store.setItem(TABS_KEY(), [...(Array.isArray(left) ? left : []).filter((b) => !keys.includes(OUTBOX_KEY + "@" + b) && b !== BOOT_ID), ...(taken.length ? [BOOT_ID] : [])]);
      }
      for (const key of taken) await (typeof store.removeItem === "function" ? store.removeItem(key) : store.setItem(key, null));
    } catch (_) {}
  }

  // Restore before any hook can record, so a new record never overwrites
  // the saved outbox.
  await restoreOutbox();

  // ---- 1.10 opt-in real cache monitor (this browser only) ----
  // Off by default: while off, api.getFetchLogs is never called (no
  // permission popup). On: the host's fetch logs are read here and only the
  // token counts of the provider's usage are taken from them; the last ones
  // go with the next memory request to this user's own backend (2.2).
  // Nothing else of a log (body, response, address) is sent anywhere.
  const CACHE_MON_KEY = "ac2_cache_monitor_v1";
  const cacheMon = { on: false, scanning: false, timer: null, seen: new Set(), baseline: false, latest: null, lastPct: null, sessionCached: 0, sessionPrompt: 0,
    sessionCacheWrite: 0, sessionOutput: 0, sessionReportedCost: 0, sessionReportedCount: 0, sessionMeasuredTurns: 0,
    measured: 0, unmeasured: 0, recent: [], excluded429: 0, drop: null, denied: false, error: "", at: null, listeners: new Set(),
    // for the backend's guard (2.2): host is told by the logs' shape; sent is
    // the last main request's delivery ({ id, at, chat, request }), awaiting is
    // it once its output came, until the logs are read
    host: "", sent: null, awaiting: null, view: null,
    // byChat: each chat's own last answer (as latest), the last 16 chats; only
    // this goes to the backend, never another chat's
    byChat: new Map(),
    // meta: the main request whose answer's own usage is being read from the
    // body hook (Gemini); harvested: counts taken that way, which the logs
    // will show once more
    // quietUntil: the main answer is on its way or just came (runtimeDelay)
    meta: null, harvested: [], quietUntil: 0 };
  const USAGE_CHATS = 16;
  const HARVESTED_MS = 30000;
  async function restoreCacheMonitor() {
    try { cacheMon.on = (await api.safeLocalStorage.getItem(CACHE_MON_KEY)) === "1"; } catch (_) { cacheMon.on = false; }
  }
  // the settings part drawn from the monitor: one at a time, none (null) once
  // its screen is left or closed (2.2)
  function cacheMonWatch(fn) {
    if (cacheMon.view) cacheMon.listeners.delete(cacheMon.view);
    cacheMon.view = fn;
    if (fn) cacheMon.listeners.add(fn);
  }
  // the anchor marker each backend told, by its address, kept on this device:
  // the first request after loading is marked like the ones after it. A
  // failed read or write only leaves that request unmarked.
  const ANCHOR_KEY = "ac2_anchor_v1";
  let anchors = null; // { address: marker }, once read
  async function anchorsRead() {
    let kept = null;
    if (!anchors) try { kept = JSON.parse((await api.safeLocalStorage.getItem(ANCHOR_KEY)) || "null"); } catch (_) {}
    if (!anchors) anchors = new Map(Object.entries(kept && typeof kept === "object" ? kept : {}).filter(([, v]) => typeof v === "string"));
    return anchors;
  }
  // read once at load (with the address), so a memory request reads the marker
  // without waiting: a wait there lets /observe take the request's own events
  async function restoreAnchor() {
    try { await anchorsRead(); await conn(); } catch (_) {}
  }
  const anchorNowSync = () => (anchors && connCache && anchors.get(connCache.url)) || "";
  async function keepAnchor(anchor) {
    try {
      const url = (await conn()).url, all = await anchorsRead();
      if ((all.get(url) || "") === anchor) return;
      all.delete(url);
      all.set(url, anchor);
      if (all.size > 8) all.delete(all.keys().next().value);
      await api.safeLocalStorage.setItem(ANCHOR_KEY, JSON.stringify(Object.fromEntries(all)));
    } catch (_) {}
  }
  function cacheMonChanged() {
    for (const fn of [...cacheMon.listeners]) Promise.resolve().then(fn).catch(recordPluginError);
    try { hudCache(); } catch (_) {}
  }
  // the switch (kept in this browser's local storage); turning it on reads
  // the logs once as the baseline, counting nothing made before
  async function setCacheMonitor(on) {
    cacheMon.on = !!on;
    if (cacheMon.timer) clearTimeout(cacheMon.timer);
    cacheMon.timer = null;
    let kept = true;
    try { await api.safeLocalStorage.setItem(CACHE_MON_KEY, on ? "1" : "0"); } catch (_) { kept = false; }
    if (on) { cacheMon.baseline = false; await scanFetchLogs(true); } else cacheMonChanged();
    return kept;
  }
  // whether a request's answer can be told apart: none ran beside it, and the
  // output is of its chat (chat undefined: the host did not say)
  const answerOf = (request, chat) => !request.mixed && (chat == null || !request.chat || String(chat) === request.chat);
  // after an output (debounced): never in the request's way. retired: what that
  // output ended (hostOutputCame; null: not known); a newer request sent
  // meanwhile is not told its usage, nor any when it may be another's output
  function cacheMonitorSchedule(chat, retired) {
    commitMetaUsage(chat, retired);
    cacheMon.quietUntil = Date.now() + 4000;
    if (!cacheMon.on || unloaded || typeof api.getFetchLogs !== "function") return;
    const others = retired && (retired.ambiguous || !(cacheMon.sent && cacheMon.sent.request === retired.request.sent));
    cacheMon.awaiting = !others && cacheMon.sent && answerOf(cacheMon.sent.request, chat) ? cacheMon.sent : null;
    if (cacheMon.timer) clearTimeout(cacheMon.timer);
    cacheMon.timer = setTimeout(() => { cacheMon.timer = null; scanFetchLogs(false).catch(recordPluginError); }, 400);
  }
  // this backend's own requests (its address, or a local AC2 path) are no
  // provider calls
  const AC2_PATHS = /^\/(memory|observe|hud|settings|host-relay|status|version|ready|chats|names|models|maintenance|injection|turns|worldline|hypa|body|update)(\/|$|\?)/;
  function isAC2Url(raw, base) {
    let u;
    try { u = new URL(String(raw || "")); } catch (_) { return false; }
    try { if (base && u.origin === new URL(base).origin) return true; } catch (_) {}
    return /^(127\.0\.0\.1|localhost|\[::1\])$/i.test(u.hostname) && AC2_PATHS.test(u.pathname);
  }
  function fetchLogIs429(log, text) {
    if (Number(log && (log.status ?? log.statusCode)) === 429) return true;
    return !!(log && log.success === false) && /\b429\b|RESOURCE_EXHAUSTED|rate[_ ]?limit|Too Many Requests/i.test(text.slice(0, 4000));
  }
  // the JSON values of a response: one JSON (or array), or SSE "data:" chunks
  function usageObjects(text, raw) {
    if (raw && typeof raw === "object") return [raw];
    const s = String(text || "").trim();
    if (!s) return [];
    try { const v = JSON.parse(s); return v && typeof v === "object" ? [v] : []; } catch (_) {}
    const out = [];
    for (const line of s.split(/\r?\n/)) {
      const m = /^data:\s*(.*)$/.exec(line.trim());
      if (!m || !m[1] || m[1] === "[DONE]") continue;
      try { const v = JSON.parse(m[1]); if (v && typeof v === "object") out.push(v); } catch (_) {}
    }
    return out;
  }
  // numbers only: { kind, cached (null = not told), prompt } or null; a later
  // chunk's value wins (a stream's last usage is its total). Only when told
  // (2.2): cacheWrite, cacheWriteTTL, output, reportedCost (USD), model, and
  // input, Anthropic's count without the cached tokens.
  function measureUsage(objs) {
    const num = (v) => (typeof v === "number" && Number.isFinite(v) ? v : undefined);
    let g = null, o = null;
    const a = {}, more = {}, go = {};
    const tell = (to, k, v) => { if (v !== undefined) to[k] = v; };
    const visit = (v, depth) => {
      if (!v || typeof v !== "object" || depth > 5) return;
      if (Array.isArray(v)) { for (const x of v) visit(x, depth + 1); return; }
      for (const name of [v.message && v.message.model, v.modelVersion, v.model]) if (typeof name === "string" && name) more.model = name.slice(0, 120);
      const um = v.usageMetadata;
      if (um && typeof um === "object") for (const k of ["candidatesTokenCount", "thoughtsTokenCount"]) tell(go, k, num(um[k]));
      if (um && typeof um === "object") {
        // a stream's chunk may tell only one of the two; a prompt told with
        // no cached count at all means 0 (proto3 leaves a 0 out)
        const p = num(um.promptTokenCount), c = num(um.cachedContentTokenCount);
        if (p !== undefined || c !== undefined) g = { prompt: p ?? (g ? g.prompt : undefined), cached: c !== undefined ? c : (um.cachedContentTokenCount === null ? null : (g ? g.cached : 0)) };
      }
      for (const u of [v.usage, v.message && v.message.usage]) {
        if (!u || typeof u !== "object") continue;
        const wrote = u.cache_creation;
        tell(more, "output", num(u.completion_tokens) ?? num(u.output_tokens));
        tell(more, "cacheWrite", num(u.prompt_tokens_details && u.prompt_tokens_details.cache_write_tokens) ?? num(u.cache_creation_input_tokens));
        if (num(u.cost) >= 0) more.reportedCost = u.cost;
        if (wrote && (wrote.ephemeral_5m_input_tokens > 0 || wrote.ephemeral_1h_input_tokens > 0)) more.cacheWriteTTL = !(wrote.ephemeral_1h_input_tokens > 0) ? "5m" : wrote.ephemeral_5m_input_tokens > 0 ? "mixed" : "1h";
        if (num(u.prompt_tokens) !== undefined) {
          const c = num(u.prompt_tokens_details && u.prompt_tokens_details.cached_tokens) ?? num(u.prompt_cache_hit_tokens);
          o = { prompt: u.prompt_tokens, cached: c !== undefined ? c : (o && o.cached !== null ? o.cached : null) };
        } else if (u.input_tokens_details && num(u.input_tokens) !== undefined) {
          const c = num(u.input_tokens_details.cached_tokens);
          o = { prompt: u.input_tokens, cached: c !== undefined ? c : (o && o.cached !== null ? o.cached : null) };
        } else {
          for (const k of ["input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"]) if (num(u[k]) !== undefined) a[k] = u[k];
        }
      }
      if (v.response && typeof v.response === "object") visit(v.response, depth + 1);
    };
    for (const x of objs) visit(x, 0);
    if (g && g.prompt !== undefined) {
      // Gemini bills its thoughts as output
      if (Object.keys(go).length) more.output = (go.candidatesTokenCount ?? 0) + (go.thoughtsTokenCount ?? 0);
      return { kind: "gemini", ...g, ...more };
    }
    if (a.input_tokens !== undefined) {
      if (a.cache_read_input_tokens === undefined && a.cache_creation_input_tokens === undefined) {
        return { kind: "anthropic", cached: null, prompt: a.input_tokens, input: a.input_tokens, ...more };
      }
      const read = a.cache_read_input_tokens ?? 0;
      return { kind: "anthropic", cached: read, prompt: a.input_tokens + read + (a.cache_creation_input_tokens ?? 0), input: a.input_tokens, ...more };
    }
    if (o) return { kind: "openai", ...o, ...more };
    return null;
  }
  const LLM_RESPONSE = /"(choices|candidates|usageMetadata|stop_reason|finish_reason|usage)"/;
  // the host's placeholder for a streamed answer whose text it did not keep;
  // told as such only where the request itself is a model call
  const STREAMED_FETCH = /^\s*"?Streamed Fetch"?\s*$/i;
  const LLM_REQUEST = /"(messages|contents|input|prompt)"\s*:/;
  const isStreamedCall = (log, text) => STREAMED_FETCH.test(text) &&
    (log.body && typeof log.body === "object" ? ["messages", "contents", "input", "prompt"].some((k) => k in log.body) : LLM_REQUEST.test(String(log.body ?? "").slice(0, 20000)) ||
      /generateContent|\/(chat\/completions|messages|responses|completions)\b/i.test(String(log.url || "")));
  // each log's key by what tells it apart without reading it whole (its time,
  // address, lengths and three short pieces), kept from the scan before: the
  // host gives new objects each time. No text of a log is held.
  let logKeys = new Map();
  function logKey(log, text, used) {
    const body = typeof log.body === "string" ? log.body : "";
    const pieces = (s) => [s.length, s.slice(0, 64), s.slice(s.length >> 1, (s.length >> 1) + 64), s.slice(-64)];
    const row = [log.timestamp ?? log.date, log.url, log.status ?? log.statusCode];
    const short = relayKey(JSON.stringify([...row, pieces(text), pieces(body)]));
    const key = logKeys.get(short) || JSON.stringify([...row, fingerprint(text), body ? fingerprint(body) : ""]);
    used.set(short, key);
    return key;
  }
  // a chat's own last answer, the chat used last kept last
  function keepChatUsage(entry) {
    if (!entry.chat) return;
    cacheMon.byChat.delete(entry.chat);
    cacheMon.byChat.set(entry.chat, entry);
    if (cacheMon.byChat.size > USAGE_CHATS) cacheMon.byChat.delete(cacheMon.byChat.keys().next().value);
  }
  // one model call's usage into the counts; only: { delivery, chat } it
  // belongs to, empty when that is not known
  function countUsage(r, only) {
    const previousTime = cacheMon.latest?.logTime;
    const older = r.logTime != null && previousTime != null && r.logTime < previousTime;
    if (r.u) {
      cacheMon.sessionMeasuredTurns++;
      cacheMon.sessionCacheWrite += r.u.cacheWrite ?? 0; cacheMon.sessionOutput += r.u.output ?? 0; cacheMon.sessionReportedCost += r.u.reportedCost ?? 0;
      if (r.u.reportedCost != null && r.u.reportedCost >= 0) cacheMon.sessionReportedCount++; // a told $0 is told too
    }
    if (!r.u || r.u.cached == null) {
      cacheMon.unmeasured++;
      const entry = { measured: false, ...(r.reason ? { reason: r.reason } : {}), ...(r.meta ? { meta: true } : {}), ...(r.u || {}), logTime: r.logTime ?? previousTime, ...only };
      keepChatUsage(entry);
      if (older) return;
      cacheMon.latest = entry;
      cacheMon.recent.push(null);
      return;
    }
    const pct = r.u.prompt > 0 ? (100 * r.u.cached) / r.u.prompt : 0;
    cacheMon.sessionCached += r.u.cached; cacheMon.sessionPrompt += r.u.prompt; cacheMon.measured++;
    const entry = { measured: true, ...(r.meta ? { meta: true } : {}), ...r.u, pct, logTime: r.logTime ?? previousTime, ...only };
    keepChatUsage(entry);
    if (older) return;
    const before = cacheMon.lastPct;
    cacheMon.latest = entry;
    cacheMon.recent.push(pct);
    if (before != null && before >= 70 && pct < 50) cacheMon.drop = { from: before, to: pct };
    else if (pct >= 50) cacheMon.drop = null;
    cacheMon.lastPct = pct;
  }
  // 2.2: the usage Gemini's own answer tells the body hook ("meta_gemini",
  // and "meta_gemini_stream" chunk by chunk): read where the logs are not
  // (no permission, "Streamed Fetch"). Only while the monitor is on.
  function seeMetaUsage(value) {
    const run = cacheMon.meta;
    if (!run || !cacheMon.on) return;
    if (hostOverlaps() || relay.inflight) { run.request.mixed = true; return; } // whose usage it is, is not known
    const visit = (v, depth) => {
      if (!v || typeof v !== "object" || depth > 5) return;
      if (Array.isArray(v)) { for (const x of v) visit(x, depth + 1); return; }
      const um = v.usageMetadata;
      if (typeof v.modelVersion === "string" && v.modelVersion) run.model = v.modelVersion;
      if (um && typeof um === "object") for (const k of ["promptTokenCount", "cachedContentTokenCount", "candidatesTokenCount", "thoughtsTokenCount"]) if (typeof um[k] === "number" || um[k] === null) run.usage[k] = um[k];
      if (v.response && typeof v.response === "object") visit(v.response, depth + 1);
    };
    for (const v of usageObjects(typeof value === "string" ? value : "", value)) visit(v, 0);
  }
  // the answer ended: its last told counts are one model call's
  function commitMetaUsage(chat, retired) {
    const run = cacheMon.meta;
    if (retired && (retired.ambiguous || run && run.request !== retired.request.sent)) return; // maybe another request's, still on its way
    cacheMon.meta = null;
    const u = run && cacheMon.on && answerOf(run.request, chat) ? measureUsage([{ usageMetadata: run.usage, modelVersion: run.model }]) : null;
    if (!u) return;
    const now = Date.now();
    countUsage({ u, logTime: now, meta: true }, run.delivery ? { delivery: run.delivery, chat: run.request.chat } : {});
    cacheMon.recent = cacheMon.recent.slice(-10);
    cacheMon.harvested = [...cacheMon.harvested, { prompt: u.prompt, cached: u.cached, at: now }].slice(-8);
    cacheMon.sent = null; // counted: the logs' next call is not this request's
    cacheMonChanged();
  }
  // Gemini's own endpoint, by the end of the address's path only: a query or
  // another path may hold the same word
  function isGeminiCall(url) {
    try { return /:(?:stream)?generateContent$/i.test(new URL(String(url)).pathname); } catch (_) { return false; }
  }
  // a log of an answer already counted by commitMetaUsage; each once, only a
  // call to Gemini, and only while its log is still about to come
  function wasHarvested(u, streamed, url) {
    const now = Date.now();
    cacheMon.harvested = cacheMon.harvested.filter((h) => now - h.at <= HARVESTED_MS);
    if (!isGeminiCall(url)) return false;
    const i = streamed ? cacheMon.harvested.length - 1 : u && u.kind === "gemini" ? cacheMon.harvested.findIndex((h) => h.prompt === u.prompt && h.cached === u.cached) : -1;
    if (i < 0) return false;
    cacheMon.harvested.splice(i, 1);
    return true;
  }
  async function scanFetchLogs(asBaseline) {
    if (!cacheMon.on || cacheMon.scanning || unloaded || typeof api.getFetchLogs !== "function") return;
    cacheMon.scanning = true;
    try {
      let logs;
      try { logs = await api.getFetchLogs(); } catch (_) { cacheMon.error = "RisuAI 요청 기록을 읽지 못했어요."; return; }
      if (!cacheMon.on || unloaded) return;
      if (logs == null) { cacheMon.denied = true; return; } // permission refused
      cacheMon.denied = false; cacheMon.error = ""; cacheMon.at = Date.now();
      if (!Array.isArray(logs)) return;
      // only PocketRisu gives its log rows a time (both hosts call their
      // server version "node"); without the logs a chat's own fields tell it
      // (onBeforeRequest)
      if (logs.some((l) => l && typeof l === "object" && typeof l.timestamp === "number")) cacheMon.host = "PocketRisu";
      const answered = cacheMon.awaiting;
      cacheMon.awaiting = null;
      let base = "";
      try { base = (await conn()).url; } catch (_) {}
      if (!cacheMon.on || unloaded) return;
      // the host keeps its newest log first: read from the oldest
      const results = [], held = new Set(), used = new Map();
      for (const log of logs.slice().reverse()) {
        if (!log || typeof log !== "object") continue;
        const text = typeof log.response === "string" ? log.response : "";
        const key = logKey(log, text, used);
        held.add(key);
        if (cacheMon.seen.has(key)) continue;
        cacheMon.seen.add(key);
        if (isAC2Url(log.url, base) || isRelayFetchLog(log)) continue;
        if (fetchLogIs429(log, text)) { results.push({ k429: true }); continue; }
        const raw = log.response && typeof log.response === "object" ? log.response : null;
        const u = measureUsage(usageObjects(text, raw));
        const streamed = !u && isStreamedCall(log, text);
        if (!u && !streamed && !(raw ? ["choices", "candidates", "content"].some((k) => k in raw) : LLM_RESPONSE.test(text.slice(0, 20000)))) continue; // not a model call
        if (wasHarvested(u, streamed, log.url)) continue;
        const logTime = typeof log.timestamp === "number" ? log.timestamp : Date.parse(log.timestamp ?? log.date);
        results.push({ u, logTime: Number.isFinite(logTime) ? logTime : null, ...(streamed ? { reason: "streamed_fetch_unreadable" } : {}) });
      }
      logKeys = used;
      // a log the host still holds is never forgotten: it would be counted again
      if (cacheMon.seen.size > 600) cacheMon.seen = new Set([...[...cacheMon.seen].filter((k) => !held.has(k)).slice(-300), ...held]);
      const first = !cacheMon.baseline;
      cacheMon.baseline = true;
      // turned on: what was there before is the baseline. The first read
      // after loading counts only the newest call
      const use = asBaseline ? [] : first ? results.slice(-1) : results;
      // which delivery a count belongs to is known only when one model call
      // was made since that request went; otherwise the count goes without it
      const calls = results.filter((r) => !r.k429);
      const only = !asBaseline && answered && answerOf(answered.request) && calls.length === 1 && (calls[0].logTime == null || calls[0].logTime >= answered.at) ? { delivery: answered.id, chat: answered.chat } : {};
      for (const r of use) {
        if (r.k429) cacheMon.excluded429++;
        else countUsage(r, only);
      }
      cacheMon.recent = cacheMon.recent.slice(-10);
    } finally {
      cacheMon.scanning = false;
      cacheMonChanged();
    }
  }

  // ---- 1.10 RisuAI host model relay (Risuai.runLLMModel) ----
  // Runs only while some role (critic, preprocess, decision, narrative) is
  // set to "risuai_host" and the host has runLLMModel: one long poll at a
  // time asks the backend for a job, the host model answers it, and the
  // answer goes back. Never in a hook's way; no sendChat.
  const HOST_PROVIDER = "risuai_host";
  const RELAY_SLOTS = 4; // jobs run at once
  const RELAY_LEASE_MS = 120000; // the longest the backend waits for a job
  // runs: the jobs being run; slot: wakes the loop when one ends; jobs:
  // answers the backend took; late: answers that came after it stopped waiting
  const relay = { wanted: false, running: false, abort: null, sleep: null, slot: null, inflight: 0, runs: new Set(), roles: [], error: "", jobs: 0, late: 0, checked: false, read: 0, recent: [], unknown: "", unknownAt: 0,
    runningAware: false, conns: 0 }; // runningAware: the backend reads a poll's ?running= (2.1); conns: how often the connection changed
  const relayKey = (s) => { const f = fingerprint(s); return f.len + ":" + f.h; };
  function rememberRelayPrompt(prompt) {
    const text = String(prompt ?? "");
    const trimmed = text.trim();
    if (!trimmed) return;
    const now = Date.now();
    relay.recent = relay.recent.filter((e) => now - e.at < 600000).slice(-31);
    relay.recent.push({
      at: now, fp: relayKey(text), trimFp: relayKey(trimmed),
      head: trimmed.length >= 48 ? trimmed.slice(0, Math.min(128, trimmed.length)) : "",
    });
  }
  function isRelayFetchLog(log) {
    if (!relay.recent.length || !log || log.body == null) return false;
    const now = Date.now();
    relay.recent = relay.recent.filter((e) => now - e.at < 600000);
    if (!relay.recent.length) return false;
    const matchesText = (s) => {
      const fp = relayKey(s), trimFp = relayKey(s.trim());
      return relay.recent.some((e) => fp === e.fp || trimFp === e.trimFp || (e.head && s.includes(e.head)));
    };
    let parsed = null;
    if (typeof log.body === "object") parsed = log.body;
    else if (typeof log.body === "string") {
      const raw = log.body.trim();
      if (!raw) return false;
      try { const v = JSON.parse(raw); if (v && typeof v === "object") parsed = v; } catch (_) {}
      if (!parsed) return matchesText(raw);
    } else return false;
    const walk = (v, depth) => {
      if (v == null || depth > 6) return false;
      if (typeof v === "string") return matchesText(v);
      if (Array.isArray(v)) return v.some((x) => walk(x, depth + 1));
      if (typeof v === "object") {
        for (const k of Object.keys(v)) if (walk(v[k], depth + 1)) return true;
      }
      return false;
    };
    return walk(parsed, 0);
  }
  const relayAvailable = () => typeof api.runLLMModel === "function";
  function relayStop() {
    relay.wanted = false;
    try { if (relay.abort) relay.abort.abort(); } catch (_) {}
    if (relay.sleep) { clearTimeout(relay.sleep.timer); relay.sleep.done(); relay.sleep = null; }
    if (relay.slot) relay.slot();
  }
  // the plugin ends: the jobs being run end with it
  function relayEnd() {
    relayStop();
    for (const run of [...relay.runs]) run.stop("relay_stopped");
  }
  function relaySync(roles) {
    relay.roles = roles || [];
    relay.checked = true;
    const want = relayAvailable() && relay.roles.length > 0 && !unloaded;
    if (!want) { relayStop(); return; }
    relay.wanted = true;
    if (!relay.running) relayLoop().catch(recordPluginError);
  }
  // which roles use the host now, from the backend's saved settings
  async function relayRefresh() {
    const read = ++relay.read;
    if (!relayAvailable() || unloaded) { relaySync([]); return; }
    relay.unknown = ""; // a read on its way: a reply meanwhile asks for none
    relay.unknownAt = Date.now();
    const all = await bridge("/v2/settings", { method: "GET" });
    if (read !== relay.read || unloaded) return;
    const told = all.ok && all.json && all.json.relay && all.json.relay.roles;
    const ids = all.ok && all.json && all.json.policy && all.json.policy.relay_roles;
    const was = new Set(relay.roles);
    const roles = [];
    let unread = !told;
    const reached = !!all.status;
    for (const name of new Set([...(ids || Object.keys(told || {})), ...was])) {
      const known = told && typeof told[name] === "boolean";
      unread = unread || !known;
      if (known ? told[name] : was.has(name)) roles.push(name);
    }
    // unread roles are read again: at once when the backend answers anything
    // again (it was unreachable), else at most every 30 s (offlineSeen)
    relay.unknown = !unread ? "" : reached ? "null" : "unreachable";
    relay.unknownAt = Date.now();
    relaySync(roles);
  }
  function relayWait(ms) {
    return new Promise((done) => {
      const s = { done, timer: setTimeout(() => { if (relay.sleep === s) relay.sleep = null; done(); }, ms) };
      relay.sleep = s;
    });
  }
  // the host's answer as text: success, a stream read to its end, or lines
  // run: the job this belongs to (relayRun); ended early, its stream is
  // cancelled and its lock let go, once
  async function relayText(res, run) {
    if (typeof res === "string") return { ok: true, content: res };
    if (!res || typeof res !== "object") return { ok: false, error: "empty_result" };
    if (res.type === "success") return { ok: true, content: String(res.result ?? "") };
    if (res.type === "streaming" && res.result && typeof res.result.getReader === "function") {
      const reader = res.result.getReader();
      let locked = true;
      const release = () => { if (!locked) return; locked = false; try { reader.releaseLock(); } catch (_) {} };
      const cancel = () => {
        let ended;
        try { ended = reader.cancel("relay job ended"); } catch (_) {}
        Promise.resolve(ended).catch(() => {}).then(release);
      };
      if (run.ended) { cancel(); return { ok: false, error: run.ended }; } // the host answered after the job ended
      run.cancel = cancel;
      try {
        let text = "";
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          if (typeof value === "string") text += value; // a piece
          else if (value && typeof value === "object") { const k = Object.keys(value)[0]; if (k !== undefined && typeof value[k] === "string") text = value[k]; } // the text so far
        }
        return { ok: true, content: text };
      } finally {
        run.cancel = null;
        release();
      }
    }
    if (res.type === "multiline" && Array.isArray(res.result)) return { ok: true, content: res.result.map((x) => (Array.isArray(x) ? String(x[1] ?? "") : String(x ?? ""))).join("\n") };
    return { ok: false, error: typeof res.result === "string" ? res.result : String(res.type || "fail") };
  }
  // How long the backend still waits for this job. It tells the time left
  // (remaining_ms); from a backend that does not, the deadline by this
  // device's clock, unless that clock makes no sense of it.
  function relayTimeLeft(job) {
    if (Number.isFinite(job.remaining_ms)) return Math.max(0, job.remaining_ms);
    const left = Date.parse(job.deadline) - Date.now();
    return left > 0 && left < RELAY_LEASE_MS ? left : RELAY_LEASE_MS;
  }
  async function relayAnswer(job, run) {
    try {
      const prompt = String(job.prompt ?? "");
      rememberRelayPrompt(prompt);
      const res = await api.runLLMModel({ mode: job.mode || "otherAx", messages: [{ role: "user", content: prompt }], allowPlugins: job.allow_plugins === true });
      const t = await relayText(res, run);
      return { ok: !!t.ok, content: t.ok ? String(t.content ?? "") : "", error: t.ok ? "" : String(t.error || "fail").slice(0, 500) };
    } catch (e) {
      if (!run.ended) recordPluginError(e);
      return { ok: false, content: "", error: String((e && e.message) || e).slice(0, 500) };
    }
  }
  // One job, for as long as the backend waits for it: past its deadline, or
  // when the plugin ends, its slot is free again whatever the host does.
  // runLLMModel takes no abort signal, so a host request that has not
  // answered yet may go on in the host; a stream it gave is cancelled.
  // target: the backend the job is from, which alone is sent its answer;
  // conns: the connection it came on (relay.conns then)
  async function relayRun(job, target = undefined, conns = relay.conns) {
    const run = { id: job.id, conns, ended: "", cancel: null, stop: null };
    const free = () => {
      if (!relay.runs.delete(run)) return;
      relay.inflight--;
      if (relay.slot) relay.slot();
    };
    const stopped = new Promise((done) => {
      run.stop = (why) => {
        if (run.ended) return;
        run.ended = why;
        if (run.cancel) run.cancel();
        free();
        done({ ok: false, content: "", error: why });
      };
    });
    relay.inflight++;
    relay.runs.add(run);
    const timer = setTimeout(() => run.stop("relay_deadline"), relayTimeLeft(job));
    let out;
    try {
      out = await Promise.race([relayAnswer(job, run), stopped]);
    } finally {
      clearTimeout(timer);
      free();
    }
    if (run.ended === "relay_cancelled") return; // nobody waits for it; the next poll tells that its slot is free
    const r = await bridgeOnce("/host-relay/complete", { method: "POST", body: JSON.stringify({ id: job.id, boot_id: BOOT_ID, ...out }), timeoutMs: unloaded ? 5000 : 15000 }, target);
    if (conns !== relay.conns) return; // says nothing of the connection used now
    offlineSeen("/host-relay/complete", r); // bridgeOnce leaves this out
    // an answer the backend no longer waited for is not a job done, though
    // the request itself succeeds
    if (!r.ok) relay.error = "complete: " + (r.code || r.kind || r.status || "failed");
    else if (r.json && r.json.accepted === false) relay.late++;
    else relay.jobs++;
  }
  // until a running job ends, or the relay is stopped
  function relaySlot() {
    return new Promise((done) => { relay.slot = () => { relay.slot = null; done(); }; });
  }
  async function relayLoop() {
    if (relay.running) return;
    relay.running = true;
    let fails = 0, lastConns = relay.conns;
    try {
      while (relay.wanted && !unloaded) {
        // the connection this round is for: its poll, the job it gives and that
        // job's answer stay with this backend when another one is saved meanwhile
        const conns = relay.conns;
        if (conns !== lastConns) { fails = 0; lastConns = conns; } // those were the earlier connection's
        const target = await conn();
        if (conns !== relay.conns || !relay.wanted || unloaded) continue;
        // the poll tells the jobs being run. With every slot taken it asks for
        // none (one more would wait here while the backend's time for it
        // runs): the backend sees that the plugin is there, and tells of the
        // jobs it no longer waits for
        const full = relay.inflight >= RELAY_SLOTS;
        const own = [...relay.runs].filter((run) => run.conns === conns).map((run) => run.id);
        // a 2.0 backend does not read ?running= and would lease one more job to
        // a full plugin, lost when that poll is ended: a slot is waited for. So
        // would a 2.1 one while jobs of an earlier connection, which it is not
        // told of, take some of the slots
        if (full && (!relay.runningAware || own.length < relay.inflight)) { await relaySlot(); continue; }
        const ac = typeof AbortController === "function" ? new AbortController() : null;
        relay.abort = ac;
        // the backend holds a poll up to 20 s (3 s when full), then answers 204
        const init = { method: "POST", body: JSON.stringify({ boot_id: BOOT_ID }), timeoutMs: 30000, abort: ac ? ac.signal : undefined };
        const asked = bridgeOnce("/host-relay/poll?running=" + encodeURIComponent(own.join(",")), init, target);
        const r = await (full ? Promise.race([asked, relaySlot()]) : asked);
        relay.abort = null;
        if (full) relay.slot = null;
        if (!r) { if (ac) ac.abort(); continue; } // a slot is free: a job is asked for now
        const over = r.ok && r.json && Array.isArray(r.json.cancelled_ids) ? r.json.cancelled_ids : null;
        const job = r.ok && r.status === 200 && r.json && r.json.id ? r.json : null;
        if (conns === relay.conns) {
          offlineSeen("/host-relay/poll", r, init); // bridgeOnce leaves this out
          // only 2.1 tells cancelled jobs and a job's remaining_ms
          if (over) relay.runningAware = true;
          else if (job) relay.runningAware = Number.isFinite(job.remaining_ms);
        }
        if (over && conns === relay.conns) {
          for (const run of [...relay.runs]) if (run.conns === conns && over.includes(run.id)) run.stop("relay_cancelled");
          fails = 0; relay.error = "";
          continue;
        }
        // an older backend gives a job to a full plugin too: it waits for a slot
        while (job && conns === relay.conns && relay.wanted && !unloaded && relay.inflight >= RELAY_SLOTS) await relaySlot();
        const stale = conns !== relay.conns; // an answer from the connection used before says nothing of the one used now
        // claimed as the loop stopped or the connection changed: answered at
        // once to the backend it is from, not left to time out
        if (job && (stale || !relay.wanted || unloaded)) bridgeOnce("/host-relay/complete", { method: "POST", body: JSON.stringify({ id: job.id, boot_id: BOOT_ID, ok: false, content: "", error: "relay_stopped" }), timeoutMs: 5000 }, target);
        if (stale) { fails = 0; continue; }
        if (!relay.wanted || unloaded) break;
        // a job, or 204 after the idle wait; any other answer waits before asking again
        if (r.ok && (job || r.status === 204)) {
          fails = 0; relay.error = "";
          if (job) relayRun(job, target, conns).catch(recordPluginError); // the next poll goes at once
          continue;
        }
        fails++;
        relay.error = r.code || r.kind || String(r.status || "unexpected_answer");
        await relayWait(r.code === "host_relay_token_required" ? 30000 : Math.min(60000, 2000 * Math.pow(2, Math.min(fails, 5))));
      }
    } finally {
      relay.running = false;
      relay.abort = null;
    }
  }

  await restoreCacheMonitor();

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

  // ---- hooks ----

  const onInput = async (content) => {
    const c = await coords();
    await record("input", { coords: c, content: textField(content, await captureText()) });
    return content;
  };

  // The backend chooses the memory of this request (step 7); it goes in as
  // one system message before the latest user message. Without an answer
  // (backend down, timeout, nothing chosen) the request goes on unchanged.
  // The backend's memory text opens with its title and the fingerprint of
  // the text after it; a request handed back to the hook again (the host
  // copies it across the sandbox) keeps one, not two. A message whose
  // fingerprint does not match is not this plugin's and is never taken out.
  const BLOCK_TITLE = "[Archive Center: records of earlier turns of this story | ";
  const GUIDE_TITLE = "[Archive Center: narrative guide | "; // the backend's narrative guide (E03)
  // 2.2: what goes out as text has the same first line every turn (a cache
  // plugin tells a card by its first line): the title without the
  // fingerprint. Such a message is this plugin's only when its body is one of
  // the last delivered here; the same words over another body are not.
  const stableTitle = (title) => title.slice(0, -3) + "]";
  // the part a PDF leaves out goes as text under a first line of its own, so
  // two of this plugin's messages never open alike
  const RETAINED_TITLE = "[Archive Center: records of earlier turns of this story (protected)]";
  const STABLE_TITLES = [stableTitle(BLOCK_TITLE), stableTitle(GUIDE_TITLE), RETAINED_TITLE];
  const EMPTY_PDF = "<pm-pdf>\n\n</pm-pdf>";
  // chat: what was last delivered in it, the last used last. A body
  // fingerprint for a text under a stable first line, "| " before it for one
  // that went with its fingerprint (a PDF's), EMPTY_PDF for the empty wrapper
  // (for a user message, isDelivered); a system message is known by the last
  // 64 bodies of any chat
  const recentDelivered = new Map(), recentBodies = new Set();
  const RECENT_DELIVERED_CHATS = 16, RECENT_DELIVERED_MAX = 16, RECENT_BODIES_MAX = 64;
  function rememberBody(h) {
    recentBodies.delete(h);
    recentBodies.add(h);
    if (recentBodies.size > RECENT_BODIES_MAX) recentBodies.delete(recentBodies.values().next().value);
  }
  function rememberDelivered(chat, key) {
    const own = recentDelivered.get(chat) || new Set();
    recentDelivered.delete(chat);
    recentDelivered.set(chat, own);
    own.delete(key);
    own.add(key);
    if (own.size > RECENT_DELIVERED_MAX) own.delete(own.values().next().value);
    if (recentDelivered.size > RECENT_DELIVERED_CHATS) recentDelivered.delete(recentDelivered.keys().next().value);
  }
  const wasDelivered = (key, chat) => (chat === undefined ? recentBodies.has(key) : !!recentDelivered.get(chat)?.has(key));
  // a text of the backend as it goes out in this chat; kept: the part that
  // stays text beside a PDF. The empty wrapper has no fingerprint: it is kept
  // for the chat only when it goes out as a user message, else the user's own
  // would be taken for it
  function deliveredText(text, chat, kept, role) {
    if (text === EMPTY_PDF) { if (role === "user") rememberDelivered(chat, EMPTY_PDF); return text; }
    const h = deliveredFingerprint(text);
    if (typeof h !== "string") return text;
    const nl = text.indexOf("\n");
    const title = [BLOCK_TITLE, GUIDE_TITLE].find((t) => text.startsWith(t));
    if (!title || text.slice(0, nl + 1).match(PDF_TOKEN)) { rememberDelivered(chat, "| " + h); return text; } // the marker finds its PDF
    rememberDelivered(chat, h);
    rememberBody(h);
    return (kept ? RETAINED_TITLE : stableTitle(title)) + text.slice(nl);
  }
  const pdfRequests = new Map();
  // a marked request whose body never came (the request failed or went
  // another way) is not kept: entries end after 10 minutes (let go when one
  // is kept or looked up), at most 32 kept; the last applied one too
  const PDF_REQUEST_TTL_MS = 10 * 60 * 1000;
  const PDF_REQUEST_MAX = 32;
  function prunePdfRequests(now) {
    for (const [k, v] of pdfRequests) if (!(now - v.at <= PDF_REQUEST_TTL_MS)) pdfRequests.delete(k);
    if (lastAppliedPDF && !(now - lastAppliedPDF.at <= PDF_REQUEST_TTL_MS)) lastAppliedPDF = null;
  }
  function keepPDFRequest(id, value) {
    const now = Date.now();
    prunePdfRequests(now);
    pdfRequests.set(id, { ...value, at: now });
    while (pdfRequests.size > PDF_REQUEST_MAX) pdfRequests.delete(pdfRequests.keys().next().value);
  }
  let lastAppliedPDF = null;
  let pdfSequence = 0;
  let pdfHook = null;
  const PDF_TOKEN = /(\[Archive Center: records of earlier turns of this story \| [0-9a-f]{16}) \| ac2-pdf:([a-z0-9-]+)(\]\n)/g;
  const deliveryText = (text) => text.replace(/[\u200B\u200C\u2060\uFEFF\u00AD]/g, "");
  // A user message (the 2.2 opt-in, or a cache plugin after this one made it
  // one) is this plugin's only when it went out in this very chat: the user
  // may have pasted such a text. Without a chat no user message is, and never
  // one the host marks as its chat's (removable) or that is one of the user's
  // own texts (own: the host's rows): this plugin's are neither.
  function isDelivered(m, chat, own) {
    if (!m || typeof m.content !== "string") return false;
    if (m.role === "system") return deliveredFingerprint(m.content);
    if (m.role !== "user" || chat === undefined || m.removable === true) return false;
    const h = deliveredFingerprint(m.content, chat);
    if (!h) return false;
    const text = deliveryText(m.content).trim();
    return (own || []).some((t) => deliveryText(t).trim() === text) ? false : h;
  }
  // the user messages of the request's last user turn (after the reply before
  // it; an assistant prefill at the end does not end it), without this
  // plugin's own
  function turnUsers(messages, chat, own) {
    const user = (m) => !!m && m.role === "user" && !isDelivered(m, chat, own);
    let i = messages.length - 1;
    while (i >= 0 && !user(messages[i])) i--;
    const turn = [];
    for (; i >= 0 && !(messages[i] && messages[i].role === "assistant"); i--) if (user(messages[i])) turn.unshift(i);
    return turn;
  }
  // where this turn's input is (-1: no user message). Only in the last user
  // turn: the message that is the host's own row (hostInput), else one that
  // holds it, else the last the host marks as a chat message (removable; one
  // put in by a preset or another plugin is not), else the last
  function inputAt(messages, hostInput, chat, rows) {
    const turn = turnUsers(messages, chat, rows).reverse();
    const own = typeof hostInput === "string" ? deliveryText(hostInput).trim() : "";
    const text = (i) => (typeof messages[i].content === "string" ? deliveryText(messages[i].content) : "");
    return (own ? turn.find((i) => text(i).trim() === own) ?? turn.find((i) => text(i).includes(own)) : undefined)
      ?? turn.find((i) => messages[i].removable === true) ?? turn[0] ?? -1;
  }
  // A host regex may put invisible characters into the message: they are
  // ignored in its title line and wrapper, while the text after the title is
  // checked as it is first (it may hold invisible characters of its own) and
  // only then without them.
  // With a chat (a user message) only what went out in it, in that form, is
  // this plugin's; without one a true fingerprint is enough.
  function deliveredFingerprint(text, chat) {
    if (deliveryText(text) === EMPTY_PDF) return chat === undefined || wasDelivered(EMPTY_PDF, chat);
    const open = text.indexOf("\n"), close = text.lastIndexOf("\n");
    if (open >= 0 && close > open && deliveryText(text.slice(0, open)) === "<pm-pdf>" && deliveryText(text.slice(close + 1)) === "</pm-pdf>") text = text.slice(open + 1, close);
    const nl = text.indexOf("\n");
    if (nl < 0) return false;
    const header = deliveryText(text.slice(0, nl));
    if (STABLE_TITLES.includes(header)) {
      const own = [text.slice(nl + 1), deliveryText(text.slice(nl + 1))].map((s) => fingerprint(s).h).find((h) => wasDelivered(h, chat));
      return own || false;
    }
    const title = header.startsWith(BLOCK_TITLE) ? BLOCK_TITLE : header.startsWith(GUIDE_TITLE) ? GUIDE_TITLE : "";
    if (!title || !header.endsWith("]")) return false;
    // its fingerprint (truthy) when it is this plugin's message
    const h = header.slice(title.length, -1).replace(/ \| ac2-pdf:[a-z0-9-]+$/, "");
    const body = text.slice(nl + 1);
    if (chat !== undefined && !wasDelivered("| " + h, chat)) return false;
    if (fingerprint(body).h === h) return h;
    return fingerprint(deliveryText(body)).h === h ? h : false;
  }

  // Only the provider body exposes the final parts (Google, or OpenAI-compatible
  // for llm_gateway_pdf). The header token
  // correlates it without using a chat/turn identity or the latest request.
  const PDF_ROUTES = new Set(["gemini_base", "gemini_base_stream", "openai_basic", "openai_streaming"]);
  // The provider each chat's last main request went to, by the tag of its body
  // (none = not known). The hook has no request ID: a body or a usage is a
  // main request's only while no other request of the host is on its way.
  // awaitingOutputByChat: the chat's main requests whose output did not come,
  // the oldest first; one sent meanwhile is a retry, maybe to another model, so
  // the provider is not told for it. open: the requests that went and whose
  // answer did not come yet, two of one chat too. An answer ends one of them.
  // afterEnded: its afterRequest came (a stream may have none), its output not yet. A
  // request whose end is never told (a failed or stopped one) is let go after
  // 3 minutes.
  const PROVIDER_TAGS = { anthropic: "claude", gemini: "gemini", openai: "openai" };
  const tagProvider = (type) => PROVIDER_TAGS[String(type).split("_")[0]] || "";
  const HOST_REQUEST_MS = 3 * 60 * 1000;
  const PROVIDER_CHATS = 16;
  const hostBody = { providerByChat: new Map(), awaitingOutputByChat: new Map(), open: [],
    get mainInflight() { return this.open.filter((r) => !r.aux).length; },
    get auxInflight() { return this.open.filter((r) => r.aux).length; },
    // the one chat with a main request on its way ("" = none, or several)
    get activeChat() { const chats = new Set(this.open.filter((r) => !r.aux).map((r) => r.sent.chat)); return chats.size === 1 ? [...chats][0] : ""; } };
  // the chat used last kept last; tells the chat let go for it
  function keepOfChat(map, chat, value) {
    map.delete(chat);
    map.set(chat, value);
    if (map.size <= PROVIDER_CHATS) return undefined;
    const oldest = map.keys().next().value;
    map.delete(oldest);
    return oldest;
  }
  function hostOverlaps() {
    const now = Date.now();
    hostBody.open = hostBody.open.filter((r) => now - r.at <= HOST_REQUEST_MS);
    for (const [chat, waited] of hostBody.awaitingOutputByChat) {
      const left = waited.filter((r) => now - r.at <= HOST_REQUEST_MS);
      if (left.length === waited.length) continue;
      hostBody.providerByChat.delete(chat); // how the one let go ended is not known
      if (left.length) hostBody.awaitingOutputByChat.set(chat, left);
      else hostBody.awaitingOutputByChat.delete(chat);
    }
    return hostBody.auxInflight > 0 || hostBody.mainInflight > 1;
  }
  function hostRequestGoes(type, sent) {
    hostOverlaps(); // one let go in time does not compete with this one
    const aux = !isMainType(type);
    // the chat's request before it may still be on its way: it stays, so
    // neither's body or answer is taken for the other's
    const request = { aux, type: requestType(type), sent, at: Date.now(), bodySeen: false, afterEnded: false };
    hostBody.open.push(request);
    if (!aux && sent.chat) {
      const list = [...(hostBody.awaitingOutputByChat.get(sent.chat) || []), request];
      const gone = keepOfChat(hostBody.awaitingOutputByChat, sent.chat, list);
      if (gone !== undefined) hostBody.providerByChat.delete(gone);
      // the next output may be either's, also when the one before had its afterRequest
      if (list.length > 1) for (const r of list) r.sent.mixed = true;
    }
    if (hostOverlaps()) for (const r of hostBody.open) r.sent.mixed = true; // no usage is told as theirs
  }
  // an answer came: chat is the output's, undefined when it is not told (an
  // afterRequest). It ends one request; a main one whose chat is not told only
  // when it is the only one, and its output is still waited for
  function hostRequestEnds(aux, type, chat) {
    const mains = hostBody.open.filter((r) => !r.aux);
    const ended = aux ? hostBody.open.find((r) => r.aux && r.type === type)
      : chat != null ? mains.filter((r) => r.sent.chat === String(chat)).pop() : mains.length === 1 ? mains[0] : undefined;
    if (!ended) return;
    if (!aux && chat == null) ended.afterEnded = true;
    hostBody.open = hostBody.open.filter((r) => r !== ended);
  }
  // a chat's main request ended with an output (chat not told: the only one
  // waited for): its provider holds for the next one, if its body was seen.
  // It is the newest one if its body was seen and no afterRequest came (a
  // streamed reply; a script's own call before it ended in afterRequest and has
  // no output), else the newest one whose afterRequest came, else the newest: a
  // stopped or failed one has neither event, so it stays the oldest and is let
  // go in time. That very request ends, no other of the chat, and is given
  // back. ambiguous: the newest one was taken while one whose afterRequest came
  // still waited, so the output may be that one's: neither usage nor provider is
  // told of it. Null: none was waited for
  function hostOutputCame(chat) {
    const waited = hostBody.awaitingOutputByChat;
    const key = chat != null ? String(chat) : waited.size === 1 ? waited.keys().next().value : undefined;
    const list = waited.get(key) || [];
    const last = list[list.length - 1];
    const request = last && !last.afterEnded && last.bodySeen ? last
      : list.filter((r) => r.afterEnded).pop() || last;
    if (!request) return null;
    const competing = request === last && !last.afterEnded && last.bodySeen && list.some((r) => r !== request && r.afterEnded);
    if (competing) {
      request.sent.mixed = true;
      // the output may be the earlier one's, `request` still on its way for its
      // own 3 minutes: the one left waiting is kept as long, once only (else
      // later turns would keep it for ever)
      const other = list.filter((r) => r !== request && r.afterEnded && !r.stretched).pop();
      if (other && request.at > other.at) { other.at = request.at; other.stretched = true; }
    }
    const left = list.filter((r) => r !== request);
    if (left.length) waited.set(key, left);
    else waited.delete(key);
    hostBody.open = hostBody.open.filter((r) => r !== request);
    if (competing || !request.bodySeen) hostBody.providerByChat.delete(key);
    return { request, ambiguous: competing };
  }
  function seeBody(type) {
    const overlaps = hostOverlaps() || !!relay.inflight, provider = tagProvider(type);
    const mains = hostBody.open.filter((r) => !r.aux), waiting = mains.filter((r) => !r.bodySeen);
    if (overlaps || waiting.length !== 1) { // whose body it is, is not known
      // so none's counts as seen. It may be the main one's: another provider
      // than the one seen before makes that one doubtful
      for (const r of mains) if (hostBody.providerByChat.get(r.sent.chat) !== provider) hostBody.providerByChat.delete(r.sent.chat);
      return null;
    }
    waiting[0].bodySeen = true;
    const sent = waiting[0].sent;
    // while another request of the chat is waited for, the next output may be its
    const waited = sent.chat ? hostBody.awaitingOutputByChat.get(sent.chat) : null;
    if (provider && sent.chat && !(waited && waited.length > 1)) keepOfChat(hostBody.providerByChat, sent.chat, provider);
    else hostBody.providerByChat.delete(sent.chat);
    return sent;
  }
  // 2.2: which part of the request as it really went differs from the chat's
  // request before it. Only read: the body is neither changed nor kept, each
  // region (a message, or its piece) leaves its part, the size up to it and
  // the fingerprint of all of it so far, in memory, at most 256 of them, for
  // the last 16 chats. Any other route is not looked into.
  const WIRE_ROUTES = new Set(["anthropic_http", "anthropic_streaming", "openai_basic", "openai_streaming", "openai_response_api", "openai_response_api_streaming", "gemini_base", "gemini_base_stream"]);
  const WIRE_CHATS = 16;
  const WIRE_MARKS = 256;
  const wires = new Map(); // chat: { provider, marks: [{ at, kind, sum, h }], total, diff }
  // of a longer request: the first 64 regions, the last 128 and some between
  function wireMarks(rows) {
    if (rows.length <= WIRE_MARKS) return rows;
    const end = rows.length - 128, step = Math.ceil((end - 64) / 64);
    return rows.filter((r, i) => i < 64 || i >= end || (i - 64) % step === 0);
  }
  const OWN_OPENING = /^\s*(<pm-pdf>\s*)?\[Archive Center: (records of earlier turns of this story|narrative guide)/;
  function wireRows(value, texts) {
    const part = (p) => (typeof p === "string" ? p : p && typeof p.text === "string" ? p.text : JSON.stringify(p) || "");
    const textOf = (v) => (v == null ? "" : Array.isArray(v) ? v.map(part).join("\n") : part(v));
    const messages = [];
    const head = value.system ?? value.instructions ?? (value.systemInstruction ?? value.system_instruction)?.parts;
    if (head != null) messages.push({ role: "system", text: textOf(head) });
    const list = [value.messages, value.contents, value.input].find((x) => Array.isArray(x)) || (typeof value.input === "string" ? [{ role: "user", content: value.input }] : []);
    for (const m of list) if (m) messages.push({ role: String(m.role || m.type || ""), text: textOf(m.content ?? m.parts ?? m) });
    // a message as [is it this plugin's, text] pieces: the host may join them
    for (const m of messages) {
      m.pieces = OWN_OPENING.test(m.text) && !texts.some((t) => m.text.includes(t)) ? [[true, m.text]] : [[false, m.text]];
      for (const t of texts) if (t) m.pieces = m.pieces.flatMap(([own, s]) => {
        const i = own ? -1 : s.indexOf(t);
        return i < 0 ? [[own, s]] : [[false, s.slice(0, i)], [true, t], [false, s.slice(i + t.length)]];
      });
      m.pieces = m.pieces.filter(([, s]) => s.trim());
    }
    let leading = 0;
    while (leading < messages.length && /^(system|developer)$/.test(messages[leading].role)) leading++;
    let input = messages.length - 1;
    while (input >= leading && !(messages[input].role === "user" && messages[input].pieces.some(([own]) => !own))) input--;
    if (input < leading) input = messages.length;
    let sum = 0, h = "";
    return messages.flatMap((m, i) => m.pieces.map(([own, s]) => ({
      kind: own ? "ac2_memory" : i < leading ? "leading_system" : i < input ? "history_prefix" : "tail_or_input",
      sum: sum += utf8Bytes(s), h: h = fingerprint(h + "\n" + m.role + "\n" + s).h }))).map((r, at) => ({ at, ...r }));
  }
  function seeWire(body, type, sent, texts) {
    if (!WIRE_ROUTES.has(type) || !sent.chat) return;
    const value = typeof body === "string" ? JSON.parse(body) : body;
    if (!value || typeof value !== "object") return;
    const rows = wireRows(value, texts), provider = tagProvider(type);
    if (!rows.length) return;
    const total = rows[rows.length - 1].sum;
    const before = wires.get(sent.chat);
    let diff = null;
    if (before && before.provider === provider) {
      // the last kept place up to which the two are the same
      let i = 0;
      while (i < before.marks.length && rows[before.marks[i].at]?.h === before.marks[i].h) i++;
      const last = before.marks[i - 1];
      // the part the request before had where the two differ
      const at = before.marks[i] || rows[last ? last.at + 1 : 0];
      diff = { prefix_pct: total && last ? Math.round((1000 * last.sum) / total) / 10 : 0, first_diff_region: at ? at.kind : "", total_bytes: total, prev_bytes: before.total, provider };
    }
    wires.delete(sent.chat);
    wires.set(sent.chat, { provider, marks: wireMarks(rows), total, diff });
    if (wires.size > WIRE_CHATS) wires.delete(wires.keys().next().value);
  }
  // the PDF kept for a marker, null when there is none: such a marker may be
  // anyone's words and is never touched. Waiting or applied last (kept for a
  // raw retry), it is its own chat's only: with requests of another chat, of
  // several or of none on their way the marker has none either.
  function issuedPDF(id, activeChat) {
    if (!activeChat) return null;
    const pending = pdfRequests.get(id);
    if (pending) return pending.chat === activeChat ? pending : null;
    return lastAppliedPDF && lastAppliedPDF.id === id && lastAppliedPDF.chat === activeChat ? lastAppliedPDF.transport : null;
  }
  function onPDFBody(body, type) {
    if (String(type).startsWith("meta_")) {
      if (type === "meta_gemini" || type === "meta_gemini_stream") try { seeMetaUsage(body); } catch (e) { recordPluginError(e); }
      return body;
    }
    const sent = seeBody(String(type));
    // whose answer comes next: only this main request's own usage is read
    cacheMon.meta = sent && cacheMon.on && (type === "gemini_base" || type === "gemini_base_stream") ? { request: sent, delivery: cacheMon.sent && cacheMon.sent.request === sent ? cacheMon.sent.id : 0, usage: {} } : null;
    // the wire is read as it goes out, with the PDF in it
    const texts = sent ? [...sent.texts] : [];
    const out = withPDF(body, type, sent, texts);
    if (sent) try { seeWire(out, type, sent, texts); } catch (e) { recordPluginError(e); }
    return out;
  }
  // is the text in one of the body's texts. Only read; a body that cannot be
  // read holds none
  function bodyHoldsText(body, needle) {
    try {
      if (typeof body === "string") return body.includes(needle) || bodyHoldsText(JSON.parse(body), needle);
      const seen = new WeakSet(), left = [body];
      while (left.length) {
        const v = left.pop();
        if (typeof v === "string") { if (v.includes(needle)) return true; continue; }
        if (!v || typeof v !== "object" || ArrayBuffer.isView(v) || seen.has(v)) continue;
        seen.add(v);
        for (const key of Object.keys(v)) left.push(v[key]);
      }
    } catch (_) {}
    return false;
  }
  // the body with each marked text replaced by its PDF, or the very same body
  // when there is none; what is put in is added to texts
  function withPDF(body, type, sent, texts) {
    if (!PDF_ROUTES.has(type)) { // left exactly as it is
      // no PDF will be asked for, if this is the marked request's own body and
      // not one of another request
      const transport = sent && sent.pdf ? pdfRequests.get(sent.pdf) : null;
      if (transport && bodyHoldsText(body, transport.markedText)) pdfRequests.delete(sent.pdf);
      return body;
    }
    let value;
    try { value = JSON.parse(typeof body === "string" ? body : JSON.stringify(body)); }
    catch (_) { console.warn("[AC2] PDF body decode failed; text retained"); return body; }
    if (!value || typeof value !== "object") return body;
    const fields = [];
    const parts = (owner) => {
      if (!owner) return;
      if (typeof owner.parts === "string") fields.push([owner, "parts"]);
      else if (Array.isArray(owner.parts)) for (const part of owner.parts) if (part && typeof part.text === "string") fields.push([part, "text"]);
    };
    parts(value.systemInstruction);
    const contents = Array.isArray(value.contents) ? value.contents : [];
    for (const content of contents) parts(content);
    // E11 the OpenAI-compatible form (AC1's LLM Gateway PDF): messages whose
    // content is a text or a list of parts
    const messages = Array.isArray(value.messages) ? value.messages : [];
    for (const m of messages) {
      if (!m) continue;
      if (typeof m.content === "string") fields.push([m, "content"]);
      else if (Array.isArray(m.content)) for (const part of m.content) if (part && typeof part.text === "string") fields.push([part, "text"]);
    }
    const ids = new Set();
    const allFields = [];
    const collect = (node) => {
      if (!node || typeof node !== "object") return;
      for (const key of Object.keys(node)) {
        if (typeof node[key] === "string") {
          allFields.push([node, key]);
          for (const match of node[key].matchAll(PDF_TOKEN)) ids.add(match[2]);
        } else collect(node[key]);
      }
    };
    collect(value);
    prunePdfRequests(Date.now());
    // all looked up first: applying one takes the place of the last applied
    const activeChat = hostBody.activeChat;
    // and only with its whole marked text there: the token alone is just words
    const issued = [...ids].map((id) => [id, issuedPDF(id, activeChat)])
      .filter(([, transport]) => transport && allFields.some(([owner, key]) => owner[key].includes(transport.markedText)));
    if (!issued.length) return body; // nothing of this plugin's: the host's own value
    const geminiRoute = type === "gemini_base" || type === "gemini_base_stream";
    const openaiRoute = type === "openai_basic" || type === "openai_streaming";
    for (const [id, transport] of issued) {
      pdfRequests.delete(id);
      const openai = transport.mode === "llm_gateway_pdf";
      const route = openai ? openaiRoute : geminiRoute;
      // the current user message, not one that holds only this plugin's texts
      const own = [transport.markedText, ...transport.texts].filter(Boolean);
      const ownOnly = (c) => {
        const held = openai ? c.content : c.parts, list = Array.isArray(held) ? held : [{ text: held }];
        return list.length > 0 && list.every((p) => {
          if (!p || typeof p.text !== "string" || !p.text.trim()) return false;
          return !!isDelivered({ role: "user", content: p.text }, transport.chat) || !own.reduce((s, t) => s.split(t).join(""), p.text).trim();
        });
      };
      const users = [...(openai ? messages : contents)].reverse().filter((c) => c && c.role === "user");
      const user = users.find((c) => !ownOnly(c)) || users[0];
      texts.push(transport.text); // where the text stays
      if (!route || !user) {
        console.warn("[AC2] PDF text retained:", !route ? "unsupported route" : "current user absent");
        for (const [owner, key] of allFields) owner[key] = owner[key].split(transport.markedText).join(transport.text);
        continue;
      }
      let found = false;
      const cleared = new Set();
      for (const [owner, key] of fields) {
        if (owner[key].includes(transport.markedText)) { owner[key] = owner[key].split(transport.markedText).join(""); found = true; if (!owner[key].trim()) cleared.add(owner); }
      }
      // a user message that held only the memory (2.2 opt-in) goes with it
      for (const [list, key] of [[contents, "parts"], [messages, "content"]]) for (let i = list.length - 1; i >= 0; i--) {
        const m = list[i];
        if (m && m !== user && m.role === "user" && (cleared.has(m) || Array.isArray(m[key]) && m[key].length && m[key].every((p) => cleared.has(p)))) list.splice(i, 1);
      }
      if (!found) {
        console.warn("[AC2] PDF text retained: selected text absent");
        for (const [owner, key] of allFields) owner[key] = owner[key].split(transport.markedText).join(transport.text);
        continue;
      }
      if (openai) {
        const fileData = "data:application/pdf;base64," + transport.pdf_base64;
        if (typeof user.content === "string") user.content = [{ type: "text", text: user.content }];
        if (!Array.isArray(user.content)) user.content = [];
        user.content = user.content.filter((p) => !(p && p.type === "file" && p.file && p.file.file_data === fileData));
        user.content.push({ type: "file", file: { filename: "archive-center-memory.pdf", file_data: fileData } });
      } else {
        if (typeof user.parts === "string") user.parts = [{ text: user.parts }];
        if (!Array.isArray(user.parts)) user.parts = [];
        user.parts = user.parts.filter((p) => !(p && p.inlineData && p.inlineData.mimeType === "application/pdf" && p.inlineData.data === transport.pdf_base64));
        user.parts.push({ inlineData: { mimeType: "application/pdf", data: transport.pdf_base64 } });
      }
      texts.push(JSON.stringify((openai ? user.content : user.parts).at(-1)));
      // Body callbacks have no request ID. Keep only the last applied exact
      // marker for raw-body retries, independently of completed-turn identity.
      lastAppliedPDF = { id, chat: transport.chat, transport, at: Date.now() };
      console.info("[AC2] PDF transport", { mode: transport.mode, status: "applied", page_count: transport.page_count, pdf_bytes: transport.pdf_bytes, pdf_sha256: transport.pdf_sha256 });
    }
    return typeof body === "string" ? JSON.stringify(value) : value;
  }

  // The unsent observations up to ev, as one batch within the send limits
  // (null when ev was sent already or they do not fit one batch).
  function unsentThrough(ev) {
    const at = ev ? queue.findIndex((e) => eventId(e) === eventId(ev)) : -1;
    if (at < 0 || at >= BATCH_EVENTS) return null;
    const events = queue.slice(0, at + 1);
    const batch = { contract: CONTRACT, plugin_version: PLUGIN_VERSION, ...bootOf(events), dropped_before: 0, events: [] };
    let bytes = utf8Bytes(JSON.stringify(batch)); // the batch around the events, as flush counts it
    for (let i = 0; i < events.length; i++) {
      bytes += utf8Bytes(JSON.stringify(events[i])) + (i ? 1 : 0);
      if (bytes > BATCH_BYTES) return null;
    }
    batch.events = events;
    return batch;
  }
  // 2.0 M-34: what a memory request carries. When the unsent events up to ev
  // do not fit one batch, the oldest that fit go as the backlog and ev alone
  // as the current batch; the rest stay in the outbox, unacknowledged, for
  // /observe.
  function carriedWith(ev) {
    const all = unsentThrough(ev);
    const at = all || !ev ? -1 : queue.findIndex((e) => eventId(e) === eventId(ev));
    if (at < 0) return { observation: all, current: null };
    const head = (events) => ({ contract: CONTRACT, plugin_version: PLUGIN_VERSION, ...bootOf(events), dropped_before: 0, events });
    const backlog = [];
    let bytes = utf8Bytes(JSON.stringify({ ...head([]), active_boot_id: BOOT_ID })); // the batch around them, at most
    for (let i = 0; i < at && backlog.length < BATCH_EVENTS; i++) {
      bytes += eventBytes(queue[i]) + (i ? 1 : 0);
      if (bytes > BATCH_BYTES) break;
      backlog.push(queue[i]);
    }
    const alone = utf8Bytes(JSON.stringify(head([queue[at]]))) <= BATCH_BYTES;
    return { observation: backlog.length ? head(backlog) : null, current: alone ? head([queue[at]]) : null };
  }

  // The anchor marker the backend places memory after (its setting, told
  // with each delivery and by the budget tab); each message is sent as
  // whether it holds it, never as text (anchorNowSync, keepAnchor). Until told
  // once no message is marked and the backend's fallback applies.

  // each chat's last few input improvements applied here, newest last:
  // { from, to, result, at, back } (the improved message's place counted
  // from the request's start and from its end: a resent request keeps one
  // of them when messages are put at its start, by a request trigger, or at
  // its end, by a later plugin); for the last 50 chats a main request went
  // for (as the backend keeps its answers)
  const chatRewrites = new Map();
  // 2.0 M-104: as the backend reads the request type (ingest.MainRequestType):
  // missing, null, "" and "model" are the main model; any other value,
  // a non-string too, is an auxiliary request (sent as a string, so JSON
  // never turns it into null: NaN, a function)
  const isMainType = (t) => t == null || t === "" || t === "model";
  const requestType = (t) => (t == null ? null : typeof t === "string" ? t : "non_string:" + typeof t);
  // one cache point moved as the backend chose, on copies: the host's own
  // messages stay as they are, and a request that is not as told (a user
  // message's cache point, to a reply with none, both with text) is left alone:
  // the very same list comes back
  function shiftCachePoint(messages, shift) {
    const from = shift && messages[shift.from], to = shift && messages[shift.to];
    const other = (m) => m.cache_control || m.isCache;
    const hasText = (m) => typeof m.content === "string" && m.content.trim().length > 0;
    if (!from || from.role !== "user" || !hasText(from) || !from.cachePoint || other(from)) return messages;
    if (!to || to.role !== "assistant" || !hasText(to) || to.cachePoint || other(to)) return messages;
    const out = messages.slice();
    const { cachePoint, ...rest } = from;
    out[shift.from] = rest;
    out[shift.to] = { ...to, cachePoint: true };
    return out;
  }
  // where a reply prefill begins (the first assistant message after the last
  // user message, as the backend's PrefillStart); the end when there is none
  function prefillStart(messages) {
    let user = messages.length - 1;
    while (user >= 0 && !(messages[user] && messages[user].role === "user")) user--;
    const at = user < 0 ? -1 : messages.findIndex((m, i) => i > user && !!m && m.role === "assistant");
    return at < 0 ? messages.length : at;
  }
  // held: this plugin's input improvement the handed-back request holds,
  // with the message as it was before it ({ at, text, tag, entry });
  // hostInput: the host's own row of this turn (2.0 M-34)
  // sent: told the chat, the texts put in and the marker of the PDF this
  // request holds (onPDFBody)
  async function deliver(messages, chatId, shape, capture, ev, type, handedBack, held, hostInput, sent) {
    if (!Array.isArray(messages) || chatId === null || chatId === undefined) return messages;
    const sequence = ++cacheGuardSequence;
    const anchor = anchorNowSync(); // no await before the observations are carried (carry)
    // what was observed of the host, on the first message (older backends
    // leave these fields unread): nothing is sent that was not seen
    const chatKey = String(chatId);
    const L = cacheMon.byChat.get(chatKey); // this chat's own last answer
    const monitor = cacheMon.on && (!cacheMon.denied || !!cacheMon.latest?.meta);
    const wireDiff = wires.get(chatKey)?.diff;
    sent.chat = chatKey;
    const host = cacheMon.host || sent.host, provider = hostBody.providerByChat.get(chatKey);
    const seen = {
      ...(wireDiff ? { wire_diff: wireDiff } : {}),
      ...(host ? { host } : {}), ...(provider ? { provider } : {}),
      ...(monitor ? { cache_monitor: true } : {}),
      ...(monitor && L && typeof L.prompt === "number" ? { cache_usage: { ...(L.delivery ? { delivery_id: L.delivery } : {}), cached_input_tokens: L.cached ?? null, input_tokens: L.input ?? L.prompt,
        ...Object.fromEntries([["cache_write_tokens", L.cacheWrite], ["cache_write_ttl", L.cacheWriteTTL], ["output_tokens", L.output], ["reported_cost_usd", L.reportedCost], ["response_model", L.model], ["usage_format", L.kind]].filter(([, v]) => v !== undefined)) } } : {}),
    };
    // 2.0 M-17: the request as it was before this plugin's improvement,
    // for the backend to choose from (restored_payload)
    const restored = held ? messages.map((m, j) => (j === held.at ? { ...m, content: held.text } : m)) : null;
    const asked = inputAt(restored || messages, hostInput, chatKey, sent.rows);
    const at = asked < 0 ? messages.length : asked;
    const input = asked >= 0 && typeof (restored || messages)[asked].content === "string" ? (restored || messages)[asked].content : "";
    const wire = (list) => shape.map((m) => ({ ...(list !== messages && m.i === held.at ? fingerprint(held.text) : m.content), role: m.role, ...(capture && list[m.i] && typeof list[m.i].content === "string" ? { text: wellFormed(list[m.i].content) } : {}) }));
    let carried = carriedWith(ev);
    // the backend known to be unreachable: the request goes on at once
    // without memory (its observation stays in the outbox)
    const gate = offlineState();
    let res = null;
    if (gate === "probe") {
      const probe = await bridge("/version", { method: "GET", timeoutMs: OFFLINE_PROBE_MS });
      if (!probe.ok && !probe.status) { offlineWait(); res = { ...probe, offline: true }; }
    } else if (gate === "open") res = { ok: false, kind: "offline", offline: true };
    if (!res) carried = carriable(carried);
    const carriedDone = res ? () => {} : carry([carried.observation, carried.current]);
    if (!res) try { res = await bridge("/memory/inject", {
      method: "POST",
      timeoutMs: INJECT_TIMEOUT_MS,
      // this request's observation goes along, after the older ones still
      // unsent and in their order (the backend stores them in plugin order):
      // the backend applies them before choosing, so the choice reads the
      // chat as it is now
      // with text capture on, each message's text goes along: the backend
      // reads in it whether a recent turn's text reached the request whole
      // (a host regex can cut a reply on the way); it is not stored
      body: JSON.stringify({ chat_id: String(chatId), type: requestType(type) ?? "", input: capture ? wellFormed(input) : "", handed_back: handedBack || [],
        payload: wire(messages), ...(restored ? { restored_payload: wire(restored) } : {}),
        observation: carried.observation, ...(carried.current ? { current_observation: carried.current } : {}),
        ...(capture && typeof hostInput === "string" ? { current_input: wellFormed(hostInput) } : {}),
        // what this version does with an answer (2.2): the backend tells an
        // earlier one, which sends none of this, nothing it would not follow
        plugin_capabilities: { cache_point_shift: true, delivery_role: true, tail_index: true },
        placement_messages: messages.map((m, j) => ({ role: m && m.role, marker: !!anchor && !!m && typeof m.content === "string" && m.content.includes(anchor), cachePoint: m && m.cachePoint, cache_control: m && m.cache_control, isCache: m && m.isCache, ...(m && typeof m.content === "string" && m.content.trim() ? {} : { empty: true }), ...(j ? {} : seen) })) }),
    }); } finally { carriedDone(carriedSettled(res, carried)); }
    // 2.0 M-19: carried observations leave the outbox only when the backend
    // says it stored and applied them; otherwise /observe sends them again
    if (res.ok && res.json) {
      const acked = [];
      for (const [batch, ok] of [[carried.observation, res.json.observation_ack], [carried.current, res.json.current_observation_ack]]) {
        if (batch && ok === true) acked.push(...batch.events);
      }
      if (acked.length) {
        acknowledge(new Set(acked.map(eventId)), !!res.json.resend_text);
        if (deltaReady) keepBases(wireOf(acked, true).made); // they went whole
      }
    }
    // 2.0 M-17: the backend asks for this plugin's improvement taken out
    // before a new plan applies (a replay, reuse, keeps it)
    if (held && res.ok && res.json && res.json.reuse !== true && Array.isArray(res.json.restore_input_rewrites) && res.json.restore_input_rewrites.includes(held.tag)) {
      messages = restored;
      const own = chatRewrites.get(String(chatId));
      if (own) chatRewrites.set(String(chatId), own.filter((r) => r !== held.entry));
    }
    const aux = !isMainType(type);
    if (!aux) cacheMon.quietUntil = Date.now() + 180000;
    if (!aux) cacheMon.sent = res.ok && res.json && res.json.delivery_id > 0 ? { id: res.json.delivery_id, at: Date.now(), chat: chatKey, request: sent } : null;
    // the last main memory request that failed (shown in the status tab;
    // the HUD shows each chat's own), cleared by the next main one that
    // arrives (an auxiliary request's answer tells nothing of it)
    if (!aux) injectFailure = res.ok ? null : { chat: String(chatId), kind: res.kind, status: res.status, offline: !!res.offline, at: new Date().toISOString() };
    hudLink(chatId, res, aux);
    // the main request's cache guard (an estimate of where memory went
    // against the cache points; auxiliary requests have none of their own)
    if (res.ok && res.json && res.json.cache_guard && typeof res.json.cache_guard === "object" && !aux) {
      const chat = String(chatId);
      if ((chatCacheGuards.get(chat)?.sequence ?? 0) < sequence) {
        chatCacheGuards.delete(chat);
        chatCacheGuards.set(chat, { guard: res.json.cache_guard, sequence });
        if (chatCacheGuards.size > 50) chatCacheGuards.delete(chatCacheGuards.keys().next().value);
        cacheMonChanged();
      }
    }
    if (res.ok && res.json && typeof res.json.anchor === "string") keepAnchor(res.json.anchor);
    if (res.ok && res.json && res.json.resend_text) { forgetSent(); deltaBases.clear(); }
    const block = res.ok && res.json && typeof res.json.block === "string" ? res.json.block : "";
    const transport = res.ok && res.json && res.json.transport;
    if (transport) console.info("[AC2] memory transport", {
      mode: transport.mode, status: transport.status, original_sha256: transport.original_sha256,
      pdf_text_sha256: transport.pdf_text_sha256, pdf_sha256: transport.pdf_sha256,
      page_count: transport.page_count, pdf_bytes: transport.pdf_bytes, base64_chars: transport.base64_chars,
      cache_hit: transport.cache_hit,
    });
    // narrative support (E03): the backend's improved input replaces the
    // user's text in this request only (the chat is unchanged), and its guide
    // goes after the memory and, at the strong level, last
    const rw = res.ok && res.json && res.json.input_rewrite;
    const guide = (res.ok && res.json && res.json.guide) || {};
    // only this turn's user messages (after the reply before the last user;
    // trailing assistant prefills do not end the turn) are looked at, the
    // one that is the input itself first; a request handed back already holds
    // the improved text and is left as it is
    if (rw && typeof rw.from === "string" && rw.from && typeof rw.to === "string") {
      // where the host marks its chat messages, no other one is changed
      const users = turnUsers(messages, chatKey, sent.rows), marked = users.some((j) => messages[j].removable === true);
      const turn = users.filter((j) => typeof messages[j].content === "string" && (!marked || j === asked || messages[j].removable === true));
      // 2.0 M-17: the backend's span names the place when it still holds `from`
      const sp = rw.span && typeof rw.span === "object" ? rw.span : null;
      const spanAt = sp && turn.includes(sp.message_index) && Number.isInteger(sp.start_utf16) && messages[sp.message_index].content.slice(sp.start_utf16, sp.start_utf16 + rw.from.length) === rw.from ? sp.message_index : undefined;
      const i = spanAt ?? turn.find((j) => messages[j].content === rw.from) ?? turn.find((j) => j === asked && messages[j].content.includes(rw.from)) ?? [...turn].reverse().find((j) => messages[j].content.includes(rw.from));
      // already applied: the message to change holds `to` (when `to` is a part
      // of `from`, holding `from` is no sign of that). Another message with the
      // same words, a preset's own, tells nothing of it (2.2, M-115).
      const part = !!rw.to && rw.from.includes(rw.to);
      const applied = i !== undefined && deliveryText(messages[i].content).includes(deliveryText(rw.to)) && !(part && messages[i].content.includes(rw.from));
      // without the backend's place, two more signs that `i` is not the input:
      // a message is this plugin's own result, handed back; or it holds `from`
      // with invisible characters put in
      const unsure = spanAt === undefined && (turn.some((j) => !messages[j].content.includes(rw.from) && deliveryText(messages[j].content).includes(deliveryText(rw.from))) ||
        (chatRewrites.get(String(chatId)) || []).some((r) => r.from === rw.from && r.to === rw.to && turn.some((j) => deliveryText(messages[j].content) === deliveryText(r.result))));
      if (i !== undefined && !unsure && !applied) {
        const m = messages[i], k = i === spanAt ? sp.start_utf16 : m.content.lastIndexOf(rw.from);
        messages = messages.slice();
        messages[i] = { ...m, content: m.content.slice(0, k) + rw.to + m.content.slice(k + rw.from.length) };
        const own = chatRewrites.get(String(chatId)) || [];
        chatRewrites.delete(String(chatId));
        chatRewrites.set(String(chatId), [...own, { from: rw.from, to: rw.to, result: messages[i].content, at: i, back: messages.length - i, start: k }].slice(-4));
        if (chatRewrites.size > 50) chatRewrites.delete(chatRewrites.keys().next().value);
      }
    }
    // the backend's one moved cache point (2.2 opt-in): the places are of the
    // request as it was told, so before anything is put in
    const shift = res.ok && res.json && res.json.cache_point_shift, asTold = messages;
    messages = shiftCachePoint(messages, shift);
    const declined = !!shift && messages === asTold;
    // the role of every message put in: the backend's opt-in for PocketRisu
    // (2.2), "system" otherwise and with an older backend
    const role = res.ok && res.json && res.json.delivery_role === "user" ? "user" : "system";
    const put = (text, kept) => {
      const content = deliveredText(text, chatKey, kept, role);
      sent.texts.push(content);
      return { role, content };
    };
    // the empty PDF section goes too: the PDF provider reads it as "nothing
    // this turn", and would send its last PDF again without it
    const delegated = !!transport && transport.mode === "provider_manager_pdf" && transport.status === "delegated";
    let content = block;
    let retained = "";
    if (delegated) {
      content = "<pm-pdf>\n" + (transport.pdf_text || "") + "\n</pm-pdf>";
      retained = transport.retained_text || "";
    }
    else if (block && transport && (transport.mode === "google_pdf" || transport.mode === "llm_gateway_pdf")) {
      if (transport.status === "ready" && pdfHook) {
        const id = BOOT_ID + "-" + (++pdfSequence).toString(36);
        const text = transport.pdf_text;
        const nl = text.indexOf("\n");
        content = text.slice(0, nl - 1) + " | ac2-pdf:" + id + text.slice(nl - 1);
        retained = transport.retained_text || "";
        keepPDFRequest(id, { ...transport, text, markedText: content, chat: chatKey, texts: sent.texts });
        sent.pdf = id;
      } else if (transport.status !== "text_only") console.warn("[AC2] PDF text retained:", transport.error || "body hook unavailable");
    }
    const memory = [...(block || delegated ? [put(content), ...(retained ? [put(retained, true)] : [])] : []),
      ...(typeof guide.after_memory === "string" && guide.after_memory ? [put(guide.after_memory)] : [])];
    const tail = typeof guide.before_reply === "string" && guide.before_reply ? [put(guide.before_reply)] : [];
    if (!memory.length && !tail.length) return messages;
    // both places are of the request as it was told: the later one is filled
    // first, and at the same place the memory comes before the guide. An older
    // backend tells no place for the guide sent last: the request's end.
    // The backend's place counts on the shift it told: where that was not
    // applied the memory goes after the still cached message, not before it,
    // and never past a prefill.
    const index = declined && Number.isInteger(shift.from) && shift.from >= 0 ? Math.min(messages.length, shift.from + 1, prefillStart(messages))
      : res.json.placement ? res.json.placement.index : at;
    const last = Number.isInteger(res.json.tail_index) && res.json.tail_index >= 0 && res.json.tail_index <= messages.length ? res.json.tail_index : messages.length;
    const out = messages.slice();
    for (const [i, list] of last >= index ? [[last, tail], [index, memory]] : [[index, memory], [last, tail]]) out.splice(i, 0, ...list);
    return out;
  }

  const onBeforeRequest = async (messages, type) => {
    // the host sends a request again (a provider retry) with this plugin's
    // messages still in it: their fingerprints go to the backend
    const given = messages, found = new Map(); // message: its fingerprint
    const takeOut = (chat, own) => {
      if (!Array.isArray(messages)) return;
      const left = messages.filter((m) => {
        const h = isDelivered(m, chat, own);
        if (!h) return true;
        found.set(m, h);
        const header = deliveryText(m.content.slice(0, m.content.indexOf("\n") + 1));
        for (const match of header.matchAll(PDF_TOKEN)) pdfRequests.delete(match[2]);
        return false;
      });
      if (left.length < messages.length) messages = left;
    };
    takeOut(); // the system messages; a user message only once the chat is known
    const main = isMainType(type);
    // and with an input this plugin improved: the improvement's fingerprint goes too
    let ev = null;
    let chatId = null;
    let shape = [];
    let capture = false;
    let hostInput = null, held = null;
    const sent = { pdf: "", chat: "", host: "", texts: [], rows: [], mixed: false }; // rows: the host's own of this turn
    const seeShape = () => {
      shape = [];
      for (let i = 0; i < (messages || []).length; i++) {
        const m = messages[i] || {};
        // the prompt itself is not stored; its shape and fingerprints are enough here
        shape.push({ i, role: m.role, name: m.name ?? null, keys: Object.keys(m), content: fingerprint(m.content) });
      }
    };
    try {
      const c = await coords();
      const pending = { list: [], byKey: new Map() };
      capture = await captureText();
      let chat;
      let stored;
      try {
        chat = await api.getChatFromIndex(c.character_index, c.chat_index);
        stored = await snapshotFromChat(chat, pending, capture, c.character_index);
      } catch (e) { recordPluginError(e);
        stored = { error: String(e) };
      }
      chatId = chat ? chat.id ?? null : null;
      // 2.0 M-34: the host's own row of this turn (the user rows after the
      // last reply, as the backend reads its current input)
      const rows = chat && Array.isArray(chat.message) ? chat.message : [];
      const tail = [];
      for (let k = rows.length - 1; k >= 0 && rows[k] && rows[k].role === "user"; k--) if (typeof rows[k].data === "string" && rows[k].data.trim()) tail.unshift(rows[k].data);
      if (tail.length) hostInput = tail.join("\n");
      sent.rows = tail.length > 1 ? [...tail, hostInput] : tail;
      // known before anything is taken out: what the user wrote in this chat
      // stays, whatever it holds
      if (chatId !== null) takeOut(String(chatId), [...sent.rows, ...rows.filter((r) => r && r.role === "user" && typeof r.data === "string").map((r) => r.data)]);
      seeShape();
      // only PocketRisu's chats have these. Its model presets go past the
      // body hook, so no provider seen before is this request's
      if (chat && (typeof chat.useModelPreset === "boolean" || chat.modelBinding && typeof chat.modelBinding === "object")) sent.host = "PocketRisu";
      // nor is it when the chat's request before did not end with an output:
      // this one may be its retry with another model
      if (main && chatId !== null && (hostBody.awaitingOutputByChat.has(String(chatId)) || chat.useModelPreset === true)) hostBody.providerByChat.delete(String(chatId));
      hudChat = chatId;
      ev = await record("beforeRequest", {
        type: requestType(type),
        coords: c,
        payload: { is_array: Array.isArray(messages), length: (messages || []).length, messages: shape },
        stored_chat: stored,
      }, pending);
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] beforeRequest observe failed", e);
    }
    if (!shape.length) seeShape(); // the chat could not be read
    // the fingerprints in the order the request held them
    const handedBack = found.size ? given.map((m) => found.get(m)).filter((h) => typeof h === "string") : [];
    try {
      // and with this turn's input as this plugin improved it in this chat:
      // the improvement's fingerprint goes too (a message at the place it was
      // applied, counted from the start or from the end, holding its result)
      if (Array.isArray(messages) && chatId !== null && chatId !== undefined) {
        const own = chatRewrites.get(String(chatId));
        if (own && isMainType(type)) { // a main request: the chat is used last
          chatRewrites.delete(String(chatId));
          chatRewrites.set(String(chatId), own);
        }
        // (this turn only: no reply followed by another user message after it;
        // an assistant message at the end, a prefill, does not end the turn)
        const lastUser = inputAt(messages, hostInput, String(chatId), sent.rows);
        let replyBefore = -1; // the last assistant message before the last user message
        for (let k = lastUser - 1; k >= 0; k--) if (messages[k] && messages[k].role === "assistant") { replyBefore = k; break; }
        const rewritten = [...(chatRewrites.get(String(chatId)) || [])].reverse().find((r) => {
          const holds = (k) => k > replyBefore && !!messages[k] && messages[k].role === "user" && typeof messages[k].content === "string" && deliveryText(messages[k].content) === deliveryText(r.result);
          return holds(r.at) || holds(messages.length - r.back);
        });
        // with the text it improved: the backend knows it for this turn's input
        if (rewritten) {
          const tag = "rw:" + fingerprint(rewritten.to).h + ":" + fingerprint(rewritten.from).h;
          handedBack.push(tag);
          // 2.0 M-17: only its own span, where it still holds `to` exactly,
          // can be put back (an edit by the user or the same words elsewhere stay)
          const s = rewritten.start;
          const at = [rewritten.at, messages.length - rewritten.back].find((k) => k > replyBefore && Number.isInteger(s) && messages[k] && messages[k].role === "user" &&
            typeof messages[k].content === "string" && messages[k].content.slice(s, s + rewritten.to.length) === rewritten.to && deliveryText(messages[k].content) === deliveryText(rewritten.result));
          if (at !== undefined) {
            const text = messages[at].content;
            held = { at, text: text.slice(0, s) + rewritten.from + text.slice(s + rewritten.to.length), tag, entry: rewritten };
          }
        }
      }
      return await deliver(messages, chatId, shape, capture, ev, type, handedBack, held, hostInput, sent);
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] memory delivery failed", e);
      return messages;
    } finally {
      hostRequestGoes(type, sent); // its body comes next (seeBody)
      if (chatId) hudSee(chatId); else refreshChip();
    }
  };

  const onAfterRequest = async (content, type) => {
    hostRequestEnds(!isMainType(type), requestType(type));
    try {
      const c = await coords();
      await record("afterRequest", { type: requestType(type), coords: c, content: textField(content, await captureText()) });
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] afterRequest observe failed", e);
    }
    hudSee(hudChat);
    return content;
  };

  const onOutput = async (arg0) => {
    try {
      const { characterIndex, chatIndex, messageIndex, chat } = arg0 || {};
      // The listener's own chat argument is the event snapshot; the later
      // re-read by coordinates is a different source and is labelled so.
      const pending = { list: [], byKey: new Map() };
      const capture = await captureText();
      const eventSnapshot = await snapshotFromChat(chat, pending, capture, characterIndex);
      await record("output", {
        listener: { character_index: characterIndex, chat_index: chatIndex, message_index: messageIndex },
        current: await coords(),
        event_chat: eventSnapshot,
        reread_chat: await chatSnapshot(characterIndex, chatIndex, pending, capture),
      }, pending);
      hudSee(chat && chat.id, true);
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] output observe failed", e);
    }
    // the opt-in cache monitor reads the host's logs shortly after (never while off)
    const answered = arg0 && arg0.chat ? arg0.chat.id : undefined;
    const retired = hostOutputCame(answered);
    if (!retired) hostRequestEnds(false, null, answered);
    try { cacheMonitorSchedule(answered, retired); } catch (_) {}
  };

  async function register(name, fn, undo) {
    try {
      await fn();
      cleanups.push(undo);
      await record("register", { target: name, ok: true });
    } catch (e) { recordPluginError(e);
      await record("register", { target: name, ok: false, error: String(e) });
    }
  }

  await restoreAnchor(); // before the hooks: the first request is marked too
  await register("input", () => api.addRisuScriptHandler("input", onInput), () => api.removeRisuScriptHandler("input", onInput));
  await register("pdfBody", async () => {
    if (typeof api.registerBodyIntercepter !== "function") return;
    pdfHook = await api.registerBodyIntercepter(onPDFBody);
  }, () => pdfHook && api.unregisterBodyIntercepter(pdfHook.id));
  await register("beforeRequest", () => api.addRisuReplacer("beforeRequest", onBeforeRequest), () => api.removeRisuReplacer("beforeRequest", onBeforeRequest));
  await register("afterRequest", () => api.addRisuReplacer("afterRequest", onAfterRequest), () => api.removeRisuReplacer("afterRequest", onAfterRequest));
  await register("output", () => api.addRisuChatListener("output", onOutput), () => api.removeRisuChatListener("output", onOutput));

  api.onUnload(async () => {
    // unsent observations stay in the outbox for the next load
    unloaded = true;
    relayEnd(); // the host relay's poll and jobs end with the plugin
    relay.recent.length = 0;
    if (cacheMon.timer) clearTimeout(cacheMon.timer);
    cacheMon.timer = null;
    cacheMon.listeners.clear();
    for (const undo of cleanups) { try { await undo(); } catch (_) {} }
    hostBody.providerByChat.clear(); hostBody.awaitingOutputByChat.clear(); hostBody.open = [];
    pdfRequests.clear();
    lastAppliedPDF = null;
    recentDelivered.clear(); recentBodies.clear(); wires.clear(); logKeys = new Map();
    cacheMon.meta = cacheMon.sent = cacheMon.awaiting = null; cacheMon.harvested = []; cacheMon.byChat.clear();
    offlineReset();
    if (retryTimer) clearTimeout(retryTimer);
    retryTimer = null;
    await record("unload", {});
    await flush();
    await saving;
  });

  // ---- settings screen (step 9) ----
  // The screen is drawn in this plugin's own frame (RisuAI shows it full
  // screen); values, checks and stable error codes come from the backend.
  const ERR_TEXT = {
    turn_off: "RisuAI에서 사용 안 함(비활성화/OOC) 상태인 턴은 기억을 만들 수 없어요. 채팅창에서 비활성화를 끄거나 자동 비활성화 플러그인을 확인해 주세요.",
    token_required: "접속 토큰을 넣어 주세요.",
    token_invalid: "토큰이 맞지 않아요. 백엔드 창에 표시된 토큰을 다시 복사해 붙여 넣어 주세요.",
    invalid_budget: "0 이상의 숫자를 넣어 주세요.",
    bad_request: "보낸 값을 읽지 못했어요.",
    hud_cache_unsupported: "지금 백엔드는 캐시 경고 끄기를 저장하지 못해요. 백엔드를 업데이트해 주세요.",
    hypa_empty: "가져올 HypaMemory 요약이 없어요.",
    hypa_too_many: "HypaMemory 요약은 한 번에 500개까지 가져올 수 있어요.",
    store_failed: "백엔드가 값을 저장하지 못했어요.",
    unmerge_no_record: "이 병합을 되돌릴 기록을 찾지 못했어요.",
    dedup_plan_changed: "미리보기 뒤 이름 목록이 바뀌었어요. 다시 확인해 주세요.",
    nothing_to_merge: "한꺼번에 합칠 수 있는 중복 이름이 없어요.",
    plan_token_required: "미리보기를 먼저 확인해 주세요.",
    unknown_provider: "알 수 없는 제공자예요.",
    model_required: "모델 이름을 넣어 주세요.",
    url_required: "이 제공자는 주소가 필요해요.",
    key_required: "이 제공자는 API 키가 필요해요.",
    bad_reasoning: "이 제공자가 받지 않는 추론 설정이에요.",
    bad_retries: "다시 시도 횟수는 0~10회예요.",
    bad_known_chars: "평론가 요청 최대 크기는 0 이상의 숫자예요.",
    bad_concurrency_lanes: "동시 요청 수는 비워 두거나 1에서 64 사이 정수로 넣어 주세요.",
    memory_not_found: "이 기억을 찾지 못했어요. 이미 지워졌거나 다른 채팅의 기억이에요.",
    inherited_read_only: "부모 채팅에서 물려받은 기억이에요. 부모 채팅에서 고쳐 주세요.",
    empty_body: "본문을 비울 수는 없어요.",
    bad_importance: "중요도는 0~10이에요.",
    chat_required: "열린 채팅을 읽지 못했어요.",
    body_tracking_off: "주기 추적 또는 자동 임신을 켜 주세요.",
    critic_not_configured: "여성 인물을 찾으려면 평론가 연결을 설정해 주세요.",
    body_scan_in_progress: "이 채팅에서 여성 인물을 찾는 중이에요. 끝난 뒤 다시 눌러 주세요.",
    body_scan_failed: "여성 인물 자동 찾기에 실패했어요. 모델 설정이나 연결을 확인해 주세요.",
    pick_name: "남길 이름을 골라 주세요.",
    store_write_failed: "채팅 원문을 DB에 저장하지 못했어요.",
    apply_failed: "채팅 원문을 반영하지 못했어요.",
    // 1.10
    invalid_cache_ttl: "캐시 TTL 값은 0 이상이고, 켤 때는 가드 시간이 창 시간보다 짧아야 해요.",
    bad_awareness_op: "인지 설정 변경을 읽지 못했어요. 인물과 종류를 다시 골라 주세요.",
    inherited_awareness_read_only: "다른 기억에서 물려받은 보호 경계예요. 원본 기억에서 고쳐 주세요.",
    trailing_changed: "마지막 미확정 턴이 그 사이 바뀌었어요. 다시 확인해 주세요.",
    trailing_confirm_failed: "마지막 미확정 턴을 확정/요약하지 못해 작업을 멈췄어요. 모델 설정을 확인하거나 체크를 끄고 다시 해 주세요.",
    trailing_unmatched: "대상 채팅에 마지막 턴과 짝이 맞는 턴이 없어 작업을 멈췄어요. 대상 채팅을 확인해 주세요.",
    invalid_preset: "프리셋 이름을 넣어 주세요 (256자 이하).",
    preset_not_found: "이 프리셋을 찾지 못했어요. 이미 지워졌을 수 있어요.",
    invalid_target: "적용할 역할을 알 수 없어요.",
    unsupported_target_provider: "이 프리셋은 선택한 역할에 적용할 수 없어요.",
    invalid_preset_kind: "모델 종류를 다시 골라 주세요.",
    invalid_url: "주소를 확인해 주세요 (http 또는 https).",
    invalid_host_mode: "RisuAI 모델 릴레이의 모드를 골라 주세요.",
    host_relay_token_required: "RisuAI 모델 릴레이는 접속 토큰이 있어야 해요. 연결 탭에서 토큰을 확인해 주세요.",
    update_target_changed: "그사이 새 버전이 올라왔어요. ‘업데이트 확인’을 다시 눌러 최신 버전을 확인해 주세요.",
    // 2.1 connection tests
    critic_off: "평론가 모델이 설정되어 있지 않아요.",
    embed_off: "임베딩 모델이 설정되어 있지 않아요.",
    ai_off: "연결할 AI 모델이 설정되어 있지 않아요.",
    bad_target: "시험할 모델 대상을 알 수 없어요.",
    host_relay_offline: "RisuAI 모델 릴레이가 연결되어 있지 않아요. 먼저 설정을 저장하고 RisuAI 창을 열어 둔 채 다시 시도해 주세요.",
  };
  // a raw chat larger than the database accepts in one write (Issue 7)
  const PACKET_HINT = "큰 채팅 원문이 MariaDB 패킷 한도(max_allowed_packet)를 넘었을 수 있어요. AC2를 최신 버전으로 다시 시작하거나 외부 MariaDB의 max_allowed_packet을 256M 이상으로 설정해 주세요.";
  // the backend's observation failure as told by the cold start answers
  function backfillObservation(j) {
    return j && j.observation_failing ? { failing: true, consecutive_failures: j.observation_failures, last_error: j.observation_error, packet_too_large: j.observation_packet_too_large } : null;
  }
  // what failed and, for a too large chat, what to do
  function observeFailureDetail(info) {
    return (info.error ? " (" + info.error + ")" : "") + (info.packetTooLarge || info.largeBatch ? " " + PACKET_HINT : "");
  }
  // A 1.x backend has none of the /v2 routes this plugin reads (plain 404), or,
  // started without its database, answers them 503 database_not_ready (as a 2.x
  // does too). Only after such an answer is /version asked, to tell a backend
  // that has to be updated from a broken one. 1.x names itself "ac2-go". The
  // answer is kept a minute for the polls; fresh: asked again (a screen or
  // button that needs to know now). Returns { version, raw } or null.
  const LEGACY_SERVICES = ["ac2-go", "archive-center-2", "archive-center"];
  const LEGACY_PROBE_MS = 60000;
  // { url, at, found, modern, status }; modern: /version told a 2.x or later (a
  // failed or unreadable one tells neither); status: the answer it was asked
  // for (another one may be another backend's); null when /version did not answer
  let legacySeen = null;
  const isNoDatabase = (res) => !!res && !res.ok && res.status === 503 && (res.code === "database_not_ready" || (!!res.json && res.json.code === "database_not_ready"));
  async function probeLegacyBackend(res, fresh) {
    if (!res || res.ok) return null;
    if (res.status !== 404 && !isNoDatabase(res)) return null;
    const { url } = await conn();
    if (!fresh && legacySeen && legacySeen.url === url && legacySeen.status === res.status && Date.now() - legacySeen.at < LEGACY_PROBE_MS) return legacySeen.found;
    const v = await bridge("/version", { method: "GET" });
    const j = (v.ok && v.json) || {};
    const version = String(j.version || j.machine_version || "").trim();
    const found = LEGACY_SERVICES.includes(j.service) && /^[01]\./.test(version) ? { version, raw: j } : null;
    const modern = v.ok && LEGACY_SERVICES.includes(j.service) && /^[2-9]\.|^[1-9]\d+\./.test(version);
    legacySeen = v.ok || v.status ? { url, at: Date.now(), found, modern, status: res.status } : null;
    return found;
  }
  function errText(res) {
    const code = res.code || res.json?.code || res.json?.error;
    if (code && !res.code) res = { ...res, code };
    if (res.code === "database_not_ready" && res.json) return String(res.json.detail || res.json.message || "");
    // a raw chat write failure is shown with what the backend said
    if (res.code === "store_write_failed" || res.code === "apply_failed") {
      const said = (res.json && (res.json.message || res.json.detail)) || "";
      return ERR_TEXT[res.code] + (said ? " " + maskCredentials(said, "") : "") + (res.json && res.json.packet_too_large ? " " + PACKET_HINT : "");
    }
    if (res.code && ERR_TEXT[res.code]) return ERR_TEXT[res.code] + (res.json?.status === "error" && res.json.detail && res.json.detail !== res.code ? " " + maskCredentials(res.json.detail, "") : "");
    // a route the 1.x backend found above does not have
    if (res.status === 404 && !res.code && legacySeen && legacySeen.found) return "지금 백엔드(" + legacySeen.found.version + ")에는 없는 기능이에요. 백엔드를 " + PLUGIN_VERSION + "으로 올리면 쓸 수 있어요.";
    if (res.kind === "timeout") return "백엔드 응답 시간이 초과됐어요. DB 작업이 오래 걸리고 있을 수 있으니 잠시 후 다시 시도해 주세요.";
    if (res.kind === "connect_failed") return "백엔드에 연결할 수 없어요. 주소와 백엔드가 켜져 있는지 확인해 주세요.";
    if (res.kind === "offline") return "백엔드에 연결되지 않아 잠시 기억 요청을 건너뛰고 있어요. 곧 다시 확인해요.";
    // a code without a text of its own is shown with what the backend said
    // (errors are not hidden; only credential values are masked)
    const more = res.detail || (res.json && (res.json.detail || res.json.message)) || "";
    return "요청이 실패했어요 (" + [res.status || res.kind, res.code].filter(Boolean).join(", ") + ")." + (more ? " " + maskCredentials(more, "") : "");
  }
  function el(tag, attrs, ...kids) {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === "on") for (const [ev, fn] of Object.entries(v)) e.addEventListener(ev, fn);
      else if (k === "class") e.className = v;
      else e.setAttribute(k, v);
    }
    for (const k of kids) if (k !== null && k !== undefined) e.append(k);
    return e;
  }
  // UI v3 (2.0) palette: mint paper in the light theme, deep forest in the
  // dark one. The names the earlier screens are drawn with (--bg, --panel,
  // --acc, --ok, --vio, ...) are read from it, so every screen follows.
  // --acc is the accent of marks and meters; a filled button is --btn.
  const V3_LIGHT = "--frame:#e5eee9;--paper:#ffffff;--soft:#f1f6f4;--soft-2:#e4eeea;--line:#dbe6e1;--line2:#e8efec;--ink:#15211e;--ink-2:#475752;--ink-3:#5b6b65;--teal:#08705f;--teal-soft:#dff2ec;--teal-line:#b7dbd1;--dot:#17957f;--btn:#0d5f53;--acch:#0a4a41;--onacc:#ffffff;--berry:#9f2856;--berry-soft:#fcecf2;--secbd:#f0c4d4;--warn:#ad3f0b;--warn-soft:#fdf0e8;--mark:#ffe79a;--bad:#b3261e;--badbg:#fdeceb;--iline:#c2d2cb;--blu:#2d5d7b;--blubg:#e6f0f5;--inv:#15211e;--oninv:#ffffff;--shadow:rgba(21,33,30,.12);--wh-per:#a63d6a;--wh-fol:#2563a6;--wh-fer:#1a7a5c;--wh-lut:#b86b1b;color-scheme:light";
  const V3_DARK = "--frame:#0e1013;--paper:#16191e;--soft:#1d2128;--soft-2:#252a33;--line:#2a303a;--line2:#21262e;--ink:#e3e7ee;--ink-2:#a8b0bd;--ink-3:#7e8796;--teal:#8ea8c3;--teal-soft:#1e2630;--teal-line:#334152;--dot:#7291b0;--btn:#3b526b;--acch:#486380;--onacc:#f3f6fa;--berry:#c98da6;--berry-soft:#2b1e25;--secbd:#523442;--warn:#d49b6a;--warn-soft:#2b2119;--mark:#4d4222;--bad:#d68383;--badbg:#2c1c1e;--iline:#353c48;--blu:#8aa9c7;--blubg:#1c2530;--inv:#d8dee8;--oninv:#111418;--shadow:rgba(0,0,0,.55);--wh-per:#a8587f;--wh-fol:#2f7ab3;--wh-fer:#51ac8c;--wh-lut:#cb8747;color-scheme:dark";
  const PANEL_CSS = `
    :root,[data-theme=light]{${V3_LIGHT};--r:14px;--rs:10px;--rx:6px}
    [data-theme=dark]{${V3_DARK}}
    :root{--bg:var(--frame);--panel:var(--paper);--hover:var(--soft-2);--ink2:var(--ink-2);--mute:var(--ink-3);--acc:var(--dot);--accbg:var(--teal-soft);--accbd:var(--teal-line);--accink:var(--teal);--ok:var(--dot);--okbg:var(--teal-soft);--okbd:var(--teal-line);--okink:var(--teal);--vio:var(--berry);--viobg:var(--berry-soft);--warnbg:var(--warn-soft);--warnink:var(--warn);--gray:var(--ink-2);--graybg:var(--soft-2)}
    :root{--surf:var(--panel);--surf2:var(--soft);--acc-bg:var(--accbg);--acc-bd:var(--accbd);--ok-bg:var(--okbg);--sec:var(--vio);--sec-bg:var(--viobg);--warn-bg:var(--warnbg);--inv-bg:var(--inv);--inv-ink:var(--oninv)}
    @media (prefers-color-scheme: dark){:root:not([data-theme=light]){${V3_DARK}}}
    *{box-sizing:border-box} [hidden]{display:none!important} html{overflow-x:hidden} body{overflow-x:clip} body{margin:0;background:var(--bg);color:var(--ink);font-family:"Pretendard", "IBM Plex Sans KR",system-ui,-apple-system,"Malgun Gothic",sans-serif;word-break:keep-all;overflow-wrap:anywhere}
    :focus-visible{outline:2px solid var(--teal);outline-offset:2px} h1:focus,h1:focus-visible,h2:focus,h2:focus-visible{outline:none}
    .ac2-wrap{margin:0 auto;padding:0;min-width:0} .ac2-card{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);overflow:hidden}
    .ac2-head{display:flex;align-items:center;gap:12px;padding:14px 18px;border-bottom:1px solid var(--line)}
    .ac2-logo{width:32px;height:32px;border-radius:8px;background:var(--btn);color:var(--onacc);display:flex;align-items:center;justify-content:center;font-weight:600;font-size:14px}
    .ac2-title{font-weight:600;font-size:16px;flex:1} .ac2-tabs{display:flex;flex-wrap:wrap;gap:4px;padding:8px 12px;border-bottom:1px solid var(--line)}
    .ac2-tab{min-height:40px;padding:0 14px;border:1px solid transparent;border-radius:8px;background:transparent;color:var(--mute);font-size:14px;cursor:pointer}
    .ac2-tab[aria-pressed=true]{border-color:var(--inv);background:var(--inv);color:var(--oninv);font-weight:600}
    .ac2-body{padding:18px;display:flex;flex-direction:column;gap:14px;min-width:0} .ac2-box{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;flex-direction:column;gap:8px;min-width:0;max-width:100%}
    /* three text sizes: a card's title, a field's label, a help line */
    .ac2-label{font-size:13.5px;font-weight:500} .ac2-help{font-size:12.5px;line-height:1.6;color:var(--mute)} .ac2-box>div.ac2-label:first-child{font-size:16px;font-weight:650}
    .ac2-row{display:flex;gap:8px;flex-wrap:wrap;min-width:0;max-width:100%} .ac2-row>input,.ac2-row>select{flex:1 1 180px;min-width:0;max-width:100%}
    input{height:42px;max-width:100%;border:1px solid var(--iline);border-radius:var(--rs);padding:0 12px;font-size:14px;background:var(--panel);color:var(--ink);font-family:inherit}
    button.ac2-btn{min-height:42px;padding:0 14px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-size:14px;cursor:pointer;font-family:inherit}
    button.ac2-primary{border-color:var(--btn);background:var(--btn);color:var(--onacc)} button.ac2-danger{border-color:var(--bad);color:var(--bad);background:transparent}
    button.ac2-btn:hover:not(:disabled),button.ac2-sbtn:hover:not(:disabled),button.ac2-kind:hover:not([aria-pressed=true]){background:var(--hover)} .ac2-seg button:hover:not([aria-pressed=true]){color:var(--ink);background:var(--soft)}
    button.ac2-primary:hover:not(:disabled),button.ac2-sbtn.ac2-primary:hover:not(:disabled){border-color:var(--acch);background:var(--acch);color:var(--onacc)} button.ac2-danger:hover:not(:disabled),button.ac2-sbtn.ac2-danger:hover:not(:disabled){border-color:var(--bad);background:var(--badbg);color:var(--bad)}
    .ac2-msg{font-size:13px;line-height:1.6;border-radius:var(--rs);padding:8px 10px} .ac2-ok{color:var(--okink);background:var(--okbg)} .ac2-err{color:var(--bad);background:var(--badbg)}
    select,textarea.ac2-area{min-height:42px;width:100%;min-width:0;max-width:100%;text-overflow:ellipsis;border:1px solid var(--iline);border-radius:var(--rs);padding:0 10px;font-size:14px;background:var(--panel);color:var(--ink);font-family:inherit}
    textarea.ac2-area{padding:8px 10px;font-family:ui-monospace,Consolas,monospace;resize:vertical}
    .ac2-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(220px,100%),1fr));gap:12px;min-width:0} .ac2-field{display:flex;flex-direction:column;gap:6px;min-width:0}
    .ac2-overlay{position:fixed;inset:0;background:rgba(0,0,0,.45);display:flex;align-items:center;justify-content:center;padding:16px;z-index:30}
    .ac2-dialog{width:100%;max-width:440px;background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:16px;display:flex;flex-direction:column;gap:10px}
    .ac2-dhead{display:flex;align-items:center;justify-content:space-between} .ac2-tokfield{width:100%;font-family:ui-monospace,Consolas,monospace}
    button.ac2-x{width:40px;height:40px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-size:20px;cursor:pointer}
    .ac2-kv{display:flex;justify-content:space-between;flex-wrap:wrap;gap:4px 12px;font-size:14px;min-width:0} .ac2-chip{display:flex;align-items:center;gap:10px}
    .ac2-dot{width:14px;height:14px;border-radius:50%;background:var(--mute);flex:none}
    .ac2-dot[data-chip=done]{background:var(--ok)} .ac2-dot[data-chip=generating]{background:var(--acc)} .ac2-dot[data-chip=retrying]{background:var(--warn)}
    .ac2-dot[data-chip=embedding_failed],.ac2-dot[data-chip=given_up]{background:var(--bad)}
    .ac2-act{display:flex;flex-wrap:wrap;gap:4px 10px;align-items:baseline;font-size:14px;padding:6px 0;border-top:1px solid var(--line)} .ac2-wide{flex-basis:100%}
    .ac2-mlist{display:flex;flex-direction:column;gap:10px} .ac2-mhead{align-items:center}
    .ac2-badge{font-size:12px;padding:2px 8px;border-radius:var(--rx);border:1px solid var(--line);color:var(--mute)}
    input[type=search]{flex:1;min-width:min(180px,100%)} textarea.ac2-wide{width:100%}
    .ac2-map{position:relative;height:60vh;min-height:320px;border:1px solid var(--line);border-radius:var(--r);overflow:hidden;touch-action:none;cursor:grab;background:radial-gradient(var(--line) 1px,transparent 1.3px) center/17px 17px,var(--surf2)}
    .ac2-wl{display:block;width:100%;height:100%;user-select:none} .ac2-wl text{font-size:13px;fill:var(--ink)} .ac2-wl text.wl-p{font-size:12px;fill:var(--mute)}
    .wl-trunk{stroke:var(--acc);stroke-width:3} .wl-trunk.wl-tin{stroke:var(--mute)} .wl-dash,.wl-bline{stroke:var(--mute);stroke-width:2;stroke-dasharray:4 3;fill:none}
    .wl-dot{fill:var(--panel);stroke:var(--acc);stroke-width:3} .wl-in .wl-dot{stroke:var(--mute)} .wl-off .wl-dot{stroke-dasharray:3 3} .wl-fork .wl-dot{stroke:var(--warn)}
    .wl-sel .wl-dot{fill:var(--acc)} .wl-ver{fill:var(--panel);stroke:var(--mute);stroke-width:1.5;stroke-dasharray:3 2} .ac2-wl text.wl-vt{font-size:11px;fill:var(--mute)}
    .wl-fold rect{fill:var(--panel);stroke:var(--iline);stroke-width:1.5;stroke-dasharray:5 4} .wl-branch rect{fill:var(--panel);stroke:var(--warn);stroke-width:1.5}
    .wl-node,.wl-fold,.wl-branch{cursor:pointer;outline:none} .wl-node:focus-visible .wl-dot{stroke-width:5} .wl-fold:focus-visible rect,.wl-branch:focus-visible rect{stroke-width:3}
    .ac2-ctl{position:absolute;right:10px;bottom:10px;display:flex;flex-wrap:wrap;gap:6px;justify-content:flex-end} .ac2-ctl button.ac2-btn{min-height:38px;min-width:42px;padding:0 10px}
    .ac2-pre{white-space:pre-wrap;word-break:break-word;font-size:14px;line-height:1.7;max-height:320px;overflow:auto} .ac2-ver summary{cursor:pointer;font-size:13px;color:var(--mute);min-height:32px}
    /* lists, rows, small buttons, tags and inline confirmations (UI design 10-27) */
    .ac2-h1{margin:0;font-size:20px;font-weight:600} .ac2-h2{margin:0;font-size:16px;font-weight:650;color:var(--ink)} .ac2-num{font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace} .ac2-num,.ac2-big,.ac2-stat>b{font-variant-numeric:tabular-nums}
    .ac2-list{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);overflow:hidden;min-width:0} .ac2-item{padding:12px 16px;border-bottom:1px solid var(--line2);display:flex;flex-direction:column;gap:8px;min-width:0} .ac2-item:last-child{border-bottom:0}
    .ac2-item[aria-current=true]{background:var(--soft)} .ac2-top{display:flex;flex-wrap:wrap;gap:8px 12px;align-items:flex-start;min-width:0} .ac2-main{flex:1 1 14em;min-width:0}
    .ac2-text{font-size:15px;line-height:1.6;overflow-wrap:anywhere;white-space:pre-wrap} .ac2-title2{font-size:15px;font-weight:500;overflow-wrap:anywhere} .ac2-meta{font-size:12px;line-height:1.6;color:var(--mute);margin-top:2px;overflow-wrap:anywhere}
    .ac2-tags{display:flex;flex-wrap:wrap;gap:6px;align-items:center} .ac2-tag{font-size:12px;font-weight:600;padding:3px 8px;border-radius:var(--rx);white-space:nowrap;color:var(--gray);background:var(--graybg);max-width:100%;overflow:hidden;text-overflow:ellipsis}
    .ac2-tag[data-tone=acc]{color:var(--accink);background:var(--accbg)} .ac2-tag[data-tone=warn]{color:var(--warnink);background:var(--warnbg)} .ac2-tag[data-tone=vio]{color:var(--vio);background:var(--viobg)}
    .ac2-tag[data-tone=blu]{color:var(--blu);background:var(--blubg)} .ac2-tag[data-tone=bad]{color:var(--bad);background:var(--badbg)} .ac2-tag[data-tone=ok]{color:var(--okink);background:var(--okbg)}
    .ac2-acts{display:flex;flex-wrap:wrap;gap:6px;align-items:center;min-width:0} button.ac2-sbtn{min-height:32px;padding:0 10px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-size:12px;cursor:pointer;font-family:inherit}
    button.ac2-sbtn.ac2-danger{border-color:var(--bad);color:var(--bad);background:transparent} button.ac2-sbtn.ac2-primary{border-color:var(--btn);background:var(--btn);color:var(--onacc)} button:disabled{opacity:.55;cursor:default}
    button.ac2-sbtn.ac2-awbtn{min-height:22px;padding:0 6px} .ac2-acts>.ac2-manage{display:flex;flex-wrap:wrap;gap:6px;margin-left:auto;padding-left:12px;border-left:1px solid var(--line)}
    .ac2-confirm{display:flex;flex-wrap:wrap;gap:8px;align-items:center;background:var(--badbg);color:var(--bad);border-radius:var(--rs);padding:10px 12px;font-size:13px;line-height:1.6} .ac2-confirm.ac2-calm{background:var(--soft);color:var(--ink)} .ac2-confirm>.ac2-say{flex:1 1 220px;min-width:0}
    .ac2-confirm button.ac2-btn{min-height:36px;font-size:13px} .ac2-panel{display:flex;flex-direction:column;gap:8px;background:var(--soft);border-radius:var(--rs);padding:10px 12px;font-size:13px;line-height:1.7;color:var(--ink2);min-width:0}
    .ac2-sub{display:flex;flex-wrap:wrap;align-items:stretch;gap:4px 20px;border-bottom:1px solid var(--line);margin:-18px -18px 0;padding:0 18px} button.ac2-subtab{flex:none;white-space:nowrap;min-height:44px;padding:9px 4px;border:0;border-bottom:2px solid transparent;border-radius:0;background:transparent;color:var(--ink2);font-size:14px;cursor:pointer;font-family:inherit}
    button.ac2-subtab:hover{color:var(--ink)} button.ac2-subtab[aria-pressed=true]{border-bottom-color:var(--acc);color:var(--ink);font-weight:650}
    .ac2-kinds{display:flex;flex-wrap:wrap;gap:6px} button.ac2-kind{min-height:36px;padding:0 12px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink2);font-size:13px;cursor:pointer;font-family:inherit}
    button.ac2-kind[aria-pressed=true]{border-color:var(--inv);background:var(--inv);color:var(--oninv);font-weight:600} .ac2-kind>b{margin-left:6px;font-weight:600;font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace}
    .ac2-group{padding:8px 16px;background:var(--soft);border-bottom:1px solid var(--line2);font-size:12px;font-weight:600;color:var(--ink2)}
    .ac2-meter{height:6px;border-radius:var(--rx);background:var(--hover);overflow:hidden;margin-top:6px} .ac2-meter>i{display:block;height:100%;background:var(--acc)} .ac2-meter>i[data-tone=vio]{background:var(--vio)} .ac2-meter>i[data-tone=ok]{background:var(--ok)} .ac2-meter>i[data-tone=warn]{background:var(--warn)}
    .ac2-stats{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(120px,100%),1fr));gap:10px} .ac2-stat{background:var(--soft);border:1px solid var(--line2);border-radius:var(--r);padding:10px 14px;min-width:0} .ac2-stat>b{display:block;font-size:20px;font-weight:600;font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace}
    .ac2-warn{background:var(--warnbg);color:var(--warnink);border-radius:var(--r);padding:12px 16px;font-size:13px;line-height:1.6} .ac2-dangerzone{border-color:var(--bad)}
    button.ac2-switch{position:relative;flex:none;width:44px;height:26px;border-radius:var(--rs);border:1px solid var(--iline);background:var(--mute);cursor:pointer;padding:0}
    button.ac2-switch[aria-checked=true]{background:var(--acc);border-color:var(--acc)} .ac2-knob{position:absolute;top:3px;left:3px;width:18px;height:18px;border-radius:var(--rx);background:var(--panel);box-shadow:0 1px 3px rgba(0,0,0,.25);transition:left .15s}
    button.ac2-switch[aria-checked=true] .ac2-knob{left:21px}
    .ac2-clamp{display:-webkit-box;-webkit-line-clamp:3;-webkit-box-orient:vertical;overflow:hidden} .ac2-check{width:20px;height:20px;flex:none;margin-top:3px}
    /* UI v3 shell: five screens on a 96px rail; under 720px a bottom bar of five */
    .ac2-shell{display:flex;min-height:100vh;min-height:100dvh;width:100%;min-width:0}
    .ac2-v3-rail{width:96px;flex:none;position:sticky;top:0;height:100vh;height:100dvh;display:flex;flex-direction:column;align-items:center;gap:6px;padding:14px 8px 12px;background:var(--frame);border-right:1px solid var(--line);overflow-y:auto}
    .ac2-v3-logo{width:44px;height:44px;flex:none;border-radius:14px;background:var(--btn);color:var(--onacc);display:flex;align-items:center;justify-content:center;margin-bottom:10px} .ac2-v3-logo .ac2-ic{width:22px;height:22px}
    .ac2-v3-nav{display:flex;flex-direction:column;gap:4px;width:100%}
    button.ac2-v3-navbtn{width:100%;min-height:62px;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:5px;padding:6px 2px;border:0;border-radius:14px;background:transparent;color:var(--ink-2);font:inherit;font-size:12.5px;cursor:pointer}
    button.ac2-v3-navbtn .ac2-ic{width:22px;height:22px} button.ac2-v3-navbtn:hover{background:var(--soft-2);color:var(--ink)}
    button.ac2-v3-navbtn[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 4px var(--shadow)}
    .ac2-v3-railfoot{margin-top:auto;width:100%;padding-top:8px} .ac2-v3-railfoot button.ac2-v3-navbtn{min-height:54px;font-size:11.5px}
    .ac2-mainarea{flex:1;min-width:0;display:flex;flex-direction:column}
    /* the top bar (with the search row, the 설정 strip and the leave question) stays in view; clip, not hidden, so sticky works */
    .ac2-top-wrap{position:sticky;top:0;z-index:12;background:var(--frame)} .ac2-leave-slot:empty{display:none} .ac2-leave-slot{padding:8px 18px;border-bottom:1px solid var(--line);background:var(--paper)}
    .ac2-top-bar{display:flex;align-items:center;gap:8px;padding:10px 18px;border-bottom:1px solid var(--line);background:var(--frame);min-width:0}
    .ac2-v3-sr{position:absolute;width:1px;height:1px;margin:-1px;padding:0;overflow:hidden;clip-path:inset(50%);white-space:nowrap;border:0}
    button.ac2-v3-back{display:inline-flex;align-items:center;gap:2px;flex:none;min-height:40px;padding:0 10px 0 4px;border:0;border-radius:10px;background:transparent;color:var(--teal);font:inherit;font-size:14px;font-weight:650;cursor:pointer;white-space:nowrap} button.ac2-v3-back:hover{background:var(--soft-2)}
    button.ac2-v3-chat{display:flex;align-items:center;gap:8px;flex:0 1 auto;min-width:0;max-width:min(340px,100%);min-height:44px;padding:4px 8px 4px 12px;border:1px solid var(--line);border-radius:12px;background:var(--paper);color:var(--ink);font:inherit;text-align:left;cursor:pointer}
    button.ac2-v3-chat:hover{border-color:var(--teal-line)} .ac2-v3-chat>span{display:flex;flex-direction:column;min-width:0;flex:1 1 auto} .ac2-v3-chat .ac2-ic{color:var(--ink-3);width:16px;height:16px}
    .ac2-v3-chat b{font-size:14px;font-weight:650;white-space:nowrap;overflow:hidden;text-overflow:ellipsis} .ac2-v3-chat small{font-size:11.5px;color:var(--ink-3);white-space:nowrap;overflow:hidden;text-overflow:ellipsis} .ac2-v3-chat small:empty{display:none}
    .ac2-v3-chat[data-other=true]{border-color:var(--warn)} .ac2-v3-chat[data-other=true] small{color:var(--warn)}
    .ac2-v3-gap{flex:1 1 0;min-width:0}
    .ac2-v3-search{position:relative;display:flex;align-items:center;flex:0 1 300px;min-width:0} .ac2-v3-search>.ac2-ic{position:absolute;left:12px;color:var(--ink-3);pointer-events:none;width:16px;height:16px}
    .ac2-v3-search input[type=search]{flex:1 1 auto;width:100%;min-width:0;height:40px;padding:0 12px 0 34px;border-radius:999px;border-color:var(--line);background:var(--paper)}
    .ac2-v3-searchrow{padding:8px;border-bottom:1px solid var(--line);background:var(--frame)} .ac2-v3-searchrow .ac2-v3-search{flex:1 1 auto;display:flex}
    button.ac2-v3-status{display:inline-flex;align-items:center;gap:8px;flex:none;max-width:100%;min-height:40px;padding:0 14px 0 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:13px;font-weight:650;white-space:nowrap;cursor:pointer}
    button.ac2-v3-status[data-tone=ok]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal)} button.ac2-v3-status[data-tone=acc]{border-color:var(--teal-line);color:var(--teal)}
    button.ac2-v3-status[data-tone=warn]{border-color:transparent;background:var(--warn-soft);color:var(--warn)} button.ac2-v3-status[data-tone=bad]{border-color:transparent;background:var(--badbg);color:var(--bad)}
    .ac2-v3-status .ac2-sdot{width:8px;height:8px}
    button.ac2-v3-icon{width:40px;height:40px;flex:none;display:inline-flex;align-items:center;justify-content:center;padding:0;border:1px solid var(--line);border-radius:12px;background:var(--paper);color:var(--ink-2);cursor:pointer} button.ac2-v3-icon:hover{color:var(--ink);border-color:var(--teal-line)}
    .ac2-v3-only-m{display:none!important}
    .ac2-v3-subnav{display:flex;gap:4px;padding:6px 18px;border-bottom:1px solid var(--line);background:var(--frame);min-width:0}
    button.ac2-v3-subtab{flex:0 1 auto;min-width:0;min-height:36px;padding:0 14px;border:0;border-radius:999px;background:transparent;color:var(--ink-2);font:inherit;font-size:13.5px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;cursor:pointer}
    button.ac2-v3-subtab:hover{background:var(--soft-2);color:var(--ink)} button.ac2-v3-subtab[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 3px var(--shadow)} .ac2-v3-short{display:none}
    .ac2-content{flex:1;min-width:0;overflow-x:clip;max-width:1180px;width:100%;margin:0 auto}
    .ac2-bottom{display:none}
    /* a popover under what opened it; a sheet from the bottom under 720px */
    .ac2-sheet-bg{position:fixed;inset:0;z-index:40;background:transparent}
    .ac2-pop{position:fixed;z-index:41;width:min(360px,calc(100vw - 16px));max-height:min(72vh,560px);overflow:auto;display:flex;flex-direction:column;gap:8px;padding:12px;background:var(--paper);color:var(--ink);border:1px solid var(--line);border-radius:16px;box-shadow:0 14px 40px var(--shadow);outline:none}
    .ac2-pop-head{display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:15px;font-weight:700} .ac2-pop-list{display:flex;flex-direction:column;gap:2px;min-width:0}
    button.ac2-pop-row{display:flex;align-items:center;gap:10px;width:100%;min-height:48px;padding:6px 10px;border:0;border-radius:10px;background:transparent;color:var(--ink);font:inherit;text-align:left;cursor:pointer;min-width:0}
    button.ac2-pop-row:hover{background:var(--soft)} button.ac2-pop-row[aria-current=true]{background:var(--teal-soft)} .ac2-pop-row>span:first-child{flex:1 1 auto;min-width:0;display:flex;flex-direction:column}
    .ac2-pop-row b{font-size:14px;font-weight:650;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-pop-row small{font-size:12px;color:var(--ink-3);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-pop-foot{display:flex;flex-direction:column;gap:6px;padding-top:8px;border-top:1px solid var(--line2)} .ac2-pop-foot button.ac2-btn{width:100%}
    .ac2-pop .ac2-kv{font-size:13px;padding:5px 0;border-bottom:1px solid var(--line2)} .ac2-pop .ac2-kv:last-of-type{border-bottom:0}
    .ac2-v3-toast{position:fixed;left:50%;bottom:24px;transform:translateX(-50%);z-index:35;display:flex;flex-wrap:wrap;align-items:center;gap:4px 12px;max-width:calc(100vw - 24px);padding:10px 16px;border-radius:14px;background:var(--inv);color:var(--oninv);font-size:13.5px;line-height:1.5;box-shadow:0 10px 30px var(--shadow)}
    .ac2-v3-toast button{min-height:32px;padding:0 4px;border:0;background:transparent;color:inherit;font:inherit;font-weight:700;text-decoration:underline;cursor:pointer}
    /* UI v3 home: the hero on the frame, then one sheet of paper */
    .ac2-v3-home{display:flex;flex-direction:column;gap:16px;min-width:0} .ac2-v3-hero{display:flex;flex-direction:column;gap:12px;min-width:0;padding:4px 2px 0}
    .ac2-v3-headline{margin:0;font-size:27px;line-height:1.3;font-weight:750;letter-spacing:-.02em;color:var(--ink);overflow-wrap:anywhere} .ac2-v3-headline b{color:var(--teal);font-weight:inherit} .ac2-v3-sub{font-size:13px;line-height:1.6;color:var(--ink-3)}
    .ac2-v3-alert{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;padding:12px 14px;border-radius:14px;font-size:13.5px;line-height:1.55;background:var(--warn-soft);color:var(--warn);min-width:0}
    .ac2-v3-alert[data-tone=bad]{background:var(--badbg);color:var(--bad)} .ac2-v3-alert[data-tone=acc]{background:var(--teal-soft);color:var(--teal)} .ac2-v3-alert>.ac2-main{flex:1 1 220px} .ac2-v3-alert small{display:block;font-size:12.5px;opacity:.9}
    .ac2-v3-alert button.ac2-sbtn{background:var(--paper);border-color:transparent;color:var(--ink)}
    button.ac2-v3-bubble{align-self:flex-start;max-width:min(560px,100%);min-width:0;padding:10px 14px;border:1px solid var(--line);border-radius:16px 16px 16px 4px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:14px;line-height:1.55;text-align:left;cursor:pointer}
    button.ac2-v3-bubble:hover{border-color:var(--teal-line)} .ac2-v3-bubble small{display:block;margin-bottom:2px;font-size:11.5px;color:var(--ink-3)} .ac2-v3-bubble>span{display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden;overflow-wrap:anywhere}
    .ac2-v3-strip{min-width:0;padding:10px 12px 8px;border:1px solid var(--line);border-radius:16px;background:var(--paper);display:flex;flex-direction:column;gap:4px}
    .ac2-v3-ribbon{display:block;width:100%;height:74px;overflow:visible;user-select:none} .ac2-v3-ribbon text{font-family:inherit;font-size:11px;fill:var(--ink-3)}
    .ac2-v3-ribbon .rb-line{stroke:var(--teal-line);stroke-width:3;stroke-linecap:round} .ac2-v3-ribbon .rb-end{fill:var(--teal-line)}
    .ac2-v3-ribbon .rb-mark{cursor:pointer;outline:none} .ac2-v3-ribbon .rb-flag{fill:var(--dot);stroke:var(--paper);stroke-width:1.5;stroke-linejoin:round} .ac2-v3-ribbon .rb-mark[data-secret=true] .rb-flag{fill:var(--berry)}
    .ac2-v3-ribbon .rb-stem{stroke:var(--teal-line);stroke-width:1.5} .ac2-v3-ribbon .rb-mark:hover .rb-flag,.ac2-v3-ribbon .rb-mark:focus-visible .rb-flag{stroke:var(--ink);stroke-width:2}
    .ac2-v3-ribbon .rb-badge rect{fill:var(--paper);stroke:var(--teal-line)} .ac2-v3-ribbon .rb-badge text{font-size:10px;font-weight:700;fill:var(--ink-2)}
    .ac2-v3-ribbon .rb-now rect{fill:var(--btn)} .ac2-v3-ribbon .rb-now text{fill:var(--onacc);font-size:11.5px;font-weight:700}
    .ac2-v3-striprow{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:6px 12px;min-width:0} .ac2-v3-striprow .ac2-legend{font-size:12px}
    .ac2-v3-paper{background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:20px;display:flex;flex-direction:column;gap:18px;min-width:0}
    .ac2-v3-fixhead{display:flex;flex-wrap:wrap;align-items:baseline;gap:4px 10px} .ac2-v3-fixes{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:10px}
    button.ac2-v3-fix{display:flex;flex-direction:column;align-items:flex-start;gap:6px;min-width:0;padding:12px 14px;border:1px solid var(--line);border-radius:14px;background:var(--soft);color:var(--ink);font:inherit;font-size:14px;font-weight:650;text-align:left;cursor:pointer}
    button.ac2-v3-fix:hover{border-color:var(--teal-line);background:var(--teal-soft)} button.ac2-v3-fix small{font-size:12px;font-weight:400;line-height:1.5;color:var(--ink-3)} .ac2-v3-fix .ac2-ic{color:var(--teal)} .ac2-v3-fix[data-tone=berry] .ac2-ic{color:var(--berry)}
    button.ac2-v3-fix[aria-pressed=true]{border-color:var(--teal);background:var(--teal-soft)}
    .ac2-v3-cols{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:28px;align-items:start} .ac2-v3-col{display:flex;flex-direction:column;gap:10px;min-width:0}
    .ac2-v3-h{margin:0;display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px;font-size:15px;font-weight:700;color:var(--ink)} .ac2-v3-h small{font-size:12px;font-weight:500;color:var(--ink-3)} .ac2-v3-h .ac2-sbtn{margin-left:auto}
    .ac2-v3-part{display:flex;flex-direction:column;gap:6px;min-width:0;padding-top:12px;border-top:1px solid var(--line2)} .ac2-v3-part:first-child{padding-top:0;border-top:0}
    .ac2-v3-rows{display:flex;flex-direction:column;min-width:0} .ac2-v3-row{min-width:0;border-bottom:1px solid var(--line2);border-radius:10px;transition:background .5s} .ac2-v3-row:last-child{border-bottom:0}
    .ac2-v3-row.ac2-v3-flash{background:var(--mark)} .ac2-v3-rowline{display:flex;align-items:center;gap:8px;min-width:0}
    button.ac2-v3-rowhead{flex:1 1 auto;min-width:0;display:flex;align-items:flex-start;gap:10px;padding:10px 4px;border:0;border-radius:10px;background:transparent;color:var(--ink);font:inherit;text-align:left;cursor:pointer} button.ac2-v3-rowhead:hover{background:var(--soft)}
    .ac2-v3-rowdot{width:8px;height:8px;flex:none;margin-top:8px;border-radius:50%;background:var(--dot)} .ac2-v3-rowdot[data-tone=berry]{background:var(--berry)} .ac2-v3-rowdot[data-tone=blu]{background:var(--blu)} .ac2-v3-rowdot[data-tone=warn]{background:var(--warn)}
    .ac2-v3-rowmain{flex:1 1 auto;min-width:0;display:flex;flex-direction:column;gap:3px} .ac2-v3-rowtext{font-size:14.5px;line-height:1.6;overflow-wrap:anywhere;white-space:pre-wrap} .ac2-v3-rowhead[aria-expanded=false] .ac2-v3-rowtext{display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden}
    .ac2-v3-rowmeta{display:flex;flex-wrap:wrap;align-items:center;gap:4px 8px;font-size:12px;line-height:1.5;color:var(--ink-3)} .ac2-v3-rowmeta .ac2-tag{font-size:11px;padding:1px 6px}
    .ac2-v3-rowopen{display:flex;flex-direction:column;gap:8px;min-width:0;padding:2px 4px 12px 22px} .ac2-v3-masked{display:inline-flex;align-items:center;gap:6px;font-size:13.5px;color:var(--berry)} .ac2-v3-masked .ac2-ic{width:15px;height:15px}
    .ac2-v3-rowslot:empty{display:none} .ac2-v3-rowslot{min-width:0;padding:0 4px 12px 22px} .ac2-v3-rowline>button.ac2-sbtn{flex:none;white-space:nowrap} .ac2-v3-tl .ac2-v3-rowslot{padding-left:2px}
    .ac2-pop-head button.ac2-v3-icon{width:32px;height:32px;border-color:transparent;background:transparent} .ac2-v3-home .ac2-list .ac2-item{padding:10px 4px}
    .ac2-v3-tl{position:relative;padding-left:18px} .ac2-v3-tl:before{content:"";position:absolute;left:5px;top:12px;bottom:12px;width:2px;border-radius:2px;background:var(--teal-line)}
    .ac2-v3-tl .ac2-v3-row{position:relative} .ac2-v3-tl .ac2-v3-rowdot{position:absolute;left:-17px;top:9px;box-shadow:0 0 0 3px var(--paper)} .ac2-v3-tl button.ac2-v3-rowhead{padding-left:2px} .ac2-v3-tl .ac2-v3-rowopen{padding-left:2px}
    .ac2-v3-group{display:inline-flex;align-self:flex-start;max-width:100%;margin-top:6px;padding:2px 10px;border-radius:999px;background:var(--soft-2);color:var(--ink-2);font-size:12px;font-weight:650;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-v3-empty{padding:14px;border:1px dashed var(--line);border-radius:14px;font-size:13.5px;line-height:1.6;color:var(--ink-3)}
    .ac2-v3-onb{display:flex;flex-direction:column;gap:4px;min-width:0;padding:20px;border:1px solid var(--teal-line);border-radius:20px;background:var(--paper)} .ac2-v3-onb h2{margin:0 0 4px;font-size:20px;line-height:1.35;font-weight:750}
    .ac2-v3-step{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;padding:10px 0;border-top:1px solid var(--line2)} .ac2-v3-step>.ac2-main{flex:1 1 200px}
    .ac2-v3-stepno{width:28px;height:28px;flex:none;display:inline-flex;align-items:center;justify-content:center;border-radius:50%;background:var(--soft-2);color:var(--ink-2);font-size:13px;font-weight:700} .ac2-v3-stepno[data-done=true]{background:var(--teal-soft);color:var(--teal)} .ac2-v3-stepno .ac2-ic{width:15px;height:15px}
    .ac2-v3-pagehead{display:flex;flex-wrap:wrap;align-items:flex-end;justify-content:space-between;gap:10px 16px;min-width:0} .ac2-v3-pagehead h1{margin:0;font-size:22px;line-height:1.3;font-weight:750}
    .ac2-v3-why{display:grid;grid-template-columns:minmax(0,1fr) auto;gap:4px 12px;align-items:center;font-size:13px} .ac2-v3-why .ac2-meter{grid-column:1/-1;margin:0 0 6px}
    .ac2-v3-hist{display:flex;flex-wrap:wrap;align-items:center;gap:6px 12px;width:100%;min-height:48px;padding:8px 4px;border:0;border-radius:10px;background:transparent;color:var(--ink);font:inherit;font-size:13.5px;text-align:left;cursor:pointer} button.ac2-v3-hist:hover{background:var(--soft)}
    .ac2-v3-hist>span:first-child{flex:1 1 160px;min-width:0} .ac2-v3-block{white-space:pre-wrap;word-break:break-word;font-size:13.5px;line-height:1.7;max-height:60vh;overflow:auto}
    .ac2-section{display:flex;flex-direction:column;gap:14px;min-width:0;max-width:100%}
    .ac2-seg{display:inline-flex;flex-wrap:wrap;gap:2px;padding:3px;border-radius:var(--rs);background:var(--hover);max-width:100%}
    .ac2-seg button{min-height:30px;padding:0 10px;border:0;border-radius:var(--rx);background:transparent;color:var(--ink2);font-size:12px;cursor:pointer;font-family:inherit}
    .ac2-seg button[aria-pressed=true]{background:var(--panel);color:var(--accink);font-weight:700;box-shadow:0 1px 3px rgba(16,25,48,.09)}
    #ac2-pre-kind{align-self:flex-start}
    .ac2-place-seg{flex-wrap:wrap;width:fit-content;max-width:100%;margin-bottom:8px} .ac2-stab{font-size:16px;font-weight:700}
    /* UI v2.2 visual parity (pass 1): icons, KPI cards, the five-step flow, split cards, diagrams */
    .ac2-ic{width:18px;height:18px;flex:none;vertical-align:middle}
    .ac2-sdot{display:inline-block;width:6px;height:6px;border-radius:50%;background:var(--mute);flex:none} .ac2-sdot[data-tone=ok]{background:var(--ok)} .ac2-sdot[data-tone=bad]{background:var(--bad)} .ac2-sdot[data-tone=warn]{background:var(--warn)} .ac2-sdot[data-tone=acc]{background:var(--acc)}
    .ac2-mono{font-family:ui-monospace,"IBM Plex Mono","Cascadia Code",Consolas,monospace;letter-spacing:0}
    button.ac2-ibtn{display:inline-flex;align-items:center;justify-content:center;gap:6px}
    .ac2-kpis{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:16px}
    .ac2-kpi{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;align-items:center;justify-content:space-between;gap:10px;min-width:0}
    .ac2-kpi h3{margin:0;font-size:13px;color:var(--ink2);font-weight:550} .ac2-kpi small{font-size:12.5px;color:var(--ink2)}
    .ac2-big{font-size:25px;line-height:1.35;letter-spacing:-.04em;font-weight:700;margin:5px 0 2px;white-space:nowrap;display:flex;align-items:center;gap:9px}
    .ac2-big .ac2-sdot{width:8px;height:8px}
    .ac2-chart{width:44px;height:44px;flex:none} .ac2-chart.ac2-dim{opacity:.35}
    .ac2-t-ok{color:var(--okink)} .ac2-t-warn{color:var(--warnink)} .ac2-t-bad{color:var(--bad)} .ac2-t-acc{color:var(--accink)} .ac2-t-mute{color:var(--mute)}
    .ac2-cardhead{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:10px;margin-bottom:8px} .ac2-cardhead h2{margin:0;font-size:16px;font-weight:650;color:var(--ink);display:flex;align-items:center;gap:8px}
    .ac2-card2{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;flex-direction:column;gap:8px;min-width:0;max-width:100%} .ac2-card2 .ac2-list{border:0;border-radius:0}
    .ac2-kpi button.ac2-sbtn{margin-top:8px}
    .ac2-start-step{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;padding:10px 0;border-top:1px solid var(--line2)} .ac2-start-step>.ac2-main{flex:1 1 220px}
    .ac2-flow{display:flex;align-items:center;gap:8px} .ac2-flow>.ac2-ic{color:var(--mute);width:16px}
    button.ac2-step{flex:1;min-width:0;display:flex;flex-direction:column;align-items:flex-start;gap:9px;padding:14px;border:1px solid var(--line);border-radius:var(--rs);background:var(--soft);color:var(--ink2);font:inherit;font-size:13px;cursor:pointer;text-align:left}
    button.ac2-step:hover{border-color:var(--accbd)} button.ac2-step.ac2-chosen{border-color:var(--acc);background:var(--accbg)}
    .ac2-step-name{display:flex;align-items:center;gap:8px;font-weight:550} .ac2-step b{font-size:19px;line-height:1.25;color:var(--ink)}
    .ac2-step.ac2-off{border-style:dashed;color:var(--mute)} .ac2-step.ac2-off b{color:var(--mute);font-size:16px}
    .ac2-step .ac2-meter{width:100%;height:3px;margin:0}
    .ac2-summary{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:10px;margin-top:8px;padding:10px 14px;border-radius:var(--rs);background:var(--soft);font-size:13px;color:var(--ink2)}
    button.ac2-link-btn{display:inline-flex;align-items:center;gap:4px;border:0;background:transparent;color:var(--accink);font:inherit;font-size:13px;font-weight:600;cursor:pointer;padding:4px}
    .ac2-split{display:grid;grid-template-columns:minmax(0,1.7fr) minmax(0,1fr);gap:16px;align-items:start}
    .ac2-actrow{display:flex;align-items:center;gap:12px;padding:8px 0;border-bottom:1px solid var(--line2)} .ac2-actrow:last-child{border-bottom:0}
    .ac2-actrow b{font-size:13px;font-weight:650} .ac2-actrow small{font-size:12.5px;color:var(--ink2)} .ac2-actrow time{margin-left:auto;font-size:12.5px;color:var(--mute);white-space:nowrap}
    .ac2-tile{width:32px;height:32px;flex:none;border-radius:var(--rs);display:inline-flex;align-items:center;justify-content:center;background:var(--hover);color:var(--ink2)}
    .ac2-tile[data-tone=acc]{background:var(--accbg);color:var(--acc)} .ac2-tile[data-tone=ok]{background:var(--okbg);color:var(--ok)} .ac2-tile[data-tone=warn]{background:var(--warnbg);color:var(--warn)} .ac2-tile[data-tone=sec]{background:var(--viobg);color:var(--vio)}
    .ac2-comp .ac2-stack{height:15px;margin:6px 0 10px;gap:2px;background:var(--hover)} .ac2-comp .ac2-stack>i+i{border-left:0}
    button.ac2-comprow{display:flex;align-items:center;justify-content:space-between;width:100%;padding:11px 2px;border:0;border-bottom:1px solid var(--line2);border-radius:0;background:none;color:var(--ink2);font:inherit;font-size:13px;cursor:pointer}
    button.ac2-comprow:last-child{border-bottom:0;border-top:1px dashed var(--line)} button.ac2-comprow:hover{color:var(--accink)}
    .ac2-comprow>span{display:flex;align-items:center;gap:8px} .ac2-comprow b{color:var(--ink)}
    details.ac2-fold>summary{cursor:pointer;font-weight:600;font-size:13px;color:var(--ink2);min-height:28px;display:flex;align-items:center}
    details.ac2-fold[open]>summary{margin-bottom:8px}
    .ac2-caps{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(220px,100%),1fr));gap:16px}
    .ac2-cap{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;flex-direction:column;gap:6px;min-width:0}
    .ac2-cap .ac2-big{font-size:22px;margin:0} .ac2-cap .ac2-meter{height:8px}
    .ac2-diagram{--tracks:repeat(5,minmax(0,1fr));display:flex;flex-direction:column;gap:8px}
    .ac2-prompt,.ac2-braces{display:grid;grid-template-columns:var(--tracks);gap:5px}
    .ac2-block{padding:15px 5px;border:1px solid var(--line);background:var(--soft);border-radius:var(--rs);text-align:center;font-size:13px;font-weight:600;color:var(--ink2)}
    .ac2-block.ac2-mem{background:var(--accbg);border-color:var(--accbd);color:var(--accink)}
    .ac2-braces{text-align:center;font-size:12px} .ac2-braces>span:before{content:"";display:block;height:7px;border:1px solid currentColor;border-top:0;margin-bottom:5px}
    .ac2-ttl{position:relative;height:10px;border-radius:3px;background:var(--hover)} .ac2-ttl>i{position:absolute;left:0;top:0;bottom:0;border-radius:3px;background:var(--ok)} .ac2-ttl>b{position:absolute;top:-3px;bottom:-3px;width:2px;background:var(--ink2)}
    .ac2-choices{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(170px,100%),1fr));gap:8px}
    button.ac2-choice{padding:14px;display:grid;gap:9px;justify-items:start;align-content:start;text-align:left;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);color:var(--ink2);font:inherit;font-size:13px;cursor:pointer;min-width:0}
    button.ac2-choice:hover{border-color:var(--accbd)} button.ac2-choice[aria-pressed=true]{border-color:var(--acc);background:var(--accbg);color:var(--accink)}
    button.ac2-choice b{color:var(--ink);font-size:14px} button.ac2-choice svg{max-width:100%}
    .ac2-load{display:flex;align-items:center;gap:4px;font-size:12px} .ac2-load i{width:13px;height:6px;border-radius:1px;background:var(--line)} .ac2-load i[data-on=true]{background:var(--acc)}
    .ac2-stack{display:flex;height:12px;border-radius:var(--rx);overflow:hidden;background:var(--hover)} .ac2-stack>i{display:block;height:100%} .ac2-stack>i+i{border-left:2px solid var(--panel)}
    .ac2-legend{display:flex;flex-wrap:wrap;gap:6px 14px;font-size:12px;color:var(--ink2)} .ac2-legend>span{display:inline-flex;align-items:center;gap:6px} .ac2-key{display:inline-block;width:9px;height:9px;border-radius:2px;flex:none}
    .ac2-net{display:flex;align-items:center;gap:8px} .ac2-node{flex:1;min-width:0;border:1px solid var(--line);border-radius:var(--r);background:var(--soft);padding:14px;text-align:center;display:flex;flex-direction:column;gap:4px}
    .ac2-link{flex:none;width:11%;min-width:64px;text-align:center;font-size:12px;font-family:ui-monospace,Consolas,monospace;color:var(--okink)} .ac2-link svg{display:block;width:100%;height:16px;color:var(--ok)}
    .ac2-node{align-items:center;justify-content:center;min-height:120px} .ac2-node .ac2-ic{width:24px;height:24px;color:var(--acc)}
    .ac2-body{padding-bottom:84px}
    .ac2-heat{display:grid;grid-template-columns:repeat(10,minmax(0,1fr));gap:3px} .ac2-heat i{display:block;height:10px;border-radius:2px;background:var(--hover)} .ac2-heat i[data-hit=true]{background:var(--acc)}
    /* relationship graph */
    .ac2-rel{display:grid;grid-template-columns:minmax(0,62fr) minmax(0,38fr);gap:14px;align-items:start}
    .ac2-relmap{padding:0;overflow:hidden} .ac2-relsvg{display:block;width:100%;height:clamp(460px,calc(100vh - 280px),620px);user-select:none;background:radial-gradient(var(--line) 1px,transparent 1.3px) center/17px 17px,var(--surf2)}
    .ac2-relstage{position:relative;touch-action:none;overflow:hidden;cursor:grab} .ac2-relstage:active{cursor:grabbing}
    .ac2-rel-ctl{right:12px;bottom:12px;gap:4px;padding:4px;align-items:center;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);box-shadow:0 2px 8px rgba(16,25,48,.12)} .ac2-rel-ctl button.ac2-btn{min-height:32px;min-width:36px;padding:0 8px;font-size:13px}
    .ac2-rel-zoom{min-width:44px;padding:0 4px;text-align:center;font-size:12px;font-weight:650;color:var(--ink2);font-variant-numeric:tabular-nums}
    .ac2-rel-toggles{display:flex;flex-wrap:wrap;gap:8px;align-items:center}
    .ac2-rel-chip{display:inline-flex;align-items:center;gap:10px;padding:6px 10px 6px 12px;border:1px solid var(--line);border-radius:999px;background:var(--panel);flex:0 0 auto;min-height:38px;max-width:100%}
    .ac2-rel-chip>.ac2-top{gap:10px;align-items:center;flex-wrap:nowrap} .ac2-rel-chip .ac2-main{flex:0 1 auto;min-width:0;white-space:nowrap;margin:0;cursor:pointer}
    .ac2-rel-chip:has([aria-checked=true]){border-color:var(--accbd);background:var(--accbg)}
    .ac2-rel-cnt{display:inline-block;min-width:20px;padding:1px 7px;border-radius:999px;background:var(--soft);color:var(--ink2);font-size:11px;font-weight:700;text-align:center;font-variant-numeric:tabular-nums}
    .ac2-rel-cnt:empty{display:none}
    .ac2-relsvg .rel-other{fill:var(--warnbg);stroke:var(--warn);stroke-width:1.5}
    .ac2-shapekey{display:inline-block;flex:none;width:14px;height:10px;border:1.5px solid var(--accbd);background:var(--panel)} .ac2-shapekey[data-k=person]{width:11px;height:11px;border-radius:50%} .ac2-shapekey[data-k=place]{border-color:var(--okbd);background:var(--okbg);border-radius:3px} .ac2-shapekey[data-k=other]{border-color:var(--warn);background:var(--warnbg);border-radius:999px}
    .ac2-relbar{display:flex;flex-wrap:wrap;align-items:center;gap:10px 18px} .ac2-relpick{display:flex;align-items:center;gap:8px;min-width:0;max-width:100%} .ac2-relpick select{width:auto;min-height:36px;max-width:min(260px,100%)}
    .ac2-relsvg .rel-quiet{opacity:0;transition:opacity .12s} .ac2-relsvg [data-graph]:hover .rel-quiet,.ac2-relsvg [data-graph]:focus-visible .rel-quiet{opacity:1}
    .ac2-relscroll{max-height:300px;overflow:auto;padding:0 2px 12px} .ac2-relpanel{padding-bottom:18px}
    .ac2-relrec{display:flex;flex-direction:column;min-width:0;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);overflow:hidden}
    .ac2-relrec>button.ac2-relrec-head{width:100%;min-height:36px;padding:6px 10px;border:0;border-radius:0;background:transparent;color:var(--ink);display:flex;flex-direction:column;align-items:stretch;gap:4px;text-align:left}
    .ac2-relrec>button.ac2-relrec-head:not(:disabled):hover{background:var(--hover)} .ac2-relrec>button.ac2-relrec-head[aria-expanded=true]{background:var(--soft)}
    .ac2-relrec>button.ac2-relrec-head:disabled{cursor:not-allowed;color:var(--mute)}
    .ac2-relrec-line{display:flex;flex-wrap:wrap;gap:8px;align-items:center;min-width:0} .ac2-relrec-line>.ac2-relrec-ic{margin-left:auto;width:16px;height:16px;flex:none;color:var(--mute)}
    .ac2-relrec-prev{display:block;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:var(--ink2);font-size:12px}
    .ac2-relrec-body{display:flex;flex-direction:column;gap:6px;padding:10px 12px;border-top:1px solid var(--line);background:var(--panel);color:var(--ink)}
    .ac2-relrec-body .ac2-text{font-size:14px} .ac2-relrec-foot{display:flex;flex-wrap:wrap;align-items:center;gap:8px}
    .ac2-relsvg [data-graph]{cursor:pointer;outline:none} .ac2-relsvg .ac2-dim{opacity:.22} .ac2-relsvg text{fill:var(--ink);font-size:15px;font-weight:650;font-family:inherit}
    .ac2-relsvg .rel-shape{fill:var(--panel);stroke:var(--accbd);stroke-width:1.5} .ac2-relsvg .rel-place{fill:var(--okbg);stroke:var(--okbd);stroke-width:1.5}
    .ac2-relsvg [aria-pressed=true] .rel-shape,.ac2-relsvg [data-graph]:focus-visible .rel-shape{stroke:var(--acc);stroke-width:3}
    .ac2-relsvg .rel-wire{fill:none;stroke:var(--acc);stroke-linecap:round} .ac2-relsvg .rel-bound{fill:none;stroke:var(--vio);stroke-width:2;stroke-dasharray:5 6}
    .ac2-relsvg [aria-pressed=true] .rel-wire{stroke-width:4} .ac2-relsvg .rel-badge{fill:var(--panel);stroke:var(--accbd)} .ac2-relsvg .rel-badge-sec{fill:var(--panel);stroke:var(--secbd)}
    .ac2-relsvg text.rel-count{font-size:11px;font-weight:700}
    .ac2-relsvg [data-graph=node]{cursor:grab} .ac2-relsvg [data-graph=node]:active{cursor:grabbing}
    .ac2-relsvg [data-quiet=true] .rel-wire{transition:opacity .15s} .ac2-relsvg [data-quiet=true]:hover .rel-wire,.ac2-relsvg [data-quiet=true]:focus-visible .rel-wire{opacity:.85}
    .ac2-relsvg.ac2-secfocus [data-shared-only=true]{opacity:.22}
    .ac2-veil{filter:blur(5px);user-select:none}
    /* body rhythm */
    .ac2-wheel{display:block;width:min(100%,350px);max-width:350px;margin:0 auto} .ac2-wheel text{fill:var(--ink);font-family:inherit}
    .ac2-wheel-note{text-align:center;font-size:12.5px;color:var(--ink2);margin:8px 0 10px}
    .ac2-wheel-legend{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:8px 18px;font-size:12px;color:var(--ink2);max-width:360px;margin:0 auto}
    .ac2-wheel-legend .ac2-kv{font-size:12px;flex-wrap:nowrap;align-items:center} .ac2-wheel-legend .ac2-kv>span:first-child{display:inline-flex;align-items:center;gap:6px;color:var(--ink)}
    .ac2-wheel-legend i{display:inline-block;width:10px;height:10px;border-radius:3px;flex:none}
    .ac2-wheel-legend .ac2-wheel-ov-row{grid-column:1 / -1;padding-top:6px;border-top:1px solid var(--line2)}
    .ac2-wheel-legend i.ac2-wheel-ov-ic{width:8px;height:8px;border-radius:1.5px;transform:rotate(45deg);background:var(--wh-fer);margin:0 1px}
    /* body screen: settings card, toolbar, person picker and the add-person dialog */
    .ac2-person-tools{display:flex;flex-wrap:wrap;align-items:center;gap:8px} .ac2-person-tools>.ac2-help{flex:1 1 240px;min-width:0}
    .ac2-person-tools button.ac2-btn{display:inline-flex;align-items:center;gap:6px}
    .ac2-person-tools button.ac2-btn-soft{background:var(--accbg);border-color:var(--accbd);color:var(--accink);font-weight:650;cursor:pointer} .ac2-person-tools button.ac2-btn-soft:hover:not(:disabled){border-color:var(--acc);background:var(--accbg)}
    .ac2-person-bar{gap:10px} .ac2-person-chips{display:flex;flex-wrap:wrap;gap:6px}
    button.ac2-person-chip{display:inline-flex;align-items:center;gap:8px;min-height:36px;max-width:100%;padding:0 6px 0 12px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink2);font:inherit;font-size:13px;cursor:pointer}
    button.ac2-person-chip:hover{border-color:var(--accbd)} button.ac2-person-chip[aria-pressed=true]{border-color:var(--acc);background:var(--accbg);color:var(--accink);font-weight:650}
    .ac2-person-chip>span{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0} .ac2-person-chip>small{flex:none;font-size:11.5px;font-weight:600;padding:2px 7px;border-radius:var(--rx);background:var(--hover);color:var(--ink2)}
    .ac2-person-chip>small[data-tone=acc]{background:var(--accbg);color:var(--accink)} .ac2-person-chip>small[data-tone=warn]{background:var(--warnbg);color:var(--warnink)} .ac2-person-chip>small[data-tone=ok]{background:var(--okbg);color:var(--okink)} .ac2-person-chip>small[data-tone=mute]{background:var(--graybg);color:var(--mute)}
    button.ac2-person-chip[aria-pressed=true]>small{background:var(--panel)}
    .ac2-modal-bg{position:fixed;inset:0;z-index:30;display:flex;align-items:center;justify-content:center;padding:16px;background:rgba(16,24,40,.45)}
    [data-theme=dark] .ac2-modal-bg{background:rgba(0,0,0,.6)}
    .ac2-modal{width:100%;max-width:460px;max-height:calc(100vh - 32px);max-height:calc(100dvh - 32px);display:flex;flex-direction:column;gap:10px;padding:16px;background:var(--panel);color:var(--ink);border:1px solid var(--line);border-radius:var(--r);box-shadow:0 12px 32px rgba(16,25,48,.22)}
    .ac2-modal input[type=search]{flex:none;width:100%}
    .ac2-modal-list{max-height:50vh;overflow:auto;display:flex;flex-direction:column;border:1px solid var(--line2);border-radius:var(--rs)}
    .ac2-modal-row{display:flex;align-items:center;gap:10px;padding:8px 12px;border-bottom:1px solid var(--line2);font-size:14px} .ac2-modal-row:last-child{border-bottom:0} .ac2-modal-row>span{flex:1;min-width:0;overflow-wrap:anywhere}
    /* chats: two cards a row, a three-way stats line */
    .ac2-chatgrid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:14px;align-items:start}
    .ac2-chatgrid>.ac2-item{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;gap:12px} .ac2-chatgrid>.ac2-item[aria-current=true]{border-color:var(--accbd);background:var(--panel)}
    .ac2-chat-stats{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));text-align:center;padding:8px 0;border-top:1px solid var(--line2);border-bottom:1px solid var(--line2)}
    .ac2-chat-stats>div+div{border-left:1px solid var(--line)} .ac2-chat-stats b{display:block;font-size:19px;font-weight:650;color:var(--ink);font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace} .ac2-chat-stats small{font-size:12px;color:var(--mute)}
    .ac2-spark{display:flex;align-items:flex-end;gap:3px;height:33px;width:94px;flex:none}
    .ac2-preg{display:flex;flex-direction:column;gap:6px;font-size:12px;color:var(--ink2)}
    .ac2-pstages{display:grid;text-align:center;gap:0} .ac2-pstages>div{display:flex;flex-direction:column;gap:2px;border-left:1px solid var(--line)} .ac2-pstages>div:first-child{border-left:0}
    .ac2-pbar{position:relative;height:18px;display:flex;background:var(--hover);border-radius:var(--rx)} .ac2-pbar>i{display:block;height:100%}
    .ac2-pbar .p-past{background:var(--ok)} .ac2-pbar .p-now{background:var(--acc)} .ac2-pbar .p-est{background:var(--warnbg);outline:1.5px dashed var(--warn);outline-offset:-1.5px}
    .ac2-pbar .p-ahead{flex:auto;background:repeating-linear-gradient(135deg,var(--accbd) 0 2px,var(--accbg) 2px 4px)}
    .ac2-pmark{position:absolute;top:50%;width:13px;height:13px;transform:translate(-50%,-50%);border-radius:50%;background:var(--panel);border:3px solid var(--acc)} .ac2-pmark[data-tone=warn]{border-color:var(--warn)}
    .ac2-pterm{position:absolute;top:-4px;height:26px;border-left:1px solid var(--ink)}
    .ac2-pticks{position:relative;height:20px;color:var(--mute)} .ac2-pticks>span{position:absolute;transform:translateX(-50%);white-space:nowrap} .ac2-pticks>span:first-child{transform:none} .ac2-pticks>span:last-child{transform:translateX(-100%)}
    .ac2-lock{background:var(--soft);border:1px dashed var(--warn);border-radius:var(--rs);padding:10px 12px;display:flex;flex-direction:column;gap:8px}
    /* body: settings full width above the direct record, levels as pill strips */
    .ac2-body-cols{display:flex;flex-direction:column;gap:14px}
    .ac2-body-cols>.ac2-box{min-width:0;gap:12px}
    .ac2-body-core{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:12px 16px;align-items:start}
    .ac2-body-rec{display:grid;grid-template-columns:minmax(180px,1fr) minmax(220px,1.4fr) auto;gap:12px 14px;align-items:end}
    .ac2-body-rec>.ac2-acts{justify-content:flex-end}
    .ac2-body-sliders,.ac2-body-traits{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px 16px;margin:10px 0}
    .ac2-range{display:flex;flex-direction:column;gap:6px;min-width:0;padding:10px 12px;border:1px solid var(--line2);border-radius:var(--rs);background:var(--panel)}
    .ac2-range-head{display:flex;flex-wrap:wrap;align-items:center;gap:6px 8px;min-width:0} .ac2-range-head>.ac2-help{flex:1 1 auto;min-width:0}
    .ac2-range-val{font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace;font-variant-numeric:tabular-nums;font-size:12.5px;font-weight:650;color:var(--accink);background:var(--accbg);border-radius:var(--rx);padding:2px 8px;white-space:nowrap}
    .ac2-range input[type=range]{width:100%;height:26px;margin:0;padding:0;border:0;background:transparent;accent-color:var(--acc);cursor:pointer}
    .ac2-range input[type=number]{width:100%} .ac2-range-custom input{height:auto;margin:0;padding:0;accent-color:var(--acc)}
    .ac2-range-ticks{display:flex;justify-content:space-between;gap:8px;font-size:11.5px;color:var(--mute);font-variant-numeric:tabular-nums}
    .ac2-range-custom{display:flex;align-items:center;gap:6px;font-size:12.5px;color:var(--ink2);cursor:pointer;width:max-content;max-width:100%}
    .ac2-trait-row{display:flex;flex-direction:column;gap:6px;min-width:0}
    .ac2-trait-row .ac2-lvl-group{display:flex;flex-wrap:wrap} .ac2-trait-row .ac2-lvl-btn{flex:1 1 auto;min-width:56px;padding:4px 10px}
    .ac2-lvl-list{display:flex;flex-direction:column;gap:10px}
    @media (min-width:900px){.ac2-lvl-list{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px 24px} .ac2-lvl-list>.ac2-help{grid-column:1/-1} .ac2-lvl-list>.ac2-lvl-row{grid-template-columns:1fr;gap:6px}}
    .ac2-lvl-row{display:grid;grid-template-columns:minmax(108px,auto) minmax(0,1fr);gap:8px 12px;align-items:center}
    .ac2-lvl-head{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0}
    .ac2-lvl-group{display:grid;grid-template-columns:repeat(auto-fit,minmax(52px,1fr));gap:6px}
    .ac2-lvl-btn{min-height:34px;padding:4px 6px;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-family:inherit;font-size:12.5px;font-weight:600;line-height:1.2;cursor:pointer;text-align:center;white-space:nowrap;transition:background .12s,border-color .12s}
    .ac2-lvl-btn:hover{border-color:var(--accbd)}
    .ac2-lvl-btn[aria-pressed=true]{background:var(--accbg);border-color:var(--accbd);color:var(--accink);font-weight:700}
    .ac2-body-facts{max-height:280px;overflow:auto;display:flex;flex-direction:column;gap:8px}
    .ac2-body-fact{padding:8px 10px;border:1px solid var(--line2);border-radius:var(--rs);background:var(--panel)}
    .ac2-body-divider{border-top:1px solid var(--line);padding-top:12px;margin-top:4px;display:flex;flex-direction:column;gap:10px}
    @media (max-width:920px){.ac2-body-core{grid-template-columns:repeat(2,minmax(0,1fr))}}
    @media (max-width:760px){.ac2-body-sliders,.ac2-body-traits{grid-template-columns:1fr}}
    @media (max-width:640px){.ac2-body-rec{grid-template-columns:1fr}}
    @media (max-width:560px){.ac2-lvl-row{grid-template-columns:1fr} .ac2-body-core{grid-template-columns:1fr}}
    /* UI v3 slice 2: 기억 (two panes from 1080px, rows that open in place, one search), 인물 (four parts), the calm graph */
    .ac2-v3-seg{display:inline-flex;flex-wrap:wrap;gap:2px;padding:4px;border-radius:14px;background:var(--soft-2);max-width:100%;min-width:0;align-self:flex-start}
    .ac2-v3-seg button{flex:none;min-height:38px;padding:0 16px;border:0;border-radius:11px;background:transparent;color:var(--ink-2);font:inherit;font-size:14px;white-space:nowrap;cursor:pointer}
    .ac2-v3-seg button:hover{color:var(--ink)} .ac2-v3-seg button[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 4px var(--shadow)}
    .ac2-v3-seg.ac2-v3-seg-s{align-self:stretch;display:flex;margin:0 6px} .ac2-v3-seg.ac2-v3-seg-s button{flex:1 1 0;min-height:32px;padding:0 6px;font-size:12.5px}
    .ac2-v3-mempanes{display:flex;flex-direction:column;gap:14px;min-width:0} .ac2-v3-memside{display:none}
    .ac2-v3-memmain{display:flex;flex-direction:column;gap:12px;min-width:0;background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:20px} .ac2-v3-memmain>.ac2-v3-search{flex:none;width:100%}
    .ac2-v3-memtop{display:flex;flex-direction:column;gap:8px;min-width:0} .ac2-v3-chips{display:flex;flex-wrap:wrap;gap:6px;align-items:center;min-width:0}
    button.ac2-v3-chip{display:inline-flex;align-items:center;gap:6px;min-height:36px;max-width:100%;padding:0 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:13px;white-space:nowrap;cursor:pointer}
    button.ac2-v3-chip:hover{border-color:var(--teal-line)} button.ac2-v3-chip[aria-pressed=true]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal);font-weight:700} .ac2-v3-chip b{font-weight:600;font-variant-numeric:tabular-nums;opacity:.8} .ac2-v3-chip .ac2-ic{width:15px;height:15px}
    .ac2-v3-memtools{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0;max-width:100%} .ac2-v3-memtools .ac2-v3-seg.ac2-v3-seg-s{flex:0 1 auto;align-self:center;margin:0;padding:3px} .ac2-v3-memtools .ac2-v3-seg.ac2-v3-seg-s button{flex:0 1 auto;min-height:30px;padding:0 10px}
    @media (min-width:720px){.ac2-v3-plist .ac2-v3-kinds{gap:4px} .ac2-v3-plist .ac2-v3-kinds button.ac2-v3-chip{min-height:32px;padding:0 9px;gap:4px;font-size:12.5px} .ac2-v3-plist .ac2-v3-kinds .ac2-ic{width:13px;height:13px}}
    .ac2-v3-chips select{width:auto;min-height:36px;min-width:0;max-width:100%;border-radius:999px;border-color:var(--line);font-size:13px}
    .ac2-v3-sideh{margin:14px 0 4px;padding:0 10px;font-size:12px;font-weight:700;color:var(--ink-3)} .ac2-v3-sideh:first-child{margin-top:0}
    button.ac2-v3-sideitem{display:flex;align-items:center;gap:8px;width:100%;min-height:36px;padding:4px 10px;border:0;border-radius:10px;background:transparent;color:var(--ink-2);font:inherit;font-size:13.5px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-sideitem:hover{background:var(--soft-2);color:var(--ink)} button.ac2-v3-sideitem[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 3px var(--shadow)}
    .ac2-v3-sideitem>span{flex:1 1 auto;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-sideitem>b{flex:none;font-size:12px;font-weight:600;color:var(--ink-3);font-variant-numeric:tabular-nums} .ac2-v3-sideitem .ac2-ic{width:16px;height:16px}
    .ac2-v3-sech{margin:0;display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px;font-size:13.5px;font-weight:700;color:var(--ink)} .ac2-v3-sech small{font-size:12px;font-weight:500;color:var(--ink-3)} .ac2-v3-sech .ac2-sbtn{margin-left:auto}
    .ac2-v3-findsec{display:flex;flex-direction:column;gap:8px;min-width:0;padding-top:14px;border-top:1px solid var(--line2)} .ac2-v3-findsec:first-child,.ac2-v3-stream[data-find=false]>.ac2-v3-findsec{padding-top:0;border-top:0}
    .ac2-v3-ents{display:flex;flex-wrap:wrap;gap:8px;min-width:0}
    button.ac2-v3-ent{display:inline-flex;align-items:center;gap:8px;min-height:44px;max-width:100%;padding:4px 14px 4px 5px;border:1px solid var(--line);border-radius:999px;background:var(--soft);color:var(--ink);font:inherit;font-size:14px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-ent:hover{border-color:var(--teal-line);background:var(--teal-soft)} .ac2-v3-ent>span{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-ent small{flex:none;font-size:12px;color:var(--ink-3)}
    button.ac2-v3-ent.ac2-v3-setjump{border-radius:14px;padding:4px 14px} .ac2-v3-setjump .ac2-ic{width:16px;height:16px;color:var(--teal)}
    .ac2-v3-ava{flex:none;display:inline-flex;align-items:center;justify-content:center;width:34px;height:34px;border-radius:50%;background:var(--teal-soft);color:var(--teal);font-size:14px;font-weight:700} .ac2-v3-ava .ac2-ic{width:17px;height:17px}
    .ac2-v3-ava[data-k=place]{border-radius:10px;background:var(--blubg);color:var(--blu)} .ac2-v3-ava[data-k=other]{border-radius:10px;background:var(--warn-soft);color:var(--warn)}
    .ac2-v3-ava.ac2-v3-ava-l{width:56px;height:56px;font-size:22px} .ac2-v3-ava.ac2-v3-ava-l[data-k=place],.ac2-v3-ava.ac2-v3-ava-l[data-k=other]{border-radius:16px} .ac2-v3-ava-l .ac2-ic{width:26px;height:26px}
    .ac2-v3-turnbadge{flex:none;margin-top:2px;padding:1px 8px;border-radius:999px;background:var(--soft-2);color:var(--ink-2);font-size:12px;font-weight:650;white-space:nowrap}
    mark.ac2-v3-mark{background:var(--mark);color:inherit;border-radius:3px;padding:0 1px}
    .ac2-v3-mem .ac2-v3-rowline{align-items:flex-start} .ac2-v3-mem .ac2-v3-rowline>.ac2-check{margin:12px 0 0 2px}
    .ac2-v3-memlabel{font-size:12.5px;line-height:1.5;color:var(--ink-3)} .ac2-v3-mem[data-secret=true] .ac2-v3-memlabel{color:var(--berry)} .ac2-v3-mem[data-hold=mute] .ac2-v3-rowtext{color:var(--ink-3)}
    .ac2-v3-mem[data-open=true]{background:var(--soft);border-bottom-color:transparent} .ac2-v3-mem[data-open=true] button.ac2-v3-rowhead:hover{background:transparent}
    .ac2-v3-memopen{display:flex;flex-direction:column;gap:12px;min-width:0;padding:2px 10px 14px 4px} .ac2-v3-memopen:empty{display:none} .ac2-v3-mem .ac2-v3-rowslot{padding-right:10px}
    .ac2-v3-memsec{display:flex;flex-direction:column;gap:6px;min-width:0} .ac2-v3-memsec .ac2-panel{background:var(--paper);border:1px solid var(--line2)} .ac2-v3-memsec .ac2-list{border-color:var(--line2)}
    .ac2-v3-kvs{display:flex;flex-direction:column;min-width:0;padding:4px 12px;border:1px solid var(--line2);border-radius:var(--rs);background:var(--paper)}
    .ac2-v3-kvs .ac2-kv{font-size:13px;line-height:1.6;padding:6px 0;border-bottom:1px solid var(--line2);justify-content:flex-start} .ac2-v3-kvs .ac2-kv:last-child{border-bottom:0} .ac2-v3-kvs .ac2-kv>.ac2-help{flex:0 0 7.5em} .ac2-v3-kvs .ac2-kv>span:last-child{flex:1 1 12em;min-width:0}
    .ac2-v3-ro{display:flex;align-items:center;gap:8px;padding:8px 12px;border-radius:var(--rs);background:var(--soft-2);color:var(--ink-2);font-size:13px;line-height:1.5} .ac2-v3-ro .ac2-ic{width:15px;height:15px}
    .ac2-v3-turnhead{margin:12px 0 2px} .ac2-v3-turnhead:first-child{margin-top:0}
    .ac2-v3-pickbar{position:sticky;bottom:12px;z-index:11;display:flex;flex-direction:column;gap:8px;padding:10px 14px;border:1px solid var(--line);border-radius:16px;background:var(--paper);box-shadow:0 10px 30px var(--shadow)}
    .ac2-v3-pickline{display:flex;flex-wrap:wrap;align-items:center;gap:8px;min-width:0;font-size:14px} .ac2-v3-pickslot:empty{display:none}
    .ac2-v3-people{display:flex;flex-direction:column;gap:14px;min-width:0}
    .ac2-v3-ppanes{display:grid;grid-template-columns:260px minmax(0,1fr);gap:18px;align-items:start;min-width:0}
    .ac2-v3-plist{display:flex;flex-direction:column;gap:2px;min-width:0} .ac2-v3-plist input[type=search]{flex:none;width:100%;height:38px;margin-bottom:6px;border-radius:999px;border-color:var(--line)}
    button.ac2-v3-pitem{display:flex;align-items:center;gap:10px;width:100%;min-height:48px;padding:5px 10px 5px 6px;border:0;border-radius:12px;background:transparent;color:var(--ink);font:inherit;font-size:14px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-pitem:hover{background:var(--soft-2)} button.ac2-v3-pitem[aria-current=true]{background:var(--paper);box-shadow:0 1px 4px var(--shadow)}
    .ac2-v3-pitem>span:last-child{flex:1 1 auto;min-width:0;display:flex;flex-direction:column} .ac2-v3-pitem b{font-weight:650;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-pitem small{font-size:12px;color:var(--ink-3)}
    .ac2-v3-prof{display:flex;flex-direction:column;gap:18px;min-width:0;background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:22px}
    .ac2-v3-profhead{display:flex;flex-wrap:wrap;align-items:center;gap:12px 14px;min-width:0} .ac2-v3-profhead>.ac2-main{flex:1 1 180px} .ac2-v3-profhead h2{margin:0;font-size:22px;line-height:1.3;font-weight:750;overflow-wrap:anywhere}
    button.ac2-v3-pback{display:none}
    /* the graph: a quiet canvas, a 보기 설정 button on its top left and the zoom on its top right */
    .ac2-v3-graph .ac2-rel{grid-template-columns:minmax(0,1fr) minmax(0,380px);gap:16px} .ac2-v3-graph .ac2-relmap,.ac2-v3-graph .ac2-relpanel{border-radius:20px}
    .ac2-v3-graph .ac2-relsvg{background:var(--soft)}
    .ac2-v3-graph .ac2-relsvg .rel-shape{fill:var(--paper);stroke:var(--teal-line);stroke-width:1.5} .ac2-v3-graph .ac2-relsvg .rel-place{fill:var(--blubg);stroke:var(--blu)} .ac2-v3-graph .ac2-relsvg .rel-other{fill:var(--warn-soft);stroke:var(--warn)}
    .ac2-v3-graph .ac2-relsvg [aria-pressed=true] .rel-shape,.ac2-v3-graph .ac2-relsvg [data-graph]:focus-visible .rel-shape{stroke:var(--teal);stroke-width:3}
    .ac2-v3-graph .ac2-relsvg .rel-wire{stroke:var(--dot)} .ac2-v3-graph .ac2-relsvg .rel-bound{stroke:var(--berry)}
    .ac2-v3-graph .ac2-relsvg .rel-badge{fill:var(--paper);stroke:var(--teal-line)} .ac2-v3-graph .ac2-relsvg .rel-badge-sec{fill:var(--berry-soft);stroke:var(--secbd)} .ac2-v3-graph .ac2-relsvg .rel-tag-sec text.rel-count{fill:var(--berry)}
    .ac2-relsvg .rel-lock{fill:none;stroke:var(--berry);stroke-width:1.3;stroke-linecap:round;stroke-linejoin:round}
    button.ac2-v3-gopt{position:absolute;left:12px;top:12px;z-index:2;display:inline-flex;align-items:center;gap:6px;min-height:38px;padding:0 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:13px;font-weight:650;cursor:pointer;box-shadow:0 2px 8px var(--shadow)}
    button.ac2-v3-gopt:hover{color:var(--ink);border-color:var(--teal-line)} .ac2-v3-gopt .ac2-ic{width:16px;height:16px} .ac2-v3-gopt b{min-width:20px;padding:1px 6px;border-radius:999px;background:var(--teal-soft);color:var(--teal);font-size:11.5px;text-align:center} .ac2-v3-gopt b:empty{display:none}
    .ac2-ctl.ac2-v3-gzoom{top:12px;bottom:auto;right:12px;flex-wrap:nowrap;border-radius:999px;border-color:var(--line);background:var(--paper);box-shadow:0 2px 8px var(--shadow)} .ac2-v3-gzoom button.ac2-btn{border:0;border-radius:999px;background:transparent}
    .ac2-v3-gopts{display:flex;flex-direction:column;gap:10px;min-width:0} .ac2-v3-gopts .ac2-relpick{flex-wrap:wrap} .ac2-v3-gopts .ac2-relpick select{flex:1 1 auto;max-width:100%}
    .ac2-v3-gopts .ac2-rel-toggles{flex-direction:column;align-items:stretch;gap:2px} .ac2-v3-gopts .ac2-rel-chip,.ac2-v3-gopts .ac2-rel-chip:has([aria-checked=true]){border:0;border-radius:10px;background:transparent;padding:4px 2px}
    .ac2-v3-gopts .ac2-rel-chip>.ac2-top{width:100%;justify-content:space-between} .ac2-v3-gopts .ac2-rel-chip .ac2-main{flex:1 1 auto}
    .ac2-v3-gside{display:flex;flex-direction:column;gap:12px;min-width:0} .ac2-v3-graph .ac2-stats{grid-template-columns:repeat(auto-fit,minmax(84px,1fr));gap:6px}
    .ac2-v3-graph .ac2-stat{padding:8px 10px;border-radius:12px;border-color:transparent;font-size:12px} .ac2-v3-graph .ac2-stat>b{font-size:17px}
    /* 이름 정리 in two columns; 몸 상태 keeps its parts and takes the v3 shapes */
    .ac2-v3-names>.ac2-list{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));border-radius:20px} .ac2-v3-names>.ac2-list>.ac2-item{border-bottom:1px solid var(--line2);box-shadow:1px 0 0 var(--line2)}
    .ac2-v3-namebar{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px 12px;min-width:0}
    .ac2-v3-names .ac2-box{border-radius:20px} .ac2-v3-names .ac2-v3-alert{align-self:stretch}
    .ac2-v3-bodyx .ac2-box,.ac2-v3-bodyx .ac2-list{border-radius:20px;border-color:var(--line)} .ac2-v3-bodyx .ac2-list>.ac2-item{padding:18px;gap:14px}
    .ac2-v3-bodyx button.ac2-person-chip{min-height:40px;padding:0 8px 0 14px;border-radius:999px;border-color:var(--line)} .ac2-v3-bodyx button.ac2-person-chip[aria-pressed=true]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal)} .ac2-v3-bodyx .ac2-person-chip>small{border-radius:999px}
    .ac2-v3-bodyx .ac2-range,.ac2-v3-bodyx .ac2-body-fact{border-radius:14px;border-color:transparent;background:var(--soft)} .ac2-v3-bodyx .ac2-lvl-btn{border-radius:999px} .ac2-v3-bodyx .ac2-lvl-btn[aria-pressed=true]{background:var(--teal-soft);border-color:var(--teal-line);color:var(--teal)}
    .ac2-v3-bodyx .ac2-person-tools button.ac2-btn{border-radius:999px} .ac2-v3-bodyx .ac2-seg{border-radius:12px} .ac2-v3-bodyx .ac2-seg button{border-radius:9px} .ac2-v3-bodyx .ac2-lock{border-radius:14px;border-color:transparent;background:var(--warn-soft)}
    .ac2-v3-bodyx .ac2-pbar{border-radius:999px} .ac2-v3-bodyx .ac2-pbar>i:first-child{border-radius:999px 0 0 999px} .ac2-v3-bodyx .ac2-pbar>i.p-ahead{border-radius:0 999px 999px 0} .ac2-v3-bodyx .ac2-pbar>i.p-ahead:first-child{border-radius:999px}
    .ac2-wheelbox{justify-content:center} .ac2-wheelbox .ac2-wheel-note{display:none} .ac2-wheelbox .ac2-wheel-legend{width:100%;margin-top:10px}
    .ac2-box.ac2-next,.ac2-box.ac2-body-summary{background:var(--paper);border:1px solid var(--line);border-radius:16px;gap:16px;color:var(--ink)}
    .ac2-next-top{display:flex;flex-wrap:wrap;justify-content:space-between;align-items:flex-start;gap:8px} .ac2-next-num{font-size:34px;line-height:1.25;font-weight:750;color:var(--ink);font-variant-numeric:tabular-nums}
    .ac2-next-part{display:flex;flex-direction:column;gap:8px;border-top:1px solid var(--line2);padding-top:16px} .ac2-next-h{font-size:14px;font-weight:650;color:var(--ink)} .ac2-next .ac2-tag,.ac2-body-summary .ac2-tag{font-size:12.5px;padding:4px 10px}
    .ac2-next-src{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px;font-size:14px} .ac2-next-line{display:flex;flex-wrap:wrap;align-items:baseline;justify-content:space-between;gap:4px 12px;font-size:15px} .ac2-next>details,.ac2-body-summary>details{margin-top:auto}
    .ac2-v3-bodyx .ac2-wheel-legend i{border-radius:50%} .ac2-v3-bodyx .ac2-wheel-legend i.ac2-wheel-ov-ic{border-radius:1.5px}
    @media (min-width:1080px){
      .ac2-v3-mempanes{display:grid;grid-template-columns:232px minmax(0,1fr);gap:18px;align-items:start} .ac2-v3-memtop{display:none}
      .ac2-v3-memside{display:flex;flex-direction:column;gap:2px;position:sticky;top:76px;max-height:calc(100vh - 96px);overflow-y:auto;min-width:0;padding:2px}
    }
    @media (max-width:990px){.ac2-v3-graph .ac2-rel{grid-template-columns:1fr}}
    @media (max-width:719px){
      .ac2-v3-memmain,.ac2-v3-prof{padding:14px;border-radius:16px} .ac2-v3-seg{display:flex;align-self:stretch} .ac2-v3-seg button,.ac2-v3-seg.ac2-v3-seg-s button{flex:1 1 auto;min-width:0;max-width:100%;padding:0 4px;font-size:13px;overflow:hidden;text-overflow:ellipsis}
      .ac2-v3-ppanes{grid-template-columns:1fr} .ac2-v3-ppanes[data-view=list] .ac2-v3-prof{display:none} .ac2-v3-ppanes[data-view=profile] .ac2-v3-plist{display:none} button.ac2-v3-pback{display:inline-flex;align-self:flex-start}
      .ac2-v3-pickbar{bottom:calc(72px + env(safe-area-inset-bottom,0px))} .ac2-v3-memopen{padding-right:4px} .ac2-v3-kvs .ac2-kv>.ac2-help{flex-basis:100%}
      .ac2-v3-names>.ac2-list{grid-template-columns:1fr} .ac2-v3-bodyx .ac2-list>.ac2-item{padding:14px}
      button.ac2-v3-gopt{left:8px;top:8px} .ac2-ctl.ac2-v3-gzoom{right:8px;top:8px}
    }
    @media (max-width:990px){.ac2-rel{grid-template-columns:1fr} .ac2-kpis{grid-template-columns:repeat(2,minmax(0,1fr))} .ac2-split{grid-template-columns:1fr} .ac2-flow>.ac2-ic{width:11px} .ac2-v3-fixes{grid-template-columns:repeat(2,minmax(0,1fr))} .ac2-v3-cols{gap:20px}}
    @media (max-width:719px){
      .ac2-v3-rail{display:none} .ac2-top-bar{gap:4px;padding:8px} .ac2-top-bar .ac2-v3-search{display:none} .ac2-v3-only-m{display:inline-flex!important} .ac2-top-bar[data-back=true] .ac2-v3-theme-m{display:none!important}
      button.ac2-v3-icon{width:36px;height:36px;border-radius:10px} button.ac2-v3-chat{min-height:40px;padding:2px 6px 2px 10px;flex:1 1 auto;max-width:none} .ac2-v3-chat b{font-size:13.5px}
      button.ac2-v3-status{width:36px;min-height:36px;padding:0;justify-content:center} .ac2-v3-status>span{display:none} .ac2-v3-status .ac2-sdot{width:10px;height:10px}
      button.ac2-v3-back{min-height:36px;padding:0 6px 0 0;font-size:13.5px}
      .ac2-v3-subnav{padding:6px 8px;gap:2px} button.ac2-v3-subtab{flex:1 1 0;padding:0 4px;font-size:13px} .ac2-v3-long{display:none} .ac2-v3-short{display:inline}
      .ac2-bottom{display:flex;position:fixed;left:0;right:0;bottom:0;z-index:15;background:var(--paper);border-top:1px solid var(--line);padding:6px 6px max(6px,env(safe-area-inset-bottom,0px));gap:2px}
      .ac2-bottom button.ac2-v3-navbtn{flex:1 1 0;min-width:0;min-height:48px;padding:2px;gap:3px;font-size:11.5px;border-radius:12px;white-space:nowrap;overflow:hidden} .ac2-bottom button.ac2-v3-navbtn .ac2-ic{width:20px;height:20px}
      .ac2-bottom button.ac2-v3-navbtn[aria-pressed=true]{background:var(--teal-soft);box-shadow:none}
      .ac2-pop{left:0!important;right:0;top:auto!important;bottom:0;width:auto;max-height:78vh;border-radius:18px 18px 0 0;border-width:1px 0 0;padding:14px 14px calc(14px + env(safe-area-inset-bottom,0px))} .ac2-sheet-bg{background:rgba(10,12,15,.48)}
      .ac2-v3-toast{bottom:calc(72px + env(safe-area-inset-bottom,0px));width:max-content}
      .ac2-v3-headline{font-size:22px} .ac2-v3-paper{padding:14px;border-radius:16px;gap:16px} .ac2-v3-cols{grid-template-columns:1fr} .ac2-v3-fixes{gap:8px} button.ac2-v3-fix{padding:10px 12px;font-size:13.5px} .ac2-v3-onb{padding:14px;border-radius:16px}
      .ac2-v3-rowopen,.ac2-v3-rowslot{padding-left:4px} .ac2-v3-pagehead h1{font-size:20px} .ac2-leave-slot{padding:8px}
    }
    @media (max-width:760px){
      .ac2-body{padding:12px;padding-bottom:84px}
      .ac2-flow{display:grid;gap:6px} .ac2-flow>.ac2-ic{display:none} button.ac2-step{display:grid;grid-template-columns:1fr auto;align-items:center;padding:8px 12px;gap:6px} .ac2-step .ac2-meter{grid-column:1/-1} .ac2-step b{font-size:15px}
      .ac2-kpis{gap:8px} .ac2-kpi,.ac2-card2,.ac2-box,.ac2-chatgrid>.ac2-item{padding:14px} .ac2-big{font-size:20px} .ac2-chart{width:32px;height:32px}
      .ac2-caps{grid-template-columns:repeat(2,minmax(0,1fr));gap:8px} .ac2-cap{padding:12px} .ac2-cap .ac2-big{font-size:18px;flex-wrap:wrap;white-space:normal}
      button.ac2-sbtn{min-height:40px} .ac2-seg button{min-height:36px} button.ac2-sbtn.ac2-awbtn{min-height:36px;min-width:36px}
      .ac2-relsvg{height:360px} .ac2-net{flex-direction:column} .ac2-node{width:100%;min-height:90px} .ac2-link{display:flex;align-items:center;gap:4px;width:auto} .ac2-link svg{width:30px;transform:rotate(90deg)}
      .ac2-block{padding:0;height:44px;font-size:11px;display:flex;align-items:center;justify-content:center} .ac2-prompt,.ac2-braces{gap:3px}
      .ac2-sub{margin:-12px -12px 0;padding:0 12px;overflow-x:auto;flex-wrap:nowrap} button.ac2-subtab{flex:none}
      .ac2-grid{grid-template-columns:minmax(0,1fr)}
      .ac2-chatgrid{grid-template-columns:1fr} .ac2-spark{display:none} .ac2-chat-stats b{font-size:16px}
      .ac2-person-tools button.ac2-btn{flex:1 1 100%;justify-content:center} .ac2-person-chip>span{max-width:9em}
      .ac2-modal-bg{align-items:flex-end;padding:0} .ac2-modal{max-width:none;border-radius:var(--r) var(--r) 0 0;padding:14px 14px calc(14px + env(safe-area-inset-bottom,0px))}
      .ac2-relbar{gap:8px} .ac2-relpick{flex:1 1 100%} .ac2-relpick select{flex:1;max-width:100%} .ac2-rel-ctl{right:8px;bottom:8px}
    }
    /* UI v3 slice 3: 설정 in two panes with its blocks and ceilings, 타임라인, 채팅 관리 */
    .ac2-v3-sb1,.ac2-box.ac2-v3-sb1,.ac2-card2.ac2-v3-sb1{display:flex;flex-direction:column;gap:12px;min-width:0;max-width:100%;background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:20px}
    h2.ac2-v3-sbh{margin:0;display:flex;flex-wrap:wrap;align-items:baseline;gap:4px 10px;font-size:16px;line-height:1.4;font-weight:750;color:var(--ink)} .ac2-v3-sbh small{font-size:12px;font-weight:500;color:var(--ink-3)}
    .ac2-v3-sbpart{display:flex;flex-direction:column;gap:10px;min-width:0;padding-top:14px;border-top:1px solid var(--line2)} .ac2-v3-sbh+.ac2-v3-sbpart{padding-top:0;border-top:0}
    .ac2-v3-set{display:grid;grid-template-columns:236px minmax(0,1fr);gap:20px;align-items:start;min-width:0;max-width:100%}
    @media (min-width:900px) and (max-width:1079px){.ac2-v3-set{grid-template-columns:220px minmax(0,1fr)}}
    .ac2-v3-setside{position:sticky;top:76px;max-height:calc(100vh - 96px);overflow-y:auto;min-width:0;max-width:100%;padding:2px}
    .ac2-v3-setmenu{display:flex;flex-direction:column;gap:2px;min-width:0}
    button.ac2-v3-setitem{display:flex;align-items:center;gap:10px;width:100%;min-height:46px;padding:5px 10px;border:0;border-radius:12px;background:transparent;color:var(--ink);font:inherit;font-size:14px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-setitem:hover{background:var(--soft-2)} button.ac2-v3-setitem[aria-current=page]{background:var(--paper);box-shadow:0 1px 4px var(--shadow)} .ac2-v3-setitem[aria-current=page] b,.ac2-v3-setitem[aria-current=page]>.ac2-ic:first-child{color:var(--teal)}
    .ac2-v3-setitem>.ac2-ic{flex:none;width:19px;height:19px;color:var(--ink-3)} .ac2-v3-setitem>.ac2-ic:last-child{width:15px;height:15px;color:var(--dot)}
    .ac2-v3-setitem>span{flex:1 1 auto;min-width:0;display:flex;flex-direction:column} .ac2-v3-setitem b{font-weight:650} .ac2-v3-setitem small{font-size:12px;line-height:1.45;color:var(--ink-3);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-v3-setsep{flex:none;height:1px;margin:6px 10px;background:var(--line)} .ac2-v3-setgrp{padding:2px 10px;font-size:11.5px;line-height:1.5;font-weight:650;color:var(--ink-3)}
    .ac2-v3-setmain{display:flex;flex-direction:column;gap:16px;min-width:0;max-width:100%}
    /* under 900px: the part shown, as a button that opens the menu in a sheet */
    .ac2-v3-setpick{display:none} .ac2-v3-setpick>span{display:flex;align-items:center;gap:10px;min-width:0} .ac2-v3-setpick>span>span{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-v3-setpick .ac2-ic{width:19px;height:19px;color:var(--teal)} .ac2-v3-setpick>.ac2-ic{width:16px;height:16px;color:var(--ink-3)} .ac2-v3-setpick-dot{flex:none;width:8px;height:8px;border-radius:50%;background:var(--warn)}
    .ac2-pop-sheet{top:76px!important} .ac2-pop-sheet button.ac2-v3-setitem{flex:none;min-height:48px}
    .ac2-pop-sheet button.ac2-v3-setitem[aria-current=page]{background:var(--teal-soft);box-shadow:none} .ac2-pop-sheet .ac2-v3-setitem[aria-current=page]>.ac2-ic:last-child{width:18px;height:18px;color:var(--teal)}
    .ac2-v3-setjumps{background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:6px}
    .ac2-v3-setrow{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px 14px;min-width:0;max-width:100%}
    .ac2-v3-set .ac2-box,.ac2-v3-set .ac2-card2{border-radius:20px;border-color:var(--line);background:var(--paper)}
    .ac2-v3-ceils{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:16px 22px;min-width:0}
    .ac2-v3-ceil{display:flex;align-items:center;gap:12px;min-width:0;max-width:100%} .ac2-v3-ceil>input[type=number]{flex:none;width:108px;min-width:0;max-width:100%}
    .ac2-v3-track{position:relative;flex:1 1 auto;min-width:0;max-width:100%;display:flex;align-items:center;height:32px} .ac2-v3-track>input[type=range]{width:100%;min-width:0;max-width:100%;margin:0;padding:0;border:0;background:transparent;accent-color:var(--teal)}
    .ac2-v3-tick{position:absolute;top:4px;bottom:4px;width:2px;margin-left:-1px;border-radius:1px;background:var(--warn);pointer-events:none} .ac2-v3-tick[hidden]{display:none}
    .ac2-panel.ac2-v3-capnote{border:0;border-radius:14px;background:var(--teal-soft);color:var(--teal);font-size:13.5px;line-height:1.55}
    .ac2-v3-example{display:flex;flex-direction:column;gap:6px;min-width:0;padding:12px 14px;border-radius:14px;background:var(--soft);font-size:13px;line-height:1.6;color:var(--ink-2)}
    .ac2-v3-hudprev{display:flex;flex-direction:column;align-items:flex-start;gap:8px;min-width:0;padding:14px;border-radius:14px;background:var(--soft)}
    .ac2-v3-hudpill{display:inline-flex;align-items:center;gap:8px;min-height:30px;max-width:100%;padding:0 12px;border-radius:999px;background:var(--inv);color:var(--oninv);font-size:12.5px;font-weight:650}
    .ac2-v3-hudcard{display:flex;flex-direction:column;gap:4px;width:min(100%,280px);padding:12px 14px;border:1px solid var(--line);border-radius:14px;background:var(--paper);font-size:12.5px;line-height:1.5;color:var(--ink-2);box-shadow:0 6px 18px var(--shadow)} .ac2-v3-hudcard b{font-size:13px;color:var(--ink)}
    .ac2-v3-prompt>summary{font-weight:650}
    /* 타임라인: the rail from left to right, the turns as rows under it */
    .ac2-v3-pagehead h1>small{margin-left:8px;font-size:13px;font-weight:500;color:var(--ink-3)}
    .ac2-v3-ltools{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0} .ac2-v3-ltools select{width:auto;max-width:100%;min-height:36px}
    .ac2-v3-lmap{overflow-x:auto;overflow-y:hidden;min-width:0;padding:6px 0;background:var(--paper);border:1px solid var(--line);border-radius:20px;-webkit-overflow-scrolling:touch}
    .ac2-v3-lsvg{display:block;font-family:inherit}
    .ac2-v3-lsvg .lm-rail{stroke:var(--teal-line);stroke-width:3;stroke-linecap:round} .ac2-v3-lsvg .lm-rail.lm-in{stroke:var(--line)} .ac2-v3-lsvg .lm-pastline{stroke-dasharray:4 5}
    .ac2-v3-lsvg .lm-bline{fill:none;stroke:var(--dot);stroke-width:1.5;stroke-dasharray:3 4}
    .ac2-v3-lsvg .lm-node,.ac2-v3-lsvg .lm-fold,.ac2-v3-lsvg .lm-branch{cursor:pointer;outline:none}
    .ac2-v3-lsvg .lm-hit{fill:transparent}
    .ac2-v3-lsvg .lm-dot{fill:var(--paper);stroke:var(--teal);stroke-width:2.5} .ac2-v3-lsvg .lm-in .lm-dot{stroke:var(--dot)} .ac2-v3-lsvg .lm-off .lm-dot{stroke:var(--warn);stroke-dasharray:2 2}
    .ac2-v3-lsvg .lm-node:hover .lm-dot{stroke-width:4} .ac2-v3-lsvg .lm-node:focus-visible .lm-hit{stroke:var(--teal);stroke-width:2}
    .ac2-v3-lsvg .lm-pill,.ac2-v3-lsvg .lm-num{display:none} .ac2-v3-lsvg .lm-num{font-size:12px;font-weight:700} .ac2-v3-lsvg .lm-lab{fill:var(--ink-3);font-size:11px} .ac2-v3-lsvg .lm-ver{fill:var(--warn);stroke:var(--paper);stroke-width:1.5}
    .ac2-v3-lsvg .lm-node[data-now=true] .lm-pill,.ac2-v3-lsvg .lm-node[data-now=true] .lm-num,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-pill,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-num{display:inline}
    .ac2-v3-lsvg .lm-node[data-now=true] .lm-dot,.ac2-v3-lsvg .lm-node[data-now=true] .lm-lab,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-dot,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-lab{display:none}
    .ac2-v3-lsvg .lm-node[data-now=true] .lm-pill{fill:var(--teal-soft);stroke:var(--teal);stroke-width:1.5} .ac2-v3-lsvg .lm-node[data-now=true] .lm-num{fill:var(--teal)}
    .ac2-v3-lsvg .lm-node[data-sel=true] .lm-pill{fill:var(--teal);stroke:var(--teal)} .ac2-v3-lsvg .lm-node[data-sel=true] .lm-num{fill:var(--onacc)}
    .ac2-v3-lsvg .lm-fold rect,.ac2-v3-lsvg .lm-branch rect,.ac2-v3-lsvg .lm-past rect{fill:var(--soft);stroke:var(--line)} .ac2-v3-lsvg .lm-fold text,.ac2-v3-lsvg .lm-branch text,.ac2-v3-lsvg .lm-past text{fill:var(--ink-2);font-size:11.5px}
    .ac2-v3-lsvg .lm-fold:hover rect,.ac2-v3-lsvg .lm-branch:hover rect{fill:var(--teal-soft);stroke:var(--teal-line)} .ac2-v3-lsvg .lm-fold:focus-visible rect,.ac2-v3-lsvg .lm-branch:focus-visible rect{stroke:var(--teal);stroke-width:2}
    .ac2-v3-lsvg .lm-parent rect{fill:var(--blubg);stroke:var(--blu)} .ac2-v3-lsvg .lm-past rect{stroke-dasharray:3 3}
    .ac2-v3-turns{background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:6px 14px}
    .ac2-v3-trow[data-open=true]{background:var(--soft);border-radius:14px;border-bottom-color:transparent} .ac2-v3-trow[data-open=true] button.ac2-v3-rowhead:hover{background:transparent}
    .ac2-v3-topen{min-width:0;padding:4px 10px 14px} .ac2-v3-topen:empty{display:none}
    .ac2-v3-tcard{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:18px;min-width:0} .ac2-v3-tcard>.ac2-v3-col{display:flex;flex-direction:column;gap:10px;min-width:0}
    .ac2-v3-said{display:flex;flex-direction:column;gap:4px;min-width:0} .ac2-v3-said .ac2-pre{max-height:320px;overflow:auto}
    button.ac2-v3-foldrow{display:block;width:100%;min-height:40px;margin:4px 0;border:1px dashed var(--line);border-radius:12px;background:transparent;color:var(--ink-3);font:inherit;font-size:13px;cursor:pointer} button.ac2-v3-foldrow:hover{border-color:var(--teal-line);color:var(--teal)}
    /* 채팅 관리: the chats on the left, the chosen chat's card on the right */
    .ac2-v3-cdot{flex:none;width:9px;height:9px;margin:0 6px;border-radius:50%;background:var(--dot)} .ac2-v3-cdot[data-on=true]{background:var(--teal)}
    .ac2-v3-chatcard{display:flex;flex-direction:column;gap:14px;min-width:0} .ac2-v3-chatcard:empty{display:none}
    .ac2-v3-chatprof .ac2-v3-sb1,.ac2-v3-chatprof .ac2-box.ac2-v3-sb1{background:var(--soft);border-color:transparent;border-radius:16px;padding:16px}
    .ac2-v3-chain{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0} .ac2-v3-chain i{font-style:normal;color:var(--ink-3)}
    .ac2-v3-chainpill{max-width:100%;padding:4px 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);font-size:12.5px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-chainpill[data-now=true]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal);font-weight:700}
    .ac2-v3-dangerrow{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px 14px;min-width:0;padding-top:14px;border-top:1px solid var(--line2)}
    @media (max-width:899px){
      .ac2-v3-cpanes{grid-template-columns:1fr} .ac2-v3-cpanes[data-view=list] .ac2-v3-prof{display:none} .ac2-v3-cpanes[data-view=profile] .ac2-v3-plist{display:none} .ac2-v3-cpanes button.ac2-v3-pback{display:inline-flex;align-self:flex-start}
      .ac2-v3-set{display:flex;flex-direction:column;align-items:stretch;gap:14px} .ac2-v3-setside{display:none}
      .ac2-v3-setpick{display:flex;align-items:center;justify-content:space-between;gap:10px;width:100%;min-height:44px;padding:8px 13px;border:1px solid var(--teal-line);border-radius:14px;background:var(--paper);color:var(--ink);font:inherit;font-size:14.5px;font-weight:700;text-align:left;cursor:pointer;min-width:0}
      /* the button above names the part: its heading stays for a screen reader only */
      .ac2-v3-set .ac2-v3-pagehead{position:absolute;width:1px;height:1px;margin:-1px;padding:0;overflow:hidden;clip-path:inset(50%);white-space:nowrap;border:0}
      .ac2-pop-sheet{left:0!important;right:0;top:auto!important;bottom:0;width:auto;max-height:78vh;border-radius:18px 18px 0 0;border-width:1px 0 0;padding:14px 14px calc(14px + env(safe-area-inset-bottom,0px))} .ac2-sheet-dim{background:rgba(10,12,15,.48)}
      .ac2-v3-ceils,.ac2-v3-tcard{grid-template-columns:1fr}
    }
    @media (max-width:719px){
      .ac2-v3-sb1,.ac2-box.ac2-v3-sb1,.ac2-card2.ac2-v3-sb1{padding:14px;border-radius:16px} .ac2-v3-ceil{flex-wrap:wrap;width:100%} .ac2-v3-ceil>input[type=number]{width:100%} .ac2-v3-track{flex-basis:100%;width:100%}
      .ac2-v3-turns{padding:4px 8px;border-radius:16px} .ac2-v3-lmap{border-radius:16px}
      /* 설정's sheet and its dim end above the bottom bar, whose buttons stay in reach (--ac2-bot: the bar's height as measured) */
      .ac2-pop-sheet,.ac2-sheet-dim{bottom:var(--ac2-bot,calc(55px + max(6px,env(safe-area-inset-bottom,0px))))}
      /* dvh only where it is known: beside a var() an unknown unit drops the whole max-height, not just this line */
      .ac2-pop-sheet{max-height:calc(100vh - 64px - var(--ac2-bot,calc(55px + max(6px,env(safe-area-inset-bottom,0px)))));padding-bottom:14px}
      @supports (height:100dvh){.ac2-pop-sheet{max-height:calc(100dvh - 64px - var(--ac2-bot,calc(55px + max(6px,env(safe-area-inset-bottom,0px)))))}}
    }
    @media (prefers-reduced-motion:reduce){*{transition:none!important}}`;
  let settingsTab = "status";
  // UI v2.2 icons (24 x 24 strokes), drawn with svgEl only
  const ICON_PATHS = {
    layers: "M12 3 2 8l10 5 10-5z M2 12l10 5 10-5 M2 16l10 5 10-5",
    dashboard: "M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z",
    turn: "M3 11 21 3l-8 18-2-8z M11 13 21 3",
    memories: "M3 4h18v4H3z M5 8v12h14V8 M10 12h4",
    people: "M14 8a4 4 0 1 1-8 0 4 4 0 1 1 8 0 M3 20v-1c0-6 14-6 14 0v1 M17 5a4 4 0 0 1 0 7 M19 15q3 1 3 5",
    worldline: "M5 17V7 M5 17c0-7 14-1 14-10 M7 5a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M7 19a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M21 5a2 2 0 1 1-4 0 2 2 0 1 1 4 0",
    chats: "M21 15a3 3 0 0 1-3 3H9l-6 3V6a3 3 0 0 1 3-3h12a3 3 0 0 1 3 3z M7 9h10 M7 13h6",
    delivery: "M4 6h6m4 0h6M4 12h11m4 0h1M4 18h2m4 0h10 M14 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M19 12a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M10 18a2 2 0 1 1-4 0 2 2 0 1 1 4 0",
    models: "M6 6h12v12H6z M10 10h4v4h-4z M9 3v3m6-3v3m-6 12v3m6-3v3 M3 9h3m12 0h3M3 15h3m12 0h3",
    system: "M10 2h4l.7 2.4 2 .9 2.3-1 2 3.5-1.8 1.8v4.7l1.8 1.9-2 3.5-2.3-1-2 .9L14 22h-4l-.7-2.4-2-.9-2.3 1-2-3.5 1.8-1.9V9.6L3 7.8l2-3.5 2.3 1 2-.9z M15.5 12a3.5 3.5 0 1 1-7 0 3.5 3.5 0 1 1 7 0",
    sun: "M17 12a5 5 0 1 1-10 0 5 5 0 1 1 10 0 M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1 1m12 12 1 1M5 19l1-1M18 6l1-1",
    moon: "M21 14A9 9 0 0 1 10 3a9 9 0 1 0 11 11Z",
    desktop: "M3 4h18v13H3z M12 17v4m-4 0h8",
    mobile: "M6 2h12v20H6z M11 18h2",
    refresh: "M20 10a8 8 0 1 0-1 7 M20 4v6h-6",
    arrow: "M4 12h16m-6-6 6 6-6 6", next: "m9 6 6 6-6 6", up: "m6 15 6-6 6 6", down: "m6 9 6 6 6-6",
    eye: "M2 12Q12 -4 22 12 12 28 2 12 M15 12a3 3 0 1 1-6 0 3 3 0 1 1 6 0",
    embed: "m12 2 9 5v10l-9 5-9-5V7z M3 7l9 5 9-5 M12 12v10",
    filter: "M3 4h18l-7 8v7l-4 2v-9z",
    check: "m5 12 5 5L20 7", plus: "M5 12h14M12 5v14", minus: "M5 12h14",
    lock: "M5 10h14v11H5z M8 10V7a4 4 0 0 1 8 0v3 M12 14v3",
    save: "M4 3h13l4 4v14H3V3z M8 3v6h8V3 M8 21v-7h8v7",
    copy: "M9 9h12v12H9z M6 15H3V3h12v3",
    file: "M5 3h10l4 4v14H5z M14 3v5h5M9 12h6m-6 4h4",
    db: "M4 6a8 3 0 1 0 16 0 8 3 0 1 0-16 0v12a8 3 0 1 0 16 0V6 M4 12a8 3 0 1 0 16 0",
    pulse: "M2 12h5l3-8 4 16 3-8h5",
    search: "M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0 M15 15l6 6",
    spark: "M12 3l1.9 5.1L19 10l-5.1 1.9L12 17l-1.9-5.1L5 10l5.1-1.9z M19 16l.8 2.2L22 19l-2.2.8L19 22l-.8-2.2L16 19l2.2-.8z",
    clock: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M12 7v5l3 2",
    link: "M10 7l2-2a5 5 0 0 1 7 7l-2 2 M14 17l-2 2a5 5 0 0 1-7-7l2-2 M8 16l8-8",
    // UI v3
    home: "M4 11 12 4l8 7 M6 10v10h12V10 M10 20v-6h4v6",
    timeline: "M12 3v18 M12 7h7 M12 12H5 M12 17h6 M14 7a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M14 12a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M14 17a2 2 0 1 1-4 0 2 2 0 1 1 4 0",
    bookmark: "M7 3h10v18l-5-4-5 4z",
    close: "M6 6l12 12M18 6 6 18", back: "m15 6-6 6 6 6",
    pin: "M9 3h6l-1 6 3 3v2H7v-2l3-3z M12 14v7", mute: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M6 6l12 12",
    edit: "M4 20h4L19 9l-4-4L4 16z M13 7l4 4", trash: "M4 7h16 M9 7V4h6v3 M6 7l1 13h10l1-13 M10 11v6m4-6v6",
    heart: "M12 20s-7-4.5-7-10a4 4 0 0 1 7-2.5A4 4 0 0 1 19 10c0 5.5-7 10-7 10z",
    alert: "M12 4 2.5 20h19z M12 10v5 M12 17.5v.5", lost: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.7.4-1 .9-1 1.7 M12 17v.5",
    done: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M8 12l3 3 5-6",
  };
  function iconSvg(key, cls) {
    return svgEl("svg", { viewBox: "0 0 24 24", class: "ac2-ic" + (cls ? " " + cls : ""), "aria-hidden": "true", stroke: "currentColor", "stroke-width": "1.65", "stroke-linecap": "round", "stroke-linejoin": "round", fill: "none" },
      svgEl("path", { d: ICON_PATHS[key] || "" }));
  }
  // a 44 x 44 donut: ringSet moves its arc in place (no new nodes on a poll)
  const RING_TONE = { ok: "var(--ok)", warn: "var(--warn)", bad: "var(--bad)", acc: "var(--acc)", mute: "var(--mute)" };
  function ringSvg(percent, tone) {
    const arc = svgEl("circle", { cx: "22", cy: "22", r: "18", pathLength: "100", transform: "rotate(-90 22 22)", "stroke-linecap": "round" });
    const dot = svgEl("circle", { cx: "22", cy: "22", r: "2.5" });
    const s = svgEl("svg", { viewBox: "0 0 44 44", class: "ac2-chart", role: "img" },
      svgEl("g", { fill: "none", "stroke-width": "4" }, svgEl("circle", { cx: "22", cy: "22", r: "18", stroke: "var(--hover)" }), arc), dot);
    s.ringArc = arc; s.ringDot = dot;
    ringSet(s, percent, tone);
    return s;
  }
  function ringSet(s, percent, tone) {
    const p = Math.max(0, Math.min(100, Math.round(Number(percent) || 0)));
    const c = RING_TONE[tone] || RING_TONE.acc;
    s.ringArc.setAttribute("stroke", c);
    s.ringArc.setAttribute("stroke-dasharray", p + " 100");
    s.ringDot.setAttribute("fill", c);
    s.setAttribute("aria-label", p + "%");
  }
  // a 72 x 44 bar chart of up to 12 values (0 to 100); null bars are drawn low and grey
  function sparkSvg(values, dim) {
    const list = (values || []).slice(-12);
    const s = svgEl("svg", { viewBox: "0 0 72 44", class: "ac2-chart" + (dim ? " ac2-dim" : ""), preserveAspectRatio: "none", "aria-hidden": "true", style: "width:72px" });
    const n = dim && !list.length ? 12 : list.length;
    for (let i = 0; i < n; i++) {
      const v = dim && !list.length ? 20 : list[i];
      const h = v == null ? 4 : Math.max(3, Math.round(40 * Math.min(100, Math.max(0, v)) / 100));
      s.append(svgEl("rect", { x: String(6 * (12 - n + i)), y: String(42 - h), width: "4", height: String(h), rx: "1", fill: v == null || dim ? "var(--mute)" : "var(--acc)", opacity: i < n - 4 ? ".5" : "1" }));
    }
    return s;
  }
  // the theme of the settings screen (light by default, kept on this device)
  const THEME_KEY = "ac2_theme";
  let uiTheme = "light";
  function applyTheme() {
    const root = document.documentElement || document.body;
    if (root && typeof root.setAttribute === "function") root.setAttribute("data-theme", uiTheme);
  }
  async function loadTheme() {
    try { const t = await api.safeLocalStorage.getItem(THEME_KEY); uiTheme = t === "dark" ? "dark" : "light"; } catch (_) { uiTheme = "light"; }
    applyTheme();
  }
  async function setTheme(t) {
    uiTheme = t === "dark" ? "dark" : "light";
    applyTheme();
    hudThemeSync(); // the floating HUD follows the switch at once
    try { await api.safeLocalStorage.setItem(THEME_KEY, uiTheme); } catch (_) { /* kept for this opening only */ }
  }
  // the settings screen's way to another screen (set while it is open)
  let screenGo = null;
  // the critic and embedding connections, whichever part of that screen was last open
  // (the sub tab changes only once the screen is really left)
  const goModels = () => screenGo ? screenGo("models", () => { modelsSub = "models"; }) : undefined;
  // a screen read slower than this shows "불러오는 중..."; one timer and one
  // notice at a time, ended together
  const LOADING_MS = 200;
  let loadingTimer = null, loadingNote = null;
  const stopLoading = () => {
    if (loadingTimer !== null) clearTimeout(loadingTimer);
    if (loadingNote) loadingNote.remove();
    loadingTimer = loadingNote = null;
  };
  // a read that starts now, shown under home; it takes over from the read
  // before. The function returned ends this read's own notice, never a newer one's
  const startLoading = (home, current) => {
    stopLoading();
    const note = el("div", { class: "ac2-help ac2-loading", role: "status" }, "불러오는 중...");
    const timer = setTimeout(() => {
      if (loadingTimer !== timer) return;
      loadingTimer = null;
      if (!current()) return;
      loadingNote = note;
      home.append(note);
    }, LOADING_MS);
    loadingTimer = timer;
    return () => { if (loadingTimer === timer || loadingNote === note) stopLoading(); };
  };
  // the side bar's connection line follows the chip state (no request of its own)
  let lastChipState = "";
  let sideStatus = () => {};
  // the floating HUD redraws in the chosen theme (set by hudStart)
  let hudThemeSync = () => {};

  function msgBox() {
    const box = el("div", { class: "ac2-msg", role: "status" });
    box.hidden = true;
    return {
      node: box,
      show(text, ok) { box.textContent = text; box.className = "ac2-msg " + (ok ? "ac2-ok" : "ac2-err"); box.hidden = false; },
      clear() { box.hidden = true; },
    };
  }

  // UI parts (design 10-27): a tag, a small button, and a confirmation shown
  // in a slot under the row it is about. run() returns a bridge result; a
  // failure stays in the confirmation, keep: true leaves the slot to run.
  function nodes(...list) {
    return list.filter((n) => n !== null && n !== undefined);
  }
  function tag(text, tone) {
    return el("span", { class: "ac2-tag", ...(tone ? { "data-tone": tone } : {}) }, text);
  }
  // a switch: a button that is on or off (aria-checked), its label beside it
  function toggle(id, label, on, onChange) {
    const b = el("button", { type: "button", id, role: "switch", class: "ac2-switch", "aria-checked": String(!!on) }, el("span", { class: "ac2-knob", "aria-hidden": "true" }));
    b.addEventListener("click", async () => {
      const next = b.getAttribute("aria-checked") !== "true";
      b.setAttribute("aria-checked", String(next));
      if (await onChange(next) === false) b.setAttribute("aria-checked", String(!next));
    });
    return el("div", { class: "ac2-top", style: "align-items:center" }, el("label", { class: "ac2-main ac2-label", for: id }, label), b);
  }
  function sbtn(label, onClick, cls) {
    return el("button", { type: "button", class: "ac2-sbtn" + (cls ? " " + cls : ""), on: { click: onClick } }, label);
  }
  // One write at a time from the settings screen: while a confirmed action or
  // a memory save runs, no other write opens or is sent; the running
  // confirmation itself stays where it is. A finished write reads again the
  // views shown now (refreshShown), not the view it started from, which may
  // have been drawn again or left meanwhile.
  let writing = false, activeBox = null;
  const BUSY_TEXT = "다른 작업을 처리하는 중이에요. 끝난 뒤 다시 눌러 주세요.";
  const WRITING_TEXT = "처리 중인 작업이 있어요. 끝나면 보고 있는 화면을 다시 읽어요.";
  const liveViews = new Set();
  const liveView = (root, refresh) => {
    for (const v of [...liveViews]) if (!v.root.isConnected) liveViews.delete(v); // views no longer shown
    liveViews.add({ root, refresh });
  };
  // the settings screen's one line for the write under way: shown on every
  // view, and where a failure is told when the place that would tell it (its
  // confirmation or editor) is no longer shown; kept when settings open again
  let writeBar = null, writeFailure = "", failureHome = null;
  const showWrite = (text, ok) => {
    if (!writeBar) return;
    writeBar.hidden = !text;
    writeBar.className = "ac2-msg " + (ok ? "ac2-ok" : "ac2-err");
    writeBar.replaceChildren(text || "");
  };
  const refreshShown = () => Promise.all([...liveViews].map((v) => {
    if (!v.root.isConnected) { liveViews.delete(v); return null; }
    return Promise.resolve().then(v.refresh).catch(recordPluginError);
  }));
  // home: the element that tells this write's result
  async function oneWrite(run, box, home) {
    writing = true; activeBox = box; writeFailure = ""; failureHome = null;
    showWrite(WRITING_TEXT, true);
    let r;
    try { r = await run(); return r; } catch (e) { r = { ok: false, kind: "failed" }; throw e; } finally {
      writing = false; activeBox = null;
      // kept with where it was told, so settings opened again can tell it
      if (r && r.ok === false) { writeFailure = "앞의 작업이 끝나지 못했어요: " + errText(r); failureHome = home; }
      showWrite(failureHome && !failureHome.isConnected ? writeFailure : "", false);
    }
  }
  // true while a write runs: an empty slot shows why nothing opens; what a
  // slot already shows (a confirmation and its inputs, an editor and its
  // typing) stays, the line above telling the write under way (08)
  const busyHere = (slot) => {
    if (!writing) return false;
    if (!slot.children.length) slot.replaceChildren(el("div", { class: "ac2-help" }, BUSY_TEXT));
    return true;
  };
  function askHere(slot, say, label, run, calm) {
    if (busyHere(slot)) return false;
    const note = el("span", { class: "ac2-say" }, say); // a caller may put its inputs here
    const tell = el("span", { class: "ac2-say", role: "status" }); // busy or failure, beside them
    const yes = el("button", { type: "button", class: "ac2-btn " + (calm ? "ac2-primary" : "ac2-danger") }, label);
    const no = el("button", { type: "button", class: "ac2-btn", on: { click: () => slot.replaceChildren() } }, "취소");
    yes.addEventListener("click", async () => {
      if (writing) { tell.replaceChildren(BUSY_TEXT); return; }
      tell.replaceChildren();
      yes.disabled = no.disabled = true;
      yes.replaceChildren("처리 중…");
      let r;
      try { r = await oneWrite(run, box, box); } catch (_) { r = { ok: false, kind: "failed" }; }
      yes.replaceChildren(label);
      if (r && r.ok === false) { tell.replaceChildren(errText(r)); yes.disabled = no.disabled = false; return; }
      if (!(r && r.keep)) slot.replaceChildren();
    });
    const box = el("div", { class: "ac2-confirm" + (calm ? " ac2-calm" : ""), role: "group" }, note, tell, yes, no);
    slot.replaceChildren(box);
    return true;
  }

  // the unsaved edits of the screen shown: root is the part they are in, fn
  // says whether it holds any, drop forgets the ones kept outside the form.
  // Moving inside the settings asks first while there are any. A save on its
  // way holds nothing back for the exact values it sends: until it ends each
  // form compares with those, so other forms, later typing and going back to
  // the values before the save still ask.
  const LEAVE_TEXT = "저장하지 않은 변경이 있어요. 이동하면 입력한 내용이 사라져요.";
  let dirtyCheck = null;
  const setDirtyCheck = (root, fn, drop) => { dirtyCheck = fn ? { root, fn, drop } : null; };
  const screenDirty = () => !!dirtyCheck && dirtyCheck.root.isConnected && !!dirtyCheck.fn();
  // takes away an open question once a form was saved or read again: what it
  // asked about is no longer what it was (set while the settings are open)
  let clearLeave = () => {};
  // ends the connection form's delayed or running check (set while that form
  // is shown): an answer that comes later keeps no address or token
  let stopConnCheck = () => {};

  let settingsGeneration = 0, settingsOpening = 0;
  function settingsRender(body) {
    // only the form drawn again starts clean: a box inside it (the publisher's) draws on its own
    if (dirtyCheck && dirtyCheck.root === body) setDirtyCheck(null);
    const generation = (body.renderGeneration || 0) + 1;
    body.renderGeneration = generation;
    return () => body.renderGeneration === generation && (!body.screenCurrent || body.screenCurrent());
  }

  // onConnected: told each time a check succeeds
  async function connTab(body, onConnected) {
    const current = settingsRender(body);
    const c = await conn();
    if (!current()) return;
    const url = el("input", { id: "ac2-url", value: c.url, autocomplete: "off", "aria-label": "백엔드 주소" });
    const token = el("input", { id: "ac2-token", type: "password", value: c.token, autocomplete: "off", "aria-label": "접속 토큰" });
    const status = msgBox();
    // shown beside a check that worked, gone while another runs
    const nextStep = sbtn("다음: 평론가 설정", () => goModels(), "ac2-primary");
    nextStep.hidden = true;
    const addresses = el("div", { class: "ac2-help" });
    // Check the saved origin automatically. A new origin needs an explicit test.
    let asked = 0;
    let typing = null;
    // the address and token in use, which the unsaved-edit question compares with
    const formConn = (next) => JSON.stringify([String(next.url || "").trim().replace(/\/+$/, ""), String(next.token || "").trim()]);
    let savedConn = formConn(c);
    const keepConn = async (next) => { const kept = await saveConn(next); savedConn = formConn(next); return kept; };
    const stopTyping = () => { clearTimeout(typing); typing = null; };
    stopConnCheck = () => { asked++; stopTyping(); };
    const originOf = (value) => {
      try { return new URL(value.trim()).origin; } catch (_) { return ""; }
    };
    const check = async (explicit = false) => {
      stopTyping();
      const mine = ++asked;
      status.clear();
      nextStep.hidden = true;
      addresses.textContent = "";
      const next = { url: url.value.trim().replace(/\/+$/, ""), token: token.value.trim() };
      if (!next.url) return status.show("백엔드 주소를 넣어 주세요.", false);
      const origin = originOf(next.url);
      const savedOrigin = originOf((await conn()).url);
      if (mine !== asked) return;
      if (!origin || origin === "null") return status.show("백엔드 주소를 확인해 주세요.", false);
      if (!explicit && origin !== savedOrigin) return status.show("새 주소로 접속하려면 연결 시험을 눌러 주세요.", false);
      // an empty token is tried too: the backend may have its check off
      let res = await bridge("/version", { method: "GET" }, next);
      if (mine !== asked) return;
      let assigned = false;
      let assignmentKept = false;
      if (!next.token && res.code === "token_required") {
        const claim = await bridge("/settings/token/claim", { method: "POST", body: "{}" }, next);
        if (!claim.ok) {
          if (mine !== asked) return;
          if (claim.code === "token_claim_closed") {
            const info = claim.json || {};
            return status.show("첫 토큰이 이미 다른 연결에 할당됐어요. 할당 시각: " + (info.claimed_at ? new Date(info.claimed_at).toLocaleString() : "기록 없음")
              + ", 요청 주소: " + (info.address || "기록 없음")
              + ". 백엔드 PC의 데이터 폴더 token.txt를 확인해 주세요. token.txt를 지우고 백엔드를 다시 켜면 새 토큰이 만들어지고 첫 할당이 다시 열려요.", false);
          }
          return status.show(errText(claim), false);
        }
        if (claim.json && claim.json.token) {
          if (originOf(url.value) !== origin) return;
          next.token = String(claim.json.token);
          // Keep a one-time assignment as soon as it arrives, using the
          // existing shared plugin storage and device-local connection path.
          assignmentKept = await keepConn(next);
          assigned = true;
          if (mine === asked || (!token.value.trim() && originOf(url.value) === origin)) token.value = next.token;
        }
        if (mine !== asked) return;
        res = await bridge("/version", { method: "GET" }, next);
      }
      if (mine !== asked) return; // a newer value is being checked
      if (!res.ok) return status.show(errText(res), false);
      const was = await conn();
      if (mine !== asked) return;
      const kept = assigned ? assignmentKept : was.url === next.url && was.token === next.token ? true : await keepConn(next);
      if (mine === asked) savedConn = formConn(next); // in use, whether or not it was new
      const ready = await bridge("/ready", { method: "GET" }, next);
      if (mine !== asked) return;
      if (!ready.ok) return status.show(errText(ready), false);
      const ver = res.json && res.json.version ? res.json.version : "";
      addresses.textContent = res.json && res.json.connection ? res.json.connection.remote_hint || "" : "";
      if (kept) status.show("연결됨, " + ver, true);
      else status.show("연결됨, " + ver + ", 이 기기에 저장하지 못했어요. 다시 열면 이전 주소와 토큰으로 돌아갑니다.", false);
      nextStep.hidden = false;
      if (current()) clearLeave();
      loadTokenInfo();
      if (onConnected) onConnected();
    };
    for (const i of [url, token]) i.addEventListener("input", () => {
      asked++;
      nextStep.hidden = true; // it was about the values checked before
      stopTyping();
      // a form no longer shown is never checked (nor its values kept)
      typing = setTimeout(() => (url.isConnected === false || !current() ? undefined : check()), 800);
    });
    const tokenInfo = el("div", { class: "ac2-help" }, "연결하면 토큰 정보가 여기에 나와요.");
    const rotateMsg = msgBox();
    const rotateArea = el("div", { class: "ac2-row" });
    // the token check can be turned off (on by default)
    const useTok = el("input", { type: "checkbox", id: "ac2-tokcheck", class: "ac2-check" });
    const useMsg = msgBox();
    // the choice as the backend has it, and the ones being sent now
    let savedUseTok = false, sendingUseTok = 0;
    async function loadTokenInfo() {
      const res = await bridge("/settings/token", { method: "GET" });
      if (!res.ok || !res.json) return;
      tokenInfo.textContent = "끝 4자리 " + res.json.last4 + ", 만든 때 " + new Date(res.json.created_at).toLocaleString();
      if (sendingUseTok) return; // the choice just made is newer than this answer
      savedUseTok = useTok.checked = res.json.checked !== false;
    }
    useTok.addEventListener("change", async () => {
      useMsg.clear();
      const on = useTok.checked;
      let res;
      sendingUseTok++;
      try { res = await bridge("/settings/token/check", { method: "POST", body: JSON.stringify({ checked: on }) }); } finally { sendingUseTok--; }
      if (!res.ok) { useTok.checked = !on; return useMsg.show(errText(res), false); }
      savedUseTok = on;
      if (!on) return useMsg.show("토큰 확인을 껐어요. 이제 토큰 없이도 접속돼요. 백엔드를 이 기기 밖에서 받게 해 두었다면 같은 망의 다른 기기도 접속할 수 있어요.", true);
      // turned on: this device keeps the token the backend checks from now
      const cur = await conn();
      const nu = String(res.json.token || "");
      const kept = await keepConn({ url: cur.url, token: nu });
      token.value = nu;
      useMsg.show(kept ? "토큰 확인을 켰어요. 토큰을 저장했어요. 같은 PocketRisu 서버를 쓰는 다른 기기도 이 토큰으로 접속돼요. 따로 쓰는 RisuAI에는 토큰을 넣어야 해요."
        : "토큰 확인을 켰지만 이 기기에 토큰을 저장하지 못했어요. 백엔드 시작 창에 표시된 데이터 폴더의 token.txt에 있는 토큰을 넣어 주세요.", kept);
    });
    const askRotate = () => {
      rotateArea.replaceChildren(
        el("span", { class: "ac2-help", style: "flex:1 1 200px;min-width:0;max-width:100%" }, "새로 만들면 지금 토큰은 바로 쓸 수 없어요. 다른 기기에는 새 토큰을 다시 넣어야 해요."),
        el("button", { class: "ac2-btn ac2-danger", on: { click: doRotate } }, "새로 만들기"),
        el("button", { class: "ac2-btn", on: { click: () => rotateArea.replaceChildren(rotateBtn) } }, "취소"));
    };
    const doRotate = async () => {
      const res = await bridge("/settings/token/rotate", { method: "POST", body: "{}" });
      rotateArea.replaceChildren(rotateBtn);
      if (!res.ok || !res.json || !res.json.token) return rotateMsg.show(errText(res), false);
      const cur = await conn();
      const nu = String(res.json.token);
      // the new token takes effect here only once the backend accepts it as
      // the token it keeps
      const probe = await bridge("/settings/token", { method: "GET" }, { url: cur.url, token: nu });
      if (!probe.ok || !probe.json || probe.json.last4 !== nu.slice(-4)) {
        return rotateMsg.show("새 토큰이 백엔드에 저장된 토큰과 맞는지 확인하지 못했어요. 백엔드 시작 창에 표시된 데이터 폴더의 token.txt에 있는 토큰을 직접 넣어 주세요.", false);
      }
      const kept = await keepConn({ url: cur.url, token: nu });
      token.value = nu;
      if (kept) rotateMsg.show("새 토큰을 확인하고 저장했어요. 같은 PocketRisu 서버를 쓰는 다른 기기도 새 토큰을 써요.", true);
      else rotateMsg.show("새 토큰을 확인했지만 이 기기에 저장하지 못했어요. 창을 닫기 전에 반드시 복사해 두세요.", false);
      showTokenOnce(nu);
      loadTokenInfo();
    };
    // The new token is shown this once, to copy to the other devices; after closing, the screen never
    // shows it again (token.txt in the shared data directory still has it).
    function showTokenOnce(value) {
      const field = el("input", { class: "ac2-tokfield", readonly: "readonly", value, "aria-label": "새 접속 토큰" });
      const note = el("div", { class: "ac2-help" },
        el("strong", {}, "지금 반드시 복사하세요. "),
        "이 토큰은 이번 한 번만 보여요. 다른 기기의 연결 및 시스템 화면에 붙여 넣고, 다른 사람이 볼 수 없는 곳에 보관하세요. 창을 닫으면 다시 보이지 않아요.");
      const copied = el("div", { class: "ac2-msg ac2-ok", role: "status" });
      copied.hidden = true;
      const copy = async () => {
        field.focus();
        field.select();
        let ok = false;
        try { await navigator.clipboard.writeText(value); ok = true; } catch (_) {
          try { ok = document.execCommand("copy"); } catch (_) { ok = false; }
        }
        copied.textContent = ok ? "복사했어요." : "자동 복사가 막혀 있어요. 선택된 토큰을 길게 눌러 복사해 주세요.";
        copied.className = "ac2-msg " + (ok ? "ac2-ok" : "ac2-err");
        copied.hidden = false;
      };
      const close = () => { field.value = ""; overlay.remove(); };
      const overlay = el("div", { class: "ac2-overlay", role: "dialog", "aria-modal": "true", "aria-label": "새 접속 토큰" },
        el("div", { class: "ac2-dialog" },
          el("div", { class: "ac2-dhead" }, el("div", { class: "ac2-label" }, "새 접속 토큰"), el("button", { class: "ac2-x", "aria-label": "닫기", on: { click: close } }, "×")),
          field, note,
          el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: copy } }, "복사")),
          copied));
      document.body.append(overlay);
      field.select();
    }
    const rotateBtn = el("button", { class: "ac2-btn ac2-danger", on: { click: askRotate } }, "토큰 새로 만들기");
    rotateArea.append(rotateBtn);
    body.append(
      el("div", { class: "ac2-box" },
        el("label", { class: "ac2-label", for: "ac2-url" }, "이 기기에서 백엔드에 접속할 주소"), url,
        el("label", { class: "ac2-label", for: "ac2-token" }, "접속 토큰"),
        token,
        el("div", { class: "ac2-acts" }, sbtn("연결 시험", () => check(true))),
        el("div", { class: "ac2-acts" }, status.node, nextStep),
        addresses,
        el("div", { class: "ac2-help" }, "백엔드가 토큰을 처음 만든 뒤 첫 연결에는 토큰을 자동으로 받아 저장해요. 토큰은 백엔드 창과 데이터 폴더 token.txt에서도 확인할 수 있고, 여기에 직접 붙여 넣어도 연결됩니다. 토큰 사용이 켜져 있으면 받을 주소가 ‘이 기기만’이어도 모든 요청에서 토큰을 확인합니다. 주소는 기기마다 따로 저장돼요. 토큰은 플러그인 저장소에 저장돼서, 같은 PocketRisu 서버를 쓰는 기기라면 한 번만 넣으면 돼요.")),
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "백엔드 토큰"),
        el("label", { class: "ac2-chip", for: "ac2-tokcheck" }, useTok, "접속 토큰 사용"),
        el("div", { class: "ac2-help" }, "끄면 토큰 없이도 접속돼요. 처음에는 켜져 있어요."), useMsg.node,
        tokenInfo, rotateArea, rotateMsg.node));
    // left after the question: a delayed or running check ends with it
    setDirtyCheck(body, () => formConn({ url: url.value, token: token.value }) !== savedConn || (!sendingUseTok && !!useTok.checked !== savedUseTok),
      () => { asked++; stopTyping(); });
    check();
  }

  async function settingsView() {
    return bridge("/v2/settings", { method: "GET" });
  }
  async function storySettingsBox(snapshot, current, changed) {
    const snap = await snapshot;
    if (!current()) return null;
    const note = msgBox();
    const options = [
      ["props_enabled", "props", "극중 소품 원문함", "꺼도 저장된 소품은 지워지지 않아요."],
      ["awareness_views_enabled", "awareness", "인지 조회 \u00b7 배역 스포일러 가림", "꺼도 저장된 배역 설정은 지워지지 않아요."],
    ];
    const switches = options.map(([key, route, label, help]) => {
      const enabled = snap.ok && snap.json && snap.json[key];
      const field = toggle("ac2-" + key, label, enabled === true, async (next) => {
        if (writing) { note.show(BUSY_TEXT, false); return false; }
        button.disabled = true;
        note.clear();
        try {
          const r = await oneWrite(() => bridge("/v2/" + route + "/settings", { method: "POST", body: JSON.stringify({ enabled: next }) }), null, note.node);
          if (!r.ok) { note.show(errText(r), false); return false; }
          changed(key, r.json.enabled === true);
          return r.json.enabled === next;
        } catch (_) {
          note.show("설정을 저장하지 못했어요.", false);
          return false;
        } finally { button.disabled = false; }
      });
      const button = field.children[1];
      button.disabled = typeof enabled !== "boolean";
      return el("div", { class: "ac2-field" }, field, setHelp(help));
    });
    if (!snap.ok) note.show(errText(snap), false);
    else if (options.every(([key]) => typeof snap.json?.[key] !== "boolean")) note.show("이 백엔드는 소품 원문함과 인지 조회 설정을 지원하지 않아요.", false);
    return sb1("이야기 보기", "", ...switches, note.node);
  }
  function settingsPart(res, key) {
    return res.ok ? { ...res, json: res.json[key] } : res;
  }
  function roleSettings(snapshot, id, model) {
    const role = (snapshot.role_list || []).find((r) => r.id === id) || {};
    return { ...model, has_key: !!role.has_key, key_set: !!role.has_key, key_last4: role.key_last4 || "" };
  }
  // the placement diagram's memory block (0 system, 1 lorebook, 2 past chat,
  // 3 latest input) and what each placement means for the cache
  const PLACE_AT = { after_first_system: 1, auto: 3, after_anchor_marker: 3, after_last_cache_point: 3, before_latest_user: 3, end: 4 };
  const PLACE_NOTE = {
    auto: "앵커 마커가 있으면 그 메시지 뒤, 없으면 최신 사용자 입력 앞에 넣어요.",
    before_latest_user: "최신 사용자 입력 바로 앞에 넣어요. 그 앞부분은 매 턴 같아 캐시에 남기 쉬워요.",
    after_anchor_marker: "앵커 마커가 든 마지막 메시지 뒤에 넣어요. 마커가 앞쪽에 있을수록 매 턴 바뀌는 구간이 길어져요.",
    after_last_cache_point: "요청의 마지막 캐시 지점 뒤에 넣어요. 캐시 지점 앞은 그대로 남아요.",
    after_first_system: "첫 system 메시지 뒤에 넣어요. 기억은 매 턴 바뀌므로 그 뒤 전체가 매 턴 바뀌는 구간이 돼요.",
    end: "요청 메시지 끝에 넣어요. 최신 입력까지 앞부분에 들어가요.",
  };
  const TRANSPORT_CARD = { text: ["file", "텍스트 블록", "기억을 글로 넣어요 (기본)"], google_pdf: ["layers", "Google PDF 첨부", "최신 사용자 메시지에 PDF로 붙여요"],
    llm_gateway_pdf: ["link", "OpenAI 호환 PDF", "LLM Gateway 등에 PDF로 보내요"], provider_manager_pdf: ["turn", "Yumi 실험 전달", "PDF 생성을 Yumi에 맡겨요"] };
  const secondsText = (s) => (s >= 60 ? Math.floor(s / 60) + "분" + (Math.round(s % 60) ? " " + Math.round(s % 60) + "초" : "") : Math.round(s) + "초");
  async function budgetTab(body) {
    const current = settingsRender(body);
    const status = msgBox();
    const mem = el("input", { id: "ac2-mem", type: "number", min: "0", step: "100", "aria-label": "기억 예산" });
    const sec = el("input", { id: "ac2-sec", type: "number", min: "0", step: "100", "aria-label": "비밀 예산" });
    const bodyBudget = el("input", { id: "ac2-body-chars", type: "number", min: "0", step: "100", "aria-label": "신체 상태 예산" });
    const tendencyBudget = el("input", { id: "ac2-tendency-chars", type: "number", min: "0", step: "100", "aria-label": "몸 변화 성향 예산" });
    const placement = el("select", { id: "ac2-placement", "aria-label": "기억 주입 위치" });
    const transport = el("select", { id: "ac2-transport", "aria-label": "기억 전달 방식" });
    const transportLabels = { text: "텍스트 (기본)", google_pdf: "Google 직접 연결 PDF", llm_gateway_pdf: "OpenAI 호환 PDF (LLM Gateway 등)", provider_manager_pdf: "Yumi Provider PDF (실험)" };
    let policy, ttlPolicy;
    const anchor = el("input", { id: "ac2-anchor", "aria-label": "앵커 마커", placeholder: "<ARCHIVE_CENTER_MEMORY_ANCHOR>" });
    const anchorField = el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-anchor" }, "앵커 마커"), anchor,
      el("div", { class: "ac2-help" }, "프롬프트 안에 이 글자가 든 마지막 메시지 뒤에 넣어요."));
    const showAnchor = () => { anchorField.hidden = placement.value !== "auto" && placement.value !== "after_anchor_marker"; };
    placement.addEventListener("change", showAnchor);
    // UI v2.2 기억 주입 배치도: one card with the placement buttons, where the
    // chosen placement puts the memory block, which part of the request stays
    // the same turn to turn (a schematic), and the anchor field and notes.
    // The select underneath stays the value saved.
    const placeSeg = el("div", { class: "ac2-seg ac2-place-seg", role: "group", "aria-label": "기억 주입 위치 선택" });
    const stabView = el("div", { style: "display:flex;align-items:center;flex-wrap:wrap;gap:6px" });
    const diagramView = el("div", { class: "ac2-field" });
    let lastKnownPrefixPct = null; // measured by the cache guard on the last turn, never invented
    const diagram = el("section", { class: "ac2-card2 ac2-v3-sb1" },
      el("div", { class: "ac2-cardhead" }, el("h2", {}, "어디에 넣을까", el("small", { class: "ac2-help" }, "기억 주입 배치도")), stabView),
      placeSeg, placement, diagramView, anchorField,
      el("div", { class: "ac2-help" }, "자동은 앵커 마커가 있으면 그 메시지 뒤, 없으면 최신 사용자 입력 앞에 넣어요. 찾는 자리가 없으면 최신 사용자 입력 앞을 써요. 마커 확인 자체는 메시지별 마커 유무만 알려요. 원문 수집(capture)이 켜져 있으면(기본값) 메시지 원문도 관측/분석을 위해 백엔드로 보내요. 해시 전용 모드에서는 길이와 해시 등 메타데이터를 보내요."),
      el("div", { class: "ac2-help" }, "PocketRisu는 Claude나 Gemini 요청으로 바꿀 때 system 메시지를 맨 앞으로 올려요. 첫 system 뒤에 넣은 기억은 그때 캐시 앞부분을 바꿀 수 있어서, 이 경우 이번 턴 주입 화면에 경고가 나와요."));
    const PLACE_SEG = { auto: "자동 (권장)", before_latest_user: "최신 입력 앞", after_anchor_marker: "앵커 마커 뒤", after_last_cache_point: "마지막 캐시 지점 뒤", after_first_system: "첫 system 뒤", end: "요청 끝" };
    const PLACE_STAB = { auto: ["높음 (권장)", "var(--ok)"], before_latest_user: ["높음 (권장)", "var(--ok)"], after_last_cache_point: ["높음 (권장)", "var(--ok)"],
      end: ["높음 (끝단)", "var(--ok)"], after_anchor_marker: ["앵커 위치 따름", "var(--accink)"], after_first_system: ["주의 (앞쪽 캐시 영향)", "var(--warnink)"] };
    const drawStab = () => {
      const [grade, tone] = PLACE_STAB[placement.value] || ["배치 기준 확인", "var(--ink2)"];
      stabView.replaceChildren(...nodes(el("small", { class: "ac2-help" }, "캐싱 안정도"), el("b", { class: "ac2-stab", style: "color:" + tone }, grade),
        Number.isFinite(lastKnownPrefixPct) ? el("small", { class: "ac2-help", title: "직전 턴 캐시 가드가 잰 값" }, "실측 프리픽스 " + Math.round(lastKnownPrefixPct) + "%") : null));
    };
    const drawDiagram = () => {
      const place = placement.value;
      const opts = Array.from(placement.options);
      placeSeg.replaceChildren(...opts.map((o) => el("button", { type: "button", "aria-pressed": String(place === o.value), on: { click: () => {
        placement.value = o.value;
        placement.dispatchEvent(new Event("change"));
      } } }, PLACE_SEG[o.value] || o.textContent || o.value)));
      placeSeg.hidden = opts.length === 0;
      placement.hidden = opts.length > 0;
      const at = PLACE_AT[place] ?? 3;
      const blocks = ["시스템", "로어북", "과거 대화", "최신 입력"];
      blocks.splice(at, 0, "AC2 기억");
      const safe = place === "end" ? 3 : at;
      diagramView.replaceChildren(
        el("div", { class: "ac2-diagram", style: "--tracks:repeat(" + blocks.length + ",minmax(0,1fr))" },
          el("div", { class: "ac2-prompt" }, ...blocks.map((b, i) => el("div", { class: "ac2-block" + (i === at ? " ac2-mem" : "") }, b))),
          el("div", { class: "ac2-braces" },
            el("span", { class: "ac2-t-ok", style: "grid-column:span " + safe }, "캐시 유지 구간"),
            el("span", { class: "ac2-t-warn", style: "grid-column:span " + (blocks.length - safe) }, "매 턴 변경 구간"))),
        el("div", { class: "ac2-help" }, PLACE_NOTE[place] || "고른 자리에 기억을 넣어요."));
      drawStab();
    };
    placement.addEventListener("change", drawDiagram);
    showAnchor();
    drawDiagram();
    // the delivery methods as cards; the select underneath stays the value saved
    const methods = el("div", { class: "ac2-choices", role: "group", "aria-label": "기억 전달 방식" });
    const drawMethods = () => {
      const modes = Array.from(transport.options).map((o) => o.value);
      methods.replaceChildren(...modes.map((mode) => {
        const [icon, label, note] = TRANSPORT_CARD[mode] || ["file", transportLabels[mode] || mode, ""];
        return el("button", { type: "button", class: "ac2-choice", "aria-pressed": String(transport.value === mode), on: { click: () => {
          transport.value = mode;
          transport.dispatchEvent(new Event("change"));
        } } }, el("span", { style: "display:flex;align-items:center;gap:8px" }, iconSvg(icon), el("b", {}, label)), note ? el("small", {}, note) : null);
      }));
      transport.hidden = modes.length > 0;
    };
    transport.addEventListener("change", () => { status.clear(); drawMethods(); });
    // 1.10 TTL survival guard: the backend's seconds (0 = off)
    const ttlGuard = el("input", { id: "ac2-ttl-guard", type: "number", step: "10", "aria-label": "몇 초 지나면 바로 보내기 (0 = 끔)" });
    const ttlWindow = el("input", { id: "ac2-ttl-window", type: "number", step: "10", "aria-label": "캐시 유지 시간 (초)" });
    let savedTTL = [];
    // body and tendency ceilings: independent, 0 = section off. An older
    // backend that does not send them keeps its fixed budgets and is only sent
    // the two fields once they are edited.
    let fixedBudgets = null, savedBody = [3000, 3000], hasBodyBudgetFields = false;
    const cacheModes = {
      auto: ["기본 (추천)", "안쨩, Jevcache, Dusk 같은 캐시 플러그인을 쓰거나, 잘 모르면 이걸로 두세요. 알림이 겹치면 화면 설정에서 AC2 캐시 경고만 끄고, PDF 모드일 때는 안쨩 캐시 보정을 끄는 편이 좋아요."],
      risuai_claude: ["순정 RisuAI + Claude (캐시 플러그인 없음)", "다른 캐시 플러그인 없이 RisuAI 기본 Claude 캐싱을 쓸 때 고르세요. 매 턴 바뀌는 AC2 기억 때문에 앞부분 캐시가 깨지지 않게 마지막 캐시 지점만 1칸 앞으로 맞춰 줍니다."],
      pocketrisu_preset: ["PocketRisu 모델 프리셋 (Claude / Gemini)", "PocketRisu에서 모델 프리셋으로 Claude나 Gemini를 쓸 때만 고르세요. system 역할 기억이 맨 앞으로 밀려 캐시가 깨지는 일을 막아 줍니다."],
      both: ["기존 설정 (둘 다 켜짐, 위 셋 중 하나를 골라 저장하세요)", "현재 순정 RisuAI용과 PocketRisu용 설정이 동시에 켜져 있어요. 실제로 쓰는 환경 하나만 골라 저장해 주세요."],
    };
    const cacheMode = el("select", { id: "ac2-cache-mode", "aria-label": "내 캐시 환경" });
    const cacheModeHelp = el("div", { class: "ac2-help", "aria-live": "polite" });
    const drawCacheModeHelp = () => { cacheModeHelp.textContent = (cacheModes[cacheMode.value] || cacheModes.auto)[1]; };
    cacheMode.addEventListener("change", drawCacheModeHelp);
    const cacheModeField = el("div", { class: "ac2-field" },
      el("label", { class: "ac2-label", for: "ac2-cache-mode" }, "내 캐시 환경"), cacheMode, cacheModeHelp);
    cacheModeField.hidden = true;
    let hasUserRole = false, hasShift = false, hasRates = false;
    // the main model's prices, for the cost estimate only (blank: looked up)
    const rateInput = (id, label) => el("input", { id, type: "number", min: "0", step: "any", placeholder: "자동", "aria-label": label });
    const rateIn = rateInput("ac2-rate-in", "입력 단가 ($/1M 토큰)"), rateOut = rateInput("ac2-rate-out", "출력 단가 ($/1M 토큰)");
    const ratesField = el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-rate-in" }, "모델 단가 직접 입력 ($/1M 토큰, 비우면 자동)"),
      el("div", { class: "ac2-grid" }, rateIn, rateOut),
      el("div", { class: "ac2-help" }, "Claude 공식 모델과 OpenRouter는 자동 계산해요. 다른 모델의 달러 비용까지 보고 싶을 때만 적으세요. 공식 정가 기준 추정이며 저장을 눌러야 적용돼요."));
    ratesField.hidden = true;
    const controls = [mem, sec, placement, anchor, transport, ttlGuard, ttlWindow, bodyBudget, tendencyBudget, cacheMode, rateIn, rateOut];
    const draft = () => controls.map((i) => i.value);
    // the values last read or saved (the empty form's until then), and the ones a save under way has sent
    let clean = null, sending = null;
    const edited = () => { const now = draft(); return !!clean && now.some((v, i) => v !== (sending || clean)[i]); };
    const fill = (j, sent, initial = false) => {
      const before = draft();
      savedTTL = [j.cache_ttl_guard_seconds ?? policy.ttl_guard_default_seconds, j.cache_ttl_window_seconds || ttlPolicy.default_window_when_enabled_seconds];
      if (j.body_chars != null || j.tendency_chars != null) hasBodyBudgetFields = true;
      savedBody = [Number(j.body_chars ?? fixedBudgets?.body ?? 3000), Number(j.tendency_chars ?? fixedBudgets?.tendency ?? 3000)];
      if (initial) {
        const labels = { auto: "자동", before_latest_user: "최신 사용자 입력 앞", after_anchor_marker: "앵커 마커 뒤", after_last_cache_point: "마지막 캐시 지점 뒤", after_first_system: "첫 system 뒤", end: "요청 메시지 끝" };
        placement.replaceChildren(...(j.placements || []).map((p) => el("option", { value: p }, labels[p] || p)));
      }
      hasUserRole = typeof j.non_hoist_user_delivery === "boolean";
      hasShift = typeof j.shift_terminal_cache_point === "boolean";
      cacheModeField.hidden = !(hasUserRole || hasShift);
      const userOn = j.non_hoist_user_delivery === true, shiftOn = j.shift_terminal_cache_point === true;
      const modes = ["auto"];
      if (hasShift) modes.push("risuai_claude");
      if (hasUserRole) modes.push("pocketrisu_preset");
      if (userOn && shiftOn) modes.push("both");
      // A save can remove the legacy option while the selector is being edited.
      const modeIndex = controls.indexOf(cacheMode);
      if (!modes.includes(before[modeIndex])) before[modeIndex] = sent[modeIndex];
      cacheMode.replaceChildren(...modes.map((mode) => el("option", { value: mode }, cacheModes[mode][0])));
      const mode = userOn && shiftOn ? "both" : userOn ? "pocketrisu_preset" : shiftOn ? "risuai_claude" : "auto";
      const values = [j.memory_chars, j.secret_chars, j.placement, j.anchor, j.transport_mode || policy.transport_modes[0], ...savedTTL, ...savedBody.map(String), mode,
        j.cache_input_rate_per_1m > 0 ? String(j.cache_input_rate_per_1m) : "", j.cache_output_rate_per_1m > 0 ? String(j.cache_output_rate_per_1m) : ""];
      hasRates = typeof j.cache_input_rate_per_1m === "number" && typeof j.cache_output_rate_per_1m === "number";
      ratesField.hidden = !hasRates;
      controls.forEach((input, i) => { input.value = before[i] === sent[i] ? values[i] : before[i]; });
      clean = controls.map((input, i) => (before[i] === sent[i] ? input.value : String(values[i] ?? "")));
      drawCacheModeHelp();
      for (const c of ceilings) c.sync(); // the sliders follow the fields just filled
      showAnchor(); drawDiagram(); drawMethods();
      return before.some((v, i) => v !== sent[i]);
    };
    // Go's ceilings side by side, read only; none on a backend without them
    const summaryBox = el("div");
    const drawSummary = (summary) => {
      const card = budgetSummaryCard(summary);
      summaryBox.hidden = !card;
      summaryBox.replaceChildren(...nodes(card));
    };
    drawSummary(null);
    let saves = 0;
    const save = async () => {
      status.clear();
      if (!policy) return; // settings are still loading
      const m = mem.value.trim(), s = sec.value.trim();
      const b = bodyBudget.value.trim(), t = tendencyBudget.value.trim();
      if (!/^\d+$/.test(m) || !/^\d+$/.test(s) || !/^\d+$/.test(b) || !/^\d+$/.test(t)) return status.show(ERR_TEXT.invalid_budget, false);
      const sendBody = hasBodyBudgetFields || Number(b) !== savedBody[0] || Number(t) !== savedBody[1];
      const tg = ttlGuard.value.trim() || String(policy.ttl_guard_default_seconds), tw = ttlWindow.value.trim() || String(ttlPolicy.default_window_when_enabled_seconds);
      if (!/^\d+$/.test(tg) || !/^\d+$/.test(tw) || Number(tg) < ttlPolicy.min_seconds || Number(tg) >= (Number(tw) || ttlPolicy.default_window_when_enabled_seconds)) return status.show(ERR_TEXT.invalid_cache_ttl, false);
      const sent = draft(), mine = ++saves;
      const mode = cacheMode.value;
      sending = sent;
      const res = await bridge("/v2/settings/memory", { method: "POST", body: JSON.stringify({ memory_chars: Number(m), secret_chars: Number(s), placement: placement.value, anchor: anchor.value, transport_mode: transport.value,
        ...(Number(tg) === savedTTL[0] ? {} : { cache_ttl_guard_seconds: Number(tg) }),
        ...(Number(tw) === savedTTL[1] ? {} : { cache_ttl_window_seconds: Number(tw) }),
        ...(sendBody ? { body_chars: Number(b), tendency_chars: Number(t) } : {}),
        ...(hasUserRole ? { non_hoist_user_delivery: mode === "pocketrisu_preset" || mode === "both" } : {}),
        ...(hasShift ? { shift_terminal_cache_point: mode === "risuai_claude" || mode === "both" } : {}),
        ...(hasRates ? { cache_input_rate_per_1m: Number(rateIn.value) || 0, cache_output_rate_per_1m: Number(rateOut.value) || 0 } : {}) }) });
      if (mine !== saves) return;
      sending = null;
      if (!res.ok) return status.show(errText(res), false);
      keepAnchor(res.json.anchor || "");
      if (!current()) return;
      const dirty = fill(res.json, sent);
      clearLeave();
      drawStack();
      status.show(dirty ? "저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요." : "저장했어요. 다음 응답부터 적용돼요.", true);
      if (summaryBox.hidden) return;
      const next = await settingsView(); // the ceilings as Go now adds them up
      if (current() && mine === saves) drawSummary(next.ok ? next.json.budget_summary : null);
    };
    // 1.10 opt-in real cache monitor: this browser only, off by default
    const monNote = msgBox();
    const monView = el("div", { class: "ac2-field" });
    const estimateView = el("div", { class: "ac2-field" }), costView = el("div", { class: "ac2-field" });
    let estimateRead = 0;
    const monDraw = async () => {
      if (!monView.isConnected && monView.dataset.drawn) { if (cacheMon.view === monDraw) cacheMonWatch(null); return; }
      monView.dataset.drawn = "1";
      const s = cacheMonSummary();
      const lines = cacheMon.on ? [...s.lines, s.alert].filter(Boolean) : ["꺼져 있어요. 꺼져 있는 동안은 브라우저 요청 기록을 전혀 읽지 않아요."];
      monView.replaceChildren(...lines.map((t, i) => el("div", { class: "ac2-help" }, cacheMon.on && i === 0 ? CACHE_MEASURE_TITLE + " — " + t : t)));
      const read = ++estimateRead;
      const chat = await currentChatId();
      if (read !== estimateRead || !estimateView.isConnected) return;
      const guard = cacheGuardFor(chat);
      const pfx = guard && guard.prefix_match_pct != null ? Number(guard.prefix_match_pct) : null;
      lastKnownPrefixPct = Number.isFinite(pfx) ? pfx : null;
      drawStab();
      const t = guard && cacheGuardText(guard);
      costView.replaceChildren(...cacheCostText(guard && guard.cache_cost).map((l, i) => el("div", { class: "ac2-help" }, i ? l : CACHE_COST_TITLE + ": " + l)));
      estimateView.replaceChildren(...(t ? [t.label, t.detail, t.bypass ? "TTL 우회" : "", ...t.reasons].filter(Boolean) : ["아직 배치 추정이 없어요."])
        .map((line) => el("div", { class: "ac2-help" }, line)));
      // TTL 타임라인: the gap before the last request against its cache window
      // (the guard's own numbers; the guard line is the saved guard)
      const win = guard && guard.ttl_window === "1h" ? 3600 : guard && guard.ttl_window === "5m" ? 300 : Number(ttlWindow.value) || 0;
      const gap = guard && guard.elapsed_seconds != null ? Number(guard.elapsed_seconds) : null;
      const gsec = Number(ttlGuard.value) || 0;
      if (!win || gap == null) { ttlView.replaceChildren(el("div", { class: "ac2-help" }, "직전 요청과의 간격이 기록되면 캐시 유지 시간 중 얼마나 지났는지 막대로 보여 줘요.")); return; }
      const pct = Math.min(100, Math.round((100 * gap) / win));
      const tone = gap >= win ? "var(--bad)" : gsec && gap >= gsec ? "var(--warn)" : "var(--ok)";
      ttlView.replaceChildren(...nodes(
        el("div", { class: "ac2-kv" }, el("b", {}, "캐시 유지 시간"), tag(secondsText(win), "ok")),
        el("div", { class: "ac2-ttl", role: "img", "aria-label": "직전 요청 뒤 " + secondsText(gap) + ", 캐시 유지 시간 " + secondsText(win) },
          el("i", { style: "width:" + pct + "%;background:" + tone }), gsec > 0 && gsec < win ? el("b", { style: "left:" + (100 * gsec / win) + "%" }) : null),
        el("div", { class: "ac2-kv" }, el("small", { class: "ac2-help" }, "0초"), el("small", { class: "ac2-help" }, "직전 요청 뒤 " + secondsText(gap)), el("small", { class: "ac2-help" }, secondsText(win))),
        gsec > 0 && gsec < win ? el("div", { class: "ac2-help" }, "세로 선은 빠른 전달 시작 " + secondsText(gsec) + " 지점이에요.") : null));
    };
    const ttlView = el("div", { class: "ac2-field" });
    cacheMonWatch(monDraw);
    const monScan = sbtn("실측 스캔", async () => {
      monNote.clear();
      if (!cacheMon.on) return monNote.show("먼저 실제 캐시 적중률과 비용 측정을 켜 주세요.", false);
      await scanFetchLogs(false);
      if (cacheMon.denied) monNote.show("RisuAI가 요청 기록 읽기 권한을 주지 않았어요. 채팅은 그대로 이어져요.", false);
    });
    const monSwitch = toggle("ac2-cache-mon", "실제 캐시 적중률과 비용 보기", cacheMon.on, async (v) => {
      monNote.clear();
      if (v && typeof api.getFetchLogs !== "function") { monNote.show("이 RisuAI 버전에서는 요청 기록을 읽을 수 없어요.", false); return false; }
      const kept = await setCacheMonitor(v);
      if (v && cacheMon.denied) monNote.show("요청 기록 읽기 권한을 받지 못했어요. 켜 둔 상태에서 ‘실측 스캔’을 누르면 다시 물어봐요.", false);
      else if (!kept) monNote.show("이 브라우저에 저장하지 못했어요. 다시 열면 꺼진 상태로 돌아가요.", false);
      else monNote.show(v ? "켰어요. 다음 답변부터 실제 캐시 적중률과 비용을 측정해요." : "꺼져 있어요. 꺼져 있는 동안은 브라우저 요청 기록을 전혀 읽지 않아요.", true);
    });
    // the four ceilings by characters, all four set here and drawn live
    const stack = el("div", { class: "ac2-field" });
    const liveNum = (input) => Math.max(0, Number(input.value) || 0);
    const drawStack = () => {
      const parts = [["일반 기억", liveNum(mem), "var(--acc)"], ["비밀", liveNum(sec), "var(--vio)"],
        ["신체", liveNum(bodyBudget), "var(--ok)"], ["성향", liveNum(tendencyBudget), "var(--warn)"]];
      const sum = parts.reduce((a, [, n]) => a + n, 0);
      stack.replaceChildren(el("div", { class: "ac2-kv" }, el("span", { class: "ac2-label" }, "한 요청에 넣을 수 있는 최대 글자"), el("b", { class: "ac2-num" }, sum.toLocaleString("en-US") + "자")),
        el("div", { class: "ac2-stack", role: "img", "aria-label": parts.map(([k, n]) => k + " " + n + "자").join(", ") }, ...parts.filter(([, n]) => n > 0).map(([, n, c]) => el("i", { style: "flex:" + n + " 1 0;background:" + c }))),
        el("div", { class: "ac2-legend" }, ...parts.map(([k, n, c]) => el("span", {}, el("i", { class: "ac2-key", style: "background:" + c }), k + " " + n.toLocaleString("en-US") + "자"))),
        el("div", { class: "ac2-help" }, "상한일 뿐 채울 목표가 아니에요. 실제로 넣은 글자는 이번 턴 주입 화면에서 봐요."));
    };
    for (const i of [mem, sec, bodyBudget, tendencyBudget]) i.addEventListener("input", () => { status.clear(); drawStack(); });
    drawStack();
    // each ceiling: a slider beside its number field (the value saved), with
    // a tick where the last answer ended (when Go tells it)
    const memCtl = ceilingRange(mem, "기억 예산"), secCtl = ceilingRange(sec, "비밀 예산"), bodyCtl = ceilingRange(bodyBudget, "신체 상태 예산"), tendencyCtl = ceilingRange(tendencyBudget, "몸 변화 성향 예산");
    const ceilings = [memCtl, secCtl, bodyCtl, tendencyCtl];
    const ceilField = (id, label, ctl, help) => el("div", { class: "ac2-field" },
      el("div", { class: "ac2-kv" }, el("label", { class: "ac2-label", for: id }, label), ctl.note), ctl.node, help ? el("div", { class: "ac2-help" }, help) : null);
    // Go's own defaults (the settings' budgets), once they are read: put in the
    // fields only, saved with the rest
    let defaults = null;
    const resetBtn = sbtn("기본값으로 돌리기", () => {
      if (!defaults) return;
      [mem, sec, bodyBudget, tendencyBudget].forEach((input, i) => { if (defaults[i] !== null && defaults[i] !== undefined) input.value = String(defaults[i]); });
      for (const c of ceilings) c.sync();
      status.clear();
      drawStack();
    });
    resetBtn.disabled = true;
    const cachePart = (title, ...kids) => el("div", { class: "ac2-v3-sbpart" }, el("div", { class: "ac2-label" }, title), ...kids);
    body.append(
      sb1("한 번에 넣는 최대 분량", "",
        el("div", { class: "ac2-panel ac2-v3-capnote" }, iconSvg("delivery"), "상한일 뿐 채울 목표가 아니에요"),
        el("div", { class: "ac2-help" }, "네 예산은 따로 계산되는 상한입니다. 비밀 기억은 비밀 예산으로만 들어갑니다."),
        el("div", { class: "ac2-help" }, "추천: 기억 예산은 기본 3,000자로 시작하세요. 짧은 채팅이거나 토큰을 아끼고 싶으면 2,000자로 줄여 쓸 수 있고, 너무 크게 잡으면 필요 없는 기억이 더 많이 들어가요."),
        el("div", { class: "ac2-v3-ceils" },
          ceilField("ac2-mem", "기억 예산 (글자)", memCtl), ceilField("ac2-sec", "비밀 예산 (글자)", secCtl),
          ceilField("ac2-body-chars", "신체 상태 예산 (글자)", bodyCtl, "몸 상태를 기억 블록 끝에 따로 넣는 독립 상한이에요. 0이면 넣지 않아요."),
          ceilField("ac2-tendency-chars", "몸 변화 성향 예산 (글자)", tendencyCtl, "몸 변화 경향을 넣는 독립 상한이에요. 0이면 넣지 않아요.")),
        stack,
        el("div", { class: "ac2-acts" }, resetBtn, el("span", { class: "ac2-help" }, "기본값은 칸에만 채워요. 저장을 눌러야 적용돼요."))),
      summaryBox,
      diagram,
      sb1("어떤 모양으로 보낼까", "", el("label", { class: "ac2-label", for: "ac2-transport" }, "기억 전달 방식"), methods, transport,
        el("div", { class: "ac2-help" }, "이미 선택된 기억의 전달 형식만 바꿔요. Google PDF는 최신 사용자 메시지에 첨부되며, 변환할 수 없으면 텍스트를 유지해요. Yumi 실험 모드는 모델별 ‘텍스트 변환: Gemini PDF’와 전체 설정의 ‘수동 지정 기능 사용’을 모두 켜야 해요. 수동 지정이 꺼져 있으면 Yumi가 프롬프트 전체를 변환할 수 있으며 AC2가 제어할 수 없어요. PDF 생성과 오류 처리는 Yumi에 맡겨요.")),
      sb1("캐시", "캐시가 깨지지 않게 지키고, 실제 캐시 적중률과 절감 비용을 확인해요.",
        cacheModeField,
        cachePart("실제 캐시 적중률과 비용 보기", monSwitch,
          el("div", { class: "ac2-help" }, "답변이 끝난 뒤 토큰 숫자만 읽어 실제 캐시 적중률과 절감 비용을 보여 줘요. 대화 원문은 보내지 않아요. 처음 켤 때 RisuAI가 기록 읽기 권한을 물어봅니다."),
          monView, costView, el("div", { class: "ac2-acts" }, monScan), monNote.node),
        el("details", { class: "ac2-panel" },
          el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "세부 캐시 설정과 위치 진단 (필요할 때만)"),
          cachePart("캐시가 사라지기 전에 바로 보내기",
            el("div", { class: "ac2-grid" },
              el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-ttl-guard" }, "몇 초 지나면 바로 보내기 (0 = 끔)"), ttlGuard),
              el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-ttl-window" }, "캐시 유지 시간 (초)"), ttlWindow)),
            el("div", { class: "ac2-help" }, "답변 간격이 길어 캐시가 곧 끊길 때, 전처리와 서사 가이드를 잠깐 건너뛰고 기억을 바로 보내 캐시를 지킵니다. 예: 5분(300초) 캐시에서 210초."),
            ttlView),
          ratesField,
          cachePart(CACHE_ESTIMATE_TITLE, estimateView))),
      status.node,
      el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: save } }, "저장")));
    monDraw().catch(recordPluginError);
    const initial = draft(), started = saves;
    // asked about from the first keystroke: until the saved values are read,
    // what the empty form shows is what an edit is told from
    clean = initial.slice();
    setDirtyCheck(body, edited);
    const snapshot = await settingsView();
    const res = settingsPart(snapshot, "memory");
    if (!current() || saves !== started) return;
    if (!res.ok) return status.show(errText(res), false);
    policy = snapshot.json.policy;
    ttlPolicy = policy.ttl_guard;
    ttlGuard.setAttribute("min", String(ttlPolicy.min_seconds));
    ttlWindow.setAttribute("min", String(ttlPolicy.min_seconds));
    ttlGuard.setAttribute("placeholder", String(policy.ttl_guard_default_seconds));
    ttlWindow.setAttribute("placeholder", String(ttlPolicy.default_window_when_enabled_seconds));
    transport.replaceChildren(...policy.transport_modes.map((mode) => el("option", { value: mode }, transportLabels[mode] || mode)));
    initial[4] = transport.value;
    fixedBudgets = snapshot.json.budgets || null; // older backends: fallback for the body and tendency fields
    if (fixedBudgets) {
      defaults = [fixedBudgets.general_default, fixedBudgets.secret_default, fixedBudgets.body_default, fixedBudgets.tendency_default];
      resetBtn.disabled = !defaults.some((v) => v !== null && v !== undefined);
    }
    fill(res.json, initial, true);
    keepAnchor(res.json.anchor || "");
    drawStack();
    drawSummary(snapshot.json.budget_summary);
    monDraw().catch(recordPluginError); // the TTL timeline with the saved window and guard
    // what the last answer took of each ceiling, as a tick on its slider
    currentChatId().then((chat) => bridge(statusPath(chat), { method: "GET" })).then((run) => {
      if (!current()) return;
      const live = runtimeView(run);
      const inj = live && live.ok ? live.json.status.injection : null;
      if (!inj) return;
      memCtl.setUsed(inj.chars);
      secCtl.setUsed(inj.secret_chars);
      if (inj.body_fact_chars !== null && inj.body_fact_chars !== undefined) bodyCtl.setUsed(inj.body_fact_chars);
      if (inj.tendency_chars !== null && inj.tendency_chars !== undefined) tendencyCtl.setUsed(inj.tendency_chars);
    }).catch(recordPluginError);
  }

  // Critic (memory generation) and embedding connections. The choices, what
  // each provider needs, and the checks come from the backend's view.
  const REASONING_TEXT = { "": "기본", off: "끔", on: "켬", low: "낮음", medium: "보통", high: "높음", max: "최대" };
  // Shared connection controls for all five roles. Role-specific layouts and
  // advanced options wrap these same fields and credential-origin checks.
  function roleConnectionForm(saved, { ids, labels, provider, providers, json = false, host = false, urlPlaceholder = "", modelPlaceholder = "" }) {
    const model = el("input", { id: ids.model, value: host && saved.provider === HOST_PROVIDER ? "" : saved.model || "", autocomplete: "off", "aria-label": labels.model, placeholder: modelPlaceholder });
    const url = el("input", { id: ids.url, value: saved.url || "", autocomplete: "off", "aria-label": labels.url, placeholder: urlPlaceholder });
    const key = el("input", { id: ids.key, type: "password", autocomplete: "off", "aria-label": labels.key });
    const keyJson = json ? el("textarea", { id: ids.keyJson, rows: "4", "aria-label": labels.keyJson, class: "ac2-area" }) : null;
    const syncKeyOrigin = bindDraftKeys(url, () => providers.find((p) => p.id === provider())?.default_url, ...[key, keyJson].filter(Boolean));
    const get = () => {
      syncKeyOrigin();
      const id = provider();
      const typed = (keyJson && id === "vertex" ? keyJson : key).value.trim();
      return { provider: id, model: model.value.trim(), url: url.value.trim(), ...(typed ? { key: typed } : {}) };
    };
    return { model, url, key, keyJson, syncKeyOrigin, get };
  }
  function roleCapabilities(snapshot, id) {
    return (snapshot.role_list || []).find((r) => r.id === id)?.capabilities;
  }
  function rolePolicy(snapshot, id, ai) {
    return { policy: snapshot.policy, capabilities: roleCapabilities(snapshot, id), ai: roleSettings(snapshot, id, ai) };
  }
  // an address as the backend needs it to tell where a request goes: without
  // an account or query values, which may hold a key
  function capabilityUrl(raw) {
    try {
      const u = new URL(String(raw || "").trim());
      u.username = ""; u.password = "";
      for (const k of [...u.searchParams.keys()]) u.searchParams.set(k, "");
      return u.href;
    } catch (_) { return ""; }
  }
  // what the backend tells of a connection (provider_capability), shown as it
  // is: under the address where requests go and how it reads the address
  // typed, and whether it takes batches; under the tier each tier's note
  function connectionNotes() {
    const address = el("div", { class: "ac2-help" }), tiers = el("div", { class: "ac2-help" });
    let of = "";
    const fill = (node, lines) => {
      const told = lines.filter((t) => typeof t === "string" && t);
      node.replaceChildren(...told.map((t) => el("div", {}, t)));
      node.hidden = !told.length;
    };
    const show = (caps, provider) => {
      of = provider;
      const c = (caps && caps.provider_capability) || {};
      fill(address, [c.endpoint && "요청 주소: " + c.endpoint, c.endpoint_guide, c.batch && c.batch.note]);
      fill(tiers, (Array.isArray(c.tiers) ? c.tiers : []).map((t) => t && t.note && (t.id ? t.id + ": " : "") + t.note));
    };
    show(null, "");
    // another provider's notes do not stay while this one's are read
    return { address, tiers, show, keep: (provider) => { if (provider !== of) show(null, provider); } };
  }
  function capabilityReader(select, initial, initialProvider, initialModel, initialReasoning, initialUrl) {
    let revision = 0;
    let last = initial && { provider: initialProvider, model: initialModel, url: capabilityUrl(initialUrl), reasoning: initialReasoning || "", caps: initial, first: true };
    const read = (provider, model, reasoning, done, address) => {
      const mine = ++revision;
      const url = capabilityUrl(address);
      const apply = (caps) => {
        select.replaceChildren(...(caps.reasoning_choices || []).map((r) => el("option", { value: r }, REASONING_TEXT[r] || r)));
        select.value = (caps.reasoning_choices || []).includes(caps.reasoning_value) ? caps.reasoning_value : "";
        done(caps);
      };
      if (last && last.provider === provider && last.model === model && last.url === url) {
        const caps = last.caps;
        apply(last.first ? caps : { ...caps, reasoning_value: caps.reasoning_choices.includes(reasoning) ? reasoning : caps.reasoning_value });
        last.first = false;
        select.disabled = false;
        return read.pending = Promise.resolve({ ok: true });
      }
      select.disabled = true;
      const q = "provider=" + encodeURIComponent(provider) + "&model=" + encodeURIComponent(model) + "&reasoning=" + encodeURIComponent(reasoning) + (url ? "&url=" + encodeURIComponent(url) : "");
      return read.pending = bridge("/v2/settings/capabilities?" + q, { method: "GET" }).then((r) => {
        if (mine !== revision) return read.pending;
        if (r.ok) {
          last = { provider, model, url, reasoning, caps: r.json };
          apply(r.json);
          select.disabled = false;
        }
        return r;
      });
    };
    read.pending = Promise.resolve({ ok: true });
    read.skip = () => { revision++; select.disabled = false; read.pending = Promise.resolve({ ok: true }); };
    return read;
  }
  function tierOptions() { return ["", "standard", "flex", "priority"].map((v) => el("option", { value: v }, v || "기본")); }
  function cacheOptions(policy) {
    const labels = { "": "기본", off: "끔", ephemeral_5m: "Automatic 5 min", ephemeral_1h: "Automatic 1 hour" };
    return policy.claude_cache_modes.map((value) => el("option", { value }, labels[value] || value));
  }
  function u5Error(res) {
    return ({ bad_extra_headers_json: "Extra Headers는 JSON 객체로 넣어 주세요.", bad_extra_body_json: "Extra Body는 JSON 객체로 넣어 주세요." })[res.code] || errText(res);
  }
  // the critic's prompt, or the publisher's (like AC1): Go keeps the text
  // and its default
  const PROMPTS = {
    critic: { path: "/v2/settings/prompt", id: "ac2-prompt", who: "평론가", title: "기억을 만드는 지시문", warn: "기억을 만드는 지시문과 JSON 형식 설명이 함께 들어 있어요. 잘못 고치면 기억 만들기가 실패할 수 있어요. 그럴 때는 ‘기본값 복원’을 누르세요." },
    publisher: { path: "/v2/settings/publisher-prompt", id: "ac2-pub-prompt", who: "출판사", title: "서사 가이드 지시문", warn: "서사 가이드의 규칙 부분이에요. 단계별 항목과 출력 형식은 자동으로 붙어요. 근거(refs)를 적으라는 규칙을 빼면 항목이 버려질 수 있어요. 이상하면 ‘기본값 복원’을 누르세요." } };
  async function promptBox(which = "critic", snapshot) {
    const P = PROMPTS[which];
    const note = msgBox();
    const content = el("textarea", { id: P.id, rows: "16", class: "ac2-area ac2-wide", "aria-label": P.who + " 지시문" });
    let loaded = "";
    // a saved edit stays in use when a new version changes the default
    const inUse = el("div", { class: "ac2-help" });
    const apply = (v) => { content.value = loaded = v.content || ""; inUse.textContent = v.custom ? "직접 고친 지시문을 쓰는 중이에요. 새 판의 기본 지시문으로 바꾸려면 ‘기본값 복원’을 누르세요." : "기본 지시문을 쓰는 중이에요."; };
    let saves = 0, submittingVal = null; // the text a save under way has sent
    const save = async (reset) => {
      const sent = content.value, mine = ++saves;
      submittingVal = sent;
      let r;
      try { r = await bridge(P.path, { method: "POST", body: JSON.stringify(reset ? { reset: true } : { content: sent }) }); } finally { if (mine === saves) submittingVal = null; }
      if (mine !== saves) return;
      if (!r.ok) return note.show(errText(r), false);
      if (content.value === sent) apply(r.json);
      else loaded = r.json.content || "";
      if (box.isConnected) clearLeave();
      note.show(reset ? "기본값으로 돌아갔어요." : "지시문을 저장했어요.", true);
    };
    const box = el("details", { class: "ac2-box ac2-v3-prompt" }, el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, P.title + " (" + P.who + " 프롬프트 편집)"),
      el("div", { class: "ac2-warn" }, P.warn), inUse,
      el("label", { class: "ac2-help", for: P.id }, P.who + " 지시문"), content,
      el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: () => save(false) } }, "지시문 저장"),
        el("button", { type: "button", class: "ac2-btn", on: { click: () => save(true) } }, "기본값 복원")), note.node);
    const r = settingsPart(snapshot || await settingsView(), which === "critic" ? "critic_prompt" : "publisher_prompt");
    if (r.ok) apply(r.json); else note.show(errText(r), false);
    // edits not stored yet (kept over a redraw), and what leaving would lose:
    // while a save is on its way, any text but the one it sent
    box.unsaved = () => content.value !== loaded;
    box.dirty = () => content.value !== (submittingVal !== null ? submittingVal : loaded);
    return box;
  }
  // How many requests a connection may have in flight, as typed: a field left
  // empty is 0 (automatic), a whole number from 1 to 64 itself, anything else
  // NaN. A number field reports text it cannot read as empty, so its badInput
  // is asked first.
  const LANES_LABEL = "동시 요청 수 (비우면 자동)";
  // A 2.0 backend takes a save with a lane number and drops the number without
  // a word. Only a backend that tells the number in use (2.1) is asked for one.
  const lanesUnsupportedText = () => "동시 요청 수 지정은 백엔드를 " + PLUGIN_VERSION + " 이상으로 업데이트하면 쓸 수 있어요.";
  function backendHasLanes(view) {
    return [view && view.critic, view && view.embedding].some((role) => !!role && Object.prototype.hasOwnProperty.call(role, "effective_concurrency"));
  }
  function lanesInput(id, name, saved, placeholder) {
    return el("input", { id, type: "number", min: "1", max: "64", step: "1", value: saved > 0 ? String(saved) : "", placeholder, "aria-label": name });
  }
  function lanesOf(input) {
    if (input.validity && input.validity.badInput) return NaN;
    const typed = String(input.value).trim();
    if (typed === "") return 0;
    const n = /^\d+$/.test(typed) ? Number(typed) : NaN;
    return n >= 1 && n <= 64 ? n : NaN;
  }
  // embedDraft: the embedding form's unsaved values, kept when the critic is
  // drawn again; carry: the preset shown, and the critic form's unsaved
  // values and the concurrency kept when the embedding is drawn again.
  // keep: the boxes with unsaved edits, as they are: [publisher, critic
  // prompt, presets]
  async function modelsTab(body, keep, done, embedDraft, carry) {
    const current = settingsRender(body);
    const kept = carry || {};
    let selectedPresetId = kept.selectedPresetId;
    const cd = kept.criticDraft || null;
    let tail; // the publisher and prompt boxes; kept as they are when the critic/embedding save redraws
    const status = msgBox();
    const boxUnsaved = (b) => !!(b && (b.unsaved ? b.unsaved() : b.dirty && b.dirty()));
    const boxDirty = (b) => !!(b && b.dirty && b.dirty());
    const [keptNarrative, keptPrompt, keptPresets] = keep || [];
    const keptBoxes = [keptNarrative, keptPrompt, keptPresets].filter(Boolean);
    // what was kept is not on the screen while the settings are read again,
    // and may stay the only thing on it: leaving asks about it all the same
    if (keptBoxes.length || kept.unsaved) setDirtyCheck(body, () => !!kept.unsaved || keptBoxes.some(boxDirty));
    const snapshot = await settingsView();
    const res = settingsPart(snapshot, "models");
    if (!current()) return;
    // a failed read after a save still shows the boxes with unsaved edits
    if (!res.ok) {
      setDirtyCheck(keptBoxes.length ? body : null, keptBoxes.length ? () => keptBoxes.some(boxDirty) : null);
      if (keptPresets) { // a preset saved from here reads the whole screen again
        const again = async (message, target, sent, selectId) => {
          if (!current()) return;
          if (selectId !== undefined) selectedPresetId = selectId;
          const boxes = [keptNarrative, keptPrompt, keptPresets].map((b) => (boxUnsaved(b) ? b : null));
          body.replaceChildren();
          await modelsTab(body, boxes, message, embedDraft, { ...kept, selectedPresetId });
        };
        again.connectionDraft = () => undefined;
        again.select = (id) => { selectedPresetId = id; };
        keptPresets.follow(again);
      }
      body.append(status.node, ...keptBoxes);
      return status.show(errText(res), false);
    }
    const policy = snapshot.json.policy;
    const view = { ...res.json, policy, critic: roleSettings(snapshot.json, "critic", res.json.critic), embedding: roleSettings(snapshot.json, "embedding", res.json.embedding) };
    // 1.10 named presets and the saved keys' places (never the keys)
    const catalog = settingsPart(snapshot, "presets");
    if (!current()) return;
    const vault = catalog.ok && catalog.json && Array.isArray(catalog.json.vault) ? catalog.json.vault : [];
    // the decision providers a decision preset may use (absent: none offered)
    const decPart = settingsPart(snapshot, "decision");
    const decView = decPart.ok && decPart.json ? decPart.json : {};
    let provider = cd ? cd.provider : view.critic.provider || "";
    // 1.10: the RisuAI host relay is offered beside the backend's providers
    const providers = (view.providers || []).concat(view.host_provider ? [{ ...view.host_provider, label: HOST_LABEL }] : []);
    const info = () => providers.find((p) => p.id === provider) || null;
    // a field: its label over its input, with a help line when given
    const field = (id, label, input, ...help) => el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: id }, label), input, ...help);
    // the providers as one drop-down, "" first when given
    const choose = (id, label, list, none, cur, onChange) => {
      let was = cur; // the same choice again changes nothing
      const s = el("select", { id, "aria-label": label, on: { change: () => { if (s.value !== was) { was = s.value; return onChange(s.value); } } } },
        ...(none ? [{ id: "", label: none }] : []).concat(list).map((p) => {
          const o = el("option", { value: p.id }, p.label);
          if (p.id === cur) o.selected = true;
          return o;
        }));
      return s;
    };
    const pick = choose("ac2-cprov", "평론가 제공자", providers, "사용 안 함", provider, (id) => {
      provider = id;
      keyIn.value = ""; keyJson.value = ""; // a key typed for another provider never goes to this one
      syncKeyOrigin();
      chosenReasoning = view.critic.provider === provider ? view.critic.reasoning || "" : "";
      // the number fits the service it was set for; one typed and not saved stays
      if (!criticLanesEdited) criticLanes.value = view.critic.provider === provider && view.critic.concurrency > 0 ? String(view.critic.concurrency) : "";
      return draw();
    });
    const criticForm = roleConnectionForm(cd ? { ...view.critic, provider: cd.provider, model: cd.model, url: cd.url } : view.critic, { ids: { model: "ac2-model", url: "ac2-curl", key: "ac2-ckey", keyJson: "ac2-ckeyjson" },
      labels: { model: "모델", url: "주소", key: "API 키", keyJson: "서비스 계정 JSON" }, provider: () => provider, providers, json: true, host: true });
    const { model, url, key: keyIn, keyJson, syncKeyOrigin } = criticForm;
    const reasoning = el("select", { id: "ac2-reason", "aria-label": "추론" });
    const retries = el("input", { id: "ac2-retries", type: "number", min: "0", max: "10", step: "1", value: String(view.critic.retries ?? 3), "aria-label": "다시 시도 횟수" });
    const knownChars = el("input", { id: "ac2-known-chars", type: "number", min: "0", step: "1000", value: String(view.critic.known_chars ?? 50000), "aria-label": "평론가 요청 최대 크기" });
    const lanesSupported = backendHasLanes(view);
    const criticLanes = lanesInput("ac2-critic-lanes", "평론가 동시 요청 수", view.critic.concurrency, "자동 (현재 " + (view.critic.effective_concurrency || 4) + "개)");
    // a number the user typed since the last save (drawn again, the form starts without one)
    let criticLanesEdited = !!cd && !!kept.criticLanesEdited;
    criticLanes.addEventListener("input", () => { criticLanesEdited = true; });
    const number = (id, name, value, step) => el("input", { id, type: "number", step, value: value ?? "", placeholder: "기존 기본값", "aria-label": name });
    const timeout = number("ac2-timeout", "응답 대기 시간(초)", view.critic.timeout_ms == null ? "" : view.critic.timeout_ms / 1000, "1");
    const temperature = number("ac2-temperature", "Temperature", view.critic.temperature, "0.1");
    const maxTokens = number("ac2-max-tokens", "Max Tokens", view.critic.max_tokens, "1");
    const headers = el("textarea", { id: "ac2-extra-headers", rows: "3", class: "ac2-area", "aria-label": "Extra Headers JSON" });
    const extra = el("textarea", { id: "ac2-extra-body", rows: "3", class: "ac2-area", "aria-label": "Extra Body JSON" });
    headers.value = view.critic.extra_headers_json || ""; extra.value = view.critic.extra_body_json || "";
    const tier = el("select", { id: "ac2-tier", "aria-label": "Service Tier" }, ...tierOptions());
    tier.value = view.critic.service_tier || "";
    const cache = el("select", { id: "ac2-claude-cache", "aria-label": "Claude 프롬프트 캐시" }, ...cacheOptions(view.policy));
    cache.value = view.critic.claude_prompt_cache || "";
    const flex = flexExtra("ac2-tier", cd ? cd.flex : view.critic.flex_fallback_standard);
    const local = localExtra("ac2", "평론가", view.critic, view.policy);
    const gemini = geminiExtra("ac2", "평론가", view.critic);
    const notes = connectionNotes();
    const tierField = field("ac2-tier", "Service Tier", tier, flex.node, notes.tiers);
    const cacheField = field("ac2-claude-cache", "Claude 프롬프트 캐시", cache);
    const host = cd ? hostFields("ac2-chost", "평론가", view.host_modes, cd.hostMode, cd.hostPlugins)
      : hostFields("ac2-chost", "평론가", view.host_modes, view.critic.provider === HOST_PROVIDER ? view.critic.model : "", view.critic.provider === HOST_PROVIDER && view.critic.allow_plugins);
    if (cd) { // the critic form's unsaved values, kept while the embedding was drawn again
      model.value = cd.model; keyIn.value = cd.key; keyJson.value = cd.keyJson;
      retries.value = cd.retries; knownChars.value = cd.knownChars; timeout.value = cd.timeout; temperature.value = cd.temperature; maxTokens.value = cd.maxTokens;
      headers.value = cd.headers; extra.value = cd.extra; tier.value = cd.tier; cache.value = cd.cache;
      criticLanes.value = cd.lanes; local.ctx.value = cd.numCtx; local.hint.value = cd.jsonHint; gemini.box.checked = cd.geminiCacheOff;
    }
    const urlHelp = el("div", { class: "ac2-help" });
    const keyHelp = el("div", { class: "ac2-help" });
    const keyLabel = el("label", { class: "ac2-label", for: "ac2-ckey" }, "API 키");
    const keyJsonLabel = el("label", { class: "ac2-label", for: "ac2-ckeyjson" }, "서비스 계정 JSON");
    const keyField = el("div", { class: "ac2-field" }, keyLabel, keyIn, keyJsonLabel, keyJson, keyHelp,
      el("div", { class: "ac2-help" }, "키는 백엔드에 암호화해 저장하고, 화면에는 끝 4자리만 보여요."));
    const modelField = field("ac2-model", "모델", model), urlField = field("ac2-curl", "주소", url, urlHelp, notes.address), reasonField = field("ac2-reason", "추론", reasoning);
    const lanesField = field("ac2-critic-lanes", LANES_LABEL, criticLanes, el("div", { class: "ac2-help" }, "비워 두면 아래 ‘요청 동시 실행’ 설정을 따라요. Neuralwatt 티어나 Ollama 병렬 수에 맞춰 직접 정할 수 있어요 (1~64)."));
    const fields = el("div", { class: "ac2-field", style: "gap:12px" },
      host.node, flex.none,
      el("div", { class: "ac2-grid" },
        modelField, urlField,
        reasonField,
        field("ac2-retries", "실패 시 다시 시도 (회)", retries, el("div", { class: "ac2-help" }, "1분, 5분, 30분 뒤 자동으로 다시 시도해요.")),
        lanesField,
        field("ac2-known-chars", "평론가 요청 최대 크기 (자)", knownChars, el("div", { class: "ac2-help" }, "기억을 만들 때 평론가에게 보내는 요청 전체(지침/이번 턴 원문/기존 기억)의 크기예요. 지침과 이번 턴 원문이 쓰고 남은 만큼만 기존 기억을 읽어서, 응답이 긴 턴일수록 기존 기억을 덜 읽어요. 넘으면 덜 필요한 기억부터 이번 호출에서만 빼고, 저장된 기억은 그대로예요. 줄이면 입력 토큰이 줄지만 너무 작으면 이전 기억과 잇는 힘이 약해져요. 약속/비밀처럼 꼭 남기는 기억은 넘어도 남아요. 한국어는 모델마다 다르지만 대략 1자에 0.6토큰이에요. 0은 상한 없음."))),
      el("details", { class: "ac2-panel" }, el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "고급 설정, 비워 두면 기본값"),
        el("div", { class: "ac2-grid" },
          field("ac2-timeout", "응답 대기 시간(초)", timeout, el("div", { class: "ac2-help" }, "비우면 600초(10분)")), field("ac2-temperature", "Temperature", temperature), field("ac2-max-tokens", "Max Tokens", maxTokens),
          tierField, cacheField, gemini.node, ...local.nodes),
        field("ac2-extra-headers", "Extra Headers (JSON)", headers), field("ac2-extra-body", "Extra Body (JSON)", extra)));
    let chosenReasoning = cd ? cd.reasoning : view.critic.reasoning || "";
    // the saved role's capabilities fit the saved provider and model only;
    // a kept draft reads its own
    const readCapabilities = capabilityReader(reasoning, cd ? undefined : roleCapabilities(snapshot.json, "critic"), provider, model.value, chosenReasoning, url.value);
    const draw = () => {
      const p = info();
      notes.keep(provider);
      const isHost = provider === HOST_PROVIDER;
      fields.hidden = keyField.hidden = !p;
      const tiered = tierSupported(view.policy.tier_support, provider);
      tierField.hidden = !tiered;
      flex.none.hidden = !p || tiered;
      cacheField.hidden = true;
      local.sync(provider);
      gemini.sync(provider);
      host.node.hidden = !isHost;
      modelField.hidden = urlField.hidden = reasonField.hidden = isHost;
      lanesField.hidden = !lanesSupported || !p || isHost; // the host relay has no lanes of its own
      if (!p || isHost) { readCapabilities.skip(); if (isHost) keyField.hidden = true; return; }
      url.placeholder = p.default_url || "https://…/v1";
      urlHelp.textContent = p.needs_url ? "이 제공자는 주소를 꼭 넣어야 해요." : "비워 두면 기본 주소를 써요.";
      const keep = view.critic.provider === provider && view.critic.key_set;
      keyHelp.textContent = keep ? "저장된 키 끝 4자리 " + view.critic.key_last4 + ", 바꿀 때만 새로 넣으세요."
        : vaultHas(vault, provider, url.value.trim(), p.default_url) ? "이 제공자/주소로 저장해 둔 키가 있어요. 비워 두면 저장된 키를 써요."
        : provider === "copilot" ? "Copilot 앱(VS Code 등)으로 GitHub에 로그인해 받은 토큰을 넣어 주세요. GitHub 설정에서 만드는 일반 개인 토큰은 받아 주지 않을 수 있어요."
        : p.needs_key ? "API 키를 넣어 주세요." : "키가 필요 없으면 비워 두세요.";
      keyIn.hidden = keyLabel.hidden = provider === "vertex";
      keyJson.hidden = keyJsonLabel.hidden = provider !== "vertex";
      const asked = provider;
      return readCapabilities(provider, model.value, chosenReasoning, (caps) => { chosenReasoning = reasoning.value; cacheField.hidden = !caps.claude_cache_supported; notes.show(caps, asked); }, url.value);
    };
    reasoning.addEventListener("change", () => { chosenReasoning = reasoning.value; });
    model.addEventListener("input", draw);
    model.addEventListener("change", draw);
    url.addEventListener("change", draw); // the saved-key note follows the address

    // Embedding: AC1's providers; the choices, defaults and suggestions come
    // from the backend's view.
    const ev = view.embedding;
    const eproviders = view.embed_providers || [];
    let eprovider = embedDraft ? embedDraft.provider : ev.provider || "";
    const epick = choose("ac2-eprov", "임베딩 제공자", eproviders, "", eprovider, (id) => {
      eprovider = id;
      ekey.value = ""; ekeyJson.value = ""; // a key typed for another provider never goes to this one
      const p = eproviders.find((x) => x.id === id) || {};
      const back = ev.provider === id;
      emodel.value = back ? ev.model || "" : p.default_model || "";
      eurl.value = back ? ev.url || "" : "";
      if (!embedLanesEdited) embedLanes.value = back && ev.concurrency > 0 ? String(ev.concurrency) : "";
      syncEmbedKeyOrigin();
      edraw();
    });
    // the model: the provider's known models in a drop-down, the last choice
    // "직접 입력" (or no list) opens the text field; the text field holds
    // the value that is saved
    const OWN = "\u0000own";
    const embeddingForm = roleConnectionForm(embedDraft ? { ...ev, ...embedDraft } : ev, { ids: { model: "ac2-emodel", url: "ac2-eurl", key: "ac2-ekey", keyJson: "ac2-ekeyjson" },
      labels: { model: "임베딩 모델 이름", url: "임베딩 주소", key: "임베딩 API 키", keyJson: "임베딩 서비스 계정 JSON" }, provider: () => eprovider, providers: eproviders, json: true, modelPlaceholder: "모델 이름" });
    const { model: emodel, url: eurl, key: ekey, keyJson: ekeyJson, syncKeyOrigin: syncEmbedKeyOrigin } = embeddingForm;
    const embedLanes = lanesInput("ac2-embed-lanes", "임베딩 동시 요청 수", ev.concurrency, "자동 (현재 " + (ev.effective_concurrency || 4) + "개)");
    let embedLanesEdited = !!embedDraft && !!embedDraft.lanesEdited; // as the critic's
    embedLanes.addEventListener("input", () => { embedLanesEdited = true; });
    const emodelPick = el("select", { id: "ac2-emodelpick", "aria-label": "임베딩 모델", on: { change: () => {
      if (emodelPick.value !== OWN) emodel.value = emodelPick.value;
      emodel.hidden = emodelPick.value !== OWN;
    } } });
    const ekeyLabel = el("label", { class: "ac2-label", for: "ac2-ekey" }, "API 키");
    const ekeyJsonLabel = el("label", { class: "ac2-label", for: "ac2-ekeyjson" }, "서비스 계정 JSON");
    const eurlHelp = el("div", { class: "ac2-help" });
    const ekeyHelp = el("div", { class: "ac2-help" });
    const edraw = () => {
      const p = eproviders.find((x) => x.id === eprovider) || {};
      const known = (ev.suggestions || {})[eprovider] || [];
      const own = !known.includes(emodel.value);
      emodelPick.replaceChildren(...known.map((m) => el("option", { value: m }, m)).concat(el("option", { value: OWN }, "직접 입력")));
      emodelPick.value = own ? OWN : emodel.value;
      emodelPick.hidden = !known.length;
      emodel.hidden = known.length > 0 && !own;
      eurl.placeholder = p.default_url || "https://…/v1";
      eurlHelp.textContent = p.needs_url ? "이 제공자는 주소를 꼭 넣어야 해요." : "비워 두면 기본 주소를 써요.";
      const same = ev.provider === eprovider;
      ekeyHelp.textContent = same && ev.has_key && ev.key_source !== "env" ? "저장된 키 끝 4자리 " + ev.key_last4 + ", 바꿀 때만 새로 넣으세요."
        : same && ev.key_source === "env" ? "환경변수(VOYAGE_API_KEY)의 키를 쓰는 중, 여기에 넣으면 이 키를 써요."
        : p.needs_key ? "키가 없으면 임베딩 없이 단어와 연결로만 기억을 골라요." : "키가 필요 없으면 비워 두세요.";
      ekey.hidden = ekeyLabel.hidden = eprovider === "vertex";
      ekeyJson.hidden = ekeyJsonLabel.hidden = eprovider !== "vertex";
    };

    // how the backend sends model requests: one at a time or side by side
    const concurrency = el("select", { id: "ac2-concurrency", "aria-label": "요청 동시 실행" },
      ...policy.concurrency_modes.map((value) => el("option", { value }, ({ auto: "자동 (로컬/사설망/Tailscale 1개씩)", serial: "항상 1개씩 (개인 GPU, DDNS)", parallel: "병렬 (클라우드 API)" })[value] || value)));
    concurrency.value = view.request_concurrency || policy.concurrency_modes[0];
    // what the unsaved-edit question compares with: the saved values, also
    // when this form was drawn with a draft carried over
    let cleanConcurrency = concurrency.value, cleanEmbed = JSON.stringify([ev.provider || "", ev.model || "", ev.url || "", "", "", lanesOf(embedLanes)]);
    if (embedDraft) {
      emodel.value = embedDraft.model; eurl.value = embedDraft.url;
      ekey.value = embedDraft.key; ekeyJson.value = embedDraft.keyJson;
      concurrency.value = embedDraft.concurrency; embedLanes.value = embedDraft.lanes;
    }

    if (kept.concurrency) concurrency.value = kept.concurrency;
    const criticDraftObj = () => ({ provider, model: model.value, url: url.value, key: keyIn.value, keyJson: keyJson.value, reasoning: reasoning.value, retries: retries.value,
      knownChars: knownChars.value, timeout: timeout.value, temperature: temperature.value, maxTokens: maxTokens.value, headers: headers.value, extra: extra.value,
      tier: tier.value, cache: cache.value, flex: flex.get(), hostMode: host.mode(), hostPlugins: host.plugins(), lanes: criticLanes.value, numCtx: local.ctx.value, jsonHint: local.hint.value, geminiCacheOff: gemini.box.checked });
    // lanesOf beside the raw values: a number field shows unreadable text as ""
    const criticDraft = () => JSON.stringify([...Object.values(criticDraftObj()), lanesOf(criticLanes)]);
    const embedDraftSig = () => JSON.stringify([eprovider, emodel.value, eurl.value, ekey.value, ekeyJson.value, lanesOf(embedLanes)]);
    const draft = () => JSON.stringify([criticDraft(), embedDraftSig(), concurrency.value]);
    const hasCriticLanes = () => lanesSupported && !!provider && provider !== HOST_PROVIDER;
    // the form exactly as the save under way sends it (null: none)
    let saves = 0, submittingDraft = null;
    const formDirty = () => (submittingDraft !== null ? draft() !== submittingDraft
      : criticDraft() !== cleanCritic || embedDraftSig() !== cleanEmbed || concurrency.value !== cleanConcurrency);
    // every box with a save of its own, as drawn now: [publisher, prompt, presets]
    const ownBoxes = () => [...(tail || [keptNarrative, cprompt]), presetSlot.children[0]];
    const keepers = () => ownBoxes().map((b) => (boxUnsaved(b) ? b : null));
    const save = async () => {
      // a preset apply, save or delete under way finishes first, so this
      // save never races it and writes over the role it just set
      if (writing) return status.show(BUSY_TEXT, false);
      status.clear();
      const wrong = () => (!/^\d+$/.test(retries.value.trim()) ? ERR_TEXT.bad_retries : !/^\d+$/.test(knownChars.value.trim()) ? ERR_TEXT.bad_known_chars
        : (hasCriticLanes() && Number.isNaN(lanesOf(criticLanes))) || (lanesSupported && Number.isNaN(lanesOf(embedLanes))) ? ERR_TEXT.bad_concurrency_lanes : "");
      if (wrong()) return status.show(wrong(), false);
      submittingDraft = draft();
      try { await sendForm(++saves, wrong); } finally { submittingDraft = null; }
    };
    const sendForm = async (mine, wrong) => {
      // the write is held from the capability wait on, so a preset apply
      // cannot start and finish meanwhile and then be written over by this save
      let sent = null, sentParts = null;
      const r = await oneWrite(async () => {
        const capabilities = await readCapabilities.pending;
        if (!capabilities.ok) return { ok: true, _capErr: capabilities };
        // read after the wait: what is sent is what the form holds now
        if (wrong()) return { ok: true, _wrong: wrong() };
        const critic = { ...criticForm.get(), reasoning: reasoning.value || "", retries: Number(retries.value.trim()), known_chars: Number(knownChars.value.trim()) };
        critic.timeout_ms = timeout.value.trim() === "" ? null : Math.round(Number(timeout.value) * 1000);
        critic.temperature = temperature.value.trim() === "" ? null : Number(temperature.value);
        critic.max_tokens = maxTokens.value.trim() === "" ? null : Number(maxTokens.value);
        critic.extra_headers_json = headers.value; critic.extra_body_json = extra.value;
        critic.service_tier = tierSupported(view.policy.tier_support, provider) ? tier.value : "";
        critic.claude_prompt_cache = cache.value;
        Object.assign(critic, gemini.get(), local.get(provider));
        critic.flex_fallback_standard = flex.get();
        critic.allow_plugins = provider === HOST_PROVIDER && host.plugins();
        if (provider === HOST_PROVIDER) delete critic.key;
        if (!provider) { critic.model = ""; critic.url = ""; critic.reasoning = ""; }
        // the host relay: its mode goes as the model, no address or key
        if (provider === HOST_PROVIDER) { critic.model = host.mode(); critic.url = ""; critic.reasoning = ""; }
        if (hasCriticLanes()) critic.concurrency = lanesOf(criticLanes); // left out, the saved one stays
        const embedding = { ...embeddingForm.get(), ...(lanesSupported ? { concurrency: lanesOf(embedLanes) } : {}) };
        sent = submittingDraft = draft(); sentParts = [criticDraft(), embedDraftSig(), concurrency.value];
        return bridge("/v2/settings/models",{ method: "POST", body: JSON.stringify({ critic, embedding, request_concurrency: concurrency.value }) });
      }, null, status.node);
      if (r && (r._capErr || r._wrong)) { if (current() && mine === saves) status.show(r._wrong || errText(r._capErr), false); return; }
      if (!r.ok) { if (current() && mine === saves) status.show(u5Error(r), false); return; }
      refreshChip(); // a new critic or embedding may start work
      relayRefresh().catch(recordPluginError); // the host relay follows the roles that use it
      if (!current() || mine !== saves) return;
      clearLeave();
      if (draft() !== sent) {
        [cleanCritic, cleanEmbed, cleanConcurrency] = sentParts;
        status.show("저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요.", true);
        const narrative = tail ? tail[0] : await pendingNarrative;
        if (narrative && narrative.stale) narrative.stale(); // the critic it may borrow was just saved
        return;
      }
      keyIn.value = ""; keyJson.value = ""; ekey.value = ""; ekeyJson.value = "";
      const boxes = keepers();
      body.replaceChildren();
      await modelsTab(body, boxes, "평론가/임베딩 설정을 저장했어요. 다음 기억 생성과 다음 요청부터 적용돼요.", undefined, { selectedPresetId }); // a box with unsaved edits below is kept; the others are read again
    };
    const problem = view.critic.problem ? el("div", { class: "ac2-msg ac2-err" }, "지금 설정으로는 기억을 만들 수 없어요: " + (ERR_TEXT[view.critic.problem] || view.critic.problem)) : null;
    const sourceNote = view.critic.source === "flags" ? el("div", { class: "ac2-help" }, "지금은 백엔드 실행 옵션의 설정을 쓰는 중이에요. 여기서 저장하면 이 설정을 써요.") : null;
    // the critic's prompt sits in the critic's box, as the publisher's does
    // in the publisher's
    const cprompt = keptPrompt || await promptBox("critic", snapshot);
    if (!current()) return;
    const presetSlot = el("div");
    // the critic form as first drawn; a kept draft is always carried again
    let initialCriticDraft = null, cleanCritic = null; // cleanCritic stays null for a kept draft: unsaved
    const criticChanged = () => !!cd || criticDraft() !== initialCriticDraft;
    // selectId: the preset to show after the reload (none: the one shown)
    const reload = async (message, target, sent, selectId) => {
      if (!current()) return;
      if (selectId !== undefined) selectedPresetId = selectId;
      clearLeave();
      if (target === "critic") {
        // the preset is saved but not on the form: no value shown is the saved one
        if (criticDraft() !== sent) {
          cleanCritic = null;
          status.show(message + " 새로 바꾼 값은 아직 저장하지 않았어요.", true);
          const narrative = tail ? tail[0] : await pendingNarrative;
          if (narrative && narrative.stale) narrative.stale(); // the critic it may borrow was just replaced
          return;
        }
        const draft = { provider: eprovider, model: emodel.value, url: eurl.value, key: ekey.value, keyJson: ekeyJson.value, concurrency: concurrency.value, lanes: embedLanes.value, lanesEdited: embedLanesEdited };
        const boxes = keepers();
        const unsaved = embedDraftSig() !== cleanEmbed || concurrency.value !== cleanConcurrency;
        body.replaceChildren();
        await modelsTab(body, boxes, message, draft, { selectedPresetId, unsaved });
        return;
      }
      if (target === "embedding" && embedDraftSig() === sent) {
        // the embedding form shows the applied preset; unsaved critic,
        // publisher and prompt edits and the concurrency stay
        const boxes = keepers();
        const carryOn = { selectedPresetId, criticDraft: criticChanged() ? criticDraftObj() : null, criticLanesEdited, concurrency: concurrency.value, embeddingOnly: true,
          unsaved: criticDraft() !== cleanCritic || concurrency.value !== cleanConcurrency };
        body.replaceChildren();
        await modelsTab(body, boxes, message, undefined, carryOn);
        return;
      }
      if (target === "embedding") cleanEmbed = null; // as the critic's above
      const latest = await settingsView();
      const fresh = settingsPart(latest, "presets");
      const freshVault = fresh.ok && fresh.json && Array.isArray(fresh.json.vault) ? fresh.json.vault : vault;
      const freshDecPart = settingsPart(latest, "decision");
      const freshDec = freshDecPart.ok && freshDecPart.json ? freshDecPart.json : decView;
      const freshModels = settingsPart(latest, "models");
      const activeView = freshModels.ok && freshModels.json ? { ...freshModels.json, policy: latest.json.policy,
        critic: roleSettings(latest.json, "critic", freshModels.json.critic), embedding: roleSettings(latest.json, "embedding", freshModels.json.embedding) } : view;
      if (!current()) return;
      // an editor with unsaved edits stays open; only the saved presets are drawn again
      const shownPresets = presetSlot.children[0];
      if (boxUnsaved(shownPresets)) shownPresets.update(fresh, freshVault, selectedPresetId, activeView, freshDec);
      else presetSlot.replaceChildren(presetsBox(fresh, activeView, freshVault, reload, freshDec, selectedPresetId));
      if (target === "embedding") return status.show(message + " 새로 바꾼 값은 아직 저장하지 않았어요.", true);
      // the publisher's box is drawn only where this screen holds it (설정 > AI 모델 does not: 답 도와주기 reads it when opened)
      const narrative = target === "narrative" ? (tail ? tail[0] : await pendingNarrative) : null;
      if (narrative) await narrative.reloadConnection(sent, latest);
      status.show(message, true);
    };
    reload.connectionDraft = (target) => target === "critic" ? criticDraft() : target === "embedding" ? embedDraftSig() : target === "narrative" && tail && tail[0] ? tail[0].connectionDraft?.() : undefined;
    reload.select = (id) => { selectedPresetId = id; };
    if (keptPresets) { keptPresets.follow(reload); keptPresets.update(catalog, vault, selectedPresetId, view, decView); }
    presetSlot.append(keptPresets || presetsBox(catalog, view, vault, reload, decView, selectedPresetId));
    const embedLanesField = field("ac2-embed-lanes", LANES_LABEL, embedLanes, el("div", { class: "ac2-help" }, "채팅이 많을 때 한꺼번에 보내는 임베딩 요청 상한이에요. 실시간 기억 검색은 항상 백그라운드 인덱싱보다 먼저 처리돼요."));
    embedLanesField.hidden = !lanesSupported;
    const criticTest = modelTest("critic", () => criticDraft() !== cleanCritic, current, criticDraft);
    const embedTest = modelTest("embedding", () => embedDraftSig() !== cleanEmbed, current, embedDraftSig);
    body.append(
      presetSlot,
      criticTest.follow(el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "기억을 만드는 모델: 평론가, 대화를 읽고 기억을 만듭니다"),
        field("ac2-cprov", "제공자", pick), sourceNote, problem, fields, keyField,
        criticTest, cprompt)),
      embedTest.follow(el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "임베딩 모델, 뜻이 비슷한 기억 찾기"),
        el("div", { class: "ac2-grid" }, field("ac2-eprov", "제공자", epick), field("ac2-emodelpick", "모델", emodelPick, emodel)),
        field("ac2-eurl", "주소", eurl, eurlHelp),
        el("div", { class: "ac2-field" }, ekeyLabel, ekey, ekeyJsonLabel, ekeyJson, ekeyHelp),
        embedLanesField,
        el("div", { class: "ac2-help" }, "임베딩을 바꾸면 그 모델의 벡터를 새로 만들어요. 그동안 기억은 단어와 연결로 골라요."),
        embedTest)),
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "요청 동시 실행"), field("ac2-concurrency", "모델 요청을 보내는 방식", concurrency,
        el("div", { class: "ac2-help" }, "로컬 GPU에서 여러 요청이 한꺼번에 들어와 느려지거나 끊길 때 1개씩 차례대로 보냅니다. 외부 개인 주소(DDNS 등)로 집 PC에 연결할 때는 「항상 1개씩」을 고르세요."),
        lanesSupported ? null : el("div", { class: "ac2-help" }, lanesUnsupportedText()))),
      status.node,
      el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: save } }, "평론가/임베딩 저장")));
    draw();
    edraw();
    initialCriticDraft = criticDraft();
    if (!cd) cleanCritic = initialCriticDraft;
    // unsaved edits here: the three forms of this save, the boxes with their
    // own saves (publisher, prompts), and an open preset editor
    setDirtyCheck(body, () => formDirty() || ownBoxes().some(boxDirty));
    if (done) status.show(done, true);
    if (!kept.embeddingOnly && keptNarrative && keptNarrative.stale) keptNarrative.stale(); // the critic it may borrow was just saved
    // body.noNarrative (설정 > AI 모델): the publisher is not drawn here
    const pendingNarrative = body.noNarrative ? null : keptNarrative || narrativeBox(snapshot);
    tail = [await pendingNarrative, cprompt];
    if (current() && tail[0]) body.append(tail[0]);
  }

  // 1.10 saved keys' places: whether the vault holds a key for this
  // provider at this address's origin (the default address when empty)
  function originOfUrl(u) {
    try { return new URL(String(u || "")).origin.toLowerCase(); } catch (_) { return ""; }
  }
  function presetMatchesConn(p, conn, isHost = p.provider === HOST_PROVIDER) {
    if (!conn || p.provider !== conn.provider || p.model !== conn.model) return false;
    const origin = originOfUrl(conn.url || conn.origin);
    const saved = originOfUrl(p.origin || p.url);
    return isHost || !origin || !saved || origin === saved;
  }
  function bindDraftKeys(url, defaultUrl, ...keys) {
    const effectiveOrigin = () => {
      const address = url.value.trim() || defaultUrl() || "";
      const origin = originOfUrl(address);
      return origin && origin !== "null" ? origin : address;
    };
    let origin = effectiveOrigin();
    const sync = () => {
      const next = effectiveOrigin();
      if (next !== origin) {
        origin = next;
        for (const key of keys) key.value = "";
      }
    };
    url.addEventListener("input", sync);
    url.addEventListener("change", sync);
    return sync;
  }
  function vaultHas(vault, providerId, url, defaultUrl) {
    const o = originOfUrl(url || defaultUrl || "");
    return !!o && (vault || []).some((v) => v && v.provider === providerId && v.has_key && String(v.origin || "").toLowerCase() === o);
  }
  function relayStatusText() {
    if (!relayAvailable()) return "RisuAI 모델 릴레이: 이 RisuAI 버전에는 runLLMModel이 없어 쓸 수 없어요.";
    if (!relay.roles.length) return "RisuAI 모델 릴레이: 쓰는 역할이 없어 대기하지 않아요.";
    const names = { critic: "평론가", narrative: "출판사", preprocess: "전처리", decision: "판정" };
    return "RisuAI 모델 릴레이: " + (relay.running ? "대기 중" : "멈춤") + ", " + relay.roles.map((r) => names[r] || r).join(", ")
      + (relay.jobs ? ", 처리 " + relay.jobs + "건" : "") + (relay.late ? ", 시간이 지나 쓰지 못한 답 " + relay.late + "건" : "") + (relay.error ? ", 마지막 오류 " + relay.error : "");
  }
  // 1.10 named presets (Models tab): one picker for the saved presets, the
  // chosen one's card, create/edit/delete, and apply to a role in one click.
  // A preset is a language, decision or embedding model (its kind); a saved
  // key is told only as "키 저장됨".
  const PRESET_TARGET_LABELS = { critic: "평론가", narrative: "출판사", preprocess: "전처리", decision: "판정", embedding: "임베딩" };
  const PRESET_KINDS = ["chat", "decision", "embedding"];
  const PRESET_KIND_LABELS = { chat: "언어 모델", decision: "판정 모델", embedding: "임베딩 모델" };
  const PRESET_KIND_HELP = { chat: "평론가, 출판사, 전처리 역할에 적용할 수 있어요.", decision: "판정 모델 역할에만 적용할 수 있어요.",
    embedding: "임베딩 역할에만 적용할 수 있어요. 적용하면 새 모델 기준으로 벡터를 다시 만들어요." };
  // decView: the decision settings (its providers and host relay); selectedId:
  // the preset shown, the first when it is gone
  function presetsBox(catalog, view, vault, reload, decView, selectedId) {
    const box = el("div", { class: "ac2-box", id: "ac2-presets" }, el("div", { class: "ac2-label" }, "모델 프리셋, 이름 붙인 연결을 저장하고 역할에 한 번에 적용"));
    const note = msgBox();
    if (!catalog.ok) { box.append(note.node); note.show(errText(catalog), false); return box; }
    const dv = decView || {};
    let activeView = view, activeDecision = decView;
    const chatProviders = (view.providers || []).concat(view.host_provider ? [{ ...view.host_provider, label: HOST_LABEL }] : []);
    const decProviders = (dv.providers || []).concat(dv.host_provider ? [{ ...dv.host_provider, label: HOST_LABEL }] : []);
    const embedProviders = view.embed_providers || [];
    const kindProviders = (kind) => (kind === "decision" ? decProviders : kind === "embedding" ? embedProviders : chatProviders);
    const presetKindOf = (p) => (PRESET_KINDS.includes(p.kind) ? p.kind
      : chatProviders.some((x) => x.id === p.provider) ? "chat"
      : decProviders.some((x) => x.id === p.provider) ? "decision"
      : embedProviders.some((x) => x.id === p.provider) ? "embedding" : "chat");
    const provLabel = (kind, id) => (kindProviders(kind).find((p) => p.id === id) || {}).label || id;
    // Go's supported_targets is the answer when given, an empty list too (no
    // role takes it); the provider map is only for a preset that lacks it
    const targetsOf = (p) => (Array.isArray(p.supported_targets) ? p.supported_targets : ((view.policy.preset_targets || {})[p.provider] || []));
    // the kinds Go offers (policy.preset_kinds); all of them when it tells none
    const goKinds = Array.isArray(view.policy && view.policy.preset_kinds) ? view.policy.preset_kinds.filter((k) => PRESET_KINDS.includes(k)) : [];
    const offeredKinds = goKinds.length ? goKinds : PRESET_KINDS;
    // a save under way in the open editor (its capability check included)
    let mine = false;
    // unsaved edits in the open editor (none without one), and of those the
    // ones leaving would lose: the values a save has already sent are not
    let editorDirty = null, editorSending = null;
    box.unsaved = () => editor.children.length > 0 && !!editorDirty && editorDirty();
    box.dirty = () => box.unsaved() && !(editorSending && editorSending());
    // the preset the open editor is about ("" for a new one)
    let editingId = "";
    const modelLabelOf = (p, kind) => (p.provider === HOST_PROVIDER && kind !== "embedding" ? HOST_MODE_TEXT[p.model] || p.model : p.model);
    const list = el("div", { class: "ac2-list" });
    const editor = el("div");
    let presets = (catalog.json && catalog.json.presets) || [];
    const apply =(p, target, name, slot) => askHere(slot, "‘" + p.name + "’ 프리셋을 " + name + " 연결에 적용할까요? 지금 " + name + " 설정의 제공자/모델/주소/키가 이 프리셋 값으로 바뀌어요."
      + (target === "preprocess" || target === "narrative" ? " ‘평론가 연결 대신 따로 설정’이 켜져요." : "")
      + (target === "embedding" ? " 임베딩이 바뀌면 새 모델 기준으로 벡터를 다시 만들어요." : "")
      + (backendHasLanes(activeView) && ((target === "critic" && p.provider !== HOST_PROVIDER) || target === "embedding") ? " 동시 요청 수도 " + (p.concurrency > 0 ? p.concurrency + "개로" : "자동으로") + " 바뀌어요." : ""), "적용", async () => {
      const sent = reload.connectionDraft(target);
      const r = await bridge("/v2/models/presets/apply", { method: "POST", body: JSON.stringify({ id: p.id, target }) });
      if (!r.ok) return r;
      if (target === "critic" || target === "embedding") refreshChip();
      relayRefresh().catch(recordPluginError);
      await reload("‘" + p.name + "’ 프리셋을 " + name + " 연결에 적용했어요. 다음 요청부터 적용돼요.", target, sent, p.id);
      return { ok: true };
    }, true);
    const remove = (p, slot) => askHere(slot, "‘" + p.name + "’ 프리셋을 지울까요?", "삭제", async () => {
      const r = await bridge("/v2/models/presets/delete", { method: "POST", body: JSON.stringify({ id: p.id }) });
      if (!r.ok) return r;
      if (editingId === p.id) editor.replaceChildren(); // its editor goes with it, never saved back
      await reload("‘" + p.name + "’ 프리셋을 지웠어요.", undefined, undefined, null); // the deleted id is not kept as chosen
      return { ok: true };
    });
    const providerOptions = (items) => items.map((o) => el("option", { value: o.id }, o.label + (o.recommended ? " (권장)" : "") + (o.detail ? ", " + o.detail : "")));
    const edit = (p) => {
      if (busyHere(editor) || mine) return;
      const cur = p || { id: "", name: "", provider: "", model: "", url: "", has_key: false, reasoning: "", options: {} };
      const o = cur.options || {};
      const id = "ac2-pre";
      let curKind = p ? presetKindOf(p) : offeredKinds[0];
      let kind = curKind;
      // a saved decision provider the backend no longer offers (the local
      // Ollama) stays choosable for the preset that has it
      const listFor = (k) => {
        const items = kindProviders(k);
        if (p && k === "decision" && k === curKind && cur.provider && !items.some((x) => x.id === cur.provider)) {
          // its address stands in for the default the backend no longer tells,
          // so the saved key it holds can still be told and cleared
          return items.concat([{ id: cur.provider, label: cur.provider, key_optional: cur.provider === "ollama",
            default_url: cur.provider === "ollama" ? "http://127.0.0.1:11434" : (cur.url || cur.origin || "") }]);
        }
        return items;
      };
      const pinfo = () => listFor(kind).find((x) => x.id === prov.value) || null;
      let isHostNow = cur.provider === HOST_PROVIDER && curKind !== "embedding";
      const enote = msgBox();
      const kindHelp = setHelp(PRESET_KIND_HELP[kind]);
      // the offered kinds; a preset of a kind no longer offered keeps its own
      const kinds = offeredKinds.includes(curKind) ? offeredKinds : PRESET_KINDS.filter((k) => offeredKinds.includes(k) || k === curKind);
      const kindBtns = kinds.map((k) => el("button", { type: "button", "data-kind": k, "aria-pressed": String(k === kind), on: { click: () => setKind(k) } }, PRESET_KIND_LABELS[k]));
      const kindSeg = el("div", { class: "ac2-seg", id: id + "-kind", role: "group", "aria-label": "프리셋 모델 종류" }, ...kindBtns);
      const name = el("input", { id: id + "-name", value: cur.name || "", autocomplete: "off", "aria-label": "프리셋 이름" });
      const prov = setSelect(id + "-prov", "프리셋 제공자", [{ id: "", label: "선택" }].concat(listFor(kind)), cur.provider);
      const model = el("input", { id: id + "-model", value: isHostNow ? "" : cur.model || "", autocomplete: "off", "aria-label": "프리셋 모델" });
      const url = el("input", { id: id + "-url", value: isHostNow ? "" : cur.url || "", autocomplete: "off", "aria-label": "프리셋 주소", placeholder: "비워 두면 기본 주소" });
      const key = el("input", { id: id + "-key", type: "password", autocomplete: "off", "aria-label": "프리셋 API 키" });
      const keyJson = el("textarea", { id: id + "-keyjson", rows: "4", class: "ac2-area", "aria-label": "프리셋 서비스 계정 JSON" });
      const syncKeyOrigin = bindDraftKeys(url, () => pinfo()?.default_url, key, keyJson);
      const clear = el("input", { type: "checkbox", id: id + "-clear", class: "ac2-check" });
      const keyHelp = setHelp("");
      const keyRow = el("div", { class: "ac2-top", style: "align-items:center" }, clear, el("label", { class: "ac2-label", for: id + "-clear" }, "저장된 키 지우기"));
      const reasoning = el("select", { id: id + "-reason", "aria-label": "프리셋 추론" });
      const tier = el("select", { id: id + "-tier", "aria-label": "프리셋 Service Tier" }, ...tierOptions());
      tier.value = curKind === "chat" ? o.service_tier || "" : "";
      const lanes = lanesInput(id + "-lanes", "프리셋 동시 요청 수", cur.concurrency, "자동");
      // a decision model and the host relay have no lanes of their own
      const takesLanes = () => !!prov.value && (kind === "embedding" || (kind === "chat" && prov.value !== HOST_PROVIDER));
      const lanesSupported = backendHasLanes(activeView); // as the editor opened
      const hasLanes = () => lanesSupported && takesLanes();
      const flex = flexExtra(id + "-tier", curKind === "chat" ? o.flex_fallback_standard : undefined);
      const host = hostFields(id + "-host", "프리셋", view.host_modes || dv.host_modes, isHostNow ? cur.model : "", isHostNow && o.allow_plugins);
      // the embedding model: the provider's known models in a drop-down, the
      // last choice "직접 입력" (or no list) opens the text field, which holds
      // the value saved
      const OWN = "\u0000own";
      const emodelPick = el("select", { id: id + "-emodelpick", "aria-label": "프리셋 임베딩 모델 선택", on: { change: () => {
        if (emodelPick.value !== OWN) model.value = emodelPick.value;
        model.hidden = emodelPick.value !== OWN;
      } } });
      const syncPick = () => {
        const known = kind === "embedding" ? ((view.embedding && view.embedding.suggestions) || {})[prov.value] || [] : [];
        const own = !known.includes(model.value);
        emodelPick.replaceChildren(...known.map((m) => el("option", { value: m }, m)).concat(el("option", { value: OWN }, "직접 입력")));
        emodelPick.value = own ? OWN : model.value;
        emodelPick.hidden = !known.length;
        model.hidden = known.length > 0 && !own;
      };
      const notes = connectionNotes();
      const modelF = setField(id + "-model", "모델", emodelPick, model), urlF = setField(id + "-url", "주소", url, notes.address), reasonF = setField(id + "-reason", "추론", reasoning);
      const keyF = setField(id + "-key", "API 키", key, keyJson, keyHelp, keyRow, setHelp("키는 백엔드에 암호화해 저장하고 화면에는 보이지 않아요."));
      const tierF = setField(id + "-tier", "Service Tier", tier, flex.node, notes.tiers);
      const lanesF = setField(id + "-lanes", LANES_LABEL, lanes, setHelp("평론가나 임베딩에 적용하면 이 수로 바뀌어요 (1~64)."));
      const lanesNote = setHelp(lanesUnsupportedText());
      let chosen = curKind === "chat" ? cur.reasoning || "" : "";
      const readCapabilities = capabilityReader(reasoning);
      const pdraw = () => {
        const pi = pinfo();
        const isChat = kind === "chat";
        const isHost = prov.value === HOST_PROVIDER && (kind === "chat" || kind === "decision");
        host.node.hidden = !isHost;
        modelF.hidden = urlF.hidden = keyF.hidden = isHost || !pi;
        reasonF.hidden = !isChat || isHost || !pi;
        const tiered = isChat && tierSupported(view.policy.tier_support, prov.value);
        tierF.hidden = !tiered;
        lanesF.hidden = !hasLanes();
        lanesNote.hidden = lanesSupported || !takesLanes();
        flex.none.hidden = !isChat || !pi || tiered;
        const saved = !!(p && p.has_key && curKind === kind && p.provider === prov.value && originOfUrl(url.value.trim() || pi?.default_url) === p.origin);
        keyRow.hidden = !saved;
        key.hidden = prov.value === "vertex";
        keyJson.hidden = prov.value !== "vertex";
        if (pi && !isHost) {
          url.placeholder = pi.default_url || "https://…/v1";
          keyHelp.textContent = saved ? "키 저장됨, 바꿀 때만 새로 넣으세요."
            : isChat && vaultHas(vault, prov.value, url.value.trim(), pi.default_url) ? "이 제공자/주소로 저장해 둔 키가 있어요. 다만 프리셋은 여기에 넣은 키만 써요."
            : kind === "decision" ? (pi.key_optional ? "이 PC의 Ollama가 ollama.com에 로그인되어 있으면 키 없이 써요." : "API 키를 넣어 주세요.")
            : pi.needs_key ? "API 키를 넣어 주세요." : "키가 필요 없으면 비워 두세요.";
        }
        if (!pi || isHost || !isChat) { readCapabilities.skip(); notes.show(null, ""); return undefined; }
        const asked = prov.value;
        notes.keep(asked);
        return readCapabilities(asked, model.value, chosen, (caps) => { chosen = reasoning.value; notes.show(caps, asked); }, url.value);
      };
      // a key typed for one kind or provider never goes to another
      const dropKeys = () => { key.value = ""; keyJson.value = ""; clear.checked = false; };
      const setKind = (k) => {
        if (mine || k === kind) return undefined; // the kind stays while its save runs
        kind = k;
        for (const b of kindBtns) b.setAttribute("aria-pressed", String(b.getAttribute("data-kind") === k));
        kindHelp.textContent = PRESET_KIND_HELP[k];
        dropKeys();
        const items = listFor(k);
        prov.replaceChildren(...providerOptions([{ id: "", label: "선택" }].concat(items)));
        if (k === curKind && cur.provider && items.some((x) => x.id === cur.provider)) {
          // back to the preset's own kind: its saved values return, typed keys stay cleared
          prov.value = cur.provider;
          model.value = isHostNow ? "" : cur.model || "";
          url.value = isHostNow ? "" : cur.url || "";
          chosen = curKind === "chat" ? cur.reasoning || "" : "";
          tier.value = curKind === "chat" ? o.service_tier || "" : "";
          lanes.value = cur.concurrency > 0 ? String(cur.concurrency) : "";
        } else {
          prov.value = ""; model.value = ""; url.value = ""; chosen = ""; tier.value = ""; lanes.value = "";
        }
        syncKeyOrigin();
        syncPick();
        return pdraw();
      };
      // the provider a save under way sends; the picker returns to it
      let lockedProv = null;
      prov.addEventListener("change", () => {
        if (mine) { if (lockedProv != null) prov.value = lockedProv; return undefined; }
        dropKeys();
        const back = kind === curKind && prov.value === cur.provider;
        if ((kind === "decision" && prov.value !== HOST_PROVIDER) || kind === "embedding") {
          const pi = pinfo();
          model.value = back ? (isHostNow ? "" : cur.model || "") : (pi && pi.default_model) || "";
        } else if (kind === "chat" && back) {
          model.value = isHostNow ? "" : cur.model || "";
        }
        // an address typed or saved for one provider never routes another's
        // requests (or its key) there
        url.value = back ? (isHostNow ? "" : cur.url || "") : "";
        syncKeyOrigin();
        chosen = back && kind === "chat" ? cur.reasoning || "" : "";
        lanes.value = back && cur.concurrency > 0 ? String(cur.concurrency) : ""; // the number fits the service it was set for
        syncPick();
        return pdraw();
      });
      reasoning.addEventListener("change", () => { chosen = reasoning.value; });
      model.addEventListener("input", pdraw);
      url.addEventListener("change", pdraw);
      const save = async () => {
        if (mine) return enote.show("앞의 저장이 끝난 뒤 다시 눌러 주세요.", false);
        if (writing) return enote.show(BUSY_TEXT, false);
        enote.clear();
        if (!name.value.trim()) return enote.show(ERR_TEXT.invalid_preset, false);
        if (!prov.value) return enote.show("제공자를 골라 주세요.", false);
        const badLanes = () => hasLanes() && Number.isNaN(lanesOf(lanes));
        if (badLanes()) return enote.show(ERR_TEXT.bad_concurrency_lanes, false);
        syncKeyOrigin();
        // held from the capability check through the catalog reload: the
        // kind, the provider, closing, the picker, another editor, a second
        // click, and every other write (apply, delete) wait until this save ends
        mine = true; lockedProv = prov.value;
        let res;
        try {
          res = await oneWrite(async () => {
            const capabilities = await pdraw();
            if (!editor.isConnected || editor.children[0] !== panel) return { ok: true, _aborted: true }; // closed meanwhile
            if (capabilities && !capabilities.ok) return { ok: true, _capErr: capabilities };
            if (badLanes()) return { ok: true, _wrong: ERR_TEXT.bad_concurrency_lanes }; // typed during the wait
            const req = request(), sentKey = key.value, sentJson = keyJson.value;
            const sentPlain = plain(), sentReason = reasoning.value;
            editorSending = () => plain() === sentPlain && reasoning.value === sentReason;
            const r = await bridge("/v2/models/presets", { method: "POST", body: JSON.stringify(req) });
            if (!r.ok) return r;
            // from here on the saved values are what an edit is told from:
            // the form holds more only when it was typed in after these were sent
            if (key.value === sentKey) key.value = "";
            if (keyJson.value === sentJson) keyJson.value = "";
            if (req.clear_key) clear.checked = false;
            const { key: _k, clear_key: _c, id: _i, ...stored } = req;
            const typedMore = plain() !== JSON.stringify({ ...(cur.id ? { id: cur.id } : {}), ...stored, reasoning: "" }) || reasoning.value !== sentReason;
            Object.assign(cur, { ...stored, ...(r.json && r.json.id ? r.json : {}) });
            openedPlain = JSON.stringify({ ...(cur.id ? { id: cur.id } : {}), ...stored, reasoning: "" });
            openedReason = sentReason;
            if (typedMore) { // the editor stays open and goes on from the saved preset
              p = cur; editingId = cur.id;
              curKind = kind; isHostNow = cur.provider === HOST_PROVIDER && curKind !== "embedding";
              Promise.resolve(pdraw()).catch(recordPluginError);
            }
            await reload("‘" + req.name + "’ 프리셋을 저장했어요.", undefined, undefined, (r.json && r.json.id) || undefined);
            return { ok: true };
          }, null, enote.node);
        } finally { mine = false; lockedProv = null; editorSending = null; }
        if (res && res._aborted) return undefined;
        if (res && res._capErr) return enote.show(errText(res._capErr), false);
        if (res && res._wrong) return enote.show(res._wrong, false);
        if (!res || !res.ok) return enote.show(errText(res), false);
        return undefined;
      };
      const request = () => {
        const isHost = prov.value === HOST_PROVIDER && kind !== "embedding";
        const req = { ...(cur.id ? { id: cur.id } : {}), kind, name: name.value.trim(), provider: prov.value };
        if (kind === "chat") {
          Object.assign(req, { model: isHost ? host.mode() : model.value.trim(), url: isHost ? "" : url.value.trim(), reasoning: isHost ? "" : reasoning.value || "",
            options: { ...(curKind === "chat" ? o : {}), service_tier: tierSupported(view.policy.tier_support, prov.value) ? tier.value : "", flex_fallback_standard: flex.get(), allow_plugins: isHost && host.plugins() } });
        } else if (kind === "decision") {
          Object.assign(req, { model: isHost ? host.mode() : model.value.trim(), url: isHost ? "" : url.value.trim(), reasoning: "", options: isHost ? { allow_plugins: host.plugins() } : {} });
        } else {
          Object.assign(req, { model: model.value.trim(), url: url.value.trim(), reasoning: "", options: {} });
        }
        if (hasLanes()) req.concurrency = lanesOf(lanes);
        const k = (prov.value === "vertex" ? keyJson.value : key.value).trim();
        if (!isHost && k) req.key = k;
        else if (!isHost && clear.checked && !keyRow.hidden) req.clear_key = true;
        return req;
      };
      const panel = el("div", { class: "ac2-panel ac2-editing" },
        el("div", { class: "ac2-label" }, p ? "프리셋 수정" : "새 프리셋"),
        el("div", { class: "ac2-field" }, el("div", { class: "ac2-label" }, "모델 종류"), kindSeg, kindHelp),
        el("div", { class: "ac2-grid" }, setField(id + "-name", "이름", name), setField(id + "-prov", "제공자", prov)),
        host.node, flex.none,
        el("div", { class: "ac2-grid" }, modelF, urlF, reasonF, keyF, tierF, lanesF),
        lanesNote,
        enote.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "프리셋 저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? enote.show("저장이 끝난 뒤 닫을 수 있어요.", false) : editor.replaceChildren()) } }, "취소")));
      editor.replaceChildren(panel);
      editingId = cur.id;
      syncPick();
      const ready = pdraw();
      // the first capability read fills the reasoning choice (its select is
      // off until then), so the value it settles on is not an edit
      const plain = () => JSON.stringify({ ...request(), reasoning: "" });
      let openedPlain = plain();
      let openedReason = null;
      Promise.resolve(ready).then(() => { openedReason = reasoning.value; }).catch(recordPluginError);
      editorDirty = () => plain() !== openedPlain || (openedReason !== null && reasoning.value !== openedReason);
    };
    // the chosen preset's card: what it connects to, and the roles it applies to
    const card = (p) => {
      const slot = el("div");
      const kind = presetKindOf(p);
      const isHost = p.provider === HOST_PROVIDER && kind !== "embedding";
      const o = p.options || {};
      return el("div", { class: "ac2-item", "data-preset": p.id },
        el("div", { class: "ac2-top" },
          el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, p.name),
            el("div", { class: "ac2-meta" }, [provLabel(kind, p.provider), modelLabelOf(p, kind), isHost ? "" : p.origin, p.concurrency > 0 ? "동시 " + p.concurrency + "개" : ""].filter(Boolean).join(", "))),
          el("div", { class: "ac2-tags" }, tag(PRESET_KIND_LABELS[kind] || kind, kind === "decision" ? "ok" : kind === "embedding" ? "blu" : "acc"),
            p.has_key ? tag("키 저장됨", "acc") : null,
            kind === "chat" && o.service_tier ? tag(o.service_tier, o.service_tier === "flex" ? "blu" : null) : null,
            isHost && o.allow_plugins ? tag("플러그인 허용", "warn") : null)),
        // the roles on the left; changing or deleting the preset itself apart from them
        el("div", { class: "ac2-acts" }, el("span", { class: "ac2-help" }, "적용:"),
          ...targetsOf(p).map((t) => sbtn(PRESET_TARGET_LABELS[t] || t, () => apply(p, t, PRESET_TARGET_LABELS[t] || t, slot))),
          el("div", { class: "ac2-manage" }, sbtn("수정", () => edit(p)), sbtn("삭제", () => remove(p, slot), "ac2-danger"))),
        slot);
    };
    const pickerSlot = el("div"), addSlot = el("div", { class: "ac2-acts" });
    // the picker and the chosen preset's card; the editor is apart, so drawing
    // these again leaves it as it is
    const drawPresets = () => {
      pickerSlot.hidden = !presets.length;
      addSlot.hidden = presets.length > 0;
      if (!presets.length) {
        pickerSlot.replaceChildren();
        addSlot.replaceChildren(sbtn("+ 새 프리셋", () => edit(null)));
        list.replaceChildren(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, "저장한 프리셋이 없어요.")));
        return;
      }
      addSlot.replaceChildren();
      const active = (conn) => presets.find((p) => presetMatchesConn(p, conn));
      const shown = presets.find((p) => p.id === selectedId) || (selectedId == null && (active(activeView.critic) || active(activeView.embedding) || active(activeDecision))) || presets[0];
      let currentShownId = shown.id;
      const pick = el("select", { id: "ac2-pre-select", "aria-label": "저장한 프리셋 선택", style: "flex:1 1 200px;min-width:0;max-width:100%", on: { change: () => {
        // a save under way keeps its preset shown beside its editor
        if (mine || busyHere(editor)) { pick.value = currentShownId; return; }
        const p = presets.find((x) => x.id === pick.value) || presets[0];
        currentShownId = p.id;
        editor.replaceChildren(); // an open editor never stays on a preset no longer shown
        if (reload.select) reload.select(p.id);
        list.replaceChildren(card(p)); // a confirmation left open for the previous preset goes with its card
      } } }, ...presets.map((p) => {
        const kind = presetKindOf(p);
        const modelLabel = modelLabelOf(p, kind);
        const used = [activeView.critic, activeView.embedding, activeDecision].some((conn) => presetMatchesConn(p, conn));
        return el("option", { value: p.id }, "[" + (PRESET_KIND_LABELS[kind] || kind) + "] " + p.name + (modelLabel ? " (" + modelLabel + ")" : "") + (used ? " (사용 중)" : ""));
      }));
      pick.value = shown.id;
      pickerSlot.replaceChildren(el("div", { class: "ac2-row", style: "align-items:center" }, pick, sbtn("+ 새 프리셋", () => edit(null))));
      list.replaceChildren(card(shown));
    };
    drawPresets();
    // for a box kept with an open editor: the screen it now belongs to, and
    // the presets as read again
    box.follow = (next) => { reload = next; };
    box.update = (fresh, freshVault, id, nextView = activeView, nextDecision = activeDecision) => {
      vault = freshVault; selectedId = id;
      activeView = nextView; activeDecision = nextDecision;
      if (!fresh.ok) return note.show(errText(fresh), false); // the presets last read stay
      note.clear();
      presets = (fresh.json && fresh.json.presets) || [];
      drawPresets();
    };
    box.append(...nodes(setHelp("자주 쓰는 연결을 언어 모델, 판정 모델, 임베딩 모델로 나누어 저장하고 역할에 한 번에 적용해요. 적용하면 그 역할의 설정이 프리셋 값으로 바뀌어요."),
      pickerSlot, list, addSlot, editor, note.node, setHelp(relayStatusText())));
    return box;
  }

  // A role's connection test: one call to the connection as saved, so a form
  // holding other values (unsaved()) is told to save first. The button stays
  // off until the answer, and a form drawn again meanwhile sends none for the
  // same role (modelTesting), so a second click is never a second paid call.
  // sig() is the connection on the form: an answer is told only beside the
  // values it was asked for. follow(root): an edit under root takes the last
  // answer away; drop(): the saved connection changed otherwise.
  const modelTesting = new Set(); // the roles with a test under way
  function modelTest(target, unsaved, current, sig) {
    const note = msgBox();
    let toldFor = null, asked = 0;
    const tell = (text, ok) => { toldFor = sig(); note.show(text, ok); };
    const button = sbtn("연결 시험 (저장된 설정으로 1회 호출)", async () => {
      if (button.disabled) return;
      if (modelTesting.has(target)) return tell("이미 연결 시험이 진행 중이에요.", false);
      if (writing) return tell(BUSY_TEXT, false); // the saved settings are changing
      if (unsaved()) return tell("바꾼 값이 아직 저장되지 않았어요. 먼저 저장한 뒤 연결 시험을 눌러 주세요.", false);
      const startSig = sig(), mine = ++asked;
      modelTesting.add(target);
      button.disabled = true;
      tell("연결 시험 중...", true);
      try {
        const r = await bridge("/v2/settings/models/test", { method: "POST", body: JSON.stringify({ target }), timeoutMs: 70000 });
        if (!current()) return;
        if (mine !== asked || unsaved() || sig() !== startSig) return note.clear(); // about an earlier connection
        const v = r.json || {};
        const whose = v.borrowed_critic ? " (평론가 설정 사용)" : "";
        // a 2.0 backend does not have this route: its /v2 answers any route it
        // lacks 404 not_found (a 1.x: no code); another code is the route's own
        if (!r.ok && r.status === 404 && ["", "not_found"].includes(r.code || (r.json && r.json.code) || "")) return tell("지금 백엔드에서는 연결 시험을 지원하지 않아요. 설정 → 관리에서 백엔드를 " + PLUGIN_VERSION + " 이상으로 업데이트해 주세요.", false);
        if (!r.ok) return tell(errText(r) + whose, false);
        if (!v.ok) return tell("답을 받지 못했어요" + (v.error ? ", " + (v.error === "host_relay_offline" ? ERR_TEXT.host_relay_offline : v.error) : "") + whose, false);
        tell("답을 받았어요, " + v.ms + "ms" + (target === "embedding" ? " (" + v.dims + "차원" + (v.model ? ", " + v.model : "") + ")" : whose), true);
      } finally {
        modelTesting.delete(target);
        if (current()) button.disabled = false;
      }
    });
    const node = el("div", { class: "ac2-field" }, el("div", { class: "ac2-row" }, button), note.node);
    node.drop = () => { asked++; note.clear(); };
    node.follow = (root) => {
      for (const ev of ["input", "change"]) root.addEventListener(ev, () => { if (sig() !== toldFor) note.clear(); });
      return root;
    };
    return node;
  }

  // Shared parts of the preprocessing tab and the publisher box: a field, a
  // help line, a drop-down of the backend's choices, and an AI connection of
  // its own (the critic's is used unless "따로 설정").
  function setField(id, label, input, ...help) { return el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: id }, label), input, ...help); }
  function setHelp(t) { return el("div", { class: "ac2-help" }, t); }
  // UI v3 설정: one block of a part (its name, a quiet line, what it holds)
  function sb1(title, note, ...kids) {
    return el("section", { class: "ac2-v3-sb1" }, el("h2", { class: "ac2-v3-sbh" }, title), note ? el("div", { class: "ac2-help" }, note) : null, ...kids);
  }
  // 2.3 기능별 상한 합계: Go's budget_summary as it is told, its total, order and
  // shared ceilings with it; nothing is added up here. null without one.
  const BUDGET_FEATURE_TEXT = { general_memory: "일반 기억", secret_memory: "비밀 기억", body_tracking: "몸 상태", narrative_guide: "서사 가이드", preprocess_output: "전처리 출력" };
  function budgetSummaryCard(summary) {
    if (!summary || !Array.isArray(summary.features)) return null;
    const chars = (n) => Number(n).toLocaleString("en-US") + "자";
    const known = (n) => n !== null && n !== undefined;
    const rows = summary.features.slice().sort((a, b) => a.priority - b.priority).map((f) => el("div", { class: "ac2-field", role: "listitem" },
      el("div", { class: "ac2-kv" }, el("span", {}, (BUDGET_FEATURE_TEXT[f.feature] || f.feature) + " ", tag(f.active ? "사용 중" : "꺼짐", f.active ? "ok" : "")),
        el("b", { class: "ac2-num" }, "상한 " + chars(f.configured_chars))),
      ...nodes(known(f.last_used_chars) ? setHelp("최근 사용 " + chars(f.last_used_chars)) : null,
        f.shared_ceiling ? setHelp("일반 기억과 비밀 기억의 상한을 함께 써요. 합계에 두 번 더하지 않아요.") : null)));
    return sb1("기능별 상한 합계", "기능마다 따로 정해진 상한이에요. 채워야 하는 목표가 아니에요. 꺼진 기능은 합계에 넣지 않아요.", ...nodes(
      el("div", { class: "ac2-kv" }, el("span", { class: "ac2-label" }, "켜진 기능의 상한 합계"), el("b", { class: "ac2-num" }, chars(summary.total_configured_injection_chars))),
      el("div", { class: "ac2-field", role: "list", "aria-label": "기능별 상한" }, ...rows),
      summary.features.some((f) => known(f.last_used_chars)) ? setHelp("최근 사용은 모든 채팅에서 가장 최근에 전달한 기억 기준이에요.") : null));
  }
  // a segmented choice of [value, label] pairs: pressed, it tells
  // onPick(value); set(value) shows the one chosen
  function v3Seg(label, options, value, onPick) {
    const seg = el("div", { class: "ac2-v3-seg", role: "group", "aria-label": label });
    let cur = value;
    seg.set = (next) => {
      cur = next;
      seg.replaceChildren(...options.map(([k, text]) => el("button", { type: "button", "aria-pressed": String(k === cur), on: { click: () => (k === cur ? undefined : onPick(k)) } }, text)));
    };
    seg.set(value);
    return seg;
  }
  // 서사 가이드 and 입력 다듬기 as Go names their choices, in the words of the screen
  const GUIDE_SEG = [["", "끄기"], ["weak", "약하게"], ["mid", "중간"], ["strong", "강하게"]];
  const INPUT_SEG = [["", "끄기"], ["clarify", "뜻만 분명하게"], ["blend", "기억도 함께"]];
  const segText = (list, v) => (list.find(([k]) => k === (v || "")) || ["", v || ""])[1];
  // a ceiling's slider beside its number field, the two kept the same; the
  // number field holds the value that is saved. setUsed(n): the characters
  // the last answer took of it, as a tick on the track (null: not known).
  // sync() after the field was filled without an event.
  function ceilingRange(input, name) {
    const range = el("input", { type: "range", min: "0", max: "10000", step: "100", "aria-label": name + " 슬라이더" });
    const tick = el("i", { class: "ac2-v3-tick", "aria-hidden": "true" });
    tick.hidden = true;
    const note = el("small", { class: "ac2-help" });
    let used = null;
    const sync = () => {
      const n = Math.max(0, Number(input.value) || 0);
      const max = Math.max(10000, n);
      range.setAttribute("max", String(max));
      range.value = String(n);
      const known = used !== null && Number.isFinite(used) && used >= 0;
      tick.hidden = !known;
      if (known) tick.setAttribute("style", "left:" + Math.min(100, (100 * used) / max) + "%");
      note.textContent = known ? "지난 답에서 " + used.toLocaleString("en-US") + "자 썼어요" : "";
    };
    range.addEventListener("input", () => { input.value = range.value; input.dispatchEvent(new Event("input")); });
    input.addEventListener("input", sync);
    input.addEventListener("change", sync);
    sync();
    return { node: el("div", { class: "ac2-v3-ceil" }, el("div", { class: "ac2-v3-track" }, range, tick), input), note, sync,
      setUsed: (n) => { used = n === null || n === undefined ? null : Number(n); sync(); } };
  }
  // 1.10 RisuAI host relay: the host mode (sent as the model) and the opt-in
  // allow_plugins; no address or key
  const HOST_MODE_TEXT = { otherAx: "otherAx, 보조 모델", model: "model, 주 모델", submodel: "submodel, 보조 모델 2", translate: "translate, 번역 모델" };
  const HOST_LABEL = "RisuAI 모델 릴레이";
  function hostFields(id, title, modes, mode, plugins) {
    const list = Array.isArray(modes) && modes.length ? modes : ["otherAx", "model", "submodel", "translate"];
    const sel = el("select", { id: id + "-hmode", "aria-label": title + " RisuAI 모드" }, ...list.map((m) => el("option", { value: m }, HOST_MODE_TEXT[m] || m)));
    sel.value = list.includes(mode) ? mode : list.includes("otherAx") ? "otherAx" : list[0];
    const box = el("input", { type: "checkbox", id: id + "-hplug", class: "ac2-check" });
    box.checked = !!plugins;
    const node = el("div", { class: "ac2-field", style: "gap:8px" },
      setField(id + "-hmode", "RisuAI 모델 모드", sel, setHelp("RisuAI에 설정해 둔 모델로 요청해요. 주소와 API 키는 필요 없어요. 요청할 때 RisuAI가 열려 있고 이 플러그인이 켜져 있어야 해요.")),
      el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id + "-hplug" }, "다른 플러그인도 이 요청을 거치게 허용 (allow_plugins)")),
      setHelp("기본은 꺼짐이에요. 켜면 AC2를 포함한 플러그인이 이 요청에 다시 끼어들어 요청이 되풀이되거나(루프) 기억이 겹쳐 들어갈 수 있어요."),
      relayAvailable() ? null : el("div", { class: "ac2-msg ac2-err" }, "지금 RisuAI 버전에는 runLLMModel이 없어 릴레이를 쓸 수 없어요. RisuAI를 업데이트해 주세요."));
    return { node, mode: () => sel.value, plugins: () => box.checked };
  }
  // 1.10 Flex: shown only for providers whose service tier the backend
  // supports (service_tier_support), with the standard fallback (default on)
  function tierSupported(support, id) { return !!support[id]; }
  function flexExtra(id, fallback) {
    const box = el("input", { type: "checkbox", id: id + "-flexfb", class: "ac2-check" });
    box.checked = fallback !== false;
    const node = el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id + "-flexfb" }, "Flex 실패/429 시 일반(Standard) 자동 폴백"));
    const none = setHelp("이 제공자는 Flex 미지원");
    return { node, none, get: () => box.checked };
  }
  function setSelect(id, label, list, cur) {
    const s = el("select", { id, "aria-label": label }, ...list.map((o) => el("option", { value: o.id }, o.label + (o.recommended ? " (권장)" : "") + (o.detail ? ", " + o.detail : ""))));
    s.value = cur || "";
    return s;
  }
  // 2.2: a local model's own two options, shown and sent only for a provider
  // the backend names for them (an older backend names none)
  function localExtra(id, title, ai, policy) {
    const takes = (list, provider) => !!provider && ((policy && policy[list]) || []).includes(provider);
    const ctx = el("input", { id: id + "-num-ctx", type: "number", min: "0", step: "1024", placeholder: "0", "aria-label": title + " 컨텍스트 크기 (num_ctx)" });
    ctx.value = ai.num_ctx > 0 ? String(ai.num_ctx) : "";
    const hint = el("select", { id: id + "-json-hint", "aria-label": title + " JSON 형식 힌트" }, el("option", { value: "0" }, "끔 (기본값)"), el("option", { value: "1" }, "켬"));
    hint.value = ai.json_format_hint === true ? "1" : "0";
    const ctxField = setField(id + "-num-ctx", "컨텍스트 크기 (num_ctx, Ollama 전용, 0=기본)", ctx, setHelp("Extra Body에 직접 적은 num_ctx가 있으면 그 값을 써요. 주소가 /v1로 끝나면 적용되지 않아요."));
    const hintField = setField(id + "-json-hint", "JSON 형식 힌트 (로컬 모델용)", hint, setHelp("작은 로컬 모델이 JSON 형식을 자주 틀릴 때만 켜세요. 서버가 이 옵션을 거절하면 빼고 한 번 더 보내요."));
    return { nodes: [ctxField, hintField], ctx, hint,
      sync: (provider) => { ctxField.hidden = !takes("num_ctx_providers", provider); hintField.hidden = !takes("json_format_hint_providers", provider); },
      get: (provider) => ({ ...(takes("num_ctx_providers", provider) ? { num_ctx: Math.max(0, Math.floor(Number(ctx.value) || 0)) } : {}),
        ...(takes("json_format_hint_providers", provider) ? { json_format_hint: hint.value === "1" } : {}) }) };
  }
  // 2.2: Gemini's cache write turned off, shown only for Gemini and Vertex.
  // get() tells the box as it is, off too; a backend that does not tell the
  // field (2.1 and older) is neither shown nor sent it
  function geminiExtra(id, title, ai) {
    const known = Object.prototype.hasOwnProperty.call(ai, "gemini_cache_write_opt_out");
    const box = el("input", { type: "checkbox", id: id + "-gemini-cache-off", class: "ac2-check", "aria-label": title + " Gemini 캐시 쓰기 끄기" });
    box.checked = ai.gemini_cache_write_opt_out === true;
    const node = el("div", { class: "ac2-field" },
      el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id + "-gemini-cache-off" }, "Gemini 캐시 쓰기 끄기")),
      setHelp("기본 꺼짐. 2027-01-12 Gemini 4 캐시 쓰기 과금 도입 뒤, 1회성 호출이나 긴 프롬프트에서 캐시 쓰기 할증을 피하고 싶을 때만 켜세요."));
    return { node, box, sync: (provider) => { node.hidden = !known || !["gemini", "vertex"].includes(provider); },
      get: () => (known ? { gemini_cache_write_opt_out: box.checked } : {}) };
  }
  // tiers: the providers that take a service tier; limit: the seconds the
  // whole call may take at most, told beside the wait time
  // ext (1.10): the view's host_provider, host_modes and service_tier_support
  function ownConn(id, title, own, ai, providers, tiers, limit, ext) {
    const x = ext || {};
    providers = (providers || []).concat(x.host_provider ? [{ ...x.host_provider, label: HOST_LABEL }] : []);
    const on = el("input", { type: "checkbox", id: id + "-own", class: "ac2-check" });
    on.checked = !!own;
    const prov = setSelect(id + "-prov", title + " 제공자", [{ id: "", label: "선택" }].concat(providers || []), ai.provider);
    const host = hostFields(id + "-host", title, x.host_modes, ai.provider === HOST_PROVIDER ? ai.model : "", ai.provider === HOST_PROVIDER && ai.allow_plugins);
    const flex = flexExtra(id + "-tier", ai.flex_fallback_standard);
    const local = localExtra(id, title, ai, x.policy);
    const gemini = geminiExtra(id, title, ai);
    const form = roleConnectionForm(ai, { ids: { model: id + "-model", url: id + "-url", key: id + "-key" },
      labels: { model: title + " 모델", url: title + " 주소", key: title + " API 키" }, provider: () => prov.value, providers, host: true, urlPlaceholder: "비워 두면 기본 주소" });
    const { model, url, key, syncKeyOrigin } = form;
    const reasoning = el("select", { id: id + "-reason", "aria-label": title + " 추론" });
    const keyHelp = setHelp("");
    // the critic's advanced options
    const number = (sub, name, value, step) => el("input", { id: id + "-" + sub, type: "number", step, value: value ?? "", placeholder: "기존 기본값", "aria-label": title + " " + name });
    const timeout = number("timeout", "응답 대기 시간(초)", ai.timeout_ms == null ? "" : ai.timeout_ms / 1000, "1");
    const temperature = number("temperature", "Temperature", ai.temperature, "0.1");
    const maxTokens = number("max-tokens", "Max Tokens", ai.max_tokens, "1");
    const headers = el("textarea", { id: id + "-headers", rows: "3", class: "ac2-area", "aria-label": title + " Extra Headers JSON" });
    const extra = el("textarea", { id: id + "-body", rows: "3", class: "ac2-area", "aria-label": title + " Extra Body JSON" });
    headers.value = ai.extra_headers_json || ""; extra.value = ai.extra_body_json || "";
    const tier = el("select", { id: id + "-tier", "aria-label": title + " Service Tier" }, ...tierOptions());
    tier.value = ai.service_tier || "";
    const notes = connectionNotes();
    const tierField = setField(id + "-tier", "Service Tier", tier, flex.node, notes.tiers);
    const modelF = setField(id + "-model", "모델", model), urlF = setField(id + "-url", "주소", url, notes.address), reasonF = setField(id + "-reason", "추론", reasoning), keyF = setField(id + "-key", "API 키", key, keyHelp);
    const fields = el("div", { class: "ac2-field", style: "gap:12px" },
      el("div", { class: "ac2-grid" }, setField(id + "-prov", "제공자", prov), modelF, urlF, reasonF, keyF),
      host.node, flex.none,
      el("details", { class: "ac2-panel" }, el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "고급 설정, 비워 두면 기본값"),
        el("div", { class: "ac2-grid" },
          setField(id + "-timeout", "응답 대기 시간(초)", timeout, ...(limit ? [setHelp("한 요청은 길어도 " + limit + "초에서 끊겨요.")] : [])),
          setField(id + "-temperature", "Temperature", temperature), setField(id + "-max-tokens", "Max Tokens", maxTokens), tierField, gemini.node, ...local.nodes),
        setField(id + "-headers", "Extra Headers (JSON)", headers), setField(id + "-body", "Extra Body (JSON)", extra)));
    let chosen = ai.reasoning || "";
    const readCapabilities = capabilityReader(reasoning, x.capabilities, ai.provider || "", model.value, chosen, url.value);
    const draw = () => {
      fields.hidden = !on.checked;
      const tiered = tierSupported(x.policy.tier_support, prov.value);
      tierField.hidden = !tiered;
      flex.none.hidden = !prov.value || tiered;
      local.sync(prov.value);
      gemini.sync(prov.value);
      const isHost = prov.value === HOST_PROVIDER;
      host.node.hidden = !isHost;
      modelF.hidden = urlF.hidden = reasonF.hidden = keyF.hidden = isHost;
      const p = (providers || []).find((x) => x.id === prov.value) || {};
      keyHelp.textContent = ai.provider === prov.value && ai.key_set ? "저장된 키 끝 4자리 " + ai.key_last4 + ", 바꿀 때만 새로 넣으세요." : p.needs_key ? "API 키를 넣어 주세요." : "키가 필요 없으면 비워 두세요.";
      const asked = prov.value;
      notes.keep(asked);
      if (isHost || !asked) { readCapabilities.skip(); return; }
      return readCapabilities(asked, model.value, chosen, (caps) => { chosen = reasoning.value; notes.show(caps, asked); }, url.value);
    };
    on.addEventListener("change", draw);
    reasoning.addEventListener("change", () => { chosen = reasoning.value; });
    model.addEventListener("input", draw);
    model.addEventListener("change", draw);
    url.addEventListener("change", draw); // the backend's notes follow the address
    prov.addEventListener("change", () => { key.value = ""; syncKeyOrigin(); chosen = ai.provider === prov.value ? ai.reasoning || "" : ""; return draw(); });
    draw();
    return {
      node: el("div", { class: "ac2-field" }, el("div", { class: "ac2-top", style: "align-items:center" }, on, el("label", { class: "ac2-label", for: id + "-own" }, "평론가 연결 대신 따로 설정")), fields),
      own: () => on.checked,
      ready: () => readCapabilities.pending,
      get: () => {
        const connection = form.get();
        const isHost = prov.value === HOST_PROVIDER;
        if (isHost) delete connection.key;
        return { ...connection, timeout_ms: timeout.value.trim() === "" ? null : Math.round(Number(timeout.value) * 1000), temperature: temperature.value.trim() === "" ? null : Number(temperature.value),
          max_tokens: maxTokens.value.trim() === "" ? null : Number(maxTokens.value), extra_headers_json: headers.value, extra_body_json: extra.value,
          // no reusable prefix here: the Claude cache is not offered, a saved value is kept as it is
          service_tier: tierSupported(x.policy.tier_support, prov.value) ? tier.value : "", claude_prompt_cache: ai.claude_prompt_cache || "",
          flex_fallback_standard: flex.get(), allow_plugins: isHost && host.plugins(),
          ...gemini.get(), ...local.get(prov.value),
          model: isHost ? host.mode() : connection.model, url: isHost ? "" : connection.url, reasoning: isHost ? "" : reasoning.value || "" };
      },
    };
  }

  // The publisher (E03, AC1's "출판사 설정" and "입력 개선 LLM"): its connection, the
  // narrative guide and the input improvement, on the models tab beside the
  // critic and the embedding. Its own save.
  async function narrativeBox(snapshot) {
    const box = el("div", { class: "ac2-box" });
    box.reloadConnection = async () => { box.replaceChildren(); await fillNarrative(box); };
    await fillNarrative(box, undefined, undefined, snapshot);
    return box;
  }
  // what a saved setting lacks, as the backend names it (1.1)
  const UNSET_TEXT = { ai_off: "AI 연결 없음", decision_off: "판정 모델 없음", store_failed: "설정 읽기 실패" };
  // told as the critic's own problem is, every part the backend names; it is
  // about the saved settings, so it goes once the screen holds other values
  const unsetNote = (what, v) => {
    const codes = v.problems || (v.problem ? [v.problem] : []);
    return codes.length ? el("div", { class: "ac2-msg ac2-err" }, "지금 저장된 설정으로는 " + what + "를 쓸 수 없어요: " + codes.map((c) => UNSET_TEXT[c] || ERR_TEXT[c] || c).join(", ")) : "";
  };
  // fills the publisher box; false when its settings could not be read
  async function fillNarrative(box, done, keptPrompt, snapshot) {
    const current = settingsRender(box);
    const note = msgBox();
    // an unsaved prompt edit is still one while the rest is read again
    box.dirty = keptPrompt ? () => keptPrompt.dirty() : null;
    box.unsaved = keptPrompt ? () => keptPrompt.unsaved() : null;
    box.append(el("div", { class: "ac2-label" }, "출판사, 서사 가이드와 입력 다듬기 (기억을 고른 뒤 한 번 더 불러요)"));
    snapshot = snapshot || await settingsView();
    const r = settingsPart(snapshot, "narrative");
    if (!current()) return false;
    if (!r.ok) {
      box.append(note.node); note.show(errText(r), false);
      if (keptPrompt) box.append(keptPrompt); // an unsaved prompt edit stays
      return false;
    }
    const nv = { ...r.json, ...rolePolicy(snapshot.json, "narrative", r.json.ai) };
    const level = setSelect("ac2-guide-level", "서사 가이드", nv.levels || [], nv.level);
    const chars = el("input", { id: "ac2-guide-chars", type: "number", min: "0", step: "500", value: String(nv.chars ?? 3000), "aria-label": "서사 가이드 예산" });
    const input = setSelect("ac2-input-mode", "입력 개선", nv.inputs || [], nv.input);
    input.setAttribute("data-rewrite-position", snapshot.json.policy.input_rewrite_position);
    const connection = (v) => ownConn("ac2-pub-ai", "출판사 AI", v.ai_own, v.ai || {}, v.providers || [], v.service_tier_providers, v.deadline_s, v);
    let pubAI = connection(nv);
    const aiSlot = el("div", {}, pubAI.node);
    // the backend says what the saved choice lacks (a turn would skip the publisher)
    const pubUnset = unsetNote("출판사", nv);
    let saves = 0, submittingSig = null; // the values the save under way sends (null: none)
    let savedConnection = null; // the AI connection as last read or saved
    const wrongChars = () => (/^\d+$/.test(chars.value.trim()) ? "" : "서사 가이드 예산은 0 이상의 정수로 넣어 주세요.");
    const save = async () => {
      // a preset apply, save or delete under way finishes first, so this
      // save never races it and writes over the publisher it just set
      if (writing) return note.show(BUSY_TEXT, false);
      note.clear();
      if (wrongChars()) return note.show(wrongChars(), false);
      submittingSig = sig();
      try { await sendForm(); } finally { submittingSig = null; }
    };
    const sendForm = async () => {
      let sent = null, sentGuide = null, sentConnection = null, mine = 0;
      const w = await oneWrite(async () => {
        const capabilities = await pubAI.ready();
        if (!capabilities.ok) return { ok: true, _capErr: capabilities };
        // read after the wait: what is sent is what the form holds now, and
        // only that is told as saved
        if (wrongChars()) return { ok: true, _wrong: wrongChars() };
        sent = submittingSig = sig(); sentGuide = guide(); sentConnection = box.connectionDraft(); mine = ++saves;
        return bridge("/v2/settings/narrative", { method: "POST", body: JSON.stringify({ level: level.value, chars: Number(chars.value.trim()), input: input.value, ai_own: pubAI.own(), ai: pubAI.get() }) });
      }, null, note.node);
      if (w && (w._capErr || w._wrong)) return note.show(w._wrong || errText(w._capErr), false);
      if (!w.ok) return note.show("출판사 설정을 저장하지 못했어요: " + u5Error(w), false);
      relayRefresh().catch(recordPluginError); // the host relay follows the roles that use it
      if (!current() || mine !== saves) return;
      if (box.isConnected) clearLeave();
      if (sig() !== sent) {
        first = sent; savedGuide = sentGuide; savedConnection = sentConnection;
        return note.show("저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요.", true);
      }
      // a failed read of the saved settings stays shown as it is; an unsaved
      // prompt edit stays as typed (it has its own save)
      const kept = pbox.unsaved() ? pbox : null;
      box.replaceChildren();
      await fillNarrative(box, "출판사 설정을 저장했어요. 다음 요청부터 적용돼요.", kept);
    };
    const pbox = keptPrompt || await promptBox("publisher", snapshot);
    if (!current()) return false;
    // the two choices as buttons; the selects underneath keep the values saved
    const choiceSeg = (select, name, texts) => {
      const seg = el("div", { class: "ac2-v3-seg", role: "group", "aria-label": name });
      const drawSeg = () => {
        const opts = Array.from(select.options || []);
        seg.replaceChildren(...opts.map((o) => el("button", { type: "button", "aria-pressed": String(select.value === o.value), on: { click: () => {
          if (select.value === o.value) return;
          select.value = o.value;
          select.dispatchEvent(new Event("change"));
        } } }, (texts.find(([k]) => k === o.value) || [])[1] || o.textContent || o.value)));
        seg.hidden = opts.length === 0;
        select.hidden = opts.length > 0;
      };
      select.addEventListener("change", drawSeg);
      drawSeg();
      return seg;
    };
    // the guide's ceiling: a slider beside the number field (the value saved)
    const guideCtl = ceilingRange(chars, "서사 가이드 예산");
    // 입력 다듬기 shown on one made-up line (an example, not the chat's own words)
    const example = el("div", { class: "ac2-v3-example", role: "note" });
    const INPUT_EXAMPLE = { "": ["그때 그 얘기 다시 꺼내 볼까", "", "쓴 말을 그대로 보내요."],
      clarify: ["그때 그 얘기 다시 꺼내 볼까", "지난번에 하던 그 이야기를 다시 꺼내 본다.", "뜻만 또렷하게 고쳐요. 기억이나 새 내용은 더하지 않아요."],
      blend: ["그때 그 얘기 다시 꺼내 볼까", "지난번 다투다 미뤄 둔 그 이야기를 다시 꺼내 본다.", "이어지는 기억을 짧은 구절로 섞어요."] };
    const drawExample = () => {
      const [before, after, what] = INPUT_EXAMPLE[input.value] || INPUT_EXAMPLE[""];
      example.replaceChildren(...nodes(el("small", { class: "ac2-help" }, "예시"),
        el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "쓴 말"), el("span", {}, before)),
        after ? el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "보내는 말"), el("b", {}, after)) : null,
        el("div", { class: "ac2-help" }, what)));
    };
    input.addEventListener("change", drawExample);
    drawExample();
    box.connectionDraft = () => JSON.stringify([pubAI.own(), pubAI.get()]);
    const pubTest = modelTest("narrative", () => box.connectionDraft() !== savedConnection, current, box.connectionDraft);
    pubTest.follow(aiSlot);
    box.append(
      sb1("서사 가이드", "고른 기억을 바탕으로 이번 답을 어떻게 이어 갈지 안내를 만들어 함께 보내요.",
        choiceSeg(level, "서사 가이드", GUIDE_SEG), level,
        setHelp("약하게: 고른 기억에서 이어지는 점만 참고로, 중간: 인물별 반응 후보 더함, 강하게: 이번 응답 전개 계획을 더하고 응답 바로 앞에 넣어 따르게 해요. 근거 없는 항목은 빼요."),
        el("div", { class: "ac2-field" }, el("div", { class: "ac2-kv" }, el("label", { class: "ac2-label", for: "ac2-guide-chars" }, "가이드 예산 (자)"), setHelp("상한이에요. 채울 목표가 아니에요.")), guideCtl.node)),
      sb1("입력 다듬기", "이번 요청에만 적용돼요. 저장된 채팅은 그대로예요.",
        choiceSeg(input, "입력 다듬기", INPUT_SEG), input, example),
      sb1("출판사 AI", "서사 가이드와 입력 다듬기를 맡는 모델이에요.",
        pubUnset, aiSlot,
        setHelp("비밀 기억 줄은 출판사 AI에 보내지 않아요. 다만 최근 대화는 그대로 보내므로, 대화에 나온 비밀 내용은 출판사 AI도 봐요. 실패하면 가이드 없이, 입력은 원문 그대로 보내요."),
        pubTest,
        note.node,
        el("div", { class: "ac2-row" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "출판사 설정 저장"))),
      pbox);
    const guide = () => [level.value, chars.value, input.value];
    let savedGuide = guide();
    const sig = (fields = guide()) => JSON.stringify([...fields, pubAI.own(), pubAI.get()]);
    let first = sig();
    // edits not stored yet (kept over a redraw), and what leaving would lose:
    // while a save is on its way, any values but the ones it sent
    box.unsaved = () => sig() !== first || pbox.unsaved();
    box.dirty = () => sig() !== (submittingSig !== null ? submittingSig : first) || pbox.dirty();
    // the warning is the saved settings': hidden while other values are shown,
    // and once the critic it may borrow was saved meanwhile
    let stale = false; // the critic it may borrow was saved after it was read
    const recheck = () => { if (pubUnset) pubUnset.hidden = stale || sig() !== first; };
    for (const x of [level, chars, input, aiSlot]) for (const ev of ["input", "change"]) x.addEventListener(ev, recheck);
    box.stale = () => {
      stale = true; recheck();
      if (!pubAI.own()) pubTest.drop(); // it told of the earlier critic
    };
    savedConnection = box.connectionDraft();
    box.reloadConnection = async (expected, latest) => {
      // another connection is saved: until it is on the form, none shown is the saved one
      savedConnection = null; pubTest.drop();
      const sent = box.connectionDraft();
      if (expected !== undefined && sent !== expected) return;
      latest = latest || await settingsView();
      const fresh = settingsPart(latest, "narrative");
      if (!fresh.ok) return note.show("적용된 출판사 연결을 다시 읽지 못했어요: " + errText(fresh), false);
      if (!current() || box.connectionDraft() !== sent) return;
      pubAI = connection({ ...fresh.json, ...rolePolicy(latest.json, "narrative", fresh.json.ai) });
      aiSlot.replaceChildren(pubAI.node);
      savedConnection = box.connectionDraft();
      first = sig(savedGuide);
      box.stale();
    };
    if (done) note.show(done, true);
    return true;
  }

  // Preprocessing (E01~E03): how memory is chosen and the decision model.
  // Every choice, its names and checks are the backend's; this tab only shows
  // and sends them.
  // the pipeline cards: [diagram, name, what it does, load bars, extra calls]
  // (the counts are the ones the mode help below gives)
  const PIPELINE_CARD = {
    "": [0, "Go 기본", "Go가 고른 그대로 넣어요", 0, "추가 호출 없음"], go: [0, "Go 기본", "Go가 고른 그대로 넣어요", 0, "추가 호출 없음"],
    ai: [1, "AI 전처리", "AI가 관계없는 줄을 빼요", 1, "턴마다 1회"],
    jev: [2, "판정 모델(JEV)", "관계없는 기억을 빼고 이어진 기억을 더해요", 2, "평균 3~4회"],
    ai_jev: [3, "AI + 판정 모델", "둘 다 관계없다고 한 줄만 빼요", 3, "1회 + 평균 3~4회"],
  };
  // a 148 x 32 circuit for each card (0 Go only, 1 AI, 2 decision, 3 both)
  function pipelineDiagramSvg(i) {
    const path = (d, tone, dash) => svgEl("path", { d, stroke: "var(--" + (tone || "mute") + ")", "stroke-dasharray": dash || "none", "stroke-width": "1.5", fill: "none" });
    const arrow = (x, y) => path("M" + (x - 4) + " " + (y - 4) + "l4 4-4 4", "acc");
    const port = (x, y) => [svgEl("rect", { x: String(x - 8), y: String(y - 8), width: "16", height: "16", rx: "4", fill: "var(--panel)", stroke: "var(--acc)" }), path("M" + (x - 4) + " " + (y - 2) + "h8m-8 4h8", "ink2")];
    const block = (x, y, name) => [svgEl("rect", { x: String(x), y: String(y - 10), width: "36", height: "20", rx: "4", fill: "var(--accbg)", stroke: "var(--acc)" }),
      svgEl("text", { x: String(x + 18), y: String(y + 4), "font-size": "11", "font-weight": "600", fill: "var(--accink)", "text-anchor": "middle" }, name)];
    const y = i === 2 ? 21 : 16;
    let mid = [];
    if (i === 0) mid = [path("M18 16H128", "mute", "4 3")];
    if (i === 1) mid = [path("M6 5H22Q33 5 40 16M6 27H22Q33 27 40 16M6 16H56M92 16H128"), ...[0, 1, 2].map((j) => svgEl("circle", { cx: "6", cy: String(5 + 11 * j), r: "3", fill: "var(--acc)" })), arrow(54, 16), ...block(56, 16, "AI")];
    if (i === 2) mid = [path("M18 21H56M92 21H128"), path("M22 4H39Q47 4 47 12V21", "ok"), svgEl("circle", { cx: "22", cy: "4", r: "3", fill: "var(--ok)" }), svgEl("circle", { cx: "47", cy: "21", r: "2.5", fill: "var(--ok)" }), arrow(54, 21), ...block(56, 21, "판정")];
    if (i === 3) mid = [path("M18 16H128"), ...block(29, 16, "AI"), arrow(80, 16), ...block(83, 16, "판정")];
    return svgEl("svg", { viewBox: "0 0 148 32", width: "148", height: "32", "aria-hidden": "true" }, ...(i === 1 ? [] : port(10, y)), ...mid, arrow(128, y), ...port(138, y));
  }
  async function prepTab(body, done) {
    const current = settingsRender(body);
    const status = msgBox();
    const snapshot = await settingsView();
    const pr = settingsPart(snapshot, "preprocess"), dr = settingsPart(snapshot, "decision");
    if (!current()) return;
    const bad = [pr, dr].find((r) => !r.ok);
    if (bad) { body.append(status.node); status.show(errText(bad), false); return false; }
    const pv = { ...pr.json, ...rolePolicy(snapshot.json, "preprocess", pr.json.ai) }, dv = roleSettings(snapshot.json, "decision", dr.json);
    const field = setField, help = setHelp, select = setSelect;
    // how memory is chosen
    const modeLabels = { ai: "AI 전처리", jev: "판정 모델(JEV)" };
    const mode = select("ac2-prep-mode", "기억 고르기 방식", (pv.modes || []).map((m) => ({ ...m, label: modeLabels[m.id] || m.label })), pv.mode);
    const prepAI = ownConn("ac2-prep-ai", "전처리 AI", pv.ai_own, pv.ai || {}, pv.providers || [], pv.service_tier_providers, pv.deadline_s, pv);
    const prepConnection = () => JSON.stringify([prepAI.own(), prepAI.get()]);
    let savedConnection = prepConnection(); // the AI connection as last read or saved
    // the decision model (JEV)
    // 1.10: the RisuAI host relay as a decision model too
    const dproviders = (dv.providers || []).concat(dv.host_provider ? [{ ...dv.host_provider, label: HOST_LABEL }] : []);
    const dprov = select("ac2-dec-prov", "판정 모델", [{ id: "", label: "사용 안 함" }].concat(dproviders), dv.provider);
    const dhost = hostFields("ac2-dec-host", "판정 모델", dv.host_modes, dv.provider === HOST_PROVIDER ? dv.model : "", dv.provider === HOST_PROVIDER && !!(dv.options && dv.options.allow_plugins));
    const decisionForm = roleConnectionForm(dv, { ids: { model: "ac2-dec-model", url: "ac2-dec-url", key: "ac2-dec-key" },
      labels: { model: "판정 모델 이름", url: "판정 모델 주소", key: "판정 모델 API 키" }, provider: () => dprov.value, providers: dproviders });
    const { model: dmodel, url: durl, key: dkey, syncKeyOrigin: syncDecisionKeyOrigin } = decisionForm;
    const dkeyHelp = help("");
    const dtest = msgBox();
    const dgrid = el("div", { class: "ac2-grid" }, field("ac2-dec-url", "주소", durl), field("ac2-dec-model", "모델", dmodel), field("ac2-dec-key", "API 키", dkey, dkeyHelp));
    const ddraw = () => {
      const p = dproviders.find((x) => x.id === dprov.value);
      const isHost = dprov.value === HOST_PROVIDER;
      dhost.node.hidden = !isHost;
      dgrid.hidden = !p || isHost;
      if (!p || isHost) return;
      const back = dprov.value === dv.provider;
      durl.value = back ? dv.url || "" : p.default_url || ""; dmodel.value = back ? dv.model || "" : p.default_model || "";
      dkeyHelp.textContent = dv.provider === dprov.value && dv.key_set ? "저장된 키 끝 4자리 " + dv.key_last4 + ", 바꿀 때만 새로 넣으세요." : p.key_optional ? "이 PC의 Ollama가 ollama.com에 로그인되어 있으면 키 없이 써요." : "API 키를 넣어 주세요.";
    };
    dprov.addEventListener("change", () => { dkey.value = ""; ddraw(); syncDecisionKeyOrigin(); });
    const test = async () => {
      dtest.clear();
      const r = await bridge("/v2/settings/decision/test", { method: "POST", body: "{}" });
      if (!r.ok) return dtest.show(errText(r), false);
      dtest.show(r.json.ok ? "답을 받았어요, " + r.json.ms + "ms" : "답을 받지 못했어요" + (r.json.error ? ", " + r.json.error : ""), !!r.json.ok);
    };
    const save = async () => {
      // one write at a time: two saves of this form, or one and a preset
      // apply, never race and leave an older value over a newer one
      if (writing) return status.show(BUSY_TEXT, false);
      status.clear();
      const mine = ++saves;
      sending = psig(); // on its way from the click on; read again below
      try { await sendForm(mine); } finally { if (mine === saves) sending = null; }
    };
    const sendForm = async (mine) => {
      let sent = null, sentConnection = null, failed = "";
      const saved = []; // each part is its own save; a failure says which parts went
      const r = await oneWrite(async () => {
        const capabilities = await prepAI.ready();
        if (!capabilities.ok) return { ok: true, _capErr: capabilities };
        if (mine !== saves) return { ok: true };
        // read after the wait, both parts and their signature together: what is
        // sent is what the form holds now, and only that is told as saved
        syncDecisionKeyOrigin();
        const dec = dprov.value === HOST_PROVIDER
          // the host relay: its mode as the model, allow_plugins in its options (the rest kept)
          ? { provider: dprov.value, url: "", model: dhost.mode(), options: { ...(dv.provider === HOST_PROVIDER && dv.options ? dv.options : {}), allow_plugins: dhost.plugins() } }
          : decisionForm.get();
        const steps = [["판정 모델", "/v2/settings/decision", dec],
          ["기억 고르기", "/v2/settings/preprocess", { mode: mode.value, ai_own: prepAI.own(), ai: prepAI.get() }]];
        sent = sending = psig(); sentConnection = prepConnection();
        for (const [name, path, req] of steps) {
          if (mine !== saves) break;
          const res = await bridge(path, { method: "POST", body: JSON.stringify(req) });
          if (!res.ok) { failed = name; return res; }
          saved.push(name);
        }
        return { ok: true };
      }, null, status.node);
      if (saved.length) relayRefresh().catch(recordPluginError); // the host relay follows the roles that use it
      if (r._capErr) return status.show(errText(r._capErr), false);
      if (!r.ok) return status.show((saved.length ? saved.join(", ") + " 설정은 저장했고, " : "") + failed + " 설정을 저장하지 못했어요: " + u5Error(r), false);
      if (!current() || mine !== saves) return;
      clean = sent; savedConnection = sentConnection; sending = null;
      clearLeave();
      if (psig() !== sent) return status.show("저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요.", true);
      body.replaceChildren();
      // a failed read of the saved settings stays shown as it is
      await prepTab(body, "저장했어요. 다음 요청부터 적용돼요.");
    };
    // only the connections the chosen mode uses are shown; a hidden one
    // keeps its saved values
    const warn = el("div", { class: "ac2-warn" }, "켜면 후보 기억 원문과 최근 대화가 판정 모델과 AI로 나가요.");
    // the backend says what the saved mode lacks (a turn would use Go's choice)
    const prepUnset = unsetNote("전처리", pv);
    const prepTest = modelTest("preprocess", () => prepConnection() !== savedConnection, current, prepConnection);
    prepTest.follow(prepAI.node);
    const aiBox = el("div", { class: "ac2-box", id: "ac2-prep-ai-box" }, el("div", { class: "ac2-label" }, "AI 설정, 관계없는 줄을 고르는 AI"), prepAI.node, prepTest);
    const jevBox = el("div", { class: "ac2-box", id: "ac2-prep-jev-box" }, el("div", { class: "ac2-label" }, "판정 모델 설정, Ollama(clef-2 등), TypeSafe Jev, Gemini Decision, OpenRouter, Vercel AI Gateway 중 하나"),
      field("ac2-dec-prov", "서비스", dprov),
      dgrid, dhost.node,
      el("div", { class: "ac2-row" }, sbtn("연결 시험 (저장된 설정으로 1회 호출)", test)), dtest.node);
    // the warning is the saved settings': hidden while other values are shown
    const psig = () => JSON.stringify([mode.value, prepAI.own(), prepAI.get(), dprov.value, durl.value, dmodel.value, dkey.value, dhost.mode(), dhost.plugins()]);
    let saves = 0;
    const pfirst = psig();
    let clean = pfirst, sending = null; // the values last read or saved, and the ones a save under way has sent
    const recheck = () => { if (prepUnset) prepUnset.hidden = psig() !== pfirst; };
    for (const x of [aiBox, jevBox]) for (const ev of ["input", "change"]) x.addEventListener(ev, recheck);
    const showModes = () => {
      aiBox.hidden = !["ai", "ai_jev"].includes(mode.value);
      jevBox.hidden = !["jev", "ai_jev"].includes(mode.value);
      warn.hidden = mode.value === "";
      recheck();
    };
    mode.addEventListener("change", showModes);
    // UI v2.2 전처리 파이프라인: the modes as cards with their diagram; a card
    // sets the select (the value saved), the select's change draws the cards
    const pipeline = el("div", { class: "ac2-choices", role: "group", "aria-label": "기억 고르기 방식" });
    const drawPipeline = () => {
      // the cards stand for the select, which only keeps the value
      mode.hidden = modeField.children[0].hidden = mode.options.length > 0;
      pipeline.replaceChildren(...Array.from(mode.options).map((o) => {
        const [shape, label, note, load, calls] = PIPELINE_CARD[o.value] || [0, o.textContent, "", 0, ""];
        return el("button", { type: "button", class: "ac2-choice", "aria-pressed": String(mode.value === o.value), on: { click: () => {
          mode.value = o.value;
          mode.dispatchEvent(new Event("change"));
        } } }, el("b", {}, label || o.textContent), pipelineDiagramSvg(shape), el("small", {}, note),
          el("span", { class: "ac2-load" }, ...[0, 1, 2].map((j) => el("i", { "data-on": String(j < load) })), el("small", { style: "margin-left:4px" }, calls)));
      }));
    };
    mode.addEventListener("change", drawPipeline);
    const modeField = field("ac2-prep-mode", "방식", mode,
          help("판정 모델: 관계없는 기억을 빼고 이어진 기억을 더해요(턴마다 판정 요청 평균 3~4개). 판정 모델은 Ollama(clef-2 등), TypeSafe Jev, Gemini Decision(Google AI Studio 키), OpenRouter(Gemini Decision 등), Vercel AI Gateway(Microsoft Decision, 실제 호환 미확인) 중 고를 수 있어요. AI: AI가 관계없는 줄을 빼요(턴마다 1회). AI + 판정 모델: 둘 다 관계없다고 한 줄만 빼요."),
          help("판정 모델은 지금 입력과 최근 대화 2턴을, AI는 요청에 든 최근 대화 전체를 읽고 판단해요."),
          help("넣는 기억은 저장된 원문 그대로예요. 실패하면 Go가 고른 그대로 넣고 응답은 막지 않아요."));
    drawPipeline();
    body.append(
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "전처리 파이프라인"), pipeline),
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "기억 고르기, Go가 고른 기억을 모델이 한 번 더 고릅니다"), modeField, warn, prepUnset),
      aiBox,
      jevBox,
      setHelp("서사 가이드와 입력 다듬기(출판사)는 설정의 ‘답 도와주기’에 있어요."),
      status.node,
      el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: save } }, "저장")));
    ddraw();
    syncDecisionKeyOrigin();
    showModes();
    clean = psig(); // as drawn
    setDirtyCheck(body, () => psig() !== (sending !== null ? sending : clean));
    if (done) status.show(done, true);
    return true;
  }

  // Status (9-3): every state and count is the backend's /status view; the
  // texts below only name its codes.
  const CHIP_TEXT = {
    done: "기억 정리 완료", generating: "기억 만드는 중", retrying: "실패한 기억 다시 시도 대기 중",
    embedding_failed: "임베딩 실패, 최근 순서로만 고르는 중", given_up: "다시 시도를 다 쓴 턴이 있어요, 채팅 → 지난 대화로 기억 만들기에서 다시 만들어요",
    no_critic: "평론가가 설정되지 않았어요", offline: "백엔드에 연결할 수 없어요", legacy: "백엔드 업데이트 필요",
  };
  const CHIP_COLOR = { legacy: "#C9822B", done: "#249674", generating: "#4B6ED1", retrying: "#C9822B", embedding_failed: "#B4233C", given_up: "#B4233C", no_critic: "#7A859B", offline: "#7A859B" };
  const ACTIVITY_TEXT = {
    injected: "기억을 넣음", made: "기억을 만듦", failed: "기억 만들기 실패", given_up: "다시 시도를 다 씀",
    index_failed: "기억 임베딩 실패", query_failed: "입력 임베딩 실패", rearmed: "평론가가 바뀌어 다시 시도하는 턴",
    memory_edited: "기억을 고침", memory_deleted: "기억을 지움", memory_held: "기억 고정/억제를 바꿈",
  };
  const VECTOR_TEXT = { off: "꺼짐 (키 없음)", ok: "정상", failing: "실패 중", unknown: "아직 호출 없음" };
  const WARNING_TEXT = { query_vector_off: "임베딩 꺼짐, 최근 순서", query_vector_failed: "임베딩 실패, 최근 순서", query_vector_ttl_skipped: "캐시 만료 임박, 임베딩 대기 시간 초과", recent_query_vector_failed: "직전 턴 질의 실패, 입력 유사도와 최근 순서", no_input_text: "입력 없음, 최근 순서", observe_timeout: "관찰 저장 시간 초과, 최근 순서" };
  const RECENT_QUERY_TEXT = { true: "사용", false: "사용 안 함" };
  // a memory request's steps as the backend measured them (1.1 A1); a step
  // under 0.1 s is left out, the order is the backend's
  const STAGE_TEXT = { observe: "관찰 반영", session: "채팅 읽기", embed: "입력 임베딩", body: "신체 상태", select: "기억 고르기", preprocess: "전처리", narrative: "출판사", other: "그 밖" };
  // how much of the request equals the previous one from the start (1.1 A2,
  // Go's comparison); none when there was nothing to compare
  function prefixText(p) {
    if (!p) return "비교 자료 없음(백엔드를 켠 뒤 첫 요청, 오래 쓰지 않은 채팅, 또는 이 기능 전 기록)";
    return "메시지 " + p.same + " / " + p.total + "개, " + p.same_chars + " / " + p.chars + "자 (직전 요청 " + p.prev_total + "개)";
  }
  function stageText(stages) {
    const parts = (stages || []).filter((s) => s.ms >= 100).map((s) => (STAGE_TEXT[s.name] || s.name) + " " + (s.ms / 1000).toFixed(1) + "초");
    return parts.length ? parts.join(", ") : null;
  }
  const SOURCE_TEXT = { saved: "설정 화면", flags: "실행 옵션", off: "꺼 둠", none: "없음" };
  function clock(at) {
    const d = new Date(at);
    return isNaN(d) ? "" : d.toLocaleTimeString();
  }
  // The chat now open on the host ("" when it cannot be read); the status is
  // asked for this chat.
  async function currentChatId() {
    return (await currentChat()).id;
  }
  // The chat the memories and worldline tabs show: the one chosen in the
  // chats tab, else the open chat. open is the open chat's id; isOpen
  // tells whether the chat shown is it.
  let viewChat = null; // { id, name } or null
  async function chatInView() {
    const open = await currentChat();
    const v = viewChat && viewChat.id ? viewChat : open;
    return { id: v.id, name: v.name || "", open: open.id, isOpen: !!v.id && v.id === open.id };
  }
  // chooses the chat the memories and worldline tabs show (null = the open chat)
  function showChat(chat) {
    viewChat = chat && chat.id ? { id: chat.id, name: chat.name || "" } : null;
  }
  // the open chat's id and the name the host shows for it
  // Coalesce callers in the same turn before starting the host lookup.
  // Once the lookup begins, a new caller must read afresh: even the same
  // slot may now hold a different chat, and an older RPC may be delayed.
  let currentChatRead = null;
  function currentChat() {
    if (!currentChatRead) currentChatRead = Promise.resolve().then(async () => {
      currentChatRead = null;
      try {
        let c = await coords();
        while (c.character_index !== undefined && c.chat_index !== undefined) {
          const chat = await api.getChatFromIndex(c.character_index, c.chat_index);
          const now = await coords();
          if (c.character_index === now.character_index && c.chat_index === now.chat_index) {
            return chat && chat.id != null ? { id: String(chat.id), name: String(chat.name || "") } : { id: "", name: "" };
          }
          c = now;
        }
      } catch (_) {}
      return { id: "", name: "" };
    });
    return currentChatRead;
  }
  function statusPath(chatId) {
    return "/v2/runtime" + (chatId ? "?chat_id=" + encodeURIComponent(chatId) : "");
  }
  function line(label, value) {
    return el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, label), el("span", {}, String(value)));
  }

  // Optional management projections load only when their existing section is opened.
  function viewDetails(title, path, render) {
    const note = msgBox(), content = el("div", { class: "ac2-field" });
    const box = el("details", { class: "ac2-box" }, el("summary", { class: "ac2-label" }, title), content, note.node);
    let reading = false;
    box.addEventListener("toggle", async () => {
      if (!box.open || reading) return;
      reading = true;
      try {
        const r = await bridge(path, { method: "GET" });
        if (!r.ok) return note.show(errText(r), false);
        note.clear();
        content.replaceChildren(...render(r.json));
      } finally { reading = false; }
    });
    return box;
  }
  const UPDATE_PATHS = { status: "/v2/recovery", check: "/v2/recovery/check", apply: "/v2/recovery/apply" };
  // the same three on a 1.x backend
  const LEGACY_UPDATE_PATHS = { status: "/update/status", check: "/update/check", apply: "/update/apply" };
  const LEGACY_BACKUP_TEXT = "2.x는 DB를 한 번 변환하고, 성공하면 자동 백업이 지워져요. 1.x로 돌아갈 방법은 직접 만든 복사본뿐이에요.";
  // a file size as a person reads it (decimal units, as a disk is sold)
  function formatBytes(n) {
    if (typeof n !== "number" || !Number.isFinite(n) || n < 0) return "크기 미확인";
    if (n < 1000) return n + " B";
    if (n < 999500) return Math.round(n / 1000) + " KB";
    if (n < 999950000) return (n / 1000000).toFixed(1) + " MB";
    return (n / 1000000000).toFixed(1) + " GB";
  }
  // Go's owner code of a leftover update file (packageupdate.InspectArtifacts)
  function artifactOwnerText(artifact) {
    const owner = artifact.owner || "", at = owner.indexOf(":");
    const kind = at < 0 ? owner : owner.slice(0, at), rest = at < 0 ? "" : owner.slice(at + 1);
    const text = owner === "abandoned:archive" ? "이전 업데이트 압축 파일"
      : owner === "abandoned:backups" ? "이전 업데이트 때 만든 백업"
      : owner === "abandoned:extracted" ? "압축을 푼 임시 파일"
      : owner === "download_cache" ? "내려받기 임시 파일"
      : kind === "abandoned" && rest ? "이전 버전(" + rest + ") 임시 파일"
      : kind === "journal" && rest ? "적용 기록(" + rest + ")"
      : kind === "pending" && rest ? "적용 대기(" + rest + ")"
      : kind === "version" && rest ? "이전 프로그램(" + rest + ")"
      : kind === "current" && rest ? "현재 프로그램(" + rest + ")"
      : owner || "임시 파일";
    return text + (artifact.active ? " (사용 중)" : "");
  }
  // o.legacy: the 1.x backend already found (probeLegacyBackend); o.inCard:
  // drawn in the home's upgrade card, which tells the backup itself
  async function updateTab(body, o) {
    let legacy = (o && o.legacy) || null;
    const box = el("section", { class: "ac2-box" });
    const actions = el("div", { class: "ac2-acts" });
    const note = msgBox();
    const states = { idle: "대기", ok: "확인 완료", accepted: "재시작 요청됨", pending_next_start: "다음 시작에 적용",
      applying: "적용 중", applied_pending_health: "재시작 확인 중", committed: "업데이트 완료", rolled_back: "이전 프로그램으로 복원됨" };
    let recovery = null;
    // the version "지금 업데이트" was offered for: apply asks for that one, so
    // a release published since the check is not installed unseen
    let checkedTarget = "";
    const keepTarget = (v) => { checkedTarget = v.update_available && v.apply_supported ? String(v.latest_version || v.target_version || "").trim() : ""; };
    // a 1.x backend's answer (GET /update/status, /update/check, POST
    // /update/apply). noUpdater: it is older than the in-app updater.
    const drawLegacy = (v, noUpdater) => {
      keepTarget(v);
      // what the update that installed this 1.x left behind is not this one's state
      const past = ["committed", "rolled_back"].includes(v.status) && /^[01]\./.test(v.target_version || "");
      const started = !past && ["accepted", "pending_next_start", "applying", "applied_pending_health", "committed"].includes(v.status);
      const ready = !!(v.update_available && v.apply_supported);
      const configured = !noUpdater && v.status !== "not_configured";
      const byHand = !started && !ready && (!configured || !!v.latest_version || v.apply_supported === false);
      box.replaceChildren(...nodes(el("h2", { class: "ac2-h2" }, "프로그램 업데이트"),
        v.status && configured ? line("상태", past ? states.idle : states[v.status] || v.status) : null,
        line("현재 버전", legacy.version),
        v.latest_version ? line("새 버전", v.latest_version) : null,
        v.target_version && !past ? line("적용 대상", v.target_version) : null,
        v.message ? el("div", { class: "ac2-help" }, v.message) : null,
        !ready && v.compatibility_reason ? line("바로 올릴 수 없는 이유", v.compatibility_reason) : null,
        started ? el("div", { class: "ac2-warn" }, "업데이트가 끝나면 백엔드를 한 번 끄고 시작 파일로 다시 켜 주세요. 이때 DB가 변환돼요. 기존 기억과 설정은 그대로 남아요.")
          : o && o.inCard ? null : el("div", { class: "ac2-warn" }, "먼저 data 폴더를 다른 곳에 복사해 두세요. " + LEGACY_BACKUP_TEXT + " 업데이트가 끝나면 백엔드를 한 번 끄고 시작 파일로 다시 켜 주세요."),
        byHand ? el("div", { class: "ac2-help" }, (noUpdater ? "이 버전(" + legacy.version + ")은 앱 안 업데이트를 지원하지 않아요. " : "여기서 바로 올릴 수 없으면 직접 올릴 수 있어요. ")
          + "백엔드를 끄고 data 폴더를 다른 곳에 복사해 둔 뒤, " + PLUGIN_VERSION + " ZIP을 받아 새 폴더에 풀어 주세요. 기존 기억을 옮기는 순서는 ZIP과 함께 받는 사용 안내에 있어요.") : null));
      actions.replaceChildren(...nodes(configured && !started ? sbtn("업데이트 확인", () => run("check")) : null,
        sbtn("상태 새로고침", () => run("status")),
        configured && !started && ready ? sbtn("지금 업데이트", () => run("apply"), "ac2-primary") : null));
    };
    // what earlier updates left on the disk (Go's list); stays open over a
    // redraw once opened
    let artifactFold = null;
    const cleanArtifact = (artifact) => bridge("/v2/recovery/cleanup", { method: "POST", body: JSON.stringify({ path: artifact.path }) });
    const artifactPanel = (artifacts, open) => {
      const bytes = (list) => formatBytes(list.reduce((sum, a) => sum + (Number(a.bytes) || 0), 0));
      // a backup (it can hold a copy of the DB) and an earlier program are no
      // temporary files: each is removed by its own press only
      const kept = (a) => /^(?:\.updates\/backups|versions)\//.test(a.path || "");
      const cleanable = artifacts.filter((a) => !a.active && !kept(a));
      const fold = el("details", { class: "ac2-fold" }, el("summary", {}, "예전 업데이트 임시 파일 " + artifacts.length + "개 (" + bytes(artifacts) + ")"),
        el("div", { class: "ac2-help" }, "예전 업데이트 때 내려받은 설치 ZIP 임시 파일이에요. 대화, 기억, 설정이 저장된 data 폴더와는 별개라서 정리해도 안전해요. 사용 중이거나 되돌리기에 필요한 파일은 지워지지 않아요."));
      if (artifacts.some((a) => !a.active && kept(a))) fold.append(el("div", { class: "ac2-help" }, "백업과 이전 프로그램 폴더는 임시 파일이 아니라서 한꺼번에 정리하지 않아요. 더 필요 없을 때만 하나씩 지워 주세요."));
      if (cleanable.length >= 2) {
        const bulkSlot = el("div");
        fold.append(sbtn("임시 파일 모두 정리", () => askHere(bulkSlot, "정리 가능한 임시 파일 " + cleanable.length + "개(" + bytes(cleanable) + ")를 한꺼번에 지울까요? 기억과 설정은 유지돼요.", "모두 정리", async () => {
          let r;
          for (const artifact of cleanable) {
            r = await cleanArtifact(artifact);
            if (!r.ok) break;
          }
          await run("status"); // the ones removed before a failure are gone too
          return r;
        })), bulkSlot);
      }
      for (const artifact of artifacts) {
        const slot = el("div");
        fold.append(line(artifact.path, artifactOwnerText(artifact) + ", " + formatBytes(artifact.bytes)), slot);
        if (!artifact.active) fold.append(sbtn("파일 정리", () => askHere(slot, kept(artifact)
          ? artifact.path + " 폴더를 지울까요? 지우면 이 폴더로는 되돌릴 수 없어요. 지금 쓰는 기억과 설정은 유지돼요."
          : artifact.path + " 파일을 지울까요? 기억과 설정은 유지돼요.", "정리", async () => {
          const r = await cleanArtifact(artifact);
          if (r.ok) await run("status");
          return r;
        }), kept(artifact) ? "ac2-danger" : ""));
      }
      fold.open = open;
      return fold;
    };
    const draw = (v) => {
      if (legacy) return drawLegacy(v);
      keepTarget(v);
      box.replaceChildren(el("h2", { class: "ac2-h2" }, "프로그램 업데이트"));
      actions.replaceChildren();
      const configured = v.status !== "not_configured";
      if (!configured) {
        box.append(el("div", { class: "ac2-help" }, v.message || "업데이트 위치가 설정되지 않았어요."));
      } else {
        if (v.status) box.append(line("상태", states[v.status] || v.status));
        if (v.current_version) box.append(line("현재 버전", v.current_version));
        if (v.latest_version) box.append(line("새 버전", v.latest_version));
        if (v.target_version) box.append(line("적용 대상", v.target_version));
        if (v.message) box.append(el("div", { class: "ac2-help" }, v.message));
      }
      if (recovery?.installed_version || recovery?.installed_version_reason) box.append(line("설치 버전", recovery.installed_version || (recovery.installed_version_reason === "manifest_unavailable" ? "설치 정보 없음" : recovery.installed_version_reason)));
      if (recovery?.running_version) box.append(line("실행 중인 버전", recovery.running_version));
      if (recovery?.installed_version && recovery?.running_version && recovery.installed_version !== recovery.running_version) box.append(el("div", { class: "ac2-warn" }, "설치된 버전과 실행 중인 버전이 달라요. 백엔드를 다시 시작하면 설치된 버전으로 실행돼요."));
      if (recovery?.database_version) box.append(line("DB 버전", recovery.database_version + (recovery.database_compatible === false ? " (지원하지 않음)" : recovery.database_compatible ? " (호환)" : "")));
      const missing = !v.selected_asset && (v.compatibility_reason || recovery?.missing_asset_reason);
      if (missing) box.append(line("받을 파일이 없는 이유", missing));
      if (recovery?.rollback_eligible != null) box.append(line("롤백 가능", recovery.rollback_eligible ? "예" : "아니요"));
      if (!configured) return;
      if (v.artifacts && v.artifacts.length) {
        artifactFold = artifactPanel(v.artifacts, !!(artifactFold && artifactFold.open));
        box.append(artifactFold);
      }
      actions.append(sbtn("업데이트 확인", () => run("check")), sbtn("상태 새로고침", () => run("status")));
      if (v.update_available && v.apply_supported) actions.append(sbtn("지금 업데이트", () => run("apply"), "ac2-primary"));
      box.append(el("div", { class: "ac2-help" }, "백엔드 프로그램을 바꾸고 다시 시작해요. RisuAI 플러그인은 새 파일을 다시 가져와 주세요."));
    };
    // kind: status, check or apply; asked: /version was just read for this
    // press, so a 404 is not looked into again
    const run = async (kind, asked) => {
      for (const b of actions.children) b.disabled = true;
      note.show(kind === "apply" ? "업데이트를 내려받고 확인하고 있어요." : "확인 중이에요.", true);
      // The Go request owns release lookup, download, verification and staging.
      // Like AC1, these two operations wait for its result without the short
      // observation timeout. A manual status refresh reads the restart result.
      // target: the backend a v2 apply is for; its fallback below goes to the same one
      const target = !legacy && kind === "apply" ? await conn() : undefined;
      const applyBody = JSON.stringify(checkedTarget ? { target_version: checkedTarget } : {});
      let res = await bridge((legacy ? LEGACY_UPDATE_PATHS : UPDATE_PATHS)[kind], kind === "apply" ? { method: "POST", body: applyBody, timeoutMs: 0 }
        : { method: "GET", ...(kind === "check" ? { timeoutMs: 0 } : {}) }, target);
      // 2.0.0 and 2.0.1 refuse every apply on the v2 route before starting it;
      // their /update/apply works. Only this refusal is sent there, once, and
      // not at all when the connection was changed while the first one ran.
      if (target && !res.ok && res.status === 500
        && (res.code === "update_ack_flush_unsupported" || (res.json && res.json.code === "update_ack_flush_unsupported"))) {
        const now = await conn();
        if (now.url !== target.url || now.token !== target.token) {
          for (const b of actions.children) b.disabled = false;
          return note.show("연결 설정이 바뀌어 업데이트를 중단했어요. 상태를 새로고침한 뒤 다시 시도해 주세요.", false);
        }
        res = await bridge(LEGACY_UPDATE_PATHS.apply, { method: "POST", body: applyBody, timeoutMs: 0 }, target);
      }
      // a route this backend does not have (a 404 with a code is the route's own
      // answer): the other version's backend, or a 1.x without the updater
      if (!res.ok && res.status === 404 && !res.code) {
        const found = asked ? legacy : await probeLegacyBackend(res, true);
        if (found && !legacy) { legacy = found; return run("status", true); }
        if (found) { legacy = found; drawLegacy({}, true); return note.clear(); }
        // /version answered and it is no 1.x any more: updated meanwhile
        if (legacy && legacySeen) { legacy = null; refreshChip(); return run("status", true); }
      }
      // started without its database, a 1.x answers the /v2 routes 503 as a 2.x
      // does: /version tells which; a 2.x keeps its own error below
      if (!legacy && !asked && isNoDatabase(res)) {
        const found = await probeLegacyBackend(res, true);
        if (found) { legacy = found; return run("status", true); }
      }
      for (const b of actions.children) b.disabled = false;
      // told in the plugin's words, not the backend's English message
      if (!res.ok && (res.code || (res.json && res.json.code)) === "update_target_changed") return note.show(ERR_TEXT.update_target_changed, false);
      if (!res.ok) return note.show((res.json && res.json.message) || errText(res), false);
      if (!legacy) {
        if (kind === "status") recovery = res.json;
        else if (kind === "check" && recovery) recovery = { ...recovery, missing_asset_reason: null };
      }
      let view = (kind === "status" && !legacy ? res.json.update : res.json) || {};
      // the release check does not list the files: the last status' list stays
      if (!legacy && kind === "check" && view.artifacts == null && recovery && recovery.update && Array.isArray(recovery.update.artifacts)) view = { ...view, artifacts: recovery.update.artifacts };
      draw(view);
      note.clear();
    };
    draw({});
    body.append(box, actions, note.node);
    await run("status", !!legacy);
  }

  // Go masks credential values in the combined report; everything else goes as
  // it is. Offline the plugin's own errors go as recorded. Offline the backend
  // cannot mask, so credential values are masked here the way Go does (keys,
  // tokens, passwords, DSN and URL credentials, the saved connection token);
  // everything else stays.
  function maskCredentials(text, token) {
    let t = String(text);
    if (token) for (const v of new Set([token, encodeURIComponent(token), encodeURI(token)])) t = t.split(v).join("[가림]");
    // a DSN: the password alone when it has no space or "@", else the whole
    // connection part (as Go)
    t = t.replace(/([^\s"':@]+):[^\s@]+@((?:tcp|unix)\([^)]*\))/g, "$1:[가림]@$2")
      .replace(/[^\s"':@/]+:(?!\s|\[가림\]@)(?:(?!\[가림\])[^\r\n@/])*@(?:tcp|unix)\([^)]*\)/g, "[접속 정보 가림]")
      .replace(/(IDENTIFIED\s+BY\s+['"])[^'"]*/gi, "$1[가림]");
    return t.replace(/(bearer\s+)[^\s"',;]+/gi, "$1[가림]")
      .replace(/((?:api[_ -]?key|access[_ -]?token|authorization|[a-z_]*password|passwd|secret|token)["']?\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s"',;&}]+)/gi, "$1[가림]")
      .replace(/(https?:\/\/)[^/\s:@]+:[^/\s@]+@/gi, "$1[접속 정보 가림]@")
      .replace(/(^|[^A-Za-z0-9])(?:ac2-(?:[a-z2-7]{6}-){3}[a-z2-7]{6}|sk-[A-Za-z0-9_-]{8,}|AIza[A-Za-z0-9_-]{20,})/g, "$1[접속 정보 가림]");
  }
  async function collectDiagnosticReport() {
    const c = await conn();
    let hostname = "";
    try { hostname = new URL(c.url).hostname; } catch (_) {}
    const plugin = { version: PLUGIN_VERSION, connection_hostname: maskCredentials(hostname, c.token), recent_errors: pluginErrors.slice(-40) };
    if (runtime && typeof runtime.platform === "string") plugin.host_type = runtime.platform;
    // getRuntimeInfo exposes the API version, not the host application's version.
    const res = await bridge("/diagnostics/report", { method: "POST", body: JSON.stringify({ plugin }) });
    if (res.ok) return res.json;
    const kind = ["connect_failed", "body_read_failed", "decode_failed", "http_error", "timeout"].includes(res.kind) ? res.kind : "report_unavailable";
    const code = typeof res.code === "string" && Object.prototype.hasOwnProperty.call(ERR_TEXT, res.code) ? res.code : "";
    const mask = (x) => maskCredentials(x, c.token);
    return { contract_version: "ac2.diagnostics.v1", generated_at: new Date().toISOString(), backend_report_available: false,
      plugin: { ...plugin, recent_errors: plugin.recent_errors.map((e) => ({ ...e, message: mask(e.message) })) },
      backend_report_error: mask([res.kind || kind, Number.isFinite(res.status) ? res.status : "", typeof res.code === "string" ? res.code : code, res.detail || (res.json && res.json.message) || ""].filter(Boolean).join(", ")) };
  }
  function diagnosticsBox() {
    const note = msgBox();
    const save = el("button", { class: "ac2-btn", on: { click: async () => {
      save.disabled = true;
      let url;
      try {
        const report = await collectDiagnosticReport();
        url = URL.createObjectURL(new Blob([JSON.stringify(report, null, 2)], { type: "application/json" }));
        const link = el("a", { href: url, download: "AC2-diagnostics-" + new Date().toISOString().replace(/[:.]/g, "-") + ".json" });
        document.body.append(link); link.click(); link.remove();
        note.show(report.backend_report_available === false ? "연결 실패 정보와 플러그인 정보를 저장했어요." : "진단 보고서를 저장했어요.", true);
      } catch (e) {
        recordPluginError(e);
        note.show("파일을 저장하지 못했어요. 다시 시도해 주세요.", false);
      } finally {
        if (url) URL.revokeObjectURL(url);
        save.disabled = false;
      }
    } } }, "진단 보고서 저장");
    return el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "진단 보고서"), el("div", { class: "ac2-row" }, save),
      el("div", { class: "ac2-help" }, "오류 원문과 로그가 그대로 들어 있어요(대화/기억 내용이 섞일 수 있어요). API 키와 접속 토큰 값만 가려요. 다른 사람에게 보내기 전에 한 번 확인해 주세요."), note.node);
  }

  // UI v2.2 dashboard cards, all read from the one /v2/runtime answer: Go's
  // five delivery stages and what is left over, the processes' memory against
  // the 1,024 MiB product target, the cache monitor, and turns waiting or failed.
  const TIMING_TEXT = { observation: "관찰", retrieval: "고르기", preprocessing: "전처리", narrative: "서사 가이드", delivery: "주입" };
  // the floating HUD's five-column strip has about 50px per cell, so it uses
  // short labels and shows long times in seconds
  const HUD_TIMING_TEXT = { observation: "관찰", retrieval: "고르기", preprocessing: "전처리", narrative: "서사", delivery: "주입" };
  const hudStageTime = (ms) => { if (typeof ms !== "number" || !Number.isFinite(ms) || ms < 0) return "-"; const n = Math.round(ms); return n >= 10000 ? (n / 1000).toFixed(1) + "s" : n + "ms"; };
  const RAM_TARGET_BYTES = 1073741824; // 1,024 MiB
  const USAGE_STATUS_TEXT = { off: "꺼짐", unavailable: "이 요청의 기록 없음", unreported: "응답에 사용량 없음 (0과 다름)", unattributed: "측정됨 (어느 요청인지 확인 못 함)", attributed: "측정됨 (직전 응답)" };
  function dashboardWaiting(hud) {
    return (hud?.turns || []).filter((x) => x && (x.stages || []).some((s) => s && s.key === "generation" && (s.state === "waiting" || s.state === "running"))).length;
  }
  // one /v2/runtime answer with every part the dashboard reads in place: a
  // part Go leaves out or sends as null is empty here, and an empty row is
  // dropped, so no card has to check for it
  function runtimeView(reply) {
    if (!reply || !reply.ok) return reply;
    const list = (x) => (Array.isArray(x) ? x.filter((y) => y !== null && y !== undefined) : []);
    const j = reply.json || {}, v = j.status || {}, g = v.generation || {}, hud = j.hud || {}, inj = v.injection;
    return { ...reply, json: { ...j,
      status: { ...v, generation: { ...g, critic: g.critic || {}, chat: g.chat || {} }, embedding: v.embedding || {}, activity: list(v.activity),
        injection: inj ? { ...inj, stages: list(inj.stages), items: inj.items ?? 0, chars: inj.chars ?? 0, chars_max: inj.chars_max ?? 0, secret_chars: inj.secret_chars ?? 0, secret_max: inj.secret_max ?? 0 } : null },
      hud: { ...hud, turns: list(hud.turns), failures: list(hud.failures) },
      memory: j.memory ? { ...j.memory, processes: list(j.memory.processes) } : null,
      delivery_timing: j.delivery_timing ? { ...j.delivery_timing, stages: list(j.delivery_timing.stages) } : null } };
  }
  // UI v2.2 dashboard. Each step's time is read from Go: its delivery timing
  // stages, and the input embedding from the injection's own stages. 고르기
  // shows its time without the embedding (that has its own step), so the
  // steps drawn add up to Go's total. 서사 가이드 is a step of its own, shown
  // only when it ran; steps are chosen by key so showing it never moves the choice.
  const FLOW_STEPS = [["관찰", "eye", "observation"], ["임베딩", "embed", "embed"], ["고르기", "filter", "retrieval"], ["전처리", "models", "preprocessing"], ["서사 가이드", "file", "narrative"], ["주입", "turn", "delivery"]];
  // the step the user picked, kept across polls and redraws; null until then,
  // while the slowest step that ran is shown
  let dashStage = null;
  const flowSlowest = (j) => {
    let key = "delivery", most = 0;
    for (const [, , k] of FLOW_STEPS) {
      if ((k === "narrative" && !flowNarrativeActive(j)) || (k === "preprocessing" && flowPreprocessOff(j))) continue;
      const ms = flowMs(j, k);
      if (ms > most) { most = ms; key = k; }
    }
    return key;
  };
  const dashOpen = {};
  function flowMs(j, key) {
    const raw = (j.status && j.status.injection && j.status.injection.stages) || [];
    const rawMs = (name) => { const s = raw.find((x) => x && x.name === name); return s && typeof s.ms === "number" ? s.ms : null; };
    const timed = (k) => { const s = ((j.delivery_timing && j.delivery_timing.stages) || []).find((x) => x && x.key === k); return s && s.elapsed_ms != null ? s.elapsed_ms : null; };
    if (key === "embed") return rawMs("embed");
    if (key === "retrieval") {
      const body = rawMs("body"), select = rawMs("select");
      if (body != null || select != null) return (body || 0) + (select || 0);
      const r = timed("retrieval"), e = rawMs("embed");
      return typeof r === "number" && typeof e === "number" ? Math.max(0, r - e) : r;
    }
    return timed(key);
  }
  // shown only from Go's narrative record: Go times the settings read even
  // when narrative support is off, so a time alone never makes the step
  function flowNarrativeActive(j) {
    const n = j.status && j.status.injection && j.status.injection.narrative;
    return Boolean(n && (n.level || n.input || n.guide || n.input_result || n.ai_calls > 0));
  }
  // preprocessing is off when Go's record has no preprocess run: Go still
  // times its settings read then, so a time alone never means it ran
  function flowPreprocessOff(j) { return Boolean(j && j.status && j.status.injection && !j.status.injection.preprocess); }
  function flowNarrativeLabel(j) {
    const n = j.status && j.status.injection && j.status.injection.narrative;
    const hasGuide = Boolean(n && (n.level || n.guide));
    const hasInput = Boolean(n && (n.input || n.input_result));
    if (hasGuide && hasInput) return "서사 지원";
    if (hasInput) return "입력 개선";
    return "서사 가이드";
  }
  // what the guide and the input improvement did, in narrLine's words
  // (NARR_TEXT, GUIDE_TEXT); a success is said only when Go recorded it
  // two calls that both ran have a time each; one call's time is the step's own
  function flowNarrativeBoth(n) { return Boolean(n && (n.level || n.guide) && (n.input || n.input_result) && n.guide_ms > 0 && n.input_ms > 0); }
  function flowNarrativeText(n) {
    const hasGuide = Boolean(n && (n.level || n.guide));
    const hasInput = Boolean(n && (n.input || n.input_result));
    if (!hasGuide && !hasInput) return "서사 지원을 실행하지 않았어요.";
    const both = flowNarrativeBoth(n);
    const gms = both ? " (" + hudStageTime(n.guide_ms) + ")" : "", ims = both ? " (" + hudStageTime(n.input_ms) + ")" : "";
    const parts = [];
    if (hasGuide) {
      if (n.guide === "made") parts.push("서사 가이드(" + (GUIDE_TEXT[n.level] || n.level || "기본") + ") " + (n.kept || 0) + "개를 만들었어요" + gms);
      else if (n.guide === "nothing_kept") parts.push("서사 가이드에서 근거 있는 항목이 없어 넣지 않았어요" + gms);
      else if (n.guide === "nothing_to_guide") parts.push("서사 가이드를 만들 일반 기억이 없어 건너뛰었어요");
      else if (n.guide) parts.push("서사 가이드: " + (NARR_TEXT[n.guide] || n.guide) + gms);
      else parts.push("서사 가이드를 실행하지 않았어요");
    }
    if (hasInput) {
      if (n.input_result === "changed") parts.push((n.input === "blend" ? "입력에 기억을 녹였어요" : "입력을 다듬었어요") + ims);
      else if (n.input_result === "unchanged") parts.push("입력은 원문 그대로 유지했어요" + ims);
      else if (n.input_result) parts.push("입력 개선: " + (NARR_TEXT[n.input_result] || n.input_result) + ims);
      else parts.push("입력 개선을 실행하지 않았어요");
    }
    return parts.join(", ") + "." + (both ? " 두 호출은 동시에 실행됐어요." : "");
  }
  function flowSummary(j, key) {
    const v = j.status || {}, inj = v.injection, t = j.delivery_timing;
    if (!inj && !t) return "이 채팅에서 백엔드가 켜진 뒤 아직 기억을 넣은 요청이 없어요.";
    const ms = flowMs(j, key);
    const took = ms == null ? "" : " " + hudStageTime(ms) + " 걸렸어요.";
    if (key === "observation") return (inj ? clock(inj.at) + " 요청에서 " : "") + "채팅 원문 관찰을 반영했어요." + took;
    if (key === "embed") {
      const e = v.embedding || {};
      return "입력 임베딩 " + (VECTOR_TEXT[e.state] || e.state || "미확인") + (e.model ? ", " + e.model : "") + "." + took;
    }
    if (key === "retrieval") return inj ? "기억 " + (inj.items ?? 0) + "개를 골랐어요. 일반 " + (inj.chars ?? 0) + " / " + (inj.chars_max ?? 0) + "자, 비밀 " + (inj.secret_chars ?? 0) + " / " + (inj.secret_max ?? 0) + "자." + (inj.warning ? " " + (WARNING_TEXT[inj.warning] || inj.warning) + "." : "") + took : "고르기 기록이 없어요." + took;
    if (key === "preprocessing") {
      // Go's own record of the run (HUD_PREP, HUD_PREP_FALLBACK words)
      const p = inj && inj.preprocess;
      if (ms == null || flowPreprocessOff(j)) return "전처리 없이 Go가 고른 그대로 넣었어요.";
      if (p && p.ran === "go") return "전처리(" + (HUD_PREP[p.mode] || p.mode || "기본") + "): " + (HUD_PREP_FALLBACK[p.fallback] || p.fallback || "Go 기본으로 유지") + "." + took;
      if (p) return "Go가 고른 후보를 전처리(" + (HUD_PREP[p.ran] || p.ran) + ")했어요." + took;
      return "Go가 고른 후보를 전처리했어요." + took;
    }
    if (key === "narrative") return flowNarrativeText(inj && inj.narrative) + (flowNarrativeBoth(inj && inj.narrative) ? "" : took);
    // a hidden narrative step and a disabled preprocessing step still took
    // Go's settings read; it goes in the remainder so the tiles add up to the total
    const hiddenMs = (!flowNarrativeActive(j) ? (flowMs(j, "narrative") || 0) : 0) + (flowPreprocessOff(j) ? (flowMs(j, "preprocessing") || 0) : 0);
    const residual = (t && typeof t.residual_ms === "number" ? t.residual_ms : 0) + hiddenMs;
    return (inj ? "기억 " + (inj.items ?? 0) + "개를 요청에 넣었어요." : "요청에 넣었어요.") + took + (residual !== 0 ? " 나머지 " + residual + "ms (꺼진 단계 확인과 반올림 차이 포함)." : "");
  }
  // a folded section of the dashboard; open or shut stays across redraws
  function dashFold(key, title, ...kids) {
    const d = el("details", { class: "ac2-box ac2-fold" }, el("summary", {}, title), ...kids);
    if (dashOpen[key]) d.open = true;
    d.addEventListener("toggle", () => { dashOpen[key] = d.open; });
    return d;
  }
  function dashboardKpis(json, bind) {
    const v = json.status || {}, g = v.generation || {}, hud = json.hud || {};
    const kpi = (title, big, sub, chart, act) => el("section", { class: "ac2-kpi" }, el("div", {}, el("h3", {}, title), big, sub, act ? el("div", {}, act) : null), chart);
    const big = (text, tone, ...more) => el("div", { class: "ac2-big" + (tone ? " ac2-t-" + tone : "") }, text, ...more);
    // 1. connection, and the processes' RAM against the 1,024 MiB target (patched in place)
    const ramOf = (j) => j.memory && j.memory.combined_working_set_bytes;
    const k1 = kpi("연결 상태", big("정상", "ok"),
      bind(el("small", {}), (n, j) => { const b = ramOf(j); n.textContent = b == null ? "RAM 미측정" : "RAM " + Math.round(b / 1048576) + " MiB / 1,024 MiB"; }),
      bind(ringSvg(0, "ok"), (n, j) => { const b = ramOf(j); const p = b == null ? 0 : 100 * b / RAM_TARGET_BYTES; ringSet(n, p, p > 85 ? "warn" : "ok"); }));
    // 2. this chat's memory generation
    const c = v.chat ? g.chat || {} : null;
    const failures = (hud.failures || []).filter(Boolean), waiting = dashboardWaiting(hud);
    // Go's chip and the failed turns come first: 최신 is said only when none of them stands
    const toChats = () => screenGo && screenGo("chats");
    const [gBig, gTone, gSub, gLabel, gGo] = v.chip === "no_critic" ? ["평론가 필요", "warn", "기억을 만들 평론가 모델을 설정해 주세요", "설정하기", goModels]
      : v.chip === "embedding_failed" ? ["임베딩 실패", "bad", "최근 순서로만 기억을 고르는 중이에요", "확인하기", goModels]
      : c && c.given_up > 0 ? [c.given_up + "턴 실패", "warn", "채팅의 지난 대화로 기억 만들기에서 다시 만들어요", "다시 만들기", toChats]
      // the state Go tells holds also when this chat's own count is 0 or missing
      : v.chip === "given_up" ? ["확인 필요", "warn", "실패한 턴이 있는 채팅을 확인해 주세요", "채팅 보기", toChats]
      : !c ? ["채팅 없음", "mute", "열린 채팅을 읽지 못했어요"]
      : c.running || c.waiting ? ["만드는 중", "acc", "백엔드가 이 채팅의 기억을 만들고 있어요"]
      : c.retry_waiting ? ["다시 시도 대기", "warn", "실패한 턴을 곧 다시 만들어요"]
      : failures.length ? ["오류 " + failures.length + "건", "warn", "실패한 턴을 확인해 주세요", "채팅 보기", toChats]
      : ["최신", "ok", "실패한 턴 없음"];
    const k2 = kpi("기억 반영", big(gBig, gTone), el("small", {}, gSub + ", 이번 실행 " + (g.made || 0) + "턴 만듦"), ringSvg(c ? 100 : 0, gTone), gLabel ? sbtn(gLabel, () => gGo()) : null);
    // 3. the measured cache hit (the opt-in monitor; off by default)
    const L = cacheMon.latest, recent = cacheMon.recent || [];
    const k3 = !cacheMon.on ? kpi("실측 캐시 적중", big("꺼짐", "mute"), el("small", {}, "분량과 자리에서 켜요"), sparkSvg([], true))
      : L && L.measured ? kpi("실측 캐시 적중", big(cachePct(L.pct) + "%", L.pct >= 70 ? "ok" : L.pct >= 30 ? "warn" : "bad"), el("small", {}, "마지막 응답 실측, 막대는 최근 " + Math.min(12, recent.length) + "회"), sparkSvg(recent))
      : kpi("실측 캐시 적중", big("측정 전", "mute"), el("small", {}, cacheMonSummary().latest), sparkSvg(recent, !recent.length));
    // 4. turns waiting and failed
    const k4 = kpi("대기 및 오류", big((waiting + failures.length) + "건", "", el("i", { class: "ac2-sdot", "data-tone": failures.length ? "bad" : waiting ? "acc" : "ok", "aria-hidden": "true" })),
      el("small", { style: "display:flex;gap:12px" }, el("span", {}, "대기 " + waiting), el("span", {}, "오류 " + failures.length)), null);
    return el("div", { class: "ac2-kpis" }, k1, k2, k3, k4);
  }
  function dashboardFlow(json, bind) {
    let last = json;
    // the exact ms stays in the title of a time shown in seconds
    const showTime = (n, ms, words) => { n.textContent = words; if (ms == null) n.removeAttribute("title"); else n.setAttribute("title", ms + "ms"); };
    const total = bind(el("b", { class: "ac2-t-acc ac2-num" }), (n, j) => {
      const ms = j.delivery_timing ? j.delivery_timing.total_ms : null;
      showTime(n, ms, ms != null ? "총 " + hudStageTime(ms) : "대기 중");
    });
    const text = el("span", {});
    const steps = [];
    const mark = () => {
      const key = dashStage || flowSlowest(last);
      steps.forEach(([k, b]) => { b.classList.toggle("ac2-chosen", k === key); b.setAttribute("aria-pressed", String(k === key)); });
      text.textContent = flowSummary(last, key);
    };
    const choose = (key) => { dashStage = key; mark(); };
    // every step and arrow made once; a poll updates them in place
    const row = el("div", { class: "ac2-flow" });
    FLOW_STEPS.forEach(([name, icon, key], i) => {
      const value = el("b", { class: "ac2-num" });
      const bar = el("i");
      const label = el("span", {}, name);
      const arrow = i ? iconSvg("arrow") : null;
      const b = el("button", { type: "button", class: "ac2-step", "aria-pressed": "false", on: { click: () => choose(key) } },
        el("span", { class: "ac2-step-name" }, iconSvg(icon), label), value, el("div", { class: "ac2-meter", "aria-hidden": "true" }, bar));
      if (arrow) row.append(arrow);
      row.append(b);
      steps.push([key, b]);
      bind(b, (node, j) => {
        let shownName = name;
        if (key === "narrative") {
          const on = flowNarrativeActive(j);
          shownName = flowNarrativeLabel(j);
          label.textContent = shownName;
          node.hidden = !on;
          if (on) arrow.removeAttribute("hidden"); else arrow.setAttribute("hidden", "hidden");
          if (!on && dashStage === "narrative") dashStage = null; // a hidden step is never the chosen one: back to the slowest that ran
        }
        const ms = flowMs(j, key), t = j.delivery_timing, tot = t && t.total_ms;
        const none = !t && !(j.status && j.status.injection);
        // preprocessing off (Go's record has no run) shows 꺼짐 whatever its settings read took
        const off = ms == null || (key === "preprocessing" && flowPreprocessOff(j));
        showTime(value, none || off ? null : ms, none ? "-" : off ? (key === "preprocessing" ? "꺼짐" : "미측정") : hudStageTime(ms));
        node.classList.toggle("ac2-off", off);
        const pct = tot > 0 && !off ? Math.min(100, Math.round(100 * ms / tot)) : 0;
        bar.setAttribute("style", "width:" + pct + "%");
        node.setAttribute("title", shownName + (!none && off && key === "preprocessing" ? " 꺼짐" : !off && tot > 0 ? " " + pct + "%" : ""));
      });
    });
    bind(text, (node, j) => { last = j; mark(); }); // after the steps, so a hidden one is already left
    return el("section", { class: "ac2-card2" },
      el("div", { class: "ac2-cardhead" }, el("h2", {}, "이번 턴 처리 흐름"), total),
      row,
      el("div", { class: "ac2-summary" }, text));
  }
  const ACT_TILE = { injected: ["turn", "acc"], made: ["memories", "ok"], failed: ["pulse", "sec"], given_up: ["pulse", "sec"], index_failed: ["embed", "warn"], query_failed: ["embed", "warn"],
    rearmed: ["refresh", "warn"], memory_edited: ["memories", "acc"], memory_deleted: ["memories", "sec"], memory_held: ["lock", "acc"] };
  function dashboardActivity(list) {
    const row = (a) => {
      const [icon, tone] = ACT_TILE[a.kind] || ["pulse", ""];
      const meta = [a.turn ? a.turn + "턴" : "", a.kind === "rearmed" && a.detail ? a.detail + "개" : "", a.chat ? "채팅 " + a.chat.slice(0, 8) : "", a.detail && a.kind !== "rearmed" ? WARNING_TEXT[a.detail] || a.detail : ""].filter(Boolean).join(", ");
      return el("div", { class: "ac2-actrow" }, el("span", { class: "ac2-tile", "data-tone": tone }, iconSvg(icon)),
        el("div", { class: "ac2-main" }, el("b", {}, ACTIVITY_TEXT[a.kind] || a.kind), meta ? el("small", { style: "margin-left:6px" }, meta) : null), el("time", {}, clock(a.at)));
    };
    const shown = list.slice(0, 6), rest = list.slice(6);
    return el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "최근 활동")),
      ...(shown.length ? shown.map(row) : [el("div", { class: "ac2-help" }, "백엔드가 켜진 뒤 아직 활동이 없어요.")]),
      rest.length ? dashFold("activity", "지난 활동 " + rest.length + "개 더 (백엔드는 최근 20개만 둬요)", ...rest.map(row)) : null);
  }
  // 기억 구성: the open chat's counts as the chats list gives them (read once,
  // kept 15s for the connection it was read from)
  let compCache = null;
  // onChats: told the chats list once it is read
  function dashboardComposition(chatId, onChats) {
    const total = el("b", {});
    const body = el("div", { style: "display:flex;flex-direction:column" }, el("div", { class: "ac2-help" }, "읽는 중..."));
    const jump = (kind) => { memoryKind = kind; memorySub = "list"; memKindV3 = KIND_V3[kind] ? kind : ""; memViewV3 = "stream"; showChat(null); if (screenGo) screenGo("memories"); };
    const draw = (c) => {
      if (!c) { total.textContent = ""; body.replaceChildren(el("div", { class: "ac2-help" }, chatId ? "이 채팅의 기억 기록이 아직 없어요." : "열린 채팅을 읽지 못했어요.")); return; }
      const m = c.memories || {};
      const parts = [["사건", "event", "var(--acc)"], ["사실", "fact", "var(--ok)"], ["주관", "view", "var(--warn)"]];
      const all = m.total != null ? m.total : (m.event || 0) + (m.fact || 0) + (m.view || 0);
      total.textContent = "전체 " + all + "건";
      body.replaceChildren(
        el("div", { class: "ac2-stack", role: "img", "aria-label": parts.map(([l, k]) => l + " " + (m[k] || 0) + "건").join(", ") },
          ...parts.filter(([, k]) => m[k] > 0).map(([, k, col]) => el("i", { style: "flex:" + m[k] + " 1 0;background:" + col }))),
        ...parts.map(([l, k, col]) => el("button", { type: "button", class: "ac2-comprow", on: { click: () => jump(k) } },
          el("span", {}, el("i", { class: "ac2-key", style: "background:" + col }), l), el("span", {}, el("b", {}, String(m[k] || 0)), iconSvg("next")))),
        el("button", { type: "button", class: "ac2-comprow", title: "비밀은 사건, 사실, 주관 기억에 붙는 속성이라 전체 건수에 한 번만 들어가요.", on: { click: () => jump("") } },
          el("span", {}, el("span", { style: "display:inline-flex;color:var(--vio)" }, iconSvg("lock")), "비밀"),
          el("span", {}, el("b", {}, Number.isInteger(c.secret_count) ? String(c.secret_count) : "-"), iconSvg("next"))));
    };
    (async () => {
      if (!chatId) return draw(null);
      // another address or token is another archive: its list is read anew
      const c = await conn(), from = JSON.stringify([c.url, c.token]);
      let list = compCache && compCache.from === from && Date.now() - compCache.at < 15000 ? compCache : null;
      if (!list) {
        const r = await bridge("/v2/chats", { method: "GET" });
        if (!r.ok) { body.replaceChildren(el("div", { class: "ac2-help" }, errText(r))); return; }
        const j = r.json || {}, told = Array.isArray(j.chats);
        const chats = told ? j.chats.filter(Boolean) : [];
        // whether the list holds every chat (Go tells the total beside it);
        // an answer without a list says nothing about there being none
        list = { at: Date.now(), from, chats, whole: told && (j.total == null || j.total <= chats.length) };
        if (told) compCache = list;
      }
      draw(list.chats.find((x) => x.chat_id === chatId) || null);
      if (onChats) onChats(list.chats, list.whole);
    })().catch(recordPluginError);
    return el("section", { class: "ac2-card2 ac2-comp" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "기억 구성"), total), body);
  }
  function dashboardCards(json, chatId, again, bind) {
    const out = {};
    const mem = json.memory, hud = json.hud || {};
    const value = (tagName, attrs, read) => bind(el(tagName, attrs), (node, current) => { node.textContent = read(current); });
    const mib = (n) => (n == null ? "미측정" : (n / 1048576).toFixed(1) + " MiB");
    const ramBar = el("i");
    const ramMeter = bind(el("div", { class: "ac2-meter", role: "img" }, ramBar), (node, j) => {
      const combined = j.memory?.combined_working_set_bytes;
      const pct = combined != null ? Math.min(100, Math.round(100 * combined / RAM_TARGET_BYTES)) : 0;
      node.setAttribute("aria-label", "RAM " + (combined != null ? pct + "%" : "미측정"));
      ramBar.setAttribute("style", "width:" + pct + "%");
      ramBar.setAttribute("data-tone", pct >= 90 ? "warn" : "");
    });
    out.ram = el("div", { class: "ac2-field" },
      el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "합산 작업 메모리"), value("b", { class: "ac2-num" }, (j) => { const n = j.memory?.combined_working_set_bytes; return mib(n) + (n != null ? " / 1,024 MiB" : ""); })),
      ramMeter,
      el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "합산 Private 메모리"), value("span", { class: "ac2-num" }, (j) => mib(j.memory?.combined_private_bytes))),
      ...((mem && mem.processes) || []).map((p, i) => el("div", { class: "ac2-kv" },
        el("span", { class: "ac2-help" }, (p.role || p.name) + (p.pid ? " (PID " + p.pid + ")" : "")),
        value("span", {}, (j) => { const now = j.memory?.processes?.[i]; return mib(now?.working_set_bytes) + ", Private " + mib(now?.private_bytes); }))));
    // the cache: the monitor's measured numbers (off by default) apart from
    // the guard's placement estimate; an estimate never claims a cache hit
    const guard = cacheGuardFor(chatId);
    const est = guard && cacheGuardText(guard);
    const mon = cacheMonSummary();
    const costLines = (title, cost) => cacheCostText(cost).map((l, i) => el("div", { class: "ac2-help" }, i ? l : title + ": " + l));
    out.cache = el("div", { class: "ac2-field" },
      line(CACHE_MEASURE_TITLE, cacheMon.on ? mon.latest : "꺼짐 (기본값, 분량과 자리에서 켜요)"),
      ...(cacheMon.on ? mon.lines.slice(1).map((l) => el("div", { class: "ac2-help" }, l)) : []),
      mon.alert && cacheMon.on ? el("div", { class: "ac2-warn" }, mon.alert) : null,
      line(CACHE_ESTIMATE_TITLE, est ? est.label : "아직 없음"),
      guard && (guard.reasons || []).includes("pocketrisu_system_hoisted") ? el("div", { class: "ac2-warn" }, CACHE_REASON.pocketrisu_system_hoisted) : null,
      ...costLines(CACHE_COST_TITLE, guard && guard.cache_cost),
      ...costLines("기억 만들기 모델 (이 채팅 누적)", json.critic_cache && json.critic_cache.cost),
      // the memory maker's own cache, of a backend that tells it
      json.critic_cache_read_tokens > 0 || json.critic_cache_write_tokens > 0 ? value("div", { class: "ac2-help" }, (j) => {
        const n = (v) => (Number(v) || 0).toLocaleString("en-US");
        // a provider's own input count may leave the cached tokens out: only
        // the backend's total is the whole
        const cost = j.critic_cache?.cost, total = cost?.total_input_tokens;
        // a read count that one of the jobs did not tell is no 0
        const readMissing = !!j.critic_cache_read_missing || !!cost && cost.cached_input_tokens == null;
        return "기억 만들기 캐시 (이 채팅): " + (readMissing ? "읽음 미제공" : "읽음 " + n(j.critic_cache_read_tokens)) + ", 씀 " + n(j.critic_cache_write_tokens) + (total != null ? " / 전체 입력 " + n(total) : "") + " 토큰";
      }) : null,
      el("div", { class: "ac2-help" }, "위치 안전도는 기억을 넣은 자리만 본 예상치예요. 캐시가 실제로 적용됐는지는 위의 실제 적중률 숫자로 확인하세요."));
    // turns waiting and failed, with Go's retry where Go offers one
    const failures = hud.failures || [];
    const waiting = dashboardWaiting(hud);
    const note = msgBox();
    const rows = failures.slice(0, 5).map((f) => el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
      el("div", { class: "ac2-main" }, el("div", { class: "ac2-label" }, hudTurnLabel(f) + " 기억 만들기 " + (HUD_STATE[f.state] || f.state)),
        f.detail ? el("div", { class: "ac2-meta" }, WARNING_TEXT[f.detail] || f.detail) : null),
      f.retry ? sbtn("다시 시도", async () => {
        const r = await bridge("/v2/runtime/retry", { method: "POST", body: JSON.stringify({ chat_id: chatId, turn: f.turn }) });
        if (!r.ok) return note.show(errText(r), false);
        note.show("다시 시도를 요청했어요.", true);
        refreshChip();
        if (again) await again();
      }) : null)));
    // shown at the top only while a turn failed
    out.fail = failures.length ? el("section", { class: "ac2-box", style: "border-color:var(--bad)" },
      el("div", { class: "ac2-msg ac2-err" }, "기억 만들기에 실패한 턴이 있어요, 오류 " + failures.length + "건" + (waiting ? ", 대기 " + waiting + "건" : "")),
      rows.length ? el("div", { class: "ac2-list" }, ...rows) : null, note.node) : null;
    return out;
  }
  let dashboardRuntime = null;
  // 처음 시작하기: the four first steps, each with what Go's answers say of it
  // (status null: the backend did not answer, so the later steps are not
  // known). hide closes it for this session.
  let startHidden = false;
  function startCard(status, hide) {
    const critic = status && status.chip !== "no_critic" && !!(status.generation && status.generation.critic && status.generation.critic.provider);
    const embed = status && status.embedding ? status.embedding.state : null;
    const DONE = ["완료", "ok"], NEED = ["필요", "warn"], LATER = ["확인 전", ""], OPTION = ["선택", ""];
    const toSystem = () => screenGo && screenGo("system"), toChats = () => screenGo && screenGo("chats");
    const steps = [
      [status ? DONE : NEED, "백엔드 연결", "주소와 토큰을 넣어 연결해요.", "연결 및 시스템", toSystem],
      [!status ? LATER : critic ? DONE : NEED, "평론가 모델 설정 (필수)", "대화를 읽고 기억을 만드는 모델이에요.", "모델 연결", goModels],
      [!status || !embed ? LATER : embed === "off" ? OPTION : embed === "failing" ? NEED : DONE, "임베딩 모델 설정 (선택)", "없어도 최근 순서로 동작해요.", "모델 연결", goModels],
      [status ? OPTION : LATER, "지난 대화로 기억 만들기 (선택)", "이미 나눈 대화가 있으면 기억으로 만들어요.", "채팅", toChats]];
    return el("section", { class: "ac2-card2", "aria-label": "처음 시작하기" },
      el("div", { class: "ac2-cardhead" }, el("h2", {}, "처음 시작하기"), hide ? sbtn("닫기", hide) : null),
      ...steps.map(([[state, tone], name, note, to, go], i) => el("div", { class: "ac2-start-step" },
        el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, (i + 1) + ". " + name), el("div", { class: "ac2-help" }, note)),
        tag(state, tone), sbtn(to, () => go()))));
  }
  async function statusTab(body) {
    const statusChat = await currentChatId();
    const res = runtimeView(await bridge(statusPath(statusChat), { method: "GET" }));
    const status = el("div", { class: "ac2-section" });
    const maintenance = el("div");
    const keyOf = (reply) => {
      const json = reply.json;
      // status.injection is patched in place (flow and last-injection box)
      const structure = reply.ok ? { ...reply, json: { ...json, status: json.status ? { ...json.status, injection: null } : null,
        hud: { failures: json.hud?.failures || [], waiting: dashboardWaiting(json.hud) },
        memory: json.memory ? (json.memory.processes || []).map(({ role, name, pid }) => [role, name, pid]) : null,
        delivery_timing: json.delivery_timing ? (json.delivery_timing.stages || []).map((s) => s.key) : null } } : reply;
      return JSON.stringify([structure, injectFailure, observeFailureView(json?.status?.observation), cacheGuardFor(statusChat), cacheMon.on ? cacheMonSummary() : null]);
    };
    let previous = keyOf(res), patch = null, latest = res, revision = 0;
    const update = async (chat, reply, manual = false) => {
      if (!status.isConnected || (!manual && !settingsShown) || chat !== statusChat) return;
      reply = runtimeView(reply);
      const key = keyOf(reply);
      latest = reply;
      if (!manual && key === previous) {
        if (patch && reply.ok) patch(reply.json);
        return;
      }
      previous = key;
      patch = null;
      const mine = ++revision;
      const next = el("div");
      const updateValues = await renderStatus(next, statusChat, reply, refresh);
      if (mine !== revision || !status.isConnected) return;
      status.replaceChildren(...Array.from(next.childNodes));
      patch = updateValues;
      if (patch && latest.ok) patch(latest.json);
      if (reply.ok) {
        if (!maintenance.children.length) maintenance.append(maintenanceBox(reply));
        else await maintenance.children[0].runtimeProgress(reply);
      }
    };
    const refresh = async () => {
      const next = runtimeView(await bridge(statusPath(statusChat), { method: "GET" }));
      if (status.isConnected) setChip(next.ok ? next.json.status.chip : await downChip(next), next.ok ? next.json.memory : null);
      await update(statusChat, next, true);
    };
    patch = await renderStatus(status, statusChat, res, refresh);
    if (body.screenCurrent && !body.screenCurrent()) return;
    setChip(res.ok ? res.json.status.chip : await downChip(res), res.ok ? res.json.memory : null);
    if (res.ok) maintenance.append(maintenanceBox(res));
    body.append(status, dashFold("maintenance", "유지 관리와 진단 보고서", maintenance, diagnosticsBox()));
    dashboardRuntime = (chat, reply) => update(chat, reply); // the poll's third argument is not manual
  }
  async function renderStatus(body, statusChat, res, refreshStatus) {
    const msg = msgBox();
    const refresh = el("button", { class: "ac2-btn", on: { click: refreshStatus } }, "새로고침");
    // 1.11: this device's last memory request that got no answer (until one does)
    const f = injectFailure;
    const injectFail = f ? el("div", { class: "ac2-box" },
      el("div", { class: "ac2-msg ac2-err" }, "마지막 기억 요청이 실패해 기억 없이 보냈어요, " + clock(f.at)),
      el("div", { class: "ac2-help" }, errText(f) + (f.chat ? " (채팅 " + f.chat.slice(0, 8) + ")" : ""))) : null;
    if (!res.ok) {
      body.append(...(injectFail ? [injectFail] : []), msg.node, el("div", { class: "ac2-row" },
        el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: () => screenGo && screenGo("system") } }, "연결 설정 열기"), refresh), startCard(null));
      return msg.show(errText(res), false);
    }
    const v = res.json.status;
    // the first steps: while no critic is set, or while a set one has made
    // nothing anywhere yet (told by the chats list read below); never for an
    // archive that has memories
    const start = el("div");
    start.hidden = true;
    const showStart = (hide) => { start.replaceChildren(startCard(v, hide)); start.hidden = false; };
    if (v.chip === "no_critic") showStart();
    const onChats = (chats, whole) => {
      if (v.chip === "no_critic" || startHidden || !whole || (v.generation && v.generation.made > 0) || !(v.generation && v.generation.critic && v.generation.critic.provider)) return;
      if (chats.some((x) => !(x.memories && x.memories.total === 0))) return; // memories, or a count Go did not tell
      showStart(() => { startHidden = true; start.hidden = true; start.replaceChildren(); });
    };
    const patches = [];
    const bind = (node, update) => {
      patches.push((json) => update(node, json));
      update(node, res.json);
      return node;
    };
    const c = await conn();
    const g = v.generation, e = v.embedding;
    const head = el("div", { class: "ac2-box" },
      el("div", { class: "ac2-chip" }, el("span", { class: "ac2-dot", "data-chip": v.chip }), el("span", { class: "ac2-label" }, CHIP_TEXT[v.chip] || v.chip || "상태 미확인")),
      line("백엔드", c.url + ", " + (v.version || "버전 미확인")),
      viewDetails("시스템 정보", "/v2/system", (system) => [
        line("DB 연결", system.db_ready ? "정상" : "확인 필요"),
        line("DB 버전", system.database_version || "미측정"),
        line("DB 응답 (ms)", system.db_latency_ms ?? "미측정"),
        line("Go 처리 (ms)", system.go_elapsed_ms ?? "미측정")
      ]), refresh);
    // raw chat observations not saved (the backend's or this device's sending)
    const obs = observeFailureView(v.observation);
    const obsBox = obs ? el("div", { class: "ac2-box" },
      el("div", { class: "ac2-msg ac2-err" }, "원문 관찰 저장이 반복해서 실패하고 있어요 (" + obs.count + "회)"),
      obs.error ? el("div", { class: "ac2-help" }, "마지막 오류: " + obs.error) : null,
      obs.packetTooLarge || obs.largeBatch ? el("div", { class: "ac2-help" }, PACKET_HINT) : null,
      obs.queued > 0 ? el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn", on: { click: async () => {
        await resendObservations();
        await refreshStatus();
      } } }, "지금 다시 보내기")) : null) : null;
    const yn = (b) => (b ? "예" : "아니요");
    const gen = el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "기억 생성"),
      line("평론가", g.critic.provider ? g.critic.provider + ", " + g.critic.model + " (" + (SOURCE_TEXT[g.critic.source] || g.critic.source) + ")" : "없음"),
      ...(v.chat ? [el("div", { class: "ac2-help" }, "이 채팅"), line("만드는 중", yn(g.chat.running || g.chat.waiting)),
        line("다시 시도 대기", yn(g.chat.retry_waiting)), line("다시 시도를 다 쓴 턴", g.chat.given_up ?? 0)] : []),
      el("div", { class: "ac2-help" }, "백엔드 전체"),
      line("지금 기억을 만드는 채팅", g.running_chats || 0), line("기다리는 채팅", g.waiting_chats ?? 0), line("다시 시도 대기 채팅", g.retry_waiting_chats ?? 0), line("다시 시도를 다 쓴 턴", g.given_up_turns ?? 0),
      line("이번 실행에서 만든 턴", g.made ?? 0), line("실패", g.failures ?? 0),
      g.critic.problem ? el("div", { class: "ac2-msg ac2-err" }, ERR_TEXT[g.critic.problem] || g.critic.problem) : null,
      g.last_error ? el("div", { class: "ac2-help" }, "마지막 오류: " + g.last_error) : null);
    // the last injection changes every turn: patched in place, not rebuilt
    const injBody = bind(el("div"), (n, j) => {
      const inj = j.status.injection;
      n.replaceChildren(...nodes(...(inj ? [line("시각", clock(inj.at)), line("기억", inj.items + "개"), line("기억 예산", inj.chars + " / " + inj.chars_max + "자"),
        line("비밀 예산", inj.secret_chars + " / " + inj.secret_max + "자"), line("걸린 시간", inj.total_ms != null ? inj.total_ms + "ms" : "미측정"), stageText(inj.stages) ? line("단계별", stageText(inj.stages)) : null,
        line("직전 요청과 같은 앞부분", prefixText(inj.prefix)),
        line("직전 턴 질의", RECENT_QUERY_TEXT[inj.recent_query_used] || "미관측"),
        inj.warning ? line("고른 방식", WARNING_TEXT[inj.warning] || inj.warning) : null]
        : [el("div", { class: "ac2-help" }, j.status.chat ? "백엔드가 켜진 뒤 이 채팅의 요청이 아직 없어요." : "열린 채팅을 읽지 못했어요.")])));
    });
    const injBox = el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "이 채팅의 마지막 기억 넣기"), injBody);
    const vec = el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "임베딩"),
      line("상태", VECTOR_TEXT[e.state] || e.state || "미확인"), line("모델", e.model || "없음"), line("지금 벡터를 만드는 채팅", e.running_chats || 0), line("벡터 저장을 기다리는 기억", e.vectors_waiting_unknown ? "확인 불가" : e.waiting_vectors ?? 0), line("벡터를 다시 만들 채팅", e.backlog_chats ?? 0),
      e.index_failing ? el("div", { class: "ac2-msg ac2-err" }, (e.index_rejected ? "임베딩 서비스가 기억 임베딩 요청을 거절하고 있어요. 연결 문제가 아니라 키/모델 설정이나 요청 문제예요." : "기억 임베딩이 실패하고 있어요. 다시 연결되면 빠진 벡터를 자동으로 채워요.") + (e.index_detail ? " (" + e.index_detail + ")" : "")) : null,
      e.query_failing ? el("div", { class: "ac2-msg ac2-err" }, "입력 임베딩이 실패하고 있어요. 그동안 기억은 최근 순서로 골라요." + (e.query_detail ? " (" + e.query_detail + ")" : "")) : null);
    // UI v2.2 order: alerts (only when something failed), four KPI cards, the
    // five-step flow, activity beside the memory makeup, then folded details
    const cards = dashboardCards(res.json, statusChat, refreshStatus, bind);
    body.append(...nodes(injectFail, obsBox, cards.fail), start,
      dashboardKpis(res.json, bind),
      dashboardFlow(res.json, bind),
      el("div", { class: "ac2-split" }, dashboardActivity(v.activity || []), dashboardComposition(v.chat ? statusChat : "", onChats)),
      dashFold("ram", "메모리 상세 (목표 1,024 MiB 이하)", cards.ram),
      dashFold("generation", "기억 생성, 마지막 기억 넣기, 임베딩", el("div", { class: "ac2-grid" }, gen, injBox, vec)),
      dashFold("cache", "캐시 모니터와 배치 추정", cards.cache),
      dashFold("backend", "백엔드와 시스템 정보", head),
      msg.node);
    return (json) => { for (const update of patches) update(json); };
  }

  // Cold start (AC1's session normalize panel): the open chat's earlier
  // turns without memories (history from before the plugin) are made on the
  // backend, in the background; which turns is the backend's choice. The
  // panel shows the run's progress and can cancel it.
  const COLD_POLL_MS = 5000;
  // 1.11 I326: closing the settings screen only hides its frame (its
  // elements stay connected), so a panel's poll waits while it is hidden and
  // goes on when the screen is shown again
  let settingsShown = false;
  let hudSettingsVisible = () => {};
  const settingsResume = new Set();
  function settingsPoll(panel, fn, ms) {
    const again = () => {
      if (!panel.isConnected || unloaded) return;
      if (settingsShown) fn(); else settingsResume.add(again);
    };
    return setTimeout(again, ms);
  }
  function settingsVisible(shown) {
    settingsShown = shown;
    hudSettingsVisible(shown);
    if (!shown) return;
    const waiting = [...settingsResume];
    settingsResume.clear();
    for (const fn of waiting) fn();
  }
  const COLD_PREVIEW_DEBOUNCE_MS = 300; // the turn count's preview waits for typing to pause
  // A fresh snapshot of the open chat for the cold start, as an observation
  // batch (null for a chat not open: the host is read by coordinates). With
  // again, the texts the plugin marked sent go once more.
  async function coldSnapshot(chat, again) {
    const c = await coords();
    let cur;
    try { cur = await api.getChatFromIndex(c.character_index, c.chat_index); } catch (_) { return null; }
    if (!cur || String(cur.id ?? "") !== chat) return null;
    if (again) lastSent.get(chat)?.clear();
    // built first: the snapshot only fills pending (lastSent is set on an
    // acknowledgement), so one not recorded leaves nothing behind
    const pending = { list: [], byKey: new Map() };
    const stored = await snapshotFromChat(cur, pending, await captureText(), c.character_index);
    const storedJSON = JSON.stringify(stored);
    // the newest event in the outbox carrying a snapshot of this chat (any
    // hook), when it is too large to go along and its newest snapshot has the
    // same content (sending or waiting to retry): another copy is not added.
    // Only that newest event is compared: an older identical load behind a
    // newer, different snapshot would let the newer one win on the backend,
    // so a chat changed (or reverted) since then is always recorded again.
    let last = null, lastSnap = null;
    for (let i = queue.length - 1; i >= 0; i--) {
      const snaps = eventSnapshotsForChat(queue[i], chat);
      if (snaps.length) { last = queue[i]; lastSnap = snaps[snaps.length - 1]; break; }
    }
    // Older queued snapshots still have the retired observation fields. For
    // duplicate detection compare their retained fields, keeping the queued
    // event itself intact for replay.
    if (lastSnap && "message_count" in lastSnap && Array.isArray(lastSnap.rows)) {
      const { fm_index, binded_persona, is_streaming, modules, chat_keys, message_count, gl_global_variables, ...retained } = lastSnap;
      retained.rows = retained.rows.map(({ generation_info, generation_info_values, prompt_info, other_user, ...row }) => row);
      lastSnap = retained;
    }
    if (last && JSON.stringify(lastSnap) === storedJSON && utf8Bytes(JSON.stringify(last)) > BATCH_BYTES) {
      if (!flushing && !retryTimer) flush();
      return unsentThrough(last);
    }
    const ev = await record("load", { coords: c, reason: "cold_start", stored_chat: stored }, pending);
    return unsentThrough(ev);
  }
  // 1.7 라: what Start would ask now, as the backend counts it (range,
  // turns left, estimated input); the plugin only writes it out. Turns not
  // asked are told as made, under way, inherited or left for later, never as
  // turns that did not happen.
  function coldPlanText(p) {
    const turns = p.turns || [];
    if (!p.total_turns && !p.inherited_past_turns && !p.off_turns) return ["백엔드가 이 채팅의 원문을 아직 읽지 않았어요. 실행하면 지금 채팅을 함께 보내 처리 대상을 다시 정해요."];
    const lines = [];
    if (turns.length) {
      lines.push("처리 대상: 대상 " + turns.length + "턴 (T" + p.first_turn + "~T" + p.last_turn + ") / 전체 미처리 " + (p.total_eligible || 0) + "턴" +
        (p.remaining_after > 0 ? ", 이번에 하지 않는 " + p.remaining_after + "턴은 다음 실행 때 그대로 남아요" : ""));
      lines.push("예상 입력 약 " + Number(p.estimated_input_tokens || 0).toLocaleString("en-US") + " 토큰 (참고치)");
    } else lines.push("처리 대상: 만들 턴 없음");
    const state = ["이 채팅 " + (p.total_turns || 0) + "턴 중 기억 있음 " + (p.already_made || 0) + "턴"];
    if (p.in_progress) state.push("만드는 중/다시 시도 대기 " + p.in_progress + "턴");
    if (p.unreadable) state.push("원문을 아직 못 읽은 " + p.unreadable + "턴");
    if (p.inherited_past_turns) state.push("이어받은 이전 기록 " + p.inherited_past_turns + "턴은 원래 채팅의 기억을 읽어요(여기서 새로 만들지 않음)");
    if (p.off_turns > 0) state.push("사용 안 함(비활성화/OOC) 제외 " + p.off_turns + "턴");
    lines.push(state.join(", "));
    if (!turns.length && p.off_turns > 0) lines.push("RisuAI에서 비활성화(사용 안 함/OOC)된 턴은 기억을 만들지 않아요. 채팅창 비활성화 상태나 자동 비활성화 플러그인을 확인해 주세요.");
    return lines;
  }
  function coldStart(chat, name) {
    const plan = el("div", { class: "ac2-field" });
    let plans = 0; // only the latest preview draws
    const coldMax = () => Math.max(0, Math.floor(Number(n.value.trim()) || 0));
    // read only: nothing is asked or made until Start is confirmed
    const preview = async () => {
      const mine = ++plans;
      const max = coldMax();
      let res = null;
      try { res = await bridge("/v2/chats/backfill/preview?chat_id=" + encodeURIComponent(chat) + "&max_turns=" + max + "&order=" + (max ? "recent" : "oldest"), { method: "GET" }); } catch (_) { res = null; }
      if (mine !== plans) return;
      const p = res && res.ok && res.json && res.json.preview;
      // the chat's raw text not saved: the reason the plan may be empty
      const obs = observeFailureView(res && res.ok ? backfillObservation(res.json) : null);
      plan.replaceChildren(...(obs ? [el("div", { class: "ac2-msg ac2-err" }, "채팅 원문을 백엔드에 저장하지 못하고 있어요 (" + obs.count + "회 실패)." + observeFailureDetail(obs))] : []),
        ...(p ? coldPlanText(p).map((t) => el("div", { class: "ac2-help" }, t)) : []));
    };
    // typing reads the preview once it pauses (fast typing sends one read)
    let previewTimer = null;
    const previewSoon = () => { clearTimeout(previewTimer); previewTimer = setTimeout(preview, COLD_PREVIEW_DEBOUNCE_MS); };
    const n = el("input", { id: "ac2-coldn", type: "number", min: "1", step: "1", placeholder: "전체", "aria-label": "최근 몇 턴", style: "width:120px", on: { input: previewSoon } });
    const out = msgBox();
    const slot = el("div");
    const progress = el("div", { class: "ac2-field" });
    const panel = el("section", { class: "ac2-box ac2-v3-sb1" });
    let timer = null;
    let reads = 0; // only the latest read draws
    const show = async () => {
      const mine = ++reads;
      clearTimeout(timer);
      const res = await bridge("/v2/chats/backfill?chat_id=" + encodeURIComponent(chat), { method: "GET" });
      if (mine !== reads) return;
      if (!res.ok) { progress.replaceChildren(); return out.show(errText(res), false); }
      const p = res.json;
      if (!p.total) { progress.replaceChildren(); return; }
      const fails = p.failures || [];
      const left = p.waiting > 0;
      // waiting after a failed call (the backend's retry_waiting): not shown as running
      const retry = left && !p.running && p.retry_waiting;
      const doneShare = Math.round(100 * (p.done + p.failed) / p.total);
      progress.replaceChildren(...nodes(
        el("div", { class: "ac2-top" }, el("div", { class: "ac2-main ac2-label" }, retry ? "다시 시도 대기" + (p.retry_at ? ", 다음 시도 " + clock(p.retry_at) : "") : left ? "진행 중" : p.failed ? "오류를 포함해 끝남" : p.cancelled ? "취소됨" : "끝남"),
          el("span", { class: "ac2-num" }, (p.done + p.failed) + " / " + p.total + "턴")),
        el("div", { style: "height:8px;border-radius:4px;background:var(--line2);overflow:hidden" }, el("div", { style: "height:8px;background:var(--acc);width:" + doneShare + "%" })),
        el("div", { class: "ac2-stats" }, el("div", { class: "ac2-stat" }, "만듦", el("b", {}, String(p.done))), el("div", { class: "ac2-stat" }, "실패", el("b", {}, String(p.failed))),
          el("div", { class: "ac2-stat" }, "남음", el("b", {}, String(p.waiting))), p.cancelled ? el("div", { class: "ac2-stat" }, "취소됨", el("b", {}, String(p.cancelled))) : null),
        ...fails.slice(0, 3).map((f) => el("div", { class: "ac2-warn" }, f.turn + "턴 실패" + (f.error ? ": " + f.error : ""))),
        fails.length > 3 ? el("div", { class: "ac2-help" }, "실패한 턴 " + (fails.length - 3) + "개 더") : null,
        fails.length && !left ? el("div", { class: "ac2-help" }, "콜드 스타트를 다시 실행하면 실패한 턴을 처음부터 다시 만들어요.") : null,
        left ? el("div", { class: "ac2-help" }, "이 화면을 닫아도 백엔드에서 계속 진행돼요. 만들어진 기억부터 바로 쓰여요.") : null,
        el("div", { class: "ac2-acts" }, sbtn("새로고침", show), left ? sbtn("작업 취소", stop, "ac2-danger") : null)));
      // while turns are left, asked again as long as the panel is shown
      if (left && panel.isConnected) timer = settingsPoll(panel, show, COLD_POLL_MS);
    };
    const stop = async () => {
      const res = await bridge("/v2/chats/backfill/cancel", { method: "POST", body: JSON.stringify({ chat_id: chat }) });
      if (!res.ok) return out.show(errText(res), false);
      out.show("남은 턴을 취소했어요. 지금 만드는 턴은 끝까지 만들어요.", true);
      preview();
      await show();
    };
    const ask = () => {
      out.clear();
      // the same reading of the turn count as the preview ("2.5" → 2, "-1" → all)
      const max = coldMax();
      const how = max ? "최근 " + max + "턴" : "기억이 없거나 만들기에 실패한 지난 턴 전체";
      askHere(slot, "대상 채팅: " + (name || chat.slice(0, 8)) + ", " + how + "의 기억을 만듭니다. 턴마다 평론가를 한 번씩 부르므로 그만큼 비용이 들어요.", "실행", async () => {
        let sentInline = false; // whether the snapshot went along (a too large one stays in the outbox)
        const ask = async (fresh) => {
          sentInline = !!fresh;
          const body = JSON.stringify({ chat_id: chat, max_turns: max, order: max ? "recent" : "oldest", observation: fresh });
          return bridge("/v2/chats/backfill", { method: "POST", body, ...(fresh ? { timeoutMs: uploadTimeoutMs(utf8Bytes(body)) } : {}) });
        };
        // the open chat goes along as the host has it now, texts included,
        // so a chat the backend lost (a reset) or never saw is read first;
        // texts the backend asks for again go once more
        // a snapshot that did not go along and still waits in the outbox:
        // the backend may hold an older version of this chat, so nothing is
        // asked (no paid run on stale turns) until the snapshot is sent
        const unsent = (snap) => {
          if (snap || !outboxPendingForChat(chat)) return false;
          if (observeFailCount > 0) out.show("채팅 원문을 백엔드에 저장하지 못해 콜드 스타트를 시작할 수 없어요." + observeFailureDetail(observeFailureView(null)), false);
          else out.show("큰 채팅 원문을 백엔드로 보내는 중이에요. 전송이 끝난 뒤 잠시 후 다시 실행해 주세요.", false);
          preview();
          return true;
        };
        const initial = await coldSnapshot(chat, false);
        if (unsent(initial)) return { ok: true };
        let res = await ask(initial);
        if (res.ok && res.json && res.json.resend_text) {
          const resent = await coldSnapshot(chat, true);
          if (unsent(resent)) return { ok: true };
          // the chat could not be read again (another chat opened, a host
          // read failed): no second request without the texts, so no run on
          // the backend's older turns
          if (!resent) {
            out.show("채팅 원문을 다시 읽지 못해 콜드 스타트를 시작할 수 없어요. 대상 채팅을 연 상태에서 다시 실행해 주세요.", false);
            preview();
            return { ok: true };
          }
          res = await ask(resent);
        }
        if (!res.ok) return res;
        // the backend still asks for the texts after they went again:
        // not told as nothing to make
        if (res.json && res.json.resend_text) {
          out.show("백엔드가 채팅 원문 재전송을 계속 요청하고 있어요. 잠시 뒤 다시 실행해 주세요.", false);
          preview();
          return { ok: true };
        }
        const turns = (res.json && res.json.turns) || [];
        const obs = turns.length ? null : observeFailureView(backfillObservation(res.json));
        // no turns because the raw chat is not saved or still on its way
        // is not told as nothing to make
        if (obs) { out.show("채팅 원문을 백엔드에 저장하지 못해 콜드 스타트를 시작할 수 없어요." + observeFailureDetail(obs), false); preview(); }
        else if (!turns.length && !sentInline && outboxPendingForChat(chat)) { out.show("큰 채팅 원문을 백엔드로 보내는 중이에요. 전송이 끝난 뒤 잠시 후 다시 실행해 주세요.", false); preview(); }
        else if (!turns.length && res.json && res.json.off_turns > 0) { out.show("만들 지난 턴이 없어요. RisuAI에서 사용 안 함(비활성화/OOC) 상태인 턴 " + res.json.off_turns + "개가 제외되었어요. 채팅창 비활성화 상태나 자동 비활성화 플러그인을 확인해 주세요.", true); preview(); }
        else if (!turns.length) { out.show("만들 지난 턴이 없어요. 모든 턴의 기억이 이미 있거나, 지금 만드는 중이거나 다시 시도를 기다리는 턴이에요.", true); preview(); }
        else { out.show(turns.length + "개 턴의 기억을 만들기 시작했어요.", true); refreshChip(); await refreshShown(); } // refreshShown reads the preview again too
        return { ok: true };
      }, true);
    };
    panel.append(el("h2", { class: "ac2-h2" }, "지난 대화로 기억 만들기"),
      el("div", { class: "ac2-help" }, "플러그인을 넣기 전에 진행한 대화처럼, 이 채팅에서 기억이 없는 지난 턴의 기억을 만들어요. 다시 시도를 다 써서 기억을 만들지 못한 턴도 처음부터 끝까지 찾아 다시 만들어요. 몇 턴만 하려면 수를 넣으세요(최근 턴부터). 비우면 전체를 오래된 순으로 만들어요."),
      el("div", { class: "ac2-acts" }, el("label", { class: "ac2-help", for: "ac2-coldn" }, "최근 몇 턴"), n, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: ask } }, "콜드 스타트 실행")),
      plan, slot, out.node, progress);
    preview();
    show();
    liveView(panel, () => { preview(); return show(); });
    return panel;
  }

  // E12 HypaMemory import (when the chat has HypaMemory summaries and the
  // button is pressed, all of them, duplicates or not). The host's
  // summaries go to Go as they are; Go makes them into AC2 memory and
  // attaches them before this chat's turns.
  async function hostHypaSummaries(chat) {
    const c = await coords();
    const cur = await api.getChatFromIndex(c.character_index, c.chat_index);
    if (!cur || String(cur.id ?? "") !== chat) return null; // only the open chat is read from the host
    const sums = cur.hypaV3Data && Array.isArray(cur.hypaV3Data.summaries) ? cur.hypaV3Data.summaries : [];
    return sums.map((x) => ({ text: String((x && x.text) || ""), important: !!(x && x.isImportant), tags: Array.isArray(x && x.tags) ? x.tags.map(String) : [], category: String((x && x.categoryId) || "") }));
  }
  function hypaImport(chat, name) {
    const out = msgBox();
    const slot = el("div");
    const ask = async () => {
      out.clear();
      if (busyHere(slot)) return;
      let sums;
      try { sums = await hostHypaSummaries(chat); } catch (e) { recordPluginError(e); return out.show("RisuAI에서 채팅을 읽지 못했어요.", false); }
      if (sums === null) return out.show("지금 열려 있는 채팅에서만 가져올 수 있어요. 이 채팅을 연 뒤 다시 눌러 주세요.", false);
      if (!sums.some((x) => x.text.trim())) return out.show("이 채팅에는 HypaMemory 요약이 없어요.", false);
      const body = { chat_id: chat, chat_name: name || "", summaries: sums };
      const p = await bridge("/v2/chats/hypa", { method: "POST", body: JSON.stringify({ ...body, dry_run: true }) });
      if (!p.ok) return out.show(errText(p), false);
      askHere(slot, "HypaMemory 요약 " + p.json.summaries + "개를 가져와 AC2 기억으로 다시 만들어요. 이 중 " + p.json.to_make + "개는 새로 만들어 요약마다 평론가를 한 번씩 불러 비용이 들어요. 가져온 요약은 이 채팅 앞의 연결 기록으로 붙고, 같은 내용의 기억이 이미 있어도 그대로 가져와요.", "가져오기", async () => {
        // waits for the backend to finish (it may wait for a turn being made), as attaching does
        const r = await bridge("/v2/chats/hypa", { method: "POST", body: JSON.stringify(body), timeoutMs: 0 });
        if (!r.ok) return r;
        out.show("요약 " + r.json.summaries + "개를 가져왔어요. " + ((r.json.turns || []).length ? (r.json.turns || []).length + "개의 기억을 백엔드에서 만들고 있어요." : "새로 만들 요약은 없었어요."), true);
        refreshChip(); await refreshShown();
        return { ok: true };
      }, true);
    };
    return el("section", { class: "ac2-box ac2-v3-sb1" }, el("h2", { class: "ac2-h2" }, "HypaMemory 요약 가져오기"),
      el("div", { class: "ac2-help" }, "채팅 본문이 없어 지난 대화로 만들 수 없을 때, RisuAI HypaMemory 요약을 읽어 AC2 기억으로 다시 만들어요. 다시 가져오면 바뀌거나 새로 생긴 요약만 새로 만들어요."),
      el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: ask } }, "HypaMemory 가져오기")), slot, out.node);
  }

  // The chat chip: a button in the chat menu (as AC1's; the host draws a
  // floating action button at the top right, over other screens' close
  // button) whose dot is the backend's chip state; it opens the status tab.
  let chipState = "";
  function chipIcon(state) {
    const outline = '<rect x="2" y="3" width="14" height="14" rx="4"/><path d="M2 7h14M6 11h6"/>';
    const svg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20"><g fill="none" stroke="#fff" stroke-opacity=".6" stroke-width="3">' + outline + '</g><g fill="none" stroke="#2A3244" stroke-width="1.6">' + outline + '</g><circle cx="15.5" cy="15.5" r="3.5" fill="' + (CHIP_COLOR[state] || "#7A859B") + '" stroke="#fff" stroke-width="1.5"/></svg>';
    return "data:image/svg+xml," + encodeURIComponent(svg);
  }
  function setChip(state, memory) {
    const key = state;
    if (state && state !== lastChipState) { lastChipState = state; try { sideStatus(state); } catch (e) { recordPluginError(e); } }
    if (!state || key === chipState || unloaded) return;
    chipState = key;
    // the same id replaces the button in place; a failure is tried on the
    // next poll
    (async () => api.registerButton({ name: "Archive Center 2 " + (CHIP_TEXT[state] || state), icon: chipIcon(state), iconType: "img", location: "chat", id: "ac2-chip" },
      () => { settingsTab = "dashboard"; openSettings(); }))().catch((e) => { recordPluginError(e); chipState = ""; console.warn("[AC2] chip", e); });
  }
  // the chip's state when /v2/runtime did not answer well: a 1.x backend that
  // has to be updated, or no backend to use
  const downChip = async (res) => ((await probeLegacyBackend(res)) ? "legacy" : "offline");
  // The chip is asked for after each memory request and, while its state is
  // one that changes by itself, again every CHIP_POLL_MS.
  const CHIP_POLL_MS = 15000;
  const CHIP_CHANGING = new Set(["generating", "retrying", "embedding_failed", "offline", "legacy"]);
  let chipTimer = null;
  let chipAsking = false;
  let chipAgain = false;
  let runtimeChat = "";
  let runtimeHUD = null;
  let runtimeDelay = () => null;
  async function pollChip() {
    chipTimer = null;
    if (unloaded) return;
    // asked while a status is on its way: that answer may predate what was
    // just sent, so the chip asks once more after it
    if (chipAsking) { chipAgain = true; return; }
    chipAsking = true;
    chipAgain = false;
    let state = "offline", memory = null;
    try {
      const chat = runtimeChat || await currentChatId();
      const savedSeqBefore = hudSavedSeq;
      const res = await bridge(statusPath(chat), { method: "GET" });
      let legacy = null;
      // off, maybe for its restart: what answers next is asked its version again
      if (!res.ok && !res.status) legacySeen = null;
      if (res.ok) { state = res.json.status.chip; memory = res.json.memory; legacySeen = null; }
      else if ((legacy = await probeLegacyBackend(res))) state = "legacy";
      if (!runtimeChat || runtimeChat === chat) setChip(state, memory);
      if (runtimeHUD) await runtimeHUD(chat, res, legacy, hudSavedSeq !== savedSeqBefore);
      if (dashboardRuntime) await dashboardRuntime(chat, res, legacy);
    } finally {
      chipAsking = false;
    }
    if (chipAgain) return pollChip();
    const delay = runtimeDelay() || (CHIP_CHANGING.has(state) ? CHIP_POLL_MS : null);
    if (!unloaded && !chipTimer && delay) chipTimer = setTimeout(pollChip, delay);
  }
  function refreshChip() {
    if (chipTimer) { clearTimeout(chipTimer); chipTimer = null; }
    pollChip().catch((e) => { recordPluginError(e); console.warn("[AC2] chip", e); });
  }

  // Memories (9-4): the open chat's memories from the backend; a memory of
  // the chat's own turns can have its body and importance edited or be
  // deleted. A branch's memories from its parent are read only here.
  const KIND_TEXT = { event: "사건", fact: "사실", view: "주관 기억" };
  const MEM_PAGE = 30;
  // A memory as a card, with edit and delete for the chat's own memory.
  // A memory as a row: its body, who/what it is about, its kind; details
  // (effects, who knows) open under it, and editing and deleting happen in
  // place. A branch's memory read from its parent is read only.
  const KIND_TONE = { event: "blu", fact: "", view: "vio" };
  const ASPECT_TEXT = { belief: "믿음", memory: "회상", interpretation: "해석", emotion: "감정", motive: "동기", goal: "목표", intent: "의도" };
  const OUTCOME_TEXT = { attempt: "시도", success: "성공", partial: "일부 성공", failed: "실패", interrupted: "중단됨", cancelled: "취소됨" };
  const DIFFERS_TEXT = { yes: "사실과 달라요", no: "사실과 같아요", unknown: "사실과 같은지 몰라요" };
  const ROLE_TEXT = [["actor", "한 사람"], ["target", "받은 사람"], ["object", "물건"], ["place", "장소"], ["speaker", "말한 사람"], ["listener", "들은 사람"]];
  // the stored details of a memory as labelled lines, only those it has
  function memoryDetails(m) {
    const join = (v) => (Array.isArray(v) ? v : [v]).filter(Boolean).join(", ");
    const rows = [];
    const add = (label, v) => { if (v) rows.push([label, v]); };
    add("근거 원문", m.q ? "“" + m.q + "”" : "");
    // when it happened (C12): its own time, the time of the event it comes from, or a recorded date
    add("일어난 때", m.when ? m.when + ({ at: " (근거 사건의 때)", turn: " (기록된 날로 채움)" }[m.when_from] || "") : m.time);
    add("근거 사건", m.at);
    add("기록된 날", m.date);
    add("결과", OUTCOME_TEXT[m.outcome] || m.outcome);
    add("상황", m.setting);
    for (const [k, label] of ROLE_TEXT) add(label, m.roles && join(m.roles[k]));
    add("본 사람", join(m.seen_by));
    add("대상", join(m.to));
    add("범위", m.scope);
    add("조건", m.terms);
    add("상태", DUTY_TEXT[m.status] || m.status);
    if (m.basis) add("아는 경로", [m.basis.via, m.basis.from ? m.basis.from + "에게서" : "", m.basis.confidence ? "확신 " + m.basis.confidence : ""].filter(Boolean).join(", "));
    if (m.affect) add("감정의 세기", [m.affect.intensity, m.affect.persistence].filter(Boolean).join(", "));
    add("겉으로 드러냄", m.expressed);
    add("사실과 비교", DIFFERS_TEXT[m.differs] || m.differs);
    for (const e of m.effects || []) add("효과", [e.about, e.slot, [e.before, e.value].filter(Boolean).join(" → "), e.delta, e.status].filter(Boolean).join(" "));
    add("앎", (m.awareness || []).map((a) => ({ knows: "앎", unaware: "모름(비밀)", hide_from: "숨김", allow_to: "알려도 됨" }[a.kind] || a.kind) + ": " + a.who).join(", "));
    // importance stays Go's ranking input and is not shown (UI v2.2)
    return rows;
  }
  // an obligation's state: overdue is not judged before 2.6, so an open or
  // missed one reads as not yet kept
  const DUTY_TEXT = { open: "미이행", resumed: "미이행", missed: "미이행", fulfilled: "이행 완료" };
  // the memory 이번 턴 주입 asked to open in the list: { id, chatId, readOnly,
  // secret } as the row it was pressed on told them. The memories screen takes
  // it once when it opens; the graph hands its own to the list directly.
  let memoryJump = null;
  // whether a row holds something kept from someone, in any of the forms Go
  // tells it (list and delivery rows, graph records)
  const memorySecret = (m) => !!(m && (m.secret || m.is_secret || m.protected || m.mask_title || m.mask_editor
    || [m.unaware, m.hidden_from].some((x) => Array.isArray(x) && x.length)
    || (Array.isArray(m.awareness) && m.awareness.some((a) => a && (a.kind === "unaware" || a.kind === "hide_from")))));
  const jumpTo = (m, chatId) => ({ id: m.id, chatId, readOnly: !!m.inherited, secret: memorySecret(m) });
  // C18 flags as Go stores them (pin: put in first; mute: never put in)
  const HOLD_TEXT = { pin: "고정", mute: "억제" };
  const HOLD_DONE = { pin: "고정했어요. 다음 응답부터 예산 안에서 먼저 넣어요(지금 대화에 보이는 턴이나 새 값으로 바뀐 기억은 넣지 않아요). 이 턴을 다시 만들면 고정이 풀려요.",
    mute: "억제했어요. 다음 응답부터 이 기억은 넣지 않아요. 이 턴을 다시 만들면 억제가 풀려요.", "": "풀었어요. 다음 응답부터 평소처럼 골라요." };
  // a memory's body, turn and who, and its tags
  function memoryHead(m, pick) {
    const who = [m.owner ? m.owner + "의 기억" : "", m.about, m.slot].filter(Boolean).join(", ");
    const sub = m.kind === "view" ? ASPECT_TEXT[m.aspect] || m.aspect : m.mode;
    return el("div", { class: "ac2-top" }, pick || null,
      el("div", { class: "ac2-main" }, el("div", { class: "ac2-text" }, m.body),
        el("div", { class: "ac2-meta" }, [m.turn + "턴", who].filter(Boolean).join(", "))),
      el("div", { class: "ac2-tags" }, tag(KIND_TEXT[m.kind] || m.kind, KIND_TONE[m.kind]), sub ? tag(sub) : null, m.secret ? tag("비밀", "vio") : null, m.replaced ? tag("바뀐 값") : null, Array.isArray(m.changed) && m.changed.length ? tag("일부 바뀜: " + m.changed.join(", ")) : null, m.hold ? tag(HOLD_TEXT[m.hold] || m.hold, m.hold === "pin" ? "acc" : "warn") : null, m.inherited ? tag("물려받음") : null));
  }
  // One memory's own turn text and what it points to (C15), read from Go
  // only when asked; related records are one step away, a page at a time.
  const REF_TEXT = { at: "근거 사건", "basis.ref": "생각의 근거", scene: "장면", effects: "바뀐 값" };
  const REL_TEXT = { causes: "원인", condition_of: "조건", changes: "바꿈", fulfills: "이룸", recalls: "떠올림", contradicts: "어긋남", same_fact: "같은 사실" };
  const AWARE_TEXT = { knows: "앎", hide_from: "숨김", unaware: "모름(비밀)", allow_to: "알려도 됨" };
  const STATUS_TEXT = { missing: "기록 없음", deleted: "지워짐", out_of_scope: "이 채팅 범위 밖" };
  // 1.10 per-person awareness of one memory (GET /memory/detail's
  // awareness_edit): its own rows (direct, removable when editable), a row
  // to add one, and the boundaries it carries from other records (inherited,
  // read only, each opening its origin memory). Changes go as awareness_ops.
  const AWARE_KIND_TEXT = { unaware: "모름(비밀)", hide_from: "숨김", knows: "앎", allow_to: "허용" };
  const AWARE_REASON_TEXT = { secret_below: "비밀 아래 기록", was: "이전 값", basis: "생각의 근거", obligation: "약속/의무", object: "대상", retired: "물러난 기록" };
  function awarenessSection(chatId, m, first) {
    const wrap = el("div", { class: "ac2-field", style: "gap:8px" });
    const note = msgBox();
    const originSlot = el("div");
    let aw = first;
    const reread = async () => {
      const d = await bridge("/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1", { method: "GET" });
      if (d.ok && d.json && d.json.awareness_edit) { aw = d.json.awareness_edit; draw(); return true; }
      note.show(d.ok ? "인지 설정을 다시 읽지 못했어요." : errText(d), false);
      return false;
    };
    // the origin memory's detail, opened under this one
    const openOrigin = (originId, originTurn, originChat) => {
      if (!originTurn) return originSlot.replaceChildren(el("div", { class: "ac2-help" }, "원본 " + originId + "의 턴을 알 수 없어 열 수 없어요."));
      originSlot.replaceChildren(el("div", { class: "ac2-panel" },
        el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, "원본 " + originId + " (" + originTurn + "턴)"), sbtn("닫기", () => originSlot.replaceChildren())),
        evidenceBox(originChat || chatId, { id: originId, turn_id: originTurn }, true)));
    };
    let mine = false;
    const send = async (ops, label) => {
      if (writing) return note.show(mine ? "앞의 변경이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
      note.clear();
      mine = true;
      let r;
      try { r = await oneWrite(() => bridge("/v2/memories/edit", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id, awareness_ops: ops }) }), null, note.node); } finally { mine = false; }
      if (!r.ok) {
        const origin = r.json && r.json.origin_id;
        note.show(errText(r) + (origin ? " (원본 " + origin + ")" : ""), false);
        if (origin) {
          const row = ((aw && aw.inherited) || []).find((x) => x.origin_id === origin);
          openOrigin(origin, row && row.origin_turn, row && row.origin_chat);
        }
        if (r.code === "bad_awareness_op") await reread(); // changed meanwhile
        return;
      }
      // the change was saved: told even when the list could not be read again
      if (await reread()) note.show(label, true);
      else note.show(label + " (바뀐 목록은 다시 읽지 못했어요. 새로고침해 주세요.)", true);
    };
    // which entry a confirmation is about (1.11 A5)
    const awareName = (personId, kind) => {
      const p = ((aw && aw.known_people) || []).find((x) => x.id === personId) || ((aw && aw.direct) || []).find((x) => x.person_id === personId);
      return ((p && p.name) || personId) + ", " + (AWARE_KIND_TEXT[kind] || kind);
    };
    const draw = () => {
      const canEdit = !!(aw && aw.editable);
      const direct = (aw && aw.direct) || [];
      const inherited = (aw && aw.inherited) || [];
      const people = (aw && aw.known_people) || [];
      const chip = (text, tone, extra, icon) => el("span", { class: "ac2-tag", "data-tone": tone, style: "display:inline-flex;align-items:center;gap:6px;white-space:normal" }, icon || null, text, ...nodes(...(extra || [])));
      const directChips = direct.map((row) => {
        const target = String(row.target || "");
        const suffix = target.includes(".") ? target.slice(target.indexOf(".")) : "";
        const text = (row.name || row.person_id) + ", " + (AWARE_KIND_TEXT[row.kind] || row.kind) + suffix + (row.manual ? ", 직접 추가" : "") + (!row.editable && row.origin_turn ? ", " + row.origin_turn + "턴 기록" : "");
        const x = row.editable && canEdit ? el("button", { type: "button", class: "ac2-sbtn ac2-awbtn", "aria-label": (row.name || row.person_id) + " " + (AWARE_KIND_TEXT[row.kind] || row.kind) + " 지우기",
          on: { click: () => send([{ op: "remove", target, kind: row.kind, person_id: row.person_id }], "인지 설정을 지웠어요 (" + awareName(row.person_id, row.kind) + "). 다음 응답부터 적용돼요.") } }, "×") : null;
        return chip(text, row.kind === "knows" || row.kind === "allow_to" ? "acc" : "vio", [x]);
      });
      let addRow = null;
      if (canEdit) {
        const who = el("select", { "aria-label": "인물" }, el("option", { value: "" }, "인물 고르기"), ...people.map((p) => el("option", { value: p.id }, p.name || p.id)));
        const kind = el("select", { "aria-label": "인지 종류" }, ...["unaware", "hide_from", "knows"].map((k) => el("option", { value: k }, AWARE_KIND_TEXT[k])));
        addRow = el("div", { class: "ac2-acts" }, el("span", { class: "ac2-help" }, "인물 추가"), who, kind, sbtn("+ 추가", () => {
          if (!who.value) return note.show("인물을 골라 주세요.", false);
          return send([{ op: "add", kind: kind.value, person_id: who.value }], "인지 설정을 더했어요 (" + awareName(who.value, kind.value) + "). 다음 응답부터 적용돼요.");
        }));
      }
      const inheritedChips = inherited.map((row) => chip((row.name || row.person_id) + ", " + (AWARE_KIND_TEXT[row.kind] || row.kind) + ", " + (AWARE_REASON_TEXT[row.reason] || row.reason || ""), "gray",
        [row.origin_id ? el("button", { type: "button", class: "ac2-sbtn ac2-awbtn", on: { click: () => openOrigin(row.origin_id, row.origin_turn, row.origin_chat) } },
          "원본 " + row.origin_id + (row.origin_turn ? " (T" + row.origin_turn + ")" : "")) : null], iconSvg("lock")));
      wrap.replaceChildren(...nodes(
        el("div", { class: "ac2-label" }, "인지 설정 (직접 지정)"),
        directChips.length ? el("div", { class: "ac2-tags" }, ...directChips) : el("div", { class: "ac2-help" }, "직접 설정된 인물이 없어요."),
        canEdit ? null : el("div", { class: "ac2-help" }, "이 기억은 여기서 인지 설정을 고칠 수 없어요 (물려받은 기억이거나 다른 턴의 기록)."),
        addRow,
        inherited.length ? el("div", { class: "ac2-label" }, "보호 경계 (물려받음, 읽기 전용)") : null,
        inherited.length ? el("div", { class: "ac2-tags" }, ...inheritedChips) : null,
        inherited.length ? el("div", { class: "ac2-help" }, "다른 기록에서 따라온 경계라 여기서 지울 수 없어요. 원본 기억에서 고쳐 주세요.") : null,
        note.node, originSlot));
    };
    draw();
    return wrap;
  }
  // o.aware(awareness_edit): the caller draws who knows it in a part of its own
  function spoilerDetail(path) {
    const content = el("div", { class: "ac2-field", role: "status" });
    const reveal = sbtn("스포일러 임시 펼치기", async () => {
      const generation = settingsGeneration;
      reveal.disabled = true;
      try {
        const r = await bridge(path + "&unmask_spoiler=1", { method: "GET" });
        if (!content.isConnected || generation !== settingsGeneration) return;
        const memory = r.ok && !r.json?.spoiler_masked ? r.json?.memory : null;
        content.replaceChildren(...(typeof memory?.body === "string" ? [el("div", { class: "ac2-text" }, memory.body)]
          : [setHelp(r.ok ? "기억 내용을 펼치지 못했어요." : errText(r)), reveal]));
      } finally { reveal.disabled = false; }
    });
    content.append(el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "배역 기준으로 가려진 기억이에요."), el("div", { class: "ac2-acts" }, reveal));
    return content;
  }
  function evidenceBox(chatId, m, withBody, o) {
    const head = el("div", { class: "ac2-field" });
    const list = el("div", { class: "ac2-list" });
    const more = el("div", { class: "ac2-row" });
    const path = "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=20";
    let cursor = "", first = true;
    const load = async () => {
      more.replaceChildren();
      const r = await bridge(path + (cursor ? "&cursor=" + encodeURIComponent(cursor) : ""), { method: "GET" });
      if (!r.ok) {
        const why = r.code === "memory_not_found" ? "이 기억을 찾지 못했어요. 지워졌거나 이 채팅 범위 밖이에요." : r.code === "store_failed" ? "원문과 근거를 읽지 못했어요." : errText(r);
        more.append(el("span", { class: "ac2-help" }, why), sbtn("다시 시도", load));
        return;
      }
      const d = r.json, name = (x) => (d.labels && d.labels[x]) || x;
      if (d.spoiler_masked === true) {
        head.replaceChildren(spoilerDetail(path));
        list.replaceChildren();
        box.spoilerMasked = true;
        if (o?.masked) o.masked();
        return;
      }
      if (o?.unmasked) o.unmasked();
      if (first) {
        first = false;
        const src = d.source || {};
        head.append(...nodes(
          // an origin memory opened from an inherited boundary shows its body
          withBody && d.memory && typeof d.memory.body === "string" ? el("div", { class: "ac2-text" }, d.memory.body) : null,
          // the place in this chat and where it was made are told apart: an
          // inherited memory was made in the parent chat
          el("div", { class: "ac2-help" }, d.inherited ? "이 채팅 " + d.turn + "턴 자리, 부모 채팅의 기록에서 물려받음" : d.turn + "턴에서 만든 기억"),
          ...(src.members || []).map((x) => el("div", {}, el("div", { class: "ac2-label" }, "입력"), el("div", { class: "ac2-pre" }, x.data))),
          ...(src.responses || []).map((x) => el("div", {}, el("div", { class: "ac2-label" }, "응답"), el("div", { class: "ac2-pre" }, x.data))),
          // 1.10 who knows it, per person (direct and inherited)
          d.awareness_edit && !(o && o.aware) ? awarenessSection(chatId, m, d.awareness_edit) : null,
          el("div", { class: "ac2-label" }, "가리키는 기록")));
        if (d.awareness_edit && o && o.aware) o.aware(d.awareness_edit);
      }
      for (const x of d.related || []) {
        let what = "";
        if (x.status !== "available") what = STATUS_TEXT[x.status] || x.status;
        else if (x.memory) what = x.memory.body || "";
        else if (x.effect) what = [x.effect.slot, [x.effect.before, x.effect.value].filter((v) => v != null && v !== "").join(" → ")].filter(Boolean).join(": ");
        else if (x.link) what = (REL_TEXT[x.link.rel] || x.link.rel) + ", " + x.link.from + " → " + x.link.to +
          (x.endpoints || []).filter((e) => e.status !== "available").map((e) => " (" + e.id + " " + (STATUS_TEXT[e.status] || e.status) + ")").join("");
        else if (x.awareness) what = name(x.awareness.who) + " " + (AWARE_TEXT[x.awareness.kind] || x.awareness.kind);
        const label = x.kind === "link" ? "연결" : x.kind === "awareness" ? "누가 아는가" : REF_TEXT[x.field] || (/^(effects\.\d+\.)?was\./.test(x.field || "") ? "이전 값" : x.field || x.kind);
        list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main" }, el("span", { class: "ac2-help" }, label + ", " + x.id + ", "), what), x.secret ? tag("비밀", "vio") : null)));
      }
      if (!list.children.length) list.append(el("div", { class: "ac2-help" }, "가리키는 기록이 없어요."));
      if (d.next_cursor != null) { cursor = d.next_cursor; more.append(sbtn("더 보기", load)); }
    };
    const box = el("div", { class: "ac2-panel" }, head, list, more);
    load();
    return box;
  }
  // jump: set on the one card another screen asked to open
  function memoryCard(chatId, m, pick, beforeDelete, jump) {
    const item = el("div", { class: "ac2-item" });
    const slot = el("div");
    const readOnly = !!m.inherited || !!(jump && jump.readOnly);
    let detail = false;
    const draw = () => {
      const rows = memoryDetails(m);
      item.replaceChildren(...nodes(
        memoryHead(m, pick),
        el("div", { class: "ac2-acts" },
          rows.length ? sbtn(detail ? "자세히 닫기" : "자세히", () => { detail = !detail; draw(); }) : null,
          m.turn_id ? sbtn(evidence ? "원문/근거 닫기" : "원문/근거", () => { folded = null; evidence = evidence ? null : evidenceBox(chatId, m); draw(); }) : null,
          readOnly ? null : sbtn("수정", edit),
          readOnly ? null : sbtn(m.hold === "pin" ? "고정 풀기" : "고정", () => holdIt(m.hold === "pin" ? "" : "pin")),
          readOnly ? null : sbtn(m.hold === "mute" ? "억제 풀기" : "억제", () => holdIt(m.hold === "mute" ? "" : "mute")),
          readOnly ? null : sbtn("삭제", remove, "ac2-danger")),
        detail ? el("div", { class: "ac2-panel" }, ...rows.map(([label, v]) => el("div", {}, el("span", { class: "ac2-help" }, label + ", "), v))) : null,
        folded, evidence, slot));
    };
    let evidence = null, folded = null;
    // C18: one flag at a time, written like any other change
    const holdIt = async (hold) => {
      if (writing) { if (!slot.children.length) slot.replaceChildren(el("div", { class: "ac2-help" }, BUSY_TEXT)); return; }
      const note = msgBox();
      slot.replaceChildren(note.node);
      const r = await oneWrite(() => bridge("/v2/memories/hold", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id, hold }) }), null, note.node);
      if (!r.ok) return note.show(errText(r), false);
      m.hold = hold;
      if (!item.isConnected) return refreshShown(); // the list was drawn again meanwhile
      draw();
      note.show(HOLD_DONE[hold], true);
    };
    const edit = () => {
      if (writing) { if (!slot.children.length) slot.replaceChildren(el("div", { class: "ac2-help" }, BUSY_TEXT)); return; }
      const text = el("textarea", { class: "ac2-area ac2-wide", rows: "3", "aria-label": "기억 내용" });
      text.value = m.body;
      // what the editor showed: only what the user changes from it is sent, so
      // a card drawn before another save ended cannot write old values back
      let bodyWas = text.value, sent = false, mine = false;
      const note = msgBox();
      // more of the record (C16): the stored values by ID, read when editing
      // opens; only fields the user changed are sent, an emptied one clears
      const more = el("div", { class: "ac2-field" });
      const fields = [];
      if (m.turn_id && !m.inherited) (async () => {
        const namesRead = bridge("/v2/names?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
        const d = await bridge("/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1", { method: "GET" });
        // show the stored body unless the user already typed
        // a read answered after this editor already saved is older than that save
        if (d.ok && d.json.memory && !sent) {
          const raw = d.json.memory;
          if (text.value === bodyWas && typeof raw.body === "string") text.value = bodyWas = m.body = raw.body;
        }
        const ns = await namesRead;
        if (!d.ok || !ns.ok) { more.replaceChildren(el("div", { class: "ac2-help" }, "다른 칸은 읽지 못해 내용만 고칠 수 있어요.")); return; }
        const raw = d.json.memory || {}, names = (ns.json.names || []).filter((n) => !n.inherited || raw.about === n.id || raw.owner === n.id);
        const nameField = (key, label) => {
          const shown = Object.fromEntries(names.map((n) => [n.id, n.name]));
          if (raw[key] && !shown[raw[key]]) shown[raw[key]] = (d.json.labels && d.json.labels[raw[key]]) || raw[key];
          const s = el("select", { "aria-label": label }, el("option", { value: "" }, "없음"), ...Object.entries(shown).map(([id, name]) => el("option", { value: id }, name)));
          s.value = raw[key] || "";
          fields.push([key, s, raw[key] || "", shown]);
          return el("label", { class: "ac2-help" }, label, s);
        };
        const textField = (key, label) => {
          const i = el("input", { "aria-label": label });
          i.value = raw[key] || "";
          fields.push([key, i, raw[key] || ""]);
          return el("label", { class: "ac2-help" }, label, i);
        };
        const rows = raw.kind === "fact" ? [nameField("about", "누구/무엇에 대한"), textField("mode", "종류"), textField("slot", "항목"), textField("terms", "조건"), textField("status", "상태"), textField("scope", "적용 범위")]
          : raw.kind === "view" ? [nameField("owner", "누구의 생각"), nameField("about", "누구/무엇에 대한"), textField("aspect", "생각의 갈래")]
          : raw.kind === "event" ? [textField("time", "때"), textField("setting", "상황"), textField("outcome", "결과")] : [];
        more.replaceChildren(...(rows.length ? [el("div", { class: "ac2-label" }, "다른 칸"), ...rows, el("div", { class: "ac2-help" }, "비우면 그 칸을 지워요. 비밀 표시, 근거/연결, 효과는 여기서 고치지 않아요.")] : []));
      })();
      const saveIt = async () => {
        if (writing) return note.show(mine ? "앞의 저장이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
        note.clear();
        const req = { chat_id: chatId, id: m.id };
        if (text.value !== bodyWas) req.body = text.value;
        const changed = fields.filter(([, input, was]) => input.value !== was).map((f) => [f, f[1].value]);
        if (changed.length) req.patch = Object.fromEntries(changed.map(([f, value]) => [f[0], value]));
        if (req.body === undefined && !req.patch) return draw(); // nothing changed
        sent = mine = true;
        let r;
        try { r = await oneWrite(() => bridge("/v2/memories/edit", { method: "POST", body: JSON.stringify(req) }), null, note.node); } finally { mine = false; }
        if (!r.ok) return note.show(errText(r), false);
        if (req.body !== undefined) { m.body = req.body.trim(); bodyWas = req.body; }
        // a name field shows its name, as the list does; the list's grouping follows on its next read
        for (const [f, sent] of changed) {
          const [key, , , shown] = f;
          m[key] = shown ? (sent ? shown[sent] || sent : "") : sent;
          f[2] = sent; // the next save in this editor compares with what was saved
        }
        if (item.isConnected) draw(); else await refreshShown(); // the list was drawn again meanwhile
      };
      slot.replaceChildren(el("div", { class: "ac2-panel ac2-editing" },
        el("label", { class: "ac2-help" }, "기억 내용"), text,
        more,
        el("div", { class: "ac2-help" }, "저장하면 다음 응답부터 고친 내용이 들어가요. 효과 값과 비밀 정보, 원래 근거는 그대로예요. 이 채팅에서 갈라진 분기 채팅도 이 기억을 함께 읽어요."),
        note.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: saveIt } }, "저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? note.show("저장이 끝난 뒤 닫을 수 있어요.", false) : slot.replaceChildren()) } }, "취소"))));
    };
    const remove = () => askHere(slot, "이 기억을 지울까요? 다음 응답부터 넣지 않아요. 효과와 비밀 정보도 함께 지워지고, 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 이 턴의 마지막 기억이면 그 턴은 다시 만들어요.", "삭제", async () => {
      const onDeleted = beforeDelete && beforeDelete();
      const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id }) });
      if (r.ok) {
        const remade = (r.json && r.json.remade) || [];
        if (!item.isConnected) await refreshShown(); // the list was drawn again meanwhile
        else if (onDeleted) await onDeleted(m, item, remade);
        else if (remade.length) item.replaceChildren(el("div", { class: "ac2-msg ac2-ok" }, remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요."));
        else item.remove();
      }
      return r;
    });
    draw();
    item.setAttribute("data-memory-id", String(m.id));
    // opened from the relationship graph or 이번 턴 주입: its editor (its source and
    // evidence for a memory read from the parent chat), scrolled into view.
    // Asked for as the parent chat's, it is never edited, whichever chat's
    // list it was found in; and with the veil on, a secret one's source stays
    // folded until the reader opens it.
    if (jump) {
      if (!readOnly) edit();
      else if (m.turn_id && graphMask && (jump.secret || memorySecret(m))) { folded = el("div", { class: "ac2-help" }, "비밀 기억이라 원문과 근거를 접어 두었어요. 보려면 ‘원문/근거’를 눌러 주세요."); draw(); }
      else if (m.turn_id) { evidence = evidenceBox(chatId, m); draw(); }
      setTimeout(() => { try { if (item.isConnected && item.scrollIntoView) item.scrollIntoView({ block: "center" }); } catch (_) {} }, 0);
    }
    return item;
  }

  // The memories screen: the chat in view in three parts (기억 목록, 대화 원문,
  // 관계도). The earlier sub keys still draw what they drew (names, body and
  // the cold start), now also reached from 인물과 신체 and 채팅.
  let memorySub = "list";
  // the words the top bar's search opens the memory list with (taken once)
  let memoryFind = "";
  // This turn ("이번 턴": in the settings, not on the chat
  // screen): what the backend put in the chat's last request, in the order
  // it went, and how the previous turn's memory is going. All of it is
  // Go's record (/injection), kept while the backend runs.
  function givenRow(m, chatId) {
    const item = el("div", { class: "ac2-item" });
    const rows = memoryDetails(m);
    let open = false;
    // the memory itself, in the memories list: its editor, or what it came
    // from when it is the parent chat's (not edited here)
    const toMemory = () => { if (!screenGo) return undefined; memoryJump = jumpTo(m, chatId); memoryKind = ""; memorySub = "list"; return screenGo("memories"); };
    const draw = () => item.replaceChildren(...nodes(memoryHead(m),
      rows.length || m.id ? el("div", { class: "ac2-acts" }, ...nodes(rows.length ? sbtn(open ? "자세히 닫기" : "자세히", () => { open = !open; draw(); }) : null,
        m.id ? sbtn(m.inherited ? "기억에서 보기" : "기억에서 수정", toMemory) : null)) : null,
      open ? el("div", { class: "ac2-panel" }, ...rows.map(([label, v]) => el("div", {}, el("span", { class: "ac2-help" }, label + ", "), v))) : null));
    draw();
    return item;
  }
  // a body line put in beside the memories (Go's delivery.body_lines): a
  // state, not a memory, read in Korean with the line as sent behind 원문 보기
  const GIVEN_BODY_KIND = { body_fact: ["신체 상태", "ok", "신체 상태 (기억 아님)"], body_tendency: ["몸 변화 성향", "warn", "몸 변화 성향 (기억 아님)"], body_note: ["신체 안내", "", "신체 안내 (기억 아님)"] };
  // Only Go's payload (the bracketed clause after the person) is read: the
  // line itself carries the display name, which may hold any text, so it is
  // never parsed and is shown as it is when the payload cannot be read.
  // the one note Go writes while the latest reply is unread (lines.go), matched whole
  const BODY_PENDING_LINE = "- body note: the latest reply is not read yet; the days it moved on and the body events in it are not counted in these lines, so follow the reply where they differ";
  function givenBodyRow(b) {
    const item = el("div", { class: "ac2-item" });
    const ok = b && typeof b === "object";
    const raw = ok && typeof b.line === "string" ? b.line : "";
    const person = ok && typeof b.person === "string" ? b.person : "";
    const payload = ok && typeof b.payload === "string" ? b.payload.trim() : "";
    const kind = ok && Object.prototype.hasOwnProperty.call(GIVEN_BODY_KIND, b.kind) ? b.kind : "body_fact";
    const [badge, tone, kindText] = GIVEN_BODY_KIND[kind];
    const summary = [], tags = [tag(badge, tone)];
    if (kind === "body_note") summary.push(el("div", { class: "ac2-text" }, raw === BODY_PENDING_LINE
      ? "직전 응답의 신체 변화는 아직 반영 전이에요. 최신 응답의 날짜나 사건이 다르면 응답을 따르세요." : raw));
    else if (kind === "body_tendency") {
      const t = payload.startsWith("[felt by her") ? bodyTendencyParse("- body tendency _ " + payload) : null;
      if (!t || !(t.phase || t.groups.length)) summary.push(el("div", { class: "ac2-text" }, raw));
      else {
        const stage = bodyStageKo(t.phase, true);
        if (stage) summary.push(el("div", { class: "ac2-text" }, stage));
        summary.push(...t.groups.map((g) => el("div", {}, g.label ? el("span", { class: "ac2-help" }, g.label + " ") : null,
          el("div", { class: "ac2-tags" }, ...g.words.map(bodyWordChip)))));
        if (t.causeUnknown) summary.push(el("div", { class: "ac2-help" }, "본인은 변화만 느끼고, 임신 때문인지는 아무도 몰라요."));
        if (t.hideFrom) summary.push(el("div", { class: "ac2-help" }, "임신 변화를 숨길 상대: " + t.hideFrom));
        if (t.note) summary.push(el("div", { class: "ac2-help" }, t.note));
      }
    } else {
      // the person is passed apart, never put into the line, so a name can
      // neither change the flags nor move a birth line's clauses
      const facts = payload.startsWith("[") ? bodyFactsParse(["- body _ " + payload], null, person) : null;
      if (!facts || !(facts.parsed && (facts.phase || facts.rows.length > 0))) summary.push(el("div", { class: "ac2-text" }, raw));
      else {
        // the headline: the phase, else the first row that is not 공개 여부;
        // with neither, every row is shown and no empty headline is drawn
        const lead = facts.phase ? -1 : facts.rows.findIndex(([k]) => k !== "공개 여부");
        const head = facts.phase ? BODY_PHASE_KO[facts.phase] || facts.phase : lead >= 0 ? facts.rows[lead][0] + ": " + facts.rows[lead][1] : "";
        const rest = facts.rows.filter((_, i) => i !== lead);
        if (head) summary.push(el("div", { class: "ac2-text" }, head));
        if (rest.length || facts.notes.length) summary.push(el("div", { class: "ac2-panel" }, ...rest.map(([k, val]) => line(k, val)), ...facts.notes.map((n) => el("div", { class: "ac2-help" }, n))));
        tags.push(...facts.tags.map(([t, tn]) => tag(t, tn)));
      }
    }
    const meta = [person, kindText].filter(Boolean).join(", ");
    let open = false;
    const draw = () => item.replaceChildren(...nodes(
      el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, ...summary, el("div", { class: "ac2-meta" }, meta)), el("div", { class: "ac2-tags" }, ...tags)),
      el("div", { class: "ac2-acts" }, sbtn(open ? "원문 닫기" : "원문 보기", () => { open = !open; draw(); })),
      open ? el("div", { class: "ac2-panel ac2-pre" }, raw) : null));
    draw();
    return item;
  }
  const GEN_TAG_TONE = { acc: "acc", warn: "warn", bad: "bad" };
  // a row whose text is kept from someone: while the veil (비밀 가리기) is on
  // its text is not put on the page until the reader asks for it
  function veiledRow(secret, label, make) {
    if (!secret || !graphMask) return make();
    const item = el("div", { class: "ac2-item" });
    item.append(el("div", { class: "ac2-top", style: "align-items:center" },
      el("div", { class: "ac2-main ac2-v3-masked" }, iconSvg("lock"), label + " (가려 둠)"),
      sbtn("보기", () => item.replaceWith(make()))));
    return item;
  }
  // a body line Go marked as kept from someone (lines.go, tendency.go)
  const bodyLineSecret = (b) => !!b && /hide from|unaware/.test(String(b.payload || b.line || ""));
  // why each record went in (Go's reason per candidate), counted over one
  // delivery's stored trace: read when shown, at most WHY_PAGES pages of 100
  const WHY_PAGES = 10;
  function recordWhy(chatId, id) {
    const rows = el("div", { class: "ac2-v3-why" });
    const note = el("div", { class: "ac2-help" }, "읽는 중...");
    const box = el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "왜 골랐나요")), rows, note);
    (async () => {
      const counts = new Map();
      let cursor = 0, taken = 0, total = 0, pages = 0, whole = true;
      for (;;) {
        const r = await bridge("/v2/deliveries/candidates?chat_id=" + encodeURIComponent(chatId) + "&delivery_id=" + id + "&row_cursor=" + cursor + "&row_limit=100", { method: "GET" });
        if (!r.ok) { note.textContent = r.code === "store_failed" ? "고른 과정 기록을 읽지 못했어요." : errText(r); return; }
        const d = r.json.delivery;
        total = d.row_total;
        for (const t of d.trace || []) {
          if (t.result !== "taken") continue;
          taken++;
          const why = t.hold === "pin" ? "늘 넣기로 한 기억" : t.why === "secret" || (!t.why && t.secret) ? "비밀 기억 (등수 순)" : WHY_TEXT[t.why] || t.why || "이유 기록 없음";
          counts.set(why, (counts.get(why) || 0) + 1);
        }
        if (d.next_cursor == null) break;
        if (++pages >= WHY_PAGES) { whole = false; break; }
        cursor = d.next_cursor;
      }
      const list = [...counts].sort((a, b) => b[1] - a[1]);
      rows.replaceChildren(...list.flatMap(([why, n]) => [el("span", {}, why), el("b", { class: "ac2-num" }, n + "개"),
        el("div", { class: "ac2-meter", "aria-hidden": "true" }, el("i", { style: "width:" + Math.round(100 * n / taken) + "%" }))]));
      note.textContent = taken ? "후보 " + total + "개 가운데 " + taken + "개를 넣었어요." + (whole ? "" : " 후보가 많아 앞의 " + (WHY_PAGES * 100) + "개만 셌어요.") : "넣은 후보 기록이 없어요.";
    })().catch(recordPluginError);
    return box;
  }
  // 지난 답들: the deliveries Go keeps for this chat (the latest 50), newest
  // first; one opens to how its records were chosen
  function recordPast(chatId) {
    const list = el("div", { class: "ac2-list" });
    const note = el("div", { class: "ac2-help" }, "읽는 중...");
    const box = el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "지난 답들")), note, list);
    (async () => {
      const r = await bridge("/v2/memories/trace?chat_id=" + encodeURIComponent(chatId) + "&view=index", { method: "GET" });
      if (!r.ok) { note.textContent = errText(r); return; }
      const rows = Array.isArray(r.json && r.json.deliveries) ? r.json.deliveries.filter(Boolean) : [];
      note.textContent = rows.length ? "최근 " + rows.length + "번의 답이에요 (백엔드는 최근 50번을 남겨요). 누르면 그때 고른 과정을 볼 수 있어요." : "아직 남은 기록이 없어요.";
      for (const d of rows) {
        const detail = el("div");
        let open = false;
        const head = el("button", { type: "button", class: "ac2-v3-hist", "aria-expanded": "false" },
          el("span", {}, el("b", {}, (d.locator && d.locator.turn ? d.locator.turn + "턴" : "#" + d.id) + " 답"), el("span", { class: "ac2-help" }, " " + (d.at ? new Date(d.at).toLocaleString() : ""))),
          tag("기억 " + (d.items ?? 0) + "개", d.items ? "acc" : ""),
          el("span", { class: "ac2-help ac2-num" }, "일반 " + (d.chars ?? 0) + " / " + (d.chars_max ?? 0) + "자, 비밀 " + (d.secret_chars ?? 0) + " / " + (d.secret_max ?? 0) + "자"));
        head.addEventListener("click", () => {
          open = !open;
          head.setAttribute("aria-expanded", String(open));
          if (!open) { detail.replaceChildren(); return; }
          const trace = pickedBox(chatId, d.id);
          detail.replaceChildren(el("div", { class: "ac2-panel" }, line("그때 본 후보", (d.row_total ?? d.candidates ?? 0) + "개"), trace));
          trace.open = true;
        });
        list.append(el("div", { class: "ac2-item" }, head, detail));
      }
    })().catch(recordPluginError);
    return box;
  }
  // 자세한 기록 (UI v3, the earlier 이번 턴 주입): what the chat's last answer
  // was given, in four parts. 한눈에 holds the sizes against their ceilings
  // and, folded, the times, the cache and the backend's running state.
  let recordSub = "glance";
  const RECORD_SUBS = [["glance", "한눈에"], ["picked", "고른 과정"], ["sent", "보낸 글"], ["past", "지난 답들"]];
  async function turnTab(body) {
    const msg = msgBox();
    const chatId = (await chatInView()).id;
    if (!chatId) { body.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
    // only the latest read of this pane draws
    const mine = body.recordRead = (body.recordRead || 0) + 1;
    const current = () => body.recordRead === mine && (!body.screenCurrent || body.screenCurrent());
    const refresh = sbtn("새로고침", async () => { body.replaceChildren(); await turnTab(body); });
    const tabs = el("div", { class: "ac2-seg", role: "group", "aria-label": "자세한 기록 갈래" });
    const holder = el("div", { class: "ac2-section" });
    // a part is made when first shown and kept while this record is
    const views = {}, made = {};
    const show = (k) => {
      if (!views[k]) k = "glance";
      recordSub = k;
      tabs.replaceChildren(...RECORD_SUBS.map(([key, label]) => el("button", { type: "button", "aria-pressed": String(key === k), on: { click: () => show(key) } }, label)));
      if (!made[k]) made[k] = el("div", { class: "ac2-section" }, ...nodes(...views[k]()));
      holder.replaceChildren(made[k]);
    };
    // 걸린 시간과 캐시: this request's own numbers first (lead), then the
    // backend's running state (the five steps, memory, the cache monitor,
    // turns waiting or failed), read when the fold is opened
    const opsFold = (...lead) => {
      const ops = el("div", { class: "ac2-section" });
      ops.screenCurrent = current;
      let started = false;
      const fold = dashFold("timing", "걸린 시간과 캐시 보기", ...nodes(...lead),
        el("div", { class: "ac2-row" }, sbtn("캐시 모니터 설정 열기 (분량과 자리)", () => screenGo && screenGo("delivery"))), ops);
      const load = () => { if (!fold.open || started) return; started = true; statusTab(ops).catch(recordPluginError); };
      fold.addEventListener("toggle", load);
      load();
      return fold;
    };
    views.past = () => [recordPast(chatId)];
    body.append(el("div", { class: "ac2-v3-pagehead" },
      el("div", {}, el("h1", {}, "자세한 기록"), el("div", { class: "ac2-help" }, "이번 답에 무엇을 왜 넣었는지 그대로 보여 줘요.")), tabs), holder, el("div", { class: "ac2-row" }, refresh), msg.node);
    const r = await bridge("/v2/deliveries/latest?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
    if (!current()) return;
    if (!r.ok) {
      views.glance = views.picked = views.sent = () => [el("div", { class: "ac2-msg ac2-err" }, errText(r))];
      return show(recordSub);
    }
    const v = r.json.delivery, g = v.generation;
    let genBox = null;
    if (g) {
      const [text, tone] = HUD_GEN[g.state] || [HUD_STATE[g.state] || g.state, "gray"];
      const bits = [g.state === "done" && g.count != null ? g.count + "개 만듦" : "", g.elapsed_ms != null ? (g.elapsed_ms / 1000).toFixed(1) + "초" : "", g.detail ? WARNING_TEXT[g.detail] || g.detail : ""].filter(Boolean);
      genBox = el("div", { class: "ac2-box" }, el("div", { class: "ac2-top", style: "align-items:center" },
        el("div", { class: "ac2-main" }, el("div", { class: "ac2-label" }, "직전 " + g.turn + "턴 기억 만들기"), bits.length ? el("div", { class: "ac2-meta" }, bits.join(", ")) : null),
        tag(text.replace(/^직전 턴 /, ""), GEN_TAG_TONE[tone])),
        g.next_at ? el("div", { class: "ac2-help" }, "다음 시도 " + clock(g.next_at) + ", 대화는 그대로 이어져요.") : null);
    }
    if (v.none) {
      views.glance = () => [el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "넣은 기억"),
        el("div", { class: "ac2-help" }, "백엔드가 켜진 뒤 이 채팅에서 아직 기억을 넣지 않았어요. 다음 응답을 받으면 여기에 보여요.")), genBox, opsFold()];
      views.picked = views.sent = () => [el("div", { class: "ac2-v3-empty" }, "아직 넣은 기억이 없어 보여 줄 기록이 없어요.")];
      return show(recordSub);
    }
    const mems = v.memories || [];
    // four ceilings kept apart (Go's): general, secret, body facts, tendencies
    const ceil = r.json.ceilings || {};
    const fc = r.json.feature_ceilings || {};
    const FEATURE_TEXT = { wide_general_candidate_chars: "전처리 일반 후보 (자)", wide_secret_candidate_chars: "전처리 비밀 후보 (자)", decision_context_turns: "판정 모델이 읽는 턴", decision_concurrency: "판정 동시 요청", deadline_seconds: "전처리 제한 시간 (초)" };
    const featureBox = fc.narrative != null || fc.preprocessing ? el("details", { class: "ac2-box" }, el("summary", { class: "ac2-label" }, "전처리와 서사 가이드 예산"),
      fc.narrative != null ? line("서사 가이드 상한 (자)", fc.narrative) : null,
      ...Object.entries(fc.preprocessing || {}).map(([k, n]) => line(FEATURE_TEXT[k] || k, n))) : null;
    const cm = r.json.cache_monitor;
    const usage = cm && cm.usage;
    const cacheBox = cm ? el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "이 요청의 캐시"),
      line("실측 사용량", USAGE_STATUS_TEXT[cm.usage_status] || cm.usage_status || "꺼짐"),
      line("캐시된 입력 / 전체 입력", usageTokensText(usage, cm.cache_cost)),
      ...cacheCostText(cm.cache_cost).slice(1).map((l) => el("div", { class: "ac2-help" }, l)),
      cm.guard ? line(CACHE_ESTIMATE_TITLE, cacheGuardText(cm.guard).label) : null,
      cm.guard && cm.guard.prefix_match_pct != null ? line("기억을 넣기 전 앞부분 일치율", Math.round(cm.guard.prefix_match_pct) + "%") : null,
      ...wireLines(cm.guard).map(([label, text]) => line(label, text)),
      cm.guard && cm.guard.wire_prefix_pct != null ? el("div", { class: "ac2-help" }, "실제 전송 값은 이 요청 바로 앞에 보낸 요청에서 잰 거예요.") : null,
      cm.system_hoist_risk ? el("div", { class: "ac2-warn" }, CACHE_REASON.pocketrisu_system_hoisted) : null,
      el("div", { class: "ac2-help" }, "넣은 자리만으로 캐시 적중을 판단하지 않아요.")) : null;
    // UI v2.2: the ceilings as cards (used / ceiling, what is left), then the
    // memories put in beside this request's summary
    const cap = (label, used, max, tone) => {
      const u = Number(used) || 0, m = Number(max) || 0;
      const pct = m > 0 ? Math.min(100, Math.round((u / m) * 100)) : 0;
      const left = m >= u ? "여유 " + (m - u).toLocaleString("en-US") + "자" : (u - m).toLocaleString("en-US") + "자 초과";
      return el("section", { class: "ac2-cap" },
        el("div", { class: "ac2-kv" }, el("b", {}, label), el("small", { class: m >= u ? "ac2-t-ok" : "ac2-t-warn" }, left)),
        el("div", { class: "ac2-big" }, u.toLocaleString("en-US"), el("small", { class: "ac2-t-mute", style: "font-size:14px;font-weight:500" }, "/ " + m.toLocaleString("en-US") + "자")),
        el("div", { class: "ac2-meter", role: "img", "aria-label": label + " " + pct + "%" }, el("i", { style: "width:" + pct + "%", ...(tone ? { "data-tone": tone } : {}) })));
    };
    // the narrative guide has a ceiling of its own, shown only when it ran
    const narr = v.narrative && (v.narrative.level || v.narrative.guide) ? v.narrative : null;
    const caps = el("div", { class: "ac2-caps" },
      cap("일반 기억", v.chars, ceil.general ?? v.chars_max), cap("비밀", v.secret_chars, ceil.secret ?? v.secret_max, "vio"),
      ...(ceil.body != null ? [cap("몸 상태", v.body_fact_chars ?? 0, ceil.body, "ok")] : []),
      ...(ceil.tendency != null ? [cap("몸 변화 성향", v.tendency_chars ?? 0, ceil.tendency, "warn")] : []),
      ...(narr ? [cap("서사 가이드", narr.chars ?? 0, narr.chars_max ?? fc.narrative ?? 0)] : []));
    // the memories put in, filtered by kind on this screen only
    // the body lines went in after the memories, in this order (not memories)
    const bodyLines = Array.isArray(v.body_lines) ? v.body_lines : [];
    // a read error leaves mems empty while Go still put v.items memories in
    const hadMems = mems.length > 0 || v.items > 0;
    const KIND_SEG = [["", "전체"], ["event", "사건"], ["fact", "사실"], ["view", "주관"], ...(bodyLines.length ? [["body", "신체"]] : [])];
    let kindShown = "";
    const seg = el("div", { class: "ac2-seg", role: "group", "aria-label": "기억 종류" });
    const listBox = el("div", {});
    const drawList = () => {
      seg.replaceChildren(...KIND_SEG.map(([k, label]) => el("button", { type: "button", "aria-pressed": String(k === kindShown), on: { click: () => { kindShown = k; drawList(); } } },
        label + " " + (k === "" ? mems.length + bodyLines.length : k === "body" ? bodyLines.length : mems.filter((m) => m.kind === k).length))));
      // a secret's text waits behind the veil (비밀 가리기), row by row
      const rowsOf = (list) => list.map((m) => veiledRow(memorySecret(m), m.turn + "턴의 비밀 기억", () => givenRow(m, chatId)));
      const bodyRows = () => bodyLines.map((b) => veiledRow(bodyLineSecret(b), "숨기는 몸 상태", () => givenBodyRow(b)));
      const shown = kindShown === "" ? [...rowsOf(mems), ...bodyRows()]
        : kindShown === "body" ? bodyRows() : rowsOf(mems.filter((m) => m.kind === kindShown));
      listBox.replaceChildren(shown.length ? el("div", { class: "ac2-list" }, ...shown)
        : el("div", { class: "ac2-help" }, v.read_error && kindShown === "" ? "기억 내용을 읽지 못했어요." + (v.block ? " ‘보낸 글’에서 전체 원문을 볼 수 있어요." : "")
          : hadMems || bodyLines.length ? "이 종류로 넣은 항목은 없어요." : "이번 요청에 맞는 기억이 없어 넣지 않았어요."));
    };
    drawList();
    const listHelp = hadMems && bodyLines.length ? "넣은 순서대로예요. 기억은 아니지만 신체 항목 " + bodyLines.length + "건도 함께 들어갔어요."
      : hadMems ? "넣은 순서대로예요." : bodyLines.length ? "이번 요청에 넣은 기억은 없고, 신체 항목 " + bodyLines.length + "건이 들어갔어요." : "";
    // 한눈에: how much went in, why, and each size against its ceiling
    const sizeAll = (Number(v.chars) || 0) + (Number(v.secret_chars) || 0) + (Number(v.body_fact_chars) || 0) + (Number(v.tendency_chars) || 0) + (narr ? Number(narr.chars) || 0 : 0);
    const prefixPct = v.prefix && v.prefix.chars > 0 ? Math.min(100, Math.round(100 * v.prefix.same_chars / v.prefix.chars)) : null;
    views.glance = () => [
      el("section", { class: "ac2-card2" },
        el("div", { class: "ac2-cardhead" }, el("h2", {}, "기억 " + v.items + "개" + (bodyLines.length ? "와 몸 상태 " + bodyLines.length + "줄을" : "를") + " 넣었어요"),
          el("b", { class: "ac2-t-acc ac2-num", ...(v.total_ms != null ? { title: v.total_ms + "ms" } : {}) }, v.total_ms != null ? hudStageTime(v.total_ms) : "")),
        line("시각", clock(v.at) || "기록 없음"),
        line("넣은 글 크기", v.block_chars != null ? Number(v.block_chars).toLocaleString("en-US") + "자 (보낸 글 전체)" : sizeAll.toLocaleString("en-US") + "자 (종류별 합)"),
        line("직전 턴 질의", RECENT_QUERY_TEXT[v.recent_query_used] || "미관측"),
        ceil.body != null && (v.body_fact_chars == null || v.tendency_chars == null) ? el("div", { class: "ac2-help" }, "이 기록에는 신체나 성향 글자 수가 없어 0으로 보여요(이전 판의 기록).") : null,
        v.warning ? el("div", { class: "ac2-warn" }, "고른 방식, " + (WARNING_TEXT[v.warning] || v.warning)) : null,
        v.read_error ? el("div", { class: "ac2-help" }, "기억 내용을 읽지 못했어요. 넣은 원문은 ‘보낸 글’에서 볼 수 있어요.") : null),
      v.delivery_id ? recordWhy(chatId, v.delivery_id) : null,
      caps,
      el("div", { class: "ac2-help" }, "상한은 채울 목표가 아니에요. 맞는 기억만 넣고 남는 자리는 비워 둬요."),
      genBox,
      opsFold(
        stageText(v.stages) ? line("단계별 시간", stageText(v.stages)) : null,
        el("div", { class: "ac2-field" }, line("직전 요청과 같은 앞부분", prefixText(v.prefix)),
          prefixPct != null ? el("div", { class: "ac2-meter", role: "img", "aria-label": "앞부분 일치 " + prefixPct + "%" }, el("i", { style: "width:" + prefixPct + "%", "data-tone": "ok" })) : null),
        cacheBox, featureBox)];
    // 고른 과정: what went in, then every candidate Go weighed
    views.picked = () => {
      const trace = v.delivery_id ? pickedBox(chatId, v.delivery_id) : null;
      if (trace) setTimeout(() => { trace.open = true; }, 0); // once it is on the page, so its first read starts
      return [el("section", { class: "ac2-card2" },
        el("div", { class: "ac2-cardhead" }, el("h2", {}, "넣은 기억 " + v.items + "개" + (bodyLines.length ? " (신체 " + bodyLines.length + "건 포함)" : "")), mems.length || bodyLines.length ? seg : null),
        el("div", { class: "ac2-help" }, listHelp), listBox),
        trace ? el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "후보에서 고른 과정")), trace)
          : el("div", { class: "ac2-v3-empty" }, "이 기록에는 고른 과정이 남아 있지 않아요.")];
    };
    // 보낸 글: the block as it went, and the narrative guide. A block that
    // holds a secret stays off the page while the veil is on.
    views.sent = () => {
      const secretIn = v.secret_chars > 0 || mems.some(memorySecret) || bodyLines.some(bodyLineSecret);
      const shown = el("div");
      const said = el("span", { class: "ac2-help", role: "status" });
      let open = !(secretIn && graphMask);
      const copy = sbtn("복사", async () => {
        let ok = false;
        try { await navigator.clipboard.writeText(v.block); ok = true; } catch (_) {
          try {
            const sel = document.getSelection(), range = document.createRange();
            range.selectNodeContents(shown);
            sel.removeAllRanges();
            sel.addRange(range);
            ok = document.execCommand("copy");
          } catch (_) { ok = false; }
        }
        said.textContent = ok ? "복사했어요." : "자동 복사가 막혀 있어요. 선택된 글을 직접 복사해 주세요.";
      });
      const draw = () => {
        copy.disabled = !open;
        shown.replaceChildren(open ? el("div", { class: "ac2-v3-block ac2-panel" }, v.block)
          : el("div", { class: "ac2-panel" }, el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), "비밀이 들어 있어 가려 두었어요. 복사도 막아 두었어요."),
            el("div", { class: "ac2-acts" }, sbtn("가린 글 보기", () => { open = true; draw(); }))));
      };
      draw();
      return [v.block ? el("section", { class: "ac2-card2" },
          el("div", { class: "ac2-cardhead" }, el("h2", {}, "보낸 글 그대로"), el("div", { class: "ac2-acts" }, said, copy)),
          el("div", { class: "ac2-help" }, "기억 자리에 넣어 모델에 보낸 글이에요."), shown)
        : el("div", { class: "ac2-v3-empty" }, v.read_error ? "기억 내용을 읽지 못했어요." : "이 기록에는 보낸 글이 남아 있지 않아요."),
        v.narrative ? narrBox(v.narrative) : null];
    };
    show(recordSub);
  }
  // the narrative guide sent and the input as written and as sent (E03)
  function narrBox(n) {
    const [, title, detail, tone] = narrLine(n);
    return el("div", { class: "ac2-box" }, el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, title), tone ? tag("확인 필요", "warn") : null),
      el("div", { class: "ac2-help" }, detail),
      n.guide_error || n.input_error ? el("div", { class: "ac2-help" }, [n.guide_error, n.input_error].filter(Boolean).join(", ")) : null,
      n.guide_text ? el("details", { class: "ac2-ver" }, el("summary", {}, "넣은 서사 가이드 보기"), el("div", { class: "ac2-pre ac2-panel" }, n.guide_text)) : null,
      n.input_after ? el("details", { class: "ac2-ver" }, el("summary", {}, "입력 원문과 다듬은 글"),
        el("div", { class: "ac2-panel" }, el("div", { class: "ac2-label" }, "쓴 글"), el("div", { class: "ac2-pre" }, n.input_before || ""), el("div", { class: "ac2-label" }, "보낸 글"), el("div", { class: "ac2-pre" }, n.input_after))) : null);
  }
  // How Go chose (C21): every candidate it weighed for that request, a page
  // at a time from the stored record; read only when opened.
  // over_ceiling is decided when the budget is first filled; scene contrast
  // removes afterwards and never refills, so it is not "budget left over".
  const PICK_TEXT = { taken: ["넣음", "acc"], over_ceiling: ["순위에서 밀림", ""], parent_not_taken: ["근거 사건이 안 들어가 빠짐", ""], contrast_removed: ["장면 대비 단계에서 빠짐", ""], not_chosen: ["전처리에서 고르지 않음", ""] };
  // why (1.2): the reason Go gives for a general-lane row; "secret" rows keep the rank
  const WHY_TEXT = { input_fact: "입력에 나온 대상의 현재 사실", called: "입력/직전 턴에 나온 대상", returning: "다시 나온 대상의 지난 장면", here: "지금 장소의 규칙",
    roster: "최근 대화에 나온 인물", selected: "단어/장면/연결로 찾음", with_event: "함께 들어간 사건의 사실" };
  function pickedBox(chatId, id) {
    const list = el("div", { class: "ac2-list" });
    const note = el("div", { class: "ac2-help" });
    const more = el("div", { class: "ac2-row" });
    let cursor = 0, shown = 0, started = false, pushed = false, removed = false;
    const load = async () => {
      more.replaceChildren();
      const r = await bridge("/v2/deliveries/candidates?chat_id=" + encodeURIComponent(chatId) + "&delivery_id=" + id + "&row_cursor=" + cursor + "&row_limit=50", { method: "GET" });
      // a failed read keeps what was shown and can be asked again from the same place
      if (!r.ok) { note.textContent = r.code === "store_failed" ? "고른 과정 기록을 읽지 못했어요." : errText(r); more.append(sbtn("다시 시도", load)); return; }
      const d = r.json.delivery;
      for (const t of d.trace || []) {
        // C18 a pinned row is not ranked: it goes first into its budget
        const pin = t.hold === "pin";
        const [text, tone] = pin && t.result === "over_ceiling" ? ["예산에 들어가지 못함", ""] : PICK_TEXT[t.result] || [t.result, ""];
        const general = t.why && t.why !== "secret";
        const bits = [t.id, KIND_TEXT[t.kind] || t.kind, t.turn ? t.turn + "턴" : "", pin ? "고정, 순위 없이 예산에 먼저" : general ? WHY_TEXT[t.why] || t.why : "등수 합 " + t.rank, t.size ? t.size + "자" : "",
          t.unrelated != null ? "판정 관계없음 " + Math.round(t.unrelated * 100) + "%" : "", t.ai_unrelated != null ? "AI " + (t.ai_unrelated ? "관계없음" : "관계있음") : ""].filter(Boolean);
        list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main ac2-meta" }, bits.join(", ")), pin ? tag("고정", "acc") : null, t.secret ? tag("비밀", "vio") : null, tag(text, tone))));
        shown++;
        if (t.result === "over_ceiling") pushed = true;
        if (t.result === "contrast_removed") removed = true;
      }
      note.textContent = "후보 " + d.row_total + "개 중 " + shown + "개, 위에서부터 Go가 본 순서예요. 일반 기억은 고른 이유를, 비밀 기억은 등수 합(작을수록 앞)을 보여 줘요." +
        (pushed ? " '순위에서 밀림'은 처음 예산을 채울 때 자리가 없던 기억이에요." : "") +
        (removed ? " 장면 대비로 뺀 자리는 다른 기억으로 다시 채우지 않아요." : "");
      if (d.next_cursor != null) { cursor = d.next_cursor; more.append(sbtn("더 보기", load)); }
    };
    const box = el("details", { class: "ac2-ver" }, el("summary", {}, "고른 과정 보기"), el("div", { class: "ac2-panel" }, note, list, more));
    box.addEventListener("toggle", () => { if (box.open && !started) { started = true; load(); } });
    return box;
  }

  async function memoriesTab(body) {
    // taken before anything can end this early, so it never opens a memory later
    const jump = memoryJump;
    memoryJump = null;
    const msg = msgBox();
    const open = await chatInView();
    const chatId = open.id;
    if (!chatId) { body.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
    const part = el("div", { class: "ac2-field", style: "gap:14px" });
    const subs = [["list", "기억 목록"], ["raw", "대화 원문"], ["graph", "관계도"]];
    const nav = el("nav", { class: "ac2-sub", "aria-label": "기억 소분류" });
    const trace = el("div");
    const go = async (k, open1) => {
      if (k === "turns") k = "raw";
      memorySub = k;
      nav.replaceChildren(...subs.map(([key, label]) => el("button", { type: "button", class: "ac2-subtab", "aria-pressed": String(key === k), on: { click: () => go(key) } }, label)));
      // leaving 관계도 takes its SVG out of the page with the part
      part.replaceChildren();
      trace.hidden = k !== "list";
      if (k === "list") await memoryList(part, chatId, open1);
      else if (k === "raw") part.append(memoryTurnsBox(chatId));
      else if (k === "graph") part.append(graphView(chatId, (r) => { memoryKind = ""; return go("list", jumpTo(r, chatId)); }));
      else if (k === "names") part.append(memoryNamesBox(chatId));
      else if (k === "body") part.append(memoryBodyBox(chatId));
      else part.append(coldStart(chatId, open.name), hypaImport(chatId, open.name));
    };
    const enc = encodeURIComponent(chatId);
    // the latest 50 requests: which carried memories, as a strip, then each
    trace.append(viewDetails("기억 조회 기록 (최근 50회)", "/v2/memories/trace?chat_id=" + enc, (v) => {
      const list = (v.deliveries || []).slice(0, 50);
      const cells = list.map((d) => el("i", { "data-hit": String((d.ids || []).length > 0), title: "#" + d.delivery_id + " " + (d.ids || []).length + "개" }));
      return [el("div", { class: "ac2-heat", role: "img", "aria-label": "최근 " + list.length + "회 중 기억을 넣은 요청 " + list.filter((d) => (d.ids || []).length).length + "회" }, ...cells),
        ...list.map((d) => line(clock(d.at) + " #" + d.delivery_id, (d.ids || []).length + "개"))];
    }));
    body.append(nav, part, msg.node, trace);
    await go(memorySub, jump);
  }

  // UI v2.2 관계도 (/v2/memories/graph), drawn with createElementNS. A
  // barrier is what Go lists as concealment only: a secret two people share is
  // drawn as shared, not as a barrier. Selection, the current scene, places
  // and the barrier focus change the view only; nothing is stored or chosen.
  // The veil (비밀 가림막) follows Go's mask_title / mask_editor / mask_detail.
  // graphEgo: null follows the cast (8 or more spreads the focused one's
  // neighbours around it), true or false is the reader's choice; graphLinks
  // narrows the lines drawn (all, 2 or more records, secret boundaries only)
  let graphMask = true, graphPlaces = false, graphOther = false, graphScene = false, graphSecrets = false, graphEgo = null, graphLinks = "all";
  // node spacing in the overview: "normal" (1) or "wide" (1.45)
  let graphSpread = "normal";
  // what 인물 asked the graph to open with: { chatId, focus: "node:<id>" | "edge:<a>~<b>" }
  let graphAsk = null;
  // a node's kind on the map: a person (Go's memory.PersonType names), a
  // place, or anything else Go sends with include_other (group, item, ...)
  function nodeCategory(n) {
    if (n && n.type === "place") return "place";
    if (!n || !n.type || n.type === "person" || n.type === "character" || n.type === "human") return "person";
    return "other";
  }
  // where each node sits, and the drawing's size. The ego view puts the
  // focused node in the middle with only its direct neighbours around it (two
  // rings past 14; the rest are not drawn). The overview is a deterministic
  // spring layout (no randomness): pairs push apart at short range, linked
  // pairs pull together with a stiffness shared out by degree, a wide-set
  // pull keeps loners near, and a last pass keeps every pair at least
  // (rad + rad + 66) * spread apart, so the same cast and lines always land
  // the same way. `spread` (1, or 1.45 for 넓게) scales every distance.
  function graphLayout(nodes, focusNodeId, egoMode, edges, spread = 1) {
    const at = new Map();
    spread = Number.isFinite(spread) && spread > 0 ? spread : 1;
    const people = nodes.filter((n) => nodeCategory(n) === "person");
    const idOrder = (a, b) => (String(a) < String(b) ? -1 : String(a) > String(b) ? 1 : 0);
    if (egoMode && focusNodeId && nodes.some((n) => n.id === focusNodeId)) {
      const byId = new Map(nodes.map((n) => [n.id, n]));
      const near = [...new Set((edges || []).filter((e) => e.from === focusNodeId || e.to === focusNodeId)
        .map((e) => (e.from === focusNodeId ? e.to : e.from)))].filter((id) => id !== focusNodeId && byId.has(id));
      const nodeR = near.length + 1 > 12 ? 28 : 34;
      const radOf = (id) => (nodeCategory(byId.get(id)) === "person" ? nodeR : 52);
      // each neighbour takes an arc as wide as the widest one, so none can touch
      const arc = (list) => list.length * (Math.max(nodeR, ...list.map(radOf)) * 2 + 42 * spread);
      const rings = near.length > 14 ? [near.slice(0, Math.floor(near.length * 0.4)), near.slice(Math.floor(near.length * 0.4))] : [near];
      let R = 0, outer = 0;
      const radii = rings.map((list, i) => {
        const need = list.length ? Math.ceil(arc(list) / (2 * Math.PI)) : 0;
        R = i === 0 ? Math.max(list.length ? Math.round(170 * spread) : 0, need) : Math.max(R + 155 * spread, need);
        outer = Math.max(outer, R);
        return R;
      });
      const w = Math.max(640, Math.round((outer + 52 + 40) * 2)), h = Math.max(460, Math.round((outer + 52 + 34) * 2));
      at.set(focusNodeId, { x: w / 2, y: h / 2 });
      rings.forEach((list, ri) => list.forEach((id, i) => {
        const a = (2 * Math.PI * (i + (ri ? 0.5 : 0))) / list.length;
        at.set(id, { x: w / 2 + radii[ri] * Math.sin(a), y: h / 2 - radii[ri] * Math.cos(a) });
      }));
      return { at, w, h, nodeR, ego: true };
    }
    const nodeR = people.length > 12 ? 28 : 34;
    const rad = (n) => (nodeCategory(n) === "person" ? nodeR : 52);
    const N = nodes.length;
    if (N <= 2) {
      const w = 640, h = 460;
      if (N === 1) at.set(nodes[0].id, { x: w / 2, y: h / 2 });
      if (N === 2) { at.set(nodes[0].id, { x: w / 2 - 130 * Math.min(spread, 1.2), y: h / 2 }); at.set(nodes[1].id, { x: w / 2 + 130 * Math.min(spread, 1.2), y: h / 2 }); }
      return { at, w, h, nodeR, ego: false };
    }
    const count = (e) => (e.shared || []).length + (e.partial || []).length + (e.concealment || []).length;
    const deg = new Map();
    for (const e of edges || []) for (const id of [e.from, e.to]) deg.set(id, (deg.get(id) || 0) + 1);
    const CAT = { person: 0, place: 1, other: 2 };
    const order = nodes.slice().sort((a, b) => (deg.get(b.id) || 0) - (deg.get(a.id) || 0) || CAT[nodeCategory(a)] - CAT[nodeCategory(b)] || idOrder(a.id, b.id));
    const index = new Map(order.map((n, i) => [n.id, i]));
    const rs = order.map(rad);
    // golden-angle spiral seed on a landscape ellipse: spread at once, no symmetry to lock into
    const xs = order.map((_, i) => 92 * spread * Math.sqrt(i + 1) * Math.cos(i * 2.3999632) * 1.25);
    const ys = order.map((_, i) => 92 * spread * Math.sqrt(i + 1) * Math.sin(i * 2.3999632) * 0.85);
    const dg = order.map((n) => deg.get(n.id) || 0);
    // springs: the rest length grows with how crowded the pair is, and the
    // stiffness is shared out by degree, so a node with 16 lines is not
    // pulled 16 times as hard into the middle
    const springs = [];
    for (const e of edges || []) {
      const a = index.get(e.from), b = index.get(e.to);
      if (a === undefined || b === undefined || a === b) continue;
      const L = (rs[a] + rs[b] + 105 + Math.min(95, 10 * Math.sqrt((dg[a] + dg[b]) / 2))) * spread;
      const k = (0.14 / Math.sqrt(Math.max(1, dg[a]) * Math.max(1, dg[b]))) * (1 + 0.25 * Math.log1p(Math.max(1, count(e))));
      springs.push([a, b, k, L]);
    }
    const fx = new Float64Array(N), fy = new Float64Array(N);
    const ITER = 140;
    for (let iter = 0; iter < ITER; iter++) {
      const step = 1 - iter / ITER;
      fx.fill(0); fy.fill(0);
      // short-range repulsion: a firm push inside the buffer, an inverse
      // square outside it (strong nearby, next to nothing far away)
      for (let i = 0; i < N; i++) {
        for (let j = i + 1; j < N; j++) {
          let dx = xs[j] - xs[i], dy = ys[j] - ys[i], d = Math.hypot(dx, dy);
          if (d < 0.01) { dx = 0.01 * (j - i); dy = 0.01; d = Math.hypot(dx, dy); }
          const want = (rs[i] + rs[j] + 108) * spread;
          const f = Math.min(18, (22000 * spread * spread) / (d * d)) + (d < want ? (want - d) * 0.55 : 0);
          const ux = dx / d, uy = dy / d;
          fx[i] -= ux * f; fy[i] -= uy * f; fx[j] += ux * f; fy[j] += uy * f;
        }
      }
      for (const [a, b, k, L] of springs) {
        const dx = xs[b] - xs[a], dy = ys[b] - ys[a], d = Math.hypot(dx, dy) || 0.01;
        // past 1.45x the rest length a gentle extra pull keeps loose ends near their group
        const f = k * (d - L) + (d > L * 1.45 ? (d - L * 1.45) * 0.05 : 0), ux = dx / d, uy = dy / d;
        fx[a] += ux * f; fy[a] += uy * f; fx[b] -= ux * f; fy[b] -= uy * f;
      }
      // landscape gravity: the vertical pull is stronger, so the whole sits
      // wide like the canvas; nodes with one line or none are held a bit closer
      const lim = 4 + 36 * step;
      for (let i = 0; i < N; i++) {
        const g = dg[i] <= 1 ? 1.35 : 1;
        let mx = fx[i] - xs[i] * 0.022 * g, my = fy[i] - ys[i] * 0.036 * g;
        const m = Math.hypot(mx, my);
        if (m > lim) { mx *= lim / m; my *= lim / m; }
        xs[i] += mx * step; ys[i] += my * step;
      }
    }
    // hard spacing: every pair at least (rad + rad + 66) * spread apart (5 passes, more while any still touch)
    const gap = (i, j) => Math.round((rs[i] + rs[j] + 66) * spread);
    for (let pass = 0, moved = true; pass < 5 || (moved && pass < 60); pass++) {
      moved = false;
      for (let i = 0; i < N; i++) {
        for (let j = i + 1; j < N; j++) {
          let dx = xs[j] - xs[i], dy = ys[j] - ys[i], d = Math.hypot(dx, dy);
          if (d < 0.01) { dx = 0.01 * (j - i); dy = 0.01; d = Math.hypot(dx, dy); }
          const minD = gap(i, j);
          if (d >= minD) continue;
          const push = (minD - d) / 2 + 0.5, ux = dx / d, uy = dy / d;
          xs[i] -= ux * push; ys[i] -= uy * push; xs[j] += ux * push; ys[j] += uy * push;
          moved = true;
        }
      }
    }
    // Finish any residual collisions without moving nodes already checked.
    // At each fixed y, earlier nodes exclude horizontal intervals.
    for (let i = 1; i < N; i++) {
      const blocked = [];
      for (let j = 0; j < i; j++) {
        const minD = gap(i, j), dy = ys[i] - ys[j];
        if (Math.abs(dy) >= minD) continue;
        const half = Math.sqrt(minD * minD - dy * dy);
        blocked.push([xs[j] - half, xs[j] + half]);
      }
      blocked.sort((a, b) => a[0] - b[0]);
      for (const [left, right] of blocked) if (xs[i] > left && xs[i] < right) xs[i] = right + 0.1;
    }
    // fit the drawing round the nodes, with room to spare
    let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
    for (let i = 0; i < N; i++) {
      minX = Math.min(minX, xs[i] - rs[i]); maxX = Math.max(maxX, xs[i] + rs[i]);
      minY = Math.min(minY, ys[i] - rs[i]); maxY = Math.max(maxY, ys[i] + rs[i]);
    }
    const pad = 58, spanX = maxX - minX, spanY = maxY - minY;
    const w = Math.max(640, Math.round(spanX + pad * 2)), h = Math.max(460, Math.round(spanY + pad * 2));
    const ox = (w - spanX) / 2 - minX, oy = (h - spanY) / 2 - minY;
    order.forEach((n, i) => at.set(n.id, { x: xs[i] + ox, y: ys[i] + oy }));
    return { at, w, h, nodeR, ego: false };
  }
  function graphView(chatId, jump) {
    const box = el("div", { class: "ac2-section ac2-v3-graph" });
    const note = msgBox();
    const stats = el("div", { class: "ac2-stats" });
    const mapCard = el("section", { class: "ac2-card ac2-relmap" });
    const panel = el("section", { class: "ac2-box ac2-relpanel", "aria-live": "polite" });
    // the person or line 인물 asked to open here (taken once)
    let data = null, focus = graphAsk && graphAsk.chatId === chatId ? graphAsk.focus : "", reads = 0;
    graphAsk = null;
    const f2 = (n) => n.toFixed(1);
    // the map's own view (pan and zoom, in the drawing's units), kept while
    // the layout stays; a press that moved 5px or more is a drag, not a click
    const view = { x: 0, y: 0, k: 1 };
    let dragged = false, frame = { w: 600, h: 452 }, layoutKey = "", vp = null, svgNow = null, egoSwitch = null;
    // nodes the reader dragged (id -> {x, y} in drawing units), kept for this
    // layout only; the drawn node groups and lines, so a drag moves them in place
    const customPos = new Map(), nodeEls = new Map(), nodeIdOf = new Map(), wires = [];
    let nodeDrag = null, posOf = () => null;
    const stage = el("div", { class: "ac2-relstage" });
    const zoomRead = el("span", { class: "ac2-rel-zoom", "aria-live": "off", title: "확대 비율" }, "100%");
    const applyView = () => {
      if (vp) vp.setAttribute("transform", "translate(" + f2(view.x) + " " + f2(view.y) + ") scale(" + view.k.toFixed(3) + ")");
      zoomRead.textContent = Math.round(view.k * 100) + "%";
    };
    const zoomAt = (vx, vy, k) => {
      k = Math.min(4, Math.max(0.3, k));
      view.x = vx - ((vx - view.x) * k) / view.k;
      view.y = vy - ((vy - view.y) * k) / view.k;
      view.k = k;
      applyView();
    };
    const zoomBy = (f) => zoomAt(frame.w / 2, frame.h / 2, view.k * f);
    let fitAnim = 0;
    const fitView = () => { fitAnim++; view.x = 0; view.y = 0; view.k = 1; applyView(); };
    // the same fit, eased over a moment (double-click on the background)
    const fitSmooth = () => {
      if (typeof requestAnimationFrame !== "function") return fitView();
      const run = ++fitAnim, from = { ...view }, t0 = Date.now();
      const tick = () => {
        if (run !== fitAnim) return;
        const t = Math.min(1, (Date.now() - t0) / 240), s = 1 - Math.pow(1 - t, 3);
        view.x = from.x * (1 - s); view.y = from.y * (1 - s); view.k = from.k + (1 - from.k) * s;
        applyView();
        if (t < 1) requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
    };
    // 맞춤 also puts dragged nodes back where the layout placed them
    const unpin = () => { if (customPos.size) { customPos.clear(); drawMap(); } };
    stage.addEventListener("dblclick", (e) => {
      if (e.target && e.target.closest && e.target.closest("[data-graph]")) return;
      e.preventDefault();
      unpin();
      fitSmooth();
    });
    // a point on the screen in the drawing's units (the whole viewBox is shown, centred)
    const toView = (clientX, clientY) => {
      const r = (svgNow || stage).getBoundingClientRect();
      if (!r || !r.width || !r.height) return null;
      const s = Math.max(frame.w / r.width, frame.h / r.height);
      return { x: (clientX - r.left - (r.width - frame.w / s) / 2) * s, y: (clientY - r.top - (r.height - frame.h / s) / 2) * s, s };
    };
    const pts = new Map();
    let pinch = null;
    stage.addEventListener("pointerdown", (e) => {
      fitAnim++; // a touch stops an easing fit
      pts.set(e.pointerId, { x: e.clientX, y: e.clientY, sx: e.clientX, sy: e.clientY });
      if (pts.size === 1) {
        dragged = false;
        // a press on a node drags that node (once it moves 5px), not the view
        const hit = e.target && e.target.closest ? e.target.closest('[data-graph="node"]') : null;
        const id = hit ? nodeIdOf.get(hit) : undefined, p0 = id !== undefined ? posOf(id) : null, m0 = p0 ? toView(e.clientX, e.clientY) : null;
        nodeDrag = m0 ? { id, x: p0.x, y: p0.y, mx: (m0.x - view.x) / view.k, my: (m0.y - view.y) / view.k } : null;
      } else nodeDrag = null;
      // two fingers: remember the drawing point under their midpoint, so the
      // pinch scales round it and moving both fingers pans at the same time
      if (pts.size === 2) {
        const [a, b] = [...pts.values()], m = toView((a.x + b.x) / 2, (a.y + b.y) / 2);
        dragged = true;
        pinch = m ? { d: Math.hypot(a.x - b.x, a.y - b.y) || 1, k: view.k, px: (m.x - view.x) / view.k, py: (m.y - view.y) / view.k } : null;
      }
    });
    stage.addEventListener("pointermove", (e) => {
      const p = pts.get(e.pointerId);
      if (!p) return;
      const dx = e.clientX - p.x, dy = e.clientY - p.y;
      p.x = e.clientX; p.y = e.clientY;
      if (!dragged && Math.hypot(e.clientX - p.sx, e.clientY - p.sy) < 5) return;
      if (!dragged) { dragged = true; try { stage.setPointerCapture(e.pointerId); } catch (_) { /* pans without capture */ } }
      if (pts.size === 1 && nodeDrag) {
        const m = toView(e.clientX, e.clientY);
        if (!m) return;
        customPos.set(nodeDrag.id, { x: nodeDrag.x + (m.x - view.x) / view.k - nodeDrag.mx, y: nodeDrag.y + (m.y - view.y) / view.k - nodeDrag.my });
        syncMovedNode(nodeDrag.id);
        return;
      }
      if (pts.size === 1) { const m = toView(e.clientX, e.clientY), s = m ? m.s : 1; view.x += dx * s; view.y += dy * s; applyView(); return; }
      if (pts.size === 2 && pinch) {
        const [a, b] = [...pts.values()], c = toView((a.x + b.x) / 2, (a.y + b.y) / 2);
        if (!c) return;
        const k = Math.min(4, Math.max(0.3, (pinch.k * Math.hypot(a.x - b.x, a.y - b.y)) / pinch.d));
        view.k = k; view.x = c.x - pinch.px * k; view.y = c.y - pinch.py * k;
        applyView();
      }
    });
    const lift = (e) => { pts.delete(e.pointerId); if (pts.size < 2) pinch = null; if (!pts.size) nodeDrag = null; };
    stage.addEventListener("pointerup", lift);
    stage.addEventListener("pointercancel", lift);
    stage.addEventListener("wheel", (e) => {
      e.preventDefault();
      fitAnim++;
      const m = toView(e.clientX, e.clientY);
      if (m) zoomAt(m.x, m.y, view.k * Math.exp(-e.deltaY * 0.0015));
    }, { passive: false });
    const ctlBtn = (label, aria, fn) => el("button", { type: "button", class: "ac2-btn", "aria-label": aria, on: { click: fn } }, label);
    const ctl = el("div", { class: "ac2-ctl ac2-rel-ctl ac2-v3-gzoom" }, ctlBtn("+", "확대", () => zoomBy(1.25)), ctlBtn("−", "축소", () => zoomBy(0.8)), zoomRead, ctlBtn("맞추기", "관계도 맞추기", () => { unpin(); fitView(); }));
    ctl.addEventListener("pointerdown", (e) => e.stopPropagation());
    ctl.addEventListener("dblclick", (e) => e.stopPropagation());
    // 보기 설정: the view's choices in a popover, opened from the map's top
    // left; the number beside it counts the choices that differ from the start
    const optCount = el("b", { "aria-hidden": "true" });
    const optBtn = el("button", { type: "button", class: "ac2-v3-gopt", "aria-haspopup": "dialog", "aria-expanded": "false" }, iconSvg("delivery"), el("span", {}, "보기 설정"), optCount);
    const optPanel = el("div", { class: "ac2-v3-gopts" });
    const drawOptCount = () => {
      const n = [graphScene, graphPlaces, graphOther, graphSecrets, !graphMask, graphEgo === true, graphLinks !== "all", graphSpread !== "normal"].filter(Boolean).length;
      optCount.textContent = n ? String(n) : "";
      optBtn.setAttribute("aria-label", "보기 설정" + (n ? ", 바꾼 설정 " + n + "개" : ""));
    };
    optBtn.addEventListener("click", () => popOpen(optBtn, "보기 설정", (pop) => pop.append(popHead("보기 설정"), optPanel)));
    optBtn.addEventListener("pointerdown", (e) => e.stopPropagation());
    optBtn.addEventListener("dblclick", (e) => e.stopPropagation());
    // the toolbar: the person in the middle (most connected first) and which lines to draw
    const center = el("select", { "aria-label": "중심 인물" });
    center.addEventListener("change", () => select(center.value ? "node:" + center.value : ""));
    const LINKS = [["all", "전체"], ["multi", "2건 이상"], ["secret", "비밀 경계만"]];
    const linkSeg = el("div", { class: "ac2-seg", role: "group", "aria-label": "연결 표시" });
    const drawLinks = () => linkSeg.replaceChildren(...LINKS.map(([k, label]) => el("button", { type: "button", "aria-pressed": String(graphLinks === k),
      on: { click: () => { graphLinks = k; drawLinks(); redraw(); } } }, label)));
    drawLinks();
    // node spacing: 넓게 spreads the layout 1.45x (a new layout key, so drags reset)
    const SPREADS = [["normal", "보통"], ["wide", "넓게"]];
    const spreadSeg = el("div", { class: "ac2-seg", role: "group", "aria-label": "노드 간격" });
    const drawSpread = () => spreadSeg.replaceChildren(...SPREADS.map(([k, label]) => el("button", { type: "button", "aria-pressed": String(graphSpread === k),
      on: { click: () => { if (graphSpread === k) return; graphSpread = k; drawSpread(); redraw(); } } }, label)));
    drawSpread();
    const edgeKey = (e) => e.from + "~" + e.to;
    const nodeOf = (id) => (data.nodes || []).find((n) => n.id === id);
    const recordOf = (id) => (data.records || []).find((r) => r.id === id);
    const nameOf = (n) => (!n ? "" : graphMask && n.mask_title ? "가린 대상" : n.name || n.id);
    // the kind of a node in words (Go's types beyond person and place)
    const OTHER_TYPE = { group: "집단", organization: "단체", item: "사물", object: "사물", thing: "물건", other: "기타" };
    const typeLabel = (n) => { const c = nodeCategory(n); return c === "person" ? "인물" : c === "place" ? "장소" : OTHER_TYPE[n.type] || "사물/집단"; };
    // the view: Go's nodes and edges, narrowed to the current scene when asked
    const shown = () => {
      let nodes = data.nodes || [], records = data.records || [], edges = data.edges || [];
      if (graphScene && data.current_scene) {
        records = records.filter((r) => r.scene === data.current_scene);
        const here = new Set(records.flatMap((r) => [...(r.participants || []), ...(r.full_people || []), ...(r.partial_people || []), ...(r.hidden_people || [])]));
        const recordIds = new Set(records.map((r) => r.id));
        nodes = nodes.filter((n) => here.has(n.id));
        edges = edges.map((e) => ({ ...e, shared: (e.shared || []).filter((id) => recordIds.has(id)),
          partial: (e.partial || []).filter((id) => recordIds.has(id)),
          concealment: (e.concealment || []).filter((id) => recordIds.has(id)) })).filter((e) => e.shared.length || e.partial.length || e.concealment.length);
      }
      const ids = new Set(nodes.map((n) => n.id));
      edges = edges.filter((e) => ids.has(e.from) && ids.has(e.to) && ((e.shared || []).length || (e.partial || []).length || (e.concealment || []).length));
      return { nodes, edges, records };
    };
    const select = (k) => {
      const had = mapCard.contains(document.activeElement);
      focus = k;
      drawMap();
      drawPanel();
      if (had) { const on = mapCard.querySelector('[aria-pressed="true"]'); if (on && on.focus) on.focus(); }
    };
    const target = (kind, key, label, pressed) => ({ "data-graph": kind, role: "button", tabindex: "0", "aria-label": label, "aria-pressed": String(!!pressed),
      on: { click: (ev) => { ev.stopPropagation(); if (dragged) return; select(focus === kind + ":" + key ? "" : kind + ":" + key); },
        keydown: (ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); select(focus === kind + ":" + key ? "" : kind + ":" + key); } } } });
    const drawMap = () => {
      const all = shown();
      const nodes = all.nodes;
      const fNode = focus.startsWith("node:") ? focus.slice(5) : "", fEdge = focus.startsWith("edge:") ? focus.slice(5) : "";
      const count = (e) => (e.shared || []).length + (e.partial || []).length + (e.concealment || []).length;
      // the lines asked for (a chosen line always stays)
      let edges = all.edges;
      if (graphLinks === "multi") edges = edges.filter((e) => count(e) >= 2 || edgeKey(e) === fEdge);
      else if (graphLinks === "secret") edges = edges.filter((e) => (e.concealment || []).length || edgeKey(e) === fEdge);
      const egoOn = graphEgo ?? nodes.length >= 8;
      if (egoSwitch) egoSwitch.setAttribute("aria-checked", String(egoOn));
      // the overview places nodes by every line shown, not by the line filter
      // or the selection, so neither moves anyone
      const egoLay = !!fNode && egoOn;
      const lay = graphLayout(nodes, fNode, egoLay, egoLay ? edges : all.edges, graphSpread === "wide" ? 1.45 : 1);
      const at = lay.at;
      if (lay.ego) edges = edges.filter((e) => e.from === fNode || e.to === fNode);
      // the middle-person picker: everyone, the most connected first
      const degree = new Map();
      for (const e of all.edges) for (const id of [e.from, e.to]) degree.set(id, (degree.get(id) || 0) + 1);
      const ranked = nodes.slice().sort((a, b) => (degree.get(b.id) || 0) - (degree.get(a.id) || 0) || String(nameOf(a)).localeCompare(String(nameOf(b))));
      const personCount = nodes.filter((n) => nodeCategory(n) === "person").length, extraCount = nodes.length - personCount;
      center.replaceChildren(el("option", { value: "" }, "전체 보기 (" + personCount + "명" + (extraCount ? ", 그 외 " + extraCount : "") + ")"),
        ...ranked.map((n) => el("option", { value: n.id }, nameOf(n) + (nodeCategory(n) === "person" ? "" : " [" + typeLabel(n) + "]") + " (연결 " + (degree.get(n.id) || 0) + ")")));
      center.value = fNode && nodes.some((n) => n.id === fNode) ? fNode : "";
      const connected = fEdge ? edges.filter((e) => edgeKey(e) === fEdge) : fNode ? edges.filter((e) => e.from === fNode || e.to === fNode) : [];
      const near = new Set(connected.flatMap((e) => [e.from, e.to]));
      // a new layout starts from the whole drawing; the same layout keeps the reader's pan and zoom
      const { w, h, nodeR } = lay;
      frame = { w, h };
      // the key follows the node and line set (and the ego centre), so a
      // selection in the overview keeps the reader's pan and zoom
      let sig = 5381;
      const mix = (s) => { for (let i = 0; i < s.length; i++) sig = ((sig * 33) ^ s.charCodeAt(i)) >>> 0; };
      nodes.forEach((n) => mix(n.id + "|"));
      (lay.ego ? edges : all.edges).forEach((e) => mix(edgeKey(e) + ";"));
      const key = (lay.ego ? "ego:" + fNode : "spring") + ":" + graphSpread + ":" + nodes.length + ":" + sig.toString(36) + ":" + w + "x" + h;
      if (key !== layoutKey) { layoutKey = key; view.x = 0; view.y = 0; view.k = 1; customPos.clear(); }
      const pos = (id) => customPos.get(id) || at.get(id);
      posOf = pos;
      nodeEls.clear(); nodeIdOf.clear(); wires.length = 0;
      const svg = svgEl("svg", { class: "ac2-relsvg", viewBox: "0 0 " + w + " " + h, role: "group", "aria-label": "기억 관계도", "text-anchor": "middle" });
      // the background covers the letterbox too: a click on it (not a drag) shows everyone
      const back = svgEl("rect", { x: String(-5 * w), y: String(-5 * h), width: String(11 * w), height: String(11 * h), fill: "transparent" });
      back.addEventListener("click", () => { if (!dragged) select(""); });
      vp = svgEl("g", { class: "ac2-rel-vp" });
      svg.append(back, vp);
      // many lines and nothing chosen: plain lines go quiet and their counts
      // show on hover; boundary lines keep theirs and are drawn on top
      const dense = edges.length > 14;
      const ordered = edges.slice().sort((x, y) => Number(!!(x.concealment || []).length) - Number(!!(y.concealment || []).length));
      // many boundary lines and nothing chosen: their counts sit at staggered
      // points along each curve, so the ones meeting at a hub do not pile up
      const stagger = dense && !(fNode || fEdge) && ordered.filter((e) => (e.concealment || []).length).length > 6;
      let secretIdx = 0;
      for (const e of ordered) {
        const a = pos(e.from), b = pos(e.to);
        if (!a || !b) continue;
        const key = edgeKey(e);
        const shared = (e.shared || []).length, partial = (e.partial || []).length, hidden = (e.concealment || []).length;
        const dim = ((fNode || fEdge) && !connected.includes(e)) || (graphSecrets && !hidden && key !== fEdge);
        const quiet = dense && !hidden && key !== fEdge && (!(fNode || fEdge) || !!dim);
        const t = stagger && hidden ? [0.36, 0.5, 0.64][secretIdx++ % 3] : 0.5;
        const multiple = Number(!!shared) + Number(!!partial) + Number(!!hidden) > 1;
        const geo = edgeGeom(a, b, t);
        const label = nameOf(nodeOf(e.from)) + "와 " + nameOf(nodeOf(e.to)) + (shared ? ", 공유 " + shared + "건" : "") + (partial ? ", 부분 인지 " + partial + "건" : "") + (hidden ? ", 비밀 경계 " + hidden + "건" : "");
        const g = svgEl("g", { ...target("edge", key, label, key === fEdge), class: dim ? "ac2-dim" : "", ...(quiet ? { "data-quiet": "true" } : {}) });
        const soft = quiet ? { opacity: ".22" } : {};
        const paths = [];
        const line = (off, attrs) => { const p = svgEl("path", { d: geo.path(off), ...attrs }); paths.push([p, off]); g.append(p); };
        if (shared) line(multiple ? -7 : 0, { class: "rel-wire", "stroke-width": quiet ? "1.2" : String(Math.min(4, 1.5 + shared * 0.5)), ...soft });
        if (partial) line(0, { class: "rel-wire", "stroke-dasharray": "2 5", "stroke-width": quiet ? "1.2" : "2", ...soft });
        if (hidden) line(multiple ? 7 : 0, { class: "rel-bound" });
        // the line is easy to hit: a 14px transparent path along it
        line(0, { fill: "none", stroke: "transparent", "stroke-width": "14", "vector-effect": "non-scaling-stroke", "data-hit": "true" });
        // a line that hides something carries its count in a pill with a lock
        const tagEl = hidden
          ? svgEl("g", { class: "rel-tag rel-tag-sec", transform: "translate(" + f2(geo.mx) + " " + f2(geo.my) + ")" },
            svgEl("rect", { x: "-20", y: "-10", width: "40", height: "20", rx: "10", class: "rel-badge-sec" }),
            svgEl("text", { x: "7", y: "3.8", class: "rel-count" }, String(shared + partial + hidden)),
            svgEl("path", { class: "rel-lock", d: "M-13 -1h8v6h-8z M-11.5 -1v-2a2.5 2.5 0 0 1 5 0v2" }))
          : svgEl("g", { class: quiet ? "rel-tag rel-quiet" : "rel-tag", transform: "translate(" + f2(geo.mx) + " " + f2(geo.my) + ")" },
            svgEl("rect", { x: "-15", y: "-10", width: "30", height: "20", rx: "5", class: "rel-badge" }),
            svgEl("text", { y: "3.8", class: "rel-count" }, String(shared + partial + hidden)));
        g.append(tagEl);
        wires.push({ from: e.from, to: e.to, t, paths, tagEl });
        vp.append(g);
      }
      for (const n of nodes) {
        const p = pos(n.id);
        if (!p) continue; // the ego view draws the focused node and its neighbours only
        const cat = nodeCategory(n), place = cat === "place", boxed = cat !== "person";
        const barrier = edges.some((e) => (e.concealment || []).length && (e.from === n.id || e.to === n.id));
        const dim = fNode !== n.id && ((((fNode || fEdge) && !near.has(n.id))) || (!fEdge && !fNode && graphSecrets && !barrier));
        const chars = Array.from(nameOf(n));
        const label = chars.length > (boxed ? 6 : 4) ? chars.slice(0, boxed ? 5 : 3).join("") + "…" : chars.join("");
        const inScene = !!data.current_scene && (data.records || []).some((r) => r.scene === data.current_scene && (r.participants || []).includes(n.id));
        const small = !boxed && nodeR < 34;
        // a person is a circle, a place a green box, anything else an amber pill
        const shape = place ? svgEl("rect", { x: "-47", y: "-20", width: "94", height: "40", rx: "8", class: "rel-shape rel-place" })
          : boxed ? svgEl("rect", { x: "-47", y: "-19", width: "94", height: "38", rx: "19", class: "rel-shape rel-other" })
            : svgEl("circle", { r: String(nodeR), class: "rel-shape" });
        const ng = svgEl("g", { ...target("node", n.id, nameOf(n) + " " + n.id, fNode === n.id), class: dim ? "ac2-dim" : "", "data-kind": cat, transform: "translate(" + f2(p.x) + " " + f2(p.y) + ")" },
          inScene && !boxed ? svgEl("circle", { r: String(nodeR + 6), style: "fill:var(--accbg);stroke:var(--accbd);stroke-width:1.5" }) : null,
          shape,
          svgEl("text", { dy: ".35em", ...(boxed || small ? { style: "font-size:13px" } : {}) }, label));
        nodeEls.set(n.id, ng); nodeIdOf.set(ng, n.id);
        vp.append(ng);
      }
      svgNow = svg;
      applyView();
      drawOptCount();
      stage.replaceChildren(svg, optBtn, ctl);
      const hiddenCount = lay.ego ? nodes.length - at.size : 0;
      mapCard.replaceChildren(stage, el("div", { class: "ac2-top", style: "align-items:center;padding:10px 14px;border-top:1px solid var(--line)" },
        el("span", { class: "ac2-main ac2-help" }, lay.ego
          ? "가운데 인물과 바로 연결된 대상만 보여 줘요" + (hiddenCount ? "(연결 없는 " + hiddenCount + "개는 숨김)" : "") + ". 배경을 누르면 전체 보기로 돌아가요."
          : "인물이나 연결선을 누르면 관련 기억을 보여 줘요. 인물을 끌어서 자리를 옮길 수 있어요. 빈 곳을 끌면 이동, 휠이나 두 손가락으로 확대/축소해요. 두 번 누르면 맞춤으로 돌아가요."), sbtn("전체 보기", () => select(""))));
    };
    // a line's curve between two points: the bend grows with its length
    // (16 to 34), and its count sits at t along the curve (quadratic Bezier)
    const edgeGeom = (a, b, t) => {
      const len = Math.hypot(b.x - a.x, b.y - a.y) || 1;
      const bend = Math.min(34, Math.max(16, len * 0.12));
      const nx = (b.y - a.y) / len, ny = -(b.x - a.x) / len;
      const cx = (a.x + b.x) / 2 + bend * nx, cy = (a.y + b.y) / 2 + bend * ny, u = 1 - t;
      return {
        path: (d) => "M" + f2(a.x) + " " + f2(a.y) + " Q" + f2(cx + d * nx) + " " + f2(cy + d * ny) + " " + f2(b.x) + " " + f2(b.y),
        mx: u * u * a.x + 2 * u * t * cx + t * t * b.x, my: u * u * a.y + 2 * u * t * cy + t * t * b.y,
      };
    };
    // a dragged node: move its group and redraw only its own lines and counts
    const syncMovedNode = (id) => {
      const p = posOf(id), ng = nodeEls.get(id);
      if (!p || !ng) return;
      ng.setAttribute("transform", "translate(" + f2(p.x) + " " + f2(p.y) + ")");
      for (const w of wires) {
        if (w.from !== id && w.to !== id) continue;
        const a = posOf(w.from), b = posOf(w.to);
        if (!a || !b) continue;
        const geo = edgeGeom(a, b, w.t);
        for (const [el2, off] of w.paths) el2.setAttribute("d", geo.path(off));
        w.tagEl.setAttribute("transform", "translate(" + f2(geo.mx) + " " + f2(geo.my) + ")");
      }
    };
    // a record's row: a press opens a short read-only view of it right here
    // (the map keeps its pan, zoom and selection); only 기억 탭에서 편집 leaves
    // for the editor. The veil keeps a hidden record shut: no preview, no
    // body (not even a cached one) and no request.
    const expandedIds = new Set(), detailCache = new Map(), rowDraws = new Map();
    // cacheGen: a fresh graph read (every quick view reads again);
    // veilGen: the veil closed again (only hidden records' reads are dropped)
    let listCache = null, cacheGen = 0, veilGen = 0, panelFocus = "";
    const lockedRec = (r) => !!(graphMask && r && (r.mask_title || r.mask_editor));
    const purgeVeiled = () => {
      // with the veil on, no read begun while it was off may land, and the
      // whole memory list (it carries hidden bodies too) is let go
      if (graphMask) { veilGen++; listCache = null; }
      if (!data) { expandedIds.clear(); detailCache.clear(); return; }
      for (const id of [...expandedIds]) if (lockedRec(recordOf(id))) expandedIds.delete(id);
      for (const id of [...detailCache.keys()]) if (lockedRec(recordOf(id))) detailCache.delete(id);
    };
    // the chat's memory list, read once (GET) for records without a turn or
    // when the detail read is not there; a failed read is tried again next time.
    // It is kept only while the veil is off and nothing changed under it.
    const memoryList = () => {
      if (!listCache) {
        const gen = cacheGen, vg = veilGen;
        const mine = bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&limit=200", { method: "GET" })
          .then((l) => l.ok ? { map: new Map(((l.json && l.json.memories) || []).map((m) => [m.id, m])) } : { err: l }, () => ({ err: null }))
          .then((v) => { if ((!v.map || gen !== cacheGen || vg !== veilGen || graphMask) && listCache === mine) listCache = null; return v; });
        listCache = mine;
      }
      return listCache;
    };
    const fetchDetail = async (r) => {
      if (detailCache.has(r.id) || lockedRec(r)) return;
      const mine = cacheGen, vg = veilGen, prot = !!(r.protected || r.mask_title || r.mask_editor || r.mask_detail);
      const stale = () => mine !== cacheGen || (prot && (vg !== veilGen || lockedRec(r)));
      const turn = Number(r.turn) || 0, wait = { loading: true };
      // a dropped hidden read lets go of its own placeholder and redraws its
      // rows, so a row still open reads afresh (or shuts, if now locked)
      // instead of waiting forever
      const drop = () => {
        if (mine !== cacheGen || detailCache.get(r.id) !== wait) return;
        detailCache.delete(r.id);
        for (const f of rowDraws.get(r.id) || []) f();
      };
      detailCache.set(r.id, wait);
      let got = null, fail = null, listed = false;
      try {
        if (turn > 0) {
          const path = "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + encodeURIComponent(turn) + "&id=" + encodeURIComponent(r.id) + "&limit=1";
          const d = await bridge(path, { method: "GET" });
          if (stale()) return drop();
          if (d.ok && d.json?.spoiler_masked === true) {
            detailCache.set(r.id, { spoilerPath: path });
            for (const f of rowDraws.get(r.id) || []) f();
            return;
          }
          const m = d && d.ok && d.json && d.json.memory;
          if (m && typeof m.body === "string") got = { body: m.body, q: m.q || "", turn: Number(d.json.turn ?? m.turn ?? m.turn_id) || turn, inherited: !!(d.json.inherited ?? m.inherited) };
          else fail = d;
        }
        if (!got) {
          if (stale()) return drop();
          const l = await memoryList();
          if (stale()) return drop();
          const m = l.map && l.map.get(r.id);
          listed = !!l.map;
          if (m) got = { body: String(m.body ?? ""), q: m.q || "", turn: Number(m.turn ?? m.turn_id) || turn, inherited: !!m.inherited };
          else if (l.err) fail = l.err;
        }
      } catch (_) { /* told below as a failed read */ }
      if (stale()) return drop();
      detailCache.set(r.id, got ? { loading: false, ...got }
        : { loading: false, err: listed ? "이 기억을 찾지 못했어요. 지워졌거나 이 채팅 범위 밖이에요." : fail && fail.ok === false ? errText(fail) : "기억 내용을 읽지 못했어요." });
      for (const f of rowDraws.get(r.id) || []) f();
    };
    const renderBody = (r, slot, redo) => {
      const c = detailCache.get(r.id);
      if (!c || c.loading) return slot.replaceChildren(el("div", { class: "ac2-help" }, r.preview || "기억 내용을 읽고 있어요..."));
      if (c.spoilerPath) return slot.replaceChildren(spoilerDetail(c.spoilerPath));
      const edit = sbtn("기억 탭에서 편집", () => jump({ ...r, inherited: !!(r.inherited || c.inherited) }));
      if (c.err) return slot.replaceChildren(el("div", { class: "ac2-help", style: "color:var(--bad)" }, c.err),
        el("div", { class: "ac2-acts" }, sbtn("다시 시도", () => { detailCache.delete(r.id); redo(); }), edit));
      const meta = [c.turn ? c.turn + "턴" + (c.inherited ? " (부모 채팅 상속)" : "") : "", r.scene ? "장면 " + r.scene : ""].filter(Boolean).join(", ");
      slot.replaceChildren(...nodes(el("div", { class: "ac2-text" }, c.body || "내용이 비어 있어요."),
        c.q ? el("div", { class: "ac2-help" }, "근거: " + c.q) : null,
        el("div", { class: "ac2-relrec-foot" }, el("span", { class: "ac2-meta ac2-main" }, meta), edit)));
    };
    const recordRow = (id, extra) => {
      const r = recordOf(id) || { id };
      const veiled = graphMask && r.mask_title;
      const extras = graphMask && r.mask_detail ? [] : extra || [];
      const tags = () => [el("span", { class: "ac2-num" }, veiled ? "#가림" : "#" + r.id), r.kind ? tag(KIND_TEXT[r.kind] || r.kind, KIND_TONE[r.kind]) : null,
        r.protected ? tag("비밀", "vio") : null, r.inherited ? tag("상속 경계") : null, (r.partial_awareness || []).length ? tag("부분 인지") : null, ...extras];
      const b = el("button", { type: "button", class: "ac2-sbtn ac2-relrec-head" });
      const slot = el("div", { class: "ac2-relrec-body" });
      slot.hidden = true;
      const box = el("div", { class: "ac2-relrec" }, b, slot);
      const shut = () => {
        expandedIds.delete(r.id);
        b.disabled = true; b.title = "비밀 가림막을 끄면 열 수 있어요"; b.removeAttribute("aria-expanded");
        b.replaceChildren(el("span", { class: "ac2-relrec-line" }, ...nodes(...tags())));
        slot.hidden = true; slot.replaceChildren();
      };
      if (lockedRec(r)) { shut(); return box; }
      const draw = () => {
        if (lockedRec(r)) return shut();
        const isOpen = expandedIds.has(r.id);
        b.setAttribute("aria-expanded", String(isOpen));
        b.replaceChildren(el("span", { class: "ac2-relrec-line" }, ...nodes(...tags()), iconSvg(isOpen ? "up" : "down", "ac2-relrec-ic")),
          ...nodes(!veiled && r.preview && !isOpen ? el("span", { class: "ac2-relrec-prev" }, r.preview) : null));
        slot.hidden = !isOpen;
        if (!isOpen) return slot.replaceChildren();
        if (!detailCache.has(r.id)) fetchDetail(r);
        renderBody(r, slot, draw);
      };
      b.addEventListener("click", () => {
        if (lockedRec(r)) return shut();
        if (expandedIds.has(r.id)) expandedIds.delete(r.id); else expandedIds.add(r.id);
        draw();
      });
      if (!rowDraws.has(r.id)) rowDraws.set(r.id, []);
      rowDraws.get(r.id).push(draw);
      draw();
      return box;
    };
    // what a person knows of a record: a part in it, a secret kept from them
    // (모름(비밀)), or not there at all (모름(부재)): the last two are not the same
    const awareness = (r, who) => r?.person_awareness?.[who] ??
      ((r?.hidden_people || r?.hidden_from || []).includes(who) ? "concealed" :
        (r?.partial_people || []).includes(who) ? "partial" : (r?.full_people || []).includes(who) ? "full" : "absent");
    const knowing = (r, who) => {
      const status = awareness(r, who);
      if (status === "full") return tag("앎", "ok");
      if (status === "partial") return tag("부분 인지", "warn");
      if (status === "concealed") return tag("모름(비밀)", "vio");
      return tag("모름(부재)");
    };
    const drawPanel = () => {
      // rows drawn before are gone; a new focus starts with every row shut
      rowDraws.clear();
      if (panelFocus !== focus) { panelFocus = focus; expandedIds.clear(); }
      purgeVeiled();
      const { nodes: visibleNodes, edges, records } = shown();
      const fNode = focus.startsWith("node:") ? focus.slice(5) : "", fEdge = focus.startsWith("edge:") ? focus.slice(5) : "";
      const barriers = edges.filter((e) => (e.concealment || []).length);
      const personCount = visibleNodes.filter((n) => nodeCategory(n) === "person").length, extraCount = visibleNodes.length - personCount;
      const hasPlace = visibleNodes.some((n) => nodeCategory(n) === "place"), hasOther = visibleNodes.some((n) => nodeCategory(n) === "other");
      stats.replaceChildren(...nodes(el("div", { class: "ac2-stat" }, "인물", el("b", {}, String(personCount))),
        el("div", { class: "ac2-stat" }, "연결", el("b", {}, String(edges.length))),
        el("div", { class: "ac2-stat" }, "비밀 경계", el("b", { style: "color:var(--vio)" }, String(barriers.length))),
        el("div", { class: "ac2-stat" }, "미이행 약속", el("b", { style: "color:var(--warnink)" }, Number.isFinite(data.open_obligations) ? String(data.open_obligations) : "미제공")),
        extraCount ? el("div", { class: "ac2-stat" }, "장소 및 그 외", el("b", {}, String(extraCount))) : null));
      // which shape is which, once the map shows more than people
      const shapeKey = hasPlace || hasOther ? el("div", { class: "ac2-legend" },
        el("span", {}, el("i", { class: "ac2-shapekey", "data-k": "person" }), "인물"),
        hasPlace ? el("span", {}, el("i", { class: "ac2-shapekey", "data-k": "place" }), "장소") : null,
        hasOther ? el("span", {}, el("i", { class: "ac2-shapekey", "data-k": "other" }), "사물/집단") : null) : null;
      const node = fNode && nodeOf(fNode);
      const edge = fEdge && edges.find((e) => edgeKey(e) === fEdge);
      if (node) {
        const links = edges.filter((e) => e.from === node.id || e.to === node.id);
        const ids = [...new Set(records.filter((r) => (r.participants || []).includes(node.id) || awareness(r, node.id) !== "absent").map((r) => r.id))];
        const cat = nodeCategory(node);
        panel.replaceChildren(el("div", { class: "ac2-top", style: "align-items:center" }, el("h2", { class: "ac2-h2 ac2-main" }, nameOf(node)), tag(node.id, "acc"), tag(typeLabel(node), cat === "place" ? "ok" : cat === "other" ? "warn" : "")),
          el("div", { class: "ac2-label" }, "연결된 대상"),
          links.length ? el("div", { class: "ac2-acts" }, ...links.map((e) => sbtn(nameOf(nodeOf(e.from === node.id ? e.to : e.from)), () => select("edge:" + edgeKey(e))))) : el("div", { class: "ac2-help" }, "연결 없음"),
          el("div", { class: "ac2-label" }, "관련 기억"),
          ids.length ? el("div", { class: "ac2-field" }, ...ids.map((id) => recordRow(id, [knowing(recordOf(id), node.id)]))) : el("div", { class: "ac2-help" }, "관련 기억이 없어요."));
        return;
      }
      if (edge) {
        const a = nodeOf(edge.from), b = nodeOf(edge.to);
        const veiled = graphMask && edge.mask_detail;
        const rows = (list) => el("div", { class: "ac2-field" }, ...list.map((id) => recordRow(id, veiled ? [] : [el("span", { class: "ac2-help" }, nameOf(a)), knowing(recordOf(id), edge.from), el("span", { class: "ac2-help" }, nameOf(b)), knowing(recordOf(id), edge.to)])));
        panel.replaceChildren(...nodes(el("h2", { class: "ac2-h2" }, nameOf(a) + " ↔ " + nameOf(b)),
          el("div", { class: "ac2-tags" }, (edge.shared || []).length ? tag("공유 " + edge.shared.length + "건", "acc") : null, (edge.partial || []).length ? tag("부분 인지 " + edge.partial.length + "건", "warn") : null, (edge.concealment || []).length ? tag("비밀 경계 " + edge.concealment.length + "건", "vio") : null),
          veiled ? el("div", { class: "ac2-panel" }, "비밀 가림막으로 이 연결의 자세한 인지 상태를 가렸어요.") : null,
          (edge.shared || []).length ? el("div", { class: "ac2-label" }, "함께 아는 기억") : null, (edge.shared || []).length ? rows(edge.shared) : null,
          (edge.partial || []).length ? el("div", { class: "ac2-label" }, "부분적으로 아는 기억") : null, (edge.partial || []).length ? rows(edge.partial) : null,
          (edge.concealment || []).length ? el("div", { class: "ac2-label" }, "한쪽에만 숨긴 기억") : null, (edge.concealment || []).length ? rows(edge.concealment) : null));
        return;
      }
      panel.replaceChildren(...nodes(el("h2", { class: "ac2-h2" }, "관계 요약"),
        el("div", { class: "ac2-legend" }, el("span", {}, el("i", { class: "ac2-key", style: "background:var(--acc)" }), "공유한 기억"), el("span", {}, el("i", { class: "ac2-key", style: "border:2px dotted var(--acc)" }), "부분 인지"), el("span", {}, el("i", { class: "ac2-key", style: "background:var(--vio)" }), "비밀 경계(한쪽만 앎)")),
        shapeKey,
        el("div", { class: "ac2-help" }, "두 사람이 함께 아는 비밀은 경계로 세지 않아요."),
        el("div", { class: "ac2-label" }, "비밀 경계 주요 지점"),
        barriers.length ? el("div", { class: "ac2-field ac2-relscroll" }, ...barriers.slice().sort((x, y) => y.concealment.length - x.concealment.length).map((e) => sbtn(nameOf(nodeOf(e.from)) + " ↔ " + nameOf(nodeOf(e.to)) + " (" + e.concealment.length + "건)", () => select("edge:" + edgeKey(e))))) : el("div", { class: "ac2-help" }, "비밀 경계가 없어요."),
        graphScene && !data.current_scene ? el("div", { class: "ac2-help" }, "지금 열린 장면을 Go가 알지 못해 모든 인물을 보여 줘요.") : null));
    };
    const load = async () => {
      const mine = ++reads;
      const r = await bridge("/v2/memories/graph?chat_id=" + encodeURIComponent(chatId) + (graphPlaces ? "&places=true" : "") + (graphOther ? "&include_other=1" : ""), { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) return note.show(errText(r), false);
      note.clear();
      data = r.json || {};
      // a fresh read: the quick views read their memories again when shown
      cacheGen++; detailCache.clear(); listCache = null;
      drawCounts();
      drawOptCount();
      if (!(data.nodes || []).length) {
        // 보기 설정 stays within reach: 장소 포함 or 사물/집단 포함 may bring something to draw
        mapCard.replaceChildren(el("div", { class: "ac2-relstage", style: "min-height:120px;cursor:default" }, optBtn,
          el("div", { class: "ac2-help", style: "padding:64px 16px 16px" }, "관계를 그릴 인물이 아직 없어요.")));
        drawPanel();
        panel.replaceChildren();
        return;
      }
      const { nodes, edges } = shown();
      if (focus && !nodes.some((n) => "node:" + n.id === focus) && !edges.some((e) => "edge:" + edgeKey(e) === focus)) focus = "";
      drawMap();
      drawPanel();
    };
    const redraw = () => { if (data && (data.nodes || []).length) { drawMap(); drawPanel(); } };
    // the switches: each label sits with its own switch inside one bordered
    // pill, so no switch reads as the next label's; a count from Go's
    // entity_counts sits beside the label (the label text stays as it is)
    const chip = (row, cnt) => {
      if (cnt) row.append(cnt, row.querySelector(".ac2-switch")); // label, count, then its switch
      return el("div", { class: "ac2-rel-chip" }, row);
    };
    const placeCnt = el("span", { class: "ac2-rel-cnt", title: "장소 수" }), otherCnt = el("span", { class: "ac2-rel-cnt", title: "사물/집단 수" });
    const drawCounts = () => {
      const c = (data && data.entity_counts) || {};
      placeCnt.textContent = Number(c.place) > 0 ? String(c.place) : "";
      otherCnt.textContent = Number(c.other) > 0 ? String(c.other) : "";
    };
    const tools = el("div", { class: "ac2-rel-toggles" },
      chip(toggle("ac2-graph-scene", "현재 장면만", graphScene, (v) => { graphScene = v; focus = ""; redraw(); })),
      chip(toggle("ac2-graph-places", "장소 포함", graphPlaces, (v) => { graphPlaces = v; focus = ""; return load(); }), placeCnt),
      chip(toggle("ac2-graph-other", "사물/집단 포함", graphOther, (v) => { graphOther = v; focus = ""; return load(); }), otherCnt),
      chip(toggle("ac2-graph-secrets", "비밀 경계만 강조", graphSecrets, (v) => { graphSecrets = v; redraw(); })),
      chip(toggle("ac2-graph-mask", "비밀 가리기", graphMask, (v) => { graphMask = v; if (v) purgeVeiled(); redraw(); })));
    // 중심 펼치기 follows the cast (8 or more) until the reader sets it; drawMap shows its state
    const egoRow = toggle("ac2-graph-ego", "중심 펼치기", graphEgo ?? false, (v) => { graphEgo = v; redraw(); });
    egoSwitch = egoRow.querySelector(".ac2-switch");
    tools.append(chip(egoRow));
    const bar = el("div", { class: "ac2-relbar" },
      el("label", { class: "ac2-relpick" }, el("span", { class: "ac2-help" }, "중심 인물"), center),
      el("div", { class: "ac2-relpick" }, el("span", { class: "ac2-help" }, "연결 표시"), linkSeg),
      el("div", { class: "ac2-relpick" }, el("span", { class: "ac2-help" }, "간격"), spreadSeg));
    optPanel.append(el("div", { class: "ac2-help" }, "보기만 바꿔요. 고르거나 켜고 끄는 것은 기억 선정이나 저장에 영향을 주지 않아요."), bar, tools);
    box.append(el("div", { class: "ac2-rel" }, mapCard, el("div", { class: "ac2-v3-gside" }, stats, panel)), note.node);
    load();
    liveView(box, load);
    return box;
  }

  // The list by kind (items apart, like AC1): all of them by turn, or one
  // kind; Go groups a kind (facts by mode, subjective memories by whose they
  // are) and the list heads each group. C14 이름별: Go lists a name's current
  // facts by mode, then their subjective memories, and what is about nobody
  // last; this only heads them.
  const KIND_TABS = [["", "전체"], ["event", "사건"], ["fact", "사실"], ["view", "주관 기억"], ["person", "이름별"]];
  let memoryKind = "";
  // 이름별 one name at a time: Go lists the names (people, things, places,
  // groups) and the chosen name's parts; each part is a folded box, its
  // changed values the first one. A tab is chosen by the name's stored
  // reference (two names may read the same; "" is nobody)
  let memoryPerson = null;
  const NOBODY = "특정 이름 없음(세계 규칙 등)";
  // jump: a memory another screen asked to open (memoryJump), of this chat only
  async function memoryList(part, chatId, jump) {
    let pending = jump && (!jump.chatId || jump.chatId === chatId) ? jump : null;
    // a memory opened as the parent chat's: its row stays read only in this
    // list, also when it is drawn again and Go's row does not say inherited
    let readOnlyId = null;
    const msg = msgBox();
    const kindBar = el("div", { class: "ac2-kinds", role: "group", "aria-label": "기억 종류" });
    const drawKinds = (kinds) => {
      const n = (k) => k ? kinds[k] || 0 : (kinds.event || 0) + (kinds.fact || 0) + (kinds.view || 0);
      kindBar.replaceChildren(...KIND_TABS.map(([k, label]) => el("button", { type: "button", class: "ac2-kind", "aria-pressed": String(k === memoryKind),
        on: { click: () => { memoryKind = k; return load(true); } } }, label, el("b", {}, String(n(k))))));
    };
    let lastGroup = null;
    const personBar = el("div", { class: "ac2-kinds", role: "group", "aria-label": "이름" });
    const drawPeople = (people) => {
      personBar.hidden = memoryKind !== "person" || !people.length;
      personBar.replaceChildren(...people.map((p) => el("button", { type: "button", class: "ac2-kind", "aria-pressed": String(p.ref === memoryPerson),
        ...(p.changes ? { title: "바뀐 값 " + p.changes + "개" } : {}),
        on: { click: () => { memoryPerson = p.ref; return load(true); } } },
        p.name || NOBODY, NAME_TYPE[p.type] ? el("span", { class: "ac2-help" }, " " + NAME_TYPE[p.type]) : null, el("b", {}, String(p.count)))));
    };
    // a name's changed values, oldest first: before → value of each event
    // that changed it, and each older value a later record replaced
    const changeRow = (c) => el("div", { class: "ac2-item ac2-change" },
      el("div", { class: "ac2-help" }, c.turn + "턴" + (c.date ? ", " + c.date : "") + (c.slot ? ", " + c.slot : "")),
      c.replaced ? el("div", {}, c.value, el("span", { class: "ac2-help" }, " (나중 기록으로 바뀐 옛 값)"))
        : el("div", {}, (c.before ? c.before + " → " : "") + (c.value || c.status || "") + (c.delta ? " (" + c.delta + ")" : "")),
      c.event ? el("div", { class: "ac2-help" }, c.event) : null);
    const find = el("input", { type: "search", placeholder: "본문/이름으로 찾기", "aria-label": "기억 찾기" });
    // what the top bar's search asked for: taken once, as the list opens
    if (memoryFind) { find.value = memoryFind; memoryFind = ""; }
    const list = el("div", { class: "ac2-list" });
    const more = el("button", { type: "button", class: "ac2-btn" }, "더 불러오기");
    const count = el("span", { class: "ac2-help" });
    // choosing several: a box on each row, then one confirmation for all
    const selected = new Set();
    let selectionRevision = 0;
    let choosing = false;
    const bar = el("div");
    const slot = el("div");
    const drawBar = () => {
      const remove = choosing ? sbtn("고른 기억 " + selected.size + "개 지우기", removeSome, "ac2-danger") : null;
      if (remove) remove.disabled = selected.size === 0;
      bar.replaceChildren(el("div", { class: "ac2-acts" },
        sbtn(choosing ? "고르기 끝" : "여러 개 고르기", () => { choosing = !choosing; load(true); }), remove));
    };
    const removeSome = () => {
      const ids = [...selected];
      const revision = selectionRevision;
      askHere(slot, "고른 기억 " + ids.length + "개를 지울까요? 되돌릴 수 없어요. 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 한 턴의 기억을 모두 지우면 그 턴은 다시 만들어요(평론가를 한 번 불러 비용이 들어요).", "삭제", async () => {
        if (revision !== selectionRevision) return;
        const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, ids }) });
        if (r.ok) {
          if (list.isConnected && revision === selectionRevision) await load(true, Math.max(1, offset - ids.length));
          else await refreshShown();
          const remade = (r.json && r.json.remade) || [];
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요. 이번 턴 주입 화면에서 진행을 볼 수 있어요.", true);
        }
        return r;
      });
    };
    // choosing a whole group (a turn in 전체, a mode or an owner in a kind)
    // with one box on its head; rows of it a later page brings come checked
    const groups = new Map();
    const choose = (pick, id, on) => {
      if (pick.disabled) return;
      pick.checked = on;
      if (selected.has(id) === on) return;
      if (on) selected.add(id); else selected.delete(id);
      selectionRevision++;
      slot.replaceChildren();
    };
    const groupHead = (g, n) => {
      const entry = { box: null, rows: [], body: null };
      groups.set(g, entry);
      if (n !== undefined) { // a person's part: folded, opened by its head
        const label = g + " " + n + "개";
        let head = label;
        if (choosing) {
          entry.box = el("input", { type: "checkbox", class: "ac2-check", style: "margin:0", "aria-label": g + " 기억 모두 고르기" });
          entry.box.addEventListener("change", () => { for (const [pick, id] of entry.rows) choose(pick, id, entry.box.checked); drawBar(); });
          entry.box.addEventListener("click", (e) => e.stopPropagation());
          head = el("span", { style: "display:inline-flex;gap:8px;align-items:center" }, entry.box, label);
        }
        entry.body = el("div");
        return el("details", { class: "ac2-fold" }, el("summary", { class: "ac2-group", style: "cursor:pointer;min-height:36px;display:flex;align-items:center" }, head), entry.body);
      }
      if (!choosing) return el("div", { class: "ac2-group" }, g);
      entry.box = el("input", { type: "checkbox", class: "ac2-check", style: "margin:0", "aria-label": g + " 기억 모두 고르기" });
      entry.box.addEventListener("change", () => { for (const [pick, id] of entry.rows) choose(pick, id, entry.box.checked); drawBar(); });
      return el("label", { class: "ac2-group", style: "display:flex;gap:8px;align-items:center;cursor:pointer" }, entry.box, g + " 모두 고르기");
    };
    let offset = 0, total = 0;
    let reads = 0, drawnRead = 0; // only the latest read draws: an older answer cannot add rows after it
    const beforeDelete = () => {
      const before = reads, reading = drawnRead !== reads;
      return async (m, item, remade) => {
        // Invalidate a pending page read: it may have used the old offset.
        const changedPage = reading || before !== reads;
        drawnRead = ++reads;
        offset--;
        total--;
        if (remade.length || changedPage) {
          await load(true, Math.max(1, offset));
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요.", true);
          return;
        }
        item.remove();
        selected.delete(m.id);
        selectionRevision++;
        for (const entry of groups.values()) {
          entry.rows = entry.rows.filter(([, id]) => id !== m.id);
        }
        drawBar();
        more.hidden = offset >= total;
        count.textContent = "기억 " + total + "개" + (find.value.trim() ? " 찾음" : "");
      };
    };
    const load = async (reset, limit = MEM_PAGE) => {
      const mine = ++reads;
      msg.clear();
      if (reset) { offset = 0; list.replaceChildren(); selected.clear(); selectionRevision++; if (!(activeBox && slot.contains(activeBox))) slot.replaceChildren(); lastGroup = null; groups.clear(); }
      drawBar();
      const q = encodeURIComponent(find.value.trim());
      const kind = memoryKind;
      const who = kind === "person" && memoryPerson !== null ? "&person=" + encodeURIComponent(memoryPerson) : "";
      const res = await bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&q=" + q + (kind ? "&kind=" + kind : "") + who + "&offset=" + offset + "&limit=" + limit, { method: "GET" });
      if (mine !== reads) return;
      if (!res.ok) { pending = null; return msg.show(errText(res), false); }
      const v = res.json;
      drawKinds(v.kinds || {});
      const people = v.people || [];
      // the first person until one is chosen, or when the chosen one is gone
      if (kind === "person" && people.length && !people.some((p) => p.ref === memoryPerson)) { memoryPerson = people[0].ref; return load(true); }
      drawPeople(people);
      const partCount = new Map(Object.entries(v.group_counts || {}));
      const changes = offset === 0 && kind === "person" ? v.changes || [] : [];
      if (changes.length) {
        list.append(el("details", { class: "ac2-fold" }, el("summary", { class: "ac2-group", style: "cursor:pointer;min-height:36px;display:flex;align-items:center" }, "바뀐 값 " + changes.length + "개"),
          el("div", {}, ...changes.map(changeRow))));
      }
      for (const row of v.memories) {
        const asked = pending && pending.id === row.id ? pending : null;
        if (asked) { pending = null; if (asked.readOnly) readOnlyId = row.id; }
        const m = row.id === readOnlyId ? { ...row, inherited: true } : row;
        const g = v.group_by_id[m.id];
        if (g !== lastGroup) { if (!groups.has(g)) list.append(groupHead(g, kind === "person" ? partCount.get(g) || 0 : undefined)); lastGroup = g; }
        let pick = null;
        if (choosing) {
          const entry = groups.get(g);
          pick = el("input", { type: "checkbox", class: "ac2-check", "aria-label": m.turn + "턴 기억 고르기" });
          pick.disabled = !!m.inherited;
          pick.addEventListener("change", () => {
            choose(pick, m.id, pick.checked);
            if (entry.box) entry.box.checked = entry.rows.every(([p]) => p.disabled || p.checked);
            drawBar();
          });
          entry.rows.push([pick, m.id]);
          if (entry.box && entry.box.checked) choose(pick, m.id, true);
        }
        (groups.get(g).body || list).append(memoryCard(chatId, m, pick, beforeDelete, asked));
      }
      offset += v.memories.length;
      total = v.total;
      if (choosing) drawBar(); // rows a checked group head brought in count too
      count.textContent = "기억 " + v.total + "개" + (find.value.trim() ? " 찾음" : "") + (kind === "person" && v.replaced ? ", 새 값으로 바뀐 옛 기억 " + v.replaced + "개는 각 이름의 \"바뀐 값\"에서 볼 수 있어요" : "");
      more.hidden = offset >= v.total;
      if (!v.total && !changes.length) list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, find.value.trim() ? "찾는 기억이 없어요." : kind === "person" ? "이름에 대한 사실/주관 기억이 아직 없어요." : kind ? KIND_TEXT[kind] + " 기억이 아직 없어요." : "이 채팅에는 아직 기억이 없어요.")));
      drawnRead = mine;
      // The backend caps a page; rebuilding a longer loaded prefix takes
      // further reads from the actual number of rows already returned.
      if (v.memories.length > 0 && v.memories.length < limit && !more.hidden) await load(false, limit - v.memories.length);
      // a memory opened from the relationship graph or 이번 턴 주입: the next pages are read
      // until its row (and its editor) is drawn, at most 20 pages
      if (pending && mine === reads) {
        if (!more.hidden && jumpPages++ < 20) return load(false);
        msg.show("고른 기억 " + pending.id + "을 이 목록에서 찾지 못했어요.", false);
        pending = null;
      }
    };
    let jumpPages = 0;
    let timer = null;
    find.addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(() => load(true), 300); });
    more.addEventListener("click", () => load(false));
    part.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "기억"), count), find),
      kindBar, personBar, bar, slot, list, more, msg.node);
    liveView(list, () => load(true)); // its own list: part is shared by the sub tabs
    await load(true);
  }

  // Stored turns, read only (AC1's turn delete becomes clearing or remaking
  // the turn's memories).
  const TURN_STATE = { made: ["만듦", "acc"], waiting: ["대기", "warn"], failed: ["실패", "bad"], none: ["없음", ""] };
  function memoryTurnsBox(chatId) {
    const box = el("div", { class: "ac2-field", style: "gap:14px" });
    const list = el("div", { class: "ac2-list" });
    const more = el("button", { type: "button", class: "ac2-btn" }, "더 불러오기");
    const note = msgBox();
    let offset = 0, reads = 0; // only the latest read draws
    const load = async (reset) => {
      const mine = ++reads;
      more.disabled = true;
      note.clear();
      try {
        if (reset) { offset = 0; list.replaceChildren(); }
        const r = await bridge("/v2/chats/turns?chat_id=" + encodeURIComponent(chatId) + "&offset=" + offset + "&limit=" + MEM_PAGE, { method: "GET" });
        if (mine !== reads) return;
        if (!r.ok) return note.show(errText(r), false);
        for (const t of r.json.turns) {
          const slot = el("div");
          const [stateText, tone] = TURN_STATE[t.state] || [t.state, ""];
          const user = el("div", { class: "ac2-text ac2-clamp" }, t.user);
          const reply = el("div", { class: "ac2-text ac2-clamp" }, t.reply);
          // a turn whose memories are deleted is made again, so the turn has
          // one action: make it again
          const ask = () => askHere(slot, t.turn + "턴의 기억을 다시 만들까요? 평론가를 한 번 불러 비용이 들어요. 지금 기억은 새 결과로 바뀌어요.",
            "다시 만들기", async () => {
              const res = await bridge("/v2/memories/turn/remake", { method: "POST", body: JSON.stringify({ chat_id: chatId, turn: t.turn, ...(t.turn_id ? { turn_id: t.turn_id } : {}) }) });
              if (res.ok) await refreshShown();
              return res;
            }, true);
          let wide = false;
          const widen = sbtn("펼치기", () => {
            wide = !wide;
            for (const x of [user, reply]) x.className = "ac2-text" + (wide ? "" : " ac2-clamp");
            widen.textContent = wide ? "접기" : "펼치기";
          });
          const acts = el("div", { class: "ac2-acts" }, widen);
          // a turn off in the host (disabled / OOC) is never made: no remake
          if (!t.inherited && !t.off) acts.append(sbtn("이 턴 다시 만들기", ask));
          const tags = el("div", { class: "ac2-tags" }, tag(stateText, tone));
          if (t.off) tags.append(tag("사용 안 함(OOC)", "warn"));
          list.append(el("div", { class: "ac2-item" },
            el("div", { class: "ac2-top" }, el("span", { class: "ac2-num ac2-label" }, t.turn + "턴"),
              el("div", { class: "ac2-main ac2-meta" }, "기억 " + t.memories + "개" + (t.inherited ? ", 부모 채팅에서 읽음" : "")),
              tags),
            ...(t.off ? [el("div", { class: "ac2-help" }, "사용 안 함(OOC)으로 꺼진 턴이라 기억을 만들지 않아요")] : []),
            el("div", { class: "ac2-help" }, "사용자"), user, el("div", { class: "ac2-help" }, "응답"), reply, acts, slot));
        }
        offset += r.json.turns.length;
        more.hidden = offset >= r.json.total;
        if (!r.json.total) list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, "저장된 대화 원문이 없어요.")));
      } finally { if (mine === reads) more.disabled = false; }
    };
    more.addEventListener("click", () => load(false));
    box.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "대화 원문"),
      el("span", { class: "ac2-help" }, "백엔드에 저장된 원문이에요. 읽기만 하고, 턴마다 기억을 지우거나 다시 만들 수 있어요. 실패한 턴은 채팅의 지난 대화로 기억 만들기(콜드 스타트)에서 한 번에 다시 만들어요.")), sbtn("새로고침", () => load(true))),
      note.node, list, more);
    load(true);
    liveView(box, () => load(true));
    return box;
  }

  // Body tracking (1.0 E09/E10, AC1's 주기/임신 panel): the two switches
  // for every chat, each tracked person's state as delivered, the facts read
  // from turns or recorded here, and the person's model settings. The
  // backend decides and calculates; this screen shows and sends.
  // the pregnancy model's frozen result on a fact: a result not computed
  // says why, not "no implantation" (1.1)
  const BODY_REASON = { explicit_exposure_or_world_setting: "해당 없음", contraception_context_not_modeled: "피임 언급", exposure_context_not_modeled: "정보 부족",
    model_parameters_unresolved: "설정 불완전", exact_event_date_or_reference_unresolved: "날짜/기준 불명", simulation_seed_unavailable: "준비 전",
    observed_pregnancy_ongoing: "임신 중", modeled_pregnancy_ongoing: "모형 임신 중" };
  function bodyResult(r) {
    if (!r) return "";
    if (r.status === "evaluated") return (r.implanted ? "모형: 착상" : "모형: 착상 없음") + (r.contraception ? " (피임: " + (BODY_METHOD[r.contraception] || r.contraception) + ")" : "");
    return "모형: 계산 안 함(" + (BODY_REASON[r.reason] || r.reason || r.status) + ")";
  }
  const BODY_KIND = { period_start: "월경 시작", pregnancy_confirmed: "임신 확인", pregnancy_ended: "임신 끝남", recovery_started: "회복 시작", recovery_ended: "회복 끝남", conception_exposure: "임신 가능한 관계", emergency_contraception: "사후 피임", child_named: "아이 이름", paternity_learned: "아버지를 알게 됨" };
  const BODY_METHOD = { condom: "콘돔", pill: "피임약", withdrawal: "질외사정", iud: "루프", implant: "피하 이식", injection: "피임 주사", patch: "패치/링", magic: "마법", other: "기타" };
  const BODY_SCOPE = { flashback: "회상", planned: "계획", hypothetical: "가정" };
  const BODY_SPEC = [["cycle_days", "주기(일)", "1"], ["variation_days", "주기 ± (일)", "1"], ["period_days", "월경 기간(일)", "1"], ["luteal_min_days", "황체기 최소(일)", "1"],
    ["luteal_max_days", "황체기 최대(일)", "1"], ["viability", "주기 착상 가능성(0~1)", "0.05"], ["peak", "최고 수정 가능성(0~1)", "0.05"], ["gestation_days", "임신 기간(일)", "1"]];
  // how strongly a person feels body changes (1.1, drawn once in Go, editable)
  const BODY_INTENSITY = [["cramps", "생리통"], ["premenstrual", "월경 전 변화"], ["nausea", "입덧"], ["pregnancy_discomfort", "임신 중 불편"]];
  const BODY_LEVEL = ["없음", "가벼움", "보통", "심함"];
  const BODY_SPEED = [["1", "빠름"], ["2", "보통"], ["3", "느림"]]; // recovery after a pregnancy ends
  const BODY_OUTCOME = { birth: "출산", loss: "유산", preterm: "조산" };
  // a person's traits (1.8 ⑫): "" is the default, the story's or the usual
  const BODY_TRAITS = [["fertility", "가임력", [["", "기본(보통)"], ["usual", "보통"], ["subfertile", "난임"], ["infertile", "불임"]]],
    ["fragility", "체질 취약도", [["", "기본(없음)"], ["none", "없음"], ["mild", "약함"], ["marked", "뚜렷함"]]],
    ["complications", "합병증(조산) 모델", [["", "끔(기본)"], ["off", "끔"], ["on", "켬"]]],
    ["feeding", "수유 방식", [["", "모름(기본)"], ["unknown", "모름"], ["breastfeeding", "모유"], ["formula", "분유"]]],
    ["tracking", "추적", [["", "자동(기본)"], ["auto", "자동"], ["on", "항상 추적"], ["off", "추적 안 함"]]]];
  // where Go read a setting's value from: manual | story T<n> | drawn | default
  const BODY_SOURCE = { manual: "직접 설정", drawn: "추첨", default: "기본" };
  const bodySource = (s) => BODY_SOURCE[s] || s.replace(/^story/, "이야기");
  // settings typed on the body screen and not saved yet, kept across
  // redraws: chat|person|field -> value
  const bodyDrafts = new Map();
  // UI v2.2 신체 리듬: Go's projection drawn as it is, nothing computed here.
  // The slots are Go's cycle_wheel: one per day for a cycle of up to 36
  // days, or 28 bins laid over a longer one; the wheel is drawn on as many
  // slots as Go sent. The recovery's days, stages and speed are Go's
  // recovery_progress; the pregnancy week is the one in Go's delivered line.
  function cycleWheelSvg(w) {
    const f2 = (n) => n.toFixed(2);
    const C = 170; // wheel centre in the 340 box
    const N = (w.slots || []).length || 28;
    const ptA = (u, r) => { const a = ((u + 0.5) * 2 * Math.PI) / N; return [C + r * Math.sin(a), C - r * Math.cos(a)]; };
    const TONE = {
      period: { col: "var(--wh-per)", bg: "var(--viobg)", ink: "var(--vio)" },
      follicular: { col: "var(--wh-fol)", bg: "var(--blubg)", ink: "var(--blu)" },
      fertile: { col: "var(--wh-fer)", bg: "var(--okbg)", ink: "var(--wh-fer)" },
      luteal: { col: "var(--wh-lut)", bg: "var(--warnbg)", ink: "var(--warnink)" },
    };
    const PHASE_NAME = { period: "월경기", follicular: "여포기", fertile: "가임 및 배란", luteal: "황체기" };
    // the four bands come from Go's slots as they are, so a 26-, 29- or
    // 30-day cycle laid on 28 keeps its own period and fertile window
    const slots = (w.slots || []).slice().sort((a, b) => a.slot - b.slot);
    const isFertile = (s) => !!(s.fertile || s.ovulation);
    const firstFertile = slots.findIndex(isFertile);
    const phaseOf = slots.map((s, i) => s.period ? "period" : isFertile(s) ? "fertile" : firstFertile < 0 || i < firstFertile ? "follicular" : "luteal");
    const cur = slots.find((s) => s.current) || {};
    const curPhase = cur.current ? phaseOf[slots.indexOf(cur)] : "";
    // a multi-day slot can hold both today and the ovulation day; today is
    // called the ovulation day only when Go's exact day (or a one-day slot)
    // says so
    const ovSlot = slots.find((s) => s.ovulation);
    const exactOvDay = Number.isInteger(w.ovulation_day) && w.ovulation_day > 0 ? w.ovulation_day : (ovSlot && ovSlot.day_start === ovSlot.day_end ? ovSlot.day_start : null);
    const ovDays = exactOvDay != null ? exactOvDay + "일" : (!ovSlot ? "" : ovSlot.day_start === ovSlot.day_end ? ovSlot.day_start + "일" : ovSlot.day_start + "~" + ovSlot.day_end + "일");
    const isOvToday = !!(cur.ovulation && (exactOvDay != null ? w.current_day === exactOvDay : cur.day_start === cur.day_end));
    const [phase, curKey] = isOvToday ? ["배란 추정", "fertile"] : cur.period ? ["월경기", "period"] : cur.fertile ? ["가임기", "fertile"]
      : curPhase === "follicular" ? ["여포기", "follicular"] : curPhase === "luteal" ? ["황체기", "luteal"] : ["주기 계산", "follicular"];
    const curTone = TONE[curKey];
    const svg = svgEl("svg", { class: "ac2-wheel", viewBox: "-8 -8 356 356", role: "img", "aria-label": w.length + "일 주기, " + w.current_day + "일차, " + phase, "text-anchor": "middle" });
    // layer 1: a faint guide ring, then one colored arc per contiguous run
    // of a phase, trimmed at both ends so neighbouring bands stay apart
    const R_ARC = 150, R_OV = 165, GAP = 0.14;
    svg.append(svgEl("circle", { cx: "170", cy: "170", r: String(R_ARC), style: "fill:none;stroke:var(--line);stroke-width:2;opacity:.35" }));
    const runs = [];
    slots.forEach((s, i) => {
      const last = runs[runs.length - 1];
      if (last && last.phase === phaseOf[i] && s.slot === last.end + 1) last.end = s.slot;
      else runs.push({ phase: phaseOf[i], start: s.slot, end: s.slot });
    });
    for (const run of runs) {
      const u1 = run.start - 1 - 0.5 + GAP, u2 = run.end - 1 + 0.5 - GAP;
      const [x1, y1] = ptA(u1, R_ARC), [x2, y2] = ptA(u2, R_ARC);
      const large = u2 - u1 > N / 2 ? 1 : 0;
      svg.append(svgEl("path", { class: "ac2-wheel-arc", d: "M " + f2(x1) + " " + f2(y1) + " A " + R_ARC + " " + R_ARC + " 0 " + large + " 1 " + f2(x2) + " " + f2(y2), style: "fill:none;stroke:" + TONE[run.phase].col + ";stroke-width:10;stroke-linecap:butt" }));
    }
    // the estimated ovulation day is a diamond just outside the fertile band
    // (arc edge 155, diamond inner tip near 158.6), so it never notches the
    // band and today stays the only ringed day
    if (ovSlot) {
      const [ox, oy] = ptA(ovSlot.slot - 1, R_OV);
      svg.append(svgEl("rect", { class: "ac2-wheel-ov", x: "-4.5", y: "-4.5", width: "9", height: "9", rx: "1.5", transform: "translate(" + f2(ox) + " " + f2(oy) + ") rotate(45)", style: "fill:var(--wh-fer)" },
        svgEl("title", {}, ovDays + ", 배란 추정일")));
    }
    // layer 2: the inner dial
    svg.append(svgEl("circle", { cx: "170", cy: "170", r: "104", style: "fill:var(--soft);stroke:var(--line);stroke-width:1.2" }));
    // layer 3: corona, rayStep rays per slot standing on the inner dial and
    // pointing in; the longest sits on Go's current slot and they taper on
    // both sides like a wave. Away from today (or with no current slot)
    // they are faint uniform dial ticks.
    const hasCur = Number.isFinite(cur.slot);
    const curIdx = hasCur ? cur.slot - 1 : 0;
    const corona = svgEl("g", { class: "ac2-corona", "aria-hidden": "true" });
    const R0 = 103;
    const rayStep = N >= 20 ? 2 : Math.max(2, Math.ceil(40 / N));
    const totalRays = N * rayStep;
    const waveSpan = Math.min(5.5, Math.max(2, N * 0.2));
    for (let k = 0; k < totalRays; k++) {
      const u = k / rayStep;
      const a = ((u + 0.5) * 2 * Math.PI) / N;
      const ux = Math.sin(a), uy = -Math.cos(a);
      let d = Infinity;
      if (hasCur) { const raw = Math.abs(u - curIdx); d = Math.min(raw, N - raw); }
      if (hasCur && d <= waveSpan) {
        const wave = Math.pow(Math.cos((d / waveSpan) * (Math.PI / 2)), 1.55);
        const len = 5 + 22 * wave;
        const sw = (2.0 + 2.0 * wave).toFixed(2);
        const op = (0.22 + 0.78 * wave).toFixed(2);
        corona.append(svgEl("line", { x1: f2(C + R0 * ux), y1: f2(C + R0 * uy), x2: f2(C + (R0 - len) * ux), y2: f2(C + (R0 - len) * uy), "stroke-linecap": "round", "data-corona": d === 0 ? "peak" : "wave", style: "stroke:" + curTone.col + ";stroke-width:" + sw + ";opacity:" + op }));
      } else {
        corona.append(svgEl("line", { x1: f2(C + R0 * ux), y1: f2(C + R0 * uy), x2: f2(C + (R0 - 4) * ux), y2: f2(C + (R0 - 4) * uy), "stroke-linecap": "round", style: "stroke:var(--line);stroke-width:1.4;opacity:0.42" }));
      }
    }
    svg.append(corona);
    if (hasCur) {
      const [dx, dy] = ptA(curIdx, 104);
      svg.append(svgEl("circle", { cx: f2(dx), cy: f2(dy), r: "4.5", style: "fill:" + curTone.col }));
    }
    // layer 4: day numbers between the dial and the arcs; today is drawn
    // last so its circle sits on top of its neighbours. A day is numbered
    // once: where two slots share a day_start (an older payload), the
    // current slot, else the ovulation slot, else the first carries it and
    // the other is left to the arc
    const dayFs = N > 31 ? "10.5px" : "12px", curFs = N > 31 ? "11.5px" : "12.5px";
    const curR = N > 31 ? "11.5" : "13";
    const labelled = new Map();
    const rank = (s) => s.current ? 2 : s.ovulation ? 1 : 0;
    for (const s of slots) {
      const had = labelled.get(s.day_start);
      if (!had || rank(s) > rank(had)) labelled.set(s.day_start, s);
    }
    const shownSlots = slots.filter((s) => labelled.get(s.day_start) === s);
    const ordered = shownSlots.filter((s) => !s.current).concat(shownSlots.filter((s) => s.current));
    for (const s of ordered) {
      const [x, y] = ptA(s.slot - 1, 128);
      const days = s.day_start === s.day_end ? s.day_start + "일" : s.day_start + "~" + s.day_end + "일";
      // a multi-day bin holding both today and the estimated ovulation day
      // names each day so the tooltip never equates the two
      const todayTag = Number.isInteger(w.current_day) ? "오늘 " + w.current_day + "일" : "오늘";
      const splitTags = !(s.current && s.ovulation && !isOvToday) ? null
        : exactOvDay != null ? [todayTag, "배란 추정 " + exactOvDay + "일"] : ["배란 추정 구간 포함", todayTag];
      const tags = [s.period ? "월경" : "", s.fertile ? "가임" : ""].concat(splitTags || [s.ovulation ? "배란 추정" : "", s.current ? "오늘" : ""]);
      const title = svgEl("title", {}, days + tags.filter(Boolean).map((t) => ", " + t).join(""));
      const g = svgEl("g", { transform: "translate(" + f2(x) + " " + f2(y) + ")" }, title);
      if (s.current) {
        g.append(svgEl("circle", { r: curR, style: "fill:" + curTone.bg + ";stroke:" + curTone.col + ";stroke-width:2" }),
          svgEl("text", { y: "4.5", style: "font-size:" + curFs + ";font-weight:800;fill:" + curTone.ink }, String(s.day_start !== s.day_end && Number.isInteger(w.current_day) && w.current_day >= s.day_start && w.current_day <= s.day_end ? w.current_day : s.day_start)));
      } else if (s.ovulation) {
        g.append(svgEl("text", { y: "4.5", style: "font-size:" + curFs + ";font-weight:800;fill:var(--wh-fer)" }, String(s.day_start !== s.day_end && exactOvDay != null && exactOvDay >= s.day_start && exactOvDay <= s.day_end ? exactOvDay : s.day_start)));
      } else {
        g.append(svgEl("text", { y: "4.5", style: "font-size:" + dayFs + ";font-weight:500;fill:var(--ink)" }, String(s.day_start)));
      }
      svg.append(g);
    }
    // layer 5: the readout, inside r 74 so the corona never touches it
    svg.append(svgEl("text", { x: "170", y: "148", style: "font-size:13.5px;font-weight:650;fill:" + curTone.ink }, phase),
      svgEl("text", { x: "170", y: "184", style: "font-size:32px;font-weight:750;fill:var(--ink)" }, w.current_day + "일차"),
      svgEl("text", { x: "170", y: "207", style: "font-size:13.5px;fill:var(--ink2)" }, w.length + "일 주기"));
    // caption and the 2x2 band legend, days read from Go's slots
    const bands = ["period", "follicular", "fertile", "luteal"].map((key) => {
      const own = slots.filter((s, i) => phaseOf[i] === key);
      if (!own.length) return null;
      return [PHASE_NAME[key], Math.min(...own.map((s) => s.day_start)), Math.max(...own.map((s) => s.day_end)), TONE[key]];
    }).filter(Boolean);
    const note = !hasCur ? null : el("div", { class: "ac2-wheel-note" }, isOvToday ? w.current_day + "일차는 주기 계산에서 배란 추정일에 해당하는 날이에요."
      : w.current_day + "일차는 주기 계산에서 " + phase + " 구간에 해당하는 날이에요.");
    const legend = el("div", { class: "ac2-wheel-legend" }, ...bands.map(([name, a, b, tone]) => el("div", { class: "ac2-kv" },
      el("span", {}, el("i", { style: "background:" + tone.col }), name),
      el("span", { style: "color:var(--ink2);font-variant-numeric:tabular-nums" }, a === b ? a + "일" : a + "~" + b + "일"))));
    if (ovSlot) legend.append(el("div", { class: "ac2-kv ac2-wheel-ov-row" },
      el("span", {}, el("i", { class: "ac2-wheel-ov-ic" }), "배란 추정일"),
      el("span", { style: "color:var(--wh-fer);font-weight:700;font-variant-numeric:tabular-nums" }, ovDays)));
    const parts = [svg];
    if (note) parts.push(note);
    parts.push(legend);
    if (slots.length && w.length && slots.length !== w.length) parts.push(el("div", { class: "ac2-help", style: "text-align:center;margin-top:8px" }, "한 칸은 실제 주기 " + w.length + "일을 " + N + "칸에 나눈 자리예요."));
    return el("div", { class: "ac2-field" }, ...parts);
  }
  // which of the three pictures a person's state is (from Go's state only)
  function pregnancyMode(st) {
    if (st.mode != null) return st.mode === "cycle" ? "" : st.mode;
    if (st.recovery_progress && st.recovery_progress.active) return "postpartum";
    if (st.cause_unknown || (st.pregnancy && !st.pregnancy.Observed)) return "unaware";
    if (st.pregnancy) return "confirmed";
    return "";
  }
  const PREG_MODES = [["unaware", "미인지 추정"], ["confirmed", "임신 확인"], ["postpartum", "산후 회복"]];
  // a track: stages over a ruler, a bar with a marker, and ticks; at = place (0..1)
  function bodyTrack(stages, bar, mark, ticks, extra) {
    return el("div", { class: "ac2-preg" },
      el("div", { class: "ac2-pstages", style: "grid-template-columns:" + stages.map((s) => s.span + "fr").join(" ") },
        ...stages.map((s) => el("div", {}, el("b", { style: s.now ? "color:var(--accink)" : "" }, s.label), el("span", {}, s.range)))),
      el("div", { class: "ac2-pbar" }, ...bar, ...(extra || []), mark),
      el("div", { class: "ac2-pticks" }, ...ticks.map(([at, text]) => el("span", { style: "left:" + (100 * at).toFixed(2) + "%" }, text))));
  }
  function pregnancyTrack(st, unaware) {
    // the obstetric ruler: three trimesters to 40 weeks, full term from 37
    const pct = (n) => (100 * Math.min(40, Math.max(0, n))) / 40 + "%";
    const known = st.trimester > 0 && Number.isFinite(st.gestational_week);
    const week = known ? st.gestational_week + (st.gestational_day || 0) / 7 : 0;
    const stages = [{ label: "1분기", range: "0~13주", span: 14, now: st.trimester === 1 }, { label: "2분기", range: "14~27주", span: 14, now: st.trimester === 2 },
      { label: "3분기", range: "28~40주", span: 12, now: st.trimester === 3 }];
    const bar = known ? [el("i", { class: unaware ? "p-est" : "p-now", style: "width:" + pct(week) }), el("i", { class: "p-ahead" })] : [el("i", { class: "p-ahead" })];
    const mark = known ? el("i", { class: "ac2-pmark", ...(unaware ? { "data-tone": "warn" } : {}), style: "left:" + pct(week) }) : null;
    return bodyTrack(stages, bar, mark, [[0, "0주"], [14 / 40, "14주"], [28 / 40, "28주"], [37 / 40, "37주 만삭"]], [el("i", { class: "ac2-pterm", style: "left:" + pct(37), "aria-hidden": "true" })]);
  }
  function recoveryTrack(rp) {
    const total = Number(rp.total_days) || 0;
    const day = rp.display_day ?? rp.day;
    if (!(total > 0)) return null;
    const marks = [0, ...[...new Set((rp.boundaries || []).filter((b) => b > 0 && b < total))].sort((a, b) => a - b), total];
    const names = ["초기", "중기", "후기"];
    const stages = marks.slice(1).map((end, i) => ({ label: names[i] || "구간 " + (i + 1), range: (marks[i] + (i ? 1 : 0)) + "~" + end + "일", span: end - marks[i], now: day > marks[i] && day <= end }));
    const pct = (n) => (100 * Math.min(total, Math.max(0, n))) / total + "%";
    return bodyTrack(stages, [el("i", { class: "p-now", style: "width:" + pct(day) }), el("i", { class: "p-ahead" })], el("i", { class: "ac2-pmark", style: "left:" + pct(day) }),
      marks.map((n) => [n / total, n + "일"]));
  }
  // the body summary in Korean (2.0): Go's delivered English lines read back
  // into plain Korean for the screen. Only the dates, days and names Go wrote
  // are shown; nothing is computed here. The lines themselves stay as sent
  // (the raw disclosure under the summary), so the prompt is never changed.
  const BODY_PHASE_KO = { menstrual: "월경기", follicular: "여포기", ovulatory: "가임 및 배란", luteal: "황체기", premenstrual: "월경 전 (PMS)" };
  const BODY_PHASE_SHORT = { menstrual: "월경기", follicular: "여포기", ovulatory: "가임기", luteal: "황체기", premenstrual: "월경 전" };
  const BODY_PREG_STAGE_KO = { "very early": "극초기", early: "초기", mid: "중기", late: "후기" };
  const BODY_TRIMESTER_KO = { "1st": "임신 초기", "2nd": "임신 중기", "3rd": "임신 후기" };
  // every tendency word of internal/body/tendency.go, and its "none" texts
  const BODY_WORD_KO = {
    "cramps": "생리통", "lower back ache": "허리 통증", "shorter temper when the cramps are bad": "통증 시 예민함", "fatigue": "피로감", "low energy": "기력 저하", "wants rest and comfort": "휴식과 위로 욕구",
    "rising energy": "활력 상승", "brighter mood": "기분 밝아짐", "more sociable": "사교적임",
    "heightened libido": "성욕 증가", "confidence": "자신감 상승", "mild pelvic twinge": "가벼운 골반 뻐근함",
    "calmer, lower energy": "차분하고 기력 다소 저하", "warmer body": "체온 약간 오름", "appetite up": "식욕 증가",
    "bloating": "복부 팽만", "breast tenderness": "가슴 통증", "irritability": "짜증/예민함", "cravings": "음식 당김", "mood swings": "감정 기복", "more easily hurt or tearful": "서운함/눈물 잦아짐",
    "unusual tiredness": "유별난 피로감", "emotions closer to the surface": "감정 예민해짐",
    "nausea": "입덧/메스꺼움", "food aversions": "음식 거부감", "nausea makes her short-tempered": "입덧으로 예민함",
    "more energy": "활력 회복", "growing belly": "배 불러옴", "round ligament aches": "아랫배 당김", "back ache": "허리 통증",
    "back pain": "허리 통증", "shortness of breath": "숨 가쁨", "swollen feet": "발 부종", "poor sleep": "수면 불편", "restless and uneasy": "불안/초조함", "tires and gets frustrated easily": "쉽게 피곤하고 답답함",
    "soreness": "몸 뻐근함", "exhaustion": "심한 피로",
    "tightenings that come and go": "간헐적 배 뭉침", "needs to rest more": "충분한 휴식 필요",
    "bleeding": "출혈", "cramping as the womb shrinks": "자궁 수축통", "soreness where she is healing": "회복 부위 통증", "deep exhaustion": "심한 피로", "hard to move far": "장거리 이동 어려움", "breasts filling": "가슴 뭉침", "tearful, up-and-down days": "눈물과 감정 기복",
    "still healing": "회복 진행 중", "broken sleep": "수면 자주 깸", "tires quickly": "쉽게 피곤함",
    "strength coming back slowly": "체력 서서히 회복", "tires more easily than before": "이전보다 쉽게 피로",
    "tiredness": "피로감", "body still settling": "몸 상태 안정 중",
    "no cramps": "생리통 없음", "few premenstrual changes": "월경 전 변화 적음", "no nausea": "입덧 없음", "little discomfort": "불편감 적음", "steady mood": "기분 안정",
    "few noticeable changes": "눈에 띄는 변화 적음", "none": "없음",
  };
  const BODY_WORD_LEVEL = { mild: ["가벼움", ""], moderate: ["보통", "acc"], strong: ["심함", "warn"], severe: ["심함", "warn"] };
  const BODY_LOSS_NOTE_KO = "감정은 이 임신이 이야기 속에서 어떤 의미였는지에 따라 달라요. 이야기를 따르고 아무것도 단정하지 않아요.";
  const BODY_CONSTITUTION_KO = { "fertility": "가임력", "frailty": "체질 취약도", "period cramps": "생리통", "premenstrual symptoms": "월경 전 증상", "pregnancy nausea": "입덧", "pregnancy discomfort": "임신 불편감", "recovery": "회복" };
  const BODY_TRAIT_VALUE_KO = { subfertile: "난임", infertile: "불임", none: "없음", mild: "가벼움", moderate: "보통", marked: "뚜렷함", strong: "심함", severe: "심함", fast: "빠름", slow: "느림" };
  // a phase or stage label in Korean; full names the phase on its own (the
  // header), else it goes with its days. A label not known stays as Go gave it
  function bodyStageKo(label, full) {
    const s = String(label == null ? "" : label).trim();
    const names = full ? BODY_PHASE_KO : BODY_PHASE_SHORT;
    let m = s.match(/^((?:menstrual|follicular|ovulatory|luteal|premenstrual)(?: or (?:menstrual|follicular|ovulatory|luteal|premenstrual))*)\s*\(cycle day\s*([^)]+)\)$/);
    if (m) return m[1].split(" or ").map((n) => names[n]).join(" 또는 ") + " (" + m[2].split(" or ").map((d) => d.trim() + "일차").join(" 또는 ") + ")";
    if (BODY_PHASE_KO[s]) return names[s];
    if ((m = s.match(/^unexplained body changes, (very early|early|mid|late) stage$/))) return "원인 모를 몸 변화 (" + BODY_PREG_STAGE_KO[m[1]] + " 단계)";
    if ((m = s.match(/^(very early|early|mid|late) pregnancy$/))) return "임신 " + BODY_PREG_STAGE_KO[m[1]];
    if ((m = s.match(/^after the birth \(day (\d+)\)$/))) return "출산 뒤 회복 (" + m[1] + "일차)";
    if ((m = s.match(/^after the pregnancy loss \(day (\d+)\)$/))) return "유산 뒤 회복 (" + m[1] + "일차)";
    if ((m = s.match(/^recovery after the pregnancy ended \(day (\d+)\)$/))) return "임신 종료 뒤 회복 (" + m[1] + "일차)";
    if (s === "recovering") return "산후/회복기";
    if (s === "modeled_implanted_pregnancy") return "모형 임신";
    if (s === "modeled_birth_completed") return "모형 만삭 도달 (출산 미확인)";
    if (full && s === "estimated") return "모형 추정";
    return s;
  }
  // a range as Go wrote it ("a~b"), spaced for reading
  const bodyRangeKo = (r) => String(r).trim().replace(/~/g, " ~ ");
  // one tendency word as a chip: its Korean, its intensity, or Go's own words
  function bodyWordChip(word) {
    const w = String(word).trim();
    let m = w.match(/^late period: overdue by (\d+) days?$/);
    if (m) return tag("월경 지연 (" + m[1] + "일)", "warn");
    m = w.match(/^(.*?) \((mild|moderate|strong|severe)\)$/);
    const base = m ? m[1] : w, level = m ? BODY_WORD_LEVEL[m[2]] : null;
    const ko = BODY_WORD_KO[base] || base;
    return tag(level ? ko + " (" + level[0] + ")" : ko, level && level[1] ? level[1] : "");
  }
  // a list of words split at ", ", the words that hold a comma kept whole
  function bodyWordList(text) {
    const parts = String(text).split(", "), out = [];
    const bare = (s) => s.replace(/ \((?:mild|moderate|strong|severe)\)$/, "");
    for (let i = 0; i < parts.length; i++) {
      if (i + 1 < parts.length && BODY_WORD_KO[bare(parts[i] + ", " + parts[i + 1])]) { out.push(parts[i] + ", " + parts[i + 1]); i++; } else if (parts[i]) out.push(parts[i]);
    }
    return out;
  }
  // the tendency line: "- body tendency NAME [felt by her...]: PHASE — WORDS"
  function bodyTendencyParse(l) {
    const m = String(l).match(/^- body tendency .*?\[(felt by her[^\]]*)\]: (.+?) — (.+)$/);
    if (!m) return null;
    let [, who, phase, words] = m;
    const out = { phase, causeUnknown: /no one knows/.test(who), groups: [], note: "", hideFrom: "" };
    const cut = words.indexOf(" | unaware, hide from: ");
    if (cut >= 0) { out.hideFrom = words.slice(cut + " | unaware, hide from: ".length); words = words.slice(0, cut); }
    const note = words.match(/ \((how she feels [^)]*)\)$/);
    if (note) { out.note = BODY_LOSS_NOTE_KO; words = words.slice(0, note.index); }
    if (/^if [a-z]+: /.test(words)) {
      for (const g of words.split("; ")) {
        const gm = g.match(/^if ([a-z]+): (.*)$/);
        out.groups.push(gm ? { label: (BODY_PHASE_SHORT[gm[1]] || gm[1]) + "일 경우", words: bodyWordList(gm[2]) } : { label: "", words: bodyWordList(g) });
      }
    } else out.groups.push({ label: "", words: bodyWordList(words) });
    return out;
  }
  // the clauses Go writes after the first of a pregnancy or recovery line,
  // each after "; " (lines.go personLines and recoveryLine); a "; " inside a
  // name is no clause. A birth line has its own grammar (bodyBirthParse) and
  // a calculated line is split on its own, so no cycle word is here
  const BODY_PARENT_STARTS = ["parent established: ", "parent candidates: ", "modeled partner: ", "modeled parent candidates: "];
  const BODY_PREG_CLAUSES = ["modeled term ", "gestational week ", "confirmed ", "postpartum week ", ...BODY_PARENT_STARTS];
  // split on "; " only outside parentheses and only before a clause Go
  // writes, so a qualifier's own "; " (as in "(modeled, ...; not a confirmed
  // father)") and a name's own "; " (as in "Bob; Jr") stay with their clause
  function splitTopSemi(s) {
    s = String(s);
    const out = [];
    let depth = 0, from = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
      else if (depth === 0 && c === ";" && s[i + 1] === " ") {
        const clause = BODY_PREG_CLAUSES.find((w) => s.startsWith(w, i + 2));
        if (clause) {
          out.push(s.slice(from, i)); from = i + 2;
          if (BODY_PARENT_STARTS.includes(clause)) break;
          i++;
        }
      }
    }
    out.push(s.slice(from));
    return out;
  }
  // the " | " clauses Go writes after a pregnancy (who knows of it, who it is
  // hidden from; lines.go writes them on no other line); a " | " inside
  // parentheses or a name is no clause, and neither is one whose rest still
  // carries a parent's qualifier (Go writes the bars after the parent clause)
  const BODY_BAR_STARTS = ["knows: ", "unaware, hide from: ", "hide from: "];
  const BODY_PARENT_QUAL_END = /\((?:modeled, not known to anyone, not (?:a confirmed father|confirmed)|not a confirmed father|secret: .+? do not know who the father is)\)(?=$| \| (?:knows: |unaware, hide from: |hide from: ))/;
  function splitBarClauses(rest) {
    const s = String(rest), out = [];
    let depth = 0, from = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
      else if (depth === 0 && c === " " && s.startsWith(" | ", i)) {
        const w = BODY_BAR_STARTS.find((x) => s.startsWith(x, i + 3));
        if (w && !BODY_PARENT_QUAL_END.test(s.slice(i + 3 + w.length))) { out.push(s.slice(from, i)); from = i + 3; i += 2; }
      }
    }
    out.push(s.slice(from));
    return out;
  }
  // the first "needle" of s at or after "from" outside parentheses, or -1
  function indexTopLevel(s, needle, from) {
    let depth = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (i >= from && depth === 0 && s.startsWith(needle, i)) return i;
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
    }
    return -1;
  }
  // a birth line's rest as lines.go writes it (no "; " clause list and no
  // " | " bar): "gave birth DAY[; child CHILD]; mother WHO; father FATHER",
  // the father (fatherOf) running to the end of the line whatever it holds.
  // who is the line's own person (the mother Go writes); null when the rest
  // is not of that shape
  // strict (the person given apart, as Go's record holds it): only the one
  // exact "; mother WHO; father " is read, never a first "; mother " or
  // "; father ", and a line where that is missing, repeated or preceded by
  // another parent or a second child is not read (null)
  function bodyBirthParse(rest, who, strict) {
    const s = String(rest);
    if (!s.startsWith("gave birth ")) return null;
    if (strict) {
      if (!who) return null;
      const key = "; mother " + who + "; father ";
      const at = indexTopLevel(s, key, 0);
      if (at < 0 || s.indexOf(key) !== at || s.indexOf(key, at + 1) >= 0) return null;
      const head = s.slice("gave birth ".length, at);
      const c1 = head.indexOf("; child ");
      if (head.includes("; mother ") || head.includes("; father ") || (c1 >= 0 && head.indexOf("; child ", c1 + 1) >= 0)) return null;
      const fAt = at + ("; mother " + who).length;
      return { day: c1 >= 0 ? head.slice(0, c1) : head, child: c1 >= 0 ? head.slice(c1 + "; child ".length) : "", father: s.slice(fAt + "; father ".length) };
    }
    // the mother is the line's person: find "; mother WHO; father " first,
    // else the first "; mother " and the first "; father " after it
    let mIdx = who ? indexTopLevel(s, "; mother " + who + "; father ", 0) : -1, fIdx;
    if (mIdx >= 0) fIdx = mIdx + ("; mother " + who).length;
    else {
      mIdx = indexTopLevel(s, "; mother ", 0);
      fIdx = indexTopLevel(s, "; father ", mIdx >= 0 ? mIdx + 2 : 0);
    }
    if (fIdx < 0) return null;
    if (mIdx < 0 || mIdx > fIdx) mIdx = fIdx;
    const head = s.slice("gave birth ".length, mIdx);
    const cIdx = head.indexOf("; child ");
    return {
      day: cIdx >= 0 ? head.slice(0, cIdx) : head,
      child: cIdx >= 0 ? head.slice(cIdx + "; child ".length) : "",
      father: s.slice(fIdx + "; father ".length),
    };
  }
  // split at the given characters outside parentheses ("Alice (M), Bob" is
  // two parts, "Alice (M; x)" one)
  function splitTopDelim(s, chars) {
    const out = [];
    let depth = 0, from = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
      else if (depth === 0 && chars.includes(c)) { out.push(s.slice(from, i)); from = i + 1; }
    }
    out.push(s.slice(from));
    return out;
  }
  // the last balanced " (...)" group of s: { head, inner }, or null when s
  // does not end in one (a nested "(M)" stays inside its group)
  function popTrailingParen(s) {
    s = String(s).trimEnd();
    if (!s.endsWith(")")) return null;
    let depth = 0;
    for (let i = s.length - 1; i >= 0; i--) {
      if (s[i] === ")") depth++;
      else if (s[i] === "(" && --depth === 0) {
        if (i === 0 || s[i - 1] !== " ") return null;
        const head = s.slice(0, i).trimEnd();
        return head ? { head, inner: s.slice(i + 1, s.length - 1) } : null;
      }
    }
    return null;
  }
  // a group Go writes after a parent's names: its secret or its qualifiers
  const BODY_QUAL_TOKENS = ["modeled", "modeled candidates", "a secret known to no one", "known to no one", "not known to anyone", "not a confirmed father", "not confirmed"];
  function bodyIsGoQualifier(inner) {
    if (/^secret: /.test(inner)) return true;
    return splitTopDelim(inner, [";", ","]).some((t0) => { const t = t0.trim(); return BODY_QUAL_TOKENS.includes(t) || /\S included$/.test(t); });
  }
  // the people of a parent clause with every qualifier Go wrote kept: the
  // names, the Korean qualifiers for the label (an unknown one verbatim), and
  // whether they are candidates; who does not know the father is a note
  function bodyPersonsKo(v, addNote) {
    let s = String(v).trim(), candidate = false, modeled = false, secret = false, included = "";
    const quals = [];
    const add = (q) => { if (!quals.includes(q)) quals.push(q); };
    // the trailing groups, right to left: Go's own groups, and the last
    // group whatever it is (an unknown qualifier, kept verbatim); a group
    // before Go's groups that is not Go's stays part of the name
    const groups = [];
    for (let g = popTrailingParen(s); g && (!groups.length || bodyIsGoQualifier(g.inner)); g = popTrailingParen(s)) { groups.unshift(g.inner); s = g.head; }
    for (const inner of groups) {
      const sm = inner.match(/^secret: (.+) do not know who the father is$/);
      if (sm) { addNote("비밀: " + sm[1] + "은(는) 아버지가 누구인지 몰라요."); continue; }
      for (const t0 of splitTopDelim(inner, [";", ","])) {
        const t = t0.trim();
        let m;
        if (!t) continue;
        if (t === "modeled") { modeled = true; add("모형 추정"); }
        else if (t === "modeled candidates") { modeled = candidate = true; add("모형 추정"); }
        else if (t === "a secret known to no one") { secret = true; add("아무도 모름"); }
        else if (t === "known to no one" || t === "not known to anyone") add("아무도 모름");
        else if ((m = t.match(/^(.+) included$/))) included = m[1];
        else if (t === "not a confirmed father") { add("확정 아님"); addNote("친부 확정 상태가 아니에요."); }
        else if (t === "not confirmed") add("확정 아님");
        else add(t);
      }
    }
    s = s.trim();
    if (/^one of /.test(s)) { candidate = true; s = s.slice("one of ".length); }
    if (s === "unknown") s = "모름";
    if (secret) addNote((modeled ? (candidate ? "모형 추정 후보이며, " : "모형 추정이며, ") : "") + "아무도 알지 못하는 비밀이에요" + (included ? " (" + included + " 포함)" : "") + ".");
    else if (included) add(included + " 포함");
    return { names: s.trim(), quals, candidate };
  }
  // the fact and calculated lines: rows, status tags and notes, as Go wrote them
  // skip: { pregnancy, births } leaves out the lines a structured state
  // (state.pregnancy, state.births) already shows
  // knownWho: the line's person given apart (givenBodyRow); a birth line is
  // then read only by bodyBirthParse's strict rule and is left unread
  // (not parsed) when that fails
  function bodyFactsParse(rawLines, skip, knownWho) {
    const rows = [], tags = [], notes = [];
    let phase = "", parsed = false;
    const addNote = (t) => { if (!notes.includes(t)) notes.push(t); };
    // with more than one birth line, each birth's secret says which birth it is
    const rawBirthCount = rawLines.filter((l) => /^- body (?!tendency ).*?\[story fact[^\]]*\]: gave birth /.test(String(l))).length;
    for (const l of rawLines) {
      if (/^- body note: /.test(l)) { parsed = true; addNote("최근 답장은 아직 읽지 않았어요. 그 답장에서 지난 날과 일어난 일은 아래 계산에 들어가지 않았어요."); continue; }
      const m = String(l).match(/^- body (?!tendency ).*?\[(calculated|modeled|story fact)([^\]]*)\]: (.*)$/);
      if (!m) continue;
      const [, kind, flags, rest] = m;
      if (skip && skip.pregnancy && kind !== "calculated" && /^(?:pregnancy (?:confirmed|since) |modeled term reached \(no birth observed\) since )/.test(rest)) continue;
      if (skip && skip.births && kind === "story fact" && /^gave birth /.test(rest)) continue;
      const isPublic = /\bpublic\b/.test(flags);
      if (/not known to anyone/.test(flags)) addNote("배경 모형 계산값이며 작중 인물은 스스로 알지 못해요.");
      if (kind === "calculated") {
        parsed = true;
        for (const seg of rest.split("; ")) {
          let s;
          if ((s = seg.match(/^species (.+)$/))) rows.push(["종족", s[1]]);
          else if ((s = seg.match(/^on (.+?) cycle day (\S+) \((.+)\)$/))) {
            const ref = s[3] === "model start" ? "모형 시작" : s[3].replace(/^period started (.+)$/, "$1 월경 시작 기준");
            rows.push(["기준 날짜", s[1] + ", 주기 " + s[2] + "일차 (" + ref + ")"]);
            tags.push(["이야기 속 오늘 " + s[1], ""]);
          } else if ((s = seg.match(/^period (now|possible|no)$/))) {
            if (s[1] === "now") tags.unshift(["월경 중", "vio"]);
            else if (s[1] === "possible") tags.unshift(["월경 가능", "vio"]);
          } else if ((s = seg.match(/^fertile window possible: (yes|no)$/))) tags.push(s[1] === "yes" ? ["가임 가능", "ok"] : ["가임 구간 아님", ""]);
          else if ((s = seg.match(/^next period (.+)$/))) rows.push(["다음 월경 예정", bodyRangeKo(s[1])]);
          else if ((s = seg.match(/^next cycle starts (.+)$/))) rows.push(["다음 주기 시작", bodyRangeKo(s[1])]);
          else if ((s = seg.match(/^fertile window (.+?), ovulation (.+)$/))) rows.push(["가임 구간", bodyRangeKo(s[1])], ["배란 추정일", bodyRangeKo(s[2])]);
          else if ((s = seg.match(/^phase ([a-z]+)$/))) phase = s[1];
        }
        continue;
      }
      // a parent row: the label carries every qualifier Go wrote, so an
      // unconfirmed, candidate, modeled or secret parent never reads as fact
      const parentRow = (base, v, pre, note) => {
        const p = bodyPersonsKo(v, note || addNote);
        const q = pre.concat(p.quals.filter((x) => !pre.includes(x)));
        rows.push([(p.candidate && base === "아버지" ? "아버지 후보" : base) + (q.length ? " (" + q.join(", ") + ")" : ""), p.names]);
      };
      // a birth: its own grammar (lines.go personLines, fatherOf), no " | "
      // bar and no clause split, the father running to the end of the line
      const isBirth = kind === "story fact" && /^gave birth /.test(rest);
      const birth = !isBirth ? null : knownWho !== undefined ? bodyBirthParse(rest, String(knownWho), true)
        : bodyBirthParse(rest, String(l).slice("- body ".length, String(l).length - rest.length - (" [" + kind + flags + "]: ").length));
      if (isBirth && !birth && knownWho !== undefined) continue;
      if (birth) {
        parsed = true;
        rows.push(["출산", birth.day + (birth.child ? ", 아이 " + birth.child : "")]);
        rows.push(["공개 여부", isPublic ? "공개된 사실" : "비공개 사실"]);
        // a secret of this birth, named by its day and child when there is more than one
        const ownBirthNote = (t) => addNote(rawBirthCount > 1 && t !== "친부 확정 상태가 아니에요."
          ? birth.day + " 출산" + (birth.child ? " (" + birth.child + ")" : "") + " " + t : t);
        const CAND = "not established; candidates ";
        if (birth.father === "not established") rows.push(["아버지", "확정 안 됨"]);
        else if (birth.father.startsWith(CAND)) { rows.push(["아버지", "확정 안 됨"]); parentRow("아버지 후보", birth.father.slice(CAND.length), [], ownBirthNote); }
        else parentRow("아버지", birth.father, [], ownBirthNote);
        continue;
      }
      // the pregnancy, the recovery and the constitution
      const [main, ...bars] = splitBarClauses(rest);
      const segs = splitTopSemi(main);
      let s;
      if ((s = segs[0].match(/^pregnancy confirmed (.*)$/))) {
        parsed = true;
        tags.push(["임신 확인", "acc"]);
        rows.push(["임신 확인일", s[1].trim() || "날짜 모름"]);
      } else if ((s = segs[0].match(/^(pregnancy|modeled term reached \(no birth observed\)) since (.+?), modeled birth ([^,]+)(?:, gestational week (\d+), (\S+) trimester)?$/))) {
        parsed = true;
        tags.push(s[1] === "pregnancy" ? ["임신 추정 (본인 미인지)", "warn"] : ["모형 만삭 도달 (출산 미확인)", "warn"]);
        rows.push(["임신 시작 (모형)", s[2]], ["출산 예정 (모형)", s[3]]);
        if (s[4]) rows.push(["임신 주수 (모형)", s[4] + "주, " + (BODY_TRIMESTER_KO[s[5]] || s[5])]);
      } else if ((s = segs[0].match(/^recovering$/))) {
        parsed = true;
        tags.push(["회복 중", "ok"]);
      } else if ((s = segs[0].match(/^gave birth (.+)$/))) {
        parsed = true;
        const child = segs.map((x) => x.match(/^child (.+)$/)).find(Boolean);
        rows.push(["출산", s[1] + (child ? ", 아이 " + child[1] : "")]);
      } else if ((s = segs[0].match(/^constitution: (.+)$/))) {
        parsed = true;
        const traits = main.slice(main.indexOf("constitution: ") + "constitution: ".length).split("; ").map((t) => {
          const k = Object.keys(BODY_CONSTITUTION_KO).find((x) => t.startsWith(x + " "));
          if (!k) return t;
          const v = t.slice(k.length + 1);
          return BODY_CONSTITUTION_KO[k] + " " + (BODY_TRAIT_VALUE_KO[v] || v);
        });
        rows.push(["체질 (이야기 기록)", traits.join(", ")]);
        continue;
      } else continue;
      if (kind === "story fact") rows.push(["공개 여부", isPublic ? "공개된 사실" : "비공개 사실"]);
      for (const seg of segs.slice(1)) {
        let x;
        if ((x = seg.match(/^modeled term ends (.+?) \(/))) rows.push(["만삭 예정 (모형)", x[1]]);
        else if ((x = seg.match(/^modeled term reached (.+?) \(/))) rows.push(["모형 만삭 도달 (출산 미관찰)", x[1]]);
        else if ((x = seg.match(/^gestational week (\d+), (\S+) trimester/))) rows.push(["임신 주수 (모형)", x[1] + "주, " + (BODY_TRIMESTER_KO[x[2]] || x[2])]);
        else if ((x = seg.match(/^confirmed (\d+) weeks? ago$/))) rows.push(["확인 뒤 지난 기간", x[1] + "주"]);
        else if ((x = seg.match(/^postpartum week (\d+)$/))) rows.push(["산후 주차", x[1] + "주차"]);
        else if ((x = seg.match(/^parent established: (.+)$/))) parentRow("아버지", x[1], []);
        else if ((x = seg.match(/^parent candidates: (.+)$/))) parentRow("아버지 후보", x[1], []);
        else if ((x = seg.match(/^modeled partner: (.+)$/))) parentRow("상대", x[1], ["모형 추정"]);
        else if ((x = seg.match(/^modeled parent candidates: (.+)$/))) parentRow("부모 후보", x[1], ["모형 추정"]);
      }
      for (const b of bars) {
        let x;
        if ((x = b.match(/^knows: (.+)$/))) rows.push(["알고 있는 사람", x[1]]);
        else if ((x = b.match(/^unaware, hide from: (.+)$/))) rows.push(["숨길 상대", x[1]]);
      }
    }
    return { rows, tags, notes, phase, parsed };
  }
  // the structured pregnancy (state.pregnancy with its additive screen
  // fields) and births (state.births, latest first) as blocks of tags and
  // rows, each name read from its own field so no delimiter in a name is ever
  // split; the parent rows follow lines.go personLines and fatherOf one to one
  const bodyNamesOf = (list) => (Array.isArray(list) ? list : []).filter((x) => x != null && x !== "").map(String);
  function bodyStructuredFacts(st, whoName, addNote) {
    const blocks = [];
    let modeledPregnancy = false;
    const pg = st && st.pregnancy && typeof st.pregnancy === "object" && (typeof st.pregnancy.since_text === "string" || typeof st.pregnancy.birth_day_text === "string") ? st.pregnancy : null;
    const births = st && Array.isArray(st.births) ? st.births.filter((b) => b && typeof b === "object") : [];
    const weekText = (w, tri) => w + "주" + (tri ? ", " + (BODY_TRIMESTER_KO[tri] || tri) : "");
    const MODEL_NOTE = "배경 모형 계산값이며 작중 인물은 스스로 알지 못해요.";
    const UNCONFIRMED = "친부 확정 상태가 아니에요.";
    // with more than one birth, each birth's secret says which birth it is
    const many = births.length > 1;
    if (pg) {
      const tags = [], rows = [];
      const since = pg.since_text ? String(pg.since_text) : "", due = pg.birth_day_text ? String(pg.birth_day_text) : "";
      const week = Number(pg.gest_week) || 0, ago = Number(pg.confirmed_weeks_ago) || 0;
      // Go embeds body.Pregnancy without json tags, so live /body sends Observed/Stage/... capitalized
      const observed = !!(pg.observed ?? pg.Observed);
      const stage = String(pg.stage ?? pg.Stage ?? "");
      const visibility = String(pg.visibility ?? pg.Visibility ?? "");
      const paternity = String(pg.paternity ?? pg.Paternity ?? "");
      const modeledParent = !!(pg.modeled_parent ?? pg.ModeledParent);
      if (observed) {
        tags.push(["이야기 사실", "acc"], [visibility === "public" ? "공개" : "비공개", ""]);
        rows.push(["임신 확인", since || "날짜 모름"]);
        if (stage === "modeled_birth_completed") {
          if (due) rows.push(["모형 만삭 도달 (출산 미관찰)", due]);
          addNote(MODEL_NOTE);
        } else {
          if (due) rows.push(["예정일 (모형)", due]);
          if (week > 0) rows.push(["임신 주수 (모형)", weekText(week, pg.trimester)]);
          else if (ago > 0) rows.push(["확인 뒤 지난 기간", ago + "주"]);
        }
      } else {
        modeledPregnancy = true;
        tags.push(["모형 계산", "warn"], ["비공개", ""], ["아무도 모름", "warn"]);
        addNote(MODEL_NOTE);
        rows.push([stage === "modeled_birth_completed" ? "모형 만삭 도달 (출산 미관찰)" : "임신 추정 (모형)",
          (since ? since + " 시작" : "") + (due ? (since ? ", " : "") + "예상 출산 " + due : "")]);
        if (week > 0 && stage !== "modeled_birth_completed") rows.push(["임신 주수 (모형)", weekText(week, pg.trimester)]);
      }
      const names = bodyNamesOf(pg.candidate_names).join(", "), unaware = bodyNamesOf(pg.unaware_names);
      const unawareNote = () => { if (unaware.length) addNote("비밀: " + unaware.join(", ") + "은(는) 아버지가 누구인지 몰라요."); };
      if (modeledParent && paternity === "modeled_link") { rows.push(["상대 (모형 추정, 아무도 모름, 확정 아님)", names]); addNote(UNCONFIRMED); }
      else if (modeledParent) rows.push(["부모 후보 (모형 추정, 아무도 모름, 확정 아님)", names]);
      else if (paternity === "confirmed") { rows.push(["아버지", names]); unawareNote(); }
      else if (paternity === "modeled_link") { rows.push(["상대 (모형 추정, 확정 아님)", names]); addNote(UNCONFIRMED); }
      else if (paternity === "candidates") { rows.push(["아버지 후보", names]); unawareNote(); }
      if (observed) {
        const knows = bodyNamesOf(pg.visible_to), hidden = bodyNamesOf(pg.hidden_from_names);
        if (knows.length) rows.push(["알고 있는 인물", knows.join(", ")]);
        if (hidden.length) rows.push(["모르는 인물 (숨김)", hidden.join(", ")]);
      }
      blocks.push({ tags, rows });
    }
    for (const b of births) {
      const tags = [["이야기 사실", "acc"], [b.visibility === "public" ? "공개" : "비공개", ""]], rows = [];
      const day = b.day == null ? "" : String(b.day), child = b.child ? String(b.child) : "";
      const mother = b.mother ? String(b.mother) : "", motherLabel = mother || (whoName ? String(whoName) : "");
      // the note of this birth, named by its day and child when the card has more than one
      const own = (t) => addNote(many ? day + " 출산" + (child ? " (" + child + ")" : "") + " " + t : t);
      rows.push(["출산", day]);
      if (child) rows.push(["아이", child]);
      if (mother) rows.push(["어머니", mother]);
      const names = bodyNamesOf(b.candidate_names).join(", "), unaware = bodyNamesOf(b.unaware_names);
      const unawareNote = () => { if (unaware.length) own("비밀: " + unaware.join(", ") + "은(는) 아버지가 누구인지 몰라요."); };
      const secretOf = (pre) => own(pre + "아무도 알지 못하는 비밀이에요" + (motherLabel ? " (" + motherLabel + " 포함)" : "") + ".");
      if (b.modeled_parent && b.paternity === "modeled_link") { rows.push(["아버지 (모형 추정, 아무도 모름, 확정 아님)", names]); addNote(UNCONFIRMED); secretOf("모형 추정이며, "); }
      else if (b.modeled_parent) { rows.push(["아버지 후보 (모형 추정, 아무도 모름)", names]); secretOf("모형 추정 후보이며, "); }
      else if (b.paternity === "confirmed") { rows.push(["아버지", names]); unawareNote(); }
      else if (b.paternity === "candidates") { rows.push(["아버지", "확정 안 됨"], ["아버지 후보", names]); unawareNote(); }
      else if (b.paternity === "modeled_link") { rows.push(["아버지 (확정 아님)", names]); addNote(UNCONFIRMED); unawareNote(); }
      else { rows.push(["아버지", "모름"]); unawareNote(); }
      blocks.push({ tags, rows });
    }
    return { blocks, pregnancy: !!pg, births: births.length > 0, modeledPregnancy };
  }
  // the summary card of a person's body: status, schedule rows and the felt
  // changes in Korean, with the exact delivered lines under a disclosure.
  // p is the person of /body ({ name, state }); the pregnancy and births
  // come from state.pregnancy and state.births when Go sends them, the rest
  // (and older payloads) from the delivered lines
  function bodySummaryCard(p, emptyState) {
    const st = (p && p.state) || {};
    const all = Array.isArray(st.lines) ? st.lines : [];
    const notes = [];
    const addNote = (t) => { if (!notes.includes(t)) notes.push(t); };
    const sf = bodyStructuredFacts(st, p && p.name, addNote);
    if (!all.length && !sf.blocks.length) return el("div", { class: "ac2-box ac2-body-summary" }, el("div", { class: "ac2-label" }, "상태 요약"), st.stage_label ? el("b", { class: "ac2-main", style: "font-size:18px" }, bodyStageKo(st.stage_label, true)) : null, el("div", { class: "ac2-help" }, emptyState == null ? "" : emptyState));
    const rawLines = all.map(String).filter((l) => !l.startsWith("["));
    const facts = bodyFactsParse(rawLines, { pregnancy: sf.pregnancy, births: sf.births });
    for (const n of facts.notes) addNote(n);
    const tendencies = rawLines.map(bodyTendencyParse).filter(Boolean);
    const tend = tendencies[0];
    const headline = facts.phase ? BODY_PHASE_KO[facts.phase] || facts.phase
      : tend ? bodyStageKo(tend.phase, true) : st.stage_label ? bodyStageKo(st.stage_label, true) : "";
    const tags = facts.tags.slice();
    if (tend && tend.causeUnknown && !sf.modeledPregnancy && !tags.some(([t]) => t.startsWith("임신 추정"))) tags.push(["원인 모를 몸 변화 (본인 미인지)", "warn"]);
    const parts = [];
    if (headline || tags.length) parts.push(el("div", { class: "ac2-top", style: "align-items:center;flex-wrap:wrap;gap:8px" },
      headline ? el("b", { class: "ac2-main", style: "font-size:18px" }, headline) : null,
      tags.length ? el("div", { class: "ac2-tags" }, ...tags.map(([t, tone]) => tag(t, tone))) : null));
    for (const b of sf.blocks) {
      parts.push(el("div", { class: "ac2-tags" }, ...b.tags.map(([t, tone]) => tag(t, tone))));
      parts.push(...b.rows.map(([k, v]) => line(k, v)));
    }
    parts.push(...facts.rows.map(([k, v]) => line(k, v)));
    for (const t of tendencies) {
      parts.push(el("div", { class: "ac2-body-divider" },
        el("div", { class: "ac2-help" }, "지금 느끼는 변화 (본인 기준)" + (tendencies.length > 1 || (tend && t.phase !== tend.phase) ? ", " + bodyStageKo(t.phase, false) : "")),
        ...t.groups.map((g) => el("div", {}, g.label ? el("span", { class: "ac2-help" }, g.label + " ") : null,
          el("div", { class: "ac2-tags" }, ...g.words.map(bodyWordChip)))),
        t.causeUnknown ? el("div", { class: "ac2-help" }, "본인은 변화만 느끼고, 임신 때문인지는 아무도 몰라요.") : null,
        t.hideFrom ? el("div", { class: "ac2-help" }, "임신 변화를 숨길 상대: " + t.hideFrom) : null,
        t.note ? el("div", { class: "ac2-help" }, t.note) : null));
    }
    for (const n of notes) parts.push(el("div", { class: "ac2-help" }, n));
    if (!facts.parsed && !tendencies.length && !sf.blocks.length) parts.push(el("div", { class: "ac2-help" }, "요약할 수 있는 항목이 없어요. 아래 원문을 확인하세요."));
    // the name prefix goes only where a "[" follows it, so a line without
    // one (a pending-reply note) is kept whole
    const raw = el("details", { class: "ac2-ver" }, el("summary", {}, "몸 상태 영문 원문 보기"),
      el("div", { class: "ac2-help" }, "이 화면의 영문 요약이며, 실제 AI 전달은 몸 상태 예산과 턴 조건에 따라 달라질 수 있어요."),
      ...rawLines.map((l) => el("div", { class: "ac2-meta" }, l.replace(/^- body [^\[]+(?=\[)/, ""))));
    return el("div", { class: "ac2-box ac2-body-summary" }, el("div", { class: "ac2-label" }, "상태 요약"), ...parts, raw);
  }
  // a person's rhythm: the wheel, and the pregnancy or recovery picture; the
  // lock of an unrecognised pregnancy opens only by a recorded confirmation
  function bodyVisual(chatId, p, confirm) {
    const st = p.state || {};
    const mode = pregnancyMode(st);
    const gestation = st.trimester > 0 && Number.isFinite(st.gestational_week)
      ? st.gestational_week + "주 " + (st.gestational_day ?? 0) + "일" : "주수 모름";
    const parts = [];
    if (st.cycle_wheel && mode !== "postpartum") parts.push(el("div", { class: "ac2-box" + (mode ? "" : " ac2-wheelbox") }, mode ? el("div", { class: "ac2-label" }, st.cycle_wheel.length + "일 주기 휠") : null, cycleWheelSvg(st.cycle_wheel)));
    if (mode) {
      const seg = el("div", { class: "ac2-seg", role: "group", "aria-label": "몸 상태" }, ...PREG_MODES.map(([k, label]) => {
        const b = el("button", { type: "button", "aria-pressed": String(k === mode) }, label);
        b.disabled = k !== mode; // the state is Go's: shown, never switched here
        return b;
      }));
      const box = el("div", { class: "ac2-box" }, el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, mode === "postpartum" ? "산후 회복" : "임신 타임라인"), seg));
      const preg = st.pregnancy || {};
      const names = (list) => (list || []).filter(Boolean);
      if (st.stage_label) box.append(line("단계", bodyStageKo(st.stage_label, false)));
      if (mode === "postpartum" && st.recovery_progress) {
        const rp = st.recovery_progress;
        const speed = (BODY_SPEED.find(([v]) => Number(v) === Number(rp.effective_speed ?? rp.speed)) || [])[1] || String(rp.effective_speed ?? rp.speed);
        box.append(...nodes(el("div", { class: "ac2-top", style: "align-items:baseline" }, el("b", { class: "ac2-main", style: "font-size:22px" }, (rp.display_day ?? rp.day) + "일차"),
          tag((BODY_OUTCOME[rp.outcome] || rp.outcome || "회복") + " 뒤 회복 중", "ok")),
          recoveryTrack(rp),
          line("회복 기간 (Go 계산)", rp.total_days + "일"), line("적용된 회복 속도", speed), line("지난 날", (rp.elapsed_days ?? "") + "일"),
          el("div", { class: "ac2-help" }, "회복이 끝나면 주기 휠로 돌아가요.")));
      } else if (mode === "postpartum") {
        box.append(el("div", { class: "ac2-help" }, "회복 진행 정보 없음"));
      } else if (mode === "unaware") {
        const dk = chatId + "|" + p.who + "|confirm_day";
        const day = el("input", { type: "text", "aria-label": "확인한 작중 날", placeholder: "2026/01/02 또는 Day 12", value: bodyDrafts.has(dk) ? bodyDrafts.get(dk) : st.now || "" });
        day.addEventListener("input", () => bodyDrafts.set(dk, day.value));
        const say = el("div", { class: "ac2-help", role: "status" });
        box.append(el("div", { class: "ac2-top", style: "align-items:baseline" }, el("b", { class: "ac2-main", style: "font-size:22px" }, gestation + " (모형 추정)"), tag("아무도 모름 (모델 추정)", "warn")),
          pregnancyTrack(st, true),
          el("div", { class: "ac2-lock", "data-state": "CauseUnknown" }, el("b", { style: "color:var(--warnink)" }, "잠김: 원인 모를 신체 변화만 전달돼요"),
            el("div", { class: "ac2-help" }, "이야기에서 임신이 확인되기 전까지는 본인을 포함해 아무도 임신을 몰라요. 화면을 보거나 바꾸는 것만으로는 바뀌지 않고, 아래 확인을 기록할 때만 풀려요."),
            el("div", { class: "ac2-acts" }, day, sbtn("이야기에서 임신 확인으로 기록", () => {
              const d = day.value.trim();
              if (!d) { say.textContent = "확인한 작중 날을 넣어 주세요."; return; }
              say.textContent = "";
              return confirm(d, dk, day.value);
            }, "ac2-primary")), say));
      } else {
        const chips = [...names(preg.visible_to).map((n) => tag(n + " 알고 있음", "ok")), ...names(preg.hidden_from_names).map((n) => tag(n + " 모름(비밀)", "vio")),
          ...names(preg.unaware_names).map((n) => tag(n + " 아버지를 모름"))];
        box.append(el("div", { class: "ac2-top", style: "align-items:baseline" }, el("b", { class: "ac2-main", style: "font-size:22px" }, gestation), tag("임신 확인", "acc")),
          pregnancyTrack(st, false),
          el("div", { class: "ac2-label" }, "누가 알고 있는가"),
          chips.length ? el("div", { class: "ac2-tags" }, ...chips) : el("div", { class: "ac2-help" }, "알고 있는 사람이 기록되지 않았어요."));
      }
      parts.push(box);
    }
    return parts.length ? el("div", { class: "ac2-grid" }, ...parts) : null;
  }
  // beside the wheel: the countdown, calculated dates, felt changes and recorded facts
  function bodyNextCard(p, onFix) {
    const st = p.state || {}, w = st.cycle_wheel || {};
    const raw = (Array.isArray(st.lines) ? st.lines : []).map(String).filter((l) => !l.startsWith("["));
    const notes = [];
    const addNote = (t) => { if (!notes.includes(t)) notes.push(t); };
    const sf = bodyStructuredFacts(st, p && p.name, addNote);
    const facts = bodyFactsParse(raw, { pregnancy: sf.pregnancy, births: sf.births });
    facts.notes.forEach(addNote);
    const tends = raw.map(bodyTendencyParse).filter(Boolean);
    const val = (...ks) => (facts.rows.find(([k]) => ks.includes(k)) || [])[1] || "";
    const ko = (t) => String(t ?? "").trim().replace(/\d{4}\/(\d{2})\/(\d{2})/g, (_, m, d) => +m + "월 " + +d + "일").replace(/^(\d+월) (\d+일) ~ \1 (\d+일)$/, "$1 $2 ~ $3");
    const cy = st.cycle || {};
    const periodDays = Number(cy.PeriodDays ?? cy.period_days ?? 0) || 0;
    const curDay = Number(w.current_day) || 0, cycleLen = Number(w.length) || 0;
    const hasDay = Number.isFinite(curDay) && Number.isFinite(cycleLen) && curDay > 0 && cycleLen > 0;
    const inPeriod = hasDay && periodDays > 0 && curDay <= periodDays;
    const left = hasDay ? (inPeriod ? Math.max(1, periodDays - curDay + 1) : Math.max(1, cycleLen - curDay + 1)) : null;
    const next = ko(val("다음 주기 시작", "다음 월경 예정"));
    const fert = ko(val("가임 구간")), fertNow = !!((w.slots || []).find((x) => x.current) || {}).fertile;
    const lastDay = fert.split("~").pop().trim();
    const ovRaw = ko(val("배란 추정일")), ovDisplay = ovRaw || lastDay;
    const ref = st.cycle_ref ? ko(st.cycle_ref) + (st.ref_kind === "observed_period_start" ? "에 시작한 월경" : " 기준 계산") : "이야기에 기록이 없어 어림잡았어요";
    const part = (title, ...kids) => el("section", { class: "ac2-next-part" }, el("div", { class: "ac2-next-h" }, title), ...kids);
    const changes = tends.flatMap((t) => t.groups.map((g) => el("div", {},
      g.label ? el("div", { class: "ac2-help" }, g.label) : null, el("div", { class: "ac2-tags" }, ...g.words.map(bodyWordChip)))));
    for (const t of tends) {
      if (t.causeUnknown) addNote("본인은 변화만 느끼고, 임신 때문인지는 아무도 몰라요.");
      if (t.hideFrom) addNote("임신 변화를 숨길 상대: " + t.hideFrom);
      if (t.note) addNote(t.note);
    }
    const otherRows = facts.rows.filter(([k]) => !["기준 날짜", "다음 월경 예정", "다음 주기 시작", "가임 구간", "배란 추정일"].includes(k));
    addNote("배경 모형 계산값이며 작중 인물은 스스로 알지 못해요.");
    return el("div", { class: "ac2-box ac2-next" },
      el("div", { class: "ac2-next-top" },
        el("div", {}, hasDay ? el("div", { class: "ac2-help" }, inPeriod ? "월경이 끝나기까지" : "다음 월경까지") : null,
          el("div", { class: "ac2-next-num" }, hasDay ? left + "일" : bodyStageKo(st.stage_label, true) || "주기 계산 중"),
          next && hasDay ? el("div", { class: "ac2-help" }, inPeriod ? "다음 월경은 " + next + "쯤이에요" : next + "쯤 시작해요") : null),
        ko(st.now) ? el("span", { class: "ac2-tag" }, "이야기 속 오늘 " + ko(st.now)) : null),
      part("지금 느끼는 변화 (본인 기준)", ...(changes.length ? changes : [el("div", { class: "ac2-help" }, "특별한 변화가 없어요.")])),
      fert || ovDisplay ? part(fertNow ? "지금 가임기" : "다음 가임기", el("div", { class: "ac2-next-line" },
        fert ? el("span", {}, fertNow ? lastDay + "까지" : fert) : null, ovDisplay ? el("span", { class: "ac2-help" }, "배란 추정 " + ovDisplay) : null)) : null,
      part("무엇으로 계산했나요", el("div", { class: "ac2-next-src" }, el("span", {}, ref), sbtn("날짜 고치기", onFix))),
      ...sf.blocks.map((b) => part(b.rows.some(([k]) => k === "출산") ? "출산 기록" : "기록된 몸 상태", el("div", { class: "ac2-tags" }, ...b.tags.map(([t, tone]) => tag(t, tone))), ...b.rows.map(([k, v]) => line(k, v)))),
      otherRows.length ? part("몸 상태 상세", ...otherRows.map(([k, v]) => line(k, v))) : null,
      ...notes.map((n) => el("div", { class: "ac2-help" }, n)),
      el("details", { class: "ac2-ver" }, el("summary", {}, "몸 상태 영문 원문 보기"),
        el("div", { class: "ac2-help" }, "이 화면의 영문 요약이며, 실제 AI 전달은 몸 상태 예산과 턴 조건에 따라 달라질 수 있어요."),
        ...raw.map((l) => el("div", { class: "ac2-meta" }, l.replace(/^- body [^\[]+(?=\[)/, "")))));
  }
  // the person shown on each chat's body screen (chat -> who), kept across redraws
  const selectedBodyPerson = new Map();
  // a person's state in a few words for the picker, from Go's state only
  function bodyChipStatus(p) {
    const st = p.state || {};
    if (p.excluded) return ["제외됨", "mute"];
    const mode = pregnancyMode(st);
    if (mode === "postpartum") {
      const rp = st.recovery_progress || {}, d = rp.display_day ?? rp.day;
      return [d != null ? d + "일차 회복" : "회복 중", "ok"];
    }
    if (mode === "confirmed") return [Number.isFinite(st.gestational_week) ? st.gestational_week + "주 임신" : "임신 확인", "acc"];
    if (mode === "unaware") return ["임신 추정", "warn"];
    if (st.cycle_wheel && st.cycle_wheel.current_day != null) return [st.cycle_wheel.current_day + "일차", ""];
    return ["추적 중", ""];
  }
  function memoryBodyBox(chatId) {
    const box = el("div", { class: "ac2-field ac2-v3-bodyx", style: "gap:14px" });
    const note = msgBox();
    const list = el("div", { class: "ac2-field", style: "gap:14px" });
    const switches = el("section", { class: "ac2-box", "aria-label": "신체 추적 설정" });
    const tools = el("div", { class: "ac2-person-tools" });
    let reads = 0;
    // the open 인물 직접 추가 dialog: { update(v), close(back) }
    let adding = null;
    const openAdd = (first, opener) => {
      if (writing) { note.show(BUSY_TEXT, false); return; }
      if (adding) adding.close(false);
      let current = first;
      const search = el("input", { type: "search", placeholder: "인물 이름 검색", "aria-label": "추가할 인물 검색" });
      const rows = el("div", { class: "ac2-modal-list" });
      const say = msgBox();
      const close = (back) => {
        if (adding !== self) return;
        adding = null;
        bg.remove();
        if (back !== false && opener && opener.isConnected && opener.focus) opener.focus();
      };
      const add = async (c, button) => {
        if (writing) { say.show(BUSY_TEXT, false); return; }
        say.clear();
        button.disabled = true;
        const key = chatId + "|" + c.who + "|traits.tracking";
        let r;
        try {
          r = await oneWrite(async () => {
            const before = bodyDrafts.get(key);
            const res = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: c.who, spec: current.default_spec, traits: { tracking: "on" }, changed: ["tracking"] }) });
            // a tracking choice typed while this was sent stays as typed
            if (res.ok && bodyDrafts.get(key) === before) bodyDrafts.delete(key);
            return res;
          }, box, box);
        } catch (_) { r = { ok: false, kind: "failed" }; }
        if (!r || !r.ok) { button.disabled = false; say.show(errText(r || { ok: false, kind: "failed" }), false); return; }
        selectedBodyPerson.set(chatId, c.who); // the one added is shown next
        close(false);
        await refreshShown();
        note.show("추적에 추가했어요.", true);
      };
      const draw = () => {
        const q = search.value.trim().toLowerCase();
        const people = (current.available_people || []).filter((c) => !q || String(c.name || c.who).toLowerCase().includes(q));
        rows.replaceChildren(...(people.length ? people.map((c) => {
          const b = sbtn("추적에 추가", () => add(c, b), "ac2-primary");
          b.setAttribute("aria-label", (c.name || c.who) + " 추적에 추가");
          return el("div", { class: "ac2-modal-row" }, el("span", {}, c.name || c.who), b);
        }) : [el("div", { class: "ac2-help", style: "padding:12px" }, q ? "찾는 인물이 없어요." : "추가할 인물이 없어요.")]));
      };
      search.addEventListener("input", draw);
      const card = el("div", { class: "ac2-modal", role: "dialog", "aria-modal": "true", "aria-labelledby": "ac2-body-add-title" },
        el("div", { class: "ac2-dhead" }, el("h2", { class: "ac2-h2", id: "ac2-body-add-title" }, "인물 직접 추가"), sbtn("닫기", () => close())),
        el("div", { class: "ac2-help" }, "신체 일이 기록되지 않은 인물을 골라 추적에 넣어요. 넣은 인물은 카드 상단의 '추적에서 제외'로 뺄 수 있어요."),
        search, rows, say.node);
      const bg = el("div", { class: "ac2-modal-bg" }, card);
      bg.addEventListener("click", (e) => { if (e.target === bg) close(); });
      bg.addEventListener("keydown", (e) => {
        if (e.key === "Escape") { e.preventDefault(); close(); return; }
        // focus stays in the dialog
        if (e.key === "Tab" && card.querySelectorAll) {
          const f = [...card.querySelectorAll("button:not([disabled]),input")];
          if (!f.length) return;
          const at = f.indexOf(document.activeElement);
          if (e.shiftKey && at <= 0) { e.preventDefault(); f[f.length - 1].focus(); } else if (!e.shiftKey && at === f.length - 1) { e.preventDefault(); f[0].focus(); }
        }
      });
      const self = {
        update(v) {
          current = v;
          if (!(v.cycle_tracking_enabled || v.automatic_pregnancy_enabled) || !Array.isArray(v.available_people) || !v.available_people.length) return close(false);
          draw();
        },
        close,
      };
      adding = self;
      draw();
      box.append(bg);
      if (search.focus) search.focus();
    };
    // the drafts on their way in a save, as they were when it was sent: those
    // exact values are not asked about, any other is, the old value too
    let sending = new Map();
    // what Go sent for each draft key of a person: a draft that differs from it is unsaved
    const savedOf = (p) => {
      const spec = p.spec || {}, intensity = p.intensity || {}, traits = p.traits || {}, state = p.state || {};
      return [...BODY_SPEC.map(([k]) => [k, String(spec[k] ?? "")]), ["can_conceive", !!spec.can_conceive], ["cycle_enabled", !!spec.cycle_enabled],
        ...BODY_INTENSITY.map(([k]) => ["intensity." + k, String(p.intensity ? intensity[k] : 2)]), ["intensity.recovery_speed", String(intensity.recovery_speed || 2)],
        ...BODY_TRAITS.map(([k]) => ["traits." + k, traits[k] || ""]),
        ["record_kind", "period_start"], ["record_day", ""],
        ...(pregnancyMode(state) === "unaware" ? [["confirm_day", state.now || ""]] : [])]
        .map(([k, was]) => [chatId + "|" + p.who + "|" + k, was]);
    };
    // one check for the whole box: every person's settings, record and
    // confirmation drafts, whoever is shown. Leaving after the question
    // forgets all of this chat's drafts, as it says.
    const watchDrafts = (people) => {
      const saved = people.flatMap(savedOf);
      setDirtyCheck(box, () => saved.some(([k, was]) => bodyDrafts.has(k) && bodyDrafts.get(k) !== (sending.has(k) ? sending.get(k) : was)),
        () => { for (const k of [...bodyDrafts.keys()]) if (k.startsWith(chatId + "|")) bodyDrafts.delete(k); });
    };
    // keys: the draft keys this write sends or takes back
    const write = async (slot, run, done, keys) => {
      if (busyHere(slot)) return;
      note.clear();
      sending = new Map(keys.filter((k) => bodyDrafts.has(k)).map((k) => [k, bodyDrafts.get(k)]));
      let r;
      try { r = await oneWrite(run, box, box); } finally { sending = new Map(); }
      if (!r.ok) return note.show(errText(r), false);
      if (box.isConnected) clearLeave();
      await refreshShown(); // the screen shown now, also one drawn again meanwhile
      note.show(done, true);
    };
    const load = async () => {
      const mine = ++reads;
      const r = await bridge("/v2/body?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) return note.show(errText(r), false);
      const v = r.json;
      const save = (k) => async (on) => {
        // one write at a time, as every other setting
        if (writing) { note.show(BUSY_TEXT, false); return false; }
        const next = { cycle_tracking_enabled: v.cycle_tracking_enabled, automatic_pregnancy_enabled: v.automatic_pregnancy_enabled, wait_for_latest_reply: !!v.wait_for_latest_reply, [k]: on };
        const res = await oneWrite(() => bridge("/v2/body/settings", { method: "POST", body: JSON.stringify(next) }), box, box);
        if (!res.ok) { note.show(errText(res), false); return false; }
        v[k] = on;
        await refreshShown();
        note.show("저장했어요. 모든 채팅에 적용돼요.", true);
      };
      const ceilText = (n) => { const c = Number(n ?? 3000) || 0; return c > 0 ? c + "자" : "0자(꺼짐)"; };
      switches.replaceChildren(toggle("ac2-body-cycle", "주기 추적 사용", v.cycle_tracking_enabled, save("cycle_tracking_enabled")),
        toggle("ac2-body-preg", "자동 임신 사용", v.automatic_pregnancy_enabled, save("automatic_pregnancy_enabled")),
        toggle("ac2-body-wait", "직전 응답의 기억을 기다린 뒤 계산(응답이 늦어짐)", !!v.wait_for_latest_reply, save("wait_for_latest_reply")),
        el("div", { class: "ac2-help" }, "켜면 대화에 나온 월경/임신 같은 일을 기억과 함께 기록하고, 계산한 몸 상태를 기억 블록 끝에 따로 넣어요(몸 상태 예산 " + ceilText(v.budget) + ", 몸 변화 경향 몫 " + ceilText(v.tendency_budget) + ", 두 가지를 다 켜도 한 번). 계산 값은 인물들이 아는 사실로 쓰이지 않아요."));
      const tracking = !!(v.cycle_tracking_enabled || v.automatic_pregnancy_enabled);
      const offered = tracking && Array.isArray(v.available_people) && v.available_people.length > 0;
      // the toolbar under the settings: find people in the chat, or add one by hand
      tools.replaceChildren();
      if (chatId && tracking) {
        const scan = el("button", { type: "button", class: "ac2-btn ac2-btn-soft" }, iconSvg("spark"), "대화에서 여성 인물 자동 찾기");
        scan.addEventListener("click", async () => {
          if (writing) return;
          scan.disabled = true;
          const notice = "대화 내역에서 여성 인물을 찾고 있어요...";
          try {
            const res = await oneWrite(async () => {
              note.show(notice, true);
              showWrite(notice, true);
              try {
                const response = await bridge("/v2/body/scan", { method: "POST", body: JSON.stringify({ chat_id: chatId }), timeoutMs: 120000 });
                if (response.ok && (!response.json || response.json.status !== "ok" || !Array.isArray(response.json.added) || !Number.isInteger(response.json.scanned))) {
                  return { ...response, ok: false, code: response.code || (response.json && response.json.code) || "body_scan_failed" };
                }
                return response;
              } catch (error) {
                recordPluginError(error);
                return { ok: false, code: "body_scan_failed" };
              }
            }, box, note.node);
            if (!res.ok) return note.show(errText(res), false);
            await refreshShown();
            // the chat went on through every try: nothing was saved (2.1)
            if (res.json.stale === true) {
              const again = "대화가 방금 바뀌어 저장하지 않았어요. 다시 눌러 확인해 주세요.";
              if (note.node.isConnected) note.show(again, false);
              else if (!writing) showWrite(again, false);
              return;
            }
            const { added, scanned, remaining, events_saved: events, event_turns_remaining: turnsLeft, events_failed: eventsFailed } = res.json;
            let message = added.length
              ? "여성 인물 " + added.length + "명을 자동으로 추가했어요: " + added.join(", ")
              : scanned > 0
                ? "대화에서 새로 확인된 여성 인물이 없어요. 명시적 성별 표현이 없는 인물은 직접 추가해 주세요."
                : "새로 확인할 미등록 인물이 없어요.";
            if (remaining > 0) message += " (아직 확인하지 못한 인물 " + remaining + "명이 남아 있어요.)";
            // the body events of the past turns, read by the same scan (2.1)
            if (events > 0) message += " 지난 대화에 나온 신체 일 " + events + "건을 기록했어요.";
            if (eventsFailed) message += " 신체 일 확인은 중간에 실패했어요.";
            if (turnsLeft > 0) message += " (신체 일을 아직 확인하지 못한 턴 " + turnsLeft + "개가 남아 있어요. 다시 누르면 이어서 확인해요.)";
            if (note.node.isConnected) note.show(message, true);
            else if (!writing) showWrite(message, true);
          } finally {
            scan.disabled = false;
          }
        });
        tools.append(scan);
      }
      // a person of the chat Go lists as not tracked yet, added by tracking on
      // (1.9) from its own dialog with a search
      if (offered) {
        const addBtn = el("button", { type: "button", class: "ac2-btn ac2-primary", title: "추적하지 않는 인물 " + v.available_people.length + "명" }, iconSvg("plus"), "인물 직접 추가");
        addBtn.addEventListener("click", () => openAdd(v, addBtn));
        tools.append(addBtn, el("span", { class: "ac2-help" }, "신체 일이 기록되지 않은 인물 " + v.available_people.length + "명을 골라 추적에 넣을 수 있어요(카드 상단의 '추적에서 제외'로 뺄 수 있어요)."));
      }
      tools.hidden = !tools.children.length;
      if (adding) { if (offered) adding.update(v); else adding.close(false); }
      list.replaceChildren();
      // (a late answer drawn into a box already left keeps off the screen shown now)
      if (box.isConnected) watchDrafts(v.people);
      if (!v.people.length) {
        list.append(el("div", { class: "ac2-list" }, el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" },
          tracking ? "아직 신체 일이 기록된 인물이 없어요. 대화에 나오면 그 인물부터 추적해요." : "꺼져 있어요."))));
        return;
      }
      // one person at a time: the chosen one if still listed, else the first tracked
      const chosen = selectedBodyPerson.get(chatId);
      const active = v.people.find((p) => p.who === chosen) || v.people.find((p) => !p.excluded) || v.people[0];
      selectedBodyPerson.set(chatId, active.who);
      const personCard = (p) => {
        const slot = el("div");
        const facts = el("div", { class: "ac2-body-facts" }, ...p.facts.map((f) => {
          const row = el("div", { class: "ac2-top ac2-body-fact", style: "align-items:center" },
            el("div", { class: "ac2-main ac2-meta" }, [f.day || "날짜 모름", BODY_KIND[f.kind] || f.kind, BODY_OUTCOME[f.outcome], BODY_SCOPE[f.scope], f.user ? "직접 기록" : "", (f.partners || []).length ? "상대 " + f.partners.join(", ") : "",
              bodyResult(f.result), f.child ? "아이 " + f.child : "", (f.fathers || []).length ? (f.paternity === "confirmed" ? "아버지 " : "아버지 후보 ") + f.fathers.join(", ") : "",
              (f.unaware || []).length ? "비밀: " + f.unaware.join(", ") + " 모름" : ""].filter(Boolean).join(", ")));
          if (f.user) row.append(sbtn("지우기", () => askHere(slot, (f.day || "") + " " + (BODY_KIND[f.kind] || f.kind) + " 기록을 지울까요?", "지우기",
            async () => {
              const res = await bridge("/v2/body/record/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: f.id }) });
              if (res.ok) { await refreshShown(); note.show("기록을 지웠어요.", true); }
              return res;
            }), "ac2-danger"));
          return row;
        }));
        const draftKey = (k) => chatId + "|" + p.who + "|" + k;
        const inputs = BODY_SPEC.map(([k, label, step]) => {
          const input = el("input", { id: "ac2-body-" + p.who + "-" + k, type: "number", step, value: bodyDrafts.has(draftKey(k)) ? bodyDrafts.get(draftKey(k)) : p.spec[k], "aria-label": label });
          input.addEventListener("input", () => bodyDrafts.set(draftKey(k), input.value));
          return input;
        });
        const specCheck = (k, label) => {
          const input = el("input", { type: "checkbox", class: "ac2-check", "aria-label": label });
          const dk = draftKey(k);
          input.checked = bodyDrafts.has(dk) ? bodyDrafts.get(dk) : !!p.spec[k];
          input.addEventListener("change", () => bodyDrafts.set(dk, input.checked));
          return input;
        };
        const conceive = specCheck("can_conceive", "임신 가능");
        const cycleOn = specCheck("cycle_enabled", "주기 사용");
        const levels = BODY_INTENSITY.map(([k, label]) => {
          const sel = el("select", { "aria-label": label }, ...BODY_LEVEL.map((t, i) => el("option", { value: String(i) }, t)));
          const dk = draftKey("intensity." + k); // a choice not saved yet survives a redraw, as the numbers do
          sel.value = bodyDrafts.has(dk) ? bodyDrafts.get(dk) : String(p.intensity ? p.intensity[k] : 2);
          sel.addEventListener("change", () => bodyDrafts.set(dk, sel.value));
          return sel;
        });
        const speedKey = draftKey("intensity.recovery_speed");
        const speed = el("select", { "aria-label": "회복 속도" }, ...BODY_SPEED.map(([v, t]) => el("option", { value: v }, t)));
        speed.value = bodyDrafts.has(speedKey) ? bodyDrafts.get(speedKey) : String((p.intensity && p.intensity.recovery_speed) || 2);
        speed.addEventListener("change", () => bodyDrafts.set(speedKey, speed.value));
        const shown = p.traits || {}, src = p.sources || {};
        const traitSels = BODY_TRAITS.map(([k, label, opts]) => {
          const sel = el("select", { "aria-label": label }, ...opts.map(([v, t]) => el("option", { value: v }, t)));
          const dk = draftKey("traits." + k);
          sel.value = bodyDrafts.has(dk) ? bodyDrafts.get(dk) : shown[k] || "";
          sel.addEventListener("change", () => bodyDrafts.set(dk, sel.value));
          return sel;
        });
        // a field with where Go read it from, and a reset where it was set here (1.8 ⑫)
        const reset = (k) => {
          // a gestation reset also drops the custom-entry choice, so the default comes back on the slider
          const keys = [k, "intensity." + k, "traits." + k, ...(k === "gestation_days" ? ["gestation_custom"] : [])].map(draftKey);
          return write(slot, async () => {
            const before = keys.map((d) => bodyDrafts.get(d));
            const r = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, spec: p.spec, reset: [k] }) });
            // a value typed while the reset was sent stays as typed
            if (r.ok) keys.forEach((d, i) => { if (bodyDrafts.get(d) === before[i]) bodyDrafts.delete(d); });
            return r;
          }, "되돌렸어요.", keys);
        };
        let headerAction = null;
        if (!p.excluded) {
          const exclude = () => write(slot, async () => {
            const key = draftKey("traits.tracking"), before = bodyDrafts.get(key);
            const r = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, spec: p.spec, traits: { tracking: "off" }, changed: ["tracking"] }) });
            if (r.ok && bodyDrafts.get(key) === before) bodyDrafts.delete(key);
            return r;
          }, "추적에서 제외했어요.", [draftKey("traits.tracking")]);
          headerAction = sbtn("추적에서 제외", exclude);
        } else if (shown.tracking === "off") {
          headerAction = sbtn("자동 추적으로 되돌리기", () => reset("tracking"));
        }
        const resetBtn = (k, label) => src[k] === "manual" ? el("button", { type: "button", class: "ac2-sbtn", "aria-label": label + " 초기화", on: { click: () => reset(k) } }, "초기화") : null;
        const field = (k, label, control) => el("label", { class: "ac2-field" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), control, resetBtn(k, label));
        const saveSpec = () => {
          const spec = { can_conceive: conceive.checked, cycle_enabled: cycleOn.checked };
          const intensity = {}, traits = {};
          const chosen = levels.map((sel) => sel.value);
          BODY_INTENSITY.forEach(([k], i) => { intensity[k] = Number(chosen[i]); });
          const chosenSpeed = speed.value;
          intensity.recovery_speed = Number(chosenSpeed);
          const sent = BODY_SPEC.map((_, i) => inputs[i].value);
          // an emptied field would become 0 in Number(""); ask for it instead of sending it
          const missing = BODY_SPEC.findIndex((_, i) => String(sent[i]).trim() === "" || !Number.isFinite(Number(sent[i])));
          if (missing >= 0) { note.show(BODY_SPEC[missing][1] + " 값을 입력해 주세요.", false); return; }
          // the custom-entry choice is a draft too: once saved, the saved value decides the mode
          const customKey = draftKey("gestation_custom"), beforeCustom = bodyDrafts.get(customKey);
          BODY_SPEC.forEach(([k], i) => { spec[k] = Number(sent[i]); });
          const picked = traitSels.map((sel) => sel.value);
          BODY_TRAITS.forEach(([k], i) => { traits[k] = picked[i]; });
          // only the fields edited here are pinned in Go; the others stay as read
          // a child not tracked has no intensity: none is sent or invented (S6 #3)
          const was = { ...p.spec, ...p.intensity };
          if (!was.recovery_speed) was.recovery_speed = 2;
          const changed = [...Object.keys(spec), ...(p.intensity ? Object.keys(intensity) : [])].filter((k) => (k in spec ? spec[k] : intensity[k]) !== was[k])
            .concat(BODY_TRAITS.map(([k]) => k).filter((k) => traits[k] !== (shown[k] || "")));
          write(slot, async () => {
            const r = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, spec, ...(p.intensity ? { intensity } : {}), traits, changed }) });
            // a value typed after these were sent stays as typed
            if (r.ok) BODY_SPEC.forEach(([k], i) => { if (bodyDrafts.get(draftKey(k)) === sent[i]) bodyDrafts.delete(draftKey(k)); });
            if (r.ok) for (const k of ["can_conceive", "cycle_enabled"]) {
              if (bodyDrafts.get(draftKey(k)) === spec[k]) bodyDrafts.delete(draftKey(k));
            }
            if (r.ok) BODY_INTENSITY.forEach(([k], i) => { if (bodyDrafts.get(draftKey("intensity." + k)) === chosen[i]) bodyDrafts.delete(draftKey("intensity." + k)); });
            if (r.ok && bodyDrafts.get(speedKey) === chosenSpeed) bodyDrafts.delete(speedKey);
            if (r.ok && bodyDrafts.get(customKey) === beforeCustom) bodyDrafts.delete(customKey);
            if (r.ok) BODY_TRAITS.forEach(([k], i) => { if (bodyDrafts.get(draftKey("traits." + k)) === picked[i]) bodyDrafts.delete(draftKey("traits." + k)); });
            return r;
          }, "설정을 저장했어요.", [...BODY_SPEC.map(([k]) => k), "can_conceive", "cycle_enabled", "gestation_custom",
            ...BODY_INTENSITY.map(([k]) => "intensity." + k), "intensity.recovery_speed", ...BODY_TRAITS.map(([k]) => "traits." + k)].map(draftKey));
        };
        const kind = el("select", { "aria-label": "기록할 일" }, ...["period_start", "pregnancy_confirmed", "pregnancy_ended", "recovery_started", "recovery_ended", "emergency_contraception"].map((k) => el("option", { value: k }, BODY_KIND[k])));
        const day = el("input", { type: "text", placeholder: "2026/01/02 또는 Day 12", "aria-label": "작중 날" });
        const kindKey = draftKey("record_kind"), dayKey = draftKey("record_day");
        if (bodyDrafts.has(kindKey)) kind.value = bodyDrafts.get(kindKey);
        if (bodyDrafts.has(dayKey)) day.value = bodyDrafts.get(dayKey);
        kind.addEventListener("change", () => bodyDrafts.set(kindKey, kind.value));
        day.addEventListener("input", () => bodyDrafts.set(dayKey, day.value));
        const record = () => write(slot, async () => {
          const sentKind = kind.value, sentDay = day.value;
          const r = await bridge("/v2/body/record", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, kind: sentKind, day: sentDay.trim() }) });
          if (r.ok) {
            if (bodyDrafts.get(kindKey) === sentKind) bodyDrafts.delete(kindKey);
            if (bodyDrafts.get(dayKey) === sentDay) bodyDrafts.delete(dayKey);
          }
          return r;
        }, "기록했어요.", [kindKey, dayKey]);
        let emptyState = "계산할 수 있는 상태가 아직 없어요(작중 날짜를 모르거나 꺼져 있음).";
        if (!p.state.lines.length && p.excluded) {
          const hasFacts = Array.isArray(p.facts) && p.facts.length > 0;
          const exclusion = shown.tracking === "off" ? "추적에서 제외되어 있어요." : "자동 추적 제외 대상이에요.";
          emptyState = exclusion + (hasFacts ? " 주기/자동 임신 추적과 몸 변화 경향에서는 빠지며, 기록된 사실과 그 진행 정보는 프롬프트에 남을 수 있어요." : " 주기/자동 임신 추적과 프롬프트 주입에 들어가지 않아요.");
        }
        const visual = bodyVisual(chatId, p, (day, dk, draft) => write(slot, async () => {
          const r = await bridge("/v2/body/record", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, kind: "pregnancy_confirmed", day }) });
          if (r.ok && bodyDrafts.get(dk) === draft) bodyDrafts.delete(dk);
          return r;
        }, "임신 확인을 기록했어요. 이제 이야기 속 인물이 알게 된 사실로 다뤄요.", [dk]));
        // the wheel beside the pregnancy or recovery timeline, or beside the summary when there is none
        const toRecord = () => {
          kind.value = "period_start";
          kind.dispatchEvent(new Event("change"));
          try { recordCard.scrollIntoView({ block: "center" }); day.focus(); } catch (_) {}
        };
        let summary = visual && p.state.cycle_wheel && !pregnancyMode(p.state) ? bodyNextCard(p, toRecord) : bodySummaryCard(p, emptyState);
        if (visual && visual.children.length === 1) { visual.append(summary); summary = null; }
        // a level as a strip of pill buttons over the hidden select that keeps
        // the value: a pill sets the select, and any change of the select (a
        // pill, a redraw from a draft) marks the pill that matches
        const pills = (sel, opts, label) => {
          const btns = opts.map(([v, t]) => {
            const b = el("button", { type: "button", class: "ac2-lvl-btn", "aria-pressed": String(sel.value === v), title: label + ": " + t }, t);
            b.addEventListener("click", () => { sel.value = v; sel.dispatchEvent(new Event("change")); });
            return b;
          });
          sel.addEventListener("change", () => btns.forEach((b, i) => b.setAttribute("aria-pressed", String(opts[i][0] === sel.value))));
          sel.hidden = true;
          return el("div", { class: "ac2-lvl-group", role: "group" }, ...btns);
        };
        const lvlRow = (k, label, sel, opts) => el("div", { class: "ac2-lvl-row" },
          el("div", { class: "ac2-lvl-head" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), resetBtn(k, label)),
          pills(sel, opts, label), sel);
        const traitRow = (k, label, sel, opts) => el("div", { class: "ac2-trait-row" },
          el("div", { class: "ac2-lvl-head" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), resetBtn(k, label)),
          pills(sel, opts, label), sel);
        const specAt = (k) => BODY_SPEC.findIndex(([x]) => x === k);
        const core = ["cycle_days", "period_days"];
        // a number as a slider over the hidden number input that keeps the
        // value (and the draft): the slider writes the input, and any input
        // change (the slider, a coupled field) redraws the slider and readout.
        // A saved value outside the usual range widens the slider, never clamped.
        const rangeCtl = {};
        const sliderField = (k, label, input, cfg) => {
          const now = Number(input.value), known = input.value !== "" && Number.isFinite(now);
          const lo = cfg.strict || !known ? cfg.min : Math.min(cfg.min, now), hi = cfg.strict || !known ? cfg.max : Math.max(cfg.max, now);
          const range = el("input", { type: "range", min: String(lo), max: String(hi), step: String(cfg.step), "aria-label": label + " 슬라이더" });
          range.value = String(known ? Math.min(hi, Math.max(lo, now)) : cfg.fallback);
          const readout = el("span", { class: "ac2-range-val" });
          const ticks = el("div", { class: "ac2-range-ticks", "aria-hidden": "true" }, ...(cfg.ticks || [cfg.fmt(lo), cfg.fmt(hi)]).map((t) => el("span", {}, t)));
          const sync = () => {
            const v = Number(input.value), ok = input.value !== "" && Number.isFinite(v);
            readout.textContent = ok ? cfg.fmt(v) : "-";
            if (!ok) return;
            if (!cfg.strict) {
              const wasMin = range.min, wasMax = range.max;
              if (v < Number(range.min)) range.min = String(v);
              if (v > Number(range.max)) range.max = String(v);
              // the end labels follow a slider that widened
              if (!cfg.ticks && (range.min !== wasMin || range.max !== wasMax)) {
                ticks.children[0].replaceChildren(cfg.fmt(Number(range.min)));
                ticks.children[ticks.children.length - 1].replaceChildren(cfg.fmt(Number(range.max)));
              }
            }
            if (v >= Number(range.min) && v <= Number(range.max)) range.value = String(v);
          };
          range.addEventListener("input", () => { input.value = range.value; input.dispatchEvent(new Event("input")); });
          // an emptied field is not 0: it moves nothing coupled to it
          input.addEventListener("input", () => { sync(); if (cfg.onChange && input.value !== "" && Number.isFinite(Number(input.value))) cfg.onChange(Number(input.value)); });
          input.hidden = true;
          sync();
          rangeCtl[k] = { range, input, ticks };
          return el("div", { class: "ac2-range" },
            el("div", { class: "ac2-range-head" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), readout, resetBtn(k, label)),
            range, ticks, input, ...(cfg.extra || []));
        };
        const days = (v) => v + "일";
        const pct = (v) => Math.round(v * 100) + "% (" + v.toFixed(2) + ")";
        // luteal min and max stay min <= max: dragging one past the other moves the other
        const follow = (other, keep) => (v) => {
          const o = inputs[specAt(other)];
          if (o && Number.isFinite(v) && o.value !== "" && keep(v, Number(o.value))) { o.value = String(v); o.dispatchEvent(new Event("input")); }
        };
        const GEST_LO = 240, GEST_HI = 290, GEST_BASE = 266;
        const gestIn = inputs[specAt("gestation_days")];
        const gestOut = (v) => !(Number.isFinite(v) && v >= GEST_LO && v <= GEST_HI);
        const gestKey = draftKey("gestation_custom");
        const gestToggle = el("input", { type: "checkbox", class: "ac2-check", "aria-label": "직접 입력 (특수 종족)" });
        const gestHelp = el("div", { class: "ac2-help" }, "판타지/이종족 설정(예: 30일, 500일)에만 직접 입력하세요.");
        const gestMode = () => {
          const custom = gestToggle.checked, ctl = rangeCtl.gestation_days;
          if (!ctl) return;
          ctl.range.hidden = custom; ctl.range.disabled = custom; ctl.ticks.hidden = custom;
          gestIn.hidden = !custom; gestHelp.hidden = !custom;
        };
        gestToggle.addEventListener("change", () => {
          bodyDrafts.set(gestKey, gestToggle.checked);
          if (!gestToggle.checked) {
            const v = Number(gestIn.value);
            const back = gestIn.value === "" || !Number.isFinite(v) ? GEST_BASE : Math.round(Math.min(GEST_HI, Math.max(GEST_LO, v)));
            if (String(back) !== gestIn.value) { gestIn.value = String(back); gestIn.dispatchEvent(new Event("input")); }
          }
          gestMode();
        });
        const SLIDERS = {
          variation_days: { min: 0, max: 10, step: 1, fallback: 0, fmt: (v) => "±" + v + "일" },
          luteal_min_days: { min: 5, max: 20, step: 1, fallback: 10, fmt: days, onChange: follow("luteal_max_days", (v, o) => v > o) },
          luteal_max_days: { min: 5, max: 24, step: 1, fallback: 16, fmt: days, onChange: follow("luteal_min_days", (v, o) => v < o) },
          viability: { min: 0, max: 1, step: 0.05, fallback: 0, fmt: pct },
          peak: { min: 0, max: 1, step: 0.05, fallback: 0, fmt: pct },
          gestation_days: { min: GEST_LO, max: GEST_HI, step: 1, fallback: GEST_BASE, strict: true, ticks: [GEST_LO + "일", "기본 " + GEST_BASE + "일", GEST_HI + "일"],
            fmt: (v) => v + "일 (약 " + (v / 7).toFixed(1).replace(/\.0$/, "") + "주)",
            extra: [el("label", { class: "ac2-range-custom" }, gestToggle, "직접 입력 (특수 종족)"), gestHelp] },
        };
        if (gestIn) {
          gestIn.setAttribute("min", "1");
          gestIn.setAttribute("step", "1");
          gestToggle.checked = gestOut(Number(gestIn.value)) || bodyDrafts.get(gestKey) === true;
        }
        const trackAt = BODY_TRAITS.findIndex(([x]) => x === "tracking");
        const levelOpts = BODY_LEVEL.map((t, i) => [String(i), t]);
        const speedOpts = BODY_SPEED.slice().reverse(); // slow to fast, as read left to right
        const detailFields = BODY_SPEC.map(([k, label], i) => core.includes(k) ? null : SLIDERS[k] ? sliderField(k, label, inputs[i], SLIDERS[k]) : field(k, label, inputs[i]));
        gestMode();
        const settingsCard = el("section", { class: "ac2-box" },
          el("div", { class: "ac2-label" }, p.name + " 주기 설정 및 증상 강도"),
          el("div", { class: "ac2-body-core" }, ...core.map((k) => { const i = specAt(k); return field(k, BODY_SPEC[i][1], inputs[i]); }),
            trackAt >= 0 ? field("tracking", BODY_TRAITS[trackAt][1], traitSels[trackAt]) : null,
            el("div", { class: "ac2-field" }, el("span", { class: "ac2-help" }, "임신과 주기"),
              el("div", { class: "ac2-acts" }, el("label", {}, conceive, " 임신 가능"), resetBtn("can_conceive", "임신 가능"), el("label", {}, cycleOn, " 주기 사용"), resetBtn("cycle_enabled", "주기 사용")))),
          p.intensity ? el("div", { class: "ac2-body-divider ac2-lvl-list" },
            el("div", { class: "ac2-help" }, "몸 변화의 세기 (처음에 무작위로 정해지고, 이야기에 나오면 그 값을 따라요)"),
            ...BODY_INTENSITY.map(([k, label], i) => lvlRow(k, label, levels[i], levelOpts)),
            lvlRow("recovery_speed", "회복 속도(임신이 끝난 뒤)", speed, speedOpts))
            : el("div", { class: "ac2-help" }, "추적을 켜면 몸 변화 세기가 정해져요."),
          el("details", { class: "ac2-ver" }, el("summary", {}, "세부 설정 (황체기, 확률, 체질 등)"),
            el("div", { class: "ac2-body-sliders" }, ...detailFields),
            el("div", { class: "ac2-help" }, "체질(기본이면 이야기에 나온 값이나 보통 값을 따라요)"),
            el("div", { class: "ac2-body-traits" }, ...BODY_TRAITS.map(([k, label, opts], i) => k === "tracking" ? null : traitRow(k, label, traitSels[i], opts)))),
          el("div", { class: "ac2-acts", style: "justify-content:flex-end" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: saveSpec } }, "설정 저장")));
        const recordCard = el("section", { class: "ac2-box" },
          el("div", { class: "ac2-label" }, p.name + " 신체 사건 직접 기록"),
          el("div", { class: "ac2-body-rec" },
            el("label", { class: "ac2-field" }, el("span", { class: "ac2-help" }, "사건 유형"), kind),
            el("label", { class: "ac2-field" }, el("span", { class: "ac2-help" }, "작중 날짜"), day),
            el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: record } }, "기록"))),
          el("div", { class: "ac2-body-divider" },
            el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, "최근 기록"), el("span", { class: "ac2-help" }, p.facts.length + "건")),
            p.facts.length ? facts : el("div", { class: "ac2-help" }, "아직 기록된 신체 사건이 없어요.")));
        return el("div", { class: "ac2-item" },
          el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-title2" }, p.name), headerAction),
          p.also && p.also.length ? el("div", { class: "ac2-help" }, "같은 사람으로 읽은 이름: " + p.also.join(", ")) : null,
          visual, summary,
          el("div", { class: "ac2-body-cols" }, settingsCard, recordCard),
          slot);
      };
      // the picker: every tracked person as a chip; choosing one draws only
      // that person below (no new read, drafts kept by bodyDrafts)
      const detail = el("div", { class: "ac2-list" });
      const chips = el("div", { class: "ac2-person-chips", role: "group", "aria-label": "볼 인물" });
      const show = (p) => {
        selectedBodyPerson.set(chatId, p.who);
        for (const c of chips.children) c.setAttribute("aria-pressed", String(c.bodyWho === p.who));
        detail.replaceChildren(personCard(p));
      };
      chips.append(...v.people.map((p) => {
        const [status, tone] = bodyChipStatus(p);
        const c = el("button", { type: "button", class: "ac2-person-chip", "aria-pressed": String(p.who === active.who), "aria-label": p.name + ", " + status },
          el("span", {}, p.name), el("small", tone ? { "data-tone": tone } : {}, status));
        c.bodyWho = p.who;
        c.addEventListener("click", () => show(p));
        return c;
      }));
      list.append(el("section", { class: "ac2-box ac2-person-bar" },
        el("div", { class: "ac2-top", style: "align-items:center" }, el("h2", { class: "ac2-h2 ac2-main" }, "추적 인물 " + v.people.length + "명"),
          v.people.length > 1 ? el("span", { class: "ac2-help" }, "인물을 누르면 그 인물만 아래에 보여 줘요.") : null),
        chips), detail);
      detail.append(personCard(active));
    };
    box.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "몸 상태"),
      el("span", { class: "ac2-help" }, "주기/임신 추적. 계산 값은 작중 모형이고, 인물이 아는 사실이 아니에요.")), sbtn("새로고침", load)), switches, tools, note.node, list);
    load();
    liveView(box, load);
    return box;
  }

  // The merge preview as lines: counts Go read (a "?" where a read failed) and its warnings.
  const MERGE_WARN = { same_name_other_targets: "같은 이름을 쓰는 다른 대상이 있어요. 정말 같은 것인지 확인해 주세요.", same_name_distinct_ids: "같은 이름이 서로 다른 기록으로 저장돼 있어요.",
    different_types: "두 이름의 종류가 달라요(예: 인물과 물건).", protected_name_change: "비밀 표시(숨김/모름)에 쓰인 이름이 바뀌어요.",
    explicit_relation_conflict: "이미 별명/변장 관계가 기록된 항목이라 자동 일괄 합치기에서 제외했어요.",
    protection_check_unavailable: "비밀 보호 여부를 확인하지 못해 자동 일괄 합치기에서 제외했어요." };
  function mergePreviewLines(v) {
    const c = v.counts || {}, n = (k) => c[k] ? (c[k].status === "available" && c[k].count != null ? c[k].count : "?") : 0;
    const out = [el("div", {}, "합치면 바뀌는 기억 " + n("memories") + "개(사건 " + n("memories_event") + ", 사실 " + n("memories_fact") + ", 주관 " + n("memories_view") + "), 바뀐 값 " + n("effects") + ", 연결 " + n("links") + ", 누가 아는가 " + n("awareness") + ", 다른 이름 " + n("user_aliases") + "개")];
    if (n("other_sessions")) out.push(el("div", {}, "이 이름을 물려받은 다른 채팅 " + n("other_sessions") + "개의 기억도 함께 바뀌어요."));
    out.push(el("div", {}, "다시 만들 임베딩 문서 " + n("flat_documents") + "개, 문맥 문서 " + n("contextual_documents") + "개"));
    for (const w of v.warnings || []) out.push(el("div", { class: "ac2-warn" }, MERGE_WARN[w] || w));
    if (Object.values(c).some((x) => x && x.status !== "available")) out.push(el("div", {}, "일부 수는 읽지 못해 ?로 보여요."));
    return out;
  }
  // Names: renamed, or merged into another (the merged one stays an alias).
  const NAME_TYPE = { person: "인물", place: "장소", thing: "물건", group: "무리" };
  function memoryNamesBox(chatId) {
    const box = el("div", { class: "ac2-field ac2-v3-names", style: "gap:14px" });
    const list = el("div", { class: "ac2-list" });
    const note = msgBox();
    const dedupSlot = el("div");
    // told above the list while Go's plan holds names that read the same
    const dupBanner = el("div", { class: "ac2-v3-alert", "data-tone": "acc", role: "status" });
    dupBanner.hidden = true;
    const caseSlot = el("div", { class: "ac2-box" });
    caseSlot.hidden = true;
    const bulkLabel = "같은 이름/종류 한꺼번에 합치기";
    let reads = 0, bgPreviewReads = 0, clickPreviewReads = 0;
    let label = Object.create(null);
    const typeLabel = (type) => NAME_TYPE[String(type || "").trim().toLowerCase()] || type || "이름";
    const previewPair = (keep, merge) => bridge("/v2/names/merge/preview", { method: "POST", body: JSON.stringify({ chat_id: chatId, keep, merge }) });
    const mergePair = async (keep, merge) => {
      const res = await bridge("/v2/names/merge", { method: "POST", body: JSON.stringify({ chat_id: chatId, keep, merge }), timeoutMs: 0 });
      if (res.ok) await refreshShown();
      return res;
    };
    const showCaseCandidates = (groups) => {
      caseSlot.hidden = !groups.length;
      caseSlot.replaceChildren();
      if (!groups.length) return;
      caseSlot.append(el("div", { class: "ac2-label" }, "대소문자만 다른 이름 후보"),
        el("div", { class: "ac2-help" }, "대소문자만 다른 이름이에요. 자동으로 합치지 않으니 같은 대상일 때만 미리보고 합쳐 주세요."));
      for (const { type, items: [keep, ...variants] } of groups) {
        const slot = el("div");
        let asked = 0;
        const preview = async (other) => {
          if (busyHere(slot)) return;
          const mine = ++asked;
          slot.replaceChildren(el("div", { class: "ac2-help" }, "합치면 무엇이 바뀌는지 확인하는 중…"));
          const p = await previewPair(keep.id, other.id);
          if (mine !== asked || !slot.isConnected) return;
          if (!p.ok) {
            slot.replaceChildren(el("div", { class: "ac2-err" }, "바뀔 내용을 미리 읽지 못했어요. " + errText(p)));
            return;
          }
          if (askHere(slot, other.name + " → " + keep.name + "으로 합쳐요.", "합치기", () => mergePair(keep.id, other.id))) {
            slot.querySelector(".ac2-say").append(...mergePreviewLines(p.json));
          }
        };
        caseSlot.append(el("div", { class: "ac2-field" },
          el("div", {}, tag(typeLabel(type)), " " + keep.name + " (기억 " + keep.memories + "개)"),
          ...variants.filter((other) => other.name.trim() !== keep.name.trim()).map((other) => el("div", { class: "ac2-acts" }, other.name + " (기억 " + other.memories + "개)",
            sbtn("미리보고 합치기", () => preview(other)))), slot));
      }
    };
    const readDedup = async (includeCounts) => {
      const mine = includeCounts ? ++clickPreviewReads : ++bgPreviewReads;
      const p = await bridge("/v2/names/dedup/preview", { method: "POST", body: JSON.stringify({ chat_id: chatId, include_counts: includeCounts }) });
      if (mine !== (includeCounts ? clickPreviewReads : bgPreviewReads)) return;
      if (!p.ok) {
        if (includeCounts) note.show(p.status === 404 ? "현재 백엔드에서는 일괄 합치기 미리보기를 지원하지 않아요." : "일괄 합치기를 미리 읽지 못했어요. " + errText(p), false);
        return;
      }
      const plan = p.json, s = plan.summary;
      const groups = plan.exact_groups || [];
      if (!includeCounts) {
        bulk.replaceChildren(bulkLabel + (groups.length ? " (" + s.merge_count + "개)" : ""));
        dupBanner.hidden = !groups.length;
        dupBanner.replaceChildren(...(groups.length ? [el("div", { class: "ac2-main" }, "이름과 종류가 같은 중복이 " + s.merge_count + "개 있어요.",
          el("small", {}, "무엇이 바뀌는지 먼저 보여 준 뒤에 합쳐요.")), sbtn("미리 보고 합치기", askBulk)] : []));
        showCaseCandidates(plan.case_candidates || []);
        return;
      }
      const nameOf = (n) => (n.name || label[n.id] || n.id) + " (" + typeLabel(n.type) + ")";
      const skipped = (plan.skipped_groups || []).map((g) =>
        el("div", { class: "ac2-warn" }, nameOf(g.keep) + ", " + (MERGE_WARN[g.skip_reason] || g.skip_reason)));
      if (skipped.length) skipped.unshift(el("div", { class: "ac2-label" }, "일괄 합치기에서 제외된 묶음"));
      if (!groups.length) {
        dedupSlot.replaceChildren(el("div", { class: "ac2-help" }, "이름과 종류가 완전히 같은 중복 항목이 없어요."), ...skipped);
        return;
      }
      const count = (k) => s[k]?.status === "available" ? s[k].count : "?";
      const others = count("other_sessions");
      if (askHere(dedupSlot, s.group_count + "개 묶음에서 중복 " + s.merge_count + "개를 한꺼번에 합쳐요(기억이 가장 많은 항목을 남겨요).", "한꺼번에 합치기", async () => {
        const res = await bridge("/v2/names/dedup", { method: "POST", body: JSON.stringify({ chat_id: chatId, plan_token: plan.plan_token }), timeoutMs: 0 });
        if (res.ok) {
          dedupSlot.replaceChildren();
          await refreshShown();
          note.show("중복 이름 " + res.json.merged_count + "개(" + res.json.merged_groups + "개 묶음)를 합쳤어요. 합친 이름은 아래에서 개별 되돌리기할 수 있어요.", true);
        } else if (res.code === "dedup_plan_changed") {
          await load();
          note.show(ERR_TEXT.dedup_plan_changed, false);
        }
        return res;
      })) {
        dedupSlot.querySelector(".ac2-say").append(
          el("div", {}, "바뀌는 기억 " + count("memories") + "개" + (others ? ", 다른 채팅 " + others + "개" : "")),
          el("div", {}, "다시 만들 임베딩 문서 " + count("flat_documents") + "개, 문맥 문서 " + count("contextual_documents") + "개"),
          ...groups.map((g) => el("div", {}, nameOf(g.keep) + ": 남길 항목 기억 " + g.keep.memories + "개 ← 합칠 항목 " +
            g.merges.length + "개 (기억 " + g.merges.map((n) => n.memories + "개").join(", ") + ")")),
          ...skipped);
      }
    };
    const askBulk = () => {
      if (busyHere(dedupSlot)) return undefined;
      note.clear();
      dedupSlot.replaceChildren();
      return readDedup(true);
    };
    const bulk = sbtn(bulkLabel, askBulk);
    // the cards of the kinds not ticked are only hidden, so what is typed in one stays
    const cards = []; // [name, card]
    const kindNote = el("div", { class: "ac2-help", role: "status" });
    kindNote.hidden = true;
    const drawKinds = () => {
      for (const [n, card] of cards) card.hidden = !kinds.shows(n);
      const shown = cards.filter(([n]) => kinds.shows(n)).length;
      kinds.node.hidden = !cards.length;
      list.hidden = cards.length > 0 && !shown;
      kindNote.hidden = shown === cards.length;
      kindNote.textContent = kindNote.hidden ? "" : kinds.none() ? NO_KIND_TEXT : shown ? "이름 " + cards.length + "개 가운데 " + shown + "개를 보여 줘요." : "고른 종류의 이름이 없어요.";
    };
    const kinds = nameKindBar(drawKinds);
    const load = async () => {
      const mine = ++reads;
      note.clear();
      dedupSlot.replaceChildren();
      bulk.replaceChildren(bulkLabel);
      dupBanner.hidden = true;
      showCaseCandidates([]);
      const pending = bridge("/v2/names?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      readDedup(false).catch(recordPluginError);
      const r = await pending;
      if (mine !== reads) return;
      if (!r.ok) return note.show(r.code === "store_failed" ? "이름 목록을 읽지 못했어요. 새로고침해 주세요." : errText(r), false);
      list.replaceChildren();
      cards.length = 0;
      const names = r.json.names;
      for (const n of names) {
        const slot = el("div");
        const rename = () => {
          const name = el("input", { value: n.name, "aria-label": n.name + " 새 이름" });
          if (!askHere(slot, "", "이름 저장", async () => {
            const res = await bridge("/v2/names/edit", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: n.id, name: name.value }) });
            if (res.ok) await refreshShown();
            return res;
          }, true)) return;
          slot.querySelector(".ac2-say").replaceChildren(name);
        };
        const merge = () => {
          const target = el("select", { "aria-label": n.name + "을 합칠 이름" }, el("option", { value: "" }, "남길 이름 고르기"));
          for (const other of names) if (other.id !== n.id && !other.inherited) target.append(el("option", { value: other.id }, other.name));
          // what the merge would change, read from Go before it is confirmed (C17)
          const preview = el("div", { class: "ac2-help" });
          let asked = 0;
          target.addEventListener("change", async () => {
            const mine = ++asked;
            preview.replaceChildren();
            if (!target.value) return;
            preview.textContent = "합치면 무엇이 바뀌는지 확인하는 중…";
            const p = await previewPair(target.value, n.id);
            if (mine !== asked) return;
            preview.textContent = p.ok ? "" : "바뀔 내용을 미리 읽지 못했어요. 합치기는 그대로 할 수 있어요.";
            if (p.ok) preview.append(...mergePreviewLines(p.json));
          });
          if (!askHere(slot, "", "합치기", async () => {
            if (!target.value) return { ok: false, code: "pick_name" };
            return mergePair(target.value, n.id);
          })) return;
          slot.querySelector(".ac2-say").replaceChildren(el("span", {}, n.name + "을(를) 같은 인물/물건으로 합쳐요. 참조는 남길 이름으로 옮기고, 이 이름은 다른 이름(별명)으로 남아요. "), target, preview);
        };
        const card = el("div", { class: "ac2-item" },
          el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, n.name),
            el("div", { class: "ac2-meta" }, "기억 " + n.memories + "개, 다른 이름 " + (n.aliases.join(", ") || "없음") + (n.inherited ? ", 부모 채팅에서 읽음" : ""))),
            el("div", { class: "ac2-tags" }, tag(typeLabel(n.type)))),
          n.inherited ? null : el("div", { class: "ac2-acts" }, sbtn("이름 고치기", rename), sbtn("같은 것과 합치기", merge)), slot);
        cards.push([n, card]);
        list.append(card);
      }
      kinds.count(names);
      drawKinds();
      if (!names.length) list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, "저장된 이름이 없어요.")));
      // merges that kept a record can be undone (C17); older ones cannot
      label = Object.create(null);
      for (const n of names) { label[n.id] = n.name; (n.alias_ids || []).forEach((id, i) => { label[id] = (n.aliases || [])[i] || id; }); }
      merged.replaceChildren(...(r.json.merges || []).map((g) => {
        const slot = el("div");
        const undo = () => askHere(slot, (label[g.merge] || g.merge) + "을(를) " + (label[g.keep] || g.keep) + "에서 다시 떼어 낼까요? 합칠 때 옮긴 참조를 원래대로 돌리고, 다음 기억 찾기부터 따로 쓰여요.", "되돌리기", async () => {
          const res = await bridge("/v2/names/unmerge", { method: "POST", body: JSON.stringify({ chat_id: chatId, merge_id: g.merge_id }), timeoutMs: 0 });
          if (res.ok) { row.remove(); await refreshShown(); }
          return res.code === "no_record" ? { ok: false, code: "unmerge_no_record" } : res;
        });
        const row = el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main" }, (label[g.merge] || g.merge) + " → " + (label[g.keep] || g.keep) + " 합침"), sbtn("되돌리기", undo)), slot);
        return row;
      }));
      mergedHead.hidden = !(r.json.merges || []).length;
    };
    const merged = el("div", { class: "ac2-list" });
    const mergedHead = el("div", { class: "ac2-label" }, "합친 이름");
    box.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "이름 정리"),
      el("span", { class: "ac2-help" }, "인물/장소/물건의 이름이에요. 고친 이름과 합친 별명은 다음 기억 찾기부터 쓰여요.")), sbtn("새로고침", load)),
      dupBanner, el("div", { class: "ac2-v3-namebar" }, kinds.node, el("div", { class: "ac2-acts" }, bulk)), note.node, dedupSlot, caseSlot, kindNote, list, mergedHead, merged);
    load();
    liveView(box, load);
    return box;
  }

  // Worldline: the backend's map of a chat's turns, growing from turn 1 at
  // the bottom; the backend folds what it does not show, so a long chat
  // stays a short map. Drag to move, wheel or two fingers to zoom, a node to
  // see its turn.
  const WL_ROW = 64;
  const VERSION_TEXT = { reroll: "리롤", edit: "수정" };
  function svgEl(tag, attrs, ...kids) {
    const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === "on") for (const [ev, fn] of Object.entries(v)) e.addEventListener(ev, fn);
      else e.setAttribute(k, v);
    }
    for (const k of kids) if (k !== null && k !== undefined) e.append(k);
    return e;
  }
  function clip(s, n) {
    s = String(s || "");
    return s.length > n ? s.slice(0, n) + "…" : s;
  }
  // 타임라인 (UI v3): the backend's map of a chat's turns as one rail from left
  // to right (the backend folds what it does not show, so a long chat stays a
  // short map), and under it the same turns as a list. A turn pressed on
  // either opens in place: what was said, the answer, and the memories made
  // from it. The order of the list and the map's zoom are kept while the
  // settings stay loaded.
  let wlSortV3 = "desc", wlZoomV3 = 1;
  const PROP_STATUS = Object.freeze({ available: "원문 일치", revised: "원문 수정됨", rerolled: "리롤됨", deleted: "삭제됨", out_of_scope: "범위 밖", unverified: "확인 불가" });
  const propStatus = (status) => Object.hasOwn(PROP_STATUS, status) ? PROP_STATUS[status] : PROP_STATUS.unverified;

  function propArchive(chatId, current) {
    const base = "?chat_id=" + encodeURIComponent(chatId);
    const list = el("div", { class: "ac2-list" }), work = el("div", { class: "ac2-field" });
    const note = msgBox();
    const read = (path, extra = "") => bridge(path + base + extra + "&include_secret=" + includeStorySecrets(), { method: "GET" });
    const post = (path, data) => bridge(path, { method: "POST", body: JSON.stringify({ chat_id: chatId, ...data }) });
    const veil = sbtn("", () => {
      graphMask = !graphMask;
      return load();
    });
    const box = sb1("극중 소품 원문함", "타임라인에서 턴을 열고 ‘소품 등록’을 눌러 주세요.",
      el("div", { class: "ac2-acts" }, veil, sbtn("소품 목록 새로고침", () => load())), note.node, work, list);
    let listRead = 0, actionRead = 0;
    const startAction = (...children) => { work.replaceChildren(...nodes(...children)); return ++actionRead; };
    const live = () => current() && box.isConnected;
    const active = (readID, include) => live() && readID === actionRead && include === includeStorySecrets();
    const open = async (id) => {
      const mine = startAction(setHelp("원문 읽는 중…")), include = includeStorySecrets();
      const r = await read("/v2/props/open", "&id=" + encodeURIComponent(id));
      if (!active(mine, include)) return;
      if (!r.ok) { work.replaceChildren(setHelp(errText(r))); return; }
      const { prop, status, text } = r.json;
      work.replaceChildren(el("div", { class: "ac2-item" }, el("b", {}, prop?.title || "소품 원문"),
        tag(propStatus(status), status === "available" ? "ok" : "warn"),
        status === "available" && typeof text === "string" ? el("div", { class: "ac2-pre" }, text) : null));
    };
    const remove = (p) => {
      const slot = el("div");
      startAction(slot);
      return askHere(slot, "‘" + p.title + "’ 소품을 원문함에서 지울까요?", "소품 지우기", async () => {
        const r = await post("/v2/props/delete", { id: p.id });
        if (r.ok && live()) await load();
        return r;
      });
    };
    const load = async () => {
      const mine = ++listRead;
      startAction();
      note.clear();
      veil.textContent = graphMask ? "비밀 보이기" : "비밀 가리기";
      list.replaceChildren(setHelp("소품 읽는 중…"));
      const r = await read("/v2/props");
      if (mine !== listRead || !live()) return;
      if (!r.ok) { list.replaceChildren(); return note.show(errText(r), false); }
      if (r.json.enabled === false) { box.remove(); return; }
      const props = r.json.props || [];
      list.replaceChildren(...(props.length ? props.map((p) => el("div", { class: "ac2-item" },
        el("div", { class: "ac2-top" }, el("b", { class: "ac2-main" }, p.title), tag(p.kind || "기타"),
          p.locator?.turn > 0 ? tag(p.locator.turn + "턴") : null, tag(propStatus(p.status), p.status === "available" ? "ok" : "warn")),
        el("div", { class: "ac2-acts" }, sbtn("원문 열기", () => open(p.id)), sbtn("소품 정보 고치기", () => edit(p)), sbtn("소품 삭제", () => remove(p)))))
        : [setHelp("등록한 소품이 없어요.")]));
    };
    const edit = (p, source) => {
      const title = el("input", { id: "ac2-prop-title", value: p?.title || "" });
      const kind = el("input", { id: "ac2-prop-kind", value: p?.kind || "" });
      const secret = el("input", { type: "checkbox", class: "ac2-check" });
      secret.checked = p?.secret === true;
      const message = msgBox();
      const mine = actionRead + 1;
      const save = sbtn(p ? "소품 정보 저장" : "원문함에 등록", async () => {
        if (writing) return message.show(BUSY_TEXT, false);
        const metadata = { title: title.value.trim(), kind: kind.value.trim(), secret: secret.checked };
        if (!metadata.title) return message.show("소품 제목을 넣어 주세요.", false);
        const locator = source?.locator();
        if (!p && !locator) return message.show("원문 행에서 시작과 끝 범위를 골라 주세요.", false);
        message.clear();
        save.disabled = true;
        const r = await oneWrite(() => p ? post("/v2/props/update", { id: p.id, ...metadata }) : post("/v2/props", { ...metadata, locator }), null, message.node);
        save.disabled = false;
        if (mine !== actionRead || !live()) return;
        if (!r.ok) return message.show(r.json?.status ? propStatus(r.json.status) : errText(r), false);
        return load();
      }, "ac2-primary");
      startAction(source?.node || null, setField("ac2-prop-title", "제목", title), setField("ac2-prop-kind", "종류", kind),
        el("label", { class: "ac2-row" }, secret, "비밀 소품"), el("div", { class: "ac2-acts" }, save, sbtn("취소", () => startAction())), message.node);
    };
    const register = async (turnID) => {
      if (!live()) return;
      const mine = startAction(setHelp("턴의 원문 행을 읽는 중…")), include = includeStorySecrets();
      try { box.scrollIntoView({ block: "nearest" }); } catch (_) { /* the pane may not support scrolling */ }
      const r = await read("/v2/props/turn-rows", "&turn_id=" + encodeURIComponent(turnID));
      if (!active(mine, include)) return;
      if (!r.ok) { work.replaceChildren(setHelp(errText(r))); return; }
      const rows = r.json.rows || [];
      if (!rows.length) { work.replaceChildren(setHelp("이 턴에 고를 수 있는 원문 행이 없어요.")); return; }
      const rowPicker = el("select", { id: "ac2-prop-row" }, ...rows.map((row, i) => el("option", { value: i },
        (row.row_role === "user" ? "입력" : row.row_role === "assistant" ? "응답" : row.row_role) + " " + (i + 1))));
      const source = el("textarea", { class: "ac2-area ac2-wide", rows: "5", readonly: "readonly", "aria-label": "소품 원문 범위 선택" });
      const bound = (id) => el("input", { id: "ac2-prop-" + id, type: "number", min: "0", step: "1" });
      const start = bound("start"), end = bound("end");
      const row = () => rows[Number(rowPicker.value)];
      const showRow = () => { source.value = row().text; start.value = end.value = ""; };
      rowPicker.addEventListener("change", showRow);
      showRow();
      // A textarea normalizes CRLF. Convert its selection offsets back to the live row's UTF-16 offsets.
      const takeSelection = () => {
        if (!(source.selectionEnd > source.selectionStart)) return;
        const units = row().text.match(/\r\n|[\s\S]/g);
        start.value = units.slice(0, source.selectionStart).join("").length;
        end.value = units.slice(0, source.selectionEnd).join("").length;
      };
      source.addEventListener("select", takeSelection);
      const locator = () => {
        const { text, ...coordinates } = row();
        const a = Number(start.value), b = Number(end.value);
        if (!start.value || !end.value || !Number.isSafeInteger(a) || !Number.isSafeInteger(b) || a < 0 || a >= b || b > text.length) return null;
        return { ...coordinates, span_unit: "utf16", start: a, end: b };
      };
      edit(null, { locator, node: el("div", { class: "ac2-field" }, setField("ac2-prop-row", "원문 행", rowPicker), source,
        setHelp("원문을 드래그하거나 UTF-16 위치를 직접 입력하세요. 시작은 포함하고 끝은 제외해요."),
        setField("ac2-prop-start", "시작 위치", start), setField("ac2-prop-end", "끝 위치", end)) });
    };
    return { box, load, register };
  }

  async function worldlineTab(body, chatId, readStory) {
    const msg = msgBox();
    const openChat = (await chatInView()).open;
    chatId = chatId || (await chatInView()).id;
    if (!chatId) { body.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
    const enc = encodeURIComponent(chatId);
    const elsewhere = chatId !== openChat;
    let opened = ""; // the one fold opened on this map (opening another folds it again)
    let shown = null; // the worldline last read
    let past = null; // the chats attached before this one (read once, with the first map)
    let selected = 0, selectionRead = 0;
    const nodeOf = new Map(), rowOf = new Map(); // turn -> its mark on the map, its row in the list
    let xOf = new Map(); // turn -> where it sits along the rail
    const other = (chat) => async () => { body.replaceChildren(); await worldlineTab(body, chat, readStory); };
    const story = readStory?.();
    let archive = null;
    const count = el("small", {});
    const where = el("div", { class: "ac2-v3-sub" });
    const svg = svgEl("svg", { class: "ac2-v3-lsvg", role: "group", "aria-label": "이야기 지도" });
    const map = el("div", { class: "ac2-v3-lmap", tabindex: "0", "aria-label": "이야기 지도, 옆으로 넘겨 봐요" }, svg);
    const list = el("div", { class: "ac2-v3-rows ac2-v3-turns" });
    // the map's width; 640 where it cannot be measured (the fake DOM of the tests)
    const mapWidth = () => { const w = Number(map.clientWidth); return w > 0 ? w : 640; };
    let drawnWidth = 0, drawnHeight = 0;
    // the canvas is never narrower than the pane that holds it
    const sizeMap = () => {
      if (!drawnWidth) return;
      const w = Math.max(drawnWidth, mapWidth());
      svg.setAttribute("width", String(w));
      svg.setAttribute("viewBox", "0 0 " + w + " " + drawnHeight);
    };
    if (typeof ResizeObserver === "function") {
      try {
        const ro = new ResizeObserver(() => { if (map.isConnected === false) { ro.disconnect(); return; } sizeMap(); });
        ro.observe(map);
      } catch (_) { /* the map keeps the width it was drawn with */ }
    }
    const center = (x) => { try { map.scrollLeft = Math.max(0, x - mapWidth() / 2); } catch (_) {} };
    const toFirst = () => { try { map.scrollLeft = 0; } catch (_) {} };
    const toNow = () => center(drawnWidth);
    const press = (g, fn) => {
      g.addEventListener("click", () => fn());
      g.addEventListener("keydown", (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); fn(); } });
    };
    // the turn open now, on the map and in the list (a row closed forgets what it showed)
    const mark = () => {
      for (const [turn, g] of nodeOf) g.setAttribute("data-sel", String(turn === selected));
      for (const [turn, r] of rowOf) {
        const on = turn === selected;
        r.head.setAttribute("aria-expanded", String(on));
        r.node.setAttribute("data-open", String(on));
        if (!on) r.open.replaceChildren();
      }
    };
    // a turn opened in place: what was said and answered on the left, the
    // memories made from it on the right (one column on a narrow screen)
    const select = async (turn, turnId, fromMap) => {
      const row = rowOf.get(turn);
      if (!row) return;
      const mine = ++selectionRead;
      selected = turn;
      mark();
      row.open.replaceChildren(el("div", { class: "ac2-help" }, turn + "턴을 불러오는 중…"));
      if (fromMap) { try { row.node.scrollIntoView({ block: "nearest" }); } catch (_) {} }
      else if (xOf.has(turn)) center(xOf.get(turn));
      const memPath = "/v2/memories?chat_id=" + enc + "&turn=" + turn + "&limit=" + MEM_PAGE + "&offset=";
      const [t, m] = await Promise.all([
        bridge("/v2/worldline/turn?chat_id=" + enc + "&turn_id=" + turnId, { method: "GET" }),
        bridge(memPath + "0", { method: "GET" })]);
      if (mine !== selectionRead) return;
      if (!t.ok) { row.open.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(t))); return; }
      const v = t.json;
      // the turn's memories a page at a time, each a row that opens in place
      const mems = el("div", { class: "ac2-v3-rows" });
      const more = el("button", { type: "button", class: "ac2-btn" }, "더 보기");
      more.hidden = true;
      const memCount = el("small", {});
      let got = 0, total = 0, pageRevision = 0;
      const drawCount = () => { memCount.textContent = v.off ? "" : total + "개"; };
      // a memory deleted: the counts follow; a turn made again, or a page on its way, is read again
      const onGone = async (mm, remade) => {
        got = Math.max(0, got - 1);
        total = Math.max(0, total - 1);
        remade = remade || [];
        if (more.disabled || remade.length) {
          pageRevision++;
          await select(turn, turnId, false);
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억을 다시 만들고 있어요.", true);
          return;
        }
        more.hidden = got >= total;
        drawCount();
      };
      const page = (r) => {
        if (!r.ok) { more.hidden = true; mems.append(el("div", { class: "ac2-msg ac2-err" }, errText(r))); return; }
        // a turn read from the parent chat: its memories are read only here
        for (const mm of r.json.memories) mems.append(memRowV3(chatId, v.inherited ? { ...mm, inherited: true } : mm, { onGone }));
        got += r.json.memories.length;
        total = r.json.total;
        more.hidden = got >= total;
        drawCount();
      };
      more.addEventListener("click", async () => {
        if (more.disabled) return; // one page at a time: a second click would ask for the same offset
        more.disabled = true;
        const revision = ++pageRevision;
        const r = await bridge(memPath + got, { method: "GET" });
        more.disabled = false;
        if (mine === selectionRead && revision === pageRevision) page(r);
      });
      page(m);
      const versions = v.versions || [];
      const tags = nodes(v.inherited ? tag("이어받음") : null, v.off ? tag("기억하지 않는 턴", "warn") : null,
        v.cut && v.cut.all ? tag("전체 Cut", "bad") : v.cut && v.cut.partial ? tag("부분 Cut", "warn") : null);
      const said = (label, text) => el("div", { class: "ac2-v3-said" }, el("small", { class: "ac2-help" }, label), el("div", { class: "ac2-pre" }, text));
      row.open.replaceChildren(el("div", { class: "ac2-v3-tcard" },
        el("div", { class: "ac2-v3-col" },
          tags.length ? el("div", { class: "ac2-tags" }, ...tags) : null,
          said("입력", v.user || ""), said("답", v.reply || "(아직 없음)"),
          archive?.box.isConnected && turnId > 0 && !v.off ? sbtn("소품 등록", () => archive.register(turnId)) : null,
          versions.length ? el("details", { class: "ac2-fold" }, el("summary", {}, "다른 답 보기 (" + versions.length + "개)"),
            el("div", { class: "ac2-help" }, "기억은 지금 답으로 만들어요."),
            ...versions.map((x, i) => said((VERSION_TEXT[x.kind] || x.kind) + " " + (i + 1), x.text))) : null),
        el("div", { class: "ac2-v3-col" },
          el("h3", { class: "ac2-v3-sech" }, "이 말에서 만든 기억", memCount),
          v.off ? el("div", { class: "ac2-help" }, "꺼진 턴이라 기억을 만들거나 읽지 않아요.") : null,
          v.inherited ? el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "부모 채팅에서 이어받은 턴이라 기억은 읽기만 해요.") : null,
          !v.off && m.ok && !total ? el("div", { class: "ac2-help" }, "이 턴에서 만든 기억이 없어요.") : null,
          mems, more)));
    };
    // a turn pressed: opened, or closed when it is the one open (asked first
    // while a memory's editor under it holds a change not saved)
    const flip = (turn, turnId, fromMap) => screenLeave(() => {
      if (selected === turn) { selected = 0; selectionRead++; mark(); return undefined; }
      return select(turn, turnId, fromMap);
    });
    const reopen = () => {
      const n = selected && shown ? shown.nodes.find((x) => !x.fold && x.turn === selected) : null;
      if (n) select(n.turn, n.turn_id, false).catch(recordPluginError);
    };
    // the rail: [step between turns at zoom 1, a fold's width, the space at both ends, a branch pill's width]
    const RAIL = { step: 52, fold: 156, pad: 28, pill: 172 };
    const drawMap = (v) => {
      nodeOf.clear();
      xOf = new Map();
      const step = Math.round(RAIL.step * wlZoomV3);
      const lines = svgEl("g"), marks = svgEl("g");
      const pastChats = past || [];
      // where each mark sits along the rail
      let cursor = RAIL.pad + (pastChats.length ? RAIL.pill + 24 : 0);
      const startX = cursor;
      const at = v.nodes.map((n) => {
        const w = n.fold ? RAIL.fold : step;
        const x = cursor + w / 2;
        cursor += w;
        return { n, x, w };
      });
      // the pills above the rail (the parent this chat left, the chats that
      // left it), each on the lowest level free at its place
      const pills = [];
      if (v.parent) {
        const hit = at.find((p) => !p.n.fold && p.n.turn === v.parent.turn);
        pills.push({ x: hit ? hit.x : startX, text: "부모 세계선, " + (v.parent.turn ? v.parent.turn + "턴에서" : "처음에서") + " 갈라짐", chat: v.parent.chat, parent: true });
      }
      for (const b of v.start_branches || []) pills.push({ x: startX, text: "처음에서 갈라짐, " + b.turns + "턴", chat: b.chat });
      for (const p of at) for (const b of p.n.branches || []) pills.push({ x: p.x, text: "갈라진 세계선, " + b.turns + "턴", chat: b.chat });
      pills.sort((a, b) => a.x - b.x);
      const levelEnd = [];
      for (const q of pills) {
        let level = levelEnd.findIndex((end) => end <= q.x + 8);
        if (level < 0) level = levelEnd.length < 4 ? levelEnd.length : levelEnd.indexOf(Math.min(...levelEnd));
        levelEnd[level] = q.x + 14 + RAIL.pill;
        q.level = level;
      }
      const railY = 30 + levelEnd.length * 32 + (levelEnd.length ? 18 : 0);
      const height = railY + 40;
      let width = cursor + RAIL.pad;
      for (const q of pills) width = Math.max(width, q.x + 14 + RAIL.pill + 12);
      // the chats read before this one, at the left end
      if (pastChats.length) {
        const names = pastChats.map((c) => String(c.chat_id || "").slice(0, 8)).join(" → ");
        marks.append(svgEl("g", { class: "lm-past", transform: "translate(" + RAIL.pad + "," + railY + ")" },
          svgEl("title", {}, "앞에 이은 이야기: " + names + " → 이 채팅"),
          svgEl("rect", { x: "0", y: "-13", width: String(RAIL.pill), height: "26", rx: "13" }),
          svgEl("text", { x: String(RAIL.pill / 2), y: "4", "text-anchor": "middle" }, "앞 이야기 " + pastChats.length + "개 이어짐")));
        lines.append(svgEl("line", { class: "lm-rail lm-in lm-pastline", x1: String(RAIL.pad + RAIL.pill), y1: String(railY), x2: String(at.length ? at[0].x : startX), y2: String(railY) }));
      }
      for (let i = 1; i < at.length; i++) {
        const a = at[i - 1], b = at[i];
        lines.append(svgEl("line", { class: "lm-rail" + (a.n.inherited && b.n.inherited ? " lm-in" : ""), x1: String(a.x), y1: String(railY), x2: String(b.x), y2: String(railY) }));
      }
      for (const q of pills) {
        const px = q.x + 14, py = railY - 44 - q.level * 32;
        lines.append(svgEl("path", { class: "lm-bline", d: "M" + q.x + "," + (railY - 8) + " C" + q.x + "," + (py + 8) + " " + q.x + "," + py + " " + px + "," + py }));
        const g = svgEl("g", { class: "lm-branch" + (q.parent ? " lm-parent" : ""), role: "button", tabindex: "0", "aria-label": q.text + ", 그 세계선 보기", transform: "translate(" + px + "," + py + ")" },
          svgEl("rect", { x: "0", y: "-13", width: String(RAIL.pill), height: "26", rx: "13" }),
          svgEl("text", { x: String(RAIL.pill / 2), y: "4", "text-anchor": "middle" }, q.text));
        press(g, () => screenLeave(other(q.chat)));
        marks.append(g);
      }
      const newest = at.slice().reverse().find((p) => !p.n.fold) || null;
      for (const p of at) {
        const n = p.n;
        if (n.fold) {
          const [a, b] = n.fold;
          const text = a + "–" + b + "턴 접힘, 펼치기";
          const g = svgEl("g", { class: "lm-fold", role: "button", tabindex: "0", "aria-label": text, transform: "translate(" + p.x + "," + railY + ")" },
            svgEl("rect", { x: String(-(RAIL.fold - 12) / 2), y: "-13", width: String(RAIL.fold - 12), height: "26", rx: "13" }),
            svgEl("text", { x: "0", y: "4", "text-anchor": "middle" }, text));
          press(g, () => screenLeave(async () => { opened = a + "-" + b; await load(b); }));
          marks.append(g);
          continue;
        }
        xOf.set(n.turn, p.x);
        const title = n.turn + "턴" + (n.inherited ? ", 이어받음" : "") + (n.off ? ", 기억하지 않는 턴" : "") + (n.versions ? ", 다른 답 " + n.versions : "") + (n.memories ? ", 기억 " + n.memories : "");
        // every turn is numbered while there is room; closer together, every fifth
        const numbered = step >= 44 || n.turn % 5 === 0 || p === at[0];
        const g = svgEl("g", { class: "lm-node" + (n.inherited ? " lm-in" : "") + (n.off ? " lm-off" : ""), role: "button", tabindex: "0", "data-turn": String(n.turn),
          "data-sel": String(n.turn === selected), "data-now": String(p === newest), "aria-label": title, transform: "translate(" + p.x + "," + railY + ")" },
          svgEl("title", {}, title + (n.user ? ": " + clip(n.user, 40) : "")),
          svgEl("rect", { class: "lm-hit", x: String(-step / 2), y: "-20", width: String(step), height: "54" }),
          svgEl("rect", { class: "lm-pill", x: "-19", y: "-12", width: "38", height: "24", rx: "12" }),
          svgEl("circle", { class: "lm-dot", r: "6" }),
          svgEl("text", { class: "lm-num", x: "0", y: "4", "text-anchor": "middle" }, String(n.turn)),
          numbered ? svgEl("text", { class: "lm-lab", x: "0", y: "28", "text-anchor": "middle" }, String(n.turn)) : null,
          n.versions ? svgEl("circle", { class: "lm-ver", cx: "9", cy: "-13", r: "4" }) : null);
        press(g, () => flip(n.turn, n.turn_id, true));
        nodeOf.set(n.turn, g);
        marks.append(g);
      }
      if (!at.length) marks.append(svgEl("text", { class: "lm-lab", x: String(startX), y: String(railY + 4) }, "아직 턴이 없어요."));
      svg.replaceChildren(lines, marks);
      drawnWidth = width;
      drawnHeight = height;
      svg.setAttribute("height", String(height));
      sizeMap();
    };
    // the same turns as rows, in the order chosen; a fold is a row that opens it
    const drawList = (v) => {
      rowOf.clear();
      const items = wlSortV3 === "asc" ? v.nodes.slice() : v.nodes.slice().reverse();
      list.replaceChildren(...(items.length ? items.map((n) => {
        if (n.fold) {
          const [a, b] = n.fold;
          return el("button", { type: "button", class: "ac2-v3-foldrow", on: { click: () => screenLeave(async () => { opened = a + "-" + b; await load(b); }) } }, a + "–" + b + "턴 접힘, 펼치기");
        }
        const open = el("div", { class: "ac2-v3-topen" });
        const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": String(n.turn === selected), on: { click: () => flip(n.turn, n.turn_id, false) } },
          el("span", { class: "ac2-v3-turnbadge" }, n.turn + "턴"),
          el("span", { class: "ac2-v3-rowmain" }, el("span", { class: "ac2-v3-rowtext" }, clip(n.user, 120) || "(입력 없음)"),
            el("span", { class: "ac2-v3-rowmeta" }, ...nodes(n.memories ? "기억 " + n.memories + "개" : null, n.inherited ? tag("이어받음") : null, n.off ? tag("기억하지 않는 턴", "warn") : null,
              n.versions ? tag("다른 답 " + n.versions) : null, (n.branches || []).length ? tag("여기서 갈라짐", "acc") : null))));
        const node = el("div", { class: "ac2-v3-row ac2-v3-trow", "data-turn": String(n.turn), "data-open": String(n.turn === selected) }, head, open);
        rowOf.set(n.turn, { node, head, open });
        return node;
      }) : [el("div", { class: "ac2-v3-empty" }, "아직 턴이 없어요.")]));
    };
    const zoomBy = (f) => {
      wlZoomV3 = Math.min(2.5, Math.max(0.4, wlZoomV3 * f));
      if (!shown) return;
      drawMap(shown);
      if (selected && xOf.has(selected)) center(xOf.get(selected)); else toNow();
    };
    const load = async (around) => {
      msg.clear();
      const res = await bridge("/v2/worldline?chat_id=" + enc + (opened ? "&open=" + opened : ""), { method: "GET" });
      if (!res.ok) return msg.show(errText(res), false);
      const v = res.json;
      v.nodes = v.nodes || [];
      if (past === null) {
        // the chats attached before this one: a mark at the left end, when it can be read
        past = [];
        try {
          const a = await bridge("/v2/chats/attach?chat_id=" + enc, { method: "GET" });
          if (a.ok && a.json && Array.isArray(a.json.chats)) past = a.json.chats;
        } catch (_) { /* the map is drawn without it */ }
      }
      shown = v;
      if (selected && !v.nodes.some((n) => !n.fold && n.turn === selected)) { selected = 0; selectionRead++; }
      count.textContent = v.turns + "턴";
      where.replaceChildren(...nodes(
        elsewhere ? "다른 세계선(" + chatId.slice(0, 8) + ")을 보고 있어요. " : null,
        v.parent ? "부모 세계선의 " + (v.parent.turn ? v.parent.turn + "턴" : "처음") + "에서 갈라졌어요. 흐린 구간은 부모에게서 이어받은 턴이에요. " : null,
        "턴을 누르면 그 자리에서 열려요. 접힌 구간은 누르면 펼쳐요."));
      drawMap(v);
      drawList(v);
      if (around && xOf.has(around)) center(xOf.get(around)); else toNow();
      if (selected) reopen();
      return undefined;
    };
    const tool = (label, aria, fn) => el("button", { type: "button", class: "ac2-btn", "aria-label": aria, on: { click: fn } }, label);
    const sort = el("select", { class: "ac2-in", "aria-label": "턴 목록 순서", on: { change: () => screenLeave(() => {
      wlSortV3 = sort.value === "asc" ? "asc" : "desc";
      if (shown) { drawList(shown); if (selected) reopen(); }
    }) } }, el("option", { value: "desc" }, "최근 턴부터"), el("option", { value: "asc" }, "첫 턴부터"));
    sort.value = wlSortV3;
    const snap = story && await story;
    if (body.screenCurrent && !body.screenCurrent()) return;
    if (snap?.ok && snap.json?.props_enabled === true) archive = propArchive(chatId, body.screenCurrent || (() => body.isConnected));
    body.append(
      el("div", { class: "ac2-v3-pagehead" },
        el("div", {}, el("h1", {}, "타임라인", count), where),
        el("div", { class: "ac2-v3-ltools" },
          tool("−", "지도 축소", () => zoomBy(0.8)), tool("+", "지도 확대", () => zoomBy(1.25)),
          tool("처음", "첫 턴으로", toFirst), tool("지금", "최근 턴으로", toNow), sort,
          elsewhere && openChat ? el("button", { type: "button", class: "ac2-btn", on: { click: () => screenLeave(other(openChat)) } }, "열린 채팅으로") : null)),
      archive?.box, map, msg.node, list);
    // a memory's editor open under a turn: asked before the turn closes or the screen is left
    setDirtyCheck(list, () => memDirty(list));
    if (archive) archive.load().catch(recordPluginError);
    await load(0);
  }

  // Chats tab (U1): the backend's GET /chats as cards, most recent first;
  // the open chat without records is shown as "기록 없음". choose(chat)
  // shows a chat's memories. Each card holds chatCardActions(chat, redraw).
  // 1.10 pending_trailing: a chat's last turn, replied and not confirmed yet
  // (its memory is made only when the next input comes). The preview lists
  // them; the checkbox is sent as confirm_trailing on the real submit only.
  function trailingLabel(t, label) {
    return (label ? label(String(t.chat_id || "")) + " " : "") + (t.display_turn || t.turn_id) + "턴" + (t.has_reply === false ? " (응답 없음)" : "");
  }
  let trailIdSeq = 0;
  function trailingBox(list, label, id, { checked = true, unfinished = false } = {}) {
    if (!Array.isArray(list) || !list.length) return null;
    id += "-" + (++trailIdSeq);
    const box = el("input", { type: "checkbox", id, class: "ac2-check" });
    box.checked = checked;
    const notice = unfinished ? "마지막 턴은 확정됐지만 기억 생성이 끝나지 않았어요: "
      : "아직 확정되지 않은 마지막 턴이 있어요 (다음 입력이 와야 기억을 만들어요): ";
    const node = el("div", { class: "ac2-warn", style: "display:flex;flex-direction:column;gap:6px;margin-top:6px" },
      el("div", {}, notice + list.map((t) => trailingLabel(t, label)).join(", ")),
      el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id },
        unfinished ? "마지막 턴의 기억 생성 다시 시도하기" : "마지막 미확정 턴도 함께 확정/요약하기")),
      el("div", {}, "끄면 그 턴은 기억 없이 옮겨지거나 읽혀요. 켜면 평론가 호출이 생겨요."));
    return { node, checked: () => box.checked };
  }
  function trailingDone(list, label, summarized) {
    const prefix = summarized ? ", 확정/요약한 턴: " : ", 확정한 턴: ";
    return Array.isArray(list) && list.length ? prefix + list.map((t) => trailingLabel(t, label)).join(", ") : "";
  }
  async function chatsTab(body, choose) {
    // UI v3: the chats as a list on the left and the chosen chat's card on the
    // right (a list, then the card, on a narrow screen). The open chat's card
    // holds what is done to it: 지난 대화로 기억 만들기, 앞 이야기 잇기 and the
    // HypaMemory import. Those two panels are made once for the open chat and
    // stay in the page (hidden under another chat's card), so a redraw of the
    // list never drops a typed number, a confirmation or a running progress.
    const msg = msgBox();
    const box = el("div", { class: "ac2-v3-ppanes ac2-v3-cpanes", "data-view": "list" });
    const list = el("div", { class: "ac2-v3-plist" });
    const count = el("small", {});
    const name = (chat) => [chat.char_name, chat.chat_name].filter(Boolean).join(" / ") || "채팅 " + chat.chat_id.slice(0, 8);
    let reads = 0; // only the latest read draws
    // C22/C25: the chats to read before the open chat, in the order chosen
    // here (kept while the tab is drawn again); the backend attaches them
    const pick = [];
    const pastBox = el("div");
    const cardTop = el("div", { class: "ac2-v3-chatcard" }), cardRest = el("div", { class: "ac2-v3-chatcard" });
    const coldHold = el("div"), hypaHold = el("div");
    let toolsFor = null; // the open chat coldHold and hypaHold were made for
    let sel = ""; // the chat whose card is shown
    const toList = el("button", { type: "button", class: "ac2-v3-back ac2-v3-pback", on: { click: () => box.setAttribute("data-view", "list") } }, iconSvg("back"), el("span", {}, "채팅 목록"));
    const detail = el("section", { class: "ac2-v3-prof ac2-v3-chatprof", "aria-live": "polite" }, toList, cardTop, coldHold, pastBox, hypaHold, cardRest);
    let shown = null; // the last drawn open chat, names, chats and attached past
    let compareReads = 0, comparingSlot = null;
    const attachPast = async (open, detach, slot, label) => {
      if (busyHere(slot)) return;
      const request = detach ? { chat_id: open, detach: true } : { chat_id: open, chats: pick.slice() };
      // the backend waits for running memory work before it writes: its answer is waited for
      const preview = detach ? null : await bridge("/v2/chats/attach", { method: "POST", body: JSON.stringify({ ...request, dry_run: true }), timeoutMs: 0 });
      if (preview && !preview.ok) return slot.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(preview)));
      const say = detach ? "지금 채팅에 연결한 앞부분 과거를 풀까요? 그 채팅들의 기억은 그대로예요."
        : "이 순서로 지금 채팅 앞에 읽게 할까요? " + preview.json.chats.map((c) => label(c.chat_id) + "(턴 " + c.turns + ", 기억 " + c.memories + ")").join(" → ")
          + " → 지금 채팅. 모두 턴 " + preview.json.turns + "개, 기억 " + preview.json.memories + "개. 복사하지 않고 원본은 그대로예요. 고른 채팅에 나중에 생기는 턴은 읽지 않아요. 이미 연결한 과거가 있으면 이것으로 바뀌어요.";
      // 1.10: a chosen chat's last replied turn not confirmed yet (no memory)
      const trailing = detach ? null : trailingBox(preview.json.pending_trailing, label, "ac2-attach-trail");
      askHere(slot, trailing ? el("span", {}, say, trailing.node) : say, detach ? "연결 풀기" : "이어붙이기", async () => {
        const sent = trailing && trailing.checked() ? { ...request, confirm_trailing: true } : request;
        const r = await bridge("/v2/chats/attach", { method: "POST", body: JSON.stringify(sent), timeoutMs: 0 });
        if (!r.ok) return r;
        // only what this request sent leaves the list; chats chosen meanwhile stay
        if (!detach) for (const id of request.chats) { const i = pick.indexOf(id); if (i >= 0) pick.splice(i, 1); }
        await refreshShown();
        msg.show(detach ? "앞부분 과거 연결을 풀었어요." : "앞부분 과거로 이어붙였어요, 턴 " + r.json.turns + "개, 기억 " + r.json.memories + "개" + trailingDone(r.json.confirmed_trailing, label, false), true);
        return { ok: true, keep: false };
      }, true);
    };
    const drawPast = () => {
      pastBox.replaceChildren();
      if (!shown || !shown.open) return;
      const { open, names, past } = shown;
      const label = (id) => names.get(id) || id.slice(0, 8);
      const now = past && past.ok ? past.json.chats || [] : [];
      const slot = el("div");
      const acts = [];
      if (pick.length) acts.push(sbtn("지금 채팅 앞에 이어붙이기", () => attachPast(open, false, slot, label), "ac2-primary"), sbtn("목록 비우기", () => { pick.length = 0; drawPast(); }));
      if (now.length) acts.push(sbtn("과거 연결 풀기", () => attachPast(open, true, slot, label)));
      // 1.10: an attached chat whose last replied turn is still unconfirmed
      const pend = past && past.ok && Array.isArray(past.json.pending_trailing) ? past.json.pending_trailing : [];
      // the chats that can be read before this one, chosen here in order
      const others = (shown.chats || []).filter((c) => c.chat_id !== open && !pick.includes(c.chat_id));
      const chooser = el("select", { class: "ac2-in", id: "ac2-past-pick", "aria-label": "앞에 이을 채팅" }, ...others.map((c) => el("option", { value: c.chat_id }, label(c.chat_id))));
      const chain = (ids, live) => el("div", { class: "ac2-v3-chain", role: "img", "aria-label": ids.map(label).join(", ") + ", 지금 채팅 순서" },
        ...ids.flatMap((id) => [el("span", { class: "ac2-v3-chainpill" }, label(id)), el("i", {}, "→")]), el("span", { class: "ac2-v3-chainpill", "data-now": "true" }, "지금 채팅"),
        live ? null : el("small", { class: "ac2-help" }, "(아직 잇지 않음)"));
      pastBox.append(sb1("앞 이야기 잇기", "다른 채팅을 이 채팅 앞에 읽게 해요. 복사하지 않고 원본은 그대로예요.",
        now.length ? chain(now.map((c) => c.chat_id), true) : null,
        now.length ? el("div", { class: "ac2-help" }, "지금 연결: " + now.map((c) => label(c.chat_id) + "(턴 " + c.turns + ", 기억 " + c.memories + ")").join(" → ") + " → 지금 채팅") : null,
        pend.length ? el("div", { class: "ac2-warn" }, "연결한 과거의 마지막 턴이 아직 확정되지 않아 기억이 없어요: " + pend.map((t) => trailingLabel(t, label)).join(", ") + ". 다시 이어붙일 때 함께 확정/요약할 수 있어요.") : null,
        others.length ? el("div", { class: "ac2-acts" }, chooser, sbtn("이어붙일 목록에 넣기", () => { if (chooser.value) addPick(chooser.value); }))
          : pick.length ? null : el("div", { class: "ac2-help" }, "이을 수 있는 다른 채팅이 없어요."),
        pick.length ? chain(pick, false) : null,
        pick.length ? el("div", { class: "ac2-list" }, ...pick.map((id, i) => el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main ac2-meta" }, (i + 1) + ". " + label(id)), sbtn("빼기", () => { pick.splice(i, 1); drawPast(); }))))) : null,
        acts.length ? el("div", { class: "ac2-acts" }, ...acts) : null, slot));
    };
    const addPick = (id) => { if (!pick.includes(id)) pick.push(id); drawPast(); };
    // C26: this chat beside the open one, as the backend counts and previews
    // them (read only; the first few originals and memories of each)
    const compare = async (id, slot, label) => {
      if (!shown || !shown.open) return;
      const mine = ++compareReads;
      if (comparingSlot && comparingSlot !== slot) comparingSlot.replaceChildren();
      comparingSlot = slot;
      slot.replaceChildren(el("div", { class: "ac2-help" }, "비교하는 중…"));
      const r = await bridge("/v2/chats/compare?left_chat_id=" + encodeURIComponent(id) + "&right_chat_id=" + encodeURIComponent(shown.open) + "&left_limit=5&right_limit=5", { method: "GET" });
      if (mine !== compareReads || !slot.isConnected) return;
      if (!r.ok) return slot.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, r.code === "chat_not_found" ? "한쪽 채팅의 기록이 없어 비교할 수 없어요." : errText(r)));
      const cut = (t) => { const v = String(t || ""); return v.length > 120 ? v.slice(0, 120) + "…" : v; };
      const side = (v, head) => el("div", { class: "ac2-field" },
        el("div", { class: "ac2-title2" }, head + ", " + label(v.chat_id)),
        el("div", { class: "ac2-meta" }, "턴 " + v.turns + ", 기억 " + v.memories.total + " (사건 " + v.memories.event + ", 사실 " + v.memories.fact + ", 생각 " + v.memories.view + "), 이름 " + v.names),
        el("div", { class: "ac2-meta" }, "마지막 활동 " + (v.last_at ? new Date(v.last_at).toLocaleString() : "없음") + (v.branch_of ? ", " + label(v.branch_of.chat_id) + "에서 갈라짐" : "")),
        el("div", { class: "ac2-help" }, "앞 턴 원문"),
        ...(v.originals.length ? v.originals.map((o) => el("div", { class: "ac2-meta" }, o.turn_id + "턴, " + cut(o.input) + " → " + cut(o.response))) : [el("div", { class: "ac2-meta" }, "없음")]),
        el("div", { class: "ac2-help" }, "앞 기억"),
        ...(v.memory_preview.length ? v.memory_preview.map((m) => el("div", { class: "ac2-meta" }, m.id + ", " + (KIND_TEXT[m.kind] || m.kind) + (m.secret ? ", 비밀" : "") + (m.inherited ? ", 물려받음" : "") + ", " + cut(m.body))) : [el("div", { class: "ac2-meta" }, "없음")]));
      slot.replaceChildren(el("div", { class: "ac2-panel" }, el("div", { class: "ac2-grid" }, side(r.json.left, "이 채팅"), side(r.json.right, "지금 채팅")),
        el("div", { class: "ac2-row" }, sbtn("닫기", () => { compareReads++; comparingSlot = null; slot.replaceChildren(); }))));
    };
    const redraw = async () => {
      compareReads++;
      if (comparingSlot) comparingSlot.replaceChildren();
      comparingSlot = null;
      const mine = ++reads;
      msg.clear();
      const res = await bridge("/v2/chats", { method: "GET" });
      if (mine !== reads) return;
      if (!res.ok) return msg.show(errText(res), false);
      const view = await chatInView(); // one host read: the chat in view and the open chat
      if (mine !== reads) return;
      // the backend's order and counts; only the open chat without records is added here
      const chats = res.json.chats.slice();
      const names = new Map(chats.map((chat) => [chat.chat_id, name(chat)]));
      if (view.open && !names.has(view.open)) {
        chats.unshift({ chat_id: view.open, char_name: "", chat_name: view.isOpen ? view.name : "", turns: 0,
          memories: { total: 0, event: 0, fact: 0, view: 0 }, names: 0, last_at: null, branch_of: null });
      }
      // the open chat's attached past (C22), read from the backend
      const past = view.open ? await bridge("/v2/chats/attach?chat_id=" + encodeURIComponent(view.open), { method: "GET" }) : null;
      if (mine !== reads) return;
      if (past && !past.ok) msg.show("지금 채팅의 앞부분 과거 연결을 읽지 못했어요. " + errText(past), false);
      compareReads++;
      comparingSlot = null;
      shown = { open: view.open, viewing: view.id, names, past, chats, recorded: new Set(res.json.chats.map((c) => c.chat_id)) };
      // the open chat's own panels: made once for it, kept through every redraw
      if (toolsFor !== (view.open || "")) {
        toolsFor = view.open || "";
        const own = chats.find((c) => c.chat_id === view.open);
        const title = view.isOpen ? view.name || "" : (own && own.chat_name) || "";
        coldHold.replaceChildren(...(view.open ? [coldStart(view.open, title)] : []));
        hypaHold.replaceChildren(...(view.open ? [hypaImport(view.open, title)] : []));
      }
      drawPast();
      count.textContent = chats.length + "개";
      // the card stays on the chat chosen; else the chat in view, the open chat, the first
      if (!chats.some((c) => c.chat_id === sel)) {
        sel = [view.id, view.open].find((id) => id && chats.some((c) => c.chat_id === id)) || (chats[0] ? chats[0].chat_id : "");
      }
      drawList();
      drawCard();
      return undefined;
    };
    const drawList = () => {
      const { chats, open, recorded } = shown;
      list.replaceChildren(...(chats.length ? chats.map((chat) => el("button", { type: "button", class: "ac2-v3-pitem ac2-v3-citem", "aria-current": String(chat.chat_id === sel),
        on: { click: () => { sel = chat.chat_id; compareReads++; comparingSlot = null; box.setAttribute("data-view", "profile"); drawList(); drawCard(); } } },
        el("i", { class: "ac2-v3-cdot", "data-on": String(chat.chat_id === open) }),
        el("span", {}, el("b", {}, name(chat)),
          el("small", {}, (chat.chat_id === open ? "현재 채팅, " : "") + (recorded.has(chat.chat_id) ? "턴 " + chat.turns + ", 기억 " + chat.memories.total : "기록 없음"))))) : [el("div", { class: "ac2-v3-empty" }, "기록된 채팅이 없어요.")]));
    };
    // the chosen chat's card: who it is, its counts, and what can be done to it
    const drawCard = () => {
      const { chats, open, viewing, names, recorded } = shown;
      const chat = chats.find((c) => c.chat_id === sel);
      const mine = !!chat && chat.chat_id === open;
      coldHold.hidden = pastBox.hidden = hypaHold.hidden = !mine;
      cardRest.replaceChildren();
      if (!chat) { cardTop.replaceChildren(el("div", { class: "ac2-v3-empty" }, "채팅을 고르면 그 채팅의 기록과 할 수 있는 일을 보여 줘요.")); return; }
      const title = name(chat);
      const m = chat.memories;
      const b = chat.branch_of;
      const has = recorded.has(chat.chat_id);
      const label = (id) => names.get(id) || id.slice(0, 8);
      let spark = null;
      if (Array.isArray(chat.sparkline) && chat.sparkline.length) {
        const max = Math.max(1, ...chat.sparkline);
        spark = el("div", { class: "ac2-spark", role: "img", "aria-label": "최근 활동 " + chat.sparkline.join(", ") },
          ...chat.sparkline.map((n) => el("span", { style: "flex:1;max-width:8px;border-radius:2px;background:var(--teal);height:" + (100 * n / max) + "%" })));
      }
      const stat = (value, text) => el("div", {}, el("b", {}, value), el("small", {}, text));
      cardTop.replaceChildren(...nodes(
        el("div", { class: "ac2-v3-profhead" },
          el("div", { class: "ac2-main" }, el("h2", {}, title),
            el("div", { class: "ac2-tags", style: "margin-top:6px" },
              has ? null : tag("기록 없음"),
              Number.isInteger(chat.secret_count) ? tag("비밀 " + chat.secret_count, "vio") : null,
              mine ? tag("현재 채팅", "acc") : null,
              chat.chat_id === viewing ? tag("보는 중", "blu") : null)),
          spark,
          el("button", { type: "button", class: "ac2-btn", on: { click: () => choose({ id: chat.chat_id, name: title }) } }, "이 채팅의 기억 보기")),
        has ? el("div", { class: "ac2-chat-stats" }, stat(String(chat.turns), "턴"), stat(String(m.total), "기억"),
          stat(Number.isInteger(chat.secret_count) ? String(chat.secret_count) : "미제공", "비밀")) : null,
        el("div", { class: "ac2-meta" }, has
          ? "턴 " + chat.turns + ", 기억 " + m.total + " (사건 " + m.event + ", 사실 " + m.fact + ", 생각 " + m.view + "), 이름 " + chat.names
          : "아직 기록이 없어요"),
        el("div", { class: "ac2-meta" }, "마지막 활동 " + (chat.last_at ? new Date(chat.last_at).toLocaleString() : "없음")
          + (b ? ", " + label(b.chat_id) + "에서" + (b.turn ? " " + b.turn + "턴 뒤" : "") + " 갈라짐" : ""))));
      const slot = el("div"), comparison = el("div");
      const acts = chatCardActions(chat, redraw, open, slot, (t) => msg.show(t, true));
      const remove = acts.pop(); // the last is always 삭제
      const picked = () => { addPick(chat.chat_id); msg.show("이어붙일 목록에 넣었어요. 현재 채팅의 ‘앞 이야기 잇기’에서 순서를 보고 이어붙여요.", true); };
      cardRest.replaceChildren(...nodes(
        !mine && open ? sb1("지금 채팅과 함께 쓰기", "이 채팅의 기억을 지금 열린 채팅에서 쓰는 방법이에요.",
          el("div", { class: "ac2-acts" }, ...nodes(
            has ? sbtn("지금 채팅과 비교", () => compare(chat.chat_id, comparison, label)) : null,
            sbtn("이어붙일 목록에 넣기", picked), ...acts)),
          el("div", { class: "ac2-help" }, "비교는 읽기만 해요. 이어붙이기는 복사 없이 앞 이야기로 읽고, 복사와 이동은 기억을 지금 채팅으로 옮겨요."),
          comparison) : null,
        !open ? el("div", { class: "ac2-help" }, "RisuAI에서 채팅을 열면 지난 대화로 기억 만들기, 앞 이야기 잇기, 복사와 이동을 쓸 수 있어요.") : null,
        slot,
        el("div", { class: "ac2-v3-dangerrow" }, el("div", { class: "ac2-help" }, "이 채팅의 Archive Center 기록만 지워요. RisuAI 대화 원문은 그대로예요."), remove)));
    };
    body.append(el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "채팅 관리", count), el("div", { class: "ac2-help" }, "채팅을 고르면 그 채팅의 기록과 할 수 있는 일을 보여 줘요.")),
      sbtn("새로고침", () => redraw())), msg.node, box);
    box.append(list, detail);
    liveView(box, redraw);
    await redraw();
  }
  // A chat's actions (U2's backend): copy or move it into the open chat, or
  // delete it. The backend's preview counts fill the confirmation under the
  // row; the result stays there after the list is drawn again.
  const OP_TEXT = { delete: "삭제", copy: "지금 채팅으로 복사", move: "지금 채팅으로 이동" };
  function chatCardActions(chat, redraw, openId, slot, report) {
    const id = String(chat.chat_id || chat.id || "");
    slot = slot || el("div");
    const ask = async (op) => {
      if (busyHere(slot)) return; // nothing is read or sent again
      const to = op === "delete" ? "" : openId !== undefined ? openId : await currentChatId();
      const request = op === "delete" ? { chat_id: id } : { from: id, to };
      const path = "/v2/chats/" + op;
      const preview = await bridge(path, { method: "POST", body: JSON.stringify({ ...request, dry_run: true }) });
      if (!preview.ok) return slot.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(preview)));
      const p = preview.json;
      const copied = op === "delete" ? "" : "옮길 턴 " + p.copied_turns + "개, 기억 " + p.copied_memories + "개"
        + (p.unmatched_turns ? ", 짝이 안 맞아 못 옮기는 턴 " + p.unmatched_turns + "개" : "") + (p.existing_turns ? ", 이미 기억이 있어 그대로 둘 턴 " + p.existing_turns + "개" : "");
      const deleted = op === "copy" ? "" : "지울 턴 " + p.deleted_turns + "개, 기억 " + p.deleted_memories + "개"
        + ((p.branches || []).length ? ", 갈라진 채팅 " + p.branches.length + "개는 빌려 쓰던 기억을 먼저 복사해 둬요" : "")
        + ((p.past_readers || []).length ? ", 이 채팅을 앞부분 과거로 연결한 채팅 " + p.past_readers.length + "개는 연결이 풀려요" : "");
      const say = { delete: "이 채팅의 Archive Center 기록을 지울까요? ", copy: "이 채팅의 기억을 지금 채팅으로 복사할까요? 원본은 그대로예요. ",
        move: "이 채팅의 기억을 지금 채팅으로 옮기고 원본 기록을 지울까요? " }[op] + [copied, deleted].filter(Boolean).join(", ") + (op === "copy" ? "" : ". RisuAI 대화 원문은 그대로예요.");
      const unfinished = Array.isArray(p.unfinished_trailing) && p.unfinished_trailing.length > 0;
      const trailing = op === "delete" ? null : trailingBox(unfinished ? p.unfinished_trailing : p.pending_trailing,
        null, "ac2-op-trail-" + op, { checked: false, unfinished });
      askHere(slot, trailing ? el("span", {}, say, trailing.node) : say, OP_TEXT[op], async () => {
        const sent = trailing && trailing.checked() ? { ...request, confirm_trailing: true } : request;
        const r = await bridge(path, { method: "POST", body: JSON.stringify(sent), ...(sent.confirm_trailing ? { timeoutMs: 0 } : {}) });
        if (!r.ok) return r;
        if (op !== "copy" && (await chatInView()).id === id) showChat(null);
        const v = r.json;
        await refreshShown();
        const text = OP_TEXT[op] + " 완료, " + [op === "delete" ? "" : "옮긴 턴 " + v.copied_turns + "개, 기억 " + v.copied_memories + "개",
          op === "copy" ? "" : "지운 턴 " + v.deleted_turns + "개, 기억 " + v.deleted_memories + "개"].filter(Boolean).join(", ") + trailingDone(v.confirmed_trailing, null, true);
        // the list was drawn again: the result goes above it (report), else
        // under this row
        if (report) report(text); else slot.replaceChildren(el("div", { class: "ac2-msg ac2-ok", role: "status" }, text));
        return { ok: true, keep: !report };
      }, op === "copy");
    };
    const acts = [];
    if (openId && openId !== id) acts.push(sbtn(OP_TEXT.copy, () => ask("copy")), sbtn(OP_TEXT.move, () => ask("move")));
    acts.push(sbtn(OP_TEXT.delete, () => ask("delete"), "ac2-danger"));
    return acts;
  }
  // Maintenance at the end of the status tab (U4): reindex, full database
  // reset; null = none yet.
  let hudDraft = null, hudSaved = null, hudSaveRevision = 0, hudPending = 0, hudSettingsRead = 0;
  // counts the saves that took: a view asked for before one may still carry the
  // settings from before it
  let hudSavedSeq = 0;
  let hudSaveTail = Promise.resolve(), hudDrawSettings = () => {};
  // the cache warning switch was used and the newest write has not ended yet. Only
  // then does a write name it, so the other switches never undo a mute made
  // on the HUD or another device (the backend keeps a field not named)
  let hudWarnTouched = false;
  const normHudSettings = (j) => ({ enabled: !!j.enabled, compact: !!j.compact, cache_warnings: j.cache_warnings !== false });
  // the one way the HUD's settings are written, for the settings screen and
  // the HUD's own 경고 끄기: writes go one after another, and only the newest
  // one's answer moves the switches. latest: no newer write waits
  async function hudPost(body) {
    const mine = ++hudSaveRevision;
    hudPending++;
    const run = async () => {
      let saved = await bridge("/v2/settings/hud", { method: "POST", body: JSON.stringify(body) });
      hudPending--;
      if (saved.ok) {
        hudSaved = normHudSettings(saved.json);
        // a backend without the field answers well and drops it
        if (body.cache_warnings === false && hudSaved.cache_warnings) saved = { ok: false, code: "hud_cache_unsupported" };
        else hudSavedSeq++;
      }
      const latest = mine === hudSaveRevision;
      if (latest) {
        hudWarnTouched = false; // the switches go back to what is saved, also after a failure
        if (hudSaved) hudDraft = { ...hudSaved };
        hudDrawSettings(saved);
      }
      return { saved, latest };
    };
    const done = hudSaveTail.then(run);
    hudSaveTail = done.catch(() => {});
    return done;
  }
  // a full reset on its way, kept when the screen is drawn again, and what
  // sets the button of the box drawn last and tells it how the reset goes
  let resettingDb = false, armResetShown = () => {}, tellResetShown = () => {};
  const RESETTING_TEXT = "전체 DB를 초기화하고 있어요. 데이터가 많으면 시간이 걸릴 수 있어요…";
  const RESET_UNCONFIRMED_TEXT = "응답이 중간에 끊겨 초기화가 끝났는지 확인하지 못했어요. 백엔드에서 아직 진행 중이거나 이미 끝났을 수 있어요. 바로 다시 누르지 말고, 잠시 기다린 뒤 새로고침해서 기록이 남아 있는지 확인해 주세요.";
  // no answer that says how the reset ended: none came, its body was lost or is
  // not the backend's 200 {"status":"ok"}, or something between here and the
  // backend answered (a gateway's error, as a page or as JSON). A backend running
  // without its database answers 503, with its own code: that reset never began
  const resetUnconfirmed = (r) => (r.ok ? !(r.status === 200 && r.json && r.json.status === "ok")
    : !r.status || r.kind === "body_read_failed" || (r.kind === "decode_failed" && !(r.status >= 400 && r.status < 500)) ||
      r.status === 502 || r.status === 504 || (r.status === 503 && r.code !== "database_not_ready"));
  // what a reindex on its way says ("" = none), kept when the screen is drawn
  // again, and the box drawn last, where its answer is shown
  let reindexing = "", reindexShown = null;
  const REINDEX_COUNT_TEXT = "임베딩 대상을 확인하고 있어요. 채팅이 많으면 시간이 걸릴 수 있어요…";
  const REINDEX_SEND_TEXT = "임베딩 재색인을 예약하고 있어요…";
  // the turn HUD on the chat screen: on/off and compact, kept in the backend
  // (one serialized write, hudSaveTail). o.brief: the on/off switch alone
  // (설정 > 자주 바꾸는 것); o.preview: a small picture of the mark as the
  // switches leave it (설정 > 화면)
  function hudSettingsBox(o) {
    o = o || {};
    const hudBox = o.brief ? el("div", { class: "ac2-field" }) : el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "채팅 화면 표시"));
    const hudNote = msgBox();
    const preview = o.preview ? el("div", { class: "ac2-v3-hudprev", role: "img" }) : null;
    // an example of the mark, never the chat's own numbers
    const drawPreview = () => {
      if (!preview || !hudDraft) return;
      const on = !!hudDraft.enabled, folded = !!hudDraft.compact;
      preview.setAttribute("aria-label", on ? (folded ? "미리보기: 한 줄로 접힌 표시" : "미리보기: 펼친 표시") : "미리보기: 표시 없음");
      preview.setAttribute("data-on", String(on));
      preview.replaceChildren(...nodes(
        el("small", { class: "ac2-help" }, "미리보기 (예시)"),
        on ? el("span", { class: "ac2-v3-hudpill" }, el("i", { class: "ac2-sdot", "data-tone": "ok" }), "AC2, 직전 턴 기억 저장됨") : el("span", { class: "ac2-help" }, "채팅 화면에 표시하지 않아요."),
        on && !folded ? el("div", { class: "ac2-v3-hudcard" }, el("b", {}, "직전 턴 기억 저장됨"), el("span", {}, "관찰, 고르기, 주입 순서로 진행을 보여 줘요"), el("span", {}, "넣은 기억은 아카이브 센터 홈에서 봐요")) : null));
    };
    (async () => {
      const read = ++hudSettingsRead;
      const revision = hudSaveRevision;
      const r = settingsPart(await settingsView(), "hud");
      if (read !== hudSettingsRead) return;
      if (!r.ok && !hudDraft) { hudBox.append(hudNote.node); return hudNote.show(errText(r), false); }
      // no draft yet: the HUD's own mute may be on its way or have failed
      if (r.ok && (!hudDraft || (!hudPending && revision === hudSaveRevision))) {
        hudSaved = normHudSettings(r.json);
        hudDraft = { ...hudSaved };
      }
      const save = (k) => async (v) => {
        hudNote.clear();
        hudDraft[k] = v;
        if (k === "cache_warnings") hudWarnTouched = true;
        drawPreview();
        // The next write carries all edits, including those in a failed
        // earlier write, and cannot reach the backend before that write ends.
        const next = { enabled: hudDraft.enabled, compact: hudDraft.compact };
        if (hudWarnTouched) next.cache_warnings = hudDraft.cache_warnings;
        if ((await hudPost(next)).latest) hudSettingsChanged();
      };
      const enabled = toggle("ac2-hud-on", o.brief ? "채팅 화면에 작은 표시 보이기" : "채팅 화면에 진행 표시", hudDraft.enabled, save("enabled"));
      const compact = o.brief ? null : toggle("ac2-hud-compact", "처음에는 한 줄로 접어 두기", hudDraft.compact, save("compact"));
      const cacheWarnToggle = o.brief ? null : toggle("ac2-hud-cache-warn", "캐시 경고 알림 보이기", hudDraft.cache_warnings, save("cache_warnings"));
      hudDrawSettings = (saved) => {
        enabled.children[1].setAttribute("aria-checked", String(hudDraft.enabled));
        if (compact) compact.children[1].setAttribute("aria-checked", String(hudDraft.compact));
        if (cacheWarnToggle) cacheWarnToggle.children[1].setAttribute("aria-checked", String(hudDraft.cache_warnings));
        drawPreview();
        hudNote.show(saved.ok ? "저장했어요." : errText(saved), saved.ok);
      };
      if (o.brief) { hudBox.append(enabled, hudNote.node); return undefined; }
      const back = async () => { hudNote.clear(); await hudPlaceReset(); hudNote.show("처음 자리로 돌렸어요.", true); };
      drawPreview();
      hudBox.append(...nodes(el("div", { class: "ac2-help" }, "채팅 화면 구석에 기억 만들기 진행을 작게 보여 줘요. 넣은 기억은 홈에서 봐요. 표시는 끌어서 옮길 수 있고, 자리는 이 기기에 기억해요."),
        enabled, compact, cacheWarnToggle,
        el("div", { class: "ac2-help" }, "끄면 채팅 화면 표시에서 캐시 경고를 띄우지 않아요. 처리 과정 보기와 분량과 자리에서는 계속 볼 수 있어요."), preview,
        el("div", { class: "ac2-row" }, el("button", { type: "button", class: "ac2-btn", id: "ac2-hud-place", on: { click: back } }, "표시 자리 처음으로")), hudNote.node));
      return undefined;
    })().catch(recordPluginError);
    return hudBox;
  }
  // parts: { hud: false } leaves the chat screen's mark out (설정 > 화면 holds
  // it), between: a box drawn between 벡터 정비 and 전체 DB 초기화
  function maintenanceBox(initialRuntime, parts) {
    const box = el("div", { class: "ac2-field", style: "gap:14px" });
    const hudBox = parts && parts.hud === false ? null : hudSettingsBox();

    // vectors: fill the missing ones or make them all again, for the chat in
    // view or every chat; the counts come first, from the backend
    const vec = el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "벡터 정비"));
    const note = msgBox();
    const slot = el("div");
    const progress = el("div", { class: "ac2-stats" });
    let scopeValue = "chat";
    const scope = v3Seg("정비 대상", [["chat", "지금 보는 채팅"], ["all", "모든 채팅"]], scopeValue, (k) => { scopeValue = k; scope.set(k); slot.replaceChildren(); });
    const error = (r) => ({ embedding_off: "임베딩이 꺼져 있어요. 모델과 API 키 설정을 확인해 주세요.",
      reset_phrase_mismatch: "‘전체 DB 초기화’를 정확히 입력해 주세요." }[r.code] || errText(r));
    let reads = 0; // only the latest read draws
    const showProgress = async (runtimeReply) => {
      const mine = ++reads;
      const initial = initialRuntime; initialRuntime = null;
      const r = runtimeReply || initial || await bridge("/v2/runtime", { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) return note.show(error(r), false);
      const e = r.json.status.embedding;
      progress.replaceChildren(el("div", { class: "ac2-stat" }, "벡터를 기다리는 기억", el("b", {}, e.vectors_waiting_unknown ? "확인 불가" : String(e.waiting_vectors ?? "미제공"))),
        el("div", { class: "ac2-stat" }, "임베딩 실패", el("b", {}, String(e.failures ?? 0))));
      if (e.index_failing) progress.append(el("div", { class: "ac2-warn", style: "grid-column:1/-1" }, (e.index_rejected ? "임베딩 거절, " : "임베딩 실패, ") + (e.index_detail || "다시 시도를 기다려요.")));
    };
    const missingBtn = sbtn("빠진 벡터 채우기", () => ask("missing")), allBtn = sbtn("벡터 전부 다시 만들기", () => ask("all"));
    // what the reindex says now; nothing is chosen while one is on its way
    const drawReindex = (text, ok) => {
      for (const b of [missingBtn, allBtn, ...scope.children]) b.disabled = !!reindexing;
      if (reindexing) note.show(reindexing, true); else if (text) note.show(text, ok); else note.clear();
    };
    const here = { draw: drawReindex, slot };
    reindexShown = here;
    if (reindexing) drawReindex();
    // told here and, when the screen was drawn again meanwhile, there
    const tellReindex = (...said) => { drawReindex(...said); if (reindexShown !== here) reindexShown.draw(...said); };
    // run: a request without a time limit (many chats take minutes), never sent again by itself
    const whileReindexing = async (text, run) => {
      reindexing = text;
      tellReindex();
      try { return await run(); } finally { reindexing = ""; tellReindex(); }
    };
    const ask = async (mode) => {
      if (writing) return note.show(BUSY_TEXT, false); // nothing is read or sent again
      if (reindexing) return undefined;
      slot.replaceChildren();
      const req = { mode };
      let target = "모든 채팅";
      const r = await whileReindexing(REINDEX_COUNT_TEXT, async () => {
        if (scopeValue !== "all") {
          const chat = await chatInView();
          if (!chat.id) return { ok: false, code: "chat_required" };
          req.chat_id = chat.id;
          target = chat.name || chat.id.slice(0, 8);
        }
        return bridge("/v2/system/reindex?mode=" + mode + (req.chat_id ? "&chat_id=" + encodeURIComponent(req.chat_id) : ""), { method: "GET", timeoutMs: 0 });
      });
      if (!r.ok) return tellReindex(error(r), false);
      const p = r.json;
      if (!p.count) return tellReindex("대상 기억이 없어요.", true);
      return askHere(reindexShown.slot, "대상: " + target + ", " + p.chats + "개 채팅, " + p.count + "개 기억, " + p.model + ". " + (mode === "all" ? "지금 벡터를 지우고 새로 만들어요. " : "") + "임베딩 호출 비용이 들어요.",
        mode === "all" ? "다시 만들기" : "채우기", async () => {
          const done = await whileReindexing(REINDEX_SEND_TEXT, () => bridge("/v2/system/reindex", { method: "POST", timeoutMs: 0, body: JSON.stringify(req) }));
          if (!done.ok) return { ...done, code: done.code };
          tellReindex(done.json.count + "개 기억의 벡터 작업을 맡겼어요. 아래 숫자로 진행을 확인하세요.", true);
          refreshChip();
          await refreshShown();
          return { ok: true };
        }, true);
    };
    vec.append(el("div", { class: "ac2-help" }, "임베딩 모델을 바꿨거나 실패한 벡터가 쌓였을 때 써요. 벡터가 없는 동안 기억은 단어와 연결로 골라요."),
      scope,
      el("div", { class: "ac2-acts" }, missingBtn, allBtn, sbtn("새로고침", () => showProgress())),
      slot, note.node, progress);
    box.runtimeProgress = showProgress;
    showProgress();

    // the full reset, behind the typed phrase
    const reset = el("section", { class: "ac2-box ac2-dangerzone" }, el("h2", { class: "ac2-h2", style: "color:var(--bad)" }, "전체 DB 초기화"));
    const phrase = el("input", { "aria-label": "초기화 확인 문구", placeholder: "전체 DB 초기화", autocomplete: "off" });
    const rnote = msgBox();
    // off until the phrase is typed exactly (the backend checks it again)
    const resetBtn = el("button", { type: "button", class: "ac2-btn ac2-danger", on: { click: () => doReset() } }, "전체 DB 초기화");
    // and while a reset is on its way, whatever is typed meanwhile
    const phraseTyped = () => phrase.value === "전체 DB 초기화";
    const armReset = () => { resetBtn.disabled = resettingDb || !phraseTyped(); };
    // retype: done or not confirmed, so another press needs the phrase typed
    // again; done: the data is gone, so the counts are read again
    const tellReset = (text, ok, retype, done) => {
      if (retype) { phrase.value = ""; armReset(); }
      if (text) rnote.show(text, ok); else rnote.clear();
      return done ? showProgress() : undefined;
    };
    armResetShown = armReset;
    tellResetShown = tellReset;
    phrase.addEventListener("input", armReset);
    armReset();
    if (resettingDb) tellReset(RESETTING_TEXT, true);
    const doReset = async () => {
      if (resettingDb) return;
      rnote.clear();
      if (!phraseTyped()) return rnote.show(error({ code: "reset_phrase_mismatch" }), false);
      // told here and, when the screen was drawn again meanwhile, there
      const tell = (...said) => Promise.all([tellReset(...said), tellResetShown === tellReset ? undefined : tellResetShown(...said)]);
      resettingDb = true;
      armReset();
      tell(RESETTING_TEXT, true);
      let r;
      try {
        // no time limit (a large database takes minutes), and never sent again by itself
        r = await bridge("/v2/system/reset", { method: "POST", timeoutMs: 0, body: JSON.stringify({ phrase: phrase.value }) });
      } finally {
        resettingDb = false;
        armReset();
        armResetShown(); // the box drawn again meanwhile
        tell("");
      }
      if (resetUnconfirmed(r)) return tell(RESET_UNCONFIRMED_TEXT, false, true);
      if (!r.ok) return tell(error(r), false);
      refreshChip();
      await tell("모든 채팅의 기록을 지웠어요. 설정과 접속 토큰, 보낼 상자는 그대로예요.", true, true, true);
    };
    reset.append(el("div", { class: "ac2-help" }, "모든 채팅의 관찰/기억/이름/벡터를 지워요. 되돌릴 수 없어요. 설정과 접속 토큰은 남아요. 지우려면 아래에 ‘전체 DB 초기화’를 그대로 입력하세요."),
      el("div", { class: "ac2-acts" }, phrase, resetBtn), rnote.node);

    box.append(...nodes(hudBox, vec, parts && parts.between ? parts.between : null, reset));
    liveView(box, showProgress);
    return box;
  }

  // 2.3 저장 공간 수동 정리: what Go counts as left over (/v2/system/storage),
  // cleaned only when ticked and confirmed; apart from 전체 DB 초기화. Folded, it asks nothing.
  function storageCleanupBox() {
    const note = msgBox(), slot = el("div");
    const counts = el("div", { class: "ac2-field" }), result = el("div", { class: "ac2-field", role: "status" });
    const sizeText = (n) => (n >= 1048576 ? (n / 1048576).toFixed(1) + " MiB" : n >= 1024 ? (n / 1024).toFixed(1) + " KiB" : n + " B");
    // a choice changed is asked about again, whatever other write runs
    const pick = (id) => el("input", { id, type: "checkbox", class: "ac2-check", on: { change: () => { if (!cleaning) slot.replaceChildren(); } } });
    const legacy = pick("ac2-clean-legacy"), completed = pick("ac2-clean-completed");
    const cleanBtn = sbtn("선택 항목 정리", () => clean());
    // nothing is chosen while a cleanup is on its way, or before the counts were read
    let cleaning = false, readable = false;
    const arm = () => { legacy.disabled = completed.disabled = cleanBtn.disabled = cleaning || !readable; };
    arm();
    const pickRow = (input, label, help) => el("div", { class: "ac2-field" },
      el("div", { style: "display:flex;align-items:center;gap:8px;min-height:32px" }, input, el("label", { class: "ac2-label", for: input.id }, label)), setHelp(help));
    let reads = 0; // only the latest read draws
    const inspect = async () => {
      const mine = ++reads;
      note.clear();
      const r = await bridge("/v2/system/storage", { method: "GET", timeoutMs: 30000 });
      if (mine !== reads) return;
      const s = r.json;
      readable = r.ok && !!s && typeof s === "object" && !Array.isArray(s);
      picks.hidden = !readable;
      arm();
      if (!readable && !cleaning) slot.replaceChildren(); // no question left open over choices not shown
      counts.replaceChildren();
      if (r.status === 404 || r.status === 405) return counts.append(setHelp("2.3 이상 백엔드에서 지원해요."));
      if (!r.ok) return note.show(errText(r), false);
      if (!readable) return note.show("정리 대상을 읽지 못했어요. 백엔드 응답이 올바르지 않아요. ‘정리 대상 확인’을 다시 눌러 주세요.", false);
      const tables = Array.isArray(s.legacy_backup_tables) ? s.legacy_backup_tables : [];
      counts.append(el("div", { class: "ac2-stats" },
        el("div", { class: "ac2-stat" }, "1.6 이전 백업 테이블", el("b", {}, tables.length + "개")),
        el("div", { class: "ac2-stat" }, "완료된 요청 원문", el("b", {}, s.completed_requests + "건, " + sizeText(s.completed_request_bytes)))));
    };
    const showResult = (done, sent) => {
      const lines = [];
      if (sent.legacy_backups) {
        const tables = done.backups || [];
        lines.push("이전 백업 테이블 " + tables.length + "개 중 " + tables.filter((t) => t.dropped).length + "개를 삭제했어요.");
        for (const t of tables) if (t.error) lines.push(t.table + " 삭제 실패: " + maskCredentials(t.error, ""));
      }
      if (sent.completed_requests) {
        lines.push("완료된 요청 원문 " + (done.completed_requests_cleared || 0) + "건을 비웠어요.");
        if (done.completed_requests_error) lines.push("완료된 요청 원문 비우기 실패: " + maskCredentials(done.completed_requests_error, ""));
      }
      result.replaceChildren(...lines.map((t) => setHelp(t)));
    };
    const clean = () => {
      if (writing) return note.show(BUSY_TEXT, false);
      note.clear();
      result.replaceChildren();
      const sent = { legacy_backups: !!legacy.checked, completed_requests: !!completed.checked };
      if (!sent.legacy_backups && !sent.completed_requests) { slot.replaceChildren(); return note.show("정리할 항목을 하나 이상 골라 주세요.", false); }
      const what = [sent.legacy_backups ? "이전 백업 테이블 삭제" : "", sent.completed_requests ? "완료된 요청 원문 비우기" : ""].filter(Boolean).join(", ");
      askHere(slot, "정리할 항목: " + what + ". 되돌릴 수 없어요. 진행할까요?", "정리하기", async () => {
        // only what was confirmed and is still ticked is sent
        if (!!legacy.checked !== sent.legacy_backups || !!completed.checked !== sent.completed_requests) {
          note.show("고른 항목이 바뀌었어요. ‘선택 항목 정리’를 다시 눌러 확인해 주세요.", false);
          return { ok: true }; // nothing sent; the old question closes
        }
        cleaning = true;
        arm();
        try {
          const r = await bridge("/v2/system/storage/cleanup", { method: "POST", timeoutMs: 0, body: JSON.stringify(sent) });
          if (r.ok) {
            showResult(r.json, sent);
            legacy.checked = completed.checked = false;
          }
          await inspect(); // what is left now, after a failure too
          return r;
        } finally {
          cleaning = false;
          arm();
        }
      });
    };
    const picks = el("div", { class: "ac2-field" },
      pickRow(legacy, "이전 백업 테이블 삭제", "1.6으로 올릴 때 만든 옛 자료의 복사본(ac16bak_)이에요. 지우면 그 복사본으로는 되돌릴 수 없어요."),
      pickRow(completed, "완료된 요청 원문 비우기", "비운 요청은 같은 요청이 다시 와도 저장된 결과를 재사용하지 못해요."),
      setHelp("비워도 디스크 사용량이 바로 줄지 않을 수 있어요. 실제 공간은 데이터베이스(InnoDB)가 테이블을 다시 만들 때 돌아와요."),
      el("div", { class: "ac2-acts" }, cleanBtn));
    picks.hidden = true;
    const box = el("details", { class: "ac2-box" },
      el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "저장 공간 수동 정리"),
      setHelp("기억과 대화 기록은 지우지 않아요. 남아 있는 옛 백업과 끝난 요청의 원문만 골라 정리해요."),
      el("div", { class: "ac2-acts" }, sbtn("정리 대상 확인", inspect)), counts, picks, slot, result, note.node);
    let opened = false;
    box.addEventListener("toggle", () => {
      if (!box.open || opened) return undefined;
      opened = true;
      return inspect();
    });
    return box;
  }

  // Turn HUD (U6's backend): one chip on the chat screen, "AC2, 직전 턴 기억 …",
  // that opens to how the last turns' memory is going, with a retry for a failed turn. What was given
  // stays in the settings' this-turn tab. Every count, stage and retry choice is Go's (/hud). The chip
  // lives in the host's page (SafeElement, asynchronous); a refused page permission leaves it off and the
  // rest of the plugin as it is. The hooks tell it the chat they read (hudSee); it asks again only while a
  // turn is under way.
  const HUD_STATE = { waiting: "대기", running: "진행 중", done: "완료", failed: "실패", retry_waiting: "다시 시도 대기", off: "사용 안 함", skipped: "건너뜀" };
  const HUD_GEN = { done: ["직전 턴 기억 저장됨", "acc"], running: ["직전 턴 기억 만드는 중…", "warn"], waiting: ["직전 턴 기억 기다리는 중", "warn"],
    retry_waiting: ["직전 턴 기억 다시 시도 대기", "warn"], failed: ["직전 턴 기억 만들지 못함", "bad"], off: ["직전 턴은 기억 안 함", "gray"] };
  const HUD_NOTICE = { response_deleted: "삭제를 반영했어요", member_deleted: "삭제를 반영했어요", turn_deleted: "삭제를 반영했어요", response_replaced: "리롤로 바뀐 답을 반영했어요",
    response_new_generation: "리롤로 바뀐 답을 반영했어요", member_edited: "고친 입력을 반영했어요", response_revised: "고친 답을 반영했어요", turn_off: "사용 안 함(OOC)으로 바뀐 턴", reply_off: "응답의 사용 여부가 바뀌었어요" };
  // tones: blue under way, green saved, red failed, gray off
  const HUD_PREP = { jev: "판정 모델", ai: "AI", ai_jev: "AI + 판정 모델", go: "Go 기본" };
  const HUD_PREP_FALLBACK = { decision_off: "전처리 설정 안 됨 (판정 모델 없음)", ai_off: "전처리 설정 안 됨 (AI 연결 없음)", decision_failed: "판정 모델 실패", ai_failed: "AI 실패", ai_and_decision_failed: "AI/판정 모델 실패", store_failed: "설정 읽기 실패", wide_list_failed: "넓은 목록 실패", final_delivery_failed: "최종 전달 실패", nothing_to_choose: "고를 기억 없음" };
  // why no memory went (the backend's empty_reason; a normal result, not a
  // warning) and a window not found by the turns' texts (window_from)
  const HUD_REASON = { none_selected: "후보 중 고른 기억 없음", no_history: "아직 지난 턴 없음", all_in_window: "지난 턴이 모두 대화 창 안에 있음", no_candidates: "이번 장면에 맞는 기억 없음",
    generation_pending: "기억 만드는 중", generation_failed: "기억 만들기 실패한 턴이 있음", no_stored_memory: "저장된 기억 없음", reason_read_failed: "0개 이유를 읽지 못함",
    history_unmatched: "지난 턴 원문을 찾지 못해 창 0턴", hash_only_unmatched: "원문 없이 지문만 와서 창 0턴" };
  const HUD_LINK = { offline: "백엔드에 연결되지 않아 잠시 건너뜀", timeout: "응답 시간 초과 (휴대폰/Termux는 화면이 꺼지면 백엔드가 잠들 수 있어요. 절전 예외나 wake lock을 켜 주세요)", connect_failed: "연결할 수 없음", http_error: "백엔드 오류", decode_failed: "응답을 읽지 못함", body_read_failed: "응답을 읽지 못함" };
  const secs = (ms) => (ms / 1000).toFixed(1) + "초";
  const hudTurnLabel = (row) => (row.display_turn || row.turn) + "턴";
  // 1.10 cache guard: the backend's estimate of where memory went against
  // the request's cache points (placement, not measured tokens)
  const CACHE_VERDICT = { safe: ["캐시 안전", "acc"], ok: ["캐시 안전", "acc"], warn: ["캐시 주의", "warn"], risk: ["캐시 위험", "bad"], bad: ["캐시 위험", "bad"], unknown: ["캐시 판단 불가", "gray"] };
  const CACHE_REASON = {
    cold_first_request: "첫 요청이라 비교할 직전 요청이 없어요", prefix_diverged_before_injection: "기억을 넣는 자리 앞에서 직전 요청과 달라졌어요",
    prefix_diverged_in_cached_range: "캐시 지점 안쪽에서 직전 요청과 달라졌어요", ttl_near_expiry: "캐시 만료가 가까워요", ttl_guard_bypass: "TTL 가드로 느린 단계를 건너뛰었어요",
    anchor_before_cache_point: "앵커 마커가 캐시 지점보다 앞에 있어요", explicit_before_cache_point: "기억이 캐시 지점 앞에 들어갔어요",
    leading_system_cache_merge: "앞쪽 system 메시지와 합쳐져 캐시에 닿을 수 있어요", prev_user_merge_risk: "앞 사용자 메시지와 합쳐질 수 있어요",
    terminal_cached_user_merge: "캐시된 마지막 사용자 메시지와 합쳐져요", tail_guide_cached_user_merge: "끝에 붙인 가이드가 캐시된 메시지와 합쳐져요",
    tail_guide_after_prefill: "끝에 붙인 가이드가 응답 프리필 뒤에 들어가요",
    input_rewrite_before_cache_point: "입력 개선이 캐시 지점 앞 메시지를 바꿔요", request_type: "보조 요청이라 판단하지 않아요",
    pocketrisu_system_hoisted: "PocketRisu가 Claude나 Gemini 요청으로 바꿀 때 system 역할의 기억을 맨 앞으로 올려 캐시 앞부분이 바뀔 수 있어요. 분량과 자리 → 캐시의 ‘내 캐시 환경’에서 ‘PocketRisu 모델 프리셋’을 고르면 제자리에 남아요.",
    non_hoist_adjacent_user_cache_risk: "user 역할로 보낸 기억 바로 옆에 캐시된 사용자 메시지가 있어 하나로 합쳐질 수 있어요. 주입 위치를 옮기면 피할 수 있어요.",
    terminal_cache_point_shifted: "캐시된 마지막 사용자 메시지와 합쳐지지 않도록 캐시 지점 하나를 바로 앞 답변으로 옮겼어요. 캐시 지점 개수는 그대로예요.",
    multi_cache_point_tail_only: "캐시 지점이 여러 개라 마지막 지점 뒤만 다시 쓰고, 앞쪽 지점까지는 캐시에 남아요",
    gemini_tail_deadzone_hint: "참고: 이번에 넣은 기억이 약 2,049토큰을 넘어요. Gemini 4는 끝의 2,049토큰 안쪽 변화만 앞부분 캐시를 지키는 것으로 알려져 있어요. 안쨩/Jevcache와 함께 쓴다면 예산을 직접 조절해 보세요. AC2가 줄이지는 않아요.",
  };
  const CACHE_DIFF_ACTOR = { host: "호스트", ac2: "AC2", "host+ac2": "호스트/AC2", cold: "첫 요청", none: "없음", ttl_window: "TTL 창" };
  const WIRE_REGION = { leading_system: "앞쪽 system", history_prefix: "지난 대화", ac2_memory: "AC2 기억", tail_or_input: "최신 입력/끝부분" };
  const CACHE_TTL_WINDOW = { "5m": "5분", "1h": "1시간" };
  const wireLines = (g) => (!g || g.wire_prefix_pct == null ? [] : [["실제 전송 앞부분 일치율", Math.round(g.wire_prefix_pct) + "%"],
    ...(g.first_diff_region ? [["첫 달라진 구간", WIRE_REGION[g.first_diff_region] || g.first_diff_region]] : [])]);
  function cacheGuardText(g) {
    const [label, tone] = CACHE_VERDICT[g && g.verdict] || CACHE_VERDICT.unknown;
    const parts = [];
    if (g && g.prefix_match_pct != null) parts.push("프리픽스 일치 " + Math.round(g.prefix_match_pct) + "%");
    // 2.2: the request as it really went (the one before this), apart from the host's part above
    parts.push(...wireLines(g).map(([label, text]) => label + " " + text));
    if (g && g.elapsed_seconds != null) parts.push("직전 요청 뒤 " + Math.round(g.elapsed_seconds) + "초");
    // 1.11 (optional): who changed the request before memory, and the cache window it was judged against
    if (g && typeof g.diff_actor === "string" && g.diff_actor) parts.push("바꾼 쪽 " + (CACHE_DIFF_ACTOR[g.diff_actor] || g.diff_actor));
    if (g && typeof g.ttl_window === "string" && g.ttl_window) parts.push("캐시 창 " + (CACHE_TTL_WINDOW[g.ttl_window] || g.ttl_window));
    const reasons = ((g && g.reasons) || []).map((r) => CACHE_REASON[r] || r);
    return { label, tone, detail: parts.join(", "), reasons, bypass: !!(g && g.ttl_guard_bypass) };
  }
  // 2.2: what the last measured answer cost, in the backend's numbers (none
  // from an older backend: no line)
  const CACHE_COST_TITLE = "직전 응답의 토큰과 비용";
  const usdText = (v) => (v < 0 ? "-$" : "$") + Math.abs(v).toFixed(Math.abs(v) >= 1 ? 2 : v !== 0 && Math.abs(v) < 0.0001 ? 6 : 4);
  function cacheCostText(c) {
    if (!c || typeof c !== "object" || c.total_input_tokens == null && c.cached_input_tokens == null && c.cache_write_tokens == null) return [];
    const n = (v) => (Number(v) || 0).toLocaleString("en-US"), pct = (v) => Math.round(v * 10) / 10 + "%";
    const whole = c.total_input_tokens != null ? " / 전체 입력 " + n(c.total_input_tokens) : "";
    // a read count that was told is shown, also when what it is a part of is not known
    const read = c.cached_input_tokens == null ? "캐시 읽음 미제공" + (whole && whole + " 토큰")
      : (c.hit_pct != null && whole ? "적중 " + pct(c.hit_pct) : "적중률 미확정") + ", 읽음 " + n(c.cached_input_tokens) + whole + " 토큰";
    const lines = [read + ", 쓰기 " + n(c.cache_write_tokens) +
      (c.output_tokens != null ? ", 출력 " + n(c.output_tokens) : "") + " 토큰"];
    if (c.cost_source === "provider_reported" && c.actual_cost_usd != null) lines.push("실청구 " + usdText(c.actual_cost_usd));
    else if (c.cost_source === "estimated" && c.actual_cost_usd != null) lines.push("추정 " + (c.upper_bound ? "최대 " : "") + usdText(c.actual_cost_usd) + (c.output_excluded ? " (출력 제외)" : ""));
    else lines.push("단가 미확인" + (c.model ? " (" + c.model + ")" : "") + ", 토큰 수만 보여요");
    if (c.net_savings_usd > 0) lines.push("캐시로 " + (c.upper_bound ? "최소 " : "") + usdText(c.net_savings_usd) + " 절감" + (c.net_savings_pct != null ? " (" + pct(c.net_savings_pct) + ")" : ""));
    else if (c.net_savings_usd < 0) lines.push("캐시 쓰기 때문에 " + (c.upper_bound ? "최대 " : "") + usdText(-c.net_savings_usd) + " 더 나왔어요");
    if (c.calls_estimated) lines.push("호출 수는 작업 수로 어림한 값이에요");
    return lines;
  }
  // cached / whole input. Some providers' input count leaves the cached tokens
  // out: without the backend's total it is no whole to show them against
  function usageTokensText(usage, cost) {
    const cached = usage?.cached_input_tokens, input = usage?.input_tokens;
    // a 2.1 backend tells neither the total nor the format: whose way of
    // counting the input is in is not known, however the two numbers compare
    if (cost?.total_input_tokens == null && cached != null && (usage.usage_format == null || input != null && cached > input)) return "캐시 읽음 " + cached + " 토큰";
    const whole = usage?.usage_format === "anthropic" && input != null ? input + (cached ?? 0) + (usage.cache_write_tokens ?? 0) : input;
    return (cached ?? "미제공") + " / " + (cost?.total_input_tokens ?? whole ?? "미제공") + " 토큰";
  }
  const CACHE_MEASURE_TITLE = "실제 캐시 적중률 (브라우저 기록 기준)";
  const CACHE_ESTIMATE_TITLE = "기억 위치 기준 캐시 안전도 (예상)";
  function cacheMonSummary() {
    const L = cacheMon.latest;
    const latest = cacheMon.denied && !(L && L.meta) ? "fetchLogs 권한이 없어 실측을 읽지 못했어요"
      : !L ? (cacheMon.baseline ? "다음 응답부터 집계해요" : "아직 읽은 기록이 없어요")
      : L.measured ? "실측 적중 " + cachePct(L.pct) + "% (" + L.cached + "/" + L.prompt + ")"
      : "실측 미제공" + (L.reason === "streamed_fetch_unreadable" ? " (RisuAI가 스트리밍 응답 내용을 남기지 않아 읽을 수 없어요)" : "");
    const lines = [latest];
    if (cacheMon.measured) lines.push("세션 누적 캐시 " + cacheMon.sessionCached + " 토큰 / 입력 " + cacheMon.sessionPrompt + " 토큰 (" + (cacheMon.sessionPrompt ? Math.round((1000 * cacheMon.sessionCached) / cacheMon.sessionPrompt) / 10 : 0) + "%)");
    if (cacheMon.sessionCacheWrite || cacheMon.sessionOutput || cacheMon.sessionReportedCount > 0) lines.push("세션 누적 캐시 쓰기 " + cacheMon.sessionCacheWrite + " 토큰, 출력 " + cacheMon.sessionOutput + " 토큰" +
      (cacheMon.sessionReportedCount > 0 ? ", 실청구 " + usdText(cacheMon.sessionReportedCost) : "") + " (응답 " + cacheMon.sessionMeasuredTurns + "건)");
    if (cacheMon.excluded429) lines.push("429 응답 " + cacheMon.excluded429 + "건은 적중률에서 뺐어요");
    if (cacheMon.error) lines.push("읽기 오류: " + cacheMon.error);
    const alert = cacheMon.drop ? "실측 적중 " + cachePct(cacheMon.drop.from) + "% → " + cachePct(cacheMon.drop.to) + "% 급락" : null;
    return { lines, latest, bar: cacheMon.recent.slice(-10), alert };
  }
  const cachePct = (p) => Math.round(p * 10) / 10;
  const cacheBarColor = (p) => (p == null ? "#9AA4B8" : p >= 70 ? "#249674" : p >= 30 ? "#C9822B" : "#B4233C");
  const hudStage = (t, key) => ((t && t.stages) || []).find((s) => s.key === key) || {};
  const hudCacheWarning = (g) => !!g && ["warn", "bad", "risk"].includes(g.verdict);
  function hudState(v, link, readFail, chip, guard) {
    const turns = (v && v.turns) || [];
    const latest = turns[0];
    const prev = turns[1] || latest;
    const g = hudStage(prev, "generation");
    const failed = turns.filter((t) => ["failed", "retry_waiting"].includes(hudStage(t, "generation").state))
      .map((t) => ({ ...t, state: hudStage(t, "generation").state, detail: hudStage(t, "generation").detail }))
      .concat(((v && v.failures) || []).filter((f) => ["failed", "retry_waiting"].includes(f.state)));
    const failure = failed[0];
    const count = hudStage(latest, "injected").count || 0;
    const normal = count ? "기억 " + count + "개를 넣었어요" : "기억 정리 완료";
    if (link) return { kind: "link", tone: "bad", text: link.aux ? "보조 요청 연결 실패" : "기억 없이 보냈어요", title: "백엔드 연결 실패" };
    if (readFail) return { kind: "read", tone: "bad", text: "HUD 상태를 읽지 못함", title: "HUD 상태를 읽지 못함" };
    if (failure) {
      const waiting = failure.state === "retry_waiting";
      return { kind: "failure", tone: waiting ? "warn" : "bad", text: hudTurnLabel(failure) + (waiting ? " 실패, 곧 다시" : "을 기억 못 했어요"), title: hudTurnLabel(failure) + "을 기억 못 했어요", failed };
    }
    if (chip === "no_critic") return { kind: "model", tone: "warn", text: "기억할 모델이 없어요", title: "기억할 모델이 없어요" };
    if (chip === "embedding_failed") return { kind: "embedding", tone: "warn", text: "최근 기억만 넣었어요", title: "최근 기억만 넣었어요" };
    if (chip === "given_up") return { kind: "failure", tone: "bad", text: "기억을 못 했어요", title: "기억을 못 했어요", failed };
    if (hudCacheWarning(guard)) return { kind: "cache", tone: "warn", text: "캐시가 깨질 수 있어요", title: "요금이 더 나올 수 있어요" };
    if (latest && (latest.off || hudStage(latest, "generation").state === "off")) return { kind: "skip", tone: "gray", text: "이번 턴은 기억 안 함", title: "이번 턴은 기억하지 않아요" };
    if (latest && (hudStage(latest, "injected").state === "running" ||
      (hudStage(latest, "observed").state === "done" && hudStage(latest, "injected").state === "waiting" && hudStage(latest, "response_saved").state === "waiting"))) {
      return { kind: "choose", tone: "run", text: "기억 고르는 중", title: "넣을 기억을 고르고 있어요" };
    }
    if (chip === "generating" || chip === "retrying" || g.state === "running" || (g.state === "waiting" && hudStage(prev, "confirmed").state === "done") || ((v && v.failures) || []).some((f) => f.state === "running" || f.state === "waiting")) {
      return { kind: "working", tone: "run", text: "기억하는 중", title: normal };
    }
    return { kind: "normal", tone: "acc", text: count ? "기억 " + count + "개 넣음" : normal, title: normal };
  }
  // narrative support (E03): what the guide and the input improvement did
  const NARR_TEXT = { ai_off: "출판사 설정 안 됨 (AI 연결 없음)", ai_failed: "AI 실패", store_failed: "설정 읽기 실패", nothing_to_guide: "넣은 비밀 아닌 기억 없음", nothing_kept: "근거 있는 항목 없음",
    no_budget: "예산 0", no_time_left: "시간 부족", no_input_text: "입력 글 없음" };
  const GUIDE_TEXT = { weak: "약하게", mid: "중간", strong: "강하게" };
  function narrLine(n) {
    const quiet = { made: 1, nothing_kept: 1, nothing_to_guide: 1, changed: 1, unchanged: 1 };
    const parts = [];
    // the guide and the input stopped for one reason: the reason told once, last
    const same = n.level && n.input && n.guide && n.guide === n.input_result && !quiet[n.guide];
    if (n.level) parts.push("가이드 " + (GUIDE_TEXT[n.level] || n.level) + (same ? "" : ", " + (n.guide === "made" ? n.kept + "개" + (n.dropped ? " (근거 없어 뺌 " + n.dropped + ")" : "") : NARR_TEXT[n.guide] || n.guide || "")));
    else if (n.guide) parts.push(NARR_TEXT[n.guide] || n.guide);
    if (n.input) parts.push(n.input_result === "changed" && n.input === "blend" ? "입력에 기억 녹임" : "입력 " + (n.input_result === "changed" ? "다듬음" : n.input_result === "unchanged" ? "그대로" : "원문 그대로" + (same ? "" : ", " + (NARR_TEXT[n.input_result] || n.input_result || ""))));
    if (same) parts.push(NARR_TEXT[n.guide] || n.guide);
    const warn = (n.guide && !quiet[n.guide]) || (n.input && n.input_result && !quiet[n.input_result]);
    return [warn ? "!" : "✓", "서사 지원 " + secs(n.ms || 0), parts.join(", "), warn ? "warn" : ""];
  }
  // what one turn shows: [mark, title, detail, tone], in order
  function hudLines(t) {
    const st = {};
    for (const s of t.stages || []) st[s.key] = s;
    const out = [];
    const inj = st.injected || {};
    const p = t.injection && t.injection.preprocess;
    if (p) {
      // the mode chosen; when it fell back, why; otherwise what it did
      const calls = [p.decision_calls ? "판정 " + p.decision_calls + "번" : "", p.ai_calls ? "AI " + p.ai_calls + "번" : ""].filter(Boolean).join(", ");
      const detail = p.ran === "go" ? (HUD_PREP[p.mode] || p.mode) + " 못 함 → Go 기본, " + (HUD_PREP_FALLBACK[p.fallback] || p.fallback || "")
        : [HUD_PREP[p.ran] || p.ran, p.ran !== p.mode ? "(" + (HUD_PREP_FALLBACK[p.fallback] || p.fallback || "") + ")" : "", calls, "뺌 " + p.removed + ", 더함 " + p.added].filter(Boolean).join(", ");
      // nothing to choose is a normal skip, not a failure
      const skip = p.ran === "go" && p.fallback === "nothing_to_choose";
      out.push([skip ? "–" : p.ran === "go" ? "!" : "✓", "기억 고르기 " + secs(p.ms || 0), skip ? "건너뜀, " + HUD_PREP_FALLBACK.nothing_to_choose : detail, p.ran === "go" && !skip ? "warn" : ""]);
    }
    const n = t.injection && t.injection.narrative;
    if (n) out.push(narrLine(n));
    if (inj.state === "done") out.push(["✓", "기억 넣음" + (inj.elapsed_ms != null ? " " + secs(inj.elapsed_ms) : ""), (inj.count || 0) + "개" + [inj.reason && HUD_REASON[inj.reason] ? HUD_REASON[inj.reason] : inj.reason, /_unmatched$/.test(inj.window_from || "") && HUD_REASON[inj.window_from], inj.detail ? WARNING_TEXT[inj.detail] || inj.detail : ""].filter(Boolean).map((x) => ", " + x).join(""), ""]);
    const rs = st.response_saved || {};
    if (rs.state === "done") out.push(["✓", "응답 저장", "", ""]);
    else if (inj.state === "done") out.push(["…", "응답 기다리는 중" + (rs.elapsed_ms != null ? " " + secs(rs.elapsed_ms) : ""), "", ""]);
    const cf = st.confirmed || {};
    out.push(cf.state === "done" ? ["✓", "다음 입력으로 확정", "", ""] : ["…", "다음 입력 기다리는 중", "기억은 다음 입력 때 만들어요", ""]);
    const g = st.generation || {};
    if (g.state === "done") out.push(["✓", "기억 " + (g.count || 0) + "개 만듦" + (g.elapsed_ms != null ? " " + secs(g.elapsed_ms) : ""), t.attempt > 1 && t.attempts ? t.attempts + "번 중 " + t.attempt + "번째에 성공" : "", ""]);
    else if (g.state === "running") out.push(["…", (t.retried ? "다시 시도 중" : "기억 만드는 중") + (g.elapsed_ms != null ? " " + secs(g.elapsed_ms) : ""), t.attempts ? t.attempts + "번 중 " + t.attempt + "번째" : "", ""]);
    else if (g.state === "waiting" && cf.state === "done") out.push(["…", t.retried ? "다시 시도 요청함" : "기억 만들기 기다리는 중", "", ""]);
    else if (g.state === "off") out.push(["–", "이 턴은 기억 안 함", "사용 안 함(OOC)", ""]);
    else if (g.state === "failed" || g.state === "retry_waiting") out.push(["fail", "기억 만들기 실패", g.detail ? (WARNING_TEXT[g.detail] || g.detail) : "", "bad"]);
    const vc = st.vectors || {};
    if (vc.state === "done") out.push(["✓", "벡터 저장" + (vc.elapsed_ms != null ? " " + secs(vc.elapsed_ms) : ""), "", ""]);
    else if (vc.state === "skipped") out.push(["–", "벡터 저장 건너뜀", "만든 기억이 없어요", ""]);
    else if (vc.state === "running") out.push(["…", "벡터 저장 중", "", ""]);
    else if (vc.state === "failed" || vc.state === "retry_waiting") out.push(["!", "벡터 저장 실패", vc.detail || "", "warn"]);
    return out;
  }
  function hudStart() {
    const ui = { chat: "", chatGen: 0, view: null, doc: null, denied: false, root: null, listeners: [], open: null, dismissed: false, lookupSeq: 0, claimSeq: 0, seenSeq: 0, seenChat: "", epoch: 0, serial: Promise.resolve(), stopped: false, links: {}, readFail: null, legacy: null, steps: false, raw: false, pos: null, drag: null, dragged: false, noticesMore: false, themeLoaded: false, actionable: "", hudSeq: 0, hudTag: "", muting: false, muteError: "" };
    const safe = (fn) => (...args) => Promise.resolve().then(() => fn(...args)).catch((e) => { recordPluginError(e); console.warn("[AC2] HUD", e); });
    const cancel = () => { if (chipTimer) clearTimeout(chipTimer); chipTimer = null; };
    const remove = async () => {
      for (const [target, id, type] of ui.listeners) {
        try { await target.removeEventListener(type || "click", id); } catch (e) { recordPluginError(e); }
      }
      ui.listeners = [];
      if (ui.root) { try { await ui.root.remove(); } catch (e) { recordPluginError(e); } }
      ui.root = null;
    };
    const node = async (tag, text, style) => {
      const n = await ui.doc.createElement(tag);
      if (text != null) await n.setTextContent(String(text));
      if (style) await n.setStyleAttribute(style);
      return n;
    };
    const add = async (parent, tag, text, style) => { const n = await node(tag, text, style); await parent.appendChild(n); return n; };
    const click = async (n, fn) => { ui.listeners.push([n, await n.addEventListener("click", safe(fn)), "click"]); };
    const on = async (n, type, fn) => { ui.listeners.push([n, await n.addEventListener(type, safe(fn)), type]); };
    // where the HUD sits: moved by dragging its chip, kept on this device as
    // the offset from where it starts, always inside the screen
    const POS_KEY = "ac2_hud_pos_v1";
    // the UI v3 light and dark palettes, so the HUD matches the theme
    // chosen in settings
    const hudPal = () => (uiTheme === "dark"
      ? { panel: "#1D2128", soft: "#282E38", line: "#3B4350", ink: "#E8EBF1", ink2: "#B4BCC9", mute: "#929BAB", acc: "#A3BDD6", accbg: "#2A3645", acctx: "#D3E1EE", warn: "#E0AB7B", warnbg: "#2D241D", warnln: "#5E4730", bad: "#EB9C9C", badbg: "#33201F", badln: "#6D3A3A", badbtn: "#A94A4A", shadow: "0 8px 24px rgba(0,0,0,.42)" }
      : { panel: "#FFFFFF", soft: "#EEF4F1", line: "#CFDBD6", ink: "#15211E", ink2: "#475752", mute: "#5B6B65", acc: "#08705F", accbg: "#DFF2EC", acctx: "#0A4A41", warn: "#AD3F0B", warnbg: "#FDF0E8", warnln: "#EFCDB6", bad: "#B3261E", badbg: "#FDECEB", badln: "#EFBDB8", badbtn: "#B3261E", shadow: "0 8px 24px rgba(21,33,30,.18)" });
    let pal = hudPal();
    const wrapBottom = (p) => "clamp(12px,calc(62px + env(safe-area-inset-bottom,0px) - " + (p ? p.dy : 0) + "px),calc(100vh - 80px))";
    const wrapStyle = (p) => "position:fixed;right:clamp(12px,calc(12px - " + (p ? p.dx : 0) + "px),calc(100vw - min(280px,calc(100vw - 24px))));bottom:" + wrapBottom(p) + ";z-index:1000;width:min(276px,calc(100vw - 24px));display:flex;flex-direction:column;align-items:flex-end;pointer-events:none;font:13px/1.55 system-ui,'IBM Plex Sans KR',sans-serif;color:" + pal.ink + ";box-sizing:border-box";
    const keepPos = async () => { try { if (store) await store.setItem(POS_KEY, ui.pos); } catch (e) { recordPluginError(e); } };
    const BTN = () => "font:inherit;color:" + pal.ink2 + ";background:transparent;border:1px solid " + pal.line + ";border-radius:10px;min-height:34px;padding:0 6px;cursor:pointer";
    const QUIET = () => "font:inherit;font-size:12px;color:" + pal.mute + ";background:transparent;border:0;padding:6px 0;cursor:pointer";
    const cacheGuardOf = () => cacheGuardFor(ui.chat);
    const CACHE_TONE = () => ({ acc: pal.acc, warn: pal.warn, bad: pal.bad, gray: pal.mute });
    const CARD = () => "background:" + pal.soft + ";border:1px solid " + pal.line + ";border-radius:9px;padding:8px 10px;display:flex;flex-direction:column;gap:4px";
    const drawCache = async (panel, showMonitor) => {
      const cg = cacheGuardOf();
      const tones = CACHE_TONE();
      if (cg) {
        const t = cacheGuardText(cg);
        const c = tones[t.tone] || tones.gray;
        const card = await add(panel, "div", null, CARD());
        await add(card, "div", CACHE_ESTIMATE_TITLE, "color:" + pal.mute + ";font-size:11px");
        const row = await add(card, "div", null, "display:flex;flex-wrap:wrap;gap:6px;align-items:center");
        await add(row, "span", t.label, "font-weight:600;border-radius:999px;padding:1px 8px;color:" + c + ";background:" + c + "22");
        if (t.bypass) await add(row, "span", "TTL 우회", "border-radius:4px;padding:1px 8px;color:" + pal.acctx + ";background:" + pal.accbg);
        if (t.detail) await add(row, "span", t.detail, "color:" + pal.mute);
        for (const r of t.reasons) await add(card, "div", r, "color:" + pal.ink2);
        const cost = showMonitor ? cacheCostText(cg.cache_cost) : [];
        if (cost.length) await add(card, "div", CACHE_COST_TITLE, "color:" + pal.mute + ";font-size:11px");
        for (const l of cost) await add(card, "div", l, "color:" + pal.ink2);
      }
      if (!showMonitor || !cacheMon.on) return;
      const s = cacheMonSummary();
      const box = await add(panel, "div", null, CARD());
      await add(box, "div", CACHE_MEASURE_TITLE, "color:" + pal.mute + ";font-size:11px");
      const head = await add(box, "div", null, "display:flex;gap:6px;align-items:center");
      await add(head, "div", s.latest, "flex:1;font-weight:600");
      const scan = await add(head, "button", "실측 스캔", BTN() + ";min-height:24px;padding:0 8px");
      await click(scan, async () => { await scanFetchLogs(false); });
      for (const l of s.lines.slice(1)) await add(box, "div", l, "color:" + pal.mute);
      if (s.bar.length) {
        const bar = await add(box, "div", null, "display:flex;gap:2px;height:8px");
        for (const p of s.bar) await add(bar, "span", null, "flex:1;border-radius:2px;background:" + cacheBarColor(p));
      }
      if (s.alert) await add(box, "div", s.alert, "border-radius:8px;padding:6px 10px;background:" + pal.badbg + ";border:1px solid " + pal.badln + ";color:" + pal.bad);
    };
    const draw = async () => {
      if (!ui.themeLoaded) {
        ui.themeLoaded = true;
        try { await loadTheme(); } catch (e) { recordPluginError(e); }
      }
      pal = hudPal();
      const v = ui.view;
      const enabled = !!(v && v.settings && v.settings.enabled);
      const link = (!v || enabled) && ui.links[ui.chat] || null;
      const readFail = enabled && ui.readFail && ui.readFail.chat === ui.chat ? ui.readFail : null;
      const turns = (enabled && v.turns) || [];
      const failures = (enabled && v.failures) || [];
      const guard = enabled ? cacheGuardOf() : null;
      // the warning switched off: the estimate stays under 처리 과정 보기, but
      // neither names the state nor brings a hidden HUD back
      const warnGuard = guard && v.settings.cache_warnings !== false ? guard : null;
      // a 1.x backend: one calm line until it is updated, unless the HUD was
      // read as turned off before
      const old = v && !enabled ? null : ui.legacy;
      const state = old ? { kind: "legacy", tone: "warn", text: "백엔드 업데이트 필요", title: "백엔드 업데이트 필요", version: old.version } : hudState(v, link, readFail, ui.chip, warnGuard);
      if (state.kind !== "cache") ui.muteError = "";
      const actionable = ["bad", "warn"].includes(state.tone)
        ? JSON.stringify([ui.chat, state.kind, state.failed?.map((f) => [f.turn, f.state, f.attempt]), link, readFail, warnGuard?.verdict]) : "";
      if (actionable && actionable !== ui.actionable) { ui.dismissed = false; ui.raw = false; }
      ui.actionable = actionable;
      const hidden = ui.stopped || unloaded || settingsShown || ui.dismissed || ui.denied || !(old || turns.length || failures.length || link || readFail || (enabled && (warnGuard || cacheMon.on || ["no_critic", "embedding_failed", "given_up"].includes(ui.chip))));
      const narrow = typeof window !== "undefined" && window.innerWidth >= 100 && window.innerWidth < 1120;
      const open = ui.open == null ? !(v && v.settings && v.settings.compact) && !narrow : ui.open;
      // Keep the root and its listeners when the visible content has not changed.
      const shown = JSON.stringify([ui.chat, uiTheme, open, state, ui.steps, ui.raw, ui.noticesMore, open ? v : null, open ? link : null, open ? readFail : null, open && (hudCacheWarning(warnGuard) || ui.steps) ? guard : null, open && ui.steps ? ui.timing : null, open && ui.steps && cacheMon.on ? cacheMonSummary() : null, ui.muting, ui.muteError], (k, x) => k === "elapsed_ms" || k === "total_ms" ? undefined : x);
      if (!hidden && ui.root && ui.body && shown === ui.shown) {
        if (open && ui.steps) {
          const timings = ((ui.timing && ui.timing.stages) || []).map((stage) => hudStageTime(stage.elapsed_ms));
          const titles = turns.flatMap((t) => hudLines(t).map((l) => l[1]));
          const values = timings.concat(titles);
          for (const [i, entry] of ui.timeNodes.entries()) {
            if (entry.text !== values[i]) { await entry.node.setTextContent(values[i]); entry.text = values[i]; }
          }
        }
        // Appending a mounted root again moves it, and a mobile browser then
        // scrolls the open panel back to its top: only when the page took it out.
        let attached = null;
        if (typeof ui.root.getParent === "function") {
          try { attached = !!(await ui.root.getParent()); } catch (_) { /* asked by its tag below */ }
        }
        if (attached === null && ui.hudTag) {
          const from = typeof ui.body.querySelector === "function" ? ui.body : ui.doc;
          try { attached = !!(await from.querySelector('[x-ac2-hud="' + ui.hudTag + '"]')); } catch (_) { /* unknown: put it back */ }
        }
        if (!attached) await ui.body.appendChild(ui.root);
        return;
      }
      await remove();
      ui.shown = null;
      if (hidden) return;
      if (!ui.doc) {
        try { ui.doc = await api.getRootDocument(); } catch (_) { ui.denied = true; return; }
        if (!ui.doc) { ui.denied = true; return; }
      }
      if (ui.stopped || unloaded || settingsShown) return;
      const body = await ui.doc.querySelector("body");
      if (!body) return;
      const at = (ui.drag && ui.drag.at) || ui.pos;
      const wrap = await node("section", null, wrapStyle(at));
      ui.root = wrap;
      // the host allows only x- attributes; one tag per root, so a root whose
      // removal failed is not taken for this one
      ui.hudTag = "";
      if (typeof wrap.setAttribute === "function") {
        const tag = BOOT_ID + "-" + (++ui.hudSeq);
        try { await wrap.setAttribute("x-ac2-hud", tag); ui.hudTag = tag; } catch (e) { recordPluginError(e); }
      }
      ui.timeNodes = [];
      const loud = state.tone === "bad" || state.tone === "warn";
      const color = state.tone === "bad" ? pal.bad : state.tone === "warn" || state.tone === "run" ? pal.warn : state.tone === "gray" ? pal.mute : pal.acc;
      const border = state.tone === "bad" ? pal.badln : state.tone === "warn" ? pal.warnln : pal.line;
      const dot = (parent, hollow = false) => add(parent, "span", null, "display:inline-block;width:8px;height:8px;flex:none;border-radius:50%;box-sizing:border-box;border:1px solid " + color + ";background:" + (hollow ? "transparent" : color));
      const go = async (tab, sub) => {
        settingsTab = tab;
        if (sub) { settingsSection = settingsSectionMob = sub; settingsAsked = true; }
        await openSettings();
      };
      const expand = async () => { ui.open = true; await render(); };
      const retry = async (f, parent) => {
        const chat = ui.chat;
        const r = await bridge("/v2/runtime/retry", { method: "POST", body: JSON.stringify({ chat_id: chat, turn: f.turn }) });
        if (!r.ok) return add(parent, "div", errText(r), "color:" + pal.bad);
        if (ui.chat === chat) { ui.view = r.json; await render(); poll(); }
      };
      const button = async (parent, label, fn, style) => {
        const b = await add(parent, "button", label, style || BTN());
        await click(b, fn);
        return b;
      };
      const reconnect = () => go("system", "link");
      const models = () => go("models", "models");
      const seeMem = ["넣은 기억 보기", () => go("home")];
      const fix = ["답이 이상했나요?", () => go("fix")];
      // off only once the backend has saved it; until then, and when it could
      // not, the warning stays. The setting is every chat's; a failure is told
      // only where it was pressed, while that chat is still shown
      const muteCache = async () => {
        if (ui.muting) return;
        const startChat = ui.chat, startGen = ui.chatGen;
        ui.muting = true; ui.muteError = "";
        let saved = null;
        try {
          await render();
          saved = (await hudPost({ cache_warnings: false })).saved;
          if (saved.ok) {
            ui.muteError = "";
            if (ui.view) ui.view = { ...ui.view, settings: { ...ui.view.settings, ...hudSaved } };
          } else if (ui.chat === startChat && ui.chatGen === startGen) ui.muteError = errText(saved);
        } finally {
          ui.muting = false;
          await render();
        }
        if (saved && saved.ok) poll(); // an answer asked for before the save may still arrive
      };
      const first = state.failed && state.failed[0];
      let actions = [seeMem, fix], inline = null;
      if (state.kind === "legacy") {
        actions = [["업데이트 열기", () => go("home")]];
        inline = ["열기", actions[0][1]];
      } else if (state.kind === "link" || state.kind === "read") {
        actions =[["다시 연결", reconnect], ["연결 설정", reconnect]];
        inline = actions[0];
      } else if (state.kind === "failure") {
        actions = first && first.retry ? [["지금 다시", () => retry(first, wrap)], ["모델 바꾸기", models]] : [["모델 바꾸기", models], seeMem];
        inline = first && first.retry ? [first.state === "retry_waiting" ? "지금" : "다시", actions[0][1]] : actions[0];
      } else if (state.kind === "model") {
        actions = [["모델 정하기", models], seeMem];
        inline = ["정하기", models];
      } else if (state.kind === "embedding") {
        actions = [["모델 보기", models], seeMem];
        inline = ["왜요?", expand];
      } else if (state.kind === "cache") {
        actions = [["자리 바꾸기", () => go("budget", "amount")], [ui.muting ? "끄는 중…" : "경고 끄기", muteCache]];
        inline = ["왜요?", expand];
      }
      let grip;
      if (!open) {
        const pill = await add(wrap, "div", null, "display:flex;align-items:center;min-height:34px;max-width:100%;box-sizing:border-box;border:1px solid " + border + ";border-radius:999px;background:" + (state.tone === "bad" ? pal.badbg : state.tone === "warn" ? pal.warnbg : pal.panel) + ";box-shadow:" + (loud ? pal.shadow : "0 2px 8px rgba(0,0,0,.14)") + ";pointer-events:auto");
        grip = await add(pill, "button", null, "display:flex;align-items:center;gap:7px;min-width:0;min-height:34px;padding:0 10px;border:0;background:transparent;color:" + pal.ink + ";font:inherit;font-weight:600;cursor:grab;touch-action:none");
        await dot(grip, state.tone === "gray");
        await add(grip, "span", state.text);
        await click(grip, async () => { if (ui.dragged) { ui.dragged = false; return; } await expand(); });
        if (inline) await button(pill, inline[0], inline[1], BTN() + ";min-height:26px;border-radius:999px;margin:0 4px;white-space:nowrap;flex:none" + (state.tone === "bad" ? ";background:" + pal.badbtn + ";color:#fff;border:0" : ""));
      } else {
        const panel = await add(wrap, "div", null, "width:100%;box-sizing:border-box;max-height:max(60px,calc(100vh - " + wrapBottom(at) + " - 12px));overflow:auto;background:" + pal.panel + ";color:" + pal.ink + ";border:1px solid " + border + ";border-radius:16px;padding:13px 15px 8px;display:flex;flex-direction:column;gap:8px;box-shadow:" + pal.shadow + ";pointer-events:auto;overflow-wrap:anywhere;word-break:keep-all");
        const head = await add(panel, "div", null, "display:flex;align-items:flex-start;gap:8px");
        grip = await add(head, "div", null, "flex:1;display:flex;align-items:center;gap:7px;font-size:14.5px;font-weight:700;line-height:1.45;cursor:grab;touch-action:none;user-select:none");
        if (loud) await dot(grip);
        await add(grip, "span", state.title);
        await button(head, "접기", async () => { ui.open = false; await render(); }, QUIET() + ";white-space:nowrap");
        if (state.kind === "legacy") {
          await add(panel, "div", "백엔드 " + state.version + " → " + PLUGIN_VERSION, "font-weight:600");
          await add(panel, "div", "플러그인이 백엔드보다 새 버전이에요. 기존 기억과 설정은 그대로 남아 있어요.", "color:" + pal.ink2);
        } else if (link || readFail) {
          const f = link || readFail;
          await add(panel, "div", (link ? "AC2 연결 실패, " : "") + (HUD_LINK[f.kind] || f.kind || "") + (f.status ? ", " + f.status : "") + ", " + clock(f.at), "color:" + pal.ink2);
          await add(panel, "div", link ? (link.aux ? "보조 요청(번역 등)이라 기억과는 상관없어요." : "이 요청은 기억 없이 보냈어요.") : "아래는 마지막으로 읽은 상태예요.", "color:" + pal.ink2);
        } else if (state.kind === "failure") {
          for (const f of state.failed.slice(0, 3)) {
            const tries = f.attempts && f.attempt > 0 ? f.attempts + "번 중 " + f.attempt + "번째 실패" : "";
            const again = f.next_at ? "다음 시도 " + clock(f.next_at) : f.state === "retry_waiting" ? "곧 다시 시도" : "자동 재시도 끝";
            const row = await add(panel, "div", null, "color:" + pal.ink2);
            await add(row, "div", hudTurnLabel(f) + ", " + [tries, again].filter(Boolean).join(", "));
            if (f !== first && f.retry) await button(row, "지금 다시", () => retry(f, row));
          }
          if (state.failed.length > 3) await add(panel, "div", "그 밖에 " + (state.failed.length - 3) + "턴도 기억을 못 했어요", "color:" + pal.mute);
          await add(panel, "div", "대화는 이어지고, 이 턴의 기억만 비어 있어요.", "color:" + pal.ink2);
        } else if (state.kind === "model") {
          await add(panel, "div", "모델을 정하면 그때부터 기억을 만들어요.", "color:" + pal.ink2);
        } else if (state.kind === "embedding") {
          await add(panel, "div", "임베딩 모델이 답하지 않아 오래된 기억이 빠졌을 수 있어요.", "color:" + pal.ink2);
        } else if (state.kind === "skip") {
          await add(panel, "div", "‘사용 안 함’으로 꺼 둔 턴이라 기억을 만들지 않아요.", "color:" + pal.ink2);
        } else if (state.kind === "cache") {
          await add(panel, "div", "캐시 지점이 바뀌면 입력 요금이 늘 수 있어요.", "color:" + pal.ink2);
        } else {
          const rows = await add(panel, "div", null, "display:grid;grid-template-columns:auto 1fr;gap:5px 8px;align-items:center");
          for (const t of turns.slice().reverse()) {
            const g = hudStage(t, "generation");
            const text = g.state === "done" ? "새 기억 " + (g.count || 0) + "개를 남겼어요"
              : g.state === "running" ? "지금 기억하고 있어요"
              : g.state === "off" ? "이 턴은 기억 안 함"
              : hudStage(t, "confirmed").state === "done" ? "곧 기억할게요"
              : hudStage(t, "response_saved").state === "done" ? "다음 말을 보내면 기억해요"
              : state.kind === "choose" ? "기억을 고르는 중이에요" : "답을 기다리고 있어요";
            await add(rows, "span", hudTurnLabel(t), "color:" + pal.mute + ";font-variant-numeric:tabular-nums");
            await add(rows, "span", text);
          }
        }
        if (hudCacheWarning(warnGuard) || ui.steps) await drawCache(panel, ui.steps);
        if (ui.muteError) await add(panel, "div", "경고를 끄지 못했어요. " + ui.muteError, "color:" + pal.bad);
        const acts = await add(panel, "div", null, "display:flex;gap:7px");
        for (const [i, [label, handler]] of actions.entries()) {
          await button(acts, label, handler, BTN() + ";flex:1;min-width:0;font-weight:600" + (!i ? ";border:0;background:" + (state.tone === "bad" ? pal.badbtn : pal.accbg) + ";color:" + (state.tone === "bad" ? "#fff" : pal.acctx) : "")
            // the host's elements have no disabled: a press meanwhile is passed over
            + (ui.muting && handler === muteCache ? ";opacity:.55;cursor:default" : ""));
        }
        if (ui.raw && state.failed) {
          const raw = await add(panel, "div", null, CARD() + ";font-family:ui-monospace,monospace;font-size:11px;word-break:break-word");
          for (const f of state.failed) await add(raw, "div", hudTurnLabel(f) + ": " + (f.detail || "기록된 오류 없음"));
        }
        if (ui.steps) {
          const grid = await add(panel, "div", null, "display:grid;grid-template-columns:1fr auto;gap:3px 9px;border-top:1px solid " + pal.line + ";padding-top:8px;font-size:12px");
          for (const stage of (ui.timing && ui.timing.stages) || []) {
            await add(grid, "span", HUD_TIMING_TEXT[stage.key] || stage.key, "color:" + pal.ink2);
            const text = hudStageTime(stage.elapsed_ms);
            ui.timeNodes.push({ node: await add(grid, "span", text, "font-variant-numeric:tabular-nums;text-align:right"), text });
          }
          for (const t of turns) {
            await add(grid, "div", hudTurnLabel(t), "grid-column:1/-1;font-weight:600;color:" + pal.mute);
            for (const [mark, title, detail] of hudLines(t)) {
              ui.timeNodes.push({ node: await add(grid, "div", title), text: title });
              await add(grid, "span", mark, "text-align:right;color:" + pal.acc);
              if (detail && mark !== "fail") await add(grid, "div", detail, "grid-column:1/-1;color:" + pal.mute);
            }
          }
          for (const f of failures.filter((f) => f.state === "waiting" || f.state === "running")) await add(grid, "div", hudTurnLabel(f) + (f.state === "running" ? " 다시 시도 중" : " 다시 시도 요청함"), "grid-column:1/-1;color:" + pal.ink2);
          const notices = (v && v.notices) || [];
          for (const n of ui.noticesMore ? notices : notices.slice(0, 2)) {
            const label = n.turn === 0 ? "0턴" : n.display_turn === 0 ? "삭제된 턴" : hudTurnLabel(n);
            await add(panel, "div", label + ", " + (HUD_NOTICE[n.kind] || n.kind), "color:" + pal.mute + ";font-size:12px");
          }
          if (notices.length > 2) await button(panel, ui.noticesMore ? "알림 접기" : "이전 알림 " + (notices.length - 2) + "건 더 보기", async () => { ui.noticesMore = !ui.noticesMore; await render(); }, QUIET());
        }
        const foot = await add(panel, "div", null, "display:flex;align-items:center;gap:8px;justify-content:space-between");
        if (state.kind === "failure") await button(foot, ui.raw ? "오류 내용 접기" : "오류 내용 보기", async () => { ui.raw = !ui.raw; await render(); }, QUIET());
        if (state.kind !== "legacy") await button(foot, ui.steps ? "처리 과정 접기" : "처리 과정 보기", async () => { ui.steps = !ui.steps; await render(); }, QUIET());
        if (state.kind === "cache") await button(foot, "자세한 기록", () => go("record"), QUIET() + ";white-space:nowrap");
        await button(foot, "숨기기", async () => { ui.dismissed = true; await render(); }, QUIET());
      }
      // A drag starts only on the pill or card heading, never on action buttons.
      await on(grip, "pointerdown", (e) => { ui.dragged = false; ui.drag = { x: e.clientX, y: e.clientY, from: ui.pos || { dx: 0, dy: 0 }, at: null }; });
      await on(body, "pointermove", async (e) => {
        const d = ui.drag;
        if (!d || (!d.at && Math.abs(e.clientX - d.x) + Math.abs(e.clientY - d.y) < 6)) return;
        d.at = { dx: d.from.dx + e.clientX - d.x, dy: d.from.dy + e.clientY - d.y };
        await wrap.setStyleAttribute(wrapStyle(d.at));
      });
      const drop = async () => {
        const d = ui.drag;
        ui.drag = null;
        if (!d || !d.at) return;
        ui.pos = d.at; ui.dragged = true;
        await keepPos();
        ui.shown = null; await render();
      };
      await on(body, "pointerup", drop);
      await on(body, "pointercancel", drop);
      if (ui.stopped || unloaded || settingsShown) { await remove(); return; }
      await body.appendChild(wrap);
      ui.body = body;
      ui.shown = shown;
    };
    const render = () => { ui.serial = ui.serial.then(draw).catch((e) => { recordPluginError(e); console.warn("[AC2] HUD draw", e); }); return ui.serial; };
    runtimeHUD = async (chat, r, legacy, staleHudSettings) => {
      if (ui.stopped || unloaded || chat !== ui.chat) return;
      ui.legacy = legacy || null;
      if (legacy) ui.readFail = null;
      else if (r.ok) {
        // settings saved while this view was on its way are newer than its own
        ui.view = staleHudSettings && hudSaved && r.json.hud ? { ...r.json.hud, settings: { ...r.json.hud.settings, ...hudSaved } } : r.json.hud;
        ui.chip = r.json.status?.chip;
        ui.timing = r.json.delivery_timing;
        ui.readFail = null;
      } else {
        const was = ui.readFail;
        if (!was || was.chat !== chat || was.kind !== r.kind || was.status !== r.status) ui.readFail = { chat, kind: r.kind, status: r.status, at: new Date().toISOString() };
      }
      await render();
    };
    // PocketRisu keeps only its last 20 requests, this plugin's own among
    // them: while the main answer is on its way the status is asked less
    // often. A closed HUD is still asked for: its chip shows the same state
    runtimeDelay = () => {
      const last = ui.view;
      if (ui.stopped || !settingsShown && ui.denied) return null;
      return last && last.settings && last.settings.enabled && (last.active || flushing) ? (cacheMon.host === "PocketRisu" && Date.now() < cacheMon.quietUntil ? 8000 : 2000) : null;
    };
    const poll = safe(async () => {
      if (ui.stopped || unloaded || !ui.chat) return;
      if (chipTimer) { clearTimeout(chipTimer); chipTimer = null; }
      await pollChip();
    });
    // Only the open chat can take ownership of the HUD. Late hooks still
    // record their own chat's observations and cache estimate.
    hudSee = safe(async (id, fromOutput = false) => {
      if (id === null || id === undefined || id === "") return;
      const chat = String(id);
      const lookupSeq = ++ui.lookupSeq;
      // A background lookup leaves the last successful claim intact. The
      // newest lookup's observed open chat also outranks an older lookup that
      // resolves late with a chat the user has already left.
      const cur = await currentChatId();
      if (ui.stopped || unloaded) return;
      if (cur && lookupSeq >= ui.seenSeq) { ui.seenSeq = lookupSeq; ui.seenChat = String(cur); }
      if (cur !== chat || lookupSeq < ui.claimSeq || (lookupSeq < ui.seenSeq && ui.seenChat && ui.seenChat !== chat)) return;
      ui.claimSeq = lookupSeq;
      const epoch = ++ui.epoch;
      const switched = ui.chat !== chat;
      ui.chat = runtimeChat = chat;
      if (switched) {
        ui.chatGen++;
        ui.view = null; ui.readFail = null; ui.timing = null; ui.chip = null; ui.noticesMore = false; ui.raw = false; ui.muteError = "";
        if (cacheMon.listeners.size) cacheMonChanged();
        await render();
      }
      if (epoch !== ui.epoch) return;
      if (!fromOutput || switched) await poll();
    });
    // the settings' light/dark switch redraws the HUD in the new theme
    hudThemeSync = safe(async () => { ui.themeLoaded = true; await render(); });
    hudPlaceReset = async () => { ui.pos = null; await keepPos(); ui.shown = null; await render(); };
    (async () => {
      try { const p = store && await store.getItem(POS_KEY); if (p && Number.isFinite(p.dx) && Number.isFinite(p.dy)) { ui.pos = p; ui.shown = null; await render(); } } catch (e) { recordPluginError(e); }
    })();
    hudSettingsVisible = safe(async () => { await render(); });
    hudSettingsChanged = safe(async () => { ui.open = null; ui.denied = false; ui.dismissed = false; ui.shown = null; await poll(); });
    // a memory request that did not reach the backend is shown until one does
    // aux: the request was not the main model's (translation and the like);
    // the backend gives those no memory, but it cannot say so when it was not
    // reached, so the host's own request type tells it
    hudLink = safe(async (id, res, aux) => {
      if (id === null || id === undefined || id === "") return;
      // an auxiliary request the backend passed over says nothing of the
      // memory request; each chat keeps its own
      if (res && res.ok && res.json && res.json.skipped) return;
      const chat = String(id);
      if (res && res.ok) delete ui.links[chat];
      else if (!ui.links[chat] || !aux) { ui.links[chat] = { chat, aux, kind: res && res.kind, status: res && res.status, at: new Date().toISOString() }; }
      await render();
    });
    // a new cache guard for this chat, or the monitor's numbers changed
    hudCache = safe(async (id) => {
      if (id !== undefined && id !== null && id !== "" && String(id) !== ui.chat) return;
      await render();
    });
    cleanups.push(async () => {
      ui.stopped = true; ui.epoch++; cancel(); runtimeHUD = null; runtimeDelay = () => null;
      hudSee = () => {}; hudSettingsChanged = () => {}; hudLink = () => {}; hudPlaceReset = async () => {}; hudCache = () => {}; hudSettingsVisible = () => {};
      await ui.serial; await remove();
    });
  }

  // ---- UI v3 (2.0): the home, the quick fixes and what they share ----
  // a hold in everyday words (Go's pin and mute)
  const CALM_HOLD_DONE = { pin: "다음 답부터 늘 넣을게요.", mute: "다음 답부터 넣지 않을게요.", "": "다음 답부터 평소처럼 골라요." };
  const KIND_DOT = { event: "blu", fact: "", view: "warn" };
  // one line at the bottom for what was just done, with its way back; a newer
  // one takes its place. actions: [label, run] pairs; 닫기 is always there
  let toastNode = null, toastTimer = null;
  const toastClear = () => {
    if (toastTimer) clearTimeout(toastTimer);
    if (toastNode) toastNode.remove();
    toastTimer = toastNode = null;
  };
  function toast(text, actions, ms) {
    toastClear();
    const node = el("div", { class: "ac2-v3-toast", role: "status" }, el("span", {}, text),
      ...(actions || []).map(([label, run]) => el("button", { type: "button", on: { click: () => { toastClear(); run(); } } }, label)),
      el("button", { type: "button", on: { click: () => toastClear() } }, "닫기"));
    toastNode = node;
    document.body.append(node);
    toastTimer = setTimeout(() => { if (toastNode === node) toastClear(); }, ms || 9000);
  }
  // a popover under the button that opened it (a sheet from the bottom on a
  // narrow screen): one at a time, closed by a press outside, Escape, or the
  // same button again. fill(box) puts its content in. onClose(dismissed) runs
  // after it is closed, however that came about; dismissed: put away with
  // nothing chosen, so the focus may go back to what opened it.
  let popShown = null;
  const popClose = (dismissed) => {
    const p = popShown;
    popShown = null;
    if (!p) return;
    p.bg.remove();
    p.box.remove();
    if (p.anchor.hasAttribute("aria-haspopup")) p.anchor.setAttribute("aria-expanded", "false");
    if (p.onClose) p.onClose(dismissed === true);
  };
  function popOpen(anchor, label, fill, onClose) {
    const again = popShown && popShown.anchor === anchor;
    popClose();
    if (again) return null;
    const bg = el("div", { class: "ac2-sheet-bg", on: { click: () => popClose(true) } });
    const box = el("div", { class: "ac2-pop", role: "dialog", "aria-label": label, tabindex: "-1" });
    box.addEventListener("keydown", (e) => {
      if (e.key !== "Escape") return;
      e.stopPropagation();
      popClose(true);
      if (!onClose) { try { anchor.focus(); } catch (_) {} }
    });
    // under the button, kept inside the window (a narrow screen's sheet ignores both)
    try {
      const r = anchor.getBoundingClientRect(), wide = (typeof window !== "undefined" && window.innerWidth) || 360;
      const left = Math.round(Math.max(8, Math.min(r.left, wide - Math.min(360, wide - 16) - 8)));
      box.setAttribute("style", "left:" + left + "px;top:" + Math.round(r.bottom + 6) + "px");
    } catch (_) { /* placed by the style sheet alone */ }
    popShown = { bg, box, anchor, onClose };
    // only a button that says it opens a popover (not 설정 on the bottom bar)
    if (anchor.hasAttribute("aria-haspopup")) anchor.setAttribute("aria-expanded", "true");
    document.body.append(bg, box);
    fill(box);
    try { box.focus(); } catch (_) {}
    return box;
  }
  // a popover's first line: what it is (head.label, which may be written again) and its close button
  const popHead = (text) => {
    const label = el("span", {}, text);
    const head = el("div", { class: "ac2-pop-head" }, label,
      el("button", { type: "button", class: "ac2-v3-icon", "aria-label": "닫기", title: "닫기", on: { click: () => popClose(true) } }, iconSvg("close")));
    head.label = label;
    return head;
  };

  // One memory as a calm row: its text (two lines until opened), what it is
  // about, and under it the actions asked for (opts.acts: edit, pin, mute,
  // delete, aware). opts.quick puts one of them on the row itself, opts.home
  // adds 홈으로 to what a change says. A memory read from the parent chat is
  // read only. A secret's text is not put on the page while the veil is on,
  // until this row is asked to show it.
  const openFact = (m) => m.kind === "fact" && ["의무", "질문\u00b7위험", "공동 목표"].includes(m.mode || "") && !m.standing && !["fulfilled", "resolved", "cancelled", "missed", "impossible", "refused"].includes(m.status || "");
  function calmRow(chatId, m, opts) {
    opts = opts || {};
    const acts = opts.acts || ["edit", "pin", "mute", "delete"];
    const readOnly = !!(m.inherited || m.past);
    const secret = memorySecret(m);
    const item = el("div", { class: "ac2-v3-row", "data-memory-id": String(m.id) });
    const slot = el("div", { class: "ac2-v3-rowslot" });
    const note = msgBox();
    let open = false, shown = !(secret && graphMask), gone = false;
    const say = (text, ok) => { slot.replaceChildren(note.node); note.show(text, ok); };
    const homeAct = opts.home ? [["홈으로", () => screenGo && screenGo("home")]] : [];
    const detailPath = () => "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1";
    const write = async (path, req) => {
      try { return await oneWrite(() => bridge(path, { method: "POST", body: JSON.stringify(req) }), null, item); } catch (_) { return { ok: false, kind: "failed" }; }
    };
    // a row no longer on the page: the views shown now are read again
    // (opts.onChange: told what changed, for another row of the same memory)
    const settle = async () => {
      if (!item.isConnected) return refreshShown();
      draw();
      if (opts.onChange) opts.onChange(m, false);
      return undefined;
    };
    const goneNote = (text) => { gone = true; item.replaceChildren(el("div", { class: "ac2-help", style: "padding:10px 4px" }, text)); };
    const holdIt = async (hold, undo) => {
      if (writing) { if (item.isConnected) busyHere(slot); else toast(BUSY_TEXT); return; }
      const was = m.hold || "";
      if (!slot.querySelector(".ac2-editing")) slot.replaceChildren();
      const r = await write("/v2/memories/hold", { chat_id: chatId, id: m.id, hold });
      if (!r.ok) { if (item.isConnected) say(errText(r), false); return; }
      m.hold = hold;
      await settle();
      toast(undo ? "되돌렸어요." : CALM_HOLD_DONE[hold], undo ? [] : [["되돌리기", () => holdIt(was, true)], ...homeAct]);
    };
    const restore = async (text) => {
      if (writing) return toast(BUSY_TEXT);
      const r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, body: text });
      if (!r.ok) return toast("되돌리지 못했어요. " + errText(r));
      m.body = String(text).trim();
      await settle();
      return toast("되돌렸어요.");
    };
    const setStatus = async (status, undo) => {
      if (writing) return toast(BUSY_TEXT);
      const prev = m.status;
      const r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, patch: { status } });
      if (!r.ok) return say(errText(r), false);
      m.status = status;
      await settle();
      return toast(undo ? "되돌렸어요." : "끝난 일로 표시했어요. 다음 답부터 지난 일로 다뤄요.", undo ? [] : [["되돌리기", () => setStatus(prev || "active", true)], ...homeAct]);
    };
    const edit = () => {
      if (busyHere(slot)) return;
      const text = el("textarea", { class: "ac2-area ac2-wide ac2-v3-edit", rows: "3", "aria-label": "기억 내용" });
      text.value = m.body || "";
      // what the editor showed: only a change from it is sent, and the
      // unsaved-edit question compares with it (calmDirty)
      text.bodyWas = text.value;
      let sent = false, mine = false;
      const tell = msgBox();
      // the stored body, unless the user already typed
      if (m.turn_id) (async () => {
        const d = await bridge(detailPath(), { method: "GET" });
        const raw = d.ok && d.json ? d.json.memory : null;
        if (raw && typeof raw.body === "string" && !sent && text.value === text.bodyWas) text.value = text.bodyWas = m.body = raw.body;
      })().catch(recordPluginError);
      const save = async () => {
        if (writing) return tell.show(mine ? "앞의 저장이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
        tell.clear();
        if (text.value === text.bodyWas) return slot.replaceChildren(); // nothing changed
        const before = text.bodyWas, next = text.value;
        sent = mine = true;
        text.sending = next;
        let r;
        try { r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, body: next }); } finally { mine = false; text.sending = null; }
        if (!r.ok) return tell.show(errText(r), false);
        m.body = next.trim();
        text.bodyWas = next;
        slot.replaceChildren();
        await settle();
        return toast("고쳤어요. 다음 답부터 고친 내용을 넣어요.", [["되돌리기", () => restore(before)], ...homeAct]);
      };
      slot.replaceChildren(el("div", { class: "ac2-panel ac2-editing" }, el("div", { class: "ac2-help" }, "기억 내용"), text,
        el("div", { class: "ac2-help" }, "저장하면 다음 답부터 고친 내용이 들어가요. 다른 칸은 기억 화면에서 고칠 수 있어요."), tell.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? tell.show("저장이 끝난 뒤 닫을 수 있어요.", false) : slot.replaceChildren()) } }, "취소"))));
      try { text.focus(); } catch (_) {}
    };
    const remove = () => askHere(slot, "이 기억을 지울까요? 되돌릴 수 없어요. 다음 답부터 넣지 않고, 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 이 턴의 마지막 기억이면 그 턴은 다시 만들어요.", "지우기", async () => {
      const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id }) });
      if (!r.ok) return r;
      const remade = (r.json && r.json.remade) || [];
      if (!item.isConnected) await refreshShown();
      else {
        goneNote(remade.length ? remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요." : "지웠어요.");
        if (opts.onChange) opts.onChange(m, true);
      }
      return r;
    });
    // who knows it, per person (Go's awareness_edit), changed in place
    const aware = async () => {
      slot.replaceChildren(el("div", { class: "ac2-help" }, "읽는 중..."));
      const unavailable = "이 기억은 여기서 누가 아는지 정할 수 없어요. 기억 화면에서 열어 주세요.";
      if (m.past) return say(unavailable, false); // its turn is another chat's
      if (!m.turn_id) {
        const r = await bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&turn=" + (m.turn || 0) + "&limit=100", { method: "GET" });
        const match = r.ok && r.json && (r.json.memories || []).find((x) => x.id === m.id);
        m.turn_id = (match && match.turn_id) || (!m.past && m.turn > 0 ? m.turn : 0);
      }
      if (!m.turn_id) return say(unavailable, false);
      const d = await bridge(detailPath(), { method: "GET" });
      if (!item.isConnected) return undefined;
      if (!d.ok || !d.json || !d.json.awareness_edit) return say(d.ok ? unavailable : errText(d), false);
      return slot.replaceChildren(el("div", { class: "ac2-panel" },
        el("div", { class: "ac2-help" }, "‘모름(비밀)’이나 ‘숨김’으로 정한 사람 앞에서는 이 기억을 꺼내지 않아요."),
        awarenessSection(chatId, m, readOnly ? { ...d.json.awareness_edit, editable: false } : d.json.awareness_edit),
        el("div", { class: "ac2-acts" }, sbtn("닫기", () => slot.replaceChildren()))));
    };
    const toMemory = () => { if (!screenGo) return undefined; memoryJump = jumpTo(m, chatId); memoryKind = ""; memorySub = "list"; return screenGo("memories"); };
    const reveal = () => { shown = true; draw(); };
    const pinBtn = () => sbtn(m.hold === "pin" ? "늘 넣기 풀기" : "늘 넣기", () => holdIt(m.hold === "pin" ? "" : "pin"));
    const muteBtn = () => sbtn(m.hold === "mute" ? "다시 넣기" : "넣지 않기", () => holdIt(m.hold === "mute" ? "" : "mute"));
    const doneBtn = () => sbtn("끝남으로 표시", () => setStatus("fulfilled", false));
    const awareBtn = () => sbtn(opts.awareLabel || "누가 알아요?", aware);
    const draw = () => {
      if (gone) return;
      // while the text is veiled, who or what it is about stays off the page too
      const who = shown ? [m.owner ? m.owner + "의 생각" : "", m.about, m.slot].filter(Boolean).join(", ") : "";
      const meta = el("span", { class: "ac2-v3-rowmeta" }, ...nodes(
        el("span", {}, [m.past ? "앞 이야기 " + (m.turn ? m.turn + "턴" : "") : m.turn ? m.turn + "턴" : "", KIND_TEXT[m.kind] || m.kind || "", who].filter(Boolean).join(", ")),
        secret ? tag("비밀", "vio") : null,
        m.hold ? tag(m.hold === "pin" ? "늘 넣기" : "넣지 않기", m.hold === "pin" ? "acc" : "warn") : null,
        m.replaced ? tag("바뀐 값") : null,
        m.kind === "fact" && m.status === "fulfilled" ? tag("끝남") : null,
        m.past ? tag("앞 이야기") : readOnly ? tag("물려받음") : null));
      const tone = secret ? "berry" : KIND_DOT[m.kind] || "";
      const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": String(open), on: { click: () => { open = !open; draw(); } } },
        el("i", { class: "ac2-v3-rowdot", ...(tone ? { "data-tone": tone } : {}), "aria-hidden": "true" }),
        el("span", { class: "ac2-v3-rowmain" },
          shown ? el("span", { class: "ac2-v3-rowtext" }, m.body || "") : el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), "비밀 기억 (가려 둠)"),
          meta));
      let quick = null;
      if (!shown && (opts.quick === "edit" || !opts.quick)) quick = opts.quick ? sbtn("보기", reveal) : null;
      else if (opts.quick === "aware") quick = awareBtn();
      else if (readOnly) quick = null;
      else if (opts.quick === "edit") quick = sbtn("고치기", edit);
      else if (opts.quick === "pin") quick = pinBtn();
      else if (opts.quick === "mute") quick = muteBtn();
      else if (opts.quick === "done") quick = openFact(m) ? doneBtn() : muteBtn();
      const btns = [];
      if (!shown) btns.push(sbtn("보기", reveal));
      if (!readOnly && shown && acts.includes("edit")) btns.push(sbtn("고치기", edit));
      if (!readOnly && acts.includes("pin")) btns.push(pinBtn());
      if (!readOnly && acts.includes("mute")) btns.push(muteBtn());
      if (!readOnly && acts.includes("done") && openFact(m)) btns.push(doneBtn());
      if (acts.includes("aware")) btns.push(awareBtn());
      if (shown) btns.push(sbtn("기억에서 자세히", toMemory));
      if (!readOnly && acts.includes("delete")) btns.push(sbtn("지우기", remove, "ac2-danger"));
      item.replaceChildren(...nodes(el("div", { class: "ac2-v3-rowline" }, head, quick),
        open ? el("div", { class: "ac2-v3-rowopen" }, readOnly ? el("div", { class: "ac2-help" }, m.past ? "앞 이야기의 기억이라 여기서는 읽기만 해요." : "부모 채팅에서 물려받은 기억이라 여기서는 읽기만 해요.") : null, el("div", { class: "ac2-acts" }, ...btns)) : null,
        slot));
    };
    // shown for a moment as the one asked for (the ribbon's bookmark)
    item.flash = (scroll) => {
      item.classList.toggle("ac2-v3-flash", true);
      if (scroll) { try { item.scrollIntoView({ block: "center", behavior: "smooth" }); } catch (_) {} }
      setTimeout(() => item.classList.toggle("ac2-v3-flash", false), 1600);
    };
    // another row of the same memory changed it
    item.sync = (src, deleted) => {
      if (gone) return;
      if (deleted) return goneNote("지웠어요.");
      m.body = src.body;
      m.hold = src.hold;
      m.status = src.status;
      return draw();
    };
    draw();
    return item;
  }
  // whether a calm row's open editor under root holds a change not saved (a
  // save on its way holds nothing back for the exact text it sends)
  const calmDirty = (root) => typeof root.querySelectorAll === "function"
    && [...root.querySelectorAll("textarea.ac2-v3-edit")].some((t) => t.value !== (typeof t.sending === "string" ? t.sending : t.bodyWas));
  // rows in one list, those beyond the first n behind one button; all() shows them
  function calmRows(rows, n, cls) {
    const box = el("div", { class: "ac2-v3-rows" + (cls ? " " + cls : "") }, ...rows.slice(0, n));
    const rest = rows.slice(n);
    const more = rest.length ? sbtn("나머지 " + rest.length + "개 보기", () => box.all()) : null;
    box.all = () => { if (more && more.isConnected) { more.remove(); box.append(...rest); } };
    if (more) { more.setAttribute("style", "align-self:flex-start;margin-top:6px"); box.append(more); }
    for (const r of rows) r.listBox = box;
    return box;
  }

  // The bookmark ribbon: the chat from its first turn to now as one line, a
  // bookmark at each turn whose memory went into the last answer. marks:
  // [{ turn, n, secret, ids }]. Bookmarks closer than RIBBON_GAP are drawn as
  // one with +N (their turns in its title); onPick gets the marks of the one pressed.
  const RIBBON_GAP = 18;
  function ribbonStrip(marks, last, onPick) {
    const H = 74, Y = 46;
    const svg = svgEl("svg", { class: "ac2-v3-ribbon", role: "group", "aria-label": "이번 답에 넣은 기억이 만들어진 자리" });
    let width = 0;
    const draw = () => {
      const W = Math.max(280, width || 600);
      svg.setAttribute("viewBox", "0 0 " + W + " " + H);
      const x0 = 14, x1 = W - 76;
      const end = Math.max(Number(last) || 0, 1, ...marks.map((k) => k.turn));
      const at = (turn) => (end <= 1 ? x0 : x0 + (x1 - x0) * (Math.min(Math.max(turn, 1), end) - 1) / (end - 1));
      const groups = [];
      for (const k of [...marks].sort((a, b) => a.turn - b.turn)) {
        const x = at(k.turn), g = groups[groups.length - 1];
        if (g && x - g.x < RIBBON_GAP) g.marks.push(k); else groups.push({ x, marks: [k] });
      }
      const parts = [svgEl("line", { class: "rb-line", x1: String(x0), y1: String(Y), x2: String(W - 66), y2: String(Y) }),
        svgEl("circle", { class: "rb-end", cx: String(x0), cy: String(Y), r: "4" }),
        svgEl("text", { x: String(x0 - 6), y: String(Y + 20) }, "1턴")];
      let labelled = x0 + 16;
      for (const g of groups) {
        const x = Math.round(g.x), turns = g.marks.map((k) => k.turn), count = g.marks.reduce((n, k) => n + k.n, 0);
        const text = turns.map((t) => t + "턴").join(", ") + ", 기억 " + count + "개";
        const pick = () => onPick(g.marks);
        const mark = svgEl("g", { class: "rb-mark", tabindex: "0", role: "button", "aria-label": text, "data-secret": String(g.marks.some((k) => k.secret)),
          on: { click: pick, keydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); pick(); } } } },
          svgEl("title", {}, text),
          svgEl("rect", { x: String(x - 9), y: "0", width: "18", height: String(Y + 4), fill: "transparent" }),
          svgEl("line", { class: "rb-stem", x1: String(x), y1: "27", x2: String(x), y2: String(Y) }),
          svgEl("path", { class: "rb-flag", d: "M" + (x - 6) + " 10h12v22l-6-5-6 5z" }));
        if (turns.length > 1) {
          const label = "+" + (turns.length - 1), w = 10 + 6 * label.length;
          const bx = Math.min(x + 2, W - w - 2);
          mark.append(svgEl("g", { class: "rb-badge" }, svgEl("rect", { x: String(bx), y: "1", width: String(w), height: "14", rx: "7" }),
            svgEl("text", { x: String(bx + w / 2), y: "11.5", "text-anchor": "middle" }, label)));
        }
        parts.push(mark);
        if (x - labelled >= 46 && x <= x1 - 8) {
          parts.push(svgEl("text", { x: String(x), y: String(Y + 20), "text-anchor": "middle" }, turns[0] + "턴"));
          labelled = x;
        }
      }
      parts.push(svgEl("g", { class: "rb-now" }, svgEl("rect", { x: String(W - 66), y: String(Y - 12), width: "58", height: "24", rx: "12" }),
        svgEl("text", { x: String(W - 37), y: String(Y + 4), "text-anchor": "middle" }, "지금")),
        svgEl("text", { x: String(W - 37), y: String(Y + 24), "text-anchor": "middle" }, end > 1 || last ? end + "턴" : ""));
      svg.replaceChildren(...parts);
    };
    // drawn again whenever its width changes, so the gap is in real pixels
    const fit = () => {
      if (!svg.isConnected) return false;
      let w = 0;
      try { w = Math.round(svg.getBoundingClientRect().width || 0); } catch (_) { w = 0; }
      if (w && w !== width) { width = w; draw(); }
      return true;
    };
    if (typeof ResizeObserver === "function") {
      const seen = new ResizeObserver(() => { if (!fit() && width) seen.disconnect(); });
      seen.observe(svg);
    } else if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
      const onResize = () => { if (!fit() && width) window.removeEventListener("resize", onResize); };
      window.addEventListener("resize", onResize);
    }
    draw();
    setTimeout(fit, 0);
    return svg;
  }

  // the chat's newest stored turn (Go lists turns oldest first, a page at a
  // time): the count first, then the last one
  async function latestTurnRead(chatId) {
    const base = "/v2/chats/turns?chat_id=" + encodeURIComponent(chatId);
    const a = await bridge(base + "&offset=1000000000&limit=1", { method: "GET" });
    if (!a.ok) return { ok: false, res: a };
    const total = Number(a.json && a.json.total) || 0;
    if (!total) return { ok: true, total: 0, turn: null };
    const b = await bridge(base + "&offset=" + (total - 1) + "&limit=1", { method: "GET" });
    if (!b.ok) return { ok: false, res: b };
    const rows = (b.json && b.json.turns) || [];
    return { ok: true, total: Number(b.json && b.json.total) || total, turn: rows[rows.length - 1] || null };
  }
  function askTurnRemake(slot, chatId, t, done) {
    return askHere(slot, t.turn + "턴의 기억을 다시 만들까요? 평론가를 한 번 불러 비용이 들어요. 지금 기억은 새 결과로 바뀌어요.", "다시 기억하기", async () => {
      const r = await bridge("/v2/memories/turn/remake", { method: "POST", body: JSON.stringify({ chat_id: chatId, turn: t.turn, ...(t.turn_id ? { turn_id: t.turn_id } : {}) }) });
      if (r.ok) done();
      return r;
    }, true);
  }
  function turnAwarenessBox(chatId, current) {
    const note = msgBox(), slot = el("div");
    const rows = el("div", { class: "ac2-list" }, setHelp("읽는 중…"));
    const box = sb1("이번 턴 인지 변경 대조", "", rows, slot, note.node);
    const load = async () => {
      const r = await bridge("/v2/awareness/turn-diff?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      if (!current() || !box.isConnected) return;
      if (!r.ok) { rows.replaceChildren(sbtn("다시 시도", load)); return note.show(errText(r), false); }
      if (r.json.enabled !== true) { box.remove(); return; }
      note.clear();
      const { items, turn, turn_id } = r.json;
      rows.replaceChildren(...(items?.length ? items.map((item) => el("div", { class: "ac2-item" },
        el("b", {}, [item.person_name || item.person_ref, item.target_id].filter(Boolean).join(", ")),
        setHelp([awarenessState(item.before_state) + " → " + awarenessState(item.after_state), awarenessEvidence(item)].filter(Boolean).join(", "))))
        : [setHelp("이번 턴에 새로 알게 된 비밀이 없어요.")]));
      if (turn > 0 && turn_id > 0) rows.append(el("div", { class: "ac2-acts" }, sbtn(turn + "턴 다시 기억하기", () => askTurnRemake(slot, chatId, { turn, turn_id }, () => {
        note.show(turn + "턴을 다시 기억하고 있어요.", true);
        refreshChip();
      }))));
    };
    box.load = load;
    return box;
  }
  // 답이 이상했나요?: four ways an answer went wrong, each opening the
  // memories that fix it (fixTab). current: the one open now, on that screen
  let fixMode = "lost";
  const FIXES = [["lost", "잊어버렸어요", "넣지 않은 기억을 찾아 늘 넣어요", "lost", ""], ["wrong", "틀리게 알아요", "넣은 기억을 바로 고쳐요", "edit", ""],
    ["done", "끝난 일을 또 꺼내요", "지난 일은 넣지 않게 해요", "done", ""], ["secret", "비밀을 말해 버렸어요", "누가 몰라야 하는지 정해요", "lock", "berry"]];
  function fixGrid(current) {
    return el("div", { class: "ac2-v3-fixes", role: "group", "aria-label": "답이 이상했나요?" }, ...FIXES.map(([k, label, note, icon, tone]) =>
      el("button", { type: "button", class: "ac2-v3-fix", ...(tone ? { "data-tone": tone } : {}), ...(current ? { "aria-pressed": String(k === current) } : {}),
        on: { click: () => (screenGo && k !== current ? screenGo("fix", () => { fixMode = k; }) : undefined) } },
        iconSvg(icon), el("span", {}, label), el("small", {}, note))));
  }

  // 홈 (UI v3): what the chat in view was just given and what was just
  // remembered, read from Go (/v2/runtime, /v2/deliveries/latest, /v2/memories,
  // /v2/chats/turns). A part Go could not answer is left out or says so; the
  // rest is still drawn. It is read again when the chip's poll tells a change,
  // never while an editor or a confirmation is open here.
  async function homeTab(pane, current, readStory) {
    const home = el("div", { class: "ac2-v3-home" });
    pane.append(home);
    setDirtyCheck(pane, () => calmDirty(home));
    let rev = 0, shownKey = "", shownChat = "", legacyShown = false;
    const idle = () => !writing && !home.querySelector(".ac2-editing, .ac2-confirm");
    const keyOf = (res) => {
      if (!res || !res.ok) return res && res.status === 404 ? "missing" : "offline";
      const v = res.json.status, c = v.generation.chat, inj = v.injection, obs = observeFailureView(v.observation);
      return JSON.stringify([v.chip, inj ? [inj.at, inj.items] : null, [!!c.running, !!c.waiting, !!c.retry_waiting, c.given_up || 0],
        res.json.hud.failures.length, injectFailure ? injectFailure.at : null, obs ? obs.count : 0]);
    };
    const alertBox = (tone, text, detail, ...btns) => el("div", { class: "ac2-v3-alert", role: "status", ...(tone ? { "data-tone": tone } : {}) },
      el("div", { class: "ac2-main" }, text, detail ? el("small", {}, detail) : null), ...nodes(...btns));
    const num = (n) => (Number(n) || 0).toLocaleString("en-US");
    const fill = async () => {
      const mine = ++rev;
      const live = () => mine === rev && current() && home.isConnected;
      const again = () => fill().catch(recordPluginError);
      const endLoading = startLoading(pane, live);
      try {
        const view = await chatInView();
        if (!live()) return;
        const chatId = view.id;
        const res = runtimeView(await bridge(statusPath(chatId), { method: "GET" }));
        if (!live()) return;
        const legacy = res.ok ? null : await probeLegacyBackend(res, true);
        if (!live()) return;
        shownChat = chatId;
        shownKey = keyOf(res);
        legacyShown = !!legacy;
        if (legacy) {
          setChip("legacy", null);
          const panel = el("div", { class: "ac2-section" });
          const need = (n, name, note) => el("div", { class: "ac2-v3-step" }, el("span", { class: "ac2-v3-stepno" }, String(n)),
            el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, name), note ? el("div", { class: "ac2-help" }, note) : null));
          home.replaceChildren(el("section", { class: "ac2-v3-onb", "aria-label": "백엔드 업데이트" },
            el("h1", { class: "ac2-v3-headline" }, "백엔드를 " + PLUGIN_VERSION + "으로 올려 주세요"),
            el("div", { class: "ac2-help" }, "지금 백엔드는 " + legacy.version + ", 플러그인은 " + PLUGIN_VERSION + "이에요. 기존 기억과 설정은 그대로 남아 있어요."),
            need(1, "먼저 data 폴더를 다른 곳에 복사해 두세요", LEGACY_BACKUP_TEXT),
            need(2, "아래 업데이트 확인 → 지금 업데이트로 백엔드를 " + PLUGIN_VERSION + "으로 올려요"),
            need(3, "완료되면 백엔드를 한 번 끄고 시작 파일로 다시 켜 주세요", "이때 DB가 변환돼요. 다시 켠 뒤 다시 연결을 눌러 주세요."),
            panel,
            el("div", { class: "ac2-acts", style: "margin-top:10px" }, sbtn("다시 연결", again), sbtn("연결 설정 열기", () => screenGo && screenGo("system")))));
          await updateTab(panel, { legacy, inCard: true });
          return;
        }
        // the host's chip is the open chat's
        if (!res.ok) setChip("offline", null);
        else if (!chatId || view.isOpen) setChip(res.json.status.chip, res.json.memory);
        const alerts = [];
        const f = injectFailure;
        if (f) alerts.push(alertBox("bad", "마지막 기억 요청이 실패해 기억 없이 보냈어요.", [clock(f.at), errText(f)].filter(Boolean).join(", "),
          sbtn("연결 설정 열기", () => screenGo && screenGo("system"))));
        if (!res.ok) {
          home.replaceChildren(...alerts, el("section", { class: "ac2-v3-onb", "aria-label": "연결 상태" },
            el("h1", { class: "ac2-v3-headline" }, "백엔드에 연결할 수 없어요"),
            el("div", { class: "ac2-help" }, errText(res)),
            el("div", { class: "ac2-help" }, "백엔드가 켜져 있는지, 주소와 토큰이 맞는지 확인해 주세요. 그동안 대화는 기억 없이 이어져요."),
            el("div", { class: "ac2-acts", style: "margin-top:10px" }, sbtn("다시 연결", again, "ac2-primary"), sbtn("연결 설정 열기", () => screenGo && screenGo("system")))));
          return;
        }
        const v = res.json.status, g = v.generation, hud = res.json.hud;
        const obs = observeFailureView(v.observation);
        if (obs) alerts.push(alertBox("bad", "대화 원문 저장이 반복해서 실패하고 있어요 (" + obs.count + "회).",
          [obs.error ? "마지막 오류: " + obs.error : "", obs.packetTooLarge || obs.largeBatch ? PACKET_HINT : ""].filter(Boolean).join(" "),
          obs.queued > 0 ? sbtn("지금 다시 보내기", async () => { await resendObservations(); again(); }) : null));
        if (v.chip === "embedding_failed") alerts.push(alertBox("", "임베딩이 실패해서 지금은 최근 순서로만 기억을 고르고 있어요.", v.embedding.query_detail || v.embedding.index_detail || "",
          sbtn("모델 설정 열기", () => goModels())));
        if (v.chip === "given_up") alerts.push(alertBox("", "여러 번 시도했지만 기억을 만들지 못한 턴이 있어요.", "채팅 관리의 ‘지난 대화로 기억 만들기’에서 다시 만들 수 있어요.",
          sbtn("채팅 관리 열기", () => screenGo && screenGo("chats"))));
        else if (hud.failures.some((x) => x && x.retry)) alerts.push(alertBox("", "기억 만들기에 실패한 턴이 " + hud.failures.length + "개 있어요.", "자세한 기록의 ‘걸린 시간과 캐시 보기’에서 다시 시도할 수 있어요.",
          sbtn("자세한 기록 열기", () => screenGo && screenGo("record"))));
        // the first steps: while no model makes memories, or nothing was made yet
        const noCritic = v.chip === "no_critic";
        const critic = !noCritic && !!(g.critic && g.critic.provider);
        const embed = v.embedding.state || "";
        const step = (n, done, name, note, label, go, optional) => el("div", { class: "ac2-v3-step" },
          el("span", { class: "ac2-v3-stepno", "data-done": String(!!done) }, done ? iconSvg("check") : String(n)),
          el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, name), el("div", { class: "ac2-help" }, note)),
          optional && !done ? tag("선택") : null, sbtn(label, go, !done && !optional ? "ac2-primary" : ""));
        const onboard = () => el("section", { class: "ac2-v3-onb", "aria-label": "처음 시작하기" },
          el("h2", {}, noCritic ? "반가워요. 한 가지만 정하면 바로 쓸 수 있어요" : "반가워요. 이제 대화를 나누면 기억이 쌓여요"),
          el("div", { class: "ac2-help", style: "margin-bottom:6px" }, noCritic ? "대화를 읽고 기억을 만드는 모델만 정해 주세요. 나머지는 나중에 해도 돼요."
            : "말을 주고받으면 한 턴 뒤에 기억이 만들어져요. 이미 나눈 대화가 있으면 4번으로 한꺼번에 만들 수 있어요."),
          step(1, true, "백엔드 연결", "연결됐어요.", "연결 설정", () => screenGo && screenGo("system")),
          step(2, critic, "기억을 만드는 모델 정하기 (필수)", "대화를 읽고 기억을 만드는 모델이에요.", "모델 정하기", () => goModels()),
          step(3, !!embed && embed !== "off" && embed !== "failing", "임베딩 모델 정하기 (선택)", embed === "failing" ? "지금 실패하고 있어요. 없어도 최근 순서로 동작해요." : "없어도 최근 순서로 동작해요.", "모델 정하기", () => goModels(), true),
          step(4, false, "지난 대화로 기억 만들기 (선택)", "이미 나눈 대화가 있으면 기억으로 만들어요.", "채팅 관리", () => screenGo && screenGo("chats"), true));
        if (!chatId) {
          home.replaceChildren(...nodes(...alerts, noCritic ? onboard() : null, el("div", { class: "ac2-v3-empty" }, ERR_TEXT.chat_required)));
          return;
        }
        const enc = encodeURIComponent(chatId);
        const [dl, ml, lt] = await Promise.all([bridge("/v2/deliveries/latest?chat_id=" + enc, { method: "GET" }),
          bridge("/v2/memories?chat_id=" + enc + "&limit=60", { method: "GET" }), latestTurnRead(chatId)]);
        if (!live()) return;
        const delivery = dl.ok && dl.json && dl.json.delivery && !dl.json.delivery.none ? dl.json.delivery : null;
        const given = delivery ? (delivery.memories || []).filter(Boolean) : [];
        const bodyLines = delivery && Array.isArray(delivery.body_lines) ? delivery.body_lines : [];
        const mems = ml.ok && ml.json && Array.isArray(ml.json.memories) ? ml.json.memories.filter(Boolean) : [];
        const lastTurn = lt.ok ? lt.turn : null;
        const zero = !noCritic && ml.ok && ml.json && Number(ml.json.total) === 0 && !delivery;
        const count = delivery ? Number(delivery.items) || 0 : 0;
        // Go lists memories newest turn first
        const madeTurn = mems.length ? Number(mems[0].turn) || 0 : 0;
        const headline = el("h1", { class: "ac2-v3-headline" });
        if (count > 0) headline.append("이번 답에 기억 ", el("b", {}, count + "개"), "를 넣었어요");
        else if (madeTurn) headline.append(el("b", {}, madeTurn + "턴"), "까지 기억했어요");
        else headline.append("아직 넣은 기억이 없어요");
        const sub = el("div", { class: "ac2-v3-sub" }, [
          delivery ? [clock(delivery.at), delivery.block_chars != null ? "넣은 글 " + num(delivery.block_chars) + "자" : "", bodyLines.length ? "몸 상태 " + bodyLines.length + "줄 포함" : "",
            delivery.warning ? WARNING_TEXT[delivery.warning] || delivery.warning : ""].filter(Boolean).join(", ")
            : dl.ok ? "백엔드가 켜진 뒤 이 채팅에서 아직 기억을 넣지 않았어요. 다음 답을 받으면 여기에 보여요." : "이번 답의 기록을 읽지 못했어요. " + errText(dl),
          g.chat.running || g.chat.waiting ? "지금 기억을 만드는 중이에요." : g.chat.retry_waiting ? "기억 만들기를 다시 시도하려고 기다리는 중이에요." : ""].filter(Boolean).join(" "));
        const bubble = lastTurn && lastTurn.user ? el("button", { type: "button", class: "ac2-v3-bubble", title: "대화 원문 열기",
          on: { click: () => screenGo && screenGo("memories", () => { memViewV3 = "raw"; }) } },
          el("small", {}, "방금 보낸 말, " + lastTurn.turn + "턴"), el("span", {}, String(lastTurn.user).slice(0, 400))) : null;
        // the ribbon: the turns of what went in; a bookmark finds its rows below
        const byTurn = new Map();
        for (const m of given) {
          const turn = Number(m.turn) || 0;
          if (!turn || m.past) continue;
          const k = byTurn.get(turn) || { turn, n: 0, secret: false, ids: [] };
          k.n++;
          k.ids.push(m.id);
          if (memorySecret(m)) k.secret = true;
          byTurn.set(turn, k);
        }
        const rowById = new Map();
        const onPick = (marks) => {
          let first = true;
          for (const k of marks) for (const id of k.ids) {
            const row = rowById.get(id);
            if (!row) continue;
            if (row.listBox) row.listBox.all();
            row.flash(first);
            first = false;
          }
        };
        const strip = el("div", { class: "ac2-v3-strip" },
          ribbonStrip([...byTurn.values()], lastTurn ? Number(lastTurn.turn) || 0 : madeTurn, onPick),
          el("div", { class: "ac2-v3-striprow" },
            el("span", { class: "ac2-help" }, byTurn.size ? "책갈피는 이번 답에 넣은 기억이 만들어진 턴이에요. 누르면 아래에서 찾아 줘요." : given.some((m) => m.past) ? "앞 이야기의 기억은 현재 채팅 책갈피에 표시하지 않아요." : "이번 답에 넣은 기억이 없어 책갈피가 없어요."),
            el("button", { type: "button", class: "ac2-v3-back", on: { click: () => screenGo && screenGo("record") } }, "자세한 기록 >")));
        // 방금 기억한 것: the newest turn that has memories
        // a memory may be shown on both sides: a change in one row is shown in the other
        const twins = new Map();
        const row = (m, extra, marked) => {
          const r = calmRow(chatId, m, { acts: ["edit", "pin", "mute", "delete"], ...extra,
            onChange: (src, deleted) => { for (const t of twins.get(m.id) || []) if (t !== r) t.sync(src, deleted); } });
          twins.set(m.id, [...(twins.get(m.id) || []), r]);
          if (marked) rowById.set(m.id, r);
          return r;
        };
        const fresh = madeTurn ? mems.filter((m) => Number(m.turn) === madeTurn) : [];
        let waitNote = "";
        if (lastTurn && Number(lastTurn.turn) > madeTurn && !lastTurn.off) {
          waitNote = lastTurn.state === "failed" ? lastTurn.turn + "턴은 기억을 만들지 못했어요. 채팅 관리에서 다시 만들 수 있어요."
            : lastTurn.state === "made" ? "" : lastTurn.turn + "턴은 다음 말을 보내면 기억으로 만들어요";
        }
        const left = el("div", { class: "ac2-v3-col" },
          el("h2", { class: "ac2-v3-h" }, "방금 기억한 것", madeTurn ? el("small", {}, madeTurn + "턴, " + fresh.length + "개") : null),
          fresh.length ? calmRows(fresh.map((m) => row(m)), 8)
            : el("div", { class: "ac2-v3-empty" }, ml.ok ? "아직 만든 기억이 없어요. 대화를 나누면 한 턴 뒤에 생겨요." : "기억을 읽지 못했어요. " + errText(ml)),
          waitNote ? el("div", { class: "ac2-help" }, waitNote) : null,
          el("div", { class: "ac2-row" }, sbtn("기억 모두 보기", () => screenGo && screenGo("memories", () => { memorySub = "list"; memoryKind = ""; memKindV3 = ""; memViewV3 = "stream"; }))));
        // 이번 답에 넣은 장면: events along a rail, then people and things,
        // what is kept from someone, and the body lines
        const scenes = given.filter((m) => !memorySecret(m) && m.kind === "event").sort((a, b) => (Number(a.turn) || 0) - (Number(b.turn) || 0));
        const things = given.filter((m) => !memorySecret(m) && m.kind !== "event");
        const secrets = given.filter(memorySecret);
        const part = (title, n, extra, ...kids) => el("div", { class: "ac2-v3-part" }, el("h3", { class: "ac2-v3-h" }, title, el("small", {}, n + "개"), extra || null), ...nodes(...kids));
        const right = el("div", { class: "ac2-v3-col" },
          el("h2", { class: "ac2-v3-h" }, "이번 답에 넣은 장면", delivery ? el("small", {}, scenes.length + "개") : null),
          scenes.length ? calmRows(scenes.map((m) => row(m, null, true)), 6, "ac2-v3-tl")
            : el("div", { class: "ac2-v3-empty" }, !delivery ? "아직 이번 답에 넣은 기억이 없어요. 다음 답을 받으면 여기에 보여요."
              : delivery.read_error ? "기억 내용을 읽지 못했어요. 자세한 기록의 ‘보낸 글’에서 원문을 볼 수 있어요." : "이번 답에 넣은 장면은 없어요."),
          things.length ? part("인물과 사물", things.length, null, calmRows(things.map((m) => row(m, null, true)), 5)) : null,
          secrets.length ? part("비밀", secrets.length, sbtn(graphMask ? "비밀 보이기" : "비밀 가리기", () => screenGo && screenGo("home", () => { graphMask = !graphMask; })),
            el("div", { class: "ac2-help" }, graphMask ? "가려 두었어요. 하나씩 눌러서 볼 수 있어요." : "지금은 비밀도 그대로 보여요."),
            calmRows(secrets.map((m) => row(m, { acts: ["edit", "pin", "mute", "aware", "delete"] }, true)), 5)) : null,
          bodyLines.length ? part("몸 상태", bodyLines.length, null,
            el("div", { class: "ac2-list" }, ...bodyLines.map((b) => veiledRow(bodyLineSecret(b), "숨기는 몸 상태", () => givenBodyRow(b))))) : null);
        const first = noCritic || zero;
        home.replaceChildren(...nodes(
          el("div", { class: "ac2-v3-hero" }, ...nodes(...alerts, first ? onboard() : null,
            ...(first && !delivery && !mems.length ? [] : [headline, sub, bubble, strip]))),
          first && !delivery && !mems.length ? null : el("div", { class: "ac2-v3-paper" },
            el("div", { class: "ac2-v3-col" }, el("div", { class: "ac2-v3-fixhead" }, el("h2", { class: "ac2-v3-h" }, "답이 이상했나요?"), el("span", { class: "ac2-help" }, "눌러서 바로 고쳐요.")), fixGrid("")),
            el("div", { class: "ac2-v3-cols" }, left, right))));
        if (readStory) {
          const snap = await readStory();
          if (live() && snap.ok && snap.json?.awareness_views_enabled === true) {
            const diff = turnAwarenessBox(chatId, live);
            home.append(diff);
            diff.load().catch(recordPluginError);
          }
        }
      } finally {
        endLoading();
      }
    };
    await fill();
    if (!current()) return;
    dashboardRuntime = async (chat, reply, legacy) => {
      if (!home.isConnected || !settingsShown || !current() || chat !== shownChat) return;
      // the upgrade card stays (with what its updater says) while the backend
      // is off for its restart; it goes once /v2/runtime answers, or once
      // /version said that the backend without its database is a 2.x now
      const switchedTo2xNoDb = legacyShown && isNoDatabase(reply) && !legacy && !!legacySeen && !!legacySeen.modern;
      if (legacyShown && !reply.ok && !switchedTo2xNoDb) return;
      if ((!switchedTo2xNoDb && keyOf(runtimeView(reply)) === shownKey) || !idle()) return;
      await fill();
    };
    liveView(home, () => (idle() ? fill() : undefined));
  }

  // a search over the chat's memories for a quick fix: o.row is each row's
  // calmRow options, o.skip leaves rows out, o.turns looks in the stored
  // turns when no memory holds the words
  function fixSearch(chatId, o) {
    const find = el("input", { type: "search", placeholder: o.placeholder, "aria-label": o.placeholder });
    const list = el("div", { class: "ac2-v3-rows" });
    const note = el("div", { class: "ac2-help", role: "status" });
    const turnsBox = el("div");
    let offset = 0, reads = 0, timer = null; // only the latest read draws
    const load = async (reset) => {
      const mine = ++reads;
      more.disabled = true;
      try {
        if (reset) offset = 0;
        const q = find.value.trim();
        const r = await bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&q=" + encodeURIComponent(q) + "&offset=" + offset + "&limit=" + MEM_PAGE, { method: "GET" });
        if (mine !== reads) return;
        if (reset) { list.replaceChildren(); turnsBox.replaceChildren(); }
        if (!r.ok) { note.textContent = errText(r); more.hidden = true; return; }
        const rows = Array.isArray(r.json.memories) ? r.json.memories.filter(Boolean) : [];
        const total = Number(r.json.total) || 0;
        offset += rows.length;
        list.append(...rows.filter((m) => !(o.skip && o.skip(m))).map((m) => calmRow(chatId, m, o.row)));
        more.hidden = !rows.length || offset >= total;
        note.textContent = !total ? (q ? "그 말이 들어간 기억은 없어요." : "이 채팅에는 아직 기억이 없어요.")
          : !list.children.length && more.hidden ? "여기에 보일 기억이 없어요. 찾은 기억은 모두 이번 답에 들어갔어요."
          : (q ? "기억 " + total + "개를 찾았어요." : "최근에 만든 기억부터 보여 줘요.") + (o.skip ? " 이번 답에 들어간 기억은 빼고 보여 줘요." : "");
        if (q && !total && o.turns) turnsBox.replaceChildren(turnFind(chatId, q));
      } finally { if (mine === reads) more.disabled = false; }
    };
    const more = sbtn("더 보기", () => load(false).catch(recordPluginError));
    more.hidden = true;
    find.addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(() => load(true).catch(recordPluginError), 300); });
    load(true).catch(recordPluginError);
    return el("div", { class: "ac2-section" }, find, note, list, el("div", { class: "ac2-row" }, more), turnsBox);
  }
  // the stored turns that hold the words, newest first (at most TURN_FIND_PAGES
  // pages of 100 turns, 20 turns shown); one can be made into memories again
  const TURN_FIND_PAGES = 5;
  const queryTokens = (q) => q.trim().toLowerCase().split(/\s+/).filter(Boolean);
  function turnSearchHit(t, tokens) {
    const texts = [String(t.user || ""), String(t.reply || "")];
    const lower = texts.map((s) => s.toLowerCase());
    const joined = lower.join("\n");
    if (!tokens.every((tok) => (/^\d+턴$/.test(tok) && Number(t.turn) === parseInt(tok, 10)) || joined.includes(tok))) return null;
    const needle = tokens.find((tok) => !/^\d+턴$/.test(tok) && lower.some((s) => s.includes(tok))) || "";
    const which = needle ? lower.findIndex((s) => s.includes(needle)) : (texts[0] ? 0 : 1);
    return { texts, which, needle };
  }
  function turnFind(chatId, q) {
    const list = el("div", { class: "ac2-list" });
    const note = el("div", { class: "ac2-help", role: "status" }, "대화 원문에서 찾고 있어요...");
    const box = el("div", { class: "ac2-section", style: "margin-top:10px" }, el("h3", { class: "ac2-v3-h" }, "대화 원문에서 찾기"), note, list);
    (async () => {
      const base = "/v2/chats/turns?chat_id=" + encodeURIComponent(chatId), tokens = queryTokens(q);
      const head = await bridge(base + "&offset=1000000000&limit=1", { method: "GET" });
      if (!head.ok) { note.textContent = errText(head); return; }
      const total = Number(head.json && head.json.total) || 0;
      let end = total, pages = 0, found = 0;
      while (end > 0 && pages < TURN_FIND_PAGES && found < 20) {
        const start = Math.max(0, end - 100);
        const r = await bridge(base + "&offset=" + start + "&limit=" + (end - start), { method: "GET" });
        if (!r.ok) { note.textContent = errText(r); return; }
        if (!box.isConnected) return;
        for (const t of ((r.json && r.json.turns) || []).slice().reverse()) {
          const hit = turnSearchHit(t, tokens);
          if (!hit || found >= 20) continue;
          const { texts, which, needle } = hit;
          found++;
          const text = texts[which], at = text.toLowerCase().indexOf(needle), from = Math.max(0, at - 40), to = at + needle.length + 90;
          const slot = el("div"), said = msgBox();
          const [stateText, tone] = TURN_STATE[t.state] || [t.state, ""];
          const remake = () => askTurnRemake(slot, chatId, t, () => {
            said.show(t.turn + "턴을 다시 기억하고 있어요. 끝나면 다음 답부터 쓸 수 있어요.", true);
            refreshChip();
          });
          list.append(el("div", { class: "ac2-item" },
            el("div", { class: "ac2-top", style: "align-items:center" }, el("span", { class: "ac2-num ac2-label" }, t.turn + "턴"),
              el("div", { class: "ac2-main ac2-meta" }, (which ? "응답" : "사용자") + ", 기억 " + (t.memories ?? 0) + "개"), tag(stateText, tone)),
            el("div", { class: "ac2-text" }, (from > 0 ? "…" : "") + text.slice(from, to) + (text.length > to ? "…" : "")),
            t.inherited || t.off ? el("div", { class: "ac2-help" }, t.off ? "사용 안 함(OOC)으로 꺼진 턴이라 기억을 만들지 않아요." : "부모 채팅의 턴이라 여기서는 다시 만들 수 없어요.")
              : el("div", { class: "ac2-acts" }, sbtn("이 턴 다시 기억하기", remake)),
            slot, said.node));
        }
        end = start;
        pages++;
      }
      const whole = end <= 0;
      note.textContent = found ? "그 말이 나온 턴이에요" + (found >= 20 ? " (최근 것부터 20개)." : whole ? "." : " (최근 " + (TURN_FIND_PAGES * 100) + "턴 안에서).") + " 그 턴을 다시 기억하게 하면 빠진 내용을 다시 만들어요."
        : whole ? "대화 원문에서도 찾지 못했어요." : "최근 " + (TURN_FIND_PAGES * 100) + "턴 안에서는 찾지 못했어요.";
    })().catch(recordPluginError);
    return box;
  }
  // 답이 이상했나요? (opened from the home): the way the answer went wrong on
  // top, under it the memories that fix it, each changed in place
  async function fixTab(pane, current) {
    const mode = FIXES.some(([k]) => k === fixMode) ? fixMode : "lost";
    const paper = el("div", { class: "ac2-v3-paper" });
    pane.append(el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "답이 이상했나요?"), el("div", { class: "ac2-help" }, "무엇이 이상했는지 고르면 고칠 기억을 바로 보여 줘요."))),
      fixGrid(mode), paper);
    setDirtyCheck(pane, () => calmDirty(paper));
    const chatId = (await chatInView()).id;
    if (!current()) return;
    if (!chatId) { paper.append(el("div", { class: "ac2-v3-empty" }, ERR_TEXT.chat_required)); return; }
    const dl = await bridge("/v2/deliveries/latest?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
    if (!current()) return;
    const delivery = dl.ok && dl.json && dl.json.delivery && !dl.json.delivery.none ? dl.json.delivery : null;
    const given = delivery ? (delivery.memories || []).filter(Boolean) : [];
    const givenIds = new Set(given.map((m) => m.id));
    const col = (title, note, ...kids) => el("div", { class: "ac2-v3-col" }, el("h2", { class: "ac2-v3-h" }, title), el("div", { class: "ac2-help" }, note), ...nodes(...kids));
    const rowsOf = (list, row) => (list.length ? calmRows(list.map((m) => calmRow(chatId, m, { home: true, ...row })), 12)
      : el("div", { class: "ac2-v3-empty" }, !dl.ok ? "이번 답의 기록을 읽지 못했어요. " + errText(dl)
        : delivery && delivery.read_error ? "기억 내용을 읽지 못했어요." : "이번 답에 넣은 기억이 없어요. 기억 화면에서 찾아 고칠 수 있어요."));
    const toMemories = el("div", { class: "ac2-row" }, sbtn("기억 화면에서 찾기", () => screenGo && screenGo("memories", () => { memorySub = "list"; memoryKind = ""; memKindV3 = ""; memViewV3 = "stream"; })));
    if (mode === "lost") {
      paper.append(col("잊어버린 기억 찾기", "이번 답에 넣지 않은 기억에서 찾아 ‘늘 넣기’를 누르면 다음 답부터 늘 넣어요. 기억에 없으면 대화 원문에서 찾아 그 턴을 다시 기억하게 할 수 있어요.",
        fixSearch(chatId, { placeholder: "잊어버린 내용을 적어 보세요", skip: (m) => givenIds.has(m.id), turns: true, row: { home: true, quick: "pin", acts: ["pin", "edit", "delete"] } })));
    } else if (mode === "wrong") {
      paper.append(col("이번 답에 넣은 기억", "틀린 것을 골라 바로 고쳐요. 고친 내용은 다음 답부터 들어가요.",
        rowsOf(given, { quick: "edit", acts: ["edit", "mute", "delete"] }), toMemories));
    } else if (mode === "done") {
      paper.append(col("이번 답에 넣은 기억", "약속, 계획, 할 일은 ‘끝남으로 표시’를 누르고, 그 밖의 기억은 ‘넣지 않기’를 누르면 다음 답부터 꺼내지 않아요.",
        rowsOf([...given].sort((a, b) => Number(openFact(b)) - Number(openFact(a)) || (Number(a.turn) || 0) - (Number(b.turn) || 0)), { quick: "done", acts: ["done", "mute", "edit", "delete"] }), toMemories));
    } else {
      paper.append(col("이번 답에 넣은 기억, 비밀부터", "‘몰라야 해요’를 눌러 누가 몰라야 하는지 정하면, 그 사람 앞에서는 꺼내지 않아요. 비밀은 가려 두었고 하나씩 볼 수 있어요.",
        rowsOf([...given].sort((a, b) => (memorySecret(a) ? 0 : 1) - (memorySecret(b) ? 0 : 1)), { quick: "aware", awareLabel: "몰라야 해요", acts: ["aware", "mute", "edit", "delete"] }), toMemories));
    }
  }

  // ---- UI v3 (2.0) slice 2: 기억 (rows that open in place, one search) and 인물 ----
  const KIND_V3 = { event: "사건", fact: "사실", view: "속마음" };
  // 비밀 is not one of Go's kinds: the rows read are narrowed here by what Go says of each.
  // 늘 넣기 and 넣지 않기 are the memories held so (m.hold): Go narrows them (hold=) and
  // counts them (holds); a 2.2 backend tells no holds, so its rows are narrowed here too
  const HOLD_V3 = { pin: "늘 넣기", mute: "넣지 않기" };
  const MEM_KINDS_V3 = [["", "전체"], ["event", "사건"], ["fact", "사실"], ["view", "속마음"], ["secret", "비밀"], ["pin", HOLD_V3.pin], ["mute", HOLD_V3.mute]];
  const MEM_NAMES_TOP = 8;
  // the 기억 screen's choices, kept while the settings stay loaded: the kind,
  // the name ({ chat, id, name }), the order (Go lists the newest turn first;
  // "asc" reads its pages from the end) and whether the stored turns are shown
  let memKindV3 = "", memWhoV3 = null, memSortV3 = "desc", memViewV3 = "stream";
  // the words searched for, shared by the top bar's boxes and the 기억 screen's
  let v3Query = "";
  const v3Finds = new Set();
  // the 기억 screen shown now: { alive(), run() } reads again with v3Query
  let v3FindSink = null;
  const v3SetQuery = (q, from) => {
    v3Query = q;
    for (const i of v3Finds) if (i !== from && i.value !== q) i.value = q;
  };
  // moving on inside a screen (another filter, another person): asks first
  // while the screen holds unsaved edits (openSettings puts its leave here)
  let screenLeave = (go) => go();
  // opens one memory in 기억, its row opened in place
  const openMemoryJump = (m, chatId) => { if (!screenGo) return undefined; memoryJump = jumpTo(m, chatId); return screenGo("memories"); };
  // [label, screen, the part of 설정, a heading to scroll to, words it is found by, the hold 기억 is narrowed to]
  const SETTING_FINDS = [
    [HOLD_V3.pin, "memories", "", "", "늘넣기 고정 pin", "pin"],
    [HOLD_V3.mute, "memories", "", "", "넣지않기 억제 빼 둠 mute", "mute"],
    ["자주 바꾸는 것", "settings", "often", "", "자주 바꾸는 것 빠른 설정 quick"],
    ["AI 모델 / 프리셋", "settings", "models", "", "ai 모델 프리셋 평론가 임베딩 연결 api 키 provider preset model"],
    ["기억 고르기 / 판정", "settings", "pick", "", "기억 고르기 판정 전처리 선별 decision"],
    ["답 도와주기 / 서사 가이드", "settings", "help", "", "답 도와주기 서사 가이드 출판사 입력 개선 입력 다듬기 narrative"],
    ["분량과 자리 / 예산 / 캐시", "settings", "amount", "", "분량 자리 예산 글자 위치 캐시 ttl 비밀 몫 전달 budget cache"],
    ["화면 / 밝기 / 채팅 화면 표시", "settings", "view", "", "화면 밝기 테마 다크 라이트 어둡게 밝게 채팅 화면 표시 hud theme"],
    ["연결 / 토큰", "settings", "link", "", "연결 토큰 백엔드 주소 url token"],
    ["관리 / 업데이트 / 초기화", "settings", "care", "", "관리 업데이트 초기화 진단 보고서 벡터 정비 db reset update"],
  ];
  // a heading that holds the words, scrolled into view once its screen has drawn it
  const scrollToText = (text, tries) => {
    const hit = [...document.querySelectorAll(".ac2-label,.ac2-h2,.ac2-cardhead h2")].find((e) => (e.textContent || "").includes(text));
    if (hit) { try { hit.scrollIntoView({ block: "center" }); } catch (_) {} return; }
    if (tries > 0) setTimeout(() => scrollToText(text, tries - 1), 300);
  };
  const settingJump = async (screen, sub, anchor, hold) => {
    if (!screenGo) return;
    const went = screenGo(screen, () => {
      if (sub) { settingsSection = settingsSectionMob = sub; settingsAsked = true; }
      // the words searched for named the filter: they are let go, so every memory held so is listed
      if (hold) { memorySub = "list"; memKindV3 = hold; memWhoV3 = null; memViewV3 = "stream"; v3SetQuery("", null); }
    });
    if (!went) return; // unsaved edits: the leave question is asked first
    await went;
    if (anchor && settingsTab === screen) scrollToText(anchor, 8);
  };
  // a name's mark: a person's first letter in a circle, a place or a thing as an icon in a rounded square
  const entKind = (type) => nodeCategory({ type: String(type || "").trim().toLowerCase() });
  const entAvatar = (n, large) => {
    const k = entKind(n.type);
    return el("span", { class: "ac2-v3-ava" + (large ? " ac2-v3-ava-l" : ""), ...(k === "person" ? {} : { "data-k": k }), "aria-hidden": "true" },
      k === "person" ? Array.from(String(n.name || "").trim())[0] || "?" : iconSvg(k === "place" ? "home" : "layers"));
  };
  // Which kinds of name a list shows: three boxes to tick, all on at first,
  // each with how many names of its kind there are. 목록 and 이름 정리 each
  // hold their own. count(rows) sets the numbers; onChange draws the list.
  const NAME_KINDS_V3 = [["person", "인물"], ["place", "장소"], ["other", "물건"]];
  function nameKindBar(onChange) {
    const on = { person: true, place: true, other: true }, counts = {};
    const draw = () => {
      for (const [k, label, b] of boxes) {
        b.setAttribute("aria-pressed", String(on[k]));
        b.replaceChildren(...nodes(on[k] ? iconSvg("check") : null, label + " ", el("b", {}, String(counts[k] || 0))));
      }
    };
    const boxes = NAME_KINDS_V3.map(([k, label]) => [k, label, el("button", { type: "button", class: "ac2-v3-chip", on: { click: () => { on[k] = !on[k]; draw(); onChange(); } } })]);
    const node = el("div", { class: "ac2-v3-chips ac2-v3-kinds", role: "group", "aria-label": "보여 줄 종류" }, ...boxes.map(([, , b]) => b));
    node.hidden = true; // until there is a name
    draw();
    return { node, shows: (n) => on[entKind(n.type)], none: () => !NAME_KINDS_V3.some(([k]) => on[k]),
      count: (rows) => { for (const [k] of NAME_KINDS_V3) counts[k] = rows.filter((n) => entKind(n.type) === k).length; draw(); } };
  }
  const NO_KIND_TEXT = "보여 줄 종류를 하나 이상 골라 주세요.";
  // whether an editor open under root (memRowV3's, or a calm row's) holds a change not saved
  const memDirty = (root) => typeof root.querySelectorAll === "function"
    && (calmDirty(root) || [...root.querySelectorAll(".ac2-editing")].some((e) => typeof e.editDirty === "function" && e.editDirty()));
  // one page of Go's newest-first rows turned to oldest turn first, each turn's rows in Go's order
  const turnAsc = (rows) => {
    const out = [];
    let run = [];
    for (const r of rows.slice().reverse()) {
      if (run.length && run[0].turn !== r.turn) { out.push(...run.reverse()); run = []; }
      run.push(r);
    }
    return out.concat(run.reverse());
  };

  // One memory as a row of the 기억 stream: a quiet label (kind, who or what),
  // its text and small tags. Pressed, it opens in place: what can be done with
  // it (nothing for a memory read from the parent chat, which says so), the
  // editor, the words it came from (evidenceBox, read when first opened), who
  // knows it (awarenessSection) and what was stored with it. A secret's text,
  // names, source and awareness stay off the page while the veil is on, until
  // this row is asked to show them.
  // o: { open, secret, turn (the turn in the label), picking(), picked, onPick(id, on), onGone(m, remade), onHold(m, was) }
  function memRowV3(chatId, m, o) {
    o = o || {};
    const readOnly = !!m.inherited;
    const secret = memorySecret(m) || !!o.secret;
    const item = el("div", { class: "ac2-v3-row ac2-v3-mem", "data-memory-id": String(m.id) });
    const slot = el("div", { class: "ac2-v3-rowslot" });
    const note = msgBox();
    let open = !!o.open, shown = !(secret && graphMask), gone = false;
    // read from Go once the row is open and shown, kept while the row lives
    let evidence = null, awareHome = null, spoilerMasked = false;
    const say = (text, ok) => { slot.replaceChildren(note.node); note.show(text, ok); };
    const detailPath = () => "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1";
    const write = async (path, req) => {
      try { return await oneWrite(() => bridge(path, { method: "POST", body: JSON.stringify(req) }), null, item); } catch (_) { return { ok: false, kind: "failed" }; }
    };
    // a row no longer on the page: the views shown now are read again
    const settle = async () => { if (!item.isConnected) return refreshShown(); draw(); return undefined; };
    const goneNote = (text) => { gone = true; item.setAttribute("data-open", "false"); item.replaceChildren(el("div", { class: "ac2-help", style: "padding:10px 4px" }, text)); };
    const editing = () => !!slot.querySelector(".ac2-editing");
    const holdIt = async (hold, undo) => {
      if (writing) { if (item.isConnected) busyHere(slot); else toast(BUSY_TEXT); return; }
      const was = m.hold || "";
      if (!editing()) slot.replaceChildren();
      const r = await write("/v2/memories/hold", { chat_id: chatId, id: m.id, hold });
      if (!r.ok) { if (item.isConnected && !editing()) say(errText(r), false); else toast(errText(r)); return; }
      m.hold = hold;
      const here = item.isConnected;
      await settle();
      if (here && o.onHold) await o.onHold(m, was);
      toast(undo ? "되돌렸어요." : CALM_HOLD_DONE[hold], undo ? [] : [["되돌리기", () => holdIt(was, true)]]);
    };
    const restore = async (text) => {
      if (writing) return toast(BUSY_TEXT);
      const r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, body: text });
      if (!r.ok) return toast("되돌리지 못했어요. " + errText(r));
      m.body = String(text).trim();
      await settle();
      return toast("되돌렸어요.");
    };
    // the editor: the body, and the record's other fields by ID (read when it
    // opens). Only what the user changed from what it showed is sent, so a
    // row drawn before another save ended cannot write old values back.
    const edit = () => {
      if (busyHere(slot)) return;
      const text = el("textarea", { class: "ac2-area ac2-wide", rows: "3", "aria-label": "기억 내용" });
      text.value = m.body || "";
      let bodyWas = text.value, sent = false, mine = false, sentBody = null, sentFields = null;
      const tell = msgBox();
      const more = el("div", { class: "ac2-field" });
      const fields = []; // [key, input, the value shown, a name field's id -> name]
      if (m.turn_id) (async () => {
        const namesRead = bridge("/v2/names?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
        const d = await bridge(detailPath(), { method: "GET" });
        // the stored body, unless the user already typed or this editor already saved
        if (d.ok && d.json && d.json.memory && !sent) {
          const stored = d.json.memory;
          if (text.value === bodyWas && typeof stored.body === "string") text.value = bodyWas = m.body = stored.body;
        }
        const ns = await namesRead;
        if (!d.ok || !d.json || !ns.ok || !ns.json) { more.replaceChildren(el("div", { class: "ac2-help" }, "다른 칸은 읽지 못해 내용만 고칠 수 있어요.")); return; }
        const raw = d.json.memory || {}, names = (ns.json.names || []).filter((n) => !n.inherited || raw.about === n.id || raw.owner === n.id);
        const nameField = (key, label) => {
          const labels = Object.fromEntries(names.map((n) => [n.id, n.name]));
          if (raw[key] && !labels[raw[key]]) labels[raw[key]] = (d.json.labels && d.json.labels[raw[key]]) || raw[key];
          const s = el("select", { "aria-label": label }, el("option", { value: "" }, "없음"), ...Object.entries(labels).map(([id, name]) => el("option", { value: id }, name)));
          s.value = raw[key] || "";
          fields.push([key, s, raw[key] || "", labels]);
          return el("label", { class: "ac2-help" }, label, s);
        };
        const textField = (key, label) => {
          const i = el("input", { "aria-label": label });
          i.value = raw[key] || "";
          fields.push([key, i, raw[key] || ""]);
          return el("label", { class: "ac2-help" }, label, i);
        };
        const rows = raw.kind === "fact" ? [nameField("about", "누구/무엇에 대한"), textField("mode", "종류"), textField("slot", "항목"), textField("terms", "조건"), textField("status", "상태"), textField("scope", "적용 범위")]
          : raw.kind === "view" ? [nameField("owner", "누구의 생각"), nameField("about", "누구/무엇에 대한"), textField("aspect", "생각의 갈래")]
          : raw.kind === "event" ? [textField("time", "때"), textField("setting", "상황"), textField("outcome", "결과")] : [];
        more.replaceChildren(...(rows.length ? [el("div", { class: "ac2-label" }, "다른 칸"), ...rows, el("div", { class: "ac2-help" }, "비우면 그 칸을 지워요. 비밀 표시, 근거/연결, 효과는 여기서 고치지 않아요.")] : []));
      })().catch(recordPluginError);
      const save = async () => {
        if (writing) return tell.show(mine ? "앞의 저장이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
        tell.clear();
        const req = { chat_id: chatId, id: m.id };
        const before = bodyWas;
        if (text.value !== bodyWas) req.body = text.value;
        const changed = fields.filter(([, input, was]) => input.value !== was).map((f) => [f, f[1].value]);
        if (changed.length) req.patch = Object.fromEntries(changed.map(([f, value]) => [f[0], value]));
        if (req.body === undefined && !req.patch) return slot.replaceChildren(); // nothing changed
        sent = mine = true;
        // the leave question holds nothing back for the exact values on their way
        sentBody = text.value;
        sentFields = fields.map((f) => f[1].value);
        let r;
        try { r = await write("/v2/memories/edit", req); } finally { mine = false; sentBody = sentFields = null; }
        if (!r.ok) return tell.show(errText(r), false);
        if (req.body !== undefined) { m.body = req.body.trim(); bodyWas = req.body; }
        // a name field shows its name, as the list does
        for (const [f, value] of changed) {
          const [key, , , labels] = f;
          m[key] = labels ? (value ? labels[value] || value : "") : value;
          f[2] = value; // a later save in this editor compares with what was saved
        }
        if (panel.editDirty()) return tell.show("저장했어요. 그 뒤에 고친 내용은 아직 저장하지 않았어요.", true); // typed while it was sent
        slot.replaceChildren();
        await settle();
        return toast("고쳤어요. 다음 답부터 고친 내용을 넣어요.", req.body !== undefined && !req.patch ? [["되돌리기", () => restore(before)]] : []);
      };
      const panel = el("div", { class: "ac2-panel ac2-editing" },
        el("div", { class: "ac2-help" }, "기억 내용"), text, more,
        el("div", { class: "ac2-help" }, "저장하면 다음 답부터 고친 내용이 들어가요. 효과 값과 비밀 정보, 원래 근거는 그대로예요. 이 채팅에서 갈라진 분기 채팅도 이 기억을 함께 읽어요."),
        tell.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? tell.show("저장이 끝난 뒤 닫을 수 있어요.", false) : slot.replaceChildren()) } }, "취소")));
      panel.editDirty = () => text.value !== (sentBody !== null ? sentBody : bodyWas)
        || fields.some((f, i) => f[1].value !== (sentFields && i < sentFields.length ? sentFields[i] : f[2]));
      slot.replaceChildren(panel);
      try { text.focus(); } catch (_) {}
    };
    const remove = () => {
      if (editing()) return toast("고치던 내용을 저장하거나 취소한 뒤에 지울 수 있어요.");
      return askHere(slot, "이 기억을 지울까요? 되돌릴 수 없어요. 다음 답부터 넣지 않고, 효과와 비밀 정보도 함께 지워져요. 이 채팅에서 갈라진 분기 채팅에서도 사라지고, 이 턴의 마지막 기억이면 그 턴은 다시 만들어요.", "지우기", async () => {
        const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id }) });
        if (!r.ok) return r;
        const remade = (r.json && r.json.remade) || [];
        if (!item.isConnected) await refreshShown();
        else {
          goneNote(remade.length ? remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요." : "지웠어요.");
          if (o.onGone) await o.onGone(m, remade);
        }
        return r;
      });
    };
    const reveal = () => { shown = true; draw(); };
    const draw = () => {
      if (gone) return;
      // while the text is veiled, who or what it is about stays off the page too
      const who = shown && !spoilerMasked ? [m.owner ? m.owner + "의 생각" : "", m.about, m.slot].filter(Boolean).join(", ") : "";
      const label = [o.turn && m.turn ? m.turn + "턴" : "", KIND_V3[m.kind] || KIND_TEXT[m.kind] || m.kind || "", who].filter(Boolean).join(", ");
      const tags = nodes(secret ? tag("비밀", "vio") : null, m.hold === "pin" ? tag("고정", "acc") : null, m.hold === "mute" ? tag("빼 둠", "warn") : null,
        readOnly ? tag("이어받음") : null, m.replaced ? tag("바뀐 값") : null);
      const tone = secret ? "berry" : KIND_DOT[m.kind] || "";
      const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": String(open), on: { click: () => {
        open = !open;
        if (!open && evidence?.spoilerMasked) { evidence = null; awareHome = null; }
        draw();
      } } },
        el("i", { class: "ac2-v3-rowdot", ...(tone ? { "data-tone": tone } : {}), "aria-hidden": "true" }),
        el("span", { class: "ac2-v3-rowmain" },
          el("span", { class: "ac2-v3-memlabel" }, label),
          shown && !spoilerMasked ? el("span", { class: "ac2-v3-rowtext" }, m.body || "")
            : el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), spoilerMasked ? "배역 스포일러 (가려 둠)" : "비밀 기억 (가려 둠)"),
          tags.length ? el("span", { class: "ac2-v3-rowmeta" }, ...tags) : null));
      // 여러 개 고르기: a box on the row (never on a memory read from the parent chat)
      let pick = null;
      if (o.picking && o.picking()) {
        pick = el("input", { type: "checkbox", class: "ac2-check", "aria-label": (m.turn ? m.turn + "턴 " : "") + "기억 고르기" });
        pick.disabled = readOnly;
        pick.checked = !readOnly && o.picked.has(m.id);
        pick.addEventListener("change", () => o.onPick(m.id, pick.checked));
      }
      let openTop = null, openRest = null;
      if (open && !shown) {
        openTop = el("div", { class: "ac2-v3-memopen" }, el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "비밀 기억이라 내용과 근거를 가려 두었어요."),
          el("div", { class: "ac2-acts" }, sbtn("보기", reveal)));
      } else if (open) {
        openTop = spoilerMasked ? null : el("div", { class: "ac2-v3-memopen" }, readOnly
          ? el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "부모 채팅에서 이어받은 기억이라 여기서는 읽기만 해요.")
          : el("div", { class: "ac2-acts", role: "group", "aria-label": "이 기억으로 할 일" }, sbtn("고치기", edit),
            sbtn(m.hold === "pin" ? "고정 풀기" : "늘 넣기", () => holdIt(m.hold === "pin" ? "" : "pin")),
            sbtn(m.hold === "mute" ? "다시 넣기" : "넣지 않기", () => holdIt(m.hold === "mute" ? "" : "mute")),
            sbtn("지우기", remove, "ac2-danger")));
        if (!evidence && m.turn_id) {
          const home = el("div", { class: "ac2-v3-memsec" });
          home.hidden = true;
          awareHome = home;
          // a memory read from the parent chat keeps its awareness read only, whatever Go's row says
          evidence = evidenceBox(chatId, m, false, { masked: () => {
            if (!item.isConnected) return;
            spoilerMasked = true;
            slot.replaceChildren();
            home.replaceChildren();
            home.hidden = true;
            draw();
          }, unmasked: () => {
            if (!spoilerMasked || !item.isConnected) return;
            spoilerMasked = false;
            draw();
          }, aware: (aw) => {
            home.replaceChildren(el("h4", { class: "ac2-v3-sech" }, "누가 알고 있나"), awarenessSection(chatId, m, readOnly ? { ...aw, editable: false } : aw));
            home.hidden = false;
          } });
        }
        const rows = spoilerMasked ? [] : memoryDetails(m);
        openRest = el("div", { class: "ac2-v3-memopen" },
          evidence ? el("div", { class: "ac2-v3-memsec" }, el("h4", { class: "ac2-v3-sech" }, "이 말에서 나왔어요"), evidence) : null,
          awareHome,
          rows.length ? el("div", { class: "ac2-v3-memsec" }, el("h4", { class: "ac2-v3-sech" }, "함께 적어 둔 것"),
            el("div", { class: "ac2-v3-kvs" }, ...rows.map(([k, v]) => el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, k), el("span", {}, v))))) : null);
      }
      item.setAttribute("data-open", String(open));
      item.setAttribute("data-secret", String(secret));
      item.setAttribute("data-hold", m.hold || "");
      item.replaceChildren(...nodes(el("div", { class: "ac2-v3-rowline" }, pick, head), openTop, slot, openRest));
    };
    // shown for a moment as the one asked for
    item.flash = (scroll) => {
      item.classList.toggle("ac2-v3-flash", true);
      if (scroll) { try { item.scrollIntoView({ block: "center" }); } catch (_) {} }
      setTimeout(() => item.classList.toggle("ac2-v3-flash", false), 1600);
    };
    item.redraw = draw;
    draw();
    return item;
  }

  // 기억 (UI v3): the chat's memories as one stream by turn, newest first (or
  // oldest first), narrowed by kind, by a name or to the secrets; a row opens
  // in place. With words in the search (this screen's box and the top bar's
  // are one) the screen answers in parts: the names that match (/v2/names),
  // the memories Go finds (/v2/memories?q=), the stored turns that hold the
  // words (the newest 100, read once) and the settings they name. From 1080px
  // the filters sit in a column on the left; under it they sit over the stream.
  async function memoriesV3(pane, current) {
    // taken before anything can end this early, so it never opens a memory later
    const jump = memoryJump;
    memoryJump = null;
    const msg = msgBox();
    const open = await chatInView();
    if (!current()) return;
    const chatId = open.id;
    if (!chatId) { pane.append(msg.node); msg.show(ERR_TEXT.chat_required, false); return; }
    const enc = encodeURIComponent(chatId);
    // a memory another screen asked to open (of this chat only): every filter is let go so its row is there
    let pending = jump && (!jump.chatId || jump.chatId === chatId) ? jump : null;
    if (pending) { memKindV3 = ""; memWhoV3 = null; memSortV3 = "desc"; memViewV3 = "stream"; v3SetQuery("", null); }
    if (memWhoV3 && memWhoV3.chat !== chatId) memWhoV3 = null;
    // a memory opened as the parent chat's stays read only in this list, also when it is drawn again
    let readOnlyId = null;
    // holdCount: Go's holds, null from a backend that tells none (2.2)
    let names = null, namesFail = false, namesOpen = false, kindCount = {}, holdCount = null;
    let consumed = 0, total = -1, shownCount = 0, lastTurn = null, reads = 0, jumpPages = 0, secretPages = 0;
    let picking = false, pickRev = 0;
    const picked = new Set();
    for (const i of [...v3Finds]) if (!i.isConnected) v3Finds.delete(i); // boxes of a screen left
    const find = el("input", { type: "search", placeholder: "기억, 인물, 대화 찾기", "aria-label": "기억, 인물, 대화 찾기", enterkeyhint: "search" });
    find.value = v3Query;
    v3Finds.add(find);
    const side = el("aside", { class: "ac2-v3-memside", "aria-label": "기억 거르기" });
    const top = el("div", { class: "ac2-v3-memtop", role: "group", "aria-label": "기억 거르기" });
    const viewBar = el("div", { class: "ac2-v3-memtools", role: "toolbar", "aria-label": "보기" });
    const count = el("span", { class: "ac2-help", role: "status" });
    const list = el("div", { class: "ac2-v3-rows ac2-v3-tl" });
    const more = sbtn("더 보기", () => load(false).catch(recordPluginError));
    more.hidden = true;
    const entBox = el("section", { class: "ac2-v3-findsec" }), turnsBox = el("section", { class: "ac2-v3-findsec" }), setBox = el("section", { class: "ac2-v3-findsec" });
    entBox.hidden = turnsBox.hidden = setBox.hidden = true;
    const memHead = el("h3", { class: "ac2-v3-sech" }, "기억");
    memHead.hidden = true;
    const memSec = el("section", { class: "ac2-v3-findsec" }, memHead, list, el("div", { class: "ac2-row" }, more));
    const streamCol = el("div", { class: "ac2-section ac2-v3-stream", "data-find": "false" }, entBox, memSec, turnsBox, setBox);
    const rawCol = el("div", { class: "ac2-section" });
    rawCol.hidden = true;
    const pickSlot = el("div", { class: "ac2-v3-pickslot" });
    const pickBar = el("div", { class: "ac2-v3-pickbar", role: "group", "aria-label": "고른 기억" });
    pickBar.hidden = true;
    const dirty = () => memDirty(pane);
    // another filter, order or search draws the stream again: asked first while an editor holds a change
    const change = (apply) => screenLeave(() => { if (apply) apply(); drawFilters(); return load(true).catch(recordPluginError); });
    const setKind = (k) => change(() => { memKindV3 = k; memViewV3 = "stream"; });
    // a name: its memories are the ones Go finds by it (the search box is emptied; pressed again, the name is let go)
    const setWho = (n) => change(() => {
      memWhoV3 = n && !(memWhoV3 && memWhoV3.id === n.id && !v3Query.trim()) ? { chat: chatId, id: n.id, name: n.name } : null;
      memViewV3 = "stream";
      if (v3Query) v3SetQuery("", null);
    });
    const setSort = (k) => (k === memSortV3 ? undefined : change(() => { memSortV3 = k; }));
    const setView = (k) => change(() => { memViewV3 = k; });
    const setPicking = (on) => {
      if (writing) return toast(BUSY_TEXT);
      picking = on;
      picked.clear();
      pickRev++;
      pickSlot.replaceChildren();
      drawPick();
      drawFilters();
      for (const r of [...list.children]) if (typeof r.redraw === "function") r.redraw();
      return undefined;
    };
    const onPick = (id, on) => {
      if (picked.has(id) === on) return;
      if (on) picked.add(id); else picked.delete(id);
      pickRev++;
      if (!(activeBox && pickSlot.contains(activeBox))) pickSlot.replaceChildren(); // a question about the earlier choice
      drawPick();
    };
    const removeSome = () => {
      const ids = [...picked], rev = pickRev;
      if (!ids.length) return;
      askHere(pickSlot, "고른 기억 " + ids.length + "개를 지울까요? 되돌릴 수 없어요. 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 한 턴의 기억을 모두 지우면 그 턴은 다시 만들어요(기억을 만드는 모델을 한 번 불러 비용이 들어요).", "지우기", async () => {
        if (rev !== pickRev) return undefined; // the choice changed: nothing is deleted
        const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, ids }) });
        if (r.ok) {
          if (list.isConnected) await load(true); else await refreshShown();
          const remade = (r.json && r.json.remade) || [];
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요.", true);
        }
        return r;
      });
    };
    const drawPick = () => {
      pickBar.hidden = !picking;
      if (!picking) return pickBar.replaceChildren();
      const del = sbtn("지우기", removeSome, "ac2-danger");
      del.disabled = !picked.size;
      return pickBar.replaceChildren(el("div", { class: "ac2-v3-pickline" }, el("b", {}, picked.size + "개 골랐어요"), el("span", { class: "ac2-v3-gap" }), del, sbtn("끝내기", () => setPicking(false))), pickSlot);
    };
    // the filters, drawn twice from one state (the column of a wide screen, the
    // rows over the stream of a narrow one), and the view bar, drawn once
    const kindN = (k) => (k === "secret" ? null : HOLD_V3[k] ? (holdCount ? Number(holdCount[k]) || 0 : null) : k ? kindCount[k] || 0 : (kindCount.event || 0) + (kindCount.fact || 0) + (kindCount.view || 0));
    const drawFilters = () => {
      const q = v3Query.trim();
      const ranked = (names || []).slice().sort((a, b) => (Number(b.memories) || 0) - (Number(a.memories) || 0));
      const whoOn = (n) => !q && !!memWhoV3 && memWhoV3.id === n.id;
      const sideItem = (label, pressed, run, n, icon) => el("button", { type: "button", class: "ac2-v3-sideitem", "aria-pressed": String(!!pressed), on: { click: run } },
        icon ? iconSvg(icon) : null, el("span", {}, label), n === null || n === undefined ? null : el("b", {}, String(n)));
      const rest = ranked.length - MEM_NAMES_TOP;
      side.replaceChildren(...nodes(
        el("div", { class: "ac2-v3-sideh" }, "종류"),
        ...MEM_KINDS_V3.map(([k, label]) => sideItem(label, memViewV3 === "stream" && k === memKindV3, () => setKind(k), kindN(k), k === "secret" ? "lock" : "")),
        el("div", { class: "ac2-v3-sideh" }, "나온 이름"),
        names === null ? el("div", { class: "ac2-help", style: "padding:4px 10px" }, "읽는 중...")
          : !ranked.length ? el("div", { class: "ac2-help", style: "padding:4px 10px" }, namesFail ? "이름 목록을 읽지 못했어요." : "아직 나온 이름이 없어요.") : null,
        ...(namesOpen ? ranked : ranked.slice(0, MEM_NAMES_TOP)).map((n) => sideItem(n.name, whoOn(n), () => setWho(n), n.memories ?? 0)),
        rest > 0 ? sideItem(namesOpen ? "접기" : "+" + rest + "개 더 보기", false, () => { namesOpen = !namesOpen; drawFilters(); }) : null));
      const chip = (label, pressed, run, n, icon) => el("button", { type: "button", class: "ac2-v3-chip", "aria-pressed": String(!!pressed), on: { click: run } },
        icon ? iconSvg(icon) : null, label, n === null || n === undefined ? null : el("b", {}, String(n)));
      const whoSel = el("select", { "aria-label": "나온 이름" }, el("option", { value: "" }, "이름 전체"), ...ranked.map((n) => el("option", { value: n.id }, n.name + " (" + (n.memories ?? 0) + ")")));
      whoSel.value = !q && memWhoV3 && ranked.some((n) => n.id === memWhoV3.id) ? memWhoV3.id : "";
      whoSel.addEventListener("change", () => {
        const n = ranked.find((x) => x.id === whoSel.value);
        return n ? setWho(n) : change(() => { memWhoV3 = null; });
      });
      top.replaceChildren(
        el("div", { class: "ac2-v3-chips", role: "group", "aria-label": "종류" }, ...MEM_KINDS_V3.map(([k, label]) => chip(label, memViewV3 === "stream" && k === memKindV3, () => setKind(k), kindN(k), k === "secret" ? "lock" : ""))),
        el("div", { class: "ac2-v3-chips" }, whoSel));
      // how the stream is shown, beside the heading on every width
      viewBar.replaceChildren(
        el("div", { class: "ac2-v3-seg ac2-v3-seg-s", role: "group", "aria-label": "정렬" },
          ...[["desc", "최근 턴부터"], ["asc", "첫 턴부터"]].map(([k, label]) => el("button", { type: "button", "aria-pressed": String(k === memSortV3), on: { click: () => setSort(k) } }, label))),
        chip(graphMask ? "비밀 가리기" : "비밀 보이기", graphMask, () => change(() => { graphMask = !graphMask; }), null, "lock"),
        chip("여러 개 고르기", picking, () => setPicking(!picking), null, "check"),
        chip("대화 원문", memViewV3 === "raw", () => setView(memViewV3 === "raw" ? "stream" : "raw"), null, "chats"));
    };
    // the search's other parts
    const openPerson = (id) => (screenGo ? screenGo("people", () => { peopleSub = "list"; peopleSel.set(chatId, id); peopleOpenAsk = true; }) : undefined);
    const drawEnts = (q) => {
      entBox.hidden = !q;
      if (!q) return entBox.replaceChildren();
      const tokens = queryTokens(q);
      const hits = (names || []).filter((n) => {
        const shown = [n.name, ...(n.aliases || []), n.identity, n.person_uid].join("\n").toLowerCase();
        return tokens.every((tok) => shown.includes(tok));
      }).slice(0, 12);
      return entBox.replaceChildren(el("h3", { class: "ac2-v3-sech" }, "인물과 사물"),
        names === null ? el("div", { class: "ac2-help" }, "읽는 중...")
          : hits.length ? el("div", { class: "ac2-v3-ents" }, ...hits.map((n) => el("button", { type: "button", class: "ac2-v3-ent", title: n.name + " 열기", on: { click: () => openPerson(n.id) } },
            entAvatar(n), el("span", {}, n.name), el("small", {}, (NAME_TYPE[String(n.type || "").trim().toLowerCase()] || "이름") + ", 기억 " + (n.memories ?? 0) + "개"))))
            : el("div", { class: "ac2-help" }, namesFail ? "이름 목록을 읽지 못했어요." : "맞는 인물이나 사물이 없어요."));
    };
    // the newest 100 stored turns, read once for this screen (a failed read is tried again)
    let turnCache = null, turnReads = 0;
    const readTurns = () => {
      if (!turnCache) {
        const mine = (async () => {
          const base = "/v2/chats/turns?chat_id=" + enc;
          const head = await bridge(base + "&offset=1000000000&limit=1", { method: "GET" });
          if (!head.ok) return { err: head };
          const all = Number(head.json && head.json.total) || 0;
          if (!all) return { turns: [], total: 0 };
          const start = Math.max(0, all - 100);
          const r = await bridge(base + "&offset=" + start + "&limit=" + (all - start), { method: "GET" });
          if (!r.ok) return { err: r };
          return { turns: ((r.json && r.json.turns) || []).slice().reverse(), total: all };
        })().then((v) => { if (v.err && turnCache === mine) turnCache = null; return v; });
        turnCache = mine;
      }
      return turnCache;
    };
    const turnHit = (t, texts, which, needle) => {
      const text = texts[which], at = text.toLowerCase().indexOf(needle), from = Math.max(0, at - 40), to = at + needle.length + 90;
      const full = el("div", { class: "ac2-v3-rowopen" }, el("div", { class: "ac2-help" }, "사용자"), el("div", { class: "ac2-text" }, texts[0]), el("div", { class: "ac2-help" }, "응답"), el("div", { class: "ac2-text" }, texts[1]));
      full.hidden = true;
      const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": "false", on: { click: () => { full.hidden = !full.hidden; head.setAttribute("aria-expanded", String(!full.hidden)); } } },
        el("span", { class: "ac2-v3-turnbadge" }, t.turn + "턴"),
        el("span", { class: "ac2-v3-rowmain" },
          el("span", { class: "ac2-v3-rowtext" }, (from > 0 ? "…" : "") + text.slice(from, at), el("mark", { class: "ac2-v3-mark" }, text.slice(at, at + needle.length)), text.slice(at + needle.length, to) + (text.length > to ? "…" : "")),
          el("span", { class: "ac2-v3-rowmeta" }, (which ? "응답" : "사용자") + ", 기억 " + (t.memories ?? 0) + "개" + (t.inherited ? ", 부모 채팅에서 읽음" : ""))));
      return el("div", { class: "ac2-v3-row" }, el("div", { class: "ac2-v3-rowline" }, head), full);
    };
    const drawTurns = async (q) => {
      const mine = ++turnReads;
      turnsBox.hidden = !q;
      if (!q) { turnsBox.replaceChildren(); return; }
      const hits = el("div", { class: "ac2-v3-rows" }), tell = el("div", { class: "ac2-help", role: "status" }, "대화 원문에서 찾고 있어요...");
      turnsBox.replaceChildren(el("h3", { class: "ac2-v3-sech" }, "대화 원문", sbtn("대화 원문 모두 보기", () => setView("raw"))), tell, hits);
      const v = await readTurns();
      if (mine !== turnReads || !turnsBox.isConnected) return;
      if (v.err) { tell.textContent = errText(v.err); return; }
      const tokens = queryTokens(q);
      let found = 0;
      for (const t of v.turns) {
        const hit = turnSearchHit(t, tokens);
        if (!hit) continue;
        if (++found > 8) break;
        hits.append(turnHit(t, hit.texts, hit.which, hit.needle));
      }
      const scope = v.total > 100 ? " 최근 100턴 안에서 찾았어요." : "";
      tell.textContent = found > 8 ? "그 말이 나온 턴을 최근 것부터 8개 보여 줘요." + scope : found ? "그 말이 나온 턴 " + found + "개예요." + scope
        : v.total > 100 ? "최근 100턴 안에서는 찾지 못했어요." : "대화 원문에서는 찾지 못했어요.";
    };
    const drawSets = (q) => {
      const needle = q.toLowerCase();
      const hits = q ? SETTING_FINDS.filter(([label, , , , words]) => (label + " " + words).toLowerCase().includes(needle)) : [];
      setBox.hidden = !hits.length;
      setBox.replaceChildren(...(hits.length ? [el("h3", { class: "ac2-v3-sech" }, "설정"), el("div", { class: "ac2-v3-ents" }, ...hits.map(([label, screen, sub, anchor, , hold]) =>
        el("button", { type: "button", class: "ac2-v3-ent ac2-v3-setjump", on: { click: () => settingJump(screen, sub, anchor, hold).catch(recordPluginError) } }, iconSvg("system"), el("span", {}, label))))] : []));
    };
    const drawFinds = (q) => {
      streamCol.setAttribute("data-find", String(!!q));
      memHead.hidden = !q;
      drawEnts(q);
      drawSets(q);
      drawTurns(q).catch(recordPluginError);
    };
    // whether the rows Go sends are narrowed here: the secrets, and a hold a 2.2 backend does not know
    const narrowed = () => memKindV3 === "secret" || (!!HOLD_V3[memKindV3] && !holdCount);
    const drawCount = () => {
      const q = v3Query.trim(), who = !q && memWhoV3 ? memWhoV3.name : "", hold = HOLD_V3[memKindV3];
      count.textContent = total < 0 ? "" : narrowed() ? (hold || "비밀") + " 기억 " + shownCount + "개" + (consumed < total ? " (읽은 " + consumed + "개 가운데)" : "")
        : (who ? who + ", " : "") + (hold ? hold + " " : "") + "기억 " + total + "개" + (q || who ? " 찾음" : "");
    };
    const emptyText = () => (v3Query.trim() ? "그 말이 들어간 기억은 없어요." : memWhoV3 ? "이 이름이 나온 기억이 없어요." : memKindV3 === "secret" ? "누군가에게 숨긴 기억이 없어요."
      : memKindV3 === "pin" ? "늘 넣기로 고정한 기억이 없어요." : memKindV3 === "mute" ? "넣지 않기로 뺀 기억이 없어요."
      : memKindV3 ? KIND_V3[memKindV3] + " 기억이 아직 없어요." : "이 채팅에는 아직 기억이 없어요.");
    const turnHead = (m) => el("div", { class: "ac2-v3-group ac2-v3-turnhead" }, m.turn + "턴" + (m.date ? ", " + m.date : ""));
    // a row deleted: the counts follow; a turn made again is read again
    const onGone = async (m, remade) => {
      if (picked.delete(m.id)) pickRev++;
      if (remade.length) {
        await load(true);
        msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요.", true);
        return;
      }
      // the pages read so far hold one fewer; a read on its way used the old offsets
      reads++;
      consumed = Math.max(0, consumed - 1);
      total = Math.max(0, total - 1);
      shownCount = Math.max(0, shownCount - 1);
      if (holdCount && HOLD_V3[m.hold]) holdCount[m.hold] = Math.max(0, (Number(holdCount[m.hold]) || 0) - 1);
      if (kindCount && m.kind && kindCount[m.kind] != null) kindCount[m.kind] = Math.max(0, (Number(kindCount[m.kind]) || 0) - 1);
      more.disabled = false;
      more.hidden = consumed >= total;
      drawFilters();
      drawPick();
      drawCount();
    };
    // a row held or let go: the counts follow, and a list of the memories held
    // so is read again, but never over an editor that holds a change (the row
    // then stays as it is now, and only the numbers move)
    const onHold = (m, was) => {
      if (holdCount) {
        for (const [k, by] of [[was, -1], [m.hold, 1]]) if (HOLD_V3[k]) holdCount[k] = Math.max(0, (Number(holdCount[k]) || 0) + by);
        drawFilters();
      }
      if (!HOLD_V3[memKindV3]) return undefined;
      if (!dirty()) return load(true).catch(recordPluginError);
      const by = (m.hold === memKindV3 ? 1 : 0) - (was === memKindV3 ? 1 : 0);
      shownCount = Math.max(0, shownCount + by);
      if (holdCount) { consumed = Math.max(0, consumed + by); total = Math.max(0, total + by); }
      return drawCount();
    };
    const fail = (res) => { pending = null; more.hidden = true; msg.show(errText(res), false); };
    const load = async (reset) => {
      const mine = ++reads; // only the latest read draws
      msg.clear();
      if (current()) setDirtyCheck(pane, dirty);
      const raw = memViewV3 === "raw";
      streamCol.hidden = raw;
      rawCol.hidden = !raw;
      if (raw) {
        // the stored turns, each of which can be made into memories again
        if (!rawCol.children.length) rawCol.append(el("div", { class: "ac2-row" }, sbtn("기억으로 돌아가기", () => setView("stream"))), memoryTurnsBox(chatId));
        return undefined;
      }
      rawCol.replaceChildren();
      const q = v3Query.trim();
      const want = q || (memWhoV3 ? memWhoV3.name : "");
      const hold = HOLD_V3[memKindV3] ? memKindV3 : "";
      const kind = memKindV3 === "secret" || hold ? "" : memKindV3;
      const base = "/v2/memories?chat_id=" + enc + "&q=" + encodeURIComponent(want) + (kind ? "&kind=" + kind : "") + (hold ? "&hold=" + encodeURIComponent(hold) : "");
      const holdsOf = (v) => (v && v.holds && typeof v.holds === "object" ? { ...v.holds } : null);
      more.disabled = true;
      try {
        const done = reset ? 0 : consumed;
        let all = reset ? -1 : total, from = done, size = MEM_PAGE, kinds = null, holds;
        if (memSortV3 === "asc") {
          // oldest first: Go's list is newest first, so its pages are read from the end
          if (all < 0) {
            const head = await bridge(base + "&offset=0&limit=1", { method: "GET" });
            if (mine !== reads) return undefined;
            if (!head.ok) return fail(head);
            all = Number(head.json && head.json.total) || 0;
            kinds = (head.json && head.json.kinds) || null;
            holds = holdsOf(head.json);
          }
          size = Math.max(0, Math.min(MEM_PAGE, all - done));
          from = all - done - size;
        }
        let rows = [];
        if (size > 0) {
          const res = await bridge(base + "&offset=" + from + "&limit=" + size, { method: "GET" });
          if (mine !== reads) return undefined;
          if (!res.ok) return fail(res);
          const v = res.json || {};
          rows = Array.isArray(v.memories) ? v.memories.filter(Boolean) : [];
          all = Number(v.total) || 0;
          kinds = v.kinds || kinds;
          holds = holdsOf(v);
          if (memSortV3 === "asc") rows = turnAsc(rows);
        }
        if (kinds) kindCount = kinds;
        if (holds !== undefined) holdCount = holds;
        if (reset) {
          list.replaceChildren();
          lastTurn = null;
          shownCount = 0;
          secretPages = 0;
          picked.clear();
          pickRev++;
          if (!(activeBox && pickSlot.contains(activeBox))) pickSlot.replaceChildren();
          drawFinds(q);
        }
        consumed = done + rows.length;
        total = Math.max(all, 0);
        for (const row of rows) {
          const asked = pending && pending.id === row.id ? pending : null;
          if (asked) { pending = null; if (asked.readOnly) readOnlyId = row.id; }
          const m = row.id === readOnlyId ? { ...row, inherited: true } : row;
          if (narrowed() && !(hold ? m.hold === hold : memorySecret(m))) continue;
          if (m.turn !== lastTurn) { list.append(turnHead(m)); lastTurn = m.turn; }
          // the one asked for opens in place; a secret one stays veiled until its row is asked to show it
          const node = memRowV3(chatId, m, { open: !!asked, secret: !!(asked && asked.secret), picking: () => picking, picked, onPick, onGone, onHold });
          list.append(node);
          shownCount++;
          if (asked) setTimeout(() => { if (node.isConnected) node.flash(true); }, 0);
        }
        more.hidden = !rows.length || consumed >= total;
        if (!shownCount && more.hidden) list.replaceChildren(el("div", { class: "ac2-v3-empty" }, emptyText()));
        drawFilters();
        drawPick();
        drawCount();
        // a memory asked for from another screen: the next pages are read until its row is drawn, at most 20
        if (pending) {
          if (!more.hidden && jumpPages++ < 20) return load(false);
          msg.show("고른 기억 " + pending.id + "을 이 목록에서 찾지 못했어요.", false);
          pending = null;
        }
        // rows narrowed here: pages without one are read on, a few at a time
        if (narrowed() && shownCount < 10 && !more.hidden && secretPages++ < 10) return load(false);
        return undefined;
      } finally { if (mine === reads) more.disabled = false; }
    };
    // the names of the chat, for the filter and the search (the stream does not wait for them)
    bridge("/v2/names?chat_id=" + enc, { method: "GET" }).then((r) => {
      names = r.ok && r.json && Array.isArray(r.json.names) ? r.json.names : [];
      namesFail = !r.ok;
      if (!current() || !side.isConnected) return;
      drawFilters();
      drawEnts(v3Query.trim());
    }).catch(recordPluginError);
    let timer = null;
    const searched = () => screenLeave(() => {
      if (v3Query.trim()) { memWhoV3 = null; memViewV3 = "stream"; }
      drawFilters();
      return load(true).catch(recordPluginError);
    });
    find.addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(() => { v3SetQuery(find.value, find); searched(); }, 300); });
    v3FindSink = { alive: () => current() && list.isConnected, run: searched };
    // the latest 50 requests: which carried memories, as a strip, then each
    const trace = viewDetails("기억 조회 기록 (최근 50회)", "/v2/memories/trace?chat_id=" + enc, (v) => {
      const sent = (v.deliveries || []).slice(0, 50);
      return [el("div", { class: "ac2-heat", role: "img", "aria-label": "최근 " + sent.length + "회 중 기억을 넣은 요청 " + sent.filter((d) => (d.ids || []).length).length + "회" },
        ...sent.map((d) => el("i", { "data-hit": String((d.ids || []).length > 0), title: "#" + d.delivery_id + " " + (d.ids || []).length + "개" }))),
        ...sent.map((d) => line(clock(d.at) + " #" + d.delivery_id, (d.ids || []).length + "개"))];
    });
    streamCol.append(trace);
    pane.append(el("div", { class: "ac2-v3-mempanes" }, side,
      el("div", { class: "ac2-v3-memmain" },
        el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "기억"), count), viewBar),
        el("div", { class: "ac2-v3-search", role: "search" }, iconSvg("search"), find),
        top, msg.node, streamCol, rawCol, pickBar)));
    // a write elsewhere reads the stream again, never over an editor that holds a change
    liveView(list, () => (dirty() ? undefined : load(true)));
    drawFilters();
    await load(true);
  }

  // 인물 (UI v3), its first part 목록: the chat's names on the left (people,
  // places, things, each kind shown or not; /v2/names), the chosen one's profile on the right, made
  // of what Go has: its current facts and thoughts (/v2/memories?kind=person),
  // the events that name it (/v2/memories?kind=event&q=), the lines to others
  // and what is kept from it (/v2/memories/graph), and whether its body is
  // tracked (/v2/body). Under 720px the list comes first and a name opens its
  // profile. toSub(k) opens another part of 인물.
  const peopleSel = new Map(); // chat -> the name shown
  // a name another screen asked for: a narrow screen shows its profile first
  let peopleOpenAsk = false;
  const awarenessState = (state) => ({ confirmed: "앎", partial: "일부 앎", concealed: "숨겨짐", absent: "앎 기록 없음" })[state] || state || "기록 없음";
  const awarenessEvidence = (item) => [item.via, item.extent, item.turn > 0 ? item.turn + "턴" : ""].filter(Boolean).join(", ");
  const includeStorySecrets = () => graphMask ? "0" : "1";

  function characterAwarenessBox(chatId, personRef) {
    const rows = el("div", { class: "ac2-list" }, setHelp("읽는 중…"));
    const box = sb1("인물별 앎 점검표", "", rows);
    const section = (title, items, known, unlocked) => el("section", { class: "ac2-field" }, el("h4", { class: "ac2-v3-sech" }, title),
      ...(items?.length ? items.map((item) => el("div", { class: "ac2-item" }, el("b", {}, item.target_id),
        setHelp([awarenessState(item.state), awarenessEvidence(item), !known ? item.reason || "이유 기록 없음" : ""].filter(Boolean).join(", ")),
        known && unlocked && item.preview ? el("div", { class: "ac2-text" }, item.preview) : null)) : [setHelp("해당 항목이 없어요.")]));
    const load = async () => {
      const include = includeStorySecrets();
      const r = await bridge("/v2/awareness/character?chat_id=" + encodeURIComponent(chatId) + "&person_ref=" + encodeURIComponent(personRef) + "&include_secret=" + include, { method: "GET" });
      if (!box.isConnected || include !== includeStorySecrets()) return;
      if (!r.ok) { rows.replaceChildren(setHelp(errText(r)), sbtn("다시 시도", load)); return; }
      if (r.json.enabled !== true) { box.remove(); return; }
      rows.replaceChildren(section("알고 있는 비밀", r.json.known_secrets, true, include === "1"), section("아직 모르는 비밀", r.json.unknown_secrets, false, false));
    };
    box.load = load;
    return box;
  }

  function spoilerRoleBox(chatId, current, redraw) {
    const body = el("div", { class: "ac2-field" }, setHelp("읽는 중…")), note = msgBox();
    const box = sb1("배역 기준 스포일러 가림", "이 채팅에서 맡은 배역을 골라 주세요.", body, note.node);
    const valid = () => current() && box.isConnected;
    const load = async () => {
      const r = await bridge("/v2/awareness/spoiler-role?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      if (!valid()) return;
      if (!r.ok) { body.replaceChildren(setHelp(errText(r)), sbtn("다시 시도", load)); return; }
      if (r.json.enabled !== true) { box.remove(); return; }
      const { active, people = [], player_refs: playerRefs = [] } = r.json;
      const choices = new Map(people.map((p) => [p.id, p.name || p.id]));
      for (const ref of playerRefs) if (!choices.has(ref)) choices.set(ref, ref);
      const checks = [...choices].map(([ref, name]) => {
        const check = el("input", { type: "checkbox", class: "ac2-check" });
        check.checked = playerRefs.includes(ref);
        return { ref, check, label: el("label", { class: "ac2-row" }, check, name) };
      });
      const save = (refs) => screenLeave(async () => {
        if (!valid()) return;
        if (writing) return note.show(BUSY_TEXT, false);
        note.clear();
        const result = await oneWrite(() => bridge("/v2/awareness/spoiler-role", { method: "POST", body: JSON.stringify({ chat_id: chatId, player_refs: refs }) }), null, note.node);
        if (!result.ok) return note.show(errText(result), false);
        if (valid()) return redraw();
      });
      body.replaceChildren(...nodes(active === true ? el("div", { class: "ac2-msg ac2-ok", role: "status" }, "배역 스포일러 가림 적용 중") : null,
        ...checks.map((c) => c.label), checks.length ? null : setHelp("고를 수 있는 배역이 없어요."),
        checks.length ? el("div", { class: "ac2-acts" }, sbtn("배역 저장", () => save(checks.filter((c) => c.check.checked).map((c) => c.ref)), "ac2-primary"),
          active === true ? sbtn("배역 선택 해제", () => save([])) : null) : null));
    };
    load().catch(recordPluginError);
    return box;
  }

  function peopleListV3(chatId, toSub, story) {
    const enc = encodeURIComponent(chatId);
    const box = el("div", { class: "ac2-v3-ppanes", "data-view": peopleOpenAsk ? "profile" : "list" });
    peopleOpenAsk = false;
    const note = msgBox();
    const findIn = el("input", { type: "search", placeholder: "이름 찾기", "aria-label": "이름 찾기" });
    findIn.hidden = true;
    const items = el("div", { class: "ac2-v3-plist" });
    const prof = el("section", { class: "ac2-v3-prof", "aria-live": "polite" });
    let names = [], reads = 0, profReads = 0, graphRead = null, bodyRead = null;
    // every kind of name, so a place's or a thing's lines are there too
    const readGraph = () => graphRead || (graphRead = bridge("/v2/memories/graph?chat_id=" + enc + "&places=true&include_other=1", { method: "GET" }).then((r) => (r.ok ? r.json || {} : null), () => null));
    const readBody = () => bodyRead || (bodyRead = bridge("/v2/body?chat_id=" + enc, { method: "GET" }).then((r) => (r.ok && r.json && Array.isArray(r.json.people) ? r.json.people : []), () => []));
    const typeText = (n) => NAME_TYPE[String(n.type || "").trim().toLowerCase()] || (entKind(n.type) === "person" ? "인물" : "이름");
    const choose = (id, byUser) => screenLeave(() => {
      peopleSel.set(chatId, id);
      if (byUser) box.setAttribute("data-view", "profile");
      drawList();
      return drawProfile().catch(recordPluginError);
    });
    const drawList = () => {
      const sel = peopleSel.get(chatId), q = findIn.value.trim().toLowerCase();
      const found = names.filter((n) => !q || [n.name, ...(n.aliases || [])].some((x) => String(x || "").toLowerCase().includes(q)));
      const seen = found.filter(kinds.shows);
      kinds.node.hidden = !names.length;
      kinds.count(found);
      const row = (n) => el("button", { type: "button", class: "ac2-v3-pitem", "aria-current": String(n.id === sel), on: { click: () => choose(n.id, true) } },
        entAvatar(n), el("span", {}, el("b", {}, n.name), el("small", {}, "기억 " + (n.memories ?? 0) + "개" + (n.inherited ? ", 이어받음" : ""))));
      items.replaceChildren(...nodes(
        ...NAME_KINDS_V3.flatMap(([k, label]) => {
          const rows = seen.filter((n) => entKind(n.type) === k);
          return rows.length ? [el("div", { class: "ac2-v3-sideh" }, label), ...rows.map(row)] : [];
        }),
        seen.length ? null : el("div", { class: "ac2-help", role: "status", style: "padding:8px 10px" }, !names.length ? "아직 나온 이름이 없어요."
          : kinds.none() ? NO_KIND_TEXT : found.length ? "고른 종류의 이름이 없어요." : "찾는 이름이 없어요.")));
    };
    const kinds = nameKindBar(drawList);
    findIn.addEventListener("input", drawList);
    // the graph with this person or line chosen (a place or a thing is turned on there so it is drawn)
    const toGraph = (focus, ids) => {
      for (const id of ids) {
        const k = entKind((names.find((x) => x.id === id) || {}).type);
        if (k === "place") graphPlaces = true;
        if (k === "other") graphOther = true;
      }
      graphAsk = { chatId, focus };
      return toSub("graph");
    };
    const changeRow = (c) => el("div", { class: "ac2-item ac2-change" },
      el("div", { class: "ac2-help" }, c.turn + "턴" + (c.date ? ", " + c.date : "") + (c.slot ? ", " + c.slot : "")),
      c.replaced ? el("div", {}, c.value, el("span", { class: "ac2-help" }, " (나중 기록으로 바뀐 옛 값)"))
        : el("div", {}, (c.before ? c.before + " → " : "") + (c.value || c.status || "") + (c.delta ? " (" + c.delta + ")" : "")),
      c.event ? el("div", { class: "ac2-help" }, c.event) : null);
    const drawProfile = async () => {
      const mine = ++profReads;
      if (box.isConnected) setDirtyCheck(box, () => memDirty(box));
      const back = el("button", { type: "button", class: "ac2-v3-back ac2-v3-pback", on: { click: () => box.setAttribute("data-view", "list") } }, iconSvg("back"), el("span", {}, "인물 목록"));
      const n = names.find((x) => x.id === peopleSel.get(chatId));
      if (!n) {
        prof.replaceChildren(back, el("div", { class: "ac2-v3-empty" }, names.length ? "이름을 고르면 그 이름으로 모인 기억을 보여 줘요." : "아직 나온 이름이 없어요. 대화가 쌓이면 여기에 모여요."));
        return;
      }
      const kind = entKind(n.type);
      const slot = el("div");
      const rename = () => {
        const name = el("input", { value: n.name, "aria-label": n.name + " 새 이름" });
        if (!askHere(slot, "", "이름 저장", async () => {
          const res = await bridge("/v2/names/edit", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: n.id, name: name.value }) });
          if (res.ok) await refreshShown();
          return res;
        }, true)) return;
        slot.querySelector(".ac2-say").replaceChildren(name);
      };
      const body = el("div", { class: "ac2-section" }, el("div", { class: "ac2-help" }, "읽는 중..."));
      prof.replaceChildren(...nodes(back,
        el("div", { class: "ac2-v3-profhead" }, entAvatar(n, true),
          el("div", { class: "ac2-main" }, el("h2", {}, n.name),
            el("div", { class: "ac2-help" }, [typeText(n), "기억 " + (n.memories ?? 0) + "개", (n.aliases || []).length ? "다른 이름 " + n.aliases.join(", ") : "", n.inherited ? "부모 채팅에서 읽음" : ""].filter(Boolean).join(", "))),
          el("div", { class: "ac2-acts" }, sbtn("관계도에서 보기", () => toGraph("node:" + n.id, [n.id])), n.inherited ? null : sbtn("이름 고치기", rename))),
        slot, body));
      const base = "/v2/memories?chat_id=" + enc;
      const ownPath = (ref) => base + "&kind=person&person=" + encodeURIComponent(ref) + "&limit=100";
      const [first, scenes, g, tracked] = await Promise.all([bridge(ownPath(n.id), { method: "GET" }),
        bridge(base + "&kind=event&q=" + encodeURIComponent(n.name) + "&limit=" + MEM_PAGE, { method: "GET" }), readGraph(), readBody()]);
      if (mine !== profReads || !prof.isConnected) return;
      // Go files a memory under a name's stored reference; where that is not this name's ID, the reference of the same name is read
      let own = first;
      if (own.ok && own.json && !(own.json.memories || []).length) {
        const other = (own.json.people || []).find((p) => p && p.ref && p.ref !== n.id && p.name === n.name);
        if (other) {
          own = await bridge(ownPath(other.ref), { method: "GET" });
          if (mine !== profReads || !prof.isConnected) return;
        }
      }
      const mems = own.ok && own.json && Array.isArray(own.json.memories) ? own.json.memories.filter(Boolean) : [];
      const facts = mems.filter((m) => m.kind === "fact"), views = mems.filter((m) => m.kind === "view");
      const isNow = (m) => String(m.slot || "").startsWith("지금") || m.mode === "상태";
      const isDuty = (m) => m.mode === "의무" || m.mode === "공동 목표";
      const now = facts.filter(isNow), duty = facts.filter((m) => !isNow(m) && isDuty(m)), known = facts.filter((m) => !isNow(m) && !isDuty(m));
      const sceneRows = scenes.ok && scenes.json && Array.isArray(scenes.json.memories) ? scenes.json.memories.filter(Boolean) : [];
      const sceneTotal = scenes.ok && scenes.json ? Number(scenes.json.total) || sceneRows.length : 0;
      const changes = own.ok && own.json && Array.isArray(own.json.changes) ? own.json.changes : [];
      const rowsOf = (rows) => calmRows(rows.map((m) => memRowV3(chatId, m, { turn: true })), 6);
      const sec = (title, n2, ...kids) => el("section", { class: "ac2-v3-findsec" }, el("h3", { class: "ac2-v3-sech" }, title, n2 === null ? null : el("small", {}, n2 + "개")), ...nodes(...kids));
      // what is kept from this person (Go's graph records): told as a secret, opened in 기억, where it stays veiled while the veil is on
      const snap = story && await story;
      if (mine !== profReads || !prof.isConnected) return;
      const awareness = kind === "person" && /^N\d+$/.test(n.id) && snap?.ok && snap.json?.awareness_views_enabled === true
        ? characterAwarenessBox(chatId, n.id) : null;
      const kept = !awareness && kind === "person" && g ? (g.records || []).filter((r) => r && ((r.hidden_people || r.hidden_from || []).includes(n.id) || (r.person_awareness && r.person_awareness[n.id] === "concealed"))) : [];
      const keptRow = (r) => el("div", { class: "ac2-v3-row" }, el("div", { class: "ac2-v3-rowline" },
        el("button", { type: "button", class: "ac2-v3-rowhead", on: { click: () => openMemoryJump({ id: r.id, inherited: !!r.inherited, protected: true }, chatId) } },
          el("i", { class: "ac2-v3-rowdot", "data-tone": "berry", "aria-hidden": "true" }),
          el("span", { class: "ac2-v3-rowmain" },
            graphMask || !r.preview ? el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), "비밀 기억 (가려 둠)") : el("span", { class: "ac2-v3-rowtext" }, r.preview),
            el("span", { class: "ac2-v3-rowmeta" }, [Number(r.turn) > 0 ? r.turn + "턴" : "", "누르면 기억에서 열어요"].filter(Boolean).join(", "))))));
      const nodeName = (id) => {
        const x = g && (g.nodes || []).find((k) => k.id === id);
        if (x) return graphMask && x.mask_title ? "가린 대상" : x.name || x.id;
        return (names.find((k) => k.id === id) || {}).name || id;
      };
      const links = g ? (g.edges || []).filter((e) => e && (e.from === n.id || e.to === n.id)) : [];
      const linkBtn = (e) => {
        const otherId = e.from === n.id ? e.to : e.from, shared = (e.shared || []).length + (e.partial || []).length, hidden = (e.concealment || []).length;
        const other = names.find((k) => k.id === otherId) || { name: nodeName(otherId), type: ((g.nodes || []).find((k) => k.id === otherId) || {}).type };
        return el("button", { type: "button", class: "ac2-v3-ent", title: "관계도에서 보기", on: { click: () => toGraph("edge:" + e.from + "~" + e.to, [e.from, e.to]) } },
          entAvatar({ name: nodeName(otherId), type: other.type }), el("span", {}, nodeName(otherId)),
          el("small", {}, [shared ? "함께 아는 기억 " + shared : "", hidden ? "비밀 경계 " + hidden : ""].filter(Boolean).join(", ")));
      };
      const isTracked = tracked.some((p) => p && p.who === n.id);
      const nothing = own.ok && !mems.length && !sceneRows.length && !kept.length && !links.length && !changes.length;
      body.replaceChildren(...nodes(
        own.ok ? null : el("div", { class: "ac2-msg ac2-err" }, "이 이름의 기억을 읽지 못했어요. " + errText(own)),
        now.length ? sec("지금", now.length, rowsOf(now)) : null,
        duty.length ? sec("할 일", duty.length, rowsOf(duty)) : null,
        known.length ? sec("알아 둔 사실", known.length, rowsOf(known)) : null,
        views.length ? sec("속마음", views.length, rowsOf(views)) : null,
        awareness,
        kept.length ? sec("모르는 비밀", kept.length, el("div", { class: "ac2-help" }, n.name + "에게 숨긴 기억이에요."), calmRows(kept.map(keptRow), 6)) : null,
        links.length ? sec("함께한 사람", links.length, el("div", { class: "ac2-v3-ents" }, ...links.map(linkBtn))) : null,
        sceneRows.length ? sec("나온 장면", sceneTotal, rowsOf(sceneRows),
          sceneTotal > sceneRows.length ? el("div", { class: "ac2-row" }, sbtn("기억에서 모두 보기", () => screenGo && screenGo("memories", () => { v3SetQuery(n.name, null); memKindV3 = "event"; memWhoV3 = null; memViewV3 = "stream"; }))) : null) : null,
        changes.length ? el("details", { class: "ac2-fold ac2-v3-findsec" }, el("summary", {}, "바뀐 값 " + changes.length + "개"), el("div", { class: "ac2-list" }, ...changes.map(changeRow))) : null,
        isTracked ? sec("몸 상태", null, el("div", { class: "ac2-row" }, sbtn("몸 상태 보기", () => { selectedBodyPerson.set(chatId, n.id); return toSub("body"); }))) : null,
        nothing ? el("div", { class: "ac2-v3-empty" }, "이 이름으로 모인 기억이 아직 없어요.") : null));
      if (awareness) awareness.load().catch(recordPluginError);
    };
    const load = async () => {
      const mine = ++reads;
      note.clear();
      graphRead = bodyRead = null;
      const r = await bridge("/v2/names?chat_id=" + enc, { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) { note.show(r.code === "store_failed" ? "이름 목록을 읽지 못했어요. 새로고침해 주세요." : errText(r), false); return; }
      names = (r.json && Array.isArray(r.json.names) ? r.json.names : []).filter(Boolean).sort((a, b) => (Number(b.memories) || 0) - (Number(a.memories) || 0));
      findIn.hidden = names.length <= 12;
      // the name chosen if it is still there, else the first person
      if (!names.some((n) => n.id === peopleSel.get(chatId))) {
        const first = names.find((n) => entKind(n.type) === "person") || names[0];
        if (first) peopleSel.set(chatId, first.id); else peopleSel.delete(chatId);
      }
      drawList();
      await drawProfile();
    };
    box.append(el("div", { class: "ac2-v3-plist" }, note.node, findIn, kinds.node, items), prof);
    load().catch(recordPluginError);
    // a write elsewhere reads it again, never over an editor that holds a change
    liveView(box, () => (memDirty(box) ? undefined : load()));
    return box;
  }

  // UI v3 navigation: five screens (홈, 기억, 인물, 타임라인, 설정) on a rail,
  // or on a bottom bar under 720px. 설정 holds four parts in a strip under the
  // top bar. 자세한 기록 and 답이 이상했나요? are opened from the home, 채팅
  // 관리 also from the chat switcher: those carry < 뒤로. The earlier tab keys
  // (status, dashboard, turn, worldline, budget, prep, conn, update; memories
  // with names or body) open the screen that holds them now.
  // [key, label, icon]; 설정 opens the part of it last shown
  const NAV_ITEMS = [["home", "홈", "home"], ["memories", "기억", "memories"], ["people", "인물", "people"], ["timeline", "타임라인", "timeline"], ["settings", "설정", "system"]];
  // 설정's eight parts, in the order of its menu: [key, label, icon, the line under the name until the saved settings are read]
  const SETTINGS_SECTIONS = [["often", "자주 바꾸는 것", "spark", "모델, 분량, 답 도와주기, 화면"], ["models", "AI 모델", "models", "아직 정하지 않았어요"],
    ["pick", "기억 고르기", "filter", "기억을 한 번 더 고르는 방식"], ["help", "답 도와주기", "file", "서사 가이드, 입력 다듬기"], ["amount", "분량과 자리", "delivery", "넣는 분량, 넣는 자리, 캐시"],
    ["view", "화면", "desktop", "밝기, 채팅 화면 표시"], ["link", "연결", "link", "백엔드 주소와 토큰"], ["care", "관리", "system", "업데이트, 정비, 진단"]];
  const SCREEN_LABEL = { home: "홈", record: "자세한 기록", fix: "답이 이상했나요?", memories: "기억", people: "인물", timeline: "타임라인", settings: "설정", chats: "채팅 관리" };
  // the rail item each screen belongs to
  const SCREEN_NAV = { home: "home", record: "home", fix: "home", memories: "memories", people: "people", timeline: "timeline", settings: "settings", chats: "settings" };
  // the top bar's state, from the chip (no request of its own)
  const TOP_STATUS = { done: ["잘 기억하고 있어요", "ok"], generating: ["기억을 만드는 중이에요", "acc"], retrying: ["다시 시도하려고 기다려요", "warn"], embedding_failed: ["임베딩이 실패했어요", "bad"],
    given_up: ["확인이 필요해요", "warn"], no_critic: ["기억을 만들 모델이 없어요", "warn"], offline: ["백엔드에 연결할 수 없어요", "bad"], legacy: ["백엔드 업데이트가 필요해요", "warn"] };
  const LEGACY_SCREEN = { status: "home", dashboard: "home", turn: "record", worldline: "timeline",
    system: "settings", conn: "settings", update: "settings", models: "settings", prep: "settings", delivery: "settings", budget: "settings" };
  // the part of 설정 each earlier screen key opens
  const SETTINGS_ROUTE = { system: "link", conn: "link", update: "care", models: "models", prep: "pick", delivery: "amount", budget: "amount" };
  // 인물's four parts, as pills under its heading
  const PEOPLE_SUBS = [["list", "목록"], ["graph", "관계도"], ["body", "몸 상태"], ["names", "이름 정리"]];
  let peopleSub = "list", modelsSub = "models";
  // the part of 설정 shown; on a narrow screen "" is 자주 바꾸는 것 (where 설정
  // starts when opened from another screen). settingsAsked: a part was asked
  // for by name, so an offline backend does not turn the screen to 연결.
  // chatsFrom: the screen 채팅 관리 was opened from (its < 뒤로)
  let settingsSection = "often", settingsSectionMob = "", settingsAsked = false, chatsFrom = null;
  // the 밝기 choice shown in 설정 follows the top bar's theme button (null: none shown)
  let themeSegSync = null;
  // under 900px: one pane at a time (the fake DOM of the tests has no matchMedia: wide)
  const v3Narrow = () => { try { return typeof window !== "undefined" && typeof window.matchMedia === "function" && !!window.matchMedia("(max-width:899px)").matches; } catch (_) { return false; } };
  function screenOf(tab) {
    if (Object.prototype.hasOwnProperty.call(LEGACY_SCREEN, tab)) return LEGACY_SCREEN[tab];
    return Object.prototype.hasOwnProperty.call(SCREEN_LABEL, tab) ? tab : "home";
  }
  // 연결 및 시스템: RisuAI, Go and the database with the latencies measured
  // (Go's own; the host's round trip as this plugin timed it)
  // onRead: told after each read whether the backend answered.
  // box.recheck: reads again after a connection worked, only when the last
  // read failed (or the one still on its way does)
  function systemDiagram(onRead) {
    const box = el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "연결 구조도")));
    const net = el("div", { class: "ac2-net" });
    const note = msgBox();
    const ms = (n) => (n == null ? "미측정" : n + "ms");
    const node = (icon, name, lines) => el("div", { class: "ac2-node" }, iconSvg(icon), el("b", {}, name), ...lines.filter(Boolean).map((t) => el("span", { class: "ac2-help" }, String(t))));
    const link = (text) => el("div", { class: "ac2-link" }, text,
      svgEl("svg", { viewBox: "0 0 100 16", preserveAspectRatio: "none", "aria-hidden": "true" }, svgEl("path", { d: "M1 8H98M90 2l8 6-8 6", fill: "none", stroke: "currentColor", "stroke-width": "1.65" })));
    box.append(net, el("div", { class: "ac2-help" }, "호스트와 Go 사이는 이 화면이 연 요청의 왕복 시간이고, Go와 DB 사이는 Go가 잰 시간이에요."), note.node);
    let reading = false, failed = false, again = false;
    const read = async () => {
      reading = true;
      again = false;
      const started = Date.now();
      let r;
      try { r = await bridge("/v2/system", { method: "GET" }); } finally { reading = false; }
      const trip = Date.now() - started;
      failed = !r.ok;
      if (failed && again) return read();
      if (onRead) onRead(!failed);
      if (failed) return note.show(errText(r), false);
      note.clear();
      const s = r.json || {}, v = s.version;
      const version = typeof v === "string" ? v : (v && (v.version || v.machine_version)) || "";
      const ready = s.readiness && typeof s.readiness === "object" ? s.readiness.status || "" : "";
      net.replaceChildren(node("desktop", "RisuAI 호스트", ["플러그인 " + PLUGIN_VERSION]), link(s.host_latency_ms != null ? ms(s.host_latency_ms) : "왕복 " + trip + "ms"),
        node("models", "Go 백엔드", [version, "처리 " + ms(s.go_elapsed_ms), ready ? "준비 " + ready : ""]), link(ms(s.db_latency_ms)),
        node("db", "MariaDB", [s.database_version || "버전 미확인", s.db_ready ? "연결 정상" : "확인 필요", s.database_compatible === false ? "지원하지 않는 버전" : ""]));
    };
    box.recheck = () => {
      if (reading) again = true;
      else if (failed) read().catch(recordPluginError);
    };
    read().catch(recordPluginError);
    return box;
  }

  // (sb1, v3Seg, ceilingRange and the words of 서사 가이드 and 입력 다듬기,
  // the parts 설정 shares with the earlier tabs, are beside setField)
  // the lines under the names of 설정's menu, from the saved settings (/v2/settings)
  function settingsNotes(j) {
    const out = {};
    const m = j.models || {}, c = m.critic || {}, e = m.embedding || {};
    const names = [c.provider ? (c.provider === HOST_PROVIDER ? HOST_LABEL : c.model || c.provider) : "", e.provider ? e.model || e.provider : ""].filter(Boolean);
    out.models = names.length ? names.join(", ") : "아직 정하지 않았어요";
    const p = j.preprocess;
    if (p) out.pick = (PIPELINE_CARD[p.mode || ""] || [0, p.mode])[1] || "Go 기본";
    const n = j.narrative;
    if (n) out.help = "서사 가이드 " + segText(GUIDE_SEG, n.level) + ", 입력 다듬기 " + segText(INPUT_SEG, n.input);
    const mem = j.memory;
    if (mem && mem.memory_chars != null && mem.secret_chars != null) out.amount = "일반 " + Number(mem.memory_chars).toLocaleString("en-US") + "자, 비밀 " + Number(mem.secret_chars).toLocaleString("en-US") + "자";
    out.view = (uiTheme === "dark" ? "어둡게" : "밝게") + (j.hud ? ", 채팅 화면 표시 " + (j.hud.enabled ? "켬" : "끔") : "");
    return out;
  }
  // 설정 > 자주 바꾸는 것: the model that makes memories (a saved preset, in one
  // step), the two ceilings most often changed, 답 도와주기's two choices and
  // the screen. Each has its own save; the rest of each stays in its own part.
  async function settingsOftenV3(pane, current, o) {
    // 화면: the theme is kept on this device, so it is there while the backend is not
    const themeSeg = v3Seg("밝기", [["light", "밝게"], ["dark", "어둡게"]], uiTheme, async (t) => { themeSeg.set(t); await setTheme(t); o.drawTheme(); });
    themeSegSync = (t) => themeSeg.set(t);
    const more = (label, k) => el("button", { type: "button", class: "ac2-link-btn", on: { click: () => o.toSection(k) } }, label, iconSvg("next"));
    const setRow = (label, control) => el("div", { class: "ac2-v3-setrow" }, el("span", { class: "ac2-label" }, label), control);
    const screenBlock = (hud) => sb1("화면", "", setRow("밝기", themeSeg), hud, el("div", { class: "ac2-acts" }, more("화면 설정 더 보기", "view")));
    const chat = await currentChatId();
    const [snap, run] = await Promise.all([settingsView(), bridge(statusPath(chat), { method: "GET" })]);
    if (!current()) return;
    if (!snap.ok || !snap.json) {
      pane.append(el("div", { class: "ac2-v3-alert", "data-tone": "bad" }, el("div", { class: "ac2-main" }, errText(snap)), sbtn("연결 설정 열기", () => o.toSection("link"))), screenBlock(null));
      return;
    }
    const j = snap.json, policy = j.policy || {}, models = j.models || {};
    // what the last answer took of each ceiling, when Go tells it
    const live = runtimeView(run);
    const inj = live && live.ok ? live.json.status.injection : null;

    // 기억을 만드는 모델: the saved language model presets the critic takes
    const chatProviders = (models.providers || []).concat(models.host_provider ? [models.host_provider] : []);
    const targetsOf = (p) => (Array.isArray(p.supported_targets) ? p.supported_targets : ((policy.preset_targets || {})[p.provider] || []));
    const isChat = (p) => (PRESET_KINDS.includes(p.kind) ? p.kind === "chat" : chatProviders.some((x) => x.id === p.provider));
    const presets = ((j.presets && j.presets.presets) || []).filter((p) => p && isChat(p) && targetsOf(p).includes("critic"));
    const modelText = (c) => (c && c.provider ? (c.provider === HOST_PROVIDER ? HOST_LABEL + ", " + (HOST_MODE_TEXT[c.model] || c.model || "") : c.provider + ", " + (c.model || "")) : "아직 정하지 않았어요");
    const nowModel = el("div", { class: "ac2-help" }, "지금 쓰는 모델: " + modelText(models.critic));
    const modelSlot = el("div");
    const sel = el("select", { id: "ac2-often-preset", "aria-label": "기억을 만드는 모델 프리셋", style: "flex:1 1 200px;min-width:0;max-width:100%" });
    const drawPresets = (conn) => {
      const activePreset = presets.find((p) => presetMatchesConn(p, conn));
      sel.replaceChildren(...nodes(
        activePreset ? null : el("option", { value: "" }, "지금 쓰는 모델과 맞는 프리셋 없음 (선택해서 바꾸기)"),
        ...presets.map((p) => {
          const label = p.provider === HOST_PROVIDER ? HOST_MODE_TEXT[p.model] || p.model : p.model;
          return el("option", { value: p.id }, "[" + PRESET_KIND_LABELS.chat + "] " + p.name + (label ? " (" + label + ")" : "") + (presetMatchesConn(p, conn) ? " (사용 중)" : ""));
        })));
      sel.value = activePreset ? activePreset.id : "";
      applyBtn.disabled = !sel.value;
    };
    const applyPreset = () => {
      const p = presets.find((x) => String(x.id) === sel.value);
      if (!p) return;
      askHere(modelSlot, "‘" + p.name + "’ 프리셋을 기억을 만드는 모델에 적용할까요? 지금 평론가 설정의 제공자/모델/주소/키가 이 프리셋 값으로 바뀌어요.", "적용", async () => {
        const r = await bridge("/v2/models/presets/apply", { method: "POST", body: JSON.stringify({ id: p.id, target: "critic" }) });
        if (!r.ok) return r;
        refreshChip(); // a new critic may start work
        relayRefresh().catch(recordPluginError);
        nowModel.textContent = "지금 쓰는 모델: " + modelText({ provider: p.provider, model: p.model });
        drawPresets(p);
        sel.value = p.id;
        toast("‘" + p.name + "’ 프리셋을 적용했어요. 다음 기억부터 이 모델로 만들어요.");
        return { ok: true };
      }, true);
    };
    const applyBtn = el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: applyPreset } }, "적용");
    sel.addEventListener("change", () => { applyBtn.disabled = !sel.value; });
    drawPresets(models.critic);
    const modelBlock = sb1("기억을 만드는 모델", "대화를 읽고 기억을 만드는 모델이에요. 저장해 둔 프리셋에서 골라 바로 바꿔요.",
      presets.length ? el("div", { class: "ac2-row", style: "align-items:center" }, sel, applyBtn)
        : el("div", { class: "ac2-help" }, "저장한 언어 모델 프리셋이 없어요. AI 모델에서 프리셋을 만들면 여기서 바로 바꿀 수 있어요."),
      modelSlot, nowModel, el("div", { class: "ac2-acts" }, more("다른 모델 고르기", "models")));

    // 한 번에 넣는 최대 분량: the two ceilings; the other saved fields of the memory settings stay as they are
    const memory = j.memory || {};
    const memIn = el("input", { id: "ac2-often-mem", type: "number", min: "0", step: "100", value: String(memory.memory_chars ?? ""), "aria-label": "일반 기억 최대 분량" });
    const secIn = el("input", { id: "ac2-often-sec", type: "number", min: "0", step: "100", value: String(memory.secret_chars ?? ""), "aria-label": "비밀 최대 분량" });
    const memCtl = ceilingRange(memIn, "일반 기억"), secCtl = ceilingRange(secIn, "비밀");
    if (inj) { memCtl.setUsed(inj.chars); secCtl.setUsed(inj.secret_chars); }
    const bnote = msgBox();
    // the values last saved, and the ones a save under way has sent
    let savedBudget = [memIn.value, secIn.value], sendingBudget = null;
    const saveBudget = async () => {
      bnote.clear();
      const m = memIn.value.trim(), s = secIn.value.trim();
      if (!/^\d+$/.test(m) || !/^\d+$/.test(s)) return bnote.show(ERR_TEXT.invalid_budget, false);
      if (writing) return bnote.show(BUSY_TEXT, false);
      const sent = [memIn.value, secIn.value];
      sendingBudget = sent;
      let r;
      try {
        r = await oneWrite(() => bridge("/v2/settings/memory", { method: "POST", body: JSON.stringify({ memory_chars: Number(m), secret_chars: Number(s) }) }), null, bnote.node);
      } catch (_) { r = { ok: false, kind: "failed" }; } finally { sendingBudget = null; }
      if (!r.ok) return bnote.show(errText(r), false);
      savedBudget = sent;
      if (current()) clearLeave();
      return toast("분량을 저장했어요. 다음 답부터 적용돼요.");
    };
    const ceilField = (id, label, ctl) => el("div", { class: "ac2-field" }, el("div", { class: "ac2-kv" }, el("label", { class: "ac2-label", for: id }, label), ctl.note), ctl.node);
    const budgetBlock = sb1("한 번에 넣는 최대 분량", "상한일 뿐 채울 목표가 아니에요. 필요한 만큼만 넣어요.",
      ceilField("ac2-often-mem", "일반 기억 (글자)", memCtl), ceilField("ac2-often-sec", "비밀 (글자)", secCtl), bnote.node,
      el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: saveBudget } }, "분량 저장"), more("분량과 자리 더 보기", "amount")));

    // 답 도와주기: saved as soon as one is pressed; only the two choices are
    // sent, so the guide's ceiling and the publisher's connection stay as saved
    const nv = j.narrative || {};
    let level = nv.level || "", input = nv.input || "";
    const nnote = msgBox();
    const saveHelp = async (next) => {
      nnote.clear();
      if (writing) return nnote.show(BUSY_TEXT, false);
      let r;
      try {
        r = await oneWrite(() => bridge("/v2/settings/narrative", { method: "POST", body: JSON.stringify({ level: next.level, input: next.input }) }), null, nnote.node);
      } catch (_) { r = { ok: false, kind: "failed" }; }
      if (!r.ok) return nnote.show("저장하지 못했어요: " + u5Error(r), false);
      level = (r.json && r.json.level) || ""; input = (r.json && r.json.input) || "";
      levelSeg.set(level); inputSeg.set(input);
      return toast("답 도와주기를 저장했어요. 다음 답부터 적용돼요.");
    };
    const levelSeg = v3Seg("서사 가이드", GUIDE_SEG, level, (k) => saveHelp({ level: k, input }));
    const inputSeg = v3Seg("입력 다듬기", INPUT_SEG, input, (k) => saveHelp({ level, input: k }));
    const helpBlock = sb1("답 도와주기", "고른 기억을 답에 잘 쓰도록 한 번 더 도와요. 켜면 출판사 AI를 턴마다 불러요.",
      setRow("서사 가이드", levelSeg), setRow("입력 다듬기", inputSeg), unsetNote("답 도와주기", nv), nnote.node,
      el("div", { class: "ac2-acts" }, more("답 도와주기 더 보기", "help")));

    pane.append(modelBlock, budgetBlock, helpBlock, screenBlock(hudSettingsBox({ brief: true })));
    setDirtyCheck(pane, () => { const base = sendingBudget || savedBudget; return memIn.value !== base[0] || secIn.value !== base[1]; });
  }
  // 설정 > 화면: the theme (this device) and the chat screen's small mark (the backend)
  async function settingsScreenV3(pane, o) {
    const themeSeg = v3Seg("밝기", [["light", "밝게"], ["dark", "어둡게"]], uiTheme, async (t) => { themeSeg.set(t); await setTheme(t); o.drawTheme(); });
    themeSegSync = (t) => themeSeg.set(t);
    pane.append(sb1("밝기", "이 기기에만 저장해요. 채팅 화면의 작은 표시도 같은 밝기를 따라요.", themeSeg), hudSettingsBox({ preview: true }));
    const story = await storySettingsBox(o.snapshot, o.current, o.changed);
    if (story && o.current()) pane.append(story);
  }
  // 설정 > 관리 > 지금 하는 일: what the backend is doing now, as /v2/runtime
  // and /v2/system tell it (read when drawn, on 새로고침 and after a write).
  // toSection("chats") opens 채팅 관리, where a turn given up is made again
  function careNowV3(current, toSection) {
    const rows = el("div", { class: "ac2-v3-kvs" }, el("div", { class: "ac2-help" }, "읽는 중..."));
    const acts = el("div", { class: "ac2-acts" });
    const note = msgBox();
    const detail = el("div", { class: "ac2-v3-kvs" });
    const fold = el("details", { class: "ac2-fold" }, el("summary", {}, "자세히 보기"), detail);
    fold.hidden = true;
    const box = el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "지금 하는 일"), rows, fold, acts, note.node);
    const mib = (n) => (n === null || n === undefined ? "미측정" : Math.round(n / 1048576) + " MiB");
    const ms = (n) => (n === null || n === undefined ? "미측정" : n + "ms");
    let reads = 0; // only the latest read draws
    const read = async () => {
      const mine = ++reads;
      const chat = await currentChatId();
      const [res, sys] = await Promise.all([bridge(statusPath(chat), { method: "GET" }), bridge("/v2/system", { method: "GET" })]);
      if (mine !== reads || !current()) return;
      const reply = runtimeView(res);
      if (!reply.ok) {
        rows.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(reply)));
        fold.hidden = true;
        acts.replaceChildren(sbtn("새로고침", () => read()));
        return;
      }
      const v = reply.json.status, g = v.generation, e = v.embedding, mem = reply.json.memory, obs = observeFailureView(v.observation);
      const waiting = dashboardWaiting(reply.json.hud), failed = reply.json.hud.failures.length;
      const givenUp = g.chat.given_up > 0;
      const givenUpText = "만들지 못한 턴 " + g.chat.given_up + "개" + (chat ? "" : " (전체 채팅 합계)");
      // another state said first (no model, making, waiting to retry) leaves the turns given up a line of their own
      const busy = !g.critic.provider ? "모델 없음" : g.chat.running || g.chat.waiting ? "만드는 중" : g.chat.retry_waiting ? "다시 시도 대기" : "";
      // where they are: this chat's turns, else the chats that hold them
      const stoppedTurns = reply.json.hud.failures.filter((f) => !f.state || f.state === "failed").map((f) => f.display_turn || f.turn).filter(Boolean);
      const stoppedChats = Array.isArray(g.given_up_chats) ? g.given_up_chats.filter(Boolean) : [];
      const where = !givenUp ? "" : stoppedTurns.length ? "실패한 턴: " + stoppedTurns.join(", ")
        : stoppedChats.length ? "남은 채팅: " + stoppedChats.slice(0, 5).map((x) => x.chat_id + " (" + x.count + "개)").join(", ") + (stoppedChats.length > 5 ? " 외 " + (stoppedChats.length - 5) + "개" : "") : "";
      rows.replaceChildren(...nodes(
        line("기억 만들기", busy || (givenUp ? givenUpText : "쉬는 중")),
        givenUp && busy ? el("div", { class: "ac2-help" }, givenUpText) : null,
        givenUp ? el("div", { class: "ac2-help" }, "다시 시도 횟수를 다 써서 멈춘 턴이에요. 해당 채팅을 연 뒤 ‘채팅 관리 → 지난 대화로 기억 만들기’에서 확인하고 다시 만들 수 있어요.") : null,
        where ? el("div", { class: "ac2-help" }, where) : null,
        line("기다리는 턴", waiting + "개" + (failed ? ", 실패 " + failed + "개" : "")),
        line("임베딩", VECTOR_TEXT[e.state] || e.state || "미확인"),
        line("대화 원문 저장", obs ? "실패 " + obs.count + "회" + (obs.queued > 0 ? ", 대기 " + obs.queued + "건" : "") : "정상"),
        line("백엔드 메모리", mem && mem.combined_working_set_bytes != null ? mib(mem.combined_working_set_bytes) + " / 1,024 MiB" : "미측정"),
        g.last_error ? el("div", { class: "ac2-help" }, "마지막 오류: " + g.last_error) : null));
      const s = sys.ok ? sys.json || {} : null;
      detail.replaceChildren(...nodes(
        line("기억을 만드는 모델", g.critic.provider ? g.critic.provider + ", " + (g.critic.model || "") : "없음"),
        v.injection ? line("마지막으로 넣은 기억", v.injection.items + "개, " + clock(v.injection.at)) : null,
        mem ? line("합산 Private 메모리", mib(mem.combined_private_bytes)) : null,
        ...(mem ? mem.processes.map((p) => line((p.role || p.name || "프로세스") + (p.pid ? " (PID " + p.pid + ")" : ""), mib(p.working_set_bytes))) : []),
        s ? line("Go 처리 시간", ms(s.go_elapsed_ms)) : null,
        s ? line("DB 응답 시간", ms(s.db_latency_ms)) : null,
        s ? line("DB", (s.database_version || "버전 미확인") + ", " + (s.db_ready ? "연결 정상" : "확인 필요")) : null,
        s ? null : el("div", { class: "ac2-help" }, "시스템 정보를 읽지 못했어요: " + errText(sys))));
      fold.hidden = false;
      acts.replaceChildren(...nodes(sbtn("새로고침", () => read()),
        toSection && (givenUp || failed > 0) ? sbtn("채팅 관리 열기", () => toSection("chats")) : null,
        obs && obs.queued > 0 ? sbtn("대화 원문 다시 보내기", async () => { note.clear(); await resendObservations(); refreshChip(); await read(); }) : null));
    };
    read().catch(recordPluginError);
    liveView(box, () => read());
    return box;
  }

  async function openSettings() {
    const opening = ++settingsOpening;
    settingsGeneration++;
    let storySnapshot = null;
    const readStory = () => storySnapshot || (storySnapshot = settingsView());
    if (!document.getElementById("ac2-style")) {
      const st = document.createElement("style");
      st.id = "ac2-style";
      st.textContent = PANEL_CSS;
      document.head.append(st);
    }
    // what an earlier opening left over the page
    popClose();
    toastClear();
    v3Finds.clear();
    v3FindSink = null;
    const body = el("div", { class: "ac2-body" });
    const rail = el("nav", { class: "ac2-v3-nav", "aria-label": "주요 화면" });
    const bottom = el("nav", { class: "ac2-bottom", "aria-label": "주요 화면" });
    const subNavBar = el("nav", { class: "ac2-v3-subnav", "aria-label": "설정 갈래" });
    subNavBar.hidden = true;
    // the screen's name for a screen reader (each screen draws its own heading)
    const title = el("div", { class: "ac2-v3-sr", role: "status", "aria-live": "polite" });
    writeBar = el("div", { class: "ac2-msg", role: "status", hidden: true }); // the write under way (oneWrite)
    if (writing) showWrite(WRITING_TEXT, true); // opened again while a write runs
    // the chat every screen shows (the one chosen, else the open chat) and
    // the way to another: its name and character in the top bar
    const chatName = el("b", {}), chatNote = el("small", {});
    const chatBtn = el("button", { type: "button", class: "ac2-v3-chat", "aria-haspopup": "dialog", "aria-expanded": "false", title: "채팅 바꾸기", on: { click: () => openChats() } },
      el("span", {}, chatName, chatNote), iconSvg("down"));
    // the names Go has for each chat (/v2/chats), read in the background
    const chatMeta = new Map();
    const chatTitle = (c) => [c.char_name, c.chat_name].filter(Boolean).join(" / ") || "채팅 " + String(c.chat_id).slice(0, 8);
    let chatShown = null;
    const paintChat = () => {
      const v = chatShown;
      if (!v) return;
      const meta = chatMeta.get(v.id);
      const other = !v.isOpen && !!v.open;
      chatName.textContent = (meta && meta.chat_name) || v.name || (v.id ? "채팅 " + v.id.slice(0, 8) : "열린 채팅 없음");
      chatNote.textContent = other ? "다른 채팅 보는 중" : (meta && meta.char_name) || "";
      chatBtn.setAttribute("data-other", String(other));
    };
    const readChats = async () => {
      const res = await bridge("/v2/chats", { method: "GET" });
      if (res.ok && res.json && Array.isArray(res.json.chats)) {
        chatMeta.clear();
        for (const c of res.json.chats) if (c && c.chat_id) chatMeta.set(c.chat_id, c);
        paintChat();
      }
      return res;
    };
    const drawChat = async (current) => {
      const v = await chatInView();
      if (!current()) return;
      chatShown = v;
      paintChat();
    };
    const openChats = () => popOpen(chatBtn, "채팅 바꾸기", (box) => {
      const list = el("div", { class: "ac2-pop-list" }, el("div", { class: "ac2-help" }, "읽는 중..."));
      // the screen shown is drawn again for the chat chosen (null: the open chat)
      const go = (chat) => { popClose(); return leave(() => { showChat(chat); return draw(); }); };
      box.append(popHead("채팅 바꾸기"), list,
        el("div", { class: "ac2-pop-foot" }, el("button", { type: "button", class: "ac2-btn", on: { click: () => { popClose(); pick("chats"); } } }, "채팅 관리 (만들기, 잇기, 비교)")));
      (async () => {
        const [res, v] = await Promise.all([readChats(), chatInView()]);
        if (!box.isConnected) return;
        if (!res.ok) { list.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(res))); return; }
        const chats = (res.json.chats || []).filter((c) => c && c.chat_id);
        // the open chat without records yet is listed too
        if (v.open && !chats.some((c) => c.chat_id === v.open)) chats.unshift({ chat_id: v.open, char_name: "", chat_name: v.isOpen ? v.name : "", turns: 0, memories: { total: 0 } });
        list.replaceChildren(...nodes(
          !v.isOpen && v.open ? el("button", { type: "button", class: "ac2-pop-row", on: { click: () => go(null) } }, el("span", {}, el("b", {}, "지금 열린 채팅으로"), el("small", {}, "RisuAI에서 열어 둔 채팅을 다시 봐요")), iconSvg("back")) : null,
          ...chats.map((c) => el("button", { type: "button", class: "ac2-pop-row", "aria-current": String(c.chat_id === v.id),
            on: { click: () => go(c.chat_id === v.open ? null : { id: c.chat_id, name: chatTitle(c) }) } },
            el("span", {}, el("b", {}, c.chat_name || "채팅 " + String(c.chat_id).slice(0, 8)),
              el("small", {}, [c.char_name, "턴 " + (c.turns ?? 0), "기억 " + ((c.memories && c.memories.total) ?? 0)].filter(Boolean).join(", "))),
            c.chat_id === v.open ? tag("열린 채팅", "acc") : null)),
          chats.length ? null : el("div", { class: "ac2-help" }, "기록된 채팅이 없어요.")));
      })().catch(recordPluginError);
    });
    const pressedAttrs = (pressed) => ({ "aria-pressed": String(!!pressed), ...(pressed ? { "aria-current": "page" } : {}) });
    // a rail or bottom bar item: 설정 opens its part last shown; the item of
    // the screen shown does nothing (새로고침 reads it again), but 설정 on a
    // narrow screen opens the sheet of its parts, and closes it when open.
    // settingsMenu: while 설정 is drawn, its sheet (open) and the state as its
    // menu tells it: the button's dot and name, the line of 연결 (paint)
    let settingsMenu = null;
    const navButton = (k, label, icon, pressed) => {
      const btn = el("button", { type: "button", class: "ac2-v3-navbtn", ...pressedAttrs(pressed),
        on: { click: () => {
          if (k !== settingsTab) return pick(k);
          if (k === "settings" && settingsMenu && v3Narrow()) settingsMenu.open(btn);
          return undefined;
        } } }, iconSvg(icon), el("span", {}, label));
      return btn;
    };
    // moving inside the settings (a screen, a sub tab, the top refresh): asks
    // here first while the screen shown holds unsaved edits. 닫기 never asks.
    const leaveSlot = el("div", { class: "ac2-leave-slot" });
    clearLeave = () => leaveSlot.replaceChildren();
    const leave = (go) => {
      leaveSlot.replaceChildren();
      if (!screenDirty()) return go();
      const stay = el("button", { type: "button", class: "ac2-btn", on: { click: () => leaveSlot.replaceChildren() } }, "계속 편집");
      leaveSlot.replaceChildren(el("div", { class: "ac2-confirm", role: "group", "aria-label": "저장하지 않은 변경" }, el("span", { class: "ac2-say", role: "alert" }, LEAVE_TEXT),
        el("button", { type: "button", class: "ac2-btn ac2-danger", on: { click: () => {
          leaveSlot.replaceChildren();
          const left = dirtyCheck;
          setDirtyCheck(null);
          if (left && left.drop) left.drop();
          return go();
        } } }, "이동"), stay));
      stay.focus();
      return undefined;
    };
    screenLeave = leave;
    const pick = (k, before) => {
      popClose(); // before the question, which is drawn under a sheet
      return leave(() => {
        // 채팅 관리 opened from another screen (설정 too) goes back there
        const from = screenOf(settingsTab);
        if (k === "chats" && from !== "chats") chatsFrom = from;
        // 설정 asked for from another screen opens 자주 바꾸는 것 on a narrow screen
        if (k === "settings" && from !== "settings" && from !== "chats") settingsSectionMob = "";
        if (before) before();
        if (k === "memories" && (memorySub === "names" || memorySub === "body")) memorySub = "list";
        settingsTab = k;
        return draw();
      });
    };
    // < 뒤로: only on a screen opened from another (never on the five of the rail)
    let backTo = null;
    const back = el("button", { type: "button", class: "ac2-v3-back", "aria-label": "뒤로", on: { click: () => backTo && pick(backTo) } }, iconSvg("back"), el("span", {}, "뒤로"));
    back.hidden = true;
    // the top bar's search, one with the 기억 screen's box (v3Query): on that
    // screen the words are searched as they are typed; from another screen
    // Enter opens 기억 with them
    const searchBox = () => {
      const input = el("input", { type: "search", placeholder: "기억, 인물, 대화 찾기", "aria-label": "기억, 인물, 대화 찾기", enterkeyhint: "search" });
      input.value = v3Query;
      v3Finds.add(input);
      let timer = null;
      const onMemories = () => settingsTab === "memories" && !!v3FindSink && v3FindSink.alive();
      input.addEventListener("input", () => {
        clearTimeout(timer);
        if (!onMemories()) return;
        timer = setTimeout(() => { if (!onMemories()) return; v3SetQuery(input.value, input); v3FindSink.run(); }, 300);
      });
      input.addEventListener("keydown", (e) => {
        if (e.key !== "Enter" || e.isComposing) return;
        const q = input.value.trim();
        if (!q) return;
        e.preventDefault();
        clearTimeout(timer);
        if (onMemories()) { v3SetQuery(input.value, input); searchRow.hidden = true; v3FindSink.run(); return; }
        pick("memories", () => { v3SetQuery(input.value, input); memKindV3 = ""; memWhoV3 = null; memViewV3 = "stream"; memorySub = "list"; searchRow.hidden = true; });
      });
      return el("div", { class: "ac2-v3-search", role: "search" }, iconSvg("search"), input);
    };
    // narrow screens: the search opens as a row under the bar
    const searchRow = el("div", { class: "ac2-v3-searchrow" }, searchBox());
    searchRow.hidden = true;
    const searchToggle = el("button", { type: "button", class: "ac2-v3-icon ac2-v3-only-m", title: "찾기", "aria-label": "찾기", on: { click: () => {
      searchRow.hidden = !searchRow.hidden;
      if (!searchRow.hidden) { try { searchRow.querySelector("input").focus(); } catch (_) {} }
    } } }, iconSvg("search"));
    // the state as the chip last saw it; pressed, it shows what Go says of
    // making memories, embedding and saving the chat, and the way to fix it
    const STATUS_JUMP = { no_critic: ["모델 설정 열기", goModels], embedding_failed: ["모델 설정 열기", goModels], given_up: ["채팅 관리 열기", () => pick("chats")], offline: ["연결 설정 열기", () => pick("system")], legacy: ["업데이트 열기", () => pick("home")] };
    const statusOf = (state) => TOP_STATUS[state] || (state ? [CHIP_TEXT[state] || state, "warn"] : ["상태 확인 전", ""]);
    const statusBtn = el("button", { type: "button", class: "ac2-v3-status", "aria-haspopup": "dialog", "aria-expanded": "false", on: { click: () => openStatus() } });
    const drawStatus = (state) => {
      const [text, tone] = statusOf(state);
      statusBtn.setAttribute("data-tone", tone);
      statusBtn.setAttribute("title", text);
      statusBtn.setAttribute("aria-label", "상태: " + text);
      statusBtn.replaceChildren(el("i", { class: "ac2-sdot", "data-tone": tone || "mute", "aria-hidden": "true" }), el("span", {}, text));
      if (settingsMenu) settingsMenu.paint();
    };
    sideStatus = drawStatus;
    drawStatus(lastChipState);
    const openStatus = () => popOpen(statusBtn, "기억 상태", (box) => {
      const head = popHead(statusOf(lastChipState)[0]);
      const detail = el("div", {}, el("div", { class: "ac2-help" }, "읽는 중..."));
      const foot = el("div", { class: "ac2-pop-foot" });
      const drawFoot = (state, resend) => {
        const jump = Object.prototype.hasOwnProperty.call(STATUS_JUMP, state) ? STATUS_JUMP[state] : null;
        foot.replaceChildren(...nodes(
          jump ? el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: () => { popClose(); jump[1](); } } }, jump[0]) : null,
          resend ? el("button", { type: "button", class: "ac2-btn", on: { click: async () => { popClose(); await resendObservations(); refreshChip(); } } }, "대화 원문 지금 다시 보내기") : null,
          el("button", { type: "button", class: "ac2-btn", on: { click: () => { popClose(); pick("record"); } } }, "자세한 기록 보기")));
      };
      drawFoot(lastChipState, false);
      box.append(head, detail, foot);
      (async () => {
        const open = await currentChat();
        const [res, c] = await Promise.all([bridge(statusPath(open.id), { method: "GET" }), conn()]);
        if (!box.isConnected) return;
        const reply = runtimeView(res);
        if (!reply.ok) {
          const state = await downChip(reply);
          if (!box.isConnected) return;
          setChip(state, null);
          head.label.textContent = statusOf(state)[0];
          detail.replaceChildren(el("div", { class: state === "legacy" ? "ac2-help" : "ac2-msg ac2-err" }, errText(reply)), line("백엔드", c.url));
          return drawFoot(state, false);
        }
        const v = reply.json.status, g = v.generation, e = v.embedding, obs = observeFailureView(v.observation);
        setChip(v.chip, reply.json.memory);
        head.label.textContent = statusOf(v.chip)[0];
        detail.replaceChildren(...nodes(
          line("기억 만들기", !g.critic.provider ? "모델 없음" : g.chat.running || g.chat.waiting ? "만드는 중" : g.chat.retry_waiting ? "다시 시도 대기"
            : g.chat.given_up ? "만들지 못한 턴 " + g.chat.given_up + "개" : "정상"),
          line("기억을 만드는 모델", g.critic.provider ? g.critic.provider + ", " + g.critic.model : "없음"),
          line("임베딩", VECTOR_TEXT[e.state] || e.state || "미확인"),
          line("대화 원문 저장", obs ? "실패 " + obs.count + "회" + (obs.queued > 0 ? ", 대기 " + obs.queued + "건" : "") : "정상"),
          v.injection ? line("마지막으로 넣은 기억", v.injection.items + "개, " + clock(v.injection.at)) : null,
          line("백엔드", c.url),
          injectFailure ? el("div", { class: "ac2-msg ac2-err" }, "마지막 기억 요청이 실패해 기억 없이 보냈어요.") : null,
          g.last_error ? el("div", { class: "ac2-help" }, "마지막 오류: " + g.last_error) : null));
        return drawFoot(v.chip, !!obs && obs.queued > 0);
      })().catch(recordPluginError);
    });
    // 라이트 / 다크, kept on this device: at the foot of the rail, in the top bar on a narrow screen
    const themeBtn = el("button", { type: "button", class: "ac2-v3-navbtn" });
    const themeM = el("button", { type: "button", class: "ac2-v3-icon ac2-v3-only-m ac2-v3-theme-m" });
    const drawTheme = () => {
      const dark = uiTheme === "dark", label = dark ? "라이트 테마로" : "다크 테마로";
      themeBtn.replaceChildren(iconSvg(dark ? "sun" : "moon"), el("span", {}, dark ? "라이트" : "다크"));
      themeM.replaceChildren(iconSvg(dark ? "sun" : "moon"));
      for (const b of [themeBtn, themeM]) { b.setAttribute("title", label); b.setAttribute("aria-label", label); }
    };
    const flipTheme = async () => { await setTheme(uiTheme === "dark" ? "light" : "dark"); drawTheme(); if (themeSegSync) themeSegSync(uiTheme); };
    themeBtn.addEventListener("click", flipTheme);
    themeM.addEventListener("click", flipTheme);
    const drawNav = (screen) => {
      const at = SCREEN_NAV[screen];
      const items = () => NAV_ITEMS.map(([k, label, icon]) => navButton(k, label, icon, k === at));
      rail.replaceChildren(...items());
      bottom.replaceChildren(...items());
      // 설정 holds its own menu: no strip under the top bar
      subNavBar.hidden = true;
      // < 뒤로: never on the five screens of the rail
      backTo = screen === "record" || screen === "fix" ? "home" : screen === "chats" && chatsFrom ? chatsFrom : null;
      back.hidden = !backTo;
      topBar.setAttribute("data-back", String(!!backTo));
    };
    // a screen's own part: the tabs that guard their late answers with
    // settingsRender read the part they were drawn in
    const part = (current) => { const d = el("div", { class: "ac2-section" }); d.screenCurrent = current; return d; };
    const subNav = (subs, value, onPick, label) => el("nav", { class: "ac2-sub", "aria-label": label },
      ...subs.map(([k, text]) => el("button", { type: "button", class: "ac2-subtab", "aria-pressed": String(k === value), on: { click: () => onPick(k) } }, text)));
    const SCREENS = {
      home: (pane, current) => homeTab(pane, current, readStory),
      record: (pane) => turnTab(pane),
      fix: (pane, current) => fixTab(pane, current),
      // 채팅 관리: the open chat's card holds 지난 대화로 기억 만들기 and HypaMemory
      chats: (pane, current, choose) => {
        const list = part(current);
        pane.append(list);
        return chatsTab(list, choose);
      },
      memories: (pane, current) => memoriesV3(pane, current),
      // 인물: the names and their profiles, the graph, the body and the names' upkeep, as four pills
      people: async (pane, current) => {
        const msg = msgBox();
        const v = await chatInView();
        if (!current()) return;
        if (!v.id) { pane.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
        const story = readStory();
        const holder = part(current);
        const seg = el("div", { class: "ac2-v3-seg", role: "group", "aria-label": "인물 갈래" });
        const go = (k) => {
          stopLoading(); // each part is drawn at once and reads on its own
          popClose();
          peopleSub = k;
          seg.replaceChildren(...PEOPLE_SUBS.map(([key, text]) => el("button", { type: "button", "aria-pressed": String(key === k),
            on: { click: () => (key === peopleSub ? undefined : leave(() => go(key))) } }, text)));
          // leaving 관계도 takes its SVG out of the page with the part
          holder.replaceChildren(k === "names" ? memoryNamesBox(v.id) : k === "body" ? memoryBodyBox(v.id)
            : k === "graph" ? graphView(v.id, (r) => openMemoryJump(r, v.id)) : peopleListV3(v.id, (next) => leave(() => go(next)), story));
        };
        pane.append(el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "인물"))), seg, holder);
        go(PEOPLE_SUBS.some(([key]) => key === peopleSub) ? peopleSub : "list");
        const snap = await story;
        if (current() && snap?.ok && snap.json?.awareness_views_enabled === true) {
          const roles = spoilerRoleBox(v.id, current, draw);
          pane.replaceChildren(pane.children[0], roles, seg, holder);
        }
      },
      timeline: (pane) => worldlineTab(pane, null, readStory),
      // 설정: its eight parts in a menu beside the part shown (from 900px); on a
      // narrow screen a button names the part and opens the same menu in a
      // sheet. Both are drawn and the style sheet shows one, so a turned or
      // resized screen needs no new draw.
      settings: async (pane, current) => {
        const at = v3Narrow() ? (settingsSectionMob || "often") : settingsSection;
        const sec = SETTINGS_SECTIONS.find(([k]) => k === at) || SETTINGS_SECTIONS[0];
        const key = sec[0];
        settingsSection = settingsSectionMob = key; // the same part when drawn again at the other width
        // another part: asked first while this one holds unsaved edits, then drawn as a screen is
        const toSection = (k) => leave(() => {
          settingsSection = settingsSectionMob = k;
          try { if (typeof window !== "undefined") window.scrollTo(0, 0); } catch (_) {}
          return draw();
        });
        const linkNote = (ok) => (lastChipState === "legacy" ? "연결됨, 백엔드 업데이트 필요" : ok ? "연결됨" : "연결되지 않았어요");
        // the line under each name, one text for the side menu and the sheet
        const notes = new Map(SETTINGS_SECTIONS.map(([k, , , note]) => [k, note]));
        notes.set("chats", "지난 대화로 만들기, 잇기, 비교");
        notes.set("care", "플러그인 " + PLUGIN_VERSION + ", 업데이트와 정비");
        notes.set("view", uiTheme === "dark" ? "어둡게" : "밝게");
        if (lastChipState) notes.set("link", linkNote(lastChipState !== "offline"));
        // the menu in its four groups. go(k): a name was pressed; mark: the
        // icon beside the part shown. write(k) puts notes' text on its row.
        const buildMenu = (go, mark) => {
          const rows = new Map();
          const write = (k) => {
            const r = rows.get(k);
            r.small.textContent = notes.get(k);
            r.btn.setAttribute("title", r.label + " — " + notes.get(k));
          };
          const row = (k, label, icon) => {
            const on = k === key, small = el("small", {}), tail = k === "chats" ? "next" : on ? mark : "";
            const btn = el("button", { type: "button", class: "ac2-v3-setitem", ...(on ? { "aria-current": "page" } : {}), on: { click: () => go(k) } },
              iconSvg(icon), el("span", {}, el("b", {}, label), small), tail ? iconSvg(tail) : null);
            rows.set(k, { btn, small, label });
            write(k);
            return btn;
          };
          const sep = () => el("div", { class: "ac2-v3-setsep", role: "separator" });
          const group = (text) => el("div", { class: "ac2-v3-setgrp", "aria-hidden": "true" }, text);
          const parts = (...keys) => SETTINGS_SECTIONS.filter(([k]) => keys.includes(k)).map(([k, label, icon]) => row(k, label, icon));
          const node = el("nav", { class: "ac2-v3-setmenu", "aria-label": "설정 갈래" },
            ...parts("often"),
            sep(), group("기억과 답"), ...parts("models", "pick", "help", "amount"),
            sep(), group("앱"), ...parts("view", "link", "care"),
            sep(), row("chats", "채팅 관리", "chats"));
          return { node, write, shown: rows.get(key).btn };
        };
        const side = buildMenu((k) => (k === key ? undefined : k === "chats" ? pick("chats") : toSection(k)), "");
        let sheet = null, sheetBox = null; // the menu in the sheet, while it is open
        const setNote = (k, text) => {
          notes.set(k, text);
          side.write(k);
          if (sheet) sheet.write(k);
        };
        const openSheet = (anchor) => {
          if (popShown && popShown.box === sheetBox) return popClose(); // open already, from either button
          // a field being typed in lets go first, so the phone's keyboard is away
          try { if (document.activeElement && typeof document.activeElement.blur === "function") document.activeElement.blur(); } catch (_) {}
          popOpen(anchor, "설정 이동", (box) => {
            sheetBox = box;
            box.classList.toggle("ac2-pop-sheet", true);
            popShown.bg.classList.toggle("ac2-sheet-dim", true);
            // the bottom bar's height as drawn (a larger system font makes it taller); 0 while it is not shown
            try {
              const bh = bottom.getBoundingClientRect().height;
              if (bh > 0) for (const n of [box, popShown.bg]) n.setAttribute("style", [n.getAttribute("style"), "--ac2-bot:" + Math.ceil(bh) + "px"].filter(Boolean).join(";"));
            } catch (_) { /* the style sheet's own height */ }
            // closed before anything else: the leave question is drawn under a sheet
            sheet = buildMenu((k) => {
              popClose(k === key);
              return k === key ? undefined : k === "chats" ? pick("chats") : toSection(k);
            }, "check");
            box.append(popHead("설정 이동"), sheet.node);
          }, (dismissed) => {
            sheet = null; sheetBox = null;
            pickBtn.setAttribute("aria-expanded", "false");
            // the one of the two shown at the width now, not at the width it was opened at
            if (dismissed) { try { (v3Narrow() ? pickBtn : side.shown).focus(); } catch (_) {} }
          });
          pickBtn.setAttribute("aria-expanded", "true"); // from the bottom bar's 설정 too
          return undefined;
        };
        const pickName = el("span", {});
        const pickBtn = el("button", { type: "button", class: "ac2-v3-setpick", "aria-haspopup": "dialog", "aria-expanded": "false",
          on: { click: () => openSheet(pickBtn) } }, pickName, iconSvg("down"));
        const paintPick = () => {
          const warn = lastChipState === "offline" || lastChipState === "legacy";
          pickName.replaceChildren(...nodes(iconSvg(sec[2]), el("span", {}, sec[1]), warn ? el("i", { class: "ac2-v3-setpick-dot", "aria-hidden": "true" }) : null));
          pickBtn.setAttribute("aria-label", "설정 항목 선택, 현재 " + sec[1] + (warn ? ", 연결 확인 필요" : ""));
          if (lastChipState) setNote("link", linkNote(lastChipState !== "offline"));
        };
        paintPick();
        let linkGen = 0; // how many times the chip has told its state since this draw
        settingsMenu = { open: openSheet, paint: () => { linkGen++; paintPick(); } };
        const holder = part(current);
        const extra = el("div", { class: "ac2-section" }); // what a part shows under its form (kept when the form is drawn again)
        const head = el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, sec[1])));
        pane.append(el("div", { class: "ac2-v3-set" }, el("aside", { class: "ac2-v3-setside" }, side.node),
          el("div", { class: "ac2-v3-setmain" }, pickBtn, head, holder, extra)));
        // the lines under the names, from one read of the saved settings
        const genAtRead = linkGen;
        const snapshot = storySnapshot = settingsView();
        snapshot.then((snap) => {
          if (!current()) return;
          // a state told while this was read is the newer one, whichever way it went
          if (linkGen === genAtRead) setNote("link", linkNote(lastChipState === "offline" ? false : snap.ok));
          if (!snap.ok || !snap.json) return;
          for (const [k, text] of Object.entries(settingsNotes(snap.json))) if (notes.has(k) && text) setNote(k, text);
        }).catch(recordPluginError);
        const jump = (label, k) => el("button", { type: "button", class: "ac2-v3-setitem", on: { click: () => toSection(k) } },
          iconSvg((SETTINGS_SECTIONS.find(([x]) => x === k) || [])[2] || "next"), el("span", {}, el("b", {}, (SETTINGS_SECTIONS.find(([x]) => x === k) || [])[1] || k), el("small", {}, label)), iconSvg("next"));
        if (key === "models") {
          // the publisher has its own part (답 도와주기), so it is not drawn here
          holder.noNarrative = true;
          extra.append(el("nav", { class: "ac2-v3-setmenu ac2-v3-setjumps", "aria-label": "다른 모델 설정" },
            jump("전처리 AI와 판정 모델은 여기서 정해요", "pick"), jump("출판사 AI(서사 가이드, 입력 다듬기)는 여기서 정해요", "help")));
          return modelsTab(holder);
        }
        if (key === "pick") return prepTab(holder);
        if (key === "help") {
          const box = await narrativeBox();
          if (!current()) return undefined;
          box.screenCurrent = current;
          holder.append(box);
          // the box draws itself again after a save: the question follows the part that holds it
          setDirtyCheck(holder, () => !!(box.dirty && box.dirty()));
          return undefined;
        }
        if (key === "amount") return budgetTab(holder);
        if (key === "view") return settingsScreenV3(holder, { drawTheme, snapshot, current, changed: (field, enabled) => {
          storySnapshot = Promise.resolve(storySnapshot).then((latest) => ({ ok: true, json: { ...(latest?.ok ? latest.json : null), [field]: enabled } }));
        } });
        if (key === "link") {
          const conn0 = part(current);
          // the diagram first while the backend answers; while it does not, the
          // address and token come first. Only the diagram moves, so a field
          // being typed in keeps its focus.
          const above = el("div"), below = el("div");
          const place = (off) => { (off ? below : above).replaceChildren(diagram); above.hidden = off; below.hidden = !off; };
          const diagram = systemDiagram((ok) => { if (current()) place(!ok); });
          place(lastChipState === "offline");
          holder.append(above, conn0, below);
          stopLoading(); // the screen is there: nothing more to say under it
          return connTab(conn0, () => { if (current()) { storySnapshot = null; diagram.recheck(); } });
        }
        if (key === "care") {
          const upd = part(current);
          // 채팅 관리 is a screen of its own, not one of 설정's parts
          holder.append(upd, careNowV3(current, (k) => (k === "chats" ? pick("chats") : toSection(k))), storageCleanupBox(), maintenanceBox(null, { hud: false, between: diagnosticsBox() }));
          return updateTab(upd);
        }
        return settingsOftenV3(holder, current, { toSection, drawTheme });
      },
    };
    const draw = async () => {
      if (opening !== settingsOpening) return;
      const generation = ++settingsGeneration;
      const current = () => generation === settingsGeneration;
      // the earlier tab keys open the screen that holds them now
      if (settingsTab === "memories" && (memorySub === "names" || memorySub === "body" || memorySub === "graph")) { peopleSub = memorySub; memorySub = "list"; settingsTab = "people"; }
      // the earlier parts of 설정 (system, conn, update, models, prep, delivery, budget) open the part that holds them now
      if (Object.prototype.hasOwnProperty.call(SETTINGS_ROUTE, settingsTab)) { settingsSection = settingsSectionMob = SETTINGS_ROUTE[settingsTab]; settingsAsked = true; }
      const screen = screenOf(settingsTab);
      settingsTab = screen;
      // 설정 opened while the backend does not answer starts at 연결, unless a part was asked for
      // (and at 관리, which holds the updater, while the backend is a 1.x)
      if (screen === "settings" && drawnScreen !== "settings" && !settingsAsked && ["offline", "legacy"].includes(lastChipState)) settingsSection = settingsSectionMob = lastChipState === "legacy" ? "care" : "link";
      settingsAsked = false;
      if (!SETTINGS_SECTIONS.some(([k]) => k === settingsSection)) settingsSection = "often";
      themeSegSync = null;
      settingsMenu = null;
      dashboardRuntime = null;
      stopLoading(); // the screen left
      cacheMonWatch(null);
      stopConnCheck();
      popClose();
      leaveSlot.replaceChildren();
      setDirtyCheck(null);
      drawNav(screen);
      title.textContent = SCREEN_LABEL[screen];
      // another screen starts from its top; the same one read again stays where it was
      if (screen !== drawnScreen) { drawnScreen = screen; try { if (typeof window !== "undefined") window.scrollTo(0, 0); } catch (_) {} }
      // each draw fills its own pane, so a slow earlier screen's late answer
      // lands in its detached pane instead of the screen now shown
      const pane = el("div", { class: "ac2-section" });
      pane.screenCurrent = current;
      body.replaceChildren(pane);
      // a slow read says so, beside the pane; gone once the screen is drawn
      const endLoading = startLoading(body, current);
      try {
        await drawChat(current);
        if (!current()) return;
        // a chat chosen in the chats screen opens its memories
        const choose = (chat) => { showChat(chat); settingsTab = "memories"; if (memorySub === "names" || memorySub === "body") memorySub = "list"; draw(); };
        await SCREENS[screen](pane, current, choose);
      } finally {
        endLoading(); // a newer read's notice is its own
      }
    };
    let drawnScreen = "";
    await loadTheme();
    if (opening !== settingsOpening) return; // opened again while the theme was read
    screenGo = pick;
    drawTheme();
    const reload = el("button", { type: "button", class: "ac2-v3-icon", title: "새로고침", "aria-label": "새로고침", on: { click: () => leave(() => { storySnapshot = null; readChats().catch(recordPluginError); return draw(); }) } }, iconSvg("refresh"));
    // 닫기 never asks: what the screen was doing ends with it
    const close = el("button", { type: "button", class: "ac2-v3-icon", title: "닫기", "aria-label": "닫기", on: { click: () => {
      dashboardRuntime = null; settingsOpening++; settingsGeneration++; stopLoading(); cacheMonWatch(null); stopConnCheck(); leaveSlot.replaceChildren(); popClose(); toastClear(); settingsVisible(false);
      settingsMenu = null; sideStatus = () => {}; // a later state writes nothing on the closed page
      return api.hideContainer();
    } } }, iconSvg("close"));
    const topBar = el("header", { class: "ac2-top-bar", "data-back": "false" }, back, chatBtn, title, el("span", { class: "ac2-v3-gap" }), searchBox(), statusBtn, searchToggle, themeM, reload, close);
    document.body.replaceChildren(el("div", { class: "ac2-wrap" }, el("div", { class: "ac2-shell" },
      el("aside", { class: "ac2-v3-rail" }, el("div", { class: "ac2-v3-logo", title: "Archive Center 2", "aria-hidden": "true" }, iconSvg("bookmark")), rail, el("div", { class: "ac2-v3-railfoot" }, themeBtn)),
      el("div", { class: "ac2-mainarea" },
        // kept in view while the screen scrolls: the bar, the search row of a
        // narrow screen, the parts of 설정 and the leave question
        el("div", { class: "ac2-top-wrap" }, topBar, searchRow, subNavBar, leaveSlot),
        writeBar, el("main", { class: "ac2-content" }, body)),
      bottom)));
    // each chat's name and character, for the top bar
    readChats().catch(recordPluginError);
    // a failure told in a screen this opening replaced is told again here
    if (!writing && writeFailure && !failureHome.isConnected) showWrite(writeFailure, false);
    await api.showContainer("fullscreen");
    settingsVisible(true);
    await draw();
  }

  await register("settings", () => api.registerSetting("Archive Center 2", openSettings, "", "none", "ac2-settings"), () => {});
  await register("chip", () => {}, () => { if (chipTimer) clearTimeout(chipTimer); chipTimer = null; stopLoading(); stopConnCheck(); });
  // Turn HUD (U6): started here, stopped on unload by its own owner.
  hudStart();

  try { runtime = await api.getRuntimeInfo(); } catch (e) { recordPluginError(e); runtime = { error: String(e) }; }
  const health = await bridge("/version", { method: "GET" });
  const loadCoords = await coords();
  const loadPending = { list: [], byKey: new Map() };
  const loadChat = await chatSnapshot(loadCoords.character_index, loadCoords.chat_index, loadPending, await captureText());
  await record("load", { runtime, backend_version: health, coords: loadCoords, stored_chat: loadChat }, loadPending);
  if (loadChat && loadChat.chat_id) await hudSee(loadChat.chat_id);
  if (!runtimeChat) refreshChip(); // the chip for the chat open at load
  // 1.10 host relay: polls only when a role uses the RisuAI host and the host
  // has runLLMModel (otherwise not even the settings are read)
  if (relayAvailable()) relayRefresh().catch(recordPluginError);
})();
