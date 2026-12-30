const path = require('path');
const acorn = require('acorn');
const MagicString = require('magic-string');

const parseExtension = (code, name) => {
  const { body } = acorn.parse(code, { ecmaVersion: 'latest', sourceType: 'module' });
  const main = new MagicString(code);
  let importString = '';
  for (const { type, start, end } of body) {
    if (type !== 'ImportDeclaration') continue;
    importString += code.slice(start, end).replace(/;?$/, ';');
    main.update(start, end, ';');
  }
  return `${importString}(function(){const __EXTENSION_ID__=${JSON.stringify(name)};${main}\n})()`;
};
module.exports = {
  vitePluginAddExtensionId: function () {
    return {
      name: 'vitePluginAddExtensionId',
      enforce: 'pre',
      apply: 'build',
      transform: (code, _id) => {
        const normId = _id.split(path.sep).join('/'); // cross-platform: match on forward slashes
        if (/\/extensions\/.*\/src\/index\.js$/.test(normId)) {
          return parseExtension(code, normId.match(/extensions\/(\S*)\/src\/index\./)[1]);
        }
        return code;
      },
      buildEnd: () => {
        console.log('end');
      }
    };
  }
};
