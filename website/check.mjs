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
    if (url.origin === 'https://github.com') {
      const source = url.pathname.match(/^\/sarchlab\/mgpusim\/(?:blob|tree)\/main\/(.+)$/);
      if (source) {
        assert.ok(existsSync(join('..', decodeURIComponent(source[1]))), file + ' missing source: ' + ref);
      }
    }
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
// CI checks these installation commands against the examples it runs.
const installation = readFileSync('../docs/site/getting-started/installation.md', 'utf8');
const commands = installation.match(/^go run .+$/gm);
assert.equal(commands?.length, 2);
for (const command of commands) {
  assert.ok(html('index.html').includes('<code>' + command + '</code>'), 'Homepage missing command: ' + command);
}
const instinct = html('amd/instinct/index.html');
for (const [attribute, count] of [['data-die', 8], ['data-core', 2], ['data-view', 3]]) {
  assert.equal(instinct.split(' ' + attribute + '=').length - 1, count, attribute);
}
for (const part of ['Host mover', 'RDMA engine', 'Data mover', 'Atomic directory', 'GPU MMU',
  'L2 TLB', 'L2 directory', 'Store link', 'Store input', 'MALL interfaces', 'Wavefront dispatcher',
  'Issue arbiter', 'Matrix core', 'LDS banks', 'Vector A ROB', 'Instruction ROB', 'Scalar ROB']) {
  assert.ok(instinct.includes(part), 'Missing Instinct component: ' + part);
}
const nvidia = html('nvidia/gpu/index.html');
for (const [attribute, count] of [['data-level', 3], ['data-bank', 20], ['data-channel', 10], ['data-cell', 114]]) {
  assert.equal(nvidia.split(' ' + attribute + '=').length - 1, count, attribute);
}
assert.equal(nvidia.split('data-open="2"').length - 1, 4, 'Expected four SMSPs per SM');
for (const part of ['GPU controller', 'Home L2', 'SM controller', 'L1 data cache', 'Shared memory',
  'Warp scheduler', 'Scoreboard', 'Tensor', 'Load / store', 'Pending replies']) {
  assert.ok(nvidia.includes(part), 'Missing NVIDIA component: ' + part);
}
// All guides must appear in the generated navigation. Redirect pages do not count.
const nav = html('getting-started/installation/index.html');
for (const file of readdirSync('../docs/site', { recursive: true })) {
  if (!/\.mdx?$/.test(file)) continue;
  const slug = file.replace(/\.mdx?$/, '');
  assert.ok(nav.includes('href="/mgpusim/' + slug + '/"'), 'Missing navigation entry for ' + slug);
  assert.ok(html(slug + '/index.html').includes('data-pagefind-body'), 'Missing searchable article ' + slug);
}
for (const file of ['index.html', 'architecture/index.html']) {
  assert.ok(html(file).includes('href="/mgpusim/#architecture"'), file + ' missing GPU choices');
}
assert.ok(!nav.includes('href="/mgpusim/architecture/"'));
for (const slug of [
  'getting-started/installation',
  'getting-started/workloads', 'getting-started/amd', 'getting-started/nvidia',
  'amd/overview', 'nvidia/overview', 'getting-started/results',
  'experiments/workgroup-scheduling', 'getting-started/accuracy',
]) {
  assert.ok(html('index.html').includes('href="/mgpusim/' + slug + '/"'), 'Homepage missing ' + slug);
}
for (const [legacy, target] of [
  ['getting-started', 'getting-started/installation'],
  ['getting-started/introduction', 'getting-started/installation'],
  ['installation', 'getting-started/installation'],
  ['workloads', 'getting-started/workloads'],
  ['workloads/overview', 'getting-started/workloads'],
  ['workgroup-scheduling', 'experiments/workgroup-scheduling'],
  ['runtime-and-driver', 'amd/runtime'],
  ...['validation', 'validation/amd', 'validation/nvidia', 'validation/methodology', 'validation/limitations']
    .map(path => [path, 'getting-started/accuracy']),
]) {
  assert.ok(html(legacy + '/index.html').includes('/mgpusim/' + target + '/'), 'Missing redirect for ' + legacy);
}
assert.ok(html('calibration/index.html').includes('sarchlab-calibration-report.netlify.app'));
assert.ok(html('404.html').includes('/mgpusim/calibration/run/'));
assert.ok(existsSync('dist/pagefind/pagefind.js'));
console.log('Checked project paths and anchors in ' + pages.length + ' HTML files.');
