  // Status (9-3): every state and count is the backend's /status view; the
  // texts below only name its codes.
  const CHIP_TEXT = {
    done: "기억 정리 완료", generating: "기억 만드는 중", retrying: "실패한 기억 다시 시도 대기 중",
    embedding_failed: "임베딩 실패, 최근 순서로만 고르는 중", given_up: "다시 시도를 다 쓴 턴이 있어요, 채팅 → 지난 대화로 기억 만들기에서 다시 만들어요",
    no_critic: "평론가가 설정되지 않았어요", offline: "백엔드에 연결할 수 없어요", legacy: "백엔드 업데이트 필요",
  };
  const CHIP_COLOR = { legacy: "#C9822B", done: "#249674", generating: "#4B6ED1", retrying: "#C9822B", embedding_failed: "#B4233C", given_up: "#B4233C", no_critic: "#7A859B", offline: "#7A859B" };
  const ACTIVITY_TEXT = {
    injected: "기억을 넣음", made: "기억을 만듦", failed: "기억 만들기 실패", given_up: "다시 시도를 다 씀",
    index_failed: "기억 임베딩 실패", query_failed: "입력 임베딩 실패", rearmed: "평론가가 바뀌어 다시 시도하는 턴",
    memory_edited: "기억을 고침", memory_deleted: "기억을 지움", memory_held: "기억 고정/억제를 바꿈",
  };
  const VECTOR_TEXT = { off: "꺼짐 (키 없음)", ok: "정상", failing: "실패 중", unknown: "아직 호출 없음" };
  const WARNING_TEXT = { query_vector_off: "임베딩 꺼짐, 최근 순서", query_vector_failed: "임베딩 실패, 최근 순서", query_vector_ttl_skipped: "캐시 만료 임박, 임베딩 대기 시간 초과", recent_query_vector_failed: "직전 턴 질의 실패, 입력 유사도와 최근 순서", no_input_text: "입력 없음, 최근 순서", observe_timeout: "관찰 저장 시간 초과, 최근 순서" };
  const RECENT_QUERY_TEXT = { true: "사용", false: "사용 안 함" };
  // a memory request's steps as the backend measured them (1.1 A1); a step
  // under 0.1 s is left out, the order is the backend's
  const STAGE_TEXT = { observe: "관찰 반영", session: "채팅 읽기", embed: "입력 임베딩", body: "신체 상태", select: "기억 고르기", preprocess: "전처리", narrative: "출판사", other: "그 밖" };
  // how much of the request equals the previous one from the start (1.1 A2,
  // Go's comparison); none when there was nothing to compare
  function prefixText(p) {
    if (!p) return "비교 자료 없음(백엔드를 켠 뒤 첫 요청, 오래 쓰지 않은 채팅, 또는 이 기능 전 기록)";
    return "메시지 " + p.same + " / " + p.total + "개, " + p.same_chars + " / " + p.chars + "자 (직전 요청 " + p.prev_total + "개)";
  }
  function stageText(stages) {
    const parts = (stages || []).filter((s) => s.ms >= 100).map((s) => (STAGE_TEXT[s.name] || s.name) + " " + (s.ms / 1000).toFixed(1) + "초");
    return parts.length ? parts.join(", ") : null;
  }
  const SOURCE_TEXT = { saved: "설정 화면", flags: "실행 옵션", off: "꺼 둠", none: "없음" };
  function clock(at) {
    const d = new Date(at);
    return isNaN(d) ? "" : d.toLocaleTimeString();
  }
  // The chat now open on the host ("" when it cannot be read); the status is
  // asked for this chat.
  async function currentChatId() {
    return (await currentChat()).id;
  }
  // The chat the memories and worldline tabs show: the one chosen in the
  // chats tab, else the open chat. open is the open chat's id; isOpen
  // tells whether the chat shown is it.
  let viewChat = null; // { id, name } or null
  async function chatInView() {
    const open = await currentChat();
    const v = viewChat && viewChat.id ? viewChat : open;
    return { id: v.id, name: v.name || "", open: open.id, isOpen: !!v.id && v.id === open.id };
  }
  // chooses the chat the memories and worldline tabs show (null = the open chat)
  function showChat(chat) {
    viewChat = chat && chat.id ? { id: chat.id, name: chat.name || "" } : null;
  }
  // the open chat's id and the name the host shows for it
  // Coalesce callers in the same turn before starting the host lookup.
  // Once the lookup begins, a new caller must read afresh: even the same
  // slot may now hold a different chat, and an older RPC may be delayed.
  let currentChatRead = null;
  function currentChat() {
    if (!currentChatRead) currentChatRead = Promise.resolve().then(async () => {
      currentChatRead = null;
      try {
        let c = await coords();
        while (c.character_index !== undefined && c.chat_index !== undefined) {
          const chat = await api.getChatFromIndex(c.character_index, c.chat_index);
          const now = await coords();
          if (c.character_index === now.character_index && c.chat_index === now.chat_index) {
            return chat && chat.id != null ? { id: String(chat.id), name: String(chat.name || "") } : { id: "", name: "" };
          }
          c = now;
        }
      } catch (_) {}
      return { id: "", name: "" };
    });
    return currentChatRead;
  }
  function statusPath(chatId) {
    return "/v2/runtime" + (chatId ? "?chat_id=" + encodeURIComponent(chatId) : "");
  }
  function line(label, value) {
    return el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, label), el("span", {}, String(value)));
  }

  // Optional management projections load only when their existing section is opened.
  function viewDetails(title, path, render) {
    const note = msgBox(), content = el("div", { class: "ac2-field" });
    const box = el("details", { class: "ac2-box" }, el("summary", { class: "ac2-label" }, title), content, note.node);
    let reading = false;
    box.addEventListener("toggle", async () => {
      if (!box.open || reading) return;
      reading = true;
      try {
        const r = await bridge(path, { method: "GET" });
        if (!r.ok) return note.show(errText(r), false);
        note.clear();
        content.replaceChildren(...render(r.json));
      } finally { reading = false; }
    });
    return box;
  }
  const UPDATE_PATHS = { status: "/v2/recovery", check: "/v2/recovery/check", apply: "/v2/recovery/apply" };
  // the same three on a 1.x backend
  const LEGACY_UPDATE_PATHS = { status: "/update/status", check: "/update/check", apply: "/update/apply" };
  const LEGACY_BACKUP_TEXT = "2.x는 DB를 한 번 변환하고, 성공하면 자동 백업이 지워져요. 1.x로 돌아갈 방법은 직접 만든 복사본뿐이에요.";
  // a file size as a person reads it (decimal units, as a disk is sold)
  function formatBytes(n) {
    if (typeof n !== "number" || !Number.isFinite(n) || n < 0) return "크기 미확인";
    if (n < 1000) return n + " B";
    if (n < 999500) return Math.round(n / 1000) + " KB";
    if (n < 999950000) return (n / 1000000).toFixed(1) + " MB";
    return (n / 1000000000).toFixed(1) + " GB";
  }
  // Go's owner code of a leftover update file (packageupdate.InspectArtifacts)
  function artifactOwnerText(artifact) {
    const owner = artifact.owner || "", at = owner.indexOf(":");
    const kind = at < 0 ? owner : owner.slice(0, at), rest = at < 0 ? "" : owner.slice(at + 1);
    const text = owner === "abandoned:archive" ? "이전 업데이트 압축 파일"
      : owner === "abandoned:backups" ? "이전 업데이트 때 만든 백업"
      : owner === "abandoned:extracted" ? "압축을 푼 임시 파일"
      : owner === "download_cache" ? "내려받기 임시 파일"
      : kind === "abandoned" && rest ? "이전 버전(" + rest + ") 임시 파일"
      : kind === "journal" && rest ? "적용 기록(" + rest + ")"
      : kind === "pending" && rest ? "적용 대기(" + rest + ")"
      : kind === "version" && rest ? "이전 프로그램(" + rest + ")"
      : kind === "current" && rest ? "현재 프로그램(" + rest + ")"
      : owner || "임시 파일";
    return text + (artifact.active ? " (사용 중)" : "");
  }
  // o.legacy: the 1.x backend already found (probeLegacyBackend); o.inCard:
  // drawn in the home's upgrade card, which tells the backup itself
  async function updateTab(body, o) {
    let legacy = (o && o.legacy) || null;
    const box = el("section", { class: "ac2-box" });
    const actions = el("div", { class: "ac2-acts" });
    const note = msgBox();
    const states = { idle: "대기", ok: "확인 완료", accepted: "재시작 요청됨", pending_next_start: "다음 시작에 적용",
      applying: "적용 중", applied_pending_health: "재시작 확인 중", committed: "업데이트 완료", rolled_back: "이전 프로그램으로 복원됨" };
    let recovery = null;
    // the version "지금 업데이트" was offered for: apply asks for that one, so
    // a release published since the check is not installed unseen
    let checkedTarget = "";
    const keepTarget = (v) => { checkedTarget = v.update_available && v.apply_supported ? String(v.latest_version || v.target_version || "").trim() : ""; };
    // a 1.x backend's answer (GET /update/status, /update/check, POST
    // /update/apply). noUpdater: it is older than the in-app updater.
    const drawLegacy = (v, noUpdater) => {
      keepTarget(v);
      // what the update that installed this 1.x left behind is not this one's state
      const past = ["committed", "rolled_back"].includes(v.status) && /^[01]\./.test(v.target_version || "");
      const started = !past && ["accepted", "pending_next_start", "applying", "applied_pending_health", "committed"].includes(v.status);
      const ready = !!(v.update_available && v.apply_supported);
      const configured = !noUpdater && v.status !== "not_configured";
      const byHand = !started && !ready && (!configured || !!v.latest_version || v.apply_supported === false);
      box.replaceChildren(...nodes(el("h2", { class: "ac2-h2" }, "프로그램 업데이트"),
        v.status && configured ? line("상태", past ? states.idle : states[v.status] || v.status) : null,
        line("현재 버전", legacy.version),
        v.latest_version ? line("새 버전", v.latest_version) : null,
        v.target_version && !past ? line("적용 대상", v.target_version) : null,
        v.message ? el("div", { class: "ac2-help" }, v.message) : null,
        !ready && v.compatibility_reason ? line("바로 올릴 수 없는 이유", v.compatibility_reason) : null,
        started ? el("div", { class: "ac2-warn" }, "업데이트가 끝나면 백엔드를 한 번 끄고 시작 파일로 다시 켜 주세요. 이때 DB가 변환돼요. 기존 기억과 설정은 그대로 남아요.")
          : o && o.inCard ? null : el("div", { class: "ac2-warn" }, "먼저 data 폴더를 다른 곳에 복사해 두세요. " + LEGACY_BACKUP_TEXT + " 업데이트가 끝나면 백엔드를 한 번 끄고 시작 파일로 다시 켜 주세요."),
        byHand ? el("div", { class: "ac2-help" }, (noUpdater ? "이 버전(" + legacy.version + ")은 앱 안 업데이트를 지원하지 않아요. " : "여기서 바로 올릴 수 없으면 직접 올릴 수 있어요. ")
          + "백엔드를 끄고 data 폴더를 다른 곳에 복사해 둔 뒤, " + PLUGIN_VERSION + " ZIP을 받아 새 폴더에 풀어 주세요. 기존 기억을 옮기는 순서는 ZIP과 함께 받는 사용 안내에 있어요.") : null));
      actions.replaceChildren(...nodes(configured && !started ? sbtn("업데이트 확인", () => run("check")) : null,
        sbtn("상태 새로고침", () => run("status")),
        configured && !started && ready ? sbtn("지금 업데이트", () => run("apply"), "ac2-primary") : null));
    };
    // what earlier updates left on the disk (Go's list); stays open over a
    // redraw once opened
    let artifactFold = null;
    const cleanArtifact = (artifact) => bridge("/v2/recovery/cleanup", { method: "POST", body: JSON.stringify({ path: artifact.path }) });
    const artifactPanel = (artifacts, open) => {
      const bytes = (list) => formatBytes(list.reduce((sum, a) => sum + (Number(a.bytes) || 0), 0));
      // a backup (it can hold a copy of the DB) and an earlier program are no
      // temporary files: each is removed by its own press only
      const kept = (a) => /^(?:\.updates\/backups|versions)\//.test(a.path || "");
      const cleanable = artifacts.filter((a) => !a.active && !kept(a));
      const fold = el("details", { class: "ac2-fold" }, el("summary", {}, "예전 업데이트 임시 파일 " + artifacts.length + "개 (" + bytes(artifacts) + ")"),
        el("div", { class: "ac2-help" }, "예전 업데이트 때 내려받은 설치 ZIP 임시 파일이에요. 대화, 기억, 설정이 저장된 data 폴더와는 별개라서 정리해도 안전해요. 사용 중이거나 되돌리기에 필요한 파일은 지워지지 않아요."));
      if (artifacts.some((a) => !a.active && kept(a))) fold.append(el("div", { class: "ac2-help" }, "백업과 이전 프로그램 폴더는 임시 파일이 아니라서 한꺼번에 정리하지 않아요. 더 필요 없을 때만 하나씩 지워 주세요."));
      if (cleanable.length >= 2) {
        const bulkSlot = el("div");
        fold.append(sbtn("임시 파일 모두 정리", () => askHere(bulkSlot, "정리 가능한 임시 파일 " + cleanable.length + "개(" + bytes(cleanable) + ")를 한꺼번에 지울까요? 기억과 설정은 유지돼요.", "모두 정리", async () => {
          let r;
          for (const artifact of cleanable) {
            r = await cleanArtifact(artifact);
            if (!r.ok) break;
          }
          await run("status"); // the ones removed before a failure are gone too
          return r;
        })), bulkSlot);
      }
      for (const artifact of artifacts) {
        const slot = el("div");
        fold.append(line(artifact.path, artifactOwnerText(artifact) + ", " + formatBytes(artifact.bytes)), slot);
        if (!artifact.active) fold.append(sbtn("파일 정리", () => askHere(slot, kept(artifact)
          ? artifact.path + " 폴더를 지울까요? 지우면 이 폴더로는 되돌릴 수 없어요. 지금 쓰는 기억과 설정은 유지돼요."
          : artifact.path + " 파일을 지울까요? 기억과 설정은 유지돼요.", "정리", async () => {
          const r = await cleanArtifact(artifact);
          if (r.ok) await run("status");
          return r;
        }), kept(artifact) ? "ac2-danger" : ""));
      }
      fold.open = open;
      return fold;
    };
    const draw = (v) => {
      if (legacy) return drawLegacy(v);
      keepTarget(v);
      box.replaceChildren(el("h2", { class: "ac2-h2" }, "프로그램 업데이트"));
      actions.replaceChildren();
      const configured = v.status !== "not_configured";
      if (!configured) {
        box.append(el("div", { class: "ac2-help" }, v.message || "업데이트 위치가 설정되지 않았어요."));
      } else {
        if (v.status) box.append(line("상태", states[v.status] || v.status));
        if (v.current_version) box.append(line("현재 버전", v.current_version));
        if (v.latest_version) box.append(line("새 버전", v.latest_version));
        if (v.target_version) box.append(line("적용 대상", v.target_version));
        if (v.message) box.append(el("div", { class: "ac2-help" }, v.message));
      }
      if (recovery?.installed_version || recovery?.installed_version_reason) box.append(line("설치 버전", recovery.installed_version || (recovery.installed_version_reason === "manifest_unavailable" ? "설치 정보 없음" : recovery.installed_version_reason)));
      if (recovery?.running_version) box.append(line("실행 중인 버전", recovery.running_version));
      if (recovery?.installed_version && recovery?.running_version && recovery.installed_version !== recovery.running_version) box.append(el("div", { class: "ac2-warn" }, "설치된 버전과 실행 중인 버전이 달라요. 백엔드를 다시 시작하면 설치된 버전으로 실행돼요."));
      if (recovery?.database_version) box.append(line("DB 버전", recovery.database_version + (recovery.database_compatible === false ? " (지원하지 않음)" : recovery.database_compatible ? " (호환)" : "")));
      const missing = !v.selected_asset && (v.compatibility_reason || recovery?.missing_asset_reason);
      if (missing) box.append(line("받을 파일이 없는 이유", missing));
      if (recovery?.rollback_eligible != null) box.append(line("롤백 가능", recovery.rollback_eligible ? "예" : "아니요"));
      if (!configured) return;
      if (v.artifacts && v.artifacts.length) {
        artifactFold = artifactPanel(v.artifacts, !!(artifactFold && artifactFold.open));
        box.append(artifactFold);
      }
      actions.append(sbtn("업데이트 확인", () => run("check")), sbtn("상태 새로고침", () => run("status")));
      if (v.update_available && v.apply_supported) actions.append(sbtn("지금 업데이트", () => run("apply"), "ac2-primary"));
      box.append(el("div", { class: "ac2-help" }, "백엔드 프로그램을 바꾸고 다시 시작해요. RisuAI 플러그인은 새 파일을 다시 가져와 주세요."));
    };
    // kind: status, check or apply; asked: /version was just read for this
    // press, so a 404 is not looked into again
    const run = async (kind, asked) => {
      for (const b of actions.children) b.disabled = true;
      note.show(kind === "apply" ? "업데이트를 내려받고 확인하고 있어요." : "확인 중이에요.", true);
      // The Go request owns release lookup, download, verification and staging.
      // Like AC1, these two operations wait for its result without the short
      // observation timeout. A manual status refresh reads the restart result.
      // target: the backend a v2 apply is for; its fallback below goes to the same one
      const target = !legacy && kind === "apply" ? await conn() : undefined;
      const applyBody = JSON.stringify(checkedTarget ? { target_version: checkedTarget } : {});
      let res = await bridge((legacy ? LEGACY_UPDATE_PATHS : UPDATE_PATHS)[kind], kind === "apply" ? { method: "POST", body: applyBody, timeoutMs: 0 }
        : { method: "GET", ...(kind === "check" ? { timeoutMs: 0 } : {}) }, target);
      // 2.0.0 and 2.0.1 refuse every apply on the v2 route before starting it;
      // their /update/apply works. Only this refusal is sent there, once, and
      // not at all when the connection was changed while the first one ran.
      if (target && !res.ok && res.status === 500
        && (res.code === "update_ack_flush_unsupported" || (res.json && res.json.code === "update_ack_flush_unsupported"))) {
        const now = await conn();
        if (now.url !== target.url || now.token !== target.token) {
          for (const b of actions.children) b.disabled = false;
          return note.show("연결 설정이 바뀌어 업데이트를 중단했어요. 상태를 새로고침한 뒤 다시 시도해 주세요.", false);
        }
        res = await bridge(LEGACY_UPDATE_PATHS.apply, { method: "POST", body: applyBody, timeoutMs: 0 }, target);
      }
      // a route this backend does not have (a 404 with a code is the route's own
      // answer): the other version's backend, or a 1.x without the updater
      if (!res.ok && res.status === 404 && !res.code) {
        const found = asked ? legacy : await probeLegacyBackend(res, true);
        if (found && !legacy) { legacy = found; return run("status", true); }
        if (found) { legacy = found; drawLegacy({}, true); return note.clear(); }
        // /version answered and it is no 1.x any more: updated meanwhile
        if (legacy && legacySeen) { legacy = null; refreshChip(); return run("status", true); }
      }
      // started without its database, a 1.x answers the /v2 routes 503 as a 2.x
      // does: /version tells which; a 2.x keeps its own error below
      if (!legacy && !asked && isNoDatabase(res)) {
        const found = await probeLegacyBackend(res, true);
        if (found) { legacy = found; return run("status", true); }
      }
      for (const b of actions.children) b.disabled = false;
      // told in the plugin's words, not the backend's English message
      if (!res.ok && (res.code || (res.json && res.json.code)) === "update_target_changed") return note.show(ERR_TEXT.update_target_changed, false);
      if (!res.ok) return note.show((res.json && res.json.message) || errText(res), false);
      if (!legacy) {
        if (kind === "status") recovery = res.json;
        else if (kind === "check" && recovery) recovery = { ...recovery, missing_asset_reason: null };
      }
      let view = (kind === "status" && !legacy ? res.json.update : res.json) || {};
      // the release check does not list the files: the last status' list stays
      if (!legacy && kind === "check" && view.artifacts == null && recovery && recovery.update && Array.isArray(recovery.update.artifacts)) view = { ...view, artifacts: recovery.update.artifacts };
      draw(view);
      note.clear();
    };
    draw({});
    body.append(box, actions, note.node);
    await run("status", !!legacy);
  }

  // Go masks credential values in the combined report; everything else goes as
  // it is. Offline the plugin's own errors go as recorded. Offline the backend
  // cannot mask, so credential values are masked here the way Go does (keys,
  // tokens, passwords, DSN and URL credentials, the saved connection token);
  // everything else stays.
  function maskCredentials(text, token) {
    let t = String(text);
    if (token) for (const v of new Set([token, encodeURIComponent(token), encodeURI(token)])) t = t.split(v).join("[가림]");
    // a DSN: the password alone when it has no space or "@", else the whole
    // connection part (as Go)
    t = t.replace(/([^\s"':@]+):[^\s@]+@((?:tcp|unix)\([^)]*\))/g, "$1:[가림]@$2")
      .replace(/[^\s"':@/]+:(?!\s|\[가림\]@)(?:(?!\[가림\])[^\r\n@/])*@(?:tcp|unix)\([^)]*\)/g, "[접속 정보 가림]")
      .replace(/(IDENTIFIED\s+BY\s+['"])[^'"]*/gi, "$1[가림]");
    return t.replace(/(bearer\s+)[^\s"',;]+/gi, "$1[가림]")
      .replace(/((?:api[_ -]?key|access[_ -]?token|authorization|[a-z_]*password|passwd|secret|token)["']?\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s"',;&}]+)/gi, "$1[가림]")
      .replace(/(https?:\/\/)[^/\s:@]+:[^/\s@]+@/gi, "$1[접속 정보 가림]@")
      .replace(/(^|[^A-Za-z0-9])(?:ac2-(?:[a-z2-7]{6}-){3}[a-z2-7]{6}|sk-[A-Za-z0-9_-]{8,}|AIza[A-Za-z0-9_-]{20,})/g, "$1[접속 정보 가림]");
  }
  async function collectDiagnosticReport() {
    const c = await conn();
    let hostname = "";
    try { hostname = new URL(c.url).hostname; } catch (_) {}
    const plugin = { version: PLUGIN_VERSION, connection_hostname: maskCredentials(hostname, c.token), recent_errors: pluginErrors.slice(-40) };
    if (runtime && typeof runtime.platform === "string") plugin.host_type = runtime.platform;
    // getRuntimeInfo exposes the API version, not the host application's version.
    const res = await bridge("/diagnostics/report", { method: "POST", body: JSON.stringify({ plugin }) });
    if (res.ok) return res.json;
    const kind = ["connect_failed", "body_read_failed", "decode_failed", "http_error", "timeout"].includes(res.kind) ? res.kind : "report_unavailable";
    const code = typeof res.code === "string" && Object.prototype.hasOwnProperty.call(ERR_TEXT, res.code) ? res.code : "";
    const mask = (x) => maskCredentials(x, c.token);
    return { contract_version: "ac2.diagnostics.v1", generated_at: new Date().toISOString(), backend_report_available: false,
      plugin: { ...plugin, recent_errors: plugin.recent_errors.map((e) => ({ ...e, message: mask(e.message) })) },
      backend_report_error: mask([res.kind || kind, Number.isFinite(res.status) ? res.status : "", typeof res.code === "string" ? res.code : code, res.detail || (res.json && res.json.message) || ""].filter(Boolean).join(", ")) };
  }
  function diagnosticsBox() {
    const note = msgBox();
    const save = el("button", { class: "ac2-btn", on: { click: async () => {
      save.disabled = true;
      let url;
      try {
        const report = await collectDiagnosticReport();
        url = URL.createObjectURL(new Blob([JSON.stringify(report, null, 2)], { type: "application/json" }));
        const link = el("a", { href: url, download: "AC2-diagnostics-" + new Date().toISOString().replace(/[:.]/g, "-") + ".json" });
        document.body.append(link); link.click(); link.remove();
        note.show(report.backend_report_available === false ? "연결 실패 정보와 플러그인 정보를 저장했어요." : "진단 보고서를 저장했어요.", true);
      } catch (e) {
        recordPluginError(e);
        note.show("파일을 저장하지 못했어요. 다시 시도해 주세요.", false);
      } finally {
        if (url) URL.revokeObjectURL(url);
        save.disabled = false;
      }
    } } }, "진단 보고서 저장");
    return el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "진단 보고서"), el("div", { class: "ac2-row" }, save),
      el("div", { class: "ac2-help" }, "오류 원문과 로그가 그대로 들어 있어요(대화/기억 내용이 섞일 수 있어요). API 키와 접속 토큰 값만 가려요. 다른 사람에게 보내기 전에 한 번 확인해 주세요."), note.node);
  }

  // UI v2.2 dashboard cards, all read from the one /v2/runtime answer: Go's
  // five delivery stages and what is left over, the processes' memory against
  // the 1,024 MiB product target, the cache monitor, and turns waiting or failed.
  const TIMING_TEXT = { observation: "관찰", retrieval: "고르기", preprocessing: "전처리", narrative: "서사 가이드", delivery: "주입" };
  // the floating HUD's five-column strip has about 50px per cell, so it uses
  // short labels and shows long times in seconds
  const HUD_TIMING_TEXT = { observation: "관찰", retrieval: "고르기", preprocessing: "전처리", narrative: "서사", delivery: "주입" };
  const hudStageTime = (ms) => { if (typeof ms !== "number" || !Number.isFinite(ms) || ms < 0) return "-"; const n = Math.round(ms); return n >= 10000 ? (n / 1000).toFixed(1) + "s" : n + "ms"; };
  const RAM_TARGET_BYTES = 1073741824; // 1,024 MiB
  const USAGE_STATUS_TEXT = { off: "꺼짐", unavailable: "이 요청의 기록 없음", unreported: "응답에 사용량 없음 (0과 다름)", unattributed: "측정됨 (어느 요청인지 확인 못 함)", attributed: "측정됨 (직전 응답)" };
  function dashboardWaiting(hud) {
    return (hud?.turns || []).filter((x) => x && (x.stages || []).some((s) => s && s.key === "generation" && (s.state === "waiting" || s.state === "running"))).length;
  }
  // one /v2/runtime answer with every part the dashboard reads in place: a
  // part Go leaves out or sends as null is empty here, and an empty row is
  // dropped, so no card has to check for it
  function runtimeView(reply) {
    if (!reply || !reply.ok) return reply;
    const list = (x) => (Array.isArray(x) ? x.filter((y) => y !== null && y !== undefined) : []);
    const j = reply.json || {}, v = j.status || {}, g = v.generation || {}, hud = j.hud || {}, inj = v.injection;
    return { ...reply, json: { ...j,
      status: { ...v, generation: { ...g, critic: g.critic || {}, chat: g.chat || {} }, embedding: v.embedding || {}, activity: list(v.activity),
        injection: inj ? { ...inj, stages: list(inj.stages), items: inj.items ?? 0, chars: inj.chars ?? 0, chars_max: inj.chars_max ?? 0, secret_chars: inj.secret_chars ?? 0, secret_max: inj.secret_max ?? 0 } : null },
      hud: { ...hud, turns: list(hud.turns), failures: list(hud.failures) },
      memory: j.memory ? { ...j.memory, processes: list(j.memory.processes) } : null,
      delivery_timing: j.delivery_timing ? { ...j.delivery_timing, stages: list(j.delivery_timing.stages) } : null } };
  }
  // UI v2.2 dashboard. Each step's time is read from Go: its delivery timing
  // stages, and the input embedding from the injection's own stages. 고르기
  // shows its time without the embedding (that has its own step), so the
  // steps drawn add up to Go's total. 서사 가이드 is a step of its own, shown
  // only when it ran; steps are chosen by key so showing it never moves the choice.
  const FLOW_STEPS = [["관찰", "eye", "observation"], ["임베딩", "embed", "embed"], ["고르기", "filter", "retrieval"], ["전처리", "models", "preprocessing"], ["서사 가이드", "file", "narrative"], ["주입", "turn", "delivery"]];
  // the step the user picked, kept across polls and redraws; null until then,
  // while the slowest step that ran is shown
  let dashStage = null;
  const flowSlowest = (j) => {
    let key = "delivery", most = 0;
    for (const [, , k] of FLOW_STEPS) {
      if ((k === "narrative" && !flowNarrativeActive(j)) || (k === "preprocessing" && flowPreprocessOff(j))) continue;
      const ms = flowMs(j, k);
      if (ms > most) { most = ms; key = k; }
    }
    return key;
  };
  const dashOpen = {};
  function flowMs(j, key) {
    const raw = (j.status && j.status.injection && j.status.injection.stages) || [];
    const rawMs = (name) => { const s = raw.find((x) => x && x.name === name); return s && typeof s.ms === "number" ? s.ms : null; };
    const timed = (k) => { const s = ((j.delivery_timing && j.delivery_timing.stages) || []).find((x) => x && x.key === k); return s && s.elapsed_ms != null ? s.elapsed_ms : null; };
    if (key === "embed") return rawMs("embed");
    if (key === "retrieval") {
      const body = rawMs("body"), select = rawMs("select");
      if (body != null || select != null) return (body || 0) + (select || 0);
      const r = timed("retrieval"), e = rawMs("embed");
      return typeof r === "number" && typeof e === "number" ? Math.max(0, r - e) : r;
    }
    return timed(key);
  }
  // shown only from Go's narrative record: Go times the settings read even
  // when narrative support is off, so a time alone never makes the step
  function flowNarrativeActive(j) {
    const n = j.status && j.status.injection && j.status.injection.narrative;
    return Boolean(n && (n.level || n.input || n.guide || n.input_result || n.ai_calls > 0));
  }
  // preprocessing is off when Go's record has no preprocess run: Go still
  // times its settings read then, so a time alone never means it ran
  function flowPreprocessOff(j) { return Boolean(j && j.status && j.status.injection && !j.status.injection.preprocess); }
  function flowNarrativeLabel(j) {
    const n = j.status && j.status.injection && j.status.injection.narrative;
    const hasGuide = Boolean(n && (n.level || n.guide));
    const hasInput = Boolean(n && (n.input || n.input_result));
    if (hasGuide && hasInput) return "서사 지원";
    if (hasInput) return "입력 개선";
    return "서사 가이드";
  }
  // what the guide and the input improvement did, in narrLine's words
  // (NARR_TEXT, GUIDE_TEXT); a success is said only when Go recorded it
  // two calls that both ran have a time each; one call's time is the step's own
  function flowNarrativeBoth(n) { return Boolean(n && (n.level || n.guide) && (n.input || n.input_result) && n.guide_ms > 0 && n.input_ms > 0); }
  function flowNarrativeText(n) {
    const hasGuide = Boolean(n && (n.level || n.guide));
    const hasInput = Boolean(n && (n.input || n.input_result));
    if (!hasGuide && !hasInput) return "서사 지원을 실행하지 않았어요.";
    const both = flowNarrativeBoth(n);
    const gms = both ? " (" + hudStageTime(n.guide_ms) + ")" : "", ims = both ? " (" + hudStageTime(n.input_ms) + ")" : "";
    const parts = [];
    if (hasGuide) {
      if (n.guide === "made") parts.push("서사 가이드(" + (GUIDE_TEXT[n.level] || n.level || "기본") + ") " + (n.kept || 0) + "개를 만들었어요" + gms);
      else if (n.guide === "nothing_kept") parts.push("서사 가이드에서 근거 있는 항목이 없어 넣지 않았어요" + gms);
      else if (n.guide === "nothing_to_guide") parts.push("서사 가이드를 만들 일반 기억이 없어 건너뛰었어요");
      else if (n.guide) parts.push("서사 가이드: " + (NARR_TEXT[n.guide] || n.guide) + gms);
      else parts.push("서사 가이드를 실행하지 않았어요");
    }
    if (hasInput) {
      if (n.input_result === "changed") parts.push((n.input === "blend" ? "입력에 기억을 녹였어요" : "입력을 다듬었어요") + ims);
      else if (n.input_result === "unchanged") parts.push("입력은 원문 그대로 유지했어요" + ims);
      else if (n.input_result) parts.push("입력 개선: " + (NARR_TEXT[n.input_result] || n.input_result) + ims);
      else parts.push("입력 개선을 실행하지 않았어요");
    }
    return parts.join(", ") + "." + (both ? " 두 호출은 동시에 실행됐어요." : "");
  }
  function flowSummary(j, key) {
    const v = j.status || {}, inj = v.injection, t = j.delivery_timing;
    if (!inj && !t) return "이 채팅에서 백엔드가 켜진 뒤 아직 기억을 넣은 요청이 없어요.";
    const ms = flowMs(j, key);
    const took = ms == null ? "" : " " + hudStageTime(ms) + " 걸렸어요.";
    if (key === "observation") return (inj ? clock(inj.at) + " 요청에서 " : "") + "채팅 원문 관찰을 반영했어요." + took;
    if (key === "embed") {
      const e = v.embedding || {};
      return "입력 임베딩 " + (VECTOR_TEXT[e.state] || e.state || "미확인") + (e.model ? ", " + e.model : "") + "." + took;
    }
    if (key === "retrieval") return inj ? "기억 " + (inj.items ?? 0) + "개를 골랐어요. 일반 " + (inj.chars ?? 0) + " / " + (inj.chars_max ?? 0) + "자, 비밀 " + (inj.secret_chars ?? 0) + " / " + (inj.secret_max ?? 0) + "자." + (inj.warning ? " " + (WARNING_TEXT[inj.warning] || inj.warning) + "." : "") + took : "고르기 기록이 없어요." + took;
    if (key === "preprocessing") {
      // Go's own record of the run (HUD_PREP, HUD_PREP_FALLBACK words)
      const p = inj && inj.preprocess;
      if (ms == null || flowPreprocessOff(j)) return "전처리 없이 Go가 고른 그대로 넣었어요.";
      if (p && p.ran === "go") return "전처리(" + (HUD_PREP[p.mode] || p.mode || "기본") + "): " + (HUD_PREP_FALLBACK[p.fallback] || p.fallback || "Go 기본으로 유지") + "." + took;
      if (p) return "Go가 고른 후보를 전처리(" + (HUD_PREP[p.ran] || p.ran) + ")했어요." + took;
      return "Go가 고른 후보를 전처리했어요." + took;
    }
    if (key === "narrative") return flowNarrativeText(inj && inj.narrative) + (flowNarrativeBoth(inj && inj.narrative) ? "" : took);
    // a hidden narrative step and a disabled preprocessing step still took
    // Go's settings read; it goes in the remainder so the tiles add up to the total
    const hiddenMs = (!flowNarrativeActive(j) ? (flowMs(j, "narrative") || 0) : 0) + (flowPreprocessOff(j) ? (flowMs(j, "preprocessing") || 0) : 0);
    const residual = (t && typeof t.residual_ms === "number" ? t.residual_ms : 0) + hiddenMs;
    return (inj ? "기억 " + (inj.items ?? 0) + "개를 요청에 넣었어요." : "요청에 넣었어요.") + took + (residual !== 0 ? " 나머지 " + residual + "ms (꺼진 단계 확인과 반올림 차이 포함)." : "");
  }
  // a folded section of the dashboard; open or shut stays across redraws
  function dashFold(key, title, ...kids) {
    const d = el("details", { class: "ac2-box ac2-fold" }, el("summary", {}, title), ...kids);
    if (dashOpen[key]) d.open = true;
    d.addEventListener("toggle", () => { dashOpen[key] = d.open; });
    return d;
  }
  function dashboardKpis(json, bind) {
    const v = json.status || {}, g = v.generation || {}, hud = json.hud || {};
    const kpi = (title, big, sub, chart, act) => el("section", { class: "ac2-kpi" }, el("div", {}, el("h3", {}, title), big, sub, act ? el("div", {}, act) : null), chart);
    const big = (text, tone, ...more) => el("div", { class: "ac2-big" + (tone ? " ac2-t-" + tone : "") }, text, ...more);
    // 1. connection, and the processes' RAM against the 1,024 MiB target (patched in place)
    const ramOf = (j) => j.memory && j.memory.combined_working_set_bytes;
    const k1 = kpi("연결 상태", big("정상", "ok"),
      bind(el("small", {}), (n, j) => { const b = ramOf(j); n.textContent = b == null ? "RAM 미측정" : "RAM " + Math.round(b / 1048576) + " MiB / 1,024 MiB"; }),
      bind(ringSvg(0, "ok"), (n, j) => { const b = ramOf(j); const p = b == null ? 0 : 100 * b / RAM_TARGET_BYTES; ringSet(n, p, p > 85 ? "warn" : "ok"); }));
    // 2. this chat's memory generation
    const c = v.chat ? g.chat || {} : null;
    const failures = (hud.failures || []).filter(Boolean), waiting = dashboardWaiting(hud);
    // Go's chip and the failed turns come first: 최신 is said only when none of them stands
    const toChats = () => screenGo && screenGo("chats");
    const [gBig, gTone, gSub, gLabel, gGo] = v.chip === "no_critic" ? ["평론가 필요", "warn", "기억을 만들 평론가 모델을 설정해 주세요", "설정하기", goModels]
      : v.chip === "embedding_failed" ? ["임베딩 실패", "bad", "최근 순서로만 기억을 고르는 중이에요", "확인하기", goModels]
      : c && c.given_up > 0 ? [c.given_up + "턴 실패", "warn", "채팅의 지난 대화로 기억 만들기에서 다시 만들어요", "다시 만들기", toChats]
      // the state Go tells holds also when this chat's own count is 0 or missing
      : v.chip === "given_up" ? ["확인 필요", "warn", "실패한 턴이 있는 채팅을 확인해 주세요", "채팅 보기", toChats]
      : !c ? ["채팅 없음", "mute", "열린 채팅을 읽지 못했어요"]
      : c.running || c.waiting ? ["만드는 중", "acc", "백엔드가 이 채팅의 기억을 만들고 있어요"]
      : c.retry_waiting ? ["다시 시도 대기", "warn", "실패한 턴을 곧 다시 만들어요"]
      : failures.length ? ["오류 " + failures.length + "건", "warn", "실패한 턴을 확인해 주세요", "채팅 보기", toChats]
      : ["최신", "ok", "실패한 턴 없음"];
    const k2 = kpi("기억 반영", big(gBig, gTone), el("small", {}, gSub + ", 이번 실행 " + (g.made || 0) + "턴 만듦"), ringSvg(c ? 100 : 0, gTone), gLabel ? sbtn(gLabel, () => gGo()) : null);
    // 3. the measured cache hit (the opt-in monitor; off by default)
    const L = cacheMon.latest, recent = cacheMon.recent || [];
    const k3 = !cacheMon.on ? kpi("실측 캐시 적중", big("꺼짐", "mute"), el("small", {}, "분량과 자리에서 켜요"), sparkSvg([], true))
      : L && L.measured ? kpi("실측 캐시 적중", big(cachePct(L.pct) + "%", L.pct >= 70 ? "ok" : L.pct >= 30 ? "warn" : "bad"), el("small", {}, "마지막 응답 실측, 막대는 최근 " + Math.min(12, recent.length) + "회"), sparkSvg(recent))
      : kpi("실측 캐시 적중", big("측정 전", "mute"), el("small", {}, cacheMonSummary().latest), sparkSvg(recent, !recent.length));
    // 4. turns waiting and failed
    const k4 = kpi("대기 및 오류", big((waiting + failures.length) + "건", "", el("i", { class: "ac2-sdot", "data-tone": failures.length ? "bad" : waiting ? "acc" : "ok", "aria-hidden": "true" })),
      el("small", { style: "display:flex;gap:12px" }, el("span", {}, "대기 " + waiting), el("span", {}, "오류 " + failures.length)), null);
    return el("div", { class: "ac2-kpis" }, k1, k2, k3, k4);
  }
  function dashboardFlow(json, bind) {
    let last = json;
    // the exact ms stays in the title of a time shown in seconds
    const showTime = (n, ms, words) => { n.textContent = words; if (ms == null) n.removeAttribute("title"); else n.setAttribute("title", ms + "ms"); };
    const total = bind(el("b", { class: "ac2-t-acc ac2-num" }), (n, j) => {
      const ms = j.delivery_timing ? j.delivery_timing.total_ms : null;
      showTime(n, ms, ms != null ? "총 " + hudStageTime(ms) : "대기 중");
    });
    const text = el("span", {});
    const steps = [];
    const mark = () => {
      const key = dashStage || flowSlowest(last);
      steps.forEach(([k, b]) => { b.classList.toggle("ac2-chosen", k === key); b.setAttribute("aria-pressed", String(k === key)); });
      text.textContent = flowSummary(last, key);
    };
    const choose = (key) => { dashStage = key; mark(); };
    // every step and arrow made once; a poll updates them in place
    const row = el("div", { class: "ac2-flow" });
    FLOW_STEPS.forEach(([name, icon, key], i) => {
      const value = el("b", { class: "ac2-num" });
      const bar = el("i");
      const label = el("span", {}, name);
      const arrow = i ? iconSvg("arrow") : null;
      const b = el("button", { type: "button", class: "ac2-step", "aria-pressed": "false", on: { click: () => choose(key) } },
        el("span", { class: "ac2-step-name" }, iconSvg(icon), label), value, el("div", { class: "ac2-meter", "aria-hidden": "true" }, bar));
      if (arrow) row.append(arrow);
      row.append(b);
      steps.push([key, b]);
      bind(b, (node, j) => {
        let shownName = name;
        if (key === "narrative") {
          const on = flowNarrativeActive(j);
          shownName = flowNarrativeLabel(j);
          label.textContent = shownName;
          node.hidden = !on;
          if (on) arrow.removeAttribute("hidden"); else arrow.setAttribute("hidden", "hidden");
          if (!on && dashStage === "narrative") dashStage = null; // a hidden step is never the chosen one: back to the slowest that ran
        }
        const ms = flowMs(j, key), t = j.delivery_timing, tot = t && t.total_ms;
        const none = !t && !(j.status && j.status.injection);
        // preprocessing off (Go's record has no run) shows 꺼짐 whatever its settings read took
        const off = ms == null || (key === "preprocessing" && flowPreprocessOff(j));
        showTime(value, none || off ? null : ms, none ? "-" : off ? (key === "preprocessing" ? "꺼짐" : "미측정") : hudStageTime(ms));
        node.classList.toggle("ac2-off", off);
        const pct = tot > 0 && !off ? Math.min(100, Math.round(100 * ms / tot)) : 0;
        bar.setAttribute("style", "width:" + pct + "%");
        node.setAttribute("title", shownName + (!none && off && key === "preprocessing" ? " 꺼짐" : !off && tot > 0 ? " " + pct + "%" : ""));
      });
    });
    bind(text, (node, j) => { last = j; mark(); }); // after the steps, so a hidden one is already left
    return el("section", { class: "ac2-card2" },
      el("div", { class: "ac2-cardhead" }, el("h2", {}, "이번 턴 처리 흐름"), total),
      row,
      el("div", { class: "ac2-summary" }, text));
  }
  const ACT_TILE = { injected: ["turn", "acc"], made: ["memories", "ok"], failed: ["pulse", "sec"], given_up: ["pulse", "sec"], index_failed: ["embed", "warn"], query_failed: ["embed", "warn"],
    rearmed: ["refresh", "warn"], memory_edited: ["memories", "acc"], memory_deleted: ["memories", "sec"], memory_held: ["lock", "acc"] };
  function dashboardActivity(list) {
    const row = (a) => {
      const [icon, tone] = ACT_TILE[a.kind] || ["pulse", ""];
      const meta = [a.turn ? a.turn + "턴" : "", a.kind === "rearmed" && a.detail ? a.detail + "개" : "", a.chat ? "채팅 " + a.chat.slice(0, 8) : "", a.detail && a.kind !== "rearmed" ? WARNING_TEXT[a.detail] || a.detail : ""].filter(Boolean).join(", ");
      return el("div", { class: "ac2-actrow" }, el("span", { class: "ac2-tile", "data-tone": tone }, iconSvg(icon)),
        el("div", { class: "ac2-main" }, el("b", {}, ACTIVITY_TEXT[a.kind] || a.kind), meta ? el("small", { style: "margin-left:6px" }, meta) : null), el("time", {}, clock(a.at)));
    };
    const shown = list.slice(0, 6), rest = list.slice(6);
    return el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "최근 활동")),
      ...(shown.length ? shown.map(row) : [el("div", { class: "ac2-help" }, "백엔드가 켜진 뒤 아직 활동이 없어요.")]),
      rest.length ? dashFold("activity", "지난 활동 " + rest.length + "개 더 (백엔드는 최근 20개만 둬요)", ...rest.map(row)) : null);
  }
  // 기억 구성: the open chat's counts as the chats list gives them (read once,
  // kept 15s for the connection it was read from)
  let compCache = null;
  // onChats: told the chats list once it is read
  function dashboardComposition(chatId, onChats) {
    const total = el("b", {});
    const body = el("div", { style: "display:flex;flex-direction:column" }, el("div", { class: "ac2-help" }, "읽는 중..."));
    const jump = (kind) => { memoryKind = kind; memorySub = "list"; memKindV3 = KIND_V3[kind] ? kind : ""; memViewV3 = "stream"; showChat(null); if (screenGo) screenGo("memories"); };
    const draw = (c) => {
      if (!c) { total.textContent = ""; body.replaceChildren(el("div", { class: "ac2-help" }, chatId ? "이 채팅의 기억 기록이 아직 없어요." : "열린 채팅을 읽지 못했어요.")); return; }
      const m = c.memories || {};
      const parts = [["사건", "event", "var(--acc)"], ["사실", "fact", "var(--ok)"], ["주관", "view", "var(--warn)"]];
      const all = m.total != null ? m.total : (m.event || 0) + (m.fact || 0) + (m.view || 0);
      total.textContent = "전체 " + all + "건";
      body.replaceChildren(
        el("div", { class: "ac2-stack", role: "img", "aria-label": parts.map(([l, k]) => l + " " + (m[k] || 0) + "건").join(", ") },
          ...parts.filter(([, k]) => m[k] > 0).map(([, k, col]) => el("i", { style: "flex:" + m[k] + " 1 0;background:" + col }))),
        ...parts.map(([l, k, col]) => el("button", { type: "button", class: "ac2-comprow", on: { click: () => jump(k) } },
          el("span", {}, el("i", { class: "ac2-key", style: "background:" + col }), l), el("span", {}, el("b", {}, String(m[k] || 0)), iconSvg("next")))),
        el("button", { type: "button", class: "ac2-comprow", title: "비밀은 사건, 사실, 주관 기억에 붙는 속성이라 전체 건수에 한 번만 들어가요.", on: { click: () => jump("") } },
          el("span", {}, el("span", { style: "display:inline-flex;color:var(--vio)" }, iconSvg("lock")), "비밀"),
          el("span", {}, el("b", {}, Number.isInteger(c.secret_count) ? String(c.secret_count) : "-"), iconSvg("next"))));
    };
    (async () => {
      if (!chatId) return draw(null);
      // another address or token is another archive: its list is read anew
      const c = await conn(), from = JSON.stringify([c.url, c.token]);
      let list = compCache && compCache.from === from && Date.now() - compCache.at < 15000 ? compCache : null;
      if (!list) {
        const r = await bridge("/v2/chats", { method: "GET" });
        if (!r.ok) { body.replaceChildren(el("div", { class: "ac2-help" }, errText(r))); return; }
        const j = r.json || {}, told = Array.isArray(j.chats);
        const chats = told ? j.chats.filter(Boolean) : [];
        // whether the list holds every chat (Go tells the total beside it);
        // an answer without a list says nothing about there being none
        list = { at: Date.now(), from, chats, whole: told && (j.total == null || j.total <= chats.length) };
        if (told) compCache = list;
      }
      draw(list.chats.find((x) => x.chat_id === chatId) || null);
      if (onChats) onChats(list.chats, list.whole);
    })().catch(recordPluginError);
    return el("section", { class: "ac2-card2 ac2-comp" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "기억 구성"), total), body);
  }
  function dashboardCards(json, chatId, again, bind) {
    const out = {};
    const mem = json.memory, hud = json.hud || {};
    const value = (tagName, attrs, read) => bind(el(tagName, attrs), (node, current) => { node.textContent = read(current); });
    const mib = (n) => (n == null ? "미측정" : (n / 1048576).toFixed(1) + " MiB");
    const ramBar = el("i");
    const ramMeter = bind(el("div", { class: "ac2-meter", role: "img" }, ramBar), (node, j) => {
      const combined = j.memory?.combined_working_set_bytes;
      const pct = combined != null ? Math.min(100, Math.round(100 * combined / RAM_TARGET_BYTES)) : 0;
      node.setAttribute("aria-label", "RAM " + (combined != null ? pct + "%" : "미측정"));
      ramBar.setAttribute("style", "width:" + pct + "%");
      ramBar.setAttribute("data-tone", pct >= 90 ? "warn" : "");
    });
    out.ram = el("div", { class: "ac2-field" },
      el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "합산 작업 메모리"), value("b", { class: "ac2-num" }, (j) => { const n = j.memory?.combined_working_set_bytes; return mib(n) + (n != null ? " / 1,024 MiB" : ""); })),
      ramMeter,
      el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "합산 Private 메모리"), value("span", { class: "ac2-num" }, (j) => mib(j.memory?.combined_private_bytes))),
      ...((mem && mem.processes) || []).map((p, i) => el("div", { class: "ac2-kv" },
        el("span", { class: "ac2-help" }, (p.role || p.name) + (p.pid ? " (PID " + p.pid + ")" : "")),
        value("span", {}, (j) => { const now = j.memory?.processes?.[i]; return mib(now?.working_set_bytes) + ", Private " + mib(now?.private_bytes); }))));
    // the cache: the monitor's measured numbers (off by default) apart from
    // the guard's placement estimate; an estimate never claims a cache hit
    const guard = cacheGuardFor(chatId);
    const est = guard && cacheGuardText(guard);
    const mon = cacheMonSummary();
    const costLines = (title, cost) => cacheCostText(cost).map((l, i) => el("div", { class: "ac2-help" }, i ? l : title + ": " + l));
    out.cache = el("div", { class: "ac2-field" },
      line(CACHE_MEASURE_TITLE, cacheMon.on ? mon.latest : "꺼짐 (기본값, 분량과 자리에서 켜요)"),
      ...(cacheMon.on ? mon.lines.slice(1).map((l) => el("div", { class: "ac2-help" }, l)) : []),
      mon.alert && cacheMon.on ? el("div", { class: "ac2-warn" }, mon.alert) : null,
      line(CACHE_ESTIMATE_TITLE, est ? est.label : "아직 없음"),
      guard && (guard.reasons || []).includes("pocketrisu_system_hoisted") ? el("div", { class: "ac2-warn" }, CACHE_REASON.pocketrisu_system_hoisted) : null,
      ...costLines(CACHE_COST_TITLE, guard && guard.cache_cost),
      ...costLines("기억 만들기 모델 (이 채팅 누적)", json.critic_cache && json.critic_cache.cost),
      // the memory maker's own cache, of a backend that tells it
      json.critic_cache_read_tokens > 0 || json.critic_cache_write_tokens > 0 ? value("div", { class: "ac2-help" }, (j) => {
        const n = (v) => (Number(v) || 0).toLocaleString("en-US");
        // a provider's own input count may leave the cached tokens out: only
        // the backend's total is the whole
        const cost = j.critic_cache?.cost, total = cost?.total_input_tokens;
        // a read count that one of the jobs did not tell is no 0
        const readMissing = !!j.critic_cache_read_missing || !!cost && cost.cached_input_tokens == null;
        return "기억 만들기 캐시 (이 채팅): " + (readMissing ? "읽음 미제공" : "읽음 " + n(j.critic_cache_read_tokens)) + ", 씀 " + n(j.critic_cache_write_tokens) + (total != null ? " / 전체 입력 " + n(total) : "") + " 토큰";
      }) : null,
      el("div", { class: "ac2-help" }, "위치 안전도는 기억을 넣은 자리만 본 예상치예요. 캐시가 실제로 적용됐는지는 위의 실제 적중률 숫자로 확인하세요."));
    // turns waiting and failed, with Go's retry where Go offers one
    const failures = hud.failures || [];
    const waiting = dashboardWaiting(hud);
    const note = msgBox();
    const rows = failures.slice(0, 5).map((f) => el("div", { class: "ac2-item" }, el("div", { class: "ac2-top", style: "align-items:center" },
      el("div", { class: "ac2-main" }, el("div", { class: "ac2-label" }, hudTurnLabel(f) + " 기억 만들기 " + (HUD_STATE[f.state] || f.state)),
        f.detail ? el("div", { class: "ac2-meta" }, WARNING_TEXT[f.detail] || f.detail) : null),
      f.retry ? sbtn("다시 시도", async () => {
        const r = await bridge("/v2/runtime/retry", { method: "POST", body: JSON.stringify({ chat_id: chatId, turn: f.turn }) });
        if (!r.ok) return note.show(errText(r), false);
        note.show("다시 시도를 요청했어요.", true);
        refreshChip();
        if (again) await again();
      }) : null)));
    // shown at the top only while a turn failed
    out.fail = failures.length ? el("section", { class: "ac2-box", style: "border-color:var(--bad)" },
      el("div", { class: "ac2-msg ac2-err" }, "기억 만들기에 실패한 턴이 있어요, 오류 " + failures.length + "건" + (waiting ? ", 대기 " + waiting + "건" : "")),
      rows.length ? el("div", { class: "ac2-list" }, ...rows) : null, note.node) : null;
    return out;
  }
  let dashboardRuntime = null;
  // 처음 시작하기: the four first steps, each with what Go's answers say of it
  // (status null: the backend did not answer, so the later steps are not
  // known). hide closes it for this session.
  let startHidden = false;
  function startCard(status, hide) {
    const critic = status && status.chip !== "no_critic" && !!(status.generation && status.generation.critic && status.generation.critic.provider);
    const embed = status && status.embedding ? status.embedding.state : null;
    const DONE = ["완료", "ok"], NEED = ["필요", "warn"], LATER = ["확인 전", ""], OPTION = ["선택", ""];
    const toSystem = () => screenGo && screenGo("system"), toChats = () => screenGo && screenGo("chats");
    const steps = [
      [status ? DONE : NEED, "백엔드 연결", "주소와 토큰을 넣어 연결해요.", "연결 및 시스템", toSystem],
      [!status ? LATER : critic ? DONE : NEED, "평론가 모델 설정 (필수)", "대화를 읽고 기억을 만드는 모델이에요.", "모델 연결", goModels],
      [!status || !embed ? LATER : embed === "off" ? OPTION : embed === "failing" ? NEED : DONE, "임베딩 모델 설정 (선택)", "없어도 최근 순서로 동작해요.", "모델 연결", goModels],
      [status ? OPTION : LATER, "지난 대화로 기억 만들기 (선택)", "이미 나눈 대화가 있으면 기억으로 만들어요.", "채팅", toChats]];
    return el("section", { class: "ac2-card2", "aria-label": "처음 시작하기" },
      el("div", { class: "ac2-cardhead" }, el("h2", {}, "처음 시작하기"), hide ? sbtn("닫기", hide) : null),
      ...steps.map(([[state, tone], name, note, to, go], i) => el("div", { class: "ac2-start-step" },
        el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, (i + 1) + ". " + name), el("div", { class: "ac2-help" }, note)),
        tag(state, tone), sbtn(to, () => go()))));
  }
  async function statusTab(body) {
    const statusChat = await currentChatId();
    const res = runtimeView(await bridge(statusPath(statusChat), { method: "GET" }));
    const status = el("div", { class: "ac2-section" });
    const maintenance = el("div");
    const keyOf = (reply) => {
      const json = reply.json;
      // status.injection is patched in place (flow and last-injection box)
      const structure = reply.ok ? { ...reply, json: { ...json, status: json.status ? { ...json.status, injection: null } : null,
        hud: { failures: json.hud?.failures || [], waiting: dashboardWaiting(json.hud) },
        memory: json.memory ? (json.memory.processes || []).map(({ role, name, pid }) => [role, name, pid]) : null,
        delivery_timing: json.delivery_timing ? (json.delivery_timing.stages || []).map((s) => s.key) : null } } : reply;
      return JSON.stringify([structure, injectFailure, observeFailureView(json?.status?.observation), cacheGuardFor(statusChat), cacheMon.on ? cacheMonSummary() : null]);
    };
    let previous = keyOf(res), patch = null, latest = res, revision = 0;
    const update = async (chat, reply, manual = false) => {
      if (!status.isConnected || (!manual && !settingsShown) || chat !== statusChat) return;
      reply = runtimeView(reply);
      const key = keyOf(reply);
      latest = reply;
      if (!manual && key === previous) {
        if (patch && reply.ok) patch(reply.json);
        return;
      }
      previous = key;
      patch = null;
      const mine = ++revision;
      const next = el("div");
      const updateValues = await renderStatus(next, statusChat, reply, refresh);
      if (mine !== revision || !status.isConnected) return;
      status.replaceChildren(...Array.from(next.childNodes));
      patch = updateValues;
      if (patch && latest.ok) patch(latest.json);
      if (reply.ok) {
        if (!maintenance.children.length) maintenance.append(maintenanceBox(reply));
        else await maintenance.children[0].runtimeProgress(reply);
      }
    };
    const refresh = async () => {
      const next = runtimeView(await bridge(statusPath(statusChat), { method: "GET" }));
      if (status.isConnected) setChip(next.ok ? next.json.status.chip : await downChip(next), next.ok ? next.json.memory : null);
      await update(statusChat, next, true);
    };
    patch = await renderStatus(status, statusChat, res, refresh);
    if (body.screenCurrent && !body.screenCurrent()) return;
    setChip(res.ok ? res.json.status.chip : await downChip(res), res.ok ? res.json.memory : null);
    if (res.ok) maintenance.append(maintenanceBox(res));
    body.append(status, dashFold("maintenance", "유지 관리와 진단 보고서", maintenance, diagnosticsBox()));
    dashboardRuntime = (chat, reply) => update(chat, reply); // the poll's third argument is not manual
  }
  async function renderStatus(body, statusChat, res, refreshStatus) {
    const msg = msgBox();
    const refresh = el("button", { class: "ac2-btn", on: { click: refreshStatus } }, "새로고침");
    // 1.11: this device's last memory request that got no answer (until one does)
    const f = injectFailure;
    const injectFail = f ? el("div", { class: "ac2-box" },
      el("div", { class: "ac2-msg ac2-err" }, "마지막 기억 요청이 실패해 기억 없이 보냈어요, " + clock(f.at)),
      el("div", { class: "ac2-help" }, errText(f) + (f.chat ? " (채팅 " + f.chat.slice(0, 8) + ")" : ""))) : null;
    if (!res.ok) {
      body.append(...(injectFail ? [injectFail] : []), msg.node, el("div", { class: "ac2-row" },
        el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: () => screenGo && screenGo("system") } }, "연결 설정 열기"), refresh), startCard(null));
      return msg.show(errText(res), false);
    }
    const v = res.json.status;
    // the first steps: while no critic is set, or while a set one has made
    // nothing anywhere yet (told by the chats list read below); never for an
    // archive that has memories
    const start = el("div");
    start.hidden = true;
    const showStart = (hide) => { start.replaceChildren(startCard(v, hide)); start.hidden = false; };
    if (v.chip === "no_critic") showStart();
    const onChats = (chats, whole) => {
      if (v.chip === "no_critic" || startHidden || !whole || (v.generation && v.generation.made > 0) || !(v.generation && v.generation.critic && v.generation.critic.provider)) return;
      if (chats.some((x) => !(x.memories && x.memories.total === 0))) return; // memories, or a count Go did not tell
      showStart(() => { startHidden = true; start.hidden = true; start.replaceChildren(); });
    };
    const patches = [];
    const bind = (node, update) => {
      patches.push((json) => update(node, json));
      update(node, res.json);
      return node;
    };
    const c = await conn();
    const g = v.generation, e = v.embedding;
    const head = el("div", { class: "ac2-box" },
      el("div", { class: "ac2-chip" }, el("span", { class: "ac2-dot", "data-chip": v.chip }), el("span", { class: "ac2-label" }, CHIP_TEXT[v.chip] || v.chip || "상태 미확인")),
      line("백엔드", c.url + ", " + (v.version || "버전 미확인")),
      viewDetails("시스템 정보", "/v2/system", (system) => [
        line("DB 연결", system.db_ready ? "정상" : "확인 필요"),
        line("DB 버전", system.database_version || "미측정"),
        line("DB 응답 (ms)", system.db_latency_ms ?? "미측정"),
        line("Go 처리 (ms)", system.go_elapsed_ms ?? "미측정")
      ]), refresh);
    // raw chat observations not saved (the backend's or this device's sending)
    const obs = observeFailureView(v.observation);
    const obsBox = obs ? el("div", { class: "ac2-box" },
      el("div", { class: "ac2-msg ac2-err" }, "원문 관찰 저장이 반복해서 실패하고 있어요 (" + obs.count + "회)"),
      obs.error ? el("div", { class: "ac2-help" }, "마지막 오류: " + obs.error) : null,
      obs.packetTooLarge || obs.largeBatch ? el("div", { class: "ac2-help" }, PACKET_HINT) : null,
      obs.queued > 0 ? el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn", on: { click: async () => {
        await resendObservations();
        await refreshStatus();
      } } }, "지금 다시 보내기")) : null) : null;
    const yn = (b) => (b ? "예" : "아니요");
    const gen = el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "기억 생성"),
      line("평론가", g.critic.provider ? g.critic.provider + ", " + g.critic.model + " (" + (SOURCE_TEXT[g.critic.source] || g.critic.source) + ")" : "없음"),
      ...(v.chat ? [el("div", { class: "ac2-help" }, "이 채팅"), line("만드는 중", yn(g.chat.running || g.chat.waiting)),
        line("다시 시도 대기", yn(g.chat.retry_waiting)), line("다시 시도를 다 쓴 턴", g.chat.given_up ?? 0)] : []),
      el("div", { class: "ac2-help" }, "백엔드 전체"),
      line("지금 기억을 만드는 채팅", g.running_chats || 0), line("기다리는 채팅", g.waiting_chats ?? 0), line("다시 시도 대기 채팅", g.retry_waiting_chats ?? 0), line("다시 시도를 다 쓴 턴", g.given_up_turns ?? 0),
      line("이번 실행에서 만든 턴", g.made ?? 0), line("실패", g.failures ?? 0),
      g.critic.problem ? el("div", { class: "ac2-msg ac2-err" }, ERR_TEXT[g.critic.problem] || g.critic.problem) : null,
      g.last_error ? el("div", { class: "ac2-help" }, "마지막 오류: " + g.last_error) : null);
    // the last injection changes every turn: patched in place, not rebuilt
    const injBody = bind(el("div"), (n, j) => {
      const inj = j.status.injection;
      n.replaceChildren(...nodes(...(inj ? [line("시각", clock(inj.at)), line("기억", inj.items + "개"), line("기억 예산", inj.chars + " / " + inj.chars_max + "자"),
        line("비밀 예산", inj.secret_chars + " / " + inj.secret_max + "자"), line("걸린 시간", inj.total_ms != null ? inj.total_ms + "ms" : "미측정"), stageText(inj.stages) ? line("단계별", stageText(inj.stages)) : null,
        line("직전 요청과 같은 앞부분", prefixText(inj.prefix)),
        line("직전 턴 질의", RECENT_QUERY_TEXT[inj.recent_query_used] || "미관측"),
        inj.warning ? line("고른 방식", WARNING_TEXT[inj.warning] || inj.warning) : null]
        : [el("div", { class: "ac2-help" }, j.status.chat ? "백엔드가 켜진 뒤 이 채팅의 요청이 아직 없어요." : "열린 채팅을 읽지 못했어요.")])));
    });
    const injBox = el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "이 채팅의 마지막 기억 넣기"), injBody);
    const vec = el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "임베딩"),
      line("상태", VECTOR_TEXT[e.state] || e.state || "미확인"), line("모델", e.model || "없음"), line("지금 벡터를 만드는 채팅", e.running_chats || 0), line("벡터 저장을 기다리는 기억", e.vectors_waiting_unknown ? "확인 불가" : e.waiting_vectors ?? 0), line("벡터를 다시 만들 채팅", e.backlog_chats ?? 0),
      e.index_failing ? el("div", { class: "ac2-msg ac2-err" }, (e.index_rejected ? "임베딩 서비스가 기억 임베딩 요청을 거절하고 있어요. 연결 문제가 아니라 키/모델 설정이나 요청 문제예요." : "기억 임베딩이 실패하고 있어요. 다시 연결되면 빠진 벡터를 자동으로 채워요.") + (e.index_detail ? " (" + e.index_detail + ")" : "")) : null,
      e.query_failing ? el("div", { class: "ac2-msg ac2-err" }, "입력 임베딩이 실패하고 있어요. 그동안 기억은 최근 순서로 골라요." + (e.query_detail ? " (" + e.query_detail + ")" : "")) : null);
    // UI v2.2 order: alerts (only when something failed), four KPI cards, the
    // five-step flow, activity beside the memory makeup, then folded details
    const cards = dashboardCards(res.json, statusChat, refreshStatus, bind);
    body.append(...nodes(injectFail, obsBox, cards.fail), start,
      dashboardKpis(res.json, bind),
      dashboardFlow(res.json, bind),
      el("div", { class: "ac2-split" }, dashboardActivity(v.activity || []), dashboardComposition(v.chat ? statusChat : "", onChats)),
      dashFold("ram", "메모리 상세 (목표 1,024 MiB 이하)", cards.ram),
      dashFold("generation", "기억 생성, 마지막 기억 넣기, 임베딩", el("div", { class: "ac2-grid" }, gen, injBox, vec)),
      dashFold("cache", "캐시 모니터와 배치 추정", cards.cache),
      dashFold("backend", "백엔드와 시스템 정보", head),
      msg.node);
    return (json) => { for (const update of patches) update(json); };
  }

  // Cold start (AC1's session normalize panel): the open chat's earlier
  // turns without memories (history from before the plugin) are made on the
  // backend, in the background; which turns is the backend's choice. The
  // panel shows the run's progress and can cancel it.
  const COLD_POLL_MS = 5000;
  // 1.11 I326: closing the settings screen only hides its frame (its
  // elements stay connected), so a panel's poll waits while it is hidden and
  // goes on when the screen is shown again
  let settingsShown = false;
  let hudSettingsVisible = () => {};
  const settingsResume = new Set();
  function settingsPoll(panel, fn, ms) {
    const again = () => {
      if (!panel.isConnected || unloaded) return;
      if (settingsShown) fn(); else settingsResume.add(again);
    };
    return setTimeout(again, ms);
  }
  function settingsVisible(shown) {
    settingsShown = shown;
    hudSettingsVisible(shown);
    if (!shown) return;
    const waiting = [...settingsResume];
    settingsResume.clear();
    for (const fn of waiting) fn();
  }
  const COLD_PREVIEW_DEBOUNCE_MS = 300; // the turn count's preview waits for typing to pause
  // A fresh snapshot of the open chat for the cold start, as an observation
  // batch (null for a chat not open: the host is read by coordinates). With
  // again, the texts the plugin marked sent go once more.
  async function coldSnapshot(chat, again) {
    const c = await coords();
    let cur;
    try { cur = await api.getChatFromIndex(c.character_index, c.chat_index); } catch (_) { return null; }
    if (!cur || String(cur.id ?? "") !== chat) return null;
    if (again) lastSent.get(chat)?.clear();
    // built first: the snapshot only fills pending (lastSent is set on an
    // acknowledgement), so one not recorded leaves nothing behind
    const pending = { list: [], byKey: new Map() };
    const stored = await snapshotFromChat(cur, pending, await captureText(), c.character_index);
    const storedJSON = JSON.stringify(stored);
    // the newest event in the outbox carrying a snapshot of this chat (any
    // hook), when it is too large to go along and its newest snapshot has the
    // same content (sending or waiting to retry): another copy is not added.
    // Only that newest event is compared: an older identical load behind a
    // newer, different snapshot would let the newer one win on the backend,
    // so a chat changed (or reverted) since then is always recorded again.
    let last = null, lastSnap = null;
    for (let i = queue.length - 1; i >= 0; i--) {
      const snaps = eventSnapshotsForChat(queue[i], chat);
      if (snaps.length) { last = queue[i]; lastSnap = snaps[snaps.length - 1]; break; }
    }
    // Older queued snapshots still have the retired observation fields. For
    // duplicate detection compare their retained fields, keeping the queued
    // event itself intact for replay.
    if (lastSnap && "message_count" in lastSnap && Array.isArray(lastSnap.rows)) {
      const { fm_index, binded_persona, is_streaming, modules, chat_keys, message_count, gl_global_variables, ...retained } = lastSnap;
      retained.rows = retained.rows.map(({ generation_info, generation_info_values, prompt_info, other_user, ...row }) => row);
      lastSnap = retained;
    }
    if (last && JSON.stringify(lastSnap) === storedJSON && utf8Bytes(JSON.stringify(last)) > BATCH_BYTES) {
      if (!flushing && !retryTimer) flush();
      return unsentThrough(last);
    }
    const ev = await record("load", { coords: c, reason: "cold_start", stored_chat: stored }, pending);
    return unsentThrough(ev);
  }
  // 1.7 라: what Start would ask now, as the backend counts it (range,
  // turns left, estimated input); the plugin only writes it out. Turns not
  // asked are told as made, under way, inherited or left for later, never as
  // turns that did not happen.
  function coldPlanText(p) {
    const turns = p.turns || [];
    if (!p.total_turns && !p.inherited_past_turns && !p.off_turns) return ["백엔드가 이 채팅의 원문을 아직 읽지 않았어요. 실행하면 지금 채팅을 함께 보내 처리 대상을 다시 정해요."];
    const lines = [];
    if (turns.length) {
      lines.push("처리 대상: 대상 " + turns.length + "턴 (T" + p.first_turn + "~T" + p.last_turn + ") / 전체 미처리 " + (p.total_eligible || 0) + "턴" +
        (p.remaining_after > 0 ? ", 이번에 하지 않는 " + p.remaining_after + "턴은 다음 실행 때 그대로 남아요" : ""));
      lines.push("예상 입력 약 " + Number(p.estimated_input_tokens || 0).toLocaleString("en-US") + " 토큰 (참고치)");
    } else lines.push("처리 대상: 만들 턴 없음");
    const state = ["이 채팅 " + (p.total_turns || 0) + "턴 중 기억 있음 " + (p.already_made || 0) + "턴"];
    if (p.in_progress) state.push("만드는 중/다시 시도 대기 " + p.in_progress + "턴");
    if (p.unreadable) state.push("원문을 아직 못 읽은 " + p.unreadable + "턴");
    if (p.inherited_past_turns) state.push("이어받은 이전 기록 " + p.inherited_past_turns + "턴은 원래 채팅의 기억을 읽어요(여기서 새로 만들지 않음)");
    if (p.off_turns > 0) state.push("사용 안 함(비활성화/OOC) 제외 " + p.off_turns + "턴");
    lines.push(state.join(", "));
    if (!turns.length && p.off_turns > 0) lines.push("RisuAI에서 비활성화(사용 안 함/OOC)된 턴은 기억을 만들지 않아요. 채팅창 비활성화 상태나 자동 비활성화 플러그인을 확인해 주세요.");
    return lines;
  }
  function coldStart(chat, name) {
    const plan = el("div", { class: "ac2-field" });
    let plans = 0; // only the latest preview draws
    const coldMax = () => Math.max(0, Math.floor(Number(n.value.trim()) || 0));
    // read only: nothing is asked or made until Start is confirmed
    const preview = async () => {
      const mine = ++plans;
      const max = coldMax();
      let res = null;
      try { res = await bridge("/v2/chats/backfill/preview?chat_id=" + encodeURIComponent(chat) + "&max_turns=" + max + "&order=" + (max ? "recent" : "oldest"), { method: "GET" }); } catch (_) { res = null; }
      if (mine !== plans) return;
      const p = res && res.ok && res.json && res.json.preview;
      // the chat's raw text not saved: the reason the plan may be empty
      const obs = observeFailureView(res && res.ok ? backfillObservation(res.json) : null);
      plan.replaceChildren(...(obs ? [el("div", { class: "ac2-msg ac2-err" }, "채팅 원문을 백엔드에 저장하지 못하고 있어요 (" + obs.count + "회 실패)." + observeFailureDetail(obs))] : []),
        ...(p ? coldPlanText(p).map((t) => el("div", { class: "ac2-help" }, t)) : []));
    };
    // typing reads the preview once it pauses (fast typing sends one read)
    let previewTimer = null;
    const previewSoon = () => { clearTimeout(previewTimer); previewTimer = setTimeout(preview, COLD_PREVIEW_DEBOUNCE_MS); };
    const n = el("input", { id: "ac2-coldn", type: "number", min: "1", step: "1", placeholder: "전체", "aria-label": "최근 몇 턴", style: "width:120px", on: { input: previewSoon } });
    const out = msgBox();
    const slot = el("div");
    const progress = el("div", { class: "ac2-field" });
    const panel = el("section", { class: "ac2-box ac2-v3-sb1" });
    let timer = null;
    let reads = 0; // only the latest read draws
    const show = async () => {
      const mine = ++reads;
      clearTimeout(timer);
      const res = await bridge("/v2/chats/backfill?chat_id=" + encodeURIComponent(chat), { method: "GET" });
      if (mine !== reads) return;
      if (!res.ok) { progress.replaceChildren(); return out.show(errText(res), false); }
      const p = res.json;
      if (!p.total) { progress.replaceChildren(); return; }
      const fails = p.failures || [];
      const left = p.waiting > 0;
      // waiting after a failed call (the backend's retry_waiting): not shown as running
      const retry = left && !p.running && p.retry_waiting;
      const doneShare = Math.round(100 * (p.done + p.failed) / p.total);
      progress.replaceChildren(...nodes(
        el("div", { class: "ac2-top" }, el("div", { class: "ac2-main ac2-label" }, retry ? "다시 시도 대기" + (p.retry_at ? ", 다음 시도 " + clock(p.retry_at) : "") : left ? "진행 중" : p.failed ? "오류를 포함해 끝남" : p.cancelled ? "취소됨" : "끝남"),
          el("span", { class: "ac2-num" }, (p.done + p.failed) + " / " + p.total + "턴")),
        el("div", { style: "height:8px;border-radius:4px;background:var(--line2);overflow:hidden" }, el("div", { style: "height:8px;background:var(--acc);width:" + doneShare + "%" })),
        el("div", { class: "ac2-stats" }, el("div", { class: "ac2-stat" }, "만듦", el("b", {}, String(p.done))), el("div", { class: "ac2-stat" }, "실패", el("b", {}, String(p.failed))),
          el("div", { class: "ac2-stat" }, "남음", el("b", {}, String(p.waiting))), p.cancelled ? el("div", { class: "ac2-stat" }, "취소됨", el("b", {}, String(p.cancelled))) : null),
        ...fails.slice(0, 3).map((f) => el("div", { class: "ac2-warn" }, f.turn + "턴 실패" + (f.error ? ": " + f.error : ""))),
        fails.length > 3 ? el("div", { class: "ac2-help" }, "실패한 턴 " + (fails.length - 3) + "개 더") : null,
        fails.length && !left ? el("div", { class: "ac2-help" }, "콜드 스타트를 다시 실행하면 실패한 턴을 처음부터 다시 만들어요.") : null,
        left ? el("div", { class: "ac2-help" }, "이 화면을 닫아도 백엔드에서 계속 진행돼요. 만들어진 기억부터 바로 쓰여요.") : null,
        el("div", { class: "ac2-acts" }, sbtn("새로고침", show), left ? sbtn("작업 취소", stop, "ac2-danger") : null)));
      // while turns are left, asked again as long as the panel is shown
      if (left && panel.isConnected) timer = settingsPoll(panel, show, COLD_POLL_MS);
    };
    const stop = async () => {
      const res = await bridge("/v2/chats/backfill/cancel", { method: "POST", body: JSON.stringify({ chat_id: chat }) });
      if (!res.ok) return out.show(errText(res), false);
      out.show("남은 턴을 취소했어요. 지금 만드는 턴은 끝까지 만들어요.", true);
      preview();
      await show();
    };
    const ask = () => {
      out.clear();
      // the same reading of the turn count as the preview ("2.5" → 2, "-1" → all)
      const max = coldMax();
      const how = max ? "최근 " + max + "턴" : "기억이 없거나 만들기에 실패한 지난 턴 전체";
      askHere(slot, "대상 채팅: " + (name || chat.slice(0, 8)) + ", " + how + "의 기억을 만듭니다. 턴마다 평론가를 한 번씩 부르므로 그만큼 비용이 들어요.", "실행", async () => {
        let sentInline = false; // whether the snapshot went along (a too large one stays in the outbox)
        const ask = async (fresh) => {
          sentInline = !!fresh;
          const body = JSON.stringify({ chat_id: chat, max_turns: max, order: max ? "recent" : "oldest", observation: fresh });
          return bridge("/v2/chats/backfill", { method: "POST", body, ...(fresh ? { timeoutMs: uploadTimeoutMs(utf8Bytes(body)) } : {}) });
        };
        // the open chat goes along as the host has it now, texts included,
        // so a chat the backend lost (a reset) or never saw is read first;
        // texts the backend asks for again go once more
        // a snapshot that did not go along and still waits in the outbox:
        // the backend may hold an older version of this chat, so nothing is
        // asked (no paid run on stale turns) until the snapshot is sent
        const unsent = (snap) => {
          if (snap || !outboxPendingForChat(chat)) return false;
          if (observeFailCount > 0) out.show("채팅 원문을 백엔드에 저장하지 못해 콜드 스타트를 시작할 수 없어요." + observeFailureDetail(observeFailureView(null)), false);
          else out.show("큰 채팅 원문을 백엔드로 보내는 중이에요. 전송이 끝난 뒤 잠시 후 다시 실행해 주세요.", false);
          preview();
          return true;
        };
        const initial = await coldSnapshot(chat, false);
        if (unsent(initial)) return { ok: true };
        let res = await ask(initial);
        if (res.ok && res.json && res.json.resend_text) {
          const resent = await coldSnapshot(chat, true);
          if (unsent(resent)) return { ok: true };
          // the chat could not be read again (another chat opened, a host
          // read failed): no second request without the texts, so no run on
          // the backend's older turns
          if (!resent) {
            out.show("채팅 원문을 다시 읽지 못해 콜드 스타트를 시작할 수 없어요. 대상 채팅을 연 상태에서 다시 실행해 주세요.", false);
            preview();
            return { ok: true };
          }
          res = await ask(resent);
        }
        if (!res.ok) return res;
        // the backend still asks for the texts after they went again:
        // not told as nothing to make
        if (res.json && res.json.resend_text) {
          out.show("백엔드가 채팅 원문 재전송을 계속 요청하고 있어요. 잠시 뒤 다시 실행해 주세요.", false);
          preview();
          return { ok: true };
        }
        const turns = (res.json && res.json.turns) || [];
        const obs = turns.length ? null : observeFailureView(backfillObservation(res.json));
        // no turns because the raw chat is not saved or still on its way
        // is not told as nothing to make
        if (obs) { out.show("채팅 원문을 백엔드에 저장하지 못해 콜드 스타트를 시작할 수 없어요." + observeFailureDetail(obs), false); preview(); }
        else if (!turns.length && !sentInline && outboxPendingForChat(chat)) { out.show("큰 채팅 원문을 백엔드로 보내는 중이에요. 전송이 끝난 뒤 잠시 후 다시 실행해 주세요.", false); preview(); }
        else if (!turns.length && res.json && res.json.off_turns > 0) { out.show("만들 지난 턴이 없어요. RisuAI에서 사용 안 함(비활성화/OOC) 상태인 턴 " + res.json.off_turns + "개가 제외되었어요. 채팅창 비활성화 상태나 자동 비활성화 플러그인을 확인해 주세요.", true); preview(); }
        else if (!turns.length) { out.show("만들 지난 턴이 없어요. 모든 턴의 기억이 이미 있거나, 지금 만드는 중이거나 다시 시도를 기다리는 턴이에요.", true); preview(); }
        else { out.show(turns.length + "개 턴의 기억을 만들기 시작했어요.", true); refreshChip(); await refreshShown(); } // refreshShown reads the preview again too
        return { ok: true };
      }, true);
    };
    panel.append(el("h2", { class: "ac2-h2" }, "지난 대화로 기억 만들기"),
      el("div", { class: "ac2-help" }, "플러그인을 넣기 전에 진행한 대화처럼, 이 채팅에서 기억이 없는 지난 턴의 기억을 만들어요. 다시 시도를 다 써서 기억을 만들지 못한 턴도 처음부터 끝까지 찾아 다시 만들어요. 몇 턴만 하려면 수를 넣으세요(최근 턴부터). 비우면 전체를 오래된 순으로 만들어요."),
      el("div", { class: "ac2-acts" }, el("label", { class: "ac2-help", for: "ac2-coldn" }, "최근 몇 턴"), n, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: ask } }, "콜드 스타트 실행")),
      plan, slot, out.node, progress);
    preview();
    show();
    liveView(panel, () => { preview(); return show(); });
    return panel;
  }

  // E12 HypaMemory import (when the chat has HypaMemory summaries and the
  // button is pressed, all of them, duplicates or not). The host's
  // summaries go to Go as they are; Go makes them into AC2 memory and
  // attaches them before this chat's turns.
  async function hostHypaSummaries(chat) {
    const c = await coords();
    const cur = await api.getChatFromIndex(c.character_index, c.chat_index);
    if (!cur || String(cur.id ?? "") !== chat) return null; // only the open chat is read from the host
    const sums = cur.hypaV3Data && Array.isArray(cur.hypaV3Data.summaries) ? cur.hypaV3Data.summaries : [];
    return sums.map((x) => ({ text: String((x && x.text) || ""), important: !!(x && x.isImportant), tags: Array.isArray(x && x.tags) ? x.tags.map(String) : [], category: String((x && x.categoryId) || "") }));
  }
  function hypaImport(chat, name) {
    const out = msgBox();
    const slot = el("div");
    const ask = async () => {
      out.clear();
      if (busyHere(slot)) return;
      let sums;
      try { sums = await hostHypaSummaries(chat); } catch (e) { recordPluginError(e); return out.show("RisuAI에서 채팅을 읽지 못했어요.", false); }
      if (sums === null) return out.show("지금 열려 있는 채팅에서만 가져올 수 있어요. 이 채팅을 연 뒤 다시 눌러 주세요.", false);
      if (!sums.some((x) => x.text.trim())) return out.show("이 채팅에는 HypaMemory 요약이 없어요.", false);
      const body = { chat_id: chat, chat_name: name || "", summaries: sums };
      const p = await bridge("/v2/chats/hypa", { method: "POST", body: JSON.stringify({ ...body, dry_run: true }) });
      if (!p.ok) return out.show(errText(p), false);
      askHere(slot, "HypaMemory 요약 " + p.json.summaries + "개를 가져와 AC2 기억으로 다시 만들어요. 이 중 " + p.json.to_make + "개는 새로 만들어 요약마다 평론가를 한 번씩 불러 비용이 들어요. 가져온 요약은 이 채팅 앞의 연결 기록으로 붙고, 같은 내용의 기억이 이미 있어도 그대로 가져와요.", "가져오기", async () => {
        // waits for the backend to finish (it may wait for a turn being made), as attaching does
        const r = await bridge("/v2/chats/hypa", { method: "POST", body: JSON.stringify(body), timeoutMs: 0 });
        if (!r.ok) return r;
        out.show("요약 " + r.json.summaries + "개를 가져왔어요. " + ((r.json.turns || []).length ? (r.json.turns || []).length + "개의 기억을 백엔드에서 만들고 있어요." : "새로 만들 요약은 없었어요."), true);
        refreshChip(); await refreshShown();
        return { ok: true };
      }, true);
    };
    return el("section", { class: "ac2-box ac2-v3-sb1" }, el("h2", { class: "ac2-h2" }, "HypaMemory 요약 가져오기"),
      el("div", { class: "ac2-help" }, "채팅 본문이 없어 지난 대화로 만들 수 없을 때, RisuAI HypaMemory 요약을 읽어 AC2 기억으로 다시 만들어요. 다시 가져오면 바뀌거나 새로 생긴 요약만 새로 만들어요."),
      el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: ask } }, "HypaMemory 가져오기")), slot, out.node);
  }

  // The chat chip: a button in the chat menu (as AC1's; the host draws a
  // floating action button at the top right, over other screens' close
  // button) whose dot is the backend's chip state; it opens the status tab.
  let chipState = "";
  function chipIcon(state) {
    const outline = '<rect x="2" y="3" width="14" height="14" rx="4"/><path d="M2 7h14M6 11h6"/>';
    const svg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20"><g fill="none" stroke="#fff" stroke-opacity=".6" stroke-width="3">' + outline + '</g><g fill="none" stroke="#2A3244" stroke-width="1.6">' + outline + '</g><circle cx="15.5" cy="15.5" r="3.5" fill="' + (CHIP_COLOR[state] || "#7A859B") + '" stroke="#fff" stroke-width="1.5"/></svg>';
    return "data:image/svg+xml," + encodeURIComponent(svg);
  }
  function setChip(state, memory) {
    const key = state;
    if (state && state !== lastChipState) { lastChipState = state; try { sideStatus(state); } catch (e) { recordPluginError(e); } }
    if (!state || key === chipState || unloaded) return;
    chipState = key;
    // the same id replaces the button in place; a failure is tried on the
    // next poll
    (async () => api.registerButton({ name: "Archive Center 2 " + (CHIP_TEXT[state] || state), icon: chipIcon(state), iconType: "img", location: "chat", id: "ac2-chip" },
      () => { settingsTab = "dashboard"; openSettings(); }))().catch((e) => { recordPluginError(e); chipState = ""; console.warn("[AC2] chip", e); });
  }
  // the chip's state when /v2/runtime did not answer well: a 1.x backend that
  // has to be updated, or no backend to use
  const downChip = async (res) => ((await probeLegacyBackend(res)) ? "legacy" : "offline");
  // The chip is asked for after each memory request and, while its state is
  // one that changes by itself, again every CHIP_POLL_MS.
  const CHIP_POLL_MS = 15000;
  const CHIP_CHANGING = new Set(["generating", "retrying", "embedding_failed", "offline", "legacy"]);
  let chipTimer = null;
  let chipAsking = false;
  let chipAgain = false;
  let runtimeChat = "";
  let runtimeHUD = null;
  let runtimeDelay = () => null;
  async function pollChip() {
    chipTimer = null;
    if (unloaded) return;
    // asked while a status is on its way: that answer may predate what was
    // just sent, so the chip asks once more after it
    if (chipAsking) { chipAgain = true; return; }
    chipAsking = true;
    chipAgain = false;
    let state = "offline", memory = null;
    try {
      const chat = runtimeChat || await currentChatId();
      const savedSeqBefore = hudSavedSeq;
      const res = await bridge(statusPath(chat), { method: "GET" });
      let legacy = null;
      // off, maybe for its restart: what answers next is asked its version again
      if (!res.ok && !res.status) legacySeen = null;
      if (res.ok) { state = res.json.status.chip; memory = res.json.memory; legacySeen = null; }
      else if ((legacy = await probeLegacyBackend(res))) state = "legacy";
      if (!runtimeChat || runtimeChat === chat) setChip(state, memory);
      if (runtimeHUD) await runtimeHUD(chat, res, legacy, hudSavedSeq !== savedSeqBefore);
      if (dashboardRuntime) await dashboardRuntime(chat, res, legacy);
    } finally {
      chipAsking = false;
    }
    if (chipAgain) return pollChip();
    const delay = runtimeDelay() || (CHIP_CHANGING.has(state) ? CHIP_POLL_MS : null);
    if (!unloaded && !chipTimer && delay) chipTimer = setTimeout(pollChip, delay);
  }
  function refreshChip() {
    if (chipTimer) { clearTimeout(chipTimer); chipTimer = null; }
    pollChip().catch((e) => { recordPluginError(e); console.warn("[AC2] chip", e); });
  }

