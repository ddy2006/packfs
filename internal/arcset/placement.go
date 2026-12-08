package arcset

// PartitionFor maps a stripe position to its physical partition.
// raid3 keeps DATA at positions 0..k-1; raid5 rotates positions by stripe.
// builddata and ecbuild must use the same mapping so DATA, EC, and PAD land
// in the same partition scheme.
func PartitionFor(layout string, group, pos, stripe, k, m int) int {
	if layout == "raid5" {
		return group*(k+m) + ((pos + stripe) % (k + m))
	}
	return group*(k+m) + pos
}
