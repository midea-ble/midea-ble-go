//go:build linux && !baremetal

package ble

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"tinygo.org/x/bluetooth"
)

// 在 Linux/BlueZ 上，tinygo 的 Adapter.Scan 先调 SetDiscoveryFilter 再调 StartDiscovery，
// 但 BlueZ 5.87 对该顺序返回 org.bluez.Error.InProgress（"Operation already in progress"）。
// 这里直接经 D-Bus 调用 BlueZ，把顺序反过来：先 StartDiscovery 再 SetDiscoveryFilter。
// 见 https://github.com/tinygo-org/bluetooth/issues/466
//
// 仅替换 Scan 路径；Enable / Dial / Connect 仍走 tinygo（不受此 bug 影响）。

const (
	bluezService      = "org.bluez"
	adapterPath       = dbus.ObjectPath("/org/bluez/hci0")
	adapterIface      = "org.bluez.Adapter1"
	deviceIface       = "org.bluez.Device1"
	omIface           = "org.freedesktop.DBus.ObjectManager"
	propsIface        = "org.freedesktop.DBus.Properties"
	mideaManufacturer = 0x06A8
)

// bluezAdapter 是 linuxScan 依赖的 BlueZ Adapter1 D-Bus 接口子集。抽取它便于测试
// 时注入 mock，断言调用顺序。
type bluezAdapter interface {
	// Powered 读取适配器供电状态。
	Powered() (bool, error)
	// StartDiscovery 开始扫描。
	StartDiscovery() error
	// SetDiscoveryFilter 设置发现过滤器（Transport=le）。
	SetDiscoveryFilter(filter map[string]any) error
	// StopDiscovery 停止扫描。
	StopDiscovery() error
	// GetManagedObjects 返回 BlueZ 已知设备树。
	GetManagedObjects() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, error)
	// SubscribeSignals 订阅 InterfacesAdded + PropertiesChanged 信号，返回取消函数。
	SubscribeSignals(cb func(*dbus.Signal)) (cancel func(), err error)
}

// realBluezAdapter 封装真实的 D-Bus 连接 + 适配器对象。
type realBluezAdapter struct {
	bus     *dbus.Conn
	adapter dbus.BusObject
	root    dbus.BusObject
}

func newRealBluezAdapter(bus *dbus.Conn) *realBluezAdapter {
	return &realBluezAdapter{
		bus:     bus,
		adapter: bus.Object(bluezService, adapterPath),
		root:    bus.Object(bluezService, dbus.ObjectPath("/")),
	}
}

func (a *realBluezAdapter) Powered() (bool, error) {
	v, err := a.adapter.GetProperty(adapterIface + ".Powered")
	if err != nil {
		return false, err
	}
	return v.Value().(bool), nil
}

func (a *realBluezAdapter) StartDiscovery() error {
	return a.adapter.Call(adapterIface+".StartDiscovery", 0).Err
}

func (a *realBluezAdapter) SetDiscoveryFilter(filter map[string]any) error {
	return a.adapter.Call(adapterIface+".SetDiscoveryFilter", 0, filter).Err
}

func (a *realBluezAdapter) StopDiscovery() error {
	return a.adapter.Call(adapterIface+".StopDiscovery", 0).Err
}

func (a *realBluezAdapter) GetManagedObjects() (map[dbus.ObjectPath]map[string]map[string]dbus.Variant, error) {
	var objs map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := a.root.Call(omIface+".GetManagedObjects", 0).Store(&objs); err != nil {
		return nil, err
	}
	return objs, nil
}

