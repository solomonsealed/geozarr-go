package geozarr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"

	zarr "github.com/solomonsealed/zarr-go"
)

// WriteOptions are the options of Write, as xarray's to_zarr takes them.
type WriteOptions struct {
	// Mode is "w-" (create, failing if a group or array is there; the
	// default), "w" (overwrite), "a" (add variables, overwrite those that
	// exist, append along AppendDim), "a-" (as "a", but leave the existing
	// variables without AppendDim alone) or "r+" (write a Region of
	// existing variables). With AppendDim the default is "a", with Region
	// "r+".
	Mode string
	// ZarrFormat is 3 (the default) or 2, for a new group.
	ZarrFormat int
	// Consolidated, if false, leaves out consolidating the store's root,
	// which Write does by default, except in mode "r+", and which needs a
	// store that can list its keys. Consolidated metadata already in the
	// store is kept current either way (see Write).
	Consolidated *bool
	// AppendDim is the dimension to append along.
	AppendDim string
	// Region maps dimensions to the [start, stop) range of them to write,
	// with 0 <= start <= stop <= the existing length of the dimension.
	Region map[string][2]int
	// WriteEmptyChunks stores chunks holding only the fill value.
	WriteEmptyChunks *bool
}

// Write writes a dataset to the group at path of a store as xarray's
// Dataset.to_zarr does (xarray 2026.9, zarr-python 3.4): the same
// metadata documents, byte for byte, and the same chunks.
//
// Values are CF-encoded as xarray encodes them: datetimes and timedeltas
// to numbers with units (and a calendar), packing with scale_factor and
// add_offset, masks with _FillValue and missing_value, casts to an
// encoding's dtype; floats get a NaN _FillValue. Coordinates other than
// dimension coordinates are named in "coordinates" attributes. Chunks
// are zarr-python's default unless the encoding gives them; the codecs are
// zarr-python's defaults (zstd for Zarr v3, blosc for Zarr v2) unless it
// gives others.
//
// An existing variable keeps its attributes and data type, and new values
// are encoded for them. Unlike xarray, Write refuses times that they cannot
// hold. A time coordinate that was created with a single step counts whole
// days, for example, so a step one hour later is refused. To append hours,
// create it with finer units ("hours since 1970-01-01") or a floating-point
// dtype in its encoding.
//
// Write checks and encodes the whole dataset before it changes the store,
// so a dataset it refuses leaves the store as it was. Unlike xarray, it
// also refuses a write that would leave the group's arrays with different
// lengths for one dimension, such as an append that leaves out a variable
// with the appended dimension, or a new variable shorter than the
// dimension. If the store fails partway through, what was written before
// the failure stays, and the error names the variable being written. The
// store's metadata is consolidated last, which reads every node of the
// store: if one cannot be read, the error says that the dataset is written.
// Variable names identify direct children of the group: they cannot contain
// '/' or NUL, or be the name of a metadata document, such as "zarr.json".
//
// An append stores the new values first, beyond the length that the arrays
// have, where no reader looks, and then the metadata, consolidated metadata
// last. Readers that open the group by its consolidated metadata find the
// old length, and then the new one. Others find arrays of different
// lengths, which Open refuses, while the metadata of one array after
// another is replaced. An append that fails leaves the group at its old
// length, and can be repeated. If the program stops while the metadata is
// replaced, or the store fails for good, some arrays can stay longer than
// others: appending the same values again completes the append. Variables
// without AppendDim are overwritten in place, once the new values are
// stored. In an Icechunk session, which shows nothing before its commit,
// each array grows before its values are stored, as xarray does it
// everywhere.
//
// Rewriting a Zarr v3 group's attributes drops the consolidated metadata
// in its zarr.json, as zarr-python does. The other consolidated metadata
// that describes the written group (that of the groups above it, and a
// Zarr v2 group's own .zmetadata) xarray leaves as it was, unless it
// consolidates it. Write brings it up to date instead: its entries for the
// written group become what consolidating that group gives, and its other
// entries stay. A store that cannot list its keys keeps it as it was.
func Write(ctx context.Context, store zarr.WritableStore, path string, ds *DatasetSpec, opts *WriteOptions) error {
	w, err := prepareWrite(ctx, store, path, ds, opts)
	if err != nil {
		return err
	}
	return w.apply(ctx)
}

// prepareWrite returns a writer with everything checked and encoded,
// having only read the store.
func prepareWrite(ctx context.Context, store zarr.WritableStore, path string, ds *DatasetSpec, opts *WriteOptions) (*writer, error) {
	w, err := newWriter(store, path, ds, opts)
	if err != nil {
		return nil, err
	}
	if err := w.prepare(ctx); err != nil {
		return nil, err
	}
	return w, nil
}

