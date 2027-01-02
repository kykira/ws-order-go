// Package apex implements the ApeX Omni event-contract (事件合约) client used by
// the bridge: account parsing, API-layer HMAC signing, the reCAPTCHA Enterprise
// "mrr" token refresh, order request building, balance and history parsing.
//
// Everything here was reconstructed from the ApeX web bundle and an iOS app
// capture (Quantumult X HAR):
//
//   - POST /api/v3/event/create-order      (form-urlencoded body)
//   - APEX-SIGNATURE = base64(HMAC-SHA256(key = base64(apiSecret),
//     msg = timestamp + "POST" + path + qs(sorted, NOT url-encoded)))
//   - zkLink signature: signMusig(utf8(reducedHex(keccak256(preimage))))
//     preimage = userId + clientOrderId + contractId + period + direction + amount + accountId
//   - captchaToken = "google,<sitekey>,<token>" where the token comes from a
//     replayable reCAPTCHA Enterprise mobile request (POST .../recaptcha/api3/mrr).
package apex

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/andybalholm/brotli"
	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"

	"github.com/kykira/ws-order-go/internal/config"
)

// Base URLs are variables so tests can point them at a local test server.
var (
	OmniBaseURL = "https://omni.apex.exchange"
	MrrURL      = "https://www.recaptcha.net/recaptcha/api3/mrr"
)

const (
	OrderPath        = "/api/v3/event/create-order"
	NewAccountPath   = "/api/v3/new-account"
	OrderHistoryPath = "/api/v3/event/order-history"
	PositionsPath    = "/api/v3/event/positions"
	TimePath         = "/api/v3/time"

	// DefaultMrrFile is used when the account has neither auth["mrr"] nor auth["mrrFile"].
	DefaultMrrFile = "helper/apex/mrr-default.b64"

	// DefaultSitekey is the reCAPTCHA Enterprise site key of the ApeX iOS app.
	DefaultSitekey = "6LdxO_ctAAAAAJiknVUhTsgscgBcIgto_taTZBhD"

	// DefaultSentryKey is the public Sentry key the iOS app puts in the
	// baggage/sentry-trace headers of its reCAPTCHA (mrr) request.
	DefaultSentryKey = "c05a07dbc31ecc0ea33fe19ac4bce218"

	DirectionCall = "EVENT_DIRECTION_CALL"
	DirectionPut  = "EVENT_DIRECTION_PUT"

	OrderModeCash  = "EVENT_ORDER_MODE_CASH"
	OrderModeBonus = "EVENT_ORDER_MODE_BONUS"
	OrderModeMixed = "EVENT_ORDER_MODE_MIXED"

	ResultWin  = "EVENT_ORDER_RESULT_WIN"
	ResultLose = "EVENT_ORDER_RESULT_LOSE"

	StatusSettled = "EVENT_ORDER_STATUS_SETTLED"
	StatusOpen    = "EVENT_ORDER_STATUS_OPEN"

	RiskKey = "RISK_NEED_CAPTCHA_TOKEN"
)

// Doer is the minimal HTTP interface both tls-client and net/http satisfy at the
// request/response type level used here (fhttp types).
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// PreimageSigner turns the event-order preimage string into the zkLink MuSig
// signature ("0x" + 128 hex).
type PreimageSigner interface {
	Sign(l1Sig, preimage string) (string, error)
}

