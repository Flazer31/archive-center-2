  // Maintenance at the end of the status tab (U4): reindex, full database
  // reset; null = none yet.
  let hudDraft = null, hudSaved = null, hudSaveRevision = 0, hudPending = 0, hudSettingsRead = 0;
  // counts the saves that took: a view asked for before one may still carry the
  // settings from before it
  let hudSavedSeq = 0;
  let hudSaveTail = Promise.resolve(), hudDrawSettings = () => {};
  // the cache warning switch was used and the newest write has not ended yet. Only
  // then does a write name it, so the other switches never undo a mute made
  // on the HUD or another device (the backend keeps a field not named)
  let hudWarnTouched = false;
  const normHudSettings = (j) => ({ enabled: !!j.enabled, compact: !!j.compact, cache_warnings: j.cache_warnings !== false });
  // the one way the HUD's settings are written, for the settings screen and
  // the HUD's own 경고 끄기: writes go one after another, and only the newest
  // one's answer moves the switches. latest: no newer write waits
  async function hudPost(body) {
    const mine = ++hudSaveRevision;
    hudPending++;
    const run = async () => {
      let saved = await bridge("/v2/settings/hud", { method: "POST", body: JSON.stringify(body) });
      hudPending--;
      if (saved.ok) {
        hudSaved = normHudSettings(saved.json);
        // a backend without the field answers well and drops it
        if (body.cache_warnings === false && hudSaved.cache_warnings) saved = { ok: false, code: "hud_cache_unsupported" };
        else hudSavedSeq++;
      }
      const latest = mine === hudSaveRevision;
      if (latest) {
        hudWarnTouched = false; // the switches go back to what is saved, also after a failure
        if (hudSaved) hudDraft = { ...hudSaved };
        hudDrawSettings(saved);
      }
      return { saved, latest };
    };
    const done = hudSaveTail.then(run);
    hudSaveTail = done.catch(() => {});
    return done;
  }
  // a full reset on its way, kept when the screen is drawn again, and what
  // sets the button of the box drawn last and tells it how the reset goes
  let resettingDb = false, armResetShown = () => {}, tellResetShown = () => {};
  const RESETTING_TEXT = "전체 DB를 초기화하고 있어요. 데이터가 많으면 시간이 걸릴 수 있어요…";
  const RESET_UNCONFIRMED_TEXT = "응답이 중간에 끊겨 초기화가 끝났는지 확인하지 못했어요. 백엔드에서 아직 진행 중이거나 이미 끝났을 수 있어요. 바로 다시 누르지 말고, 잠시 기다린 뒤 새로고침해서 기록이 남아 있는지 확인해 주세요.";
  // no answer that says how the reset ended: none came, its body was lost or is
  // not the backend's 200 {"status":"ok"}, or something between here and the
  // backend answered (a gateway's error, as a page or as JSON). A backend running
  // without its database answers 503, with its own code: that reset never began
  const resetUnconfirmed = (r) => (r.ok ? !(r.status === 200 && r.json && r.json.status === "ok")
    : !r.status || r.kind === "body_read_failed" || (r.kind === "decode_failed" && !(r.status >= 400 && r.status < 500)) ||
      r.status === 502 || r.status === 504 || (r.status === 503 && r.code !== "database_not_ready"));
  // what a reindex on its way says ("" = none), kept when the screen is drawn
  // again, and the box drawn last, where its answer is shown
  let reindexing = "", reindexShown = null;
  const REINDEX_COUNT_TEXT = "임베딩 대상을 확인하고 있어요. 채팅이 많으면 시간이 걸릴 수 있어요…";
  const REINDEX_SEND_TEXT = "임베딩 재색인을 예약하고 있어요…";
  // the turn HUD on the chat screen: on/off and compact, kept in the backend
  // (one serialized write, hudSaveTail). o.brief: the on/off switch alone
  // (설정 > 자주 바꾸는 것); o.preview: a small picture of the mark as the
  // switches leave it (설정 > 화면)
  function hudSettingsBox(o) {
    o = o || {};
    const hudBox = o.brief ? el("div", { class: "ac2-field" }) : el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "채팅 화면 표시"));
    const hudNote = msgBox();
    const preview = o.preview ? el("div", { class: "ac2-v3-hudprev", role: "img" }) : null;
    // an example of the mark, never the chat's own numbers
    const drawPreview = () => {
      if (!preview || !hudDraft) return;
      const on = !!hudDraft.enabled, folded = !!hudDraft.compact;
      preview.setAttribute("aria-label", on ? (folded ? "미리보기: 한 줄로 접힌 표시" : "미리보기: 펼친 표시") : "미리보기: 표시 없음");
      preview.setAttribute("data-on", String(on));
      preview.replaceChildren(...nodes(
        el("small", { class: "ac2-help" }, "미리보기 (예시)"),
        on ? el("span", { class: "ac2-v3-hudpill" }, el("i", { class: "ac2-sdot", "data-tone": "ok" }), "AC2, 직전 턴 기억 저장됨") : el("span", { class: "ac2-help" }, "채팅 화면에 표시하지 않아요."),
        on && !folded ? el("div", { class: "ac2-v3-hudcard" }, el("b", {}, "직전 턴 기억 저장됨"), el("span", {}, "관찰, 고르기, 주입 순서로 진행을 보여 줘요"), el("span", {}, "넣은 기억은 아카이브 센터 홈에서 봐요")) : null));
    };
    (async () => {
      const read = ++hudSettingsRead;
      const revision = hudSaveRevision;
      const r = settingsPart(await settingsView(), "hud");
      if (read !== hudSettingsRead) return;
      if (!r.ok && !hudDraft) { hudBox.append(hudNote.node); return hudNote.show(errText(r), false); }
      // no draft yet: the HUD's own mute may be on its way or have failed
      if (r.ok && (!hudDraft || (!hudPending && revision === hudSaveRevision))) {
        hudSaved = normHudSettings(r.json);
        hudDraft = { ...hudSaved };
      }
      const save = (k) => async (v) => {
        hudNote.clear();
        hudDraft[k] = v;
        if (k === "cache_warnings") hudWarnTouched = true;
        drawPreview();
        // The next write carries all edits, including those in a failed
        // earlier write, and cannot reach the backend before that write ends.
        const next = { enabled: hudDraft.enabled, compact: hudDraft.compact };
        if (hudWarnTouched) next.cache_warnings = hudDraft.cache_warnings;
        if ((await hudPost(next)).latest) hudSettingsChanged();
      };
      const enabled = toggle("ac2-hud-on", o.brief ? "채팅 화면에 작은 표시 보이기" : "채팅 화면에 진행 표시", hudDraft.enabled, save("enabled"));
      const compact = o.brief ? null : toggle("ac2-hud-compact", "처음에는 한 줄로 접어 두기", hudDraft.compact, save("compact"));
      const cacheWarnToggle = o.brief ? null : toggle("ac2-hud-cache-warn", "캐시 경고 알림 보이기", hudDraft.cache_warnings, save("cache_warnings"));
      hudDrawSettings = (saved) => {
        enabled.children[1].setAttribute("aria-checked", String(hudDraft.enabled));
        if (compact) compact.children[1].setAttribute("aria-checked", String(hudDraft.compact));
        if (cacheWarnToggle) cacheWarnToggle.children[1].setAttribute("aria-checked", String(hudDraft.cache_warnings));
        drawPreview();
        hudNote.show(saved.ok ? "저장했어요." : errText(saved), saved.ok);
      };
      if (o.brief) { hudBox.append(enabled, hudNote.node); return undefined; }
      const back = async () => { hudNote.clear(); await hudPlaceReset(); hudNote.show("처음 자리로 돌렸어요.", true); };
      drawPreview();
      hudBox.append(...nodes(el("div", { class: "ac2-help" }, "채팅 화면 구석에 기억 만들기 진행을 작게 보여 줘요. 넣은 기억은 홈에서 봐요. 표시는 끌어서 옮길 수 있고, 자리는 이 기기에 기억해요."),
        enabled, compact, cacheWarnToggle,
        el("div", { class: "ac2-help" }, "끄면 채팅 화면 표시에서 캐시 경고를 띄우지 않아요. 처리 과정 보기와 분량과 자리에서는 계속 볼 수 있어요."), preview,
        el("div", { class: "ac2-row" }, el("button", { type: "button", class: "ac2-btn", id: "ac2-hud-place", on: { click: back } }, "표시 자리 처음으로")), hudNote.node));
      return undefined;
    })().catch(recordPluginError);
    return hudBox;
  }
  // parts: { hud: false } leaves the chat screen's mark out (설정 > 화면 holds
  // it), between: a box drawn between 벡터 정비 and 전체 DB 초기화
  function maintenanceBox(initialRuntime, parts) {
    const box = el("div", { class: "ac2-field", style: "gap:14px" });
    const hudBox = parts && parts.hud === false ? null : hudSettingsBox();

    // vectors: fill the missing ones or make them all again, for the chat in
    // view or every chat; the counts come first, from the backend
    const vec = el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "벡터 정비"));
    const note = msgBox();
    const slot = el("div");
    const progress = el("div", { class: "ac2-stats" });
    let scopeValue = "chat";
    const scope = v3Seg("정비 대상", [["chat", "지금 보는 채팅"], ["all", "모든 채팅"]], scopeValue, (k) => { scopeValue = k; scope.set(k); slot.replaceChildren(); });
    const error = (r) => ({ embedding_off: "임베딩이 꺼져 있어요. 모델과 API 키 설정을 확인해 주세요.",
      reset_phrase_mismatch: "‘전체 DB 초기화’를 정확히 입력해 주세요." }[r.code] || errText(r));
    let reads = 0; // only the latest read draws
    const showProgress = async (runtimeReply) => {
      const mine = ++reads;
      const initial = initialRuntime; initialRuntime = null;
      const r = runtimeReply || initial || await bridge("/v2/runtime", { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) return note.show(error(r), false);
      const e = r.json.status.embedding;
      progress.replaceChildren(el("div", { class: "ac2-stat" }, "벡터를 기다리는 기억", el("b", {}, e.vectors_waiting_unknown ? "확인 불가" : String(e.waiting_vectors ?? "미제공"))),
        el("div", { class: "ac2-stat" }, "임베딩 실패", el("b", {}, String(e.failures ?? 0))));
      if (e.index_failing) progress.append(el("div", { class: "ac2-warn", style: "grid-column:1/-1" }, (e.index_rejected ? "임베딩 거절, " : "임베딩 실패, ") + (e.index_detail || "다시 시도를 기다려요.")));
    };
    const missingBtn = sbtn("빠진 벡터 채우기", () => ask("missing")), allBtn = sbtn("벡터 전부 다시 만들기", () => ask("all"));
    // what the reindex says now; nothing is chosen while one is on its way
    const drawReindex = (text, ok) => {
      for (const b of [missingBtn, allBtn, ...scope.children]) b.disabled = !!reindexing;
      if (reindexing) note.show(reindexing, true); else if (text) note.show(text, ok); else note.clear();
    };
    const here = { draw: drawReindex, slot };
    reindexShown = here;
    if (reindexing) drawReindex();
    // told here and, when the screen was drawn again meanwhile, there
    const tellReindex = (...said) => { drawReindex(...said); if (reindexShown !== here) reindexShown.draw(...said); };
    // run: a request without a time limit (many chats take minutes), never sent again by itself
    const whileReindexing = async (text, run) => {
      reindexing = text;
      tellReindex();
      try { return await run(); } finally { reindexing = ""; tellReindex(); }
    };
    const ask = async (mode) => {
      if (writing) return note.show(BUSY_TEXT, false); // nothing is read or sent again
      if (reindexing) return undefined;
      slot.replaceChildren();
      const req = { mode };
      let target = "모든 채팅";
      const r = await whileReindexing(REINDEX_COUNT_TEXT, async () => {
        if (scopeValue !== "all") {
          const chat = await chatInView();
          if (!chat.id) return { ok: false, code: "chat_required" };
          req.chat_id = chat.id;
          target = chat.name || chat.id.slice(0, 8);
        }
        return bridge("/v2/system/reindex?mode=" + mode + (req.chat_id ? "&chat_id=" + encodeURIComponent(req.chat_id) : ""), { method: "GET", timeoutMs: 0 });
      });
      if (!r.ok) return tellReindex(error(r), false);
      const p = r.json;
      if (!p.count) return tellReindex("대상 기억이 없어요.", true);
      return askHere(reindexShown.slot, "대상: " + target + ", " + p.chats + "개 채팅, " + p.count + "개 기억, " + p.model + ". " + (mode === "all" ? "지금 벡터를 지우고 새로 만들어요. " : "") + "임베딩 호출 비용이 들어요.",
        mode === "all" ? "다시 만들기" : "채우기", async () => {
          const done = await whileReindexing(REINDEX_SEND_TEXT, () => bridge("/v2/system/reindex", { method: "POST", timeoutMs: 0, body: JSON.stringify(req) }));
          if (!done.ok) return { ...done, code: done.code };
          tellReindex(done.json.count + "개 기억의 벡터 작업을 맡겼어요. 아래 숫자로 진행을 확인하세요.", true);
          refreshChip();
          await refreshShown();
          return { ok: true };
        }, true);
    };
    vec.append(el("div", { class: "ac2-help" }, "임베딩 모델을 바꿨거나 실패한 벡터가 쌓였을 때 써요. 벡터가 없는 동안 기억은 단어와 연결로 골라요."),
      scope,
      el("div", { class: "ac2-acts" }, missingBtn, allBtn, sbtn("새로고침", () => showProgress())),
      slot, note.node, progress);
    box.runtimeProgress = showProgress;
    showProgress();

    // the full reset, behind the typed phrase
    const reset = el("section", { class: "ac2-box ac2-dangerzone" }, el("h2", { class: "ac2-h2", style: "color:var(--bad)" }, "전체 DB 초기화"));
    const phrase = el("input", { "aria-label": "초기화 확인 문구", placeholder: "전체 DB 초기화", autocomplete: "off" });
    const rnote = msgBox();
    // off until the phrase is typed exactly (the backend checks it again)
    const resetBtn = el("button", { type: "button", class: "ac2-btn ac2-danger", on: { click: () => doReset() } }, "전체 DB 초기화");
    // and while a reset is on its way, whatever is typed meanwhile
    const phraseTyped = () => phrase.value === "전체 DB 초기화";
    const armReset = () => { resetBtn.disabled = resettingDb || !phraseTyped(); };
    // retype: done or not confirmed, so another press needs the phrase typed
    // again; done: the data is gone, so the counts are read again
    const tellReset = (text, ok, retype, done) => {
      if (retype) { phrase.value = ""; armReset(); }
      if (text) rnote.show(text, ok); else rnote.clear();
      return done ? showProgress() : undefined;
    };
    armResetShown = armReset;
    tellResetShown = tellReset;
    phrase.addEventListener("input", armReset);
    armReset();
    if (resettingDb) tellReset(RESETTING_TEXT, true);
    const doReset = async () => {
      if (resettingDb) return;
      rnote.clear();
      if (!phraseTyped()) return rnote.show(error({ code: "reset_phrase_mismatch" }), false);
      // told here and, when the screen was drawn again meanwhile, there
      const tell = (...said) => Promise.all([tellReset(...said), tellResetShown === tellReset ? undefined : tellResetShown(...said)]);
      resettingDb = true;
      armReset();
      tell(RESETTING_TEXT, true);
      let r;
      try {
        // no time limit (a large database takes minutes), and never sent again by itself
        r = await bridge("/v2/system/reset", { method: "POST", timeoutMs: 0, body: JSON.stringify({ phrase: phrase.value }) });
      } finally {
        resettingDb = false;
        armReset();
        armResetShown(); // the box drawn again meanwhile
        tell("");
      }
      if (resetUnconfirmed(r)) return tell(RESET_UNCONFIRMED_TEXT, false, true);
      if (!r.ok) return tell(error(r), false);
      refreshChip();
      await tell("모든 채팅의 기록을 지웠어요. 설정과 접속 토큰, 보낼 상자는 그대로예요.", true, true, true);
    };
    reset.append(el("div", { class: "ac2-help" }, "모든 채팅의 관찰/기억/이름/벡터를 지워요. 되돌릴 수 없어요. 설정과 접속 토큰은 남아요. 지우려면 아래에 ‘전체 DB 초기화’를 그대로 입력하세요."),
      el("div", { class: "ac2-acts" }, phrase, resetBtn), rnote.node);

    box.append(...nodes(hudBox, vec, parts && parts.between ? parts.between : null, reset));
    liveView(box, showProgress);
    return box;
  }

  // 2.3 저장 공간 수동 정리: what Go counts as left over (/v2/system/storage),
  // cleaned only when ticked and confirmed; apart from 전체 DB 초기화. Folded, it asks nothing.
  function storageCleanupBox() {
    const note = msgBox(), slot = el("div");
    const counts = el("div", { class: "ac2-field" }), result = el("div", { class: "ac2-field", role: "status" });
    const sizeText = (n) => (n >= 1048576 ? (n / 1048576).toFixed(1) + " MiB" : n >= 1024 ? (n / 1024).toFixed(1) + " KiB" : n + " B");
    // a choice changed is asked about again, whatever other write runs
    const pick = (id) => el("input", { id, type: "checkbox", class: "ac2-check", on: { change: () => { if (!cleaning) slot.replaceChildren(); } } });
    const legacy = pick("ac2-clean-legacy"), completed = pick("ac2-clean-completed");
    const cleanBtn = sbtn("선택 항목 정리", () => clean());
    // nothing is chosen while a cleanup is on its way, or before the counts were read
    let cleaning = false, readable = false;
    const arm = () => { legacy.disabled = completed.disabled = cleanBtn.disabled = cleaning || !readable; };
    arm();
    const pickRow = (input, label, help) => el("div", { class: "ac2-field" },
      el("div", { style: "display:flex;align-items:center;gap:8px;min-height:32px" }, input, el("label", { class: "ac2-label", for: input.id }, label)), setHelp(help));
    let reads = 0; // only the latest read draws
    const inspect = async () => {
      const mine = ++reads;
      note.clear();
      const r = await bridge("/v2/system/storage", { method: "GET", timeoutMs: 30000 });
      if (mine !== reads) return;
      const s = r.json;
      readable = r.ok && !!s && typeof s === "object" && !Array.isArray(s);
      picks.hidden = !readable;
      arm();
      if (!readable && !cleaning) slot.replaceChildren(); // no question left open over choices not shown
      counts.replaceChildren();
      if (r.status === 404 || r.status === 405) return counts.append(setHelp("2.3 이상 백엔드에서 지원해요."));
      if (!r.ok) return note.show(errText(r), false);
      if (!readable) return note.show("정리 대상을 읽지 못했어요. 백엔드 응답이 올바르지 않아요. ‘정리 대상 확인’을 다시 눌러 주세요.", false);
      const tables = Array.isArray(s.legacy_backup_tables) ? s.legacy_backup_tables : [];
      counts.append(el("div", { class: "ac2-stats" },
        el("div", { class: "ac2-stat" }, "1.6 이전 백업 테이블", el("b", {}, tables.length + "개")),
        el("div", { class: "ac2-stat" }, "완료된 요청 원문", el("b", {}, s.completed_requests + "건, " + sizeText(s.completed_request_bytes)))));
    };
    const showResult = (done, sent) => {
      const lines = [];
      if (sent.legacy_backups) {
        const tables = done.backups || [];
        lines.push("이전 백업 테이블 " + tables.length + "개 중 " + tables.filter((t) => t.dropped).length + "개를 삭제했어요.");
        for (const t of tables) if (t.error) lines.push(t.table + " 삭제 실패: " + maskCredentials(t.error, ""));
      }
      if (sent.completed_requests) {
        lines.push("완료된 요청 원문 " + (done.completed_requests_cleared || 0) + "건을 비웠어요.");
        if (done.completed_requests_error) lines.push("완료된 요청 원문 비우기 실패: " + maskCredentials(done.completed_requests_error, ""));
      }
      result.replaceChildren(...lines.map((t) => setHelp(t)));
    };
    const clean = () => {
      if (writing) return note.show(BUSY_TEXT, false);
      note.clear();
      result.replaceChildren();
      const sent = { legacy_backups: !!legacy.checked, completed_requests: !!completed.checked };
      if (!sent.legacy_backups && !sent.completed_requests) { slot.replaceChildren(); return note.show("정리할 항목을 하나 이상 골라 주세요.", false); }
      const what = [sent.legacy_backups ? "이전 백업 테이블 삭제" : "", sent.completed_requests ? "완료된 요청 원문 비우기" : ""].filter(Boolean).join(", ");
      askHere(slot, "정리할 항목: " + what + ". 되돌릴 수 없어요. 진행할까요?", "정리하기", async () => {
        // only what was confirmed and is still ticked is sent
        if (!!legacy.checked !== sent.legacy_backups || !!completed.checked !== sent.completed_requests) {
          note.show("고른 항목이 바뀌었어요. ‘선택 항목 정리’를 다시 눌러 확인해 주세요.", false);
          return { ok: true }; // nothing sent; the old question closes
        }
        cleaning = true;
        arm();
        try {
          const r = await bridge("/v2/system/storage/cleanup", { method: "POST", timeoutMs: 0, body: JSON.stringify(sent) });
          if (r.ok) {
            showResult(r.json, sent);
            legacy.checked = completed.checked = false;
          }
          await inspect(); // what is left now, after a failure too
          return r;
        } finally {
          cleaning = false;
          arm();
        }
      });
    };
    const picks = el("div", { class: "ac2-field" },
      pickRow(legacy, "이전 백업 테이블 삭제", "1.6으로 올릴 때 만든 옛 자료의 복사본(ac16bak_)이에요. 지우면 그 복사본으로는 되돌릴 수 없어요."),
      pickRow(completed, "완료된 요청 원문 비우기", "비운 요청은 같은 요청이 다시 와도 저장된 결과를 재사용하지 못해요."),
      setHelp("비워도 디스크 사용량이 바로 줄지 않을 수 있어요. 실제 공간은 데이터베이스(InnoDB)가 테이블을 다시 만들 때 돌아와요."),
      el("div", { class: "ac2-acts" }, cleanBtn));
    picks.hidden = true;
    const box = el("details", { class: "ac2-box" },
      el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "저장 공간 수동 정리"),
      setHelp("기억과 대화 기록은 지우지 않아요. 남아 있는 옛 백업과 끝난 요청의 원문만 골라 정리해요."),
      el("div", { class: "ac2-acts" }, sbtn("정리 대상 확인", inspect)), counts, picks, slot, result, note.node);
    let opened = false;
    box.addEventListener("toggle", () => {
      if (!box.open || opened) return undefined;
      opened = true;
      return inspect();
    });
    return box;
  }

  // Turn HUD (U6's backend): one chip on the chat screen, "AC2, 직전 턴 기억 …",
  // that opens to how the last turns' memory is going, with a retry for a failed turn. What was given
  // stays in the settings' this-turn tab. Every count, stage and retry choice is Go's (/hud). The chip
  // lives in the host's page (SafeElement, asynchronous); a refused page permission leaves it off and the
  // rest of the plugin as it is. The hooks tell it the chat they read (hudSee); it asks again only while a
  // turn is under way.
  const HUD_STATE = { waiting: "대기", running: "진행 중", done: "완료", failed: "실패", retry_waiting: "다시 시도 대기", off: "사용 안 함", skipped: "건너뜀" };
  const HUD_GEN = { done: ["직전 턴 기억 저장됨", "acc"], running: ["직전 턴 기억 만드는 중…", "warn"], waiting: ["직전 턴 기억 기다리는 중", "warn"],
    retry_waiting: ["직전 턴 기억 다시 시도 대기", "warn"], failed: ["직전 턴 기억 만들지 못함", "bad"], off: ["직전 턴은 기억 안 함", "gray"] };
  const HUD_NOTICE = { response_deleted: "삭제를 반영했어요", member_deleted: "삭제를 반영했어요", turn_deleted: "삭제를 반영했어요", response_replaced: "리롤로 바뀐 답을 반영했어요",
    response_new_generation: "리롤로 바뀐 답을 반영했어요", member_edited: "고친 입력을 반영했어요", response_revised: "고친 답을 반영했어요", turn_off: "사용 안 함(OOC)으로 바뀐 턴", reply_off: "응답의 사용 여부가 바뀌었어요" };
  // tones: blue under way, green saved, red failed, gray off
  const HUD_PREP = { jev: "판정 모델", ai: "AI", ai_jev: "AI + 판정 모델", go: "Go 기본" };
  const HUD_PREP_FALLBACK = { decision_off: "전처리 설정 안 됨 (판정 모델 없음)", ai_off: "전처리 설정 안 됨 (AI 연결 없음)", decision_failed: "판정 모델 실패", ai_failed: "AI 실패", ai_and_decision_failed: "AI/판정 모델 실패", store_failed: "설정 읽기 실패", wide_list_failed: "넓은 목록 실패", final_delivery_failed: "최종 전달 실패", nothing_to_choose: "고를 기억 없음" };
  // why no memory went (the backend's empty_reason; a normal result, not a
  // warning) and a window not found by the turns' texts (window_from)
  const HUD_REASON = { none_selected: "후보 중 고른 기억 없음", no_history: "아직 지난 턴 없음", all_in_window: "지난 턴이 모두 대화 창 안에 있음", no_candidates: "이번 장면에 맞는 기억 없음",
    generation_pending: "기억 만드는 중", generation_failed: "기억 만들기 실패한 턴이 있음", no_stored_memory: "저장된 기억 없음", reason_read_failed: "0개 이유를 읽지 못함",
    history_unmatched: "지난 턴 원문을 찾지 못해 창 0턴", hash_only_unmatched: "원문 없이 지문만 와서 창 0턴" };
  const HUD_LINK = { offline: "백엔드에 연결되지 않아 잠시 건너뜀", timeout: "응답 시간 초과 (휴대폰/Termux는 화면이 꺼지면 백엔드가 잠들 수 있어요. 절전 예외나 wake lock을 켜 주세요)", connect_failed: "연결할 수 없음", http_error: "백엔드 오류", decode_failed: "응답을 읽지 못함", body_read_failed: "응답을 읽지 못함" };
  const secs = (ms) => (ms / 1000).toFixed(1) + "초";
  const hudTurnLabel = (row) => (row.display_turn || row.turn) + "턴";
  // 1.10 cache guard: the backend's estimate of where memory went against
  // the request's cache points (placement, not measured tokens)
  const CACHE_VERDICT = { safe: ["캐시 안전", "acc"], ok: ["캐시 안전", "acc"], warn: ["캐시 주의", "warn"], risk: ["캐시 위험", "bad"], bad: ["캐시 위험", "bad"], unknown: ["캐시 판단 불가", "gray"] };
  const CACHE_REASON = {
    cold_first_request: "첫 요청이라 비교할 직전 요청이 없어요", prefix_diverged_before_injection: "기억을 넣는 자리 앞에서 직전 요청과 달라졌어요",
    prefix_diverged_in_cached_range: "캐시 지점 안쪽에서 직전 요청과 달라졌어요", ttl_near_expiry: "캐시 만료가 가까워요", ttl_guard_bypass: "TTL 가드로 느린 단계를 건너뛰었어요",
    anchor_before_cache_point: "앵커 마커가 캐시 지점보다 앞에 있어요", explicit_before_cache_point: "기억이 캐시 지점 앞에 들어갔어요",
    leading_system_cache_merge: "앞쪽 system 메시지와 합쳐져 캐시에 닿을 수 있어요", prev_user_merge_risk: "앞 사용자 메시지와 합쳐질 수 있어요",
    terminal_cached_user_merge: "캐시된 마지막 사용자 메시지와 합쳐져요", tail_guide_cached_user_merge: "끝에 붙인 가이드가 캐시된 메시지와 합쳐져요",
    tail_guide_after_prefill: "끝에 붙인 가이드가 응답 프리필 뒤에 들어가요",
    input_rewrite_before_cache_point: "입력 개선이 캐시 지점 앞 메시지를 바꿔요", request_type: "보조 요청이라 판단하지 않아요",
    pocketrisu_system_hoisted: "PocketRisu가 Claude나 Gemini 요청으로 바꿀 때 system 역할의 기억을 맨 앞으로 올려 캐시 앞부분이 바뀔 수 있어요. 분량과 자리 → 캐시의 ‘내 캐시 환경’에서 ‘PocketRisu 모델 프리셋’을 고르면 제자리에 남아요.",
    non_hoist_adjacent_user_cache_risk: "user 역할로 보낸 기억 바로 옆에 캐시된 사용자 메시지가 있어 하나로 합쳐질 수 있어요. 주입 위치를 옮기면 피할 수 있어요.",
    terminal_cache_point_shifted: "캐시된 마지막 사용자 메시지와 합쳐지지 않도록 캐시 지점 하나를 바로 앞 답변으로 옮겼어요. 캐시 지점 개수는 그대로예요.",
    multi_cache_point_tail_only: "캐시 지점이 여러 개라 마지막 지점 뒤만 다시 쓰고, 앞쪽 지점까지는 캐시에 남아요",
    gemini_tail_deadzone_hint: "참고: 이번에 넣은 기억이 약 2,049토큰을 넘어요. Gemini 4는 끝의 2,049토큰 안쪽 변화만 앞부분 캐시를 지키는 것으로 알려져 있어요. 안쨩/Jevcache와 함께 쓴다면 예산을 직접 조절해 보세요. AC2가 줄이지는 않아요.",
  };
  const CACHE_DIFF_ACTOR = { host: "호스트", ac2: "AC2", "host+ac2": "호스트/AC2", cold: "첫 요청", none: "없음", ttl_window: "TTL 창" };
  const WIRE_REGION = { leading_system: "앞쪽 system", history_prefix: "지난 대화", ac2_memory: "AC2 기억", tail_or_input: "최신 입력/끝부분" };
  const CACHE_TTL_WINDOW = { "5m": "5분", "1h": "1시간" };
  const wireLines = (g) => (!g || g.wire_prefix_pct == null ? [] : [["실제 전송 앞부분 일치율", Math.round(g.wire_prefix_pct) + "%"],
    ...(g.first_diff_region ? [["첫 달라진 구간", WIRE_REGION[g.first_diff_region] || g.first_diff_region]] : [])]);
  function cacheGuardText(g) {
    const [label, tone] = CACHE_VERDICT[g && g.verdict] || CACHE_VERDICT.unknown;
    const parts = [];
    if (g && g.prefix_match_pct != null) parts.push("프리픽스 일치 " + Math.round(g.prefix_match_pct) + "%");
    // 2.2: the request as it really went (the one before this), apart from the host's part above
    parts.push(...wireLines(g).map(([label, text]) => label + " " + text));
    if (g && g.elapsed_seconds != null) parts.push("직전 요청 뒤 " + Math.round(g.elapsed_seconds) + "초");
    // 1.11 (optional): who changed the request before memory, and the cache window it was judged against
    if (g && typeof g.diff_actor === "string" && g.diff_actor) parts.push("바꾼 쪽 " + (CACHE_DIFF_ACTOR[g.diff_actor] || g.diff_actor));
    if (g && typeof g.ttl_window === "string" && g.ttl_window) parts.push("캐시 창 " + (CACHE_TTL_WINDOW[g.ttl_window] || g.ttl_window));
    const reasons = ((g && g.reasons) || []).map((r) => CACHE_REASON[r] || r);
    return { label, tone, detail: parts.join(", "), reasons, bypass: !!(g && g.ttl_guard_bypass) };
  }
  // 2.2: what the last measured answer cost, in the backend's numbers (none
  // from an older backend: no line)
  const CACHE_COST_TITLE = "직전 응답의 토큰과 비용";
  const usdText = (v) => (v < 0 ? "-$" : "$") + Math.abs(v).toFixed(Math.abs(v) >= 1 ? 2 : v !== 0 && Math.abs(v) < 0.0001 ? 6 : 4);
  function cacheCostText(c) {
    if (!c || typeof c !== "object" || c.total_input_tokens == null && c.cached_input_tokens == null && c.cache_write_tokens == null) return [];
    const n = (v) => (Number(v) || 0).toLocaleString("en-US"), pct = (v) => Math.round(v * 10) / 10 + "%";
    const whole = c.total_input_tokens != null ? " / 전체 입력 " + n(c.total_input_tokens) : "";
    // a read count that was told is shown, also when what it is a part of is not known
    const read = c.cached_input_tokens == null ? "캐시 읽음 미제공" + (whole && whole + " 토큰")
      : (c.hit_pct != null && whole ? "적중 " + pct(c.hit_pct) : "적중률 미확정") + ", 읽음 " + n(c.cached_input_tokens) + whole + " 토큰";
    const lines = [read + ", 쓰기 " + n(c.cache_write_tokens) +
      (c.output_tokens != null ? ", 출력 " + n(c.output_tokens) : "") + " 토큰"];
    if (c.cost_source === "provider_reported" && c.actual_cost_usd != null) lines.push("실청구 " + usdText(c.actual_cost_usd));
    else if (c.cost_source === "estimated" && c.actual_cost_usd != null) lines.push("추정 " + (c.upper_bound ? "최대 " : "") + usdText(c.actual_cost_usd) + (c.output_excluded ? " (출력 제외)" : ""));
    else lines.push("단가 미확인" + (c.model ? " (" + c.model + ")" : "") + ", 토큰 수만 보여요");
    if (c.net_savings_usd > 0) lines.push("캐시로 " + (c.upper_bound ? "최소 " : "") + usdText(c.net_savings_usd) + " 절감" + (c.net_savings_pct != null ? " (" + pct(c.net_savings_pct) + ")" : ""));
    else if (c.net_savings_usd < 0) lines.push("캐시 쓰기 때문에 " + (c.upper_bound ? "최대 " : "") + usdText(-c.net_savings_usd) + " 더 나왔어요");
    if (c.calls_estimated) lines.push("호출 수는 작업 수로 어림한 값이에요");
    return lines;
  }
  // cached / whole input. Some providers' input count leaves the cached tokens
  // out: without the backend's total it is no whole to show them against
  function usageTokensText(usage, cost) {
    const cached = usage?.cached_input_tokens, input = usage?.input_tokens;
    // a 2.1 backend tells neither the total nor the format: whose way of
    // counting the input is in is not known, however the two numbers compare
    if (cost?.total_input_tokens == null && cached != null && (usage.usage_format == null || input != null && cached > input)) return "캐시 읽음 " + cached + " 토큰";
    const whole = usage?.usage_format === "anthropic" && input != null ? input + (cached ?? 0) + (usage.cache_write_tokens ?? 0) : input;
    return (cached ?? "미제공") + " / " + (cost?.total_input_tokens ?? whole ?? "미제공") + " 토큰";
  }
  const CACHE_MEASURE_TITLE = "실제 캐시 적중률 (브라우저 기록 기준)";
  const CACHE_ESTIMATE_TITLE = "기억 위치 기준 캐시 안전도 (예상)";
  function cacheMonSummary() {
    const L = cacheMon.latest;
    const latest = cacheMon.denied && !(L && L.meta) ? "fetchLogs 권한이 없어 실측을 읽지 못했어요"
      : !L ? (cacheMon.baseline ? "다음 응답부터 집계해요" : "아직 읽은 기록이 없어요")
      : L.measured ? "실측 적중 " + cachePct(L.pct) + "% (" + L.cached + "/" + L.prompt + ")"
      : "실측 미제공" + (L.reason === "streamed_fetch_unreadable" ? " (RisuAI가 스트리밍 응답 내용을 남기지 않아 읽을 수 없어요)" : "");
    const lines = [latest];
    if (cacheMon.measured) lines.push("세션 누적 캐시 " + cacheMon.sessionCached + " 토큰 / 입력 " + cacheMon.sessionPrompt + " 토큰 (" + (cacheMon.sessionPrompt ? Math.round((1000 * cacheMon.sessionCached) / cacheMon.sessionPrompt) / 10 : 0) + "%)");
    if (cacheMon.sessionCacheWrite || cacheMon.sessionOutput || cacheMon.sessionReportedCount > 0) lines.push("세션 누적 캐시 쓰기 " + cacheMon.sessionCacheWrite + " 토큰, 출력 " + cacheMon.sessionOutput + " 토큰" +
      (cacheMon.sessionReportedCount > 0 ? ", 실청구 " + usdText(cacheMon.sessionReportedCost) : "") + " (응답 " + cacheMon.sessionMeasuredTurns + "건)");
    if (cacheMon.excluded429) lines.push("429 응답 " + cacheMon.excluded429 + "건은 적중률에서 뺐어요");
    if (cacheMon.error) lines.push("읽기 오류: " + cacheMon.error);
    const alert = cacheMon.drop ? "실측 적중 " + cachePct(cacheMon.drop.from) + "% → " + cachePct(cacheMon.drop.to) + "% 급락" : null;
    return { lines, latest, bar: cacheMon.recent.slice(-10), alert };
  }
  const cachePct = (p) => Math.round(p * 10) / 10;
  const cacheBarColor = (p) => (p == null ? "#9AA4B8" : p >= 70 ? "#249674" : p >= 30 ? "#C9822B" : "#B4233C");
  const hudStage = (t, key) => ((t && t.stages) || []).find((s) => s.key === key) || {};
  const hudCacheWarning = (g) => !!g && ["warn", "bad", "risk"].includes(g.verdict);
  function hudState(v, link, readFail, chip, guard) {
    const turns = (v && v.turns) || [];
    const latest = turns[0];
    const prev = turns[1] || latest;
    const g = hudStage(prev, "generation");
    const failed = turns.filter((t) => ["failed", "retry_waiting"].includes(hudStage(t, "generation").state))
      .map((t) => ({ ...t, state: hudStage(t, "generation").state, detail: hudStage(t, "generation").detail }))
      .concat(((v && v.failures) || []).filter((f) => ["failed", "retry_waiting"].includes(f.state)));
    const failure = failed[0];
    const count = hudStage(latest, "injected").count || 0;
    const normal = count ? "기억 " + count + "개를 넣었어요" : "기억 정리 완료";
    if (link) return { kind: "link", tone: "bad", text: link.aux ? "보조 요청 연결 실패" : "기억 없이 보냈어요", title: "백엔드 연결 실패" };
    if (readFail) return { kind: "read", tone: "bad", text: "HUD 상태를 읽지 못함", title: "HUD 상태를 읽지 못함" };
    if (failure) {
      const waiting = failure.state === "retry_waiting";
      return { kind: "failure", tone: waiting ? "warn" : "bad", text: hudTurnLabel(failure) + (waiting ? " 실패, 곧 다시" : "을 기억 못 했어요"), title: hudTurnLabel(failure) + "을 기억 못 했어요", failed };
    }
    if (chip === "no_critic") return { kind: "model", tone: "warn", text: "기억할 모델이 없어요", title: "기억할 모델이 없어요" };
    if (chip === "embedding_failed") return { kind: "embedding", tone: "warn", text: "최근 기억만 넣었어요", title: "최근 기억만 넣었어요" };
    if (chip === "given_up") return { kind: "failure", tone: "bad", text: "기억을 못 했어요", title: "기억을 못 했어요", failed };
    if (hudCacheWarning(guard)) return { kind: "cache", tone: "warn", text: "캐시가 깨질 수 있어요", title: "요금이 더 나올 수 있어요" };
    if (latest && (latest.off || hudStage(latest, "generation").state === "off")) return { kind: "skip", tone: "gray", text: "이번 턴은 기억 안 함", title: "이번 턴은 기억하지 않아요" };
    if (latest && (hudStage(latest, "injected").state === "running" ||
      (hudStage(latest, "observed").state === "done" && hudStage(latest, "injected").state === "waiting" && hudStage(latest, "response_saved").state === "waiting"))) {
      return { kind: "choose", tone: "run", text: "기억 고르는 중", title: "넣을 기억을 고르고 있어요" };
    }
    if (chip === "generating" || chip === "retrying" || g.state === "running" || (g.state === "waiting" && hudStage(prev, "confirmed").state === "done") || ((v && v.failures) || []).some((f) => f.state === "running" || f.state === "waiting")) {
      return { kind: "working", tone: "run", text: "기억하는 중", title: normal };
    }
    return { kind: "normal", tone: "acc", text: count ? "기억 " + count + "개 넣음" : normal, title: normal };
  }
  // narrative support (E03): what the guide and the input improvement did
  const NARR_TEXT = { ai_off: "출판사 설정 안 됨 (AI 연결 없음)", ai_failed: "AI 실패", store_failed: "설정 읽기 실패", nothing_to_guide: "넣은 비밀 아닌 기억 없음", nothing_kept: "근거 있는 항목 없음",
    no_budget: "예산 0", no_time_left: "시간 부족", no_input_text: "입력 글 없음" };
  const GUIDE_TEXT = { weak: "약하게", mid: "중간", strong: "강하게" };
  function narrLine(n) {
    const quiet = { made: 1, nothing_kept: 1, nothing_to_guide: 1, changed: 1, unchanged: 1 };
    const parts = [];
    // the guide and the input stopped for one reason: the reason told once, last
    const same = n.level && n.input && n.guide && n.guide === n.input_result && !quiet[n.guide];
    if (n.level) parts.push("가이드 " + (GUIDE_TEXT[n.level] || n.level) + (same ? "" : ", " + (n.guide === "made" ? n.kept + "개" + (n.dropped ? " (근거 없어 뺌 " + n.dropped + ")" : "") : NARR_TEXT[n.guide] || n.guide || "")));
    else if (n.guide) parts.push(NARR_TEXT[n.guide] || n.guide);
    if (n.input) parts.push(n.input_result === "changed" && n.input === "blend" ? "입력에 기억 녹임" : "입력 " + (n.input_result === "changed" ? "다듬음" : n.input_result === "unchanged" ? "그대로" : "원문 그대로" + (same ? "" : ", " + (NARR_TEXT[n.input_result] || n.input_result || ""))));
    if (same) parts.push(NARR_TEXT[n.guide] || n.guide);
    const warn = (n.guide && !quiet[n.guide]) || (n.input && n.input_result && !quiet[n.input_result]);
    return [warn ? "!" : "✓", "서사 지원 " + secs(n.ms || 0), parts.join(", "), warn ? "warn" : ""];
  }
  // what one turn shows: [mark, title, detail, tone], in order
  function hudLines(t) {
    const st = {};
    for (const s of t.stages || []) st[s.key] = s;
    const out = [];
    const inj = st.injected || {};
    const p = t.injection && t.injection.preprocess;
    if (p) {
      // the mode chosen; when it fell back, why; otherwise what it did
      const calls = [p.decision_calls ? "판정 " + p.decision_calls + "번" : "", p.ai_calls ? "AI " + p.ai_calls + "번" : ""].filter(Boolean).join(", ");
      const detail = p.ran === "go" ? (HUD_PREP[p.mode] || p.mode) + " 못 함 → Go 기본, " + (HUD_PREP_FALLBACK[p.fallback] || p.fallback || "")
        : [HUD_PREP[p.ran] || p.ran, p.ran !== p.mode ? "(" + (HUD_PREP_FALLBACK[p.fallback] || p.fallback || "") + ")" : "", calls, "뺌 " + p.removed + ", 더함 " + p.added].filter(Boolean).join(", ");
      // nothing to choose is a normal skip, not a failure
      const skip = p.ran === "go" && p.fallback === "nothing_to_choose";
      out.push([skip ? "–" : p.ran === "go" ? "!" : "✓", "기억 고르기 " + secs(p.ms || 0), skip ? "건너뜀, " + HUD_PREP_FALLBACK.nothing_to_choose : detail, p.ran === "go" && !skip ? "warn" : ""]);
    }
    const n = t.injection && t.injection.narrative;
    if (n) out.push(narrLine(n));
    if (inj.state === "done") out.push(["✓", "기억 넣음" + (inj.elapsed_ms != null ? " " + secs(inj.elapsed_ms) : ""), (inj.count || 0) + "개" + [inj.reason && HUD_REASON[inj.reason] ? HUD_REASON[inj.reason] : inj.reason, /_unmatched$/.test(inj.window_from || "") && HUD_REASON[inj.window_from], inj.detail ? WARNING_TEXT[inj.detail] || inj.detail : ""].filter(Boolean).map((x) => ", " + x).join(""), ""]);
    const rs = st.response_saved || {};
    if (rs.state === "done") out.push(["✓", "응답 저장", "", ""]);
    else if (inj.state === "done") out.push(["…", "응답 기다리는 중" + (rs.elapsed_ms != null ? " " + secs(rs.elapsed_ms) : ""), "", ""]);
    const cf = st.confirmed || {};
    out.push(cf.state === "done" ? ["✓", "다음 입력으로 확정", "", ""] : ["…", "다음 입력 기다리는 중", "기억은 다음 입력 때 만들어요", ""]);
    const g = st.generation || {};
    if (g.state === "done") out.push(["✓", "기억 " + (g.count || 0) + "개 만듦" + (g.elapsed_ms != null ? " " + secs(g.elapsed_ms) : ""), t.attempt > 1 && t.attempts ? t.attempts + "번 중 " + t.attempt + "번째에 성공" : "", ""]);
    else if (g.state === "running") out.push(["…", (t.retried ? "다시 시도 중" : "기억 만드는 중") + (g.elapsed_ms != null ? " " + secs(g.elapsed_ms) : ""), t.attempts ? t.attempts + "번 중 " + t.attempt + "번째" : "", ""]);
    else if (g.state === "waiting" && cf.state === "done") out.push(["…", t.retried ? "다시 시도 요청함" : "기억 만들기 기다리는 중", "", ""]);
    else if (g.state === "off") out.push(["–", "이 턴은 기억 안 함", "사용 안 함(OOC)", ""]);
    else if (g.state === "failed" || g.state === "retry_waiting") out.push(["fail", "기억 만들기 실패", g.detail ? (WARNING_TEXT[g.detail] || g.detail) : "", "bad"]);
    const vc = st.vectors || {};
    if (vc.state === "done") out.push(["✓", "벡터 저장" + (vc.elapsed_ms != null ? " " + secs(vc.elapsed_ms) : ""), "", ""]);
    else if (vc.state === "skipped") out.push(["–", "벡터 저장 건너뜀", "만든 기억이 없어요", ""]);
    else if (vc.state === "running") out.push(["…", "벡터 저장 중", "", ""]);
    else if (vc.state === "failed" || vc.state === "retry_waiting") out.push(["!", "벡터 저장 실패", vc.detail || "", "warn"]);
    return out;
  }
  function hudStart() {
    const ui = { chat: "", chatGen: 0, view: null, doc: null, denied: false, root: null, listeners: [], open: null, dismissed: false, lookupSeq: 0, claimSeq: 0, seenSeq: 0, seenChat: "", epoch: 0, serial: Promise.resolve(), stopped: false, links: {}, readFail: null, legacy: null, steps: false, raw: false, pos: null, drag: null, dragged: false, noticesMore: false, themeLoaded: false, actionable: "", hudSeq: 0, hudTag: "", muting: false, muteError: "" };
    const safe = (fn) => (...args) => Promise.resolve().then(() => fn(...args)).catch((e) => { recordPluginError(e); console.warn("[AC2] HUD", e); });
    const cancel = () => { if (chipTimer) clearTimeout(chipTimer); chipTimer = null; };
    const remove = async () => {
      for (const [target, id, type] of ui.listeners) {
        try { await target.removeEventListener(type || "click", id); } catch (e) { recordPluginError(e); }
      }
      ui.listeners = [];
      if (ui.root) { try { await ui.root.remove(); } catch (e) { recordPluginError(e); } }
      ui.root = null;
    };
    const node = async (tag, text, style) => {
      const n = await ui.doc.createElement(tag);
      if (text != null) await n.setTextContent(String(text));
      if (style) await n.setStyleAttribute(style);
      return n;
    };
    const add = async (parent, tag, text, style) => { const n = await node(tag, text, style); await parent.appendChild(n); return n; };
    const click = async (n, fn) => { ui.listeners.push([n, await n.addEventListener("click", safe(fn)), "click"]); };
    const on = async (n, type, fn) => { ui.listeners.push([n, await n.addEventListener(type, safe(fn)), type]); };
    // where the HUD sits: moved by dragging its chip, kept on this device as
    // the offset from where it starts, always inside the screen
    const POS_KEY = "ac2_hud_pos_v1";
    // the UI v3 light and dark palettes, so the HUD matches the theme
    // chosen in settings
    const hudPal = () => (uiTheme === "dark"
      ? { panel: "#1D2128", soft: "#282E38", line: "#3B4350", ink: "#E8EBF1", ink2: "#B4BCC9", mute: "#929BAB", acc: "#A3BDD6", accbg: "#2A3645", acctx: "#D3E1EE", warn: "#E0AB7B", warnbg: "#2D241D", warnln: "#5E4730", bad: "#EB9C9C", badbg: "#33201F", badln: "#6D3A3A", badbtn: "#A94A4A", shadow: "0 8px 24px rgba(0,0,0,.42)" }
      : { panel: "#FFFFFF", soft: "#EEF4F1", line: "#CFDBD6", ink: "#15211E", ink2: "#475752", mute: "#5B6B65", acc: "#08705F", accbg: "#DFF2EC", acctx: "#0A4A41", warn: "#AD3F0B", warnbg: "#FDF0E8", warnln: "#EFCDB6", bad: "#B3261E", badbg: "#FDECEB", badln: "#EFBDB8", badbtn: "#B3261E", shadow: "0 8px 24px rgba(21,33,30,.18)" });
    let pal = hudPal();
    const wrapBottom = (p) => "clamp(12px,calc(62px + env(safe-area-inset-bottom,0px) - " + (p ? p.dy : 0) + "px),calc(100vh - 80px))";
    const wrapStyle = (p) => "position:fixed;right:clamp(12px,calc(12px - " + (p ? p.dx : 0) + "px),calc(100vw - min(280px,calc(100vw - 24px))));bottom:" + wrapBottom(p) + ";z-index:1000;width:min(276px,calc(100vw - 24px));display:flex;flex-direction:column;align-items:flex-end;pointer-events:none;font:13px/1.55 system-ui,'IBM Plex Sans KR',sans-serif;color:" + pal.ink + ";box-sizing:border-box";
    const keepPos = async () => { try { if (store) await store.setItem(POS_KEY, ui.pos); } catch (e) { recordPluginError(e); } };
    const BTN = () => "font:inherit;color:" + pal.ink2 + ";background:transparent;border:1px solid " + pal.line + ";border-radius:10px;min-height:34px;padding:0 6px;cursor:pointer";
    const QUIET = () => "font:inherit;font-size:12px;color:" + pal.mute + ";background:transparent;border:0;padding:6px 0;cursor:pointer";
    const cacheGuardOf = () => cacheGuardFor(ui.chat);
    const CACHE_TONE = () => ({ acc: pal.acc, warn: pal.warn, bad: pal.bad, gray: pal.mute });
    const CARD = () => "background:" + pal.soft + ";border:1px solid " + pal.line + ";border-radius:9px;padding:8px 10px;display:flex;flex-direction:column;gap:4px";
    const drawCache = async (panel, showMonitor) => {
      const cg = cacheGuardOf();
      const tones = CACHE_TONE();
      if (cg) {
        const t = cacheGuardText(cg);
        const c = tones[t.tone] || tones.gray;
        const card = await add(panel, "div", null, CARD());
        await add(card, "div", CACHE_ESTIMATE_TITLE, "color:" + pal.mute + ";font-size:11px");
        const row = await add(card, "div", null, "display:flex;flex-wrap:wrap;gap:6px;align-items:center");
        await add(row, "span", t.label, "font-weight:600;border-radius:999px;padding:1px 8px;color:" + c + ";background:" + c + "22");
        if (t.bypass) await add(row, "span", "TTL 우회", "border-radius:4px;padding:1px 8px;color:" + pal.acctx + ";background:" + pal.accbg);
        if (t.detail) await add(row, "span", t.detail, "color:" + pal.mute);
        for (const r of t.reasons) await add(card, "div", r, "color:" + pal.ink2);
        const cost = showMonitor ? cacheCostText(cg.cache_cost) : [];
        if (cost.length) await add(card, "div", CACHE_COST_TITLE, "color:" + pal.mute + ";font-size:11px");
        for (const l of cost) await add(card, "div", l, "color:" + pal.ink2);
      }
      if (!showMonitor || !cacheMon.on) return;
      const s = cacheMonSummary();
      const box = await add(panel, "div", null, CARD());
      await add(box, "div", CACHE_MEASURE_TITLE, "color:" + pal.mute + ";font-size:11px");
      const head = await add(box, "div", null, "display:flex;gap:6px;align-items:center");
      await add(head, "div", s.latest, "flex:1;font-weight:600");
      const scan = await add(head, "button", "실측 스캔", BTN() + ";min-height:24px;padding:0 8px");
      await click(scan, async () => { await scanFetchLogs(false); });
      for (const l of s.lines.slice(1)) await add(box, "div", l, "color:" + pal.mute);
      if (s.bar.length) {
        const bar = await add(box, "div", null, "display:flex;gap:2px;height:8px");
        for (const p of s.bar) await add(bar, "span", null, "flex:1;border-radius:2px;background:" + cacheBarColor(p));
      }
      if (s.alert) await add(box, "div", s.alert, "border-radius:8px;padding:6px 10px;background:" + pal.badbg + ";border:1px solid " + pal.badln + ";color:" + pal.bad);
    };
    const draw = async () => {
      if (!ui.themeLoaded) {
        ui.themeLoaded = true;
        try { await loadTheme(); } catch (e) { recordPluginError(e); }
      }
      pal = hudPal();
      const v = ui.view;
      const enabled = !!(v && v.settings && v.settings.enabled);
      const link = (!v || enabled) && ui.links[ui.chat] || null;
      const readFail = enabled && ui.readFail && ui.readFail.chat === ui.chat ? ui.readFail : null;
      const turns = (enabled && v.turns) || [];
      const failures = (enabled && v.failures) || [];
      const guard = enabled ? cacheGuardOf() : null;
      // the warning switched off: the estimate stays under 처리 과정 보기, but
      // neither names the state nor brings a hidden HUD back
      const warnGuard = guard && v.settings.cache_warnings !== false ? guard : null;
      // a 1.x backend: one calm line until it is updated, unless the HUD was
      // read as turned off before
      const old = v && !enabled ? null : ui.legacy;
      const state = old ? { kind: "legacy", tone: "warn", text: "백엔드 업데이트 필요", title: "백엔드 업데이트 필요", version: old.version } : hudState(v, link, readFail, ui.chip, warnGuard);
      if (state.kind !== "cache") ui.muteError = "";
      const actionable = ["bad", "warn"].includes(state.tone)
        ? JSON.stringify([ui.chat, state.kind, state.failed?.map((f) => [f.turn, f.state, f.attempt]), link, readFail, warnGuard?.verdict]) : "";
      if (actionable && actionable !== ui.actionable) { ui.dismissed = false; ui.raw = false; }
      ui.actionable = actionable;
      const hidden = ui.stopped || unloaded || settingsShown || ui.dismissed || ui.denied || !(old || turns.length || failures.length || link || readFail || (enabled && (warnGuard || cacheMon.on || ["no_critic", "embedding_failed", "given_up"].includes(ui.chip))));
      const narrow = typeof window !== "undefined" && window.innerWidth >= 100 && window.innerWidth < 1120;
      const open = ui.open == null ? !(v && v.settings && v.settings.compact) && !narrow : ui.open;
      // Keep the root and its listeners when the visible content has not changed.
      const shown = JSON.stringify([ui.chat, uiTheme, open, state, ui.steps, ui.raw, ui.noticesMore, open ? v : null, open ? link : null, open ? readFail : null, open && (hudCacheWarning(warnGuard) || ui.steps) ? guard : null, open && ui.steps ? ui.timing : null, open && ui.steps && cacheMon.on ? cacheMonSummary() : null, ui.muting, ui.muteError], (k, x) => k === "elapsed_ms" || k === "total_ms" ? undefined : x);
      if (!hidden && ui.root && ui.body && shown === ui.shown) {
        if (open && ui.steps) {
          const timings = ((ui.timing && ui.timing.stages) || []).map((stage) => hudStageTime(stage.elapsed_ms));
          const titles = turns.flatMap((t) => hudLines(t).map((l) => l[1]));
          const values = timings.concat(titles);
          for (const [i, entry] of ui.timeNodes.entries()) {
            if (entry.text !== values[i]) { await entry.node.setTextContent(values[i]); entry.text = values[i]; }
          }
        }
        // Appending a mounted root again moves it, and a mobile browser then
        // scrolls the open panel back to its top: only when the page took it out.
        let attached = null;
        if (typeof ui.root.getParent === "function") {
          try { attached = !!(await ui.root.getParent()); } catch (_) { /* asked by its tag below */ }
        }
        if (attached === null && ui.hudTag) {
          const from = typeof ui.body.querySelector === "function" ? ui.body : ui.doc;
          try { attached = !!(await from.querySelector('[x-ac2-hud="' + ui.hudTag + '"]')); } catch (_) { /* unknown: put it back */ }
        }
        if (!attached) await ui.body.appendChild(ui.root);
        return;
      }
      await remove();
      ui.shown = null;
      if (hidden) return;
      if (!ui.doc) {
        try { ui.doc = await api.getRootDocument(); } catch (_) { ui.denied = true; return; }
        if (!ui.doc) { ui.denied = true; return; }
      }
      if (ui.stopped || unloaded || settingsShown) return;
      const body = await ui.doc.querySelector("body");
      if (!body) return;
      const at = (ui.drag && ui.drag.at) || ui.pos;
      const wrap = await node("section", null, wrapStyle(at));
      ui.root = wrap;
      // the host allows only x- attributes; one tag per root, so a root whose
      // removal failed is not taken for this one
      ui.hudTag = "";
      if (typeof wrap.setAttribute === "function") {
        const tag = BOOT_ID + "-" + (++ui.hudSeq);
        try { await wrap.setAttribute("x-ac2-hud", tag); ui.hudTag = tag; } catch (e) { recordPluginError(e); }
      }
      ui.timeNodes = [];
      const loud = state.tone === "bad" || state.tone === "warn";
      const color = state.tone === "bad" ? pal.bad : state.tone === "warn" || state.tone === "run" ? pal.warn : state.tone === "gray" ? pal.mute : pal.acc;
      const border = state.tone === "bad" ? pal.badln : state.tone === "warn" ? pal.warnln : pal.line;
      const dot = (parent, hollow = false) => add(parent, "span", null, "display:inline-block;width:8px;height:8px;flex:none;border-radius:50%;box-sizing:border-box;border:1px solid " + color + ";background:" + (hollow ? "transparent" : color));
      const go = async (tab, sub) => {
        settingsTab = tab;
        if (sub) { settingsSection = settingsSectionMob = sub; settingsAsked = true; }
        await openSettings();
      };
      const expand = async () => { ui.open = true; await render(); };
      const retry = async (f, parent) => {
        const chat = ui.chat;
        const r = await bridge("/v2/runtime/retry", { method: "POST", body: JSON.stringify({ chat_id: chat, turn: f.turn }) });
        if (!r.ok) return add(parent, "div", errText(r), "color:" + pal.bad);
        if (ui.chat === chat) { ui.view = r.json; await render(); poll(); }
      };
      const button = async (parent, label, fn, style) => {
        const b = await add(parent, "button", label, style || BTN());
        await click(b, fn);
        return b;
      };
      const reconnect = () => go("system", "link");
      const models = () => go("models", "models");
      const seeMem = ["넣은 기억 보기", () => go("home")];
      const fix = ["답이 이상했나요?", () => go("fix")];
      // off only once the backend has saved it; until then, and when it could
      // not, the warning stays. The setting is every chat's; a failure is told
      // only where it was pressed, while that chat is still shown
      const muteCache = async () => {
        if (ui.muting) return;
        const startChat = ui.chat, startGen = ui.chatGen;
        ui.muting = true; ui.muteError = "";
        let saved = null;
        try {
          await render();
          saved = (await hudPost({ cache_warnings: false })).saved;
          if (saved.ok) {
            ui.muteError = "";
            if (ui.view) ui.view = { ...ui.view, settings: { ...ui.view.settings, ...hudSaved } };
          } else if (ui.chat === startChat && ui.chatGen === startGen) ui.muteError = errText(saved);
        } finally {
          ui.muting = false;
          await render();
        }
        if (saved && saved.ok) poll(); // an answer asked for before the save may still arrive
      };
      const first = state.failed && state.failed[0];
      let actions = [seeMem, fix], inline = null;
      if (state.kind === "legacy") {
        actions = [["업데이트 열기", () => go("home")]];
        inline = ["열기", actions[0][1]];
      } else if (state.kind === "link" || state.kind === "read") {
        actions =[["다시 연결", reconnect], ["연결 설정", reconnect]];
        inline = actions[0];
      } else if (state.kind === "failure") {
        actions = first && first.retry ? [["지금 다시", () => retry(first, wrap)], ["모델 바꾸기", models]] : [["모델 바꾸기", models], seeMem];
        inline = first && first.retry ? [first.state === "retry_waiting" ? "지금" : "다시", actions[0][1]] : actions[0];
      } else if (state.kind === "model") {
        actions = [["모델 정하기", models], seeMem];
        inline = ["정하기", models];
      } else if (state.kind === "embedding") {
        actions = [["모델 보기", models], seeMem];
        inline = ["왜요?", expand];
      } else if (state.kind === "cache") {
        actions = [["자리 바꾸기", () => go("budget", "amount")], [ui.muting ? "끄는 중…" : "경고 끄기", muteCache]];
        inline = ["왜요?", expand];
      }
      let grip;
      if (!open) {
        const pill = await add(wrap, "div", null, "display:flex;align-items:center;min-height:34px;max-width:100%;box-sizing:border-box;border:1px solid " + border + ";border-radius:999px;background:" + (state.tone === "bad" ? pal.badbg : state.tone === "warn" ? pal.warnbg : pal.panel) + ";box-shadow:" + (loud ? pal.shadow : "0 2px 8px rgba(0,0,0,.14)") + ";pointer-events:auto");
        grip = await add(pill, "button", null, "display:flex;align-items:center;gap:7px;min-width:0;min-height:34px;padding:0 10px;border:0;background:transparent;color:" + pal.ink + ";font:inherit;font-weight:600;cursor:grab;touch-action:none");
        await dot(grip, state.tone === "gray");
        await add(grip, "span", state.text);
        await click(grip, async () => { if (ui.dragged) { ui.dragged = false; return; } await expand(); });
        if (inline) await button(pill, inline[0], inline[1], BTN() + ";min-height:26px;border-radius:999px;margin:0 4px;white-space:nowrap;flex:none" + (state.tone === "bad" ? ";background:" + pal.badbtn + ";color:#fff;border:0" : ""));
      } else {
        const panel = await add(wrap, "div", null, "width:100%;box-sizing:border-box;max-height:max(60px,calc(100vh - " + wrapBottom(at) + " - 12px));overflow:auto;background:" + pal.panel + ";color:" + pal.ink + ";border:1px solid " + border + ";border-radius:16px;padding:13px 15px 8px;display:flex;flex-direction:column;gap:8px;box-shadow:" + pal.shadow + ";pointer-events:auto;overflow-wrap:anywhere;word-break:keep-all");
        const head = await add(panel, "div", null, "display:flex;align-items:flex-start;gap:8px");
        grip = await add(head, "div", null, "flex:1;display:flex;align-items:center;gap:7px;font-size:14.5px;font-weight:700;line-height:1.45;cursor:grab;touch-action:none;user-select:none");
        if (loud) await dot(grip);
        await add(grip, "span", state.title);
        await button(head, "접기", async () => { ui.open = false; await render(); }, QUIET() + ";white-space:nowrap");
        if (state.kind === "legacy") {
          await add(panel, "div", "백엔드 " + state.version + " → " + PLUGIN_VERSION, "font-weight:600");
          await add(panel, "div", "플러그인이 백엔드보다 새 버전이에요. 기존 기억과 설정은 그대로 남아 있어요.", "color:" + pal.ink2);
        } else if (link || readFail) {
          const f = link || readFail;
          await add(panel, "div", (link ? "AC2 연결 실패, " : "") + (HUD_LINK[f.kind] || f.kind || "") + (f.status ? ", " + f.status : "") + ", " + clock(f.at), "color:" + pal.ink2);
          await add(panel, "div", link ? (link.aux ? "보조 요청(번역 등)이라 기억과는 상관없어요." : "이 요청은 기억 없이 보냈어요.") : "아래는 마지막으로 읽은 상태예요.", "color:" + pal.ink2);
        } else if (state.kind === "failure") {
          for (const f of state.failed.slice(0, 3)) {
            const tries = f.attempts && f.attempt > 0 ? f.attempts + "번 중 " + f.attempt + "번째 실패" : "";
            const again = f.next_at ? "다음 시도 " + clock(f.next_at) : f.state === "retry_waiting" ? "곧 다시 시도" : "자동 재시도 끝";
            const row = await add(panel, "div", null, "color:" + pal.ink2);
            await add(row, "div", hudTurnLabel(f) + ", " + [tries, again].filter(Boolean).join(", "));
            if (f !== first && f.retry) await button(row, "지금 다시", () => retry(f, row));
          }
          if (state.failed.length > 3) await add(panel, "div", "그 밖에 " + (state.failed.length - 3) + "턴도 기억을 못 했어요", "color:" + pal.mute);
          await add(panel, "div", "대화는 이어지고, 이 턴의 기억만 비어 있어요.", "color:" + pal.ink2);
        } else if (state.kind === "model") {
          await add(panel, "div", "모델을 정하면 그때부터 기억을 만들어요.", "color:" + pal.ink2);
        } else if (state.kind === "embedding") {
          await add(panel, "div", "임베딩 모델이 답하지 않아 오래된 기억이 빠졌을 수 있어요.", "color:" + pal.ink2);
        } else if (state.kind === "skip") {
          await add(panel, "div", "‘사용 안 함’으로 꺼 둔 턴이라 기억을 만들지 않아요.", "color:" + pal.ink2);
        } else if (state.kind === "cache") {
          await add(panel, "div", "캐시 지점이 바뀌면 입력 요금이 늘 수 있어요.", "color:" + pal.ink2);
        } else {
          const rows = await add(panel, "div", null, "display:grid;grid-template-columns:auto 1fr;gap:5px 8px;align-items:center");
          for (const t of turns.slice().reverse()) {
            const g = hudStage(t, "generation");
            const text = g.state === "done" ? "새 기억 " + (g.count || 0) + "개를 남겼어요"
              : g.state === "running" ? "지금 기억하고 있어요"
              : g.state === "off" ? "이 턴은 기억 안 함"
              : hudStage(t, "confirmed").state === "done" ? "곧 기억할게요"
              : hudStage(t, "response_saved").state === "done" ? "다음 말을 보내면 기억해요"
              : state.kind === "choose" ? "기억을 고르는 중이에요" : "답을 기다리고 있어요";
            await add(rows, "span", hudTurnLabel(t), "color:" + pal.mute + ";font-variant-numeric:tabular-nums");
            await add(rows, "span", text);
          }
        }
        if (hudCacheWarning(warnGuard) || ui.steps) await drawCache(panel, ui.steps);
        if (ui.muteError) await add(panel, "div", "경고를 끄지 못했어요. " + ui.muteError, "color:" + pal.bad);
        const acts = await add(panel, "div", null, "display:flex;gap:7px");
        for (const [i, [label, handler]] of actions.entries()) {
          await button(acts, label, handler, BTN() + ";flex:1;min-width:0;font-weight:600" + (!i ? ";border:0;background:" + (state.tone === "bad" ? pal.badbtn : pal.accbg) + ";color:" + (state.tone === "bad" ? "#fff" : pal.acctx) : "")
            // the host's elements have no disabled: a press meanwhile is passed over
            + (ui.muting && handler === muteCache ? ";opacity:.55;cursor:default" : ""));
        }
        if (ui.raw && state.failed) {
          const raw = await add(panel, "div", null, CARD() + ";font-family:ui-monospace,monospace;font-size:11px;word-break:break-word");
          for (const f of state.failed) await add(raw, "div", hudTurnLabel(f) + ": " + (f.detail || "기록된 오류 없음"));
        }
        if (ui.steps) {
          const grid = await add(panel, "div", null, "display:grid;grid-template-columns:1fr auto;gap:3px 9px;border-top:1px solid " + pal.line + ";padding-top:8px;font-size:12px");
          for (const stage of (ui.timing && ui.timing.stages) || []) {
            await add(grid, "span", HUD_TIMING_TEXT[stage.key] || stage.key, "color:" + pal.ink2);
            const text = hudStageTime(stage.elapsed_ms);
            ui.timeNodes.push({ node: await add(grid, "span", text, "font-variant-numeric:tabular-nums;text-align:right"), text });
          }
          for (const t of turns) {
            await add(grid, "div", hudTurnLabel(t), "grid-column:1/-1;font-weight:600;color:" + pal.mute);
            for (const [mark, title, detail] of hudLines(t)) {
              ui.timeNodes.push({ node: await add(grid, "div", title), text: title });
              await add(grid, "span", mark, "text-align:right;color:" + pal.acc);
              if (detail && mark !== "fail") await add(grid, "div", detail, "grid-column:1/-1;color:" + pal.mute);
            }
          }
          for (const f of failures.filter((f) => f.state === "waiting" || f.state === "running")) await add(grid, "div", hudTurnLabel(f) + (f.state === "running" ? " 다시 시도 중" : " 다시 시도 요청함"), "grid-column:1/-1;color:" + pal.ink2);
          const notices = (v && v.notices) || [];
          for (const n of ui.noticesMore ? notices : notices.slice(0, 2)) {
            const label = n.turn === 0 ? "0턴" : n.display_turn === 0 ? "삭제된 턴" : hudTurnLabel(n);
            await add(panel, "div", label + ", " + (HUD_NOTICE[n.kind] || n.kind), "color:" + pal.mute + ";font-size:12px");
          }
          if (notices.length > 2) await button(panel, ui.noticesMore ? "알림 접기" : "이전 알림 " + (notices.length - 2) + "건 더 보기", async () => { ui.noticesMore = !ui.noticesMore; await render(); }, QUIET());
        }
        const foot = await add(panel, "div", null, "display:flex;align-items:center;gap:8px;justify-content:space-between");
        if (state.kind === "failure") await button(foot, ui.raw ? "오류 내용 접기" : "오류 내용 보기", async () => { ui.raw = !ui.raw; await render(); }, QUIET());
        if (state.kind !== "legacy") await button(foot, ui.steps ? "처리 과정 접기" : "처리 과정 보기", async () => { ui.steps = !ui.steps; await render(); }, QUIET());
        if (state.kind === "cache") await button(foot, "자세한 기록", () => go("record"), QUIET() + ";white-space:nowrap");
        await button(foot, "숨기기", async () => { ui.dismissed = true; await render(); }, QUIET());
      }
      // A drag starts only on the pill or card heading, never on action buttons.
      await on(grip, "pointerdown", (e) => { ui.dragged = false; ui.drag = { x: e.clientX, y: e.clientY, from: ui.pos || { dx: 0, dy: 0 }, at: null }; });
      await on(body, "pointermove", async (e) => {
        const d = ui.drag;
        if (!d || (!d.at && Math.abs(e.clientX - d.x) + Math.abs(e.clientY - d.y) < 6)) return;
        d.at = { dx: d.from.dx + e.clientX - d.x, dy: d.from.dy + e.clientY - d.y };
        await wrap.setStyleAttribute(wrapStyle(d.at));
      });
      const drop = async () => {
        const d = ui.drag;
        ui.drag = null;
        if (!d || !d.at) return;
        ui.pos = d.at; ui.dragged = true;
        await keepPos();
        ui.shown = null; await render();
      };
      await on(body, "pointerup", drop);
      await on(body, "pointercancel", drop);
      if (ui.stopped || unloaded || settingsShown) { await remove(); return; }
      await body.appendChild(wrap);
      ui.body = body;
      ui.shown = shown;
    };
    const render = () => { ui.serial = ui.serial.then(draw).catch((e) => { recordPluginError(e); console.warn("[AC2] HUD draw", e); }); return ui.serial; };
    runtimeHUD = async (chat, r, legacy, staleHudSettings) => {
      if (ui.stopped || unloaded || chat !== ui.chat) return;
      ui.legacy = legacy || null;
      if (legacy) ui.readFail = null;
      else if (r.ok) {
        // settings saved while this view was on its way are newer than its own
        ui.view = staleHudSettings && hudSaved && r.json.hud ? { ...r.json.hud, settings: { ...r.json.hud.settings, ...hudSaved } } : r.json.hud;
        ui.chip = r.json.status?.chip;
        ui.timing = r.json.delivery_timing;
        ui.readFail = null;
      } else {
        const was = ui.readFail;
        if (!was || was.chat !== chat || was.kind !== r.kind || was.status !== r.status) ui.readFail = { chat, kind: r.kind, status: r.status, at: new Date().toISOString() };
      }
      await render();
    };
    // PocketRisu keeps only its last 20 requests, this plugin's own among
    // them: while the main answer is on its way the status is asked less
    // often. A closed HUD is still asked for: its chip shows the same state
    runtimeDelay = () => {
      const last = ui.view;
      if (ui.stopped || !settingsShown && ui.denied) return null;
      return last && last.settings && last.settings.enabled && (last.active || flushing) ? (cacheMon.host === "PocketRisu" && Date.now() < cacheMon.quietUntil ? 8000 : 2000) : null;
    };
    const poll = safe(async () => {
      if (ui.stopped || unloaded || !ui.chat) return;
      if (chipTimer) { clearTimeout(chipTimer); chipTimer = null; }
      await pollChip();
    });
    // Only the open chat can take ownership of the HUD. Late hooks still
    // record their own chat's observations and cache estimate.
    hudSee = safe(async (id, fromOutput = false) => {
      if (id === null || id === undefined || id === "") return;
      const chat = String(id);
      const lookupSeq = ++ui.lookupSeq;
      // A background lookup leaves the last successful claim intact. The
      // newest lookup's observed open chat also outranks an older lookup that
      // resolves late with a chat the user has already left.
      const cur = await currentChatId();
      if (ui.stopped || unloaded) return;
      if (cur && lookupSeq >= ui.seenSeq) { ui.seenSeq = lookupSeq; ui.seenChat = String(cur); }
      if (cur !== chat || lookupSeq < ui.claimSeq || (lookupSeq < ui.seenSeq && ui.seenChat && ui.seenChat !== chat)) return;
      ui.claimSeq = lookupSeq;
      const epoch = ++ui.epoch;
      const switched = ui.chat !== chat;
      ui.chat = runtimeChat = chat;
      if (switched) {
        ui.chatGen++;
        ui.view = null; ui.readFail = null; ui.timing = null; ui.chip = null; ui.noticesMore = false; ui.raw = false; ui.muteError = "";
        if (cacheMon.listeners.size) cacheMonChanged();
        await render();
      }
      if (epoch !== ui.epoch) return;
      if (!fromOutput || switched) await poll();
    });
    // the settings' light/dark switch redraws the HUD in the new theme
    hudThemeSync = safe(async () => { ui.themeLoaded = true; await render(); });
    hudPlaceReset = async () => { ui.pos = null; await keepPos(); ui.shown = null; await render(); };
    (async () => {
      try { const p = store && await store.getItem(POS_KEY); if (p && Number.isFinite(p.dx) && Number.isFinite(p.dy)) { ui.pos = p; ui.shown = null; await render(); } } catch (e) { recordPluginError(e); }
    })();
    hudSettingsVisible = safe(async () => { await render(); });
    hudSettingsChanged = safe(async () => { ui.open = null; ui.denied = false; ui.dismissed = false; ui.shown = null; await poll(); });
    // a memory request that did not reach the backend is shown until one does
    // aux: the request was not the main model's (translation and the like);
    // the backend gives those no memory, but it cannot say so when it was not
    // reached, so the host's own request type tells it
    hudLink = safe(async (id, res, aux) => {
      if (id === null || id === undefined || id === "") return;
      // an auxiliary request the backend passed over says nothing of the
      // memory request; each chat keeps its own
      if (res && res.ok && res.json && res.json.skipped) return;
      const chat = String(id);
      if (res && res.ok) delete ui.links[chat];
      else if (!ui.links[chat] || !aux) { ui.links[chat] = { chat, aux, kind: res && res.kind, status: res && res.status, at: new Date().toISOString() }; }
      await render();
    });
    // a new cache guard for this chat, or the monitor's numbers changed
    hudCache = safe(async (id) => {
      if (id !== undefined && id !== null && id !== "" && String(id) !== ui.chat) return;
      await render();
    });
    cleanups.push(async () => {
      ui.stopped = true; ui.epoch++; cancel(); runtimeHUD = null; runtimeDelay = () => null;
      hudSee = () => {}; hudSettingsChanged = () => {}; hudLink = () => {}; hudPlaceReset = async () => {}; hudCache = () => {}; hudSettingsVisible = () => {};
      await ui.serial; await remove();
    });
  }

