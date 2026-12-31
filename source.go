package geozarr

import (
	"context"
	"path"
	"sort"
	"strings"
	"sync"

	zarr "github.com/solomonsealed/zarr-go"
)

// A Source reads the nodes of a Zarr hierarchy: a zarr-go store
// (StoreSource), or anything else that opens zarr-go arrays, such as an
// Icechunk session (package icechunksrc).
type Source interface {
	// Group describes the group at path ("" for the root).
	Group(ctx context.Context, path string) (*GroupInfo, error)
	// OpenArray opens the array at path.
	OpenArray(ctx context.Context, path string) (*zarr.Array, error)
}

// GroupInfo describes a group.
type GroupInfo struct {
	// ZarrFormat is 2 or 3.
	ZarrFormat int
	// Attributes are the group's attributes.
	Attributes map[string]any
	// Arrays and Groups name the group's members, sorted.
	Arrays, Groups []string
}

// StoreSource reads a hierarchy from a zarr-go store. Groups with
// consolidated metadata are read from it. The source keeps the attributes and
// the consolidated metadata of the groups it has opened: to see what is
// changed in them later, use a new source.
func StoreSource(store zarr.Store) Source {
	return &storeSource{store: store, groups: map[string]*zarr.Group{}}
}

type storeSource struct {
	store  zarr.Store
	mu     sync.Mutex
	groups map[string]*zarr.Group
}

func (s *storeSource) group(ctx context.Context, p string) (*zarr.Group, error) {
	s.mu.Lock()
	g, ok := s.groups[p]
	s.mu.Unlock()
	if ok {
		return g, nil
	}
	g, err := zarr.OpenGroup(ctx, s.store, p, nil)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.groups[p] = g
	s.mu.Unlock()
	return g, nil
}

func (s *storeSource) Group(ctx context.Context, p string) (*GroupInfo, error) {
	l, err := s.list(ctx, p)
	if err != nil {
		return nil, err
	}
	return l.GroupInfo, nil
}

// A listing is what a source tells about a group. A storeSource opens the
// arrays of a group to list them, so it has them too, by name.
type listing struct {
	*GroupInfo
	group  *zarr.Group
	arrays map[string]*zarr.Array
}

// listGroup lists the group of src at p.
func listGroup(ctx context.Context, src Source, p string) (*listing, error) {
	if s, ok := src.(*storeSource); ok {
		return s.list(ctx, p)
	}
	info, err := src.Group(ctx, p)
	if err != nil {
		return nil, err
	}
	return &listing{GroupInfo: info}, nil
}

func (s *storeSource) list(ctx context.Context, p string) (*listing, error) {
	g, err := s.group(ctx, p)
	if err != nil {
		return nil, err
	}
	return list(ctx, g)
}

// list lists the members of g.
func list(ctx context.Context, g *zarr.Group) (*listing, error) {
	members, err := g.Members(ctx)
	if err != nil {
		return nil, err
	}
	l := &listing{&GroupInfo{ZarrFormat: g.ZarrFormat(), Attributes: g.Attributes()}, g, map[string]*zarr.Array{}}
	for _, m := range members {
		name := path.Base(m.Path())
		switch m := m.(type) {
		case *zarr.Array:
			l.Arrays = append(l.Arrays, name)
			l.arrays[name] = m
		case *zarr.Group:
			l.Groups = append(l.Groups, name)
		}
	}
	sort.Strings(l.Arrays)
	sort.Strings(l.Groups)
	return l, nil
}

func (s *storeSource) OpenArray(ctx context.Context, p string) (*zarr.Array, error) {
	parent, name := splitPath(p)
	g, err := s.group(ctx, parent)
	if err != nil {
		return zarr.OpenArray(ctx, s.store, p, nil)
	}
	return g.OpenArray(ctx, name)
}

// splitPath splits a node path into its parent group and its name.
func splitPath(p string) (string, string) {
	p = strings.Trim(p, "/")
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "", p
	}
	return p[:i], p[i+1:]
}

// joinPath joins a group path and a relative path.
func joinPath(group, rel string) string {
	group, rel = strings.Trim(group, "/"), strings.Trim(rel, "/")
	switch {
	case group == "":
		return rel
	case rel == "" || rel == ".":
		return group
	}
	return path.Clean(group + "/" + rel)
}
