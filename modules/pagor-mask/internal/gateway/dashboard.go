package gateway

import "html/template"

var dashboardPage = template.Must(template.New("masking").Funcs(template.FuncMap{"reason": auditEntry.description}).Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta http-equiv="refresh" content="10"><title>脱敏记录 · Pagor Mask</title>
<style>
:root{color-scheme:light dark;font:16px/1.5 system-ui,sans-serif;--ink:#152521;--soft:#50615b;--line:#c8d3ce;--paper:#fafcfb;--block:#8a341d}
@media(prefers-color-scheme:dark){:root{--ink:#d9e7df;--soft:#a5b9ae;--line:#3b5248;--paper:#13221c;--block:#ffb39e}}
body{margin:0;background:var(--paper);color:var(--ink)}main{max-width:1100px;margin:auto;padding:36px clamp(16px,4vw,48px)}header{border-bottom:1px solid var(--line);padding-bottom:18px}h1{font-size:1.65rem;margin:0}small,th,time{color:var(--soft)}dl{display:flex;gap:3rem;margin:24px 0}dt{font-size:.875rem}dd{margin:0;font:600 1.8rem/1.4 system-ui;font-variant-numeric:tabular-nums}.scroll{overflow-x:auto}table{border-collapse:collapse;width:100%;font-size:.875rem}th,td{text-align:left;vertical-align:top;padding:10px 12px 10px 0;border-bottom:1px solid var(--line)}th{font-weight:500;white-space:nowrap}time,code{white-space:nowrap}code{font-size:.8rem}.blocked{color:var(--block);font-weight:600}caption{text-align:left;font-weight:600;padding:6px 0}p{color:var(--soft)}
</style></head><body><main><header><h1>脱敏记录</h1><small>Pagor Mask</small></header>
<dl><div><dt>已脱敏请求</dt><dd>{{.Masked}}</dd></div><div><dt>已拦截请求</dt><dd>{{.Blocked}}</dd></div></dl>
{{if .Rows}}<div class="scroll"><table><caption>最近事件</caption><thead><tr><th>时间（UTC）</th><th>处理结果</th><th>客户</th><th>接口</th><th>命中类型及次数</th><th>请求编号</th></tr></thead><tbody>{{range .Rows}}<tr><td><time>{{.Time.Format "01-02 15:04:05"}}</time></td><td class="{{.Action}}">{{reason .}}{{if .Status}} · {{.Status}}{{end}}</td><td>{{.Client}}</td><td><code>{{.Path}}</code></td><td>{{range $kind,$n:=.Kinds}}<div>{{$kind}} × {{$n}}</div>{{else}}—{{end}}</td><td><code>{{.RequestID}}</code></td></tr>{{end}}</tbody></table></div>{{else}}<p>尚无脱敏或拦截记录。</p>{{end}}</main></body></html>`))
