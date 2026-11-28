# 分片中转下载工具 需求与计划书

基于 FileBrowser Quantum 二次开发 ｜ 版本 v1.2 ｜ 2026-11-27

> v1.2 变更：按 Quantum 源码（1672af6a，Beta/v2.2.0）核实了全部假设，修正了 FR-01、FR-02、FR-30 等条目的措辞；新增 FR-18、FR-29、FR-33；补上分片内断点续传、探测上游的实现细节、合并接口的权限检查；更新了开发计划和改动点清单。代码、接口和文案中的功能代号统一为 `relay`，原因见第 9 节。新增第 18 节附录：7 个开发决策的默认值、manifest 和状态文件的完整格式、9 个接口的请求体和响应体、后端模块结构、前端页面要素。开发时先读第 18 节。

## 1. 背景与目标

**背景**：本地网络下载大模型文件很慢，VPS 带宽很快，所以希望先在 VPS 上下载，再从 VPS 拉回本地。但模型文件往往比 VPS 剩余磁盘还大，无法整体落盘。VPS 上已经部署了 HTTPS 的 filebrowser，可以直接作为“从 VPS 取文件到本地”的出口。

**目标**：在 FileBrowser Quantum（gtsteffaniak/filebrowser，下文简称 filebrowser）源码上二次开发。原版 filebrowser/filebrowser 已于 2026 年 8 月 31 日归档，所以改用仍在维护的 Quantum。新增两个功能：

1. **分片中转下载（VPS 端）**：输入下载链接和分片大小（默认按剩余磁盘空间自动计算），按分片逐片下载。每片下完后暂停，等我用 filebrowser 把它下载到本地，点“确认”后删除该分片，再继续下一片。
2. **分片合并（Windows 端）**：同一套代码编译出 Windows 版，在本地选中全部分片，合并成原文件并校验完整性。

**成功标准**：

- 任意时刻 VPS 上最多只占用一个分片的空间，文件大小不再受 VPS 磁盘限制。
- 合并出的文件与源文件逐字节一致（每片 SHA256 校验通过，总大小一致）。
- 全程在浏览器里点按钮完成，不需要登录 VPS 敲命令。

## 2. 范围

| 范围内（v1） | 范围外（v1 不做） |
| --- | --- |
| 单任务分片下载，手动确认 | 多任务并发、任务队列 |
| 基于 HTTP Range 的上游 | BT、磁力、FTP、不支持 Range 的站点 |
| 分片清单和 SHA256 校验 | 提升 VPS 到本地的传输速度（沿用 filebrowser 下载，可自行配合 IDM、aria2） |
| Windows 端选中分片合并 | 自动检测本地下载完成并自动确认（列入后续扩展） |
| 管理员权限控制 | 多用户、权限分级 |

## 3. 使用场景

- **场景 A，正常流程**：下载一个 80 GB 的模型，VPS 剩余 20 GB。输入链接，系统建议每片约 9.5 GB，共 9 片。逐片下载到 VPS，每片下载到本地后点确认，VPS 自动删除该片并继续。
- **场景 B，中途失败**：第 5 片下载时上游断连。页面显示失败，已完成的 1 到 4 片不受影响，点“重试”只重下第 5 片。
- **场景 C，本地合并**：全部分片和 manifest 文件都在 Windows 的同一文件夹里。运行 filebrowser.exe，选中全部分片，点“合并分片”，得到完整模型文件并显示校验结果。

## 4. 功能需求

优先级说明：P0 为必须，P1 为应该有，P2 为可选。

### 4.1 分片下载（VPS 端）

| 编号 | 需求 | 优先级 |
| --- | --- | --- |
| FR-01 | 新增“分片中转下载”页面，注册为工具页（路由 `/tools/relayDownload`），入口出现在侧栏的工具链接里，仅管理员可见。Quantum 的侧栏是导航栏，链接列表是用户数据，没有硬编码的入口位置；注册为工具页不需要改路由。工具访问默认对所有用户开放，所以要在组件内用 `getters.isAdmin()` 拦截，非管理员显示 403 | P0 |
| FR-02 | 输入项：下载链接（必填）、存放位置（先选 source，再填目录，默认 `/relay`；目录必须在该用户对此 source 的 scope 内，且该 source 的 `create` 权限已开启）、分片大小 MB（可选，留空则自动）。Quantum 的 scope 和权限属于用户（`BackendScope`），不属于 source；每个用户对每个 source 只有一条 scope | P0 |
| FR-03 | 开始任务时先探测上游：发 `Range: bytes=0-0` 请求，总大小从响应头 `Content-Range` 取（此时 `Content-Length` 是 1，不能用）；文件名从 `Content-Disposition` 取，没有则取 URL 路径并去掉查询参数；要求返回 206，返回 200 说明上游忽略了 Range，视为不支持并报错；请求带 `Accept-Encoding: identity`，避免压缩破坏字节偏移；跟随重定向（模型站点常 302 到 CDN），每一跳都做 SSRF 检查 | P0 |
| FR-04 | 页面显示存放目录所在磁盘的剩余空间、本次分片大小、总片数，创建任务前可调整 | P0 |
| FR-05 | 校验分片大小：超过“可用空间减去预留空间”时拒绝，并提示最大允许值 | P0 |
| FR-06 | 逐片下载：同一时刻只下载一片，由我点“下载第 N 片”触发 | P0 |
| FR-07 | 下载进度：已下载字节、百分比、实时速度 | P1 |
| FR-08 | 分片命名为 `文件名.partNNNN`（4 位序号，从 0001 开始）；下载过程中写 `.tmp`，完整后才改名 | P0 |
| FR-09 | 每片下载完成后计算 SHA256 并写入清单 | P0 |
| FR-10 | 分片完成后状态变“待确认”，页面显示分片文件名、大小、SHA256，并提供跳转到文件列表的入口 | P0 |
| FR-11 | “确认”按钮：删除该分片，指针移到下一片，释放磁盘；点击前二次确认，因为不可恢复。二次确认弹窗默认勾选“确认并开始下载下一片”，取消勾选则只确认、回到 idle，这样每片只点一次 | P0 |
| FR-12 | 全部分片完成后提示“请把 manifest 文件也下载到本地” | P0 |
| FR-13 | 某片失败可单独重试，不影响已完成的分片；可配置自动重试 3 次（指数退避），每次重试按 FR-18 从已下载位置续传 | P0 |
| FR-14 | 取消任务：清理 `.tmp` 和未确认的分片，需二次确认 | P1 |
| FR-15 | 支持为上游请求自定义 Header（如 Authorization），用于私有模型或需要 token 的链接 | P1 |
| FR-16 | 更换链接：签名 URL 过期时可替换链接继续任务，系统校验新链接的总大小与原任务一致 | P1 |
| FR-17 | 重新下载指定序号的已确认分片（本地分片丢失或校验失败时使用），并保证与清单中的 SHA256 一致。只在 idle 状态允许（此时磁盘上没有待确认的分片），避免同时占用两片空间；其他状态下先提示用户处理当前分片 | P1 |
| FR-18 | 分片内断点续传：重试或重启后，若 `.tmp` 存在且任务记录的 ETag 未变，从 `.tmp` 当前长度继续下载（`Range: bytes=<已下载字节>-`），不从头重下。10 GB 一片要跑几小时，没有续传时断一次就重下 10 GB。只有上游不支持续传或 ETag 已变时才删除 `.tmp` 重来 | P0 |

### 4.2 清单文件（manifest）

与分片放在同一目录，命名为 `文件名.manifest.json`，任务创建时生成，每完成一片更新一次。字段：

- `version`：清单格式版本，便于以后升级
- `name`：过滤后的文件名（18.1 的 D-04），也就是分片的基础名
- `originalName`：过滤前的原始文件名，仅供展示
- `size`：文件总字节数
- `chunk`：分片字节数（最后一片可能更小）
- `total`：总片数
- `hashes`：按序号排列的每片 SHA256 数组，未完成的片为 `null`
- `etag`、`lastModified`：上游文件的 ETag 和 Last-Modified 原值（若有），用于检测源文件是否变化
- `createdAt`：任务创建时间

完整示例和每个字段的规则见 18.2。

清单不写入下载链接和任何 token。

### 4.3 分片合并（Windows 端）

