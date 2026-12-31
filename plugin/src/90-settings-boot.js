  // UI v3 navigation: five screens (홈, 기억, 인물, 타임라인, 설정) on a rail,
  // or on a bottom bar under 720px. 설정 holds four parts in a strip under the
  // top bar. 자세한 기록 and 답이 이상했나요? are opened from the home, 채팅
  // 관리 also from the chat switcher: those carry < 뒤로. The earlier tab keys
  // (status, dashboard, turn, worldline, budget, prep, conn, update; memories
  // with names or body) open the screen that holds them now.
  // [key, label, icon]; 설정 opens the part of it last shown
  const NAV_ITEMS = [["home", "홈", "home"], ["memories", "기억", "memories"], ["people", "인물", "people"], ["timeline", "타임라인", "timeline"], ["settings", "설정", "system"]];
  // 설정's eight parts, in the order of its menu: [key, label, icon, the line under the name until the saved settings are read]
  const SETTINGS_SECTIONS = [["often", "자주 바꾸는 것", "spark", "모델, 분량, 답 도와주기, 화면"], ["models", "AI 모델", "models", "아직 정하지 않았어요"],
    ["pick", "기억 고르기", "filter", "기억을 한 번 더 고르는 방식"], ["help", "답 도와주기", "file", "서사 가이드, 입력 다듬기"], ["amount", "분량과 자리", "delivery", "넣는 분량, 넣는 자리, 캐시"],
    ["view", "화면", "desktop", "밝기, 채팅 화면 표시"], ["link", "연결", "link", "백엔드 주소와 토큰"], ["care", "관리", "system", "업데이트, 정비, 진단"]];
  const SCREEN_LABEL = { home: "홈", record: "자세한 기록", fix: "답이 이상했나요?", memories: "기억", people: "인물", timeline: "타임라인", settings: "설정", chats: "채팅 관리" };
  // the rail item each screen belongs to
  const SCREEN_NAV = { home: "home", record: "home", fix: "home", memories: "memories", people: "people", timeline: "timeline", settings: "settings", chats: "settings" };
  // the top bar's state, from the chip (no request of its own)
  const TOP_STATUS = { done: ["잘 기억하고 있어요", "ok"], generating: ["기억을 만드는 중이에요", "acc"], retrying: ["다시 시도하려고 기다려요", "warn"], embedding_failed: ["임베딩이 실패했어요", "bad"],
    given_up: ["확인이 필요해요", "warn"], no_critic: ["기억을 만들 모델이 없어요", "warn"], offline: ["백엔드에 연결할 수 없어요", "bad"], legacy: ["백엔드 업데이트가 필요해요", "warn"] };
  const LEGACY_SCREEN = { status: "home", dashboard: "home", turn: "record", worldline: "timeline",
    system: "settings", conn: "settings", update: "settings", models: "settings", prep: "settings", delivery: "settings", budget: "settings" };
  // the part of 설정 each earlier screen key opens
  const SETTINGS_ROUTE = { system: "link", conn: "link", update: "care", models: "models", prep: "pick", delivery: "amount", budget: "amount" };
  // 인물's four parts, as pills under its heading
  const PEOPLE_SUBS = [["list", "목록"], ["graph", "관계도"], ["body", "몸 상태"], ["names", "이름 정리"]];
  let peopleSub = "list", modelsSub = "models";
  // the part of 설정 shown; on a narrow screen "" is 자주 바꾸는 것 (where 설정
  // starts when opened from another screen). settingsAsked: a part was asked
  // for by name, so an offline backend does not turn the screen to 연결.
  // chatsFrom: the screen 채팅 관리 was opened from (its < 뒤로)
  let settingsSection = "often", settingsSectionMob = "", settingsAsked = false, chatsFrom = null;
  // the 밝기 choice shown in 설정 follows the top bar's theme button (null: none shown)
  let themeSegSync = null;
  // under 900px: one pane at a time (the fake DOM of the tests has no matchMedia: wide)
  const v3Narrow = () => { try { return typeof window !== "undefined" && typeof window.matchMedia === "function" && !!window.matchMedia("(max-width:899px)").matches; } catch (_) { return false; } };
  function screenOf(tab) {
    if (Object.prototype.hasOwnProperty.call(LEGACY_SCREEN, tab)) return LEGACY_SCREEN[tab];
    return Object.prototype.hasOwnProperty.call(SCREEN_LABEL, tab) ? tab : "home";
  }
  // 연결 및 시스템: RisuAI, Go and the database with the latencies measured
  // (Go's own; the host's round trip as this plugin timed it)
  // onRead: told after each read whether the backend answered.
  // box.recheck: reads again after a connection worked, only when the last
  // read failed (or the one still on its way does)
  function systemDiagram(onRead) {
    const box = el("section", { class: "ac2-card2" }, el("div", { class: "ac2-cardhead" }, el("h2", {}, "연결 구조도")));
    const net = el("div", { class: "ac2-net" });
    const note = msgBox();
    const ms = (n) => (n == null ? "미측정" : n + "ms");
    const node = (icon, name, lines) => el("div", { class: "ac2-node" }, iconSvg(icon), el("b", {}, name), ...lines.filter(Boolean).map((t) => el("span", { class: "ac2-help" }, String(t))));
    const link = (text) => el("div", { class: "ac2-link" }, text,
      svgEl("svg", { viewBox: "0 0 100 16", preserveAspectRatio: "none", "aria-hidden": "true" }, svgEl("path", { d: "M1 8H98M90 2l8 6-8 6", fill: "none", stroke: "currentColor", "stroke-width": "1.65" })));
    box.append(net, el("div", { class: "ac2-help" }, "호스트와 Go 사이는 이 화면이 연 요청의 왕복 시간이고, Go와 DB 사이는 Go가 잰 시간이에요."), note.node);
    let reading = false, failed = false, again = false;
    const read = async () => {
      reading = true;
      again = false;
      const started = Date.now();
      let r;
      try { r = await bridge("/v2/system", { method: "GET" }); } finally { reading = false; }
      const trip = Date.now() - started;
      failed = !r.ok;
      if (failed && again) return read();
      if (onRead) onRead(!failed);
      if (failed) return note.show(errText(r), false);
      note.clear();
      const s = r.json || {}, v = s.version;
      const version = typeof v === "string" ? v : (v && (v.version || v.machine_version)) || "";
      const ready = s.readiness && typeof s.readiness === "object" ? s.readiness.status || "" : "";
      net.replaceChildren(node("desktop", "RisuAI 호스트", ["플러그인 " + PLUGIN_VERSION]), link(s.host_latency_ms != null ? ms(s.host_latency_ms) : "왕복 " + trip + "ms"),
        node("models", "Go 백엔드", [version, "처리 " + ms(s.go_elapsed_ms), ready ? "준비 " + ready : ""]), link(ms(s.db_latency_ms)),
        node("db", "MariaDB", [s.database_version || "버전 미확인", s.db_ready ? "연결 정상" : "확인 필요", s.database_compatible === false ? "지원하지 않는 버전" : ""]));
    };
    box.recheck = () => {
      if (reading) again = true;
      else if (failed) read().catch(recordPluginError);
    };
    read().catch(recordPluginError);
    return box;
  }

  // (sb1, v3Seg, ceilingRange and the words of 서사 가이드 and 입력 다듬기,
  // the parts 설정 shares with the earlier tabs, are beside setField)
  // the lines under the names of 설정's menu, from the saved settings (/v2/settings)
  function settingsNotes(j) {
    const out = {};
    const m = j.models || {}, c = m.critic || {}, e = m.embedding || {};
    const names = [c.provider ? (c.provider === HOST_PROVIDER ? HOST_LABEL : c.model || c.provider) : "", e.provider ? e.model || e.provider : ""].filter(Boolean);
    out.models = names.length ? names.join(", ") : "아직 정하지 않았어요";
    const p = j.preprocess;
    if (p) out.pick = (PIPELINE_CARD[p.mode || ""] || [0, p.mode])[1] || "Go 기본";
    const n = j.narrative;
    if (n) out.help = "서사 가이드 " + segText(GUIDE_SEG, n.level) + ", 입력 다듬기 " + segText(INPUT_SEG, n.input);
    const mem = j.memory;
    if (mem && mem.memory_chars != null && mem.secret_chars != null) out.amount = "일반 " + Number(mem.memory_chars).toLocaleString("en-US") + "자, 비밀 " + Number(mem.secret_chars).toLocaleString("en-US") + "자";
    out.view = (uiTheme === "dark" ? "어둡게" : "밝게") + (j.hud ? ", 채팅 화면 표시 " + (j.hud.enabled ? "켬" : "끔") : "");
    return out;
  }
  // 설정 > 자주 바꾸는 것: the model that makes memories (a saved preset, in one
  // step), the two ceilings most often changed, 답 도와주기's two choices and
  // the screen. Each has its own save; the rest of each stays in its own part.
  async function settingsOftenV3(pane, current, o) {
    // 화면: the theme is kept on this device, so it is there while the backend is not
    const themeSeg = v3Seg("밝기", [["light", "밝게"], ["dark", "어둡게"]], uiTheme, async (t) => { themeSeg.set(t); await setTheme(t); o.drawTheme(); });
    themeSegSync = (t) => themeSeg.set(t);
    const more = (label, k) => el("button", { type: "button", class: "ac2-link-btn", on: { click: () => o.toSection(k) } }, label, iconSvg("next"));
    const setRow = (label, control) => el("div", { class: "ac2-v3-setrow" }, el("span", { class: "ac2-label" }, label), control);
    const screenBlock = (hud) => sb1("화면", "", setRow("밝기", themeSeg), hud, el("div", { class: "ac2-acts" }, more("화면 설정 더 보기", "view")));
    const chat = await currentChatId();
    const [snap, run] = await Promise.all([settingsView(), bridge(statusPath(chat), { method: "GET" })]);
    if (!current()) return;
    if (!snap.ok || !snap.json) {
      pane.append(el("div", { class: "ac2-v3-alert", "data-tone": "bad" }, el("div", { class: "ac2-main" }, errText(snap)), sbtn("연결 설정 열기", () => o.toSection("link"))), screenBlock(null));
      return;
    }
    const j = snap.json, policy = j.policy || {}, models = j.models || {};
    // what the last answer took of each ceiling, when Go tells it
    const live = runtimeView(run);
    const inj = live && live.ok ? live.json.status.injection : null;

    // 기억을 만드는 모델: the saved language model presets the critic takes
    const chatProviders = (models.providers || []).concat(models.host_provider ? [models.host_provider] : []);
    const targetsOf = (p) => (Array.isArray(p.supported_targets) ? p.supported_targets : ((policy.preset_targets || {})[p.provider] || []));
    const isChat = (p) => (PRESET_KINDS.includes(p.kind) ? p.kind === "chat" : chatProviders.some((x) => x.id === p.provider));
    const presets = ((j.presets && j.presets.presets) || []).filter((p) => p && isChat(p) && targetsOf(p).includes("critic"));
    const modelText = (c) => (c && c.provider ? (c.provider === HOST_PROVIDER ? HOST_LABEL + ", " + (HOST_MODE_TEXT[c.model] || c.model || "") : c.provider + ", " + (c.model || "")) : "아직 정하지 않았어요");
    const nowModel = el("div", { class: "ac2-help" }, "지금 쓰는 모델: " + modelText(models.critic));
    const modelSlot = el("div");
    const sel = el("select", { id: "ac2-often-preset", "aria-label": "기억을 만드는 모델 프리셋", style: "flex:1 1 200px;min-width:0;max-width:100%" });
    const drawPresets = (conn) => {
      const activePreset = presets.find((p) => presetMatchesConn(p, conn));
      sel.replaceChildren(...nodes(
        activePreset ? null : el("option", { value: "" }, "지금 쓰는 모델과 맞는 프리셋 없음 (선택해서 바꾸기)"),
        ...presets.map((p) => {
          const label = p.provider === HOST_PROVIDER ? HOST_MODE_TEXT[p.model] || p.model : p.model;
          return el("option", { value: p.id }, "[" + PRESET_KIND_LABELS.chat + "] " + p.name + (label ? " (" + label + ")" : "") + (presetMatchesConn(p, conn) ? " (사용 중)" : ""));
        })));
      sel.value = activePreset ? activePreset.id : "";
      applyBtn.disabled = !sel.value;
    };
    const applyPreset = () => {
      const p = presets.find((x) => String(x.id) === sel.value);
      if (!p) return;
      askHere(modelSlot, "‘" + p.name + "’ 프리셋을 기억을 만드는 모델에 적용할까요? 지금 평론가 설정의 제공자/모델/주소/키가 이 프리셋 값으로 바뀌어요.", "적용", async () => {
        const r = await bridge("/v2/models/presets/apply", { method: "POST", body: JSON.stringify({ id: p.id, target: "critic" }) });
        if (!r.ok) return r;
        refreshChip(); // a new critic may start work
        relayRefresh().catch(recordPluginError);
        nowModel.textContent = "지금 쓰는 모델: " + modelText({ provider: p.provider, model: p.model });
        drawPresets(p);
        sel.value = p.id;
        toast("‘" + p.name + "’ 프리셋을 적용했어요. 다음 기억부터 이 모델로 만들어요.");
        return { ok: true };
      }, true);
    };
    const applyBtn = el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: applyPreset } }, "적용");
    sel.addEventListener("change", () => { applyBtn.disabled = !sel.value; });
    drawPresets(models.critic);
    const modelBlock = sb1("기억을 만드는 모델", "대화를 읽고 기억을 만드는 모델이에요. 저장해 둔 프리셋에서 골라 바로 바꿔요.",
      presets.length ? el("div", { class: "ac2-row", style: "align-items:center" }, sel, applyBtn)
        : el("div", { class: "ac2-help" }, "저장한 언어 모델 프리셋이 없어요. AI 모델에서 프리셋을 만들면 여기서 바로 바꿀 수 있어요."),
      modelSlot, nowModel, el("div", { class: "ac2-acts" }, more("다른 모델 고르기", "models")));

    // 한 번에 넣는 최대 분량: the two ceilings; the other saved fields of the memory settings stay as they are
    const memory = j.memory || {};
    const memIn = el("input", { id: "ac2-often-mem", type: "number", min: "0", step: "100", value: String(memory.memory_chars ?? ""), "aria-label": "일반 기억 최대 분량" });
    const secIn = el("input", { id: "ac2-often-sec", type: "number", min: "0", step: "100", value: String(memory.secret_chars ?? ""), "aria-label": "비밀 최대 분량" });
    const memCtl = ceilingRange(memIn, "일반 기억"), secCtl = ceilingRange(secIn, "비밀");
    if (inj) { memCtl.setUsed(inj.chars); secCtl.setUsed(inj.secret_chars); }
    const bnote = msgBox();
    // the values last saved, and the ones a save under way has sent
    let savedBudget = [memIn.value, secIn.value], sendingBudget = null;
    const saveBudget = async () => {
      bnote.clear();
      const m = memIn.value.trim(), s = secIn.value.trim();
      if (!/^\d+$/.test(m) || !/^\d+$/.test(s)) return bnote.show(ERR_TEXT.invalid_budget, false);
      if (writing) return bnote.show(BUSY_TEXT, false);
      const sent = [memIn.value, secIn.value];
      sendingBudget = sent;
      let r;
      try {
        r = await oneWrite(() => bridge("/v2/settings/memory", { method: "POST", body: JSON.stringify({ memory_chars: Number(m), secret_chars: Number(s) }) }), null, bnote.node);
      } catch (_) { r = { ok: false, kind: "failed" }; } finally { sendingBudget = null; }
      if (!r.ok) return bnote.show(errText(r), false);
      savedBudget = sent;
      if (current()) clearLeave();
      return toast("분량을 저장했어요. 다음 답부터 적용돼요.");
    };
    const ceilField = (id, label, ctl) => el("div", { class: "ac2-field" }, el("div", { class: "ac2-kv" }, el("label", { class: "ac2-label", for: id }, label), ctl.note), ctl.node);
    const budgetBlock = sb1("한 번에 넣는 최대 분량", "상한일 뿐 채울 목표가 아니에요. 필요한 만큼만 넣어요.",
      ceilField("ac2-often-mem", "일반 기억 (글자)", memCtl), ceilField("ac2-often-sec", "비밀 (글자)", secCtl), bnote.node,
      el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: saveBudget } }, "분량 저장"), more("분량과 자리 더 보기", "amount")));

    // 답 도와주기: saved as soon as one is pressed; only the two choices are
    // sent, so the guide's ceiling and the publisher's connection stay as saved
    const nv = j.narrative || {};
    let level = nv.level || "", input = nv.input || "";
    const nnote = msgBox();
    const saveHelp = async (next) => {
      nnote.clear();
      if (writing) return nnote.show(BUSY_TEXT, false);
      let r;
      try {
        r = await oneWrite(() => bridge("/v2/settings/narrative", { method: "POST", body: JSON.stringify({ level: next.level, input: next.input }) }), null, nnote.node);
      } catch (_) { r = { ok: false, kind: "failed" }; }
      if (!r.ok) return nnote.show("저장하지 못했어요: " + u5Error(r), false);
      level = (r.json && r.json.level) || ""; input = (r.json && r.json.input) || "";
      levelSeg.set(level); inputSeg.set(input);
      return toast("답 도와주기를 저장했어요. 다음 답부터 적용돼요.");
    };
    const levelSeg = v3Seg("서사 가이드", GUIDE_SEG, level, (k) => saveHelp({ level: k, input }));
    const inputSeg = v3Seg("입력 다듬기", INPUT_SEG, input, (k) => saveHelp({ level, input: k }));
    const helpBlock = sb1("답 도와주기", "고른 기억을 답에 잘 쓰도록 한 번 더 도와요. 켜면 출판사 AI를 턴마다 불러요.",
      setRow("서사 가이드", levelSeg), setRow("입력 다듬기", inputSeg), unsetNote("답 도와주기", nv), nnote.node,
      el("div", { class: "ac2-acts" }, more("답 도와주기 더 보기", "help")));

    pane.append(modelBlock, budgetBlock, helpBlock, screenBlock(hudSettingsBox({ brief: true })));
    setDirtyCheck(pane, () => { const base = sendingBudget || savedBudget; return memIn.value !== base[0] || secIn.value !== base[1]; });
  }
  // 설정 > 화면: the theme (this device) and the chat screen's small mark (the backend)
  async function settingsScreenV3(pane, o) {
    const themeSeg = v3Seg("밝기", [["light", "밝게"], ["dark", "어둡게"]], uiTheme, async (t) => { themeSeg.set(t); await setTheme(t); o.drawTheme(); });
    themeSegSync = (t) => themeSeg.set(t);
    pane.append(sb1("밝기", "이 기기에만 저장해요. 채팅 화면의 작은 표시도 같은 밝기를 따라요.", themeSeg), hudSettingsBox({ preview: true }));
    const story = await storySettingsBox(o.snapshot, o.current, o.changed);
    if (story && o.current()) pane.append(story);
  }
  // 설정 > 관리 > 지금 하는 일: what the backend is doing now, as /v2/runtime
  // and /v2/system tell it (read when drawn, on 새로고침 and after a write).
  // toSection("chats") opens 채팅 관리, where a turn given up is made again
  function careNowV3(current, toSection) {
    const rows = el("div", { class: "ac2-v3-kvs" }, el("div", { class: "ac2-help" }, "읽는 중..."));
    const acts = el("div", { class: "ac2-acts" });
    const note = msgBox();
    const detail = el("div", { class: "ac2-v3-kvs" });
    const fold = el("details", { class: "ac2-fold" }, el("summary", {}, "자세히 보기"), detail);
    fold.hidden = true;
    const box = el("section", { class: "ac2-box" }, el("h2", { class: "ac2-h2" }, "지금 하는 일"), rows, fold, acts, note.node);
    const mib = (n) => (n === null || n === undefined ? "미측정" : Math.round(n / 1048576) + " MiB");
    const ms = (n) => (n === null || n === undefined ? "미측정" : n + "ms");
    let reads = 0; // only the latest read draws
    const read = async () => {
      const mine = ++reads;
      const chat = await currentChatId();
      const [res, sys] = await Promise.all([bridge(statusPath(chat), { method: "GET" }), bridge("/v2/system", { method: "GET" })]);
      if (mine !== reads || !current()) return;
      const reply = runtimeView(res);
      if (!reply.ok) {
        rows.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(reply)));
        fold.hidden = true;
        acts.replaceChildren(sbtn("새로고침", () => read()));
        return;
      }
      const v = reply.json.status, g = v.generation, e = v.embedding, mem = reply.json.memory, obs = observeFailureView(v.observation);
      const waiting = dashboardWaiting(reply.json.hud), failed = reply.json.hud.failures.length;
      const givenUp = g.chat.given_up > 0;
      const givenUpText = "만들지 못한 턴 " + g.chat.given_up + "개" + (chat ? "" : " (전체 채팅 합계)");
      // another state said first (no model, making, waiting to retry) leaves the turns given up a line of their own
      const busy = !g.critic.provider ? "모델 없음" : g.chat.running || g.chat.waiting ? "만드는 중" : g.chat.retry_waiting ? "다시 시도 대기" : "";
      // where they are: this chat's turns, else the chats that hold them
      const stoppedTurns = reply.json.hud.failures.filter((f) => !f.state || f.state === "failed").map((f) => f.display_turn || f.turn).filter(Boolean);
      const stoppedChats = Array.isArray(g.given_up_chats) ? g.given_up_chats.filter(Boolean) : [];
      const where = !givenUp ? "" : stoppedTurns.length ? "실패한 턴: " + stoppedTurns.join(", ")
        : stoppedChats.length ? "남은 채팅: " + stoppedChats.slice(0, 5).map((x) => x.chat_id + " (" + x.count + "개)").join(", ") + (stoppedChats.length > 5 ? " 외 " + (stoppedChats.length - 5) + "개" : "") : "";
      rows.replaceChildren(...nodes(
        line("기억 만들기", busy || (givenUp ? givenUpText : "쉬는 중")),
        givenUp && busy ? el("div", { class: "ac2-help" }, givenUpText) : null,
        givenUp ? el("div", { class: "ac2-help" }, "다시 시도 횟수를 다 써서 멈춘 턴이에요. 해당 채팅을 연 뒤 ‘채팅 관리 → 지난 대화로 기억 만들기’에서 확인하고 다시 만들 수 있어요.") : null,
        where ? el("div", { class: "ac2-help" }, where) : null,
        line("기다리는 턴", waiting + "개" + (failed ? ", 실패 " + failed + "개" : "")),
        line("임베딩", VECTOR_TEXT[e.state] || e.state || "미확인"),
        line("대화 원문 저장", obs ? "실패 " + obs.count + "회" + (obs.queued > 0 ? ", 대기 " + obs.queued + "건" : "") : "정상"),
        line("백엔드 메모리", mem && mem.combined_working_set_bytes != null ? mib(mem.combined_working_set_bytes) + " / 1,024 MiB" : "미측정"),
        g.last_error ? el("div", { class: "ac2-help" }, "마지막 오류: " + g.last_error) : null));
      const s = sys.ok ? sys.json || {} : null;
      detail.replaceChildren(...nodes(
        line("기억을 만드는 모델", g.critic.provider ? g.critic.provider + ", " + (g.critic.model || "") : "없음"),
        v.injection ? line("마지막으로 넣은 기억", v.injection.items + "개, " + clock(v.injection.at)) : null,
        mem ? line("합산 Private 메모리", mib(mem.combined_private_bytes)) : null,
        ...(mem ? mem.processes.map((p) => line((p.role || p.name || "프로세스") + (p.pid ? " (PID " + p.pid + ")" : ""), mib(p.working_set_bytes))) : []),
        s ? line("Go 처리 시간", ms(s.go_elapsed_ms)) : null,
        s ? line("DB 응답 시간", ms(s.db_latency_ms)) : null,
        s ? line("DB", (s.database_version || "버전 미확인") + ", " + (s.db_ready ? "연결 정상" : "확인 필요")) : null,
        s ? null : el("div", { class: "ac2-help" }, "시스템 정보를 읽지 못했어요: " + errText(sys))));
      fold.hidden = false;
      acts.replaceChildren(...nodes(sbtn("새로고침", () => read()),
        toSection && (givenUp || failed > 0) ? sbtn("채팅 관리 열기", () => toSection("chats")) : null,
        obs && obs.queued > 0 ? sbtn("대화 원문 다시 보내기", async () => { note.clear(); await resendObservations(); refreshChip(); await read(); }) : null));
    };
    read().catch(recordPluginError);
    liveView(box, () => read());
    return box;
  }

  async function openSettings() {
    const opening = ++settingsOpening;
    settingsGeneration++;
    let storySnapshot = null;
    const readStory = () => storySnapshot || (storySnapshot = settingsView());
    if (!document.getElementById("ac2-style")) {
      const st = document.createElement("style");
      st.id = "ac2-style";
      st.textContent = PANEL_CSS;
      document.head.append(st);
    }
    // what an earlier opening left over the page
    popClose();
    toastClear();
    v3Finds.clear();
    v3FindSink = null;
    const body = el("div", { class: "ac2-body" });
    const rail = el("nav", { class: "ac2-v3-nav", "aria-label": "주요 화면" });
    const bottom = el("nav", { class: "ac2-bottom", "aria-label": "주요 화면" });
    const subNavBar = el("nav", { class: "ac2-v3-subnav", "aria-label": "설정 갈래" });
    subNavBar.hidden = true;
    // the screen's name for a screen reader (each screen draws its own heading)
    const title = el("div", { class: "ac2-v3-sr", role: "status", "aria-live": "polite" });
    writeBar = el("div", { class: "ac2-msg", role: "status", hidden: true }); // the write under way (oneWrite)
    if (writing) showWrite(WRITING_TEXT, true); // opened again while a write runs
    // the chat every screen shows (the one chosen, else the open chat) and
    // the way to another: its name and character in the top bar
    const chatName = el("b", {}), chatNote = el("small", {});
    const chatBtn = el("button", { type: "button", class: "ac2-v3-chat", "aria-haspopup": "dialog", "aria-expanded": "false", title: "채팅 바꾸기", on: { click: () => openChats() } },
      el("span", {}, chatName, chatNote), iconSvg("down"));
    // the names Go has for each chat (/v2/chats), read in the background
    const chatMeta = new Map();
    const chatTitle = (c) => [c.char_name, c.chat_name].filter(Boolean).join(" / ") || "채팅 " + String(c.chat_id).slice(0, 8);
    let chatShown = null;
    const paintChat = () => {
      const v = chatShown;
      if (!v) return;
      const meta = chatMeta.get(v.id);
      const other = !v.isOpen && !!v.open;
      chatName.textContent = (meta && meta.chat_name) || v.name || (v.id ? "채팅 " + v.id.slice(0, 8) : "열린 채팅 없음");
      chatNote.textContent = other ? "다른 채팅 보는 중" : (meta && meta.char_name) || "";
      chatBtn.setAttribute("data-other", String(other));
    };
    const readChats = async () => {
      const res = await bridge("/v2/chats", { method: "GET" });
      if (res.ok && res.json && Array.isArray(res.json.chats)) {
        chatMeta.clear();
        for (const c of res.json.chats) if (c && c.chat_id) chatMeta.set(c.chat_id, c);
        paintChat();
      }
      return res;
    };
    const drawChat = async (current) => {
      const v = await chatInView();
      if (!current()) return;
      chatShown = v;
      paintChat();
    };
    const openChats = () => popOpen(chatBtn, "채팅 바꾸기", (box) => {
      const list = el("div", { class: "ac2-pop-list" }, el("div", { class: "ac2-help" }, "읽는 중..."));
      // the screen shown is drawn again for the chat chosen (null: the open chat)
      const go = (chat) => { popClose(); return leave(() => { showChat(chat); return draw(); }); };
      box.append(popHead("채팅 바꾸기"), list,
        el("div", { class: "ac2-pop-foot" }, el("button", { type: "button", class: "ac2-btn", on: { click: () => { popClose(); pick("chats"); } } }, "채팅 관리 (만들기, 잇기, 비교)")));
      (async () => {
        const [res, v] = await Promise.all([readChats(), chatInView()]);
        if (!box.isConnected) return;
        if (!res.ok) { list.replaceChildren(el("div", { class: "ac2-msg ac2-err" }, errText(res))); return; }
        const chats = (res.json.chats || []).filter((c) => c && c.chat_id);
        // the open chat without records yet is listed too
        if (v.open && !chats.some((c) => c.chat_id === v.open)) chats.unshift({ chat_id: v.open, char_name: "", chat_name: v.isOpen ? v.name : "", turns: 0, memories: { total: 0 } });
        list.replaceChildren(...nodes(
          !v.isOpen && v.open ? el("button", { type: "button", class: "ac2-pop-row", on: { click: () => go(null) } }, el("span", {}, el("b", {}, "지금 열린 채팅으로"), el("small", {}, "RisuAI에서 열어 둔 채팅을 다시 봐요")), iconSvg("back")) : null,
          ...chats.map((c) => el("button", { type: "button", class: "ac2-pop-row", "aria-current": String(c.chat_id === v.id),
            on: { click: () => go(c.chat_id === v.open ? null : { id: c.chat_id, name: chatTitle(c) }) } },
            el("span", {}, el("b", {}, c.chat_name || "채팅 " + String(c.chat_id).slice(0, 8)),
              el("small", {}, [c.char_name, "턴 " + (c.turns ?? 0), "기억 " + ((c.memories && c.memories.total) ?? 0)].filter(Boolean).join(", "))),
            c.chat_id === v.open ? tag("열린 채팅", "acc") : null)),
          chats.length ? null : el("div", { class: "ac2-help" }, "기록된 채팅이 없어요.")));
      })().catch(recordPluginError);
    });
    const pressedAttrs = (pressed) => ({ "aria-pressed": String(!!pressed), ...(pressed ? { "aria-current": "page" } : {}) });
    // a rail or bottom bar item: 설정 opens its part last shown; the item of
    // the screen shown does nothing (새로고침 reads it again), but 설정 on a
    // narrow screen opens the sheet of its parts, and closes it when open.
    // settingsMenu: while 설정 is drawn, its sheet (open) and the state as its
    // menu tells it: the button's dot and name, the line of 연결 (paint)
    let settingsMenu = null;
    const navButton = (k, label, icon, pressed) => {
      const btn = el("button", { type: "button", class: "ac2-v3-navbtn", ...pressedAttrs(pressed),
        on: { click: () => {
          if (k !== settingsTab) return pick(k);
          if (k === "settings" && settingsMenu && v3Narrow()) settingsMenu.open(btn);
          return undefined;
        } } }, iconSvg(icon), el("span", {}, label));
      return btn;
    };
    // moving inside the settings (a screen, a sub tab, the top refresh): asks
    // here first while the screen shown holds unsaved edits. 닫기 never asks.
    const leaveSlot = el("div", { class: "ac2-leave-slot" });
    clearLeave = () => leaveSlot.replaceChildren();
    const leave = (go) => {
      leaveSlot.replaceChildren();
      if (!screenDirty()) return go();
      const stay = el("button", { type: "button", class: "ac2-btn", on: { click: () => leaveSlot.replaceChildren() } }, "계속 편집");
      leaveSlot.replaceChildren(el("div", { class: "ac2-confirm", role: "group", "aria-label": "저장하지 않은 변경" }, el("span", { class: "ac2-say", role: "alert" }, LEAVE_TEXT),
        el("button", { type: "button", class: "ac2-btn ac2-danger", on: { click: () => {
          leaveSlot.replaceChildren();
          const left = dirtyCheck;
          setDirtyCheck(null);
          if (left && left.drop) left.drop();
          return go();
        } } }, "이동"), stay));
      stay.focus();
      return undefined;
    };
    screenLeave = leave;
    const pick = (k, before) => {
      popClose(); // before the question, which is drawn under a sheet
      return leave(() => {
        // 채팅 관리 opened from another screen (설정 too) goes back there
        const from = screenOf(settingsTab);
        if (k === "chats" && from !== "chats") chatsFrom = from;
        // 설정 asked for from another screen opens 자주 바꾸는 것 on a narrow screen
        if (k === "settings" && from !== "settings" && from !== "chats") settingsSectionMob = "";
        if (before) before();
        if (k === "memories" && (memorySub === "names" || memorySub === "body")) memorySub = "list";
        settingsTab = k;
        return draw();
      });
    };
    // < 뒤로: only on a screen opened from another (never on the five of the rail)
    let backTo = null;
    const back = el("button", { type: "button", class: "ac2-v3-back", "aria-label": "뒤로", on: { click: () => backTo && pick(backTo) } }, iconSvg("back"), el("span", {}, "뒤로"));
    back.hidden = true;
    // the top bar's search, one with the 기억 screen's box (v3Query): on that
    // screen the words are searched as they are typed; from another screen
    // Enter opens 기억 with them
    const searchBox = () => {
      const input = el("input", { type: "search", placeholder: "기억, 인물, 대화 찾기", "aria-label": "기억, 인물, 대화 찾기", enterkeyhint: "search" });
      input.value = v3Query;
      v3Finds.add(input);
      let timer = null;
      const onMemories = () => settingsTab === "memories" && !!v3FindSink && v3FindSink.alive();
      input.addEventListener("input", () => {
        clearTimeout(timer);
        if (!onMemories()) return;
        timer = setTimeout(() => { if (!onMemories()) return; v3SetQuery(input.value, input); v3FindSink.run(); }, 300);
      });
      input.addEventListener("keydown", (e) => {
        if (e.key !== "Enter" || e.isComposing) return;
        const q = input.value.trim();
        if (!q) return;
        e.preventDefault();
        clearTimeout(timer);
        if (onMemories()) { v3SetQuery(input.value, input); searchRow.hidden = true; v3FindSink.run(); return; }
        pick("memories", () => { v3SetQuery(input.value, input); memKindV3 = ""; memWhoV3 = null; memViewV3 = "stream"; memorySub = "list"; searchRow.hidden = true; });
      });
      return el("div", { class: "ac2-v3-search", role: "search" }, iconSvg("search"), input);
    };
    // narrow screens: the search opens as a row under the bar
    const searchRow = el("div", { class: "ac2-v3-searchrow" }, searchBox());
    searchRow.hidden = true;
    const searchToggle = el("button", { type: "button", class: "ac2-v3-icon ac2-v3-only-m", title: "찾기", "aria-label": "찾기", on: { click: () => {
      searchRow.hidden = !searchRow.hidden;
      if (!searchRow.hidden) { try { searchRow.querySelector("input").focus(); } catch (_) {} }
    } } }, iconSvg("search"));
    // the state as the chip last saw it; pressed, it shows what Go says of
    // making memories, embedding and saving the chat, and the way to fix it
    const STATUS_JUMP = { no_critic: ["모델 설정 열기", goModels], embedding_failed: ["모델 설정 열기", goModels], given_up: ["채팅 관리 열기", () => pick("chats")], offline: ["연결 설정 열기", () => pick("system")], legacy: ["업데이트 열기", () => pick("home")] };
    const statusOf = (state) => TOP_STATUS[state] || (state ? [CHIP_TEXT[state] || state, "warn"] : ["상태 확인 전", ""]);
    const statusBtn = el("button", { type: "button", class: "ac2-v3-status", "aria-haspopup": "dialog", "aria-expanded": "false", on: { click: () => openStatus() } });
    const drawStatus = (state) => {
      const [text, tone] = statusOf(state);
      statusBtn.setAttribute("data-tone", tone);
      statusBtn.setAttribute("title", text);
      statusBtn.setAttribute("aria-label", "상태: " + text);
      statusBtn.replaceChildren(el("i", { class: "ac2-sdot", "data-tone": tone || "mute", "aria-hidden": "true" }), el("span", {}, text));
      if (settingsMenu) settingsMenu.paint();
    };
    sideStatus = drawStatus;
    drawStatus(lastChipState);
    const openStatus = () => popOpen(statusBtn, "기억 상태", (box) => {
      const head = popHead(statusOf(lastChipState)[0]);
      const detail = el("div", {}, el("div", { class: "ac2-help" }, "읽는 중..."));
      const foot = el("div", { class: "ac2-pop-foot" });
      const drawFoot = (state, resend) => {
        const jump = Object.prototype.hasOwnProperty.call(STATUS_JUMP, state) ? STATUS_JUMP[state] : null;
        foot.replaceChildren(...nodes(
          jump ? el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: () => { popClose(); jump[1](); } } }, jump[0]) : null,
          resend ? el("button", { type: "button", class: "ac2-btn", on: { click: async () => { popClose(); await resendObservations(); refreshChip(); } } }, "대화 원문 지금 다시 보내기") : null,
          el("button", { type: "button", class: "ac2-btn", on: { click: () => { popClose(); pick("record"); } } }, "자세한 기록 보기")));
      };
      drawFoot(lastChipState, false);
      box.append(head, detail, foot);
      (async () => {
        const open = await currentChat();
        const [res, c] = await Promise.all([bridge(statusPath(open.id), { method: "GET" }), conn()]);
        if (!box.isConnected) return;
        const reply = runtimeView(res);
        if (!reply.ok) {
          const state = await downChip(reply);
          if (!box.isConnected) return;
          setChip(state, null);
          head.label.textContent = statusOf(state)[0];
          detail.replaceChildren(el("div", { class: state === "legacy" ? "ac2-help" : "ac2-msg ac2-err" }, errText(reply)), line("백엔드", c.url));
          return drawFoot(state, false);
        }
        const v = reply.json.status, g = v.generation, e = v.embedding, obs = observeFailureView(v.observation);
        setChip(v.chip, reply.json.memory);
        head.label.textContent = statusOf(v.chip)[0];
        detail.replaceChildren(...nodes(
          line("기억 만들기", !g.critic.provider ? "모델 없음" : g.chat.running || g.chat.waiting ? "만드는 중" : g.chat.retry_waiting ? "다시 시도 대기"
            : g.chat.given_up ? "만들지 못한 턴 " + g.chat.given_up + "개" : "정상"),
          line("기억을 만드는 모델", g.critic.provider ? g.critic.provider + ", " + g.critic.model : "없음"),
          line("임베딩", VECTOR_TEXT[e.state] || e.state || "미확인"),
          line("대화 원문 저장", obs ? "실패 " + obs.count + "회" + (obs.queued > 0 ? ", 대기 " + obs.queued + "건" : "") : "정상"),
          v.injection ? line("마지막으로 넣은 기억", v.injection.items + "개, " + clock(v.injection.at)) : null,
          line("백엔드", c.url),
          injectFailure ? el("div", { class: "ac2-msg ac2-err" }, "마지막 기억 요청이 실패해 기억 없이 보냈어요.") : null,
          g.last_error ? el("div", { class: "ac2-help" }, "마지막 오류: " + g.last_error) : null));
        return drawFoot(v.chip, !!obs && obs.queued > 0);
      })().catch(recordPluginError);
    });
    // 라이트 / 다크, kept on this device: at the foot of the rail, in the top bar on a narrow screen
    const themeBtn = el("button", { type: "button", class: "ac2-v3-navbtn" });
    const themeM = el("button", { type: "button", class: "ac2-v3-icon ac2-v3-only-m ac2-v3-theme-m" });
    const drawTheme = () => {
      const dark = uiTheme === "dark", label = dark ? "라이트 테마로" : "다크 테마로";
      themeBtn.replaceChildren(iconSvg(dark ? "sun" : "moon"), el("span", {}, dark ? "라이트" : "다크"));
      themeM.replaceChildren(iconSvg(dark ? "sun" : "moon"));
      for (const b of [themeBtn, themeM]) { b.setAttribute("title", label); b.setAttribute("aria-label", label); }
    };
    const flipTheme = async () => { await setTheme(uiTheme === "dark" ? "light" : "dark"); drawTheme(); if (themeSegSync) themeSegSync(uiTheme); };
    themeBtn.addEventListener("click", flipTheme);
    themeM.addEventListener("click", flipTheme);
    const drawNav = (screen) => {
      const at = SCREEN_NAV[screen];
      const items = () => NAV_ITEMS.map(([k, label, icon]) => navButton(k, label, icon, k === at));
      rail.replaceChildren(...items());
      bottom.replaceChildren(...items());
      // 설정 holds its own menu: no strip under the top bar
      subNavBar.hidden = true;
      // < 뒤로: never on the five screens of the rail
      backTo = screen === "record" || screen === "fix" ? "home" : screen === "chats" && chatsFrom ? chatsFrom : null;
      back.hidden = !backTo;
      topBar.setAttribute("data-back", String(!!backTo));
    };
    // a screen's own part: the tabs that guard their late answers with
    // settingsRender read the part they were drawn in
    const part = (current) => { const d = el("div", { class: "ac2-section" }); d.screenCurrent = current; return d; };
    const subNav = (subs, value, onPick, label) => el("nav", { class: "ac2-sub", "aria-label": label },
      ...subs.map(([k, text]) => el("button", { type: "button", class: "ac2-subtab", "aria-pressed": String(k === value), on: { click: () => onPick(k) } }, text)));
    const SCREENS = {
      home: (pane, current) => homeTab(pane, current, readStory),
      record: (pane) => turnTab(pane),
      fix: (pane, current) => fixTab(pane, current),
      // 채팅 관리: the open chat's card holds 지난 대화로 기억 만들기 and HypaMemory
      chats: (pane, current, choose) => {
        const list = part(current);
        pane.append(list);
        return chatsTab(list, choose);
      },
      memories: (pane, current) => memoriesV3(pane, current),
      // 인물: the names and their profiles, the graph, the body and the names' upkeep, as four pills
      people: async (pane, current) => {
        const msg = msgBox();
        const v = await chatInView();
        if (!current()) return;
        if (!v.id) { pane.append(msg.node); return msg.show(ERR_TEXT.chat_required, false); }
        const story = readStory();
        const holder = part(current);
        const seg = el("div", { class: "ac2-v3-seg", role: "group", "aria-label": "인물 갈래" });
        const go = (k) => {
          stopLoading(); // each part is drawn at once and reads on its own
          popClose();
          peopleSub = k;
          seg.replaceChildren(...PEOPLE_SUBS.map(([key, text]) => el("button", { type: "button", "aria-pressed": String(key === k),
            on: { click: () => (key === peopleSub ? undefined : leave(() => go(key))) } }, text)));
          // leaving 관계도 takes its SVG out of the page with the part
          holder.replaceChildren(k === "names" ? memoryNamesBox(v.id) : k === "body" ? memoryBodyBox(v.id)
            : k === "graph" ? graphView(v.id, (r) => openMemoryJump(r, v.id)) : peopleListV3(v.id, (next) => leave(() => go(next)), story));
        };
        pane.append(el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, "인물"))), seg, holder);
        go(PEOPLE_SUBS.some(([key]) => key === peopleSub) ? peopleSub : "list");
        const snap = await story;
        if (current() && snap?.ok && snap.json?.awareness_views_enabled === true) {
          const roles = spoilerRoleBox(v.id, current, draw);
          pane.replaceChildren(pane.children[0], roles, seg, holder);
        }
      },
      timeline: (pane) => worldlineTab(pane, null, readStory),
      // 설정: its eight parts in a menu beside the part shown (from 900px); on a
      // narrow screen a button names the part and opens the same menu in a
      // sheet. Both are drawn and the style sheet shows one, so a turned or
      // resized screen needs no new draw.
      settings: async (pane, current) => {
        const at = v3Narrow() ? (settingsSectionMob || "often") : settingsSection;
        const sec = SETTINGS_SECTIONS.find(([k]) => k === at) || SETTINGS_SECTIONS[0];
        const key = sec[0];
        settingsSection = settingsSectionMob = key; // the same part when drawn again at the other width
        // another part: asked first while this one holds unsaved edits, then drawn as a screen is
        const toSection = (k) => leave(() => {
          settingsSection = settingsSectionMob = k;
          try { if (typeof window !== "undefined") window.scrollTo(0, 0); } catch (_) {}
          return draw();
        });
        const linkNote = (ok) => (lastChipState === "legacy" ? "연결됨, 백엔드 업데이트 필요" : ok ? "연결됨" : "연결되지 않았어요");
        // the line under each name, one text for the side menu and the sheet
        const notes = new Map(SETTINGS_SECTIONS.map(([k, , , note]) => [k, note]));
        notes.set("chats", "지난 대화로 만들기, 잇기, 비교");
        notes.set("care", "플러그인 " + PLUGIN_VERSION + ", 업데이트와 정비");
        notes.set("view", uiTheme === "dark" ? "어둡게" : "밝게");
        if (lastChipState) notes.set("link", linkNote(lastChipState !== "offline"));
        // the menu in its four groups. go(k): a name was pressed; mark: the
        // icon beside the part shown. write(k) puts notes' text on its row.
        const buildMenu = (go, mark) => {
          const rows = new Map();
          const write = (k) => {
            const r = rows.get(k);
            r.small.textContent = notes.get(k);
            r.btn.setAttribute("title", r.label + " — " + notes.get(k));
          };
          const row = (k, label, icon) => {
            const on = k === key, small = el("small", {}), tail = k === "chats" ? "next" : on ? mark : "";
            const btn = el("button", { type: "button", class: "ac2-v3-setitem", ...(on ? { "aria-current": "page" } : {}), on: { click: () => go(k) } },
              iconSvg(icon), el("span", {}, el("b", {}, label), small), tail ? iconSvg(tail) : null);
            rows.set(k, { btn, small, label });
            write(k);
            return btn;
          };
          const sep = () => el("div", { class: "ac2-v3-setsep", role: "separator" });
          const group = (text) => el("div", { class: "ac2-v3-setgrp", "aria-hidden": "true" }, text);
          const parts = (...keys) => SETTINGS_SECTIONS.filter(([k]) => keys.includes(k)).map(([k, label, icon]) => row(k, label, icon));
          const node = el("nav", { class: "ac2-v3-setmenu", "aria-label": "설정 갈래" },
            ...parts("often"),
            sep(), group("기억과 답"), ...parts("models", "pick", "help", "amount"),
            sep(), group("앱"), ...parts("view", "link", "care"),
            sep(), row("chats", "채팅 관리", "chats"));
          return { node, write, shown: rows.get(key).btn };
        };
        const side = buildMenu((k) => (k === key ? undefined : k === "chats" ? pick("chats") : toSection(k)), "");
        let sheet = null, sheetBox = null; // the menu in the sheet, while it is open
        const setNote = (k, text) => {
          notes.set(k, text);
          side.write(k);
          if (sheet) sheet.write(k);
        };
        const openSheet = (anchor) => {
          if (popShown && popShown.box === sheetBox) return popClose(); // open already, from either button
          // a field being typed in lets go first, so the phone's keyboard is away
          try { if (document.activeElement && typeof document.activeElement.blur === "function") document.activeElement.blur(); } catch (_) {}
          popOpen(anchor, "설정 이동", (box) => {
            sheetBox = box;
            box.classList.toggle("ac2-pop-sheet", true);
            popShown.bg.classList.toggle("ac2-sheet-dim", true);
            // the bottom bar's height as drawn (a larger system font makes it taller); 0 while it is not shown
            try {
              const bh = bottom.getBoundingClientRect().height;
              if (bh > 0) for (const n of [box, popShown.bg]) n.setAttribute("style", [n.getAttribute("style"), "--ac2-bot:" + Math.ceil(bh) + "px"].filter(Boolean).join(";"));
            } catch (_) { /* the style sheet's own height */ }
            // closed before anything else: the leave question is drawn under a sheet
            sheet = buildMenu((k) => {
              popClose(k === key);
              return k === key ? undefined : k === "chats" ? pick("chats") : toSection(k);
            }, "check");
            box.append(popHead("설정 이동"), sheet.node);
          }, (dismissed) => {
            sheet = null; sheetBox = null;
            pickBtn.setAttribute("aria-expanded", "false");
            // the one of the two shown at the width now, not at the width it was opened at
            if (dismissed) { try { (v3Narrow() ? pickBtn : side.shown).focus(); } catch (_) {} }
          });
          pickBtn.setAttribute("aria-expanded", "true"); // from the bottom bar's 설정 too
          return undefined;
        };
        const pickName = el("span", {});
        const pickBtn = el("button", { type: "button", class: "ac2-v3-setpick", "aria-haspopup": "dialog", "aria-expanded": "false",
          on: { click: () => openSheet(pickBtn) } }, pickName, iconSvg("down"));
        const paintPick = () => {
          const warn = lastChipState === "offline" || lastChipState === "legacy";
          pickName.replaceChildren(...nodes(iconSvg(sec[2]), el("span", {}, sec[1]), warn ? el("i", { class: "ac2-v3-setpick-dot", "aria-hidden": "true" }) : null));
          pickBtn.setAttribute("aria-label", "설정 항목 선택, 현재 " + sec[1] + (warn ? ", 연결 확인 필요" : ""));
          if (lastChipState) setNote("link", linkNote(lastChipState !== "offline"));
        };
        paintPick();
        let linkGen = 0; // how many times the chip has told its state since this draw
        settingsMenu = { open: openSheet, paint: () => { linkGen++; paintPick(); } };
        const holder = part(current);
        const extra = el("div", { class: "ac2-section" }); // what a part shows under its form (kept when the form is drawn again)
        const head = el("div", { class: "ac2-v3-pagehead" }, el("div", {}, el("h1", {}, sec[1])));
        pane.append(el("div", { class: "ac2-v3-set" }, el("aside", { class: "ac2-v3-setside" }, side.node),
          el("div", { class: "ac2-v3-setmain" }, pickBtn, head, holder, extra)));
        // the lines under the names, from one read of the saved settings
        const genAtRead = linkGen;
        const snapshot = storySnapshot = settingsView();
        snapshot.then((snap) => {
          if (!current()) return;
          // a state told while this was read is the newer one, whichever way it went
          if (linkGen === genAtRead) setNote("link", linkNote(lastChipState === "offline" ? false : snap.ok));
          if (!snap.ok || !snap.json) return;
          for (const [k, text] of Object.entries(settingsNotes(snap.json))) if (notes.has(k) && text) setNote(k, text);
        }).catch(recordPluginError);
        const jump = (label, k) => el("button", { type: "button", class: "ac2-v3-setitem", on: { click: () => toSection(k) } },
          iconSvg((SETTINGS_SECTIONS.find(([x]) => x === k) || [])[2] || "next"), el("span", {}, el("b", {}, (SETTINGS_SECTIONS.find(([x]) => x === k) || [])[1] || k), el("small", {}, label)), iconSvg("next"));
        if (key === "models") {
          // the publisher has its own part (답 도와주기), so it is not drawn here
          holder.noNarrative = true;
          extra.append(el("nav", { class: "ac2-v3-setmenu ac2-v3-setjumps", "aria-label": "다른 모델 설정" },
            jump("전처리 AI와 판정 모델은 여기서 정해요", "pick"), jump("출판사 AI(서사 가이드, 입력 다듬기)는 여기서 정해요", "help")));
          return modelsTab(holder);
        }
        if (key === "pick") return prepTab(holder);
        if (key === "help") {
          const box = await narrativeBox();
          if (!current()) return undefined;
          box.screenCurrent = current;
          holder.append(box);
          // the box draws itself again after a save: the question follows the part that holds it
          setDirtyCheck(holder, () => !!(box.dirty && box.dirty()));
          return undefined;
        }
        if (key === "amount") return budgetTab(holder);
        if (key === "view") return settingsScreenV3(holder, { drawTheme, snapshot, current, changed: (field, enabled) => {
          storySnapshot = Promise.resolve(storySnapshot).then((latest) => ({ ok: true, json: { ...(latest?.ok ? latest.json : null), [field]: enabled } }));
        } });
        if (key === "link") {
          const conn0 = part(current);
          // the diagram first while the backend answers; while it does not, the
          // address and token come first. Only the diagram moves, so a field
          // being typed in keeps its focus.
          const above = el("div"), below = el("div");
          const place = (off) => { (off ? below : above).replaceChildren(diagram); above.hidden = off; below.hidden = !off; };
          const diagram = systemDiagram((ok) => { if (current()) place(!ok); });
          place(lastChipState === "offline");
          holder.append(above, conn0, below);
          stopLoading(); // the screen is there: nothing more to say under it
          return connTab(conn0, () => { if (current()) { storySnapshot = null; diagram.recheck(); } });
        }
        if (key === "care") {
          const upd = part(current);
          // 채팅 관리 is a screen of its own, not one of 설정's parts
          holder.append(upd, careNowV3(current, (k) => (k === "chats" ? pick("chats") : toSection(k))), storageCleanupBox(), maintenanceBox(null, { hud: false, between: diagnosticsBox() }));
          return updateTab(upd);
        }
        return settingsOftenV3(holder, current, { toSection, drawTheme });
      },
    };
    const draw = async () => {
      if (opening !== settingsOpening) return;
      const generation = ++settingsGeneration;
      const current = () => generation === settingsGeneration;
      // the earlier tab keys open the screen that holds them now
      if (settingsTab === "memories" && (memorySub === "names" || memorySub === "body" || memorySub === "graph")) { peopleSub = memorySub; memorySub = "list"; settingsTab = "people"; }
      // the earlier parts of 설정 (system, conn, update, models, prep, delivery, budget) open the part that holds them now
      if (Object.prototype.hasOwnProperty.call(SETTINGS_ROUTE, settingsTab)) { settingsSection = settingsSectionMob = SETTINGS_ROUTE[settingsTab]; settingsAsked = true; }
      const screen = screenOf(settingsTab);
      settingsTab = screen;
      // 설정 opened while the backend does not answer starts at 연결, unless a part was asked for
      // (and at 관리, which holds the updater, while the backend is a 1.x)
      if (screen === "settings" && drawnScreen !== "settings" && !settingsAsked && ["offline", "legacy"].includes(lastChipState)) settingsSection = settingsSectionMob = lastChipState === "legacy" ? "care" : "link";
      settingsAsked = false;
      if (!SETTINGS_SECTIONS.some(([k]) => k === settingsSection)) settingsSection = "often";
      themeSegSync = null;
      settingsMenu = null;
      dashboardRuntime = null;
      stopLoading(); // the screen left
      cacheMonWatch(null);
      stopConnCheck();
      popClose();
      leaveSlot.replaceChildren();
      setDirtyCheck(null);
      drawNav(screen);
      title.textContent = SCREEN_LABEL[screen];
      // another screen starts from its top; the same one read again stays where it was
      if (screen !== drawnScreen) { drawnScreen = screen; try { if (typeof window !== "undefined") window.scrollTo(0, 0); } catch (_) {} }
      // each draw fills its own pane, so a slow earlier screen's late answer
      // lands in its detached pane instead of the screen now shown
      const pane = el("div", { class: "ac2-section" });
      pane.screenCurrent = current;
      body.replaceChildren(pane);
      // a slow read says so, beside the pane; gone once the screen is drawn
      const endLoading = startLoading(body, current);
      try {
        await drawChat(current);
        if (!current()) return;
        // a chat chosen in the chats screen opens its memories
        const choose = (chat) => { showChat(chat); settingsTab = "memories"; if (memorySub === "names" || memorySub === "body") memorySub = "list"; draw(); };
        await SCREENS[screen](pane, current, choose);
      } finally {
        endLoading(); // a newer read's notice is its own
      }
    };
    let drawnScreen = "";
    await loadTheme();
    if (opening !== settingsOpening) return; // opened again while the theme was read
    screenGo = pick;
    drawTheme();
    const reload = el("button", { type: "button", class: "ac2-v3-icon", title: "새로고침", "aria-label": "새로고침", on: { click: () => leave(() => { storySnapshot = null; readChats().catch(recordPluginError); return draw(); }) } }, iconSvg("refresh"));
    // 닫기 never asks: what the screen was doing ends with it
    const close = el("button", { type: "button", class: "ac2-v3-icon", title: "닫기", "aria-label": "닫기", on: { click: () => {
      dashboardRuntime = null; settingsOpening++; settingsGeneration++; stopLoading(); cacheMonWatch(null); stopConnCheck(); leaveSlot.replaceChildren(); popClose(); toastClear(); settingsVisible(false);
      settingsMenu = null; sideStatus = () => {}; // a later state writes nothing on the closed page
      return api.hideContainer();
    } } }, iconSvg("close"));
    const topBar = el("header", { class: "ac2-top-bar", "data-back": "false" }, back, chatBtn, title, el("span", { class: "ac2-v3-gap" }), searchBox(), statusBtn, searchToggle, themeM, reload, close);
    document.body.replaceChildren(el("div", { class: "ac2-wrap" }, el("div", { class: "ac2-shell" },
      el("aside", { class: "ac2-v3-rail" }, el("div", { class: "ac2-v3-logo", title: "Archive Center 2", "aria-hidden": "true" }, iconSvg("bookmark")), rail, el("div", { class: "ac2-v3-railfoot" }, themeBtn)),
      el("div", { class: "ac2-mainarea" },
        // kept in view while the screen scrolls: the bar, the search row of a
        // narrow screen, the parts of 설정 and the leave question
        el("div", { class: "ac2-top-wrap" }, topBar, searchRow, subNavBar, leaveSlot),
        writeBar, el("main", { class: "ac2-content" }, body)),
      bottom)));
    // each chat's name and character, for the top bar
    readChats().catch(recordPluginError);
    // a failure told in a screen this opening replaced is told again here
    if (!writing && writeFailure && !failureHome.isConnected) showWrite(writeFailure, false);
    await api.showContainer("fullscreen");
    settingsVisible(true);
    await draw();
  }

  await register("settings", () => api.registerSetting("Archive Center 2", openSettings, "", "none", "ac2-settings"), () => {});
  await register("chip", () => {}, () => { if (chipTimer) clearTimeout(chipTimer); chipTimer = null; stopLoading(); stopConnCheck(); });
  // Turn HUD (U6): started here, stopped on unload by its own owner.
  hudStart();

  try { runtime = await api.getRuntimeInfo(); } catch (e) { recordPluginError(e); runtime = { error: String(e) }; }
  const health = await bridge("/version", { method: "GET" });
  const loadCoords = await coords();
  const loadPending = { list: [], byKey: new Map() };
  const loadChat = await chatSnapshot(loadCoords.character_index, loadCoords.chat_index, loadPending, await captureText());
  await record("load", { runtime, backend_version: health, coords: loadCoords, stored_chat: loadChat }, loadPending);
  if (loadChat && loadChat.chat_id) await hudSee(loadChat.chat_id);
  if (!runtimeChat) refreshChip(); // the chip for the chat open at load
  // 1.10 host relay: polls only when a role uses the RisuAI host and the host
  // has runLLMModel (otherwise not even the settings are read)
  if (relayAvailable()) relayRefresh().catch(recordPluginError);
})();
