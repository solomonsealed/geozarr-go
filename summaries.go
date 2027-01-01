package geozarr

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"

	zarr "github.com/solomonsealed/zarr-go"
)

// Consolidated metadata summarizes a group's members in one document:
// "consolidated_metadata" in a Zarr v3 group's zarr.json, .zmetadata
// beside a Zarr v2 group. After a write, the summaries of the groups
// above the written group (and, in Zarr v2, the written group's own) still
// describe what was there before, and readers that trust them miss what
// was written. xarray leaves them so, unless it consolidates them. Write
// brings them up to date instead (refreshSummaries).

// summary is a group's consolidated metadata: the group's document and
// the members it summarizes, keyed by their paths relative to the group.
type summary struct {
	group   string // the group's path
	doc     Attrs  // zarr.json (Zarr v3) or .zmetadata (Zarr v2)
	members Attrs
}

// refreshSummaries updates the consolidated metadata of the groups that
// contain the written group, of its format: their entries for the
// written group and everything below it become what consolidating it
// now gives, and the other entries stay. consolidated says the write
// consolidates the store's root, which it does after this. A store that cannot list its keys cannot
// be consolidated, and its summaries are the only way readers find the
// members, so they are left as xarray leaves them.
func (w *writer) refreshSummaries(ctx context.Context, consolidated bool) error {
	if _, ok := w.store.(zarr.ListableStore); !ok {
		return nil
	}
	var found []*summary
	for _, g := range ancestors(w.path) {
		if g == "" && consolidated {
			continue
		}
		if w.format == 3 && g == w.path {
			continue // writeAttrs dropped it, as zarr-python does
		}
		s, err := w.readSummary(ctx, g)
		if err != nil {
			return err
		}
		if s != nil {
			found = append(found, s)
		}
	}
	if len(found) == 0 {
		return nil
	}
	sub, err := w.consolidateWritten(ctx)
	if err != nil {
		return err
	}
	for _, s := range found {
		rel := strings.TrimPrefix(strings.TrimPrefix(w.path, s.group), "/")
		if w.format == 3 {
			s.members = spliceV3(s.members, rel, sub)
		} else {
			s.members = spliceV2(s.members, rel, sub)
		}
		if err := w.writeSummary(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// ancestors returns the groups from the root down to p, p included.
func ancestors(p string) []string {
	out := []string{""}
	if p == "" {
		return out
	}
	parts := strings.Split(p, "/")
	for i := range parts {
		out = append(out, strings.Join(parts[:i+1], "/"))
	}
	return out
}

// readSummary returns the consolidated metadata of the group at g, or nil
// if it has none.
func (w *writer) readSummary(ctx context.Context, g string) (*summary, error) {
	key := joinKey(g, ".zmetadata")
	if w.format == 3 {
		key = joinKey(g, "zarr.json")
	}
	raw, ok, err := w.store.Get(ctx, key, zarr.ByteRange{})
	if err != nil || !ok {
		return nil, err
	}
	parsed, err := parseOrdered(raw)
	if err != nil {
		return nil, nil // not ours to repair
	}
	doc, _ := parsed.(Attrs)
	holder := doc
	if w.format == 3 {
		if nt, _ := doc.Get("node_type"); nt != "group" {
			return nil, nil
		}
		cm, _ := doc.Get("consolidated_metadata")
		holder, _ = cm.(Attrs)
	}
	m, _ := holder.Get("metadata")
	members, isObj := m.(Attrs)
	if !isObj {
		return nil, nil
	}
	return &summary{group: g, doc: doc, members: members}, nil
}

// writeSummary stores a summary's members back in its document.
func (w *writer) writeSummary(ctx context.Context, s *summary) error {
	if w.format == 3 {
		cm, _ := s.doc.Get("consolidated_metadata")
		c := cm.(Attrs).Clone()
		c.Set("metadata", s.members)
		s.doc.Set("consolidated_metadata", c)
		b, err := marshalPython(s.doc, 2)
		if err != nil {
			return err
		}
		return w.store.Set(ctx, joinKey(s.group, "zarr.json"), b)
	}
	s.doc.Set("metadata", s.members)
	b, err := marshalPython(s.doc, -1)
	if err != nil {
		return err
	}
	return w.store.Set(ctx, joinKey(s.group, ".zmetadata"), b)
}

// consolidateWritten returns the summary zarr-go would write for the
// written group, consolidating it in an overlay of the store. Its own
// entry comes first: the group's document as a member (Zarr v3), or its
// .zgroup and .zattrs (Zarr v2).
func (w *writer) consolidateWritten(ctx context.Context) (Attrs, error) {
	o := &overlay{ListableStore: w.store.(zarr.ListableStore), set: maps.Clone(w.stored)}
	if _, err := zarr.ConsolidateMetadata(ctx, o, w.path); err != nil {
		return nil, err
	}
	s, err := (&writer{store: o, format: w.format}).readSummary(ctx, w.path)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("geozarr: no consolidated metadata for %q", w.path)
	}
	if w.format == 2 {
		return s.members, nil
	}
	// The group as a member: its document with an empty summary, as
	// zarr-go writes groups below the one it consolidates.
	self := s.doc.Clone()
	self.Set("consolidated_metadata", emptySummary())
	return append(Attrs{{"", self}}, s.members...), nil
}

func emptySummary() Attrs {
	return Attrs{{"kind", "inline"}, {"must_understand", false}, {"metadata", Attrs{}}}
}

// spliceV3 replaces the entries for rel and below it in a Zarr v3
// summary with sub (keyed relative to rel, "" for rel itself), ordered as
// zarr-go orders them: by depth, then by name ignoring case.
func spliceV3(members Attrs, rel string, sub Attrs) Attrs {
	out := slices.DeleteFunc(members.Clone(), func(a Attr) bool {
		return a.Key == rel || strings.HasPrefix(a.Key, rel+"/")
	})
	for _, a := range sub {
		key := rel
		if a.Key != "" {
			key += "/" + a.Key
		}
		out = append(out, Attr{key, a.Value})
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, dj := strings.Count(out[i].Key, "/"), strings.Count(out[j].Key, "/")
		if di != dj {
			return di < dj
		}
		return strings.ToLower(out[i].Key) < strings.ToLower(out[j].Key)
	})
	return out
}

// spliceV2 replaces the entries for rel and below it in a Zarr v2
// summary (.zmetadata) with sub, the summary of rel itself, ordered as
// zarr-go orders them: the group's own .zgroup and .zattrs, then each
// member by depth and name ignoring case, its .zattrs before its .zarray
// or .zgroup.
func spliceV2(members Attrs, rel string, sub Attrs) Attrs {
	if rel == "" {
		return sub
	}
	out := slices.DeleteFunc(members.Clone(), func(a Attr) bool {
		return strings.HasPrefix(a.Key, rel+"/")
	})
	for _, a := range sub {
		v := a.Value
		if a.Key == ".zgroup" {
			// A group below the consolidated one.
			v = Attrs{{"zarr_format", 2}, {"consolidated_metadata", Attrs{{"metadata", Attrs{}}, {"must_understand", false}, {"kind", "inline"}}}}
		}
		out = append(out, Attr{rel + "/" + a.Key, v})
	}
	node := func(k string) (string, string) {
		if !strings.Contains(k, "/") {
			return "", k
		}
		return path.Dir(k), path.Base(k)
	}
	rank := func(doc string) int {
		switch doc {
		case ".zattrs":
			return 1
		case ".zarray", ".zgroup":
			return 2
		}
		return 3
	}
	sort.SliceStable(out, func(i, j int) bool {
		ni, fi := node(out[i].Key)
		nj, fj := node(out[j].Key)
		switch {
		case ni == "" || nj == "":
			if ni != nj {
				return ni == ""
			}
			return false // the root's .zgroup and .zattrs keep their order
		case ni != nj:
			di, dj := strings.Count(ni, "/"), strings.Count(nj, "/")
			if di != dj {
				return di < dj
			}
			return strings.ToLower(ni) < strings.ToLower(nj)
		}
		return rank(fi) < rank(fj)
	})
	return out
}

// knowing returns the writer's store, but with the documents of the arrays
// that the write has created at hand, so that consolidating does not read
// them back.
func (w *writer) knowing() zarr.WritableStore {
	if list, ok := w.store.(zarr.ListableStore); ok {
		return knowingStore{w.store, list, w.stored}
	}
	return w.store
}

type knowingStore struct {
	zarr.WritableStore
	list zarr.ListableStore
	docs map[string][]byte
}

func (s knowingStore) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	if doc, ok := s.docs[key]; ok {
		return byteRange(doc, r), true, nil
	}
	return s.WritableStore.Get(ctx, key, r)
}