| 编号 | 需求 | 优先级 |
| --- | --- | --- |
| FR-20 | 在文件列表中选中 `.partNNNN` 文件后，弹出菜单里出现“合并分片”选项；选中项包含非分片文件时不显示 | P0 |
| FR-21 | 合并前检查：同一基础文件名、序号从 0001 起连续；缺片时提示缺少哪几片 | P0 |
| FR-22 | 自动读取同目录下的 manifest，逐片比对 SHA256；没有 manifest 时提示风险，允许跳过校验继续合并 | P0 |
| FR-23 | 先写 `.merging` 临时文件，全部成功后改名为最终文件名，避免留下半成品 | P0 |
| FR-24 | 合并进度：已处理字节、总字节、百分比 | P1 |
| FR-25 | 合并结束后校验总大小与 manifest 一致 | P0 |
| FR-26 | 可选“合并成功后删除分片” | P1 |
| FR-27 | 合并前检查本地磁盘空间（需要约等于全部分片之和），不足则提示 | P1 |
| FR-28 | 可选“边合并边删除分片”模式，节省空间；每片校验通过后再删；失败后无法重来，需明确风险提示。大模型场景下本地磁盘同样紧张（分片加完整文件要两倍空间），所以从 P2 提前到 P1 | P1 |
| FR-29 | 合并接口检查该用户对此 source 的权限：读分片要 `download`，写目标文件要 `create`，勾选“删除分片”时要 `delete`；不能只要求登录。目标文件已存在时拒绝合并并提示，不覆盖 | P0 |

### 4.4 状态持久化与恢复

| 编号 | 需求 | 优先级 |
| --- | --- | --- |
| FR-30 | 任务状态保存到磁盘 JSON，放在数据库同目录（默认 `filebrowser.sqlite` 所在目录），权限 600；Quantum 的数据库是 SQLite，`settings` 表是 key/value 结构，想改存进去时用 `SaveSetting` 即可，不用新建表。filebrowser 重启后能恢复当前任务 | P0 |
| FR-31 | 重启时若某片处于“下载中”，自动标记为“失败，可重试”；`.tmp` 保留，重试时按 FR-18 续传。只有 `.tmp` 损坏或上游 ETag 已变时才清理 | P0 |
| FR-32 | 页面每 1 到 2 秒轮询状态，刷新页面或换浏览器后仍能看到当前进度 | P0 |
| FR-33 | 分片写完并改名后，主动调用索引的 `idx.RefreshDirectory` 刷新该目录，让分片立刻出现在文件列表里。Quantum 没有 fsnotify，索引是 5 分钟起步的周期重扫，不主动刷新用户要等 5 分钟才能看到分片。`.tmp` 用 source 规则里的 `FileEndsWith: ".tmp"` 排除，避免被当作可下载文件 | P0 |

## 5. 非功能需求

| 类别 | 要求 |
| --- | --- |
| 性能 | 流式读写，内存占用与分片大小无关（约 1 MB 缓冲）；下载速度应接近 VPS 带宽 |
| 可靠性 | 分片原子落盘（先 `.tmp` 再改名）；全程有 SHA256 校验；状态可恢复 |
| 安全 | 仅管理员可用；沿用 filebrowser 登录和 HTTPS；拒绝内网和本机地址（防 SSRF）；日志不记录 token |
| 兼容 | VPS 端 Linux（amd64 或 arm64），本地 Windows amd64；原有 filebrowser 功能不受影响 |
| 可维护 | 新增代码放在独立文件；对上游原文件的改动控制在少数几个位置（后端 3 个文件共 30 行，前端 8 个文件，再加 28 个 i18n 语言文件），清单见第 14 节，方便以后合并上游更新 |
| 易用 | 界面文案为中文；关键操作有二次确认；错误信息可读 |

## 6. 总体方案

```
VPS 上的 filebrowser（二开版）
  分片下载页面 ──► 分片下载模块 ──HTTP Range──► 上游站点
                         │
                         ▼
               写入 /relay/xxx.partNNNN 和 xxx.manifest.json
                         │
   我在文件列表里把分片下载到本地（浏览器、IDM 或 aria2）
                         │
   回到页面点“确认” ──► 删除该分片 ──► 下载下一片

Windows 上的 filebrowser（同一份代码编译的 exe，在 config.yaml 里把分片目录配为 source）
  文件列表选中全部分片 ──► “合并分片” ──► 校验 ──► 完整文件
```

**要点**：

1. 同一份代码库、两个编译目标：Linux 版部署到 VPS，Windows 版放在本地。两边功能都在，各用各的。
2. 后端：新增独立的 relay 模块（任务管理器、下载、合并、SSRF 防护），并在路由中注册新接口；磁盘剩余空间直接用现成的 `fileutils.GetFreeSpace`，不用新写。
3. 前端：新增“分片中转下载”工具页；在文件列表选中分片时，于弹出菜单里增加“合并分片”入口和弹窗。
4. 分片文件直接写入已配置的 source 目录，所以我下载它们用的就是 filebrowser 原有的下载功能。
5. 任务状态存为 JSON 文件，放在 filebrowser 数据库所在目录；也可以改存进它的 SQLite 数据库，M0 阶段评估。

## 7. 核心流程

### 7.1 下载任务状态机

| 状态 | 含义 | 可进行的操作 |
| --- | --- | --- |
| idle | 等待下载当前分片 | 下载第 N 片、取消任务 |
| downloading | 正在下载当前分片 | 查看进度 |
| ready | 分片已完成，等待我下载到本地 | 确认并下载下一片、仅确认、重新下载 |
| error | 当前分片失败 | 重试、更换链接、取消任务 |
| finished | 所有分片都已确认 | 查看结果 |

流转：`idle → downloading → ready → （确认并下载下一片）→ downloading → … → finished`；只点“确认”时 `ready → idle`。`downloading` 期间断连，在 `downloading` 内从已下载位置续传；续传 3 次仍失败才进入 `error`，重试后回到 `downloading`。

### 7.2 单个分片的处理步骤

1. 计算本片字节范围（起点 = 序号 × 分片大小；终点不超过文件总大小）。
2. 发起带 Range 头的请求（首次为 `bytes=起点-终点`；续传为 `bytes=起点+已下载字节-终点`），要求返回 206，并核对响应的 `Content-Range` 起止与请求一致；若上游返回其他状态码则失败。
3. 流式写入 `.tmp`，同时累计 SHA256。
4. 校验实际写入字节数等于预期。
5. 改名为 `.partNNNN`，把哈希写入清单，状态变为 ready。

### 7.3 合并流程

1. 检查该用户对此 source 的 `download` 和 `create` 权限（勾选删除分片时还要 `delete`）；目标文件已存在则拒绝（FR-29）。
2. 读取选中的分片，按序号排序，检查连续性。
3. 读取 manifest（若存在）。
4. 依次读取每片，写入 `.merging` 文件，同时计算该片 SHA256，与清单比对，不一致立即中止并指出是哪一片。
5. 全部完成后校验总大小，改名为最终文件，按选项删除分片。

## 8. 默认分片大小算法

- 可用空间 = 存放目录所在分区的剩余空间 − 预留空间（默认 1 GB，可配置）
- 默认分片 = 可用空间 × 安全系数（默认 50%，可配置），向下对齐到 64 MB
- 下限 64 MB，上限为文件总大小
- 若手动输入的分片超过“可用空间”，拒绝并提示上限

**示例**：剩余 20 GB，预留 1 GB，可用 19 GB，乘 50% 得 9.5 GB，对齐后仍为 9.5 GB。80 GB 的文件共 9 片。

**为什么要留余量**：filebrowser 自身数据、系统日志、其他程序都会占用空间；上游返回的数据量也可能略有偏差。系数取 50% 比较稳妥，空间非常紧张时可调小，空间宽裕时可调大以减少片数。

## 9. 接口设计（概要）

| 方法 | 路径 | 说明 | 权限 |
| --- | --- | --- | --- |
| POST | /api/relay/start | 创建任务（探测上游、计算分片、写清单）；请求带 `dryRun: true` 时只探测和计算、不建任何文件，用于 FR-04 创建前预览 | 管理员（`withAdmin`） |
| POST | /api/relay/next | 开始下载当前分片 | 管理员（`withAdmin`） |
| POST | /api/relay/confirm | 确认已下载到本地，删除该分片；可附带“同时开始下一片” | 管理员（`withAdmin`） |
| POST | /api/relay/retry | 重试失败的分片；可附带指定序号重下已确认分片 | 管理员（`withAdmin`） |
| POST | /api/relay/url | 更换下载链接 | 管理员（`withAdmin`） |
| POST | /api/relay/cancel | 取消任务并清理 | 管理员（`withAdmin`） |
| GET | /api/relay/status | 查询任务状态、进度、剩余空间 | 管理员（`withAdmin`） |
| POST | /api/relay/merge | 提交合并任务（分片列表、是否删除分片） | 登录用户，且对该 source 有 `create` 权限（勾选删除分片时要 `delete`） |
| GET | /api/relay/merge/status | 查询合并进度和结果 | 登录用户，且必须是发起这次合并的同一个用户（读别人的作业 403） |

