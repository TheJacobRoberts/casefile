package scoring

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Velocity keeps the recent per-account facts the rules are evaluated on. Every
// method is idempotent per event: recording the same event twice changes
// nothing, so a redelivered event cannot inflate a count.
type Velocity interface {
	// FirstSeen returns the ingested_at of the first copy of the event this store
	// saw, remembering at if none was seen. A later copy of the same event, which
	// ingest republishes with a fresh ingested_at, resolves to the same time, so
	// every copy writes identical state when that time is used for the writes
	// and for window trimming below.
	FirstSeen(ctx context.Context, tenantID, eventID string, at time.Time) (time.Time, error)
	// RecordSmall adds a small payment to the account's recent small payments and
	// returns how many fall inside the window ending at the payment's time.
	RecordSmall(ctx context.Context, tenantID, accountID, eventID string, at time.Time, window time.Duration) (int, error)
	// RecordAny adds a payment of any size and returns how many payments fall in
	// the last short window and in the last baseline window (short included).
	RecordAny(ctx context.Context, tenantID, accountID, eventID string, at time.Time, short, baseline time.Duration) (inShort, inBaseline int, err error)
	// RecordDevice notes the account was used from deviceID at the given time and
	// returns how many distinct devices it was used from inside the window.
	RecordDevice(ctx context.Context, tenantID, accountID, deviceID string, at time.Time, window time.Duration) (int, error)
}

// RedisVelocity keeps sorted sets per account, scored by ingested_at in
// milliseconds. Every write refreshes the key's TTL to the longest window it
// serves, so an idle account's keys disappear on their own.
//
//   - firstseen:<tenant>:<event_id>: the event's first-seen ingested_at in
//     milliseconds (SET NX), kept for FirstSeenTTL, which must be at least the
//     idempotency key's lifetime.
//   - velocity:small:<tenant>:<account>: member event_id, small payments only.
//   - velocity:all:<tenant>:<account>: member event_id, every payment.
//   - devices:<tenant>:<account>: member device_id, scored by when the device
//     was last seen (ZADD GT, so an out-of-order copy never moves it back). A
//     sorted set is still a set of distinct devices; the score is what makes the
//     window slide rather than reset on every sighting.
type RedisVelocity struct {
	rdb          redis.Cmdable
	firstSeenTTL time.Duration
}

// NewRedisVelocity returns a Velocity backed by Redis. Event first-seen markers
// are kept for 24h unless changed with WithFirstSeenTTL.
func NewRedisVelocity(rdb redis.Cmdable) *RedisVelocity {
	return &RedisVelocity{rdb: rdb, firstSeenTTL: 24 * time.Hour}
}

// WithFirstSeenTTL sets how long an event's first-seen marker is kept. Use at
// least ingest's IDEMPOTENCY_TTL (and the longest rule window).
func (v *RedisVelocity) WithFirstSeenTTL(d time.Duration) *RedisVelocity {
	v.firstSeenTTL = d
	return v
}

var firstSeenScript = redis.NewScript(`
if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'PX', ARGV[2]) then return ARGV[1] end
return redis.call('GET', KEYS[1])`)

// FirstSeen implements Velocity.
func (v *RedisVelocity) FirstSeen(ctx context.Context, tenantID, eventID string, at time.Time) (time.Time, error) {
	key := fmt.Sprintf("firstseen:%s:%s", tenantID, eventID)
	res, err := firstSeenScript.Run(ctx, v.rdb, []string{key}, at.UnixMilli(), v.firstSeenTTL.Milliseconds()).Text()
	if err != nil {
		return time.Time{}, fmt.Errorf("resolve first-seen time: %w", err)
	}
	ms, err := strconv.ParseInt(res, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse first-seen time %q: %w", res, err)
	}
	return time.UnixMilli(ms), nil
}

// windowScript adds a member to a sorted set scored by time and trims the set
// to a sliding window, atomically. ARGV: time ms, member, window ms, short
// window ms (0 for none). It returns {members in window, members in short window}.
//
// The window ends at the later of the event's time and the newest entry already
// in the set, and a member already older than that window is not added. So a
// late copy of an event whose entry was pruned does not bring it back, and an
// out-of-order older event does not stretch the window backwards. GT keeps a
// device's last-seen time from moving back. The key's TTL is the window.
var windowScript = redis.NewScript(`
local at = tonumber(ARGV[1])
local window = tonumber(ARGV[3])
local short = tonumber(ARGV[4])
local newest = redis.call('ZREVRANGE', KEYS[1], 0, 0, 'WITHSCORES')
local eff = at
if #newest > 0 and tonumber(newest[2]) > eff then eff = tonumber(newest[2]) end
local cutoff = eff - window
if at > cutoff then redis.call('ZADD', KEYS[1], 'GT', ARGV[1], ARGV[2]) end
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', cutoff)
local card = redis.call('ZCARD', KEYS[1])
local inShort = 0
if short > 0 then inShort = redis.call('ZCOUNT', KEYS[1], eff - short + 1, '+inf') end
redis.call('PEXPIRE', KEYS[1], ARGV[3])
return {card, inShort}`)

func (v *RedisVelocity) window(ctx context.Context, key, member string, at time.Time, window, short time.Duration) (card, inShort int, err error) {
	res, err := windowScript.Run(ctx, v.rdb, []string{key}, at.UnixMilli(), member, window.Milliseconds(), short.Milliseconds()).Int64Slice()
	if err != nil || len(res) != 2 {
		return 0, 0, fmt.Errorf("update %s: %w", key, err)
	}
	return int(res[0]), int(res[1]), nil
}

// RecordSmall implements Velocity.
func (v *RedisVelocity) RecordSmall(ctx context.Context, tenantID, accountID, eventID string, at time.Time, window time.Duration) (int, error) {
	n, _, err := v.window(ctx, fmt.Sprintf("velocity:small:%s:%s", tenantID, accountID), eventID, at, window, 0)
	return n, err
}

// RecordAny implements Velocity.
func (v *RedisVelocity) RecordAny(ctx context.Context, tenantID, accountID, eventID string, at time.Time, short, baseline time.Duration) (int, int, error) {
	n, inShort, err := v.window(ctx, fmt.Sprintf("velocity:all:%s:%s", tenantID, accountID), eventID, at, baseline, short)
	return inShort, n, err
}

// RecordDevice implements Velocity.
func (v *RedisVelocity) RecordDevice(ctx context.Context, tenantID, accountID, deviceID string, at time.Time, window time.Duration) (int, error) {
	n, _, err := v.window(ctx, fmt.Sprintf("devices:%s:%s", tenantID, accountID), deviceID, at, window, 0)
	return n, err
}
