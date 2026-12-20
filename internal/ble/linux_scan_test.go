//go:build linux && !baremetal

package ble

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"tinygo.org/x/bluetooth"
)

// mockBluezAdapter 是 bluezAdapter 接口的测试桩，记录调用顺序 + 可注入信号。
type mockBluezAdapter struct {
	mu          sync.Mutex
	calls       []string
	powered     bool
	startErr    error
	stopErr     error
	filterErr   error
	managedObjs map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	sigCh       chan *dbus.Signal
}

func newMockBluezAdapter() *mockBluezAdapter {
	return &mockBluezAdapter{
		powered: true,
		sigCh:   make(chan *dbus.Signal, 64),
	}
}

func (m *mockBluezAdapter) Powered() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.powered, nil
}

func (m *mockBluezAdapter) StartDiscovery() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "StartDiscovery")
	return m.startErr
}

func (m *mockBluezAdapter) SetDiscoveryFilter(filter map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "SetDiscoveryFilter")
	return m.filterErr
}

func (m *mockBluezAdapter) StopDiscovery() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "StopDiscovery")
	return m.stopErr
}

func (m *mockBluezAdapter) GetManagedObjects() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, "GetManagedObjects")
	if m.managedObjs != nil {
		return m.managedObjs, nil
	}
	return map[dbus.ObjectPath]map[string]map[string]dbus.Variant{}, nil
}

func (m *mockBluezAdapter) SubscribeSignals(cb func(*dbus.Signal)) (func(), error) {
	m.mu.Lock()
	m.calls = append(m.calls, "SubscribeSignals")
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for sig := range m.sigCh {
			cb(sig)
		}
	}()
	return func() {
		close(m.sigCh)
		<-done
	}, nil
}

func (m *mockBluezAdapter) callOrder() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.calls))
	copy(out, m.calls)
	return out
}

func (m *mockBluezAdapter) emit(sig *dbus.Signal) {
	m.sigCh <- sig
}

// makeDeviceProps 构造 BlueZ Device1 属性 map。
func makeDeviceProps(addr string, rssi int16, mfData []byte) map[string]dbus.Variant {
	props := map[string]dbus.Variant{
		"Address":     dbus.MakeVariant(addr),
		"AddressType": dbus.MakeVariant("public"),
		"RSSI":        dbus.MakeVariant(rssi),
	}
	if mfData != nil {
		mdata := map[uint16]dbus.Variant{
			mideaManufacturer: dbus.MakeVariant(mfData),
		}
		props["ManufacturerData"] = dbus.MakeVariant(mdata)
	}
	return props
}

// makeMideaPayload 构造美的 0x06A8 厂商 payload（25 字节，含 MAC）。
func makeMideaPayload(sn8 string, mac []byte) []byte {
	p := make([]byte, 25)
	p[0] = 0x01
	copy(p[1:9], []byte(sn8))
	// p[9:19] 为其他字段，填固定值
	p[9] = 0x01
	p[10] = 0x03
	p[11] = 0x00
	p[12] = 0x32
	copy(p[19:25], mac)
	return p
}

func TestScanOrderStartBeforeFilter(t *testing.T) {
	mock := newMockBluezAdapter()
	ctx := context.Background()
	_, err := linuxScanWith(ctx, 100*time.Millisecond, mock)
	if err != nil {
		t.Fatalf("linuxScanWith: %v", err)
	}
	calls := mock.callOrder()
	// 找到 StartDiscovery 和 SetDiscoveryFilter 的位置。
	startIdx, filterIdx := -1, -1
	for i, c := range calls {
		if c == "StartDiscovery" {
			startIdx = i
		}
		if c == "SetDiscoveryFilter" {
			filterIdx = i
		}
	}
	if startIdx < 0 {
		t.Fatalf("StartDiscovery 未被调用: %v", calls)
	}
	if filterIdx < 0 {
		t.Fatalf("SetDiscoveryFilter 未被调用: %v", calls)
	}
	if startIdx > filterIdx {
		t.Errorf("StartDiscovery 应在 SetDiscoveryFilter 之前调用: calls=%v", calls)
	}
}

