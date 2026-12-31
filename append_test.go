package geozarr_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	geo "github.com/solomonsealed/geozarr-go"
	zarr "github.com/solomonsealed/zarr-go"
)

// opStore calls hook before each operation of a store, and after it with
// done set. An error from hook is the operation's.
type opStore struct {
	s    *zarr.MemoryStore
	hook func(op, key string, done bool) error
	mu   sync.Mutex
}

func (o *opStore) do(ctx context.Context, op, key string, f func() error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := o.hook(op, key, false); err != nil {
		return err
	}
	if err := f(); err != nil {
		return err
	}
	return o.hook(op, key, true)
}

func (o *opStore) Get(ctx context.Context, key string, r zarr.ByteRange) (b []byte, ok bool, err error) {
	err = o.do(ctx, "Get", key, func() error { b, ok, err = o.s.Get(ctx, key, r); return err })
	return b, ok, err
}
func (o *opStore) Set(ctx context.Context, key string, value []byte) error {
	return o.do(ctx, "Set", key, func() error { return o.s.Set(ctx, key, value) })
}
func (o *opStore) Delete(ctx context.Context, key string) error {
	return o.do(ctx, "Delete", key, func() error { return o.s.Delete(ctx, key) })
}
func (o *opStore) List(ctx context.Context, prefix string) (keys []string, err error) {
	err = o.do(ctx, "List", prefix, func() error { keys, err = o.s.List(ctx, prefix); return err })
	return keys, err
}
func (o *opStore) ListDir(ctx context.Context, prefix string) (names []string, err error) {
	err = o.do(ctx, "ListDir", prefix, func() error { names, err = o.s.ListDir(ctx, prefix); return err })
	return names, err
}

func changes(op string) bool { return op == "Set" || op == "Delete" }

func isDocument(key string) bool {
	return slices.Contains([]string{"zarr.json", ".zarray", ".zattrs", ".zgroup", ".zmetadata"}, path.Base(key))
}

// chunked is a variable of float64 values in chunks of 4 along its first
// dimension and 1 along the others.
func chunked(t *testing.T, name string, dims []string, shape []uint64, values ...float64) *geo.VariableSpec {
	t.Helper()
	nd, err := zarr.FromSlice(shape, values)
	if err != nil {
		t.Fatal(err)
	}
	chunks := slices.Repeat([]int{1}, len(dims))
	chunks[0] = 4
	return &geo.VariableSpec{Name: name, Dims: dims, Data: &geo.Data{Values: nd}, Encoding: map[string]any{"chunks": chunks, "compressors": nil}}
}

// series is a dataset with the steps from start to start+n along time: a
// coordinate, two variables, the second with a codec that rounds to 16ths
// and chunks of missing values only, and one without time, which changes
// with start.
func series(t *testing.T, start, n int) *geo.DatasetSpec {
	t.Helper()
	times, temp, wind := make([]float64, n), make([]float64, n), make([]float64, 2*n)
	for i := range n {
		times[i], temp[i], wind[2*i], wind[2*i+1] = float64(start+i), float64(280+start+i), float64(start+i)+0.3, math.NaN()
	}
	ds := &geo.DatasetSpec{Attrs: geo.NewAttrs("steps", start+n), Variables: []*geo.VariableSpec{
		chunked(t, "time", []string{"time"}, []uint64{uint64(n)}, times...),
		chunked(t, "height", []string{"y"}, []uint64{2}, float64(start), float64(start+1)),
		chunked(t, "t2m", []string{"time"}, []uint64{uint64(n)}, temp...),
		chunked(t, "wind", []string{"time", "y"}, []uint64{uint64(n), 2}, wind...),
	}}
	ds.Variable("wind").Encoding["filters"] = []zarr.CodecSpec{{Name: "numcodecs.quantize", Configuration: json.RawMessage(`{"digits": 1, "dtype": "<f8"}`)}}
	return ds
}

// describeSeries returns the length of a series whose values are right, or
// what is wrong with it.
func describeSeries(s zarr.Store, path string) string {
	ds, err := geo.Open(context.Background(), geo.StoreSource(s), path)
	if err != nil {
		return err.Error()
	}
	for _, name := range []string{"time", "t2m", "wind"} {
		d, err := ds.Variable(name).Read(context.Background())
		if err != nil {
			return err.Error()
		}
		v, err := d.Float64s()
		if err != nil {
			return err.Error()
		}
		for i, x := range v {
			want := map[string]float64{"time": float64(i), "t2m": float64(280 + i), "wind": float64(i/2) + 0.3125}[name]
			if missing := name == "wind" && i%2 == 1; missing != math.IsNaN(x) || !missing && x != want {
				return fmt.Sprintf("%s[%d] is %v", name, i, x)
			}
		}
	}
	return fmt.Sprintf("%d steps", ds.Dims["time"])
}

