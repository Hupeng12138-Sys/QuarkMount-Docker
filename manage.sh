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
  up|cookie|prepare|status|logs|down|release) ;;
  *) echo "用法：sudo bash manage.sh {up|cookie|prepare|status|logs|down|release}"; exit 0;;
esac
[[ $EUID -eq 0 ]] || die "请使用 sudo bash manage.sh $action"
for name in mount mount/Quark secrets secrets/cookie.txt .env; do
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
}
if [[ $action == cookie ]]; then
  write_cookie
  echo "已更新。请重新执行 sudo bash manage.sh up 以重新加载。"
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
if [[ $action == up ]]; then
  if [[ ! -f .env ]]; then
    owner=${SUDO_UID:-0}
    if [[ "$owner" == 0 ]]; then owner=$(stat -c %u "$base"); fi
    if [[ "$owner" == 0 ]]; then read -rp "请输入飞牛文件所有者的数字 UID（可用 id -u 用户名 查询）：" owner; fi
    [[ "$owner" =~ ^[1-9][0-9]*$ ]] || die "无效 UID"
    printf 'OWNER_UID=%s\nQUARK_ROOT=0\nACCESS=owner\n' "$owner" > .env
    echo "默认只读挂载整个网盘，所有者 UID 为 $owner。可在 .env 中修改。"
  fi
  [[ -s secrets/cookie.txt ]] || write_cookie
  [[ -f secrets/cookie.txt ]] || die "secrets/cookie.txt 必须是普通文件"
  chmod 700 secrets
  chmod 600 secrets/cookie.txt
  dc config -q
  prepare
  image="images/quarkmount-$arch.tar"
  [[ -f "$image" ]] || die "缺少离线镜像 $image"
  (cd images && sha256sum -c "quarkmount-$arch.sha256")
  docker load -i "$image"
  dc up -d --force-recreate --pull never
  for ((i=0; i<42; i++)); do
    if ours && dc exec -T quarkmount /quarkmount health >/dev/null 2>&1; then
      printf '已验证宿主机挂载：%s\n' "$dest"
      exit 0
    fi
    sleep 1
  done
  dc logs --tail 15
  die "尚未确认宿主机挂载，请检查上方日志、账号和共享传播。"
fi
[[ -f .env ]] || die "请先运行 up"
case "$action" in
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
