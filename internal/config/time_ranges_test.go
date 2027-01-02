package config

import (
	"testing"
	"time"
)

func TestIsTimeAllowed_BoundariesInclusive(t *testing.T) {
	ranges := []TimeRange{{Start: "08:00", End: "10:00"}}

	cases := []struct {
		name string
		now  string
		want bool
	}{
		{name: "before start", now: "07:59", want: false},
		{name: "at start", now: "08:00", want: true},
		{name: "middle", now: "09:15", want: true},
		{name: "at end", now: "10:00", want: true},
		{name: "after end", now: "10:01", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allowed, _, err := IsTimeAllowed(ranges, mustClock(tc.now))
			if err != nil {
				t.Fatalf("IsTimeAllowed returned error: %v", err)
			}
			if allowed != tc.want {
				t.Fatalf("allowed=%v want=%v", allowed, tc.want)
			}
		})
	}
}

func TestIsTimeAllowed_CrossMidnight(t *testing.T) {
	ranges := []TimeRange{{Start: "22:00", End: "06:00"}}

	cases := []struct {
		name string
		now  string
		want bool
	}{
		{name: "before evening start", now: "21:59", want: false},
		{name: "at evening start", now: "22:00", want: true},
		{name: "before midnight", now: "23:30", want: true},
		{name: "after midnight", now: "02:30", want: true},
		{name: "at morning end", now: "06:00", want: true},
		{name: "after morning end", now: "06:01", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allowed, _, err := IsTimeAllowed(ranges, mustClock(tc.now))
			if err != nil {
				t.Fatalf("IsTimeAllowed returned error: %v", err)
			}
			if allowed != tc.want {
				t.Fatalf("allowed=%v want=%v", allowed, tc.want)
			}
		})
	}
}

func TestIsTimeAllowed_EmptyRangesAllowAll(t *testing.T) {
	allowed, matched, err := IsTimeAllowed(nil, mustClock("13:45"))
	if err != nil {
		t.Fatalf("IsTimeAllowed returned error: %v", err)
	}
	if !allowed {
		t.Fatalf("expected empty ranges to allow all")
	}
	if matched != "all-day" {
		t.Fatalf("matched=%q want all-day", matched)
	}
}

func TestIsTimeAllowed_MultipleRanges(t *testing.T) {
	ranges := []TimeRange{
		{Start: "08:00", End: "09:00"},
		{Start: "13:00", End: "14:00"},
		{Start: "22:00", End: "23:00"},
	}

	cases := []struct {
		now  string
		want bool
	}{
		{now: "08:30", want: true},
		{now: "12:59", want: false},
		{now: "13:15", want: true},
		{now: "21:30", want: false},
		{now: "22:30", want: true},
	}

	for _, tc := range cases {
		allowed, _, err := IsTimeAllowed(ranges, mustClock(tc.now))
		if err != nil {
			t.Fatalf("IsTimeAllowed returned error: %v", err)
		}
		if allowed != tc.want {
			t.Fatalf("now=%s allowed=%v want=%v", tc.now, allowed, tc.want)
		}
	}
}

func TestPrepareTasks_AllowsOverlappingRanges(t *testing.T) {
	tasks := []TaskConfig{{
		ID:   "task-1",
		Name: "Task 1",
		TimeRanges: []TimeRange{
			{Start: "08:00", End: "10:00"},
			{Start: "09:00", End: "11:00"},
		},
	}}

	if err := PrepareTasks(tasks); err != nil {
		t.Fatalf("expected overlapping ranges to be allowed, got %v", err)
	}
}

func TestPrepareTasks_AllowsCrossMidnight(t *testing.T) {
	tasks := []TaskConfig{{
		ID:   "task-1",
		Name: "Task 1",
		TimeRanges: []TimeRange{
			{Start: "22:00", End: "06:00"},
			{Start: "12:00", End: "13:00"},
		},
	}}

	if err := PrepareTasks(tasks); err != nil {
		t.Fatalf("expected cross-midnight ranges to be allowed, got %v", err)
	}
}

func TestPrepareTasks_RejectsNonHalfHourRanges(t *testing.T) {
	tasks := []TaskConfig{{
		ID:   "task-1",
		Name: "Task 1",
		TimeRanges: []TimeRange{
			{Start: "08:15", End: "10:00"},
		},
	}}

	if err := PrepareTasks(tasks); err == nil {
		t.Fatalf("expected non-half-hour ranges to be rejected")
	}
}

