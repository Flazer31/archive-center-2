// 1.11 Phase 5 (plugin half): runs the real plugin file against a fake
// RisuAI v3 API (node:test), as tools/plugin-sim.test.cjs does.
// Covers: the memory request's failure warning and its clearing, the cache
// guard's optional diff_actor / ttl_window, the offline circuit, the outbox
// byte cap, I326 (no cold start poll while settings are hidden), I327
// (pdfRequests TTL and cap) and I328 (lastSent of deleted rows).
// usage: node --test plugin/tests/phase5-111.test.cjs
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "archive-center-2.js"), "utf8");
const tick = (ms = 0) => new Promise((r) => setTimeout(r, ms));
// a declared argument the user never changed is 0 (int) or "" (string)
const ARG_START = Object.fromEntries([...SRC.matchAll(/^\/\/@arg (\S+) (int|string)/gm)].map((m) => [m[1], m[2] === "int" ? 0 : ""]));
const T0 = Date.parse("2026-12-18T00:00:00Z");

// The memory text as the backend writes it (title with the fingerprint of the lines after it).
function memoryBlock(body) {
  let x = 5381, y = 0x811c9dc5;
  for (let i = 0; i < body.length; i++) { const c = body.charCodeAt(i); x = (Math.imul(x, 33) + c) >>> 0; y = Math.imul(y ^ c, 0x01000193) >>> 0; }
  return "[Archive Center: records of earlier turns of this story | " + x.toString(16).padStart(8, "0") + y.toString(16).padStart(8, "0") + "]\n" + body;
}

// the host page's elements as the HUD sees them (SafeElement-like, async)
class El {
  constructor(tag) { this.tag = tag; this.children = []; this.listeners = {}; this.style = ""; this.text = ""; this.parent = null; }
  addEventListener(type, fn) { const id = "event-" + Object.keys(this.listeners).length; this.listeners[id] = { type, fn }; return Promise.resolve(id); }
  async removeEventListener(type, id) { delete this.listeners[id]; }
  async setTextContent(text) { this.text = text; }
  async setStyleAttribute(style) { this.style = style; }
  async appendChild(child) { if (child.parent) child.parent.children = child.parent.children.filter((e) => e !== child); child.parent = this; this.children.push(child); }
  async remove() { if (this.parent) this.parent.children = this.parent.children.filter((e) => e !== this); this.parent = null; }
}
const elText = (e) => (e == null ? "" : typeof e === "string" ? e : e.text + " " + e.children.map(elText).join(" "));

function newState(extra = {}) {
  return { storeData: {}, localData: { ac2_device_id: "phase5-device" }, fetches: [], timers: [], timerMs: [], maps: [], clock: { now: T0 }, chat: { id: "chat-1", message: [] }, ...extra };
}

const outboxBase = (state) => "ac2_outbox_v1:" + state.localData.ac2_device_id;
function savedOutbox(state) {
  const base = outboxBase(state);
  const tabs = state.storeData[base + "@tabs"];
  assert.ok(Array.isArray(tabs), "the tab outbox index is missing");
  assert.strictEqual(tabs.length, 1, "one tab owns the outbox");
  return state.storeData[base + "@" + tabs[0]];
}

