package geozarr

import (
	"context"
	"fmt"
	"math"
	"path"
	"slices"
	"strings"

	zarr "github.com/solomonsealed/zarr-go"
)

// Multiscales returns the dataset's multiscales layout, nil if it has
// none. If a level is one of the dataset's arrays, and the array has a
// spatial:transform but the layout entry has none, Spatial holds the array's
// properties: GDAL (3.13) stores the transform of the base level there.
func (ds *Dataset) Multiscales() (*Multiscales, error) {
	m, err := ReadMultiscales(ds.Attributes)
	if err != nil || m == nil {
		return m, err
	}
	index := m.index()
	for name, v := range ds.Variables {
		i, ok := index[name]
		if !ok || m.Layout[i].Attrs["spatial:transform"] != nil {
			continue
		}
		l, attrs := &m.Layout[i], v.Attributes
		if l.DerivedFrom == "" { // the group's transform is its base level's
			for _, p := range ds.inherited() {
				attrs = inheritConventions(attrs, p)
			}
		}
		if s, err := ReadSpatial(attrs); err == nil && s != nil && s.Transform != nil {
			l.Spatial = l.Spatial.Inherit(s)
		}
	}
	return m, nil
}

// index returns the place of each asset in the layout, the first if it is
// listed again.
func (m *Multiscales) index() map[string]int {
	out := make(map[string]int, len(m.Layout))
	for i, l := range slices.Backward(m.Layout) {
		out[l.Asset] = i
	}
	return out
}

// OpenLevel opens a level of the dataset's multiscales layout: the group
// its asset names, or for an array asset, the group holding the array
// (the level's variable then being the asset's last path element).
//
// The level's arrays inherit the georeferencing the layout gives the
// level: the proj properties, spatial:dimensions, spatial:bbox and
// spatial:registration of the multiscales group, and the spatial
// properties of the level's layout entry (its spatial:transform and
// spatial:shape), unless the level's group or arrays set their own.
//
// A layout entry without a spatial:transform gives the level's place relative
// to the level it is derived from, as GDAL (3.13) writes overviews. The
// level's arrays then take the spatial dimensions, CRS and transform that
// nothing else gives them from the first level along derived_from that has a
// spatial:transform, or from the last if it is an array of the multiscales
// group. The transform is scaled about the outer corner of the grid. It does
// not count for a level with coordinates of its own.
//
// A level that the consolidated metadata of the dataset's group lists is
// opened from it too, as it was when the source opened the group. To see
// what is appended to a level later, use a new source.
func (ds *Dataset) OpenLevel(ctx context.Context, l Level) (*Dataset, error) {
	p := ds.Path
	if l.Asset != "." {
		p = joinPath(ds.Path, l.Asset)
	}
	level := ds.listedAsset(ctx, p)
	if level == nil {
		var err error
		if level, err = ds.openAsset(ctx, p); err != nil {
			return nil, fmt.Errorf("geozarr: level %q: %w", l.Asset, err)
		}
	}
	level.parentAttrs = ds.levelParents(l)
	if l.Attrs["spatial:transform"] == nil {
		level.source = ds.sourceOf(l)
	}
	return level, nil
}

// openAsset opens the group at p, or the group that holds the array at p.
func (ds *Dataset) openAsset(ctx context.Context, p string) (*Dataset, error) {
	dir, base := path.Split(p)
	dir = path.Clean("/" + dir)[1:]
	switch {
	case p == ds.Path: // the dataset's own group
	case dir != strings.Trim(ds.Path, "/"):
		g, err := listGroup(ctx, ds.src, dir)
		if err != nil {
			return nil, err
		}
		if slices.Contains(g.Arrays, base) {
			return openListed(ctx, ds.src, dir, "", g)
		}
	case ds.Variables[base] != nil:
		level, err := Open(ctx, ds.src, dir)
		if err == nil && level.Variables[base] == nil {
			return nil, fmt.Errorf("%w: array %q", zarr.ErrNotFound, base) // it is gone
		}
		return level, err
	}
	return Open(ctx, ds.src, p)
}

