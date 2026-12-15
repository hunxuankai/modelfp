# modelfp（模型指纹检测工具）架构与设计规范

- **日期**：2026-12-15
- **项目名 / 命令名**：`modelfp`（Model Fingerprint，中文名：模型指纹检测工具）
- **仓库路径**：`<repo-root>`
- **开源仓库**：`github.com/hunxuankai/modelfp`（MIT License）
- **核心定位**：面向本地 AI CLI 工具（MVP 支持 Codex 多 Profile 与 Claude Code，架构预留多工具插件扩展）的单文件跨平台模型指纹检测 CLI。

---

## 1. 目标与边界

### 核心目标
1. **单文件原生分发**：零运行环境依赖，覆盖 Windows（一等公民）、macOS、Linux，内置 `modelfp update` 一键自更新。
2. **复用官方指纹引擎与及时更新**：直接接入 `Ikaleio/dubias` 官方 Go SDK（`github.com/Ikaleio/dubias/sdk/go`），自动拉取与缓存最新指纹库（含国内镜像），默认 6 小时后台静默刷新，并支持强制同步更新。
3. **官方非交互优先 + 分层驱动扩展**：MVP 实现最稳定的 L1 官方非交互驱动（`codex exec -p` 与 `claude -p`），并在架构层面解耦 `Transport` 接口，为后续针对受限中转站新增 L2（`codex app-server` / `xpty` 交互模式）与 L3（HTTP 特征模拟）留好扩展点。
4. **优雅的轻量内联终端体验**：命令参数驱动为主，检测过程动态内联刷新进度；报错自动脱敏、跨样本去重合并，默认单行摘要并支持按 `D` 展开/收起详情；非 TTY 或 `--json` 自动无头降级。
5. **清晰克制的中文文档**：GitHub About 与 `README.md` 采用中文，按自然阅读顺序组织，突出 `modelfp`（Model Fingerprint / 模型指纹检测工具）的含义与最常用命令。

### 非目标（MVP 范围外）
- 不内置自己的指纹算法训练/入库流程（完全依赖 `lmfpd` Go SDK 与上游参考库）。
- MVP 阶段不实现 L2 PTY 交互驱动和 L3 HTTP 特征模拟的具体逻辑，仅完成接口与 `--transport` 参数预留。
- 不实现全屏交互式配置编辑器或图形界面。

---

## 2. 技术选型

| 层次 | 选型 | 理由 |
|---|---|---|
| 语言与工具链 | Go 1.24+（本机已安装 `go1.27.5`，纯 Go 无 CGo） | 纯 Go 秒级跨平台编译三端单文件，原生 `goroutine` + `context.Context` 管理并发子进程干净可靠 |
| 指纹引擎 | `github.com/Ikaleio/dubias/sdk/go` | 官方维护，仅 1 个依赖（`klauspost/compress`），完整支持 `context.Context` 取消、自动缓存与国内镜像回退 |
| CLI 框架 | `github.com/spf13/cobra` | 成熟的子命令、短/长参数、帮助信息与 Shell 补全支持 |
| 动态内联 UI | `charm.land/bubbletea/v2` + `charm.land/lipgloss/v2` | v2 内联渲染器支持随内容行数自动伸缩高度，完美匹配按 `D` 动态展开/收起多行错误 |
| 配置解析 | `github.com/BurntSushi/toml` + 标准库 `encoding/json` | 解析 `~/.codex/*.config.toml` 与 Claude Code settings JSON |
| 发布自动化 | `.goreleaser.yaml` + GitHub Actions | 打 Tag 自动产出 Windows/macOS/Linux 三端二进制与 `checksums.txt`（SHA-256） |

---

## 3. CLI 命令设计

### 3.1 子命令总览

```text
modelfp [flags]                 # 根命令：支持 Codex 高频快捷参数 -L / -P / -A
modelfp codex [flags]           # 检测 Codex（默认配置 / 指定 Profile / 全部 Profile）
modelfp claude [flags]          # 检测 Claude Code（默认配置 / 指定一个或多个 --settings 文件）
modelfp list                    # 汇总列出本机发现的所有 Codex 与 Claude Code 配置
modelfp update [flags]          # 一键更新程序本体与指纹库（支持 --self / --data）
modelfp analyze <file> [flags]  # 使用最新指纹库对历史报告 JSON 离线重新评分
modelfp version                 # 显示程序版本、Commit、编译日期与当前指纹库构建日期
```

