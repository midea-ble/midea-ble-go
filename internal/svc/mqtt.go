package svc

import (
	"fmt"
	"strings"
	"sync"

	pahomqtt "github.com/eclipse/paho.mqtt.golang"
)

// MQTTClient 是 paho mqtt.Client 的薄封装，实现 Publisher 接口 + 命令订阅分发。
// 它把 paho 的细节（token / options）藏在包内，让上层只看到字符串 topic/payload。
type MQTTClient struct {
	client pahomqtt.Client
	cfg    MQTTConfig

	mu       sync.Mutex
	handlers map[string]func(topic, payload string) // topic → handler
}

// MQTTConfig 是守护进程配置中 mqtt 块的字段。
type MQTTConfig struct {
	Broker           string `yaml:"broker"`            // 如 "tcp://192.168.1.10:1883"
	ClientID         string `yaml:"client_id"`        // 默认 "midea-ble-mqtt"
	User             string `yaml:"user"`
	Pass             string `yaml:"pass"`
	DiscoveryPrefix  string `yaml:"discovery_prefix"`  // 默认 "homeassistant"
	AvailabilityTopic string `yaml:"availability_topic"` // 默认 "midea-ble-mqtt/status"
}

// DefaultMQTTConfig 返回内置默认值。
func DefaultMQTTConfig() MQTTConfig {
	return MQTTConfig{
		ClientID:          "midea-ble-mqtt",
		DiscoveryPrefix:   "homeassistant",
		AvailabilityTopic: "midea-ble-mqtt/status",
	}
}

// NewMQTTClient 构造（尚未连接）一个 MQTTClient。
func NewMQTTClient(cfg MQTTConfig) *MQTTClient {
	return &MQTTClient{cfg: cfg, handlers: map[string]func(topic, payload string){}}
}

// Connect 连接到 broker 并注册内部分发。LWT 设为 availability topic 的 "offline"。
func (c *MQTTClient) Connect() error {
	opts := pahomqtt.NewClientOptions().AddBroker(c.cfg.Broker).SetClientID(c.cfg.ClientID)
	if c.cfg.User != "" {
		opts.SetUsername(c.cfg.User)
	}
	if c.cfg.Pass != "" {
		opts.SetPassword(c.cfg.Pass)
	}
	opts.SetAutoReconnect(true)
	if c.cfg.AvailabilityTopic != "" {
		opts.SetWill(c.cfg.AvailabilityTopic, "offline", 1, true)
	}
	// 默认消息回调：分发到注册的 handler。
	opts.SetDefaultPublishHandler(func(_ pahomqtt.Client, msg pahomqtt.Message) {
		topic := msg.Topic()
		payload := string(msg.Payload())
		c.mu.Lock()
		h := c.handlers[topic]
		c.mu.Unlock()
		if h != nil {
			h(topic, payload)
		}
	})

	cl := pahomqtt.NewClient(opts)
	if token := cl.Connect(); token.Wait() && token.Error() != nil {
		return fmt.Errorf("mqtt connect: %w", token.Error())
	}
	c.client = cl
	// 连上后立即宣布在线。
	if c.cfg.AvailabilityTopic != "" {
		_ = c.Publish(c.cfg.AvailabilityTopic, "online", true)
	}
	return nil
}

// Publish 实现 Publisher。
func (c *MQTTClient) Publish(topic, payload string, retained bool) error {
	if c.client == nil {
		return fmt.Errorf("mqtt not connected")
	}
	qos := byte(0)
	token := c.client.Publish(topic, qos, retained, payload)
	token.Wait()
	return token.Error()
}

// Subscribe 实现 Publisher。
func (c *MQTTClient) Subscribe(topic string, qos byte, cb func(topic, payload string)) error {
	if c.client == nil {
		return fmt.Errorf("mqtt not connected")
	}
	c.mu.Lock()
	c.handlers[topic] = cb
	c.mu.Unlock()
	token := c.client.Subscribe(topic, qos, func(_ pahomqtt.Client, msg pahomqtt.Message) {})
	token.Wait()
	return token.Error()
}

// Close 断开 broker。断开前发布 offline（paho 的 LWT 也会发，但主动发一次更及时）。
func (c *MQTTClient) Close() {
	if c.client == nil {
		return
	}
	if c.cfg.AvailabilityTopic != "" {
		_ = c.Publish(c.cfg.AvailabilityTopic, "offline", true)
	}
	c.client.Disconnect(200)
}

// AvailabilityTopic 返回配置的可用性主题。
func (c *MQTTClient) AvailabilityTopic() string { return c.cfg.AvailabilityTopic }

