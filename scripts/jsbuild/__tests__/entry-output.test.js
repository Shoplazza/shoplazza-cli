'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const BUILD_ENTRY = path.join(__dirname, '..', 'index.js');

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

    // app deploy uploads artifacts[0], so extracted CSS must stay out of the list.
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
