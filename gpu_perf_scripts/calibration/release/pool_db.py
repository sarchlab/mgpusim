"""Short, retry-safe transactions against pool.sql and the report ingest API."""

from collections import namedtuple
import random
import time
import uuid

from psycopg.types.json import Json

import pool_plan
import report_db
import workflow

MAX_ATTEMPTS = 3
GUARD = 5 * 60
FULL = 340 * 60
MIN_START = 60
Task = namedtuple("Task", "series position index token cause seconds_left full_budget estimate",
                  defaults=[None])
LEASE = "interval '15 minutes'"


def seed(db, key, selected, version, revision, rounds, *, allow_completed=False):
    rows = list(pool_plan.tasks(selected))
    manifest = pool_plan.digest([rows, rounds])
    series = list(selected.values())
    device = series[0].get("device", "mi300x")
    logical = key.removeprefix(f"mgpusim-{device}-")
    try:
        # Keep the outer transaction usable if the writer reports a completed
        # device on a dual-device retry. Ingest cannot read cr.runs directly.
        with db.transaction():
            db.execute("SELECT cr.open_run(%s,%s,%s,%s,'mgpusim',%s,%s)", (
                key, Json(workflow.report_header(version, revision, device)),
                Json(workflow.benchmark_definitions(series)), Json(workflow.queued_progress(series)),
                logical, device.upper()))
    except report_db.psycopg.errors.ObjectNotInPrerequisiteState as error:
        if not allow_completed or error.diag.message_primary != f'run "{key}" is completed':
            raise
        drained = db.execute("""
            SELECT count(*)=%s AND bool_and(outcome IS NOT NULL AND lease IS NULL)
            FROM mi300x.task JOIN mi300x.pool USING (run_key)
            WHERE run_key=%s AND revision=%s AND manifest=%s AND closed
        """, (len(rows), key, revision, manifest)).fetchone()[0]
        if not drained:
            raise
        return 0
    inserted = db.execute("""
        INSERT INTO mi300x.pool(run_key,revision,manifest,deadline)
        VALUES (%s,%s,%s,now()+%s*interval '6 hours') ON CONFLICT DO NOTHING
    """, (key, revision, manifest, rounds))
    if not inserted.rowcount:
        saved = db.execute("SELECT revision, manifest, closed FROM mi300x.pool WHERE run_key=%s",
                           (key,)).fetchone()
        if saved != (revision, manifest, False):
            raise ValueError("Cannot change or restart an existing pool")
        return summary(db, key)[1]
    history = dict(db.execute("""
        SELECT fingerprint, avg(seconds) FROM mi300x.task
        WHERE outcome='complete' GROUP BY fingerprint
    """))
    with db.cursor().copy("""
        COPY mi300x.task(run_key,series,position,case_index,fingerprint,family,axes,
                         breadth,sample,estimate,ready_at) FROM STDIN
    """) as copy:
        now = workflow.timestamp()
        for row in rows:
            sample = selected[row[0]]["sample"]
            estimate = history.get(row[3], 900 if sample in workflow.FAST_SAMPLES else None)
            copy.write_row((key, *row, sample, estimate, now if row[1] == 0 else None))
    return len(selected)


def pool_revision(db, key, *, allow_closed=False):
    row = db.execute("SELECT revision FROM mi300x.pool WHERE run_key=%s AND (%s OR NOT closed)",
                     (key, allow_closed)).fetchone()
    return row[0] if row else None


def expire(db, key):
    # A lab lease may span multiple hosted rounds.
    db.execute("""
        UPDATE mi300x.task SET token=NULL,lease=NULL
        WHERE run_key=%s AND lease IS NOT NULL AND lease<=now()
    """, (key,))


