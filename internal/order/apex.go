package order

import (
	"context"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/kykira/ws-order-go/internal/apex"
	"github.com/kykira/ws-order-go/internal/config"
	"github.com/kykira/ws-order-go/internal/orders"
)

// apexMaxAttempts is how many fresh reCAPTCHA tokens an apex order may consume
// before the account is considered risk-rejected. The risk engine's answer is
// account/IP-level rather than token-instance-level, so one retry is enough;
// the processor then skips the account and cools it down (ErrRiskBlocked).
const apexMaxAttempts = 2

// placeApexOrder submits one ApeX Omni event-contract order.
//
// Per attempt it:
//  1. mints a new single-use reCAPTCHA Enterprise token (replay of the app's
//     "mrr" request) — tokens expire after ~120 s and cannot be reused;
//  2. takes the exchange clock (/api/v3/time) and stamps it in milliseconds;
//  3. signs the zkLink preimage with the account's L1 signature (wasm signer);
//  4. computes APEX-SIGNATURE over timestamp+POST+path+sorted qs;
//  5. POSTs form-urlencoded with the iOS app header set/order.
//
// A risk-control answer (RISK_NEED_CAPTCHA_TOKEN) is retried with a brand-new
// clientOrderId + captcha token (a bounded backoff); other errors return.
func (c *Client) placeApexOrder(ctx context.Context, task config.TaskConfig, req PlaceOrderRequest) (err error) {
	tag := ""
	if req.IsTest {
		tag = "[TEST] "
	}
	strategyPart := ""
	if req.Strategy != "" {
		strategyPart = fmt.Sprintf(" strategy=[%s]", req.Strategy)
	}

	acc, err := apex.AccountFromTask(task)
	if err != nil {
		c.logger.Error("order", fmt.Sprintf("%stask=[%s] apex config error: %v", tag, task.Name, err))
		return err
	}

	// symbol → contractId mapping (task.symbols["ETHUSDT"] = {"contractId":"11"}).
	contractID := ""
	symbol := strings.TrimSpace(req.Symbol)
	if m := task.Symbols[symbol]; m != nil {
		contractID = firstNonEmptyStr(m["contractId"], m["contract_id"], m["contractID"])
	}
	if contractID == "" {
		if m := task.Symbols[strings.ToUpper(symbol)]; m != nil {
			contractID = firstNonEmptyStr(m["contractId"], m["contract_id"], m["contractID"])
		}
	}
	if contractID == "" {
		return fmt.Errorf("%w: apex: symbol %q has no contractId mapping in task.symbols", ErrSymbolNotSupported, req.Symbol)
	}

	periodSec := periodToSeconds(req.Period)
	if n, e := strconv.Atoi(periodSec); e != nil || n <= 0 {
		return fmt.Errorf("apex: unsupported period %q (want e.g. 3m, 5m, 15m, 1h)", req.Period)
	}

	amount := strings.TrimSpace(req.Amount)
	if amount == "" {
		return fmt.Errorf("apex: refusing to send order with empty amount (symbol=%s period=%q)", req.Symbol, req.Period)
	}
	if v, e := strconv.ParseFloat(amount, 64); e != nil || v <= 0 {
		return fmt.Errorf("apex: invalid amount %q", amount)
	}

	direction := apex.DirectionPut
	if strings.EqualFold(strings.TrimSpace(req.Action), "buy") {
		direction = apex.DirectionCall
	}

	hc, err := c.httpClientForTask(task)
	if err != nil {
		c.logger.Error("order", fmt.Sprintf("%stask=[%s] http client error: %v", tag, task.Name, err))
		return err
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

	var lastRiskErr error
	for attempt := 1; attempt <= apexMaxAttempts; attempt++ {
		if attempt > 1 {
			// Bounded backoff with jitter: a retry storm right after a risk
			// rejection is exactly what the risk engine is looking for.
			delay := time.Duration(attempt-1)*350*time.Millisecond + time.Duration(rand.Intn(200))*time.Millisecond
			c.logger.Info("order", fmt.Sprintf("%stask=[%s] apex retry %d/%d after %v", tag, task.Name, attempt, apexMaxAttempts, delay))
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return fmt.Errorf("%w: apex context deadline during retry", ErrRetryExhausted)
			case <-timer.C:
			}
		}
		if recorder != nil {
			recorder.Update(recordID, func(r *orders.Record) { r.Attempts = attempt })
		}

		captchaToken, e := acc.CaptchaToken(ctx, hc)
		if e != nil {
			c.logger.Error("order", fmt.Sprintf("%stask=[%s] apex captcha refresh error: %v", tag, task.Name, e))
			return e
		}

		ts := c.apexNowMs(ctx, task.ID, hc, acc)
		httpReq, clientOrderID, e := acc.BuildOrderRequest(ctx, apex.OrderInput{
			ContractID:   contractID,
			PeriodSec:    periodSec,
			Direction:    direction,
			Amount:       amount,
			NowMs:        ts,
			CaptchaToken: captchaToken,
		}, c.apexSigner)
		if e != nil {
			c.logger.Error("order", fmt.Sprintf("%stask=[%s] apex build request error: %v", tag, task.Name, e))
			return e
		}
		if recorder != nil {
			// Remember the clientOrderId of this attempt so the settle poller can
			// match the order-history entry exactly (no amount/time heuristic).
			recorder.Update(recordID, func(r *orders.Record) { r.ClientOrderID = clientOrderID })
		}

		c.logger.Info("order", fmt.Sprintf("%stask=[%s]%s apex START amount=%s contract=%s period=%ss direction=%s clientOrderId=%s try=%d",
			tag, task.Name, strategyPart, amount, contractID, periodSec, direction, clientOrderID, attempt))

		resp, e := hc.Do(httpReq)
		if e != nil {
			c.logger.Error("order", fmt.Sprintf("%stask=[%s] http error (attempt %d): %v", tag, task.Name, attempt, e))
			return e
		}
		body, e := apex.ReadBody(resp)
		if e != nil {
			c.logger.Error("order", fmt.Sprintf("%stask=[%s] read response error (attempt %d): %v", tag, task.Name, attempt, e))
			return e
		}
		if recorder != nil {
			recorder.Update(recordID, func(r *orders.Record) { r.HTTPStatus = resp.StatusCode })
		}
		snippet := string(body)
		if len(snippet) > 600 {
			snippet = snippet[:600]
		}
		c.logger.Info("order", fmt.Sprintf("%stask=[%s]%s apex FINISH status=%d\nResponse: %s", tag, task.Name, strategyPart, resp.StatusCode, snippet))

		orderID, risk, perr := apex.ParseOrderResponse(resp.StatusCode, body)
		if perr == nil {
			if recorder != nil {
				recorder.Update(recordID, func(r *orders.Record) {
					r.Code = "0"
					r.Message = orderID
				})
			}
			return nil
		}
		if risk {
			lastRiskErr = perr
			c.logger.Info("order", fmt.Sprintf("%stask=[%s] apex risk control rejected the captcha token (attempt %d/%d): %v",
				tag, task.Name, attempt, apexMaxAttempts, perr))
			if recorder != nil {
				recorder.Update(recordID, func(r *orders.Record) {
					r.Status = orders.StatusRetrying
					r.Code = apex.RiskKey
					r.Message = perr.Error()
				})
			}
			continue
		}
		if recorder != nil {
			recorder.Update(recordID, func(r *orders.Record) {
				r.Message = perr.Error()
			})
		}
		c.logger.Error("order", fmt.Sprintf("%stask=[%s] apex business error: %v", tag, task.Name, perr))
		return perr
	}

	return fmt.Errorf("%w: apex risk control rejected %d fresh captcha tokens: %v", ErrRiskBlocked, apexMaxAttempts, lastRiskErr)
}

// apexNowMs returns the exchange-adjusted clock in milliseconds. The offset is
// cached for 30 s per task; on failure the local clock is used.
func (c *Client) apexNowMs(ctx context.Context, taskID string, hc apex.Doer, acc *apex.Account) int64 {
	now := time.Now()
	c.apexTimeMu.Lock()
	entry, ok := c.apexTimeOffset[taskID]
	c.apexTimeMu.Unlock()
	if ok && now.Sub(entry.at) < 30*time.Second {
		return now.UnixMilli() + entry.offsetMs
	}
	srvMs, err := apex.FetchServerTime(ctx, hc, acc.AppUA)
	if err != nil || srvMs <= 0 {
		return now.UnixMilli()
	}
	offset := srvMs - now.UnixMilli()
	c.apexTimeMu.Lock()
	if c.apexTimeOffset == nil {
		c.apexTimeOffset = make(map[string]apexTimeEntry)
	}
	c.apexTimeOffset[taskID] = apexTimeEntry{offsetMs: offset, at: now}
	c.apexTimeMu.Unlock()
	return now.UnixMilli() + offset
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
