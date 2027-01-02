package signals

import (
	"testing"
	"time"

	"github.com/kykira/ws-order-go/internal/config"
	"github.com/kykira/ws-order-go/internal/logs"
	"github.com/kykira/ws-order-go/internal/order"
	"github.com/kykira/ws-order-go/internal/orders"
)

func TestDispatchRandomPicksOne(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/config.json"

	cfg := config.Config{
		Server:   config.ServerConfig{Port: 0},
		Dispatch: "random",
		Tasks: []config.TaskConfig{
			{ID: "a1", Name: "Account-A", Enabled: true},
			{ID: "a2", Name: "Account-B", Enabled: true},
			{ID: "a3", Name: "Account-C", Enabled: true},
		},
	}
	mgr, err := config.LoadManager(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.Update(func(c *config.Config) { *c = cfg })

	logger := logs.NewLogger(100)
	orderClient := order.NewClient(logger)
	proc := NewProcessor(mgr, logger, orderClient)

	sig := Signal{Action: "buy", Symbol: "BTCUSDT", OrderID: 1}
	_ = proc.Handle("test", sig, false)

	found := false
	for _, e := range logger.Entries() {
		if e.Level == "INFO" && e.Source == "signal" {
			t.Logf("[%s] %s", e.Level, e.Message)
			found = true
		}
	}
	if !found {
		t.Error("no signal log entries — dispatch failed")
	}
}

func TestDispatchAllExecutesAll(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/config.json"

	cfg := config.Config{
		Server:   config.ServerConfig{Port: 0},
		Dispatch: "all",
		Tasks: []config.TaskConfig{
			{ID: "a1", Name: "Account-A", Enabled: true},
			{ID: "a2", Name: "Account-B", Enabled: true},
		},
	}
	mgr, err := config.LoadManager(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.Update(func(c *config.Config) { *c = cfg })

	logger := logs.NewLogger(100)
	orderClient := order.NewClient(logger)
	proc := NewProcessor(mgr, logger, orderClient)

	sig := Signal{Action: "sell", Symbol: "ETHUSDT", OrderID: 2}
	_ = proc.Handle("test", sig, false)

	signalCount := 0
	for _, e := range logger.Entries() {
		if e.Level == "INFO" && e.Source == "signal" {
			t.Logf("[%s] %s", e.Level, e.Message)
			signalCount++
		}
	}
	if signalCount < 2 {
		t.Errorf("expected >=2 signal log lines for all dispatch, got %d", signalCount)
	}
}

func TestDispatchDefaultToRoundRobin(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/config.json"

	mgr, err := config.LoadManager(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	got := mgr.Get().Dispatch
	if got != "round-robin" {
		t.Errorf("dispatch should default to 'round-robin', got %q", got)
	} else {
		t.Logf("default dispatch = %q ✓", got)
	}
}

func TestDispatchRoundRobinOrder(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/config.json"

	cfg := config.Config{
		Server:   config.ServerConfig{Port: 0},
		Dispatch: "round-robin",
		Tasks: []config.TaskConfig{
			{ID: "a1", Name: "Account-A", Enabled: true},
			{ID: "a2", Name: "Account-B", Enabled: true},
		},
	}
	mgr, err := config.LoadManager(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.Update(func(c *config.Config) { *c = cfg })

	logger := logs.NewLogger(100)
	orderClient := order.NewClient(logger)
	proc := NewProcessor(mgr, logger, orderClient)

	sig := Signal{Action: "buy", Symbol: "BTCUSDT", OrderID: 1}
	_ = proc.Handle("test", sig, false)

	foundA := false
	for _, e := range logger.Entries() {
		t.Logf("[%s] %s", e.Level, e.Message)
		if e.Source == "signal" && contains(e.Message, "account=[Account-A]") {
			foundA = true
		}
	}
	if !foundA {
		t.Error("first signal should go to Account-A")
	}
}

func TestStrategyGroupAllDispatch(t *testing.T) {
	dir := t.TempDir()
	cfgPath := dir + "/config.json"

	cfg := config.Config{
		Server: config.ServerConfig{Port: 0},
		Tasks: []config.TaskConfig{
			{ID: "a1", Name: "A1", Enabled: true},
			{ID: "a2", Name: "A2", Enabled: true},
		},
		Strategies: []config.StrategyConfig{
			{
				ID: "st-1", Name: "eth-30m", Enabled: true,
				Groups: []config.StrategyGroupConfig{
					{ID: "g1", Name: "G1", Enabled: true, Dispatch: "all", AccountIDs: []string{"a1", "a2"}},
				},
			},
		},
	}
	mgr, err := config.LoadManager(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = mgr.Update(func(c *config.Config) { *c = cfg })

	logger := logs.NewLogger(100)
	orderClient := order.NewClient(logger)
	proc := NewProcessor(mgr, logger, orderClient)

	sig := Signal{Action: "buy", Symbol: "ETHUSDT", Strategy: "st-1", Period: "30m"}
	_ = proc.Handle("test", sig, false)

	count := 0
	for _, e := range logger.Entries() {
		if e.Source == "signal" && contains(e.Message, "source=test") {
			count++
		}
	}
	if count != 2 {
		t.Errorf("expected 2 executed accounts in all group, got %d", count)
	}
}

type fakeBalanceProvider map[string]float64

func (f fakeBalanceProvider) GetFuturesBalances() map[string]float64 { return f }

func TestBinanceBalanceWeights(t *testing.T) {
	proc := &Processor{balanceProvider: fakeBalanceProvider{
		"a1": 100,
		"a2": 400,
	}}
	tasks := []config.TaskConfig{
		{ID: "a1", Type: "binance"},
		{ID: "a2", Type: "binance"},
		{ID: "tf", Type: "turboflow"},
	}

	weights := proc.weightsForTasks(tasks)
	if weights[0] <= weights[1] {
		t.Fatalf("lower balance should have higher weight: a1=%v a2=%v", weights[0], weights[1])
	}
	if weights[0]/weights[1] > 3 {
		t.Fatalf("weight ratio exceeds 3:1: a1=%v a2=%v", weights[0], weights[1])
	}
	if weights[2] != 1 {
		t.Fatalf("non-binance weight = %v, want 1", weights[2])
	}

	// Extreme gap: 1U vs 10000U must still cap at 3:1.
	proc.balanceProvider = fakeBalanceProvider{"a1": 1, "a2": 10000}
	weights = proc.weightsForTasks(tasks[:2])
	if weights[0]/weights[1] > 3 || weights[0] <= weights[1] || weights[1] != 1 {
		t.Fatalf("expected capped weights near 3/1 for extreme balance gap, got %v/%v", weights[0], weights[1])
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchStr(s, substr)
}

func searchStr(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestPreferIdleBinanceTasks(t *testing.T) {
	store := orders.NewStore(50)
	now := time.Now()
	fill := func(taskID string, n int) {
		for i := 0; i < n; i++ {
			id := store.Begin(orders.Record{TaskID: taskID, Account: taskID, Period: "30m"})
			store.Update(id, func(r *orders.Record) {
				r.Time = now.Add(-time.Minute)
				r.Status = orders.StatusSuccess
			})
		}
	}
	fill("bn-full", 5)
	fill("bn-idle", 2)

	logger := logs.NewLogger(10)
	client := order.NewClient(logger)
	client.SetRecorder(store)
	proc := NewProcessor(nil, logger, client)

	tasks := []config.TaskConfig{
		{ID: "bn-full", Name: "full", Type: "binance"},
		{ID: "bn-idle", Name: "idle", Type: "binance"},
		{ID: "tf", Name: "tf", Type: "turboflow"},
	}

	got := proc.preferIdleBinanceTasks(tasks)
	if len(got) != 2 || got[0].ID != "bn-idle" || got[1].ID != "tf" {
		t.Fatalf("candidates = %+v, want [bn-idle tf]", got)
	}

	// All Binance accounts full: keep the original list so an exchange error
	// still triggers fallback instead of pre-filtering every account away.
	fill("bn-idle", 3)
	if got := proc.preferIdleBinanceTasks(tasks); len(got) != 3 {
		t.Fatalf("all-full candidates = %d, want 3", len(got))
	}
}

func TestIsFallbackErrorIncludesSymbolNotSupported(t *testing.T) {
	if !isFallbackError(order.ErrSymbolNotSupported) {
		t.Fatal("ErrSymbolNotSupported should trigger fallback")
	}
	if !isFallbackError(order.ErrMarketSuspended) {
		t.Fatal("ErrMarketSuspended should trigger fallback")
	}
	if !isSkipAccountFallbackError(order.ErrMarketSuspended) {
		t.Fatal("ErrMarketSuspended should skip account in fallback")
	}
}

func TestStrategyDisabledTimeRangesBlocksDownstream(t *testing.T) {
	logger := logs.NewLogger(50)
	proc := NewProcessor(nil, logger, nil)
	fixedTime, _ := time.Parse("15:04", "23:15")
	proc.nowFunc = func() time.Time { return fixedTime }

	cfg := config.Config{
		Tasks: []config.TaskConfig{
			{ID: "acc-1", Name: "BN-1", Type: "binance", Enabled: true},
		},
		Strategies: []config.StrategyConfig{
			{
				ID:      "eth-30m-v8",
				Name:    "eth-30m-v8",
				Enabled: true,
				DisabledTimeRanges: []config.TimeRange{
					{Start: "22:00", End: "06:00"},
				},
				Groups: []config.StrategyGroupConfig{
					{
						ID:       "g1",
						Name:     "G1",
						Enabled:  true,
						Dispatch: "round-robin",
						Accounts: []config.StrategyGroupAccountConfig{
							{AccountID: "acc-1", Amount: "50"},
						},
					},
				},
			},
		},
	}

	// If dispatchGroup ran with proc.order == nil, executeTaskWithFallback would
	// panic when calling PlaceOrder. Completing cleanly proves downstream
	// execution was blocked by DisabledTimeRanges.
	proc.handleStrategySignal("upstream", Signal{
		Action:   "buy",
		Symbol:   "ETHUSDT",
		Strategy: "eth-30m-v8",
		Period:   "30m",
	}, cfg, "buy", "", "", false)
	proc.WaitOrders(500 * time.Millisecond)

	entries := logger.Entries()
	found := false
	for _, e := range entries {
		if contains(e.Message, "ignored by disabled time range") && contains(e.Message, "22:00-06:00") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected disabled time range log entry, got %+v", entries)
	}
}

func TestStrategyDisableLongAndShortBlocksDownstream(t *testing.T) {
	cases := []struct {
		name         string
		disableLong  bool
		disableShort bool
		action       string
		wantLog      string
	}{
		{name: "disableLong blocks buy", disableLong: true, action: "buy", wantLog: "ignored by disableLong"},
		{name: "disableLong blocks long", disableLong: true, action: "long", wantLog: "ignored by disableLong"},
		{name: "disableShort blocks sell", disableShort: true, action: "sell", wantLog: "ignored by disableShort"},
		{name: "disableShort blocks short", disableShort: true, action: "short", wantLog: "ignored by disableShort"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger := logs.NewLogger(50)
			proc := NewProcessor(nil, logger, nil)

			cfg := config.Config{
				Tasks: []config.TaskConfig{
					{ID: "acc-1", Name: "BN-1", Type: "binance", Enabled: true},
				},
				Strategies: []config.StrategyConfig{
					{
						ID:           "eth-30m-v8",
						Name:         "eth-30m-v8",
						Enabled:      true,
						DisableLong:  tc.disableLong,
						DisableShort: tc.disableShort,
						Groups: []config.StrategyGroupConfig{
							{
								ID:       "g1",
								Name:     "G1",
								Enabled:  true,
								Dispatch: "round-robin",
								Accounts: []config.StrategyGroupAccountConfig{
									{AccountID: "acc-1", Amount: "50"},
								},
							},
						},
					},
				},
			}

			// proc.order == nil would panic if dispatchGroup executed an order.
			proc.handleStrategySignal("upstream", Signal{
				Action:   tc.action,
				Symbol:   "ETHUSDT",
				Strategy: "eth-30m-v8",
				Period:   "30m",
			}, cfg, tc.action, "", "", false)
			proc.WaitOrders(500 * time.Millisecond)

			found := false
			for _, e := range logger.Entries() {
				if contains(e.Message, tc.wantLog) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected log containing %q, got %+v", tc.wantLog, logger.Entries())
			}
		})
	}
}
