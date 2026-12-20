<div align="center">

<img src="./docs/assets/logo.svg" alt="KitAtlas logo" width="84" height="84" />

# KitAtlas

**让 AI 装过的所有东西，从此都有一本清清楚楚的账。**

*专为 AI 编程助手（**Antigravity**、**Claude Code**、**Codex CLI**、**Cursor**）打造的本地优先单文件 Go 资产图谱与安装管家。*  
*无感知静默记录 · 跨客户端一键同步 · 跨机零密钥迁移 · 路径漂移自愈 · 活跃度与闲置分析 · 一键彻底卸载 · 超低 Token 跨会话共享安装台账。*

[![CI](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml/badge.svg)](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/SuperWeili/kitatlas?color=3b82f6)](https://github.com/SuperWeili/kitatlas/releases)
[![npm](https://img.shields.io/npm/v/kitatlas?color=cb3837&logo=npm)](https://www.npmjs.com/package/kitatlas)
[![Go](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Zero Secrets](https://img.shields.io/badge/Security-100%25%20Zero--Secret-10b981)](#安全与隐私承诺)

[English](./README.md) | **简体中文** | [更新日志](./CHANGELOG.md)

</div>

<br />

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/dashboard-dark.png" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/dashboard-light.png" />
    <img src="./docs/assets/dashboard-light.png" alt="KitAtlas 概览看板" width="940" />
  </picture>
</p>

---

## 为什么做 KitAtlas？

如果你每天都在用 AI 编程助手，电脑很快就会变成一团糊涂账：

- **装完就忘在哪**：让 AI 装了一堆软件、CLI 工具、运行时、MCP、Skill 和插件，分散在 `C:\`、`D:\`、`~/.gemini`、`~/.claude`、`~/.codex`、`~/.cursor` 里——过两周人忘了放哪、怎么启动，AI 也忘了。
- **每次换对话都在白烧 Token**：切了新目录、开了新对话，或者从 Antigravity 换到 Codex / Cursor，AI 不知道电脑里已经装过某个工具，只能全局瞎翻（白耗 `1,500–5,000+` Token），甚至干脆给你重装一遍。
- **想清理时不敢删、删不干净**：绿色软件、运行中进程、桌面快捷方式、自启项、`PATH` 环境变量、还有闲置却天天吃上下文 Token 的 MCP 服务，手动打理非常痛苦。

**KitAtlas 用一个纯 Go 原生单文件二进制（`~9 MB`、`< 50 ms` 冷启秒开看板、`~15 MB` 闲置内存、零 `node_modules`、零数据库、零联网遥测）一次性闭环解决这些问题：**

---

## 核心能力

### 1. 真·无感知自动记录（`~50 ms`，零额外 AI 回合）
当 AI 在对话中执行安装命令（`winget`、`scoop`、`choco`、`brew`、`npm/pnpm/bun -g`、`pipx`、`uv tool`、`go install`、`cargo install`、`msiexec`、`setup.exe`、压缩包解压、直下 `.exe` 到持久目录，或 MCP / Skill / 插件安装），`PostToolUse` 钩子会在毫秒内自动解析真实入口文件与安装根目录（Windows 下自动联动原生卸载注册表识别 GUI/MSI 安装包）、脱敏原始命令并直接写入 `registry.json`——**不打断对话、不额外耗费 AI 回合、绝不漏记**。
- **防降级与参数防呆**：自动捕获绝不覆写已有完整档案的名称、简介与首次安装时间；严格忽略项目内局部依赖（`npm install`、`pip install -r`、`go get`、`cargo build`）；`kitatlas add` 自动拦截未加引号导致空格截断的残缺路径。
- 可通过面板「监控目录」把 `D:\Tools` 等绿色软件目录加入自动发现，自动过滤 `unins*.exe` 等卸载程序噪声。

### 2. 全画布 Studio 看板 + Antigravity 官方左侧栏 MCP App（`< 50 ms` 秒开）
- **一屏掌控全景**：macOS 风格交互式 **存储全景条**（支持 `按盘符/按磁盘` 与 `按类别` 切换、悬停联动高亮与点击下钻）、精简 3 栏摘要、**硬盘占用 Top 5**（`C:` 盘暖琥珀色预警、`D:/E:` 盘蓝色）、最近安装时间线（**24 小时 `新装` 标签** + 精确悬停时间）、强实证 AI 客户端接入状态与目录分布筛选。
- **看板内档案编辑 & 路径漂移自愈**：支持在「软件与工具」页直接 **`+ 登记软件`** 与 **`编辑档案`**（自动展开 `~/` 与敏感信息脱敏）；遇到软件就地升级导致版本目录变更（如 `134.0.1.0` → `135.0.1.0`），失效行直接呈现 **`一键修复路径`**，健康机器零额外开销。
- **零魔改官方接入 Antigravity 左侧栏**：基于官方 **SEP-1865 MCP App** 协议（`kitatlas mcp --ui-only`），直接常驻 Antigravity 左侧栏（`global`）与右侧栏（`aux_pane`），仅占 **~35 模型 Token**，自动同步宿主浅色/深色主题，并在 AI 装完新软件后通过 `< 0.2 ms` 文件指纹热同步自动浮现。
- **极致原生性能与零硬件负担**：Windows 端采用原生 Win32 API（`kernel32.dll` 进程枚举 `~13 ms` + `advapi32.dll` 注册表读取 `~18 ms`，零 PowerShell 拉起）、持久化 `sizecache.json` 缓存 + 后台低载刷新、MCP 并发分发不阻塞渲染、常驻内存仅 **`~15–17 MB`**、隐藏/切走时 **`0%` CPU 与磁盘占用**。
- **独立浏览器随时打开**：运行 `kitatlas ui` 即可在本机 `127.0.0.1` 打开完全一致的零构建内嵌单页看板（预压缩 `gzip <= 64 KB`、`ETag` 缓存、零外部 CDN、零原生弹窗、临时会话令牌）。
- **高频直达操作**：一键启动 / 停止进程、打开本地 Web 界面、在目录打开终端、打开所在目录、展开「安装回执」复制启动命令、`Ctrl+K` / `⌘K` 键盘导航全局秒搜。

### 3. Geek 级一键多步彻底卸载 + 环境变量安全回滚
绝不是只把单个 `.exe` 扔进回收站了事。点击 **卸载** 后自动扫描并按安全顺序分步勾选清理：
1. 精准终止安装根目录内的运行中进程
2. 优先调用经路径核验的官方卸载程序（自动识别本地 `unins*.exe` 与 Windows 卸载注册表）或对应包管理器
3. 将**整个安装根目录**移入系统回收站（可随时还原；严格拦截系统目录与 `D:\Tools` / `D:\nvm` 等共享父目录防误删）
4. 清理桌面与开始菜单 `.lnk` 快捷方式、`HKCU\...\Run` 开机自启项
5. 清理关联用户 `PATH` 片段与工具环境变量——并在「卸载与回滚」弹窗提供**一键增量还原环境变量**（只补回缺失项，绝不覆盖后续新增配置）
6. 可选清理 `%APPDATA%` / `%LOCALAPPDATA%` 数据目录（**默认不勾选**，防止误删个人数据）

<details>
<summary><b>展开查看：多步彻底卸载清单、MCP 原地启停 & 跨端一键同步</b></summary>

<br />

<p align="center">
  <img src="./docs/assets/deep-uninstall.png" alt="多步彻底卸载清单预览" width="760" />
</p>

<p align="center">
  <img src="./docs/assets/mcp-toggle.png" alt="MCP 原地启停管理" width="760" />
</p>

<p align="center">
  <img src="./docs/assets/cross-harness-sync.png" alt="跨端一键同步 Skill 与 MCP" width="760" />
</p>

</details>

### 4. MCP 原地一键启用 / 停用（零密钥拷贝）
暂时不用的 MCP 服务可以直接在面板一键 **停用** 以节省上下文 Token，无需删配置、不怕参数丢失。KitAtlas 在原配置文件中原地切换 `"disabled": true`（JSON：Antigravity / Claude / Cursor）或 `enabled = false`（TOML：Codex），自动生成 `.kitatlas.bak` 备份，**原文件里的密钥绝不离开原文件**。

### 5. 活跃度与闲置分析看板（`kitatlas usage`）
一眼看清装过的所有 Skill、MCP、插件与 CLI 工具的真实使用频次，精准识别长期闲置与上下文 Token 浪费：
- **多子 Agent 并发安全 & 严格隐私**：增量解析本机 Antigravity / Claude Code / Codex 对话日志与每会话独立 Hook 分片，仅保存匿名计数（绝不存储对话内容、命令参数或密钥）。
- **专属「活跃分析」看板**：多时间窗口筛选（近 3/7/14/30 天未用、从未调用、可更新）、高频使用 Top 6、高开销闲置清单，以及**一键批量原地停用闲置 MCP**。

### 6. 上游更新中心（`kitatlas check-updates`）
主动感知 GitHub Skills（`.skill-lock.json`）、Git 仓库、全局 `npm` 包与插件的上游新版本，告别长期使用过期工具：
- **默认零后台联网 & 极致省配额**：默认按需手动检查（可在设置开启每 24 小时自动检查），同仓库单次 Git Trees 批量比对 + `ETag`（`304` 零额度）缓存 + 内存复用 `gh auth token`（5,000 次/小时）。
- **精炼功能亮点 + 并发安全更新**：只展示人类可读的更新要点（无杂乱代码 diff），6 协程并发下载配实时进度条，暂存目录严格隔离在 `$KITATLAS_HOME/tmp/`，原地零空白同步并自动保留 **7 天滚动回滚备份**。

### 7. 跨端一键同步（`kitatlas sync`）与跨机零密钥迁移（`kitatlas export|diff|apply`）
- **跨 AI 客户端一键同步**：在 `Antigravity`、`Codex CLI`、`Claude Code`、`Cursor` 之间一键直接拷贝用户 Skills（暂存隔离在 `$KITATLAS_HOME/tmp/`、自动跳过内置与 KitAtlas 自身技能、覆盖前备份至 `$KITATLAS_HOME/backups/sync/`），并在内存中无损互转 `stdio` / `HTTP` MCP 配置（JSON ↔ Codex TOML，默认本机内存直转绝不落盘到 KitAtlas 存储，同时支持「仅同步结构」占位符模式）。
- **跨机零密钥环境迁移（`kitatlas.bundle.yaml`）**：导出 100% 脱敏的可移植环境清单（支持过滤长期闲置与分类、自动解析 `.skill-lock.json` / `.git/config` 仓库源与 Windows ↔ macOS 规范包名映射）。在新设备导入后一键差量比对，既支持严格包管理器白名单确定性补齐与 MCP 占位符写入，也支持一键复制结构化 **Agent 补齐指令**。
- **路径漂移智能自愈（`kitatlas heal`）**：三级探测自动识别软件升级后的同父目录新版路径（如 `134.0.1.0` → `135.0.1.0`）、Windows 卸载注册表新目录、macOS `.app` 应用包及 `PATH` 迁移路径，支持人工确认后一键更新档案，无失效项时零开销。

### 8. 跨会话 / 跨 AI 工具超低 Token 检索（`~65 tokens`）
```bash
$ kitatlas find "jdk java" --ai
{"q":"jdk java","hits":[{"id":"local:runtime:java-17-jdk-17.0.12","kind":"runtime","path":"D:\\jdk17\\jdk-17.0.12","usage":"Set JAVA_HOME=D:\\jdk17\\jdk-17.0.12; run bin\\java.exe -version","summary":"Fixed local JDK 17 runtime for Maven/Gradle builds","env":["JAVA_HOME"],"ok":true}],"total":1}
```

| 方案 | 每轮闲置开销 | 查工具单次开销 | 跨 AI 工具共享 |
| :--- | :--- | :--- | :--- |
| 不建索引（让 AI 盲翻硬盘） | `0` | `1,500–5,000+` tokens | 无（经常重复安装） |
| 把整机列表塞进全局 Rules | `2,000–5,000+` tokens | `0`（每轮白扣） | 严重挤压上下文 |
| **KitAtlas（`SKILL.md` + `find --ai` + Hook）** | **`~60` tokens** | **`~65–200` tokens** | **4 大 AI 客户端共用同一份本地档案** |

---

## 安装与卸载

**环境要求**：单文件原生 Go 二进制，**无需 Node.js、无需管理员权限、零运行时依赖**（完整支持 Windows / macOS / Linux `amd64` & `arm64`）。若接入 Antigravity，请先安装并启动过一次客户端。

### 方式一：发给 Agent 自动安装（推荐）

直接把下面这段提示复制发给 **Antigravity**、**Claude Code**、**Codex CLI** 或 **Cursor**：

> 请帮我安装 KitAtlas：https://github.com/SuperWeili/kitatlas 。先阅读 README 和 docs/INSTALL_AGENT.md，从 GitHub Releases 下载与当前系统架构匹配的预编译单文件并校验 SHA-256（无需管理员权限），安装到用户目录并配置好 PATH，然后执行 `kitatlas plug all` 接入本机已安装的 AI 客户端。保留其他插件、账户设置和聊天记录，不要强制退出当前客户端。安装后运行 `kitatlas version` 和 `kitatlas scan` 核对版本并告诉我结果；需要重载或重启时最后提醒我。

详细步骤与安全红线见 [Agent 安装指南](./docs/INSTALL_AGENT.md)。

### 方式二：命令行安装 / 零安装体验

**1. 零安装直接体验（`npx`，自动 SHA-256 校验）**
```bash
npx -y kitatlas scan
npx -y kitatlas ui
```

**2. 下载预编译单文件（推荐长期使用）**  
前往 [GitHub Releases](https://github.com/SuperWeili/kitatlas/releases) 下载对应系统与架构压缩包，校验 `checksums.txt` 后放入 `PATH`；或使用 Go 1.24+ 直接安装：
```bash
go install github.com/SuperWeili/kitatlas/cmd/kitatlas@latest
```

<details>
<summary><b>展开查看：从源码编译</b></summary>

```bash
git clone https://github.com/SuperWeili/kitatlas.git
cd kitatlas
go build -trimpath -ldflags="-s -w" -o kitatlas ./cmd/kitatlas
```

</details>

**3. 一键接入你的 AI 客户端**
```bash
# 先预览将写入的文件（零修改）
kitatlas plug all --dry-run

# 一键接入本机已检测到的全部客户端（Antigravity / Codex / Claude / Cursor）
kitatlas plug all
# 或按需单独接入：kitatlas plug antigravity | codex | claude | cursor
```

**4. 打开可视化看板**
- **在 Antigravity 内**：重载/重启客户端后，直接点击左侧栏 **KitAtlas**（或右侧栏 `+` 菜单）。
- **独立浏览器**：随时运行 `kitatlas ui`。

### 更新与卸载

- **应用内更新**：打开 KitAtlas 看板 → 右上角设置（`⚙`）→ **关于与更新** → **检查更新** → **一键更新**（强制 SHA-256 校验，自动保留原有接入模式）；或在终端运行 `kitatlas update`。
- **完整安全卸载**：运行以下命令断开全部客户端插件（自动保留/零影响原有聊天记录、账号和其他插件），再删除 `kitatlas` 二进制文件即可：
  ```bash
  kitatlas unplug all
  ```
  *（`$KITATLAS_HOME` 下的个人安装档案与历史备份默认保留，如需彻底清除再手动删除该目录。）*

---

## 支持的 AI 客户端与发现层

| 客户端 / 发现层 | 自动只读扫描范围 | 无感知自动记录 |
| :--- | :--- | :---: |
| **Antigravity** | `~/.gemini/config/{skills,plugins,mcp_config.json,config.json}`、`~/.agents/skills`、工作区 `.agents/`、`GEMINI.md`、`AGENTS.md` | 支持（+ 左侧栏 MCP App） |
| **Claude Code** | `~/.claude/{skills,plugins,CLAUDE.md}`、`~/.claude.json`、工作区 `.claude/`、`.mcp.json`、`CLAUDE.md` | 支持 |
| **Codex CLI** | `~/.codex/config.toml`（或 `$CODEX_HOME`）、`~/.codex/{skills,plugins}`、工作区 `.codex/` | 支持 |
| **Cursor** | `~/.cursor/{skills,mcp.json}`、工作区 `.cursor/{rules/*.mdc,skills,mcp.json}`、`.cursorrules` | Rules + Skill |
| **本地运行时** | 精选高频开发工具链（`node`/`nvm`、`java`、`go`、`python`/`uv`、`rust`/`cargo`、`git`、`gh`、`docker`、`ffmpeg`、`adb`、`kubectl` 等） | — |
| **监控目录** | 用户自定义本地目录（如 `D:\Tools`），自动过滤卸载程序等噪声文件 | 自动发现 |

---

## 常用 CLI 命令

```bash
# 并发只读扫描并输出终端概览
kitatlas scan [--json] [--workspace DIR]

# 极速检索（默认人类卡片，加 --ai 输出超短 JSON）
kitatlas find [QUERY] [--ai] [--full] [--kind KIND] [--harness HARNESS] [--limit N]

# 启动本机内嵌可视化看板（仅监听 127.0.0.1 + 临时会话 Token）
kitatlas ui [--port N] [--no-open]

# 接入 / 卸载各 AI 客户端原生插件（自动生成 .kitatlas.bak 备份；plug all 默认自动跳过未安装客户端，可加 --force 强制全量）
kitatlas plug <antigravity|codex|claude|cursor|all> [--dry-run] [--force] [--with-mcp] [--workspace]
kitatlas unplug <antigravity|codex|claude|cursor|all> [--dry-run] [--workspace]

# 跨 AI 客户端一键同步 Skill（直接拷贝）与 MCP（JSON <-> Codex TOML 内存直转）
kitatlas sync --from antigravity --to codex [--all | --skills a,b --mcps x,y] [--overwrite] [--strip-secrets] [--dry-run]

# 跨设备零密钥迁移清单（Windows <-> macOS <-> Linux）
kitatlas export [-o kitatlas.bundle.yaml] [--only-enabled] [--exclude-idle]
kitatlas diff kitatlas.bundle.yaml [--target-os darwin] [--prompt] [--json]
kitatlas apply kitatlas.bundle.yaml [--target-harness codex] [--yes]

# 探测并一键修复升级/迁移导致的失效软件路径（如 134.0.1.0 -> 135.0.1.0）
kitatlas heal [--yes] [--json]

# 手动登记、查看档案或安全移除记录
kitatlas add --name "My CLI" --kind app --path "/path/to/bin" --root "/path/to/app" --usage "mycli --help"
kitatlas show <id-or-name> [--ai]
kitatlas uninstall <id-or-name> [--clean-record]
kitatlas rm <id-or-name>

# 审计基线 Token 占用、重复 MCP/Skill、失效路径与密钥健康
kitatlas audit [--json]
kitatlas doctor [--json]

# 启动 stdio MCP 服务（--ui-only 仅暴露 ~35 Token 的 Antigravity 看板入口）
kitatlas mcp [--ui-only]

# 统计各资产活跃频次、长期闲置项与闲置 MCP 上下文开销（仅本地匿名计数）
kitatlas usage [--idle] [--idle-days N] [--json]

# 按需检查 Skills（.skill-lock.json）、Git 仓库、全局 npm 包与插件的上游新版本
kitatlas check-updates [--force] [--json]

# 手动检查 GitHub Release 新版本或 SHA-256 校验一键自更新（按需触发，零后台静默联网）
kitatlas update [--check] [--json]
```

*（可通过 `--home <目录>` 或环境变量 `KITATLAS_HOME` 将档案目录放到任意盘符，例如 `D:\DevHub\kitatlas`。）*

---

## 本地优先数据目录结构

```text
$KITATLAS_HOME/          # 默认：~/.kitatlas
├── config.yaml          # 监控目录、忽略规则、24h 自动检查开关、闲置阈值与自定义脱敏正则
├── registry.json        # 自动捕获与登记的安装档案（零密钥、可直接 Git 备份）
├── snapshot.auto.json   # 自动扫描缓存（可随时由 kitatlas scan 重建）
├── sizecache.json       # 持久化目录体积缓存（15 分钟 TTL + 目录 mtime 校验，零密钥）
├── usage_cache.json     # 本机匿名活跃计数与增量日志字节游标（绝不存对话文本或密钥）
├── updates_cache.json   # 精简上游更新亮点缓存（ETag 独立存于 updates_etags.json）
├── history.json         # 最近卸载明细与非密钥环境变量回滚记录（最多 50 条）
├── tmp/                 # 隔离下载与同步暂存目录（自动清扫，绝不触碰用户 skills/ 目录）
└── backups/             # 环境变量快照、跨端覆盖备份（backups/sync/）与 7 天过期更新回滚备份（backups/updates/）
```

---

## 安全与隐私承诺

- **100% 本地优先 & 零遥测**：绝不发起任何外部遥测或数据上报。
- **Zero-Secret 零密钥红线（`internal/redact` 维持 `100.0%` 语句覆盖率，CI 强制卡点）**：
  - 扫描 MCP 的 `env` / `headers` 时**仅提取键名**，值在内存中立刻丢弃。
  - 自动擦除常见服务商密钥（`sk-*`、`ghp_*`、`github_pat_*`、`AIza*`、`xox*`、`AKIA*`、JWT）、`Bearer`/`Basic` 认证头、命令行密钥参数、行内 `KEY=value` 密钥与 URL 账密，统一替换为 `<REDACTED>`。
  - 卸载历史在落盘前同样严格过滤含密钥变量名及疑似密钥值。
- **本机 Web 纵深防御**：仅绑定 `127.0.0.1`，强制校验 `Host`、`Origin`、严格 CSP 与常量时间 Token 鉴权。
- **受保护目录硬拦截**：严禁对系统根目录、盘符根目录、用户主目录及共享父目录（如 `D:\Tools`、`D:\nvm`、`D:\gopath`）执行目录级删除。

---

## 演进路线

- [x] **v0.1.0 — 极简 Go 核心引擎**：4 客户端并发扫描、`find --ai`、`audit`/`doctor`、100% 覆盖 Zero-Secret 脱敏
- [x] **v0.2.0 — 多客户端原生插件与钩子**：`plug`/`unplug`、资产档案卡、双阶段防遗忘 Hook、轻量 stdio MCP
- [x] **v0.3.0 — 内嵌零依赖看板与发布体系**：单页内嵌 UI（`//go:embed`）+ 6 平台 Release 构建 + `npx` 校验启动器
- [x] **v0.4.0–v0.4.2 — AI 安装管家与官方左侧栏**：安装根目录与体积引擎、Geek 级多步彻底卸载、Antigravity 官方 SEP-1865 左侧栏 MCP App、纯 SVG 环形图与浅/深色精修
- [x] **v0.5.0–v0.5.1 — 无感知闭环、热同步与自更新**：`~50 ms` `PostToolUse` 静默直写、监控目录配置与噪声过滤、卸载历史与增量环境变量一键回滚、MCP 原地零密钥启停、SHA-256 校验自更新与 `< 0.2 ms` `if_rev` 自动热同步
- [x] **v0.5.2–v0.5.5 — 极致原生性能、预压缩看板与无密钥 npm OIDC 发布**：原生 Win32 进程与注册表 API、持久化 `sizecache.json` 后台刷新、`gzip` + `ETag` 内嵌 UI 传输、零拷贝 MCP HTML、代理加固 `npx` 启动器与无密钥 npm OIDC Trusted Publishing
- [x] **v0.6.0–v0.6.3 — 活跃分析、上游更新中心、Studio 看板与失效记录治理**：多子 Agent 并发安全活跃统计（`kitatlas usage`）、Git Trees 上游更新中心与 7 天滚动回滚备份、全画布 Studio 看板与存储全景条、实测本地 MCP Schema Token、完整 macOS 对等与跨平台系统代理探测，以及根因级误捕获拦截与失效记录安全移除
- [x] **v0.7.0 — 跨端一键同步、跨机零密钥迁移与路径智能自愈**：支持 Skill 直接拷贝与 MCP（JSON ↔ Codex TOML）本机内存直转同步（`kitatlas sync`）、100% 零密钥 `kitatlas.bundle.yaml` 导出/跨平台差量比对/白名单安全补齐与 AI 迁移指令（`export`/`diff`/`apply`）、三级路径漂移自愈（`kitatlas heal`）、看板内登记与编辑软件档案、强实证客户端检测与 `plug all` 精准过滤，以及同客户端口径 MCP 重复审计，详见 [CHANGELOG.md](./CHANGELOG.md)

---

## 参与贡献与开源协议

欢迎提交 Issue 或 PR（尤其是扩展新 AI 客户端扫描器，接口仅 2 个方法，详见 [CONTRIBUTING.md](./CONTRIBUTING.md)）。

基于 [MIT License](./LICENSE) 开源。
