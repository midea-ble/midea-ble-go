package svc

import (
	"context"
	"fmt"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
)

// Pairer 在守护进程内执行 扫描 + 握手 配对流程。它复用 internal/ac 的 Scan / Open +
// Connect，并把成功握手的设备写入注册表（与 CLI 共享）。Pairer 与 Manager 解耦：
// 配对成功后由调用方决定是否 AddDevice 进 Manager。
type Pairer struct {
	registry *Registry
	scan     func(ctx context.Context, timeout time.Duration) ([]ac.Device, error)
	open     DeviceOpener
	def      Defaults
}

// NewPairer 构造一个 Pairer。scan / open 在测试中可替换为桩；生产环境分别用
// ac.Scan 与 ProductionOpener。def 提供配对时使用的时序参数。
func NewPairer(registry *Registry, scan func(ctx context.Context, timeout time.Duration) ([]ac.Device, error), open DeviceOpener, def Defaults) *Pairer {
	return &Pairer{registry: registry, scan: scan, open: open, def: def}
}

// PairResult 是一次配对尝试的结果。
type PairResult struct {
	Device ac.Device
	OK     bool
	Err    string
}

// pairOptions 由 def 构造 ac.Options，给 opener 使用。
func (p *Pairer) pairOptions() ac.Options {
	d := p.def
	return ac.Options{
		C1Interval:   1500 * time.Millisecond,
		StepInterval: 1200 * time.Millisecond,
		BizInterval:  100 * time.Millisecond,
		BizReplyWait: 5 * time.Second,
		Keepalive:    d.Keepalive,
		OpTimeout:    d.OpTimeout,
		MaxReconnect: d.MaxReconnect,
	}
}

// Pair 扫描 scanTimeout，对每台可重建 advertisData 的设备尝试握手；成功即写入注册表。
// 返回每台设备的配对结果。不向 Manager 添加设备——调用方按需 AddDevice。
//
// snFilter 非空时只尝试 SN 匹配该前缀的设备（便于在多空调环境中只配对目标）。传空串
// 表示尝试所有。
func (p *Pairer) Pair(ctx context.Context, scanTimeout time.Duration, snFilter string) ([]PairResult, error) {
	devs, err := p.scan(ctx, scanTimeout)
	if err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	opt := p.pairOptions()
	out := make([]PairResult, 0, len(devs))
	for _, d := range devs {
		if snFilter != "" && !startsWith(d.SN, snFilter) {
			continue
		}
		if d.AdvertisData == nil {
			out = append(out, PairResult{Device: d, OK: false, Err: "广播格式无法重建 advertisData"})
			continue
		}
		ok, herr := p.tryHandshake(ctx, d.UUID, d.AdvertisData, opt)
		pr := PairResult{Device: d, OK: ok}
		if herr != nil {
			pr.Err = herr.Error()
		}
		if ok {
			// 写入注册表，与 CLI 共享。
			_ = p.registry.Upsert(KnownDevice{
				SN:           d.SN,
				UUID:         d.UUID,
				AdvertisData: hexEncode(d.AdvertisData),
				Handshake:    true,
			})
		}
		out = append(out, pr)
	}
	return out, nil
}

// tryHandshake 打开 + 握手一台设备，握手后立即断开。仅验证链路，不下发控制。
func (p *Pairer) tryHandshake(ctx context.Context, uuid string, adv []byte, opt ac.Options) (bool, error) {
	dev, err := p.open(ctx, uuid, hexEncode(adv), opt)
	if err != nil {
		return false, err
	}
	defer dev.Close()
	if err := dev.Connect(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// PairOne 扫描并配对第一台成功握手的设备；便于 `midea-ble-mqtt pair` 子命令与
// HTTP /pair 端点的"按一下就配对"交互。返回配对结果（Device 可能为零值表示未找到）。
func (p *Pairer) PairOne(ctx context.Context, scanTimeout time.Duration, snFilter string) (*PairResult, error) {
	results, err := p.Pair(ctx, scanTimeout, snFilter)
	if err != nil {
		return nil, err
	}
	for i := range results {
		if results[i].OK {
			return &results[i], nil
		}
	}
	return nil, nil
}

// Unpair 从注册表移除一台设备。不触动 Manager——调用方按需 RemoveDevice。
func (p *Pairer) Unpair(snOrUUID string) (bool, error) {
	return p.registry.Remove(snOrUUID)
}

func startsWith(s, prefix string) bool {
	if len(prefix) == 0 {
		return true
	}
	if len(s) < len(prefix) {
		return false
	}
	return s[:len(prefix)] == prefix
}