  // The merge preview as lines: counts Go read (a "?" where a read failed) and its warnings.
  const MERGE_WARN = { same_name_other_targets: "같은 이름을 쓰는 다른 대상이 있어요. 정말 같은 것인지 확인해 주세요.", same_name_distinct_ids: "같은 이름이 서로 다른 기록으로 저장돼 있어요.",
    different_types: "두 이름의 종류가 달라요(예: 인물과 물건).", protected_name_change: "비밀 표시(숨김/모름)에 쓰인 이름이 바뀌어요.",
    explicit_relation_conflict: "이미 별명/변장 관계가 기록된 항목이라 자동 일괄 합치기에서 제외했어요.",
    protection_check_unavailable: "비밀 보호 여부를 확인하지 못해 자동 일괄 합치기에서 제외했어요." };
  function mergePreviewLines(v) {
    const c = v.counts || {}, n = (k) => c[k] ? (c[k].status === "available" && c[k].count != null ? c[k].count : "?") : 0;
    const out = [el("div", {}, "합치면 바뀌는 기억 " + n("memories") + "개(사건 " + n("memories_event") + ", 사실 " + n("memories_fact") + ", 주관 " + n("memories_view") + "), 바뀐 값 " + n("effects") + ", 연결 " + n("links") + ", 누가 아는가 " + n("awareness") + ", 다른 이름 " + n("user_aliases") + "개")];
    if (n("other_sessions")) out.push(el("div", {}, "이 이름을 물려받은 다른 채팅 " + n("other_sessions") + "개의 기억도 함께 바뀌어요."));
    out.push(el("div", {}, "다시 만들 임베딩 문서 " + n("flat_documents") + "개, 문맥 문서 " + n("contextual_documents") + "개"));
    for (const w of v.warnings || []) out.push(el("div", { class: "ac2-warn" }, MERGE_WARN[w] || w));
    if (Object.values(c).some((x) => x && x.status !== "available")) out.push(el("div", {}, "일부 수는 읽지 못해 ?로 보여요."));
    return out;
  }
  // Names: renamed, or merged into another (the merged one stays an alias).
  const NAME_TYPE = { person: "인물", place: "장소", thing: "물건", group: "무리" };
  function memoryNamesBox(chatId) {
    const box = el("div", { class: "ac2-field ac2-v3-names", style: "gap:14px" });
    const list = el("div", { class: "ac2-list" });
    const note = msgBox();
    const dedupSlot = el("div");
    // told above the list while Go's plan holds names that read the same
    const dupBanner = el("div", { class: "ac2-v3-alert", "data-tone": "acc", role: "status" });
    dupBanner.hidden = true;
    const caseSlot = el("div", { class: "ac2-box" });
    caseSlot.hidden = true;
    const bulkLabel = "같은 이름/종류 한꺼번에 합치기";
    let reads = 0, bgPreviewReads = 0, clickPreviewReads = 0;
    let label = Object.create(null);
    const typeLabel = (type) => NAME_TYPE[String(type || "").trim().toLowerCase()] || type || "이름";
    const previewPair = (keep, merge) => bridge("/v2/names/merge/preview", { method: "POST", body: JSON.stringify({ chat_id: chatId, keep, merge }) });
    const mergePair = async (keep, merge) => {
      const res = await bridge("/v2/names/merge", { method: "POST", body: JSON.stringify({ chat_id: chatId, keep, merge }), timeoutMs: 0 });
      if (res.ok) await refreshShown();
      return res;
    };
    const showCaseCandidates = (groups) => {
      caseSlot.hidden = !groups.length;
      caseSlot.replaceChildren();
      if (!groups.length) return;
      caseSlot.append(el("div", { class: "ac2-label" }, "대소문자만 다른 이름 후보"),
        el("div", { class: "ac2-help" }, "대소문자만 다른 이름이에요. 자동으로 합치지 않으니 같은 대상일 때만 미리보고 합쳐 주세요."));
      for (const { type, items: [keep, ...variants] } of groups) {
        const slot = el("div");
        let asked = 0;
        const preview = async (other) => {
          if (busyHere(slot)) return;
          const mine = ++asked;
          slot.replaceChildren(el("div", { class: "ac2-help" }, "합치면 무엇이 바뀌는지 확인하는 중…"));
          const p = await previewPair(keep.id, other.id);
          if (mine !== asked || !slot.isConnected) return;
          if (!p.ok) {
            slot.replaceChildren(el("div", { class: "ac2-err" }, "바뀔 내용을 미리 읽지 못했어요. " + errText(p)));
            return;
          }
          if (askHere(slot, other.name + " → " + keep.name + "으로 합쳐요.", "합치기", () => mergePair(keep.id, other.id))) {
            slot.querySelector(".ac2-say").append(...mergePreviewLines(p.json));
          }
        };
        caseSlot.append(el("div", { class: "ac2-field" },
          el("div", {}, tag(typeLabel(type)), " " + keep.name + " (기억 " + keep.memories + "개)"),
          ...variants.filter((other) => other.name.trim() !== keep.name.trim()).map((other) => el("div", { class: "ac2-acts" }, other.name + " (기억 " + other.memories + "개)",
            sbtn("미리보고 합치기", () => preview(other)))), slot));
      }
    };
    const readDedup = async (includeCounts) => {
      const mine = includeCounts ? ++clickPreviewReads : ++bgPreviewReads;
      const p = await bridge("/v2/names/dedup/preview", { method: "POST", body: JSON.stringify({ chat_id: chatId, include_counts: includeCounts }) });
      if (mine !== (includeCounts ? clickPreviewReads : bgPreviewReads)) return;
      if (!p.ok) {
        if (includeCounts) note.show(p.status === 404 ? "현재 백엔드에서는 일괄 합치기 미리보기를 지원하지 않아요." : "일괄 합치기를 미리 읽지 못했어요. " + errText(p), false);
        return;
      }
      const plan = p.json, s = plan.summary;
      const groups = plan.exact_groups || [];
      if (!includeCounts) {
        bulk.replaceChildren(bulkLabel + (groups.length ? " (" + s.merge_count + "개)" : ""));
        dupBanner.hidden = !groups.length;
        dupBanner.replaceChildren(...(groups.length ? [el("div", { class: "ac2-main" }, "이름과 종류가 같은 중복이 " + s.merge_count + "개 있어요.",
          el("small", {}, "무엇이 바뀌는지 먼저 보여 준 뒤에 합쳐요.")), sbtn("미리 보고 합치기", askBulk)] : []));
        showCaseCandidates(plan.case_candidates || []);
        return;
      }
      const nameOf = (n) => (n.name || label[n.id] || n.id) + " (" + typeLabel(n.type) + ")";
      const skipped = (plan.skipped_groups || []).map((g) =>
        el("div", { class: "ac2-warn" }, nameOf(g.keep) + ", " + (MERGE_WARN[g.skip_reason] || g.skip_reason)));
      if (skipped.length) skipped.unshift(el("div", { class: "ac2-label" }, "일괄 합치기에서 제외된 묶음"));
      if (!groups.length) {
        dedupSlot.replaceChildren(el("div", { class: "ac2-help" }, "이름과 종류가 완전히 같은 중복 항목이 없어요."), ...skipped);
        return;
      }
      const count = (k) => s[k]?.status === "available" ? s[k].count : "?";
      const others = count("other_sessions");
      if (askHere(dedupSlot, s.group_count + "개 묶음에서 중복 " + s.merge_count + "개를 한꺼번에 합쳐요(기억이 가장 많은 항목을 남겨요).", "한꺼번에 합치기", async () => {
        const res = await bridge("/v2/names/dedup", { method: "POST", body: JSON.stringify({ chat_id: chatId, plan_token: plan.plan_token }), timeoutMs: 0 });
        if (res.ok) {
          dedupSlot.replaceChildren();
          await refreshShown();
          note.show("중복 이름 " + res.json.merged_count + "개(" + res.json.merged_groups + "개 묶음)를 합쳤어요. 합친 이름은 아래에서 개별 되돌리기할 수 있어요.", true);
        } else if (res.code === "dedup_plan_changed") {
          await load();
          note.show(ERR_TEXT.dedup_plan_changed, false);
        }
        return res;
      })) {
        dedupSlot.querySelector(".ac2-say").append(
          el("div", {}, "바뀌는 기억 " + count("memories") + "개" + (others ? ", 다른 채팅 " + others + "개" : "")),
          el("div", {}, "다시 만들 임베딩 문서 " + count("flat_documents") + "개, 문맥 문서 " + count("contextual_documents") + "개"),
          ...groups.map((g) => el("div", {}, nameOf(g.keep) + ": 남길 항목 기억 " + g.keep.memories + "개 ← 합칠 항목 " +
            g.merges.length + "개 (기억 " + g.merges.map((n) => n.memories + "개").join(", ") + ")")),
          ...skipped);
      }
    };
    const askBulk = () => {
      if (busyHere(dedupSlot)) return undefined;
      note.clear();
      dedupSlot.replaceChildren();
      return readDedup(true);
    };
    const bulk = sbtn(bulkLabel, askBulk);
    // the cards of the kinds not ticked are only hidden, so what is typed in one stays
    const cards = []; // [name, card]
    const kindNote = el("div", { class: "ac2-help", role: "status" });
    kindNote.hidden = true;
    const drawKinds = () => {
      for (const [n, card] of cards) card.hidden = !kinds.shows(n);
      const shown = cards.filter(([n]) => kinds.shows(n)).length;
      kinds.node.hidden = !cards.length;
      list.hidden = cards.length > 0 && !shown;
      kindNote.hidden = shown === cards.length;
      kindNote.textContent = kindNote.hidden ? "" : kinds.none() ? NO_KIND_TEXT : shown ? "이름 " + cards.length + "개 가운데 " + shown + "개를 보여 줘요." : "고른 종류의 이름이 없어요.";
    };
    const kinds = nameKindBar(drawKinds);
    const load = async () => {
      const mine = ++reads;
      note.clear();
      dedupSlot.replaceChildren();
      bulk.replaceChildren(bulkLabel);
      dupBanner.hidden = true;
      showCaseCandidates([]);
      const pending = bridge("/v2/names?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      readDedup(false).catch(recordPluginError);
      const r = await pending;
      if (mine !== reads) return;
      if (!r.ok) return note.show(r.code === "store_failed" ? "이름 목록을 읽지 못했어요. 새로고침해 주세요." : errText(r), false);
      list.replaceChildren();
      cards.length = 0;
      const names = r.json.names;
      for (const n of names) {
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
        const merge = () => {
          const target = el("select", { "aria-label": n.name + "을 합칠 이름" }, el("option", { value: "" }, "남길 이름 고르기"));
          for (const other of names) if (other.id !== n.id && !other.inherited) target.append(el("option", { value: other.id }, other.name));
          // what the merge would change, read from Go before it is confirmed (C17)
          const preview = el("div", { class: "ac2-help" });
          let asked = 0;
          target.addEventListener("change", async () => {
            const mine = ++asked;
            preview.replaceChildren();
            if (!target.value) return;
            preview.textContent = "합치면 무엇이 바뀌는지 확인하는 중…";
            const p = await previewPair(target.value, n.id);
            if (mine !== asked) return;
            preview.textContent = p.ok ? "" : "바뀔 내용을 미리 읽지 못했어요. 합치기는 그대로 할 수 있어요.";
            if (p.ok) preview.append(...mergePreviewLines(p.json));
          });
          if (!askHere(slot, "", "합치기", async () => {
            if (!target.value) return { ok: false, code: "pick_name" };
            return mergePair(target.value, n.id);
          })) return;
          slot.querySelector(".ac2-say").replaceChildren(el("span", {}, n.name + "을(를) 같은 인물/물건으로 합쳐요. 참조는 남길 이름으로 옮기고, 이 이름은 다른 이름(별명)으로 남아요. "), target, preview);
        };
        const card = el("div", { class: "ac2-item" },
          el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, n.name),
            el("div", { class: "ac2-meta" }, "기억 " + n.memories + "개, 다른 이름 " + (n.aliases.join(", ") || "없음") + (n.inherited ? ", 부모 채팅에서 읽음" : ""))),
            el("div", { class: "ac2-tags" }, tag(typeLabel(n.type)))),
          n.inherited ? null : el("div", { class: "ac2-acts" }, sbtn("이름 고치기", rename), sbtn("같은 것과 합치기", merge)), slot);
        cards.push([n, card]);
        list.append(card);
      }
      kinds.count(names);
      drawKinds();
      if (!names.length) list.append(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, "저장된 이름이 없어요.")));
      // merges that kept a record can be undone (C17); older ones cannot
      label = Object.create(null);
      for (const n of names) { label[n.id] = n.name; (n.alias_ids || []).forEach((id, i) => { label[id] = (n.aliases || [])[i] || id; }); }
      merged.replaceChildren(...(r.json.merges || []).map((g) => {
        const slot = el("div");
        const undo = () => askHere(slot, (label[g.merge] || g.merge) + "을(를) " + (label[g.keep] || g.keep) + "에서 다시 떼어 낼까요? 합칠 때 옮긴 참조를 원래대로 돌리고, 다음 기억 찾기부터 따로 쓰여요.", "되돌리기", async () => {
          const res = await bridge("/v2/names/unmerge", { method: "POST", body: JSON.stringify({ chat_id: chatId, merge_id: g.merge_id }), timeoutMs: 0 });
          if (res.ok) { row.remove(); await refreshShown(); }
          return res.code === "no_record" ? { ok: false, code: "unmerge_no_record" } : res;
        });
        const row = el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main" }, (label[g.merge] || g.merge) + " → " + (label[g.keep] || g.keep) + " 합침"), sbtn("되돌리기", undo)), slot);
        return row;
      }));
      mergedHead.hidden = !(r.json.merges || []).length;
    };
    const merged = el("div", { class: "ac2-list" });
    const mergedHead = el("div", { class: "ac2-label" }, "합친 이름");
    box.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "이름 정리"),
      el("span", { class: "ac2-help" }, "인물/장소/물건의 이름이에요. 고친 이름과 합친 별명은 다음 기억 찾기부터 쓰여요.")), sbtn("새로고침", load)),
      dupBanner, el("div", { class: "ac2-v3-namebar" }, kinds.node, el("div", { class: "ac2-acts" }, bulk)), note.node, dedupSlot, caseSlot, kindNote, list, mergedHead, merged);
    load();
    liveView(box, load);
    return box;
  }

  // Worldline: the backend's map of a chat's turns, growing from turn 1 at
  // the bottom; the backend folds what it does not show, so a long chat
  // stays a short map. Drag to move, wheel or two fingers to zoom, a node to
  // see its turn.
  const WL_ROW = 64;
  const VERSION_TEXT = { reroll: "리롤", edit: "수정" };
  function svgEl(tag, attrs, ...kids) {
    const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === "on") for (const [ev, fn] of Object.entries(v)) e.addEventListener(ev, fn);
      else e.setAttribute(k, v);
    }
    for (const k of kids) if (k !== null && k !== undefined) e.append(k);
    return e;
  }
  function clip(s, n) {
    s = String(s || "");
    return s.length > n ? s.slice(0, n) + "…" : s;
  }
  // 타임라인 (UI v3): the backend's map of a chat's turns as one rail from left
  // to right (the backend folds what it does not show, so a long chat stays a
  // short map), and under it the same turns as a list. A turn pressed on
  // either opens in place: what was said, the answer, and the memories made
  // from it. The order of the list and the map's zoom are kept while the
  // settings stay loaded.
  let wlSortV3 = "desc", wlZoomV3 = 1;
  const PROP_STATUS = Object.freeze({ available: "원문 일치", revised: "원문 수정됨", rerolled: "리롤됨", deleted: "삭제됨", out_of_scope: "범위 밖", unverified: "확인 불가" });
  const propStatus = (status) => Object.hasOwn(PROP_STATUS, status) ? PROP_STATUS[status] : PROP_STATUS.unverified;

  function propArchive(chatId, current) {
    const base = "?chat_id=" + encodeURIComponent(chatId);
    const list = el("div", { class: "ac2-list" }), work = el("div", { class: "ac2-field" });
    const note = msgBox();
    const read = (path, extra = "") => bridge(path + base + extra + "&include_secret=" + includeStorySecrets(), { method: "GET" });
    const post = (path, data) => bridge(path, { method: "POST", body: JSON.stringify({ chat_id: chatId, ...data }) });
    const veil = sbtn("", () => {
      graphMask = !graphMask;
      return load();
    });
    const box = sb1("극중 소품 원문함", "타임라인에서 턴을 열고 ‘소품 등록’을 눌러 주세요.",
      el("div", { class: "ac2-acts" }, veil, sbtn("소품 목록 새로고침", () => load())), note.node, work, list);
    let listRead = 0, actionRead = 0;
    const startAction = (...children) => { work.replaceChildren(...nodes(...children)); return ++actionRead; };
    const live = () => current() && box.isConnected;
    const active = (readID, include) => live() && readID === actionRead && include === includeStorySecrets();
    const open = async (id) => {
      const mine = startAction(setHelp("원문 읽는 중…")), include = includeStorySecrets();
      const r = await read("/v2/props/open", "&id=" + encodeURIComponent(id));
      if (!active(mine, include)) return;
      if (!r.ok) { work.replaceChildren(setHelp(errText(r))); return; }
      const { prop, status, text } = r.json;
      work.replaceChildren(el("div", { class: "ac2-item" }, el("b", {}, prop?.title || "소품 원문"),
        tag(propStatus(status), status === "available" ? "ok" : "warn"),
        status === "available" && typeof text === "string" ? el("div", { class: "ac2-pre" }, text) : null));
    };
    const remove = (p) => {
      const slot = el("div");
      startAction(slot);
      return askHere(slot, "‘" + p.title + "’ 소품을 원문함에서 지울까요?", "소품 지우기", async () => {
        const r = await post("/v2/props/delete", { id: p.id });
        if (r.ok && live()) await load();
        return r;
      });
    };
    const load = async () => {
      const mine = ++listRead;
      startAction();
      note.clear();
      veil.textContent = graphMask ? "비밀 보이기" : "비밀 가리기";
      list.replaceChildren(setHelp("소품 읽는 중…"));
      const r = await read("/v2/props");
      if (mine !== listRead || !live()) return;
      if (!r.ok) { list.replaceChildren(); return note.show(errText(r), false); }
      if (r.json.enabled === false) { box.remove(); return; }
      const props = r.json.props || [];
      list.replaceChildren(...(props.length ? props.map((p) => el("div", { class: "ac2-item" },
        el("div", { class: "ac2-top" }, el("b", { class: "ac2-main" }, p.title), tag(p.kind || "기타"),
          p.locator?.turn > 0 ? tag(p.locator.turn + "턴") : null, tag(propStatus(p.status), p.status === "available" ? "ok" : "warn")),
        el("div", { class: "ac2-acts" }, sbtn("원문 열기", () => open(p.id)), sbtn("소품 정보 고치기", () => edit(p)), sbtn("소품 삭제", () => remove(p)))))
        : [setHelp("등록한 소품이 없어요.")]));
    };
    const edit = (p, source) => {
      const title = el("input", { id: "ac2-prop-title", value: p?.title || "" });
      const kind = el("input", { id: "ac2-prop-kind", value: p?.kind || "" });
      const secret = el("input", { type: "checkbox", class: "ac2-check" });
      secret.checked = p?.secret === true;
      const message = msgBox();
      const mine = actionRead + 1;
      const save = sbtn(p ? "소품 정보 저장" : "원문함에 등록", async () => {
        if (writing) return message.show(BUSY_TEXT, false);
        const metadata = { title: title.value.trim(), kind: kind.value.trim(), secret: secret.checked };
        if (!metadata.title) return message.show("소품 제목을 넣어 주세요.", false);
        const locator = source?.locator();
        if (!p && !locator) return message.show("원문 행에서 시작과 끝 범위를 골라 주세요.", false);
        message.clear();
        save.disabled = true;
        const r = await oneWrite(() => p ? post("/v2/props/update", { id: p.id, ...metadata }) : post("/v2/props", { ...metadata, locator }), null, message.node);
        save.disabled = false;
        if (mine !== actionRead || !live()) return;
        if (!r.ok) return message.show(r.json?.status ? propStatus(r.json.status) : errText(r), false);
        return load();
      }, "ac2-primary");
      startAction(source?.node || null, setField("ac2-prop-title", "제목", title), setField("ac2-prop-kind", "종류", kind),
        el("label", { class: "ac2-row" }, secret, "비밀 소품"), el("div", { class: "ac2-acts" }, save, sbtn("취소", () => startAction())), message.node);
    };
    const register = async (turnID) => {
      if (!live()) return;
      const mine = startAction(setHelp("턴의 원문 행을 읽는 중…")), include = includeStorySecrets();
      try { box.scrollIntoView({ block: "nearest" }); } catch (_) { /* the pane may not support scrolling */ }
      const r = await read("/v2/props/turn-rows", "&turn_id=" + encodeURIComponent(turnID));
      if (!active(mine, include)) return;
      if (!r.ok) { work.replaceChildren(setHelp(errText(r))); return; }
      const rows = r.json.rows || [];
      if (!rows.length) { work.replaceChildren(setHelp("이 턴에 고를 수 있는 원문 행이 없어요.")); return; }
      const rowPicker = el("select", { id: "ac2-prop-row" }, ...rows.map((row, i) => el("option", { value: i },
        (row.row_role === "user" ? "입력" : row.row_role === "assistant" ? "응답" : row.row_role) + " " + (i + 1))));
      const source = el("textarea", { class: "ac2-area ac2-wide", rows: "5", readonly: "readonly", "aria-label": "소품 원문 범위 선택" });
      const bound = (id) => el("input", { id: "ac2-prop-" + id, type: "number", min: "0", step: "1" });
      const start = bound("start"), end = bound("end");
      const row = () => rows[Number(rowPicker.value)];
      const showRow = () => { source.value = row().text; start.value = end.value = ""; };
      rowPicker.addEventListener("change", showRow);
      showRow();
      // A textarea normalizes CRLF. Convert its selection offsets back to the live row's UTF-16 offsets.
      const takeSelection = () => {
        if (!(source.selectionEnd > source.selectionStart)) return;
        const units = row().text.match(/\r\n|[\s\S]/g);
        start.value = units.slice(0, source.selectionStart).join("").length;
        end.value = units.slice(0, source.selectionEnd).join("").length;
      };
      source.addEventListener("select", takeSelection);
      const locator = () => {
        const { text, ...coordinates } = row();
        const a = Number(start.value), b = Number(end.value);
        if (!start.value || !end.value || !Number.isSafeInteger(a) || !Number.isSafeInteger(b) || a < 0 || a >= b || b > text.length) return null;
        return { ...coordinates, span_unit: "utf16", start: a, end: b };
      };
      edit(null, { locator, node: el("div", { class: "ac2-field" }, setField("ac2-prop-row", "원문 행", rowPicker), source,
        setHelp("원문을 드래그하거나 UTF-16 위치를 직접 입력하세요. 시작은 포함하고 끝은 제외해요."),
        setField("ac2-prop-start", "시작 위치", start), setField("ac2-prop-end", "끝 위치", end)) });
    };
    return { box, load, register };
  }

  async function worldlineTab(body, chatId, readStory) {
    const msg = msgBox();
    const openChat = (await chatInView()).open;
    chatId = chatId || (await chatInView()).id;
    if (!chatId) { body.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
    const enc = encodeURIComponent(chatId);
    const elsewhere = chatId !== openChat;
    let opened = ""; // the one fold opened on this map (opening another folds it again)
    let shown = null; // the worldline last read
    let past = null; // the chats attached before this one (read once, with the first map)
    let selected = 0, selectionRead = 0;
    const nodeOf = new Map(), rowOf = new Map(); // turn -> its mark on the map, its row in the list
    let xOf = new Map(); // turn -> where it sits along the rail
    const other = (chat) => async () => { body.replaceChildren(); await worldlineTab(body, chat, readStory); };
    const story = readStory?.();
    let archive = null;
    const count = el("small", {});
    const where = el("div", { class: "ac2-v3-sub" });
    const svg = svgEl("svg", { class: "ac2-v3-lsvg", role: "group", "aria-label": "이야기 지도" });
    const map = el("div", { class: "ac2-v3-lmap", tabindex: "0", "aria-label": "이야기 지도, 옆으로 넘겨 봐요" }, svg);
    const list = el("div", { class: "ac2-v3-rows ac2-v3-turns" });
    // the map's width; 640 where it cannot be measured (the fake DOM of the tests)
    const mapWidth = () => { const w = Number(map.clientWidth); return w > 0 ? w : 640; };
    let drawnWidth = 0, drawnHeight = 0;
    // the canvas is never narrower than the pane that holds it
    const sizeMap = () => {
      if (!drawnWidth) return;
      const w = Math.max(drawnWidth, mapWidth());
      svg.setAttribute("width", String(w));
      svg.setAttribute("viewBox", "0 0 " + w + " " + drawnHeight);
    };
    if (typeof ResizeObserver === "function") {
      try {
        const ro = new ResizeObserver(() => { if (map.isConnected === false) { ro.disconnect(); return; } sizeMap(); });
        ro.observe(map);
      } catch (_) { /* the map keeps the width it was drawn with */ }
    }
    const center = (x) => { try { map.scrollLeft = Math.max(0, x - mapWidth() / 2); } catch (_) {} };
    const toFirst = () => { try { map.scrollLeft = 0; } catch (_) {} };
    const toNow = () => center(drawnWidth);
    const press = (g, fn) => {
      g.addEventListener("click", () => fn());
      g.addEventListener("keydown", (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); fn(); } });
    };
    // the turn open now, on the map and in the list (a row closed forgets what it showed)
    const mark = () => {
      for (const [turn, g] of nodeOf) g.setAttribute("data-sel", String(turn === selected));
      for (const [turn, r] of rowOf) {
        const on = turn === selected;
        r.head.setAttribute("aria-expanded", String(on));
        r.node.setAttribute("data-open", String(on));
        if (!on) r.open.replaceChildren();
      }
    };
    // a turn opened in place: what was said and answered on the left, the
    // memories made from it on the right (one column on a narrow screen)
    const select = async (turn, turnId, fromMap) => {
      const row = rowOf.get(turn);
      if (!row) return;
      const mine = ++selectionRead;
      selected = turn;
      mark();
      row.open.replaceChildren(el("div", { class: "ac2-help" }, turn + "턴을 불러오는 중…"));
      if (fromMap) { try { row.node.scrollIntoView({ block: "nearest" }); } catch (_) {} }
      else if (xOf.has(turn)) center(xOf.get(turn));
      const memPath = "/v2/memories?chat_id=" + enc + "&turn=" + turn + "&limit=" + MEM_PAGE + "&offset=";
      const [t, m] = await Promise.all([
        bridge("/v2/worldline/turn?chat_id=" + enc + "&turn_id=" + turnId, { method: "GET" }),
        bridge(memPath + "0", { method: "GET" })]);
      if (mine !== selectionRead) return;
      if (!t.ok) { row.open.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(t))); return; }
      const v = t.json;
      // the turn's memories a page at a time, each a row that opens in place
      const mems = el("div", { class: "ac2-v3-rows" });
      const more = el("button", { type: "button", class: "ac2-btn" }, "더 보기");
      more.hidden = true;
      const memCount = el("small", {});
      let got = 0, total = 0, pageRevision = 0;
      const drawCount = () => { memCount.textContent = v.off ? "" : total + "개"; };
      // a memory deleted: the counts follow; a turn made again, or a page on its way, is read again
      const onGone = async (mm, remade) => {
        got = Math.max(0, got - 1);
        total = Math.max(0, total - 1);
        remade = remade || [];
        if (more.disabled || remade.length) {
          pageRevision++;
          await select(turn, turnId, false);
          if (remade.length) msg.show(remade.join(", ") + "턴의 기억을 다시 만들고 있어요.", true);
          return;
        }
        more.hidden = got >= total;
        drawCount();
      };
      const page = (r) => {
        if (!r.ok) { more.hidden = true; mems.append(el("div", { class: "ac2-msg ac2-err" }, errText(r))); return; }
        // a turn read from the parent chat: its memories are read only here
        for (const mm of r.json.memories) mems.append(memRowV3(chatId, v.inherited ? { ...mm, inherited: true } : mm, { onGone }));
        got += r.json.memories.length;
        total = r.json.total;
        more.hidden = got >= total;
        drawCount();
      };
      more.addEventListener("click", async () => {
        if (more.disabled) return; // one page at a time: a second click would ask for the same offset
        more.disabled = true;
        const revision = ++pageRevision;
        const r = await bridge(memPath + got, { method: "GET" });
        more.disabled = false;
        if (mine === selectionRead && revision === pageRevision) page(r);
      });
      page(m);
      const versions = v.versions || [];
      const tags = nodes(v.inherited ? tag("이어받음") : null, v.off ? tag("기억하지 않는 턴", "warn") : null,
        v.cut && v.cut.all ? tag("전체 Cut", "bad") : v.cut && v.cut.partial ? tag("부분 Cut", "warn") : null);
      const said = (label, text) => el("div", { class: "ac2-v3-said" }, el("small", { class: "ac2-help" }, label), el("div", { class: "ac2-pre" }, text));
      row.open.replaceChildren(el("div", { class: "ac2-v3-tcard" },
        el("div", { class: "ac2-v3-col" },
          tags.length ? el("div", { class: "ac2-tags" }, ...tags) : null,
          said("입력", v.user || ""), said("답", v.reply || "(아직 없음)"),
          archive?.box.isConnected && turnId > 0 && !v.off ? sbtn("소품 등록", () => archive.register(turnId)) : null,
          versions.length ? el("details", { class: "ac2-fold" }, el("summary", {}, "다른 답 보기 (" + versions.length + "개)"),
            el("div", { class: "ac2-help" }, "기억은 지금 답으로 만들어요."),
            ...versions.map((x, i) => said((VERSION_TEXT[x.kind] || x.kind) + " " + (i + 1), x.text))) : null),
        el("div", { class: "ac2-v3-col" },
          el("h3", { class: "ac2-v3-sech" }, "이 말에서 만든 기억", memCount),
          v.off ? el("div", { class: "ac2-help" }, "꺼진 턴이라 기억을 만들거나 읽지 않아요.") : null,
          v.inherited ? el("div", { class: "ac2-v3-ro" }, iconSvg("lock"), "부모 채팅에서 이어받은 턴이라 기억은 읽기만 해요.") : null,
          !v.off && m.ok && !total ? el("div", { class: "ac2-help" }, "이 턴에서 만든 기억이 없어요.") : null,
          mems, more)));
    };
    // a turn pressed: opened, or closed when it is the one open (asked first
    // while a memory's editor under it holds a change not saved)
    const flip = (turn, turnId, fromMap) => screenLeave(() => {
      if (selected === turn) { selected = 0; selectionRead++; mark(); return undefined; }
      return select(turn, turnId, fromMap);
    });
    const reopen = () => {
      const n = selected && shown ? shown.nodes.find((x) => !x.fold && x.turn === selected) : null;
      if (n) select(n.turn, n.turn_id, false).catch(recordPluginError);
    };
    // the rail: [step between turns at zoom 1, a fold's width, the space at both ends, a branch pill's width]
    const RAIL = { step: 52, fold: 156, pad: 28, pill: 172 };
    const drawMap = (v) => {
      nodeOf.clear();
      xOf = new Map();
      const step = Math.round(RAIL.step * wlZoomV3);
      const lines = svgEl("g"), marks = svgEl("g");
      const pastChats = past || [];
      // where each mark sits along the rail
      let cursor = RAIL.pad + (pastChats.length ? RAIL.pill + 24 : 0);
      const startX = cursor;
      const at = v.nodes.map((n) => {
        const w = n.fold ? RAIL.fold : step;
        const x = cursor + w / 2;
        cursor += w;
        return { n, x, w };
      });
      // the pills above the rail (the parent this chat left, the chats that
      // left it), each on the lowest level free at its place
      const pills = [];
      if (v.parent) {
        const hit = at.find((p) => !p.n.fold && p.n.turn === v.parent.turn);
        pills.push({ x: hit ? hit.x : startX, text: "부모 세계선, " + (v.parent.turn ? v.parent.turn + "턴에서" : "처음에서") + " 갈라짐", chat: v.parent.chat, parent: true });
      }
      for (const b of v.start_branches || []) pills.push({ x: startX, text: "처음에서 갈라짐, " + b.turns + "턴", chat: b.chat });
      for (const p of at) for (const b of p.n.branches || []) pills.push({ x: p.x, text: "갈라진 세계선, " + b.turns + "턴", chat: b.chat });
      pills.sort((a, b) => a.x - b.x);
      const levelEnd = [];
      for (const q of pills) {
        let level = levelEnd.findIndex((end) => end <= q.x + 8);
        if (level < 0) level = levelEnd.length < 4 ? levelEnd.length : levelEnd.indexOf(Math.min(...levelEnd));
        levelEnd[level] = q.x + 14 + RAIL.pill;
        q.level = level;
      }
      const railY = 30 + levelEnd.length * 32 + (levelEnd.length ? 18 : 0);
      const height = railY + 40;
      let width = cursor + RAIL.pad;
      for (const q of pills) width = Math.max(width, q.x + 14 + RAIL.pill + 12);
      // the chats read before this one, at the left end
      if (pastChats.length) {
        const names = pastChats.map((c) => String(c.chat_id || "").slice(0, 8)).join(" → ");
        marks.append(svgEl("g", { class: "lm-past", transform: "translate(" + RAIL.pad + "," + railY + ")" },
          svgEl("title", {}, "앞에 이은 이야기: " + names + " → 이 채팅"),
          svgEl("rect", { x: "0", y: "-13", width: String(RAIL.pill), height: "26", rx: "13" }),
          svgEl("text", { x: String(RAIL.pill / 2), y: "4", "text-anchor": "middle" }, "앞 이야기 " + pastChats.length + "개 이어짐")));
        lines.append(svgEl("line", { class: "lm-rail lm-in lm-pastline", x1: String(RAIL.pad + RAIL.pill), y1: String(railY), x2: String(at.length ? at[0].x : startX), y2: String(railY) }));
      }
      for (let i = 1; i < at.length; i++) {
        const a = at[i - 1], b = at[i];
        lines.append(svgEl("line", { class: "lm-rail" + (a.n.inherited && b.n.inherited ? " lm-in" : ""), x1: String(a.x), y1: String(railY), x2: String(b.x), y2: String(railY) }));
      }
      for (const q of pills) {
        const px = q.x + 14, py = railY - 44 - q.level * 32;
        lines.append(svgEl("path", { class: "lm-bline", d: "M" + q.x + "," + (railY - 8) + " C" + q.x + "," + (py + 8) + " " + q.x + "," + py + " " + px + "," + py }));
        const g = svgEl("g", { class: "lm-branch" + (q.parent ? " lm-parent" : ""), role: "button", tabindex: "0", "aria-label": q.text + ", 그 세계선 보기", transform: "translate(" + px + "," + py + ")" },
          svgEl("rect", { x: "0", y: "-13", width: String(RAIL.pill), height: "26", rx: "13" }),
          svgEl("text", { x: String(RAIL.pill / 2), y: "4", "text-anchor": "middle" }, q.text));
        press(g, () => screenLeave(other(q.chat)));
        marks.append(g);
      }
      const newest = at.slice().reverse().find((p) => !p.n.fold) || null;
      for (const p of at) {
        const n = p.n;
        if (n.fold) {
          const [a, b] = n.fold;
          const text = a + "–" + b + "턴 접힘, 펼치기";
          const g = svgEl("g", { class: "lm-fold", role: "button", tabindex: "0", "aria-label": text, transform: "translate(" + p.x + "," + railY + ")" },
            svgEl("rect", { x: String(-(RAIL.fold - 12) / 2), y: "-13", width: String(RAIL.fold - 12), height: "26", rx: "13" }),
            svgEl("text", { x: "0", y: "4", "text-anchor": "middle" }, text));
          press(g, () => screenLeave(async () => { opened = a + "-" + b; await load(b); }));
          marks.append(g);
          continue;
        }
        xOf.set(n.turn, p.x);
        const title = n.turn + "턴" + (n.inherited ? ", 이어받음" : "") + (n.off ? ", 기억하지 않는 턴" : "") + (n.versions ? ", 다른 답 " + n.versions : "") + (n.memories ? ", 기억 " + n.memories : "");
        // every turn is numbered while there is room; closer together, every fifth
        const numbered = step >= 44 || n.turn % 5 === 0 || p === at[0];
        const g = svgEl("g", { class: "lm-node" + (n.inherited ? " lm-in" : "") + (n.off ? " lm-off" : ""), role: "button", tabindex: "0", "data-turn": String(n.turn),
          "data-sel": String(n.turn === selected), "data-now": String(p === newest), "aria-label": title, transform: "translate(" + p.x + "," + railY + ")" },
          svgEl("title", {}, title + (n.user ? ": " + clip(n.user, 40) : "")),
          svgEl("rect", { class: "lm-hit", x: String(-step / 2), y: "-20", width: String(step), height: "54" }),
          svgEl("rect", { class: "lm-pill", x: "-19", y: "-12", width: "38", height: "24", rx: "12" }),
          svgEl("circle", { class: "lm-dot", r: "6" }),
          svgEl("text", { class: "lm-num", x: "0", y: "4", "text-anchor": "middle" }, String(n.turn)),
          numbered ? svgEl("text", { class: "lm-lab", x: "0", y: "28", "text-anchor": "middle" }, String(n.turn)) : null,
          n.versions ? svgEl("circle", { class: "lm-ver", cx: "9", cy: "-13", r: "4" }) : null);
        press(g, () => flip(n.turn, n.turn_id, true));
        nodeOf.set(n.turn, g);
        marks.append(g);
      }
      if (!at.length) marks.append(svgEl("text", { class: "lm-lab", x: String(startX), y: String(railY + 4) }, "아직 턴이 없어요."));
      svg.replaceChildren(lines, marks);
      drawnWidth = width;
      drawnHeight = height;
      svg.setAttribute("height", String(height));
      sizeMap();
    };
    // the same turns as rows, in the order chosen; a fold is a row that opens it
    const drawList = (v) => {
      rowOf.clear();
      const items = wlSortV3 === "asc" ? v.nodes.slice() : v.nodes.slice().reverse();
      list.replaceChildren(...(items.length ? items.map((n) => {
        if (n.fold) {
          const [a, b] = n.fold;
          return el("button", { type: "button", class: "ac2-v3-foldrow", on: { click: () => screenLeave(async () => { opened = a + "-" + b; await load(b); }) } }, a + "–" + b + "턴 접힘, 펼치기");
        }
        const open = el("div", { class: "ac2-v3-topen" });
        const head = el("button", { type: "button", class: "ac2-v3-rowhead", "aria-expanded": String(n.turn === selected), on: { click: () => flip(n.turn, n.turn_id, false) } },
          el("span", { class: "ac2-v3-turnbadge" }, n.turn + "턴"),
          el("span", { class: "ac2-v3-rowmain" }, el("span", { class: "ac2-v3-rowtext" }, clip(n.user, 120) || "(입력 없음)"),
            el("span", { class: "ac2-v3-rowmeta" }, ...nodes(n.memories ? "기억 " + n.memories + "개" : null, n.inherited ? tag("이어받음") : null, n.off ? tag("기억하지 않는 턴", "warn") : null,
              n.versions ? tag("다른 답 " + n.versions) : null, (n.branches || []).length ? tag("여기서 갈라짐", "acc") : null))));
        const node = el("div", { class: "ac2-v3-row ac2-v3-trow", "data-turn": String(n.turn), "data-open": String(n.turn === selected) }, head, open);
        rowOf.set(n.turn, { node, head, open });
        return node;
      }) : [el("div", { class: "ac2-v3-empty" }, "아직 턴이 없어요.")]));
    };
    const zoomBy = (f) => {
      wlZoomV3 = Math.min(2.5, Math.max(0.4, wlZoomV3 * f));
      if (!shown) return;
      drawMap(shown);
      if (selected && xOf.has(selected)) center(xOf.get(selected)); else toNow();
    };
    const load = async (around) => {
      msg.clear();
      const res = await bridge("/v2/worldline?chat_id=" + enc + (opened ? "&open=" + opened : ""), { method: "GET" });
      if (!res.ok) return msg.show(errText(res), false);
      const v = res.json;
      v.nodes = v.nodes || [];
      if (past === null) {
        // the chats attached before this one: a mark at the left end, when it can be read
        past = [];
        try {
          const a = await bridge("/v2/chats/attach?chat_id=" + enc, { method: "GET" });
          if (a.ok && a.json && Array.isArray(a.json.chats)) past = a.json.chats;
        } catch (_) { /* the map is drawn without it */ }
      }
      shown = v;
      if (selected && !v.nodes.some((n) => !n.fold && n.turn === selected)) { selected = 0; selectionRead++; }
      count.textContent = v.turns + "턴";
      where.replaceChildren(...nodes(
        elsewhere ? "다른 세계선(" + chatId.slice(0, 8) + ")을 보고 있어요. " : null,
        v.parent ? "부모 세계선의 " + (v.parent.turn ? v.parent.turn + "턴" : "처음") + "에서 갈라졌어요. 흐린 구간은 부모에게서 이어받은 턴이에요. " : null,
        "턴을 누르면 그 자리에서 열려요. 접힌 구간은 누르면 펼쳐요."));
      drawMap(v);
      drawList(v);
      if (around && xOf.has(around)) center(xOf.get(around)); else toNow();
      if (selected) reopen();
      return undefined;
    };
    const tool = (label, aria, fn) => el("button", { type: "button", class: "ac2-btn", "aria-label": aria, on: { click: fn } }, label);
    const sort = el("select", { class: "ac2-in", "aria-label": "턴 목록 순서", on: { change: () => screenLeave(() => {
      wlSortV3 = sort.value === "asc" ? "asc" : "desc";
      if (shown) { drawList(shown); if (selected) reopen(); }
    }) } }, el("option", { value: "desc" }, "최근 턴부터"), el("option", { value: "asc" }, "첫 턴부터"));
    sort.value = wlSortV3;
    const snap = story && await story;
    if (body.screenCurrent && !body.screenCurrent()) return;
    if (snap?.ok && snap.json?.props_enabled === true) archive = propArchive(chatId, body.screenCurrent || (() => body.isConnected));
    body.append(
      el("div", { class: "ac2-v3-pagehead" },
        el("div", {}, el("h1", {}, "타임라인", count), where),
        el("div", { class: "ac2-v3-ltools" },
          tool("−", "지도 축소", () => zoomBy(0.8)), tool("+", "지도 확대", () => zoomBy(1.25)),
          tool("처음", "첫 턴으로", toFirst), tool("지금", "최근 턴으로", toNow), sort,
          elsewhere && openChat ? el("button", { type: "button", class: "ac2-btn", on: { click: () => screenLeave(other(openChat)) } }, "열린 채팅으로") : null)),
      archive?.box, map, msg.node, list);
    // a memory's editor open under a turn: asked before the turn closes or the screen is left
    setDirtyCheck(list, () => memDirty(list));
    if (archive) archive.load().catch(recordPluginError);
    await load(0);
  }

  // Chats tab (U1): the backend's GET /chats as cards, most recent first;
  // the open chat without records is shown as "기록 없음". choose(chat)
  // shows a chat's memories. Each card holds chatCardActions(chat, redraw).
  // 1.10 pending_trailing: a chat's last turn, replied and not confirmed yet
  // (its memory is made only when the next input comes). The preview lists
  // them; the checkbox is sent as confirm_trailing on the real submit only.
  function trailingLabel(t, label) {
    return (label ? label(String(t.chat_id || "")) + " " : "") + (t.display_turn || t.turn_id) + "턴" + (t.has_reply === false ? " (응답 없음)" : "");
  }
  let trailIdSeq = 0;
  function trailingBox(list, label, id, { checked = true, unfinished = false } = {}) {
    if (!Array.isArray(list) || !list.length) return null;
    id += "-" + (++trailIdSeq);
    const box = el("input", { type: "checkbox", id, class: "ac2-check" });
    box.checked = checked;
    const notice = unfinished ? "마지막 턴은 확정됐지만 기억 생성이 끝나지 않았어요: "
      : "아직 확정되지 않은 마지막 턴이 있어요 (다음 입력이 와야 기억을 만들어요): ";
    const node = el("div", { class: "ac2-warn", style: "display:flex;flex-direction:column;gap:6px;margin-top:6px" },
      el("div", {}, notice + list.map((t) => trailingLabel(t, label)).join(", ")),
      el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id },
        unfinished ? "마지막 턴의 기억 생성 다시 시도하기" : "마지막 미확정 턴도 함께 확정/요약하기")),
      el("div", {}, "끄면 그 턴은 기억 없이 옮겨지거나 읽혀요. 켜면 평론가 호출이 생겨요."));
    return { node, checked: () => box.checked };
  }
  function trailingDone(list, label, summarized) {
    const prefix = summarized ? ", 확정/요약한 턴: " : ", 확정한 턴: ";
    return Array.isArray(list) && list.length ? prefix + list.map((t) => trailingLabel(t, label)).join(", ") : "";
  }
  async function chatsTab(body, choose) {
    // UI v3: the chats as a list on the left and the chosen chat's card on the
    // right (a list, then the card, on a narrow screen). The open chat's card
    // holds what is done to it: 지난 대화로 기억 만들기, 앞 이야기 잇기 and the
    // HypaMemory import. Those two panels are made once for the open chat and
    // stay in the page (hidden under another chat's card), so a redraw of the
    // list never drops a typed number, a confirmation or a running progress.
    const msg = msgBox();
    const box = el("div", { class: "ac2-v3-ppanes ac2-v3-cpanes", "data-view": "list" });
    const list = el("div", { class: "ac2-v3-plist" });
    const count = el("small", {});
    const name = (chat) => [chat.char_name, chat.chat_name].filter(Boolean).join(" / ") || "채팅 " + chat.chat_id.slice(0, 8);
    let reads = 0; // only the latest read draws
    // C22/C25: the chats to read before the open chat, in the order chosen
    // here (kept while the tab is drawn again); the backend attaches them
    const pick = [];
    const pastBox = el("div");
    const cardTop = el("div", { class: "ac2-v3-chatcard" }), cardRest = el("div", { class: "ac2-v3-chatcard" });
    const coldHold = el("div"), hypaHold = el("div");
    let toolsFor = null; // the open chat coldHold and hypaHold were made for
    let sel = ""; // the chat whose card is shown
    const toList = el("button", { type: "button", class: "ac2-v3-back ac2-v3-pback", on: { click: () => box.setAttribute("data-view", "list") } }, iconSvg("back"), el("span", {}, "채팅 목록"));
    const detail = el("section", { class: "ac2-v3-prof ac2-v3-chatprof", "aria-live": "polite" }, toList, cardTop, coldHold, pastBox, hypaHold, cardRest);
    let shown = null; // the last drawn open chat, names, chats and attached past
    let compareReads = 0, comparingSlot = null;
    const attachPast = async (open, detach, slot, label) => {
      if (busyHere(slot)) return;
      const request = detach ? { chat_id: open, detach: true } : { chat_id: open, chats: pick.slice() };
      // the backend waits for running memory work before it writes: its answer is waited for
      const preview = detach ? null : await bridge("/v2/chats/attach", { method: "POST", body: JSON.stringify({ ...request, dry_run: true }), timeoutMs: 0 });
      if (preview && !preview.ok) return slot.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(preview)));
      const say = detach ? "지금 채팅에 연결한 앞부분 과거를 풀까요? 그 채팅들의 기억은 그대로예요."
        : "이 순서로 지금 채팅 앞에 읽게 할까요? " + preview.json.chats.map((c) => label(c.chat_id) + "(턴 " + c.turns + ", 기억 " + c.memories + ")").join(" → ")
          + " → 지금 채팅. 모두 턴 " + preview.json.turns + "개, 기억 " + preview.json.memories + "개. 복사하지 않고 원본은 그대로예요. 고른 채팅에 나중에 생기는 턴은 읽지 않아요. 이미 연결한 과거가 있으면 이것으로 바뀌어요.";
      // 1.10: a chosen chat's last replied turn not confirmed yet (no memory)
      const trailing = detach ? null : trailingBox(preview.json.pending_trailing, label, "ac2-attach-trail");
      askHere(slot, trailing ? el("span", {}, say, trailing.node) : say, detach ? "연결 풀기" : "이어붙이기", async () => {
        const sent = trailing && trailing.checked() ? { ...request, confirm_trailing: true } : request;
        const r = await bridge("/v2/chats/attach", { method: "POST", body: JSON.stringify(sent), timeoutMs: 0 });
        if (!r.ok) return r;
        // only what this request sent leaves the list; chats chosen meanwhile stay
        if (!detach) for (const id of request.chats) { const i = pick.indexOf(id); if (i >= 0) pick.splice(i, 1); }
        await refreshShown();
        msg.show(detach ? "앞부분 과거 연결을 풀었어요." : "앞부분 과거로 이어붙였어요, 턴 " + r.json.turns + "개, 기억 " + r.json.memories + "개" + trailingDone(r.json.confirmed_trailing, label, false), true);
        return { ok: true, keep: false };
      }, true);
    };
    const drawPast = () => {
      pastBox.replaceChildren();
      if (!shown || !shown.open) return;
      const { open, names, past } = shown;
      const label = (id) => names.get(id) || id.slice(0, 8);
      const now = past && past.ok ? past.json.chats || [] : [];
      const slot = el("div");
      const acts = [];
      if (pick.length) acts.push(sbtn("지금 채팅 앞에 이어붙이기", () => attachPast(open, false, slot, label), "ac2-primary"), sbtn("목록 비우기", () => { pick.length = 0; drawPast(); }));
      if (now.length) acts.push(sbtn("과거 연결 풀기", () => attachPast(open, true, slot, label)));
      // 1.10: an attached chat whose last replied turn is still unconfirmed
      const pend = past && past.ok && Array.isArray(past.json.pending_trailing) ? past.json.pending_trailing : [];
      // the chats that can be read before this one, chosen here in order
      const others = (shown.chats || []).filter((c) => c.chat_id !== open && !pick.includes(c.chat_id));
      const chooser = el("select", { class: "ac2-in", id: "ac2-past-pick", "aria-label": "앞에 이을 채팅" }, ...others.map((c) => el("option", { value: c.chat_id }, label(c.chat_id))));
      const chain = (ids, live) => el("div", { class: "ac2-v3-chain", role: "img", "aria-label": ids.map(label).join(", ") + ", 지금 채팅 순서" },
        ...ids.flatMap((id) => [el("span", { class: "ac2-v3-chainpill" }, label(id)), el("i", {}, "→")]), el("span", { class: "ac2-v3-chainpill", "data-now": "true" }, "지금 채팅"),
        live ? null : el("small", { class: "ac2-help" }, "(아직 잇지 않음)"));
      pastBox.append(sb1("앞 이야기 잇기", "다른 채팅을 이 채팅 앞에 읽게 해요. 복사하지 않고 원본은 그대로예요.",
        now.length ? chain(now.map((c) => c.chat_id), true) : null,
        now.length ? el("div", { class: "ac2-help" }, "지금 연결: " + now.map((c) => label(c.chat_id) + "(턴 " + c.turns + ", 기억 " + c.memories + ")").join(" → ") + " → 지금 채팅") : null,
        pend.length ? el("div", { class: "ac2-warn" }, "연결한 과거의 마지막 턴이 아직 확정되지 않아 기억이 없어요: " + pend.map((t) => trailingLabel(t, label)).join(", ") + ". 다시 이어붙일 때 함께 확정/요약할 수 있어요.") : null,
        others.length ? el("div", { class: "ac2-acts" }, chooser, sbtn("이어붙일 목록에 넣기", () => { if (chooser.value) addPick(chooser.value); }))
          : pick.length ? null : el("div", { class: "ac2-help" }, "이을 수 있는 다른 채팅이 없어요."),
        pick.length ? chain(pick, false) : null,
        pick.length ? el("div", { class: "ac2-list" }, ...pick.map((id, i) => el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
          el("div", { class: "ac2-main ac2-meta" }, (i + 1) + ". " + label(id)), sbtn("빼기", () => { pick.splice(i, 1); drawPast(); }))))) : null,
        acts.length ? el("div", { class: "ac2-acts" }, ...acts) : null, slot));
    };
    const addPick = (id) => { if (!pick.includes(id)) pick.push(id); drawPast(); };
    // C26: this chat beside the open one, as the backend counts and previews
    // them (read only; the first few originals and memories of each)
    const compare = async (id, slot, label) => {
      if (!shown || !shown.open) return;
      const mine = ++compareReads;
      if (comparingSlot && comparingSlot !== slot) comparingSlot.replaceChildren();
      comparingSlot = slot;
      slot.replaceChildren(el("div", { class: "ac2-help" }, "비교하는 중…"));
      const r = await bridge("/v2/chats/compare?left_chat_id=" + encodeURIComponent(id) + "&right_chat_id=" + encodeURIComponent(shown.open) + "&left_limit=5&right_limit=5", { method: "GET" });
      if (mine !== compareReads || !slot.isConnected) return;
      if (!r.ok) return slot.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, r.code === "chat_not_found" ? "한쪽 채팅의 기록이 없어 비교할 수 없어요." : errText(r)));
      const cut = (t) => { const v = String(t || ""); return v.length > 120 ? v.slice(0, 120) + "…" : v; };
      const side = (v, head) => el("div", { class: "ac2-field" },
        el("div", { class: "ac2-title2" }, head + ", " + label(v.chat_id)),
        el("div", { class: "ac2-meta" }, "턴 " + v.turns + ", 기억 " + v.memories.total + " (사건 " + v.memories.event + ", 사실 " + v.memories.fact + ", 생각 " + v.memories.view + "), 이름 " + v.names),
        el("div", { class: "ac2-meta" }, "마지막 활동 " + (v.last_at ? new Date(v.last_at).toLocaleString() : "없음") + (v.branch_of ? ", " + label(v.branch_of.chat_id) + "에서 갈라짐" : "")),
        el("div", { class: "ac2-help" }, "앞 턴 원문"),
        ...(v.originals.length ? v.originals.map((o) => el("div", { class: "ac2-meta" }, o.turn_id + "턴, " + cut(o.input) + " → " + cut(o.response))) : [el("div", { class: "ac2-meta" }, "없음")]),
        el("div", { class: "ac2-help" }, "앞 기억"),
        ...(v.memory_preview.length ? v.memory_preview.map((m) => el("div", { class: "ac2-meta" }, m.id + ", " + (KIND_TEXT[m.kind] || m.kind) + (m.secret ? ", 비밀" : "") + (m.inherited ? ", 물려받음" : "") + ", " + cut(m.body))) : [el("div", { class: "ac2-meta" }, "없음")]));
      slot.replaceChildren(el("div", { class: "ac2-panel" }, el("div", { class: "ac2-grid" }, side(r.json.left, "이 채팅"), side(r.json.right, "지금 채팅")),
        el("div", { class: "ac2-row" }, sbtn("닫기", () => { compareReads++; comparingSlot = null; slot.replaceChildren(); }))));
    };
    const redraw = async () => {
      compareReads++;
      if (comparingSlot) comparingSlot.replaceChildren();
      comparingSlot = null;
      const mine = ++reads;
      msg.clear();
      const res = await bridge("/v2/chats", { method: "GET" });
      if (mine !== reads) return;
      if (!res.ok) return msg.show(errText(res), false);
      const view = await chatInView(); // one host read: the chat in view and the open chat
      if (mine !== reads) return;
      // the backend's order and counts; only the open chat without records is added here
      const chats = res.json.chats.slice();
      const names = new Map(chats.map((chat) => [chat.chat_id, name(chat)]));
      if (view.open && !names.has(view.open)) {
        chats.unshift({ chat_id: view.open, char_name: "", chat_name: view.isOpen ? view.name : "", turns: 0,
          memories: { total: 0, event: 0, fact: 0, view: 0 }, names: 0, last_at: null, branch_of: null });
      }
      // the open chat's attached past (C22), read from the backend
      const past = view.open ? await bridge("/v2/chats/attach?chat_id=" + encodeURIComponent(view.open), { method: "GET" }) : null;
      if (mine !== reads) return;
      if (past && !past.ok) msg.show("지금 채팅의 앞부분 과거 연결을 읽지 못했어요. " + errText(past), false);
      compareReads++;
      comparingSlot = null;
      shown = { open: view.open, viewing: view.id, names, past, chats, recorded: new Set(res.json.chats.map((c) => c.chat_id)) };
      // the open chat's own panels: made once for it, kept through every redraw
      if (toolsFor !== (view.open || "")) {
        toolsFor = view.open || "";
        const own = chats.find((c) => c.chat_id === view.open);
        const title = view.isOpen ? view.name || "" : (own && own.chat_name) || "";
        coldHold.replaceChildren(...(view.open ? [coldStart(view.open, title)] : []));
        hypaHold.replaceChildren(...(view.open ? [hypaImport(view.open, title)] : []));
      }
      drawPast();
      count.textContent = chats.length + "개";
      // the card stays on the chat chosen; else the chat in view, the open chat, the first
      if (!chats.some((c) => c.chat_id === sel)) {
        sel = [view.id, view.open].find((id) => id && chats.some((c) => c.chat_id === id)) || (chats[0] ? chats[0].chat_id : "");
      }
      drawList();
      drawCard();
      return undefined;
    };
    const drawList = () => {
      const { chats, open, recorded } = shown;
      list.replaceChildren(...(chats.length ? chats.map((chat) => el("button", { type: "button", class: "ac2-v3-pitem ac2-v3-citem", "aria-current": String(chat.chat_id === sel),
        on: { click: () => { sel = chat.chat_id; compareReads++; comparingSlot = null; box.setAttribute("data-view", "profile"); drawList(); drawCard(); } } },
        el("i", { class: "ac2-v3-cdot", "data-on": String(chat.chat_id === open) }),
        el("span", {}, el("b", {}, name(chat)),
          el("small", {}, (chat.chat_id === open ? "현재 채팅, " : "") + (recorded.has(chat.chat_id) ? "턴 " + chat.turns + ", 기억 " + chat.memories.total : "기록 없음"))))) : [el("div", { class: "ac2-v3-empty" }, "기록된 채팅이 없어요.")]));
    };
    // the chosen chat's card: who it is, its counts, and what can be done to it
    const drawCard = () => {
      const { chats, open, viewing, names, recorded } = shown;
      const chat = chats.find((c) => c.chat_id === sel);
      const mine = !!chat && chat.chat_id === open;
      coldHold.hidden = pastBox.hidden = hypaHold.hidden = !mine;
      cardRest.replaceChildren();
      if (!chat) { cardTop.replaceChildren(el("div", { class: "ac2-v3-empty" }, "채팅을 고르면 그 채팅의 기록과 할 수 있는 일을 보여 줘요.")); return; }
      const title = name(chat);
      const m = chat.memories;
      const b = chat.branch_of;
      const has = recorded.has(chat.chat_id);
      const label = (id) => names.get(id) || id.slice(0, 8);
      let spark = null;
      if (Array.isArray(chat.sparkline) && chat.sparkline.length) {
        const max = Math.max(1, ...chat.sparkline);
        spark = el("div", { class: "ac2-spark", role: "img", "aria-label": "최근 활동 " + chat.sparkline.join(", ") },
          ...chat.sparkline.map((n) => el("span", { style: "flex:1;max-width:8px;border-radius:2px;background:var(--teal);height:" + (100 * n / max) + "%" })));
      }
      const stat = (value, text) => el("div", {}, el("b", {}, value), el("small", {}, text));
      cardTop.replaceChildren(...nodes(
        el("div", { class: "ac2-v3-profhead" },
          el("div", { class: "ac2-main" }, el("h2", {}, title),
            el("div", { class: "ac2-tags", style: "margin-top:6px" },
              has ? null : tag("기록 없음"),
              Number.isInteger(chat.secret_count) ? tag("비밀 " + chat.secret_count, "vio") : null,
              mine ? tag("현재 채팅", "acc") : null,
              chat.chat_id === viewing ? tag("보는 중", "blu") : null)),
          spark,
          el("button", { type: "button", class: "ac2-btn", on: { click: () => choose({ id: chat.chat_id, name: title }) } }, "이 채팅의 기억 보기")),
        has ? el("div", { class: "ac2-chat-stats" }, stat(String(chat.turns), "턴"), stat(String(m.total), "기억"),
          stat(Number.isInteger(chat.secret_count) ? String(chat.secret_count) : "미제공", "비밀")) : null,
        el("div", { class: "ac2-meta" }, has
          ? "턴 " + chat.turns + ", 기억 " + m.total + " (사건 " + m.event + ", 사실 " + m.fact + ", 생각 " + m.view + "), 이름 " + chat.names
          : "아직 기록이 없어요"),
        el("div", { class: "ac2-meta" }, "마지막 활동 " + (chat.last_at ? new Date(chat.last_at).toLocaleString() : "없음")
          + (b ? ", " + label(b.chat_id) + "에서" + (b.turn ? " " + b.turn + "턴 뒤" : "") + " 갈라짐" : ""))));
      const slot = el("div"), comparison = el("div");
      const acts = chatCardActions(chat, redraw, open, slot, (t) => msg.show(t, true));
      const remove = acts.pop(); // the last is always 삭제
      const picked = () => { addPick(chat.chat_id); msg.show("이어붙일 목록에 넣었어요. 현재 채팅의 ‘앞 이야기 잇기’에서 순서를 보고 이어붙여요.", true); };
      cardRest.replaceChildren(...nodes(
        !mine && open ? sb1("지금 채팅과 함께 쓰기", "이 채팅의 기억을 지금 열린 채팅에서 쓰는 방법이에요.",
          el("div", { class: "ac2-acts" }, ...nodes(
            has ? sbtn("지금 채팅과 비교", () => compare(chat.chat_id, comparison, label)) : null,
            sbtn("이어붙일 목록에 넣기", picked), ...acts)),
          el("div", { class: "ac2-help" }, "비교는 읽기만 해요. 이어붙이기는 복사 없이 앞 이야기로 읽고, 복사와 이동은 기억을 지금 채팅으로 옮겨요."),
          comparison) : null,
        !open ? el("div", { class: "ac2-help" }, "RisuAI에서 채팅을 열면 지난 대화로 기억 만들기, 앞 이야기 잇기, 복사와 이동을 쓸 수 있어요.") : null,
        slot,
        el("div", { class: "ac2-v3-dangerrow" }, el("div", { class: "ac2-help" }, "이 채팅의 Archive Center 기록만 지워요. RisuAI 대화 원문은 그대로예요."), remove)));
    };
    body.append(el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "채팅 관리", count), el("div", { class: "ac2-help" }, "채팅을 고르면 그 채팅의 기록과 할 수 있는 일을 보여 줘요.")),
      sbtn("새로고침", () => redraw())), msg.node, box);
    box.append(list, detail);
    liveView(box, redraw);
    await redraw();
  }
  // A chat's actions (U2's backend): copy or move it into the open chat, or
  // delete it. The backend's preview counts fill the confirmation under the
  // row; the result stays there after the list is drawn again.
  const OP_TEXT = { delete: "삭제", copy: "지금 채팅으로 복사", move: "지금 채팅으로 이동" };
  function chatCardActions(chat, redraw, openId, slot, report) {
    const id = String(chat.chat_id || chat.id || "");
    slot = slot || el("div");
    const ask = async (op) => {
      if (busyHere(slot)) return; // nothing is read or sent again
      const to = op === "delete" ? "" : openId !== undefined ? openId : await currentChatId();
      const request = op === "delete" ? { chat_id: id } : { from: id, to };
      const path = "/v2/chats/" + op;
      const preview = await bridge(path, { method: "POST", body: JSON.stringify({ ...request, dry_run: true }) });
      if (!preview.ok) return slot.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(preview)));
      const p = preview.json;
      const copied = op === "delete" ? "" : "옮길 턴 " + p.copied_turns + "개, 기억 " + p.copied_memories + "개"
        + (p.unmatched_turns ? ", 짝이 안 맞아 못 옮기는 턴 " + p.unmatched_turns + "개" : "") + (p.existing_turns ? ", 이미 기억이 있어 그대로 둘 턴 " + p.existing_turns + "개" : "");
      const deleted = op === "copy" ? "" : "지울 턴 " + p.deleted_turns + "개, 기억 " + p.deleted_memories + "개"
        + ((p.branches || []).length ? ", 갈라진 채팅 " + p.branches.length + "개는 빌려 쓰던 기억을 먼저 복사해 둬요" : "")
        + ((p.past_readers || []).length ? ", 이 채팅을 앞부분 과거로 연결한 채팅 " + p.past_readers.length + "개는 연결이 풀려요" : "");
      const say = { delete: "이 채팅의 Archive Center 기록을 지울까요? ", copy: "이 채팅의 기억을 지금 채팅으로 복사할까요? 원본은 그대로예요. ",
        move: "이 채팅의 기억을 지금 채팅으로 옮기고 원본 기록을 지울까요? " }[op] + [copied, deleted].filter(Boolean).join(", ") + (op === "copy" ? "" : ". RisuAI 대화 원문은 그대로예요.");
      const unfinished = Array.isArray(p.unfinished_trailing) && p.unfinished_trailing.length > 0;
      const trailing = op === "delete" ? null : trailingBox(unfinished ? p.unfinished_trailing : p.pending_trailing,
        null, "ac2-op-trail-" + op, { checked: false, unfinished });
      askHere(slot, trailing ? el("span", {}, say, trailing.node) : say, OP_TEXT[op], async () => {
        const sent = trailing && trailing.checked() ? { ...request, confirm_trailing: true } : request;
        const r = await bridge(path, { method: "POST", body: JSON.stringify(sent), ...(sent.confirm_trailing ? { timeoutMs: 0 } : {}) });
        if (!r.ok) return r;
        if (op !== "copy" && (await chatInView()).id === id) showChat(null);
        const v = r.json;
        await refreshShown();
        const text = OP_TEXT[op] + " 완료, " + [op === "delete" ? "" : "옮긴 턴 " + v.copied_turns + "개, 기억 " + v.copied_memories + "개",
          op === "copy" ? "" : "지운 턴 " + v.deleted_turns + "개, 기억 " + v.deleted_memories + "개"].filter(Boolean).join(", ") + trailingDone(v.confirmed_trailing, null, true);
        // the list was drawn again: the result goes above it (report), else
        // under this row
        if (report) report(text); else slot.replaceChildren(el("div", { class: "ac2-msg ac2-ok", role: "status" }, text));
        return { ok: true, keep: !report };
      }, op === "copy");
    };
    const acts = [];
    if (openId && openId !== id) acts.push(sbtn(OP_TEXT.copy, () => ask("copy")), sbtn(OP_TEXT.move, () => ask("move")));
    acts.push(sbtn(OP_TEXT.delete, () => ask("delete"), "ac2-danger"));
    return acts;
  }
