package mega_v2

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/rclone/rclone/lib/readers"
	"github.com/t3rm1n4l/go-mega"
)

// nativeRangeReader serves a file by fetching and decrypting (AES-128-CTR + MAC
// check) the MEGA chunks inside OpenList.
//
// Each RangeRead creates its own mega.Download because a Download accumulates
// the MAC state of the chunks it fetched and is not reusable across ranges.
func (d *MegaV2) nativeRangeReader(node *mega.Node, size int64) stream.RateLimitRangeReaderFunc {
	return stream.RateLimitRangeReaderFunc(func(ctx context.Context, httpRange http_range.Range) (io.ReadCloser, error) {
		length := httpRange.Length
		if length < 0 || httpRange.Start+length > size {
			length = size - httpRange.Start
		}

		d.mu.RLock()
		client := d.client
		d.mu.RUnlock()
		if client == nil {
			return nil, fmt.Errorf("mega client is not initialized")
		}

		var down *mega.Download
		err := utils.Retry(3, time.Second, func() (err error) {
			down, err = client.NewDownload(node)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("open mega download failed: %w", err)
		}

		oo := &openObject{
			ctx:  ctx,
			d:    down,
			skip: httpRange.Start,
		}
		return readers.NewLimitedReadCloser(oo, length), nil
	})
}

// openObject reads a mega.Download chunk by chunk, skipping the chunks that are
// fully covered by the requested range offset.
type openObject struct {
	ctx    context.Context
	mu     sync.Mutex
	d      *mega.Download
	id     int
	skip   int64
	chunk  []byte
	closed bool
}

// getChunk downloads the next chunk.
func (oo *openObject) getChunk() (err error) {
	if oo.id >= oo.d.Chunks() {
		return io.EOF
	}
	var chunk []byte
	err = utils.Retry(3, time.Second, func() (err error) {
		chunk, err = oo.d.DownloadChunk(oo.id)
		return err
	})
	if err != nil {
		return err
	}
	oo.id++
	oo.chunk = chunk
	return nil
}

// Read reads up to len(p) bytes into p.
func (oo *openObject) Read(p []byte) (n int, err error) {
	oo.mu.Lock()
	defer oo.mu.Unlock()
	if oo.closed {
		return 0, fmt.Errorf("read on closed file")
	}
	// Skip the requested offset, whole chunks at a time.
	for oo.skip > 0 {
		_, size, err := oo.d.ChunkLocation(oo.id)
		if err != nil {
			return 0, err
		}
		if oo.skip < int64(size) {
			break
		}
		oo.id++
		oo.skip -= int64(size)
	}
	if len(oo.chunk) == 0 {
		if err = oo.getChunk(); err != nil {
			return 0, err
		}
		if oo.skip > 0 {
			oo.chunk = oo.chunk[oo.skip:]
			oo.skip = 0
		}
	}
	n = copy(p, oo.chunk)
	oo.chunk = oo.chunk[n:]
	return n, nil
}

// Close verifies the accumulated chunk MACs. It returns nil when not every
// chunk was downloaded (e.g. a ranged request).
func (oo *openObject) Close() error {
	oo.mu.Lock()
	defer oo.mu.Unlock()
	if oo.closed {
		return nil
	}
	if err := utils.Retry(3, 500*time.Millisecond, func() error {
		return oo.d.Finish()
	}); err != nil {
		return fmt.Errorf("failed to finish mega download: %w", err)
	}
	oo.closed = true
	return nil
}
