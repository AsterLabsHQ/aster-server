# 工作项附件存储

客户端先向 Aster 申请上传凭证，使用凭证把文件直接 PUT 到存储，再向 Aster 确认。确认时以存储提供的对象长度、内容类型和 SHA-256 为准。上传凭证有效期为 15 分钟，已确认附件的首次绑定窗口为 24 小时，单个文件上限为 10 MiB。接口见 [OpenAPI](../api/openapi.yaml)。

每次申请下载时，Aster 都检查当前项目权限、工作项可见性、附件字段读取权限及当前绑定。已签发的下载链接最长有效 60 秒，开始传输后允许完成。链接到期后发起新请求或断线重连，都需要再次申请。签发接口和对象响应禁止缓存，反向代理和访问日志也应排除签名 URL 的查询参数。

移除字段中的一个附件会登记解绑时间，后台任务等下载凭证到期后删除对象并清除 PostgreSQL 元数据。项目、空间及工作项的软删除保留原有绑定，附件可随工作项恢复。未完成或未绑定的附件按到期时间回收。S3 兼容驱动将直传对象标记为 `aster-upload=pending`，确认事务锁住对应元数据行并成功去掉标签后，该对象才成为可绑定附件。到期扫描加上存储自身的标签生命周期，可以覆盖在签名过期前启动、数据库回收完成后才写入的请求。

## 配置

`serve`、`run-workflow-jobs`、`migrate` 使用同一套存储配置。外部运行工作流任务的部署也要给任务进程同一存储访问权限。未配置驱动时，申请上传、确认和签发下载链接返回 `attachment_storage_unavailable`。

| 环境变量 | 用途 |
| --- | --- |
| `ONES_FILESTORE_DRIVER` | `s3` 或 `local` |
| `ONES_FILESTORE_S3_REGION` | S3 签名区域 |
| `ONES_FILESTORE_S3_BUCKET` | Aster 专用私有桶 |
| `ONES_FILESTORE_S3_ENDPOINT` | 自建 S3 兼容服务的后端访问地址，AWS S3 可留空 |
| `ONES_FILESTORE_S3_PUBLIC_ENDPOINT` | 签名链接使用的客户端可达地址，与后端地址不同时设置。公网使用 HTTPS |
| `ONES_FILESTORE_S3_PATH_STYLE` | 采用路径式寻址的 MinIO 设置为 `true` |
| `ONES_FILESTORE_S3_ACCESS_KEY_ID`、`ONES_FILESTORE_S3_SECRET_ACCESS_KEY`、`ONES_FILESTORE_S3_SESSION_TOKEN` | 可选静态凭据，省略时使用 AWS SDK 的凭据链 |
| `ONES_FILESTORE_LOCAL_DIRECTORY` | 本地开发的持久目录，同一部署的迁移和服务使用同一目录 |
| `ONES_FILESTORE_LOCAL_BASE_URL` | 以 `/internal/filestore/` 结尾的访问地址，回环地址可用 HTTP |
| `ONES_FILESTORE_LOCAL_SIGNING_KEY` | 32 字节随机密钥的 Base64 编码 |

S3 或 MinIO 使用专用私有桶，关闭版本控制以便删除后释放对象占用。配置生命周期规则，将带 `aster-upload=pending` 标签的对象在一天后过期。运行凭据需要桶的 `ListBucket` 权限以及附件对象的 `GetObject`、`PutObject`、`DeleteObject`、`PutObjectTagging` 和 `DeleteObjectTagging` 权限。对象如使用 KMS 加密，还要给读取校验和及写入所需的 KMS 权限。浏览器直传时，桶的 CORS 需要允许站点来源、PUT 和 GET 方法，以及签发的头（例如 `Content-Type`、`If-None-Match`、`X-Amz-Checksum-Sha256`、`X-Amz-Tagging`）。浏览器根据原始文件体生成 `Content-Length`。

MinIO 可用 `mc ilm rule add ALIAS/BUCKET --tags 'aster-upload=pending' --expire-days 1` 配置该规则。AWS S3 配置同样的标签过滤与 1 天过期动作。

## 从 PostgreSQL 正文存储迁移

停掉旧 API 和写入进程，配置好对象桶或本地目录，再用迁移角色执行 `ones migrate`。使用同一存储后端重试失败的迁移。迁移按稳定对象键搬运历史文件，校验长度、类型和摘要，确认全部完成后删除原正文列。存量附件 ID、已有绑定及历史回收站数据继续可用。大数据量迁移需要为 `ONES_MIGRATION_TIMEOUT` 留足复制和校验时间。删除列后的 PostgreSQL 旧磁盘占用在后续表重写中释放。

## 测试

`go test -tags minio -run '^TestMinIOAttachmentContract$' ./internal/platform/filestore` 会创建独立测试桶。通过 `ONES_FILESTORE_TEST_S3_ENDPOINT`、`ONES_FILESTORE_TEST_S3_ACCESS_KEY` 和 `ONES_FILESTORE_TEST_S3_SECRET_KEY` 指向临时 MinIO。用例包含真实 60 秒到期。CI 从 [固定的 MinIO 官方提交](https://github.com/minio/minio/commit/0d7408fc9969caf07de6a8c3a84f9fbb10a6739e) 构建隔离测试实例。
