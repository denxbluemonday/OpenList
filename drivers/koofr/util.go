package koofr

import (
	"errors"
	"net/http"
	stdpath "path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	httpclient "github.com/koofr/go-httpclient"
	koofrclient "github.com/koofr/go-koofrclient"
)

// fileInfoToObj converts a Koofr FileInfo into a model.Obj.
// dirPath is the full path of the parent directory, used as a fallback when
// the API response does not carry a path.
func fileInfoToObj(file koofrclient.FileInfo, dirPath string) *model.Object {
	objPath := strings.TrimSpace(file.Path)
	if objPath == "" {
		objPath = stdpath.Join(dirPath, file.Name)
	}
	obj := &model.Object{
		Name:     file.Name,
		Size:     file.Size,
		IsFolder: file.Type == "dir",
		Path:     utils.FixAndCleanPath(objPath),
	}
	if file.Modified > 0 {
		obj.Modified = time.UnixMilli(file.Modified)
	}
	if !obj.IsFolder && file.Hash != "" {
		obj.HashInfo = utils.NewHashInfo(utils.MD5, file.Hash)
	}
	return obj
}

// childPath returns the full Koofr path of a child named name inside parent.
// parent is a storage object, so its path already contains RootFolderPath.
func (d *Koofr) childPath(parent model.Obj, name string) string {
	return utils.FixAndCleanPath(stdpath.Join(d.getFullPath(parent), name))
}

// statObj reads the metadata of a freshly created, moved or copied path. If the
// API call fails it falls back to a locally constructed object so callers still
// get a usable result.
func (d *Koofr) statObj(fullPath, name string, isDir bool) model.Obj {
	if info, err := d.client.FilesInfo(d.MountID, fullPath); err == nil {
		return fileInfoToObj(info, stdpath.Dir(fullPath))
	}
	return &model.Object{
		Name:     name,
		Path:     utils.FixAndCleanPath(fullPath),
		IsFolder: isDir,
		Modified: time.Now(),
	}
}

// putOptions builds the PutOptions used for uploads. Overwrite is forced so an
// existing file is replaced instead of auto-renamed, matching rclone.
func (d *Koofr) putOptions(modTime time.Time) *koofrclient.PutOptions {
	options := &koofrclient.PutOptions{
		ForceOverwrite:             true,
		NoRename:                   true,
		OverwriteIgnoreNonExisting: true,
	}
	if d.SetModifiedTime && !modTime.IsZero() {
		mtime := modTime.UnixMilli()
		options.SetModified = &mtime
	}
	return options
}

// copyOptions builds the CopyOptions used for server side copies.
func (d *Koofr) copyOptions(modTime time.Time) koofrclient.CopyOptions {
	var options koofrclient.CopyOptions
	if d.SetModifiedTime && !modTime.IsZero() {
		mtime := modTime.UnixMilli()
		options.SetModified = &mtime
	}
	return options
}

// isBadRequest reports whether err is a Koofr HTTP 400 response. Koofr replies
// with 400 when a folder already exists, which callers treat as success.
func isBadRequest(err error) bool {
	return httpclient.IsInvalidStatusCode(err, http.StatusBadRequest)
}

// translateWriteError maps Koofr API errors of write operations to OpenList
// errors so that the operation layer can react (e.g. ignore existing objects).
func translateWriteError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, koofrclient.ErrCannotOverwrite) {
		return errs.NewErr(errs.ObjectAlreadyExists, "koofr: cannot overwrite")
	}
	if status, ok := httpclient.IsInvalidStatusError(err); ok {
		content := strings.TrimSpace(status.Content)
		switch status.Got {
		case http.StatusNotFound:
			return errs.NewErr(errs.ObjectNotFound, "koofr: %s", content)
		case http.StatusUnauthorized, http.StatusForbidden:
			return errs.NewErr(errs.PermissionDenied, "koofr: %s", content)
		case http.StatusConflict:
			return errs.NewErr(errs.ObjectAlreadyExists, "koofr: %s", content)
		}
	}
	return err
}
