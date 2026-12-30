# 统一配置

从 v0.3.0 开始，cpa-guard 默认读取工作目录中的 `config.toml`。使用安装器时，路径为 `/home/cliproxy/cpa-guard/config.toml`。配置包含原 `.env` 的代理和重试设置、模型 ACL、Mask 策略及种子。

```sh
cp config.example.toml config.toml
./cpa-guard -check-config
```

文件存在时，以它为唯一的业务配置来源，不再读取旧 `mask.json`、`model-acl.toml` 或旧环境变量设置。`CONFIG_FILE` 可覆盖统一文件的路径。默认文件不存在时，继续使用原环境变量、JSON Mask 和独立 ACL 配置；显式路径缺失、损坏的符号链接、无效 TOML 或业务配置中的未知字段、越界数值会阻止启动。仅 Mask 的配置错误会停用脱敏并继续代理；安装器使用的 `-check-config` 仍会严格报错。

相对文件路径以 `config.toml` 所在目录为基准。配置包含种子和 API Key，应设置为仅服务账户可读，例如所有者 `cliproxy:cliproxy`、权限 `0640`。

## 配置分组

| 分组 | 内容 |
| --- | --- |
| `[guard]` | `app_port`、可选的 `listen_addr`、`upstream_url`、`timezone`、正文与并发上限、连接超时、日志和临时目录 |
| `[retry]` | 重试次数、等待预算、退避、状态码、429 开关、SSE 缓冲，以及使用重试的 `allow_keys` |
| `[models."模型名"]` | 与原 TOML ACL 相同的模型访问规则，使用 `allow_keys` |
| `[legacy_acl]` | 迁移旧 JSON 的按 Key 模型白名单，保留未知 Key 拒绝访问的语义；不能与 `[models]` 同时使用 |
| `[sessions]` | [Codex 会话归档](sessions.md)，默认关闭。设置 `enabled = true` 和 `allow_keys` 即可，Guard 默认自动管理归档密钥。可选的 `sync_token` 用于[只读同步 API](session-sync.md) |
| `[mask]` | `enabled`、`seed`、`allow_keys`、可选的 `admin_key` |
| `[mask.policy]` | 关键词、规则、放行值、动作、分类、附件策略，与原 Mask JSON 的同名字段一致 |
| `[mask.local_model]` | 模型目录、阈值、自动或严格模式、等待预算及缓存目录 |

`[guard]` 和 `[retry]` 中的数值单位及默认值与旧环境变量相同。例如，`MAX_ATTEMPTS` 对应 `retry.max_attempts`，`MAX_BODY_BYTES` 对应 `guard.max_body_bytes`，毫秒字段仍以 `_ms` 结尾。完整字段见 [config.example.toml](../config.example.toml)。

`guard.listen_addr` 优先于 `guard.app_port`。`retry.retry_statuses` 必须是非空的 HTTP 状态码数组。模型规则中的 `allow_keys` 必填，未列出的模型继续允许访问。

## 时区

请求列表、详情、Codex 会话和 Credit 月额度重置共用 `guard.timezone`，默认为北京时间（UTC+8）。在已有的 `[guard]` 下设置 IANA 时区名称，保存后重启服务。旧环境变量为 `GUARD_TIMEZONE`。

```toml
[guard]
timezone = "Asia/Shanghai"
```

也可指定 `UTC` 或 `America/New_York` 等时区。无效名称会导致配置校验和启动失败。日志、会话导出和同步接口的时间保持 UTC。时区不影响请求耗时、超时和滚动限速窗口。

## 仅指定 Key 使用 Mask

```toml
[mask]
enabled = true
seed = "替换为自己的至少32字节固定种子"
allow_keys = ["需要脱敏的CPA密钥"]

[mask.policy]
words = ["夜莺计划", "内部项目代号"]
ignore_case = true
whole_words = false

[mask.local_model]
directory = "models/astrlink-guard"
min_score = 0.8
mode = "auto"
cache_directory = "models/astrlink-guard/cache"
```

