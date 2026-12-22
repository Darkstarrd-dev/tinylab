//go:build !windows

package localengine

// Other platforms currently provide occupancy diagnostics without a PID.
// A zero PID is deliberately not treated as ownership proof.
func lookupPortOwner(_ string, _ int) (uint32, bool) {
	return 0, false
}
