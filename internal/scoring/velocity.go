package scoring

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// Velocity counts recent payments per account.
type Velocity interface {
	// Record adds the payment to the account's recent small payments and returns
	// how many fall inside the window ending at the payment's time. Recording the
	// same event ID twice counts it once.
	Record(ctx context.Context, tenantID, accountID, eventID string, at time.Time, window time.Duration) (int, error)
}

// RedisVelocity keeps one sorted set per account, scored by payment time. Every
// write refreshes the key's TTL to the window, so an idle account's counter
// disappears on its own and nothing needs cleaning up.
type RedisVelocity struct {
	rdb redis.Cmdable
}

// NewRedisVelocity returns a Velocity backed by Redis.
func NewRedisVelocity(rdb redis.Cmdable) *RedisVelocity { return &RedisVelocity{rdb: rdb} }

// Record implements Velocity.
func (v *RedisVelocity) Record(ctx context.Context, tenantID, accountID, eventID string, at time.Time, window time.Duration) (int, error) {
	key := fmt.Sprintf("velocity:small:%s:%s", tenantID, accountID)
	nowMs := at.UnixMilli()
	pipe := v.rdb.TxPipeline()
	pipe.ZAdd(ctx, key, redis.Z{Score: float64(nowMs), Member: eventID})
	pipe.ZRemRangeByScore(ctx, key, "-inf", fmt.Sprint(nowMs-window.Milliseconds()))
	card := pipe.ZCard(ctx, key)
	pipe.Expire(ctx, key, window)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, fmt.Errorf("update velocity counter: %w", err)
	}
	return int(card.Val()), nil
}
