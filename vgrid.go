package geozarr

import (
	"context"
	"fmt"
	"io"

	geodesy "github.com/solomonsealed/geodesy-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// A VerticalGrid is a grid of vertical offsets in metres, such as a geoid
// model's heights of the geoid above the ellipsoid, at nodes regularly
// spaced in longitude and latitude: a grid of PROJ's vgridshift. Grids
// are large (GEOID18 and EGM2008 are tens to hundreds of megabytes), and
// are read from a file (ReadGTX) or from a dataset (ReadVerticalGrid), or
// made from values (NewVerticalGrid). See geodesy.VerticalGrid.
type VerticalGrid = geodesy.VerticalGrid

// VerticalGridOptions are the options of ReadVerticalGrid: West, South,
// East and North (degrees), unless all are 0, limit the grid read to the
// nodes that points within them interpolate between. Longitudes may use
// either the -180–180 or 0–360 convention, regardless of the grid's
// longitudes. An east below west crosses the longitude seam. See
// geodesy.VerticalGridOptions.
type VerticalGridOptions = geodesy.VerticalGridOptions

// A VerticalShift is PROJ's vgridshift: it adds Multiplier times the value
// of a grid to heights, from the first of Grids that covers a point. See
// geodesy.VerticalShift.
type VerticalShift = geodesy.VerticalShift

// NewVerticalGrid returns a grid of width × height values (metres), given
// row by row, as geodesy.NewVerticalGrid does: the value at column i and
// row j lies at longitude lon0 + i·dlon and latitude lat0 + j·dlat. dlat
// (or dlon) is negative for rows from the north, as GeoTIFF stores them.
// NaN marks nodes without data.
func NewVerticalGrid(lon0, lat0, dlon, dlat float64, width, height int, values []float32) (*VerticalGrid, error) {
	return geodesy.NewVerticalGrid(lon0, lat0, dlon, dlat, width, height, values)
}

// ReadGTX reads a grid in the GTX format of NOAA's VDatum, which PROJ
// reads too (egm96_15.gtx, say), as geodesy.ReadGTX does. It makes room
// for the values as they arrive, so a file shorter than its header claims
// fails with io.ErrUnexpectedEOF having allocated in proportion to what it
// holds.
func ReadGTX(r io.Reader) (*VerticalGrid, error) { return geodesy.ReadGTX(r) }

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
		w.ColStart, w.ColStop, w.RowStart, w.RowStop = opts.Window(lon0, lat0, dlon, dlat, g.Width, g.Height)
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