type writer struct {
	store  zarr.WritableStore
	stage  *stage // what store is during an append, unless it is a zarr.DirDeleter
	path   string
	ds     *DatasetSpec
	mode   string
	format int
	opts   WriteOptions
	region map[string][2]int

	existing *Dataset          // the group as it was, for modes other than "w"
	arrays   map[string]bool   // its arrays
	dims     map[string]uint64 // the dataset's dimensions

	consolidate bool            // consolidate the store's root
	empty       bool            // nothing is at the group's path when apply creates it
	listed      map[string]bool // the names found there otherwise (see checkFree)

	// What apply knows of the store: that the group and those above it are
	// there, and the documents of the arrays it has created, by key.
	above  bool
	stored map[string][]byte

	// What prepare decided, for apply to write.
	create     bool        // create the group (it is not there, in mode "a" or "a-")
	groupAttrs Attrs       // the group's encoded attributes (not in mode "r+")
	vars       []*writeVar // the variables to write, in order
}

// writeVar is a variable ready to write: its array to create, or the
// existing array with where to write in it.
type writeVar struct {
	name  string
	dims  []string
	path  string
	nd    *zarr.NDArray
	start []uint64

	// A new array.
	spec  zarr.ArraySpec
	attrs Attrs // its encoded attributes
	opts  *zarr.Options
	meta  *zarr.Metadata
	docs  []document // what the store will have for it, in the order to store it

	// An existing array, and its shape after an append (nil if unchanged).
	arr    *zarr.Array
	resize []uint64
}

// A document is a metadata document and its key.
type document struct {
	key string
	doc []byte
}

func newWriter(store zarr.WritableStore, path string, ds *DatasetSpec, opts *WriteOptions) (*writer, error) {
	w := &writer{store: store, path: strings.Trim(path, "/"), ds: ds, stored: map[string][]byte{}}
	if opts != nil {
		w.opts = *opts
	}
	mode := w.opts.Mode
	if mode == "" {
		switch {
		case w.opts.AppendDim != "":
			mode = "a"
		case w.opts.Region != nil:
			mode = "r+"
		default:
			mode = "w-"
		}
	}
	switch {
	case mode != "a" && mode != "a-" && w.opts.AppendDim != "":
		return nil, fmt.Errorf("geozarr: cannot set append_dim unless mode='a' or mode=None")
	case mode != "a" && mode != "a-" && mode != "r+" && w.opts.Region != nil:
		return nil, fmt.Errorf("geozarr: cannot set region unless mode='a', mode='a-', mode='r+' or mode=None")
	case !slices.Contains([]string{"w", "w-", "a", "a-", "r+"}, mode):
		return nil, fmt.Errorf("geozarr: the only supported options for mode are 'w', 'w-', 'a', 'a-', and 'r+', but mode=%q", mode)
	}
	w.mode = mode
	w.consolidate = mode != "r+" && (w.opts.Consolidated == nil || *w.opts.Consolidated)
	_, lists := store.(zarr.ListableStore)
	_, clears := store.(zarr.DirDeleter)
	w.empty = mode == "w" && (lists || clears) // it is cleared first
	if w.opts.AppendDim != "" && !clears {
		// Icechunk's store, a DirDeleter, refuses chunks outside an array, and
		// shows nothing before the commit.
		w.stage, w.store = newStage(store)
	}
	w.format = w.opts.ZarrFormat
	if w.format == 0 {
		w.format = 3
	}
	names := make(map[string]bool, len(ds.Variables))
	for _, v := range ds.Variables {
		if v.Name == "" {
			return nil, fmt.Errorf("geozarr: invalid name '' for a variable: names must have at least one character")
		}
		if strings.ContainsAny(v.Name, "/\x00") {
			return nil, fmt.Errorf("geozarr: invalid name %q for a variable: names cannot contain '/' or NUL", v.Name)
		}
		if names[v.Name] {
			return nil, fmt.Errorf("geozarr: variable name %q appears more than once in the dataset", v.Name)
		}
		names[v.Name] = true
	}
	var err error
	if w.dims, err = ds.dimLengths(); err != nil {
		return nil, err
	}
	return w, nil
}

// dimLengths checks that the dataset is one xarray can hold: each
// variable's dimensions name the axes of its values, the variables agree
// on the dimensions' lengths, and a variable named after a dimension has
// that dimension (it is its coordinate, and its index if it is 1-D). It
// returns the lengths.
func (ds *DatasetSpec) dimLengths() (map[string]uint64, error) {
	dims := map[string]uint64{}
	from := map[string]string{}
	for _, v := range ds.Variables {
		shape := v.shape()
		if len(shape) != len(v.Dims) {
			return nil, fmt.Errorf("geozarr: variable %q has dimensions %v for values of shape %v", v.Name, v.Dims, shape)
		}
		for i, d := range v.Dims {
			if n, ok := dims[d]; ok && n != shape[i] {
				return nil, fmt.Errorf("geozarr: conflicting sizes for dimension %q: length %d in %q and %d in %q", d, n, from[d], shape[i], v.Name)
			}
			dims[d], from[d] = shape[i], v.Name
		}
	}
	for _, v := range ds.Variables {
		if _, isDim := dims[v.Name]; isDim && !slices.Contains(v.Dims, v.Name) {
			return nil, fmt.Errorf("geozarr: variable %q has the name of a dimension but dimensions %v", v.Name, v.Dims)
		}
	}
	return dims, nil
}

