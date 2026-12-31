  // Memories (9-4): the open chat's memories from the backend; a memory of
  // the chat's own turns can have its body and importance edited or be
  // deleted. A branch's memories from its parent are read only here.
  const KIND_TEXT = { event: "사건", fact: "사실", view: "주관 기억" };
  const MEM_PAGE = 30;
  // A memory as a card, with edit and delete for the chat's own memory.
  // A memory as a row: its body, who/what it is about, its kind; details
  // (effects, who knows) open under it, and editing and deleting happen in
  // place. A branch's memory read from its parent is read only.
  const KIND_TONE = { event: "blu", fact: "", view: "vio" };
  const ASPECT_TEXT = { belief: "믿음", memory: "회상", interpretation: "해석", emotion: "감정", motive: "동기", goal: "목표", intent: "의도" };
  const OUTCOME_TEXT = { attempt: "시도", success: "성공", partial: "일부 성공", failed: "실패", interrupted: "중단됨", cancelled: "취소됨" };
  const DIFFERS_TEXT = { yes: "사실과 달라요", no: "사실과 같아요", unknown: "사실과 같은지 몰라요" };
  const ROLE_TEXT = [["actor", "한 사람"], ["target", "받은 사람"], ["object", "물건"], ["place", "장소"], ["speaker", "말한 사람"], ["listener", "들은 사람"]];
  // the stored details of a memory as labelled lines, only those it has
  function memoryDetails(m) {
    const join = (v) => (Array.isArray(v) ? v : [v]).filter(Boolean).join(", ");
    const rows = [];
    const add = (label, v) => { if (v) rows.push([label, v]); };
    add("근거 원문", m.q ? "“" + m.q + "”" : "");
    // when it happened (C12): its own time, the time of the event it comes from, or a recorded date
    add("일어난 때", m.when ? m.when + ({ at: " (근거 사건의 때)", turn: " (기록된 날로 채움)" }[m.when_from] || "") : m.time);
    add("근거 사건", m.at);
    add("기록된 날", m.date);
    add("결과", OUTCOME_TEXT[m.outcome] || m.outcome);
    add("상황", m.setting);
    for (const [k, label] of ROLE_TEXT) add(label, m.roles && join(m.roles[k]));
    add("본 사람", join(m.seen_by));
    add("대상", join(m.to));
    add("범위", m.scope);
    add("조건", m.terms);
    add("상태", DUTY_TEXT[m.status] || m.status);
    if (m.basis) add("아는 경로", [m.basis.via, m.basis.from ? m.basis.from + "에게서" : "", m.basis.confidence ? "확신 " + m.basis.confidence : ""].filter(Boolean).join(", "));
    if (m.affect) add("감정의 세기", [m.affect.intensity, m.affect.persistence].filter(Boolean).join(", "));
    add("겉으로 드러냄", m.expressed);
    add("사실과 비교", DIFFERS_TEXT[m.differs] || m.differs);
    for (const e of m.effects || []) add("효과", [e.about, e.slot, [e.before, e.value].filter(Boolean).join(" → "), e.delta, e.status].filter(Boolean).join(" "));
    add("앎", (m.awareness || []).map((a) => ({ knows: "앎", unaware: "모름(비밀)", hide_from: "숨김", allow_to: "알려도 됨" }[a.kind] || a.kind) + ": " + a.who).join(", "));
    // importance stays Go's ranking input and is not shown (UI v2.2)
    return rows;
  }
  // an obligation's state: overdue is not judged before 2.6, so an open or
  // missed one reads as not yet kept
  const DUTY_TEXT = { open: "미이행", resumed: "미이행", missed: "미이행", fulfilled: "이행 완료" };
  // the memory 이번 턴 주입 asked to open in the list: { id, chatId, readOnly,
  // secret } as the row it was pressed on told them. The memories screen takes
  // it once when it opens; the graph hands its own to the list directly.
  let memoryJump = null;
  // whether a row holds something kept from someone, in any of the forms Go
  // tells it (list and delivery rows, graph records)
  const memorySecret = (m) => !!(m && (m.secret || m.is_secret || m.protected || m.mask_title || m.mask_editor
    || [m.unaware, m.hidden_from].some((x) => Array.isArray(x) && x.length)
    || (Array.isArray(m.awareness) && m.awareness.some((a) => a && (a.kind === "unaware" || a.kind === "hide_from")))));
  const jumpTo = (m, chatId) => ({ id: m.id, chatId, readOnly: !!m.inherited, secret: memorySecret(m) });
  // C18 flags as Go stores them (pin: put in first; mute: never put in)
  const HOLD_TEXT = { pin: "고정", mute: "억제" };
  const HOLD_DONE = { pin: "고정했어요. 다음 응답부터 예산 안에서 먼저 넣어요(지금 대화에 보이는 턴이나 새 값으로 바뀐 기억은 넣지 않아요). 이 턴을 다시 만들면 고정이 풀려요.",
    mute: "억제했어요. 다음 응답부터 이 기억은 넣지 않아요. 이 턴을 다시 만들면 억제가 풀려요.", "": "풀었어요. 다음 응답부터 평소처럼 골라요." };
  // a memory's body, turn and who, and its tags
  function memoryHead(m, pick) {
    const who = [m.owner ? m.owner + "의 기억" : "", m.about, m.slot].filter(Boolean).join(", ");
    const sub = m.kind === "view" ? ASPECT_TEXT[m.aspect] || m.aspect : m.mode;
    return el("div", { class: "ac2-top" }, pick || null,
      el("div", { class: "ac2-main" }, el("div", { class: "ac2-text" }, m.body),
        el("div", { class: "ac2-meta" }, [m.turn + "턴", who].filter(Boolean).join(", "))),
      el("div", { class: "ac2-tags" }, tag(KIND_TEXT[m.kind] || m.kind, KIND_TONE[m.kind]), sub ? tag(sub) : null, m.secret ? tag("비밀", "vio") : null, m.replaced ? tag("바뀐 값") : null, Array.isArray(m.changed) && m.changed.length ? tag("일부 바뀜: " + m.changed.join(", ")) : null, m.hold ? tag(HOLD_TEXT[m.hold] || m.hold, m.hold === "pin" ? "acc" : "warn") : null, m.inherited ? tag("물려받음") : null));
  }
  // One memory's own turn text and what it points to (C15), read from Go
  // only when asked; related records are one step away, a page at a time.
  const REF_TEXT = { at: "근거 사건", "basis.ref": "생각의 근거", scene: "장면", effects: "바뀐 값" };
  const REL_TEXT = { causes: "원인", condition_of: "조건", changes: "바꿈", fulfills: "이룸", recalls: "떠올림", contradicts: "어긋남", same_fact: "같은 사실" };
  const AWARE_TEXT = { knows: "앎", hide_from: "숨김", unaware: "모름(비밀)", allow_to: "알려도 됨" };
  const STATUS_TEXT = { missing: "기록 없음", deleted: "지워짐", out_of_scope: "이 채팅 범위 밖" };
  // 1.10 per-person awareness of one memory (GET /memory/detail's
  // awareness_edit): its own rows (direct, removable when editable), a row
  // to add one, and the boundaries it carries from other records (inherited,
  // read only, each opening its origin memory). Changes go as awareness_ops.
  const AWARE_KIND_TEXT = { unaware: "모름(비밀)", hide_from: "숨김", knows: "앎", allow_to: "허용" };
  const AWARE_REASON_TEXT = { secret_below: "비밀 아래 기록", was: "이전 값", basis: "생각의 근거", obligation: "약속/의무", object: "대상", retired: "물러난 기록" };
  function awarenessSection(chatId, m, first) {
    const wrap = el("div", { class: "ac2-field", style: "gap:8px" });
    const note = msgBox();
    const originSlot = el("div");
    let aw = first;
    const reread = async () => {
      const d = await bridge("/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1", { method: "GET" });
      if (d.ok && d.json && d.json.awareness_edit) { aw = d.json.awareness_edit; draw(); return true; }
      note.show(d.ok ? "인지 설정을 다시 읽지 못했어요." : errText(d), false);
      return false;
    };
    // the origin memory's detail, opened under this one
    const openOrigin = (originId, originTurn, originChat) => {
      if (!originTurn) return originSlot.replaceChildren(el("div", { class: "ac2-help" }, "원본 " + originId + "의 턴을 알 수 없어 열 수 없어요."));
      originSlot.replaceChildren(el("div", { class: "ac2-panel" },
        el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, "원본 " + originId + " (" + originTurn + "턴)"), sbtn("닫기", () => originSlot.replaceChildren())),
        evidenceBox(originChat || chatId, { id: originId, turn_id: originTurn }, true)));
    };
    let mine = false;
    const send = async (ops, label) => {
      if (writing) return note.show(mine ? "앞의 변경이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
      note.clear();
      mine = true;
      let r;
      try { r = await oneWrite(() => bridge("/v2/memories/edit", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id, awareness_ops: ops }) }), null, note.node); } finally { mine = false; }
      if (!r.ok) {
        const origin = r.json && r.json.origin_id;
        note.show(errText(r) + (origin ? " (원본 " + origin + ")" : ""), false);
        if (origin) {
          const row = ((aw && aw.inherited) || []).find((x) => x.origin_id === origin);
          openOrigin(origin, row && row.origin_turn, row && row.origin_chat);
        }
        if (r.code === "bad_awareness_op") await reread(); // changed meanwhile
        return;
      }
      // the change was saved: told even when the list could not be read again
      if (await reread()) note.show(label, true);
      else note.show(label + " (바뀐 목록은 다시 읽지 못했어요. 새로고침해 주세요.)", true);
    };
    // which entry a confirmation is about (1.11 A5)
    const awareName = (personId, kind) => {
      const p = ((aw && aw.known_people) || []).find((x) => x.id === personId) || ((aw && aw.direct) || []).find((x) => x.person_id === personId);
      return ((p && p.name) || personId) + ", " + (AWARE_KIND_TEXT[kind] || kind);
    };
    const draw = () => {
      const canEdit = !!(aw && aw.editable);
      const direct = (aw && aw.direct) || [];
      const inherited = (aw && aw.inherited) || [];
      const people = (aw && aw.known_people) || [];
      const chip = (text, tone, extra, icon) => el("span", { class: "ac2-tag", "data-tone": tone, style: "display:inline-flex;align-items:center;gap:6px;white-space:normal" }, icon || null, text, ...nodes(...(extra || [])));
      const directChips = direct.map((row) => {
        const target = String(row.target || "");
        const suffix = target.includes(".") ? target.slice(target.indexOf(".")) : "";
        const text = (row.name || row.person_id) + ", " + (AWARE_KIND_TEXT[row.kind] || row.kind) + suffix + (row.manual ? ", 직접 추가" : "") + (!row.editable && row.origin_turn ? ", " + row.origin_turn + "턴 기록" : "");
        const x = row.editable && canEdit ? el("button", { type: "button", class: "ac2-sbtn ac2-awbtn", "aria-label": (row.name || row.person_id) + " " + (AWARE_KIND_TEXT[row.kind] || row.kind) + " 지우기",
          on: { click: () => send([{ op: "remove", target, kind: row.kind, person_id: row.person_id }], "인지 설정을 지웠어요 (" + awareName(row.person_id, row.kind) + "). 다음 응답부터 적용돼요.") } }, "×") : null;
        return chip(text, row.kind === "knows" || row.kind === "allow_to" ? "acc" : "vio", [x]);
      });
      let addRow = null;
      if (canEdit) {
        const who = el("select", { "aria-label": "인물" }, el("option", { value: "" }, "인물 고르기"), ...people.map((p) => el("option", { value: p.id }, p.name || p.id)));
        const kind = el("select", { "aria-label": "인지 종류" }, ...["unaware", "hide_from", "knows"].map((k) => el("option", { value: k }, AWARE_KIND_TEXT[k])));
        addRow = el("div", { class: "ac2-acts" }, el("span", { class: "ac2-help" }, "인물 추가"), who, kind, sbtn("+ 추가", () => {
          if (!who.value) return note.show("인물을 골라 주세요.", false);
          return send([{ op: "add", kind: kind.value, person_id: who.value }], "인지 설정을 더했어요 (" + awareName(who.value, kind.value) + "). 다음 응답부터 적용돼요.");
        }));
      }
      const inheritedChips = inherited.map((row) => chip((row.name || row.person_id) + ", " + (AWARE_KIND_TEXT[row.kind] || row.kind) + ", " + (AWARE_REASON_TEXT[row.reason] || row.reason || ""), "gray",
        [row.origin_id ? el("button", { type: "button", class: "ac2-sbtn ac2-awbtn", on: { click: () => openOrigin(row.origin_id, row.origin_turn, row.origin_chat) } },
          "원본 " + row.origin_id + (row.origin_turn ? " (T" + row.origin_turn + ")" : "")) : null], iconSvg("lock")));
      wrap.replaceChildren(...nodes(
        el("div", { class: "ac2-label" }, "인지 설정 (직접 지정)"),
        directChips.length ? el("div", { class: "ac2-tags" }, ...directChips) : el("div", { class: "ac2-help" }, "직접 설정된 인물이 없어요."),
        canEdit ? null : el("div", { class: "ac2-help" }, "이 기억은 여기서 인지 설정을 고칠 수 없어요 (물려받은 기억이거나 다른 턴의 기록)."),
        addRow,
        inherited.length ? el("div", { class: "ac2-label" }, "보호 경계 (물려받음, 읽기 전용)") : null,
        inherited.length ? el("div", { class: "ac2-tags" }, ...inheritedChips) : null,
        inherited.length ? el("div", { class: "ac2-help" }, "다른 기록에서 따라온 경계라 여기서 지울 수 없어요. 원본 기억에서 고쳐 주세요.") : null,
        note.node, originSlot));
    };
    draw();
    return wrap;
  }
  // o.aware(awareness_edit): the caller draws who knows it in a part of its own
  function spoilerDetail(path) {
    const content = el("div", { class: "ac2-field", role: "status" });
    const reveal = sbtn("스포일러 임시 펼치기", async () => {
      const generation = settingsGeneration;
      reveal.disabled = true;
      try {
        const r = await bridge(path + "&unmask_spoiler=1", { method: "GET" });
        if (!content.isConnected || generation !== settingsGeneration) return;
        const memory = r.ok && !r.json?.spoiler_masked ? r.json?.memory : null;
        content.replaceChildren(...(typeof memory?.body === "string" ? [el("div", { class: "ac2-text" }, memory.body)]
          : [setHelp(r.ok ? "기억 내용을 펼치지 못했어요." : errText(r)), reveal]));
      } finally { reveal.disabled = false; }
    });
    content.append(el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "배역 기준으로 가려진 기억이에요."), el("div", { class: "ac2-acts" }, reveal));
    return content;
  }
  function evidenceBox(chatId, m, withBody, o) {
    const head = el("div", { class: "ac2-field" });
    const list = el("div", { class: "ac2-list" });
    const more = el("div", { class: "ac2-row" });
    const path = "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=20";
    let cursor = "", first = true;
    const load = async () => {
      more.replaceChildren();
      const r = await bridge(path + (cursor ? "&cursor=" + encodeURIComponent(cursor) : ""), { method: "GET" });
      if (!r.ok) {
        const why = r.code === "memory_not_found" ? "이 기억을 찾지 못했어요. 지워졌거나 이 채팅 범위 밖이에요." : r.code === "store_failed" ? "원문과 근거를 읽지 못했어요." : errText(r);
        more.append(el("span", { class: "ac2-help" }, why), sbtn("다시 시도", load));
        return;
      }
      const d = r.json, name = (x) => (d.labels && d.labels[x]) || x;
      if (d.spoiler_masked === true) {
        head.replaceChildren(spoilerDetail(path));
        list.replaceChildren();
        box.spoilerMasked = true;
        if (o?.masked) o.masked();
        return;
      }
      if (o?.unmasked) o.unmasked();
      if (first) {
        first = false;
        const src = d.source || {};
        head.append(...nodes(
          // an origin memory opened from an inherited boundary shows its body
          withBody && d.memory && typeof d.memory.body === "string" ? el("div", { class: "ac2-text" }, d.memory.body) : null,
          // the place in this chat and where it was made are told apart: an
          // inherited memory was made in the parent chat
          el("div", { class: "ac2-help" }, d.inherited ? "이 채팅 " + d.turn + "턴 자리, 부모 채팅의 기록에서 물려받음" : d.turn + "턴에서 만든 기억"),
          ...(src.members || []).map((x) => el("div", {}, el("div", { class: "ac2-label" }, "입력"), el("div", { class: "ac2-pre" }, x.data))),
          ...(src.responses || []).map((x) => el("div", {}, el("div", { class: "ac2-label" }, "응답"), el("div", { class: "ac2-pre" }, x.data))),
          // 1.10 who knows it, per person (direct and inherited)
          d.awareness_edit && !(o && o.aware) ? awarenessSection(chatId, m, d.awareness_edit) : null,
          el("div", { class: "ac2-label" }, "가리키는 기록")));
        if (d.awareness_edit && o && o.aware) o.aware(d.awareness_edit);
      }
      for (const x of d.related || []) {
        let what = "";
        if (x.status !== "available") what = STATUS_TEXT[x.status] || x.status;
        else if (x.memory) what = x.memory.body || "";
        else if (x.effect) what = [x.effect.slot, [x.effect.before, x.effect.value].filter((v) => v != null && v !== "").join(" → ")].filter(Boolean).join(": ");
        else if (x.link) what = (REL_TEXT[x.link.rel] || x.link.rel) + ", " + x.link.from + " → " + x.link.to +
          (x.endpoints || []).filter((e) => e.status !== "available").map((e) => " (" + e.id + " " + (STATUS_TEXT[e.status] || e.status) + ")").join("");
        else if (x.awareness) what = name(x.awareness.who) + " " + (AWARE_TEXT[x.awareness.kind] || x.awareness.kind);
        const label = x.kind === "link" ? "연결" : x.kind === "awareness" ? "누가 아는가" : REF_TEXT[x.field] || (/^(effects\.\d+\.)?was\./.test(x.field || "") ? "이전 값" : x.field || x.kind);
        list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main" }, el("span", { class: "ac2-help" }, label + ", " + x.id + ", "), what), x.secret ? tag("비밀", "vio") : null)));
      }
      if (!list.children.length) list.append(el("div", { class: "ac2-help" }, "가리키는 기록이 없어요."));
      if (d.next_cursor != null) { cursor = d.next_cursor; more.append(sbtn("더 보기", load)); }
    };
    const box = el("div", { class: "ac2-panel" }, head, list, more);
    load();
    return box;
  }
  // jump: set on the one card another screen asked to open
  function memoryCard(chatId, m, pick, beforeDelete, jump) {
    const item = el("div", { class: "ac2-item" });
    const slot = el("div");
    const readOnly = !!m.inherited || !!(jump && jump.readOnly);
    let detail = false;
    const draw = () => {
      const rows = memoryDetails(m);
      item.replaceChildren(...nodes(
        memoryHead(m, pick),
        el("div", { class: "ac2-acts" },
          rows.length ? sbtn(detail ? "자세히 닫기" : "자세히", () => { detail = !detail; draw(); }) : null,
          m.turn_id ? sbtn(evidence ? "원문/근거 닫기" : "원문/근거", () => { folded = null; evidence = evidence ? null : evidenceBox(chatId, m); draw(); }) : null,
          readOnly ? null : sbtn("수정", edit),
          readOnly ? null : sbtn(m.hold === "pin" ? "고정 풀기" : "고정", () => holdIt(m.hold === "pin" ? "" : "pin")),
          readOnly ? null : sbtn(m.hold === "mute" ? "억제 풀기" : "억제", () => holdIt(m.hold === "mute" ? "" : "mute")),
          readOnly ? null : sbtn("삭제", remove, "ac2-danger")),
        detail ? el("div", { class: "ac2-panel" }, ...rows.map(([label, v]) => el("div", {}, el("span", { class: "ac2-help" }, label + ", "), v))) : null,
        folded, evidence, slot));
    };
    let evidence = null, folded = null;
    // C18: one flag at a time, written like any other change
    const holdIt = async (hold) => {
      if (writing) { if (!slot.children.length) slot.replaceChildren(el("div", { class: "ac2-help" }, BUSY_TEXT)); return; }
      const note = msgBox();
      slot.replaceChildren(note.node);
      const r = await oneWrite(() => bridge("/v2/memories/hold", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id, hold }) }), null, note.node);
      if (!r.ok) return note.show(errText(r), false);
      m.hold = hold;
      if (!item.isConnected) return refreshShown(); // the list was drawn again meanwhile
      draw();
      note.show(HOLD_DONE[hold], true);
    };
    const edit = () => {
      if (writing) { if (!slot.children.length) slot.replaceChildren(el("div", { class: "ac2-help" }, BUSY_TEXT)); return; }
      const text = el("textarea", { class: "ac2-area ac2-wide", rows: "3", "aria-label": "기억 내용" });
      text.value = m.body;
      // what the editor showed: only what the user changes from it is sent, so
      // a card drawn before another save ended cannot write old values back
      let bodyWas = text.value, sent = false, mine = false;
      const note = msgBox();
      // more of the record (C16): the stored values by ID, read when editing
      // opens; only fields the user changed are sent, an emptied one clears
      const more = el("div", { class: "ac2-field" });
      const fields = [];
      if (m.turn_id && !m.inherited) (async () => {
        const namesRead = bridge("/v2/names?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
        const d = await bridge("/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + m.turn_id + "&id=" + encodeURIComponent(m.id) + "&limit=1", { method: "GET" });
        // show the stored body unless the user already typed
        // a read answered after this editor already saved is older than that save
        if (d.ok && d.json.memory && !sent) {
          const raw = d.json.memory;
          if (text.value === bodyWas && typeof raw.body === "string") text.value = bodyWas = m.body = raw.body;
        }
        const ns = await namesRead;
        if (!d.ok || !ns.ok) { more.replaceChildren(el("div", { class: "ac2-help" }, "다른 칸은 읽지 못해 내용만 고칠 수 있어요.")); return; }
        const raw = d.json.memory || {}, names = (ns.json.names || []).filter((n) => !n.inherited || raw.about === n.id || raw.owner === n.id);
        const nameField = (key, label) => {
          const shown = Object.fromEntries(names.map((n) => [n.id, n.name]));
          if (raw[key] && !shown[raw[key]]) shown[raw[key]] = (d.json.labels && d.json.labels[raw[key]]) || raw[key];
          const s = el("select", { "aria-label": label }, el("option", { value: "" }, "없음"), ...Object.entries(shown).map(([id, name]) => el("option", { value: id }, name)));
          s.value = raw[key] || "";
          fields.push([key, s, raw[key] || "", shown]);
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
      })();
      const saveIt = async () => {
        if (writing) return note.show(mine ? "앞의 저장이 끝난 뒤 다시 눌러 주세요." : BUSY_TEXT, false);
        note.clear();
        const req = { chat_id: chatId, id: m.id };
        if (text.value !== bodyWas) req.body = text.value;
        const changed = fields.filter(([, input, was]) => input.value !== was).map((f) => [f, f[1].value]);
        if (changed.length) req.patch = Object.fromEntries(changed.map(([f, value]) => [f[0], value]));
        if (req.body === undefined && !req.patch) return draw(); // nothing changed
        sent = mine = true;
        let r;
        try { r = await oneWrite(() => bridge("/v2/memories/edit", { method: "POST", body: JSON.stringify(req) }), null, note.node); } finally { mine = false; }
        if (!r.ok) return note.show(errText(r), false);
        if (req.body !== undefined) { m.body = req.body.trim(); bodyWas = req.body; }
        // a name field shows its name, as the list does; the list's grouping follows on its next read
        for (const [f, sent] of changed) {
          const [key, , , shown] = f;
          m[key] = shown ? (sent ? shown[sent] || sent : "") : sent;
          f[2] = sent; // the next save in this editor compares with what was saved
        }
        if (item.isConnected) draw(); else await refreshShown(); // the list was drawn again meanwhile
      };
      slot.replaceChildren(el("div", { class: "ac2-panel ac2-editing" },
        el("label", { class: "ac2-help" }, "기억 내용"), text,
        more,
        el("div", { class: "ac2-help" }, "저장하면 다음 응답부터 고친 내용이 들어가요. 효과 값과 비밀 정보, 원래 근거는 그대로예요. 이 채팅에서 갈라진 분기 채팅도 이 기억을 함께 읽어요."),
        note.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: saveIt } }, "저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? note.show("저장이 끝난 뒤 닫을 수 있어요.", false) : slot.replaceChildren()) } }, "취소"))));
    };
    const remove = () => askHere(slot, "이 기억을 지울까요? 다음 응답부터 넣지 않아요. 효과와 비밀 정보도 함께 지워지고, 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 이 턴의 마지막 기억이면 그 턴은 다시 만들어요.", "삭제", async () => {
      const onDeleted = beforeDelete && beforeDelete();
      const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: m.id }) });
      if (r.ok) {
        const remade = (r.json && r.json.remade) || [];
        if (!item.isConnected) await refreshShown(); // the list was drawn again meanwhile
        else if (onDeleted) await onDeleted(m, item, remade);
        else if (remade.length) item.replaceChildren(el("div", { class: "ac2-msg ac2-ok" }, remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요."));
        else item.remove();
      }
      return r;
    });
    draw();
    item.setAttribute("data-memory-id", String(m.id));
    // opened from the relationship graph or 이번 턴 주입: its editor (its source and
    // evidence for a memory read from the parent chat), scrolled into view.
    // Asked for as the parent chat's, it is never edited, whichever chat's
    // list it was found in; and with the veil on, a secret one's source stays
    // folded until the reader opens it.
    if (jump) {
      if (!readOnly) edit();
      else if (m.turn_id && graphMask && (jump.secret || memorySecret(m))) { folded = el("div", { class: "ac2-help" }, "비밀 기억이라 원문과 근거를 접어 두었어요. 보려면 ‘원문/근거’를 눌러 주세요."); draw(); }
      else if (m.turn_id) { evidence = evidenceBox(chatId, m); draw(); }
      setTimeout(() => { try { if (item.isConnected && item.scrollIntoView) item.scrollIntoView({ block: "center" }); } catch (_) {} }, 0);
    }
    return item;
  }

  // The memories screen: the chat in view in three parts (기억 목록, 대화 원문,
  // 관계도). The earlier sub keys still draw what they drew (names, body and
  // the cold start), now also reached from 인물과 신체 and 채팅.
  let memorySub = "list";
  // the words the top bar's search opens the memory list with (taken once)
  let memoryFind = "";
  // This turn ("이번 턴": in the settings, not on the chat
  // screen): what the backend put in the chat's last request, in the order
  // it went, and how the previous turn's memory is going. All of it is
  // Go's record (/injection), kept while the backend runs.
  function givenRow(m, chatId) {
    const item = el("div", { class: "ac2-item" });
    const rows = memoryDetails(m);
    let open = false;
    // the memory itself, in the memories list: its editor, or what it came
    // from when it is the parent chat's (not edited here)
    const toMemory = () => { if (!screenGo) return undefined; memoryJump = jumpTo(m, chatId); memoryKind = ""; memorySub = "list"; return screenGo("memories"); };
    const draw = () => item.replaceChildren(...nodes(memoryHead(m),
      rows.length || m.id ? el("div", { class: "ac2-acts" }, ...nodes(rows.length ? sbtn(open ? "자세히 닫기" : "자세히", () => { open = !open; draw(); }) : null,
        m.id ? sbtn(m.inherited ? "기억에서 보기" : "기억에서 수정", toMemory) : null)) : null,
      open ? el("div", { class: "ac2-panel" }, ...rows.map(([label, v]) => el("div", {}, el("span", { class: "ac2-help" }, label + ", "), v))) : null));
    draw();
    return item;
  }
  // a body line put in beside the memories (Go's delivery.body_lines): a
  // state, not a memory, read in Korean with the line as sent behind 원문 보기
  const GIVEN_BODY_KIND = { body_fact: ["신체 상태", "ok", "신체 상태 (기억 아님)"], body_tendency: ["몸 변화 성향", "warn", "몸 변화 성향 (기억 아님)"], body_note: ["신체 안내", "", "신체 안내 (기억 아님)"] };
  // Only Go's payload (the bracketed clause after the person) is read: the
  // line itself carries the display name, which may hold any text, so it is
  // never parsed and is shown as it is when the payload cannot be read.
  // the one note Go writes while the latest reply is unread (lines.go), matched whole
  const BODY_PENDING_LINE = "- body note: the latest reply is not read yet; the days it moved on and the body events in it are not counted in these lines, so follow the reply where they differ";
  function givenBodyRow(b) {
    const item = el("div", { class: "ac2-item" });
    const ok = b && typeof b === "object";
    const raw = ok && typeof b.line === "string" ? b.line : "";
    const person = ok && typeof b.person === "string" ? b.person : "";
    const payload = ok && typeof b.payload === "string" ? b.payload.trim() : "";
    const kind = ok && Object.prototype.hasOwnProperty.call(GIVEN_BODY_KIND, b.kind) ? b.kind : "body_fact";
    const [badge, tone, kindText] = GIVEN_BODY_KIND[kind];
    const summary = [], tags = [tag(badge, tone)];
    if (kind === "body_note") summary.push(el("div", { class: "ac2-text" }, raw === BODY_PENDING_LINE
      ? "직전 응답의 신체 변화는 아직 반영 전이에요. 최신 응답의 날짜나 사건이 다르면 응답을 따르세요." : raw));
    else if (kind === "body_tendency") {
      const t = payload.startsWith("[felt by her") ? bodyTendencyParse("- body tendency _ " + payload) : null;
      if (!t || !(t.phase || t.groups.length)) summary.push(el("div", { class: "ac2-text" }, raw));
      else {
        const stage = bodyStageKo(t.phase, true);
        if (stage) summary.push(el("div", { class: "ac2-text" }, stage));
        summary.push(...t.groups.map((g) => el("div", {}, g.label ? el("span", { class: "ac2-help" }, g.label + " ") : null,
          el("div", { class: "ac2-tags" }, ...g.words.map(bodyWordChip)))));
        if (t.causeUnknown) summary.push(el("div", { class: "ac2-help" }, "본인은 변화만 느끼고, 임신 때문인지는 아무도 몰라요."));
        if (t.hideFrom) summary.push(el("div", { class: "ac2-help" }, "임신 변화를 숨길 상대: " + t.hideFrom));
        if (t.note) summary.push(el("div", { class: "ac2-help" }, t.note));
      }
    } else {
      // the person is passed apart, never put into the line, so a name can
      // neither change the flags nor move a birth line's clauses
      const facts = payload.startsWith("[") ? bodyFactsParse(["- body _ " + payload], null, person) : null;
      if (!facts || !(facts.parsed && (facts.phase || facts.rows.length > 0))) summary.push(el("div", { class: "ac2-text" }, raw));
      else {
        // the headline: the phase, else the first row that is not 공개 여부;
        // with neither, every row is shown and no empty headline is drawn
        const lead = facts.phase ? -1 : facts.rows.findIndex(([k]) => k !== "공개 여부");
        const head = facts.phase ? BODY_PHASE_KO[facts.phase] || facts.phase : lead >= 0 ? facts.rows[lead][0] + ": " + facts.rows[lead][1] : "";
        const rest = facts.rows.filter((_, i) => i !== lead);
        if (head) summary.push(el("div", { class: "ac2-text" }, head));
        if (rest.length || facts.notes.length) summary.push(el("div", { class: "ac2-panel" }, ...rest.map(([k, val]) => line(k, val)), ...facts.notes.map((n) => el("div", { class: "ac2-help" }, n))));
        tags.push(...facts.tags.map(([t, tn]) => tag(t, tn)));
      }
    }
    const meta = [person, kindText].filter(Boolean).join(", ");
    let open = false;
    const draw = () => item.replaceChildren(...nodes(
      el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, ...summary, el("div", { class: "ac2-meta" }, meta)), el("div", { class: "ac2-tags" }, ...tags)),
      el("div", { class: "ac2-acts" }, sbtn(open ? "원문 닫기" : "원문 보기", () => { open = !open; draw(); })),
      open ? el("div", { class: "ac2-panel ac2-pre" }, raw) : null));
    draw();
    return item;
  }
  const GEN_TAG_TONE = { acc: "acc", warn: "warn", bad: "bad" };
  // a row whose text is kept from someone: while the veil (비밀 가리기) is on
  // its text is not put on the page until the reader asks for it
  function veiledRow(secret, label, make) {
    if (!secret || !graphMask) return make();
    const item = el("div", { class: "ac2-item" });
    item.append(el("div", { class: "ac2-top", style: "align-items:center" },
      el("div", { class: "ac2-main ac2-v3-masked" }, iconSvg("lock"), label + " (가려 둠)"),
      sbtn("보기", () => item.replaceWith(make()))));
    return item;
  }
  // a body line Go marked as kept from someone (lines.go, tendency.go)
  const bodyLineSecret = (b) => !!b && /hide from|unaware/.test(String(b.payload || b.line || ""));
  // why each record went in (Go's reason per candidate), counted over one
  // delivery's stored trace: read when shown, at most WHY_PAGES pages of 100
  const WHY_PAGES = 10;
  function recordWhy(chatId, id) {
    const rows = el("div", { class: "ac2-v3-why" });
    const note = el("div", { class: "ac2-help" }, "읽는 중...");
    const box = el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "왜 골랐나요")), rows, note);
    (async () => {
      const counts = new Map();
      let cursor = 0, taken = 0, total = 0, pages = 0, whole = true;
      for (;;) {
        const r = await bridge("/v2/deliveries/candidates?chat_id=" + encodeURIComponent(chatId) + "&delivery_id=" + id + "&row_cursor=" + cursor + "&row_limit=100", { method: "GET" });
        if (!r.ok) { note.textContent = r.code === "store_failed" ? "고른 과정 기록을 읽지 못했어요." : errText(r); return; }
        const d = r.json.delivery;
        total = d.row_total;
        for (const t of d.trace || []) {
          if (t.result !== "taken") continue;
          taken++;
          const why = t.hold === "pin" ? "늘 넣기로 한 기억" : t.why === "secret" || (!t.why && t.secret) ? "비밀 기억 (등수 순)" : WHY_TEXT[t.why] || t.why || "이유 기록 없음";
          counts.set(why, (counts.get(why) || 0) + 1);
        }
        if (d.next_cursor == null) break;
        if (++pages >= WHY_PAGES) { whole = false; break; }
        cursor = d.next_cursor;
      }
      const list = [...counts].sort((a, b) => b[1] - a[1]);
      rows.replaceChildren(...list.flatMap(([why, n]) => [el("span", {}, why), el("b", { class: "ac2-num" }, n + "개"),
        el("div", { class: "ac2-meter", "aria-hidden": "true" }, el("i", { style: "width:" + Math.round(100 * n / taken) + "%" }))]));
      note.textContent = taken ? "후보 " + total + "개 가운데 " + taken + "개를 넣었어요." + (whole ? "" : " 후보가 많아 앞의 " + (WHY_PAGES * 100) + "개만 셌어요.") : "넣은 후보 기록이 없어요.";
    })().catch(recordPluginError);
    return box;
  }
  // 지난 답들: the deliveries Go keeps for this chat (the latest 50), newest
  // first; one opens to how its records were chosen
  function recordPast(chatId) {
    const list = el("div", { class: "ac2-list" });
    const note = el("div", { class: "ac2-help" }, "읽는 중...");
    const box = el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "지난 답들")), note, list);
    (async () => {
      const r = await bridge("/v2/memories/trace?chat_id=" + encodeURIComponent(chatId) + "&view=index", { method: "GET" });
      if (!r.ok) { note.textContent = errText(r); return; }
      const rows = Array.isArray(r.json && r.json.deliveries) ? r.json.deliveries.filter(Boolean) : [];
      note.textContent = rows.length ? "최근 " + rows.length + "번의 답이에요 (백엔드는 최근 50번을 남겨요). 누르면 그때 고른 과정을 볼 수 있어요." : "아직 남은 기록이 없어요.";
      for (const d of rows) {
        const detail = el("div");
        let open = false;
        const head = el("button", { type: "button", class: "ac2-v3-hist", "aria-expanded": "false" },
          el("span", {}, el("b", {}, (d.locator && d.locator.turn ? d.locator.turn + "턴" : "#" + d.id) + " 답"), el("span", { class: "ac2-help" }, " " + (d.at ? new Date(d.at).toLocaleString() : ""))),
          tag("기억 " + (d.items ?? 0) + "개", d.items ? "acc" : ""),
          el("span", { class: "ac2-help ac2-num" }, "일반 " + (d.chars ?? 0) + " / " + (d.chars_max ?? 0) + "자, 비밀 " + (d.secret_chars ?? 0) + " / " + (d.secret_max ?? 0) + "자"));
        head.addEventListener("click", () => {
          open = !open;
          head.setAttribute("aria-expanded", String(open));
          if (!open) { detail.replaceChildren(); return; }
          const trace = pickedBox(chatId, d.id);
          detail.replaceChildren(el("div", { class: "ac2-panel" }, line("그때 본 후보", (d.row_total ?? d.candidates ?? 0) + "개"), trace));
          trace.open = true;
        });
        list.append(el("div", { class: "ac2-item" }, head, detail));
      }
    })().catch(recordPluginError);
    return box;
  }
  // 자세한 기록 (UI v3, the earlier 이번 턴 주입): what the chat's last answer
  // was given, in four parts. 한눈에 holds the sizes against their ceilings
  // and, folded, the times, the cache and the backend's running state.
  let recordSub = "glance";
  const RECORD_SUBS = [["glance", "한눈에"], ["picked", "고른 과정"], ["sent", "보낸 글"], ["past", "지난 답들"]];
  async function turnTab(body) {
    const msg = msgBox();
    const chatId = (await chatInView()).id;
    if (!chatId) { body.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
    // only the latest read of this pane draws
    const mine = body.recordRead = (body.recordRead || 0) + 1;
    const current = () => body.recordRead === mine && (!body.screenCurrent || body.screenCurrent());
    const refresh = sbtn("새로고침", async () => { body.replaceChildren(); await turnTab(body); });
    const tabs = el("div", { class: "ac2-seg", role: "group", "aria-label": "자세한 기록 갈래" });
    const holder = el("div", { class: "ac2-section" });
    // a part is made when first shown and kept while this record is
    const views = {}, made = {};
    const show = (k) => {
      if (!views[k]) k = "glance";
      recordSub = k;
      tabs.replaceChildren(...RECORD_SUBS.map(([key, label]) => el("button", { type: "button", "aria-pressed": String(key === k), on: { click: () => show(key) } }, label)));
      if (!made[k]) made[k] = el("div", { class: "ac2-section" }, ...nodes(...views[k]()));
      holder.replaceChildren(made[k]);
    };
    // 걸린 시간과 캐시: this request's own numbers first (lead), then the
    // backend's running state (the five steps, memory, the cache monitor,
    // turns waiting or failed), read when the fold is opened
    const opsFold = (...lead) => {
      const ops = el("div", { class: "ac2-section" });
      ops.screenCurrent = current;
      let started = false;
      const fold = dashFold("timing", "걸린 시간과 캐시 보기", ...nodes(...lead),
        el("div", { class: "ac2-row" }, sbtn("캐시 모니터 설정 열기 (분량과 자리)", () => screenGo && screenGo("delivery"))), ops);
      const load = () => { if (!fold.open || started) return; started = true; statusTab(ops).catch(recordPluginError); };
      fold.addEventListener("toggle", load);
      load();
      return fold;
    };
    views.past = () => [recordPast(chatId)];
    body.append(el("div", { class: "ac2-v3-pagehead" },
      el("div", {}, el("h1", {}, "자세한 기록"), el("div", { class: "ac2-help" }, "이번 답에 무엇을 왜 넣었는지 그대로 보여 줘요.")), tabs), holder, el("div", { class: "ac2-row" }, refresh), msg.node);
    const r = await bridge("/v2/deliveries/latest?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
    if (!current()) return;
    if (!r.ok) {
      views.glance = views.picked = views.sent = () => [el("div", { class: "ac2-msg ac2-err" }, errText(r))];
      return show(recordSub);
    }
    const v = r.json.delivery, g = v.generation;
    let genBox = null;
    if (g) {
      const [text, tone] = HUD_GEN[g.state] || [HUD_STATE[g.state] || g.state, "gray"];
      const bits = [g.state === "done" && g.count != null ? g.count + "개 만듦" : "", g.elapsed_ms != null ? (g.elapsed_ms / 1000).toFixed(1) + "초" : "", g.detail ? WARNING_TEXT[g.detail] || g.detail : ""].filter(Boolean);
      genBox = el("div", { class: "ac2-box" }, el("div", { class: "ac2-top", style: "align-items:center" },
        el("div", { class: "ac2-main" }, el("div", { class: "ac2-label" }, "직전 " + g.turn + "턴 기억 만들기"), bits.length ? el("div", { class: "ac2-meta" }, bits.join(", ")) : null),
        tag(text.replace(/^직전 턴 /, ""), GEN_TAG_TONE[tone])),
        g.next_at ? el("div", { class: "ac2-help" }, "다음 시도 " + clock(g.next_at) + ", 대화는 그대로 이어져요.") : null);
    }
    if (v.none) {
      views.glance = () => [el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "넣은 기억"),
        el("div", { class: "ac2-help" }, "백엔드가 켜진 뒤 이 채팅에서 아직 기억을 넣지 않았어요. 다음 응답을 받으면 여기에 보여요.")), genBox, opsFold()];
      views.picked = views.sent = () => [el("div", { class: "ac2-v3-empty" }, "아직 넣은 기억이 없어 보여 줄 기록이 없어요.")];
      return show(recordSub);
    }
    const mems = v.memories || [];
    // four ceilings kept apart (Go's): general, secret, body facts, tendencies
    const ceil = r.json.ceilings || {};
    const fc = r.json.feature_ceilings || {};
    const FEATURE_TEXT = { wide_general_candidate_chars: "전처리 일반 후보 (자)", wide_secret_candidate_chars: "전처리 비밀 후보 (자)", decision_context_turns: "판정 모델이 읽는 턴", decision_concurrency: "판정 동시 요청", deadline_seconds: "전처리 제한 시간 (초)" };
    const featureBox = fc.narrative != null || fc.preprocessing ? el("details", { class: "ac2-box" }, el("summary", { class: "ac2-label" }, "전처리와 서사 가이드 예산"),
      fc.narrative != null ? line("서사 가이드 상한 (자)", fc.narrative) : null,
      ...Object.entries(fc.preprocessing || {}).map(([k, n]) => line(FEATURE_TEXT[k] || k, n))) : null;
    const cm = r.json.cache_monitor;
    const usage = cm && cm.usage;
    const cacheBox = cm ? el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "이 요청의 캐시"),
      line("실측 사용량", USAGE_STATUS_TEXT[cm.usage_status] || cm.usage_status || "꺼짐"),
      line("캐시된 입력 / 전체 입력", usageTokensText(usage, cm.cache_cost)),
      ...cacheCostText(cm.cache_cost).slice(1).map((l) => el("div", { class: "ac2-help" }, l)),
      cm.guard ? line(CACHE_ESTIMATE_TITLE, cacheGuardText(cm.guard).label) : null,
      cm.guard && cm.guard.prefix_match_pct != null ? line("기억을 넣기 전 앞부분 일치율", Math.round(cm.guard.prefix_match_pct) + "%") : null,
      ...wireLines(cm.guard).map(([label, text]) => line(label, text)),
      cm.guard && cm.guard.wire_prefix_pct != null ? el("div", { class: "ac2-help" }, "실제 전송 값은 이 요청 바로 앞에 보낸 요청에서 잰 거예요.") : null,
      cm.system_hoist_risk ? el("div", { class: "ac2-warn" }, CACHE_REASON.pocketrisu_system_hoisted) : null,
      el("div", { class: "ac2-help" }, "넣은 자리만으로 캐시 적중을 판단하지 않아요.")) : null;
    // UI v2.2: the ceilings as cards (used / ceiling, what is left), then the
    // memories put in beside this request's summary
    const cap = (label, used, max, tone) => {
      const u = Number(used) || 0, m = Number(max) || 0;
      const pct = m > 0 ? Math.min(100, Math.round((u / m) * 100)) : 0;
      const left = m >= u ? "여유 " + (m - u).toLocaleString("en-US") + "자" : (u - m).toLocaleString("en-US") + "자 초과";
      return el("section", { class: "ac2-cap" },
        el("div", { class: "ac2-kv" }, el("b", {}, label), el("small", { class: m >= u ? "ac2-t-ok" : "ac2-t-warn" }, left)),
        el("div", { class: "ac2-big" }, u.toLocaleString("en-US"), el("small", { class: "ac2-t-mute", style: "font-size:14px;font-weight:500" }, "/ " + m.toLocaleString("en-US") + "자")),
        el("div", { class: "ac2-meter", role: "img", "aria-label": label + " " + pct + "%" }, el("i", { style: "width:" + pct + "%", ...(tone ? { "data-tone": tone } : {}) })));
    };
    // the narrative guide has a ceiling of its own, shown only when it ran
    const narr = v.narrative && (v.narrative.level || v.narrative.guide) ? v.narrative : null;
    const caps = el("div", { class: "ac2-caps" },
      cap("일반 기억", v.chars, ceil.general ?? v.chars_max), cap("비밀", v.secret_chars, ceil.secret ?? v.secret_max, "vio"),
      ...(ceil.body != null ? [cap("몸 상태", v.body_fact_chars ?? 0, ceil.body, "ok")] : []),
      ...(ceil.tendency != null ? [cap("몸 변화 성향", v.tendency_chars ?? 0, ceil.tendency, "warn")] : []),
      ...(narr ? [cap("서사 가이드", narr.chars ?? 0, narr.chars_max ?? fc.narrative ?? 0)] : []));
    // the memories put in, filtered by kind on this screen only
    // the body lines went in after the memories, in this order (not memories)
    const bodyLines = Array.isArray(v.body_lines) ? v.body_lines : [];
    // a read error leaves mems empty while Go still put v.items memories in
    const hadMems = mems.length > 0 || v.items > 0;
    const KIND_SEG = [["", "전체"], ["event", "사건"], ["fact", "사실"], ["view", "주관"], ...(bodyLines.length ? [["body", "신체"]] : [])];
    let kindShown = "";
    const seg = el("div", { class: "ac2-seg", role: "group", "aria-label": "기억 종류" });
    const listBox = el("div", {});
    const drawList = () => {
      seg.replaceChildren(...KIND_SEG.map(([k, label]) => el("button", { type: "button", "aria-pressed": String(k === kindShown), on: { click: () => { kindShown = k; drawList(); } } },
        label + " " + (k === "" ? mems.length + bodyLines.length : k === "body" ? bodyLines.length : mems.filter((m) => m.kind === k).length))));
      // a secret's text waits behind the veil (비밀 가리기), row by row
      const rowsOf = (list) => list.map((m) => veiledRow(memorySecret(m), m.turn + "턴의 비밀 기억", () => givenRow(m, chatId)));
      const bodyRows = () => bodyLines.map((b) => veiledRow(bodyLineSecret(b), "숨기는 몸 상태", () => givenBodyRow(b)));
      const shown = kindShown === "" ? [...rowsOf(mems), ...bodyRows()]
        : kindShown === "body" ? bodyRows() : rowsOf(mems.filter((m) => m.kind === kindShown));
      listBox.replaceChildren(shown.length ? el("div", { class: "ac2-list" }, ...shown)
        : el("div", { class: "ac2-help" }, v.read_error && kindShown === "" ? "기억 내용을 읽지 못했어요." + (v.block ? " ‘보낸 글’에서 전체 원문을 볼 수 있어요." : "")
          : hadMems || bodyLines.length ? "이 종류로 넣은 항목은 없어요." : "이번 요청에 맞는 기억이 없어 넣지 않았어요."));
    };
    drawList();
    const listHelp = hadMems && bodyLines.length ? "넣은 순서대로예요. 기억은 아니지만 신체 항목 " + bodyLines.length + "건도 함께 들어갔어요."
      : hadMems ? "넣은 순서대로예요." : bodyLines.length ? "이번 요청에 넣은 기억은 없고, 신체 항목 " + bodyLines.length + "건이 들어갔어요." : "";
    // 한눈에: how much went in, why, and each size against its ceiling
    const sizeAll = (Number(v.chars) || 0) + (Number(v.secret_chars) || 0) + (Number(v.body_fact_chars) || 0) + (Number(v.tendency_chars) || 0) + (narr ? Number(narr.chars) || 0 : 0);
    const prefixPct = v.prefix && v.prefix.chars > 0 ? Math.min(100, Math.round(100 * v.prefix.same_chars / v.prefix.chars)) : null;
    views.glance = () => [
      el("section", { class: "ac2-card2" },
        el("div", { class: "ac2-cardhead" }, el("h2", {}, "기억 " + v.items + "개" + (bodyLines.length ? "와 몸 상태 " + bodyLines.length + "줄을" : "를") + " 넣었어요"),
          el("b", { class: "ac2-t-acc ac2-num", ...(v.total_ms != null ? { title: v.total_ms + "ms" } : {}) }, v.total_ms != null ? hudStageTime(v.total_ms) : "")),
        line("시각", clock(v.at) || "기록 없음"),
        line("넣은 글 크기", v.block_chars != null ? Number(v.block_chars).toLocaleString("en-US") + "자 (보낸 글 전체)" : sizeAll.toLocaleString("en-US") + "자 (종류별 합)"),
        line("직전 턴 질의", RECENT_QUERY_TEXT[v.recent_query_used] || "미관측"),
        ceil.body != null && (v.body_fact_chars == null || v.tendency_chars == null) ? el("div", { class: "ac2-help" }, "이 기록에는 신체나 성향 글자 수가 없어 0으로 보여요(이전 판의 기록).") : null,
        v.warning ? el("div", { class: "ac2-warn" }, "고른 방식, " + (WARNING_TEXT[v.warning] || v.warning)) : null,
        v.read_error ? el("div", { class: "ac2-help" }, "기억 내용을 읽지 못했어요. 넣은 원문은 ‘보낸 글’에서 볼 수 있어요.") : null),
      v.delivery_id ? recordWhy(chatId, v.delivery_id) : null,
      caps,
      el("div", { class: "ac2-help" }, "상한은 채울 목표가 아니에요. 맞는 기억만 넣고 남는 자리는 비워 둬요."),
      genBox,
      opsFold(
        stageText(v.stages) ? line("단계별 시간", stageText(v.stages)) : null,
        el("div", { class: "ac2-field" }, line("직전 요청과 같은 앞부분", prefixText(v.prefix)),
          prefixPct != null ? el("div", { class: "ac2-meter", role: "img", "aria-label": "앞부분 일치 " + prefixPct + "%" }, el("i", { style: "width:" + prefixPct + "%", "data-tone": "ok" })) : null),
        cacheBox, featureBox)];
    // 고른 과정: what went in, then every candidate Go weighed
    views.picked = () => {
      const trace = v.delivery_id ? pickedBox(chatId, v.delivery_id) : null;
      if (trace) setTimeout(() => { trace.open = true; }, 0); // once it is on the page, so its first read starts
      return [el("section", { class: "ac2-card2" },
        el("div", { class: "ac2-cardhead" }, el("h2", {}, "넣은 기억 " + v.items + "개" + (bodyLines.length ? " (신체 " + bodyLines.length + "건 포함)" : "")), mems.length || bodyLines.length ? seg : null),
        el("div", { class: "ac2-help" }, listHelp), listBox),
        trace ? el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "후보에서 고른 과정")), trace)
          : el("div", { class: "ac2-v3-empty" }, "이 기록에는 고른 과정이 남아 있지 않아요.")];
    };
    // 보낸 글: the block as it went, and the narrative guide. A block that
    // holds a secret stays off the page while the veil is on.
    views.sent = () => {
      const secretIn = v.secret_chars > 0 || mems.some(memorySecret) || bodyLines.some(bodyLineSecret);
      const shown = el("div");
      const said = el("span", { class: "ac2-help", role: "status" });
      let open = !(secretIn && graphMask);
      const copy = sbtn("복사", async () => {
        let ok = false;
        try { await navigator.clipboard.writeText(v.block); ok = true; } catch (_) {
          try {
            const sel = document.getSelection(), range = document.createRange();
            range.selectNodeContents(shown);
            sel.removeAllRanges();
            sel.addRange(range);
            ok = document.execCommand("copy");
          } catch (_) { ok = false; }
        }
        said.textContent = ok ? "복사했어요." : "자동 복사가 막혀 있어요. 선택된 글을 직접 복사해 주세요.";
      });
      const draw = () => {
        copy.disabled = !open;
        shown.replaceChildren(open ? el("div", { class: "ac2-v3-block ac2-panel" }, v.block)
          : el("div", { class: "ac2-panel" }, el("span", { class: "ac2-v3-masked" }, iconSvg("lock"), "비밀이 들어 있어 가려 두었어요. 복사도 막아 두었어요."),
            el("div", { class: "ac2-acts" }, sbtn("가린 글 보기", () => { open = true; draw(); }))));
      };
      draw();
      return [v.block ? el("section", { class: "ac2-card2" },
          el("div", { class: "ac2-cardhead" }, el("h2", {}, "보낸 글 그대로"), el("div", { class: "ac2-acts" }, said, copy)),
          el("div", { class: "ac2-help" }, "기억 자리에 넣어 모델에 보낸 글이에요."), shown)
        : el("div", { class: "ac2-v3-empty" }, v.read_error ? "기억 내용을 읽지 못했어요." : "이 기록에는 보낸 글이 남아 있지 않아요."),
        v.narrative ? narrBox(v.narrative) : null];
    };
    show(recordSub);
  }
  // the narrative guide sent and the input as written and as sent (E03)
  function narrBox(n) {
    const [, title, detail, tone] = narrLine(n);
    return el("div", { class: "ac2-box" }, el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, title), tone ? tag("확인 필요", "warn") : null),
      el("div", { class: "ac2-help" }, detail),
      n.guide_error || n.input_error ? el("div", { class: "ac2-help" }, [n.guide_error, n.input_error].filter(Boolean).join(", ")) : null,
      n.guide_text ? el("details", { class: "ac2-ver" }, el("summary", {}, "넣은 서사 가이드 보기"), el("div", { class: "ac2-pre ac2-panel" }, n.guide_text)) : null,
      n.input_after ? el("details", { class: "ac2-ver" }, el("summary", {}, "입력 원문과 다듬은 글"),
        el("div", { class: "ac2-panel" }, el("div", { class: "ac2-label" }, "쓴 글"), el("div", { class: "ac2-pre" }, n.input_before || ""), el("div", { class: "ac2-label" }, "보낸 글"), el("div", { class: "ac2-pre" }, n.input_after))) : null);
  }
  // How Go chose (C21): every candidate it weighed for that request, a page
  // at a time from the stored record; read only when opened.
  // over_ceiling is decided when the budget is first filled; scene contrast
  // removes afterwards and never refills, so it is not "budget left over".
  const PICK_TEXT = { taken: ["넣음", "acc"], over_ceiling: ["순위에서 밀림", ""], parent_not_taken: ["근거 사건이 안 들어가 빠짐", ""], contrast_removed: ["장면 대비 단계에서 빠짐", ""], not_chosen: ["전처리에서 고르지 않음", ""] };
  // why (1.2): the reason Go gives for a general-lane row; "secret" rows keep the rank
  const WHY_TEXT = { input_fact: "입력에 나온 대상의 현재 사실", called: "입력/직전 턴에 나온 대상", returning: "다시 나온 대상의 지난 장면", here: "지금 장소의 규칙",
    roster: "최근 대화에 나온 인물", selected: "단어/장면/연결로 찾음", with_event: "함께 들어간 사건의 사실" };
  function pickedBox(chatId, id) {
    const list = el("div", { class: "ac2-list" });
    const note = el("div", { class: "ac2-help" });
    const more = el("div", { class: "ac2-row" });
    let cursor = 0, shown = 0, started = false, pushed = false, removed = false;
    const load = async () => {
      more.replaceChildren();
      const r = await bridge("/v2/deliveries/candidates?chat_id=" + encodeURIComponent(chatId) + "&delivery_id=" + id + "&row_cursor=" + cursor + "&row_limit=50", { method: "GET" });
      // a failed read keeps what was shown and can be asked again from the same place
      if (!r.ok) { note.textContent = r.code === "store_failed" ? "고른 과정 기록을 읽지 못했어요." : errText(r); more.append(sbtn("다시 시도", load)); return; }
      const d = r.json.delivery;
      for (const t of d.trace || []) {
        // C18 a pinned row is not ranked: it goes first into its budget
        const pin = t.hold === "pin";
        const [text, tone] = pin && t.result === "over_ceiling" ? ["예산에 들어가지 못함", ""] : PICK_TEXT[t.result] || [t.result, ""];
        const general = t.why && t.why !== "secret";
        const bits = [t.id, KIND_TEXT[t.kind] || t.kind, t.turn ? t.turn + "턴" : "", pin ? "고정, 순위 없이 예산에 먼저" : general ? WHY_TEXT[t.why] || t.why : "등수 합 " + t.rank, t.size ? t.size + "자" : "",
          t.unrelated != null ? "판정 관계없음 " + Math.round(t.unrelated * 100) + "%" : "", t.ai_unrelated != null ? "AI " + (t.ai_unrelated ? "관계없음" : "관계있음") : ""].filter(Boolean);
        list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main ac2-meta" }, bits.join(", ")), pin ? tag("고정", "acc") : null, t.secret ? tag("비밀", "vio") : null, tag(text, tone))));
        shown++;
        if (t.result === "over_ceiling") pushed = true;
        if (t.result === "contrast_removed") removed = true;
      }
      note.textContent = "후보 " + d.row_total + "개 중 " + shown + "개, 위에서부터 Go가 본 순서예요. 일반 기억은 고른 이유를, 비밀 기억은 등수 합(작을수록 앞)을 보여 줘요." +
        (pushed ? " '순위에서 밀림'은 처음 예산을 채울 때 자리가 없던 기억이에요." : "") +
        (removed ? " 장면 대비로 뺀 자리는 다른 기억으로 다시 채우지 않아요." : "");
      if (d.next_cursor != null) { cursor = d.next_cursor; more.append(sbtn("더 보기", load)); }
    };
    const box = el("details", { class: "ac2-ver" }, el("summary", {}, "고른 과정 보기"), el("div", { class: "ac2-panel" }, note, list, more));
    box.addEventListener("toggle", () => { if (box.open && !started) { started = true; load(); } });
    return box;
  }

  async function memoriesTab(body) {
    // taken before anything can end this early, so it never opens a memory later
    const jump = memoryJump;
    memoryJump = null;
    const msg = msgBox();
    const open = await chatInView();
    const chatId = open.id;
    if (!chatId) { body.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
    const part = el("div", { class: "ac2-field", style: "gap:14px" });
    const subs = [["list", "기억 목록"], ["raw", "대화 원문"], ["graph", "관계도"]];
    const nav = el("nav", { class: "ac2-sub", "aria-label": "기억 소분류" });
    const trace = el("div");
    const go = async (k, open1) => {
      if (k === "turns") k = "raw";
      memorySub = k;
      nav.replaceChildren(...subs.map(([key, label]) => el("button", { type: "button", class: "ac2-subtab", "aria-pressed": String(key === k), on: { click: () => go(key) } }, label)));
      // leaving 관계도 takes its SVG out of the page with the part
      part.replaceChildren();
      trace.hidden = k !== "list";
      if (k === "list") await memoryList(part, chatId, open1);
      else if (k === "raw") part.append(memoryTurnsBox(chatId));
      else if (k === "graph") part.append(graphView(chatId, (r) => { memoryKind = ""; return go("list", jumpTo(r, chatId)); }));
      else if (k === "names") part.append(memoryNamesBox(chatId));
      else if (k === "body") part.append(memoryBodyBox(chatId));
      else part.append(coldStart(chatId, open.name), hypaImport(chatId, open.name));
    };
    const enc = encodeURIComponent(chatId);
    // the latest 50 requests: which carried memories, as a strip, then each
    trace.append(viewDetails("기억 조회 기록 (최근 50회)", "/v2/memories/trace?chat_id=" + enc, (v) => {
      const list = (v.deliveries || []).slice(0, 50);
      const cells = list.map((d) => el("i", { "data-hit": String((d.ids || []).length > 0), title: "#" + d.delivery_id + " " + (d.ids || []).length + "개" }));
      return [el("div", { class: "ac2-heat", role: "img", "aria-label": "최근 " + list.length + "회 중 기억을 넣은 요청 " + list.filter((d) => (d.ids || []).length).length + "회" }, ...cells),
        ...list.map((d) => line(clock(d.at) + " #" + d.delivery_id, (d.ids || []).length + "개"))];
    }));
    body.append(nav, part, msg.node, trace);
    await go(memorySub, jump);
  }

  // UI v2.2 관계도 (/v2/memories/graph), drawn with createElementNS. A
  // barrier is what Go lists as concealment only: a secret two people share is
  // drawn as shared, not as a barrier. Selection, the current scene, places
  // and the barrier focus change the view only; nothing is stored or chosen.
  // The veil (비밀 가림막) follows Go's mask_title / mask_editor / mask_detail.
  // graphEgo: null follows the cast (8 or more spreads the focused one's
  // neighbours around it), true or false is the reader's choice; graphLinks
  // narrows the lines drawn (all, 2 or more records, secret boundaries only)
  let graphMask = true, graphPlaces = false, graphOther = false, graphScene = false, graphSecrets = false, graphEgo = null, graphLinks = "all";
  // node spacing in the overview: "normal" (1) or "wide" (1.45)
  let graphSpread = "normal";
  // what 인물 asked the graph to open with: { chatId, focus: "node:<id>" | "edge:<a>~<b>" }
  let graphAsk = null;
  // a node's kind on the map: a person (Go's memory.PersonType names), a
  // place, or anything else Go sends with include_other (group, item, ...)
  function nodeCategory(n) {
    if (n && n.type === "place") return "place";
    if (!n || !n.type || n.type === "person" || n.type === "character" || n.type === "human") return "person";
    return "other";
  }
  // where each node sits, and the drawing's size. The ego view puts the
  // focused node in the middle with only its direct neighbours around it (two
  // rings past 14; the rest are not drawn). The overview is a deterministic
  // spring layout (no randomness): pairs push apart at short range, linked
  // pairs pull together with a stiffness shared out by degree, a wide-set
  // pull keeps loners near, and a last pass keeps every pair at least
  // (rad + rad + 66) * spread apart, so the same cast and lines always land
  // the same way. `spread` (1, or 1.45 for 넓게) scales every distance.
  function graphLayout(nodes, focusNodeId, egoMode, edges, spread = 1) {
    const at = new Map();
    spread = Number.isFinite(spread) && spread > 0 ? spread : 1;
    const people = nodes.filter((n) => nodeCategory(n) === "person");
    const idOrder = (a, b) => (String(a) < String(b) ? -1 : String(a) > String(b) ? 1 : 0);
    if (egoMode && focusNodeId && nodes.some((n) => n.id === focusNodeId)) {
      const byId = new Map(nodes.map((n) => [n.id, n]));
      const near = [...new Set((edges || []).filter((e) => e.from === focusNodeId || e.to === focusNodeId)
        .map((e) => (e.from === focusNodeId ? e.to : e.from)))].filter((id) => id !== focusNodeId && byId.has(id));
      const nodeR = near.length + 1 > 12 ? 28 : 34;
      const radOf = (id) => (nodeCategory(byId.get(id)) === "person" ? nodeR : 52);
      // each neighbour takes an arc as wide as the widest one, so none can touch
      const arc = (list) => list.length * (Math.max(nodeR, ...list.map(radOf)) * 2 + 42 * spread);
      const rings = near.length > 14 ? [near.slice(0, Math.floor(near.length * 0.4)), near.slice(Math.floor(near.length * 0.4))] : [near];
      let R = 0, outer = 0;
      const radii = rings.map((list, i) => {
        const need = list.length ? Math.ceil(arc(list) / (2 * Math.PI)) : 0;
        R = i === 0 ? Math.max(list.length ? Math.round(170 * spread) : 0, need) : Math.max(R + 155 * spread, need);
        outer = Math.max(outer, R);
        return R;
      });
      const w = Math.max(640, Math.round((outer + 52 + 40) * 2)), h = Math.max(460, Math.round((outer + 52 + 34) * 2));
      at.set(focusNodeId, { x: w / 2, y: h / 2 });
      rings.forEach((list, ri) => list.forEach((id, i) => {
        const a = (2 * Math.PI * (i + (ri ? 0.5 : 0))) / list.length;
        at.set(id, { x: w / 2 + radii[ri] * Math.sin(a), y: h / 2 - radii[ri] * Math.cos(a) });
      }));
      return { at, w, h, nodeR, ego: true };
    }
    const nodeR = people.length > 12 ? 28 : 34;
    const rad = (n) => (nodeCategory(n) === "person" ? nodeR : 52);
    const N = nodes.length;
    if (N <= 2) {
      const w = 640, h = 460;
      if (N === 1) at.set(nodes[0].id, { x: w / 2, y: h / 2 });
      if (N === 2) { at.set(nodes[0].id, { x: w / 2 - 130 * Math.min(spread, 1.2), y: h / 2 }); at.set(nodes[1].id, { x: w / 2 + 130 * Math.min(spread, 1.2), y: h / 2 }); }
      return { at, w, h, nodeR, ego: false };
    }
    const count = (e) => (e.shared || []).length + (e.partial || []).length + (e.concealment || []).length;
    const deg = new Map();
    for (const e of edges || []) for (const id of [e.from, e.to]) deg.set(id, (deg.get(id) || 0) + 1);
    const CAT = { person: 0, place: 1, other: 2 };
    const order = nodes.slice().sort((a, b) => (deg.get(b.id) || 0) - (deg.get(a.id) || 0) || CAT[nodeCategory(a)] - CAT[nodeCategory(b)] || idOrder(a.id, b.id));
    const index = new Map(order.map((n, i) => [n.id, i]));
    const rs = order.map(rad);
    // golden-angle spiral seed on a landscape ellipse: spread at once, no symmetry to lock into
    const xs = order.map((_, i) => 92 * spread * Math.sqrt(i + 1) * Math.cos(i * 2.3999632) * 1.25);
    const ys = order.map((_, i) => 92 * spread * Math.sqrt(i + 1) * Math.sin(i * 2.3999632) * 0.85);
    const dg = order.map((n) => deg.get(n.id) || 0);
    // springs: the rest length grows with how crowded the pair is, and the
    // stiffness is shared out by degree, so a node with 16 lines is not
    // pulled 16 times as hard into the middle
    const springs = [];
    for (const e of edges || []) {
      const a = index.get(e.from), b = index.get(e.to);
      if (a === undefined || b === undefined || a === b) continue;
      const L = (rs[a] + rs[b] + 105 + Math.min(95, 10 * Math.sqrt((dg[a] + dg[b]) / 2))) * spread;
      const k = (0.14 / Math.sqrt(Math.max(1, dg[a]) * Math.max(1, dg[b]))) * (1 + 0.25 * Math.log1p(Math.max(1, count(e))));
      springs.push([a, b, k, L]);
    }
    const fx = new Float64Array(N), fy = new Float64Array(N);
    const ITER = 140;
    for (let iter = 0; iter < ITER; iter++) {
      const step = 1 - iter / ITER;
      fx.fill(0); fy.fill(0);
      // short-range repulsion: a firm push inside the buffer, an inverse
      // square outside it (strong nearby, next to nothing far away)
      for (let i = 0; i < N; i++) {
        for (let j = i + 1; j < N; j++) {
          let dx = xs[j] - xs[i], dy = ys[j] - ys[i], d = Math.hypot(dx, dy);
          if (d < 0.01) { dx = 0.01 * (j - i); dy = 0.01; d = Math.hypot(dx, dy); }
          const want = (rs[i] + rs[j] + 108) * spread;
          const f = Math.min(18, (22000 * spread * spread) / (d * d)) + (d < want ? (want - d) * 0.55 : 0);
          const ux = dx / d, uy = dy / d;
          fx[i] -= ux * f; fy[i] -= uy * f; fx[j] += ux * f; fy[j] += uy * f;
        }
      }
      for (const [a, b, k, L] of springs) {
        const dx = xs[b] - xs[a], dy = ys[b] - ys[a], d = Math.hypot(dx, dy) || 0.01;
        // past 1.45x the rest length a gentle extra pull keeps loose ends near their group
        const f = k * (d - L) + (d > L * 1.45 ? (d - L * 1.45) * 0.05 : 0), ux = dx / d, uy = dy / d;
        fx[a] += ux * f; fy[a] += uy * f; fx[b] -= ux * f; fy[b] -= uy * f;
      }
      // landscape gravity: the vertical pull is stronger, so the whole sits
      // wide like the canvas; nodes with one line or none are held a bit closer
      const lim = 4 + 36 * step;
      for (let i = 0; i < N; i++) {
        const g = dg[i] <= 1 ? 1.35 : 1;
        let mx = fx[i] - xs[i] * 0.022 * g, my = fy[i] - ys[i] * 0.036 * g;
        const m = Math.hypot(mx, my);
        if (m > lim) { mx *= lim / m; my *= lim / m; }
        xs[i] += mx * step; ys[i] += my * step;
      }
    }
    // hard spacing: every pair at least (rad + rad + 66) * spread apart (5 passes, more while any still touch)
    const gap = (i, j) => Math.round((rs[i] + rs[j] + 66) * spread);
    for (let pass = 0, moved = true; pass < 5 || (moved && pass < 60); pass++) {
      moved = false;
      for (let i = 0; i < N; i++) {
        for (let j = i + 1; j < N; j++) {
          let dx = xs[j] - xs[i], dy = ys[j] - ys[i], d = Math.hypot(dx, dy);
          if (d < 0.01) { dx = 0.01 * (j - i); dy = 0.01; d = Math.hypot(dx, dy); }
          const minD = gap(i, j);
          if (d >= minD) continue;
          const push = (minD - d) / 2 + 0.5, ux = dx / d, uy = dy / d;
          xs[i] -= ux * push; ys[i] -= uy * push; xs[j] += ux * push; ys[j] += uy * push;
          moved = true;
        }
      }
    }
    // Finish any residual collisions without moving nodes already checked.
    // At each fixed y, earlier nodes exclude horizontal intervals.
    for (let i = 1; i < N; i++) {
      const blocked = [];
      for (let j = 0; j < i; j++) {
        const minD = gap(i, j), dy = ys[i] - ys[j];
        if (Math.abs(dy) >= minD) continue;
        const half = Math.sqrt(minD * minD - dy * dy);
        blocked.push([xs[j] - half, xs[j] + half]);
      }
      blocked.sort((a, b) => a[0] - b[0]);
      for (const [left, right] of blocked) if (xs[i] > left && xs[i] < right) xs[i] = right + 0.1;
    }
    // fit the drawing round the nodes, with room to spare
    let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
    for (let i = 0; i < N; i++) {
      minX = Math.min(minX, xs[i] - rs[i]); maxX = Math.max(maxX, xs[i] + rs[i]);
      minY = Math.min(minY, ys[i] - rs[i]); maxY = Math.max(maxY, ys[i] + rs[i]);
    }
    const pad = 58, spanX = maxX - minX, spanY = maxY - minY;
    const w = Math.max(640, Math.round(spanX + pad * 2)), h = Math.max(460, Math.round(spanY + pad * 2));
    const ox = (w - spanX) / 2 - minX, oy = (h - spanY) / 2 - minY;
    order.forEach((n, i) => at.set(n.id, { x: xs[i] + ox, y: ys[i] + oy }));
    return { at, w, h, nodeR, ego: false };
  }
  function graphView(chatId, jump) {
    const box = el("div", { class: "ac2-section ac2-v3-graph" });
    const note = msgBox();
    const stats = el("div", { class: "ac2-stats" });
    const mapCard = el("section", { class: "ac2-card ac2-relmap" });
    const panel = el("section", { class: "ac2-box ac2-relpanel", "aria-live": "polite" });
    // the person or line 인물 asked to open here (taken once)
    let data = null, focus = graphAsk && graphAsk.chatId === chatId ? graphAsk.focus : "", reads = 0;
    graphAsk = null;
    const f2 = (n) => n.toFixed(1);
    // the map's own view (pan and zoom, in the drawing's units), kept while
    // the layout stays; a press that moved 5px or more is a drag, not a click
    const view = { x: 0, y: 0, k: 1 };
    let dragged = false, frame = { w: 600, h: 452 }, layoutKey = "", vp = null, svgNow = null, egoSwitch = null;
    // nodes the reader dragged (id -> {x, y} in drawing units), kept for this
    // layout only; the drawn node groups and lines, so a drag moves them in place
    const customPos = new Map(), nodeEls = new Map(), nodeIdOf = new Map(), wires = [];
    let nodeDrag = null, posOf = () => null;
    const stage = el("div", { class: "ac2-relstage" });
    const zoomRead = el("span", { class: "ac2-rel-zoom", "aria-live": "off", title: "확대 비율" }, "100%");
    const applyView = () => {
      if (vp) vp.setAttribute("transform", "translate(" + f2(view.x) + " " + f2(view.y) + ") scale(" + view.k.toFixed(3) + ")");
      zoomRead.textContent = Math.round(view.k * 100) + "%";
    };
    const zoomAt = (vx, vy, k) => {
      k = Math.min(4, Math.max(0.3, k));
      view.x = vx - ((vx - view.x) * k) / view.k;
      view.y = vy - ((vy - view.y) * k) / view.k;
      view.k = k;
      applyView();
    };
    const zoomBy = (f) => zoomAt(frame.w / 2, frame.h / 2, view.k * f);
    let fitAnim = 0;
    const fitView = () => { fitAnim++; view.x = 0; view.y = 0; view.k = 1; applyView(); };
    // the same fit, eased over a moment (double-click on the background)
    const fitSmooth = () => {
      if (typeof requestAnimationFrame !== "function") return fitView();
      const run = ++fitAnim, from = { ...view }, t0 = Date.now();
      const tick = () => {
        if (run !== fitAnim) return;
        const t = Math.min(1, (Date.now() - t0) / 240), s = 1 - Math.pow(1 - t, 3);
        view.x = from.x * (1 - s); view.y = from.y * (1 - s); view.k = from.k + (1 - from.k) * s;
        applyView();
        if (t < 1) requestAnimationFrame(tick);
      };
      requestAnimationFrame(tick);
    };
    // 맞춤 also puts dragged nodes back where the layout placed them
    const unpin = () => { if (customPos.size) { customPos.clear(); drawMap(); } };
    stage.addEventListener("dblclick", (e) => {
      if (e.target && e.target.closest && e.target.closest("[data-graph]")) return;
      e.preventDefault();
      unpin();
      fitSmooth();
    });
    // a point on the screen in the drawing's units (the whole viewBox is shown, centred)
    const toView = (clientX, clientY) => {
      const r = (svgNow || stage).getBoundingClientRect();
      if (!r || !r.width || !r.height) return null;
      const s = Math.max(frame.w / r.width, frame.h / r.height);
      return { x: (clientX - r.left - (r.width - frame.w / s) / 2) * s, y: (clientY - r.top - (r.height - frame.h / s) / 2) * s, s };
    };
    const pts = new Map();
    let pinch = null;
    stage.addEventListener("pointerdown", (e) => {
      fitAnim++; // a touch stops an easing fit
      pts.set(e.pointerId, { x: e.clientX, y: e.clientY, sx: e.clientX, sy: e.clientY });
      if (pts.size === 1) {
        dragged = false;
        // a press on a node drags that node (once it moves 5px), not the view
        const hit = e.target && e.target.closest ? e.target.closest('[data-graph="node"]') : null;
        const id = hit ? nodeIdOf.get(hit) : undefined, p0 = id !== undefined ? posOf(id) : null, m0 = p0 ? toView(e.clientX, e.clientY) : null;
        nodeDrag = m0 ? { id, x: p0.x, y: p0.y, mx: (m0.x - view.x) / view.k, my: (m0.y - view.y) / view.k } : null;
      } else nodeDrag = null;
      // two fingers: remember the drawing point under their midpoint, so the
      // pinch scales round it and moving both fingers pans at the same time
      if (pts.size === 2) {
        const [a, b] = [...pts.values()], m = toView((a.x + b.x) / 2, (a.y + b.y) / 2);
        dragged = true;
        pinch = m ? { d: Math.hypot(a.x - b.x, a.y - b.y) || 1, k: view.k, px: (m.x - view.x) / view.k, py: (m.y - view.y) / view.k } : null;
      }
    });
    stage.addEventListener("pointermove", (e) => {
      const p = pts.get(e.pointerId);
      if (!p) return;
      const dx = e.clientX - p.x, dy = e.clientY - p.y;
      p.x = e.clientX; p.y = e.clientY;
      if (!dragged && Math.hypot(e.clientX - p.sx, e.clientY - p.sy) < 5) return;
      if (!dragged) { dragged = true; try { stage.setPointerCapture(e.pointerId); } catch (_) { /* pans without capture */ } }
      if (pts.size === 1 && nodeDrag) {
        const m = toView(e.clientX, e.clientY);
        if (!m) return;
        customPos.set(nodeDrag.id, { x: nodeDrag.x + (m.x - view.x) / view.k - nodeDrag.mx, y: nodeDrag.y + (m.y - view.y) / view.k - nodeDrag.my });
        syncMovedNode(nodeDrag.id);
        return;
      }
      if (pts.size === 1) { const m = toView(e.clientX, e.clientY), s = m ? m.s : 1; view.x += dx * s; view.y += dy * s; applyView(); return; }
      if (pts.size === 2 && pinch) {
        const [a, b] = [...pts.values()], c = toView((a.x + b.x) / 2, (a.y + b.y) / 2);
        if (!c) return;
        const k = Math.min(4, Math.max(0.3, (pinch.k * Math.hypot(a.x - b.x, a.y - b.y)) / pinch.d));
        view.k = k; view.x = c.x - pinch.px * k; view.y = c.y - pinch.py * k;
        applyView();
      }
    });
    const lift = (e) => { pts.delete(e.pointerId); if (pts.size < 2) pinch = null; if (!pts.size) nodeDrag = null; };
    stage.addEventListener("pointerup", lift);
    stage.addEventListener("pointercancel", lift);
    stage.addEventListener("wheel", (e) => {
      e.preventDefault();
      fitAnim++;
      const m = toView(e.clientX, e.clientY);
      if (m) zoomAt(m.x, m.y, view.k * Math.exp(-e.deltaY * 0.0015));
    }, { passive: false });
    const ctlBtn = (label, aria, fn) => el("button", { type: "button", class: "ac2-btn", "aria-label": aria, on: { click: fn } }, label);
    const ctl = el("div", { class: "ac2-ctl ac2-rel-ctl ac2-v3-gzoom" }, ctlBtn("+", "확대", () => zoomBy(1.25)), ctlBtn("−", "축소", () => zoomBy(0.8)), zoomRead, ctlBtn("맞추기", "관계도 맞추기", () => { unpin(); fitView(); }));
    ctl.addEventListener("pointerdown", (e) => e.stopPropagation());
    ctl.addEventListener("dblclick", (e) => e.stopPropagation());
    // 보기 설정: the view's choices in a popover, opened from the map's top
    // left; the number beside it counts the choices that differ from the start
    const optCount = el("b", { "aria-hidden": "true" });
    const optBtn = el("button", { type: "button", class: "ac2-v3-gopt", "aria-haspopup": "dialog", "aria-expanded": "false" }, iconSvg("delivery"), el("span", {}, "보기 설정"), optCount);
    const optPanel = el("div", { class: "ac2-v3-gopts" });
    const drawOptCount = () => {
      const n = [graphScene, graphPlaces, graphOther, graphSecrets, !graphMask, graphEgo === true, graphLinks !== "all", graphSpread !== "normal"].filter(Boolean).length;
      optCount.textContent = n ? String(n) : "";
      optBtn.setAttribute("aria-label", "보기 설정" + (n ? ", 바꾼 설정 " + n + "개" : ""));
    };
    optBtn.addEventListener("click", () => popOpen(optBtn, "보기 설정", (pop) => pop.append(popHead("보기 설정"), optPanel)));
    optBtn.addEventListener("pointerdown", (e) => e.stopPropagation());
    optBtn.addEventListener("dblclick", (e) => e.stopPropagation());
    // the toolbar: the person in the middle (most connected first) and which lines to draw
    const center = el("select", { "aria-label": "중심 인물" });
    center.addEventListener("change", () => select(center.value ? "node:" + center.value : ""));
    const LINKS = [["all", "전체"], ["multi", "2건 이상"], ["secret", "비밀 경계만"]];
    const linkSeg = el("div", { class: "ac2-seg", role: "group", "aria-label": "연결 표시" });
    const drawLinks = () => linkSeg.replaceChildren(...LINKS.map(([k, label]) => el("button", { type: "button", "aria-pressed": String(graphLinks === k),
      on: { click: () => { graphLinks = k; drawLinks(); redraw(); } } }, label)));
    drawLinks();
    // node spacing: 넓게 spreads the layout 1.45x (a new layout key, so drags reset)
    const SPREADS = [["normal", "보통"], ["wide", "넓게"]];
    const spreadSeg = el("div", { class: "ac2-seg", role: "group", "aria-label": "노드 간격" });
    const drawSpread = () => spreadSeg.replaceChildren(...SPREADS.map(([k, label]) => el("button", { type: "button", "aria-pressed": String(graphSpread === k),
      on: { click: () => { if (graphSpread === k) return; graphSpread = k; drawSpread(); redraw(); } } }, label)));
    drawSpread();
    const edgeKey = (e) => e.from + "~" + e.to;
    const nodeOf = (id) => (data.nodes || []).find((n) => n.id === id);
    const recordOf = (id) => (data.records || []).find((r) => r.id === id);
    const nameOf = (n) => (!n ? "" : graphMask && n.mask_title ? "가린 대상" : n.name || n.id);
    // the kind of a node in words (Go's types beyond person and place)
    const OTHER_TYPE = { group: "집단", organization: "단체", item: "사물", object: "사물", thing: "물건", other: "기타" };
    const typeLabel = (n) => { const c = nodeCategory(n); return c === "person" ? "인물" : c === "place" ? "장소" : OTHER_TYPE[n.type] || "사물/집단"; };
    // the view: Go's nodes and edges, narrowed to the current scene when asked
    const shown = () => {
      let nodes = data.nodes || [], records = data.records || [], edges = data.edges || [];
      if (graphScene && data.current_scene) {
        records = records.filter((r) => r.scene === data.current_scene);
        const here = new Set(records.flatMap((r) => [...(r.participants || []), ...(r.full_people || []), ...(r.partial_people || []), ...(r.hidden_people || [])]));
        const recordIds = new Set(records.map((r) => r.id));
        nodes = nodes.filter((n) => here.has(n.id));
        edges = edges.map((e) => ({ ...e, shared: (e.shared || []).filter((id) => recordIds.has(id)),
          partial: (e.partial || []).filter((id) => recordIds.has(id)),
          concealment: (e.concealment || []).filter((id) => recordIds.has(id)) })).filter((e) => e.shared.length || e.partial.length || e.concealment.length);
      }
      const ids = new Set(nodes.map((n) => n.id));
      edges = edges.filter((e) => ids.has(e.from) && ids.has(e.to) && ((e.shared || []).length || (e.partial || []).length || (e.concealment || []).length));
      return { nodes, edges, records };
    };
    const select = (k) => {
      const had = mapCard.contains(document.activeElement);
      focus = k;
      drawMap();
      drawPanel();
      if (had) { const on = mapCard.querySelector('[aria-pressed="true"]'); if (on && on.focus) on.focus(); }
    };
    const target = (kind, key, label, pressed) => ({ "data-graph": kind, role: "button", tabindex: "0", "aria-label": label, "aria-pressed": String(!!pressed),
      on: { click: (ev) => { ev.stopPropagation(); if (dragged) return; select(focus === kind + ":" + key ? "" : kind + ":" + key); },
        keydown: (ev) => { if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); select(focus === kind + ":" + key ? "" : kind + ":" + key); } } } });
    const drawMap = () => {
      const all = shown();
      const nodes = all.nodes;
      const fNode = focus.startsWith("node:") ? focus.slice(5) : "", fEdge = focus.startsWith("edge:") ? focus.slice(5) : "";
      const count = (e) => (e.shared || []).length + (e.partial || []).length + (e.concealment || []).length;
      // the lines asked for (a chosen line always stays)
      let edges = all.edges;
      if (graphLinks === "multi") edges = edges.filter((e) => count(e) >= 2 || edgeKey(e) === fEdge);
      else if (graphLinks === "secret") edges = edges.filter((e) => (e.concealment || []).length || edgeKey(e) === fEdge);
      const egoOn = graphEgo ?? nodes.length >= 8;
      if (egoSwitch) egoSwitch.setAttribute("aria-checked", String(egoOn));
      // the overview places nodes by every line shown, not by the line filter
      // or the selection, so neither moves anyone
      const egoLay = !!fNode && egoOn;
      const lay = graphLayout(nodes, fNode, egoLay, egoLay ? edges : all.edges, graphSpread === "wide" ? 1.45 : 1);
      const at = lay.at;
      if (lay.ego) edges = edges.filter((e) => e.from === fNode || e.to === fNode);
      // the middle-person picker: everyone, the most connected first
      const degree = new Map();
      for (const e of all.edges) for (const id of [e.from, e.to]) degree.set(id, (degree.get(id) || 0) + 1);
      const ranked = nodes.slice().sort((a, b) => (degree.get(b.id) || 0) - (degree.get(a.id) || 0) || String(nameOf(a)).localeCompare(String(nameOf(b))));
      const personCount = nodes.filter((n) => nodeCategory(n) === "person").length, extraCount = nodes.length - personCount;
      center.replaceChildren(el("option", { value: "" }, "전체 보기 (" + personCount + "명" + (extraCount ? ", 그 외 " + extraCount : "") + ")"),
        ...ranked.map((n) => el("option", { value: n.id }, nameOf(n) + (nodeCategory(n) === "person" ? "" : " [" + typeLabel(n) + "]") + " (연결 " + (degree.get(n.id) || 0) + ")")));
      center.value = fNode && nodes.some((n) => n.id === fNode) ? fNode : "";
      const connected = fEdge ? edges.filter((e) => edgeKey(e) === fEdge) : fNode ? edges.filter((e) => e.from === fNode || e.to === fNode) : [];
      const near = new Set(connected.flatMap((e) => [e.from, e.to]));
      // a new layout starts from the whole drawing; the same layout keeps the reader's pan and zoom
      const { w, h, nodeR } = lay;
      frame = { w, h };
      // the key follows the node and line set (and the ego centre), so a
      // selection in the overview keeps the reader's pan and zoom
      let sig = 5381;
      const mix = (s) => { for (let i = 0; i < s.length; i++) sig = ((sig * 33) ^ s.charCodeAt(i)) >>> 0; };
      nodes.forEach((n) => mix(n.id + "|"));
      (lay.ego ? edges : all.edges).forEach((e) => mix(edgeKey(e) + ";"));
      const key = (lay.ego ? "ego:" + fNode : "spring") + ":" + graphSpread + ":" + nodes.length + ":" + sig.toString(36) + ":" + w + "x" + h;
      if (key !== layoutKey) { layoutKey = key; view.x = 0; view.y = 0; view.k = 1; customPos.clear(); }
      const pos = (id) => customPos.get(id) || at.get(id);
      posOf = pos;
      nodeEls.clear(); nodeIdOf.clear(); wires.length = 0;
      const svg = svgEl("svg", { class: "ac2-relsvg", viewBox: "0 0 " + w + " " + h, role: "group", "aria-label": "기억 관계도", "text-anchor": "middle" });
      // the background covers the letterbox too: a click on it (not a drag) shows everyone
      const back = svgEl("rect", { x: String(-5 * w), y: String(-5 * h), width: String(11 * w), height: String(11 * h), fill: "transparent" });
      back.addEventListener("click", () => { if (!dragged) select(""); });
      vp = svgEl("g", { class: "ac2-rel-vp" });
      svg.append(back, vp);
      // many lines and nothing chosen: plain lines go quiet and their counts
      // show on hover; boundary lines keep theirs and are drawn on top
      const dense = edges.length > 14;
      const ordered = edges.slice().sort((x, y) => Number(!!(x.concealment || []).length) - Number(!!(y.concealment || []).length));
      // many boundary lines and nothing chosen: their counts sit at staggered
      // points along each curve, so the ones meeting at a hub do not pile up
      const stagger = dense && !(fNode || fEdge) && ordered.filter((e) => (e.concealment || []).length).length > 6;
      let secretIdx = 0;
      for (const e of ordered) {
        const a = pos(e.from), b = pos(e.to);
        if (!a || !b) continue;
        const key = edgeKey(e);
        const shared = (e.shared || []).length, partial = (e.partial || []).length, hidden = (e.concealment || []).length;
        const dim = ((fNode || fEdge) && !connected.includes(e)) || (graphSecrets && !hidden && key !== fEdge);
        const quiet = dense && !hidden && key !== fEdge && (!(fNode || fEdge) || !!dim);
        const t = stagger && hidden ? [0.36, 0.5, 0.64][secretIdx++ % 3] : 0.5;
        const multiple = Number(!!shared) + Number(!!partial) + Number(!!hidden) > 1;
        const geo = edgeGeom(a, b, t);
        const label = nameOf(nodeOf(e.from)) + "와 " + nameOf(nodeOf(e.to)) + (shared ? ", 공유 " + shared + "건" : "") + (partial ? ", 부분 인지 " + partial + "건" : "") + (hidden ? ", 비밀 경계 " + hidden + "건" : "");
        const g = svgEl("g", { ...target("edge", key, label, key === fEdge), class: dim ? "ac2-dim" : "", ...(quiet ? { "data-quiet": "true" } : {}) });
        const soft = quiet ? { opacity: ".22" } : {};
        const paths = [];
        const line = (off, attrs) => { const p = svgEl("path", { d: geo.path(off), ...attrs }); paths.push([p, off]); g.append(p); };
        if (shared) line(multiple ? -7 : 0, { class: "rel-wire", "stroke-width": quiet ? "1.2" : String(Math.min(4, 1.5 + shared * 0.5)), ...soft });
        if (partial) line(0, { class: "rel-wire", "stroke-dasharray": "2 5", "stroke-width": quiet ? "1.2" : "2", ...soft });
        if (hidden) line(multiple ? 7 : 0, { class: "rel-bound" });
        // the line is easy to hit: a 14px transparent path along it
        line(0, { fill: "none", stroke: "transparent", "stroke-width": "14", "vector-effect": "non-scaling-stroke", "data-hit": "true" });
        // a line that hides something carries its count in a pill with a lock
        const tagEl = hidden
          ? svgEl("g", { class: "rel-tag rel-tag-sec", transform: "translate(" + f2(geo.mx) + " " + f2(geo.my) + ")" },
            svgEl("rect", { x: "-20", y: "-10", width: "40", height: "20", rx: "10", class: "rel-badge-sec" }),
            svgEl("text", { x: "7", y: "3.8", class: "rel-count" }, String(shared + partial + hidden)),
            svgEl("path", { class: "rel-lock", d: "M-13 -1h8v6h-8z M-11.5 -1v-2a2.5 2.5 0 0 1 5 0v2" }))
          : svgEl("g", { class: quiet ? "rel-tag rel-quiet" : "rel-tag", transform: "translate(" + f2(geo.mx) + " " + f2(geo.my) + ")" },
            svgEl("rect", { x: "-15", y: "-10", width: "30", height: "20", rx: "5", class: "rel-badge" }),
            svgEl("text", { y: "3.8", class: "rel-count" }, String(shared + partial + hidden)));
        g.append(tagEl);
        wires.push({ from: e.from, to: e.to, t, paths, tagEl });
        vp.append(g);
      }
      for (const n of nodes) {
        const p = pos(n.id);
        if (!p) continue; // the ego view draws the focused node and its neighbours only
        const cat = nodeCategory(n), place = cat === "place", boxed = cat !== "person";
        const barrier = edges.some((e) => (e.concealment || []).length && (e.from === n.id || e.to === n.id));
        const dim = fNode !== n.id && ((((fNode || fEdge) && !near.has(n.id))) || (!fEdge && !fNode && graphSecrets && !barrier));
        const chars = Array.from(nameOf(n));
        const label = chars.length > (boxed ? 6 : 4) ? chars.slice(0, boxed ? 5 : 3).join("") + "…" : chars.join("");
        const inScene = !!data.current_scene && (data.records || []).some((r) => r.scene === data.current_scene && (r.participants || []).includes(n.id));
        const small = !boxed && nodeR < 34;
        // a person is a circle, a place a green box, anything else an amber pill
        const shape = place ? svgEl("rect", { x: "-47", y: "-20", width: "94", height: "40", rx: "8", class: "rel-shape rel-place" })
          : boxed ? svgEl("rect", { x: "-47", y: "-19", width: "94", height: "38", rx: "19", class: "rel-shape rel-other" })
            : svgEl("circle", { r: String(nodeR), class: "rel-shape" });
        const ng = svgEl("g", { ...target("node", n.id, nameOf(n) + " " + n.id, fNode === n.id), class: dim ? "ac2-dim" : "", "data-kind": cat, transform: "translate(" + f2(p.x) + " " + f2(p.y) + ")" },
          inScene && !boxed ? svgEl("circle", { r: String(nodeR + 6), style: "fill:var(--accbg);stroke:var(--accbd);stroke-width:1.5" }) : null,
          shape,
          svgEl("text", { dy: ".35em", ...(boxed || small ? { style: "font-size:13px" } : {}) }, label));
        nodeEls.set(n.id, ng); nodeIdOf.set(ng, n.id);
        vp.append(ng);
      }
      svgNow = svg;
      applyView();
      drawOptCount();
      stage.replaceChildren(svg, optBtn, ctl);
      const hiddenCount = lay.ego ? nodes.length - at.size : 0;
      mapCard.replaceChildren(stage, el("div", { class: "ac2-top", style: "align-items:center;padding:10px 14px;border-top:1px solid var(--line)" },
        el("span", { class: "ac2-main ac2-help" }, lay.ego
          ? "가운데 인물과 바로 연결된 대상만 보여 줘요" + (hiddenCount ? "(연결 없는 " + hiddenCount + "개는 숨김)" : "") + ". 배경을 누르면 전체 보기로 돌아가요."
          : "인물이나 연결선을 누르면 관련 기억을 보여 줘요. 인물을 끌어서 자리를 옮길 수 있어요. 빈 곳을 끌면 이동, 휠이나 두 손가락으로 확대/축소해요. 두 번 누르면 맞춤으로 돌아가요."), sbtn("전체 보기", () => select(""))));
    };
    // a line's curve between two points: the bend grows with its length
    // (16 to 34), and its count sits at t along the curve (quadratic Bezier)
    const edgeGeom = (a, b, t) => {
      const len = Math.hypot(b.x - a.x, b.y - a.y) || 1;
      const bend = Math.min(34, Math.max(16, len * 0.12));
      const nx = (b.y - a.y) / len, ny = -(b.x - a.x) / len;
      const cx = (a.x + b.x) / 2 + bend * nx, cy = (a.y + b.y) / 2 + bend * ny, u = 1 - t;
      return {
        path: (d) => "M" + f2(a.x) + " " + f2(a.y) + " Q" + f2(cx + d * nx) + " " + f2(cy + d * ny) + " " + f2(b.x) + " " + f2(b.y),
        mx: u * u * a.x + 2 * u * t * cx + t * t * b.x, my: u * u * a.y + 2 * u * t * cy + t * t * b.y,
      };
    };
    // a dragged node: move its group and redraw only its own lines and counts
    const syncMovedNode = (id) => {
      const p = posOf(id), ng = nodeEls.get(id);
      if (!p || !ng) return;
      ng.setAttribute("transform", "translate(" + f2(p.x) + " " + f2(p.y) + ")");
      for (const w of wires) {
        if (w.from !== id && w.to !== id) continue;
        const a = posOf(w.from), b = posOf(w.to);
        if (!a || !b) continue;
        const geo = edgeGeom(a, b, w.t);
        for (const [el2, off] of w.paths) el2.setAttribute("d", geo.path(off));
        w.tagEl.setAttribute("transform", "translate(" + f2(geo.mx) + " " + f2(geo.my) + ")");
      }
    };
    // a record's row: a press opens a short read-only view of it right here
    // (the map keeps its pan, zoom and selection); only 기억 탭에서 편집 leaves
    // for the editor. The veil keeps a hidden record shut: no preview, no
    // body (not even a cached one) and no request.
    const expandedIds = new Set(), detailCache = new Map(), rowDraws = new Map();
    // cacheGen: a fresh graph read (every quick view reads again);
    // veilGen: the veil closed again (only hidden records' reads are dropped)
    let listCache = null, cacheGen = 0, veilGen = 0, panelFocus = "";
    const lockedRec = (r) => !!(graphMask && r && (r.mask_title || r.mask_editor));
    const purgeVeiled = () => {
      // with the veil on, no read begun while it was off may land, and the
      // whole memory list (it carries hidden bodies too) is let go
      if (graphMask) { veilGen++; listCache = null; }
      if (!data) { expandedIds.clear(); detailCache.clear(); return; }
      for (const id of [...expandedIds]) if (lockedRec(recordOf(id))) expandedIds.delete(id);
      for (const id of [...detailCache.keys()]) if (lockedRec(recordOf(id))) detailCache.delete(id);
    };
    // the chat's memory list, read once (GET) for records without a turn or
    // when the detail read is not there; a failed read is tried again next time.
    // It is kept only while the veil is off and nothing changed under it.
    const memoryList = () => {
      if (!listCache) {
        const gen = cacheGen, vg = veilGen;
        const mine = bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&limit=200", { method: "GET" })
          .then((l) => l.ok ? { map: new Map(((l.json && l.json.memories) || []).map((m) => [m.id, m])) } : { err: l }, () => ({ err: null }))
          .then((v) => { if ((!v.map || gen !== cacheGen || vg !== veilGen || graphMask) && listCache === mine) listCache = null; return v; });
        listCache = mine;
      }
      return listCache;
    };
    const fetchDetail = async (r) => {
      if (detailCache.has(r.id) || lockedRec(r)) return;
      const mine = cacheGen, vg = veilGen, prot = !!(r.protected || r.mask_title || r.mask_editor || r.mask_detail);
      const stale = () => mine !== cacheGen || (prot && (vg !== veilGen || lockedRec(r)));
      const turn = Number(r.turn) || 0, wait = { loading: true };
      // a dropped hidden read lets go of its own placeholder and redraws its
      // rows, so a row still open reads afresh (or shuts, if now locked)
      // instead of waiting forever
      const drop = () => {
        if (mine !== cacheGen || detailCache.get(r.id) !== wait) return;
        detailCache.delete(r.id);
        for (const f of rowDraws.get(r.id) || []) f();
      };
      detailCache.set(r.id, wait);
      let got = null, fail = null, listed = false;
      try {
        if (turn > 0) {
          const path = "/v2/memories/detail?chat_id=" + encodeURIComponent(chatId) + "&turn_id=" + encodeURIComponent(turn) + "&id=" + encodeURIComponent(r.id) + "&limit=1";
          const d = await bridge(path, { method: "GET" });
          if (stale()) return drop();
          if (d.ok && d.json?.spoiler_masked === true) {
            detailCache.set(r.id, { spoilerPath: path });
            for (const f of rowDraws.get(r.id) || []) f();
            return;
          }
          const m = d && d.ok && d.json && d.json.memory;
          if (m && typeof m.body === "string") got = { body: m.body, q: m.q || "", turn: Number(d.json.turn ?? m.turn ?? m.turn_id) || turn, inherited: !!(d.json.inherited ?? m.inherited) };
          else fail = d;
        }
        if (!got) {
          if (stale()) return drop();
          const l = await memoryList();
          if (stale()) return drop();
          const m = l.map && l.map.get(r.id);
          listed = !!l.map;
          if (m) got = { body: String(m.body ?? ""), q: m.q || "", turn: Number(m.turn ?? m.turn_id) || turn, inherited: !!m.inherited };
          else if (l.err) fail = l.err;
        }
      } catch (_) { /* told below as a failed read */ }
      if (stale()) return drop();
      detailCache.set(r.id, got ? { loading: false, ...got }
        : { loading: false, err: listed ? "이 기억을 찾지 못했어요. 지워졌거나 이 채팅 범위 밖이에요." : fail && fail.ok === false ? errText(fail) : "기억 내용을 읽지 못했어요." });
      for (const f of rowDraws.get(r.id) || []) f();
    };
    const renderBody = (r, slot, redo) => {
      const c = detailCache.get(r.id);
      if (!c || c.loading) return slot.replaceChildren(el("div", { class: "ac2-help" }, r.preview || "기억 내용을 읽고 있어요..."));
      if (c.spoilerPath) return slot.replaceChildren(spoilerDetail(c.spoilerPath));
      const edit = sbtn("기억 탭에서 편집", () => jump({ ...r, inherited: !!(r.inherited || c.inherited) }));
      if (c.err) return slot.replaceChildren(el("div", { class: "ac2-help", style: "color:var(--bad)" }, c.err),
        el("div", { class: "ac2-acts" }, sbtn("다시 시도", () => { detailCache.delete(r.id); redo(); }), edit));
      const meta = [c.turn ? c.turn + "턴" + (c.inherited ? " (부모 채팅 상속)" : "") : "", r.scene ? "장면 " + r.scene : ""].filter(Boolean).join(", ");
      slot.replaceChildren(...nodes(el("div", { class: "ac2-text" }, c.body || "내용이 비어 있어요."),
        c.q ? el("div", { class: "ac2-help" }, "근거: " + c.q) : null,
        el("div", { class: "ac2-relrec-foot" }, el("span", { class: "ac2-meta ac2-main" }, meta), edit)));
    };
    const recordRow = (id, extra) => {
      const r = recordOf(id) || { id };
      const veiled = graphMask && r.mask_title;
      const extras = graphMask && r.mask_detail ? [] : extra || [];
      const tags = () => [el("span", { class: "ac2-num" }, veiled ? "#가림" : "#" + r.id), r.kind ? tag(KIND_TEXT[r.kind] || r.kind, KIND_TONE[r.kind]) : null,
        r.protected ? tag("비밀", "vio") : null, r.inherited ? tag("상속 경계") : null, (r.partial_awareness || []).length ? tag("부분 인지") : null, ...extras];
      const b = el("button", { type: "button", class: "ac2-sbtn ac2-relrec-head" });
      const slot = el("div", { class: "ac2-relrec-body" });
      slot.hidden = true;
      const box = el("div", { class: "ac2-relrec" }, b, slot);
      const shut = () => {
        expandedIds.delete(r.id);
        b.disabled = true; b.title = "비밀 가림막을 끄면 열 수 있어요"; b.removeAttribute("aria-expanded");
        b.replaceChildren(el("span", { class: "ac2-relrec-line" }, ...nodes(...tags())));
        slot.hidden = true; slot.replaceChildren();
      };
      if (lockedRec(r)) { shut(); return box; }
      const draw = () => {
        if (lockedRec(r)) return shut();
        const isOpen = expandedIds.has(r.id);
        b.setAttribute("aria-expanded", String(isOpen));
        b.replaceChildren(el("span", { class: "ac2-relrec-line" }, ...nodes(...tags()), iconSvg(isOpen ? "up" : "down", "ac2-relrec-ic")),
          ...nodes(!veiled && r.preview && !isOpen ? el("span", { class: "ac2-relrec-prev" }, r.preview) : null));
        slot.hidden = !isOpen;
        if (!isOpen) return slot.replaceChildren();
        if (!detailCache.has(r.id)) fetchDetail(r);
        renderBody(r, slot, draw);
      };
      b.addEventListener("click", () => {
        if (lockedRec(r)) return shut();
        if (expandedIds.has(r.id)) expandedIds.delete(r.id); else expandedIds.add(r.id);
        draw();
      });
      if (!rowDraws.has(r.id)) rowDraws.set(r.id, []);
      rowDraws.get(r.id).push(draw);
      draw();
      return box;
    };
    // what a person knows of a record: a part in it, a secret kept from them
    // (모름(비밀)), or not there at all (모름(부재)): the last two are not the same
    const awareness = (r, who) => r?.person_awareness?.[who] ??
      ((r?.hidden_people || r?.hidden_from || []).includes(who) ? "concealed" :
        (r?.partial_people || []).includes(who) ? "partial" : (r?.full_people || []).includes(who) ? "full" : "absent");
    const knowing = (r, who) => {
      const status = awareness(r, who);
      if (status === "full") return tag("앎", "ok");
      if (status === "partial") return tag("부분 인지", "warn");
      if (status === "concealed") return tag("모름(비밀)", "vio");
      return tag("모름(부재)");
    };
    const drawPanel = () => {
      // rows drawn before are gone; a new focus starts with every row shut
      rowDraws.clear();
      if (panelFocus !== focus) { panelFocus = focus; expandedIds.clear(); }
      purgeVeiled();
      const { nodes: visibleNodes, edges, records } = shown();
      const fNode = focus.startsWith("node:") ? focus.slice(5) : "", fEdge = focus.startsWith("edge:") ? focus.slice(5) : "";
      const barriers = edges.filter((e) => (e.concealment || []).length);
      const personCount = visibleNodes.filter((n) => nodeCategory(n) === "person").length, extraCount = visibleNodes.length - personCount;
      const hasPlace = visibleNodes.some((n) => nodeCategory(n) === "place"), hasOther = visibleNodes.some((n) => nodeCategory(n) === "other");
      stats.replaceChildren(...nodes(el("div", { class: "ac2-stat" }, "인물", el("b", {}, String(personCount))),
        el("div", { class: "ac2-stat" }, "연결", el("b", {}, String(edges.length))),
        el("div", { class: "ac2-stat" }, "비밀 경계", el("b", { style: "color:var(--vio)" }, String(barriers.length))),
        el("div", { class: "ac2-stat" }, "미이행 약속", el("b", { style: "color:var(--warnink)" }, Number.isFinite(data.open_obligations) ? String(data.open_obligations) : "미제공")),
        extraCount ? el("div", { class: "ac2-stat" }, "장소 및 그 외", el("b", {}, String(extraCount))) : null));
      // which shape is which, once the map shows more than people
      const shapeKey = hasPlace || hasOther ? el("div", { class: "ac2-legend" },
        el("span", {}, el("i", { class: "ac2-shapekey", "data-k": "person" }), "인물"),
        hasPlace ? el("span", {}, el("i", { class: "ac2-shapekey", "data-k": "place" }), "장소") : null,
        hasOther ? el("span", {}, el("i", { class: "ac2-shapekey", "data-k": "other" }), "사물/집단") : null) : null;
      const node = fNode && nodeOf(fNode);
      const edge = fEdge && edges.find((e) => edgeKey(e) === fEdge);
      if (node) {
        const links = edges.filter((e) => e.from === node.id || e.to === node.id);
        const ids = [...new Set(records.filter((r) => (r.participants || []).includes(node.id) || awareness(r, node.id) !== "absent").map((r) => r.id))];
        const cat = nodeCategory(node);
        panel.replaceChildren(el("div", { class: "ac2-top", style: "align-items:center" }, el("h2", { class: "ac2-h2 ac2-main" }, nameOf(node)), tag(node.id, "acc"), tag(typeLabel(node), cat === "place" ? "ok" : cat === "other" ? "warn" : "")),
          el("div", { class: "ac2-label" }, "연결된 대상"),
          links.length ? el("div", { class: "ac2-acts" }, ...links.map((e) => sbtn(nameOf(nodeOf(e.from === node.id ? e.to : e.from)), () => select("edge:" + edgeKey(e))))) : el("div", { class: "ac2-help" }, "연결 없음"),
          el("div", { class: "ac2-label" }, "관련 기억"),
          ids.length ? el("div", { class: "ac2-field" }, ...ids.map((id) => recordRow(id, [knowing(recordOf(id), node.id)]))) : el("div", { class: "ac2-help" }, "관련 기억이 없어요."));
        return;
      }
      if (edge) {
        const a = nodeOf(edge.from), b = nodeOf(edge.to);
        const veiled = graphMask && edge.mask_detail;
        const rows = (list) => el("div", { class: "ac2-field" }, ...list.map((id) => recordRow(id, veiled ? [] : [el("span", { class: "ac2-help" }, nameOf(a)), knowing(recordOf(id), edge.from), el("span", { class: "ac2-help" }, nameOf(b)), knowing(recordOf(id), edge.to)])));
        panel.replaceChildren(...nodes(el("h2", { class: "ac2-h2" }, nameOf(a) + " ↔ " + nameOf(b)),
          el("div", { class: "ac2-tags" }, (edge.shared || []).length ? tag("공유 " + edge.shared.length + "건", "acc") : null, (edge.partial || []).length ? tag("부분 인지 " + edge.partial.length + "건", "warn") : null, (edge.concealment || []).length ? tag("비밀 경계 " + edge.concealment.length + "건", "vio") : null),
          veiled ? el("div", { class: "ac2-panel" }, "비밀 가림막으로 이 연결의 자세한 인지 상태를 가렸어요.") : null,
          (edge.shared || []).length ? el("div", { class: "ac2-label" }, "함께 아는 기억") : null, (edge.shared || []).length ? rows(edge.shared) : null,
          (edge.partial || []).length ? el("div", { class: "ac2-label" }, "부분적으로 아는 기억") : null, (edge.partial || []).length ? rows(edge.partial) : null,
          (edge.concealment || []).length ? el("div", { class: "ac2-label" }, "한쪽에만 숨긴 기억") : null, (edge.concealment || []).length ? rows(edge.concealment) : null));
        return;
      }
      panel.replaceChildren(...nodes(el("h2", { class: "ac2-h2" }, "관계 요약"),
        el("div", { class: "ac2-legend" }, el("span", {}, el("i", { class: "ac2-key", style: "background:var(--acc)" }), "공유한 기억"), el("span", {}, el("i", { class: "ac2-key", style: "border:2px dotted var(--acc)" }), "부분 인지"), el("span", {}, el("i", { class: "ac2-key", style: "background:var(--vio)" }), "비밀 경계(한쪽만 앎)")),
        shapeKey,
        el("div", { class: "ac2-help" }, "두 사람이 함께 아는 비밀은 경계로 세지 않아요."),
        el("div", { class: "ac2-label" }, "비밀 경계 주요 지점"),
        barriers.length ? el("div", { class: "ac2-field ac2-relscroll" }, ...barriers.slice().sort((x, y) => y.concealment.length - x.concealment.length).map((e) => sbtn(nameOf(nodeOf(e.from)) + " ↔ " + nameOf(nodeOf(e.to)) + " (" + e.concealment.length + "건)", () => select("edge:" + edgeKey(e))))) : el("div", { class: "ac2-help" }, "비밀 경계가 없어요."),
        graphScene && !data.current_scene ? el("div", { class: "ac2-help" }, "지금 열린 장면을 Go가 알지 못해 모든 인물을 보여 줘요.") : null));
    };
    const load = async () => {
      const mine = ++reads;
      const r = await bridge("/v2/memories/graph?chat_id=" + encodeURIComponent(chatId) + (graphPlaces ? "&places=true" : "") + (graphOther ? "&include_other=1" : ""), { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) return note.show(errText(r), false);
      note.clear();
      data = r.json || {};
      // a fresh read: the quick views read their memories again when shown
      cacheGen++; detailCache.clear(); listCache = null;
      drawCounts();
      drawOptCount();
      if (!(data.nodes || []).length) {
        // 보기 설정 stays within reach: 장소 포함 or 사물/집단 포함 may bring something to draw
        mapCard.replaceChildren(el("div", { class: "ac2-relstage", style: "min-height:120px;cursor:default" }, optBtn,
          el("div", { class: "ac2-help", style: "padding:64px 16px 16px" }, "관계를 그릴 인물이 아직 없어요.")));
        drawPanel();
        panel.replaceChildren();
        return;
      }
      const { nodes, edges } = shown();
      if (focus && !nodes.some((n) => "node:" + n.id === focus) && !edges.some((e) => "edge:" + edgeKey(e) === focus)) focus = "";
      drawMap();
      drawPanel();
    };
    const redraw = () => { if (data && (data.nodes || []).length) { drawMap(); drawPanel(); } };
    // the switches: each label sits with its own switch inside one bordered
    // pill, so no switch reads as the next label's; a count from Go's
    // entity_counts sits beside the label (the label text stays as it is)
    const chip = (row, cnt) => {
      if (cnt) row.append(cnt, row.querySelector(".ac2-switch")); // label, count, then its switch
      return el("div", { class: "ac2-rel-chip" }, row);
    };
    const placeCnt = el("span", { class: "ac2-rel-cnt", title: "장소 수" }), otherCnt = el("span", { class: "ac2-rel-cnt", title: "사물/집단 수" });
    const drawCounts = () => {
      const c = (data && data.entity_counts) || {};
      placeCnt.textContent = Number(c.place) > 0 ? String(c.place) : "";
      otherCnt.textContent = Number(c.other) > 0 ? String(c.other) : "";
    };
    const tools = el("div", { class: "ac2-rel-toggles" },
      chip(toggle("ac2-graph-scene", "현재 장면만", graphScene, (v) => { graphScene = v; focus = ""; redraw(); })),
      chip(toggle("ac2-graph-places", "장소 포함", graphPlaces, (v) => { graphPlaces = v; focus = ""; return load(); }), placeCnt),
      chip(toggle("ac2-graph-other", "사물/집단 포함", graphOther, (v) => { graphOther = v; focus = ""; return load(); }), otherCnt),
      chip(toggle("ac2-graph-secrets", "비밀 경계만 강조", graphSecrets, (v) => { graphSecrets = v; redraw(); })),
      chip(toggle("ac2-graph-mask", "비밀 가리기", graphMask, (v) => { graphMask = v; if (v) purgeVeiled(); redraw(); })));
    // 중심 펼치기 follows the cast (8 or more) until the reader sets it; drawMap shows its state
    const egoRow = toggle("ac2-graph-ego", "중심 펼치기", graphEgo ?? false, (v) => { graphEgo = v; redraw(); });
    egoSwitch = egoRow.querySelector(".ac2-switch");
    tools.append(chip(egoRow));
    const bar = el("div", { class: "ac2-relbar" },
      el("label", { class: "ac2-relpick" }, el("span", { class: "ac2-help" }, "중심 인물"), center),
      el("div", { class: "ac2-relpick" }, el("span", { class: "ac2-help" }, "연결 표시"), linkSeg),
      el("div", { class: "ac2-relpick" }, el("span", { class: "ac2-help" }, "간격"), spreadSeg));
    optPanel.append(el("div", { class: "ac2-help" }, "보기만 바꿔요. 고르거나 켜고 끄는 것은 기억 선정이나 저장에 영향을 주지 않아요."), bar, tools);
    box.append(el("div", { class: "ac2-rel" }, mapCard, el("div", { class: "ac2-v3-gside" }, stats, panel)), note.node);
    load();
    liveView(box, load);
    return box;
  }

  // The list by kind (items apart, like AC1): all of them by turn, or one
  // kind; Go groups a kind (facts by mode, subjective memories by whose they
  // are) and the list heads each group. C14 이름별: Go lists a name's current
  // facts by mode, then their subjective memories, and what is about nobody
  // last; this only heads them.
  const KIND_TABS = [["", "전체"], ["event", "사건"], ["fact", "사실"], ["view", "주관 기억"], ["person", "이름별"]];
  let memoryKind = "";
  // 이름별 one name at a time: Go lists the names (people, things, places,
  // groups) and the chosen name's parts; each part is a folded box, its
  // changed values the first one. A tab is chosen by the name's stored
  // reference (two names may read the same; "" is nobody)
  let memoryPerson = null;
  const NOBODY = "특정 이름 없음(세계 규칙 등)";
  // jump: a memory another screen asked to open (memoryJump), of this chat only
  async function memoryList(part, chatId, jump) {
    let pending = jump && (!jump.chatId || jump.chatId === chatId) ? jump : null;
    // a memory opened as the parent chat's: its row stays read only in this
    // list, also when it is drawn again and Go's row does not say inherited
    let readOnlyId = null;
    const msg = msgBox();
    const kindBar = el("div", { class: "ac2-kinds", role: "group", "aria-label": "기억 종류" });
    const drawKinds = (kinds) => {
      const n = (k) => k ? kinds[k] || 0 : (kinds.event || 0) + (kinds.fact || 0) + (kinds.view || 0);
      kindBar.replaceChildren(...KIND_TABS.map(([k, label]) => el("button", { type: "button", class: "ac2-kind", "aria-pressed": String(k === memoryKind),
        on: { click: () => { memoryKind = k; return load(true); } } }, label, el("b", {}, String(n(k))))));
    };
    let lastGroup = null;
    const personBar = el("div", { class: "ac2-kinds", role: "group", "aria-label": "이름" });
    const drawPeople = (people) => {
      personBar.hidden = memoryKind !== "person" || !people.length;
      personBar.replaceChildren(...people.map((p) => el("button", { type: "button", class: "ac2-kind", "aria-pressed": String(p.ref === memoryPerson),
        ...(p.changes ? { title: "바뀐 값 " + p.changes + "개" } : {}),
        on: { click: () => { memoryPerson = p.ref; return load(true); } } },
        p.name || NOBODY, NAME_TYPE[p.type] ? el("span", { class: "ac2-help" }, " " + NAME_TYPE[p.type]) : null, el("b", {}, String(p.count)))));
    };
    // a name's changed values, oldest first: before → value of each event
    // that changed it, and each older value a later record replaced
    const changeRow = (c) => el("div", { class: "ac2-item ac2-change" },
      el("div", { class: "ac2-help" }, c.turn + "턴" + (c.date ? ", " + c.date : "") + (c.slot ? ", " + c.slot : "")),
      c.replaced ? el("div", {}, c.value, el("span", { class: "ac2-help" }, " (나중 기록으로 바뀐 옛 값)"))
        : el("div", {}, (c.before ? c.before + " → " : "") + (c.value || c.status || "") + (c.delta ? " (" + c.delta + ")" : "")),
      c.event ? el("div", { class: "ac2-help" }, c.event) : null);
    const find = el("input", { type: "search", placeholder: "본문/이름으로 찾기", "aria-label": "기억 찾기" });
    // what the top bar's search asked for: taken once, as the list opens
    if (memoryFind) { find.value = memoryFind; memoryFind = ""; }
    const list = el("div", { class: "ac2-list" });
    const more = el("button", { type: "button", class: "ac2-btn" }, "더 불러오기");
    const count = el("span", { class: "ac2-help" });
    // choosing several: a box on each row, then one confirmation for all
    const selected = new Set();
    let selectionRevision = 0;
    let choosing = false;
    const bar = el("div");
    const slot = el("div");
    const drawBar = () => {
      const remove = choosing ? sbtn("고른 기억 " + selected.size + "개 지우기", removeSome, "ac2-danger") : null;
      if (remove) remove.disabled = selected.size === 0;
      bar.replaceChildren(el("div", { class: "ac2-acts" },
        sbtn(choosing ? "고르기 끝" : "여러 개 고르기", () => { choosing = !choosing; load(true); }), remove));
    };
    const removeSome = () => {
      const ids = [...selected];
      const revision = selectionRevision;
      askHere(slot, "고른 기억 " + ids.length + "개를 지울까요? 되돌릴 수 없어요. 이 채팅에서 갈라진 분기 채팅에서도 사라져요. 한 턴의 기억을 모두 지우면 그 턴은 다시 만들어요(평론가를 한 번 불러 비용이 들어요).", "삭제", async () => {
        if (revision !== selectionRevision) return;
        const r = await bridge("/v2/memories/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, ids }) });
        if (r.ok) {
          if (list.isConnected && revision === selectionRevision) await load(true, Math.max(1, offset - ids.length));
          else await refreshShown();
          const remade = (r.json && r.json.remade) || [];
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요. 이번 턴 주입 화면에서 진행을 볼 수 있어요.", true);
        }
        return r;
      });
    };
    // choosing a whole group (a turn in 전체, a mode or an owner in a kind)
    // with one box on its head; rows of it a later page brings come checked
    const groups = new Map();
    const choose = (pick, id, on) => {
      if (pick.disabled) return;
      pick.checked = on;
      if (selected.has(id) === on) return;
      if (on) selected.add(id); else selected.delete(id);
      selectionRevision++;
      slot.replaceChildren();
    };
    const groupHead = (g, n) => {
      const entry = { box: null, rows: [], body: null };
      groups.set(g, entry);
      if (n !== undefined) { // a person's part: folded, opened by its head
        const label = g + " " + n + "개";
        let head = label;
        if (choosing) {
          entry.box = el("input", { type: "checkbox", class: "ac2-check", style: "margin:0", "aria-label": g + " 기억 모두 고르기" });
          entry.box.addEventListener("change", () => { for (const [pick, id] of entry.rows) choose(pick, id, entry.box.checked); drawBar(); });
          entry.box.addEventListener("click", (e) => e.stopPropagation());
          head = el("span", { style: "display:inline-flex;gap:8px;align-items:center" }, entry.box, label);
        }
        entry.body = el("div");
        return el("details", { class: "ac2-fold" }, el("summary", { class: "ac2-group", style: "cursor:pointer;min-height:36px;display:flex;align-items:center" }, head), entry.body);
      }
      if (!choosing) return el("div", { class: "ac2-group" }, g);
      entry.box = el("input", { type: "checkbox", class: "ac2-check", style: "margin:0", "aria-label": g + " 기억 모두 고르기" });
      entry.box.addEventListener("change", () => { for (const [pick, id] of entry.rows) choose(pick, id, entry.box.checked); drawBar(); });
      return el("label", { class: "ac2-group", style: "display:flex;gap:8px;align-items:center;cursor:pointer" }, entry.box, g + " 모두 고르기");
    };
    let offset = 0, total = 0;
    let reads = 0, drawnRead = 0; // only the latest read draws: an older answer cannot add rows after it
    const beforeDelete = () => {
      const before = reads, reading = drawnRead !== reads;
      return async (m, item, remade) => {
        // Invalidate a pending page read: it may have used the old offset.
        const changedPage = reading || before !== reads;
        drawnRead = ++reads;
        offset--;
        total--;
        if (remade.length || changedPage) {
          await load(true, Math.max(1, offset));
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억이 모두 지워져 그 턴을 다시 만들고 있어요.", true);
          return;
        }
        item.remove();
        selected.delete(m.id);
        selectionRevision++;
        for (const entry of groups.values()) {
          entry.rows = entry.rows.filter(([, id]) => id !== m.id);
        }
        drawBar();
        more.hidden = offset >= total;
        count.textContent = "기억 " + total + "개" + (find.value.trim() ? " 찾음" : "");
      };
    };
    const load = async (reset, limit = MEM_PAGE) => {
      const mine = ++reads;
      msg.clear();
      if (reset) { offset = 0; list.replaceChildren(); selected.clear(); selectionRevision++; if (!(activeBox && slot.contains(activeBox))) slot.replaceChildren(); lastGroup = null; groups.clear(); }
      drawBar();
      const q = encodeURIComponent(find.value.trim());
      const kind = memoryKind;
      const who = kind === "person" && memoryPerson !== null ? "&person=" + encodeURIComponent(memoryPerson) : "";
      const res = await bridge("/v2/memories?chat_id=" + encodeURIComponent(chatId) + "&q=" + q + (kind ? "&kind=" + kind : "") + who + "&offset=" + offset + "&limit=" + limit, { method: "GET" });
      if (mine !== reads) return;
      if (!res.ok) { pending = null; return msg.show(errText(res), false); }
      const v = res.json;
      drawKinds(v.kinds || {});
      const people = v.people || [];
      // the first person until one is chosen, or when the chosen one is gone
      if (kind === "person" && people.length && !people.some((p) => p.ref === memoryPerson)) { memoryPerson = people[0].ref; return load(true); }
      drawPeople(people);
      const partCount = new Map(Object.entries(v.group_counts || {}));
      const changes = offset === 0 && kind === "person" ? v.changes || [] : [];
      if (changes.length) {
        list.append(el("details", { class: "ac2-fold" }, el("summary", { class: "ac2-group", style: "cursor:pointer;min-height:36px;display:flex;align-items:center" }, "바뀐 값 " + changes.length + "개"),
          el("div", {}, ...changes.map(changeRow))));
      }
      for (const row of v.memories) {
        const asked = pending && pending.id === row.id ? pending : null;
        if (asked) { pending = null; if (asked.readOnly) readOnlyId = row.id; }
        const m = row.id === readOnlyId ? { ...row, inherited: true } : row;
        const g = v.group_by_id[m.id];
        if (g !== lastGroup) { if (!groups.has(g)) list.append(groupHead(g, kind === "person" ? partCount.get(g) || 0 : undefined)); lastGroup = g; }
        let pick = null;
        if (choosing) {
          const entry = groups.get(g);
          pick = el("input", { type: "checkbox", class: "ac2-check", "aria-label": m.turn + "턴 기억 고르기" });
          pick.disabled = !!m.inherited;
          pick.addEventListener("change", () => {
            choose(pick, m.id, pick.checked);
            if (entry.box) entry.box.checked = entry.rows.every(([p]) => p.disabled || p.checked);
            drawBar();
          });
          entry.rows.push([pick, m.id]);
          if (entry.box && entry.box.checked) choose(pick, m.id, true);
        }
        (groups.get(g).body || list).append(memoryCard(chatId, m, pick, beforeDelete, asked));
      }
      offset += v.memories.length;
      total = v.total;
      if (choosing) drawBar(); // rows a checked group head brought in count too
      count.textContent = "기억 " + v.total + "개" + (find.value.trim() ? " 찾음" : "") + (kind === "person" && v.replaced ? ", 새 값으로 바뀐 옛 기억 " + v.replaced + "개는 각 이름의 \"바뀐 값\"에서 볼 수 있어요" : "");
      more.hidden = offset >= v.total;
      if (!v.total && !changes.length) list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, find.value.trim() ? "찾는 기억이 없어요." : kind === "person" ? "이름에 대한 사실/주관 기억이 아직 없어요." : kind ? KIND_TEXT[kind] + " 기억이 아직 없어요." : "이 채팅에는 아직 기억이 없어요.")));
      drawnRead = mine;
      // The backend caps a page; rebuilding a longer loaded prefix takes
      // further reads from the actual number of rows already returned.
      if (v.memories.length > 0 && v.memories.length < limit && !more.hidden) await load(false, limit - v.memories.length);
      // a memory opened from the relationship graph or 이번 턴 주입: the next pages are read
      // until its row (and its editor) is drawn, at most 20 pages
      if (pending && mine === reads) {
        if (!more.hidden && jumpPages++ < 20) return load(false);
        msg.show("고른 기억 " + pending.id + "을 이 목록에서 찾지 못했어요.", false);
        pending = null;
      }
    };
    let jumpPages = 0;
    let timer = null;
    find.addEventListener("input", () => { clearTimeout(timer); timer = setTimeout(() => load(true), 300); });
    more.addEventListener("click", () => load(false));
    part.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "기억"), count), find),
      kindBar, personBar, bar, slot, list, more, msg.node);
    liveView(list, () => load(true)); // its own list: part is shared by the sub tabs
    await load(true);
  }

  // Stored turns, read only (AC1's turn delete becomes clearing or remaking
  // the turn's memories).
  const TURN_STATE = { made: ["만듦", "acc"], waiting: ["대기", "warn"], failed: ["실패", "bad"], none: ["없음", ""] };
  function memoryTurnsBox(chatId) {
    const box = el("div", { class: "ac2-field", style: "gap:14px" });
    const list = el("div", { class: "ac2-list" });
    const more = el("button", { type: "button", class: "ac2-btn" }, "더 불러오기");
    const note = msgBox();
    let offset = 0, reads = 0; // only the latest read draws
    const load = async (reset) => {
      const mine = ++reads;
      more.disabled = true;
      note.clear();
      try {
        if (reset) { offset = 0; list.replaceChildren(); }
        const r = await bridge("/v2/chats/turns?chat_id=" + encodeURIComponent(chatId) + "&offset=" + offset + "&limit=" + MEM_PAGE, { method: "GET" });
        if (mine !== reads) return;
        if (!r.ok) return note.show(errText(r), false);
        for (const t of r.json.turns) {
          const slot = el("div");
          const [stateText, tone] = TURN_STATE[t.state] || [t.state, ""];
          const user = el("div", { class: "ac2-text ac2-clamp" }, t.user);
          const reply = el("div", { class: "ac2-text ac2-clamp" }, t.reply);
          // a turn whose memories are deleted is made again, so the turn has
          // one action: make it again
          const ask = () => askHere(slot, t.turn + "턴의 기억을 다시 만들까요? 평론가를 한 번 불러 비용이 들어요. 지금 기억은 새 결과로 바뀌어요.",
            "다시 만들기", async () => {
              const res = await bridge("/v2/memories/turn/remake", { method: "POST", body: JSON.stringify({ chat_id: chatId, turn: t.turn, ...(t.turn_id ? { turn_id: t.turn_id } : {}) }) });
              if (res.ok) await refreshShown();
              return res;
            }, true);
          let wide = false;
          const widen = sbtn("펼치기", () => {
            wide = !wide;
            for (const x of [user, reply]) x.className = "ac2-text" + (wide ? "" : " ac2-clamp");
            widen.textContent = wide ? "접기" : "펼치기";
          });
          const acts = el("div", { class: "ac2-acts" }, widen);
          // a turn off in the host (disabled / OOC) is never made: no remake
          if (!t.inherited && !t.off) acts.append(sbtn("이 턴 다시 만들기", ask));
          const tags = el("div", { class: "ac2-tags" }, tag(stateText, tone));
          if (t.off) tags.append(tag("사용 안 함(OOC)", "warn"));
          list.append(el("div", { class: "ac2-item" },
            el("div", { class: "ac2-top" }, el("span", { class: "ac2-num ac2-label" }, t.turn + "턴"),
              el("div", { class: "ac2-main ac2-meta" }, "기억 " + t.memories + "개" + (t.inherited ? ", 부모 채팅에서 읽음" : "")),
              tags),
            ...(t.off ? [el("div", { class: "ac2-help" }, "사용 안 함(OOC)으로 꺼진 턴이라 기억을 만들지 않아요")] : []),
            el("div", { class: "ac2-help" }, "사용자"), user, el("div", { class: "ac2-help" }, "응답"), reply, acts, slot));
        }
        offset += r.json.turns.length;
        more.hidden = offset >= r.json.total;
        if (!r.json.total) list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, "저장된 대화 원문이 없어요.")));
      } finally { if (mine === reads) more.disabled = false; }
    };
    more.addEventListener("click", () => load(false));
    box.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "대화 원문"),
      el("span", { class: "ac2-help" }, "백엔드에 저장된 원문이에요. 읽기만 하고, 턴마다 기억을 지우거나 다시 만들 수 있어요. 실패한 턴은 채팅의 지난 대화로 기억 만들기(콜드 스타트)에서 한 번에 다시 만들어요.")), sbtn("새로고침", () => load(true))),
      note.node, list, more);
    load(true);
    liveView(box, () => load(true));
    return box;
  }

