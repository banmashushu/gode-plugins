(() => {
  "use strict";

  const $ = id => document.getElementById(id);

  let hostState = null;
  let vm = null;
  let pending = false;
  let pendingLabel = "";
  let pendingChannelId = "";
  let localNotice = "";
  let localNoticeTimer = null;

  const ui = {
    sidebarOpen: true,
    threadOpen: true,
    localFilter: ""
  };

  function el(tag, attrs, ...children) {
    const node = document.createElement(tag);
    if (attrs) {
      for (const [k, v] of Object.entries(attrs)) {
        if (v === undefined || v === null || v === false) continue;
        if (k === "class") node.className = String(v);
        else if (k === "title") node.title = String(v);
        else if (k === "type") node.type = String(v);
        else if (k === "disabled") node.disabled = !!v;
        else if (k === "onclick") node.addEventListener("click", v);
        else node.setAttribute(k, String(v));
      }
    }
    for (const ch of children) {
      if (ch === undefined || ch === null || ch === false) continue;
      node.append(typeof ch === "string" ? document.createTextNode(ch) : ch);
    }
    return node;
  }

  function rememberUI() {
    window.gode?.setViewState?.({
      sidebarOpen: ui.sidebarOpen,
      threadOpen: ui.threadOpen
    });
  }

  function isBusy() {
    return !hostState || hostState.busy || pending;
  }

  function flashLocalNotice(text) {
    localNotice = text;
    renderBanner();
    clearTimeout(localNoticeTimer);
    localNoticeTimer = setTimeout(() => {
      localNotice = "";
      renderBanner();
    }, 2000);
  }

  async function sendOp(payload, label) {
    if (!window.gode) return false;
    if (isBusy()) {
      flashLocalNotice((pendingLabel || "正在拉取数据") + "，请稍候…");
      return false;
    }
    pending = true;
    pendingLabel = label || "同步中…";
    if (payload.op === "selectChannel" || payload.op === "openHit") {
      pendingChannelId = payload.channelId || "";
    }
    renderBusy();
    renderSidebar();
    try {
      const ok = await window.gode.postMessage(payload);
      if (!ok) {
        pending = false;
        pendingLabel = "";
        pendingChannelId = "";
        renderBusy();
        renderSidebar();
      }
      return ok;
    } catch {
      pending = false;
      pendingLabel = "";
      pendingChannelId = "";
      renderBusy();
      renderSidebar();
      return false;
    }
  }

  function channelPrefix(kind) {
    if (kind === "private") return "🔒 #";
    if (kind === "mpim") return "👥 ";
    if (kind === "im") return "@";
    return "#";
  }

  function initials(name) {
    const s = (name || "S").trim();
    return s ? s.slice(0, 1).toUpperCase() : "S";
  }

  function renderBusy() {
    const busy = isBusy();
    const label = pendingLabel || "正在同步 Slack…";
    $("busyBadge").hidden = !busy;
    $("busyText").textContent = label;
    $("loadingBar").hidden = !busy;
    $("btnRefreshAll").classList.toggle("spinning", busy);
    $("btnSendMsg").disabled = busy;
    $("btnSendThread").disabled = busy;
    const overlay = $("loadingOverlay");
    const msgList = $("msgList");
    if (overlay && msgList) {
      overlay.hidden = !busy;
      $("loadingOverlayText").textContent = label;
      msgList.classList.toggle("is-loading", busy);
    }
  }

  function renderBanner() {
    const b = $("banner");
    if (localNotice) {
      b.className = "banner info";
      b.textContent = localNotice;
      b.hidden = false;
      return;
    }
    if (!vm) {
      b.hidden = true;
      return;
    }
    if (vm.error) {
      b.className = "banner error";
      b.textContent = vm.error;
      b.hidden = false;
      return;
    }
    if (vm.notice) {
      b.className = "banner " + (vm.noticeTone === "ok" ? "ok" : "info");
      b.textContent = vm.notice;
      b.hidden = false;
      return;
    }
    b.hidden = true;
  }

  function renderTabs() {
    const bar = $("openTabs");
    bar.replaceChildren();
    if (!vm || !vm.openTabs || !vm.openTabs.length) {
      bar.append(el("span", { class: "doc-tab active" }, "Slack 工作台"));
      return;
    }
    const activeId = vm.activeChannel ? vm.activeChannel.id : "";
    for (const ch of vm.openTabs) {
      const tab = el(
        "button",
        {
          class: "doc-tab" + (ch.id === activeId ? " active" : ""),
          type: "button",
          onclick: () => sendOp({ op: "selectChannel", channelId: ch.id }, `正在拉取 ${channelPrefix(ch.kind)}${ch.name}…`)
        },
        channelPrefix(ch.kind) + ch.name,
        el("span", {
          class: "tab-close",
          title: "关闭标签",
          onclick: ev => {
            ev.stopPropagation();
            sendOp({ op: "closeTab", channelId: ch.id }, "正在切换标签…");
          }
        }, "×")
      );
      bar.append(tab);
    }
  }

  function renderSidebar() {
    $("sidebar").classList.toggle("hidden", !ui.sidebarOpen);
    $("btnToggleSidebar").classList.toggle("active", ui.sidebarOpen);

    document.querySelectorAll(".sb-tab").forEach(btn => {
      btn.classList.toggle("active", vm && btn.dataset.tab === vm.tab);
    });

    const input = $("sbSearch");
    if (vm && vm.tab === "search") {
      input.placeholder = "输入关键词回车跨频道搜索…";
    } else if (vm && vm.tab === "dms") {
      input.placeholder = "筛选私信名称…";
    } else {
      input.placeholder = "筛选频道名称…";
    }

    const list = $("sbList");
    list.replaceChildren();
    if (!vm) return;

    if (vm.tab === "search") {
      const hits = vm.searchHits || [];
      if (!hits.length) {
        list.append(el("div", { class: "sb-item-sub", style: "padding:12px 8px;" }, vm.query ? "无匹配结果" : "在上方输入关键词并按回车搜索"));
        return;
      }
      for (const hit of hits) {
        const label = "#" + (hit.channelName || hit.channelId) + " · " + (hit.author || "Slack");
        const isLoadingHit = pending && pendingChannelId === hit.channelId;
        list.append(el(
          "button",
          {
            class: "sb-item" + (isLoadingHit ? " active" : ""),
            type: "button",
            onclick: () => sendOp({ op: "openHit", channelId: hit.channelId, threadTs: hit.threadTs || hit.ts }, `正在定位 #${hit.channelName || hit.channelId}…`)
          },
          el("div", { class: "sb-item-row" }, el("span", null, label), isLoadingHit ? el("span", { class: "spinner" }) : el("span", { class: "msg-time" }, hit.timeText || "")),
          el("div", { class: "sb-item-sub" }, hit.text || "")
        ));
      }
      return;
    }

    const activeId = pendingChannelId || (vm.activeChannel ? vm.activeChannel.id : "");
    const q = ui.localFilter.trim().toLowerCase();
    const channels = (vm.channels || []).filter(ch => {
      if (!q) return true;
      return (ch.name || "").toLowerCase().includes(q) || (ch.topic || "").toLowerCase().includes(q) || (ch.id || "").toLowerCase().includes(q);
    });

    if (!channels.length) {
      list.append(el("div", { class: "sb-item-sub", style: "padding:12px 8px;" }, "没有匹配的频道"));
      return;
    }

    for (const ch of channels) {
      const isLoadingCh = pending && pendingChannelId === ch.id;
      const item = el(
        "button",
        {
          class: "sb-item" + (ch.id === activeId ? " active" : ""),
          type: "button",
          onclick: () => sendOp({ op: "selectChannel", channelId: ch.id }, `正在拉取 ${channelPrefix(ch.kind)}${ch.name} 的消息…`)
        },
        el(
          "div",
          { class: "sb-item-row" },
          el("span", null, channelPrefix(ch.kind) + ch.name),
          isLoadingCh ? el("span", { class: "spinner" }) : (ch.pinned ? el("span", { class: "pin-tag" }, "★") : null)
        ),
        el("div", { class: "sb-item-sub" }, isLoadingCh ? "正在拉取最新消息…" : (ch.topic || ch.purpose || ch.id))
      );
      list.append(item);
    }
  }

  function renderMessages() {
    const empty = $("emptyChannel");
    const shell = $("channelShell");
    if (!vm || !vm.activeChannel) {
      empty.hidden = false;
      shell.hidden = true;
      return;
    }
    empty.hidden = true;
    shell.hidden = false;

    const ch = vm.activeChannel;
    $("chTitle").textContent = channelPrefix(ch.kind) + ch.name;
    $("chTopic").textContent = ch.topic || ch.purpose || ch.id;
    $("btnPinChannel").textContent = ch.pinned ? "★ 已置顶" : "☆ 置顶";
    $("latencyHint").textContent = vm.lastLatencyMs > 0
      ? `最近同步 ${vm.lastLatencyMs}ms · 缓存优先，减少中转消耗`
      : "提示：悬停任意消息可回复 Thread 或添加表情";

    const list = $("msgList");
    const prevChannel = list.dataset.channelId || "";
    const prevCount = Number(list.dataset.msgCount || "0");
    list.replaceChildren();
    const rawMsgs = vm.messages || [];
    // Display in chronological chat order (oldest top -> newest bottom).
    const msgs = [...rawMsgs].sort((a, b) => (a.ts || "").localeCompare(b.ts || ""));
    if (!msgs.length) {
      list.append(el("div", { class: "empty-screen" }, el("p", null, "该频道暂无最近消息。")));
    } else {
      if (vm.hasMoreMsgs) {
        list.append(el(
          "div",
          { class: "load-more-wrap" },
          el("button", { class: "pill-btn sm", type: "button", onclick: () => sendOp({ op: "loadMore" }, "正在加载更早消息…") }, "加载更早消息")
        ));
      }
      for (const m of msgs) {
        const isThread = vm.threadTs && (m.ts === vm.threadTs || m.threadTs === vm.threadTs);
        const footChildren = [];
        for (const r of m.reactions || []) {
          footChildren.push(el(
            "button",
            {
              class: "react-btn" + (r.mine ? " mine" : ""),
              type: "button",
              onclick: () => sendOp({ op: "addReaction", channelId: ch.id, timestamp: m.ts, emoji: r.name }, `正在添加 :${r.name}: 表情…`)
            },
            `:${r.name}: ${r.count}`
          ));
        }
        if (m.replyCount > 0 && m.ts) {
          footChildren.push(el(
            "button",
            {
              class: "thread-btn",
              type: "button",
              onclick: () => {
                ui.threadOpen = true;
                rememberUI();
                sendOp({ op: "openThread", channelId: ch.id, threadTs: m.ts }, "正在加载 Thread 回复…");
              }
            },
            `🧵 ${m.replyCount} 条回复`
          ));
        }

        const card = el(
          "article",
          { class: "msg-card" + (isThread ? " active-thread" : "") },
          el(
            "div",
            { class: "msg-hover" },
            el("button", {
              class: "mini-btn",
              type: "button",
              onclick: () => {
                ui.threadOpen = true;
                rememberUI();
                sendOp({ op: "openThread", channelId: ch.id, threadTs: m.threadTs || m.ts }, "正在加载 Thread 回复…");
              }
            }, "🧵 Thread"),
            el("button", {
              class: "mini-btn",
              type: "button",
              onclick: () => sendOp({ op: "addReaction", channelId: ch.id, timestamp: m.ts, emoji: "thumbsup" }, "正在添加 👍 表情…")
            }, "👍"),
            el("button", {
              class: "mini-btn",
              type: "button",
              onclick: () => copyToClipboard(`[${channelPrefix(ch.kind)}${ch.name}] ${m.author} (${m.timeText}):\n${m.text}`)
            }, "✨ 复制给 AI")
          ),
          el("div", { class: "avatar" }, initials(m.author)),
          el(
            "div",
            { class: "msg-body" },
            el("div", { class: "msg-head" }, el("span", { class: "msg-author" }, m.author || "Slack"), el("span", { class: "msg-time" }, m.timeText || m.ts || "")),
            el("div", { class: "msg-text" }, m.text || ""),
            footChildren.length ? el("div", { class: "msg-foot" }, ...footChildren) : null
          )
        );
        list.append(card);
      }
    }
    list.dataset.channelId = ch.id;
    list.dataset.msgCount = String(msgs.length);
    if (prevChannel !== ch.id || msgs.length > prevCount) {
      requestAnimationFrame(() => { list.scrollTop = list.scrollHeight; });
    }

    renderThread();
  }

  function renderThread() {
    const pane = $("threadPane");
    const show = ui.threadOpen && vm && vm.threadTs;
    pane.hidden = !show;
    $("btnToggleThread").classList.toggle("active", ui.threadOpen);
    if (!show) return;

    const msgs = vm.threadMessages || [];
    $("threadTitle").textContent = `Thread · ${Math.max(0, msgs.length - 1)} 条回复`;
    const list = $("threadList");
    list.replaceChildren();
    msgs.forEach((m, idx) => {
      list.append(el(
        "div",
        { class: "thread-item" + (idx === 0 ? " parent" : "") },
        el("div", { class: "msg-head" }, el("span", { class: "msg-author" }, m.author || "Slack"), el("span", { class: "msg-time" }, m.timeText || "")),
        el("div", { class: "msg-text" }, m.text || "")
      ));
    });
  }

  async function copyToClipboard(text) {
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      // Clipboard may be restricted in sandboxed WebView; still notify backend.
    }
    sendOp({ op: "prepareAI" });
  }

  function renderAll() {
    renderBusy();
    renderBanner();
    renderTabs();
    $("modeBadge").textContent = vm ? (vm.backendLabel || "") : "";
    const unconf = !vm || !vm.configured;
    $("unconfigured").hidden = !unconf;
    $("workspace").hidden = unconf;
    if (!unconf) {
      renderSidebar();
      renderMessages();
    }
  }

  // Wire controls
  $("btnToggleSidebar").addEventListener("click", () => {
    ui.sidebarOpen = !ui.sidebarOpen;
    rememberUI();
    renderSidebar();
  });
  $("btnToggleThread").addEventListener("click", () => {
    ui.threadOpen = !ui.threadOpen;
    rememberUI();
    renderThread();
  });
  $("btnRefreshAll").addEventListener("click", () => sendOp({ op: "refreshAll" }, "正在刷新全部 Slack 数据…"));
  $("btnRetryConfig").addEventListener("click", () => sendOp({ op: "refreshAll" }, "正在检查 Slack 连接…"));
  $("btnRefreshChannel").addEventListener("click", () => sendOp({ op: "refreshChannel" }, "正在刷新当前频道消息…"));
  $("btnPinChannel").addEventListener("click", () => {
    if (vm?.activeChannel) sendOp({ op: "togglePin", channelId: vm.activeChannel.id }, "正在更新置顶状态…");
  });
  $("btnCloseThread").addEventListener("click", () => sendOp({ op: "closeThread" }, "正在关闭 Thread…"));

  $("btnCopyContextAI").addEventListener("click", () => {
    if (!vm?.activeChannel) return;
    const ch = vm.activeChannel;
    const lines = (vm.messages || []).slice(0, 12).map(m => `- ${m.author} (${m.timeText}): ${m.text}`);
    copyToClipboard(`# Slack ${channelPrefix(ch.kind)}${ch.name}\n\n${lines.join("\n")}`);
  });
  $("btnCopyThreadAI").addEventListener("click", () => {
    if (!vm?.threadMessages?.length) return;
    const lines = vm.threadMessages.map(m => `- ${m.author} (${m.timeText}): ${m.text}`);
    copyToClipboard(`# Slack Thread (${vm.threadTs})\n\n${lines.join("\n")}`);
  });

  document.querySelectorAll(".sb-tab").forEach(btn => {
    btn.addEventListener("click", () => {
      const labelMap = { channels: "正在加载频道列表…", dms: "正在加载私信列表…", search: "切换到搜索…" };
      sendOp({ op: "switchTab", tab: btn.dataset.tab }, labelMap[btn.dataset.tab] || "正在切换…");
    });
  });

  $("sbSearch").addEventListener("input", e => {
    ui.localFilter = e.target.value;
    if (vm && vm.tab !== "search") renderSidebar();
  });
  $("sbSearch").addEventListener("keydown", e => {
    if (e.key === "Enter" && vm && vm.tab === "search") {
      e.preventDefault();
      const q = e.target.value.trim();
      sendOp({ op: "search", query: q }, `正在跨频道搜索 "${q}"…`);
    }
  });

  function submitChannelMessage() {
    const input = $("composerInput");
    const text = input.value.trim();
    if (!text || !vm?.activeChannel) return;
    input.value = "";
    window.gode?.setDraft?.(false);
    sendOp({ op: "sendMessage", channelId: vm.activeChannel.id, text }, "正在发送消息到 Slack…");
  }
  $("btnSendMsg").addEventListener("click", submitChannelMessage);
  $("composerInput").addEventListener("input", e => {
    window.gode?.setDraft?.(e.target.value.trim().length > 0);
  });
  $("composerInput").addEventListener("keydown", e => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      submitChannelMessage();
    }
  });

  function submitThreadReply() {
    const input = $("threadInput");
    const text = input.value.trim();
    if (!text || !vm?.activeChannel || !vm?.threadTs) return;
    input.value = "";
    window.gode?.setDraft?.(false);
    sendOp({ op: "sendMessage", channelId: vm.activeChannel.id, threadTs: vm.threadTs, text }, "正在回复 Thread…");
  }
  $("btnSendThread").addEventListener("click", submitThreadReply);
  $("threadInput").addEventListener("keydown", e => {
    if (e.key === "Enter") {
      e.preventDefault();
      submitThreadReply();
    }
  });

  if (window.gode?.subscribe) {
    window.gode.subscribe(state => {
      hostState = state;
      document.documentElement.classList.toggle("dark", !!state.dark);
      if (state.viewState && typeof state.viewState === "object") {
        if (typeof state.viewState.sidebarOpen === "boolean") ui.sidebarOpen = state.viewState.sidebarOpen;
        if (typeof state.viewState.threadOpen === "boolean") ui.threadOpen = state.viewState.threadOpen;
      }
      if (state.data) {
        vm = state.data;
        pending = false;
        pendingLabel = "";
        pendingChannelId = "";
      }
      renderAll();
    });
  }
})();
