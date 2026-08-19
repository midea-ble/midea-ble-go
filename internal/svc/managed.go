package svc

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
)

// DeviceStatus 是一台受管空调的运行时快照，由 Manager 经 Health() 与 HTTP /devices
// 端点上报。
type DeviceStatus struct {
	SN       string    `json:"sn"`
	Name     string    `json:"name"`
	Online   bool      `json:"online"`
	LastSeen time.Time `json:"last_seen"`
	LastErr  string    `json:"last_error,omitempty"`
	ConnAt   time.Time `json:"connected_at,omitempty"`
}

// StateChange 是 Manager 扇出给订阅者（主要是 MQTT 发布器）的状态变更事件。它携带
// 设备侧更新产生的 *ac.Status 以及产生该事件的设备标识。Status 为 nil 表示设备离线
// （调用方应发布 availability=false + 保留的最后状态）。
type StateChange struct {
	SN     string
	Name   string
	Online bool
	Status *ac.Status // Online==false 时为 nil
}

// DeviceConfig 是守护进程配置文件中每台空调的配置块。
type DeviceConfig struct {
	SN           string        `yaml:"sn"`
	Name         string        `yaml:"name"`
	Keepalive    time.Duration `yaml:"keepalive"`
	OpTimeout    time.Duration `yaml:"op_timeout"`
	MaxReconnect int           `yaml:"max_reconnect"`
	PollInterval time.Duration `yaml:"poll_interval"`
}

// Defaults 是全局默认块，应用于任何零值的每设备字段。单独定义以便 Manager 在 Reload
// 时无需重新解析 YAML 即可应用。
type Defaults struct {
	Keepalive    time.Duration `yaml:"keepalive"`
	OpTimeout    time.Duration `yaml:"op_timeout"`
	MaxReconnect int           `yaml:"max_reconnect"`
	PollInterval time.Duration `yaml:"poll_interval"`
	ReconnectMin time.Duration `yaml:"reconnect_min"`
	ReconnectMax time.Duration `yaml:"reconnect_max"`
}

// DefaultDefaults 返回配置文件省略 `defaults:` 块时使用的内置默认时序参数。
func DefaultDefaults() Defaults {
	return Defaults{
		Keepalive:    30 * time.Second,
		OpTimeout:    30 * time.Second,
		MaxReconnect: 3,
		PollInterval: 60 * time.Second,
		ReconnectMin: 2 * time.Second,
		ReconnectMax: 5 * time.Minute,
	}
}

// ApplyDefaults 返回 cfg 的一份副本，任何零值的每设备字段用 d 填充。Manager 在构造
// Managed 设备时调用。
func (d Defaults) ApplyDefaults(cfg DeviceConfig) DeviceConfig {
	out := cfg
	if out.Keepalive == 0 {
		out.Keepalive = d.Keepalive
	}
	if out.OpTimeout == 0 {
		out.OpTimeout = d.OpTimeout
	}
	if out.MaxReconnect == 0 {
		out.MaxReconnect = d.MaxReconnect
	}
	if out.PollInterval == 0 {
		out.PollInterval = d.PollInterval
	}
	return out
}

// DeviceOpener 是 Manager 用来打开 + 握手一台设备的函数。生产环境调用
// internal/ac.Open + IDevice.Connect；测试环境返回一个由 sessiontest 模拟器支撑的
// 设备。解耦它使 Manager 可完全离线测试。
type DeviceOpener func(ctx context.Context, uuid, advHex string, opt ac.Options) (ac.IDevice, error)

// Managed 是 Manager 拥有的每台空调的生命周期单元。它在 Start 时打开 + 握手设备，
// 保持连接常活，在掉线时按指数退避重连，把设备侧 Watch() 推送扇出给订阅者，并运行
// 一个轮询器作为同步安全网。
//
// 所有公开方法并发安全。
type Managed struct {
	cfg    DeviceConfig
	uuid   string
	advHex string
	open   DeviceOpener
	opt    ac.Options
	def    Defaults

	mu       sync.Mutex
	dev      ac.IDevice
	state    *ac.Status // 最近一次设备状态（首次快照前为 nil）
	online   bool
	connAt   time.Time
	lastSeen time.Time
	lastErr  string
	closing  bool

	subs    map[int]chan StateChange
	nextSub int

	cancel context.CancelFunc // 取消生命周期 goroutine
	done   chan struct{}      // 生命周期 goroutine 退出时关闭
}

