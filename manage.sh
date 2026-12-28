#!/usr/bin/env bash
set -euo pipefail
umask 077
cd -- "$(dirname -- "$0")"
base=$(pwd -P)
p="$base/mount"
dest="$p/Quark"
die(){ printf '错误：%s\n' "$*" >&2; exit 1; }
action=${1:-help}
case "$action" in
  up|cookie|prepare|status|logs|down|release|scan|admin|version) ;;
  *) echo "用法：sudo bash manage.sh {up|cookie|prepare|status|logs|down|release|scan|admin|version}"; exit 0;;
esac
[[ $EUID -eq 0 ]] || die "请使用 sudo bash manage.sh $action"
for name in mount mount/Quark secrets secrets/cookie.txt secrets/strm.key strm strm-accounts state .env; do
  [[ ! -L "$name" ]] || die "$name 不允许是符号链接"
done
case "$(uname -m)" in
  x86_64|amd64) arch=amd64;;
  aarch64|arm64) arch=arm64;;
  *) die "仅支持 64 位 x86 或 ARM Linux";;
esac
write_cookie(){
  mkdir -p secrets
  chmod 700 secrets
  local value tmp
  printf '请粘贴夸克网页版 Cookie 后回车（输入隐藏）：' >&2
  IFS= read -rs value || die "未读取 Cookie"
  echo >&2
  [[ "$value" == *=* && ${#value} -lt 32769 ]] || die "Cookie 格式不正确"
  tmp=$(mktemp secrets/.cookie.XXXXXXXX)
  printf '%s\n' "$value" > "$tmp"
  unset value
  mv -fT -- "$tmp" secrets/cookie.txt
  if [[ -d state ]]; then
    local saved epoch
    epoch=$(mktemp state/.epoch.XXXXXXXX)
    od -An -N32 -tx1 /dev/urandom | tr -d '[:space:]' > "$epoch"
    chown --reference=state "$epoch"
    chmod 600 "$epoch"
    mv -fT -- "$epoch" state/account.epoch
    saved=$(mktemp state/.cookie.XXXXXXXX)
    cat secrets/cookie.txt > "$saved"
    chown --reference=state "$saved"
    chmod 600 "$saved"
    mv -fT -- "$saved" state/account.cookie
  fi
}
if [[ $action == cookie ]]; then
  write_cookie
  echo "网页登录凭据已更新。请重新执行 sudo bash manage.sh up 以重新加载；已启用的手机凭据仍优先使用。"
  exit 0
fi
shared(){ [[ "$(findmnt -rn -T "$p" -o PROPAGATION)" == *shared* ]]; }
ours(){
  [[ "$(findmnt -rn -M "$dest" -o FSTYPE,SOURCE 2>/dev/null)" == "fuse.quarkmount quarkmount-docker" ]]
}
prepare(){
  [[ -c /dev/fuse ]] || die "未检测到 /dev/fuse，请检查飞牛系统的 FUSE 支持"
  [[ -d "$p" ]] || mkdir -m 0755 "$p"
  if ! mountpoint -q "$dest"; then
    [[ -d "$dest" ]] || mkdir -m 0755 "$dest"
  fi
  # A shared parent is necessary for mount propagation back to fnOS.
  if ! shared; then
    if findmnt -rn -M "$p" >/dev/null; then die "mount 已有独立的非共享挂载，未改动，请另选部署目录"; fi
    [[ -z "$(find "$p" -mindepth 1 -maxdepth 1 ! -name Quark -print -quit)" ]] || die "mount 必须是专用目录"
    mount --bind "$p" "$p"
    if ! mount --make-shared "$p"; then umount "$p"; die "无法设置专用目录的共享传播"; fi
    mid=$(findmnt -rn -M "$p" -o ID)
    printf '%s\n' "$p" > "/run/quarkmount-bind-$mid"
    echo "已临时为 mount 创建共享绑定。停用后可用 release 解除。"
  fi
  shared || die "未启用共享传播"
}
if [[ $action == release ]]; then
  mid=$(findmnt -rn -M "$p" -o ID || true)
  [[ "$mid" =~ ^[0-9]+$ && -f /run/quarkmount-bind-$mid ]] || die "当前目录没有本脚本创建的绑定，无需解除"
  [[ "$(cat "/run/quarkmount-bind-$mid")" == "$p" ]] || die "目录与记录不符"
  if findmnt -rn -M "$dest" >/dev/null; then die "请先停止挂载"; fi
  umount "$p"
  rm -f -- "/run/quarkmount-bind-$mid"
  echo "已解除专用目录的临时共享绑定。"
  exit 0
fi
if [[ $action == prepare ]]; then prepare; echo "专用目录已就绪"; exit 0; fi
docker compose version >/dev/null || die "需要 Docker Compose v2 或更高版本"
dc(){ docker compose --project-name quarkmount --env-file .env -f compose.yaml "$@"; }
unset OWNER_UID ACCESS QUARK_ROOT STRM_HOST STRM_PORT VIDEO_MODE STRM_INTERVAL
verify_running_ui(){
  local expected actual
  [[ -f images/ui.sha256 ]] || die "缺少页面校验文件，请完整覆盖新版程序与 images 目录"
  expected=$(awk 'NR==1 { print $1 }' images/ui.sha256)
  [[ "$expected" =~ ^[0-9a-f]{64}$ ]] || die "页面校验文件无效"
  actual=$(dc exec -T quarkmount /quarkmount version) || die "运行容器不支持版本校验，请使用新版 manage.sh up 重建"
  [[ "$actual" == $'云桥 0.15.1\nUI '"$expected" ]] || die "运行容器与发布包不一致。请在原部署目录完整覆盖新版，再运行 sudo bash manage.sh up"
  printf '%s\n' "$actual"
}
if [[ $action == version ]]; then
  [[ -f .env ]] || die "请先在原项目目录启动服务"
  verify_running_ui
  exit 0
fi
load_image(){
  local image="images/quarkmount-$arch.tar"
  [[ -f "$image" ]] || die "缺少离线镜像 $image"
  (cd images && sha256sum -c "quarkmount-$arch.sha256")
  docker load -i "$image"
}
admin_container(){
  docker run --rm -i --pull never --network none --read-only --cap-drop ALL \
    --security-opt no-new-privileges:true --user "$owner:65532" \
    --volume "$base/state:/state:rw" quarkmount-local:0.15.1 "$@"
}
write_admin(){
  [[ -t 0 && -t 1 ]] || die "设置管理账号需要交互终端，请通过 SSH 运行 sudo bash manage.sh admin"
  local web_user first second
  read -rp "云桥管理账号（默认 admin，3–32 位字母数字或 _.-）：" web_user
  web_user=${web_user:-admin}
  [[ "$web_user" =~ ^[a-zA-Z0-9_.-]{3,32}$ ]] || die "管理账号格式不正确"
  printf '设置管理密码（12–128 个字符，输入隐藏）：' >&2
  IFS= read -rs first || die "未读取管理密码"
  echo >&2
  printf '再次输入管理密码：' >&2
  IFS= read -rs second || die "未读取确认密码"
  echo >&2
  [[ "$first" == "$second" ]] || die "两次输入的密码不一致"
  if ! printf '%s\n%s\n' "$web_user" "$first" | admin_container admin-set; then
    unset first second
    die "管理账号保存失败，请检查密码长度和 state 权限"
  fi
  unset first second
  echo "管理账号密码已更新，请在网页使用新账号密码登录。"
}
if [[ $action == admin ]]; then
  [[ -f .env && -d state ]] || die "请先运行 up 初始化部署目录"
  owner=$(sed -n 's/^OWNER_UID=//p' .env)
  [[ "$owner" =~ ^[1-9][0-9]*$ && "$(stat -c %u state)" == "$owner" ]] || die "请检查 OWNER_UID 和 state 所有者"
  load_image
  write_admin
  exit 0
fi
if [[ $action == up ]]; then
  if [[ ! -f .env ]]; then
    owner=${SUDO_UID:-0}
    if [[ "$owner" == 0 ]]; then owner=$(stat -c %u "$base"); fi
    if [[ "$owner" == 0 ]]; then read -rp "请输入飞牛文件所有者的数字 UID（可用 id -u 用户名 查询）：" owner; fi
    [[ "$owner" =~ ^[1-9][0-9]*$ ]] || die "无效 UID"
    printf 'OWNER_UID=%s\nQUARK_ROOT=0\nACCESS=owner\n' "$owner" > .env
    echo "默认只读挂载整个网盘，所有者 UID 为 $owner。可在 .env 中修改。"
  fi
  if ! grep -q '^STRM_HOST=' .env; then
    read -rp "请输入飞牛局域网 IPv4 地址（例如 192.168.1.100）：" host
    [[ "$host" =~ ^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.)[0-9.]+$ ]] || die "请填写私有网络的数字 IPv4 地址"
    printf '\nSTRM_HOST=%s\n' "$host" >> .env
  fi
  owner=$(sed -n 's/^OWNER_UID=//p' .env)
  [[ "$owner" =~ ^[1-9][0-9]*$ ]] || die "请在 .env 中填写 OWNER_UID=数字"
  mkdir -p secrets
  [[ -e secrets/cookie.txt ]] || touch secrets/cookie.txt
  [[ -f secrets/cookie.txt ]] || die "secrets/cookie.txt 必须是普通文件"
  chmod 700 secrets
  chmod 600 secrets/cookie.txt
  if [[ ! -e secrets/strm.key ]]; then
    head -c 32 /dev/urandom >secrets/strm.key
  fi
  [[ -f secrets/strm.key && $(wc -c <secrets/strm.key) -eq 32 ]] || die "播放密钥长度不正确"
  chmod 600 secrets/strm.key
  if [[ ! -d state ]]; then
    mkdir -m 0700 state
    chown "$owner" state
  fi
  [[ "$(stat -c %u state)" == "$owner" ]] || die "请检查 state 目录所有者和 OWNER_UID"
  chmod 0700 state
  if [[ ! -d strm ]]; then
    mkdir -m 0700 strm
    chown "$owner" strm
  fi
  [[ "$(stat -c %u strm)" == "$owner" ]] || die "请核对 strm 目录所有者和 OWNER_UID，不要复用其他媒体库"
  if grep -qx 'ACCESS=shared' .env; then chmod 0755 strm; else chmod 0700 strm; fi
  if [[ ! -d strm-accounts ]]; then
    mkdir -m 0700 strm-accounts
    chown "$owner" strm-accounts
  fi
  [[ "$(stat -c %u strm-accounts)" == "$owner" ]] || die "请核对 strm-accounts 目录所有者和 OWNER_UID"
  if grep -qx 'ACCESS=shared' .env; then chmod 0755 strm-accounts; else chmod 0700 strm-accounts; fi
  dc config -q
  prepare
  load_image
  if [[ ! -f state/admin-auth.json ]]; then
    echo "首次使用账号密码登录，请设置云桥管理员。"
    write_admin
  else
    admin_container admin-status || die "管理账号配置无效，请运行 sudo bash manage.sh admin 重置"
  fi
  dc up -d --force-recreate --pull never
  for ((i=0; i<42; i++)); do
    if ours && dc exec -T quarkmount /quarkmount health >/dev/null 2>&1; then
      verify_running_ui
      printf '已验证宿主机挂载：%s\n' "$dest"
      printf '本地 STRM 媒体目录：%s/strm （后台扫描中，可通过 logs 查看进度）\n' "$base"
      web_host=$(sed -n 's/^STRM_HOST=//p' .env)
      web_port=$(sed -n 's/^STRM_PORT=//p' .env)
      printf 'Web 管理：http://%s:%s/  请使用云桥管理员账号和密码登录。\n' "$web_host" "${web_port:-9868}"
      exit 0
    fi
    sleep 1
  done
  dc logs --tail 15
  die "尚未确认宿主机挂载，请检查上方日志、账号和共享传播。"
fi
[[ -f .env ]] || die "请先运行 up"
case "$action" in
  scan) dc kill -s SIGUSR1 quarkmount; echo "已请求扫描，请用 logs 查看结果。";;
  status)
    dc ps -a
    ours || die "宿主机上未发现挂载"
    dc exec -T quarkmount /quarkmount health
    echo "容器和宿主机挂载正常：$dest";;
  logs) dc logs --tail 60;;
  down)
    dc down
    if ours; then die "仍有宿主机挂载，请检查是否有其他实例占用"; fi
    echo "服务已停止。网盘和本地配置均保留。";;
esac
