package geozarr_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// requestLog records the keys that are read, and the prefixes that are
// listed.
type requestLog struct {
	*zarr.MemoryStore
	mu       sync.Mutex
	requests []string
}

func (s *requestLog) add(request string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, request)
}

func (s *requestLog) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	s.add(key)
	return s.MemoryStore.Get(ctx, key, r)
}

func (s *requestLog) ListDir(ctx context.Context, prefix string) ([]string, error) {
	s.add(prefix + "*")
	return s.MemoryStore.ListDir(ctx, prefix)
}

// Open reads each metadata document of a group once, and the consolidated
// metadata only, if there is some.
func TestOpenRequests(t *testing.T) {
	ctx := t.Context()
	const arrays = 20
	spec := &geo.DatasetSpec{}
	for i := range arrays {
		spec.Variables = append(spec.Variables, ints(t, fmt.Sprintf("v%02d", i), "x", 1, 2))
	}
	for _, tc := range []struct {
		format       int
		consolidated bool
		want         int
	}{
		{3, true, 1},             // zarr.json
		{3, false, 2 + arrays},   // zarr.json, the listing, and the zarr.json of each array
		{2, true, 5},             // zarr.json, .zattrs, .zarray, .zgroup and .zmetadata
		{2, false, 6 + 2*arrays}, // these, the listing, and the .zattrs and .zarray of each array
	} {
		s := &requestLog{MemoryStore: zarr.NewMemoryStore()}
		if err := geo.Write(ctx, s.MemoryStore, "", spec, &geo.WriteOptions{ZarrFormat: tc.format, Consolidated: &tc.consolidated}); err != nil {
			t.Fatal(err)
		}
		ds, err := geo.Open(ctx, geo.StoreSource(s), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(ds.Variables) != arrays {
			t.Errorf("v%d, consolidated %t: opened %d variables", tc.format, tc.consolidated, len(ds.Variables))
		}
		slices.Sort(s.requests)
		if n := len(slices.Compact(slices.Clone(s.requests))); len(s.requests) != tc.want || n != tc.want {
			t.Errorf("v%d, consolidated %t: %d requests, %d of them different, want %d", tc.format, tc.consolidated, len(s.requests), n, tc.want)
		}
	}
}

// Opening a group again with the same source reads its arrays again, so that
// it finds what was appended since.
func TestOpenAgain(t *testing.T) {
	ctx := t.Context()
	s := zarr.NewMemoryStore()
	no := false
	spec := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 1, 2)}}
	if err := geo.Write(ctx, s, "", spec, &geo.WriteOptions{Consolidated: &no}); err != nil {
		t.Fatal(err)
	}
	src := geo.StoreSource(s)
	for _, want := range []uint64{2, 4} {
		ds, err := geo.Open(ctx, src, "")
		if err != nil {
			t.Fatal(err)
		}
		a, err := src.OpenArray(ctx, "x")
		if err != nil {
			t.Fatal(err)
		}
		if ds.Dims["x"] != want || a.Shape()[0] != want {
			t.Errorf("Open finds %d values, OpenArray %d, want %d", ds.Dims["x"], a.Shape()[0], want)
		}
		if err := geo.Write(ctx, s, "", spec, &geo.WriteOptions{AppendDim: "x"}); err != nil {
			t.Fatal(err)
		}
	}
}

// twoLevels returns a pyramid of two levels, each with three bands, x and y.
func twoLevels(t *testing.T) *geo.Pyramid {
	bands := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 0, 1, 2, 3), ints(t, "y", "y", 3, 2, 1, 0)}}
	for _, name := range []string{"red", "green", "blue"} {
		bands.Variables = append(bands.Variables, floats(t, name, []string{"y", "x"}, 4, 4))
	}
	p, err := geo.BuildPyramid(bands, &geo.PyramidOptions{Levels: 2})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// OpenLevel asks for nothing that the consolidated metadata of the