func TestPrepareTasks_AllowsHalfHourBoundaries(t *testing.T) {
	tasks := []TaskConfig{{
		ID:   "task-1",
		Name: "Task 1",
		TimeRanges: []TimeRange{
			{Start: "08:30", End: "10:00"},
			{Start: "13:00", End: "14:30"},
		},
	}}

	if err := PrepareTasks(tasks); err != nil {
		t.Fatalf("expected half-hour ranges to be allowed, got %v", err)
	}
}

func mustClock(value string) time.Time {
	t, err := time.Parse("15:04", value)
	if err != nil {
		panic(err)
	}
	return t
}

func TestIsTimeDisabled_BoundariesAndCrossMidnight(t *testing.T) {
	ranges := []TimeRange{
		{Start: "07:55", End: "08:05"},
		{Start: "22:30", End: "06:15"},
	}

	cases := []struct {
		now  string
		want bool
	}{
		{now: "07:54", want: false},
		{now: "07:55", want: true},
		{now: "08:00", want: true},
		{now: "08:05", want: true},
		{now: "08:06", want: false},
		{now: "22:29", want: false},
		{now: "22:30", want: true},
		{now: "23:59", want: true},
		{now: "03:10", want: true},
		{now: "06:15", want: true},
		{now: "06:16", want: false},
	}

	for _, tc := range cases {
		disabled, _, err := IsTimeDisabled(ranges, mustClock(tc.now))
		if err != nil {
			t.Fatalf("IsTimeDisabled(%s) returned error: %v", tc.now, err)
		}
		if disabled != tc.want {
			t.Fatalf("now=%s disabled=%v want=%v", tc.now, disabled, tc.want)
		}
	}
}

func TestIsTimeDisabled_EmptyRangesNeverDisable(t *testing.T) {
	disabled, matched, err := IsTimeDisabled(nil, mustClock("12:00"))
	if err != nil {
		t.Fatalf("IsTimeDisabled returned error: %v", err)
	}
	if disabled || matched != "" {
		t.Fatalf("got disabled=%v matched=%q, want false/empty", disabled, matched)
	}
}

func TestPrepareStrategies_ValidatesDisabledTimeRanges(t *testing.T) {
	okStrategies := []StrategyConfig{{
		ID:      "eth-30m-v8",
		Enabled: true,
		DisabledTimeRanges: []TimeRange{
			{Start: "7:55", End: "8:05"},
			{Start: "22:00", End: "06:00"},
		},
	}}
	if err := PrepareStrategies(okStrategies); err != nil {
		t.Fatalf("PrepareStrategies valid ranges failed: %v", err)
	}
	if okStrategies[0].DisabledTimeRanges[0].Start != "07:55" || okStrategies[0].DisabledTimeRanges[0].End != "08:05" {
		t.Fatalf("expected canonical HH:MM, got %+v", okStrategies[0].DisabledTimeRanges[0])
	}

	badSame := []StrategyConfig{{
		ID:                 "bad-same",
		DisabledTimeRanges: []TimeRange{{Start: "08:00", End: "08:00"}},
	}}
	if err := PrepareStrategies(badSame); err == nil {
		t.Fatalf("expected equal start/end to fail")
	}

	badFmt := []StrategyConfig{{
		ID:                 "bad-fmt",
		DisabledTimeRanges: []TimeRange{{Start: "25:00", End: "08:00"}},
	}}
	if err := PrepareStrategies(badFmt); err == nil {
		t.Fatalf("expected invalid clock to fail")
	}
}

func TestStrategyDirectionFlagsRoundTrip(t *testing.T) {
	cfgPath := t.TempDir() + "/config.json"
	mgr, err := LoadManager(cfgPath)
	if err != nil {
		t.Fatalf("LoadManager: %v", err)
	}
	err = mgr.Update(func(c *Config) {
		c.Strategies = []StrategyConfig{
			{ID: "st-long-off", Name: "st-long-off", Enabled: true, DisableLong: true},
			{ID: "st-short-off", Name: "st-short-off", Enabled: true, DisableShort: true},
		}
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	reloaded, err := LoadManager(cfgPath)
	if err != nil {
		t.Fatalf("reload LoadManager: %v", err)
	}
	got := reloaded.Get().Strategies
	if len(got) != 2 || !got[0].DisableLong || got[0].DisableShort || got[1].DisableLong || !got[1].DisableShort {
		t.Fatalf("unexpected direction flags after reload: %+v", got)
	}
}
