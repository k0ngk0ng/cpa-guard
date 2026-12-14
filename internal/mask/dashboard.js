(() => {
  "use strict";
  const main = document.querySelector("main");
  const rows = document.querySelector("#guard-rows");
  const controls = document.querySelector("#guard-controls");
  const notice = document.querySelector("#feed-status");
  const count = document.querySelector("#feed-count");
  const modal = document.querySelector("#request-modal");
  const detail = document.querySelector("#request-details");
  const detailNotice = document.querySelector("#detail-status");
  if (!main || !rows || !controls || !modal) return;
  const request = async (url, options) => {
    const response = await fetch(url, {credentials: "same-origin", cache: "no-store", ...options});
    if (response.status === 401) {
      window.location.replace("/guard/");
      throw new Error("登录已失效，请重新登录");
    }
    return response;
  };
  const filterInput = controls.elements.namedItem("filter");
  const refreshInput = controls.elements.namedItem("refresh");
  const pageSizeInput = controls.elements.namedItem("page_size");
  const previous = document.querySelector("#previous-page");
  const next = document.querySelector("#next-page");
  const state = {filter: filterInput.value, page: Number(main.dataset.page), pages: Number(main.dataset.pages), total: Number(main.dataset.total), focus: "", revealed: false, busy: false, generation: 0, controller: null, timer: null};
  const parse = (html) => new DOMParser().parseFromString(`<table><tbody>${html}</tbody></table>`, "text/html");
  const templateFor = (source, id) => [...source.querySelectorAll("template[data-details-id]")].find((item) => item.dataset.detailsId === id);
  const updateControls = () => {
    main.setAttribute("aria-busy", String(state.busy));
    previous.disabled = state.page <= 1;
    next.disabled = state.page >= state.pages;
    count.textContent = `共 ${state.total} 条 · 第 ${state.page} / ${state.pages} 页`;
    main.dataset.guardPaused = String(state.revealed);
    main.dataset.refresh = refreshInput.value;
    let paused = controls.querySelector(".paused");
    if (state.revealed && !paused) {
      paused = document.createElement("span"); paused.className = "paused"; paused.textContent = "查看原值时暂停自动刷新"; controls.append(paused);
    } else if (!state.revealed && paused) paused.remove();
  };
  const schedule = () => {
    clearTimeout(state.timer);
    if (Number(refreshInput.value) > 0 && !state.revealed) state.timer = setTimeout(() => { if (document.hidden) schedule(); else if (!document.querySelector("#keys-view").hidden) void loadKeys().finally(schedule); else void load(); }, Number(refreshInput.value) * 1000);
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
  controls.addEventListener("submit", (event) => { event.preventDefault(); void load(true); });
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
  document.addEventListener("visibilitychange", () => { if (!document.hidden && !state.revealed) void load(); });
  const keyRows = document.querySelector("#key-rows");
  const keyModal = document.querySelector("#key-modal");
  const keyForm = document.querySelector("#key-form");
  const keyStatus = document.querySelector("#key-status");
  const keyEditStatus = document.querySelector("#key-edit-status");
  const keyItems = new Map();
  let keyToken = "";
  async function loadKeys() {
    try {
      const response = await request("/guard/keys");
      if (!response.ok) throw new Error("无法读取 Key 设置");
      const data = await response.json(); keyToken = data.csrfToken;
      const content = document.createDocumentFragment(); keyItems.clear();
      for (const item of data.items) {
        keyItems.set(item.id, item);
        const row = document.createElement("tr"); row.dataset.keyId = item.id;
        for (const text of [item.maskedKey, item.label || "—", item.enabled ? "启用" : "禁用", item.rpm || "不限", item.concurrency || "不限", item.active]) {
          const cell = document.createElement("td"); cell.textContent = String(text); row.append(cell);
        }
        const cell = document.createElement("td"); const button = document.createElement("button");
        button.type = "button"; button.dataset.editKey = item.id; button.textContent = "设置"; cell.append(button); row.append(cell); content.append(row);
      }
      keyRows.replaceChildren(content); keyStatus.textContent = "";
    } catch (error) { keyStatus.textContent = error.message || "无法读取 Key 设置"; }
  }
  document.querySelectorAll("[data-view]").forEach((button) => button.addEventListener("click", () => {
    const keys = button.dataset.view === "keys";
    document.querySelector("#requests-view").hidden = keys; document.querySelector("#keys-view").hidden = !keys;
    document.querySelectorAll("[data-view]").forEach((item) => item.setAttribute("aria-pressed", String(item === button)));
    if (keys) void loadKeys();
  }));
  keyRows.addEventListener("click", (event) => {
    const button = event.target.closest("[data-edit-key]");
    if (!button) return;
    const item = keyItems.get(button.dataset.editKey);
    for (const name of ["id", "maskedKey", "label", "enabled", "rpm", "concurrency"]) keyForm.elements.namedItem(name).value = String(item[name] ?? "");
    keyEditStatus.textContent = ""; keyModal.showModal();
  });
  keyForm.addEventListener("submit", async (event) => {
    event.preventDefault();
    const input = Object.fromEntries(new FormData(keyForm));
    const settings = {id: input.id, label: input.label, enabled: input.enabled === "true", rpm: Number(input.rpm), concurrency: Number(input.concurrency)};
    const button = keyForm.querySelector('button[type="submit"]'); button.disabled = true;
    try {
      const response = await request("/guard/keys", {method: "POST", headers: {"Content-Type": "application/json", "X-Guard-CSRF": keyToken}, body: JSON.stringify(settings)});
      if (!response.ok) throw new Error(await response.text());
      keyModal.close(); await loadKeys();
    } catch (error) { keyEditStatus.textContent = error.message || "保存失败，原设置继续生效"; }
    finally { button.disabled = false; }
  });
  updateControls(); schedule();
})();
