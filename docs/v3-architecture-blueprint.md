# SpinShare Browser v3.0.0 终态架构实施蓝图

> **定位**：自包含的 v3 实施总图（供实施会话直接照此开干）。所有选型与接口均已对照 `v2.4.0` 全量源码与 `github.com/wailsapp/wails/v3@v3.1.0` 真实源码核验，无未查证假设。  
> **前置规格**：必须严格遵守同仓库 `docs/specs/domain-invariants.md`、`docs/specs/spinshare-protocol.md` 与 `docs/specs/release-and-verification.md`。

---

## 1. 终态技术栈（唯一方案）

| 层 | 终态技术选型 | 关键理由（相对 v2.4.0 根治的痛点） |
|---|---|---|
| **应用宿主与后端** | **Go 1.27+ + Wails v3 (`github.com/wailsapp/wails/v3@v3.1.0`)**，零 CGO | 100% 脱离 Python + PyInstaller + `.NET 4.8` + `pythonnet` 私有字段反射；输出单一原生 `SpinShareBrowser.exe`（约 8–12 MB、冷启动 <0.5s）；原生 goroutine + 细粒度互斥彻底根绝 UI 线程锁冻；静态强类型 + 秒级 `go build`/`go test`。 |
| **登录子窗口（会话捕获）** | **同二进制隔离模式 `SpinShareBrowser.exe --login-helper`**（独立 Win32 + `github.com/wailsapp/go-webview2@v1.0.23`） | 经实测 `wails/v3@v3.1.0` 的 `pkg/application` 未导出 `GetCookies` 且应用内多窗口共享 `WebviewUserDataPath`。独立短命子进程使用一次性临时 `UserDataFolder`，直调 `ICoreWebView2CookieManager.GetCookies("https://spinsha.re")`，完成后立即销毁临时目录，实现**主窗/登录窗物理沙箱隔离 + 零残留 Cookie**，且不 fork 上游 Wails。 |
| **前端框架与状态** | **React 19 + TypeScript (`strict: true`) + Vite 6 + Zustand** | 编译期彻底消灭 `v2.4.0` 的 34 文件 Giant SCC、734 全局符号、5 处 `ReferenceError`、多视图 DOM 劫持（浮窗拽走主页封面）与冻结快照不同步。 |
| **浮层 / 无障碍 / 虚拟滚动** | **Radix UI Primitives**（无样式 `Dialog`/`Popover`/`Tabs`/`Switch`/`Select`）+ **Floating UI** + **`@tanstack/react-virtual`** | 统一替换旧版 10 套手写浮层与 60–144fps `rAF` 强制重排死循环；原生解决 UA `[popover]` 样式冲突、焦点陷阱、Escape 层级栈、键盘 roving tabindex 与数千谱面动态高度流畅滚动。 |
| **样式与设计系统** | **CSS Modules + CSS `@layer` + 设计令牌**（承接 `DESIGN.md` 石墨分层、品红/冰青强调、Windows 系统光学字体栈与容器查询断点 `700/560/460px`） | 根治全局 CSS 选择器误伤（如旧版 `.settings-toggle span` 在 ≤1000px 隐藏通知红点与账号头像）。 |
| **国际化（i18n）** | **类型安全参数化词典**（`t('key', { count })`，编译期校验 `en` 与 `zh-CN` 键 1:1 严格对齐） | 彻底消灭 `\u0001spinshare-...` 控制符泄露、45 个空格拼接碎片键与 59 个孤立死键，统一中英术语表（目录/谱面库/评论/同步）。 |
| **前后端通信** | **Wails v3 AST 生成强类型 TypeScript Bindings** + **Wails `AssetOptions.Middleware`（`http.Handler`）** | 业务方法全部经强类型 TS Binding 调用（参数缺失、字段名错配在编译期必拦，根绝 `choose_zip` 缺参、`auto_update` 漏 `settings_revision` 与 `status`/`outcome` 错判）；本地只读音频流经 `AssetOptions.Middleware` 挂 `/media/preview/<token>` 以标准库 `http.ServeContent` 原生支持 HTTP Range 定位，不再暴露任何面向其他本地进程的持久明文 API Key。 |
| **测试与验证** | **`go test -race ./...`** + **Vitest + Testing Library** + **Playwright 真 Edge 全功能端到端** + **私有桌面 `installer_cancel_smoke`** | 彻底淘汰脆性 `node:vm` 源码字符串切片假 DOM 测试；全量覆盖登录态、歌单、评论、通知、用户主页、上传、自动更新、浮层浏览与真实窗口尺寸/定位断言。 |
| **分发与安装器** | **Inno Setup 7.1.0**（沿用现有 S 级零强杀维护协议与 `LCMapStringEx` 互斥门）+ 单一 `VERSION` 文件 + `tc-hib/winres` 嵌入 PE 版本与原创 10 尺寸 `.ico` | 卸载旧 `.NET 4.8` 前置检测；增补 `[InstallDelete]` 清理从 `v2.4.0` 覆盖升级时遗留的 `_internal\` 目录；实现 `v2.4.0 → v3.0.0` 无缝原地覆盖升级，完整保留用户 `config.json`、`charts-cache.json`、`session.dat` 与全部已安装谱面。 |

---

## 2. 目标目录结构

```text
SpinShareBrowser/
├── VERSION                          # 单一版本真相源（如 3.0.0），构建/PE/Inno/TS 统一读取
├── go.mod / go.sum
├── main.go                          # 入口路由：正常 GUI / --maintenance / --login-helper
├── internal/
│   ├── app/                         # Wails v3 App 组装、SingleInstance、Tray、Window 状态
│   ├── fsguard/                     # Windows 防重解析点/硬链接/网络盘、祖先句柄钉住、原子写
│   ├── config/                      # config.json 读写（兼容迁移 v2.4.0 schema 1，去除明文 API token）
│   ├── catalog/                     # charts-cache-meta.json + charts-data.json 拆分与双通道预约冷却
│   ├── installer/                   # 下载限流/重定向白名单、ZIP 白名单防炸弹、2PC 事务、崩溃恢复、精确删除
│   ├── autoupdate/                  # update-baseline.json 读写与基线保护自动重装（修复首次无基线覆盖与缺 revision 问题）
│   ├── preview/                     # 静态 CDN SRTB 解析、Steam 注册表/VDF/ACF 定位、只读 OGG Range 流中间件
│   ├── session/                     # Windows DPAPI session.dat（含 Set-Cookie 轮换回写）、Strict 域校验、1.2s 串行 WriteQueue
│   ├── loginhelper/                 # --login-helper 独立隔离 WebView2 窗口（go-webview2 + CookieManager + 严格导航锁）
│   ├── upstream/                    # spinsha.re 公开 API + 会话表单操作（歌单/零浏览量移歌/评论/通知/流式 multipart 上传）
│   ├── maintenance/                 # --maintenance prepare|prepare-uninstall|cleanup（覆盖全部状态文件含 session.dat/update-baseline.json）
│   └── winutil/                     # Win32 封装（DPI/KnownFolder/DPAPI/Mutex/全屏与省电检测/原生 Toast）
├── frontend/
│   ├── package.json / tsconfig.json / vite.config.ts
│   ├── index.html
│   └── src/
│       ├── bindings/                # wails3 generate bindings 自动生成（勿手改）
│       ├── styles/                  # tokens.css, layers.css, global.css（100% 承接 DESIGN.md）
│       ├── i18n/                    # en.ts, zhCN.ts（类型约束严格等价）
│       ├── stores/                  # catalogStore, filterStore, playerStore, installStore, sessionStore, uiStore
│       ├── components/              # TitleBar, GlobalPlayer, FilterBar, ChartCard, ChartOverlay, UserProfile, ReviewPanel, PlaylistPopover, NotificationsPopover, UploadDialog, SettingsDialog
│       └── test/                    # Vitest 组件集成测试
├── e2e/                             # Playwright 真 Edge 端到端回归（含高/窄视口、浮层坐标、多视图共存、登录/登出态）
├── packaging/
│   ├── windows.iss                  # 适配单 exe + [InstallDelete] 清理旧 _internal\
│   └── build.go                     # 单一 Go 构建/预检/打包/清单工具（替代旧 build.py）
├── assets/                          # 100% 原创 MIT 矢量 SVG + PNG + 10 尺寸 ICO
├── licenses/                        # 仅保留真实运行时第三方许可（零 GPL-3.0 冲突、零构建期工具许可）
└── docs/
    ├── specs/                       # 领域不变量、上游协议、发布政策
    └── v3-architecture-blueprint.md
