'use strict';
// Installs the packages of a release the way a user does, for the host platform.
// Runs with the `npm` on PATH.
const { test, before, after } = require('node:test');
const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { stage, PLATFORMS } = require('../npm-release.js');

const ROOT = path.join(__dirname, '..', '..');
const WINDOWS = process.platform === 'win32';
const HOST = `${process.platform}-${process.arch}`;
const HOST_PKG = `shoplazza-cli-${HOST.replace('win32', 'windows')}`;
const VERSION = require('../../package.json').version;

let tmp, env, prefix, installLog, runJs;

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, { encoding: 'utf8', env, ...opts });
  return { status: r.status, stdout: r.stdout, stderr: r.stderr, all: `${r.stdout}${r.stderr}${r.error || ''}` };
}

function npm(args, opts) {
  return run(WINDOWS ? 'npm.cmd' : 'npm', args, { shell: WINDOWS, ...opts });
}

function must(r, what) {
  assert.equal(r.status, 0, `${what}: ${r.all}`);
  return r;
}

const cli = (args, opts) => run(process.execPath, [runJs, ...args], opts);

function pack(dir) {
  must(npm(['pack', '--pack-destination', tmp], { cwd: dir }), 'npm pack');
  const { name, version } = JSON.parse(fs.readFileSync(path.join(dir, 'package.json'), 'utf8'));
  return path.join(tmp, `${name}-${version}.tgz`);
}

/** Builds and packs a release for the host platform; returns the tarball of the main package. */
function release(version) {
  const bin = path.join(tmp, WINDOWS ? 'shoplazza.exe' : 'shoplazza');
  const ldflags = `-X github.com/Shoplazza/shoplazza-cli/v2/internal/build.Version=${version}`;
  must(run('go', ['build', '-ldflags', ldflags, '-o', bin, '.'], { cwd: ROOT }), 'go build');

  const { platforms, main } = stage({ version, binaries: { [HOST]: bin }, out: path.join(tmp, 'stage') });
  // The platform package is not in the registry yet: point the main one at the tarball.
  const manifest = path.join(main, 'package.json');
  const pkg = JSON.parse(fs.readFileSync(manifest, 'utf8'));
  pkg.optionalDependencies[HOST_PKG] = `file:${pack(platforms[HOST])}`;
  fs.writeFileSync(manifest, JSON.stringify(pkg));
  return pack(main);
}

before(() => {
  tmp = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'shoplazza-npm-')));
  const home = path.join(tmp, 'home');
  fs.mkdirSync(home);
  const go = { GOPATH: goEnv('GOPATH'), GOCACHE: goEnv('GOCACHE'), GOMODCACHE: goEnv('GOMODCACHE') };
  env = {
    ...process.env, ...go, HOME: home, USERPROFILE: home, LOCALAPPDATA: path.join(home, 'Local'), XDG_CACHE_HOME: '',
    npm_config_userconfig: path.join(home, '.npmrc'), SHOPLAZZA_CLI_NO_NOTICE: '1',
  };
  delete env.SHOPLAZZA_CLI_PKG_ROOT;

  prefix = path.join(tmp, 'prefix');
  fs.mkdirSync(prefix);
  installLog = must(npm(['install', '-g', '--prefix', prefix, release(VERSION)]), 'npm install -g').all;
  runJs = path.join(prefix, WINDOWS ? '' : 'lib', 'node_modules', 'shoplazza-cli', 'scripts', 'run.js');
});

after(() => fs.rmSync(tmp, { recursive: true, force: true }));

function goEnv(name) {
  return spawnSync('go', ['env', name], { encoding: 'utf8' }).stdout.trim();
}

test('install warns about no install scripts', () => {
  assert.doesNotMatch(installLog, /install.scripts/i);
});

test('the installed command runs this version', () => {
  const r = must(cli(['--version']), 'shoplazza --version');
  assert.match(r.stdout, new RegExp(`shoplazza version ${VERSION.replace(/\./g, '\\.')}`));
});

// The fake programs are shell scripts.
test('every platform runs the program of its own package', { skip: WINDOWS }, () => {
  const fake = path.join(tmp, 'fake');
  fs.writeFileSync(fake, '#!/bin/sh\necho "$0"\n');
  const out = path.join(tmp, 'all', 'node_modules');
  const { main } = stage({ version: VERSION, binaries: Object.fromEntries(Object.keys(PLATFORMS).map((key) => [key, fake])), out });

  const names = Object.keys(JSON.parse(fs.readFileSync(path.join(main, 'package.json'), 'utf8')).optionalDependencies);
  assert.deepEqual(names, ['windows-x64', 'windows-arm64', 'darwin-arm64', 'darwin-x64', 'linux-arm64', 'linux-x64']
    .map((suffix) => `shoplazza-cli-${suffix}`));
  Object.keys(PLATFORMS).forEach((key, i) => {
    const [platform, arch] = key.split('-');
    const { os: oses, cpu } = JSON.parse(fs.readFileSync(path.join(out, names[i], 'package.json'), 'utf8'));
    assert.deepEqual([oses, cpu], [[platform], [arch]]);
    const script = `for (const [k, value] of Object.entries({ platform: '${platform}', arch: '${arch}' })) Object.defineProperty(process, k, { value });
      require(${JSON.stringify(path.join(main, 'scripts', 'run.js'))});`;
    const r = must(run(process.execPath, ['-e', script]), key);
    assert.equal(path.dirname(r.stdout.trim()), path.join(out, names[i], 'bin'));
  });
});

test('a non-zero exit code reaches the caller', () => {
  assert.equal(cli(['no-such-command']).status, 2);
});

