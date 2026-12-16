# Device-to-device bandwidth on MI355X

The MI355X simulator uses **an approximation of the HIP runtime copy
kernel**. The measured `hipMemcpy` launches identify
`__amd_rocclr_copyBuffer` but do not include its code object. The simulator
builds the [existing ROCclr port](native/memory_bandwidth.cl) for gfx950.
Its bytes and instruction mix cannot be verified against the runtime image.
The [hardware reference](../../../../gpu_perf_scripts/calibration/mi355x/)
therefore keeps the 13 copies separate from its HIP source and ISA audit.

Each workgroup has 512 threads. The MI355X trace caps the grid at 256
groups, compared with 304 on MI300X. Both devices launch 65,536 threads
for 1 MiB and 131,072 for 2 MiB. From 4 through 4,096 MiB, MI355X launches
131,072 threads and MI300X launches 155,648. The grid size also supplies
the kernel's `next_chunk` stride.

To reproduce the gfx950 object, run from this directory with the same
ROCm 7.2.4 image used for the MI355X HIP objects.

```sh
image=rocm/dev-ubuntu-24.04@sha256:bdc8e61026cbb844ede93d44d2c50055f51ebb2041906b60182bf3bee3139054
docker run --rm --network none --platform linux/amd64 -v "$PWD:/work:ro" -w /work \
  "$image" bash -ec '
    /opt/rocm/llvm/bin/clang --target=amdgcn-amd-amdhsa -mcpu=gfx950 \
      -x cl -cl-std=CL2.0 -O3 -nogpulib native/memory_bandwidth.cl -o /tmp/copy.hsaco
    cmp /tmp/copy.hsaco kernels_gfx950.hsaco
    sha256sum /tmp/copy.hsaco
  '
```

Expected SHA-256 is `0b6d6b69d809e8cc827ff6b184948a9ff923e5dc798d59bdf78d427e1a92342d`.
Run `go test -run TestDeviceCopyImageAndGrid` to check both images, the
argument segment size and the grid stride for the full sweep.
