# kot-client

基于 **Tauri v2** 构建的 **`kot v3.0.0`** 跨平台统一客户端（**Windows / Android / Linux / macOS**），全面拥抱 **`kot v3.0.0` 自主代理内核**（含最新 **Cloudflare 泛域名动态回源 XHTTP**），采用**本地构建 + 推送**流程（不使用 GitHub Actions）。

## 架构概览

```text
kot-client/
├── ui/                          # 共享响应式前端（桌面侧边栏 + 移动端底部导航，零构建依赖）
├── core/                        # 纯 Go 零 CGO 控制核心 kotctl（v3.0.0 配置校验、CF 泛域名/优选 IP 测速、kot:// URI、TUN 桥接）
├── src-tauri/                   # 官方 Tauri v2 工程（Rust 桌面托盘/Sidecar 管理 + Android Kotlin 壳）
│   └── gen/android/             # Tauri Android 工程（KotVpnService 免 Root TUN + Quick Settings 瓷贴）
└── scripts/
    ├── build-core.sh            # 交叉编译 kot 与 kotctl（Windows/Linux/macOS/Android）
    └── build-android.sh         # 一键本地编译 Android APK
```

## 核心特性

- **全面兼容 `kot v3.0.0`（含 Cloudflare 泛域名动态回源 `8a55414`）**
  - **自动 / 手动切换代理方式**：支持全局与单节点一键切换 `auto`（T1→T2→T3 自动回退）、`Tier-1 Fake-TCP`、`Tier-2 UDP-H3`、`Tier-3 XHTTP`
  - **Cloudflare 泛域名动态回源 (`xhttp.cf_dynamic`)**：
    - 支持 `enabled`、`auth_token`（与 PSK 隔离）、`auth_header`（默认 `X-Client-Signature`）、`host_format`（`masked` / `dashed`）
    - **优选 CF 域名/IP (`preferred_ips`)**：支持 IPv4 / `[IPv6]:端口` / 域名配置、`auto_select_ip` 自动竞速缓存，以及 UI 内置「一键并发 TCP+TLS 测速优选」
    - **多泛域名列表 (`domains`)**：支持多账号防 `429` 自动故障转移、独立密钥/优选 IP 覆写及批量粘贴导入
  - 复用 `kot v3.0.0` 内置 **Mixed 入站**、**TUN**、**分流 DNS/FakeIP**、**协议嗅探**、**规则路由** 与 **信道感知负载均衡**
  - 支持 **PQ TLS 1.3 指纹**（Chrome 155 / Firefox 148 / Safari 26.3）、`stripe_conns`、`auto_tune`、`auto_fec`、`datagram`、`server_ports`、`kot://` 导入导出与 `/status.json` 实时遥测
- **Windows 支持**：Tauri v2 WebView2 窗口 + 系统托盘、WinDivert/Npcap/管理员检测、`kot*` + 旧版 `kcp-over-tcp*` 防火墙清理、系统代理与可选 TUN
- **Android 支持（免 Root 可用）**：`KotVpnService` 排除自身包名防环路，通过 `SCM_RIGHTS` + 轻量 gVisor 桥接直达 `127.0.0.1:7890` Mixed 入站；免 Root 可用 Tier-2/Tier-3，有 Root 可选启用 Tier-1 Fake-TCP；内置快捷设置瓷贴

## 本地构建指南（不使用 GitHub Actions）

### 1. 运行 Go 核心单元测试

```bash
cd core && go test -v ./...
```

### 2. 本地交叉编译核心二进制 (`kot` + `kotctl`)

```bash
# 默认读取 ../proxy（可通过 KOT_DIR 指定 kot 源码目录）
TARGETS="android-arm64 windows-amd64 linux-amd64" ./scripts/build-core.sh
```

### 3. 本地构建 Android APK

```bash
./scripts/build-android.sh
```

### 4. 本地构建桌面端（Tauri v2）

```bash
npm install
# Windows（在 Windows 环境执行）
npx tauri build --config src-tauri/tauri.windows.conf.json
# Linux
npx tauri build
```

## 开源许可

与上游核心 [`filefox/kot`](https://github.com/filefox/kot) 保持一致，采用 **MPL-2.0** 协议 — 详见 [LICENSE](LICENSE)。