### 3.2 Codex 命令约定
- `modelfp codex -L` / `modelfp -L`：列出本机 `$CODEX_HOME/*.config.toml`（默认 `~/.codex`）对应的所有 Profile 名称，不发起模型请求。
- `modelfp codex`：使用 Codex 默认配置执行指纹检测。
- `modelfp codex -P <name>` / `modelfp -P <name>`：检测指定 Profile；支持逗号分隔多个（`-P a,b`），按顺序依次检测并展示结果。
- `modelfp codex -A` / `modelfp -A`：检测全部本地 Codex Profile（顺序执行每个 Profile，单个 Profile 内部按 `--parallel` 并发）。
- `--codex-bin <path>`：显式指定 `codex` 可执行文件路径（默认从 `PATH` 解析）。

### 3.3 Claude Code 命令约定
- `modelfp claude`：使用当前默认 Claude Code 配置执行检测。
- `modelfp claude -S <file>[,<file>...]`（`--settings`）：通过一个或多个 settings JSON 文件检测不同中转站/配置，支持逗号分隔多个文件依次检测。
- `modelfp claude --bare`：透传 `--bare`（跳过 hooks/skills/MCP/CLAUDE.md 加速，但需注意 `--bare` 会跳过 OAuth/keychain 登录态，因此默认关闭）。
- `--claude-bin <path>`：显式指定 `claude` 可执行文件路径（默认从 `PATH` 解析）。

### 3.4 共享检测参数

| 参数 | 短参数 | 默认值 | 说明 |
|---|---|---|---|
| `--model` | `-m` | 空（继承工具配置） | 覆盖请求的模型名 |
| `--effort` | `-e` | 空（继承工具配置） | 覆盖推理强度档位 |
| `--count` | `-c` | `3` | 每个配置采样的挑战题数（范围 1–3） |
| `--parallel` | `-p` | `3` | 单个配置内的最大并发采样数（范围 1–3） |
| `--timeout` | 无 | `120s` | 单题超时时间（`0` 表示不限制） |
| `--strict` | 无 | `false` | 严格模式：不足预期题数或超长截断时不做宽松评分 |
| `--transport` | 无 | `auto` | 驱动层选择（MVP 支持 `auto` / `cli`，预留扩展） |
| `--json` | 无 | `false` | 向 stdout 输出完整结构化 JSON 报告，禁用交互 UI |
| `--output` | `-o` | 空 | 将完整 JSON 报告写入指定文件路径 |
| `--data-dir` | 无 | 空 | 使用本地指纹库目录（离线调试/测试用） |

### 3.5 `modelfp update` 约定
- `modelfp update`：先检查并同步最新指纹库，再检查 GitHub Releases 是否有新版 `modelfp` 并原地升级。
- `modelfp update --data`：仅强制同步最新指纹库（忽略本地 6 小时 TTL）。
- `modelfp update --self`：仅检查并升级 `modelfp` 可执行文件。
- `modelfp update --check`：仅检查版本与指纹库是否有更新，不执行写入。

---

## 4. 目录结构与模块边界

```text
modelfp/
├── cmd/modelfp/
│   └── main.go                     # CLI 入口（Cobra 根命令、版本注入、启动清理 .old）
├── internal/
│   ├── adapter/
│   │   ├── adapter.go              # Adapter、Transport、Target、SampleEvent 核心接口与注册表
│   │   ├── codex/
│   │   │   ├── discover.go         # Profile 发现、合法性校验、Windows codex.exe 解析
│   │   │   ├── cli_transport.go    # L1 codex exec --json --ephemeral 执行与 JSONL 事件解析
│   │   │   └── codex.go            # Codex Adapter 组装
│   │   └── claude/
│   │       ├── discover.go         # claude 可执行文件定位、settings 文件预检
│   │       ├── cli_transport.go    # L1 claude -p --output-format stream-json 执行与解析
│   │       └── claude.go           # Claude Adapter 组装
│   ├── data/
│   │   └── manager.go              # 包装 lmfpd.Load：缓存加载、6h 后台静默刷新与优雅等待、强制同步
│   ├── engine/
│   │   └── runner.go               # 多目标编排、并发采样、数字解析、lmfpd.Analyze 评分、事件广播
│   ├── report/
│   │   ├── types.go                # RunReport、TargetReport、SampleReport JSON 协议定义
│   │   ├── errors.go               # 错误归一化、跨样本去重合并、凭据脱敏
│   │   └── io.go                   # 报告读写与离线 analyze 复算
│   ├── ui/
│   │   ├── model.go                # Bubble Tea v2 动态内联 Model（进度、结果卡片、D 键展开/收起）
│   │   ├── styles.go               # Lip Gloss v2 样式定义
│   │   └── plain.go                # 非 TTY / 管道场景的纯文本渲染
│   └── updater/
│       ├── release.go              # GitHub Releases API 查询、SemVer 比对、checksums.txt 校验
│       └── replace.go              # 跨平台二进制替换（Windows .old 重命名 + 启动清理）
├── docs/superpowers/specs/
│   └── 2026-12-15-modelfp-design.md
├── .goreleaser.yaml
├── .github/workflows/
│   ├── ci.yml
│   └── release.yml
├── LICENSE                         # MIT
├── README.md                       # 面向人类阅读顺序的中文文档
└── go.mod
```