def hosted_weights(db, keys, remaining, exclude):
    # Count configurations, including future positions in an ordered series.
    # The actual claim still requires ready_at and a lockable head.
    excluded = Json({key: list(exclude.get(key, ())) for key in keys})
    return dict(db.execute("""
        WITH budgets AS (
            SELECT run_key, least(%s, extract(epoch FROM deadline-now())-%s) AS budget
            FROM mi300x.pool WHERE run_key=ANY(%s) AND NOT closed
        )
        SELECT run_key, count(*) FROM mi300x.task t JOIN budgets USING (run_key)
        WHERE budget>%s AND outcome IS NULL AND attempts<%s AND NOT lab_only
          AND (lease IS NULL OR lease<=now())
          AND (cause IS NOT NULL OR (
               NOT ((%s::jsonb -> t.run_key) ? t.sample)
               AND (budget>=%s OR (NOT needs_full AND (estimate IS NULL OR estimate<budget)))))
        GROUP BY run_key
    """, (remaining, GUARD, list(keys), MIN_START, MAX_ATTEMPTS, excluded, FULL)))


def claim_hosted(keys, remaining, *, oldest=False, exclude=None, rng=random):
    """Select once per acquisition, outside the replay-safe lease transaction."""
    deadline = time.monotonic() + remaining
    exclude = exclude or {}
    order = list(keys)
    if len(order) > 1:
        counts = report_db.transaction(
            lambda db: hosted_weights(db, order, remaining, exclude), deadline=deadline)
        if not counts:
            return None
        first = rng.choices(order, weights=[counts.get(key, 0) for key in order])[0]
        order = [first] + [key for key in order if key != first]

    failure = None
    for key in order:
        left = deadline - time.monotonic()
        if left <= MIN_START:
            break
        try:
            task = claim(key, left, oldest=oldest, exclude=exclude.get(key, ()))
        except report_db.psycopg.Error as error:
            # After the fixed-token retries, a connection failure can still
            # mean an unknown commit. Never claim a second task in that case.
            if report_db.retryable(error):
                raise
            print(f"::warning::{key} claim unavailable: {error}", flush=True)
            failure = error
            continue
        if task:
            return key, task
    if failure:
        raise failure
    return None


def claim(key, remaining, *, oldest=False, exclude=(), lab=False):
    claimed = claim_batch(key, remaining, 1, oldest=oldest, exclude=exclude, lab=lab)
    return claimed[0] if claimed else None


def claim_batch(key, remaining, count, *, lab, oldest=False, exclude=(), retry_limit=None, pack=None):
    """Take a bounded batch under one snapshot and keep tokens local.

    An optional pure packer groups a subset of candidates. Replaying that
    subset after a lost commit reply must preserve every leased task.
    """
    if count <= 0:
        return []
    tokens = [uuid.uuid4() for _ in range(count)]

    # Use a stable token across transaction retries, including lost COMMIT replies.
    def take(db):
        expire(db, key)
        saved = db.execute("""
            SELECT series,position,case_index,token,cause,estimate FROM mi300x.task
            WHERE run_key=%s AND token=ANY(%s::uuid[]) AND lease>now()
        """, (key, tokens)).fetchall()
        left = db.execute("""
            SELECT extract(epoch FROM deadline-clock_timestamp()) FROM mi300x.pool
            WHERE run_key=%s AND NOT closed FOR SHARE
        """, (key,)).fetchone()
        if not left or (not lab and left[0] <= GUARD + MIN_START):
            return []
        available = remaining if lab else min(remaining, float(left[0])-GUARD)
        full = lab or available >= FULL
        seconds_left = remaining if lab else float(left[0])
        if saved:
            by_token = {row[3]: Task(*row[:-1], seconds_left, full, row[-1])
                        for row in saved}
            tasks = [by_token[token] for token in tokens if token in by_token]
            return pack(tasks) if pack else tasks
        order = "ready_at" if oldest else "breadth, needs_full DESC, estimate, ready_at"
        if lab:
            order = "lab_only DESC, " + order
        query = f"""
            SELECT series,position,case_index,cause,estimate FROM mi300x.task
            WHERE run_key=%s AND ready_at IS NOT NULL AND lease IS NULL
              AND outcome IS NULL AND attempts<%s
              AND (%s OR NOT lab_only)
              AND (cause IS NOT NULL OR sample <> ALL(%s::text[]))
              AND (%s OR cause IS NOT NULL OR
                   (NOT needs_full AND (estimate IS NULL OR estimate<%s)))
            ORDER BY {order} LIMIT %s FOR UPDATE SKIP LOCKED
        """
        params = (key, MAX_ATTEMPTS, lab, list(exclude), full, available, count)
        if pack:
            # Look ahead while locked, but charge and lease only configurations
            # that actually fit this dispatch. Never hoard the rest of a queue.
            tasks = [Task(s, pos, idx, token, cause, seconds_left, full, estimate)
                     for (s, pos, idx, cause, estimate), token in zip(db.execute(query, params), tokens)]
            groups = pack(tasks)
            selected = [task for group in groups for task in group]
            if selected:
                db.execute(f"""
                    UPDATE mi300x.task t SET token=q.token,lease=clock_timestamp()+{LEASE},
                                            attempts=attempts+1
                    FROM unnest(%s::integer[],%s::integer[],%s::uuid[]) q(series,position,token)
                    WHERE t.run_key=%s AND t.series=q.series AND t.position=q.position
                """, ([t.series for t in selected], [t.position for t in selected],
                      [t.token for t in selected], key))
            return groups
        # Keep the single-round-trip claim used by hosted and direct workers.
        saved = db.execute(f"""
            WITH next AS ({query}), numbered AS (
                SELECT *, row_number() OVER () AS n FROM next
            )
            UPDATE mi300x.task t SET token=(%s::uuid[])[q.n],lease=clock_timestamp()+{LEASE},
                                    attempts=attempts+1
            FROM numbered q WHERE t.run_key=%s AND t.series=q.series AND t.position=q.position
            RETURNING t.series,t.position,t.case_index,t.token,t.cause,t.estimate
        """, (*params, tokens, key)).fetchall()
        return [Task(*row[:-1], seconds_left, full, row[-1]) for row in saved]

    return report_db.transaction(take, deadline=time.monotonic()+min(remaining, retry_limit or remaining))


