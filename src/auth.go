package main

import (
	"bufio"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const adminAuthFile = "admin-auth.json"
const passwordIterations = 600000

var adminNotConfigured = errors.New("尚未设置管理账号，请在 NAS 项目目录运行 sudo bash manage.sh admin")
var adminAuthInvalid = errors.New("管理账号配置无法读取，请在 NAS 本机重置管理账号")
var adminAuthChanged = errors.New("管理账号已发生变化，请重新登录")

type adminCredentials struct {
	Version                                   int
	Algorithm, Username, Salt, Hash, Revision string
	Iterations                                int
}
type webSession struct {
	Until    time.Time
	Revision string
}

func validAdminUsername(s string) bool {
	if len(s) < 3 || len(s) > 32 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}
func validAdminPassword(s string) bool {
	n := utf8.RuneCountInString(s)
	return utf8.ValidString(s) && len(s) <= 1024 && n >= 12 && n <= 128 && strings.IndexFunc(s, unicode.IsControl) < 0
}
func makeAdminCredentials(username, password string) (adminCredentials, error) {
	if !validAdminUsername(username) || !validAdminPassword(password) {
		return adminCredentials{}, errors.New("账号须为 3–32 位字母、数字或 _.-，密码须为 12–128 个字符且不含控制字符")
	}
	var salt [32]byte
	if _, e := rand.Read(salt[:]); e != nil {
		return adminCredentials{}, e
	}
	hash, e := pbkdf2.Key(sha256.New, password, salt[:], passwordIterations, 32)
	if e != nil {
		return adminCredentials{}, e
	}
	return adminCredentials{Version: 1, Algorithm: "pbkdf2-sha256", Username: username, Salt: base64.RawStdEncoding.EncodeToString(salt[:]), Hash: base64.RawStdEncoding.EncodeToString(hash), Revision: randomHex(), Iterations: passwordIterations}, nil
}
func loadAdminCredentials(folder string) (adminCredentials, error) {
	dir, e := os.OpenRoot(folder)
	if e != nil {
		return adminCredentials{}, adminAuthInvalid
	}
	defer dir.Close()
	f, e := dir.Open(adminAuthFile)
	if errors.Is(e, os.ErrNotExist) {
		return adminCredentials{}, adminNotConfigured
	}
	if e != nil {
		return adminCredentials{}, adminAuthInvalid
	}
	defer f.Close()
	var a adminCredentials
	d := json.NewDecoder(io.LimitReader(f, 16384))
	d.DisallowUnknownFields()
	if d.Decode(&a) != nil || d.Decode(&struct{}{}) != io.EOF {
		return adminCredentials{}, adminAuthInvalid
	}
	salt, se := base64.RawStdEncoding.DecodeString(a.Salt)
	hash, he := base64.RawStdEncoding.DecodeString(a.Hash)
	revision, re := hex.DecodeString(a.Revision)
	if a.Version != 1 || a.Algorithm != "pbkdf2-sha256" || !validAdminUsername(a.Username) || a.Iterations < passwordIterations || a.Iterations > 2000000 || se != nil || he != nil || re != nil || len(salt) != 32 || len(hash) != 32 || len(revision) != 32 {
		return adminCredentials{}, adminAuthInvalid
	}
	return a, nil
}
func (a adminCredentials) matches(username, password string) bool {
	if len(password) > 1024 || len(username) > 128 {
		return false
	}
	salt, se := base64.RawStdEncoding.DecodeString(a.Salt)
	expected, he := base64.RawStdEncoding.DecodeString(a.Hash)
	if se != nil || he != nil {
		return false
	}
	actual, e := pbkdf2.Key(sha256.New, password, salt, a.Iterations, 32)
	if e != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actual, expected)&subtle.ConstantTimeCompare([]byte(username), []byte(a.Username)) == 1
}

