// The little waterfall in the FT8 window (desktop): the received audio from 200 to 2900 Hz, and
// the own transmit frequency. A click or drag chooses it, "Auto" leaves it to the server (the
// widest free gap). Hidden = as without it. Rows come from internal/web/ft8wf.go. Ported from
// open705 (Nutzer-Wunsch 2026-12-27, "TX Frequenz button / Funktion auch in open890rc
// übernehmen und die oberste Zeile auch so anordnen").
(() => {
  const head = document.getElementById("ft8-head"),
    cols = document.getElementById("ft8-cols"),
    panel = document.getElementById("ft8-panel"),
    // TX Freq goes in right before the transparency slider, which stays the rightmost thing in
    // any decoder window's header no matter what gets inserted before it (Nutzer-Wunsch
    // 2026-12-27) -- inserting relative to "whatever button happens to be last" would silently
    // break that guarantee the next time something else is added to this header.
    opacitySlider = head.querySelector(".header-opacity-slider");
  if (!head || !cols || !panel || !opacitySlider) return;
  const KEY = "open890rc.ft8Wf",
    HZ_KEY = "open890rc.ft8WfHz",
    LO = 200,
    HI = 2900,
    N = 270,
    H = 60;
  const wide = window.matchMedia("(min-width: 800px)");
  let shown = false,
    manual = 0,
    free = 1500,
    session = { active: false },
    asked = 0;
  try {
    shown = localStorage.getItem(KEY) === "1";
    const v = parseInt(localStorage.getItem(HZ_KEY), 10);
    if (v >= LO && v <= HI - 50) manual = v;
  } catch (e) {
    // defaults
  }
  const button = (id, text, title) => {
    const b = document.createElement("button");
    b.type = "button";
    b.id = id;
    b.className = "ft8-cq-filter-btn";
    b.textContent = text;
    b.title = title;
    (head.querySelector("#ft8-attempt, .head-settings-btn") || opacitySlider).before(b);
    return b;
  };
  const toggle = button("ft8-wf-toggle", "TX Freq", "Audio-Wasserfall ein- und ausblenden, um die eigene Sendefrequenz zu wählen");
  // right of AutoSeq: TX Freq, the frequency (can be typed) and "Auto" stand together in one capsule
  const group = document.createElement("span");
  group.id = "ft8-wf-group";
  toggle.replaceWith(group);
  group.appendChild(toggle);
  const label = document.createElement("span");
  label.id = "ft8-wf-hz";
  label.innerHTML = '<input id="ft8-wf-in" type="text" inputmode="numeric" maxlength="4" autocomplete="off" aria-label="Sendefrequenz in Hz"> Hz<span></span>';
  label.title = "Sendefrequenz: Zahl eingeben und Enter, Pfeil hoch / runter ändert um 10 Hz";
  group.appendChild(label);
  const field = label.querySelector("input");
  const autoWrap = document.createElement("label");
  autoWrap.id = "ft8-wf-auto";
  autoWrap.title = "Haken: die Sendefrequenz liegt automatisch in der grössten freien Lücke";
  autoWrap.innerHTML = '<input type="checkbox" checked> Auto';
  group.appendChild(autoWrap);
  const auto = autoWrap.querySelector("input");
  const box = document.createElement("div");
  box.id = "ft8-wf";
  box.innerHTML =
    '<canvas width="270" height="60" title="Klicken oder ziehen: auf dieser Frequenz senden"></canvas><div id="ft8-wf-mark"><span class="ft8-wf-mark-label">BELEGT</span></div>' +
    [500, 1000, 1500, 2000, 2500].map((f) => `<span style="left:${((f - LO) / (HI - LO)) * 100}%">${f}</span>`).join("");
  cols.before(box);
  const canvas = box.querySelector("canvas"),
    g = canvas.getContext("2d"),
    mark = box.querySelector("#ft8-wf-mark");
  const recent = []; // the last rows, to tell whether the chosen place is taken
  const clear = () => {
    g.fillStyle = "#08121f";
    g.fillRect(0, 0, N, H);
    recent.length = 0;
  };
  clear();

  const current = () => manual || (session.active && session.hz) || free;
  function draw() {
    const on = shown && wide.matches;
    toggle.classList.toggle("active", on);
    group.classList.toggle("open", on);
    box.hidden = !on;
    label.hidden = !on;
    autoWrap.hidden = !on;
    auto.checked = !manual;
    const hz = current(),
      c = Math.round((hz - LO) / 10);
    mark.style.left = `${((hz - LO) / (HI - LO)) * 100}%`;
    mark.style.width = `${(50 / (HI - LO)) * 100}%`;
    let sum = 0;
    for (const r of recent) sum += Math.max(...r.subarray(Math.max(0, c), Math.min(N, c + 5)), 0);
    const taken = recent.length > 8 && sum / recent.length > 40; // on average about 6 dB over the noise floor (rows run 0-255 for 0-36 dB)
    if (document.activeElement !== field) field.value = hz; // not while somebody types
    mark.classList.toggle("taken", taken); // busy: the marker turns red and says so in the spectrum (style.css)
  }
  // the server sends rows only while the FT8 decoder runs; after a pause (opened again) also the rows of the last 30 s
  function ask(force) {
    if (!shown || !wide.matches || !panel.offsetParent) {
      asked = 0;
      return;
    }
    if (!force && Date.now() - asked < 5000) return;
    const history = !asked;
    asked = Date.now();
    send({ type: "ft8Wf", value: history ? 1 : 0 });
  }
  setInterval(() => ask(false), 1000);

  toggle.addEventListener("click", () => {
    shown = !shown;
    try {
      localStorage.setItem(KEY, shown ? "1" : "0");
    } catch (e) {}
    clear();
    draw();
    asked = 0;
    ask(true);
  });
  const tell = () => {
    try {
      if (manual) localStorage.setItem(HZ_KEY, String(manual));
      else localStorage.removeItem(HZ_KEY);
    } catch (e) {}
  }; // counts from the next CQ/reply (window.hamrcFt8TxHz, read by ft8tx.js's startCq)
  auto.addEventListener("change", () => {
    manual = auto.checked ? 0 : current();
    tell();
    draw();
  });
  // typed: exact to 1 Hz, kept inside the range; Enter or leaving the field takes it, Escape keeps the old one
  const set = (hz) => {
    manual = Math.max(LO, Math.min(HI - 50, Math.round(hz)));
    tell();
    draw();
  };
  let typed = false;
  const take = () => {
    const v = Number(field.value.trim());
    if (typed && field.value.trim() && Number.isFinite(v)) set(v);
    typed = false;
    field.value = current();
  };
  field.addEventListener("focus", () => field.select());
  field.addEventListener("input", () => {
    typed = true;
  });
  field.addEventListener("blur", () => {
    take();
    draw();
  });
  field.addEventListener("keydown", (e) => {
    e.stopPropagation(); // typing must not trigger the radio's own key shortcuts
    if (e.key === "Enter") field.blur();
    else if (e.key === "Escape") {
      typed = false;
      field.blur();
    } else if (e.key === "ArrowUp" || e.key === "ArrowDown") {
      e.preventDefault();
      typed = false;
      set((Number(field.value) || current()) + (e.key === "ArrowUp" ? 10 : -10));
      field.value = current();
      field.select(); // typing right after an arrow replaces the number
    }
  });
  field.addEventListener("keyup", (e) => e.stopPropagation());

  // press and move the mouse: the marker follows; taken as the new choice when the button is let go
  let dragging = false;
  const place = (e) => {
    const r = canvas.getBoundingClientRect();
    const hz = LO + ((e.clientX - r.left) / r.width) * (HI - LO) - 25; // the pointer is the middle of the 50 Hz
    manual = Math.max(LO, Math.min(HI - 50, Math.round(hz / 10) * 10));
    draw();
  };
  canvas.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    e.stopPropagation();
    dragging = true;
    try {
      canvas.setPointerCapture(e.pointerId);
    } catch (err) {}
    place(e);
  });
  canvas.addEventListener("pointermove", (e) => {
    if (dragging) place(e);
  });
  const drop = () => {
    if (dragging) {
      dragging = false;
      tell();
    }
  };
  canvas.addEventListener("pointerup", drop);
  canvas.addEventListener("pointercancel", drop);

  const bytes = (b64) => Uint8Array.from(atob(b64 || ""), (ch) => ch.charCodeAt(0));
  function add(row) {
    if (row.length !== N) return;
    recent.push(row);
    if (recent.length > 30) recent.shift();
    g.drawImage(canvas, 0, 0, N, H - 1, 0, 1, N, H - 1); // newest row on top
    const img = g.createImageData(N, 1);
    for (let i = 0; i < N; i++) {
      const v = row[i] / 255;
      img.data.set([Math.min(255, 8 + 500 * Math.max(0, v - 0.3)), Math.min(255, 18 + 330 * v), Math.min(255, 31 + 260 * v * (1 - v * 0.6)), 255], 4 * i);
    }
    g.putImageData(img, 0, 0);
  }
  window.hamrcFt8Wf = (m) => {
    free = m.free || free;
    if (m.rows !== undefined) {
      // the history, oldest first
      clear();
      for (const r of m.rows || []) add(bytes(r));
    } else add(bytes(m.row));
    draw();
  };
  window.hamrcFt8WfSession = (m) => {
    session = m;
    draw();
  };
  window.hamrcFt8TxHz = () => (shown && wide.matches ? manual : 0); // sent along with CQ (ft8tx.js's startCq)
  wide.addEventListener("change", () => {
    draw();
    ask(true);
  });
  draw();
})();
