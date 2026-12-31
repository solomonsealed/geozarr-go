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
