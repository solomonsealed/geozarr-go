package geozarr

import "fmt"

// A Transformer transforms coordinates from one CRS to another with the
// datum shift between their datums, as PROJ's proj_create_crs_to_crs (or
// pyproj's Transformer.from_crs) does: through the transformations of the
// EPSG dataset between the datums of datumShifts, time-dependent ones at
// the coordinates' epoch. TransformCoords, by contrast, applies no datum
// shift.
type Transformer struct {
	from, to *CRS
	steps    []shiftStep
}

type shiftStep struct {
	*datumShift
	inverse bool
}

// The datums the datum shifts are between, as CRS.Datum names them.
const (
	datumNAD83_2011 = "NAD83 (National Spatial Reference System 2011)"
	datumITRF2008   = "International Terrestrial Reference Frame 2008"
	datumITRF2014   = "International Terrestrial Reference Frame 2014"
	datumITRF2020   = "International Terrestrial Reference Frame 2020"
	datumG1762      = "World Geodetic System 1984 (G1762)"
	datumG2139      = "World Geodetic System 1984 (G2139)"
	datumG2296      = "World Geodetic System 1984 (G2296)"
)

// A datumShift is a transformation of the EPSG dataset: a Helmert
// transformation between geocentric frames (nil for a null one), with the
// parameters PROJ gives it (projinfo -k operation EPSG:<code> -o PROJ) and
// its accuracy (metres).
type datumShift struct {
	name     string
	from, to string
	accuracy float64
	h        *Helmert
}

var datumShifts = []datumShift{
	{"ITRF2008 to NAD83(2011) (1)", datumITRF2008, datumNAD83_2011, 0, &Helmert{ // EPSG:7807
		X: 0.99343, Y: -1.90331, Z: -0.52655, RX: 0.02591467, RY: 0.00942645, RZ: 0.01159935, S: 0.00171504,
		DX: 0.00079, DY: -0.0006, DZ: -0.00134, DRX: 6.667e-05, DRY: -0.00075744, DRZ: -5.133e-05, DS: -0.00010201,
		Epoch: 1997, CoordinateFrame: true}},
	{"ITRF2014 to NAD83(2011) (1)", datumITRF2014, datumNAD83_2011, 0, &Helmert{ // EPSG:8970
		X: 1.0053, Y: -1.90921, Z: -0.54157, RX: 0.02678138, RY: -0.00042027, RZ: 0.01093206, S: 0.00036891,
		DX: 0.00079, DY: -0.0006, DZ: -0.00144, DRX: 6.667e-05, DRY: -0.00075744, DRZ: -5.133e-05, DS: -7.201e-05,
		Epoch: 2010, CoordinateFrame: true}},
	{"ITRF2020 to NAD83(2011) (1)", datumITRF2020, datumNAD83_2011, 0, &Helmert{ // EPSG:10334
		X: 1.0039, Y: -1.90961, Z: -0.54117, RX: 0.02678138, RY: -0.00042027, RZ: 0.01093206, S: -5.109e-05,
		DX: 0.00079, DY: -0.0007, DZ: -0.00124, DRX: 6.667e-05, DRY: -0.00075744, DRZ: -5.133e-05, DS: -7.201e-05,
		Epoch: 2010, CoordinateFrame: true}},
	{"ITRF2008 to ITRF2014 (1)", datumITRF2008, datumITRF2014, 0.01, &Helmert{ // EPSG:7790
		X: -0.0016, Y: -0.0019, Z: -0.0024, S: 2e-05, DZ: 0.0001, DS: -3e-05, Epoch: 2010}},
	{"ITRF2014 to ITRF2020 (1)", datumITRF2014, datumITRF2020, 0.001, &Helmert{ // EPSG:9991
		X: 0.0014, Y: 0.0009, Z: -0.0014, S: 0.00042, DY: 0.0001, DZ: -0.0002, Epoch: 2015}},
	{"ITRF2008 to ITRF2020 (1)", datumITRF2008, datumITRF2020, 0.01, &Helmert{ // EPSG:9992
		X: -0.0002, Y: -0.001, Z: -0.0033, S: 0.00029, DY: 0.0001, DZ: -0.0001, DS: -3e-05, Epoch: 2015}},
	{"WGS 84 (G1762) to ITRF2008 (1)", datumG1762, datumITRF2008, 0.01, nil}, // EPSG:7666
	{"WGS 84 (G2139) to ITRF2014 (1)", datumG2139, datumITRF2014, 0.01, nil}, // EPSG:9757
	{"WGS 84 (G2296) to ITRF2020 (1)", datumG2296, datumITRF2020, 0.01, nil}, // EPSG:10608
	{"WGS 84 (G1762) to WGS 84 (G2139) (1)", datumG1762, datumG2139, 0.01, &Helmert{ // EPSG:9756
		X: 0.0058, Y: -0.0064, Z: 0.007, RX: 8e-05, RY: 4e-05, RZ: 0.00012, S: -0.0044, CoordinateFrame: true}},
	{"WGS 84 (G2139) to WGS 84 (G2296) (1)", datumG2139, datumG2296, 0.01, &Helmert{ // EPSG:10607
		X: 0.0026, Y: 0.0054, Z: -0.0009, RX: -1e-05, RY: -7e-05, S: 6e-05, CoordinateFrame: true}},
}