// NewManaged 构造一台 Managed 设备。uuid + advHex 来自注册表（由 Manager 从设备
// SN 解析）。open 是 opener 函数（生产或测试）。cfg 在内部保留原始值（用于 Reload
// 时按原始 cfg 判等），opt 由 ApplyDefaults 派生。
func NewManaged(cfg DeviceConfig, uuid, advHex string, def Defaults, open DeviceOpener) *Managed {
	applied := def.ApplyDefaults(cfg)
	opt := ac.Options{
		C1Interval:   1500 * time.Millisecond,
		StepInterval: 1200 * time.Millisecond,
		BizInterval:  100 * time.Millisecond,
		BizReplyWait: 5 * time.Second,
		Keepalive:    applied.Keepalive,
		OpTimeout:    applied.OpTimeout,
		MaxReconnect: applied.MaxReconnect,
	}
	return &Managed{
		cfg:    cfg, // 保留原始 cfg，便于 Reload 判等
		uuid:   uuid,
		advHex: advHex,
		open:   open,
		opt:    opt,
		def:    def,
		subs:   map[int]chan StateChange{},
		done:   make(chan struct{}),
	}
}

// SN 返回设备序列号。
func (m *Managed) SN() string { return m.cfg.SN }

// Name 返回设备友好名称。
func (m *Managed) Name() string { return m.cfg.Name }

// UUID 返回 BLE UUID。
func (m *Managed) UUID() string { return m.uuid }

// Status 返回设备连接状态的运行时快照。
func (m *Managed) Status() DeviceStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return DeviceStatus{
		SN:       m.cfg.SN,
		Name:     m.cfg.Name,
		Online:   m.online,
		LastSeen: m.lastSeen,
		LastErr:  m.lastErr,
		ConnAt:   m.connAt,
	}
}

// State 返回最近一次 *ac.Status（首次快照前或离线后可能为 nil）。
func (m *Managed) State() *ac.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// Subscribe 注册一个状态变更订阅者。返回的通道接收 StateChange 事件：Online=false
// 且 Status=nil 标记设备离线；Online=true 且非 nil Status 标记在线转换或状态更新。
// 返回的取消函数会反注册并关闭通道。缓冲为 4，慢订阅者不会阻塞生命周期循环（缓冲
// 满时丢弃事件，与 Session 自身 pub/sub 语义一致）。
func (m *Managed) Subscribe() (<-chan StateChange, func()) {
	ch := make(chan StateChange, 4)
	m.mu.Lock()
	id := m.nextSub
	m.nextSub++
	m.subs[id] = ch
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		if c, ok := m.subs[id]; ok {
			delete(m.subs, id)
			close(c)
		}
		m.mu.Unlock()
	}
}

func (m *Managed) broadcast(sc StateChange) {
	m.mu.Lock()
	subs := make([]chan StateChange, 0, len(m.subs))
	for _, c := range m.subs {
		subs = append(subs, c)
	}
	m.mu.Unlock()
	for _, c := range subs {
		select {
		case c <- sc:
		default:
		}
	}
}

// Start 启动生命周期 goroutine。立即返回。该 goroutine 运行直到 ctx 被取消或 Close
// 被调用；Close 阻塞直到其退出。
func (m *Managed) Start(ctx context.Context) {
	lctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.cancel = cancel
	m.mu.Unlock()
	go m.run(lctx)
}

// Close 停止生命周期 goroutine 并断开设备。可多次调用。
func (m *Managed) Close() error {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil
	}
	m.closing = true
	cancel := m.cancel
	dev := m.dev
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	<-m.done
	if dev != nil {
		_ = dev.Close()
	}
	return nil
}

// run 是主生命周期循环：连接 → （监听 + 轮询）→ 掉线后退避重连。ctx 被取消或 Close
// 设置 m.closing 时退出。
func (m *Managed) run(ctx context.Context) {
	defer close(m.done)
	backoff := m.def.ReconnectMin
	if backoff <= 0 {
		backoff = 2 * time.Second
	}
	for {
		if ctx.Err() != nil {
			return
		}
		err := m.connectOnce(ctx)
		if err != nil {
			m.markOffline(err)
			if ctx.Err() != nil {
				return
			}
			// 封顶退避并睡眠后再次尝试。
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > m.def.ReconnectMax {
				backoff = m.def.ReconnectMax
			}
			continue
		}
		// 已连接：重置退避，运行监听器直到设备掉线或 ctx 被取消。
		backoff = m.def.ReconnectMin
		m.runWatchers(ctx)
	}
}