---

## 5. 关键模块详细设计

### 5.1 插件化适配器接口 (`internal/adapter/adapter.go`)

```go
type Target struct {
    Tool    string // 例如 "codex" / "claude"
    Name    string // 展示名，例如 "my-provider" / "default" / "work.json"
    Profile string // Codex profile 名或 Claude settings 路径
    Detail  string // 简短补充说明（如配置文件路径）
}

type SampleOptions struct {
    Model     string
    Effort    string
    Strict    bool
    Timeout   time.Duration
    Transport string // "auto" | "cli" | 未来扩展
    Extra     map[string]string
}

type SampleProgress struct {
    State              string // queued | waiting | streaming | complete | truncated | failed | cancelled
    Text               string
    RawText            string
    Count              int
    ExpectedCount      int
    FirstByteMs        *int64
    ElapsedMs          int64
    Error              string
    Transport          string
    TransportSessionID string
    TransportWarning   string
}

type Transport interface {
    Name() string
    RunSample(ctx context.Context, target Target, challenge lmfpd.Challenge, opts SampleOptions, onUpdate func(SampleProgress)) SampleProgress
}

type Adapter interface {
    Name() string
    DisplayName() string
    Discover(ctx context.Context) ([]Target, error)
    Validate(ctx context.Context, targets []Target, opts SampleOptions) error
    Transports() []string
    RunSample(ctx context.Context, target Target, challenge lmfpd.Challenge, opts SampleOptions, onUpdate func(SampleProgress)) SampleProgress
}
```

### 5.2 Codex 适配器细节 (`internal/adapter/codex`)
- **Profile 发现**：读取 `CODEX_HOME`（未设置时为 `~/.codex`）下所有 `<name>.config.toml`，校验 `<name>` 匹配 `^[a-zA-Z0-9_-]+$`；多选去重时 Windows 按小写键去重。所有目标在发起任何模型请求前完成存在性校验。
- **可执行文件解析**：Windows 下若用户使用默认 `codex`，沿 `PATH` 定位原生 `codex.exe`，拒绝 `.cmd` shim（避免参数转义与信号转发异常），找不到时给出清晰中文指引；非 Windows 直接使用 `exec.LookPath`。
- **L1 命令行参数**：
  ```text
  codex exec --json --ephemeral --skip-git-repo-check --sandbox read-only --color never --cd <tempdir> -c tools.web_search=false
  ```
  - 选中 Profile 时追加 `--profile=<name>`（不加 `--strict-config`，兼容用户 `config.toml` 中的历史配置项）；未选 Profile 测默认配置时同样不强加 `--strict-config`，与用户常规运行 `codex` 行为一致。
  - 若指定 `--model`，追加 `--model <model>`；若指定 `--effort`，追加 `-c model_reasoning_effort="<effort>"`。
  - 末尾传 `-`，通过 stdin 写入 `challenge.Prompt`，每次采样使用独立临时空目录并在结束后清理。
- **JSONL 事件处理**：
  - 记录 `thread.started` 的 `thread_id` 到 `TransportSessionID`；
  - 读取 `item.completed` 中 `item.type == "agent_message"` 的 `text`；跳过 `reasoning`；
  - 在 `turn.started` 之前出现的两类已知无害提示（模型元数据回退 `Model metadata for ... not found...`、忽略未识别配置项 `Codex is ignoring N unrecognized configuration settings...`）归类为 `TransportWarning`（仅保留摘要，不暴露本地路径），其余错误按失败处理；
  - 若 stderr 含 `Error loading config.toml: <file>:<line>:<col>: <detail>`，把 `<detail>` 放在报错最前面，避免在窄终端被截断且不回显 TOML 原始内容；
  - 进程收到取消或超时时先发终止信号并在宽限期后强杀，确保不残留孤儿进程。
