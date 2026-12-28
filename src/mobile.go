package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"unicode"
)

const mobileFile = "mobile.json"
const mobileAPI = "https://drive-m.quark.cn/1/clouddrive/file/"
const mobileUA = "Mozilla/5.0 (Linux; Android 13) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Chrome/112.0.0.0 Mobile Safari/537.36 Quark/7.4.5.680"

// Store parameters, never a replayable arbitrary URL. Runtime requests always
// use our fixed HTTPS endpoint and operation-specific parameters.
type mobileAccount struct{ Params url.Values }

var mobileFields = strings.Fields("kps sign vcode st __uid uid uc_param_str pr fr ve dt app entry data_from device_model device_brand device_name device_id utdid ut dn pf bi cp gi sv la nt nw kt ch ds bt bm ni ss mi pc sn bd bssid imei imsi android_id cChannel subpub bq utparam")

func parseMobile(raw string) (*mobileAccount, error) {
	bad := errors.New("请输入完整的夸克手机端 HTTPS 请求 URL，地址须属于 drive-m.quark.cn/1/clouddrive/")
	if len(raw) > 32768 || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return nil, bad
	}
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u.Scheme != "https" || u.Hostname() != "drive-m.quark.cn" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || !strings.HasPrefix(u.Path, "/1/clouddrive/") {
		return nil, bad
	}
	// Captured App URLs can contain literal '+'. Preserve it as credential data.
	input, e := url.ParseQuery(strings.ReplaceAll(u.RawQuery, "+", "%2B"))
	if e != nil {
		return nil, bad
	}
	p := url.Values{}
	for _, k := range mobileFields {
		values := input[k]
		if len(values) > 1 {
			return nil, errors.New("手机端 URL 含重复的认证参数")
		}
		if len(values) == 1 && values[0] != "" {
			if len(values[0]) > 16384 || strings.IndexFunc(values[0], unicode.IsControl) >= 0 {
				return nil, bad
			}
			p.Set(k, values[0])
		}
	}
	if p.Get("kps") == "" || p.Get("sign") == "" || p.Get("vcode") == "" {
		return nil, errors.New("手机端请求 URL 缺少 kps、sign 或 vcode，请使用登录后访问网盘的完整请求 URL")
	}
	// Use Android identity only when supplied as Android. Reject TV/iOS imports
	// instead of relabelling their authentication material.
	if fr := p.Get("fr"); fr != "" && fr != "android" {
		return nil, errors.New("请导入 Android 手机 App 的请求 URL（fr=android）")
	}
	p.Set("pr", "ucpro")
	p.Set("fr", "android")
	return &mobileAccount{Params: p}, nil
}
func (a *mobileAccount) valid() bool {
	if a == nil || a.Params == nil {
		return false
	}
	_, e := parseMobile(mobileAPI + "sort?" + a.Params.Encode())
	return e == nil
}
func loadMobile(folder string) (*mobileAccount, error) {
	b, e := os.ReadFile(folder + "/" + mobileFile)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	var a mobileAccount
	if e != nil || json.Unmarshal(b, &a) != nil || !a.valid() {
		return nil, errors.New("手机端凭据文件无效，请检查 state/mobile.json")
	}
	return &a, nil
}
func (p *panel) importMobile(w http.ResponseWriter, r *http.Request) {
	var req struct{ URL string }
	if !readJSON(w, r, &req) {
		http.Error(w, "请求无效或 URL 过长", 400)
		return
	}
	a, e := parseMobile(req.URL)
	req.URL = ""
	if e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	d := newDrive("")
	d.mobile = a
	d.client = p.l.drive.client
	ctx, cancel := context.WithTimeout(r.Context(), 20e9)
	defer cancel()
	if _, e = d.list(ctx, p.l.root, true); e != nil {
		http.Error(w, "手机凭据验证失败，请检查有效期、目录权限和网络。原配置已保留。", 502)
		return
	}
	b, _ := json.Marshal(a)
	if p.replaceAccountState(mobileFile, b) != nil {
		http.Error(w, "无法保存手机凭据，请检查 state 权限", 500)
		return
	}
	w.WriteHeader(204)
	p.restartSoon()
}
func (p *panel) clearMobile(w http.ResponseWriter, r *http.Request) {
	p.accountMu.Lock()
	defer p.accountMu.Unlock()
	if p.writeState("account.epoch", []byte(randomHex())) != nil {
		http.Error(w, "无法更新账号索引标识", 500)
		return
	}
	dir, e := os.OpenRoot(p.folder)
	if e != nil {
		http.Error(w, "无法读取配置目录", 500)
		return
	}
	defer dir.Close()
	if e = dir.Remove(mobileFile); e != nil && !errors.Is(e, os.ErrNotExist) {
		http.Error(w, "无法移除手机端配置", 500)
		return
	}
	w.WriteHeader(204)
	p.restartSoon()
}
