// FT8 transmit (the server runs the contact, see internal/web/ft8tx.go), ported from open705's
// own ft8tx.js (Nutzer-Wunsch 2026-12-23, "FT8 senden einbauen, Funktionen aus open705
// übernehmen"): the CQ / HALT row under the list in the FT8 window, the answer by a double
// click on a CQ line (app.js's ft8LineEl), the state in that row's info span, the TX key that
// becomes CQ/HALT while the decoder runs, and the settings (long press on the FT8 key, loaded
// via window.hamrcFt8SettingsOpened, called from app.js's openFt8Settings).
//
// Like open705, a logged-in user's own call sign now comes from their login (server-side
// ft8EffectiveCall, Nutzer-Wunsch 2026-12-27); ft8-call-input (left of the locator) is read-only
// for them and only stays an editable global fallback for LAN clients/no login.
(() => {
  const row = document.getElementById("ft8-tx");
  if (!row) return;
  const cq = document.getElementById("ft8-cq"), halt = document.getElementById("ft8-halt"), info = document.getElementById("ft8-txinfo");

  // the number of repeats, CQ calls, caller order, sound and ADIF comment: every browser's own choice, sent along with the CQ/reply
  const TRIES_KEY = "open890rc.ft8Tries", CQMAX_KEY = "open890rc.ft8CqMax";
  const lsInt = (k, def, lo, hi) => {
    try {
      const v = Math.round(Number(localStorage.getItem(k)));
      return v >= lo && v <= hi ? v : def;
    } catch {
      return def;
    }
  };
  const COMMENT_KEY = "open890rc.ft8Comment";
  const ownComment = () => {
    try {
      return (localStorage.getItem(COMMENT_KEY) || "").trim();
    } catch {
      return "";
    }
  }; // "" = the configured default (empty unless an admin set one)
  let defaultComment = "";
  const ORDER_KEY = "open890rc.ft8Order";
  const ownOrder = () => {
    try {
      return localStorage.getItem(ORDER_KEY) === "first" ? "first" : "snr";
    } catch {
      return "snr";
    }
  };
  // Which slot a CQ goes out in (ported from open705, Nutzer-Wunsch 2026-12-27): "auto" = the
  // next slot of either parity, "even"/"odd" fixes it to :00/:30 or :15/:45 regardless.
  const CQSLOT_KEY = "open890rc.ft8CqSlot";
  const ownCqSlot = () => {
    try {
      const v = localStorage.getItem(CQSLOT_KEY);
      return v === "even" || v === "odd" ? v : "auto";
    } catch {
      return "auto";
    }
  };
  const ownTries = () => lsInt(TRIES_KEY, 5, 2, 10),
    ownCqMax = () => lsInt(CQMAX_KEY, 10, 1, 60);
  const parityText = (p) => (p ? "Slot :15/:45" : "Slot :00/:30");

  const txBtn = document.getElementById("tx-button"),
    wide = window.matchMedia("(min-width: 800px)");
  let st = { active: false },
    bigHalt = false;
  let errText = "",
    errTimer = null;

  const mine = () => st.active && st.ownerId === myClientId;
  // Nutzer-Wunsch 2026-12-28: "der wievielte versuch es ist", as a badge in the FT8 window header (#ft8-attempt). The counters only grow
  // AFTER a transmission went out, so the call now going out (or queued for the next slot) is the done count + 1. 73/RR73 are not
  // retried (1/2 sends), no counter there.
  const attemptLabel = (m) => {
    if (!m.active) return "";
    if (m.state === "CQ") return "CQ " + Math.min((m.cqDone || 0) + 1, m.cqMax || 99) + "/" + (m.cqMax || "?");
    if (!m.maxTries || m.state === "RR73 gesendet" || m.state === "73 gesendet") return "";
    const step = { "Anruf": "Anruf", "Rapport gesendet": "Rapport", "Rapport R gesendet": "R-Rapport" }[m.state] || "";
    return (step ? step + " " : "") + Math.min((m.tries || 0) + 1, m.maxTries) + "/" + m.maxTries;
  };
  const attemptEl = document.getElementById("ft8-attempt");
  const describe = (m) => {
    if (!m.active) return "";
    const who = mine() ? "" : (m.owner || "?") + ": ";
    return who + (m.txing ? "\u25cf " : "") + (m.msg || "") + "  \u00b7  " + m.state + "  \u00b7  " + m.hz + " Hz  \u00b7  " + parityText(m.parity);
  };
  const describeWait = (m) => {
    const who = mine() ? "" : (m.owner || "?") + ": ";
    const what = m.state === "CQ" ? "Antwort \u00b7 Ruf " + Math.max(m.cqDone || 0, 0) + " von " + (m.cqMax || "?") : (m.peer || "Antwort") + " \u00b7 Versuch " + (m.tries || 0) + " von " + (m.maxTries || "?");
    return who + (m.msg || "") + "  \u00b7  wartet auf " + what;
  };

  function render() {
    const ready = !!(lastState && lastState.connected) && typeof ft8On !== "undefined" && ft8On;
    cq.disabled = !ready || st.active;
    cq.classList.toggle("lit", mine() && st.state === "CQ");
    halt.disabled = !st.active;
    if (attemptEl) {
      const t = attemptLabel(st);
      attemptEl.textContent = t;
      attemptEl.hidden = !t;
    }
    document.body.classList.toggle("ft8txing", !!(st.active && st.txing));
    info.classList.toggle("err", !!errText);
    info.classList.toggle("tx", !errText && !!st.txing);
    info.classList.toggle("ok", !errText && okActive()); // Nutzer-Wunsch 2026-12-23: "QSO erfolgreich Meldung soll grün sein"
    // Bugfix 2026-12-23 (Nutzer-Report: "meldung kommt nicht, nur QSO beendet"): okNote/
    // okActive were set by hamrcFt8WorkedAdd but never actually consulted here -- the success
    // message never had a chance to show, "QSO beendet" (from st.reason, below) always won
    // instead. okActive takes priority over everything else, same as open705's own
    // window.hamrcFt8TxText did it.
    // Nutzer-Wunsch 2026-12-23: "nach qso soll die erfolgmeldung oder eben andere meldungen
    // kommen, nach Ablauf der Zeit wieder der Ursprungszustand" -- st.reason (the end reason:
    // "QSO beendet", "keine Antwort von X", "abgebrochen", ...) must NOT be shown forever once
    // a session ends; endNote already carries that same text with its own 10 s window
    // (window.hamrcFt8TxMsg sets it right when the session ends), so once that window is over
    // the text correctly falls through to the normal ready-state hint below instead of
    // sticking on the end reason.
    let text = okActive() ? okNote.text : errText;
    if (!text && st.active) text = describe(st);
    if (!text && endNote && Date.now() < endNote.until) text = endNote.text;
    if (!text) text = ready ? (wide.matches ? "Klick auf eine CQ-Zeile antwortet, CQ ruft" : "Antippen auf CQ antwortet") : "";
    info.textContent = text;
    info.title = text;
    if (st.active && !mine()) cq.title = (st.owner || "Ein anderer") + " sendet";
    // the big TX key is the CQ key while the FT8 decoder runs: it does what CQ in this row
    // does, and is greyed out as long as that is (it becomes HALT while a CQ/contact of
    // this browser runs, or an admin may stop somebody else's)
    const cqMode = ready;
    bigHalt = cqMode && st.active && (mine() || !!window.hamrcIsAdmin);
    document.body.classList.toggle("ft8cq", cqMode);
    document.body.classList.toggle("ft8cq-ready", cqMode && (bigHalt || !cq.disabled));
    if (txBtn) {
      if (cqMode) {
        const label = bigHalt ? "STOP" : "CQ"; // Nutzer-Wunsch 2026-12-27: "HALT" -> "STOP" (TX-Taste beim Senden)
        if (txBtn.textContent !== label) txBtn.textContent = label;
        txBtn.title = bigHalt ? "FT8: Senden und Kontakt abbrechen" : cq.disabled ? (st.active ? "FT8: Kontakt läuft" : "FT8: CQ nicht möglich") : "CQ rufen (FT8)";
      } else if (txBtn.textContent === "CQ" || txBtn.textContent === "STOP") {
        txBtn.textContent = "TX";
        txBtn.title = "Senden/Empfangen umschalten (T-Taste gedrückt halten = Senden)";
      }
    }
  }
  let lastNoticeSeq = 0,
    endNote = null,
    okNote = null;
  const okActive = () => !!okNote && Date.now() < okNote.until;
  // app.js's "Nur CQ" list filter (ft8PassesCqFilter) always lets the running QSO's own
  // station through too, not just CQ calls and our own TX lines (Nutzer-Wunsch 2026-12-23:
  // "Zeilen die für ein laufendes QSO relevant sind auch") -- "" once the session has ended,
  // st.peer itself stays set after that (the info line still names the station), but it's no
  // longer a RUNNING contact at that point.
  window.hamrcFt8TxPeer = () => (st.active ? st.peer : "");
  window.hamrcFt8TxMsg = (m) => {
    const was = st.active,
      wasPeer = st.peer,
      wasMine = mine();
    // HALT, no answer, or any other end without a completed QSO; also a caller of the own
    // running CQ session giving up while the session itself goes on (ported from open705,
    // Nutzer-Wunsch 2026-12-27).
    const failed = m.active
      ? m.noticeSeq > lastNoticeSeq && /^keine Antwort/.test(m.notice || "") && m.ownerId === st.ownerId
      : !!m.reason && m.reason !== "QSO beendet";
    if (wasMine && failed) ft8PlayWhenClearOfTX(() => playFailSound(failName()), 150);
    if (m.active && m.noticeSeq > lastNoticeSeq && m.notice && !m.notice.startsWith("QSO beendet")) {
      endNote = { text: m.notice, until: Date.now() + 10000 };
      setTimeout(render, 10200);
    }
    lastNoticeSeq = m.active ? m.noticeSeq || 0 : 0;
    st = m;
    window.hamrcFt8WfSession?.(m); // the little TX-frequency waterfall shows the session's actual hz while sending (ft8wf.js)
    if (m.active) errText = "";
    else if (was && m.reason) {
      endNote = { text: m.reason + (m.peer && !m.reason.includes(m.peer) ? ": " + m.peer : ""), until: Date.now() + 10000 };
      setTimeout(render, 10200);
    }
    render();
    // the filter only cares about active+peer (not every other field of m, which also carries
    // msg/state/tries and changes far more often, e.g. every slot) -- re-filter the list only
    // when one of those two actually changed, not on every single ft8tx broadcast.
    if (m.active !== was || m.peer !== wasPeer) ft8Render?.();
  };
  window.hamrcFt8TxError = (text) => {
    errText = text;
    clearTimeout(errTimer);
    errTimer = setTimeout(() => {
      errText = "";
      render();
    }, 8000);
    render();
  };
  setInterval(render, 1000); // the decoder or the connection changes without a message of ours

  const startCq = () => {
    if (!cq.disabled) send({ type: "ft8Cq", tries: ownTries(), cqMax: ownCqMax(), order: ownOrder(), cqSlot: ownCqSlot(), comment: ownComment(), txHz: window.hamrcFt8TxHz?.() || 0 });
  };
  cq.addEventListener("click", startCq);
  halt.addEventListener("click", () => {
    setAuto(false);
    send({ type: "ft8Halt" });
  });

  // the TX key in CQ mode: the click starts a CQ (or stops the running contact: HALT), the
  // hold-to-talk handling of the key (app.js, bubble phase) must never see it -- capture phase
  // + stopImmediatePropagation, same technique open705 used
  if (txBtn) {
    const guard = (e) => {
      if (document.body.classList.contains("ft8cq")) e.stopImmediatePropagation();
    };
    for (const t of ["pointerdown", "pointerup", "pointercancel", "lostpointercapture", "contextmenu"]) txBtn.addEventListener(t, guard, true);
    txBtn.addEventListener(
      "click",
      (e) => {
        if (!document.body.classList.contains("ft8cq")) return;
        e.stopImmediatePropagation();
        e.preventDefault();
        if (bigHalt) {
          setAuto(false);
          send({ type: "ft8Halt" });
        } else startCq();
      },
      true
    );
  }

  // ---- a double click on a CQ line answers it (app.js's ft8LineEl calls this)
  const gridRe = /^[A-R]{2}[0-9]{2}([A-X]{2})?$/i;
  window.hamrcFt8Reply = (l) => {
    if (!l || !l.call || !(l.slot > 0)) return;
    const f = String(l.text || "").trim().split(/\s+/);
    const last = f[f.length - 1];
    send({ type: "ft8Reply", call: l.call, grid: gridRe.test(last) ? last : "", audioHz: Math.round(l.hz || 0), slot: l.slot, tries: ownTries(), comment: ownComment() });
  };

  // ---- AutoSeq (Nutzer-Wunsch 2026-12-27, "'Auto reply' auch einbauen und umbenennen in
  // 'AutoSeq'", ported from open705's "AUTO Reply"): while nothing runs, a station that calls
  // THIS station directly (not CQ, see app.js's ft8CallsMe) is answered without a click -- off
  // after every page load and after HALT. While a CQ or a contact runs, the server itself
  // answers or queues the callers (Reihenfolge in the FT8 settings controls THAT queue, not
  // AutoSeq, which only ever acts while idle).
  const autoBtn = document.getElementById("ft8-auto");
  const autoDone = new Map(); // per call: when it was answered last (no new start right after a contact that was given up)
  let autoOn = false,
    autoBusyUntil = 0;
  function setAuto(on) {
    autoOn = on;
    autoBtn?.classList.toggle("active", on);
  }
  autoBtn?.addEventListener("click", () => setAuto(!autoOn));
  window.hamrcFt8AutoOff = () => setAuto(false); // the FT8 window just closed (app.js's ft8ApplyState)
  window.hamrcFt8Auto = (calls) => {
    // the lines of a new slot that call this station directly (app.js's ft8Add)
    if (!autoOn) return;
    const ready = !!(lastState && lastState.connected) && typeof ft8On !== "undefined" && ft8On;
    if (!ready) {
      setAuto(false);
      return;
    }
    const now = Date.now(),
      slotNow = Math.floor(now / 15000);
    if (st.active || now < autoBusyUntil) return;
    const open = calls.filter((l) => l.call && l.slot >= slotNow - 2 && !window.hamrcFt8Worked?.(l.call) && now - (autoDone.get(l.call) || 0) > 10 * 60000);
    if (!open.length) return;
    // Nutzer-Frage 2026-12-27: "könnte man für AutoSeq nicht auch die Reihenfolge aus dem Setup
    // beachten" -- ownOrder() is the same "Stärkster"/"Erster" choice the server's own queue for
    // callers of an active CQ already uses (ft8TxStart/ft8TxFeed, Reihenfolge in den FT8-
    // Einstellungen); AutoSeq applies it the same way to picking whom to answer among several
    // open direct calls to us.
    const l = ownOrder() === "first" ? open.reduce((a, b) => (b.slot < a.slot ? b : a)) : open.reduce((a, b) => (b.snr > a.snr ? b : a)); // earliest slot, else the strongest
    autoDone.set(l.call, now);
    autoBusyUntil = now + 5000; // until the server reports the session
    window.hamrcFt8Reply(l);
  };
  setInterval(() => {
    if (autoOn && !(lastState && lastState.connected && ft8On)) setAuto(false);
  }, 1000); // the decoder switched off: AutoSeq goes too
  window.hamrcFt8MyCall = () => callInput.value.trim().toUpperCase(); // this station's own effective call (ft8CallsMe, app.js)

  // ---- the sound of a successful contact (this browser): four to choose from or off, made with the Web Audio API
  const SOUND_KEY = "open890rc.ft8QsoSound";
  const SOUNDS = ["chime", "bell", "tada", "ding"];
  const soundName = () => {
    try {
      const v = localStorage.getItem(SOUND_KEY);
      return v === "off" ? "off" : SOUNDS.includes(v) ? v : "chime";
    } catch {
      return "chime";
    }
  };
  let sac = null;
  function note(f, t0, dur, vol, decay, partials, type) {
    for (const [mult, amp] of partials || [[1, 1]]) {
      const o = sac.createOscillator(),
        g = sac.createGain();
      o.type = type || "sine";
      o.frequency.value = f * mult;
      o.connect(g);
      g.connect(sac.destination);
      const s = sac.currentTime + t0;
      g.gain.setValueAtTime(0.0001, s);
      g.gain.linearRampToValueAtTime(vol * amp, s + 0.006);
      g.gain.setTargetAtTime(0, s + 0.006, 1 / decay);
      o.start(s);
      o.stop(s + dur);
    }
  }
  function playQsoSound(name) {
    if (!SOUNDS.includes(name)) return;
    try {
      sac = sac || new (window.AudioContext || window.webkitAudioContext)();
      if (sac.state === "suspended") sac.resume();
      if (name === "chime") {
        for (const [f, t] of [
          [784, 0],
          [988, 0.16],
          [1175, 0.32],
        ])
          note(f, t, 0.55, 0.25, 5);
      } else if (name === "bell") {
        const bell = [
          [1, 1],
          [2, 0.6],
          [2.76, 0.5],
          [5.4, 0.25],
          [8.93, 0.12],
        ];
        note(1319, 0, 2.0, 0.12, 2.6, bell);
        note(1760, 0.28, 2.0, 0.12, 2.8, bell);
      } else if (name === "tada") {
        for (const f of [523, 659, 784]) note(f, 0, 0.22, 0.12, 8, null, "triangle");
        for (const f of [1047, 1319, 1568]) note(f, 0.2, 1.2, 0.12, 3.2, null, "triangle");
      } else if (name === "ding") {
        const o = sac.createOscillator(),
          g = sac.createGain();
        o.connect(g);
        g.connect(sac.destination);
        const s = sac.currentTime;
        o.frequency.setValueAtTime(600, s);
        o.frequency.exponentialRampToValueAtTime(1800, s + 0.22);
        g.gain.setValueAtTime(0.0001, s);
        g.gain.linearRampToValueAtTime(0.18, s + 0.01);
        g.gain.linearRampToValueAtTime(0.0001, s + 0.23);
        o.start(s);
        o.stop(s + 0.25);
        note(
          1800,
          0.22,
          0.9,
          0.2,
          5.5,
          [
            [1, 1],
            [2, 0.25],
          ]
        );
        note(
          1800,
          0.48,
          0.9,
          0.07,
          5.5,
          [
            [1, 1],
            [2, 0.25],
          ]
        );
      }
    } catch {}
  }

  // ---- the sound of an aborted CQ/contact or an unanswered one (this browser), ported from
  // open705 (Nutzer-Wunsch 2026-12-27, screenshot of open705's Ablauf section)
  const FAIL_KEY = "open890rc.ft8FailSound";
  // notes: [pitch, start s, length s, wave, level, pitch at the end]
  const FAILS = {
    down: [
      [659, 0, 0.18, "sine"],
      [440, 0.2, 0.35, "sine"],
    ],
    low: [
      [330, 0, 0.12, "triangle"],
      [330, 0.18, 0.18, "triangle"],
    ],
    plop: [[520, 0, 0.22, "sine", 1, 180]],
  };
  const failName = () => {
    try {
      const v = localStorage.getItem(FAIL_KEY);
      return v === "off" || FAILS[v] ? v : "low";
    } catch {
      return "low";
    }
  };
  function playFailSound(name) {
    if (!FAILS[name]) return;
    try {
      sac = sac || new (window.AudioContext || window.webkitAudioContext)();
      if (sac.state === "suspended") sac.resume();
      const t = sac.currentTime + 0.03;
      for (const [f, at, d, type, vol = 1, to] of FAILS[name]) {
        const o = sac.createOscillator(),
          g = sac.createGain();
        o.type = type;
        o.frequency.setValueAtTime(f, t + at);
        if (to) o.frequency.exponentialRampToValueAtTime(to, t + at + d);
        g.gain.setValueAtTime(0.0001, t + at);
        g.gain.exponentialRampToValueAtTime(0.35 * vol, t + at + 0.015);
        g.gain.exponentialRampToValueAtTime(0.0001, t + at + d);
        o.connect(g);
        g.connect(sac.destination);
        o.start(t + at);
        o.stop(t + at + d + 0.02);
      }
    } catch {}
  }

  // ---- the stations worked so far (the server's whole log -- open890rc has no per-login call
  // sign split to offer, unlike open705, see ft8tx.go's own comment on handleFt8Worked)
  const worked = new Set();
  let workedFetched = false;
  window.hamrcFt8Worked = (call) => worked.has(String(call).toUpperCase());
  // Nutzer-Wunsch 2026-12-23: "der Ton für erfolgreiches QSO soll erst ertönen wenn der TS890
  // von TX gegangen ist +1s" -- the worked-marking/notice themselves stay immediate (purely
  // visual, no reason to delay those), only the actual chime waits for the radio to have
  // genuinely gone back to RX (currentTX, app.js's own server-confirmed TX flag, not just our
  // own q.Transmitted() having run locally) plus a 1 s margin. Polls rather than a single
  // setTimeout so a TX that resumes during that margin (e.g. the very next CQ cycle) correctly
  // restarts the wait instead of playing the sound mid-transmission.
  function ft8PlayWhenClearOfTX(fn, margin = 1000) {
    // Nutzer-Wunsch 2026-12-27: der Abbruch-Ton (playFailSound) braucht die volle 1s-Marge
    // nicht -- bei "keine Antwort"/Abbruch läuft meist schon gar kein TX mehr, die Marge war
    // reiner Leerlauf-Verzug; der Erfolgston (playQsoSound) behält die ursprüngliche 1s.
    if (currentTX) {
      setTimeout(() => ft8PlayWhenClearOfTX(fn, margin), 200);
      return;
    }
    setTimeout(() => {
      if (currentTX) ft8PlayWhenClearOfTX(fn, margin);
      else fn();
    }, margin);
  }
  window.hamrcFt8WorkedAdd = (call) => {
    worked.add(String(call).toUpperCase());
    if (typeof ft8Render === "function") ft8Render();
    okNote = { text: "\u2713 QSO mit " + String(call).toUpperCase() + " erfolgreich > im LOG!", until: Date.now() + 10000 };
    setTimeout(render, 10200);
    render();
    ft8PlayWhenClearOfTX(() => playQsoSound(soundName()));
  };
  async function loadWorked() {
    try {
      const r = await (await fetch("/api/ft8tx/worked", { cache: "no-store" })).json();
      for (const c of r.calls || []) worked.add(String(c).toUpperCase());
      if (typeof ft8Render === "function") ft8Render();
    } catch {
      workedFetched = false;
    }
  }
  setInterval(() => {
    const on = typeof ft8On !== "undefined" && ft8On && !!(lastState && lastState.connected);
    if (on && !workedFetched) {
      workedFetched = true;
      loadWorked();
    }
    if (!on) workedFetched = false;
  }, 2000);

  // ---- colors of the lines: CQ calls and stations already worked (this browser)
  const COLS = {
    station: { key: "open890rc.ft8ColStation", def: "#d9d9d9", css: "--ft8-station" },
    cq: { key: "open890rc.ft8ColCq", def: "#f2c94c", css: "--ft8-cq" },
    worked: { key: "open890rc.ft8ColWorked", def: "#7fd68a", css: "--ft8-worked" },
    tx: { key: "open890rc.ft8ColTx", def: "#c97070", css: "--ft8-tx" },
  };
  const colOf = (k) => {
    try {
      return localStorage.getItem(COLS[k].key) || COLS[k].def;
    } catch {
      return COLS[k].def;
    }
  };
  const applyColors = () => {
    for (const k in COLS) document.documentElement.style.setProperty(COLS[k].css, colOf(k));
  };
  applyColors();

  // ---- settings (long press on the FT8 key, app.js's openFt8Settings calls window.hamrcFt8SettingsOpened)
  const $ = (id) => document.getElementById(id);
  const fields = ["ft8s-level"];
  const msg = $("ft8s-msg");
  const callInput = $("ft8-call-input");
  // the level: the slider goes from -50 dB (left) to 0 dB (full scale, right) in steps of 0.5 dB
  const sliderToLevel = (v) => Math.pow(10, (v - 100) / 2 / 20);
  const levelToSlider = (a) => Math.max(0, Math.min(100, Math.round(100 + 2 * 20 * Math.log10(Math.max(a, 0.003)))));
  function showLevel() {
    const v = Number($("ft8s-level").value),
      db = (v - 100) / 2;
    $("ft8s-levelv").textContent = (db === 0 ? "0" : db.toFixed(1).replace(".", ",")) + " dB";
  }
  async function load() {
    $("ft8s-tries").value = String(ownTries());
    $("ft8s-cqmax").value = String(ownCqMax());
    $("ft8s-order").value = ownOrder();
    $("ft8s-cqslot").value = ownCqSlot();
    $("ft8s-sound").value = soundName();
    $("ft8s-fail").value = failName();
    $("ft8s-comment").value = ownComment();
    try {
      const r = await (await fetch("/api/ft8tx", { cache: "no-store" })).json();
      const s = r.settings || {};
      $("ft8s-level").value = String(levelToSlider(s.level || 0.3));
      showLevel();
      if (document.activeElement !== callInput) callInput.value = r.call || "";
      // Nutzer-Wunsch 2026-12-27: "als Call für FT8 das angemeldete Rufzeichen aus dem Login
      // des Users nutzen ... nicht änderbar" -- a logged-in user's own login IS the call
      // (server-side: ft8EffectiveCall), this field just shows it read-only for them. Only a
      // LAN client/no login (callEditable) may still type one in (handleFt8Call).
      callInput.disabled = r.callEditable === false;
      callInput.title = callInput.disabled ? "Dein Rufzeichen ist dein Login-Name" : "";
      defaultComment = r.defaultComment || "";
      if (!ownComment()) $("ft8s-comment").value = defaultComment;
      $("ft8-cty-when").textContent = "\u00b7 " + (r.ctyCustom ? "eigene Datei" : "Standard") + (r.ctyDate ? " \u00b7 " + r.ctyDate : "");
    } catch {}
    msg.textContent = "";
    syncColors();
  }
  window.hamrcFt8SettingsOpened = load;
  const st0 = $("ft8c-station"),
    cq0 = $("ft8c-cq"),
    wk0 = $("ft8c-worked"),
    tx0 = $("ft8c-tx");
  const syncColors = () => {
    st0.value = colOf("station");
    cq0.value = colOf("cq");
    wk0.value = colOf("worked");
    tx0.value = colOf("tx");
  };
  for (const [el, k] of [
    [st0, "station"],
    [cq0, "cq"],
    [wk0, "worked"],
    [tx0, "tx"],
  ])
    el.addEventListener("input", () => {
      try {
        localStorage.setItem(COLS[k].key, el.value);
      } catch {}
      applyColors();
      if (typeof ft8Render === "function") ft8Render();
    });
  async function save() {
    const body = { level: sliderToLevel(Number($("ft8s-level").value)) };
    try {
      const r = await fetch("/api/ft8tx", { method: "POST", headers: { "Content-Type": "application/json", "X-Requested-With": "open890rc" }, body: JSON.stringify(body) });
      msg.textContent = r.ok ? "Gespeichert" : "Nicht gespeichert";
      if (r.ok) load();
    } catch {
      msg.textContent = "Nicht gespeichert";
    }
  }
  for (const id of fields) $(id).addEventListener("change", save);
  $("ft8s-sound").addEventListener("change", () => {
    try {
      localStorage.setItem(SOUND_KEY, $("ft8s-sound").value);
    } catch {}
    playQsoSound($("ft8s-sound").value);
  });
  $("ft8s-comment").addEventListener("change", () => {
    const v = $("ft8s-comment").value.trim();
    try {
      if (!v || v === defaultComment) localStorage.removeItem(COMMENT_KEY);
      else localStorage.setItem(COMMENT_KEY, v);
    } catch {}
    $("ft8s-comment").value = ownComment() || defaultComment;
  });
  $("ft8s-order").addEventListener("change", () => {
    try {
      localStorage.setItem(ORDER_KEY, $("ft8s-order").value);
    } catch {}
  });
  $("ft8s-cqslot").addEventListener("change", () => {
    try {
      localStorage.setItem(CQSLOT_KEY, $("ft8s-cqslot").value);
    } catch {}
  });
  $("ft8s-fail").addEventListener("change", () => {
    try {
      localStorage.setItem(FAIL_KEY, $("ft8s-fail").value);
    } catch {}
    playFailSound($("ft8s-fail").value);
  });
  for (const [id, key, lo, hi] of [
    ["ft8s-tries", TRIES_KEY, 2, 10],
    ["ft8s-cqmax", CQMAX_KEY, 1, 60],
  ]) {
    $(id).addEventListener("change", () => {
      const v = Math.max(lo, Math.min(hi, Math.round(Number($(id).value)) || lo));
      $(id).value = String(v);
      try {
        localStorage.setItem(key, String(v));
      } catch {}
    });
  }
  $("ft8s-level").addEventListener("input", showLevel);

  // own call sign (global, see this file's own header comment) -- any logged-in operator may
  // set it, same server-side gate as the locator, its own endpoint (not /api/ft8tx, which is
  // admin-write-only for the TX settings)
  async function commitCall() {
    const v = callInput.value.trim().toUpperCase();
    callInput.value = v;
    try {
      const r = await fetch("/api/ft8tx/call", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ call: v }) });
      const data = await r.json().catch(() => ({}));
      msg.textContent = r.ok ? "Gespeichert" : data.error || "Nicht gespeichert";
    } catch {
      msg.textContent = "Nicht gespeichert";
    }
  }
  callInput.addEventListener("blur", commitCall);
  callInput.addEventListener("keydown", (e) => {
    e.stopPropagation();
    if (e.key === "Enter") callInput.blur();
  });

  // ---- the FT8 LOG window: the own contacts as a table (Nutzer-Wunsch 2026-12-27, "der LOG
  // button öffnet das LOG zum ansehen, dort dann die Möglichkeit zum Download wie in open705"),
  // ported from open705's showLog/band(). Country and km come from the server
  // (/api/ft8tx/contacts, ft8dec.CallCountry/DistanceKm) since the plain ADIF record has
  // neither.
  const logBox = $("ft8-log-overlay"),
    logCount = $("ft8-log-count"),
    logRows = $("ft8-log-rows"),
    logDel = $("ft8-log-del");
  const band = (mhz) => {
    const f = Number(mhz);
    const hit = [
      [1.8, 2, "160m"],
      [3.5, 4, "80m"],
      [5.2, 5.5, "60m"],
      [7, 7.3, "40m"],
      [10.1, 10.2, "30m"],
      [14, 14.35, "20m"],
      [18, 18.2, "17m"],
      [21, 21.45, "15m"],
      [24.8, 25, "12m"],
      [28, 29.7, "10m"],
      [50, 54, "6m"],
    ].find((b) => f >= b[0] && f <= b[1]);
    return hit ? hit[2] : mhz || "";
  };
  async function showLog(note) {
    logBox.hidden = false;
    let data = null,
      why = "Der Server ist nicht erreichbar, bitte nochmals öffnen";
    try {
      const r = await fetch("/api/ft8tx/contacts", { cache: "no-store" });
      if (r.ok) data = await r.json();
      else why = r.status === 401 ? "Die Anmeldung ist abgelaufen: Seite neu laden und anmelden" : "Fehler " + r.status + " vom Server";
    } catch (e) {
      why = "Abruf fehlgeschlagen (" + e.message + "), bitte nochmals öffnen";
    }
    const list = data?.records || [];
    logCount.textContent = note || (!data ? "Log nicht lesbar. " + why : list.length === 1 ? "1 Verbindung" : list.length + " Verbindungen");
    logDel.disabled = !list.length;
    logRows.textContent = "";
    for (const q of list) {
      const tr = document.createElement("tr");
      const when = (q.date || "").slice(6, 8) + "." + (q.date || "").slice(4, 6) + "." + (q.date || "").slice(2, 4) + " " + (q.time || "").slice(0, 2) + ":" + (q.time || "").slice(2, 4);
      [when, q.call, q.country, q.grid, q.km || "", band(q.mhz), q.sent, q.rcvd].forEach((v) => {
        const td = document.createElement("td");
        td.textContent = v;
        tr.appendChild(td);
      });
      logRows.appendChild(tr);
    }
  }
  $("ft8-adif").addEventListener("click", () => showLog());
  $("ft8s-logshow").addEventListener("click", () => showLog());
  $("ft8-log-close").addEventListener("click", () => {
    logBox.hidden = true;
  });
  // Log für dieses Call löschen (Nutzer-Wunsch 2026-12-23): the server scopes the deletion to
  // the currently configured call sign itself (ft8LogDeleteForCall), this button never sends
  // one -- see its own comment in ft8tx.go and index.html.
  logDel.addEventListener("click", async () => {
    const call = callInput.value.trim() || "(kein Rufzeichen gesetzt)";
    if (!(await showConfirmDialog("FT8-Log für " + call + " wirklich löschen? Das lässt sich nicht rückgängig machen.", "Löschen"))) return;
    try {
      const r = await fetch("/api/ft8tx/log-clear", { method: "POST", headers: { "X-Requested-With": "open890rc" } });
      const data = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(data.error || "Fehler " + r.status);
      showLog(data.removed > 0 ? data.removed + " Einträge gelöscht" : "Keine Einträge für dieses Call gefunden");
    } catch (e) {
      logCount.textContent = e.message || String(e);
    }
  });
})();
