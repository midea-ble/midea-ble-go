//go:build linux && !baremetal

package ble

import (
	"context"
	"os"
	"testing"
	"time"
)

// 集成测试：需真实蓝牙适配器 + 美的空调在范围内。默认跳过；设置
// MIDEA_BLE_INTEGRATION=1 启用。
//
// 用法：
//   MIDEA_BLE_INTEGRATION=1 go test ./internal/ble/ -run TestIntegration -v -timeout 60s

func integrationEnabled() bool { return os.Getenv("MIDEA_BLE_INTEGRATION") != "" }

// TestIntegrationScanReal 调用真实 ble.Scan，断言不报错（"Operation already in progress"
// 修复前的回归测试）。
func TestIntegrationScanReal(t *testing.T) {
	if !integrationEnabled() {
		t.Skip("集成测试跳过；设置 MIDEA_BLE_INTEGRATION=1 启用")
	}
	ctx := context.Background()
	devs, err := Scan(ctx, 10*time.Second)
	if err != nil {
		t.Fatalf("Scan 失败: %v", err)
	}
	t.Logf("扫描到 %d 台设备", len(devs))
	for _, d := range devs {
		t.Logf("  SN=%s UUID=%s RSSI=%d advLen=%d", d.SN, d.UUID, d.RSSI, len(d.AdvertisData))
	}
}

// TestIntegrationScanRepeatable 连续扫描两次，验证第二次不报 "Operation already in
// progress"（BlueZ 5.87 bug 的核心回归测试）。
func TestIntegrationScanRepeatable(t *testing.T) {
	if !integrationEnabled() {
		t.Skip("集成测试跳过；设置 MIDEA_BLE_INTEGRATION=1 启用")
	}
	ctx := context.Background()
	// 第一次扫描
	_, err := Scan(ctx, 5*time.Second)
	if err != nil {
		t.Fatalf("第一次 Scan 失败: %v", err)
	}
	t.Log("✓ 第一次扫描成功")
	// 第二次扫描——修复前会失败 "Operation already in progress"
	_, err = Scan(ctx, 5*time.Second)
	if err != nil {
		t.Fatalf("第二次 Scan 失败（回归！）: %v", err)
	}
	t.Log("✓ 第二次扫描成功（无 Operation already in progress 回归）")
}