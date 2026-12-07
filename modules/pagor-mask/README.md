# Pagor Mask

Pagor Mask 是一个独立的 HTTP 脱敏服务。客户应用把 AI SDK 的服务地址改为网关地址，并使用该客户的网关密钥。网关在本机把请求中的敏感词和凭据换成占位符，按原协议发给配置的模型服务，再把普通 JSON 响应和 SSE 流中的占位符还原。服务不依赖第三方 Go 模块。可选的 AstrLink Guard 模型在本机 CPU 上识别人名、地址等敏感内容。

例如，保护词为「夜莺计划」时，客户发出「给夜莺计划写一份摘要」，模型会看到「给 {{TERM_…}} 写一份摘要」。模型在正文或工具参数里引用这个占位符时，客户会收到「夜莺计划」。实际标识有 16 位 Base32 后缀。

## 启动

**使用 Linux 发布包。** 从 cpa-guard 的 GitHub Release 下载 `SHA256SUMS-pagor-mask` 和对应架构的 Mask 压缩包。x86-64 选择 `amd64`，ARM64 选择 `arm64`。将两个文件放在同一目录后执行以下命令。示例使用 v0.2.0 的 x86-64 包。

```sh
sha256sum --check --ignore-missing SHA256SUMS-pagor-mask &&
  tar -xzf pagor-mask-v0.2.0-linux-amd64.tar.gz
cd pagor-mask
```

**从源码构建。** 需要 Go 1.24 或更高版本。从仓库根目录执行以下命令。

```sh
cd modules/pagor-mask
make build
```

**配置并启动。** 先启动 cpa-guard，并设置环境变量 `CPA_API_KEY`。示例将 `private-chat` 映射到 `gpt-4.1-mini`，把脱敏后的请求发给本机的 cpa-guard（端口 8217）。CPA 按 `CPA_API_KEY` 对应的权限处理请求，共用该上游密钥的 Mask 客户也共用这些权限。

```sh
cp config.example.json config.local.json
export PAGOR_MASK_SEED="$(openssl rand -hex 32)"
export PAGOR_MASK_CLIENT_KEY="$(openssl rand -hex 32)"
./bin/pagor-mask -config config.local.json
```

默认监听 `127.0.0.1:8318`。保存生成的环境变量供客户端和下次启动使用。生产部署时，用客户自己的密钥管理方式注入种子、客户密钥和上游密钥，并在入口终止 TLS。

在具有相同 `PAGOR_MASK_CLIENT_KEY` 的终端中发送请求。设置 `stream` 为 `true` 可使用流式响应。

```sh
curl -sS http://127.0.0.1:8318/v1/chat/completions \
  -H "Authorization: Bearer $PAGOR_MASK_CLIENT_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"private-chat","messages":[{"role":"user","content":"请重复项目名：夜莺计划"}]}'
```

## 接入现有服务

每种协议独立配置 `base_url` 和 `key_env`。地址填写 API 路径之前的部分，例如公开 OpenAI 服务填 `https://api.openai.com`。自建上游的路径前缀也会保留。上游密钥从 `key_env` 指向的环境变量读取。客户凭据只用于网关鉴权。三种协议同时启用的配置见 [examples/providers.json](examples/providers.json)。

| 客户接口 | 网关端点 | 默认上游鉴权 |
| --- | --- | --- |
| OpenAI Chat Completions | `POST /v1/chat/completions` | Bearer |
| OpenAI Responses | `POST /v1/responses` | Bearer |
| Anthropic Messages | `POST /v1/messages`、`POST /v1/messages/count_tokens` | `x-api-key` |
| Gemini GenerateContent | `POST /v1beta/models/{model}:generateContent`、`:streamGenerateContent`、`:countTokens`，也支持 `/v1/models/{model}:…` | `x-goog-api-key` |

OpenAI SDK 的 `base_url` 可设为 `http://127.0.0.1:8318/v1`。Anthropic 和 Gemini SDK 的服务根地址设为 `http://127.0.0.1:8318`，保留各 SDK 原来的 API 版本。Gemini 流式 SSE 使用 `?alt=sse`。

客户密钥可放在 Bearer、`x-api-key`、`x-goog-api-key` 其中一个位置，Gemini 也接受 `?key=`。如上游的鉴权方式与协议默认值不同，可在该上游设置 `auth_header` 为 `Authorization`、`X-Api-Key` 或 `X-Goog-Api-Key`。`models` 是可选的「客户别名 → 实际模型」映射，未配置别名时使用客户提交的模型名。

