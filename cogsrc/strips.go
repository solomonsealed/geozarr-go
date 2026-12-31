package cogsrc

import (
	"context"
	"encoding/binary"
	"slices"
	"sync/atomic"

	zarr "github.com/solomonsealed/zarr-go"
)

// A strip can be a single row (GDAL makes them of about 8 KiB), too little
// for a request of its own. So band_data of an image in strips is a sharded
// array: a strip is a chunk, and a shard has as many as hold shardBytes of
// pixels. zarr-go then asks for all the chunks that a read touches in a shard
// at once, and geotiff-go fetches strips that lie next to each other in the
// file in one request.
const shardBytes = 1 << 20

// stripSource reads the shards of an image in strips. The bytes of a shard
// are its chunks in order, then the index, which is the same for all shards.
type stripSource struct {
	*tileSource
	n     int // chunks in a shard
	index []byte
	// last has the last read of each of a few shards: rows can be read one
	// after another in several bands, or by several goroutines.
	last [8]atomic.Pointer[stripRead]
}

// stripRead is what a read of a shard leaves for the next one: some chunks,
// from the chunk "from" on. start is where the first of the reads began that
// led to it, each going on where the one before ended.
type stripRead struct {
	shard       []uint64
	start, from int
	chunks      []byte
}

// sharded returns the source of spec, the array of the image's pixels, and
// puts the chunks of an image in small strips into shards.
func (s *tileSource) sharded(spec *zarr.ArraySpec) zarr.ChunkSource {
	// Divided one by one, because a file can claim strips so large that
	// their size overflows.
	n := min(shardBytes/s.tw/s.th/s.elem/s.chunkBands(), (s.h-1)/s.th+1)
	if s.img.Tiled() || n < 2 {
		return s
	}
	spec.ShardShape = slices.Clone(spec.ChunkShape)
	spec.ShardShape[len(spec.ShardShape)-2] *= uint64(n)
	spec.IndexCodecs = []zarr.CodecSpec{zarr.BytesLE()}
	src := &stripSource{tileSource: s, n: n}
	for i := range n {
		src.index = binary.LittleEndian.AppendUint64(src.index, uint64(i*s.chunkBytes()))
		src.index = binary.LittleEndian.AppendUint64(src.index, uint64(s.chunkBytes()))
	}
	return src
}

func (s *stripSource) GetChunk(ctx context.Context, shard []uint64, r zarr.ByteRange) ([]byte, bool, error) {
	size := s.chunkBytes()
	chunks := s.n * size
	total := chunks + len(s.index)
	from, to := int(r.Offset), total
	if from < 0 {
		from += total
	} else if r.Length > 0 {
		to = from + int(r.Length)
	}
	if from < 0 || from >= to || to > total {
		return nil, false, &zarr.RangeError{Range: r, Size: int64(total)}
	}
	if from >= chunks {
		return s.index[from-chunks : to-chunks], true, nil
	}
	first, end := from/size, (min(to, chunks)-1)/size+1
	data, err := s.read(ctx, shard, first, end)
	if err != nil {
		return nil, false, err
	}
	if to > chunks {
		data = append(slices.Clip(data), s.index...)
	}
	return data[from-first*size : to-first*size], true, nil
}

// read returns the chunks first to end-1 of a shard. If it goes on where the
// last read of the shard ended, rows are being read one after another. It then
// reads ahead, up to four times as many chunks as those reads asked for.
func (s *stripSource) read(ctx context.Context, shard []uint64, first, end int) ([]byte, error) {
	size, y := s.chunkBytes(), len(shard)-2
	readTo := func(end int) ([]byte, error) {
		at := slices.Clone(shard)
		at[y] = at[y]*uint64(s.n) + uint64(first)
		return s.chunks(ctx, at, end-first)
	}
	slot := &s.last[(shard[0]+shard[y])%uint64(len(s.last))]
	if last := slot.Load(); last != nil && slices.Equal(last.shard, shard) && first >= last.from {
		have := last.from + len(last.chunks)/size
		if end <= have {
			return last.chunks[(first-last.from)*size : (end-last.from)*size], nil
		}
		if first <= have {
			// A strip that nobody asked for can be damaged. Then this read
			// goes no further than it has to.
			if data, err := readTo(min(end+4*(first-last.start), s.n)); err == nil {
				slot.Store(&stripRead{last.shard, last.start, first, data})
				return data[:(end-first)*size], nil
			}
		}
	}
	data, err := readTo(end)
	if err != nil {
		return nil, err
	}
	// The next row can be in the last strip of this read.
	slot.Store(&stripRead{slices.Clone(shard), first, end - 1, slices.Clone(data[len(data)-size:])})
	return data, nil
}
