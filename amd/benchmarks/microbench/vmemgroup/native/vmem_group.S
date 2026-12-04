/* Every active lane in an instruction accesses the same dword.
 * Ring size is 512 KiB; group starts are 0 or 8 KiB aligned. A group spans
 * at most 63*128 + 4 bytes, so no group crosses the end of the ring. */
.amdhsa_code_object_version 6

.macro group_kernel op, k
    .text
    .p2align 8
    .globl vmem_\op\()_k\k
    .protected vmem_\op\()_k\k
    .type vmem_\op\()_k\k,@function
vmem_\op\()_k\k:
    s_load_dwordx4 s[4:7], s[0:1], 0  // data and readback buffer pointers
    s_load_dwordx2 s[8:9], s[0:1], 16 // N and instruction stride (bytes)
    s_load_dword s11, s[0:1], 24       // group stride (bytes)
    v_mov_b32 v4, 0
    s_mov_b32 s10, 0                  // group base offset in the ring
    .ifc \op,store
    v_mov_b32 v1, 1                   // all lanes write g+1
    .endif
    s_waitcnt lgkmcnt(0)
    .set slot, 1
    .rept \k-1
    v_add_u32 v[4+slot], s9, v[3+slot]
    .set slot, slot+1
    .endr

    .p2alignl 6, 0xbf800000            // align group entry, pad with s_nop 0
.Lgroup_\op\k:
    s_add_u32 s12, s4, s10
    s_addc_u32 s13, s5, 0
    .set slot, 0
    .rept \k
    .ifc \op,load
    global_load_dword v[68+slot], v[4+slot], s[12:13]
    .else
    global_store_dword v[4+slot], v1, s[12:13]
    .endif
    .set slot, slot+1
    .endr
    s_waitcnt vmcnt(0)
    .ifc \op,store
    v_add_u32 v1, 1, v1
    .endif
    s_add_u32 s10, s10, s11
    s_and_b32 s10, s10, 0x7ffff
    s_sub_u32 s8, s8, 1
    s_cmp_lg_u32 s8, 0
    s_cbranch_scc1 .Lgroup_\op\k
    .ifc \op,load
    // Export every final destination once, outside the group loop.
    s_mov_b32 s10, (4*\k)
    v_mul_lo_u32 v1, s10, v0
    .set slot, 0
    .rept \k
    global_store_dword v1, v[68+slot], s[6:7] offset:(4*slot)
    .set slot, slot+1
    .endr
    s_waitcnt vmcnt(0)
    .endif
    s_endpgm
    .size vmem_\op\()_k\k, .-vmem_\op\()_k\k
    .section .rodata,"a",@progbits
    .p2align 6
    .amdhsa_kernel vmem_\op\()_k\k
        .amdhsa_group_segment_fixed_size 0
        .amdhsa_private_segment_fixed_size 0
        .amdhsa_kernarg_size 288
        .amdhsa_user_sgpr_kernarg_segment_ptr 1
        .amdhsa_system_vgpr_workitem_id 0
        .amdhsa_next_free_vgpr 132
        .amdhsa_accum_offset 132
        .amdhsa_next_free_sgpr 14
    .end_amdhsa_kernel
.endm

.irp k,1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,32,64
    group_kernel load, \k
    group_kernel store, \k
.endr
.text
.p2alignl 6, 0xbf800000
.fill 256, 4, 0xbf800000

#define META(NAME) { .name: NAME, .symbol: NAME.kd, .args: [ \
  { .offset: 0, .size: 8, .value_kind: global_buffer, .address_space: global }, \
  { .offset: 8, .size: 8, .value_kind: global_buffer, .address_space: global }, \
  { .offset: 16, .size: 4, .value_kind: by_value }, \
  { .offset: 20, .size: 4, .value_kind: by_value }, \
  { .offset: 24, .size: 4, .value_kind: by_value }, \
  { .offset: 32, .size: 4, .value_kind: hidden_block_count_x }, \
  { .offset: 36, .size: 4, .value_kind: hidden_block_count_y }, \
  { .offset: 40, .size: 4, .value_kind: hidden_block_count_z }, \
  { .offset: 44, .size: 2, .value_kind: hidden_group_size_x }, \
  { .offset: 46, .size: 2, .value_kind: hidden_group_size_y }, \
  { .offset: 48, .size: 2, .value_kind: hidden_group_size_z }, \
  { .offset: 50, .size: 2, .value_kind: hidden_remainder_x }, \
  { .offset: 52, .size: 2, .value_kind: hidden_remainder_y }, \
  { .offset: 54, .size: 2, .value_kind: hidden_remainder_z }, \
  { .offset: 72, .size: 8, .value_kind: hidden_global_offset_x }, \
  { .offset: 80, .size: 8, .value_kind: hidden_global_offset_y }, \
  { .offset: 88, .size: 8, .value_kind: hidden_global_offset_z }, \
  { .offset: 96, .size: 2, .value_kind: hidden_grid_dims } ], \
  .kernarg_segment_size: 288, .kernarg_segment_align: 8, \
  .group_segment_fixed_size: 0, .private_segment_fixed_size: 0, \
  .sgpr_count: 14, .vgpr_count: 132, .agpr_count: 0, .wavefront_size: 64, \
  .max_flat_workgroup_size: 64, .uniform_work_group_size: 1 }
#define PAIR(K) META(vmem_load_k##K), META(vmem_store_k##K)
.amdgpu_metadata
---
amdhsa.version: [1, 2]
amdhsa.kernels: [ PAIR(1), PAIR(2), PAIR(3), PAIR(4), PAIR(5), PAIR(6), PAIR(7), PAIR(8), PAIR(9), PAIR(10), PAIR(11), PAIR(12), PAIR(13), PAIR(14), PAIR(15), PAIR(16), PAIR(32), PAIR(64) ]
...
.end_amdgpu_metadata
.section ".note.GNU-stack","",@progbits
