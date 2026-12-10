// Assemble with llvm-mc -triple=amdgcn-amd-amdhsa -mcpu=gfx942 -filetype=obj
// -o host_copy.hsaco host_copy.s. No external references or absolute addresses.
// s[0:1] = kernarg pointer, s2 = workgroup id, v0 = local work-item id.
// Dispatch exactly one work-item per element, with 512 work-items per group.
.text
.macro copy name, wide
.p2align 8
.globl \name
.type \name,@function
\name:
  s_load_dwordx4 s[4:7], s[0:1], 0
  s_lshl_b32 s2, s2, 9
  v_add_u32_e32 v0, s2, v0
.if \wide
  v_lshlrev_b32_e32 v0, 4, v0
.endif
  s_waitcnt lgkmcnt(0)
.if \wide
  global_load_dwordx4 v[4:7], v0, s[4:5]
  s_waitcnt vmcnt(0)
  global_store_dwordx4 v0, v[4:7], s[6:7]
.else
  global_load_ubyte v4, v0, s[4:5]
  s_waitcnt vmcnt(0)
  global_store_byte v0, v4, s[6:7]
.endif
  s_waitcnt vmcnt(0)
  s_endpgm
.size \name, .-\name
.pushsection .rodata
.p2align 6
.amdhsa_kernel \name
  .amdhsa_user_sgpr_kernarg_segment_ptr 1
  .amdhsa_system_sgpr_workgroup_id_x 1
  .amdhsa_next_free_vgpr 8
  .amdhsa_next_free_sgpr 8
  .amdhsa_accum_offset 8
  .amdhsa_kernarg_size 16
.end_amdhsa_kernel
.popsection
.endm

copy host_copy_16, 1
copy host_copy_1, 0