func (v *VariableSpec) shape() []uint64 {
	switch {
	case v.Data == nil:
		return nil
	case v.Data.Values != nil:
		return v.Data.Values.Shape
	case v.Data.Shape != nil:
		return v.Data.Shape
	}
	return []uint64{uint64(len(v.Data.Dates))}
}

// prepare does everything a write checks, in xarray's order, and encodes
// every variable, reading the store but not changing it.
func (w *writer) prepare(ctx context.Context) error {
	if err := w.openGroup(ctx); err != nil {
		return err
	}
	vars := w.ds.Variables
	if w.region != nil {
		// Region writes leave the indexes (1-D dimension coordinates)
		// out.
		vars = slices.DeleteFunc(slices.Clone(vars), func(v *VariableSpec) bool {
			return slices.Equal(v.Dims, []string{v.Name})
		})
	}
	specs, attrs, err := encodeCoordinates(vars, w.ds.Attrs, w.dims)
	if err != nil {
		return err
	}
	var news, olds []*VariableSpec
	for _, v := range specs {
		if w.mode != "w" && w.arrays[v.Name] {
			olds = append(olds, v)
		} else {
			news = append(news, v)
		}
	}
	if w.mode == "r+" && len(news) > 0 {
		names := make([]string, len(news))
		for i, v := range news {
			names[i] = v.Name
		}
		return fmt.Errorf("geozarr: dataset contains non-pre-existing variables %v, which is not allowed in mode 'r+'; to allow writing new variables, use mode 'a'", names)
	}
	if a := w.opts.AppendDim; a != "" && !w.arrays[a] {
		if _, ok := w.existing.Dims[a]; !ok {
			return fmt.Errorf("geozarr: append_dim=%q does not match any existing dataset dimensions", a)
		}
	}
	var encoded []*encVar
	for _, v := range news {
		ev, err := newEncVar(v)
		if err != nil {
			return err
		}
		if err := ev.encodeCF(); err != nil {
			return err
		}
		encoded = append(encoded, ev)
	}
	for _, v := range olds {
		ev, err := w.encodeExisting(v)
		if err != nil {
			return err
		}
		encoded = append(encoded, ev)
	}
	if w.mode != "r+" {
		if w.groupAttrs, err = encodeAttrs(attrs); err != nil {
			return err
		}
	}
	for _, ev := range encoded {
		if w.arrays[ev.name] && w.leavesAlone(ev.dims) {
			continue
		}
		wv, err := w.prepareVariable(ctx, ev)
		if err != nil {
			return fmt.Errorf("%w (variable %q)", err, ev.name)
		}
		w.vars = append(w.vars, wv)
	}
	if err := w.resume(ctx); err != nil {
		return err
	}
	if err := w.checkDims(); err != nil {
		return err
	}
	return w.checkConsolidation(ctx)
}

// apply writes what prepare decided: the group, its attributes, each
// variable in order, then the consolidated metadata.
func (w *writer) apply(ctx context.Context) error {
	if err := w.applyNodes(ctx); err != nil {
		return err
	}
	return w.applySummaries(ctx)
}

// created reports whether the write creates its group.
func (w *writer) created() bool { return w.mode == "w" || w.mode == "w-" || w.create }

// applyNodes writes the group, its attributes and its variables.
func (w *writer) applyNodes(ctx context.Context) error {
	if w.created() {
		if _, err := zarr.CreateGroup(ctx, w.store, w.path, zarr.GroupSpec{ZarrFormat: w.format}, &zarr.CreateOptions{Overwrite: w.mode == "w"}); err != nil {
			return err
		}
		w.above = true
	}
	if w.mode != "r+" {
		if err := w.writeAttrs(ctx, w.path, w.groupAttrs); err != nil {
			return err
		}
	}
	if w.stage != nil {
		// Readers see at once what replaces values in place, so it goes last.
		inPlace := func(wv *writeVar) int { return b2i(wv.arr != nil && wv.resize == nil) }
		slices.SortStableFunc(w.vars, func(a, b *writeVar) int { return inPlace(a) - inPlace(b) })
	}
	for _, wv := range w.vars {
		if err := w.setVariable(ctx, wv); err != nil {
			return fmt.Errorf("%w (variable %q)", err, wv.name)
		}
		wv.nd = nil // written: its memory can be used for others
	}
	return nil
}

// applySummaries brings the store's consolidated metadata up to date with
// what was written.
func (w *writer) applySummaries(ctx context.Context) error {
	if w.mode == "r+" {
		return nil // nothing that consolidated metadata holds changed
	}
	if w.stage != nil {
		w.stage.err = nil
	}
	// The summaries below the root first: consolidating the root reads
	// them in zarr-go before v0.1.0.
	err := w.refreshSummaries(ctx, w.consolidate)
	if err == nil && w.consolidate {
		_, err = zarr.ConsolidateMetadata(ctx, w.knowing(), "")
	}
	if w.stage != nil {
		if err != nil && w.stage.err != nil {
			return fmt.Errorf("geozarr: consolidating the store's metadata: %w", err)
		}
		if err := w.stage.publish(ctx, w.path); err != nil {
			return err
		}
	}
	if err != nil {
		// Another node of the store, which zarr-go cannot read, is enough.
		return fmt.Errorf("geozarr: the dataset is written, but the store's consolidated metadata is not up to date: %w", err)
	}
	return nil
}

