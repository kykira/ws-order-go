document.addEventListener("DOMContentLoaded", async () => {
  initRhineChrome();
  if (!(await ensureAuth())) return;
  initConfig(); initActions(); initLogs(); initOrders();
});

// ── Rhine Lab Terminal Chrome (Theme, Clock, Boot Sequence, Section Toggle) ──

let bootRafId = 0;
let bootHoldTimer = 0;
let bootCloseTimer = 0;

function isBootEnabled() {
  try {
    return localStorage.getItem("rhine.bootEnabled") !== "0";
  } catch (e) {
    return true;
  }
}

function setBootEnabled(enabled) {
  try { localStorage.setItem("rhine.bootEnabled", enabled ? "1" : "0"); } catch (e) {}
  const lbl = $("rl-boot-label");
  if (lbl) lbl.textContent = enabled ? "BOOT:ON" : "BOOT:OFF";
}

function dismissRhineBoot(immediate) {
  const ov = $("rl-boot-overlay");
  if (bootRafId) { cancelAnimationFrame(bootRafId); bootRafId = 0; }
  if (bootHoldTimer) { clearTimeout(bootHoldTimer); bootHoldTimer = 0; }
  if (bootCloseTimer) { clearTimeout(bootCloseTimer); bootCloseTimer = 0; }
  if (!ov) return;
  if (immediate) {
    document.documentElement.removeAttribute("data-boot");
    ov.classList.remove("is-open", "is-closing");
    return;
  }
  if (!ov.classList.contains("is-open") && document.documentElement.getAttribute("data-boot") !== "on") return;
  ov.classList.add("is-closing");
  bootCloseTimer = setTimeout(() => {
    document.documentElement.removeAttribute("data-boot");
    ov.classList.remove("is-open", "is-closing");
  }, 400);
}

function playRhineBoot() {
  const ov = $("rl-boot-overlay");
  if (!ov) return;
  const reduce = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  if (reduce) { dismissRhineBoot(true); return; }
  if (bootRafId) cancelAnimationFrame(bootRafId);
  if (bootHoldTimer) clearTimeout(bootHoldTimer);
  if (bootCloseTimer) clearTimeout(bootCloseTimer);

  ov.classList.remove("is-closing");
  ov.classList.add("is-open");
  document.documentElement.setAttribute("data-boot", "on");

  // Restart SVG stroke & line CSS animations cleanly on replay
  ov.querySelectorAll(".rl-boot-path, .rl-boot-line").forEach(node => {
    node.style.animation = "none";
    void node.offsetWidth;
    node.style.animation = "";
  });

  const bar = $("rl-boot-bar");
  const pct = $("rl-boot-pct");
  const st = $("rl-boot-status");
  const duration = 1150;
  const start = performance.now();
  if (st) st.textContent = "DECRYPTING INTERFACE...";

  const step = (now) => {
    const t = Math.min(1, (now - start) / duration);
    const eased = 1 - Math.pow(1 - t, 3);
    const val = Math.round(eased * 100);
    if (bar) bar.style.width = `${val}%`;
    if (pct) pct.textContent = `${String(val).padStart(2, "0")}%`;
    if (st && val >= 70 && val < 100) st.textContent = "SYNCING EXECUTION NODES...";
    if (t < 1) {
      bootRafId = requestAnimationFrame(step);
    } else {
      bootRafId = 0;
      if (st) st.textContent = "ACCESS GRANTED // READY";
      bootHoldTimer = setTimeout(() => dismissRhineBoot(false), 240);
    }
  };
  bootRafId = requestAnimationFrame(step);
}

function initRhineChrome() {
  const root = document.documentElement;
  const btn = $("rl-theme-toggle");
  const label = $("rl-theme-label");
  const syncThemeLabel = () => {
    const dark = root.getAttribute("data-theme") === "dark";
    if (label) label.textContent = dark ? "DARK" : "LIGHT";
  };
  syncThemeLabel();
  btn?.addEventListener("click", () => {
    const next = root.getAttribute("data-theme") === "dark" ? "light" : "dark";
    root.setAttribute("data-theme", next);
    try { localStorage.setItem("rhine.theme", next); } catch (e) {}
    syncThemeLabel();
  });

  // Boot sequence toggle & controls
  const bootEnabled = isBootEnabled();
  setBootEnabled(bootEnabled);
  $("rl-boot-toggle")?.addEventListener("click", () => {
    const next = !isBootEnabled();
    setBootEnabled(next);
    if (next) {
      playRhineBoot();
    } else {
      dismissRhineBoot(true);
      showToast("已关闭终端开机动画");
    }
  });
  $("rl-boot-enter")?.addEventListener("click", () => dismissRhineBoot(false));
  $("rl-boot-disable")?.addEventListener("click", () => {
    setBootEnabled(false);
    dismissRhineBoot(false);
    showToast("已关闭终端开机动画");
  });
  document.addEventListener("keydown", (e) => {
    const ov = $("rl-boot-overlay");
    const active = ov && (ov.classList.contains("is-open") || root.getAttribute("data-boot") === "on");
    if (!active) return;
    if (e.key === "Escape" || e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      dismissRhineBoot(false);
    }
  });

  const clockEl = $("rl-clock");
  if (clockEl) {
    const tick = () => {
      clockEl.textContent = new Date().toLocaleTimeString("zh-CN", { hour12: false });
    };
    tick();
    setInterval(tick, 1000);
  }

  initRhineCockpit();
  initPnlCalendarControls();

  if (bootEnabled) {
    playRhineBoot();
  } else {
    dismissRhineBoot(true);
  }
}

let configDirty = false;

function markConfigDirty(dirty) {
  configDirty = !!dirty;
  const bar = $("rl-dirty-bar");
  if (bar) bar.classList.toggle("hidden", !configDirty);
}

function initRhineCockpit() {
  const sheets = [...document.querySelectorAll(".rl-sheet[id]")];
  const railItems = [...document.querySelectorAll(".rl-rail-item[data-nav-target]")];
  const viewBtns = [...document.querySelectorAll("[data-view-btn]")];
  let activeSecId = sheets[0]?.id || "sec-assets";
  let currentView = "all";
  let observer = null;
  let visibleSet = new Set();
  let manualLockUntil = 0;

  const setActiveSection = (secId) => {
    const target = sheets.find(s => s.id === secId);
    if (!target) return;
    activeSecId = secId;
    const idx = target.getAttribute("data-sec-index") || "01";
    const curEl = $("rl-rail-counter");
    if (curEl) curEl.textContent = idx;
    let activeBtn = null;
    railItems.forEach(item => {
      const on = item.getAttribute("data-nav-target") === secId;
      item.classList.toggle("is-active", on);
      if (on) activeBtn = item;
    });
    if (activeBtn && window.innerWidth < 1024) {
      const nav = activeBtn.closest(".rl-rail-nav");
      if (nav && nav.scrollWidth > nav.clientWidth) {
        const targetLeft = activeBtn.offsetLeft - (nav.clientWidth - activeBtn.offsetWidth) / 2;
        nav.scrollTo({ left: Math.max(0, targetLeft), behavior: "smooth" });
      }
    }
  };

  const rebuildObserver = () => {
    if (observer) observer.disconnect();
    visibleSet = new Set();
    if (typeof IntersectionObserver !== "function") return;
    const visibleSheets = sheets.filter(s => !s.classList.contains("is-view-hidden"));
    observer = new IntersectionObserver((entries) => {
      entries.forEach(entry => {
        if (entry.isIntersecting) visibleSet.add(entry.target.id);
        else visibleSet.delete(entry.target.id);
      });
      if (Date.now() < manualLockUntil) return;
      const first = visibleSheets.find(s => visibleSet.has(s.id));
      if (first) setActiveSection(first.id);
    }, { rootMargin: "-14% 0px -58% 0px", threshold: [0, 0.1, 0.35] });
    visibleSheets.forEach(s => observer.observe(s));
  };

  const applyViewMode = (mode, persist = true) => {
    currentView = ["all", "live", "config"].includes(mode) ? mode : "all";
    if (persist) {
      try { localStorage.setItem("rhine.view", currentView); } catch (e) {}
    }
    viewBtns.forEach(btn => {
      const on = btn.getAttribute("data-view-btn") === currentView;
      btn.classList.toggle("is-active", on);
      btn.setAttribute("aria-selected", on ? "true" : "false");
    });
    sheets.forEach(sheet => {
      const grp = sheet.getAttribute("data-view-group");
      const hide = currentView !== "all" && grp !== currentView;
      sheet.classList.toggle("is-view-hidden", hide);
    });
    railItems.forEach(item => {
      const grp = item.getAttribute("data-nav-group");
      const dim = currentView !== "all" && grp !== currentView;
      item.classList.toggle("is-dimmed", dim);
    });
    const visibleSheets = sheets.filter(s => !s.classList.contains("is-view-hidden"));
    if (visibleSheets.length && !visibleSheets.some(s => s.id === activeSecId)) {
      setActiveSection(visibleSheets[0].id);
    }
    rebuildObserver();
  };

  viewBtns.forEach(btn => {
    btn.addEventListener("click", () => {
      applyViewMode(btn.getAttribute("data-view-btn") || "all", true);
      window.scrollTo({ top: 0, behavior: "smooth" });
    });
  });

  railItems.forEach(item => {
    item.addEventListener("click", () => {
      const targetId = item.getAttribute("data-nav-target");
      const grp = item.getAttribute("data-nav-group");
      if (!targetId) return;
      if (currentView !== "all" && currentView !== grp) {
        applyViewMode("all", true);
      }
      const el = $(targetId);
      if (!el) return;
      manualLockUntil = Date.now() + 650;
      setActiveSection(targetId);
      el.scrollIntoView({ behavior: "smooth", block: "start" });
    });
  });

  // Bottom-of-page fallback so the final visible section activates cleanly
  window.addEventListener("scroll", () => {
    if (Date.now() < manualLockUntil) return;
    const nearBottom = window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 24;
    if (!nearBottom) return;
    const visibleSheets = sheets.filter(s => !s.classList.contains("is-view-hidden"));
    if (visibleSheets.length) setActiveSection(visibleSheets[visibleSheets.length - 1].id);
  }, { passive: true });

  // Unsaved bar save button delegates to primary save handler
  $("rl-dirty-save")?.addEventListener("click", () => $("btn-save-config")?.click());

  // Cmd/Ctrl+S quick save when authenticated
  document.addEventListener("keydown", (e) => {
    if (!(e.metaKey || e.ctrlKey) || e.key.toLowerCase() !== "s") return;
    const loginOv = $("login-overlay");
    if (loginOv && !loginOv.classList.contains("hidden")) return;
    e.preventDefault();
    $("btn-save-config")?.click();
  });

  // Track unsaved edits across all config sections
  const canvas = document.querySelector(".rl-canvas");
  const onConfigEdit = (e) => {
    if (e.target?.closest('.rl-sheet[data-view-group="config"]')) {
      markConfigDirty(true);
    }
  };
  canvas?.addEventListener("input", onConfigEdit);
  canvas?.addEventListener("change", onConfigEdit);

  let savedView = "all";
  try { savedView = localStorage.getItem("rhine.view") || "all"; } catch (e) {}
  applyViewMode(savedView, false);
}

window.toggleSection = function (btn, selector) {
  const section = btn?.closest("section");
  const body = section?.querySelector(selector);
  if (!body) return;
  const hidden = body.classList.toggle("hidden");
  btn.setAttribute("aria-expanded", hidden ? "false" : "true");
};

let stateTasks = [];
let stateUpstreams = [];
let stateStrategies = [];

// ── Auth ──

async function ensureAuth() {
  try {
    const r = await fetch("/api/config");
    if (r.status === 401) { showLogin(); return false; }
    return true;
  } catch (e) { showLogin(); return false; }
}

function showLogin() {
  dismissRhineBoot(true);
  const ov = $("login-overlay"); if (!ov) return;
  ov.classList.remove("hidden");
  const pwd = $("login-password");
  if (pwd) {
    pwd.focus();
    pwd.addEventListener("keydown", e => { if (e.key === "Enter") submitLogin(); });
  }
  $("login-submit")?.addEventListener("click", submitLogin);
}

