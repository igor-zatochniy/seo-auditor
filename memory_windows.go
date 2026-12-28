package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Програмі для Windows віддаємо чверть пам'яті комп'ютера: решта потрібна базі,
// браузеру й тому, чим людина користується поруч.
const maxDesktopMemory = int64(4 << 30)

var globalMemoryStatus = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func availableMemory() int64 {
	var status struct {
		length, load                                                                    uint32
		total, available, totalPage, availablePage, totalVirtual, availableVirtual, ext uint64
	}
	status.length = uint32(unsafe.Sizeof(status))
	if ok, _, _ := globalMemoryStatus.Call(uintptr(unsafe.Pointer(&status))); ok == 0 {
		return assumedMemoryLimit
	}
	return min(max(int64(status.total/4), assumedMemoryLimit), maxDesktopMemory)
}
