package svc

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
	"github.com/sorinyang/midea-ble-go/internal/ac/sessiontest"
)

// mockPublisher 记录所有发布与订阅，用于断言。
type mockPublisher struct {
	mu        sync.Mutex
	published []publishRecord
	subs      map[string]func(topic, payload string)
}
type publishRecord struct {
	topic    string
	payload  string
	retained bool
}

func newMockPublisher() *mockPublisher {
	return &mockPublisher{subs: map[string]func(topic, payload string){}}
}
func (m *mockPublisher) Publish(topic, payload string, retained bool) error {
	m.mu.Lock()
	m.published = append(m.published, publishRecord{topic, payload, retained})
	m.mu.Unlock()
	return nil
}
func (m *mockPublisher) Subscribe(topic string, _ byte, cb func(topic, payload string)) error {
	m.mu.Lock()
	m.subs[topic] = cb
	m.mu.Unlock()
	return nil
}
func (m *mockPublisher) publishedTo(topic string) []publishRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []publishRecord{}
	for _, r := range m.published {
		if r.topic == topic {
			out = append(out, r)
		}
	}
	return out
}
func (m *mockPublisher) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.published)
}
func (m *mockPublisher) handler(topic string) func(topic, payload string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.subs[topic]
}

func TestStatePublisherRegisterPublishesDiscovery(t *testing.T) {
	pub := newMockPublisher()
	b := NewDiscoveryBuilder("homeassistant", "avail")
	sp := NewStatePublisher(pub, b)
	if err := sp.RegisterDevice("sn1", "客厅"); err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	// 应发布 6 条 retained 发现消息。
	if got, want := pub.count(), 6; got != want {
		t.Fatalf("应发布 %d 条发现，得到 %d", want, got)
	}
	for _, r := range pub.published {
		if !r.retained {
			t.Errorf("发现消息应 retained: %s", r.topic)
		}
	}
}

func TestStatePublisherUnregisterClears(t *testing.T) {
	pub := newMockPublisher()
	b := NewDiscoveryBuilder("homeassistant", "avail")
	sp := NewStatePublisher(pub, b)
	_ = sp.RegisterDevice("sn1", "n")
	pub.mu.Lock()
	pub.published = nil // 重置计数
	pub.mu.Unlock()
	if err := sp.UnregisterDevice("sn1"); err != nil {
		t.Fatalf("UnregisterDevice: %v", err)
	}
	// 应发布 6 条空 payload（清除发现）。
	if got := pub.count(); got != 6 {
		t.Fatalf("Unregister 应发布 6 条清除，得到 %d", got)
	}
	for _, r := range pub.published {
		if r.payload != "" {
			t.Errorf("清除 payload 应为空: %s", r.topic)
		}
	}
}

func TestStatePublisherPublishState(t *testing.T) {
	pub := newMockPublisher()
	b := NewDiscoveryBuilder("homeassistant", "avail")
	sp := NewStatePublisher(pub, b)
	_ = sp.RegisterDevice("sn1", "n")

	st := &ac.Status{
		RunStatus: 1, Mode: ac.ModeCool, ModeName: "cool",
		TempSet: 26, WindSpeed: ac.WindAuto, WindName: "auto",
		SwingUD: 0, SwingLR: 1, TempIn: 25.5, TempOut: 30.0,
		EcoFunc: 1, Strong: 0,
	}
	if err := sp.PublishState(StateChange{SN: "sn1", Online: true, Status: st}); err != nil {
		t.Fatalf("PublishState: %v", err)
	}
	// climate state 应包含 mode=cool。
	if climate := pub.publishedTo("homeassistant/climate/midea_sn1/state"); len(climate) == 0 {
		t.Fatal("未发布 climate state")
	} else {
		if !strings.Contains(climate[0].payload, `"mode":"cool"`) {
			t.Errorf("climate state 应含 mode=cool: %s", climate[0].payload)
		}
		if !strings.Contains(climate[0].payload, `"swing":"lr"`) {
			t.Errorf("climate state 应含 swing=lr: %s", climate[0].payload)
		}
	}
	// eco switch 应为 ON。
	if eco := pub.publishedTo("homeassistant/switch/midea_sn1_eco/state"); len(eco) == 0 || eco[0].payload != "ON" {
		t.Errorf("eco state 应 ON，得到 %+v", eco)
	}
	// strong switch 应为 OFF。
	if strong := pub.publishedTo("homeassistant/switch/midea_sn1_strong/state"); len(strong) == 0 || strong[0].payload != "OFF" {
		t.Errorf("strong state 应 OFF，得到 %+v", strong)
	}
	// sensor in 应含 25.5。
	if in := pub.publishedTo("homeassistant/sensor/midea_sn1_in/state"); len(in) == 0 || !strings.Contains(in[0].payload, "25.5") {
		t.Errorf("sensor_in 应含 25.5，得到 %+v", in)
	}
}

