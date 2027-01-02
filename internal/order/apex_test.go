package order

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kykira/ws-order-go/internal/apex"
	"github.com/kykira/ws-order-go/internal/config"
	"github.com/kykira/ws-order-go/internal/logs"
	"github.com/kykira/ws-order-go/internal/orders"
)

type stubApexSigner struct {
	mu sync.Mutex
	n  int
}

func (s *stubApexSigner) Sign(l1Sig, preimage string) (string, error) {
	s.mu.Lock()
	s.n++
	s.mu.Unlock()
	if !strings.HasPrefix(l1Sig, "0x") {
		return "", errors.New("bad l1Sig")
	}
	return "0x" + strings.Repeat("22", 64), nil
}

func apexTestTask() config.TaskConfig {
	tpl := []byte("\x28" + apex.DefaultSitekey + "\x00EVENT_ORDER")
	return config.TaskConfig{
		ID:   "apex-regression",
		Name: "apex-regression",
		Type: "apex",
		Auth: map[string]string{
			"apiKey":     "test-key",
			"apiSecret":  "dummy-secret",
			"passphrase": "test-pass",
			"l1Sig":      "0x" + strings.Repeat("ab", 65),
			"userId":     "2383348966357221376",
			"accountId":  "927010546055643239",
			"address":    "0x6579043A7d4867A4d158240f7Ff076Cba9B02BE7",
			"deviceId":   "device-1",
			"orderMode":  "EVENT_ORDER_MODE_CASH",
			"mrr":        base64.StdEncoding.EncodeToString(tpl),
		},
		Symbols: map[string]map[string]string{
			"ETHUSDT": {"contractId": "11"},
		},
	}
}

type capturedApexOrder struct {
	headers map[string]string
	form    url.Values
}

func withApexServers(t *testing.T, orderHandler func(call int, w http.ResponseWriter, r *http.Request)) (*int32, *int32, *[]capturedApexOrder) {
	t.Helper()
	var orderCalls, mrrCalls int32
	var mu sync.Mutex
	var captured []capturedApexOrder

	omni := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/time":
			_, _ = io.WriteString(w, `{"data":{"time":1798864520000},"timeCost":1}`)
		case strings.HasSuffix(r.URL.Path, "/api/v3/event/create-order"):
			n := int(atomic.AddInt32(&orderCalls, 1))
			_ = r.ParseForm()
			mu.Lock()
			captured = append(captured, capturedApexOrder{
				headers: map[string]string{
					"platform":        r.Header.Get("platform"),
					"apex-api-key":    r.Header.Get("apex-api-key"),
					"apex-passphrase": r.Header.Get("apex-passphrase"),
					"apex-signature":  r.Header.Get("apex-signature"),
					"apex-timestamp":  r.Header.Get("apex-timestamp"),
					"user-agent":      r.Header.Get("user-agent"),
					"content-type":    r.Header.Get("content-type"),
				},
				form: url.Values(r.Form),
			})
			mu.Unlock()
			orderHandler(n, w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(omni.Close)

	mrr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&mrrCalls, 1)
		// >= 1000-char base64url run, different on every call
		tok := strings.Repeat("Qw9_-", 240) + "c" + strings.Repeat("x", int(n))
		_, _ = w.Write([]byte("\x00" + tok + "\x00_GRECAPTCHA_KC"))
	}))
	t.Cleanup(mrr.Close)

	prevBase, prevMrr := apex.OmniBaseURL, apex.MrrURL
	apex.OmniBaseURL = omni.URL
	apex.MrrURL = mrr.URL
	t.Cleanup(func() { apex.OmniBaseURL, apex.MrrURL = prevBase, prevMrr })

	return &orderCalls, &mrrCalls, &captured
}

