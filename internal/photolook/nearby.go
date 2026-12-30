// SPDX-License-Identifier: AGPL-3.0-or-later

package photolook

const (
	bands    = 4
	bandSize = 1 << 16
	// MaxNearby bounds the neighbors kept for one photo, so that thousands of
	// nearly equal pictures cannot fill the memory.
	MaxNearby = 64
)

// Nearby lists, for each hash, the places of others that are Near it, at most
// MaxNearby each.
//
// Comparing every pair would take a second or more for a large library. Two
// hashes that differ in at most 11 of 64 bits differ in at most 2 of some
// 16-bit band, so it is enough to look up each band and its near variations.
func Nearby(hashes []uint64) [][]int32 {
	out := make([][]int32, len(hashes))
	variations := nearVariations()
	starts := make([]int32, bandSize+1)
	places := make([]int32, len(hashes))
	for band := range bands {
		shift := 16 * band
		// Sort the places by this band: starts[v] is where value v begins.
		clear(starts)
		for _, h := range hashes {
			starts[int(uint16(h>>shift))+1]++
		}
		for v := range bandSize {
			starts[v+1] += starts[v]
		}
		next := append([]int32(nil), starts[:bandSize]...)
		for i, h := range hashes {
			v := uint16(h >> shift)
			places[next[v]] = int32(i)
			next[v]++
		}
		for i, h := range hashes {
			for _, change := range variations {
				v := int(uint16(h>>shift) ^ change)
				for _, j := range places[starts[v]:starts[v+1]] {
					if len(out[i]) == MaxNearby {
						break
					}
					if int(j) != i && Near(h, hashes[j]) && !earlierBand(h^hashes[j], band) {
						out[i] = append(out[i], j)
					}
				}
			}
		}
	}
	return out
}

// earlierBand reports whether a pair was already found through a band before.
func earlierBand(difference uint64, band int) bool {
	for b := range band {
		v := uint16(difference >> (16 * b))
		if v &= v - 1; v&(v-1) == 0 {
			return true
		}
	}
	return false
}

// nearVariations are the values with at most two bits set.
func nearVariations() []uint16 {
	out := []uint16{0}
	for a := range 16 {
		out = append(out, 1<<a)
		for b := range a {
			out = append(out, 1<<a|1<<b)
		}
	}
	return out
}
