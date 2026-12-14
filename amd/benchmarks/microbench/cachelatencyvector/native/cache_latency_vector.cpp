// Device kernel from sarchlab/gpu_benchmarks #211 (bf41ccd), tier1/cache_latency_vector.
#include <hip/hip_runtime.h>
#include <stdint.h>

// Each active lane carries the same byte offset from one load to the next.
extern "C" __global__ void vector_pointer_chase_kernel(
    const uint32_t *chain, uint32_t offset, uint32_t accesses, uint32_t *result)
{
#if defined(__HIP_DEVICE_COMPILE__)
#if !defined(__gfx942__)
#error "vector_pointer_chase_kernel requires gfx942"
#endif
    asm volatile(
        "1:\n\t"
        "global_load_dword %0, %0, %2\n\t"
        "s_waitcnt vmcnt(0)\n\t"
        "s_sub_u32 %1, %1, 1\n\t"
        "s_cmp_lg_u32 %1, 0\n\t"
        "s_cbranch_scc1 1b"
        : "+&v"(offset), "+&s"(accesses) : "s"(chain) : "scc", "memory");
    result[threadIdx.x] = offset;
#endif
}
