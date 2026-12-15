package host

import "golang.org/x/sys/unix"

// kern.memorystatus_vm_pressure_level reports the dispatch pressure levels:
// 1 normal, 2 warning, 4 critical.
const (
	darwinPressureWarning  = 2
	darwinPressureCritical = 4
)

// MemoryPressureLevels samples both thresholds at once. Only the VM memory
// controller uses the warning threshold. Existing consumers use critical.
func MemoryPressureLevels() (warning, critical bool) {
	level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return false, false
	}
	return level >= darwinPressureWarning, level >= darwinPressureCritical
}

// Free pages alone exclude reclaimable caches; use the kernel pressure signal.
func MemoryPressure() bool {
	_, critical := MemoryPressureLevels()
	return critical
}
