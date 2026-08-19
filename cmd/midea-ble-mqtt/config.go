package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/svc"
	"gopkg.in/yaml.v3"
)

// Config 是守护进程的配置文件 schema（/etc/midea-ble-mqtt.yaml 或 --config 指定）。
type Config struct {
	MQTT     mqttCfgYaml   `yaml:"mqtt"`
	Defaults defaultsYaml  `yaml:"defaults"`
	Devices  []deviceYaml  `yaml:"devices"`
	Registry registryYaml  `yaml:"registry"`
	Health   healthYaml    `yaml:"health"`
}

type mqttCfgYaml struct {
	Broker           string `yaml:"broker"`
	ClientID         string `yaml:"client_id"`
	User             string `yaml:"user"`
	Pass             string `yaml:"pass"`
	DiscoveryPrefix  string `yaml:"discovery_prefix"`
	AvailabilityTopic string `yaml:"availability_topic"`
}

type defaultsYaml struct {
	Keepalive    time.Duration `yaml:"keepalive"`
	OpTimeout    time.Duration `yaml:"op_timeout"`
	MaxReconnect int           `yaml:"max_reconnect"`
	PollInterval time.Duration `yaml:"poll_interval"`
	ReconnectMin time.Duration `yaml:"reconnect_min"`
	ReconnectMax time.Duration `yaml:"reconnect_max"`
}

type deviceYaml struct {
	SN           string        `yaml:"sn"`
	Name         string        `yaml:"name"`
	Keepalive    time.Duration `yaml:"keepalive"`
	OpTimeout    time.Duration `yaml:"op_timeout"`
	MaxReconnect int           `yaml:"max_reconnect"`
	PollInterval time.Duration `yaml:"poll_interval"`
}

type registryYaml struct {
	Path string `yaml:"path"`
}

type healthYaml struct {
	Bind string `yaml:"bind"`
	Path string `yaml:"path"`
}

// loadConfig 读取并解析 YAML。缺失字段由 main 用默认值补齐。
func loadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &c, nil
}

// redacted 返回一个不包含敏感字段（Pass）的副本，用于日志。
func (c *Config) redacted() string {
	var b strings.Builder
	b.WriteString("Config{MQTT:{Broker:")
	b.WriteString(c.MQTT.Broker)
	b.WriteString(",ClientID:")
	b.WriteString(c.MQTT.ClientID)
	b.WriteString(",Pass:<redacted>},Devices:")
	fmt.Fprintf(&b, "%d", len(c.Devices))
	b.WriteString("}")
	return b.String()
}

// buildDeviceConfigs 把 Config.Devices（YAML）转成 svc.DeviceConfig，并从注册表补全
// 缺失的 Name。如果 devices 段为空，则用注册表里所有已配对的设备自动填充（方便"配对
// 即用"的工作流）。
func buildDeviceConfigs(cfg *Config, registry *svc.Registry) []svc.DeviceConfig {
	def := svc.DefaultDefaults()
	if cfg.Defaults.Keepalive > 0 {
		def.Keepalive = cfg.Defaults.Keepalive
	}
	if cfg.Defaults.OpTimeout > 0 {
		def.OpTimeout = cfg.Defaults.OpTimeout
	}
	if cfg.Defaults.MaxReconnect > 0 {
		def.MaxReconnect = cfg.Defaults.MaxReconnect
	}
	if cfg.Defaults.PollInterval > 0 {
		def.PollInterval = cfg.Defaults.PollInterval
	}

	out := make([]svc.DeviceConfig, 0, len(cfg.Devices))
	for _, d := range cfg.Devices {
		out = append(out, svc.DeviceConfig{
			SN:           d.SN,
			Name:         d.Name,
			Keepalive:    d.Keepalive,
			OpTimeout:    d.OpTimeout,
			MaxReconnect: d.MaxReconnect,
			PollInterval: d.PollInterval,
		})
	}
	if len(out) == 0 {
		// 自动用注册表里所有已配对设备填充。
		known, _ := registry.List()
		for _, k := range known {
			out = append(out, svc.DeviceConfig{
				SN:   k.SN,
				Name: "Midea AC " + k.SN,
			})
		}
	}
	return out
}