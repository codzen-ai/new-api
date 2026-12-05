package router

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	fileUploadKey   = "ppio-upload-key"
	gcsFileReply    = `{"name":"files/abc","displayName":"clip.mp4","mimeType":"video/mp4","sizeBytes":"12","createTime":"2026-12-05T00:00:00Z","expirationTime":"2026-12-06T00:00:00Z","uri":"gs://fusion-public/abc","state":"ACTIVE"}`
	gcsFileRejected = `{"error":{"code":400,"message":"unsupported file"}}`
	noReplyLog      = "File upload failed: the file storage service did not reply"
)

// multipartUpload is a body in the shape PPIO documents: a file and its
// display name.
func multipartUpload(t *testing.T, size int) (string, []byte) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("display_name", "clip.mp4"))
	part, err := writer.CreateFormFile("file", "clip.mp4")
	require.NoError(t, err)
	_, err = part.Write(bytes.Repeat([]byte{0x5a}, size))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return writer.FormDataContentType(), body.Bytes()
}

func TestFileUploadForwardsToFusionGCS(t *testing.T) {
	harness := newRelayHarness(t)
	previousURL, previousKey, previousLimit, previousBodyLimit := controller.FusionGCSUploadURL, constant.PPIOFileUploadKey, constant.MaxFileUploadMB, constant.MaxRequestBodyMB
	t.Cleanup(func() {
		controller.FusionGCSUploadURL, constant.PPIOFileUploadKey, constant.MaxFileUploadMB, constant.MaxRequestBodyMB = previousURL, previousKey, previousLimit, previousBodyLimit
	})
	controller.FusionGCSUploadURL = harness.upstream.URL + "/v1/files"
	// Upload records are kept with consume logging off, and stay out of the
	// quota data that data export feeds.
	previousConsumeLog, previousDataExport := common.LogConsumeEnabled, common.DataExportEnabled
	t.Cleanup(func() { common.LogConsumeEnabled, common.DataExportEnabled = previousConsumeLog, previousDataExport })
	common.LogConsumeEnabled, common.DataExportEnabled = false, true

	const mb = 1 << 20
	for _, testCase := range []struct {
		name string
		// fileSize is the size of the file inside the multipart body.
		fileSize    int
		chunked     bool
		token       string
		uploadKey   string
		limitMB     int
		bodyLimitMB int
		// upstreamURL replaces the fusion-gcs address: "unreachable" is a
		// closed server, "invalid" cannot make a request.
		upstreamURL string
		// upstreamStatus and upstreamReply are what fusion-gcs answers.
		upstreamStatus int
		upstreamReply  string

		wantStatus   int
		wantBody     string
		wantForward  bool
		wantContains string
		// wantLog is the content of the one file upload record the case
		// writes; empty means none. wantLogFile and wantLogURI come from the
		// GCS file fusion-gcs returned.
		wantLog     string
		wantLogFile string
		wantLogURI  string
	}{
		{name: "valid token uploads to fusion-gcs", fileSize: 12, upstreamStatus: http.StatusOK, upstreamReply: gcsFileReply,
			wantStatus: http.StatusOK, wantBody: gcsFileReply, wantForward: true,
			wantLog: "File uploaded", wantLogFile: "clip.mp4", wantLogURI: "gs://fusion-public/abc"},
		{name: "chunked body within the limit is forwarded", fileSize: 12, chunked: true, upstreamStatus: http.StatusOK, upstreamReply: gcsFileReply,
			wantStatus: http.StatusOK, wantBody: gcsFileReply, wantForward: true,
			wantLog: "File uploaded", wantLogFile: "clip.mp4", wantLogURI: "gs://fusion-public/abc"},
		{name: "body above MAX_REQUEST_BODY_MB is still forwarded", fileSize: 2 * mb, bodyLimitMB: 1, upstreamStatus: http.StatusOK, upstreamReply: gcsFileReply,
			wantStatus: http.StatusOK, wantBody: gcsFileReply, wantForward: true,
			wantLog: "File uploaded", wantLogFile: "clip.mp4", wantLogURI: "gs://fusion-public/abc"},
		{name: "upstream error reaches the caller unchanged", fileSize: 12, upstreamStatus: http.StatusBadRequest, upstreamReply: gcsFileRejected,
			wantStatus: http.StatusBadRequest, wantBody: gcsFileRejected, wantForward: true,
			wantLog: "File upload failed with upstream status 400"},
		{name: "fusion-gcs never answers", fileSize: 12, upstreamURL: "unreachable",
			wantStatus: http.StatusBadGateway, wantLog: noReplyLog},
		{name: "request to fusion-gcs cannot be built", fileSize: 12, upstreamURL: "invalid",
			wantStatus: http.StatusInternalServerError, wantLog: noReplyLog},
		{name: "Content-Length above MAX_FILE_UPLOAD_MB", fileSize: mb, limitMB: 1,
			wantStatus: http.StatusRequestEntityTooLarge},
		{name: "chunked body growing past MAX_FILE_UPLOAD_MB", fileSize: mb, chunked: true, limitMB: 1,
			wantStatus: http.StatusRequestEntityTooLarge},
		{name: "uploads not enabled without PPIO_FILE_UPLOAD_KEY", fileSize: 12, uploadKey: "-",
			wantStatus: http.StatusNotImplemented, wantContains: "not enabled"},
		{name: "invalid token", fileSize: 12, token: "not-a-token",
			wantStatus: http.StatusUnauthorized},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			harness.upstream.reset()
			harness.upstream.respond = func(w http.ResponseWriter, _ int, _ capturedRequest) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(testCase.upstreamStatus)
				_, _ = io.WriteString(w, testCase.upstreamReply)
			}
			controller.FusionGCSUploadURL = harness.upstream.URL + "/v1/files"
			switch testCase.upstreamURL {
			case "unreachable":
				closed := httptest.NewServer(http.NotFoundHandler())
				closed.Close()
				controller.FusionGCSUploadURL = closed.URL + "/v1/files"
			case "invalid":
				controller.FusionGCSUploadURL = "://fusion-gcs"
			}
			constant.PPIOFileUploadKey = fileUploadKey
			if testCase.uploadKey == "-" {
				constant.PPIOFileUploadKey = ""
			}
			constant.MaxFileUploadMB = 1024
			if testCase.limitMB > 0 {
				constant.MaxFileUploadMB = testCase.limitMB
			}
			constant.MaxRequestBodyMB = 128
			if testCase.bodyLimitMB > 0 {
				constant.MaxRequestBodyMB = testCase.bodyLimitMB
			}
			token := relayTestToken
			if testCase.token != "" {
				token = testCase.token
			}
			contentType, body := multipartUpload(t, testCase.fileSize)
			var before model.Token
			require.NoError(t, model.DB.First(&before, harness.tokenID).Error)
			var lastLog int
			require.NoError(t, model.LOG_DB.Model(&model.Log{}).Select("COALESCE(MAX(id), 0)").Scan(&lastLog).Error)

			var requestBody io.Reader = bytes.NewReader(body)
			if testCase.chunked {
				// A reader of unknown length makes the client send the body chunked.
				requestBody = io.MultiReader(bytes.NewReader(body))
			}
			request, err := http.NewRequest(http.MethodPost, harness.gateway.URL+"/v1/files", requestBody)
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Content-Type", contentType)
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			defer response.Body.Close()
			received, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			harness.waitIdle(t)

			assert.Equal(t, testCase.wantStatus, response.StatusCode, string(received))
			if testCase.wantBody != "" {
				assert.Equal(t, testCase.wantBody, string(received))
				assert.Equal(t, "application/json; charset=utf-8", response.Header.Get("Content-Type"))
			}
			if testCase.wantContains != "" {
				assert.Contains(t, string(received), testCase.wantContains)
			}
			var after model.Token
			require.NoError(t, model.DB.First(&after, harness.tokenID).Error)
			assert.Equal(t, before.RemainQuota, after.RemainQuota, "uploads are free")

			var logs []model.Log
			require.NoError(t, model.LOG_DB.Where("id > ?", lastLog).Find(&logs).Error)
			if testCase.wantLog == "" {
				assert.Empty(t, logs, "a rejected upload writes no log")
			} else if assert.Len(t, logs, 1) {
				record := logs[0]
				assert.Equal(t, 100, record.Type, "the file upload log type")
				assert.Equal(t, 0, record.Quota)
				assert.Equal(t, harness.userID, record.UserId)
				assert.Equal(t, "provider-relay", record.Username)
				assert.Equal(t, harness.tokenID, record.TokenId)
				assert.Equal(t, testCase.wantLog, record.Content)
				assert.NotEmpty(t, record.RequestId)
				upload := gjson.Get(record.Other, "file_upload")
				assert.Equal(t, int64(len(body)), upload.Get("size_bytes").Int(), record.Other)
				assert.Equal(t, testCase.wantLog == "File uploaded", upload.Get("succeeded").Bool(), record.Other)
				assert.Equal(t, int64(testCase.upstreamStatus), upload.Get("upstream_status").Int(), record.Other)
				assert.Equal(t, testCase.wantLogFile, upload.Get("display_name").String(), record.Other)
				assert.Equal(t, testCase.wantLogURI, upload.Get("uri").String(), record.Other)
			}

			// The multipart boundary tells this case's requests from late
			// arrivals of an earlier, aborted one.
			var forwarded []capturedRequest
			for _, captured := range harness.upstream.captured() {
				if captured.Header.Get("Content-Type") == contentType {
					forwarded = append(forwarded, captured)
				}
			}
			if !testCase.wantForward {
				if !testCase.chunked {
					assert.Empty(t, forwarded, "fusion-gcs must not be contacted")
				}
				return
			}
			require.Len(t, forwarded, 1)
			assert.Equal(t, http.MethodPost, forwarded[0].Method)
			assert.Equal(t, "/v1/files", forwarded[0].URL)
			assert.True(t, bytes.Equal(body, []byte(forwarded[0].Body)), "the body reaches fusion-gcs byte for byte")
			assert.Equal(t, contentType, forwarded[0].Header.Get("Content-Type"))
			assert.Equal(t, "Bearer "+fileUploadKey, forwarded[0].Header.Get("Authorization"))
			assert.False(t, strings.Contains(strings.Join(forwarded[0].Header.Values("Authorization"), ","), relayTestToken))
			if !testCase.chunked {
				assert.Equal(t, int64(len(body)), forwarded[0].ContentLength)
			}
		})
	}

	// Upload records count toward neither consume statistics nor the quota
	// data behind dashboards and data export.
	stat, err := model.SumUsedQuota(0, 0, 0, "", "provider-relay", "", 0, "")
	require.NoError(t, err)
	assert.Equal(t, model.Stat{}, stat)
	var quotaData int64
	require.NoError(t, model.DB.Model(&model.QuotaData{}).Count(&quotaData).Error)
	assert.Zero(t, quotaData)

	// Upload records stay out of the log export and the statement unless the
	// file upload type is asked for.
	export := func(handler gin.HandlerFunc, query string) []string {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodGet, "/api/log/export?"+query, nil)
		ctx.Set("id", harness.userID)
		ctx.Set("role", common.RoleRootUser)
		handler(ctx)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		return strings.Split(strings.TrimSpace(strings.TrimPrefix(recorder.Body.String(), "\ufeff")), "\n")
	}
	// The log export ends with a result line, the statement starts with a header.
	assert.Len(t, export(controller.ExportAllLogs, ""), 1, "all types")
	assert.Len(t, export(controller.ExportLogStatement, ""), 1, "all types")
	assert.Greater(t, len(export(controller.ExportAllLogs, "type=100")), 1, "the file upload type")
	assert.Greater(t, len(export(controller.ExportLogStatement, "type=100")), 1, "the file upload type")

	// The other file routes stay unimplemented.
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/v1/files"},
		{http.MethodDelete, "/v1/files/files-abc"},
		{http.MethodGet, "/v1/files/files-abc/content"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			request, err := http.NewRequest(route.method, harness.gateway.URL+route.path, nil)
			require.NoError(t, err)
			request.Header.Set("Authorization", "Bearer "+relayTestToken)
			response, err := http.DefaultClient.Do(request)
			require.NoError(t, err)
			defer response.Body.Close()
			received, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			assert.Equal(t, http.StatusNotImplemented, response.StatusCode)
			assert.Contains(t, string(received), "api_not_implemented")
		})
	}
}
