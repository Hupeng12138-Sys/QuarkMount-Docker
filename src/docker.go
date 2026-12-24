package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	parent    = "/export"
	target    = parent + "/Quark"
	source    = "quarkmount-docker"
	readyFile = "/run/ready"
)

func configFrom(secret, root, uid, access string) (Config, error) {
	c := Config{Cookie: strings.TrimPrefix(secret, "\ufeff"), Root: root}
	if err := c.validate(); err != nil {
		return c, err
	}
	id, e := strconv.ParseUint(uid, 10, 32)
	if e != nil || id == 0 || id >= 4294967295 {
		return c, errors.New("OWNER_UID 必须是飞牛用户的非零数字 UID")
	}
	c.UID = uint32(id)
	switch access {
	case "owner", "":
	case "shared":
		c.Shared = true
	default:
		return c, errors.New("ACCESS 只能为 owner 或 shared")
	}
	return c, nil
}

// Identify just our mount, and require propagation on the immediate parent.
func mounts(info string) (bool, error) {
	shared := false
	mounted := false
	for l := range strings.SplitSeq(info, "\n") {
		pre, post, ok := strings.Cut(l, " - ")
		if !ok {
			continue
		}
		fields := strings.Fields(pre)
		kind := strings.Fields(post)
		if len(fields) < 6 || len(kind) < 2 {
			continue
		}
		switch fields[4] {
		case parent:
			for _, v := range fields[6:] {
				if strings.HasPrefix(v, "shared:") {
					shared = true
				}
			}
		case target:
			if mounted || kind[0] != "fuse.quarkmount" || kind[1] != source {
				return false, fmt.Errorf("%s 已有其他挂载，拒绝覆盖", target)
			}
			mounted = true
		}
	}
	if !shared {
		return false, errors.New("缺少共享传播，请检查 mount 目录及 Compose 的 rshared 配置")
	}
	return mounted, nil
}
