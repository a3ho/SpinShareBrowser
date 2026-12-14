# 构建 SpinShare Browser

[English](build.md) | **简体中文** · [README](../README.zh-CN.md)

在 Windows x64 上需要 **Go 1.27+** 和 **Node.js 24+**。在项目根目录运行：

```powershell
cd frontend
npm ci
npm run typecheck
npm test
npm run build
cd ..
go test -count=1 ./...
go run ./packaging/build --qa --preflight
go run ./packaging/build --qa
```

首次打包会自动下载并校验 Inno Setup 7.1.0 与微软 WebView2 引导程序的签名与哈希，缓存到 `build/tools`。`packaging/build` 会嵌入 PE 版本信息、图标与 DPI 清单，编译内嵌前端产物的零 CGO 单文件 `SpinShareBrowser.exe`，并生成 Windows 安装包。

## 构建产物

项目版本号由根目录唯一的 `VERSION` 文件定义（当前为 `3.0.0`）。可重复的验证构建输出到 `build/qa`（或通过 `--qa --output-dir .qa/my-build` 指定目录），不会覆盖 `dist`。不带 `--qa` 的正式构建输出到 `dist`，要求 Git 工作区干净、本地与远端均无同版本标签、且 `dist` 中不存在同版本产物。

| 文件 | 内容 |
| --- | --- |
| `SpinShareBrowser-3.0.0-windows-x64-setup.exe` | Windows 安装包 |
| `SpinShareBrowser-3.0.0-windows-x64-setup.exe.sha256` | 安装包 SHA-256 校验文件 |
| `SpinShareBrowser-3.0.0-source.zip` | 确定性源码归档 |
| `SpinShareBrowser-3.0.0-build.json` | 源码、工具链、打包工具与产物哈希清单 |

QA 解包程序位于 `build/qa-work/windows/SpinShareBrowser`，正式构建位于 `build/windows/SpinShareBrowser`。

## 源码目录

| 目录 | 内容 |
| --- | --- |
| `main.go`、`internal/` | Go 1.27 核心引擎、Wails v3 原生宿主、隔离 `--login-helper` 与 `--maintenance` |
| `frontend/` | React 19 + TypeScript（严格模式）+ Vite 6 界面、Zustand 状态、Radix UI 组件与 Vitest 测试 |
| `e2e/` | 无头 Microsoft Edge Playwright 端到端界面与无障碍校验脚本 |
| `packaging/` | Go 打包工具（`packaging/build`）与 Inno Setup 脚本（`packaging/windows.iss`） |
| `scripts/` | 私有桌面安装器 Cancel/Retry 回归与托管 runner 安装升级冒烟测试 |
| `assets/` | 应用图标与美术资源署名 |
| `licenses/` | 第三方许可声明与 WebView2 运行时许可 |
| `docs/` | 架构规范、构建文档与隔离示例截图 |

## 离线与端到端检查

以下测试均在隔离环境与模拟数据下运行，不向 SpinShare 发起外部请求：

```powershell
# Go 单元测试（具备 MinGW gcc 时可加 CGO_ENABLED=1 与 -race）
go test -count=1 ./...

# 前端类型检查、Vitest 集成测试与生产构建
Set-Location frontend; npm run typecheck; npm test; npm run build; Set-Location ..

# 无头 Edge 端到端校验（4 档视口 × 中英双语 + 完整交互）
node e2e/verify_ui.mjs

# 私有非输入桌面 Inno Setup 取消/重试回归（需先完成 QA 构建）
python scripts/installer_cancel_smoke.py --compiler build/tools/inno-7.1.0/ISCC.exe --prove-regression
```

## 正式发布验证（CI）

发布前手动触发 `.github/workflows/verify.yml` 并开启 `installer_smoke`。全新的托管 `windows-2022` runner 会执行 Go `-race` 测试、Vitest、无头 Edge E2E、私有桌面 Cancel/Retry 回归，并在全新环境运行 `scripts/windows_smoke.py` 验证全新安装与从当前最新公开版本原地覆盖升级（核验旧 `_internal\` 清理、设置保留、原生 WebView2 窗口控制与卸载保留谱面）。

工作流全部通过后，直接发布其产出的 `windows-candidate` 制品并核对公开附件的 SHA-256，校验无误后再清理旧版 Release 与版本标签（保留完整 Git 提交历史）。
