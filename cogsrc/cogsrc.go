// Package cogsrc reads GeoTIFFs and Cloud Optimized GeoTIFFs as GeoZarr
// datasets, with geotiff-go: a file's image is a geozarr.Source laid out
// as xarray's rasterio backend (rioxarray 0.24) opens it, and its
// overviews are the levels of a multiscales layout.
//
//	st, _ := httpstore.New("https://copernicus-dem-30m.s3.amazonaws.com", nil)
//	ds, _ := cogsrc.Open(ctx, st, "Copernicus_DSM_COG_10_N70_00_E020_00_DEM/Copernicus_DSM_COG_10_N70_00_E020_00_DEM.tif", nil)
//	grid, _ := ds.Grid(ctx, cogsrc.DataName)
//
// The root group holds the file's first image as these arrays:
//
//   - band_data, the pixels: (band, y, x), or (y, x) for one band. Its
//     chunks are the file's tiles (or strips), so a read fetches only the
//     tiles it touches. Small strips are in shards of up to 1 MiB, and a
//     read fetches those of a shard together. Rows read one after another
//     are read ahead. Nodata is its _FillValue, and GDAL's SCALE and
//     OFFSET items its scale_factor and add_offset, so Variable.Read masks
//     and scales values as xarray does. For one band with a vertical CRS,
//     GDAL stores the two in the Z values of ModelPixelScale and
//     ModelTiepoint, and they are read from there. GDAL's metadata items
//     (the dataset's and the first band's), band descriptions and units are
//     attributes, as rioxarray reads them.
//   - x and y, the coordinates of the pixel centres, for a transform
//     without rotation, computed when they are read; band, the band
//     numbers from 1, for more than one band.
//   - spatial_ref, the grid mapping rioxarray writes: the transform
//     (GeoTransform), with PixelIsPoint files shifted as GDAL shifts them,
//     and the CRS of the GeoKeys.
//
// A CRS with an EPSG code is the code's, through geozarr.CRSFromCode; a
// code that is not built in is recorded, and Grid reports it until
// geozarr.RegisterCRS adds it. A user-defined CRS becomes a PROJ string,
// as libgeotiff's GTIFGetProj4Defn makes one, for the projections
// geozarr-go has; Open refuses one it can't translate (another
// projection, an EPSG projection code other than a UTM zone, or a datum,
// ellipsoid or unit code it doesn't know) with geozarr.ErrUnsupported.
// Vertical CRSs are left out, but for the unit of the heights, which a band
// has if the file gives it no other.
//
// A file with overviews also has a multiscales layout: level "." is the
// root, and the groups "1", "2", ... are its overviews, largest first,
// laid out as the root is. Dataset.Multiscales, LevelFor and OpenLevel
// choose and open them.
//
// Unlike rioxarray, cogsrc adds scale_factor and add_offset only when the
// file has others than 1 and 0 (rioxarray adds these to every raster, which
// makes xarray decode integers to floats), does not scale the values of bands
// whose scales or offsets differ (the attributes scales and offsets list
// them), drops the band dimension of a one-band image, and gives a rotated
// transform no coordinates (rioxarray computes 2-D xc and yc). Internal
// masks, RPCs and ground control points are not read. An image that only
// such points locate has no CRS, as in GDAL: the file's is that of the
// points, and rioxarray gives it to the pixels.
package cogsrc

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"

	geotiff "github.com/solomonsealed/geotiff-go"
	geozarr "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// The names of the arrays, as rioxarray names them.
const (
	// DataName is the pixels' variable, as xarray's rasterio backend
	// names it.
	DataName       = "band_data"
	gridMappingVar = "spatial_ref"
)

// Source returns a source reading a GeoTIFF's first image and its
// overviews. Its arrays read tiles through f, which is safe for
// concurrent use.
func Source(f *geotiff.File) geozarr.Source {
	return &source{f: f}
}

// Open opens the GeoTIFF at key in st (with geotiff.Open and opts) as a
// dataset.
func Open(ctx context.Context, st zarr.Store, key string, opts *geotiff.Options) (*geozarr.Dataset, error) {
	f, err := geotiff.Open(ctx, st, key, opts)
	if err != nil {
		return nil, err
	}
	return geozarr.Open(ctx, Source(f), "")
}

type source struct {
	f      *geotiff.File
	once   sync.Once
	groups map[string]*group // by path: "" for the root, "1", "2", ...
	err    error
}

type group struct {
	info   geozarr.GroupInfo
	arrays map[string]*array
}

// array is an array's metadata document and its chunks.
type array struct {
	doc []byte
	src zarr.ChunkSource
}

func (s *source) layout() error {
	s.once.Do(func() { s.groups, s.err = layout(s.f) })
	return s.err
}

