<div align="center">

  [![Upstream](https://img.shields.io/badge/upstream-gtsteffaniak%2Ffilebrowser-1672af6a-blue)](https://github.com/gtsteffaniak/filebrowser)
  [![Apache-2.0 License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://www.apache.org/licenses/LICENSE-2.0)

  <img width="150" alt="FileBrowser Quantum logo" src="https://github.com/user-attachments/assets/c40b22c9-33da-47b7-bc4c-ce69bb5cc174">
  <h3>FileBrowser Quantum · 分片中转下载版</h3>
  在 [FileBrowser Quantum](https://github.com/gtsteffaniak/filebrowser) 上二次开发，新增“分片中转下载”和“合并分片”。
  <br/><br/>
  <img width="800" alt="FileBrowser Quantum 文件列表（上游截图，深色模式）" src="https://filebrowserquantum.com/images/generated/listing/view-mode-normal-dark.jpg">
</div>

## 原项目

[FileBrowser Quantum](https://github.com/gtsteffaniak/filebrowser) 是一个免费、开源自托管的网页文件管理器：单个二进制（Go 后端 + Vue 前端），通过 `config.yaml` 配置。它是原版 filebrowser/filebrowser 的大幅重写版（原版已归档），主要特点：

- 多 source 配置，细粒度权限（按用户、用户组、source 路径）
- 登录方式：密码 + 2FA、OIDC、LDAP、JWT、反向代理认证
- 实时索引与搜索、缩略图（office、视频、3D 模型）、在线预览与编辑、WebDAV
- 可定制的分享、API Token 与 Swagger 文档

官方文档：<https://filebrowserquantum.com/>。

## 本分支做了什么

**场景**：本地网络下载大模型很慢，VPS 带宽快但磁盘比文件小。思路是先在 VPS 上分片下载，每片下好后取回本地，确认后删除再下下一片，最后在本地合并并校验。VPS 上任意时刻只占一个分片的空间，文件大小不再受 VPS 磁盘限制；全程在浏览器里点按钮完成。

### 1. 分片中转下载（VPS 端，仅管理员）

侧栏入口 `分片中转下载`（仅管理员；不管侧栏链接有没有自定义都直接可见，Tools 页里也保留一张卡）：

- 输入链接、source、目录，**预览**总大小和建议分片（按剩余空间自动算），创建任务
- 逐片下载：HTTP Range，流式写入 `.tmp`，完成后改名为 `文件名.partNNNN`，计算 SHA256 写入 `文件名.manifest.json`
- **分片内断点续传**：断连自动重试 3 次并从已下载位置继续；进程重启后也能续传
- 每片下完页面变为“待确认”，显示文件名、大小、SHA256；在文件列表取回后点“确认并开始下载下一片”
- 上游文件变化（ETag / Last-Modified）、签名链接过期（更换链接）、本地分片损坏（重下指定分片）都有对应处理
- 安全：只允许 http/https；拨号时拒绝回环、内网、链路本地地址（防 SSRF 与 DNS rebinding）；路径复用 Quantum 的 scope 校验；链接和自定义 Header 只存在状态文件里，不进清单、不进日志

### 2. 合并分片（本地端，Windows / Linux / macOS）

两种入口：侧栏的 **合并分片** 页面（选分片所在的文件夹，它按文件名分组列出分片，点一组的“合并”）；或者在文件列表里选中全部分片（全是 `.partNNNN` 时）右键 **合并分片**。两种入口打开的是同一个弹窗：

- 检查同一基础文件名、序号从 0001 连续，列出缺少哪几片（漏选的也会提示）
- 逐片流式合并并校验 SHA256，不一致立即中止并指出第几片，原分片不动
- 先写 `.merging`，全部成功后改名；可选合并后删除分片，或边合并边删除（省磁盘）
- 没有清单时提示风险，确认后可合并但不校验

### 流程

```
VPS 上的 filebrowser（本分支）
  工具页 ──► 分片下载 ──HTTP Range──► 上游站点
                 │
                 ▼
      /relay/模型.part0001 … /relay/模型.part000N + 模型.manifest.json
                 │
  在文件列表把分片下载到本地 ──► 回到页面点“确认” ──► 删除该片 ──► 下一片

本地的 filebrowser（同一个程序，Windows 版）
  侧栏“合并分片”页 / 选中分片右键 ──► 合并弹窗 ──► 逐片校验 SHA256 ──► 完整文件
```

## 快速开始

### 本机运行（不用 Docker）

```sh
make run           # 构建前端和后端，停掉上一个本机实例，前台运行 → http://127.0.0.1:8088
```

配置和数据在 `~/filebrowser-local`（首次运行自动生成，source 默认 `~/Downloads`，可随意修改；首次启动终端会打印生成的管理员密码）。

### 构建部署产物

```sh
make deploy        # linux/amd64 镜像 tar、windows/amd64 exe、SHA256SUMS → deploy/out/（不进 git），给 deploy/ 里的脚本用
make help         # 这些目标的说明和可调的变量
```

镜像只在构建时用到 Docker（二进制在宿主机交叉编译，容器内不编译，Apple Silicon 的 Mac 上也很快）；本机运行不用 Docker。

### 部署前的演练

```sh
make deploy                               # 部署产物：linux/amd64 镜像 tar、windows/amd64 exe、SHA256SUMS → deploy/out/
scripts/e2e-relay.sh                      # 真实链路演练：Docker 容器 + 30 MB 小盘 + 公网文件（PLATFORM=linux/amd64 可切 amd64）
```

`make deploy` 内部用 `scripts/build-relay.sh` 做交叉编译（前端只构建一次），再用 `_docker/Dockerfile.relay` 把二进制拷进 alpine 运行时镜像；镜像只在构建时用到 Docker，本机运行不用。

部署用的配置、脚本和分机器说明在 [deploy/](deploy/README.md)（Mac 构建 → VPS 部署 → Windows 合并）；更详细的部署和使用步骤见 [DEPLOY-RELAY.md](DEPLOY-RELAY.md)。

## 代码改动一览

对上游原文件的改动很小，新功能几乎都在独立文件里：

| 端 | 文件 | 改动 |
| --- | --- | --- |
| 后端 | `internal/relay/`（新） | 任务管理器、探测与下载、SSRF 防护、路径与文件名、状态文件、清单、合并，55 个测试（含 12 个 review 后的回归测试） |
| 后端 | `internal/web/relay.go`（新） | 9 个 HTTP handler，7 个 handler 级测试（`relay_test.go`、`relay_fixes_test.go`） |
| 后端 | `internal/web/httpRouter.go` | 一段路由（9 行） |
| 后端 | `internal/app/wire.go`、`cmd/root.go` | 启动时 `relay.Init`，关闭时 `Close` |
| 后端 | `internal/database/users/tool_id.go` | 登记两个工具 id（`relayDownload` 仅管理员、不进策略目录；`mergeParts` 进策略目录） |
| 前端 | `views/tools/RelayDownload.vue`、`api/relay.js`（新） | 工具页与 API 封装 |
| 前端 | `components/prompts/MergeParts.vue`（新） | 合并弹窗 |
| 前端 | `views/tools/MergePartsTool.vue`、`utils/partFiles.js`（新） | “合并分片”页面（侧栏入口）：扫描文件夹、按文件名分组 |
| 前端 | `components/ContextMenu.vue` | “合并分片”菜单项 |
| 前端 | `utils/constants.ts`、`utils/toolAccess.js`、`views/Tools.vue`、`components/sidebar/Links.vue`、`components/prompts/Prompts.vue`、`components/tools/ToolsAccessEditor.vue`、`api/index.js` | 注册两个工具页、`adminOnly` 和 `sidebar` 标记、侧栏入口、注册弹窗 |
| 前端 | `i18n/locales/*.json` | 28 个语言文件新增三组文案（zh-cn、zh-tw 已翻译，其余英文） |
| 构建 | `makefile`、`deploy/`（新） | `make run`（本机运行）、`make deploy`（部署产物）；VPS 和 Windows 的配置、脚本与说明 |

接口契约和数据格式（清单 `*.manifest.json`、状态文件 `relay-task.json`、`.partNNNN` 命名）以 `backend/internal/relay/` 里的注释和 [DEPLOY-RELAY.md](DEPLOY-RELAY.md) 为准。

## 同步上游

`main` 只用来跟踪上游，所有改动在开发分支上。升级时：GitHub 上 Sync fork → 开发分支 `git merge main`。冲突热点是上表中“对上游原文件的改动”那几处和 28 个语言文件；`README.md` 以本分支为准。

## 开发与验证

```sh
make setup        # 安装依赖（Go 版本以 backend/go.mod 为准，Node 26+，npm 11.20+）
make check-all    # 后端 lint + 测试、前端 lint + 类型检查 + i18n + 测试 + 图标
make build        # 构建前端并编译后端（嵌入前端）
make run          # 本机一键：构建前端和后端、停掉上一个本机实例、前台运行 → http://127.0.0.1:8088（Ctrl+C 停止）
```

## 相关文档

- [deploy/](deploy/README.md)：三台机器各自的配置、脚本和说明（Mac 用 `make deploy` 构建、VPS 用 `vps/deploy.sh` 部署、Windows 用 `windows/run.cmd` 合并）
- [DEPLOY-RELAY.md](DEPLOY-RELAY.md)：VPS 与 Windows 的部署、使用、回滚、升级上游