// checkDims refuses a write that would leave the group's arrays with
// different lengths for a dimension, which Open then refuses: the arrays
// the write leaves alone keep their shapes, appends lengthen theirs, and
// new arrays take the shapes of their values.
func (w *writer) checkDims() error {
	dims := map[string][]string{}
	shapes := map[string][]uint64{}
	for name, v := range w.existing.Variables {
		dims[name], shapes[name] = v.Dims, v.Shape
	}
	for _, wv := range w.vars {
		switch {
		case wv.arr == nil:
			dims[wv.name], shapes[wv.name] = wv.dims, wv.spec.Shape
		case wv.resize != nil:
			shapes[wv.name] = wv.resize
		}
	}
	type length struct {
		n  uint64
		in string // the variable
	}
	seen := map[string]length{}
	for _, name := range slices.Sorted(maps.Keys(shapes)) {
		for i, d := range dims[name] {
			n := shapes[name][i]
			first, ok := seen[d]
			switch {
			case !ok:
				seen[d] = length{n, name}
			case first.n != n:
				return fmt.Errorf("geozarr: the write would leave conflicting lengths for dimension %q: %d in %q and %d in %q", d, first.n, first.in, n, name)
			}
		}
	}
	return nil
}

// openGroup reads the group, if the mode keeps it, as zarr.open_group
// does in the write mode, and validates the region. It changes nothing:
// apply creates the group.
func (w *writer) openGroup(ctx context.Context) error {
	w.arrays = map[string]bool{}
	w.existing = &Dataset{Dims: map[string]uint64{}, Variables: map[string]*Variable{}}
	if w.mode == "w" || w.mode == "w-" {
		if err := w.checkFree(ctx, ""); err != nil {
			return err
		}
	} else {
		g, err := zarr.OpenGroup(ctx, w.store, w.path, nil)
		switch {
		case errors.Is(err, zarr.ErrNotFound) && w.mode != "r+":
			w.create = true
		case err != nil:
			return err
		default:
			w.format = g.ZarrFormat()
			ds, err := open(ctx, StoreSource(w.store), w.path, w.opts.AppendDim)
			if err != nil {
				return err
			}
			w.existing = ds
			for name := range ds.Variables {
				w.arrays[name] = true
			}
		}
	}
	if w.opts.Region != nil {
		w.region = map[string][2]int{}
		for d, r := range w.opts.Region {
			if _, ok := w.dims[d]; !ok {
				return fmt.Errorf("geozarr: all keys in region are not in Dataset dimensions, got %q", d)
			}
			if d == w.opts.AppendDim {
				return fmt.Errorf("geozarr: cannot list the same dimension in both append_dim and region, got %s in both", d)
			}
			switch {
			case r[0] < 0:
				return fmt.Errorf("geozarr: region [%d, %d) of dimension %q starts at a negative index", r[0], r[1], d)
			case r[1] < r[0]:
				return fmt.Errorf("geozarr: region [%d, %d) of dimension %q ends before it starts", r[0], r[1], d)
			}
			w.region[d] = r
		}
		for _, v := range w.ds.Variables {
			if !slices.ContainsFunc(v.Dims, func(d string) bool { _, ok := w.region[d]; return ok }) {
				return fmt.Errorf("geozarr: when setting region, all variables in the dataset to write must have at least one dimension in common with the region's dimensions, but %q does not", v.Name)
			}
		}
	}
	return nil
}

