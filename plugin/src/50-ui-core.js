  // ---- settings screen (step 9) ----
  // The screen is drawn in this plugin's own frame (RisuAI shows it full
  // screen); values, checks and stable error codes come from the backend.
  const ERR_TEXT = {
    turn_off: "RisuAI에서 사용 안 함(비활성화/OOC) 상태인 턴은 기억을 만들 수 없어요. 채팅창에서 비활성화를 끄거나 자동 비활성화 플러그인을 확인해 주세요.",
    token_required: "접속 토큰을 넣어 주세요.",
    token_invalid: "토큰이 맞지 않아요. 백엔드 창에 표시된 토큰을 다시 복사해 붙여 넣어 주세요.",
    invalid_budget: "0 이상의 숫자를 넣어 주세요.",
    bad_request: "보낸 값을 읽지 못했어요.",
    hud_cache_unsupported: "지금 백엔드는 캐시 경고 끄기를 저장하지 못해요. 백엔드를 업데이트해 주세요.",
    hypa_empty: "가져올 HypaMemory 요약이 없어요.",
    hypa_too_many: "HypaMemory 요약은 한 번에 500개까지 가져올 수 있어요.",
    store_failed: "백엔드가 값을 저장하지 못했어요.",
    unmerge_no_record: "이 병합을 되돌릴 기록을 찾지 못했어요.",
    dedup_plan_changed: "미리보기 뒤 이름 목록이 바뀌었어요. 다시 확인해 주세요.",
    nothing_to_merge: "한꺼번에 합칠 수 있는 중복 이름이 없어요.",
    plan_token_required: "미리보기를 먼저 확인해 주세요.",
    unknown_provider: "알 수 없는 제공자예요.",
    model_required: "모델 이름을 넣어 주세요.",
    url_required: "이 제공자는 주소가 필요해요.",
    key_required: "이 제공자는 API 키가 필요해요.",
    bad_reasoning: "이 제공자가 받지 않는 추론 설정이에요.",
    bad_retries: "다시 시도 횟수는 0~10회예요.",
    bad_known_chars: "평론가 요청 최대 크기는 0 이상의 숫자예요.",
    bad_concurrency_lanes: "동시 요청 수는 비워 두거나 1에서 64 사이 정수로 넣어 주세요.",
    memory_not_found: "이 기억을 찾지 못했어요. 이미 지워졌거나 다른 채팅의 기억이에요.",
    inherited_read_only: "부모 채팅에서 물려받은 기억이에요. 부모 채팅에서 고쳐 주세요.",
    empty_body: "본문을 비울 수는 없어요.",
    bad_importance: "중요도는 0~10이에요.",
    chat_required: "열린 채팅을 읽지 못했어요.",
    body_tracking_off: "주기 추적 또는 자동 임신을 켜 주세요.",
    critic_not_configured: "여성 인물을 찾으려면 평론가 연결을 설정해 주세요.",
    body_scan_in_progress: "이 채팅에서 여성 인물을 찾는 중이에요. 끝난 뒤 다시 눌러 주세요.",
    body_scan_failed: "여성 인물 자동 찾기에 실패했어요. 모델 설정이나 연결을 확인해 주세요.",
    pick_name: "남길 이름을 골라 주세요.",
    store_write_failed: "채팅 원문을 DB에 저장하지 못했어요.",
    apply_failed: "채팅 원문을 반영하지 못했어요.",
    // 1.10
    invalid_cache_ttl: "캐시 TTL 값은 0 이상이고, 켤 때는 가드 시간이 창 시간보다 짧아야 해요.",
    bad_awareness_op: "인지 설정 변경을 읽지 못했어요. 인물과 종류를 다시 골라 주세요.",
    inherited_awareness_read_only: "다른 기억에서 물려받은 보호 경계예요. 원본 기억에서 고쳐 주세요.",
    trailing_changed: "마지막 미확정 턴이 그 사이 바뀌었어요. 다시 확인해 주세요.",
    trailing_confirm_failed: "마지막 미확정 턴을 확정/요약하지 못해 작업을 멈췄어요. 모델 설정을 확인하거나 체크를 끄고 다시 해 주세요.",
    trailing_unmatched: "대상 채팅에 마지막 턴과 짝이 맞는 턴이 없어 작업을 멈췄어요. 대상 채팅을 확인해 주세요.",
    invalid_preset: "프리셋 이름을 넣어 주세요 (256자 이하).",
    preset_not_found: "이 프리셋을 찾지 못했어요. 이미 지워졌을 수 있어요.",
    invalid_target: "적용할 역할을 알 수 없어요.",
    unsupported_target_provider: "이 프리셋은 선택한 역할에 적용할 수 없어요.",
    invalid_preset_kind: "모델 종류를 다시 골라 주세요.",
    invalid_url: "주소를 확인해 주세요 (http 또는 https).",
    invalid_host_mode: "RisuAI 모델 릴레이의 모드를 골라 주세요.",
    host_relay_token_required: "RisuAI 모델 릴레이는 접속 토큰이 있어야 해요. 연결 탭에서 토큰을 확인해 주세요.",
    update_target_changed: "그사이 새 버전이 올라왔어요. ‘업데이트 확인’을 다시 눌러 최신 버전을 확인해 주세요.",
    // 2.1 connection tests
    critic_off: "평론가 모델이 설정되어 있지 않아요.",
    embed_off: "임베딩 모델이 설정되어 있지 않아요.",
    ai_off: "연결할 AI 모델이 설정되어 있지 않아요.",
    bad_target: "시험할 모델 대상을 알 수 없어요.",
    host_relay_offline: "RisuAI 모델 릴레이가 연결되어 있지 않아요. 먼저 설정을 저장하고 RisuAI 창을 열어 둔 채 다시 시도해 주세요.",
  };
  // a raw chat larger than the database accepts in one write (Issue 7)
  const PACKET_HINT = "큰 채팅 원문이 MariaDB 패킷 한도(max_allowed_packet)를 넘었을 수 있어요. AC2를 최신 버전으로 다시 시작하거나 외부 MariaDB의 max_allowed_packet을 256M 이상으로 설정해 주세요.";
  // the backend's observation failure as told by the cold start answers
  function backfillObservation(j) {
    return j && j.observation_failing ? { failing: true, consecutive_failures: j.observation_failures, last_error: j.observation_error, packet_too_large: j.observation_packet_too_large } : null;
  }
  // what failed and, for a too large chat, what to do
  function observeFailureDetail(info) {
    return (info.error ? " (" + info.error + ")" : "") + (info.packetTooLarge || info.largeBatch ? " " + PACKET_HINT : "");
  }
  // A 1.x backend has none of the /v2 routes this plugin reads (plain 404), or,
  // started without its database, answers them 503 database_not_ready (as a 2.x
  // does too). Only after such an answer is /version asked, to tell a backend
  // that has to be updated from a broken one. 1.x names itself "ac2-go". The
  // answer is kept a minute for the polls; fresh: asked again (a screen or
  // button that needs to know now). Returns { version, raw } or null.
  const LEGACY_SERVICES = ["ac2-go", "archive-center-2", "archive-center"];
  const LEGACY_PROBE_MS = 60000;
  // { url, at, found, modern, status }; modern: /version told a 2.x or later (a
  // failed or unreadable one tells neither); status: the answer it was asked
  // for (another one may be another backend's); null when /version did not answer
  let legacySeen = null;
  const isNoDatabase = (res) => !!res && !res.ok && res.status === 503 && (res.code === "database_not_ready" || (!!res.json && res.json.code === "database_not_ready"));
  async function probeLegacyBackend(res, fresh) {
    if (!res || res.ok) return null;
    if (res.status !== 404 && !isNoDatabase(res)) return null;
    const { url } = await conn();
    if (!fresh && legacySeen && legacySeen.url === url && legacySeen.status === res.status && Date.now() - legacySeen.at < LEGACY_PROBE_MS) return legacySeen.found;
    const v = await bridge("/version", { method: "GET" });
    const j = (v.ok && v.json) || {};
    const version = String(j.version || j.machine_version || "").trim();
    const found = LEGACY_SERVICES.includes(j.service) && /^[01]\./.test(version) ? { version, raw: j } : null;
    const modern = v.ok && LEGACY_SERVICES.includes(j.service) && /^[2-9]\.|^[1-9]\d+\./.test(version);
    legacySeen = v.ok || v.status ? { url, at: Date.now(), found, modern, status: res.status } : null;
    return found;
  }
  function errText(res) {
    const code = res.code || res.json?.code || res.json?.error;
    if (code && !res.code) res = { ...res, code };
    if (res.code === "database_not_ready" && res.json) return String(res.json.detail || res.json.message || "");
    // a raw chat write failure is shown with what the backend said
    if (res.code === "store_write_failed" || res.code === "apply_failed") {
      const said = (res.json && (res.json.message || res.json.detail)) || "";
      return ERR_TEXT[res.code] + (said ? " " + maskCredentials(said, "") : "") + (res.json && res.json.packet_too_large ? " " + PACKET_HINT : "");
    }
    if (res.code && ERR_TEXT[res.code]) return ERR_TEXT[res.code] + (res.json?.status === "error" && res.json.detail && res.json.detail !== res.code ? " " + maskCredentials(res.json.detail, "") : "");
    // a route the 1.x backend found above does not have
    if (res.status === 404 && !res.code && legacySeen && legacySeen.found) return "지금 백엔드(" + legacySeen.found.version + ")에는 없는 기능이에요. 백엔드를 " + PLUGIN_VERSION + "으로 올리면 쓸 수 있어요.";
    if (res.kind === "timeout") return "백엔드 응답 시간이 초과됐어요. DB 작업이 오래 걸리고 있을 수 있으니 잠시 후 다시 시도해 주세요.";
    if (res.kind === "connect_failed") return "백엔드에 연결할 수 없어요. 주소와 백엔드가 켜져 있는지 확인해 주세요.";
    if (res.kind === "offline") return "백엔드에 연결되지 않아 잠시 기억 요청을 건너뛰고 있어요. 곧 다시 확인해요.";
    // a code without a text of its own is shown with what the backend said
    // (errors are not hidden; only credential values are masked)
    const more = res.detail || (res.json && (res.json.detail || res.json.message)) || "";
    return "요청이 실패했어요 (" + [res.status || res.kind, res.code].filter(Boolean).join(", ") + ")." + (more ? " " + maskCredentials(more, "") : "");
  }
  function el(tag, attrs, ...kids) {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (k === "on") for (const [ev, fn] of Object.entries(v)) e.addEventListener(ev, fn);
      else if (k === "class") e.className = v;
      else e.setAttribute(k, v);
    }
    for (const k of kids) if (k !== null && k !== undefined) e.append(k);
    return e;
  }
  // UI v3 (2.0) palette: mint paper in the light theme, deep forest in the
  // dark one. The names the earlier screens are drawn with (--bg, --panel,
  // --acc, --ok, --vio, ...) are read from it, so every screen follows.
  // --acc is the accent of marks and meters; a filled button is --btn.
  const V3_LIGHT = "--frame:#e5eee9;--paper:#ffffff;--soft:#f1f6f4;--soft-2:#e4eeea;--line:#dbe6e1;--line2:#e8efec;--ink:#15211e;--ink-2:#475752;--ink-3:#5b6b65;--teal:#08705f;--teal-soft:#dff2ec;--teal-line:#b7dbd1;--dot:#17957f;--btn:#0d5f53;--acch:#0a4a41;--onacc:#ffffff;--berry:#9f2856;--berry-soft:#fcecf2;--secbd:#f0c4d4;--warn:#ad3f0b;--warn-soft:#fdf0e8;--mark:#ffe79a;--bad:#b3261e;--badbg:#fdeceb;--iline:#c2d2cb;--blu:#2d5d7b;--blubg:#e6f0f5;--inv:#15211e;--oninv:#ffffff;--shadow:rgba(21,33,30,.12);--wh-per:#a63d6a;--wh-fol:#2563a6;--wh-fer:#1a7a5c;--wh-lut:#b86b1b;color-scheme:light";
  const V3_DARK = "--frame:#0e1013;--paper:#16191e;--soft:#1d2128;--soft-2:#252a33;--line:#2a303a;--line2:#21262e;--ink:#e3e7ee;--ink-2:#a8b0bd;--ink-3:#7e8796;--teal:#8ea8c3;--teal-soft:#1e2630;--teal-line:#334152;--dot:#7291b0;--btn:#3b526b;--acch:#486380;--onacc:#f3f6fa;--berry:#c98da6;--berry-soft:#2b1e25;--secbd:#523442;--warn:#d49b6a;--warn-soft:#2b2119;--mark:#4d4222;--bad:#d68383;--badbg:#2c1c1e;--iline:#353c48;--blu:#8aa9c7;--blubg:#1c2530;--inv:#d8dee8;--oninv:#111418;--shadow:rgba(0,0,0,.55);--wh-per:#a8587f;--wh-fol:#2f7ab3;--wh-fer:#51ac8c;--wh-lut:#cb8747;color-scheme:dark";
  const PANEL_CSS = `
    :root,[data-theme=light]{${V3_LIGHT};--r:14px;--rs:10px;--rx:6px}
    [data-theme=dark]{${V3_DARK}}
    :root{--bg:var(--frame);--panel:var(--paper);--hover:var(--soft-2);--ink2:var(--ink-2);--mute:var(--ink-3);--acc:var(--dot);--accbg:var(--teal-soft);--accbd:var(--teal-line);--accink:var(--teal);--ok:var(--dot);--okbg:var(--teal-soft);--okbd:var(--teal-line);--okink:var(--teal);--vio:var(--berry);--viobg:var(--berry-soft);--warnbg:var(--warn-soft);--warnink:var(--warn);--gray:var(--ink-2);--graybg:var(--soft-2)}
    :root{--surf:var(--panel);--surf2:var(--soft);--acc-bg:var(--accbg);--acc-bd:var(--accbd);--ok-bg:var(--okbg);--sec:var(--vio);--sec-bg:var(--viobg);--warn-bg:var(--warnbg);--inv-bg:var(--inv);--inv-ink:var(--oninv)}
    @media (prefers-color-scheme: dark){:root:not([data-theme=light]){${V3_DARK}}}
    *{box-sizing:border-box} [hidden]{display:none!important} html{overflow-x:hidden} body{overflow-x:clip} body{margin:0;background:var(--bg);color:var(--ink);font-family:"Pretendard", "IBM Plex Sans KR",system-ui,-apple-system,"Malgun Gothic",sans-serif;word-break:keep-all;overflow-wrap:anywhere}
    :focus-visible{outline:2px solid var(--teal);outline-offset:2px} h1:focus,h1:focus-visible,h2:focus,h2:focus-visible{outline:none}
    .ac2-wrap{margin:0 auto;padding:0;min-width:0} .ac2-card{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);overflow:hidden}
    .ac2-head{display:flex;align-items:center;gap:12px;padding:14px 18px;border-bottom:1px solid var(--line)}
    .ac2-logo{width:32px;height:32px;border-radius:8px;background:var(--btn);color:var(--onacc);display:flex;align-items:center;justify-content:center;font-weight:600;font-size:14px}
    .ac2-title{font-weight:600;font-size:16px;flex:1} .ac2-tabs{display:flex;flex-wrap:wrap;gap:4px;padding:8px 12px;border-bottom:1px solid var(--line)}
    .ac2-tab{min-height:40px;padding:0 14px;border:1px solid transparent;border-radius:8px;background:transparent;color:var(--mute);font-size:14px;cursor:pointer}
    .ac2-tab[aria-pressed=true]{border-color:var(--inv);background:var(--inv);color:var(--oninv);font-weight:600}
    .ac2-body{padding:18px;display:flex;flex-direction:column;gap:14px;min-width:0} .ac2-box{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;flex-direction:column;gap:8px;min-width:0;max-width:100%}
    /* three text sizes: a card's title, a field's label, a help line */
    .ac2-label{font-size:13.5px;font-weight:500} .ac2-help{font-size:12.5px;line-height:1.6;color:var(--mute)} .ac2-box>div.ac2-label:first-child{font-size:16px;font-weight:650}
    .ac2-row{display:flex;gap:8px;flex-wrap:wrap;min-width:0;max-width:100%} .ac2-row>input,.ac2-row>select{flex:1 1 180px;min-width:0;max-width:100%}
    input{height:42px;max-width:100%;border:1px solid var(--iline);border-radius:var(--rs);padding:0 12px;font-size:14px;background:var(--panel);color:var(--ink);font-family:inherit}
    button.ac2-btn{min-height:42px;padding:0 14px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-size:14px;cursor:pointer;font-family:inherit}
    button.ac2-primary{border-color:var(--btn);background:var(--btn);color:var(--onacc)} button.ac2-danger{border-color:var(--bad);color:var(--bad);background:transparent}
    button.ac2-btn:hover:not(:disabled),button.ac2-sbtn:hover:not(:disabled),button.ac2-kind:hover:not([aria-pressed=true]){background:var(--hover)} .ac2-seg button:hover:not([aria-pressed=true]){color:var(--ink);background:var(--soft)}
    button.ac2-primary:hover:not(:disabled),button.ac2-sbtn.ac2-primary:hover:not(:disabled){border-color:var(--acch);background:var(--acch);color:var(--onacc)} button.ac2-danger:hover:not(:disabled),button.ac2-sbtn.ac2-danger:hover:not(:disabled){border-color:var(--bad);background:var(--badbg);color:var(--bad)}
    .ac2-msg{font-size:13px;line-height:1.6;border-radius:var(--rs);padding:8px 10px} .ac2-ok{color:var(--okink);background:var(--okbg)} .ac2-err{color:var(--bad);background:var(--badbg)}
    select,textarea.ac2-area{min-height:42px;width:100%;min-width:0;max-width:100%;text-overflow:ellipsis;border:1px solid var(--iline);border-radius:var(--rs);padding:0 10px;font-size:14px;background:var(--panel);color:var(--ink);font-family:inherit}
    textarea.ac2-area{padding:8px 10px;font-family:ui-monospace,Consolas,monospace;resize:vertical}
    .ac2-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(220px,100%),1fr));gap:12px;min-width:0} .ac2-field{display:flex;flex-direction:column;gap:6px;min-width:0}
    .ac2-overlay{position:fixed;inset:0;background:rgba(0,0,0,.45);display:flex;align-items:center;justify-content:center;padding:16px;z-index:30}
    .ac2-dialog{width:100%;max-width:440px;background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:16px;display:flex;flex-direction:column;gap:10px}
    .ac2-dhead{display:flex;align-items:center;justify-content:space-between} .ac2-tokfield{width:100%;font-family:ui-monospace,Consolas,monospace}
    button.ac2-x{width:40px;height:40px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-size:20px;cursor:pointer}
    .ac2-kv{display:flex;justify-content:space-between;flex-wrap:wrap;gap:4px 12px;font-size:14px;min-width:0} .ac2-chip{display:flex;align-items:center;gap:10px}
    .ac2-dot{width:14px;height:14px;border-radius:50%;background:var(--mute);flex:none}
    .ac2-dot[data-chip=done]{background:var(--ok)} .ac2-dot[data-chip=generating]{background:var(--acc)} .ac2-dot[data-chip=retrying]{background:var(--warn)}
    .ac2-dot[data-chip=embedding_failed],.ac2-dot[data-chip=given_up]{background:var(--bad)}
    .ac2-act{display:flex;flex-wrap:wrap;gap:4px 10px;align-items:baseline;font-size:14px;padding:6px 0;border-top:1px solid var(--line)} .ac2-wide{flex-basis:100%}
    .ac2-mlist{display:flex;flex-direction:column;gap:10px} .ac2-mhead{align-items:center}
    .ac2-badge{font-size:12px;padding:2px 8px;border-radius:var(--rx);border:1px solid var(--line);color:var(--mute)}
    input[type=search]{flex:1;min-width:min(180px,100%)} textarea.ac2-wide{width:100%}
    .ac2-map{position:relative;height:60vh;min-height:320px;border:1px solid var(--line);border-radius:var(--r);overflow:hidden;touch-action:none;cursor:grab;background:radial-gradient(var(--line) 1px,transparent 1.3px) center/17px 17px,var(--surf2)}
    .ac2-wl{display:block;width:100%;height:100%;user-select:none} .ac2-wl text{font-size:13px;fill:var(--ink)} .ac2-wl text.wl-p{font-size:12px;fill:var(--mute)}
    .wl-trunk{stroke:var(--acc);stroke-width:3} .wl-trunk.wl-tin{stroke:var(--mute)} .wl-dash,.wl-bline{stroke:var(--mute);stroke-width:2;stroke-dasharray:4 3;fill:none}
    .wl-dot{fill:var(--panel);stroke:var(--acc);stroke-width:3} .wl-in .wl-dot{stroke:var(--mute)} .wl-off .wl-dot{stroke-dasharray:3 3} .wl-fork .wl-dot{stroke:var(--warn)}
    .wl-sel .wl-dot{fill:var(--acc)} .wl-ver{fill:var(--panel);stroke:var(--mute);stroke-width:1.5;stroke-dasharray:3 2} .ac2-wl text.wl-vt{font-size:11px;fill:var(--mute)}
    .wl-fold rect{fill:var(--panel);stroke:var(--iline);stroke-width:1.5;stroke-dasharray:5 4} .wl-branch rect{fill:var(--panel);stroke:var(--warn);stroke-width:1.5}
    .wl-node,.wl-fold,.wl-branch{cursor:pointer;outline:none} .wl-node:focus-visible .wl-dot{stroke-width:5} .wl-fold:focus-visible rect,.wl-branch:focus-visible rect{stroke-width:3}
    .ac2-ctl{position:absolute;right:10px;bottom:10px;display:flex;flex-wrap:wrap;gap:6px;justify-content:flex-end} .ac2-ctl button.ac2-btn{min-height:38px;min-width:42px;padding:0 10px}
    .ac2-pre{white-space:pre-wrap;word-break:break-word;font-size:14px;line-height:1.7;max-height:320px;overflow:auto} .ac2-ver summary{cursor:pointer;font-size:13px;color:var(--mute);min-height:32px}
    /* lists, rows, small buttons, tags and inline confirmations (UI design 10-27) */
    .ac2-h1{margin:0;font-size:20px;font-weight:600} .ac2-h2{margin:0;font-size:16px;font-weight:650;color:var(--ink)} .ac2-num{font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace} .ac2-num,.ac2-big,.ac2-stat>b{font-variant-numeric:tabular-nums}
    .ac2-list{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);overflow:hidden;min-width:0} .ac2-item{padding:12px 16px;border-bottom:1px solid var(--line2);display:flex;flex-direction:column;gap:8px;min-width:0} .ac2-item:last-child{border-bottom:0}
    .ac2-item[aria-current=true]{background:var(--soft)} .ac2-top{display:flex;flex-wrap:wrap;gap:8px 12px;align-items:flex-start;min-width:0} .ac2-main{flex:1 1 14em;min-width:0}
    .ac2-text{font-size:15px;line-height:1.6;overflow-wrap:anywhere;white-space:pre-wrap} .ac2-title2{font-size:15px;font-weight:500;overflow-wrap:anywhere} .ac2-meta{font-size:12px;line-height:1.6;color:var(--mute);margin-top:2px;overflow-wrap:anywhere}
    .ac2-tags{display:flex;flex-wrap:wrap;gap:6px;align-items:center} .ac2-tag{font-size:12px;font-weight:600;padding:3px 8px;border-radius:var(--rx);white-space:nowrap;color:var(--gray);background:var(--graybg);max-width:100%;overflow:hidden;text-overflow:ellipsis}
    .ac2-tag[data-tone=acc]{color:var(--accink);background:var(--accbg)} .ac2-tag[data-tone=warn]{color:var(--warnink);background:var(--warnbg)} .ac2-tag[data-tone=vio]{color:var(--vio);background:var(--viobg)}
    .ac2-tag[data-tone=blu]{color:var(--blu);background:var(--blubg)} .ac2-tag[data-tone=bad]{color:var(--bad);background:var(--badbg)} .ac2-tag[data-tone=ok]{color:var(--okink);background:var(--okbg)}
    .ac2-acts{display:flex;flex-wrap:wrap;gap:6px;align-items:center;min-width:0} button.ac2-sbtn{min-height:32px;padding:0 10px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-size:12px;cursor:pointer;font-family:inherit}
    button.ac2-sbtn.ac2-danger{border-color:var(--bad);color:var(--bad);background:transparent} button.ac2-sbtn.ac2-primary{border-color:var(--btn);background:var(--btn);color:var(--onacc)} button:disabled{opacity:.55;cursor:default}
    button.ac2-sbtn.ac2-awbtn{min-height:22px;padding:0 6px} .ac2-acts>.ac2-manage{display:flex;flex-wrap:wrap;gap:6px;margin-left:auto;padding-left:12px;border-left:1px solid var(--line)}
    .ac2-confirm{display:flex;flex-wrap:wrap;gap:8px;align-items:center;background:var(--badbg);color:var(--bad);border-radius:var(--rs);padding:10px 12px;font-size:13px;line-height:1.6} .ac2-confirm.ac2-calm{background:var(--soft);color:var(--ink)} .ac2-confirm>.ac2-say{flex:1 1 220px;min-width:0}
    .ac2-confirm button.ac2-btn{min-height:36px;font-size:13px} .ac2-panel{display:flex;flex-direction:column;gap:8px;background:var(--soft);border-radius:var(--rs);padding:10px 12px;font-size:13px;line-height:1.7;color:var(--ink2);min-width:0}
    .ac2-sub{display:flex;flex-wrap:wrap;align-items:stretch;gap:4px 20px;border-bottom:1px solid var(--line);margin:-18px -18px 0;padding:0 18px} button.ac2-subtab{flex:none;white-space:nowrap;min-height:44px;padding:9px 4px;border:0;border-bottom:2px solid transparent;border-radius:0;background:transparent;color:var(--ink2);font-size:14px;cursor:pointer;font-family:inherit}
    button.ac2-subtab:hover{color:var(--ink)} button.ac2-subtab[aria-pressed=true]{border-bottom-color:var(--acc);color:var(--ink);font-weight:650}
    .ac2-kinds{display:flex;flex-wrap:wrap;gap:6px} button.ac2-kind{min-height:36px;padding:0 12px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink2);font-size:13px;cursor:pointer;font-family:inherit}
    button.ac2-kind[aria-pressed=true]{border-color:var(--inv);background:var(--inv);color:var(--oninv);font-weight:600} .ac2-kind>b{margin-left:6px;font-weight:600;font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace}
    .ac2-group{padding:8px 16px;background:var(--soft);border-bottom:1px solid var(--line2);font-size:12px;font-weight:600;color:var(--ink2)}
    .ac2-meter{height:6px;border-radius:var(--rx);background:var(--hover);overflow:hidden;margin-top:6px} .ac2-meter>i{display:block;height:100%;background:var(--acc)} .ac2-meter>i[data-tone=vio]{background:var(--vio)} .ac2-meter>i[data-tone=ok]{background:var(--ok)} .ac2-meter>i[data-tone=warn]{background:var(--warn)}
    .ac2-stats{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(120px,100%),1fr));gap:10px} .ac2-stat{background:var(--soft);border:1px solid var(--line2);border-radius:var(--r);padding:10px 14px;min-width:0} .ac2-stat>b{display:block;font-size:20px;font-weight:600;font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace}
    .ac2-warn{background:var(--warnbg);color:var(--warnink);border-radius:var(--r);padding:12px 16px;font-size:13px;line-height:1.6} .ac2-dangerzone{border-color:var(--bad)}
    button.ac2-switch{position:relative;flex:none;width:44px;height:26px;border-radius:var(--rs);border:1px solid var(--iline);background:var(--mute);cursor:pointer;padding:0}
    button.ac2-switch[aria-checked=true]{background:var(--acc);border-color:var(--acc)} .ac2-knob{position:absolute;top:3px;left:3px;width:18px;height:18px;border-radius:var(--rx);background:var(--panel);box-shadow:0 1px 3px rgba(0,0,0,.25);transition:left .15s}
    button.ac2-switch[aria-checked=true] .ac2-knob{left:21px}
    .ac2-clamp{display:-webkit-box;-webkit-line-clamp:3;-webkit-box-orient:vertical;overflow:hidden} .ac2-check{width:20px;height:20px;flex:none;margin-top:3px}
    /* UI v3 shell: five screens on a 96px rail; under 720px a bottom bar of five */
    .ac2-shell{display:flex;min-height:100vh;min-height:100dvh;width:100%;min-width:0}
    .ac2-v3-rail{width:96px;flex:none;position:sticky;top:0;height:100vh;height:100dvh;display:flex;flex-direction:column;align-items:center;gap:6px;padding:14px 8px 12px;background:var(--frame);border-right:1px solid var(--line);overflow-y:auto}
    .ac2-v3-logo{width:44px;height:44px;flex:none;border-radius:14px;background:var(--btn);color:var(--onacc);display:flex;align-items:center;justify-content:center;margin-bottom:10px} .ac2-v3-logo .ac2-ic{width:22px;height:22px}
    .ac2-v3-nav{display:flex;flex-direction:column;gap:4px;width:100%}
    button.ac2-v3-navbtn{width:100%;min-height:62px;display:flex;flex-direction:column;align-items:center;justify-content:center;gap:5px;padding:6px 2px;border:0;border-radius:14px;background:transparent;color:var(--ink-2);font:inherit;font-size:12.5px;cursor:pointer}
    button.ac2-v3-navbtn .ac2-ic{width:22px;height:22px} button.ac2-v3-navbtn:hover{background:var(--soft-2);color:var(--ink)}
    button.ac2-v3-navbtn[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 4px var(--shadow)}
    .ac2-v3-railfoot{margin-top:auto;width:100%;padding-top:8px} .ac2-v3-railfoot button.ac2-v3-navbtn{min-height:54px;font-size:11.5px}
    .ac2-mainarea{flex:1;min-width:0;display:flex;flex-direction:column}
    /* the top bar (with the search row, the 설정 strip and the leave question) stays in view; clip, not hidden, so sticky works */
    .ac2-top-wrap{position:sticky;top:0;z-index:12;background:var(--frame)} .ac2-leave-slot:empty{display:none} .ac2-leave-slot{padding:8px 18px;border-bottom:1px solid var(--line);background:var(--paper)}
    .ac2-top-bar{display:flex;align-items:center;gap:8px;padding:10px 18px;border-bottom:1px solid var(--line);background:var(--frame);min-width:0}
    .ac2-v3-sr{position:absolute;width:1px;height:1px;margin:-1px;padding:0;overflow:hidden;clip-path:inset(50%);white-space:nowrap;border:0}
    button.ac2-v3-back{display:inline-flex;align-items:center;gap:2px;flex:none;min-height:40px;padding:0 10px 0 4px;border:0;border-radius:10px;background:transparent;color:var(--teal);font:inherit;font-size:14px;font-weight:650;cursor:pointer;white-space:nowrap} button.ac2-v3-back:hover{background:var(--soft-2)}
    button.ac2-v3-chat{display:flex;align-items:center;gap:8px;flex:0 1 auto;min-width:0;max-width:min(340px,100%);min-height:44px;padding:4px 8px 4px 12px;border:1px solid var(--line);border-radius:12px;background:var(--paper);color:var(--ink);font:inherit;text-align:left;cursor:pointer}
    button.ac2-v3-chat:hover{border-color:var(--teal-line)} .ac2-v3-chat>span{display:flex;flex-direction:column;min-width:0;flex:1 1 auto} .ac2-v3-chat .ac2-ic{color:var(--ink-3);width:16px;height:16px}
    .ac2-v3-chat b{font-size:14px;font-weight:650;white-space:nowrap;overflow:hidden;text-overflow:ellipsis} .ac2-v3-chat small{font-size:11.5px;color:var(--ink-3);white-space:nowrap;overflow:hidden;text-overflow:ellipsis} .ac2-v3-chat small:empty{display:none}
    .ac2-v3-chat[data-other=true]{border-color:var(--warn)} .ac2-v3-chat[data-other=true] small{color:var(--warn)}
    .ac2-v3-gap{flex:1 1 0;min-width:0}
    .ac2-v3-search{position:relative;display:flex;align-items:center;flex:0 1 300px;min-width:0} .ac2-v3-search>.ac2-ic{position:absolute;left:12px;color:var(--ink-3);pointer-events:none;width:16px;height:16px}
    .ac2-v3-search input[type=search]{flex:1 1 auto;width:100%;min-width:0;height:40px;padding:0 12px 0 34px;border-radius:999px;border-color:var(--line);background:var(--paper)}
    .ac2-v3-searchrow{padding:8px;border-bottom:1px solid var(--line);background:var(--frame)} .ac2-v3-searchrow .ac2-v3-search{flex:1 1 auto;display:flex}
    button.ac2-v3-status{display:inline-flex;align-items:center;gap:8px;flex:none;max-width:100%;min-height:40px;padding:0 14px 0 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:13px;font-weight:650;white-space:nowrap;cursor:pointer}
    button.ac2-v3-status[data-tone=ok]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal)} button.ac2-v3-status[data-tone=acc]{border-color:var(--teal-line);color:var(--teal)}
    button.ac2-v3-status[data-tone=warn]{border-color:transparent;background:var(--warn-soft);color:var(--warn)} button.ac2-v3-status[data-tone=bad]{border-color:transparent;background:var(--badbg);color:var(--bad)}
    .ac2-v3-status .ac2-sdot{width:8px;height:8px}
    button.ac2-v3-icon{width:40px;height:40px;flex:none;display:inline-flex;align-items:center;justify-content:center;padding:0;border:1px solid var(--line);border-radius:12px;background:var(--paper);color:var(--ink-2);cursor:pointer} button.ac2-v3-icon:hover{color:var(--ink);border-color:var(--teal-line)}
    .ac2-v3-only-m{display:none!important}
    .ac2-v3-subnav{display:flex;gap:4px;padding:6px 18px;border-bottom:1px solid var(--line);background:var(--frame);min-width:0}
    button.ac2-v3-subtab{flex:0 1 auto;min-width:0;min-height:36px;padding:0 14px;border:0;border-radius:999px;background:transparent;color:var(--ink-2);font:inherit;font-size:13.5px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;cursor:pointer}
    button.ac2-v3-subtab:hover{background:var(--soft-2);color:var(--ink)} button.ac2-v3-subtab[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 3px var(--shadow)} .ac2-v3-short{display:none}
    .ac2-content{flex:1;min-width:0;overflow-x:clip;max-width:1180px;width:100%;margin:0 auto}
    .ac2-bottom{display:none}
    /* a popover under what opened it; a sheet from the bottom under 720px */
    .ac2-sheet-bg{position:fixed;inset:0;z-index:40;background:transparent}
    .ac2-pop{position:fixed;z-index:41;width:min(360px,calc(100vw - 16px));max-height:min(72vh,560px);overflow:auto;display:flex;flex-direction:column;gap:8px;padding:12px;background:var(--paper);color:var(--ink);border:1px solid var(--line);border-radius:16px;box-shadow:0 14px 40px var(--shadow);outline:none}
    .ac2-pop-head{display:flex;align-items:center;justify-content:space-between;gap:8px;font-size:15px;font-weight:700} .ac2-pop-list{display:flex;flex-direction:column;gap:2px;min-width:0}
    button.ac2-pop-row{display:flex;align-items:center;gap:10px;width:100%;min-height:48px;padding:6px 10px;border:0;border-radius:10px;background:transparent;color:var(--ink);font:inherit;text-align:left;cursor:pointer;min-width:0}
    button.ac2-pop-row:hover{background:var(--soft)} button.ac2-pop-row[aria-current=true]{background:var(--teal-soft)} .ac2-pop-row>span:first-child{flex:1 1 auto;min-width:0;display:flex;flex-direction:column}
    .ac2-pop-row b{font-size:14px;font-weight:650;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-pop-row small{font-size:12px;color:var(--ink-3);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-pop-foot{display:flex;flex-direction:column;gap:6px;padding-top:8px;border-top:1px solid var(--line2)} .ac2-pop-foot button.ac2-btn{width:100%}
    .ac2-pop .ac2-kv{font-size:13px;padding:5px 0;border-bottom:1px solid var(--line2)} .ac2-pop .ac2-kv:last-of-type{border-bottom:0}
    .ac2-v3-toast{position:fixed;left:50%;bottom:24px;transform:translateX(-50%);z-index:35;display:flex;flex-wrap:wrap;align-items:center;gap:4px 12px;max-width:calc(100vw - 24px);padding:10px 16px;border-radius:14px;background:var(--inv);color:var(--oninv);font-size:13.5px;line-height:1.5;box-shadow:0 10px 30px var(--shadow)}
    .ac2-v3-toast button{min-height:32px;padding:0 4px;border:0;background:transparent;color:inherit;font:inherit;font-weight:700;text-decoration:underline;cursor:pointer}
    /* UI v3 home: the hero on the frame, then one sheet of paper */
    .ac2-v3-home{display:flex;flex-direction:column;gap:16px;min-width:0} .ac2-v3-hero{display:flex;flex-direction:column;gap:12px;min-width:0;padding:4px 2px 0}
    .ac2-v3-headline{margin:0;font-size:27px;line-height:1.3;font-weight:750;letter-spacing:-.02em;color:var(--ink);overflow-wrap:anywhere} .ac2-v3-headline b{color:var(--teal);font-weight:inherit} .ac2-v3-sub{font-size:13px;line-height:1.6;color:var(--ink-3)}
    .ac2-v3-alert{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;padding:12px 14px;border-radius:14px;font-size:13.5px;line-height:1.55;background:var(--warn-soft);color:var(--warn);min-width:0}
    .ac2-v3-alert[data-tone=bad]{background:var(--badbg);color:var(--bad)} .ac2-v3-alert[data-tone=acc]{background:var(--teal-soft);color:var(--teal)} .ac2-v3-alert>.ac2-main{flex:1 1 220px} .ac2-v3-alert small{display:block;font-size:12.5px;opacity:.9}
    .ac2-v3-alert button.ac2-sbtn{background:var(--paper);border-color:transparent;color:var(--ink)}
    button.ac2-v3-bubble{align-self:flex-start;max-width:min(560px,100%);min-width:0;padding:10px 14px;border:1px solid var(--line);border-radius:16px 16px 16px 4px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:14px;line-height:1.55;text-align:left;cursor:pointer}
    button.ac2-v3-bubble:hover{border-color:var(--teal-line)} .ac2-v3-bubble small{display:block;margin-bottom:2px;font-size:11.5px;color:var(--ink-3)} .ac2-v3-bubble>span{display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden;overflow-wrap:anywhere}
    .ac2-v3-strip{min-width:0;padding:10px 12px 8px;border:1px solid var(--line);border-radius:16px;background:var(--paper);display:flex;flex-direction:column;gap:4px}
    .ac2-v3-ribbon{display:block;width:100%;height:74px;overflow:visible;user-select:none} .ac2-v3-ribbon text{font-family:inherit;font-size:11px;fill:var(--ink-3)}
    .ac2-v3-ribbon .rb-line{stroke:var(--teal-line);stroke-width:3;stroke-linecap:round} .ac2-v3-ribbon .rb-end{fill:var(--teal-line)}
    .ac2-v3-ribbon .rb-mark{cursor:pointer;outline:none} .ac2-v3-ribbon .rb-flag{fill:var(--dot);stroke:var(--paper);stroke-width:1.5;stroke-linejoin:round} .ac2-v3-ribbon .rb-mark[data-secret=true] .rb-flag{fill:var(--berry)}
    .ac2-v3-ribbon .rb-stem{stroke:var(--teal-line);stroke-width:1.5} .ac2-v3-ribbon .rb-mark:hover .rb-flag,.ac2-v3-ribbon .rb-mark:focus-visible .rb-flag{stroke:var(--ink);stroke-width:2}
    .ac2-v3-ribbon .rb-badge rect{fill:var(--paper);stroke:var(--teal-line)} .ac2-v3-ribbon .rb-badge text{font-size:10px;font-weight:700;fill:var(--ink-2)}
    .ac2-v3-ribbon .rb-now rect{fill:var(--btn)} .ac2-v3-ribbon .rb-now text{fill:var(--onacc);font-size:11.5px;font-weight:700}
    .ac2-v3-striprow{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:6px 12px;min-width:0} .ac2-v3-striprow .ac2-legend{font-size:12px}
    .ac2-v3-paper{background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:20px;display:flex;flex-direction:column;gap:18px;min-width:0}
    .ac2-v3-fixhead{display:flex;flex-wrap:wrap;align-items:baseline;gap:4px 10px} .ac2-v3-fixes{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:10px}
    button.ac2-v3-fix{display:flex;flex-direction:column;align-items:flex-start;gap:6px;min-width:0;padding:12px 14px;border:1px solid var(--line);border-radius:14px;background:var(--soft);color:var(--ink);font:inherit;font-size:14px;font-weight:650;text-align:left;cursor:pointer}
    button.ac2-v3-fix:hover{border-color:var(--teal-line);background:var(--teal-soft)} button.ac2-v3-fix small{font-size:12px;font-weight:400;line-height:1.5;color:var(--ink-3)} .ac2-v3-fix .ac2-ic{color:var(--teal)} .ac2-v3-fix[data-tone=berry] .ac2-ic{color:var(--berry)}
    button.ac2-v3-fix[aria-pressed=true]{border-color:var(--teal);background:var(--teal-soft)}
    .ac2-v3-cols{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:28px;align-items:start} .ac2-v3-col{display:flex;flex-direction:column;gap:10px;min-width:0}
    .ac2-v3-h{margin:0;display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px;font-size:15px;font-weight:700;color:var(--ink)} .ac2-v3-h small{font-size:12px;font-weight:500;color:var(--ink-3)} .ac2-v3-h .ac2-sbtn{margin-left:auto}
    .ac2-v3-part{display:flex;flex-direction:column;gap:6px;min-width:0;padding-top:12px;border-top:1px solid var(--line2)} .ac2-v3-part:first-child{padding-top:0;border-top:0}
    .ac2-v3-rows{display:flex;flex-direction:column;min-width:0} .ac2-v3-row{min-width:0;border-bottom:1px solid var(--line2);border-radius:10px;transition:background .5s} .ac2-v3-row:last-child{border-bottom:0}
    .ac2-v3-row.ac2-v3-flash{background:var(--mark)} .ac2-v3-rowline{display:flex;align-items:center;gap:8px;min-width:0}
    button.ac2-v3-rowhead{flex:1 1 auto;min-width:0;display:flex;align-items:flex-start;gap:10px;padding:10px 4px;border:0;border-radius:10px;background:transparent;color:var(--ink);font:inherit;text-align:left;cursor:pointer} button.ac2-v3-rowhead:hover{background:var(--soft)}
    .ac2-v3-rowdot{width:8px;height:8px;flex:none;margin-top:8px;border-radius:50%;background:var(--dot)} .ac2-v3-rowdot[data-tone=berry]{background:var(--berry)} .ac2-v3-rowdot[data-tone=blu]{background:var(--blu)} .ac2-v3-rowdot[data-tone=warn]{background:var(--warn)}
    .ac2-v3-rowmain{flex:1 1 auto;min-width:0;display:flex;flex-direction:column;gap:3px} .ac2-v3-rowtext{font-size:14.5px;line-height:1.6;overflow-wrap:anywhere;white-space:pre-wrap} .ac2-v3-rowhead[aria-expanded=false] .ac2-v3-rowtext{display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden}
    .ac2-v3-rowmeta{display:flex;flex-wrap:wrap;align-items:center;gap:4px 8px;font-size:12px;line-height:1.5;color:var(--ink-3)} .ac2-v3-rowmeta .ac2-tag{font-size:11px;padding:1px 6px}
    .ac2-v3-rowopen{display:flex;flex-direction:column;gap:8px;min-width:0;padding:2px 4px 12px 22px} .ac2-v3-masked{display:inline-flex;align-items:center;gap:6px;font-size:13.5px;color:var(--berry)} .ac2-v3-masked .ac2-ic{width:15px;height:15px}
    .ac2-v3-rowslot:empty{display:none} .ac2-v3-rowslot{min-width:0;padding:0 4px 12px 22px} .ac2-v3-rowline>button.ac2-sbtn{flex:none;white-space:nowrap} .ac2-v3-tl .ac2-v3-rowslot{padding-left:2px}
    .ac2-pop-head button.ac2-v3-icon{width:32px;height:32px;border-color:transparent;background:transparent} .ac2-v3-home .ac2-list .ac2-item{padding:10px 4px}
    .ac2-v3-tl{position:relative;padding-left:18px} .ac2-v3-tl:before{content:"";position:absolute;left:5px;top:12px;bottom:12px;width:2px;border-radius:2px;background:var(--teal-line)}
    .ac2-v3-tl .ac2-v3-row{position:relative} .ac2-v3-tl .ac2-v3-rowdot{position:absolute;left:-17px;top:9px;box-shadow:0 0 0 3px var(--paper)} .ac2-v3-tl button.ac2-v3-rowhead{padding-left:2px} .ac2-v3-tl .ac2-v3-rowopen{padding-left:2px}
    .ac2-v3-group{display:inline-flex;align-self:flex-start;max-width:100%;margin-top:6px;padding:2px 10px;border-radius:999px;background:var(--soft-2);color:var(--ink-2);font-size:12px;font-weight:650;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-v3-empty{padding:14px;border:1px dashed var(--line);border-radius:14px;font-size:13.5px;line-height:1.6;color:var(--ink-3)}
    .ac2-v3-onb{display:flex;flex-direction:column;gap:4px;min-width:0;padding:20px;border:1px solid var(--teal-line);border-radius:20px;background:var(--paper)} .ac2-v3-onb h2{margin:0 0 4px;font-size:20px;line-height:1.35;font-weight:750}
    .ac2-v3-step{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;padding:10px 0;border-top:1px solid var(--line2)} .ac2-v3-step>.ac2-main{flex:1 1 200px}
    .ac2-v3-stepno{width:28px;height:28px;flex:none;display:inline-flex;align-items:center;justify-content:center;border-radius:50%;background:var(--soft-2);color:var(--ink-2);font-size:13px;font-weight:700} .ac2-v3-stepno[data-done=true]{background:var(--teal-soft);color:var(--teal)} .ac2-v3-stepno .ac2-ic{width:15px;height:15px}
    .ac2-v3-pagehead{display:flex;flex-wrap:wrap;align-items:flex-end;justify-content:space-between;gap:10px 16px;min-width:0} .ac2-v3-pagehead h1{margin:0;font-size:22px;line-height:1.3;font-weight:750}
    .ac2-v3-why{display:grid;grid-template-columns:minmax(0,1fr) auto;gap:4px 12px;align-items:center;font-size:13px} .ac2-v3-why .ac2-meter{grid-column:1/-1;margin:0 0 6px}
    .ac2-v3-hist{display:flex;flex-wrap:wrap;align-items:center;gap:6px 12px;width:100%;min-height:48px;padding:8px 4px;border:0;border-radius:10px;background:transparent;color:var(--ink);font:inherit;font-size:13.5px;text-align:left;cursor:pointer} button.ac2-v3-hist:hover{background:var(--soft)}
    .ac2-v3-hist>span:first-child{flex:1 1 160px;min-width:0} .ac2-v3-block{white-space:pre-wrap;word-break:break-word;font-size:13.5px;line-height:1.7;max-height:60vh;overflow:auto}
    .ac2-section{display:flex;flex-direction:column;gap:14px;min-width:0;max-width:100%}
    .ac2-seg{display:inline-flex;flex-wrap:wrap;gap:2px;padding:3px;border-radius:var(--rs);background:var(--hover);max-width:100%}
    .ac2-seg button{min-height:30px;padding:0 10px;border:0;border-radius:var(--rx);background:transparent;color:var(--ink2);font-size:12px;cursor:pointer;font-family:inherit}
    .ac2-seg button[aria-pressed=true]{background:var(--panel);color:var(--accink);font-weight:700;box-shadow:0 1px 3px rgba(16,25,48,.09)}
    #ac2-pre-kind{align-self:flex-start}
    .ac2-place-seg{flex-wrap:wrap;width:fit-content;max-width:100%;margin-bottom:8px} .ac2-stab{font-size:16px;font-weight:700}
    /* UI v2.2 visual parity (pass 1): icons, KPI cards, the five-step flow, split cards, diagrams */
    .ac2-ic{width:18px;height:18px;flex:none;vertical-align:middle}
    .ac2-sdot{display:inline-block;width:6px;height:6px;border-radius:50%;background:var(--mute);flex:none} .ac2-sdot[data-tone=ok]{background:var(--ok)} .ac2-sdot[data-tone=bad]{background:var(--bad)} .ac2-sdot[data-tone=warn]{background:var(--warn)} .ac2-sdot[data-tone=acc]{background:var(--acc)}
    .ac2-mono{font-family:ui-monospace,"IBM Plex Mono","Cascadia Code",Consolas,monospace;letter-spacing:0}
    button.ac2-ibtn{display:inline-flex;align-items:center;justify-content:center;gap:6px}
    .ac2-kpis{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:16px}
    .ac2-kpi{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;align-items:center;justify-content:space-between;gap:10px;min-width:0}
    .ac2-kpi h3{margin:0;font-size:13px;color:var(--ink2);font-weight:550} .ac2-kpi small{font-size:12.5px;color:var(--ink2)}
    .ac2-big{font-size:25px;line-height:1.35;letter-spacing:-.04em;font-weight:700;margin:5px 0 2px;white-space:nowrap;display:flex;align-items:center;gap:9px}
    .ac2-big .ac2-sdot{width:8px;height:8px}
    .ac2-chart{width:44px;height:44px;flex:none} .ac2-chart.ac2-dim{opacity:.35}
    .ac2-t-ok{color:var(--okink)} .ac2-t-warn{color:var(--warnink)} .ac2-t-bad{color:var(--bad)} .ac2-t-acc{color:var(--accink)} .ac2-t-mute{color:var(--mute)}
    .ac2-cardhead{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:10px;margin-bottom:8px} .ac2-cardhead h2{margin:0;font-size:16px;font-weight:650;color:var(--ink);display:flex;align-items:center;gap:8px}
    .ac2-card2{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;flex-direction:column;gap:8px;min-width:0;max-width:100%} .ac2-card2 .ac2-list{border:0;border-radius:0}
    .ac2-kpi button.ac2-sbtn{margin-top:8px}
    .ac2-start-step{display:flex;flex-wrap:wrap;align-items:center;gap:8px 12px;padding:10px 0;border-top:1px solid var(--line2)} .ac2-start-step>.ac2-main{flex:1 1 220px}
    .ac2-flow{display:flex;align-items:center;gap:8px} .ac2-flow>.ac2-ic{color:var(--mute);width:16px}
    button.ac2-step{flex:1;min-width:0;display:flex;flex-direction:column;align-items:flex-start;gap:9px;padding:14px;border:1px solid var(--line);border-radius:var(--rs);background:var(--soft);color:var(--ink2);font:inherit;font-size:13px;cursor:pointer;text-align:left}
    button.ac2-step:hover{border-color:var(--accbd)} button.ac2-step.ac2-chosen{border-color:var(--acc);background:var(--accbg)}
    .ac2-step-name{display:flex;align-items:center;gap:8px;font-weight:550} .ac2-step b{font-size:19px;line-height:1.25;color:var(--ink)}
    .ac2-step.ac2-off{border-style:dashed;color:var(--mute)} .ac2-step.ac2-off b{color:var(--mute);font-size:16px}
    .ac2-step .ac2-meter{width:100%;height:3px;margin:0}
    .ac2-summary{display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:10px;margin-top:8px;padding:10px 14px;border-radius:var(--rs);background:var(--soft);font-size:13px;color:var(--ink2)}
    button.ac2-link-btn{display:inline-flex;align-items:center;gap:4px;border:0;background:transparent;color:var(--accink);font:inherit;font-size:13px;font-weight:600;cursor:pointer;padding:4px}
    .ac2-split{display:grid;grid-template-columns:minmax(0,1.7fr) minmax(0,1fr);gap:16px;align-items:start}
    .ac2-actrow{display:flex;align-items:center;gap:12px;padding:8px 0;border-bottom:1px solid var(--line2)} .ac2-actrow:last-child{border-bottom:0}
    .ac2-actrow b{font-size:13px;font-weight:650} .ac2-actrow small{font-size:12.5px;color:var(--ink2)} .ac2-actrow time{margin-left:auto;font-size:12.5px;color:var(--mute);white-space:nowrap}
    .ac2-tile{width:32px;height:32px;flex:none;border-radius:var(--rs);display:inline-flex;align-items:center;justify-content:center;background:var(--hover);color:var(--ink2)}
    .ac2-tile[data-tone=acc]{background:var(--accbg);color:var(--acc)} .ac2-tile[data-tone=ok]{background:var(--okbg);color:var(--ok)} .ac2-tile[data-tone=warn]{background:var(--warnbg);color:var(--warn)} .ac2-tile[data-tone=sec]{background:var(--viobg);color:var(--vio)}
    .ac2-comp .ac2-stack{height:15px;margin:6px 0 10px;gap:2px;background:var(--hover)} .ac2-comp .ac2-stack>i+i{border-left:0}
    button.ac2-comprow{display:flex;align-items:center;justify-content:space-between;width:100%;padding:11px 2px;border:0;border-bottom:1px solid var(--line2);border-radius:0;background:none;color:var(--ink2);font:inherit;font-size:13px;cursor:pointer}
    button.ac2-comprow:last-child{border-bottom:0;border-top:1px dashed var(--line)} button.ac2-comprow:hover{color:var(--accink)}
    .ac2-comprow>span{display:flex;align-items:center;gap:8px} .ac2-comprow b{color:var(--ink)}
    details.ac2-fold>summary{cursor:pointer;font-weight:600;font-size:13px;color:var(--ink2);min-height:28px;display:flex;align-items:center}
    details.ac2-fold[open]>summary{margin-bottom:8px}
    .ac2-caps{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(220px,100%),1fr));gap:16px}
    .ac2-cap{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;display:flex;flex-direction:column;gap:6px;min-width:0}
    .ac2-cap .ac2-big{font-size:22px;margin:0} .ac2-cap .ac2-meter{height:8px}
    .ac2-diagram{--tracks:repeat(5,minmax(0,1fr));display:flex;flex-direction:column;gap:8px}
    .ac2-prompt,.ac2-braces{display:grid;grid-template-columns:var(--tracks);gap:5px}
    .ac2-block{padding:15px 5px;border:1px solid var(--line);background:var(--soft);border-radius:var(--rs);text-align:center;font-size:13px;font-weight:600;color:var(--ink2)}
    .ac2-block.ac2-mem{background:var(--accbg);border-color:var(--accbd);color:var(--accink)}
    .ac2-braces{text-align:center;font-size:12px} .ac2-braces>span:before{content:"";display:block;height:7px;border:1px solid currentColor;border-top:0;margin-bottom:5px}
    .ac2-ttl{position:relative;height:10px;border-radius:3px;background:var(--hover)} .ac2-ttl>i{position:absolute;left:0;top:0;bottom:0;border-radius:3px;background:var(--ok)} .ac2-ttl>b{position:absolute;top:-3px;bottom:-3px;width:2px;background:var(--ink2)}
    .ac2-choices{display:grid;grid-template-columns:repeat(auto-fit,minmax(min(170px,100%),1fr));gap:8px}
    button.ac2-choice{padding:14px;display:grid;gap:9px;justify-items:start;align-content:start;text-align:left;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);color:var(--ink2);font:inherit;font-size:13px;cursor:pointer;min-width:0}
    button.ac2-choice:hover{border-color:var(--accbd)} button.ac2-choice[aria-pressed=true]{border-color:var(--acc);background:var(--accbg);color:var(--accink)}
    button.ac2-choice b{color:var(--ink);font-size:14px} button.ac2-choice svg{max-width:100%}
    .ac2-load{display:flex;align-items:center;gap:4px;font-size:12px} .ac2-load i{width:13px;height:6px;border-radius:1px;background:var(--line)} .ac2-load i[data-on=true]{background:var(--acc)}
    .ac2-stack{display:flex;height:12px;border-radius:var(--rx);overflow:hidden;background:var(--hover)} .ac2-stack>i{display:block;height:100%} .ac2-stack>i+i{border-left:2px solid var(--panel)}
    .ac2-legend{display:flex;flex-wrap:wrap;gap:6px 14px;font-size:12px;color:var(--ink2)} .ac2-legend>span{display:inline-flex;align-items:center;gap:6px} .ac2-key{display:inline-block;width:9px;height:9px;border-radius:2px;flex:none}
    .ac2-net{display:flex;align-items:center;gap:8px} .ac2-node{flex:1;min-width:0;border:1px solid var(--line);border-radius:var(--r);background:var(--soft);padding:14px;text-align:center;display:flex;flex-direction:column;gap:4px}
    .ac2-link{flex:none;width:11%;min-width:64px;text-align:center;font-size:12px;font-family:ui-monospace,Consolas,monospace;color:var(--okink)} .ac2-link svg{display:block;width:100%;height:16px;color:var(--ok)}
    .ac2-node{align-items:center;justify-content:center;min-height:120px} .ac2-node .ac2-ic{width:24px;height:24px;color:var(--acc)}
    .ac2-body{padding-bottom:84px}
    .ac2-heat{display:grid;grid-template-columns:repeat(10,minmax(0,1fr));gap:3px} .ac2-heat i{display:block;height:10px;border-radius:2px;background:var(--hover)} .ac2-heat i[data-hit=true]{background:var(--acc)}
    /* relationship graph */
    .ac2-rel{display:grid;grid-template-columns:minmax(0,62fr) minmax(0,38fr);gap:14px;align-items:start}
    .ac2-relmap{padding:0;overflow:hidden} .ac2-relsvg{display:block;width:100%;height:clamp(460px,calc(100vh - 280px),620px);user-select:none;background:radial-gradient(var(--line) 1px,transparent 1.3px) center/17px 17px,var(--surf2)}
    .ac2-relstage{position:relative;touch-action:none;overflow:hidden;cursor:grab} .ac2-relstage:active{cursor:grabbing}
    .ac2-rel-ctl{right:12px;bottom:12px;gap:4px;padding:4px;align-items:center;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);box-shadow:0 2px 8px rgba(16,25,48,.12)} .ac2-rel-ctl button.ac2-btn{min-height:32px;min-width:36px;padding:0 8px;font-size:13px}
    .ac2-rel-zoom{min-width:44px;padding:0 4px;text-align:center;font-size:12px;font-weight:650;color:var(--ink2);font-variant-numeric:tabular-nums}
    .ac2-rel-toggles{display:flex;flex-wrap:wrap;gap:8px;align-items:center}
    .ac2-rel-chip{display:inline-flex;align-items:center;gap:10px;padding:6px 10px 6px 12px;border:1px solid var(--line);border-radius:999px;background:var(--panel);flex:0 0 auto;min-height:38px;max-width:100%}
    .ac2-rel-chip>.ac2-top{gap:10px;align-items:center;flex-wrap:nowrap} .ac2-rel-chip .ac2-main{flex:0 1 auto;min-width:0;white-space:nowrap;margin:0;cursor:pointer}
    .ac2-rel-chip:has([aria-checked=true]){border-color:var(--accbd);background:var(--accbg)}
    .ac2-rel-cnt{display:inline-block;min-width:20px;padding:1px 7px;border-radius:999px;background:var(--soft);color:var(--ink2);font-size:11px;font-weight:700;text-align:center;font-variant-numeric:tabular-nums}
    .ac2-rel-cnt:empty{display:none}
    .ac2-relsvg .rel-other{fill:var(--warnbg);stroke:var(--warn);stroke-width:1.5}
    .ac2-shapekey{display:inline-block;flex:none;width:14px;height:10px;border:1.5px solid var(--accbd);background:var(--panel)} .ac2-shapekey[data-k=person]{width:11px;height:11px;border-radius:50%} .ac2-shapekey[data-k=place]{border-color:var(--okbd);background:var(--okbg);border-radius:3px} .ac2-shapekey[data-k=other]{border-color:var(--warn);background:var(--warnbg);border-radius:999px}
    .ac2-relbar{display:flex;flex-wrap:wrap;align-items:center;gap:10px 18px} .ac2-relpick{display:flex;align-items:center;gap:8px;min-width:0;max-width:100%} .ac2-relpick select{width:auto;min-height:36px;max-width:min(260px,100%)}
    .ac2-relsvg .rel-quiet{opacity:0;transition:opacity .12s} .ac2-relsvg [data-graph]:hover .rel-quiet,.ac2-relsvg [data-graph]:focus-visible .rel-quiet{opacity:1}
    .ac2-relscroll{max-height:300px;overflow:auto;padding:0 2px 12px} .ac2-relpanel{padding-bottom:18px}
    .ac2-relrec{display:flex;flex-direction:column;min-width:0;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);overflow:hidden}
    .ac2-relrec>button.ac2-relrec-head{width:100%;min-height:36px;padding:6px 10px;border:0;border-radius:0;background:transparent;color:var(--ink);display:flex;flex-direction:column;align-items:stretch;gap:4px;text-align:left}
    .ac2-relrec>button.ac2-relrec-head:not(:disabled):hover{background:var(--hover)} .ac2-relrec>button.ac2-relrec-head[aria-expanded=true]{background:var(--soft)}
    .ac2-relrec>button.ac2-relrec-head:disabled{cursor:not-allowed;color:var(--mute)}
    .ac2-relrec-line{display:flex;flex-wrap:wrap;gap:8px;align-items:center;min-width:0} .ac2-relrec-line>.ac2-relrec-ic{margin-left:auto;width:16px;height:16px;flex:none;color:var(--mute)}
    .ac2-relrec-prev{display:block;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:var(--ink2);font-size:12px}
    .ac2-relrec-body{display:flex;flex-direction:column;gap:6px;padding:10px 12px;border-top:1px solid var(--line);background:var(--panel);color:var(--ink)}
    .ac2-relrec-body .ac2-text{font-size:14px} .ac2-relrec-foot{display:flex;flex-wrap:wrap;align-items:center;gap:8px}
    .ac2-relsvg [data-graph]{cursor:pointer;outline:none} .ac2-relsvg .ac2-dim{opacity:.22} .ac2-relsvg text{fill:var(--ink);font-size:15px;font-weight:650;font-family:inherit}
    .ac2-relsvg .rel-shape{fill:var(--panel);stroke:var(--accbd);stroke-width:1.5} .ac2-relsvg .rel-place{fill:var(--okbg);stroke:var(--okbd);stroke-width:1.5}
    .ac2-relsvg [aria-pressed=true] .rel-shape,.ac2-relsvg [data-graph]:focus-visible .rel-shape{stroke:var(--acc);stroke-width:3}
    .ac2-relsvg .rel-wire{fill:none;stroke:var(--acc);stroke-linecap:round} .ac2-relsvg .rel-bound{fill:none;stroke:var(--vio);stroke-width:2;stroke-dasharray:5 6}
    .ac2-relsvg [aria-pressed=true] .rel-wire{stroke-width:4} .ac2-relsvg .rel-badge{fill:var(--panel);stroke:var(--accbd)} .ac2-relsvg .rel-badge-sec{fill:var(--panel);stroke:var(--secbd)}
    .ac2-relsvg text.rel-count{font-size:11px;font-weight:700}
    .ac2-relsvg [data-graph=node]{cursor:grab} .ac2-relsvg [data-graph=node]:active{cursor:grabbing}
    .ac2-relsvg [data-quiet=true] .rel-wire{transition:opacity .15s} .ac2-relsvg [data-quiet=true]:hover .rel-wire,.ac2-relsvg [data-quiet=true]:focus-visible .rel-wire{opacity:.85}
    .ac2-relsvg.ac2-secfocus [data-shared-only=true]{opacity:.22}
    .ac2-veil{filter:blur(5px);user-select:none}
    /* body rhythm */
    .ac2-wheel{display:block;width:min(100%,350px);max-width:350px;margin:0 auto} .ac2-wheel text{fill:var(--ink);font-family:inherit}
    .ac2-wheel-note{text-align:center;font-size:12.5px;color:var(--ink2);margin:8px 0 10px}
    .ac2-wheel-legend{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:8px 18px;font-size:12px;color:var(--ink2);max-width:360px;margin:0 auto}
    .ac2-wheel-legend .ac2-kv{font-size:12px;flex-wrap:nowrap;align-items:center} .ac2-wheel-legend .ac2-kv>span:first-child{display:inline-flex;align-items:center;gap:6px;color:var(--ink)}
    .ac2-wheel-legend i{display:inline-block;width:10px;height:10px;border-radius:3px;flex:none}
    .ac2-wheel-legend .ac2-wheel-ov-row{grid-column:1 / -1;padding-top:6px;border-top:1px solid var(--line2)}
    .ac2-wheel-legend i.ac2-wheel-ov-ic{width:8px;height:8px;border-radius:1.5px;transform:rotate(45deg);background:var(--wh-fer);margin:0 1px}
    /* body screen: settings card, toolbar, person picker and the add-person dialog */
    .ac2-person-tools{display:flex;flex-wrap:wrap;align-items:center;gap:8px} .ac2-person-tools>.ac2-help{flex:1 1 240px;min-width:0}
    .ac2-person-tools button.ac2-btn{display:inline-flex;align-items:center;gap:6px}
    .ac2-person-tools button.ac2-btn-soft{background:var(--accbg);border-color:var(--accbd);color:var(--accink);font-weight:650;cursor:pointer} .ac2-person-tools button.ac2-btn-soft:hover:not(:disabled){border-color:var(--acc);background:var(--accbg)}
    .ac2-person-bar{gap:10px} .ac2-person-chips{display:flex;flex-wrap:wrap;gap:6px}
    button.ac2-person-chip{display:inline-flex;align-items:center;gap:8px;min-height:36px;max-width:100%;padding:0 6px 0 12px;border:1px solid var(--iline);border-radius:var(--rs);background:var(--panel);color:var(--ink2);font:inherit;font-size:13px;cursor:pointer}
    button.ac2-person-chip:hover{border-color:var(--accbd)} button.ac2-person-chip[aria-pressed=true]{border-color:var(--acc);background:var(--accbg);color:var(--accink);font-weight:650}
    .ac2-person-chip>span{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0} .ac2-person-chip>small{flex:none;font-size:11.5px;font-weight:600;padding:2px 7px;border-radius:var(--rx);background:var(--hover);color:var(--ink2)}
    .ac2-person-chip>small[data-tone=acc]{background:var(--accbg);color:var(--accink)} .ac2-person-chip>small[data-tone=warn]{background:var(--warnbg);color:var(--warnink)} .ac2-person-chip>small[data-tone=ok]{background:var(--okbg);color:var(--okink)} .ac2-person-chip>small[data-tone=mute]{background:var(--graybg);color:var(--mute)}
    button.ac2-person-chip[aria-pressed=true]>small{background:var(--panel)}
    .ac2-modal-bg{position:fixed;inset:0;z-index:30;display:flex;align-items:center;justify-content:center;padding:16px;background:rgba(16,24,40,.45)}
    [data-theme=dark] .ac2-modal-bg{background:rgba(0,0,0,.6)}
    .ac2-modal{width:100%;max-width:460px;max-height:calc(100vh - 32px);max-height:calc(100dvh - 32px);display:flex;flex-direction:column;gap:10px;padding:16px;background:var(--panel);color:var(--ink);border:1px solid var(--line);border-radius:var(--r);box-shadow:0 12px 32px rgba(16,25,48,.22)}
    .ac2-modal input[type=search]{flex:none;width:100%}
    .ac2-modal-list{max-height:50vh;overflow:auto;display:flex;flex-direction:column;border:1px solid var(--line2);border-radius:var(--rs)}
    .ac2-modal-row{display:flex;align-items:center;gap:10px;padding:8px 12px;border-bottom:1px solid var(--line2);font-size:14px} .ac2-modal-row:last-child{border-bottom:0} .ac2-modal-row>span{flex:1;min-width:0;overflow-wrap:anywhere}
    /* chats: two cards a row, a three-way stats line */
    .ac2-chatgrid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:14px;align-items:start}
    .ac2-chatgrid>.ac2-item{background:var(--panel);border:1px solid var(--line);border-radius:var(--r);padding:18px;gap:12px} .ac2-chatgrid>.ac2-item[aria-current=true]{border-color:var(--accbd);background:var(--panel)}
    .ac2-chat-stats{display:grid;grid-template-columns:repeat(3,minmax(0,1fr));text-align:center;padding:8px 0;border-top:1px solid var(--line2);border-bottom:1px solid var(--line2)}
    .ac2-chat-stats>div+div{border-left:1px solid var(--line)} .ac2-chat-stats b{display:block;font-size:19px;font-weight:650;color:var(--ink);font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace} .ac2-chat-stats small{font-size:12px;color:var(--mute)}
    .ac2-spark{display:flex;align-items:flex-end;gap:3px;height:33px;width:94px;flex:none}
    .ac2-preg{display:flex;flex-direction:column;gap:6px;font-size:12px;color:var(--ink2)}
    .ac2-pstages{display:grid;text-align:center;gap:0} .ac2-pstages>div{display:flex;flex-direction:column;gap:2px;border-left:1px solid var(--line)} .ac2-pstages>div:first-child{border-left:0}
    .ac2-pbar{position:relative;height:18px;display:flex;background:var(--hover);border-radius:var(--rx)} .ac2-pbar>i{display:block;height:100%}
    .ac2-pbar .p-past{background:var(--ok)} .ac2-pbar .p-now{background:var(--acc)} .ac2-pbar .p-est{background:var(--warnbg);outline:1.5px dashed var(--warn);outline-offset:-1.5px}
    .ac2-pbar .p-ahead{flex:auto;background:repeating-linear-gradient(135deg,var(--accbd) 0 2px,var(--accbg) 2px 4px)}
    .ac2-pmark{position:absolute;top:50%;width:13px;height:13px;transform:translate(-50%,-50%);border-radius:50%;background:var(--panel);border:3px solid var(--acc)} .ac2-pmark[data-tone=warn]{border-color:var(--warn)}
    .ac2-pterm{position:absolute;top:-4px;height:26px;border-left:1px solid var(--ink)}
    .ac2-pticks{position:relative;height:20px;color:var(--mute)} .ac2-pticks>span{position:absolute;transform:translateX(-50%);white-space:nowrap} .ac2-pticks>span:first-child{transform:none} .ac2-pticks>span:last-child{transform:translateX(-100%)}
    .ac2-lock{background:var(--soft);border:1px dashed var(--warn);border-radius:var(--rs);padding:10px 12px;display:flex;flex-direction:column;gap:8px}
    /* body: settings full width above the direct record, levels as pill strips */
    .ac2-body-cols{display:flex;flex-direction:column;gap:14px}
    .ac2-body-cols>.ac2-box{min-width:0;gap:12px}
    .ac2-body-core{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:12px 16px;align-items:start}
    .ac2-body-rec{display:grid;grid-template-columns:minmax(180px,1fr) minmax(220px,1.4fr) auto;gap:12px 14px;align-items:end}
    .ac2-body-rec>.ac2-acts{justify-content:flex-end}
    .ac2-body-sliders,.ac2-body-traits{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px 16px;margin:10px 0}
    .ac2-range{display:flex;flex-direction:column;gap:6px;min-width:0;padding:10px 12px;border:1px solid var(--line2);border-radius:var(--rs);background:var(--panel)}
    .ac2-range-head{display:flex;flex-wrap:wrap;align-items:center;gap:6px 8px;min-width:0} .ac2-range-head>.ac2-help{flex:1 1 auto;min-width:0}
    .ac2-range-val{font-family:ui-monospace,"IBM Plex Mono",Consolas,monospace;font-variant-numeric:tabular-nums;font-size:12.5px;font-weight:650;color:var(--accink);background:var(--accbg);border-radius:var(--rx);padding:2px 8px;white-space:nowrap}
    .ac2-range input[type=range]{width:100%;height:26px;margin:0;padding:0;border:0;background:transparent;accent-color:var(--acc);cursor:pointer}
    .ac2-range input[type=number]{width:100%} .ac2-range-custom input{height:auto;margin:0;padding:0;accent-color:var(--acc)}
    .ac2-range-ticks{display:flex;justify-content:space-between;gap:8px;font-size:11.5px;color:var(--mute);font-variant-numeric:tabular-nums}
    .ac2-range-custom{display:flex;align-items:center;gap:6px;font-size:12.5px;color:var(--ink2);cursor:pointer;width:max-content;max-width:100%}
    .ac2-trait-row{display:flex;flex-direction:column;gap:6px;min-width:0}
    .ac2-trait-row .ac2-lvl-group{display:flex;flex-wrap:wrap} .ac2-trait-row .ac2-lvl-btn{flex:1 1 auto;min-width:56px;padding:4px 10px}
    .ac2-lvl-list{display:flex;flex-direction:column;gap:10px}
    @media (min-width:900px){.ac2-lvl-list{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px 24px} .ac2-lvl-list>.ac2-help{grid-column:1/-1} .ac2-lvl-list>.ac2-lvl-row{grid-template-columns:1fr;gap:6px}}
    .ac2-lvl-row{display:grid;grid-template-columns:minmax(108px,auto) minmax(0,1fr);gap:8px 12px;align-items:center}
    .ac2-lvl-head{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0}
    .ac2-lvl-group{display:grid;grid-template-columns:repeat(auto-fit,minmax(52px,1fr));gap:6px}
    .ac2-lvl-btn{min-height:34px;padding:4px 6px;border:1px solid var(--line);border-radius:var(--rs);background:var(--panel);color:var(--ink);font-family:inherit;font-size:12.5px;font-weight:600;line-height:1.2;cursor:pointer;text-align:center;white-space:nowrap;transition:background .12s,border-color .12s}
    .ac2-lvl-btn:hover{border-color:var(--accbd)}
    .ac2-lvl-btn[aria-pressed=true]{background:var(--accbg);border-color:var(--accbd);color:var(--accink);font-weight:700}
    .ac2-body-facts{max-height:280px;overflow:auto;display:flex;flex-direction:column;gap:8px}
    .ac2-body-fact{padding:8px 10px;border:1px solid var(--line2);border-radius:var(--rs);background:var(--panel)}
    .ac2-body-divider{border-top:1px solid var(--line);padding-top:12px;margin-top:4px;display:flex;flex-direction:column;gap:10px}
    @media (max-width:920px){.ac2-body-core{grid-template-columns:repeat(2,minmax(0,1fr))}}
    @media (max-width:760px){.ac2-body-sliders,.ac2-body-traits{grid-template-columns:1fr}}
    @media (max-width:640px){.ac2-body-rec{grid-template-columns:1fr}}
    @media (max-width:560px){.ac2-lvl-row{grid-template-columns:1fr} .ac2-body-core{grid-template-columns:1fr}}
    /* UI v3 slice 2: 기억 (two panes from 1080px, rows that open in place, one search), 인물 (four parts), the calm graph */
    .ac2-v3-seg{display:inline-flex;flex-wrap:wrap;gap:2px;padding:4px;border-radius:14px;background:var(--soft-2);max-width:100%;min-width:0;align-self:flex-start}
    .ac2-v3-seg button{flex:none;min-height:38px;padding:0 16px;border:0;border-radius:11px;background:transparent;color:var(--ink-2);font:inherit;font-size:14px;white-space:nowrap;cursor:pointer}
    .ac2-v3-seg button:hover{color:var(--ink)} .ac2-v3-seg button[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 4px var(--shadow)}
    .ac2-v3-seg.ac2-v3-seg-s{align-self:stretch;display:flex;margin:0 6px} .ac2-v3-seg.ac2-v3-seg-s button{flex:1 1 0;min-height:32px;padding:0 6px;font-size:12.5px}
    .ac2-v3-mempanes{display:flex;flex-direction:column;gap:14px;min-width:0} .ac2-v3-memside{display:none}
    .ac2-v3-memmain{display:flex;flex-direction:column;gap:12px;min-width:0;background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:20px} .ac2-v3-memmain>.ac2-v3-search{flex:none;width:100%}
    .ac2-v3-memtop{display:flex;flex-direction:column;gap:8px;min-width:0} .ac2-v3-chips{display:flex;flex-wrap:wrap;gap:6px;align-items:center;min-width:0}
    button.ac2-v3-chip{display:inline-flex;align-items:center;gap:6px;min-height:36px;max-width:100%;padding:0 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:13px;white-space:nowrap;cursor:pointer}
    button.ac2-v3-chip:hover{border-color:var(--teal-line)} button.ac2-v3-chip[aria-pressed=true]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal);font-weight:700} .ac2-v3-chip b{font-weight:600;font-variant-numeric:tabular-nums;opacity:.8} .ac2-v3-chip .ac2-ic{width:15px;height:15px}
    .ac2-v3-memtools{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0;max-width:100%} .ac2-v3-memtools .ac2-v3-seg.ac2-v3-seg-s{flex:0 1 auto;align-self:center;margin:0;padding:3px} .ac2-v3-memtools .ac2-v3-seg.ac2-v3-seg-s button{flex:0 1 auto;min-height:30px;padding:0 10px}
    @media (min-width:720px){.ac2-v3-plist .ac2-v3-kinds{gap:4px} .ac2-v3-plist .ac2-v3-kinds button.ac2-v3-chip{min-height:32px;padding:0 9px;gap:4px;font-size:12.5px} .ac2-v3-plist .ac2-v3-kinds .ac2-ic{width:13px;height:13px}}
    .ac2-v3-chips select{width:auto;min-height:36px;min-width:0;max-width:100%;border-radius:999px;border-color:var(--line);font-size:13px}
    .ac2-v3-sideh{margin:14px 0 4px;padding:0 10px;font-size:12px;font-weight:700;color:var(--ink-3)} .ac2-v3-sideh:first-child{margin-top:0}
    button.ac2-v3-sideitem{display:flex;align-items:center;gap:8px;width:100%;min-height:36px;padding:4px 10px;border:0;border-radius:10px;background:transparent;color:var(--ink-2);font:inherit;font-size:13.5px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-sideitem:hover{background:var(--soft-2);color:var(--ink)} button.ac2-v3-sideitem[aria-pressed=true]{background:var(--paper);color:var(--teal);font-weight:700;box-shadow:0 1px 3px var(--shadow)}
    .ac2-v3-sideitem>span{flex:1 1 auto;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-sideitem>b{flex:none;font-size:12px;font-weight:600;color:var(--ink-3);font-variant-numeric:tabular-nums} .ac2-v3-sideitem .ac2-ic{width:16px;height:16px}
    .ac2-v3-sech{margin:0;display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px;font-size:13.5px;font-weight:700;color:var(--ink)} .ac2-v3-sech small{font-size:12px;font-weight:500;color:var(--ink-3)} .ac2-v3-sech .ac2-sbtn{margin-left:auto}
    .ac2-v3-findsec{display:flex;flex-direction:column;gap:8px;min-width:0;padding-top:14px;border-top:1px solid var(--line2)} .ac2-v3-findsec:first-child,.ac2-v3-stream[data-find=false]>.ac2-v3-findsec{padding-top:0;border-top:0}
    .ac2-v3-ents{display:flex;flex-wrap:wrap;gap:8px;min-width:0}
    button.ac2-v3-ent{display:inline-flex;align-items:center;gap:8px;min-height:44px;max-width:100%;padding:4px 14px 4px 5px;border:1px solid var(--line);border-radius:999px;background:var(--soft);color:var(--ink);font:inherit;font-size:14px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-ent:hover{border-color:var(--teal-line);background:var(--teal-soft)} .ac2-v3-ent>span{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-ent small{flex:none;font-size:12px;color:var(--ink-3)}
    button.ac2-v3-ent.ac2-v3-setjump{border-radius:14px;padding:4px 14px} .ac2-v3-setjump .ac2-ic{width:16px;height:16px;color:var(--teal)}
    .ac2-v3-ava{flex:none;display:inline-flex;align-items:center;justify-content:center;width:34px;height:34px;border-radius:50%;background:var(--teal-soft);color:var(--teal);font-size:14px;font-weight:700} .ac2-v3-ava .ac2-ic{width:17px;height:17px}
    .ac2-v3-ava[data-k=place]{border-radius:10px;background:var(--blubg);color:var(--blu)} .ac2-v3-ava[data-k=other]{border-radius:10px;background:var(--warn-soft);color:var(--warn)}
    .ac2-v3-ava.ac2-v3-ava-l{width:56px;height:56px;font-size:22px} .ac2-v3-ava.ac2-v3-ava-l[data-k=place],.ac2-v3-ava.ac2-v3-ava-l[data-k=other]{border-radius:16px} .ac2-v3-ava-l .ac2-ic{width:26px;height:26px}
    .ac2-v3-turnbadge{flex:none;margin-top:2px;padding:1px 8px;border-radius:999px;background:var(--soft-2);color:var(--ink-2);font-size:12px;font-weight:650;white-space:nowrap}
    mark.ac2-v3-mark{background:var(--mark);color:inherit;border-radius:3px;padding:0 1px}
    .ac2-v3-mem .ac2-v3-rowline{align-items:flex-start} .ac2-v3-mem .ac2-v3-rowline>.ac2-check{margin:12px 0 0 2px}
    .ac2-v3-memlabel{font-size:12.5px;line-height:1.5;color:var(--ink-3)} .ac2-v3-mem[data-secret=true] .ac2-v3-memlabel{color:var(--berry)} .ac2-v3-mem[data-hold=mute] .ac2-v3-rowtext{color:var(--ink-3)}
    .ac2-v3-mem[data-open=true]{background:var(--soft);border-bottom-color:transparent} .ac2-v3-mem[data-open=true] button.ac2-v3-rowhead:hover{background:transparent}
    .ac2-v3-memopen{display:flex;flex-direction:column;gap:12px;min-width:0;padding:2px 10px 14px 4px} .ac2-v3-memopen:empty{display:none} .ac2-v3-mem .ac2-v3-rowslot{padding-right:10px}
    .ac2-v3-memsec{display:flex;flex-direction:column;gap:6px;min-width:0} .ac2-v3-memsec .ac2-panel{background:var(--paper);border:1px solid var(--line2)} .ac2-v3-memsec .ac2-list{border-color:var(--line2)}
    .ac2-v3-kvs{display:flex;flex-direction:column;min-width:0;padding:4px 12px;border:1px solid var(--line2);border-radius:var(--rs);background:var(--paper)}
    .ac2-v3-kvs .ac2-kv{font-size:13px;line-height:1.6;padding:6px 0;border-bottom:1px solid var(--line2);justify-content:flex-start} .ac2-v3-kvs .ac2-kv:last-child{border-bottom:0} .ac2-v3-kvs .ac2-kv>.ac2-help{flex:0 0 7.5em} .ac2-v3-kvs .ac2-kv>span:last-child{flex:1 1 12em;min-width:0}
    .ac2-v3-ro{display:flex;align-items:center;gap:8px;padding:8px 12px;border-radius:var(--rs);background:var(--soft-2);color:var(--ink-2);font-size:13px;line-height:1.5} .ac2-v3-ro .ac2-ic{width:15px;height:15px}
    .ac2-v3-turnhead{margin:12px 0 2px} .ac2-v3-turnhead:first-child{margin-top:0}
    .ac2-v3-pickbar{position:sticky;bottom:12px;z-index:11;display:flex;flex-direction:column;gap:8px;padding:10px 14px;border:1px solid var(--line);border-radius:16px;background:var(--paper);box-shadow:0 10px 30px var(--shadow)}
    .ac2-v3-pickline{display:flex;flex-wrap:wrap;align-items:center;gap:8px;min-width:0;font-size:14px} .ac2-v3-pickslot:empty{display:none}
    .ac2-v3-people{display:flex;flex-direction:column;gap:14px;min-width:0}
    .ac2-v3-ppanes{display:grid;grid-template-columns:260px minmax(0,1fr);gap:18px;align-items:start;min-width:0}
    .ac2-v3-plist{display:flex;flex-direction:column;gap:2px;min-width:0} .ac2-v3-plist input[type=search]{flex:none;width:100%;height:38px;margin-bottom:6px;border-radius:999px;border-color:var(--line)}
    button.ac2-v3-pitem{display:flex;align-items:center;gap:10px;width:100%;min-height:48px;padding:5px 10px 5px 6px;border:0;border-radius:12px;background:transparent;color:var(--ink);font:inherit;font-size:14px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-pitem:hover{background:var(--soft-2)} button.ac2-v3-pitem[aria-current=true]{background:var(--paper);box-shadow:0 1px 4px var(--shadow)}
    .ac2-v3-pitem>span:last-child{flex:1 1 auto;min-width:0;display:flex;flex-direction:column} .ac2-v3-pitem b{font-weight:650;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-pitem small{font-size:12px;color:var(--ink-3)}
    .ac2-v3-prof{display:flex;flex-direction:column;gap:18px;min-width:0;background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:22px}
    .ac2-v3-profhead{display:flex;flex-wrap:wrap;align-items:center;gap:12px 14px;min-width:0} .ac2-v3-profhead>.ac2-main{flex:1 1 180px} .ac2-v3-profhead h2{margin:0;font-size:22px;line-height:1.3;font-weight:750;overflow-wrap:anywhere}
    button.ac2-v3-pback{display:none}
    /* the graph: a quiet canvas, a 보기 설정 button on its top left and the zoom on its top right */
    .ac2-v3-graph .ac2-rel{grid-template-columns:minmax(0,1fr) minmax(0,380px);gap:16px} .ac2-v3-graph .ac2-relmap,.ac2-v3-graph .ac2-relpanel{border-radius:20px}
    .ac2-v3-graph .ac2-relsvg{background:var(--soft)}
    .ac2-v3-graph .ac2-relsvg .rel-shape{fill:var(--paper);stroke:var(--teal-line);stroke-width:1.5} .ac2-v3-graph .ac2-relsvg .rel-place{fill:var(--blubg);stroke:var(--blu)} .ac2-v3-graph .ac2-relsvg .rel-other{fill:var(--warn-soft);stroke:var(--warn)}
    .ac2-v3-graph .ac2-relsvg [aria-pressed=true] .rel-shape,.ac2-v3-graph .ac2-relsvg [data-graph]:focus-visible .rel-shape{stroke:var(--teal);stroke-width:3}
    .ac2-v3-graph .ac2-relsvg .rel-wire{stroke:var(--dot)} .ac2-v3-graph .ac2-relsvg .rel-bound{stroke:var(--berry)}
    .ac2-v3-graph .ac2-relsvg .rel-badge{fill:var(--paper);stroke:var(--teal-line)} .ac2-v3-graph .ac2-relsvg .rel-badge-sec{fill:var(--berry-soft);stroke:var(--secbd)} .ac2-v3-graph .ac2-relsvg .rel-tag-sec text.rel-count{fill:var(--berry)}
    .ac2-relsvg .rel-lock{fill:none;stroke:var(--berry);stroke-width:1.3;stroke-linecap:round;stroke-linejoin:round}
    button.ac2-v3-gopt{position:absolute;left:12px;top:12px;z-index:2;display:inline-flex;align-items:center;gap:6px;min-height:38px;padding:0 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);color:var(--ink-2);font:inherit;font-size:13px;font-weight:650;cursor:pointer;box-shadow:0 2px 8px var(--shadow)}
    button.ac2-v3-gopt:hover{color:var(--ink);border-color:var(--teal-line)} .ac2-v3-gopt .ac2-ic{width:16px;height:16px} .ac2-v3-gopt b{min-width:20px;padding:1px 6px;border-radius:999px;background:var(--teal-soft);color:var(--teal);font-size:11.5px;text-align:center} .ac2-v3-gopt b:empty{display:none}
    .ac2-ctl.ac2-v3-gzoom{top:12px;bottom:auto;right:12px;flex-wrap:nowrap;border-radius:999px;border-color:var(--line);background:var(--paper);box-shadow:0 2px 8px var(--shadow)} .ac2-v3-gzoom button.ac2-btn{border:0;border-radius:999px;background:transparent}
    .ac2-v3-gopts{display:flex;flex-direction:column;gap:10px;min-width:0} .ac2-v3-gopts .ac2-relpick{flex-wrap:wrap} .ac2-v3-gopts .ac2-relpick select{flex:1 1 auto;max-width:100%}
    .ac2-v3-gopts .ac2-rel-toggles{flex-direction:column;align-items:stretch;gap:2px} .ac2-v3-gopts .ac2-rel-chip,.ac2-v3-gopts .ac2-rel-chip:has([aria-checked=true]){border:0;border-radius:10px;background:transparent;padding:4px 2px}
    .ac2-v3-gopts .ac2-rel-chip>.ac2-top{width:100%;justify-content:space-between} .ac2-v3-gopts .ac2-rel-chip .ac2-main{flex:1 1 auto}
    .ac2-v3-gside{display:flex;flex-direction:column;gap:12px;min-width:0} .ac2-v3-graph .ac2-stats{grid-template-columns:repeat(auto-fit,minmax(84px,1fr));gap:6px}
    .ac2-v3-graph .ac2-stat{padding:8px 10px;border-radius:12px;border-color:transparent;font-size:12px} .ac2-v3-graph .ac2-stat>b{font-size:17px}
    /* 이름 정리 in two columns; 몸 상태 keeps its parts and takes the v3 shapes */
    .ac2-v3-names>.ac2-list{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));border-radius:20px} .ac2-v3-names>.ac2-list>.ac2-item{border-bottom:1px solid var(--line2);box-shadow:1px 0 0 var(--line2)}
    .ac2-v3-namebar{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px 12px;min-width:0}
    .ac2-v3-names .ac2-box{border-radius:20px} .ac2-v3-names .ac2-v3-alert{align-self:stretch}
    .ac2-v3-bodyx .ac2-box,.ac2-v3-bodyx .ac2-list{border-radius:20px;border-color:var(--line)} .ac2-v3-bodyx .ac2-list>.ac2-item{padding:18px;gap:14px}
    .ac2-v3-bodyx button.ac2-person-chip{min-height:40px;padding:0 8px 0 14px;border-radius:999px;border-color:var(--line)} .ac2-v3-bodyx button.ac2-person-chip[aria-pressed=true]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal)} .ac2-v3-bodyx .ac2-person-chip>small{border-radius:999px}
    .ac2-v3-bodyx .ac2-range,.ac2-v3-bodyx .ac2-body-fact{border-radius:14px;border-color:transparent;background:var(--soft)} .ac2-v3-bodyx .ac2-lvl-btn{border-radius:999px} .ac2-v3-bodyx .ac2-lvl-btn[aria-pressed=true]{background:var(--teal-soft);border-color:var(--teal-line);color:var(--teal)}
    .ac2-v3-bodyx .ac2-person-tools button.ac2-btn{border-radius:999px} .ac2-v3-bodyx .ac2-seg{border-radius:12px} .ac2-v3-bodyx .ac2-seg button{border-radius:9px} .ac2-v3-bodyx .ac2-lock{border-radius:14px;border-color:transparent;background:var(--warn-soft)}
    .ac2-v3-bodyx .ac2-pbar{border-radius:999px} .ac2-v3-bodyx .ac2-pbar>i:first-child{border-radius:999px 0 0 999px} .ac2-v3-bodyx .ac2-pbar>i.p-ahead{border-radius:0 999px 999px 0} .ac2-v3-bodyx .ac2-pbar>i.p-ahead:first-child{border-radius:999px}
    .ac2-wheelbox{justify-content:center} .ac2-wheelbox .ac2-wheel-note{display:none} .ac2-wheelbox .ac2-wheel-legend{width:100%;margin-top:10px}
    .ac2-box.ac2-next,.ac2-box.ac2-body-summary{background:var(--paper);border:1px solid var(--line);border-radius:16px;gap:16px;color:var(--ink)}
    .ac2-next-top{display:flex;flex-wrap:wrap;justify-content:space-between;align-items:flex-start;gap:8px} .ac2-next-num{font-size:34px;line-height:1.25;font-weight:750;color:var(--ink);font-variant-numeric:tabular-nums}
    .ac2-next-part{display:flex;flex-direction:column;gap:8px;border-top:1px solid var(--line2);padding-top:16px} .ac2-next-h{font-size:14px;font-weight:650;color:var(--ink)} .ac2-next .ac2-tag,.ac2-body-summary .ac2-tag{font-size:12.5px;padding:4px 10px}
    .ac2-next-src{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px;font-size:14px} .ac2-next-line{display:flex;flex-wrap:wrap;align-items:baseline;justify-content:space-between;gap:4px 12px;font-size:15px} .ac2-next>details,.ac2-body-summary>details{margin-top:auto}
    .ac2-v3-bodyx .ac2-wheel-legend i{border-radius:50%} .ac2-v3-bodyx .ac2-wheel-legend i.ac2-wheel-ov-ic{border-radius:1.5px}
    @media (min-width:1080px){
      .ac2-v3-mempanes{display:grid;grid-template-columns:232px minmax(0,1fr);gap:18px;align-items:start} .ac2-v3-memtop{display:none}
      .ac2-v3-memside{display:flex;flex-direction:column;gap:2px;position:sticky;top:76px;max-height:calc(100vh - 96px);overflow-y:auto;min-width:0;padding:2px}
    }
    @media (max-width:990px){.ac2-v3-graph .ac2-rel{grid-template-columns:1fr}}
    @media (max-width:719px){
      .ac2-v3-memmain,.ac2-v3-prof{padding:14px;border-radius:16px} .ac2-v3-seg{display:flex;align-self:stretch} .ac2-v3-seg button,.ac2-v3-seg.ac2-v3-seg-s button{flex:1 1 auto;min-width:0;max-width:100%;padding:0 4px;font-size:13px;overflow:hidden;text-overflow:ellipsis}
      .ac2-v3-ppanes{grid-template-columns:1fr} .ac2-v3-ppanes[data-view=list] .ac2-v3-prof{display:none} .ac2-v3-ppanes[data-view=profile] .ac2-v3-plist{display:none} button.ac2-v3-pback{display:inline-flex;align-self:flex-start}
      .ac2-v3-pickbar{bottom:calc(72px + env(safe-area-inset-bottom,0px))} .ac2-v3-memopen{padding-right:4px} .ac2-v3-kvs .ac2-kv>.ac2-help{flex-basis:100%}
      .ac2-v3-names>.ac2-list{grid-template-columns:1fr} .ac2-v3-bodyx .ac2-list>.ac2-item{padding:14px}
      button.ac2-v3-gopt{left:8px;top:8px} .ac2-ctl.ac2-v3-gzoom{right:8px;top:8px}
    }
    @media (max-width:990px){.ac2-rel{grid-template-columns:1fr} .ac2-kpis{grid-template-columns:repeat(2,minmax(0,1fr))} .ac2-split{grid-template-columns:1fr} .ac2-flow>.ac2-ic{width:11px} .ac2-v3-fixes{grid-template-columns:repeat(2,minmax(0,1fr))} .ac2-v3-cols{gap:20px}}
    @media (max-width:719px){
      .ac2-v3-rail{display:none} .ac2-top-bar{gap:4px;padding:8px} .ac2-top-bar .ac2-v3-search{display:none} .ac2-v3-only-m{display:inline-flex!important} .ac2-top-bar[data-back=true] .ac2-v3-theme-m{display:none!important}
      button.ac2-v3-icon{width:36px;height:36px;border-radius:10px} button.ac2-v3-chat{min-height:40px;padding:2px 6px 2px 10px;flex:1 1 auto;max-width:none} .ac2-v3-chat b{font-size:13.5px}
      button.ac2-v3-status{width:36px;min-height:36px;padding:0;justify-content:center} .ac2-v3-status>span{display:none} .ac2-v3-status .ac2-sdot{width:10px;height:10px}
      button.ac2-v3-back{min-height:36px;padding:0 6px 0 0;font-size:13.5px}
      .ac2-v3-subnav{padding:6px 8px;gap:2px} button.ac2-v3-subtab{flex:1 1 0;padding:0 4px;font-size:13px} .ac2-v3-long{display:none} .ac2-v3-short{display:inline}
      .ac2-bottom{display:flex;position:fixed;left:0;right:0;bottom:0;z-index:15;background:var(--paper);border-top:1px solid var(--line);padding:6px 6px max(6px,env(safe-area-inset-bottom,0px));gap:2px}
      .ac2-bottom button.ac2-v3-navbtn{flex:1 1 0;min-width:0;min-height:48px;padding:2px;gap:3px;font-size:11.5px;border-radius:12px;white-space:nowrap;overflow:hidden} .ac2-bottom button.ac2-v3-navbtn .ac2-ic{width:20px;height:20px}
      .ac2-bottom button.ac2-v3-navbtn[aria-pressed=true]{background:var(--teal-soft);box-shadow:none}
      .ac2-pop{left:0!important;right:0;top:auto!important;bottom:0;width:auto;max-height:78vh;border-radius:18px 18px 0 0;border-width:1px 0 0;padding:14px 14px calc(14px + env(safe-area-inset-bottom,0px))} .ac2-sheet-bg{background:rgba(10,12,15,.48)}
      .ac2-v3-toast{bottom:calc(72px + env(safe-area-inset-bottom,0px));width:max-content}
      .ac2-v3-headline{font-size:22px} .ac2-v3-paper{padding:14px;border-radius:16px;gap:16px} .ac2-v3-cols{grid-template-columns:1fr} .ac2-v3-fixes{gap:8px} button.ac2-v3-fix{padding:10px 12px;font-size:13.5px} .ac2-v3-onb{padding:14px;border-radius:16px}
      .ac2-v3-rowopen,.ac2-v3-rowslot{padding-left:4px} .ac2-v3-pagehead h1{font-size:20px} .ac2-leave-slot{padding:8px}
    }
    @media (max-width:760px){
      .ac2-body{padding:12px;padding-bottom:84px}
      .ac2-flow{display:grid;gap:6px} .ac2-flow>.ac2-ic{display:none} button.ac2-step{display:grid;grid-template-columns:1fr auto;align-items:center;padding:8px 12px;gap:6px} .ac2-step .ac2-meter{grid-column:1/-1} .ac2-step b{font-size:15px}
      .ac2-kpis{gap:8px} .ac2-kpi,.ac2-card2,.ac2-box,.ac2-chatgrid>.ac2-item{padding:14px} .ac2-big{font-size:20px} .ac2-chart{width:32px;height:32px}
      .ac2-caps{grid-template-columns:repeat(2,minmax(0,1fr));gap:8px} .ac2-cap{padding:12px} .ac2-cap .ac2-big{font-size:18px;flex-wrap:wrap;white-space:normal}
      button.ac2-sbtn{min-height:40px} .ac2-seg button{min-height:36px} button.ac2-sbtn.ac2-awbtn{min-height:36px;min-width:36px}
      .ac2-relsvg{height:360px} .ac2-net{flex-direction:column} .ac2-node{width:100%;min-height:90px} .ac2-link{display:flex;align-items:center;gap:4px;width:auto} .ac2-link svg{width:30px;transform:rotate(90deg)}
      .ac2-block{padding:0;height:44px;font-size:11px;display:flex;align-items:center;justify-content:center} .ac2-prompt,.ac2-braces{gap:3px}
      .ac2-sub{margin:-12px -12px 0;padding:0 12px;overflow-x:auto;flex-wrap:nowrap} button.ac2-subtab{flex:none}
      .ac2-grid{grid-template-columns:minmax(0,1fr)}
      .ac2-chatgrid{grid-template-columns:1fr} .ac2-spark{display:none} .ac2-chat-stats b{font-size:16px}
      .ac2-person-tools button.ac2-btn{flex:1 1 100%;justify-content:center} .ac2-person-chip>span{max-width:9em}
      .ac2-modal-bg{align-items:flex-end;padding:0} .ac2-modal{max-width:none;border-radius:var(--r) var(--r) 0 0;padding:14px 14px calc(14px + env(safe-area-inset-bottom,0px))}
      .ac2-relbar{gap:8px} .ac2-relpick{flex:1 1 100%} .ac2-relpick select{flex:1;max-width:100%} .ac2-rel-ctl{right:8px;bottom:8px}
    }
    /* UI v3 slice 3: 설정 in two panes with its blocks and ceilings, 타임라인, 채팅 관리 */
    .ac2-v3-sb1,.ac2-box.ac2-v3-sb1,.ac2-card2.ac2-v3-sb1{display:flex;flex-direction:column;gap:12px;min-width:0;max-width:100%;background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:20px}
    h2.ac2-v3-sbh{margin:0;display:flex;flex-wrap:wrap;align-items:baseline;gap:4px 10px;font-size:16px;line-height:1.4;font-weight:750;color:var(--ink)} .ac2-v3-sbh small{font-size:12px;font-weight:500;color:var(--ink-3)}
    .ac2-v3-sbpart{display:flex;flex-direction:column;gap:10px;min-width:0;padding-top:14px;border-top:1px solid var(--line2)} .ac2-v3-sbh+.ac2-v3-sbpart{padding-top:0;border-top:0}
    .ac2-v3-set{display:grid;grid-template-columns:236px minmax(0,1fr);gap:20px;align-items:start;min-width:0;max-width:100%}
    @media (min-width:900px) and (max-width:1079px){.ac2-v3-set{grid-template-columns:220px minmax(0,1fr)}}
    .ac2-v3-setside{position:sticky;top:76px;max-height:calc(100vh - 96px);overflow-y:auto;min-width:0;max-width:100%;padding:2px}
    .ac2-v3-setmenu{display:flex;flex-direction:column;gap:2px;min-width:0}
    button.ac2-v3-setitem{display:flex;align-items:center;gap:10px;width:100%;min-height:46px;padding:5px 10px;border:0;border-radius:12px;background:transparent;color:var(--ink);font:inherit;font-size:14px;text-align:left;cursor:pointer;min-width:0}
    button.ac2-v3-setitem:hover{background:var(--soft-2)} button.ac2-v3-setitem[aria-current=page]{background:var(--paper);box-shadow:0 1px 4px var(--shadow)} .ac2-v3-setitem[aria-current=page] b,.ac2-v3-setitem[aria-current=page]>.ac2-ic:first-child{color:var(--teal)}
    .ac2-v3-setitem>.ac2-ic{flex:none;width:19px;height:19px;color:var(--ink-3)} .ac2-v3-setitem>.ac2-ic:last-child{width:15px;height:15px;color:var(--dot)}
    .ac2-v3-setitem>span{flex:1 1 auto;min-width:0;display:flex;flex-direction:column} .ac2-v3-setitem b{font-weight:650} .ac2-v3-setitem small{font-size:12px;line-height:1.45;color:var(--ink-3);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-v3-setsep{flex:none;height:1px;margin:6px 10px;background:var(--line)} .ac2-v3-setgrp{padding:2px 10px;font-size:11.5px;line-height:1.5;font-weight:650;color:var(--ink-3)}
    .ac2-v3-setmain{display:flex;flex-direction:column;gap:16px;min-width:0;max-width:100%}
    /* under 900px: the part shown, as a button that opens the menu in a sheet */
    .ac2-v3-setpick{display:none} .ac2-v3-setpick>span{display:flex;align-items:center;gap:10px;min-width:0} .ac2-v3-setpick>span>span{min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
    .ac2-v3-setpick .ac2-ic{width:19px;height:19px;color:var(--teal)} .ac2-v3-setpick>.ac2-ic{width:16px;height:16px;color:var(--ink-3)} .ac2-v3-setpick-dot{flex:none;width:8px;height:8px;border-radius:50%;background:var(--warn)}
    .ac2-pop-sheet{top:76px!important} .ac2-pop-sheet button.ac2-v3-setitem{flex:none;min-height:48px}
    .ac2-pop-sheet button.ac2-v3-setitem[aria-current=page]{background:var(--teal-soft);box-shadow:none} .ac2-pop-sheet .ac2-v3-setitem[aria-current=page]>.ac2-ic:last-child{width:18px;height:18px;color:var(--teal)}
    .ac2-v3-setjumps{background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:6px}
    .ac2-v3-setrow{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px 14px;min-width:0;max-width:100%}
    .ac2-v3-set .ac2-box,.ac2-v3-set .ac2-card2{border-radius:20px;border-color:var(--line);background:var(--paper)}
    .ac2-v3-ceils{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:16px 22px;min-width:0}
    .ac2-v3-ceil{display:flex;align-items:center;gap:12px;min-width:0;max-width:100%} .ac2-v3-ceil>input[type=number]{flex:none;width:108px;min-width:0;max-width:100%}
    .ac2-v3-track{position:relative;flex:1 1 auto;min-width:0;max-width:100%;display:flex;align-items:center;height:32px} .ac2-v3-track>input[type=range]{width:100%;min-width:0;max-width:100%;margin:0;padding:0;border:0;background:transparent;accent-color:var(--teal)}
    .ac2-v3-tick{position:absolute;top:4px;bottom:4px;width:2px;margin-left:-1px;border-radius:1px;background:var(--warn);pointer-events:none} .ac2-v3-tick[hidden]{display:none}
    .ac2-panel.ac2-v3-capnote{border:0;border-radius:14px;background:var(--teal-soft);color:var(--teal);font-size:13.5px;line-height:1.55}
    .ac2-v3-example{display:flex;flex-direction:column;gap:6px;min-width:0;padding:12px 14px;border-radius:14px;background:var(--soft);font-size:13px;line-height:1.6;color:var(--ink-2)}
    .ac2-v3-hudprev{display:flex;flex-direction:column;align-items:flex-start;gap:8px;min-width:0;padding:14px;border-radius:14px;background:var(--soft)}
    .ac2-v3-hudpill{display:inline-flex;align-items:center;gap:8px;min-height:30px;max-width:100%;padding:0 12px;border-radius:999px;background:var(--inv);color:var(--oninv);font-size:12.5px;font-weight:650}
    .ac2-v3-hudcard{display:flex;flex-direction:column;gap:4px;width:min(100%,280px);padding:12px 14px;border:1px solid var(--line);border-radius:14px;background:var(--paper);font-size:12.5px;line-height:1.5;color:var(--ink-2);box-shadow:0 6px 18px var(--shadow)} .ac2-v3-hudcard b{font-size:13px;color:var(--ink)}
    .ac2-v3-prompt>summary{font-weight:650}
    /* 타임라인: the rail from left to right, the turns as rows under it */
    .ac2-v3-pagehead h1>small{margin-left:8px;font-size:13px;font-weight:500;color:var(--ink-3)}
    .ac2-v3-ltools{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0} .ac2-v3-ltools select{width:auto;max-width:100%;min-height:36px}
    .ac2-v3-lmap{overflow-x:auto;overflow-y:hidden;min-width:0;padding:6px 0;background:var(--paper);border:1px solid var(--line);border-radius:20px;-webkit-overflow-scrolling:touch}
    .ac2-v3-lsvg{display:block;font-family:inherit}
    .ac2-v3-lsvg .lm-rail{stroke:var(--teal-line);stroke-width:3;stroke-linecap:round} .ac2-v3-lsvg .lm-rail.lm-in{stroke:var(--line)} .ac2-v3-lsvg .lm-pastline{stroke-dasharray:4 5}
    .ac2-v3-lsvg .lm-bline{fill:none;stroke:var(--dot);stroke-width:1.5;stroke-dasharray:3 4}
    .ac2-v3-lsvg .lm-node,.ac2-v3-lsvg .lm-fold,.ac2-v3-lsvg .lm-branch{cursor:pointer;outline:none}
    .ac2-v3-lsvg .lm-hit{fill:transparent}
    .ac2-v3-lsvg .lm-dot{fill:var(--paper);stroke:var(--teal);stroke-width:2.5} .ac2-v3-lsvg .lm-in .lm-dot{stroke:var(--dot)} .ac2-v3-lsvg .lm-off .lm-dot{stroke:var(--warn);stroke-dasharray:2 2}
    .ac2-v3-lsvg .lm-node:hover .lm-dot{stroke-width:4} .ac2-v3-lsvg .lm-node:focus-visible .lm-hit{stroke:var(--teal);stroke-width:2}
    .ac2-v3-lsvg .lm-pill,.ac2-v3-lsvg .lm-num{display:none} .ac2-v3-lsvg .lm-num{font-size:12px;font-weight:700} .ac2-v3-lsvg .lm-lab{fill:var(--ink-3);font-size:11px} .ac2-v3-lsvg .lm-ver{fill:var(--warn);stroke:var(--paper);stroke-width:1.5}
    .ac2-v3-lsvg .lm-node[data-now=true] .lm-pill,.ac2-v3-lsvg .lm-node[data-now=true] .lm-num,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-pill,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-num{display:inline}
    .ac2-v3-lsvg .lm-node[data-now=true] .lm-dot,.ac2-v3-lsvg .lm-node[data-now=true] .lm-lab,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-dot,.ac2-v3-lsvg .lm-node[data-sel=true] .lm-lab{display:none}
    .ac2-v3-lsvg .lm-node[data-now=true] .lm-pill{fill:var(--teal-soft);stroke:var(--teal);stroke-width:1.5} .ac2-v3-lsvg .lm-node[data-now=true] .lm-num{fill:var(--teal)}
    .ac2-v3-lsvg .lm-node[data-sel=true] .lm-pill{fill:var(--teal);stroke:var(--teal)} .ac2-v3-lsvg .lm-node[data-sel=true] .lm-num{fill:var(--onacc)}
    .ac2-v3-lsvg .lm-fold rect,.ac2-v3-lsvg .lm-branch rect,.ac2-v3-lsvg .lm-past rect{fill:var(--soft);stroke:var(--line)} .ac2-v3-lsvg .lm-fold text,.ac2-v3-lsvg .lm-branch text,.ac2-v3-lsvg .lm-past text{fill:var(--ink-2);font-size:11.5px}
    .ac2-v3-lsvg .lm-fold:hover rect,.ac2-v3-lsvg .lm-branch:hover rect{fill:var(--teal-soft);stroke:var(--teal-line)} .ac2-v3-lsvg .lm-fold:focus-visible rect,.ac2-v3-lsvg .lm-branch:focus-visible rect{stroke:var(--teal);stroke-width:2}
    .ac2-v3-lsvg .lm-parent rect{fill:var(--blubg);stroke:var(--blu)} .ac2-v3-lsvg .lm-past rect{stroke-dasharray:3 3}
    .ac2-v3-turns{background:var(--paper);border:1px solid var(--line);border-radius:20px;padding:6px 14px}
    .ac2-v3-trow[data-open=true]{background:var(--soft);border-radius:14px;border-bottom-color:transparent} .ac2-v3-trow[data-open=true] button.ac2-v3-rowhead:hover{background:transparent}
    .ac2-v3-topen{min-width:0;padding:4px 10px 14px} .ac2-v3-topen:empty{display:none}
    .ac2-v3-tcard{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:18px;min-width:0} .ac2-v3-tcard>.ac2-v3-col{display:flex;flex-direction:column;gap:10px;min-width:0}
    .ac2-v3-said{display:flex;flex-direction:column;gap:4px;min-width:0} .ac2-v3-said .ac2-pre{max-height:320px;overflow:auto}
    button.ac2-v3-foldrow{display:block;width:100%;min-height:40px;margin:4px 0;border:1px dashed var(--line);border-radius:12px;background:transparent;color:var(--ink-3);font:inherit;font-size:13px;cursor:pointer} button.ac2-v3-foldrow:hover{border-color:var(--teal-line);color:var(--teal)}
    /* 채팅 관리: the chats on the left, the chosen chat's card on the right */
    .ac2-v3-cdot{flex:none;width:9px;height:9px;margin:0 6px;border-radius:50%;background:var(--dot)} .ac2-v3-cdot[data-on=true]{background:var(--teal)}
    .ac2-v3-chatcard{display:flex;flex-direction:column;gap:14px;min-width:0} .ac2-v3-chatcard:empty{display:none}
    .ac2-v3-chatprof .ac2-v3-sb1,.ac2-v3-chatprof .ac2-box.ac2-v3-sb1{background:var(--soft);border-color:transparent;border-radius:16px;padding:16px}
    .ac2-v3-chain{display:flex;flex-wrap:wrap;align-items:center;gap:6px;min-width:0} .ac2-v3-chain i{font-style:normal;color:var(--ink-3)}
    .ac2-v3-chainpill{max-width:100%;padding:4px 12px;border:1px solid var(--line);border-radius:999px;background:var(--paper);font-size:12.5px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap} .ac2-v3-chainpill[data-now=true]{border-color:var(--teal-line);background:var(--teal-soft);color:var(--teal);font-weight:700}
    .ac2-v3-dangerrow{display:flex;flex-wrap:wrap;align-items:center;justify-content:space-between;gap:8px 14px;min-width:0;padding-top:14px;border-top:1px solid var(--line2)}
    @media (max-width:899px){
      .ac2-v3-cpanes{grid-template-columns:1fr} .ac2-v3-cpanes[data-view=list] .ac2-v3-prof{display:none} .ac2-v3-cpanes[data-view=profile] .ac2-v3-plist{display:none} .ac2-v3-cpanes button.ac2-v3-pback{display:inline-flex;align-self:flex-start}
      .ac2-v3-set{display:flex;flex-direction:column;align-items:stretch;gap:14px} .ac2-v3-setside{display:none}
      .ac2-v3-setpick{display:flex;align-items:center;justify-content:space-between;gap:10px;width:100%;min-height:44px;padding:8px 13px;border:1px solid var(--teal-line);border-radius:14px;background:var(--paper);color:var(--ink);font:inherit;font-size:14.5px;font-weight:700;text-align:left;cursor:pointer;min-width:0}
      /* the button above names the part: its heading stays for a screen reader only */
      .ac2-v3-set .ac2-v3-pagehead{position:absolute;width:1px;height:1px;margin:-1px;padding:0;overflow:hidden;clip-path:inset(50%);white-space:nowrap;border:0}
      .ac2-pop-sheet{left:0!important;right:0;top:auto!important;bottom:0;width:auto;max-height:78vh;border-radius:18px 18px 0 0;border-width:1px 0 0;padding:14px 14px calc(14px + env(safe-area-inset-bottom,0px))} .ac2-sheet-dim{background:rgba(10,12,15,.48)}
      .ac2-v3-ceils,.ac2-v3-tcard{grid-template-columns:1fr}
    }
    @media (max-width:719px){
      .ac2-v3-sb1,.ac2-box.ac2-v3-sb1,.ac2-card2.ac2-v3-sb1{padding:14px;border-radius:16px} .ac2-v3-ceil{flex-wrap:wrap;width:100%} .ac2-v3-ceil>input[type=number]{width:100%} .ac2-v3-track{flex-basis:100%;width:100%}
      .ac2-v3-turns{padding:4px 8px;border-radius:16px} .ac2-v3-lmap{border-radius:16px}
      /* 설정's sheet and its dim end above the bottom bar, whose buttons stay in reach (--ac2-bot: the bar's height as measured) */
      .ac2-pop-sheet,.ac2-sheet-dim{bottom:var(--ac2-bot,calc(55px + max(6px,env(safe-area-inset-bottom,0px))))}
      /* dvh only where it is known: beside a var() an unknown unit drops the whole max-height, not just this line */
      .ac2-pop-sheet{max-height:calc(100vh - 64px - var(--ac2-bot,calc(55px + max(6px,env(safe-area-inset-bottom,0px)))));padding-bottom:14px}
      @supports (height:100dvh){.ac2-pop-sheet{max-height:calc(100dvh - 64px - var(--ac2-bot,calc(55px + max(6px,env(safe-area-inset-bottom,0px)))))}}
    }
    @media (prefers-reduced-motion:reduce){*{transition:none!important}}`;
  let settingsTab = "status";
  // UI v2.2 icons (24 x 24 strokes), drawn with svgEl only
  const ICON_PATHS = {
    layers: "M12 3 2 8l10 5 10-5z M2 12l10 5 10-5 M2 16l10 5 10-5",
    dashboard: "M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z",
    turn: "M3 11 21 3l-8 18-2-8z M11 13 21 3",
    memories: "M3 4h18v4H3z M5 8v12h14V8 M10 12h4",
    people: "M14 8a4 4 0 1 1-8 0 4 4 0 1 1 8 0 M3 20v-1c0-6 14-6 14 0v1 M17 5a4 4 0 0 1 0 7 M19 15q3 1 3 5",
    worldline: "M5 17V7 M5 17c0-7 14-1 14-10 M7 5a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M7 19a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M21 5a2 2 0 1 1-4 0 2 2 0 1 1 4 0",
    chats: "M21 15a3 3 0 0 1-3 3H9l-6 3V6a3 3 0 0 1 3-3h12a3 3 0 0 1 3 3z M7 9h10 M7 13h6",
    delivery: "M4 6h6m4 0h6M4 12h11m4 0h1M4 18h2m4 0h10 M14 6a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M19 12a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M10 18a2 2 0 1 1-4 0 2 2 0 1 1 4 0",
    models: "M6 6h12v12H6z M10 10h4v4h-4z M9 3v3m6-3v3m-6 12v3m6-3v3 M3 9h3m12 0h3M3 15h3m12 0h3",
    system: "M10 2h4l.7 2.4 2 .9 2.3-1 2 3.5-1.8 1.8v4.7l1.8 1.9-2 3.5-2.3-1-2 .9L14 22h-4l-.7-2.4-2-.9-2.3 1-2-3.5 1.8-1.9V9.6L3 7.8l2-3.5 2.3 1 2-.9z M15.5 12a3.5 3.5 0 1 1-7 0 3.5 3.5 0 1 1 7 0",
    sun: "M17 12a5 5 0 1 1-10 0 5 5 0 1 1 10 0 M12 2v2m0 16v2M2 12h2m16 0h2M5 5l1 1m12 12 1 1M5 19l1-1M18 6l1-1",
    moon: "M21 14A9 9 0 0 1 10 3a9 9 0 1 0 11 11Z",
    desktop: "M3 4h18v13H3z M12 17v4m-4 0h8",
    mobile: "M6 2h12v20H6z M11 18h2",
    refresh: "M20 10a8 8 0 1 0-1 7 M20 4v6h-6",
    arrow: "M4 12h16m-6-6 6 6-6 6", next: "m9 6 6 6-6 6", up: "m6 15 6-6 6 6", down: "m6 9 6 6 6-6",
    eye: "M2 12Q12 -4 22 12 12 28 2 12 M15 12a3 3 0 1 1-6 0 3 3 0 1 1 6 0",
    embed: "m12 2 9 5v10l-9 5-9-5V7z M3 7l9 5 9-5 M12 12v10",
    filter: "M3 4h18l-7 8v7l-4 2v-9z",
    check: "m5 12 5 5L20 7", plus: "M5 12h14M12 5v14", minus: "M5 12h14",
    lock: "M5 10h14v11H5z M8 10V7a4 4 0 0 1 8 0v3 M12 14v3",
    save: "M4 3h13l4 4v14H3V3z M8 3v6h8V3 M8 21v-7h8v7",
    copy: "M9 9h12v12H9z M6 15H3V3h12v3",
    file: "M5 3h10l4 4v14H5z M14 3v5h5M9 12h6m-6 4h4",
    db: "M4 6a8 3 0 1 0 16 0 8 3 0 1 0-16 0v12a8 3 0 1 0 16 0V6 M4 12a8 3 0 1 0 16 0",
    pulse: "M2 12h5l3-8 4 16 3-8h5",
    search: "M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0 M15 15l6 6",
    spark: "M12 3l1.9 5.1L19 10l-5.1 1.9L12 17l-1.9-5.1L5 10l5.1-1.9z M19 16l.8 2.2L22 19l-2.2.8L19 22l-.8-2.2L16 19l2.2-.8z",
    clock: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M12 7v5l3 2",
    link: "M10 7l2-2a5 5 0 0 1 7 7l-2 2 M14 17l-2 2a5 5 0 0 1-7-7l2-2 M8 16l8-8",
    // UI v3
    home: "M4 11 12 4l8 7 M6 10v10h12V10 M10 20v-6h4v6",
    timeline: "M12 3v18 M12 7h7 M12 12H5 M12 17h6 M14 7a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M14 12a2 2 0 1 1-4 0 2 2 0 1 1 4 0 M14 17a2 2 0 1 1-4 0 2 2 0 1 1 4 0",
    bookmark: "M7 3h10v18l-5-4-5 4z",
    close: "M6 6l12 12M18 6 6 18", back: "m15 6-6 6 6 6",
    pin: "M9 3h6l-1 6 3 3v2H7v-2l3-3z M12 14v7", mute: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M6 6l12 12",
    edit: "M4 20h4L19 9l-4-4L4 16z M13 7l4 4", trash: "M4 7h16 M9 7V4h6v3 M6 7l1 13h10l1-13 M10 11v6m4-6v6",
    heart: "M12 20s-7-4.5-7-10a4 4 0 0 1 7-2.5A4 4 0 0 1 19 10c0 5.5-7 10-7 10z",
    alert: "M12 4 2.5 20h19z M12 10v5 M12 17.5v.5", lost: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.7.4-1 .9-1 1.7 M12 17v.5",
    done: "M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M8 12l3 3 5-6",
  };
  function iconSvg(key, cls) {
    return svgEl("svg", { viewBox: "0 0 24 24", class: "ac2-ic" + (cls ? " " + cls : ""), "aria-hidden": "true", stroke: "currentColor", "stroke-width": "1.65", "stroke-linecap": "round", "stroke-linejoin": "round", fill: "none" },
      svgEl("path", { d: ICON_PATHS[key] || "" }));
  }
  // a 44 x 44 donut: ringSet moves its arc in place (no new nodes on a poll)
  const RING_TONE = { ok: "var(--ok)", warn: "var(--warn)", bad: "var(--bad)", acc: "var(--acc)", mute: "var(--mute)" };
  function ringSvg(percent, tone) {
    const arc = svgEl("circle", { cx: "22", cy: "22", r: "18", pathLength: "100", transform: "rotate(-90 22 22)", "stroke-linecap": "round" });
    const dot = svgEl("circle", { cx: "22", cy: "22", r: "2.5" });
    const s = svgEl("svg", { viewBox: "0 0 44 44", class: "ac2-chart", role: "img" },
      svgEl("g", { fill: "none", "stroke-width": "4" }, svgEl("circle", { cx: "22", cy: "22", r: "18", stroke: "var(--hover)" }), arc), dot);
    s.ringArc = arc; s.ringDot = dot;
    ringSet(s, percent, tone);
    return s;
  }
  function ringSet(s, percent, tone) {
    const p = Math.max(0, Math.min(100, Math.round(Number(percent) || 0)));
    const c = RING_TONE[tone] || RING_TONE.acc;
    s.ringArc.setAttribute("stroke", c);
    s.ringArc.setAttribute("stroke-dasharray", p + " 100");
    s.ringDot.setAttribute("fill", c);
    s.setAttribute("aria-label", p + "%");
  }
  // a 72 x 44 bar chart of up to 12 values (0 to 100); null bars are drawn low and grey
  function sparkSvg(values, dim) {
    const list = (values || []).slice(-12);
    const s = svgEl("svg", { viewBox: "0 0 72 44", class: "ac2-chart" + (dim ? " ac2-dim" : ""), preserveAspectRatio: "none", "aria-hidden": "true", style: "width:72px" });
    const n = dim && !list.length ? 12 : list.length;
    for (let i = 0; i < n; i++) {
      const v = dim && !list.length ? 20 : list[i];
      const h = v == null ? 4 : Math.max(3, Math.round(40 * Math.min(100, Math.max(0, v)) / 100));
      s.append(svgEl("rect", { x: String(6 * (12 - n + i)), y: String(42 - h), width: "4", height: String(h), rx: "1", fill: v == null || dim ? "var(--mute)" : "var(--acc)", opacity: i < n - 4 ? ".5" : "1" }));
    }
    return s;
  }
  // the theme of the settings screen (light by default, kept on this device)
  const THEME_KEY = "ac2_theme";
  let uiTheme = "light";
  function applyTheme() {
    const root = document.documentElement || document.body;
    if (root && typeof root.setAttribute === "function") root.setAttribute("data-theme", uiTheme);
  }
  async function loadTheme() {
    try { const t = await api.safeLocalStorage.getItem(THEME_KEY); uiTheme = t === "dark" ? "dark" : "light"; } catch (_) { uiTheme = "light"; }
    applyTheme();
  }
  async function setTheme(t) {
    uiTheme = t === "dark" ? "dark" : "light";
    applyTheme();
    hudThemeSync(); // the floating HUD follows the switch at once
    try { await api.safeLocalStorage.setItem(THEME_KEY, uiTheme); } catch (_) { /* kept for this opening only */ }
  }
  // the settings screen's way to another screen (set while it is open)
  let screenGo = null;
  // the critic and embedding connections, whichever part of that screen was last open
  // (the sub tab changes only once the screen is really left)
  const goModels = () => screenGo ? screenGo("models", () => { modelsSub = "models"; }) : undefined;
  // a screen read slower than this shows "불러오는 중..."; one timer and one
  // notice at a time, ended together
  const LOADING_MS = 200;
  let loadingTimer = null, loadingNote = null;
  const stopLoading = () => {
    if (loadingTimer !== null) clearTimeout(loadingTimer);
    if (loadingNote) loadingNote.remove();
    loadingTimer = loadingNote = null;
  };
  // a read that starts now, shown under home; it takes over from the read
  // before. The function returned ends this read's own notice, never a newer one's
  const startLoading = (home, current) => {
    stopLoading();
    const note = el("div", { class: "ac2-help ac2-loading", role: "status" }, "불러오는 중...");
    const timer = setTimeout(() => {
      if (loadingTimer !== timer) return;
      loadingTimer = null;
      if (!current()) return;
      loadingNote = note;
      home.append(note);
    }, LOADING_MS);
    loadingTimer = timer;
    return () => { if (loadingTimer === timer || loadingNote === note) stopLoading(); };
  };
  // the side bar's connection line follows the chip state (no request of its own)
  let lastChipState = "";
  let sideStatus = () => {};
  // the floating HUD redraws in the chosen theme (set by hudStart)
  let hudThemeSync = () => {};

  function msgBox() {
    const box = el("div", { class: "ac2-msg", role: "status" });
    box.hidden = true;
    return {
      node: box,
      show(text, ok) { box.textContent = text; box.className = "ac2-msg " + (ok ? "ac2-ok" : "ac2-err"); box.hidden = false; },
      clear() { box.hidden = true; },
    };
  }

  // UI parts (design 10-27): a tag, a small button, and a confirmation shown
  // in a slot under the row it is about. run() returns a bridge result; a
  // failure stays in the confirmation, keep: true leaves the slot to run.
  function nodes(...list) {
    return list.filter((n) => n !== null && n !== undefined);
  }
  function tag(text, tone) {
    return el("span", { class: "ac2-tag", ...(tone ? { "data-tone": tone } : {}) }, text);
  }
  // a switch: a button that is on or off (aria-checked), its label beside it
  function toggle(id, label, on, onChange) {
    const b = el("button", { type: "button", id, role: "switch", class: "ac2-switch", "aria-checked": String(!!on) }, el("span", { class: "ac2-knob", "aria-hidden": "true" }));
    b.addEventListener("click", async () => {
      const next = b.getAttribute("aria-checked") !== "true";
      b.setAttribute("aria-checked", String(next));
      if (await onChange(next) === false) b.setAttribute("aria-checked", String(!next));
    });
    return el("div", { class: "ac2-top", style: "align-items:center" }, el("label", { class: "ac2-main ac2-label", for: id }, label), b);
  }
  function sbtn(label, onClick, cls) {
    return el("button", { type: "button", class: "ac2-sbtn" + (cls ? " " + cls : ""), on: { click: onClick } }, label);
  }
  // One write at a time from the settings screen: while a confirmed action or
  // a memory save runs, no other write opens or is sent; the running
  // confirmation itself stays where it is. A finished write reads again the
  // views shown now (refreshShown), not the view it started from, which may
  // have been drawn again or left meanwhile.
  let writing = false, activeBox = null;
  const BUSY_TEXT = "다른 작업을 처리하는 중이에요. 끝난 뒤 다시 눌러 주세요.";
  const WRITING_TEXT = "처리 중인 작업이 있어요. 끝나면 보고 있는 화면을 다시 읽어요.";
  const liveViews = new Set();
  const liveView = (root, refresh) => {
    for (const v of [...liveViews]) if (!v.root.isConnected) liveViews.delete(v); // views no longer shown
    liveViews.add({ root, refresh });
  };
  // the settings screen's one line for the write under way: shown on every
  // view, and where a failure is told when the place that would tell it (its
  // confirmation or editor) is no longer shown; kept when settings open again
  let writeBar = null, writeFailure = "", failureHome = null;
  const showWrite = (text, ok) => {
    if (!writeBar) return;
    writeBar.hidden = !text;
    writeBar.className = "ac2-msg " + (ok ? "ac2-ok" : "ac2-err");
    writeBar.replaceChildren(text || "");
  };
  const refreshShown = () => Promise.all([...liveViews].map((v) => {
    if (!v.root.isConnected) { liveViews.delete(v); return null; }
    return Promise.resolve().then(v.refresh).catch(recordPluginError);
  }));
  // home: the element that tells this write's result
  async function oneWrite(run, box, home) {
    writing = true; activeBox = box; writeFailure = ""; failureHome = null;
    showWrite(WRITING_TEXT, true);
    let r;
    try { r = await run(); return r; } catch (e) { r = { ok: false, kind: "failed" }; throw e; } finally {
      writing = false; activeBox = null;
      // kept with where it was told, so settings opened again can tell it
      if (r && r.ok === false) { writeFailure = "앞의 작업이 끝나지 못했어요: " + errText(r); failureHome = home; }
      showWrite(failureHome && !failureHome.isConnected ? writeFailure : "", false);
    }
  }
  // true while a write runs: an empty slot shows why nothing opens; what a
  // slot already shows (a confirmation and its inputs, an editor and its
  // typing) stays, the line above telling the write under way (08)
  const busyHere = (slot) => {
    if (!writing) return false;
    if (!slot.children.length) slot.replaceChildren(el("div", { class: "ac2-help" }, BUSY_TEXT));
    return true;
  };
  function askHere(slot, say, label, run, calm) {
    if (busyHere(slot)) return false;
    const note = el("span", { class: "ac2-say" }, say); // a caller may put its inputs here
    const tell = el("span", { class: "ac2-say", role: "status" }); // busy or failure, beside them
    const yes = el("button", { type: "button", class: "ac2-btn " + (calm ? "ac2-primary" : "ac2-danger") }, label);
    const no = el("button", { type: "button", class: "ac2-btn", on: { click: () => slot.replaceChildren() } }, "취소");
    yes.addEventListener("click", async () => {
      if (writing) { tell.replaceChildren(BUSY_TEXT); return; }
      tell.replaceChildren();
      yes.disabled = no.disabled = true;
      yes.replaceChildren("처리 중…");
      let r;
      try { r = await oneWrite(run, box, box); } catch (_) { r = { ok: false, kind: "failed" }; }
      yes.replaceChildren(label);
      if (r && r.ok === false) { tell.replaceChildren(errText(r)); yes.disabled = no.disabled = false; return; }
      if (!(r && r.keep)) slot.replaceChildren();
    });
    const box = el("div", { class: "ac2-confirm" + (calm ? " ac2-calm" : ""), role: "group" }, note, tell, yes, no);
    slot.replaceChildren(box);
    return true;
  }

  // the unsaved edits of the screen shown: root is the part they are in, fn
  // says whether it holds any, drop forgets the ones kept outside the form.
  // Moving inside the settings asks first while there are any. A save on its
  // way holds nothing back for the exact values it sends: until it ends each
  // form compares with those, so other forms, later typing and going back to
  // the values before the save still ask.
  const LEAVE_TEXT = "저장하지 않은 변경이 있어요. 이동하면 입력한 내용이 사라져요.";
  let dirtyCheck = null;
  const setDirtyCheck = (root, fn, drop) => { dirtyCheck = fn ? { root, fn, drop } : null; };
  const screenDirty = () => !!dirtyCheck && dirtyCheck.root.isConnected && !!dirtyCheck.fn();
  // takes away an open question once a form was saved or read again: what it
  // asked about is no longer what it was (set while the settings are open)
  let clearLeave = () => {};
  // ends the connection form's delayed or running check (set while that form
  // is shown): an answer that comes later keeps no address or token
  let stopConnCheck = () => {};

  let settingsGeneration = 0, settingsOpening = 0;
  function settingsRender(body) {
    // only the form drawn again starts clean: a box inside it (the publisher's) draws on its own
    if (dirtyCheck && dirtyCheck.root === body) setDirtyCheck(null);
    const generation = (body.renderGeneration || 0) + 1;
    body.renderGeneration = generation;
    return () => body.renderGeneration === generation && (!body.screenCurrent || body.screenCurrent());
  }

