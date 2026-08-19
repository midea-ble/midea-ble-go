package svc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryRoundtrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "known_devices.json")
	r := NewRegistry(path)

	// 空注册表。
	list, err := r.List()
	if err != nil {
		t.Fatalf("List 空: %v", err)
	}
	if list != nil {
		t.Fatalf("空注册表应返回 nil，得到 %v", list)
	}

	// 插入两条。
	if err := r.Upsert(KnownDevice{SN: "sn1", UUID: "uuid1", AdvertisData: "aabb", Handshake: true}); err != nil {
		t.Fatalf("Upsert 1: %v", err)
	}
	if err := r.Upsert(KnownDevice{SN: "sn2", UUID: "uuid2", AdvertisData: "ccdd", Handshake: true}); err != nil {
		t.Fatalf("Upsert 2: %v", err)
	}

	list, err = r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("应有 2 条记录，得到 %d", len(list))
	}

	// Find by SN。
	rec, err := r.Find("sn1")
	if err != nil || rec == nil || rec.UUID != "uuid1" {
		t.Fatalf("Find sn1: %v %v", rec, err)
	}
	// Find by UUID（大小写不敏感）。
	rec, err = r.Find("UUID2")
	if err != nil || rec == nil || rec.SN != "sn2" {
		t.Fatalf("Find UUID2: %v %v", rec, err)
	}
	// Find 未命中。
	rec, err = r.Find("nope")
	if err != nil || rec != nil {
		t.Fatalf("Find 未命中应返回 nil，得到 %v %v", rec, err)
	}

	// Upsert 同 UUID 更新。
	if err := r.Upsert(KnownDevice{SN: "sn1", UUID: "uuid1", AdvertisData: "eeff"}); err != nil {
		t.Fatalf("Upsert 更新: %v", err)
	}
	rec, _ = r.Find("sn1")
	if rec.AdvertisData != "eeff" {
		t.Fatalf("更新失败 adv=%s", rec.AdvertisData)
	}

	// Remove。
	removed, err := r.Remove("sn1")
	if err != nil || !removed {
		t.Fatalf("Remove: %v %v", removed, err)
	}
	list, _ = r.List()
	if len(list) != 1 {
		t.Fatalf("Remove 后应剩 1 条，得到 %d", len(list))
	}
	// Remove 未命中。
	removed, err = r.Remove("nope")
	if err != nil || removed {
		t.Fatalf("Remove 未命中应 false，得到 %v %v", removed, err)
	}
}

func TestRegistryMissingFile(t *testing.T) {
	r := NewRegistry(filepath.Join(t.TempDir(), "nope.json"))
	list, err := r.List()
	if err != nil {
		t.Fatalf("缺失文件应返回 nil 无错误，得到 %v", err)
	}
	if list != nil {
		t.Fatalf("缺失文件应返回 nil 列表")
	}
}

func TestRegistryCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "known_devices.json")
	_ = os.WriteFile(path, []byte("{not json"), 0o644)
	r := NewRegistry(path)
	if _, err := r.List(); err == nil {
		t.Fatalf("损坏文件应返回解析错误")
	}
	// 但 Upsert 仍应成功（从空开始）。
	if err := r.Upsert(KnownDevice{SN: "x", UUID: "u", AdvertisData: "ab"}); err != nil {
		t.Fatalf("Upsert 在损坏文件上应成功: %v", err)
	}
}

func TestHexEncodeDecode(t *testing.T) {
	in := []byte{0xac, 0x31, 0x32}
	s := hexEncode(in)
	if s != "ac3132" {
		t.Fatalf("hexEncode: 得到 %s", s)
	}
	out, err := hexDecode(s)
	if err != nil || len(out) != 3 || out[0] != 0xac {
		t.Fatalf("hexDecode: %v %v", out, err)
	}
	// 空串。
	if b, err := hexDecode(""); err != nil || b != nil {
		t.Fatalf("hexDecode 空串: %v %v", b, err)
	}
}

func TestDefaultRegistryPath(t *testing.T) {
	p := DefaultRegistryPath()
	if p == "" {
		t.Fatal("DefaultRegistryPath 不应为空")
	}
	// 应以 known_devices.json 结尾。
	if filepath.Base(p) != "known_devices.json" {
		t.Fatalf("DefaultRegistryPath 应以 known_devices.json 结尾，得到 %s", p)
	}
}