package svc

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"time"
)

// HealthServer 是守护进程的 HTTP 健康/控制端点。
//
// 路由：
//   GET  /healthz           → 200 if Manager 已初始化
//   GET  /devices            → JSON：所有受管设备的 {sn,name,online,last_seen,...}
//   POST /pair               → 触发扫描 + 握手配对（表单：sn? 过滤前缀，name? 友好名）
//   POST /unpair             → 从注册表 + Manager 移除一台设备
//   POST /reload             → SIGHUP 等价，热重载配置
//
// 默认绑定 127.0.0.1:9099；可经配置覆盖。仅本机使用，无认证。
type HealthServer struct {
	mgr     *Manager
	pairer  *Pairer
	server  *http.Server
	cfg     HealthConfig
}

// HealthConfig 是配置文件中 health 块。
type HealthConfig struct {
	Bind string `yaml:"bind"` // 如 "127.0.0.1:9099"
	Path string `yaml:"path"`  // 未使用；保留
}

// DefaultHealthConfig 返回默认。
func DefaultHealthConfig() HealthConfig {
	return HealthConfig{Bind: "127.0.0.1:9099"}
}

// NewHealthServer 构造一个健康服务器。Start 后开始监听；Stop 关闭。
func NewHealthServer(cfg HealthConfig, mgr *Manager, pairer *Pairer) *HealthServer {
	if cfg.Bind == "" {
		cfg = DefaultHealthConfig()
	}
	return &HealthServer{mgr: mgr, pairer: pairer, cfg: cfg}
}

// Start 启动 HTTP 服务。返回后立即监听。
func (h *HealthServer) Start() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", h.handleHealthz)
	mux.HandleFunc("/devices", h.handleDevices)
	mux.HandleFunc("/pair", h.handlePair)
	mux.HandleFunc("/unpair", h.handleUnpair)
	mux.HandleFunc("/reload", h.handleReload)

	h.server = &http.Server{
		Addr:    h.cfg.Bind,
		Handler: mux,
	}
	ln, err := net.Listen("tcp", h.cfg.Bind)
	if err != nil {
		return fmt.Errorf("health listen: %w", err)
	}
	go func() {
		_ = h.server.Serve(ln)
	}()
	return nil
}

// Bind 返回实际绑定地址。
func (h *HealthServer) Bind() string { return h.cfg.Bind }

// Stop 优雅关闭。
func (h *HealthServer) Stop() error {
	if h.server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return h.server.Shutdown(ctx)
}

func (h *HealthServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	select {
	case <-h.mgr.Ready():
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("initializing"))
	}
}

func (h *HealthServer) handleDevices(w http.ResponseWriter, r *http.Request) {
	health := h.mgr.Health()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(health)
}

// handlePair 接受 JSON 或表单：
//   {"sn":"12345678AC0001","name":"客厅"}   （sn 为可选前缀过滤）
// 成功返回配对结果。
func (h *HealthServer) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		SN   string `json:"sn"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		// 尝试表单
		req.SN = r.FormValue("sn")
		req.Name = r.FormValue("name")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := h.pairer.PairOne(ctx, 15*time.Second, req.SN)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if result == nil {
		http.Error(w, "no device paired", http.StatusNotFound)
		return
	}
	// 配对成功，按需加入 Manager。
	if req.Name != "" {
		_ = h.mgr.AddDevice(r.Context(), DeviceConfig{SN: result.Device.SN, Name: req.Name})
	} else {
		_ = h.mgr.AddDevice(r.Context(), DeviceConfig{SN: result.Device.SN, Name: "Midea AC " + result.Device.SN})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"sn":    result.Device.SN,
		"uuid":  result.Device.UUID,
		"rssi":  result.Device.RSSI,
		"name":  req.Name,
	})
}

func (h *HealthServer) handleUnpair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct{ SN string `json:"sn"` }
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.SN == "" {
		req.SN = r.FormValue("sn")
	}
	if req.SN == "" {
		http.Error(w, "sn required", http.StatusBadRequest)
		return
	}
	_ = h.mgr.RemoveDevice(req.SN)
	_, _ = h.pairer.Unpair(req.SN)
	w.WriteHeader(http.StatusNoContent)
}

// handleReload 触发一次热重载。实际的配置重新解析由 main 在收到 SIGHUP 时做；这里
// 通知调用方，main 通过 ReloadHandler 注册回调。
type ReloadHandler func(ctx context.Context) error

var reloadHandler ReloadHandler

// SetReloadHandler 注册 reload 回调（由 main 在启动时调用）。
func SetReloadHandler(h ReloadHandler) { reloadHandler = h }

func (h *HealthServer) handleReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if reloadHandler == nil {
		http.Error(w, "reload not configured", http.StatusNotImplemented)
		return
	}
	if err := reloadHandler(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// （文件末尾无其他声明；如需复用 Defaults，调用 DefaultDefaults。）