`GET /healthz` 用于健康检查。`GET /v1/models` 根据 Anthropic 请求头或 OpenAI Bearer 凭据选择相应上游。`GET /v1beta/models` 返回 Gemini 上游的模型目录。模型目录保留厂商返回的名称。

## 脱敏策略

| 配置或内容 | 行为 |
| --- | --- |
| 内置规则 | 常见服务商的 API 密钥、JWT、PEM 私钥、连接串密码、命名的密码或 Token、邮箱、中国大陆手机号、通过校验的身份证号与银行卡号 |
| `policy.words` | 命中字面量时替换为 `{{TERM_…}}`。可通过 `ignore_case` 忽略大小写，或用 `whole_words` 要求匹配位置两侧均为词边界 |
| `policy.rules` | 自定义 Go 正则表达式和类型名。存在捕获组时处理第一组，否则处理整个匹配。默认替换，`action: "block"` 拦截整条请求 |
| `policy.allow` | 按完整匹配值、不区分大小写放行 |
| 消息与工具 | 检查消息、文本形式的工具结果、工具参数和工具描述。嵌套 JSON 参数按本层语法还原，保留引号与反斜杠 |
| 协议结构 | 模型名、调用 ID、工具名和 schema 结构保留。签名及加密推理材料作为协议数据处理。签名历史中的文字如果必须修改才能发送，网关会拦截 |
| 附件 | 默认拒绝协议支持的图片、音频和文件输入。`allow_attachments: true` 允许附件原样发送，保护范围限于文本。服务不做 OCR |
| 本地模型 | 可选的 AstrLink Guard 根据上下文补充识别人名、地址、邮箱、电话、账号、银行卡和秘密。内部项目代号等业务词汇可继续用词表和正则精确指定 |

结构化工具数据或元数据中，如果命中的内容是 JSON 数字或对象键名，网关会拒绝请求，避免破坏工具 schema 或将原值转发。外层只接受未压缩的 JSON 请求，正文上限为 8 MiB。

## 查看脱敏与拦截记录

每次实际替换或因脱敏策略、处理限制、本地模型故障等原因阻断业务请求时，网关立即向标准错误输出一条 JSON 事件。客户端响应头 `X-Pagor-Request-Id` 可关联同一次决策。普通未命中请求不会产生脱敏事件。

| 日志字段 | 含义 |
| --- | --- |
| `action=masked` | 网关已替换匹配值，开始尝试向上游发送。`upstream_attempted=true`；上游最终是否成功由业务响应给出 |
| `action=blocked` | 网关在转发前拒绝请求，`upstream_attempted=false`。例如 `reason=policy` 表示命中拦截规则，`reason=model_unavailable` 表示模型不可用 |
| `kinds` | 按替换后的类型统计命中位置数。拦截规则在第一次命中时停止扫描，并记录该类型 |
| `client`、`path`、`request_id` | 配置中的客户标识、协议路径和网关生成的请求编号。记录中不写入正文、原始敏感值、占位符或凭据 |

使用容器或服务管理器时，查看该进程的日志即可。直接从终端运行可将日志追加到文件，重启后继续查看。

```sh
./bin/pagor-mask -config config.local.json 2>>pagor-mask.log
```

在另一个终端查看最近拦截的请求。

```sh
grep '"action":"blocked"' pagor-mask.log | tail -20
```

