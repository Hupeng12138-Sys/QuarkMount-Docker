# 云盘桥 Docker 版 0.2.0

把夸克网盘映射到飞牛文件管理中可见的 **mount/Quark** 文件夹。按需读取，支持浏览、复制到本地和分段读取。此版本只读，不上传、删除或同步文件，不会生成独立存储池或下载整个网盘。非官方个人测试版，一次运行一个挂载实例。不依赖原生 FPK、OpenList 或外部管理面板。

## 快速部署

需要 64 位 Intel / AMD 或 ARM64 飞牛设备、已启动的 Docker 引擎、Docker Compose v2 或更新版、Linux FUSE、findmnt 和 Bash。请使用管理员账号通过 SSH 在飞牛上操作。离线镜像已包含在压缩包内，访问夸克时仍然需要 NAS 联网。

1. 将压缩包传到飞牛的个人文件夹中解压。选择只有受信任管理员能修改的目录，避免公共写入目录。以下以解压后含有 `manage.sh` 的目录为 `/vol1/1000/QuarkDocker` 举例。按你的实际位置修改。不要把原生版与 Docker 版指向同一个挂载目录。
2. 如果只想挂载特定子文件夹，请先完成下方「可选配置」。默认映射账号的整个网盘，按文件所有者限制读取。
3. 在飞牛终端中运行以下命令。无需在 Windows 上安装 Docker。

```bash
cd /vol1/1000/QuarkDocker
sudo bash manage.sh up
```

4. 首次运行根据提示输入 Cookie。粘贴时屏幕不会回显，粘贴一次后按回车即可。脚本默认取执行 sudo 的账号 UID，无法判断时会要求输入。用 `id -u 用户名` 查看对应飞牛账号的数字 UID。
5. 看到「已验证宿主机挂载」后，在飞牛文件管理中刷新并打开项目下的 `mount/Quark`。例如 `/vol1/1000/QuarkDocker/mount/Quark`。对照夸克网页查看目录，先复制一个小文件到普通文件夹并打开，再尝试视频跳转。

脚本自动选择对应的 amd64 或 arm64 镜像，验证 SHA-256 后用 docker load 导入，使用项目名 quarkmount 启动。不会推送到 Docker Hub。重复运行 up 会重建服务，请先停止正在使用该挂载的播放器或复制任务。如果 NAS 重启，请重新执行 up。为了限制账号失效时的重试，默认异常退出最多重启三次，未安装开机任务。

## 在本机获取 Cookie

