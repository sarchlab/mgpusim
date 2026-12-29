# Release calibration

The **AMD Release Calibration** workflow runs on stable MGPUSim releases at
the commit referenced by the release tag. Run it manually for a preview; the
optional benchmark parameter limits a manual run to one benchmark.

Stable releases and manual previews use one Actions concurrency group,
`mi300x-release-calibration`, with `queue: max`. A new run waits for the
active workflow to finish. This applies across branches and tags.
Stable releases select both devices. Manual runs default to MI300X and
accept `mi355x` or `both` as the device choice. Each device has its own
task pool in [Calibration Report](https://sarchlab-calibration-report.netlify.app/?project=mgpusim).
The pools share a logical run and a matrix of up to 40 GitHub workers.
SLAIM independently pulls tasks through the same API. New runs need no
database credential or resident dispatcher.

## Deployment and scheduling

Deploy the [Calibration Report task API](https://github.com/sarchlab/calibration-report/blob/main/docs/task-pools.md)
with the `workerRunKeys` and `labHandoff` capabilities before enabling the
workflow. As a maintainer of the `mgpusim` project, open **Admin → API tokens**.
Create three distinct credentials.

| Scope | Destination | Purpose |
| --- | --- | --- |
| `ci` | GitHub Actions secret `CALIBRATION_REPORT_CI_TOKEN` | Publish runs and read progress |
| `worker` | GitHub Actions secret `CALIBRATION_REPORT_WORKER_TOKEN` | Claim, renew and report general work |
| `slaim` | SLAIM **Account → Task sources → Add source** | Pull general and lab-only work |

Enter `https://sarchlab-calibration-report.netlify.app/api/tasks` as the
SLAIM source and verify its connection. Use a dedicated SLAIM account
authorized to run trusted project commands. Keep all three credentials
out of job inputs and command environments. Grant access only to trusted
maintainers, branches and release workflows. A CI token authorizes work on
the lab machines. Revoke and replace tokens when their custodians change.

The plan job checks worker access in a separate step, then checks CI access
before uploading any tasks. Both checks verify the project and required
capabilities. Each device gets its own draft. The planner submits up to
1,000 configurations per request, keeping all launches for a configuration
together. It publishes a draft only once the service has all tasks.
If planning fails on one device the other can continue. Rerun the same
workflow at the same revision with unchanged inputs to retry an interrupted
upload. A different task definition requires a new run key.

Each task requests one CPU core, 8,192 MB memory and 8,192 MB disk by
default. The planner accepts `--memory-mb`, `--disk-mb` and repeatable
`--sample-memory SAMPLE=MB` overrides. SLAIM machines need native Linux
or macOS, ARM64 or x86-64, Python 3.11.4 or later, a Go toolchain compatible
with `go.mod`, bash, tar, curl, git, c++filt and sha256sum or shasum.
Allow Python venv and pip for Tier 5. On Python 3.11–3.13, install
`zstandard==0.23.0` for hipBLASLt. Python 3.14 includes zstd. The
worker verifies the pinned source before executing a configuration.
The report service accepts one ordered `result.json` per attempt. Reference
values and launch identities come from the submitted point definitions.

Each round uses one six-hour matrix with up to 40 jobs across both devices.
Stable releases allow eight rounds. Manual previews accept 1–8. The gate
uses the number of unclaimed general tasks to size the next matrix. A zero
count skips subsequent rounds. GitHub workers restrict claims to the
planned run keys. The service weights eligible pools by remaining general
configurations. Either device can use all 40 slots. A hosted timeout
hands the task to SLAIM without charging a failed attempt.

### Progress and recovery

Use **Admin → Task pools** for leases, attempts, retries and worker
statistics. Each configuration allows three attempts. A lost attempt
becomes eligible for recovery when a subsequent claim finds its lease
expired. Pausing the pool stops new claims and lets leased work finish.
Retry failed tasks from the report site. **Cancel** on the report site
invalidates outstanding attempts. Cancelling GitHub Actions alone leaves
published work available to SLAIM.

The final Actions job reports each device's status. A partial plan,
unavailable summary or failed or cancelled work fails the workflow.
A successful workflow can still have queued or active SLAIM tasks. Check
the pool for completion. Running pools may appear idle in the public
report after 24 hours without writes.

### Existing SQL pools

Keep existing jobs on their original commit with their original
credentials, dispatcher and journal. Resume an interrupted SQL run from
that checkout. Never submit a second plan for its key or point the API
workers at a legacy pool.

<details>
<summary>Historical SQL pool and dispatcher instructions</summary>

Each device in the legacy workflow has its own pool, deadline and finalization. Both share a worker matrix and a logical
run (tag or preview ID) in the mgpusim project. A lab worker
uses the physical run key to load the right manifest and architecture.
The historical schema name `mi300x` remains unchanged. No additional
queue schema is needed. The report requires the device-aware writer from
migrations 0007 and 0008. Before planning MI300X runs, apply the
calibration-report migrations through `20261225144500_display_level.sql`
to support division by X, chart levels and split numeric axes.

### Deployment and scheduling

Before enabling this workflow, the calibration-report database owner must apply
[`pool.sql`](pool.sql) once after calibration-report migration 0008. It creates
the `mi300x` schema and grants the existing trusted `cr_ingest` role read,
insert and update access only to the new queue tables. Report access still
uses the existing ingest functions. Use the same `CALIBRATION_REPORT_DSN`
secret. The workflow never performs DDL. Deleting a report cascades to its
queue and runtime history. To retire this feature, switch the workflow back
before removing the queue schema, after all workers have stopped.

For each device the plan opens the report, declares its total hardware
dispatch count and inserts one task per configuration in one PostgreSQL
transaction. If planning one device fails, the other runs to completion
and the workflow reports the failure at finalization. To retry a partial
plan, rerun all jobs of the same dual-device workflow with the same
revision, ordered manifest and round count. A completed, closed device
with every configuration accounted for contributes zero slots. Failed or
incomplete closed pools and single-device restarts remain rejected.

The manual `rounds` input accepts 1–8 (8 by default, 4 for a 24-hour cap). Stable
releases use eight rounds. The hosted deadline is six hours per round
from planning, including scheduling delays. A late runner shares that
deadline. Cleanup and reporting may extend beyond it.

Each round starts one matrix of up to 40 standard Linux runners across
both devices, capped by the combined eligible series count. Only slot
numbers travel through the Actions matrix. Lab and SLAIM workers run
outside this cap. A gate releases expired claims and sums the ready
counts for the next round. Empty matrices skip all remaining rounds.

Every hosted runner can claim from either device. Before each claim it
draws a device at random, weighted by the remaining hosted configuration
counts. For example, 49,069 MI300X and 3,056 MI355X configurations give
MI355X about 5.9% of first choices. The actual split varies. Counts include
successors waiting for earlier positions. They exclude live leases, finished
or exhausted work, lab-only tasks and work outside the runner's budget,
sample eligibility or pool deadline. Closed pools have zero weight.

If the selected pool has no lockable, ready configuration, the runner
immediately tries the other. Either device can use all 40 slots. A worker
exits when neither device has eligible work. A claim retry reuses its
original device and token so an ambiguous commit cannot trigger another
draw.

`pool_plan.py` uses one source series and its ascending x order, with stable
ties for case-specific fields such as layout and ops_per_iter. Old
`dedicated_job` and large-case splits apply only to the legacy local
`workflow.py` commands. Among eligible tasks the queue prefers a minimum per
benchmark, then other series minima and then increasing depth. Deferred
work gets first access to a fresh budget within its priority. Previous
successful pool runs supply mean simulator wall times for matching
benchmark, sample, arguments and x. The v5.6.5 FAST_SAMPLES list supplies
a conservative 900-second fallback. Shorter estimates precede unknown
costs. Every eighth pick per worker, staggered by slot, prefers the oldest
eligible work on the chosen device. Each worker builds a sample on demand and
caches pinned fixtures in a separate temporary directory per device.

### Ownership, timeouts and progress

Claims use row locks with SKIP LOCKED, a unique token and a fifteen-minute
lease renewed every minute. The worker runs one simulator process per
configuration, including every launch. A live token gates the transaction
that writes all points, records the result, releases the successor and
marks dominated tasks. Replays cannot write twice. A dead worker can lose
its claim up to three times per task before the series stalls and the
summary marks it exhausted. A lost heartbeat signals the worker to stop
the simulator. The lease remains a strict fence even if no new owner has
claimed the case. A longer outage than the lease can waste in-flight work.
Hosted build or fixture errors return claims for recovery and exclude the affected
sample for this device on this runner. Other samples and devices can
continue. If a device's manifest or result publication fails, the worker
serves the other device before exiting with an error. Matrix jobs tolerate
individual runner failures so the gate can size the next round. The final
queue summary determines success. Gate and finalization jobs allow 75
minutes for setup and a 30-minute database retry window per device.

The six-hour GitHub job clock starts before checkout. Five minutes are
reserved for upload and cleanup. A fresh claim with at least 340 minutes
remaining after that reservation preserves at least 320 minutes for the
simulation. If setup alone runs out of time on a short tail, return the
configuration for fresh setup. Setup errors never imply simulation timeout.

After **one** hosted simulator timeout, even on a short tail, discard the
partial result and route the same configuration to the lab only. It does
not consume a crash attempt or advance the series. Lab workers prefer these
tasks and can also claim ordinary work. Only a lab simulation timeout
reports a failed case, discards the prefix and prunes unstarted work.
Within a series this
covers strictly larger scaling values with other parameters fixed. For
benchmarks listed in `pool_plan.MORE_AXES`, the scaling axis and explicitly
named work dimensions may grow together across series. Each must be at
least as large and one strictly larger. For example, instruction_cost uses
iterations, ops_per_iter and num_blocks. Instruction, dependency and
threads_per_block must match. Strides and cache policies stay fixed. This
is a workload heuristic, not a runtime guarantee. Leased, previously
attempted and completed cases remain untouched. A pruned task has no
simulation. Its report upload uses `unsupported` with ↷ and a reason
identifying the timeout source. Pending skip uploads, unmeasured queued
cases and exhausted claims are counted separately in the Actions summary.

The last hosted job summarizes the pool. The gate only reclaims expired
leases. A hosted setup error explicitly releases its own claim and consumes
one attempt. If every pending series has a live lease or needs lab time,
the next matrix may be empty. A lab worker can pick up expired work later.
If any configurations are ready or leased, the pool stays
open beyond the GitHub deadline. Lab workers can continue to claim and
upload without a GitHub runner. An idle report can appear finished after
24 hours without writes and resume when new results arrive. The last
summary on a drained queue closes it. If only exhausted tasks and blocked
successors remain, the summary closes the pool as failed. Hosted CI fails
on exhaustion but may succeed while lab work is pending. Check the summary
for outstanding counts.

### Linux lab worker

For a database already using the previous pool schema, apply
[`pool_lab.sql`](pool_lab.sql) as the database owner **before upgrading
workers or releasing**. This additive migration can run twice. Fresh
installations only need `pool.sql`. Do not mix old and new worker code
within a run. Older workflows do not honor lab leases or timeout routing.

Start one worker per Linux machine under a trusted account. Use a clean,
dedicated checkout at the exact SHA recorded in the pool. Keep that checkout
fixed until the worker exits. Use a virtual environment outside the checkout
with Python 3.12, `psycopg[binary]==3.2.13` and `zstandard==0.23.0`, Go from go.mod, and the
fixture tools used in Actions (including bash, tar, curl and git). Set
`CALIBRATION_REPORT_DSN` privately in the environment. Do not pass it on the
command line. Start in the repository root after the plan has been created.

```bash
systemd-run --user --scope --unit=mgpusim-lab --property=Delegate=yes \
  python gpu_perf_scripts/calibration/release/pool.py lab-worker \
  --run-key "$RUN_KEY" --max-concurrency 6 --timeout-hours 24 \
  --memory-high-gib 18 --memory-max-gib 20 --memory-swap-max-gib 2 \
  --memory-reserve-gib 3 --poll-seconds 2
```

All values shown are defaults except concurrency (default 1) and the run
key (required via flag or `RUN_KEY`). Each slot has its own build and
fixture cache. Set `TMPDIR` to a writable disk-backed scratch directory
with space for all slots, especially for Tier 5 weights. A tmpfs-backed
`/tmp` may charge these files against the memory budget.

All slots share one cgroup v2 budget covering builds,
fixture commands and simulations. The controller and its heartbeat threads
live in a separate sibling cgroup. A slot OOM during simulation records a
failure without pruning. An OOM during a build or fixture setup counts as
an infrastructure error, consumes an attempt and drains that host.
A scope without delegated memory control fails
before claiming. Only on unsupported hosts, explicitly passing
`--allow-unprotected` bypasses cgroup setup and removes this hard limit.

Preinstall zstandard in the active environment for hipBLASLt. Lab slots do
not run concurrent pip installs into the worker environment. The worker
runs at normal priority. Every poll can start one more slot if
host available memory exceeds the reserve, aggregate usage is below the
soft limit and one-minute load is below the CPU affinity count. No-claim
polls back off exponentially to 120 seconds (or the configured interval
if larger). Every configuration has a separate wall budget including
setup. Keep the timeout consistent across lab machines. Slow setup or
memory throttling reduces simulation time and a lab simulation timeout
prunes larger cases for the entire pool, including other workers.

For a graceful drain use the printed `kill -TERM <controller-pid>` command.
The controller stops admissions and waits for active slots. Child commands
start in separate sessions to protect them from terminal Ctrl-C. Stopping
the entire scope also signals children. If the controller survives to see
a child interrupted by SIGINT, SIGTERM, SIGHUP or non-OOM SIGKILL, it
stops admissions and refunds that claim without publishing a result. If
the controller is killed first, lease expiry handles recovery.
A lab setup or infrastructure error consumes one attempt, stops admissions
before releasing that claim, drains other slots and exits nonzero. Correct
the host issue before restarting. Lease loss alone stops only that case.
Keep the session open or use a persistent service. Tune concurrency and
memory budgets per machine, allowing space for the OS and other users.

The PR workflow `mi300x_pool_test.yml` runs the release tests on a disposable
PostgreSQL 17 service with pinned upstream migrations. It includes an
offline two-round AITER fixture failure and recovery, a local Tier 5 sparse
checkout and cache, and checks on the eight-round workflow structure.
This does not exercise the hosted release chain or real model downloads.
Smoke-test a small preview before publishing the first pooled release.
Fixture preparation receives no DSN in its child environment. The pinned
helper and packages still run as the worker account, so review pin changes
as trusted code. Keep the legacy local scheduler for rollback through
the first successful pooled release.

For local testing use a disposable PostgreSQL database with the migrations
pinned in `mi300x_pool_test.yml` and `pool.sql`, set `CALIBRATION_REPORT_TEST_DSN` (ingest) and
`CALIBRATION_REPORT_TEST_ADMIN_DSN` (owner), install psycopg and PyYAML
as in the PR workflow, and run `python -m unittest discover` here. Database tests write
only to the configured test database.

The workflow keeps no artifacts. For a case that is not complete, the job log
shows the series ID, scaling value, status, full reason and the end of the
simulator output.

### Dispatch through SLAIM

Run one dispatcher per device pool after the Actions plan opens the run.
Use the physical run key printed by the plan, such as
`mgpusim-mi300x-v5.8.0`. Hosted and direct lab workers can keep using the
same pool. Do not also start a direct worker on a SLAIM-managed node.

Start at the root of a clean MGPUSim checkout with Python 3.12 or newer,
psycopg 3, Git and `c++filt`. Supply the ingest role's
`CALIBRATION_REPORT_DSN` and a personal `SLAIM_TOKEN` only to the dispatcher.
The [SLAIM head](https://slaim.huscarl.space/llms.txt) chooses the machines.
Use only trusted nodes. Job inputs, commands and environment settings may
be visible to other SLAIM users.

One SLAIM job per device pool serves native Linux and macOS workers on
both arm64 and x86_64. The dispatcher sets no OS or architecture constraint.
Use `--label NAME` to restrict placement to trusted, compatible workers
when needed. Windows is unsupported.

For prebuilt delivery, install Go on the controller and point
`--simulation-root` to a clean checkout of the exact pool revision. A newer
dispatcher can run an older release only when the hardware references match
in both trees. Keep existing MI300X pools on their matching dispatcher.
The MI300X dispatcher checks both references, the wave manifest and image
archive, gfx942 archive pins, hipBLASLt extractor and solutions, AITER kernel
catalogs, Tier 5 reference, and the pinned sample's `-mi300x-xcd-skew`
flag before claiming work. MI355X skips these MI300X-specific checks.

New jobs require [SLAIM's input delivery](https://github.com/syifan/slaim/pull/38).
The dispatcher creates a held, open job and uploads `source.tar.gz` before
starting it. For prebuilt jobs it also uploads the four runtime archives.
The job's `inputs` give every task the shared archive and, in prebuilt
mode, `runtime-{os}_{arch}.tar` as `runtime.tar`. For each prebuilt sample
the controller builds and uploads the executable once per target (Go
`linux` or `darwin`, `arm64` or `amd64`) before adding its first batch.
Each prebuilt task adds `<sample>-{os}_{arch}.gz` as `sample.gz`. SLAIM substitutes the
worker's OS and architecture, caches the files by content and gives each
task its own copies before the command starts.

```bash
python gpu_perf_scripts/calibration/release/pool.py slaim-worker \
  --run-key "$RUN_KEY" --simulation-root "$RELEASE_CHECKOUT" \
  --prebuilt-runtime "$ARM64_RUNTIME_TAR" "$X86_64_RUNTIME_TAR" \
  --macos-runtime "$MACOS_ARM64_TAR" "$MACOS_X86_64_TAR" \
  --upload-url "https://$PRIVATE_IP:18746" \
  --upload-cert "$CERT_PEM" --upload-key "$KEY_PEM" \
  --batch-seconds 600 --batch-size 512 --timeout-hours 24 \
  --queue-depth 64 --max-in-flight 4096 --poll-seconds 30 \
  --cores 1 --memory-mb 8192 --disk-mb 4096 --state-dir "$STATE_DIR"
```

- Prebuilt jobs require all four runtime archives even if only one platform
  is online. Pass the two Linux archives to `--prebuilt-runtime` and the two
  macOS archives to `--macos-runtime`. The dispatcher checks the set before
  contacting the pool or creating a job.
- Use distinct, trusted, redistributable runtime tar archives in
  **arm64, x86_64** order for each OS. Each needs `python.tar.gz` (a
  relocatable Python containing `python/bin/python3`) and matching
  unpackable `wheels/*.whl` for psycopg, psycopg-binary, typing-extensions,
  PyYAML and zstandard. Match the OS, ABI and architecture of each archive
  yourself. The dispatcher checks the files are present and distinct. Each
  task checks SHA-256 for all staged files before extraction and removes
  its copies on exit. Nodes need a shell, Bash, tar, gzip, `sha256sum`
  or `shasum`, mktemp and disk for the runtime and fixtures. Tier 5
  uses Git, venv and pip. Allow the pinned fixture downloads and provide
  curl for fixtures that use it.
- Bind to a private IPv4 address reachable by the workers. Use a dedicated
  self-signed certificate with that IP in its subject alternative names
  and keep its private key on the controller. For example, set
  `umask 077` and run
  `openssl req -x509 -newkey rsa:2048 -nodes -days 8 -subj /CN=mgpusim -addext "subjectAltName=IP:$PRIVATE_IP" -keyout "$KEY_PEM" -out "$CERT_PEM"`.
  Keep the certificate valid through the run and restrict inbound connections
  to the trusted cluster.
- Each worker posts its entire result to the private HTTPS listener. The
  dispatcher accepts only SLAIM's injected `slaim_job_` bearer and checks it
  against a one-byte input for its own job. This requires the head to deny
  job B's bearer access to job A's inputs. Personal tokens may read those
  files but are rejected by the listener. All nodes in one job share this
  trust. Each batch has a distinct public ID and an ordered list of
  configurations.
  Retrying an identical upload is safe. The worker removes the job token
  before invoking fixture helpers or the simulator. Database leases, database
  credentials and the personal SLAIM token stay on the controller.
- For nodes with Go and the lab Python dependencies installed, omit
  `--prebuilt-runtime`, `--macos-runtime` and `--simulation-root` to build
  from a Git archive of the checked-out pool revision on each node.
  Omit all three `--upload-*` options for file collection only.

**Migration.** Leave running pools and dispatchers in place. Resume older
jobs with the original dispatcher and arguments. Use that dispatcher on
older heads without `inputs` support too. The upload paths, commands and
batch contents changed. The new dispatcher refuses earlier journals
(including `linux-macos-v2`) before contacting the job or pool and leaves
them intact. For new jobs remove `--include-macos` and supply both pairs
of runtime archives for prebuilt delivery. Source delivery needs neither pair.
Never delete a live journal to bypass a mismatch or start a second
dispatcher for the same pool.

#### Capacity and recovery

- The dispatcher estimates capacity across all four platforms. SLAIM
  controls placement and can assign tasks outside that estimate. Both
  source and prebuilt tasks require `SLAIM_ARCH` to be `arm64` or `x86_64`
  and `SLAIM_OS` to be `linux` or `macos`. Update older agents that omit
  `SLAIM_OS` before using them. In source mode the worker shell rejects
  unsupported platforms before unpacking the archive.
- SLAIM counts a transfer as running and requeues transient failures.
  If a required upload is missing, SLAIM reports a failed task with no
  exit code. The dispatcher collects other available results from that poll,
  stops its job and refunds outstanding leases. No simulation attempt is
  charged for the missing file.
- If a worker reports an architecture other than `arm64` or `x86_64`,
  SLAIM cannot find a matching prebuilt runtime or executable. Assigning
  a prebuilt task to that worker triggers the same missing-input stop
  before the shell starts. Check the reported upload path and eligible
  workers before restarting. For an architecture mismatch, start a new
  job for the pool with `--label NAME` using an existing label shared
  only by compatible workers.
- On two-level heads, `--queue-depth` sets the target number of globally
  `queued` tasks for this job (default 16). Once the policy agent assigns
  a task to a machine's `pending` queue, it frees a place in that reserve.
  For example, with a target of 64 and 60 globally queued, the dispatcher
  can add four tasks even if many large jobs are waiting on individual
  machines. Free slots help spread short batches without changing the target.
- `--max-in-flight` caps leased **configurations** (default 128), including
  those queued, assigned, running or awaiting collection. Allow room for
  the global reserve and the batches already on machines. With placement
  enabled but no eligible machines, the dispatcher returns waiting work
  and lets running work finish.
- When `/api/agent/status` reports `enabled: false`, the dispatcher pauses
  new claims, keeps outstanding leases alive and collects completed results.
  It resumes on the next poll after the agent returns. A 404 indicates a
  legacy head with direct scheduling. There the dispatcher targets free
  slots plus `--queue-depth`, counting all waiting tasks toward that total.
  Check `sessionId` and `awaitingReply` in the dispatcher log for a waiting
  job. Open its session on SLAIM to read any question. A failing but enabled
  agent may delay placement.
- Set `--slaim-url` or `SLAIM_URL` to change the head. The default priority
  is omitted for compatibility. Use `--priority` from -100 to 100 only on
  heads supporting that field. Repeat `--sample-memory SAMPLE=MB` for
  sample-specific scheduling estimates. These are requests, not hard limits.
  Poll every 30–300 seconds. Only loopback test heads allow faster polling.
- Each task runs ready configurations of one sample sequentially in separate
  directories. The dispatcher sums historical estimates up to 600 seconds
  by default. Long and unknown configurations run alone. A short final batch
  can split across idle slots. The worker stops between cases at the target
  and returns unstarted work without charging a retry. Each simulation gets
  its own 24-hour limit by default. Setup has a separate one-hour limit.
  Only a full simulation timeout triggers pruning.
- The worker checkpoints complete cases in `result.json` after each
  simulation. If the upload fails, the dispatcher retrieves that file
  through SLAIM. It retries unreachable nodes for up to 15 minutes.
  A failed task can still publish its valid prefix. A crash or malformed
  result charges only the first incomplete configuration. Cancellation
  returns the remaining work without a charge.
- Collectors (six by default, set with `--collectors`) validate results,
  pair dispatches with the hardware reference and publish up to 64
  configurations or 500 launch points per transaction. A single large
  configuration stays atomic. Refilling continues during collection.
- The dispatcher renews leases every minute. During a temporary database
  outage it retries heartbeats and polls without cancelling the SLAIM job.
  On recovery it checks ownership before using results. Leases expire after
  15 minutes without renewal. If an unacknowledged batch loses a lease, the
  dispatcher cancels the job to avoid replaying work owned by another worker.
- After an interruption restart with the original dispatcher and arguments.
  Keep the label, simulator revision, delivery mode, runtime archive contents
  and `--state-dir` (default `~/.local/state/mgpusim`) unchanged. Keep this
  directory private. The journal records the job, indices, lease tokens and
  uploaded digests. Retried appends use the same batch ID.
  Restart promptly after an unclean shutdown. Expired owners cannot publish.
- If the original controller or archives are unavailable, first confirm
  that the old dispatcher has stopped. Match the journal's SLAIM endpoint
  and job ID to the pool's run key. Cancel that job only if stranded.
  Verify the job and all its tasks have reached terminal states and wait
  for its database leases to expire. Only then move the stale journal to
  a private, access-restricted directory before starting a replacement
  dispatcher. Never move or remove a live journal.
- SIGINT, SIGTERM or SIGHUP cancels outstanding work and returns unfinished claims
  without charging a retry. Closing the database pool also cancels outstanding
  tasks. Closing only the SLAIM job stops new submissions and lets existing
  tasks finish. When the pool drains normally the controller closes the job.

</details>

### Benchmark names

The release planner and new reports use the public sample names below. While
loading historical captures, the planner translates their benchmark and sample
IDs. Case IDs, series order, dispatch symbols and hardware timings are preserved.

| Capture ID | Sample and report ID |
|---|---|
| `strided_access` | `strided_read` |
| `strided_store` | `strided_write` |
| `cache_latency` | `pointer_chasing_scalar` |
| `cache_latency_vector` | `pointer_chasing_vector` |
| `vmem_group` | `grouped_memory_access` |

## Live results

Results are at
`https://sarchlab-calibration-report.netlify.app/?run=<run key>`; the `plan`
job links the run from its summary. A release uses the run key
`mgpusim-<device>-<tag>` and a manual run uses
`mgpusim-<device>-preview-<workflow run ID>`. A run key must match
`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,199}$`, so a release tag containing other
characters fails the `plan` job.

## Reference data

Each MI355X run uses [the MI355X reference](../mi355x/README.md) and
`-arch=cdna4 -gpu=mi355x`. The hardware value under `mi355x` is the raw
per-dispatch median in ns. Interpolated clock estimates are for diagnostics
only. All 3,056 configurations are scheduled, subject to the normal worker
timeouts, verification and pruning rules. Select `both` and `empty_kernel`
for a small cross-device preview. Only matching workloads contribute to
the cross-device chart.

### MI300X hardware-clock baseline

Release runs and manual previews select the same `wave-clock` sources.
For each launch position, the hardware reference is the median of five
independent processes. Each measures the latest wave end minus the earliest
wave start, in 10 ns ticks converted to nanoseconds. This measures work
between the instrumented instructions. The historical profiler measured
dispatch intervals, so changes across this boundary also reflect the timer.

| Report group | Benchmarks | Series | Configurations | Scored launches |
|---|---:|---:|---:|---:|
| Micro | 40 | 10,012 | 41,874 | 81,857 |
| Full, including libraries, DSL and inference | 62 | 543 | 7,195 | 868,716 |
| Total | 102 | 10,555 | 49,069 | 950,573 |

The sealed selection takes 38,866 configurations from GPU Benchmarks
`34b0d697`, 6,021 independent-process replacements and additions from
`804e0348`, and 4,182 fixed-stream cases from `12ef9d6a`. The reference
records the exact collector revisions and SHA-256 of the selection.
The 363 primers are replayed and checked before scoring. For each of the
112 L2 placement probes, `replay_rep` identifies the round contributing the
median and `-slot` uses its actual allocation. For 16 SpGEMM numeric cases
the capture includes a preceding runtime `__amd_rocclr_copyBuffer`.
`runtime_prefix` preserves its identity and time separately. Replay and
scoring cover the numeric operator only. A device copy that is itself the
benchmark, as in `memory_bandwidth`, is replayed and scored.

Workers resolve a dispatch sequence from `mi300x-wave-manifests.json.gz`.
The SLAIM source bundle carries the shared replay materials once per
machine. An ordinary case passes an integer manifest key, independent of
launch count. The two fixed-stream Empty Kernel images travel with those
cases. Input files are identical on both worker paths.
`mi300x-wave-images.zip` contains per-image differences against existing
sample objects or the pinned inputs fetched by `pool_fixture.sh`. Each
worker materializes only the selected case. Third-party libraries, weights
and per-process traces remain external. The original copy kernel source
and its AMD MIT notice are in
[the native port](../../../amd/benchmarks/microbench/memorybandwidth/native/memory_bandwidth.cl).

For 44 Tier 1 and 2 inputs and 14 rocFFT inputs, the measured ELF differs
from the earlier sample build. [Source bindings](mi300x-wave-bindings.csv)
identify both SHA-256 values. The worker checks the pinned input, restores
and hashes the measured source, then reconstructs and hashes the exact
instrumented object. Only a calibration-tagged MI300X run with the clock
option uses the case-local bindings. The hook checks the loaded source,
symbols, launch order and ABI against the measurement. The 72-byte AITER
TopK entry receives only the declared explicit arguments. A mismatch or
missing input fails the case. The calibration never substitutes a prior
timing or an approximate kernel.

To rebuild from the sealed private capture, extract the original, isolated,
streams and manifests directories together. Supply a private ZIP with
uncompressed source ELFs as members named by lowercase SHA-256. Include
the original gfx942 benchmark objects extracted from the capture, the
pinned and measured rocFFT inputs, and the Tier 3–5 inputs from the same
fixture catalogs as the workers. The importer uses Python 3.12 and bsdtar.
It verifies the pinned selection and each selected archive, checks the
five-process seals and imports the verified per-position medians from
`verified.jsonl.gz`. For fixed streams it recomputes medians from all five
spans. It round-trips each image before publication. Keep these inputs
outside the checkout.

The batch numbers in `build_wave_reference.py` belong to this sealed
selection. The importer reads setup traces for Sequential Memory Scan
(99), Instruction Startup (103), vector and scalar pointer chasing (104
and 105), and H2D Overwrite (108). Both pointer chases have one untimed
primer per configuration. Batch 107 supplies L2 placement slots and batch
298 supplies the rocSPARSE runtime prefix records. Recheck these mappings
when preparing a new capture.

```sh
cd gpu_perf_scripts/calibration/release
python3 build_wave_reference.py "$CAPTURE" "$SOURCES_ZIP"
python3 -m unittest test_wave_reference
```

### MI300X fixed-stream Empty Kernel

`mi300x-empty-streams.json.gz` replaces all prior MI300X Empty Kernel
configurations, including the direct AQL probes. For a standalone
[GPU Benchmarks fixed-stream capture](https://github.com/sarchlab/gpu_benchmarks/pull/270),
the supplement can also be built separately.
Keep the raw per-process dispatch and queue logs, metadata, lineage, scope
checks and matching instrumented objects.

```sh
cd gpu_perf_scripts/calibration/release
python3 build_empty_streams_reference.py "$CAPTURE" mi300x-empty-streams.json.gz \
    --objects "$OBJECTS"
```

The capture root contains `single/` from standalone Empty Kernel
`collect-dispatches`, `relaunch/` and `sequences/` from the three-launch
collector with both synchronization modes. Supply the shared wave-clock
objects directory. Each case runs five fresh processes with Vector Add
warmup disabled. The builder checks queue creation order and launch identity,
then recomputes medians from the raw clock spans at each launch position.
The `collectors` field records the single-launch benchmark revision and the
host executable SHA-256 for each of the two three-launch captures.
For isolated checks only, `--pilot` accepts a paired subset and permits
`cases.json` in place of the relaunch metadata and scope checks. Pilot files
omit collector hashes where this metadata was unavailable. Read this
with `workflow.read_reference([path], allow_pilot=True)`. Release and preview
reject pilot files.

The full grid has 374 single-launch, 544 repeated and 3,264 named-sequence
cases (4,182 configurations, 11,798 launch positions). The horizontal axis is
`num_blocks`. At fixed block size, `stream_index` selects independent curves
for the second and fourth queues among eight created before the first kernel.
The index identifies queue creation order. It does not identify a particular
CU or guarantee a latency. The repeated cases retain synchronization after
each launch or only at the end. Named sequences also retain AAA, ABA or BAA
and the agent or system fence scope.

The [wave-clock replay](../../../docs/amd-wave-clock.md) records the latest
end clock minus the earliest start clock in each dispatch, in nanoseconds.
Hosted and SLAIM workers build the sample with `-tags=calibration`,
including prebuilt binaries for Linux and macOS on ARM64 and x86_64.
The worker unpacks the instrumented ELF and launch manifest for the
selected case. The calibration hook verifies the source and replay hashes.
After successful verification the worker reads `mgpusim$kernel_wave_spans`
in `timing.sqlite3` by `LaunchID`. It checks the launch count, symbols,
target, hashes, layout and segment sizes, then verifies that each duration
equals the tick difference times 10 ns. A missing or mismatched span fails
the case. Historical references retain dispatch timing.

All MI300X release and preview workers enable `-mi300x-xcd-skew`.
Ordinary samples leave the option off by default. MI355X keeps its
existing settings. A standalone replay uses, for example, `-stream-index=4 -num-blocks=64
-block-size=128 -mi300x-xcd-skew` in addition to the wave-clock flags.
Omit `-stream-index` or set it to zero for the legacy queue.

### Historical MI300X v1.4

Use `reference_paths("v1.4")` to read the archived
[profiler reference](mi300x-v1.4.json.gz) followed by the
[dispatch variants supplement](mi300x-dispatch-variants.json.gz).
Their order and recorded timings are unchanged.

The December 23–24, 2026 campaign used [GPU Benchmarks v1.4](https://github.com/sarchlab/gpu_benchmarks/commit/8653f894e3dec217005003f86076e9c98d885fb4)
on an MI300X VF with ROCm 10.2.0. Both GFX clock limits were set to 1680 MHz.
These settings do not measure the frequency of individual dispatches.
All configurations ran seven times with the extra vector-add warmer disabled,
including both shared and private strided writes. Benchmark-specific primers
remain part of replay. The hardware value is the median duration in nanoseconds
at each measured dispatch position. Summing these medians excludes gaps.
The reference retains the measured values even for large changes from v1.2.

Of 47,436 planned configurations, 480 plotting aliases refer to the same
physical experiments. The primary capture contributes 46,956 distinct cases
across 101 benchmarks and 10,299 series. The pool schedules each case once,
alongside 28 additional [dispatch variants](#dispatch-variants) cases.

| Group | Benchmarks | Series | Configurations | Dispatch points |
|---|---:|---:|---:|---:|
| Micro | 40 | 9,763 | 39,789 | 75,976 |
| Full | 62 | 543 | 7,195 | 868,716 |
| Total | 102 | 10,306 | 46,984 | 944,692 |

The primary capture reuses the selected v1.2 simulator arguments and launch signatures.
The global strided read now uses the symbol `strided_access` in place of
`byte_load_coalescing`. The first `instruction_startup/same_pc` dispatch
conditions the target. For `l2_index_placement`, each case replays the slot
of its own median-duration repetition. Tier 5 still pins the plans, weights
revision and archive digest from `mi300x-tier5.json.gz`. Preparation checks
the ordered cases, arguments, kernel symbols and launch dimensions against
that catalog independently of the new durations and warmup settings.

The primary campaign manifest has SHA-256
`175950f9a0fd8bf28ed6fb91491407b586c9d7e6d48bd8dcdb50f71a5392aa80`.
The compressed primary reference has SHA-256
`6893cb1284626c12522e9e90199aa217af73cc8d76068f4754c707ede2f1a357`.
To verify both captures, replay mappings and scheduler coverage offline,
run the following from this directory.

```sh
python3 -m unittest test_v14_reference test_dispatch_variants_reference test_pool.PoolTest.test_baseline
```

### Dispatch variants

The [MI300X sample](../../../amd/samples/dispatch_variants/README.md)
adds seven Tier 1 series and 28 cases (2,500,001–2,500,028). Each series
fixes the variant, grid side (4) and block side (16) and sweeps
`launch_count` over 1, 16, 256 and 4096. The collector ran seven fresh
processes per case without a Vector Add warmup. Each launch was followed
by a HIP event wait. Both buffers passed verification in all 196 traced
processes and all 196 unprofiled controls.

The recorded device was an MI300X VF with ROCm 10.2.0, amdgpu
7.1.3.31500000 and rocprofv3 1.4.2. Minimum and maximum GFX clock
targets were 1,680 MHz on all eight domains. Eleven sparse readings ranged
from 371 to 1,324 MHz and cannot establish the frequency of any launch.

The checked-in CSV contains 214,081 target dispatches. Two uploads and
two readbacks lie outside each measured sequence. For each launch
position, the reference takes the median of the seven rocprofv3 end
minus start durations in ns. The report sums these 30,583 per-launch
points by configuration, including the first launch. HIP event times,
host times and gaps between launches do not enter the comparison. A
mismatched symbol, geometry or count invalidates the sequence.

Run `python3 build_dispatch_variants_reference.py` from this directory
with Python 3.12 to regenerate `mi300x-dispatch-variants.json.gz` from
`mi300x-dispatch-variants-dispatches.csv.gz`. The builder verifies the
plan, embedded code object and measurements against
`mi300x-dispatch-variants-provenance.json` and checks dispatch IDs,
order and timestamps in each process.

### Historical MI300X collections

The individual collection notes and rebuild commands below describe the
historical source files. Their counts, clock warmers and per-repetition
records apply to those captures. Use `reference_paths("v1.2")` for the
v1.2 release set or `reference_paths("v1.2-original")` for the original
subset. For current release coverage, see the
[MI300X hardware-clock baseline](#mi300x-hardware-clock-baseline).

`mi300x-v1.2.json.gz` is the main v1.2 reference. It holds the GPU Benchmarks v1.2
tier 1/2 collection, taken from GPU Benchmarks revision
`7f2c5552a43b16ad95b90fed88e61f0c80c5236b` with ROCm 10.2.0 (amdgpu 7.1.3) on
an AMD Developer Cloud instance that reports an "AMD Instinct MI300X VF". The
repetitions ran from November 26, 2026 22:31 UTC to November 28, 2026 01:21
UTC. The GPU core clock was capped at 1680 MHz with
`amd-smi set -L sclk max 1680`; the highest core clock sampled during any
repetition was 1691 MHz. Each configuration ran in 7 fresh processes with the
suite's vector-add warmer on, and the times are the dispatch durations that
`rocprofv3 --kernel-trace` records.

The December 5 timing refresh covers 28,290 distinct configurations on the strided
memory report. Each timestamp pair comes from the target dispatch in a counter-free
ROCm kernel trace after a vector-add on separate scratch. Each refreshed case stores
the seven durations in repetition order in `measured_ns` and their median in
`launches`. The four refreshed files record their source file hashes. The
`v1.2-original` source list reproduces the previous baseline. Buffer-mode reads,
private-layout writes and workloads outside the collection inherit their original
measurements. The refresh uses the same benchmark suite and preserves series order,
case IDs and simulator arguments.

The reference keeps the 2,861 configurations of the earlier v1.1 reference,
with the same case numbers, simulator arguments and series order: 164 series
and 455,291 median dispatch timings. Every configuration had 7 successful
repetitions with one launch sequence, so none was dropped. The other v1.2
configurations have no simulator arguments yet and are not part of it.
Transfer-only and unsupported cases are outside this comparison. The file
records the benchmark revision, collection start and end, clock cap, timer and
plan hash next to the series, and lists dropped cases (none).

Short kernels, under about 10 µs, are about 2–3 µs slower in v1.2 than in the
v1.1 collection (GPU Benchmarks `a8ca84f8`, November 2026, on another MI300X);
the cause is unknown, and v1.1 was inconsistent at those sizes. The difference
is clearest for the single-launch throughput microbenchmarks
(`fp16_throughput`, `fp32_throughput`, `fp64_throughput`, `int32_throughput`:
median +1.9 to +2.7 µs); short launches inside long launch sequences, such as
Pathfinder, Gaussian and LUD, are mostly unchanged. The device code of these
benchmarks is the same in both revisions.

Every MI300X timing sample and release calibration uses the same 1680 MHz
GPU preset, the core clock cap of the hardware collection.
The preset drives the CUs, caches and command dispatcher. DRAM has its own
1 GHz clock. The existing cycle counts for caches and dispatch now translate
to longer times than under the previous 2100 MHz preset.

### CU issue and concurrency
The v1.2 release plan includes `cu_loop` (132 configurations), `cu_grid`
(30), and `cu_vmem` (768). The grid series fix the work per group and vary
the number of workgroups from 1 to 8,192. The other series use four round
counts so that kernel time per iteration can be fitted separately for each
instruction sequence or memory-access shape. Timing uses seven independent
kernel traces per point. The original v1.2 capture disabled vector-add warmup.
The December 5 refresh enables it for every target.

To rebuild this part of the baseline from the native collection plan and
verified per-repeat kernel traces:

```sh
cd gpu_perf_scripts/calibration/release
python build_cu_issue_reference.py case-spec.json passes.jsonl mi300x-cu-issue.json.gz --revision GPU_BENCHMARKS_COMMIT
```

### Empty kernel dispatch sweep

The v1.2 release runs one series per block size at 32 threads and every multiple of 64
through 1024. Each series sweeps the same 11 grid sizes (1 through 2,097,152
workgroups). The original baseline supplies 32, 64, 256 and 1024 threads.
`mi300x-empty-kernel.json.gz` adds the other 13 sizes. Its per-case samples
are seven independent ROCprofiler dispatch durations in nanoseconds, collected
with the standard vector-add warmer and a 1680 MHz GPU clock cap.

The v1.2 release plan also includes 272 three-dispatch sequences from
`mi300x-empty-kernel-relaunch.json.gz`. It pairs every launch by ordinal,
kernel and launch shape. It covers all 17 block sizes above and the original
eight grid sizes from 1 through 262,144 workgroups. Each geometry has a host
wait after each dispatch and one wait after all three were queued. The
original single-dispatch series are unchanged.

The simulator enqueues the same zero-work gfx942 kernel on one queue in both
modes. The runner drains the queue between host phases, so each mode uses three
submission phases and end mode uses one. The archived v1.2 runs use the vector-add warmer
once per process to stabilize clocks. The fixed-frequency simulation keeps its
existing start state. Calibration pairs kernel dispatch durations. Inter-dispatch
gaps stay in the archived data.

The normalized archive contains seven independent trace samples per launch.
Where complete five-launch traces already covered a geometry and wait mode,
the archive retains their first three dispatches. The lineage file records the
original capture and launch count, trace path and SHA-256 for each repetition.

To regenerate the reference:

```sh
python3 build_empty_kernel_relaunch_reference.py \
  mi300x-empty-kernel-relaunch-dispatches.csv.gz mi300x-empty-kernel-relaunch.json.gz \
  --launch-count 3 --lineage mi300x-empty-kernel-relaunch-lineage.csv.gz \
  --source-revision GPU_BENCHMARKS_COMMIT --executable-sha256 HIP_EXECUTABLE_SHA256
```

The explicit AQL release-fence sweep adds six measured series at one workgroup
of 128 threads with three dispatches on one queue. It crosses the two wait
modes with release scopes none, agent and system. Each native packet sets
the barrier bit and system acquire. The raw-input archive includes the
submitted header and queue index in addition to the profiler timestamps.

The simulator keeps its existing kernel-start acquire path. Explicit none
skips the post-dispatch private-L2 release, while agent and system both use
the same modeled private-L2 release. Their comparison tests that proxy.
The simulator has no distinct system-scope release path. The none setting is
for store-free diagnostics, as dirty writes can remain unpublished to other
XCDs until a later release or flush. An omitted `-release-fence` keeps the
existing packet and completion behavior.

```sh
python3 build_empty_kernel_relaunch_reference.py \
  mi300x-empty-kernel-release-fence-dispatches.csv.gz mi300x-empty-kernel-release-fence.json.gz \
  --launch-count 3 --fence-sweep \
  --source-revision GPU_BENCHMARKS_COMMIT --executable-sha256 HIP_EXECUTABLE_SHA256
```

### Empty kernel entry-point sequences

The sequence reference covers eight grids, 17 block sizes, two synchronization
modes, and agent/agent and system/system HIP fence scopes. Each case launches
three times in order AAA, ABA, or BAA. A (`empty_kernel`) and B
(`empty_kernel_b`) are distinct entry symbols whose bodies are one `s_endpgm`.
The explicit AAA control uses the same executable and fence scope as ABA/BAA.
The separate historical direct-AQL and HIP relaunch references remain available.

Run the simulation sample with `-launch-sequence=AAA|ABA|BAA` and
`-fence-scope=agent|system`. The sequence sets the number of launches;
`launch_count` is only a parameter of the historical reference. MGPUSim encodes
both AQL fence fields. Its MI300X timing model currently uses the same cache
release path for agent and system scopes.

From a GPU Benchmarks checkout on the ROCm collection host:

```sh
make -C tier1/empty_kernel/hip PLATFORM=rocm
llvm-objdump --offloading tier1/empty_kernel/hip/empty_kernel
python3 scripts/collect_empty_kernel_relaunch.py --launch-sequences --output hip-sequences
```

Use the emitted `empty_kernel.0.hip-amdgcn-amd-amdhsa--gfx942` as
`amd/benchmarks/microbench/emptykernel/kernels_sequence_gfx942.hsaco` in
MGPUSim. The native runtime loads each symbol on a separate code page in
simulation, whereas A and B are 256 B apart in the HIP image. The simulation
also omits the hardware clock warmer. Code placement and the warmer can affect
this duration comparison even when the dispatch symbols and instruction bodies match.

Gzip the per-dispatch CSV, lineage CSV and
`fence-packet-check/verified.json` from the collection. The reference records
the host executable and extracted object hashes separately. A captured
unscoped Agent pass can be used only when the identical binary's separate
packet proof verifies Agent/Agent both with and without the runtime setting;
label those rows `verified_default_agent` in lineage.

```sh
python3 build_empty_kernel_relaunch_reference.py \
  mi300x-empty-kernel-sequences-dispatches.csv.gz mi300x-empty-kernel-sequences.json.gz \
  --sequence-sweep --lineage mi300x-empty-kernel-sequences-lineage.csv.gz \
  --scope-packet-check mi300x-empty-kernel-sequences-packets.json.gz \
  --source-revision "$GPU_BENCHMARKS_REVISION" \
  --executable-sha256 "$HIP_EXECUTABLE_SHA256" --code-object-sha256 "$GFX942_OBJECT_SHA256"
```

### Historical v1.2 LDS slope regression

The gfx942 CU models 32 four-byte LDS banks, with broadcasts and conflicts
computed separately inside each instruction phase. The CU reserves bank
service and SIMD-pair transport separately, so other waves can overlap
the outstanding result latency. Generic FLAT through the shared aperture
uses the DS phase schedule and transports a 64-bit lane address.
The FLAT transport and the fixed 44-cycle `cu.Spec.LDSReturnCycles` are
effective estimates from the existing dependent loop. The widest reads
and writes use different lane groups.

To check the eight single-workgroup series, build the sample and use the
release workflow's Python dependencies (no report database is needed).

```sh
go build -o /tmp/shared_mem_bandwidth ./amd/samples/shared_mem_bandwidth
python3 gpu_perf_scripts/calibration/release/check_lds_slopes.py /tmp/shared_mem_bandwidth
```

The check uses v1.2 because v1.4 omits the 128-iteration point.
It verifies each output, matches the recorded kernel and geometry,
and fits duration against 64, 128 and 256 inner iterations with a free
intercept on both sides. Each simulated slope must be within 5% of the
hardware slope. The table reports microseconds per iteration.

### Regenerating the v1.2 reference

Each reference stores exact simulator sample arguments and the median time of
each matched hardware launch across successful repetitions. Regenerate the
main reference from the collection plan and the collection directory with
Python 3.12. The collection holds `collection.json`, `collection-current.log`
and, for each successful repetition,
`dispatch/<benchmark>/<case>/<rep>/trace/measured-dispatches.csv`.

```sh
python3 gpu_perf_scripts/calibration/release/build_reference.py \
  /path/to/plan_v1.2_tier12.json /path/to/collection_v1.2 \
  gpu_perf_scripts/calibration/release/mi300x-v1.2.json.gz
```

Only plan cases with simulator `args` are used. The builder checks that the
collection ran this plan (its SHA-256) and that each case measured the
launches the plan expects. A case is dropped when it has no successful
repetition or its repetitions disagree on the launch sequence.

The report has two groups. Tier 1 belongs to Micro benchmarks. Tiers 2
through 5 belong to Full benchmarks, the headline group for accuracy
summaries. Reference files retain the original `micro`, `full`, `library`
and `dsl` kinds. The workflow maps each kind to its group when it writes
report points.
The v1.2 plan covers 65,616 configurations and 932,954 dispatch
points across 14,372 series.

| Group | Benchmarks | Series | Configurations | Dispatch points |
|---|---:|---:|---:|---:|
| Micro | 39 | 13,829 | 58,412 | 64,044 |
| Full | 62 | 543 | 7,204 | 868,910 |

Each [hipBLASLt GEMM](../../../amd/benchmarks/hipblaslt/README.md),
[rocBLAS](../../../amd/benchmarks/rocblas/README.md),
[MIOpen](../../../amd/benchmarks/miopen/README.md),
[rocFFT](../../../amd/benchmarks/rocfft/README.md),
[rocPRIM](../../../amd/benchmarks/rocprim/README.md),
[rocSPARSE](../../../amd/benchmarks/rocsparse/README.md),
[AITER RMSNorm](../../../amd/benchmarks/aiter/rmsnorm/README.md),
[other AITER workloads](../../../amd/benchmarks/aiter/README.md),
[Tier 4 DSL](../../../amd/benchmarks/tier4/README.md) and
[Tier 5 inference](../../../amd/benchmarks/tier5/README.md) sample
fetches its pinned gfx942 code objects on first use per worker.
Dispatch matching uses the complete kernel name and launch geometry. For
the report's 200-byte kernel field, names above that limit use a UTF-8
prefix of up to 134 bytes, two dots and the SHA-256 digest of the full name.

The Tier 5 reference contributes 168 TinyStories cases and 96 SmolLM2 cases
to Full, with 408,812 measured dispatches. Its 96 series vary model
size at fixed precision, batch and prompt length. CI downloads the pinned
v2 archive of plans, gfx942 objects and expected outputs. Each task prepares
only its selected inputs from upstream checkpoints using the pinned GPU
Benchmarks helper in a separate Python virtual environment. Dispatches are
paired in launch order because adjacent profiler start timestamps can be
inverted. A full timeout marks every dispatch failed and leaves simulator values null.

The main tiered collection and the original loop-kernel
collection derive the kind from each plan case (tier 1 for micro, tier 2 for
full). Specialized microbenchmark collections, including the CU issue and
loop-head layout sweeps, declare `micro` directly. Even a single-benchmark
preview declares both groups. For a Tier 1 preview, select Micro benchmarks
to see its summary.

The workflow concatenates the sources of the selected baseline in
`REFERENCES` order. Series IDs are their positions in that list.

### Atomic operations

The [atomic_operations sample](../../../amd/samples/atomic_operations/README.md)
uses the same gfx942 code object as the Tier 1 hardware runs. There are 35
single-workgroup and 112 contended series.

Collect from the GPU Benchmarks checkout on a single MI300X using the
revision recorded in the sample guide.

```sh
python3 scripts/collect_rocm.py --gpu 0 --tier 1 --benchmark atomic_operations \
  --cpu-verify on --reps 7 --output /path/to/atomic-results
```

From this directory, generate the v1.2 baseline. The builder requires
all 441 cases with seven warmed kernel traces each. Keep the original
`clocks.jsonl` next to the `collection/` directory. The builder checks each kernel
symbol and launch geometry and preserves the seven individual durations
in nanoseconds alongside their median.

```sh
python3 build_atomic_operations_reference.py mi300x-atomic-operations.json.gz \
  --collection /path/to/atomic-results/collection
```

### Wide and sustained vector memory collections

The v1.2 MI300X reference also includes two single-workgroup bandwidth
probes. `wide_memory` pairs temporal reads and writes at 1, 2, 3, 4 and 8
dwords per lane; 8 uses two native dwordx4 operations. Each round ends with a
wait. `sustained_memory` issues 32 packed dwordx4 operations per loop tile,
with periodic waits every 1, 4, 8, 16 or 32 operations. Burst 0 drains only
after the final tile. The ring spans 32 KiB per group or 32 KiB per wave.
The references use target dispatch durations from counter-free kernel traces.
`build_wide_memory_reference.py` requires seven timestamps for each of the
1,040 configurations before it can produce the release input. The 280 wide
read cases come from the earlier sweep that reused one host-initialized GPU
allocation across cases. All five load kernels have identical instruction
bytes in the paired suite. The other 760 cases use per-case allocations.

Rebuild from the two checked-in normalized dispatch tables, starting in this
directory. The SHA-256 values in the reference identify the uncompressed CSV
bytes. Each record includes its repetition, symbol, geometry parameters and
target dispatch timestamps in nanoseconds. The new collection also records
the elapsed time since the last warmup.

```sh
python3 build_wide_memory_reference.py \
  --wide-reads wide-memory/legacy-read-dispatches.csv.gz \
  --new-traces wide-memory/new-dispatches.csv.gz \
  --revision a1689589dc85e0a68adc84ab50aad5186766cc87 \
  --output mi300x-wide-memory.json.gz
```

### Cross-XCD line handoff

`xcd_line_handoff` in its default line pattern runs 512 work-groups of 64 threads per dispatch. The
producer distributes each 128-byte line across one, two, or four work-groups.
The consumer selects either the producer allocation or a second allocation with
identical contents. With `-consumer-op=read` (the default) it reads the selected
data. With `-consumer-op=read_write` it reads and increments each selected dword
in place. Both consumer modes accumulate the original values into 32,768
per-lane sums. After both dispatches, verification checks every producer word
and lane sum. Read/write verification also checks the control allocation.
Hardware uses the suite's vector-add warmer
after host initialization. The simulator follows the release workflow's
ordinary host uploads and starts the producer immediately afterward. This
difference can affect the initial cache contents.

The v1.2 release reference pairs both consumer modes at all 13 payload
sizes (512 KiB through 384 MiB). Its 12 series cover 156 cases and 312
median dispatch durations. Each median uses seven counter-free kernel-trace
repetitions. The launch CSV retains every timestamp pair and actual kernel
symbol. The six read series retain their case IDs and use the read measurements
from this paired collection. The measured and embedded files differ in the
non-loadable linker comment. Both hashes and the section comparison are documented
in [the handoff build instructions](../../../docs/gfx942-kernel-build.md#cross-xcd-line-handoff).
Rebuild the reference from this directory with:

```sh
python3 build_xcd_line_handoff_reference.py \
  mi300x-xcd-line-handoff-consumers-dispatches.csv.gz \
  mi300x-xcd-line-handoff-consumers.json.gz \
  --benchmark-revision 45ebaa0ba2392703559961e993eb8e74a5ee1686 \
  --object-sha256 a51546d177ba573b952c443de80571e3f3499b641c48df30094d4677b69d336f \
  --simulator-object ../../../amd/benchmarks/microbench/xcdlinehandoff/xcd_line_handoff.hsaco \
  --rocm-version 10.2.0 --machine 'AMD Developer Cloud MI300X, 8 XCDs' \
  --collected-at 2026-12-07
```

The original read-only collection and its 78 cases remain archived in
`mi300x-xcd-line-handoff.json.gz` and `mi300x-xcd-line-handoff-dispatches.csv.gz`.

### `strided_access` collection

The sample implements GPU Benchmarks revision
`26173dd59c1b57eb959e55240aa7392ea26c07ed`. A work-group of 1, 2, 4, 8 or
16 waves issues unprimed 4-byte loads. Every series fixes the logical byte
stride, wave count, load mode, cache policy and two swizzle settings. Its four
points vary reads per lane (1, 8, 64, 512). Stride 0 broadcasts. Larger strides
include 1, 2, 4, 16 and 512 KiB. For indexed buffers the last two use an
8192-byte descriptor stride with a record index step of 2 or 64.

The archived global baseline contains 2,800 measured MI300X VF dispatch medians
(three repetitions, 1680 MHz cap, ROCm 10.2). The recorded symbol
`byte_load_coalescing` at source revision `12fd9ed` and its replacement
`strided_access` have identical global T and NT instruction bytes, launch
geometry and argument layout. The newer host initializes all 32 data bits.
The reference records the original symbol and hashes.

The indexed buffer collection contains 11,200 medians across all four
combinations of cache and address swizzling. Each median summarizes seven
CPU-verified GPU dispatches, for 78,400 measured dispatches under the 1680 MHz
cap. The measured T and NT buffer objects match the simulator embeds
byte-for-byte. The two source CSVs preserve each minimum, median and maximum
in nanoseconds. The reference records their SHA-256 digests and those of the
raw evidence archives.

The original 700 global and 2,800 buffer series retain their IDs. The new
vector memory collection appends 6,880 four-point series. It covers byte
strides for stores, shared-wave cache-line strides from 1 through 256 lines
for reads and stores, and single-wave grouped reads and stores. Independent
byte-stride and cache-line measurements retain their own series at overlapping
strides. The grouped executable uses the GPU Benchmarks gfx942 assembly at
`59ee47ff5ffd575e1c3df8bb68b3ac6fae0cf6fa` and performs one measured dispatch.

To rebuild the reference from the original seven-repetition native summaries:

```sh
python3 build_vector_memory_reference.py strided-store-summary.csv stride-timing.csv timings.csv mi300x-vector-memory.json.gz
```

The reference records SHA-256 hashes of all three input CSVs.

The simulator supports `buffer_load_dword idxen` with zero instruction
offset and checks the record index against the descriptor bounds. Address swizzle (descriptor bit 63) selects the address
transformation. Cache swizzle (bit 62) and the NT instruction bit are carried in the code
object. The MI300X vector L1 selects a cache policy using the NT hint.

```sh
cd gpu_perf_scripts/calibration/release
python3 build_strided_access_reference.py mi300x-strided-access-global.csv mi300x-strided-access.json.gz \
  --buffer-timings mi300x-strided-access-buffer.csv \
  --buffer-archive-sha256 159a1114ff239f0b1dd3a94c63a33d1a7be0292679f4ac05855c93e92667b066
```

### Strided read and write page sweep

The v1.2 release includes 69 read series and 63 write series with
`sweep=page`. Each series times 64 and 512 operations per lane. The
264 dispatch configurations come from a separate GPU Benchmarks plan,
so the byte and cache-line grids retain their previous combinations.
The timed loop waits after each global dword load or store. The wave
pitch is `round_up(63 * lane_stride_bytes + 4, 128)`. The input or
output array starts on a 2 MiB boundary. In the multi-workgroup reads,
all groups share the input and have independent outputs. The recorded
`pages_2mib` counts distinct 2 MiB virtual regions touched by that array.
It does not identify physical page sizes or count TLB misses.

Collect with GPU Benchmarks at `95fec4636d1a2d5555f38bfb7d1dd59befaab676`
from its repository root on MI300X.

```sh
make -C tier1/strided_read/hip PLATFORM=rocm
make -C tier1/strided_write/hip PLATFORM=rocm
python3 scripts/collect_strided_page.py --plan > page-plan.json
python3 scripts/collect_strided_page.py --gpu 0 --output page-results
```

From this directory, export matching simulator arguments or rebuild the
release reference. The builder checks the plan, code object hashes, clock
limits and launch geometry. It saves all seven verified, vector-add-warmed
rocprofv3 kernel durations per configuration and compares the simulator
against their median. It also records hashes of the original metadata,
sample CSV and clock log.

```sh
python3 build_strided_page_reference.py --plan /path/to/page-plan.json page-cases.json
python3 build_strided_page_reference.py /path/to/page-results mi300x-strided-page.json.gz
```

### Strided read and write tile sweep

The v1.2 release includes 992 single-block temporal global dword cases.
Each wave reads or writes one word per lane per round at the same address
for 1, 8, 64 or 512 rounds. Layouts use 2, 4, 8 or 16 lanes per row and
256, 384, 448, 512, 576 or 1024 bytes between row starts. A single wave
uses the shared layout. Four and sixteen waves use either shared addresses
or private tiles whose footprints are rounded up to 128 bytes per wave.

The 960 linear cases map lane `i` to row `i / width`, column `i % width`
using integer division. In 32 paired controls, each group of 16 lanes
alternates between two rows of eight. These use the same addresses with a
different lane mapping at 448 or 512 bytes per row and 1 or 16 shared waves.
Use `-sweep=tile -tile-width=8 -row-stride-bytes=448 -lane-order=interleave`
in either sample. The default tile order is `linear`.

Build both native samples as above, then use the tile plan and collector
from GPU Benchmarks. The reference builder verifies all four measured code
objects against the corresponding embedded MGPUSim binaries.

```bash
python3 scripts/collect_strided_page.py --sweep tile --plan > tile-plan.json
python3 scripts/collect_strided_page.py --sweep tile --gpu 0 --output tile-results
# From MGPUSim's release directory
python3 build_strided_page_reference.py --plan /path/to/tile-plan.json tile-cases.json
python3 build_strided_page_reference.py /path/to/tile-results mi300x-strided-tile.json.gz
```

### Individual strided-access dispatches

The two `mi300x-strided-access-*-dispatches.csv.gz` files contain every
individual measurement in source order (8,400 global and 78,400 buffer).
Their case columns identify the configuration, and `repetition` is zero-based
within that case. `start_ns` and `end_ns` are the original profiler timestamps.
`trace_ns` is their difference and supplies the release median. `event_ms`
and `host_ms` retain the event and host timings as recorded.

Run the following from this directory to reproduce the summaries and fit each
series' four medians against 1, 8, 64 and 512 reads. Slopes use least squares
with a free intercept and report ns/read and cycles/read at 1680 MHz.

```sh
for mode in global buffer; do
  input="mi300x-strided-access-${mode}-dispatches.csv.gz"
  python3 strided_dispatches.py medians "$mode" "$input" > "/tmp/${mode}-medians.csv"
  cmp "/tmp/${mode}-medians.csv" "mi300x-strided-access-${mode}.csv"
  python3 strided_dispatches.py slopes "$mode" "$input" > "/tmp/${mode}-slopes.csv"
done
```

To recreate the compact dispatch files from their source archives, run
`python3 strided_dispatches.py export MODE ARCHIVE OUTPUT.csv.gz`. The
exporter checks the recorded archive SHA-256 and extracts the timing fields
from `results/native.jsonl`.

### Historical example of a partial reference update

For a hypothetical v1.3 baseline, add a `v1.3` entry in `BASELINE_SOURCES`. Reuse each
unchanged v1.2 file at its existing position, and put a new file at the same
position for each changed collection. Set `BASELINE_VERSION` to `v1.3` when the
new baseline is ready. Keep earlier collection metadata on inherited series.
New series append to the existing ordering so old series and case IDs persist.

For example, a buffer-kernel change may affect only some address-swizzled
16 KiB cases. In the new collection, group its verified profiler durations by
the six buffer case columns. Check that every planned case has seven distinct
repetitions (0–6) and compute its minimum, median and maximum nanoseconds.
Write just those rows to `new-medians.csv` using the existing buffer CSV's
header. Keep the raw samples with that collection. The `strided_dispatches.py`
export and median commands above are specific to the complete published grids.

From this directory, the following example overlays the new medians, validates
the complete buffer grid with the existing builder and writes a separate
candidate file. Supply `new-collection.json` with the new source revision,
measured kernel hashes, clock settings and verified raw archive digest.

```sh
python3 - new-medians.csv new-collection.json /tmp/mi300x-strided-access-v1.3.json.gz <<'PYTHON'
import csv, gzip, json, sys
from pathlib import Path
from build_reference import write
from build_strided_access_reference import build, source
from strided_dispatches import case_fields

updates_csv, provenance, output = map(Path, sys.argv[1:])
fields = case_fields("buffer")
def key(row):
    return tuple(str(row[field]) for field in fields)

with gzip.open("mi300x-strided-access.json.gz", "rt") as stream:
    reference = json.load(stream)
with Path(reference["sources"]["buffer"]["timings"]["name"]).open() as stream:
    combined = {key(row): row for row in csv.DictReader(stream)}
with updates_csv.open() as stream:
    rows = list(csv.DictReader(stream))
updates = {key(row): row for row in rows}
if not rows or len(updates) != len(rows) or not updates.keys() <= combined.keys():
    raise ValueError("Expected unique replacement rows matching existing buffer cases")

combined.update(updates)
buffer_series = build(combined.values(), "buffer")
replaced = [case["case"] for series in buffer_series for case in series["cases"]
            if key({**series["parameters"], "reads_per_lane": case["x"]}) in updates]
reference["series"] = [s for s in reference["series"] if s["parameters"]["load_mode"] == "global"] + buffer_series
reference.setdefault("updates", []).append({
    "mode": "buffer", "case_ids": replaced, "timings": source(updates_csv),
    "collection": json.loads(provenance.read_text()),
})
write(output, reference)
PYTHON
```

The candidate retains both original `sources` entries. Its `updates` entry
identifies the replacement evidence and the exact case IDs it supersedes. Put
the candidate in the strided-access slot of the v1.3 source list and leave
the v1.2 source list intact.

### gfx942 diagnostics

The [four MI300X diagnostics](../../../amd/benchmarks/microbench/diagnostics)
contribute 527 single-dispatch configurations across 189 series. The
v1.2 plan includes 80 fetch interference, 240 scalar service, 111
scalar polling and 96 matrix issue cases. It preserves the original
single-wave code fetch collection.

The [GPU Benchmarks collector](https://github.com/sarchlab/gpu_benchmarks/blob/afa0f9cad36d3a541bf576e56e45f1b4c43191a0/scripts/gfx942_diagnostics.py)
defines the canonical case order. Build the four HIP targets from that
revision with ROCm 10.2.0 on a dedicated MI300X. The later
[ISA checker](https://github.com/sarchlab/gpu_benchmarks/blob/b9c7eae4ab441e38d5a61443ead36954979e4a28/tests/gfx942_diagnostics_isa.py)
recognizes the `lit(...)` syntax of the ROCm 10.2 disassembler. Set both
GFX clock limits to 1680 MHz and use a fresh output directory. From the
GPU Benchmarks root, run the following commands.

```sh
gpu_revision=$(git rev-parse HEAD)
for sample in instruction_fetch_interference scalar_atomic_service scalar_polling mfma_issue; do
  make -B -C "tier1/$sample/hip" PLATFORM=rocm all
done
(hipcc --version; rocprofv3 --version; rocminfo | grep -E 'Marketing Name|gfx942') > versions.txt
amd-smi metric --clock > clocks-before.txt
python3 scripts/gfx942_diagnostics.py collect run --repetitions 7
amd-smi metric --clock > clocks-after.txt
```

The collector verifies outputs, checks that the vector-add warmer
precedes each target on the same GPU, and exports the target dispatch
timestamps from the counter-free kernel trace. Each fetch case starts a
fresh process for every repetition. The scalar and MFMA sweeps run all
cases of one benchmark in shuffled order in one process per repetition.
Each case resets its buffers, but later launches can reuse code from the
same module. MGPUSim runs every case in a fresh process, so consider this
difference in code residency when interpreting short dispatches.

Copy the four
`tier1/<sample>/hip/<sample>.hsaco` files to
`amd/benchmarks/microbench/diagnostics/` in MGPUSim. From this directory,
with `$GPU_BENCHMARKS` pointing to the collection checkout, run

```sh
python3 build_gfx942_diagnostics_reference.py \
  --manifest "$GPU_BENCHMARKS/run/manifest.json" \
  --dispatches "$GPU_BENCHMARKS/run/results.csv" \
  --clocks-before "$GPU_BENCHMARKS/clocks-before.txt" \
  --clocks-after "$GPU_BENCHMARKS/clocks-after.txt" \
  --versions "$GPU_BENCHMARKS/versions.txt" \
  --revision "$gpu_revision" mi300x-gfx942-diagnostics.json.gz
```

The importer checks the manifest digest, clock limits on all eight XCDs,
code object hashes, repetitions, symbols and launch sizes. The report uses
the median kernel duration in ns. If collecting each benchmark separately,
use the full manifest from `scripts/gfx942_diagnostics.py manifest` and
concatenate the four CSVs with just one header.

### Memory return interference

The [memory return probe](../../../amd/benchmarks/microbench/diagnostics)
adds 320 configurations in 32 series. The scaling parameter is the number
of probe loads. One dispatch exercises one of three placements.

| Placement | Configurations | Comparison |
|---|---:|---|
| Same workgroup, different waves | 240 | Scalar and vector loads with 2, 4, 8 or 16 waves. At two vector waves, hold addresses fixed and change the probe lane. |
| Same wave | 40 | Compare lanes 0 and 1 for younger vector loads, followed by one wait for all loads. |
| Two workgroups | 40 | Compare scalar and vector loads without a barrier between groups. |

Use the same MI300X clock limits, vector-add warmer and ROCm 10.2.0
environment as the other gfx942 diagnostics. In GPU Benchmarks at
[the measured revision](https://github.com/sarchlab/gpu_benchmarks/tree/8645a5439fb5285ed02327e8106358910c735523/tier1/memory_return_interference/hip),
use a fresh working directory for the results.

```sh
sample=memory_return_interference
gpu_revision=$(git rev-parse HEAD)
make -B -C "tier1/$sample/hip" PLATFORM=rocm all check-isa
(hipcc --version; rocprofv3 --version; rocminfo | grep -E 'Marketing Name|gfx942') > versions.txt
amd-smi metric --clock > clocks-before.txt
python3 scripts/gfx942_diagnostics.py collect return-run --benchmark "$sample" --repetitions 7
amd-smi metric --clock > clocks-after.txt
cp "tier1/$sample/hip/$sample.hsaco" "$MGPUSIM/amd/benchmarks/microbench/diagnostics/"
```

From this directory in MGPUSim, import the independent collection with
the same reference builder. The manifest hash selects the case ID range
and keeps the earlier four probes unchanged.

```sh
python3 build_gfx942_diagnostics_reference.py \
  --manifest "$GPU_BENCHMARKS/return-run/manifest.json" \
  --dispatches "$GPU_BENCHMARKS/return-run/results.csv" \
  --clocks-before "$GPU_BENCHMARKS/clocks-before.txt" \
  --clocks-after "$GPU_BENCHMARKS/clocks-after.txt" \
  --versions "$GPU_BENCHMARKS/versions.txt" \
  --revision "$gpu_revision" mi300x-memory-return.json.gz
```

The simulator issues the linked `return_scalar`, `return_vector` and
`return_burst` symbols. The native collector shuffles the cases within
each repetition, resetting inputs and priming in the kernel. As with the
scalar probes above, code residency may differ from a fresh simulation.
Hardware placement records and ATT traces are separate observations and
never supply calibration timings.

### Instruction sequence

The [instruction_sequence sample](../../../amd/samples/instruction_sequence)
covers 384 dependency series of three iteration counts each. Legacy
loop_control and loop_layout launches remain in their existing collections.

From this directory, with GPU Benchmarks in `$GPU_BENCHMARKS`, collect
the paired benchmark as described in its README. Point `$RUN` at
the resulting iseq-results directory. Copy the native sequence.hsaco
from the same build into the simulator package before rebuilding and
checking the sample. The template is for matching dispatch signatures
only and has no timing values.

```sh
python3 build_instruction_sequence_reference.py --template template.json.gz
python3 "$GPU_BENCHMARKS/scripts/export_dispatch_reference.py" "$RUN/collection" \
  --template template.json.gz --output exported.json.gz
python3 build_instruction_sequence_reference.py mi300x-instruction-sequence.json.gz \
  --export exported.json.gz --clocks "$RUN/clocks.jsonl" \
  --hsaco "$GPU_BENCHMARKS/tier1/instruction_sequence/hip/sequence.hsaco"
```

The importer requires seven CPU-verified measurements with a vector-add
warmer and a 1680 MHz clock limit on all eight XCDs. It checks every symbol,
launch dimension and simulator argument against the template. The v1.2
release baseline includes the verified file.

### Fixed-clock loop-head layout sweep

`loop_wait_layout` compares the first instruction of a loop at every
four-byte offset from 0 to 256 bytes, inclusive, measured from the kernel's
256-byte-aligned anchor. Each iteration executes two dependent `v_add_u32`
instructions in one workgroup of 64 or 1,024 threads. The v1.2 release
schedules 130 series, one per offset and workgroup size. Each runs the
`loop_wait` sample at 64, 128, 256 and 512 iterations, for 520 configurations.

GPU Benchmarks' `scripts/loop_wait_layout_plan.py` emits the schedule as JSON
lines. Each MI300X invocation runs without the vector-add warmer. Both GFX
clock limits are set to 1,680 MHz on all eight XCDs. For each invocation the
counter-free rocprofv3 kernel trace records the target symbol, grid and workgroup,
and start and end timestamps. Seven independent invocations produce the median
duration of each point. The reference also retains their seven individual
durations in nanoseconds.

```bash
python build_loop_wait_layout_reference.py plan.jsonl passes.jsonl mi300x-loop-wait-layout.json.gz \
  --revision GPU_BENCHMARKS_COMMIT --clock-before clock-before.txt --clock-after clock-after.txt
```

The ledger has one JSON object per repetition with `offset`, `threads`,
`iterations`, `rep` (0–6), `sample`, `symbol`, X dimensions `grid` and
`workgroup`, `start_ns`, `end_ns` and their difference `ns`. Before and after
clock snapshots must contain the output of `amd-smi metric --clock` for the
single GPU being measured.

### `instruction_cost` and `loop_wait` collection

`mi300x-loop-kernels.json.gz` adds 1,564 configurations in 60 series for the
`instruction_cost` and `loop_wait` samples, each a single measured `ic_*` or
`lw_*` kernel. They are 782 kernel and launch combinations, each at 4,096 and
16,384 loop iterations:

- `instruction_cost`, 988 configurations in 52 series: 320 v1.2 cases of the
  original bodies at 64 and 256 threads (from cases 100189–100956), and 668
  cases of a second collection with the new pair, scalar and branch bodies and
  512 and 1024 threads.
- `loop_wait`, 576 configurations in 8 series, all from the second collection.

Both collections also measured 65,536 and 262,144 iterations. The builder
leaves those out (`MAX_ITERATIONS`, option `--max-iterations`, recorded in
the file as `max_iterations`): two points per combination give the cycles per
iteration, and the longer points would take about three quarters of the
simulation time, which the cap reduces from about 29 to about 1.7 laptop
hours. The full measurements stay in the collections.

The second collection used the same instance, collector, clock cap and
protocol from November 28, 2026 01:26 to 02:44 UTC, with GPU Benchmarks at
`cd5f922`, whose kernel sources are those merged in GPU Benchmarks `8355c041`
(#204). Each of its cases selected the measured kernel by name; in the v1.2
cases the builder drops the `__amd_rocclr_copyBuffer` launch that follows it.
`instruction_cost` with chained dependency, 64 threads and 2 to 16 copies of
the eight single VALU instructions is in both collections: 128 configurations
over the four iteration counts, which agree within 0.5% (median 0.02%), 64 of
them within the cap. The reference uses the second collection's measurement,
taken in the same session as `loop_wait`, and lists the replaced v1.2 cases.

A series is one benchmark, instruction and launch shape. The dependency or
layout and the copies per iteration are parameters of each case, which the
report shows like series parameters. Each series runs its cases in order of increasing iterations. The file records the provenance of both collections.

```sh
python3 gpu_perf_scripts/calibration/release/build_loop_kernel_reference.py \
  /path/to/plan_v1.2_tier12.json:/path/to/collection_v1.2 \
  /path/to/plan_i203.json:/path/to/collection_i203 \
  gpu_perf_scripts/calibration/release/mi300x-loop-kernels.json.gz
```

A configuration measured by a later collection replaces an earlier one. The
builder checks that each measured kernel and launch shape is the one the
sample launches for the recorded arguments.

### `code_fetch_latency` collection

`mi300x-code-fetch-latency.json.gz` adds 52 configurations in four series: 13
loop-body sizes for each of 1, 4, 8 and 16 loops. They are the
`code_fetch_latency` cases (100137–100188) of the same GPU Benchmarks v1.2
collection as the main reference, taken on November 27, 2026 UTC. The file
was built before the main reference, from a per-repetition CSV of these
cases.

Each configuration ran in 7 fresh processes. A process queries the kernel's
attributes, runs the suite's vector-add warmer and launches the kernel once.
The reference stores the median dispatch duration that `rocprofv3
--kernel-trace` records for that launch. The source file records the benchmark revision, machine, clock cap, toolchain, driver and
profiler versions, the timing source and the SHA-256 of its raw input next to
the series.

Build it from a CSV with one row per repetition, kept outside the repository:

```sh
python3 gpu_perf_scripts/calibration/release/build_code_fetch_latency_reference.py \
  /path/to/reference_raw_1680mhz.csv \
  gpu_perf_scripts/calibration/release/mi300x-code-fetch-latency.json.gz \
  --benchmark-revision 7f2c5552a43b16ad95b90fed88e61f0c80c5236b \
  --machine "AMD Instinct MI300X VF" --provider "AMD Developer Cloud" \
  --rocm-version 10.2.0 --collected-at 2026-11-27T02:32:41+00:00 --repetitions 7 \
  --field collection_started_at=2026-11-27T02:31:01+00:00 \
  --field core_clock_limit_mhz=1680 \
  --field hip_version=7.17.26434 \
  --field "compiler=AMD clang 24.0.0git bdc35841c97ff51400273b91d7bc05c96e19c2d9" \
  --field driver_version=7.1.3.31500000 \
  --field "profiler=rocprofv3 1.4.2" \
  --field "protocol=Each repetition is a fresh process with one cold launch: kernel attribute query, the suite's vector-add warmer, then the timed launch. The GPU core clock was capped at 1680 MHz with amd-smi set -L sclk max 1680." \
  --field "collection=GPU Benchmarks v1.2 tier 1/2 collection, plan sha256 637cf81b36e748e4949ee144489b059f1d4aaa269a70930aa9c6465aa794d945, cases 100137-100188"
```

This is the command that produced the committed file, with Python 3.12; the
fields are recorded in the order given. The CSV needs `body_ops`, `loops` and
`rep`, and the duration either as the profiler's `Start_Timestamp` and
`End_Timestamp`, as `Duration_ns` or as `dispatch_ns`. With the profiler's
`Kernel_Name`, `Grid_Size_*` and `Workgroup_Size_*` columns the launch is taken
from the trace and checked, and a blank one is an error; without those columns
the benchmark's default launch of one 64-thread block is assumed. A row is
dropped unless each of these columns, when present, has the value shown:
`status=ok`, `rc=0`, `n_dispatch=1`, `n_fetch_dispatches=1`, `op=fma`.

The builder writes nothing unless the collection is complete: all 13 body
sizes for all four loop counts, each with `--repetitions` kept rows (20 by
default), and every row within the limits of the sample.

## Comparison

The simulator records individual dispatch intervals when
`-report-kernel-dispatches` is enabled.

Batch timing runs pass `-kernel-only-tracing`. Driver launch intervals provide
total kernel time. Each GPU's busy time includes the incoming launch's wait at
the command processor and its handling interval. Per-dispatch rows report only
the handling interval. Ordinary timing runs retain full task tracking. With
`-kernel-only-tracing`, requesting detailed reports or visual tracing restores
the full task stream. An enabled AkitaRTM monitor sees the selected tasks; the
batch commands already pass `-disable-rtm`. Emulation ignores the timing option.

For placement experiments, add `-report-workgroup-placement` to a timing
sample. SQLite table `mgpusim_workgroup_placement` records each work-group's
grid coordinates and the CU component that accepted it, with its process ID,
dispatch packet address, kernel name, work-group ID and simulated acceptance
time in picoseconds. The flag also works with `-kernel-only-tracing`.
On the default MI300X platform, CU names include a shader-array index and a
CU index within that array. Each XCD owns 20 consecutive arrays. Within
each XCD, arrays 4 and 14 have a single active CU and the other 18 have
two. Earlier models used 19 uniform pairs. Interpret placement records
with the [topology](../../../docs/cdna-hws.md#instruction-and-scalar-cache-sharing)
of the version that produced them.

A comparison requires matching kernel names, launch order and grid and
workgroup dimensions. The report shows
verification failures with a warning and includes their timing when it is
available and matches the hardware launch sequence. For `pointer_chasing_scalar`,
pairing omits the simulated cache primer from the comparison when both simulated
pointer-chase launches match the single measured hardware launch's name and
geometry. The gfx942 `pointer_chasing_vector` sample likewise issues a primer and
a measured `vector_pointer_chase_kernel` on one shared byte-offset chain.
Both launches use one workgroup of either 1 or 64 threads. Pairing requires both
simulated launches in order and compares the second one. The sample omits the
hardware harness's optional vector-add clock warm-up.

The original `global_memory_concurrency` collection contributes 16 series, one
per operation (read, write, control_read, control_write) and grid (fixed8,
fixed64, fixed256, cfd5). Each series sweeps 25 payload sizes from 64 KiB
through 128 MiB including the two CFD payload sizes. The axis is allocated
payload bytes. The controls omit the payload memory instruction and retain
the per-wave status store. Each hardware value is the median duration in ns
of seven successful rocprofv3 kernel traces with the vector-add warm-up
disabled and no hardware counters collected. Each simulated value is the
duration of the matching dispatch in ns. The release records both as raw
durations and does not subtract a control or derive memory traffic from the
payload size. Rebuild the reference using the original and extended archives
in this order:

```sh
python3 build_global_memory_concurrency_reference.py original/final.tgz extended/final.tgz mi300x-global-memory-concurrency.json.gz
```

The v1.2 release includes 52 vector chase configurations from GPU Benchmarks
revision `bf41ccd6155b55b15820c250c2a4fe9450edf190`. Each active-lane count
(1 or 64) has one series, covering 26 working sets from 4 KiB to
4 GiB under the pool budget. A budget expiry can leave larger
working sets unmeasured. The MI300X vector chase sample configures 8 GiB of
simulated device memory to accommodate the largest chain alongside launch
metadata, page tables and results.

The v1.2 baseline retains all seven measured kernel durations in ns for each case.
The plotted value is their median. The archive hash is recorded in the
reference. To rebuild it from the November 30 MI300X capture, run this from
the release calibration directory:

```sh
python3 build_vector_pointer_chase_reference.py final.tgz mi300x-vector-pointer-chase.json.gz
```

All series of a benchmark share one report parameter list. When a collection
omits a parameter declared by a peer (for example, `sweep` in earlier
`strided_read` measurements), the report uses the reserved string
`(unspecified)`. This marker records absence without guessing a setting.
The original reference parameters and simulation arguments stay unchanged.

Each point is one hardware dispatch. Besides its non-scaling parameters, a
point carries a `launch` property, `{"kernel": <name>, "index": k}`: the
dispatch is the k-th call of that kernel within its case, counting from 1. The
kernel name is the hardware symbol without its signature. `launch` is not a
declared parameter. The report draws one chart per kernel and parameter
combination and sums repeated calls of a kernel at each scaling value, while
keeping each dispatch's values and status. A simulated sequence that does not
match marks the affected points `unsupported`. ALTIS CFD pairing recognizes the
simulator's three unqualified CFD C symbols as aliases for the corresponding
measured `cfd_device` names.

A benchmark may also declare `promote`, the non-scaling parameter that its
report charts promote to their X axis by default: each chart point is then the
slope of one plot's values over the scaling parameter. The defaults are listed in
`PROMOTE` in `workflow.py`, keyed by public benchmark name: `lane_stride_bytes`
for `strided_read` and `strided_write`, `ops_per_group` for
`grouped_memory_access`, `burst` for `sustained_memory`, `loop_head_offset` for
`loop_wait_layout`, and `loops` for `code_fetch_latency`. A benchmark declares
it only when the parameter is one of its declared non-scaling parameters. The
report fixes `promote` when a run is opened, so a run opened without it, or with
a different one, cannot be reopened by this workflow.

For MI300X micro benchmarks, releases and manual previews use the same
chart defaults. `loop_wait_layout` keeps its original `iterations` axis.
These additional promotions apply in both Program and Kernel charts.

| Benchmarks | Promoted axis |
| --- | --- |
| `fp16_throughput`, `fp32_throughput`, `fp64_throughput`, `int32_throughput` | `threads_per_block` |
| `memory_level_bandwidth` | `workgroups` |
| `mfma_issue`, `wide_memory` | `num_waves` |
| `shared_mem_bandwidth` | `block_size` |
| `mixbench` | `flops_per_byte` |

On both levels, `strided_read` and `strided_write` split the promoted
`lane_stride_bytes` axis at 256 B and 32,768 B. Each boundary belongs
to the range on its left. Use **Split X** to restore a continuous axis.
Two benchmarks default to **Y ÷ X** on both levels. `sequential_memory_scan`
shows ns/B with `array_bytes` and `memory_bandwidth` shows ns/MiB with
`buffer_size_mb`. Turn off **Y ÷ X** to see total time.

The following MI300X defaults use `display_level: program`. Kernel charts
keep the original scaling axis and total time. This setting leaves the
initial chart level unchanged.

| Benchmark | Program chart default |
| --- | --- |
| `instruction_cost` | Promote `ops_per_iter` |
| `instruction_sequence` | Promote `instruction_gap` |
| `loop_wait` | Promote `layout` |
| `code_fetch_latency` | Promote `loops` |
| `grouped_memory_access` | Promote `ops_per_group` |
| `sustained_memory` | Promote `burst` |
| `instruction_pointer_chase` | Divide time by `target_blocks` |

A promoted axis takes precedence over **Y ÷ X**. These settings leave the
original timings, groupings and error statistics unchanged.

## Tests

Run `python -m unittest discover -v` in this directory with Python 3.12,
PyYAML, `psycopg` 3 and `c++filt`. The pull request workflow uses a disposable
PostgreSQL 17 database for legacy coverage. API tests use local fixtures
and require no production credentials. `test_report_db_integration.py` runs only when
`CALIBRATION_REPORT_TEST_DSN` (the `cr_ingest` login) and
`CALIBRATION_REPORT_TEST_ADMIN_DSN` (a role that can read schema `cr`) point at
a database with the calibration-report migrations pinned in `mi300x_pool_test.yml`.
Apply them in order with `psql -v ON_ERROR_STOP=1`, then give `cr_ingest` a
login password. Apply [pool.sql](pool.sql) for legacy pool tests.

## Historical v1.2 benchmark collections

### H2D overwrite

The eight `h2d_overwrite` series combine the initial state (`gpu_written` or
`swept`), equal-sized H2D destination (`same` or `other`) and probe geometry
(`cfd5` or `fixed8`). Each series sweeps 48–112 MiB in 8 MiB increments.
The v1.2 hardware clock warmer runs before `h2d_prepare` establishes the initial
state. In the swept arm a second preparation kernel writes a disjoint 768 MiB.
After the host transfer both reads target the original buffer; the report
identifies them by occurrence 1 and 2. The measured quantity is each kernel's
trace duration in ns. The checks run after both reads. The release runner
checks the simulated preparation sequence and geometry before pairing probes.

Recreate the reference from the checked-in probe rows, using the hardware
collection's source revision, machine and ROCm version as recorded in the
reference metadata:

```sh
python3 build_h2d_overwrite_reference.py mi300x-h2d-overwrite-dispatches.csv.gz \
  mi300x-h2d-overwrite.json.gz --measured-elf mi300x-h2d-overwrite-measured-elf.json \
  --source-revision "$GPU_BENCHMARKS_SHA" \
  --machine "$MEASUREMENT_MACHINE" --rocm-version "$ROCM_VERSION"
```

### Sequential memory scan

`sequential_memory_scan` uploads the entire buffer from pinned host memory.
One lane reads the first dword of each 128-byte line in ascending order.
Each load waits for its data before the next load. All six conditions time
only the last read of A. A contains ones initially. The two B conditions
also initialize a disjoint 1 MiB B to ones before the first read of A.

| Condition | Operations before the timed read, after initialization |
| --- | --- |
| `after_h2d` | None |
| `after_read` | Read A |
| `after_read_write` | Read A, GPU write A |
| `after_read_write_b` | Read A, GPU write B |
| `after_read_h2d_a` | Read A, host copy to A |
| `after_read_h2d_b` | Read A, host copy to B |

GPU writes change the first dword of each line to two. Host copies change
every dword to two. Verification checks both scan checksums and, when
present, every word of B after the timed read. The simulator uses DMA for
host copies even when ROCm launches a copy kernel for small buffers.
The ordered setup launches and single-thread geometry must match before a
simulation time is accepted.

The v1.2 plan contains 26 sizes per condition, from 4 KiB through 4 GiB.
Hardware values appear after seven verified, vec-add-warmed kernel traces per
configuration. A blank hardware reference permits reporting the simulated
duration independently.
To refresh the reference from the verified individual timings, run this in
the release calibration directory. Each capture retains its own GPU Benchmarks
revision and executable hash.

```sh
python build_sequential_scan_reference.py mi300x-sequential-scan.json.gz \
  --samples mi300x-sequential-scan-dispatches.csv.gz \
  --source-revision "$GPU_BENCHMARK_REVISION" --executable-sha256 "$MEASURED_BINARY_SHA256"

python build_sequential_scan_reference.py mi300x-sequential-scan-controls.json.gz --controls \
  --samples mi300x-sequential-scan-controls-dispatches.csv.gz \
  --source-revision "$CONTROLS_REVISION" --executable-sha256 "$CONTROLS_BINARY_SHA256"
```

### Instruction pointer chase

The v1.2 plan includes 128 configurations for the gfx942 instruction
pointer chase. A single wave visits 16–4,096 distinct 64-byte-spaced
targets in sequential or shuffled order. Each case measures one, two,
four, or eight full passes. Each reference duration is the median of
seven verified ROCm kernel traces collected after the vector-add clock
warmer, with 1,680 MHz configured as the GFX clock minimum and maximum.

Build the reference with `build_instruction_pointer_chase_reference.py`
from the target kernel rows, retaining the case fields and raw timestamps.
Pass the measured ROCm code object to `--code-object` so the reference
retains its digest. The v1.2 plan runs the byte-identical object to match
the target entry, geometry and hop count in MGPUSim.

### Instruction startup and code-region pressure

`instruction_startup` contributes three one-wave target timings. The
launch preceding the target uses the same PC, a cache line 2 KiB away in the
same 4 KiB code region, or an entry 2 MiB away. The two launches share
one linked executable image with preserved entry offsets. Release
pairing validates the conditioner and target before it compares
the target duration. The target's first and only instruction is
`s_endpgm`.

`instruction_page_chase` contributes 96 timings. Its one wave traverses
64 linked instruction blocks at 12 region counts and two spacings
(4 KiB or 64 KiB), for one, two, four, or eight passes. The region
count describes layout. The number of distinct mapped pages depends
on the page size and the image address.

To build the combined reference, supply verified target-only dispatch
rows to `build_instruction_startup_reference.py` with `--startup-timings`
and `--page-timings`. The CSV columns are the case fields
(conditioner or code_regions/region_spacing_bytes/passes), rep,
Kernel_Name, Grid_Size_X/Y/Z, Workgroup_Size_X/Y/Z, Start_Timestamp,
and End_Timestamp. Pass the two measured ROCm binaries to
`--startup-code-object` and `--page-code-object`; their hashes must
match the embedded images. Capture timing with kernel trace and hold
ATT for a separate diagnostic pass. Use `-trace-vis` and
`-report-workgroup-placement` for the simulation-side diagnostic.

### Memory-level bandwidth

`memory_level_bandwidth` launches four-wave workgroups that each declare the
full 64 KiB of LDS, so every active CU runs one workgroup. The working set is
split into 1 KiB slabs across all waves. Each wave streams dwordx4 loads or
stores over its own contiguous range and waits for its outstanding accesses
after every 8 or 32 instructions (`burst`). The `default` cache policy issues
the payload accesses without cache bits, so loads may hit the CU's vector L1;
`device_scope` sets sc1, so loads miss the vector L1 and stores write through
L2. One pass is `ceil(128 MiB / working set)` sweeps of every range, so a
pass moves at least 128 MiB, and `passes` is 1, 2 or 4. The sweep covers 1,
8, 32, 64, 96, 128, 160, 224 and 304 workgroups and working sets from 2 MiB
to 512 MiB, chosen to straddle the expected L2, MALL and HBM capacity
transitions. Which level serves a configuration depends on the configuration,
not on the working set alone. Hardware counters place the L2 transition: reads
by one workgroup hit L2 98% of the time at 4 MiB and 0% at 8 MiB, and reads by
304 workgroups hit 72% at 32 MiB and under 1% at 64 MiB, so 32 MiB is served
by a mix of levels. MALL and HBM can be told apart only from timing, because
the measured VF has no counter that separates MALL hits from HBM reads.
`write` with `device_scope` writes through L2 at every working set, so it does
not measure L2 bandwidth. The counter check and its caveats are in the
benchmark's README in GPU Benchmarks. Verification
checks every data word, each lane's load checksum and the guard words.

The collection ran `scripts/collect_rocm.py` from GPU Benchmarks `dbfa40e`
on an AMD Instinct MI300X VF with ROCm 10.2.0 and the vector-add warmer on.
That revision named the sc1 policy `bypass_l1`. The embedded objects come from
`a72fca3` (sarchlab/gpu_benchmarks#241), which renamed it `device_scope`; all
eight `.text` sections are byte-identical, and
`memory-level-bandwidth/dispatches.csv.gz` records the new policy and symbol
names. Both GFX clock limits were 1680 MHz. The collector samples the clock
every 5 s while a collection runs, not synchronized to dispatches. Those
samples peaked at 1391 MHz and most likely fell in idle gaps, so they do not
show the clock during a dispatch. Each of the 3,240 configurations has seven
verified rocprofv3 kernel traces. A marginal logical bandwidth can be derived
as `W × k × 2 / (t(4) − t(2))`, where `W` is the working set and `k` the
sweeps per pass. It cancels costs common to both pass counts, such as the
launch and the cold first sweep, only to the extent they are equal.

The v1.2 plan has 3,240 configurations in 1,080 series of three pass
counts. The v1.4 plan retains 2,636 configurations. The archived order retains the original collection priority and
case numbers start at 2000001. The pool gives each series one eligible
configuration at a time.
To rebuild the reference, run this in this directory:

```sh
python build_memory_level_bandwidth_reference.py \
  --dispatches memory-level-bandwidth/dispatches.csv.gz \
  --revision a72fca34bf82ac7164be13ab5838f7fb9ffefccf \
  --collection-revision dbfa40e723bc28bf91cbc4e65515540f69af3989 \
  --output mi300x-memory-level-bandwidth.json.gz
```

### L2 index probe

The v1.2 MI300X reference includes nine series of 24 base counts for
`l2_index_probe`. They cross `modulo`, `xor` and `spread` with `single`,
`tile` and `tile_shifted`. Each case uses the median kernel duration
from seven counter-free rocprofv3 traces of one work-item, following
vector-add clock warmup. The simulator runs the same embedded gfx942
object with verification. See the [sample](../../../amd/samples/l2_index_probe/)
for the address patterns and physical-placement assumptions.

Each of seven fresh processes ran the 216 configurations in manifest
order, warming the clock and verifying the final offset and checksum
for each case. The requested graphics clock range was 1,680–1,680 MHz.
This setting does not measure the instantaneous frequency. The target
dispatches come from rocprofv3 kernel traces. Neither HIP event durations
nor counter passes enter the reference. The dispatch CSV pairs trace
timestamps with expected offsets and checksums from the verified manifest.

The collection used GPU Benchmarks `4c1f8aa5`. Its code object is identical
to the checked-in CI build at `424bb319`. Rebuild the reference from the
checked-in dispatch CSV in this directory.

```bash
python3 build_l2_index_probe_reference.py --revision 4c1f8aa54fb1ea855d242ffc377ed64abaa4802c
```

### L2 placement

The v1.2 MI300X release adds four `l2_index_placement` series of 28
base counts using the `l2_index_probe` executable. Each point reports
one 65,537-step target dispatch. Seven independent allocations supply
the median trace duration for each point. The CSV retains each slot, VA
and scout gap. A small gap does not exclude a repetition.

For v1.2 only, each layout and cohort replays the slot from the repetition with
the median duration at 128 bases, sorting ties by repetition number.
Hold that slot fixed for all 28 counts. This represents one relative
placement per curve. Each median may draw from a different allocation,
and the frame numbers on hardware remain unknown. See the
[sample](../../../amd/samples/l2_index_probe/) for the mapping.

```bash
python3 build_l2_placement_reference.py --revision 71ddf4860dcbb538513e1c7db45ce7dc9ed75d64
```

### Historical MI300X groups

The v5.3.2 and v5.3.4 reports originally put every benchmark into one
`mi300x` group. To give their project cards and trends the v5.4.0 split,
run the one-time repair from this directory with psycopg 3 installed.
Set `CALIBRATION_REPORT_ADMIN_DSN` to a database connection with the required
write access. The normal ingest login cannot change finished reports.

```sh
python3 align_legacy_groups.py           # preview recorded point counts
python3 align_legacy_groups.py --apply   # update both reports in one transaction
```

Only `full` contributes to the project headline. The run's Overview can
still show both groups. New group IDs keep previously cached comparisons
separate. Links scoped to the old group should be recreated. The run URLs,
observations, progress, finish times and state stay unchanged. The tool
rejects unknown benchmarks or unexpected layouts and skips an already
split report. Neither release CI nor merging the tool applies the repair.
The underlying hardware references still differ between releases.


### Rotated block handoff collection

The `block_handoff` pattern of `xcd_line_handoff` launches one wave64 per
4 or 8 KiB chunk. The consumer visits chunk (workgroup + rotation) modulo
the block count. The 22 sizes and 72 combinations of operations, buffer,
rotation and chunk size yield 1,584 cases and 3,168 per-kernel medians.
The separate placement diagnostic tests whether a chunk changed physical
XCD in that run. A rotation alone cannot establish a physical handoff.

Use GPU Benchmarks' `scripts/collect_block_handoff.py` without
`--diagnostic` to obtain dispatches.csv, metadata.json and clocks.jsonl in
one directory. After a complete collection, run from this directory

```sh
python3 build_block_handoff_reference.py "$COLLECTION" \
  --benchmark-revision "$GPU_BENCHMARKS_COMMIT" --rocm-version "$ROCM_VERSION"
```

The importer requires the embedded timed object's SHA-256, matching
clock caps on all eight XCDs, and seven ordered trace pairs per case.
The v1.2 baseline includes `mi300x-xcd-block-handoff.json.gz`.
The 156 original cases remain separate. Verify the unfiltered release
matrix and both reference formats with

```sh
python3 -m unittest test_xcd_line_handoff_reference test_block_handoff_reference
```
