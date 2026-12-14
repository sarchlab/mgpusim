ROCM_PATH ?= /opt/rocm/core-10.2
ROCM_LLVM ?= $(ROCM_PATH)/lib/llvm/bin
ASFLAGS_GFX942 := -x assembler-with-cpp -nogpulib --target=amdgcn-amd-amdhsa -mcpu=gfx942

OBJECTS := strided_store.hsaco strided_store_nt.hsaco

.PHONY: all update-embedded clean
all: $(OBJECTS)

strided_store_nt.hsaco: POLICY := -DNON_TEMPORAL

$(OBJECTS): strided_store.S
	$(ROCM_LLVM)/clang $(ASFLAGS_GFX942) $(POLICY) -c $< -o $(@:.hsaco=.o)
	$(ROCM_LLVM)/ld.lld -shared $(@:.hsaco=.o) -o $@

update-embedded: all
	cp $(OBJECTS) ..

clean:
	$(RM) $(OBJECTS) $(OBJECTS:.hsaco=.o)
