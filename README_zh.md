<div align="center">

# 🗺️ KitAtlas

**本地优先的 AI 与开发资产统一索引中枢**  
*一个仅 `~7.3–8.0 MB` 的 Go 单文件二进制：给人类一张可视化全机工具地图，给 AI 一个节省 80%~95% Token 的秒查导航与装完防遗忘插件。*

[![CI](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml/badge.svg)](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Zero Secrets](https://img.shields.io/badge/Security-Zero--Secret%20Policy-brightgreen)](#安全与隐私红线)

[English](./README.md) | **简体中文**

</div>

---

## 为什么做 KitAtlas？

高频使用 AI 编程工具（**Antigravity**、**Codex CLI**、**Claude Code**、**Cursor**）一段时间后，你的电脑几乎都会变成一座迷宫：

- **Skills、Plugins、MCP、Rules** 散落在 `~/.gemini`、`~/.agents`、`~/.codex`、`~/.claude`、`~/.cursor` 和十几个项目目录里，时间一长连自己都忘了装过什么。
- **本地运行时、绿色软件和 AI 随手写的小脚本**越堆越多，既忘了目录在哪，也忘了怎么启动、要配什么环境变量。
- **隐形 Token 税**：臃肿的常驻规则与重复配置的 MCP 每轮对话都在悄悄烧掉几千上万 Token；而 AI 每次找工具都要盲扫目录、试错重试（单次耗费 **1,500–5,000+ Tokens**），甚至把你电脑里早就装好的东西再装一遍。

**KitAtlas 用一个仅 `~7.3–8.0 MB` 的单文件原生 Go 程序同时解决人和 AI 的痛点（零外部运行时、零 `node_modules`、零数据库、零联网上报）：**

1. **毫秒级全机 X 光扫描（`kitatlas scan`）**：只读并发扫描 4 大 AI 工具扩展 + 高频开发运行时 + 你的自定义目录，实测仅需 **`~19 ms`**。
2. **面向 AI 的极省 Token 检索（`kitatlas find <关键词> --ai`）**：约 **`17 ms`** 返回精简 JSON 卡片（仅 `~60–200 Tokens`），直出物理路径、启动命令与所需环境变量键名。
3. **四端原生插件与装完防遗忘 Hook（`kitatlas plug`）**：一键无损接入 Antigravity / Codex / Claude Code / Cursor，内置 ~18ms 两段式 Hook（`PostToolUse` + `Stop`）确保每次装完软件或写完脚本都补录路径、启动命令与安全卸载步骤。
4. **内嵌双端零依赖可视化看板（`kitatlas ui`）**：单个 `< 60 KB` 原生 HTML 通过 `//go:embed` 内嵌进二进制，同时驱动**本地浏览器三栏工作台**与 **Antigravity 原生侧边栏面板**（对大模型 **`0` Token** 占用，支持中/英双语与宿主主题联动）。
5. **Token 膨胀体检 & 路径巡检（`audit` & `doctor`）**：一眼定位重复 MCP、同生态被遮蔽的重复 Skill、超重常驻规则（`> 24 KB`）、断链失效路径与潜在密钥泄露风险。

---

## 本机实测 X 光报告

```text
  KitAtlas v0.3.0  • Local-First AI & Dev Asset Atlas
  ──────────────────────────────────────────────────────────────────────
  ✔ Harnesses: antigravity, codex
  ✔ Indexed 52 assets in 19ms (100% Read-Only • Zero Secrets Stored)
  • Store: D:\DevHub\kitatlas

  ASSET SUMMARY                       TOKEN & HEALTH AUDIT
  ├─ Skills ............. 31          • Rules (always-on):  ~410 tokens/turn
  ├─ MCP Servers ........ 3           • MCP baseline est.:  ~2700 tokens/session
  ├─ Plugins & Rules .... 6           • Skill metadata:     ~3240 tokens/turn
  ├─ Local Runtimes ..... 7           ✖ Duplicate MCP/Skill: 0 / 2
  └─ Apps/Scripts/Svcs .. 5           ✔ Broken/Error paths: 0

  Next:  kitatlas ui  |  kitatlas find <query> [--ai]  |  kitatlas plug antigravity --dry-run
```

### AI 紧凑检索实测（`~17 ms`，仅 `~65 Tokens`）

```bash
$ kitatlas find "jdk java" --ai
{"q":"jdk java","hits":[{"id":"local:runtime:java-17-jdk-17.0.12","kind":"runtime","path":"D:\\jdk17\\jdk-17.0.12","usage":"Set JAVA_HOME=D:\\jdk17\\jdk-17.0.12; run bin\\java.exe -version","summary":"Fixed local JDK 17 runtime for Maven/Gradle builds","env":["JAVA_HOME"],"ok":true}],"total":1}
```

### 为什么能省 80%~95% 的探索 Token？

| 方案 | 平时每轮常驻开销 | 找工具时的单次开销 | 腐化 / 重复安装风险 |
| :--- | :--- | :--- | :--- |
| 无索引（让 AI 盲扫目录与试错） | `0` | `1,500–5,000+` Tokens | 高（经常重复安装） |
| 把全部清单塞进全局常驻规则 | `2,000–5,000+` Tokens | `0`（但每轮都在交税） | 高（易撞 24 KB 规则上限） |
| **KitAtlas（薄 `SKILL.md` + `find --ai`）** | **`~60` Tokens** | **`~65–200` Tokens（一次命中）** | **低（`scan` + `doctor` + Hook）** |

---

## 支持自动发现的生态与资产类型

| 生态 / 层级 | 自动扫描范围（100% 只读） |
| :--- | :--- |
| **Antigravity (AGY)** | `~/.gemini/config/{skills,plugins,mcp_config.json,config.json}`、`~/.agents/skills`、工作区 `.agents/`、`GEMINI.md`、`AGENTS.md` |
| **Codex CLI** | `~/.codex/config.toml`（兼容 `$CODEX_HOME`）、`~/.codex/{skills,plugins}`、工作区 `.codex/`、`.codex-plugin/plugin.json` |
| **Claude Code** | `~/.claude/{skills,plugins,CLAUDE.md}`、`~/.claude.json`、工作区 `.claude/`、`.mcp.json`、`CLAUDE.md`、`.claude-plugin/plugin.json` |
| **Cursor** | `~/.cursor/{skills,mcp.json}`、工作区 `.cursor/{rules/*.mdc,skills,mcp.json}`、`.cursorrules`、`.cursor-plugin/plugin.json` |
| **本机高频运行时** | 精选 ~25 个开发工具链（`node`/`nvm`、`java`/`JAVA_HOME`、`go`/`GOROOT`、`python`/`uv`、`rust`/`cargo`、`git`、`gh`、`docker`、`ffmpeg`、`kubectl` 等），自动解析真实物理目录，绝不夹杂无关消费软件噪音 |
| **自定义监控目录** | 在 `config.yaml` 中声明 `watch_dirs`（自动提取脚本头部注释作为用途摘要） |

---

## 快速开始

### 方式一：`npx` 零安装即用（带 SHA-256 校验的极薄启动器）

```bash
npx kitatlas scan
npx kitatlas ui
```

*(首次运行自动从 GitHub Releases 拉取对应系统的原生 Go 单文件并强制校验 SHA-256，缓存至 `$KITATLAS_HOME/bin`，无任何 `postinstall` 脚本。)*

### 方式二：GitHub Releases 直接下载单文件

前往 [GitHub Releases](https://github.com/SuperWeili/kitatlas/releases) 下载对应系统与架构（Windows / macOS / Linux，`amd64` / `arm64`）压缩包并核对 `checksums.txt`，解压后放入 `PATH` 即可。

### 方式三：从源码编译（需要 Go 1.24+）

```bash
git clone https://github.com/SuperWeili/kitatlas.git
cd kitatlas
go build -trimpath -ldflags="-s -w" -o bin/kitatlas ./cmd/kitatlas
```

---

## 核心命令一览

```bash
# 1. 全机只读并发扫描并输出 X 光摘要
kitatlas scan [--json] [--workspace DIR]

# 2. 毫秒级检索（默认人类卡片；--ai 输出极简 JSON；加 --full 含卸载步骤与备忘）
kitatlas find [关键词] [--ai] [--full] [--json] [--kind 类型] [--harness 生态] [--limit 数量] [--all]

# 2.5 查看完整资产身份证 / 打印 100% 安全只读卸载指引
kitatlas show <id或名称> [--ai]
kitatlas uninstall <id或名称> [--clean-record]

# 3. 登记本机软件、运行时、本地服务或可复用脚本（含卸载方式与来源）
kitatlas add --name "Java 17 (JDK 17.0.12)" --kind runtime --path "D:\jdk17\jdk-17.0.12" \
  --summary "本地固化 JDK 17 构建环境" \
  --usage "Set JAVA_HOME=D:\jdk17\jdk-17.0.12; run bin\java.exe -version" \
  --uninstall "删除 D:\jdk17\jdk-17.0.12 并清理 JAVA_HOME" \
  --method "zip-extract" --installed-by "antigravity" \
  --tags "java,jdk17,maven,gradle" \
  --env "JAVA_HOME"

# 3.4 启动内嵌双端本地可视化看板（自动打开 127.0.0.1 随机端口，关闭即退出零常驻）
kitatlas ui [--port N] [--no-open]

# 3.5 一键无损安装 / 卸载 4 大 AI 工具原生插件（含 18ms 防遗忘 Hook、Antigravity 侧边栏面板与可选 2 工具 MCP）
kitatlas plug <antigravity|codex|claude|cursor|all> [--dry-run] [--with-mcp] [--no-sidecar] [--workspace]
kitatlas unplug <antigravity|codex|claude|cursor|all> [--dry-run] [--workspace]

# 4. 删除一条手动登记项
kitatlas rm <id或名称>

# 5. Token 膨胀体检与重复 MCP 检测
kitatlas audit [--json]

# 6. 路径失效与密钥卫生健康巡检
kitatlas doctor [--json]
```

---

## 本地三文件存储设计

数据默认存放在 `~/.kitatlas`，也可通过环境变量 **`KITATLAS_HOME`** 重定向至任意盘符（例如 Windows 下设置 `KITATLAS_HOME=D:\DevHub\kitatlas`）：

```text
$KITATLAS_HOME/
├── config.yaml          # 用户扫描策略：watch_dirs、disabled_scanners、ignore_patterns、自定义脱敏正则
├── registry.json        # 人工/AI 显式登记的软件与脚本清单（人类可读、零密钥，可直接纳入 Git 备份）
└── snapshot.auto.json   # 自动发现缓存，随时可由 `kitatlas scan` 无损重建，绝不覆盖你的手工备注
```

`config.yaml` 示例：

```yaml
schema_version: 1
watch_dirs:
  - path: "D:\\Tools"
    kind: app
    max_depth: 2
  - path: "D:\\DevHub\\scripts"
    kind: script
    max_depth: 2
disabled_scanners: []
ignore_patterns: [".git", "node_modules", "__pycache__", ".venv"]
extra_redact_patterns: []
```

---

## 安全与隐私红线

- **100% 本地优先 & 零遥测**：不发任何外网请求，不收集任何使用数据。
- **默认严格只读**：`scan`、`find`、`audit`、`doctor` 绝不修改你原有的任何 IDE/Agent 配置文件。
- **Zero-Secret 强制脱敏策略（`internal/redact` 单测语句覆盖率 `100.0%`）**：
  - 读取 MCP 的 `env` / `headers` 时**仅提取键名（`env_keys`）**，环境变量值在内存中当场丢弃，绝不落盘。
  - 自动擦除主流服务商密钥（`sk-*`、`ghp_*`、`github_pat_*`、`AIza*`、`xox*`、`AKIA*`、JWT）、`Bearer`/`Basic` 认证头、`--token`/`--api-key`/`--password` 命令行参数、行内 `KEY=value` 赋值以及 URL 账密，统一替换为 `<REDACTED>`。
  - `kitatlas doctor` 会持续巡检手工编辑的登记册，一旦发现可疑明文密钥立刻标红告警。

---

## 极简架构与扩展口子

KitAtlas 刻意保持极致克制（**仅 2 个外部 Go 解析依赖**，零重型 CLI/前端框架），同时留出了极其干净的扩展接口：

- **内部 `Scanner` 微接口**（[internal/scanner/scanner.go](internal/scanner/scanner.go)）：仅需实现 `ID()` 和 `Scan(ctx, opts)` 两个方法，约 80 行代码即可新增对 Windsurf / Zed / OpenCode / Nix 的支持。
- **零代码 `config.yaml` 扩展**：随时声明新的本地软件/脚本监控目录和补充脱敏正则。
- **版本化 `schema_version: 1` + `ext` 字段**：为后续跨 Agent 原生插件、侧边栏可视化面板与外部跨语言扩展留足向后兼容契约。

欢迎阅读 [CONTRIBUTING.md](./CONTRIBUTING.md)，20 分钟即可提交你的第一个新生态扫描器 PR！

---

## 开源演进路线（Roadmap）

- [x] **Stage 1（`v0.1.0`）— 极简 Go 底座**：`scan`、`find [--ai]`、`add`/`rm`、`audit`、`doctor`；Antigravity / Codex / Claude Code / Cursor / 本机运行时 / 自定义目录 6 大扫描器；100% 单测覆盖脱敏引擎（单文件 ~3.7 MB，`< 20 ms` 检索）
- [x] **Stage 2（`v0.2.0`）— 多端原生 AI 插件**：完整资产身份证（`uninstall`/`install_method`/`installed_by`/`notes` + 安全只读 `show`/`uninstall`）、4 端无损插件安装/卸载（`--dry-run` 预览 + `.kitatlas.bak` 备份）、~18ms 两段式防遗忘 Hook（`PostToolUse` 静默捕安装 + `Stop` 单次防死循环补录）与可选极简 2 工具 Stdio MCP Server（单文件仅 ~3.88 MB，零新增依赖）
- [x] **Stage 3（`v0.3.0`）— 内嵌零依赖双端可视化与开源发布套件**：单个 `< 60 KB` 原生 HTML（`//go:embed`，中/英双语、暗/亮与 Antigravity 宿主主题自动联动）同时驱动 `kitatlas ui` 本地浏览器工作台与 Antigravity 原生侧边栏面板（对大模型 `0` Token 占用）+ 6 平台 GitHub Releases 自动流水线与 SHA-256 校验的极薄 `npx kitatlas` 包装器

---

## 开源协议

[MIT](./LICENSE)
