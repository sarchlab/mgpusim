ROCM_PATH ?= /opt/rocm/core-10.2
ROCM_LLVM ?= $(ROCM_PATH)/lib/llvm/bin
ASFLAGS_GFX942 := -x assembler-with-cpp -nogpulib --target=amdgcn-amd-amdhsa -mcpu=gfx942

OBJECTS := strided_access.hsaco strided_access_nt.hsaco strided_access_buffer.hsaco strided_access_buffer_nt.hsaco strided_access_page.hsaco strided_access_page_nt.hsaco \
    strided_access_tile.hsaco strided_access_tile_interleave.hsaco

.PHONY: all update-embedded clean
all: $(OBJECTS)

strided_access_nt.hsaco strided_access_buffer_nt.hsaco strided_access_page_nt.hsaco: POLICY := -DNON_TEMPORAL
strided_access_buffer.hsaco strided_access_buffer_nt.hsaco: ADDRESSING := -DBUFFER_LOAD

strided_access_page.hsaco strided_access_page_nt.hsaco: ADDRESSING := -DPAGE_LOAD

strided_access_tile.hsaco: ADDRESSING := -DTILE
strided_access_tile_interleave.hsaco: ADDRESSING := -DTILE -DTILE_INTERLEAVE

$(OBJECTS): strided_access.S ../../stridedtile/strided_tile.inc
	$(ROCM_LLVM)/clang $(ASFLAGS_GFX942) $(POLICY) $(ADDRESSING) -c $< -o $(@:.hsaco=.o)
	$(ROCM_LLVM)/ld.lld -shared $(@:.hsaco=.o) -o $@

update-embedded: all
	cp $(OBJECTS) ..

clean:
	$(RM) $(OBJECTS) $(OBJECTS:.hsaco=.o)