路径用 `relay` 而不是 `chunk`：Quantum 前端已经有 chunked download（浏览器端分块下载，设置项 `downloadChunkSizeMb`，函数 `chunkedRangeDownloadToBlob`），再用 `chunk` 会让两个概念在代码里混在一起。分片文件名仍是 `.partNNNN`，不受影响。路由集中在 `backend/internal/web/httpRouter.go` 的 `configureHTTPRouter` 一个函数里，用 Go 1.22 的 `http.ServeMux` 写法，加 9 行即可；handler 签名固定为 `func(w, r, d *Context) (int, error)`。

## 10. 异常与边界处理

| 场景 | 处理方式 |
| --- | --- |
| 上游不支持 Range | 创建任务时直接报错，不创建任何文件 |
| 探测时上游对 Range 返回 200 | 视为不支持 Range，报错，不创建任务 |
| 下载中断网或上游 5xx | 自动重试 3 次，每次从 `.tmp` 已下载位置续传；仍失败则标记 error，`.tmp` 保留供手动重试时续传 |
| 上游文件在任务期间变化 | 每次请求比对 ETag 或 Last-Modified，发现变化则报错，提示重新开始 |
| 签名链接过期（403） | 标记 error，提示更换链接（FR-16） |
| VPS 磁盘被其他程序占满 | 写入失败时标记 error，并提示当前剩余空间 |
| filebrowser 重启 | 恢复任务状态，下载中的分片标记为失败，重试时从 `.tmp` 续传 |
| 我忘了确认 | 分片一直保留，页面持续提示；不会自动删除 |
| 点了确认但本地其实没下完 | 确认前二次确认并展示大小与 SHA256 供核对；万一出现，用 FR-17 重新下载该片 |
| 文件大小不能被分片大小整除 | 最后一片按实际剩余大小处理 |
| 文件名含特殊字符或与已有文件重名 | 文件名做安全过滤；重名时提示覆盖或改名 |
| 重复创建任务 | 同一时刻只允许一个任务，已有未完成任务时拒绝新任务 |
| 合并时缺片、序号不连续 | 列出缺失序号，不开始合并 |
| 合并时目标文件已存在 | 拒绝合并并提示，不覆盖 |
| 分片写完后文件列表里看不到 | 索引是周期重扫，不会自动发现新文件；改名后主动调 `idx.RefreshDirectory`（FR-33） |
| 合并时某片校验失败 | 中止并指出分片序号，删除 `.merging` 临时文件，原分片保持不动 |
| 合并时本地磁盘不足 | 合并前提示；可改用“边合并边删除”模式 |

## 11. 安全设计

1. **访问控制**：下载类接口仅管理员可调用，合并接口需登录且对该 source 有 `create` 权限（勾选删除分片时要 `delete`，见 FR-29）；全部走 filebrowser 的认证和 HTTPS。
2. **SSRF 防护**：只允许 http 和 https；拒绝回环、内网、链路本地地址，并在重定向后再次检查。Quantum 没有现成的通用防护（只有 OnlyOffice 的主机白名单），这一块要从零写。正确做法是自定义 `http.Transport` 的 `DialContext`，在实际建立连接时检查解析出的 IP，而不是只在解析 URL 后检查一次，否则防不住 DNS rebinding；`CheckRedirect` 里对每一跳重复同样的检查。
3. **路径安全**：存放目录和文件名都必须限制在用户所属 source 及其 scope 内，并遵守目录访问规则。Quantum 的 scope 和权限属于用户（`BackendScope.Permissions`），不在 source 上。复用现有链路：`utils.SanitizePath`（拦 `..`）→ `utils.JoinScopedIndexPath`（拼到用户 scope 下）→ `idx.GetRealPathForMutation`（解析符号链接并做包含性检查），照 `backend/internal/web/resource.go` 里 `ResourcePostHandler` 的写法，不自己 `filepath.Join`。写分片前检查 `create` 权限，确认删除前检查 `delete` 权限。上游近期修复的越权漏洞（绝对路径绕过 scope、符号链接逃逸、绕过目录 DENY 规则）都属于这一类。
4. **凭据保护**：自定义 Header 和 token 只保存在内存或权限为 600 的状态文件中，不写入清单，不输出到日志。
5. **资源保护**：限制单任务；分片大小有上下限；状态文件和日志大小有上限。

## 12. 开发计划

按单人开发估算。M0 包含阅读 Quantum 代码和跑通基线的时间。

