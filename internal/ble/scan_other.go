//go:build !linux || baremetal

package ble

import (
	"context"
	"time"

	"tinygo.org/x/bluetooth"
)

// scanPlatform 在非 Linux 平台（macOS/CoreBluetooth 等）直接委托给 tinygo 的
// adapter.Scan。这些平台不受 BlueZ 5.87 的 SetDiscoveryFilter → StartDiscovery
// 顺序 bug 影响。
func scanPlatform(ctx context.Context, timeout time.Duration) ([]Device, error) {
	agg := newScanAggregator()

	go func() {
		select {
		case <-time.After(timeout):
		case <-ctx.Done():
		}
		_ = adapter.StopScan()
	}()

	err := adapter.Scan(func(_ *bluetooth.Adapter, r bluetooth.ScanResult) {
		agg.handleResult(r)
	})
	if err != nil {
		return nil, err
	}
	return agg.devices(), nil
}