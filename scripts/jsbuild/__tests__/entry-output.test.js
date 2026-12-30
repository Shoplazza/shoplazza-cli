'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { spawn, spawnSync } = require('node:child_process');
const { once } = require('node:events');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { setTimeout: sleep } = require('node:timers/promises');
const vm = require('node:vm');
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

function build(root, req, env = {}) {
  const res = spawnSync('node', [BUILD_ENTRY], {
    cwd: root,
    input: JSON.stringify(req),
    encoding: 'utf8',
    env: { ...process.env, ...env },
  });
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

    // Extracted CSS stays out of the artifact list.
    const src = path.join(root, 'extensions', 'upsell', 'src');
    fs.writeFileSync(path.join(src, 'style.css'), '.a { color: red }\n');
    fs.writeFileSync(path.join(src, 'index.js'), 'import css from "./style.css";\nconsole.log(css);\n');
    const styled = build(root, { action: 'build', name: 'upsell' });
    assert.equal(styled.artifacts.length, 1, JSON.stringify(styled));
    assert.match(styled.artifacts[0], /^dist\/upsell\.[0-9a-f]+\.js$/);
    assert.match(fs.readFileSync(path.join(root, styled.artifacts[0]), 'utf8'), /\.a \{ color: red \}/);
    assert.ok(fs.readdirSync(path.join(root, 'dist')).some((f) => /^index\.[0-9a-f]+\.css$/.test(f)));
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
  const event = async (i) => {
    while (events.length <= i) await sleep(20, null, { ref: false });
    return events[i];
  };
  let read = 0;
  const shown = {};
  return {
    events,
    event,
    close: () => ws.terminate(),
    // The next new content of an extension; one save can be pushed twice.
    next: async (id) => {
      for (;;) {
        const code = (await event(read++))[id];
        if (code && code !== shown[id]) return (shown[id] = code);
      }
    },
  };
}

