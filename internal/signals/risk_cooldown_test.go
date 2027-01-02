package signals

import (
	"testing"
	"time"

	"github.com/kykira/ws-order-go/internal/config"
	"github.com/kykira/ws-order-go/internal/logs"
	"github.com/kykira/ws-order-go/internal/order"
)

// A platform risk rejection (ApeX RISK_NEED_CAPTCHA_TOKEN) must trigger
// fallback and must skip that account for the rest of this signal's fallback
// rounds instead of re-trying it in every round.
func TestRiskBlockedTriggersFallbackAndSkipsAccount(t *testing.T) {
	if !isFallbackError(order.ErrRiskBlocked) {
		t.Fatal("ErrRiskBlocked should trigger fallback")
	}
	if !isSkipAccountFallbackError(order.ErrRiskBlocked) {
		t.Fatal("ErrRiskBlocked should skip the account in fallback rounds")
	}
}

func TestRiskCooldownSkipsAccountThenExpires(t *testing.T) {
	logger := logs.NewLogger(50)
	proc := NewProcessor(nil, logger, nil)
	now := time.Now()
	proc.nowFunc = func() time.Time { return now }

	task := config.TaskConfig{
		ID: "apex-cd", Name: "ApeX", Type: "apex", Enabled: true,
		Auth: map[string]string{"riskCooldownSeconds": "60"},
	}
	sig := Signal{Action: "buy", Symbol: "ETHUSDT"}

	if ok, _ := proc.taskMatches(sig, "buy", task, false); !ok {
		t.Fatal("account should match before any cooldown")
	}
	proc.markRiskCooldown(task)
	if !proc.inRiskCooldown(task) {
		t.Fatal("expected account to be in cooldown")
	}
	if ok, _ := proc.taskMatches(sig, "buy", task, false); ok {
		t.Fatal("account must be skipped during cooldown")
	}
	now = now.Add(59 * time.Second)
	if ok, _ := proc.taskMatches(sig, "buy", task, false); ok {
		t.Fatal("account must still be skipped at 59s")
	}
	now = now.Add(2 * time.Second)
	if proc.inRiskCooldown(task) {
		t.Fatal("cooldown should expire after 60s")
	}
	if ok, _ := proc.taskMatches(sig, "buy", task, false); !ok {
		t.Fatal("account should match again after cooldown expires")
	}
}

func TestRiskCooldownDurationDefaultAndOverride(t *testing.T) {
	proc := NewProcessor(nil, logs.NewLogger(10), nil)
	if got := proc.riskCooldownFor(config.TaskConfig{}); got != riskCooldownDefault {
		t.Fatalf("default cooldown = %v, want %v", got, riskCooldownDefault)
	}
	withOverride := config.TaskConfig{Auth: map[string]string{"riskCooldownSeconds": "30"}}
	if got := proc.riskCooldownFor(withOverride); got != 30*time.Second {
		t.Fatalf("override cooldown = %v, want 30s", got)
	}
	badOverride := config.TaskConfig{Auth: map[string]string{"riskCooldownSeconds": "abc"}}
	if got := proc.riskCooldownFor(badOverride); got != riskCooldownDefault {
		t.Fatalf("invalid override cooldown = %v, want default %v", got, riskCooldownDefault)
	}
}
