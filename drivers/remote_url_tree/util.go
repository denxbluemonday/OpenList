package remote_url_tree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/drivers/url_tree"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/singleflight"
	log "github.com/sirupsen/logrus"
)

const (
	// fetchTimeout bounds a single HTTP GET to RemoteURL.
	fetchTimeout = 30 * time.Second
	// maxTreeSize is a hard cap for the remote structure file to avoid
	// unbounded memory usage on a misbehaving/hostile endpoint.
	maxTreeSize = 16 << 20 // 16 MiB
)

// fetchGroup deduplicates concurrent refetches (thundering-herd protection).
// It is keyed by storage mount path so distinct storages fetch independently.
var fetchGroup singleflight.Group[*url_tree.Node]

// expired reports whether the cached tree should be refetched from RemoteURL.
// CacheTTL <= 0 means always refetch.
func (d *RemoteUrlTree) expired() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.root == nil {
		return true
	}
	if d.CacheTTL <= 0 {
		return true
	}
	return time.Since(d.lastFetch) >= time.Duration(d.CacheTTL)*time.Second
}

func (d *RemoteUrlTree) fetchKey() string {
	storage := d.GetStorage()
	if storage.MountPath != "" {
		return storage.MountPath
	}
	return fmt.Sprintf("id:%d", storage.ID)
}

// refresh (re)fetches the tree when forced (Init) or when the cache expired.
// Resilience: if a background refetch fails, the last valid cached tree is kept
// and only an error is returned when there is no cache to fall back on.
func (d *RemoteUrlTree) refresh(ctx context.Context, force bool) error {
	if !force && !d.expired() {
		return nil
	}
	if force {
		// Force refresh must not be deduplicated across driver instances, so it
		// bypasses singleflight and fetches directly.
		node, err := d.fetchAndParse(ctx)
		if err != nil {
			return d.handleFetchError(err)
		}
		d.store(node)
		return nil
	}
	node, err, _ := fetchGroup.Do(d.fetchKey(), func() (*url_tree.Node, error) {
		// Another goroutine may have refreshed while we waited for the slot.
		if !d.expired() {
			d.mu.RLock()
			cached := d.root
			d.mu.RUnlock()
			return cached, nil
		}
		return d.fetchAndParse(ctx)
	})
	if err != nil {
		return d.handleFetchError(err)
	}
	d.store(node)
	return nil
}

func (d *RemoteUrlTree) store(node *url_tree.Node) {
	if node == nil {
		return
	}
	d.mu.Lock()
	d.root = node
	d.lastFetch = time.Now()
	d.mu.Unlock()
}

// handleFetchError keeps the last valid cache when available; otherwise the
// error is surfaced to the caller.
func (d *RemoteUrlTree) handleFetchError(err error) error {
	d.mu.RLock()
	hasCache := d.root != nil
	d.mu.RUnlock()
	if hasCache {
		log.Errorf("remote_url_tree(%s): fetch remote url failed, keep last valid cache: %v", d.fetchKey(), err)
		return nil
	}
	return err
}

// fetchAndParse performs the HTTP GET, applies custom headers and parses the
// response body into a url_tree node using the same syntax as the built-in
// UrlTree driver. resp.Body is always closed and the request honors ctx
// cancellation plus a bounded fetchTimeout. Non-2xx responses are accepted as
// long as the body parses into a valid, non-empty tree (see MicroBin below).
func (d *RemoteUrlTree) fetchAndParse(ctx context.Context) (*url_tree.Node, error) {
	remoteURL := strings.TrimSpace(d.RemoteURL)
	if remoteURL == "" {
		return nil, errors.New("remote_url_tree: remote_url is required")
	}
	reqCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, remoteURL, nil)
	if err != nil {
		return nil, fmt.Errorf("remote_url_tree: build request for %s: %w", remoteURL, err)
	}
	applyHeaders(req.Header, d.Headers)
	client := base.HttpClient
	if client == nil {
		client = &http.Client{Timeout: fetchTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("remote_url_tree: fetch %s: %w", remoteURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTreeSize))
	if err != nil {
		return nil, fmt.Errorf("remote_url_tree: read %s: %w", remoteURL, err)
	}
	success := resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices
	node, parseErr := url_tree.BuildTree(string(body), d.HeadSize)
	// Some paste services (e.g. MicroBin's /raw/<id>) reply with a non-2xx status
	// even though the body carries the real content. Honor the body only when it
	// parses into a valid, non-empty tree; otherwise report the status error.
	usable := parseErr == nil && node != nil && (success || len(node.Children) > 0)
	if !usable {
		if success {
			return nil, fmt.Errorf("remote_url_tree: parse tree from %s: %w", remoteURL, parseErr)
		}
		return nil, fmt.Errorf("remote_url_tree: fetch %s: unexpected status %d: %s", remoteURL, resp.StatusCode, snippet(body))
	}
	if !success {
		log.Warnf("remote_url_tree(%s): %s returned status %d but the body parsed as a valid tree (%d entries); using it", d.fetchKey(), remoteURL, resp.StatusCode, len(node.Children))
	}
	calcSize(node)
	return node, nil
}

// snippet returns a short, trimmed preview of a response body for error messages.
func snippet(body []byte) string {
	const maxSnippet = 512
	if len(body) > maxSnippet {
		body = body[:maxSnippet]
	}
	return strings.TrimSpace(string(body))
}

// applyHeaders parses "Key: Value" lines and applies them to the request.
// Empty lines and lines starting with '#' are ignored.
func applyHeaders(header http.Header, raw string) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		header.Set(key, strings.TrimSpace(value))
	}
}

// calcSize recomputes folder sizes bottom-up. It mirrors url_tree's unexported
// (*Node).calSize using only the exported Node fields.
func calcSize(node *url_tree.Node) int64 {
	if node == nil {
		return 0
	}
	if isFile(node) {
		return node.Size
	}
	var size int64
	for _, child := range node.Children {
		size += calcSize(child)
	}
	node.Size = size
	return size
}

// isFile mirrors url_tree's unexported (*Node).isFile.
func isFile(node *url_tree.Node) bool {
	return node.Url != ""
}

func nodeToObj(node *url_tree.Node, path string) (model.Obj, error) {
	if node == nil {
		return nil, errs.ObjectNotFound
	}
	return &model.Object{
		Name:     node.Name,
		Size:     node.Size,
		Modified: time.Unix(node.Modified, 0),
		IsFolder: !isFile(node),
		Path:     path,
	}, nil
}
