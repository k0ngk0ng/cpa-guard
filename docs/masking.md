# guard 内置 Mask

cpa-guard 在转发请求时执行文本脱敏，并在返回 JSON、SSE 或 WebSocket 响应时还原占位符。所有能力运行在同一个 guard 进程中，共用现有的 8217 端口。内置 Mask 从 v0.2.1 开始提供。

当前修复遵循：Mask 处理失败时保留原始内容继续转发，不因附件、模型故障或脱敏处理上限拒绝或截断业务流量。guard 原有的 ACL、正文上限和上游错误处理仍然生效。

从 v0.3.0 开始可使用统一的 `config.toml`，并通过 `mask.allow_keys` 选择需要脱敏的 CPA Key。新部署和迁移步骤见 [统一配置](configuration.md)。下文的 `.env` 与 `mask.json` 是继续兼容的旧配置方式。

```text
客户端 → cpa-guard:8217（ACL → 脱敏 → 重试 → 响应还原）→ CLIProxyAPI:8317
```

例如，保护词为「夜莺计划」时，客户发出「给夜莺计划写一份摘要」，上游会看到「给 {{TERM_…}} 写一份摘要」。模型在正文或工具参数里引用这个占位符时，客户会收到「夜莺计划」。标识使用 Magpie 的 8 位 Base32 后缀。

## 版本与升级

从 v0.2.3 开始，必须设置 `MASK_ENABLED=true` 才会启用 Mask。启用后默认读取工作目录中的 `mask.json`，并根据请求中的原始凭据隔离还原映射。从 v0.2.2 升级且正在使用 Mask 时，必须补上这个开关，否则升级后 Mask 关闭。内置 Mask 首次发布于 v0.2.1，该版本仍需要显式路径和客户列表。0.1.12 和 0.2.0 的 cpa-guard 二进制不具备内置 Mask。

