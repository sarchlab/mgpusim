// CI only. Compile the Go snippets printed in the guide, in reading order.
// Use an overlay so neither build changes the developer's checkout.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, writeFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

const guide = readFileSync('docs/site/experiments/workgroup-scheduling.mdx', 'utf8');
const edits = [...guide.matchAll(/^```go\n([\s\S]*?)\n```/gm)].map(m => m[1]);
assert.equal(edits.length, 5);
const [pages, size, shape, split, mapping] = edits;
const tmp = mkdtempSync(join(tmpdir(), 'workgroups-'));
const files = {};
function edit(file, changes) {
  let src = readFileSync(file, 'utf8');
  for (const [pattern, replacement] of changes) {
    assert.equal([...src.matchAll(pattern)].length, 1, `Check ${file}: ${pattern}`);
    src = src.replace(pattern, replacement);
  }
  const path = join(tmp, file.split('/').pop());
  writeFileSync(path, src);
  files[resolve(file)] = path;
}

function run(name) {
  const overlay = join(tmp, 'overlay.json');
  writeFileSync(overlay, JSON.stringify({ Replace: files }));
  const binary = join(tmp, 'vectoradd');
  execFileSync('go', ['build', '-overlay', overlay, '-o', binary, './amd/samples/vectoradd'], { stdio:'inherit' });
  const args = [...guide.matchAll(/^go run \.\/amd\/samples\/vectoradd ([^\x60]+)/gm)]
    .map(m => m[1].replaceAll('\\\n', ' ').trim().split(/\s+/))
    .find(args => args.includes('-metric-file-name=' + name));
  assert.ok(args?.includes('-verify'));
  execFileSync(binary, args, { cwd: tmp, stdio:'inherit' });
  const sql = guide.match(/SELECT '\$run' AS policy,[\s\S]*?FROM mgpusim_metrics;/)[0];
  const row = execFileSync('sqlite3', ['-readonly', join(tmp, name + '.sqlite3'), sql.replace('$run',name)], { encoding:'utf8' });
  console.log(row.trim());
  const [, requests, time] = row.trim().split('|');
  assert.ok(Number(time) > 0 && requests);
  return Number(requests);
}

try {
  edit('amd/samples/sample/setup.go', [[/WithMI300XProfilerPass\(r\.MI300XProfilerPass\)/g, '$&\n' + pages]]);
  edit('amd/benchmarks/amdappsdk/vectoradd/vectoradd.go', [
    [/wgSizeX := uint16\(64\)/g, size], [/\[3\]uint16\{64, 1, 1\},/g, shape],
  ]);
  edit('amd/driver/driver.go', [
    [/totalCU := 0[\s\S]*?(?=first := uint64\(0\))/g, ''],
    [/end := min\(totalWG,.*/g, split],
  ]);
  const baseline = run('contiguous');
  edit('amd/kernels/gridbuilder.go', [[/b\.spawnWorkItems\(wg\)/g, mapping + '\n$&']]);
  assert.ok(baseline > 0);
  assert.equal(run('interleaved'), 0);
} finally {
  rmSync(tmp, { recursive:true, force:true });
}