async function submitLogin() {
  const pwd = $("login-password")?.value || "";
  const err = $("login-error");
  try {
    const r = await fetch("/api/login", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ password: pwd }) });
    if (r.ok) { location.reload(); return; }
    if (err) err.classList.remove("hidden");
  } catch (e) {
    if (err) { err.textContent = "登录失败"; err.classList.remove("hidden"); }
  }
}

async function apiGet(p) { const r = await fetch(p); if (!r.ok) throw new Error(r.status); return r.json(); }
async function apiPost(p, b) {
  const r = await fetch(p, { method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify(b??{}) });
  if (!r.ok) { const m = await r.text().catch(()=>""); throw new Error(`${r.status} ${m}`); }
  try { return await r.json(); } catch { return {}; }
}

function $(id) { return document.getElementById(id); }
function rid(p) { return p+"-"+Math.random().toString(36).slice(2,8); }
function esc(s) { return String(s||"").replace(/&/g,"&amp;").replace(/</g,"&lt;").replace(/>/g,"&gt;").replace(/"/g,"&quot;"); }
function getVal(id) { const e=$(id); return e?e.value:""; }
function setVal(id,v) { const e=$(id); if(e)e.value=v??""; }
function isChk(id) { const e=$(id); return !!(e&&e.checked); }
function setChk(id,v) { const e=$(id); if(e)e.checked=!!v; }

// ── Init ──

function initConfig() {
  loadConfig().catch(console.error);
  updateWSStatus();
  setInterval(updateWSStatus, 3000);
  setInterval(() => { loadBalances().catch(console.error); loadSummary().catch(console.error); }, 10000);
}

let stateSummary = null;
let pnlViewMode = "calendar";
let pnlCalYear = new Date().getFullYear();
let pnlCalMonth = new Date().getMonth() + 1;
let pnlSelectedDate = "";
let pnlHeightCleanup = null;

function prefersReducedMotion() {
  return !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
}

function animatePnlStageHeight(mutateFn) {
  const stage = $("summary-pnl-stage");
  if (!stage || prefersReducedMotion()) {
    mutateFn();
    return;
  }

  if (pnlHeightCleanup) {
    pnlHeightCleanup(false);
    pnlHeightCleanup = null;
  }

  const startHeight = stage.getBoundingClientRect().height;
  stage.style.transition = "none";
  stage.style.height = `${startHeight}px`;
  stage.classList.add("is-resizing");

  mutateFn();

  stage.style.height = "auto";
  const endHeight = stage.getBoundingClientRect().height;

  if (Math.abs(endHeight - startHeight) < 1) {
    stage.style.height = "";
    stage.style.transition = "";
    stage.classList.remove("is-resizing");
    return;
  }

  stage.style.height = `${startHeight}px`;
  void stage.offsetHeight;
  stage.style.transition = "";
  stage.style.height = `${endHeight}px`;

  let timer = 0;
  const finish = (resetStyle = true) => {
    if (timer) { clearTimeout(timer); timer = 0; }
    stage.removeEventListener("transitionend", onEnd);
    if (resetStyle) {
      stage.style.height = "";
      stage.classList.remove("is-resizing");
    }
    if (pnlHeightCleanup === finish) pnlHeightCleanup = null;
  };
  const onEnd = (e) => {
    if (e.target === stage && e.propertyName === "height") finish(true);
  };
  pnlHeightCleanup = finish;
  stage.addEventListener("transitionend", onEnd);
  timer = setTimeout(() => finish(true), 380);
}

function replayAnimClass(el, cls) {
  if (!el || prefersReducedMotion()) return;
  el.classList.remove("rl-anim-view-in", "rl-anim-slide-prev", "rl-anim-slide-next", "rl-anim-fade-in", "rl-anim-detail-in");
  void el.offsetWidth;
  el.classList.add(cls);
}

function initPnlCalendarControls() {
  try {
    const saved = localStorage.getItem("rhine.pnlMode");
    if (saved === "recent" || saved === "calendar") pnlViewMode = saved;
  } catch (e) {}

  document.querySelectorAll("[data-pnl-mode]").forEach(btn => {
    btn.addEventListener("click", () => {
      const mode = btn.getAttribute("data-pnl-mode") === "recent" ? "recent" : "calendar";
      if (mode === pnlViewMode) return;
      try { localStorage.setItem("rhine.pnlMode", mode); } catch (e) {}
      animatePnlStageHeight(() => {
        pnlViewMode = mode;
        renderPnlSection();
      });
      const targetView = $(mode === "calendar" ? "summary-daily-calendar" : "summary-daily-list");
      replayAnimClass(targetView, "rl-anim-view-in");
    });
  });

  const shiftMonth = (delta) => {
    let y = pnlCalYear;
    let m = pnlCalMonth + delta;
    while (m < 1) { m += 12; y -= 1; }
    while (m > 12) { m -= 12; y += 1; }
    animatePnlStageHeight(() => {
      pnlCalYear = y;
      pnlCalMonth = m;
      pnlSelectedDate = "";
      renderPnlCalendar();
    });
    replayAnimClass($("pnl-cal-grid"), delta < 0 ? "rl-anim-slide-prev" : "rl-anim-slide-next");
    replayAnimClass($("pnl-cal-summary"), "rl-anim-fade-in");
  };

  $("pnl-cal-prev")?.addEventListener("click", () => shiftMonth(-1));
  $("pnl-cal-next")?.addEventListener("click", () => shiftMonth(1));
  $("pnl-cal-today")?.addEventListener("click", () => {
    const now = new Date();
    const targetY = now.getFullYear();
    const targetM = now.getMonth() + 1;
    if (pnlCalYear === targetY && pnlCalMonth === targetM) return;
    const goingBack = (targetY * 12 + targetM) < (pnlCalYear * 12 + pnlCalMonth);
    animatePnlStageHeight(() => {
      pnlCalYear = targetY;
      pnlCalMonth = targetM;
      pnlSelectedDate = "";
      renderPnlCalendar();
    });
    replayAnimClass($("pnl-cal-grid"), goingBack ? "rl-anim-slide-prev" : "rl-anim-slide-next");
    replayAnimClass($("pnl-cal-summary"), "rl-anim-fade-in");
  });

  $("pnl-cal-grid")?.addEventListener("click", (e) => {
    const cell = e.target.closest(".rl-cal-cell[data-cal-date]");
    if (!cell) return;
    const date = cell.getAttribute("data-cal-date") || "";
    const opening = pnlSelectedDate !== date;
    animatePnlStageHeight(() => {
      pnlSelectedDate = opening ? date : "";
      renderPnlCalendar();
    });
    if (opening) replayAnimClass($("pnl-cal-detail"), "rl-anim-detail-in");
  });

  renderPnlSection();
}

function formatCalCellProfit(val) {
  const v = Math.abs(val) < 0.005 ? 0 : val;
  const sign = v >= 0 ? "+" : "-";
  const abs = Math.abs(v);
  if (abs >= 10000) return `${sign}${(abs / 1000).toFixed(1)}k`;
  if (abs >= 1000) return `${sign}${Math.round(abs)}`;
  if (abs >= 100) return `${sign}${abs.toFixed(1)}`;
  return `${sign}${abs.toFixed(2)}`;
}

function formatSignedMoney(val) {
  const v = Math.abs(val) < 0.005 ? 0 : val;
  const sign = v >= 0 ? "+" : "-";
  return `${sign}${Math.abs(v).toFixed(2)}`;
}

function renderPnlSection() {
  const isCal = pnlViewMode === "calendar";
  const titleEl = $("summary-pnl-title");
  if (titleEl) {
    titleEl.textContent = isCal ? "MONTHLY PNL // 月度收益日历" : "RECENT 5D PNL // 最近 5 日收益";
  }
  const sw = $("rl-pnl-switch");
  if (sw) sw.setAttribute("data-active", pnlViewMode);
  document.querySelectorAll("[data-pnl-mode]").forEach(btn => {
    const on = btn.getAttribute("data-pnl-mode") === pnlViewMode;
    btn.classList.toggle("is-active", on);
    btn.setAttribute("aria-selected", on ? "true" : "false");
  });
  $("summary-daily-list")?.classList.toggle("hidden", isCal);
  $("summary-daily-calendar")?.classList.toggle("hidden", !isCal);

  renderRecentDailyList();
  renderPnlCalendar();
}

function renderRecentDailyList() {
  const listEl = $("summary-daily-list");
  if (!listEl) return;
  if (!stateSummary) { listEl.textContent = "--"; return; }
  const days = Array.isArray(stateSummary.recentDays) ? stateSummary.recentDays : [];
  if (!days.length) {
    listEl.innerHTML = '<div class="rl-empty-box">WAITING // 等待 24 点记录基准</div>';
    return;
  }
  listEl.innerHTML = days.map(d => {
    const profit = parseFloat(d.profit) || 0;
    const isPos = profit >= 0;
    const sign = isPos ? "+" : "";
    return `<div class="rl-daily-row">
      <span class="rl-daily-date">${esc(d.date)}</span>
      <span class="rl-daily-base">BASE ${esc(d.baseline)}</span>
      <span class="rl-daily-profit ${isPos ? "is-up" : "is-down"}">${sign}${esc(d.profit)}</span>
    </div>`;
  }).join("");
}

function renderPnlCalendar() {
  const gridEl = $("pnl-cal-grid");
  const monthEl = $("pnl-cal-month");
  const sumEl = $("pnl-cal-summary");
  const todayBtn = $("pnl-cal-today");
  const detailEl = $("pnl-cal-detail");
  if (!gridEl) return;

  const pad2 = n => String(n).padStart(2, "0");
  const ym = `${pnlCalYear}-${pad2(pnlCalMonth)}`;
  if (monthEl) monthEl.textContent = ym;

  const now = new Date();
  const todayStr = `${now.getFullYear()}-${pad2(now.getMonth() + 1)}-${pad2(now.getDate())}`;
  const isCurrentMonth = pnlCalYear === now.getFullYear() && pnlCalMonth === (now.getMonth() + 1);
  if (todayBtn) todayBtn.disabled = isCurrentMonth;

  const allDays = Array.isArray(stateSummary?.dailyProfits)
    ? stateSummary.dailyProfits
    : (Array.isArray(stateSummary?.recentDays) ? stateSummary.recentDays : []);
  const dayMap = new Map();
  allDays.forEach(d => {
    if (d && d.date) dayMap.set(String(d.date), d);
  });

  const monthPrefix = `${ym}-`;
  let monthSum = 0;
  let recordedDays = 0;
  let winDays = 0;
  let lossDays = 0;
  dayMap.forEach((d, date) => {
    if (!date.startsWith(monthPrefix)) return;
    const p = parseFloat(d.profit) || 0;
    monthSum += p;
    recordedDays += 1;
    if (p >= 0) winDays += 1;
    else lossDays += 1;
  });

  if (sumEl) {
    if (recordedDays > 0) {
      const isPos = monthSum >= -0.0049;
      sumEl.innerHTML = `<span class="rl-cal-sum-label">当月总收益</span>` +
        `<span class="rl-cal-sum-val ${isPos ? "is-up" : "is-down"}">${formatSignedMoney(monthSum)} USDT</span>` +
        `<span class="rl-cal-sum-meta">${recordedDays}天 · 盈${winDays}/亏${lossDays}</span>`;
    } else {
      sumEl.innerHTML = `<span class="rl-cal-sum-label">当月总收益</span>` +
        `<span class="rl-cal-sum-val is-muted">暂无记录</span>`;
    }
  }

  const firstDow = (new Date(pnlCalYear, pnlCalMonth - 1, 1).getDay() + 6) % 7; // Mon=0 .. Sun=6
  const daysInMonth = new Date(pnlCalYear, pnlCalMonth, 0).getDate();
  const totalCells = Math.ceil((firstDow + daysInMonth) / 7) * 7;
  const cells = [];

  for (let i = 0; i < firstDow; i++) {
    cells.push('<div class="rl-cal-cell is-empty" aria-hidden="true"></div>');
  }

  for (let day = 1; day <= daysInMonth; day++) {
    const dateStr = `${ym}-${pad2(day)}`;
    const rec = dayMap.get(dateStr);
    const isToday = dateStr === todayStr;
    const isSelected = pnlSelectedDate === dateStr;
    if (rec) {
      const profit = parseFloat(rec.profit) || 0;
      const isPos = profit >= -0.0049;
      const cls = `rl-cal-cell is-has-data ${isPos ? "is-up" : "is-down"}${isToday ? " is-today" : ""}${isSelected ? " is-selected" : ""}`;
      const exact = formatSignedMoney(profit);
      const tip = `${dateStr} | 收益 ${exact} USDT | 基准 ${rec.baseline || "0.00"}`;
      cells.push(`<button type="button" class="${cls}" data-cal-date="${dateStr}" title="${esc(tip)}">` +
        `<span class="rl-cal-day">${day}</span>` +
        `<span class="rl-cal-val">${esc(formatCalCellProfit(profit))}</span>` +
      `</button>`);
    } else {
      const cls = `rl-cal-cell is-nodata${isToday ? " is-today" : ""}`;
      cells.push(`<div class="${cls}">` +
        `<span class="rl-cal-day">${day}</span>` +
        `<span class="rl-cal-val">—</span>` +
      `</div>`);
    }
  }

  const trailing = totalCells - firstDow - daysInMonth;
  for (let i = 0; i < trailing; i++) {
    cells.push('<div class="rl-cal-cell is-empty" aria-hidden="true"></div>');
  }
  gridEl.innerHTML = cells.join("");

  if (detailEl) {
    const selRec = pnlSelectedDate && pnlSelectedDate.startsWith(monthPrefix) ? dayMap.get(pnlSelectedDate) : null;
    if (selRec) {
      const p = parseFloat(selRec.profit) || 0;
      const isPos = p >= -0.0049;
      detailEl.classList.remove("hidden");
      detailEl.innerHTML = `<span class="rl-mono font-semibold" style="color:var(--rl-ink)">${esc(selRec.date)}</span>` +
        `<span class="rl-mono" style="color:var(--rl-ink-3)">基准 ${esc(selRec.baseline)}</span>` +
        `<span class="rl-cal-detail-val ${isPos ? "is-up" : "is-down"}">当日收益 ${formatSignedMoney(p)} USDT</span>`;
    } else {
      detailEl.classList.add("hidden");
      detailEl.innerHTML = "";
    }
  }
}

async function loadSummary() {
  stateSummary = await apiGet("/api/balances/summary");
  renderPnlSection();
}

async function loadBalances() {
  const data = await apiGet("/api/balances");
  for (const [taskId, info] of Object.entries(data || {})) {
    const el = document.getElementById(`balance-${taskId}`);
    if (!el) continue;
    if (info.error) {
      el.textContent = "余额 ⚠️";
      el.title = info.error;
      el.className = "rl-tag rl-tag-down";
      continue;
    }
    el.textContent = `总 ${info.total || "0.00"}`;
    el.title = `总 ${info.total || "0.00"} · 更新 ${new Date(info.updatedAt).toLocaleTimeString()}`;
    el.className = "rl-tag rl-tag-up";
  }

  const balanceTasks = enabledBalanceTasks();
  const enabledIds = new Set(balanceTasks.map(t => t.id));
  const entries = Object.entries(data || {}).filter(([id]) => enabledIds.has(id));
  const total = entries.reduce((sum, [, info]) => {
    if (info.error) return sum;
    return sum + (parseFloat(info.total) || 0);
  }, 0);
  const totalEl = $("summary-total");
  if (totalEl) renderRollingTotal(totalEl, entries.length ? total : null);

  const tagsEl = $("summary-account-count");
  if (tagsEl) tagsEl.innerHTML = renderBalanceTags(data || {}, balanceTasks);
}

let lastTotalAsset = null;
let lastTotalPattern = "";
let deltaHideTimer = 0;

function renderRollingTotal(el, value) {
  if (value === null || !Number.isFinite(value)) {
    lastTotalAsset = null;
    lastTotalPattern = "";
    el.textContent = "--";
    return;
  }

  // Show brief delta badge when total asset changes across polls
  const deltaEl = $("summary-total-delta");
  if (deltaEl && lastTotalAsset !== null) {
    const diff = value - lastTotalAsset;
    if (Math.abs(diff) >= 0.005) {
      const isUp = diff > 0;
      deltaEl.textContent = `${isUp ? "+" : ""}${diff.toFixed(2)}`;
      deltaEl.className = `rl-delta-badge ${isUp ? "is-up" : "is-down"}`;
      if (deltaHideTimer) clearTimeout(deltaHideTimer);
      deltaHideTimer = setTimeout(() => deltaEl.classList.add("hidden"), 5000);
    }
  }
  lastTotalAsset = value;

  const formatted = value.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 });
  const pattern = formatted.replace(/\d/g, "D");
  const digits = [];
  for (const ch of formatted) if (/\d/.test(ch)) digits.push(Number(ch));

  const applyOffsets = (stagger) => {
    const strips = el.querySelectorAll(".rl-roll-strip");
    strips.forEach((strip, idx) => {
      const d = digits[idx] ?? 0;
      strip.style.transitionDelay = stagger ? `${idx * 24}ms` : "0ms";
      strip.style.transform = `translateY(-${(d * 1.18).toFixed(4)}em)`;
    });
  };

  if (pattern === lastTotalPattern && el.querySelector(".rl-roll-wrap")) {
    applyOffsets(false);
    return;
  }

  lastTotalPattern = pattern;
  const digitStack = "0123456789".split("").map(n => `<span class="rl-roll-digit">${n}</span>`).join("");
  const charsHtml = [...formatted].map(ch => {
    if (/\d/.test(ch)) {
      return `<span class="rl-roll-slot"><span class="rl-roll-strip">${digitStack}</span></span>`;
    }
    return `<span class="rl-roll-sep">${esc(ch)}</span>`;
  }).join("");

  el.innerHTML = `<span class="rl-roll-wrap" aria-label="${esc(formatted)} USDT"><span class="rl-roll-digits">${charsHtml}</span><span class="rl-roll-unit">USDT</span></span>`;
  requestAnimationFrame(() => requestAnimationFrame(() => applyOffsets(true)));
}

