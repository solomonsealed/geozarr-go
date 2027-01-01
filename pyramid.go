package geozarr

import (
	"context"
	"encoding/binary"
	"fmt"
	"iter"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"

	zarr "github.com/solomonsealed/zarr-go"
)

// Multiscales pyramids: levels coarsened from a dataset as xarray's
// Dataset.coarsen(..., boundary="trim") reduces it, laid out under a group
// as the multiscales convention describes.

// PyramidOptions are the options of BuildPyramid.
type PyramidOptions struct {
	// Levels is the number of levels, the dataset's own included (at
	// least 1).
	Levels int
	// Factor is the ratio of the cell sizes of successive levels (2 by
	// default).
	Factor int
	// Resampling is how a level's cells are computed from the Factor ×
	// Factor cells of the level before: "nearest" (the default) takes the
	// cell at the centre of the window (index Factor/2 along each
	// dimension, as GDAL's nearest overviews do), "average" their mean,
	// leaving NaN out (as xarray's mean does). Coordinates along the
	// spatial dimensions are always averaged, as coarsen's coord_func.
	Resampling string
	// Attrs are the attributes of the pyramid's group, to which the
	// multiscales layout is added (and the spatial and proj conventions'
	// properties, for a georeferenced dataset).
	Attrs Attrs
}

// A Pyramid is a dataset and the levels coarsened from it, with the
// attributes of the group that lays them out.
type Pyramid struct {
	// Levels are the datasets of the levels, finest first: the dataset the
	// pyramid was built from, then each level coarsened from the one
	// before.
	Levels []*DatasetSpec
	// Attrs are the attributes of the pyramid's group: the multiscales
	// convention's layout of the levels, stored as the subgroups "0",
	// "1", ... of the group (each derived from the one before, with
	// transform scale [Factor, Factor]). When the dataset is georeferenced
	// (rioxarray finds its bounds), the layout entries also give each
	// level's spatial:transform and spatial:shape, and the group the
	// spatial convention's spatial:dimensions, spatial:bbox and
	// spatial:registration, and the proj convention's properties: the
	// dataset's own (proj:code, proj:wkt2, proj:projjson), else the WKT
	// of its grid mapping (crs_wkt or spatial_ref) as proj:wkt2.
	Attrs Attrs
}

