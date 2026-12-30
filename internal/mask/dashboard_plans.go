package mask

const planStyles = `
#manage-plans{margin-left:auto}
#plan-modal{padding:0;width:min(890px,calc(100vw - 24px));border-radius:16px}
#plan-modal>header{margin:0;padding:16px 20px}
.plan-body{display:grid;grid-template-columns:212px minmax(0,1fr)}
.plan-sidebar{padding:16px 12px;background:var(--paper);border-right:1px solid var(--line);min-width:0}
.plan-sidebar button{width:100%;text-align:left}
#new-plan{border-style:dashed;color:var(--accent);font-weight:600;padding:9px 12px}
#plan-list{display:grid;gap:6px;margin-top:12px}
#plan-list button{min-width:0;border-color:transparent;background:transparent;padding:9px 12px;overflow-wrap:anywhere}
#plan-list button:hover,#plan-list button[aria-pressed=true]{background:var(--tint);color:var(--accent)}
#plan-list strong,#plan-list small{display:block}
#plan-form{padding:20px 24px;min-width:0}
#plan-form label,.credit-fields label{display:flex;flex-direction:column;gap:6px;min-width:0}
#plan-form input,.credit-fields input,.rule-picker select{width:100%;min-width:0;padding:8px 10px}
#plan-form input:read-only{border-color:transparent;background:transparent;padding-left:0;font-weight:600}
.plan-section{display:flex;align-items:center;justify-content:space-between;gap:6px;flex-wrap:wrap;margin:18px 0 10px}
.plan-section h3{margin:0}
.credit-fields{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));gap:12px}
.plan-rates{border:1px solid var(--line);border-radius:9px;overflow:hidden}
.rate-row{display:grid;grid-template-columns:minmax(0,1.6fr) minmax(86px,.8fr) minmax(0,1fr) 28px;gap:10px;align-items:center;padding:7px 12px;font-variant-numeric:tabular-nums}
.rate-labels{background:var(--paper);font-size:.83rem;color:var(--soft)}
#plan-rates .rate-row{border-top:1px solid var(--line)}
#plan-rates output,.rate-labels span:nth-child(3){text-align:right;overflow-wrap:anywhere}
.rate-row button{border:0;color:var(--warn);padding:2px;font-size:1.25rem}
.plan-footer{display:flex;align-items:center;gap:8px;margin-top:20px;flex-wrap:wrap}
#plan-bound{color:var(--soft);margin-right:auto;font-size:.9rem}
#delete-plan{color:var(--warn)}
#plan-form [type=submit]{background:var(--accent);color:var(--card);font-weight:600;border-color:var(--accent)}
.rule-picker{display:grid;grid-template-columns:minmax(0,1fr) auto;align-items:end;gap:8px}
#key-form .rule-picker,#key-form .credit-fields,#key-form .credit-note,#top-up-form .top-up-period{grid-column:1/-1}
#key-form .rule-picker button{grid-column:2;grid-row:1;height:39px}
.credit-note{margin-top:-6px}
.credit-fields input:disabled{color:var(--soft);background:var(--paper)}
.key-table td:nth-child(7),.key-table td:nth-child(8){min-width:145px;overflow-wrap:anywhere}
.key-table .credit-warn{color:var(--warn)}
.key-table .credit-warn progress{accent-color:var(--warn)}
#top-up-form .top-up-period{margin-bottom:4px}
#top-up-form{grid-template-columns:minmax(0,1fr) auto}
@media(max-width:760px){
#plan-modal>header{padding:12px 14px}
.plan-body{grid-template-columns:minmax(0,1fr)}
.plan-sidebar{display:flex;align-items:center;gap:8px;padding:10px 14px;border:0;border-bottom:1px solid var(--line);overflow:auto}
.plan-sidebar button{width:auto;white-space:nowrap}
#plan-list{display:flex;margin:0}
#plan-list button{min-width:max-content}
#plan-list small{display:none}
#plan-form{padding:14px}
.credit-fields{gap:7px;grid-template-columns:minmax(0,1fr) minmax(0,1fr) minmax(82px,.8fr)}
.credit-fields label{font-size:.9rem}
#plan-form input,.credit-fields input{padding:7px 6px}
.rate-row{grid-template-columns:minmax(0,1fr) 78px minmax(88px,.9fr) 20px;gap:5px;padding:7px}
.rate-row output{font-size:.83rem}
.rate-labels{font-size:.78rem}
.plan-footer{margin-top:14px}
#plan-bound:not(:empty){width:100%}
#plan-form [type=submit]{margin-left:auto}
.key-table tr[data-key-id] td:nth-child(7),.key-table tr[data-key-id] td:nth-child(8){grid-column:span 3;min-width:0}
#key-form .rule-picker label{grid-column:1}
}
`

const planLayout = `<dialog id="plan-modal" aria-labelledby="plan-title">
<header><h2 id="plan-title">额度规则</h2><button type="button" data-close="plan-modal">关闭</button></header>
<div class="plan-body">
<nav class="plan-sidebar" aria-label="已保存的额度规则"><button type="button" id="new-plan">＋ 新建规则</button><div id="plan-list"></div></nav>
<form id="plan-form" autocomplete="off" method="post" action="/guard/keys">
<label>规则名称<input name="name" maxlength="64" placeholder="例如，开发组订阅" required></label>
<div class="plan-section"><h3>Credit 额度</h3><small>0 为不限 · {{zoneLabel}}</small></div>
<div class="credit-fields">
<label>周额度<input name="weeklyTokenQuota" value="0" placeholder="1M" required></label>
<label>月额度<input name="tokenQuota" value="0" placeholder="1B" required></label>
<label>每月起始日<input name="tokenResetDay" type="number" min="1" max="31" value="1" required></label>
</div>
<small>首次请求后每 7 天重置周额度。支持 500K、1.5M、1B。</small>
<div class="plan-section"><h3>模型用量</h3><small id="plan-preview"></small><button type="button" id="add-rate">＋ 添加模型</button></div>
<div class="plan-rates"><div class="rate-row rate-labels"><span>模型</span><span>Credit / Token</span><span>可用 Token</span></div><div id="plan-rates"></div></div>
<div class="plan-footer"><span id="plan-bound"></span><button type="button" id="delete-plan">删除</button><button type="button" id="copy-plan">复制</button><button type="submit">保存规则</button></div>
<p id="plan-status" class="feed-status" role="status"></p>
</form></div></dialog>`
