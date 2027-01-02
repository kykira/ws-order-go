package order

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	http "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	"github.com/kykira/ws-order-go/internal/apex"
	"github.com/kykira/ws-order-go/internal/config"
	"github.com/kykira/ws-order-go/internal/logs"
	"github.com/kykira/ws-order-go/internal/orders"
)

// ErrRetryExhausted indicates the exchange rejected the order with a retryable
// error (e.g. TurboFlow 1021110 order too frequent, HiBT holding limit) and all
// local retries were exhausted.
var ErrRetryExhausted = errors.New("retryable order error exhausted after retries")

// ErrOrderLimitReached indicates the current account has reached the maximum
// number of open orders. The processor should switch to another account instead
// of retrying the same account many times.
var ErrOrderLimitReached = errors.New("order number limit reached for this account")

// ErrAccountUnavailable indicates the account itself is no longer usable,
// e.g. login status expired (100002001) or banned (93420004).
var ErrAccountUnavailable = errors.New("account unavailable or expired")

// ErrRiskBlocked indicates the platform's risk control rejected this account
// (e.g. ApeX keeps answering RISK_NEED_CAPTCHA_TOKEN). The processor should
// skip the account for the rest of this signal and cool it down before
// dispatching the next signal to it — hammering the account makes it worse.
var ErrRiskBlocked = errors.New("risk control blocked for this account")

// ErrSymbolNotSupported indicates the current account/exchange does not support
// the requested symbol (e.g. Binance 93420001 "Symbol not supported."). The
// processor should skip retries on this account and immediately fall back to
// the next available account.
var ErrSymbolNotSupported = errors.New("symbol not supported for this account")

// ErrMarketSuspended indicates the current account/exchange market is suspended
// (e.g. Binance 93420032 "Market suspended."). The processor should skip retries
// on this account and immediately fall back to the next available account.
var ErrMarketSuspended = errors.New("market suspended for this account")

type Client struct {
	logger      *logs.Logger
	clientsMu   sync.RWMutex
	httpClients map[string]tls_client.HttpClient

	// gatesMu guards taskGates, which spaces TurboFlow submissions per account.
	gatesMu   sync.Mutex
	taskGates map[string]*taskGate

	// recorder is optional and set once at startup; it feeds the order table.
	recorder *orders.Store

	// apexSigner produces the zkLink signature for ApeX event orders (Node
	// helper wrapping the original wasm signer). Pluggable for tests.
	apexSigner apex.PreimageSigner

	// apexTime caches the /api/v3/time offset per task so the order timestamp
	// follows the exchange clock (an anti-risk-control signal).
	apexTimeMu     sync.Mutex
	apexTimeOffset map[string]apexTimeEntry
}

type apexTimeEntry struct {
	offsetMs int64
	at       time.Time
}

// taskGate enforces a minimum interval between submissions to one account.
type taskGate struct {
	mu   sync.Mutex
	last time.Time
}

const turboflowSubmitInterval = 2 * time.Second

func NewClient(logger *logs.Logger) *Client {
	return &Client{
		logger:         logger,
		httpClients:    make(map[string]tls_client.HttpClient),
		taskGates:      make(map[string]*taskGate),
		apexSigner:     apex.DefaultSigner(),
		apexTimeOffset: make(map[string]apexTimeEntry),
	}
}

// SetApexSigner replaces the zkLink signer (tests use a stub).
func (c *Client) SetApexSigner(s apex.PreimageSigner) { c.apexSigner = s }

// gateFor returns the stable submit gate for one account/task id.
func (c *Client) gateFor(taskID string) *taskGate {
	c.gatesMu.Lock()
	defer c.gatesMu.Unlock()
	g := c.taskGates[taskID]
	if g == nil {
		g = &taskGate{}
		c.taskGates[taskID] = g
	}
	return g
}

