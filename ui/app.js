(() => {
  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const fmtBytes = (n) => {
    n = Number(n || 0);
    if (!Number.isFinite(n) || n <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let idx = 0;
    let val = n;
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
    }
    const decimals = idx === 0 ? 0 : idx === 1 ? 1 : 2;
    const rounded = Number(val.toFixed(decimals));
    if (rounded >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
      return `${val.toFixed(idx === 1 ? 1 : 2)} ${units[idx]}`;
    }
    return `${rounded.toFixed(decimals)} ${units[idx]}`;
  };
  const fmtSpeed = (bps) => `${fmtBytes(Math.max(0, Number(bps) || 0))}/s`;
  const intOrZero = (val) => {
    const n = parseInt(String(val ?? "").trim(), 10);
    return Number.isFinite(n) && n > 0 ? n : 0;
  };
  const parseStripe = (v) => {
    const s = String(v ?? "").trim().toLowerCase();
    if (!s || s === "auto") return "auto";
    const n = parseInt(s, 10);
    return Number.isFinite(n) && n >= 1 && n <= 8 ? n : "auto";
  };

  let apiBase = "http://127.0.0.1:18082";
  let apiToken = "";
  let platformName = /android/i.test(navigator.userAgent) ? "android" : "desktop";
  let state = null;
  let kotCfg = null;
  let kotRaw = "";
  let cfDomains = [];
  let activeGroupFilter = "ALL";
  let logEntries = [];
  let logPending = [];
  let logFlushTimer = null;
  let logSource = null;
  let logPaused = false;
  let isMobile = /android|iphone|ipad|ipod/i.test(navigator.userAgent);
  let lastDashSig = "";
  let lastNodesSig = "";
  let lastMobNodesSig = "";
  let lastGroupsSig = "";
  let lastMobSelSig = "";
  let lastScoresSig = "";
  let updateState = null;
  let updatePollTimer = null;
  let autoApplyTimer = null;
  let autoApplySeconds = 0;
  let autoApplyTarget = "";
  let autoApplyDismissedVer = "";
  let androidPromptedVer = "";
  let lastBannersSig = "";

  // Live speed sparkline history (30 samples)
  const MAX_PTS = 30;
  const rxHist = new Array(MAX_PTS).fill(0);
  const txHist = new Array(MAX_PTS).fill(0);
  let lastBytesSample = null;

  const tauriInvoke = async (cmd, args = {}) => {
    const fn = window.__TAURI__?.core?.invoke;
    if (!fn) return null;
    return await fn(cmd, args);
  };

  function toast(msg, kind = "ok") {
    const el = document.createElement("div");
    el.className = `toast ${kind}`;
    el.textContent = msg;
    $("toast-container").appendChild(el);
    setTimeout(() => el.remove(), kind === "err" ? 4200 : 2200);
  }

  async function api(path, opts = {}) {
    const headers = Object.assign({}, opts.headers || {});
    if (apiToken) headers["X-Kot-Token"] = apiToken;
    if (opts.body && typeof opts.body === "object") {
      headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(opts.body);
    }
    const resp = await fetch(`${apiBase}${path}`, Object.assign({}, opts, { headers }));
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`);
    return data;
  }

  async function initBridge() {
    if (window.KotAndroid) {
      platformName = "android";
      try {
        const u = window.KotAndroid.getApiUrl?.();
        if (u) apiBase = u.replace(/\/$/, "");
      } catch {}
    }
    try {
      const info = await tauriInvoke("get_runtime_info");
      if (info) {
        if (info.api_url) apiBase = info.api_url.replace(/\/$/, "");
        if (info.api_token) apiToken = info.api_token;
        if (info.platform) platformName = info.platform;
      }
    } catch {}
    if (platformName === "android") document.body.classList.add("platform-android");
  }

  // Theme: auto (follows OS prefers-color-scheme) | light | dark
  const themeOrder = ["auto", "light", "dark"];
  const themeIcons = { auto: "◐", light: "☀", dark: "☾" };
  const themeLabels = { auto: "跟随系统（自动）", light: "浅色", dark: "深色" };
  const mediaLight = window.matchMedia ? window.matchMedia("(prefers-color-scheme: light)") : null;
  let themeMode = localStorage.getItem("kot_theme_mode") || "auto";
  if (!themeOrder.includes(themeMode)) themeMode = "auto";

  function applyTheme() {
    const isLight = themeMode === "light" || (themeMode === "auto" && !!mediaLight?.matches);
    document.body.classList.toggle("light", isLight);
    const meta = $("meta-theme-color");
    if (meta) meta.setAttribute("content", isLight ? "#f4f6fa" : "#090d16");
    if (window.KotAndroid?.setLightSystemBars) {
      try { window.KotAndroid.setLightSystemBars(isLight); } catch {}
    }
    const icon = themeIcons[themeMode] || "◐";
    const tip = `主题：${themeLabels[themeMode]}（点击切换）`;
    ["theme-icon", "theme-icon-top"].forEach((id) => { if ($(id)) $(id).textContent = icon; });
    ["btn-theme", "btn-theme-top"].forEach((id) => { if ($(id)) $(id).title = tip; });
  }
  function cycleTheme() {
    themeMode = themeOrder[(themeOrder.indexOf(themeMode) + 1) % themeOrder.length];
    localStorage.setItem("kot_theme_mode", themeMode);
    applyTheme();
    toast(`主题：${themeLabels[themeMode]}`);
  }
  applyTheme();
  mediaLight?.addEventListener?.("change", () => { if (themeMode === "auto") applyTheme(); });
  $("btn-theme").onclick = cycleTheme;
  $("btn-theme-top").onclick = cycleTheme;

  // Navigation Tabs
  const titles = {
    dashboard: ["运行总览", "多传输自主代理 · 自动回退与规则分流控制台"],
    nodes: ["节点管理", "支持 kot:// 导入导出、分组筛选与行内 Tier 切换"],
    routing: ["分流规则", "支持导入 Clash YAML/文本规则、FakeIP DNS 与负载均衡"],
    settings: ["系统设置", "常规选项、传输与 KCP 调优、Cloudflare 泛域名与原始 YAML"],
    logs: ["实时日志", "统一查看 kot 核心、kotctl 控制端与 TUN 桥接输出"],
  };
  function switchTab(tab) {
    document.querySelectorAll(".nav-item").forEach((b) => b.classList.toggle("active", b.dataset.tab === tab));
    document.querySelectorAll(".tab-panel").forEach((p) => p.classList.toggle("active", p.id === `tab-${tab}`));
    const [t, sub] = titles[tab] || titles.dashboard;
    $("page-title").textContent = t;
    $("page-subtitle").textContent = sub;
    document.querySelector(".main")?.scrollTo({ top: 0, behavior: "instant" });
    if (tab === "nodes" || tab === "routing" || tab === "settings") {
      loadConfig();
      if (tab === "settings") loadInterfaces();
    }
    if (tab === "logs") renderLogs();
  }
  document.querySelectorAll(".nav-item").forEach((b) => b.onclick = () => switchTab(b.dataset.tab));
  $("btn-dash-add-node").onclick = () => { switchTab("nodes"); setTimeout(() => openNodeModal(-1), 50); };
  $("btn-empty-add").onclick = () => openNodeModal(-1);
  $("btn-dash-import-uri").onclick = () => $("uri-modal").classList.remove("hidden");

  // Settings Subtabs
  function switchSettingsSubtab(subtab) {
    document.querySelectorAll("#settings-subtabs .subtab").forEach((x) => x.classList.toggle("active", x.dataset.subtab === subtab));
    document.querySelectorAll(".subtab-panel").forEach((p) => p.classList.toggle("active", p.id === `subtab-${subtab}`));
  }
  document.querySelectorAll("#settings-subtabs .subtab").forEach((btn) => {
    btn.onclick = () => switchSettingsSubtab(btn.dataset.subtab);
  });

  // Copy helpers
  document.querySelectorAll("[data-copy]").forEach((btn) => {
    btn.onclick = async () => {
      try {
        await navigator.clipboard.writeText($(btn.dataset.copy).textContent.trim());
        toast("已复制到剪贴板");
      } catch { toast("复制失败", "err"); }
    };
  });

  // Live Sparkline Chart
  let lastTrayLabel = "";
  function updateSpeedChart(txBytes, rxBytes, running = false) {
    const now = Date.now();
    let rxBps = 0, txBps = 0;
    if (lastBytesSample && now > lastBytesSample.ts) {
      const dt = (now - lastBytesSample.ts) / 1000;
      rxBps = Math.max(0, (rxBytes - lastBytesSample.rx) / dt);
      txBps = Math.max(0, (txBytes - lastBytesSample.tx) / dt);
    }
    lastBytesSample = { ts: now, tx: txBytes, rx: rxBytes };
    rxHist.push(rxBps); rxHist.shift();
    txHist.push(txBps); txHist.shift();

    const speedLabel = `↓ ${fmtSpeed(rxBps)} · ↑ ${fmtSpeed(txBps)}`;
    if (speedLabel !== lastTrayLabel || !running) {
      lastTrayLabel = running ? speedLabel : "stopped";
      if (!isMobile) tauriInvoke("update_tray_speed", { rxBps, txBps, running });
      if (window.KotAndroid?.updateVpnSpeed && running) {
        try { window.KotAndroid.updateVpnSpeed(speedLabel); } catch {}
      }
    }

    if (!$("tab-dashboard").classList.contains("active")) return;
    $("spd-rx").textContent = fmtSpeed(rxBps);
    $("spd-tx").textContent = fmtSpeed(txBps);
    $("mobile-hero-speed").textContent = speedLabel;

    const maxV = Math.max(1024, ...rxHist, ...txHist) * 1.15;
    const W = 600, H = 92;
    const mkPath = (arr) => arr.map((v, i) => {
      const x = (i / (MAX_PTS - 1)) * W;
      const y = H - Math.min(H - 3, (v / maxV) * (H - 8));
      return `${i === 0 ? "M" : "L"}${x.toFixed(1)},${y.toFixed(1)}`;
    }).join(" ");
    const rxLine = mkPath(rxHist);
    const txLine = mkPath(txHist);
    $("chart-rx-line").setAttribute("d", rxLine);
    $("chart-rx-area").setAttribute("d", `${rxLine} L${W},${H} L0,${H} Z`);
    $("chart-tx-line").setAttribute("d", txLine);
    $("chart-tx-area").setAttribute("d", `${txLine} L${W},${H} L0,${H} Z`);
  }

  function latencyClass(ms, ok) {
    if (!ok) return "err";
    if (ms < 120) return "ok";
    if (ms < 300) return "warn";
    return "err";
  }

  async function refreshStatus() {
    try {
      state = await api("/api/status");
      renderStatus();
    } catch {}
  }

  function renderStatus() {
    if (!state) return;
    const { env, core, telemetry: tel, config_summary: cs, settings: ds, endpoints, latencies, tun_active } = state;
    const running = core.state === "running";

    const isAndroidVpn = platformName === "android" && ds?.android_proxy_mode === "vpn";
    const vpnPending = isAndroidVpn && running && !tun_active;
    const fullyConnected = running && !vpnPending;

    $("sidebar-version").textContent = core.version_tag || "v3.0.0";
    $("sidebar-status").className = `status-chip ${fullyConnected ? "running" : ""}`;
    $("sidebar-status-text").textContent = vpnPending ? "VPN 未挂载" : (running ? "运行中" : "已停止");
    $("mobile-status-dot").className = `mobile-brand-dot ${fullyConnected ? "running" : ""}`;

    if (!powerBusy) {
      $("btn-start-stop-label").textContent = vpnPending ? "开启 VPN" : (running ? "停止" : "启动");
      $("btn-start-stop").className = vpnPending ? "btn btn-primary" : (running ? "btn btn-danger" : "btn btn-primary");
      $("hero-state-badge").className = `hero-badge ${fullyConnected ? "running" : ""}`;
      $("hero-state-badge").textContent = vpnPending ? "VPN 未挂载" : (running ? "已连接" : (core.state === "error" ? "错误" : "待机中"));

      $("mobile-hero-ring").className = `hero-ring ${fullyConnected ? "connected" : ""}`;
      $("btn-mobile-power").className = `hero-power ${fullyConnected ? "connected" : ""}`;
      $("mobile-power-label").textContent = vpnPending ? "开启 VPN" : (running ? "已连接" : "点击连接");

      const activeTx = tel?.endpoints?.[0]?.transport || cs.transport || "auto";
      $("mobile-hero-meta").textContent = running ? `${activeTx} · ${tun_active ? "VPN TUN" : (vpnPending ? "核心已就绪 · 待开启 VPN" : "代理模式")}` : "kot v3.0.0 · 待机";
    }
    const activeTx = tel?.endpoints?.[0]?.transport || cs.transport || "auto";

    document.querySelectorAll("#mode-switch button").forEach((b) => b.classList.toggle("active", b.dataset.mode === cs.mode));
    document.querySelectorAll("#tx-switch button").forEach((b) => b.classList.toggle("active", b.dataset.tx === cs.transport));
    $("top-sysproxy").checked = !!cs.sysproxy;

    updateSpeedChart(tel?.tx_bytes || 0, tel?.rx_bytes || 0, running);
    $("kpi-core-meta").textContent = core.pid ? `PID ${core.pid}${core.running_as_root ? " · Root" : ""}` : (core.error || "未启动");
    $("kpi-transport").textContent = activeTx;
    const firstEp = tel?.endpoints?.[0];
    $("kpi-transport-meta").textContent = firstEp
      ? `Tier-${firstEp.transport_tier || "?"} · :${firstEp.active_port || "-"} · MTU ${firstEp.adaptive_mtu || "-"} · FEC ${firstEp.active_fec_pct || 0}%`
      : `策略 ${cs.transport || "auto"}`;
    $("kpi-streams").innerHTML = `${tel?.active_streams ?? 0} <span class="unit">流</span>`;
    $("kpi-traffic").textContent = `↑ ${fmtBytes(tel?.tx_bytes)} · ↓ ${fmtBytes(tel?.rx_bytes)}`;

    const rt = tel?.routing;
    $("kpi-routing-count").innerHTML = `${cs.rule_count || 0} <span class="unit">条</span>`;
    $("kpi-routing-meta").textContent = rt ? `直连 ${rt.direct_count} · 代理 ${rt.proxy_count} · 拦截 ${rt.block_count}` : `${cs.mode} · ${cs.balancer}`;
    $("nav-node-count").textContent = String((endpoints || []).length);
    $("nav-rule-count").textContent = String(cs.rule_count || 0);
    $("qp-mixed").textContent = cs.mixed_listen || "未启用";
    $("qp-dns").textContent = cs.dns_listen || "未启用";

    $("pill-platform").className = "pill ok";
    $("pill-platform").textContent = env.os;
    $("pill-core-ver").className = `pill ${core.found ? (core.update_recommended ? "warn" : "ok") : "err"}`;
    $("pill-core-ver").textContent = core.found ? (core.version_tag || "就绪") : "缺核心";
    const isAndroidRoot = env.os === "android" && env.root_available;
    $("pill-priv").className = `pill ${env.is_admin || isAndroidRoot ? "ok" : ""}`;
    $("pill-priv").textContent = env.is_admin ? "Admin/Root" : (isAndroidRoot ? "Root 可用" : (env.os === "darwin" || env.os === "windows" || env.os === "linux" ? "普通权限" : "免特权"));
    $("pill-tun").className = `pill ${tun_active ? "ok" : ""}`;
    $("pill-tun").textContent = tun_active ? "TUN 活跃" : "TUN 待机";
    $("pill-cf").className = `pill ${cs.cf_enabled ? "ok" : ""}`;
    $("pill-cf").textContent = cs.cf_enabled ? `CF ${cs.cf_domain_count || 0}域/${cs.cf_preferred_count || 0}优` : "CF 关";

    const banners = [];
    if (!core.found) banners.push(`<div class="banner warn">未检测到 <code>kot</code> 核心（推荐 ${esc(core.recommended_version)}），请检查路径。</div>`);
    else if (core.is_legacy_core || core.update_recommended) banners.push(`<div class="banner warn">当前核心为旧版 ${esc(core.version_tag || "legacy")}，建议升级至 <strong>kot ${esc(core.recommended_version)}</strong>。</div>`);
    if (env.os === "darwin" && !env.is_admin) {
      banners.push(`<div class="banner info">
        <span>当前为 macOS 普通权限（使用 Tier-2 UDP / Tier-3 XHTTP + 系统代理）；授权管理员后可解锁 <strong>Tier-1 Fake-TCP (/dev/bpf)</strong> 与 <strong>utun TUN</strong>。</span>
        <span class="banner-actions">
          <button class="btn btn-primary btn-sm" data-elevate-btn="1">🛡️ 授权管理员权限</button>
        </span>
      </div>`);
    }
    if (env.os === "windows" && !env.is_admin) {
      banners.push(`<div class="banner warn">
        <span>当前为 Windows 普通权限（自动使用 Tier-2 UDP / Tier-3 XHTTP）；授权管理员后可解锁 <strong>Tier-1 Fake-TCP</strong> 与 <strong>Wintun TUN</strong>。</span>
        <span class="banner-actions">
          <button class="btn btn-primary btn-sm" data-elevate-btn="1">🛡️ 申请管理员权限</button>
        </span>
      </div>`);
    }
    if (env.os === "android" && !env.root_available && cs.transport === "faketcp") banners.push(`<div class="banner info">当前设备无 Root，建议切换「自动 T1→T3」或「T2 UDP-H3」。</div>`);

    // Update notification / auto-update banner
    const upd = state.update || updateState;
    if (upd) {
      updateState = upd;
      renderUpdatePanel();
      const cli = upd.client;
      const cor = upd.core;
      if (upd.state === "downloading" || upd.state === "verifying") {
        banners.push(`<div class="banner info"><span>${esc(upd.message || "正在下载更新...")} <strong class="mono">${upd.progress || 0}%</strong></span></div>`);
      } else if (upd.state === "ready" && upd.downloaded_version) {
        const tgt = upd.active_target || "client";
        if (upd.auto_apply_ready && autoApplyDismissedVer !== upd.downloaded_version) {
          scheduleAutoApply(upd);
        }
        const countdownTxt = autoApplyTimer ? `（${autoApplySeconds} 秒后自动更新）` : "";
        banners.push(`<div class="banner info">
          <span>新版本 <strong>${esc(upd.downloaded_version)}</strong> 已下载并完成 SHA256 校验${esc(countdownTxt)}</span>
          <span class="banner-actions">
            <button class="btn btn-primary btn-sm" data-upd-apply="${esc(tgt)}">立即安装</button>
            <button class="btn btn-ghost btn-sm" data-upd-cancel-auto="${esc(upd.downloaded_version)}">暂不更新</button>
          </span>
        </div>`);
      } else if (cli?.update_available && !cli.ignored) {
        banners.push(`<div class="banner info">
          <span>发现客户端新版本 <strong>${esc(cli.latest_version)}</strong>（当前 ${esc(cli.current_version)}）</span>
          <span class="banner-actions">
            ${cli.can_auto_apply ? `<button class="btn btn-primary btn-sm" data-upd-start="client">立即更新</button>` : ""}
            ${cli.release_url ? `<button class="btn btn-secondary btn-sm" data-upd-open="${esc(cli.release_url)}">查看发布</button>` : ""}
            <button class="btn btn-ghost btn-sm" data-upd-ignore="${esc(cli.latest_version)}">忽略</button>
          </span>
        </div>`);
      } else if (cor?.update_available && upd.can_self_update_core && cor.can_auto_apply) {
        banners.push(`<div class="banner info">
          <span>发现 kot 内核新版本 <strong>${esc(cor.latest_version)}</strong>（当前 ${esc(cor.current_version)}）</span>
          <span class="banner-actions">
            <button class="btn btn-primary btn-sm" data-upd-start="core">热更新内核</button>
          </span>
        </div>`);
      }
    }
    const bannersHTML = banners.join("");
    if (bannersHTML !== lastBannersSig) {
      lastBannersSig = bannersHTML;
      $("banners").innerHTML = bannersHTML;
      $("banners").querySelectorAll("[data-upd-start]").forEach((b) => b.onclick = () => startUpdate(b.dataset.updStart));
      $("banners").querySelectorAll("[data-upd-apply]").forEach((b) => b.onclick = () => applyUpdate(b.dataset.updApply));
      $("banners").querySelectorAll("[data-upd-ignore]").forEach((b) => b.onclick = () => ignoreUpdate(b.dataset.updIgnore));
      $("banners").querySelectorAll("[data-upd-open]").forEach((b) => b.onclick = () => openExternal(b.dataset.updOpen));
      $("banners").querySelectorAll("[data-upd-cancel-auto]").forEach((b) => b.onclick = () => cancelAutoApply(b.dataset.updCancelAuto));
      $("banners").querySelectorAll("[data-elevate-btn]").forEach((b) => b.onclick = async () => {
        const origLabel = b.textContent || "🛡️ 授权管理员权限";
        b.disabled = true;
        b.textContent = "等待系统授权...";
        try {
          const r = await api("/api/control/elevate", { method: "POST" });
          if (r?.already_privileged) {
            toast("已拥有管理员权限");
            refreshStatus();
            return;
          }
          b.textContent = "正在切换特权进程...";
          toast("授权成功，正在切换为特权守护进程...");
          let switched = false;
          for (let i = 0; i < 38; i++) {
            await new Promise((res) => setTimeout(res, 400));
            try {
              const nextState = await api("/api/status");
              if (nextState?.env?.is_admin) {
                state = nextState;
                renderStatus();
                loadConfig();
                initLogs();
                toast("已切换为管理员特权模式");
                switched = true;
                break;
              }
            } catch {}
          }
          if (!switched) {
            b.disabled = false;
            b.textContent = origLabel;
            toast("切换特权守护进程超时，请检查日志目录中的 elevated-kotctl.log 后重试", "err");
            refreshStatus();
            initLogs();
          }
        } catch (e) {
          toast(e.message, "err");
          b.disabled = false;
          b.textContent = origLabel;
        }
      });
    }

    // Telemetry lookup
    const telMap = {};
    (tel?.endpoints || []).forEach((e) => { telMap[e.name] = e; });

    // Active / selected node state
    const pinnedNode = cs.active_node || ds.active_node || "";
    const liveSelected = rt?.selected || "";
    const effectiveNode = pinnedNode || liveSelected || "";
    const totalNodes = cs.total_node_count ?? (endpoints || []).length;
    const connectedNodes = cs.connected_node_count ?? 0;
    const enabledNodes = cs.enabled_node_count ?? totalNodes;
    const singleMode = !!cs.single_active_mode;
    const loadPill = $("nodes-load-pill");
    if (loadPill) {
      loadPill.className = `pill mono ${singleMode ? "ok" : ""}`;
      loadPill.textContent = singleMode ? `低负载 ${connectedNodes}/${totalNodes}` : `启用 ${enabledNodes}/${totalNodes}`;
    }
    const activePill = $("active-node-pill");
    if (activePill) {
      activePill.className = `pill ${pinnedNode ? "ok" : ""}`;
      activePill.textContent = pinnedNode
        ? `已锁定：${pinnedNode}`
        : (singleMode ? `省电单节点 (${connectedNodes}/${totalNodes})` : (liveSelected ? `自动均衡 → ${liveSelected}` : "自动均衡"));
    }
    const mobSel = $("mobile-node-select");
    if (mobSel && document.activeElement !== mobSel) {
      const mobSelSig = JSON.stringify([pinnedNode, liveSelected, (endpoints || []).map((e) => [e.name, ds.disabled_nodes?.[e.name] ? 0 : 1, latencies?.[e.name]?.latency_ms || 0, latencies?.[e.name]?.ok ? 1 : 0])]);
      if (mobSelSig !== lastMobSelSig) {
        lastMobSelSig = mobSelSig;
        const opts = [`<option value="" ${!pinnedNode ? "selected" : ""}>${singleMode ? "默认首选" : "自动均衡"}${liveSelected ? " (" + esc(liveSelected) + ")" : ""}</option>`]
          .concat((endpoints || []).map((ep) => {
            const lp = latencies?.[ep.name];
            const dis = !!ds.disabled_nodes?.[ep.name];
            const suffix = lp?.ok ? ` · ${lp.latency_ms}ms` : (dis ? " · 已禁用" : "");
            return `<option value="${esc(ep.name)}" ${pinnedNode === ep.name ? "selected" : ""}>${esc(ep.name)}${suffix}</option>`;
          }));
        mobSel.innerHTML = opts.join("");
      }
    }

    // Dashboard Node Cards Grid (dirty-checked to eliminate mobile DOM thrashing)
    const grid = $("dash-nodes-grid");
    const dashSig = JSON.stringify([
      pinnedNode, effectiveNode, cs.transport,
      (endpoints || []).map((ep) => {
        const te = telMap[ep.name];
        const lp = latencies?.[ep.name];
        return [ep.name, ep.server_addr, ep.transport || "", ds.node_groups?.[ep.name] || "", ds.disabled_nodes?.[ep.name] ? 0 : 1,
          te?.transport || "", te?.active_port || 0, te?.srtt_ms || 0, te?.healthy_slots || 0, Math.round((te?.loss_pct || 0) * 10), te?.active_fec_pct || 0,
          lp ? (lp.ok ? lp.latency_ms : -1) : null];
      }),
    ]);
    if (dashSig !== lastDashSig) {
      lastDashSig = dashSig;
      if (!endpoints || !endpoints.length) {
        grid.innerHTML = `<div class="empty-state"><p>暂无可用节点</p><button class="btn btn-primary btn-sm" id="btn-empty-add-dyn">立即添加或导入 kot://</button></div>`;
        $("btn-empty-add-dyn").onclick = () => openNodeModal(-1);
      } else {
        const dashEps = isMobile ? endpoints.slice(0, 4) : endpoints;
        grid.innerHTML = dashEps.map((ep, i) => {
          const te = telMap[ep.name];
          const lp = latencies?.[ep.name];
          const isDis = !!ds.disabled_nodes?.[ep.name];
          const isPinned = pinnedNode && pinnedNode === ep.name;
          const isEffective = effectiveNode && effectiveNode === ep.name;
          const latencyMs = (te && te.healthy_slots > 0 && te.srtt_ms > 0) ? te.srtt_ms : (lp?.ok ? lp.latency_ms : null);
          const pingPill = latencyMs !== null
            ? `<span class="pill ${latencyClass(latencyMs, true)} mono">${latencyMs}ms</span>`
            : (lp ? `<span class="pill err">超时</span>` : `<span class="pill">未测</span>`);
          const txText = te?.transport ? `${te.transport}${te.active_port ? " :" + te.active_port : ""}` : (ep.transport || cs.transport || "auto");
          const detailText = isDis ? "已禁用（不建立连接）" : (te && te.healthy_slots > 0
            ? `丢包 ${(te.loss_pct || 0).toFixed(1)}% · FEC ${te.active_fec_pct || 0}%`
            : (ep.server_ports?.length ? `ports: ${ep.server_ports.join(",")}` : "待连接"));
          const activeTag = isPinned ? `<span class="pill ok">生效中</span>` : (isEffective ? `<span class="pill ok">优选</span>` : (isDis ? `<span class="pill">禁用</span>` : ""));
          return `<div class="node-card ${isPinned || isEffective ? "active" : ""}" data-d-use="${esc(ep.name)}" style="${isDis ? "opacity:.55" : ""}">
            <div class="nc-head">
              <div><div class="nc-name">${esc(ep.name)} ${activeTag}</div>${ds.node_groups?.[ep.name] ? `<span class="group-tag">${esc(ds.node_groups[ep.name])}</span>` : ""}</div>
              ${pingPill}
            </div>
            <div class="nc-addr mono">${esc(ep.server_addr)}</div>
            <div class="nc-meta mono">
              <span class="badge-mini">${esc(txText)}</span>
              <span class="muted">${esc(detailText)}</span>
            </div>
            <div class="nc-actions">
              <button class="btn ${isPinned ? "btn-primary" : "btn-secondary"} btn-sm" data-d-use="${esc(ep.name)}">${isPinned ? "当前生效" : "设为生效"}</button>
              <button class="btn btn-secondary btn-sm" data-d-ping="${i}">测速</button>
              <button class="btn btn-ghost btn-sm" data-d-edit="${i}">编辑</button>
            </div>
          </div>`;
        }).join("") + (isMobile && endpoints.length > 4
          ? `<button class="btn btn-secondary" style="width:100%" id="btn-dash-more-nodes">查看全部 ${endpoints.length} 个节点 →</button>` : "");
        grid.querySelectorAll(".node-card").forEach((card) => card.onclick = (e) => {
          if (e.target.closest("button")) return;
          switchActiveNode(card.dataset.dUse);
        });
        grid.querySelectorAll("button[data-d-use]").forEach((b) => b.onclick = () => switchActiveNode(b.dataset.dUse));
        grid.querySelectorAll("[data-d-ping]").forEach((b) => b.onclick = () => pingOne(Number(b.dataset.dPing)));
        grid.querySelectorAll("[data-d-edit]").forEach((b) => b.onclick = () => openNodeModal(Number(b.dataset.dEdit)));
        const moreBtn = $("btn-dash-more-nodes");
        if (moreBtn) moreBtn.onclick = () => switchTab("nodes");
      }
    }

    // Group filter chips on Nodes tab (dirty-checked)
    const groups = new Set(["ALL"]);
    (endpoints || []).forEach((ep) => { if (ds.node_groups?.[ep.name]) groups.add(ds.node_groups[ep.name]); });
    if (!groups.has(activeGroupFilter)) activeGroupFilter = "ALL";
    const groupsSig = JSON.stringify([activeGroupFilter, [...groups]]);
    if (groupsSig !== lastGroupsSig) {
      lastGroupsSig = groupsSig;
      $("group-filter-bar").innerHTML = [...groups].map((g) =>
        `<button class="chip ${activeGroupFilter === g ? "active" : ""}" data-grp="${esc(g)}">${g === "ALL" ? "全部" : esc(g)}</button>`
      ).join("");
      $("group-filter-bar").querySelectorAll("[data-grp]").forEach((b) => b.onclick = () => { activeGroupFilter = b.dataset.grp; renderStatus(); });
    }

    // Nodes Table (Desktop) & Compact Cards (Mobile) — dirty-checked!
    const kw = ($("node-search")?.value || "").trim().toLowerCase();
    const rows = (endpoints || []).map((ep, i) => ({ ep, i })).filter(({ ep }) => {
      const grp = ds.node_groups?.[ep.name] || "";
      if (activeGroupFilter !== "ALL" && grp !== activeGroupFilter) return false;
      if (kw && !ep.name.toLowerCase().includes(kw) && !ep.server_addr.toLowerCase().includes(kw) && !grp.toLowerCase().includes(kw)) return false;
      return true;
    });
    const listSig = JSON.stringify([
      pinnedNode, cs.transport, activeGroupFilter, kw,
      rows.map(({ ep, i }) => [i, ep.name, ep.server_addr, ep.transport || "", ds.node_groups?.[ep.name] || "", ds.disabled_nodes?.[ep.name] ? 0 : 1, latencies?.[ep.name]?.latency_ms || 0, latencies?.[ep.name]?.ok ? 1 : (latencies?.[ep.name] ? -1 : 0)]),
    ]);

    if (listSig !== lastNodesSig) {
      lastNodesSig = listSig;
      const ntb = $("nodes-list-body");
      if (!rows.length) {
        ntb.innerHTML = `<tr><td colspan="6" class="empty-cell">无匹配节点</td></tr>`;
      } else {
        ntb.innerHTML = rows.map(({ ep, i }) => {
          const lp = latencies?.[ep.name];
          const isEn = !ds.disabled_nodes?.[ep.name];
          const isPinned = pinnedNode && pinnedNode === ep.name;
          const txSel = `<select class="inline-tx-select" data-tx-idx="${i}">
            <option value="" ${!ep.transport ? "selected" : ""}>继承(${esc(cs.transport || "auto")})</option>
            <option value="auto" ${ep.transport === "auto" ? "selected" : ""}>自动</option>
            <option value="faketcp" ${ep.transport === "faketcp" ? "selected" : ""}>T1 TCP</option>
            <option value="udp" ${ep.transport === "udp" ? "selected" : ""}>T2 UDP</option>
            <option value="xhttp" ${ep.transport === "xhttp" ? "selected" : ""}>T3 XHTTP</option>
          </select>`;
          const pingTxt = lp ? `<span class="pill ${latencyClass(lp.latency_ms, lp.ok)} mono">${lp.ok ? lp.latency_ms + "ms" : "超时"}</span>` : `<span class="pill">未测</span>`;
          return `<tr class="${isPinned ? "active-node-row" : ""} ${!isEn ? "disabled-node-row" : ""}">
            <td><input type="checkbox" data-toggle-node="${esc(ep.name)}" ${isEn ? "checked" : ""} title="启用/禁用该节点连接"></td>
            <td><strong>${esc(ep.name)}</strong> ${isPinned ? `<span class="pill ok">生效中</span>` : ""}${ds.node_groups?.[ep.name] ? `<div><span class="group-tag">${esc(ds.node_groups[ep.name])}</span></div>` : ""}</td>
            <td class="mono">${esc(ep.server_addr)}</td>
            <td>${txSel}</td>
            <td>${pingTxt}</td>
            <td><div class="row-actions">
              <button class="btn ${isPinned ? "btn-primary" : "btn-secondary"} btn-sm" data-use-node="${esc(ep.name)}">${isPinned ? "生效中" : "启用"}</button>
              <button class="btn btn-ghost btn-sm" data-ping="${i}">测速</button>
              <button class="btn btn-ghost btn-sm" data-export="${i}">URI</button>
              <button class="btn btn-secondary btn-sm" data-edit="${i}">编辑</button>
              <button class="btn btn-danger btn-sm" data-del="${i}">删除</button>
            </div></td>
          </tr>`;
        }).join("");
        ntb.querySelectorAll("[data-toggle-node]").forEach((el) => el.onchange = () => toggleNodeEnabled(el.dataset.toggleNode, el.checked));
        ntb.querySelectorAll("[data-use-node]").forEach((b) => b.onclick = () => switchActiveNode(b.dataset.useNode));
        ntb.querySelectorAll("[data-tx-idx]").forEach((sel) => sel.onchange = async () => {
          try {
            await api("/api/control/transport", { method: "POST", body: { index: Number(sel.dataset.txIdx), transport: sel.value } });
            toast(`代理方式已切换：${sel.value || "继承全局"}`);
            loadConfig(); refreshStatus();
          } catch (err) { toast(err.message, "err"); }
        });
        ntb.querySelectorAll("[data-ping]").forEach((b) => b.onclick = () => pingOne(Number(b.dataset.ping)));
        ntb.querySelectorAll("[data-export]").forEach((b) => b.onclick = () => exportURI(Number(b.dataset.export)));
        ntb.querySelectorAll("[data-edit]").forEach((b) => b.onclick = () => openNodeModal(Number(b.dataset.edit)));
        ntb.querySelectorAll("[data-del]").forEach((b) => b.onclick = () => delNode(Number(b.dataset.del)));
      }
    }

    if (listSig !== lastMobNodesSig) {
      lastMobNodesSig = listSig;
      const ml = $("nodes-mobile-list");
      if (ml) {
        if (!rows.length) {
          ml.innerHTML = `<div class="card"><div class="empty-state"><p>无匹配节点</p></div></div>`;
        } else {
          ml.innerHTML = rows.map(({ ep, i }) => {
            const lp = latencies?.[ep.name];
            const isEn = !ds.disabled_nodes?.[ep.name];
            const isPinned = pinnedNode && pinnedNode === ep.name;
            const grp = ds.node_groups?.[ep.name] || "";
            const badges = [];
            if (grp) badges.push(`<span class="group-tag">${esc(grp)}</span>`);
            if (ep.server_ports?.length) badges.push(`<span class="badge-mini">ports:${esc(ep.server_ports.join(","))}</span>`);
            if (ep.xhttp?.cf_dynamic?.enabled) badges.push(`<span class="badge-mini">CF</span>`);
            const pingTxt = lp ? `<span class="pill ${latencyClass(lp.latency_ms, lp.ok)} mono">${lp.ok ? lp.latency_ms + "ms" : "超时"}</span>` : `<span class="pill">未测</span>`;
            const txSel = `<select class="inline-tx-select" data-mtx-idx="${i}">
              <option value="" ${!ep.transport ? "selected" : ""}>继承</option>
              <option value="auto" ${ep.transport === "auto" ? "selected" : ""}>自动</option>
              <option value="faketcp" ${ep.transport === "faketcp" ? "selected" : ""}>T1 TCP</option>
              <option value="udp" ${ep.transport === "udp" ? "selected" : ""}>T2 UDP</option>
              <option value="xhttp" ${ep.transport === "xhttp" ? "selected" : ""}>T3 XHTTP</option>
            </select>`;
            return `<div class="nm-card ${isPinned ? "active" : ""} ${!isEn ? "disabled" : ""}">
              <div class="nm-top">
                <input type="checkbox" data-mtoggle="${esc(ep.name)}" ${isEn ? "checked" : ""} style="width:16px;height:16px;flex-shrink:0">
                <div class="nm-title">${esc(ep.name)} ${isPinned ? `<span class="pill ok">生效</span>` : ""}</div>
                ${pingTxt}
              </div>
              <div class="nm-addr mono">${esc(ep.server_addr)}</div>
              ${badges.length ? `<div class="nm-meta">${badges.join(" ")}</div>` : ""}
              <div class="nm-actions">
                <button class="btn ${isPinned ? "btn-primary" : "btn-secondary"} btn-sm" data-muse="${esc(ep.name)}">${isPinned ? "生效中" : "启用"}</button>
                ${txSel}
                <button class="btn btn-ghost btn-sm" data-mping="${i}">测速</button>
                <button class="btn btn-ghost btn-sm" data-medit="${i}">编辑</button>
                <button class="btn btn-danger btn-sm" data-mdel="${i}">删</button>
              </div>
            </div>`;
          }).join("");
          ml.querySelectorAll("[data-mtoggle]").forEach((el) => el.onchange = () => toggleNodeEnabled(el.dataset.mtoggle, el.checked));
          ml.querySelectorAll("[data-muse]").forEach((b) => b.onclick = () => switchActiveNode(b.dataset.muse));
          ml.querySelectorAll("[data-mtx-idx]").forEach((sel) => sel.onchange = async () => {
            try {
              await api("/api/control/transport", { method: "POST", body: { index: Number(sel.dataset.mtxIdx), transport: sel.value } });
              toast(`代理方式已切换：${sel.value || "继承全局"}`);
              loadConfig(); refreshStatus();
            } catch (err) { toast(err.message, "err"); }
          });
          ml.querySelectorAll("[data-mping]").forEach((b) => b.onclick = () => pingOne(Number(b.dataset.mping)));
          ml.querySelectorAll("[data-medit]").forEach((b) => b.onclick = () => openNodeModal(Number(b.dataset.medit)));
          ml.querySelectorAll("[data-mdel]").forEach((b) => b.onclick = () => delNode(Number(b.dataset.mdel)));
        }
      }
    }

    // Balancer Scores (dirty-checked)
    const scEl = $("balancer-scores");
    if (rt?.scores?.length) {
      const scSig = JSON.stringify([rt.selected || "", rt.scores.map((s) => [s.name, s.srtt_ms, s.loss_pct, Number(s.score || 0).toFixed(2)])]);
      if (scSig !== lastScoresSig) {
        lastScoresSig = scSig;
        const maxS = Math.max(1, ...rt.scores.map((s) => Number(s.score || 0)));
        scEl.innerHTML = rt.scores.map((sc) => {
          const pct = Math.max(4, Math.min(100, (Number(sc.score || 0) / maxS) * 100));
          return `<div class="score-chip">
            <div style="display:flex;justify-content:space-between;align-items:center"><strong>${esc(sc.name)}</strong>${rt.selected === sc.name ? `<span class="pill ok">优选</span>` : ""}</div>
            <div class="muted mono" style="margin-top:4px">${sc.srtt_ms || 0}ms · ${(sc.loss_pct || 0).toFixed(1)}% · ${Number(sc.score || 0).toFixed(2)}</div>
            <div class="score-bar"><i style="width:${pct.toFixed(0)}%"></i></div>
          </div>`;
        }).join("");
      }
    }
  }

  async function toggleNodeEnabled(name, enabled) {
    try {
      await api("/api/endpoints/toggle", { method: "POST", body: { name, enabled } });
      toast(enabled ? `已启用 ${name}` : `已禁用 ${name}（不再连接）`);
      refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  }
  // Active Node Switching
  async function switchActiveNode(name) {
    try {
      const r = await api("/api/control/active-node", { method: "POST", body: { name: name || "" } });
      toast(r.active_node ? `已切换生效节点：${r.active_node}` : "已切换为自动均衡模式");
      await loadConfig();
      await refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  }
  $("mobile-node-select").onchange = (e) => switchActiveNode(e.target.value);
  $("btn-dash-auto-node").onclick = () => switchActiveNode("");
  $("btn-nodes-auto-node").onclick = () => switchActiveNode("");

  $("node-search").oninput = renderStatus;

  // Controls
  let powerBusy = false;
  async function toggleStartStop() {
    if (powerBusy) return;
    const running = state?.core?.state === "running";
    const isAndroidVpn = platformName === "android" && state?.settings?.android_proxy_mode === "vpn";
    const vpnOn = !isAndroidVpn || !!(state?.tun_active || (window.KotAndroid?.isVpnRunning ? window.KotAndroid.isVpnRunning() : false));
    powerBusy = true;
    try {
      if (running && vpnOn) {
        if (window.KotAndroid?.stopVpn) window.KotAndroid.stopVpn();
        else if (platformName === "android" && window.__TAURI__?.core?.invoke) await tauriInvoke("android_vpn_stop").catch(() => {});
        await api("/api/control/stop", { method: "POST" });
        toast("已停止");
      } else {
        $("btn-start-stop-label").textContent = "连接中...";
        $("mobile-power-label").textContent = "连接中...";
        $("mobile-hero-meta").textContent = isAndroidVpn ? "正在验证节点连通性，成功后开启 VPN..." : "正在启动...";
        if (!running) {
          await api("/api/control/start", { method: "POST" });
        }
        if (isAndroidVpn) {
          // Only attach Android VpnService / system proxy after kot establishes a real connection.
          const wr = await api("/api/control/wait-ready", { method: "POST", body: { timeout_ms: 12000 } });
          if (!wr?.ok) {
            toast(`连接失败，未开启 VPN：${wr?.error || "节点无响应"}`, "err");
            return;
          }
          const mtu = state?.settings?.android_vpn_mtu || 1500;
          const bypass = state?.settings?.android_bypass_lan !== false;
          if (window.KotAndroid?.startVpn) window.KotAndroid.startVpn(mtu, bypass);
          else if (window.__TAURI__?.core?.invoke) await tauriInvoke("android_vpn_start", { mtu, bypassLan: bypass });
          toast(`连接成功 (${wr.latency_ms || 0}ms)，已开启 VPN`);
        } else {
          toast("已启动");
        }
      }
    } catch (e) { toast(e.message, "err"); }
    finally {
      powerBusy = false;
      refreshStatus();
    }
  }
  $("btn-start-stop").onclick = toggleStartStop;
  $("btn-mobile-power").onclick = toggleStartStop;

  document.querySelectorAll("#mode-switch button").forEach((b) => b.onclick = async () => {
    try { await api("/api/control/mode", { method: "POST", body: { mode: b.dataset.mode } }); toast("分流模式已切换"); refreshStatus(); }
    catch (e) { toast(e.message, "err"); }
  });
  document.querySelectorAll("#tx-switch button").forEach((b) => b.onclick = async () => {
    try { await api("/api/control/transport", { method: "POST", body: { transport: b.dataset.tx } }); toast(`代理方式已切换：${b.dataset.tx}`); refreshStatus(); }
    catch (e) { toast(e.message, "err"); }
  });
  $("top-sysproxy").onchange = async (e) => {
    try { await api("/api/control/sysproxy", { method: "POST", body: { enabled: e.target.checked } }); toast(e.target.checked ? "系统代理已开启" : "系统代理已关闭"); refreshStatus(); }
    catch (err) { e.target.checked = !e.target.checked; toast(err.message, "err"); }
  };

  async function pingOne(idx) {
    try {
      const r = await api("/api/tools/ping", { method: "POST", body: { index: idx } });
      toast(r.ok ? `${r.name}: ${r.latency_ms}ms (${r.method})` : `${r.name}: ${r.error || "超时"}`, r.ok ? "ok" : "err");
      refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  async function pingAll() {
    toast("正在并发测速...");
    try {
      const d = await api("/api/tools/ping-all", { method: "POST" });
      const ok = (d.results || []).filter((x) => x.ok).length;
      toast(`测速完成：${ok}/${(d.results || []).length} 可达`);
      refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  $("btn-dash-ping-all").onclick = pingAll;
  $("btn-nodes-ping-all").onclick = pingAll;

  async function exportURI(idx) {
    try {
      const d = await api(`/api/uri/export/${idx}`);
      await navigator.clipboard.writeText(d.uri);
      toast("kot:// 链接已复制");
    } catch (e) { toast(e.message, "err"); }
  }

  async function loadInterfaces() {
    try {
      const d = await api("/api/tools/interfaces");
      $("nic-list").innerHTML = (d.interfaces || []).map((it) => `<option value="${esc(it.name)}">${esc(it.name)} ${esc((it.addrs || []).join(","))}</option>`).join("");
    } catch {}
  }

  // Policy Target Helpers (Clash-Verge-style: PROXY / DIRECT / BLOCK / PROXY:@group / PROXY:<node>)
  function normalizePolicyValue(raw) {
    const s = String(raw || "PROXY").trim();
    const up = s.toUpperCase();
    if (up === "DIRECT") return "DIRECT";
    if (up === "BLOCK" || up === "REJECT") return "BLOCK";
    if (up === "PROXY" || !s) return "PROXY";
    if (up.startsWith("PROXY:")) {
      const target = s.slice(6).trim();
      return target ? `PROXY:${target}` : "PROXY";
    }
    return "PROXY";
  }

  function policyClass(act) {
    const v = normalizePolicyValue(act);
    if (v === "DIRECT") return "ok";
    if (v === "BLOCK") return "err";
    if (v.startsWith("PROXY:")) return "accent";
    return "warn";
  }

  function formatPolicyLabel(act) {
    const v = normalizePolicyValue(act);
    if (v === "DIRECT") return "直连 (DIRECT)";
    if (v === "BLOCK") return "拦截 (BLOCK)";
    if (v === "PROXY") return "自动优选 (PROXY)";
    const target = v.slice(6);
    if (target.startsWith("@")) return `分组 ${target}`;
    return `节点 ${target}`;
  }

  function collectNodePolicyTargets() {
    const eps = kotCfg?.endpoints || state?.endpoints || [];
    const groupsMap = state?.settings?.node_groups || {};
    const disabledMap = state?.settings?.disabled_nodes || {};
    const groupCounts = new Map();
    const enabledNodes = [];
    const disabledNodes = [];
    for (const ep of eps) {
      const name = ep.name;
      if (!name) continue;
      const grp = String(groupsMap[name] || ep.group || "").trim();
      const isDisabled = !!disabledMap[name];
      if (!isDisabled) {
        enabledNodes.push({ name, grp });
        if (grp) groupCounts.set(grp, (groupCounts.get(grp) || 0) + 1);
      } else {
        disabledNodes.push({ name, grp });
      }
    }
    const groups = Array.from(groupCounts.entries()).sort((a, b) => a[0].localeCompare(b[0]));
    return { groups, enabledNodes, disabledNodes };
  }

  function buildPolicyOptionsHtml(selectedRaw) {
    const selected = normalizePolicyValue(selectedRaw);
    const { groups, enabledNodes, disabledNodes } = collectNodePolicyTargets();
    const seen = new Set(["PROXY", "DIRECT", "BLOCK"]);
    const opt = (val, label) => `<option value="${esc(val)}"${val === selected ? " selected" : ""}>${esc(label)}</option>`;
    let html = [
      opt("PROXY", "🌐 自动优选 (PROXY)"),
      opt("DIRECT", "⚡ 直连 (DIRECT)"),
      opt("BLOCK", "🚫 拦截 (BLOCK)"),
    ].join("");
    if (groups.length) {
      html += `<optgroup label="地区分组（组内自动优选）">` + groups.map(([g, cnt]) => {
        const val = `PROXY:@${g}`;
        seen.add(val);
        return opt(val, `📁 分组 @${g} (${cnt} 节点)`);
      }).join("") + `</optgroup>`;
    }
    if (enabledNodes.length) {
      html += `<optgroup label="指定节点（故障自动回退）">` + enabledNodes.map(({ name, grp }) => {
        const val = `PROXY:${name}`;
        seen.add(val);
        return opt(val, `🔹 ${name}${grp ? ` [${grp}]` : ""}`);
      }).join("") + `</optgroup>`;
    }
    if (disabledNodes.length) {
      const matchedDisabled = disabledNodes.filter(({ name }) => `PROXY:${name}` === selected);
      if (matchedDisabled.length) {
        html += `<optgroup label="已禁用节点">` + matchedDisabled.map(({ name, grp }) => {
          const val = `PROXY:${name}`;
          seen.add(val);
          return opt(val, `⚠️ ${name}${grp ? ` [${grp}]` : ""} (已禁用)`);
        }).join("") + `</optgroup>`;
      }
    }
    if (!seen.has(selected)) {
      html += `<optgroup label="当前自定义">` + opt(selected, `🎯 ${selected}`) + `</optgroup>`;
    }
    return html;
  }

  function refreshPolicyDropdowns() {
    ["qr-act", "clash-default-action"].forEach((id) => {
      const el = $(id);
      if (!el) return;
      const cur = el.value || "PROXY";
      el.innerHTML = buildPolicyOptionsHtml(cur);
    });
  }

  // Structured Rules Table (Desktop table + Mobile touch cards)
  function renderRulesTable() {
    refreshPolicyDropdowns();
    const rules = (kotCfg?.routing?.rules || []).slice();
    const kw = ($("rule-search")?.value || "").trim().toLowerCase();
    $("rt-total-badge").textContent = String(rules.length);
    const filtered = rules.map((raw, i) => ({ raw, i })).filter(({ raw }) => !kw || raw.toLowerCase().includes(kw));
    const tb = $("rules-table-body");
    const ml = $("rules-mobile-list");
    if (!filtered.length) {
      tb.innerHTML = `<tr><td colspan="4" class="empty-cell">暂无规则</td></tr>`;
      if (ml) ml.innerHTML = `<div class="empty-state"><p>暂无规则</p></div>`;
      return;
    }
    const slice = filtered.slice(0, 200);
    tb.innerHTML = slice.map(({ raw, i }) => {
      const parts = raw.split(",").map((s) => s.trim());
      const typ = parts[0] || "-";
      const val = typ.toUpperCase() === "MATCH" ? "*" : (parts[1] || "-");
      const act = typ.toUpperCase() === "MATCH" ? (parts[1] || "-") : (parts[2] || "-");
      const actCls = policyClass(act);
      return `<tr>
        <td><span class="badge-mini mono">${esc(typ)}</span></td>
        <td class="mono">${esc(val)}</td>
        <td><span class="pill ${actCls} mono" title="${esc(act)}">${esc(formatPolicyLabel(act))}</span></td>
        <td style="text-align:right"><button class="btn btn-ghost btn-sm" data-del-rule="${i}">删除</button></td>
      </tr>`;
    }).join("");
    if (ml) {
      ml.innerHTML = slice.map(({ raw, i }) => {
        const parts = raw.split(",").map((s) => s.trim());
        const typ = parts[0] || "-";
        const val = typ.toUpperCase() === "MATCH" ? "*" : (parts[1] || "-");
        const act = typ.toUpperCase() === "MATCH" ? (parts[1] || "-") : (parts[2] || "-");
        const actCls = policyClass(act);
        return `<div class="rule-m-card">
          <div class="rule-m-top">
            <span class="badge-mini mono">${esc(typ)}</span>
            <span class="pill ${actCls} mono" title="${esc(act)}">${esc(formatPolicyLabel(act))}</span>
            <button class="btn btn-ghost btn-sm" data-del-rule="${i}">删除</button>
          </div>
          <div class="rule-m-val mono">${esc(val)}</div>
        </div>`;
      }).join("");
    }
    const bindDel = (root) => root && root.querySelectorAll("[data-del-rule]").forEach((b) => b.onclick = async () => {
      kotCfg.routing.rules.splice(Number(b.dataset.delRule), 1);
      $("rt-rules").value = kotCfg.routing.rules.join("\n");
      renderRulesTable();
      try {
        await api("/api/config", { method: "PUT", body: { config: kotCfg, restart: state?.core?.state === "running" } });
        toast("规则已删除"); refreshStatus();
      } catch (err) { toast(err.message, "err"); }
    });
    bindDel(tb);
    bindDel(ml);
  }
  $("rule-search").oninput = renderRulesTable;
  $("btn-toggle-rule-raw").onclick = () => {
    const rawWrap = $("rt-raw-wrap");
    const showRaw = rawWrap.classList.contains("hidden");
    rawWrap.classList.toggle("hidden", !showRaw);
    $("rt-table-wrap").classList.toggle("hidden", showRaw);
    $("btn-toggle-rule-raw").textContent = showRaw ? "列表视图" : "文本编辑";
  };
  $("quick-rule-form").onsubmit = async (e) => {
    e.preventDefault();
    if (!kotCfg) await loadConfig();
    const typ = $("qr-type").value;
    const val = $("qr-val").value.trim();
    const act = $("qr-act").value;
    if (typ !== "MATCH" && !val) return toast("请输入匹配内容", "err");
    const line = typ === "MATCH" ? `MATCH,${act}` : `${typ},${val},${act}`;
    kotCfg.routing = kotCfg.routing || {};
    kotCfg.routing.rules = [line, ...(kotCfg.routing.rules || [])];
    $("rt-rules").value = kotCfg.routing.rules.join("\n");
    $("qr-val").value = "";
    renderRulesTable();
    try {
      await api("/api/config", { method: "PUT", body: { config: kotCfg, restart: state?.core?.state === "running" } });
      toast("规则已添加并热重载"); refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  };

  async function loadConfig() {
    try {
      const d = await api("/api/config");
      kotCfg = d.config;
      kotRaw = d.raw || "";
      $("nodes-cfg-path").textContent = d.path || "";
      if (kotCfg) {
        $("kot-psk").value = kotCfg.psk || "";
        $("kot-transport").value = kotCfg.transport || "auto";
        $("kot-cipher").value = kotCfg.cipher || "auto";
        $("kot-tls-enabled").checked = kotCfg.tls?.enabled !== false;
        $("kot-fp").value = kotCfg.tls?.fingerprint || "chrome";
        $("kot-sni").value = kotCfg.tls?.sni || "www.microsoft.com";
        $("kot-stripe").value = String(kotCfg.stripe_conns ?? "auto");
        $("kot-bw").value = kotCfg.kcp?.bandwidth_mbps ?? 0;
        $("kot-max-bw").value = kotCfg.kcp?.max_bandwidth_mbps || "";
        $("kot-max-down").value = kotCfg.kcp?.max_down_bandwidth_mbps || "";
        $("kot-max-up").value = kotCfg.kcp?.max_up_bandwidth_mbps || "";
        $("kot-auto-tune").checked = kotCfg.kcp?.auto_tune !== false;
        $("kot-auto-fec").checked = kotCfg.kcp?.auto_fec !== false;
        $("kot-datagram").checked = kotCfg.datagram?.enabled !== false;
        $("kot-mtu").value = kotCfg.kcp?.mtu || 1350;
        $("kot-interface").value = kotCfg.interface || "";
        $("set-tun-enabled").checked = !!kotCfg.tun?.enabled;
        const mPort = (kotCfg.mixed?.listen || "127.0.0.1:7890").split(":").pop();
        $("set-mixed-port").value = mPort;
        $("set-allow-lan").value = String((kotCfg.mixed?.listen || "").startsWith("0.0.0.0:"));

        $("rt-mode").value = kotCfg.routing?.mode || "rule";
        $("rt-balancer").value = kotCfg.routing?.balancer || "auto";
        $("rt-sniff").checked = kotCfg.routing?.sniff !== false;
        $("rt-builtin").checked = kotCfg.routing?.builtin_rules !== false;
        $("dns-fakeip").checked = !!kotCfg.dns?.fake_ip;
        $("dns-listen").value = kotCfg.dns?.listen || "127.0.0.1:1053";
        $("rt-direct-domains").value = (kotCfg.routing?.direct_domains || []).join(", ");
        $("rt-proxy-domains").value = (kotCfg.routing?.proxy_domains || []).join(", ");
        $("rt-block-domains").value = (kotCfg.routing?.block_domains || []).join(", ");
        $("rt-rules").value = (kotCfg.routing?.rules || []).join("\n");
        renderRulesTable();

        const cf = kotCfg.xhttp?.cf_dynamic || {};
        $("cf-enabled").checked = !!cf.enabled;
        $("cf-status-pill").className = `pill ${cf.enabled ? "ok" : ""}`;
        $("cf-status-pill").textContent = cf.enabled ? "已启用" : "未启用";
        $("cf-auto-select").checked = cf.auto_select_ip !== false;
        $("cf-xhttp-path").value = kotCfg.xhttp?.path || "";
        $("cf-domain").value = cf.domain || "";
        $("cf-auth-token").value = cf.auth_token || "";
        $("cf-auth-header").value = cf.auth_header || "";
        $("cf-host-format").value = cf.host_format || "masked";
        $("cf-plain-http").checked = !!kotCfg.xhttp?.plain_http;
        $("cf-insecure-tls").checked = kotCfg.xhttp?.insecure_skip_verify !== false;
        $("cf-preferred-ips").value = (cf.preferred_ips || []).join("\n");
        cfDomains = (cf.domains || []).map((x) => typeof x === "string" ? { domain: x } : Object.assign({}, x));
        renderCFDomains();
      }
      if (state?.settings) {
        const ds = state.settings;
        $("set-kot-bin").value = ds.kot_binary_path || "";
        $("set-delay-url").value = ds.delay_test_url || "";
        $("set-autostart-core").checked = !!ds.auto_start_core;
        $("set-single-active").checked = ds.single_active_mode !== undefined ? !!ds.single_active_mode : isMobile;
        $("and-mode").value = ds.android_proxy_mode || "vpn";
        $("and-root").checked = !!ds.android_use_root;
        $("and-bypass-lan").checked = ds.android_bypass_lan !== false;
        $("and-mtu").value = ds.android_vpn_mtu || 1500;
        $("and-per-app-mode").value = ds.android_per_app_mode || "all";
        $("and-per-app-pkgs").value = (ds.android_per_app_pkgs || []).join("\n");
        $("set-auto-check-update").checked = ds.auto_check_update !== false;
        $("set-auto-update").checked = ds.auto_update !== false;
        $("set-include-prerelease").checked = ds.include_prerelease !== false;
        $("set-update-mirror").value = ds.update_mirror_url || "";
      }
      if (document.activeElement !== $("raw-yaml-editor")) $("raw-yaml-editor").value = kotRaw;
      loadRuleSubscriptions();
    } catch {}
  }

  // Clash-Verge-Style Category Rule Subscriptions (MetaCubeX AI + blackmatrix7 Streaming + Loyalsoldier CN)
  let ruleSubs = [];
  let ruleSubsBusy = false;
  let ruleSubCatFilter = "all";

  if ($("rs-cat-filter")) {
    $("rs-cat-filter").querySelectorAll("[data-rs-cat]").forEach((btn) => {
      btn.onclick = () => {
        ruleSubCatFilter = btn.dataset.rsCat || "all";
        $("rs-cat-filter").querySelectorAll("[data-rs-cat]").forEach((b) => b.classList.toggle("active", b === btn));
        renderRuleSubs();
      };
    });
  }

  function applyRuleSubMeta(d) {
    if (!d) return;
    ruleSubs = d.subscriptions || [];
    $("rs-active-badge").textContent = `${d.active_rulesets || 0}/${ruleSubs.filter((x) => x.enabled).length}`;
    if ($("rs-auto-update") && d.auto_update_rules !== undefined) {
      $("rs-auto-update").checked = !!d.auto_update_rules;
    }
    if ($("rs-auto-interval") && d.rule_update_interval_hours) {
      const iv = String(d.rule_update_interval_hours);
      if (Array.from($("rs-auto-interval").options).some((o) => o.value === iv)) {
        $("rs-auto-interval").value = iv;
      }
    }
    if ($("rs-auto-meta")) {
      const geoInfo = d.geoip_last_updated
        ? `GeoIP 已更新 (${d.geoip_last_updated})`
        : `GeoIP ${d.geoip_count || 0} 项启用（内置库）`;
      const autoInfo = d.auto_update_rules
        ? `下次自动更新: ${d.rules_next_auto_update || "启动后检查"}`
        : "自动更新已关闭";
      const lastInfo = d.rules_last_auto_update ? ` · 上次: ${d.rules_last_auto_update}` : "";
      $("rs-auto-meta").textContent = `${geoInfo} · ${autoInfo}${lastInfo}`;
    }
  }

  async function loadRuleSubscriptions() {
    try {
      const d = await api("/api/rules/subscriptions");
      applyRuleSubMeta(d);
      renderRuleSubs();
    } catch {}
  }

  function inferSubCategory(sub) {
    if (sub.category) return sub.category;
    const t = String(sub.tag || "").toLowerCase();
    if (t === "ai" || t.includes("openai") || t.includes("claude") || t.includes("gemini")) return "ai";
    if (["youtube", "netflix", "disney", "tiktok", "spotify", "streaming", "bilibili", "bahamut"].includes(t)) return "streaming";
    if (t.startsWith("geoip") || t === "cncidr" || t === "lancidr") return "geoip";
    if (["telegram", "github", "google", "microsoft", "apple"].includes(t)) return "service";
    if (["reject", "private", "direct", "proxy"].includes(t)) return "base";
    return "custom";
  }

  function renderRuleSubs() {
    const tb = $("rule-subs-body");
    const ml = $("rule-subs-mobile");
    if (!tb) return;
    refreshPolicyDropdowns();
    if (!ruleSubs.length) {
      tb.innerHTML = `<tr><td colspan="5" class="empty-cell">暂无分流规则库，点击「恢复默认规则库」一键加载 AI / 流媒体 / 大陆全量分流库</td></tr>`;
      if (ml) ml.innerHTML = `<div class="empty-state"><p>暂无分流规则库，点击「恢复默认规则库」一键加载</p></div>`;
      return;
    }
    const items = ruleSubs.map((sub, i) => ({ sub, i, cat: inferSubCategory(sub) }))
      .filter(({ cat }) => ruleSubCatFilter === "all" || cat === ruleSubCatFilter);
    if (!items.length) {
      tb.innerHTML = `<tr><td colspan="5" class="empty-cell">该分类下暂无规则集</td></tr>`;
      if (ml) ml.innerHTML = `<div class="empty-state"><p>该分类下暂无规则集</p></div>`;
      return;
    }
    tb.innerHTML = items.map(({ sub, i }) => {
      const act = normalizePolicyValue(sub.action || "PROXY");
      const actCls = policyClass(act);
      const isSeed = sub.last_updated === "内置精简库";
      const statusHtml = sub.last_error
        ? `<span class="pill err">失败</span><span class="sub-err" title="${esc(sub.last_error)}">${esc(sub.last_error)}</span>`
        : sub.entry_count
          ? `<span class="pill ${isSeed ? "" : "ok"} mono">${sub.entry_count.toLocaleString()} 条</span><span class="sub-url">${esc(sub.last_updated || "")}</span>`
          : `<span class="pill">未拉取</span>`;
      const iconPrefix = sub.icon ? `<span class="rs-icon">${esc(sub.icon)}</span>` : "";
      return `<tr>
        <td><input type="checkbox" data-rs-toggle="${i}" ${sub.enabled ? "checked" : ""}></td>
        <td>
          ${iconPrefix}<strong>${esc(sub.name || sub.tag)}</strong>
          <span class="badge-mini mono" style="margin-left:5px">${esc(sub.tag)}</span>
          <span class="sub-url mono" title="${esc(sub.url)}">${esc(sub.url)}</span>
        </td>
        <td>
          <select class="policy-select policy-${actCls}" data-rs-act="${i}" title="选择该分类使用的节点、分组或直连/拦截">${buildPolicyOptionsHtml(act)}</select>
        </td>
        <td>${statusHtml}</td>
        <td style="text-align:right">
          <div class="row-actions">
            <button class="btn btn-ghost btn-sm" data-rs-up="${i}" title="上移优先级" ${i === 0 ? "disabled" : ""}>↑</button>
            <button class="btn btn-ghost btn-sm" data-rs-down="${i}" title="下移优先级" ${i === ruleSubs.length - 1 ? "disabled" : ""}>↓</button>
            <button class="btn btn-secondary btn-sm" data-rs-upd="${esc(sub.tag)}" ${ruleSubsBusy ? "disabled" : ""}>更新</button>
            <button class="btn btn-ghost btn-sm" data-rs-del="${i}" ${ruleSubsBusy ? "disabled" : ""}>删除</button>
          </div>
        </td>
      </tr>`;
    }).join("");

    if (ml) {
      ml.innerHTML = items.map(({ sub, i }) => {
        const act = normalizePolicyValue(sub.action || "PROXY");
        const actCls = policyClass(act);
        const isSeed = sub.last_updated === "内置精简库";
        const statusPill = sub.last_error
          ? `<span class="pill err">失败</span>`
          : sub.entry_count
            ? `<span class="pill ${isSeed ? "" : "ok"} mono">${sub.entry_count.toLocaleString()} 条</span>`
            : `<span class="pill">未拉取</span>`;
        const iconPrefix = sub.icon ? `<span class="rs-icon">${esc(sub.icon)}</span>` : "";
        return `<div class="rs-card ${sub.enabled ? "" : "disabled"}">
          <div class="rs-card-top">
            <input type="checkbox" data-rs-toggle="${i}" ${sub.enabled ? "checked" : ""}>
            <div class="rs-card-title">${iconPrefix}${esc(sub.name || sub.tag)}</div>
            ${statusPill}
          </div>
          <div class="rs-card-meta">
            <span class="badge-mini mono">${esc(sub.tag)}</span>
            ${sub.last_updated ? `<span class="mono">${esc(sub.last_updated)}</span>` : ""}
          </div>
          ${sub.last_error ? `<div class="sub-err">${esc(sub.last_error)}</div>` : ""}
          <div class="rs-card-policy">
            <select class="policy-select policy-${actCls}" data-rs-act="${i}">${buildPolicyOptionsHtml(act)}</select>
          </div>
          <div class="rs-card-actions">
            <button class="btn btn-ghost btn-sm btn-move" data-rs-up="${i}" title="上移" ${i === 0 ? "disabled" : ""}>↑</button>
            <button class="btn btn-ghost btn-sm btn-move" data-rs-down="${i}" title="下移" ${i === ruleSubs.length - 1 ? "disabled" : ""}>↓</button>
            <button class="btn btn-secondary btn-sm" data-rs-upd="${esc(sub.tag)}" ${ruleSubsBusy ? "disabled" : ""}>更新</button>
            <button class="btn btn-ghost btn-sm" data-rs-del="${i}" ${ruleSubsBusy ? "disabled" : ""}>删除</button>
          </div>
        </div>`;
      }).join("");
    }

    const bindRuleSubEvents = (root) => {
      if (!root) return;
      root.querySelectorAll("[data-rs-toggle]").forEach((el) => el.onchange = async () => {
        ruleSubs[Number(el.dataset.rsToggle)].enabled = el.checked;
        await saveRuleSubs();
      });
      root.querySelectorAll("[data-rs-act]").forEach((el) => el.onchange = async () => {
        const idx = Number(el.dataset.rsAct);
        ruleSubs[idx].action = el.value;
        await saveRuleSubs(false, `${ruleSubs[idx].name || ruleSubs[idx].tag} → ${formatPolicyLabel(el.value)}`);
      });
      root.querySelectorAll("[data-rs-up]").forEach((el) => el.onclick = async () => {
        const idx = Number(el.dataset.rsUp);
        if (idx <= 0) return;
        [ruleSubs[idx - 1], ruleSubs[idx]] = [ruleSubs[idx], ruleSubs[idx - 1]];
        await saveRuleSubs(false, "已调整规则优先级");
      });
      root.querySelectorAll("[data-rs-down]").forEach((el) => el.onclick = async () => {
        const idx = Number(el.dataset.rsDown);
        if (idx >= ruleSubs.length - 1) return;
        [ruleSubs[idx + 1], ruleSubs[idx]] = [ruleSubs[idx], ruleSubs[idx + 1]];
        await saveRuleSubs(false, "已调整规则优先级");
      });
      root.querySelectorAll("[data-rs-del]").forEach((el) => el.onclick = async () => {
        const idx = Number(el.dataset.rsDel);
        if (!confirm(`确定删除规则集订阅 ${ruleSubs[idx]?.tag}？`)) return;
        ruleSubs.splice(idx, 1);
        await saveRuleSubs();
      });
      root.querySelectorAll("[data-rs-upd]").forEach((el) => el.onclick = () => updateRuleSubs(el.dataset.rsUpd));
    };
    bindRuleSubEvents(tb);
    bindRuleSubEvents(ml);
  }

  async function saveRuleSubs(resetDefault = false, customToast = "") {
    try {
      const d = await api("/api/rules/subscriptions", {
        method: "PUT",
        body: resetDefault ? { reset_default: true } : { subscriptions: ruleSubs },
      });
      applyRuleSubMeta(d);
      renderRuleSubs();
      toast(customToast || (resetDefault ? "已恢复默认全量规则库（含 AI / 流媒体 / GeoIP）" : "分流策略已保存并热重载生效"));
      loadConfig();
    } catch (err) { toast(err.message, "err"); }
  }

  async function saveRuleAutoPrefs() {
    try {
      const d = await api("/api/rules/subscriptions", {
        method: "PUT",
        body: {
          auto_update_rules: !!$("rs-auto-update")?.checked,
          rule_update_interval_hours: Number($("rs-auto-interval")?.value || 24),
        },
      });
      applyRuleSubMeta(d);
      toast(d.auto_update_rules ? `已开启定时自动更新（每 ${d.rule_update_interval_hours} 小时）` : "已关闭规则定时自动更新");
    } catch (err) { toast(err.message, "err"); }
  }
  if ($("rs-auto-update")) $("rs-auto-update").onchange = saveRuleAutoPrefs;
  if ($("rs-auto-interval")) $("rs-auto-interval").onchange = saveRuleAutoPrefs;

  async function updateRuleSubs(tag = "", category = "") {
    if (ruleSubsBusy) return;
    ruleSubsBusy = true;
    const btn = category === "geoip" ? $("btn-rs-update-geoip") : $("btn-rs-update-all");
    const mBtn = $("btn-rt-m-update");
    const oldText = btn ? btn.textContent : "";
    const oldMText = mBtn ? mBtn.textContent : "";
    if ($("btn-rs-update-all")) $("btn-rs-update-all").disabled = true;
    if ($("btn-rs-update-geoip")) $("btn-rs-update-geoip").disabled = true;
    if (mBtn) {
      mBtn.disabled = true;
      if (!category && !tag) mBtn.textContent = "更新中...";
    }
    if (btn) {
      btn.textContent = tag ? `正在更新 ${tag}...` : (category === "geoip" ? "正在更新 GeoIP..." : "正在从 GitHub 拉取全量规则...");
    }
    renderRuleSubs();
    try {
      const payload = {};
      if (tag) payload.tag = tag;
      else if (category) payload.category = category;
      const d = await api("/api/rules/subscriptions/update", { method: "POST", body: payload });
      applyRuleSubMeta(d);
      const failMsg = (d.failed || []).length ? `，失败 ${d.failed.length} 项` : "";
      const label = category === "geoip" ? "个 GeoIP 库" : "个规则集";
      toast(`已更新 ${d.updated} ${label}${failMsg}`, (d.failed || []).length && !d.updated ? "err" : "ok");
      loadConfig();
    } catch (err) {
      toast(err.message, "err");
    } finally {
      ruleSubsBusy = false;
      if ($("btn-rs-update-all")) $("btn-rs-update-all").disabled = false;
      if ($("btn-rs-update-geoip")) $("btn-rs-update-geoip").disabled = false;
      if (mBtn) {
        mBtn.disabled = false;
        mBtn.textContent = oldMText;
      }
      if (btn) btn.textContent = oldText;
      renderRuleSubs();
    }
  }
  $("btn-rs-update-all").onclick = () => updateRuleSubs("", "");
  if ($("btn-rs-update-geoip")) $("btn-rs-update-geoip").onclick = () => updateRuleSubs("", "geoip");
  $("btn-rs-reset").onclick = () => {
    if (confirm("恢复为默认全量分流规则库（含 AI / 流媒体 / GeoIP / 常用服务 / 大陆直连）？")) saveRuleSubs(true);
  };
  if ($("btn-rs-add-gh")) {
    $("btn-rs-add-gh").onclick = () => {
      refreshPolicyDropdowns();
      $("clash-modal").classList.remove("hidden");
      $("clash-url").focus();
    };
  }
  const openRoutingSettings = () => {
    switchTab("settings");
    switchSettingsSubtab("routing-opts");
  };
  if ($("btn-rt-open-settings")) $("btn-rt-open-settings").onclick = openRoutingSettings;
  if ($("btn-rt-open-settings-desk")) $("btn-rt-open-settings-desk").onclick = openRoutingSettings;
  if ($("btn-rt-m-import")) {
    $("btn-rt-m-import").onclick = () => $("btn-open-clash-import")?.click();
  }
  if ($("btn-rt-m-update")) {
    $("btn-rt-m-update").onclick = () => updateRuleSubs("", "");
  }

  // Save Routing
  $("btn-save-routing").onclick = async () => {
    if (!kotCfg) await loadConfig();
    const splitCSV = (id) => $(id).value.split(",").map((s) => s.trim()).filter(Boolean);
    const next = Object.assign({}, kotCfg, {
      dns: Object.assign({}, kotCfg.dns || {}, { enabled: true, listen: $("dns-listen").value.trim(), fake_ip: $("dns-fakeip").checked }),
      routing: Object.assign({}, kotCfg.routing || {}, {
        mode: $("rt-mode").value,
        balancer: $("rt-balancer").value,
        sniff: $("rt-sniff").checked,
        builtin_rules: $("rt-builtin").checked,
        direct_domains: splitCSV("rt-direct-domains"),
        proxy_domains: splitCSV("rt-proxy-domains"),
        block_domains: splitCSV("rt-block-domains"),
        rules: $("rt-rules").value.split("\n").map((s) => s.trim()).filter(Boolean),
      }),
    });
    try {
      await api("/api/config", { method: "PUT", body: { config: next, restart: true } });
      toast("分流配置已保存并热重载"); loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  };

  // Clash Rules Importer (supports GitHub URL, jsDelivr fallback, local file, pasted YAML)
  const closeClash = () => $("clash-modal").classList.add("hidden");
  $("btn-open-clash-import").onclick = () => {
    refreshPolicyDropdowns();
    $("clash-modal").classList.remove("hidden");
  };
  $("clash-close").onclick = closeClash;
  $("clash-cancel").onclick = closeClash;
  $("clash-preset-bar").querySelectorAll("[data-gh-url]").forEach((btn) => btn.onclick = () => {
    $("clash-url").value = btn.dataset.ghUrl;
    $("clash-tag").value = btn.dataset.ghTag || "";
    $("clash-default-action").value = btn.dataset.ghAct || "PROXY";
    $("clash-target").value = "ruleset";
    $("clash-save-sub").checked = true;
    toast(`已填入 ${btn.dataset.ghTag} (${btn.dataset.ghAct})`);
  });
  $("clash-file").onchange = async (e) => {
    const f = e.target.files?.[0];
    if (!f) return;
    try { $("clash-text").value = await f.text(); toast(`已读取 ${f.name}`); }
    catch { toast("读取文件失败", "err"); }
  };
  $("clash-form").onsubmit = async (e) => {
    e.preventDefault();
    const url = $("clash-url").value.trim();
    const text = $("clash-text").value;
    if (!url && !text.trim()) return toast("请输入 GitHub 规则 URL、选择文件或粘贴规则文本", "err");
    const submitBtn = $("clash-submit-btn");
    const oldText = submitBtn.textContent;
    submitBtn.disabled = true;
    submitBtn.textContent = url && !text.trim() ? "正在从远程拉取..." : "正在解析...";
    try {
      const r = await api("/api/rules/import-clash", {
        method: "POST",
        body: {
          url,
          text,
          mode: $("clash-mode").value,
          target: $("clash-target").value,
          tag: $("clash-tag").value.trim(),
          default_action: $("clash-default-action").value,
          save_subscription: $("clash-save-sub").checked,
        },
      });
      closeClash();
      $("clash-url").value = "";
      $("clash-tag").value = "";
      $("clash-text").value = "";
      $("clash-file").value = "";
      const kindLabel = r.mode === "ruleset"
        ? `规则集 ${(r.tags || [r.tag]).filter(Boolean).join(", ")}`
        : "规则列表";
      toast(`已导入 ${r.added} 条到${kindLabel}${r.skipped ? `（跳过 ${r.skipped} 条）` : ""}`);
      loadConfig(); refreshStatus();
    } catch (err) { toast(err.message, "err"); }
    finally { submitBtn.disabled = false; submitBtn.textContent = oldText; }
  };
  $("btn-preset-cn").onclick = () => {
    $("rt-mode").value = "rule";
    $("rt-builtin").checked = true;
    $("rt-direct-domains").value = "cn, localhost";
    toast("已填充绕过大陆预设（点击「保存并热重载」生效）");
  };
  $("btn-clear-rules").onclick = async () => {
    if (!confirm("确定清空所有自定义规则？")) return;
    kotCfg.routing.rules = [];
    $("rt-rules").value = "";
    renderRulesTable();
    try {
      await api("/api/config", { method: "PUT", body: { config: kotCfg, restart: state?.core?.state === "running" } });
      toast("已清空自定义规则"); refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  };

  // Cloudflare Wildcard Manager
  function renderCFDomains() {
    const tb = $("cf-domains-body");
    if (!cfDomains.length) {
      tb.innerHTML = `<tr><td colspan="4" class="empty-cell">暂无列表项（可仅填上方主泛域名）</td></tr>`;
      return;
    }
    tb.innerHTML = cfDomains.map((d, i) => `<tr>
      <td class="mono"><strong>${esc(d.domain)}</strong></td>
      <td class="muted mono">${d.auth_token ? "独立密钥" : "继承全局"}</td>
      <td class="muted mono">${d.preferred_ips?.length ? esc(d.preferred_ips.join(", ")) : "继承全局"}</td>
      <td style="text-align:right"><button type="button" class="btn btn-ghost btn-sm" data-del-cfd="${i}">删除</button></td>
    </tr>`).join("");
    tb.querySelectorAll("[data-del-cfd]").forEach((b) => b.onclick = () => { cfDomains.splice(Number(b.dataset.delCfd), 1); renderCFDomains(); });
  }
  $("btn-gen-cf-token").onclick = async () => {
    try { const g = await api("/api/tools/generate"); $("cf-auth-token").value = g.psk; $("cf-auth-token").type = "text"; }
    catch (e) { toast(e.message, "err"); }
  };
  const closeCFURI = () => $("cf-uri-modal").classList.add("hidden");
  $("btn-cf-import-uri").onclick = () => { $("cf-uri-modal").classList.remove("hidden"); $("cf-uri-text").focus(); };
  $("cf-uri-close").onclick = closeCFURI;
  $("cf-uri-cancel").onclick = closeCFURI;
  $("cf-uri-form").onsubmit = async (e) => {
    e.preventDefault();
    const prefs = $("cf-uri-prefs").value.split(/[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    try {
      const r = await api("/api/cf/import", {
        method: "POST",
        body: { text: $("cf-uri-text").value, replace: $("cf-uri-replace").checked, preferred_ips: prefs },
      });
      closeCFURI();
      $("cf-uri-text").value = "";
      $("cf-uri-prefs").value = "";
      toast(`已导入 ${r.added} 条 kot-cf:// 配置（当前共 ${r.domains} 个泛域名）`);
      loadConfig(); refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  };
  $("btn-cf-export-uri").onclick = async () => {
    try {
      const r = await api("/api/cf/export");
      try { await navigator.clipboard.writeText(r.text); toast(`已复制 ${r.uris.length} 条 kot-cf:// 链接`); }
      catch { prompt("复制以下 kot-cf:// 链接：", r.text); }
    } catch (err) { toast(err.message, "err"); }
  };
  $("btn-cf-add-domain").onclick = () => {
    const dom = $("cf-add-domain").value.trim().replace(/^\*\./, "").replace(/\.$/, "");
    if (!dom) return toast("请输入泛域名", "err");
    const entry = { domain: dom };
    const tok = $("cf-add-token").value.trim();
    if (tok) entry.auth_token = tok;
    const prefs = $("cf-add-prefs").value.split(/[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    if (prefs.length) entry.preferred_ips = prefs;
    cfDomains.push(entry);
    $("cf-add-domain").value = ""; $("cf-add-token").value = ""; $("cf-add-prefs").value = "";
    renderCFDomains();
  };
  $("btn-cf-bulk-toggle").onclick = () => $("cf-bulk-box").classList.toggle("hidden");
  $("btn-cf-bulk-apply").onclick = () => {
    const lines = $("cf-bulk-text").value.split("\n").map((s) => s.trim()).filter(Boolean);
    let added = 0;
    for (const line of lines) {
      const [rawDom, rawTok] = line.split(",").map((s) => (s || "").trim());
      const dom = rawDom.replace(/^\*\./, "").replace(/\.$/, "");
      if (!dom || cfDomains.some((x) => x.domain.toLowerCase() === dom.toLowerCase())) continue;
      const item = { domain: dom };
      if (rawTok) item.auth_token = rawTok;
      cfDomains.push(item); added++;
    }
    $("cf-bulk-text").value = ""; $("cf-bulk-box").classList.add("hidden");
    renderCFDomains(); toast(`已导入 ${added} 个泛域名`);
  };
  $("btn-cf-probe").onclick = async () => {
    const targets = $("cf-preferred-ips").value.split(/[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    if (!targets.length) return toast("请先填写优选 CF 域名或 IP", "err");
    $("cf-probe-summary").textContent = "并发 TCP+TLS 测速中...";
    $("cf-probe-results").innerHTML = "";
    try {
      const sniDom = $("cf-domain").value.trim() || cfDomains[0]?.domain || "";
      const d = await api("/api/tools/cf-probe", { method: "POST", body: { targets, sni: sniDom ? `probe.${sniDom.replace(/^\*\./, "")}` : "" } });
      const res = d.results || [];
      $("cf-probe-summary").textContent = `完成：${res.filter((r) => r.ok).length}/${res.length} 可达`;
      const fmtProbeErr = (err) => {
        const s = String(err || "").toLowerCase();
        if (s.includes("no such host") || s.includes("lookup ")) return "DNS失败";
        if (s.includes("eof") || s.includes("tls") || s.includes("certificate") || s.includes("handshake")) return "TLS失败";
        if (s.includes("refused")) return "拒绝";
        if (s.includes("timeout") || s.includes("deadline")) return "超时";
        return "失败";
      };
      $("cf-probe-results").innerHTML = res.map((r) => `<span class="pill ${latencyClass(r.latency_ms, r.ok)} mono" title="${esc(r.error || "OK")}">${esc(r.target)} ${r.ok ? r.latency_ms + "ms" : fmtProbeErr(r.error)}</span>`).join("");
    } catch (e) { $("cf-probe-summary").textContent = ""; toast(e.message, "err"); }
  };
  async function saveCFConfig(restart) {
    if (!kotCfg) await loadConfig();
    const prefs = $("cf-preferred-ips").value.split(/[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    const next = Object.assign({}, kotCfg, {
      xhttp: Object.assign({}, kotCfg.xhttp || {}, {
        path: $("cf-xhttp-path").value.trim(),
        plain_http: $("cf-plain-http").checked,
        insecure_skip_verify: $("cf-insecure-tls").checked,
        cf_dynamic: {
          enabled: $("cf-enabled").checked,
          auto_select_ip: $("cf-auto-select").checked,
          domain: $("cf-domain").value.trim(),
          auth_token: $("cf-auth-token").value.trim(),
          auth_header: $("cf-auth-header").value.trim(),
          host_format: $("cf-host-format").value,
          origin_port: 0,
          preferred_ips: prefs,
          domains: cfDomains,
        },
      }),
    });
    try {
      const r = await api("/api/config", { method: "PUT", body: { config: next, restart } });
      toast(r.restart_error ? `已保存，热重载失败: ${r.restart_error}` : (restart ? "CF 配置已保存并热重载" : "CF 配置已保存"), r.restart_error ? "err" : "ok");
      loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  $("btn-save-cf-only").onclick = () => saveCFConfig(false);
  $("btn-save-cf-restart").onclick = () => saveCFConfig(true);

  // Node Modal
  async function openNodeModal(idx) {
    if (!kotCfg) await loadConfig();
    $("node-idx").value = String(idx);
    $("node-modal-title").textContent = idx >= 0 ? "编辑节点" : "新增节点";
    const ep = idx >= 0 ? kotCfg?.endpoints?.[idx] : null;
    $("node-name").value = ep?.name || "";
    $("node-group").value = ep ? (state?.settings?.node_groups?.[ep.name] || "") : "";
    $("node-addr").value = ep?.server_addr || "";
    $("node-ports").value = (ep?.server_ports || []).join(", ");
    $("node-psk").value = ep?.psk || "";
    $("node-tx").value = ep?.transport || "";
    $("node-http").value = ep?.http?.listen || "";
    $("node-socks5").value = ep?.socks5?.listen || "";
    $("node-vless").value = ep?.vless?.listen || "";
    $("node-uuid").value = ep?.vless?.uuid || "";
    $("node-bw").value = ep?.kcp?.bandwidth_mbps || "";
    $("node-max-bw").value = ep?.kcp?.max_bandwidth_mbps || "";
    $("node-stripe").value = ep?.stripe_conns !== undefined && ep?.stripe_conns !== null ? String(ep.stripe_conns) : "";
    $("node-sni").value = ep?.tls?.sni || "";
    $("node-xhttp-path").value = ep?.xhttp?.path || "";
    const ncf = ep?.xhttp?.cf_dynamic;
    $("node-cf-mode").value = ncf?.enabled === true ? "on" : (ncf?.enabled === false ? "off" : "inherit");
    $("node-cf-domain").value = ncf?.domain || "";
    $("node-cf-token").value = ncf?.auth_token || "";
    $("node-cf-prefs").value = (ncf?.preferred_ips || []).join(", ");
    $("node-modal").classList.remove("hidden");
  }
  const closeNode = () => $("node-modal").classList.add("hidden");
  $("btn-add-node").onclick = () => openNodeModal(-1);
  $("node-close").onclick = closeNode;
  $("node-cancel").onclick = closeNode;
  $("node-form").onsubmit = async (e) => {
    e.preventDefault();
    const idx = Number($("node-idx").value);
    const base = idx >= 0 && kotCfg?.endpoints?.[idx] ? JSON.parse(JSON.stringify(kotCfg.endpoints[idx])) : {};
    const ep = Object.assign(base, {
      name: $("node-name").value.trim(),
      server_addr: $("node-addr").value.trim(),
      psk: $("node-psk").value.trim(),
      transport: $("node-tx").value,
    });
    const ports = $("node-ports").value.split(",").map((s) => s.trim()).filter(Boolean);
    if (ports.length) ep.server_ports = ports; else delete ep.server_ports;
    const sv = $("node-stripe").value.trim();
    if (sv) ep.stripe_conns = parseStripe(sv); else delete ep.stripe_conns;
    const sni = $("node-sni").value.trim();
    if (sni) ep.tls = Object.assign({}, ep.tls || { enabled: true }, { sni });
    const kcp = Object.assign({}, ep.kcp || {});
    if (intOrZero($("node-bw").value)) kcp.bandwidth_mbps = intOrZero($("node-bw").value); else delete kcp.bandwidth_mbps;
    if (intOrZero($("node-max-bw").value)) kcp.max_bandwidth_mbps = intOrZero($("node-max-bw").value); else delete kcp.max_bandwidth_mbps;
    if (Object.keys(kcp).length) ep.kcp = kcp; else delete ep.kcp;
    if ($("node-http").value.trim()) ep.http = { listen: $("node-http").value.trim() }; else delete ep.http;
    if ($("node-socks5").value.trim()) ep.socks5 = { listen: $("node-socks5").value.trim() }; else delete ep.socks5;
    if ($("node-vless").value.trim()) ep.vless = { listen: $("node-vless").value.trim(), uuid: $("node-uuid").value.trim() }; else delete ep.vless;
    const xPath = $("node-xhttp-path").value.trim();
    const cfMode = $("node-cf-mode").value;
    const cfDom = $("node-cf-domain").value.trim();
    const cfTok = $("node-cf-token").value.trim();
    const cfPrefs = $("node-cf-prefs").value.split(/[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    if (xPath || cfMode !== "inherit" || cfDom || cfTok || cfPrefs.length) {
      const xo = Object.assign({}, base.xhttp || {});
      if (xPath) xo.path = xPath; else delete xo.path;
      const co = Object.assign({}, xo.cf_dynamic || {});
      if (cfMode === "on") co.enabled = true; else if (cfMode === "off") co.enabled = false; else delete co.enabled;
      if (cfDom) co.domain = cfDom; else delete co.domain;
      if (cfTok) co.auth_token = cfTok; else delete co.auth_token;
      delete co.origin_port;
      if (cfPrefs.length) co.preferred_ips = cfPrefs; else delete co.preferred_ips;
      if (Object.keys(co).length) xo.cf_dynamic = co; else delete xo.cf_dynamic;
      ep.xhttp = xo;
    } else delete ep.xhttp;
    try {
      await api(idx >= 0 ? `/api/endpoints/${idx}` : "/api/endpoints", { method: idx >= 0 ? "PUT" : "POST", body: { endpoint: ep, group: $("node-group").value.trim() } });
      closeNode(); toast("节点已保存"); loadConfig(); refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  };
  async function delNode(idx) {
    if (!confirm("确定删除该节点吗？")) return;
    try { await api(`/api/endpoints/${idx}`, { method: "DELETE" }); toast("已删除"); loadConfig(); refreshStatus(); }
    catch (e) { toast(e.message, "err"); }
  }

  // Import kot:// / kot-cf:// modal
  const closeURI = () => $("uri-modal").classList.add("hidden");
  $("btn-import-uri").onclick = () => $("uri-modal").classList.remove("hidden");
  $("uri-close").onclick = closeURI;
  $("uri-cancel").onclick = closeURI;
  $("uri-form").onsubmit = async (e) => {
    e.preventDefault();
    try {
      const r = await api("/api/uri/import", { method: "POST", body: { uris: $("uri-text").value } });
      closeURI(); $("uri-text").value = "";
      const parts = [];
      if (r.added) parts.push(`${r.added} 个节点`);
      if (r.cf_added) parts.push(`${r.cf_added} 条 kot-cf:// 配置`);
      toast(`已导入 ${parts.join(" + ") || "完成"}`); loadConfig(); refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  };

  // App & KCP settings
  $("btn-save-app-settings").onclick = async () => {
    if (!kotCfg) await loadConfig();
    const ds = Object.assign({}, state?.settings || {}, {
      kot_binary_path: $("set-kot-bin").value.trim(),
      delay_test_url: $("set-delay-url").value.trim(),
      auto_start_core: $("set-autostart-core").checked,
      single_active_mode: $("set-single-active").checked,
      allow_lan: $("set-allow-lan").value === "true",
      android_proxy_mode: $("and-mode").value,
      android_use_root: $("and-root").checked,
      android_bypass_lan: $("and-bypass-lan").checked,
      android_vpn_mtu: intOrZero($("and-mtu").value) || 1500,
      android_per_app_mode: $("and-per-app-mode").value,
      android_per_app_pkgs: $("and-per-app-pkgs").value.split("\n").map((s) => s.trim()).filter(Boolean),
      auto_check_update: $("set-auto-check-update").checked,
      auto_update: $("set-auto-update").checked,
      include_prerelease: $("set-include-prerelease").checked,
      update_mirror_url: $("set-update-mirror").value.trim(),
    });
    const host = ds.allow_lan ? "0.0.0.0" : "127.0.0.1";
    const port = intOrZero($("set-mixed-port").value) || 7890;
    const nextCfg = Object.assign({}, kotCfg, {
      mixed: Object.assign({}, kotCfg.mixed || {}, { listen: `${host}:${port}` }),
      tun: Object.assign({}, kotCfg.tun || {}, { enabled: $("set-tun-enabled").checked }),
    });
    const needRestart = state?.core?.state === "running" && (
      !!kotCfg.tun?.enabled !== !!nextCfg.tun?.enabled ||
      (kotCfg.mixed?.listen || "") !== (nextCfg.mixed?.listen || "")
    );
    try {
      await api("/api/settings", { method: "PUT", body: ds });
      const res = await api("/api/config", { method: "PUT", body: { config: nextCfg, restart: needRestart } });
      if (res?.restart_error) {
        toast(`设置已保存，但重启内核失败：${res.restart_error}`, "err");
      } else {
        toast(needRestart ? "常规设置已保存并重启生效" : "常规设置已保存");
      }
      loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  };
  $("btn-gen-psk").onclick = async () => {
    try { const g = await api("/api/tools/generate"); $("kot-psk").value = g.psk; $("kot-psk").type = "text"; }
    catch (e) { toast(e.message, "err"); }
  };
  async function saveKotConfig(restart) {
    if (!kotCfg) await loadConfig();
    const next = Object.assign({}, kotCfg, {
      psk: $("kot-psk").value.trim(),
      transport: $("kot-transport").value,
      cipher: $("kot-cipher").value,
      interface: $("kot-interface").value.trim(),
      stripe_conns: parseStripe($("kot-stripe").value),
      datagram: Object.assign({}, kotCfg.datagram || {}, { enabled: $("kot-datagram").checked }),
      tls: Object.assign({}, kotCfg.tls || {}, { enabled: $("kot-tls-enabled").checked, sni: $("kot-sni").value.trim() || "www.microsoft.com", fingerprint: $("kot-fp").value }),
      kcp: Object.assign({}, kotCfg.kcp || {}, {
        mtu: intOrZero($("kot-mtu").value) || 1350,
        bandwidth_mbps: intOrZero($("kot-bw").value),
        max_bandwidth_mbps: intOrZero($("kot-max-bw").value),
        max_down_bandwidth_mbps: intOrZero($("kot-max-down").value),
        max_up_bandwidth_mbps: intOrZero($("kot-max-up").value),
        auto_tune: $("kot-auto-tune").checked,
        auto_fec: $("kot-auto-fec").checked,
      }),
    });
    try {
      const r = await api("/api/config", { method: "PUT", body: { config: next, restart } });
      toast(r.restart_error ? `已保存，重启失败: ${r.restart_error}` : (restart ? "已保存并重启" : "已保存"), r.restart_error ? "err" : "ok");
      loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  $("btn-save-kot-only").onclick = () => saveKotConfig(false);
  $("btn-save-kot-restart").onclick = () => saveKotConfig(true);

  $("btn-copy-raw").onclick = async () => {
    try { await navigator.clipboard.writeText($("raw-yaml-editor").value); toast("已复制 YAML"); }
    catch { toast("复制失败", "err"); }
  };
  $("btn-reload-raw").onclick = () => loadConfig().then(() => toast("已重新加载"));
  async function saveRaw(restart) {
    try {
      const r = await api("/api/config", { method: "PUT", body: { raw: $("raw-yaml-editor").value, restart } });
      toast(r.restart_error ? `YAML 已保存，重启失败: ${r.restart_error}` : (restart ? "YAML 已保存并重启" : "YAML 已保存"), r.restart_error ? "err" : "ok");
      loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  $("btn-save-raw").onclick = () => saveRaw(false);
  $("btn-save-raw-restart").onclick = () => saveRaw(true);

  // Logs
  function logLineHTML(e) {
    return `<div class="log-line ${esc(e.level)}"><span class="log-time">${esc(e.time ? new Date(e.time).toLocaleTimeString() : "")}</span><span class="log-src">${esc(e.source)}</span>${esc(e.message)}</div>`;
  }
  function renderLogs() {
    const src = $("log-src").value, lvl = $("log-lvl").value, kw = $("log-kw").value.trim().toLowerCase();
    const items = logEntries.filter((e) => (src === "all" || e.source === src) && (lvl === "all" || e.level === lvl) && (!kw || e.message.toLowerCase().includes(kw)));
    const el = $("log-viewer");
    el.innerHTML = items.slice(-300).map(logLineHTML).join("") || `<div class="muted">暂无日志</div>`;
    if (!logPaused) el.scrollTop = el.scrollHeight;
  }
  function flushPendingLogs() {
    logFlushTimer = null;
    if (!logPending.length) return;
    const batch = logPending;
    logPending = [];
    if (!$("tab-logs").classList.contains("active")) return;
    const src = $("log-src").value, lvl = $("log-lvl").value, kw = $("log-kw").value.trim().toLowerCase();
    const matched = batch.filter((e) => (src === "all" || e.source === src) && (lvl === "all" || e.level === lvl) && (!kw || e.message.toLowerCase().includes(kw)));
    if (!matched.length) return;
    const el = $("log-viewer");
    el.insertAdjacentHTML("beforeend", matched.map(logLineHTML).join(""));
    while (el.childElementCount > 320) el.removeChild(el.firstElementChild);
    if (!logPaused) el.scrollTop = el.scrollHeight;
  }
  async function initLogs() {
    try { logEntries = (await api("/api/logs?limit=200")).entries || []; renderLogs(); } catch {}
    if (logSource) logSource.close();
    const url = apiToken ? `${apiBase}/api/logs/stream?token=${encodeURIComponent(apiToken)}` : `${apiBase}/api/logs/stream`;
    logSource = new EventSource(url);
    logSource.onmessage = (ev) => {
      try {
        const entry = JSON.parse(ev.data);
        logEntries.push(entry);
        if (logEntries.length > 1200) logEntries = logEntries.slice(-1200);
        logPending.push(entry);
        if (!logFlushTimer) logFlushTimer = setTimeout(flushPendingLogs, 180);
      } catch {}
    };
  }
  $("log-src").onchange = renderLogs;
  $("log-lvl").onchange = renderLogs;
  $("log-kw").oninput = renderLogs;
  $("btn-log-pause").onclick = () => {
    logPaused = !logPaused;
    $("btn-log-pause").textContent = logPaused ? "恢复滚动" : "暂停滚动";
  };
  $("btn-log-copy").onclick = async () => {
    try {
      await navigator.clipboard.writeText(logEntries.map((e) => `[${e.source}] ${e.message}`).join("\n"));
      toast("日志已复制");
    } catch { toast("复制失败", "err"); }
  };
  $("btn-clear-logs").onclick = async () => { await api("/api/logs/clear", { method: "POST" }); logEntries = []; renderLogs(); };

  // Auto-Updater UI & Flow
  function openExternal(url) {
    if (!url) return;
    if (window.KotAndroid?.openUrl) {
      try { window.KotAndroid.openUrl(url); return; } catch {}
    }
    tauriInvoke("open_external_url", { url }).catch(() => window.open(url, "_blank"));
  }

  function cancelAutoApply(ver) {
    if (autoApplyTimer) { clearInterval(autoApplyTimer); autoApplyTimer = null; }
    autoApplySeconds = 0;
    if (ver) autoApplyDismissedVer = ver;
    lastBannersSig = "";
    renderStatus();
    toast("已取消本次自动更新，可随时在「设置」中安装");
  }

  function scheduleAutoApply(upd) {
    if (!upd || upd.state !== "ready" || !upd.downloaded_version) return;
    const ver = upd.downloaded_version;
    if (autoApplyDismissedVer === ver) return;
    if (platformName === "android") {
      if (androidPromptedVer === ver) return;
      androidPromptedVer = ver;
      applyUpdate("client");
      return;
    }
    if (autoApplyTimer) return;
    autoApplyTarget = upd.active_target || "client";
    autoApplySeconds = 5;
    autoApplyTimer = setInterval(() => {
      autoApplySeconds -= 1;
      lastBannersSig = "";
      if (autoApplySeconds <= 0) {
        clearInterval(autoApplyTimer);
        autoApplyTimer = null;
        applyUpdate(autoApplyTarget);
      } else {
        renderStatus();
      }
    }, 1000);
  }

  function renderUpdatePanel() {
    const upd = updateState || state?.update;
    const curCli = upd?.client?.current_version || state?.client_version || "v0.4.0";
    const curCore = upd?.core?.current_version || state?.core?.version_tag || "v3.0.0";
    const pill = $("upd-state-pill");
    if (pill) {
      const labelMap = {
        idle: "已是最新",
        checking: "检查中...",
        available: "有新版本",
        downloading: "下载中",
        verifying: "校验中",
        ready: "待安装",
        applying: "安装中",
        applied: "已更新",
        error: "检查失败",
      };
      const clsMap = {
        idle: "ok",
        available: "warn",
        downloading: "warn",
        verifying: "warn",
        ready: "ok",
        applying: "warn",
        applied: "ok",
        error: "err",
      };
      pill.textContent = labelMap[upd?.state] || "未检查";
      pill.className = `pill ${clsMap[upd?.state] || ""}`;
    }

    const cli = upd?.client;
    if ($("upd-client-ver")) {
      const latestTxt = cli?.latest_version ? `最新 ${cli.latest_version}${cli.prerelease ? " (预览)" : ""}` : "最新 -";
      $("upd-client-ver").textContent = `当前 ${curCli} · ${latestTxt}`;
    }
    const btnCli = $("btn-update-client");
    if (btnCli) {
      const showCli = !!(cli && cli.update_available && cli.can_auto_apply);
      btnCli.classList.toggle("hidden", !showCli);
      const isReadyCli = upd?.state === "ready" && upd?.active_target === "client";
      btnCli.textContent = isReadyCli ? "立即安装" : "立即更新";
      btnCli.disabled = upd?.state === "downloading" || upd?.state === "verifying" || upd?.state === "applying";
    }
    const btnCliRel = $("btn-open-client-release");
    if (btnCliRel) {
      btnCliRel.classList.toggle("hidden", !cli?.release_url);
      btnCliRel.onclick = () => openExternal(cli?.release_url);
    }

    const cor = upd?.core;
    if ($("upd-core-ver")) {
      const latestTxt = cor?.latest_version ? `最新 ${cor.latest_version}${cor.prerelease ? " (预览)" : ""}` : "最新 -";
      $("upd-core-ver").textContent = `当前 ${curCore} · ${latestTxt}`;
    }
    const btnCore = $("btn-update-core");
    if (btnCore) {
      const showCore = !!(cor && cor.update_available && upd?.can_self_update_core && cor.can_auto_apply);
      btnCore.classList.toggle("hidden", !showCore);
      btnCore.disabled = upd?.state === "downloading" || upd?.state === "verifying" || upd?.state === "applying";
    }
    const btnCoreRel = $("btn-open-core-release");
    if (btnCoreRel) {
      btnCoreRel.classList.toggle("hidden", !cor?.release_url);
      btnCoreRel.onclick = () => openExternal(cor?.release_url);
    }

    const progWrap = $("upd-progress-wrap");
    if (progWrap) {
      const showProg = upd && (upd.state === "downloading" || upd.state === "verifying" || upd.state === "ready" || upd.state === "applying" || upd.state === "error");
      progWrap.classList.toggle("hidden", !showProg);
      if (showProg) {
        const sizeInfo = upd.total_bytes > 0 ? ` (${fmtBytes(upd.downloaded_bytes || 0)} / ${fmtBytes(upd.total_bytes)})` : "";
        $("upd-progress-msg").textContent = (upd.error || upd.message || "") + (upd.state === "downloading" ? sizeInfo : "");
        $("upd-progress-pct").textContent = `${upd.progress || 0}%`;
        $("upd-progress-bar").style.width = `${Math.max(0, Math.min(100, upd.progress || 0))}%`;
      }
    }

    const notesWrap = $("upd-notes-wrap");
    const notesTxt = (cli?.update_available && cli.release_notes) || (cor?.update_available && cor.release_notes) || "";
    if (notesWrap) {
      notesWrap.classList.toggle("hidden", !notesTxt);
      if (notesTxt) $("upd-notes-text").textContent = notesTxt;
    }

    if ($("upd-last-checked")) {
      $("upd-last-checked").textContent = upd?.last_checked ? `上次检查：${upd.last_checked}` : "上次检查：尚未检查";
    }
  }

  async function checkUpdate(manual = true) {
    const btn = $("btn-check-update");
    if (btn) { btn.disabled = true; btn.textContent = "检查中..."; }
    try {
      const incPre = $("set-include-prerelease")?.checked;
      const r = await api("/api/update/check", { method: "POST", body: { include_prerelease: incPre } });
      updateState = r.status;
      if (state) state.update = r.status;
      renderUpdatePanel();
      renderStatus();
      if (manual) {
        if (r.status?.client?.update_available) toast(`发现新版本 ${r.status.client.latest_version}`);
        else if (r.status?.core?.update_available && r.status?.can_self_update_core) toast(`发现 kot 内核新版 ${r.status.core.latest_version}`);
        else toast("当前已是最新版本");
      }
    } catch (e) {
      if (manual) toast(e.message, "err");
    } finally {
      if (btn) { btn.disabled = false; btn.textContent = "立即检查更新"; }
    }
  }

  async function startUpdate(target = "client") {
    if (updateState?.state === "ready" && updateState?.active_target === target) {
      return applyUpdate(target);
    }
    try {
      toast(`开始下载 ${target === "core" ? "kot 内核" : "新版客户端"}...`);
      const r = await api("/api/update/download", { method: "POST", body: { target, async: true } });
      updateState = r.status;
      renderUpdatePanel();
      if (updatePollTimer) clearInterval(updatePollTimer);
      updatePollTimer = setInterval(async () => {
        try {
          const st = await api("/api/update/status");
          updateState = st;
          if (state) state.update = st;
          renderUpdatePanel();
          renderStatus();
          if (st.state === "ready") {
            clearInterval(updatePollTimer);
            updatePollTimer = null;
            await applyUpdate(target);
          } else if (st.state === "error" || st.state === "idle") {
            clearInterval(updatePollTimer);
            updatePollTimer = null;
            if (st.error) toast(st.error, "err");
          }
        } catch {}
      }, 500);
    } catch (e) {
      toast(e.message, "err");
    }
  }

  async function applyUpdate(target = "client") {
    if (autoApplyTimer) { clearInterval(autoApplyTimer); autoApplyTimer = null; }
    try {
      const res = await api("/api/update/apply", { method: "POST", body: { target } });
      if (res.action === "android_install_apk") {
        if (window.KotAndroid?.installApk) {
          const r = window.KotAndroid.installApk(res.apk_path);
          if (r === "need_permission") {
            toast("请授予「安装未知应用」权限，授权后将自动继续安装");
          } else if (r && r.startsWith("error:")) {
            toast(r.slice(6), "err");
          } else {
            toast("已调起系统安装器");
          }
        } else {
          toast("APK 已下载：" + res.apk_path);
        }
      } else if (res.action === "exit_and_relaunch") {
        toast("更新已准备就绪，即将退出并自动重启...");
        setTimeout(() => {
          tauriInvoke("exit_app").catch(() => {});
        }, 600);
      } else {
        toast(res.message || "更新已应用");
        await refreshStatus();
      }
    } catch (e) {
      toast(e.message, "err");
    }
  }

  async function ignoreUpdate(ver) {
    if (!ver) return;
    try {
      await api("/api/update/ignore", { method: "POST", body: { version: ver } });
      autoApplyDismissedVer = ver;
      if (autoApplyTimer) { clearInterval(autoApplyTimer); autoApplyTimer = null; }
      toast(`已忽略版本 ${ver}`);
      await refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }

  $("btn-check-update").onclick = () => checkUpdate(true);
  $("btn-update-client").onclick = () => startUpdate("client");
  $("btn-update-core").onclick = () => startUpdate("core");
  $("btn-save-update-prefs").onclick = async () => {
    const ds = Object.assign({}, state?.settings || {}, {
      auto_check_update: $("set-auto-check-update").checked,
      auto_update: $("set-auto-update").checked,
      include_prerelease: $("set-include-prerelease").checked,
      update_mirror_url: $("set-update-mirror").value.trim(),
    });
    try {
      await api("/api/settings", { method: "PUT", body: ds });
      toast("更新偏好已保存");
      refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  };
  window.__kotCheckUpdateFromTray = () => {
    switchTab("settings");
    document.querySelectorAll("#settings-subtabs .subtab").forEach((x) => x.classList.toggle("active", x.dataset.subtab === "general"));
    document.querySelectorAll(".subtab-panel").forEach((p) => p.classList.toggle("active", p.id === "subtab-general"));
    checkUpdate(true);
  };

  // Boot (adaptive polling + pause when app is backgrounded)
  (async () => {
    await initBridge();
    if (/iphone|ipad|ipod/i.test(navigator.userAgent)) {
      document.body.classList.add("platform-ios");
      isMobile = true;
    }
    if (document.body.classList.contains("platform-android")) isMobile = true;
    await refreshStatus();
    await loadConfig();
    initLogs();
    setInterval(() => { if (!document.hidden) refreshStatus(); }, isMobile ? 2500 : 1500);
    document.addEventListener("visibilitychange", () => { if (!document.hidden) refreshStatus(); });
  })();
})();
