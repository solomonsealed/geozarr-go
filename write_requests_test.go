package geozarr_test

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// letters is a dataset of n variables of one chunk, a, b, c and so on.
func letters(t *testing.T, n int) *geo.DatasetSpec {
	ds := &geo.DatasetSpec{}
	for i := range n {
		ds.Variables = append(ds.Variables, ints(t, string(rune('a'+i)), "x", 1, 2))
	}
	return ds
}

// Each new variable of one chunk costs a request for each of its metadata
// documents and one for the chunk, whether Write consolidates the store or
// keeps its consolidated metadata current. In a group that was there before,
// one more sees that the variable's path is still free.
func TestWriteRequests(t *testing.T) {
	yes, no := true, false
	for _, format := range []int{2, 3} {
		for _, group := range []string{"", "g/h"} {
			for _, c := range []struct {
				mode         string
				consolidated *bool
			}{{"w-", &yes}, {"w", &yes}, {"a", &yes}, {"a", &no}} {
				count := func(n int) int {
					s, requests := zarr.NewMemoryStore(), 0
					if c.mode == "a" {
						if err := geo.Write(t.Context(), s, group, &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "old", "x", 1, 2)}}, &geo.WriteOptions{ZarrFormat: format}); err != nil {
							t.Fatal(err)
						}
					}
					counted := &opStore{s: s, hook: func(_, _ string, done bool) error { requests += b2i(!done); return nil }}
					if err := geo.Write(t.Context(), counted, group, letters(t, n), &geo.WriteOptions{ZarrFormat: format, Mode: c.mode, Consolidated: c.consolidated}); err != nil {
						t.Fatal(err)
					}
					return requests
				}
				want := map[int]int{2: 3, 3: 2}[format] + b2i(c.mode == "a")
				if got := count(4) - count(3); got != want {
					t.Errorf("v%d, group %q, mode %s, consolidated=%v: %d requests for one more variable, want %d", format, group, c.mode, *c.consolidated, got, want)
				}
			}
		}
	}
}

// Writing a pyramid reads back none of the documents of its arrays.
func TestPyramidRequests(t *testing.T) {
	for _, format := range []int{2, 3} {
		s := &opStore{s: zarr.NewMemoryStore(), hook: func(op, key string, _ bool) error {
			if op == "Get" && path.Base(path.Dir(key)) == "band" {
				t.Errorf("v%d: Get %s", format, key)
			}
			return nil
		}}
		if err := pyramid(t).Write(t.Context(), s, "p", &geo.WriteOptions{ZarrFormat: format}); err != nil {
			t.Fatal(err)
		}
	}
}

// A variable that another program creates while Write stores the ones
// before it is not overwritten.
func TestWriteKeepsNewNode(t *testing.T) {
	for _, format := range []int{2, 3} {
		s, no := zarr.NewMemoryStore(), false
		opts := &geo.WriteOptions{ZarrFormat: format, Mode: "a", Consolidated: &no}
		if err := geo.Write(t.Context(), s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "old", "x", 1, 2)}}, opts); err != nil {
			t.Fatal(err)
		}
		racing := &opStore{s: s, hook: func(op, key string, done bool) error {
			if op == "Set" && strings.HasPrefix(key, "a/") && !isDocument(key) && done {
				return geo.Write(context.Background(), s, "", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "b", "x", 7, 8)}}, opts)
			}
			return nil
		}}
		err := geo.Write(t.Context(), racing, "", letters(t, 3), opts)
		if !errors.Is(err, zarr.ErrExists) || !strings.Contains(err.Error(), `variable "b"`) {
			t.Errorf("v%d: got %v, want an error that b exists", format, err)
		}
		if got := fmt.Sprint(values(t, s, "", "b")); got != "[7 8]" {
			t.Errorf("v%d: b reads %s", format, got)
		}
	}
}

// Adding variables to a group creates the groups above it that are missing,
// as zarr-python does.
func TestAddVariablesCreatesGroupsAbove(t *testing.T) {
	for format, doc := range map[int]string{2: ".zgroup", 3: "zarr.json"} {
		s, no := zarr.NewMemoryStore(), false
		opts := &geo.WriteOptions{ZarrFormat: format, Mode: "a", Consolidated: &no}
		if err := geo.Write(t.Context(), s, "g/h", letters(t, 1), opts); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{doc, "g/" + doc} {
			if err := s.Delete(t.Context(), key); err != nil {
				t.Fatal(err)
			}
		}
		if err := geo.Write(t.Context(), s, "g/h", letters(t, 3), opts); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{doc, "g/" + doc} {
			if _, ok, _ := s.Get(t.Context(), key, zarr.ByteRange{}); !ok {
				t.Errorf("v%d: no %s", format, key)
			}
		}
	}
}

// A store that cannot list its keys is still cleared of the documents that
// are at a variable's path in mode "w".
func TestOverwriteClearsUnlistable(t *testing.T) {
	s, no := zarr.NewMemoryStore(), false
	if err := s.Set(t.Context(), "b/.zattrs", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := geo.Write(t.Context(), unlistable{s}, "", letters(t, 2), &geo.WriteOptions{Mode: "w", Consolidated: &no}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get(t.Context(), "b/.zattrs", zarr.ByteRange{}); ok {
		t.Error("b/.zattrs is still there")
	}
}

// While Write fills a new group, it opens without consolidated metadata: an
// array is stored together with its attributes, which name the dimensions in
// Zarr v2.
func TestReadersDuringWrite(t *testing.T) {
	for format, group := range map[int]string{2: ".zgroup", 3: "zarr.json"} {
		s, no, there := zarr.NewMemoryStore(), false, false
		watched := &opStore{s: s, hook: func(op, key string, done bool) error {
			if !changes(op) || !done {
				return nil
			}
			if there = there || key == group; there {
				if _, err := geo.Open(context.Background(), geo.StoreSource(s), ""); err != nil {
					t.Errorf("v%d: after %s %s: %v", format, op, key, err)
				}
			}
			return nil
		}}
		if err := geo.Write(t.Context(), watched, "", letters(t, 3), &geo.WriteOptions{ZarrFormat: format, Consolidated: &no}); err != nil {
			t.Fatal(err)
		}
	}
}