// Account is the per-task ApeX credential/config bundle parsed from task.Auth.
type Account struct {
	APIKey     string
	APISecret  string
	Passphrase string
	L1Sig      string
	UserID     string
	AccountID  string

	Address  string
	DeviceID string

	OrderMode string
	Sitekey   string
	MrrBody   []byte
	ProxyURL  string

	// device / app fingerprint values (iOS app defaults, overridable per account)
	AppUA       string
	AppVersion  string
	BuildNumber string
	AppName     string
	PackageName string
	AppMode     string
	Env         string
	AcceptLang  string
	RecaptchaUA string
	SentryKey   string
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// AccountFromTask parses the auth payload of an "apex" task into an Account.
func AccountFromTask(task config.TaskConfig) (*Account, error) {
	auth := task.Auth
	acc := &Account{
		APIKey:     firstNonEmpty(auth["apiKey"], auth["api_key"], auth["key"]),
		APISecret:  firstNonEmpty(auth["apiSecret"], auth["api_secret"], auth["secret"]),
		Passphrase: firstNonEmpty(auth["passphrase"]),
		L1Sig:      firstNonEmpty(auth["l1Sig"], auth["l1sig"]),
		UserID:     firstNonEmpty(auth["userId"], auth["user_id"]),
		AccountID:  firstNonEmpty(auth["accountId"], auth["account_id"]),
		Address:    firstNonEmpty(auth["address"], auth["ethereumAddress"], auth["apexEtEthereumAddress"]),
		DeviceID:   firstNonEmpty(auth["deviceId"], auth["deviceID"], auth["device_id"]),
		ProxyURL:   firstNonEmpty(auth["proxy"], auth["proxyUrl"], auth["httpProxyUrl"]),

		AppUA:       firstNonEmpty(auth["userAgent"], auth["appUserAgent"]),
		AppVersion:  firstNonEmpty(auth["appVersion"]),
		BuildNumber: firstNonEmpty(auth["buildNumber"]),
		AppName:     firstNonEmpty(auth["appName"]),
		PackageName: firstNonEmpty(auth["packageName"]),
		AppMode:     firstNonEmpty(auth["appMode"]),
		Env:         firstNonEmpty(auth["env"]),
		AcceptLang:  firstNonEmpty(auth["acceptLanguage"]),
		RecaptchaUA: firstNonEmpty(auth["recaptchaUserAgent"]),
		SentryKey:   firstNonEmpty(auth["sentryKey"]),
	}
	if acc.APIKey == "" || acc.APISecret == "" || acc.Passphrase == "" {
		return nil, errors.New("apex: missing apiKey/apiSecret/passphrase in task.auth")
	}
	if acc.L1Sig == "" || acc.UserID == "" || acc.AccountID == "" {
		return nil, errors.New("apex: missing l1Sig/userId/accountId in task.auth")
	}

	defaults := []*string{
		&acc.AppVersion, &acc.BuildNumber, &acc.AppName, &acc.PackageName, &acc.AppMode, &acc.Env, &acc.AcceptLang,
	}
	defVals := []string{"3.74.1", "2026122800", "ApeX", "com.pro.apex", "omni", "MAINNET", "zh-TW"}
	for i, p := range defaults {
		if *p == "" {
			*p = defVals[i]
		}
	}
	if acc.AppUA == "" {
		acc.AppUA = "App/" + acc.AppVersion + " ios (iPhone iOS 27.3)"
	}
	if acc.RecaptchaUA == "" {
		acc.RecaptchaUA = "app/" + acc.BuildNumber + " CFNetwork/3896.300.71.2.4 Darwin/27.3.0"
	}
	if acc.SentryKey == "" {
		acc.SentryKey = DefaultSentryKey
	}

	acc.OrderMode = NormalizeOrderMode(firstNonEmpty(auth["orderMode"], auth["order_mode"]))

	body, err := loadMrrBody(auth)
	if err != nil {
		return nil, err
	}
	acc.MrrBody = body
	acc.Sitekey = firstNonEmpty(auth["sitekey"], auth["recaptchaSitekey"])
	if acc.Sitekey == "" {
		acc.Sitekey = extractSitekey(body)
	}
	if acc.Sitekey == "" {
		acc.Sitekey = DefaultSitekey
	}
	return acc, nil
}

// loadMrrBody resolves the reCAPTCHA mrr request template from auth["mrr"]
// (base64), auth["mrrFile"] or the bundled default.
func loadMrrBody(auth map[string]string) ([]byte, error) {
	if b64 := firstNonEmpty(auth["mrr"], auth["mrrBase64"], auth["mrr_b64"]); b64 != "" {
		return decodeBase64Loose(b64)
	}
	p := firstNonEmpty(auth["mrrFile"], auth["mrr_file"])
	if p == "" {
		p = DefaultMrrFile
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("apex: read mrr template %q: %w", p, err)
	}
	return decodeBase64Loose(string(raw))
}

func decodeBase64Loose(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', ' ', '\t':
			return -1
		}
		return r
	}, s)
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("apex: decode mrr template base64: %w", err)
	}
	if len(b) == 0 {
		return nil, errors.New("apex: empty mrr template")
	}
	return b, nil
}

var sitekeyRe = regexp.MustCompile(`6L[A-Za-z0-9_-]{30,}`)

func extractSitekey(body []byte) string {
	return string(sitekeyRe.Find(body))
}