// 有余额来源的平台：必须与后端 balance.FetchAll 支持的账号类型保持一致，
// 否则账号即使拉到了余额，页面也不会展示（也不会计入总额）。
function hasBalanceSource(type) {
  return type === "binance" || type === "turboflow" || type === "hibt" || type === "apex";
}

function enabledBalanceTasks() {
  return (stateTasks || []).filter(t => t.enabled && hasBalanceSource(t.type));
}

function renderBalanceTags(data, tasks) {
  tasks = tasks || enabledBalanceTasks();
  if (!tasks.length) return '<span class="rl-sec-meta">NO BALANCE ACCOUNTS // 暂无余额账号</span>';
  return tasks.map(t => {
    const info = data[t.id];
    const hasError = info && info.error;
    const amount = !info ? "--" : (hasError ? "余额⚠️" : `${info.total || "0.00"} USDT`);
    const typeCls = `rl-tag-${["binance", "turboflow", "hibt", "apex"].includes(t.type) ? t.type : "raw"}`;
    const title = hasError ? ` title="${esc(info.error)}"` : "";
    return `<span class="rl-balance-chip ${hasError ? "is-error" : ""}"${title}>
      <span class="rl-balance-chip-name">${esc(t.name)}</span>
      <span class="rl-tag ${typeCls}">${esc(t.type)}</span>
      <span class="rl-balance-chip-val">${esc(amount)}</span>
    </span>`;
  }).join("");
}


function setText(id, value) {
  const el = $(id);
  if (el) el.textContent = value;
}

async function loadConfig() {
  const c = await apiGet("/api/config");
  const ws = c.wsServer || {};
  setVal("wsServerPath", ws.path||"/ws");
  setVal("wsServerKey", ws.key||"");
  setChk("wsServerEnabled", ws.enabled!==false);
  setChk("wsServerApplySkip", !!ws.applySkip);
  updateWSEndpoint();
  stateUpstreams = (c.upstreams || []).map(u => ({
    id: u.id||rid("up"), name: u.name||"", wsUrl: u.wsUrl||"", wsKey: u.wsKey||"", enabled: !!u.enabled
  }));
  if (!stateUpstreams.length) stateUpstreams = [{ id:rid("up"), name:"", wsUrl:"", wsKey:"", enabled:false }];
  renderUpstreams(stateUpstreams);
  const sel = $("dispatchMode"); if (sel) sel.value = ["all","random","weighted"].includes(c.dispatch)?c.dispatch:"round-robin";
  stateTasks = normalizeTasks(c);
  renderTasks(stateTasks);
  stateStrategies = normalizeStrategies(c);
  renderStrategies(stateStrategies);
  markConfigDirty(false);
  loadBalances().catch(console.error);
  loadSummary().catch(console.error);
}

function initActions() {
  $("btn-save-config")?.addEventListener("click", async () => {
    try { await apiPost("/api/config", collectPayload()); showToast("配置已保存"); await loadConfig(); }
    catch(e) { showToast("保存失败: "+e.message, "error"); }
  });
  $("btn-import-json")?.addEventListener("click", () => {
    const s = prompt("粘贴 config.json:"); if (!s) return;
    try {
      const c = JSON.parse(s); const ws = c.wsServer||{};
      setVal("wsServerPath", ws.path||"/ws"); setVal("wsServerKey", ws.key||"");
      setChk("wsServerEnabled", ws.enabled!==false); setChk("wsServerApplySkip", !!ws.applySkip); updateWSEndpoint();
      stateUpstreams = (c.upstreams||[]).map(u=>({id:u.id||rid("up"),name:u.name||"",wsUrl:u.wsUrl||"",wsKey:u.wsKey||"",enabled:!!u.enabled}));
      if (!stateUpstreams.length) stateUpstreams = [{id:rid("up"),name:"",wsUrl:"",wsKey:"",enabled:false}];
      renderUpstreams(stateUpstreams);
      const sel = $("dispatchMode"); if (sel) sel.value = ["all","random","weighted"].includes(c.dispatch)?c.dispatch:"round-robin";
      stateTasks = normalizeTasks(c); renderTasks(stateTasks);
      stateStrategies = normalizeStrategies(c); renderStrategies(stateStrategies);
      markConfigDirty(true);
      log("JSON 已导入");
    } catch(e) { alert("解析失败: "+e.message); }
  });
  $("btn-add-task")?.addEventListener("click", () => { stateTasks = collectTasks(); stateTasks.push(defaultTask()); renderTasks(stateTasks); markConfigDirty(true); });
  $("btn-add-account")?.addEventListener("click", () => { stateTasks = collectTasks(); stateTasks.push(defaultTask()); renderTasks(stateTasks); markConfigDirty(true); });
  $("btn-add-strategy")?.addEventListener("click", () => { stateStrategies = collectStrategies(); stateStrategies.push(defaultStrategy()); renderStrategies(stateStrategies); markConfigDirty(true); });
  $("btn-add-upstream")?.addEventListener("click", () => {
    stateUpstreams.push({ id:rid("up"), name:"", wsUrl:"", wsKey:"", enabled:false });
    renderUpstreams(stateUpstreams);
    markConfigDirty(true);
  });
  $("wsServerPath")?.addEventListener("input", updateWSEndpoint);
  $("wsServerKey")?.addEventListener("input", updateWSEndpoint);
}

// ── Config ──

function collectPayload() {
  const wsServer = { path: getVal("wsServerPath")||"/ws", key: getVal("wsServerKey")||"", enabled: isChk("wsServerEnabled"), applySkip: isChk("wsServerApplySkip") };
  const dispatch = $("dispatchMode")?.value || "round-robin";
  const upstreams = collectUpstreams();
  const tasks = collectTasks().map(n);
  const strategies = collectStrategies();
  validate(tasks, strategies);
  stateTasks = tasks;
  stateStrategies = strategies;
  return { upstreams, wsServer, dispatch, tasks, strategies };
}

function collectUpstreams() {
  return [...document.querySelectorAll('[data-upstream-card]')].map(card => {
    const id = card.getAttribute("data-upstream-id");
    return {
      id: id || rid("up"),
      name: card.querySelector('[data-field="name"]')?.value || "",
      wsUrl: card.querySelector('[data-field="wsUrl"]')?.value || "",
      wsKey: card.querySelector('[data-field="wsKey"]')?.value || "",
      enabled: card.querySelector('[data-field="enabled"]')?.checked || false
    };
  });
}