def owned_batch(db, key, tokens):
    return {row[0] for row in db.execute("""
        SELECT token FROM mi300x.task WHERE run_key=%s
          AND token=ANY(%s::uuid[]) AND lease>clock_timestamp()
    """, (key, tokens))}


def renew_batch(db, key, tokens):
    """Fence both queued and running tasks. Never revive an expired lease."""
    return {row[0] for row in db.execute(f"""
        UPDATE mi300x.task t SET lease=clock_timestamp()+{LEASE}
        FROM mi300x.pool p
        WHERE p.run_key=%s AND NOT p.closed AND t.run_key=p.run_key
          AND t.token=ANY(%s::uuid[]) AND t.lease>clock_timestamp()
        RETURNING t.token
    """, (key, tokens))}


def heartbeat(db, key, task):
    return db.execute(f"""
        UPDATE mi300x.task SET lease=clock_timestamp()+{LEASE}
        WHERE run_key=%s AND token=%s AND lease>clock_timestamp()
    """, (key, task.token)).rowcount == 1


def abandon(db, key, task, *, refund=False):
    abandon_batch(db, key, [task], refund=refund)


def abandon_batch(db, key, tasks, *, refund=False):
    # An ambiguous commit or a lease handoff must not affect a new owner.
    db.execute("""
        UPDATE mi300x.task SET token=NULL, lease=NULL, attempts=attempts-%s
        WHERE run_key=%s AND token=ANY(%s::uuid[]) AND outcome IS NULL
    """, (int(refund), key, [t.token for t in tasks]))


def defer(db, key, task, *, lab_only=False):
    # A short tail consumes no crash attempt. Only a fresh worker can retry.
    db.execute("""
        UPDATE mi300x.task SET token=NULL, lease=NULL, needs_full=true, lab_only=lab_only OR %s, attempts=attempts-1
        WHERE run_key=%s AND token=%s AND lease>clock_timestamp()
    """, (lab_only, key, task.token))


