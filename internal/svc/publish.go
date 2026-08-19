package svc

import (
	"fmt"
	"strings"
)

// Publisher 是 MQTT 发布的抽象接口。生产实现是 paho 封装；测试用 mock 实现。解耦它
// 使 publish.go 与 discovery.go 的逻辑可离线测试（无需 broker）。
type Publisher interface {
	// Publish 发布一条消息。topic 不为空，payload 为字符串，retained 控制保留标志。
	Publish(topic, payload string, retained bool) error
	// Subscribe 订阅 topic，消息经 cb 投递。qos 0/1/2。
	Subscribe(topic string, qos byte, cb func(topic, payload string)) error
}

// StatePublisher 把 StateChange 事件发布到 MQTT。它持有每个 SN 对应的实体 topic 集合
// （由 DiscoveryBuilder 预先构造），并按事件类型选择正确的 topic。
type StatePublisher struct {
	pub      Publisher
	topics   map[string][]EntityTopic // sn → 该设备的全部实体条目
	discovery *DiscoveryBuilder
}

// NewStatePublisher 构造一个状态发布器。topics 由 Discover 一次性预生成并传入，便于
// 重连后无需重新构造。
func NewStatePublisher(pub Publisher, b *DiscoveryBuilder) *StatePublisher {
	return &StatePublisher{
		pub:       pub,
		topics:     map[string][]EntityTopic{},
		discovery: b,
	}
}

// RegisterDevice 为一台设备预生成实体 topic 集合并发布发现消息（retained）。
func (p *StatePublisher) RegisterDevice(sn, name string) error {
	topics := p.discovery.Build(sn, name)
	p.topics[sn] = topics
	for _, t := range topics {
		if err := p.pub.Publish(t.DiscoveryTopic, t.Payload, true); err != nil {
			return fmt.Errorf("publish discovery %s: %w", t.DiscoveryTopic, err)
		}
	}
	return nil
}

// UnregisterDevice 清除发现消息（HA 端实体自动移除）。删除前应先 Unpublish。
func (p *StatePublisher) UnregisterDevice(sn string) error {
	topics, ok := p.topics[sn]
	if !ok {
		return nil
	}
	for _, t := range topics {
		// 空保留 payload 删除发现条目。
		if err := p.pub.Publish(t.DiscoveryTopic, "", true); err != nil {
			return err
		}
	}
	delete(p.topics, sn)
	return nil
}

// PublishState 由 StateChange 事件驱动，把 *ac.Status 拆分到各实体的 state topic。
// 在线但 Status 为 nil 时只刷新可用性（由调用方单独处理 availability topic）。
func (p *StatePublisher) PublishState(sc StateChange) error {
	topics, ok := p.topics[sc.SN]
	if !ok {
		return fmt.Errorf("device %q not registered with publisher", sc.SN)
	}
	if !sc.Online || sc.Status == nil {
		// 离线时保留最后状态（不重发），由 Availability 处理可用性。
		return nil
	}
	st := sc.Status
	// climate 状态 JSON。
	if err := p.pub.Publish(stateTopicFor(topics, "climate"), statusToClimateState(st), true); err != nil {
		return err
	}
	// 三个开关。
	if err := p.pub.Publish(stateTopicFor(topics, "switch_eco"), onOff(st.EcoFunc != 0), true); err != nil {
		return err
	}
	if err := p.pub.Publish(stateTopicFor(topics, "switch_strong"), onOff(st.Strong != 0), true); err != nil {
		return err
	}
	// beep 是本地偏好，无设备侧读；保留上次值。这里由 managed 设备的本地状态决定，
	// 但 StateChange 不携带 beep 字段，故不在此发布 beep 状态。
	if err := p.pub.Publish(stateTopicFor(topics, "switch_beep"), "OFF", true); err != nil {
		// 默认 OFF；HA 端可手动切，命令经 cmd topic 回到 SetBeep。
		_ = err
	}
	// 两个温度传感器。
	if err := p.pub.Publish(stateTopicFor(topics, "sensor_in"), fmt.Sprintf(`{"value":%.1f}`, st.TempIn), true); err != nil {
		return err
	}
	if err := p.pub.Publish(stateTopicFor(topics, "sensor_out"), fmt.Sprintf(`{"value":%.1f}`, st.TempOut), true); err != nil {
		return err
	}
	return nil
}

// stateTopicFor 在一台设备的实体集合里按 kind 找 state topic。
// kind ∈ {"climate","switch_eco","switch_strong","switch_beep","sensor_in","sensor_out"}
func stateTopicFor(topics []EntityTopic, kind string) string {
	for _, t := range topics {
		if topicKind(t, kind) {
			return t.StateTopic
		}
	}
	return ""
}

// topicKind 判断实体条目是否属于给定 kind。基于 DiscoveryTopic 末段做匹配。
func topicKind(t EntityTopic, kind string) bool {
	// .../<prefix>/<entity_type>/<obj>[_suffix]/config
	parts := strings.Split(t.DiscoveryTopic, "/")
	if len(parts) < 2 {
		return false
	}
	last := parts[len(parts)-2] // 倒数第二段是 obj[_suffix]
	switch kind {
	case "climate":
		return strings.Contains(t.DiscoveryTopic, "/climate/")
	case "switch_eco":
		return strings.HasSuffix(last, "_eco")
	case "switch_strong":
		return strings.HasSuffix(last, "_strong")
	case "switch_beep":
		return strings.HasSuffix(last, "_beep")
	case "sensor_in":
		return strings.HasSuffix(last, "_in")
	case "sensor_out":
		return strings.HasSuffix(last, "_out")
	}
	return false
}

// onOff 把布尔映射为 HA 开关 payload 字符串。
func onOff(on bool) string {
	if on {
		return "ON"
	}
	return "OFF"
}

// ParseCommand 解析从 HA cmd topic 收到的 payload，返回应调用的 (操作, 参数)。
// 由 mqtt.go 的订阅回调调用。
type CommandKind int

const (
	CmdMode CommandKind = iota
	CmdTemp
	CmdFan
	CmdSwing
	CmdEco
	CmdStrong
	CmdBeep
	CmdPower // climate 的 power command（HA 把 off 当作 power off）
)

// Command 是解析后的 HA 命令。
type Command struct {
	Kind  CommandKind
	SN    string
	Value string // 字符串形式参数；具体类型由调用方按 Kind 解析
}