// connectOnce 打开 + 握手设备，标记在线，并强制做一次全量状态快照 + 广播，让订阅者
// 看到重连后的真实状态。
func (m *Managed) connectOnce(ctx context.Context) error {
	dev, err := m.open(ctx, m.uuid, m.advHex, m.opt)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	if err := dev.Connect(ctx); err != nil {
		_ = dev.Close()
		return fmt.Errorf("handshake: %w", err)
	}
	m.mu.Lock()
	m.dev = dev
	m.online = true
	m.connAt = time.Now()
	m.lastSeen = time.Now()
	m.lastErr = ""
	m.mu.Unlock()

	// （重）连后强制全量快照 + 广播。
	if st, err := dev.Snapshot(ctx); err == nil {
		m.publishState(st, true)
	} else {
		// 非致命：轮询器 / 监听器会追上。
		m.publishState(nil, true)
	}
	return nil
}

// runWatchers 阻塞直到设备离线或 ctx 被取消。它并发运行设备侧 Watch() 扇出与轮询器；
// 任一发出"离线"信号即跳出，由 run 循环重连。
func (m *Managed) runWatchers(ctx context.Context) {
	offCtx, cancelOff := context.WithCancel(ctx)
	defer cancelOff()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		m.watchModules(offCtx)
	}()

	if m.cfg.PollInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.pollLoop(offCtx)
		}()
	}

	// 检测 ctx 取消（守护进程关停）——监听器在 offCtx 被取消时会自行返回。此处不主动
	// 探测"离线"；Session 自身的 MaxReconnect 在单次操作内处理短时掉线，轮询失败
	// （操作超时）经轮询器触发 markOffline。
	<-ctx.Done()
	cancelOff()
	wg.Wait()
}

// watchModules 订阅 IDevice 的每一个 Watch 通道，并以 StateChange 事件重发。任一模块
// 信号触发时也经 Snapshot 做存活校验；生成 *ac.Status 的重活由 Session pub/sub 完成，
// 所以这里重新取缓存的 state 以携带完整快照。
func (m *Managed) watchModules(ctx context.Context) {
	dev := m.device()
	if dev == nil {
		return
	}
	// 订阅各模块 Watch 通道并合流。以 power 作为存活信号，任一变更时拉取完整 Snapshot。
	powCh := dev.Power().Watch()
	modeCh := dev.Mode().Watch()
	tempCh := dev.Temperature().Watch()
	fanCh := dev.Fan().Watch()
	swingCh := dev.Swing().Watch()
	ecoCh := dev.Eco().Watch()
	strongCh := dev.Strong().Watch()
	sensorCh := dev.Sensor().Watch()

	// 合流：任一通道事件触发，拉取最新缓存快照并广播。每通道一个 goroutine，避免在
	// 共享 select 上丢事件（Go 的 select 在多个就绪时随机选择）。
	coalesce := make(chan struct{}, 16)
	trigger := func() {
		select {
		case coalesce <- struct{}{}:
		default:
		}
	}
	go func() {
		for range powCh {
			trigger()
		}
	}()
	go func() {
		for range modeCh {
			trigger()
		}
	}()
	go func() {
		for range tempCh {
			trigger()
		}
	}()
	go func() {
		for range fanCh {
			trigger()
		}
	}()
	go func() {
		for range swingCh {
			trigger()
		}
	}()
	go func() {
		for range ecoCh {
			trigger()
		}
	}()
	go func() {
		for range strongCh {
			trigger()
		}
	}()
	go func() {
		for range sensorCh {
			trigger()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-coalesce:
			// 取当前状态。连接后首事件优先 Snapshot（全量查询）；后续事件可直接用
			// 缓存状态（推送已更新它）。用短超时，避免链路抖动卡住合流器。
			qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			st, err := dev.Snapshot(qctx)
			cancel()
			if err != nil {
				// Snapshot 失败——Session 可能已丢链路。标记离线让 run 循环重连。
				m.markOffline(err)
				return
			}
			m.publishState(st, true)
		}
	}
}

