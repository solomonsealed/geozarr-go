package cogsrc

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	geotiff "github.com/solomonsealed/geotiff-go"
	"github.com/solomonsealed/geotiff-go/cog"
	"github.com/solomonsealed/geotiff-go/geokeys"
	geozarr "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// The files in testdata were written by GDAL (consistency/gen_cogs.py);
// the consistency tests compare what cogsrc reads of them with rioxarray
// and rasterio. These tests check the layout, and run without Python.

func TestOpenDEM(t *testing.T) {
	ctx := context.Background()
	f, err := geotiff.Open(ctx, zarr.NewLocalStoreReadOnly("testdata"), "dem.tif", nil)
	if err != nil {
		t.Fatal(err)
	}
	src := Source(f)
	info, err := src.Group(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(info.Arrays, []string{"band_data", "spatial_ref", "x", "y"}) || !slices.Equal(info.Groups, []string{"1", "2"}) {
		t.Errorf("root group: arrays %v, groups %v", info.Arrays, info.Groups)
	}
	if _, ok := info.Attributes["multiscales"].(map[string]any); !ok {
		t.Errorf("multiscales attribute %#v", info.Attributes["multiscales"])
	}
	ds, err := geozarr.Open(ctx, src, "")
	if err != nil {
		t.Fatal(err)
	}
	v := ds.Variable(DataName)
	if !slices.Equal(v.Dims, []string{"y", "x"}) || !slices.Equal(v.Shape, []uint64{180, 60}) || !slices.Equal(v.Array.Chunks(), []uint64{64, 64}) {
		t.Errorf("band_data: dims %v, shape %v, chunks %v", v.Dims, v.Shape, v.Array.Chunks())
	}
	if !slices.Equal(ds.Coords, []string{"spatial_ref", "x", "y"}) {
		t.Errorf("coordinates %v", ds.Coords)
	}
	// PixelIsPoint: the first cell's centre is the tile's corner, 20°E 70.05°N.
	for name, want := range map[string]float64{"x": 20, "y": 70.05} {
		d, err := ds.Variable(name).Read(ctx, zarr.Index(0))
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := d.Float64s(); math.Abs(got[0]-want) > 1e-12 {
			t.Errorf("%s[0] = %v, want %v", name, got[0], want)
		}
	}
	g, err := ds.Grid(ctx, DataName)
	if err != nil {
		t.Fatal(err)
	}
	if crs, err := g.CRS(); err != nil || crs == nil || crs.Code != "EPSG:4326" {
		t.Errorf("CRS %v, %v", crs, err)
	}

	// The overviews, as multiscales levels.
	ms, err := ds.Multiscales()
	if err != nil || ms == nil {
		t.Fatalf("multiscales %v, %v", ms, err)
	}
	const dx = 1.0 / 1200
	for res, want := range map[float64]string{dx / 10: ".", dx: ".", 2 * dx: "1", 3 * dx: "1", 1: "2"} {
		l, err := ms.LevelFor(res)
		if err != nil || l.Asset != want {
			t.Errorf("LevelFor(%v) = %v, %v, want %s", res, l, err, want)
		}
	}
	l, _ := ms.LevelFor(1)
	lds, err := ds.OpenLevel(ctx, *l)
	if err != nil {
		t.Fatal(err)
	}
	if lv := lds.Variable(DataName); !slices.Equal(lv.Shape, []uint64{45, 15}) {
		t.Errorf("level 2 shape %v", lv.Shape)
	}
	lg, err := lds.Grid(ctx, DataName)
	if err != nil {
		t.Fatal(err)
	}
	if lt, err := lg.Transform(false); err != nil || lt[0] != 4*dx {
		t.Errorf("level 2 transform %v, %v", lt, err)
	}

	if _, err := src.Group(ctx, "3"); !errors.Is(err, zarr.ErrNotFound) {
		t.Errorf("a missing group: %v", err)
	}
	if _, err := src.OpenArray(ctx, "1/b"); !errors.Is(err, zarr.ErrNotFound) {
		t.Errorf("a missing array: %v", err)
	}
	if _, err := src.OpenArray(ctx, "2/band_data"); err != nil {
		t.Error(err)
	}
}

// memSource gives cog.Write an array held in memory, (band, y, x).
type memSource struct{ nd *zarr.NDArray }

func (s memSource) Levels() []cog.Size { return nil }

func (s memSource) Read(_ context.Context, level int, w geotiff.Window) (*zarr.NDArray, error) {
	if level != 0 {
		return nil, fmt.Errorf("level %d", level)
	}
	return window(s.nd, w), nil
}

// window cuts a window out of a (band, y, x) array.
func window(nd *zarr.NDArray, w geotiff.Window) *zarr.NDArray {
	nb, h, width := int(nd.Shape[0]), int(nd.Shape[1]), int(nd.Shape[2])
	size := nd.DataType.Size
	out := &zarr.NDArray{Shape: []uint64{uint64(nb), uint64(w.Height), uint64(w.Width)}, DataType: nd.DataType}
	for b := range nb {
		for y := w.Row; y < w.Row+w.Height; y++ {
			i := ((b*h+y)*width + w.Col) * size
			out.Data = append(out.Data, nd.Data[i:i+w.Width*size]...)
		}
	}
	return out
}

// writeCOG writes a COG with geotiff-go, and opens it as a dataset.
func writeCOG(t *testing.T, spec cog.Spec, nd *zarr.NDArray) (*geozarr.Dataset, error) {
	t.Helper()
	ctx := context.Background()
	spec.Overviews.Mode = cog.OverviewsNone
	var buf cog.Buffer
	if err := cog.Write(ctx, &buf, spec, memSource{nd}); err != nil {
		t.Fatal(err)
	}
	st := zarr.NewMemoryStore()
	if err := st.Set(ctx, "a.tif", buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	return Open(ctx, st, "a.tif", nil)
}

// TestTiles reads COGs of several bands, pixel- and band-interleaved, in
// windows across their tiles, from several goroutines.
func TestTiles(t *testing.T) {
	ctx := context.Background()
	const nb, h, w = 3, 37, 45
	vals := make([]uint16, nb*h*w)
	for i := range vals {
		vals[i] = uint16(i*7 + 1)
	}
	nd, _ := zarr.FromSlice([]uint64{nb, h, w}, vals)
	for _, il := range []cog.Interleave{cog.Pixel, cog.Band} {
		t.Run(string(il), func(t *testing.T) {
			spec := cog.Spec{Width: w, Height: h, Bands: nb, DataType: "uint16", BlockSize: 16, Compress: cog.Deflate,
				Interleave: il, EPSG: 32633, Transform: [6]float64{500000, 10, 0, 5000000, 0, -10}}
			ds, err := writeCOG(t, spec, nd)
			if err != nil {
				t.Fatal(err)
			}
			v := ds.Variable(DataName)
			chunks := []uint64{nb, 16, 16}
			if il == cog.Band {
				chunks[0] = 1
			}
			if !slices.Equal(v.Dims, []string{"band", "y", "x"}) || !slices.Equal(v.Array.Chunks(), chunks) {
				t.Errorf("dims %v, chunks %v, want chunks %v", v.Dims, v.Array.Chunks(), chunks)
			}
			band, err := ds.Variable("band").Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if b, _ := band.Float64s(); !slices.Equal(b, []float64{1, 2, 3}) {
				t.Errorf("band %v", b)
			}
			all, err := v.Array.ReadAll(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if string(all.Data) != string(nd.Data) {
				t.Error("values differ")
			}
			var wg sync.WaitGroup
			for g := range 8 {
				wg.Go(func() {
					r := rand.New(rand.NewSource(int64(g)))
					for range 20 {
						win := geotiff.Window{Col: r.Intn(w), Row: r.Intn(h)}
						win.Width, win.Height = 1+r.Intn(w-win.Col), 1+r.Intn(h-win.Row)
						b := r.Intn(nb)
						got, err := v.Array.Read(ctx, []uint64{uint64(b), uint64(win.Row), uint64(win.Col)}, []uint64{1, uint64(win.Height), uint64(win.Width)})
						if err != nil {
							t.Error(err)
							return
						}
						want := window(nd, win)
						size := len(want.Data) / nb
						if string(got.Data) != string(want.Data[b*size:(b+1)*size]) {
							t.Errorf("band %d, window %+v: values differ", b, win)
						}
					}
				})
			}
			wg.Wait()
		})
	}
}

// TestCodeNotBuiltIn: a CRS code geozarr-go doesn't have is recorded, and
// reads once it is registered.
func TestCodeNotBuiltIn(t *testing.T) {
	ctx := context.Background()
	nd, _ := zarr.FromSlice([]uint64{1, 4, 4}, make([]uint8, 16))
	ds, err := writeCOG(t, cog.Spec{Width: 4, Height: 4, Bands: 1, DataType: "uint8", EPSG: 4999, Transform: [6]float64{-150, 0.25, 0, -17, 0, -0.25}}, nd)
	if err != nil {
		t.Fatal(err)
	}
	if got := ds.Variable("spatial_ref").Attributes["spatial_ref"]; got != "EPSG:4999" {
		t.Errorf("spatial_ref %v", got)
	}
	g, err := ds.Grid(ctx, DataName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.CRS(); !errors.Is(err, geozarr.ErrUnsupported) {
		t.Errorf("CRS of EPSG:4999 before it is registered: %v", err)
	}
	geozarr.RegisterCRS("EPSG:4999", "+proj=longlat +ellps=GRS80") // RGPF
	if g, err = ds.Grid(ctx, DataName); err != nil {
		t.Fatal(err)
	}
	if crs, err := g.CRS(); err != nil || crs.Code != "EPSG:4999" {
		t.Errorf("CRS of EPSG:4999 once registered: %v, %v", crs, err)
	}
}

// TestUnsupportedCRS: user-defined keys cogsrc can't translate are an
// error.
func TestUnsupportedCRS(t *testing.T) {
	keys := dir(short(geokeys.GTModelType, 1), short(geokeys.GTRasterType, 1), short(geokeys.GeodeticCRS, 4326),
		short(geokeys.ProjectedCRS, geokeys.UserDefined), short(geokeys.ProjMethod, 12),
		double(geokeys.ProjCenterLat, 45), double(geokeys.ProjCenterLong, 10))
	nd, _ := zarr.FromSlice([]uint64{1, 4, 4}, make([]uint8, 16))
	_, err := writeCOG(t, cog.Spec{Width: 4, Height: 4, Bands: 1, DataType: "uint8", GeoKeys: keys, Transform: [6]float64{0, 1, 0, 0, 0, -1}}, nd)
	if !errors.Is(err, geozarr.ErrUnsupported) || !strings.Contains(err.Error(), "cogsrc: geozarr: unsupported:") {
		t.Errorf("opening a COG in azimuthal equidistant: %v", err)
	}
}

func dir(keys ...geokeys.Key) *geokeys.Directory {
	return &geokeys.Directory{Version: 1, Revision: 1, Keys: keys}
}

func short(id uint16, v int) geokeys.Key { return geokeys.Key{ID: id, Short: []uint16{uint16(v)}} }

func double(id uint16, v float64) geokeys.Key {
	return geokeys.Key{ID: id, Doubles: []float64{v}}
}

func TestProjString(t *testing.T) {
	projected := []geokeys.Key{short(geokeys.GTModelType, 1), short(geokeys.ProjectedCRS, geokeys.UserDefined)}
	wgs84 := short(geokeys.GeodeticCRS, 4326)
	a, b := 6378137.0, 6356752.314245
	// PROJ strings geozarr-go refuses to read.
	refused := map[string]bool{"prime meridian and TOWGS84": true}
	for _, c := range []struct {
		name string
		keys []geokeys.Key
		want string // "" for no CRS, or "error"
	}{
		{"none", []geokeys.Key{short(geokeys.GTRasterType, 2)}, ""},
		{"UTM by projection code", append(projected, wgs84, short(geokeys.Projection, 16033)),
			"+proj=utm +zone=33 +a=6378137 +rf=298.257223563"},
		{"southern UTM", append(projected, wgs84, short(geokeys.Projection, 16133)),
			"+proj=utm +zone=33 +south +a=6378137 +rf=298.257223563"},
		{"radians and feet", append(projected, wgs84, short(geokeys.ProjMethod, 1), short(geokeys.GeogAngularUnits, 9101),
			short(geokeys.ProjLinearUnits, 9002), double(geokeys.ProjNatOriginLong, math.Pi/2), double(geokeys.ProjFalseEasting, 1000)),
			"+proj=tmerc +lat_0=0 +lon_0=90 +k=1 +x_0=304.8 +y_0=0 +a=6378137 +rf=298.257223563 +to_meter=0.3048"},
		{"fallback keys", append(projected, short(geokeys.GeodeticDatum, 6267), short(geokeys.ProjMethod, 8),
			double(geokeys.ProjNatOriginLat, 40), double(geokeys.ProjNatOriginLong, -97), double(geokeys.ProjStdParallel1, 33),
			double(geokeys.ProjStdParallel2, 45), double(geokeys.ProjFalseOriginEasting, 100)),
			"+proj=lcc +lat_0=40 +lon_0=-97 +lat_1=33 +lat_2=45 +x_0=100 +y_0=0 +a=6378206.4 +rf=294.9786982138982"},
		{"mercator 2SP", append(projected, short(geokeys.Ellipsoid, 7022), short(geokeys.ProjMethod, 7),
			double(geokeys.ProjStdParallel1, 30), double(geokeys.ProjNatOriginLong, 5)),
			"+proj=merc +lat_ts=30 +lon_0=5 +x_0=0 +y_0=0 +a=6378388 +rf=297"},
		{"southern polar stereographic", append(projected, wgs84, short(geokeys.ProjMethod, 15),
			double(geokeys.ProjNatOriginLat, -71), double(geokeys.ProjStraightVertPoleLong, 0)),
			"+proj=stere +lat_0=-90 +lat_ts=-71 +lon_0=0 +k=1 +x_0=0 +y_0=0 +a=6378137 +rf=298.257223563"},
		{"sphere", []geokeys.Key{short(geokeys.GTModelType, 2), double(geokeys.EllipsoidSemiMajorAxis, 6371000)},
			"+proj=longlat +R=6371000"},
		{"semi-minor axis", []geokeys.Key{double(geokeys.EllipsoidSemiMajorAxis, a), double(geokeys.EllipsoidSemiMinorAxis, b)},
			"+proj=longlat +a=6378137 +rf=" + num(a/(a-b))},
		{"prime meridian and TOWGS84", []geokeys.Key{short(geokeys.GTModelType, 2), short(geokeys.Ellipsoid, 7004),
			double(geokeys.PrimeMeridianLongitude, 2.5), {ID: geokeys.GeogTOWGS84, Doubles: []float64{1, 2, 3}}},
			"+proj=longlat +a=6377397.155 +rf=299.1528128 +pm=2.5 +towgs84=1,2,3"},
		{"projection code", append(projected, wgs84, short(geokeys.Projection, 10101)), "error"},
		{"projection method", append(projected, wgs84, short(geokeys.ProjMethod, 12)), "error"},
		{"linear unit", append(projected, wgs84, short(geokeys.ProjMethod, 1), short(geokeys.ProjLinearUnits, 9030)), "error"},
		{"angular unit", append(projected, wgs84, short(geokeys.ProjMethod, 1), short(geokeys.GeogAngularUnits, 9110)), "error"},
		{"datum", append(projected, short(geokeys.GeodeticDatum, 6001), short(geokeys.ProjMethod, 1)), "error"},
		{"geodetic CRS", append(projected, short(geokeys.GeodeticCRS, 4807), short(geokeys.ProjMethod, 1)), "error"},
		{"prime meridian", []geokeys.Key{short(geokeys.GTModelType, 2), short(geokeys.Ellipsoid, 7030), short(geokeys.PrimeMeridian, 8903)}, "error"},
		{"no ellipsoid", append(projected, short(geokeys.ProjMethod, 1)), "error"},
		{"geocentric", []geokeys.Key{short(geokeys.GTModelType, 3), wgs84}, "error"},
	} {
		got, err := projString(dir(c.keys...))
		switch {
		case c.want == "error":
			if !errors.Is(err, geozarr.ErrUnsupported) {
				t.Errorf("%s: %q, %v, want ErrUnsupported", c.name, got, err)
			}
		case err != nil || got != c.want:
			t.Errorf("%s: %q, %v\n  want %q", c.name, got, err, c.want)
		case got != "":
			if _, err := geozarr.ParseProjString(got); refused[c.name] != errors.Is(err, geozarr.ErrUnsupported) || !refused[c.name] && err != nil {
				t.Errorf("%s: %q reads with %v", c.name, got, err)
			}
		}
	}
}

// A band's metadata items scale_factor and add_offset are not its scale and
// offset. packed.tif has the items and the scale, unpacked.tif only the
// items, and GDAL and rasterio read the same temperatures from both.
func TestScaleItems(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"packed.tif", "unpacked.tif"} {
		ds, err := Open(ctx, zarr.NewLocalStoreReadOnly("testdata"), name, nil)
		if err != nil {
			t.Fatal(err)
		}
		d, err := ds.Variable(DataName).Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, err := d.Float64s()
		if err != nil {
			t.Fatal(err)
		}
		for i, x := range got {
			if want := 275 + float64(i)/100; math.Abs(x-want) > 1e-4 {
				t.Errorf("%s: pixel %d reads as %v, want %v (encoding %v)", name, i, x, want, ds.Variable(DataName).Encoding)
				break
			}
		}
	}
}

// scaledTIFF is a TIFF of two int16 pixels, 1000 and 1010, in each band, in
// EPSG:32633, with more tags: []uint16, []float64 or a string.
func scaledTIFF(bands int, tags map[uint16]any) []byte {
	le := binary.LittleEndian
	each := func(v uint16) []uint16 { return slices.Repeat([]uint16{v}, bands) }
	all := map[uint16]any{256: []uint16{2}, 257: []uint16{1}, 258: each(16), 259: []uint16{1}, 262: []uint16{1}, 273: []uint16{8},
		277: []uint16{uint16(bands)}, 278: []uint16{1}, 279: []uint16{uint16(4 * bands)}, 339: each(2)}
	if bands > 1 {
		all[338] = each(0)[1:]
	}
	maps.Copy(all, tags)
	b := []byte("II*\x00\x00\x00\x00\x00")
	for _, v := range []uint16{1000, 1010} {
		b, _ = binary.Append(b, le, each(v))
	}
	le.PutUint32(b[4:], uint32(len(b)))
	end := len(b) + 2 + 12*len(all) + 4
	b = le.AppendUint16(b, uint16(len(all)))
	var values []byte // of the tags that take more than 4 bytes
	for _, id := range slices.Sorted(maps.Keys(all)) {
		var kind, n int
		switch v := all[id].(type) {
		case []uint16:
			kind, n = 3, len(v)
		case []float64:
			kind, n = 12, len(v)
		case string:
			kind, n, all[id] = 2, len(v), []byte(v)
		}
		b = le.AppendUint32(le.AppendUint16(le.AppendUint16(b, id), uint16(kind)), uint32(n))
		data, _ := binary.Append(nil, le, all[id])
		if len(data) > 4 {
			b = le.AppendUint32(b, uint32(end+len(values)))
			values = append(values, data...)
			values = append(values, make([]byte, len(values)%2)...)
		} else {
			b = append(b, append(data, make([]byte, 4-len(data))...)...)
		}
	}
	return append(le.AppendUint32(b, 0), values...)
}

// For one band with a vertical CRS, GDAL stores the scale and the offset in
// the Z values of the location tags. What GDAL 3.13.4 reads from each of these
// files is wanted, but where a case says otherwise.
func TestVerticalScale(t *testing.T) {
	const items = `<GDALMetadata><Item name="OFFSET" sample="0" role="offset">9</Item><Item name="SCALE" sample="0" role="scale">0.3</Item>` +
		`<Item name="OFFSET" sample="1" role="offset">9</Item><Item name="SCALE" sample="1" role="scale">0.3</Item></GDALMetadata>` + "\x00"
	const none = `<GDALMetadata><Item name="OFFSET" sample="0" role="offset">0</Item><Item name="SCALE" sample="0" role="scale">1</Item></GDALMetadata>` + "\x00"
	compound := []uint16{1, 1, 1, 4, 1024, 0, 1, 1, 1025, 0, 1, 1, 3072, 0, 1, 32633, 4096, 0, 1, 5709}
	horizontal := append([]uint16{1, 1, 1, 3}, compound[4:16]...)
	version1 := append([]uint16{1, 1, 0}, compound[3:]...)
	datum := append([]uint16{1, 1, 1, 5}, append(slices.Clone(compound[4:16]), 4098, 0, 1, 5109, 4099, 0, 1, 9001)...)
	z := func(scale float64) []float64 { return []float64{10, 10, scale} }
	at := func(k, z float64) []float64 { return []float64{0, 0, k, 500000, 5000000, z} }
	for _, c := range []struct {
		name          string
		bands         int
		keys          []uint16
		pixel, tie    []float64
		items         string
		scale, offset any // nil: none, and the values stay integers
	}{
		{"as GDAL writes it", 1, compound, z(0.1), at(0, 5), "", 0.1, 5.0},
		{"offset only", 1, compound, z(1), at(0, 5), "", 1.0, 5.0},
		{"scale only", 1, compound, z(0.1), at(0, 0), "", 0.1, 0.0},
		{"neither", 1, compound, z(1), at(0, 0), "", nil, nil},
		{"raster value 2 at the tiepoint", 1, compound, z(0.1), at(2, 5), "", 0.1, 4.8},
		{"vertical datum and unit", 1, datum, z(0.1), at(0, 5), "", 0.1, 5.0},
		{"tags and items", 1, compound, z(0.1), at(0, 5), items, 0.1, 5.0},
		{"items", 1, compound, z(0), at(0, 0), items, 0.3, 9.0},
		{"two bands", 2, compound, z(0.1), at(0, 5), items, 0.3, 9.0},
		{"items of 1 and 0", 1, horizontal, z(0), at(0, 0), none, nil, nil}, // GDAL reads 1 and 0
		{"no vertical CRS", 1, horizontal, z(0.1), at(0, 5), "", nil, nil},
		{"GeoTIFF 1.0", 1, version1, z(0.1), at(0, 5), "", nil, nil},
		// GDAL reads a scale of 0 and not a number, which leave no value.
		{"scale of 0", 1, compound, z(0), at(0, 5), "", nil, nil},
		{"not a number", 1, compound, z(math.NaN()), at(0, 5), "", nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			tags := map[uint16]any{geotiff.TagGeoKeyDirectory: c.keys, geotiff.TagModelPixelScale: c.pixel, geotiff.TagModelTiepoint: c.tie}
			if c.items != "" {
				tags[geotiff.TagGDALMetadata] = c.items
			}
			st := zarr.NewMemoryStore()
			if err := st.Set(ctx, "a.tif", scaledTIFF(c.bands, tags)); err != nil {
				t.Fatal(err)
			}
			ds, err := Open(ctx, st, "a.tif", nil)
			if err != nil {
				t.Fatal(err)
			}
			v := ds.Variable(DataName)
			scale, offset := v.Encoding["scale_factor"], v.Encoding["add_offset"]
			if fmt.Sprint(scale, offset) != fmt.Sprint(c.scale, c.offset) {
				t.Errorf("scale %v and offset %v, want %v and %v", scale, offset, c.scale, c.offset)
			}
			want, dtype := []float64{1000, 1010}, "int16"
			if c.scale != nil {
				dtype = "float64"
				for i := range want {
					want[i] = want[i]*c.scale.(float64) + c.offset.(float64)
				}
			}
			d, err := v.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d.Float64s()
			if err != nil {
				t.Fatal(err)
			}
			if v.DataType() != dtype || math.Abs(got[0]-want[0]) > 1e-9 || math.Abs(got[1]-want[1]) > 1e-9 {
				t.Errorf("%s values %v, want %s %v", v.DataType(), got[:2], dtype, want)
			}
		})
	}
}

// Tiepoints that give no transform are ground control points, and the CRS of
// the file is theirs. The pixels have none: their numbers would pass for
// coordinates. rasterio 1.5.2 finds a CRS in the same files.
func TestControlPoints(t *testing.T) {
	utm33 := []uint16{1, 1, 0, 3, 1024, 0, 1, 1, 1025, 0, 1, 1, 3072, 0, 1, 32633}
	// Projection method 5, which Open refuses for the CRS of pixels.
	unknown := []uint16{1, 1, 0, 5, 1024, 0, 1, 1, 1025, 0, 1, 1, 2048, 0, 1, 4326, 3072, 0, 1, 32767, 3075, 0, 1, 5}
	points := []float64{0, 0, 0, 500000, 5000000, 0, 2, 0, 0, 500020, 5000001, 0, 0, 1, 0, 499999, 4999990, 0}
	scale := []float64{10, 10, 0}
	for _, c := range []struct {
		name          string
		keys          []uint16
		scale, points []float64
		crs           string
	}{
		{"three points", utm33, nil, points, ""},
		{"one point", utm33, nil, points[:6], ""},
		{"points and a scale of 0", utm33, []float64{0, 0, 0}, points, ""},
		{"points in a CRS that cannot be read", unknown, nil, points, ""},
		{"a tiepoint and a scale", utm33, scale, points[:6], "EPSG:32633"},
		{"tiepoints and a scale", utm33, scale, points, "EPSG:32633"},
		{"half a tiepoint", utm33, nil, points[:3], "EPSG:32633"},
		{"no tiepoint", utm33, nil, nil, "EPSG:32633"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			tags := map[uint16]any{geotiff.TagGeoKeyDirectory: c.keys}
			if c.scale != nil {
				tags[geotiff.TagModelPixelScale] = c.scale
			}
			if c.points != nil {
				tags[geotiff.TagModelTiepoint] = c.points
			}
			st := zarr.NewMemoryStore()
			if err := st.Set(ctx, "a.tif", scaledTIFF(1, tags)); err != nil {
				t.Fatal(err)
			}
			ds, err := Open(ctx, st, "a.tif", nil)
			if err != nil {
				t.Fatal(err)
			}
			g, err := ds.Grid(ctx, DataName)
			if err != nil {
				t.Fatal(err)
			}
			crs, err := g.CRS()
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if crs != nil {
				got = crs.Code
			}
			if got != c.crs {
				t.Errorf("CRS %q, want %q", got, c.crs)
			}
			if c.crs != "" {
				return
			}
			box, err := geozarr.CRSFromCode("EPSG:32633")
			if err != nil {
				t.Fatal(err)
			}
			if w, err := g.ClipBox(0, 0, 2, 1, &geozarr.ClipOptions{CRS: box, AllowOneDimensional: true}); !errors.Is(err, geozarr.ErrMissingCRS) {
				t.Errorf("ClipBox of a box in EPSG:32633: %v, %v", w, err)
			}
		})
	}
}

func TestParseTag(t *testing.T) {
	for _, c := range []struct {
		key, value, wantKey string
		want                any
	}{
		{"A", "42", "A", int64(42)},
		{"A", " 12 ", "A", int64(12)},
		{"A", "-007", "A", int64(-7)},
		{"A", "1_000", "A", int64(1000)},
		{"A", "1__0", "A", "1__0"},
		{"A", "18446744073709551615", "A", uint64(math.MaxUint64)},
		{"A", "123456789012345678901234567890", "A", json.Number("123456789012345678901234567890")},
		{"A", "3.5", "A", 3.5},
		{"A", "1.", "A", 1.0},
		{"A", ".5e1", "A", 5.0},
		{"A", "1e500", "A", "1e500"}, // inf, which JSON can't hold
		{"A", "nan", "A", "nan"},
		{"A", "0x10", "A", "0x10"},
		{"A", "Area", "A", "Area"},
		{"A", "{1, 2.5,3}", "A", []any{1.0, 2.5, 3.0}},
		{"A", "{1,a}", "A", "{1,a}"},
		{"A", "{1_0,2}", "A", "{1_0,2}"},
		{"A", "{nan,1}", "A", "{nan,1}"},
		{"A", "{}", "A", "{}"},
		{"NC_GLOBAL#title", "x", "title", "x"},
	} {
		k, v := parseTag(c.key, c.value)
		if k != c.wantKey || !reflect.DeepEqual(v, c.want) {
			t.Errorf("parseTag(%q, %q) = %q, %#v, want %q, %#v", c.key, c.value, k, v, c.wantKey, c.want)
		}
	}
}

func TestFillValue(t *testing.T) {
	b64 := func(v float64) string {
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], math.Float64bits(v))
		return base64.StdEncoding.EncodeToString(b[:])
	}
	for _, c := range []struct {
		dtype, text string
		v           float64
		want        any // nil: none
	}{
		{"float32", "-9999.123", -9999.123, b64(float64(float32(-9999.123)))},
		{"float64", "-9999.123", -9999.123, b64(-9999.123)},
		{"float32", "nan", math.NaN(), b64(math.Float64frombits(0x7ff8000000000000))},
		{"uint8", "255", 255, uint64(255)},
		{"uint8", "256", 256, nil},
		{"uint8", "-1", -1, nil},
		{"int16", "-9999.5", -9999.5, int64(-9999)},
		{"int32", "nan", math.NaN(), nil},
		{"int64", "-9223372036854775808", -9223372036854775808, int64(math.MinInt64)},
		{"int64", "9007199254740993", 9007199254740992, int64(9007199254740993)},
		{"uint64", "18446744073709551615", 18446744073709551615, uint64(math.MaxUint64)},
	} {
		got, ok := fillValue(c.text, c.v, zarr.MustDataType(c.dtype))
		if !ok {
			got = nil
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s nodata %q: %#v, want %#v", c.dtype, c.text, got, c.want)
		}
	}
}

