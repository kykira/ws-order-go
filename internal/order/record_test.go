package order

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kykira/ws-order-go/internal/logs"
	"github.com/kykira/ws-order-go/internal/orders"
)

func newRecordingClient() (*Client, *orders.Store) {
	store := orders.NewStore(50)
	c := NewClient(logs.NewLogger(50))
	c.SetRecorder(store)
	return c, store
}

func TestPlaceOrderRecordsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"errno":"200","msg":"success"}`))
	}))
	defer srv.Close()

	c, store := newRecordingClient()
	withURLOverride(t, "turboflow", srv.URL)

	err := c.PlaceOrder(context.Background(), turboflowTask(), PlaceOrderRequest{
		Amount: "7", Action: "buy", Symbol: "BTCUSDT", Period: "5m", Strategy: "st-1",
	})
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}

	list := store.List(10)
	if len(list) != 1 {
		t.Fatalf("records = %d, want 1", len(list))
	}
	rec := list[0]
	if rec.Status != orders.StatusSuccess {
		t.Fatalf("status = %q, want success", rec.Status)
	}
	if rec.Account != "tf-regression" || rec.Platform != "turboflow" {
		t.Fatalf("account/platform = %q/%q", rec.Account, rec.Platform)
	}
	if rec.Strategy != "st-1" || rec.Action != "buy" || rec.Symbol != "BTCUSDT" || rec.Period != "5m" {
		t.Fatalf("metadata = %+v", rec)
	}
	if rec.Amount != "7" {
		t.Fatalf("amount = %q, want 7", rec.Amount)
	}
	if rec.HTTPStatus != 200 || rec.Attempts != 1 {
		t.Fatalf("httpStatus/attempts = %d/%d, want 200/1", rec.HTTPStatus, rec.Attempts)
	}
	if rec.Source != "" || rec.Error != "" {
		t.Fatalf("source/error = %q/%q, want empty", rec.Source, rec.Error)
	}
}

func TestPlaceOrderRecordsFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"code":500,"message":"持仓上限","success":false}`))
	}))
	defer srv.Close()

	c, store := newRecordingClient()
	withURLOverride(t, "turboflow", srv.URL)

	err := c.PlaceOrder(context.Background(), turboflowTask(), PlaceOrderRequest{
		Amount: "7", Action: "sell", Symbol: "ETHUSDT", Period: "30m", Strategy: "st-2",
	})
	if err == nil {
		t.Fatal("PlaceOrder = nil, want a business error")
	}

	rec := store.List(1)[0]
	if rec.Status != orders.StatusFailed {
		t.Fatalf("status = %q, want failed", rec.Status)
	}
	if rec.Code != "500" || rec.Message != "持仓上限" {
		t.Fatalf("code/message = %q/%q", rec.Code, rec.Message)
	}
	if rec.Error == "" {
		t.Fatal("error was not recorded")
	}
	if rec.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", rec.Attempts)
	}
}

// A retryable rejection followed by success must produce one record with two
// attempts and the caller-supplied source (fallback).
func TestPlaceOrderRecordsRetryAndSource(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if atomic.AddInt32(&calls, 1) == 1 {
			_, _ = w.Write([]byte(`{"errno":"1021110","msg":"too frequent"}`))
			return
		}
		_, _ = w.Write([]byte(`{"errno":"200","msg":"success"}`))
	}))
	defer srv.Close()

	c, store := newRecordingClient()
	withURLOverride(t, "turboflow", srv.URL)

	err := c.PlaceOrder(context.Background(), turboflowTask(), PlaceOrderRequest{
		Amount: "7", Action: "buy", Symbol: "BTCUSDT", Period: "5m", Strategy: "st-1",
		Source: "fallback",
	})
	if err != nil {
		t.Fatalf("PlaceOrder: %v", err)
	}

	rec := store.List(1)[0]
	if rec.Status != orders.StatusSuccess {
		t.Fatalf("status = %q, want success", rec.Status)
	}
	if rec.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", rec.Attempts)
	}
	if rec.Source != "fallback" {
		t.Fatalf("source = %q, want fallback", rec.Source)
	}
}

