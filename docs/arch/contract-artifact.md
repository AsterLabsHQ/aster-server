# HTTP、权限与事件契约制品

[发布工作流](../../.github/workflows/contract.yml)在每次推送到 `master` 时构建同一个提交的三份契约。仓库为 `ghcr.io/asterlabshq/aster-server-contract`。`sha-<40 位小写提交 SHA>` 标记候选制品，可能尚未通过校验。`master` 指向最近一次验证通过并发布的制品。标签可能移动，消费方只锁定已发布的 OCI manifest 的 `sha256:<64 位小写十六进制>` 摘要。

## OCI 1.1 清单

`artifactType` 固定为 `application/vnd.asterlabs.contract.v1`，config 使用 `application/vnd.oci.empty.v1+json` 空描述符。五层各存一个文件的原始字节，不打 tar 包。每层的 `org.opencontainers.image.title` 为文件名，顺序和媒体类型如下。

| 顺序 | title | mediaType |
| --- | --- | --- |
| 1 | `manifest.json` | `application/json` |
| 2 | `openapi.yaml` | `application/yaml` |
| 3 | `permissions.json` | `application/json` |
| 4 | `events.json` | `application/json` |
| 5 | `diff.json` | `application/json` |

OCI manifest 的 `org.opencontainers.image.source` 为 `https://github.com/AsterLabsHQ/aster-server`，`org.opencontainers.image.revision` 为完整提交 SHA，`org.opencontainers.image.created` 为 Git 提交者时间转成的 RFC 3339 UTC 时间，末尾为 `Z`。显式指定时间可避免 ORAS 写入构建时钟。

## 文件格式

[打包入口](../../cmd/contractpack/main.go)直接读取权限和事件目录，[打包库](../../tools/contractpack)负责排序、计算差异、编码和校验。四个 JSON 文件统一使用无 BOM 的 UTF-8，所有对象的键按字典序排列，缩进两个空格，换行用 LF，文件末尾保留一个换行。嵌套 JSON Schema 也遵守这一规则。

### manifest.json

| 字段 | 类型 | 取值 |
| --- | --- | --- |
| `schemaVersion` | integer | 当前为 `1`，结构出现不兼容变化时递增 |
| `repository` | string | `AsterLabsHQ/aster-server` |
| `commit` | string | 与 revision 相同的 40 位小写十六进制提交 SHA |
| `committedAt` | string | 与 created 相同的 RFC 3339 UTC 时间 |
| `eventVersion` | integer | 等于 `events.json` 的 `version` |
| `files` | object | 仅含 `openapi.yaml`、`permissions.json`、`events.json`、`diff.json`，每个值为对应文件的 64 位小写十六进制 SHA-256，无算法前缀 |
| `previousDigest` | string 或 null | 上一版 master 的 OCI manifest 摘要，带 `sha256:` 前缀，首版为 `null` |
| `tools` | object | `contractpack` 取完整提交 SHA，`oasdiff`、`oras`、`go` 分别记录版本字符串 |

`manifest.json` 自身由 OCI 第一层的摘要覆盖。计算摘要时直接读取文件字节，解析后重新序列化可能改变摘要。

### 契约内容

- `openapi.yaml` 原样复制 [api/openapi.yaml](../../api/openapi.yaml)，保留空白和换行。
- `permissions.json` 为非空字符串数组。与[权限文档](../../internal/server/permissions_document.go)共用 [authz.Permissions()](../../internal/biz/authz/permissions.go)，取每项的 `ID()`，按字节序升序排列并去重。只收录权限 ID。将来添加描述需升级结构版本。
- `events.json` 的 `events` 按 `name` 升序排列，每项取自 [event.EventCatalog()](../../internal/biz/event/catalog.go)。`Type` 映射为 `name`，保留事件自身的 `schemaVersion`、订阅要求 `requiredScope` 和完整 JSON Schema `dataSchema`。沿 `properties` 和 `items` 递归规范化各节点的 `required` 集合，按字段名升序去重，省略空集合。

事件目录的 `version` 首版为 `1`。后续打包时与上一版制品比较规范化后的整个 `events` 数组。相同则沿用上一版的 `version`，不同则加 1，一次发布有多处变化也只加 1。仅调整必填字段顺序不会升版。单个事件的 `schemaVersion` 由事件目录源代码定义，按[事件契约](../../api/events.md)独立演进。修改说明或增加可选字段会提升目录版本，可以保持逐事件版本不变。修改逐事件版本也会提升目录版本。

