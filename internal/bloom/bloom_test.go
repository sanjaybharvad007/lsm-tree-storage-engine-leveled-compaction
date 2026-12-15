package bloom

import (
	"fmt"
	"testing"
)

func keys(prefix string, n int) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		out[i] = []byte(fmt.Sprintf("%s%08d", prefix, i))
	}
	return out
}

func TestNoFalseNegatives(t *testing.T) {
	for _, bits := range []int{1, 5, 10, 20} {
		ks := keys("in", 5000)
		f := New(ks, bits)
		for _, k := range ks {
			if !f.MayContain(k) {
				t.Fatalf("bits=%d: added key reported absent", bits)
			}
		}
	}
}

func TestFalsePositiveRateNearTheory(t *testing.T) {
	for _, bits := range []int{5, 10, 15} {
		f := New(keys("in", 20000), bits)
		fp := 0
		probes := keys("out", 200000)
		for _, k := range probes {
			if f.MayContain(k) {
				fp++
			}
		}
		got, want := float64(fp)/float64(len(probes)), Theory(bits)
		if got > want*1.6+0.0005 || got < want*0.5 {
			t.Errorf("bits=%d: false positive rate %.5f, theory %.5f", bits, got, want)
		}
	}
}

func TestEmptyAndTinyFilters(t *testing.T) {
	if !Filter(nil).MayContain([]byte("x")) {
		t.Error("a missing filter must not exclude anything")
	}
	f := New(nil, 10)
	if f.MayContain([]byte("x")) {
		t.Error("an empty filter should exclude everything")
	}
	if Probes(10) != 7 || Probes(1) != 1 {
		t.Errorf("probes: %d %d", Probes(10), Probes(1))
	}
}
