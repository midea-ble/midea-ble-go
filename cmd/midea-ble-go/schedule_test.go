package main

import (
	"github.com/sorinyang/midea-ble-go/internal/ac"
	"testing"
)

func TestScheduleArgs(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want ac.Timer
	}{
		{[]string{"-", "90"}, ac.Timer{On: -1, Off: 90}},
		{[]string{"00:00", "23:59"}, ac.Timer{Clock: true, On: 0, Off: 1439}},
		{[]string{"clear"}, ac.Timer{On: -1, Off: -1}},
	} {
		if got, err := parseTimer(tc.args); err != nil || got != tc.want {
			t.Fatalf("%v: %+v %v", tc.args, got, err)
		}
	}
	for _, args := range [][]string{{"1", "07:00"}, {"24:00", "-"}, {"0", "10"}, {"-1", "60"}} {
		if _, err := parseTimer(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	for _, v := range []string{"26,26.5,27", "off"} {
		if _, err := parseSchedule("sleep", []string{v}); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"26,", "NaN", "26.1", ""} {
		if _, err := parseSchedule("sleep", []string{v}); err == nil {
			t.Errorf("accepted %q", v)
		}
	}
}
