// Exercises the installer with real ZIP extraction and SHA-256, without network
// or package-manager access. The fixture launcher records the inherited stdin.
const assert = require('node:assert/strict');
const {spawnSync} = require('node:child_process');
const {createHash} = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');

const bash = process.env.AC2_TEST_BASH || (process.platform === 'win32'
  ? 'C:/Program Files/Git/bin/bash.exe' : '/bin/bash');
const root = fs.mkdtempSync(path.join(path.resolve(__dirname, '..'), '.install-test-'));
const defaultVersion = '1.0.0';
function command(program, args, options) {
  const result = spawnSync(program, args, {encoding: 'utf8', timeout: 15000, ...options});
  if (result.error) throw result.error;
  return result;
}

// how: 'file' = sh install.sh --version; 'latest' = no --version (the script
// asks the releases API); 'pipe' = the script itself on stdin, as "curl … | sh"
// opt.tools: 'no-unzip' / 'shasum' run with a PATH that holds only wrappers of the
// needed tools (unzip missing with a recording apt-get; shasum instead of sha256sum);
// opt.latest: 'compact' (one-line JSON) or 'bad' (no tag); opt.star: "hash *name" list
// opt.version: the release version (default 1.0.0); opt.footprint (outcome 'exists'):
// the AC2 install already there — 'same' (ac2-<version>, default), 'other' (ac2-1.10.0),
// 'versions', 'updates' (.updates), 'current', 'broken-link' (ac2-1.11.0 -> missing)
function snapshot(top) {
  const out = {};
  const walk = (rel) => {
    const full = path.join(top, rel);
    const st = fs.lstatSync(full);
    if (st.isSymbolicLink()) out[rel] = 'link:' + fs.readlinkSync(full);
    else if (st.isDirectory()) {
      out[rel] = 'dir';
      for (const n of fs.readdirSync(full)) walk(path.join(rel, n));
    } else out[rel] = 'file:' + fs.readFileSync(full, 'utf8');
  };
  walk('.');
  return out;
}

