#!/usr/bin/env node
/**
 * npm bin entry-point — runs the shoplazza binary of this platform's package
 * and forwards all arguments to it transparently.
 */

'use strict';

const { execFileSync } = require('child_process');
const path = require('path');

const platformPkg = `shoplazza-cli-${process.platform.replace('win32', 'windows')}-${process.arch}`;
const binName = process.platform === 'win32' ? 'shoplazza.exe' : 'shoplazza';

let binPath;
try {
  binPath = require.resolve(`${platformPkg}/bin/${binName}`);
} catch {
  process.stderr.write(
    `shoplazza: package ${platformPkg}, which holds the program for this platform, is not installed.\n` +
    `Reinstall with 'npm install -g shoplazza-cli --include=optional'. If it is still missing, the npm\n` +
    `registry in use may not have it yet: add '--registry https://registry.npmjs.org/'.\n`
  );
  process.exit(1);
}

// The binary is outside this package, so tell it where scripts/jsbuild is.
const env = { SHOPLAZZA_CLI_PKG_ROOT: path.join(__dirname, '..'), ...process.env };

try {
  execFileSync(binPath, process.argv.slice(2), { stdio: 'inherit', env });
} catch (err) {
  process.exit(err.status ?? 1);
}