test('the first extension build installs the build tools, the second reuses them', () => {
  const project = path.join(tmp, 'project');
  fs.cpSync(path.join(ROOT, 'scripts', 'jsbuild', '__tests__', 'fixtures', 'basic'), project, { recursive: true });
  const opts = { cwd: project, env: { ...env, npm_config_omit: 'optional' } };
  // A vite of the user's own, installed globally next to the CLI.
  const globalVite = path.join(runJs, '..', '..', '..', 'vite');
  fs.mkdirSync(globalVite);
  fs.writeFileSync(path.join(globalVite, 'index.js'), "throw new Error('loaded the global vite');");
  const build = () => must(cli(['checkout-extension', 'build', '--name', 'demo', '--format', 'json'], opts), 'build');
  const first = build();
  assert.equal(JSON.parse(first.stdout).ok, true);
  assert.match(first.stderr, /Installing the build tools/);
  const second = build();
  assert.doesNotMatch(second.stderr, /Installing the build tools/);
  assert.deepEqual(JSON.parse(second.stdout).artifacts, JSON.parse(first.stdout).artifacts);

  // A virus scanner or a cleaner took a tool away.
  const tool = fs.readdirSync(env.HOME, { recursive: true }).find((p) => p.endsWith(path.join('node_modules', '@esbuild')));
  fs.rmSync(path.join(env.HOME, tool), { recursive: true });
  assert.match(build().stderr, /Installing the build tools/);
});

test('shoplazza update replaces the running program', () => {
  const next = '99.0.0';
  const tarball = release(next);
  // An npm whose registry has `next` as the latest version.
  const shims = path.join(tmp, 'shims');
  fs.mkdirSync(shims);
  fs.writeFileSync(path.join(shims, 'npm.js'), `
    if (process.argv[2] === 'view') { console.log('${next}'); process.exit(0); }
    process.env.PATH = process.env.REAL_PATH;
    const args = process.argv.slice(2).map((a) => (a === 'shoplazza-cli@latest' ? ${JSON.stringify(tarball)} : a));
    const r = require('node:child_process').spawnSync('npm', [...args, '--prefix', ${JSON.stringify(prefix)}],
      { stdio: 'inherit', shell: ${WINDOWS} });
    process.exit(r.status ?? 1);`);
  fs.writeFileSync(path.join(shims, 'npm'), '#!/bin/sh\nexec node "$(dirname "$0")/npm.js" "$@"\n', { mode: 0o755 });
  fs.writeFileSync(path.join(shims, 'npm.cmd'), '@node "%~dp0npm.js" %*\r\n');
  const PATH = Object.keys(env).find((k) => k.toUpperCase() === 'PATH');
  const updateEnv = {
    ...env, [PATH]: shims + path.delimiter + env[PATH], REAL_PATH: env[PATH], SHOPLAZZA_CLI_SKIP_SKILLS: '1',
  };

  const r = must(cli(['update', '--format', 'json'], { env: updateEnv }), 'shoplazza update');
  assert.equal(JSON.parse(r.stdout).updated, true);
  assert.match(must(cli(['--version']), 'shoplazza --version').stdout, /shoplazza version 99\.0\.0/);
});

// The release script runs on macOS and Linux only.
test('publishing skips a version on npm only when it is the same package', { skip: WINDOWS }, () => {
  const ours = path.join(tmp, 'stage', HOST_PKG);
  const { version } = JSON.parse(fs.readFileSync(path.join(ours, 'package.json'), 'utf8'));
  const theirs = path.join(tmp, 'theirs');
  fs.cpSync(ours, theirs, { recursive: true });
  fs.appendFileSync(path.join(theirs, 'bin', 'shoplazza'), 'x');
  const bin = path.join(tmp, 'registry');
  const log = path.join(tmp, 'published.log');
  fs.mkdirSync(bin);
  // An npm whose registry serves the package in $ON_NPM, if set.
  fs.writeFileSync(path.join(bin, 'npm'), `#!/bin/sh
    export PATH="$REAL_PATH"
    case "$1 $2" in
      view*) [ -z "$ON_NPM" ] && exit 1; echo '${version}' ;;
      publish*) echo "$2" >> '${log}' ;;
      "pack shoplazza-cli-"*) shift 2; exec npm pack "$ON_NPM" "$@" ;;
      *) exec npm "$@" ;;
    esac\n`, { mode: 0o755 });
  const publish = (onNpm) => {
    fs.rmSync(log, { force: true });
    const r = run(process.execPath, ['-e', 'require(process.argv[1]).publish(process.argv[2])', path.join(ROOT, 'scripts', 'npm-release.js'), ours],
      { env: { ...env, PATH: bin + path.delimiter + env.PATH, REAL_PATH: env.PATH, ON_NPM: onNpm } });
    return { ...r, published: fs.existsSync(log) };
  };

  const missing = must(publish(''), 'publish');
  assert.equal(missing.published, true);
  const same = must(publish(ours), 'publish again');
  assert.equal(same.published, false);
  const other = publish(theirs);
  assert.notEqual(other.status, 0);
  assert.equal(other.published, false);
  assert.match(other.stderr, /differs from this release/);
});

test('a missing platform package is explained', () => {
  const dir = path.dirname(path.dirname(runJs));
  for (const d of [path.join(dir, 'node_modules'), path.dirname(dir)]) {
    fs.rmSync(path.join(d, HOST_PKG), { recursive: true, force: true });
  }
  const r = cli(['--version']);
  assert.equal(r.status, 1);
  assert.match(r.stderr, new RegExp(HOST_PKG));
  assert.match(r.stderr, /--include=optional/);
});
