package geozarr_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// meetingStore holds each read of a coordinate's values until as many as meet
// are in progress. It fails those of the coordinates named in fail.
type meetingStore struct {
	*zarr.MemoryStore
	mu      sync.Mutex
	meet    int
	waiting int
	all     chan struct{}
	reads   map[string]int
	fail    map[string]error
}

func (s *meetingStore) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	name, _, chunk := strings.Cut(key, "/c")
	if !chunk {
		return s.MemoryStore.Get(ctx, key, r)
	}
	s.mu.Lock()
	s.reads[name]++
	all, err := s.all, s.fail[name]
	if s.waiting++; s.waiting == s.meet {
		close(s.all)
	}
	s.mu.Unlock()
	select {
	case <-all:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	if err != nil {
		return nil, false, err
	}
	return s.MemoryStore.Get(ctx, key, r)
}

// expect makes the next n reads of coordinates wait for each other.
func (s *meetingStore) expect(n int, fail map[string]error) {
	s.meet, s.waiting, s.all, s.reads, s.fail = n, 0, make(chan struct{}), map[string]int{}, fail
}

func openMeeting(t *testing.T) (*meetingStore, *geo.Dataset) {
	t.Helper()
	dims := []string{"lead_time", "latitude", "longitude", "member"}
	spec := &geo.DatasetSpec{}
	for _, d := range dims {
		spec.Variables = append(spec.Variables, ints(t, d, d, 10, 20, 30))
	}
	for i := range 12 {
		data, err := zarr.FromSlice([]uint64{3, 3, 3, 3}, make([]float32, 81))
		if err != nil {
			t.Fatal(err)
		}
		spec.Variables = append(spec.Variables, &geo.VariableSpec{Name: fmt.Sprintf("v%d", i), Dims: dims, Data: &geo.Data{Values: data}})
	}
	s := &meetingStore{MemoryStore: zarr.NewMemoryStore()}
	if err := geo.Write(t.Context(), s.MemoryStore, "", spec, nil); err != nil {
		t.Fatal(err)
	}
	s.expect(1, nil)
	ds, err := geo.Open(t.Context(), geo.StoreSource(s), "")
	if err != nil {
		t.Fatal(err)
	}
	return s, ds
}

// A selection reads the coordinates it needs at the same time, and none if a
// label is for no dimension. If several fail, the first by name is reported, and
// those that did not fail are kept.
func TestSelReadsCoordinatesTogether(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, ds := openMeeting(t)
	labels := map[string]any{"member": 10, "longitude": 30, "latitude": 20, "lead_time": 10}

	s.expect(1, nil)
	if _, err := ds.Sel(ctx, map[string]any{"member": 10, "height": 2, "latitude": 20}, nil); err == nil || len(s.reads) != 0 {
		t.Errorf("no dimension: %v after %v", err, s.reads)
	}
	east, lead := errors.New("no longitude"), errors.New("no lead time")
	s.expect(4, map[string]error{"longitude": east, "lead_time": lead})
	if _, err := ds.Sel(ctx, labels, nil); !errors.Is(err, lead) {
		t.Errorf("two coordinates fail: %v", err)
	}
	s.expect(2, nil)
	sel, err := ds.Sel(ctx, labels, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.reads) != 2 || s.reads["longitude"] != 1 || s.reads["lead_time"] != 1 {
		t.Errorf("after the failure: %v", s.reads)
	}
	if fmt.Sprint(sel) != fmt.Sprint(map[string]zarr.DimSelector{"member": zarr.Index(0), "longitude": zarr.Index(2), "latitude": zarr.Index(1), "lead_time": zarr.Index(0)}) {
		t.Errorf("selected %v", sel)
	}
}

// The variables of a dataset share the coordinates of their grid, so these are
// read once, both at the same time. A failed read is not kept, and that of X is
// the one to report.
func TestGridReadsCoordinatesOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, ds := openMeeting(t)
	east, north := errors.New("no longitude"), errors.New("no latitude")
	s.expect(2, map[string]error{"longitude": east, "latitude": north})
	g, err := ds.Grid(ctx, "v0")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Transform(false); !errors.Is(err, east) {
		t.Errorf("both coordinates fail: %v", err)
	}
	s.expect(2, nil)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			g, err := ds.Grid(ctx, fmt.Sprintf("v%d", i))
			if err != nil {
				t.Error(err)
				return
			}
			if tr, err := g.Transform(false); err != nil || tr[0] != 10 || tr[2] != 5 || tr[4] != 10 || tr[5] != 5 {
				t.Errorf("v%d: %v, %v", i, tr, err)
			}
		})
	}
	wg.Wait()
	if len(s.reads) != 2 || s.reads["longitude"] != 1 || s.reads["latitude"] != 1 {
		t.Errorf("12 variables read the coordinates %v times", s.reads)
	}
}
