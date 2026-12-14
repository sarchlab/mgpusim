"""Common validation and aggregation of Tier 3 BLAS dispatches."""

from statistics import median


def measurements(rows, keys, fixed_fields):
    samples = {key: {} for key in keys}
    for row in rows:
        key = (row["size"], *(row[field] for field in fixed_fields))
        rep, index = row["repetition"], row["launch"]
        if key not in samples or rep not in range(1, 8) or index < 1:
            raise ValueError(f"Unexpected dispatch at {key}, repetition {rep}, launch {index}")
        launches = samples[key].setdefault(rep, {})
        if index in launches:
            raise ValueError(f"Duplicate launch {index} at {key}, repetition {rep}")
        start, end = row["start_ns"], row["end_ns"]
        if not row["kernel"] or start < 0 or end <= start:
            raise ValueError(f"Invalid kernel or duration at {key}")
        grid, group = row["grid"], row["workgroup"]
        if len(grid) != 3 or len(group) != 3 or min(*grid, *group) <= 0:
            raise ValueError(f"Invalid geometry at {key}")
        launches[index] = ([row["kernel"], *grid, *group], end-start)
    return samples


def aggregate(key, repetitions):
    if len(repetitions) != 7:
        raise ValueError(f"Expected seven repetitions at {key}, got {len(repetitions)}")
    count = len(repetitions[1])
    indices = range(1, count+1)
    if not count or any(launches.keys() != set(indices) for launches in repetitions.values()):
        raise ValueError(f"Inconsistent launch indices at {key}")
    result = []
    for i in indices:
        signature = repetitions[1][i][0]
        if any(launches[i][0] != signature for launches in repetitions.values()):
            raise ValueError(f"Changed kernel or geometry at {key}, launch {i}")
        result.append([*signature, median(launches[i][1] for launches in repetitions.values())])
    return result


def make_series(rows, keys, sample, fixed_fields, first_case):
    series = {}
    for case, (key, samples) in enumerate(measurements(rows, keys, fixed_fields).items(), first_case):
        size, *fixed = key
        params = dict(zip(fixed_fields, fixed, strict=True))
        row = series.setdefault(tuple(fixed), dict(benchmark=sample, sample=sample, kind="library",
                                                  axis="size", parameters=params, cases=[]))
        args = [f"-size={size}"] + [f"-{name.replace('_', '-')}={value}" for name, value in params.items()]
        row["cases"].append(dict(case=case, x=size, args=args, clock_warmup="vector_add",
                                 repetitions=7, launches=aggregate(key, samples)))
    return list(series.values())
