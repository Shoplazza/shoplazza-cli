#!/usr/bin/env node
/**
 * Stages and publishes the npm packages of a release: one package per platform
 * holding the binary, and shoplazza-cli, which depends on all of them optionally
 * so that npm installs the matching one.
 *
 *   node scripts/npm-release.js pack      stage the packages in dist/npm
 *   node scripts/npm-release.js publish   stage and publish; safe to run again
 *
 * Both take the binaries from the GitHub release of the version in package.json.
 */

'use strict';

const { execFileSync, spawnSync } = require('child_process');
const crypto = require('crypto');
const fs = require('fs');
const os = require('os');
const path = require('path');
const { isDeepStrictEqual } = require('util');

const ROOT = path.join(__dirname, '..');
const REGISTRY = 'https://registry.npmjs.org/';

// npm platform key → GoReleaser archive suffix, in publishing order.
const PLATFORMS = {
  'win32-x64': 'windows-amd64.zip',
  'win32-arm64': 'windows-arm64.zip',
  'darwin-arm64': 'darwin-arm64.tar.gz',
  'darwin-x64': 'darwin-amd64.tar.gz',
  'linux-arm64': 'linux-arm64.tar.gz',
  'linux-x64': 'linux-amd64.tar.gz',
};

const label = (key) => key.replace('win32', 'windows');
const packageName = (key) => `shoplazza-cli-${label(key)}`;
const binName = (key) => (key.startsWith('win32') ? 'shoplazza.exe' : 'shoplazza');
const readJSON = (file) => JSON.parse(fs.readFileSync(file, 'utf8'));
const writeJSON = (file, data) => fs.writeFileSync(file, JSON.stringify(data, null, 2) + '\n');

/** Writes the package directories under out; binaries maps platform key → file. */
function stage({ version, binaries, out }) {
  fs.rmSync(out, { recursive: true, force: true });
  const { private: _, scripts: __, devDependencies: ___, ...root } = readJSON(path.join(ROOT, 'package.json'));
  const shared = { license: root.license, repository: root.repository, homepage: root.homepage, bugs: root.bugs };

  const platforms = {};
  for (const [key, file] of Object.entries(binaries)) {
    const name = packageName(key);
    const [platform, cpu] = key.split('-');
    const dir = path.join(out, name);
    fs.mkdirSync(path.join(dir, 'bin'), { recursive: true });
    fs.copyFileSync(file, path.join(dir, 'bin', binName(key)));
    fs.chmodSync(path.join(dir, 'bin', binName(key)), 0o755);
    fs.copyFileSync(path.join(ROOT, 'LICENSE'), path.join(dir, 'LICENSE'));
    fs.writeFileSync(path.join(dir, 'README.md'),
      `# ${name}\n\nThe ${label(key)} program of [shoplazza-cli](https://www.npmjs.com/package/shoplazza-cli). Install that package instead.\n`);
    writeJSON(path.join(dir, 'package.json'), {
      name, version, description: `The ${label(key)} program of shoplazza-cli`,
      os: [platform], cpu: [cpu], files: ['bin'], ...shared,
    });
    platforms[key] = dir;
  }

  const main = path.join(out, 'shoplazza-cli');
  for (const entry of [...root.files, 'README.md', 'README.zh.md', 'LICENSE']) {
    fs.cpSync(path.join(ROOT, entry), path.join(main, entry), { recursive: true });
  }
  writeJSON(path.join(main, 'package.json'), {
    ...root, version,
    optionalDependencies: Object.fromEntries(Object.keys(binaries).map((key) => [packageName(key), version])),
  });
  return { platforms, main };
}

async function download(url) {
  const res = await fetch(url);
  if (!res.ok) throw new Error(`HTTP ${res.status} for ${url}`);
  return Buffer.from(await res.arrayBuffer());
}

