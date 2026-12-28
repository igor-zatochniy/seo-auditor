//go:build !windows

package main

import (
	"math"
	"os"
	"strconv"
	"strings"
)

// availableMemory — ліміт пам'яті контейнера.
func availableMemory() int64 {
	for _, path := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// "max" і близьке до MaxInt64 число означають, що ліміту немає.
		if value, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && value > 0 && value < math.MaxInt64/2 {
			return value
		}
	}
	return assumedMemoryLimit
}
