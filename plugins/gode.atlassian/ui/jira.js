(() => {
  "use strict";

  const $ = id => document.getElementById(id);

  let hostState = null;
  let vm = null;
  let pending = false;

  // Ephemeral UI state persisted across reloads via window.gode.setViewState.
  const ui = {
    sidebarOpen: true,
    detailsOpen: true,
    subtaskFilter: "all" // all | open | mine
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
    window.gode.setViewState?.({
      sidebarOpen: ui.sidebarOpen,
      detailsOpen: ui.detailsOpen,
      subtaskFilter: ui.subtaskFilter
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

  function statusBadgeClass(tone) {
    if (tone === "ok") return "badge-ok";
    if (tone === "accent") return "badge-accent";
    if (tone === "warn") return "badge-warn";
    if (tone === "error") return "badge-err";
    return "badge-neutral";
  }

  function statusDotClass(tone, done) {
    if (done || tone === "ok") return "dot-ok";
    if (tone === "accent") return "dot-accent";
    return "dot-todo";
  }

  function typeIcon(kind) {
    const map = {
      epic: ["E", "type-epic"],
      story: ["S", "type-story"],
      task: ["T", "type-task"],
      subtask: ["↳", "type-subtask"],
      bug: ["!", "type-bug"]
    };
    const [ch, cls] = map[kind] || ["T", "type-task"];
    return el("span", { class: "type-icon " + cls }, ch);
  }

  function renderBusy() {
    $("busyBadge").hidden = !isBusy();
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
    if (!vm || !vm.openTabs) return;
    for (const tab of vm.openTabs) {
      const active = tab.key === vm.activeKey;
      const btn = el(
        "div",
        {
          class: "doc-tab" + (active ? " active" : ""),
          role: "tab",
          title: tab.summary ? tab.key + " " + tab.summary : tab.key,
          onclick: () => {
            if (!active) sendOp({ op: "select_issue", key: tab.key });
          }
        },
        typeIcon(tab.typeKind),
        el("span", null, tab.key)
      );
      if (vm.openTabs.length > 1) {
        btn.append(
          el("button", {
            class: "tab-close",
            type: "button",
            title: "关闭标签",
            onclick: e => {
              e.stopPropagation();
              sendOp({ op: "close_tab", key: tab.key });
            }
          }, "×")
        );
      }
      bar.append(btn);
    }
  }

  function renderSidebar() {
    const sidebar = $("sidebar");
    sidebar.classList.toggle("hidden", !ui.sidebarOpen);
    $("btnToggleSidebar").classList.toggle("active", ui.sidebarOpen);

    // Sync filter options.
    const sel = $("filterSelect");
    const filters = vm.filters || [];
    if (sel.options.length !== filters.length) {
      sel.replaceChildren();
      for (const f of filters) {
        const opt = document.createElement("option");
        opt.value = f.id;
        opt.textContent = f.label;
        sel.append(opt);
      }
    }
    if (vm.filterId && sel.value !== vm.filterId) {
      sel.value = vm.filterId;
    }

    const search = $("searchInput");
    if (document.activeElement !== search && search.value !== (vm.query || "")) {
      search.value = vm.query || "";
    }

    const items = vm.sidebar || [];
    $("sbCount").textContent = "Jira (" + items.length + ")";

    const list = $("sbList");
    list.replaceChildren();
    if (!items.length) {
      list.append(el("div", { class: "subtasks-empty" }, "没有匹配的工单"));
      return;
    }

    const expandedMap = vm.expanded || {};
    const childrenMap = vm.childrenByKey || {};

    for (const iss of items) {
      const wrap = el("div", { class: "issue-card-wrap" });
      const active = iss.key === vm.activeKey;
      const expanded = !!expandedMap[iss.key];
      const loadedKids = childrenMap[iss.key];

      const topRow = el(
        "div",
        { class: "ic-top" },
        typeIcon(iss.typeKind),
        el("span", { class: "ic-key" }, iss.key),
        el("span", { class: "badge " + statusBadgeClass(iss.statusTone) }, iss.status)
      );

      const metaRow = el("div", { class: "ic-meta" });
      if (iss.priority) {
        metaRow.append(el("span", { class: iss.priorityTone ? "tone-" + iss.priorityTone : "" }, iss.priority));
      }
      if (iss.deadline) {
        metaRow.append(el("span", { class: iss.deadlineTone ? "tone-" + iss.deadlineTone : "" }, iss.deadline));
      }
      metaRow.append(el("span", { class: "spacer" }));

      if (iss.hasChildren || iss.subtaskTotal > 0) {
        const label = iss.subtaskTotal > 0 ? iss.subtaskDone + "/" + iss.subtaskTotal : "子工单";
        metaRow.append(
          el("button", {
            class: "subtask-pill" + (expanded ? " expanded" : ""),
            type: "button",
            title: expanded ? "收起子任务" : "展开子任务",
            onclick: e => {
              e.stopPropagation();
              sendOp({ op: "toggle_expand", key: iss.key });
            }
          }, (expanded ? "▾ " : "▸ ") + label)
        );
      } else if (iss.remaining) {
        metaRow.append(el("span", null, "余 " + iss.remaining));
      }

      const card = el(
        "div",
        {
          class: "issue-card" + (active ? " active" : ""),
          onclick: () => sendOp({ op: "select_issue", key: iss.key })
        },
        topRow,
        el("div", { class: "ic-title", title: iss.summary }, iss.summary),
        metaRow
      );
      wrap.append(card);

      if (expanded) {
        const tree = el("div", { class: "sb-children" });
        if (!loadedKids) {
          tree.append(el("div", { class: "sb-child-empty" }, "正在加载子任务…"));
        } else if (!loadedKids.length) {
          tree.append(el("div", { class: "sb-child-empty" }, "暂无子任务"));
        } else {
          for (const ch of loadedKids) {
            const chActive = ch.key === vm.activeKey;
            const subParts = [ch.status];
            if (ch.assignee) subParts.push(ch.assignee);
            if (ch.remaining && !ch.done) subParts.push("余 " + ch.remaining);
            tree.append(
              el(
                "div",
                {
                  class: "sb-child-row" + (chActive ? " active" : "") + (ch.done ? " done" : ""),
                  onclick: () => sendOp({ op: "select_issue", key: ch.key })
                },
                el("span", { class: "status-dot " + statusDotClass(ch.statusTone, ch.done) }),
                el(
                  "div",
                  { class: "sb-child-info" },
                  el("div", { class: "sb-child-title", title: ch.key + " " + ch.summary }, ch.key + " " + ch.summary),
                  el("div", { class: "sb-child-sub" }, subParts.join(" · "))
                )
              )
            );
          }
        }
        wrap.append(tree);
      }
      list.append(wrap);
    }
  }

  function renderDescriptionBlocks(markdownText) {
    const container = el("div", { class: "desc-body" });
    const lines = String(markdownText || "").replace(/\r\n/g, "\n").split("\n");
    let ul = null;
    let inCode = false;
    let codeLines = [];

    function flushList() {
      if (ul) {
        container.append(ul);
        ul = null;
      }
    }

    for (const raw of lines) {
      const trimmed = raw.trim();
      if (trimmed.startsWith("```")) {
        flushList();
        if (inCode) {
          container.append(el("pre", null, codeLines.join("\n")));
          codeLines = [];
          inCode = false;
        } else {
          inCode = true;
        }
        continue;
      }
      if (inCode) {
        codeLines.push(raw);
        continue;
      }
      if (!trimmed) {
        flushList();
        continue;
      }
      if (/^[-*+]\s+/.test(trimmed)) {
        if (!ul) ul = el("ul");
        ul.append(el("li", null, trimmed.replace(/^[-*+]\s+/, "")));
        continue;
      }
      flushList();
      if (/^#{1,4}\s+/.test(trimmed)) {
        container.append(el("strong", null, trimmed.replace(/^#{1,4}\s+/, "")));
      } else {
        container.append(el("p", null, raw));
      }
    }
    flushList();
    if (inCode && codeLines.length) {
      container.append(el("pre", null, codeLines.join("\n")));
    }
    return container;
  }

  function renderDocHeader(iss) {
    const header = $("docHeader");
    header.replaceChildren();

    const bc = el("div", { class: "breadcrumb-row" }, el("span", null, "Jira · " + iss.issueType));
    if (iss.parent) {
      bc.append(el("span", { class: "bc-sep" }, "›"));
      const pText = iss.parent.summary ? iss.parent.key + " " + iss.parent.summary : iss.parent.key;
      bc.append(
        el("button", {
          class: "bc-link",
          type: "button",
          title: "点击返回父任务：" + pText,
          onclick: () => sendOp({ op: "select_issue", key: iss.parent.key })
        }, typeIcon(iss.parent.typeKind || "story"), el("span", null, pText))
      );
    }
    bc.append(el("span", { class: "bc-sep" }, "›"), el("span", { class: "bc-current" }, iss.key));

    const titleRow = el(
      "div",
      { class: "doc-title-row" },
      el("div", { class: "doc-title" }, iss.summary),
      el("span", { class: "badge " + statusBadgeClass(iss.statusTone) }, iss.status)
    );

    const actions = el("div", { class: "doc-actions" });
    if (iss.transitions && iss.transitions.length) {
      actions.append(
        el("button", {
          class: "pill-btn primary",
          type: "button",
          onclick: () => openTransitionModal(iss)
        }, "变更状态")
      );
    }
    if (!iss.isSubtask) {
      actions.append(
        el("button", {
          class: "pill-btn accent-text",
          type: "button",
          onclick: () => openCreateModal(iss)
        }, "+ 新建" + (iss.isEpic ? "子工单" : "子任务"))
      );
    }
    actions.append(
      el("button", {
        class: "pill-btn",
        type: "button",
        onclick: () => openTimeModal(iss)
      }, "登记工时"),
      el("button", {
        class: "pill-btn",
        type: "button",
        onclick: () => openCommentModal(iss)
      }, "添加评论"),
      el("button", {
        class: "pill-btn",
        type: "button",
        onclick: () => sendOp({ op: "refresh" })
      }, "刷新")
    );

    header.append(bc, titleRow, actions);
  }

  function renderSubtasksCard(iss) {
    const kids = iss.children || [];
    const total = kids.length;
    const done = kids.filter(k => k.done).length;
    const pct = total ? Math.round((done * 100) / total) : 0;
    const heading = iss.childrenHeading || "子任务";

    const filtered = kids.filter(k => {
      if (ui.subtaskFilter === "open") return !k.done;
      if (ui.subtaskFilter === "mine") {
        if (!vm.me) return false;
        return (vm.me.accountId && k.assigneeId === vm.me.accountId) ||
          (vm.me.displayName && k.assignee === vm.me.displayName);
      }
      return true;
    });

    const chips = el("div", { class: "filter-chips" });
    for (const [id, label] of [["all", "全部"], ["open", "未完成"], ["mine", "指派给我"]]) {
      chips.append(
        el("button", {
          class: "f-chip" + (ui.subtaskFilter === id ? " active" : ""),
          type: "button",
          onclick: () => {
            ui.subtaskFilter = id;
            rememberUI();
            renderDocMain(iss);
          }
        }, label)
      );
    }

    const head = el(
      "div",
      { class: "subtasks-header" },
      el("div", { class: "subtasks-title" },
        el("span", null, heading),
        el("span", { class: "subtasks-count" }, "(" + done + "/" + total + " 已完成)")
      ),
      chips,
      el("span", { class: "spacer" }),
      el("button", {
        class: "pill-btn accent-text",
        type: "button",
        onclick: () => openCreateModal(iss)
      }, "+ 新建" + (iss.isEpic ? "子工单" : "子任务"))
    );

    const card = el("section", { class: "card-box" }, head);
    if (total > 0) {
      const fill = el("div", { class: "progress-fill" });
      fill.style.width = pct + "%";
      card.append(
        el("div", { class: "progress-wrap" },
          el("div", { class: "progress-track" }, fill),
          el("span", { class: "progress-pct" }, pct + "%")
        )
      );
    }

    const list = el("div", { class: "subtask-list" });
    if (!filtered.length) {
      list.append(
        el("div", { class: "subtasks-empty" }, total === 0 ? "当前工单暂无子任务，可点击右上角快速创建。" : "当前筛选条件下没有匹配的子任务。")
      );
    } else {
      for (const ch of filtered) {
        const meta = el("div", { class: "st-meta" });
        if (ch.remaining && !ch.done) meta.append(el("span", null, "余 " + ch.remaining));
        if (ch.deadline) meta.append(el("span", { class: ch.deadlineTone ? "tone-" + ch.deadlineTone : "" }, ch.deadline));
        if (ch.assignee) meta.append(el("span", { class: "st-assignee" }, ch.assignee));
        meta.append(el("span", { class: "badge " + statusBadgeClass(ch.statusTone) }, ch.status));

        list.append(
          el(
            "div",
            {
              class: "subtask-row" + (ch.done ? " done" : ""),
              onclick: () => sendOp({ op: "select_issue", key: ch.key })
            },
            el("span", { class: "status-dot " + statusDotClass(ch.statusTone, ch.done) }),
            typeIcon(ch.typeKind),
            el("span", { class: "st-key" }, ch.key),
            el("span", { class: "st-summary", title: ch.summary }, ch.summary),
            meta
          )
        );
      }
    }
    card.append(list);
    return card;
  }

  function renderDocMain(iss) {
    const main = $("docMain");
    main.replaceChildren();
    const inner = el("div", { class: "doc-inner" });

    // Description section
    const descSec = el("section", null, el("div", { class: "section-heading" }, "任务描述"));
    const timeSummary = "原始预估 " + (iss.estimate || "未设置") +
      " · 剩余预估 " + (iss.remaining || "未设置") +
      " · 已用工时 " + (iss.spent || "—");
    descSec.append(el("div", { class: "time-inline" }, timeSummary));
    descSec.append(renderDescriptionBlocks(iss.description));
    inner.append(descSec);

    // Subtasks / Child Issues section (shown for all non-subtasks or when children exist)
    if (!iss.isSubtask || (iss.children && iss.children.length > 0)) {
      inner.append(renderSubtasksCard(iss));
    }

    // Comments section
    const comments = iss.comments || [];
    if (comments.length) {
      const wrap = el("section", { class: "comments-wrap" }, el("div", { class: "section-heading" }, "评论 (" + comments.length + ")"));
      for (const cm of comments) {
        wrap.append(
          el("div", { class: "comment-card" },
            el("div", { class: "comment-meta" },
              el("span", { class: "comment-author" }, cm.author),
              el("span", { class: "comment-time" }, cm.createdAt || "")
            ),
            el("div", { class: "comment-body" }, cm.body)
          )
        );
      }
      inner.append(wrap);
    }

    main.append(inner);
  }

  function renderDetailsPane(iss) {
    const pane = $("detailsPane");
    pane.classList.toggle("hidden", !ui.detailsOpen);
    $("btnToggleDetails").classList.toggle("active", ui.detailsOpen);
    pane.replaceChildren();

    // 1. Metadata
    const metaSec = el("div", { class: "dp-sec" }, el("div", { class: "dp-title" }, "工单信息"));
    const rows = [
      ["状态", iss.status, iss.statusTone ? "tone-" + iss.statusTone : ""],
      ["优先级", iss.priority, iss.priorityTone ? "tone-" + iss.priorityTone : ""],
      ["经办人", iss.assignee, ""],
      ["报告人", iss.reporter, ""],
      ["迭代", iss.sprint, ""],
      ["开始日期", iss.startDate, ""],
      ["截止日期", iss.dueDate, ""],
      ["标签", iss.labels && iss.labels.length ? iss.labels.join(", ") : "", ""],
      ["更新", iss.updated, ""]
    ];
    for (const [k, v, cls] of rows) {
      if (!v) continue;
      metaSec.append(el("div", { class: "dp-kv" }, el("span", { class: "dp-k" }, k), el("span", { class: "dp-v " + cls }, v)));
    }
    pane.append(metaSec);

    // 2. Time Tracking
    const timeSec = el(
      "div",
      { class: "dp-sec" },
      el("div", { class: "dp-title" },
        el("span", null, "工时" + (iss.estimate ? " · " + iss.estimate : "")),
        el("button", { class: "dp-mini-btn", type: "button", onclick: () => openTimeModal(iss) }, "+ 登记")
      )
    );
    const tFill = el("div", { class: "progress-fill accent" });
    tFill.style.width = (iss.timeProgress || 0) + "%";
    timeSec.append(el("div", { class: "progress-track" }, tFill));
    timeSec.append(
      el("div", { class: "dp-kv" },
        el("span", { class: "dp-v tone-accent" }, "已登记 " + (iss.spent || "—")),
        el("span", { class: "dp-v", title: "剩余预估" }, "剩余 " + (iss.remaining || "—"))
      )
    );
    pane.append(timeSec);

    // 3. Hierarchy & Quick Switch (Parent + Children + Siblings)
    const kids = iss.children || [];
    const sibs = iss.siblings || [];
    if (iss.parent || kids.length || sibs.length) {
      const hSec = el("div", { class: "dp-sec" }, el("div", { class: "dp-title" }, "层级与关联"));
      if (iss.parent) {
        hSec.append(el("div", { class: "dp-sub-label" }, iss.parent.typeKind === "epic" ? "所属 Epic" : "父任务"));
        hSec.append(
          el("div", {
            class: "dp-link-item",
            onclick: () => sendOp({ op: "select_issue", key: iss.parent.key })
          },
            typeIcon(iss.parent.typeKind || "story"),
            el("div", { class: "dp-link-text" },
              el("div", { class: "dp-link-key" }, "↑ " + iss.parent.key),
              el("div", { class: "dp-link-title", title: iss.parent.summary || "" }, iss.parent.summary || iss.parent.key)
            )
          )
        );
      }
      if (kids.length) {
        const done = kids.filter(k => k.done).length;
        hSec.append(el("div", { class: "dp-sub-label" }, (iss.childrenHeading || "子任务") + " (" + done + "/" + kids.length + ")"));
        for (const ch of kids) {
          hSec.append(
            el("div", {
              class: "dp-link-item",
              onclick: () => sendOp({ op: "select_issue", key: ch.key })
            },
              el("span", { class: "status-dot " + statusDotClass(ch.statusTone, ch.done) }),
              el("div", { class: "dp-link-text" },
                el("div", { class: "dp-link-key" }, ch.key),
                el("div", { class: "dp-link-title", title: ch.summary }, ch.summary)
              )
            )
          );
        }
      }
      if (sibs.length) {
        const done = sibs.filter(s => s.done).length;
        hSec.append(el("div", { class: "dp-sub-label" }, "同级子任务 (" + done + "/" + sibs.length + ")"));
        for (const sib of sibs) {
          const isCur = sib.key === iss.key;
          hSec.append(
            el("div", {
              class: "dp-link-item" + (isCur ? " current" : ""),
              onclick: () => {
                if (!isCur) sendOp({ op: "select_issue", key: sib.key });
              }
            },
              el("span", { class: "status-dot " + statusDotClass(sib.statusTone, sib.done) }),
              el("div", { class: "dp-link-text" },
                el("div", { class: "dp-link-key" }, sib.key + (isCur ? " (当前)" : "")),
                el("div", { class: "dp-link-title", title: sib.summary }, sib.summary)
              )
            )
          );
        }
      }
      pane.append(hSec);
    }
  }

  function renderAll() {
    renderBusy();
    renderBanner();
    if (!vm) return;

    const unconf = $("unconfigured");
    const ws = $("workspace");
    if (!vm.configured) {
      unconf.hidden = false;
      ws.hidden = true;
      $("openTabs").replaceChildren();
      return;
    }
    unconf.hidden = true;
    ws.hidden = false;

    renderTabs();
    renderSidebar();

    const hasDetail = !!vm.activeIssue;
    $("emptyDetail").hidden = hasDetail;
    $("detailShell").hidden = !hasDetail;
    if (hasDetail) {
      renderDocHeader(vm.activeIssue);
      renderDocMain(vm.activeIssue);
      renderDetailsPane(vm.activeIssue);
    }
  }

  // --- Modals ---
  function closeAllModals() {
    $("createModal").hidden = true;
    $("transitionModal").hidden = true;
    $("commentModal").hidden = true;
    $("timeModal").hidden = true;
    window.gode.setDraft?.(false);
  }

  function openCreateModal(iss) {
    $("createModalTitle").textContent = iss.isEpic ? "新建子工单" : "新建子任务";
    $("createModalDesc").textContent = "在 " + iss.key + "（" + iss.summary + "）下创建";
    $("createSummary").value = "";
    $("createDesc").value = "";
    $("createAssignMe").checked = true;
    $("createModal").hidden = false;
    $("createSummary").focus();
  }

  function openTransitionModal(iss) {
    $("transitionModalTitle").textContent = iss.key + " · 变更状态";
    $("transitionModalDesc").textContent = "当前状态：" + iss.status;
    const list = $("transitionOptions");
    list.replaceChildren();
    for (const tr of iss.transitions || []) {
      list.append(
        el("button", {
          class: "transition-btn",
          type: "button",
          onclick: async () => {
            closeAllModals();
            await sendOp({ op: "transition", key: iss.key, transitionId: tr.id });
          }
        }, el("span", null, tr.name), el("span", { class: "badge " + statusBadgeClass(tr.statusTone) }, tr.toName || tr.name))
      );
    }
    $("transitionModal").hidden = false;
  }

  function openCommentModal(iss) {
    $("commentModalTitle").textContent = iss.key + " · 添加评论";
    $("commentModalDesc").textContent = iss.summary;
    $("commentBody").value = "";
    $("commentModal").hidden = false;
    $("commentBody").focus();
  }

  function openTimeModal(iss) {
    $("timeModalTitle").textContent = iss.key + " · 登记工时";
    $("timeModalDesc").textContent = "登记后 Jira 将自动扣减剩余预估。";
    $("timeSpentInput").value = iss.worklogDefault || "";
    $("timeCommentInput").value = "";
    $("timeModal").hidden = false;
    $("timeSpentInput").focus();
  }

  // --- Event Listeners ---
  $("btnToggleSidebar").addEventListener("click", () => {
    ui.sidebarOpen = !ui.sidebarOpen;
    rememberUI();
    renderAll();
  });
  $("btnToggleDetails").addEventListener("click", () => {
    ui.detailsOpen = !ui.detailsOpen;
    rememberUI();
    renderAll();
  });
  $("btnRefreshAll").addEventListener("click", () => sendOp({ op: "refresh" }));
  $("btnRetryConfig").addEventListener("click", () => sendOp({ op: "refresh" }));

  $("filterSelect").addEventListener("change", e => {
    window.gode.setDraft?.(false);
    sendOp({ op: "set_filter", filterId: e.target.value });
  });
  $("searchInput").addEventListener("keydown", e => {
    if (e.key === "Enter") {
      window.gode.setDraft?.(false);
      sendOp({ op: "search", query: e.target.value });
    }
  });

  $("btnCancelCreate").addEventListener("click", closeAllModals);
  $("btnSubmitCreate").addEventListener("click", async () => {
    const summary = $("createSummary").value.trim();
    if (!summary || !vm || !vm.activeIssue) return;
    const desc = $("createDesc").value.trim();
    const assignMe = $("createAssignMe").checked;
    closeAllModals();
    await sendOp({ op: "create_child", key: vm.activeIssue.key, summary, description: desc, assignMe });
  });

  $("btnCancelTransition").addEventListener("click", closeAllModals);
  $("btnCancelComment").addEventListener("click", closeAllModals);
  $("btnSubmitComment").addEventListener("click", async () => {
    const body = $("commentBody").value.trim();
    if (!body || !vm || !vm.activeIssue) return;
    closeAllModals();
    await sendOp({ op: "add_comment", key: vm.activeIssue.key, comment: body });
  });

  $("btnCancelTime").addEventListener("click", closeAllModals);
  $("btnSubmitTime").addEventListener("click", async () => {
    const spent = $("timeSpentInput").value.trim();
    if (!spent || !vm || !vm.activeIssue) return;
    const comment = $("timeCommentInput").value.trim();
    closeAllModals();
    await sendOp({ op: "log_time", key: vm.activeIssue.key, timeSpent: spent, comment });
  });

  for (const id of ["createModal", "transitionModal", "commentModal", "timeModal"]) {
    $(id).addEventListener("click", e => {
      if (e.target === $(id)) closeAllModals();
    });
  }
  document.addEventListener("keydown", e => {
    if (e.key === "Escape") closeAllModals();
  });

  // Subscribe to Gode WebView Bridge
  let restored = false;
  window.gode.subscribe(state => {
    hostState = state;
    pending = false;
    document.documentElement.classList.toggle("dark", !!state.dark);
    if (!restored && state.viewState && typeof state.viewState === "object") {
      restored = true;
      if (typeof state.viewState.sidebarOpen === "boolean") ui.sidebarOpen = state.viewState.sidebarOpen;
      if (typeof state.viewState.detailsOpen === "boolean") ui.detailsOpen = state.viewState.detailsOpen;
      if (["all", "open", "mine"].includes(state.viewState.subtaskFilter)) ui.subtaskFilter = state.viewState.subtaskFilter;
    }
    if (state.data && typeof state.data === "object") {
      vm = state.data;
    }
    renderAll();
  });
})();
