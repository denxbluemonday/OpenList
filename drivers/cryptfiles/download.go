package cryptfiles

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/go-resty/resty/v2"
)

// isTransient reports whether err is worth retrying. Context cancellation is
// NOT transient: it happens when the client aborts or seeks a range, and
// retrying would just spam logs and delay the disconnect.
func isTransient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var he *httpStatusError
	if errors.As(err, &he) {
		return he.status == http.StatusTooManyRequests || he.status >= 500
	}
	// Network-level errors (dial/read timeouts, reset) are transient.
	return true
}

// retry runs fn up to attempts times, but only for transient errors and only
// while ctx is still alive. It never retries a canceled context.
func (d *CryptFiles) retry(ctx context.Context, attempts int, fn func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err = fn(); err == nil {
			return nil
		}
		if !isTransient(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(i+1) * time.Second):
		}
	}
	return err
}

// Link returns an in-process range reader: cryptfiles only serves ciphertext,
// so OpenList fetches each chunk and decrypts it locally.
func (d *CryptFiles) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil || file.IsDir() {
		return nil, fmt.Errorf("cryptfiles: not a file")
	}
	fileID := strings.TrimSpace(file.GetID())
	if fileID == "" {
		return nil, fmt.Errorf("cryptfiles: missing file id")
	}
	meta, err := d.getFragment(ctx, fileID)
	if err != nil {
		return nil, err
	}
	dek, err := decodeB64(meta.DEK)
	if err != nil {
		return nil, fmt.Errorf("cryptfiles: bad DEK for %s: %w", fileID, err)
	}
	if len(dek) != dekSize {
		return nil, fmt.Errorf("cryptfiles: unexpected DEK length %d", len(dek))
	}

	// Egress Node mode: hand the stream to a proxy node that fetches and
	// decrypts the chunks itself. Only the file id and DEK travel in the URL.
	if d.routerConfigured() {
		size := meta.Size
		if size <= 0 {
			var head downloadHeadResp
			if _, err := d.request(ctx, http.MethodGet, "/sync/files/"+fileID+"/download/head", func(r *resty.Request) {
				r.SetResult(&head)
			}); err != nil {
				return nil, err
			}
			if !head.Success {
				return nil, fmt.Errorf("cryptfiles: download/head failed: %s", strings.TrimSpace(head.Message))
			}
			size = head.Data.FileSize
		}
		var expire int64
		if d.TokenTTL > 0 {
			expire = time.Now().Add(time.Duration(d.TokenTTL) * time.Second).Unix()
		}
		signedURL := buildSignedURL(d.RouterURL, d.providerTag(), fileID, hex.EncodeToString(dek), size, file.GetName(), expire, d.HMACSecret)
		return &model.Link{URL: signedURL}, nil
	}

	var head downloadHeadResp
	if _, err := d.request(ctx, http.MethodGet, "/sync/files/"+fileID+"/download/head", func(r *resty.Request) {
		r.SetResult(&head)
	}); err != nil {
		return nil, err
	}
	if !head.Success {
		return nil, fmt.Errorf("cryptfiles: download/head failed: %s", strings.TrimSpace(head.Message))
	}
	if head.Data.ChunkSize <= 0 || head.Data.ChunkCount <= 0 {
		return nil, fmt.Errorf("cryptfiles: invalid chunk layout for %s", fileID)
	}

	fileSize := head.Data.FileSize
	chunkSize := head.Data.ChunkSize
	chunkCount := head.Data.ChunkCount
	return &model.Link{
		ContentLength: fileSize,
		RangeReader: stream.RateLimitRangeReaderFunc(func(ctx context.Context, rng http_range.Range) (io.ReadCloser, error) {
			return d.openRange(ctx, fileID, dek, chunkSize, chunkCount, fileSize, rng)
		}),
	}, nil
}

func (d *CryptFiles) openRange(ctx context.Context, fileID string, dek []byte, chunkSize, chunkCount, fileSize int64, rng http_range.Range) (io.ReadCloser, error) {
	start := rng.Start
	if start < 0 {
		start = 0
	}
	length := rng.Length
	if length < 0 || start+length > fileSize {
		length = fileSize - start
	}
	if start >= fileSize || length <= 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	firstChunk := start / chunkSize
	lastChunk := (start + length - 1) / chunkSize
	if lastChunk >= chunkCount {
		lastChunk = chunkCount - 1
	}
	return &chunkReader{
		ctx:        ctx,
		d:          d,
		fileID:     fileID,
		dek:        dek,
		chunkSize:  chunkSize,
		firstChunk: firstChunk,
		lastChunk:  lastChunk,
		start:      start,
		end:        start + length,
		pos:        firstChunk,
	}, nil
}