// encodeCoordinates is xarray's encode_dataset_coordinates: the
// "coordinates" attributes of the variables (and the dataset), naming the
// coordinates that are not dimension coordinates.
func encodeCoordinates(vars []*VariableSpec, attrs Attrs, dims map[string]uint64) ([]*VariableSpec, Attrs, error) {
	nonDim := map[string]bool{}
	for _, v := range vars {
		if _, isDim := dims[v.Name]; v.Coord && !isDim {
			nonDim[v.Name] = true
		}
	}
	for name := range nonDim {
		if strings.Contains(name, " ") {
			delete(nonDim, name) // saved as a data variable
		}
	}
	byName := map[string]*VariableSpec{}
	for _, v := range vars {
		byName[v.Name] = v
	}
	global := map[string]bool{}
	for n := range nonDim {
		global[n] = true
	}
	varCoords := map[string]map[string]bool{}
	notCoords := map[string]bool{}
	for coord := range nonDim {
		target := byName[coord].Dims
		for _, v := range vars {
			if !nonDim[v.Name] && !slices.Contains(v.Dims, v.Name) && subset(target, v.Dims) {
				if varCoords[v.Name] == nil {
					varCoords[v.Name] = map[string]bool{}
				}
				varCoords[v.Name][coord] = true
			}
			for _, k := range cfRelated {
				if s, ok := v.Encoding[k].(string); ok && strings.Contains(s, coord) {
					notCoords[coord] = true
					delete(global, coord)
				}
			}
		}
	}
	out := make([]*VariableSpec, len(vars))
	written := map[string]bool{}
	for i, v := range vars {
		c := *v
		c.Attrs = v.Attrs.Clone()
		c.Encoding = map[string]any{}
		for k, x := range v.Encoding {
			c.Encoding[k] = x
		}
		out[i] = &c
		_, inAttrs := c.Attrs.Get("coordinates")
		_, inEnc := c.Encoding["coordinates"]
		if inAttrs && inEnc {
			return nil, nil, fmt.Errorf("geozarr: 'coordinates' found in both attrs and encoding for variable %q", v.Name)
		}
		if a, ok := c.Attrs.Get("coordinates"); ok && a == nil || inEnc && c.Encoding["coordinates"] == nil {
			c.Attrs.Delete("coordinates")
			delete(c.Encoding, "coordinates")
			continue
		}
		coords := ""
		if e, ok := c.Encoding["coordinates"]; ok {
			delete(c.Encoding, "coordinates")
			s, isStr := e.(string)
			if !isStr {
				return nil, nil, fmt.Errorf("geozarr: coordinates encoding %v of %q is not a string", e, v.Name)
			}
			c.Attrs.Set("coordinates", s)
			coords = s
		} else if a, ok := c.Attrs.Get("coordinates"); ok {
			coords, _ = a.(string)
		}
		if coords == "" && len(varCoords[v.Name]) > 0 {
			var names []string
			for n := range varCoords[v.Name] {
				if !notCoords[n] {
					names = append(names, n)
				}
			}
			sort.Strings(names)
			if len(names) > 0 {
				c.Attrs.Set("coordinates", strings.Join(names, " "))
			}
		}
		if a, ok := c.Attrs.Get("coordinates"); ok {
			if s, ok := a.(string); ok {
				for _, n := range strings.Fields(s) {
					written[n] = true
				}
			}
		}
	}
	var globals []string
	for n := range global {
		if !written[n] {
			globals = append(globals, n)
		}
	}
	attrs = attrs.Clone()
	if len(globals) > 0 && !attrs.Has("coordinates") {
		sort.Strings(globals)
		attrs.Set("coordinates", strings.Join(globals, " "))
	}
	return out, attrs, nil
}

func subset(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

// leavesAlone reports whether the write leaves an existing variable with
// dimensions dims as it is: mode "a-" does, unless it appends to it.
func (w *writer) leavesAlone(dims []string) bool {
	return w.mode == "a-" && w.opts.AppendDim != "" && !slices.Contains(dims, w.opts.AppendDim)
}

// encodeExisting encodes values for an existing variable as xarray does:
// with the encoding its stored attributes give. It refuses times that would
// not read back with that encoding, which the variable keeps.
func (w *writer) encodeExisting(v *VariableSpec) (*encVar, error) {
	old := w.existing.Variables[v.Name]
	if err := old.decoder.badFill; err != nil {
		return nil, fmt.Errorf("geozarr: variable %q: %w", v.Name, err)
	}
	c := *v
	c.Encoding = map[string]any{}
	for k, x := range old.Encoding {
		c.Encoding[k] = x
	}
	ev, err := newEncVar(&c)
	if err != nil {
		return nil, err
	}
	nt, ot := ev.dtype(), dtypeOfName(old.DataType())
	if !(numeric(nt) && nt.kind != 'c' || nt.kind == 'c' || nt.kind == 'M' || nt.kind == 'b' || nt.kind == 'O' || (nt.kind == 'U' || nt.kind == 'S') && ot.kind == 'O') && nt != ot {
		return nil, fmt.Errorf("geozarr: mismatched dtypes for variable %s between Zarr store on disk and dataset to append: store has dtype %s but dataset to append has dtype %s", v.Name, ot, nt)
	}
	if !slices.Equal(v.Dims, old.Dims) {
		return nil, fmt.Errorf("%w: variable %q already exists with dimensions %v, written with %v", errUnsupported, v.Name, old.Dims, v.Dims)
	}
	for i, d := range old.Dims {
		size := old.Shape[i]
		if r, ok := w.region[d]; ok {
			if uint64(r[1]) > size {
				return nil, fmt.Errorf("geozarr: region [%d, %d) is out of bounds for dimension %q of length %d (variable %q)", r[0], r[1], d, size, v.Name)
			}
			size = uint64(r[1] - r[0])
		}
		if d != w.opts.AppendDim && size != ev.shape[i] {
			return nil, fmt.Errorf("geozarr: variable %q already exists with different dimension sizes", v.Name)
		}
	}
	// passthrough: an array of type datetime64 or timedelta64 has no units.
	isTime := nt.kind == 'M' || nt.kind == 'm' || len(v.Data.Dates) > 0
	ev.existing = isTime && !old.decoder.passthrough && !w.leavesAlone(v.Dims)
	if err := ev.encodeCF(); err != nil {
		return nil, err
	}
	return ev, nil
}

// dtypeOfName parses a decoded data type name ("float32",
// "datetime64[ns]", "StringDType()", "object").
func dtypeOfName(name string) dtype {
	if name == "object" {
		return dtObject
	}
	dt, err := parseNumpyDType(name)
	if err != nil {
		return dtype{kind: 'V'}
	}
	return dt
}

// encodeAttrs is encode_zarr_attr_value of every attribute, and refuses
// those that JSON cannot hold.
func encodeAttrs(attrs Attrs) (Attrs, error) {
	out := make(Attrs, len(attrs))
	for i, a := range attrs {
		v, err := attrValue(a.Value)
		if err == nil {
			err = checkJSON(v)
		}
		if err != nil {
			return nil, fmt.Errorf("%w (attribute %q)", err, a.Key)
		}
		out[i] = Attr{a.Key, v}
	}
	return out, nil
}

// writeAttrs stores the attributes of the node at p in order: in a Zarr
// v3 node's zarr.json, a Zarr v2 node's .zattrs.
func (w *writer) writeAttrs(ctx context.Context, p string, attrs Attrs) error {
	if w.format == 2 {
		b, err := marshalPython(attrs, 2)
		if err != nil {
			return err
		}
		return w.store.Set(ctx, joinKey(p, ".zattrs"), b)
	}
	key := joinKey(p, "zarr.json")
	raw, ok, err := w.store.Get(ctx, key, zarr.ByteRange{})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("geozarr: no %s", key)
	}
	doc, err := parseOrdered(raw)
	if err != nil {
		return err
	}
	d, isObj := doc.(Attrs)
	if !isObj {
		return fmt.Errorf("geozarr: %s is not an object", key)
	}
	if nt, _ := d.Get("node_type"); nt == "group" {
		// Rewriting a group's attributes drops its consolidated metadata,
		// as zarr-python does: what the write changes would make it stale.
		d.Delete("consolidated_metadata")
	}
	d.Set("attributes", attrs)
	b, err := marshalPython(d, 2)
	if err != nil {
		return err
	}
	return w.store.Set(ctx, key, b)
}

