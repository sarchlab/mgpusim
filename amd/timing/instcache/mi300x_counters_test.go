package instcache

// mi300xCounters are the MI300X instruction-cache counters of the chase
// dispatches, from rocprofv3 PMC passes at 1680 MHz: SQC_ICACHE_MISSES and
// SQC_TC_INST_REQ of the measured kernel. captures is the number of separate
// captures, hours apart, that gave exactly these two values. The 8-pass rows
// are the published instruction_page_chase and instruction_pointer_chase
// counter panels; the 1- and 2-pass rows come from a later capture and were
// not used to choose the organization.
var mi300xCounters = []struct {
	kernel   string
	passes   int
	mi300x   counters
	captures int
}{
	{"instruction_page_chase_1_4096", 1, counters{4, 85}, 2},
	{"instruction_page_chase_8_4096", 1, counters{29, 505}, 2},
	{"instruction_page_chase_8_65536", 1, counters{30, 517}, 2},
	{"instruction_page_chase_32_4096", 1, counters{66, 985}, 2},
	{"instruction_page_chase_32_65536", 1, counters{66, 985}, 2},
	{"instruction_page_chase_32_4096", 2, counters{119, 1538}, 2},
	{"instruction_page_chase_1_4096", 8, counters{4, 85}, 3},
	{"instruction_page_chase_1_65536", 8, counters{4, 85}, 3},
	{"instruction_page_chase_4_4096", 8, counters{15, 271}, 1},
	{"instruction_page_chase_4_65536", 8, counters{15, 271}, 1},
	{"instruction_page_chase_8_4096", 8, counters{29, 505}, 1},
	{"instruction_page_chase_8_65536", 8, counters{58, 846}, 1},
	{"instruction_page_chase_16_4096", 8, counters{74, 2283}, 3},
	{"instruction_page_chase_16_65536", 8, counters{46, 1055}, 3},
	{"instruction_page_chase_24_4096", 8, counters{254, 4670}, 3},
	{"instruction_page_chase_24_65536", 8, counters{345, 5033}, 3},
	{"instruction_page_chase_32_4096", 8, counters{437, 4856}, 3},
	{"instruction_page_chase_32_65536", 8, counters{297, 2749}, 3},
	{"instruction_page_chase_48_4096", 8, counters{402, 5556}, 1},
	{"instruction_page_chase_48_65536", 8, counters{241, 2798}, 1},
	{"instruction_page_chase_64_4096", 8, counters{290, 5256}, 1},
	{"instruction_page_chase_64_65536", 8, counters{304, 2707}, 1},
	{"instruction_pointer_chase_512_sequential", 8, counters{9, 533}, 3},
	{"instruction_pointer_chase_512_shuffled", 8, counters{48, 533}, 3},
	{"instruction_pointer_chase_960_sequential", 8, counters{16, 981}, 1},
	{"instruction_pointer_chase_960_shuffled", 8, counters{85, 981}, 1},
	{"instruction_pointer_chase_1024_sequential", 8, counters{38, 1808}, 3},
	{"instruction_pointer_chase_1024_shuffled", 8, counters{246, 2217}, 3},
	{"instruction_pointer_chase_1088_sequential", 8, counters{81, 4112}, 1},
	{"instruction_pointer_chase_1088_shuffled", 8, counters{703, 9140}, 1},
	{"instruction_pointer_chase_1152_sequential", 8, counters{103, 6276}, 1},
	{"instruction_pointer_chase_1152_shuffled", 8, counters{1283, 15674}, 1},
	{"instruction_pointer_chase_2048_sequential", 8, counters{264, 16524}, 3},
	{"instruction_pointer_chase_2048_shuffled", 8, counters{9013, 123606}, 3},
	{"instruction_pointer_chase_4096_sequential", 8, counters{520, 32908}, 3},
	{"instruction_pointer_chase_4096_shuffled", 8, counters{25136, 369726}, 3},
}