// waitTaskGate blocks until at least gap has elapsed since the previous
// submission to this account, then records this submission's start time.
func (c *Client) waitTaskGate(ctx context.Context, taskID string, gap time.Duration) error {
	g := c.gateFor(taskID)
	g.mu.Lock()
	defer g.mu.Unlock()

	if !g.last.IsZero() {
		if d := gap - time.Since(g.last); d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	g.last = time.Now()
	return nil
}

// SetRecorder attaches the order-record store used by the web panel. Set it
// before any order is placed.
func (c *Client) SetRecorder(store *orders.Store) {
	c.recorder = store
}

// OpenPositions returns the number of currently open orders for taskID/period.
// It is used by random dispatch to prefer accounts with free 30m slots.
func (c *Client) OpenPositions(taskID, period string, since time.Time) int {
	if c == nil || c.recorder == nil {
		return 0
	}
	return c.recorder.OpenCount(taskID, period, since)
}

type PlaceOrderRequest struct {
	Amount     string
	Unit       string
	Action     string
	Symbol     string
	TickerType string
	Period     string
	Strategy   string
	IsTest     bool
	Source     string // "" normal, "fallback", "test"
}

// recordSource labels a record without duplicating the caller's bookkeeping.
func recordSource(req PlaceOrderRequest) string {
	if req.Source != "" {
		return req.Source
	}
	if req.IsTest {
		return "test"
	}
	return ""
}

func parsePeriodUnit(period string) (value int, unit byte, ok bool) {
	p := strings.ToLower(strings.TrimSpace(period))
	if p == "" {
		return 0, 0, false
	}
	i := 0
	for i < len(p) && p[i] >= '0' && p[i] <= '9' {
		i++
	}
	if i == 0 || i == len(p) {
		return 0, 0, false
	}
	n, err := strconv.Atoi(p[:i])
	if err != nil {
		return 0, 0, false
	}
	unitStr := strings.TrimSpace(p[i:])
	switch unitStr {
	case "s", "sec", "secs", "second", "seconds":
		return n, 's', true
	case "m", "min", "mins", "minute", "minutes":
		return n, 'm', true
	case "h", "hr", "hrs", "hour", "hours":
		return n, 'h', true
	default:
		return 0, 0, false
	}
}

func periodToSeconds(period string) string {
	p := strings.ToLower(strings.TrimSpace(period))
	switch p {
	case "30s":
		return "30"
	case "45s":
		return "45"
	}
	if n, unit, ok := parsePeriodUnit(p); ok {
		switch unit {
		case 's':
			return strconv.Itoa(n)
		case 'm':
			return strconv.Itoa(n * 60)
		case 'h':
			return strconv.Itoa(n * 3600)
		}
	}
	return strings.TrimSpace(period)
}

// periodToMinutes converts a period into the minutes-based duration used by
// HiBT's timeUnit field. Sub-minute periods that the platform cannot express in
// whole minutes are returned as fractional minutes (30s -> "0.5") so they are
// never silently mapped onto a longer contract by mistake.
func periodToMinutes(period string) string {
	p := strings.ToLower(strings.TrimSpace(period))
	switch p {
	case "30s":
		return "0.5"
	case "45s":
		return "0.75"
	}
	if n, unit, ok := parsePeriodUnit(p); ok {
		switch unit {
		case 'm':
			return strconv.Itoa(n)
		case 'h':
			return strconv.Itoa(n * 60)
		case 's':
			if n%60 == 0 {
				return strconv.Itoa(n / 60)
			}
		}
	}
	return strings.TrimSpace(period)
}

// jsonEscape renders s as the contents of a JSON string literal (without the
// surrounding quotes) so that signal-supplied values substituted into a request
// body cannot break out of their string and rewrite other order fields.
func jsonEscape(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return ""
	}
	return string(b[1 : len(b)-1])
}

// flexString accepts either a JSON string or number for fields that some
// platforms return inconsistently (e.g. Binance code="000000" vs HiBT code=500).
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*f = ""
		return nil
	}
	if s[0] == '"' {
		var v string
		if err := json.Unmarshal(data, &v); err != nil {
			return err
		}
		*f = flexString(v)
		return nil
	}
	*f = flexString(s)
	return nil
}

func (f flexString) String() string { return string(f) }

// bizResponse covers both Binance-style responses and common third-party
// success formats such as {"errno":"200","msg":"success"}.
type bizResponse struct {
	Code flexString `json:"code"`
	// Ok acks (webhooks) additionally report whether the order was queued and
	// whether it was a duplicate of an already accepted submission:
	// {"ok":true,"queued":true,"duplicate":false}  -> accepted
	// {"ok":true,"queued":false,"duplicate":true}  -> already submitted (success)
	// {"ok":true,"queued":false,"duplicate":false} -> accepted but dropped
	Ok        bool   `json:"ok"`
	Queued    *bool  `json:"queued"`
	Duplicate *bool  `json:"duplicate"`
	Success   bool   `json:"success"`
	Errno     string `json:"errno"`
	Msg       string `json:"msg"`
	Message   string `json:"message"`
}

func (b bizResponse) isSuccess() bool {
	if b.Ok {
		// "ok" alone is not enough: an ack that was neither queued nor a
		// duplicate means the upstream silently dropped the order, so it must
		// not be reported as success.
		if b.Queued != nil && !*b.Queued && !(b.Duplicate != nil && *b.Duplicate) {
			return false
		}
		return true
	}
	if b.Code == "000000" || b.Success {
		return true
	}
	if b.Errno == "200" || strings.EqualFold(strings.TrimSpace(b.Msg), "success") {
		return true
	}
	return false
}

// isHIBTHoldingLimit reports whether HiBT rejected the order because the
// current symbol/period already has the maximum allowed open positions.
func isHIBTHoldingLimit(b bizResponse) bool {
	msg := strings.ToLower(strings.TrimSpace(b.Message))
	return strings.Contains(msg, "最多允许持有") ||
		strings.Contains(msg, "持仓数量限制") ||
		strings.Contains(msg, "holding limit")
}

// isHIBTDuplicateOperation reports whether HiBT rejected the order because
// the account already submitted a similar request too recently.
func isHIBTDuplicateOperation(b bizResponse) bool {
	msg := strings.ToLower(strings.TrimSpace(b.Message))
	return strings.Contains(msg, "请勿重复操作") ||
		strings.Contains(msg, "重复操作") ||
		strings.Contains(msg, "duplicate operation")
}

