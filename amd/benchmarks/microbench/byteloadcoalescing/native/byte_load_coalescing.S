// GPU Benchmarks tier1/byte_load_coalescing, revision 240422a3e7cf87ee5dcf5dd90c8d1de29d12a8a0.
#ifdef NON_TEMPORAL
#define BYTE_LOAD_POLICY nt
#else
#define BYTE_LOAD_POLICY
#endif

	.amdhsa_code_object_version 6
	.text
	.protected byte_load_coalescing
	.globl byte_load_coalescing
	.p2align 8
	.type byte_load_coalescing,@function
byte_load_coalescing:
	// s[0:1] = kernarg pointer; v0 = local work-item ID in the one workgroup.
	s_load_dwordx4 s[4:7], s[0:1], 0     // input and output base pointers
	s_load_dwordx2 s[8:9], s[0:1], 16    // byte stride and loop count
	v_and_b32 v1, 63, v0
	s_waitcnt lgkmcnt(0)
	v_mul_lo_u32 v1, s8, v1              // same offsets in every wave

	// Prime the exact addresses on this CU before any wave enters the loop.
	global_load_ubyte v2, v1, s[4:5] BYTE_LOAD_POLICY
	s_waitcnt vmcnt(0)
	s_barrier
	.p2alignl 6, 0xbf800000
.Lread:
	global_load_ubyte v3, v1, s[4:5] BYTE_LOAD_POLICY
	s_waitcnt vmcnt(0)
	v_add_u32 v2, v2, v3
	s_sub_u32 s9, s9, 1
	s_cmp_lg_u32 s9, 0
	s_cbranch_scc1 .Lread

	v_lshlrev_b32 v0, 2, v0
	global_store_dword v0, v2, s[6:7]
	s_endpgm
	.size byte_load_coalescing, .-byte_load_coalescing

	// Instruction-prefetch padding, as emitted by the gfx942 compiler.
	.p2alignl 6, 0xbf800000
	.fill 256, 4, 0xbf800000

	.section .rodata,"a",@progbits
	.p2align 6
	.amdhsa_kernel byte_load_coalescing
		.amdhsa_group_segment_fixed_size 0
		.amdhsa_private_segment_fixed_size 0
		.amdhsa_kernarg_size 280
		.amdhsa_user_sgpr_kernarg_segment_ptr 1
		.amdhsa_system_vgpr_workitem_id 0
		.amdhsa_next_free_vgpr 4
		.amdhsa_accum_offset 4
		.amdhsa_next_free_sgpr 10
	.end_amdhsa_kernel

	.amdgpu_metadata
---
amdhsa.version: [1, 2]
amdhsa.kernels:
  - .name: byte_load_coalescing
    .symbol: byte_load_coalescing.kd
    .args:
      - { .offset: 0, .size: 8, .value_kind: global_buffer, .address_space: global }
      - { .offset: 8, .size: 8, .value_kind: global_buffer, .address_space: global }
      - { .offset: 16, .size: 4, .value_kind: by_value }
      - { .offset: 20, .size: 4, .value_kind: by_value }
      - { .offset: 24, .size: 4, .value_kind: hidden_block_count_x }
      - { .offset: 28, .size: 4, .value_kind: hidden_block_count_y }
      - { .offset: 32, .size: 4, .value_kind: hidden_block_count_z }
      - { .offset: 36, .size: 2, .value_kind: hidden_group_size_x }
      - { .offset: 38, .size: 2, .value_kind: hidden_group_size_y }
      - { .offset: 40, .size: 2, .value_kind: hidden_group_size_z }
      - { .offset: 42, .size: 2, .value_kind: hidden_remainder_x }
      - { .offset: 44, .size: 2, .value_kind: hidden_remainder_y }
      - { .offset: 46, .size: 2, .value_kind: hidden_remainder_z }
      - { .offset: 64, .size: 8, .value_kind: hidden_global_offset_x }
      - { .offset: 72, .size: 8, .value_kind: hidden_global_offset_y }
      - { .offset: 80, .size: 8, .value_kind: hidden_global_offset_z }
      - { .offset: 88, .size: 2, .value_kind: hidden_grid_dims }
    .kernarg_segment_size: 280
    .kernarg_segment_align: 8
    .group_segment_fixed_size: 0
    .private_segment_fixed_size: 0
    .sgpr_count: 10
    .vgpr_count: 4
    .agpr_count: 0
    .wavefront_size: 64
    .max_flat_workgroup_size: 1024
    .uniform_work_group_size: 1
...
	.end_amdgpu_metadata
	.section ".note.GNU-stack","",@progbits
