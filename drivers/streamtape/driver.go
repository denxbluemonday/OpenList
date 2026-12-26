// Streamtape driver — provider limitations, verified live against a burner
// account (none of these are driver bugs):
//
//   - Downloads are IP-bound and not 302-friendly. OnlyProxy is set, so /p and
//     /d are always relayed by OpenList's native proxy. Link resolves a ticket
//     first (wait_time, ~5 s on the burner) and caches the URL for 3 minutes.
//     When down_proxy_url is set ("deferred link" mode), Link instead returns
//     the provider ticket URL so the external download proxy resolves the
//     IP-bound link from its own IP; it must implement dlticket + dl.
//
//   - Folder rename and folder delete are broken on the provider.
//     /file/renamefolder and /file/deletefolder answer
//     {"status":403,"msg":"Not your folder"} for every folder, including the
//     account's own pre-existing ones. Both are implemented per the docs and
//     surface the provider error. The live deletefolder endpoint also requires
//     both "folder" and "name" (the docs list only "folder").
//
//   - There is no move-folder endpoint, and a file cannot be moved into the
//     account root: /file/move with folder=0/blank answers 403 "not your
//     folder". Move returns errs.NotImplement for a folder source or a root
//     destination.
//
//   - Upload depends on the content, not the MIME type or file name. Real video
//     (e.g. video/mp4) is accepted into the root and any folder, including ones
//     created with mkdir, while non-video content is only accepted into the
//     account's designated folder (the burner accepts "Subtitles"); other
//     targets answer {"status":500,"msg":"error on our side"}. The provider may
//     remux a video on upload (size/hash change) and may append ".mp4" to a
//     video name that lacks a video extension.
//
//   - The provider rate-limits aggressively (HTTP 200 with status 429 "Rate
//     Limit Exceeded!!!"). request() retries with a short backoff, but
//     multi-step framework operations (copy = download+upload, existence
//     checks) can still exhaust the quota.
//
//   - There is no copy endpoint; Copy returns errs.NotImplement so the framework
//     falls back to a download+upload transfer.
package streamtape

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type Streamtape struct {
	model.Storage
	Addition
}

const (
	// linkExpiration bounds how long a resolved IP-bound download URL is reused
	// from OpenList's link cache. The CDN URL lives well past five minutes
	// (verified live), so three minutes keeps range/seek requests from paying
	// the per-ticket wait_time again while still refreshing periodically.
	linkExpiration = 3 * time.Minute
	// maxWait caps the provider-reported wait_time / "wait N more seconds".
	maxWait = 90 * time.Second
	// maxAttempts bounds the download ticket / link retries.
	maxAttempts = 4
)

func (d *Streamtape) Config() driver.Config {
	return config
}

func (d *Streamtape) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Streamtape) Init(ctx context.Context) error {
	d.Login = strings.TrimSpace(d.Login)
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.Login == "" || d.APIKey == "" {
		return fmt.Errorf("Streamtape: api_login and api_key are required")
	}

	// Validate the credentials through the account endpoint.
	var resp apiResponse[accountResult]
	if err := d.request(ctx, "/account/info", nil, &resp); err != nil {
		return fmt.Errorf("Streamtape: failed to validate credentials: %w", err)
	}
	return resp.err()
}

func (d *Streamtape) Drop(ctx context.Context) error {
	return nil
}

// GetRoot returns the account root. Streamtape has no root folder id: the root
// is addressed by omitting the "folder" parameter, so the empty id is the
// sentinel.
func (d *Streamtape) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       "",
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *Streamtape) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	parentID := ""
	if dir != nil {
		parentID = strings.TrimSpace(dir.GetID())
	}
	parentPath := "/"
	if dir != nil && dir.GetPath() != "" {
		parentPath = dir.GetPath()
	}

	// An empty "folder" param is dropped by request(), which lists the root.
	var resp apiResponse[listResult]
	if err := d.request(ctx, "/file/listfolder", map[string]string{"folder": parentID}, &resp); err != nil {
		return nil, fmt.Errorf("Streamtape: failed to list %q: %w", parentPath, err)
	}
	if err := resp.err(); err != nil {
		return nil, err
	}

	objs := make([]model.Obj, 0, len(resp.Result.Folders)+len(resp.Result.Files))
	for _, folder := range resp.Result.Folders {
		if strings.TrimSpace(folder.Name) == "" {
			continue
		}
		objs = append(objs, folder.object(parentPath))
	}
	for _, file := range resp.Result.Files {
		obj, err := file.object(parentPath)
		if err != nil {
			return nil, err
		}
		objs = append(objs, obj)
	}
	return objs, nil
}

