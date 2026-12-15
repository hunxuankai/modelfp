# modelfp

**modelfp**（**Model Fingerprint**，模型指纹检测工具）是一款面向本地 AI CLI 工具的模型指纹检测命令行程序。

你可以用它快速检测本机 **Codex**（支持多 Profile）和 **Claude Code** 背后实际响应的模型指纹。整个工具编译为单个可执行文件、零运行依赖，解压即可使用，架构上也已为后续扩展更多 AI CLI 工具做好准备。

## 下载安装

### 方式一：下载预编译版本（推荐）

前往 [GitHub Releases](https://github.com/hunxuankai/modelfp/releases) 下载对应系统的压缩包（支持 Windows / macOS / Linux，`amd64` 与 `arm64`），解压后得到单个 `modelfp`（Windows 为 `modelfp.exe`），放入 `PATH` 目录即可运行，无需安装 Node、Python 或 Bun。

### 方式二：从源码安装

```bash
go install github.com/hunxuankai/modelfp/cmd/modelfp@latest
```

## 快速上手

日常使用记住这几条命令就够了：

```bash
# 1. 检测 Codex 默认配置（~/.codex/config.toml 当前供应商）
modelfp codex

# 2. 列出本机所有 Codex Profile，并检测指定 Profile
modelfp -L
modelfp -P my-provider

# 3. 批量对比多个 Codex Profile，或一次检测全部
modelfp -P a,b
modelfp -A

# 4. 检测 Claude Code（默认配置，或指定 settings JSON 文件）
modelfp claude
modelfp claude -S work.json

# 5. 一览本机发现的所有 Codex / Claude Code 配置
modelfp list

# 6. 一键更新程序本体与最新指纹库
modelfp update
```

## 好用细节

### 报错清爽不刷屏

- 多道采样题遇到同一原因失败时，会自动去重合并，默认只保留清晰的单行错误摘要。
- 在交互终端里按 `D` 键即可随时展开或收起完整报错详情，展示前会自动对密钥等敏感信息脱敏。
- 在脚本管道、非 TTY 环境或开启 `--json` 时会自动切为纯文本 / JSON 输出，不卡交互。

### 常用参数速查

| 参数 / 命令 | 说明 |
| --- | --- |
| `-m, --model <name>` | 覆盖本次检测请求的模型名 |
| `-e, --effort <level>` | 覆盖推理强度档位 |
| `-c, --count <1-3>` | 每个目标采样的挑战题数（默认 `3`） |
| `-p, --parallel <1-3>` | 单个目标内的并发采样数（默认 `3`） |
| `--json` | 向标准输出打印完整结构化 JSON 报告 |
| `-o, --output <file>` | 将完整 JSON 报告保存到指定文件 |
| `modelfp analyze <report.json>` | 使用最新指纹库对历史报告 JSON 离线重新评分 |

## 自动更新

- **指纹库自动更新**：无需升级软件，内置官方 `lmfpd` 引擎会自动拉取并缓存最新指纹库（内置官方源与国内镜像），默认每 6 小时在后台静默检查更新。想立即同步最新指纹库，可执行 `modelfp update --data`。
- **程序一键更新**：运行 `modelfp update`（或仅升级程序本体 `modelfp update --self`）会自动检查最新 GitHub Release、校验 `SHA-256` 并原地完成升级；加上 `--check` 可仅检查是否有更新。

## 注意事项与致谢

- 模型指纹检测属于参考库范围内的统计推断，结果仅供排查参考，不构成绝对身份证明。
- 检测强推理模型（如默认 `max` 档位）时，建议加 `-e low`：速度更快，且能避免过度思考构造均匀随机序列触发 `Not a model reply`。
- Codex 默认使用 `--transport auto`：优先调用官方 `codex exec`，遇到中转站返回 HTTP 403 客户端限制时自动回退至官方 `codex app-server`；也可显式指定 `--transport cli` 或 `--transport app-server`。
- 衷心感谢 [Ikaleio/dubias](https://github.com/Ikaleio/dubias) 项目及其官方 `lmfpd` Go SDK 提供的检测引擎与指纹数据支持。
- 本项目基于 [MIT License](./LICENSE) 开源。
