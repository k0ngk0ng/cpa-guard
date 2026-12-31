package mask

import (
	"fmt"
	"html/template"
	"time"
	_ "time/tzdata"
)

const DefaultTimezone = "Asia/Shanghai"

var defaultZone, _ = time.LoadLocation(DefaultTimezone)

func groupedCount(number any) string {
	digits := fmt.Sprint(number)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	return digits
}

func newDashboardPage(zone *time.Location) *template.Template {
	label := zone.String()
	if label == DefaultTimezone {
		label = "UTC+8"
	}
	format := func(layout string) func(time.Time) string {
		return func(value time.Time) string {
			if value.IsZero() {
				return "—"
			}
			return value.In(zone).Format(layout)
		}
	}
	return template.Must(template.New("masking").Funcs(template.FuncMap{
		"groupedCount": groupedCount, "reason": auditEntry.description, "usageURL": usageURL, "seconds": seconds, "interval": interval,
		"clock": format("15:04:05.000"), "shortClock": format("01-02 15:04:05"), "stamp": format(time.RFC3339Nano),
		"timezone": zone.String, "zoneLabel": func() string { return label },
	}).Parse(dashboardLayout + dashboardRows + dashboardDetails))
}

var defaultDashboard = newDashboardPage(defaultZone)

const dashboardLayout = `<!doctype html>
<html lang="zh-CN"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="icon" href="data:,"><title>请求记录 · Guard</title><script src="/guard/app.js" defer></script>
<style>
:root{color-scheme:light dark;font:14px/1.5 system-ui,sans-serif;--ink:#172d29;--soft:#536961;--line:#d9e4df;--paper:#f5f8f6;--card:#fff;--accent:#11664e;--tint:#e7f3ed;--warn:#a44222}
@media(prefers-color-scheme:dark){:root{--ink:#e2ede7;--soft:#a5b9ae;--line:#354c43;--paper:#111d18;--card:#182921;--accent:#98dfc5;--tint:#203e33;--warn:#ffba8b}}
*{box-sizing:border-box}
body{margin:0;background:var(--paper);color:var(--ink)}
main{max-width:1480px;margin:auto;padding:20px clamp(12px,2.5vw,36px)}
header,.tabs,.view-tools,.page-footer,.meta>div{display:flex;align-items:center;gap:10px}
header{border-bottom:1px solid var(--line);padding-bottom:14px}
header>:first-child,.page-footer span{margin-right:auto}
h1,h2,h3,p,dl,dd{margin:0}
h1{font-size:1.5rem}
#guard-version{display:inline-block;max-width:100%;font-weight:500;font-variant-numeric:tabular-nums;overflow-wrap:anywhere}
h2{font-size:1.15rem}
h3{font-size:.98rem;margin-bottom:8px}
small,time,dt,.feed-status,.paused,.meta p,.page-footer{color:var(--soft)}
small,dt,.feed-status,.paused,.meta p{font-size:.86rem}
time,dd,.numeric,.count,.page-footer{font-variant-numeric:tabular-nums}
dd{font-size:1.18rem;font-weight:600}
.status,.marked,a{color:var(--accent)}
.status{font-size:.9rem;text-align:right;margin-right:8px}
.stats{display:flex;gap:clamp(14px,3vw,44px);margin:16px 0}
.stats>div{display:flex;align-items:baseline;gap:8px}
.tabs{gap:6px}
.tabs button[aria-pressed="true"]{background:var(--tint);color:var(--accent);border-color:transparent;font-weight:600}
.toolbar{display:grid;grid-template-columns:auto minmax(0,1fr) auto auto;align-items:center;gap:12px;margin:16px 0 12px}
.toolbar [hidden]{display:none}
.view-tools{grid-column:2;border-left:1px solid var(--line);padding-left:12px}
.toolbar label{display:flex;align-items:center;gap:6px;color:var(--soft);font-size:.9rem}
.toolbar>label{grid-column:3}
.toolbar .paused{grid-column:1/-1}
#key-updated{font-size:.85rem;margin-left:auto;white-space:nowrap}
#view-refresh{grid-area:1/4;justify-self:end;display:flex;align-items:center;gap:6px}
#view-refresh svg{width:15px;height:15px}
@media(prefers-reduced-motion:no-preference){
#view-refresh[aria-busy="true"] svg{animation:refresh .8s linear infinite}
@keyframes refresh{to{transform:rotate(360deg)}}
}
select,button,input{font:inherit;color:var(--ink);background:var(--card);border:1px solid var(--line);border-radius:6px;padding:5px 10px}
button{cursor:pointer;font-size:.92rem}
button:hover:not(:disabled){border-color:var(--accent);color:var(--accent)}
button:disabled{opacity:.5;cursor:default}
:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
a{text-decoration:none}
a:hover{text-decoration:underline}
.feed-status:not(:empty){margin:8px 0;color:var(--warn)}
.page-footer{margin:12px 0;font-size:.9rem}
.table-wrap{overflow-x:auto;background:var(--card);border:1px solid var(--line);border-radius:9px}
table{border-collapse:collapse;width:100%;font-size:.9rem}
th,td{text-align:left;vertical-align:middle;padding:9px 8px;border-bottom:1px solid var(--line)}
th{color:var(--soft);font-weight:500;white-space:nowrap;background:var(--paper)}
tr:last-child td{border-bottom:none}
td small{display:block}
code{font-size:.88rem;overflow-wrap:anywhere}
.numeric{text-align:right;white-space:nowrap}
.request-table{table-layout:fixed}
.request-table th:nth-child(1){width:136px;white-space:normal;overflow-wrap:anywhere}
.request-table th:nth-child(2){width:62px}
.request-table th:nth-child(3){width:14%}
.request-table th:nth-child(4){width:56px}
.request-table th.numeric{width:98px}
.request-table th:nth-child(8){width:104px}
.request-table th:nth-child(9){width:122px}
.request-table th:last-child{width:63px}
.request-table tbody tr[data-request-id]{cursor:pointer}
.request-table tbody tr:hover{background:var(--tint)}
.request-table td{padding-block:7px}
.request-table button{padding:3px 8px}
.path,.request-table a,.key{display:block;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.request-table .path{display:table-cell}
.result{font-weight:550}
.result[data-state="live"]{color:var(--accent)}
.result[data-state="error"]{color:var(--warn)}
.marked{margin-left:6px}
.request-table .marked{display:block;margin:0}
.empty td{text-align:center;padding:28px;color:var(--soft)}
dialog{width:min(1120px,calc(100vw - 24px));max-width:none;max-height:92dvh;overflow:auto;padding:20px;background:var(--card);color:var(--ink);border:1px solid var(--line);border-radius:12px}
dialog::backdrop{background:#06181180}
#request-modal{max-height:calc(100dvh - 32px)}
dialog header{margin-bottom:16px}
.meta>div{flex-wrap:wrap;gap:6px 12px;overflow-wrap:anywhere}
.meta p{overflow-wrap:anywhere;margin-top:5px}
.meta .requested-model{display:inline-flex;align-items:baseline;gap:6px;min-width:0}
.requested-model code{color:var(--accent);font-size:1rem;font-weight:600;user-select:all}
.meta .rejection{display:block;margin-top:12px;padding:9px 12px;border-left:3px solid var(--warn);background:var(--paper);border-radius:4px}
.rejection strong{margin-right:10px;color:var(--warn)}
.summary{display:grid;grid-template-columns:repeat(4,1fr);padding:12px 0;background:var(--paper);border:1px solid var(--line);border-radius:9px;margin:14px 0}
.summary>div{padding:0 18px}
.summary>div+div{border-left:1px solid var(--line)}
.summary dd{font-size:1.38rem;margin-top:3px;letter-spacing:-.02em}
.summary>div:first-child dd{color:var(--accent)}
.summary .muted{font-size:1rem;color:var(--soft);font-weight:400;line-height:2.07rem}
.steps{list-style:none;margin:0;padding:0}
.step-head,.steps li{display:grid;grid-template-columns:9rem 6.6rem minmax(0,1fr) 12rem;column-gap:16px;align-items:center}
.step-head h3{grid-column:1/3;margin:0}
.step-head{padding-bottom:7px;border-bottom:1px solid var(--line)}
.scale{display:flex;justify-content:space-between;color:var(--soft);font-size:.82rem;font-variant-numeric:tabular-nums}
.steps li{min-height:27px}
.steps li:hover{background:var(--paper)}
.steps strong{font-size:.94rem;font-weight:550}
.steps time{font-size:.88rem}
.steps small{font-variant-numeric:tabular-nums;text-align:right}
.steps b{color:var(--ink);font-weight:550;white-space:nowrap}
.track{position:relative;align-self:stretch;color:var(--accent);background:linear-gradient(var(--line),var(--line)) center/100% 1px no-repeat,linear-gradient(to right,var(--line) 1px,transparent 1px) left/25% 100%;box-shadow:1px 0 var(--line)}
.track:before,.point{position:absolute;top:50%;background:currentColor}
.track:before{content:"";left:var(--from);right:calc(100% - var(--at));height:4px;transform:translateY(-50%);opacity:.48}
.point{left:var(--at);transform:translate(-50%,-50%);width:9px;height:9px;border:2px solid currentColor;border-radius:50%}
.current .point{background:var(--card)}
.steps .stopped :is(strong,.track){color:var(--warn)}
.correlation,.scroll{margin-top:16px}
.correlation table{font-size:.86rem}
.correlation td{font-variant-numeric:tabular-nums}
.correlation code{user-select:all}
.correlation time{white-space:nowrap}
.correlation p,.omitted{font-size:.9rem;color:var(--soft);margin-bottom:8px}
.matches{table-layout:fixed}
.matches th:nth-child(1){width:15%}
.matches th:nth-child(2){width:35%}
.matches th:nth-child(3){width:42%}
.matches th:nth-child(4){width:8%}
.eye{margin-left:5px;vertical-align:middle;display:inline-flex;padding:3px;color:var(--soft)}
.eye svg{width:16px;height:16px}
.original code{white-space:pre-wrap}
#add-key,.key-form button[type="submit"]{background:var(--accent);border-color:var(--accent);color:var(--card);font-weight:600}
.key-table td:nth-child(2){overflow-wrap:anywhere}
.key-table tr:is([data-status="locked"],[data-status="exhausted"],[data-status="error"]) td:nth-child(3){color:var(--warn);font-weight:600}
.key-table td:nth-child(n+4){font-variant-numeric:tabular-nums}
.key-table td:nth-child(7){overflow-wrap:anywhere}
.key-table progress{display:block;width:100%;height:5px;margin-top:4px;accent-color:var(--accent)}
.key-actions{display:flex;gap:6px;justify-content:flex-end}
.key-actions button{white-space:nowrap}
.key-actions button[data-top-up]{color:var(--accent)}
.key-actions button[data-delete-key],.key-actions button[data-delete-key]:hover{color:var(--warn)}
.key-table td:nth-child(7) small{margin-top:4px}
#key-modal{width:min(640px,calc(100vw - 24px))}
#top-up-modal,#delete-key-modal{width:min(420px,calc(100vw - 24px))}
#top-up-modal p,#delete-key-modal p{overflow-wrap:anywhere}
#delete-key-modal p+p{margin:10px 0 18px}
#delete-key-form{display:flex;justify-content:flex-end;gap:10px}
#delete-key-form button[type="submit"]{background:var(--warn);color:var(--card);border-color:var(--warn)}
#top-up-form{margin-top:14px;grid-template-columns:1fr auto}
#top-up-balance{grid-column:1/-1;font-variant-numeric:tabular-nums}
.key-form{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px}
.key-form label{display:flex;flex-direction:column;gap:5px}
.key-form input{min-width:0}
.key-form button{align-self:end}
#key-form>label:first-of-type,#key-form>button{grid-column:1/-1}
@media(max-width:1090px){
.request-table,.request-table tbody{display:block}
.request-table thead,.correlation thead{position:absolute;clip-path:inset(50%);width:1px;height:1px;overflow:hidden}
.request-table tbody tr[data-request-id]{display:grid;grid-template-columns:repeat(3,minmax(0,1fr)) auto;align-items:center;gap:6px 12px;border-bottom:1px solid var(--line);padding:12px}
.request-table td{padding:0;border:none;min-width:0}
.request-table .path{display:block;grid-column:1/3;grid-row:1;font-weight:600}
.request-table .method{display:none}
.request-table .path:before{content:attr(data-method) " "}
.request-table .http{grid-column:3;grid-row:1;text-align:right}
.request-table .action{grid-column:4;grid-row:1}
.request-table .received{grid-column:1/3;grid-row:2}
.request-table .outcome{grid-column:3/5;grid-row:2;text-align:right}
.request-table .marked{display:inline;margin-left:4px}
.request-table .numeric{grid-row:3;text-align:left}
.request-table .numeric:before{content:attr(data-label);display:block;color:var(--soft);font-size:.82rem}
.request-table .numeric:nth-child(7){grid-column:3/5}
.request-table .key-cell{grid-column:1/2}
.request-table .link-cell{grid-column:2/5;text-align:right}
.correlation table,.correlation tbody{display:block}
.correlation tbody tr{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:8px;padding:10px 0;border-top:1px solid var(--line)}
.correlation td{border:none;padding:0;text-align:left}
.correlation .identity{grid-column:1/-1}
.correlation .identity small{margin-bottom:2px}
.correlation td[data-label]:before{display:block;content:attr(data-label);font-size:.8rem;color:var(--soft);overflow-wrap:anywhere}
}
@media(max-width:900px){
.toolbar{grid-template-columns:minmax(0,1fr) auto;gap:10px 8px}
.view-tools{grid-area:2/1;padding:0;border:0}
.toolbar>label{grid-area:2/2}
#view-refresh{grid-area:1/2}
}
@media(max-width:480px){
.view-tools{gap:6px}
#key-updated,.view-tools label:first-of-type span{display:none}
}
@media(max-width:360px){
.toolbar>label span,#view-refresh span{display:none}
}
@media(max-width:760px){
main{padding:14px 12px}
.status{font-size:.8rem;margin:0}
.status small{display:none}
.stats{justify-content:space-between}
.stats>div{display:block}
.toolbar{gap:8px}
select,button{padding:5px 7px}
.page-footer{gap:6px;font-size:.82rem}
dialog{padding:14px}
dialog header{gap:6px}
.summary{grid-template-columns:repeat(2,minmax(0,1fr));padding:12px 0;row-gap:12px}
.summary>div{padding:0 10px}
.summary>div:nth-child(3){border-left:none}
.summary dd{font-size:1.14rem}
.step-head{display:block;border:0;padding-bottom:0}
.step-head h3{margin-bottom:6px}
.steps li{grid-template-columns:auto minmax(0,1fr) auto;column-gap:8px;padding:6px 0;row-gap:3px}
.steps time{grid-column:3;grid-row:1}
.steps small{grid-column:2;grid-row:1}
.steps .track{grid-column:1/-1;grid-row:2;height:10px}
.scale,.track{margin-inline:5px}
.correlation,.scroll{margin-top:14px}
.correlation time{font-size:.8rem}
.key-form{grid-template-columns:1fr}
.key-table,.key-table tbody,.key-table .empty,.key-table .empty td{display:block}
.key-table thead{position:absolute;clip-path:inset(50%);width:1px;height:1px;overflow:hidden}
.key-table tr[data-key-id]{display:grid;grid-template-columns:repeat(6,minmax(0,1fr));align-items:center;gap:2px 8px;padding:12px}
.key-table tr[data-key-id]+tr{border-top:1px solid var(--line)}
.key-table tr[data-key-id] td{padding:0;border:0;min-width:0;overflow-wrap:anywhere}
.key-table td:first-child{grid-column:1/4;font-weight:600}
.key-table td:nth-child(2){grid-column:1/4;color:var(--soft)}
.key-table td:nth-child(3){grid-column:4/6;grid-row:1/3}
.key-table td:last-child{grid-column:6;grid-row:1/3}
.key-table td[data-label]{grid-column:span 2;align-self:start}
.key-table td:nth-child(7){grid-column:span 4}
.key-actions{flex-direction:column;align-items:end}
.key-table td[data-label]:before{display:block;content:attr(data-label);margin-top:6px;color:var(--soft);font-size:.8rem}
.matches th,.matches td{padding:6px 3px;font-size:.8rem;overflow-wrap:anywhere}
.matches code{font-size:.8rem}
.matches th:nth-child(1){width:18%}
.matches th:nth-child(2){width:32%}
.matches th:nth-child(3){width:38%}
.matches th:nth-child(4){width:12%}
}
` + sessionStyles + planStyles + `</style></head>
<body><main data-timezone="{{timezone}}" data-zone-label="{{zoneLabel}}" data-refresh="{{.Refresh}}" data-page="{{.Page}}" data-pages="{{.Pages}}" data-page-size="{{.PageSize}}" data-total="{{.Total}}" data-revealed="{{.Revealed}}">
<header><div><h1>Guard <small id="guard-version">{{.Version}}</small></h1><small>请求记录{{if .Recording}}、Codex 会话{{end}}与 Key 管理</small></div><div class="status">{{if .Enabled}}Mask 已启用 · {{.Scope}}{{else}}Mask 未启用{{end}}<br><small>Mask 失败时继续转发</small></div>
<form method="post" action="/guard/logout"><button type="submit">退出登录</button></form></header>
{{template "guard-stats" .}}
<form id="guard-controls" class="toolbar" method="get" action="/guard/">
<div class="tabs"><button type="button" data-view="requests" aria-pressed="true">请求</button>{{if .Recording}}<button type="button" data-view="sessions" aria-pressed="false">Sessions</button>{{end}}<button type="button" data-view="keys" aria-pressed="false">Key 管理</button></div>
<div class="view-tools" data-tools="requests"><input type="hidden" name="page" value="{{.Page}}">
<label><span>请求</span><select name="filter" aria-label="请求筛选"><option value="all" {{if eq .Filter "all"}}selected{{end}}>全部请求</option><option value="masked" {{if eq .Filter "masked"}}selected{{end}}>仅脱敏</option><option value="plain" {{if eq .Filter "plain"}}selected{{end}}>未脱敏</option></select></label>
<label><span>每页</span><select name="page_size" aria-label="每页条数"><option value="50" {{if eq .PageSize 50}}selected{{end}}>50</option><option value="100" {{if eq .PageSize 100}}selected{{end}}>100</option><option value="200" {{if eq .PageSize 200}}selected{{end}}>200</option></select></label></div>
<div class="view-tools" data-tools="keys" hidden><button type="button" id="manage-plans" disabled>额度规则</button><button type="button" id="add-key" disabled>添加 Key</button><time id="key-updated"></time></div>
<label data-tools="requests"><span>自动刷新</span><select name="refresh" aria-label="自动刷新间隔"><option value="0" {{if eq .Refresh 0}}selected{{end}}>关闭</option><option value="5" {{if eq .Refresh 5}}selected{{end}}>5 秒</option><option value="10" {{if eq .Refresh 10}}selected{{end}}>10 秒</option><option value="30" {{if eq .Refresh 30}}selected{{end}}>30 秒</option><option value="60" {{if eq .Refresh 60}}selected{{end}}>60 秒</option><option value="120" {{if eq .Refresh 120}}selected{{end}}>2 分钟</option><option value="300" {{if eq .Refresh 300}}selected{{end}}>5 分钟</option></select></label>
<label data-tools="keys" hidden><span>自动刷新</span><select id="key-refresh-interval" aria-label="Key 自动刷新间隔"><option value="0">关闭</option><option value="2" selected>2 秒</option><option value="5">5 秒</option><option value="10">10 秒</option><option value="30">30 秒</option><option value="60">60 秒</option></select></label>
<button type="submit" id="view-refresh" aria-label="手动刷新" title="手动刷新"><svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M20 4v6h-6M4 20v-6h6"/><path d="M5 8a8 8 0 0 1 13-2l2 4M19 16a8 8 0 0 1-13 2l-2-4"/></svg><span>刷新</span></button>
</form>
<section id="requests-view">
<p id="feed-status" class="feed-status" role="status"></p>
<div class="table-wrap"><table class="request-table"><thead><tr><th>收到请求（{{zoneLabel}}）</th><th>方法</th><th>接口</th><th>HTTP</th>
<th class="numeric">总耗时</th>
<th class="numeric" title="各次提交到读取结束的耗时之和，不含重试间隔">上游耗时</th>
<th class="numeric" title="各次提交到收到响应头或中断的等待时间之和">等待响应头</th><th>处理结果</th><th>Key</th><th>upstream request_id</th><th></th></tr></thead>
<tbody id="guard-rows">{{template "guard-rows" .}}</tbody></table></div>
<div class="page-footer"><span id="feed-count">共 {{groupedCount .Total}} 条 · 第 {{.Page}} / {{.Pages}} 页</span><button type="button" id="previous-page" {{if eq .Page 1}}disabled{{end}}>上一页</button><button type="button" id="next-page" {{if eq .Page .Pages}}disabled{{end}}>下一页</button></div>
</section>
{{if .Recording}}` + sessionLayout + `{{end}}
<section id="keys-view" hidden><p class="feed-status" id="key-status" role="status"></p>
<div class="table-wrap"><table class="key-table"><thead><tr><th>Key</th><th>名称</th><th>状态</th><th>RPM</th><th>并发上限</th><th>当前并发</th><th>周额度 · Credit</th><th>月额度 · Credit</th><th></th></tr></thead>
<tbody id="key-rows"></tbody></table></div>
</section>
<form id="reveal-values" method="post" action="/guard/"><input type="hidden" name="filter" value="{{.Filter}}"><input type="hidden" name="page" value="{{.Page}}"><input type="hidden" name="page_size" value="{{.PageSize}}"><input type="hidden" name="refresh" value="{{.Refresh}}"></form>
<dialog id="request-modal">
<header><h2>请求详情</h2><button type="button" data-refresh-detail>刷新详情</button><button type="button" data-close="request-modal">关闭</button></header>
<p id="detail-status" class="feed-status" role="status"></p><div id="request-details"></div></dialog>
` + planLayout + `
<dialog id="key-modal" aria-labelledby="key-title">
<header><h2 id="key-title">编辑 Key</h2><button type="button" data-close="key-modal">关闭</button></header>
<form id="key-form" class="key-form" method="post" action="/guard/keys" autocomplete="off"><input type="hidden" name="id">
<label>Key<input name="key" type="password" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="粘贴完整的 API Key" required></label>
<label>名称<input name="label" maxlength="64"></label>
<label>状态<select name="status"><option value="enabled">启用</option><option value="locked">锁定（429）</option><option value="disabled">禁用（403）</option></select></label>
<label>每分钟请求数（0 为不限）<input name="rpm" type="number" min="0" max="1000000" value="0" required></label>
<label>并发上限（0 为不限）<input name="concurrency" type="number" min="0" max="100000" value="0" required></label>
<div class="rule-picker"><label>额度规则<select name="planId"></select></label><button type="button" id="key-plan-editor">新建规则</button></div>
<div class="credit-fields">
<label>周额度<input name="weeklyTokenQuota" value="0" placeholder="1M" required></label>
<label>月额度<input name="tokenQuota" value="0" placeholder="1B" required></label>
<label>每月起始日<input name="tokenResetDay" type="number" min="1" max="31" value="1" required></label>
</div>
<small class="credit-note">单位为 Credit，0 为不限。支持 500K、1.5M、1B。每月按 {{zoneLabel}} 重置。</small>
<button type="submit">保存</button></form><p class="feed-status" id="key-edit-status" role="status"></p></dialog>
<dialog id="top-up-modal" aria-labelledby="top-up-title">
<header><h2 id="top-up-title">追加本期 Credit</h2><button type="button" data-close="top-up-modal">关闭</button></header>
<p id="top-up-key"></p><small id="top-up-current"></small>
<form id="top-up-form" class="key-form" method="post" action="/guard/keys">
<label class="top-up-period">追加周期<select name="period"></select></label>
<label>追加数量<input name="addTokens" placeholder="例如 1.5M" required></label>
<button type="submit">确认追加</button><output id="top-up-balance"></output>
</form><p class="feed-status" id="top-up-status" role="status"></p></dialog>
<dialog id="delete-key-modal" aria-labelledby="delete-key-title" aria-describedby="delete-key-description">
<header><h2 id="delete-key-title">删除 Key</h2></header>
<p id="delete-key-target"></p>
<p id="delete-key-description">删除后，Guard 将清除该 Key 的策略和用量，保留请求记录。此操作不会撤销上游凭据。新请求会按默认规则处理，Key 会重新出现在列表中。</p>
<form id="delete-key-form" method="post" action="/guard/keys">
<button type="button" data-close="delete-key-modal" autofocus>取消</button><button type="submit">确认删除</button>
</form><p class="feed-status" id="delete-key-status" role="status"></p></dialog>
</main></body></html>
{{define "guard-stats"}}<dl id="guard-stats" class="stats"><div data-stat="Recorded"><dt>累计请求</dt><dd>{{groupedCount .Recorded}}</dd></div><div data-stat="Masked"><dt>已脱敏请求</dt><dd>{{groupedCount .Masked}}</dd></div><div data-stat="Warned"><dt>仅提醒请求</dt><dd>{{groupedCount .Warned}}</dd></div></dl>{{end}}`

