// Runs the real plugin file against a fake RisuAI v3 API (node:test).
// It checks host-side duties only: ordered durable sending, never changing
// the request/response, and keeping snapshot sources apart.
// usage: node --test tools/plugin-sim.test.cjs
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "plugin", "archive-center-2.js"), "utf8");
const tick = (ms = 0) => new Promise((r) => setTimeout(r, ms));
// as RisuAI and PocketRisu do, a declared argument the user never changed
// is 0 (int) or "" (string), never the default its description names
const ARG_START = Object.fromEntries([...SRC.matchAll(/^\/\/@arg (\S+) (int|string)/gm)].map((m) => [m[1], m[2] === "int" ? 0 : ""]));

function makeHost(state, recordRequest = () => {}) {
  const handlers = { input: [], beforeRequest: [], afterRequest: [], output: [] };
  const storeData = state.storeData;
  const api = {
    getArgument: async (k) => {
      if (k === "ac2_hash_only" && state.rejectCaptureSetting) throw new Error("argument unavailable");
      return ({ ...ARG_START, ac2_url: "http://backend", ...(state.captureOff ? { ac2_hash_only: 1 } : {}) })[k];
    },
    getLocalPluginStorage: async () => ({
      getItem: async (k) => (k in storeData ? JSON.parse(JSON.stringify(storeData[k])) : null),
      setItem: async (k, v) => {
        if (state.hangStorage) await new Promise(() => {});
        if (state.deferStorage) {
          state.pendingSaves = (state.pendingSaves || 0) + 1;
          state.maxPendingSaves = Math.max(state.maxPendingSaves || 0, state.pendingSaves);
          await new Promise((r) => state.releaseSaves.push(r));
          state.pendingSaves--;
        }
        storeData[k] = JSON.parse(JSON.stringify(v));
      },
    }),
    addRisuScriptHandler: async (m, fn) => { handlers[m].push(fn); },
    // safeLocalStorage is the browser of one device (state.local); without
    // it the host has none
    ...(state.local ? { safeLocalStorage: {
      getItem: async (k) => (k in state.local ? state.local[k] : null),
      setItem: async (k, v) => { state.local[k] = String(v); },
    } } : {}),
    removeRisuScriptHandler: async () => {},
    addRisuReplacer: async (m, fn) => { handlers[m].push(fn); },
    removeRisuReplacer: async () => {},
    ...(state.pdfHook ? {
      registerBodyIntercepter: async (fn) => { state.pdfBody = fn; return { id: "pdf-hook" }; },
      unregisterBodyIntercepter: async (id) => { assert.strictEqual(id, "pdf-hook"); state.pdfUnregistered = true; },
    } : {}),
    addRisuChatListener: async (m, fn) => { handlers[m].push(fn); },
    removeRisuChatListener: async () => {},
    getCurrentChatIndex: async () => state.chatIndex ?? 0,
    getChatFromIndex: async (characterIndex, chatIndex) => state.readChat ? state.readChat(characterIndex, chatIndex) : state.rereadChat,
    parseRisuChat: async (e) => {
      if (state.parserCalls) state.parserCalls.push(e);
      return e === "{{user}}" ? "Tester" : e === "{{char}}" ? "Lina" : "";
    },
    ...(state.d6Probe ? { d6Probe: state.d6Probe } : {}),
    getCurrentCharacterIndex: async () => {
      if (state.rejectCharacterIndex) throw new Error("character index unavailable");
      return state.charIndex ?? 0;
    },
    getRuntimeInfo: async () => ({ apiVersion: "3.0", platform: "node" }),
    onUnload: (fn) => { state.unload = fn; },
    registerButton: async (arg, cb) => { (state.buttons = state.buttons || []).push({ ...arg, cb }); return { id: arg.id }; },
    nativeFetch: async (url, init) => {
      recordRequest(url, init);
      // memory delivery is answered on its own (state.injects); observation
      // sending below is what the gates and acknowledgements act on
      if (url.endsWith("/memory/inject")) {
        (state.injects = state.injects || []).push(JSON.parse(init.body));
        if (!state.backendUp) throw new Error("connect refused");
        const answer = typeof state.injectReply === "function" ? await state.injectReply(JSON.parse(init.body)) : state.injectReply;
        // injectStatus: another HTTP status; injectBody: how the body is read
        const status = state.injectStatus || 200, body = JSON.stringify(answer || { block: "" });
        return { ok: status < 300, status, text: async () => (state.injectBody ? state.injectBody(body) : body) };
      }
      if (url.includes("/v2/runtime")) {
        (state.statusAsks = state.statusAsks || []).push(url);
        if (!state.backendUp) throw new Error("connect refused");
        // the state as the backend had it when asked; statusGate holds the answer
        const chip = state.chip || "done";
        if (state.statusGate) await state.statusGate;
        return { ok: true, status: 200, text: async () => JSON.stringify({ status: { chip }, hud: { settings: { enabled: false } }, memory: null, delivery_timing: null }) };
      }
      state.calls.push({ url, body: init && init.body ? JSON.parse(init.body) : null, token: init && init.headers ? init.headers["X-AC2-Token"] : undefined });
      if (state.gate) await state.gate;
      if (!state.backendUp) throw new Error("connect refused");
      // the backend failing to write observations (Issue 7): its 500 answer
      if (state.observeReject && url.endsWith("/observe")) {
        const failure = state.observeReject(state.calls.at(-1).body);
        if (failure) return { ok: false, status: failure.status, text: async () => JSON.stringify(failure) };
      }
      if (state.observeFail && url.endsWith("/observe")) return { ok: false, status: 500, text: async () => JSON.stringify(state.observeFail) };
      // a backend that reads the observations it is sent (deltaBackend)
      if (state.observeReply && url.endsWith("/observe")) {
        const answer = state.observeReply(JSON.parse(init.body));
        return { ok: true, status: 200, text: async () => JSON.stringify(answer) };
      }
      const reply = state.resendNext ? '{"status":"ok","resend_text":true}' : '{"status":"ok"}';
      state.resendNext = false;
      return { ok: true, status: 200, text: async () => reply };
    },
  };
  return { api, handlers };
}

async function loadPlugin(state, source = SRC) {
  // bridgeOnce creates its AbortController and arms the timeout immediately
  // before nativeFetch, whose signal identifies that particular request.
  let pendingRequest;
  class TrackedAbortController extends AbortController {
    constructor() {
      super();
      pendingRequest = { signal: this.signal };
    }
  }
  const host = makeHost(state, (url, init) => {
    if (!state.requestTimers) return;
    const request = pendingRequest;
    pendingRequest = undefined;
    state.requestTimers.push({ url, bytes: Buffer.byteLength(init.body || ""),
      timer: request?.signal === init.signal ? request.timer : undefined });
  });
  // Long timers (the 10 s retry) are captured when the test asks, so it can
  // fire them; short ones (fetch timeout) run normally.
  // With fetchTimers, the 8 s request timeout is captured as well.
  const st = (fn, ms) => {
    if (state.requestTimers && pendingRequest) {
      const h = { captured: true, fn, ms };
      pendingRequest.timer = h;
      return h;
    }
    // the status chip's poll (15 s) is held for the test to fire
    if (ms === 15000) { const h = { captured: true, fn }; (state.chipTimers = state.chipTimers || []).push(h); return h; }
    if (state.fetchTimers && ms >= 8000 && ms < 10000) { const h = { captured: true, fn }; state.fetchTimers.push(h); return h; }
    if (state.longTimers && ms >= 10000) {
      const h = () => { if (!h.cleared) fn(); };
      h.captured = true;
      state.longTimers.push(h);
      (state.longTimerMs = state.longTimerMs || []).push(ms);
      return h;
    }
    return setTimeout(fn, ms);
  };
  const ct = (h) => { if (h && h.captured) { h.cleared = true; return; } clearTimeout(h); };
  // Maps the plugin creates are tracked so a test can see what they hold.
  state.maps = [];
  class TrackedMap extends Map { constructor(...a) { super(...a); state.maps.push(this); } }
  // browsers have TextEncoder; withoutTextEncoder exercises the fallback
  const ctx = vm.createContext({ URL, Risuai: host.api, console: { warn() {}, log() {}, info: (...args) => { (state.diagnostics = state.diagnostics || []).push(args); } }, setTimeout: st, clearTimeout: ct, AbortController: state.requestTimers ? TrackedAbortController : AbortController, Date, Math, JSON, Promise, Map: TrackedMap, ...(state.withoutTextEncoder ? {} : { TextEncoder }) });
  await vm.runInContext(state.eventLimit ? source.replace("const MAX_EVENT_BYTES = 256 << 20;", "const MAX_EVENT_BYTES = " + state.eventLimit + ";") : source, ctx);
  await tick(20);
  return host.handlers;
}

// A memory text as the backend writes it: its title with the fingerprint
// of the lines after it (ingest.Fingerprint: djb2 and FNV-1a over UTF-16).
function memoryBlock(body) {
  let x = 5381, y = 0x811c9dc5;
  for (let i = 0; i < body.length; i++) { const c = body.charCodeAt(i); x = (Math.imul(x, 33) + c) >>> 0; y = Math.imul(y ^ c, 0x01000193) >>> 0; }
  return "[Archive Center: records of earlier turns of this story | " + x.toString(16).padStart(8, "0") + y.toString(16).padStart(8, "0") + "]\n" + body;
}

const chat = (rows) => ({ id: "chat-1", message: rows, scriptstate: { "$__yumi_tr.ab": '{"model":"orig"}', other: "secret-ish" } });

// The outbox a device keeps (2.0 M-18): each load's own key ("<base>@<boot>")
// and a pre-2.0 one ("<base>"), read together; emptied keys are null.
function savedOutbox(storeData, base = "ac2_outbox_v1") {
  const parts = Object.keys(storeData).filter((k) => (k === base || (k.startsWith(base + "@") && k !== base + "@tabs")) && storeData[k]).map((k) => storeData[k]);
  return { queue: parts.flatMap((p) => p.queue || []), dropped: parts.reduce((n, p) => n + Number(p.dropped || 0), 0), attempted: parts.flatMap((p) => p.attempted || []) };
}

// The observation-failure helpers (Issue 7) and the outbox state they read,
// for tests that run a slice of the plugin (a test sets the state on ctx).
const OBS_REGION = SRC.slice(SRC.indexOf("  // Observation send failures (Issue 7)"), SRC.indexOf("  // ---- hooks ----"));
// Settings slices share the live monitor and relay definitions. Their host
// API is supplied by each harness, and storage restore belongs to full load.
const SETTINGS_RUNTIME = SRC.slice(SRC.indexOf("  const CACHE_MON_KEY"), SRC.indexOf("  await restoreCacheMonitor();"));
const CACHE_SUMMARY = SRC.slice(SRC.indexOf("  const CACHE_VERDICT"), SRC.indexOf("  const cacheBarColor"));

const SETTINGS_PARTS = { models: "/v2/settings/models", presets: "/v2/models/presets", decision: "/v2/settings/decision",
  preprocess: "/v2/settings/preprocess", narrative: "/v2/settings/narrative", memory: "/v2/settings/memory",
  critic_prompt: "/v2/settings/prompt", publisher_prompt: "/v2/settings/publisher-prompt", hud: "/v2/settings/hud" };
function settingsFixture(parts = {}, overrides = {}) {
  const models = parts.models || { critic: {}, embedding: {}, providers: [], embed_providers: [] };
  const preprocess = parts.preprocess || { ai: {} }, narrative = parts.narrative || { ai: {} };
  const decision = parts.decision || {};
  const providers = [...(models.providers || []), ...(preprocess.providers || []), ...(narrative.providers || []), ...(decision.providers || [])];
  const tier_support = models.service_tier_support || Object.fromEntries((models.service_tier_providers || []).map((id) => [id, "openai"]));
  const policy = { roles: ["critic", "embedding", "preprocess", "decision", "narrative"], relay_roles: ["critic", "preprocess", "decision", "narrative"],
    transport_modes: ["text", "google_pdf", "llm_gateway_pdf", "provider_manager_pdf"], concurrency_modes: ["auto", "serial", "parallel"],
    ttl_guard_default_seconds: 0, ttl_guard: { min_seconds: 0, default_window_when_enabled_seconds: 300, default_enabled: false },
    claude_cache_modes: ["", "off", "ephemeral_5m", "ephemeral_1h"], tier_support,
    preset_targets: Object.fromEntries(providers.concat([{ id: "risuai_host" }]).map(({ id }) => [id, ["critic", "preprocess", "decision", "narrative"]])),
    name_memory_categories: ["fact", "view"], input_rewrite_position: "input_rewrite.span.message_index", saved_key_status_fields: ["has_key", "key_last4"],
    ...overrides };
  const role_list = [["critic", models.critic, true, models.providers], ["embedding", models.embedding, true, models.embed_providers],
    ["preprocess", preprocess.ai, preprocess.ai_own, preprocess.providers], ["decision", decision, true, decision.providers], ["narrative", narrative.ai, narrative.ai_own, narrative.providers]]
    .map(([id, m = {}, own, list]) => ({ id, provider: m.provider, model: m.model, own_connection: !!own, has_key: !!(m.has_key || m.key_set || m.key_source === "saved"), key_last4: m.key_last4 || "",
      relay_active: !!own && m.provider === "risuai_host", capabilities: capabilityFixture(m.provider, m.model, m.reasoning, list, policy) }));
  const roles = Object.fromEntries(role_list.filter((r) => policy.relay_roles.includes(r.id)).map((r) => [r.id, r.relay_active]));
  return { models, preprocess, narrative, decision, presets: { presets: [], vault: [] }, critic_prompt: {}, publisher_prompt: {}, memory: {}, hud: {}, ...parts, policy, role_list, relay: { roles } };
}
function capabilityFixture(provider, model, reasoning, providers = [], policy = {}) {
  const gemma = /gemma[-_]?4/i.test(model || "");
  const choices = gemma ? ["", "off", "on"] : [""].concat(providers.find((p) => p.id === provider)?.reasoning || []);
  const value = gemma && ["low", "medium", "high"].includes(reasoning) ? "on" : reasoning || "";
  return { reasoning_choices: choices, reasoning_value: value, tier_support: policy.tier_support?.[provider] || "", claude_cache_supported: provider === "claude", preset_targets: policy.preset_targets?.[provider] || [] };
}
function memoryFixture(json, path) {
  if (json.group_by_id) return json;
  const kind = new URL("http://x" + path).searchParams.get("kind") || "";
  const group_by_id = {}, group_counts = {};
  for (const m of json.memories || []) {
    const g = kind === "person" || kind === "fact" ? (kind === "person" && m.kind === "view" ? "주관 기억" : m.mode || "그 밖의 사실")
      : kind === "view" ? (m.owner ? m.owner + "의 기억" : "누구의 기억인지 모름") : m.turn + "턴";
    group_by_id[m.id] = g;
    group_counts[g] = (group_counts[g] || 0) + 1;
  }
  for (const p of json.parts || []) group_counts[p.name] = p.count;
  return { ...json, group_by_id, group_counts, groups: Object.keys(group_counts) };
}

const settingsGlobals = () => ({ PLUGIN_VERSION: SRC.match(/const PLUGIN_VERSION = "([^"]+)"/)[1], api: {}, unloaded: false, lastCacheGuard: null, recordPluginError: (e) => { throw e; }, URL });
const obsGlobals = () => ({ FETCH_TIMEOUT_MS: 8000, BATCH_BYTES: 8 << 20, RETRY_MS: 10000, queue: [], observeFailCount: 0, observeLastError: "", observePacketTooLarge: false, observeFailBytes: 0, observeBackoffStep: 0,
  retryTimer: null, utf8Bytes: (s) => Buffer.byteLength(s, "utf8"), ...(() => { const flushed = []; return { flushed, flush: async () => { flushed.push(1); } }; })() });

test("E11 OpenAI-compatible PDF (llm_gateway_pdf): the block leaves the messages and the PDF goes on the last user message as a file part; other routes keep the text", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), pdfHook: true };
  const h = await loadPlugin(state);
  const block = memoryBlock("선택된 기억\n리나는 약사다");
  const request = [{ role: "system", content: "keep instructions" }, { role: "user", content: "now" }];
  const prepare = async (data = "PDF-gw") => {
    state.injectReply = { block, transport: { mode: "llm_gateway_pdf", status: "ready", text: block, pdf_text: block, retained_text: "", mime_type: "application/pdf", pdf_base64: data } };
    return h.beforeRequest[0](request, "model");
  };
  const openai = (messages, parts = false) => ({ model: "m", messages: messages.map((m) => m.role === "user" && parts ? { role: "user", content: [{ type: "text", text: m.content }, { type: "image_url", image_url: { url: "pic" } }] } : { role: m.role, content: m.content }) });
  const out = await prepare();
  assert.ok(out.some((m) => typeof m.content === "string" && m.content.includes("ac2-pdf:")), "marked block in the request");
  const raw = openai(out);
  const saved = JSON.stringify(raw);
  const done = JSON.parse(await state.pdfBody(saved, "openai_basic"));
  assert.strictEqual(JSON.stringify(raw), saved, "original body untouched");
  assert.ok(!JSON.stringify(done).includes("선택된 기억"), "the block text left the messages");
  const user = done.messages.at(-1);
  assert.deepStrictEqual(user.content, [{ type: "text", text: "now" }, { type: "file", file: { filename: "archive-center-memory.pdf", file_data: "data:application/pdf;base64,PDF-gw" } }]);
  assert.strictEqual(done.messages[0].content, "keep instructions");
  assert.strictEqual(await state.pdfBody(JSON.stringify(done), "openai_streaming"), JSON.stringify(done), "already transformed retry is unchanged");
  // parts kept, the file added once
  const withParts = await prepare("PDF-2");
  const pd = await state.pdfBody(openai(withParts, true), "openai_streaming");
  assert.deepStrictEqual(pd.messages.at(-1).content.map((p) => p.type), ["text", "image_url", "file"]);
  assert.strictEqual(pd.messages.at(-1).content[2].file.file_data, "data:application/pdf;base64,PDF-2");
  // a Google route for this mode keeps the text, as an OpenAI route does for google_pdf
  const other = await prepare("PDF-3");
  const gem = { contents: [{ role: "user", parts: [{ text: other.find((m) => m.content.includes("Archive Center:")).content + "\nnow" }] }] };
  const kept = await state.pdfBody(gem, "gemini_base");
  assert.ok(kept.contents[0].parts[0].text.includes("리나는 약사다") && !kept.contents[0].parts[0].text.includes("ac2-pdf:"), "text retained without the marker");
  assert.strictEqual(kept.contents[0].parts.length, 1);
});

test("PDF transport uses request markers, preserves text failures, and delegates Yumi", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), pdfHook: true };
  const h = await loadPlugin(state);
  const block = memoryBlock("선택된 기억\n비밀: 본인만 아는 조건");
  const request = [{ role: "system", content: "keep instructions" }, { role: "user", content: "now" }];
  const prepare = async (text = block, mode = "google_pdf", data = "PDF-one") => {
    state.injectReply = { block: text, transport: { mode, status: mode === "provider_manager_pdf" ? "delegated" : "ready", text, pdf_text: text, retained_text: "", mime_type: "application/pdf", pdf_base64: data } };
    return h.beforeRequest[0](request, "model");
  };
  const body = (messages, user = true, stringParts = false) => ({ systemInstruction: { parts: [{ text: "keep instructions\n" + messages.find((m) => m.content.includes("Archive Center:")).content }] }, contents: user ? [{ role: "user", parts: stringParts ? "now" : [{ text: "now" }, { inlineData: { mimeType: "image/png", data: "picture" } }] }] : [] });
  try {
    const out = await prepare();
    const raw = body(out);
    const saved = JSON.stringify(raw);
    const transformed = JSON.parse(await state.pdfBody(saved, "gemini_base"));
    assert.ok(state.diagnostics.some((entry) => entry[1].status === "applied"));
    assert.ok(!JSON.stringify(state.diagnostics).includes("PDF-one"), "diagnostics exclude PDF bytes");
    assert.ok(!JSON.stringify(state.diagnostics).includes(block), "diagnostics exclude selected memory");
    assert.strictEqual(JSON.stringify(raw), saved, "original body untouched");
    assert.strictEqual(transformed.systemInstruction.parts[0].text, "keep instructions\n");
    assert.strictEqual(transformed.contents[0].parts[0].text, "now");
    assert.strictEqual(transformed.contents[0].parts[1].inlineData.data, "picture");
    assert.strictEqual(transformed.contents[0].parts[2].inlineData.data, "PDF-one");
    assert.strictEqual(await state.pdfBody(JSON.stringify(transformed), "gemini_base"), JSON.stringify(transformed), "already transformed retry is unchanged");
    const rawRetry = JSON.parse(await state.pdfBody(saved, "gemini_base"));
    assert.strictEqual(rawRetry.systemInstruction.parts[0].text, "keep instructions\n", "latest raw-original retry reuses its PDF");
    assert.strictEqual(rawRetry.contents[0].parts[2].inlineData.data, "PDF-one");
    const retry = await h.beforeRequest[0](out, "model");
    assert.strictEqual(retry.filter((m) => m.content.includes("Archive Center:")).length, 1, "authentic marked block replaced after consumption");
    const retryPDF = JSON.parse(await state.pdfBody(JSON.stringify(body(retry, true, true)), "gemini_base_stream"));
    assert.deepStrictEqual(retryPDF.contents[0].parts, [{ text: "now" }, { inlineData: { mimeType: "application/pdf", data: "PDF-one" } }]);
    const absent = await prepare();
    const noUser = await state.pdfBody(body(absent, false), "gemini_base");
    assert.strictEqual(noUser.systemInstruction.parts[0].text, "keep instructions\n" + block);
    const unsupported = await prepare();
    const other = { messages: unsupported };
    const otherResult = await state.pdfBody(other, "openai_basic");
    assert.strictEqual(otherResult.messages[1].content, block);
    assert.ok(other.messages[1].content.includes("ac2-pdf:"), "unsupported original untouched");
    const a = await prepare(block, "google_pdf", "A");
    const bBlock = memoryBlock("다른 요청의 기억");
    const b = await prepare(bBlock, "google_pdf", "B");
    const [br, ar] = await Promise.all([state.pdfBody(body(b), "gemini_base"), state.pdfBody(body(a), "gemini_base")]);
    assert.strictEqual(br.contents[0].parts.at(-1).inlineData.data, "B");
    assert.strictEqual(ar.contents[0].parts.at(-1).inlineData.data, "A");
    const olderReplay = await state.pdfBody(body(b), "gemini_base");
    assert.strictEqual(olderReplay.systemInstruction.parts[0].text, "keep instructions\n" + bBlock, "only latest completed envelope retained; old raw replay keeps text");
    assert.strictEqual(olderReplay.contents[0].parts.length, 2);
    const sameA = await prepare(block, "google_pdf", "same-A");
    const sameB = await prepare(block, "google_pdf", "same-B");
    assert.strictEqual((await state.pdfBody(body(sameB), "gemini_base")).contents[0].parts.at(-1).inlineData.data, "same-B");
    assert.strictEqual((await state.pdfBody(body(sameA), "gemini_base")).contents[0].parts.at(-1).inlineData.data, "same-A");
    const merged = await prepare();
    const metadata = { usageMetadata: { totalTokenCount: 4 } };
    assert.strictEqual(await state.pdfBody(metadata, "meta_gemini"), metadata);
    const mergedBody = { contents: [{ role: "user", parts: [{ text: "surrounding\nsystem: " + merged[1].content + "\nnow" }] }] };
    const mergedResult = await state.pdfBody(mergedBody, "gemini_base");
    assert.strictEqual(mergedResult.contents[0].parts[0].text, "surrounding\nsystem: \nnow");
    assert.strictEqual(mergedResult.contents[0].parts[1].inlineData.data, "PDF-one");
    const quoted = await prepare();
    const markerProse = "ordinary | ac2-pdf:unrelated]\nprose";
    const quotedBody = body(quoted);
    quotedBody.contents[0].parts[0].text = "quotation:\n" + block + "\n" + markerProse;
    quotedBody.metadata = { note: markerProse };
    const quotedResult = await state.pdfBody(quotedBody, "gemini_base");
    assert.strictEqual(quotedResult.contents[0].parts[0].text, quotedBody.contents[0].parts[0].text, "unmarked canonical quotation and marker-like prose preserved");
    assert.strictEqual(quotedResult.metadata.note, markerProse);
    assert.strictEqual(quotedResult.systemInstruction.parts[0].text, "keep instructions\n", "only exact marked block removed");
    const bodyWithMarkerProse = memoryBlock("body | ac2-pdf:unrelated]\nretained");
    const markedProse = await prepare(bodyWithMarkerProse);
    const repeatedProse = await h.beforeRequest[0](markedProse, "model");
    assert.strictEqual(repeatedProse.length, markedProse.length, "authentic header recognition never rewrites memory body before fingerprinting");
    const proseResult = await state.pdfBody(body(repeatedProse), "unsupported");
    assert.strictEqual(proseResult.systemInstruction.parts[0].text, "keep instructions\n" + bodyWithMarkerProse);
    const text = await prepare(block, "text");
    const textBody = body(text);
    assert.strictEqual(await state.pdfBody(textBody, "gemini_base"), textBody, "ordinary text unchanged");
    const pendingAcrossMode = await prepare(block, "google_pdf", "pending-mode");
    await prepare(block, "provider_manager_pdf");
    assert.strictEqual((await state.pdfBody(body(pendingAcrossMode), "gemini_base")).contents[0].parts.at(-1).inlineData.data, "pending-mode", "mode switch does not retarget an already pending request");
    const pm = await prepare(block, "provider_manager_pdf");
    assert.strictEqual(pm[1].content, "<pm-pdf>\n" + block + "\n</pm-pdf>");
    const pmRetry = await h.beforeRequest[0](pm, "model");
    assert.strictEqual(pmRetry.length, pm.length, "Yumi authentic wrapper remains single");
    const emptyPM = await prepare("", "provider_manager_pdf");
    assert.strictEqual(emptyPM[1].content, "<pm-pdf>\n\n</pm-pdf>", "empty selected span prevents Yumi automatic whole-prompt conversion");
    const emptyRetry = await h.beforeRequest[0](emptyPM, "model");
    assert.strictEqual(emptyRetry.length, emptyPM.length, "empty transport wrapper remains single on retry");
    const spoof = [{ role: "system", content: "<pm-pdf>\nordinary text\n</pm-pdf>" }, ...request];
    assert.ok((await h.beforeRequest[0](spoof, "model")).some((m) => m.content === spoof[0].content));
    const aborted = await prepare(block, "google_pdf", "aborted");
    const abandoned = body(aborted);
    await state.unload();
    const afterUnload = await state.pdfBody(abandoned, "gemini_base");
    assert.strictEqual(afterUnload.systemInstruction.parts[0].text, "keep instructions\n" + block, "abandoned context cleared on unload");
    assert.strictEqual(afterUnload.contents[0].parts.length, 2);
  } finally { if (!state.pdfUnregistered) await state.unload(); }
  assert.strictEqual(state.pdfUnregistered, true);
});

test("PDF transport missing hook or backend failure keeps canonical memory text", async () => {
  for (const pdfHook of [false, true]) {
    const block = memoryBlock("텍스트 기준본");
    const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), pdfHook,
      injectReply: { block, transport: { mode: "google_pdf", status: pdfHook ? "failed" : "ready", text: block, error: "pdf unavailable", pdf_base64: "unused" } } };
    const h = await loadPlugin(state);
    try {
      const result = await h.beforeRequest[0]([{ role: "user", content: "now" }], "model");
      assert.strictEqual(result[0].content, block);
    } finally { await state.unload(); }
  }
});

test("PDF lanes keep protected selected memory outside Google and Yumi PDFs", async () => {
  const normal = memoryBlock("ordinary selected fact");
  const retained = memoryBlock("secret: only Lina knows; hide from Doyun");
  const block = memoryBlock("ordinary selected fact\nsecret: only Lina knows; hide from Doyun");
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), pdfHook: true };
  const h = await loadPlugin(state);
  const request = [{ role: "system", content: "keep instructions" }, { role: "user", content: "now" }];
  try {
    for (const mode of ["google_pdf", "provider_manager_pdf"]) {
      state.injectReply = { block, transport: { mode, status: mode === "google_pdf" ? "ready" : "delegated", text: block, pdf_text: normal, retained_text: retained, pdf_base64: "ordinary-pdf" } };
      const out = await h.beforeRequest[0](request, "model");
      assert.strictEqual(out[2].content, retained);
      assert.strictEqual(out[0].content, request[0].content);
      assert.strictEqual(out[3].content, request[1].content);
      if (mode === "provider_manager_pdf") {
        assert.strictEqual(out[1].content, "<pm-pdf>\n" + normal + "\n</pm-pdf>");
      } else {
        const body = { systemInstruction: { parts: [{ text: out[1].content + "\n" + out[2].content }] }, contents: [{ role: "user", parts: [{ text: "now" }] }] };
        const result = await state.pdfBody(body, "gemini_base");
        assert.strictEqual(result.systemInstruction.parts[0].text, "\n" + retained);
        assert.strictEqual(result.contents[0].parts[1].inlineData.data, "ordinary-pdf");
        const unsupported = await state.pdfBody(body, "unsupported");
        assert.strictEqual(unsupported.systemInstruction.parts[0].text, normal + "\n" + retained);
      }
      const retried = await h.beforeRequest[0](out, "model");
      assert.strictEqual(retried.length, out.length, "each authentic lane replaced once on retry");
    }
    state.injectReply = { block: retained, transport: { mode: "provider_manager_pdf", status: "delegated", text: retained, pdf_text: "", retained_text: retained } };
    const secretOnly = await h.beforeRequest[0](request, "model");
    assert.strictEqual(secretOnly[1].content, "<pm-pdf>\n\n</pm-pdf>");
    assert.strictEqual(secretOnly[2].content, retained);
  } finally { await state.unload(); }
});

test("poison observations are removed from the durable outbox and later events continue", async () => {
  for (const status of [400, 401, 429, 500, 0]) {
    const poison = { boot_id: "prior", seq: 1, hook: "load", payload: "p".repeat(1200) };
    const good = { boot_id: "prior", seq: 2, hook: "load" };
    const state = {
      storeData: { ac2_outbox_v1: { queue: [poison, good], dropped: 0, attempted: ["prior:1"] } },
      calls: [], longTimers: [], backendUp: true, rereadChat: chat([]),
      eventLimit: status === 0 ? 1024 : undefined,
      observeReject: (batch) => status && batch.events.some((e) => e.boot_id === "prior" && e.seq === 1)
        ? { status, code: "bad_request", detail: "invalid json" } : null,
    };
    await loadPlugin(state);
    const sends = state.calls.filter((c) => c.url.endsWith("/observe")).map((c) => c.body);
    if (status === 0 || status === 400) {
      assert.ok(!savedOutbox(state.storeData).queue.some((e) => e.boot_id === "prior"), "poison and later event must leave the outbox");
      assert.ok(state.calls.some((c) => c.url.endsWith("/observe") && c.body.dropped_before === 1 &&
        c.body.events.some((e) => e.boot_id === "prior" && e.seq === 2)), "later event carries the drop count");
      if (!status) assert.ok(!sends.some((b) => b.events.some((e) => e.boot_id === "prior" && e.seq === 1)));
    } else {
      assert.deepStrictEqual(savedOutbox(state.storeData).queue.slice(0, 2), [poison, good]);
      assert.strictEqual(savedOutbox(state.storeData).dropped, 0);
    }
    await state.unload();
  }
});

test("contract mismatch and body-read errors keep the three queued observations", async () => {
  for (const failure of [
    { status: 400, code: "unsupported_contract" },
    { status: 400, code: "bad_request", detail: "body unreadable or too large" },
  ]) {
    const state = {
      storeData: {}, calls: [], longTimers: [], backendUp: true, rereadChat: chat([]),
    };
    const hooks = await loadPlugin(state);
    try {
      state.observeReject = () => failure;
      await hooks.input[0]("first queued input");
      await hooks.input[0]("second queued input");
      await hooks.input[0]("third queued input");
      await tick(20);
      state.longTimers[0]();
      await tick(20);
      const { queue, dropped } = savedOutbox(state.storeData);
      assert.strictEqual(queue.length, 3);
      assert.strictEqual(dropped, 0);
      const retry = state.calls.filter((c) => c.url.endsWith("/observe")).at(-1).body;
      assert.deepStrictEqual(retry.events, queue);
      assert.deepStrictEqual(queue.map((e) => e.content.text), ["first queued input", "second queued input", "third queued input"]);
    } finally {
      await state.unload();
    }
  }
});

test("unsent observations survive backend outage and reload, then go out in order", async () => {
  const state = { storeData: {}, calls: [], backendUp: false, rereadChat: chat([]) };
  let h = await loadPlugin(state); // boot 1, backend down
  await h.input[0]("first input");
  await state.unload(); // page reload
  const saved = savedOutbox(state.storeData).queue.map((e) => e.hook);
  assert.ok(saved.includes("input") && saved.includes("load"), "outbox must hold unsent events: " + saved);

  h = await loadPlugin(state); // reload, still down
  state.backendUp = true;
  state.calls = [];
  await h.input[0]("after reload");
  await tick(50);
  const sent = state.calls.filter((c) => c.url.endsWith("/observe")).flatMap((c) => c.body.events);
  const hooks = sent.map((e) => e.hook + ":" + e.boot_id.slice(-6));
  const boots = [...new Set(sent.map((e) => e.boot_id))];
  assert.strictEqual(boots.length, 2, "events from both boots must be sent: " + hooks);
  const firstBootIdx = sent.findIndex((e) => e.boot_id === boots[1]);
  assert.ok(sent.slice(0, firstBootIdx).every((e) => e.boot_id === boots[0]), "older boot events must come first");
  assert.ok(sent.some((e) => e.hook === "input" && e.content.text === "first input"), "first input lost");
  assert.ok(sent.some((e) => e.hook === "unload"), "unload event lost");
  assert.deepStrictEqual(savedOutbox(state.storeData).queue, [], "outbox must be empty after success");
  await state.unload();
});

test("request and response are returned unchanged even when the backend is down", async () => {
  const state = { storeData: {}, calls: [], backendUp: false, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  const msgs = [{ role: "user", content: "hi" }];
  const out = await h.beforeRequest[0](msgs, "model");
  assert.strictEqual(out, msgs, "beforeRequest must return the same array");
  assert.deepStrictEqual(out, [{ role: "user", content: "hi" }]);
  const reply = await h.afterRequest[0]("raw reply <thinking>x</thinking>", "model");
  assert.strictEqual(reply, "raw reply <thinking>x</thinking>");
  await state.unload();
});

test("the memory the backend chooses goes in before the latest user message; nothing chosen leaves the request as it is", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  const msgs = [{ role: "system", content: "card" }, { role: "user", content: "old" }, { role: "assistant", content: "reply" }, { role: "user", content: "now" }];
  let out = await h.beforeRequest[0](msgs, "model");
  assert.strictEqual(out, msgs, "an empty block must leave the same array");
  const ask = state.injects[state.injects.length - 1];
  assert.strictEqual(ask.chat_id, "chat-1");
  assert.strictEqual(ask.input, "now", "the latest user message is the input");
  assert.strictEqual(ask.payload.length, 4);
  assert.deepStrictEqual(ask.payload[3], { len: 3, h: ask.payload[3].h, role: "user", text: "now" }, "text capture on sends text beside fingerprints and roles");
  state.injectReply = { block: "[memory]\nM1 fact" };
  out = await h.beforeRequest[0](msgs, "model");
  assert.notStrictEqual(out, msgs);
  assert.deepStrictEqual(out.map((m) => m.role + ":" + m.content), ["system:card", "user:old", "assistant:reply", "system:[memory]\nM1 fact", "user:now"]);
  assert.strictEqual(msgs.length, 4, "the host's array is not changed in place");
  await state.unload();
});

test("delivery carries the request's observation and is not held by observation sending", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([{ role: "user", chatId: "u1", data: "now" }]) };
  const h = await loadPlugin(state);
  await tick(30);
  state.gate = new Promise(() => {}); // /observe never answers
  state.injects = [];
  const out = await Promise.race([h.beforeRequest[0]([{ role: "user", content: "now" }], "model"), tick(500).then(() => "held")]);
  assert.notStrictEqual(out, "held", "delivery waited for observation sending");
  assert.strictEqual(state.injects.length, 1);
  const obs = state.injects[0].observation;
  assert.ok(obs && obs.contract === "observation.v1" && obs.events.length === 1, "observation missing");
  const ev = obs.events[0];
  assert.strictEqual(ev.hook, "beforeRequest");
  assert.strictEqual(ev.stored_chat.chat_id, "chat-1");
  assert.ok(ev.seq > 0 && ev.boot_id, "the event keeps its (boot_id, seq) so the outbox copy is the same event");
  state.gate = null;
  await state.unload();
});

test("with older observations still unsent, delivery carries them before this one, in plugin order", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), gate: new Promise(() => {}) };
  const h = await loadPlugin(state); // the load observation is held unsent
  state.injects = [];
  await h.beforeRequest[0]([{ role: "user", content: "now" }], "model");
  assert.strictEqual(state.injects.length, 1);
  const evs = state.injects[0].observation.events;
  assert.deepStrictEqual(evs.map((e) => e.hook).slice(-1), ["beforeRequest"]);
  assert.ok(evs.some((e) => e.hook === "load"), "the older unsent load observation is carried");
  for (let i = 1; i < evs.length; i++) assert.ok(evs[i].seq > evs[i - 1].seq, "events out of plugin order");
  assert.deepStrictEqual(state.injects[0].payload.map((m) => m.role), ["user"], "message roles are sent with the fingerprints");
  state.gate = null;
  await state.unload();
});

test("a delivery answer asking for texts makes the next observation send them again", async () => {
  const row = { role: "user", chatId: "u1", data: "hello" };
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([row]) };
  const h = await loadPlugin(state);
  await h.beforeRequest[0]([], "m");
  await tick(30);
  state.injectReply = { block: "", resend_text: true };
  await h.beforeRequest[0]([], "m");
  state.injectReply = null;
  await tick(30);
  state.calls = [];
  await h.beforeRequest[0]([], "m");
  await tick(30);
  const sent = state.calls.filter((c) => c.url.endsWith("/observe")).flatMap((c) => c.body.events).filter((e) => e.hook === "beforeRequest");
  assert.ok(sent.length && sent[sent.length - 1].stored_chat.rows[0].data.text === "hello", "texts not sent again after resend_text");
  await state.unload();
});

test("a request handed back to the hook keeps one memory message, also as a copy (the host copies it across the sandbox)", async () => {
  const block = memoryBlock("- M1\n");
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), injectReply: { block } };
  const h = await loadPlugin(state);
  const first = await h.beforeRequest[0]([{ role: "system", content: "card" }, { role: "user", content: "now" }], "model");
  const again = await h.beforeRequest[0](JSON.parse(JSON.stringify(first)), "model");
  assert.strictEqual(again.filter((m) => m.content === block).length, 1, "memory delivered twice");
  assert.deepStrictEqual(again.map((m) => m.role), ["system", "system", "user"]);
  assert.strictEqual(state.injects[state.injects.length - 1].payload.length, 2, "the plugin's own message is not part of the observed request");
  await state.unload();
});

// A narrative guide message as the backend writes it (store.GuideMessage).
function guideMsg(body) {
  return memoryBlock(body).replace("[Archive Center: records of earlier turns of this story | ", "[Archive Center: narrative guide | ");
}

test("narrative support (E03): the guide goes after the memory and, strong, last; the improved input replaces the user's text in this request only; handed back, one of each", async () => {
  const block = memoryBlock("- M1\n");
  const after = guideMsg("[서사 참고]\n이어지는 점:\n- 약속\n"), before = guideMsg("[이번 응답 전개 계획]\n- 시작: 시계\n");
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]),
    injectReply: { block, guide: { after_memory: after, before_reply: before }, input_rewrite: { from: "리나에게 묻는다", to: "리나에게 약속을 묻는다" } } };
  const h = await loadPlugin(state);
  const msgs = [{ role: "system", content: "card" }, { role: "user", content: "old" }, { role: "user", content: "리나에게 묻는다\n(프리셋 뒤 글)" }];
  const out = await h.beforeRequest[0](msgs, "model");
  assert.deepStrictEqual(out.map((m) => m.role + ":" + m.content), ["system:card", "user:old", "system:" + block, "system:" + after, "user:리나에게 약속을 묻는다\n(프리셋 뒤 글)", "system:" + before]);
  assert.strictEqual(msgs[2].content, "리나에게 묻는다\n(프리셋 뒤 글)", "the host's message is not changed in place");
  const again = await h.beforeRequest[0](JSON.parse(JSON.stringify(out)), "model");
  assert.strictEqual(again.filter((m) => m.content === after).length, 1, "guide after memory twice");
  assert.strictEqual(again.filter((m) => m.content === before).length, 1, "guide before reply twice");
  assert.strictEqual(again.filter((m) => m.content.includes("약속을 묻는다")).length, 1, "the input improved twice or lost");
  assert.ok(!state.injects[state.injects.length - 1].payload.some((p) => p.text && p.text.startsWith("[Archive Center: narrative guide")), "the guide is not part of the observed request");
  // a text the request does not hold is not touched; no memory still takes the guide's tail and the rewrite
  state.injectReply = { block: "", guide: { before_reply: before }, input_rewrite: { from: "없는 글", to: "바꾼 글" } };
  const none = await h.beforeRequest[0](msgs, "model");
  assert.deepStrictEqual(none.map((m) => m.content), ["card", "old", "리나에게 묻는다\n(프리셋 뒤 글)", before]);
  // a guide-titled message whose fingerprint does not match is not the plugin's
  const foreign = "[Archive Center: narrative guide | 0000000000000000]\n남의 글\n";
  state.injectReply = { block: "" };
  const kept = await h.beforeRequest[0]([{ role: "system", content: foreign }, { role: "user", content: "x" }], "model");
  assert.strictEqual(kept[0].content, foreign);
  await state.unload();
});

test("narrative support without a memory block: after_memory follows backend placement, before_reply stays last", async () => {
  const after = guideMsg("[서사 참고]\n- 대화에서 이어지는 점\n"), before = guideMsg("[이번 응답 전개 계획]\n- 시작\n");
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  const msgs = [{ role: "system", content: "card" }, { role: "user", content: "old" }, { role: "user", content: "current" }];
  for (const index of [0, 1, 2, 3, undefined]) {
    state.injectReply = { block: "", guide: { after_memory: after, before_reply: before }, ...(index === undefined ? {} : { placement: { index } }) };
    const out = await h.beforeRequest[0](msgs, "model");
    const expected = msgs.map((m) => m.content);
    expected.splice(index === undefined ? 2 : index, 0, after);
    expected.push(before);
    assert.deepStrictEqual(out.map((m) => m.content), expected, "placement " + index);
    assert.deepStrictEqual(out.filter((m) => m.content === after || m.content === before).map((m) => m.role), ["system", "system"]);
    const again = await h.beforeRequest[0](JSON.parse(JSON.stringify(out)), "model");
    assert.deepStrictEqual(again.map((m) => m.content), expected, "handed back, exactly once");
  }
  assert.deepStrictEqual(msgs.map((m) => m.content), ["card", "old", "current"]);
  await state.unload();
});

test("narrative support (review 20 B-01, B-02): the improved input goes into this turn's input only, never a preset after it or an older row, and a request handed back gets it once", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), injectReply: { block: "", input_rewrite: { from: "묻는다", to: "약속을 묻는다" } } };
  const h = await loadPlugin(state);
  // the input itself, then a user-role preset part holding the same words
  const msgs = [{ role: "user", content: "옛날에 묻는다" }, { role: "assistant", content: "답" }, { role: "user", content: "묻는다" }, { role: "user", content: "프리셋 예문: 묻는다" }];
  const out = await h.beforeRequest[0](msgs, "model");
  assert.deepStrictEqual(out.map((m) => m.content), ["옛날에 묻는다", "답", "약속을 묻는다", "프리셋 예문: 묻는다"]);
  const again = await h.beforeRequest[0](JSON.parse(JSON.stringify(out)), "model");
  assert.deepStrictEqual(again.map((m) => m.content), ["옛날에 묻는다", "답", "약속을 묻는다", "프리셋 예문: 묻는다"], "applied twice");
  // the input's text is not in this turn: an older row is never touched
  const gone = await h.beforeRequest[0]([{ role: "user", content: "옛날에 묻는다" }, { role: "assistant", content: "답" }, { role: "user", content: "다른 글" }], "model");
  assert.deepStrictEqual(gone.map((m) => m.content), ["옛날에 묻는다", "답", "다른 글"]);
  await state.unload();
});

test("bugfix C #2: input rewrite applies before trailing assistant prefills and stays in this turn", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]),
    injectReply: { block: "", input_rewrite: { from: "묻는다", to: "약속을 묻는다" } } };
  const h = await loadPlugin(state);
  try {
    const msgs = [{ role: "user", content: "묻는다" }, { role: "assistant", content: "옛 답" },
      { role: "user", content: "묻는다" }, { role: "user", content: "프리셋 예문: 묻는다" },
      { role: "assistant", content: "prefill" }, { role: "assistant", content: "continued prefill" }];
    const expected = msgs.map((m) => m.content);
    expected[2] = state.injectReply.input_rewrite.to;
    const out = await h.beforeRequest[0](msgs, "model");
    assert.deepStrictEqual(out.map((m) => m.content), expected);
    assert.strictEqual(msgs[2].content, state.injectReply.input_rewrite.from, "the host's input stays unchanged");
    const again = await h.beforeRequest[0](JSON.parse(JSON.stringify(out)), "model");
    assert.deepStrictEqual(again.map((m) => m.content), expected, "a provider retry applies the rewrite once");
    assert.ok(state.injects.at(-1).handed_back.some((p) => p.startsWith("rw:")), "the prefilled retry carries its rewrite fingerprint");
    const gone = msgs.map((m, i) => i === 2 ? { ...m, content: "다른 글" } : i === 3 ? { ...m, content: "참고" } : m);
    const untouched = await h.beforeRequest[0](gone, "model");
    assert.deepStrictEqual(untouched.map((m) => m.content), gone.map((m) => m.content), "an older matching user row is never rewritten");
  } finally { await state.unload(); }
});

test("1.4 I081: a request handed back sends the fingerprints of the plugin's messages and of the improved input it holds; a fresh request sends none", async () => {
  const block = memoryBlock("- M1\n"), after = guideMsg("[서사 참고]\n- 약속\n");
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]),
    injectReply: { block, guide: { after_memory: after }, input_rewrite: { from: "묻는다", to: "A 묻는다" } } };
  const h = await loadPlugin(state);
  const print = (text) => text.slice(text.indexOf(" | ") + 3, text.indexOf("]\n"));
  const out = await h.beforeRequest[0]([{ role: "user", content: "묻는다" }], "model");
  assert.deepStrictEqual(state.injects[state.injects.length - 1].handed_back, [], "a fresh request");
  // the host's retry: the same request back; the backend (holding the
  // improvement's print) answers without another improvement
  state.injectReply = { block, guide: { after_memory: after } };
  const again = await h.beforeRequest[0](JSON.parse(JSON.stringify(out)), "model");
  const sent = state.injects[state.injects.length - 1].handed_back;
  assert.ok(sent.includes(print(block)) && sent.includes(print(after)), "block and guide prints: " + JSON.stringify(sent));
  const fp = (text) => print(memoryBlock(text)); // a text's fingerprint as the block title carries it
  assert.ok(sent.some((p) => p.startsWith("rw:") && p.endsWith(":" + fp("묻는다"))), "the improved input's print, with the text it improved: " + JSON.stringify(sent));
  assert.deepStrictEqual(again.map((m) => m.content), out.map((m) => m.content), "the retry's request as the first");
  // a later plugin put a message at the end, a request trigger one at the
  // start: the improvement is still seen
  const shifted = JSON.parse(JSON.stringify(out));
  shifted.push({ role: "system", content: "later plugin" });
  await h.beforeRequest[0](shifted, "model");
  assert.ok(state.injects[state.injects.length - 1].handed_back.some((p) => p.startsWith("rw:")), "a message added at the end");
  const prefilled = JSON.parse(JSON.stringify(out));
  prefilled.push({ role: "assistant", content: "prefill" });
  await h.beforeRequest[0](prefilled, "model");
  assert.ok(state.injects[state.injects.length - 1].handed_back.some((p) => p.startsWith("rw:")), "an assistant prefill at the end");
  const both = [{ role: "system", content: "trigger" }, ...JSON.parse(JSON.stringify(out))];
  await h.beforeRequest[0](both, "model");
  assert.ok(state.injects[state.injects.length - 1].handed_back.some((p) => p.startsWith("rw:")), "a message added at the start");
  // only the improvement came back (no memory, no guide): it is still seen
  state.injectReply = { block: "" };
  await h.beforeRequest[0]([{ role: "user", content: "A 묻는다" }], "model");
  assert.deepStrictEqual(state.injects[state.injects.length - 1].handed_back.filter((p) => p.startsWith("rw:")).length, 1, "the improvement alone is still seen");
  // the improved text only in an earlier turn (before the last reply): not this turn's
  await h.beforeRequest[0]([{ role: "user", content: "A 묻는다" }, { role: "assistant", content: "답" }, { role: "user", content: "다음" }], "model");
  assert.deepStrictEqual(state.injects[state.injects.length - 1].handed_back, [], "an earlier turn's text is not this turn's improvement");
  // the input improved while a preset after it holds the same original
  // text (only the input is replaced): the retry is still seen
  state.injectReply = { block: "", input_rewrite: { from: "묻는다", to: "D 묻는다" } };
  const withPreset = await h.beforeRequest[0]([{ role: "user", content: "묻는다" }, { role: "user", content: "묻는다" }], "model");
  assert.deepStrictEqual(withPreset.map((m) => m.content), ["D 묻는다", "묻는다"], "only the input is improved");
  state.injectReply = { block: "" };
  await h.beforeRequest[0](JSON.parse(JSON.stringify(withPreset)), "model");
  assert.deepStrictEqual(state.injects[state.injects.length - 1].handed_back.filter((p) => p.startsWith("rw:")).length, 1, "the retry with the preset still holding the original text");
  // the user's own text back (a trigger restored it): no improvement print
  await h.beforeRequest[0]([{ role: "user", content: "묻는다" }], "model");
  assert.deepStrictEqual(state.injects[state.injects.length - 1].handed_back, [], "the user's text is not an improvement");
  await state.unload();
});

test("1.4 I081: a chat a main request went for stays among the 50 whose improvements are known (as the backend keeps its answers)", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { ...chat([]), id: "A" } };
  const h = await loadPlugin(state);
  const improve = async (id) => {
    state.rereadChat = { ...chat([]), id };
    state.injectReply = { block: "", input_rewrite: { from: "now", to: id + " now" } };
    return h.beforeRequest[0]([{ role: "user", content: "now" }], "model");
  };
  const outA = await improve("A");
  for (let i = 0; i < 49; i++) await improve("c" + i);
  // A's retry: still known, and A becomes the chat used last
  state.rereadChat = { ...chat([]), id: "A" };
  state.injectReply = { block: "" };
  await h.beforeRequest[0](JSON.parse(JSON.stringify(outA)), "model");
  assert.strictEqual(state.injects[state.injects.length - 1].handed_back.filter((p) => p.startsWith("rw:")).length, 1, "A known after 49 others");
  await improve("c49");
  state.rereadChat = { ...chat([]), id: "A" };
  state.injectReply = { block: "" };
  await h.beforeRequest[0](JSON.parse(JSON.stringify(outA)), "model");
  assert.strictEqual(state.injects[state.injects.length - 1].handed_back.filter((p) => p.startsWith("rw:")).length, 1, "A, used after the others, outlives the oldest");
  await state.unload();
});

test("narrative support: an improved input that is a substring of the original (words removed) still replaces it; one that contains the original is applied once", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), injectReply: { block: "", input_rewrite: { from: "오늘 오늘 갔어", to: "오늘 갔어" } } };
  const h = await loadPlugin(state);
  const out = await h.beforeRequest[0]([{ role: "user", content: "오늘 오늘 갔어" }], "model");
  assert.deepStrictEqual(out.map((m) => m.content), ["오늘 갔어"], "the original went out unchanged");
  const again = await h.beforeRequest[0](JSON.parse(JSON.stringify(out)), "model");
  assert.deepStrictEqual(again.map((m) => m.content), ["오늘 갔어"], "applied twice");
  // the improved text holds the original (a phrase added): handed back, still once
  state.injectReply = { block: "", input_rewrite: { from: "묻는다", to: "(기억) 묻는다 (끝)" } };
  const o2 = await h.beforeRequest[0]([{ role: "user", content: "묻는다" }], "model");
  assert.deepStrictEqual(o2.map((m) => m.content), ["(기억) 묻는다 (끝)"]);
  const a2 = await h.beforeRequest[0](JSON.parse(JSON.stringify(o2)), "model");
  assert.deepStrictEqual(a2.map((m) => m.content), ["(기억) 묻는다 (끝)"], "replaced twice");
  // to is a part of from and another message of the turn also holds from: only the input is changed, also when handed back
  state.injectReply = { block: "", input_rewrite: { from: "오늘 오늘 갔어", to: "오늘 갔어" } };
  const two = [{ role: "user", content: "오늘 오늘 갔어" }, { role: "user", content: "참고: 오늘 오늘 갔어" }];
  const t1 = await h.beforeRequest[0](two, "model");
  assert.deepStrictEqual(t1.map((m) => m.content), ["오늘 갔어", "참고: 오늘 오늘 갔어"]);
  const t2 = await h.beforeRequest[0](JSON.parse(JSON.stringify(t1)), "model");
  assert.deepStrictEqual(t2.map((m) => m.content), ["오늘 갔어", "참고: 오늘 오늘 갔어"], "the other message was rewritten on the second call");
  // one message holds from twice: the last is changed, and a request handed back (twice) keeps that result
  state.injectReply = { block: "", input_rewrite: { from: "오늘 오늘 갔어", to: "오늘 갔어" } };
  const one = [{ role: "user", content: "참고: 오늘 오늘 갔어 / 오늘 오늘 갔어" }];
  const r1 = await h.beforeRequest[0](one, "model");
  assert.deepStrictEqual(r1.map((m) => m.content), ["참고: 오늘 오늘 갔어 / 오늘 갔어"]);
  const r2 = await h.beforeRequest[0](JSON.parse(JSON.stringify(r1)), "model");
  const r3 = await h.beforeRequest[0](JSON.parse(JSON.stringify(r2)), "model");
  assert.deepStrictEqual([r2, r3].map((r) => r[0].content), ["참고: 오늘 오늘 갔어 / 오늘 갔어", "참고: 오늘 오늘 갔어 / 오늘 갔어"], "rewritten again when handed back");
  // a new request with the same original input is rewritten again
  const r4 = await h.beforeRequest[0](one, "model");
  assert.deepStrictEqual(r4.map((m) => m.content), ["참고: 오늘 오늘 갔어 / 오늘 갔어"]);
  // an empty improved text never replaces
  state.injectReply = { block: "", input_rewrite: { from: "묻는다", to: "" } };
  const e1 = await h.beforeRequest[0]([{ role: "user", content: "묻는다" }], "model");
  assert.deepStrictEqual(e1.map((m) => m.content), ["묻는다"]);
  await state.unload();
});

test("with text capture off the input text is not sent for delivery", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), captureOff: true };
  const h = await loadPlugin(state);
  state.injects = [];
  await h.beforeRequest[0]([{ role: "user", content: "private words" }], "model");
  assert.strictEqual(state.injects.length, 1);
  assert.strictEqual(state.injects[0].input, "", "input text sent with capture off");
  assert.ok(!JSON.stringify(state.injects[0]).includes("private words"));
  await state.unload();
});

test("a disabled stored user leaves the enabled reply's host payload fingerprints intact", async (t) => {
  const reply = "리나의 답변 🌿";
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([
    { role: "user", chatId: "u1", data: "disabled input", disabled: true },
    { role: "char", chatId: "a1", data: reply, disabled: false },
  ]) };
  const hooks = await loadPlugin(state);
  t.after(state.unload);
  const signature = (s) => memoryBlock(s).match(/([0-9a-f]{16})\]/)[1];
  const messages = [{ role: "system", content: "preset" }, { role: "assistant", content: reply, cachePoint: true }];
  const expected = messages.map(({ role, content }) => ({ role, len: content.length, h: signature(content), text: content }));
  assert.deepStrictEqual(await hooks.beforeRequest[0](messages, "model"), messages);
  const inject = state.injects.at(-1);
  assert.strictEqual(inject.input, "");
  assert.deepStrictEqual(inject.payload, expected);
  assert.deepStrictEqual(inject.placement_messages, [{ role: "system", marker: false }, { role: "assistant", marker: false, cachePoint: true }]);
  const observed = inject.observation.events.find((event) => event.hook === "beforeRequest");
  assert.deepStrictEqual(observed.stored_chat.rows.map(({ role, disabled }) => [role, disabled]), [["user", true], ["char", false]]);
  assert.deepStrictEqual(observed.payload.messages.map(({ role, content }) => ({ role, ...content })), expected.map(({ text, ...print }) => print));
  state.captureOff = true;
  await hooks.beforeRequest[0](messages, "model");
  assert.deepStrictEqual(state.injects.at(-1).payload, expected.map(({ text, ...print }) => print));
});

test("capture fails closed after a successful plaintext setting read", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  await h.beforeRequest[0]([{ role: "user", content: "first plaintext input" }], "model");
  assert.strictEqual(state.injects.at(-1).input, "first plaintext input");
  state.rejectCaptureSetting = true;
  await h.beforeRequest[0]([{ role: "user", content: "second private input" }], "model");
  await tick(20);
  assert.strictEqual(state.injects.at(-1).input, "");
  assert.ok(!JSON.stringify(state.calls).includes("second private input"));
  state.rejectCaptureSetting = false;
  await h.beforeRequest[0]([{ role: "user", content: "explicit plaintext capture" }], "model");
  assert.strictEqual(state.injects.at(-1).input, "explicit plaintext capture");
  await state.unload();
});

test("output sends the event snapshot separately from the re-read, with variable values sent once", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: [], scriptstate: {} } };
  const h = await loadPlugin(state);
  state.rereadChat = chat([{ role: "user", chatId: "u1", data: "hi" }, { role: "char", chatId: "a1", data: "LATER EDIT" }]);
  state.calls = [];
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: chat([{ role: "user", chatId: "u1", data: "hi" }, { role: "char", chatId: "a1", generationInfo: { generationId: "g1" }, data: "AT EVENT" }]) });
  await tick(30);
  const ev = state.calls.flatMap((c) => (c.body ? c.body.events : [])).find((e) => e.hook === "output");
  assert.ok(ev, "output event not sent");
  assert.strictEqual(ev.event_chat.rows[1].data.text, "AT EVENT");
  assert.strictEqual(ev.event_chat.rows[1].generation_id, "g1");
  assert.strictEqual(ev.reread_chat.rows[1].data.text, "LATER EDIT");
  assert.strictEqual(ev.event_chat.scriptstate["$__yumi_tr.ab"].text, '{"model":"orig"}');
  assert.strictEqual(ev.event_chat.scriptstate.other.text, "secret-ish", "chat variable values go to the backend (story date)");
  assert.strictEqual(ev.event_chat.scriptstate.other.translation_record, undefined);
  assert.strictEqual(ev.reread_chat.scriptstate.other.text, undefined, "the re-read of the same event carries a value already sent only as its fingerprint");
  assert.strictEqual(ev.reread_chat.scriptstate.other.h, ev.event_chat.scriptstate.other.h);
  // acknowledged and unchanged: the next observation sends only its fingerprint
  state.calls = [];
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: chat([{ role: "user", chatId: "u1", data: "hi" }, { role: "char", chatId: "a1", generationInfo: { generationId: "g1" }, data: "AT EVENT" }]) });
  await tick(30);
  const again = state.calls.flatMap((c) => (c.body ? c.body.events : [])).find((e) => e.hook === "output");
  assert.ok(again, "second output not sent");
  assert.strictEqual(again.event_chat.scriptstate.other.text, undefined, "an unchanged variable value is sent once");
  assert.ok(again.event_chat.scriptstate.other.h, "its fingerprint still goes");
  await state.unload();
});

const sentEvents = (state) => state.calls.filter((c) => c.url.endsWith("/observe") && c.ok !== false).flatMap((c) => c.body.events);

test("seq increases by one per observation and is never reused", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  const startup = sentEvents(state);
  assert.strictEqual(startup.filter((e) => e.hook === "load").length, 1);
  for (let i = 0; i < 5; i++) await h.input[0]("m" + i);
  await tick(50);
  const events = sentEvents(state);
  assert.deepStrictEqual(events.filter((e) => e.hook === "input").map((e) => e.content.text),
    Array.from({ length: 5 }, (_, i) => "m" + i));
  const seqs = events.map((e) => e.seq);
  assert.strictEqual(seqs.length, startup.length + 5, "expected five new input observations");
  assert.deepStrictEqual(seqs, seqs.map((_, i) => i + 1), "seq: " + seqs);
  await state.unload();
});

test("a failed send is retried by the timer without any new host event", async () => {
  const state = { storeData: {}, calls: [], backendUp: false, rereadChat: chat([]), longTimers: [] };
  const h = await loadPlugin(state);
  await h.input[0]("waiting");
  await tick(30);
  assert.ok(state.longTimers.length >= 1, "no retry scheduled");
  state.backendUp = true;
  state.calls = [];
  state.longTimers.shift()();
  await tick(50);
  assert.ok(sentEvents(state).some((e) => e.hook === "input" && e.content.text === "waiting"), "retry did not send");
  await state.unload();
});

test("no retry is scheduled after unload", async () => {
  const state = { storeData: {}, calls: [], backendUp: false, rereadChat: chat([]), longTimers: [] };
  await loadPlugin(state);
  await tick(30);
  const pending = state.longTimers.filter((timer) => !timer.cleared);
  assert.ok(pending.length > 0, "no pending retry before unload");
  await state.unload();
  assert.ok(pending.every((timer) => timer.cleared), "retry timer was not cancelled on unload");
  const calls = state.calls.length;
  const timers = state.longTimers.length;
  for (const timer of pending) timer();
  await tick(50);
  assert.strictEqual(state.calls.length, calls, "cancelled retry made a request after unload");
  assert.strictEqual(state.longTimers.length, timers, "retry scheduled after unload");
});

test("overflow while a batch is in flight never removes unsent events", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  await tick(30);
  let release;
  state.gate = new Promise((r) => (release = r));
  state.calls = [];
  await h.input[0]("first");          // goes out and is held
  for (let i = 1; i <= 2001; i++) await h.input[0]("later-" + i);
  state.gate = null;
  release();
  await tick(400);
  const sent = new Set(sentEvents(state).filter((e) => e.hook === "input").map((e) => e.content.text));
  const reported = state.calls.reduce((n, c) => n + (c.body ? c.body.dropped_before || 0 : 0), 0);
  const all = ["first"].concat(Array.from({ length: 2001 }, (_, i) => "later-" + (i + 1)));
  const missing = all.filter((t) => !sent.has(t));
  assert.ok(sent.has("first"), "in-flight event lost");
  assert.strictEqual(missing.length, reported, "missing " + missing.length + " but reported " + reported + ": " + missing.slice(0, 5));
  assert.deepStrictEqual(savedOutbox(state.storeData).queue, []);
  await state.unload();
});

test("hung plugin storage does not hold beforeRequest", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  state.hangStorage = true;
  const msgs = [{ role: "user", content: "hi" }];
  const out = await Promise.race([h.beforeRequest[0](msgs, "model"), tick(500).then(() => "timeout")]);
  assert.strictEqual(out, msgs, "beforeRequest was held by storage");
});

test("load sends the stored chat for the backend to restore from", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([{ role: "user", chatId: "u1", data: "hi" }]) };
  await loadPlugin(state);
  await tick(30);
  const load = sentEvents(state).find((e) => e.hook === "load");
  assert.ok(load && load.stored_chat && load.stored_chat.rows[0].data.text === "hi", "load without chat");
  await state.unload();
});

test("snapshots name the chat and, for the open character, the character", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { ...chat([{ role: "user", chatId: "u1", data: "hi" }]), name: "첫 채팅" } };
  const h = await loadPlugin(state);
  await tick(30);
  const load = sentEvents(state).find((e) => e.hook === "load");
  assert.deepStrictEqual([load.stored_chat.name, load.stored_chat.char_name], ["첫 채팅", "Lina"]);
  // an output of another character's chat (the user moved on) carries no character name
  state.charIndex = 3;
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 0, chat: state.rereadChat });
  await tick(30);
  const out = sentEvents(state).find((e) => e.hook === "output");
  assert.deepStrictEqual([out.event_chat.name, out.event_chat.char_name], ["첫 채팅", null]);
  await state.unload();
});

const rowsOf = (state, hook) => sentEvents(state).filter((e) => e.hook === hook).map((e) => e.stored_chat.rows);

test("a row's text is sent once; unchanged rows go as fingerprints, changed or reverted rows with text", async () => {
  const msgs = [{ role: "user", chatId: "u1", data: "same" }, { role: "char", chatId: "a1", data: "v1" }];
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: msgs, scriptstate: {} } };
  const h = await loadPlugin(state);
  await tick(30);
  state.calls = [];
  await h.beforeRequest[0]([], "m");
  await tick(30);
  msgs[1].data = "v2";
  await h.beforeRequest[0]([], "m");
  await tick(30);
  msgs[1].data = "v1"; // earlier candidate chosen again
  await h.beforeRequest[0]([], "m");
  await tick(30);
  const [r1, r2, r3] = rowsOf(state, "beforeRequest");
  assert.strictEqual(r1[0].data.text, undefined, "unchanged row resent with text after the load ack");
  assert.ok(r1[0].data.h && r1[0].data.len === 4, "fingerprint missing");
  assert.strictEqual(r2[1].data.text, "v2");
  assert.strictEqual(r3[1].data.text, "v1", "reverting to an earlier text must send it again");
  await state.unload();
});

test("texts are not marked sent until acknowledged, and resend_text sends everything again", async () => {
  const msgs = [{ role: "user", chatId: "u1", data: "hello" }];
  const state = { storeData: {}, calls: [], backendUp: false, rereadChat: { id: "chat-1", message: msgs, scriptstate: {} } };
  const h = await loadPlugin(state);
  await tick(30);
  await h.beforeRequest[0]([], "m"); // load + this both unacknowledged
  state.backendUp = true;
  state.calls = [];
  await h.beforeRequest[0]([], "m");
  await tick(50);
  const all = rowsOf(state, "beforeRequest");
  assert.ok(all.length >= 2 && all.every((r) => r[0].data.text === "hello"), "text dropped before acknowledgement");
  state.resendNext = true;
  await h.beforeRequest[0]([], "m"); // its ack says resend
  await tick(30);
  state.calls = [];
  await h.beforeRequest[0]([], "m");
  await tick(30);
  assert.strictEqual(rowsOf(state, "beforeRequest")[0][0].data.text, "hello", "resend_text ignored");
  await state.unload();
});

test("the outgoing prompt is sent as fingerprints only", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  state.calls = [];
  await h.beforeRequest[0]([{ role: "system", content: "very long prompt" }], "m");
  await tick(30);
  const ev = sentEvents(state).find((e) => e.hook === "beforeRequest");
  assert.strictEqual(ev.payload.messages[0].content.text, undefined);
  assert.strictEqual(ev.payload.messages[0].content.len, 16);
  await state.unload();
});

test("outbox saves run one at a time, so an older save never lands last", async () => {
  const state = { storeData: {}, calls: [], backendUp: false, rereadChat: chat([]), releaseSaves: [] };
  const h = await loadPlugin(state);
  await tick(30);
  state.deferStorage = true;
  await h.input[0]("a");
  await h.input[0]("b");
  await tick(20);
  for (let i = 0; i < 20 && state.releaseSaves.length; i++) { state.releaseSaves.shift()(); await tick(10); }
  assert.strictEqual(state.maxPendingSaves, 1, "saves overlapped: " + state.maxPendingSaves);
  const texts = savedOutbox(state.storeData).queue.filter((e) => e.hook === "input").map((e) => e.content.text);
  assert.deepStrictEqual(texts, ["a", "b"], "last save is not the newest outbox");
  state.deferStorage = false;
  await state.unload();
});

test("events dropped by overflow leave no pending text records behind", async () => {
  const msgs = [{ role: "user", chatId: "u1", data: "t0" }];
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: msgs, scriptstate: {} } };
  const h = await loadPlugin(state);
  await tick(30);
  let release;
  state.gate = new Promise((r) => (release = r));
  for (let i = 1; i <= 2100; i++) { msgs[0].data = "t" + i; await h.beforeRequest[0]([], "m"); }
  state.gate = null;
  release();
  await tick(800);
  assert.deepStrictEqual(savedOutbox(state.storeData).queue, []);
  const pendingLike = state.maps.filter((m) => [...m.keys()].some((k) => /^[a-z0-9]+-[a-z0-9]+:\d+$/.test(k)));
  assert.strictEqual(pendingLike.reduce((n, m) => n + m.size, 0), 0, "pending text records left after overflow");
  await state.unload();
});

test("a lone surrogate is sent as U+FFFD, as the backend will read it", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: [{ role: "user", chatId: "u1", data: "a\ud800b" }], scriptstate: {} } };
  await loadPlugin(state);
  await tick(30);
  const load = sentEvents(state).find((e) => e.hook === "load");
  assert.strictEqual(load.stored_chat.rows[0].data.text, "a�b");
  await state.unload();
});

test("an event whose request timed out is not dropped by overflow, and goes out before later ones", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), longTimers: [], fetchTimers: [] };
  const h = await loadPlugin(state);
  await tick(30);
  let release;
  state.gate = new Promise((r) => (release = r));
  state.calls = [];
  await h.input[0]("first");
  await tick(10);
  // the outbox fills while "first" is in flight
  for (let i = 1; i <= 1999; i++) await h.input[0]("later-" + i);
  const timer = state.fetchTimers.find((t) => !t.cleared);
  assert.ok(timer, "request timeout not armed");
  timer.fn(); // the request times out; its fate at the backend is unknown
  await tick(10);
  // the next observations overflow the outbox before any new send
  for (let i = 2000; i <= 2001; i++) await h.input[0]("later-" + i);
  assert.ok(savedOutbox(state.storeData).queue.some((e) => e.content && e.content.text === "first"), "timed-out event dropped by overflow");
  state.gate = null;
  release();
  for (let i = 0; i < 20 && state.longTimers.length; i++) { state.longTimers.shift()(); await tick(100); }
  await tick(300);
  const sentAll = state.calls.filter((c) => c.url.endsWith("/observe")).flatMap((c) => c.body.events).filter((e) => e.hook === "input").map((e) => e.content.text);
  const firstAfterTimeout = sentAll.indexOf("first", 1);
  assert.ok(firstAfterTimeout >= 0, "timed-out event never resent");
  assert.ok(sentAll.slice(1, firstAfterTimeout).every((t) => t === "first"), "a later event went out before the timed-out one was resent");
  const reported = state.calls.reduce((n, c) => n + (c.body ? c.body.dropped_before || 0 : 0), 0);
  const all = ["first"].concat(Array.from({ length: 2001 }, (_, i) => "later-" + (i + 1)));
  assert.strictEqual(all.filter((t) => !sentAll.includes(t)).length, reported);
  await state.unload();
});

test("large events are sent in requests of at most 8 MiB, so none is stuck", async () => {
  const msgs = [{ role: "user", chatId: "u1", data: "x" }];
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: msgs, scriptstate: {} } };
  const h = await loadPlugin(state);
  await tick(30);
  let release;
  state.gate = new Promise((r) => (release = r));
  for (let i = 0; i < 60; i++) { msgs[0].data = String(i).padEnd(180000, "y"); await h.beforeRequest[0]([], "m"); }
  state.gate = null;
  release();
  await tick(1500);
  const sizes = state.calls.filter((c) => c.url.endsWith("/observe")).map((c) => JSON.stringify(c.body).length);
  assert.deepStrictEqual(savedOutbox(state.storeData).queue, [], "events left unsent");
  assert.ok(sizes.slice(1).every((n) => n <= (8 << 20) + 4096), "request over 8 MiB: " + Math.max(...sizes));
  assert.ok(sizes.length > 2, "expected several requests");
  await state.unload();
});

test("acknowledged texts of older chats are dropped; a chat visited again sends its texts once more", async () => {
  const chats = { A: [{ role: "user", chatId: "a1", data: "in A" }], B: [{ role: "user", chatId: "b1", data: "in B" }], C: [{ role: "user", chatId: "c1", data: "in C" }] };
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "A", message: chats.A, scriptstate: {} } };
  const h = await loadPlugin(state);
  const visit = async (id) => { state.rereadChat = { id, message: chats[id], scriptstate: {} }; await h.beforeRequest[0]([], "m"); await tick(30); };
  await visit("A");
  await visit("B");
  await visit("C");
  const lastSentMap = state.maps.find((m) => [...m.keys()].some((k) => /^[ABC]\|c:/.test(k)));
  assert.ok(lastSentMap && ![...lastSentMap.keys()].some((k) => k.startsWith("A|")), "chat A texts still kept");
  state.calls = [];
  await visit("A");
  const ev = sentEvents(state).find((e) => e.hook === "beforeRequest");
  assert.strictEqual(ev.stored_chat.rows[0].data.text, "in A", "revisited chat sent without text");
  await state.unload();
});

// ---- outbox counterexamples, kept as regressions ----

test("an event sent before a reload stays protected and goes out first after a full outbox reload", async () => {
  const rows = [{ role: "user", chatId: "u", data: "question" }, { role: "char", chatId: "a", generationInfo: { generationId: "g" }, data: "answer" }];
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "reload-case", message: rows, scriptstate: {} }, longTimers: [], fetchTimers: [] };
  const h = await loadPlugin(state);
  await tick(30);
  state.calls = [];
  state.gate = new Promise(() => {}); // the request never answers
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: state.rereadChat });
  await tick(10);
  await h.beforeRequest[0]([], "m");
  for (let i = 0; i < 1998; i++) await h.input[0]("filler-" + i);
  const lost = savedOutbox(state.storeData).queue.find((e) => e.hook === "output");
  state.fetchTimers.find((t) => !t.cleared).fn(); // times out
  await tick(30);
  // hard reload: a new plugin instance from the saved outbox
  const next = { storeData: JSON.parse(JSON.stringify(state.storeData)), calls: [], backendUp: true, rereadChat: state.rereadChat, longTimers: [], fetchTimers: [] };
  await loadPlugin(next);
  await tick(300);
  const sent = next.calls.filter((c) => c.url.endsWith("/observe")).flatMap((c) => c.body.events);
  assert.ok(sent.length && sent[0].boot_id === lost.boot_id && sent[0].seq === lost.seq, "attempted output not sent first after reload");
  await next.unload();
});

for (const withoutTextEncoder of [false, true]) {
  test("multi-event requests stay within 8 MiB of UTF-8 for Korean text" + (withoutTextEncoder ? " (no TextEncoder)" : ""), async () => {
    const row = { role: "user", chatId: "u", data: "initial" };
    const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "bytes", message: [row], scriptstate: {} }, withoutTextEncoder };
    const h = await loadPlugin(state);
    await tick(30);
    state.calls = [];
    let release;
    state.gate = new Promise((r) => (release = r));
    for (let i = 0; i < 10; i++) { row.data = i + "한".repeat(800000); await h.beforeRequest[0]([], "m"); }
    state.gate = null;
    release();
    await tick(1500);
    const sizes = state.calls.filter((c) => c.body).map((c) => ({ events: c.body.events.length, utf8: Buffer.byteLength(JSON.stringify(c.body), "utf8") }));
    assert.deepStrictEqual(savedOutbox(state.storeData).queue, []);
    assert.ok(sizes.filter((s) => s.events > 1).every((s) => s.utf8 <= 8 << 20), "over 8 MiB: " + JSON.stringify(sizes));
    await state.unload();
  });
}

test("a late acknowledgement does not bring back texts of chats already dropped", async () => {
  const mk = (id) => ({ id, message: [{ role: "user", chatId: "u", data: "text-" + id }], scriptstate: {} });
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: mk("A") };
  const h = await loadPlugin(state);
  await tick(30);
  let release;
  state.gate = new Promise((r) => (release = r));
  for (const id of ["A", "B", "C", "D"]) { state.rereadChat = mk(id); await h.beforeRequest[0]([], "m"); }
  state.gate = null;
  release();
  await tick(200);
  const keys = state.maps.flatMap((m) => [...m.keys()]).filter((k) => /^[ABCD]\|c:/.test(k));
  assert.ok(keys.every((k) => k.startsWith("C|") || k.startsWith("D|")), "kept: " + keys);
  await state.unload();
});

// ---- slow storage counterexamples, kept as regressions ----

test("with slow device storage no batch leaves before its sent-mark is saved, and an output survives a full reload", async () => {
  const rows = [{ role: "user", chatId: "u", data: "question" }, { role: "char", chatId: "a", generationInfo: { generationId: "g" }, data: "answer" }];
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "reload-case", message: rows, scriptstate: {} } };
  const h = await loadPlugin(state);
  await tick(30);
  state.calls = [];
  let release;
  state.gate = new Promise((r) => (release = r));
  await h.input[0]("blocker"); // its request is held
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: state.rereadChat });
  await h.beforeRequest[0]([], "m");
  for (let i = 0; i < 1997; i++) await h.input[0]("filler-" + i);
  await tick(30);
  const output = savedOutbox(state.storeData).queue.find((e) => e.hook === "output");
  // device storage stalls; the held request is then answered
  state.hangStorage = true;
  state.gate = new Promise(() => {});
  release();
  await tick(50);
  const sentNow = state.calls.filter((c) => c.url.endsWith("/observe")).flatMap((c) => c.body.events);
  assert.ok(!sentNow.some((e) => e.seq === output.seq && e.boot_id === output.boot_id), "a batch left before its sent-mark was saved");
  // hard reload from the last completed save
  const next = { storeData: JSON.parse(JSON.stringify(state.storeData)), calls: [], backendUp: true, rereadChat: state.rereadChat };
  await loadPlugin(next);
  await tick(300);
  const wire = next.calls.filter((c) => c.url.endsWith("/observe")).flatMap((c) => c.body.events);
  assert.ok(wire.some((e) => e.seq === output.seq && e.boot_id === output.boot_id), "the output was dropped on reload");
  await next.unload();
});

test("overflow drops other observations before an output", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  await tick(30);
  let release;
  state.gate = new Promise((r) => (release = r));
  await h.input[0]("blocker");
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 0, chat: chat([]) });
  for (let i = 0; i < 2100; i++) await h.input[0]("filler-" + i);
  assert.ok(savedOutbox(state.storeData).queue.some((e) => e.hook === "output"), "output dropped while inputs remained");
  state.gate = null;
  release();
  await tick(500);
  await state.unload();
});

test("a multi-event request is at most 8 MiB including the request around the events", async () => {
  const s = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(s);
  await tick(30);
  s.calls = [];
  let release;
  s.gate = new Promise((r) => (release = r));
  await h.input[0]("block");
  await tick(10);
  const probe = JSON.parse(JSON.stringify(s.calls.at(-1).body.events.at(-1)));
  const estimate = (seq, n) => { const e = JSON.parse(JSON.stringify(probe)); e.seq = seq; e.content = { len: n, h: "0".repeat(16), text: "x".repeat(n) }; return Buffer.byteLength(JSON.stringify(e), "utf8") + 1; };
  const n1 = 4194000;
  const n2 = (8 << 20) - estimate(probe.seq + 1, n1) - estimate(probe.seq + 2, n1) + n1; // the two events alone fill 8 MiB
  await h.input[0]("x".repeat(n1));
  await h.input[0]("x".repeat(n2));
  s.gate = null;
  release();
  await tick(400);
  const sizes = s.calls.filter((c) => c.body).map((c) => ({ events: c.body.events.length, utf8: Buffer.byteLength(JSON.stringify(c.body), "utf8") }));
  assert.ok(sizes.every((x) => x.events === 1 || x.utf8 <= 8 << 20), "over 8 MiB: " + JSON.stringify(sizes));
  await s.unload();
});

test("two devices on one server storage keep their own outboxes", async () => {
  // PocketRisu: plugin storage is on the server, one for every device
  const server = {};
  const a = { storeData: server, local: {}, calls: [], backendUp: false, rereadChat: chat([]) };
  const b = { storeData: server, local: {}, calls: [], backendUp: false, rereadChat: chat([]) };
  let ha = await loadPlugin(a);
  const hb = await loadPlugin(b);
  await ha.input[0]("from device A");
  await hb.input[0]("from device B");
  await tick(20);
  await b.unload();
  await a.unload();
  const keys = [...new Set(Object.keys(server).filter((k) => k.startsWith("ac2_outbox_v1")).map((k) => k.split("@")[0]))];
  assert.strictEqual(keys.length, 2, "one outbox per device: " + keys);
  ha = await loadPlugin(a); // device A reloads and the backend is back
  a.backendUp = true;
  a.calls = [];
  await ha.input[0]("A again");
  await tick(50);
  const sent = a.calls.filter((c) => c.url.endsWith("/observe")).flatMap((c) => c.body.events);
  assert.ok(sent.some((e) => e.hook === "input" && e.content.text === "from device A"), "device A's unsent input lost");
  assert.ok(!sent.some((e) => e.content && e.content.text === "from device B"), "device A sent device B's outbox");
  const bKey = keys.find((k) => k.endsWith(":" + b.local.ac2_device_id));
  assert.ok(savedOutbox(server, bKey).queue.some((e) => e.hook === "input" && e.content.text === "from device B"), "device B's outbox was overwritten");
  await a.unload();
});

test("a phone on the same PocketRisu server uses the token another device saved; the address stays each device's own", async () => {
  const server = {};
  // device A saved its address and token before the token was shared
  const a = { storeData: server, local: { ac2_conn_v1: JSON.stringify({ url: "http://127.0.0.1:28190", token: "TOK-A" }) }, calls: [], backendUp: true, rereadChat: chat([]) };
  const ha = await loadPlugin(a);
  await ha.input[0]("from the PC");
  await tick(50);
  assert.ok(a.calls.some((c) => c.url.startsWith("http://127.0.0.1:28190/") && c.token === "TOK-A"), "device A: its own address and token");
  // the phone has nothing of its own
  const b = { storeData: server, local: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const hb = await loadPlugin(b);
  await hb.input[0]("from the phone");
  await tick(50);
  const sent = b.calls.filter((c) => c.url.endsWith("/observe"));
  assert.ok(sent.length > 0 && sent.every((c) => c.token === "TOK-A"), "the phone sent without the shared token: " + JSON.stringify(sent.map((c) => c.token)));
  assert.ok(sent.every((c) => c.url.startsWith("http://backend/")), "the phone keeps its own address (its argument), not device A's");
  await b.unload();
  await a.unload();
});

test("a system message the plugin did not put in stays, even with the same opening words", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  const own = { role: "system", content: "[Archive Center: user installation instructions]" };
  const out = await h.beforeRequest[0]([own, { role: "user", content: "now" }], "model");
  assert.deepStrictEqual(out.map((m) => m.content), [own.content, "now"]);
  await state.unload();
});

test("the carried observations, with the batch around them, stay within 8 MiB", async () => {
  const LIMIT = 8 << 20;
  const row = { role: "user", chatId: "u1", data: "x" };
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([row]), gate: new Promise(() => {}) };
  const h = await loadPlugin(state); // nothing is acknowledged
  state.injects = [];
  await h.beforeRequest[0]([], "m");
  const first = state.injects[0].observation;
  const bytes = (v) => Buffer.byteLength(JSON.stringify(v));
  const around = bytes({ ...first, events: [] });
  const known = first.events.reduce((n, e, i) => n + bytes(e) + (i ? 1 : 0), 0);
  // the next event is the last one with the row text grown: sized so the
  // events alone fit and the batch around them does not
  const last = first.events[first.events.length - 1];
  const target = LIMIT - known - 1 - Math.floor(around / 2);
  row.data = "x".repeat(target - bytes(last) + 1);
  await h.beforeRequest[0]([], "m");
  const ask = state.injects[1];
  if (ask.observation) assert.ok(bytes(ask.observation) <= LIMIT, "observation batch over 8 MiB: " + bytes(ask.observation));
  else assert.ok(known + 1 + (target) <= LIMIT && known + 1 + target + around > LIMIT, "fixture does not sit on the boundary");
  state.gate = null;
  await state.unload();
});

test("the plugin's own memory text handed back after many others is still taken out once (no list to expire)", async () => {
  const first = memoryBlock("- A\n");
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), injectReply: { block: first } };
  const h = await loadPlugin(state);
  const kept = JSON.parse(JSON.stringify(await h.beforeRequest[0]([{ role: "user", content: "now" }], "model")));
  for (let i = 0; i < 25; i++) {
    state.injectReply = { block: memoryBlock("- other " + i + "\n") };
    await h.beforeRequest[0]([{ role: "user", content: "x" + i }], "model");
  }
  state.injectReply = { block: first };
  const again = await h.beforeRequest[0](kept, "model");
  assert.strictEqual(again.filter((m) => m.content === first).length, 1, "own memory text put in twice");
  await state.unload();
});

test("a message with the memory title but a wrong fingerprint is not taken out", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  const h = await loadPlugin(state);
  const fake = { role: "system", content: "[Archive Center: records of earlier turns of this story | 0000000000000000]\n- M1\n" };
  const out = await h.beforeRequest[0]([fake, { role: "user", content: "now" }], "model");
  assert.deepStrictEqual(out.map((m) => m.content), [fake.content, "now"]);
  await state.unload();
});

test("editprocess invisibles preserve delivered-block recognition and rewrite idempotence", async () => {
  const block = memoryBlock("- 👩‍🚀 recorded memory\n"), guide = guideMsg("- narrative guide\n");
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]),
    injectReply: { block, guide: { after_memory: guide }, input_rewrite: { from: "ask again", to: "please ask again" } } };
  const h = await loadPlugin(state);
  try {
    const original = [{ role: "user", content: "ask again" }];
    const first = await h.beforeRequest[0](original, "model");
    for (const invisible of ["\u200B", "\u200C", "\u2060", "\uFEFF", "\u00AD"]) {
      const foreign = { role: "system", content: block.replace("recorded", "forged" + invisible) };
      const ordinary = { role: "assistant", content: block.replace("Archive", "Ar" + invisible + "chive") };
      const altered = first.map((m) => ({ ...m, content: m.content.replace("Archive", "Ar" + invisible + "chive")
        .replace("recorded", "re" + invisible + "corded").replace("narrative guide\n", "narrative" + invisible + " guide\n")
        .replace("please", "ple" + invisible + "ase") }));
      const again = await h.beforeRequest[0]([foreign, ordinary, ...altered], "model");
      assert.equal(again.filter((m) => m.content === block).length, 1);
      assert.equal(again.filter((m) => m.content === guide).length, 1);
      assert.deepEqual(again.filter((m) => m.role === "user").map((m) => m.content), ["ple" + invisible + "ase ask again"]);
      assert.ok(again.some((m) => m.content === foreign.content));
      assert.ok(again.some((m) => m.content === ordinary.content));
      assert.equal(state.injects.at(-1).handed_back.length, 3, "block, guide, and rewrite recognized");
      const skipped = await h.beforeRequest[0]([{ role: "user", content: "as" + invisible + "k again" }], "model");
      assert.equal(skipped.find((m) => m.role === "user").content, "as" + invisible + "k again");
      const withPreset = [{ role: "user", content: "as" + invisible + "k again" }, { role: "user", content: "preset: ask again" }];
      const skippedPreset = await h.beforeRequest[0](withPreset, "model");
      assert.deepEqual(skippedPreset.filter((m) => m.role === "user"), withPreset, "the altered input's unmodified preset quote is not rewritten");
    }
    const changedEmoji = { role: "system", content: block.replace("👩‍🚀", "👩🚀") };
    const out = await h.beforeRequest[0]([changedEmoji, ...original], "model");
    assert.ok(out.some((m) => m.content === changedEmoji.content), "ZWJ change invalidates the original fingerprint");
  } finally { await state.unload(); }
});

// The chat chip shows the backend's state: one floating button, replaced in
// place by its id when the state changes; asked again by itself only while
// the state changes by itself, and after each memory request.
test("the status chip follows the backend's state", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), chip: "generating" };
  const h = await loadPlugin(state);
  await tick(20);
  const last = () => state.buttons[state.buttons.length - 1];
  assert.strictEqual(state.buttons.length, 1);
  assert.ok(state.statusAsks[0].endsWith("/v2/runtime?chat_id=chat-1"), "asked without the open chat: " + state.statusAsks[0]);
  assert.strictEqual(last().id, "ac2-chip");
  assert.strictEqual(last().location, "chat"); // the chat menu, not over other screens' close button
  assert.ok(last().name.includes("기억 만드는 중"), last().name);
  assert.strictEqual(state.chipTimers.length, 1, "a changing state is asked again");
  state.chip = "done";
  state.chipTimers.shift().fn();
  await tick(20);
  assert.strictEqual(state.buttons.length, 2);
  assert.strictEqual(last().id, "ac2-chip");
  assert.ok(last().name.includes("기억 정리 완료"), last().name);
  assert.ok(decodeURIComponent(last().icon).includes("#249674"), "done colour");
  assert.strictEqual(state.chipTimers.length, 0, "a settled state is not polled");
  // the same state again does not replace the button
  const asks = state.statusAsks.length;
  await h.beforeRequest[0]([{ role: "user", content: "x" }], "model");
  await tick(20);
  assert.strictEqual(state.statusAsks.length, asks + 1, "not asked after a memory request");
  assert.strictEqual(state.buttons.length, 2, "same state replaced the button");
  // the backend gone: offline, and asked again until it is back
  state.backendUp = false;
  await h.beforeRequest[0]([{ role: "user", content: "y" }], "model");
  await tick(20);
  assert.ok(last().name.includes("연결할 수 없어요"), last().name);
  assert.strictEqual(state.chipTimers.length, 1);
  await state.unload();
  assert.ok(state.chipTimers[0].cleared, "poll left after unload");
});

test("the action icon keeps its archive outline and uses only its corner dot for every backend state", async () => {
  const colors = { done: "#249674", generating: "#4B6ED1", retrying: "#C9822B", embedding_failed: "#B4233C", given_up: "#B4233C", no_critic: "#7A859B", offline: "#7A859B" };
  let outline;
  for (const [chip, color] of Object.entries(colors)) {
    const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), chip };
    try {
      await loadPlugin(state);
      const button = state.buttons.at(-1);
      assert.strictEqual(button.id, "ac2-chip");
      assert.strictEqual(button.location, "chat");
      assert.strictEqual(button.iconType, "img");
      assert.ok(button.name.startsWith("Archive Center 2 "));
      const svg = decodeURIComponent(button.icon.slice("data:image/svg+xml,".length));
      assert.match(svg, /viewBox="0 0 20 20"/);
      assert.ok(!svg.includes("currentColor"));
      const groups = [...svg.matchAll(/<g ([^>]+)>(.*?)<\/g>/g)];
      assert.strictEqual(groups.length, 2, "white underlay then dark archive outline");
      assert.match(groups[0][1], /stroke="#fff"/);
      assert.match(groups[0][1], /stroke-opacity="\.6"/);
      assert.match(groups[0][1], /stroke-width="3"/);
      assert.match(groups[1][1], /stroke="#2A3244"/);
      assert.match(groups[1][1], /stroke-width="1\.6"/);
      for (const group of groups) {
        assert.match(group[1], /fill="none"/);
        assert.match(group[2], /<rect [^>]*rx="4"/);
        assert.match(group[2], /<path d="M2 7h14M6 11h6"/);
      }
      assert.strictEqual(groups[0][2], groups[1][2], "the underlay follows the same outline");
      const dots = svg.match(/<circle [^>]+\/>/g) || [];
      assert.strictEqual(dots.length, 1);
      assert.match(dots[0], /cx="15\.5" cy="15\.5" r="3\.5"/);
      assert.ok(dots[0].includes('fill="' + color + '"'));
      assert.match(dots[0], /stroke="#fff" stroke-width="1\.5"/);
      const fixed = svg.replace(dots[0], "");
      assert.ok(!fixed.includes(color), "state color belongs only to the dot");
      if (outline) assert.strictEqual(fixed, outline, "state must not change the archive outline");
      outline = fixed;
    } finally { if (state.unload) await state.unload(); }
  }
});

test("a reply observed asks for the chip again once the backend has it", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), chip: "done" };
  const h = await loadPlugin(state);
  await tick(20);
  const last = () => state.buttons[state.buttons.length - 1];
  assert.ok(last().name.includes("기억 정리 완료"));
  assert.strictEqual((state.chipTimers || []).length, 0, "a settled state is not polled");
  const asks = state.statusAsks.length;
  state.chip = "generating";
  let open;
  state.gate = new Promise((r) => { open = r; });
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: chat([{ role: "user", chatId: "u1", data: "hi" }, { role: "char", chatId: "a1", data: "reply" }]) });
  await tick(20);
  assert.strictEqual(state.statusAsks.length, asks, "asked before the backend had the reply");
  open();
  state.gate = null;
  await tick(30);
  assert.ok(sentEvents(state).some((e) => e.hook === "output"), "output not sent");
  assert.strictEqual(state.statusAsks.length, asks + 1, "not asked after the reply was sent");
  assert.ok(last().name.includes("기억 만드는 중"), last().name);
  await state.unload();
});

// The models screen with a stand-in document: the plugin's own screen code
// (from the error texts to the status section), the backend answered here.
test("a key typed for one provider is not sent with another", async () => {
  class E {
    constructor(tag) { this.tag = tag; this.children = []; this.listeners = {}; this._value = ""; this.textContent = ""; }
    setAttribute(k, v) { if (k === "value") this.value = v; else this[k] = String(v); }
    addEventListener(k, v) { this.listeners[k] = v; }
    append(...v) { this.children.push(...v); }
    replaceChildren(...v) { this.children = v; }
    get value() { return this.tag === "select" ? ((this.children.find((c) => c.selected) || this.children[0] || {}).value || "") : this._value; }
    set value(v) { if (this.tag === "select") for (const c of this.children) c.selected = c.value === v; else this._value = String(v); }
    querySelector() { return all(this).find((e) => e.role === "status"); }
  }
  const all = (e) => [e, ...e.children.filter((c) => c instanceof E).flatMap(all)];
  // a provider is picked in its drop-down by the label shown
  const choose = (select, label) => { select.value = select.children.find((o) => text(o) === label).value; return select.listeners.change(); };
  const text = (e) => (typeof e === "string" ? e : (e.textContent || "") + e.children.map(text).join(""));
  const view = { critic: { provider: "openai", model: "a", url: "", reasoning: "", retries: 3, key_set: true, key_last4: "0000", source: "saved" },
    embedding: { provider: "voyageai", model: "voyage-context-4", url: "", key_source: "none", suggestions: { voyageai: ["voyage-context-4"], ollama: ["nomic-embed-text", "bge-m3"] } },
    embed_providers: [{ id: "openai", label: "OpenAI", needs_key: true, default_model: "text-embedding-3-small" }, { id: "voyageai", label: "VoyageAI", needs_key: true, default_model: "voyage-context-4" },
      { id: "ollama", label: "Ollama", default_model: "nomic-embed-text" }, { id: "neuralwatt", label: "Neuralwatt", needs_key: true }],
    providers: [{ id: "openai", label: "OpenAI", needs_key: true }, { id: "vertex", label: "Vertex", needs_key: true }, { id: "custom", label: "Custom", needs_key: true, needs_url: true }] };
  const posts = [];
  const code = SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // Status (9-3)"));
  const ctx = vm.createContext({ ...settingsGlobals(), document: { createElement: (t) => new E(t), body: new E("body") }, refreshChip() {},
    bridge: async (u, i) => { if (i.method === "POST") posts.push(JSON.parse(i.body)); return { ok: true, json: JSON.parse(JSON.stringify(u === "/v2/settings" ? settingsFixture({ models: view }) : u.startsWith("/v2/settings/capabilities?") ? capabilityFixture("", "", "", view.providers) : view)) }; } });
  vm.runInContext(SETTINGS_RUNTIME + code + "\nthis.run = modelsTab;", ctx);
  const save = async (typed, field, to, again) => {
    const body = new E("div");
    await ctx.run(body);
    const f = (id) => all(body).find((e) => e.id === id);
    f(field).value = typed;
    const pick = (label) => choose(f("ac2-cprov"), label);
    for (const p of to) await pick(p);
    if (again) f(field).value = again;
    await all(body).find((e) => e.tag === "button" && text(e) === "평론가/임베딩 저장").listeners.click();
    return posts[posts.length - 1].critic;
  };
  let c = await save("KEY-FOR-OPENAI", "ac2-ckey", ["Custom"]);
  assert.strictEqual(c.provider, "custom");
  assert.strictEqual(c.key, undefined, "the key typed for OpenAI went with Custom");
  // (the service account JSON field is sent only with Vertex)
  c = await save("KEY-FOR-OPENAI", "ac2-ckey", ["OpenAI"]);
  assert.strictEqual(c.key, "KEY-FOR-OPENAI", "a click on the same provider keeps the key");
  c = await save("", "ac2-ckey", ["Custom"], "KEY-FOR-CUSTOM");
  assert.strictEqual(c.key, "KEY-FOR-CUSTOM", "a key typed after the switch is sent");

  // the embedding section: its provider goes with the save, and its keys
  // follow the same rule
  const embedSave = async (typed, to, again) => {
    const body = new E("div");
    await ctx.run(body);
    const f = (id) => all(body).find((e) => e.id === id);
    f("ac2-ekey").value = typed;
    for (const label of to) await choose(f("ac2-eprov"), label);
    if (again) f("ac2-ekey").value = again;
    await all(body).find((e) => e.tag === "button" && text(e) === "평론가/임베딩 저장").listeners.click();
    return { emb: posts[posts.length - 1].embedding, model: f("ac2-emodel").value };
  };
  let e = await embedSave("PA-VOYAGE", ["OpenAI"]);
  assert.strictEqual(e.emb.provider, "openai");
  assert.strictEqual(e.emb.model, "text-embedding-3-small", "the provider's default model is suggested");
  assert.strictEqual(e.emb.key, undefined, "the Voyage key went with OpenAI");
  e = await embedSave("PA-VOYAGE", []);
  assert.deepStrictEqual([e.emb.provider, e.emb.key], ["voyageai", "PA-VOYAGE"]);
  e = await embedSave("", ["Ollama"], "OLLAMA-KEY");
  assert.deepStrictEqual([e.emb.provider, e.emb.key, e.emb.model], ["ollama", "OLLAMA-KEY", "nomic-embed-text"]);

  // the model is picked from the provider's list, or typed after "직접 입력";
  // a provider without a list takes a typed name
  const body = new E("div");
  await ctx.run(body);
  const f = (id) => all(body).find((x) => x.id === id);
  const saveNow = async () => { await all(body).find((x) => x.tag === "button" && text(x) === "평론가/임베딩 저장").listeners.click(); return posts[posts.length - 1].embedding; };
  await choose(f("ac2-eprov"), "Ollama");
  assert.ok(!f("ac2-emodelpick").hidden && f("ac2-emodel").hidden, "the list, not the text field");
  await choose(f("ac2-emodelpick"), "bge-m3");
  assert.strictEqual((await saveNow()).model, "bge-m3");
  // (a save draws the screen again from the backend's view)
  await choose(f("ac2-eprov"), "Ollama");
  await choose(f("ac2-emodelpick"), "직접 입력");
  assert.ok(!f("ac2-emodel").hidden, "직접 입력 opens the text field");
  f("ac2-emodel").value = "my-embed";
  assert.deepStrictEqual(Object.values(await saveNow()).slice(0, 2), ["ollama", "my-embed"]);
  await choose(f("ac2-eprov"), "Neuralwatt");
  assert.ok(f("ac2-emodelpick").hidden && !f("ac2-emodel").hidden, "no list: the text field");
  f("ac2-emodel").value = "nw-embed";
  assert.deepStrictEqual(Object.values(await saveNow()).slice(0, 2), ["neuralwatt", "nw-embed"]);
});

// The worldline screen with a stand-in document: the plugin's own map code,
// the backend answered here (04, 05).
test("the worldline map opens one fold at a time, keeps branch boxes apart and pages a turn's memories", async () => {
  class E {
    constructor(tag, attrs = {}, ...kids) {
      this.tag = tag; this.attrs = {}; this.kids = []; this.events = {}; this.dataset = {}; this.classList = { toggle: () => {} }; this.hidden = false;
      for (const [k, v] of Object.entries(attrs || {})) { if (k === "on") for (const [ev, fn] of Object.entries(v)) this.addEventListener(ev, fn); else this.setAttribute(k, v); }
      this.append(...kids);
    }
    setAttribute(k, v) { this.attrs[k] = String(v); if (k.startsWith("data-")) this.dataset[k.slice(5)] = String(v); }
    append(...kids) { for (const k of kids.filter((k) => k != null)) { if (k instanceof E) k.parent = this; this.kids.push(k); } }
    replaceChildren(...kids) { this.kids = []; this.append(...kids); }
    remove() { if (this.parent) this.parent.kids = this.parent.kids.filter((k) => k !== this); }
    addEventListener(ev, fn) { (this.events[ev] = this.events[ev] || []).push(fn); }
    async fire(ev, v = {}) { for (const fn of this.events[ev] || []) await fn({ preventDefault() {}, stopPropagation() {}, ...v }); }
    getBoundingClientRect() { return { width: 900, height: 500, left: 0, top: 0 }; }
    getBBox() { return { x: -300, y: -1000, width: 800, height: 1100 }; }
    setPointerCapture() {}
    querySelectorAll(sel) {
      const out = [];
      for (const k of this.kids) if (k instanceof E) { if ((k.attrs.class || "").split(" ").includes(sel.slice(1))) out.push(k); out.push(...k.querySelectorAll(sel)); }
      return out;
    }
  }
  const asks = [];
  let cards = 0;
  const memories = Array.from({ length: 65 }, (_, i) => ({ id: "M" + i }));
  const drawn = [];
  const map = { chat: "A", turns: 200, parent: null, start_branches: [], nodes: [
    { turn: 1, turn_id: 901, user: "q1", branches: [{ chat: "B", turns: 3 }, { chat: "C", turns: 3 }, { chat: "D", turns: 3 }] },
    { turn: 2, turn_id: 902, user: "q2", branches: [{ chat: "E", turns: 3 }] },
    { fold: [3, 150] }, { fold: [151, 180] }, { turn: 181, turn_id: 981, user: "q181" }] };
  // UI v3: the turn's memories are rows that open in place (memRowV3); the
  // row here is the test's, told of a deletion as the real one tells it (o.onGone)
  const code = SRC.slice(SRC.indexOf("  const WL_ROW ="), SRC.indexOf("  async function openSettings()")) + "\nmemRowV3 = __memRow; globalThis.worldlineTab = worldlineTab;";
  const ctx = vm.createContext({ document: { createElementNS: (ns, t) => new E(t) }, el: (...a) => new E(...a), msgBox: () => ({ node: new E("msg"), show() {}, clear() {} }),
    nodes: (...list) => list.filter((n) => n !== null && n !== undefined), tag: (text) => new E("span", { class: "ac2-tag" }, text), iconSvg: () => new E("svg"),
    setDirtyCheck() {}, recordPluginError: (e) => { throw e; },
    currentChatId: async () => "A", chatInView: async () => ({ id: "A", name: "", open: "A", isOpen: true }), encodeURIComponent, ERR_TEXT: {}, MEM_PAGE: 30,
    __memRow: (chat, memory, o) => { cards++; const card = new E("card", { class: "memory-card" }); card.memory = memory; card.onGone = o.onGone; drawn.push(card); return card; }, errText: () => "error", console,
    bridge: async (url) => {
      asks.push(url);
      if (url.startsWith("/v2/worldline?")) return { ok: true, json: map };
      if (url.startsWith("/v2/chats/attach?")) return { ok: true, json: { chats: [] } };
      if (url.startsWith("/v2/worldline/turn?")) {
        assert.ok([901, 902, 981].includes(Number(new URL("http://x" + url).searchParams.get("turn_id"))), url);
        return { ok: true, json: { user: "q", reply: "a", versions: [] } };
      }
      if (url.startsWith("/v2/memories?")) {
        const off = Number(new URL("http://x" + url).searchParams.get("offset"));
        return { ok: true, json: { total: memories.length, memories: memories.slice(off, off + 30) } };
      }
      throw new Error("unexpected " + url);
    } });
  vm.runInContext(code, ctx);
  const body = new E("body");
  await ctx.worldlineTab(body);

  // branch pills of neighbouring turns do not overlap (UI v3: the rail runs
  // left to right and a pill is 172 wide and 26 high, each on its own level)
  const pills = body.querySelectorAll(".lm-branch").map((g) => g.attrs.transform.match(/translate\(([^,]+),([^)]+)\)/).slice(1).map(Number));
  assert.strictEqual(pills.length, 4, "every branch has its pill");
  for (let i = 0; i < pills.length; i++) for (let j = 0; j < i; j++) {
    assert.ok(Math.abs(pills[i][0] - pills[j][0]) >= 172 || Math.abs(pills[i][1] - pills[j][1]) >= 26, "branch pills overlap: " + JSON.stringify(pills));
  }

  // opening a fold asks for that range only; opening another drops the first
  const folds = () => body.querySelectorAll(".lm-fold");
  await folds()[0].fire("click");
  await folds()[1].fire("click");
  const opens = asks.filter((u) => u.startsWith("/v2/worldline?")).map((u) => new URL("http://x" + u).searchParams.get("open"));
  assert.deepStrictEqual(opens, [null, "3-150", "151-180"]);

  // UI v3: the map scrolls sideways by itself (no drag handler of the
  // plugin's), so a pointer moved over it opens nothing; a key that is not
  // Enter opens nothing either; Enter opens the turn; more memories page in
  const m = body.querySelectorAll(".ac2-v3-lmap")[0];
  const node = body.querySelectorAll(".lm-node")[0];
  assert.ok(m && node);
  await m.fire("pointerdown", { pointerId: 1, clientX: 100, clientY: 100 });
  await m.fire("pointermove", { pointerId: 1, clientX: 125, clientY: 100 });
  await m.fire("pointerup", { pointerId: 1 });
  await node.fire("keydown", { key: "Tab" });
  await tick(0);
  assert.ok(!asks.some((u) => u.startsWith("/v2/worldline/turn?")), "a drag or another key opened the turn");
  await node.fire("keydown", { key: "Enter" });
  await tick(0);
  assert.strictEqual(asks.filter((u) => u.startsWith("/v2/worldline/turn?")).length, 1, "Enter opens the turn once");
  assert.strictEqual(cards, 30);
  const more = (function find(e) { if (e instanceof E) { if (e.tag === "button" && e.kids.includes("더 보기")) return e; for (const k of e.kids) { const f = find(k); if (f) return f; } } return null; })(body);
  assert.ok(more && !more.hidden, "no more button");
  // a memory deleted: its row says so in place (no longer a memory row) and tells the turn (o.onGone)
  const deleted = drawn[0];
  memories.shift();
  deleted.attrs.class = "memory-gone";
  await deleted.onGone(deleted.memory, []);
  // a second click while a page is on its way asks for no page twice
  await Promise.all([more.fire("click"), more.fire("click")]);
  assert.strictEqual(cards, 60, "a page was shown twice");
  await more.fire("click");
  assert.strictEqual(cards, 65, "the turn's other memories are not reachable");
  assert.ok(more.hidden, "more stays after the last page");
  assert.deepStrictEqual(asks.filter((u) => u.startsWith("/v2/memories?")).map((u) => new URL("http://x" + u).searchParams.get("offset")), ["0", "29", "59"]);
  assert.deepStrictEqual(body.querySelectorAll(".memory-card").map((c) => c.memory.id), memories.map((m) => m.id));
});

test("a reply sent while a status is on its way asks for the chip again after it", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), chip: "done" };
  const h = await loadPlugin(state);
  await tick(20);
  const last = () => state.buttons[state.buttons.length - 1];
  assert.ok(last().name.includes("기억 정리 완료"));
  // a request asks for the status; its answer (done) is held
  let open;
  state.statusGate = new Promise((r) => { open = r; });
  await h.beforeRequest[0]([{ role: "user", content: "x" }], "model");
  await tick(20);
  const asks = state.statusAsks.length;
  // meanwhile the reply is observed and the backend starts making memory
  state.chip = "generating";
  await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: chat([{ role: "user", chatId: "u1", data: "hi" }, { role: "char", chatId: "a1", data: "reply" }]) });
  await tick(30);
  assert.ok(sentEvents(state).some((e) => e.hook === "output"), "output not sent");
  state.statusGate = null;
  open();
  await tick(30);
  assert.strictEqual(state.statusAsks.length, asks + 1, "not asked again after the held answer");
  assert.ok(last().name.includes("기억 만드는 중"), last().name);
  await state.unload();
});

test("the connection tab connects by itself, on opening and after typing stops; a refused token is not kept", async () => {
  class E {
    constructor(tag) { this.tag = tag; this.children = []; this.listeners = {}; this._value = ""; this.textContent = ""; this.className = ""; }
    setAttribute(k, v) { if (k === "value") this.value = v; else this[k] = String(v); }
    addEventListener(k, v) { this.listeners[k] = v; }
    append(...v) { this.children.push(...v); }
    replaceChildren(...v) { this.children = v; }
    get value() { return this._value; }
    set value(v) { this._value = String(v); }
  }
  const all = (e) => [e, ...e.children.filter((c) => c instanceof E).flatMap(all)];
  const text = (e) => (typeof e === "string" ? e : (e.textContent || "") + e.children.map(text).join(""));
  const GOOD = "ac2-good";
  let checked = true;
  const asks = [];
  const saved = [];
  let stored = { url: "http://b", token: GOOD };
  const timers = [];
  const code = SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // Status (9-3)"));
  const ctx = vm.createContext({ URL, document: { createElement: (t) => new E(t), body: new E("body") },
    setTimeout: (fn, ms) => { const h = { fn, ms }; timers.push(h); return h; }, clearTimeout: (h) => { if (h) h.cleared = true; },
    conn: async () => ({ ...stored }), saveConn: async (n) => { saved.push(n); stored = { ...n }; return true; },
    bridge: async (u, i, c) => {
      const t = (c || stored).token;
      asks.push([u, t]);
      if (checked && t !== GOOD) return { ok: false, status: 401, code: t ? "token_invalid" : "token_required" };
      if (u === "/settings/token/check") { checked = JSON.parse(i.body).checked; return { ok: true, json: { status: "ok", checked, ...(checked ? { token: GOOD } : {}) } }; }
      return { ok: true, json: u === "/version" ? { version: "0.1.0" } : { last4: "good", created_at: "2026-10-28T00:00:00Z", checked } };
    } });
  vm.runInContext(code + "\nthis.run = connTab;", ctx);
  const body = new E("div");
  await ctx.run(body);
  await tick(10);
  const f = (id) => all(body).find((e) => e.id === id);
  const status = () => all(body).find((e) => e.role === "status");
  assert.deepStrictEqual(asks[0], ["/version", GOOD], "checked on opening");
  assert.ok(text(status()).includes("연결됨") && !status().hidden, text(status()));
  assert.strictEqual(saved.length, 0, "the same values are not written again");
  // a wrong token typed: checked after the pause, refused, not kept
  f("ac2-token").value = "ac2-wrong";
  f("ac2-token").listeners.input();
  const pause = timers.filter((h) => h.ms === 800 && !h.cleared);
  assert.strictEqual(pause.length, 1, "one check after typing stops");
  await pause[0].fn();
  assert.ok(status().className.includes("ac2-err"));
  assert.strictEqual(saved.length, 0, "a refused token is not kept");
  // typing on cancels the earlier pause; the right token connects and is kept
  f("ac2-token").value = "ac2-g";
  f("ac2-token").listeners.input();
  f("ac2-token").value = GOOD + "x";
  f("ac2-token").listeners.input();
  f("ac2-token").value = GOOD;
  stored = { url: "http://b", token: "old" };
  f("ac2-token").listeners.input();
  const live = timers.filter((h) => h.ms === 800 && !h.cleared);
  assert.strictEqual(live.length, 1, "only the last pause runs");
  await live[0].fn();
  assert.strictEqual(JSON.stringify(saved), JSON.stringify([{ url: "http://b", token: GOOD }]));
  assert.ok(text(status()).includes("연결됨"), text(status()));

  const check = all(body).find((e) => e.tag === "button" && text(e) === "연결 시험");
  const before = asks.length;
  f("ac2-url").value = "http://other";
  f("ac2-url").listeners.input();
  await timers.filter((h) => h.ms === 800 && !h.cleared).pop().fn();
  assert.strictEqual(asks.length, before, "typing a different origin sent the original token");
  await check.listeners.click();
  assert.deepStrictEqual(asks[before], ["/version", GOOD], "explicit test may use the entered token");
  f("ac2-url").value = stored.url = "http://b";

  // the token check (on by default) turned off: an empty token connects;
  // turned on again, this device keeps the token handed back
  await tick(10);
  const sw = f("ac2-tokcheck");
  assert.strictEqual(sw.checked, true, "on as the backend says");
  sw.checked = false;
  await sw.listeners.change();
  assert.strictEqual(checked, false);
  f("ac2-token").value = "";
  stored = { url: "http://b", token: "" };
  f("ac2-token").listeners.input();
  await timers.filter((h) => h.ms === 800 && !h.cleared).pop().fn();
  assert.ok(text(status()).includes("연결됨"), "no token, check off: " + text(status()));
  saved.length = 0;
  sw.checked = true;
  await sw.listeners.change();
  assert.strictEqual(checked, true);
  assert.strictEqual(JSON.stringify(saved), JSON.stringify([{ url: "http://b", token: GOOD }]), "the token handed back is kept");
  assert.strictEqual(f("ac2-token").value, GOOD);
});

// Run the real connection tab, bridge, conn and saveConn. Only DOM and
// RisuAI storage/nativeFetch are external boundaries here.
async function firstConnectionUI({ closed, checked = true, savedToken = "", shared = {}, local = {}, databaseMessage, connection, claimGate } = {}) {
  class E {
    constructor(tag) { this.tag = tag; this.children = []; this.listeners = {}; this._value = ""; this.textContent = ""; this.className = ""; }
    setAttribute(k, v) { if (k === "value") this.value = v; else this[k] = String(v); }
    addEventListener(k, v) { this.listeners[k] = v; }
    append(...v) { this.children.push(...v); }
    replaceChildren(...v) { this.children = v; }
    get value() { return this._value; }
    set value(v) { this._value = String(v); }
  }
  const all = (e) => [e, ...e.children.filter((c) => c instanceof E).flatMap(all)];
  const text = (e) => typeof e === "string" ? e : (e.textContent || "") + e.children.map(text).join("");
  const url = "http://fresh-backend";
  const value = "synthetic-" + Math.random().toString(36).slice(2);
  const asks = [], writes = [];
  const reply = (status, json) => ({ ok: status < 400, status, text: async () => JSON.stringify(json) });
  const api = {
    getArgument: async (k) => k === "ac2_url" ? url : savedToken,
    safeLocalStorage: {
      getItem: async (k) => local[k] || null,
      setItem: async (k, v) => { writes.push(["local", k]); local[k] = v; },
    },
    nativeFetch: async (u, init) => {
      const target = new URL(u);
      const path = target.pathname, sent = init.headers["X-AC2-Token"];
      if (target.origin === "http://second-backend") {
        return sent === "second-token" ? reply(200, { version: "second", status: "ready" }) : reply(401, { code: "token_required" });
      }
      asks.push({ path, token: sent });
      if (path === "/settings/token/claim") {
        assert.strictEqual(init.method, "POST");
        assert.strictEqual(sent, "", "assignment asks without a token");
        if (claimGate) await claimGate;
        return closed ? reply(409, { code: "token_claim_closed", closed: true, ...closed }) : reply(200, { token: value, checked: true });
      }
      assert.ok(["/version", "/ready", "/settings/token"].includes(path), "unexpected backend call " + path);
      if (checked && sent !== (savedToken || value)) return reply(401, { code: sent ? "token_invalid" : "token_required" });
      if (path === "/ready") return databaseMessage ? reply(503, { code: "database_not_ready", message: databaseMessage }) : reply(200, { status: "ready" });
      if (path === "/settings/token" && sent === value) {
        assert.strictEqual(shared.ac2_token_v1, value, "the shared token must be saved before the next request");
        assert.strictEqual(JSON.parse(local.ac2_conn_v1).token, value, "the device token must be saved before the next request");
      }
      return reply(200, path === "/version" ? { version: "test", connection } : { last4: "test", created_at: new Date().toISOString(), checked });
    },
  };
  const store = { getItem: async (k) => shared[k] ?? null, setItem: async (k, v) => { writes.push(["shared", k]); shared[k] = v; } };
  const code = SRC.slice(SRC.indexOf("  const CONN_KEY"), SRC.indexOf("  // Short content fingerprint"))
    + SRC.slice(SRC.indexOf("  async function bridge("), SRC.indexOf("  // Sending never blocks"))
    + SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // Status (9-3)"));
  const ctx = vm.createContext({ URL, api, store, arg: async (k, fallback) => (await api.getArgument(k)) || fallback,
    FETCH_TIMEOUT_MS: 8000, AbortController, setTimeout, clearTimeout, relay: { runningAware: false, conns: 0 },
    document: { createElement: (t) => new E(t), body: new E("body") } });
  vm.runInContext(code + "\nthis.run = connTab; this.readConn = conn; this.call = bridge;", ctx);
  const body = new E("div");
  await ctx.run(body);
  await tick(20);
  return { asks, writes, shared, local, value, ctx, body, elements: all(body), text: text(body) };
}

test("a delayed token claim cannot overwrite the explicitly connected backend", async () => {
  let finishClaim;
  const claimGate = new Promise((resolve) => { finishClaim = resolve; });
  const ui = await firstConnectionUI({ claimGate });
  assert.strictEqual(ui.asks.at(-1).path, "/settings/token/claim");
  const url = ui.elements.find((e) => e.id === "ac2-url");
  const token = ui.elements.find((e) => e.id === "ac2-token");
  url.value = "http://second-backend";
  token.value = "second-token";
  url.listeners.input();
  const check = ui.elements.find((e) => e.tag === "button" && e.children.includes("연결 시험"));
  await check.listeners.click();
  finishClaim();
  await tick(20);
  assert.strictEqual(ui.shared.ac2_token_v1, "second-token");
  assert.deepStrictEqual(JSON.parse(ui.local.ac2_conn_v1), { url: url.value, token: token.value });
  assert.strictEqual((await ui.ctx.readConn()).url, "http://second-backend");
});

test("a delayed token claim is saved after typing a different URL on the same origin", async () => {
  let finishClaim;
  const claimGate = new Promise((resolve) => { finishClaim = resolve; });
  const ui = await firstConnectionUI({ claimGate });
  assert.strictEqual(ui.asks.at(-1).path, "/settings/token/claim");
  const url = ui.elements.find((e) => e.id === "ac2-url");
  url.value = "http://FRESH-backend:80/";
  url.listeners.input();
  finishClaim();
  await tick(20);
  assert.strictEqual(ui.shared.ac2_token_v1, ui.value);
  assert.deepStrictEqual(JSON.parse(ui.local.ac2_conn_v1), { url: "http://fresh-backend", token: ui.value });
  assert.strictEqual((await ui.ctx.readConn()).token, ui.value);
  const check = ui.elements.find((e) => e.tag === "button" && e.children.includes("연결 시험"));
  await check.listeners.click();
  assert.strictEqual(ui.asks.filter((a) => a.path === "/settings/token/claim").length, 1);
});

test("first connection automatically claims and saves the token in both stores, then uses it on later requests", async () => {
  const ui = await firstConnectionUI();
  assert.deepStrictEqual(ui.asks.map((a) => a.path), ["/version", "/settings/token/claim", "/version", "/ready", "/settings/token"]);
  assert.strictEqual(ui.shared.ac2_token_v1, ui.value);
  assert.strictEqual(JSON.parse(ui.local.ac2_conn_v1).token, ui.value);
  assert.strictEqual(ui.elements.find((e) => e.id === "ac2-token").value, ui.value);
  assert.ok(ui.text.includes("연결됨"), ui.text);
  const claims = ui.asks.filter((a) => a.path.endsWith("/claim"));
  assert.strictEqual(claims.length, 1);
  assert.ok(ui.asks.slice(2).every((a) => a.token === ui.value));
  await ui.ctx.call("/version", { method: "GET" });
  assert.strictEqual(ui.asks.at(-1).token, ui.value);
  // A second device starts with the very same server-side plugin store.
  const state = { storeData: ui.shared, local: {}, calls: [], backendUp: true, rereadChat: chat([]) };
  await loadPlugin(state);
  assert.ok(state.calls.length > 0 && state.calls.every((c) => c.token === ui.value), "another device did not use the shared assignment");
  await state.unload();
});

test("closed first assignment shows its time, address and all recovery instructions without saving a token", async () => {
  const at = new Date().toISOString(), address = "synthetic-previous-device";
  const ui = await firstConnectionUI({ closed: { claimed_at: at, address } });
  assert.ok(ui.text.includes("첫 토큰이 이미 다른 연결에 할당됐어요."), ui.text);
  assert.ok(ui.text.includes(new Date(at).toLocaleString()) && ui.text.includes(address), ui.text);
  assert.ok(!ui.text.includes("토큰 보기"), "recovery instructions must not refer to a missing button");
  for (const phrase of ["백엔드 PC의 데이터 폴더 token.txt", "token.txt를 지우고 백엔드를 다시 켜면", "첫 할당이 다시 열려요"]) assert.ok(ui.text.includes(phrase), phrase);
  assert.strictEqual(ui.writes.length, 0, "closed assignment changed stored credentials");
  assert.strictEqual((await ui.ctx.readConn()).token, "");
  assert.ok(!ui.text.includes("연결됨"));
  assert.ok(ui.elements.some((e) => e.id === "ac2-token"), "manual paste field disappeared");
  const legacy = await firstConnectionUI({ closed: {} });
  assert.ok(legacy.text.includes("할당 시각: 기록 없음") && legacy.text.includes("요청 주소: 기록 없음"), legacy.text);
});

test("the connection tab never claims when token checking is off or an existing token connects", async () => {
  for (const args of [{ checked: false }, { savedToken: "synthetic-saved" }]) {
    const ui = await firstConnectionUI(args);
    assert.ok(ui.text.includes("연결됨"), ui.text);
    assert.ok(!ui.asks.some((a) => a.path.endsWith("/claim")), "unnecessary first-token request");
    assert.strictEqual(ui.writes.length, 0, "already working connection was rewritten");
  }
});

test("connection shows Go's database problem and remedy instead of a false connected status", async () => {
  const message = "백엔드가 데이터베이스에 연결되지 않았습니다. 패키지의 시작 파일로 다시 실행해 주세요.";
  const ui = await firstConnectionUI({ databaseMessage: message });
  assert.ok(ui.text.includes(message), ui.text);
  assert.ok(!ui.text.includes("연결됨"), ui.text);
  assert.strictEqual(ui.shared.ac2_token_v1, ui.value, "a first token must stay saved even when the DB is unavailable");
  assert.ok(ui.asks.some(a => a.path === "/ready"), "database readiness was not requested");
});

test("connection displays the backend's address hint verbatim after readiness", async () => {
  for (const remote_hint of ["다른 기기에서 쓸 주소: synthetic://interface-address (Tailscale)", "이 PC에서만 받도록 설정되어 있어요."]) {
    const connection = { remote_hint, remote_urls: ["unused://not-rendered-by-js"] };
    const ui = await firstConnectionUI({ checked: false, connection });
    assert.ok(ui.text.includes(remote_hint), ui.text);
    assert.ok(!ui.text.includes(connection.remote_urls[0]), "JS assembled its own address advice");
    const unavailable = await firstConnectionUI({ checked: false, connection, databaseMessage: "synthetic database unavailable" });
    assert.ok(!unavailable.text.includes(remote_hint), "address advice was presented as a connected backend before readiness");
  }
});

test("cold start runs for the open chat after naming it and the cost, shows the run's progress and cancels it", async () => {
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
  const text = (e) => (typeof e === "string" ? e : (e.textContent || "") + e.children.map(text).join(""));
  const posts = [];
  const gets = [];
  let reply = { turns: [3, 4] };
  let progress = { total: 0 };
  let chips = 0;
  const timers = [];
  const code = SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // The chat chip"));
  const ctx = vm.createContext({ ...obsGlobals(), document: { createElement: (t) => new E(t), body: new E("body") }, refreshChip() { chips++; },
    setTimeout: (fn, ms) => { const h = { fn, ms }; timers.push(h); return h; }, clearTimeout: (h) => { if (h) h.cleared = true; },
    bridge: async (u, i) => {
      if (i.method === "GET") { gets.push(u); return { ok: true, json: progress }; }
      posts.push([u, JSON.parse(i.body)]);
      return { ok: true, json: u.endsWith("/cancel") ? { cancelled: 1 } : reply };
    } });
  // the host snapshot is the test's: each call is recorded with whether
  // the texts were to go again
  const snaps = [];
  ctx.__snap = async (chat, again) => { snaps.push([chat, again]); return { contract: "observation.v1", events: [{ hook: "load", n: snaps.length }] }; };
  vm.runInContext(OBS_REGION + code + "\ncoldSnapshot = __snap; this.run = coldStart;", ctx);
  const box = ctx.run("chat-1", "수요일의 모험");
  await tick(5);
  assert.deepStrictEqual(gets.filter((u) => !u.startsWith("/v2/chats/backfill/preview")), ["/v2/chats/backfill?chat_id=chat-1"], "the run of this chat is asked for");
  assert.deepStrictEqual(gets.filter((u) => u.startsWith("/v2/chats/backfill/preview")), ["/v2/chats/backfill/preview?chat_id=chat-1&max_turns=0&order=oldest"], "what Start would ask is read before it (1.7 라)");
  const btn = (label) => all(box).find((e) => e.tag === "button" && text(e) === label);
  const msg = () => all(box).find((e) => e.role === "status");
  // the first press names the chat and the cost; cancel sends nothing
  btn("콜드 스타트 실행").listeners.click();
  assert.ok(text(box).includes("대상 채팅: 수요일의 모험") && text(box).includes("비용"), text(box));
  btn("취소").listeners.click();
  assert.strictEqual(posts.length, 0);
  // blank: every earlier turn, oldest first; then its progress
  progress = { total: 2, done: 1, failed: 0, waiting: 1, cancelled: 0, failures: [] };
  btn("콜드 스타트 실행").listeners.click();
  await btn("실행").listeners.click();
  // the chat's fresh snapshot goes along, read first by the backend
  assert.strictEqual(JSON.stringify(posts.pop()), JSON.stringify(["/v2/chats/backfill", { chat_id: "chat-1", max_turns: 0, order: "oldest", observation: { contract: "observation.v1", events: [{ hook: "load", n: 1 }] } }]));
  assert.deepStrictEqual(snaps, [["chat-1", false]]);
  assert.ok(chips === 1 && text(box).includes("1 / 2턴") && text(box).includes("진행 중"), text(box));
  const poll = timers.filter((h) => h.ms === 5000 && !h.cleared);
  assert.strictEqual(poll.length, 1, "asked again while turns are left");
  // cancel drops the rest
  progress = { total: 2, done: 1, failed: 0, waiting: 0, cancelled: 1, failures: [] };
  await btn("작업 취소").listeners.click();
  assert.strictEqual(JSON.stringify(posts.pop()), JSON.stringify(["/v2/chats/backfill/cancel", { chat_id: "chat-1" }]));
  assert.ok(text(box).includes("취소됨") && !btn("작업 취소"), text(box));
  assert.strictEqual(timers.filter((h) => h.ms === 5000 && !h.cleared).length, 0, "no asking once nothing is left");
  // failures are named with their turn
  progress = { total: 2, done: 1, failed: 1, waiting: 0, cancelled: 0, failures: [{ turn: 4, error: "model said no" }] };
  await btn("새로고침").listeners.click();
  assert.ok(text(box).includes("4턴 실패: model said no") && text(box).includes("오류를 포함해 끝남"), text(box));
  // waiting after a failed call (bug report 11-12): told apart from running, with the next call's time; still asked again
  progress = { total: 2, done: 0, failed: 0, waiting: 2, cancelled: 0, failures: [], running: false, retry_waiting: true, retry_at: "2026-11-12T10:00:00Z" };
  await btn("새로고침").listeners.click();
  assert.ok(text(box).includes("다시 시도 대기, 다음 시도 ") && !text(box).includes("진행 중") && btn("작업 취소"), text(box));
  assert.strictEqual(timers.filter((h) => h.ms === 5000 && !h.cleared).length, 1, "asked again while waiting");
  // a call under way again is running, even with a wait left from before
  progress = { ...progress, running: true };
  await btn("새로고침").listeners.click();
  assert.ok(text(box).includes("진행 중") && !text(box).includes("다시 시도 대기"), text(box));
  // a number: the most recent turns
  all(box).find((e) => e.id === "ac2-coldn").value = "5";
  // the backend lacked texts the snapshot sent as fingerprints: once more with them
  let first = true;
  reply = { get turns() { return []; }, get resend_text() { const r = first; first = false; return r; } };
  btn("콜드 스타트 실행").listeners.click();
  assert.ok(text(box).includes("최근 5턴"));
  await btn("실행").listeners.click();
  assert.deepStrictEqual(snaps.slice(1), [["chat-1", false], ["chat-1", true]], "texts sent again when asked");
  assert.strictEqual(JSON.stringify(posts.pop()), JSON.stringify(["/v2/chats/backfill", { chat_id: "chat-1", max_turns: 5, order: "recent", observation: { contract: "observation.v1", events: [{ hook: "load", n: 3 }] } }]));
  assert.ok(text(msg()).includes("만들 지난 턴이 없어요"), text(msg()));
  // Start reads the turn count as the preview does (coldMax): "2.5" is 2, "-1" is all
  for (const [value, max, how] of [["2.5", 2, "최근 2턴"], ["-1", 0, "지난 턴 전체"]]) {
    all(box).find((e) => e.id === "ac2-coldn").value = value;
    btn("콜드 스타트 실행").listeners.click();
    assert.ok(text(box).includes(how), value + ": " + text(box));
    await btn("실행").listeners.click();
    const sent = posts.pop();
    assert.strictEqual(sent[0], "/v2/chats/backfill");
    assert.strictEqual(sent[1].max_turns, max, value);
    assert.strictEqual(sent[1].order, max ? "recent" : "oldest", value);
  }
});

test("cold start preview (1.7 라): the range and estimated input the backend counts are shown before Start, follow the turn count, and never start a run", async () => {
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
  const text = (e) => (typeof e === "string" ? e : (e.textContent || "") + e.children.map(text).join(""));
  const posts = [];
  const previews = [];
  let plan = (max) => (max === 12
    ? { total_turns: 25, already_made: 5, in_progress: 0, total_eligible: 20, turns: [12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1], first_turn: 1, last_turn: 12, remaining_after: 8, inherited_past_turns: 0, estimated_input_tokens: 18400, estimate: true }
    : { total_turns: 25, already_made: 5, in_progress: 0, total_eligible: 20, turns: Array.from({ length: 20 }, (_, i) => i + 6), first_turn: 6, last_turn: 25, remaining_after: 0, inherited_past_turns: 0, estimated_input_tokens: 30650, estimate: true });
  // timers are the test's: the turn count's debounce fires when flushed
  const timers = [];
  const flush = () => { for (const h of timers.splice(0)) if (!h.cleared && h.ms === 300) h.fn(); };
  const ctx = vm.createContext({ ...obsGlobals(), document: { createElement: (t) => new E(t), body: new E("body") }, refreshChip() {},
    setTimeout: (fn, ms) => { const h = { fn, ms }; timers.push(h); return h; }, clearTimeout: (h) => { if (h) h.cleared = true; },
    bridge: async (u, i) => {
      if (i.method === "GET" && u.startsWith("/v2/chats/backfill/preview?")) {
        previews.push(u);
        const q = new URLSearchParams(u.slice(u.indexOf("?") + 1));
        return { ok: true, json: { chat: "chat:chat-1", preview: plan(Number(q.get("max_turns"))) } };
      }
      if (i.method === "GET") return { ok: true, json: { total: 0 } };
      posts.push([u, JSON.parse(i.body)]);
      return { ok: true, json: { turns: [] } };
    } });
  vm.runInContext(OBS_REGION + SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // The chat chip")) + "\nthis.run = coldStart; this.planText = coldPlanText;", ctx);
  const box = ctx.run("chat-1", "수요일의 모험");
  await tick(5);
  // shown on opening, for every earlier turn oldest first
  assert.deepStrictEqual(previews, ["/v2/chats/backfill/preview?chat_id=chat-1&max_turns=0&order=oldest"]);
  assert.ok(text(box).includes("대상 20턴 (T6~T25) / 전체 미처리 20턴") && text(box).includes("예상 입력 약 30,650 토큰 (참고치)"), text(box));
  assert.ok(text(box).includes("이 채팅 25턴 중 기억 있음 5턴") && !text(box).includes("남아요"), text(box));
  // a turn count reads the preview again for the most recent turns; partial: the turns left are told as left
  // fast typing ("1" then "12") sends one read, after the pause
  const input = all(box).find((e) => e.id === "ac2-coldn");
  input.value = "1";
  input.listeners.input();
  input.value = "12";
  input.listeners.input();
  await tick(5);
  assert.strictEqual(previews.length, 1, "no read before typing pauses: " + JSON.stringify(previews));
  flush();
  await tick(5);
  assert.strictEqual(previews.length, 2, "one read for the typing: " + JSON.stringify(previews));
  assert.strictEqual(previews.pop(), "/v2/chats/backfill/preview?chat_id=chat-1&max_turns=12&order=recent");
  assert.ok(text(box).includes("대상 12턴 (T1~T12) / 전체 미처리 20턴") && text(box).includes("이번에 하지 않는 8턴은 다음 실행 때 그대로 남아요") && text(box).includes("예상 입력 약 18,400 토큰 (참고치)"), text(box));
  assert.ok(!text(box).includes("T6~T25"), "the older preview is not kept: " + text(box));
  // the preview never starts a run
  assert.strictEqual(posts.length, 0, "nothing was asked: " + JSON.stringify(posts));
  // empty load, a chat never read, inherited past: nothing is told as "did not happen"
  const empty = ctx.planText({ total_turns: 4, already_made: 3, in_progress: 1, total_eligible: 0, turns: [], first_turn: 0, last_turn: 0, remaining_after: 0, inherited_past_turns: 0, estimated_input_tokens: 0 }).join("\n");
  assert.ok(empty.includes("처리 대상: 만들 턴 없음") && empty.includes("기억 있음 3턴") && empty.includes("만드는 중/다시 시도 대기 1턴") && !empty.includes("토큰"), empty);
  const unseen = ctx.planText({ total_turns: 0, already_made: 0, total_eligible: 0, turns: [], inherited_past_turns: 0 }).join("\n");
  assert.ok(unseen.includes("아직 읽지 않았어요") && !unseen.includes("만들 턴 없음"), unseen);
  const inherited = ctx.planText({ total_turns: 3, already_made: 0, total_eligible: 3, turns: [1, 2], first_turn: 1, last_turn: 2, remaining_after: 1, inherited_past_turns: 4, estimated_input_tokens: 1234 }).join("\n");
  assert.ok(inherited.includes("대상 2턴 (T1~T2) / 전체 미처리 3턴") && inherited.includes("이어받은 이전 기록 4턴은 원래 채팅의 기억을 읽어요") && inherited.includes("1턴은 다음 실행 때 그대로 남아요"), inherited);
  for (const t of [empty, unseen, inherited, text(box)]) assert.ok(!/없었|일어나지 않/.test(t), "a turn not made is told as not having happened: " + t);
  // a failed preview shows nothing, and Start still works as before
  plan = () => { throw new Error("backend down"); };
  all(box).find((e) => e.id === "ac2-coldn").listeners.input();
  flush();
  await tick(5);
  assert.ok(!text(box).includes("처리 대상"), text(box));
});

test("cold start: turns off in the host (disabled / OOC) are counted in the preview and in Start's answer, not told as a chat never read", async () => {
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
  const text = (e) => (typeof e === "string" ? e : (e.textContent || "") + e.children.map(text).join(""));
  let start = { turns: [], off_turns: 3 };
  const ctx = vm.createContext({ ...obsGlobals(), document: { createElement: (t) => new E(t), body: new E("body") }, refreshChip() {},
    setTimeout: (fn, ms) => ({ fn, ms }), clearTimeout: () => {},
    bridge: async (u, i) => {
      if (i.method === "GET" && u.startsWith("/v2/chats/backfill/preview?")) return { ok: true, json: { preview: { total_turns: 0, already_made: 0, total_eligible: 0, turns: [], inherited_past_turns: 0, off_turns: 3 } } };
      if (i.method === "GET") return { ok: true, json: { total: 0 } };
      return { ok: true, json: start };
    } });
  ctx.__snap = async () => ({ contract: "observation.v1", events: [{ hook: "load" }] });
  vm.runInContext(OBS_REGION + SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // The chat chip")) + "\ncoldSnapshot = __snap; this.run = coldStart; this.planText = coldPlanText;", ctx);
  // every turn off: not "never read", the count and a hint
  const allOff = ctx.planText({ total_turns: 0, already_made: 0, total_eligible: 0, turns: [], inherited_past_turns: 0, off_turns: 3 }).join("\n");
  assert.ok(!allOff.includes("아직 읽지 않았어요") && allOff.includes("처리 대상: 만들 턴 없음") && allOff.includes("사용 안 함(비활성화/OOC) 제외 3턴") && allOff.includes("자동 비활성화 플러그인을 확인해 주세요"), allOff);
  // some off: counted, no hint while turns are asked
  const someOff = ctx.planText({ total_turns: 2, already_made: 0, total_eligible: 2, turns: [1, 2], first_turn: 1, last_turn: 2, remaining_after: 0, inherited_past_turns: 0, off_turns: 1, estimated_input_tokens: 10 }).join("\n");
  assert.ok(someOff.includes("대상 2턴") && someOff.includes("사용 안 함(비활성화/OOC) 제외 1턴") && !someOff.includes("자동 비활성화 플러그인"), someOff);
  // none off: the text is as before
  const noneOff = ctx.planText({ total_turns: 0, already_made: 0, total_eligible: 0, turns: [], inherited_past_turns: 0, off_turns: 0 }).join("\n");
  assert.ok(noneOff.includes("아직 읽지 않았어요") && !noneOff.includes("사용 안 함"), noneOff);
  const box = ctx.run("chat-1", "수요일의 모험");
  await tick(5);
  assert.ok(text(box).includes("사용 안 함(비활성화/OOC) 제외 3턴") && !text(box).includes("아직 읽지 않았어요"), text(box));
  const btn = (label) => all(box).find((e) => e.tag === "button" && text(e) === label);
  const msg = () => all(box).find((e) => e.role === "status");
  btn("콜드 스타트 실행").listeners.click();
  await btn("실행").listeners.click();
  assert.ok(text(msg()).includes("사용 안 함(비활성화/OOC) 상태인 턴 3개가 제외되었어요") && text(msg()).includes("만들 지난 턴이 없어요"), text(msg()));
  // no turn off: the earlier message, unchanged
  start = { turns: [] };
  btn("콜드 스타트 실행").listeners.click();
  await btn("실행").listeners.click();
  assert.ok(text(msg()).includes("모든 턴의 기억이 이미 있거나") && !text(msg()).includes("사용 안 함"), text(msg()));
});

// U1: run the real chatsTab with only the host, transport and U2 boundaries replaced.
async function u5Screen(answers = {}) {
  const all = uiAll, text = uiText;
  // effective_concurrency: every 2.1 backend tells it, a 2.0 one never does
  const view = { critic: { provider: "openai", model: "test", retries: 3, effective_concurrency: 4 }, embedding: { provider: "voyageai", model: "fake", effective_concurrency: 4 },
    providers: ["openai", "claude", "gemini", "custom"].map((id) => ({ id, label: id })), embed_providers: [], service_tier_providers: ["openai", "custom"] };
  let prompt = "Default instructions including JSON shape", promptStored = false;
  let pubPrompt = "Default guide rules", pubStored = false;
  const budget = { memory_chars: 2000, secret_chars: 4000, placement: "auto", anchor: "", placements: ["auto", "before_latest_user", "after_anchor_marker", "after_last_cache_point", "after_first_system", "end"] };
  const providers = view.providers.map((p) => ({ ...p, reasoning: ["low", "high"], needs_key: true }));
  const prep = {
    "/v2/settings/preprocess": { mode: "", modes: [{ id: "ai_jev", label: "AI + 판정 모델" }, { id: "ai", label: "AI" }, { id: "jev", label: "판정 모델", recommended: true }, { id: "", label: "사용 안 함" }], ai_own: false, ai: { provider: "", key_set: false }, providers, service_tier_providers: ["openai", "custom"], deadline_s: 90 },
    "/v2/settings/decision": { provider: "", url: "", model: "", key_set: false, providers: [{ id: "ollama", label: "Ollama", default_url: "http://127.0.0.1:11434", default_model: "clef:cloud", key_optional: true }, { id: "typesafe", label: "TypeSafe Jev", default_url: "https://api.typesafe.ai", default_model: "jev-1.13.0" }] },
    "/v2/settings/narrative": { level: "", levels: [{ id: "", label: "끔" }, { id: "weak", label: "약하게" }, { id: "mid", label: "중간" }, { id: "strong", label: "강하게" }], chars: 3000, input: "", inputs: [{ id: "", label: "끔" }, { id: "clarify", label: "뜻만 분명하게" }, { id: "blend", label: "기억 녹이기" }], ai_own: true, ai: { provider: "openai", model: "pub", key_set: true, key_last4: "9z9z" }, providers, service_tier_providers: ["openai", "custom"], deadline_s: 95 },
  };
  const posts = []; let fail = "", failGet = "", failPost = "", holdUrl = "", gate = null, capGate = null;
  let activeProviders = view.providers;
  const policyOverrides = {};
  const calls = [];
  const ctx = vm.createContext({ ...settingsGlobals(), document: { createElement: (tag) => new UiEl(tag), createElementNS: (ns, tag) => Object.assign(new UiEl(tag), { namespaceURI: ns }) },
    currentChatId: async () => "", cacheGuardFor: () => null, refreshChip() {}, bridge: async (url, init) => {
    const b = init.body ? JSON.parse(init.body) : null;
    calls.push({ url, method: init.method, body: b });
    if (b) { posts.push({ url, body: b }); if (fail) return { ok: false, code: fail }; if (url === failPost) return { ok: false, code: "store_failed" }; }
    if (url === "/v2/settings") {
      if (answers[url]) return answers[url](b);
      if (failGet) return { ok: false, code: "store_failed" };
      if (holdUrl) { holdUrl = ""; await gate; }
      const parts = { models: view, presets: { presets: [], vault: [] }, memory: budget,
        critic_prompt: { content: prompt, custom: promptStored }, publisher_prompt: { content: pubPrompt, custom: pubStored },
        decision: prep["/v2/settings/decision"], preprocess: prep["/v2/settings/preprocess"], narrative: prep["/v2/settings/narrative"] };
      for (const [key, path] of Object.entries(SETTINGS_PARTS)) if (answers[path]) {
        const r = await answers[path](null);
        if (!r.ok) return r;
        parts[key] = r.json;
      }
      return OK(JSON.parse(JSON.stringify(settingsFixture(parts, policyOverrides))));
    }
    if (url.startsWith("/v2/settings/capabilities?")) {
      if (capGate) { const g = capGate; capGate = null; await g; } // the next capability read waits
      const q = new URL("http://x" + url).searchParams;
      return OK(capabilityFixture(q.get("provider"), q.get("model"), q.get("reasoning"), activeProviders));
    }
    if (answers[url]) return answers[url](b);
    if (url === "/v2/settings/prompt") { if (b) { prompt = b.reset ? "Default instructions including JSON shape" : b.content; promptStored = !b.reset; } return { ok: true, json: { content: prompt, custom: promptStored } }; }
    if (url === "/v2/settings/publisher-prompt") { if (b) { pubPrompt = b.reset ? "Default guide rules" : b.content; pubStored = !b.reset; } return { ok: true, json: { content: pubPrompt, custom: pubStored } }; }
    if (url === "/v2/settings/memory") { if (b) Object.assign(budget, b); return { ok: true, json: JSON.parse(JSON.stringify(budget)) }; }
    if (url === "/v2/settings/decision/test") return { ok: true, json: { ok: true, ms: 580 } };
    if (!b && url === failGet) return { ok: false, code: "store_failed" };
    if (!b && url === holdUrl) { holdUrl = ""; await gate; } // the first read of it waits
    if (prep[url]) { if (b) Object.assign(prep[url], b); return { ok: true, json: JSON.parse(JSON.stringify(prep[url])) }; }
    if (b) { Object.assign(view.critic, b.critic); if (b.request_concurrency) view.request_concurrency = b.request_concurrency; }
    return { ok: true, json: JSON.parse(JSON.stringify(view)) };
  } });
  vm.runInContext(SETTINGS_RUNTIME + CACHE_SUMMARY + SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // Status (9-3)")) +
    SRC.slice(SRC.indexOf("  function statusPath("), SRC.indexOf("  function line(label, value)")) +
    SRC.slice(SRC.indexOf("  function runtimeView("), SRC.indexOf("  // UI v2.2 dashboard. Each step's")) +
    SRC.slice(SRC.indexOf("  function svgEl("), SRC.indexOf("  function clip(")) +
    "\nthis.models = modelsTab; this.budget = budgetTab; this.prep = prepTab;", ctx);
  const body = Object.assign(new UiEl("body"), { root: true });
  return { body, posts, calls, view, all, text, policyOverrides, useProviders: (providers) => { activeProviders = providers; }, budgetView: budget, f: (id) => all(body).find((e) => e.id === id),
    click: (label) => all(body).find((e) => e.tag === "button" && text(e) === label).listeners.click(),
    models: () => ctx.models(body), budget: () => ctx.budget(body), prep: () => { activeProviders = prep["/v2/settings/preprocess"].providers; return ctx.prep(body); }, prepView: prep, failGet: (u) => { failGet = u; }, hold: (u) => { holdUrl = u; let rel; gate = new Promise((r) => { rel = r; }); return rel; }, failPost: (u) => { failPost = u; }, fail: (code) => { fail = code; },
    holdCapabilities: () => { let rel; capGate = new Promise((r) => { rel = r; }); return rel; } };
}

test("Gemma 4 reasoning uses a boolean dropdown in critic, publisher and preprocessing", async () => {
  for (const role of ["critic", "publisher", "preprocess"]) {
    const ui = await u5Screen();
    const critic = role === "critic";
    const prep = role === "preprocess";
    const ai = critic ? ui.view.critic : ui.prepView[prep ? "/v2/settings/preprocess" : "/v2/settings/narrative"].ai;
    const id = critic ? "ac2" : prep ? "ac2-prep-ai" : "ac2-pub-ai";
    Object.assign(ai, { provider: "openai", model: "google/GEMMA_4-31b-it", reasoning: "low" });
    ui.view.providers[0].reasoning = ["low", "medium", "high"];
    if (prep) await ui.prep(); else await ui.models();
    if (!critic && !prep) ui.useProviders(ui.prepView["/v2/settings/narrative"].providers);
    const model = ui.f(id + "-model"), reason = ui.f(id + "-reason");
    const choices = () => reason.children.map((o) => o.value);
    assert.deepStrictEqual(choices(), ["", "off", "on"]);
    assert.strictEqual(reason.value, "on", role + " migrates legacy low");
    assert.strictEqual(ui.text(reason.children[2]), "켬");
    reason.value = "off"; reason.listeners.change();
    model.value = "gemma4:31b-cloud"; await model.listeners.input();
    assert.strictEqual(reason.value, "off", "typing preserves the chosen switch");
    const prov = ui.f(critic ? "ac2-cprov" : id + "-prov");
    prov.value = "custom"; await prov.listeners.change();
    assert.deepStrictEqual(choices(), ["", "off", "on"], "provider changes keep boolean choices");
    model.value = "gemma-3-27b"; await model.listeners.input();
    assert.deepStrictEqual(choices(), critic ? [""] : ["", "low", "high"]);
    model.value = "gemma-4-26b-a4b"; await model.listeners.change();
    assert.deepStrictEqual(choices(), ["", "off", "on"]);
  }
});

test("settings screens warn when the backend says a saved choice lacks its connection (1.1)", async () => {
  const shown = (ui, part) => ui.all(ui.body).find((e) => ui.text(e).startsWith("지금 저장된 설정으로는 " + part) && !(e.children || []).some((c) => c && c.tag));
  const ui = await u5Screen();
  ui.prepView["/v2/settings/preprocess"].mode = "ai_jev";
  ui.prepView["/v2/settings/preprocess"].problem = "decision_off";
  ui.prepView["/v2/settings/preprocess"].problems = ["decision_off", "ai_off"];
  await ui.prep();
  const w = shown(ui, "전처리");
  // every part the backend names, told as the critic's problem is (an error, not the outgoing-text notice)
  assert.ok(w && ui.text(w) === "지금 저장된 설정으로는 전처리를 쓸 수 없어요: 판정 모델 없음, AI 연결 없음" && /ac2-err/.test(w.className || (w.attrs && w.attrs.class) || ""), w && ui.text(w));
  // another value on the screen than the saved one: the warning is not about it
  const mode = ui.f("ac2-prep-mode");
  mode.value = ""; mode.listeners.change();
  assert.ok(w.hidden, "hidden for an unsaved mode");
  mode.value = "ai_jev"; mode.listeners.change();
  assert.ok(!w.hidden, "shown again with the saved mode");
  const ok = await u5Screen(); await ok.prep();
  assert.ok(!shown(ok, "전처리"), "no warning without a problem");
  const pub = await u5Screen();
  pub.prepView["/v2/settings/narrative"].problem = "ai_off";
  await pub.models();
  const pw = shown(pub, "출판사");
  assert.ok(pw && pub.text(pw) === "지금 저장된 설정으로는 출판사를 쓸 수 없어요: AI 연결 없음", pw && pub.text(pw));
  const level = pub.f("ac2-guide-level");
  level.value = "mid"; level.listeners.change();
  assert.ok(pw.hidden, "hidden for an unsaved level");
  level.value = ""; level.listeners.change();
  assert.ok(!pw.hidden, "shown again with the saved level");
  // kept for an unsaved prompt edit while the critic is saved: its warning was the earlier critic's
  pub.f("ac2-pub-prompt").value = "edited, not saved";
  pub.click("평론가/임베딩 저장");
  await tick(20);
  const kept = shown(pub, "출판사");
  assert.ok(kept === pw && pw.hidden, "the kept box keeps no warning about the earlier critic");
  level.value = "mid"; level.listeners.change(); level.value = ""; level.listeners.change();
  assert.ok(pw.hidden, "back to the saved level, the earlier critic's warning stays gone");
});

test("preprocessing tab (step 5): the backend's choices are shown, JEV recommended; one save sends the decision model and the mode; keys only when typed; the publisher is on the models tab", async () => {
  const ui = await u5Screen(); await ui.prep();
  const opts = (id) => ui.f(id).children.map((o) => o.value + "=" + ui.text(o));
  assert.deepStrictEqual(opts("ac2-prep-mode"), ["ai_jev=AI + 판정 모델", "ai=AI 전처리", "jev=판정 모델(JEV) (권장)", "=사용 안 함"]);
  assert.ok(ui.text(ui.body).includes("후보 기억 원문과 최근 대화가 판정 모델과 AI로 나가요"), "the outgoing-text notice");
  assert.ok(!ui.f("ac2-guide-level") && ui.text(ui.body).includes("설정의 ‘답 도와주기’에 있어요"), "the publisher is not on this tab");
  // only the connections the chosen mode uses are shown
  const shown = () => [ui.f("ac2-prep-ai-box").hidden ? "" : "ai", ui.f("ac2-prep-jev-box").hidden ? "" : "jev"].filter(Boolean).join("+");
  const seen = {};
  for (const m of ["", "ai", "jev", "ai_jev"]) { ui.f("ac2-prep-mode").value = m; ui.f("ac2-prep-mode").listeners.change(); seen[m] = shown(); }
  assert.deepStrictEqual(seen, { "": "", ai: "ai", jev: "jev", ai_jev: "ai+jev" });
  ui.f("ac2-prep-mode").value = ""; ui.f("ac2-prep-mode").listeners.change();
  const inside = (e, x) => e === x || (e.children || []).some((c) => inside(c, x));
  const hiddenAt = (id) => ui.all(ui.body).some((e) => e.hidden && inside(e, ui.f(id)));
  ui.f("ac2-prep-mode").value = "ai_jev"; ui.f("ac2-prep-mode").listeners.change(); // both boxes shown
  assert.strictEqual(hiddenAt("ac2-dec-url"), true, "no decision fields while off");
  assert.strictEqual(hiddenAt("ac2-prep-ai-model"), true, "the critic's connection by default: own fields hidden");
  ui.f("ac2-dec-prov").value = "typesafe"; ui.f("ac2-dec-prov").listeners.change();
  assert.strictEqual(hiddenAt("ac2-dec-url"), false);
  assert.deepStrictEqual([ui.f("ac2-dec-url").value, ui.f("ac2-dec-model").value], ["https://api.typesafe.ai", "jev-1.13.0"], "the service's defaults");
  ui.f("ac2-prep-mode").value = "jev";
  await ui.click("저장");
  const sent = (u) => ui.posts.filter((p) => p.url === u).at(-1).body;
  assert.deepStrictEqual(ui.posts.map((p) => p.url), ["/v2/settings/decision", "/v2/settings/preprocess"]);
  assert.deepStrictEqual(sent("/v2/settings/decision"), { provider: "typesafe", url: "https://api.typesafe.ai", model: "jev-1.13.0" }, "no key typed, none sent");
  assert.strictEqual(sent("/v2/settings/preprocess").mode, "jev"); assert.strictEqual(sent("/v2/settings/preprocess").ai_own, false);
  assert.ok(ui.text(ui.body).includes("저장했어요"));
  ui.f("ac2-dec-key").value = "jev-key"; await ui.click("저장");
  assert.strictEqual(sent("/v2/settings/decision").key, "jev-key");
  // a failed save names its part
  ui.fail("unknown_choice"); await ui.click("저장");
  assert.ok(ui.text(ui.body).includes("판정 모델 설정을 저장하지 못했어요"), ui.text(ui.body));
});

test("preprocessing tab (review 20): a service chosen back brings its own address, a failed reload or partial save is told", async () => {
  const ui = await u5Screen();
  Object.assign(ui.prepView["/v2/settings/decision"], { provider: "typesafe", url: "https://jev.example", model: "jev-own", key_set: true, key_last4: "abcd" });
  await ui.prep();
  ui.f("ac2-dec-prov").value = "ollama"; ui.f("ac2-dec-prov").listeners.change();
  ui.f("ac2-dec-prov").value = "typesafe"; ui.f("ac2-dec-prov").listeners.change();
  assert.deepStrictEqual([ui.f("ac2-dec-url").value, ui.f("ac2-dec-model").value], ["https://jev.example", "jev-own"], "the saved service's own address and model");
  await ui.click("저장");
  const d = ui.posts.filter((p) => p.url === "/v2/settings/decision").at(-1).body;
  assert.deepStrictEqual([d.url, d.model, "key" in d], ["https://jev.example", "jev-own", false]);
  // the saved settings cannot be read again: the error stays, no success over it
  ui.failGet("/v2/settings/preprocess");
  await ui.click("저장");
  assert.ok(!ui.text(ui.body).includes("저장했어요") && ui.text(ui.body).length > 0, ui.text(ui.body));
  ui.failGet("");
  // a later part fails: the part already saved is named
  ui.body.replaceChildren(); await ui.prep();
  ui.failPost("/v2/settings/preprocess");
  await ui.click("저장");
  assert.ok(ui.text(ui.body).includes("판정 모델 설정은 저장했고, 기억 고르기 설정을 저장하지 못했어요"), ui.text(ui.body));
  ui.failPost("");
});

// 2.1: the connection tests of the critic, the embedding, the preprocessing AI
// and the publisher
const MODEL_TEST = "/v2/settings/models/test";
const MODEL_TEST_UNSAVED = "바꾼 값이 아직 저장되지 않았어요. 먼저 저장한 뒤 연결 시험을 눌러 주세요.";
async function modelTestScreen(answer, more = {}) {
  const ui = await u5Screen({ [MODEL_TEST]: answer, ...more });
  const within = (root) => ui.all(root).filter((e) => e.tag === "button" && ui.text(e) === "연결 시험 (저장된 설정으로 1회 호출)");
  const part = (b) => ({ b, press: () => b.click(), said: () => { const n = b.parent.parent.children[1]; return n.hidden ? "" : ui.text(n); }, good: () => / ac2-ok$/.test(b.parent.parent.children[1].className) });
  return { ui, sent: () => ui.posts.filter((p) => p.url === MODEL_TEST).map((p) => p.body),
    models: async () => { ui.body.replaceChildren(); await ui.models(); const all = within(ui.body); assert.strictEqual(all.length, 3); return { critic: part(all[0]), embedding: part(all[1]), narrative: part(all[2]) }; },
    prep: async () => { ui.body.replaceChildren(); await ui.prep(); const all = within(ui.f("ac2-prep-ai-box")); assert.strictEqual(all.length, 1); return part(all[0]); } };
}

test("connection tests (2.1): each of the four boxes asks for its own model and tells the answer, the vector size or the failure", async () => {
  let reply = (b) => OK(b.target === "embedding" ? { ok: true, target: b.target, ms: 41, dims: 1024, model: "voyage-context-3" } : { ok: true, target: b.target, ms: 580, model: "m", borrowed_critic: b.target === "preprocess" });
  const s = await modelTestScreen((b) => reply(b));
  const m = await s.models();
  // each button sits in its own model's box
  const boxOf = (e) => { while (e && !["ac2-box", "ac2-v3-sb1"].includes(e.className)) e = e.parent; return s.ui.text(e); };
  assert.ok(boxOf(m.critic.b).startsWith("기억을 만드는 모델: 평론가") && boxOf(m.embedding.b).startsWith("임베딩 모델") && boxOf(m.narrative.b).startsWith("출판사 AI"));
  for (const p of Object.values(m)) { assert.strictEqual(p.said(), ""); await p.press(); }
  assert.deepStrictEqual(s.sent(), [{ target: "critic" }, { target: "embedding" }, { target: "narrative" }]);
  assert.deepStrictEqual([m.critic.said(), m.embedding.said(), m.narrative.said()], ["답을 받았어요, 580ms", "답을 받았어요, 41ms (1024차원, voyage-context-3)", "답을 받았어요, 580ms"]);
  assert.ok(m.critic.good() && m.embedding.good() && m.narrative.good());
  const p = await s.prep();
  await p.press();
  assert.deepStrictEqual(s.sent().at(-1), { target: "preprocess" });
  assert.strictEqual(p.said(), "답을 받았어요, 580ms (평론가 설정 사용)");

  reply = () => OK({ ok: false, ms: 3, error: "no_answer" });
  await p.press();
  assert.strictEqual(p.said(), "답을 받지 못했어요, no_answer"); assert.ok(!p.good());
  reply = () => OK({ ok: false, ms: 3, error: "host_relay_offline" });
  await p.press();
  assert.ok(p.said().startsWith("답을 받지 못했어요, RisuAI 모델 릴레이가 연결되어 있지 않아요."), p.said());
  for (const [code, told] of [["ai_off", "연결할 AI 모델이 설정되어 있지 않아요."], ["critic_off", "평론가 모델이 설정되어 있지 않아요."], ["embed_off", "임베딩 모델이 설정되어 있지 않아요."], ["bad_target", "시험할 모델 대상을 알 수 없어요."]]) {
    reply = () => ({ ok: false, status: 400, code, json: { status: "error", code, detail: code } });
    await p.press();
    assert.strictEqual(p.said(), told); assert.ok(!p.good() && !p.b.disabled);
  }
});

test("connection tests (2.1): a 2.0.x backend without the route is said to need an update", async () => {
  const s = await modelTestScreen(() => ({ ok: false, status: 404, code: "not_found", json: { status: "error", code: "not_found", detail: "unknown ViewModel" } }));
  const check = async (p) => {
    await p.press();
    assert.strictEqual(p.said(), "지금 백엔드에서는 연결 시험을 지원하지 않아요. 설정 → 관리에서 백엔드를 " + SRC.match(/const PLUGIN_VERSION = "([^"]+)"/)[1] + " 이상으로 업데이트해 주세요.");
    assert.ok(!p.good() && !p.b.disabled);
  };
  for (const p of Object.values(await s.models())) await check(p);
  await check(await s.prep());
});

test("connection tests (2.1): only a 404 of a missing route asks for an update, another code is told as itself", async () => {
  let reply;
  const s = await modelTestScreen(() => reply);
  const { critic } = await s.models();
  for (const [answer, update] of [[{ ok: false, status: 404 }, true], [{ ok: false, status: 404, json: { code: "not_found" } }, true],
    [{ ok: false, status: 404, code: "preset_gone", json: { code: "preset_gone" } }, false], [{ ok: false, status: 404, json: { code: "preset_gone" } }, false]]) {
    reply = answer;
    await critic.press();
    assert.strictEqual(critic.said().includes("연결 시험을 지원하지 않아요"), update, critic.said());
    assert.strictEqual(critic.said().includes("preset_gone"), !update, critic.said());
  }
});

test("connection tests (2.1): values not saved yet in the same box stop the test, another box's do not", async () => {
  const s = await modelTestScreen((b) => OK({ ok: true, target: b.target, ms: 5, dims: 4 }));
  const targets = () => s.sent().map((b) => b.target);
  let m = await s.models();
  s.ui.f("ac2-model").value = "typed";
  for (const p of Object.values(m)) await p.press();
  assert.strictEqual(m.critic.said(), MODEL_TEST_UNSAVED);
  assert.deepStrictEqual(targets(), ["embedding", "narrative"]);
  s.ui.f("ac2-model").value = "test"; // the saved one again
  s.ui.f("ac2-emodel").value = "typed";
  for (const p of Object.values(m)) await p.press();
  assert.strictEqual(m.embedding.said(), MODEL_TEST_UNSAVED);
  assert.deepStrictEqual(targets().slice(2), ["critic", "narrative"]);
  s.ui.f("ac2-emodel").value = "fake";
  s.ui.f("ac2-pub-ai-model").value = "typed";
  s.ui.f("ac2-guide-chars").value = "1500";
  for (const p of Object.values(m)) await p.press();
  assert.strictEqual(m.narrative.said(), MODEL_TEST_UNSAVED);
  assert.deepStrictEqual(targets().slice(4), ["critic", "embedding"]);
  // the publisher's level and budget are no part of its connection
  s.ui.f("ac2-pub-ai-model").value = "pub";
  await m.narrative.press();
  assert.strictEqual(targets().at(-1), "narrative");

  const p = await s.prep();
  const before = targets().length;
  s.ui.f("ac2-prep-ai-own").checked = true; await s.ui.f("ac2-prep-ai-own").listeners.change();
  await p.press();
  assert.strictEqual(p.said(), MODEL_TEST_UNSAVED);
  assert.strictEqual(targets().length, before);
  s.ui.f("ac2-prep-ai-own").checked = false; await s.ui.f("ac2-prep-ai-own").listeners.change();
  s.ui.f("ac2-prep-mode").value = "ai_jev"; s.ui.f("ac2-prep-mode").listeners.change(); // the mode is no part of it either
  s.ui.f("ac2-dec-model").value = "typed";
  await p.press();
  assert.deepStrictEqual(targets().slice(before), ["preprocess"]);
});

test("connection tests (2.1): the button is off until the answer, and what was saved while more was typed is what counts as saved", async () => {
  let release;
  const s = await modelTestScreen(async (b) => { await new Promise((r) => { release = r; }); return OK({ ok: true, target: b.target, ms: 5, dims: 4 }); });
  const once = async (p) => {
    const before = s.sent().length;
    const first = p.press(); await tick(1);
    assert.ok(p.b.disabled); assert.strictEqual(p.said(), "연결 시험 중...");
    p.press(); await p.b.listeners.click(); // a second click, also one that reaches the handler
    assert.strictEqual(s.sent().length, before + 1);
    release(); await first;
    assert.ok(!p.b.disabled && p.said().startsWith("답을 받았어요"));
  };
  await once(await s.prep());
  const m = await s.models();
  for (const p of Object.values(m)) await once(p);
  // an answer that comes after the screen was drawn again tells nothing
  const left = m.critic.press(); await tick(1);
  const next = await s.models();
  release(); await left;
  assert.strictEqual(m.critic.said(), "연결 시험 중...");
  assert.ok(next.critic.said() === "" && !next.critic.b.disabled);

  // typed while the publisher's save is on its way: the connection sent is the saved one
  let saved;
  const late = await modelTestScreen((b) => OK({ ok: true, target: b.target, ms: 5 }), {
    "/v2/settings/narrative": async (b) => { if (b) await new Promise((r) => { saved = r; }); return OK(JSON.parse(JSON.stringify(late.ui.prepView["/v2/settings/narrative"]))); } });
  const n = (await late.models()).narrative;
  late.ui.f("ac2-pub-ai-model").value = "second";
  const saving = late.ui.click("출판사 설정 저장"); await tick(1);
  await n.press();
  assert.strictEqual(n.said(), "다른 작업을 처리하는 중이에요. 끝난 뒤 다시 눌러 주세요.");
  late.ui.f("ac2-guide-chars").value = "1500";
  saved(); await saving;
  await n.press();
  assert.deepStrictEqual(late.sent(), [{ target: "narrative" }]);
  late.ui.f("ac2-pub-ai-model").value = "third";
  await n.press();
  assert.strictEqual(n.said(), MODEL_TEST_UNSAVED);
  assert.strictEqual(late.sent().length, 1);
});

test("connection tests (2.1): an answer to an earlier connection is dropped, and an edit takes the last answer away", async () => {
  let release;
  const s = await modelTestScreen(async (b) => { await new Promise((r) => { release = r; }); return OK({ ok: true, target: b.target, ms: 5, dims: 4 }); });
  // as the DOM: the event goes up from the field to every box around it
  const fire = async (e, ev) => { for (let n = e; n; n = n.parent) if (n.listeners[ev]) n.listeners[ev]({ type: ev, target: e }); await tick(5); };
  const type = async (id, value) => { const e = s.ui.f(id); e.value = value; await fire(e, "input"); };
  const own = async (on) => { const e = s.ui.f("ac2-prep-ai-own"); e.checked = on; await fire(e, "change"); };
  const round = async (p, change, back) => {
    const before = s.sent().length;
    const stale = p.press(); await tick(1);
    assert.strictEqual(p.said(), "연결 시험 중...");
    await change();
    assert.strictEqual(p.said(), "", "the edit takes the running note away");
    release(); await stale;
    assert.strictEqual(p.said(), "", "the earlier connection's answer is not told beside the new values");
    assert.ok(!p.b.disabled);
    await back();
    const good = p.press(); await tick(1); release(); await good;
    assert.ok(p.said().startsWith("답을 받았어요"), p.said());
    await back(); // an event that changes nothing
    assert.ok(p.said().startsWith("답을 받았어요"), "the same values keep their answer");
    await change();
    assert.strictEqual(p.said(), "", "an edit takes the answer away");
    await back();
    assert.strictEqual(s.sent().length, before + 2);
  };
  const m = await s.models();
  for (const [p, id, saved] of [[m.critic, "ac2-model", "test"], [m.embedding, "ac2-emodel", "fake"], [m.narrative, "ac2-pub-ai-model", "pub"]]) {
    await round(p, () => type(id, "typed"), () => type(id, saved));
  }
  await round(await s.prep(), () => own(true), () => own(false));
});

test("connection tests (2.1): after a preset is applied under an edit, the values from before it no longer count as saved", async () => {
  const s = await typedPresetScreen([
    { id: "a", kind: "chat", name: "Day", provider: "openai", model: "preset-model", url: "", origin: "", has_key: true, supported_targets: TYPED_TARGETS.chat },
    { id: "e", kind: "embedding", name: "Vec", provider: "voyageai", model: "preset-embed", url: "", origin: "", has_key: true, supported_targets: TYPED_TARGETS.embedding }]);
  s.view.embed_providers = [{ id: "voyageai", label: "Voyage" }];
  await s.models();
  for (const [at, preset, role, id, saved] of [[0, "a", "평론가", "ac2-model", "test"], [1, "e", "임베딩", "ac2-emodel", "fake"], [2, "a", "출판사", "ac2-pub-ai-model", "pub"]]) {
    await s.choose("ac2-pre-select", preset);
    s.duringApply = () => { s.f(id).value = "typed"; };
    await s.click(role);
    await s.click("적용");
    assert.strictEqual(s.posts.at(-1).url, "/v2/models/presets/apply", role);
    assert.strictEqual(s.f(id).value, "typed", role + ": the edit stays");
    s.f(id).value = saved; // the value from before the preset
    const button = s.all(s.body).filter((e) => e.tag === "button" && s.text(e) === "연결 시험 (저장된 설정으로 1회 호출)")[at];
    await button.click();
    assert.strictEqual(s.text(button.parent.parent.children[1]), MODEL_TEST_UNSAVED, role);
  }
  assert.ok(!s.posts.some((p) => p.url === MODEL_TEST), "no paid call");
});

test("connection tests (2.1): a critic preset applied under an edit takes away the answer of a publisher that borrows the critic, not of one with its own", async () => {
  for (const own of [false, true]) {
    const s = await typedPresetScreen([{ id: "a", kind: "chat", name: "Day", provider: "openai", model: "preset-model", url: "", origin: "", has_key: true, supported_targets: TYPED_TARGETS.chat }]);
    s.prepView["/v2/settings/narrative"].ai_own = own;
    s.testAnswer = { ok: true, target: "narrative", ms: 5, borrowed_critic: !own };
    await s.models();
    const button = s.all(s.body).filter((e) => e.tag === "button" && s.text(e) === "연결 시험 (저장된 설정으로 1회 호출)")[2];
    const note = button.parent.parent.children[1], said = () => (note.hidden ? "" : s.text(note));
    await button.click();
    const told = "답을 받았어요, 5ms" + (own ? "" : " (평론가 설정 사용)");
    assert.strictEqual(said(), told);
    await s.choose("ac2-pre-select", "a");
    s.duringApply = () => { s.f("ac2-model").value = "typed"; };
    await s.click("평론가");
    await s.click("적용");
    assert.strictEqual(s.f("ac2-model").value, "typed");
    assert.match(s.text(s.body), /새로 바꾼 값은 아직 저장하지 않았어요/);
    assert.strictEqual(said(), own ? told : "");
  }
});

test("connection tests (2.1): a critic saved while more is typed takes away the answer of a publisher that borrows the critic, not of one with its own", async () => {
  for (const own of [false, true]) {
    let saved;
    const s = await modelTestScreen((b) => OK({ ok: true, target: b.target, ms: 5, borrowed_critic: !own }), {
      "/v2/settings/models": async (b) => { if (b) await new Promise((r) => { saved = r; }); return OK(JSON.parse(JSON.stringify(s.ui.view))); } });
    s.ui.prepView["/v2/settings/narrative"].ai_own = own;
    const n = (await s.models()).narrative;
    await n.press();
    const told = "답을 받았어요, 5ms" + (own ? "" : " (평론가 설정 사용)");
    assert.strictEqual(n.said(), told);
    s.ui.f("ac2-model").value = "second";
    const saving = s.ui.click("평론가/임베딩 저장"); await tick(1);
    s.ui.f("ac2-model").value = "third";
    saved(); await saving;
    assert.strictEqual(s.ui.posts.filter((p) => p.url === "/v2/settings/models").at(-1).body.critic.model, "second");
    assert.strictEqual(s.ui.f("ac2-model").value, "third", "the edit stays");
    assert.match(s.ui.text(s.ui.body), /새로 바꾼 값은 아직 저장하지 않았어요/);
    assert.strictEqual(n.said(), own ? told : "");
  }
});

test("connection tests (2.1): a refusal (HTTP 400) names the borrowed critic too", async () => {
  let borrowed = true;
  const s = await modelTestScreen(() => ({ ok: false, status: 400, code: "ai_off", json: { status: "error", code: "ai_off", detail: "ai_off", ...(borrowed ? { borrowed_critic: true } : {}) } }));
  const p = await s.prep();
  await p.press();
  assert.strictEqual(p.said(), "연결할 AI 모델이 설정되어 있지 않아요. (평론가 설정 사용)"); assert.ok(!p.good());
  borrowed = false;
  await p.press();
  assert.strictEqual(p.said(), "연결할 AI 모델이 설정되어 있지 않아요.");
});

test("connection tests (2.1): a failure names the borrowed critic too, and a form drawn again sends no second call while one is under way", async () => {
  const failed = await modelTestScreen((b) => OK({ ok: false, target: b.target, ms: 3, error: "no_answer", borrowed_critic: true }));
  const p = await failed.prep();
  await p.press();
  assert.strictEqual(p.said(), "답을 받지 못했어요, no_answer (평론가 설정 사용)"); assert.ok(!p.good());

  let release;
  const s = await modelTestScreen(async (b) => { await new Promise((r) => { release = r; }); return OK({ ok: true, target: b.target, ms: 5, dims: 4 }); });
  for (const role of ["critic", "embedding", "narrative"]) {
    const before = s.sent().length;
    const first = (await s.models())[role].press(); await tick(1);
    const next = (await s.models())[role];
    await next.press();
    assert.strictEqual(next.said(), "이미 연결 시험이 진행 중이에요.");
    assert.strictEqual(s.sent().length, before + 1, role);
    release(); await first;
    const again = next.press(); await tick(1); release(); await again; // the first one ended: free again
    assert.ok(next.said().startsWith("답을 받았어요"), next.said());
    assert.strictEqual(s.sent().length, before + 2, role);
  }
});

test("models tab: the publisher box (AC1's publisher and input improvement) shows the backend's levels and inputs, keeps options it does not show and the reasoning chosen, saves on its own and tells a failed reload", async () => {
  const ui = await u5Screen();
  Object.assign(ui.prepView["/v2/settings/narrative"].ai, { timeout_ms: 12345, temperature: 0, max_tokens: 4567, extra_headers_json: '{"X":"1"}', extra_body_json: '{"top_p":1}', service_tier: "flex", claude_prompt_cache: "ephemeral_5m", reasoning: "low" });
  await ui.models();
  const opts = (id) => ui.f(id).children.map((o) => o.value);
  assert.deepStrictEqual(opts("ac2-guide-level"), ["", "weak", "mid", "strong"]);
  assert.deepStrictEqual(opts("ac2-input-mode"), ["", "clarify", "blend"]);
  assert.ok(ui.text(ui.body).includes("비밀 기억 줄은 출판사 AI에 보내지 않아요") && ui.text(ui.body).includes("최근 대화는 그대로 보내므로"));
  assert.ok(ui.text(ui.body).includes("저장된 키 끝 4자리 9z9z"));
  const inside = (e, x) => e === x || (e.children || []).some((c) => inside(c, x));
  const hiddenAt = (id) => ui.all(ui.body).some((e) => e.hidden && inside(e, ui.f(id)));
  assert.strictEqual(hiddenAt("ac2-pub-ai-model"), false, "a saved own publisher connection shows its fields");
  ui.f("ac2-pub-ai-reason").value = "high"; ui.f("ac2-pub-ai-reason").listeners.change();
  ui.f("ac2-pub-ai-own").checked = false; await ui.f("ac2-pub-ai-own").listeners.change();
  ui.f("ac2-pub-ai-own").checked = true; await ui.f("ac2-pub-ai-own").listeners.change();
  assert.strictEqual(ui.f("ac2-pub-ai-reason").value, "high");
  ui.f("ac2-guide-level").value = "strong"; ui.f("ac2-input-mode").value = "clarify"; ui.f("ac2-guide-chars").value = "1500";
  await ui.click("출판사 설정 저장");
  assert.deepStrictEqual(ui.posts.map((p) => p.url), ["/v2/settings/narrative"], "the publisher saves on its own");
  const n = ui.posts.at(-1).body;
  assert.deepStrictEqual([n.level, n.chars, n.input, n.ai_own, n.ai.provider, n.ai.model, "key" in n.ai], ["strong", 1500, "clarify", true, "openai", "pub", false]);
  assert.deepStrictEqual([n.ai.timeout_ms, n.ai.temperature, n.ai.max_tokens, n.ai.extra_headers_json, n.ai.extra_body_json, n.ai.service_tier, n.ai.claude_prompt_cache, n.ai.reasoning], [12345, 0, 4567, '{"X":"1"}', '{"top_p":1}', "flex", "ephemeral_5m", "high"]);
  assert.ok(ui.text(ui.body).includes("출판사 설정을 저장했어요"));
  ui.f("ac2-pub-ai-key").value = "sk-new"; await ui.click("출판사 설정 저장");
  assert.strictEqual(ui.posts.at(-1).body.ai.key, "sk-new");
  const before = ui.posts.length;
  ui.f("ac2-guide-chars").value = "-3"; await ui.click("출판사 설정 저장");
  assert.strictEqual(ui.posts.length, before); assert.ok(ui.text(ui.body).includes("0 이상의 정수"));
  ui.f("ac2-guide-chars").value = "3000";
  ui.failGet("/v2/settings/narrative");
  await ui.click("출판사 설정 저장");
  assert.ok(!ui.text(ui.body).includes("출판사 설정을 저장했어요"), ui.text(ui.body));
  ui.failGet("");
});

test("models tab: saving the critic/embedding keeps what was typed (not saved) in the publisher box", async () => {
  const ui = await u5Screen();
  await ui.models();
  ui.f("ac2-guide-chars").value = "1500"; ui.f("ac2-input-mode").value = "blend";
  await ui.click("평론가/임베딩 저장");
  assert.ok(ui.text(ui.body).includes("저장했어요. 다음 기억 생성"), "the critic save is told");
  assert.deepStrictEqual(ui.posts.map((p) => p.url), ["/v2/settings/models"], "the publisher was not saved");
  assert.deepStrictEqual([ui.f("ac2-guide-chars").value, ui.f("ac2-input-mode").value], ["1500", "blend"], "the publisher box was redrawn from the server");
  await ui.click("출판사 설정 저장"); // the kept box still saves
  assert.strictEqual(ui.posts.at(-1).body.chars, 1500);
});

test("models tab: a publisher box that was not edited is read again after a critic save (failed first read; value changed elsewhere)", async () => {
  const ui = await u5Screen();
  ui.failGet("/v2/settings");
  await ui.models();
  assert.ok(!ui.f("ac2-guide-chars"), "the failed consolidated read left an error box");
  ui.failGet("");
  ui.body.replaceChildren();
  await ui.models();
  await ui.click("평론가/임베딩 저장");
  assert.ok(ui.f("ac2-guide-chars"), "the box stayed an error box after the save");
  // untouched box, the server value changed elsewhere
  ui.prepView["/v2/settings/narrative"].chars = 4500;
  await ui.click("평론가/임베딩 저장");
  assert.strictEqual(ui.f("ac2-guide-chars").value, "4500");
  await ui.click("출판사 설정 저장");
  assert.strictEqual(ui.posts.at(-1).body.chars, 4500);
});

test("models tab: the critic and publisher load together from the single snapshot", async () => {
  const ui = await u5Screen();
  const release = ui.hold("/v2/settings");
  const loading = ui.models();
  await tick(10);
  assert.equal(ui.f("ac2-model"), undefined);
  assert.equal(ui.f("ac2-guide-chars"), undefined);
  release(); await loading;
  await ui.click("평론가/임베딩 저장");
  assert.deepStrictEqual(ui.posts.map((p) => p.url), ["/v2/settings/models"]);
  assert.ok(ui.text(ui.body).includes("저장했어요. 다음 기억 생성"), "no saved message");
});

test("own connections (user 11-08): the publisher and the preprocessing AI take the critic's advanced options — wait time, temperature, max tokens, headers, body, tier for the providers that take it, Claude cache — and tell the backend's call bound", async () => {
  const ui = await u5Screen();
  await ui.models();
  const inside = (e, x) => e === x || (e.children || []).some((c) => inside(c, x));
  const hiddenAt = (id) => ui.all(ui.body).some((e) => e.hidden && inside(e, ui.f(id)));
  assert.ok(ui.text(ui.body).includes("한 요청은 길어도 95초에서 끊겨요."), "the publisher's bound from the backend");
  assert.strictEqual(hiddenAt("ac2-pub-ai-tier"), false, "openai takes a tier");
  assert.strictEqual(hiddenAt("ac2-pub-ai-cache"), true, "the cache is Claude's");
  ui.f("ac2-pub-ai-prov").value = "claude"; await ui.f("ac2-pub-ai-prov").listeners.change();
  assert.deepStrictEqual([hiddenAt("ac2-pub-ai-tier"), hiddenAt("ac2-pub-ai-cache")], [true, false]);
  ui.f("ac2-pub-ai-timeout").value = "30"; ui.f("ac2-pub-ai-temperature").value = "0.7"; ui.f("ac2-pub-ai-max-tokens").value = "2048";
  ui.f("ac2-pub-ai-headers").value = '{"H":"2"}'; ui.f("ac2-pub-ai-body").value = '{"top_k":5}'; ui.f("ac2-pub-ai-cache").value = "ephemeral_1h";
  await ui.click("출판사 설정 저장");
  const a = ui.posts.filter((p) => p.url === "/v2/settings/narrative").at(-1).body.ai;
  assert.deepStrictEqual([a.provider, a.timeout_ms, a.temperature, a.max_tokens, a.extra_headers_json, a.extra_body_json, a.claude_prompt_cache], ["claude", 30000, 0.7, 2048, '{"H":"2"}', '{"top_k":5}', "ephemeral_1h"]);
  // emptied fields go back as the default (null), not as 0
  ui.f("ac2-pub-ai-temperature").value = ""; ui.f("ac2-pub-ai-max-tokens").value = ""; ui.f("ac2-pub-ai-timeout").value = "";
  await ui.click("출판사 설정 저장");
  const b = ui.posts.filter((p) => p.url === "/v2/settings/narrative").at(-1).body.ai;
  assert.deepStrictEqual([b.timeout_ms, b.temperature, b.max_tokens], [null, null, null]);
  // the preprocessing AI has the same options and its own bound
  ui.body.replaceChildren(); await ui.prep();
  ui.f("ac2-prep-mode").value = "ai"; ui.f("ac2-prep-mode").listeners.change && ui.f("ac2-prep-mode").listeners.change();
  ui.f("ac2-prep-ai-own").checked = true; ui.f("ac2-prep-ai-own").listeners.change();
  assert.ok(ui.text(ui.body).includes("한 요청은 길어도 90초에서 끊겨요."));
  ui.f("ac2-prep-ai-prov").value = "openai"; await ui.f("ac2-prep-ai-prov").listeners.change();
  ui.f("ac2-prep-ai-temperature").value = "0.2"; ui.f("ac2-prep-ai-tier").value = "flex";
  await ui.click("저장");
  const c = ui.posts.filter((p) => p.url === "/v2/settings/preprocess").at(-1).body.ai;
  assert.deepStrictEqual([c.provider, c.temperature, c.service_tier, c.max_tokens], ["openai", 0.2, "flex", null]);
});

test("U5 model controls save optional values, show provider fields, and render JSON errors", async () => {
  const ui = await u5Screen(); await ui.models();
  const parent = (id) => ui.all(ui.body).find((e) => e.children.includes(ui.f(id)));
  assert.strictEqual(!!parent("ac2-tier").hidden, false);
  assert.strictEqual(parent("ac2-claude-cache").hidden, true);
  ui.f("ac2-cprov").value = "claude"; await ui.f("ac2-cprov").listeners.change();
  assert.strictEqual(parent("ac2-tier").hidden, true);
  assert.strictEqual(parent("ac2-claude-cache").hidden, false);
  ui.f("ac2-cprov").value = "gemini"; await ui.f("ac2-cprov").listeners.change();
  assert.strictEqual(parent("ac2-tier").hidden, true);
  assert.strictEqual(parent("ac2-claude-cache").hidden, true);
  ui.f("ac2-cprov").value = "openai"; await ui.f("ac2-cprov").listeners.change();
  const typed = { "ac2-timeout": "65", "ac2-temperature": "0", "ac2-max-tokens": "4567", "ac2-extra-headers": '{"X-U5":"yes"}', "ac2-extra-body": '{"top_p":0.9}', "ac2-tier": "priority", "ac2-claude-cache": "ephemeral_5m" };
  for (const [id, value] of Object.entries(typed)) ui.f(id).value = value;
  await ui.click("평론가/임베딩 저장");
  let c = ui.posts.filter((p) => p.url === "/v2/settings/models").at(-1).body.critic;
  assert.deepStrictEqual([c.timeout_ms, c.temperature, c.max_tokens, c.extra_headers_json, c.extra_body_json, c.service_tier, c.claude_prompt_cache], [65000, 0, 4567, typed["ac2-extra-headers"], typed["ac2-extra-body"], "priority", "ephemeral_5m"]);
  for (const id of ["ac2-timeout", "ac2-temperature", "ac2-max-tokens"]) { assert.notStrictEqual(ui.f(id).value, ""); ui.f(id).value = ""; }
  await ui.click("평론가/임베딩 저장"); c = ui.posts.filter((p) => p.url === "/v2/settings/models").at(-1).body.critic;
  assert.deepStrictEqual([c.timeout_ms, c.temperature, c.max_tokens], [null, null, null]);
  for (const code of ["bad_extra_headers_json", "bad_extra_body_json"]) { ui.fail(code); await ui.click("평론가/임베딩 저장"); assert.ok(ui.text(ui.body).includes(code.includes("headers") ? "Extra Headers는 JSON 객체" : "Extra Body는 JSON 객체")); }
});

test("models tab: request concurrency defaults to auto and saves the chosen mode", async () => {
  const ui = await u5Screen(); await ui.models();
  const pick = ui.f("ac2-concurrency");
  assert.ok(pick && pick.tag === "select", "the concurrency drop-down is drawn");
  assert.deepStrictEqual(pick.children.map((o) => o.value), ["auto", "serial", "parallel"]);
  assert.strictEqual(pick.value, "auto", "no saved value shows auto");
  assert.ok(ui.text(ui.body).includes("요청 동시 실행") && ui.text(ui.body).includes("「항상 1개씩」을 고르세요"));
  await ui.click("평론가/임베딩 저장");
  assert.strictEqual(ui.posts.at(-1).body.request_concurrency, "auto");
  ui.f("ac2-concurrency").value = "serial";
  await ui.click("평론가/임베딩 저장");
  const sent = ui.posts.filter((p) => p.url === "/v2/settings/models").at(-1).body;
  assert.strictEqual(sent.request_concurrency, "serial");
  assert.ok(sent.critic && sent.embedding, "the critic and embedding are still sent");
  assert.strictEqual(ui.f("ac2-concurrency").value, "serial", "the redraw shows the saved mode");
  const back = await u5Screen(); back.view.request_concurrency = "parallel"; await back.models();
  assert.strictEqual(back.f("ac2-concurrency").value, "parallel", "a saved mode is shown");
});

test("U5 timeout displays saved milliseconds as seconds and sends seconds as milliseconds", async () => {
  for (const stored of [undefined, null, 12000, 12345, 0]) {
    const ui = await u5Screen();
    ui.view.critic.timeout_ms = stored;
    await ui.models();
    assert.strictEqual(ui.f("ac2-timeout").value, stored == null ? "" : String(stored / 1000));
    assert.strictEqual(ui.f("ac2-timeout")["aria-label"], "응답 대기 시간(초)");
    assert.ok(ui.text(ui.body).includes("비우면 600초(10분)"));
    await ui.click("평론가/임베딩 저장");
    assert.strictEqual(ui.posts.filter((p) => p.url === "/v2/settings/models").at(-1).body.critic.timeout_ms, stored ?? null);
    for (const [seconds, milliseconds] of [["600", 600000], ["12", 12000], ["1.25", 1250], ["1.001", 1001], ["0", 0], ["", null]]) {
      ui.f("ac2-timeout").value = seconds;
      await ui.click("평론가/임베딩 저장");
      const sent = ui.posts.filter((p) => p.url === "/v2/settings/models").at(-1).body.critic;
      assert.strictEqual(sent.timeout_ms, milliseconds);
      assert.strictEqual(ui.f("ac2-timeout").value, seconds);
    }
  }
});

test("U5 prompt editor saves the whole instruction and restores through the backend", async () => {
  const ui = await u5Screen(); await ui.models();
  assert.ok(ui.f("ac2-prompt").value.includes("JSON shape"));
  assert.ok(ui.text(ui.body).includes("잘못 고치면 기억 만들기가 실패"));
  ui.f("ac2-prompt").value = 'Changed instructions\nJSON: {"memories":[]}';
  const critic = ui.all(ui.body).find((d) => d.tag === "details" && ui.all(d).some((e) => e.id === "ac2-prompt"));
  const inCritic = (label) => ui.all(critic).find((e) => e.tag === "button" && ui.text(e) === label).listeners.click(); // the publisher box has the same buttons
  await inCritic("지시문 저장");
  assert.deepStrictEqual(ui.posts.at(-1), { url: "/v2/settings/prompt", body: { content: 'Changed instructions\nJSON: {"memories":[]}' } });
  await inCritic("기본값 복원");
  assert.deepStrictEqual(ui.posts.at(-1), { url: "/v2/settings/prompt", body: { reset: true } });
  assert.strictEqual(ui.f("ac2-prompt").value, "Default instructions including JSON shape");
});

test("publisher prompt editor (user 11-09) saves and restores its own text, apart from the critic's", async () => {
  const ui = await u5Screen(); await ui.models();
  assert.strictEqual(ui.f("ac2-pub-prompt").value, "Default guide rules");
  assert.ok(ui.text(ui.body).includes("출판사 프롬프트 편집") && ui.text(ui.body).includes("단계별 항목과 출력 형식은 자동으로 붙어요"));
  const buttons = (label) => ui.all(ui.body).filter((e) => e.tag === "button" && ui.text(e) === label);
  assert.strictEqual(buttons("지시문 저장").length, 2, "one save per prompt");
  const pub = buttons("지시문 저장").find((b) => ui.all(ui.body).some((d) => d.tag === "details" && ui.all(d).includes(b) && ui.all(d).some((e) => e.id === "ac2-pub-prompt")));
  ui.f("ac2-pub-prompt").value = "느와르 규칙";
  await pub.listeners.click();
  assert.deepStrictEqual(ui.posts.at(-1), { url: "/v2/settings/publisher-prompt", body: { content: "느와르 규칙" } });
  const reset = buttons("기본값 복원").find((b) => ui.all(ui.body).some((d) => d.tag === "details" && ui.all(d).includes(b) && ui.all(d).some((e) => e.id === "ac2-pub-prompt")));
  await reset.listeners.click();
  assert.deepStrictEqual(ui.posts.at(-1), { url: "/v2/settings/publisher-prompt", body: { reset: true } });
  assert.strictEqual(ui.f("ac2-pub-prompt").value, "Default guide rules");
  assert.ok(!ui.posts.some((p) => p.url === "/v2/settings/prompt"), "the critic's prompt is not sent");
});

test("models tab (user 11-10): each prompt editor sits in its own AI's box and tells whether a saved edit is in use", async () => {
  const ui = await u5Screen(); await ui.models();
  const boxOf = (id) => ui.all(ui.body).filter((d) => d.tag === "div" && (d.className || d.class || "").includes("ac2-box") && ui.all(d).some((e) => e.id === id));
  const critic = boxOf("ac2-prompt").find((d) => ui.text(d).includes("평론가, 대화를 읽고 기억을 만듭니다"));
  assert.ok(critic, "the critic prompt is inside the critic box");
  assert.ok(ui.all(ui.body.children[0]).some((e) => e.id === "ac2-presets"), "model presets are at the top of the models tab");
  assert.strictEqual(ui.body.children[1], critic, "the critic card immediately follows the presets");
  assert.ok(ui.all(critic).some((e) => e.id === "ac2-cprov") && !ui.all(critic).some((e) => e.id === "ac2-pub-prompt"), "the critic box holds the critic's provider and only its own prompt");
  const pub = boxOf("ac2-pub-prompt").find((d) => ui.all(d).some((e) => e.id === "ac2-guide-level"));
  assert.ok(pub && !ui.all(pub).some((e) => e.id === "ac2-prompt"), "the publisher prompt is inside the publisher box");
  const tellsIn = (box) => ui.text(box.children.find((d) => d.tag === "details" && ui.all(d).some((e) => e.id === "ac2-prompt" || e.id === "ac2-pub-prompt")) || box);
  assert.ok(tellsIn(critic).includes("기본 지시문을 쓰는 중이에요"));
  ui.f("ac2-prompt").value = "My rules";
  await ui.all(critic).find((e) => e.tag === "button" && ui.text(e) === "지시문 저장").listeners.click();
  assert.ok(ui.text(critic).includes("직접 고친 지시문을 쓰는 중이에요"), ui.text(critic));
  // a critic/embedding save redraws; the saved (not dirty) prompt is read again, still inside the critic box
  await ui.click("평론가/임베딩 저장");
  const again = boxOf("ac2-prompt").find((d) => ui.text(d).includes("평론가, 대화를 읽고 기억을 만듭니다"));
  assert.ok(again && ui.f("ac2-prompt").value === "My rules");
  assert.ok(ui.all(ui.body.children[0]).some((e) => e.id === "ac2-presets") && ui.body.children[1] === again, "preset order survives a save");
  // an unsaved edit survives the redraw in the critic box
  ui.f("ac2-prompt").value = "typing";
  await ui.click("평론가/임베딩 저장");
  assert.strictEqual(ui.f("ac2-prompt").value, "typing");
  assert.ok(boxOf("ac2-prompt").some((d) => ui.text(d).includes("평론가, 대화를 읽고 기억을 만듭니다")));
});

test("models tab (review 11-10): each save tells its result in its own place, and the publisher save keeps an unsaved publisher prompt", async () => {
  const ui = await u5Screen(); await ui.models();
  const inPrompt = (id) => ui.all(ui.body).filter((d) => d.tag === "details" && ui.all(d).some((e) => e.id === id)).flatMap((d) => ui.all(d));
  const statuses = () => ui.all(ui.body).filter((e) => e.role === "status" && !e.hidden);
  ui.f("ac2-prompt").value = "critic typing";
  await ui.click("평론가/임베딩 저장");
  const told = statuses().filter((e) => ui.text(e).includes("평론가/임베딩 설정을 저장했어요"));
  assert.strictEqual(told.length, 1, "told once");
  assert.ok(!inPrompt("ac2-prompt").includes(told[0]), "not inside the critic prompt editor");
  assert.strictEqual(ui.f("ac2-prompt").value, "critic typing", "the unsaved critic prompt stays");
  assert.ok(!ui.posts.some((p) => p.url === "/v2/settings/prompt"), "the critic prompt was not sent");
  ui.f("ac2-pub-prompt").value = "publisher typing"; ui.f("ac2-guide-chars").value = "2500";
  await ui.click("출판사 설정 저장");
  assert.strictEqual(ui.posts.at(-1).url, "/v2/settings/narrative");
  assert.strictEqual(ui.f("ac2-pub-prompt").value, "publisher typing", "the unsaved publisher prompt stays");
  const pubTold = statuses().filter((e) => ui.text(e).includes("출판사 설정을 저장했어요"));
  assert.strictEqual(pubTold.length, 1);
  assert.ok(!inPrompt("ac2-pub-prompt").includes(pubTold[0]), "not inside the publisher prompt editor");
});

test("models tab (review 11-10 r3): a save whose reread fails still keeps the unsaved prompt edits", async () => {
  const ui = await u5Screen(); await ui.models();
  ui.f("ac2-prompt").value = "critic typing"; ui.f("ac2-pub-prompt").value = "publisher typing";
  ui.failGet("/v2/settings/models");
  await ui.click("평론가/임베딩 저장");
  assert.strictEqual(ui.posts.at(-1).url, "/v2/settings/models");
  assert.strictEqual(ui.f("ac2-prompt") && ui.f("ac2-prompt").value, "critic typing", "the critic prompt edit stays after the failed reread");
  assert.strictEqual(ui.f("ac2-pub-prompt") && ui.f("ac2-pub-prompt").value, "publisher typing", "the publisher prompt edit stays after the failed reread");
  ui.failGet("");
  const ui2 = await u5Screen(); await ui2.models();
  ui2.f("ac2-pub-prompt").value = "publisher typing";
  ui2.failGet("/v2/settings/narrative");
  await ui2.click("출판사 설정 저장");
  assert.strictEqual(ui2.posts.at(-1).url, "/v2/settings/narrative");
  assert.strictEqual(ui2.f("ac2-pub-prompt") && ui2.f("ac2-pub-prompt").value, "publisher typing", "the publisher prompt edit stays after the failed reread");
});

test("prompt editor (review 11-10): saving the default text unchanged still counts as a saved edit, as the backend says", async () => {
  const ui = await u5Screen(); await ui.models();
  const critic = ui.all(ui.body).find((d) => d.tag === "details" && ui.all(d).some((e) => e.id === "ac2-prompt"));
  assert.ok(ui.text(critic).includes("기본 지시문을 쓰는 중이에요"));
  await ui.all(critic).find((e) => e.tag === "button" && ui.text(e) === "지시문 저장").listeners.click();
  assert.ok(ui.text(critic).includes("직접 고친 지시문을 쓰는 중이에요"), ui.text(critic));
  await ui.all(critic).find((e) => e.tag === "button" && ui.text(e) === "기본값 복원").listeners.click();
  assert.ok(ui.text(critic).includes("기본 지시문을 쓰는 중이에요"));
});

test("U5 memory settings render backend choices and send placement and anchor", async () => {
  const ui = await u5Screen(); await ui.budget();
  assert.strictEqual(ui.f("ac2-transport").value, "text");
  assert.deepStrictEqual(ui.f("ac2-transport").children.map((e) => e.value), ["text", "google_pdf", "llm_gateway_pdf", "provider_manager_pdf"]);
  assert.deepStrictEqual(ui.f("ac2-placement").children.map((e) => e.value), ["auto", "before_latest_user", "after_anchor_marker", "after_last_cache_point", "after_first_system", "end"]);
  ui.f("ac2-placement").value = "after_anchor_marker"; ui.f("ac2-anchor").value = "<U5>";
  ui.f("ac2-transport").value = "google_pdf";
  await ui.click("저장");
  assert.deepStrictEqual(ui.posts.at(-1), { url: "/v2/settings/memory", body: { memory_chars: 2000, secret_chars: 4000, placement: "after_anchor_marker", anchor: "<U5>", transport_mode: "google_pdf" } });
  assert.strictEqual(ui.f("ac2-transport").value, "google_pdf");
  ui.f("ac2-transport").value = "provider_manager_pdf";
  await ui.click("저장");
  assert.strictEqual(ui.posts.at(-1).body.transport_mode, "provider_manager_pdf");
  assert.strictEqual(ui.f("ac2-transport").value, "provider_manager_pdf");
});

test("U5 plugin applies backend indices, sends placement observations, and keeps hash-only text private", async () => {
  for (const captureOff of [false, true]) {
    const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), captureOff };
    const h = await loadPlugin(state);
    try {
      const messages = [{ role: "system", content: "<U5>" }, { role: "assistant", content: "cache", cache_control: { type: "ephemeral" } }, { role: "user", content: "now" }, { role: "assistant", content: "prefill" }];
      for (const index of [0, 1, 2, 3, 4]) {
        state.injectReply = { block: "chosen memory", placement: { index }, anchor: "<U5>" };
        const out = await h.beforeRequest[0](messages, "model");
        assert.strictEqual(out[index].content, "chosen memory");
        assert.deepStrictEqual(out.filter((m) => m.content !== "chosen memory"), messages);
      }
      const obs = state.injects.at(-1).placement_messages;
      assert.deepStrictEqual(obs.map((m) => m.cache_control), [undefined, { type: "ephemeral" }, undefined, undefined]);
      assert.ok(!("cachePoint" in obs[0]) && !("isCache" in obs[0]), "unexposed cache metadata must stay absent");
      // never the text: only whether a message holds the anchor the backend named
      assert.ok(obs.every((m) => !("content" in m)), "placement must not carry prompt text");
      assert.deepStrictEqual(obs.map((m) => m.marker), [true, false, false, false]);
      assert.ok(!state.calls.filter((c) => c.url.endsWith("/observe")).some((c) => JSON.stringify(c.body).includes("placement_messages")), "placement text must not enter durable observation batches");
    } finally { await state.unload(); }
  }
});

test("U5 backend placement integration", { skip: !process.env.AC2_U5_BACKEND }, async () => {
  const base = process.env.AC2_U5_BACKEND;
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([{ role: "user", chatId: "u1", data: "과거 입력" }, { role: "char", chatId: "a1", data: "과거 응답" }, { role: "user", chatId: "u2", data: "다음 입력" }, { role: "char", chatId: "a2", data: "다음 응답" }, { role: "user", chatId: "u3", data: "최근 입력" }, { role: "char", chatId: "a3", data: "최근 응답" }]) };
  const host = makeHost(state), standIn = host.api.nativeFetch;
  const plans = [];
  host.api.nativeFetch = async (url, init) => {
    if (!url.endsWith("/memory/inject")) return standIn(url, init);
    const r = await fetch(base + "/memory/inject", init), raw = await r.text();
    assert.ok(r.ok, raw); plans.push(JSON.parse(raw));
    return { ok: r.ok, status: r.status, text: async () => raw };
  };
  const ctx = vm.createContext({ Risuai: host.api, console: { warn() {}, log() {} }, setTimeout: (fn, ms) => ms >= 10000 ? {} : setTimeout(fn, ms), clearTimeout, AbortController, Date, Math, JSON, Promise, Map, TextEncoder });
  await vm.runInContext(SRC, ctx); await tick(20);
  try {
    const messages = [{ role: "system", content: "card <U5>" }, { role: "user", content: "old" }, { role: "assistant", content: "cache", isCache: true }, { role: "system", content: "late <U5>" }, { role: "user", content: "리나의 직업은?" }, { role: "assistant", content: "prefill" }];
    // Expected positions follow AC1's last marker/cache semantics and the
    // pre-existing AC2 auto behavior, independently of the patch's resolver.
    for (const [mode, index] of [["auto", 4], ["before_latest_user", 4], ["after_anchor_marker", 4], ["after_last_cache_point", 3], ["after_first_system", 1], ["end", 6]]) {
      const saved = await fetch(base + "/v2/settings/memory", { method: "POST", body: JSON.stringify({ placement: mode, anchor: "<U5>" }) }); assert.ok(saved.ok);
      const out = await host.handlers.beforeRequest[0](messages, "model");
      const reply = plans.at(-1); assert.ok(reply.block, "real backend must deliver seeded memory: " + JSON.stringify(reply));
      assert.strictEqual(reply.placement.index, index, mode + " backend instruction");
      assert.strictEqual(out[index].content, reply.block, mode + " Host application");
      assert.deepStrictEqual(out.filter((m) => m.content !== reply.block), messages);
    }
  } finally { await state.unload(); }
});
// U6: full production plugin with asynchronous SafeElement boundaries.
// No HUD renderer, polling policy or retry eligibility is replaced here.
class U6Element {
  constructor(tag, hostDOM = true) { U6Element.made++; this.tag = tag; this.hostDOM = hostDOM; this.scrollTop = 0; this.appendCount = 0; this.children = []; this.listeners = {}; this.style = ""; this.text = ""; this.parent = null; this.checked = false; }
  setAttribute(k, v) {
    if (this.hostDOM && !k.startsWith("x-")) throw new Error("Can only set attributes starting with 'x-' for security reasons. for other attributes, use dedicated methods.");
    this[k] = String(v);
  }
  addEventListener(type, fn) { const id = "event-" + Object.keys(this.listeners).length; this.listeners[id] = { type, fn }; return Promise.resolve(id); }
  async removeEventListener(type, id) { assert.ok(this.listeners[id], "listener removed from wrong SafeElement"); delete this.listeners[id]; }
  async setTextContent(text) { this.text = text; }
  async setStyleAttribute(style) { this.style = style; }
  async getParent() { return this.parent; }
  // moving a mounted element resets the scroll of everything inside it, as mobile browsers do
  async appendChild(child) { this.appendCount++; if (child.parent) { for (const e of u6All(child)) e.scrollTop = 0; child.parent.children = child.parent.children.filter((e) => e !== child); } child.parent = this; this.children.push(child); }
  async remove() { if (this.parent) this.parent.children = this.parent.children.filter((e) => e !== this); this.parent = null; }
  append(...kids) { this.children.push(...kids); }
  replaceChildren(...kids) { this.children = kids; }
  async click() { for (const { type, fn } of Object.values(this.listeners)) if (type === "click") await fn({ type: "click" }); }
}
const u6All = (e) => [e, ...e.children.filter((c) => c instanceof U6Element).flatMap(u6All)];
const u6Text = (e) => e == null ? "" : typeof e === "string" ? e : e.text + e.children.map(u6Text).join(" ");
U6Element.made = 0;
const u6View = (active, failed = false) => {
  const stages = [{ key: "observed", state: "done", at: "2026-10-28T00:00:00Z", elapsed_ms: 0 },
    { key: "generation", state: failed ? "failed" : active ? "running" : "done", at: "2026-10-28T00:00:01Z", elapsed_ms: 1400, count: 2, detail: failed ? "synthetic error" : "" }];
  return { chat: "chat-1", settings: { enabled: true, compact: true }, active,
    turns: [{ turn: 3, stages, current_stage: stages[stages.length - 1], retry: failed, ids: ["M7"],
      injection: { items: 1, chars: 17, chars_max: 100, secret_chars: 0, secret_max: 50 } }], notices: [{ turn: 2, kind: "response_replaced" }] };
};

async function u6Host(options = {}) {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), ...options };
  const host = makeHost(state), originalFetch = host.api.nativeFetch;
  const iframeEl = (tag) => new UiEl(tag);
  const root = new U6Element("body"), frame = Object.assign(iframeEl("body"), { root: true });
  const timers = [], settings = [], asks = [], posts = [], warnings = [];
  let hostReads = 0, permissions = 0;
  const doc = { querySelector: async (s) => { assert.strictEqual(s, "body"); return root; }, createElement: async (tag) => new U6Element(tag) };
  host.api.getChatFromIndex = async () => { hostReads++; return state.rereadChat; };
  host.api.getRootDocument = async () => { permissions++; if (state.permissionError) throw new Error("permission denied"); return state.denied ? null : doc; };
  host.api.registerSetting = async (name, fn, icon, type, id) => { settings.push({ name, fn, id }); };
  host.api.showContainer = async (mode) => assert.strictEqual(mode, "fullscreen");
  host.api.hideContainer = async () => {};
  Object.assign(host.api, options.hostMethods);
  host.api.nativeFetch = async (url, init) => {
    const response = options.route && options.route(new URL(url), init);
    if (response !== undefined) return response;
    if (url.endsWith("/v2/settings") && init.method === "GET") {
      const parts = {};
      for (const [key, path] of Object.entries(SETTINGS_PARTS)) {
        const reply = options.route && await options.route(new URL(path, url), init);
        if (reply) {
          if (!reply.ok) return reply;
          parts[key] = JSON.parse(await reply.text());
        }
      }
      parts.hud ||= state.hud.settings;
      return httpReply(settingsFixture(parts));
    }
    if (url.includes("/v2/settings/capabilities?")) {
      const q = new URL(url).searchParams;
      return httpReply(capabilityFixture(q.get("provider"), q.get("model"), q.get("reasoning")));
    }
    if (new URL(url).pathname === "/v2/runtime") {
      asks.push(url);
      const result = JSON.parse(JSON.stringify(state.hud));
      if (state.hudGate) await state.hudGate;
      return { ok: true, status: 200, text: async () => JSON.stringify({ status: { chat: "chat-1", version: "synthetic", generation: { critic: {}, chat: {} }, embedding: {}, activity: [], ...state.runtimeStatus }, hud: result, memory: state.runtimeMemory || null, delivery_timing: state.runtimeTiming || null }) };
    }
    if (new URL(url).pathname === "/v2/deliveries/latest") return httpReply({ delivery: { none: true } });
    if (url.endsWith("/v2/settings/hud")) {
      // as Go: a field the body does not name keeps its value
      if (init.method === "POST") { const body = JSON.parse(init.body); state.hud.settings = { ...state.hud.settings, ...body }; posts.push({ url, body }); }
      return { ok: true, status: 200, text: async () => JSON.stringify(state.hud.settings) };
    }
    if (url.endsWith("/v2/runtime/retry")) {
      posts.push({ url, body: JSON.parse(init.body) });
      state.hud = u6View(true);
      return { ok: true, status: 200, text: async () => JSON.stringify(state.hud) };
    }
    return originalFetch(url, init);
  };
  const set = (fn, ms) => { if (ms === 400 || ms === 2000 || ms === 15000 || ms === 10000) { const h = { fn, ms, cleared: false }; timers.push(h); return h; } return setTimeout(fn, ms); };
  const clear = (h) => { if (h && typeof h === "object" && "cleared" in h) h.cleared = true; else clearTimeout(h); };
  const ctx = vm.createContext({ URL, Risuai: host.api, document: { body: frame, get activeElement() { return frame.focused?.isConnected ? frame.focused : null; }, createElement: iframeEl, createElementNS: (ns, tag) => Object.assign(iframeEl(tag), { namespaceURI: ns }), getElementById: () => null, head: iframeEl("head") },
    console: { warn: (...args) => warnings.push(args), log() {} }, setTimeout: set, clearTimeout: clear, AbortController, Event, TextEncoder, Date: options.Date || Date, Math, JSON, Promise, Map });
  await vm.runInContext(SRC, ctx);
  await tick(30);
  return { state, root, frame, document: ctx.document, host, asks, posts, settings, timers, warnings, reads: () => hostReads, permissions: () => permissions,
    pending: () => timers.filter((t) => t.ms === 2000 && !t.cleared),
    fire: async () => { const t = timers.find((t) => t.ms === 2000 && !t.cleared); assert.ok(t, "HUD should have a timer"); t.cleared = true; await t.fn(); await tick(10); },
    close: () => state.unload() };
}


test("turn HUD: dragged by its chip, kept on this device, put back from the settings", async () => {
  const fire = async (el, type, ev) => { for (const { type: t, fn } of Object.values(el.listeners)) if (t === type) await fn({ type, ...ev }); };
  const view = u6View(true); // active: read again while dragged
  const h = await u6Host({ hud: view });
  await tick(20);
  const wrap = () => h.root.children.find((c) => c.tag === "section");
  const chip = () => u6All(hudPill(h)).find((e) => e.tag === "button");
  const isOpen = () => !!hudButton(h, "접기");
  assert.ok(wrap().style.includes("calc(12px - 0px)") && wrap().style.includes("- 0px),calc(100vh"), wrap().style);
  // a press that hardly moved is a click (it opens the panel)
  await fire(chip(), "pointerdown", { clientX: 100, clientY: 100 });
  await fire(h.root, "pointermove", { clientX: 102, clientY: 101 });
  await fire(h.root, "pointerup", {});
  await chip().click(); await tick(20);
  assert.ok(isOpen(), "a short press opens");
  await hudButton(h, "접기").click(); await tick(20);
  assert.ok(!isOpen());
  // a drag moves it and is no click
  await fire(chip(), "pointerdown", { clientX: 100, clientY: 100 });
  await fire(h.root, "pointermove", { clientX: 60, clientY: 150 });
  assert.ok(wrap().style.includes("calc(12px - -40px)") && wrap().style.includes("- 50px),calc(100vh"), "follows the pointer: " + wrap().style);
  // a redraw while dragging (the view read again) stays where the drag is
  h.state.hud = u6View(true, true);
  await h.fire();
  assert.ok(wrap().style.includes("calc(12px - -40px)"), "a redraw moved it back: " + wrap().style);
  await fire(h.root, "pointerup", {});
  await tick(20);
  assert.ok(wrap().style.includes("calc(12px - -40px)"), "after the drop: " + wrap().style);
  // the whole HUD stays on the screen: its width and, open, the room above it
  assert.ok(wrap().style.includes("calc(100vw - min(280px,calc(100vw - 24px)))"), wrap().style);
  await chip().click(); await tick(20);
  assert.ok(!isOpen(), "the drag's end toggled the panel");
  assert.deepStrictEqual(h.state.storeData.ac2_hud_pos_v1, { dx: -40, dy: 50 });
  await chip().click(); await tick(20);
  assert.ok(isOpen(), "the next press opens it");
  const panel = u6All(wrap()).find((e) => e.tag === "div" && /max-height/.test(e.style));
  assert.ok(panel && panel.style.includes("calc(100vh - clamp(12px,calc(62px + env(safe-area-inset-bottom,0px) - 50px)"), panel && panel.style);
  // open, the card's heading is the grip; its buttons are not
  const heading = u6All(panel).find((e) => e.style.includes("cursor:grab"));
  assert.ok(heading && !u6All(heading).some((e) => e.tag === "button"));
  await fire(heading, "pointerdown", { clientX: 100, clientY: 100 });
  await fire(h.root, "pointermove", { clientX: 90, clientY: 110 });
  await fire(h.root, "pointerup", {});
  await tick(20);
  assert.ok(isOpen() && wrap().style.includes("calc(12px - -50px)"), wrap().style);
  assert.deepStrictEqual(h.state.storeData.ac2_hud_pos_v1, { dx: -50, dy: 60 });
  await h.close();
  // kept: a new start puts it where it was left
  const h2 = await u6Host({ hud: u6View(false), storeData: { ac2_hud_pos_v1: { dx: -40, dy: 50 } } });
  await tick(30);
  const w2 = h2.root.children.find((c) => c.tag === "section");
  assert.ok(w2 && w2.style.includes("calc(12px - -40px)"), w2 && w2.style);
  await h2.close();
  // put back from the settings screen
  const h3 = await u6Host({ hud: u6View(false), storeData: { ac2_hud_pos_v1: { dx: -40, dy: 50 } } });
  await tick(30);
  await h3.settings[0].fn();
  await tick(30);
  await uiToSection(h3.frame, "화면"); // UI v3: the HUD's settings are in 설정 > 화면
  await tick(30);
  const all =(e) => [e, ...(e.children || []).filter((c) => c && typeof c === "object").flatMap(all)];
  const back = all(h3.frame).find((e) => e.id === "ac2-hud-place");
  assert.ok(back, "no put-back button in the settings");
  await back.click();
  await tick(30);
  await uiCloseSettings(h3.frame); // the HUD is away while the settings are shown
  const w3 = h3.root.children.find((c) => c.tag === "section");
  assert.strictEqual(h3.state.storeData.ac2_hud_pos_v1, null);
  assert.ok(w3 && w3.style.includes("calc(12px - 0px)"), w3 && w3.style);
  await h3.close();
});

// ---- The screens: chats, chat actions, memories,
// maintenance and the turn HUD. The real screen functions run against a
// small DOM and a bridge that records every request and answers from the
// test's table; nothing here is a copy of the plugin's logic.
class UiEl {
  constructor(tag) { this.tag = tag; this.children = []; this.listeners = {}; this._value = ""; this.textContent = ""; this.className = ""; this.hidden = false; this.disabled = false; this.checked = false; this.parent = null; this.dataset = {}; }
  setAttribute(k, v) { if (k === "value") this.value = v; else if (k === "class") this.className = v; else this[k] = String(v); }
  getAttribute(k) { return this[k] === undefined ? null : this[k]; }
  hasAttribute(k) { return this[k] !== undefined; }
  removeAttribute(k) { delete this[k]; }
  addEventListener(k, fn) {
    const previous = this.listeners[k];
    this.listeners[k] = previous ? (...args) => Promise.all([previous(...args), fn(...args)]) : fn;
  }
  dispatchEvent(event) { this.listeners[event.type]?.(event); return true; }
  get htmlFor() { return this.for || ""; }
  click() {
    if (this.disabled) return;
    if (this.listeners.click) return this.listeners.click({ target: this, stopPropagation() {}, preventDefault() {} });
    if (this.tag === "label" && this.htmlFor) {
      let root = this;
      while (root.parent) root = root.parent;
      const target = uiAll(root).find((e) => e.id === this.htmlFor);
      if (target?.type === "checkbox" && !target.disabled) {
        target.checked = !target.checked;
        return target.listeners.change?.();
      }
    }
  }
  // as the DOM: a node has one parent, and it is shown only under a root
  append(...v) { for (const c of v) { if (c && typeof c === "object") { if (c.parent) c.parent.children = c.parent.children.filter((x) => x !== c); c.parent = this; } this.children.push(c); } }
  replaceChildren(...v) { for (const c of this.children) if (c && typeof c === "object" && c.parent === this) c.parent = null; this.children = []; this.append(...v.map((x) => (x === null || x === undefined ? String(x) : x))); } // as the DOM: a null becomes the text "null"
  get childNodes() { return this.children; }
  focus() { let root = this; while (root.parent) root = root.parent; root.focused = this; }
  get isConnected() { let n = this; while (n.parent) n = n.parent; return n.root === true; }
  contains(other) { for (let n = other; n; n = n.parent) if (n === this) return true; return false; }
  // as the DOM: setting textContent replaces the children
  get textContent() { return this._text || ""; }
  set textContent(v) { if (this.children) { for (const c of this.children) if (c && typeof c === "object" && c.parent === this) c.parent = null; this.children = []; } this._text = v == null ? "" : String(v); }
  remove() { if (this.parent) this.parent.children = this.parent.children.filter((c) => c !== this); this.parent = null; }
  // as the DOM: the node gives its place under its parent to another
  replaceWith(other) {
    const p = this.parent;
    if (!p) return;
    if (other && typeof other === "object" && other.parent) other.parent.children = other.parent.children.filter((c) => c !== other);
    p.children = p.children.map((c) => (c === this ? other : c));
    if (other && typeof other === "object") other.parent = p;
    this.parent = null;
  }
  get value() { return this.tag === "select" ? ((this.children.find((c) => c.selected) || this.children[0] || {}).value || "") : this._value; }
  set value(v) { if (this.tag === "select") for (const c of this.children) c.selected = c.value === String(v); else this._value = String(v); }
  get options() { return this.tag === "select" ? this.children.filter((c) => c.tag === "option") : undefined; }
  get selectedOptions() { return this.options.filter((c) => c.value === this.value).slice(0, 1); }
  // one class (or a comma list of classes), or [role=status]: the forms the screens ask for one node by
  querySelector(q) {
    const parts = q.split(",").map((p) => p.trim());
    if (!parts.every((p) => /^\.[\w-]+$/.test(p) || p === "[role=status]")) return null;
    return uiAll(this).find((e) => e !== this && uiMatches(e, q)) || null;
  }
  // as the DOM, for a comma list of simple selectors: tag, .class, [attr="value"] and :not([disabled])
  querySelectorAll(q) { return uiAll(this).filter((e) => e !== this && uiMatches(e, q)); }
  get classList() { const e = this; return { toggle(c, on) { const has = (" " + e.className + " ").includes(" " + c + " "); if (on && !has) e.className += " " + c; if (!on && has) e.className = e.className.replace(c, "").trim(); } }; }
}
const uiAll = (e) => [e, ...Array.from(e.children).filter((c) => c instanceof UiEl).flatMap(uiAll)];
// whether a node is one a comma list of simple selectors names (no descendant selectors: none match)
const uiMatches = (e, q) => q.split(",").some((part) => {
  const m = /^([a-z0-9]*)((?:\.[\w-]+)*)((?:\[[^\]]+\])*)(:not\(\[disabled\]\))?$/i.exec(part.trim());
  if (!m || !part.trim()) return false;
  if (m[1] && e.tag !== m[1].toLowerCase()) return false;
  for (const c of m[2].split(".").filter(Boolean)) if (!(" " + e.className + " ").includes(" " + c + " ")) return false;
  for (const a of m[3].match(/\[[^\]]+\]/g) || []) {
    const [name, value] = a.slice(1, -1).split("=");
    if (value === undefined ? e[name] === undefined : String(e[name]) !== value.replace(/^["']|["']$/g, "")) return false;
  }
  return !(m[4] && e.disabled);
});
const uiText = (e) => (e == null ? "" : typeof e === "string" ? e : (e.textContent || "") + Array.from(e.children).map(uiText).join(""));
const uiNoNull = (e) => assert.ok(!/(^|[^a-z])(null|undefined)([^a-z]|$)/.test(uiText(e)), "a null or undefined was drawn as text: " + uiText(e));
const uiShown = (e) => { for (let x = e; x; x = x.parent) if (x.hidden) return false; return true; };
// UI v3: one of the five rail items (홈, 기억, 인물, 타임라인, 설정), or a part of
// 설정 in its menu (자주 바꾸는 것, AI 모델, 기억 고르기, 답 도와주기, 분량과 자리,
// 화면, 연결, 관리 and 채팅 관리; drawn on the 설정 screen only)
const uiNavShown = (root, label) => uiAll(root).find((e) => e.tag === "button" &&
  (e.className === "ac2-v3-navbtn" && uiAll(e).some((c) => c.tag === "span" && uiText(c) === label) ||
    e.className === "ac2-v3-setitem" && uiAll(e).some((c) => c.tag === "b" && uiText(c) === label)));
const UI_SET_PARTS = { "자주 바꾸는 것": "often", "AI 모델": "models", "기억 고르기": "pick", "답 도와주기": "help", "분량과 자리": "amount", "화면": "view", "연결": "link", "관리": "care" };
// The button when it is drawn. A part of 설정 while its menu is not drawn, and
// 자세한 기록 (no rail item: opened from the home and the state popup), are
// opened as those buttons open them, through the screen's own pick (uiSim puts
// it on its page as v3Go), so the leave question is asked the same way.
const uiNavButton = (root, label) => uiNavShown(root, label) || (!root.v3Go ? undefined
  : label === "자세한 기록" ? { click: () => root.v3Go("record") }
    : UI_SET_PARTS[label] ? { click: () => root.v3Go("settings", UI_SET_PARTS[label]) } : undefined);
// a part of 설정 from any screen by its buttons only: 설정 first while its menu is not drawn
const uiToSection = async (root, label) => {
  if (!uiNavShown(root, label)) { await uiNavShown(root, "설정").click(); await tick(5); }
  return uiNavShown(root, label).click();
};
// 자세한 기록 (the earlier 이번 턴 주입): one of its four parts (한눈에, 고른 과정, 보낸 글, 지난 답들)
// one choice of a group of buttons (a segmented choice, a row of parts), by the group's aria-label
const uiSegButton = (root, group, label) => uiAll(root).find((e) => e.tag === "button" && uiText(e) === label && e.parent && e.parent["aria-label"] === group && uiShown(e));
const uiRecordPart = (root, label) => uiSegButton(root, "자세한 기록 갈래", label).click();
// its running state (steps, RAM, upkeep): 자세한 기록 > 한눈에 > the fold
const uiToOps = async (root) => { await uiToRecord(root); return uiOpenFold(root, UI_OPS_FOLD); };
// 자세한 기록 by the screen's own buttons: the top bar's state opens a popover whose last button goes there
const uiToRecord = async (root) => {
  await uiAll(root).find((e) => e.className === "ac2-v3-status").click();
  await uiAll(root).find((e) => e.tag === "button" && uiText(e) === "자세한 기록 보기" && uiShown(e)).click();
  await tick(30);
};
// a fold opened as a press on its summary opens it (the earlier dashboard is
// read in 자세한 기록 > 한눈에 when its fold 걸린 시간과 캐시 보기 is opened)
const UI_OPS_FOLD = "걸린 시간과 캐시 보기";
const uiOpenFold = async (root, title) => {
  const fold = uiAll(root).find((e) => e.tag === "details" && uiText(e.children[0]) === title);
  fold.open = true;
  await fold.listeners.toggle();
  await tick(30);
  return fold;
};
// UI v3 기억: the rows of the stream (memRowV3); a row's head opens it in place
const uiMemRows = (root) => uiAll(root).filter((e) => (" " + e.className + " ").includes(" ac2-v3-mem "));
// 관계도: its switches sit in the popover 보기 설정 opens (opened here once)
const uiGraphOpt = async (s, match) => {
  const page = s.ctx.document.body;
  if (!uiAll(page).some((e) => e.className === "ac2-v3-gopts")) await [...uiAll(s.body), ...uiAll(page)].find((e) => e.className === "ac2-v3-gopt").click();
  return uiAll(page).find(match);
};
const uiMemOpen = (row) => uiAll(row).find((e) => e.className === "ac2-v3-rowhead").click();
const uiBodyDialog = (root) => uiAll(root).find((e) => e.role === "dialog" && e["aria-labelledby"] === "ac2-body-add-title");
const uiBodyAdd = (root, name) => uiAll(uiBodyDialog(root)).find((e) => e.tag === "button" && e["aria-label"] === name + " 추적에 추가");
const uiBodyChip = (root, who) => uiAll(root).find((e) => e.className === "ac2-person-chip" && e.bodyWho === who);

function uiSim(answers, view = { id: "A", name: "리나 / 첫 채팅", open: "A", isOpen: true }) {
  const calls = [];
  const shown = [];
  const timers = [];
  const downloads = [], revoked = [];
  let pendingDownload;
  class DiagnosticURL extends URL {
    static createObjectURL(blob) { pendingDownload = blob; return "blob:diagnostic-test"; }
    static revokeObjectURL(url) { revoked.push(url); }
  }
  let hudChanges = 0;
  const ctx = vm.createContext({
    ...obsGlobals(),
    ...settingsGlobals(),
    cacheGuardFor: () => null,
    document: { get activeElement() { return this.body.focused?.isConnected ? this.body.focused : null; }, createElementNS: (ns, tag) => Object.assign(new UiEl(tag), { namespaceURI: ns }), createElement: (t) => {
      const e = new UiEl(t);
      if (t === "a") e.click = () => {
        assert.strictEqual(e.href, "blob:diagnostic-test");
        assert.match(e.download, /^AC2-diagnostics-.*\.json$/);
        downloads.push(pendingDownload);
      };
      return e;
    }, body: Object.assign(new UiEl("body"), { root: true }), head: new UiEl("head"), getElementById: () => null },
    api: { showContainer: async () => {}, hideContainer: async () => {}, registerButton: async () => {} }, unloaded: false,
    console: { warn() {}, log() {} },
    URL: DiagnosticURL, Blob,
    PLUGIN_VERSION: SRC.match(/const PLUGIN_VERSION = "([^"]+)"/)[1], runtime: { platform: "node", apiVersion: "3.0" },
    conn: async () => ({ url: "https://ignored:credentials@backend.example:28190/private?token=never-in-report", token: "local-test-token" }),
    setTimeout: (fn, ms) => { const h = { fn, ms }; timers.push(h); return h; }, clearTimeout: (h) => { if (h) h.cleared = true; },
    __stub: { chatInView: async () => ({ ...view }), currentChat: async () => ({ id: view.open, name: view.isOpen ? view.name : "" }), currentChatId: async () => view.open,
      showChat: (c) => shown.push(c), refreshChip() {}, hudSettingsChanged() { hudChanges++; } },
    bridge: async (path, init) => {
      const body = init && init.body ? JSON.parse(init.body) : null;
      calls.push({ path, method: init.method, body, timeoutMs: init.timeoutMs });
      const lookup = async (key, payload = body) => {
        for (const [match, reply] of answers) if (key === match || key.startsWith(match + "?")) return typeof reply === "function" ? reply(payload, key) : JSON.parse(JSON.stringify(reply));
      };
      if (path === "/v2/settings" && init.method === "GET") {
        const direct = await lookup(path);
        if (direct) return direct;
        const parts = {};
        for (const [key, part] of Object.entries(SETTINGS_PARTS)) {
          const r = await lookup(part, null);
          if (r && !r.ok) return r;
          if (r) parts[key] = r.json;
        }
        return OK(settingsFixture(parts));
      }
      if (path.startsWith("/v2/settings/capabilities?")) {
        const q = new URL("http://x" + path).searchParams;
        return OK(capabilityFixture(q.get("provider"), q.get("model"), q.get("reasoning")));
      }
      const result = await lookup(path);
      if (result) {
        if (!result.ok) return result;
        if (path.startsWith("/v2/runtime")) return result.json.hud ? result : OK({ status: result.json, hud: {}, memory: null, delivery_timing: null });
        if (path.startsWith("/v2/deliveries/latest")) return result.json.delivery ? result : OK({ delivery: result.json });
        if (path === "/v2/recovery") return result.json.update ? result : OK({ update: result.json });
        if (path.startsWith("/v2/memories?")) return OK(memoryFixture(result.json, path));
        return result;
      }
      if (answers.some(([key]) => key === "/v2/recovery") && init.method === "GET") {
        if (path === "/v2/system") return OK({ db_ready: true });
        if (path === "/v2/runtime") return OK({ status: { embedding: { waiting_vectors: 0 } }, hud: {} });
        if (path === "/version") return OK({ version: "fixture" });
        if (path === "/ready") return OK({});
        if (path === "/settings/token") return OK({ last4: "test", created_at: "2026-12-20", checked: true });
      }
      if (path === "/v2/names/dedup/preview") return { ok: false, status: 404 };
      throw new Error("unexpected request " + path);
    },
  });
  vm.runInContext(SETTINGS_RUNTIME + SRC.slice(SRC.indexOf("  const pluginErrors"), SRC.indexOf("  // Each plugin load")) + OBS_REGION +
    SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf('  await register("settings"')) +
    // the host reads and the HUD are the test's (the slice defines its own)
    "\nchatInView = __stub.chatInView; currentChat = __stub.currentChat; currentChatId = __stub.currentChatId; showChat = __stub.showChat; refreshChip = __stub.refreshChip; hudSettingsChanged = __stub.hudSettingsChanged;" +
    "\nthis.chatsTab = chatsTab; this.memoriesTab = memoriesTab; this.turnTab = turnTab; this.maintenanceBox = maintenanceBox; this.updateTab = updateTab; this.openSettings = openSettings; this.statusTab = statusTab; this.diagnosticsBox = diagnosticsBox; this.recordPluginError = recordPluginError; this.setTab = (k) => { settingsTab = k; }; this.setSub = (k) => { memorySub = k; };" +
    // the screen's own pick, as the home's buttons call it (a part of 설정 named as the settings search names it)
    "\ndocument.body.v3Go = (k, part) => screenGo(k, part ? () => { settingsSection = settingsSectionMob = part; settingsAsked = true; } : undefined);", ctx);
  const body = Object.assign(new UiEl("div"), { root: true }); // the screen the test shows
  const btn = (label, within = body) => uiAll(within).find((e) => e.tag === "button" && uiText(e) === label && uiShown(e));
  return { ctx, body, calls, shown, timers, downloads, revoked, view, hudChanges: () => hudChanges, btn,
    btns: (label) => uiAll(body).filter((e) => e.tag === "button" && uiText(e) === label && uiShown(e)),
    items: () => uiAll(body).filter((e) => e.className === "ac2-item"),
    confirm: () => uiAll(body).find((e) => (" " + e.className + " ").includes(" ac2-confirm ")),
    posts: (p) => calls.filter((c) => c.method === "POST" && c.path === p).map((c) => c.body) };
}
const OK = (json) => ({ ok: true, json });
// UI v3 채팅 관리: the open chat's card holds 지난 대화로 기억 만들기, which reads
// its progress when it is drawn (nothing running here)
const COLD_IDLE = ["/v2/chats/backfill", OK({ total: 0 })];
// UI v3 채팅 관리: the chats as a list of buttons; the chosen chat's card beside
// it holds its counts and what can be done to it (one card at a time)
const uiChatRows = (s) => uiAll(s.body).filter((e) => e.tag === "button" && (" " + e.className + " ").includes(" ac2-v3-citem "));
const uiChatCard = (s) => uiAll(s.body).find((e) => (" " + e.className + " ").includes(" ac2-v3-chatprof "));
const uiChatTop = (s) => uiAll(s.body).find((e) => e.className === "ac2-v3-chatcard"); // the card's head: name, marks, counts
const uiChatOpen = async (s, text) => { await uiChatRows(s).find((r) => uiText(r).includes(text)).click(); return uiChatCard(s); };

const httpReply = (json, status = 200) => ({ ok: status < 300, status, text: async () => status === 204 ? "" : JSON.stringify(json) });
const afterTasks = () => new Promise(setImmediate);
const hudButton = (h, label) => u6All(h.root).find((e) => e.tag === "button" && u6Text(e) === label);
// the HUD is one element: folded a pill (its first button opens it), open a
// card. The card's 처리 과정 보기 shows each step, the notices and the monitor.
const hudPill = (h) => u6All(h.root).find((e) => e.tag === "div" && e.style.includes("border-radius:999px"));
const hudOpen = async (h) => { await u6All(hudPill(h)).find((e) => e.tag === "button").click(); };
const hudSteps = async (h) => { await hudButton(h, "처리 과정 보기").click(); };
// the settings' close (the HUD is away while the settings are shown)
const uiCloseSettings = async (root) => { await uiAll(root).find((e) => e.tag === "button" && e["aria-label"] === "닫기" && e.parent.className === "ac2-top-bar").click(); await tick(20); };

test("1.10 cache guard shows backend verdicts, placement evidence, and optional reasons", async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  const h = await u6Host({ hud: view });
  t.after(h.close);
  for (const [verdict, label] of [["safe", "안전"], ["warn", "주의"], ["risk", "위험"]]) {
    h.state.injectReply = { block: "", cache_guard: { verdict, prefix_match_pct: 82.4, elapsed_seconds: 212, ttl_guard_bypass: verdict === "warn", reasons: ["ttl_near_expiry"] } };
    await h.host.handlers.beforeRequest[0]([{ role: "user", content: "incoming" }], "model");
    await afterTasks();
    // folded steps: only an estimate that needs the user is on the card
    assert.strictEqual(u6Text(h.root).includes("최근 AC2 배치 추정"), verdict !== "safe", verdict);
    await hudSteps(h);
    const rendered = u6Text(h.root);
    assert.ok(rendered.includes("캐시 " + label), rendered);
    assert.match(rendered, /프리픽스 일치 82%.*직전 요청 뒤 212초/);
    assert.ok(rendered.includes("최근 AC2 배치 추정 (현재 채팅 기준)"));
    assert.strictEqual(u6All(h.root).filter((e) => e.text === "TTL 우회").length, verdict === "warn" ? 1 : 0);
    assert.match(rendered, /캐시 만료가 가까워요/, "the reason is told with the verdict");
    await hudButton(h, "처리 과정 접기").click();
  }
  // folded, the pill warns and its 왜요? opens the reason
  await hudButton(h, "접기").click();
  assert.match(u6Text(h.root), /캐시가 깨질 수 있어요/);
  assert.doesNotMatch(u6Text(h.root), /캐시 만료가 가까워요/);
  await hudButton(h, "왜요?").click();
  assert.match(u6Text(h.root), /캐시 만료가 가까워요/);
  assert.ok(hudButton(h, "자리 바꾸기"));
});

const cacheGuarded = async (h, verdict) => {
  h.state.injectReply = { block: "", cache_guard: { verdict, prefix_match_pct: 64, reasons: ["ttl_near_expiry"] } };
  await h.host.handlers.beforeRequest[0]([{ role: "user", content: "incoming" }], "model");
  await tick(20);
};
const CACHE_WARNED = /캐시가 깨질 수 있어요|요금이 더 나올 수 있어요/;
const hudSettingsPane = async (h) => {
  await h.settings.find((x) => x.id === "ac2-settings").fn(); await tick(30);
  await uiToSection(h.frame, "화면"); await tick(30);
  return (id) => uiAll(h.frame).find((e) => e.id === id);
};

test("2.1 HUD cache warnings: the settings switch turns only the warning off, and the steps still show the estimate", async (t) => {
  const view = u6View(false);
  view.settings.compact = false; // a backend row without cache_warnings: on
  const h = await u6Host({ hud: view, settingsDOM: true });
  t.after(h.close);
  await cacheGuarded(h, "warn");
  assert.match(u6Text(h.root), CACHE_WARNED);
  let sw = await hudSettingsPane(h);
  assert.strictEqual(sw("ac2-hud-cache-warn").getAttribute("aria-checked"), "true");
  await sw("ac2-hud-cache-warn").click(); await tick(20);
  assert.strictEqual(sw("ac2-hud-cache-warn").getAttribute("aria-checked"), "false");
  // the other switches do not name it, so they cannot undo it
  await sw("ac2-hud-compact").click(); await tick(20);
  await sw("ac2-hud-compact").click(); await tick(20);
  assert.deepStrictEqual(h.posts.map((p) => p.body), [{ enabled: true, compact: false, cache_warnings: false }, { enabled: true, compact: true }, { enabled: true, compact: false }]);
  assert.strictEqual(h.state.hud.settings.cache_warnings, false);
  await uiCloseSettings(h.frame);
  for (const verdict of ["warn", "risk"]) {
    await cacheGuarded(h, verdict);
    assert.doesNotMatch(u6Text(h.root), CACHE_WARNED, verdict);
    assert.match(u6Text(h.root), /기억 정리 완료/);
    assert.ok(!u6Text(h.root).includes("최근 AC2 배치 추정"), "no estimate unasked");
  }
  await hudSteps(h);
  assert.match(u6Text(h.root), /최근 AC2 배치 추정.*캐시 위험/);
  // back on: the same estimate warns again
  sw = await hudSettingsPane(h);
  assert.strictEqual(sw("ac2-hud-cache-warn").getAttribute("aria-checked"), "false");
  await sw("ac2-hud-cache-warn").click(); await tick(20);
  await uiCloseSettings(h.frame);
  assert.match(u6Text(h.root), CACHE_WARNED);
});

test("2.1 HUD cache warnings: 경고 끄기 on the card saves once, keeps the warning when it fails, and goes back to the usual state when saved", async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  let answer = null, asked = 0, release;
  const h = await u6Host({ hud: view, settingsDOM: true, route: (url, init) => {
    if (url.pathname !== "/v2/settings/hud" || init.method !== "POST") return undefined;
    asked++;
    return answer ? new Promise((resolve) => { release = () => resolve(answer); }) : undefined;
  } });
  t.after(h.close);
  await cacheGuarded(h, "risk");
  assert.ok(hudButton(h, "자리 바꾸기") && hudButton(h, "자세한 기록"), "the card's other ways stay");
  // a failed save, then a backend that answers well but does not know the field
  for (const [reply, told] of [[httpReply({ code: "synthetic_failure" }, 500), /경고를 끄지 못했어요/], [httpReply({ enabled: true, compact: false }), /경고를 끄지 못했어요.*백엔드를 업데이트해 주세요/]]) {
    answer = reply; asked = 0;
    const first = hudButton(h, "경고 끄기").click();
    await tick(20);
    assert.ok(!hudButton(h, "경고 끄기"));
    assert.match(u6Text(h.root), CACHE_WARNED, "not off before it is saved");
    await hudButton(h, "끄는 중…").click();
    release(); await first; await tick(20);
    assert.strictEqual(asked, 1, "a second press meanwhile sends nothing");
    assert.match(u6Text(h.root), told);
    assert.match(u6Text(h.root), CACHE_WARNED, "the warning stays");
  }
  answer = null;
  await hudButton(h, "경고 끄기").click(); await tick(20);
  assert.deepStrictEqual(h.posts.map((p) => p.body), [{ cache_warnings: false }]);
  assert.deepStrictEqual(h.state.hud.settings, { enabled: true, compact: false, cache_warnings: false });
  assert.doesNotMatch(u6Text(h.root), CACHE_WARNED);
  assert.doesNotMatch(u6Text(h.root), /경고를 끄지 못했어요/);
  assert.match(u6Text(h.root), /기억 정리 완료/);
  assert.ok(hudButton(h, "접기"), "the card stays open");
  assert.deepStrictEqual(h.warnings, []);
  const sw = await hudSettingsPane(h);
  assert.strictEqual(sw("ac2-hud-cache-warn").getAttribute("aria-checked"), "false", "the settings show it off");
  assert.strictEqual(sw("ac2-hud-on").getAttribute("aria-checked"), "true");
});

for (const on of [true, false]) test("2.1 HUD cache warnings: a hidden HUD " + (on ? "comes back for a new cache verdict" : "stays hidden when the warnings are off"), async (t) => {
  const view = u6View(false);
  Object.assign(view.settings, { compact: false, cache_warnings: on });
  const h = await u6Host({ hud: view });
  t.after(h.close);
  await cacheGuarded(h, "warn");
  await hudButton(h, "숨기기").click(); await tick(20);
  assert.strictEqual(h.root.children.length, 0);
  await cacheGuarded(h, "risk");
  assert.strictEqual(h.root.children.length, on ? 1 : 0);
});

for (const on of [true, false]) test("2.1 HUD cache warnings: in a chat with no turn a cache warning " + (on ? "brings the HUD up" : "switched off leaves the HUD away"), async (t) => {
  const view = { ...u6View(false), turns: [], failures: [], notices: [] };
  Object.assign(view.settings, { compact: false, cache_warnings: on });
  const h = await u6Host({ hud: view });
  t.after(h.close);
  await cacheGuarded(h, "warn");
  assert.strictEqual(h.root.children.length, on ? 1 : 0);
});

test("2.1 HUD cache warnings: switched off, a new estimate that is not drawn keeps the open card's elements", async (t) => {
  const view = u6View(false);
  Object.assign(view.settings, { compact: false, cache_warnings: false });
  const h = await u6Host({ hud: view });
  t.after(h.close);
  await cacheGuarded(h, "warn");
  const root = h.root.children[0], panel = u6All(root).find((e) => e.style.includes("overflow:auto"));
  assert.ok(panel, "the card is open");
  panel.scrollTop = 40;
  const asks = h.asks.length;
  h.state.injectReply = { block: "", cache_guard: { verdict: "risk", prefix_match_pct: 12, reasons: ["prefix_diverged_in_cached_range"] } };
  await h.host.handlers.beforeRequest[0]([{ role: "user", content: "incoming" }], "model");
  await tick(20);
  assert.ok(h.asks.length > asks, "the view was read again");
  assert.strictEqual(h.root.children.length, 1);
  assert.strictEqual(h.root.children[0], root);
  assert.strictEqual(u6All(h.root).find((e) => e.style.includes("overflow:auto")), panel);
  assert.strictEqual(panel.scrollTop, 40);
  // the steps draw the estimate: the newest one, and a change of it redraws
  await hudSteps(h);
  assert.match(u6Text(h.root), /캐시 위험.*프리픽스 일치 12%/);
  await cacheGuarded(h, "warn");
  assert.match(u6Text(h.root), /캐시 주의.*프리픽스 일치 64%/);
});

for (const [name, reply] of [["fails", () => httpReply({ code: "synthetic_failure" }, 500)], ["meets a backend without the field", () => httpReply({ enabled: true, compact: false })]]) {
  test("2.1 HUD cache warnings: after the switch's write " + name + ", the other switches do not undo another device's mute", async (t) => {
    const view = u6View(false);
    view.settings.compact = false;
    let answer = reply;
    const refused = [];
    const h = await u6Host({ hud: view, settingsDOM: true, route: (url, init) => {
      if (!answer || url.pathname !== "/v2/settings/hud" || init.method !== "POST") return undefined;
      refused.push(JSON.parse(init.body));
      return answer();
    } });
    t.after(h.close);
    const sw = await hudSettingsPane(h);
    const checked = () => sw("ac2-hud-cache-warn").getAttribute("aria-checked");
    await sw("ac2-hud-cache-warn").click(); await tick(20);
    assert.deepStrictEqual(refused, [{ enabled: true, compact: false, cache_warnings: false }]);
    assert.strictEqual(checked(), "true", "back to what is saved");
    answer = null;
    h.state.hud.settings = { ...h.state.hud.settings, cache_warnings: false }; // another device
    await sw("ac2-hud-compact").click(); await tick(20);
    assert.deepStrictEqual(h.posts.map((p) => p.body), [{ enabled: true, compact: true }]);
    assert.strictEqual(h.state.hud.settings.cache_warnings, false);
    assert.strictEqual(checked(), "false", "the switch follows the backend's answer");
  });
}

test("2.1 HUD cache warnings: a write waiting behind a failed one still carries the cache switch", async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  let fail, asked = 0;
  const h = await u6Host({ hud: view, settingsDOM: true, route: (url, init) => {
    if (url.pathname !== "/v2/settings/hud" || init.method !== "POST" || asked++) return undefined;
    return new Promise((resolve) => { fail = () => resolve(httpReply({ code: "synthetic_failure" }, 500)); });
  } });
  t.after(h.close);
  const sw = await hudSettingsPane(h);
  const first = sw("ac2-hud-cache-warn").click(); await tick(20);
  const second = sw("ac2-hud-compact").click(); await tick(20);
  assert.strictEqual(asked, 1);
  fail(); await first; await second; await tick(20);
  await sw("ac2-hud-compact").click(); await tick(20);
  assert.deepStrictEqual(h.posts.map((p) => p.body), [{ enabled: true, compact: true, cache_warnings: false }, { enabled: true, compact: false }]);
  assert.strictEqual(sw("ac2-hud-cache-warn").getAttribute("aria-checked"), "false");
});

// chat A's 경고 끄기 is on its way (answer() ends it) while the open chat changes
const cacheMuteHost = async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  let answer;
  const h = await u6Host({ hud: view, route: (url, init) => url.pathname !== "/v2/settings/hud" || init.method !== "POST" ? undefined
    : new Promise((resolve) => { answer = (reply) => resolve(reply); }) });
  t.after(h.close);
  const chatA = h.state.rereadChat;
  const see = async (id) => {
    h.state.rereadChat = { ...chatA, id };
    h.state.hud = { ...h.state.hud, chat: id };
    await cacheGuarded(h, "risk");
    assert.strictEqual(new URL(h.asks.at(-1)).searchParams.get("chat_id"), id);
  };
  await see(chatA.id);
  return { h, chatA, see, answer: (reply) => answer(reply) };
};
const MUTE_FAILED = /경고를 끄지 못했어요/;

for (const back of [false, true]) test("2.1 HUD cache warnings: a mute that fails after the chat was left is not told in " + (back ? "a later visit to it" : "the next chat"), async (t) => {
  const { h, chatA, see, answer } = await cacheMuteHost(t);
  const muting = hudButton(h, "경고 끄기").click(); await tick(20);
  await see("chat-B");
  if (back) await see(chatA.id);
  answer(httpReply({ code: "synthetic_failure" }, 500)); await muting; await tick(20);
  assert.match(u6Text(h.root), CACHE_WARNED, "its own warning stays");
  assert.doesNotMatch(u6Text(h.root), MUTE_FAILED);
  assert.ok(hudButton(h, "경고 끄기"), "it can be pressed again");
});

test("2.1 HUD cache warnings: a mute's failure goes with its chat, and a mute saved after a switch holds in every chat", async (t) => {
  const { h, see, answer } = await cacheMuteHost(t);
  let muting = hudButton(h, "경고 끄기").click(); await tick(20);
  answer(httpReply({ code: "synthetic_failure" }, 500)); await muting; await tick(20);
  assert.match(u6Text(h.root), MUTE_FAILED);
  await see("chat-B");
  assert.match(u6Text(h.root), CACHE_WARNED);
  assert.doesNotMatch(u6Text(h.root), MUTE_FAILED);
  muting = hudButton(h, "경고 끄기").click(); await tick(20);
  await see("chat-C");
  assert.match(u6Text(h.root), CACHE_WARNED);
  h.state.hud.settings = { ...h.state.hud.settings, cache_warnings: false };
  answer(httpReply(h.state.hud.settings)); await muting; await tick(20);
  assert.doesNotMatch(u6Text(h.root), CACHE_WARNED);
  assert.match(u6Text(h.root), /기억 정리 완료/);
});

test("2.1 HUD cache warnings: a view asked for before the mute and answered after it does not bring the warning back", async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  const h = await u6Host({ hud: view });
  t.after(h.close);
  await cacheGuarded(h, "risk");
  let release;
  h.state.hudGate = new Promise((resolve) => { release = resolve; });
  const before = h.asks.length;
  await cacheGuarded(h, "risk");
  assert.strictEqual(h.asks.length, before + 1, "a view with the warnings on is on its way");
  await hudButton(h, "경고 끄기").click(); await tick(20);
  assert.doesNotMatch(u6Text(h.root), CACHE_WARNED);
  let releaseNext;
  h.state.hudGate = new Promise((resolve) => { releaseNext = resolve; });
  release(); await tick(30);
  assert.strictEqual(h.asks.length, before + 2, "asked once more after the late answer, and still waiting");
  assert.doesNotMatch(u6Text(h.root), CACHE_WARNED, "the late answer alone does not bring it back");
  assert.match(u6Text(h.root), /기억 정리 완료/);
  h.state.hudGate = null;
  releaseNext(); await tick(30);
  assert.strictEqual(h.asks.length, before + 2);
  assert.doesNotMatch(u6Text(h.root), CACHE_WARNED);
  // with no save in between, another device's change is taken as it comes
  h.state.hud.settings = { ...h.state.hud.settings, cache_warnings: true };
  await cacheGuarded(h, "risk");
  assert.match(u6Text(h.root), CACHE_WARNED);
});

test("1.10 TTL budget reloads and saves both values with placement, transport and budgets", async () => {
  const s = await u5Screen();
  Object.assign(s.budgetView, { memory_chars: 3200, secret_chars: 450, placement: "after_anchor_marker", anchor: "marker", transport_mode: "google_pdf", cache_ttl_guard_seconds: 210, cache_ttl_window_seconds: 300 });
  await s.budget();
  assert.strictEqual(s.f("ac2-ttl-guard").value, "210");
  assert.strictEqual(s.f("ac2-ttl-window").value, "300");
  s.f("ac2-ttl-guard").value = "420";
  await s.click("저장");
  assert.deepStrictEqual(s.posts, [], "a guard at or above the window cannot take effect");
  assert.match(s.text(s.body), /가드 시간이 창 시간보다 짧아야 해요/);
  s.f("ac2-ttl-window").value = "600";
  await s.click("저장");
  assert.deepStrictEqual(s.posts, [{ url: "/v2/settings/memory", body: { memory_chars: 3200, secret_chars: 450, placement: "after_anchor_marker", anchor: "marker", transport_mode: "google_pdf", cache_ttl_guard_seconds: 420, cache_ttl_window_seconds: 600 } }]);
  s.body.replaceChildren();
  await s.budget();
  assert.strictEqual(s.f("ac2-ttl-guard").value, "420");
  assert.strictEqual(s.f("ac2-ttl-window").value, "600");
});

test("1.10 monitor stays off until enabled and stops reading after it is switched off", async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  let reads = 0;
  const h = await u6Host({ hud: view, local: {}, settingsDOM: true, hostMethods: { getFetchLogs: async () => { reads++; return []; } },
    route: (url) => url.pathname === "/v2/settings/memory" ? httpReply({ memory_chars: 3000, secret_chars: 3000, placement: "auto", anchor: "", placements: ["auto"] }) : undefined });
  t.after(h.close);
  await hudSteps(h);
  assert.ok(!hudButton(h, "실측 스캔"), "no scan on the HUD while the monitor is off");
  await h.settings.find((x) => x.id === "ac2-settings").fn();
  await uiToSection(h.frame, "분량과 자리");
  await afterTasks();
  const toggle = uiAll(h.frame).find((e) => e.id === "ac2-cache-mon");
  assert.strictEqual(toggle.getAttribute("aria-checked"), "false");
  await uiAll(h.frame).find((e) => e.tag === "button" && uiText(e) === "실측 스캔").click();
  await h.host.handlers.output[0](chat([]));
  assert.strictEqual(reads, 0);
  assert.ok(!h.timers.some((timer) => timer.ms === 400));
  await toggle.click();
  assert.strictEqual(reads, 1, "enabling records a baseline");
  assert.strictEqual(h.state.local.ac2_cache_monitor_v1, "1");
  await h.host.handlers.output[0](chat([]));
  const scan = h.timers.find((timer) => timer.ms === 400);
  assert.ok(scan);
  await toggle.click();
  assert.strictEqual(h.state.local.ac2_cache_monitor_v1, "0");
  assert.ok(scan.cleared);
  scan.fn(); // even a queued callback may not read after the switch
  await afterTasks();
  assert.strictEqual(reads, 1);
});

test("1.10 monitor reads newest-first logs, provider JSON and SSE, and keeps raw logs local", async (t) => {
  let logs = [], stamp = 0;
  const posted = [];
  const view = u6View(false);
  view.settings.compact = false;
  const h = await u6Host({ hud: view, local: { ac2_cache_monitor_v1: "1" },
    hostMethods: { getFetchLogs: async () => logs },
    route: (url, init) => { if (init.body) posted.push(init.body); } });
  t.after(h.close);
  const add = (response, url = "https://provider.example/v1", status = 200) => {
    logs.unshift({ url, date: "12:10:00", timestamp: ++stamp, status, body: "PRIVATE_LOG_REQUEST", response });
  };
  const asJSON = (v) => JSON.stringify({ ...v, sentinel: "PRIVATE_LOG_RESPONSE" });
  const sse = (...values) => values.map((v) => "data: " + asJSON(v)).join("\r\n\r\n") + "\r\n\r\ndata: [DONE]";
  h.state.injectReply = { block: "", cache_guard: { verdict: "risk", prefix_match_pct: 64, reasons: ["prefix_diverged_in_cached_range"] } };
  await h.host.handlers.beforeRequest[0]([{ role: "user", content: "incoming" }], "model");
  await afterTasks();
  await hudSteps(h);
  await hudButton(h, "실측 스캔").click(); // empty initial scan
  add(asJSON({ usageMetadata: { promptTokenCount: 100, cachedContentTokenCount: 70 } }));
  add(sse({ usageMetadata: { promptTokenCount: 100, cachedContentTokenCount: 90 } }, { usageMetadata: { promptTokenCount: 100, cachedContentTokenCount: 40 } }));
  await h.host.handlers.output[0](chat([]));
  h.timers.find((timer) => timer.ms === 400 && !timer.cleared).fn();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 40% \(40\/100\)/);
  assert.strictEqual(u6All(h.root).find((e) => e.text.includes("급락")).text, "실측 적중 70% → 40% 급락");
  assert.match(u6Text(h.root), /110 토큰 \/ 입력 200 토큰 \(55%\)/);
  add(sse({ type: "message_start", message: { usage: { input_tokens: 10, cache_read_input_tokens: 60, cache_creation_input_tokens: 30 } } },
    { type: "message_delta", usage: { output_tokens: 5 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 60% \(60\/100\)/);
  assert.doesNotMatch(u6Text(h.root), /급락/);
  add(asJSON({ usage: { input_tokens: 20, cache_read_input_tokens: 50, cache_creation_input_tokens: 30 } }));
  add(sse({ choices: [{}], usage: null }, { choices: [], usage: { prompt_tokens: 100, prompt_tokens_details: { cached_tokens: 25 }, prompt_cache_hit_tokens: 99 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 25% \(25\/100\)/);
  assert.match(u6Text(h.root), /245 토큰 \/ 입력 500 토큰 \(49%\)/);
  add(asJSON({ usage: { prompt_tokens: 100, prompt_tokens_details: { cached_tokens: null }, prompt_cache_hit_tokens: 80 } }));
  add(asJSON({ usage: { prompt_tokens: 100, prompt_cache_hit_tokens: 99 } }), "http://backend/memory/inject");
  add(asJSON({ usage: { prompt_tokens: 100, prompt_cache_hit_tokens: 99 } }), "http://127.0.0.1:28190/settings/models");
  add(asJSON({ usage: { prompt_tokens: 100, prompt_cache_hit_tokens: 99 } }), undefined, 429);
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 80% \(80\/100\)/);
  assert.match(u6Text(h.root), /325 토큰 \/ 입력 600 토큰 \(54.2%\)/);
  assert.match(u6Text(h.root), /429 응답 1건/);
  add(asJSON({ choices: [{}], usage: { prompt_tokens: 100 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 미제공/);
  assert.doesNotMatch(u6Text(h.root), /실측 미제공,/);
  assert.match(u6Text(h.root), /325 토큰 \/ 입력 600 토큰/);
  assert.ok(posted.length > 0);
  assert.doesNotMatch(posted.join("\n"), /PRIVATE_LOG_|provider\.example/);
  assert.deepStrictEqual(h.warnings, []);
});

test("HUD keeps the open chat's estimate after an earlier chat's request and output finish", async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  const chatA = chat([]), chatB = { ...chat([]), id: "chat-B" };
  let startedA, finishA;
  const started = new Promise((resolve) => { startedA = resolve; });
  const delayed = new Promise((resolve) => { finishA = resolve; });
  const estimate = (pct) => httpReply({ block: "", cache_guard: { verdict: "safe", prefix_match_pct: pct, reasons: [] } });
  const h = await u6Host({ hud: view, rereadChat: chatA, route: (url, init) => {
    if (url.pathname !== "/memory/inject") return;
    const request = JSON.parse(init.body);
    if (request.type === "otherAx") return httpReply({ skipped: "request_type" });
    if (request.chat_id === chatA.id) { startedA(); return delayed; }
    assert.strictEqual(request.chat_id, chatB.id);
    return estimate(96);
  } });
  t.after(h.close);
  const request = (type) => h.host.handlers.beforeRequest[0]([{ role: "user", content: "incoming" }], type);
  const pendingA = request("model");
  await started;
  h.state.rereadChat = chatB;
  h.state.hud = { ...view, chat: chatB.id };
  await request("model");
  await afterTasks();
  await hudSteps(h);
  assert.match(u6Text(h.root), /프리픽스 일치 96%/);
  const readsAfterSwitch = h.asks.length;

  finishA(estimate(12));
  await pendingA;
  await afterTasks();
  await h.host.handlers.afterRequest[0]("late auxiliary reply", "otherAx");
  await h.host.handlers.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 0, chat: chatA });
  await afterTasks();
  assert.ok(h.asks.slice(readsAfterSwitch).every((url) => new URL(url).searchParams.get("chat_id") === chatB.id));
  assert.match(u6Text(h.root), /프리픽스 일치 96%/);
  assert.doesNotMatch(u6Text(h.root), /프리픽스 일치 12%/);

  h.state.rereadChat = chatA;
  h.state.hud = view;
  await request("otherAx");
  await afterTasks();
  assert.strictEqual(new URL(h.asks.at(-1)).searchParams.get("chat_id"), chatA.id);
  assert.match(u6Text(h.root), /프리픽스 일치 12%/);
});

test("HUD ignores a delayed current-chat lookup after another chat takes ownership", async (t) => {
  const chatA = chat([]), chatB = { ...chat([]), id: "chat-B" };
  let open = chatA, readsUntilDelay = 0, finishA;
  const delayed = new Promise((resolve) => { finishA = resolve; });
  const h = await u6Host({ hud: u6View(false), hostMethods: {
    getChatFromIndex: async () => readsUntilDelay > 0 && --readsUntilDelay === 0 ? delayed : open,
  } });
  t.after(h.close);
  const output = (chat) => h.host.handlers.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 0, chat });
  readsUntilDelay = 2; // output reread first, then the HUD's current-chat lookup
  await output(chatA);
  await afterTasks();
  assert.strictEqual(readsUntilDelay, 0);
  open = chatB;
  h.state.hud = { ...u6View(false), chat: chatB.id };
  await output(chatB);
  await afterTasks();
  assert.strictEqual(new URL(h.asks.at(-1)).searchParams.get("chat_id"), chatB.id);
  const readsAfterSwitch = h.asks.length;
  finishA(chatA);
  await afterTasks();
  assert.strictEqual(h.asks.length, readsAfterSwitch);
});

test("HUD accepts the newer open-chat lookup when the older lookup finishes first", async (t) => {
  const chatA = chat([]), chatB = { ...chat([]), id: "chat-B" };
  let open = { ...chat([]), id: "chat-initial" }, readsUntilDelay = 0, release;
  const h = await u6Host({ hud: { ...u6View(false), chat: open.id }, hostMethods: {
    getChatFromIndex: async () => {
      if (readsUntilDelay > 0 && --readsUntilDelay === 0) return new Promise((resolve) => { release = resolve; });
      return open;
    },
  } });
  t.after(h.close);
  const outputWithPendingLookup = async (chat) => {
    open = chat;
    release = undefined;
    readsUntilDelay = 2;
    await h.host.handlers.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 0, chat });
    await afterTasks();
    assert.strictEqual(typeof release, "function");
    return release;
  };
  const finishA = await outputWithPendingLookup(chatA);
  const finishB = await outputWithPendingLookup(chatB);
  const readsBeforeClaims = h.asks.length;
  h.state.hud = u6View(false);
  finishA(chatA);
  await afterTasks();
  h.state.hud = { ...u6View(false), chat: chatB.id };
  finishB(chatB);
  await afterTasks();
  assert.deepStrictEqual(h.asks.slice(readsBeforeClaims).map((url) => new URL(url).searchParams.get("chat_id")), [chatA.id, chatB.id]);
});

test("HUD accepts a pending open-chat lookup after a newer background lookup finds a mismatch", async (t) => {
  const chatA = chat([]), chatB = { ...chat([]), id: "chat-B" };
  let open = { ...chat([]), id: "chat-initial" }, readsUntilDelay = 0, finishA;
  const delayed = new Promise((resolve) => { finishA = resolve; });
  const h = await u6Host({ hud: { ...u6View(false), chat: open.id }, hostMethods: {
    getChatFromIndex: async () => readsUntilDelay > 0 && --readsUntilDelay === 0 ? delayed : open,
  } });
  t.after(h.close);
  const output = (chat) => h.host.handlers.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 0, chat });
  open = chatA;
  h.state.hud = u6View(false);
  const readsBeforeClaims = h.asks.length;
  readsUntilDelay = 2;
  await output(chatA);
  await afterTasks();
  assert.strictEqual(readsUntilDelay, 0);
  await output(chatB);
  await afterTasks();
  assert.strictEqual(h.asks.length, readsBeforeClaims);
  finishA(chatA);
  await afterTasks();
  assert.deepStrictEqual(h.asks.slice(readsBeforeClaims).map((url) => new URL(url).searchParams.get("chat_id")), [chatA.id]);
});

test("HUD rejects a stale lookup after a newer lookup observed a return to the previous chat", async (t) => {
  const chatA = chat([]), chatB = { ...chat([]), id: "chat-B" };
  let open = { ...chat([]), id: "chat-initial" }, readsUntilDelay = 0, finishB;
  const delayed = new Promise((resolve) => { finishB = resolve; });
  const h = await u6Host({ hud: { ...u6View(false), chat: open.id }, hostMethods: {
    getChatFromIndex: async () => readsUntilDelay > 0 && --readsUntilDelay === 0 ? delayed : open,
  } });
  t.after(h.close);
  const output = (chat) => h.host.handlers.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 0, chat });
  // A -> B: B's open-chat lookup stays pending.
  open = chatB;
  h.state.hud = { ...u6View(false), chat: chatB.id };
  const readsBeforeClaims = h.asks.length;
  readsUntilDelay = 2;
  await output(chatB);
  await afterTasks();
  assert.strictEqual(readsUntilDelay, 0);
  // B -> A before B claims: a newer background lookup for B observes A.
  open = chatA;
  await output(chatB);
  await afterTasks();
  assert.strictEqual(h.asks.length, readsBeforeClaims);
  // The older lookup resolves late with the chat the user already left.
  finishB(chatB);
  await afterTasks();
  assert.strictEqual(h.asks.length, readsBeforeClaims);
});

test("cache monitor safely calls synchronous listeners", async () => {
  const calls = [], errors = [];
  const cacheMon = { listeners: new Set([
    () => { throw new Error("sync listener"); },
    () => { calls.push("listener"); },
    async () => { throw new Error("async listener"); },
  ]) };
  const ctx = vm.createContext({ cacheMon, recordPluginError: (err) => errors.push(err.message), hudCache: () => {} });
  const source = SRC.slice(SRC.indexOf("  function cacheMonChanged()"), SRC.indexOf("  // the switch (kept in this browser"));
  vm.runInContext(source + "\ncacheMonChanged();", ctx);
  await afterTasks();
  assert.deepStrictEqual(calls, ["listener"]);
  assert.deepStrictEqual(errors.sort(), ["async listener", "sync listener"]);
});

test("1.10 Settings and HUD keep delayed global cache drops separate across a chat switch", async (t) => {
  const view = u6View(false);
  view.settings.compact = false;
  let logs = [], release, delayed = false, reads = 0;
  const h = await u6Host({ hud: view, settingsDOM: true, local: { ac2_cache_monitor_v1: "1" },
    hostMethods: { getFetchLogs: async () => {
      reads++;
      if (delayed) {
        delayed = false;
        return new Promise((resolve) => { release = resolve; });
      }
      return logs;
    } },
    route: (url) => url.pathname === "/v2/settings/memory" ? httpReply({ memory_chars: 3000, secret_chars: 3000, placement: "auto", anchor: "", placements: ["auto"] }) : undefined });
  t.after(h.close);
  const providerLog = (timestamp, cached, url = "https://provider.example/chat", status = 200) => ({
    timestamp, url, status, response: JSON.stringify({ choices: [{}], usage: cached == null ? undefined :
      { prompt_tokens: 100, prompt_tokens_details: { cached_tokens: cached } } }),
  });
  const request = (type = "model") => h.host.handlers.beforeRequest[0]([{ role: "user", content: "incoming" }], type);
  h.state.injectReply = { block: "", cache_guard: { verdict: "risk", prefix_match_pct: 12, reasons: ["prefix_diverged_in_cached_range"] } };
  await request();
  await h.settings.find((x) => x.id === "ac2-settings").fn();
  await uiToSection(h.frame, "분량과 자리");
  await afterTasks();
  const settingsScan = () => uiAll(h.frame).find((e) => e.tag === "button" && uiText(e) === "실측 스캔").click();
  await settingsScan();
  assert.match(uiText(h.frame), /캐시 위험.*프리픽스 일치 12%/);
  logs = [providerLog(10, 70)];
  await settingsScan();
  delayed = true;
  const pending = settingsScan();
  await afterTasks();
  h.state.rereadChat = { ...chat([]), id: "chat-B" };
  h.state.hud.chat = "chat-B";
  h.state.injectReply = { block: "", cache_guard: { verdict: "safe", prefix_match_pct: 96, reasons: [] } };
  await request();
  h.state.injectReply = { block: "", cache_guard: { verdict: "risk", prefix_match_pct: 1, reasons: [] } };
  await request("otherAx");
  await afterTasks();
  const before = reads;
  assert.strictEqual(h.root.children.length, 0, "the HUD is away while the settings are shown");
  await settingsScan();
  assert.strictEqual(reads, before, "an overlapping scan cannot apply a second response");
  release([providerLog(40, 99, undefined, 429), providerLog(30, null), providerLog(25, 40, "https://provider.example/translate"),
    { timestamp: 20, url: "https://provider.example/status", status: 200, response: '{"status":"ready"}' }, ...logs]);
  await pending;
  await afterTasks();
  const assertSeparated = (rendered) => {
    {
      assert.match(rendered, /실측 캐시 적중률 \(브라우저 전체 fetch 로그 기준\)/);
      assert.match(rendered, /최근 AC2 배치 추정 \(현재 채팅 기준\).*프리픽스 일치 96%/);
      assert.match(rendered, /실측 미제공/);
      assert.match(rendered, /429 응답 1건/);
      assert.match(rendered, /110 토큰 \/ 입력 200 토큰/);
      assert.match(rendered, /70% → 40% 급락/);
      assert.doesNotMatch(rendered, /캐시 위험|프리픽스 일치 1(?:2)?%|급락\s*,/);
    }
  };
  assertSeparated(uiText(h.frame));
  await uiCloseSettings(h.frame);
  await hudSteps(h);
  assertSeparated(u6Text(h.root));
  logs = [providerLog(15, 90), ...logs]; // arrived later, but older than the displayed drop
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  const hudShown = u6Text(h.root);
  await h.settings.find((x) => x.id === "ac2-settings").fn();
  await uiToSection(h.frame, "분량과 자리");
  await afterTasks();
  for (const rendered of [uiText(h.frame), hudShown]) {
    assert.match(rendered, /실측 미제공/);
    assert.match(rendered, /200 토큰 \/ 입력 300 토큰/);
    assert.match(rendered, /70% → 40% 급락/);
  }
});

test("1.10 monitor handles denied fetch-log permission and can read again", async (t) => {
  let logs = null;
  const view = u6View(false);
  view.settings.compact = false;
  const h = await u6Host({ hud: view, local: { ac2_cache_monitor_v1: "1" }, hostMethods: { getFetchLogs: async () => logs } });
  t.after(h.close);
  await hudSteps(h);
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /fetchLogs 권한이 없어 실측을 읽지 못했어요/);
  logs = [{ date: "12:34:56", url: "https://vertex.example", response: '{"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":5}}' }];
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 25% \(5\/20\)/);
});

test("1.10 monitor distinguishes missing Anthropic/Responses cache fields and preserves split Gemini SSE cache counts", async (t) => {
  let logs = [], stamp = 0;
  const view = u6View(false);
  view.settings.compact = false;
  const h = await u6Host({ hud: view, local: { ac2_cache_monitor_v1: "1" }, hostMethods: { getFetchLogs: async () => logs } });
  t.after(h.close);
  await hudSteps(h);
  const add = (response, url = "https://provider.example/v1") => {
    logs.unshift({ url, date: "12:20:00", timestamp: ++stamp, status: 200, body: "{}", response });
  };
  const sse = (...values) => values.map((v) => "data: " + JSON.stringify(v)).join("\r\n\r\n") + "\r\n\r\ndata: [DONE]";
  await hudButton(h, "실측 스캔").click();
  await afterTasks();

  // Baseline 90% Anthropic hit
  add(JSON.stringify({ usage: { input_tokens: 10, cache_read_input_tokens: 90, cache_creation_input_tokens: 0 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 90% \(90\/100\)/);

  // Anthropic/OpenAI Responses payload with no cache fields at all -> unmeasured, NOT a false 0% drop
  add(JSON.stringify({ usage: { input_tokens: 100, output_tokens: 20 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 미제공/);
  assert.doesNotMatch(u6Text(h.root), /급락/);
  assert.match(u6Text(h.root), /90 토큰 \/ 입력 100 토큰/);

  // Gemini explicit null cachedContentTokenCount -> unmeasured, NOT a false 0% drop
  add(JSON.stringify({ usageMetadata: { promptTokenCount: 100, cachedContentTokenCount: null } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 미제공/);
  assert.doesNotMatch(u6Text(h.root), /급락/);

  // Gemini SSE where an earlier chunk has cachedContentTokenCount and the final chunk omits it -> preserves 80%
  add(sse({ usageMetadata: { promptTokenCount: 100, cachedContentTokenCount: 80 } }, { usageMetadata: { promptTokenCount: 100, candidatesTokenCount: 25 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 80% \(80\/100\)/);
  assert.doesNotMatch(u6Text(h.root), /급락/);

  // Real Gemini proto3 0-omission drop (80% -> 0%) is still detected
  add(JSON.stringify({ usageMetadata: { promptTokenCount: 100, candidatesTokenCount: 20 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 0% \(0\/100\)/);
  assert.match(u6Text(h.root), /80% → 0% 급락/);

  // Explicit Anthropic cache write with 0 read is still measured as 0%
  add(JSON.stringify({ usage: { input_tokens: 20, cache_creation_input_tokens: 80 } }));
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 0% \(0\/100\)/);
  assert.match(u6Text(h.root), /170 토큰 \/ 입력 400 토큰/);
});

test("1.10 monitor excludes AC2's own RisuAI model relay fetch logs while still catching real chat drops", async (t) => {
  let logs = [], stamp = 0;
  const longCriticPrompt = "You record the memory of a roleplay chat, one turn at a time. THIS TURN (T12): Alice met Bob at the north harbor and kept the sealed ledger.";
  const jobs = [
    { id: "relay-openai", prompt: "short-critic-prompt", mode: "otherAx" },
    { id: "relay-gemini", prompt: longCriticPrompt, mode: "otherAx" },
    { id: "relay-wrapped", prompt: longCriticPrompt + " [wrap-case]", mode: "otherAx", allow_plugins: true },
  ];
  let idx = 0, releaseRelay;
  const relayReady = new Promise((resolve) => { releaseRelay = resolve; });
  const completed = [];
  const view = u6View(false);
  view.settings.compact = false;
  const h = await u6Host({ hud: view, local: { ac2_cache_monitor_v1: "1" },
    hostMethods: {
      getFetchLogs: async () => logs,
      async runLLMModel(args) {
        const prompt = args.messages[0].content;
        if (prompt === "short-critic-prompt") {
          logs.unshift({ timestamp: ++stamp, url: "https://api.openai.com/v1/chat/completions", status: 200,
            body: JSON.stringify({ model: "gpt-mini", messages: [{ role: "user", content: prompt }] }),
            response: JSON.stringify({ choices: [{}], usage: { prompt_tokens: 200, prompt_tokens_details: { cached_tokens: 0 } } }) });
          logs.unshift({ timestamp: ++stamp, url: "https://api.openai.com/v1/chat/completions", status: 429,
            body: JSON.stringify({ model: "gpt-mini", messages: [{ role: "user", content: prompt }] }),
            response: '{"error":"rate_limit"}' });
        } else if (prompt === longCriticPrompt) {
          logs.unshift({ timestamp: ++stamp, url: "https://generativelanguage.googleapis.com/v1beta/models/g:generateContent", status: 200,
            body: JSON.stringify({ contents: [{ role: "user", parts: [{ text: prompt }] }] }),
            response: JSON.stringify({ usageMetadata: { promptTokenCount: 300 } }) });
        } else {
          logs.unshift({ timestamp: ++stamp, url: "https://api.anthropic.com/v1/messages", status: 200,
            body: JSON.stringify({ messages: [{ role: "user", content: [{ type: "text", text: "PREFIX\n" + prompt + "\nSUFFIX" }] }] }),
            response: JSON.stringify({ usage: { input_tokens: 150, cache_read_input_tokens: 0 } }) });
        }
        return { type: "success", result: "{}" };
      },
    },
    route: (url, init) => {
      if (url.pathname === "/v2/settings/models") return httpReply({ critic: { provider: "risuai_host", model: "otherAx" } });
      if (url.pathname === "/v2/settings/preprocess" || url.pathname === "/v2/settings/narrative") return httpReply({ ai_own: false });
      if (url.pathname === "/v2/settings/decision") return httpReply({ provider: "" });
      if (url.pathname === "/host-relay/poll") {
        const req = JSON.parse(init.body);
        if (idx === 0) return relayReady.then(() => httpReply({ ...jobs[idx++], boot_id: req.boot_id }));
        if (idx < jobs.length) return httpReply({ ...jobs[idx++], boot_id: req.boot_id });
        return new Promise((resolve, reject) => init.signal.addEventListener("abort", () => reject(new Error("aborted")), { once: true }));
      }
      if (url.pathname === "/host-relay/complete") {
        completed.push(JSON.parse(init.body));
        return httpReply({ accepted: true });
      }
    } });
  t.after(h.close);
  t.after(() => releaseRelay()); // a failure above may not leave the held long poll (its 100 s timer keeps the process alive)
  await hudSteps(h);
  await hudButton(h, "실측 스캔").click();
  await afterTasks();

  // Main chat achieves 90% cache hit
  logs.unshift({ timestamp: ++stamp, url: "https://api.openai.com/v1/chat/completions", status: 200,
    body: JSON.stringify({ model: "main-rp", messages: [{ role: "user", content: "normal roleplay message" }] }),
    response: JSON.stringify({ choices: [{}], usage: { prompt_tokens: 100, prompt_tokens_details: { cached_tokens: 90 } } }) });
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 90% \(90\/100\)/);

  // Release all 3 relay jobs (0% cache + 429) and verify monitor ignores them completely
  releaseRelay();
  for (let i = 0; i < 20 && completed.length < jobs.length; i++) await afterTasks();
  assert.strictEqual(completed.length, jobs.length);
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 90% \(90\/100\)/);
  assert.match(u6Text(h.root), /90 토큰 \/ 입력 100 토큰/);
  assert.doesNotMatch(u6Text(h.root), /급락|429/);

  // Real main-chat drop to 20% is still detected cleanly
  logs.unshift({ timestamp: ++stamp, url: "https://api.openai.com/v1/chat/completions", status: 200,
    body: JSON.stringify({ model: "main-rp", messages: [{ role: "user", content: "next roleplay message" }] }),
    response: JSON.stringify({ choices: [{}], usage: { prompt_tokens: 100, prompt_tokens_details: { cached_tokens: 20 } } }) });
  await hudButton(h, "실측 스캔").click();
  await afterTasks();
  assert.match(u6Text(h.root), /실측 적중 20% \(20\/100\)/);
  assert.match(u6Text(h.root), /90% → 20% 급락/);
});

test("1.10 relay stays idle without the API or a role using its own Host connection", async () => {
  for (const available of [false, true]) {
    const routes = [];
    const h = await u6Host({ hud: u6View(false),
      hostMethods: available ? { runLLMModel: () => assert.fail("idle relay ran a model") } : {},
      route: (url) => {
        routes.push(url.pathname);
        if (url.pathname === "/v2/settings/models") return httpReply({ critic: { provider: "openai" } });
        if (url.pathname === "/v2/settings/preprocess" || url.pathname === "/v2/settings/narrative") return httpReply({ ai_own: false, ai: { provider: "risuai_host" } });
        if (url.pathname === "/v2/settings/decision") return httpReply({ provider: available ? "ollama" : "risuai_host" });
      } });
    try {
      assert.strictEqual(routes.filter((p) => /\/settings\/(models|preprocess|decision|narrative)$/.test(p)).length, available ? 4 : 0);
      assert.ok(!routes.includes("/host-relay/poll"));
    } finally { await h.close(); }
  }
});

test("1.10 relay completes string, object, stream and failure jobs and aborts its long poll on unload", async (t) => {
  const chunks = (values) => new ReadableStream({ start(controller) { for (const v of values) controller.enqueue(v); controller.close(); } });
  const outputs = [
    { type: "success", result: "success text" },
    { type: "streaming", result: chunks([{ 0: "first" }, { 0: "first plus last" }]) },
    { type: "streaming", result: chunks(["one", " two"]) },
    "plain result",
    { type: "fail", result: "provider failed" },
    new Error("request rejected"),
  ];
  const jobs = outputs.map((_, i) => ({ id: "job-" + i, prompt: "prompt-" + i, ...(i === 1 ? { mode: "submodel", allow_plugins: true } : {}) }));
  const invocations = [], completions = [], polls = [];
  let pending;
  const h = await u6Host({ hud: u6View(false),
    hostMethods: {
      sendChat() { assert.fail("relay used sendChat"); },
      async runLLMModel(args) {
        invocations.push(JSON.parse(JSON.stringify(args)));
        const result = outputs[invocations.length - 1];
        if (result instanceof Error) throw result;
        return result;
      },
    },
    route: (url, init) => {
      switch (url.pathname) {
        case "/v2/settings/models": return httpReply({ critic: { provider: "risuai_host" } });
        case "/host-relay/poll": {
          const request = JSON.parse(init.body);
          polls.push(request);
          if (polls.length <= jobs.length) return httpReply({ ...jobs[polls.length - 1], boot_id: request.boot_id });
          if (polls.length === jobs.length + 1) return httpReply(null, 204);
          pending = init.signal;
          return new Promise((resolve, reject) => pending.addEventListener("abort", () => reject(new Error("aborted")), { once: true }));
        }
        case "/host-relay/complete": completions.push(JSON.parse(init.body)); return httpReply({ status: "ok" });
      }
    } });
  t.after(() => pending && !pending.aborted && h.close());
  assert.deepStrictEqual(invocations, jobs.map((j) => ({ mode: j.mode || "otherAx", messages: [{ role: "user", content: j.prompt }], allowPlugins: j.allow_plugins === true })));
  const want = [[true, "success text", ""], [true, "first plus last", ""], [true, "one two", ""], [true, "plain result", ""], [false, "", "provider failed"], [false, "", "request rejected"]];
  const boot = polls[0].boot_id;
  assert.ok(boot);
  assert.deepStrictEqual(polls, Array.from({ length: 8 }, () => ({ boot_id: boot })));
  assert.deepStrictEqual(completions.sort((a, b) => a.id.localeCompare(b.id)), jobs.map((j, i) => ({ id: j.id, boot_id: boot, ok: want[i][0], content: want[i][1], error: want[i][2] })));
  assert.ok(pending && !pending.aborted);
  await h.close();
  assert.ok(pending.aborted);
  assert.strictEqual(polls.length, 8);
});

test("1.10 relay follows model saves, preset apply, and a partially saved preprocessing tab", async (t) => {
  const hostProvider = { id: "risuai_host" };
  const models = { critic: { provider: "openai", model: "ordinary" }, embedding: {}, providers: [{ id: "openai", label: "OpenAI" }], host_provider: hostProvider };
  const decision = { provider: "", providers: [], host_provider: hostProvider };
  const polls = [], writes = [];
  const h = await u6Host({ hud: u6View(false), settingsDOM: true, hostMethods: { runLLMModel() { assert.fail("no job was offered"); } },
    route: (url, init) => {
      const b = init.body && JSON.parse(init.body);
      switch (url.pathname) {
        case "/v2/settings/models":
          if (b) { writes.push(b.critic); models.critic = b.critic; }
          return httpReply(models);
        case "/v2/settings/decision":
          if (b) { writes.push(b); Object.assign(decision, b); }
          return httpReply(decision);
        case "/v2/settings/preprocess": return b ? httpReply({ code: "store_failed" }, 500) : httpReply({ ai_own: false, ai: {}, modes: [{ id: "", label: "끔" }] });
        case "/v2/settings/narrative": return httpReply({ ai_own: false, ai: {} });
        case "/v2/models/presets": return httpReply({ presets: [{ id: "p", name: "local", provider: "openai", model: "ordinary" }] });
        case "/v2/models/presets/apply":
          assert.deepStrictEqual(b, { id: "p", target: "critic" });
          models.critic = { provider: "openai", model: "ordinary" };
          return httpReply({});
        case "/host-relay/poll":
          polls.push(init.signal);
          return new Promise((resolve, reject) => init.signal.addEventListener("abort", () => reject(new Error("aborted")), { once: true }));
      }
    } });
  t.after(h.close);
  const field = (id) => uiAll(h.frame).find((e) => e.id === id);
  const click = (label) => uiAll(h.frame).find((e) => e.tag === "button" && uiText(e) === label).click();
  const choose = (id, value) => { const select = field(id); select.value = value; return select.listeners.change(); };
  assert.strictEqual(polls.length, 0);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToSection(h.frame, "AI 모델");
  await afterTasks();
  await choose("ac2-cprov", "risuai_host");
  assert.strictEqual(field("ac2-chost-hplug").checked, false);
  await click("평론가/임베딩 저장");
  await afterTasks();
  assert.strictEqual(writes[0].allow_plugins, false);
  assert.strictEqual(polls.length, 1);
  await click("평론가");
  await click("적용");
  await afterTasks();
  assert.ok(polls[0].aborted, "preset switching away aborts the poll");
  await uiToSection(h.frame, "기억 고르기"); // UI v3: the decision model's part of 설정
  await afterTasks();
  await choose("ac2-dec-prov", "risuai_host");
  assert.strictEqual(field("ac2-dec-host-hplug").checked, false);
  await click("저장");
  await afterTasks();
  assert.match(uiText(h.frame), /판정 모델 설정은 저장했고/);
  assert.strictEqual(writes[1].options.allow_plugins, false);
  assert.strictEqual(polls.length, 2, "successful decision save applies despite failed preprocess save");
});

test("1.10 named presets create, list, edit, apply to every role, and delete without exposing saved keys or losing unrelated drafts", async () => {
  let preset = null, secret = "";
  const geminiURL = "https://generativelanguage.googleapis.com/v1beta";
  const vault = [{ provider: "openai", origin: "https://api.openai.com", has_key: true },
    { provider: "gemini", origin: new URL(geminiURL).origin, has_key: true }];
  const s = await u5Screen({
    "/v2/models/presets": (b) => {
      if (b) {
        const { key, ...record } = b;
        if (key) secret = key;
        preset = { ...record, id: "p1", url: record.url || geminiURL, has_key: !!secret, origin: vault[1].origin, supported_targets: ["critic", "narrative", "preprocess"] };
        return OK(preset);
      }
      return OK({ vault, presets: preset ? [preset] : [] });
    },
    "/v2/models/presets/apply": (b) => {
      if (b.target === "critic") Object.assign(s.view.critic, { model: preset.model, provider: preset.provider });
      if (b.target === "narrative") Object.assign(s.prepView["/v2/settings/narrative"], { ai_own: true, ai: { model: preset.model, provider: preset.provider } });
      return OK({});
    },
    "/v2/models/presets/delete": () => { preset = null; return OK({}); },
  });
  Object.assign(s.view.providers[0], { default_url: "https://api.openai.com/v1", needs_key: true });
  Object.assign(s.view.providers.find((p) => p.id === "gemini"), { default_url: geminiURL, needs_key: true });
  s.view.service_tier_support = { openai: "openai", gemini: "gemini" };
  await s.models();
  assert.match(s.text(s.body), /비워 두면 저장된 키를 써요/);
  assert.match(s.text(s.f("ac2-presets")), /저장한 프리셋이 없어요/);
  s.f("ac2-model").value = "critic draft";
  s.f("ac2-emodel").value = "embedding draft";
  s.f("ac2-guide-chars").value = "4350";
  assert.strictEqual(s.f("ac2-pre-select"), undefined, "no picker without presets");
  await s.click("+ 새 프리셋");
  assert.strictEqual(s.f("ac2-pre-kind").children.find((b) => b["data-kind"] === "chat")["aria-pressed"], "true", "a new preset starts as a language model");
  s.f("ac2-pre-prov").value = "gemini";
  s.f("ac2-pre-prov").listeners.change();
  assert.match(s.text(s.f("ac2-presets")), /프리셋은 여기에 넣은 키만 써요/);
  s.f("ac2-pre-name").value = "Day";
  s.f("ac2-pre-model").value = "model-a";
  s.f("ac2-pre-key").value = "fixture-private-key";
  s.f("ac2-pre-tier").value = "flex";
  assert.strictEqual(s.f("ac2-pre-tier-flexfb").checked, true);
  await s.click("프리셋 저장");
  assert.strictEqual(s.posts.at(-1).body.key, "fixture-private-key");
  assert.strictEqual(s.posts.at(-1).body.kind, "chat");
  assert.deepStrictEqual(s.posts.at(-1).body.options, { service_tier: "flex", flex_fallback_standard: true, allow_plugins: false });
  assert.match(s.text(s.f("ac2-presets")), /Day.*키 저장됨/);
  assert.deepStrictEqual(s.f("ac2-pre-select").children.map(s.text), ["[언어 모델] Day (model-a)"]);
  assert.strictEqual(s.f("ac2-pre-select").value, "p1", "the saved preset is shown");
  assert.doesNotMatch(s.text(s.body), /fixture-private-key/);
  assert.strictEqual(s.f("ac2-model").value, "critic draft");
  assert.strictEqual(s.f("ac2-guide-chars").value, "4350");
  await s.click("수정");
  assert.strictEqual(s.f("ac2-pre-key").value, "");
  s.f("ac2-pre-name").value = "Night";
  s.f("ac2-pre-model").value = "model-b";
  await s.click("프리셋 저장");
  assert.strictEqual(s.posts.at(-1).body.id, "p1");
  assert.ok(!Object.hasOwn(s.posts.at(-1).body, "key"));
  assert.match(s.text(s.f("ac2-presets")), /Night.*키 저장됨/);
  const roleButtons = () => s.all(s.f("ac2-presets")).filter((e) => e.tag === "button" && e.className === "ac2-sbtn").map(s.text);
  assert.deepStrictEqual(roleButtons(), ["+ 새 프리셋", "평론가", "출판사", "전처리", "수정"], "a language model applies to the critic, publisher and preprocessing only");
  for (const [label, target] of [["전처리", "preprocess"], ["출판사", "narrative"], ["평론가", "critic"]]) {
    await s.click(label);
    await s.click("적용");
    assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/apply", body: { id: "p1", target } });
    assert.strictEqual(s.f("ac2-pre-select").value, "p1");
    assert.strictEqual(s.f("ac2-model").value, target === "critic" ? "model-b" : "critic draft");
    assert.strictEqual(s.f("ac2-emodel").value, "embedding draft");
    assert.strictEqual(s.f("ac2-guide-chars").value, "4350");
  }
  assert.strictEqual(s.f("ac2-pub-ai-model").value, "model-b");
  await s.click("삭제");
  await s.all(s.body).find((e) => e.role === "group" && e.className.includes("ac2-confirm")).children.find((e) => e.tag === "button" && s.text(e) === "삭제").click();
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/delete", body: { id: "p1" } });
  assert.match(s.text(s.f("ac2-presets")), /저장한 프리셋이 없어요/);
  assert.ok(s.calls.filter((c) => c.url === "/v2/settings" && c.method === "GET").length >= 7);
});

test("1.10 preset draft keys stay on their effective origin", async () => {
  const defaultUrl = "https://example.test/v1";
  const s = await u5Screen({
    "/v2/models/presets": () => OK({ presets: [{ id: "p1", name: "Fixture", provider: "openai",
      model: "fixture", url: defaultUrl, has_key: true, origin: new URL(defaultUrl).origin }] }),
  });
  Object.assign(s.view.providers.find((p) => p.id === "openai"), { default_url: defaultUrl, needs_key: true });
  await s.models();
  await s.click("수정");
  const key = s.f("ac2-pre-key"), url = s.f("ac2-pre-url");
  key.value = "replacement-for-a";
  url.value = "https://EXAMPLE.test:443/other";
  url.listeners.input();
  assert.strictEqual(key.value, "replacement-for-a", "same origin keeps the draft");
  url.value = "";
  url.listeners.input();
  assert.strictEqual(key.value, "replacement-for-a", "blank URL uses the same default origin");
  url.value = "https://other.test/v1";
  url.listeners.input();
  assert.strictEqual(key.value, "", "cross-origin input immediately clears the draft");
  await s.click("프리셋 저장");
  const { body } = s.posts.at(-1);
  assert.strictEqual(body.url, "https://other.test/v1");
  assert.ok(!Object.hasOwn(body, "key"), "the key typed for A never reaches B");
});

// a typed preset store as Go keeps it: kind, supported_targets by kind, a key
// told only as has_key; apply moves the preset into the role's settings
const TYPED_TARGETS = { chat: ["critic", "narrative", "preprocess"], decision: ["decision"], embedding: ["embedding"] };
async function typedPresetScreen(presets = []) {
  const store = presets.map((p) => ({ ...p })), secrets = {};
  let n = 0, s = null;
  const copy = (v) => JSON.parse(JSON.stringify(v));
  s = await u5Screen({
    "/v2/models/presets": (b) => {
      if (!b) return OK({ presets: copy(store), vault: [] });
      const { key, clear_key: clearKey, ...rec } = b;
      if (!TYPED_TARGETS[rec.kind]) return { ok: false, code: "invalid_preset_kind" };
      const id = rec.id || "n" + (++n);
      const old = store.find((p) => p.id === id);
      if (key) secrets[id] = key;
      if (clearKey) delete secrets[id];
      let origin = "";
      try { origin = new URL(rec.url).origin; } catch (_) { /* the provider's default */ }
      const view = { ...rec, id, has_key: !!secrets[id], origin, supported_targets: TYPED_TARGETS[rec.kind] };
      if (old) Object.assign(old, view); else store.push(view);
      return OK(copy(view));
    },
    "/v2/models/presets/apply": (b) => {
      const p = store.find((x) => x.id === b.id);
      if (!p || !TYPED_TARGETS[p.kind].includes(b.target)) return { ok: false, code: "unsupported_target_provider" };
      if (s.duringApply) { const edit = s.duringApply; s.duringApply = null; edit(); } // typing while the apply runs
      if (b.target === "critic") Object.assign(s.view.critic, { provider: p.provider, model: p.model, concurrency: p.concurrency || 0 });
      if (b.target === "embedding") Object.assign(s.view.embedding, { provider: p.provider, model: p.model, url: p.url, concurrency: p.concurrency || 0 });
      if (b.target === "decision") Object.assign(s.prepView["/v2/settings/decision"], { provider: p.provider, model: p.model });
      return OK({});
    },
    [MODEL_TEST]: () => OK(copy(s.testAnswer)),
    "/v2/models/presets/delete": (b) => { store.splice(store.findIndex((x) => x.id === b.id), 1); return OK({}); },
  });
  const box = () => s.f("ac2-presets");
  const cards = () => s.all(box()).filter((e) => e.className === "ac2-item");
  const roles = () => s.all(cards()[0]).filter((e) => e.tag === "button" && e.className === "ac2-sbtn" && s.text(e) !== "수정").map(s.text);
  const kindButton = (kind) => s.f("ac2-pre-kind").children.find((b) => b["data-kind"] === kind);
  const choose = (id, value) => { const select = s.f(id); select.value = value; return select.listeners.change(); };
  const flexNoticeShown = () => s.all(box()).some((e) => uiShown(e) && e.children.includes("이 제공자는 Flex 미지원"));
  return Object.assign(s, { store, secrets, box, cards, roles, kindButton, choose, flexNoticeShown });
}

test("2.0 typed presets: the picker shows one saved preset at a time and swaps its card and roles", async () => {
  const s = await typedPresetScreen([
    { id: "a", kind: "chat", name: "Day", provider: "openai", model: "gpt-x", origin: "https://api.openai.com", has_key: true, supported_targets: TYPED_TARGETS.chat },
    { id: "b", kind: "decision", name: "Judge", provider: "typesafe", model: "jev-1.13.0", origin: "https://api.typesafe.ai", has_key: false, supported_targets: TYPED_TARGETS.decision },
    { id: "c", kind: "embedding", name: "Vec", provider: "voyageai", model: "voyage-3", origin: "https://api.voyageai.com", has_key: true, supported_targets: TYPED_TARGETS.embedding },
  ]);
  await s.models();
  const pick = s.f("ac2-pre-select");
  assert.strictEqual(pick["aria-label"], "저장한 프리셋 선택");
  assert.deepStrictEqual(pick.children.map(s.text), ["[언어 모델] Day (gpt-x)", "[판정 모델] Judge (jev-1.13.0)", "[임베딩 모델] Vec (voyage-3)"]);
  assert.ok(pick.parent.children.some((e) => e.tag === "button" && s.text(e) === "+ 새 프리셋"), "the new-preset button sits beside the picker");
  assert.strictEqual(pick.value, "a");
  assert.strictEqual(s.cards().length, 1, "only the chosen preset is drawn");
  assert.match(s.text(s.cards()[0]), /Day/);
  assert.match(s.text(s.cards()[0]), /언어 모델/);
  assert.doesNotMatch(s.text(s.cards()[0]), /Judge|Vec/);
  assert.deepStrictEqual(s.roles(), ["평론가", "출판사", "전처리"]);
  await s.click("평론가");
  assert.ok(s.all(s.box()).some((e) => e.className.includes("ac2-confirm")));
  pick.value = "b";
  await pick.listeners.change();
  assert.ok(!s.all(s.box()).some((e) => e.className.includes("ac2-confirm")), "the confirmation for the previous preset goes");
  assert.strictEqual(s.cards().length, 1);
  assert.match(s.text(s.cards()[0]), /Judge.*판정 모델/);
  assert.deepStrictEqual(s.roles(), ["판정"]);
  pick.value = "c";
  await pick.listeners.change();
  assert.match(s.text(s.cards()[0]), /Vec.*임베딩 모델.*키 저장됨/);
  assert.deepStrictEqual(s.roles(), ["임베딩"]);
  pick.value = "b";
  await pick.listeners.change();
  await s.click("판정");
  await s.click("적용");
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/apply", body: { id: "b", target: "decision" } });
  assert.strictEqual(s.f("ac2-pre-select").value, "b", "the applied preset stays chosen");
  await s.click("삭제");
  await s.all(s.box()).find((e) => e.role === "group" && e.className.includes("ac2-confirm")).children.find((e) => e.tag === "button" && s.text(e) === "삭제").click();
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/delete", body: { id: "b" } });
  assert.strictEqual(s.f("ac2-pre-select").value, "a", "a deleted preset falls back to the first");
  assert.deepStrictEqual(s.f("ac2-pre-select").children.map((o) => o.value), ["a", "c"]);
});

test("2.0 typed presets: a decision preset uses the decision providers, hides reasoning and Flex, and applies only to 판정", async () => {
  const s = await typedPresetScreen();
  s.prepView["/v2/settings/decision"].providers = [
    // Go's DecisionProvider shape: key_optional, never needs_key
    { id: "ollama_cloud", label: "Ollama Cloud", default_url: "https://ollama.com", default_model: "clef:cloud", key_optional: false },
    { id: "typesafe", label: "TypeSafe Jev", default_url: "https://api.typesafe.ai", default_model: "jev-1.13.0", key_optional: false },
    { id: "subq", label: "SubQ", default_url: "https://subq.example/v1", default_model: "subq-judge", key_optional: false }];
  await s.models();
  await s.click("+ 새 프리셋");
  const panel = s.all(s.box()).find((e) => e.className === "ac2-panel ac2-editing");
  const order = s.text(panel);
  assert.ok(order.indexOf("모델 종류") < order.indexOf("이름") && order.indexOf("이름") < order.indexOf("제공자"), "the model kind comes first");
  assert.strictEqual(s.f("ac2-pre-kind").role, "group");
  assert.strictEqual(s.f("ac2-pre-kind")["aria-label"], "프리셋 모델 종류");
  assert.deepStrictEqual(s.f("ac2-pre-kind").children.map(s.text), ["언어 모델", "판정 모델", "임베딩 모델"]);
  await s.kindButton("decision").listeners.click();
  assert.deepStrictEqual(["chat", "decision", "embedding"].map((k) => s.kindButton(k)["aria-pressed"]), ["false", "true", "false"]);
  assert.match(s.text(panel), /판정 모델 역할에만 적용할 수 있어요/);
  assert.deepStrictEqual(s.f("ac2-pre-prov").children.map((o) => o.value), ["", "ollama_cloud", "typesafe", "subq"]);
  for (const [id, model] of [["ollama_cloud", "clef:cloud"], ["subq", "subq-judge"], ["typesafe", "jev-1.13.0"]]) {
    await s.choose("ac2-pre-prov", id);
    assert.strictEqual(s.f("ac2-pre-model").value, model, id + " fills its default model");
    assert.strictEqual(s.f("ac2-pre-url").value, "");
    const shown = s.text(s.box());
    assert.ok(shown.includes("API 키를 넣어 주세요."), id + " (key_optional false) asks for a key");
    assert.ok(!shown.includes("키가 필요 없으면 비워 두세요."), id + " never says the key may be left empty");
  }
  assert.strictEqual(s.f("ac2-pre-url").placeholder, "https://api.typesafe.ai");
  assert.ok(!uiShown(s.f("ac2-pre-reason")), "no reasoning for a decision model");
  assert.ok(!uiShown(s.f("ac2-pre-tier")) && !s.flexNoticeShown(), "no Flex for a decision model");
  assert.ok(!uiShown(s.f("ac2-pre-host-hmode")));
  assert.ok(uiShown(s.f("ac2-pre-model")) && uiShown(s.f("ac2-pre-key")));
  s.f("ac2-pre-name").value = "Judge";
  s.f("ac2-pre-key").value = "judge-private-key";
  await s.click("프리셋 저장");
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets", body: { kind: "decision", name: "Judge", provider: "typesafe", model: "jev-1.13.0", url: "", reasoning: "", options: {}, key: "judge-private-key" } });
  assert.ok(!s.calls.some((c) => c.url.startsWith("/v2/settings/capabilities?")), "a decision preset reads no chat capabilities");
  assert.strictEqual(s.f("ac2-pre-select").value, "n1", "the new preset is shown");
  assert.match(s.text(s.cards()[0]), /Judge.*판정 모델.*키 저장됨/);
  assert.deepStrictEqual(s.roles(), ["판정"]);
  await s.click("판정");
  await s.click("적용");
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/apply", body: { id: "n1", target: "decision" } });
  assert.doesNotMatch(s.text(s.body), /judge-private-key/);
});

test("2.0 typed presets: an embedding preset uses suggestions and a JSON key, applies only to 임베딩, and keeps unsaved critic and publisher drafts", async () => {
  const s = await typedPresetScreen();
  Object.assign(s.view, { host_provider: { id: "risuai_host", label: "Host" }, host_modes: ["otherAx", "model"] });
  s.view.embed_providers = [
    { id: "voyageai", label: "Voyage", default_url: "https://api.voyageai.com/v1", default_model: "voyage-3", needs_key: true },
    { id: "ollama", label: "Ollama", default_url: "http://127.0.0.1:11434", default_model: "bge-m3" },
    { id: "vertex", label: "Vertex", default_url: "https://aiplatform.googleapis.com", default_model: "text-embedding-005", needs_key: true }];
  s.view.embedding.suggestions = { voyageai: ["voyage-3", "voyage-3-lite"], vertex: ["text-embedding-005", "gemini-embedding-001"] };
  await s.models();
  s.f("ac2-model").value = "critic draft";
  s.f("ac2-guide-chars").value = "4350";
  s.f("ac2-concurrency").value = "serial";
  await s.click("+ 새 프리셋");
  assert.ok(s.f("ac2-pre-prov").children.some((o) => o.value === "risuai_host"), "a language model may use the host relay");
  await s.kindButton("embedding").listeners.click();
  assert.match(s.text(s.box()), /임베딩 역할에만 적용할 수 있어요/);
  assert.deepStrictEqual(s.f("ac2-pre-prov").children.map((o) => o.value), ["", "voyageai", "ollama", "vertex"], "no host relay for embedding");
  await s.choose("ac2-pre-prov", "voyageai");
  const pick = s.f("ac2-pre-emodelpick");
  assert.strictEqual(pick["aria-label"], "프리셋 임베딩 모델 선택");
  assert.ok(uiShown(pick));
  assert.deepStrictEqual(pick.children.map(s.text), ["voyage-3", "voyage-3-lite", "직접 입력"]);
  assert.strictEqual(pick.value, "voyage-3");
  assert.ok(!uiShown(s.f("ac2-pre-model")), "a known model needs no typing");
  pick.value = "voyage-3-lite";
  pick.listeners.change();
  assert.strictEqual(s.f("ac2-pre-model").value, "voyage-3-lite");
  pick.value = "\u0000own";
  pick.listeners.change();
  assert.ok(uiShown(s.f("ac2-pre-model")), "직접 입력 opens the text field");
  assert.ok(!uiShown(s.f("ac2-pre-reason")) && !uiShown(s.f("ac2-pre-tier")) && !s.flexNoticeShown() && !uiShown(s.f("ac2-pre-host-hmode")));
  s.f("ac2-pre-key").value = "voyage-private-key";
  await s.choose("ac2-pre-prov", "ollama");
  assert.strictEqual(s.f("ac2-pre-key").value, "", "a key typed for another provider is dropped");
  assert.strictEqual(s.f("ac2-pre-model").value, "bge-m3");
  assert.ok(!uiShown(s.f("ac2-pre-emodelpick")) && uiShown(s.f("ac2-pre-model")), "no suggestions, the text field");
  assert.match(s.text(s.box()), /키가 필요 없으면 비워 두세요/);
  await s.choose("ac2-pre-prov", "vertex");
  assert.ok(!uiShown(s.f("ac2-pre-key")) && uiShown(s.f("ac2-pre-keyjson")), "Vertex takes a service account JSON");
  assert.strictEqual(s.f("ac2-pre-model").value, "text-embedding-005");
  s.f("ac2-pre-keyjson").value = "{\"type\":\"service_account\",\"private_key\":\"vertex-private\"}";
  s.f("ac2-pre-name").value = "Vec";
  await s.click("프리셋 저장");
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets", body: { kind: "embedding", name: "Vec", provider: "vertex", model: "text-embedding-005", url: "", reasoning: "", options: {}, concurrency: 0,
    key: "{\"type\":\"service_account\",\"private_key\":\"vertex-private\"}" } });
  assert.ok(!s.calls.some((c) => c.url.startsWith("/v2/settings/capabilities?")), "an embedding preset reads no chat capabilities");
  assert.match(s.text(s.cards()[0]), /Vec.*임베딩 모델.*키 저장됨/);
  assert.deepStrictEqual(s.roles(), ["임베딩"]);
  assert.strictEqual(s.f("ac2-model").value, "critic draft");
  await s.click("임베딩");
  assert.match(s.text(s.box()), /새 모델 기준으로 벡터를 다시 만들어요/);
  await s.click("적용");
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/apply", body: { id: "n1", target: "embedding" } });
  assert.strictEqual(s.f("ac2-eprov").value, "vertex", "the embedding form shows the applied preset");
  assert.strictEqual(s.f("ac2-emodel").value, "text-embedding-005");
  assert.strictEqual(s.f("ac2-model").value, "critic draft", "the unsaved critic draft stays");
  assert.strictEqual(s.f("ac2-guide-chars").value, "4350", "the unsaved publisher draft stays");
  assert.strictEqual(s.f("ac2-concurrency").value, "serial");
  assert.strictEqual(s.f("ac2-pre-select").value, "n1");
  assert.match(s.text(s.body), /‘Vec’ 프리셋을 임베딩 연결에 적용했어요/);
  // an embedding edit made while the apply runs is kept, and told
  s.duringApply = () => { s.f("ac2-emodel").value = "embedding draft"; };
  await s.click("임베딩");
  await s.click("적용");
  assert.strictEqual(s.f("ac2-emodel").value, "embedding draft");
  assert.match(s.text(s.body), /새로 바꾼 값은 아직 저장하지 않았어요/);
  assert.doesNotMatch(s.text(s.body), /vertex-private/);
});

test("2.0 typed presets: switching the model kind drops typed keys at once", async () => {
  const s = await typedPresetScreen([{ id: "a", kind: "chat", name: "Day", provider: "openai", model: "gpt-x", url: "", origin: "", has_key: true, supported_targets: TYPED_TARGETS.chat }]);
  await s.models();
  await s.click("+ 새 프리셋");
  await s.choose("ac2-pre-prov", "openai");
  s.f("ac2-pre-key").value = "chat-private-key";
  s.f("ac2-pre-keyjson").value = "{\"private_key\":\"chat-json\"}";
  await s.kindButton("decision").listeners.click();
  assert.strictEqual(s.f("ac2-pre-key").value, "");
  assert.strictEqual(s.f("ac2-pre-keyjson").value, "");
  assert.strictEqual(s.f("ac2-pre-prov").value, "", "the provider is chosen again for the new kind");
  assert.strictEqual(s.f("ac2-pre-model").value, "");
  s.f("ac2-pre-key").value = "decision-private-key";
  await s.kindButton("embedding").listeners.click();
  assert.strictEqual(s.f("ac2-pre-key").value, "");
  await s.kindButton("chat").listeners.click();
  assert.strictEqual(s.f("ac2-pre-key").value, "");
  assert.strictEqual(s.f("ac2-pre-kind").children.find((b) => s.text(b) === "언어 모델")["aria-pressed"], "true");
  // editing a preset with a saved key: the clear-key choice goes with the kind
  await s.click("수정");
  assert.strictEqual(s.f("ac2-pre-prov").value, "openai");
  assert.ok(uiShown(s.f("ac2-pre-clear")), "the saved key can be cleared");
  s.f("ac2-pre-clear").checked = true;
  await s.kindButton("decision").listeners.click();
  assert.strictEqual(s.f("ac2-pre-clear").checked, false);
  await s.choose("ac2-pre-prov", "typesafe");
  assert.strictEqual(s.f("ac2-pre-model").value, "jev-1.13.0");
  await s.click("프리셋 저장");
  const { body } = s.posts.at(-1);
  assert.deepStrictEqual(body, { id: "a", kind: "decision", name: "Day", provider: "typesafe", model: "jev-1.13.0", url: "", reasoning: "", options: {} });
  assert.match(s.text(s.cards()[0]), /판정 모델/);
  assert.doesNotMatch(s.text(s.body), /private-key|chat-json/);
});

test("2.0 R1 P1-02: a chat preset's custom gateway address goes with every provider change", async () => {
  const gateway = "https://gateway.example/v1";
  const s = await typedPresetScreen([{ id: "a", kind: "chat", name: "Gate", provider: "openai", model: "gpt-x", url: gateway,
    origin: new URL(gateway).origin, has_key: true, supported_targets: TYPED_TARGETS.chat }]);
  await s.models();
  await s.click("수정");
  assert.strictEqual(s.f("ac2-pre-url").value, gateway);
  s.f("ac2-pre-key").value = "gateway-private-key";
  await s.choose("ac2-pre-prov", "gemini");
  assert.strictEqual(s.f("ac2-pre-url").value, "", "another chat provider never keeps the gateway address");
  assert.strictEqual(s.f("ac2-pre-key").value, "");
  await s.choose("ac2-pre-prov", "openai");
  assert.strictEqual(s.f("ac2-pre-url").value, gateway, "back to the saved provider: its address returns");
  assert.strictEqual(s.f("ac2-pre-model").value, "gpt-x");
  assert.strictEqual(s.f("ac2-pre-key").value, "", "typed keys stay dropped");
  await s.choose("ac2-pre-prov", "claude");
  await s.click("프리셋 저장");
  const { body } = s.posts.at(-1);
  assert.strictEqual(body.provider, "claude");
  assert.strictEqual(body.url, "", "the gateway address is not sent for another provider");
  assert.ok(!Object.hasOwn(body, "key"));
  // a new chat preset: an address typed for one provider goes with it too
  await s.click("+ 새 프리셋");
  await s.choose("ac2-pre-prov", "openai");
  s.f("ac2-pre-url").value = "https://typed.example/v1";
  await s.choose("ac2-pre-prov", "custom");
  assert.strictEqual(s.f("ac2-pre-url").value, "");
  assert.doesNotMatch(s.text(s.body), /gateway-private-key/);
});

test("2.0 R1 P1-03: 평론가/임베딩 저장 waits for a preset apply under way and never posts beside it", async () => {
  let s = null, release = null;
  s = await u5Screen({
    "/v2/models/presets": () => OK({ vault: [], presets: [{ id: "a", kind: "chat", name: "Day", provider: "openai", model: "preset-model", origin: "", has_key: false, supported_targets: ["critic"] }] }),
    "/v2/models/presets/apply": () => new Promise((resolve) => { release = () => { Object.assign(s.view.critic, { provider: "openai", model: "preset-model" }); resolve(OK({})); }; }),
  });
  const modelPosts = () => s.posts.filter((p) => p.url === "/v2/settings/models");
  await s.models();
  await s.click("평론가");
  const applying = s.click("적용");
  await afterTasks();
  assert.ok(release, "the apply is under way");
  await s.click("평론가/임베딩 저장");
  assert.strictEqual(modelPosts().length, 0, "no model save is sent while the apply runs");
  assert.match(s.text(s.body), /다른 작업을 처리하는 중이에요/);
  release(); await applying;
  assert.strictEqual(s.f("ac2-model").value, "preset-model", "the applied preset is shown, not written over");
  // R2 P1 #1: a save waiting on its capability read already holds the write,
  // so an apply cannot start (and finish) meanwhile and then be written over
  release = null;
  const applyPosts = () => s.posts.filter((p) => p.url === "/v2/models/presets/apply");
  const appliesBefore = applyPosts().length;
  const releaseCaps = s.holdCapabilities();
  s.f("ac2-model").value = "draft-two";
  s.f("ac2-model").listeners.input();
  const saving = s.click("평론가/임베딩 저장");
  await afterTasks();
  await s.click("평론가");
  assert.ok(!s.all(s.body).some((e) => e.tag === "button" && s.text(e) === "적용"), "no apply confirmation opens while the save holds the write");
  assert.match(s.text(s.body), /다른 작업을 처리하는 중이에요/);
  assert.strictEqual(release, null, "no apply is sent");
  assert.strictEqual(applyPosts().length, appliesBefore);
  releaseCaps(); await saving;
  assert.strictEqual(modelPosts().length, 1, "the waiting save goes once its capability read ends");
  assert.strictEqual(modelPosts()[0].body.critic.model, "draft-two");
  assert.strictEqual(s.f("ac2-model").value, "draft-two");
  // the apply runs after the save and its result is what stays shown
  await s.click("평론가");
  const applying2 = s.click("적용");
  await afterTasks();
  assert.ok(release, "the apply goes after the save");
  release(); await applying2;
  assert.strictEqual(s.f("ac2-model").value, "preset-model", "the applied preset is not written over by the earlier save");
  assert.strictEqual(s.view.critic.model, "preset-model");
  assert.strictEqual(modelPosts().length, 1, "the earlier save sent nothing more");
});

test("2.0 R2 P1 #2: a preset save waiting on its capability read blocks 삭제 and keeps its provider", async () => {
  const s = await typedPresetScreen([{ id: "a", kind: "chat", name: "Day", provider: "openai", model: "gpt-x", url: "", origin: "", has_key: false, supported_targets: TYPED_TARGETS.chat }]);
  await s.models();
  await s.click("수정");
  s.f("ac2-pre-name").value = "Dusk";
  const presetPosts = () => s.posts.filter((p) => p.url === "/v2/models/presets");
  const deletePosts = () => s.posts.filter((p) => p.url === "/v2/models/presets/delete");
  const boxButton = (label) => s.all(s.box()).find((e) => e.tag === "button" && s.text(e) === label);
  const releaseCaps = s.holdCapabilities();
  s.f("ac2-pre-model").value = "gpt-y";
  const saving = boxButton("프리셋 저장").listeners.click();
  await afterTasks();
  // 삭제 is refused while the save holds the write: the preset cannot be
  // deleted and then upserted back by the save
  await boxButton("삭제").listeners.click();
  assert.ok(!s.all(s.box()).some((e) => e.role === "group" && e.className.includes("ac2-confirm")), "no delete confirmation opens");
  assert.match(s.text(s.box()), /다른 작업을 처리하는 중이에요/);
  // the provider snaps back to the one the save sends
  await s.choose("ac2-pre-prov", "claude");
  assert.strictEqual(s.f("ac2-pre-prov").value, "openai", "the provider returns to the one being saved");
  assert.strictEqual(s.f("ac2-pre-model").value, "gpt-y", "the provider change did not touch the form");
  assert.strictEqual(presetPosts().length, 0);
  releaseCaps(); await saving;
  assert.strictEqual(deletePosts().length, 0, "nothing was deleted");
  assert.strictEqual(presetPosts().length, 1);
  assert.deepStrictEqual(presetPosts()[0].body, { id: "a", kind: "chat", name: "Dusk", provider: "openai", model: "gpt-y", url: "", reasoning: "",
    options: { service_tier: "", flex_fallback_standard: true, allow_plugins: false }, concurrency: 0 });
  assert.deepStrictEqual(s.store.map((p) => [p.id, p.name, p.provider, p.model]), [["a", "Dusk", "openai", "gpt-y"]]);
  // after the save the provider can be changed again
  await s.click("수정");
  await s.choose("ac2-pre-prov", "claude");
  assert.strictEqual(s.f("ac2-pre-prov").value, "claude");
});

test("2.0 R2 P2 #1: a second 프리셋 저장 click while the catalog reloads after a save creates no second preset", async () => {
  const s = await typedPresetScreen([]);
  await s.models();
  await s.click("+ 새 프리셋");
  s.f("ac2-pre-name").value = "Fresh";
  await s.choose("ac2-pre-prov", "openai");
  s.f("ac2-pre-model").value = "gpt-fresh";
  const presetPosts = () => s.posts.filter((p) => p.url === "/v2/models/presets");
  const boxButton = (label) => s.all(s.box()).find((e) => e.tag === "button" && s.text(e) === label);
  const saveButton = boxButton("프리셋 저장");
  const releaseReload = s.hold("/v2/settings"); // the catalog read after the save waits
  const saving = saveButton.listeners.click();
  await afterTasks();
  assert.strictEqual(presetPosts().length, 1, "the save was sent");
  assert.strictEqual(s.store.length, 1);
  await saveButton.listeners.click();
  assert.match(s.text(s.box()), /앞의 저장이 끝난 뒤 다시 눌러 주세요/);
  assert.strictEqual(presetPosts().length, 1, "no second preset is sent while the reload runs");
  releaseReload(); await saving;
  assert.strictEqual(presetPosts().length, 1);
  assert.strictEqual(s.store.length, 1, "one preset was created");
  assert.deepStrictEqual(s.f("ac2-pre-select").children.map((o) => o.value), [s.store[0].id]);
  assert.match(s.text(s.body), /‘Fresh’ 프리셋을 저장했어요/);
});

test("2.0 R2 P2-4: 출판사 설정 저장 waits for a preset apply under way and never posts beside it", async () => {
  let s = null, release = null;
  s = await u5Screen({
    "/v2/models/presets": () => OK({ vault: [], presets: [{ id: "a", kind: "chat", name: "Pub", provider: "openai", model: "preset-pub", origin: "", has_key: false, supported_targets: ["narrative"] }] }),
    "/v2/models/presets/apply": () => new Promise((resolve) => { release = () => {
      Object.assign(s.prepView["/v2/settings/narrative"], { ai_own: true, ai: { provider: "openai", model: "preset-pub", key_set: false } }); resolve(OK({}));
    }; }),
  });
  const narrativePosts = () => s.posts.filter((p) => p.url === "/v2/settings/narrative");
  await s.models();
  await s.click("출판사");
  const applying = s.click("적용");
  await afterTasks();
  assert.ok(release, "the apply is under way");
  assert.doesNotMatch(s.text(s.body), /다른 작업을 처리하는 중이에요/);
  await s.click("출판사 설정 저장");
  assert.strictEqual(narrativePosts().length, 0, "no publisher save is sent while the apply runs");
  assert.match(s.text(s.body), /다른 작업을 처리하는 중이에요/);
  release(); await applying;
  assert.strictEqual(s.prepView["/v2/settings/narrative"].ai.model, "preset-pub", "the applied publisher is not written over");
  await s.click("출판사 설정 저장");
  assert.strictEqual(narrativePosts().length, 1, "after the apply the publisher save goes");
  assert.strictEqual(narrativePosts()[0].body.ai.model, "preset-pub", "it sends the applied connection shown again");
});

test("2.0 R1 P2-07: a preset save waiting on its capability read cannot be closed, change kind, or be sent twice", async () => {
  const s = await typedPresetScreen([{ id: "a", kind: "chat", name: "Day", provider: "openai", model: "gpt-x", url: "", origin: "", has_key: false, supported_targets: TYPED_TARGETS.chat }]);
  await s.models();
  await s.click("수정");
  s.f("ac2-pre-name").value = "Dusk";
  const presetPosts = () => s.posts.filter((p) => p.url === "/v2/models/presets");
  const boxButton = (label) => s.all(s.box()).find((e) => e.tag === "button" && s.text(e) === label);
  const releaseCaps = s.holdCapabilities();
  s.f("ac2-pre-model").value = "gpt-y";
  const saving = boxButton("프리셋 저장").listeners.click();
  await afterTasks();
  await boxButton("취소").listeners.click();
  assert.ok(s.f("ac2-pre-name"), "the editor stays open while its save runs");
  assert.match(s.text(s.box()), /저장이 끝난 뒤 닫을 수 있어요/);
  await s.kindButton("decision").listeners.click();
  assert.strictEqual(s.kindButton("chat")["aria-pressed"], "true", "the kind stays while its save runs");
  assert.strictEqual(s.kindButton("decision")["aria-pressed"], "false");
  assert.strictEqual(s.f("ac2-pre-prov").value, "openai");
  await boxButton("프리셋 저장").listeners.click();
  assert.match(s.text(s.box()), /앞의 저장이 끝난 뒤 다시 눌러 주세요/);
  await s.click("+ 새 프리셋");
  assert.strictEqual(s.f("ac2-pre-name").value, "Dusk", "another editor does not open over the running save");
  assert.strictEqual(presetPosts().length, 0);
  releaseCaps(); await saving;
  assert.strictEqual(presetPosts().length, 1);
  assert.deepStrictEqual(presetPosts()[0].body, { id: "a", kind: "chat", name: "Dusk", provider: "openai", model: "gpt-y", url: "", reasoning: "",
    options: { service_tier: "", flex_fallback_standard: true, allow_plugins: false }, concurrency: 0 });
});

test("2.0 R1 P2-08: the picker closes an editor of another preset, holds during a save, and a deletion leaves no stale choice", async () => {
  const s = await typedPresetScreen([
    { id: "a", kind: "chat", name: "Day", provider: "openai", model: "gpt-a", url: "", origin: "", has_key: false, supported_targets: TYPED_TARGETS.chat },
    { id: "b", kind: "chat", name: "Night", provider: "openai", model: "gpt-b", url: "", origin: "", has_key: false, supported_targets: TYPED_TARGETS.chat },
    { id: "c", kind: "chat", name: "Noon", provider: "openai", model: "gpt-c", url: "", origin: "", has_key: false, supported_targets: TYPED_TARGETS.chat }]);
  await s.models();
  await s.click("수정");
  assert.strictEqual(s.f("ac2-pre-name").value, "Day");
  s.f("ac2-pre-select").value = "b";
  await s.f("ac2-pre-select").listeners.change();
  assert.strictEqual(s.f("ac2-pre-name"), undefined, "the editor of the preset no longer shown closes");
  assert.match(s.text(s.cards()[0]), /Night/);
  await s.click("수정");
  assert.strictEqual(s.f("ac2-pre-name").value, "Night");
  s.f("ac2-pre-model").value = "gpt-b2";
  const releaseCaps = s.holdCapabilities();
  const saving = s.click("프리셋 저장");
  await afterTasks();
  s.f("ac2-pre-select").value = "a";
  await s.f("ac2-pre-select").listeners.change();
  assert.strictEqual(s.f("ac2-pre-select").value, "b", "the picker stays on the preset being saved");
  assert.match(s.text(s.cards()[0]), /Night/);
  assert.strictEqual(s.f("ac2-pre-name").value, "Night", "the editor stays with its save");
  releaseCaps(); await saving;
  assert.strictEqual(s.posts.at(-1).body.id, "b");
  assert.strictEqual(s.posts.at(-1).body.model, "gpt-b2");
  // deleting the chosen preset clears the choice: a preset that comes back
  // under the same id is not chosen by a later reload
  s.f("ac2-pre-select").value = "c";
  await s.f("ac2-pre-select").listeners.change();
  await s.click("삭제");
  const confirmDelete = () => s.all(s.box()).find((e) => e.role === "group" && e.className.includes("ac2-confirm")).children.find((e) => e.tag === "button" && s.text(e) === "삭제").click();
  await confirmDelete();
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/delete", body: { id: "c" } });
  assert.strictEqual(s.f("ac2-pre-select").value, "a");
  s.store.push({ id: "c", kind: "chat", name: "Noon", provider: "openai", model: "gpt-c", url: "", origin: "", has_key: false, supported_targets: TYPED_TARGETS.chat });
  await s.click("삭제");
  await confirmDelete();
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/delete", body: { id: "a" } });
  assert.strictEqual(s.f("ac2-pre-select").value, "b", "the first preset is shown, not the stale deleted choice");
});

test("2.0 R1 P2-3: a saved legacy Ollama decision preset can tell and clear its key when Ollama is no longer offered", async () => {
  const s = await typedPresetScreen([{ id: "o", kind: "decision", name: "Local", provider: "ollama", model: "clef:cloud", url: "",
    origin: "http://127.0.0.1:11434", has_key: true, supported_targets: TYPED_TARGETS.decision }]);
  s.secrets.o = "saved";
  s.prepView["/v2/settings/decision"].providers = [{ id: "typesafe", label: "TypeSafe Jev", default_url: "https://api.typesafe.ai", default_model: "jev-1.13.0" }];
  await s.models();
  await s.click("수정");
  assert.strictEqual(s.f("ac2-pre-prov").value, "ollama", "the legacy provider stays choosable");
  assert.ok(uiShown(s.f("ac2-pre-clear")), "저장된 키 지우기 is offered");
  assert.match(s.text(s.box()), /키 저장됨, 바꿀 때만 새로 넣으세요/);
  s.f("ac2-pre-clear").checked = true;
  await s.click("프리셋 저장");
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets", body: { id: "o", kind: "decision", name: "Local", provider: "ollama", model: "clef:cloud", url: "", reasoning: "", options: {}, clear_key: true } });
  assert.strictEqual(s.secrets.o, undefined);
});

test("2.0 R1 P2-09: an explicit empty supported_targets shows no apply button, and policy.preset_kinds sets the offered kinds", async () => {
  const s = await typedPresetScreen([{ id: "z", kind: "chat", name: "Nowhere", provider: "openai", model: "m", url: "", origin: "", has_key: false, supported_targets: [] }]);
  s.policyOverrides.preset_kinds = ["decision", "embedding", "invented"];
  await s.models();
  assert.deepStrictEqual(s.roles(), [],"Go's empty list wins over policy.preset_targets");
  await s.click("+ 새 프리셋");
  assert.deepStrictEqual(s.f("ac2-pre-kind").children.map(s.text), ["판정 모델", "임베딩 모델"]);
  assert.strictEqual(s.kindButton("decision")["aria-pressed"], "true", "a new preset starts as the first offered kind");
  assert.deepStrictEqual(s.f("ac2-pre-prov").children.map((o) => o.value), ["", "ollama", "typesafe"]);
  await s.click("수정");
  assert.deepStrictEqual(s.f("ac2-pre-kind").children.map(s.text), ["언어 모델", "판정 모델", "임베딩 모델"], "a preset of a kind no longer offered keeps its own");
  assert.strictEqual(s.kindButton("chat")["aria-pressed"], "true");
  // no usable kind told: all of them
  const all = await typedPresetScreen();
  all.policyOverrides.preset_kinds = ["invented"];
  await all.models();
  await all.click("+ 새 프리셋");
  assert.deepStrictEqual(all.f("ac2-pre-kind").children.map(all.text), ["언어 모델", "판정 모델", "임베딩 모델"]);
});

test("1.10 embedding draft key stays on its effective origin", async () => {
  const s = await u5Screen();
  s.view.embed_providers = [{ id: "voyageai", label: "Voyage", default_url: "https://example.test/v1" }];
  await s.models();
  const key = s.f("ac2-ekey"), url = s.f("ac2-eurl");
  key.value = "draft-for-a";
  url.value = "https://example.test/other";
  url.listeners.input();
  assert.strictEqual(key.value, "draft-for-a");
  url.value = "https://other.test/v1";
  url.listeners.input();
  assert.strictEqual(key.value, "");
  await s.click("평론가/임베딩 저장");
  assert.deepStrictEqual(s.posts.at(-1).body.embedding, { provider: "voyageai", model: "fake", url: "https://other.test/v1", concurrency: 0 });
});

test("2.1 lanes: the critic and the embedding each save a number of their own, empty is automatic, and any other value is refused before a save", async () => {
  const s = await u5Screen();
  Object.assign(s.view.critic, { concurrency: 0, effective_concurrency: 1 });
  Object.assign(s.view.embedding, { concurrency: 6, effective_concurrency: 6 });
  s.view.host_provider = { id: "risuai_host", label: "Host" };
  await s.models();
  const critic = () => s.f("ac2-critic-lanes"), embed = () => s.f("ac2-embed-lanes");
  assert.deepStrictEqual([critic().value, critic().placeholder], ["", "자동 (현재 1개)"]);
  assert.deepStrictEqual([embed().value, embed().placeholder], ["6", "자동 (현재 6개)"]);
  for (const input of [critic(), embed()]) assert.deepStrictEqual([input.type, input.min, input.max, input.step], ["number", "1", "64", "1"]);
  const shown = s.text(s.body);
  assert.ok(shown.includes("동시 요청 수 (비우면 자동)") && shown.includes("Ollama 병렬 수에 맞춰 직접 정할 수 있어요 (1~64).") && shown.includes("실시간 기억 검색은 항상 백그라운드 인덱싱보다 먼저 처리돼요."));
  const refused = async (why) => {
    const before = s.posts.length;
    await s.click("평론가/임베딩 저장");
    assert.strictEqual(s.posts.length, before, why + " is not sent");
    assert.match(s.text(s.body), /동시 요청 수는 비워 두거나 1에서 64 사이 정수로 넣어 주세요/, why);
  };
  for (const bad of ["0", "99", "65", "-1", "2.5", "abc"]) {
    critic().value = bad;
    await refused("critic " + bad);
    critic().value = "";
    embed().value = bad;
    await refused("embedding " + bad);
    embed().value = "6";
  }
  // a browser's number field shows text it cannot read as empty
  critic().validity = { badInput: true };
  await refused("unreadable text");
  critic().validity = { badInput: false };
  critic().value = "2"; embed().value = "64";
  await s.click("평론가/임베딩 저장");
  assert.strictEqual(s.posts.at(-1).body.critic.concurrency, 2);
  assert.strictEqual(s.posts.at(-1).body.embedding.concurrency, 64);
  assert.strictEqual(critic().value, "2", "the saved number is shown again");
  critic().value = ""; embed().value = "";
  await s.click("평론가/임베딩 저장");
  assert.strictEqual(s.posts.at(-1).body.critic.concurrency, 0);
  assert.strictEqual(s.posts.at(-1).body.embedding.concurrency, 0);
  // the host relay has no lanes: the field goes, its value neither blocks nor is sent
  critic().value = "99";
  s.f("ac2-cprov").value = "risuai_host";
  await s.f("ac2-cprov").listeners.change();
  assert.ok(!uiShown(critic()));
  critic().value = "99";
  await s.click("평론가/임베딩 저장");
  assert.strictEqual(s.posts.at(-1).body.critic.provider, "risuai_host");
  assert.ok(!Object.hasOwn(s.posts.at(-1).body.critic, "concurrency"), "the saved number is left as it is");
});

test("2.1 lanes: another provider starts automatic, and going back shows the saved number", async () => {
  const s = await u5Screen();
  s.view.critic.concurrency = 8;
  await s.models();
  const prov = s.f("ac2-cprov"), lanes = s.f("ac2-critic-lanes");
  assert.strictEqual(lanes.value, "8");
  prov.value = "custom"; await prov.listeners.change();
  assert.strictEqual(lanes.value, "");
  prov.value = "openai"; await prov.listeners.change();
  assert.strictEqual(lanes.value, "8");
});

test("2.1 lanes: a preset carries its number to the role it is applied to, and an unsaved number of the other role stays", async () => {
  const s = await typedPresetScreen();
  s.view.embed_providers = [{ id: "voyageai", label: "Voyage", default_url: "https://api.voyageai.com/v1", default_model: "voyage-3" }];
  await s.models();
  await s.click("+ 새 프리셋");
  assert.ok(!uiShown(s.f("ac2-pre-lanes")), "no field before a provider is chosen");
  s.f("ac2-pre-name").value = "Fast";
  await s.choose("ac2-pre-prov", "openai");
  s.f("ac2-pre-model").value = "gpt-x";
  assert.ok(uiShown(s.f("ac2-pre-lanes")));
  for (const bad of ["0", "99", "abc"]) {
    s.f("ac2-pre-lanes").value = bad;
    const before = s.posts.length;
    await s.click("프리셋 저장");
    assert.strictEqual(s.posts.length, before, bad + " is not sent");
    assert.match(s.text(s.box()), /동시 요청 수는 비워 두거나 1에서 64 사이 정수로 넣어 주세요/);
  }
  s.f("ac2-pre-lanes").value = "6";
  await s.click("프리셋 저장");
  assert.strictEqual(s.posts.at(-1).body.concurrency, 6);
  assert.match(s.text(s.cards()[0]), /동시 6개/);
  // the saved number returns with its own kind; a decision model has none
  await s.click("수정");
  assert.strictEqual(s.f("ac2-pre-lanes").value, "6");
  await s.kindButton("decision").listeners.click();
  await s.choose("ac2-pre-prov", "typesafe");
  assert.ok(!uiShown(s.f("ac2-pre-lanes")));
  await s.kindButton("chat").listeners.click();
  assert.strictEqual(s.f("ac2-pre-lanes").value, "6");
  await s.click("취소");
  s.f("ac2-embed-lanes").value = "3"; // not saved yet
  await s.click("평론가");
  assert.match(s.text(s.box()), /동시 요청 수도 6개로 바뀌어요/);
  await s.click("적용");
  assert.deepStrictEqual(s.posts.at(-1), { url: "/v2/models/presets/apply", body: { id: "n1", target: "critic" } });
  assert.strictEqual(s.f("ac2-critic-lanes").value, "6");
  assert.strictEqual(s.f("ac2-embed-lanes").value, "3", "the unsaved embedding number stays");
  // an embedding preset without a number makes the embedding automatic
  await s.click("+ 새 프리셋");
  await s.kindButton("embedding").listeners.click();
  s.f("ac2-pre-name").value = "Vec";
  await s.choose("ac2-pre-prov", "voyageai");
  await s.click("프리셋 저장");
  assert.strictEqual(s.posts.at(-1).body.concurrency, 0);
  assert.doesNotMatch(s.text(s.cards()[0]), /동시 \d/);
  s.f("ac2-critic-lanes").value = "5"; // not saved yet
  await s.click("임베딩");
  assert.match(s.text(s.box()), /동시 요청 수도 자동으로 바뀌어요/);
  await s.click("적용");
  assert.strictEqual(s.f("ac2-embed-lanes").value, "");
  assert.strictEqual(s.f("ac2-critic-lanes").value, "5", "the unsaved critic number stays");
});

test("2.0.x backend: no lane number is asked for or sent, the screen says why, and everything else is saved", async () => {
  const s = await typedPresetScreen([{ id: "a", kind: "chat", name: "Day", provider: "openai", model: "gpt-x", supported_targets: TYPED_TARGETS.chat }]);
  delete s.view.critic.effective_concurrency; delete s.view.embedding.effective_concurrency;
  await s.models();
  const notes = (root) => s.all(root).filter((e) => uiShown(e) && e.children.includes("동시 요청 수 지정은 백엔드를 " + SRC.match(/const PLUGIN_VERSION = "([^"]+)"/)[1] + " 이상으로 업데이트하면 쓸 수 있어요."));
  assert.ok(!uiShown(s.f("ac2-critic-lanes")) && !uiShown(s.f("ac2-embed-lanes")));
  assert.strictEqual(notes(s.body).length, 1, "said once");
  // a hidden value neither blocks the save nor is sent
  s.f("ac2-critic-lanes").value = "99"; s.f("ac2-embed-lanes").value = "abc";
  s.f("ac2-model").value = "changed"; s.f("ac2-retries").value = "5";
  await s.click("평론가/임베딩 저장");
  const saved = s.posts.at(-1);
  assert.strictEqual(saved.url, "/v2/settings/models");
  assert.deepStrictEqual([saved.body.critic.model, saved.body.critic.retries, saved.body.embedding.model], ["changed", 5, "fake"]);
  assert.ok(!Object.hasOwn(saved.body.critic, "concurrency") && !Object.hasOwn(saved.body.embedding, "concurrency"));
  assert.match(s.text(s.body), /평론가\/임베딩 설정을 저장했어요/);
  // the preset editor
  await s.click("+ 새 프리셋");
  assert.strictEqual(notes(s.box()).length, 0, "nothing said before a provider is chosen");
  s.f("ac2-pre-name").value = "Fast";
  await s.choose("ac2-pre-prov", "openai");
  s.f("ac2-pre-model").value = "gpt-x";
  assert.ok(!uiShown(s.f("ac2-pre-lanes")));
  assert.strictEqual(notes(s.box()).length, 1);
  s.f("ac2-pre-lanes").value = "99";
  await s.click("프리셋 저장");
  assert.strictEqual(s.posts.at(-1).url, "/v2/models/presets");
  assert.strictEqual(s.posts.at(-1).body.name, "Fast");
  assert.ok(!Object.hasOwn(s.posts.at(-1).body, "concurrency"));
  // applying a preset does not claim to change the number
  await s.click("평론가");
  assert.match(s.text(s.box()), /연결에 적용할까요/);
  assert.doesNotMatch(s.text(s.box()), /동시 요청 수도/);
});

test("1.10 Flex follows backend capability across critic, publisher, preprocess and preset controls", async () => {
  const support = { openai: "openai", gemini: "gemini", vertex: "vertex", copilot: "", claude: "", ollama: "", risuai_host: "" };
  const host_provider = { id: "risuai_host", label: "Host" };
  const providers = Object.keys(support).filter((id) => id !== host_provider.id).map((id) => ({ id, label: id }));
  const advertised = { providers, host_provider, service_tier_support: support, service_tier_providers: Object.keys(support) };
  const s = await u5Screen({ "/v2/models/presets": () => OK({ presets: [] }) });
  Object.assign(s.view, advertised);
  Object.assign(s.prepView["/v2/settings/narrative"], advertised);
  Object.assign(s.prepView["/v2/settings/preprocess"], advertised, { mode: "ai_jev", ai_own: true });
  const verify = (providerID, tierID) => {
    const pick = s.f(providerID), tier = s.f(tierID), fallback = s.f(tierID + "-flexfb");
    assert.strictEqual(fallback.checked, true);
    for (const [id, wire] of Object.entries(support)) {
      pick.value = id;
      pick.listeners.change();
      assert.strictEqual(uiShown(tier), !!wire, providerID + " tier for " + id);
      assert.strictEqual(uiShown(fallback), !!wire, providerID + " fallback for " + id);
      if (!wire) assert.ok(s.all(s.body).some((e) => uiShown(e) && e.textContent === "" && e.children.includes("이 제공자는 Flex 미지원")), providerID + " unsupported notice");
    }
  };
  await s.models();
  verify("ac2-cprov", "ac2-tier");
  verify("ac2-pub-ai-prov", "ac2-pub-ai-tier");
  await s.click("+ 새 프리셋");
  verify("ac2-pre-prov", "ac2-pre-tier");
  assert.strictEqual(s.f("ac2-pre-host-hplug").checked, false);
  s.f("ac2-tier").value = "flex"; // the old value must not be written for Host
  await s.click("평론가/임베딩 저장");
  assert.strictEqual(s.posts.at(-1).body.critic.service_tier, "");
  s.body.replaceChildren();
  await s.prep();
  verify("ac2-prep-ai-prov", "ac2-prep-ai-tier");
  assert.strictEqual(s.f("ac2-prep-ai-host-hplug").checked, false);
  s.f("ac2-prep-ai-tier").value = "flex";
  await s.click("저장");
  assert.strictEqual(s.posts.at(-1).body.ai.service_tier, "");
  assert.strictEqual(s.posts.at(-1).body.ai.flex_fallback_standard, true);
});

for (const [op, firstLabel, confirmLabel] of [
  ["attach", "지금 채팅 앞에 이어붙이기", "이어붙이기"],
  ["copy", "지금 채팅으로 복사", "지금 채팅으로 복사"],
  ["move", "지금 채팅으로 이동", "지금 채팅으로 이동"],
]) {
  test("1.10 " + op + " previews pending trailing, sends consent only on execute, and renders confirmed turns", async () => {
    const path = "/v2/chats/" + op;
    const result = { chats: [{ chat_id: "B", turns: 4, memories: 7 }], turns: 4, memories: 7, copied_turns: 4, copied_memories: 7, deleted_turns: 4, deleted_memories: 7 };
    const pending = [{ chat_id: "B", turn_id: 14, display_turn: 4, has_reply: true }];
    const request = op === "attach" ? { chat_id: "A", chats: ["B"] } : { from: "B", to: "A" };
    const handler = (b) => !b ? OK({ chats: [] }) : b.dry_run ? OK({ ...result, pending_trailing: pending }) : OK({ ...result, ...(b.confirm_trailing ? { confirmed_trailing: pending } : {}) });
    for (const checked of [false, true]) {
      const routes = [["/v2/chats", OK(CHATS)], ["/v2/chats/attach", op === "attach" ? handler : OK({ chats: [] })], COLD_IDLE];
      if (op !== "attach") routes.push([path, handler]);
      const s = uiSim(routes);
      await s.ctx.chatsTab(s.body, () => {});
      // UI v3: B's card holds its actions; the chosen order is attached from the open chat's card
      await uiChatOpen(s, "두 번째");
      if (op === "attach") { await s.btn("이어붙일 목록에 넣기").click(); await uiChatOpen(s, "첫 채팅"); }
      await s.btn(firstLabel).click();
      assert.deepStrictEqual(s.posts(path), [{ ...request, dry_run: true }]);
      assert.match(uiText(s.confirm()), /아직 확정되지 않은 마지막 턴.*4턴/);
      const check = uiAll(s.confirm()).find((e) => e.type === "checkbox");
      assert.strictEqual(check.checked, op === "attach");
      check.checked = checked;
      await s.btn(confirmLabel, s.confirm()).click();
      assert.deepStrictEqual(s.posts(path).at(-1), { ...request, ...(checked ? { confirm_trailing: true } : {}) });
      const completedLabel = op === "attach" ? "확정한 턴:" : "확정/요약한 턴:";
      assert.strictEqual(uiText(s.body).includes(completedLabel), checked);
      if (op === "attach") assert.doesNotMatch(uiText(s.body), /확정\/요약한 턴:/);
      if (checked) {
        assert.strictEqual(s.calls.find((c) => c.path === path && c.body?.confirm_trailing).timeoutMs, 0);
        assert.match(uiText(s.body), new RegExp(completedLabel + " .*4턴"));
      }
    }
  });
}

test("1.10 Copy/Move offer an unchecked retry for unfinished trailing memory", async () => {
  for (const [op, label] of [["copy", "지금 채팅으로 복사"], ["move", "지금 채팅으로 이동"]]) {
    const path = "/v2/chats/" + op;
    const request = { from: "B", to: "A" };
    const result = { copied_turns: 4, copied_memories: 7, deleted_turns: 4, deleted_memories: 7 };
    const unfinished = [{ chat_id: "B", turn_id: 14, display_turn: 4, has_reply: true }];
    const handler = (b) => b.dry_run
      ? OK({ ...result, pending_trailing: null, unfinished_trailing: unfinished })
      : OK(result);
    for (const checked of [false, true]) {
      const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", OK({ chats: [] })], COLD_IDLE, [path, handler]]);
      await s.ctx.chatsTab(s.body, () => {});
      await uiChatOpen(s, "두 번째");
      await s.btn(label).click();
      assert.deepStrictEqual(s.posts(path), [{ ...request, dry_run: true }]);
      assert.match(uiText(s.confirm()), /기억 생성이 끝나지 않았어요.*4턴/);
      const check = uiAll(s.confirm()).find((e) => e.type === "checkbox");
      assert.strictEqual(check?.checked, false);
      if (checked) check.checked = true;
      await s.btn(label, s.confirm()).click();
      assert.deepStrictEqual(s.posts(path).at(-1), { ...request, ...(checked ? { confirm_trailing: true } : {}) });
    }
  }
});

test("1.10 trailing conflicts explain re-preview and failed generation in the confirmation", async () => {
  for (const [op, code, display] of [
    ["attach", "trailing_changed", /그 사이 바뀌었어요.*다시 확인/],
    ["copy", "trailing_changed", /그 사이 바뀌었어요.*다시 확인/],
    ["move", "trailing_confirm_failed", /확정\/요약하지 못해.*체크를 끄고/],
    ["move", "trailing_unmatched", /대상 채팅에 마지막 턴과 짝이 맞는 턴이 없어/],
  ]) {
    const path = "/v2/chats/" + op;
    const handler = (b) => !b ? OK({ chats: [] }) : b.dry_run ? OK({ chats: [], turns: 1, memories: 0, copied_turns: 1, copied_memories: 0, deleted_turns: 1, deleted_memories: 0,
      pending_trailing: [{ chat_id: "B", turn_id: 4 }] }) : { ok: false, status: 409, code };
    const routes = [["/v2/chats", OK(CHATS)], ["/v2/chats/attach", op === "attach" ? handler : OK({ chats: [] })], COLD_IDLE];
    if (op !== "attach") routes.push([path, handler]);
    const s = uiSim(routes);
    await s.ctx.chatsTab(s.body, () => {});
    const label = op === "copy" ? "지금 채팅으로 복사" : "지금 채팅으로 이동";
    await uiChatOpen(s, "두 번째");
    if (op === "attach") {
      await s.btn("이어붙일 목록에 넣기").click();
      await uiChatOpen(s, "첫 채팅");
      await s.btn("지금 채팅 앞에 이어붙이기").click();
    } else await s.btn(label).click();
    await s.btn(op === "attach" ? "이어붙이기" : label, s.confirm()).click();
    assert.match(uiText(s.confirm()), display);
    assert.doesNotMatch(uiText(s.body), /확정(?:\/요약)?한 턴:/);
  }
});

test("1.10 memory detail edits direct awareness and jumps across chats to a locked origin", async () => {
  const memory = { id: "M10", turn: 2, turn_id: 12, kind: "event", body: "a scene" };
  const direct = [{ target: "M10.0", kind: "knows", person_id: "N1", name: "리나", editable: true },
    { target: "M10", kind: "hide_from", person_id: "N2", name: "카일", editable: false, origin_turn: 3 }];
  const inherited = [{ kind: "unaware", person_id: "N3", name: "도윤", origin_id: "M3", origin_chat: "P", origin_turn: 9, reason: "secret_below" }];
  const known_people = [{ id: "N1", name: "리나" }, { id: "N2", name: "카일" }];
  let locked = false, deny = false;
  const s = uiSim([
    ["/v2/memories", OK({ total: 1, memories: [memory] })],
    ["/v2/memories/detail", (_, path) => {
      const q = new URL(path, "http://backend").searchParams;
      if (q.get("id") === "M3") {
        assert.strictEqual(q.get("chat_id"), "P");
        assert.strictEqual(q.get("turn_id"), "9");
        return OK({ memory: { id: "M3", kind: "event", body: "원본의 내용" }, source: {} });
      }
      return OK({ memory, awareness_edit: { editable: !locked, direct, inherited, known_people } });
    }],
    ["/v2/memories/edit", (b) => {
      if (deny) return { ok: false, status: 400, code: "inherited_awareness_read_only", json: { origin_id: "M3" } };
      const [op] = b.awareness_ops;
      if (op.op === "remove") direct.shift();
      else direct.push({ ...op, target: "M10", editable: true, manual: true });
      return OK({});
    }],
  ]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("원문/근거").click();
  await afterTasks();
  assert.match(uiText(s.body), /리나, 앎\.0/);
  assert.match(uiText(s.body), /도윤, 모름\(비밀\), 비밀 아래 기록/);
  assert.strictEqual(s.btns("×").length, 1);
  assert.deepStrictEqual(uiAll(s.btn("원본 M3 (T9)").parent).filter((e) => e.tag === "button").map(uiText), ["원본 M3 (T9)"]);
  await s.btn("원본 M3 (T9)").click();
  await afterTasks();
  assert.match(uiText(s.body), /원본의 내용/);
  await s.btn("×").click();
  assert.deepStrictEqual(s.posts("/v2/memories/edit").at(-1), { chat_id: "A", id: "M10", awareness_ops: [{ op: "remove", target: "M10.0", kind: "knows", person_id: "N1" }] });
  assert.doesNotMatch(uiText(s.body), /리나, 앎\.0/);
  const select = (label) => uiAll(s.body).find((e) => e.tag === "select" && e["aria-label"] === label);
  for (const kind of ["unaware", "hide_from", "knows"]) {
    select("인물").value = "N1";
    select("인지 종류").value = kind;
    await s.btn("+ 추가").click();
    assert.deepStrictEqual(s.posts("/v2/memories/edit").at(-1), { chat_id: "A", id: "M10", awareness_ops: [{ op: "add", kind, person_id: "N1" }] });
  }
  assert.strictEqual(s.calls.filter((c) => c.path.includes("limit=1")).length, 4);
  assert.match(uiText(s.body), /직접 추가/);
  deny = true;
  await s.btn("×").click();
  assert.match(uiText(s.body), /물려받은 보호 경계예요.*\(원본 M3\)/);
  assert.strictEqual(s.btns("×").length, 3, "a rejected edit keeps the current rows");
  locked = true;
  await s.btn("원문/근거 닫기").click();
  await s.btn("원문/근거").click();
  await afterTasks();
  assert.strictEqual(s.btns("×").length, 0);
  assert.ok(!s.btn("+ 추가"));
  assert.ok(s.btn("원본 M3 (T9)"));
});

test("E12 HypaMemory import reads the open chat's summaries, shows Go's count and cost first, and sends them all as they are", async () => {
  const sums = [{ text: "리나가 용을 만났다", isImportant: true, tags: ["용"], categoryId: "c1", chatMemos: ["m1"] }, { text: "리나가 용을 만났다" }, { text: "" }];
  let hostChat = { id: "A", hypaV3Data: { summaries: sums } };
  const s = uiSim([["/v2/chats/backfill", OK({ total: 0 })], ["/v2/chats/hypa", (b) => OK(b.dry_run ? { summaries: 2, to_make: 2, dry_run: true } : { summaries: 2, to_make: 2, turns: [1, 2] })]]);
  s.ctx.coords = async () => ({ character_index: 0, chat_index: 0 });
  s.ctx.api.getChatFromIndex = async () => hostChat;
  s.ctx.setSub("cold");
  await s.ctx.memoriesTab(s.body);
  await s.btn("HypaMemory 가져오기").listeners.click();
  const sent = [{ text: "리나가 용을 만났다", important: true, tags: ["용"], category: "c1" }, { text: "리나가 용을 만났다", important: false, tags: [], category: "" }, { text: "", important: false, tags: [], category: "" }];
  assert.deepStrictEqual(s.posts("/v2/chats/hypa"), [{ chat_id: "A", chat_name: "리나 / 첫 채팅", summaries: sent, dry_run: true }], "all summaries, the duplicate too; nothing decided here");
  const ask = uiText(s.confirm());
  assert.ok(ask.includes("요약 2개") && ask.includes("2개는 새로 만들어") && ask.includes("비용"), ask);
  await s.btn("가져오기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/hypa").at(-1), { chat_id: "A", chat_name: "리나 / 첫 채팅", summaries: sent });
  assert.strictEqual(s.calls.filter((c) => c.path === "/v2/chats/hypa").at(-1).timeoutMs, 0, "the import waits for the backend (review 15 #2)");
  assert.ok(uiText(s.body).includes("2개의 기억을 백엔드에서 만들고 있어요"), uiText(s.body));
  // no summaries, or another chat open: nothing is sent
  const before = s.posts("/v2/chats/hypa").length;
  hostChat = { id: "A" };
  await s.btn("HypaMemory 가져오기").listeners.click();
  assert.ok(uiText(s.body).includes("HypaMemory 요약이 없어요"));
  hostChat = { id: "B", hypaV3Data: { summaries: sums } };
  await s.btn("HypaMemory 가져오기").listeners.click();
  assert.ok(uiText(s.body).includes("지금 열려 있는 채팅에서만"));
  assert.strictEqual(s.posts("/v2/chats/hypa").length, before);
  uiNoNull(s.body);
});

test("diagnostics: downloads Go's merged report; the plugin's errors go to Go as caught (user 11-08: nothing hidden but credentials)", async () => {
  const safeReport = { contract_version: "ac2.diagnostics.v1", backend: { version: "fixture" }, plugin: { version: "fixture", recent_errors: [{ message: "[REDACTED]", time: "fixture" }] } };
  const s = uiSim([["/v2/runtime", OK({ chip: "done", version: "fixture", chat: "A", generation: { critic: {}, chat: {} }, embedding: {}, activity: [] })],
    ["/v2/settings/hud", OK({ enabled: false })], ["/v2/chats", OK({ chats: [] })], ["/diagnostics/report", (body) => {
    assert.deepStrictEqual(Object.keys(body), ["plugin"]);
    assert.strictEqual(body.plugin.version, SRC.match(/const PLUGIN_VERSION = "([^"]+)"/)[1]);
    assert.strictEqual(body.plugin.host_type, "node");
    assert.strictEqual(body.plugin.host_version, undefined, "API 3.0 is not the host version");
    assert.strictEqual(body.plugin.connection_hostname, "backend.example");
    assert.strictEqual(body.plugin.recent_errors.length, 1);
    assert.ok(body.plugin.recent_errors[0].message.includes("password=backend-must-redact"), "the caught error goes whole; Go masks it");
    return OK(safeReport); // only the external Go redaction boundary is stubbed
  }]]);
  s.ctx.recordPluginError(new Error("password=backend-must-redact"));
  await s.ctx.statusTab(s.body);
  assert.ok(uiText(s.body).includes("오류 원문과 로그가 그대로 들어 있어요") && uiText(s.body).includes("API 키와 접속 토큰 값만 가려요"));
  await s.btn("진단 보고서 저장").listeners.click();
  assert.strictEqual(s.downloads.length, 1, "one anchor download was clicked");
  assert.deepStrictEqual(JSON.parse(await s.downloads[0].text()), safeReport, "the actual downloaded blob is Go's result");
  assert.deepStrictEqual(s.calls.filter((x) => x.path === "/diagnostics/report").map((x) => x.method), ["POST"]);
  assert.deepStrictEqual(s.revoked, ["blob:diagnostic-test"]);
  assert.strictEqual(s.btn("진단 보고서 저장").disabled, false);
  assert.ok(uiText(s.body).includes("진단 보고서를 저장했어요"));
});

test("diagnostics: an offline status screen downloads the latest errors as recorded with credential values masked", async () => {
  const privateText = ["synthetic-dialog-body", "synthetic-prompt-body", "synthetic-memory-body", "secret with spaces"];
  const reason = 'parseRisuChat: ' + privateText.join(" ") + ' password="secret with spaces" local-test-token ac2-fake-token-123 sk-fakeAPIkey123 AIzaFakeApiKey1234567890123456789 Bearer bearer-secret api_key=api-secret user:dsn-secret@tcp(localhost:3306)/db https://user:url-secret@example.test/ open u:spaced dsn-pass@tcp(h)/x IDENTIFIED BY "sql-pass"';
  const s = uiSim([["/v2/runtime", { ok: false, kind: "connect_failed" }], ["/diagnostics/report", { ok: false, kind: "connect_failed", detail: reason }]]);
  for (let i = 0; i < 45; i++) s.ctx.recordPluginError(new Error(i + " " + reason));
  await s.ctx.statusTab(s.body);
  await s.btn("진단 보고서 저장").listeners.click();
  assert.strictEqual(s.downloads.length, 1, "the offline report was downloaded too");
  const text = await s.downloads[0].text(), report = JSON.parse(text);
  assert.strictEqual(report.backend_report_available, false);
  assert.strictEqual(report.plugin.connection_hostname, "backend.example");
  assert.strictEqual(report.plugin.host_type, "node");
  assert.strictEqual(report.plugin.recent_errors.length, 40);
  const sent = s.calls.find((c) => c.path === "/diagnostics/report").body.plugin.recent_errors;
  assert.strictEqual(sent.length, 40);
  assert.ok(sent[0].message.startsWith("Error: 5 ") && sent.at(-1).message.startsWith("Error: 44 "), "the latest 40 caught errors go, with their stack");
  for (const e of report.plugin.recent_errors) {
    assert.deepStrictEqual(Object.keys(e).sort(), ["message", "time"]);
    assert.ok(Number.isFinite(Date.parse(e.time)));
    for (const kept of privateText.slice(0, 3)) assert.ok(e.message.includes(kept), "the error text stays: " + kept);
  }
  assert.ok(report.plugin.recent_errors[0].message.startsWith("Error: 5 parseRisuChat"), report.plugin.recent_errors[0].message.slice(0, 60));
  for (const secret of ['password=\\"secret', "local-test-token", "spaced dsn-pass", "sql-pass", "sk-fakeAPIkey123", "AIzaFakeApiKey", "bearer-secret", "api-secret", "dsn-secret", "url-secret"]) assert.ok(!text.includes(secret), secret);
  assert.ok(report.backend_report_error.startsWith("connect_failed, parseRisuChat: synthetic-dialog-body"), report.backend_report_error);
  assert.ok(uiText(s.body).includes("연결 실패 정보와 플러그인 정보를 저장했어요"));
  assert.deepStrictEqual(s.calls.map((x) => x.path), ["/v2/runtime?chat_id=A", "/diagnostics/report"]);
  assert.deepStrictEqual(s.revoked, ["blob:diagnostic-test"]);
  uiNoNull(s.body);
});

test("diagnostics: offline failure keeps the HTTP status, code and detail with credential values masked", async () => {
  for (const code of ["token_invalid", "synthetic-private-error-code"]) {
    const s = uiSim([["/diagnostics/report", { ok: false, kind: "http_error", status: 401, code, detail: 'password="secret with spaces" synthetic-private-body' }]]);
    s.body.append(s.ctx.diagnosticsBox());
    await s.btn("진단 보고서 저장").listeners.click();
    const text = await s.downloads[0].text(), report = JSON.parse(text);
    assert.strictEqual(report.backend_report_error, "http_error, 401, " + code + ", password=[가림] synthetic-private-body");
    assert.ok(!text.includes("secret with spaces"));
  }
});

test("updates: the production settings tab shows only Go's unconfigured message without checking a release", async () => {
  const message = "업데이트 위치가 설정되지 않았어요.";
  const s = uiSim([["/v2/recovery", OK({ status: "not_configured", message, current_version: "fixture-current", update_available: false, apply_supported: false })]]);
  s.ctx.setTab("update");
  await s.ctx.openSettings();
  const root = s.ctx.document.body;
  // UI v3: the update box is in 설정 > 관리
  assert.strictEqual(uiNavShown(root, "설정").getAttribute("aria-pressed"), "true", "the real settings router opened 설정");
  assert.strictEqual(uiNavShown(root, "관리").getAttribute("aria-current"), "page", "the real settings router opened the update tab's part");
  assert.strictEqual(uiScreenTitle(root), "관리");
  const panel = uiAll(root).find((e) => e.className === "ac2-box" && uiText(e.children[0]) === "프로그램 업데이트");
  assert.strictEqual(uiText(panel), "프로그램 업데이트" + message);
  assert.ok(!s.btn("업데이트 확인", root) && !s.btn("지금 업데이트", root) && !s.btn("상태 새로고침", root));
  assert.deepStrictEqual(s.calls.filter((c) => c.path.startsWith("/v2/recovery")).map((c) => [c.path, c.method]), [["/v2/recovery", "GET"]]);
  assert.ok(s.calls.every((c) => c.method === "GET"));
  assert.strictEqual(s.timers.filter((x) => x.ms !== 200).length, 0, "no release polling or retry timer");
  assert.ok(s.timers.every((x) => x.cleared), "the slow-read notice's own timer is gone once the screen is drawn");
  uiNoNull(root);
});

test("updates: check, apply and a manual status refresh use Go decisions without choosing a version in JS", async () => {
  const current = "fixture-current-z", latest = "fixture-target-a";
  let refreshed = false, finishApply;
  const applying = new Promise((resolve) => { finishApply = resolve; });
  const s = uiSim([
    ["/v2/recovery", () => OK(refreshed ? { status: "committed", current_version: latest, target_version: latest, apply_supported: true }
      : { status: "idle", current_version: current, apply_supported: true })],
    ["/v2/recovery/check", OK({ status: "ok", current_version: current, latest_version: latest, update_available: true, apply_supported: true, message: "Go가 시험 후보를 골랐어요." })],
    ["/v2/recovery/apply", () => applying],
  ]);
  await s.ctx.updateTab(s.body);
  assert.ok(s.btn("업데이트 확인") && !s.btn("지금 업데이트"), "status alone does not invent a release");
  await s.btn("업데이트 확인").listeners.click();
  assert.ok(uiText(s.body).includes(current) && uiText(s.body).includes(latest) && uiText(s.body).includes("Go가 시험 후보를 골랐어요."));
  assert.ok(s.btn("지금 업데이트"), "the backend's decision works with opaque version strings");
  const pending = s.btn("지금 업데이트").listeners.click();
  assert.ok(s.btn("지금 업데이트").disabled && s.btn("업데이트 확인").disabled && s.btn("상태 새로고침").disabled);
  finishApply(OK({ status: "accepted", latest_version: latest, shutdown_requested: true, message: "적용을 준비했어요. 백엔드가 다시 시작돼요." }));
  await pending;
  assert.deepStrictEqual(s.posts("/v2/recovery/apply"), [{ target_version: latest }], "the checked release; Go determines current version, platform and asset");
  assert.ok(uiText(s.body).includes("적용을 준비했어요. 백엔드가 다시 시작돼요.") && !s.btn("지금 업데이트"));
  assert.deepStrictEqual(s.calls.map((c) => [c.path, c.method, c.timeoutMs]), [
    ["/v2/recovery", "GET", undefined], ["/v2/recovery/check", "GET", 0], ["/v2/recovery/apply", "POST", 0],
  ], "no automatic reconnect, secondary download, or verification request");
  refreshed = true;
  await s.btn("상태 새로고침").listeners.click();
  assert.ok(uiText(s.body).includes("업데이트 완료") && uiText(s.body).includes(latest));
  assert.strictEqual(s.calls.at(-1).path, "/v2/recovery");
  assert.strictEqual(s.timers.length, 0);
  uiNoNull(s.body);
});

test("updates: no apply action when Go reports no candidate or no apply support", async () => {
  for (const decision of [{ update_available: false, apply_supported: true }, { update_available: true, apply_supported: false }]) {
    const s = uiSim([["/v2/recovery", OK({ status: "idle" })], ["/v2/recovery/check", OK({ status: "ok", ...decision, current_version: "fixture-current", latest_version: "fixture-other" })]]);
    await s.ctx.updateTab(s.body);
    await s.btn("업데이트 확인").listeners.click();
    assert.ok(!s.btn("지금 업데이트"), JSON.stringify(decision));
    assert.strictEqual(s.posts("/v2/recovery/apply").length, 0);
  }
});

test("updates: Go verification failures are displayed and transport failure leaves a manual retry", async () => {
  let failStatus = true;
  const s = uiSim([
    ["/v2/recovery", () => failStatus ? { ok: false, kind: "connect_failed" } : OK({ status: "idle" })],
    ["/v2/recovery/check", OK({ status: "ok", update_available: true, apply_supported: true })],
    ["/v2/recovery/apply", { ok: false, status: 400, code: "update_integrity_failed", json: { message: "시험 패키지 해시가 맞지 않아요." } }],
  ]);
  await s.ctx.updateTab(s.body);
  assert.ok(uiText(s.body).includes("백엔드에 연결할 수 없어요") && s.btn("상태 새로고침"));
  failStatus = false;
  await s.btn("상태 새로고침").listeners.click();
  await s.btn("업데이트 확인").listeners.click();
  await s.btn("지금 업데이트").listeners.click();
  const note = uiAll(s.body).find((e) => e.role === "status");
  assert.ok(uiShown(note) && uiText(note).includes("시험 패키지 해시가 맞지 않아요."));
  assert.ok(!s.btn("지금 업데이트").disabled && !s.btn("업데이트 확인").disabled);
  assert.strictEqual(s.posts("/v2/recovery/apply").length, 1, "a failure is not automatically retried");
  assert.strictEqual(s.timers.length, 0);
});

const V2_FLUSH_REFUSED = { ok: false, status: 500, code: "update_ack_flush_unsupported", json: { status: "error", code: "update_ack_flush_unsupported", detail: "the HTTP transport cannot flush the update acknowledgement" } };
const applyCalls = (s) => s.calls.filter((c) => c.path.endsWith("/apply")).map((c) => [c.path, c.method, c.timeoutMs]);
async function updateReadyToApply(v2Apply, directApply) {
  const s = uiSim([
    ["/v2/recovery", OK({ status: "idle" })],
    ["/v2/recovery/check", OK({ status: "ok", latest_version: "fixture-target", update_available: true, apply_supported: true })],
    ["/v2/recovery/apply", v2Apply], ["/update/apply", directApply],
  ]);
  await s.ctx.updateTab(s.body);
  await s.btn("업데이트 확인").listeners.click();
  return s;
}

test("updates: a 2.0.0/2.0.1 backend's flush refusal is sent once to /update/apply", async () => {
  // the code may be known from the body only
  for (const refused of [V2_FLUSH_REFUSED, { ...V2_FLUSH_REFUSED, code: undefined }]) {
    let finish;
    const direct = new Promise((resolve) => { finish = resolve; });
    const s = await updateReadyToApply(refused, () => direct);
    const pending = s.btn("지금 업데이트").listeners.click();
    await tick();
    assert.deepStrictEqual(applyCalls(s), [["/v2/recovery/apply", "POST", 0], ["/update/apply", "POST", 0]]);
    assert.ok(s.btn("지금 업데이트").disabled && s.btn("업데이트 확인").disabled && s.btn("상태 새로고침").disabled, "no second press during the fallback");
    finish(OK({ status: "accepted", latest_version: "fixture-target", shutdown_requested: true }));
    await pending;
    assert.deepStrictEqual([s.posts("/v2/recovery/apply"), s.posts("/update/apply")], [[{ target_version: "fixture-target" }], [{ target_version: "fixture-target" }]], "both ask for the checked release");
    assert.strictEqual(applyCalls(s).length, 2);
    assert.ok(uiText(s.body).includes("재시작 요청됨") && uiText(s.body).includes("fixture-target") && !s.btn("지금 업데이트"));
    assert.ok(!uiText(s.body).includes("flush"), "the refusal is not shown");
    assert.strictEqual(s.timers.length, 0);
    uiNoNull(s.body);
  }
});

test("updates: a release published since the check is told in Korean and not installed, on either apply route", async () => {
  const changed = { ok: false, status: 409, code: "update_target_changed", json: { status: "error", code: "update_target_changed", message: "the approved target differs from the current release" } };
  for (const [v2Apply, direct, paths] of [
    [changed, OK({ status: "accepted" }), ["/v2/recovery/apply"]],
    [{ ...changed, code: undefined }, OK({ status: "accepted" }), ["/v2/recovery/apply"]], // the code known from the body only
    [V2_FLUSH_REFUSED, changed, ["/v2/recovery/apply", "/update/apply"]],
  ]) {
    const s = await updateReadyToApply(v2Apply, direct);
    await s.btn("지금 업데이트").listeners.click();
    const note = uiAll(s.body).find((e) => e.role === "status");
    assert.strictEqual(uiText(note), "그사이 새 버전이 올라왔어요. ‘업데이트 확인’을 다시 눌러 최신 버전을 확인해 주세요.");
    assert.ok(uiShown(note) && !s.btn("업데이트 확인").disabled);
    assert.deepStrictEqual(applyCalls(s).map((c) => c[0]), paths);
  }
});

test("updates: apply asks for the release of the last check, not an earlier one, and names none when the backend told none", async () => {
  let latest = "fixture-a";
  const s = uiSim([["/v2/recovery", OK({ status: "idle" })], ["/v2/recovery/apply", { ok: false, status: 500, code: "x", json: { message: "stopped" } }],
    ["/v2/recovery/check", () => OK({ status: "ok", ...(latest ? { latest_version: latest } : {}), update_available: true, apply_supported: true })]]);
  await s.ctx.updateTab(s.body);
  for (const next of ["fixture-a", "fixture-b", ""]) {
    latest = next;
    await s.btn("업데이트 확인").listeners.click();
    await s.btn("지금 업데이트").listeners.click();
  }
  assert.deepStrictEqual(s.posts("/v2/recovery/apply"), [{ target_version: "fixture-a" }, { target_version: "fixture-b" }, {}]);
});

test("updates: a failed fallback shows its own error and sends nothing more", async () => {
  // a second flush refusal is not sent again either
  for (const failure of [
    { ok: false, status: 409, code: "update_already_approved", json: { status: "error", code: "update_already_approved", message: "an approved update is awaiting shutdown" } },
    { ...V2_FLUSH_REFUSED, json: { code: "update_ack_flush_unsupported", message: "direct route refused too" } },
  ]) {
    const s = await updateReadyToApply(V2_FLUSH_REFUSED, failure);
    await s.btn("지금 업데이트").listeners.click();
    const note = uiAll(s.body).find((e) => e.role === "status");
    assert.ok(uiShown(note) && uiText(note).includes(failure.json.message), uiText(note));
    assert.ok(!s.btn("지금 업데이트").disabled && !s.btn("업데이트 확인").disabled && !s.btn("상태 새로고침").disabled);
    assert.deepStrictEqual(applyCalls(s).map((c) => c[0]), ["/v2/recovery/apply", "/update/apply"]);
    assert.strictEqual(s.timers.length, 0);
  }
});

test("updates: no other apply failure falls back to /update/apply", async () => {
  for (const failure of [
    { ok: false, status: 500, code: "update_staging_invalid", json: { code: "update_staging_invalid", message: "fixture staging failure" } },
    { ...V2_FLUSH_REFUSED, status: 503 },
    { ok: false, kind: "connect_failed" },
  ]) {
    const s = await updateReadyToApply(failure, OK({ status: "accepted" }));
    await s.btn("지금 업데이트").listeners.click();
    assert.deepStrictEqual(applyCalls(s).map((c) => c[0]), ["/v2/recovery/apply"]);
    assert.ok(uiShown(uiAll(s.body).find((e) => e.role === "status")) && !s.btn("지금 업데이트").disabled);
  }
});

// The update tab on the real conn, saveConn, bridge and bridgeOnce; only the
// host's storage and nativeFetch are the test's. The v2 apply waits for refuse().
async function updateOnRealConnection() {
  const A = { url: "http://backend-a", token: "token-a" };
  const s = uiSim([]);
  const local = { ac2_conn_v1: JSON.stringify(A) }, shared = { ac2_token_v1: A.token };
  const sent = [];
  let refuse;
  const refused = new Promise((resolve) => { refuse = () => resolve(httpReply(V2_FLUSH_REFUSED.json, 500)); });
  Object.assign(s.ctx, {
    AbortController, FETCH_TIMEOUT_MS: 8000, arg: async (k, fallback) => fallback,
    store: { getItem: async (k) => shared[k] ?? null, setItem: async (k, v) => { shared[k] = v; } },
  });
  Object.assign(s.ctx.api, {
    safeLocalStorage: { getItem: async (k) => local[k] ?? null, setItem: async (k, v) => { local[k] = v; } },
    nativeFetch: async (url, init) => {
      const { origin, pathname } = new URL(url);
      sent.push([init.method, origin, pathname, init.headers["X-AC2-Token"]]);
      if (pathname === "/v2/recovery") return httpReply({ update: { status: "idle" } });
      if (pathname === "/v2/recovery/check") return httpReply({ status: "ok", update_available: true, apply_supported: true });
      if (pathname === "/v2/recovery/apply") return refused;
      if (pathname === "/update/apply") return httpReply({ status: "accepted", latest_version: "fixture-target", shutdown_requested: true });
      throw new Error("unexpected request " + url);
    },
  });
  vm.runInContext("(() => {\n" + SRC.slice(SRC.indexOf("  const CONN_KEY"), SRC.indexOf("  // Short content fingerprint")) +
    SRC.slice(SRC.indexOf("  async function bridge("), SRC.indexOf("  // Sending never blocks")) +
    "\nObject.assign(globalThis, { conn, saveConn, bridge });\n})();", s.ctx);
  await s.ctx.updateTab(s.body);
  await s.btn("업데이트 확인").listeners.click();
  return { s, A, refuse, applies: () => sent.filter((r) => r[0] === "POST") };
}

test("updates: a connection changed during the v2 apply cancels the fallback", async () => {
  for (const next of [
    { url: "http://backend-b", token: "token-b" },
    { url: "http://backend-b", token: "token-a" },
    { url: "http://backend-a", token: "token-b" },
  ]) {
    const { s, refuse, applies } = await updateOnRealConnection();
    const pending = s.btn("지금 업데이트").listeners.click();
    await tick();
    const first = [["POST", "http://backend-a", "/v2/recovery/apply", "token-a"]];
    assert.deepStrictEqual(applies(), first);
    await s.ctx.saveConn(next);
    assert.ok(s.btn("지금 업데이트").disabled, "still waiting for A");
    refuse();
    await pending;
    assert.deepStrictEqual(applies(), first, "/update/apply goes to neither backend");
    const note = uiAll(s.body).find((e) => e.role === "status");
    assert.ok(uiShown(note) && uiText(note).includes("연결 설정이 바뀌어 업데이트를 중단했어요."), uiText(note));
    for (const label of ["지금 업데이트", "업데이트 확인", "상태 새로고침"]) assert.ok(!s.btn(label).disabled, label);
    uiNoNull(s.body);
  }
});

test("updates: the v2 apply and its fallback go to the backend and token the press was for", async () => {
  // resaved: the same values saved again meanwhile are no change
  for (const resaved of [false, true]) {
    const { s, A, refuse, applies } = await updateOnRealConnection();
    const pending = s.btn("지금 업데이트").listeners.click();
    // changed right after the press and back: the first request is A's too
    if (resaved) await s.ctx.saveConn({ url: "http://backend-b", token: "token-b" });
    await tick();
    if (resaved) await s.ctx.saveConn(A);
    refuse();
    await pending;
    assert.deepStrictEqual(applies(), [
      ["POST", A.url, "/v2/recovery/apply", A.token],
      ["POST", A.url, "/update/apply", A.token],
    ]);
    assert.ok(uiText(s.body).includes("재시작 요청됨") && uiText(s.body).includes("fixture-target") && !s.btn("지금 업데이트"));
    uiNoNull(s.body);
  }
});

test("update transport: production bridge can wait for Go staging while ordinary requests keep their timeout", async () => {
  const timers = [], requests = [];
  let finish;
  const ctx = vm.createContext({
    FETCH_TIMEOUT_MS: 8000, TOKEN_HEADER: "X-AC2-Token", AbortController,
    conn: async () => ({ url: "http://fixture-backend", token: "fixture-token" }),
    setTimeout(fn, ms) { const h = { fn, ms }; timers.push(h); return h; },
    clearTimeout(h) { if (h) h.cleared = true; },
    api: { nativeFetch: async (url, init) => { requests.push({ url, init }); return new Promise((resolve) => { finish = resolve; }); } },
  });
  vm.runInContext(SRC.slice(SRC.indexOf("  const pluginErrors"), SRC.indexOf("  // Each plugin load")) +
    SRC.slice(SRC.indexOf("  async function bridge("), SRC.indexOf("  // Sending never blocks")), ctx);
  const pending = ctx.bridge("/v2/recovery/apply", { method: "POST", body: "{}", timeoutMs: 0 });
  await tick();
  assert.strictEqual(timers.length, 0, "staging is not aborted by the observation timer");
  assert.ok(!Object.hasOwn(requests[0].init, "timeoutMs"), "bridge options do not leak into fetch");
  assert.strictEqual(requests[0].init.headers["X-AC2-Token"], "fixture-token");
  finish({ ok: true, status: 200, text: async () => JSON.stringify({ status: "accepted" }) });
  assert.strictEqual((await pending).json.status, "accepted");
  const regular = ctx.bridge("/v2/recovery", { method: "GET" });
  await tick();
  assert.strictEqual(timers.length, 1);
  assert.strictEqual(timers[0].ms, ctx.FETCH_TIMEOUT_MS);
  timers[0].fn();
  assert.strictEqual((await regular).kind, "timeout");
  assert.strictEqual(vm.runInContext("pluginErrors.length", ctx), 1, "the already caught timeout is available to diagnostics");
  assert.ok(requests[1].init.signal.aborted && timers[0].cleared);
});

const CHATS = { chats: [
  { chat_id: "B", char_name: "리나", chat_name: "두 번째", turns: 4, memories: { event: 1, fact: 2, view: 3, total: 6 }, names: 2, last_at: "2026-10-28T10:00:00Z", branch_of: { chat_id: "A", turn: 2 } },
  { chat_id: "A", char_name: "리나", chat_name: "첫 채팅", turns: 9, memories: { event: 4, fact: 5, view: 1, total: 10 }, names: 7, last_at: "2026-10-28T09:00:00Z", branch_of: null },
  { chat_id: "Cxxxxxxxxx", char_name: "", chat_name: "", turns: 1, memories: { event: 0, fact: 0, view: 0, total: 0 }, names: 0, last_at: null, branch_of: { chat_id: "gone-parent-id", turn: 0 } }] };

test("chats tab: backend order, names and counts, branch parents, open and viewed marks, choosing", async () => {
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })], COLD_IDLE], { id: "B", name: "리나 / 두 번째", open: "A", isOpen: false });
  const chosen = [];
  await s.ctx.chatsTab(s.body, (c) => chosen.push(c));
  // UI v3: the list in the backend's order; the card of the chat in view is shown first
  const rows = uiChatRows(s);
  assert.deepStrictEqual(rows.map((r) => uiText(uiAll(r).find((e) => e.tag === "b"))), ["리나 / 두 번째", "리나 / 첫 채팅", "채팅 Cxxxxxxx"]);
  assert.strictEqual(uiChatRows(s)[0]["aria-current"], "true");
  assert.ok(uiText(rows[1]).includes("현재 채팅") && !uiText(rows[0]).includes("현재 채팅") && !uiText(rows[2]).includes("현재 채팅"), "the open chat is marked in the list");
  let top = uiText(uiChatTop(s));
  assert.ok(top.includes("턴 4, 기억 6 (사건 1, 사실 2, 생각 3), 이름 2"), top);
  assert.ok(top.includes("리나 / 첫 채팅에서 2턴 뒤 갈라짐"), "the parent by its name and the turn");
  assert.ok(top.includes("보는 중") && !top.includes("현재 채팅"));
  await uiChatOpen(s, "채팅 Cxxxxxxx");
  top = uiText(uiChatTop(s));
  assert.ok(top.includes("gone-par에서 갈라짐") && !top.includes("턴 뒤"), "a parent not listed by its id; turn 0 not named");
  await uiChatOpen(s, "첫 채팅");
  top = uiText(uiChatTop(s));
  assert.ok(top.includes("현재 채팅") && !top.includes("보는 중"));
  await s.btn("이 채팅의 기억 보기").listeners.click();
  assert.strictEqual(JSON.stringify(chosen), JSON.stringify([{ id: "A", name: "리나 / 첫 채팅" }]));
  assert.strictEqual(uiText(uiAll(s.body).find((e) => e.tag === "h1")), "채팅 관리3개");
  uiNoNull(s.body);
});

test("chats tab: the open chat without records comes first; refresh asks again and shows a failure", async () => {
  let fail = false;
  const s = uiSim([["/v2/chats", () => (fail ? { ok: false, kind: "connect_failed" } : OK({ chats: CHATS.chats.slice(0, 1) }))], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })], COLD_IDLE], { id: "N", name: "새 채팅", open: "N", isOpen: true });
  await s.ctx.chatsTab(s.body, () => {});
  // UI v3: first in the list, and its card is the one shown
  const first = uiChatRows(s)[0];
  assert.ok(uiText(first).includes("새 채팅") && uiText(first).includes("기록 없음") && first["aria-current"] === "true", uiText(first));
  assert.ok(uiText(uiChatTop(s)).includes("새 채팅") && uiText(uiChatTop(s)).includes("아직 기록이 없어요"), uiText(uiChatTop(s)));
  assert.ok(!s.btn("지금 채팅으로 복사"), "the open chat cannot be copied into itself");
  await uiChatRows(s)[1].click();
  assert.ok(s.btn("지금 채팅으로 복사"), "another chat can");
  fail = true;
  await s.btn("새로고침").listeners.click();
  assert.strictEqual(s.calls.filter((c) => c.path === "/v2/chats").length, 2);
  assert.ok(uiText(s.body).includes("백엔드에 연결할 수 없어요"));
  uiNoNull(s.body);
});

test("chat actions: copy previews the counts, runs only after the confirmation and redraws", async () => {
  const preview = { copied_turns: 3, copied_memories: 8, unmatched_turns: 1, existing_turns: 2, deleted_turns: 0, deleted_memories: 0, branches: [] };
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })], ["/v2/chats/copy", (b) => OK(b.dry_run ? preview : { ...preview, copied_turns: 3 })], COLD_IDLE]);
  await s.ctx.chatsTab(s.body, () => {});
  await uiChatOpen(s, "두 번째"); // B, not the open chat
  await s.btn("지금 채팅으로 복사").listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/copy"), [{ from: "B", to: "A", dry_run: true }]);
  const ask = uiText(s.confirm());
  assert.ok(ask.includes("옮길 턴 3개, 기억 8개") && ask.includes("못 옮기는 턴 1개") && ask.includes("그대로 둘 턴 2개") && ask.includes("원본은 그대로"), ask);
  await s.btn("취소").listeners.click();
  assert.strictEqual(s.posts("/v2/chats/copy").length, 1, "cancel sends nothing");
  await s.btn("지금 채팅으로 복사").listeners.click();
  const lists = s.calls.filter((c) => c.path === "/v2/chats").length;
  await s.btn("지금 채팅으로 복사", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/copy").at(-1), { from: "B", to: "A" });
  assert.strictEqual(s.calls.filter((c) => c.path === "/v2/chats").length, lists + 1, "the list is drawn again");
  assert.ok(uiText(s.body).includes("지금 채팅으로 복사 완료, 옮긴 턴 3개, 기억 8개"));
  uiNoNull(s.body);
});

test("chat actions: deleting the chat in view goes back to the open chat; failures stay in the confirmation", async () => {
  let fail = false;
  const preview = { deleted_turns: 4, deleted_memories: 6, branches: ["C"], copied_turns: 0, copied_memories: 0 };
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })], ["/v2/chats/delete", (b) => (b.dry_run ? OK(preview) : fail ? { ok: false, status: 500, kind: "http_error" } : OK(preview))], COLD_IDLE], { id: "B", name: "", open: "A", isOpen: false });
  await s.ctx.chatsTab(s.body, () => {});
  assert.ok(uiText(uiChatTop(s)).includes("두 번째") && uiText(uiChatTop(s)).includes("보는 중"), "the card shown is the chat in view (B)");
  await s.btn("삭제").listeners.click();
  const ask = uiText(s.confirm());
  assert.ok(ask.includes("지울 턴 4개, 기억 6개") && ask.includes("갈라진 채팅 1개") && ask.includes("RisuAI 대화 원문은 그대로"), ask);
  fail = true;
  await s.btn("삭제", s.confirm()).listeners.click();
  assert.ok(s.confirm() && uiText(s.confirm()).includes("요청이 실패했어요"), "the error stays in the confirmation");
  assert.deepStrictEqual(s.shown, []);
  fail = false;
  await s.btn("삭제", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/delete").filter((b) => !b.dry_run), [{ chat_id: "B" }, { chat_id: "B" }]);
  assert.deepStrictEqual(s.shown, [null], "the deleted chat was in view");
  assert.ok(uiText(s.body).includes("삭제 완료, 지운 턴 4개, 기억 6개"));
  uiNoNull(s.body);
});

test("chats tab: other chats are put in order before the open chat (C22/C25), after a preview; the order shows and can be detached", async () => {
  let attached = [];
  const res = (chats) => ({ chats, turns: chats.reduce((n, c) => n + c.turns, 0), memories: chats.reduce((n, c) => n + c.memories, 0) });
  const attach = (b, path) => {
    if (path.includes("?")) return OK(res(attached));
    if (b.detach) { attached = []; return OK(res([])); }
    const chats = b.chats.map((id, i) => ({ chat_id: id, turns: i + 1, memories: 2 }));
    if (b.dry_run) return OK({ ...res(chats), dry_run: true });
    attached = chats;
    return OK(res(chats));
  };
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", attach], COLD_IDLE], { id: "B", name: "", open: "A", isOpen: false });
  await s.ctx.chatsTab(s.body, () => {});
  assert.deepStrictEqual(s.calls.filter((c) => c.path.startsWith("/v2/chats/attach")).map((c) => c.path), ["/v2/chats/attach?chat_id=A"], "the open chat's past is read with the list");
  // UI v3: the open chat's card holds 앞 이야기 잇기; its chooser lists the other chats only,
  // and its own card has no 지금 채팅과 함께 쓰기 (no 비교, 복사, 이동 with itself)
  await uiChatOpen(s, "첫 채팅");
  assert.ok(uiText(uiChatTop(s)).includes("현재 채팅"));
  assert.deepStrictEqual(uiAll(s.body).find((e) => e.id === "ac2-past-pick").options.map((o) => o.value), ["B", "Cxxxxxxxxx"], "the open chat is not put before itself");
  assert.ok(!uiText(uiChatCard(s).children.at(-1)).includes("지금 채팅과 함께 쓰기"), "the open chat is not put before itself");
  assert.ok(!s.btn("지금 채팅 앞에 이어붙이기") && !s.btn("과거 연결 풀기"), "nothing chosen, nothing attached");
  // chosen in this order: C, then B; B again changes nothing (each from its own card)
  const put = async (text) => { await uiChatOpen(s, text); await s.btn("이어붙일 목록에 넣기").listeners.click(); };
  await put("채팅 Cxxxxxxx");
  await put("두 번째");
  await put("두 번째");
  assert.ok(uiText(s.body).includes("1. 채팅 Cxxxxxxx") && uiText(s.body).includes("2. 리나 / 두 번째") && !uiText(s.body).includes("3. "), uiText(s.body));
  await uiChatOpen(s, "첫 채팅"); // the chosen order is shown in the open chat's card
  await s.btn("빼기").listeners.click(); // the first one goes
  assert.ok(uiText(s.body).includes("1. 리나 / 두 번째") && !uiText(s.body).includes("Cxxxxxxx(") , uiText(s.body));
  await put("채팅 Cxxxxxxx");
  await uiChatOpen(s, "첫 채팅");
  await s.btn("지금 채팅 앞에 이어붙이기").listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/attach"), [{ chat_id: "A", chats: ["B", "Cxxxxxxxxx"], dry_run: true }]);
  const ask = uiText(s.confirm());
  assert.ok(ask.includes("리나 / 두 번째(턴 1, 기억 2) → 채팅 Cxxxxxxx(턴 2, 기억 2) → 지금 채팅") && ask.includes("모두 턴 3개, 기억 4개") && ask.includes("원본은 그대로"), ask);
  await s.btn("취소").listeners.click();
  assert.strictEqual(s.posts("/v2/chats/attach").length, 1, "cancel sends nothing");
  await s.btn("지금 채팅 앞에 이어붙이기").listeners.click();
  await s.btn("이어붙이기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/attach").at(-1), { chat_id: "A", chats: ["B", "Cxxxxxxxxx"] });
  // the backend waits for running memory work before it writes: the answer is waited for
  assert.deepStrictEqual(s.calls.filter((c) => c.path === "/v2/chats/attach").map((c) => c.timeoutMs), [0, 0, 0]);
  assert.ok(uiText(s.body).includes("앞부분 과거로 이어붙였어요, 턴 3개, 기억 4개"), uiText(s.body));
  assert.ok(uiText(s.body).includes("지금 연결: 리나 / 두 번째(턴 1, 기억 2) → 채팅 Cxxxxxxx(턴 2, 기억 2) → 지금 채팅"), uiText(s.body));
  assert.ok(!s.btn("지금 채팅 앞에 이어붙이기"), "the chosen list is emptied after it is attached");
  await s.btn("과거 연결 풀기").listeners.click();
  await s.btn("연결 풀기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/attach").at(-1), { chat_id: "A", detach: true });
  assert.ok(!uiText(s.body).includes("지금 연결:") && uiText(s.body).includes("앞부분 과거 연결을 풀었어요"), uiText(s.body));
  uiNoNull(s.body);
});

test("chats tab: another chat is compared with the open chat (C26), read only, and a missing record is said", async () => {
  const side = (id, turns) => ({ chat_id: id, turns, memories: { event: 1, fact: 2, view: 0, total: 3 }, names: 2, last_at: null, branch_of: null,
    originals: [{ turn_id: 1, input: "들어온 말 " + id, response: "x".repeat(200) }], memory_preview: [{ id: "M7", kind: "fact", body: "기억 " + id, secret: true, inherited: false }] });
  let missing = false;
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })],
    ["/v2/chats/compare", () => (missing ? { ok: false, status: 404, code: "chat_not_found" } : OK({ left: side("B", 4), right: side("A", 9) }))], COLD_IDLE], { id: "B", name: "", open: "A", isOpen: false });
  await s.ctx.chatsTab(s.body, () => {});
  await uiChatOpen(s, "첫 채팅");
  assert.ok(!s.btn("지금 채팅과 비교"), "the open chat is not compared with itself");
  const row = await uiChatOpen(s, "두 번째"); // UI v3: B's card
  await s.btn("지금 채팅과 비교", row).listeners.click(); await tick(3);
  assert.deepStrictEqual(s.calls.filter((c) => c.path.startsWith("/v2/chats/compare")).map((c) => [c.path, c.method]),
    [["/v2/chats/compare?left_chat_id=B&right_chat_id=A&left_limit=5&right_limit=5", "GET"]]);
  const t = uiText(row);
  assert.ok(t.includes("이 채팅, 리나 / 두 번째") && t.includes("지금 채팅, 리나 / 첫 채팅") && t.includes("턴 4, 기억 3 (사건 1, 사실 2, 생각 0), 이름 2") && t.includes("턴 9,"), t);
  assert.ok(t.includes("1턴, 들어온 말 B → " + "x".repeat(120) + "…") && t.includes("M7, 사실, 비밀, 기억 B"), t);
  assert.strictEqual(s.calls.filter((c) => c.method !== "GET").length, 0, "nothing is written");
  await s.btn("닫기", row).listeners.click();
  assert.ok(!uiText(row).includes("이 채팅,"), "closed");
  missing = true;
  await s.btn("지금 채팅과 비교", row).listeners.click(); await tick(3);
  assert.ok(uiText(row).includes("한쪽 채팅의 기록이 없어 비교할 수 없어요"), uiText(row));
  uiNoNull(s.body);
});

test("chats tab: a chat chosen while an attach waits stays chosen after it succeeds (review 11 R03)", async () => {
  let finish;
  const res = (b) => ({ chats: b.chats.map((id) => ({ chat_id: id, turns: 1, memories: 2 })), turns: b.chats.length, memories: 2 * b.chats.length });
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", (b, p) => (p.includes("?") ? OK({ chats: [], turns: 0, memories: 0 }) : b.dry_run ? OK(res(b)) : new Promise((r) => { finish = () => r(OK(res(b))); }))], COLD_IDLE],
    { id: "B", name: "", open: "A", isOpen: false });
  await s.ctx.chatsTab(s.body, () => {});
  const put = async (text) => { await uiChatOpen(s, text); await s.btn("이어붙일 목록에 넣기").listeners.click(); };
  await put("두 번째");
  await uiChatOpen(s, "첫 채팅");
  await s.btn("지금 채팅 앞에 이어붙이기").listeners.click();
  const run = s.btn("이어붙이기", s.confirm()).listeners.click(); await tick();
  await put("채팅 Cxxxxxxx");
  finish(); await run;
  await uiChatOpen(s, "첫 채팅");
  assert.deepStrictEqual(s.posts("/v2/chats/attach").at(-1), { chat_id: "A", chats: ["B"] });
  assert.ok(uiText(s.body).includes("1. 채팅 Cxxxxxxx") && !uiText(s.body).includes("2. ") && s.btn("지금 채팅 앞에 이어붙이기"), uiText(s.body));
  uiNoNull(s.body);
});

test("chats tab: a failed read of the open chat's past is said, and the list is still drawn (review 10 R06)", async () => {
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", { ok: false, status: 500, code: "store_failed" }], COLD_IDLE], { id: "B", name: "", open: "A", isOpen: false });
  await s.ctx.chatsTab(s.body, () => {});
  assert.strictEqual(uiChatRows(s).length, 3, "the list is drawn");
  assert.ok(uiText(uiChatTop(s)).includes("두 번째"), "and the card of the chat in view");
  assert.ok(uiText(s.body).includes("앞부분 과거 연결을 읽지 못했어요"), uiText(s.body));
  uiNoNull(s.body);
});

test("chat actions: deleting a chat another chat reads as its past says the attachment goes", async () => {
  const preview = { deleted_turns: 4, deleted_memories: 6, branches: [], past_readers: ["A"], copied_turns: 0, copied_memories: 0 };
  const s = uiSim([["/v2/chats", OK(CHATS)], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })], ["/v2/chats/delete", (b) => OK(preview)], COLD_IDLE], { id: "A", name: "", open: "A", isOpen: false });
  await s.ctx.chatsTab(s.body, () => {});
  await uiChatOpen(s, "두 번째");
  await s.btn("삭제").listeners.click();
  assert.deepStrictEqual(s.posts("/v2/chats/delete"), [{ chat_id: "B", dry_run: true }]);
  assert.ok(uiText(s.confirm()).includes("앞부분 과거로 연결한 채팅 1개는 연결이 풀려요"), uiText(s.confirm()));
});

const MEMS = { total: 3, memories: [
  { id: "M1", turn: 3, kind: "event", body: "리나가 문을 열었다", about: "문", effects: [{ slot: "상태", before: "닫힘", value: "열림" }] },
  { id: "M2", turn: 2, kind: "view", body: "리나는 불안했다", owner: "리나", secret: true },
  { id: "M3", turn: 1, kind: "fact", body: "부모 채팅의 사실", inherited: true }] };

const GIVEN = { chat: "A", none: false, at: "2026-10-28T12:00:00Z", items: 2, chars: 40, chars_max: 100, secret_chars: 25, secret_max: 50, total_ms: 31, warning: "query_vector_off",
  block: "[기억]\n- 리나는 매일 밤 보고한다\n- 카일은 왕자다",
  memories: [
    { id: "M7", turn: 4, kind: "fact", body: "리나는 매일 밤 보고한다", about: "리나", mode: "의무", terms: "해가 진 뒤", secret: false, inherited: false },
    { id: "M2", turn: 1, kind: "view", body: "카일은 왕자다", owner: "리나", aspect: "belief", secret: true, inherited: true }],
  generation: { key: "generation", state: "done", count: 9, elapsed_ms: 12000, turn: 5, next_at: null } };

test("this turn: the last request's memories in order, budgets, the previous turn's generation and the block as given", async () => {
  const s = uiSim([["/v2/deliveries/latest", OK(GIVEN)]]);
  await s.ctx.turnTab(s.body);
  assert.deepStrictEqual(s.calls.map((c) => c.path), ["/v2/deliveries/latest?chat_id=A"], "the chat in view");
  // UI v3 자세한 기록, 한눈에: the count, the budgets, the warning and the previous turn's generation
  const t = uiText(s.body);
  assert.ok(t.includes("기억 2개를 넣었어요") && t.includes("40/ 100자") && t.includes("25/ 50자") && t.includes("여유 60자") && t.includes("여유 25자"), t);
  const meters = uiAll(s.body).filter((e) => e.className === "ac2-meter").map((e) => e["aria-label"]);
  assert.deepStrictEqual(meters, ["일반 기억 40%", "비밀 50%"]);
  assert.ok(t.includes("임베딩 꺼짐, 최근 순서"), "the warning");
  assert.ok(t.includes("직전 5턴 기억 만들기") && t.includes("9개 만듦") && t.includes("12.0초") && t.includes("기억 저장됨"), t);
  assert.ok(!t.includes("카일은 왕자다"), "한눈에 draws no memory text");
  // 고른 과정: the memories in the order they went; the secret one waits behind the veil (on by default)
  uiRecordPart(s.body, "고른 과정");
  assert.strictEqual(s.items().length, 2);
  assert.ok(uiText(s.items()[1]).includes("1턴의 비밀 기억 (가려 둠)") && !uiText(s.body).includes("카일은 왕자다"), "a secret's text is not on the page until it is asked for");
  await s.btn("보기", s.items()[1]).listeners.click();
  const rows = s.items().map(uiText);
  assert.strictEqual(rows.length, 2);
  assert.ok(rows[0].includes("리나는 매일 밤 보고한다") && rows[0].includes("의무") && rows[1].includes("카일은 왕자다"), "delivery order, not story order");
  assert.ok(rows[1].includes("비밀") && rows[1].includes("물려받음") && rows[1].includes("믿음") && !rows[0].includes("비밀"));
  await s.btn("자세히", s.items()[0]).listeners.click();
  assert.ok(uiText(s.items()[0]).includes("조건, 해가 진 뒤"));
  // 보낸 글: the block holds a secret, so it stays off the page until asked for
  uiRecordPart(s.body, "보낸 글");
  const block = () => uiAll(s.body).find((e) => (" " + e.className + " ").includes(" ac2-v3-block "));
  assert.ok(!block() && s.btn("복사").disabled, "a block with a secret is veiled, and not copied");
  await s.btn("가린 글 보기").listeners.click();
  assert.strictEqual(uiText(block()), GIVEN.block, "the block as it went");
  uiNoNull(s.body);
});

test("this turn (1.1 A1): where the last request's time went, step by step as the backend measured it", async () => {
  const stages = [{ name: "observe", ms: 3 }, { name: "session", ms: 0 }, { name: "embed", ms: 512 }, { name: "body", ms: 0 }, { name: "select", ms: 40 },
    { name: "preprocess", ms: 31738 }, { name: "narrative", ms: 11510 }, { name: "other", ms: 319 }];
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, total_ms: 44122, stages })]]);
  await s.ctx.turnTab(s.body);
  const t = uiText(s.body);
  assert.ok(t.includes("단계별 시간") && t.includes("입력 임베딩 0.5초, 전처리 31.7초, 출판사 11.5초, 그 밖 0.3초"), t);
  assert.ok(!t.includes("기억 고르기 0.0초") && !t.includes("관찰 반영"), "steps under 0.1 s are left out");
  const old = uiSim([["/v2/deliveries/latest", OK(GIVEN)]]); // a trace from before 1.1 has no steps
  await old.ctx.turnTab(old.body);
  assert.ok(!uiText(old.body).includes("단계별"));
  uiNoNull(s.body);
});

test("this turn (1.1 A2): how much of the request equals the previous one from the start, as the backend compared", async () => {
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, prefix: { same: 0, total: 41, prev_total: 41, same_chars: 0, chars: 52310 } })]]);
  await s.ctx.turnTab(s.body);
  const t = uiText(s.body);
  assert.ok(t.includes("직전 요청과 같은 앞부분") && t.includes("메시지 0 / 41개, 0 / 52310자 (직전 요청 41개)"), t);
  const first = uiSim([["/v2/deliveries/latest", OK(GIVEN)]]); // nothing to compare since the backend started
  await first.ctx.turnTab(first.body);
  assert.ok(uiText(first.body).includes("비교 자료 없음"), uiText(first.body));
  uiNoNull(s.body);
});

test("this turn: the narrative guide sent and the input as written and as sent; the trace shows each line's decision answers", async () => {
  const narrative = { level: "mid", guide: "made", kept: 2, dropped: 0, input: "clarify", input_result: "changed", guide_text: "[서사 참고]\n- 약속", input_before: "묻는다", input_after: "리나에게 약속을 묻는다", ms: 900 };
  const rows = [{ id: "M1", turn: 1, kind: "fact", rank: 1, size: 20, result: "taken", unrelated: 0.12 }, { id: "M2", turn: 2, kind: "fact", rank: 2, size: 20, result: "not_chosen", unrelated: 0.91, ai_unrelated: true }];
  const s = uiSim([["/v2/deliveries/candidates", () => OK({ chat: "A", delivery: { id: 7, row_total: 2, trace: rows, next_cursor: null } })], ["/v2/deliveries/latest", OK({ ...GIVEN, delivery_id: 7, narrative })]]);
  await s.ctx.turnTab(s.body);
  uiRecordPart(s.body, "보낸 글"); // UI v3: the guide and the input are with the block sent
  const t = uiText(s.body);
  assert.ok(t.includes("서사 지원 0.9초") && t.includes("가이드 중간, 2개, 입력 다듬음"), t);
  const det = (label) => uiAll(s.body).find((e) => e.tag === "details" && uiText(e).includes(label));
  assert.ok(uiText(det("넣은 서사 가이드 보기")).includes("- 약속"));
  const io = uiText(det("입력 원문과 다듬은 글"));
  assert.ok(io.includes("쓴 글묻는다") && io.includes("보낸 글리나에게 약속을 묻는다"), io);
  uiRecordPart(s.body, "고른 과정");
  const box = det("고른 과정 보기");
  box.open = true; box.listeners.toggle(); await tick(5);
  const tr = uiText(box);
  assert.ok(tr.includes("판정 관계없음 12%") && tr.includes("판정 관계없음 91%") && tr.includes("AI 관계없음") && tr.includes("전처리에서 고르지 않음"), tr);
  uiNoNull(s.body);
});

test("C18 the trace shows a pinned row as pinned, unranked, and one that did not fit as not fitting its budget (review 14)", async () => {
  const rows = [{ id: "M1", turn: 1, kind: "fact", rank: 0, size: 101, result: "over_ceiling", hold: "pin" },
    { id: "M3", turn: 2, kind: "event", rank: 0, size: 40, result: "taken", hold: "pin" },
    { id: "M5", turn: 2, kind: "fact", rank: 3, size: 50, result: "over_ceiling" }];
  const trace = () => OK({ chat: "A", delivery: { id: 7, row_total: rows.length, trace: rows, next_cursor: null } });
  const s = uiSim([["/v2/deliveries/candidates", trace], ["/v2/deliveries/latest", OK({ ...GIVEN, delivery_id: 7 })]]);
  await s.ctx.turnTab(s.body);
  uiRecordPart(s.body, "고른 과정");
  const box = uiAll(s.body).find((e) => e.tag === "details" && uiText(e).includes("고른 과정 보기"));
  box.open = true; await box.listeners.toggle(); await tick(5);
  const items = uiAll(box).filter((e) => e.className === "ac2-item").map(uiText);
  assert.ok(items[0].includes("고정") && items[0].includes("예산에 들어가지 못함") && !items[0].includes("등수 합") && !items[0].includes("순위에서 밀림"), items[0]);
  assert.ok(items[1].includes("고정") && items[1].includes("넣음") && !items[1].includes("등수 합"), items[1]);
  assert.ok(items[2].includes("등수 합 3") && items[2].includes("순위에서 밀림") && !items[2].includes("고정"), items[2]);
  uiNoNull(s.body);
});

test("1.2 the trace shows why a general-lane row was chosen and the rank of a secret-lane row", async () => {
  const rows = [{ id: "M2", turn: 3, kind: "fact", rank: 30000, size: 30, result: "taken", why: "input_fact" },
    { id: "M4", turn: 5, kind: "event", rank: 20001, size: 60, result: "taken", why: "returning" },
    { id: "M6", turn: 1, kind: "view", rank: 4, size: 40, result: "taken", why: "secret", secret: true }];
  const trace = () => OK({ chat: "A", delivery: { id: 7, row_total: rows.length, trace: rows, next_cursor: null } });
  const s = uiSim([["/v2/deliveries/candidates", trace], ["/v2/deliveries/latest", OK({ ...GIVEN, delivery_id: 7 })]]);
  await s.ctx.turnTab(s.body);
  uiRecordPart(s.body, "고른 과정");
  const box = uiAll(s.body).find((e) => e.tag === "details" && uiText(e).includes("고른 과정 보기"));
  box.open = true; await box.listeners.toggle(); await tick(5);
  const items = uiAll(box).filter((e) => e.className === "ac2-item").map(uiText);
  assert.ok(items[0].includes("입력에 나온 대상의 현재 사실") && !items[0].includes("등수 합"), items[0]);
  assert.ok(items[1].includes("다시 나온 대상의 지난 장면") && !items[1].includes("등수 합"), items[1]);
  assert.ok(items[2].includes("등수 합 4") && items[2].includes("비밀"), items[2]);
  uiNoNull(s.body);
});

test("this turn: how Go chose is read only when opened, a page at a time, with each candidate's result as stored", async () => {
  const rows = [
    { id: "M7", turn: 4, kind: "fact", rank: 3, size: 21, result: "taken" },
    { id: "M2", turn: 1, kind: "view", rank: 5, size: 30, secret: true, result: "taken" },
    { id: "M9", turn: 2, kind: "event", rank: 8, size: 400, result: "over_ceiling" },
    { id: "M11", turn: 6, kind: "fact", rank: 9, result: "parent_not_taken" },
    { id: "M12", turn: 7, kind: "event", rank: 12, size: 50, result: "contrast_removed" }];
  const pages = [];
  const trace = (body, path) => {
    const q = new URL("http://x" + path).searchParams;
    pages.push([q.get("delivery_id"), q.get("row_cursor"), q.get("row_limit")]);
    const from = Number(q.get("row_cursor")), to = Math.min(rows.length, from + 3); // the backend may give fewer than asked
    return OK({ chat: "A", delivery: { id: 101, row_total: rows.length, trace: rows.slice(from, to), next_cursor: to < rows.length ? to : null } });
  };
  const s = uiSim([["/v2/deliveries/candidates", trace], ["/v2/deliveries/latest", OK({ ...GIVEN, delivery_id: 101 })]]);
  await s.ctx.turnTab(s.body);
  await tick(5);
  // UI v3: 한눈에 counts why each record went in over the same stored trace, in
  // pages of 100 (왜 골랐나요, its own read). The candidate list of 고른 과정
  // (pages of 50) is still read only when it is opened.
  const listPages = () => pages.filter((p) => p[2] === "50");
  assert.deepStrictEqual(s.calls.map((c) => c.path).filter((p) => !p.includes("row_limit=100")), ["/v2/deliveries/latest?chat_id=A"], "nothing read before it is opened");
  assert.ok(s.calls.every((c) => c.method === "GET"));
  uiRecordPart(s.body, "고른 과정");
  await tick(5);
  const box = uiAll(s.body).find((e) => e.tag === "details" && uiText(e).includes("고른 과정 보기"));
  assert.ok(box);
  assert.deepStrictEqual(listPages(), [], "the list is not read by showing its part, only by opening it");
  assert.ok(!uiText(box).includes("M7") && !uiText(box).includes("후보 5개 중"), "no candidate is drawn before it is opened");
  box.open = true; await box.listeners.toggle(); await tick(5);
  box.open = false; await box.listeners.toggle(); box.open = true; await box.listeners.toggle(); await tick(5);
  assert.deepStrictEqual(listPages(), [["101", "0", "50"]], "opened twice, read once");
  let t = uiText(box);
  assert.ok(t.includes("후보 5개 중 3개"), t);
  assert.ok(t.includes("M7") && t.includes("넣음") && t.includes("순위에서 밀림") && t.includes("비밀"), t);
  assert.ok(!t.includes("예산에 걸려"), "a candidate pushed out at the first fill is not shown as a budget failure: " + t);
  const pushedTag = uiAll(box).find((e) => e.className === "ac2-tag" && uiText(e) === "순위에서 밀림");
  assert.ok(pushedTag && !pushedTag["data-tone"], "no warning colour on a pushed-out candidate");
  assert.ok(t.includes("처음 예산을 채울 때 자리가 없던 기억") && !t.includes("다시 채우지 않아요"), "only what this page shows is explained: " + t);
  assert.ok(!t.includes("M11"), "the second page is not read yet");
  await s.btn("더 보기", box).listeners.click(); await tick(5);
  assert.deepStrictEqual(listPages()[1], ["101", "3", "50"], "the next page starts where the backend said");
  t = uiText(box);
  assert.ok(t.includes("후보 5개 중 5개") && t.includes("근거 사건이 안 들어가 빠짐") && t.includes("장면 대비 단계에서 빠짐"), t);
  assert.ok(t.includes("장면 대비로 뺀 자리는 다른 기억으로 다시 채우지 않아요") && t.includes("처음 예산을 채울 때 자리가 없던 기억"), "a removal seen on a later page is explained too: " + t);
  const m11 = uiAll(box).find((e) => e.className === "ac2-item" && uiText(e).includes("M11"));
  assert.ok(!/\d+자/.test(uiText(m11)), "no size is shown where Go did not compute one");
  assert.ok(!uiText(m11).includes("비밀"), "no secret mark is shown where Go did not compute one");
  assert.ok(!uiAll(box).some((e) => e.tag === "button" && uiText(e) === "더 보기"), "no more pages");
  uiNoNull(s.body);
});
test("this turn: a failed read of how Go chose says so and can be asked again from the same page", async () => {
  const rows = [{ id: "M7", turn: 4, kind: "fact", rank: 3, size: 21, result: "taken" }, { id: "M9", turn: 2, kind: "event", rank: 8, size: 400, result: "over_ceiling" }];
  const asked = [];
  let fail = true;
  const trace = (body, path) => {
    const q = new URL("http://x" + path).searchParams;
    // UI v3: 한눈에's count of why each went in (pages of 100) is not the list under test
    if (q.get("row_limit") === "100") return OK({ chat: "A", delivery: { id: 101, row_total: 2, trace: rows, next_cursor: null } });
    assert.strictEqual(q.get("row_limit"), "50");
    asked.push(q.get("row_cursor"));
    if (fail) { fail = false; return { ok: false, status: 500, code: "store_failed" }; }
    const from = Number(q.get("row_cursor"));
    if (from === 1 && asked.length === 3) return { ok: false, status: 500, code: "store_failed" };
    return OK({ chat: "A", delivery: { id: 101, row_total: 2, trace: rows.slice(from, from + 1), next_cursor: from + 1 < 2 ? from + 1 : null } });
  };
  const s = uiSim([["/v2/deliveries/candidates", trace], ["/v2/deliveries/latest", OK({ ...GIVEN, delivery_id: 101 })]]);
  await s.ctx.turnTab(s.body);
  uiRecordPart(s.body, "고른 과정");
  const box = uiAll(s.body).find((e) => e.tag === "details" && uiText(e).includes("고른 과정 보기"));
  box.open = true; await box.listeners.toggle(); await tick(5);
  assert.ok(uiText(box).includes("고른 과정 기록을 읽지 못했어요"), "a read failure, not a save failure: " + uiText(box));
  assert.ok(!uiText(box).includes("저장하지 못했어요"));
  await s.btn("다시 시도", box).listeners.click(); await tick(5);
  assert.ok(uiText(box).includes("M7") && uiText(box).includes("후보 2개 중 1개"));
  await s.btn("더 보기", box).listeners.click(); await tick(5);
  assert.ok(uiText(box).includes("M7") && uiText(box).includes("고른 과정 기록을 읽지 못했어요"), "rows already shown stay");
  await s.btn("다시 시도", box).listeners.click(); await tick(5);
  assert.deepStrictEqual(asked, ["0", "0", "1", "1"], "each retry asks the same page again");
  assert.ok(uiText(box).includes("M9") && uiText(box).includes("후보 2개 중 2개"));
  uiNoNull(s.body);
});
test("this turn: no request yet, a failed generation, and a request that found nothing", async () => {
  let reply = { chat: "A", none: true, generation: { key: "generation", state: "failed", count: 0, detail: "", turn: 3, next_at: "2026-10-28T12:05:00Z" } };
  const s = uiSim([["/v2/deliveries/latest", () => OK(JSON.parse(JSON.stringify(reply)))]]);
  await s.ctx.turnTab(s.body);
  let t = uiText(s.body);
  assert.ok(t.includes("아직 기억을 넣지 않았어요") && t.includes("기억 만들지 못함") && t.includes("다음 시도"), t);
  assert.strictEqual(s.items().length, 0);
  uiNoNull(s.body);
  reply = { ...GIVEN, items: 0, chars: 0, secret_chars: 0, block: "", memories: [], warning: "", generation: null };
  await s.btn("새로고침").listeners.click();
  // UI v3: 한눈에 (no generation card), 고른 과정 (nothing fitted), 보낸 글 (no block)
  t = uiText(s.body);
  assert.ok(t.includes("기억 0개를 넣었어요") && !t.includes("기억 만들기"), t);
  uiRecordPart(s.body, "고른 과정");
  t = uiText(s.body);
  assert.ok(t.includes("맞는 기억이 없어 넣지 않았어요") && !t.includes("기억 만들기"), t);
  assert.strictEqual(s.items().length, 0);
  uiRecordPart(s.body, "보낸 글");
  t = uiText(s.body);
  assert.ok(t.includes("이 기록에는 보낸 글이 남아 있지 않아요") && !t.includes("보낸 글 그대로") && !t.includes("넣은 원문 그대로 보기") && !t.includes("기억 만들기"), t);
  uiNoNull(s.body);
});

test("this turn: previous-turn query use comes from Go, including absent historical evidence", async () => {
  for (const [used, label] of [[true, "사용"], [false, "사용 안 함"], [undefined, "미관측"]]) {
    const reply = { ...GIVEN, recent_query_used: used, warning: used === false ? "recent_query_vector_failed" : "" };
    const s = uiSim([["/v2/deliveries/latest", OK(reply)]]);
    await s.ctx.turnTab(s.body);
    assert.ok(uiText(s.body).includes("직전 턴 질의" + label), uiText(s.body));
    if (used === false) assert.ok(uiText(s.body).includes("직전 턴 질의 실패, 입력 유사도와 최근 순서"));
    assert.deepStrictEqual(s.calls.map((c) => c.path), ["/v2/deliveries/latest?chat_id=A"]);
    uiNoNull(s.body);
  }
});

test("this turn: a failed request shows the error and a way to ask again", async () => {
  const s = uiSim([["/v2/deliveries/latest", { ok: false, status: 0, kind: "connect_failed" }]]);
  await s.ctx.turnTab(s.body);
  assert.ok(uiText(s.body).includes("연결할 수 없어요") && s.btn("새로고침"), uiText(s.body));
  uiNoNull(s.body);
});

test("memories: a row shows its sub-kind and opens the stored details (FIX1 fields)", async () => {
  const list = { total: 3, memories: [
    { id: "F1", turn: 4, kind: "fact", body: "리나는 매일 밤 보고한다", about: "리나", mode: "의무", to: ["기사단장"], terms: "해가 진 뒤", status: "open", q: "매일 밤 보고하게", at: "E1", date: "Day 3", when: "새벽", when_from: "at" },
    { id: "V1", turn: 5, kind: "view", body: "리나는 그가 거짓말한다고 믿는다", owner: "리나", aspect: "belief", basis: { via: "추론", from: "하인" , confidence: "중간" }, affect: { intensity: "강함", persistence: "남음" }, differs: "unknown", date: "Day 4", when: "Day 4", when_from: "turn" },
    { id: "E1", turn: 6, kind: "event", body: "리나가 열쇠를 건넸다", outcome: "success", roles: { actor: ["리나"], target: ["카일"], object: ["열쇠"] }, time: "새벽" }] };
  const s = uiSim([["/v2/memories", OK(list)]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  const rows = s.items();
  assert.ok(uiText(rows[0]).includes("의무") && uiText(rows[1]).includes("믿음"), "the fact mode and view aspect as tags");
  for (const i of [0, 1, 2]) await s.btn("자세히", s.items()[i]).listeners.click();
  const [f, v, e] = s.items().map(uiText);
  assert.ok(f.includes("근거 원문, “매일 밤 보고하게”") && f.includes("대상, 기사단장") && f.includes("조건, 해가 진 뒤") && f.includes("상태, 미이행"), f);
  assert.ok(v.includes("아는 경로, 추론, 하인에게서, 확신 중간") && v.includes("감정의 세기, 강함, 남음") && v.includes("사실과 같은지 몰라요"), v);
  assert.ok(e.includes("결과, 성공") && e.includes("한 사람, 리나") && e.includes("받은 사람, 카일") && e.includes("물건, 열쇠") && e.includes("때, 새벽"), e);
  assert.ok(!e.includes("장소,") && !e.includes("범위,"), "fields it does not have stay out");
  // C12: when it happened and where that came from, and the recorded date
  assert.ok(f.includes("일어난 때, 새벽 (근거 사건의 때)") && f.includes("근거 사건, E1") && f.includes("기록된 날, Day 3"), f);
  assert.ok(v.includes("일어난 때, Day 4 (기록된 날로 채움)") && v.includes("기록된 날, Day 4"), v);
  uiNoNull(s.body);
});

test("memories: a memory opens its own turn text and what it points to, read from Go only when asked, a page at a time", async () => {
  const list = { total: 2, memories: [
    { id: "M42", turn: 4, turn_id: 7, kind: "view", body: "리나는 카일을 의심한다", owner: "리나" },
    { id: "M43", turn: 5, kind: "fact", body: "옛 기록" },
    { id: "M44", turn: 6, turn_id: 9, kind: "event", body: "지워진 기록" }] };
  const asked = [];
  const detail = (b, path) => {
    const q = new URL("http://x" + path).searchParams;
    asked.push([q.get("turn_id"), q.get("id"), q.get("cursor")]);
    if (q.get("id") === "M44") return { ok: false, status: 404, code: "memory_not_found" };
    if (!q.get("cursor")) return OK({ id: "M42", turn_id: 7, turn: 4, inherited: false, labels: { N1: "카일" },
      memory: { id: "M42", kind: "view", body: "리나는 카일을 의심한다" },
      source: { members: [{ key: "u1", data: "카일, 어젯밤 어디 있었어?" }], responses: [{ key: "a1", data: "카일은 대답을 피했다." }] },
      related: [{ kind: "reference", field: "at", id: "M40", status: "available", memory: { id: "M40", body: "카일이 밤에 성을 나갔다" }, secret: true },
        { kind: "reference", field: "was.0", id: "M12", status: "deleted" }],
      next_cursor: "refs:2" });
    return OK({ id: "M42", turn_id: 7, turn: 4, labels: { N1: "카일" }, source: {}, related: [{ kind: "awareness", id: "9", status: "available", awareness: { who: "N1", kind: "unaware" } }], next_cursor: null });
  };
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/detail", detail]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  assert.ok(!s.calls.some((c) => c.path.startsWith("/v2/memories/detail")), "nothing read before it is asked");
  const [first, second, third] = s.items();
  assert.ok(!uiAll(second).some((e) => e.tag === "button" && uiText(e) === "원문/근거"), "a memory without a turn locator offers no button");
  await s.btn("원문/근거", first).listeners.click(); await tick(5);
  let t = uiText(s.items()[0]);
  assert.ok(t.includes("4턴에서 만든 기억") && t.includes("카일, 어젯밤 어디 있었어?") && t.includes("카일은 대답을 피했다."), "the turn's own text: " + t);
  assert.ok(t.includes("근거 사건, M40") && t.includes("카일이 밤에 성을 나갔다") && t.includes("비밀"), t);
  assert.ok(t.includes("이전 값, M12") && t.includes("지워짐"), t);
  assert.ok(!t.includes("카일 모름"), "the second page is not read yet");
  await s.btn("더 보기", s.items()[0]).listeners.click(); await tick(5);
  t = uiText(s.items()[0]);
  assert.ok(t.includes("누가 아는가") && t.includes("카일 모름"), "names come from Go's labels: " + t);
  assert.deepStrictEqual(asked, [["7", "M42", null], ["7", "M42", "refs:2"]]);
  await s.btn("원문/근거", s.items().find((e) => uiText(e).includes("지워진 기록"))).listeners.click(); await tick(5);
  t = uiText(s.items().find((e) => uiText(e).includes("지워진 기록")));
  assert.ok(t.includes("이 기억을 찾지 못했어요") && t.includes("다시 시도"), t);
  uiNoNull(s.body);
});
test("memories: an inherited memory's place is told apart from where it was made; allow-to and a link's out-of-scope end are named", async () => {
  const list = { total: 1, memories: [{ id: "M50", turn: 1, turn_id: 3, kind: "fact", body: "물려받은 사실", inherited: true }] };
  const detail = () => OK({ id: "M50", turn_id: 3, turn: 1, source_turn: 7, source_session: "chat:P", inherited: true, labels: { N2: "도윤" },
    source: { members: [{ key: "u", data: "부모 채팅 입력" }], responses: [] },
    related: [{ kind: "awareness", id: "4", status: "available", awareness: { who: "N2", kind: "allow_to" } },
      { kind: "link", id: "L9", status: "available", link: { from: "M50", rel: "causes", to: "M77" }, endpoints: [{ field: "from", id: "M50", status: "available" }, { field: "to", id: "M77", status: "out_of_scope" }] }],
    next_cursor: null });
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/detail", detail]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("원문/근거", s.items()[0]).listeners.click(); await tick(5);
  const t = uiText(s.items()[0]);
  assert.ok(t.includes("이 채팅 1턴 자리") && t.includes("부모 채팅의 기록에서 물려받음") && !t.includes("1턴에서 만든 기억"), "not told as made in this chat's turn: " + t);
  assert.ok(t.includes("도윤 알려도 됨") && !t.includes("allow_to"), t);
  assert.ok(t.includes("원인, M50 → M77 (M77 이 채팅 범위 밖)"), t);
  uiNoNull(s.body);
});
test("memories: kind tabs with counts; one kind is asked of Go and its groups are headed (facts by mode, subjective memories by whose)", async () => {
  const kinds = { event: 1, fact: 2, view: 2, person: 4 };
  const pages = {
    "": [{ id: "E1", turn: 2, kind: "event", body: "리나가 왔다" }, { id: "F1", turn: 2, kind: "fact", body: "리나는 지쳤다", mode: "상태" }, { id: "F2", turn: 1, kind: "fact", body: "리나는 약사다", mode: "상태" }],
    fact: [{ id: "F1", turn: 2, kind: "fact", body: "리나는 지쳤다", mode: "상태" }, { id: "F2", turn: 1, kind: "fact", body: "리나는 약사다", mode: "상태" }],
    view: [{ id: "V1", turn: 1, kind: "view", body: "도윤은 리나를 믿는다", owner: "도윤", aspect: "belief" }, { id: "V2", turn: 1, kind: "view", body: "리나는 고맙다", owner: "리나", aspect: "emotion" }] };
  const s = uiSim([["/v2/memories", (b, path) => { const k = (path.match(/[?&]kind=(\w+)/) || [])[1] || ""; return OK({ total: pages[k].length, kinds, memories: pages[k] }); }]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  const tabs = () => uiAll(s.body).filter((e) => e.className === "ac2-kind");
  const heads = () => uiAll(s.body).filter((e) => e.className === "ac2-group").map(uiText);
  assert.deepStrictEqual(tabs().map(uiText), ["전체5", "사건1", "사실2", "주관 기억2", "이름별4"], "전체 counts the three kinds, not the by-name view");
  assert.deepStrictEqual(heads(), ["2턴", "1턴"], "all of them headed by turn");
  assert.ok(!s.calls[0].path.includes("kind="), s.calls[0].path);
  await tabs()[3].listeners.click();
  assert.ok(s.calls.at(-1).path.includes("&kind=view"), s.calls.at(-1).path);
  assert.deepStrictEqual(heads(), ["도윤의 기억", "리나의 기억"]);
  assert.strictEqual(s.items().length, 2);
  assert.ok(uiText(s.items()[0]).includes("주관 기억") && uiText(s.items()[0]).includes("믿음"));
  assert.strictEqual(tabs()[3].getAttribute("aria-pressed"), "true");
  await tabs()[2].listeners.click();
  assert.deepStrictEqual(heads(), ["상태"], "one heading for a group, not one per row");
  uiNoNull(s.body);
});

test("memories: a fact whose slots were changed by later records is tagged '일부 바뀜' with the slots; one without is not", async () => {
  const kinds = { event: 0, fact: 2, view: 0, person: 0 };
  const s = uiSim([["/v2/memories", () => OK({ total: 2, kinds, replaced: 0, memories: [
    { id: "F1", turn: 1, kind: "fact", body: "리나는 상인이다", mode: "상태", changed: ["소지금", "위치"] },
    { id: "F2", turn: 1, kind: "fact", body: "마을은 북쪽에 있다", mode: "세계 규칙", changed: [] }] })]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  assert.ok(uiText(s.items()[0]).includes("일부 바뀜: 소지금, 위치"), uiText(s.items()[0]));
  assert.ok(!uiText(s.items()[1]).includes("일부 바뀜"));
});

test("memories: C14 이름별 is asked of Go, one name tab at a time with its type and folded parts, its changed values first (user 11-09); replaced values are counted and marked", async () => {
  const kinds = { event: 1, fact: 3, view: 1, person: 3 };
  const F1 = { id: "F1", turn: 2, kind: "fact", body: "리나는 약국을 그만뒀다", mode: "상태", about: "리나", person: "리나" };
  const V1 = { id: "V1", turn: 1, kind: "view", body: "리나는 떠나려 한다", owner: "리나", about: "도윤", aspect: "goal", person: "리나" };
  const W1 = { id: "W1", turn: 1, kind: "fact", body: "마을에서는 밤에 문을 닫는다", mode: "세계 규칙" };
  const people = [{ name: "리나", ref: "N1", type: "person", count: 2, changes: 2 }, { name: "성검", ref: "N7", type: "thing", count: 0, changes: 1 }, { name: "", ref: "", type: "", count: 1, changes: 0 }];
  const changes = {
    N1: [{ turn: 1, id: "F9", slot: "상태", value: "리나는 약사다", replaced: true }, { turn: 2, id: "E2", slot: "소지품", before: "없음", value: "성검", event: "리나가 성검을 뽑았다" }],
    N7: [{ turn: 2, id: "E3", slot: "상태", before: "빛남", value: "금 감", delta: "", event: "성검이 마왕의 검과 부딪쳤다" }], "": [] };
  const s = uiSim([["/v2/memories", (b, path) => {
    const q = new URLSearchParams(path.split("?")[1]);
    if (q.get("kind") !== "person") return OK({ total: 1, kinds, replaced: 0, memories: [{ id: "F9", turn: 1, kind: "fact", body: "리나는 약사다", mode: "상태", replaced: true }] });
    if (!q.has("person")) return OK({ total: 3, kinds, replaced: 1, people, memories: [F1, V1, W1] });
    const who = q.get("person");
    const mine = who === "N1" ? [F1, V1] : who === "" ? [W1] : [];
    const parts = who === "N1" ? [{ name: "상태", count: 1 }, { name: "주관 기억", count: 1 }] : who === "" ? [{ name: "세계 규칙", count: 1 }] : [];
    return OK({ total: mine.length, kinds, replaced: 1, people, parts, changes: changes[who], memories: mine });
  }]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  const tabs = () => uiAll(s.body).filter((e) => e.className === "ac2-kind");
  const heads = () => uiAll(s.body).filter((e) => e.className === "ac2-group").map(uiText);
  const folds = () => uiAll(s.body).filter((e) => e.className === "ac2-fold");
  assert.ok(uiText(s.items()[0]).includes("바뀐 값"), "a replaced value is marked where it is listed");
  await tabs()[4].listeners.click();
  await tick(5);
  const last = new URLSearchParams(s.calls.at(-1).path.split("?")[1]);
  assert.strictEqual(last.get("kind"), "person");
  assert.strictEqual(last.get("person"), "N1", "the first name Go lists is shown first, asked by its reference: " + s.calls.at(-1).path);
  assert.deepStrictEqual(tabs().slice(5).map(uiText), ["리나 인물2", "성검 물건0", "특정 이름 없음(세계 규칙 등)1"], "a tab per name with its type, with Go's counts");
  assert.strictEqual(tabs()[5].getAttribute("aria-pressed"), "true");
  assert.strictEqual(tabs()[6].getAttribute("title"), "바뀐 값 1개");
  assert.strictEqual(tabs()[7].getAttribute("title"), null, "no changes, no title");
  assert.deepStrictEqual(heads(), ["바뀐 값 2개", "상태 1개", "주관 기억 1개"], "its changed values first, then one name's parts, counted by Go");
  assert.strictEqual(folds().length, 3);
  assert.ok(folds().every((f) => !f.open), "parts start folded");
  assert.strictEqual(s.items().length, 2, "only that person's memories");
  assert.ok(uiText(folds()[2]).includes("리나는 떠나려 한다"), "a view is inside its part's box");
  const rowsOf = (f) => uiAll(f).filter((e) => e.className === "ac2-item ac2-change").map(uiText);
  assert.deepStrictEqual(rowsOf(folds()[0]), ["1턴, 상태리나는 약사다 (나중 기록으로 바뀐 옛 값)", "2턴, 소지품없음 → 성검리나가 성검을 뽑았다"], "oldest first: the replaced value, then before → value with its event");
  assert.ok(uiText(s.body).includes("새 값으로 바뀐 옛 기억 1개는 각 이름의 \"바뀐 값\"에서 볼 수 있어요"), uiText(s.body));
  assert.ok(!uiText(s.items()[0]).includes("바뀐 값"));
  await tabs()[6].listeners.click();
  await tick(5);
  assert.strictEqual(new URLSearchParams(s.calls.at(-1).path.split("?")[1]).get("person"), "N7");
  assert.deepStrictEqual(heads(), ["바뀐 값 1개"], "a thing with changes only: its changes, no empty-list note");
  assert.deepStrictEqual(rowsOf(folds()[0]), ["2턴, 상태빛남 → 금 감성검이 마왕의 검과 부딪쳤다"]);
  assert.ok(!uiText(s.body).includes("아직 없어요"), uiText(s.body));
  await tabs()[7].listeners.click();
  await tick(5);
  assert.strictEqual(new URLSearchParams(s.calls.at(-1).path.split("?")[1]).get("person"), "", "what is about nobody has its own tab");
  assert.deepStrictEqual(heads(), ["세계 규칙 1개"]);
  assert.strictEqual(s.items().length, 1);
  await tabs()[0].listeners.click(); // the kind is kept across screens: leave 전체
  uiNoNull(s.body);
});

test("memories: a row edits and deletes in place; several are chosen and deleted at once, inherited ones cannot be", async () => {
  const s = uiSim([["/v2/memories", OK(MEMS)], ["/v2/memories/delete", OK({ status: "ok" })], ["/v2/memories/edit", OK({ status: "ok" })]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  const rows = s.items();
  assert.ok(uiText(rows[0]).includes("사건") && uiText(rows[1]).includes("비밀") && uiText(rows[2]).includes("물려받음"));
  assert.ok(!s.btn("삭제", rows[2]) && !s.btn("수정", rows[2]), "an inherited memory is read only");
  await s.btn("자세히", rows[0]).listeners.click();
  assert.ok(uiText(s.items()[0]).includes("상태 닫힘 → 열림"));
  await s.btn("삭제", s.items()[0]).listeners.click();
  assert.ok(uiText(s.confirm()).includes("이 기억을 지울까요"));
  await s.btn("삭제", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/memories/delete"), [{ chat_id: "A", id: "M1" }]);
  assert.strictEqual(s.items().length, 2, "the deleted row is gone");
  await s.btn("여러 개 고르기").listeners.click();
  await tick(5);
  const boxes = s.items().flatMap((row) => uiAll(row).filter((e) => e.tag === "input" && e.type === "checkbox"));
  assert.strictEqual(boxes.length, MEMS.memories.length, "one row checkbox per memory, apart from group selection");
  assert.ok(boxes[2].disabled, "an inherited memory cannot be chosen");
  assert.ok(s.btn("고른 기억 0개 지우기").disabled);
  boxes[0].checked = true; boxes[0].listeners.change(); boxes[1].checked = true; boxes[1].listeners.change();
  await s.btn("고른 기억 2개 지우기").listeners.click();
  assert.ok(uiText(s.confirm()).includes("고른 기억 2개를 지울까요"));
  await s.btn("삭제", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/memories/delete").at(-1), { chat_id: "A", ids: ["M1", "M2"] });
  uiNoNull(s.body);
});

test("changing a memory selection invalidates an open bulk deletion", async () => {
  const memories = [{ id: "M1", turn: 1, kind: "fact", body: "첫 기억" }, { id: "M2", turn: 2, kind: "fact", body: "둘째 기억" }];
  const s = uiSim([["/v2/memories", OK({ total: 2, memories })], ["/v2/memories/delete", OK({ remade: [] })]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("여러 개 고르기").listeners.click(); await tick(5);
  const picks = s.items().map((row) => uiAll(row).find((e) => e.type === "checkbox"));
  picks[0].checked = true;
  picks[0].listeners.change();
  await s.btn("고른 기억 1개 지우기").listeners.click();
  const stale = s.btn("삭제", s.confirm());
  picks[1].checked = true;
  picks[1].listeners.change();
  assert.strictEqual(s.confirm(), undefined);
  await stale.listeners.click();
  assert.ok(!s.calls.some((c) => c.path === "/v2/memories/delete"));
});

test("bugfix C #1: bulk deletion reloads the list with HTMLCollection-shaped children", async () => {
  const memories = [{ id: "M1", turn: 1, kind: "fact", body: "지울 첫 기억" }, { id: "M2", turn: 2, kind: "fact", body: "지울 둘째 기억" }, { id: "M3", turn: 3, kind: "fact", body: "남길 기억" }];
  let deleted = false;
  const s = uiSim([["/v2/memories", () => { const rows = deleted ? memories.slice(2) : memories; return OK({ total: rows.length, memories: rows }); }],
    ["/v2/memories/delete", (body) => { assert.deepStrictEqual(body, { chat_id: "A", ids: memories.slice(0, 2).map((m) => m.id) }); deleted = true; return OK({ remade: [] }); }]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("여러 개 고르기").listeners.click(); await tick(5);
  for (const row of s.items().slice(0, 2)) { const pick = uiAll(row).find((e) => e.type === "checkbox"); pick.checked = true; pick.listeners.change(); }
  await s.btn("고른 기억 2개 지우기").listeners.click();
  const confirmation = s.confirm(), slot = confirmation.parent, children = slot.children;
  // This boundary has iterable, indexed DOM children, with no Array methods.
  slot.children = { ...children, length: children.length, item: (i) => children[i] || null, [Symbol.iterator]: () => children[Symbol.iterator]() };
  assert.strictEqual(slot.children.includes, undefined);
  assert.strictEqual(slot.children.map, undefined);
  const reads = s.calls.filter((c) => c.path.startsWith("/v2/memories?")).length;
  await s.btn("삭제", confirmation).listeners.click();
  assert.strictEqual(s.calls.filter((c) => c.path.startsWith("/v2/memories?")).length, reads + 1, "the list is read again after deletion");
  assert.deepStrictEqual(s.items().map(uiText).map((text) => text.includes(memories[2].body)), [true], "the remaining row is drawn");
  assert.strictEqual(s.confirm(), undefined, "the completed confirmation closes");
  assert.strictEqual(vm.runInContext("pluginErrors.length", s.ctx), 0, "no refresh error was swallowed");
  uiNoNull(s.body);
});

test("memories: C18 a card pins or suppresses its memory through Go and shows the flag; an inherited memory has neither; a failed write keeps the flag", async () => {
  const list = { total: 3, memories: [{ id: "M1", turn: 3, kind: "fact", body: "리나는 약사다", mode: "상태" },
    { id: "M2", turn: 2, kind: "fact", body: "리나는 겁이 많다", mode: "성향", hold: "mute" },
    { id: "M3", turn: 1, kind: "fact", body: "부모 채팅의 사실", inherited: true, hold: "pin" }] };
  let fail = false;
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/hold", (b) => fail ? { ok: false, status: 500, code: "store_failed" } : OK({ status: "ok", hold: b.hold, changed: true })]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  const rows = () => s.items();
  assert.ok(uiText(rows()[1]).includes("억제") && s.btn("억제 풀기", rows()[1]) && s.btn("고정", rows()[1]));
  assert.ok(uiText(rows()[2]).includes("고정") && !s.btn("고정 풀기", rows()[2]) && !s.btn("고정", rows()[2]) && !s.btn("억제", rows()[2]), "an inherited memory shows its flag, read only");
  await s.btn("고정", rows()[0]).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/memories/hold"), [{ chat_id: "A", id: "M1", hold: "pin" }]);
  assert.ok(uiText(rows()[0]).includes("고정 풀기") && uiText(rows()[0]).includes("다시 만들면 고정이 풀려요"), uiText(rows()[0]));
  await s.btn("고정 풀기", rows()[0]).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/memories/hold").at(-1), { chat_id: "A", id: "M1", hold: "" });
  fail = true;
  await s.btn("억제 풀기", rows()[1]).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/memories/hold").at(-1), { chat_id: "A", id: "M2", hold: "" });
  assert.ok(s.btn("억제 풀기", rows()[1]), "a failed write keeps the shown flag");
  fail = false;
  await s.btn("억제 풀기", rows()[1]).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/memories/hold").at(-1), { chat_id: "A", id: "M2", hold: "" }, "the kept flag is still the one released");
  assert.ok(s.btn("억제", rows()[1]) && !uiText(rows()[1]).includes("억제 풀기"));
  uiNoNull(s.body);
});

test("memories: stored turns are read only; remaking a turn asks first and names the cost", async () => {
  const turns = { total: 2, turns: [{ turn: 2, user: "들어가자", reply: "문이 열렸다", memories: 3, state: "made" }, { turn: 1, user: "안녕", reply: "반가워", memories: 0, state: "failed", inherited: true }] };
  const s = uiSim([["/v2/chats/turns", OK(turns)], ["/v2/memories/turn/remake", OK({ status: "ok" })], ["/memory/turn/clear", OK({ status: "ok" })]]);
  s.ctx.setSub("turns");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  const rows = s.items();
  assert.ok(uiText(rows[0]).includes("만듦") && uiText(rows[1]).includes("실패") && uiText(rows[1]).includes("부모 채팅에서 읽음"));
  assert.ok(!uiAll(s.body).some((e) => e.tag === "textarea" || (e.tag === "input" && e.type !== "number")), "the texts cannot be edited");
  assert.ok(!s.btn("이 턴 다시 만들기", rows[1]), "a turn read from the parent has no actions");
  await s.btn("이 턴 다시 만들기", rows[0]).listeners.click();
  assert.ok(uiText(s.confirm()).includes("비용이 들어요"));
  assert.strictEqual(s.posts("/v2/memories/turn/remake").length, 0, "nothing before the confirmation");
  await s.btn("다시 만들기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/memories/turn/remake"), [{ chat_id: "A", turn: 2 }]);
  assert.ok(!s.btn("이 턴 기억 지우기", s.items()[0]), "the current UI has one remake action after deletion also triggers regeneration");
  assert.strictEqual(s.posts("/memory/turn/clear").length, 0);
  uiNoNull(s.body);
});

test("memories: a turn off in the host (disabled / OOC) shows its badge and notice, and has no remake button", async () => {
  const turns = { total: 2, turns: [{ turn: 2, user: "(OOC) 잠깐", reply: "네", memories: 0, state: "none", off: true }, { turn: 1, user: "안녕", reply: "반가워", memories: 1, state: "made" }] };
  const s = uiSim([["/v2/chats/turns", OK(turns)]]);
  s.ctx.setSub("turns");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  const rows = s.items();
  assert.ok(uiText(rows[0]).includes("사용 안 함(OOC)") && uiText(rows[0]).includes("사용 안 함(OOC)으로 꺼진 턴이라 기억을 만들지 않아요"), uiText(rows[0]));
  assert.ok(!s.btn("이 턴 다시 만들기", rows[0]), "an off turn has no remake");
  assert.ok(s.btn("이 턴 다시 만들기", rows[1]) && !uiText(rows[1]).includes("사용 안 함"), "an on turn is unchanged");
  const turnOff = vm.runInContext("ERR_TEXT.turn_off", s.ctx);
  assert.ok(typeof turnOff === "string" && turnOff.includes("사용 안 함(비활성화/OOC)"), String(turnOff));
  assert.strictEqual(s.posts("/v2/memories/turn/remake").length, 0);
  uiNoNull(s.body);
});

test("memories: failed turns have no separate remake button; the turns screen points to the cold start (1.6 REQ-v2 7.3)", async () => {
  const turns = { total: 1, turns: [{ turn: 1, user: "안녕", reply: "반가워", memories: 0, state: "failed" }] };
  const s = uiSim([["/v2/chats/turns", OK(turns)]]);
  s.ctx.setSub("turns");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  assert.ok(!s.btn("실패한 턴 다시 만들기"), "one cold start button only");
  assert.ok(uiText(s.body).includes("콜드 스타트"), uiText(s.body));
  assert.strictEqual(s.posts("/v2/memories/turn/remake-failed").length, 0);
  uiNoNull(s.body);
});

test("memories: the body screen shows the switches, each person's state and facts, and sends records and settings (1.0 E09/E10)", async () => {
  const spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: true };
  let view = { cycle_tracking_enabled: false, automatic_pregnancy_enabled: false, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, people: [] };
  const intensity = { cramps: 1, premenstrual: 2, nausea: 0, pregnancy_discomfort: 3, recovery_speed: 3 };
  const person = { who: "N1", name: "리나", spec, intensity, state: { cycle_wheel: { length: 28, current_day: 6, slots: [] }, recovery_progress: { day: 4, total_days: 59 }, cause_unknown: true, lines: ["- body 리나 [calculated, private, not known to anyone]: on Day 5 cycle day 6",
    "[Archive Center: body tendencies — modeled]", "- body tendency 리나 [felt by her]: menstrual (cycle day 6) — mild cramps, fatigue"] },
    facts: [{ id: 1, kind: "period_start", day: "Day 0", user: false }, { id: 2, kind: "conception_exposure", day: "Day 3", scope: "flashback", user: false, partners: ["카일"], result: { status: "evaluated", implanted: false } },
      { id: 6, kind: "conception_exposure", day: "Day 5", user: false, partners: ["카일"], result: { status: "unknown", reason: "contraception_context_not_modeled", implanted: false } },
      { id: 7, kind: "conception_exposure", day: "Day 6", user: false, result: { status: "not_applicable", reason: "modeled_pregnancy_ongoing", implanted: false } },
      { id: 8, kind: "pregnancy_ended", day: "Day 7", user: false, outcome: "birth" },
      { id: 13, kind: "pregnancy_ended", day: "Day 300", user: false, outcome: "birth", child: "하늘", paternity: "confirmed", fathers: ["카일"], unaware: ["리나"] },
      { id: 14, kind: "child_named", day: "Day 303", user: false, child: "하늘" },
      { id: 10, kind: "conception_exposure", day: "Day 8", user: false, result: { status: "evaluated", implanted: false, contraception: "condom" } },
      { id: 11, kind: "emergency_contraception", day: "Day 9", user: false },
      { id: 12, kind: "conception_exposure", day: "Day 10", user: false, result: { status: "evaluated", implanted: false, contraception: "magic" } },
      { id: 3, kind: "recovery_started", day: "Day 4", user: true }] };
  const s = uiSim([["/v2/body", () => OK(view)], ["/v2/body/settings", (b) => { view = { ...view, ...b }; return OK(b); }], ["/v2/body/record", OK({ id: 9 })],
    ["/v2/body/record/delete", OK({ status: "ok" })], ["/v2/body/person", OK({ status: "ok" })]]);
  s.ctx.setSub("body");
  await s.ctx.memoriesTab(s.body); await tick(5);
  assert.ok(uiText(s.body).includes("꺼져 있어요"), uiText(s.body));
  const sw = uiAll(s.body).find((e) => e.id === "ac2-body-cycle");
  await sw.listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/settings"), [{ cycle_tracking_enabled: true, automatic_pregnancy_enabled: false, wait_for_latest_reply: false }]);
  assert.ok(uiText(s.body).includes("모든 채팅에 적용돼요"));
  // the wait for the latest reply goes with the other switches kept
  await uiAll(s.body).find((e) => e.id === "ac2-body-wait").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/settings")[1], { cycle_tracking_enabled: true, automatic_pregnancy_enabled: false, wait_for_latest_reply: true });
  await uiAll(s.body).find((e) => e.id === "ac2-body-cycle").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/settings")[2], { cycle_tracking_enabled: false, automatic_pregnancy_enabled: false, wait_for_latest_reply: true }, "another switch keeps the wait");
  await uiAll(s.body).find((e) => e.id === "ac2-body-cycle").listeners.click(); await tick(5);
  view = { ...view, people: [person] };
  await s.btn("새로고침").listeners.click(); await tick(5);
  const t = uiText(s.body);
  assert.ok(t.includes("리나") && t.includes("[calculated, private, not known to anyone]: on Day 5 cycle day 6") && !t.includes("- body 리나"), t);
  assert.ok(t.includes("6일차") && t.includes("28일 주기") && t.includes("잠김: 원인 모를 신체 변화"), t);
  view = { ...view, people: [{ ...person, state: { ...person.state, cause_unknown: false, recovery_progress: { active: true, day: 4, total_days: 59, elapsed_days: 4, effective_speed: 1, boundaries: [20, 40] } } }] };
  await s.btn("새로고침").click();
  assert.match(uiText(s.body), /4일차.*회복 기간 \(Go 계산\)59일/);
  view = { ...view, people: [person] }; await s.btn("새로고침").click();
  // the tendency line shows, its section header does not (1.1)
  assert.ok(t.includes("[felt by her]: menstrual (cycle day 6) — mild cramps, fatigue") && !t.includes("[Archive Center: body tendencies") && t.includes("몸 변화 경향 몫 3000자"), t);
  assert.ok(t.includes("Day 6, 임신 가능한 관계, 모형: 계산 안 함(모형 임신 중)"), t);
  assert.ok(t.includes("Day 7, 임신 끝남, 출산"), t);
  // a birth's child and father, and whose secret the father is (1.1)
  assert.ok(t.includes("Day 300, 임신 끝남, 출산, 아이 하늘, 아버지 카일, 비밀: 리나 모름"), t);
  assert.ok(t.includes("Day 303, 아이 이름, 아이 하늘"), t);
  // the method an exposure was drawn with, and emergency contraception
  assert.ok(t.includes("Day 8, 임신 가능한 관계, 모형: 착상 없음 (피임: 콘돔)") && t.includes("Day 9, 사후 피임") && t.includes("Day 10, 임신 가능한 관계, 모형: 착상 없음 (피임: 마법)"), t);
  assert.ok(uiAll(s.body).some((e) => e.tag === "option" && e.value === "emergency_contraception" && uiText(e) === "사후 피임"), "emergency contraception can be recorded");
  assert.strictEqual(uiAll(s.body).find((e) => e["aria-label"] === "회복 속도").value, "3");
  assert.ok(t.includes("Day 0, 월경 시작") && t.includes("Day 3, 임신 가능한 관계, 회상, 상대 카일, 모형: 착상 없음") && t.includes("Day 5, 임신 가능한 관계, 상대 카일, 모형: 계산 안 함(피임 언급)") && !t.includes("Day 5, 임신 가능한 관계, 상대 카일, 모형: 착상 없음") && t.includes("Day 4, 회복 시작, 직접 기록"), t);
  assert.strictEqual(uiAll(s.body).filter((e) => e.tag === "button" && uiText(e) === "지우기").length, 1, "only a fact recorded here is removed here");
  // record a fact
  const day = uiAll(s.body).find((e) => e["aria-label"] === "작중 날");
  day.value = " Day 7 ";
  await s.btn("기록").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/record"), [{ chat_id: "A", who: "N1", kind: "period_start", day: "Day 7" }]);
  // remove a recorded fact after asking
  await s.btn("지우기").listeners.click();
  assert.ok(uiText(s.confirm()).includes("회복 시작 기록을 지울까요"));
  assert.strictEqual(s.posts("/v2/body/record/delete").length, 0);
  await s.btn("지우기", s.confirm()).listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/record/delete"), [{ chat_id: "A", id: 3 }]);
  // settings go as numbers
  const cycle = uiAll(s.body).find((e) => e["aria-label"] === "주기(일)");
  cycle.value = "30";
  // the intensity drawn in Go shows and goes back as edited (1.1)
  const cramps = uiAll(s.body).find((e) => e["aria-label"] === "생리통");
  assert.strictEqual(cramps.value, "1");
  cramps.value = "3";
  await cramps.listeners.change();
  // a choice not saved yet survives a redraw
  cycle.listeners.input();
  await s.btn("새로고침").listeners.click(); await tick(5);
  assert.strictEqual(uiAll(s.body).find((e) => e["aria-label"] === "생리통").value, "3");
  await s.btn("설정 저장").listeners.click(); await tick(5);
  // the traits go as shown, and only the fields edited are named (1.8 ⑫)
  assert.deepStrictEqual(s.posts("/v2/body/person"), [{ chat_id: "A", who: "N1", spec: { ...spec, cycle_days: 30 }, intensity: { ...intensity, cramps: 3 },
    traits: { fertility: "", fragility: "", complications: "", feeding: "", tracking: "" }, changed: ["cycle_days", "cramps"] }]);
  uiNoNull(s.body);
});

test("2.0 body summary: Go paternity uncertainty and secrecy survive Korean rendering", async (t) => {
  const unconfirmed = "친부 확정 상태가 아니에요.";
  const unaware = "비밀: Alice은(는) 아버지가 누구인지 몰라요.";
  const birth = "- body Alice [story fact, private]: gave birth Day 300; child Dana; mother Alice; ";
  const pregnancy = "- body Alice [story fact, private]: pregnancy confirmed Day 30; ";
  const cases = [
    [birth, "father Bob (not a confirmed father)", [["아버지 (확정 아님)", "Bob"]], [unconfirmed]],
    [birth, "father one of Bob, Carl (modeled candidates, a secret known to no one, Alice included)",
      [["아버지 후보 (모형 추정, 아무도 모름)", "Bob, Carl"]], ["모형 추정 후보이며, 아무도 알지 못하는 비밀이에요 (Alice 포함)."]],
    [birth, "father Bob (modeled, a secret known to no one, Alice included; not a confirmed father)",
      [["아버지 (모형 추정, 아무도 모름, 확정 아님)", "Bob"]], [unconfirmed, "모형 추정이며, 아무도 알지 못하는 비밀이에요 (Alice 포함)."]],
    [pregnancy, "modeled partner: Bob (modeled, not known to anyone, not a confirmed father)",
      [["상대 (모형 추정, 아무도 모름, 확정 아님)", "Bob"]], [unconfirmed]],
    [pregnancy, "modeled parent candidates: Bob, Carl (modeled, not known to anyone, not confirmed)",
      [["부모 후보 (모형 추정, 아무도 모름, 확정 아님)", "Bob, Carl"]], []],
    [birth, "father Bob (custom unknown qualifier)", [["아버지 (custom unknown qualifier)", "Bob"]], []],
    [birth, "father Bob", [["아버지", "Bob"]], []],
    [birth, "father Bob (secret: Alice do not know who the father is)", [["아버지", "Bob"]], [unaware]],
    [birth, "father Bob (not a confirmed father) (secret: Alice do not know who the father is)",
      [["아버지 (확정 아님)", "Bob"]], [unconfirmed, unaware]],
    [birth, "father not established; candidates Bob, Carl (secret: Alice do not know who the father is)",
      [["아버지", "확정 안 됨"], ["아버지 후보", "Bob, Carl"]], [unaware]],
    [birth, "father unknown (secret: Alice do not know who the father is)", [["아버지", "모름"]], [unaware]],
    [pregnancy, "parent established: Bob (secret: Alice do not know who the father is)", [["아버지", "Bob"]], [unaware]],
    [pregnancy, "modeled partner: Bob (not a confirmed father)", [["상대 (모형 추정, 확정 아님)", "Bob"]], [unconfirmed]],
    [pregnancy, "parent candidates: Bob, Carl (secret: Alice do not know who the father is)", [["아버지 후보", "Bob, Carl"]], [unaware]],
  ];
  const s = uiSim([]);
  for (const [prefix, clause, expectedRows, expectedNotes] of cases) {
    await t.test(clause, () => {
      const rawLine = prefix + clause;
      const person = { state: { lines: [rawLine] } };
      const card = vm.runInContext(`bodySummaryCard(${JSON.stringify(person)}, "")`, s.ctx);
      const visible = card.children.filter((e) => e.tag !== "details");
      const rows = visible.filter((e) => e.className === "ac2-kv").map((e) => e.children.map(uiText));
      assert.deepStrictEqual(rows.filter(([label]) => /^(아버지|상대|부모 후보)/.test(label)), expectedRows);
      const notes = visible.filter((e) => e.className === "ac2-help").map(uiText);
      assert.deepStrictEqual(notes.sort(), expectedNotes.slice().sort());
      assert.doesNotMatch(visible.map(uiText).join("\n"), /not a confirmed father|not confirmed|modeled candidates|known to no one|not known to anyone|do not know who the father is/);
      const details = card.children.filter((e) => e.tag === "details");
      assert.strictEqual(details.length, 1);
      assert.ok(!details[0].open, "raw AI lines are collapsed by default");
      assert.strictEqual(details[0].children[0].tag, "summary");
      assert.strictEqual(uiText(details[0].children[0]), "몸 상태 영문 원문 보기");
      assert.ok(uiText(details[0]).includes("실제 AI 전달은 몸 상태 예산과 턴 조건에 따라 달라질 수 있어요."));
      assert.ok(uiText(details[0]).includes(clause), "raw disclosure preserves Go's exact clause");
      uiNoNull(card);
    });
  }
});

test("2.0 body summary: delimiter-bearing names, raw disclosure and structured Go facts", async (t) => {
  const s = uiSim([]);
  const unconfirmed = "친부 확정 상태가 아니에요.";
  const modeledFather = "아버지 (모형 추정, 아무도 모름, 확정 아님)";
  const modeledSecret = (name) => `모형 추정이며, 아무도 알지 못하는 비밀이에요 (${name} 포함).`;
  const unaware = (name) => `비밀: ${name}은(는) 아버지가 누구인지 몰라요.`;
  const birthRows = [["출산", "Day 300"], ["공개 여부", "비공개 사실"]];
  const termLine = "- body Alice [story fact, private]: pregnancy confirmed Day 64; modeled term reached Day 330 (no birth observed, modeled, not known to anyone)";
  const pendingLine = "- body note: the latest reply has not been read yet; days and events from it are not in these lines";
  const cases = [
    {
      name: "raw birth father with semicolon and next prefix",
      state: { lines: ["- body Alice [story fact, private]: gave birth Day 300; mother Alice; father Bob; next door (not a confirmed father)"] },
      rows: [...birthRows, ["아버지 (확정 아님)", "Bob; next door"]],
      notes: [unconfirmed],
    },
    {
      name: "raw birth father with knows bar prefix",
      state: { lines: ["- body Alice [story fact, private]: gave birth Day 300; mother Alice; father Bob | knows: B (not a confirmed father)"] },
      rows: [...birthRows, ["아버지 (확정 아님)", "Bob | knows: B"]],
      notes: [unconfirmed],
    },
    {
      name: "raw pregnancy father with knows bar prefix",
      state: { lines: ["- body Alice [story fact, private]: pregnancy confirmed Day 64; parent established: Bob | knows: B (not a confirmed father)"] },
      rows: [["임신 확인일", "Day 64"], ["공개 여부", "비공개 사실"], ["아버지 (확정 아님)", "Bob | knows: B"]],
      notes: [unconfirmed],
    },
    {
      name: "raw multiple births attribute each secret",
      state: { lines: [
        "- body Alice [story fact, private]: gave birth Day 300; child Dana; mother Alice; father Bob (secret: Eve do not know who the father is)",
        "- body Alice [story fact, private]: gave birth Day 500; mother Alice; father Bob (secret: Lee do not know who the father is)",
      ] },
      rows: [["출산", "Day 300, 아이 Dana"], ["공개 여부", "비공개 사실"], ["아버지", "Bob"],
        ["출산", "Day 500"], ["공개 여부", "비공개 사실"], ["아버지", "Bob"]],
      notes: [`Day 300 출산 (Dana) ${unaware("Eve")}`, `Day 500 출산 ${unaware("Lee")}`],
    },
    {
      name: "Stage-only pregnancy falls back to raw confirmation date",
      state: { pregnancy: { Observed: true, Stage: "observed" }, lines: ["- body Alice [story fact, private]: pregnancy confirmed Day 64; parent established: Bob"] },
      rows: [["임신 확인일", "Day 64"], ["공개 여부", "비공개 사실"], ["아버지", "Bob"]],
      notes: [],
    },
    {
      name: "raw father name with semicolon",
      state: { lines: ["- body Alice [story fact, private]: gave birth Day 300; mother Alice; father Bob; Jr (not a confirmed father) (secret: Alice do not know who the father is)"] },
      rows: [...birthRows, ["아버지 (확정 아님)", "Bob; Jr"]],
      notes: [unconfirmed, unaware("Alice")],
    },
    {
      name: "raw father name with vertical bar",
      state: { lines: ["- body Alice [story fact, private]: gave birth Day 300; mother Alice; father Bob | B (modeled, a secret known to no one, Alice included; not a confirmed father)"] },
      rows: [...birthRows, [modeledFather, "Bob | B"]],
      notes: [unconfirmed, modeledSecret("Alice")],
    },
    {
      name: "raw mother name with nested parentheses",
      state: { lines: ["- body Alice (M) [story fact, private]: gave birth Day 300; mother Alice (M); father Bob (modeled, a secret known to no one, Alice (M) included; not a confirmed father)"] },
      rows: [...birthRows, [modeledFather, "Bob"]],
      notes: [unconfirmed, modeledSecret("Alice (M)")],
    },
    {
      name: "raw modeled term reached without observed birth",
      state: { lines: [termLine] },
      rows: [["임신 확인일", "Day 64"], ["공개 여부", "비공개 사실"], ["모형 만삭 도달 (출산 미관찰)", "Day 330"]],
      notes: [],
    },
    {
      name: "pending reply note survives in raw disclosure",
      state: { lines: [pendingLine] },
      rows: [],
      notes: ["최근 답장은 아직 읽지 않았어요. 그 답장에서 지난 날과 일어난 일은 아래 계산에 들어가지 않았어요."],
    },
    {
      name: "structured pregnancy with capitalized Go fields takes precedence over matching raw line",
      state: {
        pregnancy: {
          Observed: true, Stage: "modeled_birth_completed", Visibility: "private", Paternity: "candidates", ModeledParent: false,
          since_text: "Day 64", birth_day_text: "Day 330", gest_week: 0, trimester: "", confirmed_weeks_ago: 0,
          candidate_names: ["Bob; Jr", "Bob | B"], unaware_names: ["Alice (M)"], visible_to: ["Alice (M)"], hidden_from_names: ["Eve; Sr"],
        },
        lines: [termLine.replace("body Alice ", "body Alice (M) ") + "; parent candidates: Bob; Jr, Bob | B (secret: Alice (M) do not know who the father is) | knows: Alice (M) | unaware, hide from: Eve; Sr"],
      },
      rows: [["임신 확인", "Day 64"], ["모형 만삭 도달 (출산 미관찰)", "Day 330"], ["아버지 후보", "Bob; Jr, Bob | B"],
        ["알고 있는 인물", "Alice (M)"], ["모르는 인물 (숨김)", "Eve; Sr"]],
      notes: ["배경 모형 계산값이며 작중 인물은 스스로 알지 못해요.", unaware("Alice (M)")],
    },
    {
      name: "structured multiple births retain distinct names and birth-specific secrets without duplicating raw rows",
      state: {
        births: [
          { day: "Day 500", visibility: "private", mother: "Alice (M)", paternity: "confirmed", candidate_names: ["Bob; Jr"], unaware_names: ["Eve; Sr"] },
          { day: "Day 300", visibility: "private", child: "Dana (1)", mother: "Alice (M)", modeled_parent: true, paternity: "modeled_link", candidate_names: ["Bob | B"] },
        ],
        lines: [
          "- body Alice (M) [story fact, private]: gave birth Day 500; mother Alice (M); father Bob; Jr (secret: Eve; Sr do not know who the father is)",
          "- body Alice (M) [story fact, private]: gave birth Day 300; child Dana (1); mother Alice (M); father Bob | B (modeled, a secret known to no one, Alice (M) included; not a confirmed father)",
        ],
      },
      rows: [["출산", "Day 500"], ["어머니", "Alice (M)"], ["아버지", "Bob; Jr"],
        ["출산", "Day 300"], ["아이", "Dana (1)"], ["어머니", "Alice (M)"], [modeledFather, "Bob | B"]],
      notes: [`Day 500 출산 ${unaware("Eve; Sr")}`, unconfirmed, `Day 300 출산 (Dana (1)) ${modeledSecret("Alice (M)")}`],
    },
  ];
  for (const { name, state, rows, notes } of cases) {
    await t.test(name, () => {
      const person = { name: "Alice (M)", state };
      const card = vm.runInContext(`bodySummaryCard(${JSON.stringify(person)}, "")`, s.ctx);
      const visible = card.children.filter((e) => e.tag !== "details");
      assert.deepStrictEqual(visible.filter((e) => e.className === "ac2-kv").map((e) => e.children.map(uiText)), rows);
      assert.deepStrictEqual(visible.filter((e) => e.className === "ac2-help").map(uiText).sort(), notes.slice().sort());
      assert.doesNotMatch(visible.map(uiText).join("\n"), /\b(?:modeled|secret|included|known to no one|not known to anyone|not a confirmed father|do not know who the father is)\b/);
      const details = card.children.filter((e) => e.tag === "details");
      assert.strictEqual(details.length, 1);
      const raw = details[0].children.filter((e) => e.className === "ac2-meta").map(uiText);
      assert.deepStrictEqual(raw, state.lines.map((line) => line.startsWith("- body note: ") ? line : line.slice(line.indexOf("["))));
      uiNoNull(card);
    });
  }
});

test("2.0 body summary: undated structured pregnancy preserves disclosure names", async (t) => {
  const s = uiSim([]);
  const cases = [
    {
      name: "hidden viewer name contains a parent qualifier",
      state: {
        pregnancy: { Observed: true, Stage: "observed", Visibility: "private", Paternity: "confirmed", since_text: "", candidate_names: ["Bob"], visible_to: ["Eve"], hidden_from_names: ["Sam (not a confirmed father)"] },
        lines: ["- body Alice [story fact, private]: pregnancy confirmed ; parent established: Bob | knows: Eve | unaware, hide from: Sam (not a confirmed father)"],
      },
      rows: [["임신 확인", "날짜 모름"], ["아버지", "Bob"], ["알고 있는 인물", "Eve"], ["모르는 인물 (숨김)", "Sam (not a confirmed father)"]],
    },
    {
      name: "father name contains a disclosure delimiter",
      state: {
        pregnancy: { Observed: true, Stage: "observed", Visibility: "private", Paternity: "confirmed", since_text: "", candidate_names: ["Bob | knows: Eve"] },
        lines: ["- body Alice [story fact, private]: pregnancy confirmed ; parent established: Bob | knows: Eve"],
      },
      rows: [["임신 확인", "날짜 모름"], ["아버지", "Bob | knows: Eve"]],
    },
  ];
  for (const { name, state, rows } of cases) {
    await t.test(name, () => {
      const person = { name: "Alice", state };
      const card = vm.runInContext(`bodySummaryCard(${JSON.stringify(person)}, "")`, s.ctx);
      const visible = card.children.filter((e) => e.tag !== "details");
      assert.deepStrictEqual(visible.filter((e) => e.className === "ac2-kv").map((e) => e.children.map(uiText)), rows);
      assert.deepStrictEqual(visible.filter((e) => e.className === "ac2-help").map(uiText), []);
      uiNoNull(card);
    });
  }
});

test("2.0 body summary: raw pregnancy terminal parent clauses and undated confirmation", async (t) => {
  const s = uiSim([]);
  const cases = [
    {
      name: "candidate name with a terminal parent clause prefix",
      pregnancy: { Observed: true, Stage: "observed" },
      raw: "pregnancy confirmed Day 64; parent candidates: Bob; parent established: Carl",
      rows: [["아버지 후보", "Bob; parent established: Carl"]],
      notes: [],
    },
    {
      name: "established father with confirmed alias and secrecy",
      raw: "pregnancy confirmed Day 64; parent established: Bob; confirmed alias (secret: Eve do not know who the father is)",
      rows: [["아버지", "Bob; confirmed alias"]],
      notes: ["비밀: Eve은(는) 아버지가 누구인지 몰라요."],
    },
    {
      name: "disclosure name with modeled alias",
      raw: "pregnancy confirmed Day 64; parent established: Bob | knows: Eve (modeled alias) | unaware, hide from: Sam",
      rows: [["아버지", "Bob"], ["알고 있는 사람", "Eve (modeled alias)"], ["숨길 상대", "Sam"]],
      notes: [],
    },
    {
      name: "undated confirmed pregnancy fallback",
      pregnancy: { Observed: true, Stage: "observed", Paternity: "confirmed", candidate_names: ["Bob"] },
      raw: "pregnancy confirmed ; parent established: Bob",
      day: "날짜 모름",
      rows: [["아버지", "Bob"]],
      notes: [],
    },
  ];
  for (const { name, pregnancy, raw, day = "Day 64", rows, notes } of cases) {
    await t.test(name, () => {
      const person = { name: "Alice", state: { pregnancy, lines: ["- body Alice [story fact, private]: " + raw] } };
      const card = vm.runInContext(`bodySummaryCard(${JSON.stringify(person)}, "")`, s.ctx);
      const visible = card.children.filter((e) => e.tag !== "details");
      assert.deepStrictEqual(visible.filter((e) => e.className === "ac2-kv").map((e) => e.children.map(uiText)),
        [["임신 확인일", day], ["공개 여부", "비공개 사실"], ...rows]);
      assert.deepStrictEqual(visible.filter((e) => e.className === "ac2-help").map(uiText), notes);
      assert.deepStrictEqual(uiAll(card).filter((e) => e.className === "ac2-tag").map(uiText), ["임신 확인"]);
      uiNoNull(card);
    });
  }
});

test("memories: the body screen shows where Go read each setting from, saves the traits naming only the fields edited, and resets one field (1.8 ⑫)", async () => {
  const spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: true };
  const intensity = { cramps: 3, premenstrual: 1, nausea: 2, pregnancy_discomfort: 0, recovery_speed: 2 };
  const sources = { cramps: "story T1", premenstrual: "drawn", nausea: "manual", pregnancy_discomfort: "drawn", recovery_speed: "drawn",
    fertility: "story T1", fragility: "default", complications: "default", feeding: "manual", tracking: "default" };
  for (const k of Object.keys(spec)) sources[k] = "default";
  const view = { cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, default_spec: spec,
    people: [{ who: "N1", name: "리나", spec, intensity, traits: { fertility: "subfertile", feeding: "formula", pinned: ["feeding"] }, sources, state: { lines: [] }, facts: [] }] };
  const s = uiSim([["/v2/body", () => OK(JSON.parse(JSON.stringify(view)))], ["/v2/body/person", OK({ status: "ok" })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  const t = uiText(s.body);
  assert.ok(t.includes("생리통, 이야기 T1") && t.includes("월경 전 변화, 추첨") && t.includes("입덧, 직접 설정") && t.includes("회복 속도(임신이 끝난 뒤), 추첨"), t);
  assert.ok(t.includes("가임력, 이야기 T1") && t.includes("수유 방식, 직접 설정") && t.includes("추적, 기본") && t.includes("주기(일), 기본"), t);
  const sel = (label) => uiAll(s.body).find((e) => e["aria-label"] === label);
  // the values Go read (the story's severe cramps and subfertility) are shown as they are
  assert.strictEqual(sel("생리통").value, "3");
  assert.strictEqual(sel("가임력").value, "subfertile");
  assert.strictEqual(sel("수유 방식").value, "formula");
  assert.strictEqual(sel("체질 취약도").value, "");
  // a reset only where Go says the user set the value
  const resets = () => uiAll(s.body).filter((e) => e.tag === "button" && uiText(e) === "초기화").map((e) => e["aria-label"]).sort();
  assert.deepStrictEqual(resets(), ["수유 방식 초기화", "입덧 초기화"]);
  // the five traits are edited and saved; the untouched story values go as shown and are not named
  for (const [label, v] of [["가임력", "infertile"], ["체질 취약도", "marked"], ["합병증(조산) 모델", "on"], ["수유 방식", "breastfeeding"], ["추적", "off"]]) {
    const e = sel(label); e.value = v; await e.listeners.change();
  }
  // a choice not saved yet survives a redraw
  await s.btn("새로고침").listeners.click(); await tick(5);
  assert.strictEqual(sel("체질 취약도").value, "marked");
  await s.btn("설정 저장").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person"), [{ chat_id: "A", who: "N1", spec, intensity,
    traits: { fertility: "infertile", fragility: "marked", complications: "on", feeding: "breastfeeding", tracking: "off" }, changed: ["fertility", "fragility", "complications", "feeding", "tracking"] }]);
  // saved: the screen shows Go's values again; one more edit names that field only
  assert.strictEqual(sel("가임력").value, "subfertile");
  sel("추적").value = "on"; await sel("추적").listeners.change();
  await s.btn("설정 저장").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person")[1].changed, ["tracking"]);
  assert.deepStrictEqual(s.posts("/v2/body/person")[1].traits, { fertility: "subfertile", fragility: "", complications: "", feeding: "formula", tracking: "on" });
  // a reset sends that field only, with the spec as kept
  await uiAll(s.body).find((e) => e["aria-label"] === "입덧 초기화").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person")[2], { chat_id: "A", who: "N1", spec, reset: ["nausea"] });
  uiNoNull(s.body);
});

test("memories: a child not tracked (no intensity) is saved without an intensity invented, and a choice made while a reset is sent stays (1.8 S6 #3)", async () => {
  const spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: true };
  const sources = { fertility: "default", fragility: "default", complications: "default", feeding: "default", tracking: "manual" };
  for (const k of Object.keys(spec)) sources[k] = "default";
  const view = { cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, default_spec: spec,
    people: [{ who: "N2", name: "미나", spec, intensity: null, traits: { tracking: "off", pinned: ["tracking"] }, sources, excluded: true, state: { lines: [] }, facts: [] }] };
  let hold = null;
  const s = uiSim([["/v2/body", () => OK(JSON.parse(JSON.stringify(view)))],
    ["/v2/body/person", () => hold ? new Promise((r) => { const go = hold; hold = null; go.push(() => r(OK({ status: "ok" }))); }) : OK({ status: "ok" })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  const sel = (label) => uiAll(s.body).find((e) => e["aria-label"] === label);
  // no intensity level is invented: the controls are not shown, a note is
  assert.ok(uiText(s.body).includes("추적을 켜면 몸 변화 세기가 정해져요."), uiText(s.body));
  assert.strictEqual(sel("생리통"), undefined);
  assert.strictEqual(sel("회복 속도"), undefined);
  sel("추적").value = "on"; await sel("추적").listeners.change();
  await s.btn("설정 저장").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person"), [{ chat_id: "A", who: "N2", spec,
    traits: { fertility: "", fragility: "", complications: "", feeding: "", tracking: "on" }, changed: ["tracking"] }]);
  assert.ok(!("intensity" in s.posts("/v2/body/person")[0]), "no intensity sent");
  // a reset in flight: the choice made meanwhile is not cleared by it
  const waiting = []; hold = waiting;
  const resetting = uiAll(s.body).find((e) => e["aria-label"] === "추적 초기화").listeners.click(); await tick();
  assert.deepStrictEqual(s.posts("/v2/body/person")[1], { chat_id: "A", who: "N2", spec, reset: ["tracking"] });
  sel("추적").value = "auto"; await sel("추적").listeners.change();
  waiting[0](); await resetting; await tick(10);
  assert.strictEqual(sel("추적").value, "auto", "chosen while the reset was sent");
  // negative: a choice made before the reset is cleared by it
  await uiAll(s.body).find((e) => e["aria-label"] === "추적 초기화").listeners.click(); await tick(10);
  assert.strictEqual(sel("추적").value, "off", "the reset clears the choice it was sent over");
  uiNoNull(s.body);
});

test("memories: the body screen offers the people Go lists as not tracked and adds one by tracking on (1.9)", async () => {
  const spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: true };
  let view = { cycle_tracking_enabled: true, automatic_pregnancy_enabled: false, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, default_spec: spec, people: [],
    available_people: [{ who: "N2", name: "미도리야" }, { who: "N3", name: "바쿠고" }] };
  const s = uiSim([["/v2/body", () => OK(JSON.parse(JSON.stringify(view)))], ["/v2/body/person", (b) => {
    view = { ...view, people: [{ who: b.who, name: "바쿠고", spec, intensity: null, traits: { tracking: "on" }, sources: {}, state: { lines: [] }, facts: [] }], available_people: [{ who: "N2", name: "미도리야" }] };
    return OK({ status: "ok" });
  }]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  assert.ok(uiText(s.body).includes("인물 직접 추가"), uiText(s.body));
  const offered = () => uiAll(uiBodyDialog(s.body)).filter((e) => e.className === "ac2-modal-row").map((e) => uiText(e.children[0]));
  await s.btn("인물 직접 추가").click();
  assert.deepStrictEqual(offered(), ["미도리야", "바쿠고"]);
  await uiBodyAdd(s.body, "바쿠고").click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person"), [{ chat_id: "A", who: "N3", spec, traits: { tracking: "on" }, changed: ["tracking"] }]);
  // drawn again from Go: the person added is listed, the other still offered
  const t = uiText(s.body);
  assert.ok(t.includes("추적에 추가했어요.") && t.includes("바쿠고"), t);
  assert.equal(uiBodyDialog(s.body), undefined);
  await s.btn("인물 직접 추가").click();
  assert.deepStrictEqual(offered(), ["미도리야"]);
  await s.btn("닫기", uiBodyDialog(s.body)).click();
  // nothing offered, or tracking off: no add row
  view = { ...view, available_people: [] };
  await s.btn("새로고침").listeners.click(); await tick(5);
  assert.strictEqual(s.btn("인물 직접 추가"), undefined);
  view = { ...view, cycle_tracking_enabled: false, people: [], available_people: [{ who: "N2", name: "미도리야" }] };
  await s.btn("새로고침").listeners.click(); await tick(5);
  assert.strictEqual(s.btn("인물 직접 추가"), undefined);
  uiNoNull(s.body);
});

const bodyCard19Spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: true };
const bodyCard19Person = { who: "N2", name: "미나", spec: bodyCard19Spec, facts: [], state: { lines: [] } };
const bodyCard19View = (people) => ({ cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, budget: 3000, tendency_budget: 3000, default_spec: bodyCard19Spec, available_people: [], people });

test("2.0 UI-V22: body picker and searchable add dialog preserve drafts without extra reads", async () => {
  const first = { ...bodyCard19Person, traits: {}, sources: {} };
  const second = { ...first, who: "N3", name: "리나", spec: { ...first.spec, cycle_days: 31 } };
  const available = [{ who: "N4", name: "카일" }, { who: "N5", name: "하늘" }];
  let view = { ...bodyCard19View([first, second]), available_people: available };
  const s = uiSim([["/v2/body", () => OK(view)], ["/v2/body/person", (b) => {
    view = { ...view, people: [...view.people, { ...first, who: b.who, name: "하늘", traits: b.traits }], available_people: [available[0]] };
    return OK({ status: "ok" });
  }]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  const days = () => uiAll(s.body).filter((e) => e["aria-label"] === "주기(일)");
  const reads = s.calls.filter((c) => c.method === "GET").length;
  assert.equal(days().length, 1);
  days()[0].value = "35"; days()[0].listeners.input();
  await uiBodyChip(s.body, "N3").click();
  assert.equal(uiBodyChip(s.body, "N3")["aria-pressed"], "true");
  assert.equal(uiBodyChip(s.body, "N2")["aria-pressed"], "false");
  assert.deepStrictEqual(days().map((e) => e.value), ["31"]);
  await uiBodyChip(s.body, "N2").click();
  assert.deepStrictEqual(days().map((e) => e.value), ["35"]);
  await s.btn("인물 직접 추가").click();
  const dialog = uiBodyDialog(s.body);
  assert.equal(dialog["aria-modal"], "true");
  const search = uiAll(dialog).find((e) => e["aria-label"] === "추가할 인물 검색");
  const choices = () => uiAll(dialog).filter((e) => e.className === "ac2-modal-row").map((e) => uiText(e.children[0]));
  assert.deepStrictEqual(choices(), ["카일", "하늘"]);
  search.value = "없음"; search.listeners.input();
  assert.equal(choices().length, 0);
  assert.match(uiText(dialog), /찾는 인물이 없어요/);
  search.value = " 하늘 "; search.listeners.input();
  assert.deepStrictEqual(choices(), ["하늘"]);
  assert.equal(s.calls.filter((c) => c.method === "GET").length, reads);
  await uiBodyAdd(s.body, "하늘").click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person"), [{ chat_id: "A", who: "N5", spec: bodyCard19Spec, traits: { tracking: "on" }, changed: ["tracking"] }]);
  assert.equal(uiBodyDialog(s.body), undefined);
  assert.equal(uiBodyChip(s.body, "N5")["aria-pressed"], "true");
  assert.equal(s.calls.filter((c) => c.method === "GET").length, reads + 1);
  await uiBodyChip(s.body, "N2").click();
  assert.deepStrictEqual(days().map((e) => e.value), ["35"]);
  assert.equal(s.calls.filter((c) => c.method === "GET").length, reads + 1);
});

test("memories: body scan locks writes, sends a long POST and refreshes with added names", async () => {
  const label = "대화에서 여성 인물 자동 찾기";
  let view = { ...bodyCard19View([]), available_people: [{ who: "N2", name: "미나" }] };
  let finish;
  const s = uiSim([["/v2/body", () => OK(view)], ["/v2/body/scan", () => new Promise((resolve) => {
    finish = () => {
      view = bodyCard19View([{ ...bodyCard19Person, traits: {}, sources: {} }]);
      resolve(OK({ status: "ok", scanned: 2, profiles_saved: 2, added: ["미나"], remaining: 5 }));
    };
  })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  await s.btn("인물 직접 추가").click();
  const add = uiBodyAdd(s.body, "미나");
  assert.ok(add);
  const button = s.btn(label);
  const pending = button.listeners.click();
  await tick();
  assert.ok(button.disabled);
  assert.match(uiText(s.body), /대화 내역에서 여성 인물을 찾고 있어요/);
  await button.listeners.click();
  await add.click();
  assert.deepStrictEqual(s.posts("/v2/body/scan"), [{ chat_id: "A" }]);
  assert.deepStrictEqual(s.posts("/v2/body/person"), []);
  assert.ok(s.calls.find((c) => c.path === "/v2/body/scan").timeoutMs >= 60000);
  finish(); await pending;
  assert.strictEqual(s.calls.filter((c) => c.path === "/v2/body?chat_id=A").length, 2);
  assert.match(uiText(s.body), /여성 인물 1명을 자동으로 추가했어요: 미나/);
  assert.match(uiText(s.body), /아직 확인하지 못한 인물 5명이 남아 있어요\./);
  assert.ok(s.btn(label), "scan remains available when there are no manual candidates");
});

test("memories: body scan shows the past body events saved, failed and left to read", async () => {
  const none = "새로 확인할 미등록 인물이 없어요.";
  const saved = " 지난 대화에 나온 신체 일 6건을 기록했어요.";
  const failed = " 신체 일 확인은 중간에 실패했어요.";
  const left = " (신체 일을 아직 확인하지 못한 턴 12개가 남아 있어요. 다시 누르면 이어서 확인해요.)";
  let answer;
  const s = uiSim([["/v2/body", () => OK(bodyCard19View([]))], ["/v2/body/scan", () => OK({ status: "ok", scanned: 0, added: [], ...answer })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  for (const [fields, message] of [
    [{ events_saved: 6, event_turns_scanned: 5, event_turns_remaining: 12 }, none + saved + left],
    [{ events_saved: 6, event_turns_scanned: 5 }, none + saved],
    [{ events_failed: true, event_turns_remaining: 12 }, none + failed + left],
    [{ scanned: 2, added: ["미나"], remaining: 5, events_saved: 6 }, "여성 인물 1명을 자동으로 추가했어요: 미나 (아직 확인하지 못한 인물 5명이 남아 있어요.)" + saved],
    [{ events_saved: 0, event_turns_remaining: 0, events_failed: false }, none],
    [{}, none],
  ]) {
    answer = fields;
    await s.btn("대화에서 여성 인물 자동 찾기").listeners.click();
    const shown = uiText(s.body);
    assert.ok(shown.includes(message), shown);
    for (const part of [saved, failed, left]) assert.strictEqual(shown.includes(part.trim()), message.includes(part), shown);
  }
});

test("memories: a body scan the chat outran says that nothing was saved, not that nobody was found", async () => {
  const label = "대화에서 여성 인물 자동 찾기";
  const s = uiSim([["/v2/body", () => OK(bodyCard19View([]))], ["/v2/body/scan", () => OK({ status: "ok", stale: true, code: "body_scan_stale", scanned: 2, added: [], event_turns_remaining: 3 })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  await s.btn(label).listeners.click();
  const shown = uiText(s.body);
  assert.ok(shown.includes("대화가 방금 바뀌어 저장하지 않았어요. 다시 눌러 확인해 주세요."), shown);
  for (const wrong of ["새로 확인된 여성 인물이 없어요", "새로 확인할 미등록 인물이 없어요", "남아 있어요", "실패했어요"]) assert.ok(!shown.includes(wrong), shown);
  assert.ok(!s.btn(label).disabled, "it can be pressed again");
});

test("memories: body scan reports empty results, HTTP errors and timeout accurately", async () => {
  const label = "대화에서 여성 인물 자동 찾기";
  let view = bodyCard19View([]);
  let response;
  const s = uiSim([["/v2/body", () => OK(view)], ["/v2/body/scan", () => response]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  for (const [result, message] of [
    [OK({ status: "ok", scanned: 0, added: [] }), "새로 확인할 미등록 인물이 없어요."],
    [OK({ status: "ok", scanned: 2, added: [] }), "대화에서 새로 확인된 여성 인물이 없어요. 명시적 성별 표현이 없는 인물은 직접 추가해 주세요."],
    [OK({ scanned: 0, added: [] }), "여성 인물 자동 찾기에 실패했어요. 모델 설정이나 연결을 확인해 주세요."],
    [OK({ status: "error", code: "body_tracking_off", scanned: 2, added: ["미나"] }), "주기 추적 또는 자동 임신을 켜 주세요."],
    [{ ok: false, status: 502, code: "body_scan_failed" }, "여성 인물 자동 찾기에 실패했어요. 모델 설정이나 연결을 확인해 주세요."],
    [{ ok: false, status: 409, code: "body_scan_in_progress" }, "이 채팅에서 여성 인물을 찾는 중이에요."],
    [{ ok: false, status: 400, code: "critic_not_configured" }, "평론가 연결을 설정해 주세요."],
    [{ ok: false, status: 400, code: "body_tracking_off" }, "주기 추적 또는 자동 임신을 켜 주세요."],
    [{ ok: false, kind: "timeout" }, "백엔드 응답 시간이 초과됐어요."],
  ]) {
    response = result;
    const before = s.calls.filter((c) => c.method === "GET" && c.path.startsWith("/v2/body?")).length;
    await s.btn(label).listeners.click();
    const displayed = uiText(s.body);
    assert.ok(displayed.includes(message), displayed);
    assert.ok(!displayed.includes("자동으로 추가했어요"), displayed);
    const after = s.calls.filter((c) => c.method === "GET" && c.path.startsWith("/v2/body?")).length;
    assert.strictEqual(after - before, result.ok && result.json.status === "ok" ? 1 : 0);
    assert.ok(!s.btn(label).disabled);
  }
  view = { ...view, cycle_tracking_enabled: false, automatic_pregnancy_enabled: false };
  await s.btn("새로고침").listeners.click(); await tick(5);
  assert.strictEqual(s.btn(label), undefined);
  const noChat = uiSim([], { id: "", name: "", open: "", isOpen: false });
  noChat.ctx.setSub("body"); await noChat.ctx.memoriesTab(noChat.body); await tick(5);
  assert.strictEqual(noChat.btn(label), undefined);
});

test("memories: body card exclusion refreshes the list and only clears the tracking draft sent over", async () => {
  const active = { ...bodyCard19Person, traits: { tracking: "on" } };
  let view = bodyCard19View([active]), finish;
  const s = uiSim([["/v2/body", () => OK(view)], ["/v2/body/person", (b) => {
    if (b.traits.tracking === "on") {
      view = bodyCard19View([active]);
      return OK({ status: "ok" });
    }
    return new Promise((r) => { finish = () => {
      view = { ...bodyCard19View([]), available_people: [{ who: active.who, name: active.name }] };
      r(OK({ status: "ok" }));
    }; });
  }]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  const control = (label) => uiAll(s.body).find((e) => e["aria-label"] === label);
  const choose = async (value) => {
    const sel = control("추적");
    sel.value = value;
    await sel.listeners.change();
  };
  for (const typedDuring of [false, true]) {
    await choose("auto");
    const excluding = s.btn("추적에서 제외").listeners.click();
    await tick();
    assert.deepStrictEqual(s.posts("/v2/body/person").at(-1), { chat_id: "A", who: active.who, spec: bodyCard19Spec, traits: { tracking: "off" }, changed: ["tracking"] });
    if (typedDuring) await choose("off");
    finish(); await excluding; await tick(5);
    assert.ok(uiText(s.body).includes("추적에서 제외했어요."));
    assert.strictEqual(control("추적"), undefined, "Go removed the card");
    assert.ok(uiText(s.body).includes("(카드 상단의 '추적에서 제외'로 뺄 수 있어요)"));
    const removed = view;
    view = bodyCard19View([active]);
    await s.btn("새로고침").listeners.click(); await tick(5);
    assert.strictEqual(control("추적").value, typedDuring ? "off" : "on", "exclusion preserves only a newer draft");
    view = removed;
    await s.btn("새로고침").listeners.click(); await tick(5);
    await s.btn("인물 직접 추가").click();
    await uiBodyAdd(s.body, active.name).click(); await tick(5);
    assert.strictEqual(control("추적").value, "on", "re-adding clears any old tracking draft");
  }
  assert.strictEqual(s.posts("/v2/body/person").length, 4);
});

test("memories: an explicitly excluded body card can reset tracking from the header", async () => {
  const person = { ...bodyCard19Person, excluded: true, traits: { tracking: "off" } };
  let view = bodyCard19View([person]);
  const s = uiSim([["/v2/body", () => OK(view)], ["/v2/body/person", () => {
    view = bodyCard19View([{ ...person, excluded: false, traits: {} }]);
    return OK({ status: "ok" });
  }]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  assert.ok(!s.btn("추적에서 제외"));
  assert.ok(uiText(s.body).includes("추적에서 제외되어 있어요. 주기/자동 임신 추적과 프롬프트 주입에 들어가지 않아요."));
  await s.btn("자동 추적으로 되돌리기").listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person"), [{ chat_id: "A", who: person.who, spec: bodyCard19Spec, reset: ["tracking"] }]);
  assert.ok(s.btn("추적에서 제외"));
  assert.ok(uiText(s.body).includes("계산할 수 있는 상태가 아직 없어요(작중 날짜를 모르거나 꺼져 있음)."));
});

test("memories: excluded body cards explain whether recorded facts can reach the prompt", async (t) => {
  for (const [label, traits, withoutFacts, withFacts] of [
    ["manual exclusion", { tracking: "off" },
      "추적에서 제외되어 있어요. 주기/자동 임신 추적과 프롬프트 주입에 들어가지 않아요.",
      "추적에서 제외되어 있어요. 주기/자동 임신 추적과 몸 변화 경향에서는 빠지며, 기록된 사실과 그 진행 정보는 프롬프트에 남을 수 있어요."],
    ["automatic child exclusion", {},
      "자동 추적 제외 대상이에요. 주기/자동 임신 추적과 프롬프트 주입에 들어가지 않아요.",
      "자동 추적 제외 대상이에요. 주기/자동 임신 추적과 몸 변화 경향에서는 빠지며, 기록된 사실과 그 진행 정보는 프롬프트에 남을 수 있어요."],
  ]) {
    for (const [facts, expected, unexpected] of [
      [[], withoutFacts, withFacts],
      [[{ id: 1, kind: "pregnancy_confirmed", day: "2026/01/02" }], withFacts, withoutFacts],
    ]) {
      await t.test(label + (facts.length ? " with facts" : " without facts"), async () => {
        const person = { ...bodyCard19Person, excluded: true, traits, facts };
        const s = uiSim([["/v2/body", OK(bodyCard19View([person]))]]);
        s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
        assert.ok(!s.btn("추적에서 제외"));
        assert.strictEqual(Boolean(s.btn("자동 추적으로 되돌리기")), traits.tracking === "off");
        assert.ok(uiAll(s.body).some((e) => uiText(e) === expected), expected);
        assert.ok(!uiText(s.body).includes(unexpected), unexpected);
      });
    }
  }
});

test("memories: body switches write one at a time, typing during a save is kept, and a screen drawn again meanwhile shows the result (review 12 R03 R09 R13)", async () => {
  const spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: true };
  const fresh = () => ({ cycle_tracking_enabled: false, automatic_pregnancy_enabled: false, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, people: [] });
  // R03: a second switch while the first is saving is not sent
  let view = fresh(); const pending = [];
  let s = uiSim([["/v2/body", () => OK(JSON.parse(JSON.stringify(view)))], ["/v2/body/settings", (b) => new Promise((r) => pending.push(() => { view = { ...view, ...b }; r(OK(b)); }))]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick();
  const sw = (id) => uiAll(s.body).find((e) => e.id === id);
  const first = sw("ac2-body-cycle").listeners.click();
  await sw("ac2-body-preg").listeners.click();
  assert.strictEqual(pending.length, 1, "one write at a time");
  assert.strictEqual(sw("ac2-body-preg").getAttribute("aria-checked"), "false", "the refused switch goes back");
  pending[0](); await first; await tick(5);
  assert.deepStrictEqual(view, { ...fresh(), cycle_tracking_enabled: true });
  assert.strictEqual(sw("ac2-body-cycle").getAttribute("aria-checked"), "true");
  // R09: a value typed while the save runs stays as typed
  view = { ...fresh(), cycle_tracking_enabled: true, people: [{ who: "N1", name: "리나", spec: { ...spec }, state: { lines: [] }, facts: [] }] };
  let finish;
  s = uiSim([["/v2/body", () => OK(JSON.parse(JSON.stringify(view)))], ["/v2/body/person", (b) => new Promise((r) => { finish = () => { view.people[0].spec = b.spec; r(OK({ status: "ok" })); }; })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick();
  const input = () => uiAll(s.body).find((e) => e["aria-label"] === "주기(일)");
  const type = (v) => { const i = input(); i.value = v; i.listeners.input(); };
  type("35");
  await s.btn("설정 저장").listeners.click(); await tick();
  assert.strictEqual(s.posts("/v2/body/person")[0].spec.cycle_days, 35);
  type("36"); finish(); await tick(10);
  assert.strictEqual(input().value, "36", "typed after the save was sent");
  // R13: a screen drawn again during the write shows the stored value after it
  view = fresh(); let end;
  s = uiSim([["/v2/body", () => OK(JSON.parse(JSON.stringify(view)))], ["/v2/body/settings", (b) => new Promise((r) => { end = () => { view = { ...view, ...b }; r(OK(b)); }; })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick();
  const saving = uiAll(s.body).find((e) => e.id === "ac2-body-cycle").listeners.click();
  s.body.replaceChildren(); await s.ctx.memoriesTab(s.body); await tick();
  end(); await saving; await tick(10);
  assert.strictEqual(uiAll(s.body).find((e) => e.id === "ac2-body-cycle").getAttribute("aria-checked"), "true");
  uiNoNull(s.body);
});

test("memories: a name is renamed or merged into another; merging without a choice keeps the confirmation", async () => {
  const names = { names: [{ id: "N1", name: "리나", type: "person", memories: 4, aliases: ["리나쨩"] }, { id: "N2", name: "Rina", type: "person", memories: 1, aliases: [] }, { id: "P1", name: "부모 이름", type: "place", memories: 0, aliases: [], inherited: true }] };
  const s = uiSim([["/v2/names", OK(names)], ["/v2/names/edit", OK({ status: "ok" })], ["/v2/names/merge", OK({ status: "ok" })]]);
  s.ctx.setSub("names");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  assert.ok(uiText(s.items()[0]).includes("다른 이름 리나쨩") && uiText(s.items()[2]).includes("장소"));
  assert.ok(!s.btn("이름 고치기", s.items()[2]));
  await s.btn("이름 고치기", s.items()[0]).listeners.click();
  uiAll(s.confirm()).find((e) => e.tag === "input").value = "리나 (고침)";
  await s.btn("이름 저장", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/names/edit"), [{ chat_id: "A", id: "N1", name: "리나 (고침)" }]);
  await tick(5);
  await s.btn("같은 것과 합치기", s.items()[1]).listeners.click();
  const pick = uiAll(s.confirm()).find((e) => e.tag === "select");
  assert.deepStrictEqual(pick.children.map((o) => o.value), ["", "N1"], "only another own name can be kept");
  await s.btn("합치기", s.confirm()).listeners.click();
  assert.ok(uiText(s.confirm()).includes("남길 이름을 골라 주세요"));
  assert.strictEqual(s.posts("/v2/names/merge").length, 0);
  pick.value = "N1";
  await s.btn("합치기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/names/merge"), [{ chat_id: "A", keep: "N1", merge: "N2" }]);
  // the backend runs a merge between worker runs, so it may wait past 8 s
  assert.deepStrictEqual(s.calls.filter((c) => c.path === "/v2/names/merge").map((c) => c.timeoutMs), [0]);
  uiNoNull(s.body);
});

test("names: picking the name to keep reads what the merge would change before it is confirmed; a failed count shows ?", async () => {
  const names = { names: [{ id: "N1", name: "리나", type: "person", memories: 4, aliases: [] }, { id: "N2", name: "Rina", type: "thing", memories: 1, aliases: [] }] };
  const v = (x) => ({ count: x, status: "available" });
  const preview = { keep: { id: "N1", type: "person" }, merge: { id: "N2", type: "thing" }, warnings: ["different_types", "protected_name_change"],
    counts: { memories: v(5), memories_event: v(2), memories_fact: v(2), memories_view: v(1), effects: v(1), links: { count: null, status: "unavailable" }, awareness: v(3), user_aliases: v(0), other_sessions: v(1), flat_documents: v(5), contextual_documents: v(9) } };
  const s = uiSim([["/v2/names/merge/preview", OK(preview)], ["/v2/names", OK(names)], ["/v2/names/merge", OK({ status: "ok" })]]);
  s.ctx.setSub("names");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  await s.btn("같은 것과 합치기", s.items()[1]).listeners.click();
  assert.ok(!s.calls.some((c) => c.path === "/v2/names/merge/preview"), "nothing read before a name is picked");
  const pick = uiAll(s.confirm()).find((e) => e.tag === "select");
  pick.value = "N1";
  await pick.listeners.change(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/names/merge/preview"), [{ chat_id: "A", keep: "N1", merge: "N2" }]);
  const t = uiText(s.confirm());
  assert.ok(t.includes("합치면 바뀌는 기억 5개(사건 2, 사실 2, 주관 1)") && t.includes("연결 ?") && t.includes("누가 아는가 3"), t);
  assert.ok(t.includes("다른 채팅 1개") && t.includes("임베딩 문서 5개, 문맥 문서 9개"), t);
  assert.ok(t.includes("종류가 달라요") && t.includes("비밀 표시(숨김/모름)에 쓰인 이름이 바뀌어요") && t.includes("일부 수는 읽지 못해"), t);
  assert.strictEqual(s.posts("/v2/names/merge").length, 0, "the preview does not merge");
  await s.btn("합치기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/names/merge"), [{ chat_id: "A", keep: "N1", merge: "N2" }]);
  uiNoNull(s.body);
});
test("memories: editing reads the stored fields by ID and sends only what changed; an emptied field clears; body-only edits keep the old request; an unchanged save sends nothing", async () => {
  const list = { total: 2, memories: [{ id: "M60", turn: 3, turn_id: 5, kind: "fact", body: "리나는 성의 경비대장이다", about: "리나", mode: "신분" }, { id: "M61", turn: 3, kind: "event", body: "옛 기록" }] };
  const raw = { id: "M60", kind: "fact", body: "리나는 성의 경비대장이다", about: "N1", mode: "신분", terms: "왕이 있는 동안" };
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/detail", OK({ id: "M60", turn_id: 5, turn: 3, memory: raw, labels: { N1: "리나" }, related: [], next_cursor: null })],
    ["/v2/names", OK({ names: [{ id: "N1", name: "리나", type: "person", memories: 3, aliases: [] }, { id: "N2", name: "카일", type: "person", memories: 2, aliases: [] }] })], ["/v2/memories/edit", OK({ status: "ok" })]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
  const panel = s.items()[0];
  const about = uiAll(panel).find((e) => e.tag === "select" && e["aria-label"] === "누구/무엇에 대한");
  const terms = uiAll(panel).find((e) => e.tag === "input" && e["aria-label"] === "조건");
  assert.ok(about && terms, uiText(panel));
  assert.strictEqual(about.value, "N1", "the stored ID, not the label");
  assert.strictEqual(terms.value, "왕이 있는 동안");
  about.value = "N2"; terms.value = "";
  await s.btn("저장", panel).listeners.click(); await tick(5);
  // the untouched body is not sent, so an old value cannot be written back
  assert.deepStrictEqual(s.posts("/v2/memories/edit"), [{ chat_id: "A", id: "M60", patch: { about: "N2", terms: "" } }], "only changed fields, the emptied one as a clear");
  await s.btn("수정", s.items()[1]).listeners.click(); await tick(5);
  assert.ok(!s.calls.some((c) => c.path.includes("id=M61")), "a memory without a turn locator reads nothing more");
  await s.btn("저장", s.items()[1]).listeners.click(); await tick(5);
  assert.strictEqual(s.posts("/v2/memories/edit").length, 1, "a save with nothing changed sends nothing");
  uiAll(s.items()[1]).find((e) => e.tag === "textarea").value = "고친 기록";
  await s.btn("저장", s.items()[1]).listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/memories/edit")[1], { chat_id: "A", id: "M61", body: "고친 기록" }, "the old body edit is unchanged");
  uiNoNull(s.body);
});
test("names: a recorded merge can be undone; one without a record says so", async () => {
  let names = { names: [{ id: "N1", name: "리나", type: "person", memories: 4, aliases: ["Rina"], alias_ids: ["N2"] }], merges: [{ merge_id: 12, keep: "N1", merge: "N2" }] };
  let answer = OK({ status: "ok" });
  const s = uiSim([["/v2/names/unmerge", () => answer], ["/v2/names", () => OK(names)]]);
  s.ctx.setSub("names");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  const row = s.items().find((e) => uiText(e).includes("Rina → 리나 합침"));
  assert.ok(row, uiText(s.body));
  answer = { ok: false, status: 404, code: "no_record" };
  await s.btn("되돌리기", row).listeners.click();
  await s.btn("되돌리기", s.confirm()).listeners.click(); await tick(5);
  assert.ok(uiText(s.confirm()).includes("되돌릴 기록을 찾지 못했어요"), uiText(s.confirm()));
  answer = OK({ status: "ok" });
  names = { names: [{ id: "N1", name: "리나", type: "person", memories: 3, aliases: [], alias_ids: [] }, { id: "N2", name: "Rina", type: "person", memories: 1, aliases: [], alias_ids: [] }], merges: [] };
  await s.btn("되돌리기", s.confirm()).listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/names/unmerge"), [{ chat_id: "A", merge_id: 12 }, { chat_id: "A", merge_id: 12 }]);
  // it waits for a running generation/index run; no 8 s timeout that would
  // show a failure before the undo is applied
  assert.deepStrictEqual(s.calls.filter((c) => c.path === "/v2/names/unmerge").map((c) => c.timeoutMs), [0, 0]);
  assert.ok(!uiText(s.body).includes("합침"), "the list is read again after undoing");
  uiNoNull(s.body);
});
test("names: while a merge or an undo is under way, its row's button cannot open a second confirmation and send it again", async () => {
  const names = { names: [{ id: "N1", name: "리나", type: "person", memories: 4, aliases: ["Rina"], alias_ids: ["N9"] }, { id: "N2", name: "Lina", type: "person", memories: 1, aliases: [] }], merges: [{ merge_id: 12, keep: "N1", merge: "N9" }] };
  const answers = [];
  const wait = () => new Promise((r) => answers.push(r));
  const s = uiSim([["/v2/names/merge/preview", OK({ counts: {} })], ["/v2/names/merge", wait], ["/v2/names/unmerge", wait], ["/v2/names", () => OK(names)]]);
  s.ctx.setSub("names");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  const lina = s.items().find((e) => uiText(e).includes("Lina") && !uiText(e).includes("합침"));
  await s.btn("같은 것과 합치기", lina).listeners.click();
  uiAll(s.confirm()).find((e) => e.tag === "select").value = "N1";
  const merging = s.btn("합치기", s.confirm()).listeners.click(); await tick(1);
  const running = s.confirm();
  assert.ok(uiAll(running).some((e) => e.tag === "button" && uiText(e) === "처리 중…" && e.disabled), uiText(running));
  await s.btn("같은 것과 합치기", lina).listeners.click(); await tick(1);
  assert.strictEqual(s.confirm(), running, "the running confirmation stays");
  assert.ok(!s.btn("합치기", running), "no second enabled merge button");
  assert.strictEqual(s.posts("/v2/names/merge").length, 1);
  answers.shift()(OK({ status: "ok" })); await merging; await tick(5);
  const row = s.items().find((e) => uiText(e).includes("Rina → 리나 합침"));
  await s.btn("되돌리기", row).listeners.click();
  const undoing = s.btn("되돌리기", s.confirm()).listeners.click(); await tick(1);
  const undoConfirm = s.confirm();
  await s.btn("되돌리기", row).listeners.click(); await tick(1);
  assert.strictEqual(s.confirm(), undoConfirm, "the running undo confirmation stays");
  assert.strictEqual(s.posts("/v2/names/unmerge").length, 1);
  answers.shift()(OK({ status: "ok" })); await undoing; await tick(5);
  assert.strictEqual(s.posts("/v2/names/unmerge").length, 1);
  uiNoNull(s.body);
});
test("memories: editing keeps a stored name the list lacks, offers each kind's fields, and the card shows what was sent", async () => {
  const list = { total: 2, memories: [{ id: "M70", turn: 3, turn_id: 5, kind: "view", body: "옛 본문", owner: "도윤", about: "누군가" }, { id: "M71", turn: 4, turn_id: 6, kind: "event", body: "사건" }] };
  const raws = { M70: { id: "M70", kind: "view", body: "옛 본문", owner: "N88", about: "N99", aspect: "belief" }, M71: { id: "M71", kind: "event", body: "사건", time: "새벽", outcome: "success" } };
  let release; const held = new Promise((r) => { release = r; });
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/detail", (b, path) => { const id = new URL("http://x" + path).searchParams.get("id"); return OK({ id, memory: raws[id], labels: { N88: "도윤", N99: "누군가" }, related: [] }); }],
    ["/v2/names", OK({ names: [{ id: "N1", name: "리나", type: "person", memories: 1, aliases: [] }] })], ["/v2/memories/edit", async () => { await held; return OK({ status: "ok" }); }]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
  let panel = s.items()[0];
  const owner = uiAll(panel).find((e) => e.tag === "select" && e["aria-label"] === "누구의 생각");
  const aspect = uiAll(panel).find((e) => e.tag === "input" && e["aria-label"] === "생각의 갈래");
  assert.ok(owner && aspect, "the view's fields: " + uiText(panel));
  assert.strictEqual(owner.value, "N88", "a stored ID missing from the list is kept as an option");
  const text = uiAll(panel).find((e) => e.tag === "textarea");
  text.value = "보낸 본문"; aspect.value = "emotion";
  const saving = s.btn("저장", panel).listeners.click(); await tick(5);
  text.value = "보내지 않은 본문";
  release(); await saving; await tick(5);
  assert.deepStrictEqual(s.posts("/v2/memories/edit")[0], { chat_id: "A", id: "M70", body: "보낸 본문", patch: { aspect: "emotion" } }, "untouched names are not sent as cleared; the changed body goes with the fields in one request");
  panel = s.items()[0];
  assert.ok(uiText(panel).includes("보낸 본문") && !uiText(panel).includes("보내지 않은 본문"), "the card shows what was sent: " + uiText(panel));
  await s.btn("수정", s.items()[1]).listeners.click(); await tick(5);
  const ev = s.items()[1];
  for (const label of ["때", "상황", "결과"]) assert.ok(uiAll(ev).some((e) => e.tag === "input" && e["aria-label"] === label), "event field " + label);
  uiNoNull(s.body);
});
test("names: a late names answer does not bring back an undone merge; a failed read after undoing is told as a read", async () => {
  const before = { names: [{ id: "N1", name: "리나", type: "person", memories: 4, aliases: ["Rina"], alias_ids: ["N2"] }], merges: [{ merge_id: 12, keep: "N1", merge: "N2" }] };
  const after = { names: [{ id: "N1", name: "리나", type: "person", memories: 3, aliases: [], alias_ids: [] }], merges: [] };
  const queue = [];
  const s = uiSim([["/v2/names/unmerge", OK({ status: "ok" })], ["/v2/names", () => new Promise((resolve) => queue.push(resolve))]]);
  s.ctx.setSub("names");
  const opened = s.ctx.memoriesTab(s.body); await tick(5);
  queue.shift()(OK(before)); await opened; await tick(5);
  s.btn("새로고침", s.body).listeners.click(); await tick(5); // left waiting on purpose
  const late = queue.shift();
  const row = s.items().find((e) => uiText(e).includes("Rina → 리나 합침"));
  await s.btn("되돌리기", row).listeners.click();
  const undoing = s.btn("되돌리기", s.confirm()).listeners.click(); await tick(5);
  queue.shift()({ ok: false, status: 500, code: "store_failed" }); await undoing; await tick(5);
  assert.ok(uiText(s.body).includes("이름 목록을 읽지 못했어요") && !uiText(s.body).includes("저장하지 못했어요"), uiText(s.body));
  assert.ok(!uiText(s.body).includes("Rina → 리나 합침"), "the undone merge's row is gone");
  late(OK(before)); await tick(5);
  assert.ok(!uiText(s.body).includes("Rina → 리나 합침"), "a late older answer does not draw it again");
  const again = s.btn("새로고침", s.body).listeners.click(); await tick(5);
  queue.shift()(OK(after)); await again; await tick(5);
  assert.ok(!uiText(s.body).includes("합침"));
  uiNoNull(s.body);
});
test("memories: a second save in the same editor can put a field back, and a slow save shows the field values that were sent", async () => {
  const list = { total: 1, memories: [{ id: "M80", turn: 2, turn_id: 4, kind: "view", body: "본문", owner: "리나", aspect: "old-aspect" }] };
  const raw = { id: "M80", kind: "view", body: "본문", owner: "N1", aspect: "old-aspect" };
  let hold = null;
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/detail", OK({ id: "M80", memory: raw, labels: { N1: "리나" }, related: [] })],
    ["/v2/names", OK({ names: [{ id: "N1", name: "리나", type: "person", memories: 1, aliases: [] }] })],
    ["/v2/memories/edit", async () => { if (hold) await hold; return OK({ status: "ok" }); }]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
  const panel = s.items()[0];
  const aspect = uiAll(panel).find((e) => e.tag === "input" && e["aria-label"] === "생각의 갈래");
  aspect.value = "new-aspect";
  await s.btn("저장", panel).listeners.click(); await tick(5);
  // the editor stays open after a save; the same editor saves again
  const again = uiAll(s.items()[0]).find((e) => e.tag === "input" && e["aria-label"] === "생각의 갈래");
  assert.strictEqual(again, aspect, "the same editor is still open");
  again.value = "old-aspect";
  let release; hold = new Promise((r) => { release = r; });
  const saving = s.btn("저장", s.items()[0]).listeners.click(); await tick(5);
  again.value = "unsent-aspect";
  release(); await saving; await tick(5);
  const posts = s.posts("/v2/memories/edit");
  assert.deepStrictEqual(posts.map((p) => p.patch && p.patch.aspect), ["new-aspect", "old-aspect"], "the second save sends the value put back");
  assert.ok(uiText(s.items()[0]).includes("old-aspect") && !uiText(s.items()[0]).includes("unsent-aspect"), "the card shows what was sent: " + uiText(s.items()[0]));
  uiNoNull(s.body);
});
test("memories: a save clicked while the editor's earlier save is still running is not sent, and the card keeps the accepted values", async () => {
  const list = { total: 1, memories: [{ id: "M81", turn: 2, turn_id: 4, kind: "view", body: "본문", owner: "리나", aspect: "original" }] };
  const raw = { id: "M81", kind: "view", body: "본문", owner: "N1", aspect: "original" };
  const answers = [];
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/detail", OK({ id: "M81", memory: raw, labels: { N1: "리나" }, related: [] })],
    ["/v2/names", OK({ names: [{ id: "N1", name: "리나", type: "person", memories: 1, aliases: [] }] })],
    ["/v2/memories/edit", () => new Promise((r) => answers.push(r))]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
  const aspect = uiAll(s.items()[0]).find((e) => e.tag === "input" && e["aria-label"] === "생각의 갈래");
  aspect.value = "first";
  const first = s.btn("저장", s.items()[0]).listeners.click(); await tick(5);
  aspect.value = "original"; // put back while the first save is still running
  s.btn("저장", s.items()[0]).listeners.click(); await tick(5); // not awaited: an unguarded editor would wait for its own answer
  assert.strictEqual(s.posts("/v2/memories/edit").length, 1, "the second click is not sent while the first is running");
  assert.ok(uiText(s.items()[0]).includes("앞의 저장이 끝난 뒤 다시 눌러 주세요."), uiText(s.items()[0]));
  answers.shift()(OK({ status: "ok" })); await first; await tick(5);
  assert.ok(uiText(s.items()[0]).includes("first"), "the card shows the accepted value: " + uiText(s.items()[0]));
  const again = s.btn("저장", s.items()[0]).listeners.click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/memories/edit").map((p) => p.patch && p.patch.aspect), ["first", "original"], "after it ends the put-back value is sent");
  answers.shift()({ ok: false, status: 500, code: "store_failed" }); await again; await tick(5);
  const card = uiText(s.items()[0]);
  assert.ok(card.includes("first") && card.includes("백엔드가 값을 저장하지 못했어요."), "a failed save keeps the accepted value and says it failed: " + card);
  uiNoNull(s.body);
});
test("memories: while a save runs, its editor can be neither closed nor opened again, so a second editor cannot compare with old values", async () => {
  const list = { total: 1, memories: [{ id: "M82", turn: 2, turn_id: 4, kind: "view", body: "본문", owner: "리나", aspect: "original" }] };
  const raw = { id: "M82", kind: "view", body: "본문", owner: "N1", aspect: "original" };
  const answers = [];
  const s = uiSim([["/v2/memories", OK(list)], ["/v2/memories/detail", OK({ id: "M82", memory: raw, labels: { N1: "리나" }, related: [] })],
    ["/v2/names", OK({ names: [{ id: "N1", name: "리나", type: "person", memories: 1, aliases: [] }] })],
    ["/v2/memories/edit", () => new Promise((r) => answers.push(r))]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
  const area = () => uiAll(s.items()[0]).find((e) => e.tag === "textarea");
  const first = area();
  uiAll(s.items()[0]).find((e) => e.tag === "input" && e["aria-label"] === "생각의 갈래").value = "accepted-first";
  const saving = s.btn("저장", s.items()[0]).listeners.click(); await tick(5);
  await s.btn("취소", s.items()[0]).listeners.click(); await tick(5);
  assert.strictEqual(area(), first, "the editor stays while its save runs");
  assert.ok(uiText(s.items()[0]).includes("저장이 끝난 뒤 닫을 수 있어요."), uiText(s.items()[0]));
  await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
  assert.strictEqual(area(), first, "no second editor opens while the save runs");
  answers.shift()(OK({ status: "ok" })); await saving; await tick(5);
  assert.strictEqual(s.posts("/v2/memories/edit").length, 1);
  await s.btn("취소", s.items()[0]).listeners.click(); await tick(5);
  assert.ok(!area(), "after the save ends the editor closes");
  uiNoNull(s.body);
});
test("memories: a save on the way keeps a redrawn list's card of that memory from opening an editor on old values", async () => {
  for (const route of ["same tab", "other tab and back", "kind filter"]) {
    let stored = { id: "M83", kind: "view", body: "body", imp: 7, owner: "N1", aspect: "original" };
    const answers = [];
    const s = uiSim([["/v2/memories", () => OK({ total: 1, kinds: { view: 1 }, memories: [{ ...stored, turn: 2, turn_id: 4, owner: "name" }] })],
      ["/v2/memories/detail", () => OK({ id: "M83", memory: { ...stored }, labels: { N1: "name" }, related: [] })],
      ["/v2/names", OK({ names: [{ id: "N1", name: "name", type: "person", memories: 1, aliases: [] }], merges: [] })], ["/v2/memories/graph", OK({ nodes: [], edges: [], records: [] })],
      ["/v2/memories/edit", (body) => new Promise((r) => answers.push(() => {
        stored = { ...stored, ...body.patch, ...(body.body !== undefined ? { body: body.body } : {}), ...(body.imp !== undefined ? { imp: body.imp } : {}) };
        r(OK({ status: "ok" }));
      }))]]);
    s.ctx.setSub("list");
    await s.ctx.memoriesTab(s.body);
    await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
    uiAll(s.items()[0]).find((e) => e["aria-label"] === "생각의 갈래").value = "accepted-first";
    uiAll(s.items()[0]).find((e) => e.tag === "textarea").value = "accepted body";
    assert.ok(!uiAll(s.items()[0]).some((e) => e["aria-label"] === "중요도"));
    const saving = s.btn("저장", s.items()[0]).listeners.click(); await tick(1);
    if (route === "other tab and back") { await s.btn("관계도").listeners.click(); await tick(5); await s.btn("기억 목록").listeners.click(); }
    else if (route === "kind filter") await uiAll(s.body).find((e) => e.className === "ac2-kind" && uiText(e).startsWith("주관 기억")).listeners.click();
    else await s.btn("기억 목록").listeners.click();
    await tick(5);
    const card = s.items()[0];
    await s.btn("수정", card).listeners.click(); await tick(5);
    assert.ok(!uiAll(card).find((e) => e.tag === "textarea"), route + ": no editor opens while the save runs");
    assert.ok(uiText(card).includes("다른 작업을 처리하는 중이에요. 끝난 뒤 다시 눌러 주세요."), route + ": " + uiText(card));
    answers.shift()(); await saving; await tick(5);
    await s.btn("수정", card).listeners.click(); await tick(5);
    const aspect = uiAll(card).find((e) => e["aria-label"] === "생각의 갈래");
    assert.strictEqual(aspect.value, "accepted-first", route + ": the editor opened after the save reads the saved value");
    // the redrawn card held the old body and importance; the editor shows the
    // stored ones, so changing another field cannot write the old back
    assert.strictEqual(uiAll(card).find((e) => e.tag === "textarea").value, "accepted body", route);
    assert.ok(!uiAll(card).some((e) => e["aria-label"] === "중요도"), route);
    assert.strictEqual(s.posts("/v2/memories/edit")[0].imp, undefined, route);
    aspect.value = "original";
    const second = s.btn("저장", card).listeners.click(); await tick(1);
    answers.shift()(); await second;
    assert.strictEqual(s.posts("/v2/memories/edit").length, 2, route);
    assert.strictEqual(s.posts("/v2/memories/edit")[1].patch.aspect, "original", route + ": changing it back is sent");
    assert.strictEqual(stored.aspect, "original", route);
    assert.strictEqual(stored.body, "accepted body", route + ": the saved body stays");
    assert.strictEqual(stored.imp, 7, route + ": the saved importance stays");
    uiNoNull(s.body);
  }
});
test("memories: a card drawn before another save ended never writes the saved body or hidden importance back, whether its reads fail or are late", async () => {
  // the editor sends only what the user changed from what it showed
  const stale = async (mode) => {
    let stored = { id: "M84", kind: "view", body: "original body", imp: 2, owner: "N1", aspect: "original" };
    let details = 0, names = 0, late;
    const answers = [];
    const s = uiSim([["/v2/memories", () => OK({ total: 1, kinds: { view: 1 }, memories: [{ ...stored, turn: 2, turn_id: 4, owner: "name" }] })],
      ["/v2/memories/detail", () => { details++; if (details === 1) return OK({ memory: { ...stored } }); if (mode === "detail fails") return { ok: false, code: "store_failed" }; if (mode === "detail late") return new Promise((r) => { late = () => r(OK({ memory: { ...stored } })); }); return OK({ memory: { ...stored } }); }],
      ["/v2/names", () => { names++; return names > 1 && mode === "names fail" ? { ok: false, code: "store_failed" } : OK({ names: [{ id: "N1", name: "name", type: "person", aliases: [] }], merges: [] }); }],
      ["/v2/memories/edit", (b) => new Promise((r) => answers.push(() => { stored = { ...stored, ...(b.patch || {}), ...(b.body !== undefined ? { body: b.body } : {}), ...(b.imp !== undefined ? { imp: b.imp } : {}) }; r(OK({ status: "ok" })); }))]]);
    s.ctx.setSub("list");
    await s.ctx.memoriesTab(s.body);
    await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
    uiAll(s.items()[0]).find((e) => e.tag === "textarea").value = "accepted body";
    assert.ok(!uiAll(s.items()[0]).some((e) => e["aria-label"] === "중요도"));
    const first = s.btn("저장", s.items()[0]).listeners.click(); await tick(1);
    await s.btn("기억 목록").listeners.click(); await tick(5); // the list is read while that save is on the way
    answers.shift()(); await first; await tick(5);
    const card = s.items()[0];
    await s.btn("수정", card).listeners.click(); await tick(5);
    const field = (label) => uiAll(card).find((e) => e["aria-label"] === label || (label === "기억 내용" && e.tag === "textarea"));
    return { s, card, field, answers, stored: () => stored, late: () => late && late() };
  };
  for (const mode of ["names fail", "detail fails", "detail late"]) {
    let e = await stale(mode);
    if (mode === "detail late") { e.late(); await tick(5); }
    if (mode === "detail late") {
      e.field("생각의 갈래").value = "changed aspect";
      const saving = e.s.btn("저장", e.card).click(); await tick(1);
      assert.strictEqual(e.s.posts("/v2/memories/edit")[1].body, undefined, mode);
      e.answers.shift()(); await saving;
      assert.strictEqual(e.stored().aspect, "changed aspect");
    } else {
      assert.ok(uiText(e.card).includes("다른 칸은 읽지 못해 내용만 고칠 수 있어요."));
      await e.s.btn("저장", e.card).click();
      assert.strictEqual(e.s.posts("/v2/memories/edit").length, 1, mode + ": untouched editor sends nothing");
    }
    assert.strictEqual(e.stored().body, "accepted body", mode);
    assert.strictEqual(e.stored().imp, 2, mode);
    e = await stale(mode);
    e.field("기억 내용").value = "second body";
    const saving = e.s.btn("저장", e.card).listeners.click(); await tick(1);
    assert.strictEqual(e.s.posts("/v2/memories/edit")[1].imp, undefined, mode + ": the untouched importance is not sent");
    e.answers.shift()(); await saving;
    assert.strictEqual(e.stored().body, "second body", mode);
    assert.strictEqual(e.stored().imp, 2, mode);
  }
  // typed before a late read: the read does not replace it, and it is sent (0 is a value)
  const e = await stale("detail late");
  e.field("기억 내용").value = "user typed";
  e.late(); await tick(5);
  e.field("생각의 갈래").value = "";
  assert.strictEqual(e.field("기억 내용").value, "user typed");
  assert.strictEqual(e.field("생각의 갈래").value, "");
  const saving = e.s.btn("저장", e.card).listeners.click(); await tick(1);
  e.answers.shift()(); await saving;
  assert.strictEqual(e.stored().body, "user typed");
  assert.strictEqual(e.stored().aspect, "");
  assert.strictEqual(e.stored().imp, 2);
  uiNoNull(e.s.body);
});
test("memories: a read answered after the editor already saved does not put the older text back on screen", async () => {
  let stored = { id: "M85", kind: "view", body: "old body", imp: 2, owner: "N1", aspect: "a" };
  let lateDetail;
  const s = uiSim([["/v2/memories", () => OK({ total: 1, kinds: { view: 1 }, memories: [{ ...stored, turn: 2, turn_id: 4, owner: "name" }] })],
    ["/v2/memories/detail", () => new Promise((r) => { const at = { ...stored }; lateDetail = () => r(OK({ memory: at })); })],
    ["/v2/names", OK({ names: [{ id: "N1", name: "name", type: "person", aliases: [] }], merges: [] })],
    ["/v2/memories/edit", (b) => { stored = { ...stored, ...(b.body !== undefined ? { body: b.body } : {}) }; return OK({ status: "ok" }); }]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("수정", s.items()[0]).listeners.click(); await tick(5);
  const text = uiAll(s.items()[0]).find((e) => e.tag === "textarea");
  text.value = "new body";
  await s.btn("저장", s.items()[0]).listeners.click(); await tick(5);
  lateDetail(); await tick(5); // answered with the values from before the save
  assert.strictEqual(text.value, "new body", "the editor keeps what was saved");
  assert.strictEqual(stored.body, "new body");
  uiNoNull(s.body);
});
const DEDUP_BUTTON = "같은 이름/종류 한꺼번에 합치기";
const dedupName = (id, name, memories, type = "person") => ({ id, name, type, memories, aliases: [] });
const elena = dedupName("N12", "엘레나", 42, "Person");
const lina = dedupName("N7", "리나", 10);
const academy = dedupName("N20", "Academy", 12, "place");
const academyVariant = dedupName("N44", "academy", 2, "place");
const dedupPlan = (token) => ({
  plan_token: token,
  exact_groups: [{ keep: elena, merges: [dedupName("N35", "엘레나", 3), dedupName("N51", "엘레나", 0)], warnings: [], skip_reason: "" }],
  skipped_groups: [
    { keep: { ...lina, name: "" }, merges: [dedupName("N19", "", 2)], warnings: ["protected_name_change"], skip_reason: "protected_name_change" },
    { keep: dedupName("N8", "", 5), merges: [dedupName("N9", "", 1)], warnings: ["protection_check_unavailable"], skip_reason: "protection_check_unavailable" },
  ],
  case_candidates: [{ type: "place", items: [academy, academyVariant].map((n) => ({ ...n, inherited: false })) }],
  summary: { group_count: 1, merge_count: 2, skipped_group_count: 2, case_candidate_count: 1,
    memories: { count: 3, status: "available" }, other_sessions: { count: 1, status: "available" },
    flat_documents: { count: 3, status: "available" }, contextual_documents: { count: 0, status: "unavailable" } },
});
const showNames = async (s) => {
  s.ctx.setSub("names");
  await s.ctx.memoriesTab(s.body);
  await tick(1);
};

test("names dedup: the Names list loads while a legacy preview request is pending and survives its 404", async () => {
  let finish;
  const s = uiSim([["/v2/names", OK({ names: [elena], merges: [] })],
    ["/v2/names/dedup/preview", () => new Promise((resolve) => { finish = resolve; })]]);
  await showNames(s);
  assert.match(uiText(s.items()[0]), /엘레나/);
  assert.deepStrictEqual(s.calls.find((c) => c.path.startsWith("/v2/names?")), {
    path: "/v2/names?chat_id=A", method: "GET", body: null, timeoutMs: undefined,
  });
  assert.deepStrictEqual(s.posts("/v2/names/dedup/preview"), [{ chat_id: "A", include_counts: false }]);
  finish({ ok: false, status: 404 });
  await tick(1);
  assert.ok(s.btn(DEDUP_BUTTON));
  assert.match(uiText(s.items()[0]), /엘레나/);
  assert.ok(!uiAll(s.body).some((e) => e.className.includes("ac2-err") && uiShown(e)));
});

test("names dedup: a fresh preview shows counts and protected groups, then confirmation sends only its plan token and refreshes", async () => {
  const before = dedupPlan("a".repeat(64)), clicked = dedupPlan("b".repeat(64));
  let reads = 0, merged = false;
  const s = uiSim([["/v2/names", () => OK({ names: [elena, lina, academy, academyVariant], merges: merged ? [{ merge_id: 101, keep: "N12", merge: "N35" }] : [] })],
    ["/v2/names/dedup/preview", () => OK(merged ? { ...clicked, exact_groups: [] } : (++reads === 1 ? before : clicked))],
    ["/v2/names/dedup", () => { merged = true; return OK({ ok: true, merged_count: 2, merged_groups: 1, merge_ids: [101, 102], reindexed_sessions: 1 }); }]]);
  await showNames(s);
  assert.match(uiText(s.items()[0]), /인물/);
  await s.btn(DEDUP_BUTTON + " (2개)").click();
  const text = uiText(s.confirm());
  for (const line of ["1개 묶음에서 중복 2개", "기억이 가장 많은 항목", "바뀌는 기억 3개, 다른 채팅 1개",
    "임베딩 문서 3개, 문맥 문서 ?개", "엘레나 (인물): 남길 항목 기억 42개", "합칠 항목 2개 (기억 3개, 0개)",
    "일괄 합치기에서 제외된 묶음", "리나 (인물)", "N8 (인물)", "비밀 표시(숨김/모름)"]) assert.ok(text.includes(line), line);
  assert.doesNotMatch(text, /Academy|academy/);
  assert.deepStrictEqual(s.posts("/v2/names/dedup"), []);
  await s.btn("한꺼번에 합치기", s.confirm()).click();
  assert.deepStrictEqual(s.calls.filter((c) => c.path === "/v2/names/dedup"), [{
    path: "/v2/names/dedup", method: "POST", body: { chat_id: "A", plan_token: clicked.plan_token }, timeoutMs: 0,
  }]);
  assert.strictEqual(s.calls.filter((c) => c.path.startsWith("/v2/names?")).length, 2);
  assert.deepStrictEqual(s.posts("/v2/names/dedup/preview"), [false, true, false].map((include_counts) => ({ chat_id: "A", include_counts })));
  assert.deepStrictEqual(s.posts("/v2/names/merge"), []);
  assert.ok(!s.confirm());
  assert.ok(s.btn("되돌리기"));
  assert.match(uiText(s.body), /중복 이름 2개\(1개 묶음\)를 합쳤어요/);
});

test("names dedup: a 409 refreshes the list and badge, keeps the error visible, and requires a fresh preview", async () => {
  let read = 0, changed = false;
  const updatedName = { ...elena, name: "갱신된 이름" };
  const s = uiSim([["/v2/names", () => OK({ names: [changed ? updatedName : elena], merges: [] })],
    ["/v2/names/dedup/preview", () => {
      const plan = dedupPlan(String(++read).repeat(64));
      if (changed) {
        plan.exact_groups[0].keep = updatedName;
        plan.exact_groups[0].merges.pop();
        plan.summary.merge_count = 1;
      }
      return OK(plan);
    }],
    ["/v2/names/dedup", () => { changed = true; return { ok: false, status: 409, code: "dedup_plan_changed" }; }]]);
  await showNames(s);
  await s.btn(DEDUP_BUTTON + " (2개)").click();
  await s.btn("한꺼번에 합치기", s.confirm()).click();
  assert.strictEqual(s.calls.filter((c) => c.path.startsWith("/v2/names?")).length, 2);
  assert.match(uiText(s.items()[0]), /갱신된 이름/);
  assert.ok(s.btn(DEDUP_BUTTON + " (1개)"));
  const note = uiAll(s.body).find((e) => e.className === "ac2-msg ac2-err" && uiShown(e));
  assert.ok(note);
  assert.strictEqual(uiText(note), "미리보기 뒤 이름 목록이 바뀌었어요. 다시 확인해 주세요.");
  assert.ok(!s.confirm());
  await s.btn(DEDUP_BUTTON + " (1개)").click();
  await s.btn("한꺼번에 합치기", s.confirm()).click();
  assert.deepStrictEqual(s.posts("/v2/names/dedup").map((body) => body.plan_token), ["2".repeat(64), "4".repeat(64)]);
});

test("names dedup: a late click preview cannot replace a newer click preview", async () => {
  const pending = [];
  const oldPlan = dedupPlan("a".repeat(64));
  const latest = { ...oldPlan, exact_groups: [], case_candidates: [] };
  const s = uiSim([["/v2/names", OK({ names: [elena], merges: [] })],
    ["/v2/names/dedup/preview", () => new Promise((resolve) => pending.push(resolve))]]);
  await showNames(s);
  const first = s.btn(DEDUP_BUTTON).click(), second = s.btn(DEDUP_BUTTON).click();
  pending[2](OK(latest));
  await second;
  pending[1](OK(oldPlan));
  pending[0](OK(oldPlan));
  await first;
  await tick(1);
  assert.ok(s.btn(DEDUP_BUTTON + " (2개)"));
  assert.ok(!s.confirm());
  assert.match(uiText(s.body), /이름과 종류가 완전히 같은 중복 항목이 없어요/);
});

test("names dedup: a liveView refresh leaves an in-flight click preview usable", async () => {
  let finishClick, refreshed = false;
  const plan = dedupPlan("a".repeat(64));
  const s = uiSim([["/v2/names", () => OK({ names: [refreshed ? lina : elena], merges: [] })],
    ["/v2/names/dedup/preview", ({ include_counts }) => include_counts
      ? new Promise((resolve) => { finishClick = resolve; })
      : OK(refreshed ? { ...plan, exact_groups: [], case_candidates: [] } : plan)],
    ["/v2/names/dedup", OK({ merged_count: 2, merged_groups: 1 })]]);
  await showNames(s);
  const clicking = s.btn(DEDUP_BUTTON + " (2개)").click();
  refreshed = true;
  await vm.runInContext("refreshShown()", s.ctx);
  assert.match(uiText(s.items()[0]), /리나/);
  assert.deepStrictEqual(s.posts("/v2/names/dedup/preview"), [false, true, false].map((include_counts) => ({ chat_id: "A", include_counts })));
  finishClick(OK(plan));
  await clicking;
  assert.ok(s.btn(DEDUP_BUTTON));
  assert.match(uiText(s.confirm()), /바뀌는 기억 3개/);
  await s.btn("한꺼번에 합치기", s.confirm()).click();
  assert.deepStrictEqual(s.posts("/v2/names/dedup"), [{ chat_id: "A", plan_token: plan.plan_token }]);
});

test("names dedup: empty exact preview still shows exclusions and case variants use the manual pair preview", async () => {
  const plan = { ...dedupPlan("a".repeat(64)), exact_groups: [] };
  plan.summary.group_count = plan.summary.merge_count = 0;
  plan.case_candidates[0].items.splice(1, 0, dedupName("N21", " Academy ", 4, "place"));
  const s = uiSim([["/v2/names", OK({ names: [academy, academyVariant, lina], merges: [] })],
    ["/v2/names/dedup/preview", OK(plan)],
    ["/v2/names/merge/preview", OK({ counts: { memories: { count: 2, status: "available" } }, warnings: ["same_name_distinct_ids"] })],
    ["/v2/names/merge", OK({ ok: true })]]);
  await showNames(s);
  const candidates = () => uiAll(s.body).find((e) => e.className === "ac2-box" && uiText(e).includes("대소문자만 다른 이름 후보"));
  assert.match(uiText(candidates()), /Academy \(기억 12개\).*academy \(기억 2개\)/);
  await s.btn(DEDUP_BUTTON).click();
  assert.match(uiText(s.body), /이름과 종류가 완전히 같은 중복 항목이 없어요.*리나 \(인물\).*비밀 표시/);
  assert.ok(!s.btn("한꺼번에 합치기"));
  assert.strictEqual(s.btns("미리보고 합치기").length, 1);
  await s.btn("미리보고 합치기", candidates()).click();
  assert.match(uiText(s.confirm()), /academy → Academy.*합치면 바뀌는 기억 2개.*서로 다른 기록/);
  const pair = { chat_id: "A", keep: "N20", merge: "N44" };
  assert.deepStrictEqual(s.posts("/v2/names/merge/preview"), [pair]);
  assert.deepStrictEqual(s.posts("/v2/names/merge"), []);
  await s.btn("합치기", s.confirm()).click();
  assert.deepStrictEqual(s.calls.filter((c) => c.path === "/v2/names/merge"), [{
    path: "/v2/names/merge", method: "POST", body: pair, timeoutMs: 0,
  }]);
  assert.strictEqual(s.calls.filter((c) => c.path.startsWith("/v2/names?")).length, 2);
  assert.deepStrictEqual(s.posts("/v2/names/dedup"), []);
});

test("names: while a merge or undo runs, a list drawn again cannot send it a second time, and the list shown then reads the result", async () => {
  // one write at a time, and the view drawn during the write reads again after it
  for (const op of ["merge", "unmerge"]) {
    const before = { names: [{ id: "N1", name: "Keep", type: "person", memories: 1, aliases: ["Merge"], alias_ids: ["N2"] }, { id: "N3", name: "Other", type: "person", memories: 1, aliases: [] }], merges: [{ merge_id: 12, merge: "N2", keep: "N1" }] };
    const after = op === "merge"
      ? { names: [{ id: "N3", name: "Other", type: "person", memories: 2, aliases: ["Keep"], alias_ids: ["N1"] }], merges: [{ merge_id: 12, merge: "N2", keep: "N1" }, { merge_id: 13, merge: "N1", keep: "N3" }] }
      : { names: [{ id: "N1", name: "Keep", type: "person", memories: 1, aliases: [] }, { id: "N2", name: "Merge", type: "person", memories: 0, aliases: [] }, { id: "N3", name: "Other", type: "person", memories: 1, aliases: [] }], merges: [] };
    let done = false;
    const answers = [];
    const s = uiSim([["/v2/names/merge/preview", OK({ counts: {} })], ["/v2/names/" + op, () => new Promise((r) => answers.push(() => { done = true; r(OK({ status: "ok" })); }))], ["/v2/names", () => OK(done ? after : before)]]);
    s.ctx.setSub("names");
    await s.ctx.memoriesTab(s.body);
    await tick(5);
    const begin = async () => {
      if (op === "merge") { await s.btn("같은 것과 합치기", s.items()[0]).listeners.click(); const pick = uiAll(s.confirm() || s.body).find((e) => e.tag === "select"); if (pick) pick.value = "N3"; }
      else await s.btn("되돌리기", s.items().find((e) => uiText(e).includes("합침"))).listeners.click();
    };
    await begin();
    const running = s.btn(op === "merge" ? "합치기" : "되돌리기", s.confirm()).listeners.click(); await tick(1);
    s.body.replaceChildren(); await s.ctx.memoriesTab(s.body); await tick(5); // the list is drawn again while it runs
    await begin(); await tick(1);
    assert.ok(uiText(s.body).includes("다른 작업을 처리하는 중이에요. 끝난 뒤 다시 눌러 주세요."), op + ": " + uiText(s.body));
    assert.ok(!s.confirm(), op + ": no second confirmation opens, so nothing can be sent again");
    assert.strictEqual(s.posts("/v2/names/" + op).length, 1, op);
    answers.shift()(); await running; await tick(10);
    assert.strictEqual(s.posts("/v2/names/" + op).length, 1, op);
    const shown = uiText(s.body);
    if (op === "merge") assert.ok(shown.includes("Keep → Other 합침") || shown.includes("다른 이름 Keep"), "the list shown now has the merge: " + shown);
    else assert.ok(!shown.includes("Merge → Keep 합침") && shown.includes("Merge"), "the list shown now has the undo: " + shown);
    uiNoNull(s.body);
  }
});
test("memories: a body draft typed while the save runs is sent by the next save, with hidden importance untouched", async () => {
  // The comparison after a save is what that save sent
  const answers = [];
  const s = uiSim([["/v2/memories/edit", (b) => new Promise((r) => answers.push(() => r(OK({ status: "ok" }))))]]);
  vm.runInContext("this.makeCard = memoryCard;", s.ctx);
  const card = s.ctx.makeCard("A", { id: "M90", kind: "view", body: "body", imp: 2 }, null);
  s.body.append(card);
  await s.btn("수정", card).listeners.click(); await tick(1);
  assert.ok(!uiAll(card).some((e) => e["aria-label"] === "중요도"));
  const area = uiAll(card).find((e) => e.tag === "textarea");
  area.value = "first draft";
  const first = s.btn("저장", card).listeners.click(); await tick(1);
  area.value = "second draft";
  answers.shift()(); await first;
  const second = s.btn("저장", card).listeners.click(); await tick(1);
  assert.deepStrictEqual(s.posts("/v2/memories/edit").map((b) => b.body), ["first draft", "second draft"]);
  assert.ok(s.posts("/v2/memories/edit").every((b) => b.imp === undefined));
  answers.shift()(); await second;
  uiNoNull(s.body);
});
test("one write at a time: each of the six other confirmations sends once though its screen is drawn again, and the list shown then has the result", async () => {
  // cold start, one memory, chosen memories, a turn remake, a chat delete and the reindex
  for (const kind of ["one memory", "chosen memories", "turn remake", "cold start", "chat delete", "reindex"]) {
    const pending = [];
    let deleted = false;
    const mem = { id: "M1", kind: "view", body: "body" };
    const s = uiSim([
      ["/v2/memories", () => OK(deleted ? { total: 0, kinds: {}, memories: [] } : { total: 1, kinds: { view: 1 }, memories: [mem] })],
      ["/v2/memories/delete", () => new Promise((r) => pending.push(() => { deleted = true; r(OK({ remade: [] })); }))],
      ["/v2/chats/turns", OK({ total: 1, turns: [{ turn: 1, user: "u", reply: "a", memories: 1, state: "made" }] })],
      ["/v2/memories/turn/remake", () => new Promise((r) => pending.push(() => r(OK({}))))],
      ["/v2/chats/backfill", (b) => (b && b.max_turns !== undefined ? new Promise((r) => pending.push(() => r(OK({ turns: [] })))) : OK({ total: 0 }))],
      ["/v2/chats/delete", (b) => (b.dry_run ? OK({ deleted_turns: 1, deleted_memories: 1 }) : new Promise((r) => pending.push(() => { deleted = true; r(OK({ deleted_turns: 1, deleted_memories: 1 })); })))],
      ["/v2/chats", () => OK({ chats: deleted ? [] : [{ chat_id: "B", char_name: "", chat_name: "B", turns: 1, memories: { total: 1, event: 0, fact: 1, view: 0 }, names: 0 }], total: deleted ? 0 : 1 })],
      ["/v2/settings/hud", OK({ enabled: false })], ["/v2/runtime", OK({ embedding: { waiting_vectors: 1, failures: 0 } })], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })],
      ["/v2/system/reindex", (b) => (b ? new Promise((r) => pending.push(() => r(OK({ count: 1 })))) : OK({ count: 1, chats: 1, model: "synthetic" }))]]);
    vm.runInContext("coldSnapshot = async () => ({ synthetic: true });", s.ctx);
    let start, again, path, label;
    if (kind === "one memory" || kind === "chosen memories") {
      s.ctx.setSub("list"); await s.ctx.memoriesTab(s.body); path = "/v2/memories/delete"; label = "삭제";
      start = async () => {
        if (kind === "one memory") return s.btn("삭제", s.items()[0]).listeners.click();
        const choose = s.btn("여러 개 고르기"); // still choosing after the list was drawn again
        if (choose) { await choose.listeners.click(); await tick(3); }
        const c = uiAll(s.items()[0]).find((x) => x.type === "checkbox"); c.checked = true; c.listeners.change();
        await s.btn("고른 기억 1개 지우기").listeners.click();
      };
      again = () => uiAll(s.body).find((x) => x.className === "ac2-kind" && uiText(x).startsWith("주관 기억")).listeners.click();
    } else if (kind === "turn remake") {
      s.ctx.setSub("turns"); await s.ctx.memoriesTab(s.body); path = "/v2/memories/turn/remake"; label = "다시 만들기";
      start = () => s.btn("이 턴 다시 만들기").listeners.click(); again = () => s.btn("대화 원문").listeners.click();
    } else if (kind === "cold start") {
      s.ctx.setSub("cold"); await s.ctx.memoriesTab(s.body); path = "/v2/chats/backfill"; label = "실행";
      start = () => s.btn("콜드 스타트 실행").listeners.click(); again = () => { s.body.replaceChildren(); return s.ctx.memoriesTab(s.body); };
    } else if (kind === "chat delete") {
      await s.ctx.chatsTab(s.body, () => {}); path = "/v2/chats/delete"; label = "삭제";
      // UI v3: B's card (the open chat A's card is the one shown first)
      start = async () => { await uiChatRows(s).find((r) => uiText(uiAll(r).find((e) => e.tag === "b")) === "B").click(); return s.btn("삭제").listeners.click(); };
      again = () => s.btn("새로고침").listeners.click();
    } else {
      const mount = () => s.body.replaceChildren(s.ctx.maintenanceBox());
      mount(); path = "/v2/system/reindex"; label = "채우기";
      start = () => s.btn("빠진 벡터 채우기").listeners.click(); again = mount;
    }
    await tick(5);
    const sends = () => s.posts(path).filter((b) => !b.dry_run && (path !== "/v2/chats/backfill" || b.max_turns !== undefined)).length;
    await start(); await tick(5);
    const running = s.btn(label, s.confirm()).listeners.click(); await tick(1);
    await again(); await tick(5); // the screen is drawn again while it runs
    await start(); await tick(5);
    const second = s.confirm() && s.btn(label, s.confirm());
    if (second && !second.disabled) { second.listeners.click(); await tick(1); }
    assert.strictEqual(sends(), 1, kind + ": sent once");
    // either the reason, or the running confirmation itself where it stayed (an in-place reload)
    assert.ok(uiText(s.body).includes("다른 작업을 처리하는 중이에요") || uiText(s.body).includes("처리 중…"), kind + ": the reason is shown: " + uiText(s.body));
    pending.shift()(); await running; await tick(10);
    assert.strictEqual(sends(), 1, kind);
    if (kind === "one memory" || kind === "chosen memories") assert.ok(!s.items().some((e) => uiText(e).includes("body")), kind + ": the list shown now has no deleted memory: " + uiText(s.body));
    if (kind === "chat delete") {
      assert.ok(s.posts(path).length >= 2 && s.posts(path).every((b) => b.chat_id === "B"), kind + ": the chat asked for was B: " + JSON.stringify(s.posts(path)));
      assert.ok(!uiChatRows(s).some((r) => uiText(uiAll(r).find((e) => e.tag === "b")) === "B"), kind + ": the list shown now has no deleted chat: " + uiText(s.body));
    }
    uiNoNull(s.body);
  }
});
test("settings: the write under way is shown on every tab; a failure after its tab was left is told there, and nothing is sent twice", async () => {
  for (const outcome of ["failure", "success"]) {
    let finish, name = "First";
    const s = uiSim([["/v2/recovery", OK({ status: "not_configured", message: "synthetic", current_version: "fixture", update_available: false, apply_supported: false })],
      ["/v2/names", () => OK({ names: [{ id: "N1", name, type: "person", aliases: [], memories: 1 }], merges: [] })],
      ["/v2/names/edit", (b) => new Promise((r) => { finish = () => { if (outcome === "success") name = b.name; r(outcome === "success" ? OK({ status: "ok" }) : { ok: false, code: "store_failed" }); }; })]]);
    s.ctx.setTab("memories"); s.ctx.setSub("names");
    await s.ctx.openSettings(); await tick(5);
    const root = s.ctx.document.body;
    const tab = async (label) => { await uiNavButton(root, label).click(); await tick(10); };
    const items = () => uiAll(root).filter((e) => e.className === "ac2-item");
    const confirm = () => uiAll(root).find((e) => (" " + e.className + " ").includes(" ac2-confirm "));
    const shown = (text) => uiAll(root).some((e) => uiShown(e) && typeof e.children[0] === "string" && e.children[0].includes(text));
    await s.btn("이름 고치기", items()[0]).listeners.click();
    uiAll(confirm()).find((e) => e.tag === "input").value = "Second";
    const running = s.btn("이름 저장", confirm()).listeners.click(); await tick(1);
    assert.ok(shown("처리 중인 작업이 있어요"), uiText(root));
    await tab("연결"); // UI v3: a part of 설정
    assert.strictEqual(uiScreenTitle(root), "연결");
    assert.ok(shown("처리 중인 작업이 있어요"), "shown on another tab: " + uiText(root));
    await tab("인물"); // back to 인물 > 이름 정리
    assert.strictEqual(uiSegButton(root, "인물 갈래", "이름 정리")["aria-pressed"], "true");
    await s.ctx.openSettings(); await tick(10); // closed and opened again while it runs
    assert.ok(shown("처리 중인 작업이 있어요"), "shown when the screen is opened again: " + uiText(root));
    await s.btn("이름 고치기", items()[0]).listeners.click(); await tick(1);
    assert.ok(!confirm(), "no second confirmation opens");
    assert.strictEqual(s.posts("/v2/names/edit").length, 1);
    finish(); await running; await tick(10);
    if (outcome === "failure") assert.ok(shown("앞의 작업이 끝나지 못했어요"), "the failure is told on the screen shown now: " + uiText(root));
    else {
      assert.ok(!shown("처리 중인 작업이 있어요") && !shown("끝나지 못했어요"), uiText(root));
      assert.ok(uiText(items()[0]).includes("Second"), "the names shown now have the saved name: " + uiText(root));
    }
    assert.strictEqual(s.posts("/v2/names/edit").length, 1);
    uiNoNull(root);
  }
});
test("settings: a failure is told though its confirmation was cleared by a list read or the screen was closed, and an editor saving stays with its typing", async () => {
  // failures stay visible; a busy notice never covers an editor
  const fail = { ok: false, code: "store_failed" };
  const mem = { id: "M1", kind: "view", body: "body", imp: 2, turn: 1 };
  const setup = async (answers) => {
    const s = uiSim([["/v2/memories", () => OK({ total: 1, kinds: { view: 1 }, memories: [{ ...mem }] })], ...answers]);
    s.ctx.setTab("memories"); s.ctx.setSub("list");
    await s.ctx.openSettings(); await tick(5);
    const root = s.ctx.document.body;
    s.root = root;
    // UI v3 기억: a row of the stream; pressed, it opens to 고치기, 늘 넣기, 넣지 않기 and 지우기
    s.itemsNow = () => uiMemRows(root);
    s.confirmNow = () => uiAll(root).find((e) => (" " + e.className + " ").includes(" ac2-confirm "));
    s.visible = () => uiAll(root).filter(uiShown).flatMap((e) => [e.textContent || "", ...e.children.filter((x) => typeof x === "string")]).join(" ");
    assert.strictEqual(uiScreenTitle(root), "기억");
    return s;
  };
  // chosen memories: the list is read again in place (kind filter) while the delete runs
  let finish;
  let s = await setup([["/v2/memories/delete", () => new Promise((r) => { finish = r; })]]);
  await s.btn("여러 개 고르기", s.root).listeners.click(); await tick(3);
  const c = uiAll(s.itemsNow()[0]).find((e) => e.type === "checkbox"); c.checked = true; c.listeners.change();
  assert.ok(uiText(s.root).includes("1개 골랐어요"));
  await s.btn("지우기", s.root).listeners.click();
  let running = s.btn("지우기", s.confirmNow()).listeners.click(); await tick(1);
  const reads = s.calls.filter((x) => x.path.startsWith("/v2/memories?")).length;
  await uiAll(s.root).find((e) => e.className === "ac2-v3-sideitem" && uiText(e).startsWith("속마음")).listeners.click(); await tick(3);
  assert.ok(s.calls.filter((x) => x.path.startsWith("/v2/memories?")).length > reads && s.calls.at(-1).path.includes("&kind=view"), "the list was read again while the delete runs");
  finish(fail); await running; await tick(3);
  assert.match(s.visible(), /백엔드가 값을 저장하지 못했어요|끝나지 못했어요/, "bulk delete failure: " + s.visible());
  assert.strictEqual(s.posts("/v2/memories/delete").length, 1);
  // one memory: settings closed while it runs, then opened again
  s = await setup([["/v2/memories/delete", () => new Promise((r) => { finish = r; })]]);
  await uiMemOpen(s.itemsNow()[0]);
  await s.btn("지우기", s.itemsNow()[0]).listeners.click();
  running = s.btn("지우기", s.confirmNow()).listeners.click(); await tick(1);
  await uiLabelled(s.root, "닫기").listeners.click(); // UI v3: the top bar's close is an icon, named by its label
  finish(fail); await running;
  await s.ctx.openSettings(); await tick(3);
  assert.match(s.visible(), /끝나지 못했어요/, "failure told after opening again: " + s.visible());
  // an editor saving: its row's delete button says why above and leaves the editor and typing
  s = await setup([["/v2/memories/edit", () => new Promise((r) => { finish = r; })]]);
  const card = s.itemsNow()[0];
  await uiMemOpen(card);
  await s.btn("고치기", card).listeners.click();
  const field = uiAll(card).find((e) => e.tag === "textarea");
  field.value = "sent body";
  running = s.btn("저장", card).listeners.click(); await tick(1);
  field.value = "unsaved later body";
  await s.btn("지우기", card).listeners.click(); await tick(1);
  assert.ok(!s.confirmNow(), "no delete question opens over the editor");
  assert.ok(field.isConnected, "the editor stays");
  assert.match(s.visible(), /처리 중인 작업이 있어요/);
  finish(fail); await running; await tick(2);
  assert.ok(field.isConnected && field.value === "unsaved later body", "the typing stays");
  assert.match(s.visible(), /백엔드가 값을 저장하지 못했어요/, "the failure is told in the editor: " + s.visible());
  assert.strictEqual(s.posts("/v2/memories/delete").length, 0);
  uiNoNull(s.root);
});
test("lists: an older read answered after a newer one is not drawn, so a deleted row does not come back", async () => {
  // only the latest read of a list draws
  let deleted = false, finish, oldRead, reads = 0;
  const mem = { id: "M1", kind: "view", body: "body", imp: 2, turn: 1 };
  const s = uiSim([["/v2/memories", () => { reads++; if (reads === 2) return new Promise((r) => { oldRead = () => r(OK({ total: 1, kinds: { view: 1 }, memories: [{ ...mem }] })); }); return OK(deleted ? { total: 0, kinds: {}, memories: [] } : { total: 1, kinds: { view: 1 }, memories: [{ ...mem }] }); }],
    ["/v2/memories/delete", () => new Promise((r) => { finish = () => { deleted = true; r(OK({ remade: [] })); }; })]]);
  s.ctx.setSub("list");
  await s.ctx.memoriesTab(s.body);
  await s.btn("삭제", s.items()[0]).listeners.click();
  const p = s.btn("삭제", s.confirm()).listeners.click(); await tick(1);
  const filter = uiAll(s.body).find((e) => e.className === "ac2-kind" && uiText(e).startsWith("주관 기억")).listeners.click(); await tick(1);
  finish(); await p; await tick(2);
  oldRead(); await filter; await tick(2);
  assert.strictEqual(s.items().filter((e) => uiText(e).includes("body")).length, 0, "the deleted row stays gone: " + uiText(s.body));
  uiNoNull(s.body);
});
test("lists: in the turns, chats, cold start and reindex views an older read answered late is not drawn over a newer one", async () => {
  // only the latest read of each view draws
  const late = [];
  const once = (oldAnswer, newAnswer) => { let n = 0; return () => (++n === 1 ? new Promise((r) => late.push(() => r(oldAnswer))) : newAnswer); };
  const cases = [
    ["turns", "/v2/chats/turns", OK({ total: 1, turns: [{ turn: 1, user: "OLD-TURN", reply: "a", memories: 1, state: "made" }] }), OK({ total: 1, turns: [{ turn: 1, user: "NEW-TURN", reply: "a", memories: 1, state: "made" }] }),
      async (s) => { s.ctx.setSub("turns"); await s.ctx.memoriesTab(s.body); }, (s) => vm.runInContext("refreshShown()", s.ctx), "OLD-TURN", "NEW-TURN"],
    ["chats", "/v2/chats", OK({ chats: [{ chat_id: "B", char_name: "", chat_name: "OLD-CHAT", turns: 1, memories: { total: 1, event: 0, fact: 1, view: 0 }, names: 0 }], total: 1 }), OK({ chats: [{ chat_id: "B", char_name: "", chat_name: "NEW-CHAT", turns: 1, memories: { total: 1, event: 0, fact: 1, view: 0 }, names: 0 }], total: 1 }),
      async (s) => { await s.ctx.chatsTab(s.body, () => {}); }, (s) => s.btn("새로고침").listeners.click(), "OLD-CHAT", "NEW-CHAT"],
    ["cold start", "/v2/chats/backfill", OK({ total: 3, done: 1, failed: 0, waiting: 2 }), OK({ total: 3, done: 3, failed: 0, waiting: 0 }),
      async (s) => { s.ctx.setSub("cold"); await s.ctx.memoriesTab(s.body); }, (s) => vm.runInContext("refreshShown()", s.ctx), "1 / 3턴", "3 / 3턴"],
    ["reindex", "/v2/runtime", OK({ embedding: { waiting_vectors: 77, failures: 0 } }), OK({ embedding: { waiting_vectors: 5, failures: 0 } }),
      async (s) => { s.body.append(s.ctx.maintenanceBox()); }, (s) => s.btn("새로고침").listeners.click(), "77", "5"],
  ];
  for (const [kind, path, oldAnswer, newAnswer, open, again, oldText, newText] of cases) {
    late.length = 0;
    // COLD_IDLE: the chats view's card of the open chat reads its 지난 대화로 기억 만들기 progress (after the path under test)
    const s = uiSim([[path, once(oldAnswer, newAnswer)], ["/v2/settings/hud", OK({ enabled: false })], ["/v2/chats/attach", OK({ chats: [], turns: 0, memories: 0 })], COLD_IDLE]);
    vm.runInContext("coldSnapshot = async () => ({ synthetic: true });", s.ctx);
    const opening = open(s); await tick(3); // the first read waits
    await again(s); await tick(5); // a newer read of the same view answers first
    assert.ok(uiText(s.body).includes(newText), kind + ": " + uiText(s.body));
    for (const r of late) r(); await opening; await tick(5);
    assert.ok(uiText(s.body).includes(newText) && !uiText(s.body).includes(oldText), kind + ": the older answer is not drawn: " + uiText(s.body));
    uiNoNull(s.body);
  }
});
test("names: an open name editor keeps its typing while another name saves, and a failed save keeps its input to retry", async () => {
  // a busy notice or a failure never replaces a confirmation's inputs
  const names = { names: [{ id: "N1", name: "FIRST", type: "person", memories: 1, aliases: [] }, { id: "N2", name: "SECOND", type: "person", memories: 1, aliases: [] }], merges: [] };
  const answers = [];
  const s = uiSim([["/v2/names", () => OK(names)], ["/v2/names/edit", () => new Promise((r) => answers.push(r))]]);
  s.ctx.setSub("names");
  await s.ctx.memoriesTab(s.body);
  await tick(5);
  const row = (name) => s.items().find((e) => uiText(e).includes(name));
  const confirmOf = (r) => uiAll(r).find((e) => (" " + e.className + " ").includes(" ac2-confirm "));
  await s.btn("이름 고치기", row("FIRST")).listeners.click();
  await s.btn("이름 고치기", row("SECOND")).listeners.click();
  const second = uiAll(confirmOf(row("SECOND"))).find((e) => e.tag === "input");
  second.value = "UNSAVED_SECOND_NAME";
  const first = s.btn("이름 저장", confirmOf(row("FIRST"))).listeners.click(); await tick(1);
  await s.btn("이름 고치기", row("SECOND")).listeners.click(); await tick(1); // its row button again
  assert.ok(second.isConnected && second.value === "UNSAVED_SECOND_NAME", "the typing stays when the row button is pressed");
  await s.btn("이름 저장", confirmOf(row("SECOND"))).listeners.click(); await tick(1); // its own save
  assert.ok(second.isConnected, "the typing stays when its save waits");
  assert.ok(uiText(confirmOf(row("SECOND"))).includes("다른 작업을 처리하는 중이에요"), uiText(row("SECOND")));
  assert.strictEqual(s.posts("/v2/names/edit").length, 1, "nothing more is sent");
  answers.shift()({ ok: false, code: "store_failed" }); await first; await tick(5);
  const firstInput = uiAll(confirmOf(row("FIRST"))).find((e) => e.tag === "input");
  assert.ok(firstInput && firstInput.isConnected, "a failed save keeps its input to fix and retry");
  assert.ok(uiText(confirmOf(row("FIRST"))).includes("백엔드가 값을 저장하지 못했어요"), uiText(row("FIRST")));
  uiNoNull(s.body);
});
test("maintenance: pressing the reindex button again while it runs keeps its running confirmation", async () => {
  let resolve;
  const s = uiSim([["/v2/settings/hud", OK({ enabled: false })], ["/v2/runtime", OK({ embedding: { waiting_vectors: 1, failures: 0 } })],
    ["/v2/system/reindex", (b) => (b ? new Promise((r) => { resolve = r; }) : OK({ count: 1, chats: 1, model: "synthetic" }))]]);
  s.body.append(s.ctx.maintenanceBox()); await tick(5);
  await s.btn("빠진 벡터 채우기").listeners.click(); await tick(5);
  const p = s.btn("채우기", s.confirm()).listeners.click(); await tick(1);
  const before = s.confirm();
  const reads = s.calls.filter((c) => c.path.startsWith("/v2/system/reindex?")).length;
  await s.btn("빠진 벡터 채우기").listeners.click(); await tick(5);
  assert.strictEqual(s.confirm(), before, "the running confirmation stays");
  assert.strictEqual(s.calls.filter((c) => c.path.startsWith("/v2/system/reindex?")).length, reads, "nothing is read again, so a changed count cannot hide it");
  assert.ok(uiText(before).includes("처리 중…"));
  assert.strictEqual(s.posts("/v2/system/reindex").length, 1);
  resolve(OK({ count: 1 })); await p; await tick(5);
  uiNoNull(s.body);
});
test("status: the backend's count of chats being worked on now is shown", async () => {
  const s = uiSim([["/v2/runtime", OK({ chip: "done", version: "fixture", chat: "A", generation: { critic: {}, chat: {}, running_chats: 2 }, embedding: { running_chats: 1 }, activity: [] })], ["/v2/settings/hud", OK({ enabled: false })]]);
  await s.ctx.statusTab(s.body);
  const t = uiText(s.body);
  assert.ok(t.includes("지금 기억을 만드는 채팅2") && t.includes("지금 벡터를 만드는 채팅1"), t);
});
test("maintenance: the HUD setting saves at once; reindex shows the targets and cost before it runs; the reset takes the exact phrase", async () => {
  let embeddingOn = true;
  const s = uiSim([["/v2/settings/hud", (b) => OK(b || { enabled: true, compact: true })], ["/v2/runtime", OK({ embedding: { waiting_vectors: 5, failures: 1 } })],
    ["/v2/system/reindex", (b, path) => (!embeddingOn ? { ok: false, status: 400, code: "embedding_off" } : b ? OK({ count: 7 }) : OK({ count: 7, chats: path.includes("chat_id") ? 1 : 3, model: "voyage-context-4" }))],
    ["/v2/system/reset", (b) => (b.phrase === "전체 DB 초기화" ? OK({ status: "ok" }) : { ok: false, status: 400, code: "reset_phrase_mismatch" })]], { id: "A", name: "리나 / 첫 채팅", open: "A", isOpen: true });
  s.body.append(s.ctx.maintenanceBox());
  await tick(5);
  const on = uiAll(s.body).find((e) => e.id === "ac2-hud-on");
  assert.strictEqual(on.role, "switch");
  assert.strictEqual(on["aria-checked"], "true");
  await on.listeners.click();
  assert.deepStrictEqual(s.posts("/v2/settings/hud"), [{ enabled: false, compact: true }]);
  assert.strictEqual(on["aria-checked"], "false", "the switch shows off");
  assert.strictEqual(s.hudChanges(), 1, "the HUD is told");
  assert.ok(uiText(s.body).includes("벡터를 기다리는 기억5"));
  await s.btn("빠진 벡터 채우기").listeners.click();
  assert.ok(uiText(s.confirm()).includes("대상: 리나 / 첫 채팅, 1개 채팅, 7개 기억, voyage-context-4") && uiText(s.confirm()).includes("비용이 들어요"));
  assert.strictEqual(s.posts("/v2/system/reindex").length, 0);
  await s.btn("채우기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/system/reindex"), [{ mode: "missing", chat_id: "A" }]);
  await uiSegButton(s.body, "정비 대상", "모든 채팅").click(); // UI v3: the scope is a segmented choice
  assert.strictEqual(uiSegButton(s.body, "정비 대상", "모든 채팅")["aria-pressed"], "true");
  await s.btn("벡터 전부 다시 만들기").listeners.click();
  await s.btn("다시 만들기", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/system/reindex").at(-1), { mode: "all" });
  embeddingOn = false;
  await s.btn("빠진 벡터 채우기").listeners.click();
  assert.ok(uiText(s.body).includes("임베딩이 꺼져 있어요") && !s.confirm());
  const phrase = uiAll(s.body).find((e) => e["aria-label"] === "초기화 확인 문구");
  assert.strictEqual(s.btn("전체 DB 초기화").disabled, true, "off before the phrase is typed");
  phrase.value = "전체 DB 초기화 "; phrase.listeners.input();
  assert.strictEqual(s.btn("전체 DB 초기화").disabled, true, "off while the phrase differs, even by a space");
  s.btn("전체 DB 초기화").click();
  assert.strictEqual(s.posts("/v2/system/reset").length, 0, "a press on the disabled button sends nothing");
  await s.btn("전체 DB 초기화").listeners.click(); // past the button: told here, still nothing sent
  assert.ok(uiText(s.body).includes("‘전체 DB 초기화’를 정확히 입력해 주세요"));
  assert.strictEqual(s.posts("/v2/system/reset").length, 0);
  phrase.value = "전체 DB 초기화"; phrase.listeners.input();
  assert.strictEqual(s.btn("전체 DB 초기화").disabled, false, "on for the exact phrase");
  await s.btn("전체 DB 초기화").click();
  assert.strictEqual(s.btn("전체 DB 초기화").disabled, true, "off again after the reset");
  assert.deepStrictEqual(s.posts("/v2/system/reset").map((b) => b.phrase), ["전체 DB 초기화"], "only the exact phrase is ever sent; the backend checks it again");
  assert.ok(uiText(s.body).includes("모든 채팅의 기록을 지웠어요"));
  uiNoNull(s.body);
});

test("1.4 I255: the chip tells the latest reply, stored and not yet confirmed, is made into memory at the next input, once nothing earlier is under way", async () => {
  const turn = (n, replied, confirmed, gen, count) => ({ turn: n, stages: [{ key: "observed", state: "done" }, { key: "response_saved", state: replied ? "done" : "waiting" },
    { key: "confirmed", state: confirmed ? "done" : "waiting" }, { key: "generation", state: gen, count }] });
  // what the folded pill says, then the open card with each turn's line
  const chipOf = async (turns) => {
    const v = u6View(false);
    v.turns = turns;
    const h = await u6Host({ hud: v });
    await tick(30);
    const pill = u6Text(h.root).trim();
    await hudOpen(h);
    const card = u6Text(h.root);
    await h.close();
    return { pill, card };
  };
  // one turn: replied, waiting for the next input
  assert.match((await chipOf([turn(1, true, false, "waiting")])).card, /1턴 다음 말을 보내면 기억해요/);
  // two turns, newest first: the latest waits for the next input, the earlier is stored
  const two = await chipOf([turn(2, true, false, "waiting"), turn(1, true, true, "done", 2)]);
  assert.strictEqual(two.pill, "기억 정리 완료");
  assert.match(two.card, /1턴 새 기억 2개를 남겼어요 2턴 다음 말을 보내면 기억해요/);
  // the earlier turn's memory is still being made: that is told first
  const busy = await chipOf([turn(2, true, false, "waiting"), turn(1, true, true, "running")]);
  assert.strictEqual(busy.pill, "기억하는 중");
  assert.match(busy.card, /1턴 지금 기억하고 있어요/);
  // no reply yet: not told
  const noReply = await chipOf([turn(1, false, false, "waiting")]);
  assert.ok(!noReply.card.includes("다음 말을 보내면 기억해요"), noReply.card);
  // the latest turn off, or its memory already made (a backfill): told as such
  assert.strictEqual((await chipOf([turn(1, true, false, "off")])).pill, "이번 턴은 기억 안 함");
  assert.match((await chipOf([turn(1, true, false, "done", 1)])).card, /1턴 새 기억 1개를 남겼어요/);
  assert.match((await chipOf([turn(2, true, false, "done", 1), turn(1, true, true, "done", 2)])).card, /1턴 새 기억 2개를 남겼어요 2턴 새 기억 1개를 남겼어요/);
  // confirmed and waiting for its memory: the usual waiting
  const confirmed = await chipOf([turn(1, true, true, "waiting")]);
  assert.strictEqual(confirmed.pill, "기억하는 중");
  assert.ok(confirmed.card.includes("1턴 곧 기억할게요") && !confirmed.card.includes("다음 말을 보내면"), confirmed.card);
});

test("turn HUD: off draws nothing; on, the chip names the memory given and the last turn's state, and it asks again only while a turn is under way", async () => {
  const off = u6View(false); off.settings.enabled = false;
  const h0 = await u6Host({ hud: off });
  assert.strictEqual(h0.root.children.length, 0);
  assert.strictEqual(h0.permissions(), 0, "the page is not asked for while the HUD is off");
  await h0.close();
  const h = await u6Host({ hud: u6View(true) });
  await tick(30);
  assert.ok(u6Text(h.root).includes("기억하는 중"), u6Text(h.root));
  assert.ok(!u6Text(h.root).includes("M7") && !u6Text(h.root).includes("17/100"), "the memory given stays off the chat screen (user 10-28)");
  assert.ok(hudPill(h) && !hudButton(h, "접기"), "compact: one line");
  assert.strictEqual(h.pending().length, 1, "under way: asked again");
  const reads = h.reads();
  h.state.hud = u6View(false);
  await h.fire();
  assert.strictEqual(h.reads(), reads, "asking again does not read the host chat");
  assert.ok(u6Text(h.root).includes("기억 정리 완료"), u6Text(h.root));
  assert.strictEqual(h.pending().length, 0, "done: no more asking");
  const asks = h.asks.length;
  const payload = [{ role: "user", content: "hi" }];
  let out = payload;
  for (const fn of h.host.handlers.beforeRequest) out = await fn(out, "model");
  await tick(30);
  assert.strictEqual(out, payload);
  assert.ok(h.asks.length > asks, "a request tells the HUD");
  await h.close();
  assert.strictEqual(h.root.children.length, 0, "unload removes the chip");
});

for (const failure of ["listener", "root", "both"]) test("bugfix C M(HUD): cleanup continues and redraws after " + failure + " removal fails", async () => {
  const h = await u6Host({ hud: u6View(true) });
  const old = h.root.children[0], removeRoot = old.remove.bind(old);
  const listeners = [...u6All(old), h.root].flatMap((el) => Object.keys(el.listeners).map((id) => ({ el, id })));
  const attempts = [];
  let restoreBody;
  let rootAttempts = 0;
  for (const el of new Set(listeners.map((l) => l.el))) {
    const removeListener = el.removeEventListener.bind(el);
    if (el === h.root) restoreBody = () => { el.removeEventListener = removeListener; };
    el.removeEventListener = async (type, id) => {
      attempts.push({ el, id });
      if (failure !== "root" && el === listeners[0].el && id === listeners[0].id) throw new Error("synthetic listener removal failure");
      return removeListener(type, id);
    };
  }
  old.remove = async () => { rootAttempts++; if (failure !== "listener") throw new Error("synthetic root removal failure"); await removeRoot(); };
  try {
    h.state.hud = u6View(true, true);
    await h.fire();
    assert.deepStrictEqual(attempts, listeners, "every registered listener is cleaned despite an earlier failure");
    assert.strictEqual(rootAttempts, 1, "root cleanup is attempted even when a listener fails");
    assert.ok(h.root.children.some((el) => el !== old && u6Text(el).includes("3턴을 기억 못 했어요")), "the changed HUD is drawn despite cleanup errors");
    restoreBody(); // later registrations on the body have their own listener ids
    await removeRoot(); // the host can retain the old node when its remove failed
    h.state.hud = u6View(true);
    await h.fire();
    assert.strictEqual(attempts.length, listeners.length, "old listener references were cleared");
    assert.strictEqual(rootAttempts, 1, "the old root reference was cleared");
    assert.strictEqual(h.root.children.length, 1, "later HUD redraws keep working");
    assert.ok(u6Text(h.root).includes("기억하는 중"), u6Text(h.root));
  } finally { await removeRoot(); await h.close(); }
});

test("turn HUD: the detail panel opens without errors under the host attribute restriction and still closes", async () => {
  const h = await u6Host({ hud: u6View(true) });
  try {
    const element = new U6Element("button");
    assert.throws(() => element.setAttribute("aria-label", "닫기"), {
      message: "Can only set attributes starting with 'x-' for security reasons. for other attributes, use dedicated methods.",
    });
    element.setAttribute("x-test", 1);
    assert.strictEqual(element["x-test"], "1");
    const chip = u6All(h.root).find((e) => e.tag === "button");
    assert.ok(chip, "the compact HUD is visible before opening");
    await chip.click(); await tick(20);
    assert.deepStrictEqual(h.warnings, [], "opening the panel must not log a HUD error");
    const panel = h.root.children[0]?.children[0];
    assert.ok(panel && hudButton(h, "접기") && u6Text(panel).includes("3턴 지금 기억하고 있어요"), "the detail panel is attached to the host page");
    await h.fire();
    assert.deepStrictEqual(h.warnings, [], "polling the open panel must not repeat a HUD error");
    assert.strictEqual(h.root.children[0].children[0], panel, "the detail panel stays visible after polling");
    await hudSteps(h);
    assert.deepStrictEqual(h.warnings, [], "opening the steps must not log a HUD error");
    const close = hudButton(h, "숨기기");
    assert.ok(close, "the close button is visible");
    await close.click(); await tick(20);
    assert.strictEqual(h.root.children.length, 0, "the close button still dismisses the HUD");
    assert.deepStrictEqual(h.warnings, [], "closing the panel must not log a HUD error");
  } finally { await h.close(); }
});

test("turn HUD: the chip opens to the memory given and the stages; a failed turn offers its retry; closing hides it", async () => {
  const h = await u6Host({ hud: u6View(false, true) });
  await tick(30);
  assert.ok(u6Text(h.root).includes("3턴을 기억 못 했어요"), u6Text(h.root));
  assert.ok(hudButton(h, "다시"), "the pill offers the retry too");
  await hudOpen(h); await tick(20);
  assert.ok(!u6Text(h.root).includes("synthetic error"), "the stored error is shown only when asked for");
  await hudButton(h, "오류 내용 보기").click();
  await hudSteps(h);
  const t = u6Text(h.root);
  assert.ok(t.includes("기억 만들기 실패") && t.includes("synthetic error") && t.includes("자동 재시도 끝") && t.includes("리롤로 바뀐 답을 반영했어요"), t);
  assert.ok(!t.includes("17/100") && !t.includes("넣은 기억 1개"), "no memory content on the chat screen");
  const retry = u6All(h.root).find((e) => e.tag === "button" && e.text === "지금 다시");
  assert.ok(retry, "a failed turn offers its retry");
  await retry.click(); await tick(20);
  assert.deepStrictEqual(h.posts.find((p) => p.url.endsWith("/v2/runtime/retry")).body, { chat_id: "chat-1", turn: 3 });
  assert.ok(!u6All(h.root).some((e) => e.text === "지금 다시"), "after the retry the turn runs again: no retry button");
  assert.ok(hudButton(h, "넣은 기억 보기"), "the panel's way to what was given");
  await hudButton(h, "숨기기").click(); await tick(20);
  assert.strictEqual(h.root.children.length, 0, "closed");
  await h.close();
});

for (const older of [false, true]) test("Issue 9: HUD shows the display turn and retries the internal turn" + (older ? " for older failures" : ""), async () => {
  const view = u6View(false, !older);
  if (older) {
    view.turns[0].turn = 344;
    view.turns[0].display_turn = 343;
    view.failures = [{ turn: 343, display_turn: 342, state: "failed", retry: true }];
  } else {
    view.turns[0].turn = 343;
    view.turns[0].display_turn = 342;
  }
  view.notices = [
    { turn: 0, display_turn: 0, kind: "response_revised" },
    { turn: 342, display_turn: 0, kind: "turn_deleted" },
  ];
  const h = await u6Host({ hud: view });
  try {
    await tick(30);
    assert.match(u6Text(h.root), /342턴을 기억 못 했어요/);
    await hudOpen(h);
    await hudSteps(h);
    await tick(20);
    const panel = u6Text(h.root);
    assert.ok(panel.includes("342턴, 자동 재시도 끝") && (!older || panel.includes("343턴")), panel);
    assert.ok(panel.includes("0턴, 고친 답을 반영했어요"), panel);
    assert.ok(panel.includes("삭제된 턴, 삭제를 반영했어요"), panel);
    assert.ok(!panel.includes("342턴, 삭제를 반영했어요") && !panel.includes("343턴을 기억 못 했어요"), panel);
    const retry = u6All(h.root).find((e) => e.tag === "button" && e.text === "지금 다시");
    assert.ok(retry, panel);
    await retry.click();
    assert.deepStrictEqual(h.posts.find((p) => p.url.endsWith("/v2/runtime/retry")).body, { chat_id: "chat-1", turn: 343 });
  } finally {
    await h.close();
  }
});

test("turn HUD: the wrapper sits at the lower right and its card scrolls inside the screen", async () => {
  const h = await u6Host({ hud: u6View(false) });
  try {
    const wrap = h.root.children[0];
    assert.match(wrap.style, /position:fixed;right:clamp\(12px,calc\(12px - 0px\),calc\(100vw - min\(280px,calc\(100vw - 24px\)\)\)\);bottom:clamp\(12px,calc\(62px \+ env\(safe-area-inset-bottom,0px\) - 0px\),calc\(100vh - 80px\)\)/);
    assert.ok(wrap.style.includes("pointer-events:none"), "the room around the pill stays the page's");
    assert.ok(hudPill(h).style.includes("pointer-events:auto"));
    assert.ok(wrap.style.includes("width:min(276px,calc(100vw - 24px))"), "narrow (user 11-08)");
    await hudOpen(h);
    await tick(20);
    const expanded = h.root.children[0];
    assert.strictEqual(expanded.style, wrap.style);
    const panel = expanded.children[0];
    assert.strictEqual(panel.tag, "div");
    assert.ok(panel.style.includes("max-height:max(60px,calc(100vh - clamp(12px,calc(62px + env(safe-area-inset-bottom,0px) - 0px),calc(100vh - 80px)) - 12px));overflow:auto"), panel.style);
    assert.ok(hudButton(h, "접기") && u6Text(panel).includes("새 기억 2개를 남겼어요"));
  } finally { await h.close(); }
});

test("turn HUD: a refused page permission leaves requests, the chip and the settings working", async () => {
  const h = await u6Host({ hud: u6View(true), permissionError: true });
  await tick(30);
  assert.strictEqual(h.root.children.length, 0);
  const payload = [{ role: "user", content: "hi" }];
  let out = payload;
  for (const fn of h.host.handlers.beforeRequest) out = await fn(out, "model");
  assert.strictEqual(out, payload);
  for (const fn of h.host.handlers.afterRequest) assert.strictEqual(await fn("reply", "model"), "reply");
  assert.ok(h.settings.some((x) => x.id === "ac2-settings"), "the settings stay registered");
  await h.close();
});
test("turn HUD: an unchanged view keeps the same chip, puts it back when the page took it out, and rebuilds when the state changes", async () => {
  // the host never releases an element it handed out (apiV3 registry), so
  // rebuilding an unchanged chip on every poll piles them up
  const h = await u6Host({ hud: u6View(true) });
  try {
    const chip = h.root.children[0];
    assert.ok(chip && u6Text(chip).includes("기억하는 중"));
    for (let i = 0; i < 3; i++) await h.fire();
    assert.strictEqual(h.root.children.length, 1);
    assert.strictEqual(h.root.children[0], chip, "an unchanged view must not build a new chip");
    await chip.remove();
    assert.strictEqual(h.root.children.length, 0);
    await h.fire();
    assert.strictEqual(h.root.children.length, 1, "the chip must come back after the page removed it");
    assert.strictEqual(h.root.children[0], chip);
    h.state.hud = u6View(false);
    await h.fire();
    assert.strictEqual(h.root.children.length, 1);
    assert.notStrictEqual(h.root.children[0], chip, "a changed state draws again");
    assert.ok(u6Text(h.root).includes("기억 정리 완료"));
  } finally { await h.close(); }
});
// HUD rebuild: failures show red with what happened and where the retry
// stands; a request that never reached the backend is shown; a retry is
// told while it runs.
test("turn HUD: a memory request that does not reach the backend says so until one does", async () => {
  const h = await u6Host({ hud: u6View(false) });
  try {
    await tick(20);
    assert.ok(u6Text(h.root).includes("기억 정리 완료"), u6Text(h.root));
    h.state.backendUp = false;
    const payload = [{ role: "user", content: "hi" }];
    let out = payload;
    for (const fn of h.host.handlers.beforeRequest) out = await fn(out, "model");
    await tick(30);
    assert.strictEqual(out, payload, "the request goes on unchanged");
    assert.ok(u6Text(h.root).includes("기억 없이 보냈어요") && hudButton(h, "다시 연결"), u6Text(h.root));
    await hudOpen(h); await tick(20);
    assert.ok(u6Text(h.root).includes("백엔드 연결 실패") && u6Text(h.root).includes("이 요청은 기억 없이 보냈어요") && u6Text(h.root).includes("연결할 수 없음"), u6Text(h.root));
    h.state.backendUp = true;
    for (const fn of h.host.handlers.beforeRequest) out = await fn(payload, "model");
    await tick(30);
    assert.ok(!/연결 실패|기억 없이/.test(u6Text(h.root)), "a request that reached the backend clears it: " + u6Text(h.root));
  } finally { await h.close(); }
});
test("turn HUD: a failed call waiting for its retry is a warning with the try count and next time, red once given up; a retry running says so", async () => {
  const view = u6View(false, true);
  view.turns[0].stages[1].state = "retry_waiting";
  Object.assign(view.turns[0], { attempt: 2, attempts: 4, next_at: "2026-10-28T00:05:00Z" });
  view.active = true; // Go follows a turn whose generation has not ended
  const h = await u6Host({ hud: view });
  try {
    await tick(20);
    assert.ok(u6Text(h.root).includes("3턴 실패, 곧 다시") && hudButton(h, "지금"), u6Text(h.root));
    const dot = () => u6All(hudPill(h)).find((e) => e.tag === "span" && e.style.includes("border-radius:50%"));
    assert.match(dot().style, /background:#AD3F0B\b/, "still to be retried: the warning colour");
    await hudOpen(h); await tick(20);
    assert.ok(u6Text(h.root).includes("4번 중 2번째 실패, 다음 시도") && u6All(h.root).some((e) => e.text === "지금 다시"), u6Text(h.root));
    const running = u6View(true);
    Object.assign(running.turns[0], { attempt: 2, attempts: 4, retried: true });
    h.state.hud = running;
    await h.fire();
    await hudSteps(h);
    assert.ok(u6Text(h.root).includes("지금 기억하고 있어요") && u6Text(h.root).includes("다시 시도 중") && u6Text(h.root).includes("4번 중 2번째"), u6Text(h.root));
    // given up: red
    h.state.hud = u6View(true, true);
    await h.fire();
    await hudButton(h, "접기").click();
    assert.ok(u6Text(h.root).includes("3턴을 기억 못 했어요"), u6Text(h.root));
    assert.match(dot().style, /background:#B3261E\b/, "a failure that is not retried has the red dot");
  } finally { await h.close(); }
});
test("turn HUD: the memory choice of a preprocessing mode is shown, and a fallback says why; no memory text is shown", async () => {
  const view = u6View(false);
  view.turns[0].stages.splice(1, 0, { key: "injected", state: "done", elapsed_ms: 300, count: 11 });
  view.turns[0].injection.preprocess = { mode: "jev", ran: "jev", decision_calls: 3, removed: 2, added: 3, ms: 2400 };
  view.settings.compact = false;
  const h = await u6Host({ hud: view });
  try {
    await tick(20);
    await hudSteps(h);
    const t = u6Text(h.root);
    assert.ok(t.includes("기억 고르기 2.4초") && t.includes("판정 모델, 판정 3번, 뺌 2, 더함 3") && t.includes("기억 넣음 0.3초") && t.includes("11개"), t);
    assert.ok(!t.includes("17/100") && !t.includes("M7"), "no memory content");
    const fb = u6View(false);
    fb.settings.compact = false;
    fb.turns[0].injection.preprocess = { mode: "ai", ran: "go", fallback: "ai_failed", ai_calls: 1, removed: 0, added: 0, ms: 900 };
    h.state.hud = fb;
    await h.close();
    const h2 = await u6Host({ hud: fb });
    await tick(20);
    await hudSteps(h2);
    assert.ok(u6Text(h2.root).includes("AI 못 함 → Go 기본, AI 실패"), u6Text(h2.root));
    await h2.close();
  } finally { }
});
test("turn HUD (1.6 REQ-v2 7.4): no memory delivered is told with its reason, not as a warning; nothing to choose is a skip", async () => {
  const view = u6View(false);
  view.turns[0].stages.splice(1, 0, { key: "injected", state: "done", elapsed_ms: 200, count: 0, reason: "all_in_window", window_from: "payload" });
  view.turns[0].injection.preprocess = { mode: "jev", ran: "go", fallback: "nothing_to_choose", removed: 0, added: 0, ms: 0 };
  view.settings.compact = false;
  const h = await u6Host({ hud: view });
  try {
    await tick(20);
    assert.ok(hudPill(h) === undefined && !u6All(h.root).some((e) => e.style.includes("#AD3F0B")), "not a warning");
    await hudSteps(h);
    const t = u6Text(h.root);
    assert.ok(t.includes("0개, 지난 턴이 모두 대화 창 안에 있음"), t);
    assert.ok(t.includes("건너뜀, 고를 기억 없음") && !t.includes("판정 모델 못 함"), t);
  } finally { await h.close(); }
  const un = u6View(false);
  un.turns[0].stages.splice(1, 0, { key: "injected", state: "done", elapsed_ms: 200, count: 3, window_from: "hash_only_unmatched" });
  un.settings.compact = false;
  const h2 = await u6Host({ hud: un });
  try {
    await tick(20);
    await hudSteps(h2);
    assert.ok(u6Text(h2.root).includes("3개, 원문 없이 지문만 와서 창 0턴"), u6Text(h2.root));
  } finally { await h2.close(); }
});
test("turn HUD: narrative support is told — the guide's level and items, the input's result, a failure as a warning; no text is shown", async () => {
  const view = u6View(false);
  view.settings.compact = false;
  view.turns[0].injection.narrative = { level: "strong", guide: "made", kept: 3, dropped: 1, input: "clarify", input_result: "changed", ai_calls: 2, ms: 3100 };
  const h = await u6Host({ hud: view });
  await tick(20);
  await hudSteps(h);
  const t = u6Text(h.root);
  assert.ok(t.includes("서사 지원 3.1초") && t.includes("가이드 강하게, 3개 (근거 없어 뺌 1), 입력 다듬음"), t);
  await h.close();
  const fb = u6View(false);
  fb.settings.compact = false;
  fb.turns[0].injection.narrative = { level: "weak", guide: "ai_failed", input: "blend", input_result: "ai_off", ai_calls: 1, ms: 400 };
  const h2 = await u6Host({ hud: fb });
  await tick(20);
  await hudSteps(h2);
  const t2 = u6Text(h2.root);
  assert.ok(t2.includes("가이드 약하게, AI 실패, 입력 원문 그대로, 출판사 설정 안 됨 (AI 연결 없음)") && t2.includes("서사 지원 0.4초 !"), t2);
  await h2.close();
  // one reason for both: told once
  const one = u6View(false);
  one.settings.compact = false;
  one.turns[0].injection.narrative = { level: "weak", guide: "ai_off", input: "clarify", input_result: "ai_off", ai_calls: 0, ms: 10 };
  const h4 = await u6Host({ hud: one });
  await tick(20);
  await hudSteps(h4);
  const t4 = u6Text(h4.root);
  assert.ok(t4.includes("가이드 약하게, 입력 원문 그대로, 출판사 설정 안 됨 (AI 연결 없음)") && t4.split("출판사 설정 안 됨").length === 2, t4);
  await h4.close();
  const bl = u6View(false);
  bl.settings.compact = false;
  bl.turns[0].injection.narrative = { level: "weak", guide: "made", kept: 1, input: "blend", input_result: "changed", ai_calls: 1, ms: 400 };
  const h3 = await u6Host({ hud: bl });
  await tick(20);
  await hudSteps(h3);
  const t3 = u6Text(h3.root);
  assert.ok(t3.includes("입력에 기억 녹임") && !t3.includes("입력 다듬음"), t3);
  await h3.close();
});
test("turn HUD: an open panel whose elapsed time alone changes rewrites its lines and makes no new elements", async () => {
  const h = await u6Host({ hud: u6View(true) });
  try {
    await hudOpen(h);
    await hudSteps(h); await tick(5);
    const wrap = h.root.children[0];
    assert.ok(u6Text(wrap).includes("1.4초"), u6Text(wrap));
    const made = U6Element.made;
    for (let i = 1; i <= 5; i++) {
      h.state.hud.turns[0].stages[1].elapsed_ms = 1400 + i * 2000;
      await h.fire();
      assert.strictEqual(h.root.children[0], wrap, "the same panel stays");
      assert.ok(u6Text(wrap).includes((1.4 + i * 2).toFixed(1) + "초"), "the new time is shown: " + u6Text(wrap));
    }
    assert.strictEqual(U6Element.made, made, "no element is made for a time change");
    h.state.hud.turns[0].stages[1].state = "done";
    await h.fire();
    assert.notStrictEqual(h.root.children[0], wrap, "a changed state still draws again");
  } finally { await h.close(); }
});
for (const lookup of ["getParent", "tag"]) test("turn HUD: polling an open panel keeps its scroll and puts it back only when the page took it out (" + lookup + ")", async () => {
  const h = await u6Host({ hud: u6View(true) });
  try {
    await hudOpen(h);
    await hudSteps(h); await tick(5);
    const wrap = h.root.children[0], panel = wrap.children[0];
    assert.ok(wrap["x-ac2-hud"], "the root is tagged");
    if (lookup === "tag") { // a host whose getParent fails is asked by the tag
      wrap.getParent = async () => { throw new Error("synthetic: no getParent"); };
      h.root.querySelector = async (s) => u6All(h.root).find((e) => e["x-ac2-hud"] && s === '[x-ac2-hud="' + e["x-ac2-hud"] + '"]') || null;
    }
    panel.scrollTop = 120;
    const appended = h.root.appendCount;
    for (let i = 1; i <= 4; i++) {
      h.state.hud.turns[0].stages[1].elapsed_ms = 1400 + i * 2000;
      await h.fire();
      assert.ok(u6Text(wrap).includes((1.4 + i * 2).toFixed(1) + "초"), "the new time is shown");
      assert.strictEqual(h.root.appendCount, appended, "a mounted HUD is not appended again");
      assert.strictEqual(panel.scrollTop, 120, "the scroll stays");
    }
    await wrap.remove();
    await h.fire();
    assert.strictEqual(h.root.appendCount, appended + 1);
    assert.strictEqual(h.root.children[0], wrap, "taken out by the page: put back");
    await h.fire();
    assert.strictEqual(h.root.appendCount, appended + 1, "and then left alone again");
    assert.deepStrictEqual(h.warnings, []);
  } finally { await h.close(); }
});
test("settings: a late answer of the tab left behind does not land in the tab now shown", async () => {
  const h = await u6Host({ hud: u6View(false) });
  try {
    const fetchNext = h.host.api.nativeFetch;
    let release;
    const gate = new Promise((r) => { release = r; });
    h.host.api.nativeFetch = async (url, init) => { if (url.includes("/v2/runtime")) await gate; return fetchNext(url, init); };
    const opened = h.settings.find((x) => x.id === "ac2-settings").fn();
    await tick(20);
    // UI v3: the home is still waiting for its answer; move to 기억
    assert.strictEqual(uiScreenTitle(h.frame), "홈");
    const other = uiNavShown(h.frame, "기억");
    assert.ok(other);
    await other.click();
    await tick(30);
    release();
    await opened;
    await tick(30);
    const shown = uiText(h.frame);
    assert.strictEqual(uiScreenTitle(h.frame), "기억");
    assert.ok(!shown.includes("최근 활동") && !shown.includes("방금 기억한 것") && !shown.includes("이번 답에 넣은 장면") && !shown.includes("답이 이상했나요?") && !shown.includes("까지 기억했어요") && !shown.includes("아직 넣은 기억이 없어요"),
      "the home's late answer must not show under the screen now shown: " + shown.slice(0, 300));
  } finally { await h.close(); }
});
// failures the HUD did not show
async function u6Send(h, type = "model") {
  const payload = [{ role: "user", content: "synthetic input" }];
  let out = payload;
  for (const fn of h.host.handlers.beforeRequest) out = await fn(out, type);
  await tick(25);
  assert.strictEqual(out, payload, "the request goes on unchanged");
}
test("turn HUD (review 19): a connection failure shows before the chat has a turn", async () => {
  const view = u6View(false); view.turns = [];
  const h = await u6Host({ hud: view, backendUp: false });
  try {
    await u6Send(h);
    assert.ok(u6Text(h.root).includes("기억 없이 보냈어요"), u6Text(h.root));
  } finally { await h.close(); }
});
test("turn HUD (review 19): an auxiliary request passed over by the backend keeps the memory request's failure", async () => {
  const h = await u6Host({ hud: u6View(false) });
  try {
    h.state.backendUp = false; await u6Send(h);
    assert.ok(u6Text(h.root).includes("기억 없이 보냈어요"), u6Text(h.root));
    h.state.backendUp = true; h.state.injectReply = { skipped: "request_type" }; await u6Send(h, "translate");
    assert.ok(u6Text(h.root).includes("기억 없이 보냈어요"), "a skipped auxiliary request clears nothing: " + u6Text(h.root));
  } finally { await h.close(); }
});
test("turn HUD (review 19): another chat's success does not clear this chat's connection failure", async () => {
  const h = await u6Host({ hud: u6View(false) });
  try {
    h.state.backendUp = false; await u6Send(h);
    assert.ok(u6Text(h.root).includes("기억 없이 보냈어요"), u6Text(h.root));
    h.state.rereadChat = { ...h.state.rereadChat, id: "chat-2" };
    h.state.hud = { ...u6View(false), chat: "chat-2" };
    h.state.backendUp = true; await u6Send(h);
    assert.ok(!u6Text(h.root).includes("기억 없이 보냈어요"), "chat 2 reached the backend: " + u6Text(h.root));
    h.state.rereadChat = { ...h.state.rereadChat, id: "chat-1" };
    h.state.hud = u6View(false);
    // back in chat 1 by an auxiliary request the backend passes over
    h.state.injectReply = { skipped: "request_type" }; await u6Send(h, "translate");
    assert.ok(u6Text(h.root).includes("기억 없이 보냈어요"), "chat 1's failure is still told: " + u6Text(h.root));
  } finally { await h.close(); }
});
test("turn HUD (review 19): a failed HUD read is told and read again while a turn was under way", async () => {
  const h = await u6Host({ hud: u6View(true) });
  try {
    const fetchNext = h.host.api.nativeFetch;
    h.host.api.nativeFetch = async (url, init) => url.includes("/v2/runtime?")
      ? { ok: false, status: 500, text: async () => JSON.stringify({ code: "store_failed" }) }
      : fetchNext(url, init);
    await h.fire();
    assert.ok(u6Text(h.root).includes("HUD 상태를 읽지 못함"), u6Text(h.root));
    assert.equal(h.pending().length, 1, "it is read again");
    h.host.api.nativeFetch = fetchNext;
    await h.fire();
    assert.ok(!u6Text(h.root).includes("상태를 읽지 못함"), u6Text(h.root));
  } finally { await h.close(); }
});
test("turn HUD (review 19): an earlier turn's failure outside the latest two is told with its retry", async () => {
  const view = u6View(false);
  view.settings.compact = false;
  view.failures = [{ turn: 1, state: "failed", detail: "provider 503 (응답 본문 제외)", attempt: 4, attempts: 4, next_at: null, retry: true }];
  const h = await u6Host({ hud: view });
  try {
    await tick(20);
    const text = u6Text(h.root);
    assert.ok(text.includes("1턴을 기억 못 했어요") && text.includes("1턴, 4번 중 4번째 실패, 자동 재시도 끝"), text);
    assert.ok(u6All(h.root).some((e) => e.tag === "button" && e.text === "지금 다시"), text);
  } finally { await h.close(); }
});
test("turn HUD (review 19): an auxiliary request's failure is not told as the memory request's", async () => {
  const h = await u6Host({ hud: u6View(false) });
  try {
    h.state.backendUp = false; await u6Send(h, "translate");
    await u6All(h.root).find((e) => e.tag === "button").click(); await tick(10);
    const text = u6Text(h.root);
    assert.ok(text.includes("연결 실패") && text.includes("보조 요청") && !text.includes("이 요청은 기억 없이 보냈어요"), text);
    await u6Send(h); // the memory request fails too: it is told as such
    assert.ok(u6Text(h.root).includes("이 요청은 기억 없이 보냈어요"), u6Text(h.root));
  } finally { await h.close(); }
});
test("turn HUD (review 19): the same failed HUD read again keeps the open panel's elements", async () => {
  const v = u6View(true); v.settings.compact = false;
  const h = await u6Host({ hud: v });
  try {
    const original = h.host.api.nativeFetch;
    h.host.api.nativeFetch = async (url, init) => url.includes("/v2/runtime?") ? { ok: false, status: 500, text: async () => JSON.stringify({ code: "store_failed" }) } : original(url, init);
    await h.fire();
    assert.ok(u6Text(h.root).includes("상태를 읽지 못함"), u6Text(h.root));
    const made = U6Element.made;
    await h.fire(); await h.fire();
    assert.equal(U6Element.made, made, "no element made again");
    assert.equal(h.pending().length, 1);
  } finally { await h.close(); }
});
test("turn HUD (review 19): a retry is told from its first call", async () => {
  const v = u6View(true); Object.assign(v.turns[0], { attempt: 1, attempts: 1, retried: true });
  const h = await u6Host({ hud: v });
  try {
    assert.ok(u6Text(h.root).includes("기억하는 중"), u6Text(h.root));
    await hudOpen(h);
    await hudSteps(h);
    assert.match(u6Text(h.root), /다시 시도 중 1\.4초 … 1번 중 1번째/);
  } finally { await h.close(); }
});

// errors and logs are not hidden; only credential values are.
test("errors: a code without a text of its own shows the backend's code and message; only credential values are masked", () => {
  const a = SRC.indexOf("  function errText(res) {"), b = SRC.indexOf("  function el(tag, attrs", a);
  const m = SRC.indexOf("  function maskCredentials(text, token) {"), n = SRC.indexOf("\n  }", m) + 4;
  assert.ok(a > 0 && b > a && m > 0 && n > m);
  const ctx = vm.createContext({ ERR_TEXT: { known_code: "아는 오류예요." } });
  vm.runInContext(SRC.slice(a, b) + SRC.slice(m, n) + "\nglobalThis.errText = errText; globalThis.maskCredentials = maskCredentials;", ctx);
  assert.strictEqual(ctx.errText({ ok: false, status: 400, code: "known_code", json: { detail: "x" } }), "아는 오류예요.");
  const shown = ctx.errText({ ok: false, status: 400, code: "weird_code", json: { code: "weird_code", detail: "model field is required in task-queue-12345678" } });
  assert.ok(shown.includes("400, weird_code") && shown.includes("model field is required in task-queue-12345678"), shown);
  const keyed = ctx.errText({ ok: false, status: 401, code: "provider_failed", json: { message: "Incorrect API key provided: sk-abcdEFGH12345678." } });
  assert.ok(keyed.includes("Incorrect API key provided: [접속 정보 가림].") && !keyed.includes("abcdEFGH"), keyed);
  assert.strictEqual(ctx.errText({ ok: false, status: 500, kind: "http_error" }), "요청이 실패했어요 (500).");
  assert.strictEqual(ctx.maskCredentials("read disk-usage-report.log and risk-assessment-2026: denied", ""), "read disk-usage-report.log and risk-assessment-2026: denied");
});

// RisuAI's plugin screen (checkPluginUpdate/updatePlugin) reads //@version
// from the first 512 bytes of //@update-url and refuses an update that
// changes //@name: the header must keep both so RisuAI can offer updates.
test("plugin header lets RisuAI offer updates from the public repository", () => {
  const head = SRC.slice(0, 513);
  const url = SRC.match(/^\/\/@update-url\s+(\S+)/m);
  assert.ok(url, "no //@update-url");
  assert.strictEqual(url[1], "https://raw.githubusercontent.com/Flazer31/archive-center-2/main/plugin/archive-center-2.js");
  const version = head.match(/\/\/@version\s+([^\s]+)/);
  assert.ok(version, "//@version is not in the first 512 bytes");
  assert.match(version[1], /^\d+\.\d+\.\d+/);
  assert.match(SRC, /^\/\/@name archive_center_2$/m);
});

// ---- Issue 7: large chats whose raw text the backend cannot save ----

test("Issue 7: up to 1 MiB a request keeps 8 s; larger ones get 20 s + 2 s per MiB (at most 120 s), never the chip poll's 15 s", () => {
  const ctx = vm.createContext(obsGlobals());
  vm.runInContext(OBS_REGION, ctx);
  const MiB = 1 << 20;
  assert.strictEqual(ctx.uploadTimeoutMs(0), 8000);
  assert.strictEqual(ctx.uploadTimeoutMs(MiB), 8000);
  assert.strictEqual(ctx.uploadTimeoutMs(MiB + 1), 24000);
  assert.strictEqual(ctx.uploadTimeoutMs(8 * MiB), 36000);
  assert.strictEqual(ctx.uploadTimeoutMs(17 * MiB), 54000);
  assert.strictEqual(ctx.uploadTimeoutMs(256 * MiB), 120000);
  for (let b = 0; b <= 64 * MiB; b += 397 * 1024) {
    const t = ctx.uploadTimeoutMs(b);
    assert.ok(t !== 15000 && (b <= MiB ? t === 8000 : t >= 20000 && t <= 120000), b + ": " + t);
  }
});

async function assertLargeObservationTimeout(source = SRC) {
  const MiB = 1 << 20;
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "big", message: [{ role: "user", chatId: "u", data: "y".repeat(3 * MiB) }], scriptstate: {} }, requestTimers: [] };
  const h = await loadPlugin(state, source);
  try {
    await h.beforeRequest[0]([], "m");
    await tick(100);
    const inject = state.requestTimers.filter((r) => r.url.endsWith("/memory/inject"));
    assert.strictEqual(inject.length, 1, "expected one /memory/inject request");
    assert.strictEqual(inject[0].timer?.ms, 100000, "/memory/inject timeout");
    const large = state.requestTimers.filter((r) => r.url.endsWith("/observe") && r.bytes > MiB);
    assert.ok(large.length > 0, "no multi-MB /observe request sent");
    for (const request of large) {
      const expected = Math.min(120000, 20000 + 2000 * Math.ceil(request.bytes / MiB));
      assert.strictEqual(request.timer?.ms, expected, "/observe timeout for multi-MB request");
      assert.ok(request.timer.cleared, "/observe timeout not cleared after completion");
    }
  } finally {
    await state.unload();
  }
}

test("Issue 7: a multi-MB observation request is sent with the longer request time", async () => {
  await assertLargeObservationTimeout();
});

for (const timeout of [8000, 15000]) {
  test(`Issue 7 mutation: /observe timeout ${timeout} is rejected independently of /memory/inject`, async () => {
    const mutated = SRC.replace("timeoutMs: uploadTimeoutMs(bytes),", `timeoutMs: ${timeout},`);
    assert.notStrictEqual(mutated, SRC, "mutation target missing");
    await assert.rejects(assertLargeObservationTimeout(mutated), {
      code: "ERR_ASSERTION", message: /^\/observe timeout for multi-MB request/,
      actual: timeout, expected: 28000,
    });
  });
}

test("Issue 7: /observe failing again and again waits 10 s, 20 s, 40 s, then 60 s; a sent batch starts again from 10 s", async () => {
  const fail = { code: "store_write_failed", message: "Error 1153 (08S01): Got a packet bigger than 'max_allowed_packet' bytes", packet_too_large: true };
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), longTimers: [], observeFail: fail };
  const h = await loadPlugin(state);
  await tick(50); // the load observation fails once
  for (let i = 0; i < 4; i++) { state.longTimers.shift()(); await tick(50); }
  assert.deepStrictEqual(state.longTimerMs, [10000, 20000, 40000, 60000, 60000]);
  // the backend saves again: the waiting events go and the count is reset
  state.observeFail = null;
  state.longTimers.shift()();
  await tick(50);
  assert.deepStrictEqual(savedOutbox(state.storeData).queue, [], "events left unsent");
  state.observeFail = fail;
  await h.input[0]("after");
  await tick(50);
  assert.strictEqual(state.longTimerMs.at(-1), 10000, "the wait did not start again: " + JSON.stringify(state.longTimerMs));
  state.observeFail = null;
  await state.unload();
});

test("Issue 7: the status tab tells a failing raw observation save, with the max_allowed_packet remedy, and sends now on request", async () => {
  const base = { chip: "done", version: "fixture", chat: "A",
    generation: { critic: {}, chat: { given_up: 0 }, waiting_chats: 0, retry_waiting_chats: 0, given_up_turns: 0, made: 0, failures: 0 },
    embedding: { state: "idle", waiting_vectors: 0, backlog_chats: 0 }, activity: [] };
  const healthy = uiSim([["/v2/runtime", OK(base)], ["/v2/settings/hud", OK({ enabled: false })]]);
  await healthy.ctx.statusTab(healthy.body);
  assert.ok(!uiText(healthy.body).includes("원문 관찰 저장"), uiText(healthy.body));
  // the backend's own failure (its /status observation)
  const s = uiSim([["/v2/runtime", OK({ ...base, observation: { failing: true, consecutive_failures: 5, write_failures: 5, last_error: "Error 1153 (08S01): Got a packet bigger than 'max_allowed_packet' bytes", last_error_at: "2026-12-13T10:27:39Z", packet_too_large: true, db_max_allowed_packet: 16777216 } })], ["/v2/settings/hud", OK({ enabled: false })]]);
  await s.ctx.statusTab(s.body);
  const t = uiText(s.body);
  assert.ok(t.includes("원문 관찰 저장이 반복해서 실패하고 있어요 (5회)") && t.includes("Got a packet bigger than 'max_allowed_packet' bytes"), t);
  assert.ok(t.includes("max_allowed_packet을 256M 이상으로") && t.includes("AC2를 최신 버전으로 다시 시작"), t);
  assert.ok(!s.btn("지금 다시 보내기"), "nothing waits on this device");
  uiNoNull(s.body);
  // this device's own sending failing (an older backend without the field)
  const d = uiSim([["/v2/runtime", OK(base)], ["/v2/settings/hud", OK({ enabled: false })]]);
  Object.assign(d.ctx, { observeFailCount: 3, observeLastError: "timeout, Error: timeout", observeFailBytes: (8 << 20) + 5 });
  d.ctx.queue.push({ hook: "load" });
  await d.ctx.statusTab(d.body);
  const dt = uiText(d.body);
  assert.ok(dt.includes("(3회)") && dt.includes("마지막 오류: timeout") && dt.includes("max_allowed_packet"), dt);
  uiNoNull(d.body);
  // statusTab's own read is "/v2/runtime?chat_id=..."; maintenanceBox's bare "/v2/runtime" is not counted
  const asked = d.calls.filter((c) => c.path.startsWith("/v2/runtime?")).length;
  assert.strictEqual(asked, 1, "statusTab read its status once");
  await d.btn("지금 다시 보내기").listeners.click();
  assert.strictEqual(d.ctx.flushed.length, 1, "not sent now");
  assert.strictEqual(d.calls.filter((c) => c.path.startsWith("/v2/runtime?")).length, asked + 1, "the tab was not read again");
});

test("Issue 7: cold start tells a raw chat that is not saved or still on its way, never that there is nothing to make", async () => {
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
  const text = (e) => (typeof e === "string" ? e : (e.textContent || "") + e.children.map(text).join(""));
  const failing = { observation_failing: true, observation_failures: 5, observation_error: "Error 1153: Got a packet bigger than 'max_allowed_packet' bytes", observation_packet_too_large: true };
  let previewExtra = {}, reply = { turns: [] }, snap = null;
  const posts = [];
  const ctx = vm.createContext({ ...obsGlobals(), document: { createElement: (t) => new E(t), body: new E("body") }, refreshChip() {},
    setTimeout: (fn, ms) => ({ fn, ms }), clearTimeout: (h) => { if (h) h.cleared = true; },
    bridge: async (u, i) => {
      if (i.method === "GET" && u.startsWith("/v2/chats/backfill/preview?")) return { ok: true, json: { preview: { total_turns: 0, turns: [] }, ...previewExtra } };
      if (i.method === "GET") return { ok: true, json: { total: 0 } };
      posts.push({ u, body: JSON.parse(i.body), timeoutMs: i.timeoutMs });
      return { ok: true, json: reply };
    } });
  ctx.__snap = async () => snap;
  vm.runInContext(OBS_REGION + SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  // The chat chip")) + "\ncoldSnapshot = __snap; this.run = coldStart;", ctx);
  // the preview: the backend cannot save this chat's raw text
  previewExtra = failing;
  const box = ctx.run("chat-1", "큰 채팅");
  await tick(5);
  assert.ok(text(box).includes("채팅 원문을 백엔드에 저장하지 못하고 있어요 (5회 실패)") && text(box).includes("max_allowed_packet을 256M 이상으로"), text(box));
  const btn = (label) => all(box).find((e) => e.tag === "button" && text(e) === label);
  const msg = () => all(box).find((e) => e.role === "status" && / ac2-(ok|err)$/.test(e.className) && !e.hidden);
  const start = async () => { btn("콜드 스타트 실행").listeners.click(); await btn("실행").listeners.click(); await tick(5); };
  // Start: the backend answers no turns while its raw saving fails
  snap = { contract: "observation.v1", events: [{ hook: "load" }] };
  reply = { turns: [], ...failing };
  await start();
  assert.ok(text(msg()).includes("채팅 원문을 백엔드에 저장하지 못해 콜드 스타트를 시작할 수 없어요") && text(msg()).includes("Got a packet bigger") && /ac2-err/.test(msg().className), text(msg()));
  assert.ok(!text(msg()).includes("만들 지난 턴이 없어요"));
  assert.strictEqual(posts.at(-1).timeoutMs, 8000, "a small snapshot keeps the usual request time");
  // the snapshot too large to go along is still on its way in the outbox
  previewExtra = {};
  snap = null;
  reply = { turns: [] };
  // another chat's snapshot or another event waiting is not this chat's raw chat
  ctx.queue.push({ hook: "load", stored_chat: { chat_id: "chat-2" } }, { hook: "input" });
  await start();
  assert.ok(text(msg()).includes("만들 지난 턴이 없어요") && !text(msg()).includes("보내는 중"), text(msg()));
  ctx.queue.push({ hook: "load", stored_chat: { chat_id: "chat-1" } });
  // the backend still holds an older version of this chat and would start
  // paid turns on it: nothing is asked while the snapshot waits (B2)
  reply = { turns: [1, 2, 3] };
  const postsBefore = posts.length;
  await start();
  assert.strictEqual(posts.length, postsBefore, "POST /memory/backfill was sent while this chat's snapshot waits in the outbox");
  assert.ok(text(msg()).includes("큰 채팅 원문을 백엔드로 보내는 중이에요") && /ac2-err/.test(msg().className) && !text(msg()).includes("기억을 만들기 시작했어요"), text(msg()));
  // Issue 7: the load sent, only a beforeRequest (event_chat) or an
  // output (reread_chat) snapshot of this chat still waits: Start is held too
  const loadEv = ctx.queue.pop();
  for (const ev of [{ hook: "beforeRequest", event_chat: { chat_id: "chat-1" } }, { hook: "output", event_chat: { chat_id: "chat-1" }, reread_chat: { chat_id: "chat-1" } }, { hook: "output", reread_chat: { chat_id: "chat-1" } }]) {
    ctx.queue.push(ev);
    assert.strictEqual(ctx.outboxPendingForChat("chat-1"), true, ev.hook);
    await start();
    assert.strictEqual(posts.length, postsBefore, "POST /memory/backfill was sent while a " + ev.hook + " snapshot of this chat waits");
    assert.ok(text(msg()).includes("큰 채팅 원문을 백엔드로 보내는 중이에요"), text(msg()));
    ctx.queue.pop();
  }
  assert.strictEqual(ctx.outboxPendingForChat("chat-1"), false);
  ctx.queue.push(loadEv);
  // this device's own sending failing (an older backend): told as not saved, still nothing asked
  Object.assign(ctx, { observeFailCount: 2, observeLastError: "timeout", observeFailBytes: (8 << 20) + 1 });
  await start();
  assert.strictEqual(posts.length, postsBefore, "POST /memory/backfill was sent while this chat's snapshot fails to send");
  assert.ok(text(msg()).includes("저장하지 못해 콜드 스타트를 시작할 수 없어요. (timeout)") && text(msg()).includes("max_allowed_packet"), text(msg()));
  // texts asked again (resend_text): a resent snapshot that waits in the outbox stops it too
  Object.assign(ctx, { observeFailCount: 0, observeLastError: "", observeFailBytes: 0 });
  ctx.queue.length = 0;
  let snaps = 0;
  ctx.__snap = async () => {
    if (++snaps === 1) return { contract: "observation.v1", events: [{ hook: "load" }] };
    ctx.queue.push({ hook: "load", stored_chat: { chat_id: "chat-1" } });
    return null;
  };
  vm.runInContext("coldSnapshot = __snap;", ctx);
  reply = { resend_text: true, turns: [] };
  const postsResend = posts.length;
  await start();
  assert.strictEqual(posts.length, postsResend + 1, "only the first ask went out");
  assert.ok(text(msg()).includes("큰 채팅 원문을 백엔드로 보내는 중이에요"), text(msg()));
  // Issue 7: texts asked again but the chat cannot be read again and
  // nothing waits in the outbox: no second ask without the texts (observation: null)
  ctx.queue.length = 0;
  snaps = 0;
  ctx.__snap = async () => (++snaps === 1 ? { contract: "observation.v1", events: [{ hook: "load" }] } : null);
  vm.runInContext("coldSnapshot = __snap;", ctx);
  reply = { resend_text: true, turns: [] };
  const postsB1 = posts.length;
  await start();
  assert.strictEqual(snaps, 2, "the chat was read again");
  assert.deepStrictEqual(posts.slice(postsB1).map((p) => p.u), ["/v2/chats/backfill"], "a second /memory/backfill went out without the texts");
  assert.ok(posts.slice(postsB1).every((p) => p.body.observation !== null), "observation: null was sent");
  assert.ok(text(msg()).includes("채팅 원문을 다시 읽지 못해 콜드 스타트를 시작할 수 없어요") && /ac2-err/.test(msg().className), text(msg()));
  assert.ok(!text(msg()).includes("만들 지난 턴이 없어요") && !/ac2-ok/.test(msg().className), text(msg()));
  // Issue 7: the texts went again and the backend still asks for them:
  // told as an error, never as nothing to make
  snaps = 0;
  ctx.__snap = async () => { snaps++; return { contract: "observation.v1", events: [{ hook: "load" }] }; };
  vm.runInContext("coldSnapshot = __snap;", ctx);
  const postsB2 = posts.length;
  await start();
  assert.strictEqual(snaps, 2, "the chat was read again");
  assert.strictEqual(posts.length, postsB2 + 2, "the texts went once more");
  assert.ok(posts.at(-1).body.observation && posts.at(-1).body.observation.contract === "observation.v1", "the second ask carried the texts");
  assert.ok(text(msg()).includes("재전송을 계속 요청") && /ac2-err/.test(msg().className), text(msg()));
  assert.ok(!text(msg()).includes("만들 지난 턴이 없어요") && !/ac2-ok/.test(msg().className), text(msg()));
  ctx.__snap = async () => snap;
  vm.runInContext("coldSnapshot = __snap;", ctx);
  reply = { turns: [] };
  // nothing failing and nothing waiting: as before
  Object.assign(ctx, { observeFailCount: 0, observeLastError: "", observeFailBytes: 0 });
  ctx.queue.length = 0;
  snap = { contract: "observation.v1", events: [{ hook: "load" }] };
  await start();
  assert.ok(text(msg()).includes("만들 지난 턴이 없어요") && /ac2-ok/.test(msg().className), text(msg()));
});

test("Issue 7: a cold start snapshot over 8 MiB is queued once; pressing Start again sends the queued one instead of another copy", async () => {
  const queue = [];
  const flushed = [];
  let seq = 0;
  const cur = { id: "chat-1", text: "small" };
  const ctx = vm.createContext({ queue, BATCH_BYTES: 8 << 20, BATCH_EVENTS: 200, CONTRACT: "observation.v1", PLUGIN_VERSION: "test", flushing: false, retryTimer: null,
    utf8Bytes: (s) => Buffer.byteLength(s, "utf8"), flush: async () => { flushed.push(1); }, lastSent: new Map([["chat-1", new Map([["chat-1|c:a", {}]])]]),
    coords: async () => ({ character_index: 0, chat_index: 0 }), api: { getChatFromIndex: async () => cur }, captureText: async () => true,
    // a text the backend acknowledged goes as its fingerprint, as chatText does
    snapshotFromChat: async (c) => ({ chat_id: c.id, rows: [{ data: ctx.lastSent.get(c.id)?.get(c.id + "|c:a")?.raw === c.text ? { h: "hash", len: c.text.length } : { text: c.text } }] }),
    eventId: (e) => e.boot_id + ":" + e.seq, bootOf: () => ({}),
    record: async (hook, extra) => { const ev = { boot_id: "b", seq: ++seq, hook, ...extra }; queue.push(ev); return ev; } });
  vm.runInContext(SRC.slice(SRC.indexOf("  async function coldSnapshot(chat, again) {"), SRC.indexOf("  // 1.7 라: what Start")) +
    SRC.slice(SRC.indexOf("  function eventSnapshotsForChat(e, chat) {"), SRC.indexOf("  // whether a raw snapshot of this chat")) +
    SRC.slice(SRC.indexOf("  function unsentThrough(ev) {"), SRC.indexOf("  // The anchor marker")) + "\nthis.snap = coldSnapshot;", ctx);
  // a small chat goes along each time, as before
  const small = await ctx.snap("chat-1", false);
  assert.ok(small && small.events.length === 1);
  queue.length = 0;
  // a chat over 8 MiB: queued, not carried
  cur.text = "y".repeat(9 << 20);
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 1);
  // Start again: no second copy; the queued one is sent
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 1, "a duplicate multi-MB snapshot was queued");
  assert.strictEqual(flushed.length, 1);
  // while a retry waits, it is left to the retry
  ctx.retryTimer = { captured: true };
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 1);
  assert.strictEqual(flushed.length, 1);
  // another chat is not held by this one's snapshot
  cur.id = "chat-2"; cur.text = "other";
  await ctx.snap("chat-2", false);
  assert.strictEqual(queue.length, 2);
  // the same content with again (resend_text): still no duplicate
  cur.id = "chat-1"; cur.text = "y".repeat(9 << 20);
  ctx.retryTimer = null;
  assert.strictEqual(await ctx.snap("chat-1", true), null);
  assert.strictEqual(queue.length, 2, "again=true queued a duplicate of an identical snapshot");
  assert.ok(!ctx.lastSent.get("chat-1").has("chat-1|c:a"));
  // the chat edited (A → B, both over 8 MiB): B is queued after A, never dropped
  const A = queue[0];
  cur.text = "z".repeat(9 << 20);
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 3, "the edited chat B was dropped while A waits");
  assert.strictEqual(queue[0], A);
  assert.strictEqual(queue[2].stored_chat.rows[0].data.text, cur.text);
  // B pressed again: the newest (B) is the same, no copy
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 3);
  // B again with again=true: identical full text, no duplicate
  assert.strictEqual(await ctx.snap("chat-1", true), null);
  assert.strictEqual(queue.length, 3);
  // a hash-only queued snapshot differs from the full text again=true sends: the full text is queued
  queue.length = 0;
  ctx.lastSent.get("chat-1").set("chat-1|c:a", { raw: cur.text });
  await ctx.snap("chat-1", false); // fingerprint only (small, carried)
  assert.strictEqual(queue.length, 1);
  queue[0].pad = "p".repeat(9 << 20); // as if too large
  ctx.lastSent.get("chat-1").set("chat-1|c:a", { raw: cur.text });
  assert.strictEqual(await ctx.snap("chat-1", true), null);
  assert.strictEqual(queue.length, 2, "the full-text snapshot asked again was not queued");
  assert.strictEqual(queue[1].stored_chat.rows[0].data.text, cur.text);
  // Issue 7: [load(A), beforeRequest(B)] waiting, the chat reverted to A:
  // A is compared with the newest (B), not the older load, and queued after B
  queue.length = 0;
  ctx.lastSent.clear();
  ctx.retryTimer = null;
  const textA = "a".repeat(9 << 20), textB = "b".repeat(9 << 20);
  queue.push({ boot_id: "b", seq: ++seq, hook: "load", stored_chat: { chat_id: "chat-1", rows: [{ data: { text: textA } }] } },
    { boot_id: "b", seq: ++seq, hook: "beforeRequest", event_chat: { chat_id: "chat-1", rows: [{ data: { text: textB } }] } });
  cur.text = textA;
  const flushes = flushed.length;
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 3, "the reverted chat A was not queued after B");
  assert.strictEqual(queue[2].hook, "load");
  assert.strictEqual(queue[2].stored_chat.rows[0].data.text, textA, "B would overwrite the reverted A on the backend");
  // A pressed again: the newest is now A itself, no copy
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 3);
  assert.strictEqual(flushed.length, flushes + 1);
  // the newest waiting snapshot is an output's reread_chat equal to the chat: reused
  queue.length = 0;
  queue.push({ boot_id: "b", seq: ++seq, hook: "output", event_chat: { chat_id: "chat-1", rows: [{ data: { text: textB } }] }, reread_chat: { chat_id: "chat-1", rows: [{ data: { text: textA } }] } });
  assert.strictEqual(await ctx.snap("chat-1", false), null);
  assert.strictEqual(queue.length, 1, "an identical output snapshot was copied again");
  // the same newest snapshot but small enough to go along: recorded and carried
  queue.length = 0;
  cur.text = "small-a";
  queue.push({ boot_id: "b", seq: ++seq, hook: "beforeRequest", event_chat: { chat_id: "chat-1", rows: [{ data: { text: "small-a" } }] } });
  await ctx.snap("chat-1", false);
  assert.strictEqual(queue.length, 2);
});

test("Issue 7: a raw chat write failure is told with the backend's message and, for a too large packet, the remedy", () => {
  const ctx = vm.createContext({});
  vm.runInContext(SRC.slice(SRC.indexOf("  const ERR_TEXT"), SRC.indexOf("  function el(tag, attrs")) +
    SRC.slice(SRC.indexOf("  function maskCredentials(text, token) {"), SRC.indexOf("  async function collectDiagnosticReport")) + "\nthis.errText = errText;", ctx);
  const big = ctx.errText({ ok: false, status: 500, kind: "http_error", code: "store_write_failed", json: { code: "store_write_failed", message: "Error 1153: Got a packet bigger than 'max_allowed_packet' bytes", packet_too_large: true } });
  assert.ok(big.startsWith("채팅 원문을 DB에 저장하지 못했어요.") && big.includes("Got a packet bigger") && big.includes("256M"), big);
  const apply = ctx.errText({ ok: false, status: 500, kind: "http_error", code: "apply_failed", json: { code: "apply_failed", message: "bad row", packet_too_large: false } });
  assert.strictEqual(apply, "채팅 원문을 반영하지 못했어요. bad row");
});

// ---- 2.0 Wave 2C-2: host adapter counterexamples (M-17, M-18, M-19, M-33, M-34, M-46, M-104) ----

const evId = (e) => e.boot_id + ":" + e.seq;

test("2.0 M-18/M-33: two offline tabs of one browser keep their own outboxes; a reload hands both off once, in order, naming its boot", async () => {
  const storeData = {}, local = {}; // one browser: one device id, one plugin storage
  const rows = [{ role: "user", chatId: "u", data: "question" }, { role: "char", chatId: "a", generationInfo: { generationId: "g" }, data: "answer" }];
  const tab = () => ({ storeData, local, calls: [], longTimers: [], backendUp: false, rereadChat: { id: "tabs", message: rows, scriptstate: {} } });
  const a = tab(), b = tab();
  const ha = await loadPlugin(a);
  const hb = await loadPlugin(b);
  await ha.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: a.rereadChat });
  await hb.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 1, chat: b.rereadChat });
  await ha.input[0]("from tab A");
  await hb.input[0]("from tab B");
  await tick(30);
  const base = "ac2_outbox_v1:" + local.ac2_device_id;
  const saved = savedOutbox(storeData, base).queue;
  const outputs = saved.filter((e) => e.hook === "output");
  assert.strictEqual(new Set(outputs.map((e) => e.boot_id)).size, 2, "one tab's completed output was overwritten by the other tab");
  for (const text of ["from tab A", "from tab B"]) assert.ok(saved.some((e) => e.hook === "input" && e.content.text === text), text + " lost");
  // a reload without unload (crash or hard reload) takes over both tabs' outboxes
  const c = { ...tab(), backendUp: true };
  const hc = await loadPlugin(c);
  await hc.input[0]("from the reload");
  await tick(300);
  const batches = c.calls.filter((x) => x.url.endsWith("/observe")).map((x) => x.body);
  const sent = batches.flatMap((x) => x.events);
  const ids = sent.map(evId);
  assert.strictEqual(new Set(ids).size, ids.length, "an event was handed off twice");
  for (const o of outputs) assert.ok(ids.includes(evId(o)), "a tab's output was not handed off");
  for (const text of ["from tab A", "from tab B"]) assert.ok(sent.some((e) => e.hook === "input" && e.content.text === text), text + " not handed off");
  for (const boot of new Set(sent.map((e) => e.boot_id))) {
    const seqs = sent.filter((e) => e.boot_id === boot).map((e) => e.seq);
    assert.deepStrictEqual(seqs, [...seqs].sort((x, y) => x - y), "a tab's events out of order");
  }
  // M-33: a batch with another boot's events names the active boot; its own events alone do not
  const own = sent.find((e) => e.hook === "input" && e.content.text === "from the reload").boot_id;
  assert.ok(batches.some((x) => x.events.some((e) => e.boot_id !== own)));
  for (const x of batches) assert.strictEqual(x.active_boot_id, x.events.some((e) => e.boot_id !== own) ? own : undefined);
  assert.deepStrictEqual(savedOutbox(storeData, base).queue, [], "handed-off events stayed after acknowledgement");
  await c.unload();
});

test("2.0 M-19: a database outage keeps every unacknowledged event; observation_ack removes what the request carried; recovery drains the rest", async () => {
  const state = { storeData: {}, calls: [], longTimers: [], backendUp: true, rereadChat: chat([{ role: "user", chatId: "u1", data: "now" }]),
    observeFail: { status: "error", code: "store_write_failed", detail: "database down" } };
  const h = await loadPlugin(state);
  const left = () => savedOutbox(state.storeData).queue.map(evId);
  state.injectReply = { block: "", observation_ack: false, current_observation_ack: false };
  await h.beforeRequest[0]([{ role: "user", content: "now" }], "model");
  await tick(20);
  const carried = state.injects.at(-1).observation.events.map(evId);
  assert.ok(carried.length >= 2, "the unsent load events go along");
  assert.ok(carried.every((id) => left().includes(id)), "an event the backend did not store left the outbox");
  // the memory request's own write succeeded: exactly what it carried is acknowledged
  state.injectReply = { block: "", observation_ack: true };
  await h.beforeRequest[0]([{ role: "user", content: "now" }], "model");
  await tick(20);
  const acked = state.injects.at(-1).observation.events.map(evId);
  assert.ok(acked.length > carried.length);
  assert.ok(acked.every((id) => !left().includes(id)), "an acknowledged event stayed");
  // still down for /observe: a later event waits, then goes once the database is back
  await h.afterRequest[0]("reply", "model");
  await tick(20);
  const waiting = left();
  assert.strictEqual(waiting.length, 1);
  state.observeFail = null;
  for (const fire of state.longTimers.splice(0)) fire();
  await tick(50);
  assert.deepStrictEqual(left(), [], "the outbox did not drain after recovery");
  assert.ok(state.calls.some((c) => c.url.endsWith("/observe") && c.body.events.some((e) => evId(e) === waiting[0])));
  await state.unload();
});

test("2.0 M-34: past the 200-event batch limit the current event and the host's own row still reach the backend; the unbundled backlog stays unacknowledged", async () => {
  const rows = [{ role: "user", chatId: "u1", data: "A" }, { role: "char", chatId: "c1", data: "reply" }, { role: "user", chatId: "u2", data: "B" }];
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: rows, scriptstate: {} }, gate: new Promise(() => {}) };
  const h = await loadPlugin(state); // /observe never answers: nothing is acknowledged there
  for (let i = 0; i < 250; i++) await h.input[0]("backlog-" + i);
  state.injects = [];
  state.injectReply = { block: "", observation_ack: true, current_observation_ack: true };
  await h.beforeRequest[0]([{ role: "user", content: "A" }, { role: "assistant", content: "reply" }, { role: "user", content: "B" }, { role: "user", content: "[a preset part after the input]" }], "model");
  const ask = state.injects[0];
  assert.strictEqual(ask.current_input, "B", "the host's row of this turn, not the preset part");
  assert.ok(ask.current_observation && ask.current_observation.events.length === 1 && ask.current_observation.events[0].hook === "beforeRequest", "the current event did not go");
  const backlog = ask.observation.events;
  assert.ok(backlog.length > 0 && backlog.length <= 200, "backlog size " + backlog.length);
  assert.ok(!backlog.some((e) => e.hook === "beforeRequest"));
  for (let i = 1; i < backlog.length; i++) assert.ok(backlog[i].seq > backlog[i - 1].seq, "backlog out of plugin order");
  assert.ok(Buffer.byteLength(JSON.stringify(ask.observation)) <= 8 << 20);
  await tick(20);
  const queue = savedOutbox(state.storeData).queue;
  const left = queue.map(evId);
  for (const e of [...backlog, ...ask.current_observation.events]) assert.ok(!left.includes(evId(e)), "an acknowledged event stayed");
  assert.ok(queue.some((e) => e.hook === "input" && e.content.text === "backlog-249"), "the unbundled backlog was dropped as if applied");
  state.gate = null;
  await state.unload();
});

test("2.0 M-17: a handed-back request's own improvement is put back before a new plan; the span places it; reuse and retries add none; user edits stay", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([{ role: "user", chatId: "u1", data: "ask and ask" }]) };
  const h = await loadPlugin(state);
  const note = { role: "system", content: "note: ask PUBLIC_M1 is quoted here" };
  const contents = (msgs) => msgs.map((m) => m.content);
  state.injectReply = { block: "", input_rewrite: { from: "ask", to: "ask PUBLIC_M1", span: { message_index: 1, start_utf16: 0, end_utf16: 3, tag: "rw:span" } } };
  const out = await h.beforeRequest[0]([note, { role: "user", content: "ask and ask" }], "model");
  assert.deepStrictEqual(contents(out), [note.content, "ask PUBLIC_M1 and ask"], "the span names the first ask, not the last");
  // unchanged retries: a replay (reuse) and the same improvement again leave it once
  for (const reply of [{ block: "", reuse: true }, { block: "", input_rewrite: { from: "ask", to: "ask PUBLIC_M1" } }]) {
    state.injectReply = reply;
    const again = await h.beforeRequest[0](out.map((m) => ({ ...m })), "model");
    assert.deepStrictEqual(contents(again), [note.content, "ask PUBLIC_M1 and ask"], "a retry changed the improved input");
  }
  const ask = state.injects.at(-1);
  const tag = ask.handed_back.find((t) => t.startsWith("rw:"));
  assert.ok(tag, "the improvement's fingerprint goes back");
  assert.strictEqual(ask.payload[1].text, "ask PUBLIC_M1 and ask");
  assert.strictEqual(ask.restored_payload[1].text, "ask and ask", "the backend plans from the text before the improvement");
  assert.deepStrictEqual(ask.restored_payload[0], ask.payload[0]);
  state.injectReply = { block: "", reuse: true, restore_input_rewrites: [tag] };
  assert.deepStrictEqual(contents(await h.beforeRequest[0](out.map((m) => ({ ...m })), "model")), [note.content, "ask PUBLIC_M1 and ask"], "a replay took the improvement out");
  // a secret edit: the backend asks for the improvement back and sends none
  state.injectReply = { block: "", restore_input_rewrites: [tag] };
  const restored = await h.beforeRequest[0](out.map((m) => ({ ...m })), "model");
  assert.strictEqual(state.injects.at(-1).current_input, "ask and ask");
  assert.deepStrictEqual(contents(restored), [note.content, "ask and ask"], "PUBLIC_M1 stayed in the user input");
  assert.strictEqual(restored.filter((m) => m.role === "user" && m.content.includes("PUBLIC_M1")).length, 0);
  state.injectReply = { block: "" };
  await h.beforeRequest[0](restored, "model");
  assert.ok(!state.injects.at(-1).handed_back.some((t) => t.startsWith("rw:")), "a put-back improvement is still told as held");
  // a user's own edit of an improved input is never put back
  state.injectReply = { block: "", input_rewrite: { from: "ask and ask", to: "ask and ask PUBLIC_M2" } };
  const second = await h.beforeRequest[0]([note, { role: "user", content: "ask and ask" }], "model");
  assert.strictEqual(second[1].content, "ask and ask PUBLIC_M2");
  state.injectReply = { block: "", restore_input_rewrites: [tag] };
  const edited = await h.beforeRequest[0]([note, { role: "user", content: "ask and ask PUBLIC_M2, my edit" }], "model");
  assert.deepStrictEqual(contents(edited), [note.content, "ask and ask PUBLIC_M2, my edit"]);
  assert.ok(!state.injects.at(-1).handed_back.some((t) => t.startsWith("rw:")) && !("restored_payload" in state.injects.at(-1)));
  await state.unload();
});

test("2.0 M-46: relay roles unread while offline are read once a request reaches the backend again; known roles stay; one poll; none after unload", async () => {
  let online = false, skew = 0;
  const realNow = Date.now.bind(Date);
  class Clock extends Date { static now() { return realNow() + skew; } }
  let roles = { critic: true, preprocess: null, decision: false, narrative: false };
  const reads = [], settingsReads = [], polls = [];
  const h = await u6Host({ hud: u6View(false), Date: Clock,
    hostMethods: { runLLMModel() { assert.fail("no job was offered"); } },
    route: (url, init) => {
      if (!online) throw new Error("connect refused");
      if (url.pathname === "/v2/settings") { reads.push(roles); return httpReply({ ...settingsFixture(), relay: { roles } }); }
      if (url.pathname.startsWith("/v2/settings/")) settingsReads.push(url.pathname);
      if (url.pathname === "/host-relay/poll") {
        polls.push(init.signal);
        return new Promise((resolve, reject) => init.signal.addEventListener("abort", () => reject(new Error("aborted")), { once: true }));
      }
    } });
  const settle = async () => { for (let i = 0; i < 20; i++) await afterTasks(); };
  const request = () => h.host.handlers.beforeRequest[0]([{ role: "user", content: "hi" }], "model");
  await settle();
  assert.strictEqual(reads.length, 0);
  assert.strictEqual(polls.length, 0, "no role known, no poll");
  // the backend is back: a normal memory request reaches it and the roles are read
  online = true;
  await request();
  await settle();
  assert.strictEqual(reads.length, 1, "unknown roles were not read on reconnect");
  assert.deepStrictEqual(settingsReads, [], "the per-tab settings were read beside /host-relay/roles");
  assert.strictEqual(polls.length, 1);
  // a role still null is not read on every answer (at most every 30 s)
  await request();
  await settle();
  assert.strictEqual(reads.length, 1, "roles read on every answer");
  // later: critic unread now (null) keeps its known true; no second poll
  roles = { critic: null, preprocess: false, decision: false, narrative: null };
  skew += 31000;
  await request();
  await settle();
  assert.strictEqual(reads.length, 2);
  assert.ok(!polls[0].aborted, "a known role was wiped by an unread one");
  assert.strictEqual(polls.length, 1, "a second poll was started");
  // unloaded: no read and no poll after it
  await h.close();
  assert.ok(polls[0].aborted);
  skew += 31000;
  await request();
  await settle();
  assert.strictEqual(reads.length, 2, "roles read after unload");
  assert.strictEqual(polls.length, 1, "a poll restarted after unload");
});

test("2.0 M-104: request types are told as the backend reads them; a non-string type stays auxiliary on the wire", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([{ role: "user", chatId: "u1", data: "hi" }]), gate: new Promise(() => {}) };
  const h = await loadPlugin(state);
  // ingest.MainRequestType on the JSON the backend receives
  const goMain = (raw) => raw === undefined || raw === null || raw === "" || raw === "model";
  const cases = [[undefined, true], [null, true], ["", true], ["model", true], ["translate", false], ["otherAx", false],
    [NaN, false], [Infinity, false], [0, false], [false, false], [() => "model", false], [{}, false], [["model"], false]];
  for (const [type, main] of cases) {
    state.injects = [];
    await h.beforeRequest[0]([{ role: "user", content: "hi" }], type);
    const ask = state.injects[0];
    const label = String(typeof type === "function" ? "function" : JSON.stringify(type) ?? type);
    assert.strictEqual(goMain(ask.type), main, "memory request type " + label);
    assert.strictEqual(goMain(ask.observation.events.at(-1).type), main, "observed request type " + label);
  }
  state.gate = null;
  await state.unload();
});

// ---- 2.0 D6: observation size, exact text indexing, and outbox accounting ----

const D6_REMOVED = ["generation_info", "generation_info_values", "prompt_info", "other_user",
  "fm_index", "binded_persona", "is_streaming", "modules", "chat_keys", "message_count", "gl_global_variables",
  "character_index_error", "host_time_ms", "parser_reads"];
const d6Print = (text) => ({ len: text.length, h: memoryBlock(text).match(/\| ([0-9a-f]{16})\]/)[1] });
const d6Bytes = (value) => Buffer.byteLength(JSON.stringify(value), "utf8");

test("2.0 D6: normal observation keeps the Go fields and char parser, with smaller JSON and two fewer RPCs", async (t) => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: [], scriptstate: {} }, parserCalls: [] };
  const h = await loadPlugin(state);
  try {
    const rows = Array.from({ length: 20 }, (_, i) => ({
      role: i % 2 ? "char" : "user", chatId: "row-" + i, data: i % 2 ? "Lina opened the door." : "What happened?",
      time: 1790000000000 + i, disabled: i === 2 ? "allBefore" : false, isComment: false, name: i % 2 ? "Lina" : "Tester",
      saying: "speaker", otherUser: false,
      ...(i % 2 ? { generationInfo: { generationId: "gen-" + i, model: "test-model", inputTokens: 3200, outputTokens: 120 },
        promptInfo: { model: "test-model", inputTokens: 3200, outputTokens: 120, maxContext: 8192, temperature: 0.8 } } : {}),
    }));
    const hostChat = { ...chat(rows), name: "Door scene", lastDate: 1790000000019, fmIndex: 0, bindedPersona: "persona-id",
      isStreaming: false, modules: ["module-id"], GLGlobalVariables: { toggle_lang: "en" } };
    hostChat.scriptstate.date = "2026-12-21";
    state.rereadChat = hostChat;
    state.parserCalls.length = 0;
    await h.beforeRequest[0]([{ role: "user", content: "What happened?" }], "model");
    const event = state.injects.at(-1).observation.events.find((e) => e.hook === "beforeRequest");
    const snapshot = event.stored_chat;
    assert.deepStrictEqual(state.parserCalls, ["{{char}}"]);
    for (const key of D6_REMOVED) assert.ok(!JSON.stringify(event).includes('"' + key + '":'), key);
    assert.deepStrictEqual(event.coords, { character_index: 0, chat_index: 0 });
    assert.strictEqual(snapshot.char_name, "Lina");
    assert.strictEqual(snapshot.chat_id, hostChat.id);
    assert.strictEqual(snapshot.name, hostChat.name);
    assert.strictEqual(snapshot.last_date, hostChat.lastDate);
    assert.deepStrictEqual(snapshot.rows, rows.map((r, i) => ({ i, role: r.role, chat_id: r.chatId, time: r.time,
      disabled: r.disabled, is_comment: r.isComment, name: r.name, saying: r.saying, generation_id: r.generationInfo?.generationId ?? null,
      data: { ...d6Print(r.data), text: r.data } })));
    for (const [key, raw] of Object.entries(hostChat.scriptstate)) assert.deepStrictEqual(snapshot.scriptstate[key], {
      type: "string", ...(key.startsWith("$__yumi_tr.") ? { translation_record: true } : {}), ...d6Print(raw), text: raw });

    // Reconstruct the exact old fields from the same host inputs. The normal
    // event had no character_index_error, so it contributes zero bytes here.
    const legacySnapshot = { ...snapshot, fm_index: hostChat.fmIndex, binded_persona: hostChat.bindedPersona, is_streaming: hostChat.isStreaming,
      modules: hostChat.modules, chat_keys: Object.keys(hostChat), message_count: rows.length,
      gl_global_variables: { toggle_lang: d6Print("en") }, rows: snapshot.rows.map((r, i) => ({ ...r,
        other_user: rows[i].otherUser, generation_info: rows[i].generationInfo ? Object.keys(rows[i].generationInfo) : null,
        generation_info_values: rows[i].generationInfo ? d6Print(JSON.stringify(rows[i].generationInfo)) : null,
        prompt_info: rows[i].promptInfo ?? null })) };
    const legacyEvent = { ...event, host_time_ms: 1790000000000, stored_chat: legacySnapshot,
      parser_reads: { "{{user}}": { ...d6Print("Tester"), text: "Tester" }, "{{getglobalvar::toggle_lang}}": { ...d6Print(""), text: "" } } };
    const reduction = (before, after) => (100 * (d6Bytes(before) - d6Bytes(after)) / d6Bytes(before)).toFixed(2);
    t.diagnostic(`stored_chat UTF-8: ${d6Bytes(legacySnapshot)} -> ${d6Bytes(snapshot)} bytes (${reduction(legacySnapshot, snapshot)}% reduction)`);
    t.diagnostic(`beforeRequest UTF-8: ${d6Bytes(legacyEvent)} -> ${d6Bytes(event)} bytes (${reduction(legacyEvent, event)}% reduction); parseRisuChat: 3 -> ${state.parserCalls.length}`);
    assert.ok(d6Bytes(snapshot) < d6Bytes(legacySnapshot));
    assert.ok(d6Bytes(event) < d6Bytes(legacyEvent));
    await tick(20);
    state.parserCalls.length = 0;
    await h.beforeRequest[0]([{ role: "user", content: "What happened?" }], "model");
    const warm = state.injects.at(-1).observation.events.find((e) => e.hook === "beforeRequest");
    assert.deepStrictEqual(state.parserCalls, ["{{char}}"]);
    assert.deepStrictEqual(warm.stored_chat.rows.map((r) => r.data), rows.map((r) => d6Print(r.data)));
    for (const v of Object.values(warm.stored_chat.scriptstate)) assert.strictEqual(v.text, undefined);
    const legacyWarm = { ...legacyEvent, ...warm, stored_chat: { ...legacySnapshot, ...warm.stored_chat,
      rows: legacySnapshot.rows.map((r, i) => ({ ...r, data: warm.stored_chat.rows[i].data })) } };
    t.diagnostic(`acknowledged stored_chat UTF-8: ${d6Bytes(legacyWarm.stored_chat)} -> ${d6Bytes(warm.stored_chat)} bytes (${reduction(legacyWarm.stored_chat, warm.stored_chat)}% reduction)`);
    t.diagnostic(`acknowledged beforeRequest UTF-8: ${d6Bytes(legacyWarm)} -> ${d6Bytes(warm)} bytes (${reduction(legacyWarm, warm)}% reduction)`);
    assert.ok(d6Bytes(warm) < d6Bytes(legacyWarm));
    // Even when the character coordinate cannot be read, the removed error
    // field is absent and the independent chat coordinate remains.
    state.rejectCharacterIndex = true;
    await h.input[0]("coordinate failure");
    await tick(20);
    const input = sentEvents(state).find((e) => e.hook === "input");
    assert.deepStrictEqual(input.coords, { chat_index: 0 });
  } finally { await state.unload(); }
});

test("2.0 D6: the same row key can carry distinct raw strings in both snapshots", async () => {
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "chat-1", message: [], scriptstate: {} } };
  const h = await loadPlugin(state);
  try {
    const row = (data) => ({ role: "char", chatId: "same", data, generationInfo: { generationId: "g" } });
    const original = chat([row("alpha"), row("beta"), row("alpha"), row("\ud800")]);
    state.rereadChat = chat([row("beta"), row("alpha"), row("gamma"), row("\ud801")]);
    await h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 3, chat: original });
    await tick(30);
    const event = sentEvents(state).find((e) => e.hook === "output");
    assert.deepStrictEqual(event.event_chat.rows.map((r) => r.data.text), ["alpha", "beta", undefined, "\ufffd"]);
    assert.deepStrictEqual(event.reread_chat.rows.map((r) => r.data.text), [undefined, undefined, "gamma", "\ufffd"]);
    assert.strictEqual(event.event_chat.rows[3].data.h, event.reread_chat.rows[3].data.h, "same fingerprint, different raw strings must both be carried");
    for (const snap of [event.event_chat, event.reread_chat]) assert.deepStrictEqual(snap.rows.map((r) => [r.i, r.chat_id, r.generation_id]), [[0, "same", "g"], [1, "same", "g"], [2, "same", "g"], [3, "same", "g"]]);
    assert.strictEqual(event.reread_chat.scriptstate["$__yumi_tr.ab"].text, undefined);
    assert.strictEqual(event.reread_chat.scriptstate["$__yumi_tr.ab"].h, event.event_chat.scriptstate["$__yumi_tr.ab"].h);
  } finally { await state.unload(); }
});

// Expose the private counter only in the simulator, immediately after restore
// as well as for later lifecycle transitions. All mutations use real plugin functions.
const D6_PROBE_SRC = SRC.replace("  await restoreOutbox();", `  await restoreOutbox();
  api.d6Probe({ state: () => ({ queue, queueBytes, dropped, attempted: [...attempted] }), record, acknowledge, currentChat, coldSnapshot });`);

test("2.0 D6: outbox accounting matches UTF-8 recomputation on restore, push, eviction, ACK and quarantine", async () => {
  const old = { boot_id: "old", seq: 1, hook: "output", host_time_ms: 1790000000000,
    event_chat: { chat_id: "old-chat", message_count: 1, rows: [{ i: 0, role: "char", generation_id: "g", data: { ...d6Print("old text"), text: "old text" } }] } };
  const poison = { boot_id: "old", seq: 2, hook: "input", content: { text: "poison" } };
  const state = { storeData: { ac2_outbox_v1: { queue: [old, poison], attempted: [evId(old)], dropped: 0 },
    "ac2_outbox_v1@tabs": ["other"], "ac2_outbox_v1@other": { queue: [old], dropped: 0 } },
    calls: [], longTimers: [], backendUp: false, rereadChat: chat([]) };
  let probe;
  const check = (label) => {
    const q = probe.state();
    assert.strictEqual(q.queueBytes, q.queue.reduce((n, e) => n + d6Bytes(e), 0), label);
    return q;
  };
  state.d6Probe = (p) => {
    probe = p;
    const q = check("restore including deduplication");
    assert.deepStrictEqual(JSON.parse(JSON.stringify(q.queue)), [old, poison]);
  };
  await loadPlugin(state, D6_PROBE_SRC);
  try {
    check("after load and failed observe");
    // Hold the next request in flight so later unsent events can be evicted.
    let release;
    state.gate = new Promise((r) => { release = r; });
    const output = await probe.record("output", { content: "keep this output" });
    const big = "한".repeat(3 << 20); // 9 MiB UTF-8 per event
    const first = await probe.record("input", { content: big });
    check("first push");
    const second = await probe.record("input", { content: big });
    check("second push");
    const newest = await probe.record("input", { content: big });
    const evicted = check("24 MiB eviction");
    const ids = evicted.queue.map(evId);
    assert.ok(!ids.includes(evId(first)), "oldest unsent large event evicted");
    for (const e of [old, poison, output, second, newest]) assert.ok(ids.includes(evId(e)), `retained ${evId(e)}`);
    assert.ok(evicted.queueBytes <= 24 << 20);
    // Simulate the memory request's DB ACK, including a repeated ACK and an
    // ID that is no longer in the queue. A concurrent observe may ACK again.
    probe.acknowledge(new Set([evId(second), evId(newest)]), false);
    check("ACK removal");
    probe.acknowledge(new Set([evId(second), evId(first)]), false);
    check("overlapping ACK");
    state.backendUp = true;
    state.observeReject = (b) => {
      check("each observe request after isolation or quarantine");
      return b.events.some((e) => evId(e) === evId(poison)) ? { status: 400, code: "bad_request", detail: "invalid json" } : null;
    };
    state.gate = null;
    release();
    await tick(150);
    const final = check("invalid JSON isolation and quarantine, successful ACK");
    assert.strictEqual(final.queue.length, 0);
    assert.strictEqual(final.queueBytes, 0);
    assert.ok(state.calls.some((b) => b.url.endsWith("/observe") && b.body.events.length === 1 && evId(b.body.events[0]) === evId(poison)));
    assert.ok(sentEvents(state).some((e) => JSON.stringify(e) === JSON.stringify(old)), "legacy observation replayed verbatim");
  } finally { await state.unload(); }
});

test("2.0 D6: oversized single-event quarantine also decrements the exact byte total", async () => {
  const oversized = { boot_id: "old", seq: 1, hook: "input", content: "한".repeat(1000) };
  let probe;
  const state = { storeData: { ac2_outbox_v1: { queue: [oversized], dropped: 0 } }, calls: [], backendUp: true,
    rereadChat: chat([]), eventLimit: 1024, d6Probe: (p) => { probe = p; assert.strictEqual(p.state().queueBytes, d6Bytes(oversized)); } };
  await loadPlugin(state, D6_PROBE_SRC);
  try {
    await tick(50);
    assert.ok(!probe.state().queue.some((e) => evId(e) === evId(oversized)));
    assert.strictEqual(probe.state().queueBytes, probe.state().queue.reduce((n, e) => n + d6Bytes(e), 0));
    assert.ok(!sentEvents(state).some((e) => evId(e) === evId(oversized)));
  } finally { await state.unload(); }
});

test("2.0 D6: a queued pre-optimization cold snapshot remains replayable and deduplicates on Start", async () => {
  const raw = "x".repeat(9 << 20);
  const hostChat = { id: "old-chat", name: "Old chat", message: [{ role: "user", chatId: "u", data: raw }], scriptstate: {} };
  const prior = { boot_id: "prior", seq: 1, hook: "load", host_time_ms: 1790000000000, reason: "cold_start", stored_chat: {
    chat_id: hostChat.id, name: hostChat.name, char_name: "Lina", fm_index: null, binded_persona: null, is_streaming: null,
    last_date: null, modules: null, chat_keys: Object.keys(hostChat), message_count: 1, rows: [{ i: 0, role: "user", chat_id: "u",
      time: null, disabled: null, is_comment: null, name: null, saying: null, other_user: null, generation_info: null, generation_id: null,
      generation_info_values: null, prompt_info: null, data: { ...d6Print(raw), text: raw } }], scriptstate: {}, gl_global_variables: {} } };
  let probe;
  const state = { storeData: { ac2_outbox_v1: { queue: [prior], dropped: 0, attempted: [evId(prior)] } }, calls: [], backendUp: false,
    longTimers: [], rereadChat: chat([]), d6Probe: (p) => { probe = p; } };
  await loadPlugin(state, D6_PROBE_SRC);
  try {
    state.rereadChat = hostChat;
    const before = probe.state().queue.map(evId);
    assert.strictEqual(await probe.coldSnapshot(hostChat.id, false), null, "the old oversized observation waits for upload");
    assert.deepStrictEqual(Array.from(probe.state().queue, evId), Array.from(before), "Start must not enqueue a duplicate legacy snapshot");
    assert.strictEqual(JSON.stringify(probe.state().queue.find((e) => evId(e) === evId(prior))), JSON.stringify(prior));
  } finally { await state.unload(); }
});

test("2.0 D6: overlapping currentChat reads coalesce, with immediate chat and character switch accuracy", async () => {
  let probe;
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: chat([]), d6Probe: (p) => { probe = p; } };
  await loadPlugin(state, D6_PROBE_SRC);
  try {
    const open = () => probe.currentChat();
    const reads = [];
    let release;
    const a = { id: "A", name: "Chat A" }, b = { id: "B", name: "Chat B" };
    state.readChat = (characterIndex, chatIndex) => {
      reads.push([characterIndex, chatIndex]);
      return chatIndex === 0 && characterIndex === 0 ? new Promise((r) => { release = r; }) : Promise.resolve(b);
    };
    const first = open(), second = open(), third = open();
    await tick();
    assert.deepStrictEqual(reads, [[0, 0]], "concurrent reads share one full chat RPC");
    state.chatIndex = 1;
    assert.strictEqual((await open()).id, "B", "switch must not wait for or return A's old read");
    release(a);
    for (const result of await Promise.all([first, second, third])) assert.strictEqual(result.id, "B");
    state.charIndex = 1;
    state.chatIndex = 0;
    state.readChat = async () => ({ id: "C", name: "Chat C" });
    assert.strictEqual((await open()).id, "C");
    state.readChat = async () => ({ id: "D", name: "Chat D" });
    assert.strictEqual((await open()).id, "D", "replacement in the same coordinate must be read fresh");
    let finishOld;
    state.readChat = () => new Promise((r) => { finishOld = r; });
    const pendingOld = open();
    await tick();
    state.readChat = async () => ({ id: "E", name: "Chat E" });
    assert.strictEqual((await open()).id, "E", "a new lookup at the same coordinates must not join a delayed old lookup");
    finishOld({ id: "D", name: "Chat D" });
    await pendingOld;
  } finally { await state.unload(); }
});

test("2.0 M-116: a delayed model save never replaces another screen or a newer draft", async () => {
  const models = { critic: { provider: "openai", model: "original", retries: 3 }, embedding: { provider: "", model: "" },
    providers: [{ id: "openai", label: "OpenAI" }], embed_providers: [] };
  let finish;
  const s = uiSim([
    ["/v2/settings/models", (b) => b ? new Promise((resolve) => { finish = () => {
      models.critic = { ...b.critic }; resolve(OK(models));
    }; }) : OK(JSON.parse(JSON.stringify(models)))],
    ["/v2/models/presets", OK({ presets: [], vault: [] })],
    ["/v2/settings/prompt", OK({ content: "critic prompt" })],
    ["/v2/settings/narrative", OK({ level: "", levels: [], input: "", inputs: [], ai: {}, providers: [] })],
    ["/v2/settings/publisher-prompt", OK({ content: "publisher prompt" })],
    ["/v2/recovery", OK({ status: "not_configured", message: "update screen" })],
  ]);
  s.ctx.setTab("models");
  await s.ctx.openSettings();
  const root = s.ctx.document.body;
  const model = () => uiAll(root).find((e) => e.id === "ac2-model");
  const tab = async (label) => { await uiNavButton(root, label).click(); await tick(5); };
  const save = () => s.btn("평론가/임베딩 저장", root).click();
  // UI v3: 설정 > AI 모델 (the models), 설정 > 연결 (another part), by the menu's own buttons
  assert.strictEqual(uiScreenTitle(root), "AI 모델");
  model().value = "first save";
  const pending = save();
  await tab("연결");
  assert.ok(uiScreenTitle(root) === "연결" && uiText(root).includes("연결 구조도") && !model(), uiText(root));
  await tab("AI 모델");
  const newer = model();
  newer.value = "new draft";
  await newer.listeners.input();
  const reads = s.calls.filter((c) => c.path === "/v2/settings" && c.method === "GET").length;
  finish(); await pending;
  assert.strictEqual(model(), newer);
  assert.strictEqual(model().value, "new draft");
  assert.strictEqual(uiNavShown(root, "AI 모델").getAttribute("aria-current"), "page");
  assert.strictEqual(uiScreenTitle(root), "AI 모델");
  assert.strictEqual(s.calls.filter((c) => c.path === "/v2/settings" && c.method === "GET").length, reads, "a detached save does not start a redraw");
  const samePane = save();
  await tick(0);
  newer.value = "even newer draft"; await newer.listeners.input();
  finish(); await samePane;
  assert.strictEqual(model(), newer);
  assert.strictEqual(model().value, "even newer draft");
  const leaving = save();
  await tab("연결");
  const screen = uiAll(root).find((e) => e.className === "ac2-body").children[0];
  finish(); await leaving;
  assert.strictEqual(uiAll(root).find((e) => e.className === "ac2-body").children[0], screen);
  assert.ok(uiText(screen).includes("연결 구조도") && uiScreenTitle(root) === "연결" && !model(), uiText(screen));
  // Budget fields that were edited while the initial read waited survive,
  // while the other controls still pick up their saved values.
  const budget = await u5Screen();
  const release = budget.hold("/v2/settings/memory");
  const loading = budget.budget();
  budget.f("ac2-mem").value = "1234";
  release(); await loading;
  assert.strictEqual(budget.f("ac2-mem").value, "1234");
  assert.strictEqual(budget.f("ac2-sec").value, "4000");
  assert.strictEqual(budget.f("ac2-placement").value, "auto");
});

test("2.0 M-117: single and bulk deletion and turn remake do not skip the next memory", async () => {
  for (const mode of ["single", "bulk", "remake", "last-memory", "bulk-multiple", "racing-page"]) {
    let rows = Array.from({ length: mode === "bulk-multiple" ? 135 : 45 }, (_, i) => ({ id: "M" + (i + 1), turn: i + 1, kind: "fact", body: "record-" + (i + 1) + "-end" }));
    let releasePage;
    const offsets = [];
    const s = uiSim([
      ["/v2/memories", (_b, path) => {
        const q = new URL("http://x" + path).searchParams, offset = Number(q.get("offset")), limit = Number(q.get("limit"));
        offsets.push(offset);
        const result = OK({ total: rows.length, memories: rows.slice(offset, offset + Math.min(limit, 100)) });
        if (mode === "racing-page" && offsets.length === 2) return new Promise((resolve) => { releasePage = () => resolve(result); });
        return result;
      }],
      ["/v2/memories/delete", (b) => {
        const ids = b.ids || [b.id]; rows = rows.filter((m) => !ids.includes(m.id));
        return OK({ remade: mode === "last-memory" ? [1] : [] });
      }],
      ["/v2/chats/turns", OK({ total: 1, turns: [{ turn: 1, user: "input", reply: "reply", state: "made", memories: 1 }] })],
      ["/v2/memories/turn/remake", () => { rows = rows.slice(1); return OK({ status: "ok" }); }],
    ]);
    s.ctx.setSub("list"); await s.ctx.memoriesTab(s.body);
    assert.strictEqual(s.items().length, 30);
    if (mode === "bulk" || mode === "bulk-multiple") {
      await s.btn("여러 개 고르기").click(); await tick();
      if (mode === "bulk-multiple") for (let i = 0; i < 3; i++) await s.btn("더 불러오기").click();
      for (const row of s.items().slice(0, 3)) {
        const pick = uiAll(row).find((e) => e.type === "checkbox");
        pick.checked = true; pick.listeners.change();
      }
      await s.btn("고른 기억 3개 지우기").click();
      await s.btn("삭제", s.confirm()).click();
    } else if (mode === "remake") {
      await s.btn("대화 원문").click(); await tick();
      await s.btn("이 턴 다시 만들기").click();
      await s.btn("다시 만들기", s.confirm()).click();
      await s.btn("기억 목록").click(); await tick();
    } else {
      const pending = mode === "racing-page" ? s.btn("더 불러오기").click() : null;
      await s.btn("삭제", s.items()[0]).click();
      await s.btn("삭제", s.confirm()).click();
      if (pending) { releasePage(); await pending; }
    }
    await s.btn("더 불러오기").click();
    assert.strictEqual(offsets.at(-1), mode === "bulk" ? 27 : mode === "bulk-multiple" ? 117 : mode === "remake" ? 30 : 29, mode);
    const displayed = s.items().map(uiText).join("\n");
    assert.ok(displayed.includes("record-31-end"), mode + ": item 31 is present");
    for (const m of rows) assert.ok(displayed.includes(m.body), mode + ": missing " + m.id);
  }
});

test("2.0 M-118: simultaneous copy dialogs have independent trailing consent labels", async () => {
  const chats = { chats: ["A", "B", "C"].map((chat_id) => ({ chat_id, chat_name: chat_id, turns: 1, memories: { total: 1, fact: 1, event: 0, view: 0 }, names: 0 })), total: 3 };
  const s = uiSim([["/v2/chats", OK(chats)], ["/v2/chats/attach", OK({ chats: [] })], COLD_IDLE,
    ["/v2/chats/copy", (b) => OK({ copied_turns: 1, copied_memories: 1, pending_trailing: [{ chat_id: b.from, turn_id: 1 }] })]],
    { id: "C", open: "C", isOpen: true, name: "C" });
  await s.ctx.chatsTab(s.body, () => {});
  const copy = "지금 채팅으로 복사";
  // UI v3: one chat's card is shown at a time. The two dialogs are opened one
  // after the other (the first leaves the page with its card, its nodes are
  // kept here); the label of each must still be bound to its own checkbox.
  const card = (name) => uiChatRows(s).find((r) => uiText(uiAll(r).find((e) => e.tag === "b")) === name).click();
  await card("C");
  assert.ok(!s.btn(copy), "the open chat is not copied into itself");
  const dialogs = [];
  for (const name of ["A", "B"]) {
    await card(name);
    await s.btn(copy).click();
    assert.strictEqual(uiAll(s.body).filter((e) => e.className.includes("ac2-confirm")).length, 1);
    dialogs.push(s.confirm());
  }
  assert.strictEqual(dialogs.length, 2);
  assert.notStrictEqual(dialogs[0], dialogs[1]);
  const checks = dialogs.map((d) => uiAll(d).find((e) => e.type === "checkbox"));
  const labels = dialogs.map((d) => uiAll(d).find((e) => e.tag === "label"));
  assert.notStrictEqual(checks[0].id, checks[1].id);
  labels.forEach((label, i) => assert.strictEqual(label.htmlFor, checks[i].id));
  await labels[1].click();
  assert.deepStrictEqual(checks.map((c) => c.checked), [false, true]);
  await s.btn(copy, dialogs[1]).click();
  const second = s.posts("/v2/chats/copy")[1].from;
  assert.deepStrictEqual(s.posts("/v2/chats/copy").at(-1), { from: second, to: "C", confirm_trailing: true });
});

test("2.0 M-119: rapid HUD switches serialize combined drafts even if the first write fails", async () => {
  for (const failFirst of [false, true]) {
    let server = { enabled: true, compact: true };
    const pending = [];
    const s = uiSim([["/v2/settings/hud", (b) => b ? new Promise((resolve) => {
      pending.push((fail) => {
        if (!fail) server = { ...b };
        resolve(fail ? { ok: false, code: "store_failed" } : OK({ ...server }));
      });
    }) : OK({ ...server })], ["/v2/runtime", OK({ embedding: { waiting_vectors: 0 } })]]);
    s.body.append(s.ctx.maintenanceBox()); await tick();
    const sw = (id) => uiAll(s.body).find((e) => e.id === id);
    const enabled = sw("ac2-hud-on"), compact = sw("ac2-hud-compact");
    const first = enabled.click(), second = compact.click();
    await tick();
    // The second response cannot overtake the first: its HTTP request has
    // not started, although both optimistic switches already show the draft.
    assert.strictEqual(pending.length, 1);
    assert.deepStrictEqual([enabled["aria-checked"], compact["aria-checked"]], ["false", "false"]);
    pending[0](failFirst); await first; await tick();
    assert.strictEqual(pending.length, 2);
    assert.deepStrictEqual(s.posts("/v2/settings/hud"), [{ enabled: false, compact: true }, { enabled: false, compact: false }]);
    assert.deepStrictEqual([enabled["aria-checked"], compact["aria-checked"]], ["false", "false"]);
    pending[1](false); await second;
    assert.deepStrictEqual(server, { enabled: false, compact: false });
    assert.deepStrictEqual([enabled["aria-checked"], compact["aria-checked"]], ["false", "false"]);
    assert.match(uiText(s.body), /저장했어요/);
  }
});

test("2.0 M-120: saving another person preserves both checkboxes and other body drafts", async () => {
  const spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: false };
  const intensity = { cramps: 1, premenstrual: 1, nausea: 2, pregnancy_discomfort: 0, recovery_speed: 2 };
  const view = { cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, people: ["N1", "N2"].map((who) => ({
    who, name: who, spec: { ...spec }, intensity: { ...intensity }, state: { lines: [] }, facts: [] })) };
  const s = uiSim([["/v2/body", () => OK(JSON.parse(JSON.stringify(view)))], ["/v2/body/person", (b) => {
    const person = view.people.find((p) => p.who === b.who);
    Object.assign(person, { spec: b.spec, intensity: b.intensity, traits: b.traits });
    return OK({ status: "ok" });
  }], ["/v2/body/record", OK({ id: 1 })]]);
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick();
  const person = (who) => s.items().find((row) => uiText(row).startsWith(who));
  const field = (who, label) => uiAll(person(who)).find((e) => e["aria-label"] === label);
  const edit = (label, value, event) => {
    const input = field("N1", label);
    if (input.type === "checkbox") input.checked = value; else input.value = value;
    input.listeners[event]();
  };
  edit("임신 가능", false, "change"); edit("주기 사용", true, "change");
  edit("주기(일)", "35", "input"); edit("생리통", "3", "change");
  edit("회복 속도", "1", "change"); edit("가임력", "subfertile", "change");
  edit("작중 날", " Day 27 ", "input"); edit("기록할 일", "recovery_ended", "change");
  await uiBodyChip(s.body, "N2").click();
  const other = field("N2", "주기(일)"); other.value = "30"; other.listeners.input();
  await s.btn("설정 저장", person("N2")).click(); await tick(5);
  assert.strictEqual(s.posts("/v2/body/person")[0].who, "N2");
  await uiBodyChip(s.body, "N1").click();
  assert.strictEqual(field("N1", "임신 가능").checked, false);
  assert.strictEqual(field("N1", "주기 사용").checked, true);
  assert.strictEqual(field("N1", "주기(일)").value, "35");
  assert.strictEqual(field("N1", "생리통").value, "3");
  assert.strictEqual(field("N1", "회복 속도").value, "1");
  assert.strictEqual(field("N1", "가임력").value, "subfertile");
  assert.strictEqual(field("N1", "작중 날").value, " Day 27 ");
  assert.strictEqual(field("N1", "기록할 일").value, "recovery_ended");
  await s.btn("설정 저장", person("N1")).click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/person").at(-1).spec, { ...spec, can_conceive: false, cycle_enabled: true, cycle_days: 35 });
  assert.strictEqual(s.posts("/v2/body/person").at(-1).intensity.cramps, 3);
  assert.strictEqual(s.posts("/v2/body/person").at(-1).intensity.recovery_speed, 1);
  assert.strictEqual(s.posts("/v2/body/person").at(-1).traits.fertility, "subfertile");
  assert.strictEqual(field("N1", "작중 날").value, " Day 27 ");
  assert.strictEqual(field("N1", "기록할 일").value, "recovery_ended");
  await uiBodyChip(s.body, "N2").click();
  const otherDay = field("N2", "작중 날"); otherDay.value = "Day 28"; otherDay.listeners.input();
  await s.btn("기록", person("N2")).click(); await tick(5);
  await uiBodyChip(s.body, "N1").click();
  assert.strictEqual(field("N1", "작중 날").value, " Day 27 ");
  assert.strictEqual(field("N1", "기록할 일").value, "recovery_ended");
  await s.btn("기록", person("N1")).click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/record").at(-1), { chat_id: "A", who: "N1", kind: "recovery_ended", day: "Day 27" });
  assert.strictEqual(field("N1", "작중 날").value, "");
});

test("2.0 M-121: marker metadata and capture-on original message transmission are both explained", async () => {
  const s = await u5Screen();
  await s.budget();
  const rendered = s.text(s.body);
  assert.match(rendered, /마커 확인 자체는 메시지별 마커 유무만 알려요/);
  assert.match(rendered, /원문 수집\(capture\)이 켜져 있으면.*메시지 원문도.*백엔드로 보내요/);
  assert.match(rendered, /해시 전용 모드에서는 길이와 해시 등 메타데이터/);
  assert.doesNotMatch(rendered, /프롬프트 원문은 보내지 않고|원문은 절대 보내지 않습니다/);
});

test("2.0 W3B-2b: models and preprocessing load a single Go settings snapshot", async () => {
  const models = await u5Screen();
  await models.models();
  assert.deepStrictEqual(models.calls.filter((c) => c.method === "GET").map((c) => c.url), ["/v2/settings"]);
  assert.ok(models.f("ac2-model") && models.f("ac2-emodel") && models.f("ac2-guide-chars") && models.f("ac2-prompt") && models.f("ac2-pub-prompt"));
  assert.equal(models.f("ac2-input-mode").getAttribute("data-rewrite-position"), "input_rewrite.span.message_index");
  const prep = await u5Screen();
  await prep.prep();
  assert.deepStrictEqual(prep.calls.filter((c) => c.method === "GET").map((c) => c.url), ["/v2/settings"]);
  assert.ok(prep.f("ac2-prep-ai-model") && prep.f("ac2-dec-model"));
});

test("2.0 W3B-2b: a new Go transport and TTL defaults appear and save without a JS change", async () => {
  const ui = await u5Screen();
  Object.assign(ui.policyOverrides, { transport_modes: ["text", "custom_stream_pdf"], ttl_guard_default_seconds: 42,
    ttl_guard: { min_seconds: 0, default_window_when_enabled_seconds: 777, default_enabled: false } });
  await ui.budget();
  assert.deepStrictEqual(ui.calls.filter((c) => c.method === "GET").map((c) => c.url), ["/v2/settings", "/v2/runtime"], "the settings once, then what the last request took of each ceiling");
  assert.deepStrictEqual(ui.f("ac2-transport").children.map((o) => o.value), ["text", "custom_stream_pdf"]);
  assert.equal(ui.f("ac2-ttl-window").value, "777");
  assert.equal(ui.f("ac2-ttl-guard").value, "42");
  ui.f("ac2-transport").value = "custom_stream_pdf";
  await ui.click("저장");
  assert.equal(ui.posts.at(-1).body.transport_mode, "custom_stream_pdf");
});

test("2.0 W3B-2b: model roles, capabilities, presets and concurrency follow Go policy", async () => {
  const models = { critic: { provider: "invented", model: "m", key_set: false, key_last4: "WRONG" },
    embedding: { provider: "invented", model: "e", key_set: false }, providers: [{ id: "invented", label: "Invented" }], embed_providers: [], request_concurrency: "backend_queue" };
  const snapshot = settingsFixture({ models, presets: { presets: [{ id: "p", name: "P", provider: "invented", model: "m" }], vault: [] } },
    { tier_support: { invented: "new_wire" }, claude_cache_modes: ["", "backend_cache"], concurrency_modes: ["backend_queue"], preset_targets: { invented: ["decision"] } });
  const critic = snapshot.role_list.find((r) => r.id === "critic");
  Object.assign(critic, { has_key: true, key_last4: "9876", capabilities: { reasoning_choices: ["", "backend_reason"], reasoning_value: "backend_reason", claude_cache_supported: true } });
  const ui = await u5Screen({ "/v2/settings": () => OK(snapshot) });
  await ui.models();
  assert.deepStrictEqual(ui.calls.map((c) => c.url), ["/v2/settings"]);
  assert.deepStrictEqual(ui.f("ac2-reason").children.map((o) => o.value), ["", "backend_reason"]);
  assert.equal(ui.f("ac2-reason").value, "backend_reason");
  assert.deepStrictEqual(ui.f("ac2-claude-cache").children.map((o) => o.value), ["", "backend_cache"]);
  assert.ok(uiShown(ui.f("ac2-claude-cache")) && uiShown(ui.f("ac2-tier")));
  assert.deepStrictEqual(ui.f("ac2-concurrency").children.map((o) => o.value), ["backend_queue"]);
  assert.match(ui.text(ui.body), /저장된 키 끝 4자리 9876/);
  assert.doesNotMatch(ui.text(ui.body), /WRONG/);
  const targets = ui.all(ui.f("ac2-presets")).filter((e) => e.tag === "button").map(ui.text);
  assert.ok(targets.includes("판정"));
  assert.ok(!targets.includes("평론가") && !targets.includes("전처리") && !targets.includes("출판사"));
});

test("2.0 W3B-2b: relay discovery makes one settings GET", async (t) => {
  const requested = [];
  const h = await u6Host({ hud: u6View(false), hostMethods: { runLLMModel() { assert.fail("no relay jobs"); } },
    route: (url, init) => {
      if (init.method === "GET" && (url.pathname.includes("settings") || url.pathname.includes("host-relay"))) requested.push(url.pathname);
      if (url.pathname === "/v2/settings") return httpReply(settingsFixture());
    } });
  t.after(h.close);
  assert.deepStrictEqual(requested, ["/v2/settings"]);
});

test("2.0 W3B-2b: one runtime timer drives the status chip and HUD", async (t) => {
  const timing = { total_ms: 1500, residual_ms: 0, stages: ["observation", "retrieval", "preprocessing", "narrative", "delivery"].map((key) => ({ key, elapsed_ms: 300 })) };
  const requests = [];
  const h = await u6Host({ hud: u6View(true), runtimeStatus: { chip: "generating" }, runtimeTiming: timing,
    runtimeMemory: { combined_working_set_bytes: 104857600, processes: [{ role: "ac2", working_set_bytes: 20971520 }, { role: "mariadbd", working_set_bytes: 83886080 }] },
    route: (url, init) => { if (init.method === "GET") requests.push(url.pathname); } });
  t.after(h.close);
  assert.deepStrictEqual(h.asks.map((url) => new URL(url).pathname), ["/v2/runtime"]);
  assert.strictEqual(h.state.buttons.at(-1).name, "Archive Center 2 기억 만드는 중");
  assert.doesNotMatch(h.state.buttons.at(-1).name, /\(|RAM|MiB/);
  assert.match(u6Text(h.root), /기억하는 중/);
  assert.deepStrictEqual(h.timers.filter((x) => !x.cleared && [2000, 15000].includes(x.ms)).map((x) => x.ms), [2000]);
  await hudOpen(h);
  await hudSteps(h);
  for (const label of ["관찰", "고르기", "전처리", "서사", "주입"]) assert.match(u6Text(h.root), new RegExp(label + " 300ms"));
  assert.doesNotMatch(u6Text(h.root), /서사 가이드 ?300ms/);
  h.state.runtimeStatus.chip = "done";
  h.state.hud = u6View(false);
  await h.fire();
  assert.deepStrictEqual(h.asks.map((url) => new URL(url).pathname), ["/v2/runtime", "/v2/runtime"]);
  assert.deepStrictEqual(requests.filter((path) => ["/status", "/hud", "/v2/runtime"].includes(path)), ["/v2/runtime", "/v2/runtime"]);
  assert.match(h.state.buttons.at(-1).name, /기억 정리 완료/);
  assert.match(u6Text(h.root), /기억 정리 완료/);
  assert.equal(h.timers.filter((x) => !x.cleared && [2000, 15000].includes(x.ms)).length, 0);
});

test("2.0 W3B-2b: the HUD five-stage strip shows 10s or longer in seconds and shorter times in ms", async (t) => {
  const ms = { observation: 52, retrieval: 9999, preprocessing: 3496, narrative: 18926, delivery: null };
  const timing = { total_ms: 32473, residual_ms: 0, stages: Object.entries(ms).map(([key, elapsed_ms]) => ({ key, elapsed_ms })) };
  const h = await u6Host({ hud: u6View(true), runtimeStatus: { chip: "generating" }, runtimeTiming: timing });
  t.after(h.close);
  await hudOpen(h);
  await hudSteps(h);
  const text = u6Text(h.root);
  for (const shown of ["관찰 52ms", "고르기 9999ms", "전처리 3496ms", "서사 18.9s", "주입 -"]) assert.ok(text.includes(shown), shown);
  assert.doesNotMatch(text, /18926ms/);
});

test("2.0 W3B-2b: errors render the unified envelope and legacy error detail", () => {
  const a = SRC.indexOf("  const ERR_TEXT"), b = SRC.indexOf("  function el(tag, attrs", a);
  const m = SRC.indexOf("  function maskCredentials(text, token) {"), n = SRC.indexOf("  async function collectDiagnosticReport", m);
  const ctx = vm.createContext({});
  vm.runInContext(SRC.slice(a, b) + SRC.slice(m, n) + "\nthis.errText = errText;", ctx);
  const message = ctx.errText({ status: 422, json: { status: "error", code: "new_go_code", detail: "precise Go detail" } });
  assert.match(message, /422.*new_go_code/);
  assert.match(message, /precise Go detail/);
  assert.match(ctx.errText({ status: 400, json: { error: "legacy_code", message: "legacy detail" } }), /legacy_code.*legacy detail/);
  assert.match(ctx.errText({ status: 500, json: { status: "error", code: "database_not_ready", detail: "DB recovery needed" } }), /DB recovery needed/);
});

test("2.0 W3B-2b: Go memory groups and lazy trace and graph projections", async () => {
  const s = uiSim([
    ["/v2/memories", OK({ total: 1, memories: [{ id: "M1", turn: 3, kind: "fact", body: "Body", mode: "old JS grouping" }], group_by_id: { M1: "Go group" }, group_counts: { "Go group": 1 }, groups: ["Go group"] })],
    ["/v2/memories/trace", OK({ deliveries: [{ delivery_id: 21, at: "2026-12-20T00:00:00Z", ids: ["M1"] }] })],
    ["/v2/memories/graph", OK({ nodes: [{ id: "N1" }], edges: [], records: [{ id: "M1" }] })],
  ]);
  await s.ctx.memoriesTab(s.body);
  assert.match(uiText(s.body), /Go group/);
  assert.equal(s.calls.length, 1);
  for (const name of ["기억 조회 기록 (최근 50회)"]) {
    const box = uiAll(s.body).find((e) => e.tag === "details" && e.children[0] && uiText(e.children[0]) === name);
    box.open = true;
    await box.listeners.toggle();
  }
  assert.match(uiText(s.body), /#21/);
  await s.btn("관계도").click(); await tick(5);
  assert.deepStrictEqual(s.calls.slice(1).map((c) => c.path), ["/v2/memories/trace?chat_id=A", "/v2/memories/graph?chat_id=A"]);
  assert.match(uiText(s.body), /연결0/);
});

test("2.0 W3B-2b: runtime RAM and on-demand system projection", async () => {
  const status = { chip: "done", version: "fixture", generation: { critic: {}, chat: {} }, embedding: {}, activity: [] };
  const memory = { combined_working_set_bytes: 104857600, combined_private_bytes: null, processes: [{ role: "mariadbd", working_set_bytes: 52428800, private_bytes: null }] };
  const s = uiSim([["/v2/runtime", OK({ status, hud: {}, memory, delivery_timing: null })],
    ["/v2/system", OK({ db_ready: true, database_version: "11.8.9", db_latency_ms: 4, go_elapsed_ms: 8 })]]);
  await s.ctx.statusTab(s.body);
  assert.match(uiText(s.body), /합산 작업 메모리100\.0 MiB \/ 1 GB/);
  assert.match(uiText(s.body), /mariadbd50\.0 MiB, Private 미측정/);
  assert.equal(s.calls.filter((c) => c.path.startsWith("/v2/runtime")).length, 1);
  const box = uiAll(s.body).find((e) => e.tag === "details" && uiText(e.children[0]) === "시스템 정보");
  box.open = true;
  await box.listeners.toggle();
  assert.equal(s.calls.at(-1).path, "/v2/system");
  assert.match(uiText(s.body), /11.8.9/);
});

test("2.0 W3B-2b: recovery cleanup sends the Go artifact path only on confirmation", async () => {
  let cleaned = false;
  const artifact = { path: ".updates/stale.zip", owner: "stale", bytes: 23, active: false };
  const s = uiSim([["/v2/recovery", () => OK({ update: { status: "idle", artifacts: cleaned ? [] : [artifact, { path: ".updates/live.zip", owner: "staging", active: true }] } })],
    ["/v2/recovery/cleanup", (body) => { assert.deepStrictEqual(body, { path: artifact.path }); cleaned = true; return OK({ status: "cleaned", path: artifact.path }); }]]);
  await s.ctx.updateTab(s.body);
  assert.equal(s.btns("파일 정리").length, 1);
  await s.btn("파일 정리").listeners.click();
  assert.equal(s.posts("/v2/recovery/cleanup").length, 0);
  await s.btn("정리", s.confirm()).listeners.click();
  assert.deepStrictEqual(s.posts("/v2/recovery/cleanup"), [{ path: artifact.path }]);
  assert.doesNotMatch(uiText(s.body), /stale.zip/);
});

test("updates: leftover files stay listed over a release check, and are cleaned together without the ones in use, the backups and the earlier programs", async () => {
  const zip = (v, bytes) => ({ path: ".updates/" + v + "/ac2.zip", owner: "abandoned:" + v, bytes, active: false });
  let left = [zip("1.1.0", 18126189), zip("1.2.0", 512000), { path: ".updates/old.zip", owner: "abandoned:archive", bytes: 120, active: false },
    { path: ".updates/2.0.0/ac2.zip", owner: "pending:2.0.0", bytes: 1000000, active: true },
    { path: ".updates/backups/1.9.0-x", owner: "abandoned:backups", bytes: 2000000, active: false },
    { path: "versions/1.9.0", owner: "version:1.9.0", bytes: 3000000, active: false }];
  const kept = left.slice(3).map((a) => a.path);
  let refuse = ".updates/1.2.0/ac2.zip";
  const s = uiSim([["/v2/recovery", () => OK({ update: { status: "idle", artifacts: left } })],
    ["/v2/recovery/check", OK({ status: "ok", update_available: false })],
    ["/v2/recovery/cleanup", (body) => {
      if (body.path === refuse) return { ok: false, status: 409, code: "cleanup_failed" };
      left = left.filter((a) => a.path !== body.path);
      return OK({ status: "cleaned", path: body.path });
    }]]);
  await s.ctx.updateTab(s.body);
  const fold = () => uiAll(s.body).find((e) => e.tag === "details" && e.className === "ac2-fold");
  assert.ok(!fold().open, "folded at first");
  assert.strictEqual(uiText(fold().children[0]), "예전 업데이트 임시 파일 6개 (24.6 MB)");
  const before = uiText(fold());
  for (const said of ["이전 버전(1.1.0) 임시 파일, 18.1 MB", "이전 버전(1.2.0) 임시 파일, 512 KB", "이전 업데이트 압축 파일, 120 B", "적용 대기(2.0.0) (사용 중), 1.0 MB",
    "이전 업데이트 때 만든 백업, 2.0 MB", "이전 프로그램(1.9.0), 3.0 MB", "정리해도 안전해요", "한꺼번에 정리하지 않아요"]) assert.ok(before.includes(said), said);
  assert.doesNotMatch(before, /abandoned:|bytes/);
  // three leftover ZIPs in the calm style, then the backup and the earlier program marked
  assert.deepStrictEqual(s.btns("파일 정리").map((b) => b.className.includes("ac2-danger")), [false, false, false, true, true]);
  fold().open = true;
  await s.btn("업데이트 확인").listeners.click();
  assert.strictEqual(uiText(fold()), before, "the check keeps the last status' list");
  assert.ok(fold().open, "and leaves it open");
  // the first failure stops the rest, and what was removed before it is gone from the list
  const all = async () => {
    await s.btn("임시 파일 모두 정리").listeners.click();
    await s.btn("모두 정리", s.confirm()).listeners.click();
  };
  await s.btn("임시 파일 모두 정리").listeners.click();
  assert.ok(uiText(s.confirm()).includes("정리 가능한 임시 파일 3개(18.6 MB)를 한꺼번에 지울까요?"));
  assert.strictEqual(s.posts("/v2/recovery/cleanup").length, 0, "asked first");
  await s.btn("취소", s.confirm()).listeners.click();
  await all();
  assert.deepStrictEqual(s.posts("/v2/recovery/cleanup").map((b) => b.path), [".updates/1.1.0/ac2.zip", ".updates/1.2.0/ac2.zip"]);
  assert.ok(!uiText(s.body).includes(".updates/1.1.0/ac2.zip") && uiText(s.body).includes(".updates/1.2.0/ac2.zip"));
  refuse = "";
  await all();
  assert.deepStrictEqual(s.posts("/v2/recovery/cleanup").slice(2).map((b) => b.path), [".updates/1.2.0/ac2.zip", ".updates/old.zip"]);
  assert.deepStrictEqual(left.map((a) => a.path), kept);
  assert.ok(!s.btn("임시 파일 모두 정리"), "nothing left to clean together");
  // a backup is removed by its own press, told as what it is
  await s.btns("파일 정리")[0].listeners.click();
  assert.ok(uiText(s.confirm()).includes(".updates/backups/1.9.0-x 폴더를 지울까요? 지우면 이 폴더로는 되돌릴 수 없어요."));
  uiNoNull(s.body);
});

test("지금 하는 일: turns given up are told with where they are and a button that opens 채팅 관리", async () => {
  const given = Array.from({ length: 6 }, (_, i) => ({ chat_id: "chat-" + i, count: 1 }));
  let hud = {}, chatState = { given_up: 6 };
  const s = uiSim([["/v2/recovery", OK({ status: "not_configured", message: "update screen" })],
    ["/v2/system", OK({ db_ready: true })], COLD_IDLE, ["/v2/chats/attach", OK({ chats: [] })], ["/v2/chats", OK({ chats: [] })],
    ["/v2/runtime", () => OK({ status: { chip: "given_up", generation: { critic: { provider: "openai", model: "m" }, chat: chatState, given_up_chats: given }, embedding: { waiting_vectors: 0 } }, hud })]]);
  s.view.open = "";
  s.ctx.setTab("update"); await s.ctx.openSettings(); await tick(10);
  const root = s.ctx.document.body;
  const box = () => uiAll(root).find((e) => e.className === "ac2-box" && uiText(e.children[0]) === "지금 하는 일");
  const text = () => uiText(box());
  assert.ok(text().includes("만들지 못한 턴 6개 (전체 채팅 합계)"), text());
  assert.ok(text().includes("다시 시도 횟수를 다 써서 멈춘 턴이에요."));
  assert.ok(text().includes("남은 채팅: chat-0 (1개), chat-1 (1개), chat-2 (1개), chat-3 (1개), chat-4 (1개) 외 1개"), text());
  // the open chat: its own turns, by the numbers the chat shows
  s.view.open = "A"; chatState = { given_up: 2, running: true };
  hud = { failures: [{ turn: 9, display_turn: 7, state: "failed" }, { turn: 12, state: "failed" }, { turn: 13, state: "running" }] };
  await s.btn("새로고침", box()).listeners.click();
  assert.ok(text().includes("만드는 중") && text().includes("만들지 못한 턴 2개") && !text().includes("전체 채팅 합계"), text());
  assert.ok(text().includes("실패한 턴: 7, 12") && !text().includes("남은 채팅"), text());
  // nothing given up and nothing failed: no help and no button
  chatState = { given_up: 0 }; hud = {};
  await s.btn("새로고침", box()).listeners.click();
  assert.ok(text().includes("쉬는 중") && !text().includes("멈춘 턴") && !text().includes("남은 채팅") && !s.btn("채팅 관리 열기", box()), text());
  chatState = { given_up: 1 };
  await s.btn("새로고침", box()).listeners.click();
  await s.btn("채팅 관리 열기", box()).listeners.click(); await tick(10);
  assert.strictEqual(uiScreenTitle(root), "채팅 관리");
});

// UI v2.2 regression coverage exercises the production screen router and
// runtime poll, plus Go-shaped projections through the screen slice.
test("2.0 UI-V22: shell, mobile group nav, collapsed HUD and static bans", async (t) => {
  const h = await u6Host({ hud: u6View(false), settingsDOM: true, route: (url) => {
    if (url.pathname === "/v2/memories") return httpReply({ total: 0, memories: [] });
    if (url.pathname === "/v2/chats" || url.pathname === "/v2/chats/attach") return httpReply({ chats: [] });
    if (url.pathname === "/v2/recovery") return httpReply({ update: { status: "idle" } });
  } });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  // UI v3 shell: five screens on the rail and, on a narrow screen, the same
  // five on the bottom bar; 설정 holds its eight parts and 채팅 관리 in a menu
  const byClass = (c) => uiAll(h.frame).find((e) => e.className === c);
  const labels = ["홈", "기억", "인물", "타임라인", "설정"];
  const navs = (e) => uiAll(e).filter((x) => x.className === "ac2-v3-navbtn");
  const navText = (x) => uiText(uiAll(x).find((c) => c.tag === "span"));
  assert.deepStrictEqual(navs(byClass("ac2-v3-nav")).map(navText), labels);
  assert.deepStrictEqual(navs(byClass("ac2-bottom")).map(navText), labels);
  assert.deepStrictEqual(navs(byClass("ac2-v3-nav")).map((e) => e.getAttribute("aria-pressed")), ["true", "false", "false", "false", "false"]);
  assert.strictEqual(uiScreenTitle(h.frame), "홈");
  assert.equal(byClass("ac2-sheet"), undefined);
  assert.ok(!uiShown(byClass("ac2-v3-subnav")), "no strip of sub tabs under the top bar");
  const back = () => uiAll(h.frame).find((e) => e.tag === "button" && e["aria-label"] === "뒤로");
  assert.ok(!uiShown(back()), "no way back on the five screens of the rail");
  const pickTab = (nav, label) => navs(byClass(nav)).find((e) => navText(e) === label).click();
  const pressed = () => navs(byClass("ac2-bottom")).filter((e) => e.getAttribute("aria-pressed") === "true").map(navText);
  await pickTab("ac2-bottom", "기억");
  assert.equal(uiScreenTitle(h.frame), "기억");
  assert.deepStrictEqual(pressed(), ["기억"]);
  await pickTab("ac2-bottom", "인물");
  assert.equal(uiScreenTitle(h.frame), "인물");
  assert.deepStrictEqual(uiAll(h.frame).filter((e) => e.tag === "button" && e.parent && e.parent["aria-label"] === "인물 갈래").map(uiText), ["목록", "관계도", "몸 상태", "이름 정리"]);
  await pickTab("ac2-v3-nav", "타임라인");
  assert.equal(uiScreenTitle(h.frame), "타임라인");
  await pickTab("ac2-bottom", "설정");
  const menu = () => uiAll(byClass("ac2-v3-setside")).filter((e) => e.className === "ac2-v3-setitem");
  assert.deepStrictEqual(menu().map((e) => uiText(uiAll(e).find((c) => c.tag === "b"))),
    ["자주 바꾸는 것", "AI 모델", "기억 고르기", "답 도와주기", "분량과 자리", "화면", "연결", "관리", "채팅 관리"]);
  assert.equal(uiScreenTitle(h.frame), "자주 바꾸는 것");
  assert.deepStrictEqual(menu().filter((e) => e.getAttribute("aria-current") === "page").map((e) => uiText(uiAll(e).find((c) => c.tag === "b"))), ["자주 바꾸는 것"]);
  await uiNavShown(h.frame, "AI 모델").click();
  assert.equal(uiScreenTitle(h.frame), "AI 모델");
  await pickTab("ac2-bottom", "홈");
  assert.equal(uiScreenTitle(h.frame), "홈");
  await pickTab("ac2-bottom", "설정");
  assert.equal(uiScreenTitle(h.frame), "AI 모델", "설정 opens the part of it last shown");
  assert.deepStrictEqual(pressed(), ["설정"]);
  // 채팅 관리 is opened from 설정 and goes back there
  await uiNavShown(h.frame, "채팅 관리").click();
  assert.equal(uiScreenTitle(h.frame), "채팅 관리");
  assert.deepStrictEqual(pressed(), ["설정"]);
  assert.ok(uiShown(back()));
  await back().click();
  assert.equal(uiScreenTitle(h.frame), "AI 모델");
  assert.ok(!uiShown(back()));
  // 자세한 기록 (the earlier 이번 턴 주입) has no rail item: opened from the top bar's state, it belongs to 홈 and goes back there
  await uiAll(h.frame).find((e) => e.className === "ac2-v3-status").click();
  await uiAll(h.frame).find((e) => e.tag === "button" && uiText(e) === "자세한 기록 보기").click();
  await tick(30);
  assert.equal(uiScreenTitle(h.frame), "자세한 기록");
  assert.deepStrictEqual(pressed(), ["홈"]);
  assert.ok(uiShown(back()));
  await back().click();
  assert.equal(uiScreenTitle(h.frame), "홈");
  assert.equal(h.root.children.length, 0, "the HUD is away while the settings are shown");
  await uiCloseSettings(h.frame);
  assert.ok(hudPill(h), "back, folded, once they are closed");
  assert.match(h.root.children[0].style, /position:fixed/);
  assert.ok(!hudButton(h, "접기"));
  assert.match(SRC, /@media\s*\(max-width:\s*760px\)/);
  // UI v3: under 720px the rail gives way to the bottom bar (the earlier .ac2-mob-sub strip is gone)
  assert.match(SRC, /@media\s*\(max-width:\s*719px\)/);
  assert.match(SRC, /\.ac2-v3-rail\{display:none\}/);
  assert.match(SRC, /\.ac2-bottom\{display:flex;position:fixed;/);
  assert.doesNotMatch(SRC, /\.ac2-mob-sub\b/);
  // no navigation sheet (.ac2-sheet); .ac2-sheet-bg is the backdrop of the v3 popovers
  assert.doesNotMatch(SRC, /\.ac2-sheet(?![\w-])/);

  const code = SRC.split(/\r?\n/).filter((line) => !/^\s*\/\//.test(line)).join("\n");
  assert.equal((code.match(/[\u00b7\u2022\u2219\u30fb]/g) || []).length, 0);
  assert.equal((SRC.match(/#(?:F6F5F1|FBFAF7|E3E0D8|FAF8F3|F5F1E8|FFFDF8|FBF9F4)\b/gi) || []).length, 0);
  assert.equal((code.match(/\b(?:innerHTML|insertAdjacentHTML|outerHTML|eval|new\s+Function)\b/g) || []).length, 0);
  assert.doesNotMatch(code, /wl-(?:mem(?:ory)?[-_]?dot|mem(?:ory)?[-_]?mark)|injection[_ -]?filter|patchbay/i);
  const worldline = code.slice(code.indexOf("async function worldlineTab"), code.indexOf("async function chatsTab"));
  assert.deepStrictEqual([...worldline.matchAll(/svgEl\("circle",\s*\{[^}]*class:\s*"([^"]+)"/g)].map((m) => m[1]), ["lm-dot", "lm-ver"]);
  assert.doesNotMatch(code, /\/(?:v2\/)?(?:lorebooks?|works?)(?:[/?"]|$)|\bget(?:Lorebooks?|Works?)\b/i);
});

test("2.0 UI-V22: HUD follows the saved theme and folds older notices", async (t) => {
  const view = u6View(false);
  view.notices = [19, 18, 17, 16].map((turn) => ({ turn, kind: "response_revised" }));
  const h = await u6Host({ hud: view, local: { ac2_theme: "dark" } });
  t.after(h.close);
  const panel = () => h.root.children[0].children[0]; // the pill, or the card once open
  // UI v3 dark tokens
  assert.match(hudPill(h).style, /background:#1D2128;/);
  await hudOpen(h);
  await hudSteps(h);
  assert.match(panel().style, /background:#1D2128;/);
  assert.match(panel().style, /color:#E8EBF1;/);
  for (const e of u6All(h.root)) assert.doesNotMatch(e.style, /background:Canvas|color:CanvasText/);
  assert.match(u6Text(panel()), /19턴/);
  assert.match(u6Text(panel()), /18턴/);
  assert.doesNotMatch(u6Text(panel()), /17턴|16턴/);
  await hudButton(h, "이전 알림 2건 더 보기").click();
  assert.match(u6Text(panel()), /17턴/);
  assert.match(u6Text(panel()), /16턴/);
  assert.ok(hudButton(h, "알림 접기"));
  await hudButton(h, "알림 접기").click();
  assert.doesNotMatch(u6Text(panel()), /17턴|16턴/);
  assert.ok(hudButton(h, "이전 알림 2건 더 보기"));
  // The Settings theme button calls setTheme("light") on the already-open HUD.
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiAll(h.frame).find((e) => e.tag === "button" && e["aria-label"] === "라이트 테마로").click();
  await tick(20);
  await uiCloseSettings(h.frame);
  assert.equal(h.state.local.ac2_theme, "light");
  // UI v3 light tokens
  assert.match(panel().style, /background:#FFFFFF;/);
  assert.match(panel().style, /color:#15211E;/);
  await hudButton(h, "접기").click();
  assert.match(hudPill(h).style, /background:#FFFFFF;/);
});

test("2.0 UI-V22: unified placement card updates diagram, stability and anchor without null text", async (t) => {
  const h = await u6Host({ hud: u6View(false), settingsDOM: true,
    route: (url) => url.pathname === "/v2/settings/memory" ? httpReply({ memory_chars: 3000, secret_chars: 3000, placement: "auto", anchor: "",
      placements: ["auto", "before_latest_user", "after_anchor_marker", "after_last_cache_point", "after_first_system", "end"] }) : undefined });
  t.after(h.close);
  h.state.injectReply = { block: "", cache_guard: { verdict: "safe", reasons: [] } };
  await h.host.handlers.beforeRequest[0]([{ role: "user", content: "incoming" }], "model");
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToSection(h.frame, "분량과 자리"); // UI v3: 설정 > 분량과 자리
  await afterTasks();
  // UI v3: the card is headed 어디에 넣을까, with its earlier name beside it
  const headings = uiAll(h.frame).filter((e) => e.tag === "h2" && uiText(e) === "어디에 넣을까기억 주입 배치도");
  const placements = uiAll(h.frame).filter((e) => e.id === "ac2-placement");
  const anchors = uiAll(h.frame).filter((e) => e.tag === "label" && uiText(e) === "앵커 마커");
  assert.equal(headings.length, 1);
  assert.equal(placements.length, 1);
  assert.equal(anchors.length, 1);
  const card = headings[0].parent.parent;
  assert.ok(card.contains(placements[0]) && card.contains(anchors[0]));
  const check = (value, grade, memoryIndex, anchorShown) => {
    assert.equal(placements[0].value, value);
    assert.match(uiText(card), /캐싱 안정도/);
    assert.equal(uiText(card.querySelector(".ac2-stab")), grade);
    uiNoNull(card);
    assert.doesNotMatch(uiText(card), /실측 프리픽스/);
    assert.equal(card.querySelector(".ac2-prompt").children.map(uiText).indexOf("AC2 기억"), memoryIndex);
    assert.equal(uiShown(anchors[0]), anchorShown);
  };
  const click = (label) => uiAll(card).find((e) => e.tag === "button" && uiText(e) === label).click();
  check("auto", "높음 (권장)", 3, true);
  await click("첫 system 뒤");
  check("after_first_system", "주의 (앞쪽 캐시 영향)", 1, false);
  await click("자동 (권장)");
  check("auto", "높음 (권장)", 3, true);
});

test("2.0 UI-V22: adversarial memory, person and model strings stay literal", async () => {
  const attack = "<img src=x onerror=alert(1)>";
  const s = uiSim([
    ["/v2/memories", OK({ total: 1, memories: [{ id: "M1", turn: 1, kind: "fact", body: attack }] })],
    ["/v2/names", OK({ names: [{ id: "N1", name: attack, type: "person", aliases: [], memories: 1 }], merges: [] })],
    ["/v2/settings/models", OK({ critic: { provider: "custom", model: attack }, embedding: {}, providers: [{ id: "custom", label: attack }], embed_providers: [] })],
    ["/v2/settings/prompt", OK({ content: "critic" })], ["/v2/settings/publisher-prompt", OK({ content: "publisher" })],
  ]);
  const check = (root) => {
    assert.ok(uiText(root).includes(attack), uiText(root));
    assert.ok(uiAll(root).some((e) => e.children.includes(attack) || e.textContent === attack), "literal text node");
    assert.equal(uiAll(root).filter((e) => e.tag === "img").length, 0);
    assert.equal(uiAll(root).filter((e) => Object.keys(e).some((k) => /^on\w/i.test(k))).length, 0);
  };
  const root = s.ctx.document.body;
  s.ctx.setTab("memories"); await s.ctx.openSettings(); check(root);
  s.ctx.setTab("memories"); s.ctx.setSub("names"); await s.ctx.openSettings(); await tick(5); check(root);
  s.ctx.setTab("models"); await s.ctx.openSettings(); check(root);
  assert.equal(uiAll(root).find((e) => e.id === "ac2-model").value, attack);
  assert.ok(s.calls.every((c) => c.method === "GET" || c.path === "/v2/names/dedup/preview"));
});

test("2.0 UI-V22: runtime poll refreshes dashboard and HUD while preserving focused draft controls", async (t) => {
  const h = await u6Host({ hud: u6View(true), settingsDOM: true, runtimeStatus: { chip: "generating", embedding: { waiting_vectors: 2 } },
    runtimeTiming: { total_ms: 30, stages: [{ key: "delivery", elapsed_ms: 30 }] },
    runtimeMemory: { combined_working_set_bytes: 104857600, processes: [] } });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  // UI v3: the running state (steps, RAM, upkeep) is read in 자세한 기록 when its fold is opened
  await uiToRecord(h.frame);
  const fold = await uiOpenFold(h.frame, UI_OPS_FOLD);
  const input = uiAll(fold).find((e) => e.tag === "input" && e.placeholder === "전체 DB 초기화")
    || uiAll(fold).find((e) => e.tag === "input");
  assert.ok(input);
  input.value = "unfinished draft"; input.focus();
  assert.strictEqual(h.document.activeElement, input);
  const reads = h.asks.length;
  h.state.runtimeStatus.chip = "done";
  h.state.runtimeStatus.embedding.waiting_vectors = 7;
  h.state.runtimeTiming = { total_ms: 91, stages: [{ key: "delivery", elapsed_ms: 91 }] };
  h.state.runtimeMemory = { combined_working_set_bytes: 209715200, processes: [] };
  h.state.hud = u6View(false);
  await h.fire();
  assert.equal(h.asks.length, reads + 1);
  assert.match(uiText(h.frame), /총 91ms/);
  assert.match(uiText(h.frame), /200\.0 MiB/);
  assert.match(uiText(h.frame), /벡터를 기다리는 기억7/);
  assert.ok(uiAll(h.frame).includes(input));
  assert.strictEqual(h.document.activeElement, input);
  assert.equal(input.value, "unfinished draft");
  await uiCloseSettings(h.frame);
  assert.match(u6Text(h.root), /기억 정리 완료/, "the HUD comes back with the values read meanwhile");
  assert.deepStrictEqual(h.warnings, []);
});

test("2.0 UI-V22: relationship graph is read-only, uses Go boundaries and honors the veil", async () => {
  const graph = {
    nodes: [{ id: "A", name: "리나", type: "person" }, { id: "B", name: "카일", type: "person" },
      { id: "C", name: "도윤", type: "person", mask_title: true }, { id: "D", name: "하늘", type: "person" }],
    edges: [{ from: "A", to: "B", shared: ["M1", "M3"], concealment: [], mask_detail: true },
      { from: "B", to: "C", shared: [], concealment: ["M2"], mask_detail: true }],
    records: [{ id: "M1", kind: "fact", participants: ["A", "B"], person_awareness: { A: "full", B: "full" }, protected: true, mask_title: true, mask_editor: true, mask_detail: true, scene: "S1" },
      { id: "M3", kind: "fact", participants: ["A", "B"], person_awareness: { A: "full", B: "full" }, scene: "S2" },
      { id: "M2", kind: "fact", participants: ["B"], person_awareness: { B: "full", C: "concealed" }, hidden_from: ["C"], protected: true, mask_title: true, mask_editor: true, scene: "S2" }],
    current_scene: "S1",
  };
  const s = uiSim([
    ["/v2/memories/graph", (_, url) => OK(url.includes("places=true") ? { ...graph, nodes: [...graph.nodes, { id: "P", name: "학교", type: "place" }] } : graph)],
    ["/v2/memories", OK({ total: 2, memories: [{ id: "M1", kind: "fact", turn: 1, body: "shared record" }, { id: "M2", kind: "fact", turn: 2, body: "hidden record" }] })],
  ]);
  s.ctx.setSub("graph");
  await s.ctx.memoriesTab(s.body); await tick(5);
  const all = () => uiAll(s.body);
  const graphEls = (kind) => all().filter((e) => e["data-graph"] === kind);
  const node = (id) => graphEls("node").find((e) => e["aria-label"].endsWith(" " + id));
  const edge = (text) => graphEls("edge").find((e) => e["aria-label"].includes(text));
  const toggle = async (id) => { await (await uiGraphOpt(s, (e) => e.id === "ac2-graph-" + id)).click(); await tick(5); };
  const svg = all().find((e) => e.className === "ac2-relsvg");
  assert.equal(svg.namespaceURI, "http://www.w3.org/2000/svg");
  const hits = all().filter((e) => e["data-hit"] === "true");
  assert.equal(hits.length, 2);
  for (const hit of hits) assert.deepStrictEqual([hit.tag, hit.stroke, hit["stroke-width"]], ["path", "transparent", "14"]);
  assert.match(uiText(s.body), /비밀 경계1/);
  assert.match(edge("리나와 카일")["aria-label"], /공유 2건/);
  assert.doesNotMatch(edge("리나와 카일")["aria-label"], /비밀 경계/);
  assert.match(SRC, /\.ac2-relsvg \.ac2-dim\{opacity:\.22\}/);
  await node("A").click();
  assert.equal(node("A")["aria-pressed"], "true");
  assert.equal(node("B").className, "");
  assert.equal(node("C").className, "ac2-dim");
  assert.equal(node("D").className, "ac2-dim");
  await toggle("scene");
  assert.deepStrictEqual(graphEls("node").map((e) => e["aria-label"]), ["리나 A", "카일 B"]);
  assert.match(edge("리나와 카일")["aria-label"], /공유 1건/);
  await toggle("scene"); await toggle("places");
  assert.ok(node("P"));
  assert.ok(s.calls.some((c) => c.path === "/v2/memories/graph?chat_id=A&places=true"));
  await toggle("secrets");
  assert.equal(edge("리나와 카일").className, "ac2-dim");
  assert.equal(edge("카일와 가린 대상").className, "");
  await edge("카일와 가린 대상").click();
  assert.match(uiText(s.body), /비밀 가림막으로 이 연결의 자세한 인지 상태를 가렸어요/);
  assert.doesNotMatch(uiText(s.body), /모름\(비밀\)|#M2|도윤/);
  const masked = all().find((e) => e.tag === "button" && uiText(e).includes("#가림"));
  assert.ok(masked.disabled);
  await masked.click();
  assert.ok(all().some((e) => e.className === "ac2-relsvg"));
  await toggle("mask");
  assert.match(uiText(s.body), /#M2.*모름\(비밀\)/);
  await all().find((e) => e.tag === "button" && uiText(e).includes("#M2")).click(); await tick(5);
  assert.ok(all().some((e) => e.className === "ac2-relsvg"));
  assert.match(uiText(s.body), /hidden record/);
  await (await uiGraphOpt(s, (e) => e.id === "ac2-graph-mask")).click();
  assert.doesNotMatch(uiText(s.body), /hidden record|#M2/);
  assert.ok(all().some((e) => e.tag === "button" && e.disabled && uiText(e).includes("#가림")));
  await toggle("mask");
  await all().find((e) => e.tag === "button" && uiText(e).includes("#M2")).click(); await tick(5);
  assert.ok(all().some((e) => e.className === "ac2-relsvg"));
  assert.match(uiText(s.body), /hidden record/);
  assert.ok(s.calls.every((c) => c.method === "GET"), JSON.stringify(s.calls));
  await s.btn("기억 탭에서 편집").click(); await tick(5);
  assert.equal(all().filter((e) => e.tag === "svg").length, 0);
  assert.equal(all().find((e) => e.tag === "textarea").value, "hidden record");
  assert.ok(s.calls.every((c) => c.method === "GET"), JSON.stringify(s.calls));
});

test("2.0 UI-V22: graph row previews and read-only memory detail respect the veil", async () => {
  const graph = {
    nodes: [{ id: "A", name: "A", type: "person" }, { id: "B", name: "B", type: "person" }],
    edges: [{ from: "A", to: "B", shared: ["M5", "M6"] }],
    records: [
      { id: "M5", kind: "event", turn: 12, preview: "짧은 요약 미리보기", participants: ["A", "B"], person_awareness: { A: "full", B: "full" } },
      { id: "M6", kind: "event", turn: 13, participants: ["A", "B"], person_awareness: { A: "full", B: "full" }, protected: true, mask_title: true, mask_editor: true, preview: "should never show" },
    ],
  };
  const s = uiSim([
    ["/v2/memories/graph", OK(graph)],
    ["/v2/memories/detail", OK({ memory: { id: "M5", body: "전체 기억 본문", q: "원문 근거" }, turn: 12 })],
  ]);
  s.ctx.setSub("graph");
  await s.ctx.memoriesTab(s.body); await tick(5);
  const all = () => uiAll(s.body);
  await all().find((e) => e["data-graph"] === "node" && e["aria-label"].endsWith(" A")).click();
  const row = all().find((e) => e.tag === "button" && uiText(e).includes("#M5"));
  const masked = all().find((e) => e.tag === "button" && uiText(e).includes("#가림"));
  const detailCalls = () => s.calls.filter((c) => c.path.startsWith("/v2/memories/detail?"));
  assert.match(uiText(row), /짧은 요약 미리보기/);
  assert.ok(masked.disabled);
  await masked.click(); await tick(5);
  assert.doesNotMatch(uiText(s.body), /should never show/);
  assert.equal(detailCalls().length, 0);
  const svg = all().find((e) => e.className === "ac2-relsvg");
  await row.click(); await tick(5);
  assert.deepStrictEqual(detailCalls().map((c) => [c.method, c.path]), [["GET", "/v2/memories/detail?chat_id=A&turn_id=12&id=M5&limit=1"]]);
  assert.ok(all().includes(svg));
  const body = all().find((e) => e.className === "ac2-relrec-body" && !e.hidden);
  assert.match(uiText(body), /전체 기억 본문.*근거: 원문 근거.*12턴/);
  assert.doesNotMatch(uiText(s.body), /should never show/);
  assert.ok(s.calls.every((c) => c.method === "GET"));
});

async function veilGraphSim(answers) {
  const graph = {
    nodes: [{ id: "A", name: "A", type: "person" }, { id: "B", name: "B", type: "person" }],
    edges: [{ from: "A", to: "B", shared: ["M5", "M6"] }],
    records: [
      { id: "M5", kind: "event", turn: 12, participants: ["A", "B"], person_awareness: { A: "full", B: "full" } },
      { id: "M6", kind: "event", turn: 13, participants: ["A", "B"], person_awareness: { A: "full", B: "full" }, protected: true, mask_title: true, mask_editor: true },
    ],
  };
  const s = uiSim([["/v2/memories/graph", OK(graph)], ...answers]);
  s.ctx.setSub("graph");
  await s.ctx.memoriesTab(s.body); await tick(5);
  const all = () => uiAll(s.body);
  await all().find((e) => e["data-graph"] === "node" && e["aria-label"].endsWith(" A")).click();
  const veil = await uiGraphOpt(s, (e) => e.id === "ac2-graph-mask");
  const setVeil = async (on) => {
    await veil.click();
    assert.equal(veil.getAttribute("aria-checked"), String(on));
  };
  const row = (id) => all().find((e) => e.tag === "button" && e.className.includes("ac2-relrec-head") && uiText(e).includes("#" + id));
  const clickRow = async (id) => { await row(id).click(); await tick(); };
  const detailCalls = (id) => s.calls.filter((c) => c.method === "GET" && c.path.startsWith("/v2/memories/detail?") && new URL("http://test" + c.path).searchParams.get("id") === id);
  const bodies = () => all().filter((e) => e.className === "ac2-relrec-body" && uiShown(e)).map(uiText);
  assert.equal(veil.getAttribute("aria-checked"), "true");
  return { s, setVeil, row, clickRow, detailCalls, bodies };
}

test("2.0 graph veil re-lock discards pending protected detail and completes public detail", async () => {
  let resolveProtected, resolvePublic;
  const pendingProtected = new Promise((resolve) => { resolveProtected = resolve; });
  const pendingPublic = new Promise((resolve) => { resolvePublic = resolve; });
  let protectedReads = 0;
  const g = await veilGraphSim([["/v2/memories/detail", (_, path) => {
    const id = new URL("http://test" + path).searchParams.get("id");
    if (id === "M5") return pendingPublic;
    if (++protectedReads === 1) return pendingProtected;
    return OK({ memory: { id: "M6", body: "fresh protected body" }, turn: 13 });
  }]]);
  await g.setVeil(false);
  await g.clickRow("M6"); await g.clickRow("M5");
  assert.equal(g.detailCalls("M6").length, 1);
  assert.equal(g.detailCalls("M5").length, 1);
  assert.equal(g.bodies().filter((body) => body.includes("기억 내용을 읽고 있어요")).length, 2);
  await g.setVeil(true);
  resolveProtected(OK({ memory: { id: "M6", body: "stale protected body" }, turn: 13 }));
  resolvePublic(OK({ memory: { id: "M5", body: "public body" }, turn: 12 }));
  await tick(5);
  assert.ok(g.bodies().some((body) => body.includes("public body")));
  assert.doesNotMatch(uiText(g.s.body), /stale protected body|기억 내용을 읽고 있어요/);
  assert.ok(g.row("가림").disabled);
  await g.setVeil(false);
  await g.clickRow("M6");
  assert.equal(g.detailCalls("M6").length, 2);
  assert.equal(g.detailCalls("M5").length, 1);
  assert.ok(g.bodies().some((body) => body.includes("fresh protected body")));
  assert.doesNotMatch(uiText(g.s.body), /stale protected body/);
});

test("2.0 graph veil re-lock purges protected list fallback cache", async () => {
  let listReads = 0;
  const g = await veilGraphSim([
    ["/v2/memories/detail", { ok: false, status: 404 }],
    ["/v2/memories", () => OK({ total: 1, memories: [{ id: "M6", turn: 13, kind: "event", body: `protected list body ${++listReads}` }] })],
  ]);
  const listCalls = () => g.s.calls.filter((c) => c.method === "GET" && c.path.startsWith("/v2/memories?"));
  await g.setVeil(false);
  await g.clickRow("M6");
  assert.equal(g.detailCalls("M6").length, 1);
  assert.equal(listCalls().length, 1);
  assert.ok(g.bodies().some((body) => body.includes("protected list body 1")));
  await g.setVeil(true);
  assert.doesNotMatch(uiText(g.s.body), /protected list body/);
  await g.setVeil(false);
  await g.clickRow("M6");
  assert.equal(g.detailCalls("M6").length, 2);
  assert.equal(listCalls().length, 2);
  assert.ok(g.bodies().some((body) => body.includes("protected list body 2")));
  assert.doesNotMatch(uiText(g.s.body), /protected list body 1/);
});

test("2.0 UI-V22: graph pills, entity counts and deterministic collision-free overview", async () => {
  const people = Array.from({ length: 18 }, (_, i) => ({ id: "N" + i, name: "Person " + i, type: "person" }));
  const places = Array.from({ length: 3 }, (_, i) => ({ id: "P" + i, name: "Place " + i, type: "place" }));
  const other = ["item", "group", "organization"].map((type, i) => ({ id: "O" + i, name: type, type }));
  const nodes = [...people, ...places, ...other];
  const edges = nodes.flatMap((n, i) => i ? [{ from: nodes[i % 4 === 0 ? 0 : i - 1].id, to: n.id, shared: ["M" + i] }] : []);
  const s = uiSim([["/v2/memories/graph", (_, path) => {
    const query = new URL("http://test" + path).searchParams;
    return OK({ nodes: [...people, ...(query.has("places") ? places : []), ...(query.get("include_other") === "1" ? other : [])],
      edges, records: [], entity_counts: { person: people.length, place: places.length, other: other.length } });
  }]]);
  s.ctx.setSub("graph"); await s.ctx.memoriesTab(s.body); await tick(5);
  const all = () => uiAll(s.body);
  await uiGraphOpt(s, () => true);
  const pills = () => uiAll(s.ctx.document.body).filter((e) => e.className === "ac2-rel-chip");
  const pill = (id) => pills().find((e) => uiAll(e).some((c) => c.id === "ac2-graph-" + id));
  const toggle = async (id) => { await uiAll(pill(id)).find((e) => e.id === "ac2-graph-" + id).click(); await tick(5); };
  assert.match(SRC, /\.ac2-rel-chip\{[^}]*border:1px solid var\(--line\)[^}]*border-radius:999px/);
  assert.equal(pills().length, 6);
  assert.match(uiText(pill("places")), /장소 포함/);
  assert.match(uiText(pill("other")), /사물\/집단 포함/);
  for (const id of ["places", "other"]) {
    assert.equal(uiText(uiAll(pill(id)).find((e) => e.className === "ac2-rel-cnt")), "3");
    assert.equal(uiAll(pill(id)).filter((e) => e.role === "switch").length, 1);
  }
  await toggle("places"); await toggle("other");
  assert.equal(s.calls.at(-1).path, "/v2/memories/graph?chat_id=A&places=true&include_other=1");
  const drawn = () => all().filter((e) => e["data-graph"] === "node");
  assert.equal(drawn().length, 24);
  for (const [kind, rx] of [["place", "8"], ["other", "19"]]) {
    const shapes = drawn().filter((e) => e["data-kind"] === kind).map((e) => uiAll(e).find((c) => c.className === "rel-shape rel-" + kind));
    assert.equal(shapes.length, 3);
    for (const shape of shapes) assert.deepStrictEqual([shape.tag, shape.rx], ["rect", rx]);
  }
  const positions = () => drawn().map((e) => {
    const [x, y] = e.transform.match(/-?\d+(?:\.\d+)?/g).map(Number);
    const shape = uiAll(e).find((c) => c.className.startsWith("rel-shape"));
    const r = shape.tag === "circle" ? Number(shape.r) : Math.hypot(Number(shape.width) / 2, Number(shape.height) / 2);
    return { id: e["aria-label"], x, y, r };
  });
  const before = positions();
  for (let i = 0; i < before.length; i++) for (let j = i + 1; j < before.length; j++) {
    const a = before[i], b = before[j];
    assert.ok(Math.hypot(a.x - b.x, a.y - b.y) >= a.r + b.r + 20, a.id + " overlaps " + b.id);
  }
  const viewBox = all().find((e) => e.className === "ac2-relsvg").viewBox;
  await toggle("other");
  assert.equal(drawn().length, 21);
  await toggle("other");
  assert.deepStrictEqual(positions(), before);
  assert.equal(all().find((e) => e.className === "ac2-relsvg").viewBox, viewBox);
  assert.ok(s.calls.every((c) => c.method === "GET"));
});

test("2.0 UI-V22: node spacing toggle widens a dense clique without overlaps", async () => {
  const nodes = Array.from({ length: 18 }, (_, i) => ({ id: "N" + i, name: "Person " + i, type: "person" }));
  const clique = nodes.slice(0, 17);
  const edges = clique.flatMap((a, i) => clique.slice(i + 1).map((b) => ({ from: a.id, to: b.id, shared: ["M1"] })));
  edges.push({ from: nodes[0].id, to: nodes[17].id, shared: ["M1"] });
  const s = uiSim([["/v2/memories/graph", OK({ nodes, edges, records: [] })]]);
  s.ctx.setSub("graph"); await s.ctx.memoriesTab(s.body); await tick(5);
  const all = () => uiAll(s.body);
  const spacer = await uiGraphOpt(s, (e) => e["aria-label"] === "노드 간격");
  const spacing = () => spacer.children;
  const positions = () => {
    const drawn = all().filter((e) => e["data-graph"] === "node");
    assert.equal(drawn.length, 18);
    assert.equal(all().filter((e) => e["data-graph"] === "edge").length, 137);
    return drawn.map((e) => {
      const [x, y] = e.transform.match(/-?\d+(?:\.\d+)?/g).map(Number);
      return { x, y, r: Number(uiAll(e).find((c) => c.className === "rel-shape").r) };
    });
  };
  const minGap = (points) => {
    let gap = Infinity;
    for (let i = 0; i < points.length; i++) for (let j = i + 1; j < points.length; j++) {
      const a = points[i], b = points[j];
      gap = Math.min(gap, Math.hypot(a.x - b.x, a.y - b.y) - a.r - b.r);
    }
    assert.ok(gap >= 20, "nodes overlap or lack clearance: " + gap);
    return gap;
  };
  assert.deepStrictEqual(spacing().map(uiText), ["보통", "넓게"]);
  assert.deepStrictEqual(spacing().map((e) => e["aria-pressed"]), ["true", "false"]);
  const normal = positions(), normalGap = minGap(normal);
  await spacing()[1].click();
  assert.deepStrictEqual(spacing().map((e) => e["aria-pressed"]), ["false", "true"]);
  assert.ok(minGap(positions()) > normalGap, "wide spacing must increase minimum node clearance");
  await spacing()[0].click();
  assert.deepStrictEqual(spacing().map((e) => e["aria-pressed"]), ["true", "false"]);
  assert.deepStrictEqual(positions(), normal);
  assert.ok(s.calls.every((c) => c.method === "GET"));
});

test("2.0 UI-V22: body wheel, Go pregnancy state and exact recovery durations", async () => {
  const wheel = { length: 28, current_day: 6, slots: Array.from({ length: 28 }, (_, i) => ({ slot: i + 1, day_start: i + 1, day_end: i + 1, period: i < 5, fertile: i >= 10 && i <= 15, ovulation: i === 13, current: i === 5 })) };
  const person = { who: "N1", name: "리나", spec: { cycle_days: 28, can_conceive: true, cycle_enabled: true }, intensity: { cramps: 1, recovery_speed: 1 }, traits: {}, facts: [],
    state: { now: "Day 12", cycle_wheel: wheel, pregnancy: { Observed: false }, cause_unknown: true, mode: "unaware", gestational_week: 6, gestational_day: 3, trimester: 1, stage_label: "estimated", lines: ["gestational week 30"] } };
  let view = { cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, people: [person] };
  const confirmed = { ...person.state, mode: "confirmed", cause_unknown: false, pregnancy: { Observed: true, visible_to: ["리나", "카일"], hidden_from_names: ["도윤"], unaware_names: ["하늘"] } };
  const s = uiSim([["/v2/body", () => OK(view)], ["/v2/names", OK({ names: [], merges: [] })],
    ["/v2/body/record", (body) => { view = { ...view, people: [{ ...person, state: confirmed }] }; return OK({ id: 1 }); }]]);
  s.ctx.setTab("memories"); s.ctx.setSub("body"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body, all = () => uiAll(root), button = (label) => s.btn(label, root);
  const svg = all().find((e) => e.className === "ac2-wheel");
  assert.equal(svg.namespaceURI, "http://www.w3.org/2000/svg");
  assert.equal(svg.children.filter((e) => e.tag === "g" && e.className !== "ac2-corona").length, 28);
  assert.ok(svg.children.filter((e) => e.tag === "path" && e.className === "ac2-wheel-arc").length >= 3);
  const corona = svg.children.find((e) => e.tag === "g" && e.className === "ac2-corona");
  assert.ok(corona);
  const rays = corona.children.filter((e) => e.tag === "line");
  assert.equal(rays.length, 56);
  assert.ok(rays.every((r) => Math.hypot(r.x2 - 170, r.y2 - 170) < Math.hypot(r.x1 - 170, r.y1 - 170)));
  const peaks = rays.filter((e) => e["data-corona"] === "peak");
  const waves = rays.filter((e) => e["data-corona"] === "wave");
  const ticks = rays.filter((e) => e["data-corona"] === undefined);
  assert.equal(peaks.length, 1);
  assert.ok(waves.length > 0 && ticks.length > 0);
  const rayLength = (e) => Math.hypot(e.x2 - e.x1, e.y2 - e.y1);
  const peakIndex = rays.indexOf(peaks[0]);
  assert.equal(rays[(peakIndex + rays.length - 1) % rays.length]["data-corona"], "wave");
  assert.equal(rays[(peakIndex + 1) % rays.length]["data-corona"], "wave");
  assert.ok(rayLength(peaks[0]) > Math.max(...waves.map(rayLength)));
  assert.ok(Math.min(...waves.map(rayLength)) > Math.max(...ticks.map(rayLength)));
  assert.match(svg["aria-label"], /28일 주기, 6일차/);
  const legend = all().find((e) => e.className === "ac2-wheel-legend");
  for (const phase of ["월경기", "여포기", "가임 및 배란", "황체기"]) assert.ok(uiText(legend).includes(phase), phase);
  // today is the only ringed day; the ovulation day (14) is a bold number plus a diamond on the fertile band
  const dayGroups = svg.children.filter((e) => e.tag === "g" && e.className !== "ac2-corona");
  const ringed = dayGroups.filter((g) => g.children.some((c) => c.tag === "circle"));
  assert.equal(ringed.length, 1);
  assert.equal(uiText(ringed[0].children.find((c) => c.tag === "text")), "6");
  const ovG = dayGroups.find((g) => uiText(g.children.find((c) => c.tag === "text")) === "14");
  assert.ok(ovG && !ovG.children.some((c) => c.tag === "circle"));
  assert.match(ovG.children.find((c) => c.tag === "text").style, /font-weight:800;fill:var\(--wh-fer\)/);
  const ovMarks = svg.children.filter((e) => e.className === "ac2-wheel-ov");
  assert.equal(ovMarks.length, 1);
  assert.equal(ovMarks[0].tag, "rect");
  assert.match(ovMarks[0].transform, /rotate\(45\)$/);
  assert.ok(svg.children.indexOf(ovMarks[0]) > svg.children.findLastIndex((e) => e.className === "ac2-wheel-arc"));
  assert.equal(uiText(ovMarks[0]), "14일, 배란 추정일");
  // the diamond sits outside the outer band (arc edge 155) inside the viewBox, with no panel-colored cutout stroke
  assert.equal(svg.viewBox, "-8 -8 356 356");
  const arcR = svg.children.filter((e) => e.className === "ac2-wheel-arc").map((e) => Number(/ A ([\d.]+) /.exec(e.d)[1]));
  assert.ok(arcR.length && arcR.every((r) => r === 150));
  const ovPos = /^translate\(([\d.]+) ([\d.]+)\)/.exec(ovMarks[0].transform);
  const ovDist = Math.hypot(ovPos[1] - 170, ovPos[2] - 170);
  const ovHalfDiag = Number(ovMarks[0].width) / Math.SQRT2;
  assert.ok(ovDist - ovHalfDiag > 155 + 2, "the diamond's inner tip clears the arc's outer edge");
  assert.ok(ovDist + ovHalfDiag < 178, "the diamond's outer tip stays inside the viewBox");
  assert.doesNotMatch(ovMarks[0].style || "", /stroke/);
  const ovRow = legend.children.find((e) => e.className === "ac2-kv ac2-wheel-ov-row");
  assert.ok(ovRow && ovRow.children[0].children.some((c) => c.className === "ac2-wheel-ov-ic"));
  assert.equal(uiText(ovRow), "배란 추정일14일");
  assert.doesNotMatch(SRC, /임신 가능성 최고/, "the peak sits the day before ovulation in Go, so the label claims no peak");
  assert.doesNotMatch(SRC, /\bovR\b/);
  assert.doesNotMatch(uiText(root), /그 밖의 구간/);
  const modes = () => all().find((e) => e["aria-label"] === "몸 상태").children;
  assert.deepStrictEqual(modes().map(uiText), ["미인지 추정", "임신 확인", "산후 회복"]);
  assert.deepStrictEqual(modes().map((e) => e["aria-pressed"]), ["true", "false", "false"]);
  assert.match(uiText(root), /37주 만삭/);
  assert.match(uiText(root), /6주 3일 \(모형 추정\)/);
  assert.match(uiText(root), /단계estimated/);
  assert.deepStrictEqual(all().find((e) => e.className === "ac2-pstages").children.map((e) => e.children[0].style), ["color:var(--accink)", "", ""]);
  assert.ok(all().some((e) => e["data-state"] === "CauseUnknown"));
  for (const mode of modes()) await mode.click();
  await button("이름 정리").click(); await tick(5);
  await button("몸 상태").click(); await tick(5);
  // The existing names preview uses POST for a read-only plan; no state writes are permitted.
  assert.equal(s.calls.filter((c) => c.method === "POST" && c.path !== "/v2/names/dedup/preview").length, 0);
  const day = all().find((e) => e["aria-label"] === "확인한 작중 날");
  day.value = " Day 13 ";
  await button("이야기에서 임신 확인으로 기록").click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/body/record"), [{ chat_id: "A", who: "N1", kind: "pregnancy_confirmed", day: "Day 13" }]);
  assert.deepStrictEqual(modes().map((e) => e["aria-pressed"]), ["false", "true", "false"]);
  for (const chip of ["리나 알고 있음", "카일 알고 있음", "도윤 모름(비밀)", "하늘 아버지를 모름"]) assert.ok(uiText(root).includes(chip), chip);
  assert.ok(!all().some((e) => e["data-state"] === "CauseUnknown"));

  // Exact values projected by Go for term, preterm, and loss (fast/normal/slow).
  assert.doesNotMatch(SRC.slice(SRC.indexOf("  function recoveryTrack"), SRC.indexOf("  function bodyVisual")), /\b(?:56|70|84)\b/);
  for (const [outcome, speed, boundaries] of [
    ["birth", 1, [10, 30, 59]], ["birth", 2, [14, 42, 84]], ["birth", 3, [20, 59, 118]],
    ["birth", 2, [14, 42, 84]], ["birth", 3, [20, 59, 118]], ["birth", 3, [20, 59, 118]],
    ["loss", 1, [5, 20]], ["loss", 2, [7, 28]], ["loss", 3, [10, 40]],
  ]) {
    const total = boundaries.at(-1);
    const recovery_progress = { outcome, speed, boundaries, total_days: total, day: 4, elapsed_days: 3, active: true };
    view = { ...view, people: [{ ...person, state: { mode: "postpartum", stage_label: "recovering", lines: [], recovery_progress } }] };
    await button("새로고침").click(); await tick(5);
    assert.deepStrictEqual(modes().map((e) => e["aria-pressed"]), ["false", "false", "true"]);
    assert.match(uiText(root), new RegExp("회복 기간 \\(Go 계산\\)" + total + "일"));
    assert.deepStrictEqual(all().find((e) => e.className === "ac2-pticks").children.map(uiText), [0, ...boundaries].map((n) => n + "일"));
    for (const mode of modes()) await mode.click();
  }
  assert.equal(s.calls.filter((c) => c.method === "POST" && c.path !== "/v2/names/dedup/preview").length, 1);
});

test("2.0 body wheel: a cycle Go sends day by day numbers each day once; only a binned long cycle gets the bin note", () => {
  const s = uiSim([]);
  const draw = (w) => vm.runInContext(`cycleWheelSvg(${JSON.stringify(w)})`, s.ctx);
  const wheelOf = (node) => uiAll(node).find((e) => e.className === "ac2-wheel");
  const labels = (node) => wheelOf(node).children.filter((e) => e.tag === "g" && e.className !== "ac2-corona")
    .map((g) => g.children.find((c) => c.tag === "text")).filter(Boolean).map(uiText);
  const rays = (node) => wheelOf(node).children.find((e) => e.className === "ac2-corona").children;
  const range = (a, b) => Array.from({ length: b - a + 1 }, (_, i) => String(a + i));
  // 27 days in 27 slots: 1..27 once each, no binning note
  const w27 = { length: 27, current_day: 6, slots: Array.from({ length: 27 }, (_, i) => ({ slot: i + 1, day_start: i + 1, day_end: i + 1, period: i < 5, fertile: i >= 9 && i <= 14, ovulation: i === 12, current: i === 5 })) };
  const n27 = draw(w27);
  assert.deepStrictEqual(labels(n27).slice().sort((a, b) => a - b), range(1, 27));
  assert.equal(labels(n27).filter((t) => t === "1").length, 1);
  assert.doesNotMatch(uiText(n27), /칸에 나눈/);
  assert.match(wheelOf(n27)["aria-label"], /^27일 주기, 6일차/);
  assert.equal(rays(n27).length, 54);
  const peak27 = rays(n27).filter((r) => r["data-corona"] === "peak");
  assert.equal(peak27.length, 1);
  assert.equal(rays(n27).indexOf(peak27[0]), 10, "the peak ray stands on the current slot");
  // today is the ovulation day: still one ring (today's), and the diamond sits just outside the band, not on the day ring
  const nOv = draw({ ...w27, current_day: 13, slots: w27.slots.map((s) => ({ ...s, current: s.slot === 13 })) });
  const ovRinged = wheelOf(nOv).children.filter((e) => e.tag === "g" && e.className !== "ac2-corona" && e.children.some((c) => c.tag === "circle"));
  assert.equal(ovRinged.length, 1);
  assert.equal(uiText(ovRinged[0].children.find((c) => c.tag === "text")), "13");
  const ovMark = wheelOf(nOv).children.filter((e) => e.className === "ac2-wheel-ov");
  assert.equal(ovMark.length, 1);
  const ovAt = /^translate\(([\d.]+) ([\d.]+)\)/.exec(ovMark[0].transform);
  assert.ok(Math.abs(Math.hypot(ovAt[1] - 170, ovAt[2] - 170) - 165) < 0.05, "the diamond sits just outside the outer band");
  const ovLegend = uiAll(nOv).find((e) => e.className === "ac2-kv ac2-wheel-ov-row");
  assert.equal(uiText(ovLegend), "배란 추정일13일");
  // a one-day ovulation slot that is today is still called the ovulation day
  const centerPhase = (node) => uiText(wheelOf(node).children.find((e) => e.tag === "text" && e.y === "148"));
  assert.equal(centerPhase(nOv), "배란 추정");
  assert.match(uiText(nOv), /13일차는 주기 계산에서 배란 추정일에 해당하는 날이에요\./);
  const nNoOv = draw({ ...w27, slots: w27.slots.map((s) => ({ ...s, ovulation: false })) });
  assert.equal(uiAll(nNoOv).filter((e) => /ac2-wheel-ov/.test(e.className)).length, 0, "no ovulation slot, no diamond or legend row");
  // an older payload: 28 slots over 27 days with day 1 twice; the number is drawn once, on the current slot
  const legacy = { length: 27, current_day: 1, slots: Array.from({ length: 28 }, (_, i) => {
    const d = Math.floor((i * 27) / 28) + 1;
    return { slot: i + 1, day_start: d, day_end: d, period: i < 5, current: i === 1 };
  }) };
  const nl = draw(legacy);
  assert.deepStrictEqual(labels(nl).slice().sort((a, b) => a - b), range(1, 27));
  assert.equal(new Set(labels(nl)).size, labels(nl).length, "no day number twice");
  const curG = wheelOf(nl).children.filter((e) => e.tag === "g" && e.className !== "ac2-corona").find((g) => g.children.some((c) => c.tag === "circle"));
  assert.ok(curG && uiText(curG.children.find((c) => c.tag === "text")) === "1", "day 1 is labelled on the current slot");
  assert.match(uiText(nl), /27일을 28칸에 나눈/);
  // 60 days in 28 bins: 28 distinct starts and the bin note
  const w60 = { length: 60, current_day: 20, slots: Array.from({ length: 28 }, (_, i) => ({ slot: i + 1, day_start: Math.floor((i * 60) / 28) + 1, day_end: Math.floor(((i + 1) * 60) / 28), period: i < 3, current: i === 9 })) };
  const n60 = draw(w60);
  assert.equal(labels(n60).length, 28);
  assert.equal(new Set(labels(n60)).size, 28);
  assert.match(uiText(n60), /60일을 28칸에 나눈/);
  assert.equal(rays(n60).length, 56);
  // 60 days in 28 bins where today (47) and Go's ovulation day (46) share bin 22 (46~47):
  // today is in the fertile window, not the ovulation day, and its ring reads 47
  const bin = (i) => ({ slot: i + 1, day_start: Math.floor((i * 60) / 28) + 1, day_end: Math.floor(((i + 1) * 60) / 28) });
  assert.deepStrictEqual([bin(21).day_start, bin(21).day_end], [46, 47]);
  const shared = { length: 60, current_day: 47, ovulation_day: 46, slots: Array.from({ length: 28 }, (_, i) => ({ ...bin(i), period: i < 3, fertile: i >= 19 && i <= 21, ovulation: i === 21, current: i === 21 })) };
  const nShared = draw(shared);
  assert.equal(centerPhase(nShared), "가임기");
  assert.match(wheelOf(nShared)["aria-label"], /^60일 주기, 47일차, 가임기$/);
  assert.match(uiText(nShared), /47일차는 주기 계산에서 가임기 구간에 해당하는 날이에요\./);
  assert.doesNotMatch(uiText(nShared), /47일차는 주기 계산에서 배란 추정일/);
  assert.equal(uiText(wheelOf(nShared).children.find((e) => e.className === "ac2-wheel-ov")), "46일, 배란 추정일");
  assert.equal(uiText(uiAll(nShared).find((e) => e.className === "ac2-kv ac2-wheel-ov-row")), "배란 추정일46일");
  const sharedRing = wheelOf(nShared).children.filter((e) => e.tag === "g" && e.className !== "ac2-corona" && e.children.some((c) => c.tag === "circle"));
  assert.equal(sharedRing.length, 1);
  assert.equal(uiText(sharedRing[0].children.find((c) => c.tag === "text")), "47");
  // the shared bin's tooltip names today and the ovulation day apart
  assert.equal(uiText(sharedRing[0].children.find((c) => c.tag === "title")), "46~47일, 가임, 오늘 47일, 배란 추정 46일");
  const dayG = (n, prefix) => wheelOf(n).children.find((e) => e.tag === "g" && e.className !== "ac2-corona" && e.children.some((c) => c.tag === "title" && uiText(c).startsWith(prefix)));
  // a non-current multi-day ovulation bin (46~47) with ovulation_day 47: the emerald number reads 47, like the diamond and legend
  const ovLate = { length: 60, current_day: 12, ovulation_day: 47, slots: Array.from({ length: 28 }, (_, i) => ({ ...bin(i), period: i < 3, fertile: i >= 19 && i <= 21, ovulation: i === 21, current: i === 5 })) };
  assert.deepStrictEqual([bin(5).day_start, bin(5).day_end], [11, 12]);
  const nOvLate = draw(ovLate);
  assert.equal(uiText(wheelOf(nOvLate).children.find((e) => e.className === "ac2-wheel-ov")), "47일, 배란 추정일");
  assert.equal(uiText(uiAll(nOvLate).find((e) => e.className === "ac2-kv ac2-wheel-ov-row")), "배란 추정일47일");
  const ovLateG = dayG(nOvLate, "46~47일");
  const ovLateText = ovLateG.children.find((c) => c.tag === "text");
  assert.match(ovLateText.style, /fill:var\(--wh-fer\)/);
  assert.equal(uiText(ovLateText), "47");
  assert.equal(uiText(ovLateG.children.find((c) => c.tag === "title")), "46~47일, 가임, 배란 추정");
  // an older payload without ovulation_day: the shared bin alone does not make day 47 the ovulation day
  const { ovulation_day: _dropped, ...legacyShared } = shared;
  const nLegacyShared = draw(legacyShared);
  assert.equal(centerPhase(nLegacyShared), "가임기");
  assert.match(uiText(nLegacyShared), /47일차는 주기 계산에서 가임기 구간에 해당하는 날이에요\./);
  assert.doesNotMatch(uiText(nLegacyShared), /47일차는 주기 계산에서 배란 추정일/);
  assert.equal(uiText(uiAll(nLegacyShared).find((e) => e.className === "ac2-kv ac2-wheel-ov-row")), "배란 추정일46~47일");
  assert.equal(uiText(dayG(nLegacyShared, "46~47일").children.find((c) => c.tag === "title")), "46~47일, 가임, 배란 추정 구간 포함, 오늘 47일");
  // the same legacy bin when it is not today: the emerald number falls back to the bin start
  const { ovulation_day: _dropped2, ...legacyOvLate } = ovLate;
  assert.equal(uiText(dayG(draw(legacyOvLate), "46~47일").children.find((c) => c.tag === "text")), "46");
  // a 33-day wheel is denser: smaller numbers, every day once
  const w33 = { length: 33, current_day: 3, slots: Array.from({ length: 33 }, (_, i) => ({ slot: i + 1, day_start: i + 1, day_end: i + 1, current: i === 2 })) };
  const n33 = draw(w33);
  assert.deepStrictEqual(labels(n33).slice().sort((a, b) => a - b), range(1, 33));
  assert.ok(uiAll(wheelOf(n33)).some((e) => e.tag === "text" && /font-size:10\.5px/.test(e.style || "")));
  assert.doesNotMatch(uiText(n33), /칸에 나눈/);
  assert.equal(rays(n33).filter((r) => r["data-corona"] === "peak").length, 1);
});

test("2.0 body settings: full-width stack, detail sliders over the number inputs, a guarded gestation range and trait pills", async () => {
  const spec = { cycle_days: 28, variation_days: 2, period_days: 5, luteal_min_days: 10, luteal_max_days: 16, viability: 0.4, peak: 0.7, gestation_days: 266, can_conceive: true, cycle_enabled: true };
  const intensity = { cramps: 1, premenstrual: 1, nausea: 2, pregnancy_discomfort: 0, recovery_speed: 2 };
  const sources = { fertility: "story T1", fragility: "default", complications: "default", feeding: "default", tracking: "default" };
  for (const k of Object.keys(spec)) sources[k] = "default";
  const person = (sp) => ({ who: "N1", name: "리나", spec: sp, intensity, traits: { fertility: "subfertile" }, sources, state: { lines: [] }, facts: [] });
  const view = (sp) => ({ cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, default_spec: spec, people: [person(sp)] });
  const s = uiSim([["/v2/body", () => OK(view(spec))], ["/v2/body/person", OK({ status: "ok" })]]);
  s.ctx.Event = Event;
  s.ctx.setSub("body"); await s.ctx.memoriesTab(s.body); await tick(5);
  const all = () => uiAll(s.body);
  const by = (label) => all().find((e) => e["aria-label"] === label);
  const readout = (label) => uiText(by(label + " 슬라이더").parent.children[0].children.find((e) => e.className === "ac2-range-val"));
  const slide = (label, v) => { const r = by(label + " 슬라이더"); r.value = String(v); r.listeners.input(); };
  // settings on top, the direct record under it, both full width
  const cols = all().find((e) => e.className === "ac2-body-cols");
  assert.equal(cols.children.length, 2);
  assert.match(uiText(cols.children[0]), /^리나 주기 설정 및 증상 강도/);
  assert.match(uiText(cols.children[1]), /^리나 신체 사건 직접 기록/);
  assert.match(SRC, /\.ac2-body-cols\{display:flex;flex-direction:column;gap:14px\}/);
  assert.equal(all().find((e) => e.className === "ac2-body-core").children.length, 4);
  const rec = all().find((e) => e.className === "ac2-body-rec");
  assert.ok(uiAll(rec).some((e) => e["aria-label"] === "기록할 일") && uiAll(rec).some((e) => e["aria-label"] === "작중 날") && s.btn("기록", rec));
  // six sliders, each over its hidden number input
  const sliders = all().find((e) => e.className === "ac2-body-sliders");
  assert.equal(sliders.children.length, 6);
  assert.ok(sliders.children.every((c) => c.className === "ac2-range"));
  for (const label of ["주기 ± (일)", "황체기 최소(일)", "황체기 최대(일)", "주기 착상 가능성(0~1)", "최고 수정 가능성(0~1)", "임신 기간(일)"]) {
    assert.strictEqual(by(label).hidden, true, label);
    assert.strictEqual(by(label + " 슬라이더").type, "range", label);
  }
  assert.deepStrictEqual([by("주기 ± (일) 슬라이더").min, by("주기 ± (일) 슬라이더").max], ["0", "10"]);
  assert.equal(readout("주기 ± (일)"), "±2일");
  slide("주기 ± (일)", 7);
  assert.equal(by("주기 ± (일)").value, "7");
  assert.equal(readout("주기 ± (일)"), "±7일");
  // a value typed past the end widens the slider and its end labels follow
  const ticksOf = (label) => by(label + " 슬라이더").parent.children.find((e) => e.className === "ac2-range-ticks");
  assert.deepStrictEqual(ticksOf("주기 ± (일)").children.map(uiText), ["±0일", "±10일"]);
  by("주기 ± (일)").value = "12"; by("주기 ± (일)").listeners.input();
  assert.equal(by("주기 ± (일) 슬라이더").max, "12");
  assert.deepStrictEqual(ticksOf("주기 ± (일)").children.map(uiText), ["±0일", "±12일"]);
  by("주기 ± (일)").value = "7"; by("주기 ± (일)").listeners.input();
  // luteal min and max stay in order
  slide("황체기 최소(일)", 18);
  assert.equal(by("황체기 최대(일)").value, "18");
  assert.equal(by("황체기 최대(일) 슬라이더").value, "18");
  assert.equal(readout("황체기 최대(일)"), "18일");
  slide("황체기 최대(일)", 12);
  assert.equal(by("황체기 최소(일)").value, "12");
  assert.equal(by("황체기 최소(일) 슬라이더").value, "12");
  // an emptied luteal max is not 0: the min stays as it was
  by("황체기 최대(일)").value = ""; by("황체기 최대(일)").listeners.input();
  assert.equal(by("황체기 최소(일)").value, "12");
  assert.equal(readout("황체기 최대(일)"), "-");
  by("황체기 최대(일)").value = "12"; by("황체기 최대(일)").listeners.input();
  assert.equal(by("황체기 최소(일)").value, "12");
  assert.equal(readout("주기 착상 가능성(0~1)"), "40% (0.40)");
  assert.equal(readout("최고 수정 가능성(0~1)"), "70% (0.70)");
  slide("주기 착상 가능성(0~1)", 0.55);
  assert.equal(by("주기 착상 가능성(0~1)").value, "0.55");
  assert.equal(readout("주기 착상 가능성(0~1)"), "55% (0.55)");
  // gestation: a 240..290 slider; the direct input opens only behind the toggle
  const gest = () => by("임신 기간(일)"), gr = () => by("임신 기간(일) 슬라이더"), toggle = () => by("직접 입력 (특수 종족)");
  assert.deepStrictEqual([gr().min, gr().max, gr().value], ["240", "290", "266"]);
  assert.equal(readout("임신 기간(일)"), "266일 (약 38주)");
  assert.strictEqual(toggle().checked, false);
  assert.ok(gest().hidden && !gr().hidden);
  toggle().checked = true; toggle().listeners.change();
  assert.ok(!gest().hidden && gr().hidden && gr().disabled);
  assert.equal(gest().min, "1");
  assert.match(uiText(s.body), /판타지\/이종족 설정\(예: 30일, 500일\)에만 직접 입력하세요\./);
  gest().value = "30"; gest().listeners.input();
  assert.equal(readout("임신 기간(일)"), "30일 (약 4.3주)");
  // pills for the four traits over their hidden selects
  const rows = all().filter((e) => e.className === "ac2-trait-row");
  assert.equal(rows.length, 4);
  const pillsOf = (label) => uiAll(rows.find((r) => uiText(r).startsWith(label))).filter((e) => e.className === "ac2-lvl-btn");
  assert.deepStrictEqual(pillsOf("가임력").map(uiText), ["기본(보통)", "보통", "난임", "불임"]);
  assert.deepStrictEqual(pillsOf("가임력").map((b) => b["aria-pressed"]), ["false", "false", "true", "false"]);
  for (const [label, pick, value] of [["가임력", "불임", "infertile"], ["체질 취약도", "뚜렷함", "marked"], ["합병증(조산) 모델", "켬", "on"], ["수유 방식", "모유", "breastfeeding"]]) {
    assert.strictEqual(by(label).hidden, true, label);
    await pillsOf(label).find((b) => uiText(b) === pick).click();
    assert.equal(by(label).value, value, label);
    assert.equal(pillsOf(label).filter((b) => b["aria-pressed"] === "true").map(uiText).join(), pick, label);
  }
  // the select still drives the pills
  by("수유 방식").value = "formula"; await by("수유 방식").listeners.change();
  assert.equal(pillsOf("수유 방식").filter((b) => b["aria-pressed"] === "true").map(uiText).join(), "분유");
  // drafts survive a redraw: the sliders, the open direct input with 30, the pills
  await s.btn("새로고침").listeners.click(); await tick(5);
  assert.equal(by("주기 ± (일)").value, "7");
  assert.equal(by("주기 ± (일) 슬라이더").value, "7");
  assert.equal(gest().value, "30");
  assert.ok(toggle().checked && !gest().hidden && gr().hidden);
  assert.equal(by("가임력").value, "infertile");
  assert.equal(pillsOf("가임력").filter((b) => b["aria-pressed"] === "true").map(uiText).join(), "불임");
  await s.btn("설정 저장").listeners.click(); await tick(5);
  const sent = s.posts("/v2/body/person")[0];
  assert.deepStrictEqual(sent.spec, { ...spec, variation_days: 7, luteal_min_days: 12, luteal_max_days: 12, viability: 0.55, gestation_days: 30 });
  assert.deepStrictEqual(sent.traits, { fertility: "infertile", fragility: "marked", complications: "on", feeding: "formula", tracking: "" });
  // saving clears the custom-entry draft: the reloaded 266 sits on the slider again
  assert.strictEqual(toggle().checked, false);
  // the direct input closed with a value outside 240..290 goes back into the safe range
  toggle().checked = true; toggle().listeners.change();
  gest().value = "500"; gest().listeners.input();
  toggle().checked = false; toggle().listeners.change();
  assert.equal(gest().value, "290");
  assert.ok(gest().hidden && !gr().hidden && !gr().disabled);
  assert.equal(gr().value, "290");
  assert.equal(readout("임신 기간(일)"), "290일 (약 41.4주)");
  // an emptied direct input is asked for, not sent to Go as 0
  const postsBefore = s.posts("/v2/body/person").length;
  toggle().checked = true; toggle().listeners.change();
  gest().value = ""; gest().listeners.input();
  await s.btn("설정 저장").listeners.click(); await tick(5);
  assert.match(uiText(s.body), /임신 기간\(일\) 값을 입력해 주세요\./);
  assert.equal(s.posts("/v2/body/person").length, postsBefore, "no POST for an empty field");
  uiNoNull(s.body);
  // a saved fantasy value opens the direct input by itself and is never clamped
  const f = uiSim([["/v2/body", () => OK(view({ ...spec, gestation_days: 30, variation_days: 14 }))], ["/v2/body/person", OK({ status: "ok" })]]);
  f.ctx.Event = Event;
  f.ctx.setSub("body"); await f.ctx.memoriesTab(f.body); await tick(5);
  const fb = (label) => uiAll(f.body).find((e) => e["aria-label"] === label);
  assert.strictEqual(fb("직접 입력 (특수 종족)").checked, true);
  assert.equal(fb("임신 기간(일)").value, "30");
  assert.ok(!fb("임신 기간(일)").hidden && fb("임신 기간(일) 슬라이더").hidden);
  // a saved variation above 10 widens its slider instead of being cut
  assert.equal(fb("주기 ± (일) 슬라이더").max, "14");
  assert.equal(fb("주기 ± (일) 슬라이더").value, "14");
  await f.btn("설정 저장").listeners.click(); await tick(5);
  assert.equal(f.posts("/v2/body/person")[0].spec.gestation_days, 30);
  assert.equal(f.posts("/v2/body/person")[0].spec.variation_days, 14);
  // resetting a manual gestation drops the custom-entry choice: back to 266 on the slider
  const g = uiSim([["/v2/body", () => OK({ ...view(spec), people: [{ ...person(spec), sources: { ...sources, gestation_days: "manual" } }] })], ["/v2/body/person", OK({ status: "ok" })]]);
  g.ctx.Event = Event;
  g.ctx.setSub("body"); await g.ctx.memoriesTab(g.body); await tick(5);
  const gb = (label) => uiAll(g.body).find((e) => e["aria-label"] === label);
  gb("직접 입력 (특수 종족)").checked = true; gb("직접 입력 (특수 종족)").listeners.change();
  assert.ok(!gb("임신 기간(일)").hidden);
  await gb("임신 기간(일) 초기화").listeners.click(); await tick(5);
  assert.deepStrictEqual(g.posts("/v2/body/person")[0].reset, ["gestation_days"]);
  assert.equal(gb("임신 기간(일)").value, "266");
  assert.strictEqual(gb("직접 입력 (특수 종족)").checked, false);
  assert.strictEqual(gb("임신 기간(일)").hidden, true);
  assert.ok(!gb("임신 기간(일) 슬라이더").hidden);
  // a save clears it too: the saved 266 shows on the slider after the redraw
  gb("직접 입력 (특수 종족)").checked = true; gb("직접 입력 (특수 종족)").listeners.change();
  await g.btn("설정 저장").listeners.click(); await tick(5);
  assert.strictEqual(gb("직접 입력 (특수 종족)").checked, false);
  assert.strictEqual(gb("임신 기간(일)").hidden, true);
});

test("2.0 UI-V22: Appendix B delivery, cache, obligations, preprocess and prompts", async () => {
  let usage = null;
  const delivery = { ...GIVEN, body_fact_chars: 9, tendency_chars: 8 };
  const s = uiSim([["/v2/deliveries/latest", () => OK({ delivery, ceilings: { general: 100, secret: 50, body: 30, tendency: 40 },
    cache_monitor: { usage_status: usage ? "attributed" : "unreported", usage, system_hoist_risk: true } })]]);
  await s.ctx.turnTab(s.body);
  const meters = () => uiAll(s.body).filter((e) => e.className === "ac2-meter").map((e) => e["aria-label"]);
  assert.deepStrictEqual(meters(), ["일반 기억 40%", "비밀 50%", "몸 상태 30%", "몸 변화 성향 20%"]);
  assert.match(uiText(s.body), /미제공 \/ 미제공 토큰/);
  assert.match(uiText(s.body), /PocketRisu.*system.*맨 앞으로/);
  usage = { cached_input_tokens: 0, input_tokens: 0 };
  s.body.replaceChildren(); await s.ctx.turnTab(s.body);
  assert.match(uiText(s.body), /0 \/ 0 토큰/);
  const budget = uiSim([["/v2/settings", OK({ ...settingsFixture({ memory: { memory_chars: 100, secret_chars: 50, placement: "auto", anchor: "", placements: ["auto"] } }), budgets: { body: 30, tendency: 40 } })]]);
  budget.ctx.setTab("delivery"); await budget.ctx.openSettings();
  const stack = uiAll(budget.ctx.document.body).find((e) => e.className === "ac2-stack");
  assert.equal(stack.children.length, 4);
  assert.equal(stack["aria-label"], "일반 기억 100자, 비밀 50자, 신체 30자, 성향 40자");
  const settings = await u5Screen();
  await settings.budget();
  assert.equal(settings.f("ac2-cache-mon")["aria-checked"], "false");
  assert.ok(budget.calls.every((c) => c.method === "GET"));
  await settings.prep();
  const opts = settings.f("ac2-prep-mode").children;
  assert.deepStrictEqual(opts.map((o) => [o.value, settings.text(o)]), [["ai_jev", "AI + 판정 모델"], ["ai", "AI 전처리"], ["jev", "판정 모델(JEV) (권장)"], ["", "사용 안 함"]]);
  await settings.models();
  assert.equal(settings.f("ac2-prompt").value, "Default instructions including JSON shape");
  assert.equal(settings.f("ac2-pub-prompt").value, "Default guide rules");
  const mem = uiSim([["/v2/memories", OK({ total: 4, memories: ["open", "resumed", "missed", "fulfilled"].map((status, i) => ({ id: "M" + i, body: status, status, turn: 1, kind: "fact", mode: "의무", imp: 8 })) })]]);
  await mem.ctx.memoriesTab(mem.body);
  for (const [i, row] of mem.items().entries()) {
    await mem.btn("자세히", row).click();
    assert.match(uiText(row), new RegExp(i === 3 ? "상태, 이행 완료" : "상태, 미이행"));
    assert.doesNotMatch(uiText(row), /기한 경과/);
    await mem.btn("수정", row).click();
    assert.ok(!uiAll(row).some((e) => e["aria-label"] === "중요도"));
  }
  assert.ok([...s.calls, ...mem.calls, ...settings.calls.map((c) => ({ path: c.url, method: c.method }))].every((c) => c.method === "GET" && !/\/v2\/(?:lorebooks?|works?)/i.test(c.path)));
});

test("2.0 UI-V22: three-node system diagram and updater's Go recovery projection", async () => {
  const s = uiSim([
    ["/v2/system", OK({ host_latency_ms: 12, go_elapsed_ms: 8, db_latency_ms: 4, version: "running", database_version: "11.8.9", db_ready: true, database_compatible: false })],
    ["/v2/recovery", OK({ update: { status: "idle", update_available: false, apply_supported: false }, installed_version: "installed", running_version: "running",
      database_version: "11.8.9", database_compatible: false, missing_asset_reason: "fixture asset absent", rollback_eligible: true })],
    ["/v2/recovery/check", OK({ status: "ok", update_available: false, apply_supported: false, compatibility_status: "platform_asset_missing", compatibility_reason: "no package for platform" })],
  ]);
  s.ctx.setTab("system"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const nodes = uiAll(root).filter((e) => e.className === "ac2-node");
  assert.deepStrictEqual(nodes.map((e) => uiText(e.children.find((c) => c.tag === "b"))), ["RisuAI 호스트", "Go 백엔드", "MariaDB"]);
  assert.deepStrictEqual(uiAll(root).filter((e) => e.className === "ac2-link").map(uiText), ["12ms", "4ms"]);
  assert.match(uiText(nodes[1]), /처리 8ms/);
  // UI v3: 프로그램 업데이트 is in 설정 > 관리
  await uiNavButton(root, "관리").click(); await tick(5);
  const update = uiAll(root).find((e) => e.className === "ac2-box" && uiText(e.children[0]) === "프로그램 업데이트");
  assert.match(uiText(update), /설치 버전installed.*실행 중인 버전running.*설치된 버전과 실행 중인 버전이 달라요/);
  assert.match(uiText(update), /DB 버전11\.8\.9 \(지원하지 않음\)/);
  assert.match(uiText(update), /받을 파일이 없는 이유fixture asset absent.*롤백 가능예/);
  await s.btn("업데이트 확인", root).click();
  assert.match(uiText(update), /설치 버전installed.*실행 중인 버전running/);
  assert.match(uiText(update), /받을 파일이 없는 이유no package for platform.*롤백 가능예/);
  assert.doesNotMatch(uiText(update), /fixture asset absent/);
  assert.ok(!s.btn("지금 업데이트", root));
  assert.ok(s.calls.every((c) => c.method === "GET"));
});

test("2.0 UI-V22: active model input, prompt textarea and provider select survive runtime ticks", async (t) => {
  const requests = [];
  const settingsView = settingsFixture({
    models: { critic: { provider: "openai", model: "model-one" }, embedding: {}, providers: [{ id: "openai", label: "OpenAI" }, { id: "custom", label: "Custom" }], embed_providers: [] },
    critic_prompt: { content: "critic prompt" }, publisher_prompt: { content: "publisher prompt" },
  });
  const h = await u6Host({ hud: u6View(true), runtimeStatus: { chip: "generating" }, settingsDOM: true, route: (url, init) => {
    requests.push([url.pathname, init.method]);
    if (url.pathname === "/v2/settings" && init.method === "GET") return httpReply(settingsView);
  } });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToSection(h.frame, "AI 모델");
  const field = (id) => uiAll(h.frame).find((e) => e.id === id);
  for (const [id, tag, value] of [["ac2-model", "input", "draft model"], ["ac2-prompt", "textarea", "draft prompt"], ["ac2-cprov", "select", "custom"]]) {
    const control = field(id);
    assert.equal(control.tag, tag);
    for (let parent = control.parent; parent; parent = parent.parent) if (parent.tag === "details") parent.open = true;
    control.value = value;
    if (tag === "select") await control.listeners.change?.(); else await control.listeners.input?.();
    control.focus();
    assert.equal(h.document.activeElement, control);
    const before = requests.length;
    h.state.hud.turns[0].stages[1].elapsed_ms += 25;
    await h.fire();
    assert.strictEqual(field(id), control);
    assert.strictEqual(h.document.activeElement, control);
    assert.equal(control.value, value);
    assert.deepStrictEqual(requests.slice(before), [["/v2/runtime", "GET"]]);
  }
  assert.deepStrictEqual(h.warnings, []);
});

test("R2-JS: partial graph edges retain each Go awareness status and obligation count", async () => {
  const graph = {
    nodes: ["A", "B", "C", "D"].map((id) => ({ id, name: id, type: "person" })),
    edges: [{ from: "A", to: "B", shared: [], partial: ["M1", "M2"], concealment: [] }],
    records: [
      { id: "M1", kind: "fact", participants: ["A", "B"], person_awareness: { A: "partial", B: "full", C: "concealed", D: "absent" }, full_people: ["B"], partial_people: ["A"], hidden_people: ["C"], scene: "S" },
      { id: "M2", kind: "fact", participants: ["A", "B", "D"], full_people: ["A"], partial_people: ["B"], hidden_people: ["C"], scene: "S" }
    ],
    current_scene: "S", open_obligations: 7
  };
  const s = uiSim([["/v2/memories/graph", () => OK(graph)]]);
  s.ctx.setSub("graph"); await s.ctx.memoriesTab(s.body); await tick(5);
  const all = () => uiAll(s.body);
  assert.match(uiText(s.body), /미이행 약속7/);
  const edge = () => all().find((e) => e["data-graph"] === "edge");
  assert.match(edge()["aria-label"], /부분 인지 2건/);
  assert.doesNotMatch(edge()["aria-label"], /공유/);
  await edge().click();
  const row = (id) => all().find((e) => e.tag === "button" && uiText(e).includes("#" + id));
  assert.match(uiText(row("M1")), /A부분 인지B앎/);
  assert.match(uiText(row("M2")), /A앎B부분 인지/);
  const node = (id) => all().find((e) => e["data-graph"] === "node" && e["aria-label"] === id + " " + id);
  await node("C").click();
  assert.match(uiText(row("M1")), /모름\(비밀\)/);
  await node("D").click();
  assert.match(uiText(row("M2")), /모름\(부재\)/);
  await (await uiGraphOpt(s, (e) => e.id === "ac2-graph-scene")).click();
  assert.match(edge()["aria-label"], /부분 인지 2건/);
});

test("R2-JS: RAM and timing poll values update inside the same dashboard nodes", async (t) => {
  const h = await u6Host({ hud: u6View(true), settingsDOM: true, runtimeStatus: { chip: "generating" },
    runtimeTiming: { total_ms: 30, residual_ms: 4, stages: [{ key: "delivery", elapsed_ms: 26 }] },
    runtimeMemory: { combined_working_set_bytes: 104857600, combined_private_bytes: 83886080,
      processes: [{ role: "ac2", pid: 11, working_set_bytes: 104857600, private_bytes: 83886080 }] },
    route: (url) => url.pathname === "/v2/system" ? httpReply({ db_ready: true, database_version: "fixture" }) : undefined });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  // UI v3: the running state is read in 자세한 기록 when its fold is opened
  await uiToRecord(h.frame);
  await uiOpenFold(h.frame, UI_OPS_FOLD);
  const all = () => uiAll(h.frame);
  const details = all().find((e) => e.tag === "details" && uiText(e.children[0]) === "시스템 정보");
  details.open = true; await details.listeners.toggle();
  const container = details.parent.parent.parent;
  const originalChildren = container.children.slice();
  const ramText = all().find((e) => e.tag === "b" && uiText(e) === "100.0 MiB / 1 GB");
  const meter = all().find((e) => e["aria-label"] === "RAM 10%");
  const timing = all().find((e) => e.tag === "b" && uiText(e) === "총 30ms");
  const button = all().find((e) => e.tag === "button" && uiText(e) === "새로고침" && container.contains(e));
  button.focus();
  for (const [amount, ms] of [[200, 60], [300, 90]]) {
    const memory = h.state.runtimeMemory;
    memory.combined_working_set_bytes = amount * 1048576;
    memory.combined_private_bytes = (amount - 20) * 1048576;
    memory.processes[0].working_set_bytes = memory.combined_working_set_bytes;
    memory.processes[0].private_bytes = memory.combined_private_bytes;
    h.state.runtimeTiming = { total_ms: ms, residual_ms: 5, stages: [{ key: "delivery", elapsed_ms: ms - 5 }] };
    h.state.hud.turns[0].stages[0].elapsed_ms = ms;
    await h.fire();
    assert.deepStrictEqual(container.children, originalChildren);
    assert.ok(details.open && details.isConnected);
    assert.match(uiText(details), /fixture/);
    assert.strictEqual(h.document.activeElement, button);
    assert.strictEqual(uiText(ramText), amount + ".0 MiB / 1 GB");
    assert.strictEqual(uiText(timing), "총 " + ms + "ms");
    assert.strictEqual(meter["aria-label"], "RAM " + Math.round(amount * 1048576 / 10000000) + "%");
    assert.match(uiText(container), new RegExp("ac2 \\(PID 11\\)" + amount + "\\.0 MiB, Private " + (amount - 20) + "\\.0 MiB"));
    assert.match(uiText(container), new RegExp("주입" + (ms - 5) + "ms"));
  }
});

test("R2-JS: chat cards render Go secret counts/activity and reject stale comparisons", async () => {
  const chats = { chats: CHATS.chats.map((c, i) => ({ ...c, secret_count: i, sparkline: [0, 2, 4] })) };
  const side = (id) => ({ chat_id: id, turns: 1, memories: { total: 0, event: 0, fact: 0, view: 0 }, names: 0, originals: [], memory_preview: [] });
  let finish;
  const s = uiSim([["/v2/chats", OK(chats)], ["/v2/chats/attach", OK({ chats: [] })],
    ["/v2/chats/compare", (_, url) => url.includes("left_chat_id=B&") ? new Promise((r) => { finish = () => r(OK({ left: side("B"), right: side("A") })); }) : OK({ left: side("Cxxxxxxxxx"), right: side("A") })], COLD_IDLE]);
  await s.ctx.chatsTab(s.body, () => {});
  // UI v3: one card at a time
  const cards = [];
  for (const [i, name] of ["두 번째", "첫 채팅", "채팅 Cxxxxxxx"].entries()) {
    cards.push(await uiChatOpen(s, name));
    assert.match(uiText(cards[i]), new RegExp("비밀 ?" + i));
  }
  const [first, , third] = cards;
  const bars = uiAll(first).find((e) => e["aria-label"] === "최근 활동 0, 2, 4");
  assert.deepStrictEqual(bars.children.map((e) => e.style.match(/height:(.*)/)[1]), ["0%", "50%", "100%"]);
  const card = await uiChatOpen(s, "두 번째");
  const old = s.btn("지금 채팅과 비교", card).click();
  await tick(5);
  await uiChatOpen(s, "채팅 Cxxxxxxx");
  await s.btn("지금 채팅과 비교", uiChatCard(s)).click();
  finish(); await old;
  assert.match(uiText(uiChatCard(s)), /이 채팅, 채팅 Cxxxxxxx/);
  assert.doesNotMatch(uiText(s.body), /이 채팅, 리나 \/ 두 번째|비교하는 중/, "the late answer of the card left behind is not drawn");
});

const GIVEN_BODY = [
  { kind: "body_fact", person: "리나", line: "- body 리나 [calculated, private]: on Day 5 cycle day 6 (model start); period now; phase menstrual",
    payload: "[calculated, private]: on Day 5 cycle day 6 (model start); period now; phase menstrual" },
  { kind: "body_tendency", person: "리나", line: "- body tendency 리나 [felt by her]: menstrual (cycle day 6) — cramps (mild), fatigue",
    payload: "[felt by her]: menstrual (cycle day 6) — cramps (mild), fatigue" },
  // Go's body.PendingLine, as sent
  { kind: "body_note", line: "- body note: the latest reply is not read yet; the days it moved on and the body events in it are not counted in these lines, so follow the reply where they differ" }];

test("this turn: the body lines put in show after the memories, not counted as memories, each with its line as sent", async () => {
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, body_lines: GIVEN_BODY })]]);
  await s.ctx.turnTab(s.body);
  assert.ok(uiText(s.body).includes("기억 2개와 몸 상태 3줄을 넣었어요"), "the count tells memories and body lines apart");
  uiRecordPart(s.body, "고른 과정");
  const t = uiText(s.body);
  assert.ok(t.includes("넣은 기억 2개"), "the heading counts memories only");
  await s.btn("보기", s.items()[1]).click(); // the secret memory waits behind the veil
  assert.ok(t.includes("넣은 순서대로예요. 기억은 아니지만 신체 항목 3건도 함께 들어갔어요."), t);
  for (const pill of ["전체 5", "사실 1", "주관 1", "신체 3"]) assert.ok(s.btn(pill), pill);
  const rows = s.items().map(uiText);
  assert.strictEqual(rows.length, 5);
  assert.ok(rows[0].includes("리나는 매일 밤 보고한다") && rows[1].includes("카일은 왕자다"), "memories first, as the block");
  assert.ok(rows[2].includes("월경기") && rows[2].includes("기준 날짜") && rows[2].includes("월경 중") && rows[2].includes("신체 상태") && rows[2].includes("리나, 신체 상태 (기억 아님)"), rows[2]);
  assert.ok(rows[3].includes("월경기 (6일차)") && rows[3].includes("생리통 (가벼움)") && rows[3].includes("피로감") && rows[3].includes("몸 변화 성향 (기억 아님)"), rows[3]);
  assert.ok(rows[4].includes("직전 응답의 신체 변화는 아직 반영 전이에요") && rows[4].includes("신체 안내 (기억 아님)") && !rows[4].includes("리나"), rows[4]);
  for (const row of rows.slice(2)) assert.ok(!row.includes("- body"), "the line as sent stays shut: " + row);
  // 원문 보기 shows the exact line, and shuts again
  await s.btn("원문 보기", s.items()[3]).click();
  assert.ok(uiAll(s.items()[3]).some((e) => uiText(e) === GIVEN_BODY[1].line && (" " + e.className + " ").includes(" ac2-panel ")));
  await s.btn("원문 닫기", s.items()[3]).click();
  assert.ok(!uiText(s.items()[3]).includes("- body tendency"));
  // 신체 shows the body lines only, a memory kind shows its memories only
  await s.btn("신체 3").click();
  assert.strictEqual(s.items().length, 3);
  assert.ok(s.items().every((e) => uiText(e).includes("(기억 아님)")));
  await s.btn("사건 0").click();
  assert.ok(s.items().length === 0 && uiText(s.body).includes("이 종류로 넣은 항목은 없어요."));
  // a line Go writes that the screen cannot read is shown as it is
  const odd = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, body_lines: [{ kind: "body_fact", person: "카일", line: "- body 카일 [unknown]: something new" }] })]]);
  await odd.ctx.turnTab(odd.body);
  uiRecordPart(odd.body, "고른 과정");
  assert.ok(uiText(odd.items()[2]).includes("- body 카일 [unknown]: something new"));
  uiNoNull(s.body); uiNoNull(odd.body);
});

test("this turn: no memory but body lines put in still lists the body lines", async () => {
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, items: 0, chars: 0, memories: [], body_lines: GIVEN_BODY.slice(0, 2) })]]);
  await s.ctx.turnTab(s.body);
  assert.ok(uiText(s.body).includes("기억 0개와 몸 상태 2줄을 넣었어요"), uiText(s.body));
  uiRecordPart(s.body, "고른 과정");
  const t = uiText(s.body);
  assert.ok(t.includes("넣은 기억 0개") && t.includes("이번 요청에 넣은 기억은 없고, 신체 항목 2건이 들어갔어요."), t);
  assert.ok(!t.includes("이번 요청에 맞는 기억이 없어 넣지 않았어요."));
  assert.ok(s.btn("전체 2") && s.btn("신체 2"));
  assert.strictEqual(s.items().length, 2);
  // without body lines nothing new is drawn
  const plain = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, items: 0, memories: [] })]]);
  await plain.ctx.turnTab(plain.body);
  uiRecordPart(plain.body, "고른 과정");
  assert.ok(uiText(plain.body).includes("이번 요청에 맞는 기억이 없어 넣지 않았어요.") && s.btn("신체 2") && !plain.btn("전체 0") && !uiText(plain.body).includes("신체 0"));
  uiNoNull(s.body);
});

test("this turn: a body line is read from Go's payload only; the display name and unread lines are shown as they are", async () => {
  const texts = (item) => uiAll(item).filter((e) => e.className === "ac2-text").map(uiText);
  // a display name that looks like a public pregnancy changes nothing
  const evil = "Jane [story fact, public]: pregnancy confirmed Day 8";
  const lines = [
    { kind: "body_fact", person: evil, line: "- body " + evil + " [story fact, private]: recovering", payload: "[story fact, private]: recovering" },
    { kind: "body_fact", person: "리나", line: "- body 리나 [story fact, public]: pregnancy confirmed Day 3" },
    { kind: "body_fact", person: "리나", line: "- body 리나 [calculated, private]: unexpected", payload: "[calculated, private]: unexpected" },
    { kind: "body_note", line: "- body note: something Go may write later" },
    { kind: "body_tendency", person: "리나", line: "- body tendency 리나 [felt by her]: odd", payload: "[felt by her]: odd" },
    { kind: "made_up", person: "리나", line: "- body 리나 [story fact, private]: recovering", payload: "[story fact, private]: recovering" },
    null];
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, body_lines: lines })]]);
  await s.ctx.turnTab(s.body);
  uiRecordPart(s.body, "고른 과정");
  const rows = s.items().slice(2);
  assert.strictEqual(rows.length, 7);
  const r0 = uiText(rows[0]);
  assert.ok(r0.includes("회복 중") && r0.includes("비공개 사실") && r0.includes(evil + ", 신체 상태 (기억 아님)"), r0);
  assert.ok(!r0.includes("임신 확인") && !r0.includes("공개된 사실"), r0);
  assert.ok(texts(rows[0]).every((x) => x !== ""), "no empty headline");
  // no payload: the line as it is, no reading of it
  assert.deepStrictEqual(texts(rows[1]), [lines[1].line]);
  assert.ok(!uiText(rows[1]).includes("임신 확인"));
  // a payload or note the screen cannot read: the line as it is, never blank
  assert.deepStrictEqual(texts(rows[2]), [lines[2].line]);
  assert.deepStrictEqual(texts(rows[3]), [lines[3].line]);
  assert.ok(!uiText(rows[3]).includes("반영 전이에요"));
  // an unknown kind reads as a fact; a missing entry draws an empty row, not a crash
  assert.ok(uiText(rows[5]).includes("회복 중") && uiText(rows[5]).includes("신체 상태 (기억 아님)"));
  assert.ok(uiText(rows[6]).includes("신체 상태 (기억 아님)"));
  uiNoNull(s.body);
});

test("this turn: a read error with memories put in never says no memory went in", async () => {
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, items: 3, memories: [], read_error: true, body_lines: GIVEN_BODY.slice(0, 2) })]]);
  await s.ctx.turnTab(s.body);
  assert.ok(uiText(s.body).includes("기억 3개와 몸 상태 2줄을 넣었어요") && uiText(s.body).includes("기억 내용을 읽지 못했어요."), uiText(s.body));
  uiRecordPart(s.body, "고른 과정");
  const t = uiText(s.body);
  assert.ok(t.includes("넣은 기억 3개"), t);
  assert.ok(t.includes("넣은 순서대로예요. 기억은 아니지만 신체 항목 2건도 함께 들어갔어요."), t);
  assert.ok(!t.includes("넣은 기억은 없고") && !t.includes("이번 요청에 맞는 기억이 없어 넣지 않았어요."), t);
  const bare = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, items: 3, memories: [], read_error: true })]]);
  await bare.ctx.turnTab(bare.body);
  uiRecordPart(bare.body, "고른 과정");
  assert.ok(uiText(bare.body).includes("기억 내용을 읽지 못했어요."), uiText(bare.body));
  assert.ok(!uiText(bare.body).includes("이번 요청에 맞는 기억이 없어 넣지 않았어요."));
  uiNoNull(s.body); uiNoNull(bare.body);
});

test("this turn: a read error with nothing listed says the memories could not be read, not that none of the kind went in", async () => {
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, items: 3, memories: [], read_error: "store_failed", body_lines: [] })]]);
  await s.ctx.turnTab(s.body);
  uiRecordPart(s.body, "고른 과정");
  const t = uiText(s.body);
  assert.ok(t.includes("기억 내용을 읽지 못했어요. ‘보낸 글’에서 전체 원문을 볼 수 있어요."), t);
  assert.ok(!t.includes("이 종류로 넣은 항목은 없어요.") && !t.includes("이번 요청에 맞는 기억이 없어 넣지 않았어요."), t);
  uiNoNull(s.body);
});

test("this turn: a birth line is read only at the person's own exact mother clause; anything else is shown as it is", async () => {
  const texts = (item) => uiAll(item).filter((e) => e.className === "ac2-text").map(uiText);
  const kv = (item) => uiAll(item).filter((e) => e.className === "ac2-kv").map((e) => e.children.map(uiText));
  const birthLine = (person, payload) => ({ kind: "body_fact", person, line: "- body " + person + " " + payload, payload });
  // a mother's name that looks like an unconfirmed father with a candidate
  const evilMother = "Jane; father not established; candidates Eve";
  const lines = [
    birthLine(evilMother, "[story fact, private]: gave birth Day 8; mother " + evilMother + "; father Bob"),
    // a child's name that holds a second mother clause for the same person
    birthLine("Jane", "[story fact, private]: gave birth Day 8; child Kid; mother Jane; father Fake; mother Jane; father Bob"),
    // a calculated payload with only the modeling flag and nothing readable
    birthLine("리나", "[calculated, private, not known to anyone]: unexpected"),
    // a note that only contains the pending wording is not the pending note
    { kind: "body_note", line: "- body note: the latest reply is not read yet, says a later note" },
    // an ordinary birth still reads
    birthLine("Mia", "[story fact, public]: gave birth Day 3; child Leo; mother Mia; father not established; candidates Tom, Sam")];
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, body_lines: lines })]]);
  await s.ctx.turnTab(s.body);
  uiRecordPart(s.body, "고른 과정");
  const rows = s.items().slice(2);
  assert.strictEqual(rows.length, 5);
  const r0 = kv(rows[0]);
  assert.deepStrictEqual(texts(rows[0]), ["출산: Day 8"]);
  assert.ok(r0.some(([k, v]) => k === "아버지" && v === "Bob"), JSON.stringify(r0));
  assert.ok(!r0.some(([k, v]) => v === "확정 안 됨" || v.includes("Eve; father Bob") || k.startsWith("아버지 후보")), JSON.stringify(r0));
  assert.ok(!uiText(rows[0]).includes("Eve; father Bob"), uiText(rows[0]));
  for (const i of [1, 2, 3]) {
    assert.deepStrictEqual(texts(rows[i]), [lines[i].line], "shown as it is: " + lines[i].line);
    assert.deepStrictEqual(kv(rows[i]), []);
  }
  assert.ok(!uiText(rows[3]).includes("반영 전이에요"));
  const r4 = kv(rows[4]);
  assert.deepStrictEqual(texts(rows[4]), ["출산: Day 3, 아이 Leo"]);
  assert.ok(r4.some(([k, v]) => k === "아버지" && v === "확정 안 됨") && r4.some(([k, v]) => k.startsWith("아버지 후보") && v === "Tom, Sam"), JSON.stringify(r4));
  uiNoNull(s.body);
});

test("HUD stage time: only a finite, non-negative number is shown", () => {
  const ctx = vm.createContext({});
  vm.runInContext(SRC.match(/  const hudStageTime = .*\n/)[0] + "this.f = hudStageTime;", ctx);
  const cases = [[-1, "-"], [NaN, "-"], [Infinity, "-"], [null, "-"], [undefined, "-"], ["5", "-"], [0, "0ms"], [1.25, "1ms"], [9999, "9999ms"], [10000, "10.0s"], [9999.6, "10.0s"], [9999.4, "9999ms"], [28000, "28.0s"]];
  for (const [ms, want] of cases) assert.strictEqual(ctx.f(ms), want, String(ms));
});

test("dashboard flow: 고르기 leaves out the embedding, 서사 가이드 is its own step only when it ran, polls keep the same nodes", async (t) => {
  const timing = (narrative) => ({ total_ms: 4000 + narrative, residual_ms: 0,
    stages: [["observation", 40], ["retrieval", 860], ["preprocessing", 3000], ["narrative", narrative], ["delivery", 100]].map(([key, elapsed_ms]) => ({ key, elapsed_ms })) });
  // preprocessing on unless told otherwise: Go's record of the run
  const injection = (narrative, preprocess = { mode: "jev", ran: "jev" }) => ({ at: "2026-12-21T00:00:00Z", items: 3, total_ms: 4000, chars: 10, chars_max: 100, secret_chars: 0, secret_max: 50,
    stages: [{ name: "embed", ms: 660 }, { name: "body", ms: 16 }, { name: "select", ms: 184 }], ...(narrative ? { narrative } : {}), ...(preprocess ? { preprocess } : {}) });
  const h = await u6Host({ hud: u6View(true), settingsDOM: true, runtimeStatus: { chip: "generating", injection: injection(null) }, runtimeTiming: timing(0),
    route: (url) => url.pathname === "/v2/system" ? httpReply({ db_ready: true, database_version: "fixture" }) : undefined });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToOps(h.frame); // UI v3: the steps are read in 자세한 기록
  const all = () => uiAll(h.frame);
  const steps = () => all().filter((e) => e.tag === "button" && e.className.split(" ").includes("ac2-step"));
  const first = steps();
  assert.strictEqual(first.length, 6);
  const row = first[0].parent;
  const arrows = row.children.filter((c) => c.tag === "svg");
  assert.strictEqual(arrows.length, 5);
  const narr = first[4], narrArrow = arrows[3];
  const visible = () => steps().filter(uiShown);
  const summary = () => uiText(all().find((e) => e.className === "ac2-summary").children[0]);
  const chosen = () => steps().find((b) => b["aria-pressed"] === "true");
  const rowKids = row.children.slice();
  const sameNodes = () => steps().length === 6 && steps().every((b, i) => b === first[i]) && row.isConnected && row.children.length === rowKids.length && row.children.every((c, i) => c === rowKids[i]);
  // off: five steps, and they add up to the total
  assert.strictEqual(visible().length, 5);
  assert.ok(!uiShown(narrArrow) && arrows.filter(uiShown).length === 4);
  assert.deepStrictEqual(visible().map(uiText), ["관찰40ms", "임베딩660ms", "고르기200ms", "전처리3000ms", "주입100ms"]);
  // each step's exact ms, kept in its time's title whatever unit is shown
  const shownSum = () => visible().map((b) => Number(b.children.find((c) => c.tag === "b").title.match(/^(\d+)ms$/)[1])).reduce((a, b) => a + b, 0);
  assert.ok(all().some((e) => e.tag === "b" && uiText(e) === "총 4000ms"));
  assert.strictEqual(shownSum(), 4000);
  assert.strictEqual(uiText(chosen()), "전처리3000ms", "the slowest step is shown first");
  assert.doesNotMatch(summary(), /다섯 단계/);
  await first[1].click();
  assert.match(summary(), /^입력 임베딩 [^.]+\. 660ms 걸렸어요\.$/);
  // off, though Go timed its settings read: still five steps, no 서사 step
  h.state.runtimeTiming = timing(1);
  await h.fire();
  assert.ok(!uiShown(narr) && !uiShown(narrArrow) && visible().length === 5);
  h.state.runtimeTiming = timing(0);
  await h.fire();
  // a success is said only when Go recorded one
  const cases = [[{ level: "strong", guide: "made", kept: 11, guide_ms: 28000 }, "서사 가이드", /^서사 가이드\(강하게\) 11개를 만들었어요\. 28\.0s 걸렸어요\.$/],
    [{ level: "weak", guide: "no_budget", ai_calls: 0 }, "서사 가이드", /^서사 가이드: 예산 0\. 28\.0s 걸렸어요\.$/],
    [{ level: "weak", guide: "nothing_kept", guide_ms: 500 }, "서사 가이드", /^서사 가이드에서 근거 있는 항목이 없어 넣지 않았어요\. 28\.0s 걸렸어요\.$/],
    [{ input: "polish", input_result: "changed", input_ms: 9000 }, "입력 개선", /^입력을 다듬었어요\. 28\.0s 걸렸어요\.$/],
    [{ input: "blend", input_result: "unchanged", ai_calls: 0 }, "입력 개선", /^입력은 원문 그대로 유지했어요\. 28\.0s 걸렸어요\.$/],
    // two calls that ran side by side keep a time each, and no third one
    [{ level: "mid", guide: "ai_failed", input: "clarify", input_result: "changed", guide_ms: 28000, input_ms: 9000 }, "서사 지원",
      /^서사 가이드: AI 실패 \(28\.0s\), 입력을 다듬었어요 \(9000ms\)\. 두 호출은 동시에 실행됐어요\.$/]];
  for (const [n, label, said] of cases) {
    h.state.runtimeStatus.injection = injection(n);
    h.state.runtimeTiming = timing(28000);
    await h.fire();
    assert.ok(sameNodes(), "the same step and arrow nodes");
    assert.ok(uiShown(narr) && uiShown(narrArrow) && visible().length === 6);
    assert.strictEqual(uiText(narr), label + "28.0s");
    assert.ok(all().some((e) => e.tag === "b" && uiText(e) === "총 32.0s" && e.title === "32000ms"));
    await narr.click();
    assert.match(summary(), said);
    if (!/만들었어요|다듬었어요/.test(said.source)) assert.doesNotMatch(summary(), /만들었어요|다듬었어요/);
  }
  // shown steps add up to Go's total
  assert.strictEqual(shownSum(), 32000);
  // off again while 서사 is chosen: hidden, and the slowest step that ran is shown
  h.state.runtimeStatus.injection = injection(null);
  h.state.runtimeTiming = timing(0);
  await h.fire();
  assert.ok(sameNodes(), "the same step and arrow nodes");
  assert.ok(!uiShown(narr) && !uiShown(narrArrow) && visible().length === 5);
  assert.strictEqual(uiText(chosen()), "전처리3000ms");
  await first[5].click();
  assert.strictEqual(uiText(chosen()), "주입100ms");
  assert.strictEqual(summary(), "기억 3개를 요청에 넣었어요. 100ms 걸렸어요.");
  // Go's leftover after rounding each stage is said as such
  h.state.runtimeTiming = { ...timing(0), residual_ms: 3 };
  await h.fire();
  assert.strictEqual(summary(), "기억 3개를 요청에 넣었어요. 100ms 걸렸어요. 나머지 3ms (꺼진 단계 확인과 반올림 차이 포함).");
  // 전처리 reads Go's own record of the run
  h.state.runtimeStatus.injection = { ...injection(null), preprocess: { ran: "go", mode: "jev", fallback: "decision_failed" } };
  await h.fire();
  await first[3].click();
  assert.strictEqual(summary(), "전처리(판정 모델): 판정 모델 실패. 3000ms 걸렸어요.");
  h.state.runtimeStatus.injection = { ...injection(null), preprocess: { ran: "ai_jev", mode: "ai_jev" } };
  await h.fire();
  assert.strictEqual(summary(), "Go가 고른 후보를 전처리(AI + 판정 모델)했어요. 3000ms 걸렸어요.");
  // preprocessing off (no preprocess record) while Go timed both settings
  // reads: 전처리 says 꺼짐, 서사 stays hidden, and 주입's remainder takes
  // the 2ms so the shown steps still reconcile with the total
  h.state.runtimeStatus.injection = injection(null, null);
  h.state.runtimeTiming = { total_ms: 1002, residual_ms: 0,
    stages: [["observation", 40], ["retrieval", 860], ["preprocessing", 1], ["narrative", 1], ["delivery", 100]].map(([key, elapsed_ms]) => ({ key, elapsed_ms })) };
  await h.fire();
  assert.ok(sameNodes(), "the same step and arrow nodes");
  assert.ok(!uiShown(narr) && !uiShown(narrArrow) && visible().length === 5);
  assert.deepStrictEqual(visible().map(uiText), ["관찰40ms", "임베딩660ms", "고르기200ms", "전처리꺼짐", "주입100ms"]);
  assert.ok(first[3].className.split(" ").includes("ac2-off"), first[3].className);
  assert.strictEqual(first[3].title, "전처리 꺼짐");
  assert.strictEqual(summary(), "전처리 없이 Go가 고른 그대로 넣었어요.");
  await first[3].click();
  assert.strictEqual(summary(), "전처리 없이 Go가 고른 그대로 넣었어요.");
  assert.doesNotMatch(summary(), /전처리했어요|전처리\(/);
  await first[5].click();
  assert.strictEqual(summary(), "기억 3개를 요청에 넣었어요. 100ms 걸렸어요. 나머지 2ms (꺼진 단계 확인과 반올림 차이 포함).");
  const numeric = visible().map((b) => uiText(b).match(/(\d+)ms$/)).filter(Boolean).reduce((a, m) => a + Number(m[1]), 0);
  assert.strictEqual(numeric + 2, 1002);
});

// ---- UI polish: the dashboard's state card and first steps, the leave
// question, the slow-read notice and the shell's order and styles.
const uiButton = (root, label) => uiAll(root).find((e) => e.tag === "button" && uiText(e) === label && uiShown(e));
// the screen shown: the part of 설정 by its heading, any other screen by the name it tells a screen reader
const uiScreenTitle = (root) => {
  const part = uiAll(root).find((e) => e.className === "ac2-v3-setmain");
  return uiText(part ? uiAll(part).find((e) => e.tag === "h1") : uiAll(root).find((e) => e.className === "ac2-v3-sr"));
};
const uiKpi = (root, title) => uiAll(root).find((e) => e.className === "ac2-kpi" && uiAll(e).some((x) => x.tag === "h3" && uiText(x) === title));
const uiStartCard = (root) => uiAll(root).find((e) => e.tag === "section" && e["aria-label"] === "처음 시작하기" && uiShown(e));
const uiLeaveBar = (root) => uiAll(root).find((e) => e.className === "ac2-leave-slot").children[0];
const UI_LEAVE_TEXT = "저장하지 않은 변경이 있어요. 이동하면 입력한 내용이 사라져요.";
const uiDashRoute = (chats = []) => (url) => {
  if (url.pathname === "/v2/chats" || url.pathname === "/v2/chats/attach") return httpReply({ chats });
  if (url.pathname === "/v2/memories") return httpReply({ total: 0, memories: [] });
  if (url.pathname === "/v2/recovery") return httpReply({ update: { status: "idle" } });
};

test("dashboard: 최신 is said only when nothing stands in the way; each problem has a button to its screen, and the top bar's state follows the same chip", async (t) => {
  const generation = (chat = {}) => ({ critic: { provider: "openai" }, chat });
  const cases = [
    [{ chip: "no_critic", generation: { critic: {}, chat: {} } }, [], "평론가 필요", "warn", "기억을 만들 평론가 모델을 설정해 주세요", "설정하기", "AI 모델", "기억을 만들 모델이 없어요", "모델 설정 열기"],
    [{ chip: "embedding_failed", generation: generation() }, [], "임베딩 실패", "bad", "최근 순서로만 기억을 고르는 중이에요", "확인하기", "AI 모델", "임베딩이 실패했어요", "모델 설정 열기"],
    [{ chip: "given_up", generation: generation({ given_up: 2 }) }, [], "2턴 실패", "warn", "채팅의 지난 대화로 기억 만들기에서 다시 만들어요", "다시 만들기", "채팅 관리", "확인이 필요해요", "채팅 관리 열기"],
    [{ chip: "done", generation: generation() }, [{ turn: 3, state: "failed", retry: false }], "오류 1건", "warn", "실패한 턴을 확인해 주세요", "채팅 보기", "채팅 관리", "", ""],
    [{ chip: "done", generation: generation() }, [], "최신", "ok", "실패한 턴 없음", "", "", "잘 기억하고 있어요", ""]];
  for (const [runtimeStatus, failures, big, tone, sub, button, screen, topText, topButton] of cases) {
    const h = await u6Host({ hud: { ...u6View(false), failures }, settingsDOM: true, runtimeStatus, route: uiDashRoute() });
    t.after(h.close);
    await h.settings.find((s) => s.id === "ac2-settings").fn();
    await uiToOps(h.frame); // UI v3: the state card is in 자세한 기록
    const card = uiKpi(h.frame, "기억 반영");
    const said = uiAll(card).find((e) => e.className === "ac2-big ac2-t-" + tone);
    assert.strictEqual(said && uiText(said), big);
    assert.ok(uiText(card).includes(sub), uiText(card));
    if (big !== "최신") assert.ok(!uiText(card).includes("최신"), uiText(card));
    // the top bar's state, on every screen
    const top = () => uiAll(h.frame).find((e) => e.className === "ac2-v3-status");
    if (topText) assert.deepStrictEqual([uiText(top()), top()["data-tone"]], [topText, tone], big);
    const buttons = uiAll(card).filter((e) => e.tag === "button");
    assert.deepStrictEqual(buttons.map(uiText), button ? [button] : []);
    if (!button) continue;
    await buttons[0].click(); await tick(5);
    assert.strictEqual(uiScreenTitle(h.frame), screen, big + ": the button's screen");
    if (!topButton) continue;
    await uiNavButton(h.frame, "홈").click();
    assert.strictEqual(uiScreenTitle(h.frame), "홈");
    await top().click(); await tick(5);
    const jump = uiButton(uiAll(h.frame).find((e) => e.role === "dialog" && e["aria-label"] === "기억 상태"), topButton);
    await jump.click(); await tick(5);
    assert.strictEqual(uiScreenTitle(h.frame), screen, big + ": the top bar's way to the screen");
  }
  assert.ok(SRC.includes("다시 시도를 다 쓴 턴이 있어요, 채팅 → 지난 대화로 기억 만들기에서 다시 만들어요"));
});

test("dashboard: without the backend, 연결 설정 열기 and the first steps lead to the connection screen", async (t) => {
  const h = await u6Host({ hud: u6View(false), settingsDOM: true,
    route: (url) => url.pathname === "/v2/runtime" ? httpReply({ code: "store_failed" }, 500) : uiDashRoute()(url) });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  // UI v3: the home says so, with a way to ask again and one to the connection
  assert.ok(uiText(h.frame).includes("백엔드에 연결할 수 없어요"));
  const again = uiButton(h.frame, "다시 연결");
  assert.ok(again && again.className.includes("ac2-primary") && uiButton(again.parent, "연결 설정 열기"));
  const top = uiAll(h.frame).find((e) => e.className === "ac2-v3-status");
  assert.ok(uiShown(top) && uiText(top) === "백엔드에 연결할 수 없어요" && top["data-tone"] === "bad");
  await uiButton(h.frame, "연결 설정 열기").click();
  assert.strictEqual(uiScreenTitle(h.frame), "연결");
  // the running state in 자세한 기록 has the first steps
  await uiToOps(h.frame);
  const open = uiButton(h.frame, "연결 설정 열기");
  assert.ok(open && open.className.includes("ac2-primary") && open.parent.children.some((e) => uiText(e) === "새로고침"));
  const card = uiStartCard(h.frame);
  assert.ok(card, "the first steps");
  assert.deepStrictEqual(uiAll(card).filter((e) => e.className.split(" ")[0] === "ac2-tag").map(uiText), ["필요", "확인 전", "확인 전", "확인 전"], "what the backend did not say is not claimed");
  assert.ok(!uiButton(card, "닫기"));
  await open.click();
  assert.strictEqual(uiScreenTitle(h.frame), "연결");
});

// ---- 2.1 wave 3: the host relay's capacity and end, connection notes, the
// fake providers and the ingest recording
const relayHeld = (init) => new Promise((resolve, reject) => init.signal.addEventListener("abort", () => reject(new Error("aborted")), { once: true }));
const relayRunning = (url) => url.searchParams.get("running").split(",").filter(Boolean); // the jobs a poll says are run
const untilTrue = async (done, why) => { for (let i = 0; i < 300 && !done(); i++) await tick(10); assert.ok(done(), why); };
const RELAY_MODELS = { critic: { provider: "risuai_host", model: "otherAx" }, embedding: {}, providers: [{ id: "openai", label: "OpenAI" }], host_provider: { id: "risuai_host" } };

test("2.1 M-107/M-108: four stalled streams stop the polling, not the next job; at their deadline each reader and slot is let go once and a late answer is not counted as done", async (t) => {
  const polls = [], completions = [], cancelled = [], streams = [];
  let running = 0, most = 0;
  const h = await u6Host({ hud: u6View(false), settingsDOM: true,
    hostMethods: { async runLLMModel() {
      const i = streams.length;
      if (i === 4) return { type: "success", result: "after them" };
      most = Math.max(most, ++running);
      const stream = new ReadableStream({ start(c) { c.enqueue({ 0: "a part" }); }, cancel() { running--; cancelled.push(i); } });
      streams.push(stream);
      return { type: "streaming", result: stream };
    } },
    route: (url, init) => {
      switch (url.pathname) {
        case "/v2/settings/models": return httpReply(RELAY_MODELS);
        case "/v2/settings/decision": return httpReply({ provider: "", providers: [] });
        case "/v2/settings/preprocess": return httpReply({ ai_own: false, ai: {}, modes: [{ id: "", label: "끔" }] });
        case "/v2/settings/narrative": return httpReply({ ai_own: false, ai: {} });
        case "/host-relay/poll": {
          if (relayRunning(url).length === 4) return relayHeld(init); // tells it is there, asks for no job
          const n = polls.push(init.signal);
          if (n > 5) return relayHeld(init);
          // the deadline as a device with a wrong clock would read it: the time left counts
          return httpReply({ id: "job-" + n, boot_id: JSON.parse(init.body).boot_id, prompt: "p" + n, deadline: "2001-01-01T00:00:00Z", remaining_ms: n <= 4 ? 300 : 60000 });
        }
        case "/host-relay/complete": {
          const b = JSON.parse(init.body);
          completions.push(b);
          return httpReply({ accepted: b.ok });
        }
      }
    } });
  t.after(h.close);
  await untilTrue(() => streams.length === 4, "four jobs run");
  await tick(30);
  assert.deepStrictEqual([polls.length, completions.length], [4, 0], "no fifth job is asked for while none could run");
  await untilTrue(() => completions.length === 5 && polls.length === 6, "the jobs end and the next one runs");
  assert.strictEqual(most, 4);
  assert.deepStrictEqual(cancelled.sort(), [0, 1, 2, 3], "each stream cancelled once");
  assert.ok(streams.every((s) => !s.locked), "the readers' locks are let go");
  assert.deepStrictEqual(completions.filter((b) => !b.ok).map((b) => [b.id, b.content, b.error]).sort(), [1, 2, 3, 4].map((n) => ["job-" + n, "", "relay_deadline"]));
  assert.deepStrictEqual(completions.filter((b) => b.ok).map((b) => [b.id, b.content]), [["job-5", "after them"]]);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToSection(h.frame, "AI 모델");
  await afterTasks();
  assert.match(uiText(h.frame), /처리 1건, 시간이 지나 쓰지 못한 답 4건/);
});

test("2.1 F04: a full plugin goes on telling that it is there; the jobs the backend cancels are let go at once and the next job runs", async (t) => {
  const asked = [], beats = [], completions = [], cancelled = [], streams = [];
  let tell;
  const h = await u6Host({ hud: u6View(false),
    hostMethods: { async runLLMModel() {
      const i = streams.length;
      if (i === 4) return { type: "success", result: "after them" };
      streams.push(new ReadableStream({ start(c) { c.enqueue({ 0: "a part" }); }, cancel() { cancelled.push(i); } }));
      return { type: "streaming", result: streams[i] };
    } },
    route: (url, init) => {
      if (url.pathname === "/v2/settings/models") return httpReply({ critic: { provider: "risuai_host" } });
      if (url.pathname === "/host-relay/poll") {
        const running = relayRunning(url);
        if (running.length === 4) {
          // held a while, then answered: it polls again; the next one is told
          if (beats.push(running) < 3) return tick(20).then(() => httpReply(null, 204));
          return new Promise((resolve) => { tell = (ids) => resolve(httpReply({ cancelled_ids: ids })); });
        }
        const n = asked.push(running);
        return n > 5 ? relayHeld(init) : httpReply({ id: "job-" + n, prompt: "p" + n, remaining_ms: 60000 });
      }
      if (url.pathname === "/host-relay/complete") { completions.push(JSON.parse(init.body)); return httpReply({ accepted: true }); }
    } });
  t.after(h.close);
  await untilTrue(() => tell, "a full plugin polls on");
  const four = ["job-1", "job-2", "job-3", "job-4"];
  assert.deepStrictEqual(beats, [four, four, four], "each poll tells the jobs it runs");
  assert.deepStrictEqual([asked.length, cancelled.length, completions.length], [4, 0, 0]);
  tell(four);
  await untilTrue(() => completions.length === 1 && asked.length === 6, "the next job runs");
  assert.deepStrictEqual(cancelled.sort(), [0, 1, 2, 3], "each stream cancelled once");
  assert.ok(streams.every((s) => !s.locked), "the readers' locks are let go");
  assert.deepStrictEqual(asked[4], [], "the next poll tells that the slots are free");
  assert.deepStrictEqual(completions.map((b) => [b.id, b.ok, b.content]), [["job-5", true, "after them"]], "nothing is sent for a job nobody waits for");
});

test("2.1 F04: one of the running jobs cancelled ends alone; a slot free by itself ends the full plugin's poll at once", async (t) => {
  const asked = [], beats = [], completions = [], cancelled = [], signals = [];
  const answers = [];
  const h = await u6Host({ hud: u6View(false),
    hostMethods: { runLLMModel: () => new Promise((resolve) => answers.push(resolve)) },
    route: (url, init) => {
      if (url.pathname === "/v2/settings/models") return httpReply({ critic: { provider: "risuai_host" } });
      if (url.pathname === "/host-relay/poll") {
        const running = relayRunning(url);
        if (running.length === 4) {
          signals.push(init.signal);
          return beats.push(running) === 1 ? httpReply({ cancelled_ids: ["job-2"] }) : relayHeld(init);
        }
        const n = asked.push(running);
        return n > 5 ? relayHeld(init) : httpReply({ id: "job-" + n, prompt: "p" + n, remaining_ms: 60000 });
      }
      if (url.pathname === "/host-relay/complete") { completions.push(JSON.parse(init.body)); return httpReply({ accepted: true }); }
    } });
  t.after(h.close);
  await untilTrue(() => beats.length === 2, "the slot of the cancelled job is used again");
  assert.deepStrictEqual(asked[4], ["job-1", "job-3", "job-4"]);
  assert.deepStrictEqual(beats[1], ["job-1", "job-3", "job-4", "job-5"]);
  assert.strictEqual(completions.length, 0);
  // the host answers the cancelled job after all: its stream is let go
  answers[1]({ type: "streaming", result: new ReadableStream({ cancel() { cancelled.push("late"); } }) });
  await untilTrue(() => cancelled.length === 1, "the late stream is cancelled");
  assert.strictEqual(completions.length, 0);
  answers[0]({ type: "success", result: "one" });
  await untilTrue(() => asked.length === 6 && completions.length === 1, "a job is asked for as soon as a slot is free");
  assert.ok(signals[1].aborted, "the poll of the full plugin is ended");
  assert.deepStrictEqual(asked[5], ["job-3", "job-4", "job-5"]);
  assert.deepStrictEqual(completions.map((b) => [b.id, b.ok, b.content]), [["job-1", true, "one"]]);
});

test("2.0.x relay: a full plugin sends no poll the backend would answer with a fifth job, and asks again once a slot is free", async (t) => {
  const polls = [], signals = [], completions = [], answers = [];
  const h = await u6Host({ hud: u6View(false),
    hostMethods: { runLLMModel: () => new Promise((resolve) => answers.push(resolve)) },
    route: (url, init) => {
      if (url.pathname === "/v2/settings/models") return httpReply({ critic: { provider: "risuai_host" } });
      if (url.pathname === "/host-relay/poll") {
        // as 2.0: ?running= is not read, a job has no remaining_ms
        const n = polls.push(relayRunning(url));
        signals.push(init.signal);
        return n > 5 ? relayHeld(init) : httpReply({ id: "job-" + n, prompt: "p" + n, deadline: new Date(Date.now() + 60000).toISOString() });
      }
      if (url.pathname === "/host-relay/complete") { completions.push(JSON.parse(init.body)); return httpReply({ accepted: true }); }
    } });
  t.after(h.close);
  await untilTrue(() => answers.length === 4, "four jobs run");
  await tick(80);
  assert.strictEqual(polls.length, 4, "no poll while every slot is taken");
  answers[1]({ type: "success", result: "two" });
  await untilTrue(() => answers.length === 5, "the free slot takes the fifth job");
  assert.deepStrictEqual(polls[4], ["job-1", "job-3", "job-4"]);
  await tick(80);
  assert.strictEqual(polls.length, 5, "full again: no poll");
  assert.ok(signals.every((s) => !s.aborted), "no poll that may have leased a job was ended");
  assert.deepStrictEqual(completions.map((b) => [b.id, b.ok, b.content]), [["job-2", true, "two"]]);
});

test("2.0.x relay: what is known of the backend's polls is forgotten with another address or token only", async () => {
  const { s, A } = await updateOnRealConnection();
  const relay = vm.runInContext("relay", s.ctx);
  for (const [next, kept] of [[A, true], [{ ...A, url: "http://backend-b" }, false], [{ url: "http://backend-b", token: "token-b" }, false]]) {
    relay.runningAware = true;
    await s.ctx.saveConn(next);
    assert.strictEqual(relay.runningAware, kept, JSON.stringify(next));
  }
});

test("2.1 relay: what the connection used before still answers changes nothing of the new one", async () => {
  const A = { url: "http://backend-a", token: "token-a" }, B = { url: "http://backend-b", token: "token-b" };
  const cases = [["a job", { ok: true, status: 200, json: { id: "a-2", prompt: "late", remaining_ms: 60000 } }, [[A.url, "a-2", false, "relay_stopped"]]],
    ["cancelled jobs", { ok: true, status: 200, json: { cancelled_ids: ["a-1"] } }, []],
    ["a failure", { ok: false, kind: "connect_failed" }, []]];
  for (const [why, late, stopped] of cases) {
    const calls = [], runs = [], errors = [];
    const ctx = vm.createContext({ AbortController, setTimeout, clearTimeout, unloaded: false, BOOT_ID: "boot", store: null,
      arg: async (k, fallback) => fallback, offlineReset() {}, offlineSeen() {}, recordPluginError: (e) => errors.push(e), fingerprint: (s) => ({ len: s.length, h: s }),
      api: { safeLocalStorage: { getItem: async () => JSON.stringify(A), setItem: async () => {} }, runLLMModel: () => new Promise((resolve) => runs.push(resolve)) },
      bridgeOnce: (path, init, over) => new Promise((answer) => calls.push({ path, init, url: over && over.url, answer })) });
    vm.runInContext(SRC.slice(SRC.indexOf("  const RELAY_SLOTS"), SRC.indexOf("  await restoreCacheMonitor();")) +
      SRC.slice(SRC.indexOf("  const CONN_KEY"), SRC.indexOf("  // Short content fingerprint")), ctx);
    const relay = vm.runInContext("relay", ctx);
    const polls = () => calls.filter((c) => c.path.startsWith("/host-relay/poll"));
    const completed = () => calls.filter((c) => c.path === "/host-relay/complete");
    const told = () => completed().map((c) => { const b = JSON.parse(c.init.body); return [c.url, b.id, b.ok, b.error]; });
    relay.wanted = true;
    const loop = ctx.relayLoop();
    await untilTrue(() => polls().length === 1, why);
    polls()[0].answer({ ok: true, status: 200, json: { id: "a-1", prompt: "one", remaining_ms: 60000 } });
    await untilTrue(() => polls().length === 2 && runs.length === 1, why);
    assert.deepStrictEqual([polls()[1].url, polls()[1].path, relay.runningAware], [A.url, "/host-relay/poll?running=a-1", true], why);
    await ctx.saveConn(B);
    assert.ok(polls()[1].init.abort.aborted, why + ": the old poll is ended");
    polls()[1].answer(late);
    await untilTrue(() => polls().length === 3, why + ": the new backend is polled at once");
    assert.deepStrictEqual([polls()[2].url, polls()[2].path], [B.url, "/host-relay/poll?running="], why);
    assert.deepStrictEqual([relay.runningAware, relay.error, runs.length], [false, "", 1], why);
    assert.deepStrictEqual(told(), stopped, why);
    // A's running job was not cancelled; its answer goes to A and counts for nothing here
    runs[0]({ type: "success", result: "done" });
    await untilTrue(() => completed().length === stopped.length + 1, why);
    assert.deepStrictEqual(told().at(-1), [A.url, "a-1", true, ""], why);
    completed().at(-1).answer({ ok: false, code: "gone" });
    await tick(10);
    assert.deepStrictEqual([relay.error, relay.jobs, relay.late], ["", 0, 0], why);
    ctx.relayStop();
    polls()[2].answer({ ok: false, kind: "connect_failed" });
    await loop;
    assert.deepStrictEqual(errors, [], why);
  }
});

// The relay on the real saveConn, bridge, bridgeOnce and offline circuit; only
// the host's fetch, model and timers (waits: the relay's backoffs) are the test's.
function relayOnRealBridge(A) {
  const sent = [], runs = [], waits = [];
  const ctx = vm.createContext({ AbortController, URL, clearTimeout, unloaded: false, BOOT_ID: "boot", store: null, FETCH_TIMEOUT_MS: 8000,
    setTimeout: (fn, ms) => { if ([4000, 8000, 16000, 32000].includes(ms)) waits.push({ ms, fn }); const timer = setTimeout(fn, ms); timer.unref(); return timer; },
    arg: async (k, fallback) => fallback, recordPluginError() {}, fingerprint: (s) => ({ len: s.length, h: s }),
    api: { safeLocalStorage: { getItem: async () => JSON.stringify(A), setItem: async () => {} }, runLLMModel: () => new Promise((resolve) => runs.push(resolve)),
      nativeFetch: (url, init) => new Promise((resolve, reject) => { const u = new URL(url); sent.push({ origin: u.origin, path: u.pathname, body: JSON.parse(init.body), resolve, reject }); }) } });
  vm.runInContext(SRC.slice(SRC.indexOf("  const RELAY_SLOTS"), SRC.indexOf("  await restoreCacheMonitor();")) +
    SRC.slice(SRC.indexOf("  const CONN_KEY"), SRC.indexOf("  // Short content fingerprint")) +
    SRC.slice(SRC.indexOf("  async function bridge("), SRC.indexOf("  // Events the backend stored and applied")) +
    "\nlet reached = 0; onReachable = () => { reached++; };", ctx);
  const get = (code) => vm.runInContext(code, ctx);
  const of = (origin, path) => sent.filter((c) => c.origin === origin && c.path === "/host-relay/" + path);
  return { ctx, sent, runs, waits, relay: get("relay"), offline: get("offline"), reached: () => get("reached"), of };
}

test("2.1 relay: late successes of the connection used before leave the new one's offline circuit open; its own answers close it", async () => {
  const A = { url: "http://backend-a", token: "a" }, B = { url: "http://backend-b", token: "b" };
  const s = relayOnRealBridge(A);
  const { ctx, relay, offline, runs, of } = s;
  const open = () => Object.assign(offline, { open: true, fails: 2, step: 2, until: 1 });
  const circuit = () => [offline.open, offline.fails, offline.step, offline.until];
  relay.wanted = true;
  const loop = ctx.relayLoop();
  await untilTrue(() => of(A.url, "poll").length === 1, "A is polled");
  of(A.url, "poll")[0].resolve(httpReply({ id: "a-1", prompt: "one", remaining_ms: 60000 }));
  await untilTrue(() => of(A.url, "poll").length === 2 && runs.length === 1, "A's job runs");
  await ctx.saveConn(B);
  open();
  const reached = s.reached();
  const same = async (why) => { await tick(20); assert.deepStrictEqual([circuit(), s.reached()], [[true, 2, 2, 1], reached], why); };
  of(A.url, "poll")[1].resolve(httpReply({ id: "a-2", prompt: "late", remaining_ms: 60000 }));
  await untilTrue(() => of(A.url, "complete").length === 1 && of(B.url, "poll").length === 1, "A's late job is refused and B polled");
  await same("a late poll");
  assert.strictEqual(of(A.url, "complete")[0].body.error, "relay_stopped");
  of(A.url, "complete")[0].resolve(httpReply({ accepted: true }));
  await same("a late relay_stopped");
  runs[0]({ type: "success", result: "done" });
  await untilTrue(() => of(A.url, "complete").length === 2, "A's job is answered");
  of(A.url, "complete")[1].resolve(httpReply({ accepted: true }));
  await same("a late complete");
  // B's own answers count
  of(B.url, "poll")[0].resolve(httpReply({ id: "b-1", prompt: "b", remaining_ms: 60000 }));
  await untilTrue(() => runs.length === 2 && of(B.url, "poll").length === 2, "B's job runs");
  assert.deepStrictEqual([circuit(), s.reached()], [[false, 0, 0, 0], reached + 1], "B's poll");
  open();
  runs[1]({ type: "success", result: "done" });
  await untilTrue(() => of(B.url, "complete").length === 1, "B's job is answered");
  assert.ok(offline.open);
  of(B.url, "complete")[0].resolve(httpReply({ accepted: true }));
  await untilTrue(() => relay.jobs === 1, "B's job is done");
  assert.deepStrictEqual([circuit(), s.reached()], [[false, 0, 0, 0], reached + 2], "B's complete");
  // so does a job run without a named target
  open();
  const run = ctx.relayRun({ id: "b-2", prompt: "b two", remaining_ms: 60000 });
  await untilTrue(() => runs.length === 3, "the job runs");
  runs[2]({ type: "success", result: "done" });
  await untilTrue(() => of(B.url, "complete").length === 2, "it is answered");
  of(B.url, "complete")[1].resolve(httpReply({ accepted: true }));
  await run;
  assert.deepStrictEqual([circuit(), s.reached()], [[false, 0, 0, 0], reached + 3], "no named target");
  ctx.relayStop();
  of(B.url, "poll")[1].reject(new Error("aborted"));
  await loop;
});

test("2.1 relay: another connection starts without the failures and error of the one before", async () => {
  const A = { url: "http://backend-a", token: "a" }, B = { url: "http://backend-b", token: "b" };
  const { ctx, relay, waits, of } = relayOnRealBridge(A);
  relay.wanted = true;
  const loop = ctx.relayLoop();
  for (let n = 1; n <= 3; n++) {
    await untilTrue(() => of(A.url, "poll").length === n, "A's poll " + n);
    of(A.url, "poll")[n - 1].reject(new Error("refused"));
    await untilTrue(() => waits.length === n, "A's wait " + n);
    if (n < 3) waits[n - 1].fn();
  }
  assert.deepStrictEqual([waits.map((w) => w.ms), relay.error], [[4000, 8000, 16000], "connect_failed"]);
  await ctx.saveConn(A);
  assert.strictEqual(relay.error, "connect_failed", "the same connection saved again keeps it");
  await ctx.saveConn(B);
  assert.strictEqual(relay.error, "");
  await untilTrue(() => of(B.url, "poll").length === 1, "B is polled at once");
  of(B.url, "poll")[0].reject(new Error("refused"));
  await untilTrue(() => waits.length === 4, "B's wait");
  assert.deepStrictEqual([waits[3].ms, relay.error], [4000, "connect_failed"]);
  ctx.relayStop();
  await loop;
});

test("2.1 relay: a backend switched in 연결 gets no job, answer or running id of the one before, and no poll while those jobs fill the slots", async (t) => {
  const A = "http://backend", B = "http://backend-b";
  const polls = [], completions = [], asked = [];
  let late;
  const h = await u6Host({ hud: u6View(false), settingsDOM: true, local: {},
    hostMethods: { runLLMModel: ({ messages }) => new Promise((resolve) => asked.push({ prompt: messages[0].content, resolve })) },
    route: (url, init) => {
      const of = (list) => list.filter(([origin]) => origin === url.origin);
      switch (url.pathname) {
        case "/version": return httpReply({ service: "ac2-go", version: PLUGIN_V });
        case "/ready": return httpReply({ status: "ready" });
        case "/v2/settings/models": return httpReply(RELAY_MODELS);
        case "/host-relay/poll": {
          polls.push([url.origin, relayRunning(url)]);
          const n = of(polls).length;
          if (url.origin === A) return n === 1 ? httpReply({ id: "a-1", prompt: "a one", remaining_ms: 60000 }) : new Promise((resolve) => { late = resolve; }); // a host that does not end it
          return n <= 3 ? httpReply({ id: "b-" + n, prompt: "b " + n, remaining_ms: 60000 }) : relayHeld(init);
        }
        case "/host-relay/complete": {
          const b = JSON.parse(init.body);
          completions.push([url.origin, b.id, b.ok, b.error]);
          return httpReply({ accepted: true });
        }
      }
    } });
  t.after(h.close);
  await untilTrue(() => late, "A runs a job and holds the next poll");
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToSection(h.frame, "연결");
  await tick(20);
  uiAll(h.frame).find((e) => e.id === "ac2-url").value = B;
  await uiButton(h.frame, "연결 시험").click();
  late(httpReply({ id: "a-2", prompt: "a two", remaining_ms: 60000 }));
  const toB = () => polls.filter(([origin]) => origin === B).map(([, running]) => running);
  await untilTrue(() => asked.length === 4, "B's jobs run");
  await tick(50);
  assert.deepStrictEqual(asked.map((a) => a.prompt), ["a one", "b 1", "b 2", "b 3"], "A's late job is not run");
  assert.deepStrictEqual(completions, [[A, "a-2", false, "relay_stopped"]]);
  // four slots taken, one by A's job: B would read three and lease one more
  assert.deepStrictEqual(toB(), [[], ["b-1"], ["b-1", "b-2"]]);
  asked[0].resolve({ type: "success", result: "one" });
  await untilTrue(() => toB().length === 4 && completions.length === 2, "the free slot is asked for");
  assert.deepStrictEqual(completions[1], [A, "a-1", true, ""]);
  assert.deepStrictEqual(toB()[3], ["b-1", "b-2", "b-3"]);
});

test("2.1 M-108: a host answer after its job ended is cancelled and not sent again; unload ends the running job", async (t) => {
  const polls = [], completions = [], cancelled = [];
  let answer, asked = 0, closed = false;
  const endless = (name) => ({ type: "streaming", result: new ReadableStream({ cancel() { cancelled.push(name); } }) });
  const h = await u6Host({ hud: u6View(false),
    hostMethods: { runLLMModel: () => (asked++ === 0 ? new Promise((r) => { answer = r; }) : Promise.resolve(endless("running"))) },
    route: (url, init) => {
      if (url.pathname === "/v2/settings/models") return httpReply({ critic: { provider: "risuai_host" } });
      if (url.pathname === "/host-relay/poll") {
        const n = polls.push(init.signal);
        return n > 2 ? relayHeld(init) : httpReply({ id: "job-" + n, prompt: "p" + n, remaining_ms: n === 1 ? 100 : 60000 });
      }
      if (url.pathname === "/host-relay/complete") { completions.push(JSON.parse(init.body)); return httpReply({ accepted: false }); }
    } });
  const close = async () => { if (!closed) { closed = true; await h.close(); } };
  t.after(close);
  await untilTrue(() => completions.length === 1, "the first job ends at its deadline");
  answer(endless("late"));
  await untilTrue(() => cancelled.length === 1, "the late stream is cancelled");
  await tick(30);
  assert.deepStrictEqual(cancelled, ["late"]);
  assert.strictEqual(completions.length, 1, "one answer a job");
  await close();
  await untilTrue(() => completions.length === 2, "the running job is answered as the plugin ends");
  assert.deepStrictEqual(cancelled, ["late", "running"]);
  assert.deepStrictEqual(completions.map((b) => [b.id, b.ok, b.error]), [["job-1", false, "relay_deadline"], ["job-2", false, "relay_stopped"]]);
  assert.ok(polls[2].aborted);
  await tick(30);
  assert.deepStrictEqual([polls.length, completions.length], [3, 2]);
});

test("2.1 M-110: what a custom address leads to, the tier notes and batch support are shown as the backend says; the chosen Flex stays; no secret of the address is asked with", async (t) => {
  const asked = [], saves = [];
  const models = { critic: { provider: "openai", model: "m", service_tier: "flex" }, embedding: {}, providers: [{ id: "openai", label: "OpenAI", default_url: "https://api.openai.com/v1" }], service_tier_support: { openai: "openai" } };
  const told = { transport: "chat", endpoint: "https://proxy.example/v1/chat/completions?region=", endpoint_guide: "guide from the backend",
    tiers: [{ id: "", note: "" }, { id: "flex", note: "flex note from the backend", paid_standard: false, deprecated: true }], batch: { supported: true, format: "openai", note: "batch note from the backend" } };
  const h = await u6Host({ hud: u6View(false), settingsDOM: true, route: (url, init) => {
    const b = init.body && JSON.parse(init.body);
    switch (url.pathname) {
      case "/v2/settings/models": if (b) saves.push(b.critic); return httpReply(models);
      case "/v2/settings/decision": return httpReply({ provider: "", providers: [] });
      case "/v2/settings/preprocess": return httpReply({ ai_own: false, ai: {}, modes: [{ id: "", label: "끔" }] });
      case "/v2/settings/narrative": return httpReply({ ai_own: false, ai: {} });
      case "/v2/settings/capabilities":
        asked.push(url.searchParams.get("url"));
        return httpReply({ ...capabilityFixture("openai", "m", "", models.providers), provider_capability: told });
    }
  } });
  t.after(h.close);
  const field = (id) => uiAll(h.frame).find((e) => e.id === id);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToSection(h.frame, "AI 모델");
  await afterTasks();
  assert.doesNotMatch(uiText(h.frame), /요청 주소:|from the backend/, "a backend that says nothing: nothing is claimed");
  field("ac2-curl").value = "https://me:pw@proxy.example/v1?region=a&key=SECRET";
  await field("ac2-curl").listeners.change();
  await afterTasks();
  assert.deepStrictEqual(asked, ["https://proxy.example/v1?region=&key="]);
  for (const said of ["요청 주소: " + told.endpoint, told.endpoint_guide, "flex: flex note from the backend", told.batch.note]) assert.ok(uiText(h.frame).includes(said), said);
  assert.strictEqual(field("ac2-tier").value, "flex", "a tier said to end is not taken out of the choice");
  await uiAll(h.frame).find((e) => e.tag === "button" && uiText(e) === "평론가/임베딩 저장").click();
  assert.strictEqual(saves[0].service_tier, "flex");
  assert.strictEqual(saves[0].url, "https://me:pw@proxy.example/v1?region=a&key=SECRET", "the address itself is saved as typed");
  uiNoNull(h.frame);
});

test("2.1 M-149: the test provider numbers each call as it enters, and each load from 1", async () => {
  const source = fs.readFileSync(path.join(__dirname, "..", "plugin", "ac2-test-provider.js"), "utf8");
  for (let load = 0; load < 2; load++) {
    let provider;
    await vm.runInContext(source, vm.createContext({ console: { log() {} }, setTimeout, ReadableStream,
      Risuai: { getArgument: async () => { await tick(5); return "json"; }, addProvider: async (_name, fn) => { provider = fn; } } }));
    const replies = await Promise.all([1, 2, 3].map(() => provider({ prompt_chat: [{ role: "user", content: "same" }] })));
    assert.deepStrictEqual(replies.map((r) => /test reply (\d+)/.exec(r.content)[1]), ["1", "2", "3"]);
  }
});

test("2.1 M-157: the fake provider keeps a Korean character split between two chunks", async (t) => {
  const http = require("http"), os = require("os");
  const { spawn } = require("child_process");
  const probe = http.createServer();
  await new Promise((r) => probe.listen(0, "127.0.0.1", r));
  const { port } = probe.address();
  await new Promise((r) => probe.close(r));
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "ac2-fake-provider-"));
  const log = path.join(dir, "log.jsonl");
  const child = spawn(process.execPath, [path.join(__dirname, "fake-provider.cjs"), String(port), log], { stdio: ["ignore", "pipe", "inherit"] });
  const exited = new Promise((r) => child.once("exit", r));
  t.after(async () => { child.kill(); await exited; fs.rmSync(dir, { recursive: true, force: true }); });
  await new Promise((resolve, reject) => { child.stdout.once("data", resolve); child.once("error", reject); exited.then(() => reject(new Error("the fake provider ended"))); });
  const text = JSON.stringify({ model: "fake-json", messages: [{ role: "user", content: "가나다 한글 😀" }] });
  const bytes = Buffer.from(text), cut = bytes.indexOf(Buffer.from("가")) + 1;
  const status = await new Promise((resolve, reject) => {
    const req = http.request({ host: "127.0.0.1", port, path: "/v1/chat/completions", method: "POST", headers: { "Content-Type": "application/json" } }, (res) => { res.resume(); res.once("end", () => resolve(res.statusCode)); });
    req.once("error", reject);
    req.setNoDelay(true);
    req.write(bytes.subarray(0, cut), () => setTimeout(() => req.end(bytes.subarray(cut)), 50));
  });
  assert.strictEqual(status, 200);
  assert.strictEqual(JSON.parse(fs.readFileSync(log, "utf8").trim()).body, text);
});

test("2.1 M-158: the ingest recording holds both routes' requests of this plugin, and an error of its fake host fails it", async () => {
  const { recordRequests, backendAnswer } = require("./make-ingest-fixture.cjs");
  const requests = await recordRequests();
  assert.deepStrictEqual([...new Set(requests.map((r) => r.path))].sort(), ["/memory/inject", "/observe"]);
  for (const { path: route, body } of requests) assert.strictEqual(Array.isArray(body.events), route === "/observe");
  const own = requests.filter((r) => r.body.current_observation);
  assert.strictEqual(own.length, 1);
  assert.strictEqual(own[0].body.observation.events.length, 200);
  assert.deepStrictEqual(own[0].body.current_observation.events.map((e) => e.hook), ["beforeRequest"]);
  const version = SRC.match(/const PLUGIN_VERSION = "([^"]+)"/)[1];
  assert.ok(requests.flatMap((r) => [r.body, r.body.observation, r.body.current_observation]).flatMap((b) => (b && b.events) || []).every((e) => e.plugin_version === version));
  // the earlier recorder read .events of every body: an error the plugin took for a lost connection
  await assert.rejects(recordRequests((route, body) => { if (route === "/memory/inject") body.events.slice(); return backendAnswer(route, body); }), /the fake host failed/);
});

// ---- a 1.x backend under the 2.0 plugin: found by a 404 of /v2 and
// /version, updated in place through its own /update routes. The answers are
// those of the 1.11.0 source (service "ac2-go", Go's plain text 404).
const PLUGIN_V = SRC.match(/const PLUGIN_VERSION = "([^"]+)"/)[1];
const plain404 = () => ({ ok: false, status: 404, text: async () => "404 page not found\n" });
const V1_VERSION = { service: "ac2-go", version: "1.11.0", machine_version: "1.11.0", contract: "observation.v1" };
const V1_CHECK = { status: "ok", current_version: "1.11.0", latest_version: PLUGIN_V, update_available: true, apply_supported: true };
const V1_ACCEPTED = { status: "accepted", current_version: "1.11.0", target_version: PLUGIN_V, shutdown_requested: true };
const legacyRoute = (calls, updates = {}, version = V1_VERSION) => (url, init) => {
  calls.push([init.method, url.pathname, init.body]);
  if (url.pathname === "/version") return httpReply(version);
  if (url.pathname.startsWith("/update/")) return updates[url.pathname] ? httpReply(updates[url.pathname]) : plain404();
  return url.pathname.startsWith("/v2/") ? plain404() : undefined;
};
const calledPaths = (calls, start) => calls.filter(([, p]) => p.startsWith(start));
const warnText = (root) => uiAll(root).filter((e) => e.className === "ac2-warn" && uiShown(e)).map(uiText).join(" ");
const fireChipPoll = async (h) => {
  const t = h.timers.find((x) => x.ms === 15000 && !x.cleared);
  assert.ok(t, "the chip should be polled");
  t.cleared = true;
  await t.fn();
  await tick(10);
};

test("legacy backend: the home shows the upgrade card, updates through /update, and gives way once 2.0 answers", async (t) => {
  const calls = [];
  const old = legacyRoute(calls, { "/update/status": { status: "idle", current_version: "1.11.0", apply_supported: true }, "/update/check": V1_CHECK, "/update/apply": V1_ACCEPTED });
  let mode = "old";
  const h = await u6Host({ hud: u6View(false), settingsDOM: true, runtimeStatus: { chip: "done", generation: { critic: { provider: "openai" }, chat: {} } }, route: (url, init) => {
    if (mode === "down") throw new Error("connect refused");
    return mode === "old" ? old(url, init) : uiDashRoute()(url);
  } });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  const text = () => uiText(h.frame);
  assert.ok(!text().includes("백엔드에 연결할 수 없어요"), text());
  for (const said of ["백엔드를 " + PLUGIN_V + "으로 올려 주세요", "1.11.0", "기존 기억과 설정은 그대로 남아 있어요", "먼저 data 폴더를 다른 곳에 복사해 두세요", "백엔드를 한 번 끄고 시작 파일로 다시 켜 주세요"]) assert.ok(text().includes(said), said);
  const top = uiAll(h.frame).find((e) => e.className === "ac2-v3-status");
  assert.deepStrictEqual([uiText(top), top["data-tone"]], ["백엔드 업데이트가 필요해요", "warn"]);
  assert.ok(!uiButton(h.frame, "지금 업데이트"));
  await uiButton(h.frame, "업데이트 확인").click();
  assert.strictEqual(calledPaths(calls, "/update/check").length, 1);
  await uiButton(h.frame, "지금 업데이트").click();
  assert.deepStrictEqual(calledPaths(calls, "/update/apply"), [["POST", "/update/apply", JSON.stringify({ target_version: PLUGIN_V })]]);
  assert.match(warnText(h.frame), /한 번 끄고 시작 파일로 다시 켜 주세요/);
  assert.ok(!uiButton(h.frame, "지금 업데이트"), "an accepted update is not offered again");
  // off for its restart: the card and what it says stay
  mode = "down";
  await fireChipPoll(h);
  assert.match(warnText(h.frame), /한 번 끄고 시작 파일로 다시 켜 주세요/);
  mode = "new";
  await uiButton(h.frame, "다시 연결").click();
  assert.ok(!text().includes("올려 주세요") && !text().includes("백엔드에 연결할 수 없어요"), text());
  uiNoNull(h.frame);
});

test("legacy backend: 설정 > 관리's updater falls back to the 1.x routes with their own timeouts", async () => {
  for (const service of ["ac2-go", "archive-center-2"]) {
    const s = uiSim([["/v2/recovery", { ok: false, status: 404 }], ["/version", OK({ ...V1_VERSION, service })],
      // left by the update that installed 1.11.0: not this one's state
      ["/update/status", OK({ status: "committed", current_version: "1.10.0", target_version: "1.11.0", apply_supported: true })],
      ["/update/check", OK(V1_CHECK)], ["/update/apply", OK(V1_ACCEPTED)]]);
    await s.ctx.updateTab(s.body);
    assert.ok(!uiText(s.body).includes("업데이트 완료") && !uiText(s.body).includes("404"), uiText(s.body));
    assert.match(warnText(s.body), /먼저 data 폴더를 다른 곳에 복사해 두세요/);
    await s.btn("업데이트 확인").click();
    await s.btn("지금 업데이트").click();
    assert.match(warnText(s.body), /한 번 끄고 시작 파일로 다시 켜 주세요/);
    assert.deepStrictEqual(s.calls.map((c) => [c.path, c.method, c.timeoutMs]), [["/v2/recovery", "GET", undefined], ["/version", "GET", undefined],
      ["/update/status", "GET", undefined], ["/update/check", "GET", 0], ["/update/apply", "POST", 0]]);
    assert.deepStrictEqual(s.posts("/update/apply"), [{ target_version: PLUGIN_V }]);
    assert.ok(!uiText(s.body).includes("2.0.0"), "no fixed version in the backup text");
    uiNoNull(s.body);
  }
});

test("legacy backend: a 404 with a code is the route's own answer, not a missing updater", async () => {
  const s = uiSim([["/v2/recovery", { ok: false, status: 404 }], ["/version", OK(V1_VERSION)], ["/update/status", OK({ status: "idle", apply_supported: true })],
    ["/update/check", OK(V1_CHECK)], ["/update/apply", { ok: false, status: 404, code: "update_asset_not_found", json: { code: "update_asset_not_found", detail: "no compatible update asset was found" } }]]);
  await s.ctx.updateTab(s.body);
  await s.btn("업데이트 확인").click();
  await s.btn("지금 업데이트").click();
  assert.ok(uiText(s.body).includes("no compatible update asset was found"));
  assert.ok(!uiText(s.body).includes("앱 안 업데이트를 지원하지 않아요"));
  assert.ok(!s.btn("지금 업데이트").disabled);
});

test("legacy backend: a 1.x without the in-app updater gets the manual steps, and a later 2.0 is read as itself", async () => {
  let updated = false;
  const missing = { ok: false, status: 404 };
  const s = uiSim([["/v2/recovery", () => (updated ? OK({ status: "committed", current_version: PLUGIN_V, target_version: PLUGIN_V }) : missing)],
    ["/version", () => OK({ service: "ac2-go", version: updated ? PLUGIN_V : "1.4.0" })], ["/update/status", missing]]);
  s.ctx.recordPluginError = (e) => { throw e; };
  await s.ctx.updateTab(s.body);
  const text = uiText(s.body);
  assert.ok(text.includes("1.4.0") && text.includes("앱 안 업데이트를 지원하지 않아요") && text.includes(PLUGIN_V + " ZIP") && text.includes("data 폴더"), text);
  assert.ok(!text.includes("404") && !text.includes("요청이 실패했어요"), text);
  assert.ok(!s.btn("업데이트 확인") && !s.btn("지금 업데이트"));
  assert.deepStrictEqual(s.calls.map((c) => c.path), ["/v2/recovery", "/version", "/update/status"]);
  updated = true;
  await s.btn("상태 새로고침").click();
  assert.ok(uiText(s.body).includes("업데이트 완료") && !uiText(s.body).includes("지원하지 않아요"));
  assert.strictEqual(s.calls.at(-1).path, "/v2/recovery");
  uiNoNull(s.body);
});

test("legacy backend: a 2.0 backend is never asked /version or /update by the screens", async (t) => {
  const paths = [];
  const h = await u6Host({ hud: u6View(false), settingsDOM: true, runtimeStatus: { chip: "done", generation: { critic: { provider: "openai" }, chat: {} } },
    route: (url) => { paths.push(url.pathname); return uiDashRoute()(url); } });
  t.after(h.close);
  // the load event has always recorded /version once; nothing adds to it
  const atLoad = paths.filter((p) => p === "/version").length;
  assert.strictEqual(atLoad, 1);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToSection(h.frame, "관리"); await tick(20);
  assert.ok(paths.includes("/v2/recovery"));
  assert.strictEqual(paths.filter((p) => p === "/version").length, atLoad);
  assert.ok(!paths.some((p) => p.startsWith("/update/")));
});

test("legacy backend: no connection, a refused token, a server error and an unknown 404 stay the plain failure", async (t) => {
  const refused = () => { throw new Error("connect refused"); };
  const cases = [["offline", refused, 1], ["401", () => httpReply({ status: "error", code: "token_invalid" }, 401), 1], ["500", () => httpReply({ code: "store_failed" }, 500), 1],
    ["another service", (url) => (url.pathname === "/version" ? httpReply({ service: "other", version: "1.0.0" }) : plain404()), null],
    ["a 2.x without the route", (url) => (url.pathname === "/version" ? httpReply({ service: "ac2-go", version: PLUGIN_V }) : plain404()), null]];
  for (const [why, answer, versionReads] of cases) {
    const paths = [];
    const h = await u6Host({ hud: u6View(false), settingsDOM: true, route: (url) => { paths.push(url.pathname); return answer(url); } });
    t.after(h.close);
    await h.settings.find((s) => s.id === "ac2-settings").fn();
    assert.ok(uiText(h.frame).includes("백엔드에 연결할 수 없어요"), why);
    assert.ok(!uiText(h.frame).includes("올려 주세요"), why);
    assert.ok(!u6Text(h.root).includes("백엔드 업데이트 필요"), why);
    if (versionReads !== null) assert.strictEqual(paths.filter((p) => p === "/version").length, versionReads, why + ": only the load's own read");
    assert.ok(!paths.some((p) => p.startsWith("/update/")), why);
  }
});

test("legacy backend: a 1.x started without its database (503) gets the upgrade card, a 2.x in the same state does not", async (t) => {
  const noDatabase = () => httpReply({ status: "not_ready", code: "database_not_ready", message: "fixture: no database" }, 503);
  for (const [version, legacy] of [["1.11.0", true], [PLUGIN_V, false], ["2.0.2", false]]) {
    const paths = [];
    const h = await u6Host({ hud: u6View(false), settingsDOM: true, route: (url) => {
      paths.push(url.pathname);
      if (url.pathname === "/version") return httpReply({ ...V1_VERSION, version, machine_version: version });
      if (url.pathname === "/update/status") return httpReply({ status: "idle", current_version: version, apply_supported: true });
      return url.pathname.startsWith("/v2/") ? noDatabase() : undefined;
    } });
    t.after(h.close);
    // read before 설정 opens: the HUD is hidden while it is open
    assert.strictEqual(u6Text(h.root).includes("백엔드 업데이트 필요"), legacy, version);
    await h.settings.find((s) => s.id === "ac2-settings").fn();
    assert.strictEqual(uiText(h.frame).includes("백엔드를 " + PLUGIN_V + "으로 올려 주세요"), legacy, version);
    assert.strictEqual(paths.some((p) => p.startsWith("/update/")), legacy, version);
  }
});

test("legacy backend: the same address answering as a 2.x without its database takes the upgrade card and the HUD's note away; off, they wait", async (t) => {
  const noDatabase = () => httpReply({ status: "not_ready", code: "database_not_ready", message: "fixture: no database" }, 503);
  const need = "백엔드를 " + PLUGIN_V + "으로 올려 주세요";
  for (const [why, before, off] of [["404, then 503", plain404, false], ["404, off, 503", plain404, true], ["503, off, 503", noDatabase, true]]) {
    const paths = [];
    let mode = "old";
    const h = await u6Host({ hud: u6View(false), settingsDOM: true, route: (url) => {
      paths.push(url.pathname);
      if (mode === "down") throw new Error("connect refused");
      const version = mode === "old" ? "1.11.0" : PLUGIN_V;
      if (url.pathname === "/version") return httpReply({ ...V1_VERSION, version, machine_version: version });
      if (url.pathname === "/update/status") return httpReply({ status: "idle", current_version: version, apply_supported: true });
      return url.pathname.startsWith("/v2/") ? (mode === "old" ? before() : noDatabase()) : undefined;
    } });
    t.after(h.close);
    const count = (start) => paths.filter((p) => p.startsWith(start)).length;
    assert.ok(u6Text(h.root).includes("백엔드 업데이트 필요"), why);
    await h.settings.find((s) => s.id === "ac2-settings").fn();
    assert.ok(uiText(h.frame).includes(need) && uiButton(h.frame, "업데이트 확인"), why);
    if (off) {
      mode = "down";
      await fireChipPoll(h);
      assert.ok(uiText(h.frame).includes(need) && uiButton(h.frame, "업데이트 확인"), why + ": the card stays while it is off");
    }
    const updates = count("/update/");
    mode = "new";
    await fireChipPoll(h);
    assert.ok(!uiText(h.frame).includes(need) && !uiButton(h.frame, "업데이트 확인"), why);
    assert.ok(uiText(h.frame).includes("fixture: no database"), why + ": the 2.x's own error");
    const versions = count("/version");
    for (let i = 0; i < 2; i++) await fireChipPoll(h);
    assert.strictEqual(count("/version"), versions, why + ": not asked on every poll");
    assert.strictEqual(count("/update/"), updates, why + ": no /update call any more");
    // the HUD is away while the settings are shown
    await uiCloseSettings(h.frame);
    assert.ok(!u6Text(h.root).includes("백엔드 업데이트 필요"), why);
    uiNoNull(h.frame);
  }
});

test("legacy backend: a 503 without a database beside a failed or unreadable /version keeps the open upgrade card; a 2.x's /version takes it away", async (t) => {
  const need = "백엔드를 " + PLUGIN_V + "으로 올려 주세요";
  const unread = [["HTTP 500", () => httpReply({ code: "store_failed" }, 500)], ["bad JSON", () => ({ ok: true, status: 200, text: async () => "<html>" })],
    ["no version", () => httpReply({ service: "ac2-go" })]];
  for (const [why, failed] of unread) {
    let mode = "old", versions = 0;
    const h = await u6Host({ hud: u6View(false), settingsDOM: true, route: (url) => {
      if (mode === "down") throw new Error("connect refused");
      if (url.pathname === "/version") { versions++; return mode === "unread" ? failed() : httpReply(mode === "old" ? V1_VERSION : { service: "ac2-go", version: PLUGIN_V }); }
      if (url.pathname === "/update/status") return httpReply({ status: "idle", current_version: "1.11.0", apply_supported: true });
      if (!url.pathname.startsWith("/v2/")) return undefined;
      return mode === "old" ? plain404() : httpReply({ code: "database_not_ready", message: "fixture: no database" }, 503);
    } });
    t.after(h.close);
    await h.settings.find((s) => s.id === "ac2-settings").fn();
    const card = () => uiText(h.frame).includes(need) && !!uiButton(h.frame, "업데이트 확인");
    assert.ok(card(), why);
    const before = versions;
    mode = "unread";
    await fireChipPoll(h);
    assert.strictEqual(versions, before + 1, why + ": /version was asked");
    assert.ok(card(), why + ": the card stays");
    // off, then back with a /version that answers
    mode = "down";
    await fireChipPoll(h);
    assert.ok(card(), why);
    mode = "new";
    await fireChipPoll(h);
    assert.ok(!uiText(h.frame).includes(need) && uiText(h.frame).includes("fixture: no database"), why + ": a 2.x now");
    uiNoNull(h.frame);
  }
});

test("legacy backend: the updater opened directly on a 503 without a database asks /version once; only a 1.x goes to /update", async () => {
  const code = "database_not_ready", message = "fixture: no database";
  for (const refusal of [{ ok: false, status: 503, code, json: { code, message } }, { ok: false, status: 503, json: { code, message } }]) {
    for (const [version, legacy] of [["1.11.0", true], ["2.0.2", false], ["2.1.0", false]]) {
      const s = uiSim([["/v2/recovery", refusal], ["/version", OK({ ...V1_VERSION, version, machine_version: version })],
        ["/update/status", OK({ status: "idle", current_version: version, apply_supported: true })]]);
      await s.ctx.updateTab(s.body);
      assert.deepStrictEqual(s.calls.map((c) => c.path), ["/v2/recovery", "/version", ...(legacy ? ["/update/status"] : [])], version);
      assert.strictEqual(uiText(s.body).includes(message), !legacy, version);
      assert.strictEqual(warnText(s.body).includes("먼저 data 폴더를 다른 곳에 복사해 두세요"), legacy, version);
      uiNoNull(s.body);
    }
  }
});

test("legacy backend: the HUD says it calmly, does not ask /version on every poll, and opens the upgrade card", async (t) => {
  const calls = [];
  const h = await u6Host({ hud: u6View(false), settingsDOM: true, route: legacyRoute(calls, { "/update/status": { status: "idle", apply_supported: true } }) });
  t.after(h.close);
  const shown = u6Text(h.root);
  assert.ok(shown.includes("백엔드 업데이트 필요") && shown.includes("1.11.0 → " + PLUGIN_V), shown);
  assert.doesNotMatch(shown, /연결 실패|읽지 못함|기억 없이 보냈어요/);
  const polls = calledPaths(calls, "/v2/runtime").length;
  for (let i = 0; i < 3; i++) await fireChipPoll(h);
  assert.strictEqual(calledPaths(calls, "/v2/runtime").length, polls + 3);
  assert.strictEqual(calledPaths(calls, "/version").length, 2, "the load's read and one probe");
  await hudButton(h, "접기").click();
  assert.ok(u6Text(hudPill(h)).includes("백엔드 업데이트 필요"));
  await hudButton(h, "열기").click(); await tick(20);
  assert.ok(uiText(h.frame).includes("백엔드를 " + PLUGIN_V + "으로 올려 주세요"));
});

test("dashboard: 처음 시작하기 shows for a first run and never for an archive with memories", async () => {
  const status = (more = {}) => ({ chip: "done", version: "fixture", chat: "A", generation: { critic: { provider: "openai" }, chat: {}, made: 0 }, embedding: { state: "idle" }, activity: [], ...more });
  const chats = (...totals) => ({ chats: totals.map((total, i) => ({ chat_id: "ABCD"[i], char_name: "리나", chat_name: "채팅 " + i, turns: 1, memories: { event: total, fact: 0, view: 0, total }, names: 0 })) });
  const open = async (view, list) => {
    const s = uiSim([["/v2/runtime", OK(view)], ["/v2/settings/hud", OK({ enabled: false })], ["/v2/chats", OK(list)]]);
    await s.ctx.statusTab(s.body); await tick(5);
    return s;
  };
  const tags = (card) => uiAll(card).filter((e) => e.className.split(" ")[0] === "ac2-tag").map(uiText);
  // no critic: always shown, and it cannot be put away
  const none = await open(status({ chip: "no_critic", generation: { critic: {}, chat: {}, made: 0 }, embedding: { state: "off" } }), chats(0));
  let card = uiStartCard(none.body);
  assert.ok(card && !uiButton(card, "닫기"));
  assert.deepStrictEqual(tags(card), ["완료", "필요", "선택", "선택"]);
  for (const step of ["1. 백엔드 연결", "2. 평론가 모델 설정 (필수)", "3. 임베딩 모델 설정 (선택)", "4. 지난 대화로 기억 만들기 (선택)"]) assert.ok(uiText(card).includes(step), step);
  assert.deepStrictEqual(uiAll(card).filter((e) => e.tag === "button").map(uiText), ["연결 및 시스템", "모델 연결", "모델 연결", "채팅"]);
  uiNoNull(none.body);
  // a critic is set but there is no memory anywhere: shown, and put away for this session
  const empty = await open(status(), chats(0, 0));
  card = uiStartCard(empty.body);
  assert.ok(card);
  assert.deepStrictEqual(tags(card), ["완료", "완료", "완료", "선택"]);
  await uiButton(card, "닫기").click();
  assert.ok(!uiStartCard(empty.body));
  empty.body.replaceChildren();
  await empty.ctx.statusTab(empty.body); await tick(5);
  assert.ok(!uiStartCard(empty.body), "stays away for this session");
  // in use: hidden, also when the open chat alone is empty, when this run
  // made memories, or when Go listed only a part of the chats
  for (const [why, view, list] of [["memories", status(), chats(5)], ["another chat has memories", status(), chats(0, 3)],
    ["made in this run", status({ generation: { critic: { provider: "openai" }, chat: {}, made: 2 } }), chats(0)], ["a part of the list", status(), { ...chats(0), total: 9 }]]) {
    const s = await open(view, list);
    assert.ok(uiKpi(s.body, "기억 반영"), why);
    assert.ok(!uiStartCard(s.body), why);
  }
});

test("dashboard flow: 10 seconds or longer reads in seconds with the exact ms in the title; the slowest step is chosen until the user picks one", async (t) => {
  const timing = (preprocessing, delivery = 100) => ({ total_ms: 2504 + preprocessing + delivery - 100, residual_ms: 0,
    stages: [["observation", 40], ["retrieval", 2364], ["preprocessing", preprocessing], ["narrative", 0], ["delivery", delivery]].map(([key, elapsed_ms]) => ({ key, elapsed_ms })) });
  const injection = (select) => ({ at: "2026-12-21T00:00:00Z", items: 3, total_ms: 4000, chars: 10, chars_max: 100, secret_chars: 0, secret_max: 50, preprocess: { mode: "jev", ran: "jev" },
    stages: [{ name: "embed", ms: 660 }, { name: "body", ms: 0 }, { name: "select", ms: select }] });
  const h = await u6Host({ hud: u6View(true), settingsDOM: true, runtimeStatus: { chip: "generating", injection: injection(1704) }, runtimeTiming: { ...timing(28676), total_ms: 31280 }, route: uiDashRoute() });
  t.after(h.close);
  await h.settings.find((s) => s.id === "ac2-settings").fn();
  await uiToOps(h.frame);
  const steps = () => uiAll(h.frame).filter((e) => e.tag === "button" && e.className.split(" ").includes("ac2-step"));
  const chosen = () => steps().filter((b) => b["aria-pressed"] === "true").map(uiText);
  const total = uiAll(h.frame).find((e) => e.tag === "b" && uiText(e) === "총 31.3s");
  assert.ok(total && total.title === "31280ms");
  assert.deepStrictEqual(chosen(), ["전처리28.7s"]);
  assert.strictEqual(steps()[3].children.find((c) => c.tag === "b").title, "28676ms");
  assert.strictEqual(uiText(steps()[2]), "고르기1704ms", "under 10 seconds stays in ms");
  // no pick yet: the choice follows the slowest step; the earlier one of two equals
  h.state.runtimeStatus.injection = injection(5000);
  h.state.runtimeTiming = timing(3000);
  await h.fire();
  assert.deepStrictEqual(chosen(), ["고르기5000ms"]);
  h.state.runtimeTiming = timing(5000);
  await h.fire();
  assert.deepStrictEqual(chosen(), ["고르기5000ms"]);
  // picked by hand: kept, whichever step is slowest later
  await steps()[5].click();
  assert.deepStrictEqual(chosen(), ["주입100ms"]);
  h.state.runtimeTiming = timing(28676);
  await h.fire();
  assert.deepStrictEqual(chosen(), ["주입100ms"]);
});

const LEAVE_MODELS = { critic: { provider: "openai", model: "original", retries: 3 }, embedding: { provider: "", model: "" }, providers: [{ id: "openai", label: "OpenAI" }], embed_providers: [] };
const leaveSim = (more = []) => uiSim([...more,
  ["/v2/settings/models", OK(LEAVE_MODELS)], ["/v2/models/presets", OK({ presets: [], vault: [] })],
  ["/v2/settings/prompt", OK({ content: "critic prompt" })], ["/v2/settings/publisher-prompt", OK({ content: "publisher prompt" })],
  ["/v2/settings/narrative", OK({ level: "", levels: [], input: "", inputs: [], ai: {}, providers: [] })],
  ["/v2/settings/preprocess", OK({ mode: "", modes: [{ id: "", label: "사용 안 함" }, { id: "ai", label: "AI" }], ai_own: false, ai: {}, providers: [] })],
  ["/v2/settings/decision", OK({ provider: "", providers: [] })],
  ["/v2/settings/memory", OK({ memory_chars: 3000, secret_chars: 3000, placement: "auto", anchor: "", placements: ["auto"] })],
  ["/v2/recovery", OK({ status: "not_configured", message: "update screen" })]]);

test("leaving with unsaved edits asks on the page first: a screen, a part of 설정 and the top refresh; 계속 편집 stays, 이동 goes, 닫기 never asks", async () => {
  const s = leaveSim();
  s.ctx.setTab("models"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const field = (id) => uiAll(root).find((e) => e.id === id);
  const refresh = () => uiAll(root).find((e) => e.tag === "button" && e["aria-label"] === "새로고침");
  // nothing edited: no question
  await uiNavButton(root, "연결").click();
  assert.strictEqual(uiScreenTitle(root), "연결");
  await uiNavButton(root, "AI 모델").click(); await tick(5);
  assert.ok(!uiLeaveBar(root));
  const model = field("ac2-model");
  model.value = "typed";
  for (const [how, press] of [["a screen", () => uiNavButton(root, "기억")], ["another part of 설정", () => uiNavButton(root, "기억 고르기")], ["the refresh", refresh]]) {
    await press().click(); await tick(5);
    assert.ok(uiLeaveBar(root) && uiText(uiLeaveBar(root)).includes(UI_LEAVE_TEXT), how);
    assert.strictEqual(uiScreenTitle(root), "AI 모델", how);
    assert.strictEqual(field("ac2-model"), model, how + ": the same field stays");
    await uiButton(uiLeaveBar(root), "계속 편집").click();
    assert.ok(!uiLeaveBar(root) && field("ac2-model").value === "typed", how);
  }
  // typed back to the saved value: nothing to lose
  model.value = "original";
  await refresh().click(); await tick(5);
  assert.ok(!uiLeaveBar(root) && field("ac2-model") !== model, "read again at once");
  // 이동 goes on to what was pressed, and the edit is gone
  field("ac2-model").value = "typed again";
  await uiNavButton(root, "기억 고르기").click();
  await uiButton(uiLeaveBar(root), "이동").click(); await tick(5);
  assert.ok(!uiLeaveBar(root) && field("ac2-prep-mode") && !field("ac2-model"));
  // 기억 고르기
  field("ac2-prep-mode").value = "ai"; await field("ac2-prep-mode").listeners.change();
  await uiNavButton(root, "분량과 자리").click();
  assert.ok(uiLeaveBar(root) && field("ac2-prep-mode").value === "ai");
  await uiButton(uiLeaveBar(root), "이동").click(); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "분량과 자리");
  field("ac2-mem").value = "1234";
  await uiNavButton(root, "AI 모델").click();
  assert.ok(uiLeaveBar(root) && field("ac2-mem").value === "1234");
  // 닫기 closes at once
  let closed = 0;
  s.ctx.api.hideContainer = async () => { closed++; };
  await uiLabelled(root, "닫기").click();
  assert.strictEqual(closed, 1);
  assert.ok(!uiLeaveBar(root));
  assert.ok(s.timers.filter((x) => x.ms === 200).every((x) => x.cleared));
  assert.ok(s.calls.every((c) => c.method === "GET"), "the question sends nothing");
});

// ---- 2.1 설정's menu: at the side from 900px, in a sheet under it
const SET_LABELS = ["자주 바꾸는 것", "AI 모델", "기억 고르기", "답 도와주기", "분량과 자리", "화면", "연결", "관리", "채팅 관리"];
const SET_ICON = { next: "m9 6 6 6-6 6", check: "m5 12 5 5L20 7" };
const setSim = (more = []) => leaveSim([...more, ["/v2/settings/hud", OK({ enabled: true, compact: true })], ["/v2/system", OK({ db_ready: true })], COLD_IDLE,
  ["/v2/chats", OK({ chats: [] })], ["/v2/chats/attach", OK({ chats: [] })], ["/v2/memories", OK({ total: 0, memories: [] })],
  ["/v2/runtime", OK({ chip: "done", chat: "A", generation: { critic: {}, chat: {} }, embedding: {}, activity: [] })]]);
// a window under 900px, as the plugin asks for it
const setNarrow = (s) => { s.ctx.window = { innerWidth: 390, scrollTo() {}, matchMedia: (q) => ({ matches: /\(max-width:\s*899px\)/.test(q) }) }; return s; };
const setRows = (box) => uiAll(box).filter((e) => e.className === "ac2-v3-setitem");
const setLabel = (row) => uiText(uiAll(row).find((c) => c.tag === "b"));
const setNote = (box, label) => uiText(uiAll(setRow(box, label)).find((c) => c.tag === "small"));
const setRow = (box, label) => setRows(box).find((e) => setLabel(e) === label);
const setHasIcon = (row, name) => uiAll(row).some((c) => c.tag === "path" && c.d === SET_ICON[name]);
const setSide = (root) => uiAll(root).find((e) => e.className === "ac2-v3-setside");
const setPick = (root) => uiAll(root).find((e) => e.className === "ac2-v3-setpick");
const setSheet = (root) => uiAll(root).find((e) => e.className === "ac2-pop ac2-pop-sheet");
const setTabButton = (root, label) => uiAll(uiAll(root).find((e) => e.className === "ac2-bottom")).find((e) => e.className === "ac2-v3-navbtn" && uiText(e) === label);
const setDim = (root) => uiAll(root).find((e) => e.className.includes("ac2-sheet-bg"));
const setDot = (root) => uiAll(setPick(root)).some((e) => e.className === "ac2-v3-setpick-dot");
const setEscape = (box) => box.listeners.keydown({ key: "Escape", stopPropagation() {} });
// the backend's state as the chip tells it
const setState = (s, state) => vm.runInContext("lastChipState = " + JSON.stringify(state) + "; sideStatus(lastChipState)", s.ctx);
// the saved settings (or the answer given), held back until release()
const setHeld = (answer) => {
  let release;
  const gate = new Promise((r) => { release = r; });
  return { release, answer: ["/v2/settings", async () => { await gate; return answer || OK(settingsFixture({ models: LEAVE_MODELS, memory: { memory_chars: 3000, secret_chars: 2000 }, hud: { enabled: true, compact: true } })); }] };
};

test("설정 from 900px: the side menu in four groups, 채팅 관리 alone with an arrow, and each row's whole line in its title", async () => {
  const held = setHeld(), s = setSim([held.answer]);
  s.ctx.setTab("settings");
  const opened = s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  assert.deepStrictEqual(setRows(setSide(root)).map(setLabel), SET_LABELS);
  const nav = setSide(root).children[0];
  assert.deepStrictEqual(nav.children.map((e) => (e.className === "ac2-v3-setitem" ? setLabel(e) : e.className === "ac2-v3-setsep" ? "-" : "[" + uiText(e) + "]")),
    ["자주 바꾸는 것", "-", "[기억과 답]", "AI 모델", "기억 고르기", "답 도와주기", "분량과 자리", "-", "[앱]", "화면", "연결", "관리", "-", "채팅 관리"]);
  assert.deepStrictEqual(setRows(setSide(root)).filter((e) => setHasIcon(e, "next")).map(setLabel), ["채팅 관리"]);
  assert.strictEqual(setRow(setSide(root), "AI 모델").title, "AI 모델 — 아직 정하지 않았어요");
  held.release(); await opened; await tick(5);
  assert.strictEqual(setRow(setSide(root), "AI 모델").title, "AI 모델 — original");
  assert.strictEqual(setRow(setSide(root), "분량과 자리").title, "분량과 자리 — 일반 3,000자, 비밀 2,000자");
  assert.strictEqual(setNote(setSide(root), "분량과 자리"), "일반 3,000자, 비밀 2,000자");
  // the part shown does nothing; another one is drawn
  const before = setSide(root);
  await setRow(before, "자주 바꾸는 것").click(); await tick(5);
  assert.strictEqual(setSide(root), before, "not drawn again");
  await setRow(before, "화면").click(); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "화면");
  assert.deepStrictEqual(setRows(setSide(root)).filter((e) => e["aria-current"] === "page").map(setLabel), ["화면"]);
  // 설정 pressed again on a wide screen opens no sheet
  await setTabButton(root, "설정").click();
  assert.ok(!setSheet(root));
  // the styles that show one of the two
  assert.match(SRC, /\.ac2-v3-set\{display:grid;grid-template-columns:236px minmax\(0,1fr\);gap:20px;align-items:start;/);
  assert.match(SRC, /\.ac2-v3-setpick\{display:none\}/);
  const narrow = SRC.slice(SRC.lastIndexOf("@media (max-width:899px){"), SRC.lastIndexOf("@media (max-width:719px){"));
  assert.match(narrow, /\.ac2-v3-set\{display:flex;flex-direction:column;align-items:stretch;gap:14px\} \.ac2-v3-setside\{display:none\}/);
  assert.match(narrow, /\.ac2-v3-setpick\{display:flex;[^}]*width:100%;min-height:44px;/);
  assert.match(narrow, /\.ac2-v3-set \.ac2-v3-pagehead\{position:absolute;width:1px;height:1px;/);
  assert.match(narrow, /\.ac2-pop-sheet\{left:0!important;right:0;top:auto!important;bottom:0;/);
  // with the bottom bar shown (under 720px, after the rule above so it wins) the sheet and its dim end above it
  const phone = SRC.slice(SRC.lastIndexOf("@media (max-width:719px){"), SRC.indexOf("@media (prefers-reduced-motion:reduce)"));
  const bar = "var(--ac2-bot,calc(55px + max(6px,env(safe-area-inset-bottom,0px))))";
  assert.ok(phone.includes(".ac2-pop-sheet,.ac2-sheet-dim{bottom:" + bar + "}"));
  // vh for a WebView without dvh, then dvh where it is known
  const base = phone.indexOf(".ac2-pop-sheet{max-height:calc(100vh - 64px - " + bar + ");padding-bottom:14px}");
  const upgrade = phone.indexOf("@supports (height:100dvh){.ac2-pop-sheet{max-height:calc(100dvh - 64px - " + bar + ")}}");
  assert.ok(base >= 0 && upgrade > base);
  assert.strictEqual(phone.split("max-height:calc(100dvh").length, 2, "no dvh outside @supports");
});

test("설정 under 900px: a button names the part shown and opens the whole menu in a sheet, with no request of its own", async () => {
  const held = setHeld(), s = setNarrow(setSim([held.answer]));
  s.ctx.setTab("settings");
  const opened = s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  assert.strictEqual(uiScreenTitle(root), "자주 바꾸는 것", "the heading stays for a screen reader");
  assert.strictEqual(uiText(setPick(root)), "자주 바꾸는 것");
  assert.strictEqual(setPick(root)["aria-label"], "설정 항목 선택, 현재 자주 바꾸는 것");
  assert.deepStrictEqual([setPick(root)["aria-haspopup"], setPick(root)["aria-expanded"]], ["dialog", "false"]);
  assert.ok(!uiAll(root).some((e) => e.className === "ac2-v3-setpick-dot"));
  assert.strictEqual(uiAll(root).filter((e) => e.className === "ac2-v3-setmenu").length, 1, "no second menu under the cards");
  // opened while the settings are still read: the lines are written when they come
  const calls = s.calls.length;
  await setPick(root).click();
  assert.strictEqual(setPick(root)["aria-expanded"], "true");
  assert.deepStrictEqual(setRows(setSheet(root)).map(setLabel), SET_LABELS);
  assert.strictEqual(setNote(setSheet(root), "AI 모델"), "아직 정하지 않았어요");
  assert.strictEqual(s.calls.length, calls, "the sheet asks for nothing");
  held.release(); await opened; await tick(5);
  assert.strictEqual(setNote(setSheet(root), "AI 모델"), "original");
  assert.deepStrictEqual(setRows(setSheet(root)).filter((e) => e["aria-current"] === "page").map(setLabel), ["자주 바꾸는 것"]);
  assert.deepStrictEqual(setRows(setSheet(root)).filter((e) => setHasIcon(e, "check")).map(setLabel), ["자주 바꾸는 것"]);
  assert.deepStrictEqual(setRows(setSheet(root)).filter((e) => setHasIcon(e, "next")).map(setLabel), ["채팅 관리"]);
  // the part shown: the sheet goes and nothing is drawn again
  const pick = setPick(root);
  await setRow(setSheet(root), "자주 바꾸는 것").click();
  assert.ok(!setSheet(root) && setPick(root) === pick && pick["aria-expanded"] === "false");
  assert.strictEqual(root.focused, pick, "back to the button");
  // put away by Escape, a press outside or its close button: the same
  for (const [how, away] of [["Escape", () => setEscape(setSheet(root))], ["outside", () => setDim(root).click()], ["닫기", () => uiLabelled(setSheet(root), "닫기").click()]]) {
    await pick.click();
    assert.ok(root.focused === setSheet(root) && setDim(root).className === "ac2-sheet-bg ac2-sheet-dim", how);
    await away();
    assert.ok(!setSheet(root) && !setDim(root) && pick["aria-expanded"] === "false" && root.focused === pick, how);
  }
  // widened while it is open: the button is not shown any more, the side menu is
  await pick.click();
  s.ctx.window.matchMedia = () => ({ matches: false });
  await setEscape(setSheet(root));
  assert.ok(!setSheet(root) && pick["aria-expanded"] === "false");
  assert.strictEqual(root.focused, setRow(setSide(root), "자주 바꾸는 것"));
  setNarrow(s);
  // opened again: the lines already read are there at once; a field being typed in lets go first
  let blurred = 0;
  const field = uiAll(root).find((e) => e.id === "ac2-often-mem");
  field.blur = () => { assert.ok(!setSheet(root)); blurred++; };
  field.focus();
  await pick.click();
  assert.strictEqual(blurred, 1);
  assert.strictEqual(setNote(setSheet(root), "분량과 자리"), "일반 3,000자, 비밀 2,000자");
  await setRow(setSheet(root), "화면").click(); await tick(5);
  assert.ok(!setSheet(root));
  assert.deepStrictEqual([uiText(setPick(root)), uiScreenTitle(root)], ["화면", "화면"]);
  await setPick(root).click();
  await setRow(setSheet(root), "채팅 관리").click(); await tick(10);
  assert.ok(!setSheet(root));
  assert.strictEqual(uiScreenTitle(root), "채팅 관리");
});

test("설정 under 900px: another part chosen in the sheet over an unsaved edit closes the sheet before it asks", async () => {
  const s = setNarrow(setSim());
  s.ctx.setTab("budget"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body, field = () => uiAll(root).find((e) => e.id === "ac2-mem");
  assert.strictEqual(uiText(setPick(root)), "분량과 자리");
  field().value = "1234";
  for (const label of ["화면", "채팅 관리"]) {
    await setPick(root).click();
    assert.ok(setSheet(root) && !uiLeaveBar(root), "opening the sheet asks nothing");
    await setRow(setSheet(root), label).click();
    assert.ok(!setSheet(root) && !uiAll(root).some((e) => e.className.includes("ac2-sheet-bg")), label + ": nothing over the question");
    assert.ok(uiText(uiLeaveBar(root)).includes(UI_LEAVE_TEXT), label);
    assert.strictEqual(root.focused, uiButton(uiLeaveBar(root), "계속 편집"), label + ": the question keeps the focus");
    await uiStay(root);
    assert.ok(!uiLeaveBar(root) && uiScreenTitle(root) === "분량과 자리" && field().value === "1234", label);
  }
  // another screen on the bottom bar, in reach under the open sheet: the same
  for (const label of ["홈", "기억", "인물", "타임라인"]) {
    await setPick(root).click();
    assert.ok(setSheet(root), label);
    await setTabButton(root, label).click();
    assert.ok(!setSheet(root) && !setDim(root), label + ": nothing over the question");
    assert.ok(uiText(uiLeaveBar(root)).includes(UI_LEAVE_TEXT), label);
    assert.strictEqual(root.focused, uiButton(uiLeaveBar(root), "계속 편집"), label);
    assert.strictEqual(setPick(root)["aria-expanded"], "false", label);
    await uiStay(root);
    assert.ok(uiScreenTitle(root) === "분량과 자리" && field().value === "1234", label);
  }
  // the part shown asks nothing and keeps the edit
  await setPick(root).click();
  await setRow(setSheet(root), "분량과 자리").click();
  assert.ok(!setSheet(root) && !uiLeaveBar(root) && field().value === "1234");
  await setPick(root).click();
  await setRow(setSheet(root), "화면").click();
  await uiLeave(root); await tick(5);
  assert.ok(!uiLeaveBar(root) && uiScreenTitle(root) === "화면" && uiText(setPick(root)) === "화면");
});

test("설정 under 900px: 설정 pressed again on the bottom bar opens and closes the sheet, and the edit stays", async () => {
  const s = setNarrow(setSim());
  s.ctx.setTab("budget"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body, field = uiAll(root).find((e) => e.id === "ac2-mem");
  field.value = "1234";
  const expanded = () => [setPick(root)["aria-expanded"], setTabButton(root, "설정")["aria-expanded"]];
  await setTabButton(root, "설정").click();
  assert.deepStrictEqual(setRows(setSheet(root)).map(setLabel), SET_LABELS);
  assert.deepStrictEqual(expanded(), ["true", undefined], "told by the button that says it opens it, not by the tab");
  await setTabButton(root, "설정").click();
  assert.ok(!setSheet(root), "pressed again: closed");
  assert.deepStrictEqual(expanded(), ["false", undefined]);
  // the bar's height as drawn is kept free under the sheet and its dim; none while the bar is not shown
  const bar = uiAll(root).find((e) => e.className === "ac2-bottom");
  for (const [height, want] of [[71.2, true], [0, false]]) {
    bar.getBoundingClientRect = () => ({ height });
    await setTabButton(root, "설정").click();
    for (const n of [setSheet(root), setDim(root)]) assert.strictEqual(/(^|;)--ac2-bot:72px$/.test(n.style || ""), want, n.className + " " + height);
    await setEscape(setSheet(root));
    assert.ok(!setSheet(root) && root.focused === setPick(root), "opened by the tab, Escape goes to the button");
  }
  // opened by the other button: closed too, not opened anew
  await setPick(root).click();
  await setTabButton(root, "설정").click();
  assert.ok(!setSheet(root));
  assert.ok(!uiLeaveBar(root) && uiAll(root).includes(field) && field.value === "1234");
  await setTabButton(root, "설정").click();
  await setRow(setSheet(root), "화면").click();
  assert.ok(!setSheet(root) && uiLeaveBar(root), "asked only once another part is chosen");
  await uiLeave(root); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "화면");
  // on another screen the button goes to 설정 and opens no sheet
  await setTabButton(root, "기억").click(); await tick(5);
  await setTabButton(root, "설정").click(); await tick(5);
  assert.ok(!setSheet(root));
  assert.strictEqual(uiText(setPick(root)), "자주 바꾸는 것");
});

test("설정 under 900px: a part asked for by name, back from 채팅 관리, and the start at 연결 or 관리 are as before", async () => {
  const s = setNarrow(setSim());
  s.ctx.setTab("memories"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  await root.v3Go("settings", "view"); await tick(5);
  assert.strictEqual(uiText(setPick(root)), "화면");
  // 채팅 관리 goes back to the part it was opened from
  await root.v3Go("chats"); await tick(10);
  await uiAll(root).find((e) => e.tag === "button" && e["aria-label"] === "뒤로").click(); await tick(5);
  assert.strictEqual(uiText(setPick(root)), "화면");
  await setTabButton(root, "기억").click(); await tick(5);
  await setTabButton(root, "설정").click(); await tick(5);
  assert.strictEqual(uiText(setPick(root)), "자주 바꾸는 것");
  // the width changes: the same part when it is read again
  await root.v3Go("settings", "view"); await tick(5);
  s.ctx.window.matchMedia = () => ({ matches: false });
  await uiLabelled(root, "새로고침").click(); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "화면");
  // offline: 연결 with the dot, which follows the state
  const down = { ok: false, kind: "connect_failed" };
  const off = setNarrow(setSim([["/v2/system", down], ["/version", down]]));
  vm.runInContext('lastChipState = "offline"', off.ctx);
  off.ctx.setTab("settings"); await off.ctx.openSettings(); await tick(5);
  const page = off.ctx.document.body;
  assert.strictEqual(uiText(setPick(page)), "연결");
  // the dot, the button's name and the line of 연결 (at the side and in the open sheet) tell the same state
  const told = (sim, name, dot, line) => {
    const at = sim.ctx.document.body;
    assert.strictEqual(setDot(at), dot, line);
    assert.strictEqual(setPick(at)["aria-label"], "설정 항목 선택, 현재 " + name + (dot ? ", 연결 확인 필요" : ""));
    for (const box of [setSide(at), setSheet(at)]) assert.strictEqual(setNote(box, "연결"), line);
    assert.strictEqual(setRow(setSide(at), "연결").title, "연결 — " + line);
  };
  await setPick(page).click();
  told(off, "연결", true, "연결되지 않았어요");
  setState(off, "done");
  told(off, "연결", false, "연결됨");
  setState(off, "legacy");
  told(off, "연결", true, "연결됨, 백엔드 업데이트 필요");
  setState(off, "offline");
  told(off, "연결", true, "연결되지 않았어요");
  // settings asked for before the backend was lost and answered after: still not connected
  const held = setHeld(), late = setNarrow(setSim([held.answer]));
  setState(late, "done");
  late.ctx.setTab("settings");
  const opened = late.ctx.openSettings(); await tick(5);
  await setPick(late.ctx.document.body).click();
  told(late, "자주 바꾸는 것", false, "연결됨");
  setState(late, "offline");
  held.release(); await opened; await tick(5);
  assert.strictEqual(setNote(setSheet(late.ctx.document.body), "AI 모델"), "original", "the late answer was read");
  told(late, "자주 바꾸는 것", true, "연결되지 않았어요");
  // the settings closed: a later state writes nothing on the page left behind
  const lateSide = setSide(late.ctx.document.body), latePick = setPick(late.ctx.document.body);
  await uiLabelled(late.ctx.document.body, "닫기").click();
  setState(late, "done");
  assert.strictEqual(setNote(lateSide, "연결"), "연결되지 않았어요");
  assert.strictEqual(latePick["aria-label"], "설정 항목 선택, 현재 자주 바꾸는 것, 연결 확인 필요");
  // the other way: asked for while offline, back since, and the old request fails last
  const lost = setHeld(down), back = setNarrow(setSim([lost.answer]));
  vm.runInContext('lastChipState = "offline"', back.ctx);
  back.ctx.setTab("settings");
  const reopened = back.ctx.openSettings(); await tick(5);
  await setPick(back.ctx.document.body).click();
  told(back, "연결", true, "연결되지 않았어요");
  setState(back, "done");
  told(back, "연결", false, "연결됨");
  lost.release(); await reopened; await tick(5);
  told(back, "연결", false, "연결됨");
  // a 1.x backend: 관리, which holds the updater
  const old = setNarrow(setSim());
  vm.runInContext('lastChipState = "legacy"', old.ctx);
  old.ctx.setTab("settings"); await old.ctx.openSettings(); await tick(5);
  assert.strictEqual(uiText(setPick(old.ctx.document.body)), "관리");
});

test("leaving while a save is on its way is never held back, and a value typed after it was sent is asked about once it ends", async () => {
  let finish;
  const s = leaveSim([["/v2/settings/models", (b) => b ? new Promise((r) => { finish = () => r(OK({ ...LEAVE_MODELS, critic: { ...b.critic } })); }) : OK(JSON.parse(JSON.stringify(LEAVE_MODELS)))]]);
  s.ctx.setTab("models"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const model = () => uiAll(root).find((e) => e.id === "ac2-model");
  model().value = "saved value";
  let pending = uiButton(root, "평론가/임베딩 저장").click(); await tick(1);
  await uiNavButton(root, "연결").click();
  assert.ok(!uiLeaveBar(root) && uiScreenTitle(root) === "연결");
  finish(); await pending;
  await uiNavButton(root, "AI 모델").click(); await tick(5);
  model().value = "first"; pending = uiButton(root, "평론가/임베딩 저장").click(); await tick(1);
  model().value = "typed later";
  finish(); await pending;
  await uiNavButton(root, "연결").click();
  assert.ok(uiLeaveBar(root) && model().value === "typed later");
});

test("leaving the body screen with an unsaved setting asks too, and 이동 drops it as the question says", async () => {
  const wheel = { length: 28, current_day: 6, slots: Array.from({ length: 28 }, (_, i) => ({ slot: i + 1, day_start: i + 1, day_end: i + 1, period: i < 5, fertile: i >= 10 && i <= 15, ovulation: i === 13, current: i === 5 })) };
  const person = { who: "N1", name: "리나", spec: { cycle_days: 28, can_conceive: true, cycle_enabled: true }, intensity: { cramps: 1, recovery_speed: 1 }, traits: {}, facts: [],
    state: { now: "Day 12", cycle_wheel: wheel, pregnancy: { Observed: false }, cause_unknown: true, mode: "unaware", gestational_week: 6, gestational_day: 3, trimester: 1, stage_label: "estimated", lines: ["gestational week 30"] } };
  const s = leaveSim([["/v2/body", OK({ cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, people: [person] })], ["/v2/names", OK({ names: [], merges: [] })]]);
  s.ctx.setTab("memories"); s.ctx.setSub("body"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const box = () => uiAll(root).find((e) => e.type === "checkbox" && e.parent.tag === "label" && uiText(e.parent).trim() === "임신 가능");
  assert.strictEqual(box().checked, true);
  box().checked = false; box().listeners.change();
  await uiButton(root, "이름 정리").click();
  assert.ok(uiLeaveBar(root) && box().checked === false);
  await uiButton(uiLeaveBar(root), "계속 편집").click();
  assert.strictEqual(box().checked, false);
  await uiNavButton(root, "연결").click();
  await uiButton(uiLeaveBar(root), "이동").click(); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "연결");
  await uiNavButton(root, "인물").click(); await tick(5);
  assert.strictEqual(box().checked, true, "the saved value, not the one left behind");
});

test("a screen read slower than 200ms says so; the notice and its timer end with the read, a move and 닫기", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const status = { chip: "done", version: "fixture", chat: "A", generation: { critic: { provider: "openai" }, chat: {}, made: 1 }, embedding: {}, activity: [] };
  const answers = [["/v2/runtime", async () => { await gate; return OK({ status, hud: {}, memory: null, delivery_timing: null }); }], ["/v2/settings/hud", OK({ enabled: false })], ["/v2/chats", OK({ chats: [] })],
    ["/v2/recovery", OK({ status: "not_configured", message: "update screen" })]];
  const s = uiSim(answers), root = s.ctx.document.body;
  s.ctx.setTab("dashboard");
  const slow = () => s.timers.filter((x) => x.ms === 200);
  const notice = () => uiAll(root).find((e) => uiText(e) === "불러오는 중..." && e.role === "status");
  const opened = s.ctx.openSettings(); await tick(5);
  // UI v3: the home reads on its own, so its timer took over from the screen's
  assert.strictEqual(slow().length, 2);
  assert.ok(slow()[0].cleared && !slow()[1].cleared && !notice(), "one timer, nothing yet before 200ms");
  slow()[1].fn();
  assert.ok(notice() && notice().parent.children[0].className === "ac2-v3-home" && notice().parent.children.indexOf(notice()) === 1, "beside the screen's own part");
  // another screen: the notice goes with the one left
  await uiNavButton(root, "연결").click();
  assert.ok(!notice());
  assert.strictEqual(slow().length, 3);
  assert.ok(slow()[2].cleared, "the screen was drawn");
  release(); await opened;
  assert.ok(!notice() && uiScreenTitle(root) === "연결");
  slow()[1].fn(); // a late call draws nothing over the screen shown now
  assert.ok(!notice());
  // closed while the read is still out
  let end;
  const shut = uiSim([["/v2/runtime", () => new Promise((r) => { end = () => r(OK({ status, hud: {}, memory: null, delivery_timing: null })); })], ...answers.slice(1)]);
  shut.ctx.setTab("dashboard");
  const opening = shut.ctx.openSettings(); await tick(5);
  assert.ok(shut.timers.some((x) => x.ms === 200 && !x.cleared));
  await uiLabelled(shut.ctx.document.body, "닫기").click();
  assert.ok(shut.timers.filter((x) => x.ms === 200).every((x) => x.cleared), "no timer left after closing");
  end(); await opening;
});

test("this turn: the heading tells the body lines apart, and 기억에서 수정 opens that memory in the list", async () => {
  const heading = (root) => uiAll(root).filter((e) => e.tag === "h2").map(uiText).find((x) => x.startsWith("넣은 기억"));
  const plain = uiSim([["/v2/deliveries/latest", OK(GIVEN)]]);
  await plain.ctx.turnTab(plain.body);
  uiRecordPart(plain.body, "고른 과정");
  assert.strictEqual(heading(plain.body), "넣은 기억 2개");
  assert.ok(plain.btn("전체 2"));
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, body_lines: GIVEN_BODY })],
    ["/v2/memories", OK({ total: 2, memories: [{ id: "M9", turn: 5, kind: "fact", body: "다른 기억" }, { id: "M7", turn: 4, kind: "fact", body: "리나는 매일 밤 보고한다", about: "리나" }] })]]);
  s.ctx.setTab("turn"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const items = () => uiAll(root).filter((e) => e.className === "ac2-item");
  uiRecordPart(root, "고른 과정");
  assert.strictEqual(heading(root), "넣은 기억 2개 (신체 3건 포함)");
  assert.ok(uiButton(root, "전체 5"));
  assert.ok(!uiButton(items()[1], "기억에서 보기"), "a secret's row is veiled first");
  await uiButton(items()[1], "보기").click();
  assert.ok(uiButton(items()[1], "기억에서 보기") && !uiButton(items()[1], "기억에서 수정"), "one read from the parent chat is not edited here");
  for (const row of items().slice(2)) assert.ok(!uiButton(row, "기억에서 수정"), "a body line is not a memory");
  await uiButton(items()[0], "기억에서 수정").click(); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "기억");
  // UI v3: its row is opened in place, with its editor one press away
  assert.deepStrictEqual(uiMemRows(root).filter((e) => e["data-open"] === "true").map((e) => e["data-memory-id"]), ["M7"], "that memory's row alone is open");
  await uiButton(root, "고치기").click();
  const editors = uiAll(root).filter((e) => e.tag === "textarea" && e["aria-label"] === "기억 내용");
  assert.deepStrictEqual(editors.map((e) => e.value), ["리나는 매일 밤 보고한다"], "and it is that memory's editor");
  // one the list does not have is said so
  await uiNavButton(root, "자세한 기록").click(); await tick(5);
  await uiButton(items()[1], "보기").click();
  await uiButton(items()[1], "기억에서 보기").click(); await tick(5);
  assert.ok(uiText(root).includes("고른 기억 M2을 이 목록에서 찾지 못했어요."), uiText(root));
});

test("the shell's styles and labels: the overlay above the bottom bar, a sticky top, checkbox class, Korean awareness labels, the HUD's buttons", async (t) => {
  const z = (cls) => Number(SRC.match(new RegExp("\\." + cls + "\\{[^}]*z-index:(\\d+)"))[1]);
  assert.strictEqual(z("ac2-overlay"), 30);
  assert.ok(z("ac2-overlay") > z("ac2-bottom") && z("ac2-bottom") > z("ac2-top-wrap"));
  assert.match(SRC, /html\{overflow-x:hidden\} body\{overflow-x:clip\}/);
  assert.doesNotMatch(SRC, /html,body\{overflow-x:hidden\}/);
  assert.match(SRC, /\.ac2-content\{[^}]*overflow-x:clip/);
  assert.match(SRC, /\.ac2-top-wrap\{position:sticky;top:0;z-index:12;background:var\(--frame\)\}/);
  assert.match(SRC, /@media \(prefers-reduced-motion:reduce\)\{\*\{transition:none!important\}\}/);
  const boxes = SRC.match(/el\("input", \{[^}]*type: "checkbox"[^}]*\}/g);
  assert.ok(boxes.length > 0);
  for (const box of boxes) assert.match(box, /class: "[^"]*ac2-check/, box);
  assert.strictEqual((SRC.match(/type: "checkbox"/g) || []).length, boxes.length, "every checkbox is made in one of these");
  assert.ok(!SRC.includes("\u00b7"));
  assert.doesNotMatch(SRC, /\bwindow\.(?:confirm|alert|prompt)\b/);
  // awareness: Korean labels and the drawn lock
  const memory = { id: "M10", turn: 2, turn_id: 12, kind: "event", body: "a scene" };
  const s = uiSim([["/v2/memories", OK({ total: 1, memories: [memory] })],
    ["/v2/memories/detail", OK({ memory, awareness_edit: { editable: true, direct: [{ target: "M10", kind: "knows", person_id: "N1", name: "리나", editable: true }],
      inherited: [{ kind: "unaware", person_id: "N3", name: "도윤", origin_id: "M3", origin_chat: "P", origin_turn: 9, reason: "secret_below" }], known_people: [{ id: "N1", name: "리나" }] } })]]);
  s.ctx.setSub("list"); await s.ctx.memoriesTab(s.body);
  await s.btn("원문/근거").click(); await afterTasks();
  const text = uiText(s.body);
  assert.ok(text.includes("인지 설정 (직접 지정)") && text.includes("보호 경계 (물려받음, 읽기 전용)"), text);
  assert.doesNotMatch(text, /Direct|Inherited|unaware|hide_from|\u{1F512}/u);
  const inherited = uiAll(s.body).find((e) => e.className === "ac2-tag" && uiText(e).startsWith("도윤, 모름(비밀)"));
  assert.ok(inherited && inherited.children[0].tag === "svg", "the drawn lock");
  assert.deepStrictEqual(uiAll(s.body).find((e) => e["aria-label"] === "인지 종류").children.map(uiText), ["모름(비밀)", "숨김", "앎"]);
  // the HUD's buttons open the screens they name
  const view = u6View(false); view.settings.compact = false;
  const h = await u6Host({ hud: view, settingsDOM: true });
  t.after(h.close);
  assert.ok(!hudButton(h, "설정 열기"));
  await hudButton(h, "넣은 기억 보기").click();
  assert.strictEqual(uiScreenTitle(h.frame), "홈");
  await uiCloseSettings(h.frame);
  await hudButton(h, "답이 이상했나요?").click();
  assert.strictEqual(uiScreenTitle(h.frame), "답이 이상했나요?");
});

test("연결: the address and token come first while the backend does not answer, the diagram first when it does", async () => {
  const places = (root) => {
    const all = uiAll(root), url = all.findIndex((e) => e.id === "ac2-url"), diagram = all.findIndex((e) => e.tag === "h2" && uiText(e) === "연결 구조도");
    assert.ok(url >= 0 && diagram >= 0 && uiShown(all[url]) && uiShown(all[diagram]));
    assert.strictEqual(all.filter((e) => e.tag === "h2" && uiText(e) === "연결 구조도").length, 1);
    return url < diagram ? "address" : "diagram";
  };
  const down = { ok: false, kind: "connect_failed" };
  const off = leaveSim([["/v2/system", down], ["/version", down]]);
  off.ctx.setTab("system"); await off.ctx.openSettings(); await tick(5);
  assert.strictEqual(places(off.ctx.document.body), "address");
  assert.ok(!uiButton(off.ctx.document.body, "다음: 평론가 설정"), "no next step before a connection");
  // already known to be offline: at once, before the diagram's own read ends
  const known = leaveSim([["/v2/system", () => new Promise(() => {})], ["/version", down]]);
  vm.runInContext('lastChipState = "offline"', known.ctx);
  known.ctx.setTab("system"); await known.ctx.openSettings(); await tick(5);
  assert.strictEqual(places(known.ctx.document.body), "address");
  const on = leaveSim(), root = on.ctx.document.body;
  vm.runInContext('modelsSub = "prep"', on.ctx);
  on.ctx.setTab("system"); await on.ctx.openSettings(); await tick(10);
  assert.strictEqual(places(root), "diagram");
  // connected: the next step opens the critic's part, whichever part was last open
  await uiButton(root, "다음: 평론가 설정").click(); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "AI 모델");
  assert.ok(uiAll(root).some((e) => e.id === "ac2-model"));
});

// ---- Unsaved edits, jumps between screens and late answers.
const uiField = (root, id) => uiAll(root).find((e) => e.id === id);
const uiLabelled = (root, label) => uiAll(root).find((e) => e["aria-label"] === label);
const uiStay = (root) => uiButton(uiLeaveBar(root), "계속 편집").click();
const uiLeave = (root) => uiButton(uiLeaveBar(root), "이동").click();

test("this turn: a parent chat's secret memory opens folded and is never edited, only in the chat it was read in, and a failed list forgets it", async () => {
  // the list row reads as this chat's own memory: only the row pressed told it was inherited
  const secret = { id: "M2", turn: 1, turn_id: 11, kind: "view", body: "카일은 왕자다", owner: "리나", secret: true };
  let fail = false;
  const s = uiSim([["/v2/deliveries/latest", OK(GIVEN)], ["/v2/memories/detail", OK({ turn: 1, memory: secret })],
    ["/v2/memories", () => (fail ? { ok: false, kind: "connect_failed" } : OK({ total: 1, memories: [secret] }))]]);
  s.ctx.setTab("turn"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const jump = async (before = () => {}) => {
    await uiNavButton(root, "자세한 기록").click(); await tick(5);
    uiRecordPart(root, "고른 과정");
    const items = () => uiAll(root).filter((e) => e.className === "ac2-item");
    await uiButton(items()[1], "보기").click(); // veiled in this list too
    const row = items()[1];
    before();
    await uiButton(row, "기억에서 보기").click(); await tick(5);
    assert.strictEqual(uiScreenTitle(root), "기억");
  };
  const details = () => s.calls.filter((c) => c.path.startsWith("/v2/memories/detail?")).length;
  const opened = () => uiMemRows(root).filter((e) => e["data-open"] === "true").map((e) => e["data-memory-id"]);
  const FOLDED = "비밀 기억이라 내용과 근거를 가려 두었어요";
  const closed = (why) => {
    assert.ok(!uiLabelled(root, "기억 내용"), why + ": no editor");
    assert.ok(!uiButton(root, "고치기"), why + ": no way to it");
    assert.ok(!uiText(root).includes("이 말에서 나왔어요") && !uiText(root).includes("카일은 왕자다"), why + ": no source, no text");
    assert.strictEqual(details(), 0, why + ": nothing read");
  };
  await jump();
  closed("the veil on");
  assert.ok(uiText(root).includes(FOLDED));
  assert.deepStrictEqual(opened(), ["M2"]);
  // the chat in view changed to the parent meanwhile
  await jump(() => { s.view.id = "P"; });
  closed("another chat");
  assert.ok(uiMemRows(root).length === 1 && !opened().length && !uiText(root).includes("찾지 못했어요"));
  s.view.id = "A";
  // the list could not be read: the memory is not opened by a later visit
  fail = true;
  await jump();
  closed("a failed list");
  fail = false;
  await uiNavButton(root, "자세한 기록").click(); await tick(5);
  await uiNavButton(root, "기억").click(); await tick(5);
  assert.strictEqual(uiMemRows(root).length, 1);
  closed("a later visit");
  assert.ok(!opened().length && !uiText(root).includes("찾지 못했어요"));
  // the reader opens it
  await jump();
  await uiButton(uiMemRows(root)[0], "보기").click(); await tick(5);
  assert.ok(uiText(root).includes("카일은 왕자다") && uiText(root).includes("이 말에서 나왔어요") && details() === 1);
  assert.ok(!uiText(root).includes(FOLDED) && !uiButton(root, "고치기") && uiText(root).includes("여기서는 읽기만 해요"));
});

test("a parent chat's memory that is no secret opens its source, still not its editor", async () => {
  const given = { ...GIVEN, memories: [{ ...GIVEN.memories[1], secret: false }] };
  const row = { id: "M2", turn: 1, turn_id: 11, kind: "view", body: "카일은 왕자다", owner: "리나" };
  const s = uiSim([["/v2/deliveries/latest", OK(given)], ["/v2/memories/detail", OK({ turn: 1, memory: row })], ["/v2/memories", OK({ total: 1, memories: [row] })]]);
  s.ctx.setTab("turn"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  uiRecordPart(root, "고른 과정");
  await uiButton(root, "기억에서 보기").click(); await tick(5);
  assert.ok(uiText(root).includes("이 말에서 나왔어요") && uiText(root).includes("여기서는 읽기만 해요"), uiText(root));
  assert.strictEqual(s.calls.filter((c) => c.path.startsWith("/v2/memories/detail?")).length, 1, "its source is read");
  assert.ok(!uiLabelled(root, "기억 내용") && !uiButton(root, "고치기"));
});

test("a save on its way lets only its own values go: another form's edit, or one typed after 저장, is still asked about", async () => {
  const finish = [];
  const s = leaveSim([["/v2/settings/models", (b) => b ? new Promise((r) => { finish.push(() => r(OK({ ...LEAVE_MODELS, critic: { ...b.critic } }))); }) : OK(JSON.parse(JSON.stringify(LEAVE_MODELS)))]]);
  s.ctx.setTab("models"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const f = (id) => uiField(root, id);
  const away = () => uiNavButton(root, "연결").click();
  f("ac2-model").value = "sent";
  let pending = uiButton(root, "평론가/임베딩 저장").click(); await tick(1);
  f("ac2-prompt").value = "typed prompt";
  await away();
  assert.ok(uiLeaveBar(root), "the prompt is not part of this save");
  await uiStay(root);
  f("ac2-prompt").value = "critic prompt";
  f("ac2-model").value = "typed after 저장";
  await away();
  assert.ok(uiLeaveBar(root), "typed after it was sent");
  // back to what was sent: once it is saved the open question goes
  f("ac2-model").value = "sent";
  finish.shift()(); await pending; await tick(5);
  assert.ok(!uiLeaveBar(root) && uiScreenTitle(root) === "AI 모델");
  // the unchanged form goes at once
  f("ac2-model").value = "sent again";
  pending = uiButton(root, "평론가/임베딩 저장").click(); await tick(1);
  await away();
  assert.ok(!uiLeaveBar(root) && uiScreenTitle(root) === "연결");
  finish.shift()(); await pending;
});

test("a prompt edit kept while the saved models are read again is asked about during the read and after it failed", async () => {
  let reread = null;
  const s = leaveSim([["/v2/settings", () => reread]]);
  s.ctx.setTab("models"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const f = (id) => uiField(root, id);
  const away = () => uiNavButton(root, "연결").click();
  f("ac2-prompt").value = "kept edit";
  f("ac2-model").value = "saved";
  let release;
  reread = new Promise((r) => { release = r; });
  const pending = uiButton(root, "평론가/임베딩 저장").click(); await tick(5);
  assert.ok(!f("ac2-model"), "the screen is being read again");
  await away();
  assert.ok(uiLeaveBar(root), "during the read");
  await uiStay(root);
  release({ ok: false, code: "store_failed" }); await pending; await tick(5);
  assert.strictEqual(f("ac2-prompt").value, "kept edit");
  await away();
  assert.ok(uiLeaveBar(root), "after the failed read");
  await uiStay(root);
  f("ac2-prompt").value = "critic prompt";
  reread = null;
  await away();
  assert.strictEqual(uiScreenTitle(root), "연결");
});

test("an unsaved preset draft stays open through a critic or embedding save and a preset applied to either, and can still be saved", async () => {
  const chatPreset = { id: "a", kind: "chat", name: "Day", provider: "openai", model: "gpt-x", url: "", origin: "https://api.openai.com", has_key: true, supported_targets: TYPED_TARGETS.chat };
  const vecPreset = { id: "c", kind: "embedding", name: "Vec", provider: "voyageai", model: "voyage-3", url: "", origin: "https://api.voyageai.com", has_key: true, supported_targets: TYPED_TARGETS.embedding };
  for (const [preset, role] of [[chatPreset, "평론가"], [vecPreset, "임베딩"]]) {
    const s = await typedPresetScreen([preset]);
    s.view.embed_providers = [{ id: "voyageai", label: "Voyage", default_url: "https://api.voyageai.com/v1", default_model: "voyage-3", needs_key: true }];
    await s.models();
    await s.click("+ 새 프리셋");
    s.f("ac2-pre-name").value = "초안";
    const name = s.f("ac2-pre-name");
    s.f("ac2-model").value = "critic saved";
    await s.click("평론가/임베딩 저장");
    assert.strictEqual(s.view.critic.model, "critic saved");
    assert.strictEqual(s.f("ac2-pre-name"), name, role + ": the same editor after the save");
    assert.strictEqual(name.value, "초안");
    await s.click(role);
    await s.click("적용");
    assert.strictEqual(s.posts.at(-1).url, "/v2/models/presets/apply");
    assert.strictEqual(s.f("ac2-pre-name"), name, role + ": the same editor after the preset was applied");
    assert.strictEqual(name.value, "초안");
    await s.choose("ac2-pre-prov", s.f("ac2-pre-prov").children.map((o) => o.value).find(Boolean));
    s.f("ac2-pre-model").value = "draft-model";
    await s.click("프리셋 저장");
    assert.strictEqual(s.store.at(-1).name, "초안");
    assert.strictEqual(s.store.at(-1).model, "draft-model");
    assert.ok(!s.f("ac2-pre-name"), "closed once it is saved");
  }
  // the draft is an unsaved edit of its screen
  const s = leaveSim();
  s.ctx.setTab("models"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  await uiButton(root, "+ 새 프리셋").click(); await tick(5);
  uiField(root, "ac2-pre-name").value = "초안";
  await uiNavButton(root, "연결").click();
  assert.ok(uiLeaveBar(root) && uiField(root, "ac2-pre-name").value === "초안");
});

test("the body screen asks about every person's drafts and the direct record, 이동 drops them all, and a record on its way is not one", async () => {
  const person = (who, name) => ({ who, name, spec: { cycle_days: 28, can_conceive: true, cycle_enabled: true }, intensity: { cramps: 1, recovery_speed: 1 }, traits: {}, facts: [], state: { now: "Day 12", lines: ["cycle day 3"] } });
  let finish;
  const s = leaveSim([["/v2/body", OK({ cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, people: [person("N1", "리나"), person("N2", "세라")] })],
    ["/v2/body/record", () => new Promise((r) => { finish = () => r(OK({ status: "ok" })); })], ["/v2/names", OK({ names: [], merges: [] })]]);
  s.ctx.setTab("memories"); s.ctx.setSub("body"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const box = () => uiAll(root).find((e) => e.type === "checkbox" && e.parent.tag === "label" && uiText(e.parent).trim() === "임신 가능");
  const day = () => uiLabelled(root, "작중 날"), kind = () => uiLabelled(root, "기록할 일");
  const away = () => uiNavButton(root, "연결").click();
  const back = async () => { await uiNavButton(root, "인물").click(); await tick(5); };
  // the first person's edits, asked about while the second is shown
  box().checked = false; box().listeners.change();
  day().value = "Day 13"; day().listeners.input();
  kind().value = "pregnancy_confirmed"; kind().listeners.change();
  await uiBodyChip(root, "N2").click();
  await away();
  assert.ok(uiLeaveBar(root), "the person not shown counts too");
  await uiStay(root);
  box().checked = false; box().listeners.change();
  await away();
  await uiLeave(root); await tick(5);
  assert.strictEqual(uiScreenTitle(root), "연결");
  await back();
  for (const who of ["N1", "N2"]) {
    await uiBodyChip(root, who).click();
    assert.strictEqual(box().checked, true, who);
    assert.strictEqual(day().value, "", who);
    assert.strictEqual(kind().value, "period_start", who);
  }
  // the record alone is an unsaved edit
  day().value = "Day 14"; day().listeners.input();
  await away();
  assert.ok(uiLeaveBar(root));
  await uiStay(root);
  // sent as it is: nothing to ask; changed after that: asked
  const pending = uiButton(root, "기록").click(); await tick(1);
  day().value = "Day 15"; day().listeners.input();
  await away();
  assert.ok(uiLeaveBar(root), "typed after it was sent");
  await uiStay(root);
  day().value = "Day 14"; day().listeners.input();
  await away();
  assert.ok(!uiLeaveBar(root) && uiScreenTitle(root) === "연결");
  finish(); await pending;
  await back();
  assert.strictEqual(day().value, "", "recorded: no draft left");
});

test("the connection form: an edit takes 다음 away at once and is asked about, and leaving or 닫기 ends its delayed check", async () => {
  let saved = { url: "http://first.example", token: "one" };
  const open = async () => {
    const s = leaveSim();
    s.ctx.conn = async () => ({ ...saved });
    s.ctx.saveConn = async (next) => { saved = { url: next.url, token: next.token }; return true; };
    s.ctx.setTab("system"); await s.ctx.openSettings(); await tick(10);
    const root = s.ctx.document.body;
    return { s, root, next: () => uiButton(root, "다음: 평론가 설정"), typing: () => s.timers.filter((x) => x.ms === 800),
      type: (id, value) => { const e = uiField(root, id); e.value = value; e.listeners.input(); }, versions: () => s.calls.filter((c) => c.path === "/version").length };
  };
  for (const [id, value] of [["ac2-url", "http://second.example"], ["ac2-token", "two"]]) {
    const c = await open();
    assert.ok(c.next(), "connected");
    c.type(id, value);
    assert.ok(!c.next(), id + ": it was about the values before");
    assert.strictEqual(c.typing().length, 1);
    await uiNavButton(c.root, "AI 모델").click();
    assert.ok(uiLeaveBar(c.root) && uiField(c.root, id).value === value, id);
    await uiStay(c.root);
    assert.ok(!c.typing()[0].cleared, "still to be checked while it is edited");
    await uiNavButton(c.root, "AI 모델").click();
    await uiLeave(c.root); await tick(5);
    assert.ok(c.typing().every((x) => x.cleared), id + ": ended on leaving");
    const before = c.versions();
    c.typing()[0].fn(); await tick(5); // even one that fires late
    assert.strictEqual(c.versions(), before);
    assert.deepStrictEqual(saved, { url: "http://first.example", token: "one" });
  }
  const shut = await open();
  shut.type("ac2-token", "two");
  await uiLabelled(shut.root, "닫기").click();
  assert.ok(shut.typing().every((x) => x.cleared), "ended on 닫기");
  // a test that worked keeps the values: nothing left to ask
  const tested = await open();
  tested.type("ac2-url", "http://second.example");
  await uiButton(tested.root, "연결 시험").click(); await tick(5);
  assert.strictEqual(saved.url, "http://second.example");
  assert.ok(tested.next());
  await uiNavButton(tested.root, "AI 모델").click(); await tick(5);
  assert.ok(!uiLeaveBar(tested.root) && uiScreenTitle(tested.root) === "AI 모델");
});

test("분량과 자리: a budget typed before the saved settings arrive is asked about at once and stays an edit after them", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const s = leaveSim([["/v2/settings", async () => { await gate; }]]);
  s.ctx.setTab("delivery");
  const opened = s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const f = (id) => uiField(root, id);
  const away = () => uiNavButton(root, "연결").click();
  f("ac2-mem").value = "1234"; f("ac2-mem").listeners.input();
  await away();
  assert.ok(uiLeaveBar(root), "before the settings are read");
  await uiStay(root);
  release(); await opened; await tick(5);
  assert.strictEqual(f("ac2-mem").value, "1234");
  assert.strictEqual(f("ac2-sec").value, "3000", "an untouched field takes the saved value");
  await away();
  assert.ok(uiLeaveBar(root), "still unsaved");
  await uiStay(root);
  f("ac2-mem").value = "3000";
  await away();
  assert.strictEqual(uiScreenTitle(root), "연결", "the saved value again");
});

test("an edit made while a save waits for the model's capabilities is sent with it, never told as saved without being sent", async () => {
  const prep = await u5Screen();
  Object.assign(prep.prepView["/v2/settings/preprocess"], { mode: "ai_jev", ai_own: true, ai: { provider: "openai", model: "first", key_set: true } });
  Object.assign(prep.prepView["/v2/settings/decision"], { provider: "typesafe", model: "jev-1.13.0", key_set: true });
  await prep.prep();
  let release = prep.holdCapabilities();
  prep.f("ac2-prep-ai-model").value = "second"; prep.f("ac2-prep-ai-model").listeners.input();
  let pending = prep.click("저장"); await tick(1);
  assert.strictEqual(prep.posts.length, 0, "waiting");
  prep.f("ac2-dec-model").value = "typed while waiting";
  release(); await pending;
  assert.deepStrictEqual(prep.posts.map((p) => p.url), ["/v2/settings/decision", "/v2/settings/preprocess"]);
  assert.strictEqual(prep.posts[0].body.model, "typed while waiting");
  assert.strictEqual(prep.posts[1].body.ai.model, "second");
  assert.strictEqual(prep.f("ac2-dec-model").value, "typed while waiting");

  const pub = await u5Screen();
  await pub.models();
  const narrative = () => pub.posts.filter((p) => p.url === "/v2/settings/narrative");
  release = pub.holdCapabilities();
  pub.f("ac2-pub-ai-model").value = "second"; pub.f("ac2-pub-ai-model").listeners.input();
  pending = pub.click("출판사 설정 저장"); await tick(1);
  pub.f("ac2-guide-chars").value = "4350";
  release(); await pending;
  assert.deepStrictEqual(narrative().map((p) => p.body.chars), [4350]);
  assert.strictEqual(pub.f("ac2-guide-chars").value, "4350");
  // a budget made wrong while waiting is told, not sent
  release = pub.holdCapabilities();
  pub.f("ac2-pub-ai-model").value = "third"; pub.f("ac2-pub-ai-model").listeners.input();
  pending = pub.click("출판사 설정 저장"); await tick(1);
  pub.f("ac2-guide-chars").value = "12x";
  release(); await pending;
  assert.strictEqual(narrative().length, 1);
  assert.strictEqual(pub.f("ac2-guide-chars").value, "12x");
  assert.ok(pub.text(pub.body).includes("0 이상의 정수"));
});

test("dashboard: a chat list without a list, missing parts and a failed state without a count are read as they are", async () => {
  const status = (more = {}) => ({ chip: "done", version: "fixture", chat: "A", generation: { critic: { provider: "openai" }, chat: {}, made: 0 }, embedding: { state: "idle" }, activity: [], ...more });
  let chats = { chats: [] };
  const open = async (view, list) => {
    chats = list;
    const s = uiSim([["/v2/runtime", OK(view)], ["/v2/settings/hud", OK({ enabled: false })], ["/v2/chats", () => OK(chats)]]);
    await s.ctx.statusTab(s.body); await tick(5);
    return s;
  };
  for (const chat of [{ given_up: 0 }, {}]) {
    const s = await open(status({ chip: "given_up", generation: { critic: { provider: "openai" }, chat } }), { chats: [] });
    const card = uiKpi(s.body, "기억 반영");
    assert.strictEqual(uiText(uiAll(card).find((e) => e.className === "ac2-big ac2-t-warn")), "확인 필요");
    assert.ok(uiText(card).includes("실패한 턴이 있는 채팅을 확인해 주세요") && !uiText(card).includes("최신"));
    assert.ok(uiButton(card, "채팅 보기"));
  }
  assert.ok(uiStartCard((await open(status(), { chats: [], total: 0 })).body), "an empty archive");
  assert.ok(!uiStartCard((await open(status(), { chats: null, total: null })).body), "no list says nothing about an empty archive");
  const bare = await open(status({ generation: null, embedding: null, activity: null, injection: { stages: [null, { name: "embed", ms: 5 }] } }), { chats: [] });
  assert.ok(uiKpi(bare.body, "기억 반영") && uiText(bare.body).includes("이번 턴 처리 흐름"));
  // the chats list is kept for one connection only
  const s = await open(status(), { chats: [], total: 0 });
  const reads = () => s.calls.filter((c) => c.path === "/v2/chats").length;
  const again = async () => { s.body.replaceChildren(); await s.ctx.statusTab(s.body); await tick(5); };
  const first = reads();
  await again();
  assert.strictEqual(reads(), first, "the same connection");
  s.ctx.conn = async () => ({ url: "http://other.example", token: "two" });
  await again();
  assert.strictEqual(reads(), first + 1, "another connection");
});

test("the slow-read notice belongs to the part shown: another part of 설정 takes it over, and a screen already drawn has none", async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const s = leaveSim([["/v2/settings", async () => { await gate; }]]);
  s.ctx.setTab("models");
  const opened = s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  const slow = (x = s) => x.timers.filter((t) => t.ms === 200);
  const notices = () => uiAll(root).filter((e) => e.role === "status" && uiText(e) === "불러오는 중...").length;
  assert.strictEqual(slow().length, 1);
  const moved = uiNavButton(root, "기억 고르기").click(); await tick(1);
  assert.ok(slow()[0].cleared, "the part left");
  assert.ok(slow().length === 2 && !slow()[1].cleared);
  slow()[0].fn();
  assert.strictEqual(notices(), 0);
  slow()[1].fn();
  assert.strictEqual(notices(), 1);
  release(); await moved; await opened; await tick(5);
  assert.ok(notices() === 0 && uiField(root, "ac2-prep-mode"));
  // 연결 is drawn before its last part is read
  let answer;
  const sys = leaveSim([["/v2/system", () => new Promise((r) => { answer = () => r(OK({ db_ready: true })); })]]);
  sys.ctx.setTab("system");
  const opening = sys.ctx.openSettings(); await tick(10);
  assert.ok(uiField(sys.ctx.document.body, "ac2-url") && slow(sys).length === 1 && slow(sys)[0].cleared);
  answer(); await opening;
});

test("연결: a connection that works again puts the diagram first and leaves the form as it is", async () => {
  let up = false;
  const down = { ok: false, kind: "connect_failed" };
  const s = leaveSim([["/v2/system", () => (up ? OK({ db_ready: true, database_version: "fixture-db" }) : down)], ["/version", () => (up ? OK({ version: "fixture" }) : down)]]);
  s.ctx.setTab("system"); await s.ctx.openSettings(); await tick(10);
  const root = s.ctx.document.body;
  const at = (match) => uiAll(root).findIndex(match);
  const url = uiField(root, "ac2-url"), diagram = (e) => e.tag === "h2" && uiText(e) === "연결 구조도";
  assert.ok(at((e) => e === url) < at(diagram), "the address first while it is down");
  const form = url.parent;
  up = true;
  await uiButton(root, "연결 시험").click(); await tick(10);
  assert.ok(at(diagram) < at((e) => e === url), "the diagram first");
  assert.ok(uiText(root).includes("fixture-db"), "read again");
  assert.strictEqual(uiAll(root).filter(diagram).length, 1);
  assert.ok(uiField(root, "ac2-url") === url && url.parent === form && url.isConnected, "the same form");
});

test("maintenance: the reset button stays off while a reset is on its way, whatever is typed, and comes back after a failure", async () => {
  let finish;
  const s = uiSim([["/v2/settings/hud", OK({ enabled: true, compact: true })], ["/v2/runtime", OK({ embedding: { waiting_vectors: 0, failures: 0 } })],
    ["/v2/system/reset", () => new Promise((r) => { finish = r; })]]);
  s.body.append(s.ctx.maintenanceBox());
  await tick(5);
  const button = () => s.btn("전체 DB 초기화"), phrase = uiLabelled(s.body, "초기화 확인 문구");
  phrase.value = "전체 DB 초기화"; phrase.listeners.input();
  const pending = button().click(); await tick(1);
  assert.strictEqual(button().disabled, true);
  phrase.listeners.input();
  assert.strictEqual(button().disabled, true, "typing does not turn it on");
  await button().listeners.click();
  assert.strictEqual(s.posts("/v2/system/reset").length, 1);
  finish({ ok: false, status: 500, code: "store_failed" }); await pending;
  assert.strictEqual(button().disabled, false, "the phrase is still there to try again");
  assert.strictEqual(phrase.value, "전체 DB 초기화");
});

// ---- Late answers and overlapping writes.
// holds each POST to path until the test answers it; other requests pass
const uiHoldPosts = (s, path) => {
  const real = s.ctx.bridge, held = [];
  s.ctx.bridge = (p, init) => (p === path && init.method === "POST"
    ? new Promise((answer) => { held.push({ answer, body: init.body ? JSON.parse(init.body) : null }); }) : real(p, init));
  return held;
};

test("a memory opened as the parent chat's has no edit buttons though its list row does not say inherited, also after the list is drawn again", async () => {
  const rows = [{ id: "M2", turn: 1, turn_id: 11, kind: "view", body: "카일은 왕자다", owner: "리나" }, { id: "M7", turn: 4, turn_id: 14, kind: "fact", body: "리나는 보고한다" }];
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, memories: [{ ...GIVEN.memories[1], secret: false }] })],
    ["/v2/memories/detail", OK({ turn: 1, memory: rows[0] })], ["/v2/memories", OK({ total: 2, memories: rows })]]);
  s.ctx.setTab("turn"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  uiRecordPart(root, "고른 과정");
  await uiButton(root, "기억에서 보기").click(); await tick(5);
  const row = (id) => uiAll(root).find((e) => e["data-memory-id"] === id);
  const ACTS = ["고치기", "늘 넣기", "넣지 않기", "지우기"];
  const shown = (id) => ACTS.filter((label) => uiButton(row(id), label));
  assert.strictEqual(row("M2")["data-open"], "true");
  assert.deepStrictEqual(shown("M2"), []);
  await uiMemOpen(row("M7"));
  assert.deepStrictEqual(shown("M7"), ACTS, "this chat's own memory");
  await uiButton(root, "여러 개 고르기").click(); await tick(5);
  for (const id of ["M2", "M7"]) if (row(id)["data-open"] !== "true") await uiMemOpen(row(id));
  assert.deepStrictEqual(shown("M2"), [], "drawn again");
  assert.strictEqual(uiAll(row("M2")).find((e) => e.type === "checkbox").disabled, true, "not chosen for deletion either");
  assert.strictEqual(shown("M7").length, 4);
});

test("going back to the original value while its save is on its way is asked about; the value sent is not", async () => {
  const person = { who: "N1", name: "리나", spec: { cycle_days: 28, can_conceive: true, cycle_enabled: true }, intensity: { cramps: 1, recovery_speed: 1 }, traits: {}, facts: [], state: { now: "Day 12", lines: ["cycle day 3"] } };
  const byId = (id) => (root) => uiField(root, id);
  const cases = [
    ["critic", "models", "/v2/settings/models", byId("ac2-model"), "changed", "평론가/임베딩 저장"],
    ["prompt", "models", "/v2/settings/prompt", byId("ac2-prompt"), "changed", "지시문 저장"],
    ["publisher", "help", "/v2/settings/narrative", byId("ac2-guide-chars"), "4321", "출판사 설정 저장"],
    ["delivery", "delivery", "/v2/settings/memory", byId("ac2-mem"), "1234", "저장"],
    ["prep", "prep", "/v2/settings/decision", byId("ac2-prep-mode"), "ai", "저장"],
    ["body record", "body", "/v2/body/record", (root) => uiLabelled(root, "작중 날"), "Day 13", "기록"]];
  for (const [name, tab, path, find, changed, label] of cases) {
    const s = leaveSim([["/v2/body", OK({ cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, people: [person] })], ["/v2/names", OK({ names: [], merges: [] })]]);
    if (tab === "body") { s.ctx.setTab("memories"); s.ctx.setSub("body"); } else s.ctx.setTab(tab === "help" ? "models" : tab);
    await s.ctx.openSettings(); await tick(5);
    const root = s.ctx.document.body;
    if (tab === "help") { await uiNavButton(root, "답 도와주기").click(); await tick(5); } // UI v3: the publisher's own part
    const held = uiHoldPosts(s, path);
    const field = find(root), original = field.value;
    const set = (value) => { field.value = value; for (const ev of ["input", "change"]) if (field.listeners[ev]) field.listeners[ev](); };
    const away = () => uiNavButton(root, "연결").click();
    set(changed);
    let button; // the one nearest to the field: both prompts have the same label
    for (let at = field.parent; at && !button; at = at.parent) button = uiButton(at, label);
    const pending = button.click(); await tick(5);
    assert.strictEqual(held.length, 1, name + ": sent");
    set(original);
    await away();
    assert.ok(uiLeaveBar(root), name + ": the original value again");
    await uiStay(root);
    set(changed);
    await away();
    assert.ok(!uiLeaveBar(root) && uiScreenTitle(root) === "연결", name + ": the value sent");
    held[0].answer({ ok: false, code: "store_failed" }); await pending;
  }
});

test("preprocessing: a save pressed while another is on its way is told so and sends nothing, so an older value never lands last", async () => {
  const s = leaveSim();
  s.ctx.setTab("prep"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body, sent = [];
  const held = uiHoldPosts(s, "/v2/settings/decision"), real = s.ctx.bridge;
  s.ctx.bridge = (p, init) => {
    if (init.method === "POST") sent.push([p, init.body ? JSON.parse(init.body).mode : undefined]);
    return p === "/v2/settings/preprocess" && init.method === "POST" ? Promise.resolve(OK({})) : real(p, init);
  };
  const mode = () => uiField(root, "ac2-prep-mode"), save = () => uiButton(root, "저장").click();
  mode().value = "ai"; mode().listeners.change();
  const first = save(); await tick(5);
  mode().value = ""; mode().listeners.change();
  await save();
  assert.ok(uiText(root).includes("다른 작업을 처리하는 중이에요"));
  assert.deepStrictEqual(sent.map(([p]) => p), ["/v2/settings/decision"]);
  held[0].answer(OK({})); await first; await tick(5);
  assert.strictEqual(mode().value, "", "the newer choice stays");
  assert.ok(uiText(root).includes("새로 바꾼 값은 아직 저장하지 않았어요"));
  const second = save(); await tick(5);
  held[1].answer(OK({})); await second; await tick(5);
  assert.deepStrictEqual(sent, [["/v2/settings/decision", undefined], ["/v2/settings/preprocess", "ai"], ["/v2/settings/decision", undefined], ["/v2/settings/preprocess", ""]]);
});

test("the connection form: a check still on its way at 닫기 keeps no address or token", async () => {
  const s = leaveSim(), kept = [];
  s.ctx.conn = async () => ({ url: "http://first.example", token: "one" });
  s.ctx.saveConn = async (next) => { kept.push(next.token); return true; };
  s.ctx.setTab("system"); await s.ctx.openSettings(); await tick(10);
  const root = s.ctx.document.body, real = s.ctx.bridge, token = uiField(root, "ac2-token");
  let answer;
  s.ctx.bridge = (p, init) => (p === "/version" ? new Promise((r) => { answer = () => r(OK({ version: "fixture" })); }) : real(p, init));
  token.value = "two"; token.listeners.input();
  const pending = uiButton(root, "연결 시험").click(); await tick(5);
  assert.ok(answer, "asked");
  await uiLabelled(root, "닫기").click();
  answer(); await pending; await tick(5);
  assert.deepStrictEqual(kept, []);
});

test("관리 drawn again while a full reset is on its way keeps its button off, sends no second one, and turns it on afterwards", async () => {
  const s = leaveSim();
  s.ctx.setTab("update"); await s.ctx.openSettings(); await tick(10);
  const root = s.ctx.document.body, held = uiHoldPosts(s, "/v2/system/reset");
  const button = () => uiButton(root, "전체 DB 초기화");
  const type = () => { const e = uiLabelled(root, "초기화 확인 문구"); e.value = "전체 DB 초기화"; e.listeners.input(); };
  type();
  const old = button(), pending = old.click(); await tick(1);
  await uiNavButton(root, "분량과 자리").click(); await tick(5);
  await uiNavButton(root, "관리").click(); await tick(10);
  assert.ok(button() && button() !== old, "drawn again");
  assert.strictEqual(button().disabled, true);
  type();
  assert.strictEqual(button().disabled, true, "with the phrase typed too");
  await button().listeners.click();
  assert.strictEqual(held.length, 1);
  held[0].answer({ ok: false, code: "store_failed" }); await pending;
  assert.strictEqual(button().disabled, false, "the phrase is typed and nothing is on its way");
});

// ---- test.14 and test.15: the redrawn HUD, the quick fixes, the search by
// words and turn, the preset in use and the body's next card.
test("test.14 presets: the picker and 자주 바꾸는 것 choose the preset in use and mark it (사용 중)", async () => {
  const preset = (id, name, model) => ({ id, kind: "chat", name, provider: "openai", model, url: "", origin: "https://api.openai.com", has_key: true, supported_targets: TYPED_TARGETS.chat });
  const first = preset("a", "Day", "gpt-day"), used = preset("b", "Night", "gpt-night");
  const s = await typedPresetScreen([first, used]);
  Object.assign(s.view.critic, { provider: "openai", model: "gpt-night", url: "" });
  await s.models();
  const pick = () => s.f("ac2-pre-select");
  assert.strictEqual(pick().value, "b", "not the first one: the one in use");
  assert.deepStrictEqual(pick().children.map((o) => s.text(o).endsWith(" (사용 중)")), [false, true]);
  // applied to the critic: the mark follows, and the one shown stays shown
  await s.choose("ac2-pre-select", "a");
  await s.click("평론가");
  await s.click("적용");
  assert.strictEqual(s.view.critic.model, "gpt-day");
  assert.strictEqual(pick().value, "a");
  assert.deepStrictEqual(pick().children.map((o) => s.text(o).endsWith(" (사용 중)")), [true, false]);
  // 설정 > 자주 바꾸는 것
  const often = async (critic) => {
    const o = leaveSim([["/v2/settings/models", OK({ ...LEAVE_MODELS, critic })], ["/v2/models/presets", OK({ presets: [first, used], vault: [] })], ["/v2/settings/hud", OK({ enabled: true, compact: true })],
      ["/v2/runtime", OK({ chip: "done", chat: "A", generation: { critic: {}, chat: {} }, embedding: {}, activity: [] })]]);
    o.ctx.setTab("settings"); await o.ctx.openSettings(); await tick(5);
    return uiField(o.ctx.document.body, "ac2-often-preset");
  };
  const sel = await often({ provider: "openai", model: "gpt-night" });
  assert.strictEqual(sel.value, "b");
  assert.deepStrictEqual(sel.children.map((o) => uiText(o).endsWith(" (사용 중)")), [false, true]);
  // the same model at another address is another connection: none is claimed
  const other = await often({ provider: "openai", model: "gpt-night", url: "https://gateway.example/v1" });
  assert.strictEqual(other.value, "");
  assert.ok(!other.children.some((o) => uiText(o).includes("(사용 중)")));
});

test("test.14 끝난 일을 또 꺼내요: an open obligation is marked 끝남 through Go and taken back; standing obligations and other memories offer 넣지 않기", async () => {
  const memories = [{ id: "E1", turn: 2, turn_id: 12, kind: "event", body: "문이 열렸다" },
    { id: "F1", turn: 9, turn_id: 19, kind: "fact", mode: "의무", body: "편지를 전하기로 했다", status: "open" },
    { id: "F2", turn: 3, turn_id: 13, kind: "fact", mode: "의무", body: "이미 지킨 약속", status: "resolved" },
    { id: "F3", turn: 6, turn_id: 16, kind: "fact", mode: "의무", standing: true, body: "매일 일지를 쓴다", status: "active" },
    { id: "F5", turn: 8, turn_id: 18, kind: "fact", mode: "질문\u00b7위험", body: "누가 문을 열었는지 모른다", status: "open" },
    { id: "F4", turn: 7, turn_id: 17, kind: "fact", mode: "말투", body: "존댓말을 쓴다", status: "active" },
    { id: "P1", turn: 5, turn_id: 5, kind: "fact", mode: "의무", body: "앞 채팅의 약속", status: "open", inherited: true, past: true }];
  let fail = false;
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, items: 7, memories })],
    ["/v2/memories/edit", () => (fail ? { ok: false, code: "store_failed" } : OK({ status: "ok" }))]]);
  s.ctx.setTab("fix"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  await uiAll(root).find((e) => e.className === "ac2-v3-fix" && uiText(e).includes("끝난 일을 또 꺼내요")).click(); await tick(5);
  const row = (id) => uiAll(root).find((e) => e["data-memory-id"] === id);
  const quick = (id) => uiAll(row(id)).filter((e) => e.tag === "button" && e.className === "ac2-sbtn").map(uiText);
  assert.strictEqual(uiAll(root).filter((e) => e["data-memory-id"])[0]["data-memory-id"], uiAll(root).filter((e) => ["F1", "P1"].includes(e["data-memory-id"]))[0]["data-memory-id"], "open facts first");
  assert.deepStrictEqual([quick("F1"), quick("F2"), quick("E1"), quick("P1")], [["끝남으로 표시"], ["넣지 않기"], ["넣지 않기"], []]);
  assert.deepStrictEqual([quick("F3"), quick("F4"), quick("F5")], [["넣지 않기"], ["넣지 않기"], ["끝남으로 표시"]], "a standing obligation and a fact that cannot end; an open question can");
  assert.ok(uiText(row("P1")).includes("앞 이야기 5턴"), "a turn of the attached past is told as such");
  await uiButton(row("F1"), "끝남으로 표시").click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/memories/edit"), [{ chat_id: "A", id: "F1", patch: { status: "fulfilled" } }]);
  assert.ok(uiText(row("F1")).includes("끝남") && !uiButton(row("F1"), "끝남으로 표시"));
  // 되돌리기 gives back the state it had
  await uiButton(root, "되돌리기").click(); await tick(5);
  assert.deepStrictEqual(s.posts("/v2/memories/edit").at(-1), { chat_id: "A", id: "F1", patch: { status: "open" } });
  assert.deepStrictEqual(quick("F1"), ["끝남으로 표시"]);
  // refused: told on the row, which stays open
  fail = true;
  await uiButton(row("F1"), "끝남으로 표시").click(); await tick(5);
  assert.deepStrictEqual(quick("F1"), ["끝남으로 표시"]);
  assert.ok(uiAll(row("F1")).some((e) => e.className === "ac2-msg ac2-err" && uiShown(e)));
});

test("test.14 비밀을 말해 버렸어요: a delivery recorded without turn_id still opens 몰라야 해요; a memory of the attached past is never asked for", async () => {
  const memories = [{ id: "M7", turn: 4, kind: "view", body: "카일은 왕자다", secret: true }, { id: "P1", turn: 5, turn_id: 5, kind: "fact", body: "앞 채팅의 사실", inherited: true, past: true },
    { id: "X1", turn: 0, kind: "fact", body: "자리를 모르는 사실" }];
  const s = uiSim([["/v2/deliveries/latest", OK({ ...GIVEN, items: 3, memories })],
    ["/v2/memories/detail", OK({ memory: {}, awareness_edit: { editable: true, direct: [{ target: "M7", kind: "knows", person_id: "N1", name: "리나", editable: true }], inherited: [], known_people: [{ id: "N1", name: "리나" }] } })],
    ["/v2/memories", (_, path) => OK({ total: 1, memories: path.includes("turn=4") ? [{ id: "M7", turn: 4, turn_id: 44, kind: "view" }] : [] })]]);
  s.ctx.setTab("fix"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  await uiAll(root).find((e) => e.className === "ac2-v3-fix" && uiText(e).includes("비밀을 말해 버렸어요")).click(); await tick(5);
  const row = (id) => uiAll(root).find((e) => e["data-memory-id"] === id);
  const details = () => s.calls.filter((c) => c.path.startsWith("/v2/memories/detail?")).map((c) => new URL("http://x" + c.path).searchParams.get("turn_id"));
  await uiButton(row("M7"), "몰라야 해요").click(); await tick(5);
  assert.deepStrictEqual(details(), ["44"], "the turn Go has for it, not the number shown");
  assert.ok(uiLabelled(row("M7"), "인지 종류") && !uiText(row("M7")).includes("카일은 왕자다"), "its editor, the text still veiled");
  await uiButton(row("P1"), "몰라야 해요").click(); await tick(5);
  assert.ok(uiText(row("P1")).includes("정할 수 없어요") && !uiLabelled(row("P1"), "인지 종류"), "the plain notice");
  assert.deepStrictEqual(details(), ["44"], "its turn is another chat's: nothing is asked");
  await uiButton(row("X1"), "몰라야 해요").click(); await tick(5);
  assert.ok(uiText(row("X1")).includes("정할 수 없어요"));
  assert.deepStrictEqual(details(), ["44"], "nothing is asked for an unknown turn");
  assert.ok(s.calls.every((c) => c.method === "GET"));
});

test("test.14 잊어버린 기억: the stored turns are found by every word and by an exact N턴", async () => {
  const turns = [{ turn: 10, turn_id: 10, user: "예린은 웃었다", reply: "찻잔이 깨졌다", state: "done", memories: 1 }, { turn: 11, turn_id: 11, user: "예린은 잤다", reply: "조용하다", state: "done", memories: 0 },
    { turn: 110, turn_id: 110, user: "비가 왔다", reply: "찻잔을 닦았다", state: "done", memories: 0 }];
  const s = uiSim([["/v2/deliveries/latest", OK({ none: true })], ["/v2/memories", OK({ total: 0, memories: [] })],
    ["/v2/chats/turns", (_, path) => OK({ total: turns.length, turns: path.includes("offset=1000000000") ? [] : turns })]]);
  s.ctx.setTab("fix"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  await uiAll(root).find((e) => e.className === "ac2-v3-fix" && uiText(e).includes("잊어버렸어요")).click(); await tick(5);
  const find = uiAll(root).find((e) => e.placeholder === "잊어버린 내용을 적어 보세요");
  const search = async (q) => {
    find.value = q; find.listeners.input();
    await s.timers.filter((t) => t.ms === 300 && !t.cleared).at(-1).fn(); await tick(10);
    return uiAll(root).filter((e) => e.className === "ac2-num ac2-label").map(uiText);
  };
  assert.deepStrictEqual(await search("예린 찻잔"), ["10턴"], "both words, in either text");
  assert.deepStrictEqual(await search("10턴"), ["10턴"], "not 110턴");
  assert.deepStrictEqual(await search("찻잔 110턴"), ["110턴"]);
  assert.deepStrictEqual(await search("찻잔"), ["110턴", "10턴"]);
  assert.deepStrictEqual(await search("예린 110턴"), []);
});

test("test.14 HUD: folded or open stays through a chat switch, 숨기기 lasts until a new problem, and the settings put it away", async (t) => {
  const h = await u6Host({ hud: u6View(true) });
  t.after(h.close);
  assert.ok(hudPill(h), "compact: folded");
  await hudOpen(h);
  // another chat: still open, with that chat's own turns
  h.state.rereadChat = { ...h.state.rereadChat, id: "chat-2" };
  h.state.hud = { ...u6View(true), chat: "chat-2" };
  h.state.hud.turns[0].turn = 8;
  await u6Send(h);
  assert.ok(hudButton(h, "접기") && u6Text(h.root).includes("8턴") && !u6Text(h.root).includes("3턴"), u6Text(h.root));
  await hudButton(h, "접기").click();
  h.state.rereadChat = { ...h.state.rereadChat, id: "chat-1" };
  h.state.hud = u6View(true);
  await u6Send(h);
  assert.ok(hudPill(h) && !hudButton(h, "접기"), "folded stays folded");
  // away while the settings are shown
  await h.settings.find((x) => x.id === "ac2-settings").fn(); await tick(20);
  assert.strictEqual(h.root.children.length, 0);
  await uiCloseSettings(h.frame);
  assert.ok(hudPill(h));
  // hidden: an ordinary change does not bring it back, a failure does, once
  await hudOpen(h);
  await hudButton(h, "숨기기").click();
  assert.strictEqual(h.root.children.length, 0);
  h.state.hud.turns[0].stages[1].count = 5;
  await h.fire();
  assert.strictEqual(h.root.children.length, 0, "still hidden");
  h.state.hud = u6View(true, true);
  await h.fire();
  assert.ok(u6Text(h.root).includes("3턴을 기억 못 했어요"), u6Text(h.root));
  await hudButton(h, "숨기기").click();
  await h.fire();
  assert.strictEqual(h.root.children.length, 0, "the same failure read again stays hidden");
  assert.deepStrictEqual(h.warnings, []);
});

test("test.15 body: the next card fills the place beside the wheel and keeps the births; a pregnancy has no loose 단계 row", async () => {
  const wheel = { length: 28, current_day: 6, slots: Array.from({ length: 28 }, (_, i) => ({ slot: i + 1, day_start: i + 1, day_end: i + 1, period: i < 5, fertile: i >= 10 && i <= 15, ovulation: i === 13, current: i === 5 })) };
  const spec = { cycle_days: 28, can_conceive: true, cycle_enabled: true };
  const cycling = { who: "N1", name: "리나", spec, intensity: {}, traits: {}, facts: [], state: { now: "2026/03/06", cycle_wheel: wheel, cycle: { PeriodDays: 5 }, stage_label: "follicular",
    births: [{ day: "2024/05/01", visibility: "public", child: "하루", mother: "리나", paternity: "confirmed", candidate_names: ["카일"], unaware_names: [] }], lines: ["- body tendency 리나 [felt by her]: menstrual (cycle day 6) — cramps (mild), fatigue"] } };
  const pregnant = { ...cycling, who: "N2", name: "세라", state: { now: "Day 12", cycle_wheel: wheel, pregnancy: { Observed: true }, mode: "confirmed", gestational_week: 6, gestational_day: 3, trimester: 1, stage_label: "estimated", lines: ["gestational week 6"] } };
  const s = uiSim([["/v2/body", OK({ cycle_tracking_enabled: true, automatic_pregnancy_enabled: true, wait_for_latest_reply: false, budget: 3000, tendency_budget: 3000, people: [cycling, pregnant] })], ["/v2/names", OK({ names: [], merges: [] })]]);
  s.ctx.Event = class { constructor(type) { this.type = type; } }; // the browser's
  s.ctx.setTab("memories"); s.ctx.setSub("body"); await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body, all = () => uiAll(root);
  const grid = () => all().find((e) => e.className === "ac2-wheel").parent;
  const cell = () => { let e = grid(); while (e.parent && e.parent.className !== "ac2-grid") e = e.parent; return e.parent; };
  // two cells and nothing left over: the wheel, then the card
  assert.strictEqual(cell().children.length, 2);
  assert.strictEqual(cell().children[1].className, "ac2-box ac2-next");
  assert.ok(!all().some((e) => e.className === "ac2-box ac2-body-summary"), "the summary is not drawn twice");
  const next = cell().children[1], text = uiText(next);
  assert.ok(text.includes("다음 월경까지23일") && text.includes("이야기 속 오늘 3월 6일") && text.includes("생리통") && text.includes("몸 상태 영문 원문 보기"), text);
  assert.ok(text.includes("출산 기록") && text.includes("하루"), "the births stay: " + text);
  // 날짜 고치기 sets the record under it to a period's start
  const kind = uiLabelled(root, "기록할 일");
  kind.value = "pregnancy_confirmed"; await kind.listeners.change();
  await uiButton(next, "날짜 고치기").click();
  assert.strictEqual(kind.value, "period_start");
  assert.doesNotMatch(uiText(root), /신체 상태|신체 리듬/);
  // each phase has its own colour, in both themes
  for (const theme of ["V3_LIGHT", "V3_DARK"]) {
    const vars = SRC.match(new RegExp("const " + theme + " = \"([^\"]*)\""))[1];
    const colors = ["per", "fol", "fer", "lut"].map((k) => (vars.match(new RegExp("--wh-" + k + ":(#[0-9a-f]{6})", "i")) || [])[1]);
    assert.ok(colors.every(Boolean) && new Set(colors).size === 4, theme + ": " + colors);
  }
  assert.match(all().find((e) => e.className === "ac2-wheel-ov").style, /fill:var\(--wh-fer\)/);
  // pregnant: the wheel and the pregnancy side by side, no next card
  await uiBodyChip(root, "N2").click();
  assert.strictEqual(cell().children.length, 2);
  assert.ok(uiText(cell().children[1]).includes("임신 타임라인"));
  assert.ok(!all().some((e) => e.className === "ac2-box ac2-next"));
  assert.ok(all().some((e) => e.className === "ac2-box ac2-body-summary"));
});

test("기억: 보기 sits once beside the heading, not among the filters, and its order, veil, choosing and stored turns work there", async () => {
  const rows = [{ id: "M2", turn: 2, turn_id: 12, kind: "fact", body: "숨긴 사실", protected: true }, { id: "M1", turn: 1, turn_id: 11, kind: "event", body: "첫 사건" }];
  const names = Array.from({ length: 11 }, (_, i) => ({ id: "N" + i, name: "이름" + i, type: "person", aliases: [], memories: 20 - i }));
  const s = uiSim([["/v2/memories", OK({ total: 2, kinds: { fact: 1, event: 1 }, memories: rows })], ["/v2/names", OK({ names, merges: [] })],
    ["/v2/chats/turns", OK({ total: 0, turns: [] })]]);
  s.ctx.setTab("memories"); s.ctx.setSub("list");
  await s.ctx.openSettings(); await tick(10);
  const root = s.ctx.document.body;
  assert.strictEqual(uiScreenTitle(root), "기억");
  const byClass = (c) => uiAll(root).find((e) => e.className === c);
  const bar = () => byClass("ac2-v3-memtools");
  const labels = (e) => uiAll(e).filter((x) => ["button", "option"].includes(x.tag)).map(uiText);
  const ids = () => uiMemRows(root).map((e) => e["data-memory-id"]);
  const press = async (label) => { await uiButton(bar(), label).click(); await tick(10); };
  const on = (label) => uiButton(bar(), label).getAttribute("aria-pressed");
  const VIEW = ["최근 턴부터", "첫 턴부터", "비밀 가리기", "여러 개 고르기", "대화 원문"];
  assert.strictEqual(bar().parent.className, "ac2-v3-pagehead");
  assert.strictEqual(uiText(uiAll(bar().parent).find((e) => e.tag === "h1")), "기억");
  assert.deepStrictEqual(labels(bar()), VIEW);
  // the filters keep the kinds and the names only, also with every name shown
  await uiButton(byClass("ac2-v3-memside"), "+3개 더 보기").click();
  for (const c of ["ac2-v3-memside", "ac2-v3-memtop"]) {
    const text = labels(byClass(c));
    assert.ok(text.some((x) => x.startsWith("속마음")) && text.some((x) => x.startsWith("이름10")), c + ": " + text);
    for (const label of [...VIEW, "비밀 보이기"]) assert.ok(!text.includes(label), c + " has no " + label);
  }
  assert.deepStrictEqual(uiAll(byClass("ac2-v3-memside")).filter((e) => e.className === "ac2-v3-sideh").map(uiText), ["종류", "나온 이름"]);
  assert.strictEqual(uiAll(byClass("ac2-v3-memtop")).filter((e) => e.tag === "select").length, 1, "the names' select only");
  // the order
  assert.deepStrictEqual([ids(), on("최근 턴부터"), on("첫 턴부터")], [["M2", "M1"], "true", "false"]);
  await press("첫 턴부터");
  assert.deepStrictEqual([ids(), on("최근 턴부터"), on("첫 턴부터")], [["M1", "M2"], "false", "true"]);
  await press("최근 턴부터");
  assert.deepStrictEqual(ids(), ["M2", "M1"]);
  // the veil
  assert.ok(!uiText(root).includes("숨긴 사실") && on("비밀 가리기") === "true");
  await press("비밀 가리기");
  assert.ok(uiText(root).includes("숨긴 사실") && on("비밀 보이기") === "false");
  await press("비밀 보이기");
  assert.ok(!uiText(root).includes("숨긴 사실"));
  // choosing
  const boxes = () => uiMemRows(root).flatMap(uiAll).filter((e) => e.type === "checkbox").length;
  await press("여러 개 고르기");
  assert.deepStrictEqual([boxes(), on("여러 개 고르기")], [2, "true"]);
  await press("여러 개 고르기");
  assert.deepStrictEqual([boxes(), on("여러 개 고르기")], [0, "false"]);
  // the stored turns, and back
  await press("대화 원문");
  assert.strictEqual(on("대화 원문"), "true");
  assert.ok(uiButton(root, "기억으로 돌아가기"));
  await press("대화 원문");
  assert.strictEqual(on("대화 원문"), "false");
  assert.deepStrictEqual(ids(), ["M2", "M1"]);
  assert.match(SRC, /\.ac2-v3-memtools\{display:flex;flex-wrap:wrap;/);
  uiNoNull(root);
});

test("인물: 목록 and 이름 정리 show the ticked kinds of name (인물, 장소, 물건), each with its count", async () => {
  const name = (id, label, type, memories) => ({ id, name: label, type, memories, aliases: [] });
  const names = [name("N1", "리나", "person", 9), name("N2", "카일", "Person", 8), name("P1", "리버 항구", "place", 7), name("T1", "은검", "thing", 6), name("T2", "리본", "item", 5)];
  const s = uiSim([["/v2/names", () => OK({ names, merges: [{ merge_id: 3, keep: "N1", merge: "N9" }] })], ["/v2/names/edit", OK({ status: "ok" })],
    ["/v2/memories", OK({ total: 0, memories: [] })], ["/v2/memories/graph", OK({ nodes: [], edges: [], records: [] })], ["/v2/body", OK({ people: [] })]]);
  s.ctx.setTab("memories"); s.ctx.setSub("list");
  await s.ctx.openSettings(); await tick(5);
  const root = s.ctx.document.body;
  await uiNavButton(root, "인물").click(); await tick(10);
  const bar = () => uiAll(root).find((e) => e["aria-label"] === "보여 줄 종류" && uiShown(e));
  const chips = () => bar().children.map((e) => [uiText(e), e.getAttribute("aria-pressed"), uiAll(e).some((x) => x.tag === "svg")]);
  const press = (label) => bar().children.find((e) => uiText(e).startsWith(label)).click();
  const HINT = "보여 줄 종류를 하나 이상 골라 주세요.";
  const hint = () => uiAll(root).some((e) => uiShown(e) && uiText(e) === HINT);
  const ALL = [["인물 2", "true", true], ["장소 1", "true", true], ["물건 2", "true", true]];

  assert.strictEqual(uiSegButton(root, "인물 갈래", "목록")["aria-pressed"], "true");
  const listed = () => uiAll(root).filter((e) => e.className === "ac2-v3-pitem").map((e) => uiText(uiAll(e).find((x) => x.tag === "b")));
  const heads = () => uiAll(root).filter((e) => e.className === "ac2-v3-sideh").map(uiText);
  assert.deepStrictEqual(chips(), ALL, "shown for a few names too");
  assert.deepStrictEqual(listed(), ["리나", "카일", "리버 항구", "은검", "리본"]);
  assert.deepStrictEqual(heads(), ["인물", "장소", "물건"]);
  await press("인물");
  assert.deepStrictEqual(chips()[0], ["인물 2", "false", false], "the count stays, the tick goes");
  assert.deepStrictEqual([listed(), heads()], [["리버 항구", "은검", "리본"], ["장소", "물건"]]);
  // together with the search, the counts are those found
  const find = uiLabelled(root, "이름 찾기");
  find.value = "리"; find.listeners.input();
  assert.deepStrictEqual(chips().map((c) => c[0]), ["인물 1", "장소 1", "물건 1"]);
  assert.deepStrictEqual(listed(), ["리버 항구", "리본"]);
  find.value = ""; find.listeners.input();
  await press("장소"); await press("물건");
  assert.deepStrictEqual([listed(), heads(), hint()], [[], [], true]);
  await press("인물");
  assert.deepStrictEqual([listed(), hint()], [["리나", "카일"], false]);

  await uiSegButton(root, "인물 갈래", "이름 정리").click(); await tick(10);
  const cards = () => uiAll(root).filter((e) => e.className === "ac2-item" && uiShown(e) && uiAll(e).some((x) => x.className === "ac2-title2"));
  const shown = () => cards().map((e) => uiText(uiAll(e).find((x) => x.className === "ac2-title2")));
  assert.deepStrictEqual(chips(), ALL);
  assert.deepStrictEqual(shown(), ["리나", "카일", "리버 항구", "은검", "리본"]);
  // what is typed in a card stays while its kind is away
  await s.btn("이름 고치기", cards()[0]).click();
  const confirm = () => uiAll(root).find((e) => (" " + e.className + " ").includes(" ac2-confirm "));
  uiAll(confirm()).find((e) => e.tag === "input").value = "리나 (고침)";
  await press("인물");
  assert.deepStrictEqual(shown(), ["리버 항구", "은검", "리본"]);
  assert.ok(uiText(root).includes("이름 5개 가운데 3개를 보여 줘요."), uiText(root));
  await press("장소"); await press("물건");
  assert.deepStrictEqual([shown(), hint()], [[], true]);
  assert.ok(uiButton(root, DEDUP_BUTTON) && uiButton(root, "되돌리기"), "the merges stay in reach");
  await press("인물");
  assert.deepStrictEqual([shown(), hint()], [["리나", "카일"], false]);
  await s.btn("이름 저장", confirm()).click(); await tick(10);
  assert.deepStrictEqual(s.posts("/v2/names/edit"), [{ chat_id: "A", id: "N1", name: "리나 (고침)" }]);
  assert.deepStrictEqual(shown(), ["리나", "카일"], "the kinds ticked are kept when the names are read again");
  // a merge still offers every name
  await s.btn("같은 것과 합치기", cards()[0]).click();
  assert.deepStrictEqual(uiAll(confirm()).find((e) => e.tag === "select").children.map((o) => o.value), ["", "N2", "P1", "T1", "T2"]);
  uiNoNull(root);
});

// ---- 2.1 delta observation, shared (boot, seq) and late acknowledgements ----

// A backend that reads deltas as ingest.eventDelta describes them. views
// holds every chat snapshot it applied, whole; texts what it was sent.
function deltaBackend() {
  const b = { bases: new Map(), applied: new Set(), views: [], aux: [], texts: new Map(), needFull: 0, reads: true };
  const digest = (snap) => d6Print(snap.rows.map((r) => (r.role ?? "") + "|" + (r.chat_id ?? "") + "|" + r.data.len + "|" + r.data.h + "\n").join("") +
    "vars:" + Object.keys(snap.scriptstate).length + "\n").h;
  const bare = ({ text, ...field }) => field;
  const learn = (snap) => {
    for (const f of [...snap.rows.map((r) => r.data), ...Object.values(snap.scriptstate)]) if (f.text !== undefined) b.texts.set(f.h, f.text);
  };
  const whole = (boot, snap) => {
    learn(snap);
    if (!snap.delta) return snap;
    const base = b.bases.get(boot + "/" + snap.chat_id), d = snap.delta;
    if (!base || base.seq !== d.base_seq) return null;
    const rows = [], sent = [...snap.rows];
    for (const [start, n] of d.order) {
      for (let k = 0; k < n; k++) rows.push(start < 0 ? sent.shift() : { ...base.snap.rows[start + k], i: rows.length });
    }
    const scriptstate = { ...base.snap.scriptstate };
    for (const k of d.vars_removed) { assert.ok(k in scriptstate, "a variable the base has not is removed"); delete scriptstate[k]; }
    Object.assign(scriptstate, snap.scriptstate);
    const { delta, error, ...rest } = snap;
    const out = { ...rest, rows, scriptstate };
    assert.strictEqual(error, "delta", "a backend that reads no deltas must see no usable chat");
    assert.ok(!sent.length && rows.length === d.count && rows.every((r, i) => r && r.i === i), "rows of the delta");
    assert.strictEqual(digest(out), d.digest, "digest of the delta");
    return out;
  };
  b.apply = (events) => {
    if (!b.reads) return { status: "ok" };
    for (const e of events) {
      const names = ["stored_chat", "event_chat", "reread_chat"].filter((p) => e[p] && e[p].chat_id && (!e[p].error || e[p].delta));
      if (e.hook === "beforeRequest" && ![null, "", "model"].includes(e.type)) { names.forEach((p) => learn(e[p])); b.aux.push(e); continue; }
      const snaps = names.map((p) => whole(e.boot_id, e[p]));
      if (snaps.includes(null)) {
        if (b.applied.has(evId(e))) continue;
        b.needFull++;
        return { status: "need_full", need_full: true, stored: 0 };
      }
      if (names.length && !b.applied.has(evId(e))) { b.applied.add(evId(e)); b.views.push({ id: evId(e), hook: e.hook, snaps }); }
      for (const snap of snaps) {
        const key = e.boot_id + "/" + snap.chat_id, old = b.bases.get(key);
        if (old && old.seq > e.seq) continue;
        b.bases.set(key, { seq: e.seq, snap: { ...snap, rows: snap.rows.map((r) => ({ ...r, data: bare(r.data) })),
          scriptstate: Object.fromEntries(Object.entries(snap.scriptstate).map(([k, v]) => [k, bare(v)])) } });
      }
    }
    return { status: "ok", stored: events.length, delta: 1 };
  };
  // the snapshot is the host chat: rows in order, their texts, the variables
  b.shows = (snap, host) => {
    assert.strictEqual(snap.chat_id, host.id);
    assert.deepStrictEqual(snap.rows.map((r) => [r.i, r.role, r.chat_id, r.generation_id, b.texts.get(r.data.h)]),
      host.message.map((m, i) => [i, m.role, m.chatId ?? null, m.generationInfo ? m.generationInfo.generationId : null, m.data]));
    assert.deepStrictEqual(Object.fromEntries(Object.entries(snap.scriptstate).map(([k, v]) => [k, b.texts.get(v.h)])), host.scriptstate);
  };
  return b;
}
const deltaRow = (role, id, data, gen) => ({ role, ...(id ? { chatId: id } : {}), data, ...(gen ? { generationInfo: { generationId: gen } } : {}) });
const deltaChat = (id = "chat-1", turns = 4) => ({ id, name: "chat " + id, scriptstate: { $day: "2026-12-24", $mood: "calm" },
  message: Array.from({ length: turns * 2 }, (_, i) => deltaRow(i % 2 ? "char" : "user", id + "-message-" + i, "text " + i + " of " + id, i % 2 ? "gen-" + i : "")) });
async function deltaHost(over = {}, source = SRC) {
  const backend = deltaBackend();
  const state = { storeData: {}, calls: [], longTimers: [], backendUp: true, rereadChat: deltaChat(), observeReply: (body) => backend.apply(body.events), ...over };
  const h = await loadPlugin(state, source);
  await tick(30);
  const ask = async (type = "model") => { await h.beforeRequest[0]([], type); await tick(30); };
  // the chat snapshots sent to /observe, as they went
  const sent = () => sentEvents(state).flatMap((e) => ["stored_chat", "event_chat", "reread_chat"].filter((p) => e[p]).map((p) => ({ seq: e.seq, hook: e.hook, part: p, snap: e[p] })));
  // retries waiting (the first one waits 10 s)
  const retries = () => state.longTimers.filter((t, i) => !t.cleared && state.longTimerMs[i] === 10000).length;
  return { backend, state, h, ask, sent, retries, last: () => sent().at(-1), view: () => backend.views.at(-1).snaps.at(-1) };
}

test("2.1 delta observation: a snapshot goes as what changed, and the backend gets the whole chat back from it", async () => {
  const s = await deltaHost();
  const host = s.state.rereadChat;
  assert.strictEqual(s.last().hook, "load");
  assert.ok(!s.last().snap.delta, "the first snapshot of a chat goes whole");
  s.backend.shows(s.view(), host);
  const steps = {
    "a new input": () => host.message.push(deltaRow("user", "new-input", "a new input")),
    "nothing new": () => {},
    "a reply without id": () => host.message.push(deltaRow("char", "", "a reply without id")),
    "an edit in the middle": () => { host.message[2].data = "edited"; },
    "a row put in the middle": () => host.message.splice(3, 0, deltaRow("char", "between", "put in", "gen-b")),
    "two rows deleted": () => host.message.splice(1, 2),
    "a variable changed, one new, one gone": () => { host.scriptstate = { $day: "2026-12-25", $place: "harbour" }; },
    "two rows changing places": () => host.message.splice(0, 2, host.message[1], host.message[0]),
    "a row disabled": () => { host.message[2].disabled = true; },
    "the front cut": () => host.message.splice(0, 2),
  };
  for (const [name, change] of Object.entries(steps)) {
    const base = s.last().seq;
    change();
    await s.ask();
    const { snap } = s.last();
    assert.ok(snap.delta, name + ": went whole");
    assert.strictEqual(snap.delta.base_seq, base, name);
    assert.ok(snap.rows.length < host.message.length, name + ": every row was sent");
    s.backend.shows(s.view(), host);
    if (name === "a new input") {
      assert.deepStrictEqual(snap.delta.order, [[0, 8], [-1, 1]]);
      assert.deepStrictEqual([snap.rows.map((r) => r.data.text), snap.scriptstate, snap.delta.vars_removed], [["a new input"], {}, []]);
    }
    if (name === "nothing new") assert.deepStrictEqual([snap.delta.order, snap.rows], [[[0, 9]], []]);
    if (name.startsWith("a variable")) {
      assert.deepStrictEqual([Object.keys(snap.scriptstate).sort(), snap.delta.vars_removed], [["$day", "$place"], ["$mood"]]);
    }
  }
  assert.strictEqual(s.view().rows[0].disabled, true, "the disabled row is the first now");
  assert.strictEqual(s.backend.needFull, 0);
  assert.deepStrictEqual(savedOutbox(s.state.storeData).queue, []);
  await s.state.unload();
});

test("2.1 delta observation: a backend that does not say it reads deltas gets whole snapshots; one that stops saying it gets the batch again, whole", async () => {
  const plain = await deltaHost({ observeReply: undefined });
  for (let i = 0; i < 3; i++) { plain.state.rereadChat.message.push(deltaRow("user", "n" + i, "new " + i)); await plain.ask(); }
  assert.ok(plain.sent().length >= 4 && plain.sent().every((x) => !x.snap.delta && x.snap.rows.length >= 8));
  await plain.state.unload();

  const s = await deltaHost();
  s.state.rereadChat.message.push(deltaRow("user", "n0", "new 0"));
  await s.ask();
  assert.ok(s.last().snap.delta);
  s.backend.reads = false; // an older backend answers at the address now
  s.state.rereadChat.message.push(deltaRow("char", "n1", "new 1"));
  await s.ask();
  const [refused, again] = s.sent().slice(-2);
  assert.ok(refused.snap.delta && !again.snap.delta && refused.seq === again.seq, "the same event went again, whole");
  assert.strictEqual(again.snap.rows.length, s.state.rereadChat.message.length);
  assert.strictEqual(again.snap.rows.at(-1).data.text, "new 1");
  await s.ask();
  assert.ok(!s.last().snap.delta);
  assert.deepStrictEqual(savedOutbox(s.state.storeData).queue, []);
  assert.strictEqual(s.retries(), 0, "taken for a failure");
  await s.state.unload();
});

test("2.1 M-105: both snapshots of an output event go as deltas of the base before it, stay two, and the re-read is the next base", async () => {
  const s = await deltaHost();
  const host = s.state.rereadChat;
  host.message.push(deltaRow("user", "in", "an input"));
  await s.ask();
  const base = s.last().seq;
  const atEvent = JSON.parse(JSON.stringify(host));
  atEvent.message.push(deltaRow("char", "out", "the reply at the event", "gen-out"));
  host.message.push(deltaRow("char", "out", "the reply edited later", "gen-out"));
  await s.h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 9, chat: atEvent });
  await tick(30);
  const [event, reread] = s.sent().slice(-2);
  assert.deepStrictEqual([event.hook, event.part, reread.part, event.seq === reread.seq], ["output", "event_chat", "reread_chat", true]);
  assert.deepStrictEqual([event.snap.delta.base_seq, reread.snap.delta.base_seq], [base, base]);
  const view = s.backend.views.at(-1);
  assert.strictEqual(view.snaps.length, 2);
  s.backend.shows(view.snaps[0], atEvent);
  s.backend.shows(view.snaps[1], host);
  host.message.push(deltaRow("user", "in2", "the next input"));
  await s.ask();
  assert.strictEqual(s.last().snap.delta.base_seq, event.seq);
  assert.deepStrictEqual(s.last().snap.rows.map((r) => r.chat_id), ["in2"], "compared with the event's own view, not the re-read");
  s.backend.shows(s.view(), host);

  // the user moved to another chat: each snapshot has its own chat's base
  const other = deltaChat("chat-2");
  s.state.rereadChat = other;
  await s.ask();
  assert.ok(!s.last().snap.delta, "another chat starts whole");
  const otherSeq = s.last().seq;
  s.state.rereadChat = host;
  await s.ask();
  const hostSeq = s.last().seq;
  s.state.rereadChat = other;
  host.message.push(deltaRow("char", "out2", "a late reply", "gen-late"));
  await s.h.output[0]({ characterIndex: 0, chatIndex: 0, messageIndex: 11, chat: host });
  await tick(30);
  const [late, moved] = s.sent().slice(-2);
  assert.deepStrictEqual([late.snap.chat_id, late.snap.delta.base_seq, moved.snap.chat_id, moved.snap.delta.base_seq], ["chat-1", hostSeq, "chat-2", otherSeq]);
  s.backend.shows(s.backend.views.at(-1).snaps[0], host);
  s.backend.shows(s.backend.views.at(-1).snaps[1], other);
  assert.strictEqual(s.backend.needFull, 0);
  await s.state.unload();
});

test("2.1 delta observation: after 25 deltas a chat goes whole once", async () => {
  const s = await deltaHost();
  const before = s.sent().length;
  for (let i = 0; i < 28; i++) { s.state.rereadChat.message.push(deltaRow("user", "n" + i, "new " + i)); await s.ask(); }
  assert.deepStrictEqual(s.sent().slice(before).map((x) => !!x.snap.delta), Array.from({ length: 28 }, (_, i) => i !== 25));
  s.backend.shows(s.view(), s.state.rereadChat);
  assert.strictEqual(s.backend.needFull, 0);
  await s.state.unload();
});

test("2.1 delta observation: a backend that lost the base asks once and gets the whole batch at once; it is no failure", async () => {
  const s = await deltaHost();
  s.state.rereadChat.message.push(deltaRow("user", "n0", "new 0"));
  await s.ask();
  s.backend.bases.clear(); // restarted
  s.state.rereadChat.message.push(deltaRow("char", "n1", "new 1"));
  await s.ask();
  const [lost, again] = s.sent().slice(-2);
  assert.ok(lost.snap.delta && !again.snap.delta && lost.seq === again.seq);
  assert.strictEqual(s.backend.needFull, 1);
  s.backend.shows(s.view(), s.state.rereadChat);
  assert.strictEqual(s.retries(), 0, "taken for a failure");
  s.state.rereadChat.message.push(deltaRow("user", "n2", "new 2"));
  await s.ask();
  assert.strictEqual(s.last().snap.delta.base_seq, again.seq, "deltas go on from the whole one");
  s.backend.shows(s.view(), s.state.rereadChat);
  // a backend that asks for the whole snapshots it was just given: a
  // failure, tried again by the timer and not at once
  const before = s.sent().length;
  s.state.observeReply = () => ({ status: "need_full", need_full: true });
  await s.ask();
  assert.deepStrictEqual(s.sent().slice(before).map((x) => !!x.snap.delta), [true, false]);
  assert.strictEqual(s.retries(), 1);
  assert.strictEqual(savedOutbox(s.state.storeData).queue.length, 1, "an event not taken left the outbox");
  await s.state.unload();
});

test("2.1 delta observation: after a failed request the chat goes whole again", async () => {
  const s = await deltaHost();
  s.state.observeFail = { status: "error", code: "apply_failed" };
  s.state.rereadChat.message.push(deltaRow("user", "n0", "new 0"));
  await s.ask();
  assert.ok(s.last().snap.delta);
  s.state.observeFail = null;
  s.state.rereadChat.message.push(deltaRow("char", "n1", "new 1"));
  await s.ask();
  // the event that failed goes whole, the one behind it in the same request
  // as what changed since it
  const [first, second] = s.sent().slice(-2);
  assert.ok(!first.snap.delta && first.snap.rows.length === 9);
  assert.strictEqual(second.snap.delta.base_seq, first.seq);
  s.backend.shows(s.view(), s.state.rereadChat);
  assert.strictEqual(s.backend.needFull, 0);
  await s.state.unload();
});

test("2.1 delta observation: after the outbox dropped events the next request carries whole snapshots; the outbox holds whole ones all along", async () => {
  const s = await deltaHost({}, SRC.replace("const OUTBOX_MAX = 2000;", "const OUTBOX_MAX = 3;"));
  let release;
  s.state.gate = new Promise((r) => { release = r; });
  for (let i = 0; i < 6; i++) { s.state.rereadChat.message.push(deltaRow("user", "n" + i, "new " + i)); await s.ask(); }
  const waiting = savedOutbox(s.state.storeData).queue;
  assert.strictEqual(waiting.length, 3);
  assert.ok(waiting.every((e) => !e.stored_chat.delta && e.stored_chat.rows.length > 8));
  s.state.gate = null;
  release();
  await tick(60);
  assert.deepStrictEqual(s.sent().slice(-2).map((x) => !!x.snap.delta), [false, false]);
  assert.strictEqual(s.state.calls.filter((c) => c.url.endsWith("/observe")).at(-1).body.dropped_before, 3);
  s.backend.shows(s.view(), s.state.rereadChat);
  s.state.rereadChat.message.push(deltaRow("char", "later", "later"));
  await s.ask();
  assert.ok(s.last().snap.delta, "deltas go on");
  s.backend.shows(s.view(), s.state.rereadChat);
  await s.state.unload();
});

test("2.1 delta observation: an auxiliary request teaches its texts and is never a base", async () => {
  const s = await deltaHost();
  await s.ask();
  const base = s.last().seq;
  s.state.rereadChat.message.push(deltaRow("user", "aux-row", "seen by an auxiliary request first"));
  await s.ask("otherAx");
  assert.strictEqual(s.backend.aux.length, 1);
  await s.ask();
  const { snap } = s.last();
  assert.strictEqual(snap.delta.base_seq, base);
  assert.deepStrictEqual(snap.rows.map((r) => [r.chat_id, r.data.text]), [["aux-row", undefined]], "its text is known already");
  s.backend.shows(s.view(), s.state.rereadChat);
  assert.strictEqual(s.backend.needFull, 0);
  await s.state.unload();
});

test("2.1 M-105: a memory request carries the same (boot, seq) events whole, and what it had applied is the next base", async () => {
  const s = await deltaHost();
  const carried = [];
  s.state.injectReply = (body) => {
    carried.push(...body.observation.events);
    return { block: "", observation_ack: s.backend.apply(body.observation.events).status === "ok" };
  };
  for (let i = 0; i < 4; i++) {
    s.state.rereadChat.message.push(deltaRow("user", "n" + i, "new " + i));
    await s.ask();
    s.backend.shows(s.view(), s.state.rereadChat);
  }
  assert.strictEqual(carried.length, 4);
  assert.ok(carried.every((e) => !e.stored_chat.error && !e.stored_chat.delta && e.stored_chat.rows.length > 8), "a memory request carried a delta");
  for (const e of sentEvents(s.state).filter((x) => x.hook === "beforeRequest")) assert.ok(carried.some((c) => evId(c) === evId(e)), "the two ways do not share (boot, seq)");
  assert.strictEqual(s.backend.views.length, 5, "the load and each request once");
  s.state.injectReply = null;
  s.state.rereadChat.message.push(deltaRow("char", "end", "the end"));
  await s.ask();
  assert.strictEqual(s.last().snap.delta.base_seq, carried.at(-1).seq);
  s.backend.shows(s.view(), s.state.rereadChat);
  assert.strictEqual(s.backend.needFull, 0);
  await s.state.unload();
});

test("2.1 M-105: an event a memory request carries is not dropped until its answer says what became of it", async () => {
  const s = await deltaHost({}, SRC.replace("const OUTBOX_MAX = 2000;", "const OUTBOX_MAX = 3;"));
  let observed, answer;
  s.state.gate = new Promise((r) => { observed = r; });
  await s.h.input[0]("in flight");
  s.state.injectReply = () => new Promise((r) => { answer = r; });
  const asked = s.h.beforeRequest[0]([], "model");
  await tick(30);
  const saved = () => savedOutbox(s.state.storeData);
  const event = saved().queue.find((e) => e.hook === "beforeRequest");
  assert.ok(event && saved().attempted.includes(evId(event)), "a reload would forget that it was sent");
  for (let i = 0; i < 5; i++) await s.h.input[0]("later " + i);
  await tick(20);
  assert.ok(saved().queue.some((e) => evId(e) === evId(event)), "dropped while a memory request carries it");
  // answered as not acknowledged: not taken, an event like any other
  answer({ block: "", observation_ack: false, current_observation_ack: false });
  await asked;
  await s.h.input[0]("one more");
  await tick(20);
  assert.ok(!saved().queue.some((e) => evId(e) === evId(event)));
  assert.ok(!saved().attempted.includes(evId(event)));
  s.state.gate = null;
  observed();
  await tick(60);
  await s.state.unload();
});

test("2.1 M-105: a carried event stays protected when its answer cannot be read or says it was not applied, and /observe settles it; a whole answer without an acknowledgement lets it go", async () => {
  const cases = {
    "a body cut short": [{ injectBody: (body) => body.slice(0, -3) }, true],
    "a body that cannot be read": [{ injectBody: () => { throw new Error("connection reset"); } }, true],
    "an empty body": [{ injectBody: () => "" }, true],
    "a server error after it was applied": [{ injectStatus: 500, injectBody: () => "database down\n" }, true],
    "said not applied": [{ answer: { block: "", observation: "observation_not_applied", observation_ack: false } }, true],
    "an answer without any field": [{ injectBody: () => "{}" }, true],
    "an answer of another shape": [{ injectBody: () => "[]" }, true],
    "an answer that says nothing of the observation": [{ answer: { block: "" } }, true],
    "an acknowledgement that is neither yes nor no": [{ answer: { block: "", observation_ack: null } }, true],
    "a refusal without a code": [{ injectStatus: 404, injectBody: () => "{}" }, true],
    "a refusal by another program, with only an error": [{ injectStatus: 403, injectBody: () => '{"error":"proxy failure"}' }, true],
    "a refusal with a blank code": [{ injectStatus: 403, injectBody: () => '{"code":" ","error":"proxy failure"}' }, true],
    "no acknowledgement": [{ answer: { block: "", observation_ack: false } }, false],
    "another contract": [{ answer: { block: "", observation: "observation_contract", observation_ack: false } }, false],
    "refused": [{ injectStatus: 403, answer: { status: "error", code: "forbidden" } }, false],
  };
  for (const [name, [{ answer, ...over }, kept]] of Object.entries(cases)) {
    const s = await deltaHost(over, SRC.replace("const OUTBOX_MAX = 2000;", "const OUTBOX_MAX = 3;"));
    let observed;
    s.state.gate = new Promise((r) => { observed = r; });
    await s.h.input[0]("in flight");
    s.state.injectReply = (body) => {
      if (kept) s.backend.apply(body.observation.events);
      return answer;
    };
    await s.ask();
    const saved = () => savedOutbox(s.state.storeData);
    const event = saved().queue.find((e) => e.hook === "beforeRequest");
    assert.ok(event && s.state.injects.at(-1).observation.events.some((e) => evId(e) === evId(event)), name + ": not carried");
    for (let i = 0; i < 5; i++) await s.h.input[0]("later " + i);
    await tick(20);
    assert.strictEqual(saved().queue.some((e) => evId(e) === evId(event)), kept, name);
    assert.strictEqual(saved().attempted.includes(evId(event)), kept, name + ": the saved mark");
    s.state.gate = null;
    observed();
    await tick(60);
    assert.strictEqual(sentEvents(s.state).some((e) => evId(e) === evId(event)), kept, name + ": sent to /observe");
    assert.deepStrictEqual(saved().queue, [], name + ": left after the backend took everything");
    assert.deepStrictEqual(saved().attempted, [], name + ": a mark left behind");
    await s.state.unload();
  }
});

test("2.1 M-105: while /observe fails and memory requests leave it open too, what they carry stays within the outbox's limits, is kept, and goes once the backend recovers", async () => {
  const limits = { count: ["const OUTBOX_MAX = 2000;", "const OUTBOX_MAX = 12;"], bytes: ["const OUTBOX_MAX_BYTES = 24 << 20;", "const OUTBOX_MAX_BYTES = 60000;"] };
  const answers = {
    "a server error": { injectStatus: 500, injectBody: () => JSON.stringify({ status: "error", code: "store_failed" }) },
    "not applied": { injectReply: { block: "", observation: "observation_not_applied", observation_ack: false, current_observation_ack: false } },
  };
  for (const [limit, [from, to]] of Object.entries(limits)) for (const [answer, over] of Object.entries(answers)) for (const way of ["/observe", "a memory request"]) {
    const name = [limit, answer, way].join(", ");
    assert.ok(SRC.includes(from));
    const s = await deltaHost({}, SRC.replace(from, to));
    // one input is on its way to /observe the whole time: all else that is
    // protected was carried
    let release;
    s.state.gate = new Promise((r) => { release = r; });
    await s.h.input[0]("in flight");
    Object.assign(s.state, over);
    const saved = () => savedOutbox(s.state.storeData);
    const carried = new Map(), sizes = [];
    for (let i = 0; i < 30; i++) {
      s.state.rereadChat.message.push(deltaRow("user", "n" + i, "new " + i));
      await s.ask();
      const { observation, current_observation: current } = s.state.injects.at(-1);
      for (const e of [...(observation?.events || []), ...(current?.events || [])]) carried.set(evId(e), e.hook);
      const { queue, attempted } = saved();
      const kept = new Set(queue.map(evId));
      for (const id of carried.keys()) assert.ok(kept.has(id) && attempted.includes(id), name + ": a carried event was let go");
      assert.strictEqual(queue.at(-1).stored_chat.rows.length, s.state.rereadChat.message.length, name + ": the newest snapshot is gone");
      if (limit === "count") assert.ok(queue.length <= 12, name + ": " + queue.length + " events");
      // the newest event is kept also over the limit
      else assert.ok(queue.slice(0, -1).reduce((n, e) => n + Buffer.byteLength(JSON.stringify(e)), 0) <= 60000, name + ": over the byte limit");
      sizes.push(attempted.length);
    }
    assert.ok(carried.size > 2, name + ": nothing was carried");
    assert.strictEqual(sizes.at(-1), sizes[18], name + ": still growing");
    // the backend is well again
    Object.assign(s.state, { injectStatus: 0, injectBody: null });
    s.state.injectReply = (body) => {
      const ack = (b) => !!b && s.backend.apply(b.events).status === "ok";
      return { block: "", observation_ack: ack(body.observation), current_observation_ack: ack(body.current_observation) };
    };
    if (way === "a memory request") {
      // /observe still hangs: memory requests take the backlog, and new
      // events go along again
      for (let i = 0; i < 4; i++) await s.ask();
      assert.deepStrictEqual(saved().queue, [], name + ": memory requests did not take the backlog");
    }
    s.state.gate = null;
    release();
    await tick(60);
    await s.ask();
    assert.deepStrictEqual([saved().queue, saved().attempted], [[], []], name + ": left after recovery");
    for (const [id, hook] of carried) if (hook !== "input") assert.ok(s.backend.applied.has(id), name + ": a carried event never reached the backend");
    s.backend.shows(s.view(), s.state.rereadChat);
    await s.state.unload();
  }
});

test("2.1 M-106: chats and rows whose ids hold the separator neither share nor drop each other's texts", async () => {
  const row = (chatId, data) => [{ role: "user", chatId, data }];
  const chats = { A: row("x|c:y", "the same text"), "A|c:x": row("y", "the same text"), "A|other": row("o", "in the other"), B: row("b", "in B") };
  const state = { storeData: {}, calls: [], backendUp: true, rereadChat: { id: "A", message: chats.A, scriptstate: {} } };
  const h = await loadPlugin(state);
  await tick(30);
  // the text the chat's row went with (undefined: only its fingerprint)
  const visit = async (id) => {
    state.calls = [];
    state.rereadChat = { id, message: chats[id], scriptstate: {} };
    await h.beforeRequest[0]([], "m");
    await tick(30);
    return sentEvents(state).find((e) => e.hook === "beforeRequest").stored_chat.rows[0].data.text;
  };
  assert.strictEqual(await visit("A"), undefined, "acknowledged with the load");
  assert.strictEqual(await visit("A|c:x"), "the same text", "taken for the row of chat A with the same joined key");
  assert.strictEqual(await visit("A"), undefined);
  assert.strictEqual(await visit("A|c:x"), undefined);
  assert.strictEqual(await visit("A|other"), "in the other");
  assert.strictEqual(await visit("A"), "the same text", "only the current and the previous chat are kept");
  assert.strictEqual(await visit("A|other"), undefined, "chat A's snapshot dropped another chat's text");
  assert.strictEqual(await visit("A"), undefined);
  assert.strictEqual(await visit("B"), "in B");
  assert.strictEqual(await visit("A"), undefined);
  const keys = state.maps.flatMap((m) => [...m.keys()]).filter((k) => /^A\|(other|c:x)\|/.test(k));
  assert.deepStrictEqual(keys.filter((k) => k !== "A|c:x|c:y"), [], "a chat no longer kept still holds texts");
  await state.unload();
});

test("2.1 M-106: an acknowledgement that comes late does not bring back the text of a row changed or deleted since", async () => {
  const s = await deltaHost();
  const host = s.state.rereadChat;
  const known = () => s.state.maps.find((m) => [...m.keys()].some((k) => String(k).startsWith("chat-1|c:")));
  const raw = (id) => known().get("chat-1|c:" + id)?.raw;
  assert.strictEqual(raw("chat-1-message-0"), "text 0 of chat-1");
  let first, second;
  s.state.gate = new Promise((r) => { first = r; });
  host.message[0].data = "version 2";
  host.message.push(deltaRow("user", "short-lived", "soon deleted"), deltaRow("char", "stays", "stays as it is"));
  await s.ask(); // in flight
  host.message[0].data = "version 3";
  host.message.splice(8, 1);
  await s.ask(); // waits behind it
  s.state.gate = new Promise((r) => { second = r; });
  first();
  await tick(30);
  assert.strictEqual(raw("short-lived"), undefined, "a deleted row's text came back");
  assert.notStrictEqual(raw("chat-1-message-0"), "version 2", "a changed row's older text came back");
  assert.strictEqual(raw("stays"), "stays as it is", "a text still shown is acknowledged");
  s.state.gate = null;
  second();
  await tick(30);
  assert.strictEqual(raw("chat-1-message-0"), "version 3");
  assert.strictEqual(raw("short-lived"), undefined);
  // the older version chosen again goes with its text
  host.message[0].data = "version 2";
  await s.ask();
  assert.strictEqual(s.last().snap.rows[0].data.text, "version 2");
  s.backend.shows(s.view(), host);
  await s.state.unload();
});
