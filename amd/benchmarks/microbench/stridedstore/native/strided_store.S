#ifdef TILE
#define SGPRS 13
#include "../../stridedtile/strided_tile.inc"
#else
#define SGPRS 9
#endif

#ifdef NON_TEMPORAL
#define STORE_POLICY nt
#else
#define STORE_POLICY
#endif

	.amdhsa_code_object_version 6
	.text
	.protected strided_store
	.globl strided_store
	.p2align 8
	.type strided_store,@function
strided_store:
	// s[0:1] = kernarg pointer; v0 = local work-item ID in the one workgroup.
	s_load_dwordx4 s[4:7], s[0:1], 0     // base pointer, lane stride, wave pitch
#ifdef TILE
	s_load_dwordx2 s[8:9], s[0:1], 16   // count and log2(width)
#else
	s_load_dword s8, s[0:1], 16          // loop count
#endif
	v_and_b32 v1, 63, v0                 // lane within the wave
	v_lshrrev_b32 v2, 6, v0              // wave within the workgroup
	s_waitcnt lgkmcnt(0)
#ifdef TILE
	tile_offset v3, v0, v1, s6, s9
#else
	v_mul_lo_u32 v3, s6, v1
#endif
	v_mul_lo_u32 v2, s7, v2
	v_add_u32 v2, v2, v3                 // byte offset = wave * pitch + lane * stride
	v_lshlrev_b32 v1, 16, v1             // first value = lane << 16; each round adds 1

	// gfx942 has no separate store counter: vmcnt also counts vector stores,
	// so each wave has at most one store instruction outstanding.
	.p2alignl 6, 0xbf800000
.Lwrite:
	global_store_dword v2, v1, s[4:5] STORE_POLICY
	s_sub_u32 s8, s8, 1
	s_cmp_lg_u32 s8, 0
	s_waitcnt vmcnt(0)
	v_add_u32 v1, 1, v1
	s_cbranch_scc1 .Lwrite

	s_endpgm
	.size strided_store, .-strided_store

	// Instruction-prefetch padding, as emitted by the gfx942 compiler.
	.p2alignl 6, 0xbf800000
	.fill 256, 4, 0xbf800000

	.section .rodata,"a",@progbits
	.p2align 6
	.amdhsa_kernel strided_store
		.amdhsa_group_segment_fixed_size 0
		.amdhsa_private_segment_fixed_size 0
		.amdhsa_kernarg_size 280
		.amdhsa_user_sgpr_kernarg_segment_ptr 1
		.amdhsa_system_vgpr_workitem_id 0
		.amdhsa_next_free_vgpr 4
		.amdhsa_accum_offset 4
		.amdhsa_next_free_sgpr SGPRS
	.end_amdhsa_kernel

	.amdgpu_metadata
---
amdhsa.version: [1, 2]
amdhsa.kernels:
  - .name: strided_store
    .symbol: strided_store.kd
    .args:
      - { .offset: 0, .size: 8, .value_kind: global_buffer, .address_space: global }
      - { .offset: 8, .size: 4, .value_kind: by_value }
      - { .offset: 12, .size: 4, .value_kind: by_value }
      - { .offset: 16, .size: 4, .value_kind: by_value }
#ifdef TILE
      - { .offset: 20, .size: 4, .value_kind: by_value }
#endif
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
    .sgpr_count: SGPRS
    .vgpr_count: 4
    .agpr_count: 0
    .wavefront_size: 64
    .max_flat_workgroup_size: 1024
    .uniform_work_group_size: 1
...
	.end_amdgpu_metadata
	.section ".note.GNU-stack","",@progbits
