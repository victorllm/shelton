package gateway

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type limiterClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *limiterClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *limiterClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newLimiterClock() *limiterClock {
	return &limiterClock{now: time.Unix(1_800_000_000, 0).UTC()}
}

func TestInboundRateLimiterValidation(t *testing.T) {
	if _, err := NewInboundRateLimiter(InboundRateLimiterOptions{PrincipalPerMinute: -1}); err == nil {
		t.Fatal("negative principal rate accepted")
	}
	if _, err := NewInboundRateLimiter(InboundRateLimiterOptions{MaxKeys: -1}); err == nil {
		t.Fatal("negative key bound accepted")
	}
	if _, err := NewInboundRateLimiter(InboundRateLimiterOptions{}); err != nil {
		t.Fatalf("defaults rejected: %v", err)
	}
}

func TestInboundRateLimiterPrincipalBudget(t *testing.T) {
	clock := newLimiterClock()
	limiter, err := NewInboundRateLimiter(InboundRateLimiterOptions{
		PrincipalPerMinute: 60,
		ChannelPerMinute:   600,
		PrincipalBurst:     2,
		ChannelBurst:       100,
		Now:                clock.Now,
	})
	if err != nil {
		t.Fatalf("new limiter: %v", err)
	}
	for i := 0; i < 2; i++ {
		if decision := limiter.AllowInbound("telegram", "gwp_alice"); !decision.Allowed {
			t.Fatalf("burst request %d denied: %+v", i, decision)
		}
	}
	denied := limiter.AllowInbound("telegram", "gwp_alice")
	if denied.Allowed || denied.Scope != "principal" {
		t.Fatalf("third request = %+v, want principal denial", denied)
	}
	if denied.RetryAfter < time.Second || denied.RetryAfter > 2*time.Second {
		t.Fatalf("retry after = %v, want about 1s at 60/min", denied.RetryAfter)
	}
	// Another principal on the same channel is unaffected.
	if decision := limiter.AllowInbound("telegram", "gwp_bob"); !decision.Allowed {
		t.Fatalf("other principal denied: %+v", decision)
	}
	clock.Advance(time.Second)
	if decision := limiter.AllowInbound("telegram", "gwp_alice"); !decision.Allowed {
		t.Fatalf("request after refill denied: %+v", decision)
	}
	stats := limiter.Stats()
	if stats.Allowed != 4 || stats.DeniedPrincipal != 1 || stats.DeniedChannel != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestInboundRateLimiterChannelBudgetRefundsPrincipal(t *testing.T) {
	clock := newLimiterClock()
	limiter, err := NewInboundRateLimiter(InboundRateLimiterOptions{
		PrincipalPerMinute: 600,
		ChannelPerMinute:   60,
		PrincipalBurst:     10,
		ChannelBurst:       1,
		Now:                clock.Now,
	})
	if err != nil {
		t.Fatalf("new limiter: %v", err)
	}
	if decision := limiter.AllowInbound("telegram", "gwp_alice"); !decision.Allowed {
		t.Fatalf("first request denied: %+v", decision)
	}
	denied := limiter.AllowInbound("telegram", "gwp_bob")
	if denied.Allowed || denied.Scope != "channel" {
		t.Fatalf("second request = %+v, want channel denial", denied)
	}
	// Bob's principal token was refunded: after the channel refills he is
	// admitted even though he has not waited a full principal interval.
	clock.Advance(time.Second)
	if decision := limiter.AllowInbound("telegram", "gwp_bob"); !decision.Allowed {
		t.Fatalf("refunded principal denied after channel refill: %+v", decision)
	}
	if decision := limiter.AllowInbound("telegram", "gwp_carol"); decision.Allowed {
		t.Fatalf("exhausted channel admitted another principal: %+v", decision)
	}
	stats := limiter.Stats()
	if stats.Allowed != 2 || stats.DeniedChannel != 2 || stats.DeniedPrincipal != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestInboundRateLimiterBoundsTrackedKeys(t *testing.T) {
	clock := newLimiterClock()
	limiter, err := NewInboundRateLimiter(InboundRateLimiterOptions{
		PrincipalPerMinute: 6000,
		ChannelPerMinute:   6000,
		PrincipalBurst:     100,
		ChannelBurst:       100,
		MaxKeys:            4,
		Now:                clock.Now,
	})
	if err != nil {
		t.Fatalf("new limiter: %v", err)
	}
	for i := 0; i < 20; i++ {
		if decision := limiter.AllowInbound("telegram", fmt.Sprintf("gwp_%02d", i)); !decision.Allowed {
			t.Fatalf("request %d denied: %+v", i, decision)
		}
		if tracked := limiter.Stats().Tracked; tracked > 4 {
			t.Fatalf("tracked buckets = %d, want <= 4", tracked)
		}
	}
	// After the idle TTL a scheduled sweep drops every stale bucket. The next
	// admission recreates only its own principal/channel pair.
	clock.Advance(11 * time.Minute)
	if decision := limiter.AllowInbound("webhook", "gwp_new"); !decision.Allowed {
		t.Fatalf("request after idle sweep denied: %+v", decision)
	}
	if tracked := limiter.Stats().Tracked; tracked != 2 {
		t.Fatalf("tracked after sweep = %d, want 2", tracked)
	}
}

func TestInboundRateLimiterConcurrentDeniesDoNotLeakTokens(t *testing.T) {
	clock := newLimiterClock()
	limiter, err := NewInboundRateLimiter(InboundRateLimiterOptions{
		PrincipalPerMinute: 60,
		ChannelPerMinute:   120,
		PrincipalBurst:     50,
		ChannelBurst:       100,
		Now:                clock.Now,
	})
	if err != nil {
		t.Fatalf("new limiter: %v", err)
	}
	const callers = 100
	var allowed atomic.Int64
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func() {
			defer wg.Done()
			if limiter.AllowInbound("telegram", "gwp_same").Allowed {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != 50 {
		t.Fatalf("allowed = %d, want burst 50", got)
	}
	stats := limiter.Stats()
	if stats.Allowed != 50 || stats.DeniedPrincipal != 50 || stats.DeniedChannel != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}
