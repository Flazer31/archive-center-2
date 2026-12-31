  // ---- UI v3 (2.0) slice 2: 기억 (rows that open in place, one search) and 인물 ----
  const KIND_V3 = { event: "사건", fact: "사실", view: "속마음" };
  // 비밀 is not one of Go's kinds: the rows read are narrowed here by what Go says of each.
  // 늘 넣기 and 넣지 않기 are the memories held so (m.hold): Go narrows them (hold=) and
  // counts them (holds); a 2.2 backend tells no holds, so its rows are narrowed here too
  const HOLD_V3 = { pin: "늘 넣기", mute: "넣지 않기" };
  const MEM_KINDS_V3 = [["", "전체"], ["event", "사건"], ["fact", "사실"], ["view", "속마음"], ["secret", "비밀"], ["pin", HOLD_V3.pin], ["mute", HOLD_V3.mute]];
  const MEM_NAMES_TOP = 8;
  // the 기억 screen's choices, kept while the settings stay loaded: the kind,
  // the name ({ chat, id, name }), the order (Go lists the newest turn first;
  // "asc" reads its pages from the end) and whether the stored turns are shown
  let memKindV3 = "", memWhoV3 = null, memSortV3 = "desc", memViewV3 = "stream";
  // the words searched for, shared by the top bar's boxes and the 기억 screen's
  let v3Query = "";
  const v3Finds = new Set();
  // the 기억 screen shown now: { alive(), run() } reads again with v3Query
  let v3FindSink = null;
  const v3SetQuery = (q, from) => {
    v3Query = q;
    for (const i of v3Finds) if (i !== from && i.value !== q) i.value = q;
  };
  // moving on inside a screen (another filter, another person): asks first
  // while the screen holds unsaved edits (openSettings puts its leave here)
  let screenLeave = (go) => go();
  // opens one memory in 기억, its row opened in place
  const openMemoryJump = (m, chatId) => { if (!screenGo) return undefined; memoryJump = jumpTo(m, chatId); return screenGo("memories"); };
  // [label, screen, the part of 설정, a heading to scroll to, words it is found by, the hold 기억 is narrowed to]
  const SETTING_FINDS = [
    [HOLD_V3.pin, "memories", "", "", "늘넣기 고정 pin", "pin"],
    [HOLD_V3.mute, "memories", "", "", "넣지않기 억제 빼 둠 mute", "mute"],
    ["자주 바꾸는 것", "settings", "often", "", "자주 바꾸는 것 빠른 설정 quick"],
    ["AI 모델 / 프리셋", "settings", "models", "", "ai 모델 프리셋 평론가 임베딩 연결 api 키 provider preset model"],
    ["기억 고르기 / 판정", "settings", "pick", "", "기억 고르기 판정 전처리 선별 decision"],
    ["답 도와주기 / 서사 가이드", "settings", "help", "", "답 도와주기 서사 가이드 출판사 입력 개선 입력 다듬기 narrative"],
    ["분량과 자리 / 예산 / 캐시", "settings", "amount", "", "분량 자리 예산 글자 위치 캐시 ttl 비밀 몫 전달 budget cache"],
    ["화면 / 밝기 / 채팅 화면 표시", "settings", "view", "", "화면 밝기 테마 다크 라이트 어둡게 밝게 채팅 화면 표시 hud theme"],
    ["연결 / 토큰", "settings", "link", "", "연결 토큰 백엔드 주소 url token"],
    ["관리 / 업데이트 / 초기화", "settings", "care", "", "관리 업데이트 초기화 진단 보고서 벡터 정비 db reset update"],
  ];
  // a heading that holds the words, scrolled into view once its screen has drawn it
  const scrollToText = (text, tries) => {
    const hit = [...document.querySelectorAll(".ac2-label,.ac2-h2,.ac2-cardhead h2")].find((e) => (e.textContent || "").includes(text));
    if (hit) { try { hit.scrollIntoView({ block: "center" }); } catch (_) {} return; }
    if (tries > 0) setTimeout(() => scrollToText(text, tries - 1), 300);
  };
  const settingJump = async (screen, sub, anchor, hold) => {
    if (!screenGo) return;
    const went = screenGo(screen, () => {
      if (sub) { settingsSection = settingsSectionMob = sub; settingsAsked = true; }
      // the words searched for named the filter: they are let go, so every memory held so is listed
      if (hold) { memorySub = "list"; memKindV3 = hold; memWhoV3 = null; memViewV3 = "stream"; v3SetQuery("", null); }
    });
    if (!went) return; // unsaved edits: the leave question is asked first
    await went;
    if (anchor && settingsTab === screen) scrollToText(anchor, 8);
  };
  // a name's mark: a person's first letter in a circle, a place or a thing as an icon in a rounded square
  const entKind = (type) => nodeCategory({ type: String(type || "").trim().toLowerCase() });
  const entAvatar = (n, large) => {
    const k = entKind(n.type);
    return el("span", { class: "ac2-v3-ava" + (large ? " ac2-v3-ava-l" : ""), ...(k === "person" ? {} : { "data-k": k }), "aria-hidden": "true" },
      k === "person" ? Array.from(String(n.name || "").trim())[0] || "?" : iconSvg(k === "place" ? "home" : "layers"));
  };
  // Which kinds of name a list shows: three boxes to tick, all on at first,
  // each with how many names of its kind there are. 목록 and 이름 정리 each
  // hold their own. count(rows) sets the numbers; onChange draws the list.
  const NAME_KINDS_V3 = [["person", "인물"], ["place", "장소"], ["other", "물건"]];
  function nameKindBar(onChange) {
    const on = { person: true, place: true, other: true }, counts = {};
    const draw = () => {
      for (const [k, label, b] of boxes) {
        b.setAttribute("aria-pressed", String(on[k]));
        b.replaceChildren(...nodes(on[k] ? iconSvg("check") : null, label + " ", el("b", {}, String(counts[k] || 0))));
      }
    };
    const boxes = NAME_KINDS_V3.map(([k, label]) => [k, label, el("button", { type: "button", class: "ac2-v3-chip", on: { click: () => { on[k] = !on[k]; draw(); onChange(); } } })]);
    const node = el("div", { class: "ac2-v3-chips ac2-v3-kinds", role: "group", "aria-label": "보여 줄 종류" }, ...boxes.map(([, , b]) => b));
    node.hidden = true; // until there is a name
    draw();
    return { node, shows: (n) => on[entKind(n.type)], none: () => !NAME_KINDS_V3.some(([k]) => on[k]),
      count: (rows) => { for (const [k] of NAME_KINDS_V3) counts[k] = rows.filter((n) => entKind(n.type) === k).length; draw(); } };
  }
  const NO_KIND_TEXT = "보여 줄 종류를 하나 이상 골라 주세요.";
  // whether an editor open under root (memRowV3's, or a calm row's) holds a change not saved
  const memDirty = (root) => typeof root.querySelectorAll === "function"
    && (calmDirty(root) || [...root.querySelectorAll(".ac2-editing")].some((e) => typeof e.editDirty === "function" && e.editDirty()));
  // one page of Go's newest-first rows turned to oldest turn first, each turn's rows in Go's order
  const turnAsc = (rows) => {
    const out = [];
    let run = [];
    for (const r of rows.slice().reverse()) {
      if (run.length && run[0].turn !== r.turn) { out.push(...run.reverse()); run = []; }
      run.push(r);
    }
    return out.concat(run.reverse());
  };

  // One memory as a row of the 기억 stream: a quiet label (kind, who or what),
  // its text and small tags. Pressed, it opens in place: what can be done with
  // it (nothing for a memory read from the parent chat, which says so), the
  // editor, the words it came from (evidenceBox, read when first opened), who
  // knows it (awarenessSection) and what was stored with it. A secret's text,
  // names, source and awareness stay off the page while the veil is on, until
  // this row is asked to show them.
  // o: { open, secret, turn (the turn in the label), picking(), picked, onPick(id, on), onGone(m, remade), onHold(m, was) }
  function memRowV3(chatId, m, o) {
    o = o || {};
    const readOnly = !!m.inherited;
    const secret = memorySecret(m) || !!o.secret;
    const item = el("div", { class: "ac2-v3-row ac2-v3-mem", "data-memory-id": String(m.id) });
    const slot = el("div", { class: "ac2-v3-rowslot" });
    const note = msgBox();
    let open = !!o.open, shown = !(secret && graphMask), gone = false;
    // read from Go once the row is open and shown, kept while the row lives
    let evidence = null, awareHome = null, spoilerMasked = false;
    const say = (text, ok) => { slot.replaceChildren(note.node); note.show(text, ok); };
    const detailPath = () => "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1";
    const write = async (path, req) => {
      try { return await oneWrite(() => bridge(path, { method: "POST", body: JSON.stringify(req) }), null, item); } catch (_) { return { ok: false, kind: "failed" }; }
    };
    // a row no longer on the page: the views shown now are read again
    const settle = async () => { if (!item.isConnected) return refreshShown(); draw(); return undefined; };
    const goneNote = (text) => { gone = true; item.setAttribute("data-open", "false"); item.replaceChildren(el("div", { class: "ac2-help", style: "padding:10px 4px" }, text)); };
    const editing = () => !!slot.querySelector(".ac2-editing");
    const holdIt = async (hold, undo) => {
      if (writing) { if (item.isConnected) busyHere(slot); else toast(BUSY_TEXT); return; }
      const was = m.hold || "";
      if (!editing()) slot.replaceChildren();
      const r = await write("/v2/memories/hold", { chat_id: chatId, id: m.id, hold });
      if (!r.ok) { if (item.isConnected && !editing()) say(errText(r), false); else toast(errText(r)); return; }
      m.hold = hold;
      const here = item.isConnected;
      await settle();
      if (here && o.onHold) await o.onHold(m, was);
      toast(undo ? "되돌렸어요." : CALM_HOLD_DONE[hold], undo ? [] : [["되돌리기", () => holdIt(was, true)]]);
    };
    const restore = async (text) => {
      if (writing) return toast(BUSY_TEXT);
      const r = await write("/v2/memories/edit", { chat_id: chatId, id: m.id, body: text });
      if (!r.ok) return toast("되돌리지 못했어요. " + errText(r));
      m.body = String(text).trim();
      await settle();
      return toast("되돌렸어요.");
    };
    // the editor: the body, and the record's other fields by ID (read when it
    // opens). Only what the user changed from what it showed is sent, so a
    // row drawn before another save ended cannot write old values back.
    const edit = () => {
      if (busyHere(slot)) return;
      const text = el("textarea", { class: "ac2-area ac2-wide", rows: "3", "aria-label": "기억 내용" });
      text.value = m.body || "";
      let bodyWas = text.value, sent = false, mine = false, sentBody = null, sentFields = null;
      const tell = msgBox();
      const more = el("div", { class: "ac2-field" });
      const fields = []; // [key, input, the value shown, a name field's id -> name]
      if (m.turn_id) (async () => {
        const namesRead = bridge("/v2/names?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
        const d = await bridge(detailPath(), { method: "GET" });
        // the stored body, unless the user already typed or this editor already saved
        if (d.ok && d.json && d.json.memory && !sent) {
          const stored = d.json.memory;
          if (text.value === bodyWas && typeof stored.body === "string") text.value = bodyWas = m.body = stored.body;
        }
        const ns = await namesRead;
        if (!d.ok || !d.json || !ns.ok || !ns.json) { more.replaceChildren(el("div", { class: "ac2-help" }, "다른 칸은 읽지 못해 내용만 고칠 수 있어요.")); return; }
        const raw = d.json.memory || {}, names = (ns.json.names || []).filter((n) => !n.inherited || raw.about === n.id || raw.owner === n.id);
        const nameField = (key, label) => {
          const labels = Object.fromEntries(names.map((n) => [n.id, n.name]));
          if (raw[key] && !labels[raw[key]]) labels[raw[key]] = (d.json.labels && d.json.labels[raw[key]]) || raw[key];
          const s = el("select", { "aria-label": label }, el("option", { value: "" }, "없음"), ...Object.entries(labels).map(([id, name]) => el("option", { value: id }, name)));
          s.value = raw[key] || "";
          fields.push([key, s, raw[key] || "", labels]);
          return el("label", { class: "ac2-help" }, label, s);
        };
        const textField = (key, label) => {
          const i = el("input", { "aria-label": label });
          i.value = raw[key] || "";
          fields.push([key, i, raw[key] || ""]);
          return el("label", { class: "ac2-help" }, label, i);
        };
        const rows = raw.kind === "fact" ? [nameField("about", "누구/무엇에 대한"), textField("mode", "종류"), textField("slot", "항목"), textField("terms", "조건"), textField("status", "상태"), textField("scope", "적용 범위")]
          : raw.kind === "view" ? [nameField("owner", "누구의 생각"), nameField("about", "누구/무엇에 대한"), textField("aspect", "생각의 갈래")]
          : raw.kind === "event" ? [textField("time", "때"), textField("setting", "상황"), textField("outcome", "결과")] : [];
        more.replaceChildren(...(rows.length ? [el("div", { class: "ac2-label" }, "다른 칸"), ...rows, el("div", { class: "ac2-help" }, "비우면 그 칸을 지워요. 비밀 표시, 근거/연결, 효과는 여기서 고치지 않아요.")] : []));
      })().catch(recordPluginError);
      const save = async () => {
        if (writing) return tell.show(mine ? "앞의 저장이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
        tell.clear();
        const req = { chat_id: chatId, id: m.id };
        const before = bodyWas;
        if (text.value !== bodyWas) req.body = text.value;
        const changed = fields.filter(([, input, was]) => input.value !== was).map((f) => [f, f[1].value]);
        if (changed.length) req.patch = Object.fromEntries(changed.map(([f, value]) => [f[0], value]));
        if (req.body === undefined && !req.patch) return slot.replaceChildren(); // nothing changed
        sent = mine = true;
        // the leave question holds nothing back for the exact values on their way
        sentBody = text.value;
        sentFields = fields.map((f) => f[1].value);
        let r;
        try { r = await write("/v2/memories/edit", req); } finally { mine = false; sentBody = sentFields = null; }
        if (!r.ok) return tell.show(errText(r), false);
        if (req.body !== undefined) { m.body = req.body.trim(); bodyWas = req.body; }
        // a name field shows its name, as the list does
        for (const [f, value] of changed) {
          const [key, , , labels] = f;
          m[key] = labels ? (value ? labels[value] || value : "") : value;
          f[2] = value; // a later save in this editor compares with what was saved
        }
        if (panel.editDirty()) return tell.show("저장했어요. 그 뒤에 고친 내용은 아직 저장하지 않았어요.", true); // typed while it was sent
        slot.replaceChildren();
        await settle();
        return toast("고쳤어요. 다음 답부터 고친 내용을 넣어요.", req.body !== undefined && !req.patch ? [["되돌리기", () => restore(before)]] : []);
      };
      const panel = el("div", { class: "ac2-panel ac2-editing" },
        el("div", { class: "ac2-help" }, "기억 내용"), text, more,
        el("div", { class: "ac2-help" }, "저장하면 다음 답부터 고친 내용이 들어가요. 효과 값과 비밀 정보, 원래 근거는 그대로예요. 이 채팅에서 갈라진 분기 채팅도 이 기억을 함께 읽어요."),
        tell.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? tell.show("저장이 끝난 뒤 닫을 수 있어요.", false) : slot.replaceChildren()) } }, "취소")));
      panel.editDirty = () => text.value !== (sentBody !== null ? sentBody : bodyWas)
        || fields.some((f, i) => f[1].value !== (sentFields && i < sentFields.length ? sentFields[i] : f[2]));
      slot.replaceChildren(panel);
      try { text.focus(); } catch (_) {}
    };
    const remove = () => {
      if (editing()) return toast("고치던 내용을 저장하거나 취소한 뒤에 지울 수 있어요.");
      return askHere(slot, "이 기억을 지울까요? 되돌릴 수 없어요. 다음 답부터 넣지 않고, 효과와 비밀 정보도 함께 지워져요. 이 채팅에서 갈라진 분기 채팅에서도 사라지고, 이 턴의 마지막 기억이면 그 턴은 다시 만들어요.", "지우기", async () => {
        const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id }) });
        if (!r.ok) return r;
        const remade = (r.json && r.json.remade) || [];
        if (!item.isConnected) await refreshShown();
        else {
          goneNote(remade.length ? remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요." : "지웠어요.");
          if (o.onGone) await o.onGone(m, remade);
        }
        return r;
      });
    };
    const reveal = () => { shown = true; draw(); };
    const draw = () => {
      if (gone) return;
      // while the text is veiled, who or what it is about stays off the page too
      const who = shown && !spoilerMasked ? [m.owner ? m.owner + "의 생각" : "", m.about, m.slot].filter(Boolean).join(", ") : "";
      const label = [o.turn && m.turn ? m.turn + "턴" : "", KIND_V3[m.kind] || KIND_TEXT[m.kind] || m.kind || "", who].filter(Boolean).join(", ");
      const tags = nodes(secret ? tag("비밀", "vio") : null, m.hold === "pin" ? tag("고정", "acc") : null, m.hold === "mute" ? tag("빼 둠", "warn") : null,
        readOnly ? tag("이어받음") : null, m.replaced ? tag("바뀐 값") : null);
      const tone = secret ? "berry" : KIND_DOT[m.kind] || "";
      const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": String(open), on: { click: () => {
        open = !open;
        if (!open && evidence?.spoilerMasked) { evidence = null; awareHome = null; }
        draw();
      } } },
        el("i", { class: "ac2-v3-rowdot", ...(tone ? { "data-tone": tone } : {}), "aria-hidden": "true" }),
        el("span", { class: "ac2-v3-rowmain" },
          el("span", { class: "ac2-v3-memlabel" }, label),
          shown && !spoilerMasked ? el("span", { class: "ac2-v3-rowtext" }, m.body || "")
            : el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), spoilerMasked ? "배역 스포일러 (가려 둠)" : "비밀 기억 (가려 둠)"),
          tags.length ? el("span", { class: "ac2-v3-rowmeta" }, ...tags) : null));
      // 여러 개 고르기: a box on the row (never on a memory read from the parent chat)
      let pick = null;
      if (o.picking && o.picking()) {
        pick = el("input", { type: "checkbox", class: "ac2-check", "aria-label": (m.turn ? m.turn + "턴 " : "") + "기억 고르기" });
        pick.disabled = readOnly;
        pick.checked = !readOnly && o.picked.has(m.id);
        pick.addEventListener("change", () => o.onPick(m.id, pick.checked));
      }
      let openTop = null, openRest = null;
      if (open && !shown) {
        openTop = el("div", { class: "ac2-v3-memopen" }, el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "비밀 기억이라 내용과 근거를 가려 두었어요."),
          el("div", { class: "ac2-acts" }, sbtn("보기", reveal)));
      } else if (open) {
        openTop = spoilerMasked ? null : el("div", { class: "ac2-v3-memopen" }, readOnly
          ? el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "부모 채팅에서 이어받은 기억이라 여기서는 읽기만 해요.")
          : el("div", { class: "ac2-acts", role: "group", "aria-label": "이 기억으로 할 일" }, sbtn("고치기", edit),
            sbtn(m.hold === "pin" ? "고정 풀기" : "늘 넣기", () => holdIt(m.hold === "pin" ? "" : "pin")),
            sbtn(m.hold === "mute" ? "다시 넣기" : "넣지 않기", () => holdIt(m.hold === "mute" ? "" : "mute")),
            sbtn("지우기", remove, "ac2-danger")));
        if (!evidence && m.turn_id) {
          const home = el("div", { class: "ac2-v3-memsec" });
          home.hidden = true;
          awareHome = home;
          // a memory read from the parent chat keeps its awareness read only, whatever Go's row says
          evidence = evidenceBox(chatId, m, false, { masked: () => {
            if (!item.isConnected) return;
            spoilerMasked = true;
            slot.replaceChildren();
            home.replaceChildren();
            home.hidden = true;
            draw();
          }, unmasked: () => {
            if (!spoilerMasked || !item.isConnected) return;
            spoilerMasked = false;
            draw();
          }, aware: (aw) => {
            home.replaceChildren(el("h4", { class: "ac2-v3-sech" }, "누가 알고 있나"), awarenessSection(chatId, m, readOnly ? { ...aw, editable: false } : aw));
            home.hidden = false;
          } });
        }
        const rows = spoilerMasked ? [] : memoryDetails(m);
        openRest = el("div", { class: "ac2-v3-memopen" },
          evidence ? el("div", { class: "ac2-v3-memsec" }, el("h4", { class: "ac2-v3-sech" }, "이 말에서 나왔어요"), evidence) : null,
          awareHome,
          rows.length ? el("div", { class: "ac2-v3-memsec" }, el("h4", { class: "ac2-v3-sech" }, "함께 적어 둔 것"),
            el("div", { class: "ac2-v3-kvs" }, ...rows.map(([k, v]) => el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, k), el("span", {}, v))))) : null);
      }
      item.setAttribute("data-open", String(open));
      item.setAttribute("data-secret", String(secret));
      item.setAttribute("data-hold", m.hold || "");
      item.replaceChildren(...nodes(el("div", { class: "ac2-v3-rowline" }, pick, head), openTop, slot, openRest));
    };
    // shown for a moment as the one asked for
    item.flash = (scroll) => {
      item.classList.toggle("ac2-v3-flash", true);
      if (scroll) { try { item.scrollIntoView({ block: "center" }); } catch (_) {} }
      setTimeout(() => item.classList.toggle("ac2-v3-flash", false), 1600);
    };
    item.redraw = draw;
    draw();
    return item;
  }

  // 기억 (UI v3): the chat's memories as one stream by turn, newest first (or
  // oldest first), narrowed by kind, by a name or to the secrets; a row opens
  // in place. With words in the search (this screen's box and the top bar's
  // are one) the screen answers in parts: the names that match (/v2/names),
  // the memories Go finds (/v2/memories?q=), the stored turns that hold the
  // words (the newest 100, read once) and the settings they name. From 1080px
  // the filters sit in a column on the left; under it they sit over the stream.
  async function memoriesV3(pane, current) {
    // taken before anything can end this early, so it never opens a memory later
    const jump = memoryJump;
    memoryJump = null;
    const msg = msgBox();
    const open = await chatInView();
    if (!current()) return;
    const chatId = open.id;
    if (!chatId) { pane.append(msg.node); msg.show(ERR_TEXT.chat_required, false); return; }
    const enc = encodeURIComponent(chatId);
    // a memory another screen asked to open (of this chat only): every filter is let go so its row is there
    let pending = jump && (!jump.chatId || jump.chatId === chatId) ? jump : null;
    if (pending) { memKindV3 = ""; memWhoV3 = null; memSortV3 = "desc"; memViewV3 = "stream"; v3SetQuery("", null); }
    if (memWhoV3 && memWhoV3.chat !== chatId) memWhoV3 = null;
    // a memory opened as the parent chat's stays read only in this list, also when it is drawn again
    let readOnlyId = null;
    // holdCount: Go's holds, null from a backend that tells none (2.2)
    let names = null, namesFail = false, namesOpen = false, kindCount = {}, holdCount = null;
    let consumed = 0, total = -1, shownCount = 0, lastTurn = null, reads = 0, jumpPages = 0, secretPages = 0;
    let picking = false, pickRev = 0;
    const picked = new Set();
    for (const i of [...v3Finds]) if (!i.isConnected) v3Finds.delete(i); // boxes of a screen left
    const find = el("input", { type: "search", placeholder: "기억, 인물, 대화 찾기", "aria-label": "기억, 인물, 대화 찾기", enterkeyhint: "search" });
    find.value = v3Query;
    v3Finds.add(find);
    const side = el("aside", { class: "ac2-v3-memside", "aria-label": "기억 거르기" });
    const top = el("div", { class: "ac2-v3-memtop", role: "group", "aria-label": "기억 거르기" });
    const viewBar = el("div", { class: "ac2-v3-memtools", role: "toolbar", "aria-label": "보기" });
    const count = el("span", { class: "ac2-help", role: "status" });
    const list = el("div", { class: "ac2-v3-rows ac2-v3-tl" });
    const more = sbtn("더 보기", () => load(false).catch(recordPluginError));
    more.hidden = true;
    const entBox = el("section", { class: "ac2-v3-findsec" }), turnsBox = el("section", { class: "ac2-v3-findsec" }), setBox = el("section", { class: "ac2-v3-findsec" });
    entBox.hidden = turnsBox.hidden = setBox.hidden = true;
    const memHead = el("h3", { class: "ac2-v3-sech" }, "기억");
    memHead.hidden = true;
    const memSec = el("section", { class: "ac2-v3-findsec" }, memHead, list, el("div", { class: "ac2-row" }, more));
    const streamCol = el("div", { class: "ac2-section ac2-v3-stream", "data-find": "false" }, entBox, memSec, turnsBox, setBox);
    const rawCol = el("div", { class: "ac2-section" });
    rawCol.hidden = true;
    const pickSlot = el("div", { class: "ac2-v3-pickslot" });
    const pickBar = el("div", { class: "ac2-v3-pickbar", role: "group", "aria-label": "고른 기억" });
    pickBar.hidden = true;
    const dirty = () => memDirty(pane);
    // another filter, order or search draws the stream again: asked first while an editor holds a change
    const change = (apply) => screenLeave(() => { if (apply) apply(); drawFilters(); return load(true).catch(recordPluginError); });
    const setKind = (k) => change(() => { memKindV3 = k; memViewV3 = "stream"; });
    // a name: its memories are the ones Go finds by it (the search box is emptied; pressed again, the name is let go)
    const setWho = (n) => change(() => {
      memWhoV3 = n && !(memWhoV3 && memWhoV3.id === n.id && !v3Query.trim()) ? { chat: chatId, id: n.id, name: n.name } : null;
      memViewV3 = "stream";
      if (v3Query) v3SetQuery("", null);
    });
    const setSort = (k) => (k === memSortV3 ? undefined : change(() => { memSortV3 = k; }));
    const setView = (k) => change(() => { memViewV3 = k; });
    const setPicking = (on) => {
      if (writing) return toast(BUSY_TEXT);
      picking = on;
      picked.clear();
      pickRev++;
      pickSlot.replaceChildren();
      drawPick();
      drawFilters();
      for (const r of [...list.children]) if (typeof r.redraw === "function") r.redraw();
      return undefined;
    };
    const onPick = (id, on) => {
      if (picked.has(id) === on) return;
      if (on) picked.add(id); else picked.delete(id);
      pickRev++;
      if (!(activeBox && pickSlot.contains(activeBox))) pickSlot.replaceChildren(); // a question about the earlier choice
      drawPick();
    };
    const removeSome = () => {
      const ids = [...picked], rev = pickRev;
      if (!ids.length) return;
      askHere(pickSlot, "고른 기억 " + ids.length + "개를 지울까요? 되돌릴 수 없어요. 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 한 턴의 기억을 모두 지우면 그 턴은 다시 만들어요(기억을 만드는 모델을 한 번 불러 비용이 들어요).", "지우기", async () => {
        if (rev !== pickRev) return undefined; // the choice changed: nothing is deleted
        const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, ids }) });
        if (r.ok) {
          if (list.isConnected) await load(true); else await refreshShown();
          const remade = (r.json && r.json.remade) || [];
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요.", true);
        }
        return r;
      });
    };
    const drawPick = () => {
      pickBar.hidden = !picking;
      if (!picking) return pickBar.replaceChildren();
      const del = sbtn("지우기", removeSome, "ac2-danger");
      del.disabled = !picked.size;
      return pickBar.replaceChildren(el("div", { class: "ac2-v3-pickline" }, el("b", {}, picked.size + "개 골랐어요"), el("span", { class: "ac2-v3-gap" }), del, sbtn("끝내기", () => setPicking(false))), pickSlot);
    };
    // the filters, drawn twice from one state (the column of a wide screen, the
    // rows over the stream of a narrow one), and the view bar, drawn once
    const kindN = (k) => (k === "secret" ? null : HOLD_V3[k] ? (holdCount ? Number(holdCount[k]) || 0 : null) : k ? kindCount[k] || 0 : (kindCount.event || 0) + (kindCount.fact || 0) + (kindCount.view || 0));
    const drawFilters = () => {
      const q = v3Query.trim();
      const ranked = (names || []).slice().sort((a, b) => (Number(b.memories) || 0) - (Number(a.memories) || 0));
      const whoOn = (n) => !q && !!memWhoV3 && memWhoV3.id === n.id;
      const sideItem = (label, pressed, run, n, icon) => el("button", { type: "button", class: "ac2-v3-sideitem", "aria-pressed": String(!!pressed), on: { click: run } },
        icon ? iconSvg(icon) : null, el("span", {}, label), n === null || n === undefined ? null : el("b", {}, String(n)));
      const rest = ranked.length - MEM_NAMES_TOP;
      side.replaceChildren(...nodes(
        el("div", { class: "ac2-v3-sideh" }, "종류"),
        ...MEM_KINDS_V3.map(([k, label]) => sideItem(label, memViewV3 === "stream" && k === memKindV3, () => setKind(k), kindN(k), k === "secret" ? "lock" : "")),
        el("div", { class: "ac2-v3-sideh" }, "나온 이름"),
        names === null ? el("div", { class: "ac2-help", style: "padding:4px 10px" }, "읽는 중...")
          : !ranked.length ? el("div", { class: "ac2-help", style: "padding:4px 10px" }, namesFail ? "이름 목록을 읽지 못했어요." : "아직 나온 이름이 없어요.") : null,
        ...(namesOpen ? ranked : ranked.slice(0, MEM_NAMES_TOP)).map((n) => sideItem(n.name, whoOn(n), () => setWho(n), n.memories ?? 0)),
        rest > 0 ? sideItem(namesOpen ? "접기" : "+" + rest + "개 더 보기", false, () => { namesOpen = !namesOpen; drawFilters(); }) : null));
      const chip = (label, pressed, run, n, icon) => el("button", { type: "button", class: "ac2-v3-chip", "aria-pressed": String(!!pressed), on: { click: run } },
        icon ? iconSvg(icon) : null, label, n === null || n === undefined ? null : el("b", {}, String(n)));
      const whoSel = el("select", { "aria-label": "나온 이름" }, el("option", { value: "" }, "이름 전체"), ...ranked.map((n) => el("option", { value: n.id }, n.name + " (" + (n.memories ?? 0) + ")")));
      whoSel.value = !q && memWhoV3 && ranked.some((n) => n.id === memWhoV3.id) ? memWhoV3.id : "";
      whoSel.addEventListener("change", () => {
        const n = ranked.find((x) => x.id === whoSel.value);
        return n ? setWho(n) : change(() => { memWhoV3 = null; });
      });
      top.replaceChildren(
        el("div", { class: "ac2-v3-chips", role: "group", "aria-label": "종류" }, ...MEM_KINDS_V3.map(([k, label]) => chip(label, memViewV3 === "stream" && k === memKindV3, () => setKind(k), kindN(k), k === "secret" ? "lock" : ""))),
        el("div", { class: "ac2-v3-chips" }, whoSel));
      // how the stream is shown, beside the heading on every width
      viewBar.replaceChildren(
        el("div", { class: "ac2-v3-seg ac2-v3-seg-s", role: "group", "aria-label": "정렬" },
          ...[["desc", "최근 턴부터"], ["asc", "첫 턴부터"]].map(([k, label]) => el("button", { type: "button", "aria-pressed": String(k === memSortV3), on: { click: () => setSort(k) } }, label))),
        chip(graphMask ? "비밀 가리기" : "비밀 보이기", graphMask, () => change(() => { graphMask = !graphMask; }), null, "lock"),
        chip("여러 개 고르기", picking, () => setPicking(!picking), null, "check"),
        chip("대화 원문", memViewV3 === "raw", () => setView(memViewV3 === "raw" ? "stream" : "raw"), null, "chats"));
    };
    // the search's other parts
    const openPerson = (id) => (screenGo ? screenGo("people", () => { peopleSub = "list"; peopleSel.set(chatId, id); peopleOpenAsk = true; }) : undefined);
    const drawEnts = (q) => {
      entBox.hidden = !q;
      if (!q) return entBox.replaceChildren();
      const tokens = queryTokens(q);
      const hits = (names || []).filter((n) => {
        const shown = [n.name, ...(n.aliases || []), n.identity, n.person_uid].join("\n").toLowerCase();
        return tokens.every((tok) => shown.includes(tok));
      }).slice(0, 12);
      return entBox.replaceChildren(el("h3", { class: "ac2-v3-sech" }, "인물과 사물"),
        names === null ? el("div", { class: "ac2-help" }, "읽는 중...")
          : hits.length ? el("div", { class: "ac2-v3-ents" }, ...hits.map((n) => el("button", { type: "button", class: "ac2-v3-ent", title: n.name + " 열기", on: { click: () => openPerson(n.id) } },
            entAvatar(n), el("span", {}, n.name), el("small", {}, (NAME_TYPE[String(n.type || "").trim().toLowerCase()] || "이름") + ", 기억 " + (n.memories ?? 0) + "개"))))
            : el("div", { class: "ac2-help" }, namesFail ? "이름 목록을 읽지 못했어요." : "맞는 인물이나 사물이 없어요."));
    };
    // the newest 100 stored turns, read once for this screen (a failed read is tried again)
    let turnCache = null, turnReads = 0;
    const readTurns = () => {
      if (!turnCache) {
        const mine = (async () => {
          const base = "/v2/chats/turns?chat_id=" + enc;
          const head = await bridge(base + "&offset=1000000000&limit=1", { method: "GET" });
          if (!head.ok) return { err: head };
          const all = Number(head.json && head.json.total) || 0;
          if (!all) return { turns: [], total: 0 };
          const start = Math.max(0, all - 100);
          const r = await bridge(base + "&offset=" + start + "&limit=" + (all - start), { method: "GET" });
          if (!r.ok) return { err: r };
          return { turns: ((r.json && r.json.turns) || []).slice().reverse(), total: all };
        })().then((v) => { if (v.err && turnCache === mine) turnCache = null; return v; });
        turnCache = mine;
      }
      return turnCache;
    };
    const turnHit = (t, texts, which, needle) => {
      const text = texts[which], at = text.toLowerCase().indexOf(needle), from = Math.max(0, at - 40), to = at + needle.length + 90;
      const full = el("div", { class: "ac2-v3-rowopen" }, el("div", { class: "ac2-help" }, "사용자"), el("div", { class: "ac2-text" }, texts[0]), el("div", { class: "ac2-help" }, "응답"), el("div", { class: "ac2-text" }, texts[1]));
      full.hidden = true;
      const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": "false", on: { click: () => { full.hidden = !full.hidden; head.setAttribute("aria-expanded", String(!full.hidden)); } } },
        el("span", { class: "ac2-v3-turnbadge" }, t.turn + "턴"),
        el("span", { class: "ac2-v3-rowmain" },
          el("span", { class: "ac2-v3-rowtext" }, (from > 0 ? "…" : "") + text.slice(from, at), el("mark", { class: "ac2-v3-mark" }, text.slice(at, at + needle.length)), text.slice(at + needle.length, to) + (text.length > to ? "…" : "")),
          el("span", { class: "ac2-v3-rowmeta" }, (which ? "응답" : "사용자") + ", 기억 " + (t.memories ?? 0) + "개" + (t.inherited ? ", 부모 채팅에서 읽음" : ""))));
      return el("div", { class: "ac2-v3-row" }, el("div", { class: "ac2-v3-rowline" }, head), full);
    };
    const drawTurns = async (q) => {
      const mine = ++turnReads;
      turnsBox.hidden = !q;
      if (!q) { turnsBox.replaceChildren(); return; }
      const hits = el("div", { class: "ac2-v3-rows" }), tell = el("div", { class: "ac2-help", role: "status" }, "대화 원문에서 찾고 있어요...");
      turnsBox.replaceChildren(el("h3", { class: "ac2-v3-sech" }, "대화 원문", sbtn("대화 원문 모두 보기", () => setView("raw"))), tell, hits);
      const v = await readTurns();
      if (mine !== turnReads || !turnsBox.isConnected) return;
      if (v.err) { tell.textContent = errText(v.err); return; }
      const tokens = queryTokens(q);
      let found = 0;
      for (const t of v.turns) {
        const hit = turnSearchHit(t, tokens);
        if (!hit) continue;
        if (++found > 8) break;
        hits.append(turnHit(t, hit.texts, hit.which, hit.needle));
      }
      const scope = v.total > 100 ? " 최근 100턴 안에서 찾았어요." : "";
      tell.textContent = found > 8 ? "그 말이 나온 턴을 최근 것부터 8개 보여 줘요." + scope : found ? "그 말이 나온 턴 " + found + "개예요." + scope
        : v.total > 100 ? "최근 100턴 안에서는 찾지 못했어요." : "대화 원문에서는 찾지 못했어요.";
    };
    const drawSets = (q) => {
      const needle = q.toLowerCase();
      const hits = q ? SETTING_FINDS.filter(([label, , , , words]) => (label + " " + words).toLowerCase().includes(needle)) : [];
      setBox.hidden = !hits.length;
      setBox.replaceChildren(...(hits.length ? [el("h3", { class: "ac2-v3-sech" }, "설정"), el("div", { class: "ac2-v3-ents" }, ...hits.map(([label, screen, sub, anchor, , hold]) =>
        el("button", { type: "button", class: "ac2-v3-ent ac2-v3-setjump", on: { click: () => settingJump(screen, sub, anchor, hold).catch(recordPluginError) } }, iconSvg("system"), el("span", {}, label))))] : []));
    };
    const drawFinds = (q) => {
      streamCol.setAttribute("data-find", String(!!q));
      memHead.hidden = !q;
      drawEnts(q);
      drawSets(q);
      drawTurns(q).catch(recordPluginError);
    };
    // whether the rows Go sends are narrowed here: the secrets, and a hold a 2.2 backend does not know
    const narrowed = () => memKindV3 === "secret" || (!!HOLD_V3[memKindV3] && !holdCount);
    const drawCount = () => {
      const q = v3Query.trim(), who = !q && memWhoV3 ? memWhoV3.name : "", hold = HOLD_V3[memKindV3];
      count.textContent = total < 0 ? "" : narrowed() ? (hold || "비밀") + " 기억 " + shownCount + "개" + (consumed < total ? " (읽은 " + consumed + "개 가운데)" : "")
        : (who ? who + ", " : "") + (hold ? hold + " " : "") + "기억 " + total + "개" + (q || who ? " 찾음" : "");
    };
    const emptyText = () => (v3Query.trim() ? "그 말이 들어간 기억은 없어요." : memWhoV3 ? "이 이름이 나온 기억이 없어요." : memKindV3 === "secret" ? "누군가에게 숨긴 기억이 없어요."
      : memKindV3 === "pin" ? "늘 넣기로 고정한 기억이 없어요." : memKindV3 === "mute" ? "넣지 않기로 뺀 기억이 없어요."
      : memKindV3 ? KIND_V3[memKindV3] + " 기억이 아직 없어요." : "이 채팅에는 아직 기억이 없어요.");
    const turnHead = (m) => el("div", { class: "ac2-v3-group ac2-v3-turnhead" }, m.turn + "턴" + (m.date ? ", " + m.date : ""));
    // a row deleted: the counts follow; a turn made again is read again
    const onGone = async (m, remade) => {
      if (picked.delete(m.id)) pickRev++;
      if (remade.length) {
        await load(true);
        msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요.", true);
        return;
      }
      // the pages read so far hold one fewer; a read on its way used the old offsets
      reads++;
      consumed = Math.max(0, consumed - 1);
      total = Math.max(0, total - 1);
      shownCount = Math.max(0, shownCount - 1);
      if (holdCount && HOLD_V3[m.hold]) holdCount[m.hold] = Math.max(0, (Number(holdCount[m.hold]) || 0) - 1);
      if (kindCount && m.kind && kindCount[m.kind] != null) kindCount[m.kind] = Math.max(0, (Number(kindCount[m.kind]) || 0) - 1);
      more.disabled = false;
      more.hidden = consumed >= total;
      drawFilters();
      drawPick();
      drawCount();
    };
    // a row held or let go: the counts follow, and a list of the memories held
    // so is read again, but never over an editor that holds a change (the row
    // then stays as it is now, and only the numbers move)
    const onHold = (m, was) => {
      if (holdCount) {
        for (const [k, by] of [[was, -1], [m.hold, 1]]) if (HOLD_V3[k]) holdCount[k] = Math.max(0, (Number(holdCount[k]) || 0) + by);
        drawFilters();
      }
      if (!HOLD_V3[memKindV3]) return undefined;
      if (!dirty()) return load(true).catch(recordPluginError);
      const by = (m.hold === memKindV3 ? 1 : 0) - (was === memKindV3 ? 1 : 0);
      shownCount = Math.max(0, shownCount + by);
      if (holdCount) { consumed = Math.max(0, consumed + by); total = Math.max(0, total + by); }
      return drawCount();
    };
    const fail = (res) => { pending = null; more.hidden = true; msg.show(errText(res), false); };
    const load = async (reset) => {
      const mine = ++reads; // only the latest read draws
      msg.clear();
      if (current()) setDirtyCheck(pane, dirty);
      const raw = memViewV3 === "raw";
      streamCol.hidden = raw;
      rawCol.hidden = !raw;
      if (raw) {
        // the stored turns, each of which can be made into memories again
        if (!rawCol.children.length) rawCol.append(el("div", { class: "ac2-row" }, sbtn("기억으로 돌아가기", () => setView("stream"))), memoryTurnsBox(chatId));
        return undefined;
      }
      rawCol.replaceChildren();
      const q = v3Query.trim();
      const want = q || (memWhoV3 ? memWhoV3.name : "");
      const hold = HOLD_V3[memKindV3] ? memKindV3 : "";
      const kind = memKindV3 === "secret" || hold ? "" : memKindV3;
      const base = "/v2/memories?chat_id=" + enc + "&q=" + encodeURIComponent(want) + (kind ? "&kind=" + kind : "") + (hold ? "&hold=" + encodeURIComponent(hold) : "");
      const holdsOf = (v) => (v && v.holds && typeof v.holds === "object" ? { ...v.holds } : null);
      more.disabled = true;
      try {
        const done = reset ? 0 : consumed;
        let all = reset ? -1 : total, from = done, size = MEM_PAGE, kinds = null, holds;
        if (memSortV3 === "asc") {
          // oldest first: Go's list is newest first, so its pages are read from the end
          if (all < 0) {
            const head = await bridge(base + "&offset=0&limit=1", { method: "GET" });
            if (mine !== reads) return undefined;
            if (!head.ok) return fail(head);
            all = Number(head.json && head.json.total) || 0;
            kinds = (head.json && head.json.kinds) || null;
            holds = holdsOf(head.json);
          }
          size = Math.max(0, Math.min(MEM_PAGE, all - done));
          from = all - done - size;
        }
        let rows = [];
        if (size > 0) {
          const res = await bridge(base + "&offset=" + from + "&limit=" + size, { method: "GET" });
          if (mine !== reads) return undefined;
          if (!res.ok) return fail(res);
          const v = res.json || {};
          rows = Array.isArray(v.memories) ? v.memories.filter(Boolean) : [];
          all = Number(v.total) || 0;
          kinds = v.kinds || kinds;
          holds = holdsOf(v);
          if (memSortV3 === "asc") rows = turnAsc(rows);
        }
        if (kinds) kindCount = kinds;
        if (holds !== undefined) holdCount = holds;
        if (reset) {
          list.replaceChildren();
          lastTurn = null;
          shownCount = 0;
          secretPages = 0;
          picked.clear();
          pickRev++;
          if (!(activeBox && pickSlot.contains(activeBox))) pickSlot.replaceChildren();
          drawFinds(q);
        }
        consumed = done + rows.length;
        total = Math.max(all, 0);
        for (const row of rows) {
          const asked = pending && pending.id === row.id ? pending : null;
          if (asked) { pending = null; if (asked.readOnly) readOnlyId = row.id; }
          const m = row.id === readOnlyId ? { ...row, inherited: true } : row;
          if (narrowed() && !(hold ? m.hold === hold : memorySecret(m))) continue;
          if (m.turn !== lastTurn) { list.append(turnHead(m)); lastTurn = m.turn; }
          // the one asked for opens in place; a secret one stays veiled until its row is asked to show it
          const node = memRowV3(chatId, m, { open: !!asked, secret: !!(asked && asked.secret), picking: () => picking, picked, onPick, onGone, onHold });
          list.append(node);
          shownCount++;
          if (asked) setTimeout(() => { if (node.isConnected) node.flash(true); }, 0);
        }
        more.hidden = !rows.length || consumed >= total;
        if (!shownCount && more.hidden) list.replaceChildren(el("div", { class: "ac2-v3-empty" }, emptyText()));
        drawFilters();
        drawPick();
        drawCount();
        // a memory asked for from another screen: the next pages are read until its row is drawn, at most 20
        if (pending) {
          if (!more.hidden && jumpPages++ < 20) return load(false);
          msg.show("고른 기억 " + pending.id + "을 이 목록에서 찾지 못했어요.", false);
          pending = null;
        }
        // rows narrowed here: pages without one are read on, a few at a time
        if (narrowed() && shownCount < 10 && !more.hidden && secretPages++ < 10) return load(false);
        return undefined;
      } finally { if (mine === reads) more.disabled = false; }
    };
    // the names of the chat, for the filter and the search (the stream does not wait for them)
    bridge("/v2/names?chat_id=" + enc, { method: "GET" }).then((r) => {
      names = r.ok && r.json && Array.isArray(r.json.names) ? r.json.names : [];
      namesFail = !r.ok;
      if (!current() || !side.isConnected) return;
      drawFilters();
      drawEnts(v3Query.trim());
    }).catch(recordPluginError);
    let timer = null;
    const searched = () => screenLeave(() => {
      if (v3Query.trim()) { memWhoV3 = null; memViewV3 = "stream"; }
      drawFilters();
      return load(true).catch(recordPluginError);
    });
    find.addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(() => { v3SetQuery(find.value, find); searched(); }, 300); });
    v3FindSink = { alive: () => current() && list.isConnected, run: searched };
    // the latest 50 requests: which carried memories, as a strip, then each
    const trace = viewDetails("기억 조회 기록 (최근 50회)", "/v2/memories/trace?chat_id=" + enc, (v) => {
      const sent = (v.deliveries || []).slice(0, 50);
      return [el("div", { class: "ac2-heat", role: "img", "aria-label": "최근 " + sent.length + "회 중 기억을 넣은 요청 " + sent.filter((d) => (d.ids || []).length).length + "회" },
        ...sent.map((d) => el("i", { "data-hit": String((d.ids || []).length > 0), title: "#" + d.delivery_id + " " + (d.ids || []).length + "개" }))),
        ...sent.map((d) => line(clock(d.at) + " #" + d.delivery_id, (d.ids || []).length + "개"))];
    });
    streamCol.append(trace);
    pane.append(el("div", { class: "ac2-v3-mempanes" }, side,
      el("div", { class: "ac2-v3-memmain" },
        el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "기억"), count), viewBar),
        el("div", { class: "ac2-v3-search", role: "search" }, iconSvg("search"), find),
        top, msg.node, streamCol, rawCol, pickBar)));
    // a write elsewhere reads the stream again, never over an editor that holds a change
    liveView(list, () => (dirty() ? undefined : load(true)));
    drawFilters();
    await load(true);
  }

  // 인물 (UI v3), its first part 목록: the chat's names on the left (people,
  // places, things, each kind shown or not; /v2/names), the chosen one's profile on the right, made
  // of what Go has: its current facts and thoughts (/v2/memories?kind=person),
  // the events that name it (/v2/memories?kind=event&q=), the lines to others
  // and what is kept from it (/v2/memories/graph), and whether its body is
  // tracked (/v2/body). Under 720px the list comes first and a name opens its
  // profile. toSub(k) opens another part of 인물.
  const peopleSel = new Map(); // chat -> the name shown
  // a name another screen asked for: a narrow screen shows its profile first
  let peopleOpenAsk = false;
  const awarenessState = (state) => ({ confirmed: "앎", partial: "일부 앎", concealed: "숨겨짐", absent: "앎 기록 없음" })[state] || state || "기록 없음";
  const awarenessEvidence = (item) => [item.via, item.extent, item.turn > 0 ? item.turn + "턴" : ""].filter(Boolean).join(", ");
  const includeStorySecrets = () => graphMask ? "0" : "1";

  function characterAwarenessBox(chatId, personRef) {
    const rows = el("div", { class: "ac2-list" }, setHelp("읽는 중…"));
    const box = sb1("인물별 앎 점검표", "", rows);
    const section = (title, items, known, unlocked) => el("section", { class: "ac2-field" }, el("h4", { class: "ac2-v3-sech" }, title),
      ...(items?.length ? items.map((item) => el("div", { class: "ac2-item" }, el("b", {}, item.target_id),
        setHelp([awarenessState(item.state), awarenessEvidence(item), !known ? item.reason || "이유 기록 없음" : ""].filter(Boolean).join(", ")),
        known && unlocked && item.preview ? el("div", { class: "ac2-text" }, item.preview) : null)) : [setHelp("해당 항목이 없어요.")]));
    const load = async () => {
      const include = includeStorySecrets();
      const r = await bridge("/v2/awareness/character?chat_id=" + encodeURIComponent(chatId) + "&person_ref=" + encodeURIComponent(personRef) + "&include_secret=" + include, { method: "GET" });
      if (!box.isConnected || include !== includeStorySecrets()) return;
      if (!r.ok) { rows.replaceChildren(setHelp(errText(r)), sbtn("다시 시도", load)); return; }
      if (r.json.enabled !== true) { box.remove(); return; }
      rows.replaceChildren(section("알고 있는 비밀", r.json.known_secrets, true, include === "1"), section("아직 모르는 비밀", r.json.unknown_secrets, false, false));
    };
    box.load = load;
    return box;
  }

  function spoilerRoleBox(chatId, current, redraw) {
    const body = el("div", { class: "ac2-field" }, setHelp("읽는 중…")), note = msgBox();
    const box = sb1("배역 기준 스포일러 가림", "이 채팅에서 맡은 배역을 골라 주세요.", body, note.node);
    const valid = () => current() && box.isConnected;
    const load = async () => {
      const r = await bridge("/v2/awareness/spoiler-role?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      if (!valid()) return;
      if (!r.ok) { body.replaceChildren(setHelp(errText(r)), sbtn("다시 시도", load)); return; }
      if (r.json.enabled !== true) { box.remove(); return; }
      const { active, people = [], player_refs: playerRefs = [] } = r.json;
      const choices = new Map(people.map((p) => [p.id, p.name || p.id]));
      for (const ref of playerRefs) if (!choices.has(ref)) choices.set(ref, ref);
      const checks = [...choices].map(([ref, name]) => {
        const check = el("input", { type: "checkbox", class: "ac2-check" });
        check.checked = playerRefs.includes(ref);
        return { ref, check, label: el("label", { class: "ac2-row" }, check, name) };
      });
      const save = (refs) => screenLeave(async () => {
        if (!valid()) return;
        if (writing) return note.show(BUSY_TEXT, false);
        note.clear();
        const result = await oneWrite(() => bridge("/v2/awareness/spoiler-role", { method: "POST", body: JSON.stringify({ chat_id: chatId, player_refs: refs }) }), null, note.node);
        if (!result.ok) return note.show(errText(result), false);
        if (valid()) return redraw();
      });
      body.replaceChildren(...nodes(active === true ? el("div", { class: "ac2-msg ac2-ok", role: "status" }, "배역 스포일러 가림 적용 중") : null,
        ...checks.map((c) => c.label), checks.length ? null : setHelp("고를 수 있는 배역이 없어요."),
        checks.length ? el("div", { class: "ac2-acts" }, sbtn("배역 저장", () => save(checks.filter((c) => c.check.checked).map((c) => c.ref)), "ac2-primary"),
          active === true ? sbtn("배역 선택 해제", () => save([])) : null) : null));
    };
    load().catch(recordPluginError);
    return box;
  }

  function peopleListV3(chatId, toSub, story) {
    const enc = encodeURIComponent(chatId);
    const box = el("div", { class: "ac2-v3-ppanes", "data-view": peopleOpenAsk ? "profile" : "list" });
    peopleOpenAsk = false;
    const note = msgBox();
    const findIn = el("input", { type: "search", placeholder: "이름 찾기", "aria-label": "이름 찾기" });
    findIn.hidden = true;
    const items = el("div", { class: "ac2-v3-plist" });
    const prof = el("section", { class: "ac2-v3-prof", "aria-live": "polite" });
    let names = [], reads = 0, profReads = 0, graphRead = null, bodyRead = null;
    // every kind of name, so a place's or a thing's lines are there too
    const readGraph = () => graphRead || (graphRead = bridge("/v2/memories/graph?chat_id=" + enc + "&places=true&include_other=1", { method: "GET" }).then((r) => (r.ok ? r.json || {} : null), () => null));
    const readBody = () => bodyRead || (bodyRead = bridge("/v2/body?chat_id=" + enc, { method: "GET" }).then((r) => (r.ok && r.json && Array.isArray(r.json.people) ? r.json.people : []), () => []));
    const typeText = (n) => NAME_TYPE[String(n.type || "").trim().toLowerCase()] || (entKind(n.type) === "person" ? "인물" : "이름");
    const choose = (id, byUser) => screenLeave(() => {
      peopleSel.set(chatId, id);
      if (byUser) box.setAttribute("data-view", "profile");
      drawList();
      return drawProfile().catch(recordPluginError);
    });
    const drawList = () => {
      const sel = peopleSel.get(chatId), q = findIn.value.trim().toLowerCase();
      const found = names.filter((n) => !q || [n.name, ...(n.aliases || [])].some((x) => String(x || "").toLowerCase().includes(q)));
      const seen = found.filter(kinds.shows);
      kinds.node.hidden = !names.length;
      kinds.count(found);
      const row = (n) => el("button", { type: "button", class: "ac2-v3-pitem", "aria-current": String(n.id === sel), on: { click: () => choose(n.id, true) } },
        entAvatar(n), el("span", {}, el("b", {}, n.name), el("small", {}, "기억 " + (n.memories ?? 0) + "개" + (n.inherited ? ", 이어받음" : ""))));
      items.replaceChildren(...nodes(
        ...NAME_KINDS_V3.flatMap(([k, label]) => {
          const rows = seen.filter((n) => entKind(n.type) === k);
          return rows.length ? [el("div", { class: "ac2-v3-sideh" }, label), ...rows.map(row)] : [];
        }),
        seen.length ? null : el("div", { class: "ac2-help", role: "status", style: "padding:8px 10px" }, !names.length ? "아직 나온 이름이 없어요."
          : kinds.none() ? NO_KIND_TEXT : found.length ? "고른 종류의 이름이 없어요." : "찾는 이름이 없어요.")));
    };
    const kinds = nameKindBar(drawList);
    findIn.addEventListener("input", drawList);
    // the graph with this person or line chosen (a place or a thing is turned on there so it is drawn)
    const toGraph = (focus, ids) => {
      for (const id of ids) {
        const k = entKind((names.find((x) => x.id === id) || {}).type);
        if (k === "place") graphPlaces = true;
        if (k === "other") graphOther = true;
      }
      graphAsk = { chatId, focus };
      return toSub("graph");
    };
    const changeRow = (c) => el("div", { class: "ac2-item ac2-change" },
      el("div", { class: "ac2-help" }, c.turn + "턴" + (c.date ? ", " + c.date : "") + (c.slot ? ", " + c.slot : "")),
      c.replaced ? el("div", {}, c.value, el("span", { class: "ac2-help" }, " (나중 기록으로 바뀐 옛 값)"))
        : el("div", {}, (c.before ? c.before + " → " : "") + (c.value || c.status || "") + (c.delta ? " (" + c.delta + ")" : "")),
      c.event ? el("div", { class: "ac2-help" }, c.event) : null);
    const drawProfile = async () => {
      const mine = ++profReads;
      if (box.isConnected) setDirtyCheck(box, () => memDirty(box));
      const back = el("button", { type: "button", class: "ac2-v3-back ac2-v3-pback", on: { click: () => box.setAttribute("data-view", "list") } }, iconSvg("back"), el("span", {}, "인물 목록"));
      const n = names.find((x) => x.id === peopleSel.get(chatId));
      if (!n) {
        prof.replaceChildren(back, el("div", { class: "ac2-v3-empty" }, names.length ? "이름을 고르면 그 이름으로 모인 기억을 보여 줘요." : "아직 나온 이름이 없어요. 대화가 쌓이면 여기에 모여요."));
        return;
      }
      const kind = entKind(n.type);
      const slot = el("div");
      const rename = () => {
        const name = el("input", { value: n.name, "aria-label": n.name + " 새 이름" });
        if (!askHere(slot, "", "이름 저장", async () => {
          const res = await bridge("/v2/names/edit", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: n.id, name: name.value }) });
          if (res.ok) await refreshShown();
          return res;
        }, true)) return;
        slot.querySelector(".ac2-say").replaceChildren(name);
      };
      const body = el("div", { class: "ac2-section" }, el("div", { class: "ac2-help" }, "읽는 중..."));
      prof.replaceChildren(...nodes(back,
        el("div", { class: "ac2-v3-profhead" }, entAvatar(n, true),
          el("div", { class: "ac2-main" }, el("h2", {}, n.name),
            el("div", { class: "ac2-help" }, [typeText(n), "기억 " + (n.memories ?? 0) + "개", (n.aliases || []).length ? "다른 이름 " + n.aliases.join(", ") : "", n.inherited ? "부모 채팅에서 읽음" : ""].filter(Boolean).join(", "))),
          el("div", { class: "ac2-acts" }, sbtn("관계도에서 보기", () => toGraph("node:" + n.id, [n.id])), n.inherited ? null : sbtn("이름 고치기", rename))),
        slot, body));
      const base = "/v2/memories?chat_id=" + enc;
      const ownPath = (ref) => base + "&kind=person&person=" + encodeURIComponent(ref) + "&limit=100";
      const [first, scenes, g, tracked] = await Promise.all([bridge(ownPath(n.id), { method: "GET" }),
        bridge(base + "&kind=event&q=" + encodeURIComponent(n.name) + "&limit=" + MEM_PAGE, { method: "GET" }), readGraph(), readBody()]);
      if (mine !== profReads || !prof.isConnected) return;
      // Go files a memory under a name's stored reference; where that is not this name's ID, the reference of the same name is read
      let own = first;
      if (own.ok && own.json && !(own.json.memories || []).length) {
        const other = (own.json.people || []).find((p) => p && p.ref && p.ref !== n.id && p.name === n.name);
        if (other) {
          own = await bridge(ownPath(other.ref), { method: "GET" });
          if (mine !== profReads || !prof.isConnected) return;
        }
      }
      const mems = own.ok && own.json && Array.isArray(own.json.memories) ? own.json.memories.filter(Boolean) : [];
      const facts = mems.filter((m) => m.kind === "fact"), views = mems.filter((m) => m.kind === "view");
      const isNow = (m) => String(m.slot || "").startsWith("지금") || m.mode === "상태";
      const isDuty = (m) => m.mode === "의무" || m.mode === "공동 목표";
      const now = facts.filter(isNow), duty = facts.filter((m) => !isNow(m) && isDuty(m)), known = facts.filter((m) => !isNow(m) && !isDuty(m));
      const sceneRows = scenes.ok && scenes.json && Array.isArray(scenes.json.memories) ? scenes.json.memories.filter(Boolean) : [];
      const sceneTotal = scenes.ok && scenes.json ? Number(scenes.json.total) || sceneRows.length : 0;
      const changes = own.ok && own.json && Array.isArray(own.json.changes) ? own.json.changes : [];
      const rowsOf = (rows) => calmRows(rows.map((m) => memRowV3(chatId, m, { turn: true })), 6);
      const sec = (title, n2, ...kids) => el("section", { class: "ac2-v3-findsec" }, el("h3", { class: "ac2-v3-sech" }, title, n2 === null ? null : el("small", {}, n2 + "개")), ...nodes(...kids));
      // what is kept from this person (Go's graph records): told as a secret, opened in 기억, where it stays veiled while the veil is on
      const snap = story && await story;
      if (mine !== profReads || !prof.isConnected) return;
      const awareness = kind === "person" && /^N\d+$/.test(n.id) && snap?.ok && snap.json?.awareness_views_enabled === true
        ? characterAwarenessBox(chatId, n.id) : null;
      const kept = !awareness && kind === "person" && g ? (g.records || []).filter((r) => r && ((r.hidden_people || r.hidden_from || []).includes(n.id) || (r.person_awareness && r.person_awareness[n.id] === "concealed"))) : [];
      const keptRow = (r) => el("div", { class: "ac2-v3-row" }, el("div", { class: "ac2-v3-rowline" },
        el("button", { type: "button", class: "ac2-v3-rowhead", on: { click: () => openMemoryJump({ id: r.id, inherited: !!r.inherited, protected: true }, chatId) } },
          el("i", { class: "ac2-v3-rowdot", "data-tone": "berry", "aria-hidden": "true" }),
          el("span", { class: "ac2-v3-rowmain" },
            graphMask || !r.preview ? el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), "비밀 기억 (가려 둠)") : el("span", { class: "ac2-v3-rowtext" }, r.preview),
            el("span", { class: "ac2-v3-rowmeta" }, [Number(r.turn) > 0 ? r.turn + "턴" : "", "누르면 기억에서 열어요"].filter(Boolean).join(", "))))));
      const nodeName = (id) => {
        const x = g && (g.nodes || []).find((k) => k.id === id);
        if (x) return graphMask && x.mask_title ? "가린 대상" : x.name || x.id;
        return (names.find((k) => k.id === id) || {}).name || id;
      };
      const links = g ? (g.edges || []).filter((e) => e && (e.from === n.id || e.to === n.id)) : [];
      const linkBtn = (e) => {
        const otherId = e.from === n.id ? e.to : e.from, shared = (e.shared || []).length + (e.partial || []).length, hidden = (e.concealment || []).length;
        const other = names.find((k) => k.id === otherId) || { name: nodeName(otherId), type: ((g.nodes || []).find((k) => k.id === otherId) || {}).type };
        return el("button", { type: "button", class: "ac2-v3-ent", title: "관계도에서 보기", on: { click: () => toGraph("edge:" + e.from + "~" + e.to, [e.from, e.to]) } },
          entAvatar({ name: nodeName(otherId), type: other.type }), el("span", {}, nodeName(otherId)),
          el("small", {}, [shared ? "함께 아는 기억 " + shared : "", hidden ? "비밀 경계 " + hidden : ""].filter(Boolean).join(", ")));
      };
      const isTracked = tracked.some((p) => p && p.who === n.id);
      const nothing = own.ok && !mems.length && !sceneRows.length && !kept.length && !links.length && !changes.length;
      body.replaceChildren(...nodes(
        own.ok ? null : el("div", { class: "ac2-msg ac2-err" }, "이 이름의 기억을 읽지 못했어요. " + errText(own)),
        now.length ? sec("지금", now.length, rowsOf(now)) : null,
        duty.length ? sec("할 일", duty.length, rowsOf(duty)) : null,
        known.length ? sec("알아 둔 사실", known.length, rowsOf(known)) : null,
        views.length ? sec("속마음", views.length, rowsOf(views)) : null,
        awareness,
        kept.length ? sec("모르는 비밀", kept.length, el("div", { class: "ac2-help" }, n.name + "에게 숨긴 기억이에요."), calmRows(kept.map(keptRow), 6)) : null,
        links.length ? sec("함께한 사람", links.length, el("div", { class: "ac2-v3-ents" }, ...links.map(linkBtn))) : null,
        sceneRows.length ? sec("나온 장면", sceneTotal, rowsOf(sceneRows),
          sceneTotal > sceneRows.length ? el("div", { class: "ac2-row" }, sbtn("기억에서 모두 보기", () => screenGo && screenGo("memories", () => { v3SetQuery(n.name, null); memKindV3 = "event"; memWhoV3 = null; memViewV3 = "stream"; }))) : null) : null,
        changes.length ? el("details", { class: "ac2-fold ac2-v3-findsec" }, el("summary", {}, "바뀐 값 " + changes.length + "개"), el("div", { class: "ac2-list" }, ...changes.map(changeRow))) : null,
        isTracked ? sec("몸 상태", null, el("div", { class: "ac2-row" }, sbtn("몸 상태 보기", () => { selectedBodyPerson.set(chatId, n.id); return toSub("body"); }))) : null,
        nothing ? el("div", { class: "ac2-v3-empty" }, "이 이름으로 모인 기억이 아직 없어요.") : null));
      if (awareness) awareness.load().catch(recordPluginError);
    };
    const load = async () => {
      const mine = ++reads;
      note.clear();
      graphRead = bodyRead = null;
      const r = await bridge("/v2/names?chat_id=" + enc, { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) { note.show(r.code === "store_failed" ? "이름 목록을 읽지 못했어요. 새로고침해 주세요." : errText(r), false); return; }
      names = (r.json && Array.isArray(r.json.names) ? r.json.names : []).filter(Boolean).sort((a, b) => (Number(b.memories) || 0) - (Number(a.memories) || 0));
      findIn.hidden = names.length <= 12;
      // the name chosen if it is still there, else the first person
      if (!names.some((n) => n.id === peopleSel.get(chatId))) {
        const first = names.find((n) => entKind(n.type) === "person") || names[0];
        if (first) peopleSel.set(chatId, first.id); else peopleSel.delete(chatId);
      }
      drawList();
      await drawProfile();
    };
    box.append(el("div", { class: "ac2-v3-plist" }, note.node, findIn, kinds.node, items), prof);
    load().catch(recordPluginError);
    // a write elsewhere reads it again, never over an editor that holds a change
    liveView(box, () => (memDirty(box) ? undefined : load()));
    return box;
  }

