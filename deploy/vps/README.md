# VPS：用镜像部署

前提：VPS 上装好 Docker（含 compose 插件，`docker compose version` 能跑）。

## 第一次部署

1. 从 Mac 传文件（镜像 tar 和整个 `deploy/vps/` 目录；产物不进 git，由 `make deploy` 生成在 `deploy/out/`）：

   ```sh
   scp deploy/out/filebrowser-relay-linux-amd64.tar deploy/vps/* vps:/root/app/filebrowser/
   ```

2. 登录 VPS 运行：

   ```sh
   cd /root/app/filebrowser
   bash deploy.sh
   ```

   脚本会：`docker load` 镜像 → 写 `.env`（默认 `DATA_DIR=/root/app/filebrowser/data`、`FILES_DIR=/root/share`、`PORT=32330`、`TZ=Asia/Shanghai`）→ 把 `config.yaml` 拷到 `DATA_DIR` → 替换掉同名的旧容器 → 启动 → 等健康检查 → 打印首次生成的管理员密码。

3. 浏览器打开 `http://VPS地址:32330`，用户 `admin`，密码就是上一步打印的。首次登录会要求先设一个新密码（这是 Quantum 的首次登录流程，用接口直接登录会返回 403 “password change is required”，属正常）。然后到 Users 里把原来的人重新建一遍（原版 filebrowser 的用户、设置不迁移，文件不受影响）。

4. 侧栏应有“分片中转下载”和“合并分片”两个入口（前者仅管理员）。

## 想改端口或目录

编辑 `/root/app/filebrowser/.env`，再跑一次 `bash deploy.sh`（或 `docker compose up -d`）。

## 想加 source、改配置

编辑 `/root/app/filebrowser/data/config.yaml`（新 source 的目录要先在 `docker-compose.yaml` 里挂进容器），然后：

```sh
docker compose restart
```

配置里**没有**隐藏 `.tmp` 的规则，所以下载中的分片会出现在文件列表里（还在变大的 `xxx.partNNNN.tmp` 是半成品，等它变成 `.partNNNN` 再下载）。也**没有** `adminPassword`，密码在界面里改即可。

## 关于 root 运行

`docker-compose.yaml` 里 `user: "0:0"` 让容器以 root 跑，和你原来 `PUID=0` 的习惯一致，`/root/share` 不用改权限。想以非 root 跑：`chown -R 1000:1000` 数据目录和文件目录，再删掉 `user` 那一行。

## 升级

Mac 上重新 `make deploy`，把新的 tar 传上来覆盖，再跑 `bash deploy.sh`。数据目录不受影响。

## 备份与回滚

备份就是 `DATA_DIR` 整个目录。回滚到原版：`docker compose down`，回到原版的 compose 目录 `docker compose up -d`——原版的 `filebrowser.db`、`settings.json` 没动过。

## 常用命令

```sh
docker compose logs -f      # 看日志
docker compose restart      # 改完配置
docker compose down         # 停止（数据保留）
docker logs filebrowser | grep 'Generated initial admin password'   # 忘了初始密码时（只有首次启动打印过）
```
