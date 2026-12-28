# 云桥 0.12.1 更名版

项目名称统一改为“云桥”，Web 英文标识为 YUNQIAO。登录页、侧栏、浏览器标题、管理账号提示、文档和 Docker 镜像标题均已更新。本版仅调整品牌名称与发布版本，功能继续沿用 0.12.0。

## 保留配置升级

1. 在原项目目录执行 `sudo bash manage.sh down`。
2. 备份并保留 `.env`、`state/`、`secrets/`、`strm/`、`strm-accounts/` 和原 `mount/` 目录。备份时不要递归复制挂载中的云端内容。
3. 用新版程序文件覆盖原项目文件，包括 `src/`、`images/`、`scripts/`、`licenses/`、`Dockerfile`、`compose.yaml`、`manage.sh` 和隐藏配置文件。
4. 执行 `sudo bash manage.sh up`，强制刷新浏览器，即可看到“云桥”。继续使用原管理员账号和密码。

已有夸克账号凭据、PanSou 服务设置、STRM 目录选择、转存记录、播放设置及 STRM 文件保持兼容。保留 `secrets/strm.key` 以保持原播放链接。无需因更名重新扫码、重新设置管理员或重建媒体库。

为兼容现有部署，GitHub 仓库地址、压缩包内的 `QuarkDocker/` 目录、Compose 项目标识 `quarkmount`、内部镜像名、配置文件名和 API 标识继续沿用。新版镜像版本为 `quarkmount-local:0.12.1`，Docker 镜像标题为“云桥”。请覆盖原部署目录升级，避免另建目录启动第二个实例。

搜索转存功能见 [0.12.0 使用说明](UPGRADE-0.12.0.md)，PanSou 部署见 [0.11.0 说明](UPGRADE-0.11.0.md)。从 0.10.0 以前升级时仍需先选择 STRM 范围，详见 [目录选择说明](UPGRADE-0.10.0.md)。
