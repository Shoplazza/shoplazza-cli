'use strict';

const CSS_FILE = /(?<!\.module)\.(?:css|less|sass|scss|styl|stylus|pcss|postcss|sss)$/;

// Makes `import css from './a.css'` return the CSS text.
module.exports = {
  vitePluginCssDefaultExport: () => ({
    name: 'vitePluginCssDefaultExport',
    enforce: 'post',
    apply: 'build',
    transform: (_code, id) =>
      CSS_FILE.test(id) ? { code: `export { default } from ${JSON.stringify(id + '?inline')};`, map: null } : null
  })
};