| 阶段 | 内容 | 产出 | 预估工期 |
| --- | --- | --- | --- |
| M0 准备 | Fork Quantum 仓库，基于 main 建自己的开发分支；装好 Go 1.27+、Node 26+、npm 11.20+（Windows 另需 Git 提供 bash）；用 make setup 和 make dev 跑通原版；阅读后端 API 路由、source 与 scope 访问控制、前端文件列表菜单的代码，定下改动点。重点读权限模型：它是用户的 `BackendScope`、source 的 `rules`、`state.AccessPermitted` 三层叠加，比原版复杂。Windows 版不用验证构建方式：goreleaser 已含 windows amd64/arm64，`CGO_ENABLED=0`，SQLite 驱动是纯 Go，在 Linux 或 macOS 上直接交叉编译；但官方 CI 不测 Windows，Windows 相关用例要实机做 | 可运行的基线版本。**已完成**（2026-11-27）：本机用 Homebrew 升级到 Go 1.27.4、Node 26.13.1、npm 11.20.0（此前 Go 1.26、Node 25.9 低于要求）；`make setup`、`make build-frontend`、`make build-backend`、`make lint-backend`、`make lint-frontend` 全部通过；`windows/amd64`、`windows/arm64`、`linux/amd64`、`linux/arm64` 四个目标交叉编译成功；完整二进制启动后前端页面、静态资源、relay 接口均正常。`make dev`（Vite HMR 加 Air）未单独跑，M2 做前端时再验证 | 1 到 2 天 |
| M1 后端下载核心 | 上游探测（`bytes=0-0`、`Content-Range`、`identity`）、分片大小计算、分片下载与哈希（含分片内断点续传 FR-18）、清单、状态机、任务管理器（Quantum 没有通用任务队列，参考 `transcoding.Manager` 自建 goroutine 管理器）、分片完成后刷新索引（FR-33）。磁盘剩余空间直接用现成的 `fileutils.GetFreeSpace`，Windows、Linux、Unix 都已实现，不用新写 | 下载相关接口，可用 curl 跑通。**已完成**（2026-11-27）：`internal/relay` 包加 `internal/web/relay.go`，31 个自动化测试带竞态检测通过，curl 冒烟通过；7 个下载接口就位，merge 的 2 个接口留给 M3。`golangci-lint` 0 issues（Quantum 开了 `govet` 的 `shadow` 检查，新代码要注意内层 `if err :=` 遮蔽外层 `err`）。用例覆盖情况见第 13 节 | 3 天 |
| M2 前端下载页 | 分片中转下载工具页（`/tools/relayDownload`，在 `getTools()` 注册、组件内拦截 admin）、进度展示、确认与重试交互。新增文案先加 `en.json`，跑 `npm run i18n:types`，再同步到全部 28 个语言文件：`npm run i18n:check` 要求每个语言的 key 集合和顺序都与 en.json 一致；可以写脚本把英文兜底复制到非中文语言，`zh-cn.json` 手写。注意模板里不能有裸文本，`t()` 的 key 必须是字符串字面量 | 页面完整可用。**已完成**（2026-11-27）：`views/tools/RelayDownload.vue` 加 `api/relay.js`；工具标记 `adminOnly`，非管理员在工具列表里看不到、也进不去（`toolAccess.js` 加 2 行，工具访问策略编辑器里不再列出）；页面内更换链接和重下分片用内联输入区，不新建 prompt；请求头按每行 `Name: Value` 输入、前端转成 JSON 对象；文案同步到 28 个语言文件（zh-cn、zh-tw 手写，其余英文兜底）；15 个组件测试加 4 个访问控制测试通过，`make lint-frontend`、`make build-frontend` 通过，真实浏览器截图核对过表单和错误提示。有任务的各种状态靠组件测试覆盖，本机无法用浏览器点出来（SSRF 正确拦截回环上游） | 2 天 |
| M3 合并功能 | 合并后端（连续性检查、哈希校验、临时文件、权限检查 FR-29、目标已存在时拒绝）、文件列表弹出菜单里的“合并分片”入口与弹窗、进度展示 | Windows 端可合并。**已完成**（2026-11-27）：`relay/merge.go` 加 2 个 handler 加路由；前端 `ContextMenu.vue` 加“合并分片”项（选中项全是 `.partNNNN` 才出现）、`components/prompts/MergeParts.vue` 弹窗。11 个合并单元测试加 1 个 handler 集成测试加 9 个弹窗组件测试通过；真实浏览器走通了“多选三个分片、右键合并、输出文件 SHA256 与原文件一致、按选项删除分片、文件列表自动刷新”，也验证了只选一片时提示“缺少 0002, 0003”并禁用合并 | 2 到 3 天 |
| M4 健壮性 | 状态持久化与恢复、自动重试（续传）、ETag 检测、更换链接、重下指定分片、SSRF 防护（从零写：自定义 `DialContext` 加每跳重定向检查）与路径防护 | 异常场景全部覆盖。**已完成**（2026-11-27）：这些功能在 M1 实现时已一并落地，M4 做的是逐条核对第 10 节异常表（17 条，每条都有实现和测试），并补上两处缺口：FR-27 合并前磁盘检查的测试（把 `freeSpace` 改成可替换的变量以模拟满盘）、T10 的中文加空格路径测试 | 2 天 |
| M5 联调测试 | 按第 13 节用例全量测试，修复问题；用真实大文件做一次完整演练 | 测试报告。**本机能做的已完成**（2026-11-27）：后端 46 个 relay 相关测试（含 1 个真实 Index 的集成测试、1 个流式内存占用测试）带竞态检测通过，`golangci-lint` 0 issues；前端 24 个新组件和访问控制测试通过，全套 770 个测试通过，`make lint-frontend` 通过；真实浏览器验证了工具页表单、错误提示、合并弹窗和完整合并流程。**真实演练已做**：`scripts/e2e-relay.sh` 把真正要部署的 `filebrowser-linux-arm64` 和 `filebrowser-linux`（amd64）分别放进 Linux 容器，用 30 MB 的 tmpfs 当 source 磁盘（文件是磁盘的 2.2 倍），从公网下载一个公布了 SHA256 的 65 MB 文件，分 6 片走完“下载、文件列表立即可见（T16）、经 filebrowser 下载接口取回并核对哈希、确认删除、磁盘始终不超过一片（T2）”，再用第二个实例通过接口合并，结果与官方公布的 SHA256 一致。**仍待 Windows 实机**：T10 的运行时部分（本机已用 Windows 风格的路径写法走了真实接口，见 `TestRelayMergeHTTPWindowsStyleDir`） | 2 天 |
| M6 打包部署 | 前端构建，编译 Linux 和 Windows 二进制，部署到 VPS，Windows 端试运行 | 上线版本和部署说明。**产物和说明已完成**（2026-11-27）：`scripts/build-relay.sh` 一键产出 `linux/amd64`、`linux/arm64`、`windows/amd64`、`windows/arm64`、`darwin/arm64` 五个目标加 `SHA256SUMS`（带版本号和 `-trimpath -tags analytics`，与 goreleaser 一致），本机验证了 darwin 产物可启动、版本号正确、接口在线；`DEPLOY-RELAY.md` 是可照着敲的部署和使用手册。`scripts/e2e-relay.sh` 可一键重跑真实演练（默认 linux/arm64，`PLATFORM=linux/amd64` 跑 amd64 产物）。**待你操作**：把 Linux 二进制部署到你的 VPS（本机没有 VPS 凭据），在 Windows 实机上跑一次合并 | 0.5 到 1 天 |

**合计约 12 到 16 个工作日**。相比 v1.1：M1 加了断点续传和任务管理器，M2 加了 28 语言 i18n 同步，M4 加了从零写 SSRF；但磁盘空间检测和交叉编译验证两项已经不用做。

**里程碑**：

- 里程碑 1（M2 结束）：VPS 上能完成“输入链接、逐片下载、确认、继续”的完整下载流程。**代码层面已达成**，接口和页面都经过自动化测试与真实浏览器核对；真实下载要在 VPS 上演练。
- 里程碑 2（M3 结束）：Windows 上能把分片合并成完整文件并校验通过。**合并功能已达成**，在 macOS 上用真实浏览器合并出了 SHA256 一致的文件；Windows 实机待跑。
- 里程碑 3（M6 结束）：真实大文件端到端跑通，正式启用。**真实文件的端到端已在 Linux 容器里用两个 Linux 产物跑通**（`scripts/e2e-relay.sh`）；在你的 VPS 上部署后按 `DEPLOY-RELAY.md` 再演练一次即正式启用。

## 13. 测试计划与验收标准

| 编号 | 用例 | 预期结果 |
| --- | --- | --- |
| T1 | 10 MB 小文件，分片 3 MB，走完整流程并合并 | 合并文件与原文件 SHA256 一致 |
| T2 | 文件大小超过 VPS 剩余磁盘的 2 倍 | 全程磁盘占用不超过一个分片加预留空间，合并成功 |
| T3 | 下载分片过程中杀掉 filebrowser 进程再启动 | 状态恢复，该片显示失败，重试后成功 |
| T4 | 上游不支持 Range | 创建任务时报错，无残留文件 |
| T5 | 合并时少选一片 | 提示缺失序号，不开始合并 |
| T6 | 手动改动某个分片的内容后合并 | 校验失败，指出是哪一片，不生成最终文件 |
| T7 | 合并时不带 manifest | 弹出风险提示，确认后可继续合并 |
| T8 | 非管理员账号调用下载接口 | 被拒绝 |
| T9 | 输入内网地址、127.0.0.1、file 协议链接 | 被拒绝 |
| T10 | Windows 路径含中文和空格 | 合并正常 |
| T11 | 下载中途上游断连 | 自动重试，仍失败则进入 error，可手动重试 |
| T12 | 确认后重新下载指定分片 | 新分片哈希与清单一致 |
| T13 | 分片下载到一半时断开上游，再重试 | 从已下载位置续传，不从头重下，最终 SHA256 与清单一致 |
| T14 | 合并时目标文件已存在 | 拒绝合并，原文件不变 |
| T15 | 没有 `create` 权限的用户调用 merge 接口 | 被拒绝 |
| T16 | 分片下载完成后立刻刷新文件列表 | 分片立刻可见，`.tmp` 不可见 |
| T17 | 探测时上游对 Range 返回 200 | 报错，不创建任务 |

**自动化覆盖情况**（M1 完成时，2026-11-27）：