// ClearCache removes all cached HTTP clients, forcing them to be recreated.
// Call this when configuration changes.
func (c *Client) ClearCache() {
	c.clientsMu.Lock()
	defer c.clientsMu.Unlock()
	c.httpClients = make(map[string]tls_client.HttpClient)
}

func isAccountUnavailableCode(code string) bool {
	return code == "100002001" || code == "93420004"
}

func isBinanceSymbolNotSupported(b bizResponse) bool {
	if string(b.Code) == "93420001" {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(b.Message))
	if strings.Contains(msg, "symbol not supported") {
		return true
	}
	alt := strings.ToLower(strings.TrimSpace(b.Msg))
	return strings.Contains(alt, "symbol not supported")
}

func isBinanceMarketSuspended(b bizResponse) bool {
	if string(b.Code) == "93420032" {
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(b.Message))
	if strings.Contains(msg, "market suspended") {
		return true
	}
	alt := strings.ToLower(strings.TrimSpace(b.Msg))
	return strings.Contains(alt, "market suspended")
}

// binanceTimeIncrement maps a period onto the Binance event-contract time
// increment. The second return value is false when the period has no supported
// mapping: callers must not fall back to a default contract, otherwise the
// order would be placed on the wrong product.
func binanceTimeIncrement(period string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "5m":
		return "FIVE_MINUTE", true
	case "15m":
		return "FIFTEEN_MINUTE", true
	case "30m":
		return "THIRTY_MINUTE", true
	case "1h":
		return "ONE_HOUR", true
	case "2h":
		return "TWO_HOUR", true
	case "4h":
		return "FOUR_HOUR", true
	default:
		return "", false
	}
}

// parseRandomDelay parses the per-account "random delay before ordering"
// setting used by Binance accounts. Accepted forms are "" / "0" (disabled),
// "5" (random 0-5s) and "3-8" (random 3-8s).
func parseRandomDelay(raw string) (min, max time.Duration, ok bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, 0, false
	}
	minSec, maxSec := 0, 0
	if i := strings.IndexAny(v, "-~"); i >= 0 {
		var err error
		minSec, err = strconv.Atoi(strings.TrimSpace(v[:i]))
		if err != nil {
			return 0, 0, false
		}
		maxSec, err = strconv.Atoi(strings.TrimSpace(v[i+1:]))
		if err != nil {
			return 0, 0, false
		}
	} else {
		var err error
		maxSec, err = strconv.Atoi(v)
		if err != nil {
			return 0, 0, false
		}
	}
	if minSec < 0 || maxSec <= 0 || minSec > maxSec {
		return 0, 0, false
	}
	return time.Duration(minSec) * time.Second, time.Duration(maxSec) * time.Second, true
}

// MaxRandomDelay returns the longest configured random delay for a task.
// Binance and ApeX accounts use it; callers add it to their order timeout so
// the wait is not cut short by the context deadline.
func MaxRandomDelay(task config.TaskConfig) time.Duration {
	if (task.Type != "binance" && task.Type != "apex") || task.RandomDelaySec == "" {
		return 0
	}
	_, max, ok := parseRandomDelay(task.RandomDelaySec)
	if !ok {
		return 0
	}
	return max
}

