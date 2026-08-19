package svc

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
	"github.com/sorinyang/midea-ble-go/internal/ac/sessiontest"
)

// simOpener 用 sessiontest 模拟器作为底层 DeviceOpener。它忽略 uuid/advHex/opt，
// 总是返回一个连接到新模拟器的 IDevice。
func simOpener(_ context.Context, _, _ string, _ ac.Options) (ac.IDevice, error) {
	sess, err := ac.NewSession(sessiontest.Dial(), sessiontest.Adv, sessiontest.OpenID, sessiontest.Opts())
	if err != nil {
		return nil, err
	}
	return ac.NewDevice(sess), nil
}

// simFailOpener 前 failFirst 次调用返回错误，之后成功。用于测试重连退避。
func simFailOpener(failFirst int) (DeviceOpener, *int32) {
	var calls int32
	return func(ctx context.Context, _, _ string, _ ac.Options) (ac.IDevice, error) {
		n := atomic.AddInt32(&calls, 1)
		if int(n) <= failFirst {
			return nil, fmt.Errorf("simulated open failure #%d", n)
		}
		return simOpener(ctx, "", "", ac.Options{})
	}, &calls
}

func TestManagerStartEmpty(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	def := fastDefaults()
	mgr := NewManager(def, simOpener, reg)
	ctx := context.Background()
	if err := mgr.Start(ctx, nil); err != nil {
		t.Fatalf("Start 空: %v", err)
	}
	<-mgr.Ready()
	if got := len(mgr.All()); got != 0 {
		t.Fatalf("空 manager 应无设备，得到 %d", got)
	}
	_ = mgr.Stop()
}

func TestManagerAddRemove(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	_ = reg.Upsert(KnownDevice{SN: "sn1", UUID: "u1", AdvertisData: "aabb", Handshake: true})
	def := fastDefaults()
	mgr := NewManager(def, simOpener, reg)
	ctx := context.Background()
	_ = mgr.Start(ctx, nil)
	<-mgr.Ready()

	if err := mgr.AddDevice(ctx, DeviceConfig{SN: "sn1", Name: "n1"}); err != nil {
		t.Fatalf("AddDevice: %v", err)
	}
	if got := len(mgr.All()); got != 1 {
		t.Fatalf("应 1 台，得到 %d", got)
	}
	if err := mgr.AddDevice(ctx, DeviceConfig{SN: "sn1"}); err == nil {
		t.Fatal("重复添加应失败")
	}
	if err := mgr.RemoveDevice("sn1"); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	if got := len(mgr.All()); got != 0 {
		t.Fatalf("移除后应 0 台，得到 %d", got)
	}
	_ = mgr.Stop()
}