从 [v0.2.3 发布页](https://github.com/k0ngk0ng/cpa-guard/releases/tag/v0.2.3) 下载对应架构的普通 cpa-guard 发布包。使用原安装器的部署，可在解压目录执行 `sudo ./cpa-guard-install --version 0.2.3` 升级。

现有的 `APP_PORT=8217`、`UPSTREAM_URL`、重试参数和 `model-acl.toml` 继续使用。从 v0.2.1 升级且已启用 Mask 时，需要删除 JSON 配置中的 `clients` 字段，否则新版本会拒绝加载配置；服务环境中的 `CPA_API_KEY` 不再由 Mask 使用。保留 `MASK_CONFIG_FILE` 可以继续指定原来的配置路径；移除这个变量时，将配置放到工作目录中的 `mask.json`。

## 启用

源码构建需要 Go 1.26.8 或更高版本。在仓库根目录执行 `make build`，生成 `bin/cpa-guard`。以下启动示例使用源码构建路径，解压发布包后使用 `./cpa-guard` 启动。

设置 `MASK_ENABLED=true` 后，guard 启动时读取工作目录中的 `mask.json`，无需设置路径变量。使用安装器的部署，默认路径为 `/home/cliproxy/cpa-guard/mask.json`，与 `.env` 和 `model-acl.toml` 位于同一目录。`MASK_ENABLED` 未设置或为 `false` 时，Mask 关闭，配置文件和种子均不读取。开关为 `true` 时应准备有效配置；运行时遇到仅影响 Mask 的配置错误会停用脱敏并继续代理。安装前的 `-check-config` 仍严格报错。

复制配置示例，并在启动环境中设置固定的 `PAGOR_MASK_SEED`。

```sh
cp mask.example.json mask.json
export MASK_ENABLED=true
export PAGOR_MASK_SEED="eb0d50f7c9418e3ab6c67d0a854f9280316a7bb9882c4a5478f12e9035de6c2b"
./bin/cpa-guard
```

上面的种子是格式示例。可以用 `openssl rand -hex 32` 生成自己的值，并固定保存供后续启动使用。使用安装器时，在服务的 `.env` 中设置以下两项，然后重启服务。无需增加客户端或上游密钥。

```dotenv
MASK_ENABLED=true
PAGOR_MASK_SEED=eb0d50f7c9418e3ab6c67d0a854f9280316a7bb9882c4a5478f12e9035de6c2b
```

最小的 `mask.json` 如下。内置秘密和个人信息规则默认启用，`words` 用于补充业务词。

```json
{
  "policy": {
    "words": ["夜莺计划"]
  }
}
```

客户端继续访问 8217，使用原来的凭据和实际模型名。guard 将原凭据原样传给 CPA，Mask 不需要 `CPA_API_KEY` 环境变量或客户白名单。

```sh
curl -sS http://127.0.0.1:8217/v1/chat/completions \
  -H 'Authorization: Bearer 原有的CPA密钥' \
  -H 'Content-Type: application/json' \
  -d '{"model":"gpt-4.1-mini","messages":[{"role":"user","content":"请重复项目名：夜莺计划"}]}'
```

启用 Mask 时，`MASK_CONFIG_FILE` 仅用于覆盖默认路径。文件缺失、不可读、JSON 无效、符号链接损坏、种子缺失或不足 32 字节时，运行进程停用 Mask 并输出警告，普通转发继续。`-check-config` 会返回错误，供安装器在替换服务前检查。若需要使用其他种子环境变量名，可在 JSON 中设置 `mask_key_env`；默认值为 `PAGOR_MASK_SEED`。

Mask 配置只包含策略、可选的种子环境变量名、管理员凭据和本地模型设置。监听地址由 `APP_PORT` 或 `LISTEN_ADDR` 控制，上游地址由 `UPSTREAM_URL` 控制。旧配置中的 `listen`、`upstreams` 和 `clients` 字段属于无效 Mask 配置，应移除。

## 转发与权限

Mask 保留原始凭据、模型名和协议路径。guard 的模型 ACL 先检查原请求，重试权限继续按原 API Key 判断，CPA 使用同一密钥执行鉴权。Mask 在首次上游尝试前执行，重试复用脱敏后的请求。流式错误先经过 guard 的重试判断，最终交付的流再还原占位符。

| 协议 | 支持的接口 |
| --- | --- |
| OpenAI | `POST /v1/chat/completions`、`POST /v1/responses` |
| OpenAI WebSocket | `GET /v1/responses` 升级后，按消息执行模型权限检查、脱敏及响应还原；同一连接支持多轮交互 |
| Anthropic | `POST /v1/messages`、`POST /v1/messages/count_tokens` |
| Gemini | `POST /v1beta/models/{model}:generateContent`、`:streamGenerateContent`、`:countTokens`，也支持 `/v1/models/{model}:…` |
| 模型目录 | `GET /v1/models`、`GET /v1beta/models`；保留 guard 对 `/v1/models` 的 ACL 过滤 |

Mask 支持从 `Authorization: Bearer`、`X-Api-Key`、`X-Goog-Api-Key` 其中一个请求头选择凭据。缺失、格式错误、多来源或查询参数凭据会跳过 Mask，交由原 guard ACL 和 CPA 处理。Gemini 流式 SSE 可使用 `?alt=sse`，Anthropic 可使用 `?beta=true`。启用模型 ACL 后，仍受 guard 原有的接口和查询参数限制。

模型目录带正文、未知接口、不支持的查询参数或正文格式均跳过 Mask，继续原代理流程。`/healthz`、`/readyz` 和按原配置启用的 `/metrics` 继续由 guard 提供。

WebSocket 默认启用，无需额外开关，也不受模型 ACL 的传输方式限制。连接沿用握手时的 Key，每条消息先检查模型权限，再按该 Key 的 Mask 配置处理。受模型限制的 Key 必须在每条数据消息的 JSON 顶层显式提供小写 `model`；无权访问的模型返回状态为 `403` 的 WebSocket 错误事件，缺失、重复或无效模型返回 `400`，均不转发该消息且保持连接。握手查询参数不会替代消息中的模型。压缩和分片在消息处理前解码；响应占位符跨多个流式事件时仍会还原。升级成功后不会重连重放，`MAX_ELAPSED_MS` 只限制握手重试阶段。请求记录覆盖整个连接时长，会话归档目前仍采集 HTTP JSON 和 SSE 请求。

## 脱敏策略

| 配置或内容 | 行为 |
| --- | --- |
| 内置规则 | 复用 Magpie 的秘密、个人信息规则及误报过滤，包括 API 密钥、JWT、PEM 私钥、连接串密码、邮箱、手机号、身份证号和银行卡号；示例域名和示例凭据遵循 Magpie 的保留策略 |
| `policy.secrets`、`policy.personal` | 均默认 `true`；按类别关闭检测，同时关闭两项时跳过模型 |
| `policy.kinds`、`policy.actions` | 使用 Magpie 的类型名控制检测；`mask` 替换，`warn` 保留原值并记录事件，旧 `block` 按 `mask` 处理并继续转发 |
| `policy.shape` | 默认 `false`；启用 Magpie 的凭据形状保留策略 |
| `policy.words` | 命中字面量时替换为 `{{TERM_…}}`。可通过 `ignore_case` 忽略大小写，或用 `whole_words` 要求匹配位置两侧均为词边界 |
| `policy.rules` | 自定义 Go 正则表达式和类型名。存在捕获组时处理第一组，否则处理整个匹配。默认替换；旧 `action: "block"` 同样执行替换并转发 |
| `policy.allow` | 按完整匹配值、不区分大小写放行 |
| 消息与工具 | 检查消息、文本形式的工具结果、工具参数和工具描述。嵌套 JSON 参数按本层语法还原，保留引号与反斜杠 |
| 协议结构 | 模型名、调用 ID、工具名和 schema 结构保留。签名及加密推理材料作为协议数据处理。签名历史中的受保护字段遵循 Magpie 的原样保留策略 |
| 附件 | 图片、音频和文件输入始终原样发送，同时脱敏可处理的文本。旧 `allow_attachments` 字段保留兼容，`false` 也不拦截。guard 不做 OCR |
| 本地模型 | 可选的 AstrLink Guard 根据上下文补充识别人名、地址、邮箱、电话、账号、银行卡和秘密。内部项目代号等业务词汇可继续用词表和正则精确指定 |

JSON 遍历范围与 Magpie 相同。协议 ID、JSON 数字、对象键名、签名及部分模板字段会保留原值；不应据此推断任意字段都会脱敏。Mask 处理未压缩且不超过 8 MiB 的 JSON 请求，脱敏过程在内存中处理原始正文。启用 [Codex 会话归档](sessions.md) 后，符合采集条件的原始消息会单独加密保存。其他格式及超出处理预算的请求使用普通代理流程，保留原 guard 正文上限和磁盘重放策略。

## 查看 guard 请求记录

每次实际替换、命中提醒策略或因处理限制、本地模型故障等原因回退时，guard 立即向标准错误输出一条 JSON 事件。客户端响应头 `X-Pagor-Request-Id` 可关联同一次决策。普通未命中请求不会产生脱敏事件。

| 日志字段 | 含义 |
| --- | --- |
| `action=masked` | guard 已替换匹配值，开始尝试向上游发送。`upstream_attempted=true`；上游最终是否成功由业务响应给出 |
| `action=warned` | 命中警告策略，保留原值并继续转发 |
| `action=passthrough` | Mask 跳过处理或使用规则回退，继续转发。`reason=model_unavailable` 表示模型不可用；`reason=processing_limit` 表示超过处理预算 |
| `kinds` | 按替换后的类型统计命中位置数 |
| `client`、`path`、`request_id` | 由请求凭据派生的匿名客户标识、协议路径和 guard 请求编号。脱敏与普通请求日志使用同一 guard 编号。记录中不写入正文、原始敏感值、占位符或凭据 |
| `event=masking_correlation` | 每次 CPA 尝试的关联记录；`request_id` 为 guard 编号，`cpa_request_id` 为 CPA 编号，`cpa_trace_id` 为 CPA 返回的完整追踪头 |

使用容器或服务管理器时，查看该进程的日志即可。直接从终端运行可将日志追加到文件，重启后继续查看。

```sh
./bin/cpa-guard 2>>cpa-guard-mask.log
```

在另一个终端查看最近回退透传的事件。

```sh
rg '"action":"passthrough"' cpa-guard-mask.log | tail -20
```

网页需要独立的管理员密码。在 guard 启动环境中设置 `PAGOR_MASK_ADMIN_KEY`，并在 JSON 配置顶层增加 `"admin_key_env": "PAGOR_MASK_ADMIN_KEY"`。密码须与客户密钥不同。打开 [本机请求记录](http://127.0.0.1:8217/guard/)，在登录页输入管理员密码。监听地址不同时请使用实际地址。对外提供访问时使用 HTTPS，反向代理终止 TLS 时请设置 `X-Forwarded-Proto: https`，让浏览器仅通过 HTTPS 发送会话 Cookie。

统一配置可直接设置 `[mask] admin_key = "自己的管理密码"`，也可使用 `admin_key_env`。Mask 未启用时仍可访问已配置的管理页面。未配置管理员密码时管理入口返回 404。

管理页面和接口使用会话 Cookie，已移除 HTTP Basic 认证。会话仅保存在当前 Guard 进程中，有效期为 12 小时。点击“退出登录”可结束当前会话。重启进程或更换管理员密码后需要重新登录。多实例部署应让同一会话的管理请求访问同一进程。

`/guard/` 默认显示全部代理请求，包括普通转发、脱敏、ACL 拒绝和失败请求；健康检查、管理页面和页面资源不作为代理请求记录。可筛选“仅脱敏”或“未脱敏”。页面顶部显示进程启动以来的累计请求数，同时触发脱敏和提醒的请求只计入“已脱敏请求”。页脚显示保留窗口内符合当前筛选条件的条数。点击一行或“详情”可查看各阶段耗时、上游尝试和脱敏明细。

当模型权限检查拒绝请求时，管理员可以在详情顶部看到“请求模型”和“拒绝原因”。模型名取自客户端请求，可能是上游配置的别名。上游返回的 403 不会标记为本地 ACL 拒绝。对外的错误响应保持不变。

受模型权限限制的 Key 调用 `GET /v1/responses` 时，详情会提示改用 `POST /v1/responses` 并在 JSON 请求体中指定 `model`。如果 WebSocket 升级时就被拒绝，Guard 收不到后续消息里的模型名。

模型权限检查直接使用已解析的顶层 `model`。如果请求因其他接口规则被拒绝，或未受模型限制的请求收到上游错误，Guard 还会尝试从已缓存且不超过 2 MiB 的未编码 JSON 请求体、GET 的单个 `model` 查询参数或 Gemini 接口路径中识别模型。认证失败时不会为此读取正文。没有可确定的模型名、字段重复、名称含控制字符或超过 512 字节时，详情显示“未获取”。

请求、Sessions 和 Key 管理共用页签栏右侧的“刷新”按钮。点击后刷新当前页面的数据，保留请求筛选条件、页码和已打开的会话。请求详情弹框内可以单独刷新详情。

请求列表默认每页 100 条，可选择 50、100 或 200 条。刷新间隔可选关闭、5 秒、10 秒、30 秒、60 秒、2 分钟或 5 分钟。选择后即时生效。自动刷新时已打开的请求详情会同步更新。

原值默认遮星。点击眼睛按钮后，已登录的管理员可以查看完整原值，再点隐藏恢复遮星。查看期间暂停自动刷新，默认页面源码不含完整原值，查看响应禁止缓存。原值和替换值均不写入持久日志。

### 记录保留与清理

请求列表和脱敏明细只保存在当前 Guard 进程的内存中，进程重启后清空。可选的 Codex 会话归档独立保留。达到容量上限时，新记录自动淘汰最旧记录，无需定时清理。

- 请求列表保留最近 1,000 条，包含 HTTP 方法、路径、状态、重试次数、遮星 Key、Guard 编号和时间点。
- 脱敏明细最多保留 200 条命中事件，完整原值合计上限为 32 MiB。每次命中最多展示 256 组明细，其余命中计入汇总。明细被淘汰后，即使请求仍在列表中，也无法再查看原值。

服务日志单独写入标准输出和标准错误。使用项目安装器时，日志默认由 systemd 的 journald 管理，按服务器的日志策略轮转。可用 `journalctl -u cpa-guard` 查看服务日志，`journalctl --disk-usage` 查看整个系统日志的磁盘用量。自行重定向到文件时，需要为这些文件配置日志轮转。

### 请求时间点

页面按秒显示耗时，保留三位小数。大于零且不足千分之一秒的耗时显示为 `<0.001 秒`。没有提交上游的请求在上游列显示 `—`。未执行 Mask 时详情显示“未执行”。

请求时间线从收到请求开始，到请求结束或最近一次刷新为止。各行共用同一时间刻度，圆点标出事件发生的时刻，横条长度表示距上一个事件的时间。进行中的请求用空心点标出当前进度。刷新时，刻度会随已耗时更新。

- **总耗时**从 Guard 收到请求算到处理结束。请求进行中时，刷新可以查看已用时间。
- **上游耗时**累计每次从提交请求到响应正文读完、关闭或出错的时间，不含两次尝试间的间隔。**等待响应头**是其中从提交到收到响应头的部分。若未收到响应头，等待计到本次尝试结束或当前刷新时刻。
- **开始回传用时**从 Guard 收到请求算到开始写回响应头。**回传耗时**从开始回传算到发送完成或中断。流式响应中，读取上游和向客户端回传可能同时进行，两段耗时不能相加。
- **HTTP** 显示已写出的状态码，**处理结果**显示请求最终状态。即使已经返回 HTTP 200，客户端取消或响应中断仍会单独标出。

WebSocket 握手成功后，`GET /v1/responses` 显示 HTTP 101 和 **WS 已连接**。一条连接可以连续处理多轮请求。**握手耗时**从收到请求算到写出 101，**连接时长**从写出 101 开始，包含两轮之间的空闲时间。详情中的**最近事件**显示 Guard 最近识别到的请求或响应状态及时间。例如，看到“响应已完成”时，客户端仍可复用连接。正常关闭后列表显示 **WS 已关闭**，异常断开时显示 **WS 中断**。

对于 `POST /v1/responses` 返回的 HTTP 200 SSE 流，客户端可能在收到 `response.completed` 后立即关闭连接，此时上游 HTTP 响应还没结束。若 Guard 已成功写出并刷新完整的完成事件，且事件中有响应 ID 和 `status: completed`，这次请求按“已完成”统计。只有 HTTP 200 或 `[DONE]` 标记无法确认完成。

Guard 保持原样转发，在内存中最多保留 2 MiB 的回传数据供判断。仅当连接取消且转发出错时才检查事件，支持未压缩、gzip 和 zstd，解压后最多检查 16 MiB。超过回传数据上限、写入或刷新失败、无法确认完成事件时，仍按“客户端取消”统计。检查过程不写入响应正文日志。

时间均由 Guard 观测。请求列表、时间线、上游尝试和会话时间使用 [`guard.timezone`](configuration.md#时区)，默认显示北京时间（UTC+8）。鼠标悬停可查看完整时间戳。日志使用 UTC 和 RFC3339 纳秒格式，耗时字段继续使用毫秒。

| 字段 | 含义 |
| --- | --- |
| `received_at` | guard 开始处理用户代理请求，早于读取正文、ACL 和 Mask |
| `upstream_submitted_at` | 首次将请求提交给 upstream HTTP 客户端 |
| `upstream_response_at` | 最后一次尝试收到 upstream 响应头的时间，未收到则为空 |
| `response_started_at` | guard 开始向用户写最终响应头 |
| `response_completed_at` | Guard 完成响应写入的时间，未开始回传、客户端取消或响应中断时为空 |
| `completed_at` | Guard 结束请求处理的时间，包含取消和中断 |
| `duration_ms` | guard 收到请求至处理结束的总耗时 |
| `mask_started_at`、`mask_finished_at` | 进入和退出 Mask 预处理的时间。未执行时为空 |
| `mask_status` | `skipped` 未执行、`clean` 未命中、`warned` 仅提醒、`masked` 已替换、`bypassed` 透传 |
| `restore_first_at`、`restore_last_at` | 首次和最后一次观察到响应内容还原的时间，未还原时为空 |
| `mask_duration_ms` | guard 的 Mask 预处理耗时，不含 upstream 等待 |
| `before_upstream_ms` | 首次提交 upstream 前的耗时，包含请求正文读取、ACL 和预处理 |
| `upstream_duration_ms` | 累计上游耗时，包含读取响应正文 |
| `upstream_wait_ms` | 各次尝试等待响应头的时间之和 |
| `retry_gap_ms` | 每次尝试结束到下次提交之间的间隔之和 |
| `after_upstream_headers_ms` | 最后一次尝试收到响应头到开始回传的间隔，可能包含等待正文和还原 JSON 的时间 |
| `upstream_attempts` | 每次尝试的提交、响应头和结束时间，以及状态和 request_id |

没有实际发生的阶段不填时间。流式请求开始返回和处理结束分别记录，整段流的持续时间不会计入 `mask_duration_ms`。这些时间不是用户设备真正收到数据的时间，upstream 时间也包含连接与网络等待。不能把总耗时与 provider 用量耗时之差全部视为脱敏开销。

## 对应 upstream 与 usage 记录

每条请求按 guard 的转发尝试列出 **upstream request_id**、HTTP 状态及提交和响应时间。收到 CPA 响应头时即回填，流式输出无需等到结束。点击编号会打开同域 `/usage/events?range=all&request_id=<编号>`；cpa-usage 支持按该编号筛选，只有一条结果时自动展开。也可复制完整 UUID 查询 upstream 日志。重试的多个请求分别列出。

guard 从 CPA 的 `X-CPA-TRACE-ID` 响应头解析编号，格式为 `时间戳-认证索引-request_id`。兼容完整 UUID 和旧版 8 位十六进制编号，不会将模型服务商的 `X-Request-ID` 当作 CPA 编号。CPA 未返回可识别的编号时，页面明确显示“upstream 未返回可识别的 request_id”；等待响应和网络故障也会分别说明。

页面上的“Guard 请求”用于检索 guard 自己的日志，与 upstream request_id 分开标注。关联日志不包含请求正文、原始敏感值和 API Key。例如，可按 CPA UUID 找到 guard 中对应的请求：

```sh
journalctl -u cpa-guard -o cat | rg -F '01a259f3-772c-7ede-8f2a-81199bdbf92e'
```

## 配置热更新

Mask 已启用时，guard 在每个请求开始时检查启动时选定的 JSON 文件。编辑词表、规则或本地模型设置后，保存文件即可。新配置通过完整校验后从下一个请求生效，已开始的请求和 SSE 响应继续使用各自的快照。推荐先写临时文件，再在同一目录内重命名替换。

文件读取失败或配置无效时，进程保留上一次有效配置，并在标准错误输出报告失败。首次启动需要有效配置。更改 guard 的监听地址、上游地址、`MASK_ENABLED` 或 `MASK_CONFIG_FILE` 路径需要重启。配置引用的环境变量来自进程启动时的环境；轮换凭据时，可切换到进程已有的另一环境变量名，或由部署工具替换环境并重启。

请求凭据和种子保持不变时，修改规则会保留还原映射。更换凭据或种子会启用新的映射。Mask 不维护客户准入列表；访问权限继续由原有 ACL 和 CPA 鉴权决定。启用时准备好配置和种子，设置 `MASK_ENABLED=true` 并重启。停用时设置 `MASK_ENABLED=false` 并重启；仅删除运行中的配置文件会保留上一次有效策略。

## 使用本地小模型

**离线安装。** 当前兼容模型见 [model-v20261207.1 发布页](https://github.com/k0ngk0ng/cpa-guard/releases/tag/model-v20261207.1)。下载 `astrlink-guard-int8-7216b6a3b897ef903d4b1ba367ae6fb95b0fa5e4.tar.gz` 和 `SHA256SUMS`，同一模型包适用于 Linux amd64 和 arm64。GitHub Actions 中的 `Mask model` 工作流也支持手动打包。在 cpa-guard 二进制所在目录中执行以下命令，`package_dir` 填写下载文件所在的目录。

```sh
package_dir=/path/to/model-package
revision=$(./cpa-guard -model-revision)
(cd "$package_dir" && sha256sum --check SHA256SUMS) &&
  tar -xzf "$package_dir/astrlink-guard-int8-$revision.tar.gz"
```

解压后，模型位于 `models/astrlink-guard/`。按下文的 `local_model` 示例启用。

guard 默认只用规则和词表。在仓库根目录执行 `make model`，将固定版本的 AstrLink Guard 安装到 `models/astrlink-guard`，约 39 MB。部署二进制时也可执行以下命令，在本地选择模型目录。

```sh
./cpa-guard -install-model ./models/astrlink-guard
```

安装时从 Hugging Face 下载三个模型文件并校验 SHA-256。离线部署可把同一目录复制到目标机，guard 首次加载时会再次校验。Linux 推理直接在 guard 进程内使用 CPU，复用 Magpie 的 amd64 SSE2/AVX2 和 arm64 NEON 内核，支持中文和英文，请求正文不会发送给下载站或模型服务。

在配置顶层加入以下字段。相对路径以配置文件所在目录为基准。`min_score` 默认 0.8，范围为 0.5 至 1。删除 `local_model` 或设为 `null` 后，下一条请求只按规则和词表处理。

```json
{
  "local_model": {
    "directory": "models/astrlink-guard",
    "min_score": 0.8,
    "mode": "auto",
    "cache_directory": "models/astrlink-guard/cache"
  }
}
```

模型使用 Magpie 相同的文本提取、分块、预测及误报过滤，再与规则结果合并。`mode: "auto"` 最多等待 2 秒，模型不可用时继续使用规则；适合交互延迟优先的部署。`mode: "strict"` 默认等待 15 秒，文件缺失、校验或加载失败时继续使用规则。省略 `mode` 等同于 `strict`。两种模式在等待超时后均使用已经完成的模型结果和规则，不因繁忙直接拦截。`strict` 超时后 1 分钟内最多等待 2 秒，完整处理成功后恢复。`wait_ms` 可覆盖等待预算，范围为 1 至 30000 毫秒。

缓存、队列和并发策略复用 Magpie：AstrLink 文本按约 4 KiB 分块，优先处理新文本，合并进行中的重复推理，共享最多 4 个 CPU 核心，缓存最多 20000 项预测。缓存默认保存在模型目录的 `cache/`，也可通过 `cache_directory` 指定；相对路径以配置文件所在目录为基准。持久化文件仅含文本 SHA-256、位置、标签及分数，不保存原文。模型空闲 10 分钟后释放，实际加载故障按 30 秒至 10 分钟退避重试；模型文件尚未安装时，补齐文件可直接重试。

可复制 [examples/mask-magpie.json](../examples/mask-magpie.json) 到工作目录的 `mask.json`，使用自动模式、0.8 阈值和持久化缓存，再在 `.env` 中启用开关。`X-Cpa-Guard-Mask-Model` 响应头用 `off`、`complete`、`partial`、`unavailable` 表示本次模型状态。`complete` 仅表示模型结果已就绪；最终替换仍遵循 Magpie 的过滤策略。模型能力和来源见 [第三方说明](../NOTICE.md)。

## 映射和流式响应

同一请求凭据、类型和原值产生同一个占位符。guard 用种子和请求凭据派生匿名标识及独立的 HMAC 密钥，不在映射缓存中保存原始凭据。不同凭据的还原映射相互隔离，普通 JSON、SSE、重试及策略热更新使用同一隔离方式。

进程最多缓存 256 个凭据的映射，超过数量时淘汰最久未使用的凭据；超过 1 小时未使用的凭据会在后续请求中清理。每个凭据使用 Magpie 的映射容量策略，上限为 200000 项，达到上限时按最近使用顺序清理。进行中的请求保留各自的引擎引用，不受外层凭据缓存淘汰或策略更新影响。较长的已知值出现在后续请求中时仍会被识别。

更换种子或请求凭据会改变占位符。进程重启后，携带原始历史的请求可重建映射。仅由上游保管历史的会话依赖原实例内存，多副本部署应按客户固定路由。映射缺失或模型改写了标识的主体时，客户端会看到上游的文本。

SSE 直接复用 Magpie 的流式还原器，支持常规文本和工具参数中的分段占位符。它保留上游的局限：占位符拆分期间若交错出现另一 Chat choice 的内容，部分标识可能无法还原；对照测试会校验这一行为。常规 JSON 的还原预算为 16 MiB，单个 SSE 事件为 2 MiB；超出预算时透传原始内容及后续数据，不截断、不注入错误事件。无效 JSON、压缩响应及上游错误保留原状态和正文。还原异常时保留尚未交付的内容并继续透传，网络连接本身中断仍按真实网络错误处理。常规日志不记录请求正文、响应正文和原始凭据。启用会话归档后，Guard 会加密保存选定的 Codex 会话原文。

## 验证

普通 `v*` 发布包仅包含 cpa-guard 二进制及配置、文档和许可证。本地模型使用独立的 `model-v*` 标签发布。

在仓库根目录执行以下命令。

```sh
make lint
make test
```

端到端测试启动一个真实 cpa-guard 进程和本机 HTTP 模拟上游，同时断言上游收到的占位符、原 CPA 凭据和客户端收到的原值。覆盖三种协议、普通与流式响应、工具参数、租户隔离、跨轮复用、默认文件与显式路径、缺失或无效配置、未预配置的凭据透传、并发凭据隔离、映射缓存淘汰、失败透传、热更新、503 和 SSE 错误重试、按密钥重试及模型 ACL。运行结果写入 `artifacts/tests.jsonl`；单独执行 `make test-e2e` 可生成 `artifacts/e2e.jsonl`。审计示例写入 `artifacts/masking-sample.jsonl` 和 `artifacts/masking-preview.html`，替换明细预览写入 `artifacts/masking-details-preview.html`。编译缓存、测试临时目录和二进制都在仓库目录内。

安装模型后，执行 `make test-model` 和 `make test-model-race`。测试覆盖真实权重、109 组独立 Magpie 参考输出、普通与交错 SSE、模型等待、后台缓存、持久化隐私及安装后恢复；结果写入 `artifacts/model-e2e.jsonl` 和 `artifacts/model-race.jsonl`。规则参考同样有 109 组，固定参考源码版本为 `609e483ffcad985a6da6674ba3574c87e0ca1489`。测试会规范化占位符的随机后缀，同时校验类型、对应关系及还原后的完整 JSON。

管理员原值查看与 CPA 编号关联可通过 `make test-admin-ui` 运行真实浏览器 E2E，需要可用的 `agent-browser` 和 Chrome。可通过 `AGENT_BROWSER_EXECUTABLE_PATH` 指定 Chrome 路径。该检查覆盖登录和退出、默认遮星、显示与隐藏原值、重试编号、请求取消、列表和详情计时同步、Key 编辑、删除和手机布局，生成 `artifacts/admin-ui.jsonl` 及 `artifacts/guard-*.png`。

## Key 状态与限速

在 `/guard/` 的「Key 管理」中点击「添加 Key」，粘贴完整的 API Key，无需等待首次请求。可以同时设置名称、状态、额度规则、每分钟请求数和并发上限。要从第一条请求起拦截该 Key，请在保存前选择「锁定（429）」。

添加操作只在 Guard 中保存策略，不会向上游发送请求，也不会在 CPA 中创建凭据或授予模型权限。远程操作请使用 HTTPS。保存后，列表只显示遮星后的 Key。最近请求、ACL 和已保存策略中的 Key 也会出现在列表里。重复添加不会覆盖已有设置。

要修改已有 Key，点击对应行的「编辑」。锁定立即生效，重启后仍保留。要恢复访问，将状态改为「启用」并保存。

点击「删除」并确认后，Guard 会移除当前策略和用量，保留请求记录。仅在最近请求中出现的 Key 也可从列表移除。新请求会让该 Key 按默认规则重新出现在列表中。删除操作不会撤销上游凭据或更改模型 ACL。**要阻止后续访问，请使用「锁定」或「禁用」。**

锁定期间，使用该 Key 的新代理请求（包括模型目录查询和 WebSocket 握手）始终返回 HTTP `429`，不附带 `Retry-After`。Guard 在本地拒绝请求，不转发、不重试，也不消耗 RPM 配额。请求记录显示「Key 锁定」。已建立的 WebSocket 连接收到新消息时，Guard 直接返回状态码为 `429` 的 `error` 事件。已获准的请求可以继续完成。

Key 默认启用。RPM 和并发上限默认为 `0`，表示不限。RPM 按滚动 60 秒统计用户请求，含模型目录查询。Guard 内部重试不会重复计数。并发从请求获准开始，持续到响应或 SSE 整段发送结束，WebSocket 则持续到连接关闭。锁定和解锁保留原有的 RPM 和并发上限。

从 v0.3.19 起，查询模型列表的 `GET /v1/models`（含 `?client_version=…`）不占用 Key 的并发名额。即使该 Key 的并发已满，仍可查询模型列表。查询仍受 Key 状态、额度、RPM、模型 ACL 和全局 `max_inflight` 约束。WebSocket 升级和模型调用仍占用并发名额。

Key 管理默认每 2 秒更新当前并发、用量和状态。可单独选择 5 秒、10 秒、30 秒、60 秒或关闭，不受请求列表刷新设置影响。切回 Key 管理时立即读取最新数据。当前并发取自刷新时刻，两次刷新之间已经结束的短请求可能不会显示。已完成一轮响应的 WebSocket 在关闭前仍占一个名额。

选择「禁用（403）」时，Guard 返回 `403`。锁定、超过 RPM 或并发上限时，客户端收到 `429 Too Many Requests`。响应不包含具体原因和 `Retry-After`。上游 HTTP `429` 仍按配置重试，最终返回给客户端时，Guard 会移除上游响应头和正文，返回相同的通用错误。上游 WebSocket 的 `429` 错误事件也使用通用提示。管理员可以在请求记录中查看拦截原因。

未配置策略的 Key 保持原有鉴权行为。原模型 ACL 和全局 `max_inflight` 继续生效。已配置策略的 Key 使用模糊或多来源凭据时，Guard 会拒绝请求，防止绕过限制。

### Credit 额度

1. 打开「Key 管理」中的「额度规则」，点击「新建规则」，填写名称、周额度、月额度和每月起始日。额度和追加数量支持 `500K`、`1.5M`、`1B` 等写法，大小写均可，分别代表 500,000、1,500,000 和 1,000,000,000 Credit。换算后必须为整数。页面每三位用英文逗号分隔，也可以直接粘贴已分组的数字。
2. 在「模型用量」中核对每个 Token 消耗的 Credit。弹窗按已启用的周、月额度中较小的一项预览各模型可用的 Token 数。如需为特定模型定价，点击「添加模型」，填写完整模型 ID 和每 Token 扣减的正整数，再点击「保存规则」。
3. 点击「添加 Key」或对应行的「编辑」，选择规则并保存。使用「自定义」可单独设置该 Key 的额度，采用默认模型倍率。

修改已绑定的规则会更新所有绑定 Key 的额度和后续请求的倍率。每个 Key 的用量和追加额度相互独立，已扣减的 Credit 不按新倍率重新计算。只想修改部分 Key 时，先复制规则并另存，再为这些 Key 选择新规则。解除所有绑定后才能删除规则。

#### 周期和追加

周、月额度都按 Key 汇总所有模型的 Credit。每次消耗同时计入两个已启用的周期。任一额度设为 `0` 时，该周期不限量并暂停累计。修改额度、切换规则、锁定或解锁都保留当期已有用量。

| 周期 | 开始与重置 |
| --- | --- |
| 周 | 启用周额度后，从首次放行的模型请求开始，每 7 天（168 小时）重置。查看模型目录、打开管理页或仅建立 WebSocket 连接不会启动计时。重启和空闲期不改变起点。 |
| 月 | 每月指定日零点按 [`guard.timezone`](configuration.md#时区) 重置，默认北京时间每月 1 日。起始日可选 1 至 31 日。短月取当月最后一天，下个月仍按指定日计算。 |

点击「追加」，选择周或月并核对到期时间。追加额度仅在选中周期的本期有效，到期后清零，基础额度保持不变。已获准的请求可以继续完成，并发请求或最后一次请求可能导致超额。追加额度先抵扣超额部分。跨周期的流式请求按收到每次用量增量的时间扣减。

#### 模型倍率

消耗的 Credit 等于上游报告的 Token 数乘以模型倍率。可用 Token 数等于额度除以倍率，向下取整。下表以 160,000,000 Credit 为例，假设全部额度用于同一个模型。默认倍率参考 [OpenAI API 标准价格](https://developers.openai.com/api/docs/pricing/) 中短上下文、非缓存的输入和输出单价，查询日期为 2026 年 12 月 31 日。

| 模型系列 | 每百万输入 Token（美元） | 每百万输出 Token（美元） | 每 Token 默认扣减 | 可用 Token |
| --- | ---: | ---: | ---: | ---: |
| Luna（GPT-6 Luna） | 0.10 | 0.50 | 1 Credit | 160,000,000 |
| Sol（GPT-6.2 Sol） | 2.00 | 10.00 | 20 Credit | 8,000,000 |
| Astra（GPT-6.3 Astra） | 8.00 | 40.00 | 80 Credit | 2,000,000 |

例如，1,000 个 Sol Token 会从已启用的周、月额度各扣减 20,000 Credit。缓存输入、不同服务档位或其他模型版本的价格可能不同。倍率用于管理额度，实际费用以供应商账单为准。

优先按请求模型匹配完整 ID，再匹配 Luna、Sol 或 Astra 系列。例如，`gpt-6-sol`、`gpt-6.1-sol` 和 `gpt-6.2-sol` 共用 Sol 倍率。单独为某个完整 ID 设置倍率后，只有该 ID 使用单独设置的值。请求模型未匹配时，使用上游返回的模型按相同顺序查找，最后使用「其他模型」的倍率，默认值为 1。模型名不区分大小写。

额度、追加量、倍率和用量均使用有符号 64 位整数。单个周期的总额上限为 9,223,372,036,854,775,807 Credit。超过上限的设置或追加请求会被拒绝。实际扣减超出范围时，计数停在上限，后续请求按额度耗尽处理。管理接口将超过 9,007,199,254,740,991 的额度和计数以十进制字符串返回，页面用 `BigInt` 计算。逗号只用于界面显示。

#### 额度耗尽

周额度或月额度耗尽时，Guard 会拦截新请求和已建立 WebSocket 连接上的新消息。HTTP 返回 `429` 和以秒为单位的 `Retry-After`。WebSocket 返回状态为 `429` 的错误事件。两者的 `error` 对象均包含以下字段。

| 字段 | 含义 |
| --- | --- |
| `code` | `credit_quota_exhausted` |
| `weekly_reset_at`、`monthly_reset_at` | 已耗尽周期的重置时间，使用带时区的 RFC3339 时间戳 |
| `reset_at` | 最早可重试时间。两个周期都耗尽时取较晚的重置时间 |
| `retry_after` | 距最早可重试时间的秒数，向上取整 |

#### 用量来源

Guard 只统计最终交付的成功 HTTP `POST` 响应和 WebSocket 响应事件。内部重试丢弃的响应不计入额度。请求详情显示原始 Token 数和扣减的 Credit，WebSocket 按连接显示合计。日志分别使用 `tokens_charged` 和 `credits_charged`。

| 上游返回的用量 | 统计方式 |
| --- | --- |
| OpenAI JSON、SSE 和 Responses WebSocket | 优先用 `usage.total_tokens`，缺少总数时合计输入和输出。支持 `input_tokens`、`output_tokens` 及 `prompt_tokens`、`completion_tokens` |
| Anthropic Messages | 合计输入、缓存创建、缓存读取和输出。流式响应合并 `message_start` 和 `message_delta`，累计值只扣增量 |
| Gemini JSON、流式数组和 SSE | 优先用 `usageMetadata.totalTokenCount`，缺少总数时合计提示、候选和思考 Token |

对设置了额度的 Key，Guard 会在 `/v1/chat/completions` 和 `/v1/completions` 的流式 JSON 请求中启用 `stream_options.include_usage`。自动补充仅适用于 8 MiB 以内的未压缩请求。Guard 请求上游返回未压缩响应，按事件读取 SSE。单个 SSE 事件、普通 JSON 响应及压缩响应的用量解析上限为 16 MiB。

**缺少有效用量时，Guard 不估算扣费。** 客户端提前断开、上游不返回用量或响应超出解析上限时，可能无法计量。管理员可在请求详情中查找「未获取 Token 用量」，或在日志中查询 `token_usage_missing`。对外分发 Key 前，请验证所用模型和传输方式都能返回用量，并限制客户端直接访问 CPA。

### 备份与恢复

Guard 将命名规则、绑定关系和每个 Key 的策略保存在 `state/keys.toml`，将周周期起点、用量、当期追加额度和更新时间保存在独立的 SQLite 数据库 `state/keys.toml.usage.sqlite`。数据库按 Key 的 SHA-256 标识记录，不保存完整 Key，也无需启用会话归档。自定义 `guard.key_state_file` 或 `GUARD_KEY_STATE_FILE` 时，数据库路径为策略文件路径加上 `.usage.sqlite`。

升级前备份策略和原有用量文件。从 v0.3.16 升级时，Guard 自动升级 SQLite 表，原月额度、已用量和追加额度按 1 Token 对应 1 Credit 保留，周额度默认关闭。新请求按模型倍率扣减。如果测试过支持小数的开发版，请先将自定义倍率改为正整数。迁移开发版用量时，各周期已用量向上取整，追加额度保持不变。

首次启动时，Guard 将旧版 `state/keys.toml.usage/` 里的累计值作为本期已用量导入，原总额作为月额度，默认每月 1 日重置。原文件保留，`-check-config` 仅校验。迁移成功后，策略文件中的 `usage_store = "sqlite"` 表示已启用数据库。数据库丢失或损坏时，Guard 会停止启动，避免重复导入旧余额。

每套状态文件供一个 Guard 实例使用。停机备份和恢复时，同时保留策略文件和数据库。运行中写入失败时，Guard 暂存内存中的用量并拦截该 Key 的后续请求。修复存储后，在「Key 管理」中点击「编辑」并重新保存该 Key。重启会清空 RPM 和并发计数。

未设置任何额度的 Key 默认不限量。旧版本无法读取新增的周额度、命名规则或数据库结构。回退前停机并恢复升级前的配置、策略和用量备份。旧备份不包含升级后的用量和追加额度。

v0.3.14 可以直接读取旧版策略。v0.3.13 无法读取含 `locked = true` 的策略文件。如果需要回退到 v0.3.13，请先在新版界面中将所有锁定的 Key 改为「禁用（403）」并保存，以便回退后继续拒绝这些请求。

Key 更新接口使用现有管理员认证及每个进程独立的 CSRF 标记；保存失败时原策略继续生效。运行时浏览器脚本已内嵌进 Go 二进制，部署服务器不需要 Node。开发时 `make lint` 会安装锁定的 ESLint 依赖并检查脚本命名、目录、禁用写法和禁止源代码注释的规则，需要 Node 24。

运行 `make test-token-quota` 可复现周月重置、规则复用、额度追加、SQLite 迁移、删除、限速和 `429` 重试时间 的测试，结果保存在 `artifacts/token-quota.jsonl`。运行 `make test-admin-ui` 可验证管理页并生成 `artifacts/guard-token-*.png`。

## Codex 模型目录兼容

`GET /v1/models?client_version=...` 属于客户端发现模型的正常请求。guard 支持标准 `data[].id` 和原生 `models[].slug`/`models[].id` 目录，保留模型能力元数据，并继续按原 ACL 过滤目录。没有模型限制的 Key 直接透传目录；受限 Key 只允许已知的 `client_version` 查询参数，其他查询仍受原 ACL 限制。实际模型调用权限不会因此扩大。