网页需要独立的管理员密码。在服务启动环境中设置 `PAGOR_MASK_ADMIN_KEY`，并在 JSON 配置顶层增加 `"admin_key_env": "PAGOR_MASK_ADMIN_KEY"`。密码须与客户密钥不同。打开 [本机脱敏记录](http://127.0.0.1:8318/admin/masking)，浏览器提示登录时填写用户名 `admin` 和该环境变量的值。监听地址不同时请使用实际地址，对外发布时通过 HTTPS 访问。

页面每 10 秒刷新，展示本进程的累计脱敏及拦截请求数，以及最近 200 条事件。配置热更新会保留这些记录，进程重启后页面重新计数。长期记录由标准错误输出的日志保留。示例 [examples/monitored.json](examples/monitored.json) 同时启用本地模型和管理页面。

## 配置热更新

服务在每个请求开始时检查 `-config` 指定的 JSON 文件。编辑词表、规则、客户、上游地址、模型别名或本地模型设置后，保存文件即可。新配置通过完整校验后从下一个请求生效，已开始的请求和 SSE 响应继续使用各自的快照。推荐先写临时文件，再在同一目录内重命名替换。

文件读取失败或配置无效时，进程保留上一次有效配置，并在标准错误输出报告失败。首次启动需要有效配置。更改监听地址需要重启，包含监听地址变动的整次热更新会被拒绝。配置引用的环境变量来自进程启动时的环境；轮换凭据时，可切换到进程已有的另一环境变量名，或由部署工具替换环境并重启。

客户 ID 和种子保持不变时，修改规则或轮换客户访问密钥都会保留该客户的还原映射。删除客户后，新请求立即失去该客户的访问权限。种子变更或客户 ID 变更会启用新的映射。

## 使用本地小模型

**离线安装。** 从 cpa-guard 的 `model-v*` GitHub Release 下载模型压缩包和 `SHA256SUMS`。GitHub Actions 中的 `Mask model` 工作流也支持手动打包。在含有 `bin/pagor-mask` 的目录中执行以下命令，`package_dir` 填写下载文件所在的目录。

```sh
package_dir=/path/to/model-package
revision=$(bin/pagor-mask -model-revision)
(cd "$package_dir" && sha256sum --check SHA256SUMS) &&
  tar -xzf "$package_dir/astrlink-guard-int8-$revision.tar.gz"
```

解压后，模型位于 `models/astrlink-guard/`。按下文的 `local_model` 示例启用。

服务默认只用规则和词表。在模块目录执行 `make model`，将固定版本的 AstrLink Guard 安装到 `models/astrlink-guard`，约 39 MB。部署二进制时也可执行以下命令，在本地选择模型目录。

```sh
./bin/pagor-mask -install-model ./models/astrlink-guard
```

安装时从 Hugging Face 下载三个模型文件并校验 SHA-256。离线部署可把同一目录复制到目标机，服务首次加载时会再次校验。推理直接在网关进程内使用 CPU，支持中文和英文，请求正文不会发送给下载站或模型服务。

在配置顶层加入以下字段。相对路径以配置文件所在目录为基准。`min_score` 默认 0.8，范围为 0.5 至 1。删除 `local_model` 或设为 `null` 后，下一条请求只按规则和词表处理。

```json
{
  "local_model": {
    "directory": "models/astrlink-guard",
    "min_score": 0.8
  }
}
```

模型检查消息正文和文本工具参数，按置信度筛选后与规则结果合并，使用现有的客户映射和流式还原机制。协议 ID 和工具名保持原样，schema 中的说明文字按规则处理。模型已启用但文件缺失、校验失败、单个待推理文本超过 256 KiB，或推理超出每请求 30 秒的等待预算时，本次调用返回 `503`，业务请求不会发给上游。补齐文件后，新请求会重新加载。模型能力和代码来源见 [第三方说明](NOTICE.md)。

## 映射和流式响应

同一客户、类型和原值产生同一个占位符。客户标识和服务种子派生出独立 HMAC 密钥，原值映射仅存于进程内存。每个客户最多保留 4096 项、8 MiB 原值，超过 1 小时未在请求中使用的项会在下次请求时清理。进行中的请求有独立的映射快照。较长的已知值出现在后续请求中时仍会被识别。

更换种子或客户标识会改变占位符。进程重启后，携带原始历史的请求可重建映射。仅由上游保管历史的会话依赖原实例内存，多副本部署应按客户固定路由。映射缺失或模型改写了标识的主体时，客户端会看到上游的文本。

SSE 按候选项、内容块或工具调用分别拼接被拆开的标识，心跳及时转发。常规响应最大 16 MiB，每个 SSE 事件最大 2 MiB。无效请求、规则拦截和不支持的接口都在访问上游之前返回，流传输中断时返回流错误。网关不记录请求正文、响应正文和凭据。

## 验证

发布 cpa-guard 的 `v*` 标签时，Release 工作流会校验并打包 Linux amd64 和 arm64 版 Mask。模型包使用独立的 `model-v*` 标签。

```sh
make lint
make test
```

端到端测试启动真实的网关进程和本机 HTTP 模拟上游，同时断言上游收到的占位符与客户端收到的原值。测试覆盖三种协议、普通和流式响应、工具参数、租户隔离、跨轮复用、拦截与上游错误。运行结果写入 `artifacts/e2e.jsonl`。编译缓存、测试临时目录和二进制都在模块目录内。

安装模型后，执行 `make test-model`。该测试使用真实权重热启用、停用模型，并分别检查模拟上游与客户端收到的文本，结果写入 `artifacts/model-e2e.jsonl`。
