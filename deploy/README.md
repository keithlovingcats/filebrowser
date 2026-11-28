# 部署总览

三台机器，三种角色，用的是同一份代码编出来的产物：

| 机器 | 角色 | 产物 | 目录 |
| --- | --- | --- | --- |
| Mac（开发机） | 构建 | linux/amd64 镜像 tar、Windows 的 exe（amd64） | `make deploy`（Makefile） |
| VPS（Linux，Docker） | 中转下载：把大文件分片拉到服务器 | `filebrowser-relay-linux-amd64.tar` | [`vps/`](vps/) |
| Windows 主机 | 合并：把取回来的分片拼回原文件（VPS 上也能直接合并，侧栏“合并分片”） | `filebrowser-windows.exe` | [`windows/`](windows/) |

顺序：

1. **Mac**：`make deploy` —— 产物全部进 `deploy/out/`（该目录不进 git：镜像 tar 约 100 MB，不适合放仓库）。
2. **VPS**：把 `deploy/out/filebrowser-relay-linux-amd64.tar` 和整个 `deploy/vps/` 目录 scp 上去，跑 `deploy/vps/deploy.sh`。
3. **Windows**：把 `deploy/out/filebrowser-windows.exe` 和整个 `deploy/windows/` 目录拷过去，双击 `run.cmd`。

日常流程：VPS 上打开“分片中转下载”逐片下载并取回，然后要么在 VPS 上直接点侧栏“合并分片”，要么把分片放到 Windows 的 `parts\` 目录再合并。

第一次部署前可以按需改一下 `deploy/vps/` 的默认端口和目录（在 `deploy.sh` 写出的 `.env` 里），说明见 `deploy/vps/README.md`。
