# 云盘桥 0.11.0 外部网盘资源搜索

新增「资源搜索」，参考 [CineFlow / MuWhale 的 PanSou 接入](https://github.com/beichen123-hub/cineflow/blob/main/backend/app/services/pansou_service.py)，通过 [fish2018/pansou](https://github.com/fish2018/pansou) 聚合检索外部夸克分享链接。与“视频库”中搜索已生成 STRM 的视频分开。支持关键词、刷新来源缓存、结果去重、当前结果筛选、分页、打开分享，以及复制链接与提取码。

## 保留账号和 STRM 升级

1. 在原项目目录运行 `sudo bash manage.sh down`。
2. 备份并保留 `.env`、`state/`、`secrets/`、`strm/`、`strm-accounts/` 及原 `mount/` 目录。不要递归复制挂载中的云端内容。
3. 用 0.11.0 程序文件覆盖原项目文件，包括 `src/`、`images/`、`scripts/`、`licenses/`、`manage.sh`、`Dockerfile`、`compose.yaml` 及隐藏配置文件。新增 `compose.search.yaml` 可一并放入。
4. 运行 `sudo bash manage.sh up`，强制刷新浏览器并使用原管理员账号密码登录。

从 0.10.0 升级继续使用已保存的目录选择、夸克凭据和播放设置，不要求重新扫码。更早版本没有目录选择记录时，需按 [0.10.0 目录选择说明](UPGRADE-0.10.0.md) 为每个账号选择转换范围。从 0.8.0 或更早版本升级仍需按脚本提示设置云盘桥管理员账号密码。保留 `secrets/strm.key`，避免改变原播放链接。

## 配置搜索服务

搜索依赖一个可用的 PanSou 后端，不会内置公共搜索地址。已有自己的服务时，打开 Web「资源搜索」，在下方填入服务地址，如 `http://192.168.1.88:8888`。支持有路径前缀的地址，也可粘贴末尾为 `/api/search` 的地址。地址必须能从云盘桥 Docker 容器访问；同机 `localhost` 指向容器自身，请使用 NAS 局域网 IP 或同网络的容器服务名。

服务启用了认证时填写 Bearer 令牌，只填令牌内容，不包含 `Bearer ` 前缀。未启用认证时留空。点击“保存搜索配置”，输入关键词并搜索即可验证配置。令牌过期时重新填写；此版本不代替 PanSou 登录签发或刷新令牌。

未填写新令牌时，保留同一服务已保存的令牌；勾选“清除已保存令牌”可删除。更换服务地址时不会把原令牌带到新服务，需要重新填写。清空地址并保存即可停用外部搜索。

## 没有 PanSou：在飞牛 Docker 部署

此步骤可选，主应用的挂载和播放不依赖 PanSou。离线包只包含云盘桥的 amd64 / arm64 镜像；PanSou 镜像需另外联网拉取。以下命令使用随包附带的独立 Compose 文件，在原项目目录执行：

```bash
sudo docker compose --env-file .env -p quarkmount-search -f compose.search.yaml up -d
sudo docker compose --env-file .env -p quarkmount-search -f compose.search.yaml logs --tail=80
```

文件使用 PanSou 官方文档中的 `ghcr.io/fish2018/pansou:latest` 后端镜像，默认仅在 `.env` 的 `STRM_HOST` 局域网地址发布 8888 端口。端口被占用时，在 `.env` 增加 `PANSOU_PORT=18888` 后重新执行，再在 Web 填写 `http://NAS局域网IP:18888`。不要改成云盘桥的 9868 管理端口。此可选部署使用 PanSou 默认配置，额外认证、代理和插件设置请按其官方文档配置。

停止搜索后端：

```bash
sudo docker compose --env-file .env -p quarkmount-search -f compose.search.yaml down
```

`manage.sh down` 只停止云盘桥，搜索后端单独管理。PanSou 未运行或上游搜索不可用时，界面会提示错误，现有 STRM 和 302 播放继续使用原有流程。使用 `latest` 拉取更新前请查看 PanSou 的版本说明；重复 `up` 默认不会主动拉取新镜像。

## 使用范围

- 搜索配置由所有夸克账号共用，保存在 `state/resource-search.json`，权限为 0600。备份 state 即可保留，网页不会读回令牌。
- 搜索只发送关键词、搜索参数和可选的 PanSou 令牌，不向搜索服务发送夸克 Cookie、Android 凭据或管理员密码。配置、搜索均需要管理员登录；应用不记录搜索结果或关键词历史。
- 结果仅在当前网页登录期间保留，切换账号可继续查看，离开页面会取消在途搜索，退出登录清空结果和输入。每次最多展示 500 条去重后的夸克链接，单页 15 条，可再筛选。取消仅取消本应用等待，远端 PanSou 任务是否停止取决于服务实现。
- 搜索最长等待 45 秒，超过 8 MiB 的响应会拒绝。一次允许一项外部搜索，避免重复并发。连接异常、认证失效、返回格式不兼容时显示提示，不回显远端错误正文或令牌。
- 分享链接只显示、复制或由浏览器打开；应用不会自动预览、转存或生成这些外部资源的 STRM。需要时可自行保存到夸克，再将存储目录加入 STRM 选择范围并扫描。结果有效性、内容与标题是否一致取决于外部来源。

已测试 PanSou 合并响应和旧列表响应、参数编码、令牌隔离和更新、链接校验与去重、错误脱敏、响应限制、取消与并发释放，以及 Web 分页、筛选、复制、结果转义和账号切换。Linux 竞态、Bash、Docker 构建继续由 CI 检查。实际飞牛、真实 PanSou 服务和夸克播放仍需在 NAS 联调。