种子可用 `openssl rand -hex 32` 生成，已有部署应保留原种子。示例中的中文种子仅用于说明，部署时使用自己的随机值。

`mask.allow_keys` 精确、区分大小写地匹配请求中的原始 CPA Key。支持 `Authorization: Bearer`、`X-Api-Key`、`X-Goog-Api-Key`，多个来源、缺失、格式错误或查询参数凭据会跳过 Mask，由 guard 原有 ACL 和 CPA 处理。CPA 继续验证 Key 的有效性。

| Mask Key 列表 | 行为 |
| --- | --- |
| `["key-a", "key-b"]` | 只有指定 Key 进入 Mask，其余 Key 使用普通代理流程 |
| `[]` | 没有 Key 进入 Mask |
| `["*"]` | 所有 Key 都进入 Mask |
| 未设置 | 与旧版本一致，所有 Key 都进入 Mask |

Mask 名单只选择是否脱敏，不授予模型访问权或重试权限。模型 ACL 仍可先拒绝请求。所有请求均保留普通代理的可用性：Mask 不支持的接口、格式或超出 8 MiB 处理预算的正文继续原样转发，仍受 guard 原有 ACL 和正文上限约束。Mask 的模型故障或还原异常不会新增拒绝；旧 `block` 按替换处理，附件始终透传。

新模板默认 `enabled = false`、`allow_keys = []`，启用时需要设置种子、目标 Key 和开关。

## 增加关键词与热加载

在现有 `[mask.policy]` 中编辑 `words` 数组，保存文件即可：

```toml
[mask.policy]
words = ["夜莺计划", "内部项目代号", "客户全称"]
ignore_case = true
whole_words = false
```

Mask 已在启动时启用的实例，会在新请求中热加载关键词、规则、Key 名单和本地模型设置。修改其他字段也会对整个文件执行校验；无效编辑会保留上一次有效的 Mask 配置。进行中的请求保留开始时的选择和策略，避免在正文接收或流式响应期间改变脱敏行为。

修改监听地址、代理设置、模型 ACL、重试设置或 `mask.enabled` 后，需要重启服务。启动时关闭 Mask 的实例也需要重启才能启用。

如果需要从服务环境读取秘密，可显式设置 `mask.mask_key_env` 或 `mask.admin_key_env`；未填写 `mask.seed` 时必须明确指定种子环境变量名。统一配置模式不会自动加载旧 `.env`，环境变量需由服务部署环境提供。普通单机部署可直接使用文件内的 `seed` 和 `admin_key`。

## 迁移旧部署

迁移命令读取当前进程的旧环境配置和对应的独立 ACL、Mask 文件，将有效设置写入新的 TOML。运行前，需要让命令获得与现有服务相同的业务环境变量，并使用原服务的工作目录。它不会自动执行或加载 `.env`，也不会修改已有的配置文件。

```sh
./cpa-guard -migrate-config /home/cliproxy/cpa-guard/config.toml
./cpa-guard -check-config
```

迁移会读取尚未启用的 `mask.json`，保留已准备的模型设置；种子与管理密码从原环境变量写入文件。原相对目录转换为绝对路径，防止配置位置改变后指向其他目录。新文件权限为 `0600`，目标已存在时拒绝覆盖，输出不包含种子或 Key。原 JSON ACL 会迁移为 `[legacy_acl]`，保留空名单及未知 Key 的拒绝语义。

首次切换前备份旧文件，并确认新文件可由服务账户读取。正在运行的 v0.2.3 仍需要旧文件；准备新文件后，保留旧文件，待发布并安装 v0.3.0 后再切换。新安装器检测到 `config.toml` 时会保留它，并使服务直接读取统一文件；没有统一文件的旧部署继续使用原配置。全新安装则创建 `config.toml`。

## 发布与验证