// randomDelay sleeps for a random duration before a Binance/ApeX order is sent,
// so that orders triggered by the same signal do not all fire at the same
// offset (a burst of identical-timing orders is a classic risk-control signal).
func (c *Client) randomDelay(ctx context.Context, task config.TaskConfig) error {
	if task.Type != "binance" && task.Type != "apex" {
		return nil
	}
	minDelay, maxDelay, ok := parseRandomDelay(task.RandomDelaySec)
	if !ok {
		return nil
	}
	delay := minDelay
	if spread := maxDelay - minDelay; spread > 0 {
		delay += time.Duration(rand.Int63n(int64(spread) + 1))
	}
	c.logger.Info("order", fmt.Sprintf("task=[%s] %s random delay %s (config=%s)", task.Name, task.Type, delay, task.RandomDelaySec))
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func hibtSymbol(symbol string) string {
	s := strings.ToLower(strings.TrimSpace(symbol))
	if strings.HasSuffix(s, "usdt") {
		return strings.TrimSuffix(s, "usdt") + "_usdt"
	}
	return s
}

// turboFlowDefaultSymbols is a built-in fallback for TurboFlow accounts that do
// not define task.Symbols. Without it, an ETH signal would fall back to the
// account's biz-pf (often the BTC pair) and be sent as a BTC order.
var turboFlowDefaultSymbols = map[string]map[string]string{
	"BTCUSDT": {
		"coin_code":   "1",
		"pair_id":     "6",
		"pool_id":     "1",
		"return_rate": "85",
	},
	"ETHUSDT": {
		"coin_code":   "1",
		"pair_id":     "5",
		"pool_id":     "11",
		"return_rate": "85",
	},
}

// urlOverrideForTests lets tests redirect a built-in account type to a local
// httptest server. It is always empty in production.
var urlOverrideForTests = map[string]string{}

func defaultURLForType(accountType string) string {
	if override := urlOverrideForTests[accountType]; override != "" {
		return override
	}
	switch accountType {
	case "hibt":
		return "https://api.hibt0.com/option/option-order/place?v={{v}}"
	case "turboflow":
		return "https://apis.turboflow.xyz/account/pm/order/submit"
	case "binance":
		return "https://www.binance.com/bapi/futures/v2/private/future/event-contract/place-order"
	default:
		return ""
	}
}

func defaultBodyForType(accountType string) string {
	switch accountType {
	case "hibt":
		return "amount={{amount}}&direction={{action}}&symbol={{hibt_symbol}}&timeUnit={{timeUnit}}&langCode=zh_CN"
	case "turboflow":
		return `{"account_id":"{{account_id}}","amount":"{{amount}}","coin_code":"{{coin_code}}","duration":{{duration}},"order_way":{{action}},"pair_id":"{{pair_id}}","pool_id":{{pool_id}},"return_rate":{{return_rate}}}`
	case "binance":
		return `{"direction":"{{action}}","timeIncrements":"{{binance_time}}","orderAmount":{{amount}},"payoutRatio":0.85,"walletType":"UM","symbolName":"{{symbol}}"}`
	default:
		return ""
	}
}

func defaultHeadersForType(task config.TaskConfig) string {
	switch task.Type {
	case "turboflow":
		return strings.TrimSpace(fmt.Sprintf("accept: application/json, text/plain, */*\nauthorization: %s\nUser-Agent: Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/151.0.0.0 Safari/537.36\nbiz-pf: %s\ncontent-type: application/json\nlang: zh-cn\nuid: %s\norigin: https://www.turboflow.xyz\nreferer: https://www.turboflow.xyz/",
			task.Auth["authorization"], task.Auth["biz-pf"], task.Auth["uid"]))
	case "hibt":
		return strings.TrimSpace(fmt.Sprintf("accept: application/json, text/plain, */*\nclient-type: web\ncontent-type: application/x-www-form-urlencoded\nfuture_source: 1\nhc-language: zh_CN\nhc-platform: web\nlang: zh_CN\norigin: https://hibt.com\nplatform: PC\nreferer: https://hibt.com/\nuser-agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36\nauthorization: %s\nx-auth-token: %s",
			task.Auth["authorization"], task.Auth["x-auth-token"]))
	case "binance":
		return strings.TrimSpace(fmt.Sprintf("content-type: application/json\nclienttype: web\ncsrftoken: %s\nCookie: p20t=%s",
			task.Auth["csrftoken"], task.Auth["p20t"]))
	default:
		return ""
	}
}

func (c *Client) PlaceOrder(ctx context.Context, task config.TaskConfig, req PlaceOrderRequest) (err error) {
	// Binance accounts may configure a random delay before the order is sent.
	if err := c.randomDelay(ctx, task); err != nil {
		return err
	}

	// ApeX Omni event contracts: the body carries a zkLink MuSig signature and
	// a freshly minted reCAPTCHA token, so it is built in code instead of via
	// the template path.
	if task.Type == "apex" {
		return c.placeApexOrder(ctx, task, req)
	}

	// Resolve dynamic action value
	actVal := req.Action
	if req.Action == "buy" && task.ValueBuy != "" {
		actVal = task.ValueBuy
	} else if req.Action == "sell" && task.ValueSell != "" {
		actVal = task.ValueSell
	}

	// Template replacement
	accountID := task.Auth["account_id"]
	if accountID == "" {
		accountID = task.Auth["uid"]
	}
	authToken := task.Auth["authorization"]
	if authToken == "" {
		authToken = task.Auth["x-auth-token"]
	}
	v := task.Auth["v"]
	hibtSym := hibtSymbol(req.Symbol)

	bodyStr := defaultBodyForType(task.Type)
	urlStr := defaultURLForType(task.Type)
	headersStr := defaultHeadersForType(task)
	if task.Type == "raw" {
		bodyStr = task.Body
		urlStr = task.APIUrl
		headersStr = task.Headers
	}
	// Pre-substitution body: JSON validity is only enforced for templates that
	// are meant to be JSON documents.
	bodyTemplate := bodyStr

	bizPf := task.Auth["biz-pf"]
	symParams := task.Symbols[req.Symbol]
	if symParams == nil && task.Type == "turboflow" {
		symParams = turboFlowDefaultSymbols[strings.ToUpper(strings.TrimSpace(req.Symbol))]
	}
	coinCode := "1"
	pairID := bizPf
	poolID := "1"
	returnRate := "85"
	duration := periodToSeconds(req.Period)
	if symParams != nil {
		if symParams["coin_code"] != "" {
			coinCode = symParams["coin_code"]
		}
		if symParams["pair_id"] != "" {
			pairID = symParams["pair_id"]
		}
		if symParams["pool_id"] != "" {
			poolID = symParams["pool_id"]
		}
		if symParams["return_rate"] != "" {
			returnRate = symParams["return_rate"]
		}
	}
	binanceTime, binanceTimeKnown := binanceTimeIncrement(req.Period)
	if !binanceTimeKnown {
		if task.Type == "binance" {
			err := fmt.Errorf("binance: unsupported period %q (supported: 5m, 15m, 30m, 1h, 2h, 4h); refusing to place an order on an unknown time increment", req.Period)
			c.logger.Error("order", fmt.Sprintf("task=[%s] %v", task.Name, err))
			return err
		}
		// Non-binance templates only carry this as an opaque placeholder; keep
		// the historical value there since no contract depends on it.
		binanceTime = "THIRTY_MINUTE"
	}

	// Values substituted into the body are JSON-escaped so a signal-supplied
	// value (e.g. Amount) cannot break out of its string literal and rewrite
	// other order fields. Numeric positions stay valid for numeric input and
	// turn garbage into a malformed body that is rejected before sending.
	bodyStr = strings.ReplaceAll(bodyStr, "{{amount}}", jsonEscape(req.Amount))
	bodyStr = strings.ReplaceAll(bodyStr, "{{unit}}", jsonEscape(req.Unit))
	bodyStr = strings.ReplaceAll(bodyStr, "{{action}}", jsonEscape(actVal))
	bodyStr = strings.ReplaceAll(bodyStr, "{{symbol}}", jsonEscape(req.Symbol))
	bodyStr = strings.ReplaceAll(bodyStr, "{{hibt_symbol}}", jsonEscape(hibtSym))
	bodyStr = strings.ReplaceAll(bodyStr, "{{v}}", jsonEscape(v))
	bodyStr = strings.ReplaceAll(bodyStr, "{{tickerType}}", jsonEscape(req.TickerType))
	// Alias for backward compatibility
	bodyStr = strings.ReplaceAll(bodyStr, "{{direction}}", jsonEscape(actVal))
	// Strategy/platform period fields
	bodyStr = strings.ReplaceAll(bodyStr, "{{period}}", jsonEscape(strings.TrimSpace(req.Period)))
	bodyStr = strings.ReplaceAll(bodyStr, "{{duration}}", jsonEscape(duration))
	bodyStr = strings.ReplaceAll(bodyStr, "{{timeUnit}}", jsonEscape(periodToMinutes(req.Period)))
	bodyStr = strings.ReplaceAll(bodyStr, "{{binance_time}}", jsonEscape(binanceTime))
	bodyStr = strings.ReplaceAll(bodyStr, "{{account_id}}", jsonEscape(accountID))
	bodyStr = strings.ReplaceAll(bodyStr, "{{uid}}", jsonEscape(accountID))
	bodyStr = strings.ReplaceAll(bodyStr, "{{biz_pf}}", jsonEscape(bizPf))
	bodyStr = strings.ReplaceAll(bodyStr, "{{coin_code}}", jsonEscape(coinCode))
	bodyStr = strings.ReplaceAll(bodyStr, "{{pair_id}}", jsonEscape(pairID))
	bodyStr = strings.ReplaceAll(bodyStr, "{{pool_id}}", jsonEscape(poolID))
	bodyStr = strings.ReplaceAll(bodyStr, "{{return_rate}}", jsonEscape(returnRate))
	bodyStr = strings.ReplaceAll(bodyStr, "{{token}}", jsonEscape(authToken))

	// URL placeholders are query-string values: escape them uniformly. Built-in
	// templates only use {{v}} in the query, no placeholder sits in the
	// path/authority, so nothing is escaped twice.
	urlStr = strings.ReplaceAll(urlStr, "{{amount}}", url.QueryEscape(req.Amount))
	urlStr = strings.ReplaceAll(urlStr, "{{unit}}", url.QueryEscape(req.Unit))
	urlStr = strings.ReplaceAll(urlStr, "{{action}}", url.QueryEscape(actVal))
	urlStr = strings.ReplaceAll(urlStr, "{{symbol}}", url.QueryEscape(req.Symbol))
	urlStr = strings.ReplaceAll(urlStr, "{{hibt_symbol}}", url.QueryEscape(hibtSym))
	urlStr = strings.ReplaceAll(urlStr, "{{v}}", url.QueryEscape(v))
	urlStr = strings.ReplaceAll(urlStr, "{{tickerType}}", url.QueryEscape(req.TickerType))
	// Alias for backward compatibility
	urlStr = strings.ReplaceAll(urlStr, "{{direction}}", url.QueryEscape(actVal))
	urlStr = strings.ReplaceAll(urlStr, "{{period}}", url.QueryEscape(strings.TrimSpace(req.Period)))
	urlStr = strings.ReplaceAll(urlStr, "{{duration}}", url.QueryEscape(duration))
	urlStr = strings.ReplaceAll(urlStr, "{{timeUnit}}", url.QueryEscape(periodToMinutes(req.Period)))
	urlStr = strings.ReplaceAll(urlStr, "{{binance_time}}", url.QueryEscape(binanceTime))
	urlStr = strings.ReplaceAll(urlStr, "{{account_id}}", url.QueryEscape(accountID))
	urlStr = strings.ReplaceAll(urlStr, "{{uid}}", url.QueryEscape(accountID))
	urlStr = strings.ReplaceAll(urlStr, "{{biz_pf}}", url.QueryEscape(bizPf))
	urlStr = strings.ReplaceAll(urlStr, "{{coin_code}}", url.QueryEscape(coinCode))
	urlStr = strings.ReplaceAll(urlStr, "{{pair_id}}", url.QueryEscape(pairID))
	urlStr = strings.ReplaceAll(urlStr, "{{pool_id}}", url.QueryEscape(poolID))
	urlStr = strings.ReplaceAll(urlStr, "{{return_rate}}", url.QueryEscape(returnRate))
	urlStr = strings.ReplaceAll(urlStr, "{{token}}", url.QueryEscape(authToken))

	method := "POST"
	if task.Type == "raw" && strings.TrimSpace(task.Method) != "" {
		method = strings.ToUpper(strings.TrimSpace(task.Method))
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, urlStr, strings.NewReader(bodyStr))
	if err != nil {
		c.logger.Error("order", fmt.Sprintf("create request error: %v", err))
		return err
	}
	// Allow body re-reading for retries
	httpReq.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(bodyStr)), nil
	}

	httpReq.Header = http.Header{
		"User-Agent":      {"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36"},
		"accept":          {"*/*"},
		"Accept-Language": {"zh-CN,zh;q=0.9,en;q=0.8"},
		"Accept-Encoding": {"gzip, deflate, br, zstd"},
		"Cache-Control":   {"no-cache"},
		"Origin":          {"https://www.binance.com"},
		"Referer":         {"https://www.binance.com/"},
		"Sec-Fetch-Site":  {"cross-site"},
		"Sec-Fetch-Mode":  {"cors"},
		"Sec-Fetch-Dest":  {"empty"},
		http.HeaderOrderKey: {
			"User-Agent",
			"accept",
			"Accept-Encoding",
			"Cache-Control",
			"Origin",
			"Referer",
			"Sec-Fetch-Site",
			"Sec-Fetch-Mode",
			"Sec-Fetch-Dest",
		},
	}
	// Parse Headers
	lines := strings.Split(headersStr, "\n")
	headerOrder := httpReq.Header[http.HeaderOrderKey]
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k != "" {
			httpReq.Header.Set(k, v)
			headerOrder = append(headerOrder, k)
		}
	}
	httpReq.Header[http.HeaderOrderKey] = headerOrder

	tag := ""
	if req.IsTest {
		tag = "[TEST] "
	}

	strategyPart := ""
	if req.Strategy != "" {
		strategyPart = fmt.Sprintf(" strategy=[%s]", req.Strategy)
	}

	// An order body that references the amount must not be sent with an empty
	// amount: in a quoted position that still produces valid JSON
	// (`"amount":""`), so the JSON check below would not catch it.
	if task.Type != "raw" && strings.Contains(bodyTemplate, "{{amount}}") && strings.TrimSpace(req.Amount) == "" {
		c.logger.Error("order", fmt.Sprintf("%stask=[%s]%s refusing to send order with an empty amount (symbol=%s period=%q)",
			tag, task.Name, strategyPart, req.Symbol, req.Period))
		return fmt.Errorf("refusing to send %s order with an empty amount (symbol=%s period=%q)", task.Type, req.Symbol, req.Period)
	}

	// Refuse to send a JSON-bodied order whose substitutions produced invalid
	// JSON (e.g. an empty amount/period leaving `"duration":,`). Nothing is sent
	// in that case: a malformed body would otherwise be answered with an opaque
	// 4xx/5xx or, worse, be accepted partially.
	if task.Type != "raw" && strings.HasPrefix(strings.TrimSpace(bodyTemplate), "{") && !json.Valid([]byte(bodyStr)) {
		c.logger.Error("order", fmt.Sprintf("%stask=[%s]%s refusing to send malformed order body (period=%q amount=%q): %s",
			tag, task.Name, strategyPart, req.Period, req.Amount, bodyStr))
		return fmt.Errorf("refusing to send malformed %s order body (invalid JSON after substitution, period=%q amount=%q): %s",
			task.Type, req.Period, req.Amount, bodyStr)
	}

	// Record every real send attempt for the panel's order table.
	recorder := c.recorder
	var recordID int64
	if recorder != nil {
		recordID = recorder.Begin(orders.Record{
			Account:  task.Name,
			TaskID:   task.ID,
			Strategy: req.Strategy,
			Action:   req.Action,
			Symbol:   req.Symbol,
			Period:   req.Period,
			Amount:   req.Amount,
			Platform: task.Type,
			Source:   recordSource(req),
		})
		defer func() {
			recorder.Update(recordID, func(r *orders.Record) {
				if err == nil {
					r.Status = orders.StatusSuccess
					return
				}
				r.Status = orders.StatusFailed
				r.Error = err.Error()
			})
		}()
	}

	c.logger.Info("order", fmt.Sprintf("%stask=[%s]%s START %s %s\nBody: %s",
		tag, task.Name, strategyPart, method, urlStr, bodyStr))

	httpClient, err := c.httpClientForTask(task)
	if err != nil {
		c.logger.Error("order", fmt.Sprintf("%stask=[%s] http client error: %v", tag, task.Name, err))
		return err
	}

	// Retryable business errors:
	// - TurboFlow 1021110 (same account submitted too frequently)
	// - HiBT holding-limit (max open orders for the current symbol/period)
	// - HiBT duplicate-operation (same account requested too soon)
	// These retry on a fixed 1s interval for up to 7 retries (~7s); after the
	// retries are exhausted the processor falls back to another account.
	// Binance 93420018 (open order number limit) skips retries and triggers the
	// multi-account fallback immediately.
	maxRetries := 8 // initial + 7 retries
	sawRetryable := false
	var lastRespBody []byte
	var lastStatusCode int
	for attempt := 0; attempt < maxRetries; attempt++ {
		if attempt > 0 {
			delay := time.Second
			c.logger.Info("order", fmt.Sprintf("%stask=[%s] retry %d/%d after %v", tag, task.Name, attempt, maxRetries-1, delay))
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				if sawRetryable {
					return fmt.Errorf("%w: context deadline exceeded after retryable error retries", ErrRetryExhausted)
				}
				return ctx.Err()
			case <-timer.C:
			}
			// Reset request body for retry
			httpReq.Body = io.NopCloser(strings.NewReader(bodyStr))
		}

		if recorder != nil {
			recorder.Update(recordID, func(r *orders.Record) {
				r.Attempts = attempt + 1
			})
		}
		// Space TurboFlow submissions per account so concurrent strategies do
		// not hit the exchange's "submitted too frequently" (1021110) limit.
		if task.Type == "turboflow" {
			if err := c.waitTaskGate(ctx, task.ID, turboflowSubmitInterval); err != nil {
				if sawRetryable {
					return fmt.Errorf("%w: context deadline exceeded while waiting for the account submit slot", ErrRetryExhausted)
				}
				return err
			}
		}
		resp, doErr := httpClient.Do(httpReq)
		if doErr != nil {
			if sawRetryable && errors.Is(doErr, context.DeadlineExceeded) {
				return fmt.Errorf("%w: http request deadline exceeded after retryable error retries", ErrRetryExhausted)
			}
			c.logger.Error("order", fmt.Sprintf("%stask=[%s] http error (attempt %d): %v", tag, task.Name, attempt+1, doErr))
			return doErr
		}

		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		lastRespBody = respBody
		lastStatusCode = resp.StatusCode

		if recorder != nil {
			recorder.Update(recordID, func(r *orders.Record) {
				r.HTTPStatus = resp.StatusCode
			})
		}

		c.logger.Info("order", fmt.Sprintf("%stask=[%s]%s FINISH status=%d\nResponse: %s", tag, task.Name, strategyPart, resp.StatusCode, string(respBody)))

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			var bizResp bizResponse
			if json.Unmarshal(respBody, &bizResp) == nil {
				if recorder != nil {
					msg := bizResp.Msg
					if msg == "" {
						msg = bizResp.Message
					}
					recorder.Update(recordID, func(r *orders.Record) {
						r.Code = string(bizResp.Code)
						r.Message = msg
					})
				}
				if bizResp.Code == "93420018" {
					c.logger.Info("order", fmt.Sprintf("%stask=[%s] order-number limit reached, fallback immediately", tag, task.Name))
					return fmt.Errorf("%w: binance error code=%s", ErrOrderLimitReached, string(bizResp.Code))
				}
				if task.Type == "binance" && isBinanceSymbolNotSupported(bizResp) {
					msg := bizResp.Message
					if msg == "" {
						msg = bizResp.Msg
					}
					c.logger.Info("order", fmt.Sprintf("%stask=[%s] symbol not supported (code=%s message=%q), fallback immediately", tag, task.Name, string(bizResp.Code), msg))
					return fmt.Errorf("%w: binance error code=%s message=%q", ErrSymbolNotSupported, string(bizResp.Code), msg)
				}
				if task.Type == "binance" && isBinanceMarketSuspended(bizResp) {
					msg := bizResp.Message
					if msg == "" {
						msg = bizResp.Msg
					}
					c.logger.Info("order", fmt.Sprintf("%stask=[%s] market suspended (code=%s message=%q), fallback immediately", tag, task.Name, string(bizResp.Code), msg))
					return fmt.Errorf("%w: binance error code=%s message=%q", ErrMarketSuspended, string(bizResp.Code), msg)
				}
				if bizResp.Errno == "1021110" || (task.Type == "hibt" && (isHIBTHoldingLimit(bizResp) || isHIBTDuplicateOperation(bizResp))) {
					sawRetryable = true
					if recorder != nil {
						recorder.Update(recordID, func(r *orders.Record) { r.Status = orders.StatusRetrying })
					}
					c.logger.Info("order", fmt.Sprintf("%stask=[%s] retryable error code=%s errno=%s, will retry", tag, task.Name, bizResp.Code, bizResp.Errno))
					continue
				}
				if bizResp.isSuccess() {
					return nil
				}
				if isAccountUnavailableCode(string(bizResp.Code)) {
					c.logger.Error("order", fmt.Sprintf("%stask=[%s] business error code=%s (account unavailable/expired)", tag, task.Name, bizResp.Code))
					return fmt.Errorf("%w: binance error code=%s", ErrAccountUnavailable, string(bizResp.Code))
				}
				// Other business error — don't retry
				c.logger.Error("order", fmt.Sprintf("%stask=[%s] business error code=%s msg=%q message=%q", tag, task.Name, string(bizResp.Code), bizResp.Msg, bizResp.Message))
				return fmt.Errorf("business error code=%s msg=%q message=%q", string(bizResp.Code), bizResp.Msg, bizResp.Message)
			}
			// A 2xx whose body is not a JSON business response (WAF/HTML page,
			// empty or truncated body, unexpected field types) proves nothing:
			// only raw webhook tasks accept an arbitrary 2xx body as success.
			if task.Type == "raw" {
				return nil
			}
			snippet := respBody
			if len(snippet) > 200 {
				snippet = snippet[:200]
			}
			c.logger.Error("order", fmt.Sprintf("%stask=[%s] unparseable 2xx response status=%d body=%q, not treating as success",
				tag, task.Name, resp.StatusCode, string(snippet)))
			return fmt.Errorf("unexpected 2xx response with unparseable body (type=%s status=%d body=%q)", task.Type, resp.StatusCode, string(snippet))
		}

		var bizResp bizResponse
		if json.Unmarshal(respBody, &bizResp) == nil {
			if recorder != nil {
				msg := bizResp.Msg
				if msg == "" {
					msg = bizResp.Message
				}
				recorder.Update(recordID, func(r *orders.Record) {
					r.Code = string(bizResp.Code)
					r.Message = msg
				})
			}
			if task.Type == "binance" && isBinanceSymbolNotSupported(bizResp) {
				msg := bizResp.Message
				if msg == "" {
					msg = bizResp.Msg
				}
				c.logger.Info("order", fmt.Sprintf("%stask=[%s] symbol not supported (status=%d code=%s message=%q), fallback immediately", tag, task.Name, resp.StatusCode, string(bizResp.Code), msg))
				return fmt.Errorf("%w: status=%d binance error code=%s message=%q", ErrSymbolNotSupported, resp.StatusCode, string(bizResp.Code), msg)
			}
			if task.Type == "binance" && isBinanceMarketSuspended(bizResp) {
				msg := bizResp.Message
				if msg == "" {
					msg = bizResp.Msg
				}
				c.logger.Info("order", fmt.Sprintf("%stask=[%s] market suspended (status=%d code=%s message=%q), fallback immediately", tag, task.Name, resp.StatusCode, string(bizResp.Code), msg))
				return fmt.Errorf("%w: status=%d binance error code=%s message=%q", ErrMarketSuspended, resp.StatusCode, string(bizResp.Code), msg)
			}
			if isAccountUnavailableCode(string(bizResp.Code)) {
				c.logger.Error("order", fmt.Sprintf("%stask=[%s] account unavailable/expired status=%d code=%s", tag, task.Name, resp.StatusCode, string(bizResp.Code)))
				return fmt.Errorf("%w: status=%d binance error code=%s", ErrAccountUnavailable, resp.StatusCode, string(bizResp.Code))
			}
		}

		return fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	c.logger.Error("order", fmt.Sprintf("%stask=[%s] max retries exhausted, last status=%d body=%s",
		tag, task.Name, lastStatusCode, string(lastRespBody)))
	return fmt.Errorf("%w: max retries (%d) exhausted on retryable error", ErrRetryExhausted, maxRetries)
}

