package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/*.html
var webFS embed.FS

const (
	statusTTL = 10 * time.Minute
	locTTL    = 60 * time.Minute
)

type Config struct {
	Port         string
	BarkURLs     []string
	BarkGroup    string
	BarkLevel    string
	BarkSound    string
	BarkCall     string
	BarkIcon     string
	PhoneNumber  string
	PublicURL    string
	DelaySeconds int
}

type Coord struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

type Location struct {
	Lat       float64 `json:"lat"`
	Lng       float64 `json:"lng"`
	AmapURL   string  `json:"amapUrl"`
	AppleURL  string  `json:"appleUrl"`
	Timestamp int64   `json:"timestamp,omitempty"`
}

type State struct {
	mu              sync.RWMutex
	status          string
	statusExp       time.Time
	requesterLoc    *Location
	requesterLocExp time.Time
	requesterMsg    string
	ownerLoc        *Location
	ownerLocExp     time.Time
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func loadConfig() Config {
	delay, err := strconv.Atoi(envOr("DELAY_SECONDS", "30"))
	if err != nil || delay < 0 {
		delay = 30
	}
	var barkURLs []string
	for _, u := range strings.Split(os.Getenv("BARK_URL"), ",") {
		if u = strings.TrimRight(strings.TrimSpace(u), "/"); u != "" {
			barkURLs = append(barkURLs, u)
		}
	}
	return Config{
		Port:         envOr("PORT", "8080"),
		BarkURLs:     barkURLs,
		BarkGroup:    envOr("BARK_GROUP", "MoveCar"),
		BarkLevel:    envOr("BARK_LEVEL", "critical"),
		BarkSound:    envOr("BARK_SOUND", "minuet"),
		BarkCall:     envOr("BARK_CALL", "1"),
		BarkIcon:     envOr("BARK_ICON", "https://cdn-icons-png.flaticon.com/512/741/741407.png"),
		PhoneNumber:  strings.TrimSpace(os.Getenv("PHONE_NUMBER")),
		PublicURL:    strings.TrimRight(strings.TrimSpace(os.Getenv("PUBLIC_URL")), "/"),
		DelaySeconds: delay,
	}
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

func makeLocation(c *Coord, withTS bool) *Location {
	gLat, gLng := wgs84ToGcj02(c.Lat, c.Lng)
	loc := &Location{
		Lat:      c.Lat,
		Lng:      c.Lng,
		AmapURL:  fmt.Sprintf("https://uri.amap.com/marker?position=%f,%f&name=位置", gLng, gLat),
		AppleURL: fmt.Sprintf("https://maps.apple.com/?ll=%f,%f&q=位置", gLat, gLng),
	}
	if withTS {
		loc.Timestamp = time.Now().UnixMilli()
	}
	return loc
}

func requestOrigin(r *http.Request, publicURL string) string {
	if publicURL != "" {
		return publicURL
	}
	scheme := "http"
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = strings.TrimSpace(strings.Split(proto, ",")[0])
	} else if r.TLS != nil {
		scheme = "https"
	}
	host := r.Host
	if fwdHost := r.Header.Get("X-Forwarded-Host"); fwdHost != "" {
		host = strings.TrimSpace(strings.Split(fwdHost, ",")[0])
	}
	return scheme + "://" + host
}

func sendBark(client *http.Client, cfg Config, title, body, targetURL string) error {
	if len(cfg.BarkURLs) == 0 {
		return errors.New("BARK_URL is not configured")
	}
	form := url.Values{
		"title": {title},
		"body":  {body},
		"url":   {targetURL},
	}
	if cfg.BarkGroup != "" {
		form.Set("group", cfg.BarkGroup)
	}
	if cfg.BarkLevel != "" {
		form.Set("level", cfg.BarkLevel)
	}
	if cfg.BarkSound != "" {
		form.Set("sound", cfg.BarkSound)
	}
	if cfg.BarkCall != "" && cfg.BarkCall != "0" {
		form.Set("call", cfg.BarkCall)
	}
	if cfg.BarkIcon != "" {
		form.Set("icon", cfg.BarkIcon)
	}

	var lastErr error
	sent := 0
	for _, endpoint := range cfg.BarkURLs {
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
	cfg := loadConfig()
	state := &State{}
	httpClient := &http.Client{Timeout: 10 * time.Second}

	indexTpl := template.Must(template.ParseFS(webFS, "web/index.html"))
	ownerHTML, err := webFS.ReadFile("web/owner.html")
	if err != nil {
		log.Fatal(err)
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

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = indexTpl.Execute(w, map[string]any{
			"Phone":        cfg.PhoneNumber,
			"DelaySeconds": cfg.DelaySeconds,
		})
	})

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

		now := time.Now()
		var loc *Location
		body := "🚗 挪车请求\n💬 留言: " + msg
		if req.Location != nil && (req.Location.Lat != 0 || req.Location.Lng != 0) {
			loc = makeLocation(req.Location, false)
			body += "\n📍 已附带位置信息，点击查看"
		} else {
			body += "\n⚠️ 未提供位置信息"
		}

		state.mu.Lock()
		state.status = "waiting"
		state.statusExp = now.Add(statusTTL)
		state.requesterMsg = msg
		state.ownerLoc = nil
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

	mux.HandleFunc("POST /api/owner-confirm", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Location *Coord `json:"location"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)

		now := time.Now()
		state.mu.Lock()
		if req.Location != nil && (req.Location.Lat != 0 || req.Location.Lng != 0) {
			state.ownerLoc = makeLocation(req.Location, true)
			state.ownerLocExp = now.Add(locTTL)
		}
		state.status = "confirmed"
		state.statusExp = now.Add(statusTTL)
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
		var ownerLoc *Location
		if state.ownerLoc != nil && now.Before(state.ownerLocExp) {
			ownerLoc = state.ownerLoc
		}
		state.mu.RUnlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"status":        status,
			"ownerLocation": ownerLoc,
		})
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("self-movecar listening on :%s (bark endpoints: %d)", cfg.Port, len(cfg.BarkURLs))
	log.Fatal(srv.ListenAndServe())
}