// BuildPyramid builds a multiscales pyramid of a dataset, coarsening its
// spatial dimensions (rioxarray's x and y dimensions) by opts.Factor from
// one level to the next, as xarray's Dataset.coarsen does with
// boundary="trim": the cells left over at the end of a dimension are
// dropped. Variables keep their attributes and encodings (averages of
// integers are float64, as in xarray). A transform stored in a level
// (a grid mapping's GeoTransform, or the spatial convention's
// spatial:transform) is rescaled as rioxarray's write_transform writes
// it, and so are those in the attributes of the arrays. A node-registered
// one becomes pixel-registered in the coarser levels.
//
// Besides the levels it returns, it needs memory for a few rows of cells.
func BuildPyramid(ds *DatasetSpec, opts *PyramidOptions) (*Pyramid, error) {
	o := PyramidOptions{Factor: 2, Resampling: "nearest"}
	if opts != nil {
		o.Levels, o.Attrs = opts.Levels, opts.Attrs
		if opts.Factor != 0 {
			o.Factor = opts.Factor
		}
		if opts.Resampling != "" {
			o.Resampling = opts.Resampling
		}
	}
	switch {
	case o.Levels < 1:
		return nil, fmt.Errorf("geozarr: a pyramid needs at least 1 level, not %d", o.Levels)
	case o.Factor < 2:
		return nil, fmt.Errorf("geozarr: the factor between pyramid levels must be at least 2, not %d", o.Factor)
	case o.Resampling != "nearest" && o.Resampling != "average":
		return nil, fmt.Errorf("geozarr: resampling %q is not \"nearest\" or \"average\"", o.Resampling)
	}
	sizes, err := ds.dimLengths()
	if err != nil {
		return nil, err
	}
	y, x, ok := ds.spatialDims(nil)
	if !ok {
		return nil, fmt.Errorf("%w: x and y dimensions not found", ErrNoSpatialDims)
	}
	dims := ds.dimNames()
	for _, v := range ds.Variables {
		averaged := o.Resampling == "average" || ds.isCoord(v, dims)
		if averaged && (slices.Contains(v.Dims, y) || slices.Contains(v.Dims, x)) && !numericVar(v) {
			return nil, fmt.Errorf("geozarr: cannot average variable %q of %s", v.Name, dataKind(v))
		}
	}
	for i, ny, nx := 1, sizes[y], sizes[x]; i < o.Levels; i++ {
		if ny, nx = ny/uint64(o.Factor), nx/uint64(o.Factor); ny == 0 || nx == 0 {
			return nil, fmt.Errorf("geozarr: pyramid level %d would be empty (%s %d, %s %d, factor %d)", i, y, sizes[y], x, sizes[x], o.Factor)
		}
	}

	// The georeferencing, if rioxarray finds the dataset's bounds.
	g := ds.grid()
	var bbox []float64
	var transforms []Affine
	if l, b, r, t, err := g.Bounds(false); err == nil {
		bbox = []float64{l, b, r, t}
		t0, err := g.Transform(false)
		if err != nil {
			return nil, err
		}
		transforms = []Affine{t0}
	}

	p := &Pyramid{Levels: []*DatasetSpec{ds}}
	windows := map[string]int{y: o.Factor, x: o.Factor}
	for i := 1; i < o.Levels; i++ {
		lvl, err := p.Levels[i-1].coarsen(windows, o.Resampling)
		if err != nil {
			return nil, err
		}
		var t *Affine
		if transforms != nil {
			transforms = append(transforms, transforms[i-1].Mul(scale(float64(o.Factor), float64(o.Factor))))
			t = &transforms[i]
		}
		if err := lvl.rescale(y, x, float64(o.Factor), t); err != nil {
			return nil, err
		}
		p.Levels = append(p.Levels, lvl)
	}

	// The group's attributes.
	layout := make([]any, o.Levels)
	f := float64(o.Factor)
	for i, lvl := range p.Levels {
		e := NewAttrs("asset", strconv.Itoa(i))
		if i > 0 {
			e.Set("derived_from", strconv.Itoa(i-1))
			e.Set("transform", NewAttrs("scale", []any{f, f}, "translation", []any{0.0, 0.0}))
		}
		if transforms != nil {
			t := transforms[i]
			s := lvl.dimSizes()
			e.Set("spatial:transform", []any{t[0], t[1], t[2], t[3], t[4], t[5]})
			e.Set("spatial:shape", []any{int64(s[y]), int64(s[x])})
		}
		layout[i] = e
	}
	attrs, err := MultiscalesConvention.InsertAttrs(o.Attrs, NewAttrs("multiscales", NewAttrs("layout", layout, "resampling_method", o.Resampling)), "", false)
	if err != nil {
		return nil, err
	}
	if transforms != nil {
		spatial := NewAttrs("spatial:dimensions", []any{y, x}, "spatial:bbox", toAnySlice(bbox), "spatial:registration", "pixel")
		if attrs, err = SpatialConvention.InsertAttrs(attrs, spatial, "", false); err != nil {
			return nil, err
		}
		if proj := ds.projAttrs(); proj != nil {
			if attrs, err = ProjConvention.InsertAttrs(attrs, proj, "", false); err != nil {
				return nil, err
			}
		}
	}
	p.Attrs = attrs
	return p, nil
}

