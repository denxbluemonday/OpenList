package mega_v2

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/rclone/rclone/lib/readers"
	"github.com/t3rm1n4l/go-mega"
)

// nativeRangeReader serves a file without the Egress Node: the
// MEGA chunks are fetched and decrypted (AES-128-CTR + MAC check) inside
// OpenList. It is used when router_url or hmac_secret is not configured.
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

// publicRangeReader serves a public-link file without the Egress Node: the CDN
// URL is requested anonymously through the MEGA API and the ciphertext is
// decrypted AES-CTR chunk by chunk inside OpenList. It is used when router_url
// or hmac_secret is not configured.
func (d *MegaV2) publicRangeReader(node *publicNode) stream.RateLimitRangeReaderFunc {
	return stream.RateLimitRangeReaderFunc(func(ctx context.Context, httpRange http_range.Range) (io.ReadCloser, error) {
		if node == nil {
			return nil, fmt.Errorf("mega: node publik nil")
		}
		size := node.size
		if httpRange.Start < 0 || httpRange.Start > size {
			return nil, fmt.Errorf("mega: range di luar ukuran file")
		}
		length := httpRange.Length
		if length < 0 || httpRange.Start+length > size {
			length = size - httpRange.Start
		}
		return &publicObject{
			ctx:   ctx,
			d:     d,
			node:  node,
			pos:   httpRange.Start,
			end:   httpRange.Start + length - 1,
			chunk: publicChunkSize,
		}, nil
	})
}

// publicObject reads decrypted bytes of a public-link file from the MEGA CDN.
type publicObject struct {
	ctx    context.Context
	d      *MegaV2
	node   *publicNode
	pos    int64
	end    int64
	chunk  int64
	buf    []byte
	closed bool
}

// Read returns decrypted bytes until the requested range is exhausted.
func (o *publicObject) Read(p []byte) (int, error) {
	if o.closed {
		return 0, fmt.Errorf("mega: baca pada file tertutup")
	}
	if len(o.buf) == 0 {
		if o.pos > o.end {
			return 0, io.EOF
		}
		if err := o.fill(); err != nil {
			return 0, err
		}
		if len(o.buf) == 0 {
			return 0, io.EOF
		}
	}
	n := copy(p, o.buf)
	o.buf = o.buf[n:]
	return n, nil
}

// fill pulls and decrypts the next ciphertext chunk.
func (o *publicObject) fill() error {
	remaining := o.end - o.pos + 1
	size := o.chunk
	if size <= 0 {
		size = publicChunkSize
	}
	if size > remaining {
		size = remaining
	}
	data, err := o.fetchChunk(o.pos, o.pos+size-1)
	if err != nil {
		return err
	}
	if int64(len(data)) > remaining {
		data = data[:remaining]
	}
	o.buf = data
	o.pos += int64(len(data))
	return nil
}

// fetchChunk requests one byte range from the CDN and decrypts it. A rejected
// CDN URL (403/404/410) is refreshed once through the MEGA API.
func (o *publicObject) fetchChunk(start, end int64) ([]byte, error) {
	client := o.d.public
	if client == nil {
		return nil, fmt.Errorf("mega: klien publik tidak tersedia")
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		cdnURL, err := client.downloadURL(o.ctx, o.node.hash)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(o.ctx, http.MethodGet, cdnURL, nil)
		if err != nil {
			return nil, fmt.Errorf("mega: buat request CDN: %w", err)
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		resp, err := client.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("mega: CDN tidak dapat dihubungi: %w", err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("mega: gagal membaca CDN: %w", readErr)
		}
		switch {
		case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			client.evictDownloadURL(o.node.hash)
			lastErr = fmt.Errorf("mega: CDN menolak URL (HTTP %d)", resp.StatusCode)
			continue
		case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent:
			return nil, fmt.Errorf("mega: CDN HTTP %d", resp.StatusCode)
		}
		return megaDecryptCTR(o.node.key, o.node.iv, start, body)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("mega: CDN gagal")
	}
	return nil, lastErr
}

// Close marks the reader closed.
func (o *publicObject) Close() error {
	o.closed = true
	return nil
}