def finish(db, key, task, points, outcome, seconds):
    row = db.execute("""
        SELECT family,axes,outcome,lease>clock_timestamp() FROM mi300x.task
        WHERE run_key=%s AND token=%s FOR UPDATE
    """, (key, task.token)).fetchone()
    if row and row[2]:
        return True  # COMMIT succeeded and its acknowledgement was lost.
    if not row or not row[3]:
        return False
    family, axes = row[:2]
    db.execute("SELECT cr.put_points(%s,%s)", (key, Json(points)))
    db.execute("""
        UPDATE mi300x.task SET lease=NULL,outcome=%s,seconds=%s
        WHERE run_key=%s AND token=%s
    """, (outcome, seconds, key, task.token))
    if outcome == "timeout":
        cause = f"Pruned after full timeout at series {task.series}, x={axes[0]}, axes={axes}."
        db.execute("""
            UPDATE mi300x.task t SET cause=%s
            WHERE run_key=%s AND family=%s AND attempts=0 AND NOT needs_full AND cause IS NULL
              AND axes<>%s::bigint[] AND NOT EXISTS (
                  SELECT FROM unnest(t.axes,%s::bigint[]) a(candidate,limit_value)
                  WHERE candidate < limit_value)
        """, (cause, key, family, axes, axes))
    db.execute("""
        UPDATE mi300x.task SET ready_at=now()
        WHERE run_key=%s AND series=%s AND position=%s
    """, (key, task.series, task.position+1))
    return True


def finish_batch(db, key, records):
    """Publish one bounded chunk. Keep the existing timeout/pruning path."""
    if not db.execute("""
        SELECT 1 FROM mi300x.pool WHERE run_key=%s AND NOT closed FOR SHARE
    """, (key,)).fetchone():
        return
    normal = []
    for record in records:
        if record[2] == "timeout":
            finish(db, key, *record)
        else:
            normal.append(record)
    if not normal:
        return
    # Recheck after acquiring locks. Ignore previous commits and new owners.
    live = {token for token, owned in db.execute("""
        SELECT token, lease>clock_timestamp() FROM mi300x.task
        WHERE run_key=%s AND token=ANY(%s::uuid[]) AND outcome IS NULL
        ORDER BY series,position FOR UPDATE
    """, (key, [t.token for t, *_ in normal])) if owned}
    accepted = [r for r in normal if r[0].token in live]
    if not accepted:
        return
    tasks, points, outcomes, seconds = zip(*accepted)
    db.execute("SELECT cr.put_points(%s,%s)", (key, Json([p for group in points for p in group])))
    db.execute("""
        WITH done AS (
            UPDATE mi300x.task t SET lease=NULL,outcome=r.outcome,seconds=r.seconds
            FROM unnest(%s::uuid[],%s::text[],%s::real[]) r(token,outcome,seconds)
            WHERE t.run_key=%s AND t.token=r.token RETURNING t.series,t.position
        )
        UPDATE mi300x.task t SET ready_at=now() FROM done
        WHERE t.run_key=%s AND t.series=done.series AND t.position=done.position+1
    """, ([t.token for t in tasks], list(outcomes), list(seconds), key, key))


def summary(db, key, final=False):
    expire(db, key)
    rows = db.execute("""
        SELECT coalesce(outcome, CASE WHEN lease IS NOT NULL THEN 'running' WHEN attempts>=%s THEN 'exhausted'
                                      WHEN cause IS NOT NULL THEN 'pending_skip'
                                      ELSE 'queued' END), count(*),
               bool_or(ready_at IS NOT NULL)
        FROM mi300x.task WHERE run_key=%s GROUP BY 1
    """, (MAX_ATTEMPTS, key)).fetchall()
    counts = {kind: n for kind, n, _ in rows}
    active = db.execute("""
        SELECT count(*) FROM mi300x.task t JOIN mi300x.pool p USING(run_key)
        WHERE run_key=%s AND outcome IS NULL AND ready_at IS NOT NULL
          AND attempts<%s AND NOT closed AND NOT lab_only AND lease IS NULL
          AND deadline>now()+interval '1 second' * CASE WHEN needs_full THEN %s ELSE %s END
    """, (key, MAX_ATTEMPTS, FULL+GUARD, MIN_START+GUARD)).fetchone()[0]
    if final:
        # Use the same snapshot for leases and ready tasks. Successors of an
        # exhausted claim can stay queued indefinitely with no ready_at.
        if "running" in counts or any(ready and kind in ("queued", "pending_skip")
                                      for kind, _, ready in rows):
            counts["state"] = "running"
            return counts, active
        state = "failed" if "exhausted" in counts else "completed"
        if db.execute("UPDATE mi300x.pool SET closed=true WHERE run_key=%s AND NOT closed",
                      (key,)).rowcount:
            db.execute("SELECT cr.finish_run(%s,%s)", (key, state))
        counts["state"] = state
    return counts, active
