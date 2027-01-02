package settle

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kykira/ws-order-go/internal/apex"
	"github.com/kykira/ws-order-go/internal/config"
	"github.com/kykira/ws-order-go/internal/logs"
	"github.com/kykira/ws-order-go/internal/orders"
)

func TestPollApexAccountClassifiesWinLoss(t *testing.T) {
	now := time.Date(2026, 10, 31, 13, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	at := func(d time.Duration) time.Time { return now.Add(d) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v3/event/order-history") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("apex-api-key") != "k" || r.Header.Get("apex-signature") == "" || r.Header.Get("apex-timestamp") == "" {
			t.Errorf("missing apex auth headers: %v", r.Header)
		}
		if !strings.Contains(r.URL.RawQuery, "size=100") || !strings.Contains(r.URL.RawQuery, "direction=NEXT") {
			t.Errorf("unexpected query %q", r.URL.RawQuery)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"orders": []map[string]any{
					{
						"id": "w1", "clientOrderId": "cid-w1", "direction": "EVENT_DIRECTION_CALL", "amount": "2.000000000000000000",
						"period": 180, "result": "EVENT_ORDER_RESULT_WIN", "pnl": "1.615732117286163800",
						"status":   "EVENT_ORDER_STATUS_SETTLED",
						"openTime": at(-10 * time.Minute).UnixMilli(), "settleTime": at(-7 * time.Minute).UnixMilli(),
					},
					{
						"id": "l1", "clientOrderId": "cid-l1", "direction": "EVENT_DIRECTION_PUT", "amount": "2.000000000000000000",
						"period": 180, "result": "EVENT_ORDER_RESULT_LOSE", "pnl": "-2.000000000000000000",
						"status":   "EVENT_ORDER_STATUS_SETTLED",
						"openTime": at(-3 * time.Hour).UnixMilli(), "settleTime": at(-3*time.Hour + 180*time.Second).UnixMilli(),
					},
					{ // yesterday: reconciled but excluded from today's stats
						"id": "y1", "clientOrderId": "cid-y1", "direction": "EVENT_DIRECTION_CALL", "amount": "3.000000000000000000",
						"period": 180, "result": "EVENT_ORDER_RESULT_WIN", "pnl": "2.400000000000000000",
						"status":   "EVENT_ORDER_STATUS_SETTLED",
						"openTime": at(-30 * time.Hour).UnixMilli(), "settleTime": at(-30*time.Hour + 180*time.Second).UnixMilli(),
					},
				},
			},
		})
	}))
	defer srv.Close()

	old := apex.OmniBaseURL
	apex.OmniBaseURL = srv.URL
	defer func() { apex.OmniBaseURL = old }()

	tpl := []byte("\x28" + apex.DefaultSitekey + "\x00EVENT_ORDER")
	task := config.TaskConfig{
		ID: "apx1", Name: "apx1", Type: "apex", Enabled: true,
		Auth: map[string]string{
			"apiKey": "k", "apiSecret": "s", "passphrase": "p",
			"l1Sig": "0x" + strings.Repeat("ab", 65), "userId": "1", "accountId": "2",
			"mrr": base64.StdEncoding.EncodeToString(tpl),
		},
	}

	store := orders.NewStore(50)
	add := func(amount string, when time.Time, cid string) int64 {
		id := store.Begin(orders.Record{Account: "apx1", TaskID: "apx1", Amount: amount, Period: "3m", Action: "buy", Symbol: "ETHUSDT"})
		store.Update(id, func(r *orders.Record) { r.Time = when; r.Status = orders.StatusSuccess; r.ClientOrderID = cid })
		return id
	}
	winID := add("2", at(-10*time.Minute), "cid-w1")
	lossID := add("2", at(-3*time.Hour), "cid-l1")
	oldID := add("3", at(-30*time.Hour), "cid-y1")
	// Same amount, 1s apart: the amount+time heuristic could pick this one; the
	// exact clientOrderId match must leave it untouched.
	decoyID := add("2", at(-10*time.Minute+time.Second), "cid-decoy")

	svc := NewService(newTestConfigManager(t, task), logs.NewLogger(20), store)
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.FixedZone("CST", 8*3600))
	stat, err := svc.pollApexAccount(context.Background(), task, start, now)
	if err != nil {
		t.Fatalf("pollApexAccount: %v", err)
	}
	if stat.Orders != 2 || stat.Wins != 1 || stat.Losses != 1 || stat.Pending != 0 {
		t.Fatalf("stat = %+v, want 2 orders / 1 win / 1 loss", stat)
	}
	if math.Abs(stat.Staked-4) > 1e-9 {
		t.Fatalf("staked = %v, want 4", stat.Staked)
	}
	wantPayout := 2 + 1.6157321172861638
	if math.Abs(stat.Payout-wantPayout) > 1e-9 {
		t.Fatalf("payout = %v, want %v", stat.Payout, wantPayout)
	}
	if math.Abs(stat.Net-(wantPayout-4)) > 1e-9 {
		t.Fatalf("net = %v, want %v", stat.Net, wantPayout-4)
	}

	recs := store.List(50)
	byID := map[int64]orders.Record{}
	for _, r := range recs {
		byID[r.ID] = r
	}
	if got := byID[winID]; got.Result != "win" || math.Abs(got.Payout-wantPayout) > 1e-9 || got.SettledAt == nil {
		t.Fatalf("win record = %+v", got)
	}
	if got := byID[lossID]; got.Result != "loss" || got.Payout != 0 || got.SettledAt == nil {
		t.Fatalf("loss record = %+v", got)
	}
	if got := byID[oldID]; got.Result != "win" {
		t.Fatalf("yesterday record should still be reconciled: %+v", got)
	}
	if got := byID[decoyID]; got.Result != "" {
		t.Fatalf("decoy record must not be matched: %+v", got)
	}
}
