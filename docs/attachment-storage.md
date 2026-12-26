# 工作项附件与文件平台

## 部署和切换

1. 停止旧 API 与旧附件清理任务。为新基线准备**新的空 PostgreSQL 17 数据库**，按[仓库说明](../README.md)执行 `ones migrate` 和运行时授权。旧库校验和不兼容，本次没有回填或双写。迁移命令不会清空已有库。
2. 为开发环境准备独立的 MinIO 私有桶。禁止匿名访问，关闭版本控制，设置下文两条生命周期规则。重建数据库不会处理旧桶，须单独核对旧数据归属，不得依据空库批量删除对象。
3. 配置 `ones serve` 和独立的 `ones run-file-jobs`，指向同一数据库和存储桶。只启用内联工作流任务仍需单独启动文件任务。未配置驱动时，API 的文件操作返回 `503 multipart_unavailable`，文件任务无法启动。旧 `local` 驱动及项目级附件申请、确认两个 POST 已移除。
4. 验收时上传一份文件，等待校验完成，挂入可读字段，取签下载并核对原始字节。解绑后停止签发新链接，确认宽限期过去且后台任务完成后用量恢复。

### 配置

| 环境变量 | 用途或默认值 |
| --- | --- |
| `ONES_FILESTORE_DRIVER` | `s3`，开发环境也使用支持分片校验的 MinIO |
| `ONES_FILESTORE_S3_REGION`、`ONES_FILESTORE_S3_BUCKET` | 签名区域和专用私有桶 |
| `ONES_FILESTORE_S3_ENDPOINT` | 后端访问地址。AWS S3 可省略 |
| `ONES_FILESTORE_S3_PUBLIC_ENDPOINT` | 签名中的客户端可达地址，与后端地址相同时可省略。公网须用 HTTPS，回环可用 HTTP |
| `ONES_FILESTORE_S3_PATH_STYLE` | 路径式寻址的 MinIO 设为 `true` |
| `ONES_FILESTORE_S3_ACCESS_KEY_ID`、`ONES_FILESTORE_S3_SECRET_ACCESS_KEY`、`ONES_FILESTORE_S3_SESSION_TOKEN` | 可选的静态密钥对和会话令牌。省略时使用 AWS SDK 凭据链 |
| `ONES_FILES_MAX_BYTES` | 单件默认 20 GiB，21474836480 字节 |
| `ONES_FILES_PROJECT_BYTES` | 每项目原件默认 100 GiB，107374182400 字节 |
| `ONES_FILES_DERIVED_BYTES` | 每项目派生物默认 50 GiB，53687091200 字节。本阶段普通附件只保存原件 |
| `ONES_FILES_UPLOAD_TTL` | 新会话从申请到挂载的有效期，默认 `24h`。Go 时长须大于零且不超过 `168h`，精度向上取整至微秒 |
| `ONES_FILES_VERIFY_MIN_BYTES_PER_SECOND` | 整件校验时按持续回读吞吐估算时限，正整数字节每秒，默认 `10485760`（10 MiB/s） |

三个上限都使用正整数字节。各 API 实例应使用一致的值。下调只影响新申请，已有预留仍可完成。项目原件配额包含已绑定用量和待完成、待绑定、待清理的预留。创建时按项目串行预留，挂载时转入已用。每项目最多 200 个活跃上传，同一主体最多 20 个，计入已验证未消费的会话后每项目最多 5000 个。

[后台导出](arch/background-jobs.md)的文件也写入派生目录，保留 24 小时，不计入上述用量。每人每项目最多保留 20 个，单个不超过 50 MiB。`ones run-workflow-jobs`（或内联运行流程任务的 `ones serve`）须配置同一存储，否则导出会一直排队。

桶权限按进程分配。流程任务需要列举、写入和删除 `derived/` 下的对象。API 需要列举已上传分片、签发指定分片写入和原件读取请求。文件任务需要按键列举未完成上传、发起、合并与中止分片上传，读取和删除对象，设置及移除对象标签。授予相应范围内的 `ListBucket`、`ListBucketMultipartUploads`、`ListMultipartUploadParts`、`AbortMultipartUpload`、`PutObject`、`GetObject`、`DeleteObject`、`PutObjectTagging` 和 `DeleteObjectTagging`。如启用 KMS，请同步配置相应密钥权限。