// Whatever operation of the store fails, an append that returns an error
// leaves the dataset with the length and the values it had, and can be
// repeated: the store is then what it would be without the failure. Only a
// store that does not come back while the documents are replaced leaves
// arrays of different lengths, and only for readers without consolidated
// metadata.
func TestAppendSurvivesFailures(t *testing.T) {
	const always, forGood = 1, 2
	kinds := []struct {
		name   string
		writes bool // for the operations that change the store
		done   bool // the operation is done all the same
		lasts  int  // it fails always, or for good with all others after it, not just once
		cancel bool // the context is cancelled
	}{
		{name: "fails"},
		{name: "is done but fails", writes: true, done: true},
		{name: "fails always", writes: true, lasts: always},
		{name: "fails and then all fail", writes: true, lasts: forGood},
		{name: "is done but fails and then all fail", writes: true, done: true, lasts: forGood},
		{name: "is cancelled", writes: true, cancel: true},
	}
	for _, format := range []int{2, 3} {
		for _, c := range []struct {
			path         string
			consolidated bool
		}{{"", true}, {"", false}, {"a/b", true}} {
			base := zarr.NewMemoryStore()
			if err := geo.Write(t.Context(), base, c.path, series(t, 0, 6), &geo.WriteOptions{ZarrFormat: format, Consolidated: &c.consolidated}); err != nil {
				t.Fatal(err)
			}
			write := func(ctx context.Context, s zarr.WritableStore) error {
				ds := series(t, 6, 5)
				ds.Variables = append(ds.Variables, chunked(t, "gust", []string{"y"}, []uint64{2}, math.NaN(), math.NaN())) // new, and without a chunk
				return geo.Write(ctx, s, c.path, ds, &geo.WriteOptions{AppendDim: "time", Consolidated: &c.consolidated})
			}
			clean, all, writes := copyStore(t, base), 0, 0
			if err := write(t.Context(), &opStore{s: clean, hook: func(op, _ string, done bool) error {
				all += b2i(!done)
				writes += b2i(!done && changes(op))
				return nil
			}}); err != nil {
				t.Fatal(err)
			}
			want := snapshot(t, clean)
			if got := describeSeries(clean, c.path); got != "11 steps" || !slices.Equal(names(t, clean, c.path), []string{"gust", "height", "t2m", "time", "wind"}) {
				t.Fatalf("v%d %q: appended: %s of %v", format, c.path, got, names(t, clean, c.path))
			}
			for _, k := range kinds {
				total := all
				if k.writes {
					total = writes
				}
				t.Run(fmt.Sprintf("v%d/%q/consolidated=%v/an operation %s", format, c.path, c.consolidated, k.name), func(t *testing.T) {
					t.Parallel()
					for n := range total {
						ctx, cancel := context.WithCancel(t.Context())
						s := copyStore(t, base)
						i, failed := 0, ""
						err := write(ctx, &opStore{s: s, hook: func(op, key string, done bool) error {
							if failed != "" && (k.lasts == forGood || k.lasts == always && strings.HasSuffix(failed, " "+key)) {
								return errInjected
							}
							if k.writes && !changes(op) || done != k.done {
								return nil
							}
							if i++; i != n+1 {
								return nil
							}
							failed = op + " " + key
							if k.cancel {
								cancel()
								return ctx.Err()
							}
							return errInjected
						}})
						cancel()
						if err == nil {
							// Not every failure matters: a listing only saves requests.
							if got := snapshot(t, s); !maps.Equal(got, want) {
								t.Errorf("%s: no error, but the store differs: %v", failed, changedKeys(want, got))
							}
							continue
						}
						if !k.cancel && !errors.Is(err, errInjected) || k.cancel && !errors.Is(err, context.Canceled) {
							t.Errorf("%s: got the error %v", failed, err)
						}
						switch got := describeSeries(s, c.path); {
						case got == "6 steps":
						case got == "11 steps" && k.lasts == forGood && strings.Contains(err.Error(), "unless the dataset has its new length"):
							continue
						case strings.Contains(got, "conflicting lengths") && k.lasts == forGood && !(c.consolidated && c.path == ""):
						default:
							t.Errorf("%s: after the error %q: %s", failed, err, got)
						}
						if err := write(t.Context(), s); err != nil {
							t.Errorf("%s: the append cannot be repeated: %v", failed, err)
							continue
						}
						if got := snapshot(t, s); !maps.Equal(got, want) {
							t.Errorf("%s: after the append was repeated (%s), the store differs: %v", failed, describeSeries(s, c.path), changedKeys(want, got))
						}
					}
				})
			}
		}
	}
}

