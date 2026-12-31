// Package l2cache models one private write-back L2 slice on a CDNA GPU.
//
// This implementation derives from Akita v5.7.3 mem/cache/writeback,
// mem/cache/internal/maintenance and mem/internal/addrfilter (see LICENSE).
// The slice owns its pipeline and control state. Directory, memory protocol,
// storage, queues and simulation services come from Akita's public packages.
package l2cache
