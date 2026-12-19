# Codex 会话归档

Guard 在服务器上记录经过代理的 Codex 会话。客户端沿用现有连接，无需部署插件。归档默认关闭，与 Mask 和重试策略独立。

**启用前请确认采集范围和访问权限。** 会话可能包含未脱敏的源代码、个人信息、工具输出和密钥。归档在磁盘上加密，登录管理页的管理员可以查看、下载和删除所有归档。下载的 JSONL 为明文。建议仅对已获授权的 Key 开启，并通过 HTTPS 访问管理页。

## 启用

在 `config.toml` 中指定要采集的 CPA Key，然后重启 Guard。

```toml
[sessions]
enabled = true
allow_keys = ["your-cpa-key"]
```

登录 `/guard/`，打开「Sessions」。如果还没有管理员密码，在已有的 `[mask]` 表中设置 `admin_key` 即可。无需启用脱敏。

### 归档密钥

从 v0.3.10 开始，首次启用新归档时，Guard 自动生成 32 字节随机密钥，保存为配置目录下的 `state/sessions.key`，权限为 `0600`。重启时复用。更改 `directory` 不会移动密钥。`-check-config` 和 `-health-url` 不创建文件。

密钥用于加密和解密会话原文。**请单独备份密钥，丢失后无法解密历史。** 已有归档缺少原密钥时，Guard 会停用归档并继续转发。

从 v0.3.9 升级时，若已有记录，可将原密钥的值原样写入 `[sessions]` 下的 `encryption_key`，移除 `encryption_key_env`。确认能读取旧会话后再撤掉旧环境变量。保护好含有密钥的配置文件。

### 可选设置与默认值

| 选项 | 行为 |
| --- | --- |
| `enabled` | 默认 `false`。修改会话配置后需重启 |
| `directory` | 默认 `state/sessions`，相对配置文件所在目录。一个归档目录供一个 Guard 实例写入 |
| `allow_keys` | 启用时必须提供非空名单。`["*"]` 匹配所有有明确凭据的 Codex 请求。此名单不会授予模型访问权 |
| `sync_token` | 默认关闭[只读同步 API](session-sync.md)。设置后，持有此令牌的程序可以下载全部归档原文 |
| `encryption_key` | 可直接填入至少 32 字节的固定密钥，优先于其他来源。留空时默认由 Guard 管理 |
| `encryption_key_env` | 兼容旧配置。显式指定后，若未填写 `encryption_key`，需提供对应环境变量。旧归档未配置这两项且没有本地密钥文件时，仍可使用原 `GUARD_SESSION_KEY` |
| `retention_days` | 默认 30。按会话最后活动时间保留，范围为 1 至 36500 天 |
| `max_storage_gb` | 默认 50，单位为 GiB。统计加密 JSONL 与大对象，另需预留索引、临时文件和正在写入的数据空间 |
| `capture_attachments` | 默认关闭。省略识别出的图片、音频和文件内容，保留类型与摘要。工具输出中的普通文本仍会保存 |
| `capture_raw_sse` | 默认关闭。开启后额外保存解压后的最终 SSE 文本。禁用附件采集时，含媒体标记或无法完整解析的流会跳过此项 |

## 采集边界

Guard 在 ACL 和限流检查通过后读取脱敏前的请求，从最终响应写出层采集成功写入的字节。上游重试时丢弃的响应不会进入归档。网络写入成功不能证明用户已收到数据。中断、取消和不完整的流会保留已组装的内容并标记结果。

仅处理 `POST /v1/responses` 和 `POST /v1/responses/compact` 的 JSON 请求，支持未压缩、gzip 和 Zstandard。解压仅用于归档，不会扩大 Mask 的处理范围。现有代理的 ACL、脱敏、重试与透传规则继续生效。WebSocket 帧、其他 Agent 和其他协议不在采集范围内。