func (s knowingStore) List(ctx context.Context, prefix string) ([]string, error) {
	return s.list.List(ctx, prefix)
}

func (s knowingStore) ListDir(ctx context.Context, prefix string) ([]string, error) {
	return s.list.ListDir(ctx, prefix)
}

// overlay reads a store and keeps what is written to it in memory.
type overlay struct {
	zarr.ListableStore
	set map[string][]byte
}

func (o *overlay) Get(ctx context.Context, key string, r zarr.ByteRange) ([]byte, bool, error) {
	b, ok := o.set[key]
	if !ok {
		return o.ListableStore.Get(ctx, key, r)
	}
	return byteRange(b, r), true, nil
}

// byteRange returns the bytes of b in r.
func byteRange(b []byte, r zarr.ByteRange) []byte {
	if r.IsFull() {
		return b
	}
	start := r.Offset
	if start < 0 {
		start = max(int64(len(b))+start, 0)
	}
	start = min(start, int64(len(b)))
	end := int64(len(b))
	if r.Length > 0 {
		end = min(start+r.Length, end)
	}
	return b[start:end]
}

func (o *overlay) Set(_ context.Context, key string, value []byte) error {
	o.set[key] = slices.Clone(value)
	return nil
}

func (o *overlay) Delete(context.Context, string) error {
	return fmt.Errorf("geozarr: the overlay does not delete")
}
