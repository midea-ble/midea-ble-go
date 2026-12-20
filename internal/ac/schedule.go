package ac

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Timer 同时替换开、关定时。-1 表示禁用该项。Clock 为真时用午夜起算的分钟数，否则为倒计时分钟数。
type Timer struct {
	Clock   bool
	On, Off int
}

func (t Timer) Validate() error {
	for _, v := range []int{t.On, t.Off} {
		if v == -1 {
			continue
		}
		if t.Clock {
			if v < 0 || v >= 1440 {
				return fmt.Errorf("定时时刻应在 00:00 到 23:59 之间")
			}
		} else if v < 1 || v > 1440 {
			return fmt.Errorf("倒计时应为 1 到 1440 分钟")
		}
	}
	return nil
}

func (t Timer) apply(a *ACState) {
	a.TimingType = b2i(t.Clock)
	a.TimingIsValid = 1
	a.TimingOnSwitch = b2i(t.On >= 0)
	a.TimingOffSwitch = b2i(t.Off >= 0)
	a.TimingOnMinute = max(0, t.On)
	a.TimingOffMinute = max(0, t.Off)
	a.TimingOnHour, a.TimingOffHour = 0, 0
	if t.Clock {
		a.TimingOnHour, a.TimingOnMinute = a.TimingOnMinute/60, a.TimingOnMinute%60
		a.TimingOffHour, a.TimingOffMinute = a.TimingOffMinute/60, a.TimingOffMinute%60
	}
}

// 每项独占一个整刻字节和一个余数半字节。倒计时余数使用 15 的补数。
func encodeTimer(clock, enabled, hour, minute int) (byte, byte, error) {
	if enabled == 0 {
		if clock == 1 {
			return 0, 0, nil
		}
		return 0x7f, 15, nil
	}
	if clock == 1 {
		if hour < 0 || hour > 23 || minute < 0 || minute > 59 {
			return 0, 0, fmt.Errorf("无效定时时刻 %d:%d", hour, minute)
		}
		return 0x80 | byte(hour*4+minute/15), byte(minute % 15), nil
	}
	if minute < 1 || minute > 1440 {
		return 0, 0, fmt.Errorf("无效倒计时 %d 分钟", minute)
	}
	return 0x80 | byte(minute/15), byte(15 - minute%15), nil
}

func decodeTimer(clock bool, quarters, remainder byte) int {
	if quarters&0x80 == 0 {
		return -1
	}
	if !clock {
		remainder = 15 - remainder
	}
	return int(quarters&127)*15 + int(remainder)
}

// SleepCurve 每小时一个温度点，空曲线关闭睡眠。
type SleepCurve []float64

func (c SleepCurve) Validate() error {
	if len(c) > 10 {
		return fmt.Errorf("睡眠曲线最多 10 小时")
	}
	for i, v := range c {
		if v < 17 || v > 30 || math.Trunc(v*2) != v*2 {
			return fmt.Errorf("第 %d 小时温度应为 17~30℃，步长 0.5℃", i+1)
		}
	}
	return nil
}

func (c SleepCurve) apply(a *ACState) {
	a.ChgComfortSleep = 1
	a.SleepFuncState = b2i(len(c) > 0)
	a.CosySleepMode = a.SleepFuncState
	a.ComfortSleepTime = len(c)
	if len(c) > 0 {
		for i := range a.SleepTemps {
			a.SleepTemps[i] = c[min(i, len(c)-1)]
		}
	}
}

type timerModule struct {
	s     *Session
	watch func() <-chan Timer
}

func (m *timerModule) Watch() <-chan Timer { return m.watch() }
func (m *timerModule) Get(ctx context.Context) (Timer, error) {
	st, err := m.s.Query(ctx)
	if err != nil {
		return Timer{}, err
	}
	return st.Timer, nil
}
func (m *timerModule) Set(ctx context.Context, t Timer) (Timer, error) {
	if err := t.Validate(); err != nil {
		return Timer{}, err
	}
	st, err := m.s.control(ctx, t.apply, true)
	if err != nil {
		return Timer{}, err
	}
	return st.Timer, nil
}

type sleepModule struct {
	s     *Session
	watch func() <-chan bool
}

func (m *sleepModule) Watch() <-chan bool { return m.watch() }
func (m *sleepModule) Get(ctx context.Context) (bool, error) {
	st, err := m.s.CachedOrQuery(ctx)
	if err != nil {
		return false, err
	}
	return st.Sleep, nil
}
func (m *sleepModule) Set(ctx context.Context, c SleepCurve) (bool, error) {
	if err := c.Validate(); err != nil {
		return false, err
	}
	st, err := m.s.control(ctx, c.apply, true)
	if err != nil {
		return false, err
	}
	return st.Sleep, nil
}

// ParseSleepCurve 解析逗号分隔的逐小时温度，off 表示关闭。
func ParseSleepCurve(value string) (SleepCurve, error) {
	if value == "off" {
		return nil, nil
	}
	var c SleepCurve
	for _, part := range strings.Split(value, ",") {
		temp, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil {
			return nil, fmt.Errorf("无效睡眠温度 %q", part)
		}
		c = append(c, temp)
	}
	return c, c.Validate()
}
