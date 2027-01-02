package apex

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/kykira/ws-order-go/internal/config"
)

// Vector produced independently with the web formula (crypto.createHmac over
// timestamp+POST+path+qs(sorted, unencoded), key = base64(secret)).
func TestSignHMACMatchesWebVector(t *testing.T) {
	params := []Param{
		{Key: "amount", Value: "2"},
		{Key: "captchaToken", Value: "google,6LdxO_ctAAAAAJiknVUhTsgscgBcIgto_taTZBhD,TOKEN"},
		{Key: "clientOrderId", Value: "apexomni-927010546055643239-1798864520877-452410"},
		{Key: "contractId", Value: "11"},
		{Key: "direction", Value: "EVENT_DIRECTION_CALL"},
		{Key: "orderMode", Value: "EVENT_ORDER_MODE_CASH"},
		{Key: "period", Value: "180"},
		{Key: "signature", Value: "0xdeadbeef"},
	}
	got := SignHMAC(1798864520679, "post", OrderPath, params, "dummy-secret")
	want := "nqrKJxRw6vZio4RIv+AWlIbJ90cID5E9ch1R5qpZjHE="
	if got != want {
		t.Fatalf("SignHMAC = %q, want %q", got, want)
	}
}

func TestSerializeForSignSortsAndSkipsEmpty(t *testing.T) {
	params := []Param{
		{Key: "z", Value: "1"},
		{Key: "empty", Value: ""},
		{Key: "a", Value: "2,3|4"},
	}
	got := SerializeForSign(params)
	want := "a=2,3|4&z=1"
	if got != want {
		t.Fatalf("SerializeForSign = %q, want %q", got, want)
	}
}

func TestExtractCaptchaToken(t *testing.T) {
	tok := strings.Repeat("Ab9_-", 240) // 1200 chars
	body := []byte("\x00\x01\x28" + tok + "\x02tail_GRECAPTCHA_KC")
	got, err := ExtractCaptchaToken(body)
	if err != nil {
		t.Fatalf("ExtractCaptchaToken error: %v", err)
	}
	if got != tok {
		t.Fatalf("ExtractCaptchaToken returned %d chars, want %d", len(got), len(tok))
	}
	// The longest run wins when several exist.
	short := strings.Repeat("x", 1000)
	body2 := []byte(short + "\x00" + tok)
	got2, err := ExtractCaptchaToken(body2)
	if err != nil || got2 != tok {
		t.Fatalf("ExtractCaptchaToken longest-run = %d chars (err=%v), want %d", len(got2), err, len(tok))
	}
	if _, err := ExtractCaptchaToken([]byte("no token here")); err == nil {
		t.Fatalf("expected error when no token-like run exists")
	}
}

func TestNormalizeOrderModeAndDirection(t *testing.T) {
	cases := map[string]string{
		"":                       OrderModeCash,
		"cash":                   OrderModeCash,
		"EVENT_ORDER_MODE_CASH":  OrderModeCash,
		"BONUS":                  OrderModeBonus,
		"mixed":                  OrderModeMixed,
		"EVENT_ORDER_MODE_MIXED": OrderModeMixed,
	}
	for in, want := range cases {
		if got := NormalizeOrderMode(in); got != want {
			t.Fatalf("NormalizeOrderMode(%q) = %q, want %q", in, got, want)
		}
	}
	if NormalizeDirection("CALL") != DirectionCall || NormalizeDirection("EVENT_DIRECTION_CALL") != DirectionCall {
		t.Fatalf("NormalizeDirection CALL failed")
	}
	if NormalizeDirection("PUT") != DirectionPut || NormalizeDirection("whatever") != DirectionPut {
		t.Fatalf("NormalizeDirection non-CALL must map to PUT")
	}
}