- 已被自动化测试覆盖：T1（`TestFullFlow`，10 MB 分 4 片，每片 SHA256 与源文件对应范围一致）、T3（`TestRestartRecovery`，模拟进程中断后重启，状态恢复为 error，重试从 `.tmp` 续传）、T4（`TestStartRejectsUpstreamWithoutRange`，报错且无残留文件）、T11（`TestRetryAfterError`，自动重试耗尽后进入 error，手动重试续传）、T13（`TestResumeAfterDisconnect`，断连后从已下载位置续传）、T17（同 T4）。
- T8、T9 分两层覆盖：权限由 `TestRelayHTTPPermissions` 和 curl 冒烟（未登录 401、无 `create` 权限 403）覆盖；SSRF 由 `TestClientDialBlocksPrivate`（真实 client 拨号被拒）、`TestValidateURL`、`TestCheckPublicIP` 和 curl 冒烟（`file://`、`127.0.0.1`、带用户名密码的链接均 400）覆盖。
- 额外覆盖的决策和需求：D-01（`TestETagChangeIsFatal`，ETag 变化直接 error 且不重试）、D-05（`TestSingleTaskAndNameClash`）、D-06（`TestDiskSpaceGuard`）、FR-04 预览（`TestDryRunWritesNothing`）、FR-14（`TestCancelCleansUp`）、FR-16（`TestChangeURLChecksSize`）、FR-17（`TestRedownloadConfirmedPart`）。
- `TestRelayHTTPFlow` 用真实的 `indexing.Index` 走完 start 到 finished 的全流程，验证 `GetRealPathForMutation` 路径解析和 handler 全链路。该测试的 source 设了 `IndexingDisabled`，所以 `RefreshDirectory` 在这里是空操作：上游 `indexing.Initialize` 被同步调用时，`setupMultiScanner` 与它启动的调度器 goroutine 之间存在数据竞争（生产环境用 `go Initialize` 启动所以不暴露），禁用索引才能稳定避开。FR-33 的真实刷新效果留给 T16 在真实部署上验证。
- M3 完成后已覆盖：T1 的合并部分（`TestMergeHappyPath`，真实浏览器也验证过）、T5（`TestMergeRefusesMissingParts`，弹窗组件测试和真实浏览器都验证了缺片提示）、T6（`TestMergeAbortsOnHashMismatch`，中止、指出序号、删 `.merging`、分片不动）、T7（`TestMergeWithoutManifestNeedsConfirmation`，后端 428，弹窗二次确认）、T12（`TestRedownloadConfirmedPart`）、T14（`TestMergeRefusesExistingTargetAndBadNames`）、T15（`TestRelayMergeHTTP`，无 `create` 被拒、勾了删除却无 `delete` 被拒）。
- 2026-11-28 全量 code review 之后的回归测试（`backend/internal/relay/regressions_test.go`、`backend/internal/web/relay_fixes_test.go`）：损坏的 `relay-task.json` 不再阻止启动（改名为 `.bad`）、`beginPartLocked` 写盘失败时恢复原状态、source 失效后仍可取消任务、上游停滞超过 `readStallTimeout` 按可重试错误处理、换链接时 ETag/Last-Modified 变化返回 422、溢出的 `chunkSizeMB`/`reserveMB` 和异常大的上游大小返回 400 而不是 panic、`.part0000` 与符号链接分片被拒绝、合并期间新建的同名文件不被覆盖、跨主机重定向不转发自定义 Header、`.tmp` 是符号链接时先删除、重试回到 0 字节时进度归零、`Start`/`ChangeURL` 探测期间 `Status()` 不被阻塞；web 层：缺省 `reserveMB` 取 D-03 默认值、source 只读时仍可取消、经符号链接进入 deny 目录的合并返回 403。
- T2 和 T16 由 `scripts/e2e-relay.sh` 在 Linux 容器里用真实产物和公网文件验证通过（见 M5）；T10 的 Windows 运行时部分仍需实机。开发时本机无法用回环地址做下载测试（SSRF 防护会正确拒绝），所以演练脚本用 Docker 加公网文件。

**验收标准**：

1. 所有 P0 需求全部实现，T1 到 T10、T13 到 T17 全部通过。
2. 用一个至少为 VPS 剩余磁盘 2 倍大小的真实文件完成一次端到端演练，合并结果与源站提供的校验值一致（源站提供校验值时）。
3. 原有 filebrowser 的浏览、上传、下载、分享功能未受影响。

## 14. 部署与运维

- **编译顺序**：先构建前端，再编译后端（前端产物会被嵌入二进制）；分别产出 Linux 和 Windows 两个目标。
- **VPS 部署**：先完整备份原 filebrowser 的二进制、数据库和配置。Quantum 用 config.yaml 配置、数据库为 SQLite（默认 `filebrowser.sqlite`，支持从旧版 Bolt 文件迁移），原版的用户和设置不一定能直接沿用（M0 对照官方文档确认），最坏情况是重新创建用户并配置 source。然后替换为新版本并重启；反向代理的端口要与新服务一致，HTTPS 配置通常不变。在 source 目录下创建 `relay` 目录（`start` 时不存在也会自动创建），并在此 source 的 `rules` 里加 `FileEndsWith: ".tmp"` 排除临时文件。
- **Windows 使用**：把分片和 manifest 放进同一文件夹，在 config.yaml 的 server.sources 里把该文件夹配置为 source，启动 filebrowser.exe，浏览器打开本机地址即可，建议只监听 localhost。具体配置项和启动参数以官方文档为准，M0 阶段验证。官方 release 已有 windows amd64 和 arm64 的 zip，也可以自己交叉编译：先 `make build-frontend`，再 `make embed-frontend`，然后 `cd backend && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build`。已验证：这条命令在 macOS 上对 `windows/amd64`、`windows/arm64`、`linux/amd64`、`linux/arm64` 四个目标都能编译，产物约 65 到 70 MB；加 `-trimpath` 可让产物路径无关。
- **升级上游**：新增功能集中在独立文件，对上游原文件的改动只在下面这些位置。分支做法：fork 的 main 只用来同步上游，所有改动放在从 main 拉出的自己的分支上；升级时先在 GitHub 上同步 fork，再把 main 合并进自己的分支。

**改动点清单**（对上游原文件的改动）：

| 端 | 文件 | 改动 |
| --- | --- | --- |
| 后端 | `backend/internal/web/httpRouter.go` | `configureHTTPRouter` 加一段路由（9 行：7 个下载接口挂 `withAdmin`，2 个合并接口挂 `withUser`） |
| 后端 | `backend/internal/app/wire.go` | `WireServicesWithContext` 里加 `relay.Init(ctx)`，8 行（含 import） |
| 后端 | `backend/cmd/root.go` | 关闭流程里加 `relay.Default().Close()`，11 行（含 import），放在索引数据库关闭之前 |
| 前端 | `frontend/src/utils/constants.ts` | `Tool` 接口加 `adminOnly?: boolean`；`getTools()` 加一项 |
| 前端 | `frontend/src/views/Tools.vue` | 注册异步组件 |
| 前端 | `frontend/src/utils/toolAccess.js` | `resolveHasToolAccess` 加 2 行：`adminOnly` 工具对非管理员直接返回 false |
| 前端 | `frontend/src/api/index.js` | 导出 `relayApi` |
| 前端 | `frontend/src/components/tools/ToolsAccessEditor.vue` | `catalog()` 过滤掉 `adminOnly` 工具，1 行 |
| 前端 | `frontend/src/components/ContextMenu.vue` | 加 `showMergeParts` 计算属性和一条 `addAction`，仿 `showUnarchive` |
| 前端 | `frontend/src/components/prompts/Prompts.vue` | 注册合并弹窗 |
| 前端 | `frontend/src/i18n/locales/` 下 28 个 json 和 `messages.generated.ts` | 加 key，顺序与 en.json 一致；`messages.generated.ts` 由 `npm run i18n:types` 生成 |

新增文件：后端 `backend/internal/relay/`（任务管理器、下载、合并、SSRF 防护，文件划分见 18.5）和 `backend/internal/web/relay.go`（9 个 HTTP handler；必须放在 `web` 包里，因为 `withAdmin`、`withUser` 是该包的未导出函数）；前端 `api/relay.js`、`views/tools/RelayDownload.vue`、`components/prompts/MergeParts.vue`，以及它们的测试文件。28 个 i18n 文件是每次合并上游时最大的冲突来源，合并时先处理它们。如果给 handler 加了 swagger 注解，要重新生成并提交 `backend/swagger/docs/`，否则 CI 的 `check-docs` 会失败；不加注解则不受影响。

- **回滚**：保留原版二进制，出问题时直接切回。

## 15. 风险与对策

