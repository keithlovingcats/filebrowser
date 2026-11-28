# 分片中转下载：部署与使用说明

两个角色用同一份代码编译出的不同二进制：

| 角色 | 机器 | 产物 | 用到的功能 |
| --- | --- | --- | --- |
| 中转下载 | VPS（Linux） | `filebrowser-linux`（amd64）或 `filebrowser-linux-arm64` | 侧栏的“分片中转下载”，逐片把大文件拉到 VPS |
| 合并 | 本地 Windows | `filebrowser-windows.exe`（amd64）或 `filebrowser-windows-arm64.exe` | 侧栏“合并分片”页面，或文件列表里选中分片右键“合并分片” |

## 1. 产物

```sh
make deploy                        # deploy/out/：linux/amd64 镜像 tar、windows/amd64 exe、SHA256SUMS
RELAY_VERSION=v1.0.1 make deploy  # 自定义版本号（默认 relay-<短 sha>）
```

内部用 `scripts/build-relay.sh` 交叉编译（前端只构建一次），镜像由 `_docker/Dockerfile.relay` 打包——只拷贝二进制，不在容器里编译。

部署前可以先在本机做一次真实演练（需要 Docker 和网络）：`scripts/e2e-relay.sh` 会把 Linux 产物放进容器、配一块 30 MB 的小盘，从公网下载一个 65 MB 的文件分 6 片走完整个流程并合并校验；`PLATFORM=linux/amd64 scripts/e2e-relay.sh` 跑 amd64 产物。

也可以只交叉编译某一个目标（先 `make build-frontend && make embed-frontend`）：

```sh
cd backend && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -tags analytics -o filebrowser-linux .
```

## 2. VPS 部署

最省事的方式是 Docker，按 [`deploy/`](deploy/README.md) 的三步走：本机 `make deploy` 导出 `deploy/out/filebrowser-relay-linux-amd64.tar`，连同 `deploy/vps/` 拷到服务器后运行 `deploy/vps/deploy.sh`（它负责 `docker load`、生成配置、启动和打印初始密码；端口和目录在 `.env` 里改）。下面是直接替换二进制的做法，适合已经裸机运行原版 filebrowser 的情况。

假设 VPS 上已经跑着原版 filebrowser，反向代理把 HTTPS 转到它的端口。

1. **备份**：二进制、数据库、配置全部复制一份，回滚时就靠它。

   ```sh
   cp /usr/local/bin/filebrowser /usr/local/bin/filebrowser.bak
   cp -r /var/lib/filebrowser /var/lib/filebrowser.bak
   ```

2. **上传新二进制**，替换原来的路径，例如：

   ```sh
   scp backend/dist/relay/filebrowser-linux vps:/usr/local/bin/filebrowser
   ssh vps chmod +x /usr/local/bin/filebrowser
   ```

3. **配置**（`config.yaml`，和原版的差异只有一点：给存放分片的 source 加一条排除 `.tmp` 的规则）：

   ```yaml
   server:
     sources:
       - path: "/srv/data"          # 你已有的 source
         name: "data"
         config:
           rules:
             - fileEndsWith: ".tmp"   # 下载中的分片不出现在文件列表里
   auth:
     methods:
       password:
         enabled: true               # 不要用 noauth：下载接口只有管理员能用，noauth 下要求唯一用户是管理员
   ```

4. **创建存放目录**（也可以不建，创建任务时会自动创建）：

   ```sh
   mkdir -p /srv/data/relay
   ```

5. **重启并验证**：

   ```sh
   systemctl restart filebrowser
   curl -s https://your.domain/api/health
   ```

   浏览器登录管理员账号，左侧栏（链接模式）里直接有“分片中转下载”入口，自己改过侧栏链接的账号也有。普通用户看不到这个入口；Tools 页里同样保留了一张卡作为兜底。

6. **磁盘**：`df -h /srv/data` 看剩余空间，页面上“预览”会用它算建议的分片大小。预留空间默认 1 GB、安全系数默认 50%，在页面“高级选项”里改。