// state.down: every request fails to connect; state.hang: these paths never
// answer; state.injectStatus: /memory/inject answers with this error status
function makeHost(state) {
  const handlers = { input: [], beforeRequest: [], afterRequest: [], output: [] };
  const api = {
    getArgument: async (k) => ({ ...ARG_START, ac2_url: "http://backend" })[k],
    getLocalPluginStorage: async () => ({
      getItem: async (k) => (k in state.storeData ? state.storeData[k] : null),
      // the outbox is kept as its event list (the large texts are not copied)
      setItem: async (k, v) => { state.storeData[k] = v && Array.isArray(v.queue) ? { ...v, queue: [...v.queue] } : v; },
    }),
    safeLocalStorage: {
      getItem: async (k) => state.localData[k] ?? null,
      setItem: async (k, v) => { state.localData[k] = v; },
    },
    addRisuScriptHandler: async (m, fn) => { handlers[m].push(fn); },
    removeRisuScriptHandler: async () => {},
    addRisuReplacer: async (m, fn) => { handlers[m].push(fn); },
    removeRisuReplacer: async () => {},
    addRisuChatListener: async (m, fn) => { handlers[m].push(fn); },
    removeRisuChatListener: async () => {},
    getCurrentChatIndex: async () => 0,
    getChatFromIndex: async () => state.chat,
    parseRisuChat: async (e) => (e === "{{user}}" ? "Tester" : e === "{{char}}" ? "Lina" : ""),
    getCurrentCharacterIndex: async () => 0,
    getRuntimeInfo: async () => ({ apiVersion: "3.0", platform: "node" }),
    onUnload: (fn) => { state.unload = fn; },
    registerButton: async (arg) => ({ id: arg.id }),
    ...(state.pdfHook ? {
      registerBodyIntercepter: async (fn) => { state.pdfBody = fn; return { id: "pdf-hook" }; },
      unregisterBodyIntercepter: async () => {},
    } : {}),
    ...(state.doc ? { getRootDocument: async () => state.doc } : {}),
    nativeFetch: async (url, init) => {
      const p = new URL(url).pathname;
      state.fetches.push({ path: p, body: init && typeof init.body === "string" ? init.body : null });
      if (state.down) throw new Error("connect refused");
      if (state.hang && state.hang.includes(p)) return new Promise(() => {});
      const reply = (json, status = 200) => ({ ok: status < 300, status, text: async () => JSON.stringify(json) });
      if (p === "/memory/inject") return state.injectStatus ? reply({ code: "store_failed" }, state.injectStatus) : reply(state.injectReply || { block: "" });
      if (p === "/v2/runtime") return reply({ status: { chip: "done" }, hud: state.hud || { chat: "chat-1", settings: { enabled: false } }, memory: null, delivery_timing: null });
      return reply({ status: "ok" });
    },
  };
  return { api, handlers };
}

async function loadPlugin(state) {
  const host = makeHost(state);
  state.host = host;
  // timers of 8 s and more (request timeouts, retries, polls) are held for
  // the test to fire; shorter ones (the 2.5 s offline read) run
  const st = (fn, ms) => {
    state.timerMs.push(ms);
    if (ms >= 8000) { const h = { captured: true, fn, ms }; state.timers.push(h); return h; }
    return setTimeout(fn, ms);
  };
  const ct = (h) => { if (h && h.captured) { h.cleared = true; return; } clearTimeout(h); };
  class TrackedMap extends Map { constructor(...a) { super(...a); state.maps.push(this); } }
  const clock = state.clock;
  class FakeDate extends Date {
    constructor(...a) { if (a.length) super(...a); else super(clock.now); }
    static now() { return clock.now; }
  }
  const ctx = vm.createContext({ URL, Risuai: host.api, console: { warn() {}, log() {}, info() {} }, setTimeout: st, clearTimeout: ct, AbortController, Date: FakeDate, Math, JSON, Promise, Map: TrackedMap, TextEncoder });
  state.ctx = ctx;
  await vm.runInContext(state.src || SRC, ctx);
  await tick(20);
  return host.handlers;
}

const since = (state, mark, paths = ["/version", "/memory/inject"]) => state.fetches.slice(mark).map((f) => f.path).filter((p) => paths.includes(p));
const fireHeld = async (state, ms) => {
  const t = state.timers.find((x) => x.ms === ms && !x.cleared && !x.fired);
  assert.ok(t, "no held " + ms + " ms timer");
  t.fired = true;
  t.fn();
  await tick(10);
};