func TestFixedPointMath(t *testing.T) {
	cases := []struct{ a, b, sum, diff string }{
		{"482.648738277030689400", "0.000000000000000000", "482.648738277030689400", "482.648738277030689400"},
		{"3.615288892342572800", "2.000000000000000000", "5.615288892342572800", "1.615288892342572800"},
		{"1.000000000000000001", "0.000000000000000002", "1.000000000000000003", "0.999999999999999999"},
	}
	for _, tc := range cases {
		sum, err := AddFixed18(tc.a, tc.b)
		if err != nil || sum != tc.sum {
			t.Fatalf("AddFixed18(%s,%s) = %q (%v), want %q", tc.a, tc.b, sum, err, tc.sum)
		}
		diff, err := SubFixed18(tc.a, tc.b)
		if err != nil || diff != tc.diff {
			t.Fatalf("SubFixed18(%s,%s) = %q (%v), want %q", tc.a, tc.b, diff, err, tc.diff)
		}
	}
}

func TestParseOrderResponse(t *testing.T) {
	ok := []byte(`{"data":{"order":{"id":"927064728662966375","status":"EVENT_ORDER_STATUS_OPEN"}},"timeCost":190353}`)
	if id, risk, err := ParseOrderResponse(200, ok); err != nil || id != "927064728662966375" || risk {
		t.Fatalf("success parse = (%q,%v,%v)", id, risk, err)
	}
	riskBody := []byte(`{"code":7,"msg":"Trading is need captcha_token by risk control.","key":"RISK_NEED_CAPTCHA_TOKEN","timeCost":153430}`)
	if _, risk, err := ParseOrderResponse(200, riskBody); !risk || err == nil {
		t.Fatalf("risk parse = (risk=%v err=%v), want risk=true err!=nil", risk, err)
	}
	other := []byte(`{"code":1001,"msg":"insufficient balance","key":"INSUFFICIENT_BALANCE"}`)
	if _, risk, err := ParseOrderResponse(200, other); risk || err == nil {
		t.Fatalf("business error parse = (risk=%v err=%v), want risk=false err!=nil", risk, err)
	}
	if _, _, err := ParseOrderResponse(200, []byte("<html>waf</html>")); err == nil {
		t.Fatalf("unparseable 2xx must be an error")
	}
	if _, _, err := ParseOrderResponse(502, []byte("bad gateway")); err == nil {
		t.Fatalf("non-2xx must be an error")
	}
}

func apexAuth() map[string]string {
	tpl := []byte("\x28" + DefaultSitekey + "\x00EVENT_ORDER")
	return map[string]string{
		"apiKey":     "test-key",
		"apiSecret":  "dummy-secret",
		"passphrase": "test-pass",
		"l1Sig":      "0x" + strings.Repeat("ab", 65),
		"userId":     "2383348966357221376",
		"accountId":  "927010546055643239",
		"address":    "0x6579043A7d4867A4d158240f7Ff076Cba9B02BE7",
		"deviceId":   "device-1",
		"mrr":        base64.StdEncoding.EncodeToString(tpl),
		"proxy":      "",
	}
}

func TestAccountFromTask(t *testing.T) {
	acc, err := AccountFromTask(config.TaskConfig{Type: "apex", Auth: apexAuth()})
	if err != nil {
		t.Fatalf("AccountFromTask error: %v", err)
	}
	if acc.Sitekey != DefaultSitekey {
		t.Fatalf("sitekey = %q, want %q", acc.Sitekey, DefaultSitekey)
	}
	if acc.OrderMode != OrderModeCash {
		t.Fatalf("default orderMode = %q, want CASH", acc.OrderMode)
	}
	if acc.AppUA != "App/3.74.1 ios (iPhone iOS 27.3)" {
		t.Fatalf("default app UA = %q", acc.AppUA)
	}
	if !strings.HasPrefix(acc.RecaptchaUA, "app/2026122800 CFNetwork/") {
		t.Fatalf("default recaptcha UA = %q", acc.RecaptchaUA)
	}
	if len(acc.MrrBody) == 0 {
		t.Fatalf("mrr body empty")
	}
	if _, err := AccountFromTask(config.TaskConfig{Type: "apex", Auth: map[string]string{"apiKey": "x"}}); err == nil {
		t.Fatalf("missing credentials must fail")
	}
}

type stubSigner struct{ preimages []string }

func (s *stubSigner) Sign(l1Sig, preimage string) (string, error) {
	s.preimages = append(s.preimages, preimage)
	return "0x" + strings.Repeat("11", 64), nil
}

