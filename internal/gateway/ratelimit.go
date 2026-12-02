package gateway

import (
	"math"
	"strings"
	"sync"
	"time"
)

// Inbound rate limiting defaults mirror design.md §26.18.4. They bound both one
// noisy principal and the aggregate traffic of a whole channel.
const (
	InboundPrincipalPerMinuteDefault = 60
	InboundChannelPerMinuteDefault   = 120
	InboundLimiterMaxKeysDefault     = 10_000
	inboundLimiterIdleTTL            = 10 * time.Minute
	inboundLimiterSweepInterval      = time.Minute
)

// InboundRateLimiterOptions configures the in-process token buckets. Zero
// values select the documented defaults. Burst sizes default to one quarter of
// the per-minute budget (at least one) so a short human burst is not refused.
type InboundRateLimiterOptions struct {
	PrincipalPerMinute int
	ChannelPerMinute   int
	PrincipalBurst     int
	ChannelBurst       int
	// MaxKeys bounds the number of tracked principal/channel buckets. When the
	// bound is reached an arbitrary bucket is evicted; the channel budget still
	// caps aggregate traffic, so key churn cannot amplify throughput.
	MaxKeys int
	// Now is injectable for deterministic tests.
	Now func() time.Time
}

// InboundRateLimitDecision is the result of one admission check. RetryAfter is
// only set when Allowed is false and Scope names the exhausted budget.
type InboundRateLimitDecision struct {
	Allowed    bool
	RetryAfter time.Duration
	Scope      string
}

// InboundRateLimiterStats is a lock-free snapshot for health/status output.
type InboundRateLimiterStats struct {
	Allowed         uint64
	DeniedPrincipal uint64
	DeniedChannel   uint64
	Tracked         int
}

type inboundBucket struct {
	tokens float64
	last   time.Time
	seen   time.Time
}

// InboundRateLimiter enforces per-principal and per-channel inbound message
// rates. It is safe for concurrent use and keeps memory bounded.
type InboundRateLimiter struct {
	mu sync.Mutex

	principalRate  float64
	channelRate    float64
	principalBurst float64
	channelBurst   float64
	maxKeys        int
	now            func() time.Time

	principals map[string]*inboundBucket
	channels   map[string]*inboundBucket
	lastSweep  time.Time

	allowed         uint64
	deniedPrincipal uint64
	deniedChannel   uint64
}

