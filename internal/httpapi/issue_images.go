package httpapi

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	issueImageLimit      = 10 << 20
	issueImageTotalLimit = 20 << 20
	issueImageCountLimit = 8
)

type issueWriteRequest struct {
	domain.Issue
	SyncTarget string  `json:"syncTarget"`
	TapdID     *string `json:"tapdId"`
	BaseBranch *string `json:"baseBranch"`
	// ExecutionRunnerID is omitted by older clients, which keeps the stored
	// machine; an empty string clears it.
	ExecutionRunnerID *string `json:"executionRunnerId"`
	// Omitted relation fields keep the stored values on edits; explicit
	// empty values clear them.
	ParentID     *string   `json:"parentId"`
	DependsOn    *[]string `json:"dependsOn"`
	AutoDispatch *bool     `json:"autoDispatch"`
	// ClearEpicBranches marks blank branches on an epic as a deliberate
	// clear. Without it a blank branch keeps the recorded epic branch, since
	// a form opened before the branch was recorded resends it blank.
	ClearEpicBranches bool `json:"clearEpicBranches"`
}

func decodeIssueWrite(c *gin.Context, req *issueWriteRequest) ([]*multipart.FileHeader, []*multipart.FileHeader, bool) {
	r := c.Request
	if r.Method != http.MethodPost || c.ContentType() != "multipart/form-data" {
		return nil, nil, decode(c, req)
	}
	r.Body = http.MaxBytesReader(c.Writer, r.Body, issueAttachmentTotalLimit+issueImageTotalLimit+(2<<20)+(128<<10))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) || errors.Is(err, multipart.ErrMessageTooLarge) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": fmt.Sprintf("本次上传的内容过大：需求附件合计最多 %d MB，图片合计最多 %d MB", issueAttachmentTotalLimit>>20, issueImageTotalLimit>>20)})
		} else {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无法读取需求和附件"})
		}
		return nil, nil, false
	}
	fields := r.MultipartForm.Value["issue"]
	if len(fields) != 1 || len(fields[0]) > 2<<20 || json.Unmarshal([]byte(fields[0]), req) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无法读取需求内容"})
		return nil, nil, false
	}
	return r.MultipartForm.File["images"], r.MultipartForm.File["attachments"], true
}

func readIssueImages(c *gin.Context, files []*multipart.FileHeader) ([]repo.IssueImage, bool) {
	if len(files) > issueImageCountLimit {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Add up to 8 pictures per request"})
		return nil, false
	}
	images := make([]repo.IssueImage, 0, len(files))
	var total int64
	for _, header := range files {
		if header.Size > issueImageLimit {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": fmt.Sprintf("单张图片最多 %d MB", issueImageLimit>>20)})
			return nil, false
		}
		total += header.Size
		if total > issueImageTotalLimit {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": fmt.Sprintf("需求图片合计最多 %d MB", issueImageTotalLimit>>20)})
			return nil, false
		}
		file, err := header.Open()
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Unable to open requested image"})
			return nil, false
		}
		data, err := io.ReadAll(io.LimitReader(file, issueImageLimit+1))
		_ = file.Close()
		if err != nil || len(data) > issueImageLimit {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Unable to read required image"})
			return nil, false
		}
		mediaType := http.DetectContentType(data)
		switch mediaType {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "Image format must be PNG, JPEG, WebP or GIF"})
			return nil, false
		}
		name := []rune(strings.TrimSpace(header.Filename))
		images = append(images, repo.IssueImage{ID: rand.Text(), Name: string(name[:min(len(name), 255)]), MediaType: mediaType, Data: data})
	}
	return images, true
}

func (h issuesHandlers) issueImage(c *gin.Context, issue domain.Issue) {
	image, err := h.repo.IssueImage(issue.ID, c.Param("imageId"))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Required picture not found"})
		return
	}
	if err != nil {
		respond(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, image.MediaType, image.Data)
}