```

---

## 3. 架构硬要求（逐项根除 v2.4.0 已暴露的 P0/P1 缺陷）

1. **零粗锁冻 UI 架构**：
   - 文件哈希索引、目录扫描、网络请求、登录核验、ZIP 解压与安装**全部在独立 goroutine 执行**，严禁在持有配置/窗口互斥锁期间执行任何磁盘或网络 I/O；
   - 状态变更经 Wails v3 Event 推送至前端 Zustand Store，彻底消除前端高频轮询。
2. **目录缓存与元数据拆文件（消除 4× 写放大）**：
   - 将同步元数据（冷却时间戳、自动退避计数、错误码）与 10–20 MB 谱面数组拆为 `charts-meta.json` 与 `charts-data.json`；
   - 预约冷却落盘仅写 <1 KB 的 `charts-meta.json`，并启用 HTTP `gzip` 压缩接收，`_load()` 对剩余冷却时间施加上限钳制防 NTP 回拨永久锁死；兼容读取旧 `charts-cache.json` 自动一次性迁移。
3. **登录窗与会话安全闭环**：
   - `--login-helper` 仅允许导航至 `https://spinsha.re/*`（及 OAuth/2FA 必需跳转白名单），禁用 `NewWindowRequested`、`LaunchingExternalUriScheme`、`PermissionRequested`、DevTools、主机对象与密码自动保存；
   - 仅当页面源严格为 `https://spinsha.re` 时校验登录态并调用 `ICoreWebView2CookieManager.GetCookies("https://spinsha.re")`；
   - Cookie 域匹配采用严格后缀校验（`host == "spinsha.re" || strings.HasSuffix(host, ".spinsha.re")`）；
   - `SpinShareWeb` 每次收到上游 `Set-Cookie` 自动合并并经 DPAPI 原子回写 `session.dat`；
   - `upload` 文件路径仅接受原生对话框刚返回的令牌句柄（经 `fsguard` 拒绝 UNC / 重解析点），使用 `io.Pipe` + `multipart.Writer` **真正流式上传**（内存占用恒定 <16 MiB），与 `WriteQueue` 超时边界统一。