推送 `v*` tag 后，发布工作流运行规则、真实模型和竞态检查，构建 Linux amd64、arm64 发布包，并发布正式 GitHub Release。安装器通过公开的 `releases/download/v版本号/` 地址下载。服务器升级由运维人员手动执行。

登录 `/guard/` 后，左上角「Guard」旁显示当前运行版本。执行 `cpa-guard --version` 可查看命令指向的程序版本，无需加载配置。安装新版本后，重启服务并刷新管理页，确认版本号已更新。源码构建的版本号带有 `+dirty` 时，表示构建时工作区有未提交的改动。

旧版未显示版本号时，使用安装脚本部署的实例可以从最近一次启动日志中查看版本。

```sh
sudo journalctl -u cpa-guard -o cat --no-pager -r | grep -m1 '^cpa-guard .* listening on '
```

以下命令用于验证配置，不会启动监听或发送业务请求。

```sh
./cpa-guard -check-config
./cpa-guard -health-url
```

E2E 覆盖新旧配置优先级、Key 选择、热加载、迁移、空权限名单、模型和重试权限隔离及无效配置处理。统一配置与旧配置分别运行 109 组 Magpie 规则参考和 109 组真实模型参考。结果保存到 `artifacts/tests.jsonl`、`artifacts/model-race.jsonl`。

## 升级前更新安装器

统一配置需要配套的安装器生成 systemd 服务。其他项目目录里的旧 `cpa-guard-install.sh` 可能只更新二进制，仍生成强制读取 `.env` 的服务定义；删除 `.env` 后，systemd 会在执行程序前报 `Failed to load environment files`。

使用发布包内的安装器，或先将目标版本的安装器保存到固定路径：

```sh
curl -fL https://raw.githubusercontent.com/k0ngk0ng/cpa-guard/v0.3.1/scripts/cpa-guard-install \
  -o /home/cliproxy/cpa-guard/cpa-guard-install
sudo bash /home/cliproxy/cpa-guard/cpa-guard-install --version 0.3.1
```

新安装器在切换运行版本、服务定义及重启服务之前，先用目标二进制校验已有的 `config.toml`。配置无效或目标版本不支持统一配置时，安装中止，当前版本和服务定义保持原状。健康检查失败时返回非零状态，不再报告安装成功。

回退到 0.2.x 前，需要恢复对应的 `.env`、模型 ACL 和 Mask JSON。0.2.x 不读取 `config.toml`；如果旧文件丢失，旧安装器可能生成默认 `.env`，导致重试预算和权限规则与原部署不同。保留旧文件和备份，直到确认回退路径可用。

打开 `/guard/`，在登录页输入 `[mask] admin_key` 或 `admin_key_env` 指定的管理员密码。Mask 关闭时也可登录。原 `/admin/masking` 地址会跳转到新页面。管理接口已移除 HTTP Basic 认证，自动化客户端需要通过 `POST /guard/login` 提交表单字段 `password`，并在后续管理请求中携带返回的会话 Cookie。定时同步 Codex 会话可使用[只读同步 API](session-sync.md)，无需登录管理页。

在 `/guard/` 的「Key 管理」中点击「添加 Key」，即可在首次请求前设置 [Key 状态与限速](masking.md#key-状态与限速)。Key 默认启用，周额度、月额度、RPM 和并发均不限。可通过[额度规则](masking.md#credit-额度)为多个 Key 设置相同的额度与模型倍率。每个 Key 单独计量。周额度从首次放行模型请求起每 168 小时重置，月额度在指定日零点重置。任一额度耗尽时，Guard 会返回含重置时间的 `429`。

备份和恢复时，请同时保留配置目录下的 `state/keys.toml` 和 `state/keys.toml.usage.sqlite`。前者保存策略，后者保存周周期起点、用量和当期追加额度。自定义 `guard.key_state_file` 后，数据库路径为该文件路径加上 `.usage.sqlite`。每套状态文件供一个 Guard 实例使用。详见[备份与恢复](masking.md#备份与恢复)。