// multiscales group lists. Without, it asks for the level only, and once.
func TestOpenLevelRequests(t *testing.T) {
	ctx := t.Context()
	pyramid := twoLevels(t)
	const arrays = 5
	for _, tc := range []struct {
		format       int
		consolidated bool
		want         int
	}{
		{3, true, 0},
		{2, true, 0},
		{3, false, 2 + arrays}, // as many as Open, see TestOpenRequests
		{2, false, 6 + 2*arrays},
	} {
		for _, top := range []string{"", "scenes/a"} {
			for _, asset := range []string{"1", "1/red"} { // a group and an array
				s := &requestLog{MemoryStore: zarr.NewMemoryStore()}
				if err := pyramid.Write(ctx, s.MemoryStore, top, &geo.WriteOptions{ZarrFormat: tc.format, Consolidated: &tc.consolidated}); err != nil {
					t.Fatal(err)
				}
				if tc.consolidated { // for top itself
					if _, err := zarr.ConsolidateMetadata(ctx, s.MemoryStore, top); err != nil {
						t.Fatal(err)
					}
				}
				root, err := geo.Open(ctx, geo.StoreSource(s), top)
				if err != nil {
					t.Fatal(err)
				}
				s.requests = nil
				level, err := root.OpenLevel(ctx, geo.Level{Asset: asset})
				if err != nil {
					t.Fatal(err)
				}
				if v := level.Variable("red"); v == nil || v.Shape[0] != 2 || len(level.Variables) != arrays {
					t.Errorf("v%d, consolidated %t: level %s has the variables %v", tc.format, tc.consolidated, asset, level.DataVars)
				}
				if len(s.requests) != tc.want {
					t.Errorf("v%d, consolidated %t: %d requests for level %s, want %d: %v", tc.format, tc.consolidated, len(s.requests), asset, tc.want, s.requests)
				}
			}
		}
	}
}

// The consolidated metadata of the multiscales group describes a level as it
// was when the group was opened. A level that it does not list, or lists
// without its arrays, is read from the store.
func TestOpenLevelListed(t *testing.T) {
	ctx := t.Context()
	s := zarr.NewMemoryStore()
	if err := twoLevels(t).Write(ctx, s, "", nil); err != nil {
		t.Fatal(err)
	}
	bare := func(p string) {
		if _, err := zarr.CreateGroup(ctx, s, p, zarr.GroupSpec{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	bare("bare")
	if _, err := zarr.ConsolidateMetadata(ctx, s, ""); err != nil {
		t.Fatal(err)
	}
	bare("new")
	for _, p := range []string{"bare", "new"} {
		if _, err := zarr.CreateArray(ctx, s, p+"/red", zarr.ArraySpec{Shape: []uint64{2}, Type: zarr.MustDataType("uint8"), DimensionNames: []string{"x"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	rows := func(src geo.Source, asset string) uint64 {
		root, err := geo.Open(ctx, src, "")
		if err != nil {
			t.Fatal(err)
		}
		level, err := root.OpenLevel(ctx, geo.Level{Asset: asset})
		if err != nil {
			t.Fatal(err)
		}
		if level.Variable("red") == nil {
			t.Fatalf("level %s has the variables %v", asset, level.DataVars)
		}
		return level.Variable("red").Shape[0]
	}
	src := geo.StoreSource(s)
	for _, asset := range []string{"1", "bare", "new"} {
		if n := rows(src, asset); n != 2 {
			t.Errorf("level %s has %d rows, want 2", asset, n)
		}
	}
	more := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "y", "y", -1, -2)}}
	for _, name := range []string{"red", "green", "blue"} {
		more.Variables = append(more.Variables, floats(t, name, []string{"y", "x"}, 2, 2))
	}
	if err := geo.Write(ctx, s, "1", more, &geo.WriteOptions{AppendDim: "y"}); err != nil {
		t.Fatal(err)
	}
	if old, now := rows(src, "1"), rows(geo.StoreSource(s), "1"); old != 2 || now != 4 {
		t.Errorf("after an append, the source has a level of %d rows and a new one of %d, want 2 and 4", old, now)
	}
}
