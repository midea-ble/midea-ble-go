// 集成测试：针对真实美的/华凌空调（蓝牙直连），需在本机有蓝牙适配器且设备在范围内时
// 手动运行。默认跳过；设置环境变量 MIDEA_BLE_INTEGRATION=1 启用。
//
// 用法：
//   MIDEA_BLE_INTEGRATION=1 go test ./internal/svc/ -run TestIntegration -v -timeout 120s
//
// 可选环境变量：
//   MIDEA_BLE_SN         指定已配对设备的 SN（已在 ~/.midea-ble-go/known_devices.json 中）
//   MIDEA_BLE_UUID       或直接指定 BLE UUID
//   MIDEA_BLE_ADV        advertisData 的 hex（覆盖注册表缓存）
//
// 若未指定 SN/UUID，测试会扫描并配对第一台可见的美的空调，然后断开。该模式用于"首次
// 配对"场景验证。
package svc

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
)

func integrationEnabled() bool { return os.Getenv("MIDEA_BLE_INTEGRATION") != "" }

// TestIntegrationPairScanPair 触发 扫描 + 握手配对流程（生产 opener + 真实蓝牙）。
// 不指定 SN 时自动配对第一台。成功后断开。
func TestIntegrationPairScanPair(t *testing.T) {
	if !integrationEnabled() {
		t.Skip("集成测试跳过；设置 MIDEA_BLE_INTEGRATION=1 启用")
	}
	reg := NewRegistry(DefaultRegistryPath())
	pairer := NewPairer(reg, ac.Scan, ProductionOpener, DefaultDefaults())
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	result, err := pairer.PairOne(ctx, 15*time.Second, "")
	if err != nil {
		t.Fatalf("PairOne: %v", err)
	}
	if result == nil {
		t.Fatal("未找到可配对的空调")
	}
	t.Logf("✓ 配对成功 SN=%s UUID=%s RSSI=%d", result.Device.SN, result.Device.UUID, result.Device.RSSI)
}

// TestIntegrationOpenControl 打开一台已配对设备，握手，做一次查询 + 一次控制（开机
// 制冷 26℃），验证状态变化。需要 MIDEA_BLE_SN 或 MIDEA_BLE_UUID。
func TestIntegrationOpenControl(t *testing.T) {
	if !integrationEnabled() {
		t.Skip("集成测试跳过；设置 MIDEA_BLE_INTEGRATION=1 启用")
	}
	sn := os.Getenv("MIDEA_BLE_SN")
	uuid := os.Getenv("MIDEA_BLE_UUID")
	adv := os.Getenv("MIDEA_BLE_ADV")
	if sn == "" && uuid == "" {
		t.Skip("需设置 MIDEA_BLE_SN 或 MIDEA_BLE_UUID")
	}
	if sn != "" {
		// 从注册表解析 uuid/adv。
		reg := NewRegistry(DefaultRegistryPath())
		rec, err := reg.Find(sn)
		if err != nil || rec == nil {
			t.Fatalf("注册表未找到 SN=%s: %v", sn, err)
		}
		uuid = rec.UUID
		if adv == "" {
			adv = rec.AdvertisData
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dev, _, err := ac.Open(ctx, uuid, adv, nil, ac.DefaultOptions())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer dev.Close()
	if err := dev.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Log("✓ 握手成功")

	// 查询。
	st, err := dev.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	t.Logf("✓ 查询: 电源=%d 模式=%s 温度=%.1f 室内=%.1f 室外=%.1f",
		st.RunStatus, st.ModeName, st.TempSet, st.TempIn, st.TempOut)

	// 控制：开机 + 制冷 + 26℃。
	if _, err := dev.Power().Set(ctx, true); err != nil {
		t.Fatalf("Power.Set: %v", err)
	}
	if _, err := dev.Mode().Set(ctx, "cool"); err != nil {
		t.Fatalf("Mode.Set: %v", err)
	}
	if _, err := dev.Temperature().Set(ctx, 26); err != nil {
		t.Fatalf("Temperature.Set: %v", err)
	}
	t.Log("✓ 控制: 开机 制冷 26℃")

	// 再次查询验证。
	st2, err := dev.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot after control: %v", err)
	}
	if st2.RunStatus != 1 {
		t.Errorf("控制后电源应=1，得到 %d", st2.RunStatus)
	}
	if st2.ModeName != "cool" {
		t.Errorf("控制后模式应=cool，得到 %s", st2.ModeName)
	}
	if st2.TempSet != 26 {
		t.Errorf("控制后温度应=26，得到 %.1f", st2.TempSet)
	}
	t.Logf("✓ 控制后: 电源=%d 模式=%s 温度=%.1f", st2.RunStatus, st2.ModeName, st2.TempSet)
}

// TestIntegrationManagerLifecycle 用真实 ProductionOpener 跑 Manager 完整生命周期：
// 启动 → 等待在线 → 查询状态 → 关闭。验证 Manager + Managed 在真实蓝牙环境下的正确性。
func TestIntegrationManagerLifecycle(t *testing.T) {
	if !integrationEnabled() {
		t.Skip("集成测试跳过；设置 MIDEA_BLE_INTEGRATION=1 启用")
	}
	sn := os.Getenv("MIDEA_BLE_SN")
	if sn == "" {
		t.Skip("需设置 MIDEA_BLE_SN（必须已配对）")
	}
	reg := NewRegistry(DefaultRegistryPath())
	rec, err := reg.Find(sn)
	if err != nil || rec == nil {
		t.Fatalf("注册表未找到 SN=%s: %v", sn, err)
	}
	def := DefaultDefaults()
	mgr := NewManager(def, ProductionOpener, reg)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := mgr.Start(ctx, []DeviceConfig{{SN: sn, Name: "integration-test"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer mgr.Stop()
	<-mgr.Ready()
	if err := waitOnline(mgr, sn, 60*time.Second); err != nil {
		t.Fatalf("设备未上线: %v", err)
	}
	t.Log("✓ Manager 启动并在线")
	md := mgr.Get(sn)
	st := md.State()
	if st == nil {
		t.Fatal("State 不应为 nil")
	}
	t.Logf("✓ 状态: 电源=%d 模式=%s 温度=%.1f 室内=%.1f 室外=%.1f",
		st.RunStatus, st.ModeName, st.TempSet, st.TempIn, st.TempOut)
}