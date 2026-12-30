# kot-client

基于 **Tauri v2** 构建的 **`kot v3.0.0`** 跨平台统一客户端（**Windows / Android / Linux / macOS**），全面拥抱 **`kot v3.0.0` 自主代理内核**，移除重复路由器层，实现**一套前端 UI + 一套 Go 守护核心 (`kotctl`) + 官方多平台 Tauri v2 壳**。

## 架构概览

```text
kot-client/
├── ui/                          # 共享响应式前端（桌面侧边栏 + 移动端底部导航，零构建依赖）
├── core/                        # 纯 Go 零 CGO 控制核心 kotctl（v3.0.0 配置校验、kot:// URI、遥测、TUN 桥接）
├── src-tauri/                   # 官方 Tauri v2 工程（Rust 桌面托盘/Sidecar 管理 + Android Kotlin 壳）
│   └── gen/android/             # Tauri Android 工程（KotVpnService 免 Root TUN + Quick Settings 瓷贴）
├── scripts/
│   ├── build-core.sh            # 交叉编译 kot 与 kotctl（Windows/Linux/macOS/Android）
│   └── build-android.sh         # 一键编译 Android APK
└── .github/workflows/build.yml  # GitHub Actions 多平台 CI（Windows + Android）
```

## 核心特性

- **全面兼容 `kot v3.0.0` 自主内核**
  - 原生支持 **3 层传输自动回退**（`auto`：`Fake-TCP` → `UDP/H3-Masquerade` → `XHTTP`）
  - 复用 `kot v3.0.0` 内置 **Mixed 入站**（`SOCKS5/SOCKS4/HTTP/VLESS`）、**TUN**、**防污染分流 DNS/FakeIP**、**协议嗅探**、**规则路由** 与 **信道感知负载均衡**（`SRTT` + 丢包 + 吞吐）
  - 支持 **PQ TLS 1.3 指纹**（Chrome 155 / Firefox 148 / Safari 26.3）、`stripe_conns`、`auto_tune`、`auto_fec`、`datagram`（原生零队头阻塞 UDP）、`server_ports` 端口范围、`max_down_bandwidth_mbps` / `max_up_bandwidth_mbps`
  - **实时遥测面板**：直接读取 `kot` 的 `/status.json`，展示当前传输层 Tier、活跃端口、SRTT、丢包率、FEC 占比、自适应 MTU 与均衡器评分
  - **支持 `kot://` 分享链接一键导入与导出**（兼容 `kot init` / `kot share`）
- **Windows 支持**
  - Tauri v2 原生 WebView2 窗口 + 系统托盘
  - 自动探测 `kot.exe`（兼容回退旧版 `kcp-over-tcp.exe`）、管理员权限、WinDivert / Npcap 与防火墙状态
  - 强制退出时自动清理 `kot*` 与旧版 `kcp-over-tcp*` 防火墙残留规则
  - 一键开关系统代理（`sysproxy.enabled`）与可选桌面 gVisor TUN
- **Android 支持（免 Root 可用）**
  - **免 Root VPN 模式**：`KotVpnService` 排除自身包名防止环路，通过 `SCM_RIGHTS` 将 TUN fd 传递给 `libkotctl.so`，由轻量 gVisor 桥接直达 `libkot.so` 的 `127.0.0.1:7890` Mixed 入站（**免 Root 即可运行 Tier-2 UDP/H3-Masq 与 Tier-3 XHTTP**）
  - **可选 Root Fake-TCP 加速**：设备具备 Root 时可启用 Tier-1 Fake-TCP
  - **快捷设置瓷贴**（Quick Settings Tile）+ 移动端自适应底部导航与一键连接按钮
  - **仅代理模式**：不占用系统 VPN 槽位，直接暴露本地 `127.0.0.1:7890`

## 构建指南

### 1. 运行 Go 核心单元测试

```bash
cd core && go test -v ./...
```

### 2. 编译各平台核心二进制 (`kot` + `kotctl`)

```bash
# 默认读取 ../proxy（可通过 KOT_DIR 指定 kot v3.0.0 源码目录）
TARGETS="android-arm64 windows-amd64" ./scripts/build-core.sh
```

### 3. 构建 Android APK

```bash
./scripts/build-android.sh
```

### 4. 构建桌面端（Tauri v2）

```bash
npm install
# Windows（在 Windows 环境或 GitHub Actions 中）
npx tauri build --config src-tauri/tauri.windows.conf.json
# Linux
npx tauri build
```

## 开源许可

与上游核心 [`filefox/kot`](https://github.com/filefox/kot) 保持一致，采用 **MPL-2.0** 协议 — 详见 [LICENSE](LICENSE)。
