package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func ready() { fmt.Println("READY"); os.Stdout.Close() }

var errReload = errors.New("网页请求重新加载")

func mounted() (bool, error) {
	b, e := os.ReadFile("/proc/self/mountinfo")
	if e != nil {
		return false, e
	}
	return mounts(string(b))
}
func unmount() error {
	yes, err := mounted()
	if err != nil || !yes {
		return err
	}
	return unix.Unmount(target, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
}
func health() error {
	if _, err := os.Stat(readyFile); err != nil {
		return errors.New("挂载服务尚未就绪")
	}
	ok, err := mounted()
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("挂载已断开")
	}
	var st unix.Statfs_t
	if err = unix.Statfs(target, &st); err != nil {
		return err
	}
	if st.Type != unix.FUSE_SUPER_MAGIC || st.Flags&unix.ST_RDONLY == 0 {
		return errors.New("未检测到只读 FUSE 文件系统")
	}
	client := http.Client{Timeout: 2 * time.Second}
	res, e := client.Head("http://127.0.0.1:9868/health")
	if e != nil {
		return errors.New("播放服务不可用")
	}
	res.Body.Close()
	if res.StatusCode != 204 {
		return errors.New("播放服务状态异常")
	}
	return nil
}
func attach(c *Config) (*os.File, error) {
	yes, err := mounted()
	if err != nil {
		return nil, err
	}
	if yes {
		if _, err = os.Stat(target); !errors.Is(err, unix.ENOTCONN) {
			return nil, errors.New("已有挂载，请先停止旧实例")
		}
		if err = unmount(); err != nil {
			return nil, err
		}
	}
	fd, err := unix.Open(target, unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("请创建空目录 mount/Quark，不能使用符号链接")
	}
	dir := os.NewFile(uintptr(fd), target)
	defer dir.Close()
	if _, err = dir.Readdirnames(1); err != io.EOF {
		return nil, errors.New("mount/Quark 不为空或不可读，拒绝覆盖")
	}
	var st unix.Stat_t
	if err = unix.Fstat(fd, &st); err != nil {
		return nil, err
	}
	c.GID = st.Gid
	file, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("无法打开 /dev/fuse，请检查设备映射及 fnOS 的 FUSE 支持")
	}
	args := fmt.Sprintf("fd=%d,rootmode=40000,user_id=0,group_id=0,allow_other,default_permissions,max_read=131072", file.Fd())
	err = unix.Mount(source, fmt.Sprintf("/proc/self/fd/%d", dir.Fd()), "fuse.quarkmount", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, args)
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("FUSE 挂载失败，请检查 SYS_ADMIN、AppArmor 和宿主机权限：%w", err)
	}
	return file, nil
}
func supervise(ctx context.Context) error {
	raw, err := os.ReadFile("/secrets/cookie.txt")
	if err != nil {
		return errors.New("无法读取 secrets/cookie.txt")
	}
	if saved, e := os.ReadFile("/state/account.cookie"); e == nil {
		raw = saved
	} else if !errors.Is(e, os.ErrNotExist) {
		return errors.New("无法读取网页登录凭据")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("unconfigured=1")
	}
	c, err := configFrom(string(raw), os.Getenv("QUARK_ROOT"), os.Getenv("OWNER_UID"), os.Getenv("ACCESS"))
	if err != nil {
		return err
	}
	c.Mobile, err = loadMobile("/state")
	if err != nil {
		return err
	}
	c.AuthFolder = "/state"
	key, err := os.ReadFile("/secrets/strm.key")
	if err != nil {
		return errors.New("请用 manage.sh up 初始化播放密钥")
	}
	c.Video, err = videoConfig(os.Getenv("STRM_HOST"), os.Getenv("STRM_PORT"), os.Getenv("STRM_INTERVAL"), os.Getenv("VIDEO_MODE"), key)
	if err != nil {
		return err
	}
	if err = applyRuntime(&c, "/state"); err != nil {
		return err
	}
	file, err := attach(&c)
	if err != nil {
		return err
	}
	defer file.Close()
	defer func() {
		if e := unmount(); e != nil {
			fmt.Fprintln(os.Stderr, "卸载失败", e)
		}
	}()
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	cmd := exec.Command("/quarkmount", "worker")
	cmd.Env = []string{"LANG=C.UTF-8"}
	cmd.Stdin = bytes.NewReader(data)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: c.UID, Gid: 65532}}
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{file}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("启动普通用户工作进程失败：%w", err)
	}
	file.Close()
	msg := make(chan string, 1)
	scanned := make(chan struct{})
	go func() { s := bufio.NewScanner(out); s.Scan(); msg <- s.Text(); close(scanned) }()
	stopped := make(chan error, 1)

	defer func() {
		_ = os.Remove(readyFile)
		if e := unmount(); e != nil {
			fmt.Fprintln(os.Stderr, "卸载失败", e)
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-stopped
		}
	}()
	go func() { <-scanned; stopped <- cmd.Wait(); close(stopped) }()
	select {
	case <-ctx.Done():
		return nil
	case <-time.After(24 * time.Second):
		return errors.New("夸克连接超时，请检查网络")
	case s := <-msg:
		if s == "" {
			return errors.New("工作进程初始化失败")
		}
		if s != "READY" {
			return errors.New(s)
		}
	}
	if err = os.WriteFile(readyFile, []byte("ready\n"), 0600); err != nil {
		return err
	}
	if err = health(); err != nil {
		return err
	}
	fmt.Println("Web 管理中心已启动，只读挂载已就绪。请在网页完成夸克扫码登录和配置。")
	triggers := make(chan os.Signal, 1)
	signal.Notify(triggers, syscall.SIGUSR1)
	defer signal.Stop(triggers)
	reload := time.NewTicker(time.Second)
	defer reload.Stop()
	for {
		select {
		case <-reload.C:
			if _, e := os.Stat("/state/reload.request"); e == nil {
				if e = os.Remove("/state/reload.request"); e != nil {
					return errors.New("无法应用网页配置")
				}
				return errReload
			}
		case <-triggers:
			_ = cmd.Process.Signal(syscall.SIGUSR1)
		case <-ctx.Done():
			fmt.Println("正在断开挂载")
			return nil
		case <-stopped:
			return errors.New("FUSE 工作进程已退出")
		}
	}
}
func run() error {
	if len(os.Args) != 2 {
		return errors.New("参数错误")
	}
	switch os.Args[1] {
	case "version":
		fmt.Printf("云桥 %s\nUI %s\n", appVersion, dashboardDigest())
		return nil
	case "admin-set":
		return setAdminFromReader("/state", os.Stdin)
	case "admin-status":
		_, e := loadAdminCredentials("/state")
		return e
	case "health":
		return health()
	case "worker":
		if os.Geteuid() == 0 {
			return errors.New("拒绝以 root 身份读取网盘")
		}
		var c Config
		if json.NewDecoder(os.Stdin).Decode(&c) != nil {
			return errors.New("配置读取失败")
		}
		os.Stdin.Close()
		return serve(c)
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		for ctx.Err() == nil {
			if e := supervise(ctx); !errors.Is(e, errReload) {
				return e
			}
		}
		return nil
	}
	return errors.New("未知操作")
}
func main() {
	if err := run(); err != nil {
		if len(os.Args) == 2 && os.Args[1] == "worker" {
			fmt.Println(err)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
