package geozarr_test

import (
	"math"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
)

// A Helmert with every parameter and rate, in both conventions, as PROJ
// 9.7.1 applies it:
//
//	H="+proj=helmert +x=0.0058 +y=-0.0064 +z=0.007 +rx=8e-05 +ry=4e-05 \
//	  +rz=0.00012 +s=-0.0044 +dx=0.001 +dy=-0.002 +dz=0.0005 +drx=0.0001 \
//	  +dry=-0.0002 +drz=0.0003 +ds=0.01 +t_epoch=2010"
//	echo -2300000 -3600000 4700000 2024.5 | cct -d 6 [-I] $H +convention=...
func TestHelmert(t *testing.T) {
	h := geo.Helmert{X: 0.0058, Y: -0.0064, Z: 0.007, RX: 8e-05, RY: 4e-05, RZ: 0.00012, S: -0.0044,
		DX: 0.001, DY: -0.002, DZ: 0.0005, DRX: 0.0001, DRY: -0.0002, DRZ: 0.0003, DS: 0.01, Epoch: 2010}
	for _, tc := range []struct {
		coordinateFrame bool
		fwd, inv        [3]float64
	}{
		{false, [3]float64{-2300000.290232, -3600000.626267, 4700000.616475}, [3]float64{-2299999.709768, -3599999.373733, 4699999.383525}},
		{true, [3]float64{-2300000.315928, -3600000.456853, 4700000.733665}, [3]float64{-2299999.684072, -3599999.543147, 4699999.266336}},
	} {
		h.CoordinateFrame = tc.coordinateFrame
		x, y, z := h.Forward(-2300000, -3600000, 4700000, 2024.5)
		if d := math.Max(math.Abs(x-tc.fwd[0]), math.Max(math.Abs(y-tc.fwd[1]), math.Abs(z-tc.fwd[2]))); d > 1e-6 {
			t.Errorf("coordinate frame %v: forward (%.6f, %.6f, %.6f), want %v", tc.coordinateFrame, x, y, z, tc.fwd)
		}
		x, y, z = h.Inverse(-2300000, -3600000, 4700000, 2024.5)
		if d := math.Max(math.Abs(x-tc.inv[0]), math.Max(math.Abs(y-tc.inv[1]), math.Abs(z-tc.inv[2]))); d > 1e-6 {
			t.Errorf("coordinate frame %v: inverse (%.6f, %.6f, %.6f), want %v", tc.coordinateFrame, x, y, z, tc.inv)
		}
	}
}

// Geodetic and geocentric coordinates on GRS80, as PROJ 9.7.1's cart:
//
//	echo "$lon $lat $h" | cct -d 6 +proj=cart +ellps=GRS80
//	echo "$x $y $z" | cct -d 12 -I +proj=cart +ellps=GRS80
func TestGeocentric(t *testing.T) {
	c, err := geo.ParseProjString("+proj=longlat +ellps=GRS80")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][6]float64{
		{-122.3321, 47.6062, 0, -2304112.889950, -3640229.224195, 4687466.696914},
		{10, 89.9999999, 100, 0.011000, 0.001940, 6356852.314140},
		{10, -90, -5, 0, 0, -6356747.314140},
	} {
		x, y, z := c.Geocentric(tc[0], tc[1], tc[2])
		if d := math.Max(math.Abs(x-tc[3]), math.Max(math.Abs(y-tc[4]), math.Abs(z-tc[5]))); d > 1e-6 {
			t.Errorf("%v: (%.6f, %.6f, %.6f)", tc, x, y, z)
		}
	}
	for _, tc := range [][6]float64{
		{-2304112.889950, -3640229.224195, 4687466.696914, -122.3321, 47.6062, 0},
		{0, 0, 6356752.314140347, 0, 90, -0.000000009313},
		{1, 2, 6356752.4, 63.434948822922, 89.999979980408, 0.085859641433},
		{0, 0, 0, 0, 90, -6356752.314140356146},
		{1000, 0, -6356700, 0, -89.991046892854, -52.236009757966},
	} {
		lon, lat, h := c.Geodetic(tc[0], tc[1], tc[2])
		if math.Abs(lon-tc[3]) > 1e-11 || math.Abs(lat-tc[4]) > 1e-11 || math.Abs(h-tc[5]) > 1e-6 {
			t.Errorf("%v: (%.12f, %.12f, %.12f)", tc, lon, lat, h)
		}
	}
}
