  // Body tracking (1.0 E09/E10, AC1's 주기/임신 panel): the two switches
  // for every chat, each tracked person's state as delivered, the facts read
  // from turns or recorded here, and the person's model settings. The
  // backend decides and calculates; this screen shows and sends.
  // the pregnancy model's frozen result on a fact: a result not computed
  // says why, not "no implantation" (1.1)
  const BODY_REASON = { explicit_exposure_or_world_setting: "해당 없음", contraception_context_not_modeled: "피임 언급", exposure_context_not_modeled: "정보 부족",
    model_parameters_unresolved: "설정 불완전", exact_event_date_or_reference_unresolved: "날짜/기준 불명", simulation_seed_unavailable: "준비 전",
    observed_pregnancy_ongoing: "임신 중", modeled_pregnancy_ongoing: "모형 임신 중" };
  function bodyResult(r) {
    if (!r) return "";
    if (r.status === "evaluated") return (r.implanted ? "모형: 착상" : "모형: 착상 없음") + (r.contraception ? " (피임: " + (BODY_METHOD[r.contraception] || r.contraception) + ")" : "");
    return "모형: 계산 안 함(" + (BODY_REASON[r.reason] || r.reason || r.status) + ")";
  }
  const BODY_KIND = { period_start: "월경 시작", pregnancy_confirmed: "임신 확인", pregnancy_ended: "임신 끝남", recovery_started: "회복 시작", recovery_ended: "회복 끝남", conception_exposure: "임신 가능한 관계", emergency_contraception: "사후 피임", child_named: "아이 이름", paternity_learned: "아버지를 알게 됨" };
  const BODY_METHOD = { condom: "콘돔", pill: "피임약", withdrawal: "질외사정", iud: "루프", implant: "피하 이식", injection: "피임 주사", patch: "패치/링", magic: "마법", other: "기타" };
  const BODY_SCOPE = { flashback: "회상", planned: "계획", hypothetical: "가정" };
  const BODY_SPEC = [["cycle_days", "주기(일)", "1"], ["variation_days", "주기 ± (일)", "1"], ["period_days", "월경 기간(일)", "1"], ["luteal_min_days", "황체기 최소(일)", "1"],
    ["luteal_max_days", "황체기 최대(일)", "1"], ["viability", "주기 착상 가능성(0~1)", "0.05"], ["peak", "최고 수정 가능성(0~1)", "0.05"], ["gestation_days", "임신 기간(일)", "1"]];
  // how strongly a person feels body changes (1.1, drawn once in Go, editable)
  const BODY_INTENSITY = [["cramps", "생리통"], ["premenstrual", "월경 전 변화"], ["nausea", "입덧"], ["pregnancy_discomfort", "임신 중 불편"]];
  const BODY_LEVEL = ["없음", "가벼움", "보통", "심함"];
  const BODY_SPEED = [["1", "빠름"], ["2", "보통"], ["3", "느림"]]; // recovery after a pregnancy ends
  const BODY_OUTCOME = { birth: "출산", loss: "유산", preterm: "조산" };
  // a person's traits (1.8 ⑫): "" is the default, the story's or the usual
  const BODY_TRAITS = [["fertility", "가임력", [["", "기본(보통)"], ["usual", "보통"], ["subfertile", "난임"], ["infertile", "불임"]]],
    ["fragility", "체질 취약도", [["", "기본(없음)"], ["none", "없음"], ["mild", "약함"], ["marked", "뚜렷함"]]],
    ["complications", "합병증(조산) 모델", [["", "끔(기본)"], ["off", "끔"], ["on", "켬"]]],
    ["feeding", "수유 방식", [["", "모름(기본)"], ["unknown", "모름"], ["breastfeeding", "모유"], ["formula", "분유"]]],
    ["tracking", "추적", [["", "자동(기본)"], ["auto", "자동"], ["on", "항상 추적"], ["off", "추적 안 함"]]]];
  // where Go read a setting's value from: manual | story T<n> | drawn | default
  const BODY_SOURCE = { manual: "직접 설정", drawn: "추첨", default: "기본" };
  const bodySource = (s) => BODY_SOURCE[s] || s.replace(/^story/, "이야기");
  // settings typed on the body screen and not saved yet, kept across
  // redraws: chat|person|field -> value
  const bodyDrafts = new Map();
  // UI v2.2 신체 리듬: Go's projection drawn as it is, nothing computed here.
  // The slots are Go's cycle_wheel: one per day for a cycle of up to 36
  // days, or 28 bins laid over a longer one; the wheel is drawn on as many
  // slots as Go sent. The recovery's days, stages and speed are Go's
  // recovery_progress; the pregnancy week is the one in Go's delivered line.
  function cycleWheelSvg(w) {
    const f2 = (n) => n.toFixed(2);
    const C = 170; // wheel centre in the 340 box
    const N = (w.slots || []).length || 28;
    const ptA = (u, r) => { const a = ((u + 0.5) * 2 * Math.PI) / N; return [C + r * Math.sin(a), C - r * Math.cos(a)]; };
    const TONE = {
      period: { col: "var(--wh-per)", bg: "var(--viobg)", ink: "var(--vio)" },
      follicular: { col: "var(--wh-fol)", bg: "var(--blubg)", ink: "var(--blu)" },
      fertile: { col: "var(--wh-fer)", bg: "var(--okbg)", ink: "var(--wh-fer)" },
      luteal: { col: "var(--wh-lut)", bg: "var(--warnbg)", ink: "var(--warnink)" },
    };
    const PHASE_NAME = { period: "월경기", follicular: "여포기", fertile: "가임 및 배란", luteal: "황체기" };
    // the four bands come from Go's slots as they are, so a 26-, 29- or
    // 30-day cycle laid on 28 keeps its own period and fertile window
    const slots = (w.slots || []).slice().sort((a, b) => a.slot - b.slot);
    const isFertile = (s) => !!(s.fertile || s.ovulation);
    const firstFertile = slots.findIndex(isFertile);
    const phaseOf = slots.map((s, i) => s.period ? "period" : isFertile(s) ? "fertile" : firstFertile < 0 || i < firstFertile ? "follicular" : "luteal");
    const cur = slots.find((s) => s.current) || {};
    const curPhase = cur.current ? phaseOf[slots.indexOf(cur)] : "";
    // a multi-day slot can hold both today and the ovulation day; today is
    // called the ovulation day only when Go's exact day (or a one-day slot)
    // says so
    const ovSlot = slots.find((s) => s.ovulation);
    const exactOvDay = Number.isInteger(w.ovulation_day) && w.ovulation_day > 0 ? w.ovulation_day : (ovSlot && ovSlot.day_start === ovSlot.day_end ? ovSlot.day_start : null);
    const ovDays = exactOvDay != null ? exactOvDay + "일" : (!ovSlot ? "" : ovSlot.day_start === ovSlot.day_end ? ovSlot.day_start + "일" : ovSlot.day_start + "~" + ovSlot.day_end + "일");
    const isOvToday = !!(cur.ovulation && (exactOvDay != null ? w.current_day === exactOvDay : cur.day_start === cur.day_end));
    const [phase, curKey] = isOvToday ? ["배란 추정", "fertile"] : cur.period ? ["월경기", "period"] : cur.fertile ? ["가임기", "fertile"]
      : curPhase === "follicular" ? ["여포기", "follicular"] : curPhase === "luteal" ? ["황체기", "luteal"] : ["주기 계산", "follicular"];
    const curTone = TONE[curKey];
    const svg = svgEl("svg", { class: "ac2-wheel", viewBox: "-8 -8 356 356", role: "img", "aria-label": w.length + "일 주기, " + w.current_day + "일차, " + phase, "text-anchor": "middle" });
    // layer 1: a faint guide ring, then one colored arc per contiguous run
    // of a phase, trimmed at both ends so neighbouring bands stay apart
    const R_ARC = 150, R_OV = 165, GAP = 0.14;
    svg.append(svgEl("circle", { cx: "170", cy: "170", r: String(R_ARC), style: "fill:none;stroke:var(--line);stroke-width:2;opacity:.35" }));
    const runs = [];
    slots.forEach((s, i) => {
      const last = runs[runs.length - 1];
      if (last && last.phase === phaseOf[i] && s.slot === last.end + 1) last.end = s.slot;
      else runs.push({ phase: phaseOf[i], start: s.slot, end: s.slot });
    });
    for (const run of runs) {
      const u1 = run.start - 1 - 0.5 + GAP, u2 = run.end - 1 + 0.5 - GAP;
      const [x1, y1] = ptA(u1, R_ARC), [x2, y2] = ptA(u2, R_ARC);
      const large = u2 - u1 > N / 2 ? 1 : 0;
      svg.append(svgEl("path", { class: "ac2-wheel-arc", d: "M " + f2(x1) + " " + f2(y1) + " A " + R_ARC + " " + R_ARC + " 0 " + large + " 1 " + f2(x2) + " " + f2(y2), style: "fill:none;stroke:" + TONE[run.phase].col + ";stroke-width:10;stroke-linecap:butt" }));
    }
    // the estimated ovulation day is a diamond just outside the fertile band
    // (arc edge 155, diamond inner tip near 158.6), so it never notches the
    // band and today stays the only ringed day
    if (ovSlot) {
      const [ox, oy] = ptA(ovSlot.slot - 1, R_OV);
      svg.append(svgEl("rect", { class: "ac2-wheel-ov", x: "-4.5", y: "-4.5", width: "9", height: "9", rx: "1.5", transform: "translate(" + f2(ox) + " " + f2(oy) + ") rotate(45)", style: "fill:var(--wh-fer)" },
        svgEl("title", {}, ovDays + ", 배란 추정일")));
    }
    // layer 2: the inner dial
    svg.append(svgEl("circle", { cx: "170", cy: "170", r: "104", style: "fill:var(--soft);stroke:var(--line);stroke-width:1.2" }));
    // layer 3: corona, rayStep rays per slot standing on the inner dial and
    // pointing in; the longest sits on Go's current slot and they taper on
    // both sides like a wave. Away from today (or with no current slot)
    // they are faint uniform dial ticks.
    const hasCur = Number.isFinite(cur.slot);
    const curIdx = hasCur ? cur.slot - 1 : 0;
    const corona = svgEl("g", { class: "ac2-corona", "aria-hidden": "true" });
    const R0 = 103;
    const rayStep = N >= 20 ? 2 : Math.max(2, Math.ceil(40 / N));
    const totalRays = N * rayStep;
    const waveSpan = Math.min(5.5, Math.max(2, N * 0.2));
    for (let k = 0; k < totalRays; k++) {
      const u = k / rayStep;
      const a = ((u + 0.5) * 2 * Math.PI) / N;
      const ux = Math.sin(a), uy = -Math.cos(a);
      let d = Infinity;
      if (hasCur) { const raw = Math.abs(u - curIdx); d = Math.min(raw, N - raw); }
      if (hasCur && d <= waveSpan) {
        const wave = Math.pow(Math.cos((d / waveSpan) * (Math.PI / 2)), 1.55);
        const len = 5 + 22 * wave;
        const sw = (2.0 + 2.0 * wave).toFixed(2);
        const op = (0.22 + 0.78 * wave).toFixed(2);
        corona.append(svgEl("line", { x1: f2(C + R0 * ux), y1: f2(C + R0 * uy), x2: f2(C + (R0 - len) * ux), y2: f2(C + (R0 - len) * uy), "stroke-linecap": "round", "data-corona": d === 0 ? "peak" : "wave", style: "stroke:" + curTone.col + ";stroke-width:" + sw + ";opacity:" + op }));
      } else {
        corona.append(svgEl("line", { x1: f2(C + R0 * ux), y1: f2(C + R0 * uy), x2: f2(C + (R0 - 4) * ux), y2: f2(C + (R0 - 4) * uy), "stroke-linecap": "round", style: "stroke:var(--line);stroke-width:1.4;opacity:0.42" }));
      }
    }
    svg.append(corona);
    if (hasCur) {
      const [dx, dy] = ptA(curIdx, 104);
      svg.append(svgEl("circle", { cx: f2(dx), cy: f2(dy), r: "4.5", style: "fill:" + curTone.col }));
    }
    // layer 4: day numbers between the dial and the arcs; today is drawn
    // last so its circle sits on top of its neighbours. A day is numbered
    // once: where two slots share a day_start (an older payload), the
    // current slot, else the ovulation slot, else the first carries it and
    // the other is left to the arc
    const dayFs = N > 31 ? "10.5px" : "12px", curFs = N > 31 ? "11.5px" : "12.5px";
    const curR = N > 31 ? "11.5" : "13";
    const labelled = new Map();
    const rank = (s) => s.current ? 2 : s.ovulation ? 1 : 0;
    for (const s of slots) {
      const had = labelled.get(s.day_start);
      if (!had || rank(s) > rank(had)) labelled.set(s.day_start, s);
    }
    const shownSlots = slots.filter((s) => labelled.get(s.day_start) === s);
    const ordered = shownSlots.filter((s) => !s.current).concat(shownSlots.filter((s) => s.current));
    for (const s of ordered) {
      const [x, y] = ptA(s.slot - 1, 128);
      const days = s.day_start === s.day_end ? s.day_start + "일" : s.day_start + "~" + s.day_end + "일";
      // a multi-day bin holding both today and the estimated ovulation day
      // names each day so the tooltip never equates the two
      const todayTag = Number.isInteger(w.current_day) ? "오늘 " + w.current_day + "일" : "오늘";
      const splitTags = !(s.current && s.ovulation && !isOvToday) ? null
        : exactOvDay != null ? [todayTag, "배란 추정 " + exactOvDay + "일"] : ["배란 추정 구간 포함", todayTag];
      const tags = [s.period ? "월경" : "", s.fertile ? "가임" : ""].concat(splitTags || [s.ovulation ? "배란 추정" : "", s.current ? "오늘" : ""]);
      const title = svgEl("title", {}, days + tags.filter(Boolean).map((t) => ", " + t).join(""));
      const g = svgEl("g", { transform: "translate(" + f2(x) + " " + f2(y) + ")" }, title);
      if (s.current) {
        g.append(svgEl("circle", { r: curR, style: "fill:" + curTone.bg + ";stroke:" + curTone.col + ";stroke-width:2" }),
          svgEl("text", { y: "4.5", style: "font-size:" + curFs + ";font-weight:800;fill:" + curTone.ink }, String(s.day_start !== s.day_end && Number.isInteger(w.current_day) && w.current_day >= s.day_start && w.current_day <= s.day_end ? w.current_day : s.day_start)));
      } else if (s.ovulation) {
        g.append(svgEl("text", { y: "4.5", style: "font-size:" + curFs + ";font-weight:800;fill:var(--wh-fer)" }, String(s.day_start !== s.day_end && exactOvDay != null && exactOvDay >= s.day_start && exactOvDay <= s.day_end ? exactOvDay : s.day_start)));
      } else {
        g.append(svgEl("text", { y: "4.5", style: "font-size:" + dayFs + ";font-weight:500;fill:var(--ink)" }, String(s.day_start)));
      }
      svg.append(g);
    }
    // layer 5: the readout, inside r 74 so the corona never touches it
    svg.append(svgEl("text", { x: "170", y: "148", style: "font-size:13.5px;font-weight:650;fill:" + curTone.ink }, phase),
      svgEl("text", { x: "170", y: "184", style: "font-size:32px;font-weight:750;fill:var(--ink)" }, w.current_day + "일차"),
      svgEl("text", { x: "170", y: "207", style: "font-size:13.5px;fill:var(--ink2)" }, w.length + "일 주기"));
    // caption and the 2x2 band legend, days read from Go's slots
    const bands = ["period", "follicular", "fertile", "luteal"].map((key) => {
      const own = slots.filter((s, i) => phaseOf[i] === key);
      if (!own.length) return null;
      return [PHASE_NAME[key], Math.min(...own.map((s) => s.day_start)), Math.max(...own.map((s) => s.day_end)), TONE[key]];
    }).filter(Boolean);
    const note = !hasCur ? null : el("div", { class: "ac2-wheel-note" }, isOvToday ? w.current_day + "일차는 주기 계산에서 배란 추정일에 해당하는 날이에요."
      : w.current_day + "일차는 주기 계산에서 " + phase + " 구간에 해당하는 날이에요.");
    const legend = el("div", { class: "ac2-wheel-legend" }, ...bands.map(([name, a, b, tone]) => el("div", { class: "ac2-kv" },
      el("span", {}, el("i", { style: "background:" + tone.col }), name),
      el("span", { style: "color:var(--ink2);font-variant-numeric:tabular-nums" }, a === b ? a + "일" : a + "~" + b + "일"))));
    if (ovSlot) legend.append(el("div", { class: "ac2-kv ac2-wheel-ov-row" },
      el("span", {}, el("i", { class: "ac2-wheel-ov-ic" }), "배란 추정일"),
      el("span", { style: "color:var(--wh-fer);font-weight:700;font-variant-numeric:tabular-nums" }, ovDays)));
    const parts = [svg];
    if (note) parts.push(note);
    parts.push(legend);
    if (slots.length && w.length && slots.length !== w.length) parts.push(el("div", { class: "ac2-help", style: "text-align:center;margin-top:8px" }, "한 칸은 실제 주기 " + w.length + "일을 " + N + "칸에 나눈 자리예요."));
    return el("div", { class: "ac2-field" }, ...parts);
  }
  // which of the three pictures a person's state is (from Go's state only)
  function pregnancyMode(st) {
    if (st.mode != null) return st.mode === "cycle" ? "" : st.mode;
    if (st.recovery_progress && st.recovery_progress.active) return "postpartum";
    if (st.cause_unknown || (st.pregnancy && !st.pregnancy.Observed)) return "unaware";
    if (st.pregnancy) return "confirmed";
    return "";
  }
  const PREG_MODES = [["unaware", "미인지 추정"], ["confirmed", "임신 확인"], ["postpartum", "산후 회복"]];
  // a track: stages over a ruler, a bar with a marker, and ticks; at = place (0..1)
  function bodyTrack(stages, bar, mark, ticks, extra) {
    return el("div", { class: "ac2-preg" },
      el("div", { class: "ac2-pstages", style: "grid-template-columns:" + stages.map((s) => s.span + "fr").join(" ") },
        ...stages.map((s) => el("div", {}, el("b", { style: s.now ? "color:var(--accink)" : "" }, s.label), el("span", {}, s.range)))),
      el("div", { class: "ac2-pbar" }, ...bar, ...(extra || []), mark),
      el("div", { class: "ac2-pticks" }, ...ticks.map(([at, text]) => el("span", { style: "left:" + (100 * at).toFixed(2) + "%" }, text))));
  }
  function pregnancyTrack(st, unaware) {
    // the obstetric ruler: three trimesters to 40 weeks, full term from 37
    const pct = (n) => (100 * Math.min(40, Math.max(0, n))) / 40 + "%";
    const known = st.trimester > 0 && Number.isFinite(st.gestational_week);
    const week = known ? st.gestational_week + (st.gestational_day || 0) / 7 : 0;
    const stages = [{ label: "1분기", range: "0~13주", span: 14, now: st.trimester === 1 }, { label: "2분기", range: "14~27주", span: 14, now: st.trimester === 2 },
      { label: "3분기", range: "28~40주", span: 12, now: st.trimester === 3 }];
    const bar = known ? [el("i", { class: unaware ? "p-est" : "p-now", style: "width:" + pct(week) }), el("i", { class: "p-ahead" })] : [el("i", { class: "p-ahead" })];
    const mark = known ? el("i", { class: "ac2-pmark", ...(unaware ? { "data-tone": "warn" } : {}), style: "left:" + pct(week) }) : null;
    return bodyTrack(stages, bar, mark, [[0, "0주"], [14 / 40, "14주"], [28 / 40, "28주"], [37 / 40, "37주 만삭"]], [el("i", { class: "ac2-pterm", style: "left:" + pct(37), "aria-hidden": "true" })]);
  }
  function recoveryTrack(rp) {
    const total = Number(rp.total_days) || 0;
    const day = rp.display_day ?? rp.day;
    if (!(total > 0)) return null;
    const marks = [0, ...[...new Set((rp.boundaries || []).filter((b) => b > 0 && b < total))].sort((a, b) => a - b), total];
    const names = ["초기", "중기", "후기"];
    const stages = marks.slice(1).map((end, i) => ({ label: names[i] || "구간 " + (i + 1), range: (marks[i] + (i ? 1 : 0)) + "~" + end + "일", span: end - marks[i], now: day > marks[i] && day <= end }));
    const pct = (n) => (100 * Math.min(total, Math.max(0, n))) / total + "%";
    return bodyTrack(stages, [el("i", { class: "p-now", style: "width:" + pct(day) }), el("i", { class: "p-ahead" })], el("i", { class: "ac2-pmark", style: "left:" + pct(day) }),
      marks.map((n) => [n / total, n + "일"]));
  }
  // the body summary in Korean (2.0): Go's delivered English lines read back
  // into plain Korean for the screen. Only the dates, days and names Go wrote
  // are shown; nothing is computed here. The lines themselves stay as sent
  // (the raw disclosure under the summary), so the prompt is never changed.
  const BODY_PHASE_KO = { menstrual: "월경기", follicular: "여포기", ovulatory: "가임 및 배란", luteal: "황체기", premenstrual: "월경 전 (PMS)" };
  const BODY_PHASE_SHORT = { menstrual: "월경기", follicular: "여포기", ovulatory: "가임기", luteal: "황체기", premenstrual: "월경 전" };
  const BODY_PREG_STAGE_KO = { "very early": "극초기", early: "초기", mid: "중기", late: "후기" };
  const BODY_TRIMESTER_KO = { "1st": "임신 초기", "2nd": "임신 중기", "3rd": "임신 후기" };
  // every tendency word of internal/body/tendency.go, and its "none" texts
  const BODY_WORD_KO = {
    "cramps": "생리통", "lower back ache": "허리 통증", "shorter temper when the cramps are bad": "통증 시 예민함", "fatigue": "피로감", "low energy": "기력 저하", "wants rest and comfort": "휴식과 위로 욕구",
    "rising energy": "활력 상승", "brighter mood": "기분 밝아짐", "more sociable": "사교적임",
    "heightened libido": "성욕 증가", "confidence": "자신감 상승", "mild pelvic twinge": "가벼운 골반 뻐근함",
    "calmer, lower energy": "차분하고 기력 다소 저하", "warmer body": "체온 약간 오름", "appetite up": "식욕 증가",
    "bloating": "복부 팽만", "breast tenderness": "가슴 통증", "irritability": "짜증/예민함", "cravings": "음식 당김", "mood swings": "감정 기복", "more easily hurt or tearful": "서운함/눈물 잦아짐",
    "unusual tiredness": "유별난 피로감", "emotions closer to the surface": "감정 예민해짐",
    "nausea": "입덧/메스꺼움", "food aversions": "음식 거부감", "nausea makes her short-tempered": "입덧으로 예민함",
    "more energy": "활력 회복", "growing belly": "배 불러옴", "round ligament aches": "아랫배 당김", "back ache": "허리 통증",
    "back pain": "허리 통증", "shortness of breath": "숨 가쁨", "swollen feet": "발 부종", "poor sleep": "수면 불편", "restless and uneasy": "불안/초조함", "tires and gets frustrated easily": "쉽게 피곤하고 답답함",
    "soreness": "몸 뻐근함", "exhaustion": "심한 피로",
    "tightenings that come and go": "간헐적 배 뭉침", "needs to rest more": "충분한 휴식 필요",
    "bleeding": "출혈", "cramping as the womb shrinks": "자궁 수축통", "soreness where she is healing": "회복 부위 통증", "deep exhaustion": "심한 피로", "hard to move far": "장거리 이동 어려움", "breasts filling": "가슴 뭉침", "tearful, up-and-down days": "눈물과 감정 기복",
    "still healing": "회복 진행 중", "broken sleep": "수면 자주 깸", "tires quickly": "쉽게 피곤함",
    "strength coming back slowly": "체력 서서히 회복", "tires more easily than before": "이전보다 쉽게 피로",
    "tiredness": "피로감", "body still settling": "몸 상태 안정 중",
    "no cramps": "생리통 없음", "few premenstrual changes": "월경 전 변화 적음", "no nausea": "입덧 없음", "little discomfort": "불편감 적음", "steady mood": "기분 안정",
    "few noticeable changes": "눈에 띄는 변화 적음", "none": "없음",
  };
  const BODY_WORD_LEVEL = { mild: ["가벼움", ""], moderate: ["보통", "acc"], strong: ["심함", "warn"], severe: ["심함", "warn"] };
  const BODY_LOSS_NOTE_KO = "감정은 이 임신이 이야기 속에서 어떤 의미였는지에 따라 달라요. 이야기를 따르고 아무것도 단정하지 않아요.";
  const BODY_CONSTITUTION_KO = { "fertility": "가임력", "frailty": "체질 취약도", "period cramps": "생리통", "premenstrual symptoms": "월경 전 증상", "pregnancy nausea": "입덧", "pregnancy discomfort": "임신 불편감", "recovery": "회복" };
  const BODY_TRAIT_VALUE_KO = { subfertile: "난임", infertile: "불임", none: "없음", mild: "가벼움", moderate: "보통", marked: "뚜렷함", strong: "심함", severe: "심함", fast: "빠름", slow: "느림" };
  // a phase or stage label in Korean; full names the phase on its own (the
  // header), else it goes with its days. A label not known stays as Go gave it
  function bodyStageKo(label, full) {
    const s = String(label == null ? "" : label).trim();
    const names = full ? BODY_PHASE_KO : BODY_PHASE_SHORT;
    let m = s.match(/^((?:menstrual|follicular|ovulatory|luteal|premenstrual)(?: or (?:menstrual|follicular|ovulatory|luteal|premenstrual))*)\s*\(cycle day\s*([^)]+)\)$/);
    if (m) return m[1].split(" or ").map((n) => names[n]).join(" 또는 ") + " (" + m[2].split(" or ").map((d) => d.trim() + "일차").join(" 또는 ") + ")";
    if (BODY_PHASE_KO[s]) return names[s];
    if ((m = s.match(/^unexplained body changes, (very early|early|mid|late) stage$/))) return "원인 모를 몸 변화 (" + BODY_PREG_STAGE_KO[m[1]] + " 단계)";
    if ((m = s.match(/^(very early|early|mid|late) pregnancy$/))) return "임신 " + BODY_PREG_STAGE_KO[m[1]];
    if ((m = s.match(/^after the birth \(day (\d+)\)$/))) return "출산 뒤 회복 (" + m[1] + "일차)";
    if ((m = s.match(/^after the pregnancy loss \(day (\d+)\)$/))) return "유산 뒤 회복 (" + m[1] + "일차)";
    if ((m = s.match(/^recovery after the pregnancy ended \(day (\d+)\)$/))) return "임신 종료 뒤 회복 (" + m[1] + "일차)";
    if (s === "recovering") return "산후/회복기";
    if (s === "modeled_implanted_pregnancy") return "모형 임신";
    if (s === "modeled_birth_completed") return "모형 만삭 도달 (출산 미확인)";
    if (full && s === "estimated") return "모형 추정";
    return s;
  }
  // a range as Go wrote it ("a~b"), spaced for reading
  const bodyRangeKo = (r) => String(r).trim().replace(/~/g, " ~ ");
  // one tendency word as a chip: its Korean, its intensity, or Go's own words
  function bodyWordChip(word) {
    const w = String(word).trim();
    let m = w.match(/^late period: overdue by (\d+) days?$/);
    if (m) return tag("월경 지연 (" + m[1] + "일)", "warn");
    m = w.match(/^(.*?) \((mild|moderate|strong|severe)\)$/);
    const base = m ? m[1] : w, level = m ? BODY_WORD_LEVEL[m[2]] : null;
    const ko = BODY_WORD_KO[base] || base;
    return tag(level ? ko + " (" + level[0] + ")" : ko, level && level[1] ? level[1] : "");
  }
  // a list of words split at ", ", the words that hold a comma kept whole
  function bodyWordList(text) {
    const parts = String(text).split(", "), out = [];
    const bare = (s) => s.replace(/ \((?:mild|moderate|strong|severe)\)$/, "");
    for (let i = 0; i < parts.length; i++) {
      if (i + 1 < parts.length && BODY_WORD_KO[bare(parts[i] + ", " + parts[i + 1])]) { out.push(parts[i] + ", " + parts[i + 1]); i++; } else if (parts[i]) out.push(parts[i]);
    }
    return out;
  }
  // the tendency line: "- body tendency NAME [felt by her...]: PHASE — WORDS"
  function bodyTendencyParse(l) {
    const m = String(l).match(/^- body tendency .*?\[(felt by her[^\]]*)\]: (.+?) — (.+)$/);
    if (!m) return null;
    let [, who, phase, words] = m;
    const out = { phase, causeUnknown: /no one knows/.test(who), groups: [], note: "", hideFrom: "" };
    const cut = words.indexOf(" | unaware, hide from: ");
    if (cut >= 0) { out.hideFrom = words.slice(cut + " | unaware, hide from: ".length); words = words.slice(0, cut); }
    const note = words.match(/ \((how she feels [^)]*)\)$/);
    if (note) { out.note = BODY_LOSS_NOTE_KO; words = words.slice(0, note.index); }
    if (/^if [a-z]+: /.test(words)) {
      for (const g of words.split("; ")) {
        const gm = g.match(/^if ([a-z]+): (.*)$/);
        out.groups.push(gm ? { label: (BODY_PHASE_SHORT[gm[1]] || gm[1]) + "일 경우", words: bodyWordList(gm[2]) } : { label: "", words: bodyWordList(g) });
      }
    } else out.groups.push({ label: "", words: bodyWordList(words) });
    return out;
  }
  // the clauses Go writes after the first of a pregnancy or recovery line,
  // each after "; " (lines.go personLines and recoveryLine); a "; " inside a
  // name is no clause. A birth line has its own grammar (bodyBirthParse) and
  // a calculated line is split on its own, so no cycle word is here
  const BODY_PARENT_STARTS = ["parent established: ", "parent candidates: ", "modeled partner: ", "modeled parent candidates: "];
  const BODY_PREG_CLAUSES = ["modeled term ", "gestational week ", "confirmed ", "postpartum week ", ...BODY_PARENT_STARTS];
  // split on "; " only outside parentheses and only before a clause Go
  // writes, so a qualifier's own "; " (as in "(modeled, ...; not a confirmed
  // father)") and a name's own "; " (as in "Bob; Jr") stay with their clause
  function splitTopSemi(s) {
    s = String(s);
    const out = [];
    let depth = 0, from = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
      else if (depth === 0 && c === ";" && s[i + 1] === " ") {
        const clause = BODY_PREG_CLAUSES.find((w) => s.startsWith(w, i + 2));
        if (clause) {
          out.push(s.slice(from, i)); from = i + 2;
          if (BODY_PARENT_STARTS.includes(clause)) break;
          i++;
        }
      }
    }
    out.push(s.slice(from));
    return out;
  }
  // the " | " clauses Go writes after a pregnancy (who knows of it, who it is
  // hidden from; lines.go writes them on no other line); a " | " inside
  // parentheses or a name is no clause, and neither is one whose rest still
  // carries a parent's qualifier (Go writes the bars after the parent clause)
  const BODY_BAR_STARTS = ["knows: ", "unaware, hide from: ", "hide from: "];
  const BODY_PARENT_QUAL_END = /\((?:modeled, not known to anyone, not (?:a confirmed father|confirmed)|not a confirmed father|secret: .+? do not know who the father is)\)(?=$| \| (?:knows: |unaware, hide from: |hide from: ))/;
  function splitBarClauses(rest) {
    const s = String(rest), out = [];
    let depth = 0, from = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
      else if (depth === 0 && c === " " && s.startsWith(" | ", i)) {
        const w = BODY_BAR_STARTS.find((x) => s.startsWith(x, i + 3));
        if (w && !BODY_PARENT_QUAL_END.test(s.slice(i + 3 + w.length))) { out.push(s.slice(from, i)); from = i + 3; i += 2; }
      }
    }
    out.push(s.slice(from));
    return out;
  }
  // the first "needle" of s at or after "from" outside parentheses, or -1
  function indexTopLevel(s, needle, from) {
    let depth = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (i >= from && depth === 0 && s.startsWith(needle, i)) return i;
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
    }
    return -1;
  }
  // a birth line's rest as lines.go writes it (no "; " clause list and no
  // " | " bar): "gave birth DAY[; child CHILD]; mother WHO; father FATHER",
  // the father (fatherOf) running to the end of the line whatever it holds.
  // who is the line's own person (the mother Go writes); null when the rest
  // is not of that shape
  // strict (the person given apart, as Go's record holds it): only the one
  // exact "; mother WHO; father " is read, never a first "; mother " or
  // "; father ", and a line where that is missing, repeated or preceded by
  // another parent or a second child is not read (null)
  function bodyBirthParse(rest, who, strict) {
    const s = String(rest);
    if (!s.startsWith("gave birth ")) return null;
    if (strict) {
      if (!who) return null;
      const key = "; mother " + who + "; father ";
      const at = indexTopLevel(s, key, 0);
      if (at < 0 || s.indexOf(key) !== at || s.indexOf(key, at + 1) >= 0) return null;
      const head = s.slice("gave birth ".length, at);
      const c1 = head.indexOf("; child ");
      if (head.includes("; mother ") || head.includes("; father ") || (c1 >= 0 && head.indexOf("; child ", c1 + 1) >= 0)) return null;
      const fAt = at + ("; mother " + who).length;
      return { day: c1 >= 0 ? head.slice(0, c1) : head, child: c1 >= 0 ? head.slice(c1 + "; child ".length) : "", father: s.slice(fAt + "; father ".length) };
    }
    // the mother is the line's person: find "; mother WHO; father " first,
    // else the first "; mother " and the first "; father " after it
    let mIdx = who ? indexTopLevel(s, "; mother " + who + "; father ", 0) : -1, fIdx;
    if (mIdx >= 0) fIdx = mIdx + ("; mother " + who).length;
    else {
      mIdx = indexTopLevel(s, "; mother ", 0);
      fIdx = indexTopLevel(s, "; father ", mIdx >= 0 ? mIdx + 2 : 0);
    }
    if (fIdx < 0) return null;
    if (mIdx < 0 || mIdx > fIdx) mIdx = fIdx;
    const head = s.slice("gave birth ".length, mIdx);
    const cIdx = head.indexOf("; child ");
    return {
      day: cIdx >= 0 ? head.slice(0, cIdx) : head,
      child: cIdx >= 0 ? head.slice(cIdx + "; child ".length) : "",
      father: s.slice(fIdx + "; father ".length),
    };
  }
  // split at the given characters outside parentheses ("Alice (M), Bob" is
  // two parts, "Alice (M; x)" one)
  function splitTopDelim(s, chars) {
    const out = [];
    let depth = 0, from = 0;
    for (let i = 0; i < s.length; i++) {
      const c = s[i];
      if (c === "(") depth++;
      else if (c === ")") depth = Math.max(0, depth - 1);
      else if (depth === 0 && chars.includes(c)) { out.push(s.slice(from, i)); from = i + 1; }
    }
    out.push(s.slice(from));
    return out;
  }
  // the last balanced " (...)" group of s: { head, inner }, or null when s
  // does not end in one (a nested "(M)" stays inside its group)
  function popTrailingParen(s) {
    s = String(s).trimEnd();
    if (!s.endsWith(")")) return null;
    let depth = 0;
    for (let i = s.length - 1; i >= 0; i--) {
      if (s[i] === ")") depth++;
      else if (s[i] === "(" && --depth === 0) {
        if (i === 0 || s[i - 1] !== " ") return null;
        const head = s.slice(0, i).trimEnd();
        return head ? { head, inner: s.slice(i + 1, s.length - 1) } : null;
      }
    }
    return null;
  }
  // a group Go writes after a parent's names: its secret or its qualifiers
  const BODY_QUAL_TOKENS = ["modeled", "modeled candidates", "a secret known to no one", "known to no one", "not known to anyone", "not a confirmed father", "not confirmed"];
  function bodyIsGoQualifier(inner) {
    if (/^secret: /.test(inner)) return true;
    return splitTopDelim(inner, [";", ","]).some((t0) => { const t = t0.trim(); return BODY_QUAL_TOKENS.includes(t) || /\S included$/.test(t); });
  }
  // the people of a parent clause with every qualifier Go wrote kept: the
  // names, the Korean qualifiers for the label (an unknown one verbatim), and
  // whether they are candidates; who does not know the father is a note
  function bodyPersonsKo(v, addNote) {
    let s = String(v).trim(), candidate = false, modeled = false, secret = false, included = "";
    const quals = [];
    const add = (q) => { if (!quals.includes(q)) quals.push(q); };
    // the trailing groups, right to left: Go's own groups, and the last
    // group whatever it is (an unknown qualifier, kept verbatim); a group
    // before Go's groups that is not Go's stays part of the name
    const groups = [];
    for (let g = popTrailingParen(s); g && (!groups.length || bodyIsGoQualifier(g.inner)); g = popTrailingParen(s)) { groups.unshift(g.inner); s = g.head; }
    for (const inner of groups) {
      const sm = inner.match(/^secret: (.+) do not know who the father is$/);
      if (sm) { addNote("비밀: " + sm[1] + "은(는) 아버지가 누구인지 몰라요."); continue; }
      for (const t0 of splitTopDelim(inner, [";", ","])) {
        const t = t0.trim();
        let m;
        if (!t) continue;
        if (t === "modeled") { modeled = true; add("모형 추정"); }
        else if (t === "modeled candidates") { modeled = candidate = true; add("모형 추정"); }
        else if (t === "a secret known to no one") { secret = true; add("아무도 모름"); }
        else if (t === "known to no one" || t === "not known to anyone") add("아무도 모름");
        else if ((m = t.match(/^(.+) included$/))) included = m[1];
        else if (t === "not a confirmed father") { add("확정 아님"); addNote("친부 확정 상태가 아니에요."); }
        else if (t === "not confirmed") add("확정 아님");
        else add(t);
      }
    }
    s = s.trim();
    if (/^one of /.test(s)) { candidate = true; s = s.slice("one of ".length); }
    if (s === "unknown") s = "모름";
    if (secret) addNote((modeled ? (candidate ? "모형 추정 후보이며, " : "모형 추정이며, ") : "") + "아무도 알지 못하는 비밀이에요" + (included ? " (" + included + " 포함)" : "") + ".");
    else if (included) add(included + " 포함");
    return { names: s.trim(), quals, candidate };
  }
  // the fact and calculated lines: rows, status tags and notes, as Go wrote them
  // skip: { pregnancy, births } leaves out the lines a structured state
  // (state.pregnancy, state.births) already shows
  // knownWho: the line's person given apart (givenBodyRow); a birth line is
  // then read only by bodyBirthParse's strict rule and is left unread
  // (not parsed) when that fails
  function bodyFactsParse(rawLines, skip, knownWho) {
    const rows = [], tags = [], notes = [];
    let phase = "", parsed = false;
    const addNote = (t) => { if (!notes.includes(t)) notes.push(t); };
    // with more than one birth line, each birth's secret says which birth it is
    const rawBirthCount = rawLines.filter((l) => /^- body (?!tendency ).*?\[story fact[^\]]*\]: gave birth /.test(String(l))).length;
    for (const l of rawLines) {
      if (/^- body note: /.test(l)) { parsed = true; addNote("최근 답장은 아직 읽지 않았어요. 그 답장에서 지난 날과 일어난 일은 아래 계산에 들어가지 않았어요."); continue; }
      const m = String(l).match(/^- body (?!tendency ).*?\[(calculated|modeled|story fact)([^\]]*)\]: (.*)$/);
      if (!m) continue;
      const [, kind, flags, rest] = m;
      if (skip && skip.pregnancy && kind !== "calculated" && /^(?:pregnancy (?:confirmed|since) |modeled term reached \(no birth observed\) since )/.test(rest)) continue;
      if (skip && skip.births && kind === "story fact" && /^gave birth /.test(rest)) continue;
      const isPublic = /\bpublic\b/.test(flags);
      if (/not known to anyone/.test(flags)) addNote("배경 모형 계산값이며 작중 인물은 스스로 알지 못해요.");
      if (kind === "calculated") {
        parsed = true;
        for (const seg of rest.split("; ")) {
          let s;
          if ((s = seg.match(/^species (.+)$/))) rows.push(["종족", s[1]]);
          else if ((s = seg.match(/^on (.+?) cycle day (\S+) \((.+)\)$/))) {
            const ref = s[3] === "model start" ? "모형 시작" : s[3].replace(/^period started (.+)$/, "$1 월경 시작 기준");
            rows.push(["기준 날짜", s[1] + ", 주기 " + s[2] + "일차 (" + ref + ")"]);
            tags.push(["이야기 속 오늘 " + s[1], ""]);
          } else if ((s = seg.match(/^period (now|possible|no)$/))) {
            if (s[1] === "now") tags.unshift(["월경 중", "vio"]);
            else if (s[1] === "possible") tags.unshift(["월경 가능", "vio"]);
          } else if ((s = seg.match(/^fertile window possible: (yes|no)$/))) tags.push(s[1] === "yes" ? ["가임 가능", "ok"] : ["가임 구간 아님", ""]);
          else if ((s = seg.match(/^next period (.+)$/))) rows.push(["다음 월경 예정", bodyRangeKo(s[1])]);
          else if ((s = seg.match(/^next cycle starts (.+)$/))) rows.push(["다음 주기 시작", bodyRangeKo(s[1])]);
          else if ((s = seg.match(/^fertile window (.+?), ovulation (.+)$/))) rows.push(["가임 구간", bodyRangeKo(s[1])], ["배란 추정일", bodyRangeKo(s[2])]);
          else if ((s = seg.match(/^phase ([a-z]+)$/))) phase = s[1];
        }
        continue;
      }
      // a parent row: the label carries every qualifier Go wrote, so an
      // unconfirmed, candidate, modeled or secret parent never reads as fact
      const parentRow = (base, v, pre, note) => {
        const p = bodyPersonsKo(v, note || addNote);
        const q = pre.concat(p.quals.filter((x) => !pre.includes(x)));
        rows.push([(p.candidate && base === "아버지" ? "아버지 후보" : base) + (q.length ? " (" + q.join(", ") + ")" : ""), p.names]);
      };
      // a birth: its own grammar (lines.go personLines, fatherOf), no " | "
      // bar and no clause split, the father running to the end of the line
      const isBirth = kind === "story fact" && /^gave birth /.test(rest);
      const birth = !isBirth ? null : knownWho !== undefined ? bodyBirthParse(rest, String(knownWho), true)
        : bodyBirthParse(rest, String(l).slice("- body ".length, String(l).length - rest.length - (" [" + kind + flags + "]: ").length));
      if (isBirth && !birth && knownWho !== undefined) continue;
      if (birth) {
        parsed = true;
        rows.push(["출산", birth.day + (birth.child ? ", 아이 " + birth.child : "")]);
        rows.push(["공개 여부", isPublic ? "공개된 사실" : "비공개 사실"]);
        // a secret of this birth, named by its day and child when there is more than one
        const ownBirthNote = (t) => addNote(rawBirthCount > 1 && t !== "친부 확정 상태가 아니에요."
          ? birth.day + " 출산" + (birth.child ? " (" + birth.child + ")" : "") + " " + t : t);
        const CAND = "not established; candidates ";
        if (birth.father === "not established") rows.push(["아버지", "확정 안 됨"]);
        else if (birth.father.startsWith(CAND)) { rows.push(["아버지", "확정 안 됨"]); parentRow("아버지 후보", birth.father.slice(CAND.length), [], ownBirthNote); }
        else parentRow("아버지", birth.father, [], ownBirthNote);
        continue;
      }
      // the pregnancy, the recovery and the constitution
      const [main, ...bars] = splitBarClauses(rest);
      const segs = splitTopSemi(main);
      let s;
      if ((s = segs[0].match(/^pregnancy confirmed (.*)$/))) {
        parsed = true;
        tags.push(["임신 확인", "acc"]);
        rows.push(["임신 확인일", s[1].trim() || "날짜 모름"]);
      } else if ((s = segs[0].match(/^(pregnancy|modeled term reached \(no birth observed\)) since (.+?), modeled birth ([^,]+)(?:, gestational week (\d+), (\S+) trimester)?$/))) {
        parsed = true;
        tags.push(s[1] === "pregnancy" ? ["임신 추정 (본인 미인지)", "warn"] : ["모형 만삭 도달 (출산 미확인)", "warn"]);
        rows.push(["임신 시작 (모형)", s[2]], ["출산 예정 (모형)", s[3]]);
        if (s[4]) rows.push(["임신 주수 (모형)", s[4] + "주, " + (BODY_TRIMESTER_KO[s[5]] || s[5])]);
      } else if ((s = segs[0].match(/^recovering$/))) {
        parsed = true;
        tags.push(["회복 중", "ok"]);
      } else if ((s = segs[0].match(/^gave birth (.+)$/))) {
        parsed = true;
        const child = segs.map((x) => x.match(/^child (.+)$/)).find(Boolean);
        rows.push(["출산", s[1] + (child ? ", 아이 " + child[1] : "")]);
      } else if ((s = segs[0].match(/^constitution: (.+)$/))) {
        parsed = true;
        const traits = main.slice(main.indexOf("constitution: ") + "constitution: ".length).split("; ").map((t) => {
          const k = Object.keys(BODY_CONSTITUTION_KO).find((x) => t.startsWith(x + " "));
          if (!k) return t;
          const v = t.slice(k.length + 1);
          return BODY_CONSTITUTION_KO[k] + " " + (BODY_TRAIT_VALUE_KO[v] || v);
        });
        rows.push(["체질 (이야기 기록)", traits.join(", ")]);
        continue;
      } else continue;
      if (kind === "story fact") rows.push(["공개 여부", isPublic ? "공개된 사실" : "비공개 사실"]);
      for (const seg of segs.slice(1)) {
        let x;
        if ((x = seg.match(/^modeled term ends (.+?) \(/))) rows.push(["만삭 예정 (모형)", x[1]]);
        else if ((x = seg.match(/^modeled term reached (.+?) \(/))) rows.push(["모형 만삭 도달 (출산 미관찰)", x[1]]);
        else if ((x = seg.match(/^gestational week (\d+), (\S+) trimester/))) rows.push(["임신 주수 (모형)", x[1] + "주, " + (BODY_TRIMESTER_KO[x[2]] || x[2])]);
        else if ((x = seg.match(/^confirmed (\d+) weeks? ago$/))) rows.push(["확인 뒤 지난 기간", x[1] + "주"]);
        else if ((x = seg.match(/^postpartum week (\d+)$/))) rows.push(["산후 주차", x[1] + "주차"]);
        else if ((x = seg.match(/^parent established: (.+)$/))) parentRow("아버지", x[1], []);
        else if ((x = seg.match(/^parent candidates: (.+)$/))) parentRow("아버지 후보", x[1], []);
        else if ((x = seg.match(/^modeled partner: (.+)$/))) parentRow("상대", x[1], ["모형 추정"]);
        else if ((x = seg.match(/^modeled parent candidates: (.+)$/))) parentRow("부모 후보", x[1], ["모형 추정"]);
      }
      for (const b of bars) {
        let x;
        if ((x = b.match(/^knows: (.+)$/))) rows.push(["알고 있는 사람", x[1]]);
        else if ((x = b.match(/^unaware, hide from: (.+)$/))) rows.push(["숨길 상대", x[1]]);
      }
    }
    return { rows, tags, notes, phase, parsed };
  }
  // the structured pregnancy (state.pregnancy with its additive screen
  // fields) and births (state.births, latest first) as blocks of tags and
  // rows, each name read from its own field so no delimiter in a name is ever
  // split; the parent rows follow lines.go personLines and fatherOf one to one
  const bodyNamesOf = (list) => (Array.isArray(list) ? list : []).filter((x) => x != null && x !== "").map(String);
  function bodyStructuredFacts(st, whoName, addNote) {
    const blocks = [];
    let modeledPregnancy = false;
    const pg = st && st.pregnancy && typeof st.pregnancy === "object" && (typeof st.pregnancy.since_text === "string" || typeof st.pregnancy.birth_day_text === "string") ? st.pregnancy : null;
    const births = st && Array.isArray(st.births) ? st.births.filter((b) => b && typeof b === "object") : [];
    const weekText = (w, tri) => w + "주" + (tri ? ", " + (BODY_TRIMESTER_KO[tri] || tri) : "");
    const MODEL_NOTE = "배경 모형 계산값이며 작중 인물은 스스로 알지 못해요.";
    const UNCONFIRMED = "친부 확정 상태가 아니에요.";
    // with more than one birth, each birth's secret says which birth it is
    const many = births.length > 1;
    if (pg) {
      const tags = [], rows = [];
      const since = pg.since_text ? String(pg.since_text) : "", due = pg.birth_day_text ? String(pg.birth_day_text) : "";
      const week = Number(pg.gest_week) || 0, ago = Number(pg.confirmed_weeks_ago) || 0;
      // Go embeds body.Pregnancy without json tags, so live /body sends Observed/Stage/... capitalized
      const observed = !!(pg.observed ?? pg.Observed);
      const stage = String(pg.stage ?? pg.Stage ?? "");
      const visibility = String(pg.visibility ?? pg.Visibility ?? "");
      const paternity = String(pg.paternity ?? pg.Paternity ?? "");
      const modeledParent = !!(pg.modeled_parent ?? pg.ModeledParent);
      if (observed) {
        tags.push(["이야기 사실", "acc"], [visibility === "public" ? "공개" : "비공개", ""]);
        rows.push(["임신 확인", since || "날짜 모름"]);
        if (stage === "modeled_birth_completed") {
          if (due) rows.push(["모형 만삭 도달 (출산 미관찰)", due]);
          addNote(MODEL_NOTE);
        } else {
          if (due) rows.push(["예정일 (모형)", due]);
          if (week > 0) rows.push(["임신 주수 (모형)", weekText(week, pg.trimester)]);
          else if (ago > 0) rows.push(["확인 뒤 지난 기간", ago + "주"]);
        }
      } else {
        modeledPregnancy = true;
        tags.push(["모형 계산", "warn"], ["비공개", ""], ["아무도 모름", "warn"]);
        addNote(MODEL_NOTE);
        rows.push([stage === "modeled_birth_completed" ? "모형 만삭 도달 (출산 미관찰)" : "임신 추정 (모형)",
          (since ? since + " 시작" : "") + (due ? (since ? ", " : "") + "예상 출산 " + due : "")]);
        if (week > 0 && stage !== "modeled_birth_completed") rows.push(["임신 주수 (모형)", weekText(week, pg.trimester)]);
      }
      const names = bodyNamesOf(pg.candidate_names).join(", "), unaware = bodyNamesOf(pg.unaware_names);
      const unawareNote = () => { if (unaware.length) addNote("비밀: " + unaware.join(", ") + "은(는) 아버지가 누구인지 몰라요."); };
      if (modeledParent && paternity === "modeled_link") { rows.push(["상대 (모형 추정, 아무도 모름, 확정 아님)", names]); addNote(UNCONFIRMED); }
      else if (modeledParent) rows.push(["부모 후보 (모형 추정, 아무도 모름, 확정 아님)", names]);
      else if (paternity === "confirmed") { rows.push(["아버지", names]); unawareNote(); }
      else if (paternity === "modeled_link") { rows.push(["상대 (모형 추정, 확정 아님)", names]); addNote(UNCONFIRMED); }
      else if (paternity === "candidates") { rows.push(["아버지 후보", names]); unawareNote(); }
      if (observed) {
        const knows = bodyNamesOf(pg.visible_to), hidden = bodyNamesOf(pg.hidden_from_names);
        if (knows.length) rows.push(["알고 있는 인물", knows.join(", ")]);
        if (hidden.length) rows.push(["모르는 인물 (숨김)", hidden.join(", ")]);
      }
      blocks.push({ tags, rows });
    }
    for (const b of births) {
      const tags = [["이야기 사실", "acc"], [b.visibility === "public" ? "공개" : "비공개", ""]], rows = [];
      const day = b.day == null ? "" : String(b.day), child = b.child ? String(b.child) : "";
      const mother = b.mother ? String(b.mother) : "", motherLabel = mother || (whoName ? String(whoName) : "");
      // the note of this birth, named by its day and child when the card has more than one
      const own = (t) => addNote(many ? day + " 출산" + (child ? " (" + child + ")" : "") + " " + t : t);
      rows.push(["출산", day]);
      if (child) rows.push(["아이", child]);
      if (mother) rows.push(["어머니", mother]);
      const names = bodyNamesOf(b.candidate_names).join(", "), unaware = bodyNamesOf(b.unaware_names);
      const unawareNote = () => { if (unaware.length) own("비밀: " + unaware.join(", ") + "은(는) 아버지가 누구인지 몰라요."); };
      const secretOf = (pre) => own(pre + "아무도 알지 못하는 비밀이에요" + (motherLabel ? " (" + motherLabel + " 포함)" : "") + ".");
      if (b.modeled_parent && b.paternity === "modeled_link") { rows.push(["아버지 (모형 추정, 아무도 모름, 확정 아님)", names]); addNote(UNCONFIRMED); secretOf("모형 추정이며, "); }
      else if (b.modeled_parent) { rows.push(["아버지 후보 (모형 추정, 아무도 모름)", names]); secretOf("모형 추정 후보이며, "); }
      else if (b.paternity === "confirmed") { rows.push(["아버지", names]); unawareNote(); }
      else if (b.paternity === "candidates") { rows.push(["아버지", "확정 안 됨"], ["아버지 후보", names]); unawareNote(); }
      else if (b.paternity === "modeled_link") { rows.push(["아버지 (확정 아님)", names]); addNote(UNCONFIRMED); unawareNote(); }
      else { rows.push(["아버지", "모름"]); unawareNote(); }
      blocks.push({ tags, rows });
    }
    return { blocks, pregnancy: !!pg, births: births.length > 0, modeledPregnancy };
  }
  // the summary card of a person's body: status, schedule rows and the felt
  // changes in Korean, with the exact delivered lines under a disclosure.
  // p is the person of /body ({ name, state }); the pregnancy and births
  // come from state.pregnancy and state.births when Go sends them, the rest
  // (and older payloads) from the delivered lines
  function bodySummaryCard(p, emptyState) {
    const st = (p && p.state) || {};
    const all = Array.isArray(st.lines) ? st.lines : [];
    const notes = [];
    const addNote = (t) => { if (!notes.includes(t)) notes.push(t); };
    const sf = bodyStructuredFacts(st, p && p.name, addNote);
    if (!all.length && !sf.blocks.length) return el("div", { class: "ac2-box ac2-body-summary" }, el("div", { class: "ac2-label" }, "상태 요약"), st.stage_label ? el("b", { class: "ac2-main", style: "font-size:18px" }, bodyStageKo(st.stage_label, true)) : null, el("div", { class: "ac2-help" }, emptyState == null ? "" : emptyState));
    const rawLines = all.map(String).filter((l) => !l.startsWith("["));
    const facts = bodyFactsParse(rawLines, { pregnancy: sf.pregnancy, births: sf.births });
    for (const n of facts.notes) addNote(n);
    const tendencies = rawLines.map(bodyTendencyParse).filter(Boolean);
    const tend = tendencies[0];
    const headline = facts.phase ? BODY_PHASE_KO[facts.phase] || facts.phase
      : tend ? bodyStageKo(tend.phase, true) : st.stage_label ? bodyStageKo(st.stage_label, true) : "";
    const tags = facts.tags.slice();
    if (tend && tend.causeUnknown && !sf.modeledPregnancy && !tags.some(([t]) => t.startsWith("임신 추정"))) tags.push(["원인 모를 몸 변화 (본인 미인지)", "warn"]);
    const parts = [];
    if (headline || tags.length) parts.push(el("div", { class: "ac2-top", style: "align-items:center;flex-wrap:wrap;gap:8px" },
      headline ? el("b", { class: "ac2-main", style: "font-size:18px" }, headline) : null,
      tags.length ? el("div", { class: "ac2-tags" }, ...tags.map(([t, tone]) => tag(t, tone))) : null));
    for (const b of sf.blocks) {
      parts.push(el("div", { class: "ac2-tags" }, ...b.tags.map(([t, tone]) => tag(t, tone))));
      parts.push(...b.rows.map(([k, v]) => line(k, v)));
    }
    parts.push(...facts.rows.map(([k, v]) => line(k, v)));
    for (const t of tendencies) {
      parts.push(el("div", { class: "ac2-body-divider" },
        el("div", { class: "ac2-help" }, "지금 느끼는 변화 (본인 기준)" + (tendencies.length > 1 || (tend && t.phase !== tend.phase) ? ", " + bodyStageKo(t.phase, false) : "")),
        ...t.groups.map((g) => el("div", {}, g.label ? el("span", { class: "ac2-help" }, g.label + " ") : null,
          el("div", { class: "ac2-tags" }, ...g.words.map(bodyWordChip)))),
        t.causeUnknown ? el("div", { class: "ac2-help" }, "본인은 변화만 느끼고, 임신 때문인지는 아무도 몰라요.") : null,
        t.hideFrom ? el("div", { class: "ac2-help" }, "임신 변화를 숨길 상대: " + t.hideFrom) : null,
        t.note ? el("div", { class: "ac2-help" }, t.note) : null));
    }
    for (const n of notes) parts.push(el("div", { class: "ac2-help" }, n));
    if (!facts.parsed && !tendencies.length && !sf.blocks.length) parts.push(el("div", { class: "ac2-help" }, "요약할 수 있는 항목이 없어요. 아래 원문을 확인하세요."));
    // the name prefix goes only where a "[" follows it, so a line without
    // one (a pending-reply note) is kept whole
    const raw = el("details", { class: "ac2-ver" }, el("summary", {}, "몸 상태 영문 원문 보기"),
      el("div", { class: "ac2-help" }, "이 화면의 영문 요약이며, 실제 AI 전달은 몸 상태 예산과 턴 조건에 따라 달라질 수 있어요."),
      ...rawLines.map((l) => el("div", { class: "ac2-meta" }, l.replace(/^- body [^\[]+(?=\[)/, ""))));
    return el("div", { class: "ac2-box ac2-body-summary" }, el("div", { class: "ac2-label" }, "상태 요약"), ...parts, raw);
  }
  // a person's rhythm: the wheel, and the pregnancy or recovery picture; the
  // lock of an unrecognised pregnancy opens only by a recorded confirmation
  function bodyVisual(chatId, p, confirm) {
    const st = p.state || {};
    const mode = pregnancyMode(st);
    const gestation = st.trimester > 0 && Number.isFinite(st.gestational_week)
      ? st.gestational_week + "주 " + (st.gestational_day ?? 0) + "일" : "주수 모름";
    const parts = [];
    if (st.cycle_wheel && mode !== "postpartum") parts.push(el("div", { class: "ac2-box" + (mode ? "" : " ac2-wheelbox") }, mode ? el("div", { class: "ac2-label" }, st.cycle_wheel.length + "일 주기 휠") : null, cycleWheelSvg(st.cycle_wheel)));
    if (mode) {
      const seg = el("div", { class: "ac2-seg", role: "group", "aria-label": "몸 상태" }, ...PREG_MODES.map(([k, label]) => {
        const b = el("button", { type: "button", "aria-pressed": String(k === mode) }, label);
        b.disabled = k !== mode; // the state is Go's: shown, never switched here
        return b;
      }));
      const box = el("div", { class: "ac2-box" }, el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, mode === "postpartum" ? "산후 회복" : "임신 타임라인"), seg));
      const preg = st.pregnancy || {};
      const names = (list) => (list || []).filter(Boolean);
      if (st.stage_label) box.append(line("단계", bodyStageKo(st.stage_label, false)));
      if (mode === "postpartum" && st.recovery_progress) {
        const rp = st.recovery_progress;
        const speed = (BODY_SPEED.find(([v]) => Number(v) === Number(rp.effective_speed ?? rp.speed)) || [])[1] || String(rp.effective_speed ?? rp.speed);
        box.append(...nodes(el("div", { class: "ac2-top", style: "align-items:baseline" }, el("b", { class: "ac2-main", style: "font-size:22px" }, (rp.display_day ?? rp.day) + "일차"),
          tag((BODY_OUTCOME[rp.outcome] || rp.outcome || "회복") + " 뒤 회복 중", "ok")),
          recoveryTrack(rp),
          line("회복 기간 (Go 계산)", rp.total_days + "일"), line("적용된 회복 속도", speed), line("지난 날", (rp.elapsed_days ?? "") + "일"),
          el("div", { class: "ac2-help" }, "회복이 끝나면 주기 휠로 돌아가요.")));
      } else if (mode === "postpartum") {
        box.append(el("div", { class: "ac2-help" }, "회복 진행 정보 없음"));
      } else if (mode === "unaware") {
        const dk = chatId + "|" + p.who + "|confirm_day";
        const day = el("input", { type: "text", "aria-label": "확인한 작중 날", placeholder: "2026/01/02 또는 Day 12", value: bodyDrafts.has(dk) ? bodyDrafts.get(dk) : st.now || "" });
        day.addEventListener("input", () => bodyDrafts.set(dk, day.value));
        const say = el("div", { class: "ac2-help", role: "status" });
        box.append(el("div", { class: "ac2-top", style: "align-items:baseline" }, el("b", { class: "ac2-main", style: "font-size:22px" }, gestation + " (모형 추정)"), tag("아무도 모름 (모델 추정)", "warn")),
          pregnancyTrack(st, true),
          el("div", { class: "ac2-lock", "data-state": "CauseUnknown" }, el("b", { style: "color:var(--warnink)" }, "잠김: 원인 모를 신체 변화만 전달돼요"),
            el("div", { class: "ac2-help" }, "이야기에서 임신이 확인되기 전까지는 본인을 포함해 아무도 임신을 몰라요. 화면을 보거나 바꾸는 것만으로는 바뀌지 않고, 아래 확인을 기록할 때만 풀려요."),
            el("div", { class: "ac2-acts" }, day, sbtn("이야기에서 임신 확인으로 기록", () => {
              const d = day.value.trim();
              if (!d) { say.textContent = "확인한 작중 날을 넣어 주세요."; return; }
              say.textContent = "";
              return confirm(d, dk, day.value);
            }, "ac2-primary")), say));
      } else {
        const chips = [...names(preg.visible_to).map((n) => tag(n + " 알고 있음", "ok")), ...names(preg.hidden_from_names).map((n) => tag(n + " 모름(비밀)", "vio")),
          ...names(preg.unaware_names).map((n) => tag(n + " 아버지를 모름"))];
        box.append(el("div", { class: "ac2-top", style: "align-items:baseline" }, el("b", { class: "ac2-main", style: "font-size:22px" }, gestation), tag("임신 확인", "acc")),
          pregnancyTrack(st, false),
          el("div", { class: "ac2-label" }, "누가 알고 있는가"),
          chips.length ? el("div", { class: "ac2-tags" }, ...chips) : el("div", { class: "ac2-help" }, "알고 있는 사람이 기록되지 않았어요."));
      }
      parts.push(box);
    }
    return parts.length ? el("div", { class: "ac2-grid" }, ...parts) : null;
  }
  // beside the wheel: the countdown, calculated dates, felt changes and recorded facts
  function bodyNextCard(p, onFix) {
    const st = p.state || {}, w = st.cycle_wheel || {};
    const raw = (Array.isArray(st.lines) ? st.lines : []).map(String).filter((l) => !l.startsWith("["));
    const notes = [];
    const addNote = (t) => { if (!notes.includes(t)) notes.push(t); };
    const sf = bodyStructuredFacts(st, p && p.name, addNote);
    const facts = bodyFactsParse(raw, { pregnancy: sf.pregnancy, births: sf.births });
    facts.notes.forEach(addNote);
    const tends = raw.map(bodyTendencyParse).filter(Boolean);
    const val = (...ks) => (facts.rows.find(([k]) => ks.includes(k)) || [])[1] || "";
    const ko = (t) => String(t ?? "").trim().replace(/\d{4}\/(\d{2})\/(\d{2})/g, (_, m, d) => +m + "월 " + +d + "일").replace(/^(\d+월) (\d+일) ~ \1 (\d+일)$/, "$1 $2 ~ $3");
    const cy = st.cycle || {};
    const periodDays = Number(cy.PeriodDays ?? cy.period_days ?? 0) || 0;
    const curDay = Number(w.current_day) || 0, cycleLen = Number(w.length) || 0;
    const hasDay = Number.isFinite(curDay) && Number.isFinite(cycleLen) && curDay > 0 && cycleLen > 0;
    const inPeriod = hasDay && periodDays > 0 && curDay <= periodDays;
    const left = hasDay ? (inPeriod ? Math.max(1, periodDays - curDay + 1) : Math.max(1, cycleLen - curDay + 1)) : null;
    const next = ko(val("다음 주기 시작", "다음 월경 예정"));
    const fert = ko(val("가임 구간")), fertNow = !!((w.slots || []).find((x) => x.current) || {}).fertile;
    const lastDay = fert.split("~").pop().trim();
    const ovRaw = ko(val("배란 추정일")), ovDisplay = ovRaw || lastDay;
    const ref = st.cycle_ref ? ko(st.cycle_ref) + (st.ref_kind === "observed_period_start" ? "에 시작한 월경" : " 기준 계산") : "이야기에 기록이 없어 어림잡았어요";
    const part = (title, ...kids) => el("section", { class: "ac2-next-part" }, el("div", { class: "ac2-next-h" }, title), ...kids);
    const changes = tends.flatMap((t) => t.groups.map((g) => el("div", {},
      g.label ? el("div", { class: "ac2-help" }, g.label) : null, el("div", { class: "ac2-tags" }, ...g.words.map(bodyWordChip)))));
    for (const t of tends) {
      if (t.causeUnknown) addNote("본인은 변화만 느끼고, 임신 때문인지는 아무도 몰라요.");
      if (t.hideFrom) addNote("임신 변화를 숨길 상대: " + t.hideFrom);
      if (t.note) addNote(t.note);
    }
    const otherRows = facts.rows.filter(([k]) => !["기준 날짜", "다음 월경 예정", "다음 주기 시작", "가임 구간", "배란 추정일"].includes(k));
    addNote("배경 모형 계산값이며 작중 인물은 스스로 알지 못해요.");
    return el("div", { class: "ac2-box ac2-next" },
      el("div", { class: "ac2-next-top" },
        el("div", {}, hasDay ? el("div", { class: "ac2-help" }, inPeriod ? "월경이 끝나기까지" : "다음 월경까지") : null,
          el("div", { class: "ac2-next-num" }, hasDay ? left + "일" : bodyStageKo(st.stage_label, true) || "주기 계산 중"),
          next && hasDay ? el("div", { class: "ac2-help" }, inPeriod ? "다음 월경은 " + next + "쯤이에요" : next + "쯤 시작해요") : null),
        ko(st.now) ? el("span", { class: "ac2-tag" }, "이야기 속 오늘 " + ko(st.now)) : null),
      part("지금 느끼는 변화 (본인 기준)", ...(changes.length ? changes : [el("div", { class: "ac2-help" }, "특별한 변화가 없어요.")])),
      fert || ovDisplay ? part(fertNow ? "지금 가임기" : "다음 가임기", el("div", { class: "ac2-next-line" },
        fert ? el("span", {}, fertNow ? lastDay + "까지" : fert) : null, ovDisplay ? el("span", { class: "ac2-help" }, "배란 추정 " + ovDisplay) : null)) : null,
      part("무엇으로 계산했나요", el("div", { class: "ac2-next-src" }, el("span", {}, ref), sbtn("날짜 고치기", onFix))),
      ...sf.blocks.map((b) => part(b.rows.some(([k]) => k === "출산") ? "출산 기록" : "기록된 몸 상태", el("div", { class: "ac2-tags" }, ...b.tags.map(([t, tone]) => tag(t, tone))), ...b.rows.map(([k, v]) => line(k, v)))),
      otherRows.length ? part("몸 상태 상세", ...otherRows.map(([k, v]) => line(k, v))) : null,
      ...notes.map((n) => el("div", { class: "ac2-help" }, n)),
      el("details", { class: "ac2-ver" }, el("summary", {}, "몸 상태 영문 원문 보기"),
        el("div", { class: "ac2-help" }, "이 화면의 영문 요약이며, 실제 AI 전달은 몸 상태 예산과 턴 조건에 따라 달라질 수 있어요."),
        ...raw.map((l) => el("div", { class: "ac2-meta" }, l.replace(/^- body [^\[]+(?=\[)/, "")))));
  }
  // the person shown on each chat's body screen (chat -> who), kept across redraws
  const selectedBodyPerson = new Map();
  // a person's state in a few words for the picker, from Go's state only
  function bodyChipStatus(p) {
    const st = p.state || {};
    if (p.excluded) return ["제외됨", "mute"];
    const mode = pregnancyMode(st);
    if (mode === "postpartum") {
      const rp = st.recovery_progress || {}, d = rp.display_day ?? rp.day;
      return [d != null ? d + "일차 회복" : "회복 중", "ok"];
    }
    if (mode === "confirmed") return [Number.isFinite(st.gestational_week) ? st.gestational_week + "주 임신" : "임신 확인", "acc"];
    if (mode === "unaware") return ["임신 추정", "warn"];
    if (st.cycle_wheel && st.cycle_wheel.current_day != null) return [st.cycle_wheel.current_day + "일차", ""];
    return ["추적 중", ""];
  }
  function memoryBodyBox(chatId) {
    const box = el("div", { class: "ac2-field ac2-v3-bodyx", style: "gap:14px" });
    const note = msgBox();
    const list = el("div", { class: "ac2-field", style: "gap:14px" });
    const switches = el("section", { class: "ac2-box", "aria-label": "신체 추적 설정" });
    const tools = el("div", { class: "ac2-person-tools" });
    let reads = 0;
    // the open 인물 직접 추가 dialog: { update(v), close(back) }
    let adding = null;
    const openAdd = (first, opener) => {
      if (writing) { note.show(BUSY_TEXT, false); return; }
      if (adding) adding.close(false);
      let current = first;
      const search = el("input", { type: "search", placeholder: "인물 이름 검색", "aria-label": "추가할 인물 검색" });
      const rows = el("div", { class: "ac2-modal-list" });
      const say = msgBox();
      const close = (back) => {
        if (adding !== self) return;
        adding = null;
        bg.remove();
        if (back !== false && opener && opener.isConnected && opener.focus) opener.focus();
      };
      const add = async (c, button) => {
        if (writing) { say.show(BUSY_TEXT, false); return; }
        say.clear();
        button.disabled = true;
        const key = chatId + "|" + c.who + "|traits.tracking";
        let r;
        try {
          r = await oneWrite(async () => {
            const before = bodyDrafts.get(key);
            const res = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: c.who, spec: current.default_spec, traits: { tracking: "on" }, changed: ["tracking"] }) });
            // a tracking choice typed while this was sent stays as typed
            if (res.ok && bodyDrafts.get(key) === before) bodyDrafts.delete(key);
            return res;
          }, box, box);
        } catch (_) { r = { ok: false, kind: "failed" }; }
        if (!r || !r.ok) { button.disabled = false; say.show(errText(r || { ok: false, kind: "failed" }), false); return; }
        selectedBodyPerson.set(chatId, c.who); // the one added is shown next
        close(false);
        await refreshShown();
        note.show("추적에 추가했어요.", true);
      };
      const draw = () => {
        const q = search.value.trim().toLowerCase();
        const people = (current.available_people || []).filter((c) => !q || String(c.name || c.who).toLowerCase().includes(q));
        rows.replaceChildren(...(people.length ? people.map((c) => {
          const b = sbtn("추적에 추가", () => add(c, b), "ac2-primary");
          b.setAttribute("aria-label", (c.name || c.who) + " 추적에 추가");
          return el("div", { class: "ac2-modal-row" }, el("span", {}, c.name || c.who), b);
        }) : [el("div", { class: "ac2-help", style: "padding:12px" }, q ? "찾는 인물이 없어요." : "추가할 인물이 없어요.")]));
      };
      search.addEventListener("input", draw);
      const card = el("div", { class: "ac2-modal", role: "dialog", "aria-modal": "true", "aria-labelledby": "ac2-body-add-title" },
        el("div", { class: "ac2-dhead" }, el("h2", { class: "ac2-h2", id: "ac2-body-add-title" }, "인물 직접 추가"), sbtn("닫기", () => close())),
        el("div", { class: "ac2-help" }, "신체 일이 기록되지 않은 인물을 골라 추적에 넣어요. 넣은 인물은 카드 상단의 '추적에서 제외'로 뺄 수 있어요."),
        search, rows, say.node);
      const bg = el("div", { class: "ac2-modal-bg" }, card);
      bg.addEventListener("click", (e) => { if (e.target === bg) close(); });
      bg.addEventListener("keydown", (e) => {
        if (e.key === "Escape") { e.preventDefault(); close(); return; }
        // focus stays in the dialog
        if (e.key === "Tab" && card.querySelectorAll) {
          const f = [...card.querySelectorAll("button:not([disabled]),input")];
          if (!f.length) return;
          const at = f.indexOf(document.activeElement);
          if (e.shiftKey && at <= 0) { e.preventDefault(); f[f.length - 1].focus(); } else if (!e.shiftKey && at === f.length - 1) { e.preventDefault(); f[0].focus(); }
        }
      });
      const self = {
        update(v) {
          current = v;
          if (!(v.cycle_tracking_enabled || v.automatic_pregnancy_enabled) || !Array.isArray(v.available_people) || !v.available_people.length) return close(false);
          draw();
        },
        close,
      };
      adding = self;
      draw();
      box.append(bg);
      if (search.focus) search.focus();
    };
    // the drafts on their way in a save, as they were when it was sent: those
    // exact values are not asked about, any other is, the old value too
    let sending = new Map();
    // what Go sent for each draft key of a person: a draft that differs from it is unsaved
    const savedOf = (p) => {
      const spec = p.spec || {}, intensity = p.intensity || {}, traits = p.traits || {}, state = p.state || {};
      return [...BODY_SPEC.map(([k]) => [k, String(spec[k] ?? "")]), ["can_conceive", !!spec.can_conceive], ["cycle_enabled", !!spec.cycle_enabled],
        ...BODY_INTENSITY.map(([k]) => ["intensity." + k, String(p.intensity ? intensity[k] : 2)]), ["intensity.recovery_speed", String(intensity.recovery_speed || 2)],
        ...BODY_TRAITS.map(([k]) => ["traits." + k, traits[k] || ""]),
        ["record_kind", "period_start"], ["record_day", ""],
        ...(pregnancyMode(state) === "unaware" ? [["confirm_day", state.now || ""]] : [])]
        .map(([k, was]) => [chatId + "|" + p.who + "|" + k, was]);
    };
    // one check for the whole box: every person's settings, record and
    // confirmation drafts, whoever is shown. Leaving after the question
    // forgets all of this chat's drafts, as it says.
    const watchDrafts = (people) => {
      const saved = people.flatMap(savedOf);
      setDirtyCheck(box, () => saved.some(([k, was]) => bodyDrafts.has(k) && bodyDrafts.get(k) !== (sending.has(k) ? sending.get(k) : was)),
        () => { for (const k of [...bodyDrafts.keys()]) if (k.startsWith(chatId + "|")) bodyDrafts.delete(k); });
    };
    // keys: the draft keys this write sends or takes back
    const write = async (slot, run, done, keys) => {
      if (busyHere(slot)) return;
      note.clear();
      sending = new Map(keys.filter((k) => bodyDrafts.has(k)).map((k) => [k, bodyDrafts.get(k)]));
      let r;
      try { r = await oneWrite(run, box, box); } finally { sending = new Map(); }
      if (!r.ok) return note.show(errText(r), false);
      if (box.isConnected) clearLeave();
      await refreshShown(); // the screen shown now, also one drawn again meanwhile
      note.show(done, true);
    };
    const load = async () => {
      const mine = ++reads;
      const r = await bridge("/v2/body?chat_id=" + encodeURIComponent(chatId), { method: "GET" });
      if (mine !== reads) return;
      if (!r.ok) return note.show(errText(r), false);
      const v = r.json;
      const save = (k) => async (on) => {
        // one write at a time, as every other setting
        if (writing) { note.show(BUSY_TEXT, false); return false; }
        const next = { cycle_tracking_enabled: v.cycle_tracking_enabled, automatic_pregnancy_enabled: v.automatic_pregnancy_enabled, wait_for_latest_reply: !!v.wait_for_latest_reply, [k]: on };
        const res = await oneWrite(() => bridge("/v2/body/settings", { method: "POST", body: JSON.stringify(next) }), box, box);
        if (!res.ok) { note.show(errText(res), false); return false; }
        v[k] = on;
        await refreshShown();
        note.show("저장했어요. 모든 채팅에 적용돼요.", true);
      };
      const ceilText = (n) => { const c = Number(n ?? 3000) || 0; return c > 0 ? c + "자" : "0자(꺼짐)"; };
      switches.replaceChildren(toggle("ac2-body-cycle", "주기 추적 사용", v.cycle_tracking_enabled, save("cycle_tracking_enabled")),
        toggle("ac2-body-preg", "자동 임신 사용", v.automatic_pregnancy_enabled, save("automatic_pregnancy_enabled")),
        toggle("ac2-body-wait", "직전 응답의 기억을 기다린 뒤 계산(응답이 늦어짐)", !!v.wait_for_latest_reply, save("wait_for_latest_reply")),
        el("div", { class: "ac2-help" }, "켜면 대화에 나온 월경/임신 같은 일을 기억과 함께 기록하고, 계산한 몸 상태를 기억 블록 끝에 따로 넣어요(몸 상태 예산 " + ceilText(v.budget) + ", 몸 변화 경향 몫 " + ceilText(v.tendency_budget) + ", 두 가지를 다 켜도 한 번). 계산 값은 인물들이 아는 사실로 쓰이지 않아요."));
      const tracking = !!(v.cycle_tracking_enabled || v.automatic_pregnancy_enabled);
      const offered = tracking && Array.isArray(v.available_people) && v.available_people.length > 0;
      // the toolbar under the settings: find people in the chat, or add one by hand
      tools.replaceChildren();
      if (chatId && tracking) {
        const scan = el("button", { type: "button", class: "ac2-btn ac2-btn-soft" }, iconSvg("spark"), "대화에서 여성 인물 자동 찾기");
        scan.addEventListener("click", async () => {
          if (writing) return;
          scan.disabled = true;
          const notice = "대화 내역에서 여성 인물을 찾고 있어요...";
          try {
            const res = await oneWrite(async () => {
              note.show(notice, true);
              showWrite(notice, true);
              try {
                const response = await bridge("/v2/body/scan", { method: "POST", body: JSON.stringify({ chat_id: chatId }), timeoutMs: 120000 });
                if (response.ok && (!response.json || response.json.status !== "ok" || !Array.isArray(response.json.added) || !Number.isInteger(response.json.scanned))) {
                  return { ...response, ok: false, code: response.code || (response.json && response.json.code) || "body_scan_failed" };
                }
                return response;
              } catch (error) {
                recordPluginError(error);
                return { ok: false, code: "body_scan_failed" };
              }
            }, box, note.node);
            if (!res.ok) return note.show(errText(res), false);
            await refreshShown();
            // the chat went on through every try: nothing was saved (2.1)
            if (res.json.stale === true) {
              const again = "대화가 방금 바뀌어 저장하지 않았어요. 다시 눌러 확인해 주세요.";
              if (note.node.isConnected) note.show(again, false);
              else if (!writing) showWrite(again, false);
              return;
            }
            const { added, scanned, remaining, events_saved: events, event_turns_remaining: turnsLeft, events_failed: eventsFailed } = res.json;
            let message = added.length
              ? "여성 인물 " + added.length + "명을 자동으로 추가했어요: " + added.join(", ")
              : scanned > 0
                ? "대화에서 새로 확인된 여성 인물이 없어요. 명시적 성별 표현이 없는 인물은 직접 추가해 주세요."
                : "새로 확인할 미등록 인물이 없어요.";
            if (remaining > 0) message += " (아직 확인하지 못한 인물 " + remaining + "명이 남아 있어요.)";
            // the body events of the past turns, read by the same scan (2.1)
            if (events > 0) message += " 지난 대화에 나온 신체 일 " + events + "건을 기록했어요.";
            if (eventsFailed) message += " 신체 일 확인은 중간에 실패했어요.";
            if (turnsLeft > 0) message += " (신체 일을 아직 확인하지 못한 턴 " + turnsLeft + "개가 남아 있어요. 다시 누르면 이어서 확인해요.)";
            if (note.node.isConnected) note.show(message, true);
            else if (!writing) showWrite(message, true);
          } finally {
            scan.disabled = false;
          }
        });
        tools.append(scan);
      }
      // a person of the chat Go lists as not tracked yet, added by tracking on
      // (1.9) from its own dialog with a search
      if (offered) {
        const addBtn = el("button", { type: "button", class: "ac2-btn ac2-primary", title: "추적하지 않는 인물 " + v.available_people.length + "명" }, iconSvg("plus"), "인물 직접 추가");
        addBtn.addEventListener("click", () => openAdd(v, addBtn));
        tools.append(addBtn, el("span", { class: "ac2-help" }, "신체 일이 기록되지 않은 인물 " + v.available_people.length + "명을 골라 추적에 넣을 수 있어요(카드 상단의 '추적에서 제외'로 뺄 수 있어요)."));
      }
      tools.hidden = !tools.children.length;
      if (adding) { if (offered) adding.update(v); else adding.close(false); }
      list.replaceChildren();
      // (a late answer drawn into a box already left keeps off the screen shown now)
      if (box.isConnected) watchDrafts(v.people);
      if (!v.people.length) {
        list.append(el("div", { class: "ac2-list" }, el("div", { class: "ac2-item" }, el("div", { class: "ac2-help" },
          tracking ? "아직 신체 일이 기록된 인물이 없어요. 대화에 나오면 그 인물부터 추적해요." : "꺼져 있어요."))));
        return;
      }
      // one person at a time: the chosen one if still listed, else the first tracked
      const chosen = selectedBodyPerson.get(chatId);
      const active = v.people.find((p) => p.who === chosen) || v.people.find((p) => !p.excluded) || v.people[0];
      selectedBodyPerson.set(chatId, active.who);
      const personCard = (p) => {
        const slot = el("div");
        const facts = el("div", { class: "ac2-body-facts" }, ...p.facts.map((f) => {
          const row = el("div", { class: "ac2-top ac2-body-fact", style: "align-items:center" },
            el("div", { class: "ac2-main ac2-meta" }, [f.day || "날짜 모름", BODY_KIND[f.kind] || f.kind, BODY_OUTCOME[f.outcome], BODY_SCOPE[f.scope], f.user ? "직접 기록" : "", (f.partners || []).length ? "상대 " + f.partners.join(", ") : "",
              bodyResult(f.result), f.child ? "아이 " + f.child : "", (f.fathers || []).length ? (f.paternity === "confirmed" ? "아버지 " : "아버지 후보 ") + f.fathers.join(", ") : "",
              (f.unaware || []).length ? "비밀: " + f.unaware.join(", ") + " 모름" : ""].filter(Boolean).join(", ")));
          if (f.user) row.append(sbtn("지우기", () => askHere(slot, (f.day || "") + " " + (BODY_KIND[f.kind] || f.kind) + " 기록을 지울까요?", "지우기",
            async () => {
              const res = await bridge("/v2/body/record/delete", { method: "POST", body: JSON.stringify({ chat_id: chatId, id: f.id }) });
              if (res.ok) { await refreshShown(); note.show("기록을 지웠어요.", true); }
              return res;
            }), "ac2-danger"));
          return row;
        }));
        const draftKey = (k) => chatId + "|" + p.who + "|" + k;
        const inputs = BODY_SPEC.map(([k, label, step]) => {
          const input = el("input", { id: "ac2-body-" + p.who + "-" + k, type: "number", step, value: bodyDrafts.has(draftKey(k)) ? bodyDrafts.get(draftKey(k)) : p.spec[k], "aria-label": label });
          input.addEventListener("input", () => bodyDrafts.set(draftKey(k), input.value));
          return input;
        });
        const specCheck = (k, label) => {
          const input = el("input", { type: "checkbox", class: "ac2-check", "aria-label": label });
          const dk = draftKey(k);
          input.checked = bodyDrafts.has(dk) ? bodyDrafts.get(dk) : !!p.spec[k];
          input.addEventListener("change", () => bodyDrafts.set(dk, input.checked));
          return input;
        };
        const conceive = specCheck("can_conceive", "임신 가능");
        const cycleOn = specCheck("cycle_enabled", "주기 사용");
        const levels = BODY_INTENSITY.map(([k, label]) => {
          const sel = el("select", { "aria-label": label }, ...BODY_LEVEL.map((t, i) => el("option", { value: String(i) }, t)));
          const dk = draftKey("intensity." + k); // a choice not saved yet survives a redraw, as the numbers do
          sel.value = bodyDrafts.has(dk) ? bodyDrafts.get(dk) : String(p.intensity ? p.intensity[k] : 2);
          sel.addEventListener("change", () => bodyDrafts.set(dk, sel.value));
          return sel;
        });
        const speedKey = draftKey("intensity.recovery_speed");
        const speed = el("select", { "aria-label": "회복 속도" }, ...BODY_SPEED.map(([v, t]) => el("option", { value: v }, t)));
        speed.value = bodyDrafts.has(speedKey) ? bodyDrafts.get(speedKey) : String((p.intensity && p.intensity.recovery_speed) || 2);
        speed.addEventListener("change", () => bodyDrafts.set(speedKey, speed.value));
        const shown = p.traits || {}, src = p.sources || {};
        const traitSels = BODY_TRAITS.map(([k, label, opts]) => {
          const sel = el("select", { "aria-label": label }, ...opts.map(([v, t]) => el("option", { value: v }, t)));
          const dk = draftKey("traits." + k);
          sel.value = bodyDrafts.has(dk) ? bodyDrafts.get(dk) : shown[k] || "";
          sel.addEventListener("change", () => bodyDrafts.set(dk, sel.value));
          return sel;
        });
        // a field with where Go read it from, and a reset where it was set here (1.8 ⑫)
        const reset = (k) => {
          // a gestation reset also drops the custom-entry choice, so the default comes back on the slider
          const keys = [k, "intensity." + k, "traits." + k, ...(k === "gestation_days" ? ["gestation_custom"] : [])].map(draftKey);
          return write(slot, async () => {
            const before = keys.map((d) => bodyDrafts.get(d));
            const r = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, spec: p.spec, reset: [k] }) });
            // a value typed while the reset was sent stays as typed
            if (r.ok) keys.forEach((d, i) => { if (bodyDrafts.get(d) === before[i]) bodyDrafts.delete(d); });
            return r;
          }, "되돌렸어요.", keys);
        };
        let headerAction = null;
        if (!p.excluded) {
          const exclude = () => write(slot, async () => {
            const key = draftKey("traits.tracking"), before = bodyDrafts.get(key);
            const r = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, spec: p.spec, traits: { tracking: "off" }, changed: ["tracking"] }) });
            if (r.ok && bodyDrafts.get(key) === before) bodyDrafts.delete(key);
            return r;
          }, "추적에서 제외했어요.", [draftKey("traits.tracking")]);
          headerAction = sbtn("추적에서 제외", exclude);
        } else if (shown.tracking === "off") {
          headerAction = sbtn("자동 추적으로 되돌리기", () => reset("tracking"));
        }
        const resetBtn = (k, label) => src[k] === "manual" ? el("button", { type: "button", class: "ac2-sbtn", "aria-label": label + " 초기화", on: { click: () => reset(k) } }, "초기화") : null;
        const field = (k, label, control) => el("label", { class: "ac2-field" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), control, resetBtn(k, label));
        const saveSpec = () => {
          const spec = { can_conceive: conceive.checked, cycle_enabled: cycleOn.checked };
          const intensity = {}, traits = {};
          const chosen = levels.map((sel) => sel.value);
          BODY_INTENSITY.forEach(([k], i) => { intensity[k] = Number(chosen[i]); });
          const chosenSpeed = speed.value;
          intensity.recovery_speed = Number(chosenSpeed);
          const sent = BODY_SPEC.map((_, i) => inputs[i].value);
          // an emptied field would become 0 in Number(""); ask for it instead of sending it
          const missing = BODY_SPEC.findIndex((_, i) => String(sent[i]).trim() === "" || !Number.isFinite(Number(sent[i])));
          if (missing >= 0) { note.show(BODY_SPEC[missing][1] + " 값을 입력해 주세요.", false); return; }
          // the custom-entry choice is a draft too: once saved, the saved value decides the mode
          const customKey = draftKey("gestation_custom"), beforeCustom = bodyDrafts.get(customKey);
          BODY_SPEC.forEach(([k], i) => { spec[k] = Number(sent[i]); });
          const picked = traitSels.map((sel) => sel.value);
          BODY_TRAITS.forEach(([k], i) => { traits[k] = picked[i]; });
          // only the fields edited here are pinned in Go; the others stay as read
          // a child not tracked has no intensity: none is sent or invented (S6 #3)
          const was = { ...p.spec, ...p.intensity };
          if (!was.recovery_speed) was.recovery_speed = 2;
          const changed = [...Object.keys(spec), ...(p.intensity ? Object.keys(intensity) : [])].filter((k) => (k in spec ? spec[k] : intensity[k]) !== was[k])
            .concat(BODY_TRAITS.map(([k]) => k).filter((k) => traits[k] !== (shown[k] || "")));
          write(slot, async () => {
            const r = await bridge("/v2/body/person", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, spec, ...(p.intensity ? { intensity } : {}), traits, changed }) });
            // a value typed after these were sent stays as typed
            if (r.ok) BODY_SPEC.forEach(([k], i) => { if (bodyDrafts.get(draftKey(k)) === sent[i]) bodyDrafts.delete(draftKey(k)); });
            if (r.ok) for (const k of ["can_conceive", "cycle_enabled"]) {
              if (bodyDrafts.get(draftKey(k)) === spec[k]) bodyDrafts.delete(draftKey(k));
            }
            if (r.ok) BODY_INTENSITY.forEach(([k], i) => { if (bodyDrafts.get(draftKey("intensity." + k)) === chosen[i]) bodyDrafts.delete(draftKey("intensity." + k)); });
            if (r.ok && bodyDrafts.get(speedKey) === chosenSpeed) bodyDrafts.delete(speedKey);
            if (r.ok && bodyDrafts.get(customKey) === beforeCustom) bodyDrafts.delete(customKey);
            if (r.ok) BODY_TRAITS.forEach(([k], i) => { if (bodyDrafts.get(draftKey("traits." + k)) === picked[i]) bodyDrafts.delete(draftKey("traits." + k)); });
            return r;
          }, "설정을 저장했어요.", [...BODY_SPEC.map(([k]) => k), "can_conceive", "cycle_enabled", "gestation_custom",
            ...BODY_INTENSITY.map(([k]) => "intensity." + k), "intensity.recovery_speed", ...BODY_TRAITS.map(([k]) => "traits." + k)].map(draftKey));
        };
        const kind = el("select", { "aria-label": "기록할 일" }, ...["period_start", "pregnancy_confirmed", "pregnancy_ended", "recovery_started", "recovery_ended", "emergency_contraception"].map((k) => el("option", { value: k }, BODY_KIND[k])));
        const day = el("input", { type: "text", placeholder: "2026/01/02 또는 Day 12", "aria-label": "작중 날" });
        const kindKey = draftKey("record_kind"), dayKey = draftKey("record_day");
        if (bodyDrafts.has(kindKey)) kind.value = bodyDrafts.get(kindKey);
        if (bodyDrafts.has(dayKey)) day.value = bodyDrafts.get(dayKey);
        kind.addEventListener("change", () => bodyDrafts.set(kindKey, kind.value));
        day.addEventListener("input", () => bodyDrafts.set(dayKey, day.value));
        const record = () => write(slot, async () => {
          const sentKind = kind.value, sentDay = day.value;
          const r = await bridge("/v2/body/record", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, kind: sentKind, day: sentDay.trim() }) });
          if (r.ok) {
            if (bodyDrafts.get(kindKey) === sentKind) bodyDrafts.delete(kindKey);
            if (bodyDrafts.get(dayKey) === sentDay) bodyDrafts.delete(dayKey);
          }
          return r;
        }, "기록했어요.", [kindKey, dayKey]);
        let emptyState = "계산할 수 있는 상태가 아직 없어요(작중 날짜를 모르거나 꺼져 있음).";
        if (!p.state.lines.length && p.excluded) {
          const hasFacts = Array.isArray(p.facts) && p.facts.length > 0;
          const exclusion = shown.tracking === "off" ? "추적에서 제외되어 있어요." : "자동 추적 제외 대상이에요.";
          emptyState = exclusion + (hasFacts ? " 주기/자동 임신 추적과 몸 변화 경향에서는 빠지며, 기록된 사실과 그 진행 정보는 프롬프트에 남을 수 있어요." : " 주기/자동 임신 추적과 프롬프트 주입에 들어가지 않아요.");
        }
        const visual = bodyVisual(chatId, p, (day, dk, draft) => write(slot, async () => {
          const r = await bridge("/v2/body/record", { method: "POST", body: JSON.stringify({ chat_id: chatId, who: p.who, kind: "pregnancy_confirmed", day }) });
          if (r.ok && bodyDrafts.get(dk) === draft) bodyDrafts.delete(dk);
          return r;
        }, "임신 확인을 기록했어요. 이제 이야기 속 인물이 알게 된 사실로 다뤄요.", [dk]));
        // the wheel beside the pregnancy or recovery timeline, or beside the summary when there is none
        const toRecord = () => {
          kind.value = "period_start";
          kind.dispatchEvent(new Event("change"));
          try { recordCard.scrollIntoView({ block: "center" }); day.focus(); } catch (_) {}
        };
        let summary = visual && p.state.cycle_wheel && !pregnancyMode(p.state) ? bodyNextCard(p, toRecord) : bodySummaryCard(p, emptyState);
        if (visual && visual.children.length === 1) { visual.append(summary); summary = null; }
        // a level as a strip of pill buttons over the hidden select that keeps
        // the value: a pill sets the select, and any change of the select (a
        // pill, a redraw from a draft) marks the pill that matches
        const pills = (sel, opts, label) => {
          const btns = opts.map(([v, t]) => {
            const b = el("button", { type: "button", class: "ac2-lvl-btn", "aria-pressed": String(sel.value === v), title: label + ": " + t }, t);
            b.addEventListener("click", () => { sel.value = v; sel.dispatchEvent(new Event("change")); });
            return b;
          });
          sel.addEventListener("change", () => btns.forEach((b, i) => b.setAttribute("aria-pressed", String(opts[i][0] === sel.value))));
          sel.hidden = true;
          return el("div", { class: "ac2-lvl-group", role: "group" }, ...btns);
        };
        const lvlRow = (k, label, sel, opts) => el("div", { class: "ac2-lvl-row" },
          el("div", { class: "ac2-lvl-head" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), resetBtn(k, label)),
          pills(sel, opts, label), sel);
        const traitRow = (k, label, sel, opts) => el("div", { class: "ac2-trait-row" },
          el("div", { class: "ac2-lvl-head" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), resetBtn(k, label)),
          pills(sel, opts, label), sel);
        const specAt = (k) => BODY_SPEC.findIndex(([x]) => x === k);
        const core = ["cycle_days", "period_days"];
        // a number as a slider over the hidden number input that keeps the
        // value (and the draft): the slider writes the input, and any input
        // change (the slider, a coupled field) redraws the slider and readout.
        // A saved value outside the usual range widens the slider, never clamped.
        const rangeCtl = {};
        const sliderField = (k, label, input, cfg) => {
          const now = Number(input.value), known = input.value !== "" && Number.isFinite(now);
          const lo = cfg.strict || !known ? cfg.min : Math.min(cfg.min, now), hi = cfg.strict || !known ? cfg.max : Math.max(cfg.max, now);
          const range = el("input", { type: "range", min: String(lo), max: String(hi), step: String(cfg.step), "aria-label": label + " 슬라이더" });
          range.value = String(known ? Math.min(hi, Math.max(lo, now)) : cfg.fallback);
          const readout = el("span", { class: "ac2-range-val" });
          const ticks = el("div", { class: "ac2-range-ticks", "aria-hidden": "true" }, ...(cfg.ticks || [cfg.fmt(lo), cfg.fmt(hi)]).map((t) => el("span", {}, t)));
          const sync = () => {
            const v = Number(input.value), ok = input.value !== "" && Number.isFinite(v);
            readout.textContent = ok ? cfg.fmt(v) : "-";
            if (!ok) return;
            if (!cfg.strict) {
              const wasMin = range.min, wasMax = range.max;
              if (v < Number(range.min)) range.min = String(v);
              if (v > Number(range.max)) range.max = String(v);
              // the end labels follow a slider that widened
              if (!cfg.ticks && (range.min !== wasMin || range.max !== wasMax)) {
                ticks.children[0].replaceChildren(cfg.fmt(Number(range.min)));
                ticks.children[ticks.children.length - 1].replaceChildren(cfg.fmt(Number(range.max)));
              }
            }
            if (v >= Number(range.min) && v <= Number(range.max)) range.value = String(v);
          };
          range.addEventListener("input", () => { input.value = range.value; input.dispatchEvent(new Event("input")); });
          // an emptied field is not 0: it moves nothing coupled to it
          input.addEventListener("input", () => { sync(); if (cfg.onChange && input.value !== "" && Number.isFinite(Number(input.value))) cfg.onChange(Number(input.value)); });
          input.hidden = true;
          sync();
          rangeCtl[k] = { range, input, ticks };
          return el("div", { class: "ac2-range" },
            el("div", { class: "ac2-range-head" }, el("span", { class: "ac2-help" }, label + (src[k] ? ", " + bodySource(src[k]) : "")), readout, resetBtn(k, label)),
            range, ticks, input, ...(cfg.extra || []));
        };
        const days = (v) => v + "일";
        const pct = (v) => Math.round(v * 100) + "% (" + v.toFixed(2) + ")";
        // luteal min and max stay min <= max: dragging one past the other moves the other
        const follow = (other, keep) => (v) => {
          const o = inputs[specAt(other)];
          if (o && Number.isFinite(v) && o.value !== "" && keep(v, Number(o.value))) { o.value = String(v); o.dispatchEvent(new Event("input")); }
        };
        const GEST_LO = 240, GEST_HI = 290, GEST_BASE = 266;
        const gestIn = inputs[specAt("gestation_days")];
        const gestOut = (v) => !(Number.isFinite(v) && v >= GEST_LO && v <= GEST_HI);
        const gestKey = draftKey("gestation_custom");
        const gestToggle = el("input", { type: "checkbox", class: "ac2-check", "aria-label": "직접 입력 (특수 종족)" });
        const gestHelp = el("div", { class: "ac2-help" }, "판타지/이종족 설정(예: 30일, 500일)에만 직접 입력하세요.");
        const gestMode = () => {
          const custom = gestToggle.checked, ctl = rangeCtl.gestation_days;
          if (!ctl) return;
          ctl.range.hidden = custom; ctl.range.disabled = custom; ctl.ticks.hidden = custom;
          gestIn.hidden = !custom; gestHelp.hidden = !custom;
        };
        gestToggle.addEventListener("change", () => {
          bodyDrafts.set(gestKey, gestToggle.checked);
          if (!gestToggle.checked) {
            const v = Number(gestIn.value);
            const back = gestIn.value === "" || !Number.isFinite(v) ? GEST_BASE : Math.round(Math.min(GEST_HI, Math.max(GEST_LO, v)));
            if (String(back) !== gestIn.value) { gestIn.value = String(back); gestIn.dispatchEvent(new Event("input")); }
          }
          gestMode();
        });
        const SLIDERS = {
          variation_days: { min: 0, max: 10, step: 1, fallback: 0, fmt: (v) => "±" + v + "일" },
          luteal_min_days: { min: 5, max: 20, step: 1, fallback: 10, fmt: days, onChange: follow("luteal_max_days", (v, o) => v > o) },
          luteal_max_days: { min: 5, max: 24, step: 1, fallback: 16, fmt: days, onChange: follow("luteal_min_days", (v, o) => v < o) },
          viability: { min: 0, max: 1, step: 0.05, fallback: 0, fmt: pct },
          peak: { min: 0, max: 1, step: 0.05, fallback: 0, fmt: pct },
          gestation_days: { min: GEST_LO, max: GEST_HI, step: 1, fallback: GEST_BASE, strict: true, ticks: [GEST_LO + "일", "기본 " + GEST_BASE + "일", GEST_HI + "일"],
            fmt: (v) => v + "일 (약 " + (v / 7).toFixed(1).replace(/\.0$/, "") + "주)",
            extra: [el("label", { class: "ac2-range-custom" }, gestToggle, "직접 입력 (특수 종족)"), gestHelp] },
        };
        if (gestIn) {
          gestIn.setAttribute("min", "1");
          gestIn.setAttribute("step", "1");
          gestToggle.checked = gestOut(Number(gestIn.value)) || bodyDrafts.get(gestKey) === true;
        }
        const trackAt = BODY_TRAITS.findIndex(([x]) => x === "tracking");
        const levelOpts = BODY_LEVEL.map((t, i) => [String(i), t]);
        const speedOpts = BODY_SPEED.slice().reverse(); // slow to fast, as read left to right
        const detailFields = BODY_SPEC.map(([k, label], i) => core.includes(k) ? null : SLIDERS[k] ? sliderField(k, label, inputs[i], SLIDERS[k]) : field(k, label, inputs[i]));
        gestMode();
        const settingsCard = el("section", { class: "ac2-box" },
          el("div", { class: "ac2-label" }, p.name + " 주기 설정 및 증상 강도"),
          el("div", { class: "ac2-body-core" }, ...core.map((k) => { const i = specAt(k); return field(k, BODY_SPEC[i][1], inputs[i]); }),
            trackAt >= 0 ? field("tracking", BODY_TRAITS[trackAt][1], traitSels[trackAt]) : null,
            el("div", { class: "ac2-field" }, el("span", { class: "ac2-help" }, "임신과 주기"),
              el("div", { class: "ac2-acts" }, el("label", {}, conceive, " 임신 가능"), resetBtn("can_conceive", "임신 가능"), el("label", {}, cycleOn, " 주기 사용"), resetBtn("cycle_enabled", "주기 사용")))),
          p.intensity ? el("div", { class: "ac2-body-divider ac2-lvl-list" },
            el("div", { class: "ac2-help" }, "몸 변화의 세기 (처음에 무작위로 정해지고, 이야기에 나오면 그 값을 따라요)"),
            ...BODY_INTENSITY.map(([k, label], i) => lvlRow(k, label, levels[i], levelOpts)),
            lvlRow("recovery_speed", "회복 속도(임신이 끝난 뒤)", speed, speedOpts))
            : el("div", { class: "ac2-help" }, "추적을 켜면 몸 변화 세기가 정해져요."),
          el("details", { class: "ac2-ver" }, el("summary", {}, "세부 설정 (황체기, 확률, 체질 등)"),
            el("div", { class: "ac2-body-sliders" }, ...detailFields),
            el("div", { class: "ac2-help" }, "체질(기본이면 이야기에 나온 값이나 보통 값을 따라요)"),
            el("div", { class: "ac2-body-traits" }, ...BODY_TRAITS.map(([k, label, opts], i) => k === "tracking" ? null : traitRow(k, label, traitSels[i], opts)))),
          el("div", { class: "ac2-acts", style: "justify-content:flex-end" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: saveSpec } }, "설정 저장")));
        const recordCard = el("section", { class: "ac2-box" },
          el("div", { class: "ac2-label" }, p.name + " 신체 사건 직접 기록"),
          el("div", { class: "ac2-body-rec" },
            el("label", { class: "ac2-field" }, el("span", { class: "ac2-help" }, "사건 유형"), kind),
            el("label", { class: "ac2-field" }, el("span", { class: "ac2-help" }, "작중 날짜"), day),
            el("div", { class: "ac2-acts" }, el("button", { type: "button", class: "ac2-btn ac2-primary", on: { click: record } }, "기록"))),
          el("div", { class: "ac2-body-divider" },
            el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-label" }, "최근 기록"), el("span", { class: "ac2-help" }, p.facts.length + "건")),
            p.facts.length ? facts : el("div", { class: "ac2-help" }, "아직 기록된 신체 사건이 없어요.")));
        return el("div", { class: "ac2-item" },
          el("div", { class: "ac2-top", style: "align-items:center" }, el("div", { class: "ac2-main ac2-title2" }, p.name), headerAction),
          p.also && p.also.length ? el("div", { class: "ac2-help" }, "같은 사람으로 읽은 이름: " + p.also.join(", ")) : null,
          visual, summary,
          el("div", { class: "ac2-body-cols" }, settingsCard, recordCard),
          slot);
      };
      // the picker: every tracked person as a chip; choosing one draws only
      // that person below (no new read, drafts kept by bodyDrafts)
      const detail = el("div", { class: "ac2-list" });
      const chips = el("div", { class: "ac2-person-chips", role: "group", "aria-label": "볼 인물" });
      const show = (p) => {
        selectedBodyPerson.set(chatId, p.who);
        for (const c of chips.children) c.setAttribute("aria-pressed", String(c.bodyWho === p.who));
        detail.replaceChildren(personCard(p));
      };
      chips.append(...v.people.map((p) => {
        const [status, tone] = bodyChipStatus(p);
        const c = el("button", { type: "button", class: "ac2-person-chip", "aria-pressed": String(p.who === active.who), "aria-label": p.name + ", " + status },
          el("span", {}, p.name), el("small", tone ? { "data-tone": tone } : {}, status));
        c.bodyWho = p.who;
        c.addEventListener("click", () => show(p));
        return c;
      }));
      list.append(el("section", { class: "ac2-box ac2-person-bar" },
        el("div", { class: "ac2-top", style: "align-items:center" }, el("h2", { class: "ac2-h2 ac2-main" }, "추적 인물 " + v.people.length + "명"),
          v.people.length > 1 ? el("span", { class: "ac2-help" }, "인물을 누르면 그 인물만 아래에 보여 줘요.") : null),
        chips), detail);
      detail.append(personCard(active));
    };
    box.append(el("div", { class: "ac2-top" }, el("div", { class: "ac2-main" }, el("h1", { class: "ac2-h1" }, "몸 상태"),
      el("span", { class: "ac2-help" }, "주기/임신 추적. 계산 값은 작중 모형이고, 인물이 아는 사실이 아니에요.")), sbtn("새로고침", load)), switches, tools, note.node, list);
    load();
    liveView(box, load);
    return box;
  }