// Link resolves a download URL in two steps (ticket then link). The resulting
// CDN URL is IP-bound, so it is handed back to OpenList which relays it with
// its native proxy (OnlyProxy is set); it is never 302-redirected to the client.
//
// When down_proxy_url is set (deferred mode), the provider's ticket endpoint is
// handed to the external download proxy instead of resolving it here: the proxy
// executes dlticket + dl from its own IP so the resulting IP-bound URL is valid
// for the host that actually downloads it.
func (d *Streamtape) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Streamtape: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Streamtape: cannot download a folder")
	}
	id := strings.TrimSpace(file.GetID())
	if id == "" {
		return nil, fmt.Errorf("Streamtape: missing file id for %q", file.GetName())
	}

	// Deferred mode: delegate to the external download proxy (down_proxy_url).
	if strings.TrimSpace(d.DownProxyURL) != "" {
		return &model.Link{
			URL: d.deferredTicketURL(id),
			Header: http.Header{
				"Accept":     []string{"application/json"},
				"User-Agent": []string{DefaultUserAgent},
			},
		}, nil
	}

	ticket, err := d.downloadTicket(ctx, id)
	if err != nil {
		return nil, err
	}
	if ticket.WaitTime > 0 {
		wait := time.Duration(ticket.WaitTime) * time.Second
		if wait > maxWait {
			wait = maxWait
		}
		if err := sleepCtx(ctx, wait); err != nil {
			return nil, err
		}
	}

	url, err := d.resolveDownload(ctx, id, ticket.Ticket)
	if err != nil {
		return nil, err
	}
	ttl := linkExpiration
	return &model.Link{URL: url, Expiration: &ttl}, nil
}

// downloadTicket requests a fresh download ticket, retrying transient
// "server load" errors with a small backoff.
func (d *Streamtape) downloadTicket(ctx context.Context, id string) (ticketResult, error) {
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var resp apiResponse[ticketResult]
		if err := d.request(ctx, "/file/dlticket", map[string]string{"file": id}, &resp); err != nil {
			lastErr = err
		} else if err := resp.err(); err != nil {
			lastErr = err
		} else if strings.TrimSpace(resp.Result.Ticket) == "" {
			lastErr = fmt.Errorf("download ticket is empty")
		} else {
			return resp.Result, nil
		}
		if attempt < maxAttempts-1 {
			if err := sleepCtx(ctx, time.Duration(attempt+1)*time.Second); err != nil {
				return ticketResult{}, err
			}
		}
	}
	return ticketResult{}, fmt.Errorf("Streamtape: failed to get download ticket: %w", lastErr)
}

// resolveDownload exchanges the ticket for the actual download URL. The provider
// may still ask to wait a few more seconds; that wait is honoured and retried.
func (d *Streamtape) resolveDownload(ctx context.Context, id, ticket string) (string, error) {
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var resp apiResponse[downloadResult]
		err := d.request(ctx, "/file/dl", map[string]string{
			"file":   id,
			"ticket": ticket,
		}, &resp)
		switch {
		case err != nil:
			lastErr = err
		case resp.err() != nil:
			lastErr = resp.err()
			if seconds, ok := parseWaitSeconds(resp.Msg); ok {
				wait := time.Duration(seconds+1) * time.Second
				if wait > maxWait {
					wait = maxWait
				}
				if err := sleepCtx(ctx, wait); err != nil {
					return "", err
				}
				continue
			}
		case strings.TrimSpace(resp.Result.URL) == "":
			lastErr = fmt.Errorf("download link is empty")
		default:
			return strings.TrimSpace(resp.Result.URL), nil
		}
		if attempt < maxAttempts-1 {
			if err := sleepCtx(ctx, time.Duration(attempt+1)*time.Second); err != nil {
				return "", err
			}
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("download link unavailable")
	}
	return "", fmt.Errorf("Streamtape: failed to get download link: %w", lastErr)
}

