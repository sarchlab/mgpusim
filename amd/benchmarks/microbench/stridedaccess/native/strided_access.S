#ifdef TILE
#include "../../stridedtile/strided_tile.inc"
#endif

#ifdef NON_TEMPORAL
#define LOAD_POLICY nt
#else
#define LOAD_POLICY
#endif

// Buffer and page modes both need 32 bytes of explicit arguments.
#if defined(BUFFER_LOAD) || defined(PAGE_LOAD) || defined(TILE)
#define ABI(global_value, buffer_value) buffer_value
#else
#define ABI(global_value, buffer_value) global_value
#endif

	.amdhsa_code_object_version 6
	.text
	.protected strided_access
	.globl strided_access
	.p2align 8
	.type strided_access,@function
strided_access:
	// s[0:1] = kernarg pointer; v0 = local work-item ID within the workgroup.
#ifdef BUFFER_LOAD
	s_load_dwordx4 s[12:15], s[0:1], 0   // buffer resource descriptor
	s_load_dwordx2 s[6:7], s[0:1], 16    // output base
	s_load_dwordx2 s[8:9], s[0:1], 24    // record index step and loop count
#else
	s_load_dwordx4 s[4:7], s[0:1], 0     // input and output base pointers
	s_load_dwordx2 s[8:9], s[0:1], 16    // byte stride and loop count
#endif
#if defined(PAGE_LOAD) || defined(TILE)
	// s2 is workgroup_id_x. Groups read the same input but write separate results.
	s_load_dwordx2 s[10:11], s[0:1], 24  // wave pitch, group width (tile: log2 width)
	v_lshrrev_b32 v2, 6, v0
#endif
	v_and_b32 v1, 63, v0
	s_waitcnt lgkmcnt(0)
#ifdef TILE
	tile_offset v1, v3, v0, s8, s11
#else
	v_mul_lo_u32 v1, s8, v1              // per-lane byte offset (global) or record index (buffer)
#endif

#if defined(PAGE_LOAD) || defined(TILE)
	v_mul_lo_u32 v2, s10, v2
	v_add_u32 v1, v1, v2
#endif
	v_mov_b32 v2, 0                      // start without a priming load
	.p2alignl 6, 0xbf800000
.Lread:
#ifdef BUFFER_LOAD
	buffer_load_dword v3, v1, s[12:15], 0 idxen LOAD_POLICY
#else
	global_load_dword v3, v1, s[4:5] LOAD_POLICY
#endif
	s_sub_u32 s9, s9, 1
	s_cmp_lg_u32 s9, 0
	s_waitcnt vmcnt(0)
	v_add_u32 v2, v2, v3
	s_cbranch_scc1 .Lread

#ifdef PAGE_LOAD
	s_mul_i32 s11, s11, s2
	v_add_u32 v0, s11, v0
#endif
	v_lshlrev_b32 v0, 2, v0
	global_store_dword v0, v2, s[6:7]
	s_endpgm
	.size strided_access, .-strided_access

	// Instruction-prefetch padding, as emitted by the gfx942 compiler.
	.p2alignl 6, 0xbf800000
	.fill 256, 4, 0xbf800000

	.section .rodata,"a",@progbits
	.p2align 6
	.amdhsa_kernel strided_access
		.amdhsa_group_segment_fixed_size 0
		.amdhsa_private_segment_fixed_size 0
		.amdhsa_kernarg_size ABI(280, 288)
		.amdhsa_user_sgpr_kernarg_segment_ptr 1
#ifdef PAGE_LOAD
		.amdhsa_system_sgpr_workgroup_id_x 1
#endif
		.amdhsa_system_vgpr_workitem_id 0
		.amdhsa_next_free_vgpr 4
		.amdhsa_accum_offset 4
		.amdhsa_next_free_sgpr ABI(10, 16)
	.end_amdhsa_kernel

	.amdgpu_metadata
---
amdhsa.version: [1, 2]
amdhsa.kernels:
  - .name: strided_access
    .symbol: strided_access.kd
    .args:
#ifdef BUFFER_LOAD
      - { .offset: 0, .size: 16, .value_kind: by_value }
#else
      - { .offset: 0, .size: 8, .value_kind: global_buffer, .address_space: global }
#endif
#if defined(PAGE_LOAD) || defined(TILE)
      - { .offset: 8, .size: 8, .value_kind: global_buffer, .address_space: global }
      - { .offset: 16, .size: 4, .value_kind: by_value }
      - { .offset: 20, .size: 4, .value_kind: by_value }
      - { .offset: 24, .size: 4, .value_kind: by_value }
      - { .offset: 28, .size: 4, .value_kind: by_value }
#else
      - { .offset: ABI(8, 16), .size: 8, .value_kind: global_buffer, .address_space: global }
      - { .offset: ABI(16, 24), .size: 4, .value_kind: by_value }
      - { .offset: ABI(20, 28), .size: 4, .value_kind: by_value }
#endif
      - { .offset: ABI(24, 32), .size: 4, .value_kind: hidden_block_count_x }
      - { .offset: ABI(28, 36), .size: 4, .value_kind: hidden_block_count_y }
      - { .offset: ABI(32, 40), .size: 4, .value_kind: hidden_block_count_z }
      - { .offset: ABI(36, 44), .size: 2, .value_kind: hidden_group_size_x }
      - { .offset: ABI(38, 46), .size: 2, .value_kind: hidden_group_size_y }
      - { .offset: ABI(40, 48), .size: 2, .value_kind: hidden_group_size_z }
      - { .offset: ABI(42, 50), .size: 2, .value_kind: hidden_remainder_x }
      - { .offset: ABI(44, 52), .size: 2, .value_kind: hidden_remainder_y }
      - { .offset: ABI(46, 54), .size: 2, .value_kind: hidden_remainder_z }
      - { .offset: ABI(64, 72), .size: 8, .value_kind: hidden_global_offset_x }
      - { .offset: ABI(72, 80), .size: 8, .value_kind: hidden_global_offset_y }
      - { .offset: ABI(80, 88), .size: 8, .value_kind: hidden_global_offset_z }
      - { .offset: ABI(88, 96), .size: 2, .value_kind: hidden_grid_dims }
    .kernarg_segment_size: ABI(280, 288)
    .kernarg_segment_align: ABI(8, 16)
    .group_segment_fixed_size: 0
    .private_segment_fixed_size: 0
    .sgpr_count: ABI(10, 16)
    .vgpr_count: 4
    .agpr_count: 0
    .wavefront_size: 64
    .max_flat_workgroup_size: 1024
    .uniform_work_group_size: 1
...
	.end_amdgpu_metadata
	.section ".note.GNU-stack","",@progbits
