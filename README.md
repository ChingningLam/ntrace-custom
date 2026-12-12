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

### 1. ImmortalWrt 一键安装

SSH 登录 ImmortalWrt（确保已安装 `curl`，未安装可执行 `opkg update && opkg install curl`），填入你自己的 `API_URL` 和 `API_KEY` 直接运行：

```sh
curl -fsSL https://raw.githubusercontent.com/ChingningLam/ntrace-custom/main/scripts/install.sh \
  | API_URL="https://你的接口地址" API_KEY="你的密钥" sh
```

脚本会自动完成：
- 下载 `flavor_tiny + UPX` 压缩版 `aarch64` 静态二进制（约 3.5 MB）并校验 SHA256；
- 创建智能 `/usr/bin/nt` 入口（自动识别 ImmortalWrt 物理 WAN 口并绕过代理 TUN）与 `/usr/bin/nt-update` 更新命令；
- 写入仅 root 可读（`chmod 600`）的 `/etc/nexttrace.conf`；
- 自动加入 `/etc/sysupgrade.conf`，保留配置刷机不丢。

---

### 2. 日常使用与更新

```sh
# 简写命令（自动绕过代理 TUN，自动适配 Mac / iPad / 手机竖屏宽度）
nt 1.1.1.1

# 如需手动指定出口网卡或禁用自动绕过，可在 /etc/nexttrace.conf 中添加：
# DEV=pppoe-wan   或   DEV=none

# 随时临时切换其他数据源
nt -d ipinfo 1.1.1.1
nt -d disable-geoip 1.1.1.1

# 一键检查并更新到上游最新版（不会覆盖 /etc/nexttrace.conf）
nt-update
```

> 可在 ImmortalWrt 后台「系统 -> 计划任务」里添加 `30 4 * * 1 /usr/bin/nt-update >/dev/null 2>&1` 实现每周自动更新。
