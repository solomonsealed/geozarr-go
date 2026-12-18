package geozarr

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"

	zarr "github.com/solomonsealed/zarr-go"
)

// A VerticalGrid is a grid of vertical offsets in metres, such as a geoid
// model's heights of the geoid above the ellipsoid, at nodes regularly
// spaced in longitude and latitude: a grid of PROJ's vgridshift. Grids
// are large (GEOID18 and EGM2008 are tens to hundreds of megabytes), and
// are read from a file (ReadGTX) or from a dataset (ReadVerticalGrid), or
// made from values (NewVerticalGrid).
type VerticalGrid struct {
	// The extent as PROJ's ExtentAndRes holds it, in radians: the outer
	// nodes, and their spacing.
	west, south, east, north float64
	resX, resY               float64
	width, height            int
	values                   []float32 // row by row from the south; NaN at nodes without data
}

// NewVerticalGrid returns a grid of width × height values (metres), given
// row by row: the value at column i and row j lies at longitude
// lon0 + i·dlon and latitude lat0 + j·dlat. dlat (or dlon) is negative for
// rows from the north, as GeoTIFF stores them. NaN marks nodes without
// data.
func NewVerticalGrid(lon0, lat0, dlon, dlat float64, width, height int, values []float32) (*VerticalGrid, error) {
	switch {
	case width <= 0 || height <= 0 || len(values) != width*height:
		return nil, fmt.Errorf("geozarr: %d values for a %d × %d vertical grid", len(values), width, height)
	case dlon == 0 || dlat == 0 || math.IsNaN(dlon+dlat+lon0+lat0) || math.IsInf(dlon+dlat+lon0+lat0, 0):
		return nil, fmt.Errorf("geozarr: invalid vertical grid spacing %v, %v from (%v, %v)", dlon, dlat, lon0, lat0)
	}
	g := &VerticalGrid{width: width, height: height, values: make([]float32, len(values))}
	for j := range height {
		for i := range width {
			c, r := i, j
			if dlon < 0 {
				c = width - 1 - i
			}
			if dlat < 0 {
				r = height - 1 - j
			}
			g.values[r*width+c] = values[j*width+i]
		}
	}
	if dlon < 0 {
		lon0, dlon = lon0+dlon*float64(width-1), -dlon
	}
	if dlat < 0 {
		lat0, dlat = lat0+dlat*float64(height-1), -dlat
	}
	g.west, g.south = lon0*degToRad, lat0*degToRad
	g.east, g.north = (lon0+dlon*float64(width-1))*degToRad, (lat0+dlat*float64(height-1))*degToRad
	g.resX, g.resY = dlon*degToRad, dlat*degToRad
	return g, nil
}

// ReadGTX reads a grid in the GTX format of NOAA's VDatum, which PROJ reads
// too (egm96_15.gtx, say). As PROJ does, it moves a grid that starts at
// 180°E or beyond by 360°, and takes -88.8888 and values beyond ±1000 m
// for missing data.
func ReadGTX(r io.Reader) (*VerticalGrid, error) {
	var h struct {
		Lat0, Lon0, DLat, DLon float64
		Rows, Cols             int32
	}
	if err := binary.Read(r, binary.BigEndian, &h); err != nil {
		return nil, fmt.Errorf("geozarr: GTX header: %w", err)
	}
	if h.Rows <= 0 || h.Cols <= 0 || int64(h.Rows)*int64(h.Cols) > 1<<31 || !(h.Lon0 >= -360 && h.Lon0 <= 360) || !(h.Lat0 >= -90 && h.Lat0 <= 90) || !(h.DLat > 0) || !(h.DLon > 0) {
		return nil, fmt.Errorf("geozarr: invalid GTX header %+v", h)
	}
	if h.Lon0 >= 180 {
		h.Lon0 -= 360
	}
	values := make([]float32, int(h.Rows)*int(h.Cols))
	if err := binary.Read(r, binary.BigEndian, values); err != nil {
		return nil, fmt.Errorf("geozarr: GTX values: %w", err)
	}
	for i, v := range values {
		if v == -88.8888 || v > 1000 || v < -1000 {
			values[i] = float32(math.NaN())
		}
	}
	return NewVerticalGrid(h.Lon0, h.Lat0, h.DLon, h.DLat, int(h.Cols), int(h.Rows), values)
}

// VerticalGridOptions are the options of ReadVerticalGrid.
type VerticalGridOptions struct {
	// West, South, East and North (degrees), unless all are 0, limit the
	// grid read to the nodes that points within them interpolate between.
	// Longitudes may use either the -180–180 or 0–360 convention, regardless
	// of the grid's longitudes. An east below west crosses the longitude seam.
	West, South, East, North float64
}

