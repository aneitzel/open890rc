// IARU band plan strip for the spectrum (desktop view only), ported from
// open705's bandplan.js (Nutzer-Wunsch, 2026-12-09: "bandplananzeige aus
// open705 übernehmen"). waterfall.js calls window.hamrcBandplanDraw() from
// its own overlay drawing; the IARU checkbox/settings overlay here are
// static markup in index.html (not JS-injected like open705's own pill),
// matching this project's own convention.
//
// Sources (official documents of IARU Region 1, as downloaded from iaru-r1.org):
//  - HF band plan, effective from 16 OCT 2020 (hf_r1_bandplan.pdf): 160 m to 10 m
//  - VHF Handbook V10.03 (February 2026): 50 - 54 MHz (page 34), 144 - 146 MHz (pages 38/39), 430 - 440 MHz (pages 41/42)
// The 70 cm plan of the Swiss USKA is the IARU Region 1 UHF plan (the USKA only adds national notes); the USKA's own PDF is behind a robot check and was not used.
// Frequencies in kHz in the table below (lo, hi); cat: cw = telegraphy, nb = narrow band / digital modes, all = all modes (SSB), bk = beacons,
// fm = FM / repeater / simplex channels, sat = satellite, sp = other (guard channels and so on). The text is what the strip shows when the segment is wide enough.
(() => {
  // IARU Region 1 (Europe, Africa, Middle East): HF band plan valid from 16 Oct 2020 and VHF Handbook V10.03 (the 70 cm segments are those of the Swiss USKA as well).
  const R1 = [
    // 160 m
    [1810, 1838, "cw", "CW"], [1838, 1840, "nb", "Digi"], [1840, 1843, "all", "Digi"], [1843, 2000, "all", "Alle Modi"],
    // 80 m
    [3500, 3510, "cw", "CW"], [3510, 3570, "cw", "CW"], [3570, 3600, "nb", "Digimodes"], [3600, 3650, "all", "SSB"], [3650, 3800, "all", "Alle Modi / SSB"],
    // 60 m
    [5351.5, 5354, "nb", "CW"], [5354, 5366, "all", "USB"], [5366, 5366.5, "nb", "WS"],
    // 40 m
    [7000, 7040, "cw", "CW"], [7040, 7050, "nb", "Digimodes"], [7050, 7060, "all", "Digi"], [7060, 7200, "all", "Alle Modi / SSB"],
    // 30 m
    [10100, 10130, "cw", "CW"], [10130, 10150, "nb", "Digimodes"],
    // 20 m
    [14000, 14070, "cw", "CW"], [14070, 14099, "nb", "Digimodes"], [14099, 14101, "bk", "IBP"], [14101, 14112, "all", "Digi"], [14112, 14350, "all", "Alle Modi / SSB"],
    // 17 m
    [18068, 18095, "cw", "CW"], [18095, 18109, "nb", "Digimodes"], [18109, 18111, "bk", "IBP"], [18111, 18168, "all", "Alle Modi / SSB"],
    // 15 m
    [21000, 21070, "cw", "CW"], [21070, 21110, "nb", "Digimodes"], [21110, 21120, "all", "Digi"], [21120, 21149, "nb", "Schmalband"], [21149, 21151, "bk", "IBP"], [21151, 21450, "all", "Alle Modi / SSB"],
    // 12 m
    [24890, 24915, "cw", "CW"], [24915, 24929, "nb", "Digimodes"], [24929, 24931, "bk", "IBP"], [24931, 24990, "all", "Alle Modi / SSB"],
    // 10 m
    [28000, 28070, "cw", "CW"], [28070, 28190, "nb", "Digimodes"], [28190, 28225, "bk", "Baken"], [28225, 28300, "all", "Baken"], [28300, 28320, "all", "Digi"],
    [28320, 29100, "all", "Alle Modi / SSB"], [29100, 29200, "fm", "FM Simplex"], [29200, 29300, "all", "Digi"], [29300, 29510, "sat", "Satelliten"],
    [29510, 29520, "sp", ""], [29520, 29590, "fm", "Relais RX"], [29590, 29620, "fm", "FM"], [29620, 29700, "fm", "Relais TX"],
    // 6 m (IARU R1 VHF Handbook, 50 - 54 MHz)
    [50000, 50030, "bk", "Baken"], [50030, 50100, "cw", "CW"], [50100, 50200, "all", "SSB (DX)"], [50200, 50300, "all", "SSB / CW"], [50300, 50400, "nb", "MGM / EME / MS"],
    [50400, 50500, "bk", "Baken"], [50500, 50700, "all", "Alle Modi / Digi"], [50700, 50900, "fm", "FM Relais TX"], [50900, 51200, "all", "Alle Modi"],
    [51200, 51400, "fm", "FM Relais RX"], [51400, 52000, "fm", "FM Simplex / Relais"], [52000, 54000, "all", "Alle Modi"],
    // 2 m (IARU R1 VHF Handbook, 144 - 146 MHz)
    [144000, 144025, "sat", "Sat"], [144025, 144100, "cw", "CW"], [144100, 144150, "nb", "CW / MGM"], [144150, 144400, "all", "SSB (144.300)"],
    [144400, 144491, "bk", "Baken"], [144491, 144500, "nb", "Exp"], [144500, 144794, "all", "Alle Modi"], [144794, 144962.5, "nb", "Digital / APRS"],
    [144975, 145194, "fm", "Relais RX"], [145194, 145206, "sat", "Raumfahrt"], [145206, 145562.5, "fm", "FM Simplex (145.500)"], [145575, 145793.5, "fm", "Relais TX"],
    [145794, 145806, "sat", "Raumfahrt"], [145806, 146000, "sat", "Satelliten"],
    // 70 cm (IARU R1 UHF plan, 430 - 440 MHz)
    [430000, 430400, "fm", "Relais TX"], [430400, 430925, "nb", "Digital"], [430925, 431050, "all", "Multimode"], [431050, 431975, "fm", "Relais RX"],
    [432000, 432400, "all", "CW / SSB"], [432400, 432491, "bk", "Baken"], [432491, 432600, "all", "Alle Modi"], [432600, 432987.5, "fm", "Relais RX (25 kHz)"],
    [433000, 433400, "fm", "Relais RX"], [433400, 433600, "fm", "FM Simplex (433.500)"], [433600, 434600, "all", "Alle Modi / Digi"], [434600, 434987.5, "fm", "Relais TX"],
    [435000, 436000, "sat", "Satelliten"], [436000, 438000, "sat", "Satelliten / DATV"], [438000, 438650, "nb", "Digital"], [438650, 439587.5, "fm", "Relais TX"],
    [439587.5, 439800, "all", "Alle Modi"], [439800, 440000, "nb", "Digital Links"],
  ];
  // IARU Region 2 (Americas): IARU Region 2 Band Plan, September 2020 (iaru.org). HF, 6 m, 2 m (144 - 148 MHz) and 70 cm (420 - 450 MHz); 1,25 m and up are left out.
  const R2 = [
    [1800, 1810, "nb", "Digi"], [1810, 1840, "cw", "CW"], [1840, 1850, "all", "SSB / Digi"], [1850, 2000, "all", "Alle Modi"],
    [3500, 3570, "cw", "CW"], [3570, 3600, "nb", "Digimodes"], [3600, 3800, "all", "SSB"], [3800, 4000, "all", "Alle Modi"],
    [5351.5, 5354, "nb", "CW"], [5354, 5366, "all", "Alle Modi"], [5366, 5366.5, "nb", "WS"],
    [7000, 7040, "cw", "CW"], [7040, 7050, "nb", "Digimodes"], [7050, 7060, "all", "Digi"], [7060, 7300, "all", "Alle Modi / SSB"],
    [10100, 10130, "cw", "CW"], [10130, 10150, "nb", "Digimodes"],
    [14000, 14070, "cw", "CW"], [14070, 14099, "nb", "Digimodes"], [14099, 14101, "bk", "IBP"], [14101, 14112, "all", "Digi"], [14112, 14350, "all", "Alle Modi / SSB"],
    [18068, 18095, "cw", "CW"], [18095, 18109, "nb", "Digimodes"], [18109, 18111, "bk", "IBP"], [18111, 18168, "all", "Alle Modi / SSB"],
    [21000, 21070, "cw", "CW"], [21070, 21149, "nb", "Digimodes"], [21149, 21151, "bk", "IBP"], [21151, 21450, "all", "Alle Modi / SSB"],
    [24890, 24915, "cw", "CW"], [24915, 24929, "nb", "Digimodes"], [24929, 24931, "bk", "IBP"], [24931, 24990, "all", "Alle Modi / SSB"],
    [28000, 28070, "cw", "CW"], [28070, 28190, "nb", "Digimodes"], [28190, 28225, "bk", "Baken"], [28225, 28300, "all", "Baken"], [28300, 28320, "all", "Digi"],
    [28320, 29000, "all", "Alle Modi / SSB"], [29000, 29200, "all", "AM bevorzugt"], [29200, 29300, "all", "Digi"], [29300, 29510, "sat", "Satelliten"],
    [29510, 29520, "sp", ""], [29520, 29590, "fm", "Relais RX"], [29590, 29620, "fm", "FM Ruf"], [29620, 29700, "fm", "Relais TX"],
    [50000, 50100, "bk", "Baken"], [50100, 50125, "all", "DX (50.110)"], [50125, 50400, "all", "CW / SSB / Digi"], [50400, 50500, "bk", "Baken"],
    [50500, 50800, "all", "Alle Modi"], [50800, 51000, "all", "Fernsteuerung"], [51000, 51110, "all", "DX"], [51110, 51480, "fm", "Relais RX"],
    [51500, 51600, "fm", "FM Simplex"], [51620, 51980, "fm", "Relais TX"], [52000, 52100, "fm", "IVG"], [52100, 54000, "all", "Alle Modi"],
    [144000, 144025, "sat", "Sat"], [144025, 144110, "cw", "CW / EME"], [144110, 144150, "nb", "CW / DM"], [144150, 144275, "all", "Weak Signal"],
    [144275, 144300, "bk", "Baken"], [144300, 144360, "all", "SSB (144.300)"], [144360, 144400, "nb", "APRS / DM"], [144400, 144500, "bk", "Baken"],
    [144500, 144600, "sp", "Lokal"], [144600, 144900, "fm", "Relais RX"], [144900, 145000, "fm", "FM"], [145000, 145100, "all", "IVG / Digi"],
    [145100, 145200, "sp", "Lokal"], [145200, 145500, "fm", "Relais TX"], [145500, 145790, "all", "Alle Modi"], [145800, 146000, "sat", "Satelliten"],
    [146000, 146390, "fm", "Relais RX"], [146390, 146600, "fm", "FM Ruf (146.520)"], [146600, 146990, "fm", "Relais TX"], [146990, 147400, "fm", "Relais RX"],
    [147400, 147590, "fm", "FM"], [147590, 148000, "fm", "Relais TX"],
    [420000, 432000, "all", "ATV"], [432000, 432025, "cw", "EME"], [432025, 432100, "nb", "CW / WS"], [432100, 432300, "all", "SSB / CW (432.100)"],
    [432300, 432420, "bk", "Baken"], [432420, 433000, "all", "CW / SSB / Digi"], [433000, 433050, "nb", "Digi"], [433050, 433100, "all", "IVG"],
    [433100, 435000, "sp", "Lokal"], [435000, 438000, "sat", "Satelliten"], [438000, 450000, "sp", "Lokal"],
  ];
  // IARU Region 3 (Asia / Pacific): document R3-004 Rev. 2, November 2024 (iaru-r3.org). HF, 6 m, 2 m and 70 cm.
  const R3 = [
    [1800, 1830, "cw", "CW"], [1830, 1840, "nb", "Schmalband"], [1840, 2000, "all", "Alle Modi"],
    [3500, 3535, "cw", "CW"], [3535, 3600, "all", "CW / Phone / Digi"], [3600, 3775, "all", "Alle Modi"], [3775, 3800, "all", "DX"], [3800, 3900, "all", "Alle Modi"],
    [5351.5, 5354, "nb", "CW"], [5354, 5366, "all", "Alle Modi"], [5366, 5366.5, "nb", "WS"],
    [7000, 7030, "cw", "CW"], [7030, 7060, "all", "CW / NB / Phone"], [7060, 7200, "all", "Alle Modi"],
    [10110, 10130, "cw", "CW"], [10130, 10150, "nb", "Digimodes"],
    [14000, 14070, "cw", "CW"], [14070, 14099, "nb", "Digimodes"], [14099, 14101, "bk", "IBP"], [14101, 14112, "all", "Digi / Phone"], [14112, 14350, "all", "CW / Phone"],
    [18068, 18095, "cw", "CW"], [18095, 18110, "nb", "Digimodes"], [18110, 18120, "all", "Phone (IBP 18.110)"], [18120, 18168, "all", "CW / Phone"],
    [21000, 21070, "cw", "CW"], [21070, 21150, "nb", "Digimodes"], [21150, 21450, "all", "CW / Phone"],
    [24890, 24915, "cw", "CW"], [24915, 24930, "nb", "Digimodes"], [24930, 24990, "all", "CW / Phone"],
    [28000, 28070, "cw", "CW"], [28070, 28190, "nb", "Digimodes"], [28190, 28225, "bk", "Baken"], [28225, 29100, "all", "Alle Modi"], [29100, 29300, "all", "Alle Modi"],
    [29300, 29510, "sat", "Satelliten"], [29510, 29590, "fm", "Relais RX"], [29590, 29620, "fm", "FM Ruf"], [29620, 29700, "fm", "Relais TX"],
    [50000, 50100, "cw", "CW / Baken"], [50100, 50500, "all", "CW / Phone / Digi"], [50500, 54000, "all", "Alle Modi"],
    [144000, 144025, "sat", "Schmalband / Sat"], [144025, 144035, "nb", "EME"], [144035, 145800, "all", "Alle Modi (144.100 DX)"], [145800, 146000, "sat", "Satelliten"],
    [146000, 148000, "all", "Alle Modi"],
    [430000, 431900, "all", "Alle Modi"], [431900, 432240, "nb", "EME / WS"], [432240, 435000, "all", "Alle Modi"], [435000, 438000, "sat", "Satelliten"], [438000, 440000, "all", "Alle Modi"],
  ];
  const PLANS = { r1: R1, r2: R2, r3: R3 };
  const COLORS = { cw: "#3b7bd8", nb: "#9a5bd6", all: "#2e9a68", bk: "#d98a1d", fm: "#16a6b4", sat: "#d2528a", sp: "#6b7480" };

  const KEY = "open890rc.bandplan";
  const ALPHA_KEY = KEY + ".transparency", POS_KEY = KEY + ".pos", REGION_KEY = KEY + ".region";
  const HEIGHT_KEY = KEY + ".height", FONT_KEY = KEY + ".font";
  let on = false;
  try { on = localStorage.getItem(KEY) === "1"; } catch {}
  let region = "r1"; // IARU region: r1 Europe / Africa, r2 Americas, r3 Asia / Pacific
  try { const r = localStorage.getItem(REGION_KEY); if (r === "r1" || r === "r2" || r === "r3") region = r; } catch {}
  let transp = 45, pos = "top", stripH = 23, fontPx = 13; // defaults; strip height and text size in CSS pixels
  const num = (key, lo, hi, def) => { try { const t = localStorage.getItem(key); if (t !== null && Number(t) >= lo && Number(t) <= hi) return Number(t); } catch {} return def; };
  stripH = num(HEIGHT_KEY, 8, 48, stripH);
  fontPx = num(FONT_KEY, 7, 32, fontPx);
  try {
    const t = localStorage.getItem(ALPHA_KEY);
    if (t !== null && Number(t) >= 0 && Number(t) <= 90) transp = Number(t);
    const p = localStorage.getItem(POS_KEY);
    if (p === "top" || p === "bottom" || p === "divider") pos = p;
  } catch {}

  // Called by waterfall.js's drawOverlay, right after drawSpectrumGrid: ctx =
  // the overlay's 2D context, W/H = overlay width/height in backing pixels,
  // specRows = the spectrum trace's own height in that same overlay's backing
  // rows (H - specRows is the waterfall's own backing rows below it), sx/sy =
  // CSS-pixel-per-backing-pixel stretch factors (as already computed by
  // drawOverlay for its own corner-label text), startHz/endHz = the displayed
  // span's edges. Segment rectangles are filled directly in backing-pixel
  // space (a slightly stretched rect is not a legibility problem); labels are
  // drawn in CSS-pixel space (scale(1/sx, 1/sy)) to avoid the same text
  // distortion the corner frequency labels had before (see waterfall.js's own
  // comment on that).
  window.hamrcBandplanDraw = (ctx, W, H, specRows, sx, sy, startHz, endHz) => {
    if (!on || !(endHz > startHz)) return;
    const span = endHz - startHz;
    const Hback = Math.min(stripH / sy, pos === "divider" ? H - specRows : specRows);
    // "divider" (Nutzer-Wunsch 2026-12-09): in the waterfall itself, right
    // below the scope-divider line between spectrum and waterfall — not
    // inside the spectrum trace area like "top"/"bottom".
    const y = pos === "top" ? 17 / sy : pos === "divider" ? specRows + 2 / sy : Math.max(0, specRows - Hback - 2 / sy);
    for (const [lo, hi, cat, label] of PLANS[region]) {
      const a = lo * 1000, b = hi * 1000;
      if (b <= startHz || a >= endHz) continue;
      const x0 = Math.max(0, ((a - startHz) / span) * W);
      const x1 = Math.min(W, ((b - startHz) / span) * W);
      if (x1 - x0 < 1) continue;
      ctx.save();
      ctx.globalAlpha = 1 - transp / 100;
      ctx.fillStyle = COLORS[cat] || COLORS.sp;
      ctx.fillRect(x0, y, x1 - x0 - (x1 - x0 > 3 ? 1 : 0), Hback); // a thin gap between neighbours
      ctx.restore();
      if (!label) continue;
      // Nutzer-Wunsch 2026-12-15: "ich merke wenn die sprache umgestellt wird, sieht man
      // trotzdem 'alle modi' in deutsch" -- these labels are canvas text, not DOM text, so
      // i18n.js's own automatic DOM-walker (which only touches text nodes/title/placeholder/
      // aria-label attributes) never sees them; translate explicitly via window.t (same
      // function app.js already uses for other canvas/SVG text, e.g. the filter-graph tooltip)
      // right before drawing, not once at PLANS-table-definition time, so a later language
      // switch is picked up on the very next redraw. Same translated string for BOTH the fit
      // check and the actual draw, since translated text can be a different width than German.
      const txt = window.t ? window.t(label) : label;
      const x0css = x0 * sx, x1css = x1 * sx;
      ctx.save();
      ctx.scale(1 / sx, 1 / sy);
      ctx.font = `400 ${fontPx}px system-ui, sans-serif`;
      ctx.textBaseline = "middle";
      ctx.textAlign = "center";
      if (x1css - x0css > ctx.measureText(txt).width + 8) {
        ctx.fillStyle = "#06090c";
        ctx.fillText(txt, (x0css + x1css) / 2, (y + Hback / 2) * sy);
      }
      ctx.restore();
    }
  };

  // ---- toggle button (same style as the Speed/"Hi" button, Nutzer-Wunsch
  // 2026-12-09) + long-press settings.
  const button = document.getElementById("iaru-button");
  if (!button) return;
  button.classList.toggle("active", on);
  button.addEventListener("click", () => {
    on = !on;
    button.classList.toggle("active", on);
    try { localStorage.setItem(KEY, on ? "1" : "0"); } catch {}
    window.hamrcRedrawScope?.();
  });

  const ov = document.getElementById("bandplan-overlay");
  if (ov && typeof onLongPress === "function") {
    const regionSel = document.getElementById("bandplan-region");
    const alphaSlider = document.getElementById("bandplan-alpha-slider"), alphaVal = document.getElementById("bandplan-alpha-value");
    const heightSlider = document.getElementById("bandplan-height-slider"), heightVal = document.getElementById("bandplan-height-value");
    const fontSlider = document.getElementById("bandplan-font-slider"), fontVal = document.getElementById("bandplan-font-value");
    const posTop = document.getElementById("bandplan-pos-top"), posBottom = document.getElementById("bandplan-pos-bottom");
    const posDivider = document.getElementById("bandplan-pos-divider");

    function showPos() {
      posTop.classList.toggle("active", pos === "top");
      posBottom.classList.toggle("active", pos === "bottom");
      posDivider.classList.toggle("active", pos === "divider");
    }
    function refreshOverlay() {
      regionSel.value = region;
      alphaSlider.value = String(transp);
      alphaVal.textContent = transp + "%";
      heightSlider.value = String(stripH);
      heightVal.textContent = stripH + " px";
      fontSlider.value = String(fontPx);
      fontVal.textContent = fontPx + " px";
      showPos();
    }

    regionSel.addEventListener("change", () => {
      region = regionSel.value;
      try { localStorage.setItem(REGION_KEY, region); } catch {}
      window.hamrcRedrawScope?.();
    });
    alphaSlider.addEventListener("input", () => {
      transp = Number(alphaSlider.value);
      alphaVal.textContent = transp + "%";
      try { localStorage.setItem(ALPHA_KEY, String(transp)); } catch {}
      window.hamrcRedrawScope?.();
    });
    heightSlider.addEventListener("input", () => {
      stripH = Number(heightSlider.value);
      heightVal.textContent = stripH + " px";
      try { localStorage.setItem(HEIGHT_KEY, String(stripH)); } catch {}
      window.hamrcRedrawScope?.();
    });
    fontSlider.addEventListener("input", () => {
      fontPx = Number(fontSlider.value);
      fontVal.textContent = fontPx + " px";
      try { localStorage.setItem(FONT_KEY, String(fontPx)); } catch {}
      window.hamrcRedrawScope?.();
    });
    for (const [btn, p] of [[posTop, "top"], [posBottom, "bottom"], [posDivider, "divider"]]) {
      btn.addEventListener("click", () => {
        pos = p;
        try { localStorage.setItem(POS_KEY, p); } catch {}
        showPos();
        window.hamrcRedrawScope?.();
      });
      // Nutzer-Report 2026-12-15: pressing "Unten"/"Wasserfall" also visibly "pressed" the
      // unrelated "Oben" button -- native :active is neutralized for this whole group in
      // style.css (#bandplan-pos-buttons button:active), this explicit, per-button pointer
      // tracking is what actually drives the pressed look now, strictly scoped to e.target
      // (the exact element the pointer is down on), so it cannot visually affect a sibling
      // no matter what quirk made native :active do that.
      for (const ev of ["pointerup", "pointercancel", "pointerleave"]) {
        btn.addEventListener(ev, () => btn.classList.remove("pressed"));
      }
      btn.addEventListener("pointerdown", (e) => {
        if (e.button > 0) return;
        btn.classList.add("pressed");
      });
    }
    document.getElementById("bandplan-overlay-close")?.addEventListener("click", () => { ov.hidden = true; });

    onLongPress(button, () => {
      refreshOverlay();
      ov.hidden = false;
    });
  }
})();
