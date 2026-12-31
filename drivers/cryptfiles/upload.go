package cryptfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
)

const (
	minChunkSize = 4 << 20  // < 256 MiB
	midChunkSize = 8 << 20  // >= 256 MiB
	maxChunkSize = 16 << 20 // >= 1 GiB

	// chunkCountLimit mirrors the API maximum (300000 chunks per upload).
	chunkCountLimit = 300000

	// aadVersion is the fixed suffix of the per-chunk AAD.
	aadVersion = "v1"

	uploadStatusTimeout      = 3 * time.Minute
	uploadStatusPollInterval = 1500 * time.Millisecond
)

// chooseChunkSize mirrors cryptfiles.cloud chunk sizing: 4 MiB by default,
// 8 MiB from 256 MiB and 16 MiB from 1 GiB of plaintext.
func chooseChunkSize(size int64) int64 {
	switch {
	case size >= 1<<30:
		return maxChunkSize
	case size >= 256<<20:
		return midChunkSize
	default:
		return minChunkSize
	}
}

// chunkCount returns how many chunks of chunkSize are needed for size bytes.
func chunkCount(size, chunkSize int64) int64 {
	if chunkSize <= 0 {
		return 0
	}
	return (size + chunkSize - 1) / chunkSize
}

// chunkAAD is the additional authenticated data of one chunk:
// "{fileId}:{chunkIndex}:v1" (the same value the download headers carry back).
func chunkAAD(fileID string, index int64) []byte {
	return []byte(fmt.Sprintf("%s:%d:%s", fileID, index, aadVersion))
}

// streamMime resolves the mime type to store in the key fragment.
func streamMime(file model.FileStreamer, name string) string {
	if m := strings.TrimSpace(file.GetMimetype()); m != "" {
		return m
	}
	if m := utils.GetMimeType(name); m != "" {
		return m
	}
	return "application/octet-stream"
}

// Put uploads a file with client-side encryption:
// reserve -> upload each chunk -> wait until available -> store the key fragment.
// The file name and keys never leave the client.
func (d *CryptFiles) Put(ctx context.Context, dstDir model.Obj, file model.FileStreamer, up driver.UpdateProgress) error {
	if file == nil {
		return fmt.Errorf("cryptfiles: put: nil stream")
	}
	if dstDir == nil {
		return fmt.Errorf("cryptfiles: put: nil destination")
	}
	name := strings.TrimSpace(file.GetName())
	if name == "" {
		return fmt.Errorf("cryptfiles: put: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	size := file.GetSize()
	if size < 0 {
		if _, err := file.CacheFullAndWriter(nil, nil); err != nil {
			return fmt.Errorf("cryptfiles: cache stream to determine its size: %w", err)
		}
		size = file.GetSize()
		if size < 0 {
			return fmt.Errorf("cryptfiles: cannot determine the stream size")
		}
	}
	if size == 0 {
		// The API requires file_size >= 1, so an empty upload is impossible.
		return fmt.Errorf("cryptfiles: empty files are not supported")
	}

	umk, err := d.ensureUMK(ctx)
	if err != nil {
		return err
	}

	chunkSize := chooseChunkSize(size)
	count := chunkCount(size, chunkSize)
	if count > chunkCountLimit {
		return fmt.Errorf("cryptfiles: file needs %d chunks, the API limit is %d", count, chunkCountLimit)
	}
	mime := streamMime(file, name)

	initBody := initUploadReq{
		FileSize:   size,
		ChunkCount: count,
		ChunkSize:  chunkSize,
		FolderID:   parentFolderID(dstDir),
	}
	if strings.HasPrefix(mime, "video/") {
		isVideo := true
		initBody.IsVideo = &isVideo
	}

	var initResp apiInitResp
	if _, err := d.request(ctx, http.MethodPost, "/sync/files/init", func(r *resty.Request) {
		r.SetBody(initBody)
		r.SetResult(&initResp)
	}); err != nil {
		return err
	}
	if !initResp.Success || strings.TrimSpace(initResp.Data.FileID) == "" {
		return fmt.Errorf("cryptfiles: upload init failed: %s", strings.TrimSpace(initResp.Message))
	}
	fileID := initResp.Data.FileID

	// Abort the reservation if anything below fails, so no zombie upload is left.
	completed := false
	defer func() {
		if !completed {
			d.cancelUpload(fileID)
		}
	}()

	dek, err := randomBytes(dekSize)
	if err != nil {
		return err
	}

	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         file,
		UpdateProgress: up,
	})
	plaintextHash := sha256.New()
	buf := make([]byte, chunkSize)
	for i := int64(0); i < count; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		expect := chunkSize
		if remaining := size - i*chunkSize; remaining < expect {
			expect = remaining
		}
		plain := buf[:expect]
		if _, err := io.ReadFull(reader, plain); err != nil {
			return fmt.Errorf("cryptfiles: read %d bytes for chunk %d/%d: %w", expect, i, count, err)
		}
		plaintextHash.Write(plain)

		key, err := chunkKey(dek, uint64(i))
		if err != nil {
			return err
		}
		nonce, err := randomBytes(nonceSize)
		if err != nil {
			return err
		}
		aad := chunkAAD(fileID, i)
		ciphertext, err := xchachaSeal(plain, nonce, key, aad)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(ciphertext)
		if err := d.uploadChunk(ctx, fileID, i, ciphertext, hex.EncodeToString(sum[:]), nonce, aad); err != nil {
			return err
		}
	}

	if err := d.waitUploadAvailable(ctx, fileID); err != nil {
		return err
	}

	meta := fragmentMeta{
		DEK:      encodeB64(dek),
		Filename: name,
		Size:     size,
		Mime:     mime,
		Mtime:    file.ModTime().UnixMilli(),
		SHA256:   hex.EncodeToString(plaintextHash.Sum(nil)),
		Version:  2,
	}
	if err := d.storeKeyFragment(ctx, fileID, meta, umk); err != nil {
		return err
	}

	d.mu.Lock()
	if d.fragments == nil {
		d.fragments = make(map[string]fragmentMeta)
	}
	d.fragments[fileID] = meta
	d.mu.Unlock()

	completed = true
	return nil
}

