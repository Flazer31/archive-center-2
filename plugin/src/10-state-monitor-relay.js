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

