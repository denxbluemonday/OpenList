package handles

import (
	"errors"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
)

// These literals MUST stay in sync with the cryptfiles driver
// (config.Name and driver.MethodCryptfilesChunks).
const (
	cryptFilesName         = "CryptFiles"
	cryptfilesChunksMethod = "cryptfiles_chunks"
)

// CryptfilesChunksReq is the request body/query for FsCryptfilesChunks.
type CryptfilesChunksReq struct {
	Fid     string `json:"fid" form:"fid"`
	Indices []int  `json:"indices" form:"indices"`
}

// FsCryptfilesChunks serves a cryptfiles file's chunk layout and the presigned
// download metadata of the requested chunks to trusted proxy nodes. It is
// admin-token protected by the route registration in server/router.go (_fs
// group).
//
// It scans the loaded storages for a CryptFiles instance and delegates to its
// driver.Other(cryptfiles_chunks); no OpenList path is required because the
// file id fully identifies the file.
func FsCryptfilesChunks(c *gin.Context) {
	var req CryptfilesChunksReq
	if err := c.ShouldBind(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if strings.TrimSpace(req.Fid) == "" {
		common.ErrorStrResp(c, "fid is required", 400)
		return
	}

	data := map[string]any{"fid": req.Fid}
	if len(req.Indices) > 0 {
		data["indices"] = req.Indices
	}

	for _, storage := range op.GetAllStorages() {
		if storage.Config().Name != cryptFilesName {
			continue
		}
		o, ok := storage.(driver.Other)
		if !ok {
			continue
		}
		res, err := o.Other(c.Request.Context(), model.OtherArgs{Method: cryptfilesChunksMethod, Data: data})
		if err != nil {
			continue
		}
		common.SuccessResp(c, res)
		return
	}

	common.ErrorResp(c, errors.New("no CryptFiles storage could resolve the requested chunks"), 404)
}