func TestStatePublisherPublishStateOfflineNoOp(t *testing.T) {
	pub := newMockPublisher()
	b := NewDiscoveryBuilder("homeassistant", "avail")
	sp := NewStatePublisher(pub, b)
	_ = sp.RegisterDevice("sn1", "n")
	before := pub.count()
	// 离线事件不应发布任何 state。
	if err := sp.PublishState(StateChange{SN: "sn1", Online: false, Status: nil}); err != nil {
		t.Fatalf("PublishState offline: %v", err)
	}
	if got := pub.count(); got != before {
		t.Errorf("离线事件不应发布 state：before=%d after=%d", before, got)
	}
}

func TestStatePublisherUnknownDevice(t *testing.T) {
	pub := newMockPublisher()
	sp := NewStatePublisher(pub, NewDiscoveryBuilder("homeassistant", "avail"))
	if err := sp.PublishState(StateChange{SN: "unknown", Online: true, Status: &ac.Status{}}); err == nil {
		t.Fatal("未注册设备应返回错误")
	}
}

func TestCommandRouterParseClimateMode(t *testing.T) {
	pub := newMockPublisher()
	router := NewCommandRouter(&testMQTT{pub: pub}, "homeassistant")
	b := NewDiscoveryBuilder("homeassistant", "avail")
	topics := b.Build("sn1", "n")

	var got Command
	if err := router.RegisterDevice("sn1", "n", topics, func(c Command) { got = c }); err != nil {
		t.Fatalf("RegisterDevice: %v", err)
	}
	// 找到 climate cmd topic 并投递 "cool"。
	climateCmd := findCmdTopic(topics, "climate")
	if climateCmd == "" {
		t.Fatal("未找到 climate cmd topic")
	}
	if h := pub.handler(climateCmd); h == nil {
		t.Fatal("climate cmd 未订阅")
	} else {
		h(climateCmd, "cool")
	}
	if got.Kind != CmdMode || got.Value != "cool" || got.SN != "sn1" {
		t.Errorf("解析 climate mode 失败: %+v", got)
	}
}

func TestCommandRouterParseTemp(t *testing.T) {
	pub := newMockPublisher()
	router := NewCommandRouter(&testMQTT{pub: pub}, "homeassistant")
	b := NewDiscoveryBuilder("homeassistant", "avail")
	topics := b.Build("sn1", "n")
	var got Command
	_ = router.RegisterDevice("sn1", "n", topics, func(c Command) { got = c })

	tempCmd := "homeassistant/climate/midea_sn1/temp"
	if h := pub.handler(tempCmd); h == nil {
		t.Fatal("temp topic 未订阅")
	} else {
		h(tempCmd, "26.5")
	}
	if got.Kind != CmdTemp || got.Value != "26.5" {
		t.Errorf("解析 temp 失败: %+v", got)
	}
}