// NormalizeOrderMode maps "cash" / "EVENT_ORDER_MODE_CASH" onto the API enum.
func NormalizeOrderMode(v string) string {
	s := strings.ToUpper(strings.TrimSpace(v))
	switch s {
	case "", "CASH", OrderModeCash:
		return OrderModeCash
	case "BONUS", OrderModeBonus:
		return OrderModeBonus
	case "MIXED", OrderModeMixed:
		return OrderModeMixed
	default:
		return s
	}
}

// NormalizeDirection maps a CALL/PUT hint onto the API enum.
func NormalizeDirection(v string) string {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "CALL", DirectionCall:
		return DirectionCall
	default:
		return DirectionPut
	}
}

// ── signing ────────────────────────────────────────────────────────────────

// Param is one key/value pair of a signed request.
type Param struct {
	Key   string
	Value string
}

// SerializeForSign builds the un-encoded, key-sorted qs string the HMAC covers
// (frontend: qs.stringify(sortedNonEmpty, {encode:false})).
func SerializeForSign(params []Param) string {
	sorted := make([]Param, 0, len(params))
	for _, p := range params {
		if p.Value == "" {
			continue
		}
		sorted = append(sorted, p)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Key < sorted[j].Key })
	var sb strings.Builder
	for i, p := range sorted {
		if i > 0 {
			sb.WriteByte('&')
		}
		sb.WriteString(p.Key)
		sb.WriteByte('=')
		sb.WriteString(p.Value)
	}
	return sb.String()
}

// SignHMAC computes APEX-SIGNATURE.
// message = timestamp + METHOD + path + qs(sorted, unencoded); key = base64(apiSecret).
func SignHMAC(timestampMs int64, method, requestPath string, params []Param, apiSecret string) string {
	msg := strconv.FormatInt(timestampMs, 10) + strings.ToUpper(method) + requestPath + SerializeForSign(params)
	key := base64.StdEncoding.EncodeToString([]byte(apiSecret))
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(msg))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// RandomDigits mirrors the frontend randomDecimal(): first digit 1-9.
func RandomDigits(n int) string {
	if n <= 0 {
		return ""
	}
	buf := make([]byte, n)
	const first = "123456789"
	const rest = "0123456789"
	rnd := make([]byte, n)
	if _, err := rand.Read(rnd); err != nil {
		for i := range rnd {
			rnd[i] = byte(time.Now().UnixNano() >> (i % 8))
		}
	}
	buf[0] = first[int(rnd[0])%len(first)]
	for i := 1; i < n; i++ {
		buf[i] = rest[int(rnd[i])%len(rest)]
	}
	return string(buf)
}

// ClientOrderID = "apexomni-" + accountId + "-" + ms + "-" + 6 random digits.
func (a *Account) ClientOrderID(nowMs int64) string {
	return fmt.Sprintf("apexomni-%s-%d-%s", a.AccountID, nowMs, RandomDigits(6))
}

// OrderPreimage = userId + clientOrderId + contractId + period + direction + amount + accountId.
func (a *Account) OrderPreimage(clientOrderID string, contractID, periodSec, direction, amount string) string {
	return a.UserID + clientOrderID + contractID + periodSec + direction + amount + a.AccountID
}

// NewRequestID returns a random UUIDv4 for the app's "request-id" header.
func NewRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", time.Now().UnixNano()&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// ── HTTP helpers ───────────────────────────────────────────────────────────

// ReadBody reads a response body and closes it. The transport may or may not
// have already decompressed the body, so gzip is detected by its magic bytes
// and br/deflate are tried only when the header says so (falling back to the
// raw bytes when the body turns out to be plain).
func ReadBody(resp *http.Response) ([]byte, error) {
	if resp == nil {
		return nil, errors.New("apex: nil response")
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	if magic, err := br.Peek(2); err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		return io.ReadAll(zr)
	}
	data, err := io.ReadAll(br)
	if err != nil {
		return nil, err
	}
	enc := strings.ToLower(resp.Header.Get("Content-Encoding"))
	switch {
	case strings.Contains(enc, "br"):
		if out, e := io.ReadAll(brotli.NewReader(bytes.NewReader(data))); e == nil && len(out) > 0 {
			return out, nil
		}
	case strings.Contains(enc, "deflate"):
		if zr, e := zlib.NewReader(bytes.NewReader(data)); e == nil {
			if out, e2 := io.ReadAll(zr); e2 == nil && len(out) > 0 {
				return out, nil
			}
		}
		if out, e := io.ReadAll(flate.NewReader(bytes.NewReader(data))); e == nil && len(out) > 0 {
			return out, nil
		}
	}
	return data, nil
}