- **数字计数与截断判定**：使用 `lmfpd.ParseNumbers(finalText)` 提取数字；非 `--strict` 模式下若数量超出 `expected_count` 截取前 `expected_count` 个并标记 `truncated`；低于最小有效数量阈值 `max(80, ceil(expected_count * 0.55))`（与 `lmfpd` 内部判定完全一致）时记为失败。

### 5.3 Claude Code 适配器细节 (`internal/adapter/claude`)
- **可执行文件与配置发现**：
  - 定位本机 `claude`（Windows 优先找 `claude.exe` / `exec.LookPath("claude")`）；
  - `Discover` 默认返回本机 `default` 配置；若用户指定 `-S/--settings a.json,b.json`，逐个预检文件存在且为合法 JSON。
- **L1 命令行参数**：
  ```text
  claude -p --output-format stream-json --verbose --no-session-persistence --tools ""
  ```
  - 指定 `--settings` 时追加 `--settings <path>`；指定 `--model` 追加 `--model <model>`；指定 `--effort` 追加 `--effort <effort>`；指定 `--bare` 追加 `--bare`。
  - 在独立临时空目录运行并通过 stdin 传入 `challenge.Prompt`。
- **stream-json 事件解析**：
  - 逐行读取 JSON 事件，捕获 `session_id`、流式助手文本增量（实时更新 `Streaming` 计数与 `FirstByteMs`）以及最终 `result` 事件中的完整文本和 `is_error` 错误详情；
  - 当返回 `is_error: true` 或非零退出码时，提取清晰错误原因并走统一脱敏流程。

### 5.4 指纹库管理 (`internal/data/manager.go`)
- 复用 `lmfpd.DefaultDataURLs`（主源 `https://lm.ikale.io/data/`，自动回退国内镜像 `https://cdn.jsdmirror.com/npm/lmfpd-data@latest/`）与默认缓存路径（与 `dubias` 共享 `<OS Cache>/lmfpd/data.bin`）。
- **正常检测加载**：
  - 若指定 `--data-dir`，直接从本地目录加载（无网络访问）；
  - 否则先检查 `<OS Cache>/lmfpd/data.bin`：本地无缓存时同步下载并加载；本地有缓存时传入超大 `TTL` 让 `lmfpd.Load` 立即加载本地缓存（避免 SDK 内部脱离管控的后台 goroutine），再由 `manager` 判断缓存修改时间是否超过 **6 小时**——若超过，启动受 `WaitGroup` 管控的后台刷新任务（先检查远端 `bundle.json` 的 `SHA256`，仅在变化时下载到临时缓存文件并原子替换目标缓存）。检测主流程结束前，若后台刷新仍在进行，最多等待 5 秒让其落盘完成。
- **强制同步更新（`modelfp update --data`）**：
  - 忽略本地 6 小时 TTL，同步请求远端 `bundle.json` 对比本地缓存的 `SHA256` / `BuiltAt`；一致时提示「指纹库已是最新（BuiltAt: ...）」；若有新版本则通过临时缓存文件同步下载、验证解析成功后原子替换 `<OS Cache>/lmfpd/data.bin`，打印新旧 `BuiltAt` 对比。

### 5.5 错误归一化、去重与脱敏 (`internal/report/errors.go`)
- **脱敏规则**：统一把 `Bearer <token>`、常见 Key（`sk-...`）、URL 查询参数（`api_key=` / `token=` / `access_token=` / `key=`）替换为 `[REDACTED]`。
- **去重合并规则**：
  1. 过滤掉重复的 `Reconnecting... N/M (<reason>)` 行（若 `<reason>` 已在主错误中出现）；
  2. 生成归一化指纹用于归并：剥离随每次请求变化的 `request_id` / `req_...` / UUID / 时间戳等动态片段；
  3. 同一归一化指纹的错误合并为一组，标注样本编号（如 `#1, #2, #3`）；
  4. **单行摘要提取**：提炼核心状态码与首句原因（如 `HTTP 403 Forbidden · Provider does not allow codex exec`，限宽自动截断），完整原始文本保存在 `Detail` 中供按 `D` 展开和写入 JSON 报告。