// The OS lock also covers the local reset command. A password verified before
// another reset cannot overwrite that newer administrator record.
func saveAdminCredentials(folder string, a adminCredentials, expectedRevision string) error {
	unlock, e := lockAdminFile(folder)
	if e != nil {
		return errors.New("管理账号配置正忙或无法写入，请稍后重试")
	}
	defer unlock()
	if expectedRevision != "" {
		current, err := loadAdminCredentials(folder)
		if err != nil || current.Revision != expectedRevision {
			return adminAuthChanged
		}
	}
	b, e := json.Marshal(a)
	if e != nil {
		return e
	}
	dir, e := os.OpenRoot(folder)
	if e != nil {
		return e
	}
	defer dir.Close()
	return atomicWrite(dir, adminAuthFile, b, 0600)
}
func setAdminCredentials(folder, username, password, expectedRevision string) error {
	a, e := makeAdminCredentials(username, password)
	if e != nil {
		return e
	}
	return saveAdminCredentials(folder, a, expectedRevision)
}
func setAdminFromReader(folder string, input io.Reader) error {
	s := bufio.NewScanner(io.LimitReader(input, 2048))
	s.Buffer(make([]byte, 2048), 2048)
	if !s.Scan() {
		return errors.New("未读取管理员账号")
	}
	username := s.Text()
	if !s.Scan() {
		return errors.New("未读取管理员密码")
	}
	password := s.Text()
	if s.Scan() || s.Err() != nil {
		return errors.New("管理员输入格式无效")
	}
	return setAdminCredentials(folder, username, password, "")
}
func (p *panel) allowAuthAttempt() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if now.After(p.window) {
		p.window = now.Add(time.Minute)
		p.attempts = 0
	}
	if p.attempts >= 12 {
		return false
	}
	p.attempts++
	return true
}
func expireAdminCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionName, Path: adminPath, MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}
func (p *panel) login(w http.ResponseWriter, r *http.Request) {
	var req struct{ Username, Password string }
	if !readJSON(w, r, &req) {
		http.Error(w, "请使用账号和密码登录", 400)
		return
	}
	if !p.allowAuthAttempt() {
		http.Error(w, "尝试过于频繁，请稍后再试", 429)
		return
	}
	a, e := loadAdminCredentials(p.authFolder)
	if e != nil {
		http.Error(w, e.Error(), 503)
		return
	}
	if !a.matches(strings.TrimSpace(req.Username), req.Password) {
		http.Error(w, "账号或密码不正确", 401)
		return
	}
	current, e := loadAdminCredentials(p.authFolder)
	if e != nil || current.Revision != a.Revision {
		http.Error(w, adminAuthChanged.Error(), 401)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for id, s := range p.sessions {
		if !s.Until.After(now) || s.Revision != a.Revision {
			delete(p.sessions, id)
		}
	}
	if len(p.sessions) >= 32 {
		for id := range p.sessions {
			delete(p.sessions, id)
			break
		}
	}
	id := randomHex()
	p.sessions[id] = webSession{Until: now.Add(12 * time.Hour), Revision: a.Revision}
	http.SetCookie(w, &http.Cookie{Name: sessionName, Value: id, Path: adminPath, SameSite: http.SameSiteStrictMode, HttpOnly: true, Secure: r.TLS != nil, MaxAge: 43200})
	w.WriteHeader(204)
}
func (p *panel) changeAdminPassword(w http.ResponseWriter, r *http.Request) {
	var req struct{ Username, CurrentPassword, Password string }
	if !readJSON(w, r, &req) || !validAdminUsername(req.Username) || !validAdminPassword(req.Password) {
		http.Error(w, "账号须为 3–32 位字母、数字或 _.-，新密码须为 12–128 个字符", 400)
		return
	}
	if !p.allowAuthAttempt() {
		http.Error(w, "尝试过于频繁，请稍后再试", 429)
		return
	}
	a, e := loadAdminCredentials(p.authFolder)
	if e != nil {
		http.Error(w, adminAuthInvalid.Error(), 503)
		return
	}
	if !a.matches(a.Username, req.CurrentPassword) {
		http.Error(w, "当前密码不正确", 403)
		return
	}
	if e = setAdminCredentials(p.authFolder, req.Username, req.Password, a.Revision); e != nil {
		if errors.Is(e, adminAuthChanged) {
			http.Error(w, e.Error(), 409)
		} else {
			http.Error(w, "无法保存管理账号，请检查 state 目录权限", 500)
		}
		return
	}
	p.mu.Lock()
	p.sessions = map[string]webSession{}
	p.mu.Unlock()
	expireAdminCookie(w)
	w.WriteHeader(204)
}