func TestBuildOrderRequest(t *testing.T) {
	acc, err := AccountFromTask(config.TaskConfig{Type: "apex", Auth: apexAuth()})
	if err != nil {
		t.Fatal(err)
	}
	signer := &stubSigner{}
	req, cid, err := acc.BuildOrderRequest(context.Background(), OrderInput{
		ContractID:   "11",
		PeriodSec:    "180",
		Direction:    DirectionCall,
		Amount:       "2",
		NowMs:        1798864520679,
		CaptchaToken: "google," + DefaultSitekey + ",TOKEN",
	}, signer)
	if err != nil {
		t.Fatalf("BuildOrderRequest error: %v", err)
	}
	wantCID := "apexomni-927010546055643239-1798864520679-"
	if !strings.HasPrefix(cid, wantCID) || len(cid) != len(wantCID)+6 {
		t.Fatalf("clientOrderId = %q", cid)
	}
	wantPre := "2383348966357221376" + cid + "11" + "180" + DirectionCall + "2" + "927010546055643239"
	if len(signer.preimages) != 1 || signer.preimages[0] != wantPre {
		t.Fatalf("preimage = %q, want %q", signer.preimages, wantPre)
	}

	// headers mimic the iOS app
	wantHeaders := map[string]string{
		"platform":              "app_ios",
		"apex-api-key":          "test-key",
		"apex-passphrase":       "test-pass",
		"apex-timestamp":        "1798864520679",
		"apex-ethereum-address": "0x6579043A7d4867A4d158240f7Ff076Cba9B02BE7",
		"app-mode":              "omni",
		"package-name":          "com.pro.apex",
		"env":                   "MAINNET",
		"user-agent":            "App/3.74.1 ios (iPhone iOS 27.3)",
	}
	for k, v := range wantHeaders {
		if got := req.Header.Get(k); got != v {
			t.Fatalf("header %s = %q, want %q", k, got, v)
		}
	}
	if req.Header.Get("request-id") == "" || req.Header.Get("apex-signature") == "" {
		t.Fatalf("request-id / apex-signature missing")
	}

	body, _ := io.ReadAll(req.Body)
	form := map[string]string{}
	for _, kv := range strings.Split(string(body), "&") {
		k, v, _ := strings.Cut(kv, "=")
		form[k] = v
	}
	if form["amount"] != "2" || form["contractId"] != "11" || form["period"] != "180" ||
		form["direction"] != DirectionCall || form["orderMode"] != OrderModeCash ||
		form["clientOrderId"] != cid || form["signature"] != "0x"+strings.Repeat("11", 64) {
		t.Fatalf("unexpected form body: %v", form)
	}
	if !strings.HasPrefix(form["captchaToken"], "google%2C"+DefaultSitekey+"%2C") {
		t.Fatalf("captchaToken in body = %q", form["captchaToken"])
	}
	// The HMAC must equal the one computed from the decoded values.
	params := []Param{
		{Key: "amount", Value: "2"},
		{Key: "captchaToken", Value: "google," + DefaultSitekey + ",TOKEN"},
		{Key: "clientOrderId", Value: cid},
		{Key: "contractId", Value: "11"},
		{Key: "direction", Value: DirectionCall},
		{Key: "orderMode", Value: OrderModeCash},
		{Key: "period", Value: "180"},
		{Key: "signature", Value: "0x" + strings.Repeat("11", 64)},
	}
	if want := SignHMAC(1798864520679, "POST", OrderPath, params, "dummy-secret"); req.Header.Get("apex-signature") != want {
		t.Fatalf("apex-signature = %q, want %q", req.Header.Get("apex-signature"), want)
	}
}

