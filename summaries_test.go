package geozarr_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

func copyStore(t *testing.T, s *zarr.MemoryStore) *zarr.MemoryStore {
	t.Helper()
	ctx := context.Background()
	c := zarr.NewMemoryStore()
	for k, v := range snapshot(t, s) {
		if err := c.Set(ctx, k, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func summaryKey(format int, group string) string {
	name := ".zmetadata"
	if format == 3 {
		name = "zarr.json"
	}
	if group == "" {
		return name
	}
	return group + "/" + name
}

// summaryOf returns the document holding the consolidated metadata of the
// group, or "" if it has none.
func summaryOf(t *testing.T, s zarr.Store, format int, group string) string {
	t.Helper()
	b, ok, err := s.Get(context.Background(), summaryKey(format, group), zarr.ByteRange{})
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	if format == 3 {
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if doc["consolidated_metadata"] == nil {
			return ""
		}
	}
	return string(b)
}

// consolidated returns the document consolidating a copy of s at the group
// writes.
func consolidated(t *testing.T, s *zarr.MemoryStore, format int, group string) string {
	t.Helper()
	c := copyStore(t, s)
	if _, err := zarr.ConsolidateMetadata(context.Background(), c, group); err != nil {
		t.Fatal(err)
	}
	return summaryOf(t, c, format, group)
}

// After a write, every summary of a group containing the written one
// equals what consolidating that group gives (siblings' entries
// included), except the root's, which the write consolidates unless told
// not to, and the written group's own: a Zarr v3 group's is dropped as
// zarr-python drops it, and overwriting a group deletes its .zmetadata.
func TestWritesKeepSummariesCurrent(t *testing.T) {
	ctx := t.Context()
	ds := func(vars ...*geo.VariableSpec) *geo.DatasetSpec { return &geo.DatasetSpec{Variables: vars} }
	ops := []struct {
		name string
		ds   func() *geo.DatasetSpec
		opts geo.WriteOptions
		data []float64
	}{
		{"append", func() *geo.DatasetSpec { return ds(ints(t, "x", "x", 3), ints(t, "data", "x", 9)) }, geo.WriteOptions{AppendDim: "x"}, []float64{7, 8, 9}},
		{"new variable", func() *geo.DatasetSpec { return ds(ints(t, "b", "x", 3, 4)) }, geo.WriteOptions{Mode: "a"}, []float64{7, 8}},
		{"overwrite", func() *geo.DatasetSpec { return ds(ints(t, "x", "x", 1, 2, 3), ints(t, "data", "x", 4, 5, 6)) }, geo.WriteOptions{Mode: "w"}, []float64{4, 5, 6}},
	}
	for _, format := range []int{2, 3} {
		for _, group := range []string{"", "a/b"} {
			for _, consolidate := range []bool{false, true} {
				for _, op := range ops {
					t.Run(fmt.Sprintf("v%d/%q/consolidated=%t/%s", format, group, consolidate, op.name), func(t *testing.T) {
						s := zarr.NewMemoryStore()
						write := func(path string, d *geo.DatasetSpec, o geo.WriteOptions) {
							t.Helper()
							o.ZarrFormat = format
							if err := geo.Write(ctx, s, path, d, &o); err != nil {
								t.Fatal(err)
							}
						}
						original := ds(ints(t, "x", "x", 1, 2), ints(t, "data", "x", 7, 8))
						if group != "" {
							write("", &geo.DatasetSpec{Attrs: geo.NewAttrs("title", "root")}, geo.WriteOptions{})
						}
						write(group, original, geo.WriteOptions{Mode: "a"})
						write("sibling", ds(ints(t, "z", "z", 1, 2, 3)), geo.WriteOptions{})
						for _, g := range []string{group, ""} {
							if _, err := zarr.ConsolidateMetadata(ctx, s, g); err != nil {
								t.Fatal(err)
							}
						}
						groups := []string{"", "a", "a/b"}
						if group == "" {
							groups = []string{""}
						}
						had := map[string]bool{}
						for _, g := range groups {
							had[g] = summaryOf(t, s, format, g) != ""
						}

						o := op.opts
						o.Consolidated = &consolidate
						write(group, op.ds(), o)

						if got := values(t, s, group, "data"); !slices.Equal(got, op.data) {
							t.Errorf("data reads %v, want %v", got, op.data)
						}
						if !(group == "" && op.name == "overwrite") {
							if got := values(t, s, "sibling", "z"); !slices.Equal(got, []float64{1, 2, 3}) {
								t.Errorf("the sibling reads %v", got)
							}
						}
						for _, g := range groups {
							got := summaryOf(t, s, format, g)
							switch {
							case g == "" && consolidate:
								if want := consolidated(t, s, format, g); got != want {
									t.Errorf("the root's summary is\n%s\nwant\n%s", got, want)
								}
							case g == group && (format == 3 || op.name == "overwrite"):
								// Overwriting deletes the group with its .zmetadata.
								if got != "" {
									t.Errorf("the written group keeps its summary")
								}
							case !had[g]:
								if got != "" {
									t.Errorf("%q gained a summary", g)
								}
							default:
								if want := consolidated(t, s, format, g); got != want {
									t.Errorf("the summary of %q is\n%s\nwant\n%s", g, got, want)
								}
							}
						}
					})
				}
			}
		}
	}
}

// unlistable hides a store's listing.
type unlistable struct{ s *zarr.MemoryStore }

func (u unlistable) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	return u.s.Get(ctx, key, r)
}
func (u unlistable) Set(ctx context.Context, key string, value []byte) error {
	return u.s.Set(ctx, key, value)
}
func (u unlistable) Delete(ctx context.Context, key string) error { return u.s.Delete(ctx, key) }

// A store that cannot list keeps the summaries above the written group,
// as xarray leaves them: readers of such a store have no other way to find
// the members.
func TestUnlistableStoreKeepsSummaries(t *testing.T) {
	ctx := t.Context()
	s := zarr.NewMemoryStore()
	for _, step := range []struct {
		path string
		ds   *geo.DatasetSpec
	}{
		{"", &geo.DatasetSpec{}},
		{"a/b", &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 1, 2), ints(t, "data", "x", 7, 8)}}},
	} {
		if err := geo.Write(ctx, s, step.path, step.ds, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := zarr.ConsolidateMetadata(ctx, s, "a/b"); err != nil {
		t.Fatal(err)
	}
	root := summaryOf(t, s, 3, "")
	no := false
	more := &geo.DatasetSpec{Variables: []*geo.VariableSpec{ints(t, "x", "x", 3), ints(t, "data", "x", 9)}}
	if err := geo.Write(ctx, unlistable{s}, "a/b", more, &geo.WriteOptions{AppendDim: "x", Consolidated: &no}); err != nil {
		t.Fatal(err)
	}
	if got := summaryOf(t, s, 3, ""); got != root || !strings.Contains(got, `"a/b/data"`) {
		t.Errorf("the root's summary changed:\n%s", got)
	}
}
