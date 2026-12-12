# ntrace-custom

基于 [`nxtrace/NTrace-core`](https://github.com/nxtrace/NTrace-core) 的轻量 Overlay 构建仓库，专为 **ImmortalWrt (`aarch64`)** 静态编译并内置自定义 GeoIP API 支持。

- **零敏感信息上云**：仓库代码与编译产物中均不包含真实 `API_URL` 与 `API_KEY`，所有凭证仅保存在路由器本地 `/etc/nexttrace.conf`（`chmod 600`）。
- **多终端自适应排版**：在手机、平板、Mac 上统一只敲 `nt <ip>`，程序自动检测 SSH 终端宽度——宽屏保持原版横向对齐，窄屏（如手机竖屏 `< 85` 列）自动切换紧凑卡片排版，不折行不错位。
- **全自动同步上游**：GitHub Actions 每天自动检查上游新 Release，自动拉取源码 -> 注入补丁 -> 运行单测 -> 交叉编译 `linux/arm64` 静态二进制 -> 发布 Release。
- **兼容 ImmortalWrt**：纯 POSIX `sh` 脚本，自动配置 `nt` 简写命令、`nt-update` 一键更新与 `/etc/sysupgrade.conf` 刷机保留。

---

## 目录结构

```text
.
├── .github/workflows/sync-and-release.yml  # 自动同步上游并编译发布 Release
├── overlay/
│   ├── ipgeo/
│   │   ├── custom_api.go                   # 自定义 GeoIP API 实现（默认数据源）
│   │   └── custom_api_test.go              # GeoIP 单元测试
│   └── printer/
│       ├── adaptive_realtime.go            # SSH 窄屏自适应紧凑排版
│       └── adaptive_realtime_test.go       # 排版单元测试
└── scripts/
    ├── apply_patch.py                      # 将 overlay 精准注入上游源码
    └── install.sh                          # ImmortalWrt 首次安装 & nt-update 更新脚本
```

---

## 快速上手

### 1. 首次触发构建

推送完成后，进入仓库 **Actions -> Sync Upstream & Build Release -> Run workflow** 手动触发首次构建（约 1 分钟即可生成最新 `linux/arm64` Release）。

---

### 2. 创建最小权限的只读 Token

GitHub：`Settings` -> `Developer settings` -> `Personal access tokens` -> `Fine-grained tokens` -> `Generate new token`：
- **Repository access**：`Only select repositories` -> 仅勾选 `ntrace-custom`
- **Permissions**：仅把 `Contents` 设为 **Read-only**

---

### 3. ImmortalWrt 首次安装

SSH 登录 ImmortalWrt（确保已安装 `curl`，未安装可执行 `opkg update && opkg install curl`），运行：

```sh
curl -fsSL \
  -H "Authorization: Bearer 你的只读Token" \
  -H "Accept: application/vnd.github.raw" \
  "https://api.github.com/repos/ChingningLam/ntrace-custom/contents/scripts/install.sh" \
  | GITHUB_REPO="ChingningLam/ntrace-custom" GITHUB_TOKEN="你的只读Token" sh
```

然后编辑路由器本地配置文件 `/etc/nexttrace.conf`（权限已自动设为 `600`），填入你自己的 `API_URL` 和 `API_KEY`：

```ini
API_URL=https://你的接口地址
API_KEY=你的密钥

GITHUB_REPO=ChingningLam/ntrace-custom
GITHUB_TOKEN=你的只读Token
```

---

### 4. 日常使用与更新

```sh
# 简写命令（安装时自动创建 /usr/bin/nt -> /usr/bin/nexttrace 软链接）
nt 1.1.1.1

# 完整命令同样可用，且支持随时临时切换其他数据源
nt -d ipinfo 1.1.1.1
nt -d disable-geoip 1.1.1.1

# 一键检查并更新到上游最新版（保留 /etc/nexttrace.conf）
nt-update
```

> 可在 ImmortalWrt 后台「系统 -> 计划任务」里添加 `30 4 * * 1 /usr/bin/nt-update >/dev/null 2>&1` 实现每周自动更新。