test("offline circuit: online keeps the 100 s memory request; unreachable → short /version read → instant skips 15 s, 30 s; back → normal", async () => {
  const s = newState();
  const h = await loadPlugin(s);
  const msgs = [{ role: "user", content: "hi" }];
  const req = async () => { const out = await h.beforeRequest[0](msgs, "model"); await tick(15); return out; };

  // online: the memory request goes with its long timeout, no extra read
  let mark = s.fetches.length; s.timerMs.length = 0;
  await req();
  assert.deepStrictEqual(since(s, mark), ["/memory/inject"]);
  assert.ok(s.timerMs.includes(100000), "the memory request keeps its 100 s timeout: " + s.timerMs);

  // the backend gone: the first memory request still tries (and fails fast)
  s.down = true;
  mark = s.fetches.length;
  assert.strictEqual(await req(), msgs, "the request goes on unchanged");
  assert.deepStrictEqual(since(s, mark), ["/memory/inject"]);

  // then a short read of /version first (2.5 s), not the memory request
  mark = s.fetches.length; s.timerMs.length = 0;
  assert.strictEqual(await req(), msgs);
  assert.deepStrictEqual(since(s, mark), ["/version"]);
  assert.ok(s.timerMs.includes(2500) && !s.timerMs.includes(100000), "short read only: " + s.timerMs);

  // inside the 15 s wait: skipped at once, nothing asked
  s.clock.now += 1000;
  mark = s.fetches.length;
  assert.strictEqual(await req(), msgs);
  assert.deepStrictEqual(since(s, mark), [], "skipped while the circuit is open");

  // after 15 s one more short read; it fails: the next wait is 30 s
  s.clock.now += 15000;
  mark = s.fetches.length;
  await req();
  assert.deepStrictEqual(since(s, mark), ["/version"]);
  s.clock.now += 20000;
  mark = s.fetches.length;
  await req();
  assert.deepStrictEqual(since(s, mark), [], "still inside the 30 s wait");
  s.clock.now += 11000;
  mark = s.fetches.length;
  await req();
  assert.deepStrictEqual(since(s, mark), ["/version"], "after 30 s it is read again");

  // the backend back: the short read answers, the memory request goes with 100 s
  // (the observation and HUD reads held, so only the short read can close it)
  s.down = false;
  s.hang = ["/observe", "/v2/runtime"];
  s.clock.now += 61000;
  mark = s.fetches.length; s.timerMs.length = 0;
  await req();
  assert.deepStrictEqual(since(s, mark), ["/version", "/memory/inject"]);
  assert.ok(s.timerMs.includes(100000), "normal timeout restored: " + s.timerMs);
  mark = s.fetches.length;
  await req();
  assert.deepStrictEqual(since(s, mark), ["/memory/inject"], "closed: no more short reads");
  await s.unload();
});

test("offline circuit: any other answer (an observation sent) closes it; error statuses and a slow memory request never open it", async () => {
  // closed by another request that reached the backend
  const s = newState();
  const h = await loadPlugin(s);
  const msgs = [{ role: "user", content: "hi" }];
  const req = async () => { await h.beforeRequest[0](msgs, "model"); await tick(15); };
  s.down = true;
  await req(); await req(); // opened, short read failed: 15 s wait
  let mark = s.fetches.length;
  await req();
  assert.deepStrictEqual(since(s, mark), [], "open");
  s.down = false;
  await h.input[0]("back online"); // its observation is sent and answered
  await tick(20);
  mark = s.fetches.length;
  await req();
  assert.deepStrictEqual(since(s, mark), ["/memory/inject"], "an answered /observe closed the circuit");
  await s.unload();

  // a reachable backend answering 500: every request still goes to it
  const e = newState({ injectStatus: 500 });
  const he = await loadPlugin(e);
  for (let i = 0; i < 3; i++) {
    mark = e.fetches.length;
    await he.beforeRequest[0](msgs, "model"); await tick(15);
    assert.deepStrictEqual(since(e, mark), ["/memory/inject"], "an error status is an answer, request " + i);
  }
  await e.unload();

  // a slow memory request (preprocessing) timing out at 100 s is not "offline",
  // even with the observation unanswered meanwhile
  const w = newState();
  const hw = await loadPlugin(w);
  w.hang = ["/memory/inject", "/observe", "/v2/runtime"];
  for (let i = 0; i < 2; i++) {
    const pending = hw.beforeRequest[0](msgs, "model");
    await tick(15);
    await fireHeld(w, 100000);
    assert.strictEqual(await pending, msgs);
  }
  mark = w.fetches.length;
  const third = hw.beforeRequest[0](msgs, "model");
  await tick(15);
  assert.deepStrictEqual(since(w, mark), ["/memory/inject"], "two slow timeouts must not open the circuit");
  await fireHeld(w, 100000);
  await third;
  await w.unload();
});

