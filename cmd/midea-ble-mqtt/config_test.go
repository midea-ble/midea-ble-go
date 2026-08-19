package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadConfigFull(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yml := `mqtt:
  broker: tcp://10.0.0.5:1883
  client_id: test
  user: foo
  pass: bar
  discovery_prefix: ha
defaults:
  keepalive: 45s
  op_timeout: 20s
  poll_interval: 90s
  reconnect_min: 3s
  reconnect_max: 10m
devices:
  - sn: "11111111AC0001"
    name: "客厅"
    poll_interval: 30s
  - sn: "22222222AC0002"
    name: "卧室"
health:
  bind: "127.0.0.1:9100"
`
	if err := os.WriteFile(path, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if c.MQTT.Broker != "tcp://10.0.0.5:1883" {
		t.Errorf("broker: %s", c.MQTT.Broker)
	}
	if c.MQTT.User != "foo" || c.MQTT.Pass != "bar" {
		t.Errorf("user/pass: %s/%s", c.MQTT.User, c.MQTT.Pass)
	}
	if c.Defaults.Keepalive != 45*time.Second {
		t.Errorf("keepalive: %v", c.Defaults.Keepalive)
	}
	if c.Defaults.PollInterval != 90*time.Second {
		t.Errorf("poll_interval: %v", c.Defaults.PollInterval)
	}
	if c.Defaults.ReconnectMax != 10*time.Minute {
		t.Errorf("reconnect_max: %v", c.Defaults.ReconnectMax)
	}
	if len(c.Devices) != 2 {
		t.Fatalf("应 2 台设备，得到 %d", len(c.Devices))
	}
	if c.Devices[0].SN != "11111111AC0001" || c.Devices[0].Name != "客厅" {
		t.Errorf("device[0]: %+v", c.Devices[0])
	}
	if c.Devices[1].Name != "卧室" {
		t.Errorf("device[1]: %+v", c.Devices[1])
	}
	if c.Health.Bind != "127.0.0.1:9100" {
		t.Errorf("health.bind: %s", c.Health.Bind)
	}
}

func TestLoadConfigMinimal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yml := `mqtt:
  broker: tcp://localhost:1883
`
	if err := os.WriteFile(path, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if c.MQTT.Broker != "tcp://localhost:1883" {
		t.Errorf("broker: %s", c.MQTT.Broker)
	}
	if len(c.Devices) != 0 {
		t.Errorf("无设备应 0，得到 %d", len(c.Devices))
	}
}

func TestLoadConfigMissing(t *testing.T) {
	if _, err := loadConfig("/no/such/path.yaml"); err == nil {
		t.Fatal("缺失文件应返回错误")
	}
}

func TestLoadConfigCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	_ = os.WriteFile(path, []byte("{not yaml"), 0o644)
	if _, err := loadConfig(path); err == nil {
		t.Fatal("损坏 YAML 应返回错误")
	}
}

func TestRedactedHidesPass(t *testing.T) {
	c := &Config{
		MQTT: mqttCfgYaml{Broker: "b", ClientID: "c", Pass: "secret"},
	}
	s := c.redacted()
	if contains(s, "secret") {
		t.Errorf("redacted 不应包含明文密码: %s", s)
	}
	if !contains(s, "b") {
		t.Errorf("redacted 应包含 broker: %s", s)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}