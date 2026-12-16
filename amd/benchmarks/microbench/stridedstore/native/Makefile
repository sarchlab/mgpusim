ROCM_PATH ?= /opt/rocm/core-10.2
ROCM_LLVM ?= $(ROCM_PATH)/lib/llvm/bin
ASFLAGS_GFX942 := -x assembler-with-cpp -nogpulib --target=amdgcn-amd-amdhsa -mcpu=gfx942

OBJECTS := strided_store.hsaco strided_store_nt.hsaco \
    strided_store_tile.hsaco strided_store_tile_interleave.hsaco

.PHONY: all update-embedded clean
all: $(OBJECTS)

strided_store_nt.hsaco: POLICY := -DNON_TEMPORAL

strided_store_tile.hsaco: ADDRESSING := -DTILE
strided_store_tile_interleave.hsaco: ADDRESSING := -DTILE -DTILE_INTERLEAVE

$(OBJECTS): strided_store.S ../../stridedtile/strided_tile.inc
	$(ROCM_LLVM)/clang $(ASFLAGS_GFX942) $(POLICY) $(ADDRESSING) -c $< -o $(@:.hsaco=.o)
	$(ROCM_LLVM)/ld.lld -shared $(@:.hsaco=.o) -o $@

update-embedded: all
	cp $(OBJECTS) ..

clean:
	$(RM) $(OBJECTS) $(OBJECTS:.hsaco=.o)