// --- write operations ---
//
// Verified live against the burner account:
//   - createfolder (mkdir), rename (file), move (file -> subfolder) and delete
//     (file) work.
//   - renamefolder and deletefolder are rejected by the provider with
//     "Not your folder" (403) for every folder, including the account's own
//     pre-existing ones, so folder rename/delete are reported as unsupported.
//   - there is no move-folder endpoint, and the API cannot move a file into the
//     account root (folder=0/blank/... all answer 403 "not your folder").

func (d *Streamtape) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("Streamtape: empty dir name")
	}
	var resp apiResponse[createFolderResult]
	if err := d.request(ctx, "/file/createfolder", map[string]string{
		"name": name,
		"pid":  folderIDOf(parentDir),
	}, &resp); err != nil {
		return nil, fmt.Errorf("Streamtape: failed to create folder: %w", err)
	}
	if err := resp.err(); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(resp.Result.FolderID)
	if id == "" {
		return nil, fmt.Errorf("Streamtape: create folder returned no folder id")
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(parentPathOf(parentDir), name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

func (d *Streamtape) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Streamtape: src or dst is nil")
	}
	if srcObj.IsDir() {
		return nil, errs.NewErr(errs.NotImplement, "Streamtape: the provider API does not support moving folders")
	}
	dstID := folderIDOf(dstDir)
	if dstID == "" {
		return nil, errs.NewErr(errs.NotImplement, "Streamtape: the provider API cannot move files into the account root")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("Streamtape: missing file id for %q", srcObj.GetName())
	}
	var resp apiResponse[bool]
	if err := d.request(ctx, "/file/move", map[string]string{
		"file":   id,
		"folder": dstID,
	}, &resp); err != nil {
		return nil, fmt.Errorf("Streamtape: failed to move file: %w", err)
	}
	if err := resp.err(); err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(dstDir.GetPath(), srcObj.GetName()),
		Name:     srcObj.GetName(),
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: false,
	}, nil
}

func (d *Streamtape) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("Streamtape: object is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("Streamtape: empty new name")
	}
	endpoint := "/file/rename"
	params := map[string]string{"file": strings.TrimSpace(srcObj.GetID()), "name": name}
	if srcObj.IsDir() {
		endpoint = "/file/renamefolder"
		params = map[string]string{"folder": strings.TrimSpace(srcObj.GetID()), "name": name}
	}
	var resp apiResponse[bool]
	if err := d.request(ctx, endpoint, params, &resp); err != nil {
		return nil, fmt.Errorf("Streamtape: failed to rename %q: %w", srcObj.GetName(), err)
	}
	if err := resp.err(); err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       srcObj.GetID(),
		Path:     joinObjectPath(parentPathOf(srcObj), name),
		Name:     name,
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *Streamtape) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	// The provider API has no copy endpoint; let the framework fall back to a
	// download+upload copy.
	return nil, errs.NotImplement
}

func (d *Streamtape) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Streamtape: object is nil")
	}
	var resp apiResponse[bool]
	var err error
	if obj.IsDir() {
		// The live API requires both "folder" and "name" (name alone answers
		// "Missing Parameters"); the provider then rejects it with 403 for every
		// folder on the burner account.
		err = d.request(ctx, "/file/deletefolder", map[string]string{
			"folder": strings.TrimSpace(obj.GetID()),
			"name":   obj.GetName(),
		}, &resp)
	} else {
		err = d.request(ctx, "/file/delete", map[string]string{
			"file": strings.TrimSpace(obj.GetID()),
		}, &resp)
	}
	if err != nil {
		return fmt.Errorf("Streamtape: failed to delete %q: %w", obj.GetName(), err)
	}
	return resp.err()
}

func (d *Streamtape) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *Streamtape) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Streamtape) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *Streamtape) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*Streamtape)(nil)
	_ driver.GetRooter    = (*Streamtape)(nil)
	_ driver.MkdirResult  = (*Streamtape)(nil)
	_ driver.MoveResult   = (*Streamtape)(nil)
	_ driver.RenameResult = (*Streamtape)(nil)
	_ driver.CopyResult   = (*Streamtape)(nil)
	_ driver.Remove       = (*Streamtape)(nil)
	_ driver.PutResult    = (*Streamtape)(nil)
)