func TestScanPoweredOff(t *testing.T) {
	mock := newMockBluezAdapter()
	mock.powered = false
	_, err := linuxScanWith(context.Background(), 100*time.Millisecond, mock)
	if err == nil {
		t.Fatal("应返回 not powered 错误")
	}
	if err.Error() != "bluetooth: adaptor is not powered" {
		t.Errorf("错误信息不匹配: %v", err)
	}
}

func TestScanStopOnTimeout(t *testing.T) {
	mock := newMockBluezAdapter()
	_, err := linuxScanWith(context.Background(), 50*time.Millisecond, mock)
	if err != nil {
		t.Fatalf("linuxScanWith: %v", err)
	}
	calls := mock.callOrder()
	found := false
	for _, c := range calls {
		if c == "StopDiscovery" {
			found = true
		}
	}
	if !found {
		t.Errorf("StopDiscovery 未被调用: %v", calls)
	}
}

func TestScanStopOnCtxCancel(t *testing.T) {
	mock := newMockBluezAdapter()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	_, err := linuxScanWith(ctx, 10*time.Second, mock)
	if err != nil {
		t.Fatalf("linuxScanWith: %v", err)
	}
	calls := mock.callOrder()
	found := false
	for _, c := range calls {
		if c == "StopDiscovery" {
			found = true
		}
	}
	if !found {
		t.Errorf("StopDiscovery 未被调用: %v", calls)
	}
}

func TestScanAggregatesResults(t *testing.T) {
	mock := newMockBluezAdapter()
	payload1 := makeMideaPayload("12345678", []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF})
	payload2 := makeMideaPayload("12345678", []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF})
	// 第二个更长（追加一个字节）
	payload2 = append(payload2, 0x00)

	// 先发短包，再发长包
	mock.emit(&dbus.Signal{
		Name: omIface + ".InterfacesAdded",
		Body: []any{
			dbus.ObjectPath("/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF"),
			map[string]map[string]dbus.Variant{
				deviceIface: makeDeviceProps("AA:BB:CC:DD:EE:FF", -50, payload1),
			},
		},
	})
	mock.emit(&dbus.Signal{
		Name: propsIface + ".PropertiesChanged",
		Body: []any{
			deviceIface,
			map[string]dbus.Variant{
				"ManufacturerData": dbus.MakeVariant(map[uint16]dbus.Variant{
					mideaManufacturer: dbus.MakeVariant(payload2),
				}),
			},
			[]string{},
		},
		Path: dbus.ObjectPath("/org/bluez/hci0/dev_AA_BB_CC_DD_EE_FF"),
	})

	_, err := linuxScanWith(context.Background(), 50*time.Millisecond, mock)
	if err != nil {
		t.Fatalf("linuxScanWith: %v", err)
	}
}

func TestScanFiltersNonMidea(t *testing.T) {
	mock := newMockBluezAdapter()
	// 非 0x06A8 厂商数据
	props := map[string]dbus.Variant{
		"Address":     dbus.MakeVariant("11:22:33:44:55:66"),
		"AddressType": dbus.MakeVariant("public"),
		"RSSI":        dbus.MakeVariant(int16(-40)),
		"ManufacturerData": dbus.MakeVariant(map[uint16]dbus.Variant{
			0x1234: dbus.MakeVariant([]byte{0x99}),
		}),
	}
	mock.managedObjs = map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		dbus.ObjectPath("/org/bluez/hci0/dev_11_22_33_44_55_66"): {
			deviceIface: props,
		},
	}
	devs, err := linuxScanWith(context.Background(), 50*time.Millisecond, mock)
	if err != nil {
		t.Fatalf("linuxScanWith: %v", err)
	}
	if len(devs) != 0 {
		t.Errorf("非美的设备应被过滤，得到 %d 台", len(devs))
	}
}

