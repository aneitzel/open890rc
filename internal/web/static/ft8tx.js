// FT8 transmit (the server runs the contact, see internal/web/ft8tx.go), ported from open705's
// own ft8tx.js (Nutzer-Wunsch 2026-12-23, "FT8 senden einbauen, Funktionen aus open705
// übernehmen"): the CQ / HALT row under the list in the FT8 window, the answer by a double
// click on a CQ line (app.js's ft8LineEl), the state in that row's info span, the TX key that
// becomes CQ/HALT while the decoder runs, and the settings (long press on the FT8 key, loaded
// via window.hamrcFt8SettingsOpened, called from app.js's openFt8Settings).
//
// Unlike open705 (everybody logs in with their own call sign) open890rc's own station call
// sign is a single global setting (ft8-call-input, left of the locator) rather than derived
// from the login -- there is one physical radio either way, so one call sign for it makes
// just as much sense as the one shared locator already did.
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
    if (!text) text = ready ? (wide.matches ? "Doppelklick auf eine CQ-Zeile antwortet, CQ ruft" : "Doppeltipp auf CQ antwortet") : "";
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
        const label = bigHalt ? "HALT" : "CQ";
        if (txBtn.textContent !== label) txBtn.textContent = label;
        txBtn.title = bigHalt ? "FT8: Senden und Kontakt abbrechen" : cq.disabled ? (st.active ? "FT8: Kontakt läuft" : "FT8: CQ nicht möglich") : "CQ rufen (FT8)";
      } else if (txBtn.textContent === "CQ" || txBtn.textContent === "HALT") {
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
      wasPeer = st.peer;
    if (m.active && m.noticeSeq > lastNoticeSeq && m.notice && !m.notice.startsWith("QSO beendet")) {
      endNote = { text: m.notice, until: Date.now() + 10000 };
      setTimeout(render, 10200);
    }
    lastNoticeSeq = m.active ? m.noticeSeq || 0 : 0;
    st = m;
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
    if (!cq.disabled) send({ type: "ft8Cq", tries: ownTries(), cqMax: ownCqMax(), order: ownOrder(), comment: ownComment() });
  };
  cq.addEventListener("click", startCq);
  halt.addEventListener("click", () => send({ type: "ft8Halt" }));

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
        if (bigHalt) send({ type: "ft8Halt" });
        else startCq();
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
  function ft8PlayWhenClearOfTX(fn) {
    if (currentTX) {
      setTimeout(() => ft8PlayWhenClearOfTX(fn), 200);
      return;
    }
    setTimeout(() => {
      if (currentTX) ft8PlayWhenClearOfTX(fn);
      else fn();
    }, 1000);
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
  const COLS = { cq: { key: "open890rc.ft8ColCq", def: "#f2c94c", css: "--ft8-cq" }, worked: { key: "open890rc.ft8ColWorked", def: "#7fd68a", css: "--ft8-worked" } };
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
    $("ft8s-sound").value = soundName();
    $("ft8s-comment").value = ownComment();
    try {
      const r = await (await fetch("/api/ft8tx", { cache: "no-store" })).json();
      const s = r.settings || {};
      $("ft8s-level").value = String(levelToSlider(s.level || 0.3));
      showLevel();
      if (document.activeElement !== callInput) callInput.value = r.call || "";
      defaultComment = r.defaultComment || "";
      if (!ownComment()) $("ft8s-comment").value = defaultComment;
    } catch {}
    const admin = !!window.hamrcIsAdmin;
    for (const id of fields) $(id).disabled = !admin;
    $("ft8s-admin").hidden = !admin;
    $("ft8s-logsec").hidden = !admin; // (open890rc shows the comment field to admins only, same place open705 reserved for the whole-log download section)
    msg.textContent = "";
    syncColors();
  }
  window.hamrcFt8SettingsOpened = load;
  const cq0 = $("ft8c-cq"),
    wk0 = $("ft8c-worked");
  const syncColors = () => {
    cq0.value = colOf("cq");
    wk0.value = colOf("worked");
  };
  for (const [el, k] of [
    [cq0, "cq"],
    [wk0, "worked"],
  ])
    el.addEventListener("input", () => {
      try {
        localStorage.setItem(COLS[k].key, el.value);
      } catch {}
      applyColors();
      if (typeof ft8Render === "function") ft8Render();
    });
  $("ft8c-reset").addEventListener("click", () => {
    try {
      for (const k in COLS) localStorage.removeItem(COLS[k].key);
    } catch {}
    applyColors();
    syncColors();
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

  // Log für dieses Call löschen (Nutzer-Wunsch 2026-12-23): the server scopes the deletion to
  // the currently configured call sign itself (ft8LogDeleteForCall), this button never sends
  // one -- see its own comment in ft8tx.go and index.html.
  const logClearBtn = $("ft8-log-clear");
  logClearBtn.addEventListener("click", async () => {
    const call = callInput.value.trim() || "(kein Rufzeichen gesetzt)";
    if (!(await showConfirmDialog("FT8-Log für " + call + " wirklich löschen? Das lässt sich nicht rückgängig machen.", "Löschen"))) return;
    try {
      const r = await fetch("/api/ft8tx/log-clear", { method: "POST", headers: { "X-Requested-With": "open890rc" } });
      const data = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(data.error || "Fehler " + r.status);
      msg.textContent = data.removed > 0 ? data.removed + " Einträge gelöscht" : "Keine Einträge für dieses Call gefunden";
    } catch (e) {
      msg.textContent = e.message || String(e);
    }
  });
})();