| 风险 | 影响 | 对策 |
| --- | --- | --- |
| 上游站点限速或限制 Range 请求次数 | 下载变慢或被拒 | 每片只发一次长连接请求；失败自动重试并退避 |
| 签名链接在分片间隔期间过期 | 后续分片无法下载 | 支持更换链接（FR-16），并校验文件大小一致 |
| 误点确认导致本地分片尚未下完就被删 | 需要重新下载该片 | 确认前二次确认并显示 SHA256；支持重下指定分片（FR-17） |
| Quantum 是大幅重写的 fork，代码结构与预期不符 | 改动点对不上，开发时间增加 | 已按源码核实主要假设，改动点见第 14 节清单；新增文案加入 en.json 并同步到全部 28 个语言文件 |
| Quantum 发版频繁，main 上的 v2 仍标注为 beta | main 可能不稳定，升级合并可能有冲突 | 动手前先跑通基线；新增代码独立成文件；不急于跟上游，需要安全修复时再合并 |
| 开发时两个 chunk 概念混淆 | 前端已有 chunked download（浏览器端分块下载，`downloadChunkSizeMb`） | 服务端功能、API、i18n key 统一用 `relay`；分片文件仍是 `.partNNNN` |
| Windows 端行为差异（上游近期刚修过 Windows 路径和下载问题） | 合并功能在 Windows 上出错 | 官方 CI 只在 ubuntu 上跑，Windows 产物只编译不测试。M3 起在 Windows 实机测试（T10），出问题先查上游 issue |
| 已关闭：Windows 版无法在 Linux 上交叉编译 | 无 | 已验证：goreleaser 含 windows amd64/arm64，`CGO_ENABLED=0`，SQLite 驱动是纯 Go |
| 分片写完后文件列表不刷新 | 用户要等 5 分钟才能看到新分片 | Quantum 没有 fsnotify，索引是 5 分钟起步的周期重扫，写大文件不会触发事件。改名后主动调 `idx.RefreshDirectory`（FR-33）；M5 仍用真实大文件实测一次 |
| Windows 本地磁盘不够容纳分片加完整文件 | 合并失败 | 合并前检测空间；提供“边合并边删除”模式并提示风险 |
| VPS 被滥用为开放下载代理 | 安全与合规风险 | 仅管理员可用，SSRF 防护，必要时加访问日志 |

## 16. 后续扩展（不在 v1 范围）

1. 本地脚本检测到分片下载完成后，自动调用确认接口，省去手动点击。
2. 多任务队列。
3. 多连接并发下载单个分片，进一步提升 VPS 下载速度。
4. 下载完成或失败时通过 Webhook、邮件通知。
5. 命令行版合并工具，不依赖浏览器。

## 17. 待确认事项

以下几点会影响细节设计，建议在 M0 开始前确认：

1. 来源已确定为 Quantum 的 main 分支。待确认：VPS 上原有的用户、分享等数据是否要迁移到 Quantum，还是在 Quantum 上重新配置；main 上主要是 v2（官方标注为 beta），若拉取时不稳定，是等几天再拉，还是改用稳定版本线。
2. VPS 的系统和架构、磁盘总容量与当前剩余、带宽。
3. 典型要下载的文件大小和来源站点，是否需要 token 鉴权。
4. 从 VPS 取回本地用什么方式（浏览器、IDM、aria2）；若用 aria2，后续可以做自动确认。
5. Windows 合并是接受“本地运行 filebrowser 再用浏览器操作”，还是希望有独立的 exe 或命令行工具。**当前实现**：按主线做的是浏览器操作（右键“合并分片”）。CLI 子命令没有做，放在第 16 节后续扩展；需要的话在 `backend/cmd/` 加一个 kong 子命令调用 `relay` 包的合并逻辑即可。
6. 本地磁盘是否充裕，是否需要“边合并边删除分片”模式。v1.2 已把它从 P2 提到 P1（FR-28）。
7. 默认安全系数（50%）和预留空间（1 GB）是否认可。

## 18. 附录：数据格式、接口契约与决策默认值

本节供开发时直接查阅。18.1 的 7 个决策已经定好默认值，开发时不再停下来问；要改就改这里，前后保持一致。

### 18.1 决策默认值

| 编号 | 决策 | 默认值 |
| --- | --- | --- |
| D-01 | ETag 怎么比对 | 每次 Range 请求收到响应头后、读 body 之前，先比对 `Content-Range` 的总大小与任务记录的 `size`、`ETag` 与记录的 `etag`。任一不一致就不读 body，直接进入 error，提示“上游文件已变化，请重新开始任务”。不用 `If-Match`，避免依赖上游对条件请求的支持。上游没有 ETag 时比对 `Last-Modified`；两者都没有时只比对总大小，页面提示“上游未提供 ETag，无法保证文件未变化”。更换链接（FR-16）时重新探测：新旧 `etag`（两边都没有时比 `lastModified`）都存在且不一致就返回 422，提示“新链接的文件已变化，请重新开始任务”——换链接只用于签名过期，不是换文件；一致或无法比较时重新记录 `etag`、`lastModified`，之后只和新的比 |
| D-02 | 哪些错误自动重试，怎么退避 | 自动重试：网络错误（连接重置、EOF、超时）、HTTP 408、425、429、500、502、503、504。不自动重试，直接进入 error：401、403（提示更换链接）、404、410 和其他 4xx。416 说明 `.tmp` 已失效，删掉 `.tmp` 从头下当前片，这算一次重试。磁盘写入失败（ENOSPC）不重试，直接 error 并提示剩余空间。退避 5 秒、10 秒、20 秒，每次重试前按 FR-18 续传。重试计数按片算，手动重试时清零 |
| D-03 | 预留空间和安全系数配在哪 | v1 不加 config.yaml 字段，不改 `settings` 结构体。做成页面输入项，默认预留 1024 MB、系数 50%，随任务存进状态文件。分片大小在 `start` 时算定并写入状态文件和 manifest，之后不再变 |
| D-04 | 文件名怎么过滤 | 来源优先级：`Content-Disposition` 的 `filename*`（RFC 5987）、再 `filename`、再 URL 路径最后一段（URL 解码后）、都没有就用 `download`。过滤步骤按顺序：取最后一个 `/` 或 `\` 之后的部分；把 `< > : " \| ? *`、`/`、`\` 和控制字符（0x00 到 0x1F）替换为 `_`；去掉首尾的空格和点；按 UTF-8 字节超过 200 时截断且不切断多字节字符；最后过一遍 `utils.SanitizePath`。结果为空、`.` 或 `..` 时用 `download`。页面有“文件名”输入项，预填过滤后的名字，可改，改后同样过滤 |
| D-05 | 重名怎么办 | `start` 时如果 `目录/文件名.manifest.json` 已存在，返回 409，提示“已有同名任务，请换目录或改文件名”。不做自动改名 |
| D-06 | 什么时候查磁盘空间 | `start` 时查一次（FR-05）；`next` 和带 `startNext` 的 `confirm` 在开始每片之前再查一次，要求剩余空间不少于本片还要下载的字节数加预留空间，不够就不开始，状态保持 idle，返回 400 并写明剩余和需要。下载过程中不周期性检查 |
| D-07 | 合并的几个细节 | 输出文件名用分片基础名（去掉 `.partNNNN`），弹窗里可改。目标已存在就拒绝，不提供覆盖。开始合并前如果 `输出名.merging` 已存在，直接删除后重新合并，不做启动时扫描。同一时刻只允许一个合并任务，第二个请求返回 409。合并状态只放内存，不持久化 |

### 18.2 manifest 文件

路径：`<存放目录>/<name>.manifest.json`。`start` 时创建，每完成一片更新一次；每次先写 `.manifest.json.tmp` 再改名。

示例（3 片，第 1 片已确认，第 2 片完成待确认，第 3 片未下载；哈希值是示意）：

```json
{
  "version": 1,
  "name": "model.safetensors",
  "originalName": "model safetensors",
  "size": 25769803776,
  "chunk": 9663676416,
  "total": 3,
  "hashes": [
    "3b7f1c9e2a5d8046f1e2c3d4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0e1f2a3b4",
    "c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2",
    null
  ],
  "etag": "\"a1b2c3d4e5f6\"",
  "lastModified": "Wed, 25 Nov 2026 10:00:00 GMT",
  "createdAt": "2026-11-27T10:30:00Z"
}
```

| 字段 | 类型 | 规则 |
| --- | --- | --- |
| `version` | int | 固定 1。合并端遇到其他值报错“manifest 版本不支持” |
| `name` | string | 过滤后的文件名（D-04），也就是分片的基础名，不含 `.partNNNN` |
| `originalName` | string | 过滤前的原始文件名，仅供展示 |
| `size` | int | 文件总字节数，来自探测时 `Content-Range` 的总大小 |
| `chunk` | int | 分片字节数；最后一片等于 `size - chunk × (total - 1)` |
| `total` | int | 总片数，等于 `ceil(size / chunk)` |
| `hashes` | array | 长度恒为 `total`，下标 0 对应 `.part0001`；未完成的片为 `null`，已确认的片保留哈希 |
| `etag` | string 或 null | 上游 `ETag` 头原值，含引号；没有就 `null` |
| `lastModified` | string 或 null | 上游 `Last-Modified` 头原值；没有就 `null` |
| `createdAt` | string | RFC 3339 时间 |