func (s *source) Group(ctx context.Context, p string) (*geozarr.GroupInfo, error) {
	if err := s.layout(); err != nil {
		return nil, err
	}
	g, ok := s.groups[strings.Trim(p, "/")]
	if !ok {
		return nil, fmt.Errorf("cogsrc: %w: no group %q", zarr.ErrNotFound, p)
	}
	info := g.info
	info.Attributes = make(map[string]any, len(g.info.Attributes))
	for k, v := range g.info.Attributes {
		info.Attributes[k] = v
	}
	return &info, nil
}

func (s *source) OpenArray(ctx context.Context, p string) (*zarr.Array, error) {
	if err := s.layout(); err != nil {
		return nil, err
	}
	dir, name := path.Split(strings.Trim(p, "/"))
	var a *array
	if g, ok := s.groups[strings.TrimSuffix(dir, "/")]; ok {
		a = g.arrays[name]
	}
	if a == nil {
		return nil, fmt.Errorf("cogsrc: %w: no array %q", zarr.ErrNotFound, p)
	}
	return zarr.NewArray(a.doc, a.src, nil)
}

// layout lays out the file's first image as the root group and its
// overviews as the groups "1", "2", ...
func layout(f *geotiff.File) (map[string]*group, error) {
	img := f.Main()
	if img == nil {
		return nil, fmt.Errorf("cogsrc: %s has no image", f.Key())
	}
	common, err := describe(img)
	if err != nil {
		return nil, err
	}
	root, err := levelGroup(img, common)
	if err != nil {
		return nil, err
	}
	groups := map[string]*group{"": root}
	ovs := img.Overviews()
	if len(ovs) == 0 {
		return groups, nil
	}
	levels := []*geotiff.Image{img}
	for i, ov := range ovs {
		name := strconv.Itoa(i + 1)
		g, err := levelGroup(ov, common)
		if err != nil {
			return nil, fmt.Errorf("cogsrc: overview %d: %w", i+1, err)
		}
		groups[name] = g
		root.info.Groups = append(root.info.Groups, name)
		levels = append(levels, ov)
	}
	sort.Strings(root.info.Groups)
	if root.info.Attributes, err = multiscalesAttrs(levels); err != nil {
		return nil, err
	}
	return groups, nil
}

// multiscalesAttrs lays out the levels with the multiscales convention:
// the root ("."), then the overviews, each with its spatial:transform and
// spatial:shape, as BuildPyramid lays out a pyramid.
func multiscalesAttrs(levels []*geotiff.Image) (map[string]any, error) {
	layout := make([]any, len(levels))
	for i, img := range levels {
		asset := "."
		if i > 0 {
			asset = strconv.Itoa(i)
		}
		t := transformOf(img)
		layout[i] = geozarr.NewAttrs(
			"asset", asset,
			"spatial:transform", []any{t[0], t[1], t[2], t[3], t[4], t[5]},
			"spatial:shape", []any{int64(img.Height()), int64(img.Width())},
		)
	}
	attrs, err := geozarr.MultiscalesConvention.InsertAttrs(geozarr.NewAttrs(), geozarr.NewAttrs("multiscales", geozarr.NewAttrs("layout", layout)), "", false)
	if err != nil {
		return nil, err
	}
	t := transformOf(levels[0])
	spatial := geozarr.NewAttrs(
		"spatial:dimensions", []any{"y", "x"},
		"spatial:bbox", bbox(t, levels[0].Width(), levels[0].Height()),
		"spatial:registration", "pixel",
	)
	if attrs, err = geozarr.SpatialConvention.InsertAttrs(attrs, spatial, "", false); err != nil {
		return nil, err
	}
	// As zarr-go reads a group's attributes from its zarr.json.
	doc, err := json.Marshal(map[string]any{"attributes": attrs})
	if err != nil {
		return nil, err
	}
	return zarr.Attributes(doc)
}

// bbox is rasterio's array_bounds: the extremes of the image's corners.
func bbox(t geozarr.Affine, w, h int) []any {
	xs, ys := make([]float64, 4), make([]float64, 4)
	for i, c := range [][2]float64{{0, 0}, {0, float64(h)}, {float64(w), float64(h)}, {float64(w), 0}} {
		xs[i], ys[i] = t.Apply(c[0], c[1])
	}
	return []any{minOf(xs), minOf(ys), maxOf(xs), maxOf(ys)}
}

func minOf(v []float64) float64 {
	m := v[0]
	for _, x := range v[1:] {
		m = math.Min(m, x)
	}
	return m
}

func maxOf(v []float64) float64 {
	m := v[0]
	for _, x := range v[1:] {
		m = math.Max(m, x)
	}
	return m
}

// common is what every level of a file shares: the base image's data
// type, bands, attributes and CRS.
type common struct {
	dtype zarr.DataType
	bands int
	attrs map[string]any // band_data's
	crs   crsDef
}

