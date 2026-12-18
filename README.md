# 光遇账号登录器 (skylogin)

**官服、渠道服都能登，多开随便开。** 光·遇 PC（网易 ma75）的免扫码登录器：

- **全渠道支持**：华为、网易官服（支持免选区）、B站、4399、vivo、九游、应用宝（微信 / QQ 扫码），覆盖扫码、手机验证码与账号密码登录
- **高效多开**：数量不限，硬链接镜像不占额外空间，支持自由分屏容器、启动组与桌面快捷方式
- **轻量纯净**：单文件 exe，不装证书、不改 hosts、不开代理、不注入游戏进程

## 关于 IDV-Login

[IDV-Login](https://github.com/KKeygen/idv-login/) 是第五人格的多渠道登录器（作者 KKeygen），
按游戏 ID 参数化，一套代码适配多个网易游戏，渠道和登录方式的覆盖都很全。

本项目在**平台与游戏之间通信的加解密**这块参考过它的实现，少走了不少弯路。

## 怎么用

1. 从 [Releases](https://github.com/mmlhl/skylogin/releases/latest) 下载 `skylogin-v*.exe` 并双击启动（弹 UAC 点「是」）。
2. 首次启动可选择运行方式（随时可在「设置 → 外观与启动」更改）：
   - **放到固定位置运行（推荐）**：复制启动器到固定目录，后续更新后桌面快捷方式永久有效；
   - **当前位置绿色运行**：不复制启动器，原地运行，应用内更新时原地替换当前文件。
3. 点「＋ 添加账号」选择渠道登录，选中账号点「启动光遇」即可。

之后每次打开直接点启动即可，凭证长期有效并自动刷新；中途关闭登录器再打开，运行中的游戏仍可自动识别接管。

## 主要功能

- **多开与窗口管理**
  - 第 2 个客户端起通过硬链接镜像目录启动，不额外占用磁盘，客户端全退出后自动清理；
  - 支持平铺网格、叠放、全屏与**自由小窗聚合容器**（可自定义分屏布局、突破引擎最小窗口限制、任务栏仅保留容器窗口），传统模式支持一屏监控墙；
  - 支持按账号独立设置窗口模式、画质与帧率，并支持启动期绑 P 核（混合架构防掉号）与自动进入游戏。
- **启动组与快捷方式**
  - 常一起开的账号可编排为「启动组」一键批量启动；
  - 单账号与启动组均支持一键发送到桌面快捷方式，登录器已在后台运行时双击快捷方式可免 UAC 直接唤醒启动。
- **应用内更新与正版校验**
  - 检查更新支持跨版本聚合查看多版本更新说明，并可直接应用内高速下载（实时显示进度与速率），完成后自动替换重启且不关闭运行中的游戏；
  - 内置 GitHub 官方构建溯源校验（Sigstore Build Provenance），对当前程序与更新包进行正版防篡改提示（仅提示，不限制开源二改与自构建）。
- **账号与本地安全**
  - 账号、凭证、设备指纹与已存密码全部使用 **Windows DPAPI** 绑定当前用户加密存储，拷走文件无法解密；
  - 仅通过平台窗口消息协议与游戏通信，不注入游戏进程；日志敏感信息自动脱敏并按上限归档；
  - 支持加密导出与导入备份（账号、配置与启动组）。

## 环境要求

- Windows 10 / 11 **64 位**
- WebView2 运行时（Win11 自带；Win10 若界面打不开，安装 [WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/) 即可）

## 从源码构建与二次开发

需 Go `1.27+` 与 Node.js `22+`（纯 Go，强制 `CGO_ENABLED=0`，无需 GCC）：

```powershell
cd web && npm ci && npm run build && cd ..
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags "-s -w -H=windowsgui" -o skylogin.exe ./cmd/skylogin
go test ./...
```

- **发版与 CI**：推送 `v*` 标签或手动触发 GitHub Actions 会自动构建、生成 Sigstore 构建证明、推送至 Cloudflare R2 并发布 GitHub Release（详见 [.github/workflows/build.yml](.github/workflows/build.yml)）。
- **开源二次分发定制**：更新服务与正版溯源配置集中在 [internal/release/trust.go](internal/release/trust.go) 与 [internal/release/release.go](internal/release/release.go)，Fork 后改 `TrustedRepo` 即可接入自己仓库的构建溯源校验（无需私钥），留空即可关闭校验提示；云端 Worker 源码位于 [cloudflare/skylogin-api](cloudflare/skylogin-api/)。
- **开发文档**：[维护交接手册](docs/HANDOFF.md) · [渠道免选区实测](docs/渠道记忆.md) · [无头登录与续期](docs/无头登录与续期.md) · [应用宝协议说明](docs/channels/应用宝.md)

## 致谢

- [IDV-Login](https://github.com/KKeygen/idv-login/)（KKeygen）：平台与游戏之间通信的加解密，参考过它的实现
- [3101519279-ops](https://github.com/3101519279-ops)（洛伦茨）：账号副本功能——同账号多记录、创建副本弹窗、凭证共享
- **金铲铲大王**：应用宝渠道的微信链路——本项目的微信扫码流程与 `Account` 凭证组织方式（`MyappCred` 存整份会话、取票时现场拼 extra_data）参考其源码实现；QQ 链路在此基础上补全

## 授权

MIT，详见 `LICENSE`。