function normalizeTasks(c) {
  const t = Array.isArray(c?.tasks) ? c.tasks : [];
  return t.length > 0 ? t.map(n) : [n({ id:"default", name:"Account 1", enabled:true, apiUrl:"https://www.binance.com/bapi/futures/v2/private/future/event-contract/place-order", method:"POST", headers:"Content-Type: application/json\nclienttype: web", body:'{"orderAmount":"{{amount}}","timeIncrements":"{{unit}}","symbolName":"BTCUSDT","payoutRatio":"0.80","direction":"{{action}}"}', valueBuy:"LONG", valueSell:"SHORT" })];
}

function n(t) {
  t = t || {};
  const auth = t.auth && typeof t.auth === "object" ? t.auth : {};
  return { id: String(t.id||"").trim()||rid("acct"), name: String(t.name||"").trim()||"Account", enabled: t.enabled!==false,
    type: String(t.type||"binance").trim(), auth,
    symbols: t.symbols && typeof t.symbols === "object" ? t.symbols : {},
    randomDelaySeconds: String(t.randomDelaySeconds||"").trim(),
    timeRanges: ctr(t.timeRanges),
    expiresAt: +t.expiresAt||0,
    apiUrl: String(t.apiUrl||""), method: String(t.method||"POST").toUpperCase(),
    headers: String(t.headers||""), body: String(t.body||""),
    valueBuy: String(t.valueBuy||""), valueSell: String(t.valueSell||""),
    skipSignals: Math.max(0, parseInt(t.skipSignals, 10) || 0),
    allowedSymbols: String(t.allowedSymbols||"").trim() };
}

function defaultTask() { return n({ id:rid("acct"), name:"New Account", enabled:true, valueBuy:"LONG", valueSell:"SHORT" }); }

function platformDefaults(type) {
  if (type === "turboflow") return { valueBuy: "1", valueSell: "3" };
  if (type === "hibt") return { valueBuy: "1", valueSell: "-1" };
  if (type === "apex") return { valueBuy: "CALL", valueSell: "PUT" };
  if (type === "raw") return { valueBuy: "buy", valueSell: "sell" };
  return { valueBuy: "LONG", valueSell: "SHORT" };
}

window.onAccountTypeChange = function(sel) {
  const card = sel.closest('[data-task-card="1"]'); if (!card) return;
  const d = platformDefaults(sel.value);
  const set = (f, v) => { const e = card.querySelector(`[data-field="${f}"]`); if (e && !e.value) e.value = v; };
  set("valueBuy", d.valueBuy);
  set("valueSell", d.valueSell);
};

window.syncBinanceAuthFields = function(input) {
  const card = input.closest('[data-task-card="1"]'); if (!card) return;
  const csrf = card.querySelector('[data-field="auth-csrftoken"]')?.value || "";
  const p20t = card.querySelector('[data-field="auth-p20t"]')?.value || "";
  const authField = card.querySelector('[data-field="auth"]');
  const auth = { csrftoken: csrf.trim(), p20t: p20t.trim() };
  if (authField) authField.value = JSON.stringify(auth, null, 2);
  const tid = card.getAttribute("data-task-id");
  const st = stateTasks.find(t => t.id === tid);
  if (st) st.auth = auth;
};

// ── Upstream Render ──

function renderUpstreams(us) {
  setText("rl-nav-upstreams", String(us?.length || 0));
  const c = $("upstreams-container"); if (!c) return;
  if (!us?.length) { c.innerHTML = '<div class="rl-empty-box">NO UPSTREAM NODES // 暂无上游，点击"+ 上游"添加</div>'; return; }
  c.innerHTML = us.map(u => upstreamCard(u)).join("\n");
  // Bind delete buttons
  c.querySelectorAll('[data-action="delete-upstream"]').forEach(btn => {
    btn.addEventListener("click", () => {
      const id = btn.getAttribute("data-upstream-id");
      stateUpstreams = stateUpstreams.filter(u => u.id !== id);
      renderUpstreams(stateUpstreams);
      markConfigDirty(true);
    });
  });
}

function upstreamCard(u) {
  const id = u.id;
  return `<div class="rl-upstream-row" data-upstream-card data-upstream-id="${id}">
    <div class="rl-upstream-grid">
      <input class="rl-input font-semibold rl-upstream-name" data-field="name" value="${esc(u.name)}" placeholder="节点名称" />
      <input class="rl-input rl-mono rl-upstream-url" data-field="wsUrl" value="${esc(u.wsUrl)}" placeholder="wss://host:port/ws" />
      <input class="rl-input rl-mono rl-upstream-key" data-field="wsKey" value="${esc(u.wsKey)}" placeholder="密钥(可选)" />
      <div class="rl-upstream-ctrl">
        <label class="switch-label"><span>启用</span><span class="switch"><input type="checkbox" data-field="enabled" ${u.enabled?"checked":""} /><span class="switch-track"></span></span></label>
        <span class="rl-status-pill" data-upstream-status="${id}">-</span>
        <button class="rl-btn rl-btn-sm rl-btn-danger" data-action="delete-upstream" data-upstream-id="${id}">✕</button>
      </div>
    </div>
  </div>`;
}

// ── Render ──

function renderTasks(ts) {
  setText("rl-nav-accounts", String(ts?.length || 0));
  const c = $("tasks-container"); if (!c) return;
  if (!ts?.length) { c.innerHTML = '<div class="rl-empty-box">NO EXECUTION DOSSIERS // 暂无账号，点击"+ 账号"添加</div>'; return; }
  c.innerHTML = ts.map((t,i) => card(t,i+1)).join("\n");
  initCountdowns(); bind(c);
}

function authPlaceholder(type) {
  if (type === "binance") return '{"csrftoken":"...","p20t":"..."}';
  if (type === "hibt") return '{"v":"...","x-auth-token":"...","authorization":"..."}';
  if (type === "turboflow") return '{"authorization":"...","uid":"...","biz-pf":"..."}';
  if (type === "apex") return '{"apiKey":"...","apiSecret":"...","passphrase":"...","l1Sig":"0x...","userId":"...","accountId":"...","deviceId":"...","orderMode":"EVENT_ORDER_MODE_CASH","mrrFile":"helper/apex/mrr-default.b64"}';
  return '{}';
}

function authDisplayValue(t) {
  const auth = t.auth || {};
  return JSON.stringify(auth, null, 2);
}

function platformBadge(type) {
  const cls = ["binance", "hibt", "turboflow", "apex"].includes(type) ? `rl-tag-${type}` : "rl-tag-raw";
  return `<span class="rl-tag ${cls}">${esc(type)}</span>`;
}

function card(t, idx) {
  const id = t.id;
  const code = String(idx).padStart(2, "0");
  return `<div class="rl-dossier-card ${t.enabled ? "is-enabled" : ""} space-y-2.5" data-task-card="1" data-task-id="${id}">
    <!-- Header -->
    <div class="rl-dossier-head">
      <div class="rl-dossier-identity">
        <span class="rl-index-stamp">#${code}</span>
        <input class="rl-input font-semibold rl-dossier-name" data-field="name" value="${esc(t.name)}" />
        ${platformBadge(t.type)}
        ${(t.enabled && hasBalanceSource(t.type)) ? `<span id="balance-${id}" class="rl-tag rl-tag-up">--</span>` : ""}
        <span id="countdown-${id}" class="countdown hidden"></span>
        <label class="switch-label"><span class="switch"><input type="checkbox" data-field="enabled" ${t.enabled?"checked":""} onchange="this.closest('.rl-dossier-card')?.classList.toggle('is-enabled', this.checked)" /><span class="switch-track"></span></span></label>
      </div>
      <div class="rl-dossier-actions">
        <button class="rl-btn rl-btn-sm rl-btn-binance" onclick="promptImportPlatformToken('${id}','binance')">币安 Token</button>
        <button class="rl-btn rl-btn-sm rl-btn-hibt" onclick="promptImportPlatformToken('${id}','hibt')">HIBT Token</button>
        <button class="rl-btn rl-btn-sm rl-btn-turboflow" onclick="promptImportPlatformToken('${id}','turboflow')">TF Token</button>
        <button class="rl-btn rl-btn-sm rl-btn-apex" title="${esc(APEX_IMPORT_TIP)}" onclick="promptImportApexAccount('${id}')">ApeX 账号</button>
        <button class="rl-btn rl-btn-sm rl-btn-buy" data-action="test-buy" data-task-id="${id}">▲ BUY</button>
        <button class="rl-btn rl-btn-sm rl-btn-sell" data-action="test-sell" data-task-id="${id}">▼ SELL</button>
        <button class="rl-btn rl-btn-sm rl-btn-danger" data-action="delete" data-task-id="${id}">✕</button>
      </div>
    </div>

    <!-- Row: Platform & Auth -->
    <div class="rl-field-row">
      <div class="rl-field-fixed"><label class="rl-label">平台 // PLATFORM</label><select class="rl-select rl-mono w-full" data-field="type" onchange="onAccountTypeChange(this)">${["binance","hibt","turboflow","apex","raw"].map(m=>`<option ${t.type===m?"selected":""}>${m}</option>`).join("")}</select></div>
      <div class="rl-field-grow"><label class="rl-label">鉴权 // AUTH PAYLOAD</label><textarea class="rl-textarea rl-mono w-full resize-y" rows="3" data-field="auth" placeholder="${esc(authPlaceholder(t.type))}">${esc(authDisplayValue(t))}</textarea></div>
    </div>

    ${t.type === "binance" ? `<div class="rl-field-row">
      <div class="rl-field-grow"><label class="rl-label">CSRFTOKEN</label><input class="rl-input rl-mono w-full" data-field="auth-csrftoken" value="${esc(t.auth?.csrftoken||"")}" oninput="syncBinanceAuthFields(this)" /></div>
      <div class="rl-field-grow"><label class="rl-label">P20T</label><input class="rl-input rl-mono w-full" data-field="auth-p20t" value="${esc(t.auth?.p20t||"")}" oninput="syncBinanceAuthFields(this)" /></div>
      <div class="rl-field-delay"><label class="rl-label">随机延迟(秒)</label><input class="rl-input rl-mono w-full" data-field="randomDelaySeconds" value="${esc(t.randomDelaySeconds||"")}" placeholder="如 5 或 3-8" /></div>
    </div>` : ""}

    ${t.type === "raw" ? `<div class="grid gap-2.5 sm:grid-cols-2">
      <div><label class="rl-label">API URL</label><input class="rl-input rl-mono w-full" data-field="apiUrl" value="${esc(t.apiUrl)}" placeholder="https://..." /></div>
      <div><label class="rl-label">METHOD</label><select class="rl-select rl-mono w-full" data-field="method">${["GET","POST","PUT","DELETE"].map(m=>`<option ${t.method===m?"selected":""}>${m}</option>`).join("")}</select></div>
      <div class="sm:col-span-2"><label class="rl-label">HEADERS</label><textarea class="rl-textarea rl-mono w-full resize-y" rows="3" data-field="headers" placeholder="Key: Value">${esc(t.headers)}</textarea></div>
      <div class="sm:col-span-2"><label class="rl-label">BODY</label><textarea class="rl-textarea rl-mono w-full resize-y" rows="3" data-field="body" placeholder='{"key":"{{action}}"}'>${esc(t.body)}</textarea></div>
    </div>` : ""}

    <!-- Row: signal filtering -->
    <div class="rl-field-row">
      <div class="rl-field-fixed"><label class="rl-label">跳过信号数</label><input class="rl-input rl-mono w-full" data-field="skipSignals" value="${esc(t.skipSignals||0)}" placeholder="0" /></div>
      <div class="rl-field-grow"><label class="rl-label">允许的 SYMBOL <span style="font-weight:400;opacity:.75">(逗号分隔，留空=全部)</span></label><input class="rl-input rl-mono w-full" data-field="allowedSymbols" value="${esc(t.allowedSymbols||"")}" placeholder="如 BTCUSDT,ETHUSDT" /></div>
    </div>

    <!-- Row: Time ranges -->
    <div class="flex gap-2 items-start">
      <div class="flex-1 min-w-0">
        <label class="rl-label">有效时间段 // ACTIVE WINDOW <span style="font-weight:400;opacity:.75">(留空=全天)</span></label>
        <div class="space-y-1.5" data-time-ranges="1" data-task-id="${id}">${trHtml(id, t.timeRanges)}</div>
        <button class="rl-btn rl-btn-sm mt-1.5" data-action="add-time-range" data-task-id="${id}">+ 时段</button>
      </div>
    </div>

    <!-- Row: buy / sell / 过期 -->
    <div class="rl-dossier-footer">
      <div class="rl-dossier-buysell">
        <div class="flex items-center gap-1.5"><span class="rl-sec-meta flex-shrink-0">BUY→</span><input class="rl-input rl-mono rl-dir-input" data-field="valueBuy" value="${esc(t.valueBuy)}" placeholder="LONG" /></div>
        <div class="flex items-center gap-1.5"><span class="rl-sec-meta flex-shrink-0">SELL→</span><input class="rl-input rl-mono rl-dir-input" data-field="valueSell" value="${esc(t.valueSell)}" placeholder="SHORT" /></div>
      </div>
      <input type="hidden" data-field="symbols" value="${esc(JSON.stringify(t.symbols||{}))}" />
      <input type="hidden" data-field="expiresAt" value="${t.expiresAt||0}" />
      <div class="expires-row">
        <span id="expires-display-${id}" class="expires-display">${fmtDT(t.expiresAt)}</span>
        <div class="expires-btns">
          <button class="expires-btn" onclick="setExpires('${id}',1)">+1D</button>
          <button class="expires-btn" onclick="setExpires('${id}',5)">+5D</button>
        </div>
        <button class="expires-clear" onclick="setExpires('${id}',0)">清除</button>
      </div>
    </div>
  </div>`;
}