4. **上游协议与自动更新修复**：
   - 歌单移除单曲走零浏览量路由 `GET /playlist/{playlistId}/song/{songId}/delete`；
   - 删除评论校验精确 `reviewId` 归属与定点消失（支持用户同曲多评）；
   - 自动更新传入当前配置版本并纳入托盘后台同步通道；首次遇到无基线但哈希与目录不同的本地文件时，**默认记入保护态不覆盖**（仅覆盖“曾由本工具精确安装记录过基线、且此后本地未改动”的谱面）。
5. **卸载清理与 v2.4.0 → v3.0.0 平滑升级**：
   - `maintenance cleanup` 显式纳入 `config.json`、`runtime.json`、`charts-cache.json`、`charts-meta.json`、`charts-data.json`、`session.dat`、`update-baseline.json`、`WebView2/`、`Temp/`，并通过完整循环读满（`io.ReadFull`）校验文件摘要；
   - `windows.iss` 增加 `[InstallDelete]` 删除升级残留 `{app}\_internal\`，同时保留 `SpinShareBrowser.exe --maintenance prepare` 与旧版完全一致的互斥门名称和退出码契约（0/10/11/12/13/14）。
6. **前端安全与渲染铁律**：
   - 严禁外部 URL 未经协议白名单（仅 `https://` / `http://`，拒绝 `javascript:`/`data:`）写入 `href`/`src`/CSS `url()`；
   - 严禁 `script-src 'unsafe-inline'`（Vite 打包独立 JS bundle + 严格 CSP）；
   - 列表卡、个人主页卡、浮窗卡全部为独立 React 组件实例，只订阅 `installStore`/`playerStore` 的细粒度状态切片，杜绝 DOM 搬移与重复 ID。

---

## 4. 分阶段实施顺序（每步均可独立编译验证）

1. **阶段 1 — Go 核心引擎与 100% 契约测试**（无 UI 依赖）：
   - 依次实现 `fsguard` → `config` → `catalog` → `installer`（含 2PC/恢复/删除）→ `autoupdate` → `preview` → `session` + `upstream` → `maintenance`；
   - 移植并增强原 Python 218 个测试的全部边界场景，要求 `go test -race ./...` 全绿。
2. **阶段 2 — Wails v3.1 桌面宿主与 `--login-helper`**：
   - 搭建 Wails v3 App、单实例唤醒、无边框非客户区窗口（`NonClientRegionSupport` / `WebView2CompositionHosting` 实测最大化与拖拽）、系统托盘、原生对话框、音频 Range 中间件与独立隔离 `--login-helper` 登录子进程；
   - 验证登录抓 Cookie → DPAPI 落盘 → 卸载全清闭环。
3. **阶段 3 — TypeScript + React 19 + Vite 现代前端重建**：
   - 按 `DESIGN.md` 令牌落地样式层与类型安全双语词典；
   - 实现顶栏全局播放器 + 音量、筛选与标签胶囊、虚拟滚动谱面列表、半行披露浮动卡、临时/全局评论读写、歌单管理与一键同步、通知、个人主页、谱面上传、设置与自动更新、浮窗浏览；
   - 写完 Vitest 组件集成测试与全场景 Playwright 真 Edge 端到端走查（1920/1280/1000/680px × 中英双语 × 登录/未登录态）并截图视觉复核。
4. **阶段 4 — 打包、v2.4.0 → v3.0.0 升级验收与正式发布**：
   - 切换 `packaging/build.go` 与 `packaging/windows.iss`（移除旧 Python `src/`/`web/`/`tests/*.py`/`tests/*.cjs` 遗产）；
   - 跑 `installer_cancel_smoke`（含负向回归）与 GitHub Actions `windows_smoke` 完成 `v2.4.0 → v3.0.0` 真实覆盖升级、原生窗口与干净卸载验收；
   - 同步更新中英双语 `README.md` / `README.zh-CN.md`、隔离数据重录截图/GIF 与 `CHANGELOG.md`，发布 `v3.0.0` 后按单版本政策清理旧 Release 与旧 tag。
