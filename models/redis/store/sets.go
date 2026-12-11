package store

import (
	"context"

	"github.com/akashc777/OneCamp/helpers"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/akashc777/OneCamp/models/redis/registry"
	"github.com/redis/go-redis/v9"
)

// AddToSetAndCount adds member to the set spec names (args fill its key),
// refreshes the key's TTL to the spec's, and returns the set's size after:
// SADD, EXPIRE and SCARD in one transaction, one round trip. Adding a member
// that is already there changes nothing but the TTL.
func AddToSetAndCount(ctx context.Context, spec registry.Spec, args []string, member string) (int64, error) {
	return changeSetAndCount(ctx, "AddToSetAndCount", spec, args, func(pipe redis.Pipeliner, key string) {
		pipe.SAdd(ctx, key, member)
		if spec.TTL > 0 {
			pipe.Expire(ctx, key, spec.TTL)
		}
	})
}

// RemoveFromSetAndCount removes member from the set and returns its size
// after: SREM and SCARD in one transaction, one round trip.
func RemoveFromSetAndCount(ctx context.Context, spec registry.Spec, args []string, member string) (int64, error) {
	return changeSetAndCount(ctx, "RemoveFromSetAndCount", spec, args, func(pipe redis.Pipeliner, key string) {
		pipe.SRem(ctx, key, member)
	})
}

// changeSetAndCount runs change on the set's key and then its SCARD in one
// transaction, and returns the size. ErrNotConnected without Redis.
func changeSetAndCount(ctx context.Context, op string, spec registry.Spec, args []string, change func(redis.Pipeliner, string)) (int64, error) {
	if !IsAvailable() {
		return 0, ErrNotConnected
	}
	key := spec.Build(args...)
	var size *redis.IntCmd
	if _, err := redisInit.RedisClient.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		change(pipe, key)
		size = pipe.SCard(ctx, key)
		return nil
	}); err != nil {
		helpers.LogErrorWithContext(ctx, "redis store: %s failed key=%s err=%+v", op, key, err)
		return 0, err
	}
	return size.Val(), nil
}

// CountSetsMany returns the size of each set keys names, in order (0 for a
// set that doesn't exist): one pipeline of SCARDs, one round trip for any
// number of keys, and no call for none. ErrNotConnected, and all 0, without
// Redis.
func CountSetsMany(ctx context.Context, keys []CounterKey) ([]int64, error) {
	sizes := make([]int64, len(keys))
	if len(keys) == 0 {
		return sizes, nil
	}
	if !IsAvailable() {
		return sizes, ErrNotConnected
	}
	cmds := make([]*redis.IntCmd, len(keys))
	if _, err := redisInit.RedisClient.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for i, k := range keys {
			cmds[i] = pipe.SCard(ctx, k.Spec.Build(k.Args...))
		}
		return nil
	}); err != nil {
		helpers.LogErrorWithContext(ctx, "redis store: CountSetsMany failed keys=%d err=%+v", len(keys), err)
		return make([]int64, len(keys)), err
	}
	for i, c := range cmds {
		sizes[i] = c.Val()
	}
	return sizes, nil
}
