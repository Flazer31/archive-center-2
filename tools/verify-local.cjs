// Runs the repository's own checks in order and says what each one did. It uses
// only this tree, so it also runs in an extracted source archive.
// usage: node tools/verify-local.cjs [--quick] [--with-go]
//   --quick    leaves out the long plugin simulation
//   --with-go  adds go vet and go test; with AC2_TEST_MARIADB_DSN set, a
//              database test that was skipped is a failure
// A check left out is reported as SKIP, never as PASS. Exit 1 on any failure.
const fs = require("node:fs");
const path = require("node:path");
const readline = require("node:readline");
const { spawn, spawnSync } = require("node:child_process");

const ROOT = path.join(__dirname, "..");
// what the skip messages of the tests that need the database say
const DB_SKIP = /AC2_TEST_MARIADB_DSN|no database|MariaDB|VECTOR/i;
// a manual test that names the database engine but needs three AC2_HANDOVER_*
// programs, not the DSN
const NOT_DSN = /requires explicit synthetic old\/new binaries/;

const results = [];
function report(name, status, note = "") {
  results.push({ name, status, note });
  console.log("[" + status + "] " + name + (note ? " - " + note : "") + "\n");
}

function run(name, command, args, cwd = ROOT) {
  console.log("> " + name);
  const r = spawnSync(command, args, { cwd, stdio: "inherit" });
  report(name, r.status === 0 ? "PASS" : "FAIL", r.error ? r.error.message : r.status === 0 ? "" : r.signal ? "signal " + r.signal : "exit " + r.status);
}
const node = (...args) => run("node " + args.join(" "), process.execPath, args);

const works = (command) => { const r = spawnSync(command, ["--version"], { stdio: "ignore" }); return !r.error && r.status === 0; };
function posixTests() {
  // the same choices as the two tests make
  const windows = process.platform === "win32";
  const bash = process.env.AC2_TEST_BASH || (windows ? "C:/Program Files/Git/bin/bash.exe" : "/bin/bash");
  const python = process.env.AC2_TEST_PYTHON || (windows ? "python" : "python3");
  for (const [file, needs] of [["tools/install-posix.test.cjs", [bash, python]], ["tools/startup-posix.test.cjs", [bash]]]) {
    const missing = needs.filter((c) => !works(c));
    if (missing.length) report("node --test " + file, "SKIP", "not run, missing " + missing.join(", "));
    else node("--test", file);
  }
}

// go test through its JSON events, which carry the reason of each skip
async function goTest() {
  const name = "go test -count=1 ./...";
  console.log("> " + name);
  const child = spawn("go", ["test", "-count=1", "-json", "./..."], { cwd: path.join(ROOT, "go-service"), stdio: ["ignore", "pipe", "inherit"] });
  const ended = new Promise((resolve) => {
    child.on("error", (error) => resolve({ error }));
    child.on("close", (code) => resolve({ code }));
  });
  const output = new Map(), skips = [];
  let passed = 0;
  for await (const line of readline.createInterface({ input: child.stdout })) {
    let e;
    try { e = JSON.parse(line); } catch { console.log(line); continue; }
    const pkg = e.Package || e.ImportPath || "", key = pkg + "\0" + (e.Test || "");
    if (e.Action === "output" || e.Action === "build-output") {
      output.set(key, (output.get(key) || "") + e.Output);
      continue;
    }
    if (!["pass", "fail", "skip"].includes(e.Action)) continue;
    const text = output.get(key) || "";
    output.delete(key);
    if (e.Test) {
      if (e.Action === "pass") passed++;
      if (e.Action === "skip") skips.push({ test: pkg + " " + e.Test, text });
    }
    // a failure whole, a finished package in its own summary line
    if (e.Action === "fail") process.stdout.write(text);
    else if (!e.Test && text) console.log(text.trimEnd().split("\n").at(-1));
  }
  const { error, code } = await ended;
  // what never came to an end (a build error, a panic)
  if (code !== 0) for (const text of output.values()) process.stdout.write(text);
  const isDB = (s) => DB_SKIP.test(s.text) && !NOT_DSN.test(s.text);
  const db = skips.filter(isDB), other = skips.filter((s) => !isDB(s));
  for (const s of other) console.log("skipped: " + s.test + " (" + s.text.replace(/\s+/g, " ").trim() + ")");
  if (error || code !== 0) return report(name, "FAIL", error ? error.message : "exit " + code);
  report(name, "PASS", passed + " passed, " + other.length + " skipped for reasons other than the database (listed above)");
  if (process.env.AC2_TEST_MARIADB_DSN) {
    for (const s of db) console.log("database test skipped: " + s.test + " (" + s.text.replace(/\s+/g, " ").trim() + ")");
    report("MariaDB tests", db.length ? "FAIL" : "PASS", db.length ? db.length + " skipped although AC2_TEST_MARIADB_DSN is set" : "none skipped");
  } else {
    report("MariaDB tests", "SKIP", db.length + " not run, AC2_TEST_MARIADB_DSN is not set");
  }
}

async function main(args) {
  const unknown = args.filter((a) => a !== "--quick" && a !== "--with-go");
  if (unknown.length) throw new Error("unknown option: " + unknown.join(" "));
  process.exitCode = 1; // until the summary says otherwise
  node("tools/build-plugin.cjs", "--check");
  node("--check", "plugin/archive-center-2.js");
  node("tools/check-plugin-header.cjs", "plugin/archive-center-2.js");
  node("--test", "tools/build-plugin.test.cjs");
  node("--test", "plugin/tests/phase5-111.test.cjs");
  if (args.includes("--quick")) report("node --test tools/plugin-sim.test.cjs", "SKIP", "left out by --quick");
  else node("--test", "tools/plugin-sim.test.cjs");
  posixTests();
  if (args.includes("--with-go") && spawnSync("go", ["version"], { stdio: "ignore" }).status !== 0) {
    report("go vet and go test", "FAIL", "--with-go was asked for, but go does not run here");
  } else if (args.includes("--with-go")) {
    run("go vet ./...", "go", ["vet", "./..."], path.join(ROOT, "go-service"));
    await goTest();
  } else {
    report("go vet and go test", "SKIP", "add --with-go to run them");
  }
  console.log("Summary");
  for (const r of results) console.log("  " + r.status + "  " + r.name + (r.note ? " - " + r.note : ""));
  const count = (status) => results.filter((r) => r.status === status).length;
  console.log(count("PASS") + " passed, " + count("FAIL") + " failed, " + count("SKIP") + " skipped (a skipped check is not verified)");
  process.exitCode = count("FAIL") ? 1 : 0;
}

main(process.argv.slice(2)).catch((e) => { console.error("verify-local: " + e.message); process.exitCode = 1; });