// randomHex returns nBytes of crypto randomness as lowercase hex.
func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = byte(time.Now().UnixNano() >> (i % 8))
		}
	}
	return hex.EncodeToString(b)
}

func setHeaders(req *http.Request, pairs [][2]string) {
	for _, p := range pairs {
		if p[1] != "" {
			req.Header.Set(p[0], p[1])
		}
	}
}

// applyHeaderOrder sets fhttp's header order to the order given in pairs.
func applyHeaderOrder(req *http.Request, pairs [][2]string) {
	order := make([]string, 0, len(pairs))
	for _, p := range pairs {
		order = append(order, p[0])
	}
	req.Header[http.HeaderOrderKey] = order
}

// appOrderHeaders is the header set/order captured from the iOS app's
// create-order request. Everything except the per-request values is included.
func appOrderHeaders(a *Account) [][2]string {
	return [][2]string{
		{"user-agent", a.AppUA},
		{"accept-encoding", "gzip"},
		{"package-name", a.PackageName},
		{"app-mode", a.AppMode},
		{"device-id", a.DeviceID},
		{"apex-api-key", a.APIKey},
		{"content-type", "application/x-www-form-urlencoded"},
		{"platform", "app_ios"},
		{"request-id", ""}, // filled per request
		{"apex-signature", ""},
		{"apex-timestamp", ""},
		{"apex-ethereum-address", a.Address},
		{"env", a.Env},
		{"accept-language", a.AcceptLang},
		{"apex-passphrase", a.Passphrase},
		{"app-version", a.AppVersion},
		{"build-number", a.BuildNumber},
		{"app-name", a.AppName},
	}
}

// OrderInput is everything needed to build one event order request.
type OrderInput struct {
	ContractID   string
	PeriodSec    string
	Direction    string // EVENT_DIRECTION_CALL / EVENT_DIRECTION_PUT
	Amount       string
	NowMs        int64
	CaptchaToken string
}

// BuildOrderRequest builds the signed create-order request.
// timestampMs is used both for clientOrderId entropy and the HMAC/header timestamp.
func (a *Account) BuildOrderRequest(ctx context.Context, in OrderInput, signer PreimageSigner) (*http.Request, string, error) {
	if signer == nil {
		return nil, "", errors.New("apex: nil signer")
	}
	clientOrderID := a.ClientOrderID(in.NowMs)
	preimage := a.OrderPreimage(clientOrderID, in.ContractID, in.PeriodSec, in.Direction, in.Amount)
	sigHex, err := signer.Sign(a.L1Sig, preimage)
	if err != nil {
		return nil, "", fmt.Errorf("apex: sign order: %w", err)
	}
	params := []Param{
		{Key: "amount", Value: in.Amount},
		{Key: "captchaToken", Value: in.CaptchaToken},
		{Key: "clientOrderId", Value: clientOrderID},
		{Key: "contractId", Value: in.ContractID},
		{Key: "direction", Value: in.Direction},
		{Key: "orderMode", Value: a.OrderMode},
		{Key: "period", Value: in.PeriodSec},
		{Key: "signature", Value: sigHex},
	}
	hmacSig := SignHMAC(in.NowMs, "POST", OrderPath, params, a.APISecret)

	form := url.Values{}
	for _, p := range params {
		form.Set(p.Key, p.Value)
	}
	wire := form.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, OmniBaseURL+OrderPath, strings.NewReader(wire))
	if err != nil {
		return nil, "", err
	}
	hdrs := appOrderHeaders(a)
	for i := range hdrs {
		switch hdrs[i][0] {
		case "request-id":
			hdrs[i][1] = NewRequestID()
		case "apex-signature":
			hdrs[i][1] = hmacSig
		case "apex-timestamp":
			hdrs[i][1] = strconv.FormatInt(in.NowMs, 10)
		}
	}
	for _, p := range hdrs {
		if p[1] != "" {
			req.Header.Set(p[0], p[1])
		}
	}
	applyHeaderOrder(req, hdrs)
	req.ContentLength = int64(len(wire))
	return req, clientOrderID, nil
}

