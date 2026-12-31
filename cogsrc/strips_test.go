package cogsrc

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	geozarr "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// stripTIFF is an uncompressed TIFF of w × h uint16 pixels in strips of some
// rows, each at pixel(band, y, x), and returns where the strips start.
func stripTIFF(w, h, bands, rows int, planar bool) (file []byte, offsets []uint32) {
	le := binary.LittleEndian
	b := []byte("II*\x00\x00\x00\x00\x00")
	var counts []uint32
	strip := func(y0 int, bands ...int) {
		offsets = append(offsets, uint32(len(b)))
		for y := y0; y < min(y0+rows, h); y++ {
			for x := range w {
				for _, band := range bands {
					b = le.AppendUint16(b, pixel(band, y, x))
				}
			}
		}
		counts = append(counts, uint32(len(b))-offsets[len(offsets)-1])
	}
	all := []int{0, 1, 2}[:bands]
	config := uint32(1)
	if planar {
		config = 2
		for _, band := range all {
			for y := 0; y < h; y += rows {
				strip(y, band)
			}
		}
	} else {
		for y := 0; y < h; y += rows {
			strip(y, all...)
		}
	}
	tags := []struct {
		id     uint16
		values []uint32
	}{
		{256, []uint32{uint32(w)}}, {257, []uint32{uint32(h)}}, {258, slices.Repeat([]uint32{16}, bands)}, {259, []uint32{1}}, {262, []uint32{1}},
		{273, offsets}, {277, []uint32{uint32(bands)}}, {278, []uint32{uint32(rows)}}, {279, counts}, {284, []uint32{config}},
	}
	for i, t := range tags {
		if len(t.values) > 1 {
			at := uint32(len(b))
			b, _ = binary.Append(b, le, t.values)
			tags[i].values = append([]uint32{at}, t.values[1:]...)
		}
	}
	le.PutUint32(b[4:], uint32(len(b)))
	b = le.AppendUint16(b, uint16(len(tags)))
	for _, t := range tags {
		b = le.AppendUint32(le.AppendUint16(le.AppendUint16(b, t.id), 4), uint32(len(t.values)))
		b = le.AppendUint32(b, t.values[0])
	}
	return le.AppendUint32(b, 0), offsets
}

func pixel(band, y, x int) uint16 { return uint16(20011*band + 257*y + x) }

// countingStore counts the reads of a store and their bytes.
type countingStore struct {
	*zarr.MemoryStore
	gets, bytes atomic.Int64
}

func (s *countingStore) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	b, ok, err := s.MemoryStore.Get(ctx, key, r)
	s.gets.Add(1)
	s.bytes.Add(int64(len(b)))
	return b, ok, err
}

// openStrips opens a file, and reads a pixel so that the places of the strips
// are known.
func openStrips(t *testing.T, file []byte) (*countingStore, *geozarr.Variable) {
	t.Helper()
	ctx := t.Context()
	st := &countingStore{MemoryStore: zarr.NewMemoryStore()}
	if err := st.Set(ctx, "a.tif", file); err != nil {
		t.Fatal(err)
	}
	ds, err := Open(ctx, st, "a.tif", nil)
	if err != nil {
		t.Fatal(err)
	}
	v := ds.Variable(DataName)
	if _, err := v.ReadRegion(ctx, make([]uint64, len(v.Dims)), []uint64{1, 1, 1}[:len(v.Dims)]); err != nil {
		t.Fatal(err)
	}
	st.gets.Store(0)
	st.bytes.Store(0)
	return st, v
}

// checkRows reads a window of an image of stripTIFF, of all bands.
func checkRows(t *testing.T, v *geozarr.Variable, y, x, height, width int) {
	t.Helper()
	start, count := []uint64{uint64(y), uint64(x)}, []uint64{uint64(height), uint64(width)}
	bands := 1
	if len(v.Dims) == 3 {
		bands = int(v.Shape[0])
		start, count = append([]uint64{0}, start...), append([]uint64{uint64(bands)}, count...)
	}
	d, err := v.ReadRegion(t.Context(), start, count)
	if err != nil {
		t.Fatalf("rows %d to %d: %v", y, y+height, err)
	}
	for i := range bands * height * width {
		want := pixel(i/(height*width), y+i/width%height, x+i%width)
		if got := binary.LittleEndian.Uint16(d.Values.Data[2*i:]); got != want {
			t.Fatalf("rows %d to %d: value %d is %d, want %d", y, y+height, i, got, want)
		}
	}
}

// A read of an image in strips fetches those that hold a MiB of pixels in one
// request, and no others than the read touches. Rows read one after another
// take a few requests for a MiB, and no strip is fetched twice.
func TestStrips(t *testing.T) {
	const w, h = 2000, 600
	for _, c := range []struct {
		bands, rows int
		planar      bool
	}{{1, 1, false}, {1, 7, false}, {3, 1, false}, {3, 1, true}, {3, 4, true}} {
		t.Run(fmt.Sprintf("%d bands, %d rows, planar %v", c.bands, c.rows, c.planar), func(t *testing.T) {
			file, _ := stripTIFF(w, h, c.bands, c.rows, c.planar)
			st, v := openStrips(t, file)
			if chunks := v.Array.Chunks(); chunks[len(chunks)-2] != uint64(c.rows) {
				t.Errorf("chunks %v, want the strips", chunks)
			}
			row, apart := 2*w*c.bands, 1 // a row of all bands, in one place or several
			if c.planar {
				row, apart = 2*w, c.bands
			}
			mib := 1 << 20 / (c.rows * row) * c.rows // rows
			// check wants some requests for each MiB with rows of y0 to
			// y1-1, and the bytes of their strips.
			check := func(what string, y0, y1, some int) {
				t.Helper()
				requests := some * apart * ((y1-1)/mib - y0/mib + 1)
				size := apart * row * (min(h, (y1+c.rows-1)/c.rows*c.rows) - y0/c.rows*c.rows)
				if got := int(st.gets.Swap(0)); got > requests {
					t.Errorf("%s: %d requests, want at most %d", what, got, requests)
				}
				if got := int(st.bytes.Swap(0)); got > size {
					t.Errorf("%s: %d bytes fetched, want %d", what, got, size)
				}
			}
			checkRows(t, v, 210, 500, 140, 300)
			check("a window", 210, 350, 1)
			checkRows(t, v, 0, 0, h, w)
			check("the image", 0, h, 1)
			for y := h - 1; y >= 0; y -= 50 {
				checkRows(t, v, y, 1000, 1, 1)
				check("a pixel", y, y+1, 1)
			}
			for y := range h {
				checkRows(t, v, y, 0, 1, 10)
			}
			check("rows one after another", 0, h, 5)
		})
	}
}

// A damaged strip is an error where it is read, and not in the rows before it.
func TestDamagedStrip(t *testing.T) {
	const bad = 40
	file, offsets := stripTIFF(2000, 100, 1, 1, false)
	// The strip's place in the list of offsets: past the end of the file.
	list := binary.LittleEndian.AppendUint32(nil, offsets[bad])
	list = binary.LittleEndian.AppendUint32(list, offsets[bad+1])
	at := bytes.Index(file, list)
	binary.LittleEndian.PutUint32(file[at:], uint32(len(file)))
	_, v := openStrips(t, file)
	for y := range 100 {
		if y == bad {
			if _, err := v.ReadRegion(t.Context(), []uint64{bad, 0}, []uint64{1, 10}); err == nil {
				t.Error("no error for the damaged strip")
			}
			continue
		}
		checkRows(t, v, y, 0, 1, 10)
	}
}