// names returns the names of a dataset's variables.
func names(t *testing.T, s zarr.Store, path string) []string {
	t.Helper()
	ds, err := geo.Open(t.Context(), geo.StoreSource(s), path)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(ds.Variables))
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// While an append runs, readers find the old length and then the new one.
// Without consolidated metadata the lengths are apart while the documents
// of the arrays are replaced, one after another, but not while values are
// stored. No document is stored twice, or without a change.
func TestReadersDuringAppend(t *testing.T) {
	for _, format := range []int{2, 3} {
		for _, c := range []struct {
			path         string
			consolidated bool // the group is, and the root
			apart        int  // the changes after which the lengths are apart
		}{{"", true, 0}, {"", false, 2}, {"a", true, 0}} {
			t.Run(fmt.Sprintf("v%d/%q/consolidated=%v", format, c.path, c.consolidated), func(t *testing.T) {
				s := zarr.NewMemoryStore()
				if err := geo.Write(t.Context(), s, c.path, series(t, 0, 6), &geo.WriteOptions{ZarrFormat: format, Consolidated: &c.consolidated}); err != nil {
					t.Fatal(err)
				}
				if c.path != "" {
					if _, err := zarr.ConsolidateMetadata(t.Context(), s, c.path); err != nil {
						t.Fatal(err)
					}
				}
				var seen []string // what a reader finds after each change of the store
				docs := map[string]string{}
				watched := &opStore{s: s, hook: func(op, key string, done bool) error {
					if changes(op) && done {
						seen = append(seen, describeSeries(s, c.path))
					}
					if op == "Set" && isDocument(key) {
						doc, _, _ := s.Get(t.Context(), key, zarr.ByteRange{})
						if old, stored := docs[key]; stored && (!done || old == string(doc)) {
							t.Errorf("%s is stored again, or as it was", key)
						}
						docs[key] = string(doc)
					}
					return nil
				}}
				if err := geo.Write(t.Context(), watched, c.path, series(t, 6, 5), &geo.WriteOptions{AppendDim: "time", Consolidated: &c.consolidated}); err != nil {
					t.Fatal(err)
				}
				apart := 0
				for i, got := range seen {
					apart += b2i(strings.Contains(got, "conflicting lengths"))
					if last := i == len(seen)-1; last != (got == "11 steps") || !last && got != "6 steps" && c.apart == 0 {
						t.Errorf("after change %d of %d: %s", i+1, len(seen), got)
					}
				}
				if apart != c.apart {
					t.Errorf("the lengths are apart after %d changes, want %d", apart, c.apart)
				}
			})
		}
	}
}

// What a failed append has stored beyond the arrays' length does not show
// after an append of other values, not even where these are all missing and
// their chunk is not stored. The variables that an append overwrites in
// place come last: a failed upload leaves them alone.
func TestAppendAfterFailedUpload(t *testing.T) {
	for _, format := range []int{2, 3} {
		base := zarr.NewMemoryStore()
		if err := geo.Write(t.Context(), base, "", series(t, 0, 6), &geo.WriteOptions{ZarrFormat: format}); err != nil {
			t.Fatal(err)
		}
		opts := &geo.WriteOptions{AppendDim: "time"}
		s, uploads := copyStore(t, base), 0
		failing := &opStore{s: s, hook: func(op, key string, done bool) error {
			if op == "Set" && !isDocument(key) && !done {
				if uploads++; strings.HasPrefix(key, "wind/") {
					return errInjected
				}
			}
			return nil
		}}
		if err := geo.Write(t.Context(), failing, "", series(t, 6, 5), opts); !errors.Is(err, errInjected) || !strings.Contains(err.Error(), `variable "wind"`) {
			t.Fatalf("v%d: got %v, want the injected failure on variable \"wind\"", format, err)
		}
		if got := describeSeries(s, ""); got != "6 steps" || uploads < 5 {
			t.Errorf("v%d: after the failure and %d uploads: %s", format, uploads, got)
		}
		if got := fmt.Sprint(values(t, s, "", "height")); got != "[0 1]" {
			t.Errorf("v%d: after the failure height reads %s", format, got)
		}
		other := series(t, 7, 5)
		other.Variable("t2m").Data = chunked(t, "", []string{"time"}, []uint64{5}, slices.Repeat([]float64{math.NaN()}, 5)...).Data
		clean := copyStore(t, base)
		for _, s := range []*zarr.MemoryStore{s, clean} {
			if err := geo.Write(t.Context(), s, "", other, opts); err != nil {
				t.Fatalf("v%d: %v", format, err)
			}
		}
		if got, want := snapshot(t, s), snapshot(t, clean); !maps.Equal(got, want) {
			t.Errorf("v%d: the failed append shows in %v", format, changedKeys(want, got))
		}
	}
}

