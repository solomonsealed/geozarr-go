package geozarr

import (
	"math"
	"testing"
)

// Integers compare exactly with floats, and their differences do not
// overflow.
func TestI128(t *testing.T) {
	maxU, minI := u128(math.MaxUint64), i128Of(math.MinInt64)
	span := maxU.sub(minI) // 2⁶⁴ - 1 + 2⁶³
	for _, c := range []struct {
		a    i128
		f    float64
		want int
	}{
		{i128{}, 0, 0},
		{i128{}, math.Copysign(0, -1), 0},
		{i128{}, 0.5, -1},
		{i128{}, -0.5, 1},
		{i128Of(-1), -0.5, -1},
		{i128Of(-1), -1.5, 1},
		{maxU, 0x1p64, -1},                  // float64(MaxUint64) is 2⁶⁴
		{maxU, 0x1p64 - 2048, 1},            // the float below 2⁶⁴
		{u128(1 << 63), 0x1p63, 0},          // 2⁶³
		{i128Of(math.MaxInt64), 0x1p63, -1}, // float64(MaxInt64) is 2⁶³
		{minI, -0x1p63, 0},
		{minI, -0x1p63 - 2048, 1},
		{span, 1.5 * 0x1p64, -1},
		{span, 1.5*0x1p64 - 4096, 1},
		{maxU, math.Inf(1), -1},
		{minI, math.Inf(-1), 1},
		{maxU, 0x1p127, -1},
		{minI, -0x1p127, 1},
	} {
		if got := cmpI128Float(c.a, c.f); got != c.want {
			t.Errorf("cmpI128Float(%+v, %g) = %d, want %d", c.a, c.f, got, c.want)
		}
	}
	if span.cmp(i128{hi: 1, lo: 1<<63 - 1}) != 0 {
		t.Errorf("MaxUint64 - MinInt64 = %+v", span)
	}
	if d := minI.sub(maxU).abs(); d != span {
		t.Errorf("|MinInt64 - MaxUint64| = %+v", d)
	}
	if d := i128Of(-5).abs(); d != u128(5) {
		t.Errorf("|-5| = %+v", d)
	}
}