// BuildSignedGET builds a signed GET request (balance, history, positions).
// The signed request path includes the query string, exactly as sent.
func (a *Account) BuildSignedGET(ctx context.Context, pathWithQuery string, timestampMs int64) (*http.Request, error) {
	sig := SignHMAC(timestampMs, "GET", pathWithQuery, nil, a.APISecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, OmniBaseURL+pathWithQuery, nil)
	if err != nil {
		return nil, err
	}
	hdrs := [][2]string{
		{"user-agent", a.AppUA},
		{"accept", "*/*"},
		{"accept-encoding", "gzip"},
		{"package-name", a.PackageName},
		{"app-mode", a.AppMode},
		{"device-id", a.DeviceID},
		{"apex-api-key", a.APIKey},
		{"platform", "app_ios"},
		{"request-id", NewRequestID()},
		{"apex-signature", sig},
		{"apex-timestamp", strconv.FormatInt(timestampMs, 10)},
		{"apex-ethereum-address", a.Address},
		{"env", a.Env},
		{"accept-language", a.AcceptLang},
		{"apex-passphrase", a.Passphrase},
		{"app-version", a.AppVersion},
		{"build-number", a.BuildNumber},
		{"app-name", a.AppName},
	}
	for _, p := range hdrs {
		if p[1] != "" {
			req.Header.Set(p[0], p[1])
		}
	}
	applyHeaderOrder(req, hdrs)
	return req, nil
}

// ── reCAPTCHA Enterprise "mrr" token refresh ───────────────────────────────

var base64URLRun = regexp.MustCompile(`[A-Za-z0-9_-]{1000,}`)

// ExtractCaptchaToken returns the longest base64url run (>= 1000 chars) in the
// mrr protobuf response — that is the reCAPTCHA Enterprise token.
func ExtractCaptchaToken(body []byte) (string, error) {
	runs := base64URLRun.FindAllString(string(body), -1)
	best := ""
	for _, r := range runs {
		if len(r) > len(best) {
			best = r
		}
	}
	if best == "" {
		return "", errors.New("apex: no reCAPTCHA token found in mrr response")
	}
	return best, nil
}

// CaptchaToken refreshes the reCAPTCHA token by replaying the captured mobile
// "mrr" protobuf request and returns the full captchaToken value:
//
//	google,<sitekey>,<token>
//
// Tokens are single-use and short-lived (~120 s), so this is called per order.
func (a *Account) CaptchaToken(ctx context.Context, hc Doer) (string, error) {
	if len(a.MrrBody) == 0 {
		return "", errors.New("apex: empty mrr template")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, MrrURL, bytes.NewReader(a.MrrBody))
	if err != nil {
		return "", err
	}
	// The app's reCAPTCHA request carries Sentry tracing headers
	// (baggage + sentry-trace, freshly generated per request) and advertises
	// br/deflate in addition to gzip. Header order follows the capture.
	traceID := randomHex(16) // 32 hex
	spanID := randomHex(8)   // 16 hex
	release := strings.NewReplacer("@", "%40", "+", "%2B").Replace(
		a.PackageName + "@" + a.AppVersion + "+" + a.BuildNumber)
	baggage := "sentry-environment=production,sentry-public_key=" + a.SentryKey +
		",sentry-release=" + release + ",sentry-trace_id=" + traceID
	hdrs := [][2]string{
		{"content-type", "application/x-protobuffer"},
		{"user-agent", a.RecaptchaUA},
		{"baggage", baggage},
		{"accept", "*/*"},
		{"accept-language", "zh-CN,zh-Hans;q=0.9"},
		{"accept-encoding", "gzip, deflate, br"},
		{"sentry-trace", traceID + "-" + spanID + "-0"},
	}
	for _, p := range hdrs {
		req.Header.Set(p[0], p[1])
	}
	applyHeaderOrder(req, hdrs)
	req.ContentLength = int64(len(a.MrrBody))

	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("apex: mrr request: %w", err)
	}
	body, err := ReadBody(resp)
	if err != nil {
		return "", fmt.Errorf("apex: read mrr response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("apex: mrr HTTP %d", resp.StatusCode)
	}
	tok, err := ExtractCaptchaToken(body)
	if err != nil {
		return "", err
	}
	return "google," + a.Sitekey + "," + tok, nil
}

