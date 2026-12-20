package svc

import (
	"strings"
	"testing"

	"github.com/sorinyang/midea-ble-go/internal/ac"
)

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"12345678AC0001":   "12345678ac0001",
		"Living Room AC":    "living_room_ac",
		"FOO-bar.baz":      "foo_bar_baz",
		"":                 "",
	}
	for in, want := range cases {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestModeMapping(t *testing.T) {
	// ac "fan" ↔ HA "fan_only"，其余一致。
	if got := modeToHA("fan"); got != "fan_only" {
		t.Errorf("modeToHA(fan) = %q", got)
	}
	if got := ModeFromHA("fan_only"); got != "fan" {
		t.Errorf("ModeFromHA(fan_only) = %q", got)
	}
	for _, m := range []string{"auto", "cool", "dry", "heat", "smart_dry"} {
		if modeToHA(m) != m || ModeFromHA(m) != m {
			t.Errorf("mode 映射往返失败: %s", m)
		}
	}
}

func TestSwingMapping(t *testing.T) {
	cases := []struct {
		ud, lr bool
		ha     string
	}{
		{false, false, "off"},
		{true, false, "ud"},
		{false, true, "lr"},
		{true, true, "both"},
	}
	for _, c := range cases {
		if got := swingToHA(c.ud, c.lr); got != c.ha {
			t.Errorf("swingToHA(%v,%v) = %q, want %q", c.ud, c.lr, got, c.ha)
		}
		ud, lr := SwingFromHA(c.ha)
		if ud != c.ud || lr != c.lr {
			t.Errorf("SwingFromHA(%q) = (%v,%v), want (%v,%v)", c.ha, ud, lr, c.ud, c.lr)
		}
	}
}

func TestDiscoveryBuild(t *testing.T) {
	b := NewDiscoveryBuilder("homeassistant", "midea-ble-mqtt/status")
	topics := b.Build("12345678AC0001", "客厅")
	// 应有 6 个实体：climate + 3 switch + 2 sensor。
	if len(topics) != 6 {
		t.Fatalf("应有 6 个实体，得到 %d", len(topics))
	}
	// 每个实体应有 DiscoveryTopic / StateTopic，climate + switch 应有 CommandTopic，
	// sensor 应无 CommandTopic。
	var hasClimate, hasEco, hasStrong, hasBeep, hasIn, hasOut bool
	for _, et := range topics {
		if et.DiscoveryTopic == "" || et.StateTopic == "" {
			t.Errorf("实体缺少 topic: %+v", et)
		}
		switch {
		case topicKind(et, "climate"):
			hasClimate = true
			if et.CommandTopic == "" {
				t.Error("climate 缺少 CommandTopic")
			}
		case topicKind(et, "switch_eco"):
			hasEco = true
		case topicKind(et, "switch_strong"):
			hasStrong = true
		case topicKind(et, "switch_beep"):
			hasBeep = true
		case topicKind(et, "sensor_in"):
			hasIn = true
			if et.CommandTopic != "" {
				t.Error("sensor_in 不应有 CommandTopic")
			}
		case topicKind(et, "sensor_out"):
			hasOut = true
			if et.CommandTopic != "" {
				t.Error("sensor_out 不应有 CommandTopic")
			}
		}
	}
	if !hasClimate || !hasEco || !hasStrong || !hasBeep || !hasIn || !hasOut {
		t.Fatalf("缺少实体: climate=%v eco=%v strong=%v beep=%v in=%v out=%v",
			hasClimate, hasEco, hasStrong, hasBeep, hasIn, hasOut)
	}
	// 所有 DiscoveryTopic 应以 "homeassistant/" 开头。
	for _, et := range topics {
		if !strings.HasPrefix(et.DiscoveryTopic, "homeassistant/") {
			t.Errorf("DiscoveryTopic 应以 homeassistant/ 开头: %s", et.DiscoveryTopic)
		}
	}
}

func TestStatusToClimateState(t *testing.T) {
	// 构造一个 *ac.Status。
	st := &ac.Status{
		RunStatus: 1,
		Mode:      ac.ModeCool,
		ModeName:  "cool",
		TempSet:   26.5,
		WindSpeed: ac.WindAuto,
		WindName:  "auto",
		SwingUD:   1,
		SwingLR:   0,
		TempIn:    25.3,
		TempOut:   30.1,
	}
	s := statusToClimateState(st)
	// 应包含 mode=cool（因开机）。
	if !strings.Contains(s, `"mode":"cool"`) {
		t.Errorf("state 应包含 mode=cool: %s", s)
	}
	if !strings.Contains(s, `"temp":26.5`) {
		t.Errorf("state 应包含 temp=26.5: %s", s)
	}
	if !strings.Contains(s, `"swing":"ud"`) {
		t.Errorf("state 应包含 swing=ud: %s", s)
	}
	if !strings.Contains(s, `"cur_temp":25.3`) {
		t.Errorf("state 应包含 cur_temp=25.3: %s", s)
	}

	// 关机时 mode 应为 off。
	st.RunStatus = 0
	s = statusToClimateState(st)
	if !strings.Contains(s, `"mode":"off"`) {
		t.Errorf("关机 state 应包含 mode=off: %s", s)
	}

	// nil Status 应返回 "{}"。
	if s := statusToClimateState(nil); s != "{}" {
		t.Errorf("nil Status 应返回 {}，得到 %s", s)
	}
}

func TestOnOff(t *testing.T) {
	if onOff(true) != "ON" {
		t.Error("onOff(true) 应为 ON")
	}
	if onOff(false) != "OFF" {
		t.Error("onOff(false) 应为 OFF")
	}
}

func TestStateTopicFor(t *testing.T) {
	b := NewDiscoveryBuilder("homeassistant", "m")
	topics := b.Build("sn", "n")
	if stateTopicFor(topics, "climate") == "" {
		t.Error("未找到 climate state topic")
	}
	if stateTopicFor(topics, "sensor_in") == "" {
		t.Error("未找到 sensor_in state topic")
	}
	if stateTopicFor(topics, "switch_beep") == "" {
		t.Error("未找到 switch_beep state topic")
	}
}

func TestCompactJSON(t *testing.T) {
	in := `{
  "a": 1,
  "b": "x y",
  "c": "{{ value_json.x }}"
}`
	out := compactJSON(in)
	// 应去除换行，但保留字符串内空格。
	if strings.Contains(out, "\n") {
		t.Errorf("compactJSON 应去除换行: %s", out)
	}
	// 不应包含连续空格。
	if strings.Contains(out, "  ") {
		t.Errorf("compactJSON 不应有连续空格: %q", out)
	}
}