// A chunk that an append covers in part is read when it is written. If it
// is damaged, the arrays keep their length, those written before it too.
func TestAppendToDamagedChunk(t *testing.T) {
	type store interface {
		zarr.WritableStore
		zarr.ListableStore
	}
	for format, chunk := range map[int]string{2: "wind/1.0", 3: "wind/c/1/0"} {
		for _, s := range []store{zarr.NewMemoryStore(), zarr.NewLocalStore(t.TempDir())} {
			if err := geo.Write(t.Context(), s, "", series(t, 0, 6), &geo.WriteOptions{ZarrFormat: format}); err != nil {
				t.Fatal(err)
			}
			good, ok, _ := s.Get(t.Context(), chunk, zarr.ByteRange{})
			if !ok {
				t.Fatalf("v%d: no chunk %s", format, chunk)
			}
			before := snapshot(t, s)
			if err := s.Set(t.Context(), chunk, good[:len(good)-1]); err != nil {
				t.Fatal(err)
			}
			opts := &geo.WriteOptions{AppendDim: "time"}
			if err := geo.Write(t.Context(), s, "", series(t, 6, 5), opts); err == nil || !strings.Contains(err.Error(), `variable "wind"`) {
				t.Fatalf("v%d, %T: got %v, want an error about variable \"wind\"", format, s, err)
			}
			for key, doc := range snapshot(t, s) {
				if isDocument(key) && doc != before[key] {
					t.Errorf("v%d, %T: the failed append changed %s", format, s, key)
				}
			}
			if err := s.Set(t.Context(), chunk, good); err != nil {
				t.Fatal(err)
			}
			if got := describeSeries(s, ""); got != "6 steps" {
				t.Errorf("v%d, %T: with the chunk restored: %s", format, s, got)
			}
			if err := geo.Write(t.Context(), s, "", series(t, 6, 5), opts); err != nil {
				t.Fatal(err)
			}
			if got := describeSeries(s, ""); got != "11 steps" {
				t.Errorf("v%d, %T: appended: %s", format, s, got)
			}
		}
	}
}