test("memory request failure: the HUD tells it (and the offline skip) until a request reaches the backend; diff_actor and ttl_window are shown", async () => {
  const root = new El("body");
  const doc = { querySelector: async () => root, createElement: async (tag) => new El(tag) };
  const s = newState({ doc, hud: { chat: "chat-1", settings: { enabled: true, compact: false }, turns: [] } });
  const h = await loadPlugin(s);
  const msgs = [{ role: "user", content: "hi" }];
  const req = async () => { await h.beforeRequest[0](msgs, "model"); await tick(40); };

  // the cache guard's new optional fields, drawn with the rest of the estimate
  s.injectReply = { block: "", cache_guard: { verdict: "warn", prefix_match_pct: 80, diff_actor: "host+ac2", ttl_window: "1h", reasons: [] } };
  await req();
  let text = elText(root);
  assert.ok(text.includes("캐시 주의") && text.includes("바꾼 쪽 호스트/AC2") && text.includes("캐시 창 1시간"), text);
  assert.ok(!text.includes("연결 실패"), text);

  s.down = true;
  await req();
  text = elText(root);
  assert.ok(text.includes("AC2 연결 실패") && text.includes("연결할 수 없음") && text.includes("이 요청은 기억 없이 보냈어요"), text);
  await req(); // the short read fails: the circuit waits
  await req(); // skipped at once: told as such
  text = elText(root);
  assert.ok(text.includes("AC2 연결 실패") && text.includes("백엔드에 연결되지 않아 잠시 건너뜀"), text);

  // back: the next request after the wait reaches it and the warning goes away
  s.down = false;
  s.clock.now += 16000;
  s.injectReply = { block: "" };
  await req();
  text = elText(root);
  assert.ok(!text.includes("연결 실패") && !text.includes("잠시 건너뜀"), "cleared on success: " + text);
  await s.unload();
});

test("cache guard text: diff_actor and ttl_window are optional; without them the text is as before", () => {
  const ctx = vm.createContext({});
  vm.runInContext(SRC.slice(SRC.indexOf("  const CACHE_VERDICT"), SRC.indexOf("  const CACHE_MEASURE_TITLE")) + "\nthis.f = cacheGuardText;", ctx);
  const base = { verdict: "safe", prefix_match_pct: 50.4, elapsed_seconds: 3.2, reasons: ["ttl_near_expiry"] };
  const plain = ctx.f(base);
  assert.strictEqual(plain.detail, "프리픽스 일치 50%, 직전 요청 뒤 3초");
  assert.strictEqual(plain.label, "캐시 안전");
  for (const [actor, label] of [["host", "호스트"], ["ac2", "AC2"], ["host+ac2", "호스트/AC2"]]) {
    for (const [win, wl] of [["5m", "5분"], ["1h", "1시간"]]) {
      assert.strictEqual(ctx.f({ ...base, diff_actor: actor, ttl_window: win }).detail, "프리픽스 일치 50%, 직전 요청 뒤 3초, 바꾼 쪽 " + label + ", 캐시 창 " + wl);
    }
  }
  // a value this plugin does not know is shown as sent; empty or non-text is left out
  assert.strictEqual(ctx.f({ verdict: "warn", diff_actor: "other", ttl_window: "24h" }).detail, "바꾼 쪽 other, 캐시 창 24h");
  assert.strictEqual(ctx.f({ verdict: "warn", diff_actor: "", ttl_window: null }).detail, "");
  assert.strictEqual(ctx.f(null).label, "캐시 판단 불가");
});

