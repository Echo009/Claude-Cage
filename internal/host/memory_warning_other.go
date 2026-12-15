//go:build !darwin

package host

// Other hosts use a single threshold for memory pressure.
func MemoryPressureLevels() (warning, critical bool) {
	pressure := MemoryPressure()
	return pressure, pressure
}