// Write writes the pyramid to the group at path of a store: each level to
// the subgroup named by its index, as Write writes a dataset (with xarray's
// to_zarr), all levels at the same time, and then its attributes to the
// group. A reader who finds the layout there finds every level complete. The
// store's metadata is consolidated last, unless opts.Consolidated is false.
// opts.Mode is "w-" (the default, failing if the group exists) or "w"
// (replacing it); AppendDim and Region do not apply.
//
// It checks and encodes every level before it writes the group, so a pyramid
// it refuses leaves the store as it was. If the store fails partway through,
// the group has no layout, and its levels hold what was written until then;
// the error names the first level that failed. A write has up to 16 calls of
// the store in progress for each level.
func (p *Pyramid) Write(ctx context.Context, store zarr.WritableStore, path string, opts *WriteOptions) error {
	var o WriteOptions
	if opts != nil {
		o = *opts
	}
	switch {
	case o.AppendDim != "" || o.Region != nil:
		return fmt.Errorf("geozarr: a pyramid cannot be appended to or written in regions")
	case o.Mode == "":
		o.Mode = "w-"
	case o.Mode != "w-" && o.Mode != "w":
		return fmt.Errorf("geozarr: a pyramid is written in mode \"w-\" or \"w\", not %q", o.Mode)
	}
	// Check and encode the group and every level before writing any of
	// them, so a pyramid Write refuses leaves the store as it was.
	gw, err := prepareWrite(ctx, store, path, &DatasetSpec{Attrs: p.Attrs}, &o)
	if err != nil {
		return err
	}
	levels := make([]*writer, len(p.Levels))
	for i, lvl := range p.Levels {
		no := false
		lo := o
		lo.Mode, lo.Consolidated = "w-", &no
		if levels[i], err = newWriter(store, joinKey(path, strconv.Itoa(i)), lvl, &lo); err == nil {
			levels[i].empty = gw.empty
			err = levels[i].prepare(ctx)
		}
		if err != nil {
			return fmt.Errorf("%w (pyramid level %d)", err, i)
		}
	}
	// The group first, empty: this clears what was there, and takes it out of
	// the consolidated metadata of the groups above. Its attributes come
	// after the levels that they promise.
	if _, err := zarr.CreateGroup(ctx, store, gw.path, zarr.GroupSpec{ZarrFormat: gw.format}, &zarr.CreateOptions{Overwrite: gw.mode == "w"}); err != nil {
		return err
	}
	if err := gw.refreshSummaries(ctx, false); err != nil {
		return err
	}
	if err := applyLevels(ctx, levels); err != nil {
		return err
	}
	for _, lw := range levels {
		maps.Copy(gw.stored, lw.stored)
	}
	if err := gw.writeAttrs(ctx, gw.path, gw.groupAttrs); err != nil {
		return err
	}
	return gw.applySummaries(ctx)
}

// applyLevels writes the levels' groups and variables at the same time. If
// one fails, it stops the others, waits for them and returns the error.
func applyLevels(ctx context.Context, levels []*writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	for i, lw := range levels {
		wg.Go(func() {
			if err := lw.applyNodes(ctx); err != nil {
				once.Do(func() { first = fmt.Errorf("%w (pyramid level %d)", err, i) })
				cancel()
			}
		})
	}
	wg.Wait()
	return first
}

// dimNames returns the dataset's dimensions.
func (ds *DatasetSpec) dimNames() map[string]bool {
	out := map[string]bool{}
	for d := range ds.dimSizes() {
		out[d] = true
	}
	return out
}

// isCoord reports whether v is one of xarray's coordinates of the
// dataset: declared one, or named after its dimension.
func (ds *DatasetSpec) isCoord(v *VariableSpec, dims map[string]bool) bool {
	return v.Coord || dims[v.Name]
}

// numericVar reports whether a variable holds integers or floats.
func numericVar(v *VariableSpec) bool {
	if v.Data == nil || v.Data.Values == nil {
		return false
	}
	switch v.Data.Values.DataType.Name {
	case "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64", "float16", "float32", "float64":
		return true
	}
	return false
}

func dataKind(v *VariableSpec) string {
	switch {
	case v.Data == nil:
		return "no values"
	case v.Data.Values == nil:
		return "dates"
	}
	return v.Data.Values.DataType.Name
}

// coarsen is Dataset.coarsen(windows, boundary="trim") reduced as
// resampling says ("average" for mean, "nearest" for the centre of each
// window); coordinates are averaged. The dataset's own encoding is not
// kept, as xarray's coarsen does not keep it.
func (ds *DatasetSpec) coarsen(windows map[string]int, resampling string) (*DatasetSpec, error) {
	dims := ds.dimNames()
	out := &DatasetSpec{Attrs: ds.Attrs.Clone()}
	for _, v := range ds.Variables {
		method := resampling
		if ds.isCoord(v, dims) {
			method = "average"
		}
		c, err := v.coarsen(windows, method)
		if err != nil {
			return nil, err
		}
		out.Variables = append(out.Variables, c)
	}
	return out, nil
}

