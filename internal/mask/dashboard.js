(() => {
  "use strict";
  const main = document.querySelector("main");
  const rows = document.querySelector("#guard-rows");
  const controls = document.querySelector("#guard-controls");
  const notice = document.querySelector("#feed-status");
  const count = document.querySelector("#feed-count");
  const countFormatter = new Intl.NumberFormat("en-US");
  const groupedCount = value => countFormatter.format(typeof value === "string" ? BigInt(value) : value);
  const modal = document.querySelector("#request-modal");
  const detail = document.querySelector("#request-details");
  const detailNotice = document.querySelector("#detail-status");
  if (!main || !rows || !controls || !modal) return;
  const request = async (url, options) => {
    const view = state.view;
    const response = await fetch(url, {credentials: "same-origin", cache: "no-store", ...options});
    if (response.status === 401) {
      window.location.replace("/guard/");
      throw new Error("登录已失效，请重新登录");
    }
    if (response.ok && view === state.view && view !== "requests") {
      for (const stat of document.querySelectorAll("#guard-stats [data-stat]")) {
        const value = response.headers.get("X-Guard-" + stat.dataset.stat);
        if (value !== null) stat.querySelector("dd").textContent = value;
      }
    }
    return response;
  };
  const filterInput = controls.elements.namedItem("filter");
  const refreshInput = controls.elements.namedItem("refresh");
  const keyRefreshInput = document.querySelector("#key-refresh-interval");
  const refreshButton = document.querySelector("#view-refresh");
  const keyUpdated = document.querySelector("#key-updated");
  const pageSizeInput = controls.elements.namedItem("page_size");
  const previous = document.querySelector("#previous-page");
  const next = document.querySelector("#next-page");
  const state = {view: "requests", filter: filterInput.value, page: Number(main.dataset.page), pages: Number(main.dataset.pages), total: Number(main.dataset.total), focus: "", revealed: false, busy: false, generation: 0, controller: null, timer: null};
  let keyController = null;
  const parse = (html) => new DOMParser().parseFromString(`<table><tbody>${html}</tbody></table>`, "text/html");
  const templateFor = (source, id) => [...source.querySelectorAll("template[data-details-id]")].find((item) => item.dataset.detailsId === id);
  const updateControls = () => {
    main.setAttribute("aria-busy", String(state.busy));
    previous.disabled = state.page <= 1;
    next.disabled = state.page >= state.pages;
    count.textContent = `共 ${groupedCount(state.total)} 条 · 第 ${state.page} / ${state.pages} 页`;
    main.dataset.guardPaused = String(state.revealed);
    main.dataset.refresh = refreshInput.value;
    let paused = controls.querySelector(".paused");
    if (state.revealed && !paused) {
      paused = document.createElement("span"); paused.className = "paused"; paused.textContent = "查看原值时暂停自动刷新"; controls.append(paused);
    } else if (!state.revealed && paused) paused.remove();
  };
  const refreshView = (force = false) => {
    if (state.view === "keys") return loadKeys();
    if (state.view === "sessions") return archive.id ? loadSession(archive.id, archive.page) : loadSessions(archive.index);
    return load(force);
  };
  const schedule = () => {
    clearTimeout(state.timer);
    if (document.hidden || state.revealed || state.view === "sessions") return;
    const keys = state.view === "keys";
    if (keys ? keyController : state.busy) return;
    const seconds = Number((keys ? keyRefreshInput : refreshInput).value);
    if (seconds > 0) state.timer = setTimeout(() => void refreshView(), seconds * 1000);
  };
  const updateDetail = (source) => {
    if (!modal.open || state.revealed) return;
    const selected = window.getSelection();
    if (selected && !selected.isCollapsed && detail.contains(selected.anchorNode)) return;
    const template = templateFor(source, state.focus);
    if (!template) return;
    const incoming = template.content.firstElementChild;
    for (const selector of [".meta", ".timeline", ".correlation", ".scroll", ".omitted"]) {
      const oldPart = detail.querySelector(selector);
      const newPart = incoming.querySelector(selector);
      if (oldPart?.contains(document.activeElement)) continue;
      if (oldPart && newPart && !oldPart.isEqualNode(newPart)) oldPart.replaceWith(newPart.cloneNode(true));
      else if (!oldPart && newPart) detail.firstElementChild?.append(newPart.cloneNode(true));
    }
  };
  async function load(force = false) {
    if (state.revealed && !force) return;
    if (state.busy && !force) return;
    state.controller?.abort();
    const controller = new AbortController();
    const generation = ++state.generation;
    state.controller = controller; state.busy = true; updateControls();
    try {
      const response = await request("/guard/data", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({filter: filterInput.value, page: state.page, pageSize: Number(pageSizeInput.value), focus: state.focus}), signal: controller.signal});
      if (!response.ok) throw new Error("刷新失败，保留当前内容");
      const data = await response.json();
      if (generation !== state.generation) return;
      const source = parse(data.rowsHtml);
      rows.replaceChildren(...source.querySelector("tbody").children);
      const stats = new DOMParser().parseFromString(data.statsHtml, "text/html").querySelector("#guard-stats");
      if (stats) document.querySelector("#guard-stats")?.replaceWith(stats);
      if (data.focusHtml) updateDetail(parse(data.focusHtml));
      state.page = data.page; state.pages = data.pages; state.total = data.total; state.filter = filterInput.value;
      detailNotice.textContent = data.focusExpired && modal.open ? "该请求已过保留窗口，保留当前详情" : "";
      notice.textContent = "";
      const url = new URL(window.location.href);
      url.search = new URLSearchParams({filter: state.filter, page: String(state.page), page_size: pageSizeInput.value, refresh: refreshInput.value}).toString();
      window.history.replaceState(null, "", url);
    } catch (error) {
      if (error.name !== "AbortError") notice.textContent = error.message || "刷新失败，保留当前内容";
    } finally {
      if (generation === state.generation) { state.busy = false; updateControls(); schedule(); }
    }
  }
  const openRequest = (id) => {
    const template = templateFor(rows, id);
    if (!template) return;
    state.focus = id; detailNotice.textContent = "";
    detail.replaceChildren(template.content.cloneNode(true));
    modal.showModal();
  };
  controls.addEventListener("submit", async event => {
    event.preventDefault();
    if (refreshButton.disabled) return;
    refreshButton.disabled = true;
    refreshButton.setAttribute("aria-busy", "true");
    try { await refreshView(true); }
    finally { refreshButton.disabled = false; refreshButton.removeAttribute("aria-busy"); }
  });
  controls.addEventListener("change", (event) => {
    if (event.target === filterInput || event.target === pageSizeInput) { state.page = 1; void load(true); }
    else { updateControls(); schedule(); }
  });
  previous.addEventListener("click", () => { state.page--; void load(true); });
  next.addEventListener("click", () => { state.page++; void load(true); });
  rows.addEventListener("click", (event) => { if (!event.target.closest("a")) { const row = event.target.closest("tr[data-request-id]"); if (row) openRequest(row.dataset.requestId); } });
  rows.addEventListener("keydown", (event) => { if (event.key === "Enter" && event.target.matches("tr[data-request-id]")) openRequest(event.target.dataset.requestId); });
  document.addEventListener("click", async (event) => {
    if (event.target.closest("[data-refresh-detail]")) { void load(true); return; }
    const close = event.target.closest("[data-close]");
    if (close) { document.getElementById(close.dataset.close)?.close(); return; }
    const button = event.target.closest("button.eye");
    if (!button) return;
    event.preventDefault();
    const target = button.closest(".original");
    if (button.getAttribute("aria-label") === "隐藏完整原值") {
      target.querySelector("code").textContent = target.dataset.preview;
      button.setAttribute("aria-label", "查看完整原值"); button.setAttribute("name", "reveal");
      button.value = target.dataset.revealId; button.querySelector(".eye-slash")?.remove();
      state.revealed = detail.querySelector('[aria-label="隐藏完整原值"]') !== null;
      updateControls(); schedule(); return;
    }
    state.controller?.abort(); ++state.generation; state.busy = true; clearTimeout(state.timer);
    try {
      const response = await request("/guard/", {method: "POST", headers: {"Content-Type": "application/x-www-form-urlencoded"}, body: new URLSearchParams({reveal: button.value, filter: state.filter, refresh: refreshInput.value}).toString()});
      if (!response.ok) throw new Error(response.status === 410 ? "原值已过期" : "无法读取原值");
      const source = new DOMParser().parseFromString(await response.text(), "text/html");
      const template = templateFor(source, state.focus);
      const value = [...template.content.querySelectorAll(".original")].find((item) => item.id === target.id);
      target.dataset.preview = target.querySelector("code").textContent; target.dataset.revealId = button.value;
      target.querySelector("code").textContent = value.querySelector("code").textContent;
      button.setAttribute("aria-label", "隐藏完整原值"); button.removeAttribute("name");
      state.revealed = true; detailNotice.textContent = "";
    } catch (error) { detailNotice.textContent = error.message || "无法读取原值"; }
    finally { state.busy = false; updateControls(); schedule(); }
  });
  modal.addEventListener("close", () => { state.focus = ""; state.revealed = false; detail.replaceChildren(); updateControls(); schedule(); });
  document.addEventListener("visibilitychange", () => {
    clearTimeout(state.timer);
    if (!document.hidden && !state.revealed && state.view !== "sessions") void refreshView();
  });
  const keyRows = document.querySelector("#key-rows");
  const keyHeaders = keyRows.closest("table").tHead.rows[0].cells;
  const addKey = document.querySelector("#add-key");
  const keyModal = document.querySelector("#key-modal");
  const keyForm = document.querySelector("#key-form");
  const keyInput = keyForm.elements.namedItem("key");
  const statusInput = keyForm.elements.namedItem("status");
  const statusLabels = Object.fromEntries(Array.from(statusInput.options, option => [option.value, option.text]));
  statusLabels.exhausted = "额度耗尽";
  statusLabels.error = "用量保存失败";
  const keyState = item => item.locked ? "locked" : item.enabled ? "enabled" : "disabled";
  const keyDisplayState = item => {
    const status = keyState(item);
    if (status !== "enabled") return status;
    if (item.usageError) return "error";
    return item.tokensRemaining === 0 || item.weeklyTokensRemaining === 0 ? "exhausted" : status;
  };

  const periodInfo = (item, period) => {
    const weekly = period === "week";
    const used = BigInt(weekly ? item.weeklyTokensUsed : item.tokensUsed);
    const limit = BigInt(weekly ? item.weeklyTokenLimit : item.tokenLimit);
    const topUp = BigInt(weekly ? item.weeklyTokenTopUp : item.tokenTopUp);
    const next = weekly ? item.weeklyNextResetAt : item.nextResetAt;
    return {used, limit, remaining: limit > used ? limit - used : 0n, topUp, next};
  };
  const keyStatus = document.querySelector("#key-status");
  const keyEditStatus = document.querySelector("#key-edit-status");
  const keyItems = new Map();
  let keyToken = "";
  async function loadKeys() {
    clearTimeout(state.timer);
    keyController?.abort();
    const controller = new AbortController();
    keyController = controller;
    try {
      const response = await request("/guard/keys", {signal: controller.signal});
      if (!response.ok) throw new Error("无法读取 Key 设置");
      const data = await response.json();
      if (controller.signal.aborted) return;
      keyToken = data.csrfToken;
      plans.clear(); defaultRates = data.defaultRates;
      for (const plan of data.plans) plans.set(plan.id, plan);
      const content = document.createDocumentFragment(); keyItems.clear();
      for (const item of data.items) {
        keyItems.set(item.id, item);
        const row = document.createElement("tr"); row.dataset.keyId = item.id;
        row.dataset.status = keyDisplayState(item);
        const plan = plans.get(item.planId);
        for (const text of [item.maskedKey, item.label || "—", statusLabels[row.dataset.status], item.rpm ? groupedCount(item.rpm) : "不限", item.concurrency ? groupedCount(item.concurrency) : "不限", groupedCount(item.active)]) {
          const cell = row.insertCell(); cell.textContent = String(text);
          if (cell.cellIndex >= 3) cell.dataset.label = keyHeaders[cell.cellIndex].textContent;
        }
        if (plan) row.cells[1].append(element("small", plan.name));
        for (const period of ["week", "month"]) {
          const {limit, used, remaining, topUp, next} = periodInfo(item, period);
          const cell = row.insertCell();
          cell.dataset.label = keyHeaders[cell.cellIndex].textContent;
          if (!limit) {cell.textContent = "不限"; continue;}
          if (!remaining) cell.className = "credit-warn";
          const progress = document.createElement("progress");
          progress.max = 10000; progress.value = used >= limit ? 10000 : Number(used * 10000n / limit);
          progress.setAttribute("aria-label", period === "week" ? "周额度已用比例" : "月额度已用比例");
          const expiry = element("small", next ? localTime(next).slice(5, 16) + " 重置" : "首次请求后起算");
          if (next) expiry.title = localTime(next).slice(0, 19) + " " + main.dataset.zoneLabel;
          cell.append(element("strong", groupedCount(used) + " / " + groupedCount(limit)), progress,
            element("small", "剩余 " + groupedCount(remaining) + (topUp ? " · 追加 " + groupedCount(topUp) : "")), expiry);
        }
        const actions = element("div", "", "key-actions");
        if (item.tokenQuota || item.weeklyTokenQuota) {
          const topUp = element("button", "追加");
          topUp.type = "button"; topUp.dataset.topUp = item.id; actions.append(topUp);
        }
        const button = element("button", "编辑");
        button.type = "button"; button.dataset.editKey = item.id; actions.append(button);
        const remove = element("button", "删除");
        remove.type = "button"; remove.dataset.deleteKey = item.id; actions.append(remove);
        row.insertCell().append(actions); content.append(row);
      }
      if (!data.items.length) {
        const row = element("tr", "", "empty");
        const cell = element("td", "暂无 Key");
        cell.colSpan = keyHeaders.length; row.append(cell); content.append(row);
      }
      const incoming = Array.from(content.children);
      if (incoming.length !== keyRows.rows.length || incoming.some((row, i) => row.dataset.keyId !== keyRows.rows[i].dataset.keyId)) {
        keyRows.replaceChildren(content);
      } else {
        incoming.forEach((row, i) => {
          const current = keyRows.rows[i];
          if (row.dataset.status !== current.dataset.status) current.replaceWith(row);
          else Array.from(row.cells).forEach((cell, j) => {
            if (!current.cells[j].isEqualNode(cell)) current.cells[j].replaceWith(cell);
          });
        });
      }
      keyUpdated.dateTime = new Date().toISOString();
      keyUpdated.textContent = localTime(keyUpdated.dateTime).slice(11, 19) + " 更新";
      keyUpdated.title = main.dataset.zoneLabel;
      keyStatus.textContent = ""; addKey.disabled = false; managePlans.disabled = false;
    } catch (error) {
      if (!controller.signal.aborted) keyStatus.textContent = error.message || "无法读取 Key 设置";
    } finally {
      if (keyController === controller) { keyController = null; schedule(); }
    }
  }

  const sessionView = document.querySelector("#sessions-view");
  const sessionHistory = document.querySelector("#session-history");
  const sessionIndex = document.querySelector("#session-index");
  const sessionDetail = document.querySelector("#session-detail");
  const sessionStatus = document.querySelector("#session-status");
  const sessionReveal = document.querySelector("#session-reveal");
  const sessionEntry = document.querySelector("#session-entry");
  const entryContent = document.querySelector("#entry-content");
  const entryStatus = document.querySelector("#entry-status");
  const entryTiming = document.querySelector("#session-timing");
  let selectedEntry = null;
  let entryGeneration = 0;
  const archive = {id: "", token: "", page: 1, index: 1, generation: 0, visible: false};
  const element = (tag, text = "", style = "") => {
    const node = document.createElement(tag);
    node.textContent = text;
    if (style) node.className = style;
    return node;
  };
  const sessionButton = (label, callback) => {
    const button = element("button", label);
    button.type = "button";
    button.addEventListener("click", callback);
    return button;
  };
  const setPages = (selector, data, callback, summary) => {
    const prev = sessionButton("上一页", () => callback(data.page - 1));
    const more = sessionButton("下一页", () => callback(data.page + 1));
    prev.disabled = data.page <= 1;
    more.disabled = data.page >= data.pages;
    const footer = document.querySelector(selector);
    footer.replaceChildren(element("small", `${summary} · 第 ${data.page} / ${data.pages} 页`));
    if (data.pages > 1) footer.append(prev, more);
  };
  const formatter = new Intl.DateTimeFormat("en-GB", {
    timeZone: main.dataset.timezone, year: "numeric", month: "2-digit", day: "2-digit",
    hour: "2-digit", minute: "2-digit", second: "2-digit", fractionalSecondDigits: 3, hourCycle: "h23"
  });
  const localTime = value => {
    const parts = Object.fromEntries(formatter.formatToParts(new Date(value)).map(part => [part.type, part.value]));
    return `${parts.year}-${parts.month}-${parts.day} ${parts.hour}:${parts.minute}:${parts.second}.${parts.fractionalSecond}`;
  };
  const stamp = (value, date = false) => {
    const local = localTime(value);
    const time = element("time", date ? local.slice(0, 19) : local.slice(11));
    time.title = local + " " + main.dataset.zoneLabel;
    time.dateTime = value;
    return time;
  };
  const sessionError = (error) => { (sessionEntry?.open ? entryStatus : sessionStatus).textContent = error.message || "读取会话失败"; };
  const sessionCall = async (action, fields = {}) => {
    const response = await request("/guard/sessions", {method: "POST", headers: {"Content-Type": "application/json", "X-Guard-CSRF": archive.token}, body: JSON.stringify({id: archive.id, action, ...fields})});
    if (!response.ok) throw new Error(response.status === 404 ? "会话或请求已过期" : "处理会话失败，请刷新后重试");
    if (action !== "export" && action !== "rollout") return response.json();
    const filename = response.headers.get("Content-Disposition")?.match(/filename="([a-z0-9T-]+\.jsonl)"/)?.[1];
    if (!filename) throw new Error("未收到有效的导出文件名");
    return {file: await response.blob(), filename};
  };
  const actionName = (kind) => ({turn: "对话", compaction: "上下文压缩", prewarm: "预热", memory: "记忆"}[kind] || kind);
  const asText = (value) => {
    if (typeof value === "string") return value;
    if (Array.isArray(value)) return value.map((part) => part?.attachment_omitted ? "附件已省略" : part?.text ?? JSON.stringify(part)).join("\n");
    return JSON.stringify(value, null, 2);
  };
  const renderMessage = (message, group, reveal) => {
    const box = element("div", "", "session-message");
    const item = message.payload;
    const role = item?.role || message.role;
    const kind = item?.type || message.type;
    const labels = {user: "用户", assistant: "Codex", developer: "开发者", system: "系统", function_call: "工具调用", function_call_output: "工具结果", custom_tool_call: "工具调用", custom_tool_call_output: "工具结果", reasoning: "推理摘要", compaction: "上下文压缩"};
    const label = labels[role] || labels[kind] || (message.large ? "大型消息" : kind) || "消息";
    box.dataset.role = role || "";
    const title = element("h3", label);
    title.append(element("small", `#${message.seq}`));
    if (group.info.first_masked_items?.includes(message.seq)) title.append(element("small", "首次脱敏", "marked"));
    if (!reveal) {
      title.append(element("small", "••••••"));
      box.append(title);
    } else if (message.large) {
      const button = sessionButton("加载内容", async () => {
        button.disabled = true;
        try {
          const payload = await sessionCall("item", {seq: message.seq, request: group.request_id});
          if (box.isConnected && archive.visible) box.replaceWith(renderMessage({...message, large: false, payload}, group, true));
        } catch (error) { sessionError(error); button.disabled = false; }
      });
      title.append(button); box.append(title);
    } else if (item && role && item.content !== undefined) {
      box.append(title, element("pre", asText(item.content)));
    } else {
      const fold = element("details");
      fold.append(element("summary", [label, item?.name, item?.call_id].filter(Boolean).join(" · ")), element("pre", asText(item?.output ?? item?.arguments ?? item?.input ?? item?.summary ?? item)));
      box.append(fold);
    }
    return box;
  };
  const showSessionRequest = async (group) => {
    const generation = archive.generation;
    try {
      const response = await request("/guard/data", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({focus: group.request_id, pageSize: 1})});
      if (!response.ok) throw new Error("读取请求失败");
      const data = await response.json();
      if (generation !== archive.generation) return;
      const template = templateFor(parse(data.focusHtml), group.request_id);
      if (template) {
        state.focus = group.request_id;
        detailNotice.textContent = "";
        detail.replaceChildren(template.content.cloneNode(true));
      } else {
        detailNotice.textContent = "该请求已离开实时列表，以下为会话归档。";
        const info = group.info;
        const panel = element("div", "", "meta");
        panel.append(element("p", `Guard 请求 ${group.request_id}`), element("p", `HTTP ${info.http_status} · ${info.model} · ${groupedCount(info.attempts)} 次尝试`));
        for (const [name, value] of [["收到请求", info.received_at], ["开始脱敏", info.mask_started_at], ["脱敏完成", info.mask_finished_at], ["首次还原", info.restore_first_at], ["最后还原", info.restore_last_at], ["处理结束", info.completed_at]]) {
          if (value) panel.append(element("p", `${name}  ${value}`));
        }
        detail.replaceChildren(panel);
      }
      modal.showModal();
    } catch (error) { sessionError(error); }
  };
  const renderEntry = (group, reveal) => {
    const info = group.info;
    const article = document.createDocumentFragment();
    const head = element("div", "", "session-head");
    head.append(stamp(info.received_at, true), element("strong", info.model), element("small", actionName(info.request_kind)));
    if (info.result !== "completed") head.append(element("span", info.result === "incomplete" ? "未完成" : "失败", "issue"));
    head.append(element("small", `Thread ${info.thread_id}`));
    if (info.turn_id) head.append(element("small", `Turn ${info.turn_id}`));
    const body = element("div", "", "session-body");
    for (const message of group.messages || []) body.append(renderMessage(message, group, reveal));
    if (!group.messages?.length) body.append(element("p", `引用已有消息 · 输入 #${info.input_head} · 输出 #${info.output_head}`, "session-message"));
    if (info.error && reveal) body.append(element("pre", asText(info.error)));
    const audit = element("div", "", "session-audit");
    const states = {masked: "已脱敏", skipped: "未执行脱敏", bypassed: "透传", warned: "仅提醒", clean: "未命中"};
    audit.append(element("b", states[info.mask_status] || info.mask_status, info.mask_status === "masked" ? "hit" : ""));
    if (info.mask_started_at) {
      const interval = element("span");
      interval.append(stamp(info.mask_started_at), " – ", stamp(info.mask_finished_at), " " + main.dataset.zoneLabel + " · ", info.mask_duration_ms < 1 ? "<0.001 秒" : `${(info.mask_duration_ms / 1000).toFixed(3)} 秒`);
      audit.append(interval);
    }
    if (info.warnings) audit.append(element("span", `提醒 ${groupedCount(Object.values(info.warnings).reduce((n, value) => n + value, 0))} 处`));
    if (info.kinds) audit.append(element("span", Object.entries(info.kinds).map(([key, value]) => `${key} × ${groupedCount(value)}`).join(" · ")));
    if (info.masked_items?.length) audit.append(element("span", `命中 #${info.masked_items.join("、#")}`));
    if (info.restore_first_at) {
      const restore = element("span", "首次还原 ");
      restore.append(stamp(info.restore_first_at)); audit.append(restore);
    }
    if (info.previous_response_id) audit.append(element("span", `前序响应 ${info.previous_response_id}`));
    if (info.prefix) audit.append(element("span", `已存历史输入 ${groupedCount(info.prefix)} 项`));
    if (info.missing_base) audit.append(element("span", "缺少前序响应"));
    if (info.usage?.output_tokens) audit.append(element("span", `输出 ${groupedCount(info.usage.output_tokens)} tokens`));
    article.append(head, body, audit);
    return article;
  };

  const loadEntry = async (visible) => {
    const generation = ++entryGeneration;
    archive.visible = false;
    entryContent.replaceChildren();
    entryStatus.textContent = "正在加载…";
    sessionReveal.disabled = true;
    try {
      const data = await sessionCall(visible ? "reveal" : "detail", {request: selectedEntry.request_id});
      if (generation !== entryGeneration || !sessionEntry.open) return;
      const group = data.history[0];
      if (group?.request_id !== selectedEntry.request_id) throw new Error("找不到这次请求");
      archive.visible = visible;
      sessionReveal.textContent = visible ? "隐藏原文" : "查看原文";
      entryContent.replaceChildren(renderEntry(group, visible));
      entryStatus.textContent = "";
    } catch (error) {
      if (generation === entryGeneration) sessionError(error);
    } finally {
      if (generation === entryGeneration) sessionReveal.disabled = false;
    }
  };
  const openEntry = (group) => {
    selectedEntry = group;
    entryTiming.dataset.sessionRequest = group.request_id;
    sessionEntry.showModal();
    sessionEntry.scrollTop = 0;
    void loadEntry(true);
  };
  const renderRow = (group, focus) => {
    const info = group.info;
    const row = element("article", "", group.request_id === focus ? "focus" : "");
    const inspect = sessionButton("", () => openEntry(group));
    inspect.className = "entry-open";
    inspect.title = "查看本次请求的完整原文";
    inspect.dataset.entry = group.request_id;
    const turn = element("span", info.turn_id ? `Turn ${info.turn_id}` : "—", "turn");
    turn.title = turn.textContent;
    const model = element("strong", info.model || "—", "model");
    model.title = info.model;
    const status = info.result !== "completed" ? (info.result === "incomplete" ? "未完成" : "失败") : ({masked:"已脱敏",warned:"提醒",bypassed:"透传"}[info.mask_status] || "完成");
    const summary = element("span", `输入 +${groupedCount(info.input_count - info.prefix)} · 输出 ${groupedCount(info.output_count)}`, "counts");
    summary.title = `新增输入 ${groupedCount(info.input_count - info.prefix)} 项，输出 ${groupedCount(info.output_count)} 项`;
    const time = stamp(info.received_at, true);
    time.replaceChildren(element("span", time.textContent.slice(0, 11), "day"), time.textContent.slice(11));
    inspect.append(time, turn, model, summary, element("span", actionName(info.request_kind), "type"), element("span", status, info.result !== "completed" ? "issue" : info.mask_status === "masked" ? "hit" : ""), element("span", "详情", "entry-action"));
    const rollout = sessionButton("导出到这条", () => confirmAction("rollout", group.request_id));
    rollout.dataset.rollout = group.request_id;
    row.append(inspect, rollout);
    return row;
  };
  const loadSession = async (id, page = 0, focus = "") => {
    const generation = ++archive.generation;
    if (archive.id !== id || archive.page !== page) sessionHistory.replaceChildren();
    archive.id = id;
    archive.visible = false;
    sessionIndex.hidden = true;
    sessionDetail.hidden = false;
    if (sessionEntry.open) sessionEntry.close();
    sessionStatus.textContent = "";
    try {
      const data = await sessionCall("summary", {page, request: focus});
      if (generation !== archive.generation) return;
      archive.page = data.page;
      const first = data.history[0].info;
      document.querySelector("#session-title").textContent = `${first.session_id} · ${data.session.key}`;
      const content = document.createDocumentFragment();
      const threads = new Map();
      for (const group of data.history) {
        const info = group.info;
        if (!threads.has(info.thread_id)) {
          const header = element("div", "", "thread-title");
          const label = element("span", `Thread ${info.thread_id}`);
          label.title = label.textContent;
          header.append(label);
          if (info.parent_thread_id) {
            const parent = element("span", `Parent ${info.parent_thread_id}`);
            parent.title = parent.textContent;
            header.append(parent);
          }
          const entries = element("div", "", "thread-entries");
          threads.set(info.thread_id, entries);
          content.append(header, entries);
        }
        threads.get(info.thread_id).append(renderRow(group, focus));
      }
      sessionHistory.replaceChildren(content);
      setPages("#session-detail-page", data, (n) => void loadSession(id, n), `${groupedCount(data.session.requests)} 次请求 · ${groupedCount(data.session.items)} 条消息`);
      if (focus) sessionHistory.querySelector(".focus")?.scrollIntoView({block: "center"});
    } catch (error) { if (generation === archive.generation) sessionError(error); }
  };
  const clearSession = () => {
    ++archive.generation; archive.visible = false; archive.id = "";
    if (sessionEntry.open) sessionEntry.close();
    sessionHistory.replaceChildren();
    document.querySelector("#session-detail-page").replaceChildren();
    document.querySelector("#session-title").textContent = "";
    sessionDetail.hidden = true; sessionIndex.hidden = false;
  };
  const loadSessions = async (page = 1, id = "", focus = "") => {
    clearSession();
    const generation = archive.generation;
    sessionStatus.textContent = "";
    try {
      const response = await request(`/guard/sessions?page=${page}`);
      if (!response.ok) throw new Error("读取会话列表失败");
      const data = await response.json();
      if (generation !== archive.generation) return;
      archive.index = data.page; archive.token = data.csrfToken;
      if (id) { void loadSession(id, 0, focus); return; }
      const content = document.createDocumentFragment();
      for (const item of data.items) {
        const row = sessionButton("", () => void loadSession(item.id));
        row.className = "session-row";
        row.append(element("span", item.name, "session-name"), element("span", item.key, "key"));
        for (const [label, value] of [["请求", item.requests], ["消息", item.items], ["脱敏", item.masked]]) {
          const cell = element("span", groupedCount(value)); cell.dataset.label = label; row.append(cell);
        }
        row.append(stamp(item.updated, true)); content.append(row);
      }
      if (!data.items.length) content.append(element("p", "暂无 Codex 会话", "session-head"));
      document.querySelector("#session-rows").replaceChildren(content);
      setPages("#session-index-page", data, loadSessions, `共 ${groupedCount(data.total)} 个会话`);
      if (data.gaps) sessionStatus.textContent = `本次运行中有 ${data.gaps} 次归档异常，记录可能不完整`;
    } catch (error) { if (generation === archive.generation) sessionError(error); }
  };
  const switchView = (name, id, focus) => {
    state.view = name;
    if (name !== "requests") state.controller?.abort();
    if (name !== "keys") keyController?.abort();
    if (sessionView) {
      sessionView.hidden = name !== "sessions";
      if (sessionView.hidden) clearSession();
      else void loadSessions(archive.index, id, focus);
    }
    document.querySelector("#requests-view").hidden = name !== "requests";
    document.querySelector("#keys-view").hidden = name !== "keys";
    controls.querySelectorAll("[data-tools]").forEach(item => { item.hidden = item.dataset.tools !== name; });
    document.querySelectorAll("[data-view]").forEach((item) => item.setAttribute("aria-pressed", String(item.dataset.view === name)));
    if (name === "keys") void loadKeys();
    schedule();
  };
  document.querySelectorAll("[data-view]").forEach((button) => button.addEventListener("click", () => switchView(button.dataset.view)));
  const confirmAction = (action, requestId = "") => {
    const confirm = document.querySelector("#session-confirm");
    confirm.returnValue = "";
    confirm.dataset.action = action;
    confirm.dataset.request = requestId;
    document.querySelector("#session-provider-settings").hidden = action !== "rollout";
    confirm.querySelector("h2").textContent = action === "delete" ? "删除这条会话？" : (action === "rollout" ? "导出到 Codex？" : "导出完整归档？");
    const scope = requestId ? "从分支开始到所选请求，包含这条回答，不含后续请求。" : "下载最近一次请求所在的分支。";
    confirm.querySelector("p").textContent = {
      delete: "此会话的所有分支、消息和附件将从本机删除，无法撤销。",
      rollout: `${scope}文件含未脱敏原文，下载后显示恢复命令。`,
      export: "包含所有分支和脱敏记录的明文 JSONL。如需续聊，请选择「导出到 Codex」。"
    }[action];
    confirm.showModal();
  };
  if (sessionView) {
    detail.addEventListener("click", (event) => {
      const button = event.target.closest("[data-session]");
      if (button) { modal.close(); switchView("sessions", button.dataset.session, state.focus); }
    });
    document.querySelector("#session-back").addEventListener("click", () => void loadSessions(archive.index));
    sessionReveal.addEventListener("click", () => void loadEntry(!archive.visible));
    entryTiming.addEventListener("click", () => void showSessionRequest(selectedEntry));
    sessionEntry.addEventListener("close", () => {
      ++entryGeneration;
      selectedEntry = null;
      archive.visible = false;
      entryContent.replaceChildren();
      entryStatus.textContent = "";
    });
    const providerInput = document.querySelector("#session-provider");
    try { providerInput.value = window.localStorage.getItem("guard.codexProvider") || ""; } catch { providerInput.value = ""; }
    const confirm = document.querySelector("#session-confirm");
    document.querySelector("#session-delete").addEventListener("click", () => confirmAction("delete"));
    document.querySelector("#session-resume").addEventListener("click", () => confirmAction("rollout"));
    document.querySelector("#session-export").addEventListener("click", () => confirmAction("export"));
    confirm.addEventListener("close", async () => {
      if (confirm.returnValue !== "confirm") return;
      const id = archive.id;
      const {action, request: requestId} = confirm.dataset;
      try {
        if (action === "delete") {
          await sessionCall("delete");
          if (id === archive.id) void loadSessions(archive.index);
        } else {
          const provider = action === "rollout" ? providerInput.value.trim() : "";
          const {file, filename} = await sessionCall(action, {request: requestId, provider});
          const rollout = filename.match(/^rollout-(\d{4})-(\d{2})-(\d{2})T\d{2}-\d{2}-\d{2}-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$/);
          if (action === "rollout" && !rollout) throw new Error("导出文件名不符合 Codex 要求");
          const link = element("a");
          link.href = URL.createObjectURL(file); link.download = filename;
          link.click(); setTimeout(() => URL.revokeObjectURL(link.href), 1000);
          if (rollout && action === "rollout") {
            try { window.localStorage.setItem("guard.codexProvider", provider); } catch { providerInput.value = provider; }
            document.querySelector("#session-filename").textContent = filename;
            document.querySelector("#session-folder").textContent = `~/.codex/sessions/${rollout[1]}/${rollout[2]}/${rollout[3]}/`;
            document.querySelector("#session-command").textContent = `codex resume ${rollout[4]}`;
            document.querySelector("#session-restore").showModal();
          }
        }
      } catch (error) { sessionError(error); }
    });
  }

  const managePlans = document.querySelector("#manage-plans");
  const planModal = document.querySelector("#plan-modal");
  const planForm = document.querySelector("#plan-form");
  const planList = document.querySelector("#plan-list");
  const planStatus = document.querySelector("#plan-status");
  const planRates = document.querySelector("#plan-rates");
  const planSelect = keyForm.elements.namedItem("planId");
  const editPlan = document.querySelector("#key-plan-editor");
  const copyPlan = document.querySelector("#copy-plan");
  const deletePlan = document.querySelector("#delete-plan");
  const plans = new Map();
  let defaultRates = {};
  let activePlan = "";
  let draftQuota;
  const quotaFields = ["tokenQuota", "weeklyTokenQuota", "tokenResetDay"];
  const maxCredit = 9223372036854775807n;
  const parseAmount = value => {
    if (value.length > 48) return null;
    const match = /^(\d+|\d{1,3}(?:,\d{3})+)(?:\.(\d+))?([kmb]?)$/i.exec(value.trim());
    if (!match) return null;
    const scale = {k: 3, m: 6, b: 9}[match[3].toLowerCase()] || 0;
    const fraction = (match[2] || "").replace(/0+$/, "");
    if (fraction.length > scale || (match[2] && !scale)) return null;
    const amount = BigInt(match[1].replaceAll(",", "") + fraction.padEnd(scale, "0"));
    return amount <= maxCredit ? amount : null;
  };
  const amountFields = 'input[name="weeklyTokenQuota"],input[name="tokenQuota"],input[name="addTokens"],input[data-rate]';
  for (const eventName of ["focusin", "focusout"]) {
    document.addEventListener(eventName, event => {
      const input = event.target;
      if (!input.matches(amountFields)) return;
      const amount = parseAmount(input.value);
      if (amount !== null) input.value = eventName === "focusin" ? String(amount) : groupedCount(amount);
    });
  }
  const checkedAmount = (input, minimum = 0n, maximum = maxCredit) => {
    const amount = parseAmount(input.value);
    if (amount === null || amount < minimum || amount > maximum) {
      input.setCustomValidity("请输入 " + groupedCount(minimum) + " 至 " + groupedCount(maximum) + " 之间的整数");
      input.reportValidity();
      input.addEventListener("input", () => input.setCustomValidity(""), {once: true});
      return null;
    }
    return String(amount);
  };
  const readQuota = form => {
    const weeklyTokenQuota = checkedAmount(form.elements.weeklyTokenQuota);
    if (weeklyTokenQuota === null) return null;
    const tokenQuota = checkedAmount(form.elements.tokenQuota);
    if (tokenQuota === null) return null;
    return {weeklyTokenQuota, tokenQuota, tokenResetDay: form.elements.tokenResetDay.valueAsNumber};
  };
  const fillQuota = (form, source, disabled = false) => {
    for (const name of quotaFields) {
      const field = form.elements.namedItem(name);
      field.disabled = disabled;
      field.setCustomValidity("");
      field.value = name === "tokenResetDay" ? String(source?.[name] ?? 1) : groupedCount(source?.[name] ?? 0);
    }
  };
  const option = (text, value) => {
    const item = element("option", text);
    item.value = value;
    return item;
  };
  const choosePlan = id => {
    planSelect.replaceChildren(option("自定义", ""));
    for (const plan of plans.values()) planSelect.append(option(plan.name, plan.id));
    const selected = plans.get(id);
    planSelect.value = selected?.id ?? "";
    fillQuota(keyForm, selected || draftQuota, Boolean(selected));
    editPlan.textContent = selected ? "编辑规则" : "新建规则";
  };
  planSelect.addEventListener("change", () => {
    if (!keyForm.elements.tokenQuota.disabled) draftQuota = readQuota(keyForm) || draftQuota;
    choosePlan(planSelect.value);
  });
  const previewCapacity = () => {
    const week = parseAmount(planForm.elements.weeklyTokenQuota.value);
    const month = parseAmount(planForm.elements.tokenQuota.value);
    const limit = week === null || month === null ? null : week && month ? (week < month ? week : month) : week || month;
    document.querySelector("#plan-preview").textContent = limit ? "按 " + groupedCount(limit) + " Credit 计算" : "";
    for (const row of planRates.children) {
      const rate = parseAmount(row.querySelector("[data-rate]").value);
      const output = row.querySelector("output");
      const capacity = rate && limit ? limit / rate : null;
      output.value = capacity === null ? (limit === 0n && rate ? "不限" : "—") : groupedCount(capacity);
      output.title = capacity === null ? "" : groupedCount(capacity) + " Token";
    }
  };
  planForm.addEventListener("input", previewCapacity);
  const rateRow = (model, rate, preset = false) => {
    const row = element("div", "", "rate-row");
    row.dataset.rateRow = "";
    const input = element("input");
    input.dataset.model = "";
    input.value = model;
    input.placeholder = "模型 ID";
    input.required = true; input.maxLength = 512;
    input.readOnly = preset;
    input.setAttribute("aria-label", "模型名称");
    if (preset) input.value = model === "*" ? "其他模型" : model[0].toUpperCase() + model.slice(1);
    if (preset) input.dataset.preset = model;
    const factor = element("input");
    factor.inputMode = "numeric"; factor.required = true; factor.pattern = "[0-9,]+";
    factor.dataset.rate = ""; factor.value = groupedCount(rate);
    factor.setAttribute("aria-label", (model || "新模型") + " 每 Token 消耗的 Credit");
    const cost = element("output");
    row.append(input, factor, cost);
    if (!preset) {
      const remove = element("button", "×");
      remove.type = "button"; remove.setAttribute("aria-label", "移除模型");
      remove.addEventListener("click", () => row.remove());
      row.append(remove);
    }
    planRates.append(row);
    if (!preset) previewCapacity();
    return input;
  };
  const planKeys = id => [...keyItems.values()].filter(item => item.planId === id).length;
  const renderPlanList = () => {
    planList.replaceChildren();
    for (const plan of plans.values()) {
      const button = element("button");
      button.type = "button";
      button.setAttribute("aria-pressed", String(plan.id === activePlan));
      button.append(element("strong", plan.name), element("small", groupedCount(planKeys(plan.id)) + " 个 Key"));
      button.addEventListener("click", () => openPlan(plan.id));
      planList.append(button);
    }
  };
  const openPlan = (id, copy = false) => {
    const plan = plans.get(id);
    activePlan = copy ? "" : plan?.id || "";
    renderPlanList();
    planForm.reset();
    planForm.elements.namedItem("name").value = (plan?.name || "") + (copy ? " 副本" : "");
    fillQuota(planForm, plan || (keyModal.open ? draftQuota : null));
    const count = activePlan ? planKeys(activePlan) : 0;
    document.querySelector("#plan-bound").textContent = count ? "修改将应用到 " + groupedCount(count) + " 个 Key" : "";
    deletePlan.textContent = "删除";
    deletePlan.hidden = !activePlan || count > 0;
    copyPlan.hidden = !activePlan;
    planRates.replaceChildren();
    const fixed = {luna: defaultRates.luna, sol: defaultRates.sol, astra: defaultRates.astra, "*": 1};
    for (const [model, rate] of Object.entries(fixed)) rateRow(model, plan?.rates?.[model] ?? rate, true);
    for (const [model, rate] of Object.entries(plan?.rates || {})) {
      if (!Object.hasOwn(fixed, model)) rateRow(model, rate);
    }
    previewCapacity();
    planStatus.textContent = "";
    if (!planModal.open) planModal.showModal();
    planModal.scrollTop = 0;
  };
  managePlans.addEventListener("click", () => openPlan(plans.keys().next().value));
  editPlan.addEventListener("click", () => {
    if (!planSelect.value) {
      const current = readQuota(keyForm);
      if (!current) return;
      draftQuota = current;
    }
    openPlan(planSelect.value);
  });
  document.querySelector("#add-rate").addEventListener("click", () => rateRow("", 1).focus());
  document.querySelector("#new-plan").addEventListener("click", () => openPlan(""));
  copyPlan.addEventListener("click", () => openPlan(activePlan, true));
  const storePlan = async data => {
    const submit = planForm.querySelector('[type="submit"]');
    if (submit.disabled) return;
    submit.disabled = true;
    try {
      const response = await request("/guard/keys", {method: "POST", headers: {"Content-Type": "application/json", "X-Guard-CSRF": keyToken}, body: JSON.stringify(data)});
      if (!response.ok) throw new Error(await response.text());
      const saved = await response.json();
      await loadKeys();
      if (keyModal.open) choosePlan(data.deletePlan ? "" : saved.id);
      planModal.close();
    } catch (error) { planStatus.textContent = error.message || "规则保存失败"; }
    finally { submit.disabled = false; }
  };
  deletePlan.addEventListener("click", () => {
    if (deletePlan.textContent !== "确认删除") {
      deletePlan.textContent = "确认删除";
      return;
    }
    void storePlan({deletePlan: activePlan});
  });
  planForm.addEventListener("submit", event => {
    event.preventDefault();
    const limits = readQuota(planForm);
    if (!limits) return;
    const rates = Object.create(null);
    for (const row of planRates.children) {
      const input = row.querySelector("[data-model]");
      const name = input.dataset.preset || input.value.trim().toLowerCase();
      if (!name || Object.hasOwn(rates, name)) {
        planStatus.textContent = "模型名称不能为空或重复。"; input.focus(); return;
      }
      const rate = checkedAmount(row.querySelector("[data-rate]"), 1n);
      if (rate === null) return;
      rates[name] = rate;
    }
    void storePlan({plan: {id: activePlan, name: planForm.elements.namedItem("name").value.trim(), rates, ...limits}});
  });

  const openKeyForm = (item) => {
    keyForm.reset();
    draftQuota = item;
    choosePlan(item?.planId);
    document.querySelector("#key-title").textContent = item ? "编辑 Key" : "添加 Key";
    keyForm.elements.namedItem("id").value = item?.id ?? "";
    keyInput.type = item ? "text" : "password";
    keyInput.readOnly = Boolean(item);
    keyInput.value = item?.maskedKey ?? "";
    if (item) {
      for (const name of ["label", "rpm", "concurrency"]) keyForm.elements.namedItem(name).value = String(item[name] ?? "");
      statusInput.value = keyState(item);
    }
    keyEditStatus.textContent = ""; keyModal.showModal();
    if (!item) keyInput.focus();
  };
  addKey.addEventListener("click", () => openKeyForm());
  keyModal.addEventListener("close", () => { keyInput.value = ""; });
  const topUpModal = document.querySelector("#top-up-modal");
  const topUpForm = document.querySelector("#top-up-form");
  const topUpStatus = document.querySelector("#top-up-status");
  const topUpAmount = topUpForm.elements.namedItem("addTokens");
  const topUpBalance = document.querySelector("#top-up-balance");
  const periodSelect = topUpForm.elements.namedItem("period");
  const showTopUp = () => {
    const item = keyItems.get(topUpForm.dataset.keyId);
    if (!item) return;
    const {limit, used, next} = periodInfo(item, periodSelect.value);
    document.querySelector("#top-up-current").textContent = "已用 " + groupedCount(used) + " / " + groupedCount(limit) + " Credit · " + (next ? localTime(next).slice(0, 16) + " 到期（" + main.dataset.zoneLabel + "）" : "首次模型请求后 7 天到期");
    const value = parseAmount(topUpAmount.value);
    const available = limit + (value ?? 0n);
    topUpBalance.value = value && available <= maxCredit ? "追加后剩余 " + groupedCount(available > used ? available - used : 0n) + " Credit" : "";
    topUpAmount.setCustomValidity("");
  };
  const openTopUp = item => {
    topUpForm.reset();
    topUpForm.dataset.keyId = item.id;
    document.querySelector("#top-up-key").textContent = [item.label, item.maskedKey].filter(Boolean).join(" · ");
    periodSelect.replaceChildren();
    if (item.weeklyTokenQuota) periodSelect.append(option("本周", "week"));
    if (item.tokenQuota) periodSelect.append(option("本月", "month"));
    if (item.tokensRemaining === 0 && item.weeklyTokensRemaining !== 0) periodSelect.value = "month";
    topUpStatus.textContent = ""; showTopUp();
    topUpModal.showModal(); topUpAmount.focus();
  };
  topUpAmount.addEventListener("input", showTopUp);
  periodSelect.addEventListener("change", showTopUp);
  const deleteForm = document.querySelector("#delete-key-form");
  const deleteStatus = document.querySelector("#delete-key-status");
  keyRows.addEventListener("click", (event) => {
    const button = event.target.closest("[data-edit-key]");
    if (button) openKeyForm(keyItems.get(button.dataset.editKey));
    const topUp = event.target.closest("[data-top-up]");
    if (topUp) openTopUp(keyItems.get(topUp.dataset.topUp));
    const remove = event.target.closest("[data-delete-key]");
    if (remove) {
      const item = keyItems.get(remove.dataset.deleteKey);
      deleteForm.dataset.keyId = item.id;
      deleteStatus.textContent = "";
      document.querySelector("#delete-key-target").textContent = [item.label, item.maskedKey].filter(Boolean).join(" · ");
      document.querySelector("#delete-key-modal").showModal();
    }
  });
  const saveKey = async (form, notice, settings) => {
    const button = form.querySelector('button[type="submit"]');
    if (button.disabled) return;
    button.disabled = true;
    try {
      const response = await request("/guard/keys", {method: "POST", headers: {"Content-Type": "application/json", "X-Guard-CSRF": keyToken}, body: JSON.stringify(settings)});
      if (!response.ok) throw new Error(await response.text());
      form.closest("dialog").close(); await loadKeys();
    } catch (error) { notice.textContent = error.message || "保存失败，请刷新后检查额度"; }
    finally { button.disabled = false; }
  };
  keyForm.addEventListener("submit", (event) => {
    event.preventDefault();
    const input = Object.fromEntries(new FormData(keyForm));
    const settings = {label: input.label, enabled: input.status !== "disabled", locked: input.status === "locked", rpm: Number(input.rpm), concurrency: Number(input.concurrency)};
    if (input.id) settings.id = input.id;
    else settings.key = input.key.trim();
    settings.planId = input.planId;
    if (!input.planId) {
      const limits = readQuota(keyForm);
      if (!limits) return;
      Object.assign(settings, limits);
    }
    void saveKey(keyForm, keyEditStatus, settings);
  });
  topUpForm.addEventListener("submit", (event) => {
    event.preventDefault();
    const id = topUpForm.dataset.keyId;
    const period = periodSelect.value;
    const item = keyItems.get(id);
    if (!item) { topUpStatus.textContent = "Key 已变更，请刷新列表。"; return; }
    const amount = checkedAmount(topUpAmount, 1n, maxCredit - periodInfo(item, period).limit);
    if (amount !== null) void saveKey(topUpForm, topUpStatus, {id, addTokens: amount, period});
  });
  deleteForm.addEventListener("submit", (event) => {
    event.preventDefault();
    void saveKey(deleteForm, deleteStatus, {id: deleteForm.dataset.keyId, delete: true});
  });
  updateControls(); schedule();
})();
