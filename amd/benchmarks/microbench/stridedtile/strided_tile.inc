// Inputs are the physical lane and the row stride and log2(width).
// dst, tmp and lane must be different VGPRs. Clobbers s12.
.macro tile_offset dst, tmp, lane, row_stride, shift
#ifdef TILE_INTERLEAVE
    // Rotate the low four lane bits right once within each SIMD16.
    v_and_b32 \tmp, 1, \lane
    v_lshlrev_b32 \tmp, 3, \tmp
    v_and_b32 \dst, 14, \lane
    v_lshrrev_b32 \dst, 1, \dst
    v_or_b32 \dst, \tmp, \dst
    v_and_b32 \tmp, 48, \lane
    v_or_b32 \dst, \tmp, \dst
#else
    v_and_b32 \dst, 63, \lane
#endif
    s_lshl_b32 s12, 1, \shift
    s_sub_u32 s12, s12, 1
    v_lshrrev_b32 \tmp, \shift, \dst
    v_mul_lo_u32 \tmp, \row_stride, \tmp
    v_and_b32 \dst, s12, \dst
    v_lshlrev_b32 \dst, 2, \dst
    v_add_u32 \dst, \tmp, \dst
.endm
