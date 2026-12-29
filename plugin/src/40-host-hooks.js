  // ---- hooks ----

  const onInput = async (content) => {
    const c = await coords();
    await record("input", { coords: c, content: textField(content, await captureText()) });
    return content;
  };

  // The backend chooses the memory of this request (step 7); it goes in as
  // one system message before the latest user message. Without an answer
  // (backend down, timeout, nothing chosen) the request goes on unchanged.
  // The backend's memory text opens with its title and the fingerprint of
  // the text after it; a request handed back to the hook again (the host
  // copies it across the sandbox) keeps one, not two. A message whose
  // fingerprint does not match is not this plugin's and is never taken out.
  const BLOCK_TITLE = "[Archive Center: records of earlier turns of this story | ";
  const GUIDE_TITLE = "[Archive Center: narrative guide | "; // the backend's narrative guide (E03)
  // 2.2: what goes out as text has the same first line every turn (a cache
  // plugin tells a card by its first line): the title without the
  // fingerprint. Such a message is this plugin's only when its body is one of
  // the last delivered here; the same words over another body are not.
  const stableTitle = (title) => title.slice(0, -3) + "]";
  // the part a PDF leaves out goes as text under a first line of its own, so
  // two of this plugin's messages never open alike
  const RETAINED_TITLE = "[Archive Center: records of earlier turns of this story (protected)]";
  const STABLE_TITLES = [stableTitle(BLOCK_TITLE), stableTitle(GUIDE_TITLE), RETAINED_TITLE];
  const EMPTY_PDF = "<pm-pdf>\n\n</pm-pdf>";
  // chat: what was last delivered in it, the last used last. A body
  // fingerprint for a text under a stable first line, "| " before it for one
  // that went with its fingerprint (a PDF's), EMPTY_PDF for the empty wrapper
  // (for a user message, isDelivered); a system message is known by the last
  // 64 bodies of any chat
  const recentDelivered = new Map(), recentBodies = new Set();
  const RECENT_DELIVERED_CHATS = 16, RECENT_DELIVERED_MAX = 16, RECENT_BODIES_MAX = 64;
  function rememberBody(h) {
    recentBodies.delete(h);
    recentBodies.add(h);
    if (recentBodies.size > RECENT_BODIES_MAX) recentBodies.delete(recentBodies.values().next().value);
  }
  function rememberDelivered(chat, key) {
    const own = recentDelivered.get(chat) || new Set();
    recentDelivered.delete(chat);
    recentDelivered.set(chat, own);
    own.delete(key);
    own.add(key);
    if (own.size > RECENT_DELIVERED_MAX) own.delete(own.values().next().value);
    if (recentDelivered.size > RECENT_DELIVERED_CHATS) recentDelivered.delete(recentDelivered.keys().next().value);
  }
  const wasDelivered = (key, chat) => (chat === undefined ? recentBodies.has(key) : !!recentDelivered.get(chat)?.has(key));
  // a text of the backend as it goes out in this chat; kept: the part that
  // stays text beside a PDF. The empty wrapper has no fingerprint: it is kept
  // for the chat only when it goes out as a user message, else the user's own
  // would be taken for it
  function deliveredText(text, chat, kept, role) {
    if (text === EMPTY_PDF) { if (role === "user") rememberDelivered(chat, EMPTY_PDF); return text; }
    const h = deliveredFingerprint(text);
    if (typeof h !== "string") return text;
    const nl = text.indexOf("\n");
    const title = [BLOCK_TITLE, GUIDE_TITLE].find((t) => text.startsWith(t));
    if (!title || text.slice(0, nl + 1).match(PDF_TOKEN)) { rememberDelivered(chat, "| " + h); return text; } // the marker finds its PDF
    rememberDelivered(chat, h);
    rememberBody(h);
    return (kept ? RETAINED_TITLE : stableTitle(title)) + text.slice(nl);
  }
  const pdfRequests = new Map();
  // a marked request whose body never came (the request failed or went
  // another way) is not kept: entries end after 10 minutes (let go when one
  // is kept or looked up), at most 32 kept; the last applied one too
  const PDF_REQUEST_TTL_MS = 10 * 60 * 1000;
  const PDF_REQUEST_MAX = 32;
  function prunePdfRequests(now) {
    for (const [k, v] of pdfRequests) if (!(now - v.at <= PDF_REQUEST_TTL_MS)) pdfRequests.delete(k);
    if (lastAppliedPDF && !(now - lastAppliedPDF.at <= PDF_REQUEST_TTL_MS)) lastAppliedPDF = null;
  }
  function keepPDFRequest(id, value) {
    const now = Date.now();
    prunePdfRequests(now);
    pdfRequests.set(id, { ...value, at: now });
    while (pdfRequests.size > PDF_REQUEST_MAX) pdfRequests.delete(pdfRequests.keys().next().value);
  }
  let lastAppliedPDF = null;
  let pdfSequence = 0;
  let pdfHook = null;
  const PDF_TOKEN = /(\[Archive Center: records of earlier turns of this story \| [0-9a-f]{16}) \| ac2-pdf:([a-z0-9-]+)(\]\n)/g;
  const deliveryText = (text) => text.replace(/[\u200B\u200C\u2060\uFEFF\u00AD]/g, "");
  // A user message (the 2.2 opt-in, or a cache plugin after this one made it
  // one) is this plugin's only when it went out in this very chat: the user
  // may have pasted such a text. Without a chat no user message is, and never
  // one the host marks as its chat's (removable) or that is one of the user's
  // own texts (own: the host's rows): this plugin's are neither.
  function isDelivered(m, chat, own) {
    if (!m || typeof m.content !== "string") return false;
    if (m.role === "system") return deliveredFingerprint(m.content);
    if (m.role !== "user" || chat === undefined || m.removable === true) return false;
    const h = deliveredFingerprint(m.content, chat);
    if (!h) return false;
    const text = deliveryText(m.content).trim();
    return (own || []).some((t) => deliveryText(t).trim() === text) ? false : h;
  }
  // the user messages of the request's last user turn (after the reply before
  // it; an assistant prefill at the end does not end it), without this
  // plugin's own
  function turnUsers(messages, chat, own) {
    const user = (m) => !!m && m.role === "user" && !isDelivered(m, chat, own);
    let i = messages.length - 1;
    while (i >= 0 && !user(messages[i])) i--;
    const turn = [];
    for (; i >= 0 && !(messages[i] && messages[i].role === "assistant"); i--) if (user(messages[i])) turn.unshift(i);
    return turn;
  }
  // where this turn's input is (-1: no user message). Only in the last user
  // turn: the message that is the host's own row (hostInput), else one that
  // holds it, else the last the host marks as a chat message (removable; one
  // put in by a preset or another plugin is not), else the last
  function inputAt(messages, hostInput, chat, rows) {
    const turn = turnUsers(messages, chat, rows).reverse();
    const own = typeof hostInput === "string" ? deliveryText(hostInput).trim() : "";
    const text = (i) => (typeof messages[i].content === "string" ? deliveryText(messages[i].content) : "");
    return (own ? turn.find((i) => text(i).trim() === own) ?? turn.find((i) => text(i).includes(own)) : undefined)
      ?? turn.find((i) => messages[i].removable === true) ?? turn[0] ?? -1;
  }
  // A host regex may put invisible characters into the message: they are
  // ignored in its title line and wrapper, while the text after the title is
  // checked as it is first (it may hold invisible characters of its own) and
  // only then without them.
  // With a chat (a user message) only what went out in it, in that form, is
  // this plugin's; without one a true fingerprint is enough.
  function deliveredFingerprint(text, chat) {
    if (deliveryText(text) === EMPTY_PDF) return chat === undefined || wasDelivered(EMPTY_PDF, chat);
    const open = text.indexOf("\n"), close = text.lastIndexOf("\n");
    if (open >= 0 && close > open && deliveryText(text.slice(0, open)) === "<pm-pdf>" && deliveryText(text.slice(close + 1)) === "</pm-pdf>") text = text.slice(open + 1, close);
    const nl = text.indexOf("\n");
    if (nl < 0) return false;
    const header = deliveryText(text.slice(0, nl));
    if (STABLE_TITLES.includes(header)) {
      const own = [text.slice(nl + 1), deliveryText(text.slice(nl + 1))].map((s) => fingerprint(s).h).find((h) => wasDelivered(h, chat));
      return own || false;
    }
    const title = header.startsWith(BLOCK_TITLE) ? BLOCK_TITLE : header.startsWith(GUIDE_TITLE) ? GUIDE_TITLE : "";
    if (!title || !header.endsWith("]")) return false;
    // its fingerprint (truthy) when it is this plugin's message
    const h = header.slice(title.length, -1).replace(/ \| ac2-pdf:[a-z0-9-]+$/, "");
    const body = text.slice(nl + 1);
    if (chat !== undefined && !wasDelivered("| " + h, chat)) return false;
    if (fingerprint(body).h === h) return h;
    return fingerprint(deliveryText(body)).h === h ? h : false;
  }

  // Only the provider body exposes the final parts (Google, or OpenAI-compatible
  // for llm_gateway_pdf). The header token
  // correlates it without using a chat/turn identity or the latest request.
  const PDF_ROUTES = new Set(["gemini_base", "gemini_base_stream", "openai_basic", "openai_streaming"]);
  // The provider each chat's last main request went to, by the tag of its body
  // (none = not known). The hook has no request ID: a body or a usage is a
  // main request's only while no other request of the host is on its way.
  // awaitingOutputByChat: the chat's main requests whose output did not come,
  // the oldest first; one sent meanwhile is a retry, maybe to another model, so
  // the provider is not told for it. open: the requests that went and whose
  // answer did not come yet, two of one chat too. An answer ends one of them.
  // afterEnded: its afterRequest came (a stream may have none), its output not yet. A
  // request whose end is never told (a failed or stopped one) is let go after
  // 3 minutes.
  const PROVIDER_TAGS = { anthropic: "claude", gemini: "gemini", openai: "openai" };
  const tagProvider = (type) => PROVIDER_TAGS[String(type).split("_")[0]] || "";
  const HOST_REQUEST_MS = 3 * 60 * 1000;
  const PROVIDER_CHATS = 16;
  const hostBody = { providerByChat: new Map(), awaitingOutputByChat: new Map(), open: [],
    get mainInflight() { return this.open.filter((r) => !r.aux).length; },
    get auxInflight() { return this.open.filter((r) => r.aux).length; },
    // the one chat with a main request on its way ("" = none, or several)
    get activeChat() { const chats = new Set(this.open.filter((r) => !r.aux).map((r) => r.sent.chat)); return chats.size === 1 ? [...chats][0] : ""; } };
  // the chat used last kept last; tells the chat let go for it
  function keepOfChat(map, chat, value) {
    map.delete(chat);
    map.set(chat, value);
    if (map.size <= PROVIDER_CHATS) return undefined;
    const oldest = map.keys().next().value;
    map.delete(oldest);
    return oldest;
  }
  function hostOverlaps() {
    const now = Date.now();
    hostBody.open = hostBody.open.filter((r) => now - r.at <= HOST_REQUEST_MS);
    for (const [chat, waited] of hostBody.awaitingOutputByChat) {
      const left = waited.filter((r) => now - r.at <= HOST_REQUEST_MS);
      if (left.length === waited.length) continue;
      hostBody.providerByChat.delete(chat); // how the one let go ended is not known
      if (left.length) hostBody.awaitingOutputByChat.set(chat, left);
      else hostBody.awaitingOutputByChat.delete(chat);
    }
    return hostBody.auxInflight > 0 || hostBody.mainInflight > 1;
  }
  function hostRequestGoes(type, sent) {
    hostOverlaps(); // one let go in time does not compete with this one
    const aux = !isMainType(type);
    // the chat's request before it may still be on its way: it stays, so
    // neither's body or answer is taken for the other's
    const request = { aux, type: requestType(type), sent, at: Date.now(), bodySeen: false, afterEnded: false };
    hostBody.open.push(request);
    if (!aux && sent.chat) {
      const list = [...(hostBody.awaitingOutputByChat.get(sent.chat) || []), request];
      const gone = keepOfChat(hostBody.awaitingOutputByChat, sent.chat, list);
      if (gone !== undefined) hostBody.providerByChat.delete(gone);
      // the next output may be either's, also when the one before had its afterRequest
      if (list.length > 1) for (const r of list) r.sent.mixed = true;
    }
    if (hostOverlaps()) for (const r of hostBody.open) r.sent.mixed = true; // no usage is told as theirs
  }
  // an answer came: chat is the output's, undefined when it is not told (an
  // afterRequest). It ends one request; a main one whose chat is not told only
  // when it is the only one, and its output is still waited for
  function hostRequestEnds(aux, type, chat) {
    const mains = hostBody.open.filter((r) => !r.aux);
    const ended = aux ? hostBody.open.find((r) => r.aux && r.type === type)
      : chat != null ? mains.filter((r) => r.sent.chat === String(chat)).pop() : mains.length === 1 ? mains[0] : undefined;
    if (!ended) return;
    if (!aux && chat == null) ended.afterEnded = true;
    hostBody.open = hostBody.open.filter((r) => r !== ended);
  }
  // a chat's main request ended with an output (chat not told: the only one
  // waited for): its provider holds for the next one, if its body was seen.
  // It is the newest one if its body was seen and no afterRequest came (a
  // streamed reply; a script's own call before it ended in afterRequest and has
  // no output), else the newest one whose afterRequest came, else the newest: a
  // stopped or failed one has neither event, so it stays the oldest and is let
  // go in time. That very request ends, no other of the chat, and is given
  // back. ambiguous: the newest one was taken while one whose afterRequest came
  // still waited, so the output may be that one's: neither usage nor provider is
  // told of it. Null: none was waited for
  function hostOutputCame(chat) {
    const waited = hostBody.awaitingOutputByChat;
    const key = chat != null ? String(chat) : waited.size === 1 ? waited.keys().next().value : undefined;
    const list = waited.get(key) || [];
    const last = list[list.length - 1];
    const request = last && !last.afterEnded && last.bodySeen ? last
      : list.filter((r) => r.afterEnded).pop() || last;
    if (!request) return null;
    const competing = request === last && !last.afterEnded && last.bodySeen && list.some((r) => r !== request && r.afterEnded);
    if (competing) {
      request.sent.mixed = true;
      // the output may be the earlier one's, `request` still on its way for its
      // own 3 minutes: the one left waiting is kept as long, once only (else
      // later turns would keep it for ever)
      const other = list.filter((r) => r !== request && r.afterEnded && !r.stretched).pop();
      if (other && request.at > other.at) { other.at = request.at; other.stretched = true; }
    }
    const left = list.filter((r) => r !== request);
    if (left.length) waited.set(key, left);
    else waited.delete(key);
    hostBody.open = hostBody.open.filter((r) => r !== request);
    if (competing || !request.bodySeen) hostBody.providerByChat.delete(key);
    return { request, ambiguous: competing };
  }
  function seeBody(type) {
    const overlaps = hostOverlaps() || !!relay.inflight, provider = tagProvider(type);
    const mains = hostBody.open.filter((r) => !r.aux), waiting = mains.filter((r) => !r.bodySeen);
    if (overlaps || waiting.length !== 1) { // whose body it is, is not known
      // so none's counts as seen. It may be the main one's: another provider
      // than the one seen before makes that one doubtful
      for (const r of mains) if (hostBody.providerByChat.get(r.sent.chat) !== provider) hostBody.providerByChat.delete(r.sent.chat);
      return null;
    }
    waiting[0].bodySeen = true;
    const sent = waiting[0].sent;
    // while another request of the chat is waited for, the next output may be its
    const waited = sent.chat ? hostBody.awaitingOutputByChat.get(sent.chat) : null;
    if (provider && sent.chat && !(waited && waited.length > 1)) keepOfChat(hostBody.providerByChat, sent.chat, provider);
    else hostBody.providerByChat.delete(sent.chat);
    return sent;
  }
  // 2.2: which part of the request as it really went differs from the chat's
  // request before it. Only read: the body is neither changed nor kept, each
  // region (a message, or its piece) leaves its part, the size up to it and
  // the fingerprint of all of it so far, in memory, at most 256 of them, for
  // the last 16 chats. Any other route is not looked into.
  const WIRE_ROUTES = new Set(["anthropic_http", "anthropic_streaming", "openai_basic", "openai_streaming", "openai_response_api", "openai_response_api_streaming", "gemini_base", "gemini_base_stream"]);
  const WIRE_CHATS = 16;
  const WIRE_MARKS = 256;
  const wires = new Map(); // chat: { provider, marks: [{ at, kind, sum, h }], total, diff }
  // of a longer request: the first 64 regions, the last 128 and some between
  function wireMarks(rows) {
    if (rows.length <= WIRE_MARKS) return rows;
    const end = rows.length - 128, step = Math.ceil((end - 64) / 64);
    return rows.filter((r, i) => i < 64 || i >= end || (i - 64) % step === 0);
  }
  const OWN_OPENING = /^\s*(<pm-pdf>\s*)?\[Archive Center: (records of earlier turns of this story|narrative guide)/;
  function wireRows(value, texts) {
    const part = (p) => (typeof p === "string" ? p : p && typeof p.text === "string" ? p.text : JSON.stringify(p) || "");
    const textOf = (v) => (v == null ? "" : Array.isArray(v) ? v.map(part).join("\n") : part(v));
    const messages = [];
    const head = value.system ?? value.instructions ?? (value.systemInstruction ?? value.system_instruction)?.parts;
    if (head != null) messages.push({ role: "system", text: textOf(head) });
    const list = [value.messages, value.contents, value.input].find((x) => Array.isArray(x)) || (typeof value.input === "string" ? [{ role: "user", content: value.input }] : []);
    for (const m of list) if (m) messages.push({ role: String(m.role || m.type || ""), text: textOf(m.content ?? m.parts ?? m) });
    // a message as [is it this plugin's, text] pieces: the host may join them
    for (const m of messages) {
      m.pieces = OWN_OPENING.test(m.text) && !texts.some((t) => m.text.includes(t)) ? [[true, m.text]] : [[false, m.text]];
      for (const t of texts) if (t) m.pieces = m.pieces.flatMap(([own, s]) => {
        const i = own ? -1 : s.indexOf(t);
        return i < 0 ? [[own, s]] : [[false, s.slice(0, i)], [true, t], [false, s.slice(i + t.length)]];
      });
      m.pieces = m.pieces.filter(([, s]) => s.trim());
    }
    let leading = 0;
    while (leading < messages.length && /^(system|developer)$/.test(messages[leading].role)) leading++;
    let input = messages.length - 1;
    while (input >= leading && !(messages[input].role === "user" && messages[input].pieces.some(([own]) => !own))) input--;
    if (input < leading) input = messages.length;
    let sum = 0, h = "";
    return messages.flatMap((m, i) => m.pieces.map(([own, s]) => ({
      kind: own ? "ac2_memory" : i < leading ? "leading_system" : i < input ? "history_prefix" : "tail_or_input",
      sum: sum += utf8Bytes(s), h: h = fingerprint(h + "\n" + m.role + "\n" + s).h }))).map((r, at) => ({ at, ...r }));
  }
  function seeWire(body, type, sent, texts) {
    if (!WIRE_ROUTES.has(type) || !sent.chat) return;
    const value = typeof body === "string" ? JSON.parse(body) : body;
    if (!value || typeof value !== "object") return;
    const rows = wireRows(value, texts), provider = tagProvider(type);
    if (!rows.length) return;
    const total = rows[rows.length - 1].sum;
    const before = wires.get(sent.chat);
    let diff = null;
    if (before && before.provider === provider) {
      // the last kept place up to which the two are the same
      let i = 0;
      while (i < before.marks.length && rows[before.marks[i].at]?.h === before.marks[i].h) i++;
      const last = before.marks[i - 1];
      // the part the request before had where the two differ
      const at = before.marks[i] || rows[last ? last.at + 1 : 0];
      diff = { prefix_pct: total && last ? Math.round((1000 * last.sum) / total) / 10 : 0, first_diff_region: at ? at.kind : "", total_bytes: total, prev_bytes: before.total, provider };
    }
    wires.delete(sent.chat);
    wires.set(sent.chat, { provider, marks: wireMarks(rows), total, diff });
    if (wires.size > WIRE_CHATS) wires.delete(wires.keys().next().value);
  }
  // the PDF kept for a marker, null when there is none: such a marker may be
  // anyone's words and is never touched. Waiting or applied last (kept for a
  // raw retry), it is its own chat's only: with requests of another chat, of
  // several or of none on their way the marker has none either.
  function issuedPDF(id, activeChat) {
    if (!activeChat) return null;
    const pending = pdfRequests.get(id);
    if (pending) return pending.chat === activeChat ? pending : null;
    return lastAppliedPDF && lastAppliedPDF.id === id && lastAppliedPDF.chat === activeChat ? lastAppliedPDF.transport : null;
  }
  function onPDFBody(body, type) {
    if (String(type).startsWith("meta_")) {
      if (type === "meta_gemini" || type === "meta_gemini_stream") try { seeMetaUsage(body); } catch (e) { recordPluginError(e); }
      return body;
    }
    const sent = seeBody(String(type));
    // whose answer comes next: only this main request's own usage is read
    cacheMon.meta = sent && cacheMon.on && (type === "gemini_base" || type === "gemini_base_stream") ? { request: sent, delivery: cacheMon.sent && cacheMon.sent.request === sent ? cacheMon.sent.id : 0, usage: {} } : null;
    // the wire is read as it goes out, with the PDF in it
    const texts = sent ? [...sent.texts] : [];
    const out = withPDF(body, type, sent, texts);
    if (sent) try { seeWire(out, type, sent, texts); } catch (e) { recordPluginError(e); }
    return out;
  }
  // is the text in one of the body's texts. Only read; a body that cannot be
  // read holds none
  function bodyHoldsText(body, needle) {
    try {
      if (typeof body === "string") return body.includes(needle) || bodyHoldsText(JSON.parse(body), needle);
      const seen = new WeakSet(), left = [body];
      while (left.length) {
        const v = left.pop();
        if (typeof v === "string") { if (v.includes(needle)) return true; continue; }
        if (!v || typeof v !== "object" || ArrayBuffer.isView(v) || seen.has(v)) continue;
        seen.add(v);
        for (const key of Object.keys(v)) left.push(v[key]);
      }
    } catch (_) {}
    return false;
  }
  // the body with each marked text replaced by its PDF, or the very same body
  // when there is none; what is put in is added to texts
  function withPDF(body, type, sent, texts) {
    if (!PDF_ROUTES.has(type)) { // left exactly as it is
      // no PDF will be asked for, if this is the marked request's own body and
      // not one of another request
      const transport = sent && sent.pdf ? pdfRequests.get(sent.pdf) : null;
      if (transport && bodyHoldsText(body, transport.markedText)) pdfRequests.delete(sent.pdf);
      return body;
    }
    let value;
    try { value = JSON.parse(typeof body === "string" ? body : JSON.stringify(body)); }
    catch (_) { console.warn("[AC2] PDF body decode failed; text retained"); return body; }
    if (!value || typeof value !== "object") return body;
    const fields = [];
    const parts = (owner) => {
      if (!owner) return;
      if (typeof owner.parts === "string") fields.push([owner, "parts"]);
      else if (Array.isArray(owner.parts)) for (const part of owner.parts) if (part && typeof part.text === "string") fields.push([part, "text"]);
    };
    parts(value.systemInstruction);
    const contents = Array.isArray(value.contents) ? value.contents : [];
    for (const content of contents) parts(content);
    // E11 the OpenAI-compatible form (AC1's LLM Gateway PDF): messages whose
    // content is a text or a list of parts
    const messages = Array.isArray(value.messages) ? value.messages : [];
    for (const m of messages) {
      if (!m) continue;
      if (typeof m.content === "string") fields.push([m, "content"]);
      else if (Array.isArray(m.content)) for (const part of m.content) if (part && typeof part.text === "string") fields.push([part, "text"]);
    }
    const ids = new Set();
    const allFields = [];
    const collect = (node) => {
      if (!node || typeof node !== "object") return;
      for (const key of Object.keys(node)) {
        if (typeof node[key] === "string") {
          allFields.push([node, key]);
          for (const match of node[key].matchAll(PDF_TOKEN)) ids.add(match[2]);
        } else collect(node[key]);
      }
    };
    collect(value);
    prunePdfRequests(Date.now());
    // all looked up first: applying one takes the place of the last applied
    const activeChat = hostBody.activeChat;
    // and only with its whole marked text there: the token alone is just words
    const issued = [...ids].map((id) => [id, issuedPDF(id, activeChat)])
      .filter(([, transport]) => transport && allFields.some(([owner, key]) => owner[key].includes(transport.markedText)));
    if (!issued.length) return body; // nothing of this plugin's: the host's own value
    const geminiRoute = type === "gemini_base" || type === "gemini_base_stream";
    const openaiRoute = type === "openai_basic" || type === "openai_streaming";
    for (const [id, transport] of issued) {
      pdfRequests.delete(id);
      const openai = transport.mode === "llm_gateway_pdf";
      const route = openai ? openaiRoute : geminiRoute;
      // the current user message, not one that holds only this plugin's texts
      const own = [transport.markedText, ...transport.texts].filter(Boolean);
      const ownOnly = (c) => {
        const held = openai ? c.content : c.parts, list = Array.isArray(held) ? held : [{ text: held }];
        return list.length > 0 && list.every((p) => {
          if (!p || typeof p.text !== "string" || !p.text.trim()) return false;
          return !!isDelivered({ role: "user", content: p.text }, transport.chat) || !own.reduce((s, t) => s.split(t).join(""), p.text).trim();
        });
      };
      const users = [...(openai ? messages : contents)].reverse().filter((c) => c && c.role === "user");
      const user = users.find((c) => !ownOnly(c)) || users[0];
      texts.push(transport.text); // where the text stays
      if (!route || !user) {
        console.warn("[AC2] PDF text retained:", !route ? "unsupported route" : "current user absent");
        for (const [owner, key] of allFields) owner[key] = owner[key].split(transport.markedText).join(transport.text);
        continue;
      }
      let found = false;
      const cleared = new Set();
      for (const [owner, key] of fields) {
        if (owner[key].includes(transport.markedText)) { owner[key] = owner[key].split(transport.markedText).join(""); found = true; if (!owner[key].trim()) cleared.add(owner); }
      }
      // a user message that held only the memory (2.2 opt-in) goes with it
      for (const [list, key] of [[contents, "parts"], [messages, "content"]]) for (let i = list.length - 1; i >= 0; i--) {
        const m = list[i];
        if (m && m !== user && m.role === "user" && (cleared.has(m) || Array.isArray(m[key]) && m[key].length && m[key].every((p) => cleared.has(p)))) list.splice(i, 1);
      }
      if (!found) {
        console.warn("[AC2] PDF text retained: selected text absent");
        for (const [owner, key] of allFields) owner[key] = owner[key].split(transport.markedText).join(transport.text);
        continue;
      }
      if (openai) {
        const fileData = "data:application/pdf;base64," + transport.pdf_base64;
        if (typeof user.content === "string") user.content = [{ type: "text", text: user.content }];
        if (!Array.isArray(user.content)) user.content = [];
        user.content = user.content.filter((p) => !(p && p.type === "file" && p.file && p.file.file_data === fileData));
        user.content.push({ type: "file", file: { filename: "archive-center-memory.pdf", file_data: fileData } });
      } else {
        if (typeof user.parts === "string") user.parts = [{ text: user.parts }];
        if (!Array.isArray(user.parts)) user.parts = [];
        user.parts = user.parts.filter((p) => !(p && p.inlineData && p.inlineData.mimeType === "application/pdf" && p.inlineData.data === transport.pdf_base64));
        user.parts.push({ inlineData: { mimeType: "application/pdf", data: transport.pdf_base64 } });
      }
      texts.push(JSON.stringify((openai ? user.content : user.parts).at(-1)));
      // Body callbacks have no request ID. Keep only the last applied exact
      // marker for raw-body retries, independently of completed-turn identity.
      lastAppliedPDF = { id, chat: transport.chat, transport, at: Date.now() };
      console.info("[AC2] PDF transport", { mode: transport.mode, status: "applied", page_count: transport.page_count, pdf_bytes: transport.pdf_bytes, pdf_sha256: transport.pdf_sha256 });
    }
    return typeof body === "string" ? JSON.stringify(value) : value;
  }

  // The unsent observations up to ev, as one batch within the send limits
  // (null when ev was sent already or they do not fit one batch).
  function unsentThrough(ev) {
    const at = ev ? queue.findIndex((e) => eventId(e) === eventId(ev)) : -1;
    if (at < 0 || at >= BATCH_EVENTS) return null;
    const events = queue.slice(0, at + 1);
    const batch = { contract: CONTRACT, plugin_version: PLUGIN_VERSION, ...bootOf(events), dropped_before: 0, events: [] };
    let bytes = utf8Bytes(JSON.stringify(batch)); // the batch around the events, as flush counts it
    for (let i = 0; i < events.length; i++) {
      bytes += utf8Bytes(JSON.stringify(events[i])) + (i ? 1 : 0);
      if (bytes > BATCH_BYTES) return null;
    }
    batch.events = events;
    return batch;
  }
  // 2.0 M-34: what a memory request carries. When the unsent events up to ev
  // do not fit one batch, the oldest that fit go as the backlog and ev alone
  // as the current batch; the rest stay in the outbox, unacknowledged, for
  // /observe.
  function carriedWith(ev) {
    const all = unsentThrough(ev);
    const at = all || !ev ? -1 : queue.findIndex((e) => eventId(e) === eventId(ev));
    if (at < 0) return { observation: all, current: null };
    const head = (events) => ({ contract: CONTRACT, plugin_version: PLUGIN_VERSION, ...bootOf(events), dropped_before: 0, events });
    const backlog = [];
    let bytes = utf8Bytes(JSON.stringify({ ...head([]), active_boot_id: BOOT_ID })); // the batch around them, at most
    for (let i = 0; i < at && backlog.length < BATCH_EVENTS; i++) {
      bytes += eventBytes(queue[i]) + (i ? 1 : 0);
      if (bytes > BATCH_BYTES) break;
      backlog.push(queue[i]);
    }
    const alone = utf8Bytes(JSON.stringify(head([queue[at]]))) <= BATCH_BYTES;
    return { observation: backlog.length ? head(backlog) : null, current: alone ? head([queue[at]]) : null };
  }

  // The anchor marker the backend places memory after (its setting, told
  // with each delivery and by the budget tab); each message is sent as
  // whether it holds it, never as text (anchorNowSync, keepAnchor). Until told
  // once no message is marked and the backend's fallback applies.

  // each chat's last few input improvements applied here, newest last:
  // { from, to, result, at, back } (the improved message's place counted
  // from the request's start and from its end: a resent request keeps one
  // of them when messages are put at its start, by a request trigger, or at
  // its end, by a later plugin); for the last 50 chats a main request went
  // for (as the backend keeps its answers)
  const chatRewrites = new Map();
  // 2.0 M-104: as the backend reads the request type (ingest.MainRequestType):
  // missing, null, "" and "model" are the main model; any other value,
  // a non-string too, is an auxiliary request (sent as a string, so JSON
  // never turns it into null: NaN, a function)
  const isMainType = (t) => t == null || t === "" || t === "model";
  const requestType = (t) => (t == null ? null : typeof t === "string" ? t : "non_string:" + typeof t);
  // one cache point moved as the backend chose, on copies: the host's own
  // messages stay as they are, and a request that is not as told (a user
  // message's cache point, to a reply with none, both with text) is left alone:
  // the very same list comes back
  function shiftCachePoint(messages, shift) {
    const from = shift && messages[shift.from], to = shift && messages[shift.to];
    const other = (m) => m.cache_control || m.isCache;
    const hasText = (m) => typeof m.content === "string" && m.content.trim().length > 0;
    if (!from || from.role !== "user" || !hasText(from) || !from.cachePoint || other(from)) return messages;
    if (!to || to.role !== "assistant" || !hasText(to) || to.cachePoint || other(to)) return messages;
    const out = messages.slice();
    const { cachePoint, ...rest } = from;
    out[shift.from] = rest;
    out[shift.to] = { ...to, cachePoint: true };
    return out;
  }
  // where a reply prefill begins (the first assistant message after the last
  // user message, as the backend's PrefillStart); the end when there is none
  function prefillStart(messages) {
    let user = messages.length - 1;
    while (user >= 0 && !(messages[user] && messages[user].role === "user")) user--;
    const at = user < 0 ? -1 : messages.findIndex((m, i) => i > user && !!m && m.role === "assistant");
    return at < 0 ? messages.length : at;
  }
  // held: this plugin's input improvement the handed-back request holds,
  // with the message as it was before it ({ at, text, tag, entry });
  // hostInput: the host's own row of this turn (2.0 M-34)
  // sent: told the chat, the texts put in and the marker of the PDF this
  // request holds (onPDFBody)
  async function deliver(messages, chatId, shape, capture, ev, type, handedBack, held, hostInput, sent) {
    if (!Array.isArray(messages) || chatId === null || chatId === undefined) return messages;
    const sequence = ++cacheGuardSequence;
    const anchor = anchorNowSync(); // no await before the observations are carried (carry)
    // what was observed of the host, on the first message (older backends
    // leave these fields unread): nothing is sent that was not seen
    const chatKey = String(chatId);
    const L = cacheMon.byChat.get(chatKey); // this chat's own last answer
    const monitor = cacheMon.on && (!cacheMon.denied || !!cacheMon.latest?.meta);
    const wireDiff = wires.get(chatKey)?.diff;
    sent.chat = chatKey;
    const host = cacheMon.host || sent.host, provider = hostBody.providerByChat.get(chatKey);
    const seen = {
      ...(wireDiff ? { wire_diff: wireDiff } : {}),
      ...(host ? { host } : {}), ...(provider ? { provider } : {}),
      ...(monitor ? { cache_monitor: true } : {}),
      ...(monitor && L && typeof L.prompt === "number" ? { cache_usage: { ...(L.delivery ? { delivery_id: L.delivery } : {}), cached_input_tokens: L.cached ?? null, input_tokens: L.input ?? L.prompt,
        ...Object.fromEntries([["cache_write_tokens", L.cacheWrite], ["cache_write_ttl", L.cacheWriteTTL], ["output_tokens", L.output], ["reported_cost_usd", L.reportedCost], ["response_model", L.model], ["usage_format", L.kind]].filter(([, v]) => v !== undefined)) } } : {}),
    };
    // 2.0 M-17: the request as it was before this plugin's improvement,
    // for the backend to choose from (restored_payload)
    const restored = held ? messages.map((m, j) => (j === held.at ? { ...m, content: held.text } : m)) : null;
    const asked = inputAt(restored || messages, hostInput, chatKey, sent.rows);
    const at = asked < 0 ? messages.length : asked;
    const input = asked >= 0 && typeof (restored || messages)[asked].content === "string" ? (restored || messages)[asked].content : "";
    const wire = (list) => shape.map((m) => ({ ...(list !== messages && m.i === held.at ? fingerprint(held.text) : m.content), role: m.role, ...(capture && list[m.i] && typeof list[m.i].content === "string" ? { text: wellFormed(list[m.i].content) } : {}) }));
    let carried = carriedWith(ev);
    // the backend known to be unreachable: the request goes on at once
    // without memory (its observation stays in the outbox)
    const gate = offlineState();
    let res = null;
    if (gate === "probe") {
      const probe = await bridge("/version", { method: "GET", timeoutMs: OFFLINE_PROBE_MS });
      if (!probe.ok && !probe.status) { offlineWait(); res = { ...probe, offline: true }; }
    } else if (gate === "open") res = { ok: false, kind: "offline", offline: true };
    if (!res) carried = carriable(carried);
    const carriedDone = res ? () => {} : carry([carried.observation, carried.current]);
    if (!res) try { res = await bridge("/memory/inject", {
      method: "POST",
      timeoutMs: INJECT_TIMEOUT_MS,
      // this request's observation goes along, after the older ones still
      // unsent and in their order (the backend stores them in plugin order):
      // the backend applies them before choosing, so the choice reads the
      // chat as it is now
      // with text capture on, each message's text goes along: the backend
      // reads in it whether a recent turn's text reached the request whole
      // (a host regex can cut a reply on the way); it is not stored
      body: JSON.stringify({ chat_id: String(chatId), type: requestType(type) ?? "", input: capture ? wellFormed(input) : "", handed_back: handedBack || [],
        payload: wire(messages), ...(restored ? { restored_payload: wire(restored) } : {}),
        observation: carried.observation, ...(carried.current ? { current_observation: carried.current } : {}),
        ...(capture && typeof hostInput === "string" ? { current_input: wellFormed(hostInput) } : {}),
        // what this version does with an answer (2.2): the backend tells an
        // earlier one, which sends none of this, nothing it would not follow
        plugin_capabilities: { cache_point_shift: true, delivery_role: true, tail_index: true },
        placement_messages: messages.map((m, j) => ({ role: m && m.role, marker: !!anchor && !!m && typeof m.content === "string" && m.content.includes(anchor), cachePoint: m && m.cachePoint, cache_control: m && m.cache_control, isCache: m && m.isCache, ...(m && typeof m.content === "string" && m.content.trim() ? {} : { empty: true }), ...(j ? {} : seen) })) }),
    }); } finally { carriedDone(carriedSettled(res, carried)); }
    // 2.0 M-19: carried observations leave the outbox only when the backend
    // says it stored and applied them; otherwise /observe sends them again
    if (res.ok && res.json) {
      const acked = [];
      for (const [batch, ok] of [[carried.observation, res.json.observation_ack], [carried.current, res.json.current_observation_ack]]) {
        if (batch && ok === true) acked.push(...batch.events);
      }
      if (acked.length) {
        acknowledge(new Set(acked.map(eventId)), !!res.json.resend_text);
        if (deltaReady) keepBases(wireOf(acked, true).made); // they went whole
      }
    }
    // 2.0 M-17: the backend asks for this plugin's improvement taken out
    // before a new plan applies (a replay, reuse, keeps it)
    if (held && res.ok && res.json && res.json.reuse !== true && Array.isArray(res.json.restore_input_rewrites) && res.json.restore_input_rewrites.includes(held.tag)) {
      messages = restored;
      const own = chatRewrites.get(String(chatId));
      if (own) chatRewrites.set(String(chatId), own.filter((r) => r !== held.entry));
    }
    const aux = !isMainType(type);
    if (!aux) cacheMon.quietUntil = Date.now() + 180000;
    if (!aux) cacheMon.sent = res.ok && res.json && res.json.delivery_id > 0 ? { id: res.json.delivery_id, at: Date.now(), chat: chatKey, request: sent } : null;
    // the last main memory request that failed (shown in the status tab;
    // the HUD shows each chat's own), cleared by the next main one that
    // arrives (an auxiliary request's answer tells nothing of it)
    if (!aux) injectFailure = res.ok ? null : { chat: String(chatId), kind: res.kind, status: res.status, offline: !!res.offline, at: new Date().toISOString() };
    hudLink(chatId, res, aux);
    // the main request's cache guard (an estimate of where memory went
    // against the cache points; auxiliary requests have none of their own)
    if (res.ok && res.json && res.json.cache_guard && typeof res.json.cache_guard === "object" && !aux) {
      const chat = String(chatId);
      if ((chatCacheGuards.get(chat)?.sequence ?? 0) < sequence) {
        chatCacheGuards.delete(chat);
        chatCacheGuards.set(chat, { guard: res.json.cache_guard, sequence });
        if (chatCacheGuards.size > 50) chatCacheGuards.delete(chatCacheGuards.keys().next().value);
        cacheMonChanged();
      }
    }
    if (res.ok && res.json && typeof res.json.anchor === "string") keepAnchor(res.json.anchor);
    if (res.ok && res.json && res.json.resend_text) { forgetSent(); deltaBases.clear(); }
    const block = res.ok && res.json && typeof res.json.block === "string" ? res.json.block : "";
    const transport = res.ok && res.json && res.json.transport;
    if (transport) console.info("[AC2] memory transport", {
      mode: transport.mode, status: transport.status, original_sha256: transport.original_sha256,
      pdf_text_sha256: transport.pdf_text_sha256, pdf_sha256: transport.pdf_sha256,
      page_count: transport.page_count, pdf_bytes: transport.pdf_bytes, base64_chars: transport.base64_chars,
      cache_hit: transport.cache_hit,
    });
    // narrative support (E03): the backend's improved input replaces the
    // user's text in this request only (the chat is unchanged), and its guide
    // goes after the memory and, at the strong level, last
    const rw = res.ok && res.json && res.json.input_rewrite;
    const guide = (res.ok && res.json && res.json.guide) || {};
    // only this turn's user messages (after the reply before the last user;
    // trailing assistant prefills do not end the turn) are looked at, the
    // one that is the input itself first; a request handed back already holds
    // the improved text and is left as it is
    if (rw && typeof rw.from === "string" && rw.from && typeof rw.to === "string") {
      // where the host marks its chat messages, no other one is changed
      const users = turnUsers(messages, chatKey, sent.rows), marked = users.some((j) => messages[j].removable === true);
      const turn = users.filter((j) => typeof messages[j].content === "string" && (!marked || j === asked || messages[j].removable === true));
      // 2.0 M-17: the backend's span names the place when it still holds `from`
      const sp = rw.span && typeof rw.span === "object" ? rw.span : null;
      const spanAt = sp && turn.includes(sp.message_index) && Number.isInteger(sp.start_utf16) && messages[sp.message_index].content.slice(sp.start_utf16, sp.start_utf16 + rw.from.length) === rw.from ? sp.message_index : undefined;
      const i = spanAt ?? turn.find((j) => messages[j].content === rw.from) ?? turn.find((j) => j === asked && messages[j].content.includes(rw.from)) ?? [...turn].reverse().find((j) => messages[j].content.includes(rw.from));
      // already applied: the message to change holds `to` (when `to` is a part
      // of `from`, holding `from` is no sign of that). Another message with the
      // same words, a preset's own, tells nothing of it (2.2, M-115).
      const part = !!rw.to && rw.from.includes(rw.to);
      const applied = i !== undefined && deliveryText(messages[i].content).includes(deliveryText(rw.to)) && !(part && messages[i].content.includes(rw.from));
      // without the backend's place, two more signs that `i` is not the input:
      // a message is this plugin's own result, handed back; or it holds `from`
      // with invisible characters put in
      const unsure = spanAt === undefined && (turn.some((j) => !messages[j].content.includes(rw.from) && deliveryText(messages[j].content).includes(deliveryText(rw.from))) ||
        (chatRewrites.get(String(chatId)) || []).some((r) => r.from === rw.from && r.to === rw.to && turn.some((j) => deliveryText(messages[j].content) === deliveryText(r.result))));
      if (i !== undefined && !unsure && !applied) {
        const m = messages[i], k = i === spanAt ? sp.start_utf16 : m.content.lastIndexOf(rw.from);
        messages = messages.slice();
        messages[i] = { ...m, content: m.content.slice(0, k) + rw.to + m.content.slice(k + rw.from.length) };
        const own = chatRewrites.get(String(chatId)) || [];
        chatRewrites.delete(String(chatId));
        chatRewrites.set(String(chatId), [...own, { from: rw.from, to: rw.to, result: messages[i].content, at: i, back: messages.length - i, start: k }].slice(-4));
        if (chatRewrites.size > 50) chatRewrites.delete(chatRewrites.keys().next().value);
      }
    }
    // the backend's one moved cache point (2.2 opt-in): the places are of the
    // request as it was told, so before anything is put in
    const shift = res.ok && res.json && res.json.cache_point_shift, asTold = messages;
    messages = shiftCachePoint(messages, shift);
    const declined = !!shift && messages === asTold;
    // the role of every message put in: the backend's opt-in for PocketRisu
    // (2.2), "system" otherwise and with an older backend
    const role = res.ok && res.json && res.json.delivery_role === "user" ? "user" : "system";
    const put = (text, kept) => {
      const content = deliveredText(text, chatKey, kept, role);
      sent.texts.push(content);
      return { role, content };
    };
    // the empty PDF section goes too: the PDF provider reads it as "nothing
    // this turn", and would send its last PDF again without it
    const delegated = !!transport && transport.mode === "provider_manager_pdf" && transport.status === "delegated";
    let content = block;
    let retained = "";
    if (delegated) {
      content = "<pm-pdf>\n" + (transport.pdf_text || "") + "\n</pm-pdf>";
      retained = transport.retained_text || "";
    }
    else if (block && transport && (transport.mode === "google_pdf" || transport.mode === "llm_gateway_pdf")) {
      if (transport.status === "ready" && pdfHook) {
        const id = BOOT_ID + "-" + (++pdfSequence).toString(36);
        const text = transport.pdf_text;
        const nl = text.indexOf("\n");
        content = text.slice(0, nl - 1) + " | ac2-pdf:" + id + text.slice(nl - 1);
        retained = transport.retained_text || "";
        keepPDFRequest(id, { ...transport, text, markedText: content, chat: chatKey, texts: sent.texts });
        sent.pdf = id;
      } else if (transport.status !== "text_only") console.warn("[AC2] PDF text retained:", transport.error || "body hook unavailable");
    }
    const memory = [...(block || delegated ? [put(content), ...(retained ? [put(retained, true)] : [])] : []),
      ...(typeof guide.after_memory === "string" && guide.after_memory ? [put(guide.after_memory)] : [])];
    const tail = typeof guide.before_reply === "string" && guide.before_reply ? [put(guide.before_reply)] : [];
    if (!memory.length && !tail.length) return messages;
    // both places are of the request as it was told: the later one is filled
    // first, and at the same place the memory comes before the guide. An older
    // backend tells no place for the guide sent last: the request's end.
    // The backend's place counts on the shift it told: where that was not
    // applied the memory goes after the still cached message, not before it,
    // and never past a prefill.
    const index = declined && Number.isInteger(shift.from) && shift.from >= 0 ? Math.min(messages.length, shift.from + 1, prefillStart(messages))
      : res.json.placement ? res.json.placement.index : at;
    const last = Number.isInteger(res.json.tail_index) && res.json.tail_index >= 0 && res.json.tail_index <= messages.length ? res.json.tail_index : messages.length;
    const out = messages.slice();
    for (const [i, list] of last >= index ? [[last, tail], [index, memory]] : [[index, memory], [last, tail]]) out.splice(i, 0, ...list);
    return out;
  }

  const onBeforeRequest = async (messages, type) => {
    // the host sends a request again (a provider retry) with this plugin's
    // messages still in it: their fingerprints go to the backend
    const given = messages, found = new Map(); // message: its fingerprint
    const takeOut = (chat, own) => {
      if (!Array.isArray(messages)) return;
      const left = messages.filter((m) => {
        const h = isDelivered(m, chat, own);
        if (!h) return true;
        found.set(m, h);
        const header = deliveryText(m.content.slice(0, m.content.indexOf("\n") + 1));
        for (const match of header.matchAll(PDF_TOKEN)) pdfRequests.delete(match[2]);
        return false;
      });
      if (left.length < messages.length) messages = left;
    };
    takeOut(); // the system messages; a user message only once the chat is known
    const main = isMainType(type);
    // and with an input this plugin improved: the improvement's fingerprint goes too
    let ev = null;
    let chatId = null;
    let shape = [];
    let capture = false;
    let hostInput = null, held = null;
    const sent = { pdf: "", chat: "", host: "", texts: [], rows: [], mixed: false }; // rows: the host's own of this turn
    const seeShape = () => {
      shape = [];
      for (let i = 0; i < (messages || []).length; i++) {
        const m = messages[i] || {};
        // the prompt itself is not stored; its shape and fingerprints are enough here
        shape.push({ i, role: m.role, name: m.name ?? null, keys: Object.keys(m), content: fingerprint(m.content) });
      }
    };
    try {
      const c = await coords();
      const pending = { list: [], byKey: new Map() };
      capture = await captureText();
      let chat;
      let stored;
      try {
        chat = await api.getChatFromIndex(c.character_index, c.chat_index);
        stored = await snapshotFromChat(chat, pending, capture, c.character_index);
      } catch (e) { recordPluginError(e);
        stored = { error: String(e) };
      }
      chatId = chat ? chat.id ?? null : null;
      // 2.0 M-34: the host's own row of this turn (the user rows after the
      // last reply, as the backend reads its current input)
      const rows = chat && Array.isArray(chat.message) ? chat.message : [];
      const tail = [];
      for (let k = rows.length - 1; k >= 0 && rows[k] && rows[k].role === "user"; k--) if (typeof rows[k].data === "string" && rows[k].data.trim()) tail.unshift(rows[k].data);
      if (tail.length) hostInput = tail.join("\n");
      sent.rows = tail.length > 1 ? [...tail, hostInput] : tail;
      // known before anything is taken out: what the user wrote in this chat
      // stays, whatever it holds
      if (chatId !== null) takeOut(String(chatId), [...sent.rows, ...rows.filter((r) => r && r.role === "user" && typeof r.data === "string").map((r) => r.data)]);
      seeShape();
      // only PocketRisu's chats have these. Its model presets go past the
      // body hook, so no provider seen before is this request's
      if (chat && (typeof chat.useModelPreset === "boolean" || chat.modelBinding && typeof chat.modelBinding === "object")) sent.host = "PocketRisu";
      // nor is it when the chat's request before did not end with an output:
      // this one may be its retry with another model
      if (main && chatId !== null && (hostBody.awaitingOutputByChat.has(String(chatId)) || chat.useModelPreset === true)) hostBody.providerByChat.delete(String(chatId));
      hudChat = chatId;
      ev = await record("beforeRequest", {
        type: requestType(type),
        coords: c,
        payload: { is_array: Array.isArray(messages), length: (messages || []).length, messages: shape },
        stored_chat: stored,
      }, pending);
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] beforeRequest observe failed", e);
    }
    if (!shape.length) seeShape(); // the chat could not be read
    // the fingerprints in the order the request held them
    const handedBack = found.size ? given.map((m) => found.get(m)).filter((h) => typeof h === "string") : [];
    try {
      // and with this turn's input as this plugin improved it in this chat:
      // the improvement's fingerprint goes too (a message at the place it was
      // applied, counted from the start or from the end, holding its result)
      if (Array.isArray(messages) && chatId !== null && chatId !== undefined) {
        const own = chatRewrites.get(String(chatId));
        if (own && isMainType(type)) { // a main request: the chat is used last
          chatRewrites.delete(String(chatId));
          chatRewrites.set(String(chatId), own);
        }
        // (this turn only: no reply followed by another user message after it;
        // an assistant message at the end, a prefill, does not end the turn)
        const lastUser = inputAt(messages, hostInput, String(chatId), sent.rows);
        let replyBefore = -1; // the last assistant message before the last user message
        for (let k = lastUser - 1; k >= 0; k--) if (messages[k] && messages[k].role === "assistant") { replyBefore = k; break; }
        const rewritten = [...(chatRewrites.get(String(chatId)) || [])].reverse().find((r) => {
          const holds = (k) => k > replyBefore && !!messages[k] && messages[k].role === "user" && typeof messages[k].content === "string" && deliveryText(messages[k].content) === deliveryText(r.result);
          return holds(r.at) || holds(messages.length - r.back);
        });
        // with the text it improved: the backend knows it for this turn's input
        if (rewritten) {
          const tag = "rw:" + fingerprint(rewritten.to).h + ":" + fingerprint(rewritten.from).h;
          handedBack.push(tag);
          // 2.0 M-17: only its own span, where it still holds `to` exactly,
          // can be put back (an edit by the user or the same words elsewhere stay)
          const s = rewritten.start;
          const at = [rewritten.at, messages.length - rewritten.back].find((k) => k > replyBefore && Number.isInteger(s) && messages[k] && messages[k].role === "user" &&
            typeof messages[k].content === "string" && messages[k].content.slice(s, s + rewritten.to.length) === rewritten.to && deliveryText(messages[k].content) === deliveryText(rewritten.result));
          if (at !== undefined) {
            const text = messages[at].content;
            held = { at, text: text.slice(0, s) + rewritten.from + text.slice(s + rewritten.to.length), tag, entry: rewritten };
          }
        }
      }
      return await deliver(messages, chatId, shape, capture, ev, type, handedBack, held, hostInput, sent);
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] memory delivery failed", e);
      return messages;
    } finally {
      hostRequestGoes(type, sent); // its body comes next (seeBody)
      if (chatId) hudSee(chatId); else refreshChip();
    }
  };

  const onAfterRequest = async (content, type) => {
    hostRequestEnds(!isMainType(type), requestType(type));
    try {
      const c = await coords();
      await record("afterRequest", { type: requestType(type), coords: c, content: textField(content, await captureText()) });
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] afterRequest observe failed", e);
    }
    hudSee(hudChat);
    return content;
  };

  const onOutput = async (arg0) => {
    try {
      const { characterIndex, chatIndex, messageIndex, chat } = arg0 || {};
      // The listener's own chat argument is the event snapshot; the later
      // re-read by coordinates is a different source and is labelled so.
      const pending = { list: [], byKey: new Map() };
      const capture = await captureText();
      const eventSnapshot = await snapshotFromChat(chat, pending, capture, characterIndex);
      await record("output", {
        listener: { character_index: characterIndex, chat_index: chatIndex, message_index: messageIndex },
        current: await coords(),
        event_chat: eventSnapshot,
        reread_chat: await chatSnapshot(characterIndex, chatIndex, pending, capture),
      }, pending);
      hudSee(chat && chat.id, true);
    } catch (e) { recordPluginError(e);
      console.warn("[AC2] output observe failed", e);
    }
    // the opt-in cache monitor reads the host's logs shortly after (never while off)
    const answered = arg0 && arg0.chat ? arg0.chat.id : undefined;
    const retired = hostOutputCame(answered);
    if (!retired) hostRequestEnds(false, null, answered);
    try { cacheMonitorSchedule(answered, retired); } catch (_) {}
  };

  async function register(name, fn, undo) {
    try {
      await fn();
      cleanups.push(undo);
      await record("register", { target: name, ok: true });
    } catch (e) { recordPluginError(e);
      await record("register", { target: name, ok: false, error: String(e) });
    }
  }

  await restoreAnchor(); // before the hooks: the first request is marked too
  await register("input", () => api.addRisuScriptHandler("input", onInput), () => api.removeRisuScriptHandler("input", onInput));
  await register("pdfBody", async () => {
    if (typeof api.registerBodyIntercepter !== "function") return;
    pdfHook = await api.registerBodyIntercepter(onPDFBody);
  }, () => pdfHook && api.unregisterBodyIntercepter(pdfHook.id));
  await register("beforeRequest", () => api.addRisuReplacer("beforeRequest", onBeforeRequest), () => api.removeRisuReplacer("beforeRequest", onBeforeRequest));
  await register("afterRequest", () => api.addRisuReplacer("afterRequest", onAfterRequest), () => api.removeRisuReplacer("afterRequest", onAfterRequest));
  await register("output", () => api.addRisuChatListener("output", onOutput), () => api.removeRisuChatListener("output", onOutput));

  api.onUnload(async () => {
    // unsent observations stay in the outbox for the next load
    unloaded = true;
    relayEnd(); // the host relay's poll and jobs end with the plugin
    relay.recent.length = 0;
    if (cacheMon.timer) clearTimeout(cacheMon.timer);
    cacheMon.timer = null;
    cacheMon.listeners.clear();
    for (const undo of cleanups) { try { await undo(); } catch (_) {} }
    hostBody.providerByChat.clear(); hostBody.awaitingOutputByChat.clear(); hostBody.open = [];
    pdfRequests.clear();
    lastAppliedPDF = null;
    recentDelivered.clear(); recentBodies.clear(); wires.clear(); logKeys = new Map();
    cacheMon.meta = cacheMon.sent = cacheMon.awaiting = null; cacheMon.harvested = []; cacheMon.byChat.clear();
    offlineReset();
    if (retryTimer) clearTimeout(retryTimer);
    retryTimer = null;
    await record("unload", {});
    await flush();
    await saving;
  });

