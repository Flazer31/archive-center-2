// Records the requests the real plugin sends (fake RisuAI API) as a Go ingest
// test fixture: every accepted /observe and /memory/inject body, in the order
// they arrived, as [{ path, body }].
// usage: node tools/make-ingest-fixture.cjs go-service/internal/ingest/testdata/plugin-requests-2.0.json
// Without a file it prints. testdata/plugin-events.json is the recording of
// plugin 0.0.6 and stays as it is: a new version gets a file of its own.
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const SRC = fs.readFileSync(path.join(__dirname, "..", "plugin", "archive-center-2.js"), "utf8");
const LEGACY = "plugin-events.json";
const Y = (id, t) => `<!-- yumi-tr:v1:${id}:start -->${t}<!-- yumi-tr:v1:${id}:end -->`;
const chat = (reply) => ({
  id: "chat-A",
  message: [
    { role: "char", chatId: "g0", data: "greeting" },
    { role: "user", chatId: "u1", data: "첫 입력", time: 100 },
    { role: "user", chatId: "u2", data: "둘째 입력 😀🇰🇷", time: 101 },
    { role: "char", chatId: "a1", generationInfo: { generationId: "gen-1" }, data: Y("ab12", reply) },
    { role: "char", chatId: "a2", data: Y("zz99", "기록 없는 번역") },
    { role: "char", isComment: true, disabled: true, data: "branch" },
    { role: "user", chatId: "u3", disabled: "allBefore", data: "x" },
    { role: "user", chatId: "u4", data: "lone \ud800 surrogate" },
  ],
  scriptstate: { "$__yumi_tr.ab12": 'u:{"model":"ORIGINAL REPLY"}', mood: "kept private" },
});
const wait = (ms) => new Promise((r) => setTimeout(r, ms));

// What the backend answers a request that carries observations. An unknown
// request is an error: the recording would miss what it carries.
function backendAnswer(route, body) {
  if (route === "/observe") {
    if (!Array.isArray(body.events)) throw new Error("/observe without events");
    return { status: "ok" };
  }
  if (route === "/memory/inject") {
    for (const key of ["observation", "current_observation"]) {
      if (body[key] && !Array.isArray(body[key].events)) throw new Error("/memory/inject: " + key + " without events");
    }
    return { block: "", ...(body.observation ? { observation_ack: true } : {}), ...(body.current_observation ? { current_observation_ack: true } : {}) };
  }
  throw new Error("a request the recording does not know: " + route);
}

// Runs the plugin and gives the requests it sent. The plugin takes an error of
// this fake host for a failed connection and goes on, so each is kept and
// fails the recording.
async function recordRequests(answer = backendAnswer) {
  const requests = [], mockErrors = [];
  let current = chat("이벤트 번역");
  let observeDown = false; // planned: /observe answers 503
  const handlers = { input: [], beforeRequest: [], afterRequest: [], output: [] };
  const api = {
    getArgument: async (k) => ({ ac2_url: "http://backend" })[k],
    getLocalPluginStorage: async () => ({ getItem: async () => null, setItem: async () => {} }),
    addRisuScriptHandler: async (m, f) => handlers[m].push(f), removeRisuScriptHandler: async () => {},
    addRisuReplacer: async (m, f) => handlers[m].push(f), removeRisuReplacer: async () => {},
    addRisuChatListener: async (m, f) => handlers[m].push(f), removeRisuChatListener: async () => {},
    getCurrentCharacterIndex: async () => 2, getCurrentChatIndex: async () => 5,
    getChatFromIndex: async () => current,
    parseRisuChat: async () => "", getRuntimeInfo: async () => ({ platform: "node" }),
    onUnload: (f) => { api._unload = f; },
    nativeFetch: async (url, init) => {
      await wait(2); // a network's answer never comes within the same turn of the event loop
      try {
        const reply = (status, json) => ({ ok: status < 300, status, text: async () => JSON.stringify(json) });
        if (!init || !init.body) return reply(200, {}); // a read carries no observation
        const route = new URL(url).pathname, body = JSON.parse(init.body);
        if (observeDown && route === "/observe") return reply(503, { code: "store_failed" });
        const json = answer(route, body);
        requests.push({ path: route, body });
        return reply(200, json);
      } catch (e) {
        mockErrors.push(e);
        throw e;
      }
    },
  };
  await vm.runInContext(SRC, vm.createContext({ Risuai: api, console: { warn() {}, info() {}, log() {} }, setTimeout, clearTimeout, AbortController, TextEncoder, URL, Date, Math, JSON, Promise }));
  await wait(60);
  if (!handlers.beforeRequest.length || !handlers.output.length || !handlers.input.length || !api._unload) throw new Error("the plugin did not register its hooks");
  await handlers.beforeRequest[0]([{ role: "user", content: "p" }], "model");
  const atEvent = chat("이벤트 번역");
  current = chat("나중 번역"); // the re-read sees a later edit
  await handlers.output[0]({ characterIndex: 2, chatIndex: 5, messageIndex: 3, chat: atEvent });
  const noId = chat("x"); delete noId.id;
  current = noId;
  await handlers.beforeRequest[0]([], "model");
  await wait(60);
  // /observe refuses for a while: with more waiting than one batch holds, the
  // memory request carries the oldest and, apart from them, its own event
  current = chat("나중 번역");
  observeDown = true;
  for (let i = 1; i <= 201; i++) await handlers.input[0]("입력 " + i);
  await handlers.beforeRequest[0]([{ role: "user", content: "p" }], "model");
  observeDown = false;
  await api._unload();
  await wait(60);

  if (mockErrors.length) throw new Error("the fake host failed " + mockErrors.length + " time(s), first: " + (mockErrors[0].stack || mockErrors[0]));
  const inject = requests.filter((r) => r.path === "/memory/inject");
  const events = requests.flatMap((r) => [r.body, r.body.observation, r.body.current_observation]).flatMap((b) => (b && b.events) || []);
  const missing = [
    ...["load", "input", "beforeRequest", "output"].filter((hook) => !events.some((e) => e.hook === hook)),
    ...["observation", "current_observation"].filter((key) => !inject.some((r) => r.body[key])),
    ...(requests.some((r) => r.path === "/observe") ? [] : ["/observe"]),
  ];
  if (missing.length) throw new Error("the recording lacks " + missing.join(", "));
  return requests;
}

module.exports = { recordRequests, backendAnswer };

if (require.main === module) {
  const file = process.argv[2];
  (async () => {
    if (file && path.basename(file).toLowerCase() === LEGACY) throw new Error(LEGACY + " is the recording of plugin 0.0.6 and is not replaced");
    const requests = await recordRequests();
    // one request a line, so a new recording can be compared
    const text = "[\n" + requests.map((r) => JSON.stringify(r)).join(",\n") + "\n]\n";
    if (file) fs.writeFileSync(file, text);
    else await new Promise((done) => process.stdout.write(text, done));
  })().then(() => process.exit(0), (e) => { console.error(e); process.exit(1); });
}