// NewTransformer returns the transformation from one CRS to another. If
// their datums (CRS.Datum) differ, it shifts between them as PROJ does:
// through a transformation between them, or else the most accurate pair
// through another datum. The datums it shifts between are NAD83(2011),
// ITRF2008, ITRF2014, ITRF2020, and WGS 84's realizations G1762, G2139 and
// G2296; not the WGS 84 ensemble, which EPSG:4326 and the UTM zones of
// WGS 84 are on (set the CRS's Datum to name a realization). Others wrap
// ErrUnsupported.
func NewTransformer(from, to *CRS) (*Transformer, error) {
	t := &Transformer{from: from, to: to}
	if from.Datum == to.Datum && from.Datum != "" {
		return t, nil
	}
	known := func(d string) bool {
		for i := range datumShifts {
			if datumShifts[i].from == d || datumShifts[i].to == d {
				return true
			}
		}
		return false
	}
	for _, d := range []string{from.Datum, to.Datum} {
		if !known(d) {
			return nil, fmt.Errorf("%w: datum shift from %q to %q (no transformation from datum %q)", ErrUnsupported, from.Datum, to.Datum, d)
		}
	}
	// The transformation from datum a to b, if one joins them.
	step := func(a, b string) (shiftStep, bool) {
		for i := range datumShifts {
			s := &datumShifts[i]
			switch {
			case s.from == a && s.to == b:
				return shiftStep{s, false}, true
			case s.from == b && s.to == a:
				return shiftStep{s, true}, true
			}
		}
		return shiftStep{}, false
	}
	if s, ok := step(from.Datum, to.Datum); ok {
		t.steps = []shiftStep{s}
		return t, nil
	}
	// Equally accurate pairs go to the first datum, which is PROJ's choice
	// between every two datums here.
	best := -1.0
	for _, via := range []string{datumNAD83_2011, datumITRF2008, datumITRF2014, datumITRF2020, datumG1762, datumG2139, datumG2296} {
		s1, ok1 := step(from.Datum, via)
		s2, ok2 := step(via, to.Datum)
		if !ok1 || !ok2 {
			continue
		}
		if acc := s1.accuracy + s2.accuracy; best < 0 || acc < best {
			t.steps, best = []shiftStep{s1, s2}, acc
		}
	}
	if t.steps == nil {
		return nil, fmt.Errorf("%w: datum shift from %q to %q", ErrUnsupported, from.Datum, to.Datum)
	}
	return t, nil
}

// Operations names the transformations of the EPSG dataset the datum shift
// goes through, as PROJ names them: "Inverse of ITRF2020 to NAD83(2011)
// (1)", say. It is empty if the CRSs share a datum.
func (t *Transformer) Operations() []string {
	out := make([]string, len(t.steps))
	for i, s := range t.steps {
		out[i] = s.name
		if s.inverse {
			out[i] = "Inverse of " + s.name
		}
	}
	return out
}

// Transform transforms a point from the source CRS's coordinates x, y and
// ellipsoidal height z (metres), observed at epoch (a decimal year, as
// 2020.0), to the target CRS's.
func (t *Transformer) Transform(x, y, z, epoch float64) (float64, float64, float64, error) {
	return t.apply(t.from, t.to, x, y, z, epoch, false)
}

// Inverse transforms a point from the target CRS's coordinates to the
// source CRS's.
func (t *Transformer) Inverse(x, y, z, epoch float64) (float64, float64, float64, error) {
	return t.apply(t.to, t.from, x, y, z, epoch, true)
}

func (t *Transformer) apply(from, to *CRS, x, y, z, epoch float64, inverse bool) (float64, float64, float64, error) {
	null := true
	for _, s := range t.steps {
		null = null && s.h == nil
	}
	if null {
		// As PROJ, which leaves geographic coordinates as they are through
		// null transformations alone (WGS 84 (G2296) to ITRF2020, say),
		// though the ellipsoids differ.
		x, y, err := TransformCoords(from, to, x, y)
		return x, y, z, err
	}
	lon, lat, err := from.Inverse(x, y)
	if err != nil {
		return 0, 0, 0, err
	}
	gx, gy, gz := from.Geocentric(lon, lat, z)
	for i := range t.steps {
		s := t.steps[i]
		if inverse {
			s = t.steps[len(t.steps)-1-i]
		}
		switch {
		case s.h == nil:
		case s.inverse != inverse:
			gx, gy, gz = s.h.Inverse(gx, gy, gz, epoch)
		default:
			gx, gy, gz = s.h.Forward(gx, gy, gz, epoch)
		}
	}
	lon, lat, z = to.Geodetic(gx, gy, gz)
	x, y, err = to.Forward(lon, lat)
	if err != nil {
		return 0, 0, 0, err
	}
	return x, y, z, nil
}
