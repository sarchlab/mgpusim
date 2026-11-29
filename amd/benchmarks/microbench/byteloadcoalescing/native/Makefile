ROCM_PATH ?= /opt/rocm/core-10.2
ROCM_LLVM ?= $(ROCM_PATH)/lib/llvm/bin
ASFLAGS_GFX942 := -x assembler-with-cpp -nogpulib --target=amdgcn-amd-amdhsa -mcpu=gfx942

.PHONY: all update-embedded clean
all: byte_load_coalescing.hsaco byte_load_coalescing_nt.hsaco

byte_load_coalescing.o: byte_load_coalescing.S
	$(ROCM_LLVM)/clang $(ASFLAGS_GFX942) -c $< -o $@

byte_load_coalescing_nt.o: byte_load_coalescing.S
	$(ROCM_LLVM)/clang $(ASFLAGS_GFX942) -DNON_TEMPORAL -c $< -o $@

%.hsaco: %.o
	$(ROCM_LLVM)/ld.lld -shared $< -o $@

update-embedded: all
	cp byte_load_coalescing.hsaco byte_load_coalescing_nt.hsaco ..

clean:
	rm -f byte_load_coalescing.o byte_load_coalescing_nt.o byte_load_coalescing.hsaco byte_load_coalescing_nt.hsaco