test("outbox byte cap: oldest unsent events go first, a sent-once event is kept, the newest is kept even over the cap", async () => {
  const MiB = 1 << 20;
  const s = newState();
  const h = await loadPlugin(s);
  await tick(30); // the load's observations are sent while the backend is up
  s.down = true;
  const big = (c, n) => c.repeat(n);
  const texts = () => savedOutbox(s).queue.filter((e) => e.hook === "input").map((e) => e.content.text[0] + ":" + Math.round(e.content.text.length / MiB));
  await h.input[0](big("a", 9 * MiB)); // sent once (its fate unknown): never dropped
  await tick(20);
  await h.input[0](big("b", 9 * MiB));
  await tick(20);
  assert.deepStrictEqual(texts(), ["a:9", "b:9"]);
  await h.input[0](big("c", 9 * MiB)); // 27 MiB: over 24 MiB
  await tick(20);
  assert.deepStrictEqual(texts(), ["a:9", "c:9"], "the oldest unsent event goes");
  assert.strictEqual(savedOutbox(s).dropped, 1);
  await h.input[0]("small");
  await tick(20);
  assert.ok(savedOutbox(s).queue.some((e) => e.hook === "input" && e.content.text === "small"), "under the cap nothing more goes");
  assert.strictEqual(savedOutbox(s).dropped, 1);
  // one event larger than the whole cap (a large cold start snapshot) still waits
  await h.input[0](big("e", 25 * MiB));
  await tick(20);
  const q = savedOutbox(s).queue;
  assert.deepStrictEqual(texts(), ["a:9", "e:25"], "the newest event is kept even over the cap");
  assert.strictEqual(q[q.length - 1].content.text.length, 25 * MiB);
  assert.ok(!q.some((e) => e.hook === "input" && e.content.text === "small"));
  assert.ok(savedOutbox(s).dropped >= 3, "every dropped event is counted: " + savedOutbox(s).dropped);
});

test("I327: pdfRequests keeps at most 32 marked requests, each with its time, and lets them go after 10 minutes", async () => {
  const s = newState({ pdfHook: true });
  const h = await loadPlugin(s);
  const block = memoryBlock("선택된 기억\n리나는 약사다");
  const send = async (i) => {
    s.injectReply = { block, transport: { mode: "google_pdf", status: "ready", text: block, pdf_text: block, retained_text: "", mime_type: "application/pdf", pdf_base64: "PDF-" + i } };
    const out = await h.beforeRequest[0]([{ role: "user", content: "now" }], "model");
    return out.find((m) => typeof m.content === "string" && m.content.includes("ac2-pdf:")).content;
  };
  const marked = [];
  for (let i = 0; i < 33; i++) { s.clock.now += 1000; marked.push(await send(i)); }
  const map = s.maps.find((m) => [...m.values()].some((v) => v && typeof v === "object" && "markedText" in v));
  assert.ok(map, "pdfRequests not found");
  assert.strictEqual(map.size, 32, "at most 32 kept");
  assert.ok([...map.values()].every((v) => typeof v.at === "number"), "each entry has its time");
  const gem = (content) => JSON.stringify({ contents: [{ role: "user", parts: [{ text: content + "\nnow" }] }] });
  // the oldest marked request was let go: its text stays, no PDF
  const old = JSON.parse(await s.pdfBody(gem(marked[0]), "gemini_base"));
  assert.ok(!JSON.stringify(old).includes("inlineData") && JSON.stringify(old).includes("리나는 약사다"), JSON.stringify(old).slice(0, 300));
  // the newest still turns into its PDF
  const now = JSON.parse(await s.pdfBody(gem(marked[32]), "gemini_base"));
  assert.ok(now.contents[0].parts.some((p) => p.inlineData && p.inlineData.data === "PDF-32"));
  // ten minutes later the next insert lets every expired one go
  for (let i = 0; i < 5; i++) await send(100 + i);
  s.clock.now += 10 * 60 * 1000 + 1;
  await send(200);
  assert.strictEqual(map.size, 1, "expired entries remain: " + map.size);
  await s.unload();
});

