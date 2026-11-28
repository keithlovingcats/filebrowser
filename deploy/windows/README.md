# Windows 主机：合并分片

把这个目录和 Mac 上 `make deploy` 产出的 `deploy/out/filebrowser-windows.exe` 放在一起，比如 `D:\filebrowser\`：

```
D:\filebrowser\
  filebrowser-windows.exe     ← deploy/out/filebrowser-windows.exe
  SHA256SUMS                  ← deploy/out/SHA256SUMS
  run.cmd                     ← 本目录
  make-config.ps1
  README.md
```

校验一下文件没传坏（可选）：

```powershell
Get-FileHash .\filebrowser-windows.exe -Algorithm SHA256   # 和 SHA256SUMS 里的对比
```

## 运行

双击 `run.cmd`。第一次会自动建好 `parts\`、`data\` 和 `config.yaml`，然后弹出一个日志窗口，并打开浏览器 `http://127.0.0.1:8080`。

- 服务只监听本机（127.0.0.1），不需要登录（noauth，默认管理员），别人访问不到。
- 关掉那个日志窗口就是停止服务。

## 合并

1. 把分片和清单放进 `parts\`（`model.bin.part0001 …`、`model.bin.manifest.json`）。放别处也行：改 `config.yaml` 里的 `path`，再重开 `run.cmd`。
2. 浏览器里点侧栏的 **合并分片**：页面会扫描这个文件夹并列出分片组，点一组的 **合并**，确认输出文件名。也可以在文件列表里全选分片后右键 **合并分片**，是同一个弹窗。
3. 合并时逐片对照清单校验 SHA256；没有清单会提示风险，确认后合但不校验。
4. “合并成功后删除分片”按需勾；“边合并边删除”省磁盘但失败后无法重来。

## 第一次运行的拦截

Windows 可能提示“已保护你的电脑”（SmartScreen），点“更多信息 → 仍要运行”。杀毒软件若拦了 `filebrowser-windows.exe`，加个信任即可。
