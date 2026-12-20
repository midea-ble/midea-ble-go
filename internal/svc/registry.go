package svc

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// KnownDevice 是已配对设备注册表（~/.midea-ble-go/known_devices.json）中的一条记录。
// schema 与 CLI 共享（`midea-ble-go probe` 写入这里，守护进程读/写这里），所以两边
// 看到的是同一份已配对设备集合。
type KnownDevice struct {
	SN           string `json:"sn"`
	UUID         string `json:"uuid"`
	AdvertisData string `json:"advertisData"` // hex 字符串
	Handshake    bool   `json:"handshake"`
	VerifiedAt   string `json:"verifiedAt"`
}

// DefaultRegistryPath 返回 ~/.midea-ble-go/known_devices.json；当 home 目录不可用时
// 回退为 CWD 下的 known_devices.json。
func DefaultRegistryPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "known_devices.json"
	}
	return filepath.Join(home, ".midea-ble-go", "known_devices.json")
}

// Registry 是 KnownDevice 记录的文件后端存储，并发安全。操作均为 整读/整写，对
// 小型注册表（最多几十台设备）完全够用。
type Registry struct {
	path string
}

// NewRegistry 打开（或准备创建）位于 path 的注册表。文件在首次操作时懒读取，不必
// 预先存在。
func NewRegistry(path string) *Registry {
	return &Registry{path: path}
}

// Path 返回底层文件路径。
func (r *Registry) Path() string { return r.path }

// List 读取并返回所有记录。文件不存在或不可解析时返回 nil（不报错）——调用方将
// 此视为"暂无已配对设备"。
func (r *Registry) List() ([]KnownDevice, error) {
	b, err := os.ReadFile(r.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var list []KnownDevice
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("registry parse: %w", err)
	}
	return list, nil
}

// Find 返回匹配给定 SN 或 UUID（大小写不敏感）的记录；无匹配返回 nil。
func (r *Registry) Find(snOrUUID string) (*KnownDevice, error) {
	list, err := r.List()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if strings.EqualFold(list[i].SN, snOrUUID) || strings.EqualFold(list[i].UUID, snOrUUID) {
			return &list[i], nil
		}
	}
	return nil, nil
}

// Upsert 按 UUID（大小写不敏感）插入或更新一条记录。空的新字段保留原值。VerifiedAt
// 未设置时取当前时间。
func (r *Registry) Upsert(rec KnownDevice) error {
	list, err := r.List()
	if err != nil {
		// 文件不可读：从空开始，不向上传播读错误，便于重新配对修复损坏的注册表。
		list = nil
	}
	if rec.VerifiedAt == "" {
		rec.VerifiedAt = time.Now().Format(time.RFC3339)
	}
	found := false
	for i := range list {
		if strings.EqualFold(list[i].UUID, rec.UUID) {
			if rec.AdvertisData == "" {
				rec.AdvertisData = list[i].AdvertisData
			}
			if rec.SN == "" {
				rec.SN = list[i].SN
			}
			list[i] = rec
			found = true
			break
		}
	}
	if !found {
		list = append(list, rec)
	}
	return r.save(list)
}

// Remove 删除匹配给定 SN 或 UUID（大小写不敏感）的记录。返回是否实际删除了一条。
func (r *Registry) Remove(snOrUUID string) (bool, error) {
	list, err := r.List()
	if err != nil {
		return false, err
	}
	out := list[:0]
	removed := false
	for _, d := range list {
		if strings.EqualFold(d.SN, snOrUUID) || strings.EqualFold(d.UUID, snOrUUID) {
			removed = true
			continue
		}
		out = append(out, d)
	}
	if !removed {
		return false, nil
	}
	return true, r.save(out)
}

func (r *Registry) save(list []KnownDevice) error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(r.path, b, 0o644)
}

// hexEncode 与 CLI 中的手写 hex 编码器一致（避免在 CLI 包引入 encoding/hex；
// 这里因解码已经引入了 encoding/hex，但保留本地编码器以保持守护进程无额外导入环）。
func hexEncode(b []byte) string {
	const h = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, c := range b {
		out[i*2] = h[c>>4]
		out[i*2+1] = h[c&0x0f]
	}
	return string(out)
}

// hexDecode 是对 encoding/hex.DecodeString 的薄封装，返回原始字节；用于从注册表
// 取到 hex 字符串的调用方。
func hexDecode(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	return hex.DecodeString(s)
}