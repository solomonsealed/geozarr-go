package icechunksrc

import (
	"context"
	"fmt"

	geozarr "github.com/solomonsealed/geozarr-go"
	icechunk "github.com/solomonsealed/icechunk-go"
	"github.com/solomonsealed/icechunk-go/icezarr"
)

// Store returns the session as a zarr-go store.
//
// Deprecated: use icezarr.NewStore from icechunk-go, which this returns.
// It has upstream's key layout and its delete_dir, which zarr-go calls when
// overwriting, and lists keys by any prefix, chunk prefixes included.
func Store(s *icechunk.Session) *icezarr.Store {
	return icezarr.NewStore(s)
}

// Write writes a dataset to the group at path ("" for the root) of a
// writable session, as geozarr.Write does with the options icechunk's
// to_icechunk uses: Zarr v3, without consolidated metadata (Icechunk does
// not keep it). Commit the session to record the changes.
func Write(ctx context.Context, s *icechunk.Session, path string, ds *geozarr.DatasetSpec, opts *geozarr.WriteOptions) error {
	o, err := icechunkOptions(opts)
	if err != nil {
		return err
	}
	return geozarr.Write(ctx, icezarr.NewStore(s), path, ds, o)
}

// WritePyramid writes a multiscales pyramid to the group at path of a
// writable session, as Pyramid.Write does, with each group written as
// to_icechunk writes it.
func WritePyramid(ctx context.Context, s *icechunk.Session, path string, p *geozarr.Pyramid, opts *geozarr.WriteOptions) error {
	o, err := icechunkOptions(opts)
	if err != nil {
		return err
	}
	return p.Write(ctx, icezarr.NewStore(s), path, o)
}

func icechunkOptions(opts *geozarr.WriteOptions) (*geozarr.WriteOptions, error) {
	var o geozarr.WriteOptions
	if opts != nil {
		o = *opts
	}
	switch {
	case o.ZarrFormat != 0 && o.ZarrFormat != 3:
		return nil, fmt.Errorf("icechunksrc: Icechunk stores Zarr v3, not v%d", o.ZarrFormat)
	case o.Consolidated != nil && *o.Consolidated:
		return nil, fmt.Errorf("icechunksrc: Icechunk does not keep consolidated metadata")
	}
	no := false
	o.ZarrFormat, o.Consolidated = 3, &no
	return &o, nil
}
