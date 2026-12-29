> **维护中的 Fork：** [主文档](README.md) 是当前配置、CLI、安全和发布流程的详细参考。

<div align="center">

**[English](README.md) · [Русский](README.ru.md) · [فارسی](README.fa.md) · 中文**

# regionhop

**单台 Linux 服务器上的多地区 Psiphon 隧道管理器。**
Web 面板 + SSH 命令行。原生 SOCKS5 和 HTTP，默认仅本机可访问。

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![Go](https://img.shields.io/badge/panel-Go-00ADD8)](panel)
[![Platform](https://img.shields.io/badge/platform-Debian%2FUbuntu%2FFedora%2FArch%20(systemd)-informational)](install.sh)
[![Release](https://img.shields.io/github/v/release/ach1992/regionhop)](https://github.com/ach1992/regionhop/releases/latest)

</div>

---

添加或编辑位置时可选 Psiphon（默认）或 WARP。WARP 初始连接支持 Psiphon、WireGuard、SOCKS5、HTTP 和 Xray。可在设置中为同一账户配置连接组。默认关闭 Psiphon 故障回退。[安装和恢复说明](docs/WARP.md)

WARP 会使用新连接复查故障，并为每个已验证的出口单独缓存 DNS。[详情](docs/WARP.md#reachability-and-dns)

## 目录

- [功能介绍](#功能介绍)
- [环境要求](#环境要求)
- [安装](#安装)
- [添加线路前需要做的事](#添加线路前需要做的事)
- [使用方法](#使用方法)
- [可用地区](#可用地区)
- [出口地区](#出口地区)
- [Upstream](#upstream)
- [Telegram 机器人](#telegram-机器人)
- [通过 SSH 管理](#通过-ssh-管理)
- [更新](#更新)
- [目录结构](#目录结构)
- [安全模型](#安全模型)
- [卸载](#卸载)
- [许可证](#许可证)

## 功能介绍

regionhop 在一台服务器上运行多个
[`psiphon-tunnel-core`](https://github.com/psiphon-labs/psiphon-tunnel-core)
实例，每个实例配置为从不同的 Psiphon 地区出口。每个实例支持 SOCKS5（TCP 及上游支持时的 UDP）、HTTP
或两者。默认仅本机访问，Allowlist 和 Public Access 需显式设置。一个
用 Go 编写的轻量 Web 面板可以添加、删除、启动/停止各条线路、查看日志，
并实时查看哪条线路真正连接成功；同样的操作也可以通过 SSH 用 `psictl`
命令完成。

- 🌍 **一台服务器多地区** — 想开多少条线路都行，每条都运行在独立的 systemd 服务中
- 🔒 **访问策略** — 每条线路可配置监听接口、IP/CIDR 白名单和可选认证，由原生监听器及仅针对受管理端口的防火墙规则执行
- 🖥 **Web 面板** — 密码使用 bcrypt 哈希存储、签名会话 Cookie、登录失败次数超限自动锁定、安装时随机分配监听端口
- 📡 **真实连接状态** — 面板依据隧道自身发出的通知区分 *connecting*（连接中）与 *active*（已连接），连接成功后还会显示出口地区和对应国旗
- 🔀 **上游代理** — 在本机网络屏蔽 Psiphon 的服务器上，让所有隧道先经过 SOCKS/HTTP 代理或 V2Ray 链接（VLESS/VMess/Trojan/Shadowsocks，由内置的 Xray 运行）——见 [Upstream](#upstream)
- 🤖 **Telegram 机器人** — 用按钮在 Telegram 里管理面板：添加线路、重启、测试、删除、获取备份
- ⌨️ **SSH 端控制** — 喜欢命令行的话可以用 `psictl list|locations|show|add|edit|start|stop|restart|remove|test|logs`
- ⚙️ **完全基于 systemd** — 每条隧道以及面板本身都是普通的 systemd 服务：`systemctl status`、`journalctl`、失败自动重启,一应俱全
- 🔄 **自我更新** — 一条命令即可拉取最新版本并重启面板；有新版本时面板会自动提示

## 环境要求

- 一台装有 systemd，并带有 `apt-get`、`dnf` 或 `pacman` 之一的服务器，可以用 root（或拥有 `sudo` 权限的用户）通过 SSH 登录。预期可在以下系统运行：Debian 11/12 及更新版本、Ubuntu 20.04/22.04/24.04 及更新版本、Fedora、Arch Linux（及 Manjaro 等衍生版）。**不支持**没有 systemd 的发行版（例如 Alpine）
- `amd64`、`arm64` 或 `armv7` 架构可走最快路径（一个预编译的整合包，完全不需要 Go）；其他架构会自动安装 Go 并从源码构建——安装流程其余部分完全相同
- 你自己的 Psiphon 部署配置（参见[添加线路前需要做的事](#添加线路前需要做的事)）

## 安装

```bash
bash <(curl -Ls https://raw.githubusercontent.com/ach1992/regionhop/master/install.sh)
```

这会打开一个交互式菜单。首次运行请选择 **1) Full setup** ——它会检测
服务器架构，从[最新版本](https://github.com/ach1992/regionhop/releases/latest)
下载一个整合包，其中已包含面板和 `psiphon-tunnel-core` 的 `ConsoleClient`
（`amd64`/`arm64`/`armv7` 无需安装 Go；其他架构会安装 Go 并从源码构建），
安装 systemd 服务及每条线路访问策略所需的防火墙规则，并引导你
设置面板管理员密码。安装结束时会打印出面板的访问地址——其中包含随机的路径
前缀（例如 `http://1.2.3.4:34521/a1b2c3d4e5f6/`），而不仅仅是随机端口。请保存
完整地址；缺少路径时面板无法打开。

**忘记地址了？** 在服务器上运行 `sudo psictl panel-url`，或打开安装菜单选择
**Show panel address**（第 11 项）。地址由 `/opt/psi-panel/panel/panel.env`
中的 `PANEL_LISTEN` 和 `PANEL_PATH_PREFIX` 组成。（`psictl panel-url` 是
shell 命令，不是在菜单里输入的内容——菜单只接受数字。）

同一条命令可以随时重新运行以再次打开菜单（重新构建核心、更换密码、查看
状态、卸载等）——它是幂等的，重复执行不会造成问题。

> 面板和 `ConsoleClient`（Psiphon 自己的隧道核心）每个版本都打包在同一个
> `regionhop-linux-<arch>.tar.gz` 中发布，支持 `amd64`、`arm64` 和 `armv7`。
> 每个 regionhop 版本都会固定它所带的 `ConsoleClient` 版本，`psictl update`
> 始终安装这个固定的整合包，而不是去拉取 Psiphon 的最新源码。

## 添加线路前需要做的事

Psiphon 需要一份由 [Psiphon Inc.](https://psiphon.ca) 作为注册合作伙伴
颁发给你的配置（`PropagationChannelId`、`SponsorId`，通常还包括
`RemoteServerListUrl`/签名公钥等）——regionhop 无法生成或获取这些内容，
也不会随程序附带。在添加第一条线路之前，请把你自己的配置以 JSON 对象的
形式粘贴到面板的 **Psiphon config** 页面（或通过安装脚本菜单中的
**Set Psiphon PropagationChannelId/SponsorId** 选项）；此后添加的每一条
线路都会自动使用这份配置。

`EgressRegion`、`LocalSocksProxyPort`、`ListenInterface` 和
`DataRootDirectory` 始终由 regionhop 自身设定，你粘贴的配置无法覆盖它们
。协议、端口、监听接口、访问策略和认证由每条线路的设置决定。

## 使用方法

打开安装结束时打印出的面板地址，登录后：

1. **Settings → Psiphon config**——粘贴一次你的部署配置
2. 展开默认折叠的 **Add location** ——选择名称、地区、SOCKS5 和/或 HTTP、自动或手动端口、访问策略和可选认证
3. 观察状态徽标从 **connecting** 变为 **active**，Flag 一列会显示 Psiphon 实际落地的地区
4. 按需进行 **Edit** / **Restart** / **Stop** / **Remove** / **Logs** 操作。修改显示名称不会改变服务标识及数据。

在 **Settings** 中展开所需设置区块。窄屏仍显示线路的地区、代理地址及操作。

**测速与智能优化：** Download 和 Upload 默认使用 Quick。Capacity 使用 1、4 或 8 个连接，预热 1.5 秒后测量 3 或 5 秒，显示平均速度和单秒峰值。等待传输确认可能需要更多时间。请求大小会根据传输耗时动态调整。更改测试选项会取消面板中正在运行的测速和 Test All 队列中的剩余任务。每个出口默认上限为 128 MiB，测试可能影响其他连接。手动测速使用当前出口。速度目标仅适用于原生 Psiphon，不影响 WARP 或其引导连接。传输失败不会被当作零速率。在 Add/Edit location 中启用 Smart Optimization，分别设置下载与上传目标及检查间隔后保存。支持单隧道及多隧道池。每次检查测量一个成员，N 个成员的一轮检查通常需要 N 个间隔。仅替换较弱成员，现有连接保持在原隧道。该功能默认关闭，目标并非限速；同地区切换服务器可能改变出口 IP。实际速度和服务商支持不作保证。详见[测速与智能优化](README.md#throughput-diagnostics-and-smart-optimization)及 [UDP/DNS/QUIC](README.md#socks5-udp-dns-and-quic)。

**Adaptive Window 与 Quality-aware Pool：** 两项独立的 Core 可选功能，默认关闭。基于被动观测调整 SSH 通道接收窗口及新连接的隧道选择；保留手动设置和 Smart Optimization。可在 Add/Edit 的高级调优中设置两项功能及请求的隧道数量（1–32，留空或填 0 继承），也可通过 `psictl` 的 JSON 管理：[操作说明](README.md#managing-it-over-ssh)。

原生 SOCKS 监听器并行协商已接受的连接，单个客户端的慢速协商不会阻塞后续客户端。这可改善高延迟路径的连接建立，但不保证持续传输速率提高。认证、访问策略和现有协商超时均保持不变，无需更改设置。

在 Add/Edit 表单的 **高级调优 → SSH 通道窗口** 中可单独设置线路的窗口大小。留空或填 0 继承全局设置（核心默认值为 4）；有效值为 1–128，单位为 32 KiB 数据包。较大的窗口可能提高下载速度，但也可能增加延迟或降低上传速度。详见[调优指南](README.md#throughput-diagnostics-and-smart-optimization)。

Adaptive Window 和 Quality-aware Pool 的效果取决于路径和负载；启用前请与默认模式比较吞吐量及延迟。

## 可用地区

以下为建议地区，也可选择 **Any (no preference)** 或自定义两字母地区代码。实际可用地区由服务提供方决定。

**欧洲 🌍**

| | 地区 | 代码 |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e6-1f1f9.svg" width="20" alt="AT"> | Austria | `AT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1ea.svg" width="20" alt="BE"> | Belgium | `BE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1ec.svg" width="20" alt="BG"> | Bulgaria | `BG` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1ff.svg" width="20" alt="CZ"> | Czechia | `CZ` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e9-1f1f0.svg" width="20" alt="DK"> | Denmark | `DK` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ea-1f1ea.svg" width="20" alt="EE"> | Estonia | `EE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1eb-1f1ee.svg" width="20" alt="FI"> | Finland | `FI` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1eb-1f1f7.svg" width="20" alt="FR"> | France | `FR` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e9-1f1ea.svg" width="20" alt="DE"> | Germany | `DE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1ea.svg" width="20" alt="IE"> | Ireland | `IE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1f9.svg" width="20" alt="IT"> | Italy | `IT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f1-1f1f9.svg" width="20" alt="LT"> | Lithuania | `LT` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f3-1f1f1.svg" width="20" alt="NL"> | Netherlands | `NL` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f3-1f1f4.svg" width="20" alt="NO"> | Norway | `NO` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f5-1f1f1.svg" width="20" alt="PL"> | Poland | `PL` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f7-1f1f4.svg" width="20" alt="RO"> | Romania | `RO` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f7-1f1f8.svg" width="20" alt="RS"> | Serbia | `RS` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ea-1f1f8.svg" width="20" alt="ES"> | Spain | `ES` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f8-1f1ea.svg" width="20" alt="SE"> | Sweden | `SE` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1ed.svg" width="20" alt="CH"> | Switzerland | `CH` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ec-1f1e7.svg" width="20" alt="GB"> | United Kingdom | `GB` |

**亚洲 🌏**

| | 地区 | 代码 |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1f3.svg" width="20" alt="IN"> | India | `IN` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ee-1f1e9.svg" width="20" alt="ID"> | Indonesia | `ID` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1ef-1f1f5.svg" width="20" alt="JP"> | Japan | `JP` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1f8-1f1ec.svg" width="20" alt="SG"> | Singapore | `SG` |

**北美洲 🌎**

| | 地区 | 代码 |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e8-1f1e6.svg" width="20" alt="CA"> | Canada | `CA` |
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1fa-1f1f8.svg" width="20" alt="US"> | United States | `US` |

**南美洲 🌎**

| | 地区 | 代码 |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e7-1f1f7.svg" width="20" alt="BR"> | Brazil | `BR` |

**大洋洲 🌏**

| | 地区 | 代码 |
|---|---|---|
| <img src="https://cdn.jsdelivr.net/gh/twitter/twemoji@14.0.2/assets/svg/1f1e6-1f1fa.svg" width="20" alt="AU"> | Australia | `AU` |

Psiphon 只能指定出口国家，不能指定具体城市。

## 出口地区

一旦某条线路显示 **active**，面板的 Flag 列就会显示 Psiphon 实际连接到
的服务器地区及对应国旗。这个信息来自 `psiphon-tunnel-core` 自身在日志中
发出的 `ConnectedServerRegion` 通知——不发起任何外部请求，不涉及任何第
三方服务。

## Upstream

如果服务器自身的网络屏蔽或限速 Psiphon，可以在 **Settings → Upstream** 中设置上游。设置后每条线路都会先经过它再连接 Psiphon，正在运行的线路会被重启以应用变更：

- **SOCKS / HTTP 代理** — 形如 `socks5://127.0.0.1:1080` 或 `http://user:pass@host:3128` 的地址（交给 Psiphon 自带的 `UpstreamProxyUrl`）。
- **V2Ray** — 粘贴 `vless://`、`vmess://`、`trojan://` 或 `ss://` 链接，或 Xray 出站 JSON。regionhop 用内置的 Xray（`regionhop-upstream.service`）运行它，SOCKS 入口仅监听 `127.0.0.1:18999`，并在应用前用 `xray run -test` 检查配置。

## Telegram 机器人

用按钮在 Telegram 里管理面板。

1. 在 Telegram 中找到 **@BotFather**，创建机器人并复制它的 **令牌（token）**。
2. 查出你自己的 **数字 ID**：打开新机器人并发送 `/start`，它会回复你的数字（`@name` 这样的用户名不行）。
3. 在面板中打开 **Settings → Telegram bot**，勾选启用，粘贴令牌和你的 ID（多个管理员用逗号分隔），然后保存。面板会从 Telegram 读取机器人名称并显示，同时给每位管理员发一条问候消息。如果某位管理员还没打开过机器人，请先在里面点 **Start**。

机器人里可以做的事：

- **菜单**（`/menu`）：📋 线路、➕ 添加线路、🔄 全部重启、💾 备份、帮助。
- **线路**：每条线路及其状态和出口国家。点某条线路打开它的卡片：🔄 *换新 IP*、🧪 *测试*（延迟和出口 IP）、🔎 *Google*（该 IP 能否访问 Google/Gemini）、⏹ *停止* / ▶ *启动*、🗑 *删除*。卡片会原地更新。
- **添加线路**：用按钮选国家并确认。线路名取自国家代码（`gb`、`gb-2`……）。
- **备份**：`/backup` 发送与 *Settings → Backup* 相同的 JSON 文件。
### 命令

| 命令 | 作用 |
|---|---|
| `/menu` | 主菜单 |
| `/list` | 线路及其状态 |
| `/add` | 用按钮选择国家并添加线路 |
| `/add <name> <REGION>` | 用自定义名称添加，例如 `/add uk GB` |
| `/restart <name>` | 重启线路（换新 IP） |
| `/on <name>  ·  /stop <name>` | 启动或停止线路 |
| `/test <name>` | 延迟和出口 IP |
| `/google <name>` | 该 IP 能否访问 Google/Gemini |
| `/remove <name>` | 删除线路（需确认） |
| `/regions` | 地区代码列表 |
| `/backup` | 发送备份文件 |
| `/help` | 帮助 |

只有你在面板里填写的 ID，并且只能在与机器人的私聊中，才能使用它；其他人只会被告知他们自己的 ID。重启后旧消息会被忽略，删除线路和“全部重启”都需要确认。面板只需能访问 `api.telegram.org`（使用 polling，不需要 webhook 或开放端口）。令牌保存在 `/opt/psi-panel/data/telegram.json`（权限 0600），不会再次显示。注意：通过 Telegram 发送的备份包含你的 Psiphon 配置，请只添加你信任的管理员。

## 通过 SSH 管理

创建、编辑、查看和删除线路以及 JSON 格式见[当前 CLI 文档](README.md#managing-it-over-ssh)。

```bash
psictl list                 # 列出所有线路对应的 systemd 服务
psictl start de-1           # 启用并启动某条线路
psictl stop de-1
psictl restart de-1
psictl test de-1 download   # 测量下载速度，也支持 upload 和 aggregate
psictl logs de-1            # 最近 200 行日志
psictl panel-url             # 再次显示面板地址（需 root 权限）
psictl panel-restart
psictl panel-logs
psictl check-update          # 比较当前版本与 GitHub 最新版本
psictl update                # 将已安装版本更新到最新的已验证发布版本
```

## 更新

面板每小时检查新发布版本，有更新时显示 **Update now**。即时检查可运行 `psictl check-update`。Update now 通过严格限定的 NOPASSWD `sudoers` 规则运行固定的、归 root 所有的更新脚本，而非开放 shell。

通过 SSH 更新：

```bash
psictl update
```

未安装 `psictl` 时：

```bash
bash <(curl -Ls https://raw.githubusercontent.com/ach1992/regionhop/master/install.sh) update
```

更新、Full setup 和 **Reinstall/rebuild core + panel** 仅使用 Fork 已发布并通过验证的版本。本地 checkout 存在改动时会拒绝替换，不覆盖文件。面板、ConsoleClient、Xray 与版本元数据一同替换；已运行的线路进程在重启前继续使用旧核心。二进制更新不会替换线路数据。发布验证、失败恢复和更新结果查询的详细说明见[主文档](README.md#updating)。

## 目录结构

| 路径 | 作用 |
|---|---|
| `install.sh` | 交互式安装脚本/菜单，可安全地重复运行 |
| `panel/` | Go 编写的 Web 面板（鉴权、仪表盘、设置） |
| `systemd/psi-tunnel@.service` | systemd 服务模板，为每个地区实例化为 `psi-tunnel@<name>` |
| `systemd/psi-panel.service` | 面板自身的 systemd 服务 |

在服务器上，所有内容都存放在 `/opt/psi-panel/` 下：

```
/opt/psi-panel/
├── core/aether              # RegionHop WARP
├── core/xray                # Xray
├── core/ConsoleClient       # 已构建的 Psiphon tunnel-core 二进制文件
├── configs/<name>.json      # 每条线路生成的 Psiphon 配置
├── data/<name>/             # 每条线路对应的 Psiphon 数据目录
├── data/tunnels.json        # 面板维护的线路清单
├── panel/psi-panel          # 面板二进制文件（下载或本地构建）
├── panel/extra-config.json  # 你粘贴的 Psiphon 部署配置
└── VERSION                  # 当前已安装的 regionhop 版本号
```

## 安全模型

- 默认仅本机访问。每条线路可显式设置 Allowlist 或 Public Access；无认证的公开访问需要显式确认。
- SOCKS5 支持 TCP 及 UDP ASSOCIATE（包括 DNS 和 QUIC），通过可用的 Psiphon 原生 UDP 通道转发；若服务器不支持 UDP，TCP 仍可使用。HTTP 仅转发 TCP。[配置及传输限制](README.md#socks5-udp-dns-and-quic)。
- IPv4/IPv6 防火墙规则只管理相应端口，不绕过主机防火墙策略。诊断在发送代理凭据前验证服务和连接的归属。
- SOCKS5/HTTP 凭据本身不提供传输加密。远程连接建议使用可信网络、白名单和认证。含凭据的配置和备份必须作为秘密妥善保管。
- 面板以非特权用户 `psipanel` 运行，只能通过严格限定的 sudoers 执行指定管理操作。远程访问面板时请使用 HTTPS 或 SSH 隧道。

当前详细说明见[主文档的安全模型](README.md#security-model)。

## 卸载

重新运行安装脚本并选择 **Uninstall everything**——它会停止并删除所有
服务、删除 `/opt/psi-panel`、移除 `psictl` 辅助命令、sudoers 规则，以及
`psipanel` 系统用户。

## 许可证

[MIT](LICENSE)；Psiphon Core 使用 GPL-3.0。相应源码随[发布版本](https://github.com/ach1992/regionhop/releases)提供。
