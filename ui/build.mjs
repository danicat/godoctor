import esbuild from 'esbuild';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const outHtmlPath = path.resolve(__dirname, '../internal/mcpapp/dist/app.html');

const jsResult = await esbuild.build({
  entryPoints: [path.join(__dirname, 'src/app.ts')],
  bundle: true,
  minify: true,
  format: 'iife',
  target: ['es2022'],
  write: false,
});

const jsCode = jsResult.outputFiles[0].text.replace(/<\/script/gi, '<\\/script');
const cssCode = fs.readFileSync(path.join(__dirname, 'src/styles.css'), 'utf8');
const htmlTemplate = fs.readFileSync(path.join(__dirname, 'src/index.html'), 'utf8');

// Use function replacers so '$' sequences in minified JS/CSS are never expanded.
const finalHtml = htmlTemplate
  .replace('/*__INLINE_CSS__*/', () => cssCode)
  .replace('/*__INLINE_JS__*/', () => jsCode);

// Fail fast if the inlined script has any syntax error.
const scriptMatch = finalHtml.match(/<script>([\s\S]*?)<\/script>/);
if (!scriptMatch) {
  throw new Error('Missing inline <script> block in generated HTML');
}
new Function(scriptMatch[1]);

fs.mkdirSync(path.dirname(outHtmlPath), { recursive: true });
fs.writeFileSync(outHtmlPath, finalHtml, 'utf8');

const kb = (Buffer.byteLength(finalHtml, 'utf8') / 1024).toFixed(1);
console.log(`Built and syntax-verified ${outHtmlPath} (${kb} KB)`);