// ReadVerticalGrid reads a grid from a dataset's variable on a
// longitude-latitude grid: a dataset in a Zarr store, or a GeoTIFF grid
// such as PROJ's us_noaa_g2018u0.tif opened as a dataset. Its nodes are
// the centres of the grid's cells (its coordinates), as PROJ takes them
// for a GeoTIFF's pixels, and its missing values (decoded as NaN) are
// missing data.
func ReadVerticalGrid(ctx context.Context, ds *Dataset, name string, opts *VerticalGridOptions) (*VerticalGrid, error) {
	v := ds.Variable(name)
	if v == nil {
		return nil, fmt.Errorf("geozarr: no variable %q", name)
	}
	g, err := ds.Grid(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(v.Dims) != 2 || g.YDim != v.Dims[0] || g.XDim != v.Dims[1] {
		return nil, fmt.Errorf("%w: vertical grid %q with dimensions %v", ErrUnsupported, name, v.Dims)
	}
	if crs, err := g.CRS(); err != nil {
		return nil, err
	} else if crs != nil && !crs.IsGeographic() {
		return nil, fmt.Errorf("%w: vertical grid %q in a CRS that is not geographic", ErrUnsupported, name)
	}
	t, err := g.Transform(true)
	if err != nil {
		return nil, err
	}
	if t[1] != 0 || t[3] != 0 {
		return nil, fmt.Errorf("%w: rotated vertical grid %q", ErrUnsupported, name)
	}
	// The node of column i and row j.
	lon0, lat0, dlon, dlat := t[2]+t[0]/2, t[5]+t[4]/2, t[0], t[4]
	w := Window{0, g.Height, 0, g.Width}
	if opts != nil && *opts != (VerticalGridOptions{}) {
		w = nodesWindow(opts, lon0, lat0, dlon, dlat, g.Width, g.Height)
		if w.ColStart >= w.ColStop || w.RowStart >= w.RowStop {
			return nil, fmt.Errorf("%w: [%v, %v] × [%v, %v] is outside vertical grid %q", ErrOutsideDomain, opts.West, opts.East, opts.South, opts.North, name)
		}
	}
	data, err := v.Read(ctx, g.Selectors(w)...)
	if err != nil {
		return nil, err
	}
	values, err := zarr.Convert[float32](data.Values)
	if err != nil {
		return nil, err
	}
	return NewVerticalGrid(lon0+float64(w.ColStart)*dlon, lat0+float64(w.RowStart)*dlat, dlon, dlat, w.ColStop-w.ColStart, w.RowStop-w.RowStart, values)
}

// nodesWindow returns the columns and rows of the nodes that points in the
// box interpolate between.
func nodesWindow(b *VerticalGridOptions, lon0, lat0, dlon, dlat float64, width, height int) Window {
	span := func(a, b, origin, res float64, n int) (int, int) {
		i, j := (a-origin)/res, (b-origin)/res
		start, stop := math.Floor(math.Min(i, j)), math.Floor(math.Max(i, j))+2
		return int(math.Max(0, math.Min(start, float64(n)))), int(math.Max(0, math.Min(stop, float64(n))))
	}
	west, east := b.West, b.East
	global := math.Abs(dlon)*float64(width) >= 360-1e-8
	var w Window
	if global {
		// A global grid: the box's longitudes from the grid's first, or
		// all of them across its seam.
		first := math.Min(lon0, lon0+dlon*float64(width-1))
		west = first + math.Mod(math.Mod(west-first, 360)+360, 360)
		east = first + math.Mod(math.Mod(east-first, 360)+360, 360)
		if east < west || b.East-b.West >= 360 {
			west, east = first, first+360
		}
		w.ColStart, w.ColStop = span(west, east, lon0, dlon, width)
		if w.ColStart == 0 || w.ColStop == width {
			// Points between the last node and the first interpolate across
			// the seam.
			w.ColStart, w.ColStop = 0, width
		}
	} else {
		// A regional grid can use either longitude convention too. Check
		// each equivalent interval, just as contains and value allow a
		// point's longitude to be shifted by 360°.
		if east < west {
			east += 360
		}
		w.ColStart = width
		for _, shift := range []float64{-360, 0, 360} {
			start, stop := span(west+shift, east+shift, lon0, dlon, width)
			if start < stop {
				w.ColStart, w.ColStop = min(w.ColStart, start), max(w.ColStop, stop)
			}
		}
	}
	w.RowStart, w.RowStop = span(b.South, b.North, lat0, dlat, height)
	return w
}

// fullWorld reports whether the grid goes all around the world, as PROJ's
// ExtentAndRes::fullWorldLongitude.
func (g *VerticalGrid) fullWorld() bool {
	return g.east-g.west+g.resX >= 2*math.Pi-1e-10
}

// contains reports whether the grid covers a point (radians), as PROJ's
// isPointInExtent.
func (g *VerticalGrid) contains(lam, phi float64) bool {
	if !(phi >= g.south && phi <= g.north) {
		return false
	}
	if g.fullWorld() {
		return true
	}
	if lam < g.west {
		lam += 2 * math.Pi
	} else if lam > g.east {
		lam -= 2 * math.Pi
	}
	return lam >= g.west && lam <= g.east
}

// Bounds returns the longitudes and latitudes (degrees) of the grid's
// outer nodes.
func (g *VerticalGrid) Bounds() (west, south, east, north float64) {
	return g.west * radToDeg, g.south * radToDeg, g.east * radToDeg, g.north * radToDeg
}

// Value returns the grid's value at a longitude and latitude (degrees),
// interpolated bilinearly between the four nodes around it as PROJ's
// vgridshift interpolates (read_vgrid_value): of those with data, weighted
// by their share. It wraps ErrOutsideDomain outside the grid, or where
// none of the four has data.
func (g *VerticalGrid) Value(lon, lat float64) (float64, error) {
	return g.value(lon*degToRad, lat*degToRad)
}

func (g *VerticalGrid) value(lam, phi float64) (float64, error) {
	if math.IsNaN(lam) || math.IsNaN(phi) || !g.contains(lam, phi) {
		return 0, fmt.Errorf("%w: (%v, %v) is outside the vertical grid", ErrOutsideDomain, lam*radToDeg, phi*radToDeg)
	}
	w := float64(g.width)
	x := (lam - g.west) * (1 / g.resX)
	switch {
	case (lam < g.west || lam > g.east) && g.fullWorld():
		x = math.Mod(math.Mod(x+w, w)+w, w)
	case lam < g.west:
		x = (lam + 2*math.Pi - g.west) * (1 / g.resX)
	case lam > g.east:
		x = (lam - 2*math.Pi - g.west) * (1 / g.resX)
	}
	y := (phi - g.south) * (1 / g.resY)
	ix, iy := int(math.Floor(x)), min(int(math.Floor(y)), g.height-1)
	if ix < 0 || ix >= g.width || iy < 0 {
		return 0, fmt.Errorf("%w: (%v, %v) is outside the vertical grid", ErrOutsideDomain, lam*radToDeg, phi*radToDeg)
	}
	x, y = x-float64(ix), y-float64(iy)
	ix2, iy2 := ix+1, min(iy+1, g.height-1)
	if ix2 >= g.width {
		ix2 = g.width - 1
		if g.fullWorld() {
			ix2 = 0
		}
	}
	xy := x * y
	var value, total float64
	valid := 0
	for _, n := range [4]struct {
		i, j int
		w    float64
	}{{ix, iy, 1 - x - y + xy}, {ix2, iy, x - xy}, {ix, iy2, y - xy}, {ix2, iy2, xy}} {
		if v := g.values[n.j*g.width+n.i]; !math.IsNaN(float64(v)) {
			value += float64(v) * n.w
			total += n.w
			valid++
		}
	}
	switch {
	case valid == 0 || total == 0:
		return 0, fmt.Errorf("%w: no vertical grid data at (%v, %v)", ErrOutsideDomain, lam*radToDeg, phi*radToDeg)
	case valid < 4:
		value /= total
	}
	return value, nil
}

// A VerticalShift is PROJ's vgridshift: it adds Multiplier times the value
// of a grid to heights, from the first of Grids that covers a point. A
// geoid model's heights of the geoid above the ellipsoid N, with
// Multiplier 1, take heights above the geoid H to ellipsoidal heights
// h = H + N (GEOID18 from NAVD88 to NAD83(2011) heights, say), and back.
type VerticalShift struct {
	Grids      []*VerticalGrid
	Multiplier float64
}

// Forward returns the height z at a longitude and latitude (degrees),
// shifted.
func (s *VerticalShift) Forward(lon, lat, z float64) (float64, error) {
	d, err := s.shift(lon, lat)
	return z + d, err
}

// Inverse returns the height z at a longitude and latitude (degrees),
// shifted back.
func (s *VerticalShift) Inverse(lon, lat, z float64) (float64, error) {
	d, err := s.shift(lon, lat)
	return z - d, err
}

func (s *VerticalShift) shift(lon, lat float64) (float64, error) {
	lam, phi := lon*degToRad, lat*degToRad
	for _, g := range s.Grids {
		if g.contains(lam, phi) {
			v, err := g.value(lam, phi)
			return s.Multiplier * v, err
		}
	}
	return 0, fmt.Errorf("%w: (%v, %v) is outside the vertical grids", ErrOutsideDomain, lon, lat)
}