// uploadChunk sends one encrypted chunk as multipart/form-data.
func (d *CryptFiles) uploadChunk(ctx context.Context, fileID string, index int64, ciphertext []byte, hashHex string, nonce, aad []byte) error {
	endpoint := fmt.Sprintf("/sync/files/%s/chunks/%d/upload", fileID, index)
	var resp apiChunkUploadResp
	if _, err := d.request(ctx, http.MethodPost, endpoint, func(r *resty.Request) {
		r.SetMultipartFormData(map[string]string{
			"chunk_hash": hashHex,
			"nonce":      encodeB64(nonce),
			"aad":        encodeB64(aad),
		})
		r.SetMultipartField("chunk_file", fmt.Sprintf("chunk_%06d", index), "application/octet-stream", bytes.NewReader(ciphertext))
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	return nil
}

// waitUploadAvailable polls the upload status until the server finalizes it.
func (d *CryptFiles) waitUploadAvailable(ctx context.Context, fileID string) error {
	deadline := time.Now().Add(uploadStatusTimeout)
	var status string
	for {
		var resp apiUploadStatusResp
		if _, err := d.request(ctx, http.MethodGet, "/sync/files/"+fileID+"/status", func(r *resty.Request) {
			r.SetResult(&resp)
		}); err != nil {
			return err
		}
		if resp.Success {
			status = strings.TrimSpace(resp.Data.Status)
			switch status {
			case "available":
				return nil
			case "deleted":
				return fmt.Errorf("cryptfiles: the server rejected the upload")
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("cryptfiles: upload %s did not become available in time (last status %q)", fileID, status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(uploadStatusPollInterval):
		}
	}
}

// storeKeyFragment seals the fragment JSON with the UMK and stores it.
func (d *CryptFiles) storeKeyFragment(ctx context.Context, fileID string, meta fragmentMeta, umk []byte) error {
	plain, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	encrypted, nonce, err := sealKeyFragment(plain, umk)
	if err != nil {
		return err
	}
	var resp apiSuccessResp
	if _, err := d.request(ctx, http.MethodPost, "/sync/file-keys/"+fileID, func(r *resty.Request) {
		r.SetBody(keyFragmentReq{
			EncryptedFragment: encodeB64(encrypted),
			FragmentNonce:     encodeB64(nonce),
		})
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success && strings.TrimSpace(resp.Message) != "" {
		return fmt.Errorf("cryptfiles: store key fragment failed: %s", strings.TrimSpace(resp.Message))
	}
	return nil
}

// cancelUpload best-effort cancels a reserved upload. It uses a detached context
// because the caller's context is usually already canceled at that point.
func (d *CryptFiles) cancelUpload(fileID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _ = d.request(ctx, http.MethodDelete, "/sync/files/"+fileID, nil)
}

var _ driver.Put = (*CryptFiles)(nil)