const dashboardRows = `
{{define "result"}}<span class="result" data-state="{{if not .Completed}}live{{else if or .Interrupted (ge .Status 400)}}error{{else}}done{{end}}">{{reason .}}</span>{{if .Masked}}<small class="marked">已脱敏</small>{{else if .Warned}}<small class="marked">仅提醒</small>{{end}}{{end}}
{{define "upstream-duration"}}{{if .Attempts}}{{seconds .UpstreamDuration}}{{else}}—{{end}}{{end}}
{{define "guard-rows"}}{{range .Rows}}
<tr data-request-id="{{.RequestID}}" data-completed="{{.Completed}}" tabindex="0">
<td class="received"><time title="{{stamp .Time}}">{{shortClock .Time}}</time></td>
<td class="method">{{.Method}}</td><td class="path" data-method="{{.Method}}" title="{{.Path}}">{{.Path}}</td>
<td class="http">{{if .Status}}{{.Status}}{{else}}—{{end}}</td>
<td class="numeric" data-label="总耗时">{{seconds .Duration}}</td>
<td class="numeric" data-label="上游耗时">{{template "upstream-duration" .}}</td>
<td class="numeric" data-label="等待响应头">{{if .Attempts}}{{seconds .HeaderWait}}{{else}}—{{end}}</td>
<td class="outcome">{{template "result" .}}</td>
<td class="key-cell"><span class="key" title="{{.APIKey}}">{{.APIKey}}</span></td>
<td class="link-cell">{{if .PrimaryRequestID}}<a href="{{usageURL .PrimaryRequestID}}" target="_blank" rel="noopener noreferrer" title="{{.PrimaryRequestID}}">{{.PrimaryRequestID}}</a>{{else}}—{{end}}</td>
<td class="action"><button type="button" data-open="{{.RequestID}}">详情</button></td>
</tr>
<template data-details-id="{{.RequestID}}"><section class="request-detail" data-request-id="{{.RequestID}}">
<div class="meta">
<div><strong>{{.Method}} {{.Path}}</strong>{{if .Status}}<span>HTTP {{.Status}}</span>{{end}}{{template "result" .}}
{{if or .RequestedModel .RejectionReason (ge .Status 400)}}<span class="requested-model"><small>请求模型</small>{{if .RequestedModel}}<code>{{.RequestedModel}}</code>{{else}}<small>未获取</small>{{end}}</span>{{end}}</div>
<p>Guard 请求 <code>{{.RequestID}}</code>{{if .APIKey}} · Key {{.APIKey}}{{end}}{{if .RemoteIP}} · {{.RemoteIP}}{{end}}{{if .SessionID}} · <button type="button" data-session="{{.SessionID}}">查看会话</button>{{else if .SessionNote}} · Sessions · {{.SessionNote}}{{end}}</p>
{{with .RejectionReason}}<div class="rejection"><strong>拒绝原因</strong>{{.}}</div>{{end}}
{{if .TokensCharged}}<p>扣减 {{groupedCount .CreditsCharged}} Credit · {{groupedCount .TokensCharged}} Token</p>{{end}}
{{if .UsageMissing}}<p>未获取 Token 用量，未扣减对应请求的额度。</p>{{end}}
</div>
{{template "timing" .}}
{{template "attempts" .}}
{{if .Matches}}<div class="scroll"><h3>脱敏明细</h3>
<table class="matches"><thead><tr><th>类型</th><th>原值</th><th>实际替换值</th><th>次数</th></tr></thead><tbody>{{range .Matches}}<tr data-kind="{{.Kind}}"><td>{{.Kind}}<small>{{.Source}}</small></td>
<td class="original" id="value-{{.RevealID}}"><code>{{if .Revealed}}{{.Full}}{{else}}{{.Original}}{{end}}</code><button class="eye" form="{{if .Revealed}}guard-controls{{else}}reveal-values{{end}}" type="submit" {{if not .Revealed}}name="reveal" value="{{.RevealID}}"{{end}} aria-label="{{if .Revealed}}隐藏完整原值{{else}}查看完整原值{{end}}"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" aria-hidden="true"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>{{if .Revealed}}<path d="m3 3 18 18"/>{{end}}</svg></button></td>
<td class="replacement">{{if eq .Action "warn"}}未替换{{else}}<code>{{.Replacement}}</code>{{end}}</td>
<td class="count">{{groupedCount .Count}}</td></tr>{{end}}</tbody></table></div>{{end}}{{if .Omitted}}<p class="omitted">另有 {{groupedCount .Omitted}} 次命中未展开。</p>{{end}}</section></template>
{{else}}<tr class="empty"><td colspan="11">{{if eq $.Filter "masked"}}尚无脱敏记录。{{else}}尚无匹配请求。{{end}}</td></tr>{{end}}{{end}}

`