在可信电脑浏览器进入 [夸克网盘](https://pan.quark.cn/) 并登录自己的账号。打开开发者工具（通常按 F12）→「网络」，刷新后进入目标目录，筛选 `file/sort`。从相应网络请求的「请求头」中复制完整单行 Cookie 值。不要复制响应头 Set-Cookie、分享链接或整条 cURL 命令。

Cookie 相当于登录凭据，实际权限可能超过本应用的只读范围。仅在可信 NAS 的交互提示中输入，不要粘贴到聊天、命令行参数、Compose YAML、.env 或日志。用完后清空剪贴板。脚本将其明文存放到权限为 0600 的 `secrets/cookie.txt`，文件夹权限为 0700。NAS 管理员仍可读取。应用向 HTTPS 夸克域名发送登录信息，不向外部下载域名转发 Cookie。使用的网页版接口可能随服务规则变更或失效，请遵守网盘使用规则。

## 可选配置

第一次启动前可将 `settings.example` 复制为 `.env`，按实际情况修改。脚本已创建 .env 时请直接编辑，避免覆盖原配置。修改后重新运行 up。

| 参数 | 填写方式 |
| --- | --- |
| OWNER_UID | 有权读取的飞牛普通用户 UID，例如 1000，不能填 0。 |
| QUARK_ROOT | 0 表示根目录。只挂载一个子目录时，填写打开该目录后 file/sort 请求参数中的 pdir_fid。 |
| ACCESS | owner 仅文件所有者和管理员可读。shared 会让能进入路径的其他用户和服务读取挂载内容，使用前确认共享范围。 |

如需供飞牛影视或其他容器读取，建议先限制到夸克指定子目录。尽量让读取程序以相同 UID 运行。若选择 shared，父级目录和飞牛应用授权仍需允许访问。给其他容器映射时仅把本项目的 mount 目录只读挂入，传播模式选 rslave。不要把包括 secrets 在内的项目根目录共享给其他服务。备份和索引程序请排除网盘挂载，以免触发大量下载。

## 日常管理

在解压目录执行。Cookie 更新要先运行 cookie，再运行 up，因为替换后的凭据文件需要重新绑定到容器。

```bash
sudo bash manage.sh status    # 检查容器和宿主机挂载
sudo bash manage.sh logs      # 最近 60 行日志
sudo bash manage.sh cookie    # 交互更新 Cookie
sudo bash manage.sh up        # 启动或重新创建
sudo bash manage.sh down      # 停止并移除容器，保留凭据和镜像
sudo bash manage.sh release   # 仅在脚本创建过临时共享绑定时使用
```

彻底停用时先 down，确认 mount/Quark 的云端内容已消失，按需 release。确认已卸载再移除本地配置和镜像，在夸克中退出相关登录会话。不要在挂载状态下对项目目录执行递归清理。

## 原理和权限

Compose 将专用的 `./mount` 以 rshared 绑定到容器内 `/export`，在其子目录 `/export/Quark` 挂载 FUSE。若父目录尚未共享，脚本只对项目中的 mount 子目录创建临时自绑定并启用共享传播，不改根目录传播和 fstab。共享传播负责在宿主机和容器之间传递挂载事件，不是网络文件分享。详见 [Docker 绑定传播说明](https://docs.docker.com/engine/storage/bind-mounts/#configure-bind-propagation)。

应用无端口、无 Docker 套接字、未开启 privileged。挂载控制进程仍需较高权限，包括 [Docker 的 FUSE 设备与 SYS_ADMIN](https://docs.docker.com/engine/containers/run/#runtime-privilege-and-linux-capabilities)，另保留切换到普通用户、读取受限文件及停止子进程所需的少量能力。网络读取和文件系统工作进程以 UID 65532 运行。挂载使用只读、禁止执行和禁止设备标志。目录缓存约 45 秒，单个打开的文件最多预读约 2 MiB 到内存。速率、可播放性和分段读取取决于网络和夸克服务。

## 常见问题

- **缺少 /dev/fuse 或 Operation not permitted**　检查飞牛内核、Docker 设备映射、SYS_ADMIN 及主机安全策略。若 AppArmor 或其他策略阻止挂载，请让管理员核查该容器所需的具体权限。不要开启整个容器的特权模式或全局关闭安全机制。
- **缺少共享传播或宿主机目录为空**　确认 mount 是飞牛本地目录，容器内外映射关系正确。运行 status 和 logs。通过 `findmnt -T "$PWD/mount" -o TARGET,PROPAGATION` 查看父目录是否 shared。脚本只会自动处理专用目录，已有独立的非共享挂载不会被修改。
- **挂载点不为空**　不能在 mount/Quark 内放本地文件或隐藏文件。请将本地资料另存到其他目录。程序不清空目录。
- **能列目录但不能下载**　先核实网页端可以下载同一文件。检查 Cookie、账号权限、系统时间和网络，再尝试更新 Cookie。容器健康检查验证本地只读挂载，不持续检查云端授权。
- **不见文件或没有权限**　确认 .env 中 OWNER_UID 与当前飞牛账号匹配、上级目录可进入、QUARK_ROOT 对应正确目录。root 身份运行脚本创建的 .env 可能需要通过 sudo 编辑。
- **在 Docker 管理界面直接导入**　仅导入镜像不会创建目录、挂载传播和 Cookie 文件。推荐首次用脚本部署，随后可在飞牛 Docker 中查看容器。若要自行管理 Compose，请先准备相同的 .env、secrets/cookie.txt 和共享目录，用 `sudo bash manage.sh prepare` 准备目录，按设备架构导入 images 下的一个 tar，再以解压目录为工作路径使用 compose.yaml。不要同时启动两个项目。

## 构建和验证范围

离线包带有 src 目录、Dockerfile 和依赖许可。可选源码构建命令为 `docker build -t quarkmount-local:0.2.0 .`，需要联网下载基础镜像和 Go 依赖。自行构建后直接用 `docker compose -p quarkmount up -d`，需先准备好配置和共享目录。manage.sh up 每次都会导入发布包内镜像。

已验证 Docker Compose 配置、脚本语法、两种 Linux 架构的交叉编译、镜像清单、镜像层、程序权限与 SHA-256，12 项模拟测试通过。当前构建环境没有 Docker 引擎或飞牛设备，未实测 docker load、真实夸克账号下载或 FUSE 挂载传播。请先挂载小目录试用。
