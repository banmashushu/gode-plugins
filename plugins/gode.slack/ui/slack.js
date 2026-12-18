(() => {
  "use strict";

  const $ = id => document.getElementById(id);

  let hostState = null;
  let vm = null;
  let pending = false;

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

  async function sendOp(payload) {
    if (!window.gode || isBusy()) return false;
    pending = true;
    renderBusy();
    try {
      const ok = await window.gode.postMessage(payload);
      if (!ok) {
        pending = false;
        renderBusy();
      }
      return ok;
    } catch {
      pending = false;
      renderBusy();
      return false;
    }
  }

  function channelPrefix(kind) {
    if (kind === "private") return "🔒 #";
    if (kind === "im" || kind === "mpim") return "@";
    return "#";
  }

  function initials(name) {
    const s = (name || "S").trim();
    return s ? s.slice(0, 1).toUpperCase() : "S";
  }

  function renderBusy() {
    $("busyBadge").hidden = !isBusy();
    $("btnSendMsg").disabled = isBusy();
    $("btnSendThread").disabled = isBusy();
  }

  function renderBanner() {
    const b = $("banner");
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
          onclick: () => sendOp({ op: "selectChannel", channelId: ch.id })
        },
        channelPrefix(ch.kind) + ch.name,
        el("span", {
          class: "tab-close",
          title: "关闭标签",
          onclick: ev => {
            ev.stopPropagation();
            sendOp({ op: "closeTab", channelId: ch.id });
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
        list.append(el(
          "button",
          {
            class: "sb-item",
            type: "button",
            onclick: () => sendOp({ op: "openHit", channelId: hit.channelId, threadTs: hit.threadTs || hit.ts })
          },
          el("div", { class: "sb-item-row" }, el("span", null, label), el("span", { class: "msg-time" }, hit.timeText || "")),
          el("div", { class: "sb-item-sub" }, hit.text || "")
        ));
      }
      return;
    }

    const activeId = vm.activeChannel ? vm.activeChannel.id : "";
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
      const item = el(
        "button",
        {
          class: "sb-item" + (ch.id === activeId ? " active" : ""),
          type: "button",
          onclick: () => sendOp({ op: "selectChannel", channelId: ch.id })
        },
        el(
          "div",
          { class: "sb-item-row" },
          el("span", null, channelPrefix(ch.kind) + ch.name),
          ch.pinned ? el("span", { class: "pin-tag" }, "★") : null
        ),
        el("div", { class: "sb-item-sub" }, ch.topic || ch.purpose || ch.id)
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
    list.replaceChildren();
    const msgs = vm.messages || [];
    if (!msgs.length) {
      list.append(el("div", { class: "empty-screen" }, el("p", null, "该频道暂无最近消息。")));
    } else {
      for (const m of msgs) {
        const isThread = vm.threadTs && (m.ts === vm.threadTs || m.threadTs === vm.threadTs);
        const footChildren = [];
        for (const r of m.reactions || []) {
          footChildren.push(el(
            "button",
            {
              class: "react-btn" + (r.mine ? " mine" : ""),
              type: "button",
              onclick: () => sendOp({ op: "addReaction", channelId: ch.id, timestamp: m.ts, emoji: r.name })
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
                sendOp({ op: "openThread", channelId: ch.id, threadTs: m.ts });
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
                sendOp({ op: "openThread", channelId: ch.id, threadTs: m.threadTs || m.ts });
              }
            }, "🧵 Thread"),
            el("button", {
              class: "mini-btn",
              type: "button",
              onclick: () => sendOp({ op: "addReaction", channelId: ch.id, timestamp: m.ts, emoji: "thumbsup" })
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

      if (vm.hasMoreMsgs) {
        list.append(el(
          "div",
          { class: "load-more-wrap" },
          el("button", { class: "pill-btn sm", type: "button", onclick: () => sendOp({ op: "loadMore" }) }, "加载更早消息")
        ));
      }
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
  $("btnRefreshAll").addEventListener("click", () => sendOp({ op: "refreshAll" }));
  $("btnRetryConfig").addEventListener("click", () => sendOp({ op: "refreshAll" }));
  $("btnRefreshChannel").addEventListener("click", () => sendOp({ op: "refreshChannel" }));
  $("btnPinChannel").addEventListener("click", () => {
    if (vm?.activeChannel) sendOp({ op: "togglePin", channelId: vm.activeChannel.id });
  });
  $("btnCloseThread").addEventListener("click", () => sendOp({ op: "closeThread" }));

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
    btn.addEventListener("click", () => sendOp({ op: "switchTab", tab: btn.dataset.tab }));
  });

  $("sbSearch").addEventListener("input", e => {
    ui.localFilter = e.target.value;
    if (vm && vm.tab !== "search") renderSidebar();
  });
  $("sbSearch").addEventListener("keydown", e => {
    if (e.key === "Enter" && vm && vm.tab === "search") {
      e.preventDefault();
      sendOp({ op: "search", query: e.target.value.trim() });
    }
  });

  function submitChannelMessage() {
    const input = $("composerInput");
    const text = input.value.trim();
    if (!text || !vm?.activeChannel) return;
    input.value = "";
    window.gode?.setDraft?.(false);
    sendOp({ op: "sendMessage", channelId: vm.activeChannel.id, text });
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
    sendOp({ op: "sendMessage", channelId: vm.activeChannel.id, threadTs: vm.threadTs, text });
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
      }
      renderAll();
    });
  }
})();