const dashboardDetails = `{{define "timestamp"}}<time title="{{stamp .}}">{{clock .}}</time>{{end}}
{{define "timing"}}
<div class="timeline">
<dl class="summary">
<div><dt>{{if .Completed}}总耗时{{else}}已耗时{{end}}</dt><dd>{{seconds .Duration}}</dd></div>
{{if .WebSocket}}
<div><dt>连接时长</dt><dd>{{seconds .ReturnDuration}}</dd></div>
<div><dt>握手耗时</dt><dd>{{interval .Time .ReturnedAt}}</dd></div>
{{else}}
<div title="从提交到读取结束，多次尝试累加，不含重试间隔"><dt>上游耗时</dt><dd>{{template "upstream-duration" .}}</dd></div>
<div title="收到用户请求到开始写回响应头"><dt>开始回传用时</dt><dd>{{interval .Time .ReturnedAt}}</dd></div>
{{end}}
<div><dt>Mask 处理</dt>{{if .MaskProcessed}}<dd>{{seconds .MaskDuration}}</dd>{{else}}<dd class="muted">{{if or .Completed .Attempts}}未执行{{else}}—{{end}}</dd>{{end}}</div>
</dl>
<div class="step-head"><h3>请求时间线 · {{zoneLabel}}</h3><div class="scale" aria-hidden="true"><span>0 秒</span><span>{{seconds .Duration}}</span></div></div>
<ol class="steps">
{{range .Timeline}}
<li{{if .Stopped}} class="stopped"{{else if .Current}} class="current"{{end}}>
<strong>{{.Label}}</strong>{{template "timestamp" .Time}}
<span class="track" aria-hidden="true" style="--from:{{printf "%.5f" .From}}%;--at:{{printf "%.5f" .At}}%"><span class="point"></span></span>
{{if .Note}}<small>{{.Note}}{{if .Value}} <b>{{.Value}}</b>{{end}}</small>{{end}}
</li>
{{end}}
</ol>
{{if not .RestoreFirstAt.IsZero}}<div class="restore-times"><span>首次还原{{template "timestamp" .RestoreFirstAt}}</span>{{if not (.RestoreLastAt.Equal .RestoreFirstAt)}}<span>{{if .Completed}}最后还原{{else}}最近还原{{end}}{{template "timestamp" .RestoreLastAt}}</span>{{end}}</div>{{end}}
</div>
{{end}}

{{define "attempts"}}
<div class="correlation">
{{if .Attempts}}
{{$multiple := gt (len .Attempts) 1}}
<h3>上游请求{{if $multiple}} · {{len .Attempts}} 次尝试{{end}}</h3>
{{if $multiple}}<p>累计等待响应头 {{seconds .HeaderWait}} · 重试间隔 {{seconds .RetryGap}}</p>{{end}}
<table><thead><tr><th>upstream request_id</th><th>提交（{{zoneLabel}}）</th><th>响应头</th><th>结束</th>
<th class="numeric">等待响应头</th>{{if .WebSocket}}<th class="numeric">{{if $multiple}}读取 / 连接{{else}}连接时长{{end}}</th>{{else}}<th class="numeric" title="流式响应的读取和回传可能同时进行">读取响应</th>{{end}}<th class="numeric">本次耗时</th>
{{if $multiple}}<th class="numeric">重试间隔</th>{{end}}</tr></thead>
<tbody>{{range .Attempts}}
<tr data-cpa-attempt="{{.Number}}" data-cpa-request-id="{{.RequestID}}">
<td class="identity"><small>第 {{.Number}} 次 · {{if .Status}}HTTP {{.Status}}{{else if .FinishedAt.IsZero}}等待响应头{{else if and (eq $.Outcome "client_cancelled") (eq .Number $.AttemptCount)}}客户端取消{{else}}网络错误{{end}}</small>
{{if .RequestID}}<a href="{{usageURL .RequestID}}" target="_blank" rel="noopener noreferrer"><code title="{{.TraceID}}">{{.RequestID}}</code></a>{{else if .Status}}upstream 未返回可识别的 request_id{{else}}—{{end}}</td>
<td data-label="提交（{{zoneLabel}}）">{{template "timestamp" .SubmittedAt}}</td>
<td data-label="响应头">{{template "timestamp" .ResponseAt}}</td>
<td data-label="结束">{{template "timestamp" .FinishedAt}}</td>
<td data-label="等待响应头" class="numeric">{{seconds .HeaderWait}}</td>
<td data-label="{{if and $.WebSocket (eq .Status 101)}}连接时长{{else}}读取响应{{end}}" class="numeric">{{if .ResponseAt.IsZero}}—{{else}}{{seconds .ReadDuration}}{{end}}</td>
<td data-label="本次耗时" class="numeric">{{seconds .Duration}}</td>
{{if $multiple}}<td data-label="重试间隔" class="numeric">{{if eq .Number 1}}—{{else}}{{seconds .RetryGap}}{{end}}</td>{{end}}
</tr>{{end}}</tbody></table>
{{else if .Completed}}<p>未提交上游</p>{{else}}<p>尚未提交上游</p>{{end}}
</div>
{{end}}`