// An empty GDAL_NODATA tag is no nodata value. rasterio 1.5.2 (GDAL 3.12.2)
// reads the same values from these files, and None from the empty ones.
func TestNoDataTag(t *testing.T) {
	ctx := context.Background()
	for text, want := range map[string]string{"\x00": "<nil>", "": "<nil>", "\x00\x00\x00\x00\x00\x00": "<nil>", " \x00": "0", "none\x00": "0", "0\x00": "0", "1000\x00": "1000"} {
		st := zarr.NewMemoryStore()
		if err := st.Set(ctx, "a.tif", scaledTIFF(1, map[uint16]any{geotiff.TagGDALNoData: text})); err != nil {
			t.Fatal(err)
		}
		ds, err := Open(ctx, st, "a.tif", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(ds.Variable(DataName).Encoding["_FillValue"]); got != want {
			t.Errorf("GDAL_NODATA %q: _FillValue %s, want %s", text, got, want)
		}
	}
}

// emptyTIFF is a TIFF that says it holds one strip of w × h uint8 pixels.
// It ends after its only directory.
func emptyTIFF(w, h int) []byte {
	le := binary.LittleEndian
	entries := [][2]uint32{{256, uint32(w)}, {257, uint32(h)}, {258, 8}, {259, 1}, {262, 1}, {273, 8}, {277, 1}, {279, 1}}
	b := le.AppendUint32([]byte("II*\x00"), 8)
	b = le.AppendUint16(b, uint16(len(entries)))
	for _, e := range entries {
		b = le.AppendUint16(le.AppendUint16(b, uint16(e[0])), 4) // one LONG
		b = le.AppendUint32(le.AppendUint32(b, 1), e[1])
	}
	return le.AppendUint32(b, 0)
}

func openEmptyTIFF(t *testing.T, w, h int) *geozarr.Dataset {
	t.Helper()
	ctx := context.Background()
	st := zarr.NewMemoryStore()
	if err := st.Set(ctx, "a.tif", emptyTIFF(w, h)); err != nil {
		t.Fatal(err)
	}
	ds, err := Open(ctx, st, "a.tif", nil)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// Opening a file and finding its grid take memory for what the file holds,
// not for the width and height it claims.
func TestClaimedSize(t *testing.T) {
	// 160 MB of coordinates, and only then 32 GiB of them, which would kill
	// the test.
	for _, n := range []int{10_000_000, math.MaxInt32} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		g, err := openEmptyTIFF(t, n, n).Grid(context.Background(), DataName)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		if mib := (after.TotalAlloc - before.TotalAlloc) >> 20; mib > 16 {
			t.Fatalf("a file of %d bytes that claims %d × %d pixels takes %d MiB", len(emptyTIFF(n, n)), n, n, mib)
		}
		if l, b, r, tp, err := g.Bounds(true); err != nil || l != 0 || b != 0 || r != float64(n) || tp != float64(n) {
			t.Errorf("%d × %d pixels: bounds %v, %v, %v, %v, %v", n, n, l, b, r, tp, err)
		}
	}
}

// The coordinates of an image wider than a chunk of them are all of its
// pixels' centres.
func TestWideCoordinates(t *testing.T) {
	const w, h = 3*axisChunk + 5, axisChunk + 1
	ds := openEmptyTIFF(t, w, h)
	for name, n := range map[string]int{"x": w, "y": h} {
		d, err := ds.Variable(name).Read(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got, err := d.Float64s()
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != n {
			t.Fatalf("%s has %d values, want %d", name, len(got), n)
		}
		for i, v := range got {
			if v != float64(i)+0.5 {
				t.Fatalf("%s[%d] = %v, want %v", name, i, v, float64(i)+0.5)
			}
		}
	}
}
