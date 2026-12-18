// Run the two documented, CPU-only examples in a fresh CI checkout.
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import assert from 'node:assert/strict';

const start = readFileSync('docs/site/getting-started/installation.md', 'utf8');

function runExample(slug) {
  const guide = readFileSync('docs/site/getting-started/' + slug + '.md', 'utf8');
  const command = guide.match(/^```sh\n(go run .+)\n```/m)?.[1];
  assert.ok(command, 'Missing first command for ' + slug);
  assert.ok(start.split('\n').includes(command), 'First command differs on the installation page for ' + slug);
  return execFileSync('go', command.split(' ').slice(1), { encoding: 'utf8' });
}

runExample('amd');
const duration = execFileSync('sqlite3', ['-readonly', 'fir.sqlite3',
  "SELECT Value FROM mgpusim_metrics WHERE What = 'kernel_time' AND Location = 'GPU[1].CommandProcessor';"
], { encoding: 'utf8' });
assert.ok(Number(duration) > 0, 'Expected an AMD kernel duration');

const replay = runExample('nvidia');
assert.match(replay, /kernels:\s+1\b/);
assert.match(replay, /warps:\s+16\b/);
assert.match(replay, /instructions:\s+272\b/);
