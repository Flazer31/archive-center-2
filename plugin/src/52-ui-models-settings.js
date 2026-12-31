  // onConnected: told each time a check succeeds
  async function connTab(body, onConnected) {
    const current = settingsRender(body);
    const c = await conn();
    if (!current()) return;
    const url = el("input", { id: "ac2-url", value: c.url, autocomplete: "off", "aria-label": "백엔드 주소" });
    const token = el("input", { id: "ac2-token", type: "password", value: c.token, autocomplete: "off", "aria-label": "접속 토큰" });
    const status = msgBox();
    // shown beside a check that worked, gone while another runs
    const nextStep = sbtn("다음: 평론가 설정", () => goModels(), "ac2-primary");
    nextStep.hidden = true;
    const addresses = el("div", { class: "ac2-help" });
    // Check the saved origin automatically. A new origin needs an explicit test.
    let asked = 0;
    let typing = null;
    // the address and token in use, which the unsaved-edit question compares with
    const formConn = (next) => JSON.stringify([String(next.url || "").trim().replace(/\/+$/, ""), String(next.token || "").trim()]);
    let savedConn = formConn(c);
    const keepConn = async (next) => { const kept = await saveConn(next); savedConn = formConn(next); return kept; };
    const stopTyping = () => { clearTimeout(typing); typing = null; };
    stopConnCheck = () => { asked++; stopTyping(); };
    const originOf = (value) => {
      try { return new URL(value.trim()).origin; } catch (_) { return ""; }
    };
    const check = async (explicit = false) => {
      stopTyping();
      const mine = ++asked;
      status.clear();
      nextStep.hidden = true;
      addresses.textContent = "";
      const next = { url: url.value.trim().replace(/\/+$/, ""), token: token.value.trim() };
      if (!next.url) return status.show("백엔드 주소를 넣어 주세요.", false);
      const origin = originOf(next.url);
      const savedOrigin = originOf((await conn()).url);
      if (mine !== asked) return;
      if (!origin || origin === "null") return status.show("백엔드 주소를 확인해 주세요.", false);
      if (!explicit && origin !== savedOrigin) return status.show("새 주소로 접속하려면 연결 시험을 눌러 주세요.", false);
      // an empty token is tried too: the backend may have its check off
      let res = await bridge("/version", { method: "GET" }, next);
      if (mine !== asked) return;
      let assigned = false;
      let assignmentKept = false;
      if (!next.token && res.code === "token_required") {
        const claim = await bridge("/settings/token/claim", { method: "POST", body: "{}" }, next);
        if (!claim.ok) {
          if (mine !== asked) return;
          if (claim.code === "token_claim_closed") {
            const info = claim.json || {};
            return status.show("첫 토큰이 이미 다른 연결에 할당됐어요. 할당 시각: " + (info.claimed_at ? new Date(info.claimed_at).toLocaleString() : "기록 없음")
              + ", 요청 주소: " + (info.address || "기록 없음")
              + ". 백엔드 PC의 데이터 폴더 token.txt를 확인해 주세요. token.txt를 지우고 백엔드를 다시 켜면 새 토큰이 만들어지고 첫 할당이 다시 열려요.", false);
          }
          return status.show(errText(claim), false);
        }
        if (claim.json && claim.json.token) {
          if (originOf(url.value) !== origin) return;
          next.token = String(claim.json.token);
          // Keep a one-time assignment as soon as it arrives, using the
          // existing shared plugin storage and device-local connection path.
          assignmentKept = await keepConn(next);
          assigned = true;
          if (mine === asked || (!token.value.trim() && originOf(url.value) === origin)) token.value = next.token;
        }
        if (mine !== asked) return;
        res = await bridge("/version", { method: "GET" }, next);
      }
      if (mine !== asked) return; // a newer value is being checked
      if (!res.ok) return status.show(errText(res), false);
      const was = await conn();
      if (mine !== asked) return;
      const kept = assigned ? assignmentKept : was.url === next.url && was.token === next.token ? true : await keepConn(next);
      if (mine === asked) savedConn = formConn(next); // in use, whether or not it was new
      const ready = await bridge("/ready", { method: "GET" }, next);
      if (mine !== asked) return;
      if (!ready.ok) return status.show(errText(ready), false);
      const ver = res.json && res.json.version ? res.json.version : "";
      addresses.textContent = res.json && res.json.connection ? res.json.connection.remote_hint || "" : "";
      if (kept) status.show("연결됨, " + ver, true);
      else status.show("연결됨, " + ver + ", 이 기기에 저장하지 못했어요. 다시 열면 이전 주소와 토큰으로 돌아갑니다.", false);
      nextStep.hidden = false;
      if (current()) clearLeave();
      loadTokenInfo();
      if (onConnected) onConnected();
    };
    for (const i of [url, token]) i.addEventListener("input", () => {
      asked++;
      nextStep.hidden = true; // it was about the values checked before
      stopTyping();
      // a form no longer shown is never checked (nor its values kept)
      typing = setTimeout(() => (url.isConnected === false || !current() ? undefined : check()), 800);
    });
    const tokenInfo = el("div", { class: "ac2-help" }, "연결하면 토큰 정보가 여기에 나와요.");
    const rotateMsg = msgBox();
    const rotateArea = el("div", { class: "ac2-row" });
    // the token check can be turned off (on by default)
    const useTok = el("input", { type: "checkbox", id: "ac2-tokcheck", class: "ac2-check" });
    const useMsg = msgBox();
    // the choice as the backend has it, and the ones being sent now
    let savedUseTok = false, sendingUseTok = 0;
    async function loadTokenInfo() {
      const res = await bridge("/settings/token", { method: "GET" });
      if (!res.ok || !res.json) return;
      tokenInfo.textContent = "끝 4자리 " + res.json.last4 + ", 만든 때 " + new Date(res.json.created_at).toLocaleString();
      if (sendingUseTok) return; // the choice just made is newer than this answer
      savedUseTok = useTok.checked = res.json.checked !== false;
    }
    useTok.addEventListener("change", async () => {
      useMsg.clear();
      const on = useTok.checked;
      let res;
      sendingUseTok++;
      try { res = await bridge("/settings/token/check", { method: "POST", body: JSON.stringify({ checked: on }) }); } finally { sendingUseTok--; }
      if (!res.ok) { useTok.checked = !on; return useMsg.show(errText(res), false); }
      savedUseTok = on;
      if (!on) return useMsg.show("토큰 확인을 껐어요. 이제 토큰 없이도 접속돼요. 백엔드를 이 기기 밖에서 받게 해 두었다면 같은 망의 다른 기기도 접속할 수 있어요.", true);
      // turned on: this device keeps the token the backend checks from now
      const cur = await conn();
      const nu = String(res.json.token || "");
      const kept = await keepConn({ url: cur.url, token: nu });
      token.value = nu;
      useMsg.show(kept ? "토큰 확인을 켰어요. 토큰을 저장했어요. 같은 PocketRisu 서버를 쓰는 다른 기기도 이 토큰으로 접속돼요. 따로 쓰는 RisuAI에는 토큰을 넣어야 해요."
        : "토큰 확인을 켰지만 이 기기에 토큰을 저장하지 못했어요. 백엔드 시작 창에 표시된 데이터 폴더의 token.txt에 있는 토큰을 넣어 주세요.", kept);
    });
    const askRotate = () => {
      rotateArea.replaceChildren(
        el("span", { class: "ac2-help", style: "flex:1 1 200px;min-width:0;max-width:100%" }, "새로 만들면 지금 토큰은 바로 쓸 수 없어요. 다른 기기에는 새 토큰을 다시 넣어야 해요."),
        el("button", { class: "ac2-btn ac2-danger", on: { click: doRotate } }, "새로 만들기"),
        el("button", { class: "ac2-btn", on: { click: () => rotateArea.replaceChildren(rotateBtn) } }, "취소"));
    };
    const doRotate = async () => {
      const res = await bridge("/settings/token/rotate", { method: "POST", body: "{}" });
      rotateArea.replaceChildren(rotateBtn);
      if (!res.ok || !res.json || !res.json.token) return rotateMsg.show(errText(res), false);
      const cur = await conn();
      const nu = String(res.json.token);
      // the new token takes effect here only once the backend accepts it as
      // the token it keeps
      const probe = await bridge("/settings/token", { method: "GET" }, { url: cur.url, token: nu });
      if (!probe.ok || !probe.json || probe.json.last4 !== nu.slice(-4)) {
        return rotateMsg.show("새 토큰이 백엔드에 저장된 토큰과 맞는지 확인하지 못했어요. 백엔드 시작 창에 표시된 데이터 폴더의 token.txt에 있는 토큰을 직접 넣어 주세요.", false);
      }
      const kept = await keepConn({ url: cur.url, token: nu });
      token.value = nu;
      if (kept) rotateMsg.show("새 토큰을 확인하고 저장했어요. 같은 PocketRisu 서버를 쓰는 다른 기기도 새 토큰을 써요.", true);
      else rotateMsg.show("새 토큰을 확인했지만 이 기기에 저장하지 못했어요. 창을 닫기 전에 반드시 복사해 두세요.", false);
      showTokenOnce(nu);
      loadTokenInfo();
    };
    // The new token is shown this once, to copy to the other devices; after closing, the screen never
    // shows it again (token.txt in the shared data directory still has it).
    function showTokenOnce(value) {
      const field = el("input", { class: "ac2-tokfield", readonly: "readonly", value, "aria-label": "새 접속 토큰" });
      const note = el("div", { class: "ac2-help" },
        el("strong", {}, "지금 반드시 복사하세요. "),
        "이 토큰은 이번 한 번만 보여요. 다른 기기의 연결 및 시스템 화면에 붙여 넣고, 다른 사람이 볼 수 없는 곳에 보관하세요. 창을 닫으면 다시 보이지 않아요.");
      const copied = el("div", { class: "ac2-msg ac2-ok", role: "status" });
      copied.hidden = true;
      const copy = async () => {
        field.focus();
        field.select();
        let ok = false;
        try { await navigator.clipboard.writeText(value); ok = true; } catch (_) {
          try { ok = document.execCommand("copy"); } catch (_) { ok = false; }
        }
        copied.textContent = ok ? "복사했어요." : "자동 복사가 막혀 있어요. 선택된 토큰을 길게 눌러 복사해 주세요.";
        copied.className = "ac2-msg " + (ok ? "ac2-ok" : "ac2-err");
        copied.hidden = false;
      };
      const close = () => { field.value = ""; overlay.remove(); };
      const overlay = el("div", { class: "ac2-overlay", role: "dialog", "aria-modal": "true", "aria-label": "새 접속 토큰" },
        el("div", { class: "ac2-dialog" },
          el("div", { class: "ac2-dhead" }, el("div", { class: "ac2-label" }, "새 접속 토큰"), el("button", { class: "ac2-x", "aria-label": "닫기", on: { click: close } }, "×")),
          field, note,
          el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: copy } }, "복사")),
          copied));
      document.body.append(overlay);
      field.select();
    }
    const rotateBtn = el("button", { class: "ac2-btn ac2-danger", on: { click: askRotate } }, "토큰 새로 만들기");
    rotateArea.append(rotateBtn);
    body.append(
      el("div", { class: "ac2-box" },
        el("label", { class: "ac2-label", for: "ac2-url" }, "이 기기에서 백엔드에 접속할 주소"), url,
        el("label", { class: "ac2-label", for: "ac2-token" }, "접속 토큰"),
        token,
        el("div", { class: "ac2-acts" }, sbtn("연결 시험", () => check(true))),
        el("div", { class: "ac2-acts" }, status.node, nextStep),
        addresses,
        el("div", { class: "ac2-help" }, "백엔드가 토큰을 처음 만든 뒤 첫 연결에는 토큰을 자동으로 받아 저장해요. 토큰은 백엔드 창과 데이터 폴더 token.txt에서도 확인할 수 있고, 여기에 직접 붙여 넣어도 연결됩니다. 토큰 사용이 켜져 있으면 받을 주소가 ‘이 기기만’이어도 모든 요청에서 토큰을 확인합니다. 주소는 기기마다 따로 저장돼요. 토큰은 플러그인 저장소에 저장돼서, 같은 PocketRisu 서버를 쓰는 기기라면 한 번만 넣으면 돼요.")),
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "백엔드 토큰"),
        el("label", { class: "ac2-chip", for: "ac2-tokcheck" }, useTok, "접속 토큰 사용"),
        el("div", { class: "ac2-help" }, "끄면 토큰 없이도 접속돼요. 처음에는 켜져 있어요."), useMsg.node,
        tokenInfo, rotateArea, rotateMsg.node));
    // left after the question: a delayed or running check ends with it
    setDirtyCheck(body, () => formConn({ url: url.value, token: token.value }) !== savedConn || (!sendingUseTok && !!useTok.checked !== savedUseTok),
      () => { asked++; stopTyping(); });
    check();
  }

  async function settingsView() {
    return bridge("/v2/settings", { method: "GET" });
  }
  async function storySettingsBox(snapshot, current, changed) {
    const snap = await snapshot;
    if (!current()) return null;
    const note = msgBox();
    const options = [
      ["props_enabled", "props", "극중 소품 원문함", "꺼도 저장된 소품은 지워지지 않아요."],
      ["awareness_views_enabled", "awareness", "인지 조회 \u00b7 배역 스포일러 가림", "꺼도 저장된 배역 설정은 지워지지 않아요."],
    ];
    const switches = options.map(([key, route, label, help]) => {
      const enabled = snap.ok && snap.json && snap.json[key];
      const field = toggle("ac2-" + key, label, enabled === true, async (next) => {
        if (writing) { note.show(BUSY_TEXT, false); return false; }
        button.disabled = true;
        note.clear();
        try {
          const r = await oneWrite(() => bridge("/v2/" + route + "/settings", { method: "POST", body: JSON.stringify({ enabled: next }) }), null, note.node);
          if (!r.ok) { note.show(errText(r), false); return false; }
          changed(key, r.json.enabled === true);
          return r.json.enabled === next;
        } catch (_) {
          note.show("설정을 저장하지 못했어요.", false);
          return false;
        } finally { button.disabled = false; }
      });
      const button = field.children[1];
      button.disabled = typeof enabled !== "boolean";
      return el("div", { class: "ac2-field" }, field, setHelp(help));
    });
    if (!snap.ok) note.show(errText(snap), false);
    else if (options.every(([key]) => typeof snap.json?.[key] !== "boolean")) note.show("이 백엔드는 소품 원문함과 인지 조회 설정을 지원하지 않아요.", false);
    return sb1("이야기 보기", "", ...switches, note.node);
  }
  function settingsPart(res, key) {
    return res.ok ? { ...res, json: res.json[key] } : res;
  }
  function roleSettings(snapshot, id, model) {
    const role = (snapshot.role_list || []).find((r) => r.id === id) || {};
    return { ...model, has_key: !!role.has_key, key_set: !!role.has_key, key_last4: role.key_last4 || "" };
  }
  // the placement diagram's memory block (0 system, 1 lorebook, 2 past chat,
  // 3 latest input) and what each placement means for the cache
  const PLACE_AT = { after_first_system: 1, auto: 3, after_anchor_marker: 3, after_last_cache_point: 3, before_latest_user: 3, end: 4 };
  const PLACE_NOTE = {
    auto: "앵커 마커가 있으면 그 메시지 뒤, 없으면 최신 사용자 입력 앞에 넣어요.",
    before_latest_user: "최신 사용자 입력 바로 앞에 넣어요. 그 앞부분은 매 턴 같아 캐시에 남기 쉬워요.",
    after_anchor_marker: "앵커 마커가 든 마지막 메시지 뒤에 넣어요. 마커가 앞쪽에 있을수록 매 턴 바뀌는 구간이 길어져요.",
    after_last_cache_point: "요청의 마지막 캐시 지점 뒤에 넣어요. 캐시 지점 앞은 그대로 남아요.",
    after_first_system: "첫 system 메시지 뒤에 넣어요. 기억은 매 턴 바뀌므로 그 뒤 전체가 매 턴 바뀌는 구간이 돼요.",
    end: "요청 메시지 끝에 넣어요. 최신 입력까지 앞부분에 들어가요.",
  };
  const TRANSPORT_CARD = { text: ["file", "텍스트 블록", "기억을 글로 넣어요 (기본)"], google_pdf: ["layers", "Google PDF 첨부", "최신 사용자 메시지에 PDF로 붙여요"],
    llm_gateway_pdf: ["link", "OpenAI 호환 PDF", "LLM Gateway 등에 PDF로 보내요"], provider_manager_pdf: ["turn", "Yumi 실험 전달", "PDF 생성을 Yumi에 맡겨요"] };
  const secondsText = (s) => (s >= 60 ? Math.floor(s / 60) + "분" + (Math.round(s % 60) ? " " + Math.round(s % 60) + "초" : "") : Math.round(s) + "초");
  async function budgetTab(body) {
    const current = settingsRender(body);
    const status = msgBox();
    const mem = el("input", { id: "ac2-mem", type: "number", min: "0", step: "100", "aria-label": "기억 예산" });
    const sec = el("input", { id: "ac2-sec", type: "number", min: "0", step: "100", "aria-label": "비밀 예산" });
    const bodyBudget = el("input", { id: "ac2-body-chars", type: "number", min: "0", step: "100", "aria-label": "신체 상태 예산" });
    const tendencyBudget = el("input", { id: "ac2-tendency-chars", type: "number", min: "0", step: "100", "aria-label": "몸 변화 성향 예산" });
    const placement = el("select", { id: "ac2-placement", "aria-label": "기억 주입 위치" });
    const transport = el("select", { id: "ac2-transport", "aria-label": "기억 전달 방식" });
    const transportLabels = { text: "텍스트 (기본)", google_pdf: "Google 직접 연결 PDF", llm_gateway_pdf: "OpenAI 호환 PDF (LLM Gateway 등)", provider_manager_pdf: "Yumi Provider PDF (실험)" };
    let policy, ttlPolicy;
    const anchor = el("input", { id: "ac2-anchor", "aria-label": "앵커 마커", placeholder: "<ARCHIVE_CENTER_MEMORY_ANCHOR>" });
    const anchorField = el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-anchor" }, "앵커 마커"), anchor,
      el("div", { class: "ac2-help" }, "프롬프트 안에 이 글자가 든 마지막 메시지 뒤에 넣어요."));
    const showAnchor = () => { anchorField.hidden = placement.value !== "auto" && placement.value !== "after_anchor_marker"; };
    placement.addEventListener("change", showAnchor);
    // UI v2.2 기억 주입 배치도: one card with the placement buttons, where the
    // chosen placement puts the memory block, which part of the request stays
    // the same turn to turn (a schematic), and the anchor field and notes.
    // The select underneath stays the value saved.
    const placeSeg = el("div", { class: "ac2-seg ac2-place-seg", role: "group", "aria-label": "기억 주입 위치 선택" });
    const stabView = el("div", { style: "display:flex;align-items:center;flex-wrap:wrap;gap:6px" });
    const diagramView = el("div", { class: "ac2-field" });
    let lastKnownPrefixPct = null; // measured by the cache guard on the last turn, never invented
    const diagram = el("section", { class: "ac2-card2 ac2-v3-sb1" },
      el("div", { class: "ac2-cardhead" }, el("h2", {}, "어디에 넣을까", el("small", { class: "ac2-help" }, "기억 주입 배치도")), stabView),
      placeSeg, placement, diagramView, anchorField,
      el("div", { class: "ac2-help" }, "자동은 앵커 마커가 있으면 그 메시지 뒤, 없으면 최신 사용자 입력 앞에 넣어요. 찾는 자리가 없으면 최신 사용자 입력 앞을 써요. 마커 확인 자체는 메시지별 마커 유무만 알려요. 원문 수집(capture)이 켜져 있으면(기본값) 메시지 원문도 관측/분석을 위해 백엔드로 보내요. 해시 전용 모드에서는 길이와 해시 등 메타데이터를 보내요."),
      el("div", { class: "ac2-help" }, "PocketRisu는 Claude나 Gemini 요청으로 바꿀 때 system 메시지를 맨 앞으로 올려요. 첫 system 뒤에 넣은 기억은 그때 캐시 앞부분을 바꿀 수 있어서, 이 경우 이번 턴 주입 화면에 경고가 나와요."));
    const PLACE_SEG = { auto: "자동 (권장)", before_latest_user: "최신 입력 앞", after_anchor_marker: "앵커 마커 뒤", after_last_cache_point: "마지막 캐시 지점 뒤", after_first_system: "첫 system 뒤", end: "요청 끝" };
    const PLACE_STAB = { auto: ["높음 (권장)", "var(--ok)"], before_latest_user: ["높음 (권장)", "var(--ok)"], after_last_cache_point: ["높음 (권장)", "var(--ok)"],
      end: ["높음 (끝단)", "var(--ok)"], after_anchor_marker: ["앵커 위치 따름", "var(--accink)"], after_first_system: ["주의 (앞쪽 캐시 영향)", "var(--warnink)"] };
    const drawStab = () => {
      const [grade, tone] = PLACE_STAB[placement.value] || ["배치 기준 확인", "var(--ink2)"];
      stabView.replaceChildren(...nodes(el("small", { class: "ac2-help" }, "캐싱 안정도"), el("b", { class: "ac2-stab", style: "color:" + tone }, grade),
        Number.isFinite(lastKnownPrefixPct) ? el("small", { class: "ac2-help", title: "직전 턴 캐시 가드가 잰 값" }, "실측 프리픽스 " + Math.round(lastKnownPrefixPct) + "%") : null));
    };
    const drawDiagram = () => {
      const place = placement.value;
      const opts = Array.from(placement.options);
      placeSeg.replaceChildren(...opts.map((o) => el("button", { type: "button", "aria-pressed": String(place === o.value), on: { click: () => {
        placement.value = o.value;
        placement.dispatchEvent(new Event("change"));
      } } }, PLACE_SEG[o.value] || o.textContent || o.value)));
      placeSeg.hidden = opts.length === 0;
      placement.hidden = opts.length > 0;
      const at = PLACE_AT[place] ?? 3;
      const blocks = ["시스템", "로어북", "과거 대화", "최신 입력"];
      blocks.splice(at, 0, "AC2 기억");
      const safe = place === "end" ? 3 : at;
      diagramView.replaceChildren(
        el("div", { class: "ac2-diagram", style: "--tracks:repeat(" + blocks.length + ",minmax(0,1fr))" },
          el("div", { class: "ac2-prompt" }, ...blocks.map((b, i) => el("div", { class: "ac2-block" + (i === at ? " ac2-mem" : "") }, b))),
          el("div", { class: "ac2-braces" },
            el("span", { class: "ac2-t-ok", style: "grid-column:span " + safe }, "캐시 유지 구간"),
            el("span", { class: "ac2-t-warn", style: "grid-column:span " + (blocks.length - safe) }, "매 턴 변경 구간"))),
        el("div", { class: "ac2-help" }, PLACE_NOTE[place] || "고른 자리에 기억을 넣어요."));
      drawStab();
    };
    placement.addEventListener("change", drawDiagram);
    showAnchor();
    drawDiagram();
    // the delivery methods as cards; the select underneath stays the value saved
    const methods = el("div", { class: "ac2-choices", role: "group", "aria-label": "기억 전달 방식" });
    const drawMethods = () => {
      const modes = Array.from(transport.options).map((o) => o.value);
      methods.replaceChildren(...modes.map((mode) => {
        const [icon, label, note] = TRANSPORT_CARD[mode] || ["file", transportLabels[mode] || mode, ""];
        return el("button", { type: "button", class: "ac2-choice", "aria-pressed": String(transport.value === mode), on: { click: () => {
          transport.value = mode;
          transport.dispatchEvent(new Event("change"));
        } } }, el("span", { style: "display:flex;align-items:center;gap:8px" }, iconSvg(icon), el("b", {}, label)), note ? el("small", {}, note) : null);
      }));
      transport.hidden = modes.length > 0;
    };
    transport.addEventListener("change", () => { status.clear(); drawMethods(); });
    // 1.10 TTL survival guard: the backend's seconds (0 = off)
    const ttlGuard = el("input", { id: "ac2-ttl-guard", type: "number", step: "10", "aria-label": "몇 초 지나면 바로 보내기 (0 = 끔)" });
    const ttlWindow = el("input", { id: "ac2-ttl-window", type: "number", step: "10", "aria-label": "캐시 유지 시간 (초)" });
    let savedTTL = [];
    // body and tendency ceilings: independent, 0 = section off. An older
    // backend that does not send them keeps its fixed budgets and is only sent
    // the two fields once they are edited.
    let fixedBudgets = null, savedBody = [3000, 3000], hasBodyBudgetFields = false;
    const cacheModes = {
      auto: ["기본 (추천)", "안쨩, Jevcache, Dusk 같은 캐시 플러그인을 쓰거나, 잘 모르면 이걸로 두세요. 알림이 겹치면 화면 설정에서 AC2 캐시 경고만 끄고, PDF 모드일 때는 안쨩 캐시 보정을 끄는 편이 좋아요."],
      risuai_claude: ["순정 RisuAI + Claude (캐시 플러그인 없음)", "다른 캐시 플러그인 없이 RisuAI 기본 Claude 캐싱을 쓸 때 고르세요. 매 턴 바뀌는 AC2 기억 때문에 앞부분 캐시가 깨지지 않게 마지막 캐시 지점만 1칸 앞으로 맞춰 줍니다."],
      pocketrisu_preset: ["PocketRisu 모델 프리셋 (Claude / Gemini)", "PocketRisu에서 모델 프리셋으로 Claude나 Gemini를 쓸 때만 고르세요. system 역할 기억이 맨 앞으로 밀려 캐시가 깨지는 일을 막아 줍니다."],
      both: ["기존 설정 (둘 다 켜짐, 위 셋 중 하나를 골라 저장하세요)", "현재 순정 RisuAI용과 PocketRisu용 설정이 동시에 켜져 있어요. 실제로 쓰는 환경 하나만 골라 저장해 주세요."],
    };
    const cacheMode = el("select", { id: "ac2-cache-mode", "aria-label": "내 캐시 환경" });
    const cacheModeHelp = el("div", { class: "ac2-help", "aria-live": "polite" });
    const drawCacheModeHelp = () => { cacheModeHelp.textContent = (cacheModes[cacheMode.value] || cacheModes.auto)[1]; };
    cacheMode.addEventListener("change", drawCacheModeHelp);
    const cacheModeField = el("div", { class: "ac2-field" },
      el("label", { class: "ac2-label", for: "ac2-cache-mode" }, "내 캐시 환경"), cacheMode, cacheModeHelp);
    cacheModeField.hidden = true;
    let hasUserRole = false, hasShift = false, hasRates = false;
    // the main model's prices, for the cost estimate only (blank: looked up)
    const rateInput = (id, label) => el("input", { id, type: "number", min: "0", step: "any", placeholder: "자동", "aria-label": label });
    const rateIn = rateInput("ac2-rate-in", "입력 단가 ($/1M 토큰)"), rateOut = rateInput("ac2-rate-out", "출력 단가 ($/1M 토큰)");
    const ratesField = el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-rate-in" }, "모델 단가 직접 입력 ($/1M 토큰, 비우면 자동)"),
      el("div", { class: "ac2-grid" }, rateIn, rateOut),
      el("div", { class: "ac2-help" }, "Claude 공식 모델과 OpenRouter는 자동 계산해요. 다른 모델의 달러 비용까지 보고 싶을 때만 적으세요. 공식 정가 기준 추정이며 저장을 눌러야 적용돼요."));
    ratesField.hidden = true;
    const controls = [mem, sec, placement, anchor, transport, ttlGuard, ttlWindow, bodyBudget, tendencyBudget, cacheMode, rateIn, rateOut];
    const draft = () => controls.map((i) => i.value);
    // the values last read or saved (the empty form's until then), and the ones a save under way has sent
    let clean = null, sending = null;
    const edited = () => { const now = draft(); return !!clean && now.some((v, i) => v !== (sending || clean)[i]); };
    const fill = (j, sent, initial = false) => {
      const before = draft();
      savedTTL = [j.cache_ttl_guard_seconds ?? policy.ttl_guard_default_seconds, j.cache_ttl_window_seconds || ttlPolicy.default_window_when_enabled_seconds];
      if (j.body_chars != null || j.tendency_chars != null) hasBodyBudgetFields = true;
      savedBody = [Number(j.body_chars ?? fixedBudgets?.body ?? 3000), Number(j.tendency_chars ?? fixedBudgets?.tendency ?? 3000)];
      if (initial) {
        const labels = { auto: "자동", before_latest_user: "최신 사용자 입력 앞", after_anchor_marker: "앵커 마커 뒤", after_last_cache_point: "마지막 캐시 지점 뒤", after_first_system: "첫 system 뒤", end: "요청 메시지 끝" };
        placement.replaceChildren(...(j.placements || []).map((p) => el("option", { value: p }, labels[p] || p)));
      }
      hasUserRole = typeof j.non_hoist_user_delivery === "boolean";
      hasShift = typeof j.shift_terminal_cache_point === "boolean";
      cacheModeField.hidden = !(hasUserRole || hasShift);
      const userOn = j.non_hoist_user_delivery === true, shiftOn = j.shift_terminal_cache_point === true;
      const modes = ["auto"];
      if (hasShift) modes.push("risuai_claude");
      if (hasUserRole) modes.push("pocketrisu_preset");
      if (userOn && shiftOn) modes.push("both");
      // A save can remove the legacy option while the selector is being edited.
      const modeIndex = controls.indexOf(cacheMode);
      if (!modes.includes(before[modeIndex])) before[modeIndex] = sent[modeIndex];
      cacheMode.replaceChildren(...modes.map((mode) => el("option", { value: mode }, cacheModes[mode][0])));
      const mode = userOn && shiftOn ? "both" : userOn ? "pocketrisu_preset" : shiftOn ? "risuai_claude" : "auto";
      const values = [j.memory_chars, j.secret_chars, j.placement, j.anchor, j.transport_mode || policy.transport_modes[0], ...savedTTL, ...savedBody.map(String), mode,
        j.cache_input_rate_per_1m > 0 ? String(j.cache_input_rate_per_1m) : "", j.cache_output_rate_per_1m > 0 ? String(j.cache_output_rate_per_1m) : ""];
      hasRates = typeof j.cache_input_rate_per_1m === "number" && typeof j.cache_output_rate_per_1m === "number";
      ratesField.hidden = !hasRates;
      controls.forEach((input, i) => { input.value = before[i] === sent[i] ? values[i] : before[i]; });
      clean = controls.map((input, i) => (before[i] === sent[i] ? input.value : String(values[i] ?? "")));
      drawCacheModeHelp();
      for (const c of ceilings) c.sync(); // the sliders follow the fields just filled
      showAnchor(); drawDiagram(); drawMethods();
      return before.some((v, i) => v !== sent[i]);
    };
    // Go's ceilings side by side, read only; none on a backend without them
    const summaryBox = el("div");
    const drawSummary = (summary) => {
      const card = budgetSummaryCard(summary);
      summaryBox.hidden = !card;
      summaryBox.replaceChildren(...nodes(card));
    };
    drawSummary(null);
    let saves = 0;
    const save = async () => {
      status.clear();
      if (!policy) return; // settings are still loading
      const m = mem.value.trim(), s = sec.value.trim();
      const b = bodyBudget.value.trim(), t = tendencyBudget.value.trim();
      if (!/^\d+$/.test(m) || !/^\d+$/.test(s) || !/^\d+$/.test(b) || !/^\d+$/.test(t)) return status.show(ERR_TEXT.invalid_budget, false);
      const sendBody = hasBodyBudgetFields || Number(b) !== savedBody[0] || Number(t) !== savedBody[1];
      const tg = ttlGuard.value.trim() || String(policy.ttl_guard_default_seconds), tw = ttlWindow.value.trim() || String(ttlPolicy.default_window_when_enabled_seconds);
      if (!/^\d+$/.test(tg) || !/^\d+$/.test(tw) || Number(tg) < ttlPolicy.min_seconds || Number(tg) >= (Number(tw) || ttlPolicy.default_window_when_enabled_seconds)) return status.show(ERR_TEXT.invalid_cache_ttl, false);
      const sent = draft(), mine = ++saves;
      const mode = cacheMode.value;
      sending = sent;
      const res = await bridge("/v2/settings/memory", { method: "POST", body: JSON.stringify({ memory_chars: Number(m), secret_chars: Number(s), placement: placement.value, anchor: anchor.value, transport_mode: transport.value,
        ...(Number(tg) === savedTTL[0] ? {} : { cache_ttl_guard_seconds: Number(tg) }),
        ...(Number(tw) === savedTTL[1] ? {} : { cache_ttl_window_seconds: Number(tw) }),
        ...(sendBody ? { body_chars: Number(b), tendency_chars: Number(t) } : {}),
        ...(hasUserRole ? { non_hoist_user_delivery: mode === "pocketrisu_preset" || mode === "both" } : {}),
        ...(hasShift ? { shift_terminal_cache_point: mode === "risuai_claude" || mode === "both" } : {}),
        ...(hasRates ? { cache_input_rate_per_1m: Number(rateIn.value) || 0, cache_output_rate_per_1m: Number(rateOut.value) || 0 } : {}) }) });
      if (mine !== saves) return;
      sending = null;
      if (!res.ok) return status.show(errText(res), false);
      keepAnchor(res.json.anchor || "");
      if (!current()) return;
      const dirty = fill(res.json, sent);
      clearLeave();
      drawStack();
      status.show(dirty ? "저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요." : "저장했어요. 다음 응답부터 적용돼요.", true);
      if (summaryBox.hidden) return;
      const next = await settingsView(); // the ceilings as Go now adds them up
      if (current() && mine === saves) drawSummary(next.ok ? next.json.budget_summary : null);
    };
    // 1.10 opt-in real cache monitor: this browser only, off by default
    const monNote = msgBox();
    const monView = el("div", { class: "ac2-field" });
    const estimateView = el("div", { class: "ac2-field" }), costView = el("div", { class: "ac2-field" });
    let estimateRead = 0;
    const monDraw = async () => {
      if (!monView.isConnected && monView.dataset.drawn) { if (cacheMon.view === monDraw) cacheMonWatch(null); return; }
      monView.dataset.drawn = "1";
      const s = cacheMonSummary();
      const lines = cacheMon.on ? [...s.lines, s.alert].filter(Boolean) : ["꺼져 있어요. 꺼져 있는 동안은 브라우저 요청 기록을 전혀 읽지 않아요."];
      monView.replaceChildren(...lines.map((t, i) => el("div", { class: "ac2-help" }, cacheMon.on && i === 0 ? CACHE_MEASURE_TITLE + " — " + t : t)));
      const read = ++estimateRead;
      const chat = await currentChatId();
      if (read !== estimateRead || !estimateView.isConnected) return;
      const guard = cacheGuardFor(chat);
      const pfx = guard && guard.prefix_match_pct != null ? Number(guard.prefix_match_pct) : null;
      lastKnownPrefixPct = Number.isFinite(pfx) ? pfx : null;
      drawStab();
      const t = guard && cacheGuardText(guard);
      costView.replaceChildren(...cacheCostText(guard && guard.cache_cost).map((l, i) => el("div", { class: "ac2-help" }, i ? l : CACHE_COST_TITLE + ": " + l)));
      estimateView.replaceChildren(...(t ? [t.label, t.detail, t.bypass ? "TTL 우회" : "", ...t.reasons].filter(Boolean) : ["아직 배치 추정이 없어요."])
        .map((line) => el("div", { class: "ac2-help" }, line)));
      // TTL 타임라인: the gap before the last request against its cache window
      // (the guard's own numbers; the guard line is the saved guard)
      const win = guard && guard.ttl_window === "1h" ? 3600 : guard && guard.ttl_window === "5m" ? 300 : Number(ttlWindow.value) || 0;
      const gap = guard && guard.elapsed_seconds != null ? Number(guard.elapsed_seconds) : null;
      const gsec = Number(ttlGuard.value) || 0;
      if (!win || gap == null) { ttlView.replaceChildren(el("div", { class: "ac2-help" }, "직전 요청과의 간격이 기록되면 캐시 유지 시간 중 얼마나 지났는지 막대로 보여 줘요.")); return; }
      const pct = Math.min(100, Math.round((100 * gap) / win));
      const tone = gap >= win ? "var(--bad)" : gsec && gap >= gsec ? "var(--warn)" : "var(--ok)";
      ttlView.replaceChildren(...nodes(
        el("div", { class: "ac2-kv" }, el("b", {}, "캐시 유지 시간"), tag(secondsText(win), "ok")),
        el("div", { class: "ac2-ttl", role: "img", "aria-label": "직전 요청 뒤 " + secondsText(gap) + ", 캐시 유지 시간 " + secondsText(win) },
          el("i", { style: "width:" + pct + "%;background:" + tone }), gsec > 0 && gsec < win ? el("b", { style: "left:" + (100 * gsec / win) + "%" }) : null),
        el("div", { class: "ac2-kv" }, el("small", { class: "ac2-help" }, "0초"), el("small", { class: "ac2-help" }, "직전 요청 뒤 " + secondsText(gap)), el("small", { class: "ac2-help" }, secondsText(win))),
        gsec > 0 && gsec < win ? el("div", { class: "ac2-help" }, "세로 선은 빠른 전달 시작 " + secondsText(gsec) + " 지점이에요.") : null));
    };
    const ttlView = el("div", { class: "ac2-field" });
    cacheMonWatch(monDraw);
    const monScan = sbtn("실측 스캔", async () => {
      monNote.clear();
      if (!cacheMon.on) return monNote.show("먼저 실제 캐시 적중률과 비용 측정을 켜 주세요.", false);
      await scanFetchLogs(false);
      if (cacheMon.denied) monNote.show("RisuAI가 요청 기록 읽기 권한을 주지 않았어요. 채팅은 그대로 이어져요.", false);
    });
    const monSwitch = toggle("ac2-cache-mon", "실제 캐시 적중률과 비용 보기", cacheMon.on, async (v) => {
      monNote.clear();
      if (v && typeof api.getFetchLogs !== "function") { monNote.show("이 RisuAI 버전에서는 요청 기록을 읽을 수 없어요.", false); return false; }
      const kept = await setCacheMonitor(v);
      if (v && cacheMon.denied) monNote.show("요청 기록 읽기 권한을 받지 못했어요. 켜 둔 상태에서 ‘실측 스캔’을 누르면 다시 물어봐요.", false);
      else if (!kept) monNote.show("이 브라우저에 저장하지 못했어요. 다시 열면 꺼진 상태로 돌아가요.", false);
      else monNote.show(v ? "켰어요. 다음 답변부터 실제 캐시 적중률과 비용을 측정해요." : "꺼져 있어요. 꺼져 있는 동안은 브라우저 요청 기록을 전혀 읽지 않아요.", true);
    });
    // the four ceilings by characters, all four set here and drawn live
    const stack = el("div", { class: "ac2-field" });
    const liveNum = (input) => Math.max(0, Number(input.value) || 0);
    const drawStack = () => {
      const parts = [["일반 기억", liveNum(mem), "var(--acc)"], ["비밀", liveNum(sec), "var(--vio)"],
        ["신체", liveNum(bodyBudget), "var(--ok)"], ["성향", liveNum(tendencyBudget), "var(--warn)"]];
      const sum = parts.reduce((a, [, n]) => a + n, 0);
      stack.replaceChildren(el("div", { class: "ac2-kv" }, el("span", { class: "ac2-label" }, "한 요청에 넣을 수 있는 최대 글자"), el("b", { class: "ac2-num" }, sum.toLocaleString("en-US") + "자")),
        el("div", { class: "ac2-stack", role: "img", "aria-label": parts.map(([k, n]) => k + " " + n + "자").join(", ") }, ...parts.filter(([, n]) => n > 0).map(([, n, c]) => el("i", { style: "flex:" + n + " 1 0;background:" + c }))),
        el("div", { class: "ac2-legend" }, ...parts.map(([k, n, c]) => el("span", {}, el("i", { class: "ac2-key", style: "background:" + c }), k + " " + n.toLocaleString("en-US") + "자"))),
        el("div", { class: "ac2-help" }, "상한일 뿐 채울 목표가 아니에요. 실제로 넣은 글자는 이번 턴 주입 화면에서 봐요."));
    };
    for (const i of [mem, sec, bodyBudget, tendencyBudget]) i.addEventListener("input", () => { status.clear(); drawStack(); });
    drawStack();
    // each ceiling: a slider beside its number field (the value saved), with
    // a tick where the last answer ended (when Go tells it)
    const memCtl = ceilingRange(mem, "기억 예산"), secCtl = ceilingRange(sec, "비밀 예산"), bodyCtl = ceilingRange(bodyBudget, "신체 상태 예산"), tendencyCtl = ceilingRange(tendencyBudget, "몸 변화 성향 예산");
    const ceilings = [memCtl, secCtl, bodyCtl, tendencyCtl];
    const ceilField = (id, label, ctl, help) => el("div", { class: "ac2-field" },
      el("div", { class: "ac2-kv" }, el("label", { class: "ac2-label", for: id }, label), ctl.note), ctl.node, help ? el("div", { class: "ac2-help" }, help) : null);
    // Go's own defaults (the settings' budgets), once they are read: put in the
    // fields only, saved with the rest
    let defaults = null;
    const resetBtn = sbtn("기본값으로 돌리기", () => {
      if (!defaults) return;
      [mem, sec, bodyBudget, tendencyBudget].forEach((input, i) => { if (defaults[i] !== null && defaults[i] !== undefined) input.value = String(defaults[i]); });
      for (const c of ceilings) c.sync();
      status.clear();
      drawStack();
    });
    resetBtn.disabled = true;
    const cachePart = (title, ...kids) => el("div", { class: "ac2-v3-sbpart" }, el("div", { class: "ac2-label" }, title), ...kids);
    body.append(
      sb1("한 번에 넣는 최대 분량", "",
        el("div", { class: "ac2-panel ac2-v3-capnote" }, iconSvg("delivery"), "상한일 뿐 채울 목표가 아니에요"),
        el("div", { class: "ac2-help" }, "네 예산은 따로 계산되는 상한입니다. 비밀 기억은 비밀 예산으로만 들어갑니다."),
        el("div", { class: "ac2-help" }, "추천: 기억 예산은 기본 3,000자로 시작하세요. 짧은 채팅이거나 토큰을 아끼고 싶으면 2,000자로 줄여 쓸 수 있고, 너무 크게 잡으면 필요 없는 기억이 더 많이 들어가요."),
        el("div", { class: "ac2-v3-ceils" },
          ceilField("ac2-mem", "기억 예산 (글자)", memCtl), ceilField("ac2-sec", "비밀 예산 (글자)", secCtl),
          ceilField("ac2-body-chars", "신체 상태 예산 (글자)", bodyCtl, "몸 상태를 기억 블록 끝에 따로 넣는 독립 상한이에요. 0이면 넣지 않아요."),
          ceilField("ac2-tendency-chars", "몸 변화 성향 예산 (글자)", tendencyCtl, "몸 변화 경향을 넣는 독립 상한이에요. 0이면 넣지 않아요.")),
        stack,
        el("div", { class: "ac2-acts" }, resetBtn, el("span", { class: "ac2-help" }, "기본값은 칸에만 채워요. 저장을 눌러야 적용돼요."))),
      summaryBox,
      diagram,
      sb1("어떤 모양으로 보낼까", "", el("label", { class: "ac2-label", for: "ac2-transport" }, "기억 전달 방식"), methods, transport,
        el("div", { class: "ac2-help" }, "이미 선택된 기억의 전달 형식만 바꿔요. Google PDF는 최신 사용자 메시지에 첨부되며, 변환할 수 없으면 텍스트를 유지해요. Yumi 실험 모드는 모델별 ‘텍스트 변환: Gemini PDF’와 전체 설정의 ‘수동 지정 기능 사용’을 모두 켜야 해요. 수동 지정이 꺼져 있으면 Yumi가 프롬프트 전체를 변환할 수 있으며 AC2가 제어할 수 없어요. PDF 생성과 오류 처리는 Yumi에 맡겨요.")),
      sb1("캐시", "캐시가 깨지지 않게 지키고, 실제 캐시 적중률과 절감 비용을 확인해요.",
        cacheModeField,
        cachePart("실제 캐시 적중률과 비용 보기", monSwitch,
          el("div", { class: "ac2-help" }, "답변이 끝난 뒤 토큰 숫자만 읽어 실제 캐시 적중률과 절감 비용을 보여 줘요. 대화 원문은 보내지 않아요. 처음 켤 때 RisuAI가 기록 읽기 권한을 물어봅니다."),
          monView, costView, el("div", { class: "ac2-acts" }, monScan), monNote.node),
        el("details", { class: "ac2-panel" },
          el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "세부 캐시 설정과 위치 진단 (필요할 때만)"),
          cachePart("캐시가 사라지기 전에 바로 보내기",
            el("div", { class: "ac2-grid" },
              el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-ttl-guard" }, "몇 초 지나면 바로 보내기 (0 = 끔)"), ttlGuard),
              el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: "ac2-ttl-window" }, "캐시 유지 시간 (초)"), ttlWindow)),
            el("div", { class: "ac2-help" }, "답변 간격이 길어 캐시가 곧 끊길 때, 전처리와 서사 가이드를 잠깐 건너뛰고 기억을 바로 보내 캐시를 지킵니다. 예: 5분(300초) 캐시에서 210초."),
            ttlView),
          ratesField,
          cachePart(CACHE_ESTIMATE_TITLE, estimateView))),
      status.node,
      el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: save } }, "저장")));
    monDraw().catch(recordPluginError);
    const initial = draft(), started = saves;
    // asked about from the first keystroke: until the saved values are read,
    // what the empty form shows is what an edit is told from
    clean = initial.slice();
    setDirtyCheck(body, edited);
    const snapshot = await settingsView();
    const res = settingsPart(snapshot, "memory");
    if (!current() || saves !== started) return;
    if (!res.ok) return status.show(errText(res), false);
    policy = snapshot.json.policy;
    ttlPolicy = policy.ttl_guard;
    ttlGuard.setAttribute("min", String(ttlPolicy.min_seconds));
    ttlWindow.setAttribute("min", String(ttlPolicy.min_seconds));
    ttlGuard.setAttribute("placeholder", String(policy.ttl_guard_default_seconds));
    ttlWindow.setAttribute("placeholder", String(ttlPolicy.default_window_when_enabled_seconds));
    transport.replaceChildren(...policy.transport_modes.map((mode) => el("option", { value: mode }, transportLabels[mode] || mode)));
    initial[4] = transport.value;
    fixedBudgets = snapshot.json.budgets || null; // older backends: fallback for the body and tendency fields
    if (fixedBudgets) {
      defaults = [fixedBudgets.general_default, fixedBudgets.secret_default, fixedBudgets.body_default, fixedBudgets.tendency_default];
      resetBtn.disabled = !defaults.some((v) => v !== null && v !== undefined);
    }
    fill(res.json, initial, true);
    keepAnchor(res.json.anchor || "");
    drawStack();
    drawSummary(snapshot.json.budget_summary);
    monDraw().catch(recordPluginError); // the TTL timeline with the saved window and guard
    // what the last answer took of each ceiling, as a tick on its slider
    currentChatId().then((chat) => bridge(statusPath(chat), { method: "GET" })).then((run) => {
      if (!current()) return;
      const live = runtimeView(run);
      const inj = live && live.ok ? live.json.status.injection : null;
      if (!inj) return;
      memCtl.setUsed(inj.chars);
      secCtl.setUsed(inj.secret_chars);
      if (inj.body_fact_chars !== null && inj.body_fact_chars !== undefined) bodyCtl.setUsed(inj.body_fact_chars);
      if (inj.tendency_chars !== null && inj.tendency_chars !== undefined) tendencyCtl.setUsed(inj.tendency_chars);
    }).catch(recordPluginError);
  }

  // Critic (memory generation) and embedding connections. The choices, what
  // each provider needs, and the checks come from the backend's view.
  const REASONING_TEXT = { "": "기본", off: "끔", on: "켬", low: "낮음", medium: "보통", high: "높음", max: "최대" };
  // Shared connection controls for all five roles. Role-specific layouts and
  // advanced options wrap these same fields and credential-origin checks.
  function roleConnectionForm(saved, { ids, labels, provider, providers, json = false, host = false, urlPlaceholder = "", modelPlaceholder = "" }) {
    const model = el("input", { id: ids.model, value: host && saved.provider === HOST_PROVIDER ? "" : saved.model || "", autocomplete: "off", "aria-label": labels.model, placeholder: modelPlaceholder });
    const url = el("input", { id: ids.url, value: saved.url || "", autocomplete: "off", "aria-label": labels.url, placeholder: urlPlaceholder });
    const key = el("input", { id: ids.key, type: "password", autocomplete: "off", "aria-label": labels.key });
    const keyJson = json ? el("textarea", { id: ids.keyJson, rows: "4", "aria-label": labels.keyJson, class: "ac2-area" }) : null;
    const syncKeyOrigin = bindDraftKeys(url, () => providers.find((p) => p.id === provider())?.default_url, ...[key, keyJson].filter(Boolean));
    const get = () => {
      syncKeyOrigin();
      const id = provider();
      const typed = (keyJson && id === "vertex" ? keyJson : key).value.trim();
      return { provider: id, model: model.value.trim(), url: url.value.trim(), ...(typed ? { key: typed } : {}) };
    };
    return { model, url, key, keyJson, syncKeyOrigin, get };
  }
  function roleCapabilities(snapshot, id) {
    return (snapshot.role_list || []).find((r) => r.id === id)?.capabilities;
  }
  function rolePolicy(snapshot, id, ai) {
    return { policy: snapshot.policy, capabilities: roleCapabilities(snapshot, id), ai: roleSettings(snapshot, id, ai) };
  }
  // an address as the backend needs it to tell where a request goes: without
  // an account or query values, which may hold a key
  function capabilityUrl(raw) {
    try {
      const u = new URL(String(raw || "").trim());
      u.username = ""; u.password = "";
      for (const k of [...u.searchParams.keys()]) u.searchParams.set(k, "");
      return u.href;
    } catch (_) { return ""; }
  }
  // what the backend tells of a connection (provider_capability), shown as it
  // is: under the address where requests go and how it reads the address
  // typed, and whether it takes batches; under the tier each tier's note
  function connectionNotes() {
    const address = el("div", { class: "ac2-help" }), tiers = el("div", { class: "ac2-help" });
    let of = "";
    const fill = (node, lines) => {
      const told = lines.filter((t) => typeof t === "string" && t);
      node.replaceChildren(...told.map((t) => el("div", {}, t)));
      node.hidden = !told.length;
    };
    const show = (caps, provider) => {
      of = provider;
      const c = (caps && caps.provider_capability) || {};
      fill(address, [c.endpoint && "요청 주소: " + c.endpoint, c.endpoint_guide, c.batch && c.batch.note]);
      fill(tiers, (Array.isArray(c.tiers) ? c.tiers : []).map((t) => t && t.note && (t.id ? t.id + ": " : "") + t.note));
    };
    show(null, "");
    // another provider's notes do not stay while this one's are read
    return { address, tiers, show, keep: (provider) => { if (provider !== of) show(null, provider); } };
  }
  function capabilityReader(select, initial, initialProvider, initialModel, initialReasoning, initialUrl) {
    let revision = 0;
    let last = initial && { provider: initialProvider, model: initialModel, url: capabilityUrl(initialUrl), reasoning: initialReasoning || "", caps: initial, first: true };
    const read = (provider, model, reasoning, done, address) => {
      const mine = ++revision;
      const url = capabilityUrl(address);
      const apply = (caps) => {
        select.replaceChildren(...(caps.reasoning_choices || []).map((r) => el("option", { value: r }, REASONING_TEXT[r] || r)));
        select.value = (caps.reasoning_choices || []).includes(caps.reasoning_value) ? caps.reasoning_value : "";
        done(caps);
      };
      if (last && last.provider === provider && last.model === model && last.url === url) {
        const caps = last.caps;
        apply(last.first ? caps : { ...caps, reasoning_value: caps.reasoning_choices.includes(reasoning) ? reasoning : caps.reasoning_value });
        last.first = false;
        select.disabled = false;
        return read.pending = Promise.resolve({ ok: true });
      }
      select.disabled = true;
      const q = "provider=" + encodeURIComponent(provider) + "&model=" + encodeURIComponent(model) + "&reasoning=" + encodeURIComponent(reasoning) + (url ? "&url=" + encodeURIComponent(url) : "");
      return read.pending = bridge("/v2/settings/capabilities?" + q, { method: "GET" }).then((r) => {
        if (mine !== revision) return read.pending;
        if (r.ok) {
          last = { provider, model, url, reasoning, caps: r.json };
          apply(r.json);
          select.disabled = false;
        }
        return r;
      });
    };
    read.pending = Promise.resolve({ ok: true });
    read.skip = () => { revision++; select.disabled = false; read.pending = Promise.resolve({ ok: true }); };
    return read;
  }
  function tierOptions() { return ["", "standard", "flex", "priority"].map((v) => el("option", { value: v }, v || "기본")); }
  function cacheOptions(policy) {
    const labels = { "": "기본", off: "끔", ephemeral_5m: "Automatic 5 min", ephemeral_1h: "Automatic 1 hour" };
    return policy.claude_cache_modes.map((value) => el("option", { value }, labels[value] || value));
  }
  function u5Error(res) {
    return ({ bad_extra_headers_json: "Extra Headers는 JSON 객체로 넣어 주세요.", bad_extra_body_json: "Extra Body는 JSON 객체로 넣어 주세요." })[res.code] || errText(res);
  }
  // the critic's prompt, or the publisher's (like AC1): Go keeps the text
  // and its default
  const PROMPTS = {
    critic: { path: "/v2/settings/prompt", id: "ac2-prompt", who: "평론가", title: "기억을 만드는 지시문", warn: "기억을 만드는 지시문과 JSON 형식 설명이 함께 들어 있어요. 잘못 고치면 기억 만들기가 실패할 수 있어요. 그럴 때는 ‘기본값 복원’을 누르세요." },
    publisher: { path: "/v2/settings/publisher-prompt", id: "ac2-pub-prompt", who: "출판사", title: "서사 가이드 지시문", warn: "서사 가이드의 규칙 부분이에요. 단계별 항목과 출력 형식은 자동으로 붙어요. 근거(refs)를 적으라는 규칙을 빼면 항목이 버려질 수 있어요. 이상하면 ‘기본값 복원’을 누르세요." } };
  async function promptBox(which = "critic", snapshot) {
    const P = PROMPTS[which];
    const note = msgBox();
    const content = el("textarea", { id: P.id, rows: "16", class: "ac2-area ac2-wide", "aria-label": P.who + " 지시문" });
    let loaded = "";
    // a saved edit stays in use when a new version changes the default
    const inUse = el("div", { class: "ac2-help" });
    const apply = (v) => { content.value = loaded = v.content || ""; inUse.textContent = v.custom ? "직접 고친 지시문을 쓰는 중이에요. 새 판의 기본 지시문으로 바꾸려면 ‘기본값 복원’을 누르세요." : "기본 지시문을 쓰는 중이에요."; };
    let saves = 0, submittingVal = null; // the text a save under way has sent
    const save = async (reset) => {
      const sent = content.value, mine = ++saves;
      submittingVal = sent;
      let r;
      try { r = await bridge(P.path, { method: "POST", body: JSON.stringify(reset ? { reset: true } : { content: sent }) }); } finally { if (mine === saves) submittingVal = null; }
      if (mine !== saves) return;
      if (!r.ok) return note.show(errText(r), false);
      if (content.value === sent) apply(r.json);
      else loaded = r.json.content || "";
      if (box.isConnected) clearLeave();
      note.show(reset ? "기본값으로 돌아갔어요." : "지시문을 저장했어요.", true);
    };
    const box = el("details", { class: "ac2-box ac2-v3-prompt" }, el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, P.title + " (" + P.who + " 프롬프트 편집)"),
      el("div", { class: "ac2-warn" }, P.warn), inUse,
      el("label", { class: "ac2-help", for: P.id }, P.who + " 지시문"), content,
      el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: () => save(false) } }, "지시문 저장"),
        el("button", { type: "button", class: "ac2-btn", on: { click: () => save(true) } }, "기본값 복원")), note.node);
    const r = settingsPart(snapshot || await settingsView(), which === "critic" ? "critic_prompt" : "publisher_prompt");
    if (r.ok) apply(r.json); else note.show(errText(r), false);
    // edits not stored yet (kept over a redraw), and what leaving would lose:
    // while a save is on its way, any text but the one it sent
    box.unsaved = () => content.value !== loaded;
    box.dirty = () => content.value !== (submittingVal !== null ? submittingVal : loaded);
    return box;
  }
  // How many requests a connection may have in flight, as typed: a field left
  // empty is 0 (automatic), a whole number from 1 to 64 itself, anything else
  // NaN. A number field reports text it cannot read as empty, so its badInput
  // is asked first.
  const LANES_LABEL = "동시 요청 수 (비우면 자동)";
  // A 2.0 backend takes a save with a lane number and drops the number without
  // a word. Only a backend that tells the number in use (2.1) is asked for one.
  const lanesUnsupportedText = () => "동시 요청 수 지정은 백엔드를 " + PLUGIN_VERSION + " 이상으로 업데이트하면 쓸 수 있어요.";
  function backendHasLanes(view) {
    return [view && view.critic, view && view.embedding].some((role) => !!role && Object.prototype.hasOwnProperty.call(role, "effective_concurrency"));
  }
  function lanesInput(id, name, saved, placeholder) {
    return el("input", { id, type: "number", min: "1", max: "64", step: "1", value: saved > 0 ? String(saved) : "", placeholder, "aria-label": name });
  }
  function lanesOf(input) {
    if (input.validity && input.validity.badInput) return NaN;
    const typed = String(input.value).trim();
    if (typed === "") return 0;
    const n = /^\d+$/.test(typed) ? Number(typed) : NaN;
    return n >= 1 && n <= 64 ? n : NaN;
  }
  // embedDraft: the embedding form's unsaved values, kept when the critic is
  // drawn again; carry: the preset shown, and the critic form's unsaved
  // values and the concurrency kept when the embedding is drawn again.
  // keep: the boxes with unsaved edits, as they are: [publisher, critic
  // prompt, presets]
  async function modelsTab(body, keep, done, embedDraft, carry) {
    const current = settingsRender(body);
    const kept = carry || {};
    let selectedPresetId = kept.selectedPresetId;
    const cd = kept.criticDraft || null;
    let tail; // the publisher and prompt boxes; kept as they are when the critic/embedding save redraws
    const status = msgBox();
    const boxUnsaved = (b) => !!(b && (b.unsaved ? b.unsaved() : b.dirty && b.dirty()));
    const boxDirty = (b) => !!(b && b.dirty && b.dirty());
    const [keptNarrative, keptPrompt, keptPresets] = keep || [];
    const keptBoxes = [keptNarrative, keptPrompt, keptPresets].filter(Boolean);
    // what was kept is not on the screen while the settings are read again,
    // and may stay the only thing on it: leaving asks about it all the same
    if (keptBoxes.length || kept.unsaved) setDirtyCheck(body, () => !!kept.unsaved || keptBoxes.some(boxDirty));
    const snapshot = await settingsView();
    const res = settingsPart(snapshot, "models");
    if (!current()) return;
    // a failed read after a save still shows the boxes with unsaved edits
    if (!res.ok) {
      setDirtyCheck(keptBoxes.length ? body : null, keptBoxes.length ? () => keptBoxes.some(boxDirty) : null);
      if (keptPresets) { // a preset saved from here reads the whole screen again
        const again = async (message, target, sent, selectId) => {
          if (!current()) return;
          if (selectId !== undefined) selectedPresetId = selectId;
          const boxes = [keptNarrative, keptPrompt, keptPresets].map((b) => (boxUnsaved(b) ? b : null));
          body.replaceChildren();
          await modelsTab(body, boxes, message, embedDraft, { ...kept, selectedPresetId });
        };
        again.connectionDraft = () => undefined;
        again.select = (id) => { selectedPresetId = id; };
        keptPresets.follow(again);
      }
      body.append(status.node, ...keptBoxes);
      return status.show(errText(res), false);
    }
    const policy = snapshot.json.policy;
    const view = { ...res.json, policy, critic: roleSettings(snapshot.json, "critic", res.json.critic), embedding: roleSettings(snapshot.json, "embedding", res.json.embedding) };
    // 1.10 named presets and the saved keys' places (never the keys)
    const catalog = settingsPart(snapshot, "presets");
    if (!current()) return;
    const vault = catalog.ok && catalog.json && Array.isArray(catalog.json.vault) ? catalog.json.vault : [];
    // the decision providers a decision preset may use (absent: none offered)
    const decPart = settingsPart(snapshot, "decision");
    const decView = decPart.ok && decPart.json ? decPart.json : {};
    let provider = cd ? cd.provider : view.critic.provider || "";
    // 1.10: the RisuAI host relay is offered beside the backend's providers
    const providers = (view.providers || []).concat(view.host_provider ? [{ ...view.host_provider, label: HOST_LABEL }] : []);
    const info = () => providers.find((p) => p.id === provider) || null;
    // a field: its label over its input, with a help line when given
    const field = (id, label, input, ...help) => el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: id }, label), input, ...help);
    // the providers as one drop-down, "" first when given
    const choose = (id, label, list, none, cur, onChange) => {
      let was = cur; // the same choice again changes nothing
      const s = el("select", { id, "aria-label": label, on: { change: () => { if (s.value !== was) { was = s.value; return onChange(s.value); } } } },
        ...(none ? [{ id: "", label: none }] : []).concat(list).map((p) => {
          const o = el("option", { value: p.id }, p.label);
          if (p.id === cur) o.selected = true;
          return o;
        }));
      return s;
    };
    const pick = choose("ac2-cprov", "평론가 제공자", providers, "사용 안 함", provider, (id) => {
      provider = id;
      keyIn.value = ""; keyJson.value = ""; // a key typed for another provider never goes to this one
      syncKeyOrigin();
      chosenReasoning = view.critic.provider === provider ? view.critic.reasoning || "" : "";
      // the number fits the service it was set for; one typed and not saved stays
      if (!criticLanesEdited) criticLanes.value = view.critic.provider === provider && view.critic.concurrency > 0 ? String(view.critic.concurrency) : "";
      return draw();
    });
    const criticForm = roleConnectionForm(cd ? { ...view.critic, provider: cd.provider, model: cd.model, url: cd.url } : view.critic, { ids: { model: "ac2-model", url: "ac2-curl", key: "ac2-ckey", keyJson: "ac2-ckeyjson" },
      labels: { model: "모델", url: "주소", key: "API 키", keyJson: "서비스 계정 JSON" }, provider: () => provider, providers, json: true, host: true });
    const { model, url, key: keyIn, keyJson, syncKeyOrigin } = criticForm;
    const reasoning = el("select", { id: "ac2-reason", "aria-label": "추론" });
    const retries = el("input", { id: "ac2-retries", type: "number", min: "0", max: "10", step: "1", value: String(view.critic.retries ?? 3), "aria-label": "다시 시도 횟수" });
    const knownChars = el("input", { id: "ac2-known-chars", type: "number", min: "0", step: "1000", value: String(view.critic.known_chars ?? 50000), "aria-label": "평론가 요청 최대 크기" });
    const lanesSupported = backendHasLanes(view);
    const criticLanes = lanesInput("ac2-critic-lanes", "평론가 동시 요청 수", view.critic.concurrency, "자동 (현재 " + (view.critic.effective_concurrency || 4) + "개)");
    // a number the user typed since the last save (drawn again, the form starts without one)
    let criticLanesEdited = !!cd && !!kept.criticLanesEdited;
    criticLanes.addEventListener("input", () => { criticLanesEdited = true; });
    const number = (id, name, value, step) => el("input", { id, type: "number", step, value: value ?? "", placeholder: "기존 기본값", "aria-label": name });
    const timeout = number("ac2-timeout", "응답 대기 시간(초)", view.critic.timeout_ms == null ? "" : view.critic.timeout_ms / 1000, "1");
    const temperature = number("ac2-temperature", "Temperature", view.critic.temperature, "0.1");
    const maxTokens = number("ac2-max-tokens", "Max Tokens", view.critic.max_tokens, "1");
    const headers = el("textarea", { id: "ac2-extra-headers", rows: "3", class: "ac2-area", "aria-label": "Extra Headers JSON" });
    const extra = el("textarea", { id: "ac2-extra-body", rows: "3", class: "ac2-area", "aria-label": "Extra Body JSON" });
    headers.value = view.critic.extra_headers_json || ""; extra.value = view.critic.extra_body_json || "";
    const tier = el("select", { id: "ac2-tier", "aria-label": "Service Tier" }, ...tierOptions());
    tier.value = view.critic.service_tier || "";
    const cache = el("select", { id: "ac2-claude-cache", "aria-label": "Claude 프롬프트 캐시" }, ...cacheOptions(view.policy));
    cache.value = view.critic.claude_prompt_cache || "";
    const flex = flexExtra("ac2-tier", cd ? cd.flex : view.critic.flex_fallback_standard);
    const local = localExtra("ac2", "평론가", view.critic, view.policy);
    const gemini = geminiExtra("ac2", "평론가", view.critic);
    const notes = connectionNotes();
    const tierField = field("ac2-tier", "Service Tier", tier, flex.node, notes.tiers);
    const cacheField = field("ac2-claude-cache", "Claude 프롬프트 캐시", cache);
    const host = cd ? hostFields("ac2-chost", "평론가", view.host_modes, cd.hostMode, cd.hostPlugins)
      : hostFields("ac2-chost", "평론가", view.host_modes, view.critic.provider === HOST_PROVIDER ? view.critic.model : "", view.critic.provider === HOST_PROVIDER && view.critic.allow_plugins);
    if (cd) { // the critic form's unsaved values, kept while the embedding was drawn again
      model.value = cd.model; keyIn.value = cd.key; keyJson.value = cd.keyJson;
      retries.value = cd.retries; knownChars.value = cd.knownChars; timeout.value = cd.timeout; temperature.value = cd.temperature; maxTokens.value = cd.maxTokens;
      headers.value = cd.headers; extra.value = cd.extra; tier.value = cd.tier; cache.value = cd.cache;
      criticLanes.value = cd.lanes; local.ctx.value = cd.numCtx; local.hint.value = cd.jsonHint; gemini.box.checked = cd.geminiCacheOff;
    }
    const urlHelp = el("div", { class: "ac2-help" });
    const keyHelp = el("div", { class: "ac2-help" });
    const keyLabel = el("label", { class: "ac2-label", for: "ac2-ckey" }, "API 키");
    const keyJsonLabel = el("label", { class: "ac2-label", for: "ac2-ckeyjson" }, "서비스 계정 JSON");
    const keyField = el("div", { class: "ac2-field" }, keyLabel, keyIn, keyJsonLabel, keyJson, keyHelp,
      el("div", { class: "ac2-help" }, "키는 백엔드에 암호화해 저장하고, 화면에는 끝 4자리만 보여요."));
    const modelField = field("ac2-model", "모델", model), urlField = field("ac2-curl", "주소", url, urlHelp, notes.address), reasonField = field("ac2-reason", "추론", reasoning);
    const lanesField = field("ac2-critic-lanes", LANES_LABEL, criticLanes, el("div", { class: "ac2-help" }, "비워 두면 아래 ‘요청 동시 실행’ 설정을 따라요. Neuralwatt 티어나 Ollama 병렬 수에 맞춰 직접 정할 수 있어요 (1~64)."));
    const fields = el("div", { class: "ac2-field", style: "gap:12px" },
      host.node, flex.none,
      el("div", { class: "ac2-grid" },
        modelField, urlField,
        reasonField,
        field("ac2-retries", "실패 시 다시 시도 (회)", retries, el("div", { class: "ac2-help" }, "1분, 5분, 30분 뒤 자동으로 다시 시도해요.")),
        lanesField,
        field("ac2-known-chars", "평론가 요청 최대 크기 (자)", knownChars, el("div", { class: "ac2-help" }, "기억을 만들 때 평론가에게 보내는 요청 전체(지침/이번 턴 원문/기존 기억)의 크기예요. 지침과 이번 턴 원문이 쓰고 남은 만큼만 기존 기억을 읽어서, 응답이 긴 턴일수록 기존 기억을 덜 읽어요. 넘으면 덜 필요한 기억부터 이번 호출에서만 빼고, 저장된 기억은 그대로예요. 줄이면 입력 토큰이 줄지만 너무 작으면 이전 기억과 잇는 힘이 약해져요. 약속/비밀처럼 꼭 남기는 기억은 넘어도 남아요. 한국어는 모델마다 다르지만 대략 1자에 0.6토큰이에요. 0은 상한 없음."))),
      el("details", { class: "ac2-panel" }, el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "고급 설정, 비워 두면 기본값"),
        el("div", { class: "ac2-grid" },
          field("ac2-timeout", "응답 대기 시간(초)", timeout, el("div", { class: "ac2-help" }, "비우면 600초(10분)")), field("ac2-temperature", "Temperature", temperature), field("ac2-max-tokens", "Max Tokens", maxTokens),
          tierField, cacheField, gemini.node, ...local.nodes),
        field("ac2-extra-headers", "Extra Headers (JSON)", headers), field("ac2-extra-body", "Extra Body (JSON)", extra)));
    let chosenReasoning = cd ? cd.reasoning : view.critic.reasoning || "";
    // the saved role's capabilities fit the saved provider and model only;
    // a kept draft reads its own
    const readCapabilities = capabilityReader(reasoning, cd ? undefined : roleCapabilities(snapshot.json, "critic"), provider, model.value, chosenReasoning, url.value);
    const draw = () => {
      const p = info();
      notes.keep(provider);
      const isHost = provider === HOST_PROVIDER;
      fields.hidden = keyField.hidden = !p;
      const tiered = tierSupported(view.policy.tier_support, provider);
      tierField.hidden = !tiered;
      flex.none.hidden = !p || tiered;
      cacheField.hidden = true;
      local.sync(provider);
      gemini.sync(provider);
      host.node.hidden = !isHost;
      modelField.hidden = urlField.hidden = reasonField.hidden = isHost;
      lanesField.hidden = !lanesSupported || !p || isHost; // the host relay has no lanes of its own
      if (!p || isHost) { readCapabilities.skip(); if (isHost) keyField.hidden = true; return; }
      url.placeholder = p.default_url || "https://…/v1";
      urlHelp.textContent = p.needs_url ? "이 제공자는 주소를 꼭 넣어야 해요." : "비워 두면 기본 주소를 써요.";
      const keep = view.critic.provider === provider && view.critic.key_set;
      keyHelp.textContent = keep ? "저장된 키 끝 4자리 " + view.critic.key_last4 + ", 바꿀 때만 새로 넣으세요."
        : vaultHas(vault, provider, url.value.trim(), p.default_url) ? "이 제공자/주소로 저장해 둔 키가 있어요. 비워 두면 저장된 키를 써요."
        : provider === "copilot" ? "Copilot 앱(VS Code 등)으로 GitHub에 로그인해 받은 토큰을 넣어 주세요. GitHub 설정에서 만드는 일반 개인 토큰은 받아 주지 않을 수 있어요."
        : p.needs_key ? "API 키를 넣어 주세요." : "키가 필요 없으면 비워 두세요.";
      keyIn.hidden = keyLabel.hidden = provider === "vertex";
      keyJson.hidden = keyJsonLabel.hidden = provider !== "vertex";
      const asked = provider;
      return readCapabilities(provider, model.value, chosenReasoning, (caps) => { chosenReasoning = reasoning.value; cacheField.hidden = !caps.claude_cache_supported; notes.show(caps, asked); }, url.value);
    };
    reasoning.addEventListener("change", () => { chosenReasoning = reasoning.value; });
    model.addEventListener("input", draw);
    model.addEventListener("change", draw);
    url.addEventListener("change", draw); // the saved-key note follows the address

    // Embedding: AC1's providers; the choices, defaults and suggestions come
    // from the backend's view.
    const ev = view.embedding;
    const eproviders = view.embed_providers || [];
    let eprovider = embedDraft ? embedDraft.provider : ev.provider || "";
    const epick = choose("ac2-eprov", "임베딩 제공자", eproviders, "", eprovider, (id) => {
      eprovider = id;
      ekey.value = ""; ekeyJson.value = ""; // a key typed for another provider never goes to this one
      const p = eproviders.find((x) => x.id === id) || {};
      const back = ev.provider === id;
      emodel.value = back ? ev.model || "" : p.default_model || "";
      eurl.value = back ? ev.url || "" : "";
      if (!embedLanesEdited) embedLanes.value = back && ev.concurrency > 0 ? String(ev.concurrency) : "";
      syncEmbedKeyOrigin();
      edraw();
    });
    // the model: the provider's known models in a drop-down, the last choice
    // "직접 입력" (or no list) opens the text field; the text field holds
    // the value that is saved
    const OWN = "\u0000own";
    const embeddingForm = roleConnectionForm(embedDraft ? { ...ev, ...embedDraft } : ev, { ids: { model: "ac2-emodel", url: "ac2-eurl", key: "ac2-ekey", keyJson: "ac2-ekeyjson" },
      labels: { model: "임베딩 모델 이름", url: "임베딩 주소", key: "임베딩 API 키", keyJson: "임베딩 서비스 계정 JSON" }, provider: () => eprovider, providers: eproviders, json: true, modelPlaceholder: "모델 이름" });
    const { model: emodel, url: eurl, key: ekey, keyJson: ekeyJson, syncKeyOrigin: syncEmbedKeyOrigin } = embeddingForm;
    const embedLanes = lanesInput("ac2-embed-lanes", "임베딩 동시 요청 수", ev.concurrency, "자동 (현재 " + (ev.effective_concurrency || 4) + "개)");
    let embedLanesEdited = !!embedDraft && !!embedDraft.lanesEdited; // as the critic's
    embedLanes.addEventListener("input", () => { embedLanesEdited = true; });
    const emodelPick = el("select", { id: "ac2-emodelpick", "aria-label": "임베딩 모델", on: { change: () => {
      if (emodelPick.value !== OWN) emodel.value = emodelPick.value;
      emodel.hidden = emodelPick.value !== OWN;
    } } });
    const ekeyLabel = el("label", { class: "ac2-label", for: "ac2-ekey" }, "API 키");
    const ekeyJsonLabel = el("label", { class: "ac2-label", for: "ac2-ekeyjson" }, "서비스 계정 JSON");
    const eurlHelp = el("div", { class: "ac2-help" });
    const ekeyHelp = el("div", { class: "ac2-help" });
    const edraw = () => {
      const p = eproviders.find((x) => x.id === eprovider) || {};
      const known = (ev.suggestions || {})[eprovider] || [];
      const own = !known.includes(emodel.value);
      emodelPick.replaceChildren(...known.map((m) => el("option", { value: m }, m)).concat(el("option", { value: OWN }, "직접 입력")));
      emodelPick.value = own ? OWN : emodel.value;
      emodelPick.hidden = !known.length;
      emodel.hidden = known.length > 0 && !own;
      eurl.placeholder = p.default_url || "https://…/v1";
      eurlHelp.textContent = p.needs_url ? "이 제공자는 주소를 꼭 넣어야 해요." : "비워 두면 기본 주소를 써요.";
      const same = ev.provider === eprovider;
      ekeyHelp.textContent = same && ev.has_key && ev.key_source !== "env" ? "저장된 키 끝 4자리 " + ev.key_last4 + ", 바꿀 때만 새로 넣으세요."
        : same && ev.key_source === "env" ? "환경변수(VOYAGE_API_KEY)의 키를 쓰는 중, 여기에 넣으면 이 키를 써요."
        : p.needs_key ? "키가 없으면 임베딩 없이 단어와 연결로만 기억을 골라요." : "키가 필요 없으면 비워 두세요.";
      ekey.hidden = ekeyLabel.hidden = eprovider === "vertex";
      ekeyJson.hidden = ekeyJsonLabel.hidden = eprovider !== "vertex";
    };

    // how the backend sends model requests: one at a time or side by side
    const concurrency = el("select", { id: "ac2-concurrency", "aria-label": "요청 동시 실행" },
      ...policy.concurrency_modes.map((value) => el("option", { value }, ({ auto: "자동 (로컬/사설망/Tailscale 1개씩)", serial: "항상 1개씩 (개인 GPU, DDNS)", parallel: "병렬 (클라우드 API)" })[value] || value)));
    concurrency.value = view.request_concurrency || policy.concurrency_modes[0];
    // what the unsaved-edit question compares with: the saved values, also
    // when this form was drawn with a draft carried over
    let cleanConcurrency = concurrency.value, cleanEmbed = JSON.stringify([ev.provider || "", ev.model || "", ev.url || "", "", "", lanesOf(embedLanes)]);
    if (embedDraft) {
      emodel.value = embedDraft.model; eurl.value = embedDraft.url;
      ekey.value = embedDraft.key; ekeyJson.value = embedDraft.keyJson;
      concurrency.value = embedDraft.concurrency; embedLanes.value = embedDraft.lanes;
    }

    if (kept.concurrency) concurrency.value = kept.concurrency;
    const criticDraftObj = () => ({ provider, model: model.value, url: url.value, key: keyIn.value, keyJson: keyJson.value, reasoning: reasoning.value, retries: retries.value,
      knownChars: knownChars.value, timeout: timeout.value, temperature: temperature.value, maxTokens: maxTokens.value, headers: headers.value, extra: extra.value,
      tier: tier.value, cache: cache.value, flex: flex.get(), hostMode: host.mode(), hostPlugins: host.plugins(), lanes: criticLanes.value, numCtx: local.ctx.value, jsonHint: local.hint.value, geminiCacheOff: gemini.box.checked });
    // lanesOf beside the raw values: a number field shows unreadable text as ""
    const criticDraft = () => JSON.stringify([...Object.values(criticDraftObj()), lanesOf(criticLanes)]);
    const embedDraftSig = () => JSON.stringify([eprovider, emodel.value, eurl.value, ekey.value, ekeyJson.value, lanesOf(embedLanes)]);
    const draft = () => JSON.stringify([criticDraft(), embedDraftSig(), concurrency.value]);
    const hasCriticLanes = () => lanesSupported && !!provider && provider !== HOST_PROVIDER;
    // the form exactly as the save under way sends it (null: none)
    let saves = 0, submittingDraft = null;
    const formDirty = () => (submittingDraft !== null ? draft() !== submittingDraft
      : criticDraft() !== cleanCritic || embedDraftSig() !== cleanEmbed || concurrency.value !== cleanConcurrency);
    // every box with a save of its own, as drawn now: [publisher, prompt, presets]
    const ownBoxes = () => [...(tail || [keptNarrative, cprompt]), presetSlot.children[0]];
    const keepers = () => ownBoxes().map((b) => (boxUnsaved(b) ? b : null));
    const save = async () => {
      // a preset apply, save or delete under way finishes first, so this
      // save never races it and writes over the role it just set
      if (writing) return status.show(BUSY_TEXT, false);
      status.clear();
      const wrong = () => (!/^\d+$/.test(retries.value.trim()) ? ERR_TEXT.bad_retries : !/^\d+$/.test(knownChars.value.trim()) ? ERR_TEXT.bad_known_chars
        : (hasCriticLanes() && Number.isNaN(lanesOf(criticLanes))) || (lanesSupported && Number.isNaN(lanesOf(embedLanes))) ? ERR_TEXT.bad_concurrency_lanes : "");
      if (wrong()) return status.show(wrong(), false);
      submittingDraft = draft();
      try { await sendForm(++saves, wrong); } finally { submittingDraft = null; }
    };
    const sendForm = async (mine, wrong) => {
      // the write is held from the capability wait on, so a preset apply
      // cannot start and finish meanwhile and then be written over by this save
      let sent = null, sentParts = null;
      const r = await oneWrite(async () => {
        const capabilities = await readCapabilities.pending;
        if (!capabilities.ok) return { ok: true, _capErr: capabilities };
        // read after the wait: what is sent is what the form holds now
        if (wrong()) return { ok: true, _wrong: wrong() };
        const critic = { ...criticForm.get(), reasoning: reasoning.value || "", retries: Number(retries.value.trim()), known_chars: Number(knownChars.value.trim()) };
        critic.timeout_ms = timeout.value.trim() === "" ? null : Math.round(Number(timeout.value) * 1000);
        critic.temperature = temperature.value.trim() === "" ? null : Number(temperature.value);
        critic.max_tokens = maxTokens.value.trim() === "" ? null : Number(maxTokens.value);
        critic.extra_headers_json = headers.value; critic.extra_body_json = extra.value;
        critic.service_tier = tierSupported(view.policy.tier_support, provider) ? tier.value : "";
        critic.claude_prompt_cache = cache.value;
        Object.assign(critic, gemini.get(), local.get(provider));
        critic.flex_fallback_standard = flex.get();
        critic.allow_plugins = provider === HOST_PROVIDER && host.plugins();
        if (provider === HOST_PROVIDER) delete critic.key;
        if (!provider) { critic.model = ""; critic.url = ""; critic.reasoning = ""; }
        // the host relay: its mode goes as the model, no address or key
        if (provider === HOST_PROVIDER) { critic.model = host.mode(); critic.url = ""; critic.reasoning = ""; }
        if (hasCriticLanes()) critic.concurrency = lanesOf(criticLanes); // left out, the saved one stays
        const embedding = { ...embeddingForm.get(), ...(lanesSupported ? { concurrency: lanesOf(embedLanes) } : {}) };
        sent = submittingDraft = draft(); sentParts = [criticDraft(), embedDraftSig(), concurrency.value];
        return bridge("/v2/settings/models",{ method: "POST", body: JSON.stringify({ critic, embedding, request_concurrency: concurrency.value }) });
      }, null, status.node);
      if (r && (r._capErr || r._wrong)) { if (current() && mine === saves) status.show(r._wrong || errText(r._capErr), false); return; }
      if (!r.ok) { if (current() && mine === saves) status.show(u5Error(r), false); return; }
      refreshChip(); // a new critic or embedding may start work
      relayRefresh().catch(recordPluginError); // the host relay follows the roles that use it
      if (!current() || mine !== saves) return;
      clearLeave();
      if (draft() !== sent) {
        [cleanCritic, cleanEmbed, cleanConcurrency] = sentParts;
        status.show("저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요.", true);
        const narrative = tail ? tail[0] : await pendingNarrative;
        if (narrative && narrative.stale) narrative.stale(); // the critic it may borrow was just saved
        return;
      }
      keyIn.value = ""; keyJson.value = ""; ekey.value = ""; ekeyJson.value = "";
      const boxes = keepers();
      body.replaceChildren();
      await modelsTab(body, boxes, "평론가/임베딩 설정을 저장했어요. 다음 기억 생성과 다음 요청부터 적용돼요.", undefined, { selectedPresetId }); // a box with unsaved edits below is kept; the others are read again
    };
    const problem = view.critic.problem ? el("div", { class: "ac2-msg ac2-err" }, "지금 설정으로는 기억을 만들 수 없어요: " + (ERR_TEXT[view.critic.problem] || view.critic.problem)) : null;
    const sourceNote = view.critic.source === "flags" ? el("div", { class: "ac2-help" }, "지금은 백엔드 실행 옵션의 설정을 쓰는 중이에요. 여기서 저장하면 이 설정을 써요.") : null;
    // the critic's prompt sits in the critic's box, as the publisher's does
    // in the publisher's
    const cprompt = keptPrompt || await promptBox("critic", snapshot);
    if (!current()) return;
    const presetSlot = el("div");
    // the critic form as first drawn; a kept draft is always carried again
    let initialCriticDraft = null, cleanCritic = null; // cleanCritic stays null for a kept draft: unsaved
    const criticChanged = () => !!cd || criticDraft() !== initialCriticDraft;
    // selectId: the preset to show after the reload (none: the one shown)
    const reload = async (message, target, sent, selectId) => {
      if (!current()) return;
      if (selectId !== undefined) selectedPresetId = selectId;
      clearLeave();
      if (target === "critic") {
        // the preset is saved but not on the form: no value shown is the saved one
        if (criticDraft() !== sent) {
          cleanCritic = null;
          status.show(message + " 새로 바꾼 값은 아직 저장하지 않았어요.", true);
          const narrative = tail ? tail[0] : await pendingNarrative;
          if (narrative && narrative.stale) narrative.stale(); // the critic it may borrow was just replaced
          return;
        }
        const draft = { provider: eprovider, model: emodel.value, url: eurl.value, key: ekey.value, keyJson: ekeyJson.value, concurrency: concurrency.value, lanes: embedLanes.value, lanesEdited: embedLanesEdited };
        const boxes = keepers();
        const unsaved = embedDraftSig() !== cleanEmbed || concurrency.value !== cleanConcurrency;
        body.replaceChildren();
        await modelsTab(body, boxes, message, draft, { selectedPresetId, unsaved });
        return;
      }
      if (target === "embedding" && embedDraftSig() === sent) {
        // the embedding form shows the applied preset; unsaved critic,
        // publisher and prompt edits and the concurrency stay
        const boxes = keepers();
        const carryOn = { selectedPresetId, criticDraft: criticChanged() ? criticDraftObj() : null, criticLanesEdited, concurrency: concurrency.value, embeddingOnly: true,
          unsaved: criticDraft() !== cleanCritic || concurrency.value !== cleanConcurrency };
        body.replaceChildren();
        await modelsTab(body, boxes, message, undefined, carryOn);
        return;
      }
      if (target === "embedding") cleanEmbed = null; // as the critic's above
      const latest = await settingsView();
      const fresh = settingsPart(latest, "presets");
      const freshVault = fresh.ok && fresh.json && Array.isArray(fresh.json.vault) ? fresh.json.vault : vault;
      const freshDecPart = settingsPart(latest, "decision");
      const freshDec = freshDecPart.ok && freshDecPart.json ? freshDecPart.json : decView;
      const freshModels = settingsPart(latest, "models");
      const activeView = freshModels.ok && freshModels.json ? { ...freshModels.json, policy: latest.json.policy,
        critic: roleSettings(latest.json, "critic", freshModels.json.critic), embedding: roleSettings(latest.json, "embedding", freshModels.json.embedding) } : view;
      if (!current()) return;
      // an editor with unsaved edits stays open; only the saved presets are drawn again
      const shownPresets = presetSlot.children[0];
      if (boxUnsaved(shownPresets)) shownPresets.update(fresh, freshVault, selectedPresetId, activeView, freshDec);
      else presetSlot.replaceChildren(presetsBox(fresh, activeView, freshVault, reload, freshDec, selectedPresetId));
      if (target === "embedding") return status.show(message + " 새로 바꾼 값은 아직 저장하지 않았어요.", true);
      // the publisher's box is drawn only where this screen holds it (설정 > AI 모델 does not: 답 도와주기 reads it when opened)
      const narrative = target === "narrative" ? (tail ? tail[0] : await pendingNarrative) : null;
      if (narrative) await narrative.reloadConnection(sent, latest);
      status.show(message, true);
    };
    reload.connectionDraft = (target) => target === "critic" ? criticDraft() : target === "embedding" ? embedDraftSig() : target === "narrative" && tail && tail[0] ? tail[0].connectionDraft?.() : undefined;
    reload.select = (id) => { selectedPresetId = id; };
    if (keptPresets) { keptPresets.follow(reload); keptPresets.update(catalog, vault, selectedPresetId, view, decView); }
    presetSlot.append(keptPresets || presetsBox(catalog, view, vault, reload, decView, selectedPresetId));
    const embedLanesField = field("ac2-embed-lanes", LANES_LABEL, embedLanes, el("div", { class: "ac2-help" }, "채팅이 많을 때 한꺼번에 보내는 임베딩 요청 상한이에요. 실시간 기억 검색은 항상 백그라운드 인덱싱보다 먼저 처리돼요."));
    embedLanesField.hidden = !lanesSupported;
    const criticTest = modelTest("critic", () => criticDraft() !== cleanCritic, current, criticDraft);
    const embedTest = modelTest("embedding", () => embedDraftSig() !== cleanEmbed, current, embedDraftSig);
    body.append(
      presetSlot,
      criticTest.follow(el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "기억을 만드는 모델: 평론가, 대화를 읽고 기억을 만듭니다"),
        field("ac2-cprov", "제공자", pick), sourceNote, problem, fields, keyField,
        criticTest, cprompt)),
      embedTest.follow(el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "임베딩 모델, 뜻이 비슷한 기억 찾기"),
        el("div", { class: "ac2-grid" }, field("ac2-eprov", "제공자", epick), field("ac2-emodelpick", "모델", emodelPick, emodel)),
        field("ac2-eurl", "주소", eurl, eurlHelp),
        el("div", { class: "ac2-field" }, ekeyLabel, ekey, ekeyJsonLabel, ekeyJson, ekeyHelp),
        embedLanesField,
        el("div", { class: "ac2-help" }, "임베딩을 바꾸면 그 모델의 벡터를 새로 만들어요. 그동안 기억은 단어와 연결로 골라요."),
        embedTest)),
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "요청 동시 실행"), field("ac2-concurrency", "모델 요청을 보내는 방식", concurrency,
        el("div", { class: "ac2-help" }, "로컬 GPU에서 여러 요청이 한꺼번에 들어와 느려지거나 끊길 때 1개씩 차례대로 보냅니다. 외부 개인 주소(DDNS 등)로 집 PC에 연결할 때는 「항상 1개씩」을 고르세요."),
        lanesSupported ? null : el("div", { class: "ac2-help" }, lanesUnsupportedText()))),
      status.node,
      el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: save } }, "평론가/임베딩 저장")));
    draw();
    edraw();
    initialCriticDraft = criticDraft();
    if (!cd) cleanCritic = initialCriticDraft;
    // unsaved edits here: the three forms of this save, the boxes with their
    // own saves (publisher, prompts), and an open preset editor
    setDirtyCheck(body, () => formDirty() || ownBoxes().some(boxDirty));
    if (done) status.show(done, true);
    if (!kept.embeddingOnly && keptNarrative && keptNarrative.stale) keptNarrative.stale(); // the critic it may borrow was just saved
    // body.noNarrative (설정 > AI 모델): the publisher is not drawn here
    const pendingNarrative = body.noNarrative ? null : keptNarrative || narrativeBox(snapshot);
    tail = [await pendingNarrative, cprompt];
    if (current() && tail[0]) body.append(tail[0]);
  }

  // 1.10 saved keys' places: whether the vault holds a key for this
  // provider at this address's origin (the default address when empty)
  function originOfUrl(u) {
    try { return new URL(String(u || "")).origin.toLowerCase(); } catch (_) { return ""; }
  }
  function presetMatchesConn(p, conn, isHost = p.provider === HOST_PROVIDER) {
    if (!conn || p.provider !== conn.provider || p.model !== conn.model) return false;
    const origin = originOfUrl(conn.url || conn.origin);
    const saved = originOfUrl(p.origin || p.url);
    return isHost || !origin || !saved || origin === saved;
  }
  function bindDraftKeys(url, defaultUrl, ...keys) {
    const effectiveOrigin = () => {
      const address = url.value.trim() || defaultUrl() || "";
      const origin = originOfUrl(address);
      return origin && origin !== "null" ? origin : address;
    };
    let origin = effectiveOrigin();
    const sync = () => {
      const next = effectiveOrigin();
      if (next !== origin) {
        origin = next;
        for (const key of keys) key.value = "";
      }
    };
    url.addEventListener("input", sync);
    url.addEventListener("change", sync);
    return sync;
  }
  function vaultHas(vault, providerId, url, defaultUrl) {
    const o = originOfUrl(url || defaultUrl || "");
    return !!o && (vault || []).some((v) => v && v.provider === providerId && v.has_key && String(v.origin || "").toLowerCase() === o);
  }
  function relayStatusText() {
    if (!relayAvailable()) return "RisuAI 모델 릴레이: 이 RisuAI 버전에는 runLLMModel이 없어 쓸 수 없어요.";
    if (!relay.roles.length) return "RisuAI 모델 릴레이: 쓰는 역할이 없어 대기하지 않아요.";
    const names = { critic: "평론가", narrative: "출판사", preprocess: "전처리", decision: "판정" };
    return "RisuAI 모델 릴레이: " + (relay.running ? "대기 중" : "멈춤") + ", " + relay.roles.map((r) => names[r] || r).join(", ")
      + (relay.jobs ? ", 처리 " + relay.jobs + "건" : "") + (relay.late ? ", 시간이 지나 쓰지 못한 답 " + relay.late + "건" : "") + (relay.error ? ", 마지막 오류 " + relay.error : "");
  }
  // 1.10 named presets (Models tab): one picker for the saved presets, the
  // chosen one's card, create/edit/delete, and apply to a role in one click.
  // A preset is a language, decision or embedding model (its kind); a saved
  // key is told only as "키 저장됨".
  const PRESET_TARGET_LABELS = { critic: "평론가", narrative: "출판사", preprocess: "전처리", decision: "판정", embedding: "임베딩" };
  const PRESET_KINDS = ["chat", "decision", "embedding"];
  const PRESET_KIND_LABELS = { chat: "언어 모델", decision: "판정 모델", embedding: "임베딩 모델" };
  const PRESET_KIND_HELP = { chat: "평론가, 출판사, 전처리 역할에 적용할 수 있어요.", decision: "판정 모델 역할에만 적용할 수 있어요.",
    embedding: "임베딩 역할에만 적용할 수 있어요. 적용하면 새 모델 기준으로 벡터를 다시 만들어요." };
  // decView: the decision settings (its providers and host relay); selectedId:
  // the preset shown, the first when it is gone
  function presetsBox(catalog, view, vault, reload, decView, selectedId) {
    const box = el("div", { class: "ac2-box", id: "ac2-presets" }, el("div", { class: "ac2-label" }, "모델 프리셋, 이름 붙인 연결을 저장하고 역할에 한 번에 적용"));
    const note = msgBox();
    if (!catalog.ok) { box.append(note.node); note.show(errText(catalog), false); return box; }
    const dv = decView || {};
    let activeView = view, activeDecision = decView;
    const chatProviders = (view.providers || []).concat(view.host_provider ? [{ ...view.host_provider, label: HOST_LABEL }] : []);
    const decProviders = (dv.providers || []).concat(dv.host_provider ? [{ ...dv.host_provider, label: HOST_LABEL }] : []);
    const embedProviders = view.embed_providers || [];
    const kindProviders = (kind) => (kind === "decision" ? decProviders : kind === "embedding" ? embedProviders : chatProviders);
    const presetKindOf = (p) => (PRESET_KINDS.includes(p.kind) ? p.kind
      : chatProviders.some((x) => x.id === p.provider) ? "chat"
      : decProviders.some((x) => x.id === p.provider) ? "decision"
      : embedProviders.some((x) => x.id === p.provider) ? "embedding" : "chat");
    const provLabel = (kind, id) => (kindProviders(kind).find((p) => p.id === id) || {}).label || id;
    // Go's supported_targets is the answer when given, an empty list too (no
    // role takes it); the provider map is only for a preset that lacks it
    const targetsOf = (p) => (Array.isArray(p.supported_targets) ? p.supported_targets : ((view.policy.preset_targets || {})[p.provider] || []));
    // the kinds Go offers (policy.preset_kinds); all of them when it tells none
    const goKinds = Array.isArray(view.policy && view.policy.preset_kinds) ? view.policy.preset_kinds.filter((k) => PRESET_KINDS.includes(k)) : [];
    const offeredKinds = goKinds.length ? goKinds : PRESET_KINDS;
    // a save under way in the open editor (its capability check included)
    let mine = false;
    // unsaved edits in the open editor (none without one), and of those the
    // ones leaving would lose: the values a save has already sent are not
    let editorDirty = null, editorSending = null;
    box.unsaved = () => editor.children.length > 0 && !!editorDirty && editorDirty();
    box.dirty = () => box.unsaved() && !(editorSending && editorSending());
    // the preset the open editor is about ("" for a new one)
    let editingId = "";
    const modelLabelOf = (p, kind) => (p.provider === HOST_PROVIDER && kind !== "embedding" ? HOST_MODE_TEXT[p.model] || p.model : p.model);
    const list = el("div", { class: "ac2-list" });
    const editor = el("div");
    let presets = (catalog.json && catalog.json.presets) || [];
    const apply =(p, target, name, slot) => askHere(slot, "‘" + p.name + "’ 프리셋을 " + name + " 연결에 적용할까요? 지금 " + name + " 설정의 제공자/모델/주소/키가 이 프리셋 값으로 바뀌어요."
      + (target === "preprocess" || target === "narrative" ? " ‘평론가 연결 대신 따로 설정’이 켜져요." : "")
      + (target === "embedding" ? " 임베딩이 바뀌면 새 모델 기준으로 벡터를 다시 만들어요." : "")
      + (backendHasLanes(activeView) && ((target === "critic" && p.provider !== HOST_PROVIDER) || target === "embedding") ? " 동시 요청 수도 " + (p.concurrency > 0 ? p.concurrency + "개로" : "자동으로") + " 바뀌어요." : ""), "적용", async () => {
      const sent = reload.connectionDraft(target);
      const r = await bridge("/v2/models/presets/apply", { method: "POST", body: JSON.stringify({ id: p.id, target }) });
      if (!r.ok) return r;
      if (target === "critic" || target === "embedding") refreshChip();
      relayRefresh().catch(recordPluginError);
      await reload("‘" + p.name + "’ 프리셋을 " + name + " 연결에 적용했어요. 다음 요청부터 적용돼요.", target, sent, p.id);
      return { ok: true };
    }, true);
    const remove = (p, slot) => askHere(slot, "‘" + p.name + "’ 프리셋을 지울까요?", "삭제", async () => {
      const r = await bridge("/v2/models/presets/delete", { method: "POST", body: JSON.stringify({ id: p.id }) });
      if (!r.ok) return r;
      if (editingId === p.id) editor.replaceChildren(); // its editor goes with it, never saved back
      await reload("‘" + p.name + "’ 프리셋을 지웠어요.", undefined, undefined, null); // the deleted id is not kept as chosen
      return { ok: true };
    });
    const providerOptions = (items) => items.map((o) => el("option", { value: o.id }, o.label + (o.recommended ? " (권장)" : "") + (o.detail ? ", " + o.detail : "")));
    const edit = (p) => {
      if (busyHere(editor) || mine) return;
      const cur = p || { id: "", name: "", provider: "", model: "", url: "", has_key: false, reasoning: "", options: {} };
      const o = cur.options || {};
      const id = "ac2-pre";
      let curKind = p ? presetKindOf(p) : offeredKinds[0];
      let kind = curKind;
      // a saved decision provider the backend no longer offers (the local
      // Ollama) stays choosable for the preset that has it
      const listFor = (k) => {
        const items = kindProviders(k);
        if (p && k === "decision" && k === curKind && cur.provider && !items.some((x) => x.id === cur.provider)) {
          // its address stands in for the default the backend no longer tells,
          // so the saved key it holds can still be told and cleared
          return items.concat([{ id: cur.provider, label: cur.provider, key_optional: cur.provider === "ollama",
            default_url: cur.provider === "ollama" ? "http://127.0.0.1:11434" : (cur.url || cur.origin || "") }]);
        }
        return items;
      };
      const pinfo = () => listFor(kind).find((x) => x.id === prov.value) || null;
      let isHostNow = cur.provider === HOST_PROVIDER && curKind !== "embedding";
      const enote = msgBox();
      const kindHelp = setHelp(PRESET_KIND_HELP[kind]);
      // the offered kinds; a preset of a kind no longer offered keeps its own
      const kinds = offeredKinds.includes(curKind) ? offeredKinds : PRESET_KINDS.filter((k) => offeredKinds.includes(k) || k === curKind);
      const kindBtns = kinds.map((k) => el("button", { type: "button", "data-kind": k, "aria-pressed": String(k === kind), on: { click: () => setKind(k) } }, PRESET_KIND_LABELS[k]));
      const kindSeg = el("div", { class: "ac2-seg", id: id + "-kind", role: "group", "aria-label": "프리셋 모델 종류" }, ...kindBtns);
      const name = el("input", { id: id + "-name", value: cur.name || "", autocomplete: "off", "aria-label": "프리셋 이름" });
      const prov = setSelect(id + "-prov", "프리셋 제공자", [{ id: "", label: "선택" }].concat(listFor(kind)), cur.provider);
      const model = el("input", { id: id + "-model", value: isHostNow ? "" : cur.model || "", autocomplete: "off", "aria-label": "프리셋 모델" });
      const url = el("input", { id: id + "-url", value: isHostNow ? "" : cur.url || "", autocomplete: "off", "aria-label": "프리셋 주소", placeholder: "비워 두면 기본 주소" });
      const key = el("input", { id: id + "-key", type: "password", autocomplete: "off", "aria-label": "프리셋 API 키" });
      const keyJson = el("textarea", { id: id + "-keyjson", rows: "4", class: "ac2-area", "aria-label": "프리셋 서비스 계정 JSON" });
      const syncKeyOrigin = bindDraftKeys(url, () => pinfo()?.default_url, key, keyJson);
      const clear = el("input", { type: "checkbox", id: id + "-clear", class: "ac2-check" });
      const keyHelp = setHelp("");
      const keyRow = el("div", { class: "ac2-top", style: "align-items:center" }, clear, el("label", { class: "ac2-label", for: id + "-clear" }, "저장된 키 지우기"));
      const reasoning = el("select", { id: id + "-reason", "aria-label": "프리셋 추론" });
      const tier = el("select", { id: id + "-tier", "aria-label": "프리셋 Service Tier" }, ...tierOptions());
      tier.value = curKind === "chat" ? o.service_tier || "" : "";
      const lanes = lanesInput(id + "-lanes", "프리셋 동시 요청 수", cur.concurrency, "자동");
      // a decision model and the host relay have no lanes of their own
      const takesLanes = () => !!prov.value && (kind === "embedding" || (kind === "chat" && prov.value !== HOST_PROVIDER));
      const lanesSupported = backendHasLanes(activeView); // as the editor opened
      const hasLanes = () => lanesSupported && takesLanes();
      const flex = flexExtra(id + "-tier", curKind === "chat" ? o.flex_fallback_standard : undefined);
      const host = hostFields(id + "-host", "프리셋", view.host_modes || dv.host_modes, isHostNow ? cur.model : "", isHostNow && o.allow_plugins);
      // the embedding model: the provider's known models in a drop-down, the
      // last choice "직접 입력" (or no list) opens the text field, which holds
      // the value saved
      const OWN = "\u0000own";
      const emodelPick = el("select", { id: id + "-emodelpick", "aria-label": "프리셋 임베딩 모델 선택", on: { change: () => {
        if (emodelPick.value !== OWN) model.value = emodelPick.value;
        model.hidden = emodelPick.value !== OWN;
      } } });
      const syncPick = () => {
        const known = kind === "embedding" ? ((view.embedding && view.embedding.suggestions) || {})[prov.value] || [] : [];
        const own = !known.includes(model.value);
        emodelPick.replaceChildren(...known.map((m) => el("option", { value: m }, m)).concat(el("option", { value: OWN }, "직접 입력")));
        emodelPick.value = own ? OWN : model.value;
        emodelPick.hidden = !known.length;
        model.hidden = known.length > 0 && !own;
      };
      const notes = connectionNotes();
      const modelF = setField(id + "-model", "모델", emodelPick, model), urlF = setField(id + "-url", "주소", url, notes.address), reasonF = setField(id + "-reason", "추론", reasoning);
      const keyF = setField(id + "-key", "API 키", key, keyJson, keyHelp, keyRow, setHelp("키는 백엔드에 암호화해 저장하고 화면에는 보이지 않아요."));
      const tierF = setField(id + "-tier", "Service Tier", tier, flex.node, notes.tiers);
      const lanesF = setField(id + "-lanes", LANES_LABEL, lanes, setHelp("평론가나 임베딩에 적용하면 이 수로 바뀌어요 (1~64)."));
      const lanesNote = setHelp(lanesUnsupportedText());
      let chosen = curKind === "chat" ? cur.reasoning || "" : "";
      const readCapabilities = capabilityReader(reasoning);
      const pdraw = () => {
        const pi = pinfo();
        const isChat = kind === "chat";
        const isHost = prov.value === HOST_PROVIDER && (kind === "chat" || kind === "decision");
        host.node.hidden = !isHost;
        modelF.hidden = urlF.hidden = keyF.hidden = isHost || !pi;
        reasonF.hidden = !isChat || isHost || !pi;
        const tiered = isChat && tierSupported(view.policy.tier_support, prov.value);
        tierF.hidden = !tiered;
        lanesF.hidden = !hasLanes();
        lanesNote.hidden = lanesSupported || !takesLanes();
        flex.none.hidden = !isChat || !pi || tiered;
        const saved = !!(p && p.has_key && curKind === kind && p.provider === prov.value && originOfUrl(url.value.trim() || pi?.default_url) === p.origin);
        keyRow.hidden = !saved;
        key.hidden = prov.value === "vertex";
        keyJson.hidden = prov.value !== "vertex";
        if (pi && !isHost) {
          url.placeholder = pi.default_url || "https://…/v1";
          keyHelp.textContent = saved ? "키 저장됨, 바꿀 때만 새로 넣으세요."
            : isChat && vaultHas(vault, prov.value, url.value.trim(), pi.default_url) ? "이 제공자/주소로 저장해 둔 키가 있어요. 다만 프리셋은 여기에 넣은 키만 써요."
            : kind === "decision" ? (pi.key_optional ? "이 PC의 Ollama가 ollama.com에 로그인되어 있으면 키 없이 써요." : "API 키를 넣어 주세요.")
            : pi.needs_key ? "API 키를 넣어 주세요." : "키가 필요 없으면 비워 두세요.";
        }
        if (!pi || isHost || !isChat) { readCapabilities.skip(); notes.show(null, ""); return undefined; }
        const asked = prov.value;
        notes.keep(asked);
        return readCapabilities(asked, model.value, chosen, (caps) => { chosen = reasoning.value; notes.show(caps, asked); }, url.value);
      };
      // a key typed for one kind or provider never goes to another
      const dropKeys = () => { key.value = ""; keyJson.value = ""; clear.checked = false; };
      const setKind = (k) => {
        if (mine || k === kind) return undefined; // the kind stays while its save runs
        kind = k;
        for (const b of kindBtns) b.setAttribute("aria-pressed", String(b.getAttribute("data-kind") === k));
        kindHelp.textContent = PRESET_KIND_HELP[k];
        dropKeys();
        const items = listFor(k);
        prov.replaceChildren(...providerOptions([{ id: "", label: "선택" }].concat(items)));
        if (k === curKind && cur.provider && items.some((x) => x.id === cur.provider)) {
          // back to the preset's own kind: its saved values return, typed keys stay cleared
          prov.value = cur.provider;
          model.value = isHostNow ? "" : cur.model || "";
          url.value = isHostNow ? "" : cur.url || "";
          chosen = curKind === "chat" ? cur.reasoning || "" : "";
          tier.value = curKind === "chat" ? o.service_tier || "" : "";
          lanes.value = cur.concurrency > 0 ? String(cur.concurrency) : "";
        } else {
          prov.value = ""; model.value = ""; url.value = ""; chosen = ""; tier.value = ""; lanes.value = "";
        }
        syncKeyOrigin();
        syncPick();
        return pdraw();
      };
      // the provider a save under way sends; the picker returns to it
      let lockedProv = null;
      prov.addEventListener("change", () => {
        if (mine) { if (lockedProv != null) prov.value = lockedProv; return undefined; }
        dropKeys();
        const back = kind === curKind && prov.value === cur.provider;
        if ((kind === "decision" && prov.value !== HOST_PROVIDER) || kind === "embedding") {
          const pi = pinfo();
          model.value = back ? (isHostNow ? "" : cur.model || "") : (pi && pi.default_model) || "";
        } else if (kind === "chat" && back) {
          model.value = isHostNow ? "" : cur.model || "";
        }
        // an address typed or saved for one provider never routes another's
        // requests (or its key) there
        url.value = back ? (isHostNow ? "" : cur.url || "") : "";
        syncKeyOrigin();
        chosen = back && kind === "chat" ? cur.reasoning || "" : "";
        lanes.value = back && cur.concurrency > 0 ? String(cur.concurrency) : ""; // the number fits the service it was set for
        syncPick();
        return pdraw();
      });
      reasoning.addEventListener("change", () => { chosen = reasoning.value; });
      model.addEventListener("input", pdraw);
      url.addEventListener("change", pdraw);
      const save = async () => {
        if (mine) return enote.show("앞의 저장이 끝난 뒤 다시 눌러 주세요.", false);
        if (writing) return enote.show(BUSY_TEXT, false);
        enote.clear();
        if (!name.value.trim()) return enote.show(ERR_TEXT.invalid_preset, false);
        if (!prov.value) return enote.show("제공자를 골라 주세요.", false);
        const badLanes = () => hasLanes() && Number.isNaN(lanesOf(lanes));
        if (badLanes()) return enote.show(ERR_TEXT.bad_concurrency_lanes, false);
        syncKeyOrigin();
        // held from the capability check through the catalog reload: the
        // kind, the provider, closing, the picker, another editor, a second
        // click, and every other write (apply, delete) wait until this save ends
        mine = true; lockedProv = prov.value;
        let res;
        try {
          res = await oneWrite(async () => {
            const capabilities = await pdraw();
            if (!editor.isConnected || editor.children[0] !== panel) return { ok: true, _aborted: true }; // closed meanwhile
            if (capabilities && !capabilities.ok) return { ok: true, _capErr: capabilities };
            if (badLanes()) return { ok: true, _wrong: ERR_TEXT.bad_concurrency_lanes }; // typed during the wait
            const req = request(), sentKey = key.value, sentJson = keyJson.value;
            const sentPlain = plain(), sentReason = reasoning.value;
            editorSending = () => plain() === sentPlain && reasoning.value === sentReason;
            const r = await bridge("/v2/models/presets", { method: "POST", body: JSON.stringify(req) });
            if (!r.ok) return r;
            // from here on the saved values are what an edit is told from:
            // the form holds more only when it was typed in after these were sent
            if (key.value === sentKey) key.value = "";
            if (keyJson.value === sentJson) keyJson.value = "";
            if (req.clear_key) clear.checked = false;
            const { key: _k, clear_key: _c, id: _i, ...stored } = req;
            const typedMore = plain() !== JSON.stringify({ ...(cur.id ? { id: cur.id } : {}), ...stored, reasoning: "" }) || reasoning.value !== sentReason;
            Object.assign(cur, { ...stored, ...(r.json && r.json.id ? r.json : {}) });
            openedPlain = JSON.stringify({ ...(cur.id ? { id: cur.id } : {}), ...stored, reasoning: "" });
            openedReason = sentReason;
            if (typedMore) { // the editor stays open and goes on from the saved preset
              p = cur; editingId = cur.id;
              curKind = kind; isHostNow = cur.provider === HOST_PROVIDER && curKind !== "embedding";
              Promise.resolve(pdraw()).catch(recordPluginError);
            }
            await reload("‘" + req.name + "’ 프리셋을 저장했어요.", undefined, undefined, (r.json && r.json.id) || undefined);
            return { ok: true };
          }, null, enote.node);
        } finally { mine = false; lockedProv = null; editorSending = null; }
        if (res && res._aborted) return undefined;
        if (res && res._capErr) return enote.show(errText(res._capErr), false);
        if (res && res._wrong) return enote.show(res._wrong, false);
        if (!res || !res.ok) return enote.show(errText(res), false);
        return undefined;
      };
      const request = () => {
        const isHost = prov.value === HOST_PROVIDER && kind !== "embedding";
        const req = { ...(cur.id ? { id: cur.id } : {}), kind, name: name.value.trim(), provider: prov.value };
        if (kind === "chat") {
          Object.assign(req, { model: isHost ? host.mode() : model.value.trim(), url: isHost ? "" : url.value.trim(), reasoning: isHost ? "" : reasoning.value || "",
            options: { ...(curKind === "chat" ? o : {}), service_tier: tierSupported(view.policy.tier_support, prov.value) ? tier.value : "", flex_fallback_standard: flex.get(), allow_plugins: isHost && host.plugins() } });
        } else if (kind === "decision") {
          Object.assign(req, { model: isHost ? host.mode() : model.value.trim(), url: isHost ? "" : url.value.trim(), reasoning: "", options: isHost ? { allow_plugins: host.plugins() } : {} });
        } else {
          Object.assign(req, { model: model.value.trim(), url: url.value.trim(), reasoning: "", options: {} });
        }
        if (hasLanes()) req.concurrency = lanesOf(lanes);
        const k = (prov.value === "vertex" ? keyJson.value : key.value).trim();
        if (!isHost && k) req.key = k;
        else if (!isHost && clear.checked && !keyRow.hidden) req.clear_key = true;
        return req;
      };
      const panel = el("div", { class: "ac2-panel ac2-editing" },
        el("div", { class: "ac2-label" }, p ? "프리셋 수정" : "새 프리셋"),
        el("div", { class: "ac2-field" }, el("div", { class: "ac2-label" }, "모델 종류"), kindSeg, kindHelp),
        el("div", { class: "ac2-grid" }, setField(id + "-name", "이름", name), setField(id + "-prov", "제공자", prov)),
        host.node, flex.none,
        el("div", { class: "ac2-grid" }, modelF, urlF, reasonF, keyF, tierF, lanesF),
        lanesNote,
        enote.node,
        el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "프리셋 저장"),
          el("button", { type: "button", class: "ac2-btn", on: { click: () => (mine ? enote.show("저장이 끝난 뒤 닫을 수 있어요.", false) : editor.replaceChildren()) } }, "취소")));
      editor.replaceChildren(panel);
      editingId = cur.id;
      syncPick();
      const ready = pdraw();
      // the first capability read fills the reasoning choice (its select is
      // off until then), so the value it settles on is not an edit
      const plain = () => JSON.stringify({ ...request(), reasoning: "" });
      let openedPlain = plain();
      let openedReason = null;
      Promise.resolve(ready).then(() => { openedReason = reasoning.value; }).catch(recordPluginError);
      editorDirty = () => plain() !== openedPlain || (openedReason !== null && reasoning.value !== openedReason);
    };
    // the chosen preset's card: what it connects to, and the roles it applies to
    const card = (p) => {
      const slot = el("div");
      const kind = presetKindOf(p);
      const isHost = p.provider === HOST_PROVIDER && kind !== "embedding";
      const o = p.options || {};
      return el("div", { class: "ac2-item", "data-preset": p.id },
        el("div", { class: "ac2-top" },
          el("div", { class: "ac2-main" }, el("div", { class: "ac2-title2" }, p.name),
            el("div", { class: "ac2-meta" }, [provLabel(kind, p.provider), modelLabelOf(p, kind), isHost ? "" : p.origin, p.concurrency > 0 ? "동시 " + p.concurrency + "개" : ""].filter(Boolean).join(", "))),
          el("div", { class: "ac2-tags" }, tag(PRESET_KIND_LABELS[kind] || kind, kind === "decision" ? "ok" : kind === "embedding" ? "blu" : "acc"),
            p.has_key ? tag("키 저장됨", "acc") : null,
            kind === "chat" && o.service_tier ? tag(o.service_tier, o.service_tier === "flex" ? "blu" : null) : null,
            isHost && o.allow_plugins ? tag("플러그인 허용", "warn") : null)),
        // the roles on the left; changing or deleting the preset itself apart from them
        el("div", { class: "ac2-acts" }, el("span", { class: "ac2-help" }, "적용:"),
          ...targetsOf(p).map((t) => sbtn(PRESET_TARGET_LABELS[t] || t, () => apply(p, t, PRESET_TARGET_LABELS[t] || t, slot))),
          el("div", { class: "ac2-manage" }, sbtn("수정", () => edit(p)), sbtn("삭제", () => remove(p, slot), "ac2-danger"))),
        slot);
    };
    const pickerSlot = el("div"), addSlot = el("div", { class: "ac2-acts" });
    // the picker and the chosen preset's card; the editor is apart, so drawing
    // these again leaves it as it is
    const drawPresets = () => {
      pickerSlot.hidden = !presets.length;
      addSlot.hidden = presets.length > 0;
      if (!presets.length) {
        pickerSlot.replaceChildren();
        addSlot.replaceChildren(sbtn("+ 새 프리셋", () => edit(null)));
        list.replaceChildren(el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" }, "저장한 프리셋이 없어요.")));
        return;
      }
      addSlot.replaceChildren();
      const active = (conn) => presets.find((p) => presetMatchesConn(p, conn));
      const shown = presets.find((p) => p.id === selectedId) || (selectedId == null && (active(activeView.critic) || active(activeView.embedding) || active(activeDecision))) || presets[0];
      let currentShownId = shown.id;
      const pick = el("select", { id: "ac2-pre-select", "aria-label": "저장한 프리셋 선택", style: "flex:1 1 200px;min-width:0;max-width:100%", on: { change: () => {
        // a save under way keeps its preset shown beside its editor
        if (mine || busyHere(editor)) { pick.value = currentShownId; return; }
        const p = presets.find((x) => x.id === pick.value) || presets[0];
        currentShownId = p.id;
        editor.replaceChildren(); // an open editor never stays on a preset no longer shown
        if (reload.select) reload.select(p.id);
        list.replaceChildren(card(p)); // a confirmation left open for the previous preset goes with its card
      } } }, ...presets.map((p) => {
        const kind = presetKindOf(p);
        const modelLabel = modelLabelOf(p, kind);
        const used = [activeView.critic, activeView.embedding, activeDecision].some((conn) => presetMatchesConn(p, conn));
        return el("option", { value: p.id }, "[" + (PRESET_KIND_LABELS[kind] || kind) + "] " + p.name + (modelLabel ? " (" + modelLabel + ")" : "") + (used ? " (사용 중)" : ""));
      }));
      pick.value = shown.id;
      pickerSlot.replaceChildren(el("div", { class: "ac2-row", style: "align-items:center" }, pick, sbtn("+ 새 프리셋", () => edit(null))));
      list.replaceChildren(card(shown));
    };
    drawPresets();
    // for a box kept with an open editor: the screen it now belongs to, and
    // the presets as read again
    box.follow = (next) => { reload = next; };
    box.update = (fresh, freshVault, id, nextView = activeView, nextDecision = activeDecision) => {
      vault = freshVault; selectedId = id;
      activeView = nextView; activeDecision = nextDecision;
      if (!fresh.ok) return note.show(errText(fresh), false); // the presets last read stay
      note.clear();
      presets = (fresh.json && fresh.json.presets) || [];
      drawPresets();
    };
    box.append(...nodes(setHelp("자주 쓰는 연결을 언어 모델, 판정 모델, 임베딩 모델로 나누어 저장하고 역할에 한 번에 적용해요. 적용하면 그 역할의 설정이 프리셋 값으로 바뀌어요."),
      pickerSlot, list, addSlot, editor, note.node, setHelp(relayStatusText())));
    return box;
  }

  // A role's connection test: one call to the connection as saved, so a form
  // holding other values (unsaved()) is told to save first. The button stays
  // off until the answer, and a form drawn again meanwhile sends none for the
  // same role (modelTesting), so a second click is never a second paid call.
  // sig() is the connection on the form: an answer is told only beside the
  // values it was asked for. follow(root): an edit under root takes the last
  // answer away; drop(): the saved connection changed otherwise.
  const modelTesting = new Set(); // the roles with a test under way
  function modelTest(target, unsaved, current, sig) {
    const note = msgBox();
    let toldFor = null, asked = 0;
    const tell = (text, ok) => { toldFor = sig(); note.show(text, ok); };
    const button = sbtn("연결 시험 (저장된 설정으로 1회 호출)", async () => {
      if (button.disabled) return;
      if (modelTesting.has(target)) return tell("이미 연결 시험이 진행 중이에요.", false);
      if (writing) return tell(BUSY_TEXT, false); // the saved settings are changing
      if (unsaved()) return tell("바꾼 값이 아직 저장되지 않았어요. 먼저 저장한 뒤 연결 시험을 눌러 주세요.", false);
      const startSig = sig(), mine = ++asked;
      modelTesting.add(target);
      button.disabled = true;
      tell("연결 시험 중...", true);
      try {
        const r = await bridge("/v2/settings/models/test", { method: "POST", body: JSON.stringify({ target }), timeoutMs: 70000 });
        if (!current()) return;
        if (mine !== asked || unsaved() || sig() !== startSig) return note.clear(); // about an earlier connection
        const v = r.json || {};
        const whose = v.borrowed_critic ? " (평론가 설정 사용)" : "";
        // a 2.0 backend does not have this route: its /v2 answers any route it
        // lacks 404 not_found (a 1.x: no code); another code is the route's own
        if (!r.ok && r.status === 404 && ["", "not_found"].includes(r.code || (r.json && r.json.code) || "")) return tell("지금 백엔드에서는 연결 시험을 지원하지 않아요. 설정 → 관리에서 백엔드를 " + PLUGIN_VERSION + " 이상으로 업데이트해 주세요.", false);
        if (!r.ok) return tell(errText(r) + whose, false);
        if (!v.ok) return tell("답을 받지 못했어요" + (v.error ? ", " + (v.error === "host_relay_offline" ? ERR_TEXT.host_relay_offline : v.error) : "") + whose, false);
        tell("답을 받았어요, " + v.ms + "ms" + (target === "embedding" ? " (" + v.dims + "차원" + (v.model ? ", " + v.model : "") + ")" : whose), true);
      } finally {
        modelTesting.delete(target);
        if (current()) button.disabled = false;
      }
    });
    const node = el("div", { class: "ac2-field" }, el("div", { class: "ac2-row" }, button), note.node);
    node.drop = () => { asked++; note.clear(); };
    node.follow = (root) => {
      for (const ev of ["input", "change"]) root.addEventListener(ev, () => { if (sig() !== toldFor) note.clear(); });
      return root;
    };
    return node;
  }

  // Shared parts of the preprocessing tab and the publisher box: a field, a
  // help line, a drop-down of the backend's choices, and an AI connection of
  // its own (the critic's is used unless "따로 설정").
  function setField(id, label, input, ...help) { return el("div", { class: "ac2-field" }, el("label", { class: "ac2-label", for: id }, label), input, ...help); }
  function setHelp(t) { return el("div", { class: "ac2-help" }, t); }
  // UI v3 설정: one block of a part (its name, a quiet line, what it holds)
  function sb1(title, note, ...kids) {
    return el("section", { class: "ac2-v3-sb1" }, el("h2", { class: "ac2-v3-sbh" }, title), note ? el("div", { class: "ac2-help" }, note) : null, ...kids);
  }
  // 2.3 기능별 상한 합계: Go's budget_summary as it is told, its total, order and
  // shared ceilings with it; nothing is added up here. null without one.
  const BUDGET_FEATURE_TEXT = { general_memory: "일반 기억", secret_memory: "비밀 기억", body_tracking: "몸 상태", narrative_guide: "서사 가이드", preprocess_output: "전처리 출력" };
  function budgetSummaryCard(summary) {
    if (!summary || !Array.isArray(summary.features)) return null;
    const chars = (n) => Number(n).toLocaleString("en-US") + "자";
    const known = (n) => n !== null && n !== undefined;
    const rows = summary.features.slice().sort((a, b) => a.priority - b.priority).map((f) => el("div", { class: "ac2-field", role: "listitem" },
      el("div", { class: "ac2-kv" }, el("span", {}, (BUDGET_FEATURE_TEXT[f.feature] || f.feature) + " ", tag(f.active ? "사용 중" : "꺼짐", f.active ? "ok" : "")),
        el("b", { class: "ac2-num" }, "상한 " + chars(f.configured_chars))),
      ...nodes(known(f.last_used_chars) ? setHelp("최근 사용 " + chars(f.last_used_chars)) : null,
        f.shared_ceiling ? setHelp("일반 기억과 비밀 기억의 상한을 함께 써요. 합계에 두 번 더하지 않아요.") : null)));
    return sb1("기능별 상한 합계", "기능마다 따로 정해진 상한이에요. 채워야 하는 목표가 아니에요. 꺼진 기능은 합계에 넣지 않아요.", ...nodes(
      el("div", { class: "ac2-kv" }, el("span", { class: "ac2-label" }, "켜진 기능의 상한 합계"), el("b", { class: "ac2-num" }, chars(summary.total_configured_injection_chars))),
      el("div", { class: "ac2-field", role: "list", "aria-label": "기능별 상한" }, ...rows),
      summary.features.some((f) => known(f.last_used_chars)) ? setHelp("최근 사용은 모든 채팅에서 가장 최근에 전달한 기억 기준이에요.") : null));
  }
  // a segmented choice of [value, label] pairs: pressed, it tells
  // onPick(value); set(value) shows the one chosen
  function v3Seg(label, options, value, onPick) {
    const seg = el("div", { class: "ac2-v3-seg", role: "group", "aria-label": label });
    let cur = value;
    seg.set = (next) => {
      cur = next;
      seg.replaceChildren(...options.map(([k, text]) => el("button", { type: "button", "aria-pressed": String(k === cur), on: { click: () => (k === cur ? undefined : onPick(k)) } }, text)));
    };
    seg.set(value);
    return seg;
  }
  // 서사 가이드 and 입력 다듬기 as Go names their choices, in the words of the screen
  const GUIDE_SEG = [["", "끄기"], ["weak", "약하게"], ["mid", "중간"], ["strong", "강하게"]];
  const INPUT_SEG = [["", "끄기"], ["clarify", "뜻만 분명하게"], ["blend", "기억도 함께"]];
  const segText = (list, v) => (list.find(([k]) => k === (v || "")) || ["", v || ""])[1];
  // a ceiling's slider beside its number field, the two kept the same; the
  // number field holds the value that is saved. setUsed(n): the characters
  // the last answer took of it, as a tick on the track (null: not known).
  // sync() after the field was filled without an event.
  function ceilingRange(input, name) {
    const range = el("input", { type: "range", min: "0", max: "10000", step: "100", "aria-label": name + " 슬라이더" });
    const tick = el("i", { class: "ac2-v3-tick", "aria-hidden": "true" });
    tick.hidden = true;
    const note = el("small", { class: "ac2-help" });
    let used = null;
    const sync = () => {
      const n = Math.max(0, Number(input.value) || 0);
      const max = Math.max(10000, n);
      range.setAttribute("max", String(max));
      range.value = String(n);
      const known = used !== null && Number.isFinite(used) && used >= 0;
      tick.hidden = !known;
      if (known) tick.setAttribute("style", "left:" + Math.min(100, (100 * used) / max) + "%");
      note.textContent = known ? "지난 답에서 " + used.toLocaleString("en-US") + "자 썼어요" : "";
    };
    range.addEventListener("input", () => { input.value = range.value; input.dispatchEvent(new Event("input")); });
    input.addEventListener("input", sync);
    input.addEventListener("change", sync);
    sync();
    return { node: el("div", { class: "ac2-v3-ceil" }, el("div", { class: "ac2-v3-track" }, range, tick), input), note, sync,
      setUsed: (n) => { used = n === null || n === undefined ? null : Number(n); sync(); } };
  }
  // 1.10 RisuAI host relay: the host mode (sent as the model) and the opt-in
  // allow_plugins; no address or key
  const HOST_MODE_TEXT = { otherAx: "otherAx, 보조 모델", model: "model, 주 모델", submodel: "submodel, 보조 모델 2", translate: "translate, 번역 모델" };
  const HOST_LABEL = "RisuAI 모델 릴레이";
  function hostFields(id, title, modes, mode, plugins) {
    const list = Array.isArray(modes) && modes.length ? modes : ["otherAx", "model", "submodel", "translate"];
    const sel = el("select", { id: id + "-hmode", "aria-label": title + " RisuAI 모드" }, ...list.map((m) => el("option", { value: m }, HOST_MODE_TEXT[m] || m)));
    sel.value = list.includes(mode) ? mode : list.includes("otherAx") ? "otherAx" : list[0];
    const box = el("input", { type: "checkbox", id: id + "-hplug", class: "ac2-check" });
    box.checked = !!plugins;
    const node = el("div", { class: "ac2-field", style: "gap:8px" },
      setField(id + "-hmode", "RisuAI 모델 모드", sel, setHelp("RisuAI에 설정해 둔 모델로 요청해요. 주소와 API 키는 필요 없어요. 요청할 때 RisuAI가 열려 있고 이 플러그인이 켜져 있어야 해요.")),
      el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id + "-hplug" }, "다른 플러그인도 이 요청을 거치게 허용 (allow_plugins)")),
      setHelp("기본은 꺼짐이에요. 켜면 AC2를 포함한 플러그인이 이 요청에 다시 끼어들어 요청이 되풀이되거나(루프) 기억이 겹쳐 들어갈 수 있어요."),
      relayAvailable() ? null : el("div", { class: "ac2-msg ac2-err" }, "지금 RisuAI 버전에는 runLLMModel이 없어 릴레이를 쓸 수 없어요. RisuAI를 업데이트해 주세요."));
    return { node, mode: () => sel.value, plugins: () => box.checked };
  }
  // 1.10 Flex: shown only for providers whose service tier the backend
  // supports (service_tier_support), with the standard fallback (default on)
  function tierSupported(support, id) { return !!support[id]; }
  function flexExtra(id, fallback) {
    const box = el("input", { type: "checkbox", id: id + "-flexfb", class: "ac2-check" });
    box.checked = fallback !== false;
    const node = el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id + "-flexfb" }, "Flex 실패/429 시 일반(Standard) 자동 폴백"));
    const none = setHelp("이 제공자는 Flex 미지원");
    return { node, none, get: () => box.checked };
  }
  function setSelect(id, label, list, cur) {
    const s = el("select", { id, "aria-label": label }, ...list.map((o) => el("option", { value: o.id }, o.label + (o.recommended ? " (권장)" : "") + (o.detail ? ", " + o.detail : ""))));
    s.value = cur || "";
    return s;
  }
  // 2.2: a local model's own two options, shown and sent only for a provider
  // the backend names for them (an older backend names none)
  function localExtra(id, title, ai, policy) {
    const takes = (list, provider) => !!provider && ((policy && policy[list]) || []).includes(provider);
    const ctx = el("input", { id: id + "-num-ctx", type: "number", min: "0", step: "1024", placeholder: "0", "aria-label": title + " 컨텍스트 크기 (num_ctx)" });
    ctx.value = ai.num_ctx > 0 ? String(ai.num_ctx) : "";
    const hint = el("select", { id: id + "-json-hint", "aria-label": title + " JSON 형식 힌트" }, el("option", { value: "0" }, "끔 (기본값)"), el("option", { value: "1" }, "켬"));
    hint.value = ai.json_format_hint === true ? "1" : "0";
    const ctxField = setField(id + "-num-ctx", "컨텍스트 크기 (num_ctx, Ollama 전용, 0=기본)", ctx, setHelp("Extra Body에 직접 적은 num_ctx가 있으면 그 값을 써요. 주소가 /v1로 끝나면 적용되지 않아요."));
    const hintField = setField(id + "-json-hint", "JSON 형식 힌트 (로컬 모델용)", hint, setHelp("작은 로컬 모델이 JSON 형식을 자주 틀릴 때만 켜세요. 서버가 이 옵션을 거절하면 빼고 한 번 더 보내요."));
    return { nodes: [ctxField, hintField], ctx, hint,
      sync: (provider) => { ctxField.hidden = !takes("num_ctx_providers", provider); hintField.hidden = !takes("json_format_hint_providers", provider); },
      get: (provider) => ({ ...(takes("num_ctx_providers", provider) ? { num_ctx: Math.max(0, Math.floor(Number(ctx.value) || 0)) } : {}),
        ...(takes("json_format_hint_providers", provider) ? { json_format_hint: hint.value === "1" } : {}) }) };
  }
  // 2.2: Gemini's cache write turned off, shown only for Gemini and Vertex.
  // get() tells the box as it is, off too; a backend that does not tell the
  // field (2.1 and older) is neither shown nor sent it
  function geminiExtra(id, title, ai) {
    const known = Object.prototype.hasOwnProperty.call(ai, "gemini_cache_write_opt_out");
    const box = el("input", { type: "checkbox", id: id + "-gemini-cache-off", class: "ac2-check", "aria-label": title + " Gemini 캐시 쓰기 끄기" });
    box.checked = ai.gemini_cache_write_opt_out === true;
    const node = el("div", { class: "ac2-field" },
      el("div", { class: "ac2-top", style: "align-items:center" }, box, el("label", { class: "ac2-label", for: id + "-gemini-cache-off" }, "Gemini 캐시 쓰기 끄기")),
      setHelp("기본 꺼짐. 2027-01-12 Gemini 4 캐시 쓰기 과금 도입 뒤, 1회성 호출이나 긴 프롬프트에서 캐시 쓰기 할증을 피하고 싶을 때만 켜세요."));
    return { node, box, sync: (provider) => { node.hidden = !known || !["gemini", "vertex"].includes(provider); },
      get: () => (known ? { gemini_cache_write_opt_out: box.checked } : {}) };
  }
  // tiers: the providers that take a service tier; limit: the seconds the
  // whole call may take at most, told beside the wait time
  // ext (1.10): the view's host_provider, host_modes and service_tier_support
  function ownConn(id, title, own, ai, providers, tiers, limit, ext) {
    const x = ext || {};
    providers = (providers || []).concat(x.host_provider ? [{ ...x.host_provider, label: HOST_LABEL }] : []);
    const on = el("input", { type: "checkbox", id: id + "-own", class: "ac2-check" });
    on.checked = !!own;
    const prov = setSelect(id + "-prov", title + " 제공자", [{ id: "", label: "선택" }].concat(providers || []), ai.provider);
    const host = hostFields(id + "-host", title, x.host_modes, ai.provider === HOST_PROVIDER ? ai.model : "", ai.provider === HOST_PROVIDER && ai.allow_plugins);
    const flex = flexExtra(id + "-tier", ai.flex_fallback_standard);
    const local = localExtra(id, title, ai, x.policy);
    const gemini = geminiExtra(id, title, ai);
    const form = roleConnectionForm(ai, { ids: { model: id + "-model", url: id + "-url", key: id + "-key" },
      labels: { model: title + " 모델", url: title + " 주소", key: title + " API 키" }, provider: () => prov.value, providers, host: true, urlPlaceholder: "비워 두면 기본 주소" });
    const { model, url, key, syncKeyOrigin } = form;
    const reasoning = el("select", { id: id + "-reason", "aria-label": title + " 추론" });
    const keyHelp = setHelp("");
    // the critic's advanced options
    const number = (sub, name, value, step) => el("input", { id: id + "-" + sub, type: "number", step, value: value ?? "", placeholder: "기존 기본값", "aria-label": title + " " + name });
    const timeout = number("timeout", "응답 대기 시간(초)", ai.timeout_ms == null ? "" : ai.timeout_ms / 1000, "1");
    const temperature = number("temperature", "Temperature", ai.temperature, "0.1");
    const maxTokens = number("max-tokens", "Max Tokens", ai.max_tokens, "1");
    const headers = el("textarea", { id: id + "-headers", rows: "3", class: "ac2-area", "aria-label": title + " Extra Headers JSON" });
    const extra = el("textarea", { id: id + "-body", rows: "3", class: "ac2-area", "aria-label": title + " Extra Body JSON" });
    headers.value = ai.extra_headers_json || ""; extra.value = ai.extra_body_json || "";
    const tier = el("select", { id: id + "-tier", "aria-label": title + " Service Tier" }, ...tierOptions());
    tier.value = ai.service_tier || "";
    const notes = connectionNotes();
    const tierField = setField(id + "-tier", "Service Tier", tier, flex.node, notes.tiers);
    const modelF = setField(id + "-model", "모델", model), urlF = setField(id + "-url", "주소", url, notes.address), reasonF = setField(id + "-reason", "추론", reasoning), keyF = setField(id + "-key", "API 키", key, keyHelp);
    const fields = el("div", { class: "ac2-field", style: "gap:12px" },
      el("div", { class: "ac2-grid" }, setField(id + "-prov", "제공자", prov), modelF, urlF, reasonF, keyF),
      host.node, flex.none,
      el("details", { class: "ac2-panel" }, el("summary", { class: "ac2-label", style: "cursor:pointer;min-height:32px" }, "고급 설정, 비워 두면 기본값"),
        el("div", { class: "ac2-grid" },
          setField(id + "-timeout", "응답 대기 시간(초)", timeout, ...(limit ? [setHelp("한 요청은 길어도 " + limit + "초에서 끊겨요.")] : [])),
          setField(id + "-temperature", "Temperature", temperature), setField(id + "-max-tokens", "Max Tokens", maxTokens), tierField, gemini.node, ...local.nodes),
        setField(id + "-headers", "Extra Headers (JSON)", headers), setField(id + "-body", "Extra Body (JSON)", extra)));
    let chosen = ai.reasoning || "";
    const readCapabilities = capabilityReader(reasoning, x.capabilities, ai.provider || "", model.value, chosen, url.value);
    const draw = () => {
      fields.hidden = !on.checked;
      const tiered = tierSupported(x.policy.tier_support, prov.value);
      tierField.hidden = !tiered;
      flex.none.hidden = !prov.value || tiered;
      local.sync(prov.value);
      gemini.sync(prov.value);
      const isHost = prov.value === HOST_PROVIDER;
      host.node.hidden = !isHost;
      modelF.hidden = urlF.hidden = reasonF.hidden = keyF.hidden = isHost;
      const p = (providers || []).find((x) => x.id === prov.value) || {};
      keyHelp.textContent = ai.provider === prov.value && ai.key_set ? "저장된 키 끝 4자리 " + ai.key_last4 + ", 바꿀 때만 새로 넣으세요." : p.needs_key ? "API 키를 넣어 주세요." : "키가 필요 없으면 비워 두세요.";
      const asked = prov.value;
      notes.keep(asked);
      if (isHost || !asked) { readCapabilities.skip(); return; }
      return readCapabilities(asked, model.value, chosen, (caps) => { chosen = reasoning.value; notes.show(caps, asked); }, url.value);
    };
    on.addEventListener("change", draw);
    reasoning.addEventListener("change", () => { chosen = reasoning.value; });
    model.addEventListener("input", draw);
    model.addEventListener("change", draw);
    url.addEventListener("change", draw); // the backend's notes follow the address
    prov.addEventListener("change", () => { key.value = ""; syncKeyOrigin(); chosen = ai.provider === prov.value ? ai.reasoning || "" : ""; return draw(); });
    draw();
    return {
      node: el("div", { class: "ac2-field" }, el("div", { class: "ac2-top", style: "align-items:center" }, on, el("label", { class: "ac2-label", for: id + "-own" }, "평론가 연결 대신 따로 설정")), fields),
      own: () => on.checked,
      ready: () => readCapabilities.pending,
      get: () => {
        const connection = form.get();
        const isHost = prov.value === HOST_PROVIDER;
        if (isHost) delete connection.key;
        return { ...connection, timeout_ms: timeout.value.trim() === "" ? null : Math.round(Number(timeout.value) * 1000), temperature: temperature.value.trim() === "" ? null : Number(temperature.value),
          max_tokens: maxTokens.value.trim() === "" ? null : Number(maxTokens.value), extra_headers_json: headers.value, extra_body_json: extra.value,
          // no reusable prefix here: the Claude cache is not offered, a saved value is kept as it is
          service_tier: tierSupported(x.policy.tier_support, prov.value) ? tier.value : "", claude_prompt_cache: ai.claude_prompt_cache || "",
          flex_fallback_standard: flex.get(), allow_plugins: isHost && host.plugins(),
          ...gemini.get(), ...local.get(prov.value),
          model: isHost ? host.mode() : connection.model, url: isHost ? "" : connection.url, reasoning: isHost ? "" : reasoning.value || "" };
      },
    };
  }

  // The publisher (E03, AC1's "출판사 설정" and "입력 개선 LLM"): its connection, the
  // narrative guide and the input improvement, on the models tab beside the
  // critic and the embedding. Its own save.
  async function narrativeBox(snapshot) {
    const box = el("div", { class: "ac2-box" });
    box.reloadConnection = async () => { box.replaceChildren(); await fillNarrative(box); };
    await fillNarrative(box, undefined, undefined, snapshot);
    return box;
  }
  // what a saved setting lacks, as the backend names it (1.1)
  const UNSET_TEXT = { ai_off: "AI 연결 없음", decision_off: "판정 모델 없음", store_failed: "설정 읽기 실패" };
  // told as the critic's own problem is, every part the backend names; it is
  // about the saved settings, so it goes once the screen holds other values
  const unsetNote = (what, v) => {
    const codes = v.problems || (v.problem ? [v.problem] : []);
    return codes.length ? el("div", { class: "ac2-msg ac2-err" }, "지금 저장된 설정으로는 " + what + "를 쓸 수 없어요: " + codes.map((c) => UNSET_TEXT[c] || ERR_TEXT[c] || c).join(", ")) : "";
  };
  // fills the publisher box; false when its settings could not be read
  async function fillNarrative(box, done, keptPrompt, snapshot) {
    const current = settingsRender(box);
    const note = msgBox();
    // an unsaved prompt edit is still one while the rest is read again
    box.dirty = keptPrompt ? () => keptPrompt.dirty() : null;
    box.unsaved = keptPrompt ? () => keptPrompt.unsaved() : null;
    box.append(el("div", { class: "ac2-label" }, "출판사, 서사 가이드와 입력 다듬기 (기억을 고른 뒤 한 번 더 불러요)"));
    snapshot = snapshot || await settingsView();
    const r = settingsPart(snapshot, "narrative");
    if (!current()) return false;
    if (!r.ok) {
      box.append(note.node); note.show(errText(r), false);
      if (keptPrompt) box.append(keptPrompt); // an unsaved prompt edit stays
      return false;
    }
    const nv = { ...r.json, ...rolePolicy(snapshot.json, "narrative", r.json.ai) };
    const level = setSelect("ac2-guide-level", "서사 가이드", nv.levels || [], nv.level);
    const chars = el("input", { id: "ac2-guide-chars", type: "number", min: "0", step: "500", value: String(nv.chars ?? 3000), "aria-label": "서사 가이드 예산" });
    const input = setSelect("ac2-input-mode", "입력 개선", nv.inputs || [], nv.input);
    input.setAttribute("data-rewrite-position", snapshot.json.policy.input_rewrite_position);
    const connection = (v) => ownConn("ac2-pub-ai", "출판사 AI", v.ai_own, v.ai || {}, v.providers || [], v.service_tier_providers, v.deadline_s, v);
    let pubAI = connection(nv);
    const aiSlot = el("div", {}, pubAI.node);
    // the backend says what the saved choice lacks (a turn would skip the publisher)
    const pubUnset = unsetNote("출판사", nv);
    let saves = 0, submittingSig = null; // the values the save under way sends (null: none)
    let savedConnection = null; // the AI connection as last read or saved
    const wrongChars = () => (/^\d+$/.test(chars.value.trim()) ? "" : "서사 가이드 예산은 0 이상의 정수로 넣어 주세요.");
    const save = async () => {
      // a preset apply, save or delete under way finishes first, so this
      // save never races it and writes over the publisher it just set
      if (writing) return note.show(BUSY_TEXT, false);
      note.clear();
      if (wrongChars()) return note.show(wrongChars(), false);
      submittingSig = sig();
      try { await sendForm(); } finally { submittingSig = null; }
    };
    const sendForm = async () => {
      let sent = null, sentGuide = null, sentConnection = null, mine = 0;
      const w = await oneWrite(async () => {
        const capabilities = await pubAI.ready();
        if (!capabilities.ok) return { ok: true, _capErr: capabilities };
        // read after the wait: what is sent is what the form holds now, and
        // only that is told as saved
        if (wrongChars()) return { ok: true, _wrong: wrongChars() };
        sent = submittingSig = sig(); sentGuide = guide(); sentConnection = box.connectionDraft(); mine = ++saves;
        return bridge("/v2/settings/narrative", { method: "POST", body: JSON.stringify({ level: level.value, chars: Number(chars.value.trim()), input: input.value, ai_own: pubAI.own(), ai: pubAI.get() }) });
      }, null, note.node);
      if (w && (w._capErr || w._wrong)) return note.show(w._wrong || errText(w._capErr), false);
      if (!w.ok) return note.show("출판사 설정을 저장하지 못했어요: " + u5Error(w), false);
      relayRefresh().catch(recordPluginError); // the host relay follows the roles that use it
      if (!current() || mine !== saves) return;
      if (box.isConnected) clearLeave();
      if (sig() !== sent) {
        first = sent; savedGuide = sentGuide; savedConnection = sentConnection;
        return note.show("저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요.", true);
      }
      // a failed read of the saved settings stays shown as it is; an unsaved
      // prompt edit stays as typed (it has its own save)
      const kept = pbox.unsaved() ? pbox : null;
      box.replaceChildren();
      await fillNarrative(box, "출판사 설정을 저장했어요. 다음 요청부터 적용돼요.", kept);
    };
    const pbox = keptPrompt || await promptBox("publisher", snapshot);
    if (!current()) return false;
    // the two choices as buttons; the selects underneath keep the values saved
    const choiceSeg = (select, name, texts) => {
      const seg = el("div", { class: "ac2-v3-seg", role: "group", "aria-label": name });
      const drawSeg = () => {
        const opts = Array.from(select.options || []);
        seg.replaceChildren(...opts.map((o) => el("button", { type: "button", "aria-pressed": String(select.value === o.value), on: { click: () => {
          if (select.value === o.value) return;
          select.value = o.value;
          select.dispatchEvent(new Event("change"));
        } } }, (texts.find(([k]) => k === o.value) || [])[1] || o.textContent || o.value)));
        seg.hidden = opts.length === 0;
        select.hidden = opts.length > 0;
      };
      select.addEventListener("change", drawSeg);
      drawSeg();
      return seg;
    };
    // the guide's ceiling: a slider beside the number field (the value saved)
    const guideCtl = ceilingRange(chars, "서사 가이드 예산");
    // 입력 다듬기 shown on one made-up line (an example, not the chat's own words)
    const example = el("div", { class: "ac2-v3-example", role: "note" });
    const INPUT_EXAMPLE = { "": ["그때 그 얘기 다시 꺼내 볼까", "", "쓴 말을 그대로 보내요."],
      clarify: ["그때 그 얘기 다시 꺼내 볼까", "지난번에 하던 그 이야기를 다시 꺼내 본다.", "뜻만 또렷하게 고쳐요. 기억이나 새 내용은 더하지 않아요."],
      blend: ["그때 그 얘기 다시 꺼내 볼까", "지난번 다투다 미뤄 둔 그 이야기를 다시 꺼내 본다.", "이어지는 기억을 짧은 구절로 섞어요."] };
    const drawExample = () => {
      const [before, after, what] = INPUT_EXAMPLE[input.value] || INPUT_EXAMPLE[""];
      example.replaceChildren(...nodes(el("small", { class: "ac2-help" }, "예시"),
        el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "쓴 말"), el("span", {}, before)),
        after ? el("div", { class: "ac2-kv" }, el("span", { class: "ac2-help" }, "보내는 말"), el("b", {}, after)) : null,
        el("div", { class: "ac2-help" }, what)));
    };
    input.addEventListener("change", drawExample);
    drawExample();
    box.connectionDraft = () => JSON.stringify([pubAI.own(), pubAI.get()]);
    const pubTest = modelTest("narrative", () => box.connectionDraft() !== savedConnection, current, box.connectionDraft);
    pubTest.follow(aiSlot);
    box.append(
      sb1("서사 가이드", "고른 기억을 바탕으로 이번 답을 어떻게 이어 갈지 안내를 만들어 함께 보내요.",
        choiceSeg(level, "서사 가이드", GUIDE_SEG), level,
        setHelp("약하게: 고른 기억에서 이어지는 점만 참고로, 중간: 인물별 반응 후보 더함, 강하게: 이번 응답 전개 계획을 더하고 응답 바로 앞에 넣어 따르게 해요. 근거 없는 항목은 빼요."),
        el("div", { class: "ac2-field" }, el("div", { class: "ac2-kv" }, el("label", { class: "ac2-label", for: "ac2-guide-chars" }, "가이드 예산 (자)"), setHelp("상한이에요. 채울 목표가 아니에요.")), guideCtl.node)),
      sb1("입력 다듬기", "이번 요청에만 적용돼요. 저장된 채팅은 그대로예요.",
        choiceSeg(input, "입력 다듬기", INPUT_SEG), input, example),
      sb1("출판사 AI", "서사 가이드와 입력 다듬기를 맡는 모델이에요.",
        pubUnset, aiSlot,
        setHelp("비밀 기억 줄은 출판사 AI에 보내지 않아요. 다만 최근 대화는 그대로 보내므로, 대화에 나온 비밀 내용은 출판사 AI도 봐요. 실패하면 가이드 없이, 입력은 원문 그대로 보내요."),
        pubTest,
        note.node,
        el("div", { class: "ac2-row" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: save } }, "출판사 설정 저장"))),
      pbox);
    const guide = () => [level.value, chars.value, input.value];
    let savedGuide = guide();
    const sig = (fields = guide()) => JSON.stringify([...fields, pubAI.own(), pubAI.get()]);
    let first = sig();
    // edits not stored yet (kept over a redraw), and what leaving would lose:
    // while a save is on its way, any values but the ones it sent
    box.unsaved = () => sig() !== first || pbox.unsaved();
    box.dirty = () => sig() !== (submittingSig !== null ? submittingSig : first) || pbox.dirty();
    // the warning is the saved settings': hidden while other values are shown,
    // and once the critic it may borrow was saved meanwhile
    let stale = false; // the critic it may borrow was saved after it was read
    const recheck = () => { if (pubUnset) pubUnset.hidden = stale || sig() !== first; };
    for (const x of [level, chars, input, aiSlot]) for (const ev of ["input", "change"]) x.addEventListener(ev, recheck);
    box.stale = () => {
      stale = true; recheck();
      if (!pubAI.own()) pubTest.drop(); // it told of the earlier critic
    };
    savedConnection = box.connectionDraft();
    box.reloadConnection = async (expected, latest) => {
      // another connection is saved: until it is on the form, none shown is the saved one
      savedConnection = null; pubTest.drop();
      const sent = box.connectionDraft();
      if (expected !== undefined && sent !== expected) return;
      latest = latest || await settingsView();
      const fresh = settingsPart(latest, "narrative");
      if (!fresh.ok) return note.show("적용된 출판사 연결을 다시 읽지 못했어요: " + errText(fresh), false);
      if (!current() || box.connectionDraft() !== sent) return;
      pubAI = connection({ ...fresh.json, ...rolePolicy(latest.json, "narrative", fresh.json.ai) });
      aiSlot.replaceChildren(pubAI.node);
      savedConnection = box.connectionDraft();
      first = sig(savedGuide);
      box.stale();
    };
    if (done) note.show(done, true);
    return true;
  }

  // Preprocessing (E01~E03): how memory is chosen and the decision model.
  // Every choice, its names and checks are the backend's; this tab only shows
  // and sends them.
  // the pipeline cards: [diagram, name, what it does, load bars, extra calls]
  // (the counts are the ones the mode help below gives)
  const PIPELINE_CARD = {
    "": [0, "Go 기본", "Go가 고른 그대로 넣어요", 0, "추가 호출 없음"], go: [0, "Go 기본", "Go가 고른 그대로 넣어요", 0, "추가 호출 없음"],
    ai: [1, "AI 전처리", "AI가 관계없는 줄을 빼요", 1, "턴마다 1회"],
    jev: [2, "판정 모델(JEV)", "관계없는 기억을 빼고 이어진 기억을 더해요", 2, "평균 3~4회"],
    ai_jev: [3, "AI + 판정 모델", "둘 다 관계없다고 한 줄만 빼요", 3, "1회 + 평균 3~4회"],
  };
  // a 148 x 32 circuit for each card (0 Go only, 1 AI, 2 decision, 3 both)
  function pipelineDiagramSvg(i) {
    const path = (d, tone, dash) => svgEl("path", { d, stroke: "var(--" + (tone || "mute") + ")", "stroke-dasharray": dash || "none", "stroke-width": "1.5", fill: "none" });
    const arrow = (x, y) => path("M" + (x - 4) + " " + (y - 4) + "l4 4-4 4", "acc");
    const port = (x, y) => [svgEl("rect", { x: String(x - 8), y: String(y - 8), width: "16", height: "16", rx: "4", fill: "var(--panel)", stroke: "var(--acc)" }), path("M" + (x - 4) + " " + (y - 2) + "h8m-8 4h8", "ink2")];
    const block = (x, y, name) => [svgEl("rect", { x: String(x), y: String(y - 10), width: "36", height: "20", rx: "4", fill: "var(--accbg)", stroke: "var(--acc)" }),
      svgEl("text", { x: String(x + 18), y: String(y + 4), "font-size": "11", "font-weight": "600", fill: "var(--accink)", "text-anchor": "middle" }, name)];
    const y = i === 2 ? 21 : 16;
    let mid = [];
    if (i === 0) mid = [path("M18 16H128", "mute", "4 3")];
    if (i === 1) mid = [path("M6 5H22Q33 5 40 16M6 27H22Q33 27 40 16M6 16H56M92 16H128"), ...[0, 1, 2].map((j) => svgEl("circle", { cx: "6", cy: String(5 + 11 * j), r: "3", fill: "var(--acc)" })), arrow(54, 16), ...block(56, 16, "AI")];
    if (i === 2) mid = [path("M18 21H56M92 21H128"), path("M22 4H39Q47 4 47 12V21", "ok"), svgEl("circle", { cx: "22", cy: "4", r: "3", fill: "var(--ok)" }), svgEl("circle", { cx: "47", cy: "21", r: "2.5", fill: "var(--ok)" }), arrow(54, 21), ...block(56, 21, "판정")];
    if (i === 3) mid = [path("M18 16H128"), ...block(29, 16, "AI"), arrow(80, 16), ...block(83, 16, "판정")];
    return svgEl("svg", { viewBox: "0 0 148 32", width: "148", height: "32", "aria-hidden": "true" }, ...(i === 1 ? [] : port(10, y)), ...mid, arrow(128, y), ...port(138, y));
  }
  async function prepTab(body, done) {
    const current = settingsRender(body);
    const status = msgBox();
    const snapshot = await settingsView();
    const pr = settingsPart(snapshot, "preprocess"), dr = settingsPart(snapshot, "decision");
    if (!current()) return;
    const bad = [pr, dr].find((r) => !r.ok);
    if (bad) { body.append(status.node); status.show(errText(bad), false); return false; }
    const pv = { ...pr.json, ...rolePolicy(snapshot.json, "preprocess", pr.json.ai) }, dv = roleSettings(snapshot.json, "decision", dr.json);
    const field = setField, help = setHelp, select = setSelect;
    // how memory is chosen
    const modeLabels = { ai: "AI 전처리", jev: "판정 모델(JEV)" };
    const mode = select("ac2-prep-mode", "기억 고르기 방식", (pv.modes || []).map((m) => ({ ...m, label: modeLabels[m.id] || m.label })), pv.mode);
    const prepAI = ownConn("ac2-prep-ai", "전처리 AI", pv.ai_own, pv.ai || {}, pv.providers || [], pv.service_tier_providers, pv.deadline_s, pv);
    const prepConnection = () => JSON.stringify([prepAI.own(), prepAI.get()]);
    let savedConnection = prepConnection(); // the AI connection as last read or saved
    // the decision model (JEV)
    // 1.10: the RisuAI host relay as a decision model too
    const dproviders = (dv.providers || []).concat(dv.host_provider ? [{ ...dv.host_provider, label: HOST_LABEL }] : []);
    const dprov = select("ac2-dec-prov", "판정 모델", [{ id: "", label: "사용 안 함" }].concat(dproviders), dv.provider);
    const dhost = hostFields("ac2-dec-host", "판정 모델", dv.host_modes, dv.provider === HOST_PROVIDER ? dv.model : "", dv.provider === HOST_PROVIDER && !!(dv.options && dv.options.allow_plugins));
    const decisionForm = roleConnectionForm(dv, { ids: { model: "ac2-dec-model", url: "ac2-dec-url", key: "ac2-dec-key" },
      labels: { model: "판정 모델 이름", url: "판정 모델 주소", key: "판정 모델 API 키" }, provider: () => dprov.value, providers: dproviders });
    const { model: dmodel, url: durl, key: dkey, syncKeyOrigin: syncDecisionKeyOrigin } = decisionForm;
    const dkeyHelp = help("");
    const dtest = msgBox();
    const dgrid = el("div", { class: "ac2-grid" }, field("ac2-dec-url", "주소", durl), field("ac2-dec-model", "모델", dmodel), field("ac2-dec-key", "API 키", dkey, dkeyHelp));
    const ddraw = () => {
      const p = dproviders.find((x) => x.id === dprov.value);
      const isHost = dprov.value === HOST_PROVIDER;
      dhost.node.hidden = !isHost;
      dgrid.hidden = !p || isHost;
      if (!p || isHost) return;
      const back = dprov.value === dv.provider;
      durl.value = back ? dv.url || "" : p.default_url || ""; dmodel.value = back ? dv.model || "" : p.default_model || "";
      dkeyHelp.textContent = dv.provider === dprov.value && dv.key_set ? "저장된 키 끝 4자리 " + dv.key_last4 + ", 바꿀 때만 새로 넣으세요." : p.key_optional ? "이 PC의 Ollama가 ollama.com에 로그인되어 있으면 키 없이 써요." : "API 키를 넣어 주세요.";
    };
    dprov.addEventListener("change", () => { dkey.value = ""; ddraw(); syncDecisionKeyOrigin(); });
    const test = async () => {
      dtest.clear();
      const r = await bridge("/v2/settings/decision/test", { method: "POST", body: "{}" });
      if (!r.ok) return dtest.show(errText(r), false);
      dtest.show(r.json.ok ? "답을 받았어요, " + r.json.ms + "ms" : "답을 받지 못했어요" + (r.json.error ? ", " + r.json.error : ""), !!r.json.ok);
    };
    const save = async () => {
      // one write at a time: two saves of this form, or one and a preset
      // apply, never race and leave an older value over a newer one
      if (writing) return status.show(BUSY_TEXT, false);
      status.clear();
      const mine = ++saves;
      sending = psig(); // on its way from the click on; read again below
      try { await sendForm(mine); } finally { if (mine === saves) sending = null; }
    };
    const sendForm = async (mine) => {
      let sent = null, sentConnection = null, failed = "";
      const saved = []; // each part is its own save; a failure says which parts went
      const r = await oneWrite(async () => {
        const capabilities = await prepAI.ready();
        if (!capabilities.ok) return { ok: true, _capErr: capabilities };
        if (mine !== saves) return { ok: true };
        // read after the wait, both parts and their signature together: what is
        // sent is what the form holds now, and only that is told as saved
        syncDecisionKeyOrigin();
        const dec = dprov.value === HOST_PROVIDER
          // the host relay: its mode as the model, allow_plugins in its options (the rest kept)
          ? { provider: dprov.value, url: "", model: dhost.mode(), options: { ...(dv.provider === HOST_PROVIDER && dv.options ? dv.options : {}), allow_plugins: dhost.plugins() } }
          : decisionForm.get();
        const steps = [["판정 모델", "/v2/settings/decision", dec],
          ["기억 고르기", "/v2/settings/preprocess", { mode: mode.value, ai_own: prepAI.own(), ai: prepAI.get() }]];
        sent = sending = psig(); sentConnection = prepConnection();
        for (const [name, path, req] of steps) {
          if (mine !== saves) break;
          const res = await bridge(path, { method: "POST", body: JSON.stringify(req) });
          if (!res.ok) { failed = name; return res; }
          saved.push(name);
        }
        return { ok: true };
      }, null, status.node);
      if (saved.length) relayRefresh().catch(recordPluginError); // the host relay follows the roles that use it
      if (r._capErr) return status.show(errText(r._capErr), false);
      if (!r.ok) return status.show((saved.length ? saved.join(", ") + " 설정은 저장했고, " : "") + failed + " 설정을 저장하지 못했어요: " + u5Error(r), false);
      if (!current() || mine !== saves) return;
      clean = sent; savedConnection = sentConnection; sending = null;
      clearLeave();
      if (psig() !== sent) return status.show("저장했어요. 새로 바꾼 값은 아직 저장하지 않았어요.", true);
      body.replaceChildren();
      // a failed read of the saved settings stays shown as it is
      await prepTab(body, "저장했어요. 다음 요청부터 적용돼요.");
    };
    // only the connections the chosen mode uses are shown; a hidden one
    // keeps its saved values
    const warn = el("div", { class: "ac2-warn" }, "켜면 후보 기억 원문과 최근 대화가 판정 모델과 AI로 나가요.");
    // the backend says what the saved mode lacks (a turn would use Go's choice)
    const prepUnset = unsetNote("전처리", pv);
    const prepTest = modelTest("preprocess", () => prepConnection() !== savedConnection, current, prepConnection);
    prepTest.follow(prepAI.node);
    const aiBox = el("div", { class: "ac2-box", id: "ac2-prep-ai-box" }, el("div", { class: "ac2-label" }, "AI 설정, 관계없는 줄을 고르는 AI"), prepAI.node, prepTest);
    const jevBox = el("div", { class: "ac2-box", id: "ac2-prep-jev-box" }, el("div", { class: "ac2-label" }, "판정 모델 설정, Ollama(clef-2 등), TypeSafe Jev, Gemini Decision, OpenRouter, Vercel AI Gateway 중 하나"),
      field("ac2-dec-prov", "서비스", dprov),
      dgrid, dhost.node,
      el("div", { class: "ac2-row" }, sbtn("연결 시험 (저장된 설정으로 1회 호출)", test)), dtest.node);
    // the warning is the saved settings': hidden while other values are shown
    const psig = () => JSON.stringify([mode.value, prepAI.own(), prepAI.get(), dprov.value, durl.value, dmodel.value, dkey.value, dhost.mode(), dhost.plugins()]);
    let saves = 0;
    const pfirst = psig();
    let clean = pfirst, sending = null; // the values last read or saved, and the ones a save under way has sent
    const recheck = () => { if (prepUnset) prepUnset.hidden = psig() !== pfirst; };
    for (const x of [aiBox, jevBox]) for (const ev of ["input", "change"]) x.addEventListener(ev, recheck);
    const showModes = () => {
      aiBox.hidden = !["ai", "ai_jev"].includes(mode.value);
      jevBox.hidden = !["jev", "ai_jev"].includes(mode.value);
      warn.hidden = mode.value === "";
      recheck();
    };
    mode.addEventListener("change", showModes);
    // UI v2.2 전처리 파이프라인: the modes as cards with their diagram; a card
    // sets the select (the value saved), the select's change draws the cards
    const pipeline = el("div", { class: "ac2-choices", role: "group", "aria-label": "기억 고르기 방식" });
    const drawPipeline = () => {
      // the cards stand for the select, which only keeps the value
      mode.hidden = modeField.children[0].hidden = mode.options.length > 0;
      pipeline.replaceChildren(...Array.from(mode.options).map((o) => {
        const [shape, label, note, load, calls] = PIPELINE_CARD[o.value] || [0, o.textContent, "", 0, ""];
        return el("button", { type: "button", class: "ac2-choice", "aria-pressed": String(mode.value === o.value), on: { click: () => {
          mode.value = o.value;
          mode.dispatchEvent(new Event("change"));
        } } }, el("b", {}, label || o.textContent), pipelineDiagramSvg(shape), el("small", {}, note),
          el("span", { class: "ac2-load" }, ...[0, 1, 2].map((j) => el("i", { "data-on": String(j < load) })), el("small", { style: "margin-left:4px" }, calls)));
      }));
    };
    mode.addEventListener("change", drawPipeline);
    const modeField = field("ac2-prep-mode", "방식", mode,
          help("판정 모델: 관계없는 기억을 빼고 이어진 기억을 더해요(턴마다 판정 요청 평균 3~4개). 판정 모델은 Ollama(clef-2 등), TypeSafe Jev, Gemini Decision(Google AI Studio 키), OpenRouter(Gemini Decision 등), Vercel AI Gateway(Microsoft Decision, 실제 호환 미확인) 중 고를 수 있어요. AI: AI가 관계없는 줄을 빼요(턴마다 1회). AI + 판정 모델: 둘 다 관계없다고 한 줄만 빼요."),
          help("판정 모델은 지금 입력과 최근 대화 2턴을, AI는 요청에 든 최근 대화 전체를 읽고 판단해요."),
          help("넣는 기억은 저장된 원문 그대로예요. 실패하면 Go가 고른 그대로 넣고 응답은 막지 않아요."));
    drawPipeline();
    body.append(
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "전처리 파이프라인"), pipeline),
      el("div", { class: "ac2-box" }, el("div", { class: "ac2-label" }, "기억 고르기, Go가 고른 기억을 모델이 한 번 더 고릅니다"), modeField, warn, prepUnset),
      aiBox,
      jevBox,
      setHelp("서사 가이드와 입력 다듬기(출판사)는 설정의 ‘답 도와주기’에 있어요."),
      status.node,
      el("div", { class: "ac2-row" }, el("button", { class: "ac2-btn ac2-primary", on: { click: save } }, "저장")));
    ddraw();
    syncDecisionKeyOrigin();
    showModes();
    clean = psig(); // as drawn
    setDirtyCheck(body, () => psig() !== (sending !== null ? sending : clean));
    if (done) status.show(done, true);
    return true;
  }