let skipped = 0;
function fixture(platform, arch, prefix, outcome, os = 'Linux', how = 'file', opt = {}) {
  const version = opt.version || defaultVersion, folder = 'ac2-' + version;
  const dir = fs.mkdtempSync(path.join(root, 'case-'));
  const file = (name, content) => fs.writeFileSync(path.join(dir, name), content, {mode: 0o700});
  const asset = `ac2-${version}-${platform}.zip`;
  // piped, the launcher has no stdin of its own to read (it gets the terminal when there is one)
  const launch = how === 'pipe' ? '#!/bin/sh\nprintf started > launched\n'
    : '#!/bin/sh\nIFS= read -r input\nprintf "%s" "$input" > launched\n';
  fs.mkdirSync(path.join(dir, 'fake'));
  fs.mkdirSync(path.join(dir, 'home/archive-center2/old'), {recursive: true});
  file('home/archive-center2/old/existing', 'preserved');
  // user files beside the installs, not AC2's: never a reason to stop
  fs.mkdirSync(path.join(dir, 'home/archive-center2/ac2-notes'));
  file('home/archive-center2/ac2-notes/keep', 'preserved');
  file('home/archive-center2/notes.txt', 'preserved');
  file('home/shareddata', 'preserved');
  file('fake/uname', `#!/bin/sh
case "$1" in -s) echo '${os}' ;; -m) echo '${arch}' ;; *) exit 1 ;; esac
`);
  file('latest.json', opt.latest === 'bad' ? '{"message":"API rate limit exceeded"}' : opt.latest === 'compact'
    ? `{"url":"https://api.github.com/x","tag_name":"v${version}","name":"release"}`
    : `{\n  "url": "https://api.github.com/x",\n  "tag_name": "v${version}",\n  "name": "release"\n}\n`);
  file('fake/curl', `#!/bin/sh
set -eu
printf '%s\\n' "$*" >> curl-calls
[ "$1" = -fsSL ] && [ "$3" = -o ]
case "$2" in
  https://api.github.com/repos/test-owner/test-repo/releases/latest)
    cp latest.json "$4" ;;
  https://github.com/test-owner/test-repo/releases/download/v${version}/SHA256SUMS.txt)
    ${outcome === 'sums-download' ? 'printf "%s\\n" "$2" >> downloads; exit 22' : 'cp fixture-sums "$4"'} ;;
  https://github.com/test-owner/test-repo/releases/download/v${version}/${asset})
    ${outcome === 'pkg-download' ? 'printf "%s\\n" "$2" >> downloads; exit 22' : 'cp fixture.zip "$4"'} ;;
  *) exit 98 ;;
esac
printf '%s\\n' "$2" >> downloads
`);
  const archive = command(process.env.AC2_TEST_PYTHON || (process.platform === 'win32' ? 'python' : 'python3'),
    ['-c', 'import sys,zipfile\nwith zipfile.ZipFile("fixture.zip", "w") as z: z.writestr(sys.argv[2], sys.argv[1])',
      launch + (outcome === 'launch-error' ? 'exit 7\n' : ''), outcome === 'no-start' ? 'README.txt' : '01_AC2_start.sh'],
    {cwd: dir});
  assert.equal(archive.status, 0, archive.stderr);
  const hash = createHash('sha256').update(fs.readFileSync(path.join(dir, 'fixture.zip'))).digest('hex');
  // no-entry: the list names another package only
  const listed = outcome === 'no-entry' ? asset.replace(platform, 'linux-riscv64') : asset;
  file('fixture-sums', `${outcome === 'checksum' ? '0'.repeat(64) : hash} ${opt.star ? '*' : ' '}${listed}\r\n`);
  let before = null;
  if (outcome === 'exists') {
    const inst = path.join(dir, 'home/archive-center2');
    const footprint = opt.footprint || 'same';
    if (footprint === 'same' || footprint === 'other') {
      const name = footprint === 'same' ? folder : 'ac2-1.10.0';
      fs.mkdirSync(path.join(inst, name));
      file(`home/archive-center2/${name}/01_AC2_start.sh`, 'existing version');
    } else if (footprint === 'versions') {
      fs.mkdirSync(path.join(inst, 'versions/1.11.0/bin'), {recursive: true});
    } else if (footprint === 'updates') {
      fs.mkdirSync(path.join(inst, '.updates'));
      file('home/archive-center2/.updates/update-state.json', '{}');
    } else if (footprint === 'current') {
      file('home/archive-center2/current', 'versions/1.11.0\n');
    } else if (footprint === 'broken-link') {
      try {
        // a junction needs no symlink privilege on Windows; both are links to bash
        fs.symlinkSync(path.join(inst, 'missing-target'), path.join(inst, 'ac2-1.11.0'),
          process.platform === 'win32' ? 'junction' : 'dir');
      } catch (e) {
        // Windows without symlink permission: this case alone cannot be built here
        console.log(`SKIP broken-link (${e.code})`);
        skipped++;
        return;
      }
    } else throw new Error('footprint ' + footprint);
    before = snapshot(path.join(dir, 'home'));
  }
  fs.copyFileSync(path.join(__dirname, '../install.sh'), path.join(dir, 'install.sh'));
  const run = {
    file: 'exec sh ./install.sh --repo test-owner/test-repo --version "$1"',
    latest: 'exec sh ./install.sh --repo test-owner/test-repo',
    pipe: 'exec sh -s -- --repo test-owner/test-repo < install.sh',
  }[how];
  let path0 = 'PATH="$PWD/fake:$PATH"; export PATH; command -v unzip && command -v sha256sum || exit 97; ';
  if (opt.tools) {
    // only these tools exist: each wrapper runs the real one
    const need = ['sh', 'grep', 'sed', 'awk', 'mktemp', 'mkdir', 'rm', 'id', 'cp', 'cat', 'uname0']
      .concat(opt.tools === 'shasum' ? ['unzip'] : ['sha256sum']);
    fs.mkdirSync(path.join(dir, 'bin'));
    for (const n of need) {
      if (n === 'uname0') continue;
      const real = command(bash, ['-c', 'command -v ' + n]).stdout.trim();
      assert.ok(real, 'tool ' + n);
      file('bin/' + n, `#!/bin/sh\nexec '${real}' "$@"\n`);
    }
    const sha = command(bash, ['-c', 'command -v sha256sum']).stdout.trim();
    if (opt.tools === 'shasum') file('bin/shasum', `#!/bin/sh\n[ "$1" = -a ] && [ "$2" = 256 ] || exit 96\nshift 2\nexec '${sha}' "$@"\n`);
    file('bin/sudo', '#!/bin/sh\nexec "$@"\n');
    file('bin/apt-get', '#!/bin/sh\nprintf "%s\\n" "$*" >> apt-calls\n');
    path0 = 'PATH="$PWD/fake:$PWD/bin"; export PATH; ';
  }
  const result = command(bash,
    ['-c', path0 + run, 'test', version],
    {cwd: dir, input: 'terminal input\n', env: {...process.env, HOME: 'home', PREFIX: prefix}});
  const installed = path.join(dir, 'home/archive-center2', folder);
  const read = (name) => fs.readFileSync(path.join(dir, name), 'utf8');
  if (outcome === 'success' || outcome === 'launch-error') {
    assert.equal(result.status, outcome === 'success' ? 0 : 7, result.stdout + result.stderr);
    assert.equal(read('launched'), how === 'pipe' ? 'started' : 'terminal input');
    // the checksum list and the package; without --version the release lookup first
    assert.equal(read('downloads').trim().split('\n').length, how === 'file' ? 2 : 3);
    assert.equal(fs.existsSync(path.join(installed, '01_AC2_start.sh')), true);
  } else {
    assert.equal(result.status, 1, result.stdout + result.stderr);
    assert.equal(fs.existsSync(path.join(dir, 'launched')), false);
    assert.equal(fs.readdirSync(path.join(dir, 'home')).some((n) => n.startsWith('.ac2-install')), false);
    if (outcome === 'no-unzip') {
      // the tool was asked for, then the package could not be unpacked: no install folder is left
      assert.match(read('apt-calls'), /install -y unzip/);
      assert.match(result.stderr, /패키지를 풀지 못했습니다/);
      assert.equal(fs.existsSync(installed), false);
    } else if (outcome === 'bad-latest') {
      assert.match(result.stderr, /최신 버전/);
      assert.equal(fs.existsSync(installed), false);
    } else if (outcome === 'checksum') {
      assert.match(result.stderr, /SHA-256/);
      assert.equal(fs.existsSync(installed), false);
    } else if (outcome === 'pkg-download') {
      assert.match(result.stderr, /패키지를 받지 못했습니다/);
      assert.equal(fs.existsSync(installed), false);
    } else if (outcome === 'sums-download') {
      // the package is not fetched without its checksum list
      assert.match(result.stderr, /체크섬 목록을 받지 못했습니다/);
      assert.equal(read('downloads').includes(`${asset}\n`), false);
      assert.equal(fs.existsSync(installed), false);
    } else if (outcome === 'no-entry') {
      assert.match(result.stderr, /항목을 확인할 수 없습니다/);
      assert.equal(fs.existsSync(installed), false);
    } else if (outcome === 'no-start') {
      // the folder this run made and could not finish is removed
      assert.match(result.stderr, /01_AC2_start\.sh를 찾을 수 없습니다/);
      assert.equal(fs.existsSync(installed), false);
    } else if (outcome === 'exists') {
      // found before anything else, with or without --version: 0 network calls
      // (not even the version lookup), no tool installed, nothing created or changed
      assert.match(result.stderr, /이미 (설치된 AC2가 있습니다|설치되어 있습니다)/);
      assert.match(result.stderr, /업데이트|덮어쓰지 않습니다/);
      assert.equal(fs.existsSync(path.join(dir, 'curl-calls')), false, 'network call');
      assert.equal(fs.existsSync(path.join(dir, 'downloads')), false);
      assert.equal(fs.existsSync(path.join(dir, 'apt-calls')), false, 'package manager call');
      assert.deepEqual(snapshot(path.join(dir, 'home')), before);
    } else {
      assert.match(result.stderr, new RegExp(os + '/' + arch));
      assert.equal(fs.existsSync(path.join(dir, 'downloads')), false);
      assert.equal(fs.existsSync(installed), false);
    }
  }
  // nothing else under HOME is touched and the work folder is gone
  assert.equal(read('home/shareddata'), 'preserved');
  assert.equal(read('home/archive-center2/old/existing'), 'preserved');
  assert.deepEqual(fs.readdirSync(path.join(dir, 'home')).sort(), ['archive-center2', 'shareddata']);
  assert.equal(read('home/archive-center2/ac2-notes/keep'), 'preserved');
  assert.equal(read('home/archive-center2/notes.txt'), 'preserved');
  passed++;
  console.log(`PASS ${platform} ${outcome} ${os} ${how}${opt.footprint ? ' ' + opt.footprint : ''}${opt.version ? ' v' + opt.version : ''}`);
}
let passed = 0;

