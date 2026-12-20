import esbuild from 'esbuild';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { auditHtmlBundle } from '@danicat/mcp-app-kit-ui/smoke';

const require = createRequire(import.meta.url);
const __dirname = path.dirname(fileURLToPath(import.meta.url));
const outHtmlPath = path.resolve(__dirname, '../internal/mcpapp/dist/app.html');

const tokensCssPath = require.resolve('@danicat/mcp-app-kit-ui/tokens.css');
const primitivesCssPath = require.resolve('@danicat/mcp-app-kit-ui/primitives.css');

const jsResult = await esbuild.build({
  entryPoints: [path.join(__dirname, 'src/app.ts')],
  bundle: true,
  minify: true,
  format: 'iife',
  platform: 'browser',
  target: ['es2022'],
  write: false,
  legalComments: 'none',
});

const jsCode = jsResult.outputFiles[0].text.replace(/<\/script/gi, '<\\/script');
const tokensCss = fs.readFileSync(tokensCssPath, 'utf8');
const primitivesCss = fs.readFileSync(primitivesCssPath, 'utf8');
const cssCode = fs.readFileSync(path.join(__dirname, 'src/styles.css'), 'utf8');
const combinedCss = [tokensCss.trim(), primitivesCss.trim(), cssCode.trim()].join('\n\n');
const htmlTemplate = fs.readFileSync(path.join(__dirname, 'src/index.html'), 'utf8');

// Use function replacers so '$' sequences in minified JS/CSS are never expanded.
const finalHtml = htmlTemplate
  .replace('/*__INLINE_CSS__*/', () => combinedCss)
  .replace('/*__INLINE_JS__*/', () => jsCode);

// Fail fast if the inlined script has any syntax error.
const scriptMatch = finalHtml.match(/<script>([\s\S]*?)<\/script>/);
if (!scriptMatch) {
  throw new Error('Missing inline <script> block in generated HTML');
}
new Function(scriptMatch[1]);

const audit = auditHtmlBundle(finalHtml, {
  requireKitTokens: true,
  requireContainerQueries: true,
  requireThemeRules: true,
});
if (!audit.ok) {
  throw new Error(`Built app.html failed static audit:\n${JSON.stringify(audit.issues, null, 2)}`);
}

fs.mkdirSync(path.dirname(outHtmlPath), { recursive: true });
fs.writeFileSync(outHtmlPath, finalHtml, 'utf8');

const kb = (audit.byteSize / 1024).toFixed(1);
console.log(
  `Built and verified ${outHtmlPath} (${kb} KB, ${audit.byteSize} bytes, ${audit.issues.length} audit issues)`,
);