## 3. 日常使用

### VPS 上：逐片下载

1. 点左侧栏的“分片中转下载”，填链接，选 source，目录默认 `/relay`。
2. 分片大小留空就是按剩余空间自动算（默认）。点“预览”看总大小、分片大小、片数，算出的分片大小会同时填进输入框；不满意就改了再预览。
3. 点“创建任务”，再点“下载第 1 片”。
4. 每片下完后页面变成“待确认”，显示分片名、大小、SHA256。到文件列表把这一片下载到本地（浏览器、IDM、aria2 都行；Quantum 自带的“分块下载”设置可以避免反向代理超时）。
5. 回到页面点“确认”，默认勾着“确认并开始下载下一片”，服务器删掉这一片并开始下一片。
6. 最后一片确认后页面提示把 `文件名.manifest.json` 也下载到本地。

出问题时：失败会自动重试 3 次（从已下载位置续传）；链接过期点“更换链接”；某一片本地坏了，空闲时用“重下指定分片”。

### Windows 上：合并

1. 把全部分片和 `文件名.manifest.json` 放进同一个文件夹，例如 `D:\models\xxx\`。
2. 写一个最小的 `config.yaml`，把这个文件夹配成 source：

   ```yaml
   http:
     port: 8080
   server:
     database:
       path: "./filebrowser.sqlite"
     sources:
       - path: "D:/models/xxx"
         name: "parts"
   auth:
     methods:
       noauth: true          # 只监听本机时可以用 noauth，默认管理员
   ```

3. 启动 `filebrowser-windows.exe -c config.yaml`，浏览器打开 `http://127.0.0.1:8080`。
4. 点侧栏的 **合并分片**（或全选分片后右键 → **Merge parts**）：页面会扫描当前文件夹并列出分片组，点一组的 **Merge**，确认输出文件名。
5. 完成后显示 "Merged into 文件名（大小）"。想省磁盘可以勾“边合并边删除”，但失败后无法重来。

没有 manifest 时会弹风险提示；确认后合并但不校验。

## 4. 回滚

把第 1 步备份的二进制和数据库放回去，重启。新版本的状态文件 `relay-task.json` 和数据库放在同一目录，不在数据库里，回滚不受影响。

## 5. 升级上游 Quantum

1. fork 的 `main` 只用来同步上游：在 GitHub 上 Sync fork。
2. 切到开发分支，`git merge main`。
3. 重点看这几个文件的冲突：`backend/internal/web/httpRouter.go`（一段路由）、`backend/internal/app/wire.go`（一行 `Init`）、`backend/cmd/root.go`（关闭时一段）、`frontend/src/utils/constants.ts`、`frontend/src/utils/toolAccess.js`、`frontend/src/views/Tools.vue`、`frontend/src/components/ContextMenu.vue`、`frontend/src/components/prompts/Prompts.vue`、`frontend/src/components/tools/ToolsAccessEditor.vue`、`frontend/src/api/index.js`，以及 28 个 `frontend/src/i18n/locales/*.json`（新 key 集中在 `tools.relayDownload`、`relay`、`mergeParts` 三处）。
4. `make check-all`，再跑 `make deploy`。

## 6. 已知限制和待真实环境验证的点

- 下载不走环境变量里的 HTTP 代理（避免代理跳过 SSRF 检查）；上游必须是公网地址，支持 HTTP Range。
- 真实文件的端到端演练已用两个 Linux 产物在容器里跑通（T2 文件超过磁盘 2 倍、T16 分片完成后文件列表立刻可见、合并结果与官方 SHA256 一致，见 `scripts/e2e-relay.sh`）；但还没有在真正的 VPS 上跑过，第一次部署后请按第 3 节走一遍。
- Windows 端只在 macOS 上交叉编译并验证了产物格式；T10（中文和空格路径）已用 Windows 风格的路径写法在本机走了真实接口，但 Windows 实机还没跑。
- 合并没有取消接口；关闭弹窗只是不显示进度，合并在后台继续。
- 同一时刻只能有一个下载任务、一个合并任务。