func describe(img *geotiff.Image) (*common, error) {
	name := img.DataType()
	if name == "" || name == "bool" {
		return nil, fmt.Errorf("cogsrc: %w: samples of %d bits in sample format %d", geotiff.ErrUnsupported, img.BitsPerSample(), img.SampleFormat())
	}
	dt, err := zarr.ParseDataType(name)
	if err != nil {
		return nil, err
	}
	c := &common{dtype: dt, bands: img.Bands()}
	if c.attrs, err = dataAttrs(img, dt); err != nil {
		return nil, err
	}
	if c.crs, err = imageCRS(img); err != nil {
		return nil, err
	}
	return c, nil
}

// transformOf is the image's geotransform as rasterio gives it: the
// identity for an image without one.
func transformOf(img *geotiff.Image) geozarr.Affine {
	gt, ok := img.Transform()
	if !ok {
		return geozarr.Identity
	}
	return geozarr.AffineFromGDAL(gt)
}

// levelGroup lays out one image: band_data, its coordinates and its grid
// mapping.
func levelGroup(img *geotiff.Image, c *common) (*group, error) {
	w, h := img.Width(), img.Height()
	tw, th := img.TileSize()
	if w <= 0 || h <= 0 || tw <= 0 || th <= 0 {
		return nil, fmt.Errorf("cogsrc: image of %d × %d in blocks of %d × %d", w, h, tw, th)
	}
	g := &group{info: geozarr.GroupInfo{ZarrFormat: 3, Attributes: map[string]any{}}, arrays: map[string]*array{}}
	add := func(name string, spec zarr.ArraySpec, src zarr.ChunkSource) error {
		spec.Codecs = []zarr.CodecSpec{zarr.BytesLE()}
		doc, err := spec.Metadata()
		if err != nil {
			return fmt.Errorf("cogsrc: %s: %w", name, err)
		}
		g.arrays[name] = &array{doc: doc, src: src}
		g.info.Arrays = append(g.info.Arrays, name)
		return nil
	}

	t := transformOf(img)
	tiles := &tileSource{img: img, w: w, h: h, tw: tw, th: th, elem: c.dtype.Size}
	spec := zarr.ArraySpec{Type: c.dtype, Attributes: c.attrs}
	if c.bands == 1 {
		spec.Shape, spec.ChunkShape, spec.DimensionNames = []uint64{uint64(h), uint64(w)}, []uint64{uint64(th), uint64(tw)}, []string{"y", "x"}
	} else {
		tiles.bands = c.bands
		tiles.planar = img.PlanarConfig() == geotiff.PlanarPlanar
		cb := c.bands
		if tiles.planar {
			cb = 1
		}
		spec.Shape, spec.ChunkShape, spec.DimensionNames = []uint64{uint64(c.bands), uint64(h), uint64(w)}, []uint64{uint64(cb), uint64(th), uint64(tw)}, []string{"band", "y", "x"}
		band := make([]int64, c.bands)
		for i := range band {
			band[i] = int64(i + 1)
		}
		if err := add("band", vector("band", "int64", c.bands), int64Chunk(band)); err != nil {
			return nil, err
		}
	}
	src := tiles.sharded(&spec)
	if err := add(DataName, spec, src); err != nil {
		return nil, err
	}
	if x, y, ok := coords(t, w, h); ok {
		if err := add("x", x.spec("x"), x); err != nil {
			return nil, err
		}
		if err := add("y", y.spec("y"), y); err != nil {
			return nil, err
		}
	}
	gm, err := gridMapping(c.crs, t)
	if err != nil {
		return nil, err
	}
	if err := add(gridMappingVar, zarr.ArraySpec{Shape: []uint64{}, DataType: "int64", Attributes: gm}, int64Chunk{0}); err != nil {
		return nil, err
	}
	sort.Strings(g.info.Arrays)
	return g, nil
}

// vector is a 1-D array of n elements in one chunk.
func vector(dim, dtype string, n int) zarr.ArraySpec {
	return zarr.ArraySpec{Shape: []uint64{uint64(n)}, DataType: dtype, DimensionNames: []string{dim}}
}

// coords returns the coordinates of the pixel centres as rioxarray's
// affine_to_coords computes them from a transform that keeps the axes
// apart (affine's is_rectilinear) without rotating them: of t ∘
// translation(0.5, 0.5), at each column and row.
func coords(t geozarr.Affine, w, h int) (x, y axis, ok bool) {
	const eps = 1e-5 // affine's EPSILON
	a, b, c, d, e, f := t[0], t[1], t[2], t[3], t[4], t[5]
	rectilinear := math.Abs(a) < eps && math.Abs(e) < eps || math.Abs(d) < eps && math.Abs(b) < eps
	if !rectilinear || b == d && b != 0 {
		return axis{}, axis{}, false
	}
	// affine's __matmul__: t @ Affine.translation(0.5, 0.5).
	x = axis{n: w, step: a, first: float64(float64(a*0.5)+float64(b*0.5)) + c}
	y = axis{n: h, step: e, first: float64(float64(d*0.5)+float64(e*0.5)) + f}
	return x, y, true
}

