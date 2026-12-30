'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const { once } = require('node:events');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { setTimeout: sleep } = require('node:timers/promises');
const WebSocket = require('ws');

const BUILD_ENTRY = path.join(__dirname, '..', 'index.js');
const DEV_ENTRY = path.join(__dirname, '..', 'dev', 'index.js');

// A project with one extension dir holding two entries, as a
// checkout_post_purchase extension does.
function makeProject() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'jsbuild-entry-'));
  const src = path.join(root, 'extensions', 'upsell', 'src');
  fs.mkdirSync(src, { recursive: true });
  fs.writeFileSync(path.join(src, 'should-redirect.js'),
    'export async function shouldRedirect() { return { redirect: false }; }\n');
  fs.writeFileSync(path.join(src, 'index.js'), 'console.log("page");\n');
  return root;
}

function build(root, req) {
  const res = spawnSync('node', [BUILD_ENTRY], { cwd: root, input: JSON.stringify(req), encoding: 'utf8' });
  return JSON.parse(res.stdout.trim().split('\n').pop());
}

test('entry and output build one directory into two artifacts', () => {
  const root = makeProject();
  try {
    const sr = build(root, { action: 'build', name: 'upsell', entry: 'src/should-redirect.js', output: 'upsell-should-redirect' });
    assert.equal(sr.ok, true, JSON.stringify(sr));
    assert.match(sr.artifacts[0], /^dist\/upsell-should-redirect\.[0-9a-f]+\.js$/);
    const code = fs.readFileSync(path.join(root, sr.artifacts[0]), 'utf8');
    assert.match(code, /export\s*\{[^}]*shouldRedirect/, 'the server entry must keep its export');

    const page = build(root, { action: 'build', name: 'upsell' });
    assert.equal(page.ok, true, JSON.stringify(page));
    assert.match(page.artifacts[0], /^dist\/upsell\.[0-9a-f]+\.js$/);
    // Building the page must not clear the should-redirect artifact.
    assert.ok(fs.existsSync(path.join(root, sr.artifacts[0])));
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

// Connects like a checkout page does and fetches each event's bundles on arrival.
async function openPage() {
  const ws = new WebSocket('ws://localhost:8888');
  const events = [];
  ws.on('message', (raw) => {
    const { event, data } = JSON.parse(raw);
    events.push(Promise.all([data].flat().map(async (ext) => {
      const res = await fetch(ext.resourceUrl);
      return [ext.extensionId, res.ok ? await res.text() : `HTTP ${res.status}`];
    })).then((served) => ({ event, ...Object.fromEntries(served) })));
  });
  await once(ws, 'open');
  return {
    events,
    close: () => ws.terminate(),
    event: async (i) => {
      while (events.length <= i) await sleep(20, null, { ref: false });
      return events[i];
    },
  };
}

async function withDevServer(ids, fn) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'jsbuild-dev-'));
  const save = (id, code) => {
    fs.mkdirSync(path.join(root, 'extensions', id, 'src'), { recursive: true });
    fs.writeFileSync(path.join(root, 'extensions', id, 'src', 'index.js'), code);
  };
  for (const id of ids) save(id, 'console.log("v0");\n');
  const child = spawn('node', [DEV_ENTRY], { cwd: root });
  let log = '';
  for (const out of [child.stdout, child.stderr]) out.on('data', (d) => (log += d));
  const exited = once(child, 'exit');
  const run = async () => {
    while (!log.includes('started server')) await sleep(20, null, { ref: false });
    await sleep(500); // the file watcher is ready a moment later
    const logged = async (text) => {
      while (!log.includes(text)) await sleep(20, null, { ref: false });
    };
    await fn({ save, logged, dist: () => fs.readdirSync(path.join(root, 'dist')) });
  };
  try {
    await Promise.race([
      run(),
      exited.then(() => assert.fail('dev server exited:\n' + log)),
      sleep(30000, null, { ref: false }).then(() => assert.fail('timed out:\n' + log)),
    ]);
  } finally {
    child.kill();
    await exited;
    fs.rmSync(root, { recursive: true, force: true });
  }
}

test('dev serves the bundle just built and drops the previous one', async () => {
  await withDevServer(['banner', 'banner-bar', 'banner.bar', 'index'], async ({ save, logged, dist }) => {
    const page = await openPage();
    for (const [i, v] of ['v0', 'v1', 'v2', 'v3', 'v4'].entries()) {
      if (i) save('banner', `console.log("${v}");\n`);
      assert.match((await page.event(i)).banner, new RegExp(`"${v}"`));
    }
    save('banner', 'const = ;\n');
    await logged('build failed');
    save('banner', 'console.log("v5");\n');
    assert.match((await page.event(5)).banner, /"v5"/, 'a failed build pushes nothing');
    save('index', 'console.log("v1");\n');
    assert.match((await page.event(6)).index, /"v1"/);
    page.close();

    const reopened = await openPage();
    const init = await reopened.event(0);
    reopened.close();
    assert.equal(init.event, 'init');
    assert.match(init.banner, /"v5"/);
    assert.match(init['banner-bar'], /"v0"/);
    assert.match(init['banner.bar'], /"v0"/);
    assert.match(init.index, /"v1"/);
    assert.ok(dist().includes('index.js'), 'the page script must stay');
    assert.equal(dist().length, 5, dist().join(', '));
  });
});

test('dev ends on the last save when an earlier build is still running', async () => {
  await withDevServer(['banner'], async ({ save, dist }) => {
    const page = await openPage();
    await page.event(0);
    save('banner', 'console.log("slow");\n' + 'console.log(function () { return [1, 2, 3]; });\n'.repeat(60000));
    await sleep(400);
    save('banner', 'console.log("last");\n');
    await page.event(1);
    await sleep(1500);
    page.close();
    const last = await page.events.at(-1);
    assert.ok(last.banner.includes('"last"'), last.banner.slice(0, 80));
    assert.equal(dist().length, 2, dist().join(', '));
  });
});

test('entry outside the extension dir and artifact names with a path are rejected', () => {
  const root = makeProject();
  try {
    for (const req of [
      { entry: '../other/src/index.js' },
      { entry: path.join(root, 'x.js') },
      { output: '../escape' },
      { output: '.hidden' },
    ]) {
      const res = build(root, { action: 'build', name: 'upsell', ...req });
      assert.equal(res.ok, false, JSON.stringify(req));
    }
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