func TestCommandRouterParseSwitch(t *testing.T) {
	pub := newMockPublisher()
	router := NewCommandRouter(&testMQTT{pub: pub}, "homeassistant")
	b := NewDiscoveryBuilder("homeassistant", "avail")
	topics := b.Build("sn1", "n")
	var got Command
	_ = router.RegisterDevice("sn1", "n", topics, func(c Command) { got = c })

	ecoCmd := findCmdTopic(topics, "switch_eco")
	if h := pub.handler(ecoCmd); h == nil {
		t.Fatal("eco cmd 未订阅")
	} else {
		h(ecoCmd, "ON")
	}
	if got.Kind != CmdEco || got.Value != "ON" {
		t.Errorf("解析 eco 失败: %+v", got)
	}
}

// ---- Pairer 测试 ----

func TestPairerSimPairOne(t *testing.T) {
	reg := NewRegistry(t.TempDir() + "/known.json")
	// 模拟 scan：返回一台虚拟设备。
	scan := func(ctx context.Context, timeout time.Duration) ([]ac.Device, error) {
		return []ac.Device{{
			UUID: "uuid-sim", SN: "sn-sim",
			AdvertisData: sessiontest.Adv,
		}}, nil
	}
	// 模拟 opener：用 sessiontest 模拟器成功握手。
	pairer := NewPairer(reg, scan, simOpener, fastDefaults())
	ctx := context.Background()
	result, err := pairer.PairOne(ctx, 5*time.Second, "")
	if err != nil {
		t.Fatalf("PairOne: %v", err)
	}
	if result == nil || !result.OK {
		t.Fatal("应配对成功")
	}
	// 注册表应已写入。
	rec, _ := reg.Find("sn-sim")
	if rec == nil || !rec.Handshake {
		t.Fatalf("注册表应含 sn-sim，得到 %+v", rec)
	}
}

func TestPairerSimFilterPrefix(t *testing.T) {
	reg := NewRegistry(t.TempDir() + "/known.json")
	scan := func(ctx context.Context, timeout time.Duration) ([]ac.Device, error) {
		return []ac.Device{
			{UUID: "u1", SN: "AAA111", AdvertisData: sessiontest.Adv},
			{UUID: "u2", SN: "BBB222", AdvertisData: sessiontest.Adv},
		}, nil
	}
	pairer := NewPairer(reg, scan, simOpener, fastDefaults())
	ctx := context.Background()
	results, err := pairer.Pair(ctx, 5*time.Second, "AAA")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if len(results) != 1 || results[0].Device.SN != "AAA111" {
		t.Fatalf("snFilter=AAA 应只配对 AAA111，得到 %+v", results)
	}
}

func TestPairerUnpair(t *testing.T) {
	reg := NewRegistry(t.TempDir() + "/known.json")
	_ = reg.Upsert(KnownDevice{SN: "s1", UUID: "u1", AdvertisData: "ab", Handshake: true})
	pairer := NewPairer(reg, func(context.Context, time.Duration) ([]ac.Device, error) { return nil, nil }, simOpener, fastDefaults())
	removed, err := pairer.Unpair("s1")
	if err != nil || !removed {
		t.Fatalf("Unpair 应成功: %v %v", removed, err)
	}
	if r, _ := reg.Find("s1"); r != nil {
		t.Fatal("Unpair 后应不存在")
	}
}

// ---- 辅助 ----

// testMQTT 是只实现 Publisher 的最小 MQTTClient 替身，用于命令路由测试。
type testMQTT struct {
	pub *mockPublisher
}

func (t *testMQTT) Publish(topic, payload string, retained bool) error {
	return t.pub.Publish(topic, payload, retained)
}
func (t *testMQTT) Subscribe(topic string, _ byte, cb func(topic, payload string)) error {
	return t.pub.Subscribe(topic, 0, cb)
}

func findCmdTopic(topics []EntityTopic, kind string) string {
	for _, t := range topics {
		if topicKind(t, kind) && t.CommandTopic != "" {
			return t.CommandTopic
		}
	}
	return ""
}

func (m *mockPublisher) String() string {
	return fmt.Sprintf("mockPublisher{pubs=%d}", m.count())
}