// NewInboundRateLimiter validates options and applies documented defaults.
func NewInboundRateLimiter(options InboundRateLimiterOptions) (*InboundRateLimiter, error) {
	const op = "gateway.rate_limit"
	if options.PrincipalPerMinute < 0 || options.ChannelPerMinute < 0 ||
		options.PrincipalBurst < 0 || options.ChannelBurst < 0 || options.MaxKeys < 0 {
		return nil, NewError(ErrorCodeInternal, op, "rate limiter options are invalid")
	}
	principalPerMinute := options.PrincipalPerMinute
	if principalPerMinute == 0 {
		principalPerMinute = InboundPrincipalPerMinuteDefault
	}
	channelPerMinute := options.ChannelPerMinute
	if channelPerMinute == 0 {
		channelPerMinute = InboundChannelPerMinuteDefault
	}
	principalBurst := options.PrincipalBurst
	if principalBurst == 0 {
		principalBurst = principalPerMinute / 4
		if principalBurst < 1 {
			principalBurst = 1
		}
	}
	channelBurst := options.ChannelBurst
	if channelBurst == 0 {
		channelBurst = channelPerMinute / 4
		if channelBurst < 1 {
			channelBurst = 1
		}
	}
	maxKeys := options.MaxKeys
	if maxKeys == 0 {
		maxKeys = InboundLimiterMaxKeysDefault
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	return &InboundRateLimiter{
		principalRate:  float64(principalPerMinute) / 60,
		channelRate:    float64(channelPerMinute) / 60,
		principalBurst: float64(principalBurst),
		channelBurst:   float64(channelBurst),
		maxKeys:        maxKeys,
		now:            now,
		principals:     make(map[string]*inboundBucket),
		channels:       make(map[string]*inboundBucket),
	}, nil
}

// AllowInbound consumes one token for the verified principal and channel. A
// denial returns how long the caller should wait before retrying.
func (l *InboundRateLimiter) AllowInbound(channel, principalID string) InboundRateLimitDecision {
	if l == nil {
		return InboundRateLimitDecision{Allowed: true}
	}
	channel = strings.ToLower(strings.TrimSpace(channel))
	principalID = strings.TrimSpace(principalID)
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.lastSweep.IsZero() || now.Sub(l.lastSweep) >= inboundLimiterSweepInterval {
		l.sweepLocked(now)
		l.lastSweep = now
	}

	principalKey := "p:" + principalID
	ok, wait := l.takeLocked(l.principals, principalKey, l.principalRate,
		l.principalBurst, now)
	if !ok {
		l.deniedPrincipal++
		return InboundRateLimitDecision{RetryAfter: wait, Scope: "principal"}
	}
	channelKey := "c:" + channel
	ok, wait = l.takeLocked(l.channels, channelKey, l.channelRate,
		l.channelBurst, now)
	if !ok {
		// The request was refused by the channel budget, so the principal
		// token must not be spent.
		l.refundLocked(l.principals, principalKey, l.principalBurst)
		l.deniedChannel++
		return InboundRateLimitDecision{RetryAfter: wait, Scope: "channel"}
	}
	l.allowed++
	return InboundRateLimitDecision{Allowed: true}
}

// Stats returns cumulative decisions and the number of tracked buckets. It
// carries no principal identifiers.
func (l *InboundRateLimiter) Stats() InboundRateLimiterStats {
	if l == nil {
		return InboundRateLimiterStats{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return InboundRateLimiterStats{
		Allowed:         l.allowed,
		DeniedPrincipal: l.deniedPrincipal,
		DeniedChannel:   l.deniedChannel,
		Tracked:         len(l.principals) + len(l.channels),
	}
}

func (l *InboundRateLimiter) takeLocked(buckets map[string]*inboundBucket, key string,
	rate, burst float64, now time.Time,
) (bool, time.Duration) {
	bucket := buckets[key]
	if bucket == nil {
		l.makeRoomLocked(now)
		bucket = &inboundBucket{tokens: burst, last: now}
		buckets[key] = bucket
	} else if elapsed := now.Sub(bucket.last).Seconds(); elapsed > 0 {
		bucket.tokens += elapsed * rate
		if bucket.tokens > burst {
			bucket.tokens = burst
		}
		bucket.last = now
	}
	bucket.seen = now
	if bucket.tokens >= 1 {
		bucket.tokens--
		return true, 0
	}
	wait := (1 - bucket.tokens) / rate
	return false, time.Duration(math.Ceil(wait)) * time.Second
}

func (l *InboundRateLimiter) refundLocked(buckets map[string]*inboundBucket, key string, burst float64) {
	bucket := buckets[key]
	if bucket == nil {
		return
	}
	bucket.tokens++
	if bucket.tokens > burst {
		bucket.tokens = burst
	}
}

// makeRoomLocked keeps the bucket maps bounded. Idle entries are swept first;
// if the cap is still reached one arbitrary entry is evicted. Eviction can only
// hand out another burst, never more than the channel budget allows.
func (l *InboundRateLimiter) makeRoomLocked(now time.Time) {
	if len(l.principals)+len(l.channels) < l.maxKeys {
		return
	}
	l.sweepLocked(now)
	if len(l.principals)+len(l.channels) < l.maxKeys {
		return
	}
	if len(l.principals) > 0 {
		for key := range l.principals {
			delete(l.principals, key)
			return
		}
	}
	for key := range l.channels {
		delete(l.channels, key)
		return
	}
}

func (l *InboundRateLimiter) sweepLocked(now time.Time) {
	for key, bucket := range l.principals {
		if now.Sub(bucket.seen) >= inboundLimiterIdleTTL {
			delete(l.principals, key)
		}
	}
	for key, bucket := range l.channels {
		if now.Sub(bucket.seen) >= inboundLimiterIdleTTL {
			delete(l.channels, key)
		}
	}
}
