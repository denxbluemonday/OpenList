package cryptfiles

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/go-resty/resty/v2"
)

// Other implements driver.Other. Proxy nodes call it (via the OpenList admin
// API) to fetch a file's chunk layout and the presigned URL/nonce/AAD of the
// requested chunks, so the node can download and decrypt them itself.
func (d *CryptFiles) Other(ctx context.Context, args model.OtherArgs) (interface{}, error) {
	switch args.Method {
	case MethodCryptfilesChunks:
		return d.cryptfilesChunks(ctx, args.Data)
	default:
		return nil, errs.NotSupport
	}
}

// cryptfilesChunks resolves the chunk layout of a file and (when indices are
// given) the per-chunk download metadata for those chunks.
func (d *CryptFiles) cryptfilesChunks(ctx context.Context, data any) (*cryptfilesChunksResponse, error) {
	fileID := readStringArg(data, "fid")
	if fileID == "" {
		return nil, fmt.Errorf("cryptfiles: fid is required")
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

	resp := &cryptfilesChunksResponse{
		FileID:     fileID,
		ChunkSize:  head.Data.ChunkSize,
		ChunkCount: head.Data.ChunkCount,
		FileSize:   head.Data.FileSize,
	}

	indices := readIntSliceArg(data, "indices")
	if len(indices) == 0 {
		return resp, nil
	}

	sort.Ints(indices)
	chunks := make([]cryptfilesChunkInfo, 0, len(indices))
	for _, idx := range indices {
		if idx < 0 || int64(idx) >= head.Data.ChunkCount {
			continue
		}
		hdr, err := d.chunkHeaders(ctx, fileID, int64(idx))
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, cryptfilesChunkInfo{
			Index: idx,
			URL:   hdr.URL,
			Nonce: base64.RawURLEncoding.EncodeToString(hdr.Nonce),
			AAD:   base64.RawURLEncoding.EncodeToString(hdr.AAD),
		})
	}
	resp.Chunks = chunks
	return resp, nil
}

// readStringArg reads a string field from the driver.Other data payload.
func readStringArg(data any, key string) string {
	switch m := data.(type) {
	case map[string]any:
		if v, ok := m[key].(string); ok {
			return strings.TrimSpace(v)
		}
	case map[string]string:
		return strings.TrimSpace(m[key])
	}
	return ""
}

// readIntSliceArg reads an int slice field from the driver.Other data payload.
func readIntSliceArg(data any, key string) []int {
	m, ok := data.(map[string]any)
	if !ok {
		return nil
	}
	switch v := m[key].(type) {
	case []int:
		return v
	case []any:
		out := make([]int, 0, len(v))
		for _, item := range v {
			switch n := item.(type) {
			case int:
				out = append(out, n)
			case float64:
				out = append(out, int(n))
			case json.Number:
				if i, err := n.Int64(); err == nil {
					out = append(out, int(i))
				}
			}
		}
		return out
	}
	return nil
}