// ── Time ranges ──

function ntr(r) { return Array.isArray(r)?r.map(x=>({start:String(x?.start||"").trim(),end:String(x?.end||"").trim()})):[]; }
function ctr(r) { return ntr(r).filter(x=>x.start||x.end); }
function updTR(tid, fn) { const t=stateTasks.find(x=>x.id===tid); if(t) t.timeRanges=ntr(fn(ntr(t.timeRanges))); }
function colTR(card) { return [...card.querySelectorAll("[data-time-range-field='start']")].map(s=>{const i=s.getAttribute("data-index"),e=card.querySelector(`[data-time-range-field='end'][data-index='${cssEscape(i)}']`);return{start:String(s.value||"").trim(),end:String(e?.value||"").trim()}}); }

// ── Collect ──

function collectTasks() {
  return [...document.querySelectorAll('[data-task-card="1"]')].map(card => {
    const id=card.getAttribute("data-task-id")||rid("acct");
    const g=f=>{const e=card.querySelector(`[data-field="${f}"]`);return e?e.value:""};
    const gc=f=>{const e=card.querySelector(`[data-field="${f}"]`);return !!(e&&e.checked)};
    const type = String(g("type")||"binance").trim() || "binance";
    let auth = {};
    if (type === "binance") {
      try { auth = JSON.parse(g("auth")||"{}") || {}; } catch { auth = {}; }
      const csrf = String(g("auth-csrftoken")||"").trim();
      const p20t = String(g("auth-p20t")||"").trim();
      if (csrf || p20t) {
        auth.csrftoken = csrf;
        auth.p20t = p20t;
      }
    } else {
      try { auth = JSON.parse(g("auth")||"{}") || {}; } catch { auth = {}; }
    }
    let symbols = {};
    try { symbols = JSON.parse(g("symbols")||"{}") || {}; } catch { symbols = {}; }
    return { id, name: String(g("name")||"").trim()||id, enabled: gc("enabled"),
      type, auth, symbols,
      randomDelaySeconds: String(g("randomDelaySeconds")||"").trim(),
      timeRanges: colTR(card), expiresAt:+g("expiresAt")||0,
      apiUrl: String(g("apiUrl")||"").trim(), method: String(g("method")||"POST").trim().toUpperCase(),
      headers: String(g("headers")||""), body: String(g("body")||""),
      valueBuy: String(g("valueBuy")||"").trim(), valueSell: String(g("valueSell")||"").trim(),
      // These must round-trip: the server replaces the whole tasks array on
      // save, so omitting them would silently reset the per-account signal
      // filter (allowedSymbols) and the skip-counter (skipSignals).
      skipSignals: Math.max(0, parseInt(g("skipSignals"), 10) || 0),
      allowedSymbols: String(g("allowedSymbols")||"").trim() };
  });
}

// ── Strategies ──

function normalizeStrategies(c) {
  const s = Array.isArray(c?.strategies) ? c.strategies : [];
  return s.map(ns);
}

function ns(s) {
  s = s || {};
  // name/id 统一为 id，页面直接编辑 id
  const id = String(s.id || s.name || "").trim() || rid("strategy");
  return {
    id,
    name: id,
    enabled: s.enabled!==false,
    disableLong: !!s.disableLong,
    disableShort: !!s.disableShort,
    disabledTimeRanges: ctr(s.disabledTimeRanges),
    groups: Array.isArray(s.groups) ? s.groups.map(ng) : []
  };
}

function ng(g) {
  g = g || {};
  let accounts = [];
  if (Array.isArray(g.accounts)) {
    accounts = g.accounts.map(a => ({ accountId: String(a.accountId||""), amount: String(a.amount||"").trim(),
      percent: a.percent != null ? String(a.percent) : "",
      minAmount: a.minAmount != null ? String(a.minAmount) : "",
      maxAmount: a.maxAmount != null ? String(a.maxAmount) : "",
      priority: a.priority ? String(a.priority) : "" }));
  } else if (Array.isArray(g.accountIds)) {
    accounts = g.accountIds.map(id => ({ accountId: String(id), amount: "" }));
  }
  return {
    id: String(g.id||"").trim()||rid("grp"),
    name: String(g.name||"").trim()||"新分组",
    enabled: g.enabled!==false,
    dispatch: String(g.dispatch||"random").trim() || "random",
    accounts
  };
}

function defaultGroup() { return ng({ id:rid("grp"), name:"新分组", enabled:true, dispatch:"random", accounts:[] }); }
function defaultStrategy() { return ns({ name:rid("strategy"), enabled:true, disableLong:false, disableShort:false, disabledTimeRanges:[], groups:[defaultGroup()] }); }

function renderStrategies(ss) {
  setText("rl-nav-strategies", String(ss?.length || 0));
  const c = $("strategies-container"); if (!c) return;
  if (!ss?.length) { c.innerHTML = '<div class="rl-empty-box">NO ROUTING STRATEGIES // 暂无策略，点击"+ 策略"添加</div>'; return; }
  c.innerHTML = ss.map((s,i) => strategyCard(s,i+1)).join("\n");
  bindStrategies(c);
}

function strategyDisabledTRHtml(sid, ranges) {
  const rs = ntr(ranges);
  if (!rs.length) return '<div class="time-range-empty">24H OPEN // 未配置关闭时段（全天允许触发下游下单）</div>';
  return rs.map((r,i) => `<div class="flex items-center gap-1.5">
    <input class="rl-input rl-input-sm rl-mono w-20" data-strategy-tr-field="start" data-index="${i}" value="${esc(r.start)}" placeholder="22:00" />
    <span class="rl-sec-meta">→</span>
    <input class="rl-input rl-input-sm rl-mono w-20" data-strategy-tr-field="end" data-index="${i}" value="${esc(r.end)}" placeholder="06:00" />
    <button type="button" class="rl-btn rl-btn-sm rl-btn-danger" data-action="delete-strategy-disabled-range" data-strategy-id="${esc(sid)}" data-index="${i}">✕</button>
  </div>`).join("\n");
}

function strategyCard(s, idx) {
  const code = String(idx).padStart(2, "0");
  const groupsHtml = s.groups.map((g) => groupHtml(g)).join("\n");
  return `<div class="rl-dossier-card ${s.enabled ? "is-enabled" : ""} space-y-2.5" data-strategy-card data-strategy-id="${s.id}">
    <div class="rl-strategy-head">
      <span class="rl-index-stamp">S${code}</span>
      <input class="rl-input rl-mono font-semibold rl-strategy-id-input" data-field="strategy-id" value="${esc(s.id)}" title="策略ID（name/id已统一，直接改这里）" />
      <label class="switch-label"><span>启用</span><span class="switch"><input type="checkbox" data-field="strategy-enabled" ${s.enabled?"checked":""} onchange="this.closest('.rl-dossier-card')?.classList.toggle('is-enabled', this.checked)" /><span class="switch-track"></span></span></label>
      <div class="rl-strategy-dir-flags">
        <label class="switch-label rl-dir-flag-label" title="开启后，该策略收到做多(buy/long)信号时将直接拦截，不触发下游下单"><span>禁做多</span><span class="switch switch-danger"><input type="checkbox" data-field="strategy-disable-long" ${s.disableLong?"checked":""} /><span class="switch-track"></span></span></label>
        <label class="switch-label rl-dir-flag-label" title="开启后，该策略收到做空(sell/short)信号时将直接拦截，不触发下游下单"><span>禁做空</span><span class="switch switch-danger"><input type="checkbox" data-field="strategy-disable-short" ${s.disableShort?"checked":""} /><span class="switch-track"></span></span></label>
      </div>
      <div class="rl-strategy-actions">
        <button class="rl-btn rl-btn-sm" data-action="add-group" data-strategy-id="${s.id}">+ 分组</button>
        <button class="rl-btn rl-btn-sm rl-btn-danger" data-action="delete-strategy" data-strategy-id="${s.id}">✕</button>
      </div>
    </div>
    <div class="rl-strategy-window">
      <div class="rl-strategy-window-head">
        <label class="rl-label mb-0">关闭时间段 // BLACKOUT WINDOW <span style="font-weight:400;opacity:.75">(时段内不触发下游下单，支持任意 HH:MM 与跨日)</span></label>
        <button type="button" class="rl-btn rl-btn-sm" data-action="add-strategy-disabled-range" data-strategy-id="${esc(s.id)}">+ 关闭时段</button>
      </div>
      <div class="rl-strategy-window-list" data-strategy-disabled-ranges="1" data-strategy-id="${esc(s.id)}">${strategyDisabledTRHtml(s.id, s.disabledTimeRanges)}</div>
    </div>
    <div class="space-y-2" data-groups-container>${groupsHtml}</div>
  </div>`;
}

window.syncGroupRowState = function(cb) {
  const tr = cb?.closest("tr");
  if (tr) tr.classList.toggle("is-checked", !!cb.checked);
  const gcrd = cb?.closest("[data-group-card]");
  const badge = gcrd?.querySelector("[data-group-count]");
  if (badge && gcrd) {
    const all = gcrd.querySelectorAll("[data-group-account]");
    const checked = gcrd.querySelectorAll("[data-group-account]:checked");
    badge.textContent = `${checked.length} / ${all.length} 启用`;
  }
};