try {
  fixture('android-arm64', 'aarch64', '/data/data/com.termux/files/usr', 'success');
  fixture('linux-amd64', 'x86_64', '', 'success');
  fixture('linux-arm64', 'aarch64', '', 'success');
  fixture('linux-amd64', 'x86_64', '', 'checksum');
  fixture('linux-amd64', 'x86_64', '', 'exists');
  fixture('linux-amd64', 'x86_64', '', 'launch-error');
  fixture('linux-amd64', 'i686', '', 'unsupported');
  fixture('darwin-arm64', 'arm64', '', 'success', 'Darwin');
  fixture('darwin-amd64', 'x86_64', '', 'success', 'Darwin');
  fixture('darwin-amd64', 'ppc', '', 'unsupported', 'Darwin');
  fixture('android-arm64', 'x86_64', '/data/data/com.termux/files/usr', 'unsupported');
  fixture('linux-amd64', 'x86_64', '', 'pkg-download');
  fixture('linux-amd64', 'x86_64', '', 'sums-download');
  fixture('linux-amd64', 'x86_64', '', 'no-entry');
  fixture('linux-amd64', 'x86_64', '', 'no-start');
  fixture('linux-arm64', 'aarch64', '', 'no-start', 'Linux', 'pipe');
  fixture('linux-amd64', 'x86_64', '', 'success', 'Linux', 'latest');
  fixture('linux-arm64', 'aarch64', '', 'success', 'Linux', 'pipe');
  fixture('linux-amd64', 'x86_64', '', 'checksum', 'Linux', 'pipe');
  fixture('linux-amd64', 'x86_64', '', 'exists', 'Linux', 'file', {tools: 'no-unzip'});
  fixture('linux-amd64', 'x86_64', '', 'exists', 'Linux', 'latest');
  fixture('linux-amd64', 'x86_64', '', 'exists', 'Linux', 'latest', {tools: 'no-unzip'});
  fixture('linux-amd64', 'x86_64', '', 'no-unzip', 'Linux', 'file', {tools: 'no-unzip'});
  fixture('darwin-arm64', 'arm64', '', 'success', 'Darwin', 'file', {tools: 'shasum'});
  fixture('linux-amd64', 'x86_64', '', 'success', 'Linux', 'latest', {latest: 'compact', star: true});
  fixture('linux-amd64', 'x86_64', '', 'bad-latest', 'Linux', 'latest', {latest: 'bad'});
  // M-22: any existing AC2 install stops a fresh install before tools, mktemp and network,
  // for --version (also another version than the one there), latest, and "curl | sh"
  for (const how of ['file', 'latest', 'pipe']) {
    for (const footprint of ['same', 'other', 'versions', 'updates', 'current', 'broken-link']) {
      fixture('linux-amd64', 'x86_64', '', 'exists', 'Linux', how, {footprint, version: '2.0.0'});
    }
  }
  fixture('linux-amd64', 'x86_64', '', 'exists', 'Linux', 'file', {tools: 'no-unzip', footprint: 'other', version: '2.0.0'});
  fixture('linux-amd64', 'x86_64', '', 'exists', 'Linux', 'latest', {tools: 'no-unzip', footprint: 'versions'});
  fixture('linux-amd64', 'x86_64', '', 'exists', 'Linux', 'pipe', {tools: 'no-unzip', footprint: 'updates'});
  fixture('android-arm64', 'aarch64', '/data/data/com.termux/files/usr', 'exists', 'Linux', 'latest', {footprint: 'current'});
  fixture('darwin-arm64', 'arm64', '', 'exists', 'Darwin', 'file', {footprint: 'other', version: '2.0.0'});
  // a new version beside only non-AC2 user files installs normally
  fixture('linux-amd64', 'x86_64', '', 'success', 'Linux', 'file', {version: '2.0.0'});
  console.log(`install-posix: ${passed} passed, ${skipped} skipped`);
} finally {
  fs.rmSync(root, {recursive: true, force: true});
}