async function withDevServer(ids, fn, rootFiles = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), 'jsbuild-dev-'));
  const save = (id, code, file = 'index.js') => {
    fs.mkdirSync(path.join(root, 'extensions', id, 'src'), { recursive: true });
    fs.writeFileSync(path.join(root, 'extensions', id, 'src', file), code);
  };
  for (const id of ids) save(id, 'console.log("v0");\n');
  for (const [file, code] of Object.entries(rootFiles)) fs.writeFileSync(path.join(root, file), code);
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
    await fn({ save, logged, distPath: path.join(root, 'dist'), dist: () => fs.readdirSync(path.join(root, 'dist')) });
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
  await withDevServer(['banner', 'banner-bar', 'banner.bar', 'index'], async ({ save, logged, dist, distPath }) => {
    const page = await openPage();
    for (const v of ['v0', 'v1', 'v2', 'v3', 'v4']) {
      if (v !== 'v0') save('banner', `console.log("${v}");\n`);
      assert.match(await page.next('banner'), new RegExp(`"${v}"`));
    }
    save('banner', 'const = ;\n');
    await logged('build failed');
    save('banner', 'console.log("v5");\n');
    assert.match(await page.next('banner'), /"v5"/, 'a failed build pushes nothing new');
    save('index', 'console.log("v1");\n');
    assert.match(await page.next('index'), /"v1"/);

    save('banner', 'import v from "./new.js";\nconsole.log(v);\n');
    await logged('Could not resolve "./new.js"');
    save('banner', 'export default "v6";\n', 'new.js');
    assert.match(await page.next('banner'), /"v6"/, 'adding the missing file builds again');

    // A directory in its place cannot be removed as a file.
    const stuck = path.join(distPath, dist().find((f) => /^banner\.[0-9a-f]+\.js$/.test(f)));
    fs.rmSync(stuck);
    fs.mkdirSync(stuck);
    save('banner', 'console.log("v7");\n');
    assert.match(await page.next('banner'), /"v7"/, 'a bundle that cannot be removed does not stop the push');
    fs.rmdirSync(stuck);
    page.close();

    const reopened = await openPage();
    const init = await reopened.event(0);
    reopened.close();
    assert.equal(init.event, 'init');
    assert.match(init.banner, /"v7"/);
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

const PROJECT_CONFIGS = {
  'another input': "{ rollupOptions: { input: { aaa: './other.js' } } }",
  'a list of outputs': '{ rollupOptions: { output: [{}] } }',
  'a library': "{ lib: { entry: './other.js', name: 'Other', formats: ['es', 'umd'] } }",
};

for (const [name, config] of Object.entries(PROJECT_CONFIGS)) {
  test('dev serves the extension when the project vite.config.js has ' + name, async () => {
    await withDevServer(['banner'], async ({ save }) => {
      const page = await openPage();
      assert.match(await page.next('banner'), /"v0"/);
      save('banner', 'console.log("v1");\n');
      assert.match(await page.next('banner'), /"v1"/);
      page.close();
    }, { 'other.js': 'console.log("other");\n', 'vite.config.js': `module.exports = { build: ${config} };\n` });
  });
}

const IMPORT_CASES = [
  {
    name: 'side-effect import alone',
    source: "import './setup.js';\nlog.push(__EXTENSION_ID__);\n",
    want: ['setup', 'upsell'],
  },
  {
    name: 'side-effect imports before a default import',
    source: "import './setup.js';\nimport './style.css';\nimport a from './a.js';\nlog.push(a, __EXTENSION_ID__);\n",
    want: ['setup', 'A', 'upsell'],
    css: /\.a \{ color: red \}/,
  },
  {
    name: 'every import form, without semicolons',
    source: "import './setup.js'\nimport a, { b as c } from './a.js'\nimport {\n  b,\n} from './a.js'\nimport * as ns from './a.js'\nlog.push(a, b, c, ns.b, __EXTENSION_ID__)\n",
    want: ['setup', 'A', 'B', 'B', 'B', 'upsell'],
  },
  {
    name: 'code before and between imports',
    source: "const first = 1;\nimport a from './a.js';\nlog.push(first);\nimport { b } from './a.js';\nlog.push(a, b, __EXTENSION_ID__);\n",
    want: [1, 'A', 'B', 'upsell'],
  },
  {
    name: 'an import that ends the statement before it',
    source: "const f = () => log.push('f')\nimport a from './a.js'\n(() => log.push(a))()\nf()\n",
    want: ['A', 'f'],
  },
  {
    name: 'import text in comments and strings',
    source: "import a from './a.js';\n// import gone from './gone.js';\nlog.push(a, \"import x from 'y';\", __EXTENSION_ID__);\n",
    want: ['A', "import x from 'y';", 'upsell'],
  },
  {
    name: 'a comment on the last line without a newline',
    source: "import a from './a.js';\nlog.push(a, __EXTENSION_ID__); // end",
    want: ['A', 'upsell'],
  },
  {
    name: 'a file whose name starts with index.js',
    source: "import data from './index.json';\nimport * as view from './index.jsx';\nlog.push(data.k, typeof view);\n",
    want: ['function', 1, 'object'],
  },
];

for (const { name, source, want, css } of IMPORT_CASES) {
  test('src/index.js imports: ' + name, () => {
    const root = makeProject();
    try {
      const src = path.join(root, 'extensions', 'upsell', 'src');
      fs.writeFileSync(path.join(src, 'setup.js'), "log.push('setup');\n");
      fs.writeFileSync(path.join(src, 'a.js'), "export default 'A';\nexport const b = 'B';\n");
      fs.writeFileSync(path.join(src, 'style.css'), '.a { color: red }\n');
      fs.writeFileSync(path.join(src, 'index.json'), '{ "k": 1 }\n');
      fs.writeFileSync(path.join(src, 'index.jsx'), 'log.push(typeof (() => <b />));\n');
      fs.writeFileSync(path.join(src, 'index.js'), source);
      const res = build(root, { action: 'build', name: 'upsell' });
      assert.equal(res.ok, true, JSON.stringify(res));

      const dist = path.join(root, 'dist');
      const read = (ext) => fs.readdirSync(dist).filter((f) => f.endsWith(ext))
        .map((f) => fs.readFileSync(path.join(dist, f), 'utf8')).join('');
      const log = [];
      vm.runInNewContext(read('.js'), { log });
      assert.deepEqual(log, want);
      if (css) assert.match(read('.css'), css);
    } finally {
      fs.rmSync(root, { recursive: true, force: true });
    }
  });
}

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

test('build errors carry no terminal colors', () => {
  const root = makeProject();
  try {
    fs.writeFileSync(path.join(root, 'extensions', 'upsell', 'src', 'index.js'), 'const = ;\n');
    const res = build(root, { action: 'build', name: 'upsell' }, { FORCE_COLOR: '1' });
    assert.equal(res.ok, false, JSON.stringify(res));
    assert.match(res.error.message, /Unexpected token/);
    assert.ok(!res.error.message.includes('\u001b'), JSON.stringify(res.error.message));
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
