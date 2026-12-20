# Work-group dispatch on CDNA

The GPU command processor (CP) admits launches and handles GPU-wide fences.
Each XCD has one hardware scheduler (HWS) component. It models queue
assignment, asynchronous compute engines (ACEs), and the work-group issue
limit of the shader processor input (SPI) together.

For a launch with ten work-groups on eight XCDs, the CP sends eight
partition requests. XCD 0 issues groups 0 and 8, XCD 1 issues groups 1
and 9, and the others issue one group each. The indices are relative to
the selected range of the grid. A smaller launch skips empty partitions.
Each HWS returns a single completion after all its groups retire. The CP
waits for every participating XCD before completing the launch.

## Queue and issue policy

The MI300X and MI355X presets use four ACEs per XCD and eight queue slots
per ACE. Set `NumACEs` and `QueuesPerACE` on `cdna.Device` to change
these modeling assumptions. The CP's dispatcher count independently
limits the number of concurrent launches.

* Queue IDs stripe across ACEs, then slots. A busy slot stalls the head
  of the local launch link. There is no queue migration or preemption.
* ACEs and their resident slots take turns. The HWS searches for a
  work-group that fits a local CU and reserves its resources before issue.
* All ACEs on one XCD share the original per-XCD issue limit.
  The minimum interval in cycles is the larger of `MinWGCycles` and
  `ceil(waves × WaveCycles / WavesPerPeriod)`. Other XCDs issue independently.

These slots track admitted launches. The driver still submits launch
metadata to the CP. The model does not yet fetch AQL packets from a
memory-backed ring. CP progress counters update at partition boundaries.