func (c *Client) httpClientForTask(task config.TaskConfig) (tls_client.HttpClient, error) {
	c.clientsMu.RLock()
	client, exists := c.httpClients[task.ID]
	c.clientsMu.RUnlock()
	if exists {
		return client, nil
	}

	c.clientsMu.Lock()
	defer c.clientsMu.Unlock()
	// Double check
	if client, exists := c.httpClients[task.ID]; exists {
		return client, nil
	}

	// 直接创建客户端
	jar := tls_client.NewCookieJar()
	profile := profiles.Chrome_144
	if task.Type == "apex" {
		// The ApeX iOS app speaks CFNetwork/iOS TLS; keep the fingerprint
		// consistent with the app User-Agent we send on order requests.
		profile = profiles.Safari_IOS_26_0
	}
	options := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(30),
		tls_client.WithClientProfile(profile),
		tls_client.WithNotFollowRedirects(),
		tls_client.WithInsecureSkipVerify(),
		tls_client.WithCookieJar(jar),
	}
	if task.Type == "apex" {
		if proxyURL := strings.TrimSpace(task.Auth["proxy"]); proxyURL != "" {
			options = append(options, tls_client.WithProxyUrl(proxyURL))
		}
	}
	// apis.turboflow.xyz now negotiates h2 via ALPN, but tls-client's transport
	// speaks HTTP/1.1, so the h2 SETTINGS frame is parsed as a malformed HTTP/1.x
	// response. Force HTTP/1.1 for TurboFlow order submissions.
	if task.Type == "turboflow" {
		options = append(options, tls_client.WithForceHttp1())
	}

	newClient, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
	if err != nil {
		log.Println(err)
		return nil, fmt.Errorf("create new http client error: %v", err)
	}

	c.httpClients[task.ID] = newClient
	return newClient, nil
}