// pollLoop 周期性调用 Snapshot 调和漂移（例如没有产生设备推送的红外遥控改动）。
// Snapshot 失败时标记设备离线，让 run 循环重连。
func (m *Managed) pollLoop(ctx context.Context) {
	t := time.NewTicker(m.cfg.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			dev := m.device()
			if dev == nil {
				return
			}
			pctx, cancel := context.WithTimeout(ctx, m.opt.OpTimeout)
			st, err := dev.Snapshot(pctx)
			cancel()
			if err != nil {
				m.markOffline(err)
				return
			}
			m.publishState(st, true)
		}
	}
}

// device 在锁下返回当前 IDevice（可能为 nil）。
func (m *Managed) device() ac.IDevice {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dev
}

// publishState 更新缓存状态、标记设备已见，并向所有订阅者广播 StateChange。
func (m *Managed) publishState(st *ac.Status, online bool) {
	m.mu.Lock()
	m.state = st
	m.lastSeen = time.Now()
	m.online = online
	if online {
		m.lastErr = ""
	}
	m.mu.Unlock()
	m.broadcast(StateChange{
		SN:     m.cfg.SN,
		Name:   m.cfg.Name,
		Online: online,
		Status: st,
	})
}

// markOffline 记录错误并广播一个离线 StateChange。
func (m *Managed) markOffline(err error) {
	m.mu.Lock()
	m.online = false
	m.lastErr = err.Error()
	m.dev = nil // 下次 connectOnce 会重置
	m.mu.Unlock()
	m.broadcast(StateChange{
		SN:     m.cfg.SN,
		Name:   m.cfg.Name,
		Online: false,
		Status: nil,
	})
}

// SetPower / SetMode 等是给 MQTT 命令处理器的便捷方法。它们委托给底层 IDevice；返回
// 的 *ac.Status 也会作为状态变更发布，让订阅者（MQTT）立即反映命令后状态，无需等
// 待设备推送。

// SetPower 开/关空调。返回写后状态。
func (m *Managed) SetPower(ctx context.Context, on bool) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	_, err := dev.Power().Set(ctx, on)
	if err != nil {
		return nil, err
	}
	return m.snapshotAndPublish(ctx)
}

// SetMode 设置 HVAC 模式（"auto/cool/dry/heat/fan/smart_dry"）。
func (m *Managed) SetMode(ctx context.Context, mode string) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	_, err := dev.Mode().Set(ctx, mode)
	if err != nil {
		return nil, err
	}
	return m.snapshotAndPublish(ctx)
}

// SetTemperature 设置目标温度（16-30，0.5 步进）。
func (m *Managed) SetTemperature(ctx context.Context, temp float64) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	_, err := dev.Temperature().Set(ctx, temp)
	if err != nil {
		return nil, err
	}
	return m.snapshotAndPublish(ctx)
}

// SetFan 设置风速模式（"low/mid/high/full/auto"）。
func (m *Managed) SetFan(ctx context.Context, fan string) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	_, err := dev.Fan().Set(ctx, fan)
	if err != nil {
		return nil, err
	}
	return m.snapshotAndPublish(ctx)
}

// SetSwing 设置上下 / 左右扫风标志。
func (m *Managed) SetSwing(ctx context.Context, ud, lr bool) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	_, err := dev.Swing().Set(ctx, ud, lr)
	if err != nil {
		return nil, err
	}
	return m.snapshotAndPublish(ctx)
}

// SetEco 切换 ECO 节能。
func (m *Managed) SetEco(ctx context.Context, on bool) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	_, err := dev.Eco().Set(ctx, on)
	if err != nil {
		return nil, err
	}
	return m.snapshotAndPublish(ctx)
}

// SetStrong 切换强劲模式。
func (m *Managed) SetStrong(ctx context.Context, on bool) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	_, err := dev.Strong().Set(ctx, on)
	if err != nil {
		return nil, err
	}
	return m.snapshotAndPublish(ctx)
}

// SetBeep 切换按键蜂鸣（本地偏好；影响后续控制帧）。不查询设备，故不发布状态变更。
func (m *Managed) SetBeep(on bool) {
	dev := m.device()
	if dev == nil {
		return
	}
	dev.SetBeep(on)
}

// snapshotAndPublish 取命令后快照并发布。
func (m *Managed) snapshotAndPublish(ctx context.Context) (*ac.Status, error) {
	dev := m.device()
	if dev == nil {
		return nil, errors.New("device offline")
	}
	// Set() 已返回单字段写后值，但 MQTT 需要完整 *ac.Status。优先用 Session 缓存
	// （读-改-写刚更新了它），否则查询。
	st, err := dev.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	m.publishState(st, true)
	return st, nil
}