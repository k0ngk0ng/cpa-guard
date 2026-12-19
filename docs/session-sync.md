# Codex 会话同步 API

从 v0.3.12 开始，外部程序可以定时查询变更，按请求下载新增的 JSONL。同步运行在 Guard 和外部程序之间，Codex 客户端无需改动。

## 启用

先启用[会话归档](sessions.md#启用)。用 `openssl rand -hex 32` 生成一个独立的随机令牌，在 `config.toml` 已有的 `[sessions]` 中增加一行，然后重启 Guard。

```toml
sync_token = "替换为生成的随机令牌"
```

令牌长度为 32 至 1024 个可见 ASCII 字符，不含空格。留空或省略时，API 返回 `404`。更换令牌后重启即可撤销旧令牌。

**令牌可以读取所有已归档会话的未脱敏原文。** `allow_keys` 只控制采集范围。请通过 HTTPS 访问，保护配置、下载文件和备份，不要记录认证头。请单独生成令牌，勿复用管理员密码、CPA Key 或归档密钥。外部程序无需持有 `sessions.key`，也无需登录管理页。

## 获取变更

所有接口仅接受 `GET`。请求头使用 `Authorization: Bearer <sync_token>`。以下示例将这一行请求头存入只有同步程序可读的 `guard-sync.header`，避免令牌出现在 URL 或命令行参数中。

```sh
curl --fail --silent --show-error --header @guard-sync.header \
  'https://guard.example.com/guard/api/v1/sessions?limit=50'
```

首次省略 `cursor`。后续请求带上上次保存的 `cursor=<next_cursor>`。游标按原值保存，作为查询参数时做 URL 编码。`limit` 默认 50，范围为 1 至 200。

```json
{
  "items": [
    {
      "id": "0d1be6c63118d8325ae58a8a681dd792b97cbf521ad54a3709dffcdc40d87520",
      "session_id": "example-session",
      "generation": "example-first-request",
      "requests": 12,
      "items": 36,
      "updated_at": "2026-12-19T08:30:00Z",
      "deleted": false
    }
  ],
  "next_cursor": "34a31dd49ae18637434d5611169b1f07.42.0",
  "has_more": false
}
```

- `id` 是 Guard 的归档 ID，下载和本地索引都用它。同一 `session_id` 经不同 CPA Key 上传会分开归档。
- `generation` 标识本次归档。删除后重新采集时，`id` 可以相同，`generation` 会改变。
- `requests` 是已归档的请求总数，增量下载按这个计数。条目内的 `items` 是消息项总数。`updated_at` 使用 UTC。
- 同一归档的多次变更会合并。翻页期间有新请求时，后续页可能再次出现同一 `id`。
- 手动删除、到期清理和容量清理都会产生 `deleted: true` 的记录，仅含 `id`、`updated_at` 和 `deleted`。删除记录按 `retention_days` 保留，默认 30 天。若期间重新采集了该会话，会返回新一代归档。

## 下载审计归档

`GET /guard/api/v1/sessions/{id}/archive.jsonl` 默认返回所有分支的[完整归档](sessions.md#完整归档的-jsonl-结构)。大对象内容会嵌回原记录。要只取新增请求，请传入列表中的 `generation` 和请求范围。

例如，本地已保存前 9 次请求，列表中的 `requests` 现为 12。以下请求只下载第 10 至 12 次请求的新增记录。即使下载时已有第 13 次请求，本次结果也只到第 12 次。

```sh
curl --fail --silent --show-error --header @guard-sync.header \
  'https://guard.example.com/guard/api/v1/sessions/0d1be6c63118d8325ae58a8a681dd792b97cbf521ad54a3709dffcdc40d87520/archive.jsonl?generation=example-first-request&after=9&through=12' \
  --output part-10-12.jsonl
```

| 参数 | 含义 |
| --- | --- |
| `after` | 跳过已保存的请求数，默认 0。大于 0 时必须传 `generation` |
| `through` | 包含的最后一次请求序号，从 1 开始。默认取下载开始时的最新请求 |
| `generation` | 校验归档是否已重建。首次下载也建议传入 |

响应头 `X-Guard-Generation` 和 `X-Guard-Through` 给出实际归档版本和结束序号。`after` 和 `through` 相等时响应体为空。每次请求可能产生多行 JSONL，增量文件会引用前面已保存的记录。按请求顺序拼接各段即可得到完整归档。

## 定时同步流程

1. 读取上次成功保存的游标并获取一页变更。本地为每个 `id` 保存 `generation` 和已写入的请求数。
2. 遇到 `deleted: true` 时标记归档已删除。是否清理本地副本由同步程序的保留策略决定。
3. 新归档或 `generation` 改变时从 0 开始，单独保存新一代文件。同一代已有部分数据时，从本地计数下载到列表中的 `requests`。计数相同可跳过。
4. 先写临时文件，确认 HTTP 传输完整、响应头符合预期、`type = "request"` 的记录数等于 `through - after`，再提交文件和计数。可用 `id`、`generation` 和请求范围命名分段文件，重试时替换同一段，避免重复追加。
5. **整页处理成功后才保存 `next_cursor`。** `has_more` 为 `true` 时立即翻页，否则等到下次轮询。下载中断时丢弃未完成的临时文件，保留原游标重试。

| HTTP 响应 | 处理方式 |
| --- | --- |
| `400 invalid_parameters` | 检查参数名、重复参数、页大小和请求范围 |
| `401 unauthorized` | 检查 Bearer 令牌和反向代理是否转发认证头 |
| `404 not_found` | 列表返回时检查归档和同步配置。下载返回时从原游标重查，确认是否已删除 |
| `405 read_only` | 仅支持 `GET` |
| `409 refresh_session` | 归档版本或请求范围已变化。从原游标重查列表，核对 `generation` 和计数后重试 |
| `409 reset_cursor` | 索引重建或游标错过了已清理的删除记录。省略游标重新遍历全部页，完成后再核对本地缺失项 |
| `500 archive_unavailable` | 保留原游标，检查归档文件和服务日志 |

## 导出到 Codex

`GET /guard/api/v1/sessions/{id}/rollout.jsonl` 返回可用于 `codex resume` 的文件。默认导出最近一次请求所在的分支。指定 `request_id` 时，导出范围从该分支起点到所选请求，包含其回答。请求 ID 取自审计归档里 `type = "request"` 的记录。

`model_provider` 默认为 `openai`。若目标电脑的 Codex 配置使用 `custom`，可传 `?model_provider=custom`。每次导出生成新的 UUID，请保留响应头 `Content-Disposition` 中的文件名，按[恢复步骤](sessions.md#在另一台电脑上恢复)保存。定时增量备份请使用 `archive.jsonl`，续聊文件每次都包含完整分支。