浏览器直传只允许受信站点的 PUT 与 GET，允许签发的校验头，暴露 `ETag` 和 `X-Amz-Checksum-Sha256`。反向代理需保留签名路径和 Host，禁止缓存，日志须排除签名、凭据、URL 查询串和正文。

### 桶生命周期与时限变更

`ones file-lifecycle` 从 `ONES_DATABASE_URL` 指定的数据库读取未过期、未绑定且仍可用的会话。它取现有会话最长原始有效期与新配置的较大值，向上取整至天后再加一天，输出 [S3 生命周期配置](https://docs.aws.amazon.com/cli/latest/reference/s3api/put-bucket-lifecycle-configuration.html)。例如 `96h` 至少保留 5 天。两条规则仅作用于专用桶的 `files/` 前缀，一条中止未完成的 MPU，一条清除仍带 `aster-upload=pending` 标签的对象。应用进程无需修改桶策略的权限。

以下命令使用具备桶管理权限的 AWS CLI 凭据。MinIO 可用 `AWS_ENDPOINT_URL` 指定端点。先核对桶名与数据库，备份已有规则。`put-bucket-lifecycle-configuration` 会替换全部规则，其他规则须先合并并检查是否会提前清除上传。

```sh
set -eu
export ONES_FILES_UPLOAD_TTL=96h
ones file-lifecycle > lifecycle.json
aws s3api put-bucket-lifecycle-configuration --bucket "$ONES_FILESTORE_S3_BUCKET" \
  --lifecycle-configuration file://lifecycle.json
aws s3api get-bucket-lifecycle-configuration --bucket "$ONES_FILESTORE_S3_BUCKET"
```

延长时先确认桶规则已生效，再部署新配置。缩短时先让所有 API 实例停止接受旧时限的申请，再生成并应用规则。旧会话沿用创建时的 `expiresAt`，全部过期或完成后可再次生成以缩短保留期。切换数据库时须先在旧库执行推导，或新建独立桶。

## 客户端流程

以下地址均相对 `/open/v1/projects/{projectId}/`。字段及错误见 [OpenAPI](../api/openapi.yaml)。上传要求项目写权。应用还需要 `work_items:write`，撤销后重新授予的安装不能继续使用旧会话。普通 agent 成员令牌只允许读取已挂载附件，仍须满足记录和字段读取权限。查询上传状态需要项目写权，因此与发起、签片、完成和取消上传一样，不向该令牌开放。

1. 以 `Idempotency-Key` 请求 `POST file-uploads`，提交单段 `fileName`、正整数 `sizeBytes` 和整件小写十六进制 `sha256`。收到 202 后保存 `id`。同键同参可重试，换参返回 409。批量入口 `POST file-uploads:batch` 每次最多 100 项，每项携带 `clientId` 和 `idempotencyKey`，逐项结算。
2. 轮询 `GET file-uploads/{id}` 至 `uploading`。按服务器的 `partBytes` 切分，通常为 16 MiB。片号从 1 连续递增，仅末片允许更短。大文件会自动增大分片，最多 10000 片，每片最多 1 GiB。小文件也使用单片 MPU。
3. `POST file-uploads/{id}:sign-parts` 每次提交至多 16 组 `number` 和小写十六进制 `sha256`。用返回的 URL 和指定请求头直传原始分片字节。浏览器自动生成 `Content-Length`，须与签名一致。签名最长 15 分钟，且不超过会话剩余时间。同片重签须使用原摘要。续传、完成请求和幂等重放均不延长 `expiresAt`。
4. 断点续传时重新 GET，按 `parts` 核对存储回执，补传 `missingParts` 中的片号。`POST file-uploads/{id}:complete` 提交有序的 `number`、`etag` 清单，保留 ETag 原值。收到 202 后轮询 `sealing → verifying → verified`。重放必须使用同一清单。合并成功后由独立任务逐字节计算整件 SHA-256 并移除 pending 标签。
5. 将已验证的 ID 作为字符串放入工作项附件字段并提交。每个字段最多 20 个不同 ID，顺序由字段数组决定。绑定和业务写入同时提交，失败时仍可在过期前重试。仅重排无需重复上传。取消未绑定上传使用 `DELETE file-uploads/{id}`。
6. `GET records/{recordId}/attachments/{attachmentId}` 校验活跃记录、字段可见性、附件数组和实际挂载关系。使用 `download` 中的签名下载，链接最长有效 60 秒。下载按 `application/octet-stream` 附件处理。失效或断线后重新取签。归档、软删除保留绑定，恢复后重新鉴权。

评论也可使用同一项目的上传会话。创建评论或回复时，`fileIds` 按显示顺序接受最多 10 个不同的已验证 ID。修改评论时省略该参数会保留原附件，传入空数组则全部移除。评论附件独立于工作项字段，使用同一下载地址，只有能读到该评论的成员可以取签。已归档工作项中的评论附件仍可下载。移除附件或删除评论后停止取签，按相同的宽限期清理。

## 故障处理

文件任务按[后台任务契约](arch/background-jobs.md)持有租约。会话停在 `opening` 时检查进程和列举 MPU 权限，停在 `verifying` 时检查对象读取带宽与移标权限。重新接手时按精确对象键恢复已发起的 MPU，合并回执丢失时核对成件并再次校验整件。仅校验通过的文件可挂载。

取消、过期、摘要不匹配或存储重试耗尽的会话进入 `discarding`。从字段移除附件也会进入该状态，至少等待 120 秒再开始清理，覆盖旧签名窗口和在途宽限。清理任务中止遗留 MPU、删除对象并确认不存在，再将状态改为 `discarded` 并只退还一次额度。技术失败连续四次后查看 `background_job_leases` 中相应队列的死信，排查桶权限、网络与对象状态。清理失败时保留账目，禁止直接清零用量。

文件进程启动时及每 24 小时执行 `file_reconcile`。逐页扫描原件与未完成 MPU，核对数据库配额。MinIO 精确查键覆盖到每个会话的 `expiresAt` 后一个扫描周期，补足前缀列举 MPU 时的漏项。仅对已有归属记录的重复 MPU 或已回收后迟到的文件补做清理。无归属记录的对象只告警，不自动删除。库外失联的未完成 MPU 依靠桶生命周期中止。

每次整件校验从认领起计算预算，字节数除以最低回读吞吐，向上取整至秒并加 30 秒，再以会话到期时刻为限。按默认吞吐，50 GiB 的预算是 5150 秒，小于 10 MiB 的文件只有 31 秒。心跳不顺延截止时间。`ONES_WORKER_ATTEMPT_TIMEOUT` 不控制整件校验，其他队列和停机预算仍按原配置执行。请按实际可持续的单任务吞吐设置最低值，给传片、排队、重试和业务挂载预留时间。

以下只读查询用于对账。正常结果为空，出现差异应保留现场核查，避免直接依据差额改账。

```sql
SELECT q.tenant_id, q.project_id
FROM file_quotas q LEFT JOIN file_uploads u USING (tenant_id, project_id)
GROUP BY q.tenant_id, q.project_id, q.reserved_bytes, q.used_bytes
HAVING q.reserved_bytes <> coalesce(sum(u.size_bytes) FILTER (WHERE u.charge = 'reserved'), 0)
    OR q.used_bytes <> coalesce(sum(u.size_bytes) FILTER (WHERE u.charge = 'used'), 0);
```

## 契约测试

将 `ONES_FILESTORE_TEST_S3_ENDPOINT`、`ONES_FILESTORE_TEST_S3_ACCESS_KEY` 和 `ONES_FILESTORE_TEST_S3_SECRET_KEY` 指向独立临时 MinIO，执行 `go test -tags minio -count=1 -run '^TestMinIOAttachmentContract$' ./internal/data/filestore`。测试创建独立桶，覆盖分片续传、篡改拒绝、合并响应丢失、整件校验、下载链接真实到期和删除。使用与 CI 一致的 [MinIO 版本](https://github.com/minio/minio/commit/0d7408fc9969caf07de6a8c3a84f9fbb10a6739e)。

若同时配置了隔离的 `ONES_TEST_DATABASE_URL`，执行 `go test -tags minio -count=1 -run '^TestMultipartRecordOnPostgresAndMinIO$' ./internal/server`。该用例通过工作项服务挂载真实的单片和多片文件，下载比对内容，再移除其中一个，核对存储对象和数据库计费。CI 在同一临时 MinIO 实例中执行这两项测试，每个用例各用一个新桶。
