package ac

import (
	"math"
	"testing"
)

func TestTimerBytes(t *testing.T) {
	for _, tc := range []struct {
		timer Timer
		want  string
	}{
		{Timer{false, 61, -1}, "847fef"},
		{Timer{false, -1, 29}, "7f81f1"},
		{Timer{false, 16, 45}, "8183ef"},
		{Timer{false, 1440, 1}, "e080fe"},
		{Timer{false, -1, -1}, "7f7fff"},
		{Timer{true, 0, 23*60 + 58}, "80df0d"},
	} {
		a := NewACState()
		tc.timer.apply(a)
		f, err := BuildControlFrame(a)
		if err != nil {
			t.Fatal(err)
		}
		hexEq(t, "timer", f[14:17], tc.want)
		if f[13] != 128|WindAuto || f[11]&16 != byte(b2i(tc.timer.Clock)<<4) {
			t.Fatalf("timer flags %x", f)
		}
		f[10] = 0xc0
		f[36] = makeSum(f[1:], 35)
		st, err := ParseStatusFrame(f)
		if err != nil || st.Timer != tc.timer || st.WindSpeed != WindAuto {
			t.Fatalf("timer %v: %+v %v", tc.timer, st, err)
		}
	}
}

func TestCurveBytes(t *testing.T) {
	a := NewACState()
	SleepCurve{17.5, 18, 19.5, 20, 21, 22, 23, 24.5, 25.5, 29.5}.apply(a)
	f, err := BuildControlFrame(a)
	if err != nil {
		t.Fatal(err)
	}
	hexEq(t, "curve", f[18:28], "01400110325476c8853a")
	SleepCurve{26.5, 27}.apply(a)
	f, err = BuildControlFrame(a)
	if err != nil {
		t.Fatal(err)
	}
	hexEq(t, "short", f[21:28], "a9aaaaaaaa0102")
	SleepCurve(nil).apply(a)
	f, err = BuildControlFrame(a)
	if err != nil {
		t.Fatal(err)
	}
	hexEq(t, "off", f[18:21], "004000")
}

func TestScheduleValidation(t *testing.T) {
	for _, v := range []Timer{{false, 0, -1}, {true, 1440, -1}, {false, -1, 1441}, {false, -2, -1}} {
		if v.Validate() == nil {
			t.Errorf("accepted %v", v)
		}
	}
	for _, v := range []SleepCurve{{16.5}, {30.5}, {math.NaN()}, {26.1}, make(SleepCurve, 11)} {
		if v.Validate() == nil {
			t.Errorf("accepted %v", v)
		}
	}
}