test("I328: a deleted row's acknowledged text is let go for that chat; live rows still go as fingerprints", async () => {
  const s = newState();
  const h = await loadPlugin(s);
  const msgs = [{ role: "user", content: "hi" }];
  const row = (id, data) => ({ role: "user", chatId: id, data });
  const lastRows = () => {
    const evs = s.fetches.filter((f) => f.path === "/observe").flatMap((f) => JSON.parse(f.body).events).filter((e) => e.hook === "beforeRequest");
    const rows = evs[evs.length - 1].stored_chat.rows;
    return Object.fromEntries(rows.map((r) => [r.chat_id, r.data.text === undefined ? "hash" : "text"]));
  };
  const req = async () => { await h.beforeRequest[0](msgs, "model"); await tick(40); };
  s.chat = { id: "chat-1", message: [row("u1", "alpha"), row("u2", "beta")] };
  await req();
  assert.deepStrictEqual(lastRows(), { u1: "text", u2: "text" });
  await req();
  assert.deepStrictEqual(lastRows(), { u1: "hash", u2: "hash" }, "acknowledged texts go as fingerprints");
  // u2 deleted
  s.chat = { id: "chat-1", message: [row("u1", "alpha")] };
  await req();
  assert.deepStrictEqual(lastRows(), { u1: "hash" });
  // the same row id back (a restored row): its text goes again, u1 stays a fingerprint
  s.chat = { id: "chat-1", message: [row("u1", "alpha"), row("u2", "beta")] };
  await req();
  assert.deepStrictEqual(lastRows(), { u1: "hash", u2: "text" }, "the deleted row's acknowledgement was kept");
  await s.unload();
});

