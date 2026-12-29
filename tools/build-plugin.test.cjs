// The plugin build: what is installed is exactly plugin/src joined in order.
// Failure cases run the real tool in a temporary copy of the tree, which has
// no git and no packages (as an extracted source archive has none).
// usage: node --test tools/build-plugin.test.cjs
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { createHash } = require("node:crypto");
const { spawnSync } = require("node:child_process");
const { MODULES, SRC_DIR, OUTPUT } = require("./build-plugin.cjs");

const sha = (file) => createHash("sha256").update(fs.readFileSync(file)).digest("hex");
const run = (tool, ...args) => spawnSync(process.execPath, [tool, ...args], { encoding: "utf8" });

function copyTree(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "ac2-build-plugin-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  fs.mkdirSync(path.join(root, "tools"));
  fs.cpSync(SRC_DIR, path.join(root, "plugin", "src"), { recursive: true });
  fs.copyFileSync(OUTPUT, path.join(root, "plugin", "archive-center-2.js"));
  const tool = path.join(root, "tools", "build-plugin.cjs");
  fs.copyFileSync(path.join(__dirname, "build-plugin.cjs"), tool);
  return { tool, output: path.join(root, "plugin", "archive-center-2.js"), src: (name) => path.join(root, "plugin", "src", name) };
}

test("--check passes on this tree", () => {
  const r = run(path.join(__dirname, "build-plugin.cjs"), "--check");
  assert.equal(r.status, 0, r.stderr);
});

test("a rebuild gives the installed file byte for byte, every time", (t) => {
  const c = copyTree(t);
  for (let i = 0; i < 2; i++) {
    fs.rmSync(c.output);
    const r = run(c.tool);
    assert.equal(r.status, 0, r.stderr);
    assert.equal(sha(c.output), sha(OUTPUT));
  }
});

test("a source part checked out with CRLF or a BOM builds the same file", (t) => {
  const c = copyTree(t);
  const part = c.src(MODULES[3]);
  fs.writeFileSync(part, "\ufeff" + fs.readFileSync(part, "utf8").replace(/\n/g, "\r\n"));
  assert.equal(run(c.tool).status, 0);
  assert.equal(sha(c.output), sha(OUTPUT));
});

test("--check fails on an edited built file and leaves it as it is", (t) => {
  const c = copyTree(t);
  fs.appendFileSync(c.output, "// edited by hand\n");
  const before = sha(c.output);
  const r = run(c.tool, "--check");
  assert.equal(r.status, 1);
  assert.match(r.stderr, /differs from plugin\/src/);
  assert.equal(sha(c.output), before);
});

test("--check fails on a changed source part until it is built", (t) => {
  const c = copyTree(t);
  fs.appendFileSync(c.src(MODULES.at(-1)), "// a change\n");
  const before = sha(c.output);
  assert.equal(run(c.tool, "--check").status, 1);
  assert.equal(sha(c.output), before);
  assert.equal(run(c.tool).status, 0);
  assert.equal(run(c.tool, "--check").status, 0);
  assert.notEqual(sha(c.output), before);
});

test("an unlisted or missing source part stops both the check and the build", (t) => {
  const c = copyTree(t);
  const before = sha(c.output);
  fs.writeFileSync(c.src("99-orphan.js"), "// not in MODULES\n");
  for (const args of [["--check"], []]) {
    const r = run(c.tool, ...args);
    assert.equal(r.status, 1);
    assert.match(r.stderr, /99-orphan\.js/);
  }
  fs.rmSync(c.src("99-orphan.js"));
  fs.rmSync(c.src(MODULES[1]));
  for (const args of [["--check"], []]) {
    const r = run(c.tool, ...args);
    assert.equal(r.status, 1);
    assert.ok(r.stderr.includes(MODULES[1]));
  }
  assert.equal(sha(c.output), before);
});

test("the built file passes the RisuAI header check", (t) => {
  const c = copyTree(t);
  assert.equal(run(c.tool).status, 0);
  const r = run(path.join(__dirname, "check-plugin-header.cjs"), c.output);
  assert.equal(r.status, 0, r.stdout);
  assert.match(r.stdout, / OK name=archive_center_2 /);
});

test("the source parts are all listed once, LF and without a BOM", () => {
  assert.deepEqual(fs.readdirSync(SRC_DIR).sort(), [...MODULES].sort());
  assert.equal(new Set(MODULES).size, MODULES.length);
  for (const name of MODULES) {
    const bytes = fs.readFileSync(path.join(SRC_DIR, name));
    assert.ok(!bytes.includes("\r"), name + " has a CR");
    assert.ok(!bytes.includes("\ufeff"), name + " has a BOM");
    assert.equal(bytes.at(-1), 10, name + " ends with LF");
  }
});
