package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sorinyang/midea-ble-go/internal/ac"
)

func parseTimer(args []string) (ac.Timer, error) {
	t := ac.Timer{On: -1, Off: -1}
	if len(args) == 1 && args[0] == "clear" {
		return t, nil
	}
	if len(args) != 2 {
		return t, fmt.Errorf("用法: timer <开> <关> 或 timer clear")
	}
	t.Clock = strings.ContainsAny(args[0]+args[1], ":")
	for i, p := range []*int{&t.On, &t.Off} {
		v := args[i]
		if v == "-" {
			continue
		}
		if t.Clock {
			tm, err := time.Parse("15:04", v)
			if err != nil {
				return t, fmt.Errorf("请统一使用 HH:MM 时刻或倒计时分钟")
			}
			*p = tm.Hour()*60 + tm.Minute()
		} else {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return t, fmt.Errorf("请使用正整数分钟，禁用请填 -")
			}
			*p = n
		}
	}
	return t, t.Validate()
}

func timerText(t ac.Timer) string {
	format := func(v int) string {
		if v < 0 {
			return "未启用"
		}
		if t.Clock {
			return fmt.Sprintf("%02d:%02d", v/60, v%60)
		}
		return fmt.Sprintf("%d 分钟后", v)
	}
	return fmt.Sprintf("定时开机:%s 定时关机:%s", format(t.On), format(t.Off))
}

type scheduleAction func(context.Context, ac.IDevice) error

func parseSchedule(cmd string, args []string) (scheduleAction, error) {
	if cmd == "timer" {
		t, err := parseTimer(args)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, d ac.IDevice) error {
			got, err := d.Timer().Set(ctx, t)
			if err != nil {
				return err
			}
			fmt.Println(timerText(got))
			return nil
		}, nil
	}
	if len(args) != 1 {
		return nil, fmt.Errorf("用法: sleep 26,26.5,27 或 sleep off")
	}
	curve, err := ac.ParseSleepCurve(args[0])
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, d ac.IDevice) error {
		on, err := d.Sleep().Set(ctx, curve)
		if err != nil {
			return err
		}
		fmt.Printf("睡眠:%t\n", on)
		return nil
	}, nil
}

func runSchedule(cmd string) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		if len(args) < 2 {
			return fmt.Errorf("用法: %s <dev> <参数> [--adv HEX]", cmd)
		}
		end := len(args)
		for i, v := range args[1:] {
			if strings.HasPrefix(v, "--") {
				end = i + 1
				break
			}
		}
		action, err := parseSchedule(cmd, args[1:end])
		if err != nil {
			return err
		}
		dev, err := openWithAdv(ctx, cmd, append([]string{args[0]}, args[end:]...))
		if err != nil {
			return err
		}
		defer dev.Close()
		return action(ctx, dev)
	}
}