var jsonNull = json.RawMessage("null")

// nanValue is np.nan, the canonical quiet NaN (Go's math.NaN has another
// payload).
func nanValue() float64 { return math.Float64frombits(0x7ff8000000000000) }

func joinKey(p, name string) string {
	if p == "" {
		return name
	}
	return p + "/" + name
}

// prepareVariable makes ready what setVariable writes, as
// ZarrStore.set_variables does: the fill value, the encoded values and
// attributes, and either the new array, which it creates in memory to check
// it and to take its documents, or the existing array and where to write in
// it.
func (w *writer) prepareVariable(ctx context.Context, ev *encVar) (*writeVar, error) {
	dt := ev.dtype()
	attrs := ev.attrs.Clone()
	var fill any
	if w.format == 3 {
		fill = ev.enc.pop("fill_value")
		if fill == nil && dt.kind == 'f' {
			fill = nanValue()
		}
		if fv, ok := attrs.Delete("_FillValue"); ok && fv != nil {
			enc, err := fillValueCoder(fv, dt)
			if err != nil {
				return nil, err
			}
			attrs.Set("_FillValue", enc)
		}
	} else {
		fill, _ = attrs.Delete("_FillValue")
	}
	if x, ok := ev.enc["_FillValue"]; ok {
		if x != nil {
			return nil, fmt.Errorf("geozarr: Zarr does not support _FillValue in encoding")
		}
		delete(ev.enc, "_FillValue")
	}
	nd, err := ev.ndarray()
	if err != nil {
		return nil, err
	}
	if err := checkLength(nd); err != nil {
		return nil, err
	}
	wv := &writeVar{name: ev.name, dims: ev.dims, path: joinKey(w.path, ev.name), nd: nd, start: make([]uint64, len(ev.dims))}
	if w.mode != "w" && w.arrays[ev.name] {
		if wv.arr, err = zarr.OpenArray(ctx, w.store, wv.path, w.arrayOptions(ev)); err != nil {
			return nil, err
		}
		if n := wv.arr.NDim(); n != len(ev.dims) {
			return nil, fmt.Errorf("geozarr: the array has %d dimensions, and the group's consolidated metadata says %v", n, ev.dims)
		}
		if axis := slices.Index(ev.dims, w.opts.AppendDim); axis >= 0 {
			wv.resize = slices.Clone(wv.arr.Shape())
			wv.start[axis] = wv.resize[axis]
			wv.resize[axis] += ev.shape[axis]
		}
		for i, d := range ev.dims {
			if r, ok := w.region[d]; ok {
				wv.start[i] = uint64(r[0])
			}
		}
		return wv, w.fitExisting(ctx, wv, ev)
	}
	// A node that is not one of the group's variables, such as a subgroup,
	// can be in the way.
	taken := w.checkFree(ctx, ev.name)
	if taken != nil && (w.stage == nil || !errors.Is(taken, zarr.ErrExists)) {
		return nil, taken
	}
	if wv.spec, err = w.arraySpec(ev, nd, fill); err != nil {
		return nil, err
	}
	wv.opts = w.arrayOptions(ev)
	mem := zarr.NewMemoryStore()
	scratch, err := zarr.CreateArray(ctx, trialStore{MemoryStore: mem}, wv.path, wv.spec, &zarr.CreateOptions{Options: *wv.opts})
	if err != nil {
		return nil, err
	}
	wv.meta = scratch.Metadata()
	if err := tryCodecs(ctx, scratch, wv); err != nil {
		return nil, err
	}
	if err := w.checkName(ctx, ev.name); err != nil {
		return nil, err
	}
	if wv.attrs, err = encodeAttrs(attrs); err != nil {
		return nil, err
	}
	if w.format == 2 {
		dims := make([]any, len(ev.dims))
		for i, d := range ev.dims {
			dims[i] = d
		}
		wv.attrs.Set("_ARRAY_DIMENSIONS", dims)
	}
	if err := (&writer{store: mem, format: w.format}).writeAttrs(ctx, wv.path, wv.attrs); err != nil {
		return nil, err
	}
	names := []string{"zarr.json"}
	if w.format == 2 {
		names = []string{".zattrs", ".zarray"} // the one that makes it a node last
	}
	for _, name := range names {
		key := joinKey(wv.path, name)
		doc, _, err := mem.Get(ctx, key, zarr.ByteRange{})
		if err != nil {
			return nil, err
		}
		wv.docs = append(wv.docs, document{key, doc})
	}
	// It can be the array itself, from an append that was interrupted.
	if taken != nil && !w.stage.forget(wv.docs) {
		return nil, taken
	}
	return wv, nil
}

