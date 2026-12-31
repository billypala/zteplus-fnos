# ZTEPlus for fnOS（非官方 FPK 打包）

把 [MiohalationM/zteplus](https://github.com/MiohalationM/zteplus)（Go 零依赖的 ZTE 路由器 Web 控制台）打包为飞牛 fnOS 可安装的 `.fpk` 应用，并由 GitHub Actions 跟随上游 `main` 自动构建、发布到本仓库 Releases。

- 本仓库是上游的 fork：`fnos/`、`.github/workflows/fnos-fpk.yml`、`.fnos-build-state.json` 为 fnOS 打包层，**不改动上游任何源码文件**，便于自动合并上游更新。
- 仅提供 `linux/amd64`（x86_64）二进制；应用为上游控制台本体，依赖路由器端的插件、硬件调优、DNS 接管等功能仍需在受支持的中兴路由器上运行原版。

![fnOS 上首次打开 ZTEPlus](screenshots/zteplus-fnos-j3455-setup.png)

## 安装

1. 从 [Releases](https://github.com/billypala/zteplus-fnos/releases) 下载最新 `zteplus.fpk`，并用同页的 `SHA256SUMS.txt` 校验。
2. 在 fnOS「应用中心 → 手动安装」上传 `zteplus.fpk`。
3. 安装包使用开发者自签名证书（`fnOS Development`），App Center 校验时会显示证书不受信任并给出指纹，需确认指纹后才继续安装。
4. 安装完成后桌面出现 **ZTEPlus** 图标，点击后在新标签打开 `http://<NAS>:9099/`；首次访问先设置面板管理员密码（至少 8 位）。

应用信息：

| 项目 | 值 |
| --- | --- |
| appname / 显示名 | `zteplus` / `ZTEPlus` |
| 入口 | URL 型，`http`，端口 `9099`，路径 `/` |
| 运行用户 | `zteplus`（run-as package） |
| 数据目录 | `${TRIM_PKGVAR}/data`（`-data-dir`） |
| 运行目录 | `${TRIM_PKGVAR}/run`（`-runtime-dir`） |
| 启动参数 | `-listen 0.0.0.0:9099 -no-clock-write`（不写入 NAS 系统时钟） |
| 最低系统 | `os_min_version=1.2.0`，x86 |

## 自动打包发布机制

`.github/workflows/fnos-fpk.yml` 有两种触发方式：

- **定时**：每 3 小时（UTC `:17`）检查一次上游 `main`。
- **手动**：Actions → `fnOS FPK` → Run workflow；勾选 `force` 可在上游 SHA 未变时强制重打包并覆盖 Release 资产。

每次运行：

1. `git fetch` 上游 `main`，取最新提交 SHA；版本号从上游 `docs/versions/v*.md` 中取最高 semver。
2. 与 `.fnos-build-state.json` 的 `upstream_sha` 比较：相同且对应 Release 已存在则跳过；否则继续。
3. `git merge upstream/main` 合并上游更新，推到本仓库 `main`。
4. 用 `actions/setup-go`（版本取自 `src/zteplus/go.mod`）编译 `linux/amd64` 静态二进制；下载官方 Linux 版 `fnpack 1.3.4`；用仓库 Secrets `FNOS_DEV_KEY_B64` / `FNOS_DEV_CRT_B64` 还原开发者证书并签名。
5. 执行 `python3 fnos/build.py --version <ver> --upstream-sha <sha>`，生成 `dist/zteplus.fpk`、`dist/SHA256SUMS.txt`、`dist/build-meta.json`。
6. 创建/更新 Release，标签 `fnos-v<版本>-<上游SHA前7位>`，资产为上述三个文件；版本号变化或上游提交变化都会生成新标签。
7. 回写 `.fnos-build-state.json` 并提交推送。

说明：

- 上游自带的 5 个工作流（CI、Release、Mirror Sync、Pages、Release dry run）在本 fork 内已通过 API 手动禁用，避免合并上游后误触发；合并后 GitHub 可能识别上游新增的工作流，需保持禁用。
- 工作流使用 `GITHUB_TOKEN` 推送，不会再次触发自身；定时任务若长期无活动可能被 GitHub 自动停用，收到通知后重新启用即可。
- 仓库 Secrets 需要两项：`FNOS_DEV_KEY_B64`（`developer.key` 的 base64，单行）、`FNOS_DEV_CRT_B64`（`developer.crt` 的 base64，单行）。

## 本地构建

依赖：Python 3、Go（`src/zteplus/go.mod` 声明 1.26.0 / toolchain go1.26.12）、`fnpack 1.3.4`。默认使用 `fnpack` 已导入的开发者证书，也可用环境变量显式指定。

```bash
# Linux / macOS
FNPACK_BIN=fnpack \
FNPACK_KEY="$HOME/.config/fnpack/certificates/developer.key" \
FNPACK_CERT="$HOME/.config/fnpack/certificates/developer.crt" \
python3 fnos/build.py

# 只验证打包流程、复用模板内已有二进制（调试用）
python3 fnos/build.py --skip-go
```

Windows（PowerShell）可设 `GO_BIN`、`FNPACK_BIN`、`FNPACK_KEY`、`FNPACK_CERT` 后运行 `python fnos\build.py`；证书默认位于 `%APPDATA%\fnpack\certificates\`。

可选参数：`--version`（默认自动探测）、`--upstream-sha`（写入构建元数据及二进制 `main.buildCommit`）、`--out-dir`（默认 `dist/`）。

## 目录结构

```text
fnos/
├── build.py                 # 编译 Go + 渲染模板 + fnpack 打包 + 生成校验和/元数据
├── scripts/
│   ├── make_icons.py        # 由上游 web/src/mark.svg 复刻生成 fnOS 图标
│   └── smoke-ui.js          # Playwright 无头冒烟测试（真实页面打开后检查关键元素）
├── screenshots/             # 真机实测截图
└── template/                # fnOS 工程模板（{{VERSION}} 等占位符由 build.py 渲染）
    ├── manifest
    ├── ICON.PNG / ICON_256.PNG
    ├── app/ui/config        # URL 型桌面入口（port 9099）
    ├── app/ui/images/       # 64/128/256 图标
    ├── config/privilege     # 运行用户/组 zteplus，run-as package
    ├── config/resource      # data-share: zteplus/data
    └── cmd/                 # main 及 install/config/uninstall/upgrade 生命周期脚本
```

`fnos/template/cmd/main` 要点：`chmod 755` 兜底可执行位；`HOME` 指向包主目录；`status` 以 PID 文件判断；`stop` 先 TERM 等待 10 秒再 KILL；`upgrade_*` 会先停旧进程。

## 已验证环境

- fnOS 1.2.1202（x86_64，J3455）：本地构建的 `zteplus.fpk` 安装成功，应用状态 `running`，`http://<NAS>:9099/` 返回 200，`/api/v1/auth/state` 返回 `setup_required=true`、版本 `v2.4.3-fnos`；应用中心停止/启动后端口与接口恢复正常；Edge 无头冒烟测试无控制台错误、无失败请求。
- GitHub Actions 首次运行（手动触发，fork 基线 `f43c85e`）：检测到上游新提交（`3077c31` 等 3 个提交）→ 自动合并 → Go 1.26.0 + fnpack 1.3.4 打包并签名 → 发布 Release `fnos-v2.4.3-3077c31`（`zteplus.fpk` SHA-256 `efc4da9fa8e7949871708821b490d73af3bdf714027510241914001b54eb5258`）→ 回写状态文件。
- 该 Release 产物下载后哈希与 `SHA256SUMS.txt` 一致；卸载旧包后用 CI 产物全新安装到 fnOS 成功：应用 `running`、端口 9099 可访问、登录页浏览器无头冒烟通过（无 console 错误 / 失败请求）、应用中心停止与启动均正常。
- 上游未变化时再次触发：检测步骤判定「上游无新提交且 Release 已存在」，跳过合并/构建/发布，未产生新提交或 Release。
- fork 的定时任务默认处于关闭状态：本仓库已通过 API 显式启用（`PUT /actions/workflows/{id}/enable`）；若 GitHub 后续因 fork 或 60 天无活动自动停用，需在 Actions 页面或 API 重新启用。