function groupHtml(g) {
  const opts = [["random","random"],["weighted","weighted"],["round-robin","round-robin(顺序)"],["all","all"]]
    .map(([v,l])=>`<option value="${v}" ${g.dispatch===v?"selected":""}>${l}</option>`).join("");
  const activeCount = stateTasks.filter(t => (g.accounts||[]).some(a => a.accountId === t.id)).length;
  const bodyHtml = stateTasks.length
    ? `<div class="rl-group-table-wrap">
        <table class="rl-group-table">
          <colgroup>
            <col style="width:32%" />
            <col style="width:12%" />
            <col style="width:13%" />
            <col style="width:14%" />
            <col style="width:14%" />
            <col style="width:15%" />
          </colgroup>
          <thead>
            <tr>
              <th>账号 // ACCOUNT</th>
              <th class="is-num" title="分组内优先级：数值越大越优先；顺序轮询时同级账号轮流使用，低优先级仅在失败时兜底">优先级</th>
              <th class="is-num" title="动态仓位百分比：金额 = 该账户可用额 × 此百分比（留空=沿用右侧固定金额）">动态 %</th>
              <th class="is-num" title="最小仓位：当 百分比×可用额 低于此值时，按此金额下单">最小仓位</th>
              <th class="is-num" title="最大仓位：金额上限（留空=不限制）">最大仓位</th>
              <th class="is-num" title="固定金额：未填动态百分比时按此金额下单">固定金额</th>
            </tr>
          </thead>
          <tbody>
            ${stateTasks.map(t => {
              const binding = (g.accounts||[]).find(a => a.accountId === t.id) || { amount: "" };
              const isChecked = (g.accounts||[]).some(a => a.accountId === t.id);
              const typeCls = ["binance", "hibt", "turboflow", "apex"].includes(t.type) ? `rl-tag-${t.type}` : "rl-tag-raw";
              return `<tr class="${isChecked ? "is-checked" : ""}">
                <td>
                  <label class="rl-group-acct-label">
                    <input type="checkbox" data-group-account="${esc(t.id)}" ${isChecked ? "checked" : ""} onchange="syncGroupRowState(this)" />
                    <span class="rl-group-acct-name" title="${esc(t.name)}">${esc(t.name)}</span>
                    <span class="rl-tag ${typeCls}">${esc(t.type)}</span>
                    ${t.enabled ? "" : '<span class="rl-tag rl-tag-muted">停用</span>'}
                  </label>
                </td>
                <td>
                  <input class="rl-input rl-mono rl-group-num-input" placeholder="0" title="分组内优先级：数值越大越优先；顺序轮询时同级账号轮流使用，低优先级仅在失败时兜底" data-group-priority="${esc(t.id)}" value="${esc(binding.priority ?? "")}" />
                </td>
                <td>
                  <div class="rl-input-unit-wrap">
                    <input class="rl-input rl-input-accent rl-mono rl-group-num-input" placeholder="--" title="动态仓位百分比：金额 = 该账户可用额 × 此百分比（留空=沿用右侧固定金额）" data-group-percent="${esc(t.id)}" value="${esc(binding.percent ?? "")}" />
                    <span class="rl-input-unit">%</span>
                  </div>
                </td>
                <td>
                  <input class="rl-input rl-mono rl-group-num-input" placeholder="--" title="最小仓位：当 百分比×可用额 低于此值时，按此金额下单" data-group-minamount="${esc(t.id)}" value="${esc(binding.minAmount ?? "")}" />
                </td>
                <td>
                  <input class="rl-input rl-mono rl-group-num-input" placeholder="--" title="最大仓位：金额上限（留空=不限制）" data-group-maxamount="${esc(t.id)}" value="${esc(binding.maxAmount ?? "")}" />
                </td>
                <td>
                  <input class="rl-input rl-mono rl-group-num-input" placeholder="--" title="固定金额：未填动态百分比时按此金额下单" data-group-amount="${esc(t.id)}" value="${esc(binding.amount)}" />
                </td>
              </tr>`;
            }).join("")}
          </tbody>
        </table>
      </div>`
    : '<div class="rl-empty-box mt-2">NO ACCOUNTS // 暂无账号，请先在账号库添加</div>';
  return `<div class="rl-group-box" data-group-card data-group-id="${g.id}">
    <div class="rl-group-head">
      <input class="rl-input font-medium rl-group-name-input" data-field="group-name" value="${esc(g.name)}" />
      <select class="rl-select rl-mono rl-group-dispatch-select" data-field="group-dispatch">${opts}</select>
      <label class="switch-label"><span>启用</span><span class="switch"><input type="checkbox" data-field="group-enabled" ${g.enabled?"checked":""} /><span class="switch-track"></span></span></label>
      <span class="rl-tag rl-tag-muted" data-group-count>${activeCount} / ${stateTasks.length} 启用</span>
      <button class="rl-btn rl-btn-sm rl-btn-danger rl-group-del" data-action="delete-group" data-group-id="${g.id}">✕</button>
    </div>
    ${bodyHtml}
  </div>`;
}

function colStrategyDisabledTR(card) {
  return [...card.querySelectorAll("[data-strategy-tr-field='start']")].map(s => {
    const i = s.getAttribute("data-index");
    const e = card.querySelector(`[data-strategy-tr-field='end'][data-index='${cssEscape(i)}']`);
    return { start: String(s.value || "").trim(), end: String(e?.value || "").trim() };
  });
}

function bindStrategies(container) {
  const sidOf = (el) => {
    const card = el.closest('[data-strategy-card]');
    if (!card) return "";
    const input = card.querySelector('[data-field="strategy-id"]');
    return String(input?.value || "").trim() || card.getAttribute("data-strategy-id") || "";
  };
  container.querySelectorAll('[data-action="delete-strategy"]').forEach(b => {
    b.addEventListener("click", () => {
      const id = sidOf(b);
      stateStrategies = collectStrategies(true).filter(s => s.id !== id);
      renderStrategies(stateStrategies);
      markConfigDirty(true);
    });
  });
  container.querySelectorAll('[data-action="add-group"]').forEach(b => {
    b.addEventListener("click", () => {
      const id = sidOf(b);
      stateStrategies = collectStrategies(true);
      const st = stateStrategies.find(s => s.id === id);
      if (st) { st.groups.push(defaultGroup()); renderStrategies(stateStrategies); markConfigDirty(true); }
    });
  });
  container.querySelectorAll('[data-action="delete-group"]').forEach(b => {
    b.addEventListener("click", () => {
      const gid = b.getAttribute("data-group-id");
      const id = sidOf(b);
      stateStrategies = collectStrategies(true);
      const st = stateStrategies.find(s => s.id === id);
      if (st) { st.groups = st.groups.filter(g => g.id !== gid); renderStrategies(stateStrategies); markConfigDirty(true); }
    });
  });
  container.querySelectorAll('[data-action="add-strategy-disabled-range"]').forEach(b => {
    b.addEventListener("click", () => {
      const id = sidOf(b);
      stateStrategies = collectStrategies(true);
      const st = stateStrategies.find(s => s.id === id);
      if (!st) return;
      if (!Array.isArray(st.disabledTimeRanges)) st.disabledTimeRanges = [];
      if (st.disabledTimeRanges.length >= 8) { showToast("每个策略最多配置 8 个关闭时段", "error"); return; }
      st.disabledTimeRanges.push({ start: "", end: "" });
      renderStrategies(stateStrategies);
      markConfigDirty(true);
    });
  });
  container.querySelectorAll('[data-action="delete-strategy-disabled-range"]').forEach(b => {
    b.addEventListener("click", () => {
      const id = sidOf(b);
      const idx = +b.getAttribute("data-index");
      stateStrategies = collectStrategies(true);
      const st = stateStrategies.find(s => s.id === id);
      if (st) {
        st.disabledTimeRanges = ntr(st.disabledTimeRanges).filter((_, i) => i !== idx);
        renderStrategies(stateStrategies);
        markConfigDirty(true);
      }
    });
  });
}

function collectStrategies(keepEmptyRanges = false) {
  return [...document.querySelectorAll('[data-strategy-card]')].map(card => {
    const g = f => { const e = card.querySelector(`[data-field="${f}"]`); return e ? e.value : ""; };
    const gc = f => { const e = card.querySelector(`[data-field="${f}"]`); return !!(e && e.checked); };
    const id = String(g("strategy-id")||"").trim() || card.getAttribute("data-strategy-id") || rid("strategy");
    const rawDisabled = colStrategyDisabledTR(card);
    const disabledTimeRanges = keepEmptyRanges ? rawDisabled : ctr(rawDisabled);
    const groups = [...card.querySelectorAll('[data-group-card]')].map(gcrd => {
      const gid = gcrd.getAttribute("data-group-id") || rid("grp");
      const gg = f => { const e = gcrd.querySelector(`[data-field="${f}"]`); return e ? e.value : ""; };
      const gchk = f => { const e = gcrd.querySelector(`[data-field="${f}"]`); return !!(e && e.checked); };
      const accounts = [...gcrd.querySelectorAll('[data-group-account]')].filter(c => c.checked).map(c => {
        const aid = c.getAttribute("data-group-account");
        // Read an optional numeric field; a blank or non-numeric entry means
        // "not configured" instead of leaking NaN into the saved config.
        const num = sel => {
          const el = gcrd.querySelector(sel);
          const raw = String(el?.value ?? "").trim();
          if (raw === "") return null;
          const v = Number(raw);
          return Number.isFinite(v) ? v : null;
        };
        const amt = gcrd.querySelector(`[data-group-amount="${cssEscape(aid)}"]`);
        const row = { accountId: aid, amount: String(amt?.value || "").trim() };
        const pct = num(`[data-group-percent="${cssEscape(aid)}"]`);
        const min = num(`[data-group-minamount="${cssEscape(aid)}"]`);
        const max = num(`[data-group-maxamount="${cssEscape(aid)}"]`);
        const pri = num(`[data-group-priority="${cssEscape(aid)}"]`);
        if (pct !== null) row.percent = pct;
        if (min !== null) row.minAmount = min;
        if (max !== null) row.maxAmount = max;
        if (pri !== null) row.priority = Math.trunc(pri);
        return row;
      });
      return { id: gid, name: String(gg("group-name")||"").trim()||gid, enabled: gchk("group-enabled"), dispatch: String(gg("group-dispatch")||"random").trim()||"random", accounts };
    });
    return { id, name: id, enabled: gc("strategy-enabled"), disableLong: gc("strategy-disable-long"), disableShort: gc("strategy-disable-short"), disabledTimeRanges, groups };
  });
}

function validate(ts, ss) {
  ts.forEach(t => { vtr(t); });
  (ss || []).forEach(s => { vstr(s); });
}
function vtr(t) { const r=ctr(t.timeRanges); if(r.length>4) throw new Error(`账号[${t.name}] 最多4段`);
  r.forEach((x,i)=>{ const l=`账号[${t.name}] 时段#${i+1}`; if(!x.start||!x.end) throw new Error(`${l} 起止必填`);
    const sm=pm(x.start,l), em=pm(x.end,l); if(sm===em) throw new Error(`${l} 起止不能相同`); }); }
function vstr(s) {
  const r = ctr(s.disabledTimeRanges);
  if (r.length > 8) throw new Error(`策略[${s.id}] 关闭时段最多 8 段`);
  r.forEach((x, i) => {
    const l = `策略[${s.id}] 关闭时段#${i+1}`;
    if (!x.start || !x.end) throw new Error(`${l} 起止必填`);
    const sm = pmAny(x.start, l), em = pmAny(x.end, l);
    if (sm === em) throw new Error(`${l} 起止不能相同`);
  });
}
function pm(v,l) { if(!/^\d{2}:\d{2}$/.test(v)) throw new Error(`${l} 需HH:MM格式`); const [h,m]=v.split(":").map(Number); if(h<0||h>23||(m!==0&&m!==30)) throw new Error(`${l} 仅支持整点或半点`); return h*60+m; }
function pmAny(v,l) { if(!/^\d{2}:\d{2}$/.test(v)) throw new Error(`${l} 需HH:MM格式`); const [h,m]=v.split(":").map(Number); if(h<0||h>23||m<0||m>59) throw new Error(`${l} 需有效24小时时间`); return h*60+m; }

// ── WS Status ──

async function updateWSStatus() {
  try {
    const s = await apiGet("/api/ws/status");
    const el = $("ws-server-status");
    if (el) {
      const n = s.wsServerConns||0;
      el.innerHTML = `<span class="rl-diode ${n>0?'is-online':''}"></span><span>接入 <strong class="ml-0.5">${n}</strong></span>`;
      el.className = `rl-status-pill ${n>0?'is-online':''}`;
    }
    // Update each upstream status
    const items = s.upstream?.items || [];
    items.forEach(u => {
      const st = document.querySelector(`[data-upstream-status="${u.id}"]`);
      if (st) {
        st.innerHTML = `<span class="rl-diode ${u.connected?'is-online':'is-offline'}"></span><span>${u.connected ? "已连接" : "未连接"}</span>`;
        st.className = `rl-status-pill ${u.connected?'is-online':'is-offline'}`;
      }
    });
  } catch(e) {}
}

function updateWSEndpoint() {
  const el = $("wsServerEndpoint"); if (!el) return;
  const p = getVal("wsServerPath")||"/ws", k = getVal("wsServerKey")||"";
  el.textContent = location.origin + p + (k?"?key="+encodeURIComponent(k):"");
}

function copyWSEndpoint() {
  const t = $("wsServerEndpoint")?.textContent||"";
  navigator.clipboard.writeText(t).then(()=>log("已复制")).catch(()=>prompt("复制:",t));
}

// ── Expires ──

