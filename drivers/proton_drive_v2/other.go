package proton_drive_v2

import (
	"context"
	"fmt"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/henrybear327/go-proton-api"
)

// Other implements driver.Other and exposes the encrypted block manifest for a
// file revision.
func (d *ProtonDriveV2) Other(ctx context.Context, args model.OtherArgs) (interface{}, error) {
	switch args.Method {
	case MethodProtonBlocks:
		return d.protonBlocks(ctx, args.Data)
	default:
		return nil, errs.NotSupport
	}
}

// protonBlocks resolves the encrypted block list (URLs + storage tokens + plain
// sizes) for a file revision.
func (d *ProtonDriveV2) protonBlocks(ctx context.Context, data any) (*protonBlocksResponse, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.client == nil || d.mainShare == nil {
		return nil, fmt.Errorf("proton client is not initialized")
	}

	params, err := parseProtonBlocksParams(data)
	if err != nil {
		return nil, err
	}
	if params.ShareID != "" && params.ShareID != d.mainShare.ShareID {
		return nil, fmt.Errorf("requested share id does not match this storage")
	}

	link, err := d.getLink(ctx, params.LinkID)
	if err != nil {
		return nil, err
	}
	if link.Type != proton.LinkTypeFile {
		return nil, fmt.Errorf("link %q is not a file", params.LinkID)
	}

	content, err := d.revisionContent(ctx, link, params.RevisionID)
	if err != nil {
		return nil, err
	}

	manifest := make([]blockManifest, 0, len(content.blocks))
	for i := range content.blocks {
		plainSize := int64(-1)
		if i < len(content.plainSizes) && content.plainSizes[i] > 0 {
			plainSize = content.plainSizes[i]
		}
		manifest = append(manifest, blockManifest{
			Index:     content.blocks[i].Index,
			URL:       content.blocks[i].BareURL,
			Token:     content.blocks[i].Token,
			PlainSize: plainSize,
		})
	}

	return &protonBlocksResponse{
		ShareID:    d.mainShare.ShareID,
		LinkID:     params.LinkID,
		RevisionID: params.RevisionID,
		Blocks:     manifest,
	}, nil
}

// protonBlocksParams holds the identifiers of the requested revision.
type protonBlocksParams struct {
	ShareID    string
	LinkID     string
	RevisionID string
}

// parseProtonBlocksParams accepts either map[string]any (JSON-decoded) or
// map[string]string data.
func parseProtonBlocksParams(data any) (protonBlocksParams, error) {
	read := func(key string) string {
		switch m := data.(type) {
		case map[string]any:
			if v, ok := m[key]; ok {
				if s, ok := v.(string); ok {
					return strings.TrimSpace(s)
				}
			}
		case map[string]string:
			return strings.TrimSpace(m[key])
		}
		return ""
	}

	p := protonBlocksParams{
		ShareID:    read("sid"),
		LinkID:     read("lid"),
		RevisionID: read("rev"),
	}
	if p.LinkID == "" || p.RevisionID == "" {
		return p, fmt.Errorf("lid and rev are required")
	}
	return p, nil
}
