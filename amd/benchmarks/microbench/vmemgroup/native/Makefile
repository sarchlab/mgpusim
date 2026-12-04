ROCM_PATH ?= /opt/rocm/core-10.2
ROCM_LLVM ?= $(ROCM_PATH)/lib/llvm/bin
ASFLAGS_GFX942 := -x assembler-with-cpp -nogpulib --target=amdgcn-amd-amdhsa -mcpu=gfx942

OBJECTS := vmem_group.hsaco

.PHONY: all update-embedded clean
all: $(OBJECTS)

$(OBJECTS): vmem_group.S
	$(ROCM_LLVM)/clang $(ASFLAGS_GFX942) -c $< -o $(@:.hsaco=.o)
	$(ROCM_LLVM)/ld.lld -shared $(@:.hsaco=.o) -o $@

update-embedded: all
	cp $(OBJECTS) ..

clean:
	$(RM) $(OBJECTS) $(OBJECTS:.hsaco=.o)