let cdTimer;
function initCountdowns() { if(cdTimer) clearInterval(cdTimer); cdTimer=setInterval(()=>stateTasks.forEach(t=>updateCD(t.id,t.expiresAt)),1000); }
function updateCD(tid, ts) {
  const el = $(`countdown-${tid}`); if (!el) return;
  if (!ts) { el.classList.add("hidden"); return; }
  el.classList.remove("hidden","countdown-normal","countdown-warn","countdown-danger");
  const d=ts-Math.floor(Date.now()/1000);
  if(d<=0){el.textContent="已过期";el.classList.add("countdown-danger");return}
  const h=Math.floor(d/3600),m=Math.floor((d%3600)/60);
  if(h>24){const dd=Math.floor(h/24);el.textContent=`${dd}d${h%24}h`;el.classList.add("countdown-normal")}
  else if(h>=1){el.textContent=`${h}h${m}m`;el.classList.add("countdown-normal")}
  else{el.textContent=`${m}m${d%60}s`;el.classList.add("countdown-warn")}
}
window.updateCD = updateCD;

function setExpires(tid, days) {
  const card = document.querySelector(`[data-task-card="1"][data-task-id="${cssEscape(tid)}"]`);
  if (!card) return;
  const inp = card.querySelector('[data-field="expiresAt"]');
  const disp = $(`expires-display-${tid}`);
  if (!inp||!disp) return;
  let v=0;
  if (days>0) { const n=Math.floor(Date.now()/1000); let c=+inp.value||0; if(c<n)c=n; v=c+days*86400; }
  inp.value=v; disp.textContent=fmtDT(v);
  const t=stateTasks.find(x=>x.id===tid); if(t) t.expiresAt=v;
  updateCD(tid, v);
  markConfigDirty(true);
}
window.setExpires = setExpires;
function fmtDT(u) { if(!u)return"未设置";const d=new Date(u*1000),p=n=>String(n).padStart(2,"0");return`${d.getFullYear()}-${p(d.getMonth()+1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`; }

// ── Time range HTML ──

function trHtml(tid, ranges) {
  const rs = ntr(ranges);
  if (!rs.length) return '<div class="time-range-empty">24H ACTIVE // 全天生效</div>';
  return rs.map((r,i) => `<div class="flex items-center gap-1.5">
    <input class="rl-input rl-input-sm rl-mono w-20" data-time-range-field="start" data-index="${i}" value="${esc(r.start)}" placeholder="09:00" />
    <span class="rl-sec-meta">→</span>
    <input class="rl-input rl-input-sm rl-mono w-20" data-time-range-field="end" data-index="${i}" value="${esc(r.end)}" placeholder="17:00" />
    <button class="rl-btn rl-btn-sm rl-btn-danger" data-action="delete-time-range" data-task-id="${tid}" data-index="${i}">✕</button>
  </div>`).join("\n");
}

// ── Bind events ──

function bind(container) {
  container.querySelectorAll('[data-action="delete"]').forEach(b => b.addEventListener("click", () => {
    const id = b.getAttribute("data-task-id");
    stateTasks = stateTasks.filter(t => t.id !== id);
    renderTasks(stateTasks);
    markConfigDirty(true);
  }));
  container.querySelectorAll('[data-action="test-buy"]').forEach(b => b.addEventListener("click", () => testTask(b, "buy")));
  container.querySelectorAll('[data-action="test-sell"]').forEach(b => b.addEventListener("click", () => testTask(b, "sell")));
  container.querySelectorAll('[data-action="add-time-range"]').forEach(b => b.addEventListener("click", () => {
    const tid = b.getAttribute("data-task-id");
    updTR(tid, rs => { rs.push({start:"",end:""}); return rs; });
    renderTasks(stateTasks);
    markConfigDirty(true);
  }));
  container.querySelectorAll('[data-action="delete-time-range"]').forEach(b => b.addEventListener("click", () => {
    const tid = b.getAttribute("data-task-id"), idx = +b.getAttribute("data-index");
    updTR(tid, rs => rs.filter((_,i) => i !== idx));
    renderTasks(stateTasks);
    markConfigDirty(true);
  }));
}

async function testTask(btn, action) {
  const tid = btn.getAttribute("data-task-id");
  const symbol = prompt("Symbol:", "BTCUSDT"); if (!symbol) return;
  try { await apiPost("/api/tasks/test", { taskId: tid, action, symbol }); log(`测试 ${action} 已发送`); }
  catch(e) { log(`测试失败: ${e.message}`, "ERROR"); }
}

function promptImportPlatformToken(tid, type) {
  const s=prompt(`粘贴 ${type} 平台的 curl:`); if(!s) return;
  try {
    const p=parseCurl(s);
    const card=document.querySelector(`[data-task-card="1"][data-task-id="${cssEscape(tid)}"]`);
    if(!card) return;
    const headerObj = {};
    for(const line of (p.headers||"").split("\n")) {
      const m=/^([^:]+):\s*(.*)$/.exec(line.trim()); if(!m) continue;
      headerObj[m[1].trim().toLowerCase()] = m[2].trim();
    }

    const authField = card.querySelector('[data-field="auth"]');
    const typeField = card.querySelector('[data-field="type"]');
    let auth = {};

    if (type === "binance") {
      if (!headerObj["csrftoken"] && !headerObj["cookie"]) { alert("未解析到 csrftoken 或 Cookie"); return; }
      if (headerObj["csrftoken"]) auth.csrftoken = headerObj["csrftoken"];
      const cookie = headerObj["cookie"] || "";
      const pm = /(?:^|;\s*)p20t=([^;\s]+)/.exec(cookie);
      if (pm) auth.p20t = pm[1];
      if (!auth.p20t && headerObj["p20t"]) auth.p20t = headerObj["p20t"];
      if (!auth.csrftoken && !auth.p20t) { alert("未解析到 csrftoken 或 p20t"); return; }
    } else if (type === "hibt") {
      const token = headerObj["x-auth-token"] || headerObj["authorization"];
      if (!token) { alert("未解析到 x-auth-token 或 Authorization"); return; }
      auth["x-auth-token"] = headerObj["x-auth-token"] || token;
      if (headerObj["authorization"]) auth.authorization = headerObj["authorization"];
      const vm = /[?&]v=([^&\s]+)/.exec(p.url || "");
      if (vm) auth.v = decodeURIComponent(vm[1]);
    } else if (type === "turboflow") {
      if (!headerObj["authorization"] && !headerObj["uid"]) { alert("未解析到 authorization 或 uid"); return; }
      if (headerObj["authorization"]) auth.authorization = headerObj["authorization"];
      if (headerObj["uid"]) auth.uid = headerObj["uid"];
      if (headerObj["biz-pf"]) auth["biz-pf"] = headerObj["biz-pf"];
    }

    if (authField) authField.value = authDisplayValue({ type, auth });
    if (typeField) typeField.value = type;
    if (type === "binance") {
      const csrfField = card.querySelector('[data-field="auth-csrftoken"]');
      const p20tField = card.querySelector('[data-field="auth-p20t"]');
      if (csrfField) csrfField.value = auth.csrftoken || "";
      if (p20tField) p20tField.value = auth.p20t || "";
    }
    const st = stateTasks.find(t => t.id === tid);
    if (st) { st.auth = auth; st.type = type; }
    markConfigDirty(true);
    showToast(`${type} Token 已导入`);
  } catch(e) { alert("解析失败: "+e.message); }
}

window.promptImportPlatformToken = promptImportPlatformToken;

// ── ApeX 账号导入 ──
// 粘贴下面任一来源的 JSON 即可自动填充 auth / 合约映射：
//  1) 网页控制台：copy(localStorage.getItem('apex_h5_user') || sessionStorage.getItem('apex_h5_user'))
//  2) 反代/脚本导出的精简会话：{apiKey:{key,secret,passphrase}, l1Sig, userId, accountId, address}
const APEX_DEFAULT_DEVICE_ID = "10d8ac8427193dfeddeb8d81b9ea82d3951b196309d0bbb46fffbe12c137ebf2";
// 「ApeX 账号」按钮的 hover 提示（原生 title 属性，悬浮才显示，不占布局）
const APEX_IMPORT_TIP = "ApeX 账号导入：\n1) 在 Chrome 登录 https://m.omni.apex.exchange（用同一个钱包或账号）；\n2) 在 Console 中运行：copy(localStorage.getItem('apex_h5_user') || sessionStorage.getItem('apex_h5_user'))；\n3) 点本按钮，把复制的内容粘贴进弹出的输入框。";
const APEX_DEFAULT_SYMBOLS = {
  BTCUSDT: { contractId: "10" },
  ETHUSDT: { contractId: "11" },
  XAUUSDT: { contractId: "12" },
  XAGUSDT: { contractId: "13" },
  CLUSDT: { contractId: "14" }
};

function parseApexSession(text) {
  let j;
  try { j = JSON.parse(text); } catch (e) { throw new Error("不是合法 JSON"); }

  // 精简会话（session_json.py 输出 / 手工整理）
  if (j.l1Sig && (j.apiKey !== undefined || j.apiSecret !== undefined)) {
    const ak = (j.apiKey && typeof j.apiKey === "object") ? j.apiKey : { key: j.apiKey };
    return {
      apiKey: String(ak.key || ak.apiKey || "").trim(),
      apiSecret: String(ak.secret || j.apiSecret || "").trim(),
      passphrase: String(ak.passphrase || j.passphrase || "").trim(),
      l1Sig: String(j.l1Sig || "").trim(),
      userId: String(j.userId ?? "").trim(),
      accountId: String(j.accountId ?? "").trim(),
      address: String(j.address || "").trim()
    };
  }

  // apex_h5_user 原始结构：{version, state:{sigs:{0xaddr:{l1Sig,userId,accountId,apiKey:{key,secret,passphrase}}}, activeSubAccountAddress, mainAccountAddress}}
  const st = j.state || j;
  const sigs = st.sigs || {};
  const pref = String(st.activeSubAccountAddress || st.mainAccountAddress || "").toLowerCase();
  let addr = (pref && sigs[pref]) ? pref : (Object.keys(sigs).find(k => sigs[k] && sigs[k].l1Sig) || "");
  const sig = sigs[addr];
  if (!sig) throw new Error("未找到 sigs 里的签名账号");
  const ak = sig.apiKey || {};
  return {
    apiKey: String(ak.key || ak.apiKey || "").trim(),
    apiSecret: String(ak.secret || "").trim(),
    passphrase: String(ak.passphrase || "").trim(),
    l1Sig: String(sig.l1Sig || "").trim(),
    userId: String(sig.userId ?? "").trim(),
    accountId: String(sig.accountId ?? "").trim(),
    address: String(sig.address || addr).trim()
  };
}

function promptImportApexAccount(tid) {
  const raw = prompt("粘贴 ApeX 会话 JSON：\n· 网页控制台 copy(localStorage.getItem('apex_h5_user') || sessionStorage.getItem('apex_h5_user'))\n· 或脚本导出的 {apiKey,l1Sig,userId,accountId,...}");
  if (!raw || !raw.trim()) return;
  let s;
  try { s = parseApexSession(raw.trim()); } catch (e) { alert("解析失败: " + e.message); return; }
  if (!s.apiKey || !s.apiSecret || !s.passphrase || !s.l1Sig || !s.userId || !s.accountId) {
    alert("缺少字段：apiKey / apiSecret / passphrase / l1Sig / userId / accountId");
    return;
  }
  const card = document.querySelector(`[data-task-card="1"][data-task-id="${cssEscape(tid)}"]`);
  if (!card) return;

  const authField = card.querySelector('[data-field="auth"]');
  let prev = {};
  try { prev = JSON.parse(authField?.value || "{}") || {}; } catch (e) { prev = {}; }
  const auth = {
    apiKey: s.apiKey,
    apiSecret: s.apiSecret,
    passphrase: s.passphrase,
    l1Sig: s.l1Sig,
    userId: s.userId,
    accountId: s.accountId,
    address: s.address || prev.address || "",
    deviceId: prev.deviceId || APEX_DEFAULT_DEVICE_ID,
    orderMode: prev.orderMode || "EVENT_ORDER_MODE_CASH",
    mrrFile: prev.mrrFile || "helper/apex/mrr-default.b64",
    proxy: prev.proxy ?? ""
  };
  if (authField) authField.value = authDisplayValue({ type: "apex", auth });
  const typeField = card.querySelector('[data-field="type"]');
  if (typeField) typeField.value = "apex";

  const symField = card.querySelector('[data-field="symbols"]');
  let symbols = {};
  try { symbols = JSON.parse(symField?.value || "{}") || {}; } catch (e) { symbols = {}; }
  if (!Object.keys(symbols).length) symbols = JSON.parse(JSON.stringify(APEX_DEFAULT_SYMBOLS));
  if (symField) symField.value = JSON.stringify(symbols);

  const setIfEmpty = (f, v) => { const e = card.querySelector(`[data-field="${f}"]`); if (e && (!e.value || e.value === "New Account")) e.value = v; };
  setIfEmpty("name", "ApeX");
  setIfEmpty("valueBuy", "CALL");
  setIfEmpty("valueSell", "PUT");
  const rd = card.querySelector('[data-field="randomDelaySeconds"]');
  if (rd && !rd.value) rd.value = "0-1";

  const st = stateTasks.find(t => t.id === tid);
  if (st) { st.type = "apex"; st.auth = auth; st.symbols = symbols; }
  markConfigDirty(true);
  showToast("ApeX 账号已导入，记得点「保存配置」");
}

