//go:build !calibration

// Package clocksource keeps ordinary simulations on their embedded images.
package clocksource

func Active() bool                                  { return false }
func Object(dir, pinned string) (string, string)    { return dir, pinned }
func Embedded(raw []byte) ([]byte, map[string]bool) { return raw, nil }