合并端读 manifest 时做一致性检查：`size`、`chunk`、`total` 满足 `0 < size - chunk × (total - 1) <= chunk`，且 `hashes` 长度等于 `total`。不满足按 manifest 损坏处理，走 FR-22 没有 manifest 的流程。manifest 不含 URL、Header 和 token。

### 18.3 状态文件

路径：`<数据库同目录>/relay-task.json`，权限 0600。单任务：任何时候最多一个文件，有未完成任务时 `start` 返回 409。每次状态变化先写 `relay-task.json.tmp` 再改名。

示例（与 18.2 同一任务）：

```json
{
  "version": 1,
  "state": "ready",
  "url": "https://example.com/model.safetensors?X-Amz-Signature=...",
  "headers": { "Authorization": "Bearer ..." },
  "source": "/srv",
  "dir": "/relay",
  "name": "model.safetensors",
  "originalName": "model safetensors",
  "size": 25769803776,
  "chunk": 9663676416,
  "total": 3,
  "current": 2,
  "confirmed": [1],
  "hashes": [
    "3b7f1c9e2a5d8046f1e2c3d4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0e1f2a3b4",
    "c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2",
    null
  ],
  "etag": "\"a1b2c3d4e5f6\"",
  "lastModified": "Wed, 25 Nov 2026 10:00:00 GMT",
  "reserveBytes": 1073741824,
  "safetyFactor": 0.5,
  "retries": 0,
  "resumeCurrent": 0,
  "error": null,
  "downloadedBytes": 0,
  "startedAt": "2026-11-27T10:30:00Z",
  "updatedAt": "2026-11-27T11:00:00Z"
}
```

| 字段 | 规则 |
| --- | --- |
| `state` | `idle`、`downloading`、`ready`、`error`、`finished`，同 7.1。重启时读到 `downloading` 改为 `error`，`error` 写“进程重启中断”（FR-31） |
| `url`、`headers` | 敏感。只存在状态文件里，不进 manifest，不进日志；`status` 接口只返回 host，不返回这两个字段 |
| `source` | source 在 config 里的 `path`，用它唯一标识一个 source |
| `dir` | source 内的目录（index path），以 `/` 开头 |
| `current` | 当前分片序号，从 1 起；`finished` 时等于 `total` |
| `confirmed` | 已确认（已从 VPS 删除）的序号，升序；`finished` 时长度等于 `total` |
| `hashes` | 与 manifest 同步，便于不读 manifest 就能展示 |
| `reserveBytes`、`safetyFactor` | D-03：创建任务时页面上的值 |
| `retries` | 当前片已自动重试的次数，D-02 |
| `resumeCurrent` | 非零表示正在重下某个已确认的分片（FR-17），值是重下完成后要恢复的 `current` |
| `downloadedBytes` | 当前片已下载字节数，每秒更新；重启后以 `.tmp` 实际长度为准 |
| `startedAt`、`updatedAt` | RFC 3339 |

### 18.4 接口契约

通用约定：

- 请求体和响应体都是 JSON，字段名 camelCase。
- 错误沿用 Quantum 现有格式：HTTP 状态码加 `{"status": <状态码>, "message": "<可读中文>"}`。
- 常用状态码：400 参数错误或磁盘空间不足；403 非管理员或无权限；404 source 或分片不存在；409 已有未完成任务（`start`）、当前状态不允许该操作、或已有合并任务；422 上游探测失败（不支持 Range、文件已变化、总大小不一致）。
- 下载类接口全部挂 `withAdmin`；`merge` 和 `merge/status` 挂 `withUser` 并按 FR-29 检查 source 权限。`merge/status` 还要匹配发起者：作业创建时记下 `MergeOptions.Username`，只有同一个用户名能读（不匹配 403）。随机 id 只是定位用的能力凭证，不是权限——合并输出的文件名和总大小不该被别的登录用户读到。
- 下面的示例延续 18.2 的任务。

**POST /api/relay/start**

```json
{
  "url": "https://example.com/model.safetensors",
  "headers": { "Authorization": "Bearer ..." },
  "source": "/srv",
  "dir": "/relay",
  "name": "",
  "chunkSizeMB": 0,
  "reserveMB": 1024,
  "safetyFactor": 0.5,
  "dryRun": false
}
```

| 字段 | 规则 |
| --- | --- |
| `url` | 必填。先过 SSRF 检查 |
| `headers` | 可选，FR-15。原样加到每个上游请求上 |
| `source`、`dir` | 存放位置；`dir` 不存在时自动创建（经 `GetRealPathForMutation` 校验后 `MkdirAll`） |
| `name` | 可选，空则按 D-04 取 |
| `chunkSizeMB` | 0 表示按第 8 节自动算 |
| `reserveMB`、`safetyFactor` | D-03，不传用默认 |
| `dryRun` | `true` 时只探测和计算，不建目录、不写文件，用于 FR-04 创建前预览 |

响应 200：

```json
{
  "state": "idle",
  "name": "model.safetensors",
  "size": 25769803776,
  "chunk": 9663676416,
  "total": 3,
  "dir": "/relay",
  "freeBytes": 19327352832
}
```

`dryRun` 为 `true` 时 `state` 返回 `"preview"`。创建后状态是 idle，不自动开始下载（FR-06）。

**POST /api/relay/next**：无请求体。响应 200 `{"state": "downloading", "current": 1}`，立即返回，下载在后台跑。磁盘不够返回 400（D-06）；状态不是 idle 返回 409。

**POST /api/relay/confirm**

请求 `{"startNext": true}`。响应 200：`{"state": "downloading", "current": 2}`；`startNext` 为 false 时 `{"state": "idle", "current": 2}`；最后一片时 `{"state": "finished"}`。副作用：删除当前分片、`confirmed` 追加、写 manifest 和状态文件。状态不是 ready 返回 409。重下模式下（`resumeCurrent` 非零）删除重下的片，`current` 恢复为 `resumeCurrent`，状态回 idle，忽略 `startNext`。

**POST /api/relay/retry**

请求 `{"part": 0}`。`part` 为 0 重试当前失败的片；指定序号（从 1 起）重下已确认的片（FR-17）。响应 200 `{"state": "downloading", "current": 3}`。错误：`part` 为 0 且状态不是 error 返回 409；指定序号但状态不是 idle 返回 409；序号超出 1 到 `total` 返回 404；序号不在 `confirmed` 里返回 400。重下时 `resumeCurrent` 记下原来的 `current`。

**POST /api/relay/url**

请求 `{"url": "https://...", "headers": {...}}`，`headers` 可选，传了整体替换，不传保留。响应 200 `{"state": "error", "size": 25769803776}`，`state` 保持不变。副作用：对新链接做 `bytes=0-0` 探测，总大小必须等于任务的 `size`，否则 422；新旧 `etag`（都没有时比 `lastModified`）都存在且不一致也返回 422（D-01）；然后重新记录 `etag`、`lastModified`；`.tmp` 保留。状态是 downloading 或 finished 时返回 409。

**POST /api/relay/cancel**：无请求体。响应 200 `{"state": "cancelled"}`。任何状态都可以取消：停止后台 goroutine，删除 `.tmp`、未确认的分片、manifest 和状态文件；`finished` 时只删状态文件。

**GET /api/relay/status**

响应 200（脱敏视图，`hashes` 同 18.3，此处省略）：

```json
{
  "state": "downloading",
  "current": 2,
  "total": 3,
  "chunk": 9663676416,
  "size": 25769803776,
  "name": "model.safetensors",
  "dir": "/relay",
  "source": "/srv",
  "originalName": "model safetensors",
  "urlHost": "example.com",
  "confirmed": [1],
  "currentPart": {
    "index": 2,
    "fileName": "model.safetensors.part0002",
    "size": 9663676416,
    "sha256": null
  },
  "downloadedBytes": 1234567890,
  "speedBps": 98765432,
  "retries": 0,
  "error": null,
  "freeBytes": 19327352832,
  "resumeCurrent": 0,
  "validators": {"hasEtag": true, "hasLastModified": true}
}
```

`speedBps` 是最近 5 秒的平均速度，服务端算。`validators` 告诉前端上游提供了哪种变化检测手段（`hasEtag`、`hasLastModified`），两者都为 false 时页面要提示“上游未提供 ETag，无法保证文件未变化”（D-01）。`currentPart.sha256` 在 ready 时有值，供确认前核对（FR-11）。没有任务时返回 200 和 `{"state": "none"}`，方便轮询。不含 `url` 和 `headers`。