// listedAsset is openAsset for a level that the consolidated metadata of the
// dataset's group lists. It returns nil for any other.
func (ds *Dataset) listedAsset(ctx context.Context, p string) *Dataset {
	if ds.group == nil || !ds.group.Consolidated() {
		return nil
	}
	rel := p // relative to the group
	if top := strings.Trim(ds.Path, "/"); top != "" {
		var below bool
		if rel, below = strings.CutPrefix(p, top+"/"); !below {
			return nil
		}
	}
	node, err := ds.group.Member(ctx, rel)
	if _, ok := node.(*zarr.Array); ok && err == nil {
		p, _ = splitPath(p)
		if rel, _ = splitPath(rel); rel == "" {
			node = ds.group
		} else {
			node, err = ds.group.Member(ctx, rel)
		}
	}
	g, ok := node.(*zarr.Group)
	if !ok || err != nil {
		return nil
	}
	l, err := list(ctx, g)
	if err != nil || len(l.Arrays) == 0 {
		return nil // the arrays may be there without being listed
	}
	level, _ := openListed(ctx, ds.src, p, "", l)
	return level
}

// levelParents returns the attributes the arrays of a level inherit from the
// layout: the spatial properties of its entry, declared as the multiscales
// group declares the convention, and the group's. The group's own transform
// and shape are its base level's, not every level's.
func (ds *Dataset) levelParents(l Level) []map[string]any {
	entry := map[string]any{}
	group := map[string]any{}
	for k, v := range ds.Attributes {
		if k != "spatial:transform" && k != "spatial:shape" {
			group[k] = v
		}
	}
	if decls, ok := ds.Attributes["zarr_conventions"]; ok {
		entry["zarr_conventions"] = decls
	}
	for _, k := range spatialKeys {
		if v, ok := l.Attrs[k]; ok {
			entry[k] = v
		}
	}
	return append([]map[string]any{entry, group}, ds.parentAttrs...)
}

// A levelSource is the level that locates one the layout only gives relative
// to others.
type levelSource struct {
	ds     *Dataset // the multiscales group
	level  Level
	scales [][]float64 // from the level it locates to this one
}

// sourceOf finds the level that locates l along derived_from: the first with
// a spatial:transform, else the last. It returns nil if a level on the way
// has no usable scale, or a translation other than zero: GDAL ignores it, and
// revisions of the convention differ on what it is measured in.
func (ds *Dataset) sourceOf(l Level) *levelSource {
	m, err := ds.Multiscales()
	if err != nil || m == nil {
		return nil
	}
	s, index := &levelSource{ds: ds}, m.index()
	for {
		i, ok := index[l.DerivedFrom]
		if !ok || len(l.Scale) < 2 ||
			slices.ContainsFunc(l.Scale, func(f float64) bool { return !usableSize(f) }) ||
			slices.ContainsFunc(l.Translation, func(f float64) bool { return f != 0 }) {
			return nil
		}
		delete(index, l.DerivedFrom) // so that a cycle ends
		s.scales = append(s.scales, l.Scale)
		l = m.Layout[i]
		if l.DerivedFrom == "" || l.Spatial != nil && l.Spatial.Transform != nil {
			s.level = l
			return s
		}
	}
}