// coarsen is Variable.coarsen(windows, func, boundary="trim"), with func
// duck_array_ops.mean for "average" and the centre of the window for
// "nearest". A variable without the windows' dimensions is kept as it
// is.
func (v *VariableSpec) coarsen(windows map[string]int, method string) (*VariableSpec, error) {
	c := *v
	c.Attrs = v.Attrs.Clone()
	c.Encoding = map[string]any{}
	for k, x := range v.Encoding {
		c.Encoding[k] = x
	}
	shape := v.shape()
	factors, outShape := make([]uint64, len(shape)), make([]uint64, len(shape))
	windowed := false
	for i, d := range v.Dims {
		factors[i] = 1
		if f, ok := windows[d]; ok {
			factors[i], windowed = uint64(f), true
		}
		outShape[i] = shape[i] / factors[i]
	}
	if !windowed {
		return &c, nil
	}
	if method == "nearest" {
		centre := make([]uint64, len(shape))
		for i, f := range factors {
			centre[i] = f / 2
		}
		c.Data = v.Data.pick(flatIndices(shape, centre, factors, outShape), outShape)
		return &c, nil
	}
	if !numericVar(v) {
		return nil, fmt.Errorf("geozarr: cannot average variable %q of %s", v.Name, dataKind(v))
	}
	means, err := average(v.Data.Values, factors, outShape)
	if err != nil {
		return nil, err
	}
	c.Data = &Data{Values: means}
	return &c, nil
}

// flatIndices yields the flat indices, in C order, of the elements
// start[k] + step[k]*i (0 <= i < count[k]) along each axis k of an array
// of the given shape.
func flatIndices(shape, start, step, count []uint64) iter.Seq[int] {
	return func(yield func(int) bool) {
		var along func(k, flat int) bool
		along = func(k, flat int) bool {
			if k == len(shape) {
				return yield(flat)
			}
			flat = flat*int(shape[k]) + int(start[k])
			for range count[k] {
				if !along(k+1, flat) {
					return false
				}
				flat += int(step[k])
			}
			return true
		}
		along(0, 0)
	}
}

// pick returns the elements at the flat indices idx, of the given shape.
func (d *Data) pick(idx iter.Seq[int], shape []uint64) *Data {
	out := &zarr.NDArray{Shape: shape}
	n := out.Len()
	if d.Values == nil {
		dates := make([]Date, 0, n)
		for i := range idx {
			dates = append(dates, d.Dates[i])
		}
		return &Data{Dates: dates, Shape: shape}
	}
	in := d.Values
	out.DataType = in.DataType
	if in.DataType.Variable() {
		out.Strings = make([]string, 0, n)
		for i := range idx {
			out.Strings = append(out.Strings, in.Strings[i])
		}
		return &Data{Values: out}
	}
	size := in.DataType.Size
	out.Data = make([]byte, 0, n*size)
	for i := range idx {
		out.Data = append(out.Data, in.Data[i*size:(i+1)*size]...)
	}
	return &Data{Values: out}
}

// average is the mean of each window of factors cells of an array, without
// the cells after the last window along each dimension: NumPy's nanmean of
// floats, in their data type, or its mean of integers, in float64. Besides
// the result, it needs memory for a row of cells and a row of means.
func average(in *zarr.NDArray, factors, outShape []uint64) (*zarr.NDArray, error) {
	if len(in.Data) != in.Len()*in.DataType.Size {
		return nil, fmt.Errorf("geozarr: %d bytes for shape %v of %s", len(in.Data), in.Shape, in.DataType)
	}
	switch in.DataType.Name {
	case "float16", "float32":
		return averageIn[float32](in, factors, outShape)
	}
	return averageIn[float64](in, factors, outShape)
}

