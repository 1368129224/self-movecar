package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

//go:embed web/*.html
var webFS embed.FS

const (
	statusTTL  = 10 * time.Minute
	locTTL     = 60 * time.Minute
	sessionTTL = 24 * time.Hour
	cookieName = "movecar_admin"
)

type Settings struct {
	BarkURL          string `json:"barkUrl"`
	PublicURL        string `json:"publicUrl"`
	PhoneNumber      string `json:"phoneNumber"`
	DelaySeconds     int    `json:"delaySeconds"`
	BarkGroup        string `json:"barkGroup"`
	BarkLevel        string `json:"barkLevel"`
	BarkSound        string `json:"barkSound"`
	BarkCall         bool   `json:"barkCall"`
	BarkIcon         string `json:"barkIcon"`
	BarkEncAlgorithm string `json:"barkEncAlgorithm"`
	BarkEncMode      string `json:"barkEncMode"`
	BarkEncKey       string `json:"barkEncKey"`
	BarkEncIV        string `json:"barkEncIV"`
}

func defaultSettings() Settings {
	return Settings{
		DelaySeconds:     30,
		BarkGroup:        "MoveCar",
		BarkLevel:        "critical",
		BarkSound:        "minuet",
		BarkCall:         true,
		BarkIcon:         "https://cdn-icons-png.flaticon.com/512/741/741407.png",
		BarkEncAlgorithm: "AES128",
		BarkEncMode:      "CBC",
	}
}

func normalizeSettings(s Settings) Settings {
	s.BarkURL = strings.TrimSpace(s.BarkURL)
	s.PublicURL = strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
	s.PhoneNumber = strings.TrimSpace(s.PhoneNumber)
	s.BarkGroup = strings.TrimSpace(s.BarkGroup)
	s.BarkSound = strings.TrimSpace(s.BarkSound)
	s.BarkIcon = strings.TrimSpace(s.BarkIcon)
	s.BarkEncKey = strings.TrimSpace(s.BarkEncKey)
	s.BarkEncIV = strings.TrimSpace(s.BarkEncIV)
	if s.DelaySeconds < 0 {
		s.DelaySeconds = 0
	}
	switch strings.TrimSpace(s.BarkLevel) {
	case "", "active", "timeSensitive", "passive", "critical":
		s.BarkLevel = strings.TrimSpace(s.BarkLevel)
	default:
		s.BarkLevel = "critical"
	}
	switch strings.ToUpper(strings.TrimSpace(s.BarkEncAlgorithm)) {
	case "AES128", "AES192", "AES256":
		s.BarkEncAlgorithm = strings.ToUpper(strings.TrimSpace(s.BarkEncAlgorithm))
	default:
		s.BarkEncAlgorithm = "AES128"
	}
	switch strings.ToUpper(strings.TrimSpace(s.BarkEncMode)) {
	case "CBC", "ECB", "GCM":
		s.BarkEncMode = strings.ToUpper(strings.TrimSpace(s.BarkEncMode))
	default:
		s.BarkEncMode = "CBC"
	}
	return s
}

func validateBarkEncryption(s Settings) error {
	if s.BarkEncKey == "" {
		return nil
	}
	needKey := map[string]int{"AES128": 16, "AES192": 24, "AES256": 32}[s.BarkEncAlgorithm]
	if len(s.BarkEncKey) != needKey {
		return fmt.Errorf("%s 密钥长度必须为 %d 字节（当前 %d）", s.BarkEncAlgorithm, needKey, len(s.BarkEncKey))
	}
	if s.BarkEncIV != "" {
		if s.BarkEncMode == "CBC" && len(s.BarkEncIV) != 16 {
			return fmt.Errorf("CBC 模式 IV 长度必须为 16 字节（当前 %d）", len(s.BarkEncIV))
		}
		if s.BarkEncMode == "GCM" && len(s.BarkEncIV) != 12 {
			return fmt.Errorf("GCM 模式 IV 长度必须为 12 字节（当前 %d）", len(s.BarkEncIV))
		}
	}
	return nil
}

func (s Settings) barkEndpoints() []string {
	var out []string
	for _, u := range strings.Split(s.BarkURL, ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			out = append(out, u)
		}
	}
	return out
}

type SettingsStore struct {
	mu   sync.RWMutex
	path string
	cur  Settings
}

func newSettingsStore(dataDir string) *SettingsStore {
	st := &SettingsStore{
		path: filepath.Join(dataDir, "config.json"),
		cur:  defaultSettings(),
	}
	if raw, err := os.ReadFile(st.path); err == nil {
		s := defaultSettings()
		if err := json.Unmarshal(raw, &s); err != nil {
			log.Printf("warn: invalid %s, using defaults: %v", st.path, err)
		} else {
			st.cur = normalizeSettings(s)
		}
	}
	return st
}

