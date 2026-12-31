package handles

import (
	"errors"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
)

// These two literals MUST stay in sync with the proton_drive_v2 driver
// (config.Name and driver.MethodProtonBlocks).
const (
	protonDriveV2Name  = "ProtonDrive V2"
	protonBlocksMethod = "proton_blocks"
)

// ProtonBlocksReq is the request body/query for FsProtonBlocks.
type ProtonBlocksReq struct {
	Sid string `json:"sid" form:"sid"`
	Lid string `json:"lid" form:"lid"`
	Rev string `json:"rev" form:"rev"`
}

// FsProtonBlocks serves the encrypted block manifest of a Proton Drive file
// revision. It is admin-token protected by its route registration.
//
// It scans the loaded storages for a ProtonDrive V2 instance and delegates to
// its driver.Other(proton_blocks); no OpenList path is required because the
// (sid, lid, rev) triple fully identifies the file revision.
func FsProtonBlocks(c *gin.Context) {
	var req ProtonBlocksReq
	if err := c.ShouldBind(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if req.Sid == "" || req.Lid == "" || req.Rev == "" {
		common.ErrorStrResp(c, "sid, lid and rev are required", 400)
		return
	}

	data := map[string]any{"sid": req.Sid, "lid": req.Lid, "rev": req.Rev}
	for _, storage := range op.GetAllStorages() {
		if storage.Config().Name != protonDriveV2Name {
			continue
		}
		o, ok := storage.(driver.Other)
		if !ok {
			continue
		}
		res, err := o.Other(c.Request.Context(), model.OtherArgs{Method: protonBlocksMethod, Data: data})
		if err != nil {
			continue
		}
		common.SuccessResp(c, res)
		return
	}

	common.ErrorResp(c, errors.New("no ProtonDrive V2 storage could resolve the requested blocks"), 404)
}
