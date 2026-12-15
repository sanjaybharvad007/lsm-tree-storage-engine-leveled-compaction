// Package bloom is a Bloom filter: a compact set that can say "definitely
// not here" or "probably here".
package bloom

import (
	"hash/fnv"
	"math"
)

// Filter is the bit array followed by one byte holding the number of probes.
type Filter []byte

func hash(key []byte) (uint32, uint32) {
	h := fnv.New64a()
	h.Write(key)
	v := h.Sum64()
	return uint32(v), uint32(v>>32) | 1 // odd step visits every bit position
}

// Probes returns the number of probes that minimises false positives for a
// given number of bits per key: ln 2 times the bits per key.
func Probes(bitsPerKey int) int {
	k := int(math.Round(float64(bitsPerKey) * math.Ln2))
	if k < 1 {
		k = 1
	}
	if k > 30 {
		k = 30
	}
	return k
}

// New builds a filter over keys with the given bits per key.
func New(keys [][]byte, bitsPerKey int) Filter {
	bits := len(keys) * bitsPerKey
	if bits < 64 {
		bits = 64
	}
	bytes := (bits + 7) / 8
	bits = bytes * 8
	f := make(Filter, bytes+1)
	k := Probes(bitsPerKey)
	f[bytes] = byte(k)
	for _, key := range keys {
		h, step := hash(key)
		for i := 0; i < k; i++ {
			pos := h % uint32(bits)
			f[pos/8] |= 1 << (pos % 8)
			h += step
		}
	}
	return f
}

// MayContain is false only if the key was certainly not added.
func (f Filter) MayContain(key []byte) bool {
	if len(f) < 2 {
		return true
	}
	bits := uint32(len(f)-1) * 8
	k := int(f[len(f)-1])
	h, step := hash(key)
	for i := 0; i < k; i++ {
		pos := h % bits
		if f[pos/8]&(1<<(pos%8)) == 0 {
			return false
		}
		h += step
	}
	return true
}

// Theory is the expected false positive rate for a filter with the best
// number of probes: about 0.6185 to the power of bits per key.
func Theory(bitsPerKey int) float64 {
	k := float64(Probes(bitsPerKey))
	return math.Pow(1-math.Exp(-k/float64(bitsPerKey)), k)
}
