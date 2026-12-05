package controller

import (
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"

	"github.com/gin-gonic/gin"
)

// FusionGCSUploadURL is where POST /v1/files sends a GCS file: fusion-gcs,
// PPIO's file storage. Tests point it at a fake server.
var FusionGCSUploadURL = "https://gcs-share.novita.ai/v1/files"

// fusionGCSClient carries uploads of up to MAX_FILE_UPLOAD_MB, which take far
// longer than a relay request; its timeout matches the entry proxy's 30-minute
// read timeout.
var fusionGCSClient = &http.Client{Timeout: 30 * time.Minute}

var errUploadTooLarge = errors.New("upload exceeds MAX_FILE_UPLOAD_MB")

// uploadBody streams the caller's body to fusion-gcs, counting the bytes it
// passed on and failing once they exceed limit, so a chunked body of unknown
// length is cut off as it grows.
type uploadBody struct {
	reader   io.Reader
	limit    int64
	size     atomic.Int64
	tooLarge atomic.Bool
}

func (b *uploadBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if b.size.Add(int64(n)) > b.limit {
		b.tooLarge.Store(true)
		return n, errUploadTooLarge
	}
	return n, err
}

// RelayFileUpload forwards a caller's multipart upload to fusion-gcs untouched
// and hands fusion-gcs's answer back unchanged. It runs outside channel
// selection and never stores the body, and it costs no quota.
func RelayFileUpload(c *gin.Context) {
	if constant.PPIOFileUploadKey == "" {
		abortFileUpload(c, http.StatusNotImplemented, "file_upload_disabled", i18n.T(c, i18n.MsgRelayFileUploadDisabled))
		return
	}
	limit := int64(constant.MaxFileUploadMB) << 20
	tooLarge := i18n.T(c, i18n.MsgRelayFileUploadTooLarge, map[string]any{"Limit": constant.MaxFileUploadMB})
	if c.Request.ContentLength > limit {
		abortFileUpload(c, http.StatusRequestEntityTooLarge, "file_too_large", tooLarge)
		return
	}

	body := &uploadBody{reader: c.Request.Body, limit: limit}
	request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost, FusionGCSUploadURL, body)
	if err != nil {
		logger.LogError(c, common.LogText("file upload: build request: %s", err.Error()))
		abortFileUpload(c, http.StatusInternalServerError, string(types.ErrorCodeDoRequestFailed), i18n.T(c, i18n.MsgRelayFileUploadFailed))
		return
	}
	// The multipart body is not parsed: its length and boundary travel as sent.
	request.ContentLength = c.Request.ContentLength
	request.Header.Set("Content-Type", c.GetHeader("Content-Type"))
	if encoding := c.GetHeader("Content-Encoding"); encoding != "" {
		request.Header.Set("Content-Encoding", encoding)
	}
	request.Header.Set("Authorization", "Bearer "+constant.PPIOFileUploadKey)

	response, err := fusionGCSClient.Do(request)
	if body.tooLarge.Load() {
		if response != nil {
			_ = response.Body.Close()
		}
		abortFileUpload(c, http.StatusRequestEntityTooLarge, "file_too_large", tooLarge)
		return
	}
	if err != nil {
		logger.LogError(c, common.LogText("file upload: fusion-gcs request failed: %s", err.Error()))
		abortFileUpload(c, http.StatusBadGateway, string(types.ErrorCodeDoRequestFailed), i18n.T(c, i18n.MsgRelayFileUploadFailed))
		return
	}
	defer response.Body.Close()
	reply, err := io.ReadAll(response.Body)
	if err != nil {
		logger.LogError(c, common.LogText("file upload: read fusion-gcs reply: %s", err.Error()))
		abortFileUpload(c, http.StatusBadGateway, string(types.ErrorCodeReadResponseBodyFailed), i18n.T(c, i18n.MsgRelayFileUploadFailed))
		return
	}

	if contentType := response.Header.Get("Content-Type"); contentType != "" {
		c.Header("Content-Type", contentType)
	}
	c.Status(response.StatusCode)
	_, _ = c.Writer.Write(reply)

	upload := model.FileUpload{SizeBytes: body.size.Load(), UpstreamStatus: response.StatusCode}
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		var file struct {
			DisplayName string `json:"displayName"`
			URI         string `json:"uri"`
		}
		if err := common.Unmarshal(reply, &file); err != nil {
			logger.LogWarn(c, common.LogText("file upload: parse fusion-gcs reply: %s", err.Error()))
		}
		upload.DisplayName, upload.URI = file.DisplayName, file.URI
	}
	model.RecordFileUploadLog(c, c.GetInt("id"), upload)
}

func abortFileUpload(c *gin.Context, status int, code string, message string) {
	c.JSON(status, gin.H{
		"error": types.OpenAIError{
			Message: common.MessageWithRequestId(message, c.GetString(common.RequestIdKey)),
			Type:    "new_api_error",
			Code:    code,
		},
	})
}