/** Downloads and verifies the release archives; returns platform key → binary. */
async function releaseBinaries(version, dir) {
  const base = `https://github.com/Shoplazza/shoplazza-cli/releases/download/v${version}`;
  const sums = Object.fromEntries((await download(`${base}/checksums.txt`)).toString().trim().split('\n')
    .map((line) => line.trim().split(/\s+/).reverse()));
  const binaries = {};
  for (const [key, suffix] of Object.entries(PLATFORMS)) {
    const archive = `shoplazza-cli-${version}-${suffix}`;
    const data = await download(`${base}/${archive}`);
    if (crypto.createHash('sha256').update(data).digest('hex') !== sums[archive]) {
      throw new Error(`checksum mismatch: ${archive}`);
    }
    const file = path.join(dir, archive);
    const to = path.join(dir, key);
    fs.mkdirSync(to);
    fs.writeFileSync(file, data);
    if (archive.endsWith('.zip')) execFileSync('unzip', ['-q', file, '-d', to]);
    else execFileSync('tar', ['-xzf', file, '-C', to]);
    binaries[key] = path.join(to, binName(key));
  }
  return binaries;
}

function published(name, version) {
  const r = spawnSync('npm', ['view', `${name}@${version}`, 'version', '--prefer-online', '--registry', REGISTRY], { encoding: 'utf8' });
  return r.status === 0 && r.stdout.trim() === version;
}

/** Lists the files of an npm package, a directory or name@version, with their hashes. */
function packedFiles(spec) {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'shoplazza-pack-'));
  try {
    execFileSync('npm', ['pack', spec, '--pack-destination', tmp, '--prefer-online', '--registry', REGISTRY],
      { stdio: ['ignore', 'ignore', 'inherit'] });
    const tgz = path.join(tmp, fs.readdirSync(tmp)[0]);
    const tar = (...args) => execFileSync('tar', [args[0], tgz, ...args.slice(1)], { maxBuffer: Infinity });
    return tar('-tzf').toString().trim().split('\n').sort()
      .map((file) => [file, crypto.createHash('sha256').update(tar('-xOzf', file)).digest('hex')]);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

function publish(dir) {
  const { name, version } = readJSON(path.join(dir, 'package.json'));
  if (published(name, version)) {
    // The name may belong to someone else.
    if (!isDeepStrictEqual(packedFiles(dir), packedFiles(`${name}@${version}`))) {
      throw new Error(`${name}@${version} on npm differs from this release; check who published it: npm owner ls ${name}`);
    }
    console.log(`${name}@${version} is already published`);
    return;
  }
  execFileSync('npm', ['publish', dir, '--registry', REGISTRY], { stdio: 'inherit' });
}

async function waitForAll(names, version) {
  let missing = names;
  for (let i = 0; i < 60; i++) {
    missing = missing.filter((name) => !published(name, version));
    if (missing.length === 0) return;
    console.log(`Waiting for npm to list ${missing.join(', ')} …`);
    await new Promise((resolve) => setTimeout(resolve, 10000));
  }
  throw new Error(`npm does not list ${missing.join(', ')} yet; run this again later`);
}

async function main(command) {
  if (command !== 'pack' && command !== 'publish') {
    throw new Error('usage: node scripts/npm-release.js <pack|publish>');
  }
  const { version } = readJSON(path.join(ROOT, 'package.json'));
  if (command === 'publish') {
    const git = (...args) => execFileSync('git', args, { cwd: ROOT, encoding: 'utf8' }).trim();
    if (git('status', '--porcelain')) throw new Error('the working tree has changes');
    if (git('rev-parse', 'HEAD') !== git('rev-parse', `v${version}^{commit}`)) throw new Error(`HEAD is not v${version}`);
  }

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'shoplazza-release-'));
  try {
    const out = path.join(ROOT, 'dist', 'npm');
    const staged = stage({ version, binaries: await releaseBinaries(version, tmp), out });
    console.log(`Staged ${version} in ${out}`);
    if (command === 'pack') return;
    // shoplazza-cli goes last: installing it before its platform packages are
    // listed gives a CLI without a program.
    Object.values(staged.platforms).forEach(publish);
    await waitForAll(Object.keys(staged.platforms).map(packageName), version);
    publish(staged.main);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
}

if (require.main === module) {
  main(process.argv[2]).catch((err) => {
    console.error(`Error: ${err.message}`);
    process.exit(1);
  });
}

module.exports = { stage, publish, PLATFORMS };