// Arrays that are longer than others, or than consolidated metadata says,
// come from an append that was interrupted if they hold its values, or none
// where the program stopped before it had stored them. Otherwise another
// program has made them longer.
func TestAppendToLongerArrays(t *testing.T) {
	steps := func(start, n int) *geo.DatasetSpec {
		ds, counts, labels := series(t, start, n), make([]int32, n), make([]string, n)
		for i := range n {
			counts[i], labels[i] = int32(start+i), fmt.Sprint("step ", start+i)
		}
		for _, v := range []*geo.VariableSpec{ints(t, "count", "time", counts...), strs(t, "label", "time", labels...)} {
			v.Encoding = map[string]any{"chunks": []int{4}}
			ds.Variables = append(ds.Variables, v)
		}
		return ds
	}
	for _, format := range []int{2, 3} {
		array, summary, chunk := "/zarr.json", "zarr.json", "/c/2"
		if format == 2 {
			array, summary, chunk = "/.zarray", ".zmetadata", "/2"
		}
		base := zarr.NewMemoryStore()
		if err := geo.Write(t.Context(), base, "", steps(0, 6), &geo.WriteOptions{ZarrFormat: format}); err != nil {
			t.Fatal(err)
		}
		opts := &geo.WriteOptions{AppendDim: "time"}
		appended := copyStore(t, base)
		if err := geo.Write(t.Context(), appended, "", steps(6, 5), opts); err != nil {
			t.Fatal(err)
		}
		other := func(name string, v *geo.VariableSpec) *geo.DatasetSpec {
			ds := steps(6, 5)
			ds.Variable(name).Data = v.Data
			return ds
		}
		const refused = `dimension "time" has length 11 in `
		for _, c := range []struct {
			name    string
			old     []string // these keys are as they were before the append
			missing []string // these chunks were not stored
			ds      *geo.DatasetSpec
			want    string
		}{
			{"consolidated metadata is old, same steps", []string{summary}, nil, steps(6, 5), "11 steps"},
			{"consolidated metadata is old, next steps", []string{summary}, nil, steps(11, 3), "14 steps"},
			{"consolidated metadata is old, as many steps", []string{summary}, nil, steps(11, 5), "16 steps"},
			{"one array is short, same steps", []string{summary, "wind" + array}, nil, steps(6, 5), "11 steps"},
			{"values are missing, same steps", []string{summary, "wind" + array}, []string{"t2m" + chunk, "count" + chunk, "label" + chunk}, steps(6, 5), "11 steps"},
			{"one array is short, other steps", []string{summary, "wind" + array}, nil, steps(7, 5), refused},
			{"one array is short, fewer steps", []string{summary, "wind" + array}, nil, steps(6, 4), refused},
			{"one array is short, other counts", []string{summary, "wind" + array}, nil, other("count", ints(t, "", "time", 6, 7, 8, 9, 11)), refused + `"count"`},
			{"one array is short, other labels", []string{summary, "wind" + array}, nil, other("label", strs(t, "", "time", "step 6", "step 7", "", "step 9", "step 10")), refused + `"label"`},
		} {
			s := copyStore(t, appended)
			for _, key := range c.old {
				doc, _, _ := base.Get(t.Context(), key, zarr.ByteRange{})
				if now, _, _ := s.Get(t.Context(), key, zarr.ByteRange{}); doc == nil || bytes.Equal(doc, now) {
					t.Fatalf("v%d: the append has not changed %s", format, key)
				}
				if err := s.Set(t.Context(), key, doc); err != nil {
					t.Fatal(err)
				}
			}
			for _, key := range c.missing {
				if _, ok, _ := s.Get(t.Context(), key, zarr.ByteRange{}); !ok {
					t.Fatalf("v%d: no chunk %s", format, key)
				}
				if err := s.Delete(t.Context(), key); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshot(t, s)
			err := geo.Write(t.Context(), s, "", c.ds, opts)
			if !strings.HasSuffix(c.want, " steps") {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("v%d, %s: got %v, want %q", format, c.name, err, c.want)
				}
				if !maps.Equal(snapshot(t, s), before) {
					t.Errorf("v%d, %s: the store changed", format, c.name)
				}
				continue
			}
			if err != nil {
				t.Errorf("v%d, %s: %v", format, c.name, err)
				continue
			}
			if got := describeSeries(s, ""); got != c.want {
				t.Errorf("v%d, %s: %s, want %s", format, c.name, got, c.want)
			}
			if got, want := snapshot(t, s), snapshot(t, appended); c.want == "11 steps" && !maps.Equal(got, want) {
				t.Errorf("v%d, %s: the store differs: %v", format, c.name, changedKeys(want, got))
			}
		}
	}
}

// Steps without values that another program has appended, and that the
// consolidated metadata does not tell of, are kept: they need not come from
// an append that was interrupted.
func TestAppendAfterMissingSteps(t *testing.T) {
	for _, format := range []int{2, 3} {
		steps := func(start, n int) *geo.DatasetSpec {
			ds := series(t, start, n)
			ds.Variables = ds.Variables[2:3] // t2m
			return ds
		}
		s := zarr.NewMemoryStore()
		if err := geo.Write(t.Context(), s, "", steps(0, 6), &geo.WriteOptions{ZarrFormat: format}); err != nil {
			t.Fatal(err)
		}
		a, err := zarr.OpenArray(t.Context(), s, "t2m", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Resize(t.Context(), []uint64{8}); err != nil {
			t.Fatal(err)
		}
		if err := geo.Write(t.Context(), s, "", steps(8, 2), &geo.WriteOptions{AppendDim: "time"}); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(values(t, s, "", "t2m")); got != "[280 281 282 283 284 285 NaN NaN 288 289]" {
			t.Errorf("v%d: t2m reads %s", format, got)
		}
	}
}