func (s *SettingsStore) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

func (s *SettingsStore) Save(next Settings) error {
	next = normalizeSettings(next)
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.mu.Lock()
	s.cur = next
	s.mu.Unlock()
	return nil
}

type SessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time
}

func newSessionStore() *SessionStore {
	return &SessionStore{sessions: make(map[string]time.Time)}
}

func (s *SessionStore) Create() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(buf)
	now := time.Now()
	s.mu.Lock()
	for k, exp := range s.sessions {
		if now.After(exp) {
			delete(s.sessions, k)
		}
	}
	s.sessions[tok] = now.Add(sessionTTL)
	s.mu.Unlock()
	return tok, nil
}

func (s *SessionStore) Valid(tok string) bool {
	if tok == "" {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[tok]
	if !ok || now.After(exp) {
		delete(s.sessions, tok)
		return false
	}
	return true
}

func (s *SessionStore) Delete(tok string) {
	s.mu.Lock()
	delete(s.sessions, tok)
	s.mu.Unlock()
}

type Coord struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type Location struct {
	Lat      float64 `json:"lat"`
	Lng      float64 `json:"lng"`
	AmapURL  string  `json:"amapUrl"`
	AppleURL string  `json:"appleUrl"`
}

type State struct {
	mu              sync.RWMutex
	status          string
	statusExp       time.Time
	requesterLoc    *Location
	requesterLocExp time.Time
	requesterMsg    string
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// WGS-84 to GCJ-02 (China Mars coordinate system)
func wgs84ToGcj02(lat, lng float64) (float64, float64) {
	if lng < 72.004 || lng > 137.8347 || lat < 0.8293 || lat > 55.8271 {
		return lat, lng
	}
	const a = 6378245.0
	const ee = 0.00669342162296594323
	x, y := lng-105.0, lat-35.0
	dLat := -100.0 + 2.0*x + 3.0*y + 0.2*y*y + 0.1*x*y + 0.2*math.Sqrt(math.Abs(x)) +
		(20.0*math.Sin(6.0*x*math.Pi)+20.0*math.Sin(2.0*x*math.Pi))*2.0/3.0 +
		(20.0*math.Sin(y*math.Pi)+40.0*math.Sin(y/3.0*math.Pi))*2.0/3.0 +
		(160.0*math.Sin(y/12.0*math.Pi)+320.0*math.Sin(y*math.Pi/30.0))*2.0/3.0
	dLng := 300.0 + x + 2.0*y + 0.1*x*x + 0.1*x*y + 0.1*math.Sqrt(math.Abs(x)) +
		(20.0*math.Sin(6.0*x*math.Pi)+20.0*math.Sin(2.0*x*math.Pi))*2.0/3.0 +
		(20.0*math.Sin(x*math.Pi)+40.0*math.Sin(x/3.0*math.Pi))*2.0/3.0 +
		(150.0*math.Sin(x/12.0*math.Pi)+300.0*math.Sin(x/30.0*math.Pi))*2.0/3.0
	radLat := lat / 180.0 * math.Pi
	magic := math.Sin(radLat)
	magic = 1 - ee*magic*magic
	sqrtMagic := math.Sqrt(magic)
	dLat = (dLat * 180.0) / ((a * (1 - ee)) / (magic * sqrtMagic) * math.Pi)
	dLng = (dLng * 180.0) / (a / sqrtMagic * math.Cos(radLat) * math.Pi)
	return lat + dLat, lng + dLng
}

func makeLocation(c *Coord) *Location {
	gLat, gLng := wgs84ToGcj02(c.Lat, c.Lng)
	return &Location{
		Lat:      c.Lat,
		Lng:      c.Lng,
		AmapURL:  fmt.Sprintf("https://uri.amap.com/marker?position=%f,%f&name=位置", gLng, gLat),
		AppleURL: fmt.Sprintf("https://maps.apple.com/?ll=%f,%f&q=位置", gLat, gLng),
	}
}

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

func requestOrigin(r *http.Request, publicURL string) string {
	if publicURL != "" {
		return publicURL
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	host := r.Host
	if fwdHost := r.Header.Get("X-Forwarded-Host"); fwdHost != "" {
		host = strings.TrimSpace(strings.Split(fwdHost, ",")[0])
	}
	return scheme + "://" + host
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - len(data)%blockSize
	return append(data, bytes.Repeat([]byte{byte(pad)}, pad)...)
}

func randomASCII(n int) (string, error) {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i, b := range buf {
		buf[i] = chars[int(b)%len(chars)]
	}
	return string(buf), nil
}

func encryptBarkPayload(cfg Settings, plaintext []byte) (ciphertext string, iv string, err error) {
	if err = validateBarkEncryption(cfg); err != nil {
		return "", "", err
	}
	block, err := aes.NewCipher([]byte(cfg.BarkEncKey))
	if err != nil {
		return "", "", err
	}
	switch cfg.BarkEncMode {
	case "CBC":
		iv = cfg.BarkEncIV
		if iv == "" {
			if iv, err = randomASCII(aes.BlockSize); err != nil {
				return "", "", err
			}
		}
		padded := pkcs7Pad(plaintext, aes.BlockSize)
		out := make([]byte, len(padded))
		cipher.NewCBCEncrypter(block, []byte(iv)).CryptBlocks(out, padded)
		return base64.StdEncoding.EncodeToString(out), iv, nil
	case "ECB":
		padded := pkcs7Pad(plaintext, aes.BlockSize)
		out := make([]byte, len(padded))
		for i := 0; i < len(padded); i += aes.BlockSize {
			block.Encrypt(out[i:i+aes.BlockSize], padded[i:i+aes.BlockSize])
		}
		return base64.StdEncoding.EncodeToString(out), "", nil
	case "GCM":
		iv = cfg.BarkEncIV
		if iv == "" {
			if iv, err = randomASCII(12); err != nil {
				return "", "", err
			}
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return "", "", err
		}
		out := gcm.Seal(nil, []byte(iv), plaintext, nil)
		return base64.StdEncoding.EncodeToString(out), iv, nil
	default:
		return "", "", fmt.Errorf("不支持的加密模式: %s", cfg.BarkEncMode)
	}
}

func sendBark(client *http.Client, cfg Settings, title, body, targetURL string) error {
	endpoints := cfg.barkEndpoints()
	if len(endpoints) == 0 {
		return errors.New("Bark 地址未配置，请先在 /admin 后台设置")
	}
	payload := map[string]string{
		"title": title,
		"body":  body,
		"url":   targetURL,
	}
	if cfg.BarkGroup != "" {
		payload["group"] = cfg.BarkGroup
	}
	if cfg.BarkLevel != "" {
		payload["level"] = cfg.BarkLevel
	}
	if cfg.BarkSound != "" {
		payload["sound"] = cfg.BarkSound
	}
	if cfg.BarkCall {
		payload["call"] = "1"
	}
	if cfg.BarkIcon != "" {
		payload["icon"] = cfg.BarkIcon
	}

	form := url.Values{}
	if cfg.BarkEncKey != "" {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		ct, iv, err := encryptBarkPayload(cfg, raw)
		if err != nil {
			return err
		}
		form.Set("ciphertext", ct)
		if iv != "" {
			form.Set("iv", iv)
		}
	} else {
		for k, v := range payload {
			form.Set(k, v)
		}
	}

	var lastErr error
	sent := 0
	for _, endpoint := range endpoints {
		resp, err := client.PostForm(endpoint, form)
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			sent++
		} else {
			lastErr = fmt.Errorf("bark HTTP %d", resp.StatusCode)
		}
	}
	if sent == 0 {
		return lastErr
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	listenAddr := envOr("LISTEN_ADDR", "0.0.0.0")
	listenPort := envOr("LISTEN_PORT", "8080")
	adminPassword := os.Getenv("ADMIN_PASSWORD")
	dataDir := envOr("DATA_DIR", "./data")

	store := newSettingsStore(dataDir)
	sessions := newSessionStore()
	state := &State{}
	httpClient := &http.Client{Timeout: 10 * time.Second}

	indexTpl := template.Must(template.ParseFS(webFS, "web/index.html"))
	ownerHTML, err := webFS.ReadFile("web/owner.html")
	if err != nil {
		log.Fatal(err)
	}
	adminHTML, err := webFS.ReadFile("web/admin.html")
	if err != nil {
		log.Fatal(err)
	}

	requireAdmin := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(cookieName)
			if err != nil || !sessions.Valid(c.Value) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "error": "未登录或登录已过期"})
				return
			}
			next(w, r)
		}
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	mux.HandleFunc("GET /owner-confirm", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(ownerHTML)
	})

	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(adminHTML)
	})

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		cfg := store.Get()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = indexTpl.Execute(w, map[string]any{
			"Phone":        cfg.PhoneNumber,
			"DelaySeconds": cfg.DelaySeconds,
		})
	})

	mux.HandleFunc("POST /api/admin/login", func(w http.ResponseWriter, r *http.Request) {
		if adminPassword == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "error": "服务端未配置 ADMIN_PASSWORD"})
			return
		}
		var req struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid json"})
			return
		}
		if subtle.ConstantTimeCompare([]byte(req.Password), []byte(adminPassword)) != 1 {
			time.Sleep(300 * time.Millisecond)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "error": "密码错误"})
			return
		}
		tok, err := sessions.Create()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": "session error"})
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     cookieName,
			Value:    tok,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   isHTTPS(r),
			MaxAge:   int(sessionTTL.Seconds()),
		})
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	})

	mux.HandleFunc("POST /api/admin/logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookieName); err == nil {
			sessions.Delete(c.Value)
		}
		http.SetCookie(w, &http.Cookie{
			Name:     cookieName,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			Secure:   isHTTPS(r),
			MaxAge:   -1,
		})
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	})

	mux.HandleFunc("GET /api/admin/config", requireAdmin(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, store.Get())
	}))

	mux.HandleFunc("POST /api/admin/config", requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		s := defaultSettings()
		if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&s); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid json"})
			return
		}
		s = normalizeSettings(s)
		if u, err := url.Parse(s.PublicURL); s.PublicURL == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "请填写有效的公网访问地址（需以 http:// 或 https:// 开头）"})
			return
		}
		if err := validateBarkEncryption(s); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
			return
		}
		if err := store.Save(s); err != nil {
			log.Printf("save config error: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": "保存配置失败: " + err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "config": store.Get()})
	}))

	mux.HandleFunc("POST /api/admin/test-bark", requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		cfg := store.Get()
		var req Settings
		if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&req); err == nil {
			cfg = normalizeSettings(req)
		}
		confirmURL := requestOrigin(r, cfg.PublicURL) + "/owner-confirm"
		if err := sendBark(httpClient, cfg, "挪车测试通知", "✅ Bark 推送配置正常，点击可打开车主确认页", confirmURL); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	}))

	mux.HandleFunc("GET /api/admin/qrcode", requireAdmin(func(w http.ResponseWriter, _ *http.Request) {
		pub := store.Get().PublicURL
		if pub == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "请先在后台填写并保存公网访问地址"})
			return
		}
		png, err := qrcode.Encode(pub+"/", qrcode.Medium, 512)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(png)
	}))

	mux.HandleFunc("POST /api/notify", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Message  string `json:"message"`
			Location *Coord `json:"location"`
			Delayed  bool   `json:"delayed"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid json"})
			return
		}
		msg := strings.TrimSpace(req.Message)
		if msg == "" {
			msg = "车旁有人等待"
		}

		cfg := store.Get()
		now := time.Now()
		var loc *Location
		body := "🚗 挪车请求\n💬 留言: " + msg
		if req.Location != nil && (req.Location.Lat != 0 || req.Location.Lng != 0) {
			loc = makeLocation(req.Location)
			body += "\n📍 已附带位置信息，点击查看"
		} else {
			body += "\n⚠️ 未提供位置信息"
		}

		state.mu.Lock()
		state.status = "waiting"
		state.statusExp = now.Add(statusTTL)
		state.requesterMsg = msg
		if loc != nil {
			state.requesterLoc = loc
			state.requesterLocExp = now.Add(locTTL)
		} else {
			state.requesterLoc = nil
		}
		state.mu.Unlock()

		if req.Delayed && cfg.DelaySeconds > 0 {
			timer := time.NewTimer(time.Duration(cfg.DelaySeconds) * time.Second)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}

		cfg = store.Get()
		confirmURL := requestOrigin(r, cfg.PublicURL) + "/owner-confirm"
		if err := sendBark(httpClient, cfg, "挪车请求", body, confirmURL); err != nil {
			log.Printf("bark error: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	})

	mux.HandleFunc("GET /api/get-location", func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now()
		state.mu.RLock()
		loc := state.requesterLoc
		locValid := loc != nil && now.Before(state.requesterLocExp)
		msg := ""
		if now.Before(state.statusExp) {
			msg = state.requesterMsg
		}
		state.mu.RUnlock()

		if !locValid && msg == "" {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "No location"})
			return
		}
		resp := map[string]any{"message": msg}
		if locValid {
			resp["lat"] = loc.Lat
			resp["lng"] = loc.Lng
			resp["amapUrl"] = loc.AmapURL
			resp["appleUrl"] = loc.AppleURL
		}
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /api/owner-confirm", func(w http.ResponseWriter, _ *http.Request) {
		state.mu.Lock()
		state.status = "confirmed"
		state.statusExp = time.Now().Add(statusTTL)
		state.mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{"success": true})
	})

	mux.HandleFunc("GET /api/check-status", func(w http.ResponseWriter, _ *http.Request) {
		now := time.Now()
		state.mu.RLock()
		status := "waiting"
		if state.status != "" && now.Before(state.statusExp) {
			status = state.status
		}
		state.mu.RUnlock()

		writeJSON(w, http.StatusOK, map[string]any{"status": status})
	})

	addr := net.JoinHostPort(listenAddr, listenPort)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if adminPassword == "" {
		log.Printf("warn: ADMIN_PASSWORD is empty; /admin login will be disabled")
	}
	log.Printf("self-movecar listening on %s (data: %s, bark endpoints: %d)", addr, dataDir, len(store.Get().barkEndpoints()))
	log.Fatal(srv.ListenAndServe())
}
