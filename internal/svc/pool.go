package svc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
)

// Manager 拥有所有受管空调的生命周期。它以一份配置（设备列表 + 默认值）+ 一个 opener
// 函数构造；Start 为每台设备启动一个 Managed，Stop 全部关闭，Reload 在不重启未变设备
// 的前提下更新集合。Health 报告每台设备的状态。
//
// Manager 是"哪些设备受管"的唯一真源；MQTT 发布器、健康服务器、配对流程都向它查询
// 当前集合，而不是各自持有一份副本。
type Manager struct {
	mu       sync.Mutex
	devices  map[string]*Managed // 以 SN 为键
	order    []string             // 稳定迭代顺序（配置顺序的 SN）
	def      Defaults
	open     DeviceOpener
	registry *Registry
	ready    chan struct{} // 首次 Start 成功后关闭
	closed   bool
}

// NewManager 构造一个 Manager。opener 函数每台设备每次（重）连调用一次；registry 供
// 配对流程以及把配置文件中的设备 SN 解析为 (uuid, advHex) 使用。
func NewManager(def Defaults, open DeviceOpener, registry *Registry) *Manager {
	return &Manager{
		devices:   map[string]*Managed{},
		def:       def,
		open:      open,
		registry:  registry,
		ready:     make(chan struct{}),
	}
}

// Resolve 用注册表把设备 SN 解析为 (uuid, advHex)。SN 未配对时返回错误。
func (m *Manager) Resolve(sn string) (uuid, advHex string, err error) {
	if m.registry == nil {
		return "", "", errors.New("no registry configured")
	}
	rec, err := m.registry.Find(sn)
	if err != nil {
		return "", "", err
	}
	if rec == nil {
		return "", "", fmt.Errorf("device %q not paired; run `midea-ble-mqtt pair` first", sn)
	}
	return rec.UUID, rec.AdvertisData, nil
}

// Start 并发打开 + 握手每台已配置设备。不因单台连接失败而阻塞——连接失败的设备会由
// 其自身生命周期循环按退避重试。仅在某个设备的配置解析（SN → 注册表）失败时返回
// 第一个错误。
func (m *Manager) Start(ctx context.Context, cfgs []DeviceConfig) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("manager closed")
	}
	// 构造受管集合。从注册表把 SN 解析为 (uuid, advHex)。
	m.devices = map[string]*Managed{}
	m.order = m.order[:0]
	for _, cfg := range cfgs {
		uuid, advHex, err := m.Resolve(cfg.SN)
		if err != nil {
			m.mu.Unlock()
			return fmt.Errorf("device %q: %w", cfg.SN, err)
		}
		md := NewManaged(cfg, uuid, advHex, m.def, m.open)
		m.devices[cfg.SN] = md
		m.order = append(m.order, cfg.SN)
	}
	devices := make([]*Managed, 0, len(m.devices))
	for _, sn := range m.order {
		devices = append(devices, m.devices[sn])
	}
	m.mu.Unlock()

	for _, md := range devices {
		md.Start(ctx)
	}
	close(m.ready)
	return nil
}

// Stop 关闭所有受管设备并等待它们结束。幂等。
func (m *Manager) Stop() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	devices := make([]*Managed, 0, len(m.devices))
	for _, sn := range m.order {
		if md, ok := m.devices[sn]; ok {
			devices = append(devices, md)
		}
	}
	m.mu.Unlock()

	for _, md := range devices {
		_ = md.Close()
	}
	return nil
}