// Binance 93420018 must not retry: it returns ErrOrderLimitReached immediately
// so the processor can loop through the other accounts.
func TestBinanceOrderLimitFallsBackImmediately(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`{"code":"93420018","message":"Open order number has reached maximum limit.","success":false}`))
	}))
	defer srv.Close()

	c, store := newRecordingClient()
	withURLOverride(t, "binance", srv.URL)

	err := c.PlaceOrder(context.Background(), binanceTask(), PlaceOrderRequest{
		Amount: "125", Action: "buy", Symbol: "ETHUSDT", Period: "30m", Strategy: "st-1",
	})
	if !errors.Is(err, ErrOrderLimitReached) {
		t.Fatalf("err = %v, want ErrOrderLimitReached", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("requests = %d, want 1 (no retry)", got)
	}
	rec := store.List(1)[0]
	if rec.Status != orders.StatusFailed || rec.Attempts != 1 {
		t.Fatalf("record = %+v", rec)
	}
}

// Binance 93420001 ("Symbol not supported.") must not retry: it returns
// ErrSymbolNotSupported immediately so the processor falls back to the next account.
func TestBinanceSymbolNotSupportedFallsBackImmediately(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`{"code":"93420001","message":"Symbol not supported.","data":null,"success":false}`))
	}))
	defer srv.Close()

	c, store := newRecordingClient()
	withURLOverride(t, "binance", srv.URL)

	err := c.PlaceOrder(context.Background(), binanceTask(), PlaceOrderRequest{
		Amount: "75", Action: "buy", Symbol: "ETHUSDT", Period: "30m", Strategy: "eth-30m-v8",
	})
	if !errors.Is(err, ErrSymbolNotSupported) {
		t.Fatalf("err = %v, want ErrSymbolNotSupported", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("requests = %d, want 1 (no retry)", got)
	}
	rec := store.List(1)[0]
	if rec.Status != orders.StatusFailed || rec.Attempts != 1 || rec.Code != "93420001" {
		t.Fatalf("record = %+v", rec)
	}
}

// Binance 93420032 ("Market suspended.") must not retry: it returns
// ErrMarketSuspended immediately so the processor falls back to the next account.
func TestBinanceMarketSuspendedFallsBackImmediately(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		atomic.AddInt32(&calls, 1)
		_, _ = w.Write([]byte(`{"code":"93420032","message":"Market suspended.","data":null,"success":false}`))
	}))
	defer srv.Close()

	c, store := newRecordingClient()
	withURLOverride(t, "binance", srv.URL)

	err := c.PlaceOrder(context.Background(), binanceTask(), PlaceOrderRequest{
		Amount: "75", Action: "buy", Symbol: "ETHUSDT", Period: "30m", Strategy: "eth-30m-v8",
	})
	if !errors.Is(err, ErrMarketSuspended) {
		t.Fatalf("err = %v, want ErrMarketSuspended", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("requests = %d, want 1 (no retry)", got)
	}
	rec := store.List(1)[0]
	if rec.Status != orders.StatusFailed || rec.Attempts != 1 || rec.Code != "93420032" {
		t.Fatalf("record = %+v", rec)
	}
}

// Two concurrent TurboFlow orders for the same account must be spaced by the
// 2s submit interval so the exchange does not reject one with 1021110.
func TestTurboflowSubmitInterval(t *testing.T) {
	var mu sync.Mutex
	var times []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"errno":"200","msg":"success"}`))
	}))
	defer srv.Close()

	c, _ := newRecordingClient()
	withURLOverride(t, "turboflow", srv.URL)
	task := turboflowTask()

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.PlaceOrder(context.Background(), task, PlaceOrderRequest{
				Amount: "1", Action: "buy", Symbol: "BTCUSDT", Period: "5m", Strategy: "s",
			})
		}()
	}
	wg.Wait()

	if len(times) != 2 {
		t.Fatalf("requests = %d, want 2", len(times))
	}
	d := times[0].Sub(times[1])
	if d < 0 {
		d = -d
	}
	if d < 1900*time.Millisecond {
		t.Fatalf("submission gap = %v, want >= ~2s", d)
	}
}