从 v0.3.11 开始，Guard 也识别 [iOS 和 Android 远程客户端](https://github.com/openai/codex/blob/14cc20e95e9a22439fdd9a5ae1a52a6b3269263e/codex-rs/app-server/src/request_processors/thread_resume_redaction.rs#L13) 的 `codex_chatgpt_ios_remote`、`codex_chatgpt_android_remote` 以及 [桌面端](https://github.com/openai/codex/blob/14cc20e95e9a22439fdd9a5ae1a52a6b3269263e/codex-rs/login/src/auth/default_client.rs#L149) 的 `codex_chatgpt_desktop`。升级前跳过的请求没有入库。若后续请求重新上传历史，Guard 可以从中恢复可见消息。

Guard 通过 Codex 的 `Originator`、`User-Agent`、`client_metadata.originator` 或携带 `session_id`、`thread_id` 信息的 `x-codex-turn-metadata` 识别请求。客户端声明的标识仅用于分类。模型名、`prompt_cache_key` 和普通会话头都不足以单独触发采集。代理若改写这些标识，可能影响识别。

归档按原始 Key 的指纹和会话 ID 隔离。优先读取请求正文中的 Codex 元数据，再读取兼容头 `session-id`、`session_id` 和 `thread-id`。缺少会话 ID 时使用 `thread_id`。两者都缺失时，已识别的 Codex 请求独立归档。Guard 不保存认证头、Cookie 或完整 HTTP 头。

## 请求已完成，为什么没有会话

「已完成」表示代理已完成响应。开启归档后，在「请求」页查看 Responses 请求的详情。归档成功后会出现「查看会话」。如果显示「归档中」，可刷新详情。若显示「未识别为 Codex」或「Key 不在采集名单」，请核对客户端标识和 `sessions.allow_keys`。若显示「归档失败」，请检查归档目录的权限和磁盘空间。

## 回溯和导出

打开会话后，列表按 Thread 分组。每次请求占一行，组内按归档顺序从上到下排列。点击一行或「详情」，才会读取这次请求的新增消息原文。工具调用和结果可展开，大段消息按需加载。可随时隐藏原文或关闭弹窗。「请求详情」可查看实时请求记录，记录离开内存窗口后会展示已归档的时间点。

例如，Codex 本次上传了 1266 项输入，其中开头 1265 项和已有历史一致，列表会显示「输入 +1」，详情会显示「已存历史输入 1265 项」。这些项可以是消息、工具调用或工具结果。Guard 只保存新增内容，导出时会沿当前分支补齐历史。

- 「导出完整归档」下载 `guard-archive-*.jsonl`，用于审计。文件包含所有分支、上下文引用、消息和请求记录。大对象会嵌回对应记录。
- 顶部的「导出到 Codex」会下载最近一次归档请求所在的分支，生成用于续聊的 `rollout-*.jsonl`。
- 每行的「导出到这条」会沿父节点回溯到分支起点，包含所选请求和它的回答。比如同一分支从上到下有 A、B、C 三次请求，选 B 会导出 A 和 B，排除 C 和其他分支。
- 「删除」在确认后移除整个会话及其大对象。此操作无法撤销。客户端后续重新上传的历史可能再次进入新归档。

### 在另一台电脑上恢复

仅恢复可信来源的会话。文件含有未脱敏的消息、历史指令和工具输出。每次导出都会分配新的 UUID，以便和本机原会话分开保存。

1. 在 `/guard/` 的「Sessions」中打开会话，点击顶部的「导出到 Codex」。若要恢复指定的 Thread 或更早的历史，请在目标请求旁点击「导出到这条」。
2. 使用默认提供商时，保留空白，直接点击「确定」即可，默认值为 `openai`。如果目标电脑的 `~/.codex/config.toml` 中写着 `model_provider = "custom"`，则填写 `custom`。成功导出后，此浏览器会记住该标识。请勿填写 API Key 或模型名。
3. 按下载后的提示保留文件名，将文件复制到 `~/.codex/sessions/YYYY/MM/DD/`。目录日期以弹窗为准。目录不存在时先创建。若配置了 `CODEX_HOME`，配置文件和会话目录的根路径均使用该值。
4. 在目标项目目录打开终端，运行弹窗中的 `codex resume <UUID>`。直接使用导出文件的新 UUID，避免受最近会话列表的项目筛选影响。

旧版分支文件和完整审计归档不能直接用于续聊。若 Guard 中仍有原会话，请从「Sessions」重新导出，保留原文件作为备份。

提示 `no rollout found` 时，检查目录、文件名、UUID 以及浏览器是否给文件名追加了编号。提示 `modelProviderNotConfigured` 时，核对目标电脑的提供商标识，重新导出并使用新命令。恢复操作不需要复制 SQLite 数据库。

Guard 只能恢复经过代理的内容。客户端本地审批、未上传的工具结果、已省略的附件和未采集的前序上下文无法补回。消息时间为 Guard 初次观察到该项的请求或响应时间。恢复会话不会复制项目文件。

### 定时同步

外部程序可通过[只读同步 API](session-sync.md)查询变更，按请求增量下载完整归档，或直接导出指定分支的 Codex 文件。仅使用管理页时可以省略 `sync_token`。

### 完整归档的 JSONL 结构

每行包含 `timestamp`、`type` 和 `payload`。时间为 UTC。消息和请求通过 `request_id` 关联现有 Guard 请求记录。

| 类型 | 内容 |
| --- | --- |
| `session_meta` | 会话 ID、遮星 Key |
| `context` | 首次出现的一组 `instructions`、`tools`，后续请求通过 `context` 编号引用 |
| `response_item` | 原始输入或最终输出中的一项。`seq` 是会话内的消息编号，`parent` 指向上一项，`source` 指示输入或输出 |
| `request` | Thread、Turn、模型、结果、重试次数、用量、脱敏和还原时间。`prefix` 为已复用的输入项数，`input_head` 和 `output_head` 分别指向输入和输出末项 |
| `sse` | 可选的流式响应原文 |

Guard 以父节点和消息指纹匹配历史。重传相同前缀时只写新增消息和本次请求记录。连续两次发送相同文本时，两条消息的位置不同，均会保留。历史回退或切换分支时保留原路径。`previous_response_id` 在同一 Thread 内查找前序响应，找不到时标记 `missing_base`。压缩请求标记为 `compaction`。

`masked_items` 记录本次请求中发生替换的输入消息编号。`first_masked_items` 仅记录首次发生替换的编号。工具定义等消息之外的匹配计入请求的类型统计。未执行、未命中、仅提醒、已替换和异常透传分别呈现。[请求时间点](masking.md#请求时间点)列出了具体时刻。

## 存储和恢复

`archives/<会话摘要>/rollout.jsonl` 和同目录下的 `blobs/` 是归档数据。单条较大的内容存放在 `blobs/` 中，同一会话内按内容复用。Guard 使用 AES-256-GCM 加密数据，文件权限为 `0600`。`index.sqlite` 保存定位所需的时间、计数、遮星 Key、请求编号和文件偏移等元数据。

- 备份时先停止写入，再备份整个归档目录。独立保存相应的加密密钥。
- 缺少索引时，启动会扫描 JSONL 重建索引。异常退出留下的未提交尾部会回退到最后一条完整请求。索引损坏时，停止服务并备份目录，再移开索引文件后启动。保留原始归档和大对象。
- 启动时无法打开归档或验证原密钥时，Guard 会输出告警、停用归档并继续转发。检查原密钥、文件权限、剩余磁盘空间和其他写入进程。密钥文件必须是仅服务账户可读写的普通文件。
- 启动时和每小时按最后活动时间清理过期会话。容量超限时异步删除最早活动的整个会话，直到回到限额以内。备份、已下载的文件和实时请求列表各自独立。

记录器使用有界队列，输入上限为 64 MiB 和 65,536 项，响应上限为 24 MiB，同时按 128 MiB 的采集字节预算限制在途任务。上限适用于归档，不改变代理请求上限。队列拥塞、超限或写入失败可能导致记录不完整。会话列表会提示当前进程累计的归档异常。进程正常退出时会等待已提交的写入任务结束。

## 验证

已使用 Codex CLI `0.179.0` 验证 `codex resume <UUID>` 和 `codex exec resume <UUID>`。运行 `make test-codex-resume` 可复现，需要本机有 `codex`、`agent-browser` 和 Chrome。该测试在独立的 `CODEX_HOME` 中运行真实 CLI，使用本地模拟 Responses 服务。它检查空目录和已有会话目录的导入、交互界面回放、再次续聊、浏览器下载及工具消息顺序。结果写入 `artifacts/codex-resume.jsonl` 和 `artifacts/guard-session-restore.png`。

运行 `make test-sessions` 可生成 `artifacts/sessions.jsonl`、`artifacts/session-sample.jsonl` 和 `artifacts/session-branch.jsonl`。测试使用模拟 CPA 上游与合成消息，覆盖前缀复用、分支、跨 Key 隔离、重试、压缩、断流、附件和重启恢复。运行 `make test-admin-ui` 可用浏览器验证管理页，并生成 `artifacts/guard-session*.png`。