func TestPlaceOrderApexSuccess(t *testing.T) {
	orderCalls, mrrCalls, captured := withApexServers(t, func(call int, w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"order":{"id":"927064728662966375","status":"EVENT_ORDER_STATUS_OPEN"}},"timeCost":1}`)
	})

	c := newTestClient()
	c.SetApexSigner(&stubApexSigner{})
	store := orders.NewStore(10)
	c.SetRecorder(store)

	task := apexTestTask()
	err := c.PlaceOrder(context.Background(), task, PlaceOrderRequest{
		Amount: "2", Action: "buy", Symbol: "ETHUSDT", Period: "3m",
	})
	if err != nil {
		t.Fatalf("PlaceOrder apex error: %v", err)
	}
	if *orderCalls != 1 || *mrrCalls != 1 {
		t.Fatalf("orderCalls=%d mrrCalls=%d, want 1/1", *orderCalls, *mrrCalls)
	}

	recs := store.List(10)
	if len(recs) != 1 || recs[0].Status != orders.StatusSuccess || recs[0].Attempts != 1 {
		t.Fatalf("record = %+v", recs)
	}

	capt := (*captured)[0]
	if capt.headers["platform"] != "app_ios" || capt.headers["apex-api-key"] != "test-key" ||
		capt.headers["apex-passphrase"] != "test-pass" || capt.headers["user-agent"] != "App/3.74.1 ios (iPhone iOS 27.3)" {
		t.Fatalf("unexpected headers: %v", capt.headers)
	}
	if capt.headers["apex-timestamp"] != "1798864520000" {
		t.Fatalf("apex-timestamp = %q, want server time 1798864520000", capt.headers["apex-timestamp"])
	}
	f := capt.form
	if f.Get("amount") != "2" || f.Get("contractId") != "11" || f.Get("period") != "180" ||
		f.Get("direction") != apex.DirectionCall || f.Get("orderMode") != apex.OrderModeCash {
		t.Fatalf("unexpected form: %v", f)
	}
	if !strings.HasPrefix(f.Get("clientOrderId"), "apexomni-927010546055643239-") {
		t.Fatalf("clientOrderId = %q", f.Get("clientOrderId"))
	}
	if !strings.HasPrefix(f.Get("captchaToken"), "google,"+apex.DefaultSitekey+",") {
		t.Fatalf("captchaToken = %q", f.Get("captchaToken"))
	}
	if f.Get("signature") != "0x"+strings.Repeat("22", 64) {
		t.Fatalf("signature = %q", f.Get("signature"))
	}

	// The HMAC header must match a recomputation from the decoded form values
	// (the wire body is percent-encoded, the HMAC covers raw values).
	params := make([]apex.Param, 0, len(f))
	for k := range f {
		params = append(params, apex.Param{Key: k, Value: f.Get(k)})
	}
	want := apex.SignHMAC(1798864520000, "POST", apex.OrderPath, params, "dummy-secret")
	if capt.headers["apex-signature"] != want {
		t.Fatalf("apex-signature = %q, want %q", capt.headers["apex-signature"], want)
	}
}

func TestPlaceOrderApexRetriesOnRiskControl(t *testing.T) {
	orderCalls, mrrCalls, captured := withApexServers(t, func(call int, w http.ResponseWriter, r *http.Request) {
		if call == 1 {
			_, _ = io.WriteString(w, `{"code":7,"msg":"Trading is need captcha_token by risk control.","key":"RISK_NEED_CAPTCHA_TOKEN","timeCost":1}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"order":{"id":"927064728662966376"}},"timeCost":1}`)
	})

	c := newTestClient()
	c.SetApexSigner(&stubApexSigner{})
	store := orders.NewStore(10)
	c.SetRecorder(store)

	if err := c.PlaceOrder(context.Background(), apexTestTask(), PlaceOrderRequest{
		Amount: "2", Action: "sell", Symbol: "ETHUSDT", Period: "3m",
	}); err != nil {
		t.Fatalf("PlaceOrder apex error: %v", err)
	}
	if *orderCalls != 2 || *mrrCalls != 2 {
		t.Fatalf("orderCalls=%d mrrCalls=%d, want 2/2 (fresh captcha token per attempt)", *orderCalls, *mrrCalls)
	}
	c1, c2 := (*captured)[0], (*captured)[1]
	if c1.form.Get("clientOrderId") == c2.form.Get("clientOrderId") {
		t.Fatalf("retry reused clientOrderId %q", c1.form.Get("clientOrderId"))
	}
	if c1.form.Get("captchaToken") == c2.form.Get("captchaToken") {
		t.Fatalf("retry reused captchaToken")
	}
	if c2.form.Get("direction") != apex.DirectionPut {
		t.Fatalf("sell direction = %q, want PUT", c2.form.Get("direction"))
	}
	recs := store.List(10)
	if len(recs) != 1 || recs[0].Status != orders.StatusSuccess || recs[0].Attempts != 2 {
		t.Fatalf("record = %+v", recs)
	}
}

func TestPlaceOrderApexMissingSymbolMapping(t *testing.T) {
	orderCalls, mrrCalls, _ := withApexServers(t, func(call int, w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"order":{"id":"1"}}}`)
	})
	c := newTestClient()
	c.SetApexSigner(&stubApexSigner{})
	task := apexTestTask()
	delete(task.Symbols, "ETHUSDT")

	err := c.PlaceOrder(context.Background(), task, PlaceOrderRequest{
		Amount: "2", Action: "buy", Symbol: "ETHUSDT", Period: "3m",
	})
	if !errors.Is(err, ErrSymbolNotSupported) {
		t.Fatalf("err = %v, want ErrSymbolNotSupported", err)
	}
	if *orderCalls != 0 || *mrrCalls != 0 {
		t.Fatalf("must not send anything: orderCalls=%d mrrCalls=%d", *orderCalls, *mrrCalls)
	}
}

func TestPlaceOrderApexExhaustedRiskIsAccountUnavailable(t *testing.T) {
	orderCalls, mrrCalls, _ := withApexServers(t, func(call int, w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"code":7,"msg":"Trading is need captcha_token by risk control.","key":"RISK_NEED_CAPTCHA_TOKEN"}`)
	})
	c := newTestClient()
	c.SetApexSigner(&stubApexSigner{})
	err := c.PlaceOrder(context.Background(), apexTestTask(), PlaceOrderRequest{
		Amount: "2", Action: "buy", Symbol: "ETHUSDT", Period: "3m",
	})
	if !errors.Is(err, ErrAccountUnavailable) {
		t.Fatalf("err = %v, want ErrAccountUnavailable", err)
	}
	if int(*orderCalls) != apexMaxAttempts || int(*mrrCalls) != apexMaxAttempts {
		t.Fatalf("orderCalls=%d mrrCalls=%d, want %d", *orderCalls, *mrrCalls, apexMaxAttempts)
	}
}

func TestApexRandomDelayAllowed(t *testing.T) {
	if got := MaxRandomDelay(config.TaskConfig{Type: "apex", RandomDelaySec: "1-3"}); got.Seconds() != 3 {
		t.Fatalf("MaxRandomDelay(apex 1-3) = %v, want 3s", got)
	}
	if got := MaxRandomDelay(config.TaskConfig{Type: "hibt", RandomDelaySec: "1-3"}); got != 0 {
		t.Fatalf("MaxRandomDelay(hibt) = %v, want 0", got)
	}
	_ = logs.NewLogger(10)
}