### 对象闭合与整份写回

HTTP 响应中的闭合对象表示客户端会整份写回的文档，包括其中的嵌套对象。客户端读出后可能重新提交整份配置，旧客户端遇到新字段时可能拒绝文档或在保存时丢失该字段。只在响应中出现的对象保持开放，消费者应忽略未知字段。

[契约测试](../../api/contract_test.go)和差异报告[共用遍历逻辑](../../tools/contractpack/objects.go)。从每个操作的请求体和响应的各媒体类型出发，解析本地 `$ref`，沿 `properties`、`items`、`prefixItems`、映射值 schema 和 `allOf`、`oneOf`、`anyOf` 递归。参数不参与判定。仅约束声明了 `properties` 的对象。每条请求路径都须闭合，共用组件以请求要求为准。自由对象和仅指定值类型的映射保留原有语义。

对象可自行声明 `additionalProperties: false` 或 `unevaluatedProperties: false`。组合成员可由外层的 `unevaluatedProperties: false` 统一闭合，这样不同成员可以声明同一对象的不同字段。直接引用可在 `$ref` 同级闭合。进入属性、数组元素或映射值后重新判断。

公开事件 `dataSchema` 的对象在各层均开放，包括数组中的对象。按[事件契约](../../api/events.md)，同一事件版本可增加可选字段，消费者须忽略各层未知字段。下面是一条事件的结构示例。

```json
{
  "events": [
    {
      "dataSchema": {
        "properties": {
          "revision": {
            "minimum": 1,
            "type": "integer"
          }
        },
        "required": [
          "revision"
        ],
        "type": "object"
      },
      "name": "project.config_published",
      "requiredScope": "events:read",
      "schemaVersion": 1
    }
  ],
  "version": 1
}
```

### diff.json

首版没有前序。后续版本的 `base` 等于同版 `manifest.json` 的 `previousDigest`。以下是首版的完整内容。

```json
{
  "base": null,
  "breaking": [],
  "changes": [],
  "schemaVersion": 1
}
```

`changes` 包含全部变更，`breaking` 仅包含其中的破坏性变更。两个数组都按 `(category, path, kind)` 升序排列，同键时再按 `detail`、`operationId` 排序。每项都有字符串字段 `category`、`kind`、`path`、`detail`，只有 `http` 项另有字符串字段 `operationId`。

| category | path 和 kind | 破坏性判定 |
| --- | --- | --- |
| `http` | 从 oasdiff changelog 提取方法和路径，如 `GET /open/v1/records`，规则 ID 写入 `kind`，规则文本写入 `detail`。文档级变更保留路径或所属章节，没有操作 ID 时写空字符串 | ERR 进入 `breaking`，WARN 和 INFO 只进入 `changes` |
| `http` | `closed-response-property-added`，`path` 为解析引用后对象的 JSON 指针，`detail` 标明新增属性名，`operationId` 为空字符串 | 同一位置在前后两版都可从响应到达且有效闭合时，每个新增属性各进入 `changes` 和 `breaking`，包括可选属性 |
| `permission` | 权限 ID，`added` 或 `removed` | 删除权限 |
| `event` | 事件名或 `事件名#JSON 指针`。当前每个变化的事件按名称报告一项，取 `added`、`removed`、`schema-breaking`、`schema-changed` | 删除事件或 `schema-breaking`。事件版本、所需权限、已有字段类型或约束发生变化时保守判为破坏性。仅新增可选属性或更新说明归入 `schema-changed` |

打包库独立比较两版 OpenAPI 的闭合响应对象及其属性集合。任一响应路径有效闭合就计入该位置。多个操作引用同一组件时只报告一次，因此沿用 HTTP 文档级条目，指针例如 `/components/schemas/FieldOption`。此规则不依赖 oasdiff 的判定。oasdiff 和本地规则对同一事实可能各报一条。开放响应新增属性不触发此规则，删除和类型变化由 oasdiff 报告。没有前序制品时，首版差异仍为空，单独的 PR 摘要只包含 oasdiff 结果。

事件比较只在 schema 节点上将 `description` 视为说明，名为 `description` 的业务字段仍按字段规则比较。