// createArray stores a new variable's array as prepareVariable has made it.
// zarr.CreateArray would look for the groups above it, for a node at its
// path and for what it has just stored, a dozen requests for each array. It
// is still used for the first array in a group that was there before, since
// it creates the groups above that are missing, and for stores that cannot
// list their keys, since it clears the path.
func (w *writer) createArray(ctx context.Context, wv *writeVar) (*zarr.Array, error) {
	var arr *zarr.Array
	var err error
	if _, lists := w.store.(zarr.ListableStore); lists && w.above {
		if !w.created() {
			// Another program can have created it since checkFree looked.
			if _, ok, err := w.store.Get(ctx, wv.docs[len(wv.docs)-1].key, zarr.ByteRange{}); err != nil {
				return nil, err
			} else if ok {
				return nil, fmt.Errorf("%w: %q", zarr.ErrExists, wv.path)
			}
		}
		for _, d := range wv.docs {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := w.store.Set(ctx, d.key, d.doc); err != nil {
				return nil, err
			}
		}
		arr, err = zarr.NewArrayFromMetadata(wv.meta, zarr.StoreChunks(w.store, wv.path, wv.meta.ChunkKeyEncoding), wv.opts)
	} else if arr, err = zarr.CreateArray(ctx, w.store, wv.path, wv.spec, &zarr.CreateOptions{Overwrite: w.mode == "w", Options: *wv.opts}); err == nil {
		w.above = true
		err = w.writeAttrs(ctx, wv.path, wv.attrs)
	}
	if err != nil {
		return nil, err
	}
	for _, d := range wv.docs {
		w.stored[d.key] = d.doc
	}
	return arr, nil
}

// setVariable creates (or resizes) a variable's array and writes its
// values.
func (w *writer) setVariable(ctx context.Context, wv *writeVar) error {
	arr := wv.arr
	switch {
	case arr == nil:
		var err error
		if arr, err = w.createArray(ctx, wv); err != nil {
			return err
		}
	case wv.resize != nil:
		if err := arr.Resize(ctx, wv.resize); err != nil {
			return err
		}
	}
	if len(wv.nd.Data) == 0 && wv.nd.Len() == 0 {
		return nil
	}
	return arr.Write(ctx, wv.start, wv.nd)
}

func (w *writer) arrayOptions(ev *encVar) *zarr.Options {
	o := &zarr.Options{}
	if b, ok := ev.enc["write_empty_chunks"].(bool); ok {
		o.WriteEmptyChunks = b
	}
	if w.opts.WriteEmptyChunks != nil {
		o.WriteEmptyChunks = *w.opts.WriteEmptyChunks
	}
	return o
}