### 5.6 终端交互 (`internal/ui`)
- **交互判定**：仅当 `stdout` 为 TTY 且未传 `--json` 时启用 Bubble Tea v2 动态内联 UI（`v.AltScreen = false`）；否则直接走 `plain.go` 流式输出纯文本或 `--json` 输出 JSON 后立即退出。
- **运行阶段**：实时展示当前目标、各样本状态与计数（`#1 ⠋ Streaming 188/312 (2.4s)`），支持 `Ctrl+C` 立刻取消所有子进程。
- **结果阶段**：
  - 全部成功或部分成功：显示 Top 候选模型、置信度（3 题校准概率或部分评分提示）、次选参考与指纹库版本（`指纹库: <BuiltAt>`）及统计推断免责提示；
  - 存在错误：默认仅显示去重后的单行错误摘要，底部显示 `D 展开详情 · Enter / Q 退出`，按 `D` 原地动态展开/收起全部样本的详细报错，按 `Enter` / `Q` / `Esc` / `Ctrl+C` 退出，并按检测结果返回合理退出码（全部失败返回非 0）。

### 5.7 自更新机制 (`internal/updater`)
- 查询 `https://api.github.com/repos/hunxuankai/modelfp/releases/latest`（遵守标准代理环境变量），对比当前 SemVer 与最新 Tag；
- 匹配当前 `runtime.GOOS` + `runtime.GOARCH` 的归档包（`.zip` on Windows / `.tar.gz` on macOS & Linux）以及 `checksums.txt`；
- 下载到同目录临时文件 → 校验 SHA-256 → 解压出二进制 → 原地替换：
  - **Windows**：将当前 `modelfp.exe` 重命名为 `modelfp.exe.old`，再将新文件重命名为 `modelfp.exe`；每次 `modelfp` 启动时静默尝试删除同目录残留的 `modelfp.exe.old`；
  - **macOS / Linux**：保留可执行权限后原子 `os.Rename` 覆盖。

---

## 6. 测试与验证计划

所有自动化测试通过 `go test ./...` 执行，**不消耗任何真实模型 API 额度**：
1. **Codex 适配器测试**：使用 Go Test Helper Process 模拟 `codex` 可执行文件，覆盖：3 题正常 JSONL 流式输出、无害启动 Warning 放行、TOML 语法报错提取、多样本长中文 403 + 重连报错、超时强杀与 `context.Cancel` 取消、Profile 发现与 Windows 大小写去重。
2. **Claude 适配器测试**：模拟 `claude -p --output-format stream-json` 输出，覆盖正常流式数字提取、`is_error: true` 报错、多 `--settings` 预检。
3. **报告与错误处理测试**：覆盖凭据脱敏、Request ID 归一化合并、单行摘要生成、`modelfp analyze` 离线重算一致性。
4. **指纹库与自更新测试**：使用 `httptest.Server` 模拟远端 `bundle.json` / GitHub Releases API / `checksums.txt`，验证 SHA-256 校验失败拒绝覆盖、以及 Windows `.old` 替换和启动清理逻辑。
5. **构建与真机只读冒烟测试**：执行 `go build` 验证原生 Windows 二进制，运行 `modelfp codex -L`、`modelfp list`、`modelfp version` 验证真实本机配置发现（零 API 请求）。

---

## 7. 开源仓库与中文文档规范

- **开源协议**：MIT License。
- **GitHub About**：`模型指纹检测 CLI（Model Fingerprint）— 支持 Codex 多 Profile 与 Claude Code，单文件零依赖，内置指纹库与程序自动更新`
- **`README.md` 阅读顺序（全中文、克制直白）**：
  1. **项目简介与名称含义**：`modelfp` = **Model Fingerprint（模型指纹检测工具）**，一句话说明解决什么问题。
  2. **安装**：GitHub Releases 下载单文件即可使用，支持 Windows / macOS / Linux。
  3. **快速上手**：直接给出最常用的 5 条命令（Codex `-L` / `-P` / `-A`、Claude Code、`update`）。
  4. **实用特性**：按 `D` 展开详细报错、批量对比、JSON 导出与离线重算、分层扩展架构简介。
  5. **自动更新**：指纹库自动静默更新 + `modelfp update` 一键升级程序与库。
  6. **注意事项与致谢**：声明指纹检测属于参考库内的统计推断而非身份证明；致谢 `Ikaleio/dubias` 与 `lmfpd` Go SDK。