func (a *realBluezAdapter) SubscribeSignals(cb func(*dbus.Signal)) (func(), error) {
	if err := a.bus.AddMatchSignal(
		dbus.WithMatchInterface(omIface),
	); err != nil {
		return nil, fmt.Errorf("add match InterfacesAdded: %w", err)
	}
	if err := a.bus.AddMatchSignal(
		dbus.WithMatchInterface(propsIface),
	); err != nil {
		return nil, fmt.Errorf("add match PropertiesChanged: %w", err)
	}
	sigCh := make(chan *dbus.Signal, 1024)
	a.bus.Signal(sigCh)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case sig, ok := <-sigCh:
				if !ok {
					return
				}
				cb(sig)
			}
		}
	}()
	cancel := func() {
		_ = a.bus.RemoveMatchSignal(dbus.WithMatchInterface(omIface))
		_ = a.bus.RemoveMatchSignal(dbus.WithMatchInterface(propsIface))
		a.bus.RemoveSignal(sigCh)
		close(sigCh)
		<-done
	}
	return cancel, nil
}

// scanPlatform 在 Linux 上经 D-Bus 直接调用 BlueZ，扫描美的空调。
// 调用顺序为 StartDiscovery → SetDiscoveryFilter（与 tinygo 相反），规避 BlueZ 5.87 的
// org.bluez.Error.InProgress bug。
func scanPlatform(ctx context.Context, timeout time.Duration) ([]Device, error) {
	// 使用独立的 D-Bus 连接，避免与 tinygo 的 enableAdapter() 共享同一个 SystemBus
	// 单例导致信号处理冲突。
	bus, err := dbus.SystemBusPrivate()
	if err != nil {
		return nil, fmt.Errorf("dbus system bus: %w", err)
	}
	if err = bus.Auth(nil); err != nil {
		return nil, fmt.Errorf("dbus auth: %w", err)
	}
	if err = bus.Hello(); err != nil {
		return nil, fmt.Errorf("dbus hello: %w", err)
	}
	defer bus.Close()
	return linuxScanWith(ctx, timeout, newRealBluezAdapter(bus))
}

// linuxScanWith 是 linuxScan 的可测试核心：注入 bluezAdapter 接口即可。
func linuxScanWith(ctx context.Context, timeout time.Duration, ad bluezAdapter) ([]Device, error) {
	powered, err := ad.Powered()
	if err != nil {
		return nil, fmt.Errorf("read adapter powered: %w", err)
	}
	if !powered {
		return nil, errors.New("bluetooth: adaptor is not powered")
	}

	agg := newScanAggregator()

	// 设备属性缓存：path → 属性 map。用于在 PropertiesChanged 时增量更新。
	devMu := &sync.Mutex{}
	devices := map[dbus.ObjectPath]map[string]dbus.Variant{}

	// 把 BlueZ Device1 属性转成 tinygo ScanResult，交给 aggregator 处理。
	handleDevice := func(path dbus.ObjectPath, props map[string]dbus.Variant) {
		if mf := manufacturerData06A8(props); mf != nil {
			agg.handleResult(makeScanResultFromProps(path, props, mf))
		}
	}

	// 1. 先订阅信号（在 StartDiscovery 之前，避免丢事件）。
	cancelSub, err := ad.SubscribeSignals(func(sig *dbus.Signal) {
		switch sig.Name {
		case omIface + ".InterfacesAdded":
			if len(sig.Body) < 2 {
				return
			}
			path, ok := sig.Body[0].(dbus.ObjectPath)
			if !ok {
				return
			}
			ifaces, ok := sig.Body[1].(map[string]map[string]dbus.Variant)
			if !ok {
				return
			}
			if devProps, ok := ifaces[deviceIface]; ok {
				devMu.Lock()
				devices[path] = devProps
				devMu.Unlock()
				handleDevice(path, devProps)
			}
		case propsIface + ".PropertiesChanged":
			if len(sig.Body) < 3 {
				return
			}
			iface, ok := sig.Body[0].(string)
			if !ok || iface != deviceIface {
				return
			}
			changes, ok := sig.Body[1].(map[string]dbus.Variant)
			if !ok {
				return
			}
			devMu.Lock()
			props, exists := devices[sig.Path]
			if !exists {
				props = map[string]dbus.Variant{}
				devices[sig.Path] = props
			}
			for k, v := range changes {
				props[k] = v
			}
			devMu.Unlock()
			handleDevice(sig.Path, props)
		}
	})
	if err != nil {
		return nil, err
	}
	defer cancelSub()

	// 2. 预取已连接的设备（BlueZ 在 StartDiscovery 前可能已知部分设备）。
	objs, err := ad.GetManagedObjects()
	if err != nil {
		return nil, fmt.Errorf("get managed objects: %w", err)
	}
	for path, ifaces := range objs {
		if !strings.HasPrefix(string(path), string(adapterPath)+"/") {
			continue
		}
		if devProps, ok := ifaces[deviceIface]; ok {
			devMu.Lock()
			devices[path] = devProps
			devMu.Unlock()
			handleDevice(path, devProps)
		}
	}

	// 3. StartDiscovery FIRST（核心修复：规避 BlueZ 5.87 的 InProgress bug）。
	if err := ad.StartDiscovery(); err != nil {
		return nil, fmt.Errorf("start discovery: %w", err)
	}

	// 4. SetDiscoveryFilter AFTER（保留 LE-only 过滤）。
	// 失败不致命——默认不做 transport 过滤也能工作，只是会看到 BR/EDR 设备，
	// 而 handleResult 会按 0x06A8 manufacturer data 过滤掉非美的设备。
	_ = ad.SetDiscoveryFilter(map[string]any{"Transport": "le"})

	// 5. 等待超时或 ctx 取消。
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}

	// 6. 停止扫描并返回结果。
	if err := ad.StopDiscovery(); err != nil {
		// StopDiscovery 失败不致命（可能已被其他调用方停止）。
		_ = err
	}
	return agg.devices(), nil
}