// arraySpec is the array zarr-python creates for an encoded variable.
func (w *writer) arraySpec(ev *encVar, nd *zarr.NDArray, fill any) (zarr.ArraySpec, error) {
	spec := zarr.ArraySpec{ZarrFormat: w.format, Shape: ev.shape, Type: nd.DataType}
	dt := ev.dtype()
	if fill != nil {
		f, err := goFill(fill, dt)
		if err != nil {
			return spec, err
		}
		spec.FillValue = f
	} else if w.format == 2 {
		spec.FillValue = jsonNull
	}
	chunks, err := encodingChunks(ev.enc["chunks"], len(ev.shape))
	if err != nil {
		return spec, err
	}
	if chunks == nil {
		chunks = guessChunks(ev.shape, itemSize(nd.DataType))
	}
	spec.ChunkShape = chunks
	if x, ok := ev.enc["shards"]; ok && x != nil {
		if spec.ShardShape, err = encodingChunks(x, len(ev.shape)); err != nil {
			return spec, err
		}
	}
	codecs := func(key string) ([]zarr.CodecSpec, bool, error) {
		x, ok := ev.enc[key]
		if !ok {
			return nil, false, nil
		}
		switch c := x.(type) {
		case nil:
			return []zarr.CodecSpec{}, true, nil
		case []zarr.CodecSpec:
			return c, true, nil
		case zarr.CodecSpec:
			return []zarr.CodecSpec{c}, true, nil
		}
		return nil, false, fmt.Errorf("geozarr: encoding %s %v is not a list of codecs", key, x)
	}
	if c, ok, err := codecs("compressors"); err != nil {
		return spec, err
	} else if ok {
		spec.Compressors = c
	} else if w.format == 2 {
		spec.Compressors = []zarr.CodecSpec{{Name: "blosc"}}
	}
	if c, ok, err := codecs("filters"); err != nil {
		return spec, err
	} else if ok {
		spec.Filters = c
	}
	if s, ok := ev.enc["serializer"].(zarr.CodecSpec); ok {
		spec.Serializer = &s
	}
	if w.format == 3 && len(ev.dims) > 0 {
		spec.DimensionNames = ev.dims
	}
	return spec, nil
}

// itemSize is the element size zarr-python's chunk guess uses: 1 for
// variable-length types.
func itemSize(dt zarr.DataType) int {
	if dt.Kind == zarr.KindString || dt.Kind == zarr.KindBytes || dt.Size == 0 {
		return 1
	}
	return dt.Size
}

// encodingChunks reads a chunks encoding: an int for every dimension or
// one per dimension; nil (zarr-python's guess) if unset or of the wrong
// length. Any other value is refused. xarray also ignores any other
// sequence of the wrong length (a string, a list of floats) and takes True
// for 1, but chunk sizes of another type are a mistake, and whether xarray
// accepts them depends on the variable's number of dimensions ("auto" is
// ignored, except on a 4-D variable).
func encodingChunks(x any, ndim int) ([]uint64, error) {
	toInt := func(v any) (uint64, bool) {
		switch n := v.(type) {
		case int:
			return uint64(n), n >= 0
		case int64:
			return uint64(n), n >= 0
		case uint64:
			return n, true
		}
		return 0, false
	}
	switch c := x.(type) {
	case nil:
		return nil, nil
	case int, int64, uint64:
		n, _ := toInt(c)
		if n == 0 {
			return nil, nil
		}
		out := make([]uint64, ndim)
		for i := range out {
			out[i] = n
		}
		return out, nil
	case []int:
		vals := make([]any, len(c))
		for i, v := range c {
			vals[i] = v
		}
		return encodingChunks(vals, ndim)
	case []uint64:
		vals := make([]any, len(c))
		for i, v := range c {
			vals[i] = v
		}
		return encodingChunks(vals, ndim)
	case []any:
		if len(c) == 0 || len(c) != ndim {
			return nil, nil
		}
		out := make([]uint64, len(c))
		for i, v := range c {
			n, ok := toInt(v)
			if !ok {
				return nil, fmt.Errorf("geozarr: zarr chunk sizes specified in encoding['chunks'] must be an int or a tuple of ints, found %v", x)
			}
			out[i] = n
		}
		return out, nil
	}
	return nil, fmt.Errorf("geozarr: zarr chunk sizes specified in encoding['chunks'] must be an int or a tuple of ints, found %v", x)
}

// ndarray returns the encoded values as a zarr-go array: that of the caller
// if the encoding does not change them.
func (v *encVar) ndarray() (*zarr.NDArray, error) {
	switch {
	case v.nd != nil && len(v.changes) == 0:
		return v.nd, nil
	case v.col == nil:
		return nil, fmt.Errorf("geozarr: variable %q has values Go cannot store", v.name)
	case v.nd == nil:
		return v.col.ndarray(v.shape)
	}
	zt, err := v.col.dt.zarrType()
	if err != nil {
		return nil, err
	}
	in, n, from, to := v.nd.Data, v.nd.Len(), v.nd.DataType.Size, v.col.dt.size
	out := make([]byte, n*to)
	block := &zarr.NDArray{Shape: []uint64{0}, DataType: v.nd.DataType}
	var c column
	for i := 0; i < n; i += blockSize {
		k := min(blockSize, n-i)
		block.Shape[0], block.Data = uint64(k), in[i*from:(i+k)*from]
		if err := c.load(block, dtypeOf(v.nd.DataType)); err != nil {
			return nil, err
		}
		for _, change := range v.changes {
			if err := change(&c); err != nil {
				return nil, err
			}
		}
		c.store(out[i*to:])
	}
	return &zarr.NDArray{Shape: v.shape, DataType: zt, Data: out}, nil
}