// ---- 命令主题订阅 ----
//
// HA climate/switch 实体的 cmd topic 约定（与 discovery.go 的 topic 构造一致）：
//   <disc>/climate/<obj>/cmd          主命令（HA 发送 mode 字符串，或 "off"）
//   <disc>/climate/<obj>/temp         温度（HA 发送数字字符串）
//   <disc>/climate/<obj>/fan          风速（HA 发送 fan_mode 字符串）
//   <disc>/climate/<obj>/swing        扫风（HA 发送 swing_mode 字符串）
//   <disc>/switch/<obj>_eco/cmd       ECO 开关（ON/OFF）
//   <disc>/switch/<obj>_strong/cmd    强劲开/关
//   <disc>/switch/<obj>_beep/cmd      蜂鸣开/关

// CommandRouter 把 HA 命令 topic 路由到对应回调。它根据已注册设备的实体 topic 集合
// 自动订阅并解析。
type CommandRouter struct {
	pub      Publisher
	topics   map[string][]EntityTopic // sn → 实体集合
	prefix   string
}

// NewCommandRouter 构造路由器。prefix 为 discovery prefix（默认 "homeassistant"）。
func NewCommandRouter(pub Publisher, prefix string) *CommandRouter {
	if prefix == "" {
		prefix = "homeassistant"
	}
	return &CommandRouter{
		pub:    pub,
		topics: map[string][]EntityTopic{},
		prefix: prefix,
	}
}

// CommandHandler 是解析后的命令回调。由调用方（守护进程的 main）注册，把命令分发到
// 对应 Managed 设备。
type CommandHandler func(cmd Command)

// RegisterDevice 为一台设备订阅所有命令 topic。callback 收到解析后的 Command。
func (r *CommandRouter) RegisterDevice(sn, name string, topics []EntityTopic, handler CommandHandler) error {
	r.topics[sn] = topics
	for _, t := range topics {
		// 主命令 topic（sensor 无则跳过）。
		if t.CommandTopic != "" {
			et, sn := t, sn
			if err := r.pub.Subscribe(et.CommandTopic, 0, func(topic, payload string) {
				cmd := r.parse(et, sn, topic, payload)
				if cmd.Kind >= 0 {
					handler(cmd)
				}
			}); err != nil {
				return fmt.Errorf("subscribe %s: %w", et.CommandTopic, err)
			}
		}
		// 额外命令 topic（climate 的 temp/fan/swing）。
		for _, extra := range t.ExtraCommands {
			et, sn, extra := t, sn, extra
			if err := r.pub.Subscribe(extra, 0, func(topic, payload string) {
				cmd := r.parse(et, sn, topic, payload)
				if cmd.Kind >= 0 {
					handler(cmd)
				}
			}); err != nil {
				return fmt.Errorf("subscribe %s: %w", extra, err)
			}
		}
	}
	return nil
}

// UnregisterDevice 取消一台设备的所有命令订阅。
func (r *CommandRouter) UnregisterDevice(sn string) {
	topics, ok := r.topics[sn]
	if !ok {
		return
	}
	for _, t := range topics {
		if t.CommandTopic != "" {
			_ = r.pub.Subscribe(t.CommandTopic, 0, nil)
		}
		for _, extra := range t.ExtraCommands {
			_ = r.pub.Subscribe(extra, 0, nil)
		}
	}
	delete(r.topics, sn)
}

// parse 把 (topic, payload) 解析成 Command。topic 末段决定命令类型。
func (r *CommandRouter) parse(et EntityTopic, sn, topic, payload string) Command {
	parts := strings.Split(topic, "/")
	if len(parts) < 2 {
		return Command{Kind: -1}
	}
	last := parts[len(parts)-1]
	// 检查是否是 climate 的子命令（temp/fan/swing）。这些 topic 末段就是 temp/fan/swing。
	switch last {
	case "temp":
		return Command{Kind: CmdTemp, SN: sn, Value: strings.TrimSpace(payload)}
	case "fan":
		return Command{Kind: CmdFan, SN: sn, Value: strings.TrimSpace(payload)}
	case "swing":
		return Command{Kind: CmdSwing, SN: sn, Value: strings.TrimSpace(payload)}
	case "cmd":
		// 主命令。区分 climate（mode/off）与 switch（ON/OFF）。
		if strings.Contains(et.DiscoveryTopic, "/climate/") {
			return Command{Kind: CmdMode, SN: sn, Value: strings.TrimSpace(payload)}
		}
		// switch：按 DiscoveryTopic 末段（在 /config 前）的后缀区分。
		objSeg := parts[len(parts)-2] // 如 "midea_sn1_eco"
		switch {
		case strings.HasSuffix(objSeg, "_eco"):
			return Command{Kind: CmdEco, SN: sn, Value: strings.TrimSpace(payload)}
		case strings.HasSuffix(objSeg, "_strong"):
			return Command{Kind: CmdStrong, SN: sn, Value: strings.TrimSpace(payload)}
		case strings.HasSuffix(objSeg, "_beep"):
			return Command{Kind: CmdBeep, SN: sn, Value: strings.TrimSpace(payload)}
		}
	}
	return Command{Kind: -1}
}