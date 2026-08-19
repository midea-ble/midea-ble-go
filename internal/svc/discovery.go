package svc

import (
	"fmt"
	"strings"

	"github.com/sorinyang/midea-ble-go/internal/ac"
)

// HA MQTT 发现（MQTT Discovery）的 topic / payload 构造器。
//
// 文档参考：https://www.home-assistant.io/docs/mqtt/discovery/
// 每台空调暴露 6 个实体：
//   - climate.<sn>        主 climate（模式/温度/风速/扫风）
//   - switch.<sn>_eco     ECO 节能
//   - switch.<sn>_strong  强劲
//   - switch.<sn>_beep    按键蜂鸣（本地偏好，无设备侧读）
//   - sensor.<sn>_in      室内温度
//   - sensor.<sn>_out     室外温度
//
// 所有实体共享一个 availability topic：服务在线 + 设备在线时才为 online。

// EntityTopic 是一个 HA 发现条目的 topic 三元组 + payload。
type EntityTopic struct {
	DiscoveryTopic string   // .../config，retained=true
	StateTopic     string   // .../state
	CommandTopic   string   // .../command（只读 sensor 留空）
	ExtraCommands  []string // 额外命令 topic（climate 的 temp/fan/swing）
	Payload        string   // JSON 发现文档（retained=true 发布到 DiscoveryTopic）
}

// DiscoveryBuilder 为一台空调构造全部 6 个实体的发现条目。discoveryPrefix 通常为
// "homeassistant"；availabilityTopic 是所有实体共享的可用性主题。
type DiscoveryBuilder struct {
	DiscoveryPrefix    string
	AvailabilityTopic  string
}

// NewDiscoveryBuilder 用标准前缀构造。
func NewDiscoveryBuilder(prefix, avail string) *DiscoveryBuilder {
	if prefix == "" {
		prefix = "homeassistant"
	}
	if avail == "" {
		avail = "midea-ble-mqtt/status"
	}
	return &DiscoveryBuilder{DiscoveryPrefix: prefix, AvailabilityTopic: avail}
}

// slug 把 SN / 名称转成 HA topic 友好的 slug（小写、非字母数字替为 _）。
func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	b := make([]byte, 0, len(s))
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b = append(b, byte(c))
		} else if c == '_' || c == '-' {
			b = append(b, '_')
		} else if c == ' ' {
			b = append(b, '_')
		} else {
			b = append(b, '_')
		}
	}
	return string(b)
}

// objectIdPrefix 返回 "midea_<slug>"，用于 HA 内部 object_id 唯一性。
func objectIdPrefix(sn string) string {
	return "midea_" + slug(sn)
}

// Build 为一台设备构造全部实体条目。deviceName 用于 HA 设备名称，sn 用于 topic 唯一化。
func (b *DiscoveryBuilder) Build(sn, deviceName string) []EntityTopic {
	if deviceName == "" {
		deviceName = "Midea AC " + sn
	}
	obj := objectIdPrefix(sn)
	disc := b.DiscoveryPrefix
	// HA 设备标识：所有实体共享 device 段即可在 UI 聚合到同一设备卡片下。
	deviceBlock := fmt.Sprintf(`"device":{"identifiers":["%s"],"name":%q,"manufacturer":"Midea","model":"BLE AC"}`, obj, deviceName)

	var out []EntityTopic

	// ---- climate ----
	climateState := fmt.Sprintf("%s/climate/%s/state", disc, obj)
	climateCmd := fmt.Sprintf("%s/climate/%s/cmd", disc, obj)
	climateConfig := fmt.Sprintf(`{
"name":%q,
"uniq_id":"%s_climate",
"~":"%s/climate/%s",
"stat_t":"%s",
"cmd_t":"%s",
"avty_t":"%s",
"modes":["off","auto","cool","dry","heat","fan_only"],
"mode_stat_t":"%s",
"mode_cmd_tpl":"{%s}",
"temp_stat_t":"%s",
"temp_cmd_t":"%s",
"temp_min":16,"temp_max":30,"temp_step":0.5,
"fan_modes":["low","mid","high","full","auto"],
"fan_mode_stat_t":"%s",
"fan_mode_cmd_t":"%s",
"swing_modes":["off","ud","lr","both"],
"swing_mode_stat_t":"%s",
"swing_mode_cmd_t":"%s",
"current_temp_t":"%s",
"json_attrs_t":"%s",
%s
}`,
		deviceName,
		obj,
		disc, obj,
		climateState, climateCmd, b.AvailabilityTopic,
		climateState, "% if value_json.mode is defined %}{{ value_json.mode }}{% else %}off{% endif",
		climateState, fmt.Sprintf("%s/climate/%s/temp", disc, obj),
		climateState, fmt.Sprintf("%s/climate/%s/fan", disc, obj),
		climateState, fmt.Sprintf("%s/climate/%s/swing", disc, obj),
		climateState, fmt.Sprintf("%s/climate/%s/cur_temp", disc, obj),
		deviceBlock,
	)
	out = append(out, EntityTopic{
		DiscoveryTopic: fmt.Sprintf("%s/climate/%s/config", disc, obj),
		StateTopic:     climateState,
		CommandTopic:   climateCmd,
		ExtraCommands: []string{
			fmt.Sprintf("%s/climate/%s/temp", disc, obj),
			fmt.Sprintf("%s/climate/%s/fan", disc, obj),
			fmt.Sprintf("%s/climate/%s/swing", disc, obj),
		},
		Payload: compactJSON(climateConfig),
	})

	// ---- switch eco ----
	out = append(out, b.switchEntity("switch", obj, "eco", "ECO", deviceBlock))
	// ---- switch strong ----
	out = append(out, b.switchEntity("switch", obj, "strong", "Strong", deviceBlock))
	// ---- switch beep ----
	out = append(out, b.switchEntity("switch", obj, "beep", "Beep", deviceBlock))
	// ---- sensor indoor ----
	out = append(out, b.sensorEntity("sensor", obj, "in", "Indoor Temp", "°C", "temperature", deviceBlock))
	// ---- sensor outdoor ----
	out = append(out, b.sensorEntity("sensor", obj, "out", "Outdoor Temp", "°C", "temperature", deviceBlock))

	return out
}

