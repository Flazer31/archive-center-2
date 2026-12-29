// Joins plugin/src/*.js into plugin/archive-center-2.js, the file RisuAI installs.
// The parts are pieces of one file, not modules: they share one function scope
// (opened in 10-state-monitor-relay.js, closed in 90-settings-boot.js) and are
// joined as they are, in the order below, with nothing added or taken away.
// usage: node tools/build-plugin.cjs          write the built file
//        node tools/build-plugin.cjs --check  compare only (exit 1 when it differs)
const fs = require("node:fs");
const path = require("node:path");

const MODULES = [
  "00-header.js",
  "10-state-monitor-relay.js",
  "30-bridge-observe.js",
  "40-host-hooks.js",
  "50-ui-core.js",
  "52-ui-models-settings.js",
  "54-ui-status-coldstart.js",
  "60-ui-memories-graph.js",
  "62-ui-body.js",
  "64-ui-names-worldline-chats.js",
  "70-ui-maintenance-hud.js",
  "80-ui-home-fix.js",
  "82-ui-memories-people.js",
  "90-settings-boot.js",
];
const SRC_DIR = path.join(__dirname, "..", "plugin", "src");
const OUTPUT = path.join(__dirname, "..", "plugin", "archive-center-2.js");

function assemble() {
  const found = fs.readdirSync(SRC_DIR, { recursive: true }).map(String).filter((f) => /\.js$/i.test(f));
  const unlisted = found.filter((f) => !MODULES.includes(f));
  if (unlisted.length) throw new Error("plugin/src has files MODULES does not list: " + unlisted.sort().join(", "));
  const missing = MODULES.filter((f) => !found.includes(f));
  if (missing.length) throw new Error("plugin/src lacks files MODULES lists: " + missing.join(", "));
  return Buffer.from(MODULES.map((name) => {
    // fatal: bytes that are not UTF-8 stop the build; a BOM is dropped
    const text = new TextDecoder("utf-8", { fatal: true }).decode(fs.readFileSync(path.join(SRC_DIR, name))).replace(/\r\n/g, "\n");
    if (!text.endsWith("\n")) throw new Error("plugin/src/" + name + " must end with a line break");
    return text;
  }).join(""), "utf8");
}

function main(args) {
  const unknown = args.filter((a) => a !== "--check");
  if (unknown.length) throw new Error("unknown option: " + unknown.join(" "));
  const built = assemble();
  if (!args.includes("--check")) {
    fs.writeFileSync(OUTPUT, built);
    console.log("built plugin/archive-center-2.js from " + MODULES.length + " parts (" + built.length + " bytes)");
    return;
  }
  if (!fs.existsSync(OUTPUT) || !fs.readFileSync(OUTPUT).equals(built)) {
    throw new Error("plugin/archive-center-2.js differs from plugin/src: edit plugin/src, then run node tools/build-plugin.cjs");
  }
  console.log("plugin/archive-center-2.js matches plugin/src (" + MODULES.length + " parts)");
}

if (require.main === module) {
  try { main(process.argv.slice(2)); } catch (e) { console.error("build-plugin: " + e.message); process.exitCode = 1; }
}
module.exports = { MODULES, SRC_DIR, OUTPUT, assemble };