// averageIn is average with sums in T: NumPy adds float16 and float32 in
// float32, and rounds a float16 sum each time it stores it.
func averageIn[T float32 | float64](in *zarr.NDArray, factors, outShape []uint64) (*zarr.NDArray, error) {
	out := &zarr.NDArray{Shape: outShape, DataType: in.DataType}
	if in.DataType.Kind != zarr.KindFloat {
		out.DataType = zarr.MustDataType("float64")
	}
	out.Data = make([]byte, 0, out.Len()*out.DataType.Size)

	// The order of the additions decides the last bits of a sum. NumPy goes
	// through the array, trimmed to whole windows, in C order. It sums a run,
	// the cells of a window that follow each other there, pairwise, and adds
	// it to the window's sum. A run goes along the last dimension, and on
	// along the one before if the last has only one window, and so on.
	run := 1
	for i := len(factors) - 1; i >= 0; i-- {
		run *= int(factors[i])
		if outShape[i] != 1 {
			break
		}
	}

	// A row is the cells along the last dimension.
	last := len(factors) - 1
	rows, zeros, ones := in.Shape[:last], make([]uint64, last), slices.Repeat([]uint64{1}, last)
	windowRows := slices.Collect(flatIndices(rows, zeros, ones, factors[:last])) // from a window's first
	size, length, trimmed := in.DataType.Size, int(in.Shape[last]), int(outShape[last]*factors[last])
	half := in.DataType.Name == "float16"
	var cells []T
	var err error
	sums, counts, means := make([]T, outShape[last]), make([]int, outShape[last]), make([]float64, outShape[last])
	for first := range flatIndices(rows, zeros, factors[:last], outShape[:last]) {
		clear(sums)
		clear(counts)
		for _, row := range windowRows {
			at := (first + row) * length * size
			if cells, err = appendFloats(cells, in.Data[at:at+trimmed*size], in.DataType); err != nil {
				return nil, err
			}
			if len(cells) < run {
				continue // the run goes on in the next row
			}
			for i := range sums {
				sum, n := pairwiseSum(cells[i*run : (i+1)*run])
				sums[i] += sum
				if half {
					sums[i] = T(roundHalf(float64(sums[i])))
				}
				counts[i] += n
			}
			cells = cells[:0]
		}
		for i, sum := range sums {
			if means[i] = float64(sum) / float64(counts[i]); math.IsNaN(means[i]) {
				means[i] = nanValue()
			}
		}
		if out.Data, err = appendElements(out.Data, means, out.DataType); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// appendFloats appends the elements of a numeric data type in src.
func appendFloats[T float32 | float64](dst []T, src []byte, dt zarr.DataType) ([]T, error) {
	le := binary.LittleEndian
	switch dt.Name {
	case "int8":
		for _, b := range src {
			dst = append(dst, T(int8(b)))
		}
	case "uint8":
		for _, b := range src {
			dst = append(dst, T(b))
		}
	case "int16":
		for ; len(src) > 0; src = src[2:] {
			dst = append(dst, T(int16(le.Uint16(src))))
		}
	case "uint16":
		for ; len(src) > 0; src = src[2:] {
			dst = append(dst, T(le.Uint16(src)))
		}
	case "int32":
		for ; len(src) > 0; src = src[4:] {
			dst = append(dst, T(int32(le.Uint32(src))))
		}
	case "uint32":
		for ; len(src) > 0; src = src[4:] {
			dst = append(dst, T(le.Uint32(src)))
		}
	case "float32":
		for ; len(src) > 0; src = src[4:] {
			dst = append(dst, T(math.Float32frombits(le.Uint32(src))))
		}
	case "float64":
		for ; len(src) > 0; src = src[8:] {
			dst = append(dst, T(math.Float64frombits(le.Uint64(src))))
		}
	default: // float16, int64 and uint64
		vals, err := zarr.Convert[T](&zarr.NDArray{Shape: []uint64{uint64(len(src) / dt.Size)}, DataType: dt, Data: src})
		return append(dst, vals...), err
	}
	return dst, nil
}

// appendElements appends vals as elements of a float data type.
func appendElements(dst []byte, vals []float64, dt zarr.DataType) ([]byte, error) {
	switch dt.Name {
	case "float32":
		for _, v := range vals {
			dst = binary.LittleEndian.AppendUint32(dst, math.Float32bits(float32(v)))
		}
	case "float64":
		for _, v := range vals {
			dst = binary.LittleEndian.AppendUint64(dst, math.Float64bits(v))
		}
	default: // float16
		nd, err := zarr.FromValues([]uint64{uint64(len(vals))}, dt, vals)
		if err != nil {
			return nil, err
		}
		dst = append(dst, nd.Data...)
	}
	return dst, nil
}

// pairwiseSum is NumPy's pairwise_sum of v, with NaN as 0, and the number of
// the other values: it adds one at a time below 8, to 8 accumulators up to
// 128, and halves (at a multiple of 8) above.
func pairwiseSum[T float32 | float64](v []T) (sum T, n int) {
	if len(v) > 128 {
		half := len(v) / 2
		half -= half % 8
		a, na := pairwiseSum(v[:half])
		b, nb := pairwiseSum(v[half:])
		return a + b, na + nb
	}
	if len(v) >= 8 {
		var r [8]T
		for ; len(v) >= 8; v = v[8:] {
			for k, x := range v[:8] {
				if x == x {
					r[k] += x
					n++
				}
			}
		}
		sum = ((r[0] + r[1]) + (r[2] + r[3])) + ((r[4] + r[5]) + (r[6] + r[7]))
	}
	for _, x := range v {
		if x == x {
			sum += x
			n++
		}
	}
	return sum, n
}

// grid returns the dataset's georeferencing as rioxarray's accessor of
// the Dataset finds it.
func (ds *DatasetSpec) grid() *Grid {
	g := &Grid{}
	y, x, ok := ds.spatialDims(nil)
	if ok {
		sizes := ds.dimSizes()
		g.XDim, g.YDim = x, y
		g.Width, g.Height = int(sizes[x]), int(sizes[y])
	}
	g.Stored, g.storedErr = ds.storedTransform()
	// A variable named after a dimension is a coordinate, of any
	// dimensions.
	cx, cy := ds.Variable(x), ds.Variable(y)
	if ok && cx != nil && cy != nil {
		g.coords = true
		g.coordErr = oneDimensional(x, len(cx.Dims), y, len(cy.Dims))
		if g.coordErr == nil {
			g.x0, g.x1, g.coordErr = cx.ends()
		}
		if g.coordErr == nil {
			g.y0, g.y1, g.coordErr = cy.ends()
		}
	}
	// As in Dataset.grid, a grid mapping that is not a coordinate comes last.
	if gm, err := ds.gridMappingName(); err == nil {
		if v := ds.gridMapping(gm); v != nil && !v.Coord {
			g.addGeoTransform(v.Attrs.Map())
		}
	}
	return g
}

// ends returns the first and last values of a 1-D coordinate.
func (v *VariableSpec) ends() (float64, float64, error) {
	shape := v.shape()
	if len(shape) != 1 || shape[0] == 0 {
		return 0, 0, fmt.Errorf("%w: unable to determine bounds from coordinates", ErrNoDataInBounds)
	}
	if !numericVar(v) {
		return 0, 0, fmt.Errorf("geozarr: coordinate %q of %s is not numeric", v.Name, dataKind(v))
	}
	f, err := v.Data.Float64s()
	if err != nil {
		return 0, 0, err
	}
	return f[0], f[len(f)-1], nil
}

// rescale makes the georeferencing of the level, which coarsen keeps as it is
// in the level before, that of its own cells, f times larger along y and x.
// t is the dataset's transform, nil if it has none: then each stored
// transform is rescaled on its own, as those of the arrays always are.
func (ds *DatasetSpec) rescale(y, x string, f float64, t *Affine) error {
	sizes := ds.dimSizes()
	h, w := int(sizes[y]), int(sizes[x])
	group, _ := spatialAttrs(ds.Attrs) // Write refuses what it cannot read
	for _, v := range ds.Variables {
		if slices.Contains(v.Dims, y) && slices.Contains(v.Dims, x) {
			v.Attrs = rescaledSpatial(v.Attrs, group, h, w, f, t)
		} else if t == nil && len(v.Dims) == 0 {
			// A grid mapping, one of several.
			if gt, _ := storedTransform(&Variable{Attributes: v.Attrs.Map()}, nil); gt != nil {
				v.Attrs.Set("GeoTransform", gdalTransformString(gt.Mul(scale(f, f))))
			}
		}
	}
	ds.Attrs = rescaledSpatial(ds.Attrs, nil, h, w, f, t)
	if t == nil {
		return nil
	}
	return ds.rescaleTransform(*t)
}

// rescaledSpatial returns the attributes of an array or a dataset with what
// they say of its grid (spatial:transform, spatial:registration,
// spatial:shape and spatial:bbox, or a "transform") true of one of h × w
// cells, f times larger. An array inherits group, the dataset's attributes.
// t is the transform of the new grid, nil if only the attributes can tell.
func rescaledSpatial(attrs Attrs, group map[string]any, h, w int, f float64, t *Affine) Attrs {
	own, err := spatialAttrs(attrs)
	if err != nil {
		return attrs
	}
	out := attrs.Clone()
	if l, ok := own["transform"].([]any); ok {
		if old, err := storedTransform(nil, map[string]any{"transform": l}); err == nil {
			r := old.Mul(scale(f, f))
			out.Set("transform", append(toAnySlice(r[:]), l[6:]...))
		}
		delete(own, "transform")
	}
	_, hasTransform := own["spatial:transform"]
	_, hasRegistration := own["spatial:registration"]
	// The convention's properties count here whether or not own declares it.
	own["zarr_conventions"] = []any{map[string]any{"name": "spatial:"}}
	all := inheritConventions(own, group)
	if placed := hasTransform || hasRegistration; placed || t == nil {
		if old, err := storedTransform(nil, nodeToPixel(all)); err == nil && old != nil {
			r := old.Mul(scale(f, f))
			t = &r
			if placed {
				out.Set("spatial:transform", toAnySlice(r[:]))
			}
		}
		if placed && all["spatial:registration"] == "node" {
			out.Set("spatial:registration", "pixel")
		}
	}
	if _, ok := own["spatial:shape"]; ok {
		out.Set("spatial:shape", []any{int64(h), int64(w)})
	}
	if _, ok := own["spatial:bbox"]; ok && t != nil {
		west, south, east, north := arrayBounds(h, w, *t)
		out.Set("spatial:bbox", []any{west, south, east, north})
	}
	return out
}

// rescaleTransform records t as the level's transform wherever the
// dataset stores one, as rioxarray's write_transform does: in its grid
// mapping's GeoTransform, and its spatial convention properties.
func (ds *DatasetSpec) rescaleTransform(t Affine) error {
	gm, err := ds.gridMappingName()
	if err != nil {
		return err
	}
	if v := ds.gridMapping(gm); v != nil {
		if _, ok := v.Attrs.Get("GeoTransform"); ok {
			if err := ds.WriteTransform(t, nil); err != nil {
				return err
			}
		}
	}
	if _, ok := ds.Attrs.Get("spatial:transform"); ok {
		return ds.WriteTransform(t, &GeoOptions{Zarr: true})
	}
	return nil
}

// projAttrs returns the proj properties of a pyramid's group: the
// dataset's own, else its grid mapping's WKT as proj:wkt2.
func (ds *DatasetSpec) projAttrs() Attrs {
	var out Attrs
	for _, k := range projKeys {
		if v, ok := ds.Attrs.Get(k); ok {
			out.Set(k, v)
		}
	}
	if out != nil {
		return out
	}
	gm, err := ds.gridMappingName()
	if err != nil {
		return nil
	}
	v := ds.gridMapping(gm)
	if v == nil {
		return nil
	}
	wkt, ok := v.Attrs.Get("crs_wkt")
	if !ok {
		wkt, _ = v.Attrs.Get("spatial_ref")
	}
	if s, ok := wkt.(string); ok {
		return NewAttrs("proj:wkt2", s)
	}
	return nil
}