func TestManagedLifecycleOnlineOffline(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	_ = reg.Upsert(KnownDevice{SN: "sn1", UUID: "u1", AdvertisData: "aabb", Handshake: true})
	def := fastDefaults()
	def.ReconnectMin = 20 * time.Millisecond
	def.ReconnectMax = 100 * time.Millisecond
	mgr := NewManager(def, simOpener, reg)
	ctx := context.Background()

	cfg := DeviceConfig{SN: "sn1", Name: "n1"}
	if err := mgr.Start(ctx, []DeviceConfig{cfg}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-mgr.Ready()

	// 先订阅，再等上线，避免错过首条 publishState 事件。
	md := mgr.Get("sn1")
	ch, cancel := md.Subscribe()
	defer cancel()

	if err := waitOnline(mgr, "sn1", 3*time.Second); err != nil {
		t.Fatalf("设备未上线: %v", err)
	}
	if !md.Status().Online {
		t.Fatal("状态应在线")
	}

	select {
	case sc := <-ch:
		if sc.SN != "sn1" || !sc.Online || sc.Status == nil {
			t.Fatalf("首事件应为在线 + 非 nil Status: %+v", sc)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到首状态事件")
	}
	_ = mgr.Stop()
}

func TestManagedReconnect(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	_ = reg.Upsert(KnownDevice{SN: "sn1", UUID: "u1", AdvertisData: "aabb", Handshake: true})
	def := fastDefaults()
	def.ReconnectMin = 10 * time.Millisecond
	def.ReconnectMax = 50 * time.Millisecond

	opener, calls := simFailOpener(2)
	mgr := NewManager(def, opener, reg)
	ctx := context.Background()
	if err := mgr.Start(ctx, []DeviceConfig{{SN: "sn1", Name: "n1"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	<-mgr.Ready()
	if err := waitOnline(mgr, "sn1", 3*time.Second); err != nil {
		t.Fatalf("重连后设备未上线: %v (calls=%d)", err, atomic.LoadInt32(calls))
	}
	_ = mgr.Stop()
}

func TestManagerReloadUnchanged(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	_ = reg.Upsert(KnownDevice{SN: "sn1", UUID: "u1", AdvertisData: "aabb", Handshake: true})
	def := fastDefaults()
	mgr := NewManager(def, simOpener, reg)
	ctx := context.Background()
	cfg := DeviceConfig{SN: "sn1", Name: "n1"}
	_ = mgr.Start(ctx, []DeviceConfig{cfg})
	<-mgr.Ready()
	if err := waitOnline(mgr, "sn1", 3*time.Second); err != nil {
		t.Fatalf("设备未上线: %v", err)
	}

	before := mgr.Get("sn1")
	if err := mgr.Reload(ctx, []DeviceConfig{cfg}); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	after := mgr.Get("sn1")
	if before != after {
		t.Errorf("未变设备 Reload 应保持同一 Managed 实例: before=%p after=%p", before, after)
	}
	_ = mgr.Stop()
}

func TestManagerReloadAddRemove(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	_ = reg.Upsert(KnownDevice{SN: "sn1", UUID: "u1", AdvertisData: "aabb", Handshake: true})
	_ = reg.Upsert(KnownDevice{SN: "sn2", UUID: "u2", AdvertisData: "ccdd", Handshake: true})
	def := fastDefaults()
	mgr := NewManager(def, simOpener, reg)
	ctx := context.Background()
	_ = mgr.Start(ctx, []DeviceConfig{{SN: "sn1", Name: "n1"}})
	<-mgr.Ready()

	if err := mgr.Reload(ctx, []DeviceConfig{
		{SN: "sn1", Name: "n1"},
		{SN: "sn2", Name: "n2"},
	}); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := len(mgr.All()); got != 2 {
		t.Fatalf("Reload 后应 2 台，得到 %d", got)
	}
	if err := mgr.Reload(ctx, []DeviceConfig{{SN: "sn2", Name: "n2"}}); err != nil {
		t.Fatalf("Reload 移除: %v", err)
	}
	if got := len(mgr.All()); got != 1 {
		t.Fatalf("Reload 移除后应 1 台，得到 %d", got)
	}
	if mgr.Get("sn2") == nil {
		t.Fatal("sn2 应存在")
	}
	_ = mgr.Stop()
}

func TestManagerResolveNotFound(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	mgr := NewManager(fastDefaults(), simOpener, reg)
	if _, _, err := mgr.Resolve("unknown"); err == nil {
		t.Fatal("Resolve 未配对设备应返回错误")
	}
}

func TestManagerHealth(t *testing.T) {
	reg := NewRegistry(tempFilePath(t))
	_ = reg.Upsert(KnownDevice{SN: "sn1", UUID: "u1", AdvertisData: "aabb", Handshake: true})
	mgr := NewManager(fastDefaults(), simOpener, reg)
	ctx := context.Background()
	_ = mgr.Start(ctx, []DeviceConfig{{SN: "sn1", Name: "n1"}})
	<-mgr.Ready()
	_ = waitOnline(mgr, "sn1", 3*time.Second)

	h := mgr.Health()
	if len(h) != 1 || h[0].SN != "sn1" {
		t.Fatalf("Health 应包含 sn1: %+v", h)
	}
	if !h[0].Online {
		t.Errorf("sn1 应在线")
	}
	_ = mgr.Stop()
}

func TestDefaultsApplyDefaults(t *testing.T) {
	d := DefaultDefaults()
	d.Keepalive = 99 * time.Second
	cfg := DeviceConfig{SN: "x"}
	out := d.ApplyDefaults(cfg)
	if out.Keepalive != 99*time.Second {
		t.Errorf("ApplyDefaults 不应覆盖显式默认，得到 %v", out.Keepalive)
	}
	// 用零值 DeviceConfig 应得到 DefaultDefaults 的值。
	d2 := DefaultDefaults()
	out2 := d2.ApplyDefaults(DeviceConfig{SN: "x"})
	if out2.Keepalive != d2.Keepalive {
		t.Errorf("ApplyDefaults 应填充零值，得到 %v", out2.Keepalive)
	}
}

// ---- 辅助 ----

func fastDefaults() Defaults {
	d := DefaultDefaults()
	d.Keepalive = 0
	d.PollInterval = 100 * time.Millisecond
	d.OpTimeout = 3 * time.Second
	d.ReconnectMin = 50 * time.Millisecond
	d.ReconnectMax = 500 * time.Millisecond
	return d
}

func waitOnline(mgr *Manager, sn string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if md := mgr.Get(sn); md != nil && md.Status().Online {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s online", sn)
}

func tempFilePath(t *testing.T) string {
	return t.TempDir() + "/known_devices.json"
}