# Gemini 大文件输入：管理员说明

面向管理员。这份文档说明 Gemini 大文件输入是怎么构成的、要配置什么、有哪些运维约定。

终端用户看的文档是 [gemini-large-file-input.md](../user/gemini-large-file-input.md)，那份刻意不提上游厂商。这份是内部文档，会直说。

## 构成

Gemini 用 `inlineData` 内联文件时单次请求最多 100 MB。更大的音视频走两步：

1. **上传**：调用方 `POST /v1/files`（multipart，字段 `file`、`display_name`），网关把请求体原样转发到 PPIO 的文件存储服务 fusion-gcs（`https://gcs-share.novita.ai/v1/files`，写死在 `controller/file_upload.go` 的 `FusionGCSUploadURL`），再把 fusion-gcs 的状态码、`Content-Type` 和返回内容原样交给调用方。得到的 GCS file 地址形如 `gs://fusion-public/...`，24 小时后过期，单文件最大 1 GB。
2. **分析**：调用方用原生 Gemini 格式 `POST /v1beta/models/{模型}:generateContent`，在 `fileData.fileUri` 里引用 `gs://` 地址。请求按普通 Gemini 请求选渠道，落到 PPIO 的 Gemini 渠道（Base URL `https://api.novita.ai/gemini`），PPIO 的 Gemini 直接读 fusion-gcs 上的文件。这一步没有新代码，按 token 正常计费。

上传这一步的要点：

- 只挂令牌鉴权（`TokenAuth`）和模型请求限流（`ModelRequestRateLimit`），**不经过选渠道**（`Distribute` 会把整个请求体读进缓存找模型名），所以不检查令牌的模型白名单，也不用在后台建渠道。令牌鉴权本身的检查照旧：令牌指定了分组时，这个分组必须是用户可用、且仍在分组倍率里的分组，否则返回 403。
- 网关不解析 multipart，不缓存请求体，边读边转发：传 1 GB 文件不占 1 GB 内存或磁盘，也不受 `MAX_REQUEST_BODY_MB` 限制。请求带 `Content-Encoding` 时网关不解压，原样带给 fusion-gcs，大小上限按压缩后的字节算。
- 调用方的鉴权头被替换成 `Authorization: Bearer {PPIO_FILE_UPLOAD_KEY}`，调用方看不到这个 key。
- 网关调 fusion-gcs 用单独的 HTTP 客户端，整个请求超时 30 分钟，不套用转发模型请求的超时设置。
- 上传不收费、不扣额度，不限同时上传数。启用了模型请求限流时，每次上传按一次模型请求计入该用户（或配置了独立限流的分组）的计数，超限返回 429。没有删除、查询、列出：`GET /v1/files`、`DELETE /v1/files/:id`、`GET /v1/files/:id/content` 返回 501。

## 配置

### 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `PPIO_FILE_UPLOAD_KEY` | 空 | 上传到 fusion-gcs 用的 PPIO key。为空时 `POST /v1/files` 返回 501（`file_upload_disabled`，“本站未启用文件上传”），不会用空 key 调上游 |
| `MAX_FILE_UPLOAD_MB` | `1024` | 单次上传请求体的上限，单位 MiB，按整个 multipart 请求体计算。`Content-Length` 超限时直接 413，不调上游；分块传输时边读边计数，超限即中止并返回 413 |

改完要重启网关。

### traefik 读超时

traefik v3 的 entrypoint 默认 `readTimeout` 是 60 秒，包括读完整个请求体，大文件上传会被切断。在 `codzen-ai/codzen-deployment` 给 `websecure` 入口加上：

```yaml
entryPoints:
  websecure:
    transport:
      respondingTimeouts:
        readTimeout: 30m
```

这是静态配置，改完要重启 traefik。30 分钟跟网关调 fusion-gcs 的超时一致。staging 先改，验证通过后再改生产。以后入口换成 ALB 时，ALB 的请求超时也要同样配置。

## 运维约定：这些 Gemini 模型只挂 PPIO 渠道

带 `gs://` 地址的分析请求必须落到 PPIO 渠道，其他上游读不到 fusion-gcs 的文件。网关目前不识别 `gs://` 地址，选渠道时不会特意选 PPIO，所以靠约定保证：**用户可能拿来分析 GCS file 的 Gemini 模型，只挂 PPIO 渠道，不要再挂别的上游渠道。**

生产上目前每个 Gemini 模型都只有 PPIO 渠道（204、205）在服务。新增 PPIO Gemini 渠道时，用模型重定向把对外模型名映射到 PPIO 的模型名，例如 `gemini-3-flash-preview → pa/gemini-3-flash-preview`。

OpenAI 格式（`/v1/chat/completions`）不支持 `gs://`：网关会把它当 URL 下载，然后报错。这一点不改。

## 日志类型 100：文件上传

每次转发给 fusion-gcs 的上传写一条类型 100 的日志，无论 fusion-gcs 返回 2xx、上游错误还是没有应答（`model.LogTypeFileUpload`，fork 自己的日志类型从 100 编号，见 [ADR-0004](../../docs/adr/0004-fork-log-types-start-at-100.md)）：

- `quota` 为 0；不受消费日志开关影响，关掉也照样记录。
- 内容是 “File uploaded”、“File upload failed with upstream status 400”，或 fusion-gcs 没有应答时的 “File upload failed: the file storage service did not reply”，按查看者语言显示。
- `other.file_upload` 记 `size_bytes`（整个 multipart 请求体的字节数，比文件略大）、`succeeded`（fusion-gcs 是否返回 2xx）、`upstream_status`（fusion-gcs 的状态码），成功时再记 `display_name` 和 `uri`。失败时没有文件名，因为网关不解析 multipart。
- fusion-gcs 没有应答（网络错误、超时或读不完返回内容，调用方收到 502；网关构造请求失败时是 500）时没有 `upstream_status`，`size_bytes` 取请求的 `Content-Length`，分块传输时取已经读到的字节数。
- 不写记录的情况：401、403、413、429、501，这些请求在转发前就被拒绝。
- 不计入消费统计、RPM/TPM、额度看板（`quota_data`）。使用日志列表在“全部类型”下照常列出这些记录；日志导出和对账单导出在“全部类型”下不包含它们，类型选“文件上传”时才导出，金额为 0。

在使用日志里按类型“文件上传”筛选，管理员看全部用户，普通用户看自己的。
