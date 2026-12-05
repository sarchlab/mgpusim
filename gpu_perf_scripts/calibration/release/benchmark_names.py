"""Public benchmark names for historical hardware collection IDs."""

LEGACY_NAMES = {
    "cache_latency": "pointer_chasing_scalar",
    "cache_latency_vector": "pointer_chasing_vector",
    "strided_access": "strided_read",
    "strided_store": "strided_write",
    "vmem_group": "grouped_memory_access",
}


def canonical_name(name):
    return LEGACY_NAMES.get(name, name)
