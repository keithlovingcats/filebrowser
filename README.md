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

官方文档：<https://filebrowserquantum.com/>。上游原始 README 的快照见 [README.upstream.md](README.upstream.md)。

## 本分支做了什么

**场景**：本地网络下载大模型很慢，VPS 带宽快但磁盘比文件小。思路是先在 VPS 上分片下载，每片下好后取回本地，确认后删除再下下一片，最后在本地合并并校验。VPS 上任意时刻只占一个分片的空间，文件大小不再受 VPS 磁盘限制；全程在浏览器里点按钮完成。

### 1. 分片中转下载（VPS 端，仅管理员）

工具页 `Tools → 分片中转下载`：

- 输入链接、source、目录，**预览**总大小和建议分片（按剩余空间自动算），创建任务
- 逐片下载：HTTP Range，流式写入 `.tmp`，完成后改名为 `文件名.partNNNN`，计算 SHA256 写入 `文件名.manifest.json`
- **分片内断点续传**：断连自动重试 3 次并从已下载位置继续；进程重启后也能续传
- 每片下完页面变为“待确认”，显示文件名、大小、SHA256；在文件列表取回后点“确认并开始下载下一片”
- 上游文件变化（ETag / Last-Modified）、签名链接过期（更换链接）、本地分片损坏（重下指定分片）都有对应处理
- 安全：只允许 http/https；拨号时拒绝回环、内网、链路本地地址（防 SSRF 与 DNS rebinding）；路径复用 Quantum 的 scope 校验；链接和自定义 Header 只存在状态文件里，不进清单、不进日志

### 2. 合并分片（本地端，Windows / Linux / macOS）

在文件列表选中全部分片（全是 `.partNNNN` 时），右键 **Merge parts / 合并分片**：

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
  选中全部分片 ──► 右键“合并分片” ──► 逐片校验 SHA256 ──► 完整文件
```

## 快速开始

### Docker（linux/amd64 镜像，Mac / Linux 上运行）

```sh
./run.sh            # 首次运行：构建前端和 linux/amd64 二进制，打镜像，启动 → http://localhost:8080
./run.sh save       # 导出镜像 tar，拷到服务器后 docker load -i 即可
```

镜像固定为 **linux/amd64**，与宿主机架构无关；在 Apple Silicon 的 Mac 上构建很快（二进制在宿主机交叉编译，容器内不编译），但容器本身以模拟方式运行。运行时生成 `data/config.yaml`（可随意修改）和 `files/` 作为默认 source，首次启动时终端会打印生成的管理员密码。

### Windows 本地

```powershell
.\run.ps1                       # 构建并运行 → http://127.0.0.1:8080（只监听本机）
.\run.ps1 -Docker               # 或者：构建 linux/amd64 镜像并在 Docker Desktop 里运行
```

不需要 make 或 Git Bash。把分片和清单放进 `files\` 目录（或把它配成 source 的任何目录），浏览器里右键合并。

### 只构建产物

```sh
scripts/build-relay.sh          # backend/dist/relay/ 下 5 个目标 + SHA256SUMS
PLATFORM=linux/amd64 scripts/e2e-relay.sh   # 真实演练：容器 + 30 MB 小盘 + 公网文件
```

详细的部署和使用步骤见 [DEPLOY-RELAY.md](DEPLOY-RELAY.md)。

## 代码改动一览

对上游原文件的改动很小，新功能几乎都在独立文件里：

| 端 | 文件 | 改动 |
| --- | --- | --- |
| 后端 | `internal/relay/`（新） | 任务管理器、探测与下载、SSRF 防护、路径与文件名、状态文件、清单、合并，47 个测试 |
| 后端 | `internal/web/relay.go`（新） | 9 个 HTTP handler |
| 后端 | `internal/web/httpRouter.go` | 一段路由（9 行） |
| 后端 | `internal/app/wire.go`、`cmd/root.go` | 启动时 `relay.Init`，关闭时 `Close` |
| 前端 | `views/tools/RelayDownload.vue`、`api/relay.js`（新） | 工具页与 API 封装 |
| 前端 | `components/prompts/MergeParts.vue`（新） | 合并弹窗 |
| 前端 | `components/ContextMenu.vue` | “合并分片”菜单项 |
| 前端 | `utils/constants.ts`、`utils/toolAccess.js`、`views/Tools.vue`、`components/prompts/Prompts.vue`、`components/tools/ToolsAccessEditor.vue`、`api/index.js` | 注册工具页、`adminOnly` 标记、注册弹窗 |
| 前端 | `i18n/locales/*.json` | 28 个语言文件新增三组文案（zh-cn、zh-tw 已翻译，其余英文） |

接口契约、数据格式（清单、状态文件）、各项决策的默认值都写在 [todo.md](todo.md) 第 18 节。

## 同步上游

`main` 只用来跟踪上游，所有改动在开发分支上。升级时：GitHub 上 Sync fork → 开发分支 `git merge main`。冲突热点是上表中“对上游原文件的改动”那几处和 28 个语言文件；`README.md` 以本分支为准。

## 开发与验证

```sh
make setup        # 安装依赖（Go 版本以 backend/go.mod 为准，Node 26+，npm 11.20+）
make check-all    # 后端 lint + 测试、前端 lint + 类型检查 + i18n + 测试 + 图标
make build        # 构建前端并编译后端（嵌入前端）
```

## 相关文档

- [todo.md](todo.md)：需求、接口与数据契约、决策记录、测试覆盖情况、里程碑状态
- [DEPLOY-RELAY.md](DEPLOY-RELAY.md)：VPS 与 Windows 的部署、使用、回滚、升级上游
- [README.upstream.md](README.upstream.md)：上游 README 快照