// FetchServerTime calls the public time endpoint (milliseconds).
func FetchServerTime(ctx context.Context, hc Doer, userAgent string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, OmniBaseURL+TimePath, nil)
	if err != nil {
		return 0, err
	}
	if userAgent == "" {
		userAgent = "App/3.74.1 ios (iPhone iOS 27.3)"
	}
	req.Header.Set("user-agent", userAgent)
	req.Header.Set("accept", "*/*")
	req.Header.Set("accept-encoding", "gzip")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	body, err := ReadBody(resp)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("apex: time HTTP %d", resp.StatusCode)
	}
	var out struct {
		Data struct {
			Time int64 `json:"time"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, err
	}
	if out.Data.Time <= 0 {
		return 0, errors.New("apex: time response missing data.time")
	}
	return out.Data.Time, nil
}

// ── response parsing ───────────────────────────────────────────────────────

type orderResp struct {
	Code json.RawMessage `json:"code"`
	Msg  string          `json:"msg"`
	Key  string          `json:"key"`
	Data struct {
		Order struct {
			ID            string `json:"id"`
			Status        string `json:"status"`
			ClientOrderID string `json:"clientOrderId"`
		} `json:"order"`
		Key string `json:"key"`
	} `json:"data"`
	Message string `json:"message"`
}

// ParseOrderResponse reports whether the create-order answer is a success, a
// captcha/risk rejection (caller should refresh the token and retry) or a
// business/HTTP error.
func ParseOrderResponse(status int, body []byte) (orderID string, risk bool, err error) {
	var r orderResp
	parsed := json.Unmarshal(body, &r) == nil
	if parsed && status >= 200 && status < 300 && r.Data.Order.ID != "" {
		return r.Data.Order.ID, false, nil
	}
	key := strings.TrimSpace(r.Key)
	if key == "" {
		key = strings.TrimSpace(r.Data.Key)
	}
	if key == RiskKey {
		return "", true, fmt.Errorf("apex: risk control: %s", firstNonEmpty(r.Msg, "need captcha token"))
	}
	if !parsed {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		if status >= 200 && status < 300 {
			return "", false, fmt.Errorf("apex: unparseable 2xx response: %s", snippet)
		}
		return "", false, fmt.Errorf("apex: unexpected HTTP %d: %s", status, snippet)
	}
	msg := firstNonEmpty(r.Msg, r.Message, r.Key)
	return "", false, fmt.Errorf("apex: HTTP %d code=%s msg=%q key=%q", status, strings.Trim(string(r.Code), `"`), msg, key)
}

// ── fixed-point balance helpers ────────────────────────────────────────────

func parseFixed18(s string) (*big.Int, error) {
	s = strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	}
	parts := strings.SplitN(s, ".", 2)
	intPart := parts[0]
	if intPart == "" {
		intPart = "0"
	}
	frac := ""
	if len(parts) == 2 {
		frac = parts[1]
	}
	if len(frac) > 18 {
		frac = frac[:18]
	}
	frac += strings.Repeat("0", 18-len(frac))
	bigInt, ok := new(big.Int).SetString(intPart+frac, 10)
	if !ok {
		return nil, fmt.Errorf("apex: invalid fixed-point amount %q", s)
	}
	if neg {
		bigInt.Neg(bigInt)
	}
	return bigInt, nil
}

func formatFixed18(v *big.Int) string {
	neg := v.Sign() < 0
	a := new(big.Int).Abs(v)
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	intPart := new(big.Int).Quo(a, scale)
	frac := new(big.Int).Rem(a, scale)
	out := intPart.String() + "." + fmt.Sprintf("%018s", frac.String())
	if neg {
		out = "-" + out
	}
	return out
}

func AddFixed18(a, b string) (string, error) {
	va, err := parseFixed18(a)
	if err != nil {
		return "", err
	}
	vb, err := parseFixed18(b)
	if err != nil {
		return "", err
	}
	return formatFixed18(new(big.Int).Add(va, vb)), nil
}

func SubFixed18(a, b string) (string, error) {
	va, err := parseFixed18(a)
	if err != nil {
		return "", err
	}
	vb, err := parseFixed18(b)
	if err != nil {
		return "", err
	}
	return formatFixed18(new(big.Int).Sub(va, vb)), nil
}

// ── account / history parsing ──────────────────────────────────────────────