test("I326: the cold start poll waits while the settings screen is hidden and goes on when it is shown again", async () => {
  class E {
    constructor(tag) { this.tag = tag; this.children = []; this.listeners = {}; this._value = ""; this.textContent = ""; this.className = ""; this.isConnected = true; }
    setAttribute(k, v) { if (k === "value") this.value = v; else this[k] = String(v); }
    addEventListener(k, v) { this.listeners[k] = v; }
    append(...v) { this.children.push(...v.filter((x) => x != null)); }
    replaceChildren(...v) { this.children = v.filter((x) => x != null); }
    get value() { return this._value; }
    set value(v) { this._value = String(v); }
  }
  const all = (e) => [e, ...e.children.filter((c) => c instanceof E).flatMap(all)];
  const gets = [];
  const previews = [];
  const timers = [];
  const progress = { total: 2, done: 0, failed: 0, waiting: 2, cancelled: 0, failures: [] };
  const ctx = vm.createContext({ FETCH_TIMEOUT_MS: 8000, BATCH_BYTES: 8 << 20, RETRY_MS: 10000, queue: [], observeFailCount: 0, observeLastError: "", observePacketTooLarge: false,
    observeFailBytes: 0, observeBackoffStep: 0, retryTimer: null, utf8Bytes: (x) => Buffer.byteLength(x, "utf8"), flush: async () => {}, unloaded: false,
    document: { createElement: (t) => new E(t), body: new E("body") }, refreshChip() {},
    setTimeout: (fn, ms) => { const t = { fn, ms }; timers.push(t); return t; }, clearTimeout: (t) => { if (t) t.cleared = true; },
    bridge: async (u, i) => {
      if (i.method === "GET") {
        if (u.startsWith("/v2/chats/backfill/preview?")) {
          previews.push(u);
          return { ok: true, json: { preview: { total_turns: 2, turns: [] } } };
        }
        gets.push(u);
        return { ok: true, json: progress };
      }
      return { ok: true, json: {} };
    } });
  vm.runInContext(SRC.slice(SRC.indexOf("  // Observation send failures (Issue 7)"), SRC.indexOf("  // ---- hooks ----")) +
    SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // The chat chip")) + "\nthis.run = coldStart; this.visible = settingsVisible;", ctx);
  const fire = async () => { const t = timers.filter((x) => x.ms === 5000 && !x.cleared && !x.fired).pop(); assert.ok(t, "no poll timer"); t.fired = true; t.fn(); await tick(5); };
  ctx.visible(true); // the settings screen opened
  const box = ctx.run("chat-1", "채팅");
  await tick(5);
  assert.strictEqual(gets.length, 1, "progress read when drawn");
  assert.deepStrictEqual(gets, ["/v2/chats/backfill?chat_id=chat-1"]);
  assert.deepStrictEqual(previews, ["/v2/chats/backfill/preview?chat_id=chat-1&max_turns=0&order=oldest"]);
  await fire();
  assert.strictEqual(gets.length, 2, "read again while shown");
  ctx.visible(false); // 닫기: the frame is hidden, its elements stay connected
  await fire();
  assert.strictEqual(gets.length, 2, "no read while the settings screen is hidden");
  ctx.visible(true);
  await tick(5);
  assert.strictEqual(gets.length, 3, "read again at once when shown again");
  await fire();
  assert.strictEqual(gets.length, 4, "and polled as before");
  // a panel no longer on the screen is not read again, shown or not
  ctx.visible(false);
  await fire();
  all(box).find((e) => e.tag === "section").isConnected = false;
  ctx.visible(true);
  await tick(5);
  assert.strictEqual(gets.length, 4, "a removed panel was read again");
});

// ---- Phase 6 audit remediation (plugin half) ----

test("P1#4: a handed-back block whose text holds an invisible character, with one put into its title by a host regex, is taken out once", async () => {
  const s = newState();
  const h = await loadPlugin(s);
  s.injectReply = { block: "" };
  const fpOf = (block) => block.slice(block.indexOf("| ") + 2, block.indexOf("]\n"));
  const send = async (content) => {
    const mark = s.fetches.length;
    const out = await h.beforeRequest[0]([{ role: "system", content }, { role: "user", content: "now" }], "model");
    await tick(15);
    const inj = s.fetches.slice(mark).find((f) => f.path === "/memory/inject");
    return { out, handed: JSON.parse(inj.body).handed_back };
  };
  // the text after the title holds U+200B of its own; the host regex adds one to the title
  const block = memoryBlock("x​y");
  let r = await send(block.replace("[Archive Center", "[Arch​ive Center"));
  assert.deepStrictEqual(r.out.map((m) => m.role), ["user"], "the block stayed (it would go twice): " + JSON.stringify(r.out));
  assert.deepStrictEqual(r.handed, [fpOf(block)]);
  // an invisible character put into the text after the title as well: still this plugin's
  const plain = memoryBlock("xy");
  r = await send(plain.replace("xy", "x⁠y").replace("[Archive", "[Arch­ive"));
  assert.deepStrictEqual(r.out.map((m) => m.role), ["user"]);
  assert.deepStrictEqual(r.handed, [fpOf(plain)]);
  // a message whose fingerprint does not match is never taken out
  r = await send(memoryBlock("x​y").replace("x​y", "x​z").replace("[Archive", "[Arch​ive"));
  assert.deepStrictEqual(r.out.map((m) => m.role), ["system", "user"]);
  assert.deepStrictEqual(r.handed, []);
  await s.unload();
});

test("P1#9: over the 2,000-event cap of unsent outputs, the newest observation is kept and an older output goes", async () => {
  const old = Array.from({ length: 2000 }, (_, i) => ({ boot_id: "old", seq: i + 1, hook: "output", host_time_ms: 1, plugin_version: "1.10.0" }));
  // the observations are never answered: nothing leaves the outbox
  const s = newState({ hang: ["/observe"] });
  const base = outboxBase(s);
  s.storeData[base + "@tabs"] = ["old"];
  s.storeData[base + "@old"] = { queue: old, dropped: 0, attempted: [] };
  const h = await loadPlugin(s);
  await tick(20);
  const before = savedOutbox(s).dropped;
  await h.input[0]("new snapshot");
  await tick(20);
  const saved = savedOutbox(s);
  assert.ok(saved.queue.some((e) => e.hook === "input" && e.content && e.content.text === "new snapshot"), "the newest observation was dropped");
  assert.strictEqual(saved.queue.length, 2000);
  assert.strictEqual(saved.dropped, before + 1, "one older output goes in its place");
  assert.ok(saved.queue.some((e) => e.boot_id === "old" && e.seq === 2000), "the latest stored output stays");
  await s.unload();
});

test("P2#2: a marked PDF request and the last applied one are let go after 10 minutes when looked up, without a new one", async () => {
  const s = newState({ pdfHook: true });
  const h = await loadPlugin(s);
  const block = memoryBlock("선택된 기억\n리나는 약사다");
  const send = async (i) => {
    s.injectReply = { block, transport: { mode: "google_pdf", status: "ready", text: block, pdf_text: block, retained_text: "", mime_type: "application/pdf", pdf_base64: "PDF-" + i } };
    const out = await h.beforeRequest[0]([{ role: "user", content: "now" }], "model");
    return out.find((m) => typeof m.content === "string" && m.content.includes("ac2-pdf:")).content;
  };
  const gem = (content) => JSON.stringify({ contents: [{ role: "user", parts: [{ text: content + "\nnow" }] }] });
  const hasPDF = async (content, data) => JSON.parse(await s.pdfBody(gem(content), "gemini_base")).contents[0].parts.some((p) => p.inlineData && p.inlineData.data === data);
  // an idle marked request: looked up 10 minutes later, it is gone
  const idle = await send(1);
  s.clock.now += 10 * 60 * 1000 + 1;
  assert.strictEqual(await hasPDF(idle, "PDF-1"), false, "an expired marked request was still used");
  // the last applied one: a raw-body retry within 10 minutes still gets it, not after
  const used = await send(2);
  assert.strictEqual(await hasPDF(used, "PDF-2"), true);
  s.clock.now += 60 * 1000;
  assert.strictEqual(await hasPDF(used, "PDF-2"), true, "a retry within 10 minutes keeps the applied PDF");
  s.clock.now += 10 * 60 * 1000 + 1;
  assert.strictEqual(await hasPDF(used, "PDF-2"), false, "an expired last applied PDF was still used");
  await s.unload();
});

test("P2#3: an auxiliary request that succeeds keeps the main memory request's failure; a main one clears it", async () => {
  const src = SRC.replace("let injectFailure = null;", "let injectFailure = null; globalThis.__injectFailure = () => injectFailure;");
  assert.notStrictEqual(src, SRC);
  const s = newState({ src, injectStatus: 500 });
  const h = await loadPlugin(s);
  const peek = () => vm.runInContext("__injectFailure()", s.ctx);
  const msgs = [{ role: "user", content: "hi" }];
  await h.beforeRequest[0](msgs, "model"); await tick(15);
  assert.ok(peek() && peek().status === 500, "main failure not recorded");
  s.injectStatus = 0;
  await h.beforeRequest[0](msgs, "submodel"); await tick(15);
  assert.ok(peek() && peek().status === 500, "an auxiliary success cleared the main failure");
  s.injectStatus = 0;
  await h.beforeRequest[0](msgs, "model"); await tick(15);
  assert.strictEqual(peek(), null, "a main success clears it");
  await s.unload();
});
