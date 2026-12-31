package geozarr_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// orderStore records the keys written, and with meet above 0, holds each
// write to a level back until that many levels have one in progress.
type orderStore struct {
	*zarr.MemoryStore
	meet int
	met  chan struct{}

	mu     sync.Mutex
	levels map[string]bool
	keys   []string
}

// levelOf returns the level that a key below the group "p" is in.
func levelOf(key string) (string, bool) {
	level, _, _ := strings.Cut(strings.TrimPrefix(key, "p/"), "/")
	_, err := strconv.Atoi(level)
	return level, err == nil
}

func (s *orderStore) Set(ctx context.Context, key string, value []byte) error {
	level, isLevel := levelOf(key)
	s.mu.Lock()
	s.keys = append(s.keys, key)
	if isLevel && !s.levels[level] {
		if s.levels[level] = true; len(s.levels) == s.meet {
			close(s.met)
		}
	}
	s.mu.Unlock()
	if isLevel && s.meet > 0 {
		select {
		case <-s.met:
		case <-time.After(10 * time.Second):
			return errors.New("the levels are written one after another")
		}
	}
	return s.MemoryStore.Set(ctx, key, value)
}

// Pyramid.Write writes the levels at the same time, and the layout, which
// promises them, after them.
func TestPyramidWriteOrder(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		s := &orderStore{MemoryStore: zarr.NewMemoryStore(), meet: 2, met: make(chan struct{}), levels: map[string]bool{}}
		if err := pyramid(t).Write(ctx, s, "p", &geo.WriteOptions{ZarrFormat: format}); err != nil {
			t.Fatalf("v%d: %v", format, err)
		}
		layout, lastLevel := 0, 0
		for i, key := range s.keys {
			if _, ok := levelOf(key); ok {
				lastLevel = i
			} else if key == "p/zarr.json" || key == "p/.zattrs" {
				layout = i
			}
		}
		if layout < lastLevel {
			t.Errorf("v%d: %s, with the layout, is written before %s", format, s.keys[layout], s.keys[lastLevel])
		}
	}
}

// A store that fails partway through a pyramid leaves a group without a
// layout, and consolidated metadata above it that lists neither the levels
// of the pyramid that was replaced nor incomplete ones.
func TestPyramidWriteFailure(t *testing.T) {
	ctx := t.Context()
	for _, format := range []int{2, 3} {
		s := failStore{zarr.NewMemoryStore(), "p/1/band/"}
		if err := pyramid(t).Write(ctx, s.MemoryStore, "p", &geo.WriteOptions{ZarrFormat: format}); err != nil {
			t.Fatal(err)
		}
		if ds, err := geo.Open(ctx, geo.StoreSource(s), "p"); err != nil {
			t.Fatal(err)
		} else if m, err := ds.Multiscales(); err != nil || m == nil {
			t.Fatalf("v%d: Multiscales before: %v, %v", format, m, err)
		}
		err := pyramid(t).Write(ctx, s, "p", &geo.WriteOptions{Mode: "w", ZarrFormat: format})
		if !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "pyramid level 1") {
			t.Fatalf("v%d: got %v, want the injected failure on level 1", format, err)
		}
		ds, err := geo.Open(ctx, geo.StoreSource(s), "p")
		if err != nil {
			t.Fatal(err)
		}
		if m, err := ds.Multiscales(); err != nil || m != nil {
			t.Errorf("v%d: Multiscales after the failure: %v, %v; want none", format, m, err)
		}
		root := map[int]string{2: ".zmetadata", 3: "zarr.json"}[format]
		if doc := snapshot(t, s)[root]; !strings.Contains(doc, "metadata") || strings.Contains(doc, "band") {
			t.Errorf("v%d: the consolidated metadata lists levels of an incomplete pyramid: %s", format, doc)
		}
	}
}