// Reload 在不重启未变设备的前提下应用新配置集合。当 SN、UUID 与所有配置字段都一致
// 时视为未变。新设备启动；移除设备停止；变更设备先停再启。
func (m *Manager) Reload(ctx context.Context, cfgs []DeviceConfig) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("manager closed")
	}
	// 按 SN 构造新集合，每台从注册表解析。
	newSet := map[string]*Managed{}
	newOrder := make([]string, 0, len(cfgs))
	toStart := []*Managed{}
	toStop := []*Managed{}
	for _, cfg := range cfgs {
		uuid, advHex, err := m.Resolve(cfg.SN)
		if err != nil {
			m.mu.Unlock()
			return fmt.Errorf("device %q: %w", cfg.SN, err)
		}
		if md, ok := m.devices[cfg.SN]; ok && md.uuid == uuid && md.cfg == cfg {
			// 未变：保留。
			newSet[cfg.SN] = md
			newOrder = append(newOrder, cfg.SN)
			continue
		}
		// 新增或变更：构造全新 Managed，调度旧设备（若有）停止与新设备启动。
		if md, ok := m.devices[cfg.SN]; ok {
			toStop = append(toStop, md)
		}
		md := NewManaged(cfg, uuid, advHex, m.def, m.open)
		newSet[cfg.SN] = md
		newOrder = append(newOrder, cfg.SN)
		toStart = append(toStart, md)
	}
	// m.devices 中不在 newSet 的必须停止。
	for _, sn := range m.order {
		if md, ok := m.devices[sn]; ok {
			if _, keep := newSet[sn]; !keep {
				toStop = append(toStop, md)
			}
		}
	}
	m.devices = newSet
	m.order = newOrder
	m.mu.Unlock()

	// 先停移除/变更设备，再启新增/变更设备。
	for _, md := range toStop {
		_ = md.Close()
	}
	for _, md := range toStart {
		md.Start(ctx)
	}
	return nil
}

// Ready 返回一个通道，在首次 Start 完成后关闭（不论单台设备结果如何）。供健康端点
// 阻塞直到 Manager 初始化完成。
func (m *Manager) Ready() <-chan struct{} { return m.ready }

// Get 返回给定 SN 的 Managed 设备，不存在返回 nil。
func (m *Manager) Get(sn string) *Managed {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.devices[sn]
}

// All 按配置顺序返回所有受管设备。
func (m *Manager) All() []*Managed {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Managed, 0, len(m.order))
	for _, sn := range m.order {
		if md, ok := m.devices[sn]; ok {
			out = append(out, md)
		}
	}
	return out
}

// Health 返回所有受管设备的运行时状态。
func (m *Manager) Health() []DeviceStatus {
	devices := m.All()
	out := make([]DeviceStatus, 0, len(devices))
	for _, md := range devices {
		out = append(out, md.Status())
	}
	return out
}

// AddDevice 把一台刚配对的设备插入 Manager 并启动。供配对流程在成功握手 + 注册表
// upsert 后调用。
func (m *Manager) AddDevice(ctx context.Context, cfg DeviceConfig) error {
	uuid, advHex, err := m.Resolve(cfg.SN)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("manager closed")
	}
	if _, exists := m.devices[cfg.SN]; exists {
		m.mu.Unlock()
		return fmt.Errorf("device %q already managed", cfg.SN)
	}
	md := NewManaged(cfg, uuid, advHex, m.def, m.open)
	m.devices[cfg.SN] = md
	m.order = append(m.order, cfg.SN)
	m.mu.Unlock()
	md.Start(ctx)
	return nil
}

// RemoveDevice 停止并从 Manager 中移除一台设备。不从注册表移除（调用方经 unpair 端点
// 显式执行）。
func (m *Manager) RemoveDevice(sn string) error {
	m.mu.Lock()
	md, ok := m.devices[sn]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("device %q not managed", sn)
	}
	delete(m.devices, sn)
	for i, s := range m.order {
		if s == sn {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.mu.Unlock()
	return md.Close()
}

// ProductionOpener 是守护进程生产环境使用的默认 DeviceOpener。它封装 internal/ac.Open，
// 使 Manager 的生命周期代码可用不同的 opener（sessiontest 模拟器）测试而无需改本函数。
func ProductionOpener(ctx context.Context, uuid, advHex string, opt ac.Options) (ac.IDevice, error) {
	dev, _, err := ac.Open(ctx, uuid, advHex, nil, opt)
	if err != nil {
		return nil, err
	}
	return dev, nil
}

// SetDefaults 更新默认值，仅对随后构造的 Managed 设备生效。既有设备在 Reload 前保持
// 原默认值。
func (m *Manager) SetDefaults(def Defaults) {
	m.mu.Lock()
	m.def = def
	m.mu.Unlock()
}

// Defaults 返回当前默认值。
func (m *Manager) Defaults() Defaults {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.def
}

// waitStable 是测试用的小工具，等待所有设备要么连接要么报首个错误。生产代码不使用。
func (m *Manager) waitStable(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		allSettled := true
		for _, md := range m.All() {
			st := md.Status()
			if !st.Online && st.LastErr == "" {
				allSettled = false
				break
			}
		}
		if allSettled {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("timeout waiting for devices to settle")
}