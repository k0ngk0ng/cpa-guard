端到端测试启动真实的网关子进程和本机 HTTP 模拟上游，只使用测试凭据。每次运行通过 make test 生成 artifacts/e2e.jsonl。覆盖的失败场景包括身份凭据缺失或无效、未知协议路径、无效或超限请求、规则拦截、附件、上游错误、跨客户占位符误还原、工具参数转义错误、流式标记被拆分和并行输出串流。请求被拒绝时，断言上游调用数不变。正常往返同时检查上游实际接收的请求和客户端读出的响应。

热更新用例验证保存配置后的第一条请求、解析失败回退、凭据轮换、在途 SSE 请求和模型不可用时的阻断。运行 `make model && make test-model` 可验证真实权重在本机的识别与还原。模型安装需要网络，测试阶段仅访问本机。

审计用例使用客户请求编号关联响应、JSON 日志与管理员页面，并检查普通客户访问受限及敏感值缺席。`make test` 生成 `artifacts/masking-sample.jsonl` 和静态样例 `artifacts/masking-preview.html`。

从仓库根目录运行以下命令可复测完整请求链。测试同时启动 Mask 和 cpa-guard，检查模拟上游收到的占位符和 CPA 凭据，以及客户端收到的还原文本。GitHub Actions 使用相同用例。

```sh
mkdir -p .work
go build -o .work/cpa-guard .
PAGOR_MASK_TEST_CPA="$PWD/.work/cpa-guard" make -C modules/pagor-mask test
```
