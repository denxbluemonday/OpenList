package icedrive

import (
	"fmt"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/go-resty/resty/v2"
)

const (
	icedriveOrigin  = "https://icedrive.net"
	icedriveReferer = "https://icedrive.net/"
)

// webappAPIBaseURL is the base URL of the Icedrive webapp API.
// It is a variable (not a constant) so tests can point it at a local server.
var webappAPIBaseURL = RootAPIURL

func (d *Icedrive) userAgent() string {
	if strings.TrimSpace(d.UserAgent) != "" {
		return d.UserAgent
	}
	return DefaultUserAgent
}

func (d *Icedrive) newRequest() *resty.Request {
	return base.RestyClient.R().
		SetHeader("Accept", "application/json").
		SetHeader("Authorization", "Bearer "+strings.TrimSpace(d.Token)).
		SetHeader("Cache", "no-cache").
		SetHeader("Cache-Control", "no-cache").
		SetHeader("Origin", icedriveOrigin).
		SetHeader("Pragma", "no-cache").
		SetHeader("Referer", icedriveReferer).
		SetHeader("User-Agent", d.userAgent())
}

func checkHTTPResponse(resp *resty.Response) error {
	if resp == nil {
		return fmt.Errorf("icedrive API returned no response")
	}
	if !resp.IsSuccess() {
		return fmt.Errorf("icedrive API returned HTTP %d: %s", resp.StatusCode(), strings.TrimSpace(resp.String()))
	}
	return nil
}

func fileIDFromObjID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if trimmed, ok := strings.CutPrefix(id, FileUID); ok {
		id = trimmed
	}
	if id == "" {
		return "", fmt.Errorf("invalid icedrive file id %q", id)
	}
	return FileUID + id, nil
}

func folderIDFromObjID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == RootID {
		return RootID, nil
	}
	if trimmed, ok := strings.CutPrefix(id, FolderUID); ok {
		id = trimmed
	}
	if id == "" {
		return "", fmt.Errorf("invalid icedrive folder id %q", id)
	}
	return FolderUID + id, nil
}

func (d *Icedrive) rootFolderID() (string, error) {
	return normalizeRootFolderID(d.RootFolderID)
}

func normalizeRootFolderID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == RootID {
		return RootID, nil
	}
	if trimmed, ok := strings.CutPrefix(id, FolderUID); ok {
		id = trimmed
	}
	if id == "" {
		return "", fmt.Errorf("invalid icedrive root folder id %q", id)
	}
	if id == RootID {
		return RootID, nil
	}
	return FolderUID + id, nil
}

// folderNumericID returns the bare numeric folder id expected by Icedrive
// endpoints such as folder-create (parentId), move (folderId) and the upload
// deposit endpoint (folderId). The account root is represented as "0".
func folderNumericID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == RootID {
		return RootID, nil
	}
	if trimmed, ok := strings.CutPrefix(id, FolderUID); ok {
		id = trimmed
	}
	if id == "" {
		return "", fmt.Errorf("invalid icedrive folder id %q", id)
	}
	return id, nil
}

// objUID returns the Icedrive uid (folder-<id> or file-<id>) required by
// endpoints such as move (items) and trash-add (items).
func objUID(obj model.Obj) (string, error) {
	if obj == nil {
		return "", fmt.Errorf("object is nil")
	}
	if obj.IsDir() {
		return folderIDFromObjID(obj.GetID())
	}
	return fileIDFromObjID(obj.GetID())
}