// EventWallet is one event-account wallet row of /api/v3/new-account.
type EventWallet struct {
	Token                 string `json:"token"`
	Balance               string `json:"balance"`
	LockedOrderAmount     string `json:"lockedOrderAmount"`
	PendingDepositAmount  string `json:"pendingDepositAmount"`
	PendingWithdrawAmount string `json:"pendingWithdrawAmount"`
}

type NewAccount struct {
	Data struct {
		ID           string `json:"id"`
		UserID       string `json:"userId"`
		L2Key        string `json:"l2Key"`
		EventAccount *struct {
			Status    string `json:"status"`
			RiskLevel int    `json:"riskLevel"`
			L2Key     string `json:"l2Key"`
		} `json:"eventAccount"`
		EventWallets []EventWallet `json:"eventWallets"`
	} `json:"data"`
}

// FetchBalance returns the event wallet's available and total USDT:
//
//	available = balance - pendingWithdrawAmount   (used for order sizing)
//	total     = balance + lockedOrderAmount       (panel total)
func FetchBalance(ctx context.Context, hc Doer, a *Account, timestampMs int64) (available, total string, err error) {
	req, err := a.BuildSignedGET(ctx, NewAccountPath, timestampMs)
	if err != nil {
		return "", "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("apex: new-account request: %w", err)
	}
	body, err := ReadBody(resp)
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("apex: new-account HTTP %d", resp.StatusCode)
	}
	var out NewAccount
	if err := json.Unmarshal(body, &out); err != nil {
		return "", "", fmt.Errorf("apex: parse new-account: %w", err)
	}
	var w *EventWallet
	for i := range out.Data.EventWallets {
		if strings.EqualFold(out.Data.EventWallets[i].Token, "USDT") {
			w = &out.Data.EventWallets[i]
			break
		}
	}
	if w == nil {
		return "", "", errors.New("apex: USDT not found in eventWallets")
	}
	available, err = SubFixed18(w.Balance, w.PendingWithdrawAmount)
	if err != nil {
		return "", "", err
	}
	total, err = AddFixed18(w.Balance, w.LockedOrderAmount)
	if err != nil {
		return "", "", err
	}
	return available, total, nil
}

// HistoryOrder is one entry of GET /api/v3/event/order-history.
type HistoryOrder struct {
	ID            string `json:"id"`
	ClientOrderID string `json:"clientOrderId"`
	Direction     string `json:"direction"`
	Amount        string `json:"amount"`
	Period        int64  `json:"period"`
	Result        string `json:"result"`
	Pnl           string `json:"pnl"`
	Payout        string `json:"payout"`
	Status        string `json:"status"`
	OpenTime      int64  `json:"openTime"`
	SettleTime    int64  `json:"settleTime"`
}

// FetchOrderHistory fetches settled/open event orders, newest first.
func FetchOrderHistory(ctx context.Context, hc Doer, a *Account, timestampMs int64, size int) ([]HistoryOrder, error) {
	if size <= 0 {
		size = 50
	}
	path := fmt.Sprintf("%s?direction=NEXT&offsetData=&size=%d", OrderHistoryPath, size)
	req, err := a.BuildSignedGET(ctx, path, timestampMs)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("apex: order-history request: %w", err)
	}
	body, err := ReadBody(resp)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("apex: order-history HTTP %d", resp.StatusCode)
	}
	var out struct {
		Data struct {
			Orders []HistoryOrder `json:"orders"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("apex: parse order-history: %w", err)
	}
	return out.Data.Orders, nil
}

// ── HTTP client (Safari/iOS TLS fingerprint, optional proxy) ───────────────

// NewHTTPClient creates a tls-client with the iOS Safari profile, matching the
// app's CFNetwork TLS fingerprint. Used for the mrr token, balance and history
// as well as for order submission.
func NewHTTPClient(proxyURL string, timeoutSeconds int) (tls_client.HttpClient, error) {
	if timeoutSeconds <= 0 {
		timeoutSeconds = 30
	}
	options := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(timeoutSeconds),
		tls_client.WithClientProfile(profiles.Safari_IOS_26_0),
		tls_client.WithNotFollowRedirects(),
		tls_client.WithInsecureSkipVerify(),
		tls_client.WithCookieJar(tls_client.NewCookieJar()),
	}
	if p := strings.TrimSpace(proxyURL); p != "" {
		options = append(options, tls_client.WithProxyUrl(p))
	}
	return tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
}