// grid returns what an array v of the level that s locates can take from s:
// the dimensions (unless v's own, y and x, are known), the CRS, and the
// transform with v's cells.
func (s *levelSource) grid(ctx context.Context, v *Variable, y, x string) *Grid {
	parents := s.ds.levelParents(s.level)
	name := s.level.Asset
	if name == "." {
		name = v.Name
	}
	g := &Grid{}
	if src := s.ds.Variables[name]; src != nil {
		var err error
		if g, err = s.ds.grid(ctx, src, append(parents[:1:1], s.ds.inherited()...)); err != nil {
			return &Grid{YDim: y, XDim: x, crsErr: err, storedErr: err}
		}
	} else { // a group, of which only the layout is known here
		attrs := map[string]any{}
		for _, p := range parents {
			attrs = inheritConventions(attrs, p)
		}
		g.Stored, g.storedErr = storedTransform(nil, nodeToPixel(attrs))
	}
	if x == "" && slices.Contains(v.Dims, g.YDim) && slices.Contains(v.Dims, g.XDim) {
		y, x = g.YDim, g.XDim
	}
	out := &Grid{YDim: y, XDim: x, crs: g.crs, crsErr: g.crsErr}
	t, err := g.Transform(false)
	if err != nil {
		out.storedErr = err
		return out
	}
	if _, _, err := g.Resolution(false); err != nil {
		return out // nothing locates s, and t is the identity
	}
	for _, f := range s.scales {
		// A scale has a number for each of the array's dimensions, or for Y
		// and X only.
		iy, ix := 0, 1
		if len(f) == len(v.Dims) && x != "" {
			iy, ix = slices.Index(v.Dims, y), slices.Index(v.Dims, x)
		} else if len(f) != 2 {
			return out
		}
		t = t.Mul(scale(f[ix], f[iy]))
	}
	out.Stored = &t
	return out
}

// usableSize reports whether a cell size or a scale is finite and positive.
func usableSize(s float64) bool { return s > 0 && !math.IsInf(s, 1) }

// cellSizes returns the cell size along X of each level, in CRS units (0
// if unknown): from its spatial:transform, or else from the level it
// derives from and the scale of its multiscales transform. Only finite,
// positive sizes are known.
func (m *Multiscales) cellSizes() []float64 {
	sizes := make([]float64, len(m.Layout))
	for i, l := range m.Layout {
		if l.Spatial != nil && len(l.Spatial.Transform) == 6 {
			if s := math.Hypot(l.Spatial.Transform[0], l.Spatial.Transform[3]); usableSize(s) {
				sizes[i] = s
			}
		}
	}
	// Compose scales along derived_from chains, from the levels of known size
	// to those derived from them. This visits each level once: a layout can
	// list thousands, in any order, and in a cycle.
	index := m.index()
	derived := make([][]int, len(m.Layout)) // the levels derived from each
	var known []int
	for i, l := range m.Layout {
		if sizes[i] != 0 {
			known = append(known, i)
		} else if j, ok := index[l.DerivedFrom]; ok && l.DerivedFrom != "" && len(l.Scale) > 0 {
			derived[j] = append(derived[j], i)
		}
	}
	for n := 0; n < len(known); n++ {
		j := known[n]
		for _, i := range derived[j] {
			f := m.Layout[i].Scale
			if s := sizes[j] * math.Abs(f[len(f)-1]); usableSize(s) {
				sizes[i] = s
				known = append(known, i)
			}
		}
	}
	return sizes
}

// LevelFor returns the level to read for cells of size res along X (in
// CRS units): the coarsest level whose cells are no larger (within a
// relative 1e-9), or the finest level if all are larger. Levels of
// unknown cell size are passed over: those with no spatial:transform, nor
// a scale from a level that has one, or whose transform or scale give a
// cell size that is not finite and positive (a scale of 0, say).
func (m *Multiscales) LevelFor(res float64) (*Level, error) {
	sizes := m.cellSizes()
	best, finest := -1, -1
	for i, s := range sizes {
		if s == 0 {
			continue
		}
		if finest < 0 || s < sizes[finest] {
			finest = i
		}
		if s <= res*(1+1e-9) && (best < 0 || s > sizes[best]) {
			best = i
		}
	}
	switch {
	case best >= 0:
		return &m.Layout[best], nil
	case finest >= 0:
		return &m.Layout[finest], nil
	}
	return nil, fmt.Errorf("geozarr: no multiscales level has a known cell size")
}
