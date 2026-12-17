import { readFileSync, existsSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import assert from 'node:assert/strict';

const base = 'https://sarchlab.github.io/mgpusim/';
const html = path => readFileSync(join('dist', path), 'utf8');
const pages = readdirSync('dist', { recursive: true }).filter(p => p.endsWith('.html'));
for (const file of pages) {
  const page = html(file);
  for (const [, ref] of page.matchAll(/(?:href|src)="([^"]+)"/g)) {
    const url = new URL(ref, new URL(file, base));
    if (url.origin !== new URL(base).origin) continue;
    assert.ok(url.href.startsWith(base), file + ' outside project base: ' + ref);
    const local = decodeURIComponent(url.pathname.slice('/mgpusim/'.length));
    const target = local.endsWith('/') || !local ? local + 'index.html' : local;
    assert.ok(existsSync(join('dist', target)), file + ' missing resource: ' + ref);
    if (url.hash && target.endsWith('.html')) {
      const fragment = decodeURIComponent(url.hash.slice(1));
      assert.ok(html(target).includes('id="' + fragment + '"'), file + ' missing anchor: ' + ref);
    }
  }
}
for (const [page, next] of [
  ['index.html', 'installation'], ['index.html', 'results'],
  ['installation/index.html', 'getting-started'],
  ['getting-started/index.html', 'results'],
  ['results/index.html', 'workgroup-scheduling'],
]) {
  assert.ok(html(page).includes('/mgpusim/' + next + '/'), page + ' missing ' + next);
}
assert.ok(html('calibration/index.html').includes('sarchlab-calibration-report.netlify.app'));
assert.ok(html('404.html').includes('/mgpusim/calibration/run/'));
assert.ok(existsSync('dist/pagefind/pagefind.js'));
console.log('Checked project paths and anchors in ' + pages.length + ' HTML files.');