// chunkReader decrypts and yields the requested range one chunk at a time, so
// memory stays bounded by a single chunk.
type chunkReader struct {
	ctx        context.Context
	d          *CryptFiles
	fileID     string
	dek        []byte
	chunkSize  int64
	firstChunk int64
	lastChunk  int64
	pos        int64
	start      int64
	end        int64
	buf        []byte
}

func (r *chunkReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.pos > r.lastChunk {
			return 0, io.EOF
		}
		plain, err := r.d.readChunk(r.ctx, r.fileID, r.dek, r.pos, r.chunkSize)
		if err != nil {
			return 0, err
		}
		chunkStart := r.pos * r.chunkSize
		lo := int64(0)
		if r.start > chunkStart {
			lo = r.start - chunkStart
		}
		hi := int64(len(plain))
		if r.end-chunkStart < hi {
			hi = r.end - chunkStart
		}
		if hi < lo {
			hi = lo
		}
		r.buf = plain[lo:hi]
		r.pos++
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

func (r *chunkReader) Close() error { return nil }

// readChunk downloads and decrypts a single chunk.
func (d *CryptFiles) readChunk(ctx context.Context, fileID string, dek []byte, index, chunkSize int64) ([]byte, error) {
	var hdr chunkHeaders
	if err := d.retry(ctx, 3, func() error {
		var err error
		hdr, err = d.chunkHeaders(ctx, fileID, index)
		return err
	}); err != nil {
		return nil, err
	}
	var ciphertext []byte
	if err := d.retry(ctx, 3, func() error {
		var err error
		ciphertext, err = d.fetchSigned(ctx, hdr.URL)
		return err
	}); err != nil {
		return nil, err
	}
	key, err := chunkKey(dek, uint64(index))
	if err != nil {
		return nil, err
	}
	plain, err := xchachaDecrypt(ciphertext, hdr.Nonce, key, hdr.AAD)
	if err != nil {
		return nil, fmt.Errorf("cryptfiles: chunk %d: %w", index, err)
	}
	return plain, nil
}

// chunkHeaders resolves the presigned URL, nonce and AAD of one chunk.
func (d *CryptFiles) chunkHeaders(ctx context.Context, fileID string, index int64) (chunkHeaders, error) {
	var hdr chunkHeaders
	res, err := d.request(ctx, http.MethodGet, fmt.Sprintf("/sync/files/%s/download/chunks/%d", fileID, index), nil)
	if err != nil {
		return hdr, err
	}
	url := strings.TrimSpace(res.Header().Get("x-presigned-url"))
	if url == "" {
		return hdr, fmt.Errorf("cryptfiles: chunk %d returned no presigned url", index)
	}
	nonce, err := decodeB64(res.Header().Get("x-chunk-nonce"))
	if err != nil {
		return hdr, fmt.Errorf("cryptfiles: bad chunk nonce: %w", err)
	}
	aad, err := decodeB64(res.Header().Get("x-chunk-aad"))
	if err != nil {
		return hdr, fmt.Errorf("cryptfiles: bad chunk aad: %w", err)
	}
	hdr.URL = url
	hdr.Nonce = nonce
	hdr.AAD = aad
	return hdr, nil
}

// fetchSigned downloads the ciphertext chunk from the presigned S3 URL.
func (d *CryptFiles) fetchSigned(ctx context.Context, url string) ([]byte, error) {
	res, err := d.ensureClient().R().
		SetContext(ctx).
		SetHeader("User-Agent", d.userAgent()).
		Get(url)
	if err != nil {
		return nil, err
	}
	if res.IsError() {
		return nil, &httpStatusError{
			status: res.StatusCode(),
			msg:    fmt.Sprintf("cryptfiles: fetch signed chunk -> HTTP %d", res.StatusCode()),
		}
	}
	return res.Body(), nil
}
