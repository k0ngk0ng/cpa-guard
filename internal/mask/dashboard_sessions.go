package mask

const sessionStyles = `
.steps li{min-width:0}
.restore-times{display:flex;align-items:center;flex-wrap:wrap;gap:6px 14px;margin-top:12px;font-size:.9rem}
.restore-times time{margin-left:6px}
#sessions-view{max-width:1160px;margin:18px auto}
.session-title,.session-nav,.session-body h3,.session-row,.session-head,.session-page{display:flex;align-items:center;flex-wrap:wrap;gap:8px 14px}
.session-page{justify-content:flex-end;margin:12px 0}
.session-page small,.session-title h2,.session-nav h2,.session-head time{margin-right:auto}
.session-title,.session-nav{margin-bottom:14px}
.session-list{border:1px solid var(--line);background:var(--card);border-radius:10px;overflow:hidden}
.session-row{display:grid;grid-template-columns:minmax(0,2fr) minmax(95px,1fr) repeat(3,minmax(60px,.5fr)) minmax(140px,1fr);padding:12px 16px}
.session-list>.session-row{color:var(--soft);font-size:.88rem;background:var(--paper)}
#session-rows button{width:100%;border:none;border-radius:0;border-top:1px solid var(--line);text-align:left}
#session-rows button:hover{background:var(--tint)}
.session-name{color:var(--accent);font-weight:600;overflow-wrap:anywhere}
.session-nav h2{font-size:1rem;overflow-wrap:anywhere}
.session-actions{display:flex;gap:6px;flex-wrap:wrap}
#session-resume,.primary-action{background:var(--accent);border-color:var(--accent);color:var(--card)}
#session-delete{color:var(--warn)}
#session-history{max-width:980px;margin:0 auto}
#session-history article{background:var(--card);border:1px solid var(--line);border-radius:12px;margin:14px 0}
#session-history article.focus{border-color:var(--accent)}
.session-head{padding:12px 18px;border-bottom:1px solid var(--line);font-size:.9rem}
.session-head small{overflow-wrap:anywhere}
.session-head button{font-size:.88rem;padding:3px 8px}
.session-head .issue{color:var(--warn)}
.session-body{padding:4px 18px}
.session-body h3{margin:0;font-weight:600;font-size:.94rem}
.session-message{padding:14px 0;overflow-wrap:anywhere}
.session-message+.session-message{border-top:1px solid var(--line)}
.session-message[data-role=user] h3,.session-audit .hit{color:var(--accent)}
.session-body pre{white-space:pre-wrap;margin:6px 0 0;font:inherit;overflow-wrap:anywhere}
.session-body details{padding:8px 12px;background:var(--paper);border-radius:6px}
.session-body summary{cursor:pointer}
.session-body details pre{font:.9rem/1.6 ui-monospace,monospace;max-height:24rem;overflow:auto}
.session-audit{display:flex;gap:6px 14px;flex-wrap:wrap;font-size:.86rem;color:var(--soft);padding:10px 18px;border-top:1px solid var(--line);overflow-wrap:anywhere}
.session-audit b{font-weight:550}
#session-confirm{width:min(400px,calc(100vw - 24px))}
#session-confirm p{margin:14px 0;overflow-wrap:anywhere}
#session-provider-settings{margin:8px 0 18px}
#session-provider-settings input{display:block;width:100%;margin:6px 0}
#session-confirm form{display:flex;gap:10px;justify-content:flex-end}
#session-restore{width:min(556px,calc(100vw - 24px))}
#session-restore h3{margin:18px 0 6px}
#session-restore code{display:block;background:var(--paper);padding:10px 12px;border-radius:6px;user-select:all;color:var(--accent);border:1px solid var(--line);white-space:pre-wrap}
#session-restore small{display:block;margin-top:6px;overflow-wrap:anywhere}
#session-restore header{justify-content:space-between}
#session-restore header button{white-space:nowrap}
#session-filename{overflow-wrap:anywhere;font: .89rem/1.6 ui-monospace,monospace;color:var(--soft)}
@media(max-width:900px){
main>header>:first-child small{display:none}
main>header button{white-space:nowrap}
.session-head strong{overflow-wrap:anywhere}
div.session-head time{flex-basis:100%}
div.session-head button:first-of-type{margin-left:auto}
.session-list>.session-row{display:none}
.session-row{grid-template-columns:repeat(3,1fr);gap:6px 10px;padding:12px}
.session-row .session-name{grid-column:1/-1}
.session-row .key{grid-row:2}
.session-row time{grid-column:2/-1;grid-row:2;text-align:right}
.session-row [data-label]:before{content:attr(data-label) " ";color:var(--soft)}
.session-nav h2{width:100%;order:-1}
.session-head,.session-audit{padding:10px 12px}
.session-body{padding:0 12px}
}
`

const sessionLayout = `
<section id="sessions-view" hidden>
<p id="session-status" class="feed-status" role="status"></p>
<div id="session-index">
<div class="session-title"><h2>Codex 会话</h2><button type="button" id="session-refresh">刷新</button></div>
<div class="session-list"><div class="session-row"><span>会话</span><span>Key</span><span>请求</span><span>消息</span><span>脱敏请求</span><span>最近活动（UTC）</span></div><div id="session-rows"></div></div>
<div class="session-page" id="session-index-page"></div>
</div>
<div id="session-detail" hidden>
<div class="session-nav"><button type="button" id="session-back">返回列表</button><h2 id="session-title"></h2>
<div class="session-actions"><button id="session-resume" type="button">导出到 Codex</button><button id="session-reveal" type="button">查看原文</button><button type="button" id="session-export">导出完整归档</button><button type="button" id="session-delete">删除</button></div></div>
<div id="session-history"></div>
<div class="session-page" id="session-detail-page"></div>
</div>
<dialog id="session-confirm"><h2></h2><p></p>
<div id="session-provider-settings" hidden>
<label for="session-provider">目标 Codex 的 <code>model_provider</code></label>
<input id="session-provider" maxlength="128" placeholder="openai" autocomplete="off" spellcheck="false" aria-describedby="session-provider-hint">
<small id="session-provider-hint">填写目标电脑 <code>~/.codex/config.toml</code> 中的值，不含引号。未设置时留空，默认使用 <code>openai</code>。</small>
</div>
<form method="dialog"><button value="cancel" autofocus>取消</button><button class="primary-action" value="confirm">确定</button></form></dialog>
<dialog id="session-restore" aria-labelledby="session-restore-title">
<header><h2 id="session-restore-title">在 Codex 中继续会话</h2><button type="button" data-close="session-restore">关闭</button></header>
<p id="session-filename"></p>
<h3>1. 保留文件名，复制到以下目录</h3>
<code id="session-folder" tabindex="0"></code>
<small>目录不存在时请创建。设置了 CODEX_HOME 时，用它替换 ~/.codex。</small>
<h3>2. 在目标项目目录中运行</h3>
<code id="session-command" tabindex="0"></code>
<small>每次导出都会生成新的会话 ID。请仅恢复可信来源的文件。</small>
</dialog>
</section>
`
