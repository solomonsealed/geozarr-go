package geozarr

import "math"

// A Helmert is a time-dependent Helmert transformation between geocentric
// frames, as PROJ's helmert applies it: seven parameters, their rates of
// change, and the epoch they hold at (15 parameters). Its units are
// PROJ's: metres, arc-seconds and parts per million, per year for rates.
type Helmert struct {
	X, Y, Z       float64 // translations (m)
	RX, RY, RZ    float64 // rotations (")
	S             float64 // scale difference (ppm)
	DX, DY, DZ    float64 // translation rates (m/year)
	DRX, DRY, DRZ float64 // rotation rates ("/year)
	DS            float64 // scale difference rate (ppm/year)
	Epoch         float64 // the parameters' epoch (decimal year): PROJ's t_epoch

	// CoordinateFrame selects the coordinate frame rotation convention
	// (EPSG methods 1032 and 1056); otherwise rotations follow the position
	// vector convention (1033 and 1053).
	CoordinateFrame bool
}

const arcsecToRad = degToRad / 3600

// at returns the translations, the rotation matrix (in PROJ's coordinate
// frame form, with small-angle approximations) and the scale at epoch t.
func (h *Helmert) at(t float64) (tx, ty, tz float64, r [3][3]float64, scale float64) {
	dt := t - h.Epoch
	tx, ty, tz = h.X+h.DX*dt, h.Y+h.DY*dt, h.Z+h.DZ*dt
	f := (h.RX + h.DRX*dt) * arcsecToRad
	th := (h.RY + h.DRY*dt) * arcsecToRad
	p := (h.RZ + h.DRZ*dt) * arcsecToRad
	r = [3][3]float64{{1, p, -th}, {-p, 1, f}, {th, -f, 1}}
	if !h.CoordinateFrame {
		r[0][1], r[1][0] = r[1][0], r[0][1]
		r[0][2], r[2][0] = r[2][0], r[0][2]
		r[1][2], r[2][1] = r[2][1], r[1][2]
	}
	return tx, ty, tz, r, 1 + (h.S+h.DS*dt)*1e-6
}

// Forward transforms geocentric coordinates (metres) at epoch t (a decimal
// year) from the source frame to the target frame.
func (h *Helmert) Forward(x, y, z, t float64) (float64, float64, float64) {
	tx, ty, tz, r, s := h.at(t)
	return s*(r[0][0]*x+r[0][1]*y+r[0][2]*z) + tx,
		s*(r[1][0]*x+r[1][1]*y+r[1][2]*z) + ty,
		s*(r[2][0]*x+r[2][1]*y+r[2][2]*z) + tz
}

// Inverse transforms geocentric coordinates (metres) at epoch t from the
// target frame to the source frame, as PROJ inverts the transformation:
// with the transposed rotation matrix.
func (h *Helmert) Inverse(x, y, z, t float64) (float64, float64, float64) {
	tx, ty, tz, r, s := h.at(t)
	x, y, z = x-tx, y-ty, z-tz
	return (r[0][0]*x + r[1][0]*y + r[2][0]*z) / s,
		(r[0][1]*x + r[1][1]*y + r[2][1]*z) / s,
		(r[0][2]*x + r[1][2]*y + r[2][2]*z) / s
}

// Geocentric returns the geocentric Cartesian coordinates (metres) of the
// point at longitude and latitude lon, lat (degrees) and ellipsoidal
// height h (metres) on the CRS's ellipsoid, as PROJ's cart does.
func (c *CRS) Geocentric(lon, lat, h float64) (x, y, z float64) {
	return c.ell.cartesian(lon*degToRad, lat*degToRad, h)
}

// Geodetic returns the longitude and latitude (degrees) and the
// ellipsoidal height (metres), on the CRS's ellipsoid, of geocentric
// Cartesian coordinates (metres), as PROJ's inverse cart does.
func (c *CRS) Geodetic(x, y, z float64) (lon, lat, h float64) {
	lam, phi, h := c.ell.geodetic(x, y, z)
	return lam * radToDeg, phi * radToDeg, h
}

func (e ellipsoidParams) cartesian(lam, phi, h float64) (x, y, z float64) {
	sinPhi, cosPhi := math.Sincos(phi)
	n := e.a / math.Sqrt(1-e.es*sinPhi*sinPhi)
	return (n + h) * cosPhi * math.Cos(lam), (n + h) * cosPhi * math.Sin(lam), (n*e.oneEs + h) * sinPhi
}

// geodetic is cart.cpp's: Bowring's formula (1976), and near the poles the
// height above the geocentric radius.
func (e ellipsoidParams) geodetic(x, y, z float64) (lam, phi, h float64) {
	bDivA := math.Sqrt(e.oneEs)
	e2s := e.es / e.oneEs
	xa, ya, za := x/e.a, y/e.a, z/e.a
	pa := math.Hypot(xa, ya)
	c, s := 1.0, 0.0
	if norm := math.Hypot(za, pa*bDivA); norm != 0 {
		c, s = pa*bDivA/norm, za/norm
	}
	yPhi := za + e2s*bDivA*s*s*s
	xPhi := pa - e.es*c*c*c
	cosPhi, sinPhi := 1.0, 0.0
	if norm := math.Hypot(yPhi, xPhi); norm != 0 {
		cosPhi, sinPhi = xPhi/norm, yPhi/norm
	}
	if xPhi <= 0 {
		// At the centre: a pole.
		phi, cosPhi, sinPhi = halfPi, 0, 1
		if z < 0 {
			phi, sinPhi = -halfPi, -1
		}
	} else {
		phi = math.Atan(yPhi / xPhi)
	}
	lam = math.Atan2(ya, xa)
	if cosPhi < 1e-6 {
		// Poleward of 89.99994°: the height above the geocentric radius.
		c2, s2, b2 := cosPhi*cosPhi, sinPhi*sinPhi, bDivA*bDivA
		return lam, phi, math.Abs(z) - e.a*math.Sqrt((c2+b2*b2*s2)/(c2+b2*s2))
	}
	return lam, phi, e.a*pa/cosPhi - e.a/math.Sqrt(1-e.es*sinPhi*sinPhi)
}
