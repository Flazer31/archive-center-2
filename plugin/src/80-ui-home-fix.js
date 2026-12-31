  // ---- UI v3 (2.0): the home, the quick fixes and what they share ----
  // a hold in everyday words (Go's pin and mute)
  const CALM_HOLD_DONE = { pin: "다음 답부터 늘 넣을게요.", mute: "다음 답부터 넣지 않을게요.", "": "다음 답부터 평소처럼 골라요." };
  const KIND_DOT = { event: "blu", fact: "", view: "warn" };
  // one line at the bottom for what was just done, with its way back; a newer
  // one takes its place. actions: [label, run] pairs; 닫기 is always there
  let toastNode = null, toastTimer = null;
  const toastClear = () => {
    if (toastTimer) clearTimeout(toastTimer);
    if (toastNode) toastNode.remove();
    toastTimer = toastNode = null;
  };
  function toast(text, actions, ms) {
    toastClear();
    const node = el("div", { class: "ac2-v3-toast", role: "status" }, el("span", {}, text),
      ...(actions || []).map(([label, run]) => el("button", { type: "button", on: { click: () => { toastClear(); run(); } } }, label)),
      el("button", { type: "button", on: { click: () => toastClear() } }, "닫기"));
    toastNode = node;
    document.body.append(node);
    toastTimer = setTimeout(() => { if (toastNode === node) toastClear(); }, ms || 9000);
  }
  // a popover under the button that opened it (a sheet from the bottom on a
  // narrow screen): one at a time, closed by a press outside, Escape, or the
  // same button again. fill(box) puts its content in. onClose(dismissed) runs
  // after it is closed, however that came about; dismissed: put away with
  // nothing chosen, so the focus may go back to what opened it.
  let popShown = null;
  const popClose = (dismissed) => {
    const p = popShown;
    popShown = null;
    if (!p) return;
    p.bg.remove();
    p.box.remove();
    if (p.anchor.hasAttribute("aria-haspopup")) p.anchor.setAttribute("aria-expanded", "false");
    if (p.onClose) p.onClose(dismissed === true);
  };
  function popOpen(anchor, label, fill, onClose) {
    const again = popShown && popShown.anchor === anchor;
    popClose();
    if (again) return null;
    const bg = el("div", { class: "ac2-sheet-bg", on: { click: () => popClose(true) } });
    const box = el("div", { class: "ac2-pop", role: "dialog", "aria-label": label, tabindex: "-1" });
    box.addEventListener("keydown", (e) => {
      if (e.key !== "Escape") return;
      e.stopPropagation();
      popClose(true);
      if (!onClose) { try { anchor.focus(); } catch (_) {} }
    });
    // under the button, kept inside the window (a narrow screen's sheet ignores both)
    try {
      const r = anchor.getBoundingClientRect(), wide = (typeof window !== "undefined" && window.innerWidth) || 360;
      const left = Math.round(Math.max(8, Math.min(r.left, wide - Math.min(360, wide - 16) - 8)));
      box.setAttribute("style", "left:" + left + "px;top:" + Math.round(r.bottom + 6) + "px");
    } catch (_) { /* placed by the style sheet alone */ }
    popShown = { bg, box, anchor, onClose };
    // only a button that says it opens a popover (not 설정 on the bottom bar)
    if (anchor.hasAttribute("aria-haspopup")) anchor.setAttribute("aria-expanded", "true");
    document.body.append(bg, box);
    fill(box);
    try { box.focus(); } catch (_) {}
    return box;
  }
  // a popover's first line: what it is (head.label, which may be written again) and its close button
  const popHead = (text) => {
    const label = el("span", {}, text);
    const head = el("div", { class: "ac2-pop-head" }, label,
      el("button", { type: "button", class: "ac2-v3-icon", "aria-label": "닫기", title: "닫기", on: { click: () => popClose(true) } }, iconSvg("close")));
    head.label = label;
    return head;
  };

  // One memory as a calm row: its text (two lines until opened), what it is
  // about, and under it the actions asked for (opts.acts: edit, pin, mute,
  // delete, aware). opts.quick puts one of them on the row itself, opts.home
  // adds 홈으로 to what a change says. A memory read from the parent chat is
  // read only. A secret's text is not put on the page while the veil is on,
  // until this row is asked to show it.
  const openFact = (m) => m.kind === "fact" && ["의무", "질문\u00b7위험", "공동 목표"].includes(m.mode || "") && !m.standing && !["fulfilled", "resolved", "cancelled", "missed", "impossible", "refused"].includes(m.status || "");
  function calmRow(chatId, m, opts) {
    opts = opts || {};
    const acts = opts.acts || ["edit", "pin", "mute", "delete"];
    const readOnly = !!(m.inherited || m.past);
    const secret = memorySecret(m);
    const item = el("div", { class: "ac2-v3-row", "data-memory-id": String(m.id) });
    const slot = el("div", { class: "ac2-v3-rowslot" });
    const note = msgBox();
    let open = false, shown = !(secret && graphMask), gone = false;
    const say = (text, ok) => { slot.replaceChildren(note.node); note.show(text, ok); };
    const homeAct = opts.home ? [["홈으로", () => screenGo && screenGo("home")]] : [];
    const detailPath = () => "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1";
    const write = async (path, req) => {
      try { return await oneWrite(() => bridge(path, { method: "POST", body: JSON.stringify(req) }), null, item); } catch (_) { return { ok: false, kind: "failed" }; }
    };
    // a row no longer on the page: the views shown now are read again
    // (opts.onChange: told what changed, for another row of the same memory)
    const settle = async () => {
      if (!item.isConnected) return refreshShown();
      draw();
      if (opts.onChange) opts.onChange(m, false);
      return undefined;
    };
    const goneNote = (text) => { gone = true; item.replaceChildren(el("div", { class: "ac2-help", style: "padding:10px 4px" }, text)); };
    const holdIt = async (hold, undo) => {
      if (writing) { if (item.isConnected) busyHere(slot); else toast(BUSY_TEXT); return; }
      const was = m.hold || "";
      if (!slot.querySelector(".ac2-editing")) slot.replaceChildren();
      const r = await write("/v2/memories/hold", { chat_id: chatId, id: m.id, hold });
      if (!r.ok) { if (item.isConnected) say(errText(r), false); return; }
      m.hold = hold;
      await settle();
      toast(undo ? "되돌렸어요." : CALM_HOLD_DONE[hold], undo ? [] : [["되돌리기", () => holdIt(was, true)], ...homeAct]);
    };
    const restore = async (text) => {
      if (writing) return toast(BUSY_TEXT);
      const r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, body: text });
      if (!r.ok) return toast("되돌리지 못했어요. " + errText(r));
      m.body = String(text).trim();
      await settle();
      return toast("되돌렸어요.");
    };
    const setStatus = async (status, undo) => {
      if (writing) return toast(BUSY_TEXT);
      const prev = m.status;
      const r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, patch: { status } });
      if (!r.ok) return say(errText(r), false);
      m.status = status;
      await settle();
      return toast(undo ? "되돌렸어요." : "끝난 일로 표시했어요. 다음 답부터 지난 일로 다뤄요.", undo ? [] : [["되돌리기", () => setStatus(prev || "active", true)], ...homeAct]);
    };
    const edit = () => {
      if (busyHere(slot)) return;
      const text = el("textarea", { class: "ac2-area ac2-wide ac2-v3-edit", rows: "3", "aria-label": "기억 내용" });
      text.value = m.body || "";
      // what the editor showed: only a change from it is sent, and the
      // unsaved-edit question compares with it (calmDirty)
      text.bodyWas = text.value;
      let sent = false, mine = false;
      const tell = msgBox();
      // the stored body, unless the user already typed
      if (m.turn_id) (async () => {
        const d = await bridge(detailPath(), { method: "GET" });
        const raw = d.ok && d.json ? d.json.memory : null;
        if (raw && typeof raw.body === "string" && !sent && text.value === text.bodyWas) text.value = text.bodyWas = m.body = raw.body;
      })().catch(recordPluginError);
      const save = async () => {
        if (writing) return tell.show(mine ? "앞의 저장이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
        tell.clear();
        if (text.value === text.bodyWas) return slot.replaceChildren(); // nothing changed
        const before = text.bodyWas, next = text.value;
        sent = mine = true;
        text.sending = next;
        let r;
        try { r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, body: next }); } finally { mine = false; text.sending = null; }
        if (!r.ok) return tell.show(errText(r), false);
        m.body = next.trim();
        text.bodyWas = next;
        slot.replaceChildren();
        await settle();
        return toast("고쳤어요. 다음 답부터 고친 내용을 넣어요.", [["되돌리기", () => restore(before)], ...homeAct]);
      };
      slot.replaceChildren(el("div", { class: "ac2-panel ac2-editing" }, el("div", { class: "ac2-help" }, "기억 내용"), text,
        el("div", { class: "ac2-help" }, "저장하면 다음 답부터 고친 내용이 들어가요. 다른 칸은 기억 화면에서 고칠 수 있어요."), tell.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? tell.show("저장이 끝난 뒤 닫을 수 있어요.", false) : slot.replaceChildren()) } }, "취소"))));
      try { text.focus(); } catch (_) {}
    };
    const remove = () => askHere(slot, "이 기억을 지울까요? 되돌릴 수 없어요. 다음 답부터 넣지 않고, 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 이 턴의 마지막 기억이면 그 턴은 다시 만들어요.", "지우기", async () => {
      const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id }) });
      if (!r.ok) return r;
      const remade = (r.json && r.json.remade) || [];
      if (!item.isConnected) await refreshShown();
      else {
        goneNote(remade.length ? remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요." : "지웠어요.");
        if (opts.onChange) opts.onChange(m, true);
      }
      return r;
    });
    // who knows it, per person (Go's awareness_edit), changed in place
    const aware = async () => {
      slot.replaceChildren(el("div", { class: "ac2-help" }, "읽는 중..."));
      const unavailable = "이 기억은 여기서 누가 아는지 정할 수 없어요. 기억 화면에서 열어 주세요.";
      if (m.past) return say(unavailable, false); // its turn is another chat's
      if (!m.turn_id) {
        const r = await bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&turn=" + (m.turn || 0) + "&limit=100", { method: "GET" });
        const match = r.ok && r.json && (r.json.memories || []).find((x) => x.id === m.id);
        m.turn_id = (match && match.turn_id) || (!m.past && m.turn > 0 ? m.turn : 0);
      }
      if (!m.turn_id) return say(unavailable, false);
      const d = await bridge(detailPath(), { method: "GET" });
      if (!item.isConnected) return undefined;
      if (!d.ok || !d.json || !d.json.awareness_edit) return say(d.ok ? unavailable : errText(d), false);
      return slot.replaceChildren(el("div", { class: "ac2-panel" },
        el("div", { class: "ac2-help" }, "‘모름(비밀)’이나 ‘숨김’으로 정한 사람 앞에서는 이 기억을 꺼내지 않아요."),
        awarenessSection(chatId, m, readOnly ? { ...d.json.awareness_edit, editable: false } : d.json.awareness_edit),
        el("div", { class: "ac2-acts" }, sbtn("닫기", () => slot.replaceChildren()))));
    };
    const toMemory = () => { if (!screenGo) return undefined; memoryJump = jumpTo(m, chatId); memoryKind = ""; memorySub = "list"; return screenGo("memories"); };
    const reveal = () => { shown = true; draw(); };
    const pinBtn = () => sbtn(m.hold === "pin" ? "늘 넣기 풀기" : "늘 넣기", () => holdIt(m.hold === "pin" ? "" : "pin"));
    const muteBtn = () => sbtn(m.hold === "mute" ? "다시 넣기" : "넣지 않기", () => holdIt(m.hold === "mute" ? "" : "mute"));
    const doneBtn = () => sbtn("끝남으로 표시", () => setStatus("fulfilled", false));
    const awareBtn = () => sbtn(opts.awareLabel || "누가 알아요?", aware);
    const draw = () => {
      if (gone) return;
      // while the text is veiled, who or what it is about stays off the page too
      const who = shown ? [m.owner ? m.owner + "의 생각" : "", m.about, m.slot].filter(Boolean).join(", ") : "";
      const meta = el("span", { class: "ac2-v3-rowmeta" }, ...nodes(
        el("span", {}, [m.past ? "앞 이야기 " + (m.turn ? m.turn + "턴" : "") : m.turn ? m.turn + "턴" : "", KIND_TEXT[m.kind] || m.kind || "", who].filter(Boolean).join(", ")),
        secret ? tag("비밀", "vio") : null,
        m.hold ? tag(m.hold === "pin" ? "늘 넣기" : "넣지 않기", m.hold === "pin" ? "acc" : "warn") : null,
        m.replaced ? tag("바뀐 값") : null,
        m.kind === "fact" && m.status === "fulfilled" ? tag("끝남") : null,
        m.past ? tag("앞 이야기") : readOnly ? tag("물려받음") : null));
      const tone = secret ? "berry" : KIND_DOT[m.kind] || "";
      const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": String(open), on: { click: () => { open = !open; draw(); } } },
        el("i", { class: "ac2-v3-rowdot", ...(tone ? { "data-tone": tone } : {}), "aria-hidden": "true" }),
        el("span", { class: "ac2-v3-rowmain" },
          shown ? el("span", { class: "ac2-v3-rowtext" }, m.body || "") : el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), "비밀 기억 (가려 둠)"),
          meta));
      let quick = null;
      if (!shown && (opts.quick === "edit" || !opts.quick)) quick = opts.quick ? sbtn("보기", reveal) : null;
      else if (opts.quick === "aware") quick = awareBtn();
      else if (readOnly) quick = null;
      else if (opts.quick === "edit") quick = sbtn("고치기", edit);
      else if (opts.quick === "pin") quick = pinBtn();
      else if (opts.quick === "mute") quick = muteBtn();
      else if (opts.quick === "done") quick = openFact(m) ? doneBtn() : muteBtn();
      const btns = [];
      if (!shown) btns.push(sbtn("보기", reveal));
      if (!readOnly && shown && acts.includes("edit")) btns.push(sbtn("고치기", edit));
      if (!readOnly && acts.includes("pin")) btns.push(pinBtn());
      if (!readOnly && acts.includes("mute")) btns.push(muteBtn());
      if (!readOnly && acts.includes("done") && openFact(m)) btns.push(doneBtn());
      if (acts.includes("aware")) btns.push(awareBtn());
      if (shown) btns.push(sbtn("기억에서 자세히", toMemory));
      if (!readOnly && acts.includes("delete")) btns.push(sbtn("지우기", remove, "ac2-danger"));
      item.replaceChildren(...nodes(el("div", { class: "ac2-v3-rowline" }, head, quick),
        open ? el("div", { class: "ac2-v3-rowopen" }, readOnly ? el("div", { class: "ac2-help" }, m.past ? "앞 이야기의 기억이라 여기서는 읽기만 해요." : "부모 채팅에서 물려받은 기억이라 여기서는 읽기만 해요.") : null, el("div", { class: "ac2-acts" }, ...btns)) : null,
        slot));
    };
    // shown for a moment as the one asked for (the ribbon's bookmark)
    item.flash = (scroll) => {
      item.classList.toggle("ac2-v3-flash", true);
      if (scroll) { try { item.scrollIntoView({ block: "center", behavior: "smooth" }); } catch (_) {} }
      setTimeout(() => item.classList.toggle("ac2-v3-flash", false), 1600);
    };
    // another row of the same memory changed it
    item.sync = (src, deleted) => {
      if (gone) return;
      if (deleted) return goneNote("지웠어요.");
      m.body = src.body;
      m.hold = src.hold;
      m.status = src.status;
      return draw();
    };
    draw();
    return item;
  }
  // whether a calm row's open editor under root holds a change not saved (a
  // save on its way holds nothing back for the exact text it sends)
  const calmDirty = (root) => typeof root.querySelectorAll === "function"
    && [...root.querySelectorAll("textarea.ac2-v3-edit")].some((t) => t.value !== (typeof t.sending === "string" ? t.sending : t.bodyWas));
  // rows in one list, those beyond the first n behind one button; all() shows them
  function calmRows(rows, n, cls) {
    const box = el("div", { class: "ac2-v3-rows" + (cls ? " " + cls : "") }, ...rows.slice(0, n));
    const rest = rows.slice(n);
    const more = rest.length ? sbtn("나머지 " + rest.length + "개 보기", () => box.all()) : null;
    box.all = () => { if (more && more.isConnected) { more.remove(); box.append(...rest); } };
    if (more) { more.setAttribute("style", "align-self:flex-start;margin-top:6px"); box.append(more); }
    for (const r of rows) r.listBox = box;
    return box;
  }

  // The bookmark ribbon: the chat from its first turn to now as one line, a
  // bookmark at each turn whose memory went into the last answer. marks:
  // [{ turn, n, secret, ids }]. Bookmarks closer than RIBBON_GAP are drawn as
  // one with +N (their turns in its title); onPick gets the marks of the one pressed.
  const RIBBON_GAP = 18;
  function ribbonStrip(marks, last, onPick) {
    const H = 74, Y = 46;
    const svg = svgEl("svg", { class: "ac2-v3-ribbon", role: "group", "aria-label": "이번 답에 넣은 기억이 만들어진 자리" });
    let width = 0;
    const draw = () => {
      const W = Math.max(280, width || 600);
      svg.setAttribute("viewBox", "0 0 " + W + " " + H);
      const x0 = 14, x1 = W - 76;
      const end = Math.max(Number(last) || 0, 1, ...marks.map((k) => k.turn));
      const at = (turn) => (end <= 1 ? x0 : x0 + (x1 - x0) * (Math.min(Math.max(turn, 1), end) - 1) / (end - 1));
      const groups = [];
      for (const k of [...marks].sort((a, b) => a.turn - b.turn)) {
        const x = at(k.turn), g = groups[groups.length - 1];
        if (g && x - g.x < RIBBON_GAP) g.marks.push(k); else groups.push({ x, marks: [k] });
      }
      const parts = [svgEl("line", { class: "rb-line", x1: String(x0), y1: String(Y), x2: String(W - 66), y2: String(Y) }),
        svgEl("circle", { class: "rb-end", cx: String(x0), cy: String(Y), r: "4" }),
        svgEl("text", { x: String(x0 - 6), y: String(Y + 20) }, "1턴")];
      let labelled = x0 + 16;
      for (const g of groups) {
        const x = Math.round(g.x), turns = g.marks.map((k) => k.turn), count = g.marks.reduce((n, k) => n + k.n, 0);
        const text = turns.map((t) => t + "턴").join(", ") + ", 기억 " + count + "개";
        const pick = () => onPick(g.marks);
        const mark = svgEl("g", { class: "rb-mark", tabindex: "0", role: "button", "aria-label": text, "data-secret": String(g.marks.some((k) => k.secret)),
          on: { click: pick, keydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); pick(); } } } },
          svgEl("title", {}, text),
          svgEl("rect", { x: String(x - 9), y: "0", width: "18", height: String(Y + 4), fill: "transparent" }),
          svgEl("line", { class: "rb-stem", x1: String(x), y1: "27", x2: String(x), y2: String(Y) }),
          svgEl("path", { class: "rb-flag", d: "M" + (x - 6) + " 10h12v22l-6-5-6 5z" }));
        if (turns.length > 1) {
          const label = "+" + (turns.length - 1), w = 10 + 6 * label.length;
          const bx = Math.min(x + 2, W - w - 2);
          mark.append(svgEl("g", { class: "rb-badge" }, svgEl("rect", { x: String(bx), y: "1", width: String(w), height: "14", rx: "7" }),
            svgEl("text", { x: String(bx + w / 2), y: "11.5", "text-anchor": "middle" }, label)));
        }
        parts.push(mark);
        if (x - labelled >= 46 && x <= x1 - 8) {
          parts.push(svgEl("text", { x: String(x), y: String(Y + 20), "text-anchor": "middle" }, turns[0] + "턴"));
          labelled = x;
        }
      }
      parts.push(svgEl("g", { class: "rb-now" }, svgEl("rect", { x: String(W - 66), y: String(Y - 12), width: "58", height: "24", rx: "12" }),
        svgEl("text", { x: String(W - 37), y: String(Y + 4), "text-anchor": "middle" }, "지금")),
        svgEl("text", { x: String(W - 37), y: String(Y + 24), "text-anchor": "middle" }, end > 1 || last ? end + "턴" : ""));
      svg.replaceChildren(...parts);
    };
    // drawn again whenever its width changes, so the gap is in real pixels
    const fit = () => {
      if (!svg.isConnected) return false;
      let w = 0;
      try { w = Math.round(svg.getBoundingClientRect().width || 0); } catch (_) { w = 0; }
      if (w && w !== width) { width = w; draw(); }
      return true;
    };
    if (typeof ResizeObserver === "function") {
      const seen = new ResizeObserver(() => { if (!fit() && width) seen.disconnect(); });
      seen.observe(svg);
    } else if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
      const onResize = () => { if (!fit() && width) window.removeEventListener("resize", onResize); };
      window.addEventListener("resize", onResize);
    }
    draw();
    setTimeout(fit, 0);
    return svg;
  }

  // the chat's newest stored turn (Go lists turns oldest first, a page at a
  // time): the count first, then the last one
  async function latestTurnRead(chatId) {
    const base = "/v2/chats/turns?chat_id=" + encodeURIComponent(chatId);
    const a = await bridge(base + "&offset=1000000000&limit=1", { method: "GET" });
    if (!a.ok) return { ok: false, res: a };
    const total = Number(a.json && a.json.total) || 0;
    if (!total) return { ok: true, total: 0, turn: null };
    const b = await bridge(base + "&offset=" + (total - 1) + "&limit=1", { method: "GET" });
    if (!b.ok) return { ok: false, res: b };
    const rows = (b.json && b.json.turns) || [];
    return { ok: true, total: Number(b.json && b.json.total) || total, turn: rows[rows.length - 1] || null };
  }
  function askTurnRemake(slot, chatId, t, done) {
    return askHere(slot, t.turn + "턴의 기억을 다시 만들까요? 평론가를 한 번 불러 비용이 들어요. 지금 기억은 새 결과로 바뀌어요.", "다시 기억하기", async () => {
      const r = await bridge("/v2/memories/turn/remake", { method: "POST", body: JSON.stringify({ chat_id: chatId, turn: t.turn, ...(t.turn_id ? { turn_id: t.turn_id } : {}) }) });
      if (r.ok) done();
      return r;
    }, true);
  }
  function turnAwarenessBox(chatId, current) {
    const note = msgBox(), slot = el("div");
    const rows = el("div", { class: "ac2-list" }, setHelp("읽는 중…"));
    const box = sb1("이번 턴 인지 변경 대조", "", rows, slot, note.node);
    const load = async () => {
      const r = await bridge("/v2/awareness/turn-diff?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      if (!current() || !box.isConnected) return;
      if (!r.ok) { rows.replaceChildren(sbtn("다시 시도", load)); return note.show(errText(r), false); }
      if (r.json.enabled !== true) { box.remove(); return; }
      note.clear();
      const { items, turn, turn_id } = r.json;
      rows.replaceChildren(...(items?.length ? items.map((item) => el("div", { class: "ac2-item" },
        el("b", {}, [item.person_name || item.person_ref, item.target_id].filter(Boolean).join(", ")),
        setHelp([awarenessState(item.before_state) + " → " + awarenessState(item.after_state), awarenessEvidence(item)].filter(Boolean).join(", "))))
        : [setHelp("이번 턴에 새로 알게 된 비밀이 없어요.")]));
      if (turn > 0 && turn_id > 0) rows.append(el("div", { class: "ac2-acts" }, sbtn(turn + "턴 다시 기억하기", () => askTurnRemake(slot, chatId, { turn, turn_id }, () => {
        note.show(turn + "턴을 다시 기억하고 있어요.", true);
        refreshChip();
      }))));
    };
    box.load = load;
    return box;
  }
  // 답이 이상했나요?: four ways an answer went wrong, each opening the
  // memories that fix it (fixTab). current: the one open now, on that screen
  let fixMode = "lost";
  const FIXES = [["lost", "잊어버렸어요", "넣지 않은 기억을 찾아 늘 넣어요", "lost", ""], ["wrong", "틀리게 알아요", "넣은 기억을 바로 고쳐요", "edit", ""],
    ["done", "끝난 일을 또 꺼내요", "지난 일은 넣지 않게 해요", "done", ""], ["secret", "비밀을 말해 버렸어요", "누가 몰라야 하는지 정해요", "lock", "berry"]];
  function fixGrid(current) {
    return el("div", { class: "ac2-v3-fixes", role: "group", "aria-label": "답이 이상했나요?" }, ...FIXES.map(([k, label, note, icon, tone]) =>
      el("button", { type: "button", class: "ac2-v3-fix", ...(tone ? { "data-tone": tone } : {}), ...(current ? { "aria-pressed": String(k === current) } : {}),
        on: { click: () => (screenGo && k !== current ? screenGo("fix", () => { fixMode = k; }) : undefined) } },
        iconSvg(icon), el("span", {}, label), el("small", {}, note))));
  }

  // 홈 (UI v3): what the chat in view was just given and what was just
  // remembered, read from Go (/v2/runtime, /v2/deliveries/latest, /v2/memories,
  // /v2/chats/turns). A part Go could not answer is left out or says so; the
  // rest is still drawn. It is read again when the chip's poll tells a change,
  // never while an editor or a confirmation is open here.
  async function homeTab(pane, current, readStory) {
    const home = el("div", { class: "ac2-v3-home" });
    pane.append(home);
    setDirtyCheck(pane, () => calmDirty(home));
    let rev = 0, shownKey = "", shownChat = "", legacyShown = false;
    const idle = () => !writing && !home.querySelector(".ac2-editing, .ac2-confirm");
    const keyOf = (res) => {
      if (!res || !res.ok) return res && res.status === 404 ? "missing" : "offline";
      const v = res.json.status, c = v.generation.chat, inj = v.injection, obs = observeFailureView(v.observation);
      return JSON.stringify([v.chip, inj ? [inj.at, inj.items] : null, [!!c.running, !!c.waiting, !!c.retry_waiting, c.given_up || 0],
        res.json.hud.failures.length, injectFailure ? injectFailure.at : null, obs ? obs.count : 0]);
    };
    const alertBox = (tone, text, detail, ...btns) => el("div", { class: "ac2-v3-alert", role: "status", ...(tone ? { "data-tone": tone } : {}) },
      el("div", { class: "ac2-main" }, text, detail ? el("small", {}, detail) : null), ...nodes(...btns));
    const num = (n) => (Number(n) || 0).toLocaleString("en-US");
    const fill = async () => {
      const mine = ++rev;
      const live = () => mine === rev && current() && home.isConnected;
      const again = () => fill().catch(recordPluginError);
      const endLoading = startLoading(pane, live);
      try {
        const view = await chatInView();
        if (!live()) return;
        const chatId = view.id;
        const res = runtimeView(await bridge(statusPath(chatId), { method: "GET" }));
        if (!live()) return;
        const legacy = res.ok ? null : await probeLegacyBackend(res, true);
        if (!live()) return;
        shownChat = chatId;
        shownKey = keyOf(res);
        legacyShown = !!legacy;
        if (legacy) {
          setChip("legacy", null);
          const panel = el("div", { class: "ac2-section" });
          const need = (n, name, note) => el("div", { class: "ac2-v3-step" }, el("span", { class: "ac2-v3-stepno" }, String(n)),
            el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, name), note ? el("div", { class: "ac2-help" }, note) : null));
          home.replaceChildren(el("section", { class: "ac2-v3-onb", "aria-label": "백엔드 업데이트" },
            el("h1", { class: "ac2-v3-headline" }, "백엔드를 " + PLUGIN_VERSION + "으로 올려 주세요"),
            el("div", { class: "ac2-help" }, "지금 백엔드는 " + legacy.version + ", 플러그인은 " + PLUGIN_VERSION + "이에요. 기존 기억과 설정은 그대로 남아 있어요."),
            need(1, "먼저 data 폴더를 다른 곳에 복사해 두세요", LEGACY_BACKUP_TEXT),
            need(2, "아래 업데이트 확인 → 지금 업데이트로 백엔드를 " + PLUGIN_VERSION + "으로 올려요"),
            need(3, "완료되면 백엔드를 한 번 끄고 시작 파일로 다시 켜 주세요", "이때 DB가 변환돼요. 다시 켠 뒤 다시 연결을 눌러 주세요."),
            panel,
            el("div", { class: "ac2-acts", style: "margin-top:10px" }, sbtn("다시 연결", again), sbtn("연결 설정 열기", () => screenGo && screenGo("system")))));
          await updateTab(panel, { legacy, inCard: true });
          return;
        }
        // the host's chip is the open chat's
        if (!res.ok) setChip("offline", null);
        else if (!chatId || view.isOpen) setChip(res.json.status.chip, res.json.memory);
        const alerts = [];
        const f = injectFailure;
        if (f) alerts.push(alertBox("bad", "마지막 기억 요청이 실패해 기억 없이 보냈어요.", [clock(f.at), errText(f)].filter(Boolean).join(", "),
          sbtn("연결 설정 열기", () => screenGo && screenGo("system"))));
        if (!res.ok) {
          home.replaceChildren(...alerts, el("section", { class: "ac2-v3-onb", "aria-label": "연결 상태" },
            el("h1", { class: "ac2-v3-headline" }, "백엔드에 연결할 수 없어요"),
            el("div", { class: "ac2-help" }, errText(res)),
            el("div", { class: "ac2-help" }, "백엔드가 켜져 있는지, 주소와 토큰이 맞는지 확인해 주세요. 그동안 대화는 기억 없이 이어져요."),
            el("div", { class: "ac2-acts", style: "margin-top:10px" }, sbtn("다시 연결", again, "ac2-primary"), sbtn("연결 설정 열기", () => screenGo && screenGo("system")))));
          return;
        }
        const v = res.json.status, g = v.generation, hud = res.json.hud;
        const obs = observeFailureView(v.observation);
        if (obs) alerts.push(alertBox("bad", "대화 원문 저장이 반복해서 실패하고 있어요 (" + obs.count + "회).",
          [obs.error ? "마지막 오류: " + obs.error : "", obs.packetTooLarge || obs.largeBatch ? PACKET_HINT : ""].filter(Boolean).join(" "),
          obs.queued > 0 ? sbtn("지금 다시 보내기", async () => { await resendObservations(); again(); }) : null));
        if (v.chip === "embedding_failed") alerts.push(alertBox("", "임베딩이 실패해서 지금은 최근 순서로만 기억을 고르고 있어요.", v.embedding.query_detail || v.embedding.index_detail || "",
          sbtn("모델 설정 열기", () => goModels())));
        if (v.chip === "given_up") alerts.push(alertBox("", "여러 번 시도했지만 기억을 만들지 못한 턴이 있어요.", "채팅 관리의 ‘지난 대화로 기억 만들기’에서 다시 만들 수 있어요.",
          sbtn("채팅 관리 열기", () => screenGo && screenGo("chats"))));
        else if (hud.failures.some((x) => x && x.retry)) alerts.push(alertBox("", "기억 만들기에 실패한 턴이 " + hud.failures.length + "개 있어요.", "자세한 기록의 ‘걸린 시간과 캐시 보기’에서 다시 시도할 수 있어요.",
          sbtn("자세한 기록 열기", () => screenGo && screenGo("record"))));
        // the first steps: while no model makes memories, or nothing was made yet
        const noCritic = v.chip === "no_critic";
        const critic = !noCritic && !!(g.critic && g.critic.provider);
        const embed = v.embedding.state || "";
        const step = (n, done, name, note, label, go, optional) => el("div", { class: "ac2-v3-step" },
          el("span", { class: "ac2-v3-stepno", "data-done": String(!!done) }, done ? iconSvg("check") : String(n)),
          el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, name), el("div", { class: "ac2-help" }, note)),
          optional && !done ? tag("선택") : null, sbtn(label, go, !done && !optional ? "ac2-primary" : ""));
        const onboard = () => el("section", { class: "ac2-v3-onb", "aria-label": "처음 시작하기" },
          el("h2", {}, noCritic ? "반가워요. 한 가지만 정하면 바로 쓸 수 있어요" : "반가워요. 이제 대화를 나누면 기억이 쌓여요"),
          el("div", { class: "ac2-help", style: "margin-bottom:6px" }, noCritic ? "대화를 읽고 기억을 만드는 모델만 정해 주세요. 나머지는 나중에 해도 돼요."
            : "말을 주고받으면 한 턴 뒤에 기억이 만들어져요. 이미 나눈 대화가 있으면 4번으로 한꺼번에 만들 수 있어요."),
          step(1, true, "백엔드 연결", "연결됐어요.", "연결 설정", () => screenGo && screenGo("system")),
          step(2, critic, "기억을 만드는 모델 정하기 (필수)", "대화를 읽고 기억을 만드는 모델이에요.", "모델 정하기", () => goModels()),
          step(3, !!embed && embed !== "off" && embed !== "failing", "임베딩 모델 정하기 (선택)", embed === "failing" ? "지금 실패하고 있어요. 없어도 최근 순서로 동작해요." : "없어도 최근 순서로 동작해요.", "모델 정하기", () => goModels(), true),
          step(4, false, "지난 대화로 기억 만들기 (선택)", "이미 나눈 대화가 있으면 기억으로 만들어요.", "채팅 관리", () => screenGo && screenGo("chats"), true));
        if (!chatId) {
          home.replaceChildren(...nodes(...alerts, noCritic ? onboard() : null, el("div", { class: "ac2-v3-empty" }, ERR_TEXT.chat_required)));
          return;
        }
        const enc = encodeURIComponent(chatId);
        const [dl, ml, lt] = await Promise.all([bridge("/v2/deliveries/latest?chat_id=" + enc, { method: "GET" }),
          bridge("/v2/memories?chat_id=" + enc + "&limit=60", { method: "GET" }), latestTurnRead(chatId)]);
        if (!live()) return;
        const delivery = dl.ok && dl.json && dl.json.delivery && !dl.json.delivery.none ? dl.json.delivery : null;
        const given = delivery ? (delivery.memories || []).filter(Boolean) : [];
        const bodyLines = delivery && Array.isArray(delivery.body_lines) ? delivery.body_lines : [];
        const mems = ml.ok && ml.json && Array.isArray(ml.json.memories) ? ml.json.memories.filter(Boolean) : [];
        const lastTurn = lt.ok ? lt.turn : null;
        const zero = !noCritic && ml.ok && ml.json && Number(ml.json.total) === 0 && !delivery;
        const count = delivery ? Number(delivery.items) || 0 : 0;
        // Go lists memories newest turn first
        const madeTurn = mems.length ? Number(mems[0].turn) || 0 : 0;
        const headline = el("h1", { class: "ac2-v3-headline" });
        if (count > 0) headline.append("이번 답에 기억 ", el("b", {}, count + "개"), "를 넣었어요");
        else if (madeTurn) headline.append(el("b", {}, madeTurn + "턴"), "까지 기억했어요");
        else headline.append("아직 넣은 기억이 없어요");
        const sub = el("div", { class: "ac2-v3-sub" }, [
          delivery ? [clock(delivery.at), delivery.block_chars != null ? "넣은 글 " + num(delivery.block_chars) + "자" : "", bodyLines.length ? "몸 상태 " + bodyLines.length + "줄 포함" : "",
            delivery.warning ? WARNING_TEXT[delivery.warning] || delivery.warning : ""].filter(Boolean).join(", ")
            : dl.ok ? "백엔드가 켜진 뒤 이 채팅에서 아직 기억을 넣지 않았어요. 다음 답을 받으면 여기에 보여요." : "이번 답의 기록을 읽지 못했어요. " + errText(dl),
          g.chat.running || g.chat.waiting ? "지금 기억을 만드는 중이에요." : g.chat.retry_waiting ? "기억 만들기를 다시 시도하려고 기다리는 중이에요." : ""].filter(Boolean).join(" "));
        const bubble = lastTurn && lastTurn.user ? el("button", { type: "button", class: "ac2-v3-bubble", title: "대화 원문 열기",
          on: { click: () => screenGo && screenGo("memories", () => { memViewV3 = "raw"; }) } },
          el("small", {}, "방금 보낸 말, " + lastTurn.turn + "턴"), el("span", {}, String(lastTurn.user).slice(0, 400))) : null;
        // the ribbon: the turns of what went in; a bookmark finds its rows below
        const byTurn = new Map();
        for (const m of given) {
          const turn = Number(m.turn) || 0;
          if (!turn || m.past) continue;
          const k = byTurn.get(turn) || { turn, n: 0, secret: false, ids: [] };
          k.n++;
          k.ids.push(m.id);
          if (memorySecret(m)) k.secret = true;
          byTurn.set(turn, k);
        }
        const rowById = new Map();
        const onPick = (marks) => {
          let first = true;
          for (const k of marks) for (const id of k.ids) {
            const row = rowById.get(id);
            if (!row) continue;
            if (row.listBox) row.listBox.all();
            row.flash(first);
            first = false;
          }
        };
        const strip = el("div", { class: "ac2-v3-strip" },
          ribbonStrip([...byTurn.values()], lastTurn ? Number(lastTurn.turn) || 0 : madeTurn, onPick),
          el("div", { class: "ac2-v3-striprow" },
            el("span", { class: "ac2-help" }, byTurn.size ? "책갈피는 이번 답에 넣은 기억이 만들어진 턴이에요. 누르면 아래에서 찾아 줘요." : given.some((m) => m.past) ? "앞 이야기의 기억은 현재 채팅 책갈피에 표시하지 않아요." : "이번 답에 넣은 기억이 없어 책갈피가 없어요."),
            el("button", { type: "button", class: "ac2-v3-back", on: { click: () => screenGo && screenGo("record") } }, "자세한 기록 >")));
        // 방금 기억한 것: the newest turn that has memories
        // a memory may be shown on both sides: a change in one row is shown in the other
        const twins = new Map();
        const row = (m, extra, marked) => {
          const r = calmRow(chatId, m, { acts: ["edit", "pin", "mute", "delete"], ...extra,
            onChange: (src, deleted) => { for (const t of twins.get(m.id) || []) if (t !== r) t.sync(src, deleted); } });
          twins.set(m.id, [...(twins.get(m.id) || []), r]);
          if (marked) rowById.set(m.id, r);
          return r;
        };
        const fresh = madeTurn ? mems.filter((m) => Number(m.turn) === madeTurn) : [];
        let waitNote = "";
        if (lastTurn && Number(lastTurn.turn) > madeTurn && !lastTurn.off) {
          waitNote = lastTurn.state === "failed" ? lastTurn.turn + "턴은 기억을 만들지 못했어요. 채팅 관리에서 다시 만들 수 있어요."
            : lastTurn.state === "made" ? "" : lastTurn.turn + "턴은 다음 말을 보내면 기억으로 만들어요";
        }
        const left = el("div", { class: "ac2-v3-col" },
          el("h2", { class: "ac2-v3-h" }, "방금 기억한 것", madeTurn ? el("small", {}, madeTurn + "턴, " + fresh.length + "개") : null),
          fresh.length ? calmRows(fresh.map((m) => row(m)), 8)
            : el("div", { class: "ac2-v3-empty" }, ml.ok ? "아직 만든 기억이 없어요. 대화를 나누면 한 턴 뒤에 생겨요." : "기억을 읽지 못했어요. " + errText(ml)),
          waitNote ? el("div", { class: "ac2-help" }, waitNote) : null,
          el("div", { class: "ac2-row" }, sbtn("기억 모두 보기", () => screenGo && screenGo("memories", () => { memorySub = "list"; memoryKind = ""; memKindV3 = ""; memViewV3 = "stream"; }))));
        // 이번 답에 넣은 장면: events along a rail, then people and things,
        // what is kept from someone, and the body lines
        const scenes = given.filter((m) => !memorySecret(m) && m.kind === "event").sort((a, b) => (Number(a.turn) || 0) - (Number(b.turn) || 0));
        const things = given.filter((m) => !memorySecret(m) && m.kind !== "event");
        const secrets = given.filter(memorySecret);
        const part = (title, n, extra, ...kids) => el("div", { class: "ac2-v3-part" }, el("h3", { class: "ac2-v3-h" }, title, el("small", {}, n + "개"), extra || null), ...nodes(...kids));
        const right = el("div", { class: "ac2-v3-col" },
          el("h2", { class: "ac2-v3-h" }, "이번 답에 넣은 장면", delivery ? el("small", {}, scenes.length + "개") : null),
          scenes.length ? calmRows(scenes.map((m) => row(m, null, true)), 6, "ac2-v3-tl")
            : el("div", { class: "ac2-v3-empty" }, !delivery ? "아직 이번 답에 넣은 기억이 없어요. 다음 답을 받으면 여기에 보여요."
              : delivery.read_error ? "기억 내용을 읽지 못했어요. 자세한 기록의 ‘보낸 글’에서 원문을 볼 수 있어요." : "이번 답에 넣은 장면은 없어요."),
          things.length ? part("인물과 사물", things.length, null, calmRows(things.map((m) => row(m, null, true)), 5)) : null,
          secrets.length ? part("비밀", secrets.length, sbtn(graphMask ? "비밀 보이기" : "비밀 가리기", () => screenGo && screenGo("home", () => { graphMask = !graphMask; })),
            el("div", { class: "ac2-help" }, graphMask ? "가려 두었어요. 하나씩 눌러서 볼 수 있어요." : "지금은 비밀도 그대로 보여요."),
            calmRows(secrets.map((m) => row(m, { acts: ["edit", "pin", "mute", "aware", "delete"] }, true)), 5)) : null,
          bodyLines.length ? part("몸 상태", bodyLines.length, null,
            el("div", { class: "ac2-list" }, ...bodyLines.map((b) => veiledRow(bodyLineSecret(b), "숨기는 몸 상태", () => givenBodyRow(b))))) : null);
        const first = noCritic || zero;
        home.replaceChildren(...nodes(
          el("div", { class: "ac2-v3-hero" }, ...nodes(...alerts, first ? onboard() : null,
            ...(first && !delivery && !mems.length ? [] : [headline, sub, bubble, strip]))),
          first && !delivery && !mems.length ? null : el("div", { class: "ac2-v3-paper" },
            el("div", { class: "ac2-v3-col" }, el("div", { class: "ac2-v3-fixhead" }, el("h2", { class: "ac2-v3-h" }, "답이 이상했나요?"), el("span", { class: "ac2-help" }, "눌러서 바로 고쳐요.")), fixGrid("")),
            el("div", { class: "ac2-v3-cols" }, left, right))));
        if (readStory) {
          const snap = await readStory();
          if (live() && snap.ok && snap.json?.awareness_views_enabled === true) {
            const diff = turnAwarenessBox(chatId, live);
            home.append(diff);
            diff.load().catch(recordPluginError);
          }
        }
      } finally {
        endLoading();
      }
    };
    await fill();
    if (!current()) return;
    dashboardRuntime = async (chat, reply, legacy) => {
      if (!home.isConnected || !settingsShown || !current() || chat !== shownChat) return;
      // the upgrade card stays (with what its updater says) while the backend
      // is off for its restart; it goes once /v2/runtime answers, or once
      // /version said that the backend without its database is a 2.x now
      const switchedTo2xNoDb = legacyShown && isNoDatabase(reply) && !legacy && !!legacySeen && !!legacySeen.modern;
      if (legacyShown && !reply.ok && !switchedTo2xNoDb) return;
      if ((!switchedTo2xNoDb && keyOf(runtimeView(reply)) === shownKey) || !idle()) return;
      await fill();
    };
    liveView(home, () => (idle() ? fill() : undefined));
  }

  // a search over the chat's memories for a quick fix: o.row is each row's
  // calmRow options, o.skip leaves rows out, o.turns looks in the stored
  // turns when no memory holds the words
  function fixSearch(chatId, o) {
    const find = el("input", { type: "search", placeholder: o.placeholder, "aria-label": o.placeholder });
    const list = el("div", { class: "ac2-v3-rows" });
    const note = el("div", { class: "ac2-help", role: "status" });
    const turnsBox = el("div");
    let offset = 0, reads = 0, timer = null; // only the latest read draws
    const load = async (reset) => {
      const mine = ++reads;
      more.disabled = true;
      try {
        if (reset) offset = 0;
        const q = find.value.trim();
        const r = await bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&q=" + encodeURIComponent(q) + "&offset=" + offset + "&limit=" + MEM_PAGE, { method: "GET" });
        if (mine !== reads) return;
        if (reset) { list.replaceChildren(); turnsBox.replaceChildren(); }
        if (!r.ok) { note.textContent = errText(r); more.hidden = true; return; }
        const rows = Array.isArray(r.json.memories) ? r.json.memories.filter(Boolean) : [];
        const total = Number(r.json.total) || 0;
        offset += rows.length;
        list.append(...rows.filter((m) => !(o.skip && o.skip(m))).map((m) => calmRow(chatId, m, o.row)));
        more.hidden = !rows.length || offset >= total;
        note.textContent = !total ? (q ? "그 말이 들어간 기억은 없어요." : "이 채팅에는 아직 기억이 없어요.")
          : !list.children.length && more.hidden ? "여기에 보일 기억이 없어요. 찾은 기억은 모두 이번 답에 들어갔어요."
          : (q ? "기억 " + total + "개를 찾았어요." : "최근에 만든 기억부터 보여 줘요.") + (o.skip ? " 이번 답에 들어간 기억은 빼고 보여 줘요." : "");
        if (q && !total && o.turns) turnsBox.replaceChildren(turnFind(chatId, q));
      } finally { if (mine === reads) more.disabled = false; }
    };
    const more = sbtn("더 보기", () => load(false).catch(recordPluginError));
    more.hidden = true;
    find.addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(() => load(true).catch(recordPluginError), 300); });
    load(true).catch(recordPluginError);
    return el("div", { class: "ac2-section" }, find, note, list, el("div", { class: "ac2-row" }, more), turnsBox);
  }
  // the stored turns that hold the words, newest first (at most TURN_FIND_PAGES
  // pages of 100 turns, 20 turns shown); one can be made into memories again
  const TURN_FIND_PAGES = 5;
  const queryTokens = (q) => q.trim().toLowerCase().split(/\s+/).filter(Boolean);
  function turnSearchHit(t, tokens) {
    const texts = [String(t.user || ""), String(t.reply || "")];
    const lower = texts.map((s) => s.toLowerCase());
    const joined = lower.join("\n");
    if (!tokens.every((tok) => (/^\d+턴$/.test(tok) && Number(t.turn) === parseInt(tok, 10)) || joined.includes(tok))) return null;
    const needle = tokens.find((tok) => !/^\d+턴$/.test(tok) && lower.some((s) => s.includes(tok))) || "";
    const which = needle ? lower.findIndex((s) => s.includes(needle)) : (texts[0] ? 0 : 1);
    return { texts, which, needle };
  }
  function turnFind(chatId, q) {
    const list = el("div", { class: "ac2-list" });
    const note = el("div", { class: "ac2-help", role: "status" }, "대화 원문에서 찾고 있어요...");
    const box = el("div", { class: "ac2-section", style: "margin-top:10px" }, el("h3", { class: "ac2-v3-h" }, "대화 원문에서 찾기"), note, list);
    (async () => {
      const base = "/v2/chats/turns?chat_id=" + encodeURIComponent(chatId), tokens = queryTokens(q);
      const head = await bridge(base + "&offset=1000000000&limit=1", { method: "GET" });
      if (!head.ok) { note.textContent = errText(head); return; }
      const total = Number(head.json && head.json.total) || 0;
      let end = total, pages = 0, found = 0;
      while (end > 0 && pages < TURN_FIND_PAGES && found < 20) {
        const start = Math.max(0, end - 100);
        const r = await bridge(base + "&offset=" + start + "&limit=" + (end - start), { method: "GET" });
        if (!r.ok) { note.textContent = errText(r); return; }
        if (!box.isConnected) return;
        for (const t of ((r.json && r.json.turns) || []).slice().reverse()) {
          const hit = turnSearchHit(t, tokens);
          if (!hit || found >= 20) continue;
          const { texts, which, needle } = hit;
          found++;
          const text = texts[which], at = text.toLowerCase().indexOf(needle), from = Math.max(0, at - 40), to = at + needle.length + 90;
          const slot = el("div"), said = msgBox();
          const [stateText, tone] = TURN_STATE[t.state] || [t.state, ""];
          const remake = () => askTurnRemake(slot, chatId, t, () => {
            said.show(t.turn + "턴을 다시 기억하고 있어요. 끝나면 다음 답부터 쓸 수 있어요.", true);
            refreshChip();
          });
          list.append(el("div", { class: "ac2-item" },
            el("div", { class: "ac2-top", style: "align-items:center" }, el("span", { class: "ac2-num ac2-label" }, t.turn + "턴"),
              el("div", { class: "ac2-main ac2-meta" }, (which ? "응답" : "사용자") + ", 기억 " + (t.memories ?? 0) + "개"), tag(stateText, tone)),
            el("div", { class: "ac2-text" }, (from > 0 ? "…" : "") + text.slice(from, to) + (text.length > to ? "…" : "")),
            t.inherited || t.off ? el("div", { class: "ac2-help" }, t.off ? "사용 안 함(OOC)으로 꺼진 턴이라 기억을 만들지 않아요." : "부모 채팅의 턴이라 여기서는 다시 만들 수 없어요.")
              : el("div", { class: "ac2-acts" }, sbtn("이 턴 다시 기억하기", remake)),
            slot, said.node));
        }
        end = start;
        pages++;
      }
      const whole = end <= 0;
      note.textContent = found ? "그 말이 나온 턴이에요" + (found >= 20 ? " (최근 것부터 20개)." : whole ? "." : " (최근 " + (TURN_FIND_PAGES * 100) + "턴 안에서).") + " 그 턴을 다시 기억하게 하면 빠진 내용을 다시 만들어요."
        : whole ? "대화 원문에서도 찾지 못했어요." : "최근 " + (TURN_FIND_PAGES * 100) + "턴 안에서는 찾지 못했어요.";
    })().catch(recordPluginError);
    return box;
  }
  // 답이 이상했나요? (opened from the home): the way the answer went wrong on
  // top, under it the memories that fix it, each changed in place
  async function fixTab(pane, current) {
    const mode = FIXES.some(([k]) => k === fixMode) ? fixMode : "lost";
    const paper = el("div", { class: "ac2-v3-paper" });
    pane.append(el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "답이 이상했나요?"), el("div", { class: "ac2-help" }, "무엇이 이상했는지 고르면 고칠 기억을 바로 보여 줘요."))),
      fixGrid(mode), paper);
    setDirtyCheck(pane, () => calmDirty(paper));
    const chatId = (await chatInView()).id;
    if (!current()) return;
    if (!chatId) { paper.append(el("div", { class: "ac2-v3-empty" }, ERR_TEXT.chat_required)); return; }
    const dl = await bridge("/v2/deliveries/latest?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
    if (!current()) return;
    const delivery = dl.ok && dl.json && dl.json.delivery && !dl.json.delivery.none ? dl.json.delivery : null;
    const given = delivery ? (delivery.memories || []).filter(Boolean) : [];
    const givenIds = new Set(given.map((m) => m.id));
    const col = (title, note, ...kids) => el("div", { class: "ac2-v3-col" }, el("h2", { class: "ac2-v3-h" }, title), el("div", { class: "ac2-help" }, note), ...nodes(...kids));
    const rowsOf = (list, row) => (list.length ? calmRows(list.map((m) => calmRow(chatId, m, { home: true, ...row })), 12)
      : el("div", { class: "ac2-v3-empty" }, !dl.ok ? "이번 답의 기록을 읽지 못했어요. " + errText(dl)
        : delivery && delivery.read_error ? "기억 내용을 읽지 못했어요." : "이번 답에 넣은 기억이 없어요. 기억 화면에서 찾아 고칠 수 있어요."));
    const toMemories = el("div", { class: "ac2-row" }, sbtn("기억 화면에서 찾기", () => screenGo && screenGo("memories", () => { memorySub = "list"; memoryKind = ""; memKindV3 = ""; memViewV3 = "stream"; })));
    if (mode === "lost") {
      paper.append(col("잊어버린 기억 찾기", "이번 답에 넣지 않은 기억에서 찾아 ‘늘 넣기’를 누르면 다음 답부터 늘 넣어요. 기억에 없으면 대화 원문에서 찾아 그 턴을 다시 기억하게 할 수 있어요.",
        fixSearch(chatId, { placeholder: "잊어버린 내용을 적어 보세요", skip: (m) => givenIds.has(m.id), turns: true, row: { home: true, quick: "pin", acts: ["pin", "edit", "delete"] } })));
    } else if (mode === "wrong") {
      paper.append(col("이번 답에 넣은 기억", "틀린 것을 골라 바로 고쳐요. 고친 내용은 다음 답부터 들어가요.",
        rowsOf(given, { quick: "edit", acts: ["edit", "mute", "delete"] }), toMemories));
    } else if (mode === "done") {
      paper.append(col("이번 답에 넣은 기억", "약속, 계획, 할 일은 ‘끝남으로 표시’를 누르고, 그 밖의 기억은 ‘넣지 않기’를 누르면 다음 답부터 꺼내지 않아요.",
        rowsOf([...given].sort((a, b) => Number(openFact(b)) - Number(openFact(a)) || (Number(a.turn) || 0) - (Number(b.turn) || 0)), { quick: "done", acts: ["done", "mute", "edit", "delete"] }), toMemories));
    } else {
      paper.append(col("이번 답에 넣은 기억, 비밀부터", "‘몰라야 해요’를 눌러 누가 몰라야 하는지 정하면, 그 사람 앞에서는 꺼내지 않아요. 비밀은 가려 두었고 하나씩 볼 수 있어요.",
        rowsOf([...given].sort((a, b) => (memorySecret(a) ? 0 : 1) - (memorySecret(b) ? 0 : 1)), { quick: "aware", awareLabel: "몰라야 해요", acts: ["aware", "mute", "edit", "delete"] }), toMemories));
    }
  }