window.promptImportApexAccount = promptImportApexAccount;

function parseCurl(s) {
  s=s.replace(/\\\n/g," ").replace(/\n/g," ");
  const r={url:"",method:"",headers:"",body:""};
  const um=/['"]?(https?:\/\/[^\s'"]+)['"]?/.exec(s); if(um) r.url=um[1];
  const xm=/-X\s+(\w+)/i.exec(s); if(xm) r.method=xm[1].toUpperCase();
  const hs=[],hm=/['"]?([A-Za-z0-9._-]+):\s*([^'"]+)/g; let mh;
  while((mh=hm.exec(s))!==null) hs.push(`${mh[1]}: ${mh[2].replace(/['"]$/,"")}`);
  if(hs.length) r.headers=hs.join("\n");
  const dm=/--data(?:-raw|-binary)?\s+(['"])([\s\S]*?)\1/.exec(s)||/-d\s+(['"])([\s\S]*?)\1/.exec(s);
  if(dm) r.body=dm[2];
  const bm=/-b\s+(['"])([\s\S]*?)\1/.exec(s);
  if(bm&&!/[Cc]ookie:/.test(r.headers)) r.headers=(r.headers?r.headers+"\n":"")+`Cookie: ${bm[2]}`;
  return r;
}

// ── Log ──

function log(msg, level) {
  const container = document.getElementById("log-container");
  if (!container) return;
  appendLog({ time: new Date().toISOString(), level: level||"INFO", source: "app", message: msg });
}

function initLogs() {
  const container = document.getElementById("log-container");
  const es = new EventSource("/api/logs/stream");
  es.onopen = () => { if (container) container.innerHTML = ""; };
  es.onmessage = (ev) => {
    try { const entry = JSON.parse(ev.data); appendLog(entry); }
    catch(e) { console.error("parse log entry error", e, ev.data); }
  };
  es.onerror = () => { console.debug("SSE disconnected, auto-reconnect"); };
}

function appendLog(entry) {
  const container = document.getElementById("log-container");
  if (!container) return;
  const row = document.createElement("div");
  row.className = "rl-log-row";
  const timeStr = entry.time ? new Date(entry.time).toLocaleTimeString("zh-CN",{hour12:false}) : new Date().toLocaleTimeString("zh-CN",{hour12:false});
  const level = (entry.level||"INFO").toUpperCase();
  const source = entry.source||"app";
  const msg = entry.message||"";
  const colorClass = level==="ERROR"?"rl-log-err":level==="DEBUG"?"rl-log-dbg":"rl-log-inf";
  row.innerHTML = `<span class="rl-log-time">${timeStr}</span><span class="${colorClass}">[${level}]</span><span class="rl-log-src">${esc(source)}</span><span class="rl-log-msg">${esc(msg)}</span>`;
  container.appendChild(row);
  while (container.children.length > 500) container.removeChild(container.firstChild);
  container.scrollTop = container.scrollHeight;
}

// ── Orders table ──

let lastOrdersHash = "";
let lastOrders = [];

function initOrders() {
  document.querySelectorAll("[data-log-tab]").forEach(btn => {
    btn.addEventListener("click", () => switchLogTab(btn.getAttribute("data-log-tab")));
  });
  const showFailed = document.getElementById("show-failed");
  if (showFailed) {
    showFailed.checked = localStorage.getItem("orders.showFailed") === "1";
    showFailed.addEventListener("change", () => {
      localStorage.setItem("orders.showFailed", showFailed.checked ? "1" : "0");
      renderOrders(lastOrders);
    });
  }
  refreshOrders().catch(console.error);
  setInterval(() => refreshOrders().catch(console.error), 2000);
  refreshSettlements().catch(console.error);
  setInterval(() => refreshSettlements().catch(console.error), 10000);
}

function switchLogTab(tab) {
  const showOrders = tab !== "logs";
  document.getElementById("orders-panel")?.classList.toggle("hidden", !showOrders);
  document.getElementById("logs-panel")?.classList.toggle("hidden", showOrders);
  document.querySelectorAll("[data-log-tab]").forEach(b => {
    b.classList.toggle("log-tab-active", b.getAttribute("data-log-tab") === (showOrders ? "orders" : "logs"));
  });
  if (!showOrders) {
    const c = document.getElementById("log-container");
    if (c) c.scrollTop = c.scrollHeight;
  }
}

async function refreshOrders() {
  const list = await apiGet("/api/orders?limit=200");
  const arr = Array.isArray(list) ? list : [];
  lastOrders = arr;
  const hash = JSON.stringify(arr);
  if (hash === lastOrdersHash) return;
  lastOrdersHash = hash;
  renderOrders(arr);
}

function renderOrders(list) {
  const body = document.getElementById("orders-body");
  if (!body) return;
  list = Array.isArray(list) ? list : [];

  const showFailed = document.getElementById("show-failed")?.checked === true;
  const failedCount = list.filter(r => r.status === "failed").length;
  const visible = showFailed ? list : list.filter(r => r.status !== "failed");
  setText("rl-nav-orders", String(visible.length));
  const note = document.getElementById("orders-fold-note");
  if (note) note.textContent = (!showFailed && failedCount) ? `已折叠 ${failedCount} 条失败请求` : "";

  if (!visible.length) {
    const msg = failedCount ? `FOLDED // 已折叠 ${failedCount} 条失败请求` : "NO ARCHIVE RECORDS // 暂无订单记录";
    body.innerHTML = `<tr><td colspan="10" class="px-2 py-5 text-center rl-mono" style="color:var(--rl-ink-3)">${msg}</td></tr>`;
    return;
  }
  const statusMap = {
    success: ["rl-tag-up", "成功"],
    failed: ["rl-tag-down", "失败"],
    retrying: ["rl-tag-warn", "重试中"],
    pending: ["rl-tag-muted", "进行中"],
  };
  const actionBadge = (action) => {
    const a = String(action || "").toLowerCase();
    if (a === "buy") {
      return `<span class="rl-tag rl-tag-up">▲ 买涨</span>`;
    }
    if (a === "sell") {
      return `<span class="rl-tag rl-tag-down">▼ 买跌</span>`;
    }
    return `<span class="rl-tag rl-tag-muted">${esc(action || "--")}</span>`;
  };
  const resultBadge = (r) => {
    if (r.status === "failed") return `<span style="color:var(--rl-ink-3)">—</span>`;
    switch (r.result) {
      case "win":
        return `<span class="rl-tag rl-tag-up">赢</span>`;
      case "loss":
        return `<span class="rl-tag rl-tag-down">输</span>`;
      case "pending":
        return `<span class="rl-tag rl-tag-warn">待结算</span>`;
      default:
        return `<span style="color:var(--rl-ink-3)">—</span>`;
    }
  };
  body.innerHTML = visible.map(r => {
    const st = statusMap[r.status] || statusMap.pending;
    const d = r.time ? new Date(r.time) : null;
    const time = d
      ? `${String(d.getMonth()+1).padStart(2,"0")}-${String(d.getDate()).padStart(2,"0")} ${d.toLocaleTimeString("zh-CN", { hour12: false })}`
      : "--";
    const detail = r.error || r.message || (r.httpStatus ? `HTTP ${r.httpStatus}` : "");
    const extra = [
      r.taskId ? `task=${r.taskId}` : "",
      r.platform || "",
      r.attempts ? `attempts=${r.attempts}` : "",
      r.source ? `source=${r.source}` : "",
      r.payout ? `payout=${r.payout}` : "",
      r.settledAt ? `settled=${new Date(r.settledAt).toLocaleString("zh-CN", { hour12: false })}` : "",
      typeof r.durationMs === "number" ? `${r.durationMs}ms` : "",
    ].filter(Boolean).join(" · ");
    const title = [extra, detail].filter(Boolean).join("\n");
    const action = actionBadge(r.action);
    return `<tr>
      <td class="rl-mono whitespace-nowrap" style="color:var(--rl-ink-2)">${esc(time)}</td>
      <td class="font-semibold whitespace-nowrap">${esc(r.account)}</td>
      <td class="rl-mono whitespace-nowrap" style="color:var(--rl-ink-2)">${esc(r.strategy)}</td>
      <td class="whitespace-nowrap">${action}</td>
      <td class="whitespace-nowrap">${resultBadge(r)}</td>
      <td class="rl-mono font-semibold whitespace-nowrap">${esc(r.symbol)}</td>
      <td class="rl-mono whitespace-nowrap" style="color:var(--rl-ink-2)">${esc(r.period)}</td>
      <td class="rl-mono font-semibold whitespace-nowrap">${esc(r.amount)}</td>
      <td class="whitespace-nowrap"><span class="rl-tag ${st[0]}">${st[1]}</span></td>
      <td class="max-w-[24rem] truncate" style="color:var(--rl-ink-2)" title="${esc(title)}">${esc(detail)}</td>
    </tr>`;
  }).join("");
}

async function refreshSettlements() {
  const snap = await apiGet("/api/settlements");
  const el = document.getElementById("settle-summary");
  if (!el) return;

  const accounts = (snap && snap.accounts) || [];
  if (!accounts.length) {
    el.textContent = "SETTLEMENT // 暂无币安账号结算数据";
    return;
  }

  const parts = accounts.map(a => {
    if (a.error) {
      return `<span class="mr-2.5" style="color:var(--rl-down)" title="${esc(a.error)}">${esc(a.accountName)} ⚠️</span>`;
    }
    const net = Number(a.net || 0);
    const netColor = net >= 0 ? "var(--rl-up)" : "var(--rl-down)";
    const sign = net >= 0 ? "+" : "";
    const pending = a.pending ? `<span style="color:var(--rl-warn)">/待 ${a.pending}</span>` : "";
    return `<span class="mr-3 whitespace-nowrap"><strong style="color:var(--rl-ink)">${esc(a.accountName)}</strong> ` +
      `<span style="color:var(--rl-up)">赢 ${a.wins}</span>` +
      `<span style="color:var(--rl-down)">/输 ${a.losses}</span>${pending} ` +
      `<span style="color:${netColor};font-weight:700">${sign}${net.toFixed(2)}</span></span>`;
  });
  let label = "今日 00:00 起 // ";
  if (snap.windowStart) {
    const start = new Date(snap.windowStart);
    const now = new Date();
    const sameDay = start.getFullYear() === now.getFullYear() &&
      start.getMonth() === now.getMonth() && start.getDate() === now.getDate();
    const hm = `${String(start.getHours()).padStart(2, "0")}:${String(start.getMinutes()).padStart(2, "0")}`;
    label = sameDay
      ? `今日 ${hm} 起 // `
      : `${String(start.getMonth() + 1).padStart(2, "0")}-${String(start.getDate()).padStart(2, "0")} ${hm} 起 // `;
  }
  el.innerHTML = `<span class="mr-1" style="color:var(--rl-ink-3)">${label}</span>` + parts.join("");
}

// ── Toast ──

function showToast(msg, type) {
  const c = document.getElementById("toast-container");
  if (!c) return;
  const el = document.createElement("div");
  el.className = `rl-toast ${type==="error"?"is-error":""}`;
  el.textContent = `[${type==="error"?"ERR":"OK"}] ${msg}`;
  c.appendChild(el);
  requestAnimationFrame(() => el.classList.add("is-visible"));
  setTimeout(() => { el.classList.remove("is-visible"); setTimeout(() => el.remove(), 250); }, type==="error"?3500:2500);
}

// ── Helpers ──

function cssEscape(s) { return CSS.escape(String(s)); }
