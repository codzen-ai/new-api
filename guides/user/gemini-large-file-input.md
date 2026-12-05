# Gemini 大文件输入指南

面向终端用户。本文说明如何先把大的音频、视频文件上传到本站，再在原生 Gemini 请求里引用它，让 Gemini 分析超过 100 MB 的文件。

## 目录

- [什么时候需要](#什么时候需要)
- [开始之前](#开始之前)
- [调用流程](#调用流程)
- [上传文件](#上传文件)
- [在 Gemini 请求里引用文件](#在-gemini-请求里引用文件)
- [限制](#限制)
- [错误处理](#错误处理)
- [使用日志](#使用日志)

## 什么时候需要

用 base64 内联（`inlineData`）传文件时，Gemini 单次请求最多 100 MB。文件更大时，先用 `POST /v1/files` 上传，拿到一个 `gs://` 开头的文件地址，再在请求的 `fileData.fileUri` 里引用这个地址。单个文件最大 1 GB。

文件不到 100 MB 时，照常用 `inlineData` 内联即可，不需要上传。

## 开始之前

你需要两样东西：

| | 说明 |
|---|---|
| **接口地址** | 本站地址，例如 `https://your-site.com`。下文写作 `$BASE_URL` |
| **API 密钥** | 后台「令牌」页面创建，形如 `sk-xxxxxxxx`。下文写作 `$API_KEY` |

上传用的就是平时调用模型的令牌，不需要另外申请凭证；令牌的模型限制不影响上传。

```bash
export BASE_URL="https://your-site.com"
export API_KEY="sk-你的令牌"
```

## 调用流程

```
上传文件  POST  $BASE_URL/v1/files
分析文件  POST  $BASE_URL/v1beta/models/{模型}:generateContent
```

### 第一步：上传文件

```bash
curl -X POST "$BASE_URL/v1/files" \
  -H "Authorization: Bearer $API_KEY" \
  -F "file=@/path/to/meeting.mp4" \
  -F "display_name=meeting.mp4"
```

返回的 `uri` 就是文件地址，返回格式见[上传文件](#上传文件)。先把它记下来：

```bash
export FILE_URI="返回的 uri，形如 gs://..."
```

### 第二步：在 Gemini 请求里引用

把 `uri` 填进 `fileData.fileUri`，`mimeType` 填文件类型：

```bash
curl -X POST "$BASE_URL/v1beta/models/gemini-3-flash-preview:generateContent" \
  -H "x-goog-api-key: $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "contents": [{
      "role": "user",
      "parts": [
        {"fileData": {"mimeType": "video/mp4", "fileUri": "'"$FILE_URI"'"}},
        {"text": "总结这段视频的主要内容"}
      ]
    }]
  }'
```

模型名以本站「模型广场」为准。

## 上传文件

### 请求

`POST /v1/files`，请求体是 `multipart/form-data`：

| 字段 | 说明 |
|---|---|
| `file` | 要上传的文件 |
| `display_name` | 文件的显示名，会出现在返回的 `displayName` 和使用日志里 |

鉴权只认 `Authorization: Bearer $API_KEY` 头。

本站不解析也不改动请求体，原样转发，所以 `curl -F` 或任何标准的 multipart 客户端都可以用。

### 返回

上传成功返回 `200` 和文件信息：

```json
{
  "name": "files/abc",
  "displayName": "meeting.mp4",
  "mimeType": "video/mp4",
  "sizeBytes": "734003200",
  "createTime": "2026-12-05T00:00:00Z",
  "expirationTime": "2026-12-06T00:00:00Z",
  "uri": "gs://fusion-public/abc",
  "state": "ACTIVE"
}
```

| 字段 | 说明 |
|---|---|
| `uri` | 文件地址，在 Gemini 请求的 `fileData.fileUri` 里引用它 |
| `mimeType` | 文件类型，在 Gemini 请求的 `fileData.mimeType` 里填它 |
| `expirationTime` | 过期时间，过期后文件不可再用 |
| `sizeBytes` | 文件字节数（字符串） |
| `name`、`displayName`、`createTime`、`state` | 文件名、显示名、上传时间、状态 |

文件存储服务拒绝上传时，它的状态码、`Content-Type` 和返回内容原样交给你，便于判断是文件的问题还是服务的问题。

## 在 Gemini 请求里引用文件

- 只支持**原生 Gemini 格式**：`POST /v1beta/models/{模型}:generateContent`（流式用 `:streamGenerateContent`）。鉴权可以用 `x-goog-api-key` 头、`?key=` 查询参数或 `Authorization: Bearer` 头。
- 一个 `part` 写成 `{"fileData": {"mimeType": "...", "fileUri": "gs://..."}}`，可以和文本 `part` 放在同一条消息里。
- **OpenAI 格式（`/v1/chat/completions`）不支持 `gs://` 地址**：本站会把它当作普通链接去下载，请求会失败。
- 分析请求按 Gemini 实际消耗的 token 计费，跟其他 Gemini 请求一样。

## 限制

| 项目 | 说明 |
|---|---|
| 单文件大小 | 最大 1 GB（按整个上传请求体计算，multipart 的字段和分隔符也算在内，所以文件本身要略小于 1 GB）。本站可能调整这个上限，超过时返回 `413`，提示里写有当前上限 |
| 上传时长 | 一次上传要在 30 分钟内完成 |
| 有效期 | 上传后 24 小时过期，自动清理 |
| 删除、查询、列出 | 不支持：`GET /v1/files`、`DELETE /v1/files/{id}`、`GET /v1/files/{id}/content` 返回 `501` |
| 调用格式 | 只支持原生 Gemini 格式 |
| 费用 | 上传不收费，不扣额度 |

超过上限的请求，如果带了 `Content-Length`，会在开始传输前直接返回 `413`；分块传输（没有 `Content-Length`）时，传到超过上限的那一刻中止并返回 `413`。

## 错误处理

本站自己产生的错误是 OpenAI 格式：

```json
{
  "error": {
    "message": "The file exceeds the upload limit of 1024 MB (request id: 20261205080102123456789a1b2c3d4e5f6g7h8)",
    "type": "new_api_error",
    "code": "file_too_large"
  }
}
```

| 状态码 | `code` | 原因 |
|---|---|---|
| `401` | | 令牌无效 |
| `403` | | 账户被禁用、当前 IP 不在令牌的 IP 限制内，或令牌指定的分组不可用 |
| `413` | `file_too_large` | 文件超过上传上限 |
| `429` | | 触发本站限流：每次上传计为一次模型请求 |
| `500` | `do_request_failed` | 本站内部错误，稍后重试 |
| `501` | `file_upload_disabled` | 本站未启用文件上传 |
| `502` | `do_request_failed`、`read_response_body_failed` | 文件存储服务暂时不可用，稍后重试 |
| 其他 | | 文件存储服务返回的错误，原样透传 |

`message` 按你的语言返回，末尾带请求 ID，联系客服时请附上。

## 使用日志

每次转发给文件存储服务的上传，无论成功、被拒绝还是没有应答，都会在「使用日志」里留一条「文件上传」类型的记录，金额为 0。在类型筛选里选「文件上传」可以只看这些记录。详情里有：

- 文件名（成功时）
- 大小：整个上传请求体的字节数，比文件本身略大
- 文件地址（成功时，`gs://` 开头）
- 结果：「文件已上传」；被拒绝时是「文件上传失败，上游状态码 400」这样的失败原因；文件存储服务没有应答时（`502`）是「文件上传失败：文件存储服务没有响应」

本站在转发前就拒绝的请求（`401`、`403`、`413`、`429`、`501`）不留记录。

导出日志时，类型选「全部类型」不包含文件上传记录；要导出它们，类型选「文件上传」。