差异只覆盖相邻两版。前端跨版本升级时应比较自己锁定的版本和目标版本，在更新锁定摘要的 PR 中逐项确认，并重新生成 SDK 和执行类型检查。

## 发布与 PR 检查

[构建脚本](../../scripts/contract.sh)只在 CI 的 Linux runner 上运行，本地开发无需运行。脚本使用 ORAS 1.4.0 和经固定 SHA-256 校验的 oasdiff 1.43.0。

CI 要求令牌响应为单个对象且 `token` 是非空字符串，随后只发一次带认证的 Distribution API GET 请求查询 `master`。2xx 时对清单响应体原始字节计算 SHA-256，避免依赖响应头解析或 JSON 重编码。按摘要拉取后执行 `contractpack -verify`。仅当 HTTP 404 的响应为单个对象，且 `errors` 是非空数组、每项的 `code` 均为 `MANIFEST_UNKNOWN` 或 `NAME_UNKNOWN`，才按首版处理。其他状态、网络异常、拉取或校验失败均终止构建。

发布的四个任务在同一次运行、同一个并发组内依次执行。

1. `build` 检查上一版提交是当前提交的祖先。重跑已发布的最新提交时，用原来的 `previousDigest` 重建并核对已发布摘要。只读构建任务校验五份文件和本地 OCI 清单的层顺序、媒体类型、标题、注解及摘要。
2. `candidate` 将已检查的 layout 复制到提交标签，确认远端摘要与本地相同，再用 `actions/attest-build-provenance` 为远端摘要签发来源证明并推送到 GHCR。
3. `verify` 独立按摘要拉取并验签，限定来源仓库、工作流和分支，运行 `contractpack -verify` 并核对提交。
4. `promote` 只在上述任务成功后以 `oras tag` 将 `master` 指向已验证摘要。签发或验签失败时，候选标签可能保留，`master` 不动。重试请选择 **Re-run all jobs**，以便重新检查基线。移标任务拒绝复用早先尝试的构建结果，防止倒推标签。

[CI Gate](../../.github/workflows/ci.yml)要求命中 `backend` 或修改发布工作流、构建脚本、本页的 PR 通过契约检查。该任务只有仓库和包的读取权限。有前序时，两次构建对同一基线分别运行 oasdiff，各自生成本地 OCI layout，最后比较清单摘要。没有上一版时，单独对比 PR 的 merge-base 中的 OpenAPI，首版文件仍保持空差异。任务摘要列出破坏性和全部变更。业务破坏性数量不影响门禁，工具执行失败、解析错误、探针断言失败或摘要不一致会使检查失败。

## 前端按摘要校验

先确保消费方可以拉取 GHCR 包。若包为私有，需给 `aster-web` 配置包读取权限。将已锁定的完整摘要写入 `DIGEST`，在空目录执行以下命令。使用支持两个来源限制参数的 GitHub CLI，并保留其版本记录。

```bash
set -euo pipefail
[[ "$DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]
ref="ghcr.io/asterlabshq/aster-server-contract@$DIGEST"
gh --version
gh attestation verify "oci://$ref" --repo AsterLabsHQ/aster-server \
  --signer-workflow AsterLabsHQ/aster-server/.github/workflows/contract.yml \
  --source-ref refs/heads/master
oras manifest fetch "$ref" --output oci-manifest.json
echo "${DIGEST#sha256:}  oci-manifest.json" | sha256sum -c -
oras pull "$ref" --output contract
jq -e '[.layers[].annotations["org.opencontainers.image.title"]] ==
  ["manifest.json","openapi.yaml","permissions.json","events.json","diff.json"]' oci-manifest.json
jq -r '.layers[] | (.digest | sub("^sha256:"; "")) + "  contract/" +
  .annotations["org.opencontainers.image.title"]' oci-manifest.json > layers.sha256
sha256sum -c layers.sha256
cd contract
jq -e '.schemaVersion == 1 and (.files | keys) ==
  ["diff.json","events.json","openapi.yaml","permissions.json"]' manifest.json
jq -r '.files | to_entries[] | .value + "  " + .key' manifest.json > ../files.sha256
sha256sum -c ../files.sha256
```

前端保存原始 `oci-manifest.json` 和五层文件。离线时从锁定的摘要开始，依次复核原始 OCI manifest、各层和 `manifest.json` 中的四项哈希。在线验签还需限定签发仓库、工作流和 master 分支。
