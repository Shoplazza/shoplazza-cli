'use strict';
const { cwd } = require('process');
const path = require('path');
const { vitePluginAddExtensionId } = require('./plugin/vite-plugin-add-extension-id');
const { vitePluginTransformExtensionHtml } = require('./plugin/vite-plugin-transform-extension-html');
const { vitePluginCssDefaultExport } = require('./plugin/vite-plugin-css-default-export');

function getDistPath() {
  return path.join(cwd(), 'dist');
}

module.exports = {
  // pageEntry = { [extensionId]: '<root>/extensions/<id>/src/index.js' }
  viteConfig: (pageEntry) => ({
    plugins: [vitePluginTransformExtensionHtml(), vitePluginAddExtensionId(), vitePluginCssDefaultExport()], // order matters: transform-html first
    base: '/',
    root: cwd(),
    build: {
      minify: false,
      emptyOutDir: false,
      copyPublicDir: false,
      commonjsOptions: { strictRequires: 'auto' },
      rollupOptions: {
        input: pageEntry,
        // Vite's app mode tree-shakes entry exports away; server extensions are
        // called through those exports. Client entries export nothing, so no-op there.
        preserveEntrySignatures: 'exports-only',
        output: {
          entryFileNames: '[name].[hash].js',
          chunkFileNames: '[name].[hash].js',
          hashCharacters: 'hex',
          // An entry's CSS is named after the entry file, so dist/<id>.* is the bundle alone.
          assetFileNames: ({ names }) => {
            const entry = pageEntry[path.basename(names[0] || '', '.css')];
            return entry ? `${path.parse(entry).name}.[hash].[ext]` : '[name].[hash].[ext]';
          },
          compact: true,
          inlineDynamicImports: false,
          dir: getDistPath(),
        },
        watch: { include: './extensions' },
      },
    },
  }),
};
