'use strict';
// Installs the packages of a release the way a user does, for the host platform.
// Runs with the `npm` on PATH, or with the npm-cli.js that $NPM_CLI names.
const { test, before, after } = require('node:test');
const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { stage } = require('../npm-release.js');

const ROOT = path.join(__dirname, '..', '..');
const WINDOWS = process.platform === 'win32';
const HOST = `${process.platform}-${process.arch}`;
const VERSION = require('../../package.json').version;

let tmp, env, installLog, runJs;

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, { encoding: 'utf8', env, ...opts });
  return { status: r.status, stdout: r.stdout, stderr: r.stderr, all: `${r.stdout}${r.stderr}${r.error || ''}` };
}

function npm(args, opts) {
  if (process.env.NPM_CLI) return run(process.execPath, [process.env.NPM_CLI, ...args], opts);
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

  const bin = path.join(tmp, WINDOWS ? 'shoplazza.exe' : 'shoplazza');
  const ldflags = `-X github.com/Shoplazza/shoplazza-cli/v2/internal/build.Version=${VERSION}`;
  must(run('go', ['build', '-ldflags', ldflags, '-o', bin, '.'], { cwd: ROOT }), 'go build');

  const { platforms, main } = stage({ version: VERSION, binaries: { [HOST]: bin }, out: path.join(tmp, 'stage') });
  // The platform package is not in the registry yet: point the main one at the tarball.
  const manifest = path.join(main, 'package.json');
  const pkg = JSON.parse(fs.readFileSync(manifest, 'utf8'));
  pkg.optionalDependencies[`shoplazza-cli-${HOST}`] = `file:${pack(platforms[HOST])}`;
  fs.writeFileSync(manifest, JSON.stringify(pkg));

  const prefix = path.join(tmp, 'prefix');
  fs.mkdirSync(prefix);
  installLog = must(npm(['install', '-g', '--prefix', prefix, pack(main)]), 'npm install -g').all;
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

test('a non-zero exit code reaches the caller', () => {
  assert.equal(cli(['no-such-command']).status, 2);
});

test('the first extension build installs the build tools, the second reuses them', () => {
  const project = path.join(tmp, 'project');
  fs.cpSync(path.join(ROOT, 'scripts', 'jsbuild', '__tests__', 'fixtures', 'basic'), project, { recursive: true });
  const build = () => must(cli(['checkout-extension', 'build', '--name', 'demo', '--format', 'json'], { cwd: project }), 'build');
  const first = build();
  assert.equal(JSON.parse(first.stdout).ok, true);
  assert.match(first.stderr, /Installing the build tools/);
  const second = build();
  assert.doesNotMatch(second.stderr, /Installing the build tools/);
  assert.deepEqual(JSON.parse(second.stdout).artifacts, JSON.parse(first.stdout).artifacts);
});

test('a missing platform package is explained', () => {
  const dir = path.dirname(path.dirname(runJs));
  for (const d of [path.join(dir, 'node_modules'), path.dirname(dir)]) {
    fs.rmSync(path.join(d, `shoplazza-cli-${HOST}`), { recursive: true, force: true });
  }
  const r = cli(['--version']);
  assert.equal(r.status, 1);
  assert.match(r.stderr, new RegExp(`shoplazza-cli-${HOST}`));
  assert.match(r.stderr, /--include=optional/);
});