**POST /api/relay/merge**

```json
{
  "source": "D:/models",
  "dir": "/",
  "parts": [
    "model.safetensors.part0001",
    "model.safetensors.part0002",
    "model.safetensors.part0003"
  ],
  "outputName": "model.safetensors",
  "deleteParts": false,
  "deleteWhileMerging": false,
  "skipManifestCheck": false
}
```

| 字段 | 规则 |
| --- | --- |
| `source`、`dir` | 分片所在位置；`parts` 是文件名，不含目录 |
| `outputName` | 可选，默认分片基础名（D-07） |
| `deleteParts` | FR-26，合并成功后删除分片 |
| `deleteWhileMerging` | FR-28，每片校验通过后立即删除；和 `deleteParts` 互斥，同时为 true 返回 400 |
| `skipManifestCheck` | FR-22，没有 manifest 且用户确认风险后传 true；有 manifest 时不允许 |

响应 200 `{"id": "a1b2c3d4e5f60718", "state": "running"}`，合并在后台跑。错误：已有合并任务 409；缺片、基础名不一致、目标已存在、磁盘不足 400（`message` 写明缺哪几片、需要多少、剩余多少）；分片文件不存在 404；**没有清单且未带 `skipManifestCheck` 时返回 428 Precondition Required**（前端据此弹风险确认，再带 `skipManifestCheck: true` 重新提交，比解析消息可靠；清单存在但损坏或片数不符返回 422，带 skip 也不能绕过）；无 `create`（或勾了删除却无 `delete`）权限 403；manifest 损坏或版本不支持 422。

**GET /api/relay/merge/status?id=a1b2c3d4e5f60718**

```json
{
  "id": "a1b2c3d4e5f60718",
  "state": "running",
  "processedBytes": 1234567890,
  "totalBytes": 25769803776,
  "percent": 4.8,
  "currentPart": 2,
  "verifiedParts": 1,
  "outputName": "model.safetensors",
  "error": null
}
```

`state` 是 `running`、`done` 或 `error`；error 时 `message` 形如“第 3 片 SHA256 不一致”。任务不存在返回 404。合并结果保留到下一次合并开始或进程重启。

### 18.5 后端模块结构

业务逻辑放在 `backend/internal/relay/`，不 import `web` 包，也不改动 Quantum 其他包。HTTP handler 放在 `backend/internal/web/relay.go`，因为 `withAdmin`、`withUser`、`effectiveFilePerms` 都是 `web` 包的未导出函数，从外面调不到。实现时按这个结构落地，已验证可行：

| 文件 | 内容 |
| --- | --- |
| `relay/relay.go` | 包级常量、`Error` 类型（带 HTTP 状态码）、入口 `Init`（生产，内部用 `NewClient`）、`NewManager`（依赖注入，测试用）、`Default`、`SetDefault` |
| `relay/manager.go` | `Manager`：`Start`、`Next`、`Confirm`、`Retry`、`ChangeURL`、`Cancel`、`Status` 七个方法对应 7 个下载接口；每片一个下载 goroutine，`close(done)` 通知退出；一个每秒采样速度并持久化进度的循环；goroutine 里有 `recover`，单个任务 panic 只会变成任务错误，不会拖垮进程 |
| `relay/download.go` | `probe`（`bytes=0-0`）、`downloadPart`（续传、流式 SHA256、续传时先重读 `.tmp` 前缀喂给哈希）、`Content-Range` 校验、D-01 的 ETag 比对、D-02 的错误分类（`retryableError`、`blockedAddressError`）、速度计 |
| `relay/ssrf.go` | `NewClient`：SSRF 防护只在拨号时的 `Dialer.Control` 钩子里做一次（权威检查，防 DNS rebinding）；`ValidateURL` 只管 scheme、host 非空、不含用户名密码；不读环境代理，避免代理跳过 IP 检查 |
| `relay/paths.go` | `Env`（已解析的 `Index`、`UserScope`、`RealDir`、`DirIndexPath`）、`Index` 接口（只含 `GetRealPathForMutation` 和 `RefreshDirectory`，`*indexing.Index` 满足，测试可注入 fake）、`ResolveDir`（`SanitizePath` → `JoinScopedIndexPath` → `GetRealPathForMutation`）、`freeSpace`、`suggestChunk`、`humanBytes` |
| `relay/names.go` | D-04：`parseContentDisposition`（RFC 5987 优先）、`SanitizeFileName`、`pickFileName`、`.partNNNN` 后缀解析 |
| `relay/state.go` | `Task`、`State`、状态文件原子读写（先写 `.tmp` 再 rename，权限 0600）、重启时的 `recover` |
| `relay/manifest.go` | `Manifest`、一致性校验、原子读写 |
| `relay/merge.go` | `Merge`（同步校验：分片名、连续性、目标已存在、清单、磁盘空间）和后台 `runMerge`（流式合并加逐片 SHA256、`.merging`、改名、删分片、刷新索引）；单任务 `mergeRunner`，结果保留到下一次合并；goroutine 里有 `recover`；`Manager.Close` 会取消进行中的合并 |
| `web/relay.go` | 9 个 handler，签名 `func(w, r, d *Context) (int, error)`；`relayEnv` 解析 source 和 scope，`relayAccess` 做目录访问规则检查，`relayPerm` 检查 `create`/`delete` 权限，`relayErr` 把 `relay.Error` 映射成 `(status, err)` |

进度：每秒把 `downloadedBytes` 写一次状态文件；`Status` 直接读内存里的任务和原子计数器，不读文件，所以轮询不会和下载争锁。

### 18.6 前端页面要素

分片中转下载页（`/tools/relayDownload`，组件内 `getters.isAdmin()` 拦截）：

| 状态 | 元素 | 对应 |
| --- | --- | --- |
| 无任务 | 链接、source 下拉、目录、文件名、分片大小 MB、预留 MB、安全系数、自定义 Header（JSON 文本框） | FR-02、FR-15、D-03 |
| 无任务 | “预览”按钮：`start` 带 `dryRun`，显示总大小、建议分片、总片数、剩余空间 | FR-04 |
| 无任务 | “创建任务”按钮 | FR-02 |
| 有任务 | 文件名、总大小、分片大小、总片数、第几片、状态 | FR-10 |
| 有任务 | 进度条、已下载字节、百分比、速度；每秒轮询 `status` | FR-07、FR-32 |
| idle | “下载第 N 片”“取消任务”“重下指定分片”（输入序号） | FR-06、FR-14、FR-17 |
| ready | 分片名、大小、SHA256、打开文件列表的链接、“确认并开始下载下一片”（默认勾选）、“仅确认” | FR-10、FR-11 |
| error | 错误信息、“重试”“更换链接”“取消任务” | FR-13、FR-16 |
| finished | “请把 manifest 文件也下载到本地”和文件列表链接 | FR-12 |

取消、确认、重下都走 `generic` prompt 做二次确认。

合并弹窗（`components/prompts/MergeParts.vue`，从 `ContextMenu.vue` 的“合并分片”项打开，该项只在选中项全是 `.partNNNN` 时出现）：显示选中片数和基础名、缺片提示（选中项加当前目录里同基础名的其他分片一起算，所以漏选一片也能提示）、输出文件名（默认基础名）、复选框（合并后删除分片、边合并边删除，互斥）、“合并”按钮。没有清单时后端返回 428，弹窗用 `generic` prompt 二次确认后带 `skipManifestCheck` 重新提交。合并中每 0.5 秒轮询 `merge/status` 显示进度；结束显示输出文件名和大小，或错误信息，并刷新文件列表。关闭弹窗只是停止显示进度，合并在服务器上继续（没有合并取消接口）。

### 18.7 补充说明

- noauth 模式：`auth.methods.noauth` 开启时，`withAdmin` 把请求解析为 `password.adminUsername` 指定的用户或唯一用户。这个用户必须是 admin，否则所有下载接口返回 403。VPS 上用 password 或 JWT 认证，不用 noauth。
- Quantum 自带的浏览器端分块下载（设置项 `downloadChunkSizeMb`，默认 0 关闭）对把分片拉回本地有用：反向代理有超时限制时（如 Cloudflare 524），打开它可以避免大分片下载中断。它和本功能无关，只是建议。