// An axis is the coordinates of n pixel centres, a step apart. They are
// computed when they are read, a chunk at a time, because a file of a few
// bytes can claim 2^31 - 1 columns and rows.
type axis struct {
	n           int
	step, first float64
}

// axisChunk is the most coordinates in a chunk.
const axisChunk = 1 << 16

func (a axis) spec(dim string) zarr.ArraySpec {
	s := vector(dim, "float64", a.n)
	s.ChunkShape = []uint64{uint64(min(a.n, axisChunk))}
	return s
}

func (a axis) GetChunk(_ context.Context, coords []uint64, r zarr.ByteRange) ([]byte, bool, error) {
	size := min(a.n, axisChunk)
	if len(coords) != 1 || coords[0] > uint64((a.n-1)/size) {
		return nil, false, fmt.Errorf("cogsrc: chunk %v outside the coordinates", coords)
	}
	start := int(coords[0]) * size
	b := make([]byte, 8*size)
	for i := range min(size, a.n-start) {
		v := float64(float64(start+i)*a.step) + a.first
		binary.LittleEndian.PutUint64(b[8*i:], math.Float64bits(v))
	}
	data, err := r.Slice(b)
	return data, err == nil, err
}

// int64Chunk is the one chunk of a small array.
type int64Chunk []int64

func (c int64Chunk) GetChunk(_ context.Context, _ []uint64, r zarr.ByteRange) ([]byte, bool, error) {
	b := make([]byte, 8*len(c))
	for i, v := range c {
		binary.LittleEndian.PutUint64(b[8*i:], uint64(v))
	}
	data, err := r.Slice(b)
	return data, err == nil, err
}

// tileSource reads band_data's chunks, which are the image's tiles or
// strips: (band, y, x) chunks of every band of a block for a chunky
// image, of one band for a planar one, or (y, x) chunks for one band.
type tileSource struct {
	img          *geotiff.Image
	w, h, tw, th int
	bands        int // 0 for a (y, x) array
	planar       bool
	elem         int
}

func (s *tileSource) GetChunk(ctx context.Context, coords []uint64, r zarr.ByteRange) ([]byte, bool, error) {
	data, err := s.chunks(ctx, coords, 1)
	if err != nil {
		return nil, false, err
	}
	out, err := r.Slice(data)
	return out, err == nil, err
}

// chunkBands is the number of bands in a chunk.
func (s *tileSource) chunkBands() int {
	if s.planar {
		return 1
	}
	return max(s.bands, 1)
}

// chunkBytes is the size of a chunk.
func (s *tileSource) chunkBytes() int { return s.chunkBands() * s.th * s.tw * s.elem }

// chunks reads n chunks below each other, from the one at coords on, and
// returns their bytes one after another.
func (s *tileSource) chunks(ctx context.Context, coords []uint64, n int) ([]byte, error) {
	if len(coords) < 2 {
		return nil, fmt.Errorf("cogsrc: chunk %v", coords)
	}
	cy, cx := coords[len(coords)-2], coords[len(coords)-1]
	if cx >= uint64(s.w+s.tw-1)/uint64(s.tw) || cy >= uint64(s.h+s.th-1)/uint64(s.th) {
		return nil, fmt.Errorf("cogsrc: chunk %v outside the image", coords)
	}
	win := geotiff.Window{Col: int(cx) * s.tw, Row: int(cy) * s.th}
	win.Width, win.Height = min(s.tw, s.w-win.Col), min(n*s.th, s.h-win.Row)
	var opts *geotiff.ReadOptions
	if s.planar {
		if coords[0] >= uint64(s.bands) {
			return nil, fmt.Errorf("cogsrc: chunk %v outside the image", coords)
		}
		opts = &geotiff.ReadOptions{Bands: []int{int(coords[0])}}
	}
	nd, err := s.img.Read(ctx, win, opts)
	if err != nil {
		return nil, err
	}
	nb := s.chunkBands()
	if win.Width == s.tw && win.Height == n*s.th && (n == 1 || nb == 1) {
		return nd.Data, nil
	}
	// Each chunk has its bands one after another, and at the edges of the
	// image extends past it, with zeros.
	data := make([]byte, n*s.chunkBytes())
	row := win.Width * s.elem
	for b := range nb {
		for y := range win.Height {
			src := (b*win.Height + y) * row
			dst := ((y/s.th*nb+b)*s.th + y%s.th) * s.tw * s.elem
			copy(data[dst:dst+row], nd.Data[src:src+row])
		}
	}
	return data, nil
}
