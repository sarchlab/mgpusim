# AMD timing CU execution

The R9 Nano, MI300X and R9 Nano wafer builders use the pipeline CU by
default. Select the instruction issue implementation with
`-timing -cu-model=issue`. Both choices use the same ports and dispatcher,
so the rest of a platform can stay unchanged.

```sh
go build -o /tmp/fir ./amd/samples/fir
for model in pipeline issue
do
  /tmp/fir -timing -arch=cdna3 -gpu=mi300x -cu-model="$model" \
    -length=8192 -taps=128 -block-size=256 -verify -disable-rtm \
    -kernel-only-tracing -report-kernel-dispatches -metric-file-name="$model"
done
```

Programmatic callers can set `sample.Config.CUModel`, call
`timingconfig.Builder.WithCUModel("issue")`, or set
`cu.Spec.ExecutionModel` on an individual component before building it.
The JSON key is `execution_model`. The empty string selects `pipeline`.
The builder and component initialization reject unknown model names.
Emulation uses its own functional CU. Existing timing configurations need
no migration.

## How a wave progresses

The shared scheduler decodes one next instruction per ready wave, checks
dependencies and arbitrates grants. At an issue grant, the issue model
records absolute register ready cycles. It compares operands against the
current cycle on demand. MFMA still reserves the matrix core, so a wave
can execute independent instructions while its result remains busy.

The branch unit takes reservations directly. Each other execution class
has a four-entry input queue. Entries first compete one edge after issue,
in arrival order. A blocked SIMD allows grants to other SIMDs. A full queue
blocks issue. The issue model preserves the decode trace interval and the
subsequent resource wait, with no decode-stage execution loop.

A resource reservation has a start, a time for ISA effects and a finish.
The next start is bounded by the initiation interval. Capacity bounds the
number of live reservations. The table gives cycles relative to the resource
start, after any queue wait.

| Resource | Capacity | Initiation interval | ISA effects | Finish |
| --- | ---: | ---: | ---: | ---: |
| Branch | 3 | 1 | 2 | 3 |
| Scalar ALU | 3 | 1 | 2 | 3 |
| Scalar memory | shared with scalar ALU | 1 | 2 or later under pressure | Final reply |
| VALU per SIMD | 1 or 2 | Limited by slots | Last cycle, or one earlier with overlap | 64 / width, adjusted for FP64 |
| GCN3 LDS | 3 | 15 | 2 | 17 |

GCN3 LDS can accept a future start up to 14 cycles ahead. CDNA3 LDS grants
bank and port access independently and captures results for timed return.
SMEM retries in order when a request cannot be accepted. VMEM enters the
configured vector memory path, including the grouped TA/TD and shared L2
store path on MI300X. Wait counts, barriers, fetch redirects, memory replies
and group drain keep their shared semantics.

The CU ticks during active reservations to preserve arbitration order.
Each tick tests absolute times. Long asynchronous waits still use memory
notifications and scheduled wakeups. This design keeps a cycle-level issue
decision even when a reservation spans many cycles.

## Experimenting with scheduling

- Change `IssueArbiter.issueOrder` to compare priorities within a SIMD.
  For a producer/consumer experiment, identify each wave by its index in
  its work-group. Use a stable priority partition and keep the original
  order inside a class. Return an ordered view without modifying pool
  membership. A producer stalled at a barrier must allow consumers to run.
- Use `IssueArbiter.issueBlocked`, `valuTurn.take` and `fairVectorWave` for
  dependency interlocks, VALU pairing and vector-memory fairness. These
  decisions apply to both execution models. Keep wakeup eligibility in
  `SchedulerImpl.hasIssuableInst` consistent with any new interlock.
- Adjust execution capacity, interval and latency in `issueEngine.admit`
  and `branchTiming` when studying resource changes. A new architectural
  parameter belongs in the CU spec and platform builder. Mutable arbitration
  history belongs in component state so checkpoint restore can reproduce it.

## Observing and testing

`cu.Comp.State.Issue` holds queues, reservations, instruction IDs and
tracing task IDs. The pipeline-specific decoder and execution views on
`cu.MiddlewareOf` are absent in issue mode. Use instruction and SIMD tasks
for cross-model observations. Wave and work-group storage, register files,
scoreboard storage, issue interlocks and memory state are common.
A checkpoint should be resumed by the same executable with the same
configuration.

The tests compare dynamic issue and fetch cycles, work-group retirement,
MFMA completion, backpressure and state restoration.

```sh
go test ./amd/timing/cu -run '^TestIssue' -count=1
go test ./amd/samples/runner/timingconfig -run '^TestTimingCheckpointFreshProcess$' -timeout 45m
```