// manufacturerData06A8 从 BlueZ Device1 属性 map 中提取 CompanyID=0x06A8 的厂商数据。
func manufacturerData06A8(props map[string]dbus.Variant) []byte {
	v, ok := props["ManufacturerData"]
	if !ok {
		return nil
	}
	mdata, ok := v.Value().(map[uint16]dbus.Variant)
	if !ok {
		return nil
	}
	if entry, ok := mdata[mideaManufacturer]; ok {
		if data, ok := entry.Value().([]byte); ok {
			return data
		}
	}
	return nil
}

// makeScanResultFromProps 把 BlueZ Device1 属性转成 tinygo ScanResult，供 aggregator 复用。
func makeScanResultFromProps(path dbus.ObjectPath, props map[string]dbus.Variant, mfData []byte) bluetooth.ScanResult {
	addrStr, _ := props["Address"].Value().(string)
	addr, _ := bluetooth.ParseMAC(addrStr)
	a := bluetooth.Address{MACAddress: bluetooth.MACAddress{MAC: addr}}
	if at, ok := props["AddressType"].Value().(string); ok {
		a.SetRandom(at == "random")
	}

	var rssi int16
	if v, ok := props["RSSI"]; ok {
		rssi, _ = v.Value().(int16)
	}

	return bluetooth.ScanResult{
		RSSI:    rssi,
		Address: a,
		AdvertisementPayload: &linuxAdvPayload{
			manufacturerData: []bluetooth.ManufacturerDataElement{{
				CompanyID: mideaManufacturer,
				Data:      mfData,
			}},
		},
	}
}

// linuxAdvPayload 实现 bluetooth.AdvertisementPayload，仅携带 ManufacturerData。
// 我们只需要 ManufacturerData() 来驱动 mfData06A8 过滤，其余方法返回零值。
type linuxAdvPayload struct {
	manufacturerData []bluetooth.ManufacturerDataElement
}

func (p *linuxAdvPayload) LocalName() string                       { return "" }
func (p *linuxAdvPayload) HasServiceUUID(uuid bluetooth.UUID) bool  { return false }
func (p *linuxAdvPayload) ServiceUUIDs() []bluetooth.UUID           { return nil }
func (p *linuxAdvPayload) Bytes() []byte                           { return nil }
func (p *linuxAdvPayload) ManufacturerData() []bluetooth.ManufacturerDataElement {
	return p.manufacturerData
}
func (p *linuxAdvPayload) ServiceData() []bluetooth.ServiceDataElement { return nil }