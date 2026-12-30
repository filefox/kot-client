(() => {
  const $ = (id) => document.getElementById(id);
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const fmtBytes = (n) => {
    n = Number(n || 0);
    if (n < 1024) return `${n} B`;
    if (n < 1024 ** 2) return `${(n / 1024).toFixed(1)} KB`;
    if (n < 1024 ** 3) return `${(n / 1024 ** 2).toFixed(2)} MB`;
    return `${(n / 1024 ** 3).toFixed(2)} GB`;
  };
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
  let logEntries = [];
  let logSource = null;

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
    setTimeout(() => el.remove(), kind === "err" ? 4200 : 2400);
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
    if (platformName === "android") {
      document.body.classList.add("platform-android");
    }
  }

  // Theme
  if (localStorage.getItem("kot_theme") === "light") document.body.classList.add("light");
  $("btn-theme").onclick = () => {
    document.body.classList.toggle("light");
    localStorage.setItem("kot_theme", document.body.classList.contains("light") ? "light" : "dark");
  };

  // Tabs
  const titles = {
    dashboard: ["运行总览", "kot v3.0.0 多传输自主代理（Fake-TCP / UDP-H3 / XHTTP）"],
    nodes: ["节点管理", "支持 kot:// 链接导入导出、多端口范围与单节点参数覆写"],
    routing: ["分流与均衡", "直接配置 kot v3.0.0 内置规则、FakeIP DNS 与信道感知均衡器"],
    settings: ["全局设置", "传输模式、PQ TLS 1.3 指纹、StreamFEC 与平台选项"],
    logs: ["实时日志", "统一查看 kot 核心、kotctl 与 Android TUN 桥接日志"],
  };
  function switchTab(tab) {
    document.querySelectorAll(".nav-item").forEach((b) => b.classList.toggle("active", b.dataset.tab === tab));
    document.querySelectorAll(".tab-panel").forEach((p) => p.classList.toggle("active", p.id === `tab-${tab}`));
    const [t, sub] = titles[tab] || titles.dashboard;
    $("page-title").textContent = t;
    $("page-subtitle").textContent = sub;
    if (tab === "nodes" || tab === "routing" || tab === "settings") {
      loadConfig();
      if (tab === "settings") loadInterfaces();
    }
    if (tab === "logs") renderLogs();
  }
  document.querySelectorAll(".nav-item").forEach((b) => b.onclick = () => switchTab(b.dataset.tab));
  $("btn-goto-nodes").onclick = () => switchTab("nodes");
  $("btn-dash-add-node").onclick = () => { switchTab("nodes"); setTimeout(() => openNodeModal(-1), 60); };
  $("btn-dash-import-uri").onclick = () => $("uri-modal").classList.remove("hidden");

  document.querySelectorAll("[data-copy]").forEach((btn) => {
    btn.onclick = async () => {
      try {
        await navigator.clipboard.writeText($(btn.dataset.copy).textContent.trim());
        toast("已复制");
      } catch { toast("复制失败", "err"); }
    };
  });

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
    $("sidebar-version").textContent = core.version_tag ? `Core ${core.version_tag}` : (state.version || "v0.3.0").replace(/^kotctl\s*/, "");
    $("sidebar-status").className = `status-chip ${running ? "running" : ""}`;
    $("sidebar-status-text").textContent = running ? "运行中" : "已停止";
    $("btn-start-stop").textContent = running ? "停止" : "启动";
    $("btn-start-stop").className = running ? "btn btn-danger" : "btn btn-primary";

    const mp = $("btn-mobile-power");
    mp.className = `hero-power ${running ? "connected" : ""}`;
    $("mobile-power-label").textContent = running ? "已连接" : "点击连接";
    const activeTx = tel?.endpoints?.[0]?.transport || cs.transport || "auto";
    $("mobile-hero-meta").textContent = running ? `${activeTx} · ${tun_active ? "VPN TUN" : "代理模式"}` : "kot v3.0.0 · 待机";

    document.querySelectorAll("#mode-switch button").forEach((b) => b.classList.toggle("active", b.dataset.mode === cs.mode));
    document.querySelectorAll("#tx-switch button").forEach((b) => b.classList.toggle("active", b.dataset.tx === cs.transport));
    $("top-sysproxy").checked = !!cs.sysproxy;

    $("kpi-core-state").textContent = running ? "运行中" : (core.found ? (core.state === "error" ? "错误" : "已停止") : "缺失核心");
    $("kpi-core-meta").textContent = core.pid ? `${core.version_tag || ""} PID ${core.pid}${core.running_as_root ? " · Root" : ""}` : (core.error || core.binary_path || "未发现 kot 二进制");
    $("kpi-transport").textContent = activeTx;
    const firstEp = tel?.endpoints?.[0];
    $("kpi-transport-meta").textContent = firstEp ? `Tier-${firstEp.transport_tier || "?"} · 端口 ${firstEp.active_port || "-"} · MTU ${firstEp.adaptive_mtu || "-"}` : `策略: ${cs.transport || "auto"}`;
    $("kpi-streams").innerHTML = `${tel?.active_streams ?? 0} <span class="unit">流</span>`;
    $("kpi-traffic").textContent = `Tx ${fmtBytes(tel?.tx_bytes)} · Rx ${fmtBytes(tel?.rx_bytes)}`;

    const rt = tel?.routing;
    $("kpi-routing-count").textContent = String(cs.rule_count || 0);
    $("kpi-routing-meta").textContent = rt ? `直连 ${rt.direct_count} · 代理 ${rt.proxy_count} · 拦截 ${rt.block_count}` : `模式: ${cs.mode} · 均衡: ${cs.balancer}`;

    $("qp-mixed").textContent = cs.mixed_listen || "未启用";
    $("qp-dns").textContent = cs.dns_listen || "未启用";
    $("nav-node-count").textContent = String((endpoints || []).length);

    $("pill-platform").className = "pill ok";
    $("pill-platform").textContent = env.os;
    $("pill-core-ver").className = `pill ${core.found ? (core.update_recommended ? "warn" : "ok") : "err"}`;
    $("pill-core-ver").textContent = core.found ? (core.version_tag || "已就绪") : "缺核心";
    $("pill-priv").className = `pill ${env.is_admin || env.root_available ? "ok" : ""}`;
    $("pill-priv").textContent = env.is_admin ? "Root/Admin" : (env.root_available ? "Root 可用" : "免特权模式");
    $("pill-tun").className = `pill ${tun_active ? "ok" : ""}`;
    $("pill-tun").textContent = tun_active ? "TUN 活跃" : "TUN 待机";
    $("pill-cf").className = `pill ${cs.cf_enabled ? "ok" : ""}`;
    $("pill-cf").textContent = cs.cf_enabled ? `CF ${cs.cf_domain_count || 0}域/${cs.cf_preferred_count || 0}优` : "CF 未启用";

    const banners = [];
    if (!core.found) {
      banners.push(`<div class="banner warn"><span>未检测到 <code>kot</code> 核心（推荐 ${esc(core.recommended_version)}），请放在程序目录或在「设置」指定路径。</span></div>`);
    } else if (core.is_legacy_core || core.update_recommended) {
      banners.push(`<div class="banner warn"><span>检测到旧版核心 ${esc(core.version_tag || "legacy")}，建议升级到 <strong>kot ${esc(core.recommended_version)}</strong> 以启用完整 3 层传输回退与内置分流。</span></div>`);
    }
    if (env.os === "windows" && !env.is_admin && cs.transport === "faketcp") {
      banners.push(`<div class="banner warn"><span>Windows Fake-TCP 模式需要管理员权限 + WinDivert 或 Npcap。切换为 <code>auto</code> 可自动回退免特权 UDP-H3 / XHTTP。</span></div>`);
    }
    if (env.os === "android" && !env.root_available && cs.transport === "faketcp") {
      banners.push(`<div class="banner info"><span>当前设备无 Root，建议将传输模式设为 <code>auto</code> 或 <code>udp</code>，即可免 Root 稳定运行。</span></div>`);
    }
    $("banners").innerHTML = banners.join("");

    // Telemetry map
    const telMap = {};
    (tel?.endpoints || []).forEach((e) => { telMap[e.name] = e; });

    // Dashboard telemetry table
    const dtb = $("dash-nodes-body");
    if (!endpoints || !endpoints.length) {
      dtb.innerHTML = `<tr><td colspan="6" class="empty-cell">暂无节点，点击「导入 kot://」或「+ 节点」开始</td></tr>`;
    } else {
      dtb.innerHTML = endpoints.map((ep, i) => {
        const te = telMap[ep.name];
        const lp = latencies?.[ep.name];
        const txBadge = te ? `<span class="badge-mini">${esc(te.transport || "ok")} :${te.active_port || "-"}</span>${te.native_datagram ? `<span class="badge-mini">UDP</span>` : ""}` : `<span class="muted">${esc(ep.transport || cs.transport || "auto")}</span>`;
        const srttTxt = te && te.healthy_slots > 0
          ? `${te.srtt_ms}ms · ${(te.loss_pct || 0).toFixed(1)}% · FEC ${te.active_fec_pct || 0}%`
          : (lp ? (lp.ok ? `${lp.latency_ms}ms (${lp.method})` : "超时") : "未测");
        const rateTxt = te && te.effective_mbps > 0 ? `${te.effective_mbps.toFixed(1)} Mbps` : "-";
        return `<tr>
          <td><strong>${esc(ep.name)}</strong>${ds.node_groups?.[ep.name] ? `<div><span class="group-tag">${esc(ds.node_groups[ep.name])}</span></div>` : ""}</td>
          <td class="mono">${esc(ep.server_addr)}</td>
          <td>${txBadge}</td>
          <td class="mono">${esc(srttTxt)}</td>
          <td class="mono">${esc(rateTxt)}</td>
          <td><div class="row-actions">
            <button class="btn btn-ghost btn-sm" data-ping="${i}">测速</button>
            <button class="btn btn-secondary btn-sm" data-export="${i}">URI</button>
          </div></td>
        </tr>`;
      }).join("");
      dtb.querySelectorAll("[data-ping]").forEach((b) => b.onclick = () => pingOne(Number(b.dataset.ping)));
      dtb.querySelectorAll("[data-export]").forEach((b) => b.onclick = () => exportURI(Number(b.dataset.export)));
    }

    // Nodes management table
    const ntb = $("nodes-list-body");
    if (!endpoints || !endpoints.length) {
      ntb.innerHTML = `<tr><td colspan="5" class="empty-cell">暂无节点</td></tr>`;
    } else {
      ntb.innerHTML = endpoints.map((ep, i) => {
        const lp = latencies?.[ep.name];
        const badges = [];
        if (ep.server_ports?.length) badges.push(`<span class="badge-mini">ports:${esc(ep.server_ports.join(","))}</span>`);
        if (ep.stripe_conns !== undefined && ep.stripe_conns !== null) badges.push(`<span class="badge-mini">stripe:${esc(ep.stripe_conns)}</span>`);
        if (ep.kcp?.max_bandwidth_mbps) badges.push(`<span class="badge-mini">≤${ep.kcp.max_bandwidth_mbps}M</span>`);
        if (ep.xhttp?.cf_dynamic?.enabled) badges.push(`<span class="badge-mini">CF</span>`);
        const txSel = `<select class="inline-tx-select" data-tx-idx="${i}" title="切换此节点代理方式">
          <option value="" ${!ep.transport ? "selected" : ""}>继承(${esc(cs.transport || "auto")})</option>
          <option value="auto" ${ep.transport === "auto" ? "selected" : ""}>自动 T1→T3</option>
          <option value="faketcp" ${ep.transport === "faketcp" ? "selected" : ""}>T1 Fake-TCP</option>
          <option value="udp" ${ep.transport === "udp" ? "selected" : ""}>T2 UDP-H3</option>
          <option value="xhttp" ${ep.transport === "xhttp" ? "selected" : ""}>T3 XHTTP</option>
        </select>`;
        const pingTxt = lp ? (lp.ok ? `${lp.latency_ms}ms` : "超时") : "未测";
        return `<tr>
          <td><strong>${esc(ep.name)}</strong>${ds.node_groups?.[ep.name] ? `<div><span class="group-tag">${esc(ds.node_groups[ep.name])}</span></div>` : ""}</td>
          <td class="mono">${esc(ep.server_addr)}</td>
          <td>${txSel} ${badges.join(" ")}</td>
          <td class="mono">${esc(pingTxt)}</td>
          <td><div class="row-actions">
            <button class="btn btn-ghost btn-sm" data-ping="${i}">测速</button>
            <button class="btn btn-ghost btn-sm" data-export="${i}">复制URI</button>
            <button class="btn btn-secondary btn-sm" data-edit="${i}">编辑</button>
            <button class="btn btn-danger btn-sm" data-del="${i}">删除</button>
          </div></td>
        </tr>`;
      }).join("");
      ntb.querySelectorAll("[data-tx-idx]").forEach((sel) => sel.onchange = async () => {
        const idx = Number(sel.dataset.txIdx);
        try {
          await api("/api/control/transport", { method: "POST", body: { index: idx, transport: sel.value } });
          toast(`节点代理方式已切换为 ${sel.value || "继承全局"}`);
          loadConfig(); refreshStatus();
        } catch (err) { toast(err.message, "err"); }
      });
      ntb.querySelectorAll("[data-ping]").forEach((b) => b.onclick = () => pingOne(Number(b.dataset.ping)));
      ntb.querySelectorAll("[data-export]").forEach((b) => b.onclick = () => exportURI(Number(b.dataset.export)));
      ntb.querySelectorAll("[data-edit]").forEach((b) => b.onclick = () => openNodeModal(Number(b.dataset.edit)));
      ntb.querySelectorAll("[data-del]").forEach((b) => b.onclick = () => delNode(Number(b.dataset.del)));
    }

    // Balancer scores
    const scEl = $("balancer-scores");
    if (rt?.scores?.length) {
      scEl.innerHTML = rt.scores.map((sc) => `<div class="score-chip">
        <div><strong>${esc(sc.name)}</strong> ${rt.selected === sc.name ? `<span class="pill ok">优选</span>` : ""}</div>
        <div class="muted mono" style="margin-top:4px">评分 ${Number(sc.score || 0).toFixed(2)} · ${sc.srtt_ms || 0}ms · ${(sc.loss_pct || 0).toFixed(1)}%</div>
      </div>`).join("");
    }
  }

  async function toggleStartStop() {
    const running = state?.core?.state === "running";
    try {
      if (running) {
        if (window.KotAndroid?.stopVpn) {
          window.KotAndroid.stopVpn();
        } else if (platformName === "android" && window.__TAURI__?.core?.invoke) {
          await tauriInvoke("android_vpn_stop").catch(() => {});
        }
        await api("/api/control/stop", { method: "POST" });
        toast("已停止");
      } else {
        await api("/api/control/start", { method: "POST" });
        if (platformName === "android" && state?.settings?.android_proxy_mode === "vpn") {
          const mtu = state.settings.android_vpn_mtu || 1500;
          const bypass = state.settings.android_bypass_lan !== false;
          if (window.KotAndroid?.startVpn) {
            window.KotAndroid.startVpn(mtu, bypass);
          } else if (window.__TAURI__?.core?.invoke) {
            await tauriInvoke("android_vpn_start", { mtu, bypassLan: bypass });
          }
        }
        toast("已启动");
      }
    } catch (e) { toast(e.message, "err"); }
    refreshStatus();
  }
  $("btn-start-stop").onclick = toggleStartStop;
  $("btn-mobile-power").onclick = toggleStartStop;

  document.querySelectorAll("#mode-switch button").forEach((b) => {
    b.onclick = async () => {
      try { await api("/api/control/mode", { method: "POST", body: { mode: b.dataset.mode } }); toast("模式已切换"); refreshStatus(); }
      catch (e) { toast(e.message, "err"); }
    };
  });
  document.querySelectorAll("#tx-switch button").forEach((b) => {
    b.onclick = async () => {
      try { await api("/api/control/transport", { method: "POST", body: { transport: b.dataset.tx } }); toast(`传输已切换为 ${b.dataset.tx}`); refreshStatus(); }
      catch (e) { toast(e.message, "err"); }
    };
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
        $("cf-preferred-ips").value = (cf.preferred_ips || []).join("\n");
        cfDomains = (cf.domains || []).map((d) => typeof d === "string" ? { domain: d } : Object.assign({}, d));
        renderCFDomains();
      }
      if (state?.settings) {
        const ds = state.settings;
        $("set-kot-bin").value = ds.kot_binary_path || "";
        $("set-delay-url").value = ds.delay_test_url || "";
        $("set-autostart-core").checked = !!ds.auto_start_core;
        $("and-mode").value = ds.android_proxy_mode || "vpn";
        $("and-root").checked = !!ds.android_use_root;
        $("and-bypass-lan").checked = ds.android_bypass_lan !== false;
        $("and-mtu").value = ds.android_vpn_mtu || 1500;
        $("and-per-app-mode").value = ds.android_per_app_mode || "all";
        $("and-per-app-pkgs").value = (ds.android_per_app_pkgs || []).join("\n");
      }
      if (document.activeElement !== $("raw-yaml-editor")) $("raw-yaml-editor").value = kotRaw;
    } catch {}
  }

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
      <td style="text-align:right"><button type="button" class="btn btn-danger btn-sm" data-del-cfd="${i}">删除</button></td>
    </tr>`).join("");
    tb.querySelectorAll("[data-del-cfd]").forEach((b) => b.onclick = () => {
      cfDomains.splice(Number(b.dataset.delCfd), 1);
      renderCFDomains();
    });
  }

  $("btn-gen-cf-token").onclick = async () => {
    try {
      const g = await api("/api/tools/generate");
      $("cf-auth-token").value = g.psk;
      $("cf-auth-token").type = "text";
    } catch (e) { toast(e.message, "err"); }
  };
  $("btn-cf-add-domain").onclick = () => {
    const dom = $("cf-add-domain").value.trim().replace(/^\*\./, "").replace(/\.$/, "");
    if (!dom) return toast("请输入泛域名", "err");
    const entry = { domain: dom };
    const tok = $("cf-add-token").value.trim();
    if (tok) entry.auth_token = tok;
    const prefs = $("cf-add-prefs").value.split(/[\n,]/).map((s) => s.trim()).filter(Boolean);
    if (prefs.length) entry.preferred_ips = prefs;
    cfDomains.push(entry);
    $("cf-add-domain").value = "";
    $("cf-add-token").value = "";
    $("cf-add-prefs").value = "";
    renderCFDomains();
  };
  $("btn-cf-bulk-toggle").onclick = () => $("cf-bulk-box").classList.toggle("hidden");
  $("btn-cf-bulk-apply").onclick = () => {
    const lines = $("cf-bulk-text").value.split("\n").map((s) => s.trim()).filter(Boolean);
    let added = 0;
    for (const line of lines) {
      const [rawDom, rawTok] = line.split(",").map((s) => (s || "").trim());
      const dom = rawDom.replace(/^\*\./, "").replace(/\.$/, "");
      if (!dom) continue;
      const item = { domain: dom };
      if (rawTok) item.auth_token = rawTok;
      if (!cfDomains.some((x) => x.domain.toLowerCase() === dom.toLowerCase())) {
        cfDomains.push(item);
        added++;
      }
    }
    $("cf-bulk-text").value = "";
    $("cf-bulk-box").classList.add("hidden");
    renderCFDomains();
    toast(`已添加 ${added} 个泛域名（记得点击保存）`);
  };
  $("btn-cf-probe").onclick = async () => {
    const targets = $("cf-preferred-ips").value.split(/[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    if (!targets.length) return toast("请先填写优选 CF 域名或 IP", "err");
    $("cf-probe-summary").textContent = "正在并发 TCP+TLS 测速...";
    $("cf-probe-results").innerHTML = "";
    try {
      const sniDom = $("cf-domain").value.trim() || cfDomains[0]?.domain || "";
      const d = await api("/api/tools/cf-probe", {
        method: "POST",
        body: { targets, sni: sniDom ? `probe.${sniDom.replace(/^\*\./, "")}` : "" },
      });
      const res = d.results || [];
      const okCount = res.filter((r) => r.ok).length;
      $("cf-probe-summary").textContent = `完成：${okCount}/${res.length} 可达（已按延迟排序）`;
      $("cf-probe-results").innerHTML = res.map((r) =>
        `<span class="pill ${r.ok ? "ok" : "err"} mono" title="${esc(r.error || "OK")}">${esc(r.target)} ${r.ok ? r.latency_ms + "ms" : "超时"}</span>`
      ).join("");
    } catch (e) {
      $("cf-probe-summary").textContent = "";
      toast(e.message, "err");
    }
  };

  async function saveCFConfig(restart) {
    if (!kotCfg) await loadConfig();
    const prefs = $("cf-preferred-ips").value.split(/[\n,;]+/).map((s) => s.trim()).filter(Boolean);
    const cf = {
      enabled: $("cf-enabled").checked,
      auto_select_ip: $("cf-auto-select").checked,
      domain: $("cf-domain").value.trim(),
      auth_token: $("cf-auth-token").value.trim(),
      auth_header: $("cf-auth-header").value.trim(),
      host_format: $("cf-host-format").value,
      preferred_ips: prefs,
      domains: cfDomains,
    };
    const next = Object.assign({}, kotCfg, {
      xhttp: Object.assign({}, kotCfg.xhttp || {}, {
        path: $("cf-xhttp-path").value.trim(),
        cf_dynamic: cf,
      }),
    });
    try {
      const r = await api("/api/config", { method: "PUT", body: { config: next, restart } });
      toast(r.restart_error ? `已保存，但热重载失败: ${r.restart_error}` : (restart ? "CF 配置已保存并热重载" : "CF 配置已保存"), r.restart_error ? "err" : "ok");
      loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  $("btn-save-cf-only").onclick = () => saveCFConfig(false);
  $("btn-save-cf-restart").onclick = () => saveCFConfig(true);

  // Node modal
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
      const xhttpObj = Object.assign({}, base.xhttp || {});
      if (xPath) xhttpObj.path = xPath; else delete xhttpObj.path;
      const cfObj = Object.assign({}, xhttpObj.cf_dynamic || {});
      if (cfMode === "on") cfObj.enabled = true;
      else if (cfMode === "off") cfObj.enabled = false;
      else delete cfObj.enabled;
      if (cfDom) cfObj.domain = cfDom; else delete cfObj.domain;
      if (cfTok) cfObj.auth_token = cfTok; else delete cfObj.auth_token;
      if (cfPrefs.length) cfObj.preferred_ips = cfPrefs; else delete cfObj.preferred_ips;
      if (Object.keys(cfObj).length) xhttpObj.cf_dynamic = cfObj; else delete xhttpObj.cf_dynamic;
      ep.xhttp = xhttpObj;
    } else {
      delete ep.xhttp;
    }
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

  // Import kot:// modal
  const closeURI = () => $("uri-modal").classList.add("hidden");
  $("btn-import-uri").onclick = () => $("uri-modal").classList.remove("hidden");
  $("uri-close").onclick = closeURI;
  $("uri-cancel").onclick = closeURI;
  $("uri-form").onsubmit = async (e) => {
    e.preventDefault();
    try {
      const r = await api("/api/uri/import", { method: "POST", body: { uris: $("uri-text").value } });
      closeURI(); $("uri-text").value = "";
      toast(`已导入 ${r.added} 个节点`); loadConfig(); refreshStatus();
    } catch (err) { toast(err.message, "err"); }
  };

  // Save routing
  $("btn-save-routing").onclick = async () => {
    if (!kotCfg) await loadConfig();
    const splitCSV = (id) => $(id).value.split(",").map((s) => s.trim()).filter(Boolean);
    const next = Object.assign({}, kotCfg, {
      dns: Object.assign({}, kotCfg.dns || {}, {
        enabled: true,
        listen: $("dns-listen").value.trim(),
        fake_ip: $("dns-fakeip").checked,
      }),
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

  // Save app settings
  $("btn-save-app-settings").onclick = async () => {
    if (!kotCfg) await loadConfig();
    const ds = Object.assign({}, state?.settings || {}, {
      kot_binary_path: $("set-kot-bin").value.trim(),
      delay_test_url: $("set-delay-url").value.trim(),
      auto_start_core: $("set-autostart-core").checked,
      allow_lan: $("set-allow-lan").value === "true",
      android_proxy_mode: $("and-mode").value,
      android_use_root: $("and-root").checked,
      android_bypass_lan: $("and-bypass-lan").checked,
      android_vpn_mtu: intOrZero($("and-mtu").value) || 1500,
      android_per_app_mode: $("and-per-app-mode").value,
      android_per_app_pkgs: $("and-per-app-pkgs").value.split("\n").map((s) => s.trim()).filter(Boolean),
    });
    const host = ds.allow_lan ? "0.0.0.0" : "127.0.0.1";
    const port = intOrZero($("set-mixed-port").value) || 7890;
    const nextCfg = Object.assign({}, kotCfg, {
      mixed: Object.assign({}, kotCfg.mixed || {}, { listen: `${host}:${port}` }),
      tun: Object.assign({}, kotCfg.tun || {}, { enabled: $("set-tun-enabled").checked }),
    });
    try {
      await api("/api/settings", { method: "PUT", body: ds });
      await api("/api/config", { method: "PUT", body: { config: nextCfg, restart: false } });
      toast("设置已保存"); loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  };

  $("btn-gen-psk").onclick = async () => {
    try {
      const g = await api("/api/tools/generate");
      $("kot-psk").value = g.psk;
      $("kot-psk").type = "text";
    } catch (e) { toast(e.message, "err"); }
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
      tls: Object.assign({}, kotCfg.tls || {}, {
        enabled: $("kot-tls-enabled").checked,
        sni: $("kot-sni").value.trim() || "www.microsoft.com",
        fingerprint: $("kot-fp").value,
      }),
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
      toast(r.restart_error ? `已保存，但重启失败: ${r.restart_error}` : (restart ? "已保存并重启" : "已保存"), r.restart_error ? "err" : "ok");
      loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  $("btn-save-kot-only").onclick = () => saveKotConfig(false);
  $("btn-save-kot-restart").onclick = () => saveKotConfig(true);

  $("btn-reload-raw").onclick = () => loadConfig().then(() => toast("已重新加载"));
  async function saveRaw(restart) {
    try {
      const r = await api("/api/config", { method: "PUT", body: { raw: $("raw-yaml-editor").value, restart } });
      toast(r.restart_error ? `YAML 已保存，但重启失败: ${r.restart_error}` : (restart ? "YAML 已保存并重启" : "YAML 已保存"), r.restart_error ? "err" : "ok");
      loadConfig(); refreshStatus();
    } catch (e) { toast(e.message, "err"); }
  }
  $("btn-save-raw").onclick = () => saveRaw(false);
  $("btn-save-raw-restart").onclick = () => saveRaw(true);

  // Logs
  function renderLogs() {
    const src = $("log-src").value, lvl = $("log-lvl").value, kw = $("log-kw").value.trim().toLowerCase();
    const items = logEntries.filter((e) => (src === "all" || e.source === src) && (lvl === "all" || e.level === lvl) && (!kw || e.message.toLowerCase().includes(kw)));
    const el = $("log-viewer");
    el.innerHTML = items.slice(-400).map((e) => `<div class="log-line ${esc(e.level)}"><span class="log-time">${esc(e.time ? new Date(e.time).toLocaleTimeString() : "")}</span><span class="log-src">${esc(e.source)}</span>${esc(e.message)}</div>`).join("") || `<div class="muted">暂无日志</div>`;
    el.scrollTop = el.scrollHeight;
  }
  async function initLogs() {
    try { logEntries = (await api("/api/logs?limit=250")).entries || []; renderLogs(); } catch {}
    if (logSource) logSource.close();
    const url = apiToken ? `${apiBase}/api/logs/stream?token=${encodeURIComponent(apiToken)}` : `${apiBase}/api/logs/stream`;
    logSource = new EventSource(url);
    logSource.onmessage = (ev) => {
      try {
        logEntries.push(JSON.parse(ev.data));
        if (logEntries.length > 1500) logEntries = logEntries.slice(-1500);
        if ($("tab-logs").classList.contains("active")) renderLogs();
      } catch {}
    };
  }
  $("log-src").onchange = renderLogs;
  $("log-lvl").onchange = renderLogs;
  $("log-kw").oninput = renderLogs;
  $("btn-clear-logs").onclick = async () => { await api("/api/logs/clear", { method: "POST" }); logEntries = []; renderLogs(); };

  // Boot
  (async () => {
    await initBridge();
    await refreshStatus();
    await loadConfig();
    initLogs();
    setInterval(refreshStatus, 1500);
  })();
})();
