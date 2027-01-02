"""Readable names of the C++ kernels in this repository's code objects.

Workers compare them with the hardware trace, so a task does not depend on a
demangler being installed. Each value is the `c++filt` output for its key.
"""

KERNEL_SYMBOLS = {
    "_Z10nw_kernel1PKiPiiiii":
        "nw_kernel1(int const*, int*, int, int, int, int)",
    "_Z10nw_kernel2PKiPiiiiii":
        "nw_kernel2(int const*, int*, int, int, int, int, int)",
    "_Z11mean_kernelPKfPfii":
        "mean_kernel(float const*, float*, int, int)",
    "_Z11mm3_kernel1PKfS0_Pfiii":
        "mm3_kernel1(float const*, float const*, float*, int, int, int)",
    "_Z11mm3_kernel2PKfS0_Pfiii":
        "mm3_kernel2(float const*, float const*, float*, int, int, int)",
    "_Z11mm3_kernel3PKfS0_Pfiii":
        "mm3_kernel3(float const*, float const*, float*, int, int, int)",
    "_Z11mvt_kernel1PKfS0_Pfi":
        "mvt_kernel1(float const*, float const*, float*, int)",
    "_Z11mvt_kernel2PKfS0_Pfi":
        "mvt_kernel2(float const*, float const*, float*, int)",
    "_Z11srad_cuda_1PfS_S_S_S_S_iif":
        "srad_cuda_1(float*, float*, float*, float*, float*, float*, int, int, float)",
    "_Z11srad_cuda_2PfS_S_S_S_S_iiff":
        "srad_cuda_2(float*, float*, float*, float*, float*, float*, int, int, float, float)",
    "_Z12atax_kernel1PKfS0_Pfii":
        "atax_kernel1(float const*, float const*, float*, int, int)",
    "_Z12atax_kernel2PKfS0_Pfii":
        "atax_kernel2(float const*, float const*, float*, int, int)",
    "_Z12bicg_kernel1PKfS0_Pfii":
        "bicg_kernel1(float const*, float const*, float*, int, int)",
    "_Z12bicg_kernel2PKfS0_Pfii":
        "bicg_kernel2(float const*, float const*, float*, int, int)",
    "_Z12empty_kernelv":
        "empty_kernel()",
    "_Z12lud_diagonalPfii":
        "lud_diagonal(float*, int, int)",
    "_Z12lud_internalPfii":
        "lud_internal(float*, int, int)",
    "_Z12sgemm_kernelPKfS0_Pfiff":
        "sgemm_kernel(float const*, float const*, float*, int, float, float)",
    "_Z12syr2k_kernelPKfS0_Pfiiff":
        "syr2k_kernel(float const*, float const*, float*, int, int, float, float)",
    "_Z13FFT512_deviceI15HIP_vector_typeIdLj2EEdEvPT_":
        "void FFT512_device<HIP_vector_type<double, 2u>, double>(HIP_vector_type<double, 2u>*)",
    "_Z13FFT512_deviceI15HIP_vector_typeIfLj2EEfEvPT_":
        "void FFT512_device<HIP_vector_type<float, 2u>, float>(HIP_vector_type<float, 2u>*)",
    "_Z13conv3d_kernelPKfPfi":
        "conv3d_kernel(float const*, float*, int)",
    "_Z13lud_perimeterPfii":
        "lud_perimeter(float*, int, int)",
    "_Z13stddev_kernelPKfS0_Pfii":
        "stddev_kernel(float const*, float const*, float*, int, int)",
    "_Z14IFFT512_deviceI15HIP_vector_typeIdLj2EEdEvPT_":
        "void IFFT512_device<HIP_vector_type<double, 2u>, double>(HIP_vector_type<double, 2u>*)",
    "_Z14IFFT512_deviceI15HIP_vector_typeIfLj2EEfEvPT_":
        "void IFFT512_device<HIP_vector_type<float, 2u>, float>(HIP_vector_type<float, 2u>*)",
    "_Z14calculate_tempiPfS_S_iiiiffffff":
        "calculate_temp(int, float*, float*, float*, int, int, int, int, float, float, float, float, float, float)",
    "_Z14dynproc_kerneliPiS_S_iiii":
        "dynproc_kernel(int, int*, int*, int*, int, int, int, int)",
    "_Z14fdtd_update_exPfPKfii":
        "fdtd_update_ex(float*, float const*, int, int)",
    "_Z14fdtd_update_eyPfPKfiif":
        "fdtd_update_ey(float*, float const*, int, int, float)",
    "_Z14fdtd_update_hzPKfS0_Pfii":
        "fdtd_update_hz(float const*, float const*, float*, int, int)",
    "_Z15binomial_kernelPK10OptionDataPfi":
        "binomial_kernel(OptionData const*, float*, int)",
    "_Z15fetch_kernel_16Pfffi":
        "fetch_kernel_16(float*, float, float, int)",
    "_Z15fetch_kernel_32Pfffi":
        "fetch_kernel_32(float*, float, float, int)",
    "_Z15fetch_kernel_64Pfffi":
        "fetch_kernel_64(float*, float, float, int)",
    "_Z15fp16_fma_kernelP7__half2i":
        "fp16_fma_kernel(__half2*, int)",
    "_Z15fp32_fma_kernelPfi":
        "fp32_fma_kernel(float*, int)",
    "_Z15fp64_fma_kernelPdi":
        "fp64_fma_kernel(double*, int)",
    "_Z15jacobi2d_kernelPKfPfi":
        "jacobi2d_kernel(float const*, float*, int)",
    "_Z15kernel_gpu_cuda7par_str7dim_strP7box_strP11FOUR_VECTORPdS4_":
        "kernel_gpu_cuda(par_str, dim_str, box_str*, FOUR_VECTOR*, double*, FOUR_VECTOR*)",
    "_Z15mixbench_kernelPfii":
        "mixbench_kernel(float*, int, int)",
    "_Z15raytrace_kernelPhPK6Sphereiii":
        "raytrace_kernel(unsigned char*, Sphere const*, int, int, int)",
    "_Z15spmv_csr_kernelPKiS0_PKfS2_Pfi":
        "spmv_csr_kernel(int const*, int const*, float const*, float const*, float*, int)",
    "_Z15vectoradd_floatPfPKfS1_ii":
        "vectoradd_float(float*, float const*, float const*, int, int)",
    "_Z16fetch_kernel_128Pfffi":
        "fetch_kernel_128(float*, float, float, int)",
    "_Z16fetch_kernel_256Pfffi":
        "fetch_kernel_256(float*, float, float, int)",
    "_Z16fetch_kernel_512Pfffi":
        "fetch_kernel_512(float*, float, float, int)",
    "_Z16hotspot3d_kernelPKfPfS0_iN9hotspot3d12CoefficientsEf":
        "hotspot3d_kernel(float const*, float*, float const*, int, hotspot3d::Coefficients, float)",
    "_Z16int32_mad_kernelPjijj":
        "int32_mad_kernel(unsigned int*, int, unsigned int, unsigned int)",
    "_Z16normalize_kernelPfPKfS1_ii":
        "normalize_kernel(float*, float const*, float const*, int, int)",
    "_Z16smem_bw_conflictPfi":
        "smem_bw_conflict(float*, int)",
    "_Z16stencil2d_kernelPKfPfi":
        "stencil2d_kernel(float const*, float*, int)",
    "_Z17fetch_kernel_1024Pfffi":
        "fetch_kernel_1024(float*, float, float, int)",
    "_Z17fetch_kernel_2048Pfffi":
        "fetch_kernel_2048(float*, float, float, int)",
    "_Z17fetch_kernel_4096Pfffi":
        "fetch_kernel_4096(float*, float, float, int)",
    "_Z17fetch_kernel_8192Pfffi":
        "fetch_kernel_8192(float*, float, float, int)",
    "_Z17fir_filter_kernelPKfPfS0_ii":
        "fir_filter_kernel(float const*, float*, float const*, int, int)",
    "_Z18correlation_kernelPKfPfii":
        "correlation_kernel(float const*, float*, int, int)",
    "_Z18fetch_kernel_16384Pfffi":
        "fetch_kernel_16384(float*, float, float, int)",
    "_Z18fetch_kernel_32768Pfffi":
        "fetch_kernel_32768(float*, float, float, int)",
    "_Z18fetch_kernel_65536Pfffi":
        "fetch_kernel_65536(float*, float, float, int)",
    "_Z19bench_warmer_kernelPfyi":
        "bench_warmer_kernel(float*, unsigned long long, int)",
    "_Z19blackscholes_kernelPKfS0_S0_S0_fPfS1_i":
        "blackscholes_kernel(float const*, float const*, float const*, float const*, float, float*, float*, int)",
    "_Z19smem_bw_no_conflictPfi":
        "smem_bw_no_conflict(float*, int)",
    "_Z20convolution2D_kernelPKfPfii":
        "convolution2D_kernel(float const*, float*, int, int)",
    "_Z20jacobi2d_copy_kernelPKfPfi":
        "jacobi2d_copy_kernel(float const*, float*, int)",
    "_Z20pointer_chase_kernelPKjjmPj":
        "pointer_chase_kernel(unsigned int const*, unsigned int, unsigned long, unsigned int*)",
    "_Z21aes256_encrypt_kernelPhPKhi":
        "aes256_encrypt_kernel(unsigned char*, unsigned char const*, int)",
    "_Z21copy_variables_kerneliPKfPf":
        "copy_variables_kernel(int, float const*, float*)",
    "_Z21polybench_gemm_kernelPKfS0_Pfiff":
        "polybench_gemm_kernel(float const*, float const*, float*, int, float, float)",
    "_Z22bpnn_layerforward_CUDAPfS_S_S_ii":
        "bpnn_layerforward_CUDA(float*, float*, float*, float*, int, int)",
    "_Z24bpnn_adjust_weights_cudaPfiS_iS_S_":
        "bpnn_adjust_weights_cuda(float*, int, float*, int, float*, float*)",
    "_Z4fan1PfPKfii":
        "fan1(float*, float const*, int, int)",
    "_Z4fan2PKfPfS1_ii":
        "fan2(float const*, float*, float*, int, int)",
    "_Z9mm_kernelILb0EEvPKfS1_Pfiff":
        "void mm_kernel<false>(float const*, float const*, float*, int, float, float)",
    "_Z9mm_kernelILb1EEvPKfS1_Pfiff":
        "void mm_kernel<true>(float const*, float const*, float*, int, float, float)",
    "_Z9stencil3dPKfPfiiiff":
        "stencil3d(float const*, float*, int, int, int, float, float)",
    "_ZL37cuda_cutoff_potential_lattice6overlapiiP15HIP_vector_typeIfLj4EEfffPfi":
        "cuda_cutoff_potential_lattice6overlap(int, int, HIP_vector_type<float, 4u>*, float, float, float, float*, int)",
    "_ZN10cfd_device16rk_update_kernelEiiPfS0_S0_S0_":
        "cfd_device::rk_update_kernel(int, int, float*, float*, float*, float*)",
    "_ZN10cfd_device19compute_flux_kernelEiPiPfS1_S1_":
        "cfd_device::compute_flux_kernel(int, int*, float*, float*, float*)",
    "_ZN10cfd_device26compute_step_factor_kernelEiPfS0_S0_":
        "cfd_device::compute_step_factor_kernel(int, float*, float*, float*)",
    "_ZN3lbm25lbm_collide_stream_kernelEPKfPfNS_6LayoutE":
        "lbm::lbm_collide_stream_kernel(float const*, float*, lbm::Layout)",
}