// switchEntity 构造一个 switch 实体（eco/strong/beep）。
func (b *DiscoveryBuilder) switchEntity(kind, obj, suffix, friendly, deviceBlock string) EntityTopic {
	state := fmt.Sprintf("%s/%s/%s_%s/state", b.DiscoveryPrefix, kind, obj, suffix)
	cmd := fmt.Sprintf("%s/%s/%s_%s/cmd", b.DiscoveryPrefix, kind, obj, suffix)
	payload := fmt.Sprintf(`{
"name":%q,
"uniq_id":"%s_%s",
"stat_t":"%s",
"cmd_t":"%s",
"avty_t":"%s",
"pl_on":"ON",
"pl_off":"OFF",
"stat_on":"ON",
"stat_off":"OFF",
%s
}`, friendly, obj, suffix, state, cmd, b.AvailabilityTopic, deviceBlock)
	return EntityTopic{
		DiscoveryTopic: fmt.Sprintf("%s/%s/%s_%s/config", b.DiscoveryPrefix, kind, obj, suffix),
		StateTopic:    state,
		CommandTopic:  cmd,
		Payload:       compactJSON(payload),
	}
}

// sensorEntity 构造一个 sensor 实体（in/out 温度）。
func (b *DiscoveryBuilder) sensorEntity(kind, obj, suffix, friendly, unit, devClass, deviceBlock string) EntityTopic {
	state := fmt.Sprintf("%s/%s/%s_%s/state", b.DiscoveryPrefix, kind, obj, suffix)
	payload := fmt.Sprintf(`{
"name":%q,
"uniq_id":"%s_%s",
"stat_t":"%s",
"avty_t":"%s",
"unit_of_meas":%q,
"dev_cla":%q,
"value_template":"{{ value_json.value }}",
%s
}`, friendly, obj, suffix, state, b.AvailabilityTopic, unit, devClass, deviceBlock)
	return EntityTopic{
		DiscoveryTopic: fmt.Sprintf("%s/%s/%s_%s/config", b.DiscoveryPrefix, kind, obj, suffix),
		StateTopic:    state,
		CommandTopic:  "", // 只读
		Payload:       compactJSON(payload),
	}
}

// compactJSON 去除多余空白，保持 JSON 合法。HA 不要求紧凑，但紧凑发布对 MQTT 负载更友好。
func compactJSON(s string) string {
	// 简单实现：去除换行 + 连续空格压成单空格。这里不做严格解析，因为模板里可能含
	// HA Jinja 表达式（不允许被 JSON 解析器处理）。HA 对 discovery payload 的 Jinja
	// 模板字段容忍非严格 JSON，所以我们只做最轻量的清理。
	var b strings.Builder
	prevSpace := false
	for _, c := range s {
		if c == '\n' || c == '\r' || c == '\t' {
			c = ' '
		}
		if c == ' ' {
			if prevSpace {
				continue
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
		b.WriteRune(c)
	}
	return b.String()
}

// ---- HA 与内部模式名之间的映射 ----

// modeToHA 把 ac 模式名映射为 HA climate 模式名。ac 的 "fan" → HA 的 "fan_only"
// （HA climate 强制用 fan_only）；其余一致。
func modeToHA(acMode string) string {
	if acMode == "fan" {
		return "fan_only"
	}
	return acMode
}

// ModeFromHA 把 HA climate 模式名映射回 ac 模式名（导出，供 main 命令路由使用）。
func ModeFromHA(haMode string) string {
	if haMode == "fan_only" {
		return "fan"
	}
	return haMode
}

// swingToHA 把 (ud, lr) 映射为 HA swing_mode。
func swingToHA(ud, lr bool) string {
	switch {
	case ud && lr:
		return "both"
	case ud:
		return "ud"
	case lr:
		return "lr"
	default:
		return "off"
	}
}

// SwingFromHA 把 HA swing_mode 映射回 (ud, lr)（导出）。
func SwingFromHA(ha string) (ud, lr bool) {
	switch ha {
	case "ud":
		return true, false
	case "lr":
		return false, true
	case "both":
		return true, true
	}
	return false, false
}

// fanToHA 把 ac 风速名映射为 HA fan_mode（名称一致，无需转换）。
func fanToHA(acFan string) string { return acFan }

// FanFromHA 反向（同样一致；导出）。
func FanFromHA(haFan string) string { return haFan }

// statusToClimateState 把 *ac.Status 转成 climate 状态 topic 的 JSON。
// HA climate 状态模板会从中取 mode/temp/fan/swing/cur_temp。
func statusToClimateState(st *ac.Status) string {
	if st == nil {
		return "{}"
	}
	mode := modeToHA(st.ModeName)
	if st.RunStatus == 0 {
		mode = "off"
	}
	return fmt.Sprintf(`{"mode":%q,"temp":%.1f,"fan":%q,"swing":%q,"cur_temp":%.1f}`,
		mode, st.TempSet, fanToHA(st.WindName), swingToHA(st.SwingUD != 0, st.SwingLR != 0), st.TempIn)
}