func TestScanMultipleDevices(t *testing.T) {
	mock := newMockBluezAdapter()
	payload1 := makeMideaPayload("11111111", []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0x01})
	payload2 := makeMideaPayload("22222222", []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0x02})
	mock.managedObjs = map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		dbus.ObjectPath("/org/bluez/hci0/dev_AA_BB_CC_DD_EE_01"): {
			deviceIface: makeDeviceProps("AA:BB:CC:DD:EE:01", -50, payload1),
		},
		dbus.ObjectPath("/org/bluez/hci0/dev_AA_BB_CC_DD_EE_02"): {
			deviceIface: makeDeviceProps("AA:BB:CC:DD:EE:02", -60, payload2),
		},
	}
	devs, err := linuxScanWith(context.Background(), 50*time.Millisecond, mock)
	if err != nil {
		t.Fatalf("linuxScanWith: %v", err)
	}
	if len(devs) != 2 {
		t.Errorf("应 2 台设备，得到 %d", len(devs))
	}
	// 验证 advertisData 重建成功。
	for _, d := range devs {
		if d.AdvertisData == nil {
			t.Errorf("设备 %s 的 AdvertisData 不应为 nil", d.UUID)
		}
		if d.SN == "" {
			t.Errorf("设备 %s 的 SN 不应为空", d.UUID)
		}
	}
}

func TestManufacturerData06A8(t *testing.T) {
	// 有 0x06A8 数据
	props := makeDeviceProps("AA:BB:CC:DD:EE:FF", -50, []byte{0x01, 0x02})
	if mf := manufacturerData06A8(props); mf == nil {
		t.Error("应返回 manufacturer data")
	}
	// 无 ManufacturerData 字段
	props2 := map[string]dbus.Variant{
		"Address": dbus.MakeVariant("AA:BB:CC:DD:EE:FF"),
	}
	if mf := manufacturerData06A8(props2); mf != nil {
		t.Error("无 ManufacturerData 应返回 nil")
	}
	// 有 ManufacturerData 但不含 0x06A8
	props3 := map[string]dbus.Variant{
		"ManufacturerData": dbus.MakeVariant(map[uint16]dbus.Variant{
			0x1234: dbus.MakeVariant([]byte{0x99}),
		}),
	}
	if mf := manufacturerData06A8(props3); mf != nil {
		t.Error("非 0x06A8 应返回 nil")
	}
}

func TestBuildAdvertisData(t *testing.T) {
	// 完整 payload
	payload := makeMideaPayload("12345678", []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF})
	adv := buildAdvertisData(payload)
	if adv == nil {
		t.Fatal("advertisData 不应为 nil")
	}
	if len(adv) != 15 {
		t.Fatalf("advertisData 应 15 字节，得到 %d", len(adv))
	}
	if adv[0] != 0xAC {
		t.Errorf("首字节应为 0xAC，得到 %#x", adv[0])
	}
	// SN8
	if string(adv[1:9]) != "12345678" {
		t.Errorf("SN8 应为 12345678，得到 %q", string(adv[1:9]))
	}
	// MAC 逆序
	if adv[9] != 0xFF || adv[14] != 0xAA {
		t.Errorf("MAC 应逆序，得到 %x", adv[9:15])
	}
	// 不完整 payload
	if buildAdvertisData([]byte{0x01, 0x02, 0x03}) != nil {
		t.Error("不完整 payload 应返回 nil")
	}
	// 错误首字节
	if buildAdvertisData(make([]byte, 25)) != nil {
		t.Error("首字节非 0x01 应返回 nil")
	}
}

func TestScanAggregator(t *testing.T) {
	agg := newScanAggregator()
	// 非 0x06A8 应被忽略
	agg.handleResult(bluetooth.ScanResult{
		Address: bluetooth.Address{},
		AdvertisementPayload: &linuxAdvPayload{
			manufacturerData: []bluetooth.ManufacturerDataElement{{
				CompanyID: 0x1234,
				Data:      []byte{0x99},
			}},
		},
	})
	if len(agg.devices()) != 0 {
		t.Error("非美的设备不应被聚合")
	}
}