// Exercises the real wasm signer through the Node helper; skipped when node is
// not available (e.g. a minimal CI container).
func TestNodeSignerSignsDeterministically(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available")
	}
	signer := NewNodeSigner("", "../../helper/apex/sign-helper.mjs")
	defer signer.Close()
	l1 := "0x" + strings.Repeat("ab", 65)
	pre := "1" + "apexomni-1-1-123456" + "11" + "180" + DirectionCall + "2" + "1"
	sig1, err := signer.Sign(l1, pre)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	sig2, err := signer.Sign(l1, pre)
	if err != nil {
		t.Fatalf("Sign (2nd): %v", err)
	}
	if sig1 != sig2 {
		t.Fatalf("signMusig must be deterministic: %s vs %s", sig1, sig2)
	}
	if !strings.HasPrefix(sig1, "0x") || len(sig1) != 130 {
		t.Fatalf("unexpected signature %q", sig1)
	}
	pub, err := signer.Pubkey(l1)
	if err != nil || !strings.HasPrefix(pub, "0x") {
		t.Fatalf("Pubkey = %q, %v", pub, err)
	}
}

func TestNewHTTPClientCreatesIOSProfile(t *testing.T) {
	hc, err := NewHTTPClient("", 5)
	if err != nil {
		t.Fatalf("NewHTTPClient: %v", err)
	}
	if hc == nil || reflect.ValueOf(hc).IsNil() {
		t.Fatalf("nil http client")
	}
}

// The mrr request must carry the app's header set, including freshly generated
// Sentry tracing headers (baggage + sentry-trace) and the app's Accept-Encoding.
func TestCaptchaTokenSendsAppHeaders(t *testing.T) {
	type captured struct {
		h    http.Header
		body []byte
	}
	ch := make(chan captured, 1)
	tok := strings.Repeat("Ab9_-", 240)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ch <- captured{h: r.Header.Clone(), body: body}
		_, _ = w.Write([]byte("\x00" + tok + "\x00_GRECAPTCHA_KC"))
	}))
	defer srv.Close()

	prev := MrrURL
	MrrURL = srv.URL
	defer func() { MrrURL = prev }()

	acc, err := AccountFromTask(config.TaskConfig{Type: "apex", Auth: apexAuth()})
	if err != nil {
		t.Fatal(err)
	}
	hc, err := NewHTTPClient("", 5)
	if err != nil {
		t.Fatal(err)
	}
	got, err := acc.CaptchaToken(context.Background(), hc)
	if err != nil {
		t.Fatalf("CaptchaToken: %v", err)
	}
	if want := "google," + DefaultSitekey + "," + tok; got != want {
		t.Fatalf("captchaToken = %q, want %q", got, want)
	}

	c := <-ch
	if string(c.body) != string(acc.MrrBody) {
		t.Fatalf("request body differs from mrr template (%d vs %d bytes)", len(c.body), len(acc.MrrBody))
	}
	wantH := map[string]string{
		"Content-Type":    "application/x-protobuffer",
		"User-Agent":      acc.RecaptchaUA,
		"Accept":          "*/*",
		"Accept-Language": "zh-CN,zh-Hans;q=0.9",
		"Accept-Encoding": "gzip, deflate, br",
	}
	for k, v := range wantH {
		if c.h.Get(k) != v {
			t.Fatalf("header %s = %q, want %q", k, c.h.Get(k), v)
		}
	}
	baggage := c.h.Get("baggage")
	if !strings.Contains(baggage, "sentry-environment=production") ||
		!strings.Contains(baggage, "sentry-public_key="+DefaultSentryKey) ||
		!strings.Contains(baggage, "sentry-release=com.pro.apex%403.74.1%2B2026122800") {
		t.Fatalf("unexpected baggage: %q", baggage)
	}
	trace := ""
	for _, part := range strings.Split(baggage, ",") {
		if strings.HasPrefix(part, "sentry-trace_id=") {
			trace = strings.TrimPrefix(part, "sentry-trace_id=")
		}
	}
	if len(trace) != 32 {
		t.Fatalf("sentry trace id %q in baggage, want 32 hex chars", trace)
	}
	st := strings.Split(c.h.Get("sentry-trace"), "-")
	if len(st) != 3 || st[0] != trace || len(st[1]) != 16 || st[2] != "0" {
		t.Fatalf("sentry-trace = %q, want <trace(32)>-<span(16)>-0 matching baggage trace %q", c.h.Get("sentry-trace"), trace)
	}
}
