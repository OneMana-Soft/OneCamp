package store

// Several counters read, or several meters moved, in one round trip (backend
// audit #33: every AI call read four to eight counters and wrote as many,
// a round trip apiece).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/akashc777/OneCamp/models/redis/registry"
	"github.com/redis/go-redis/v9"
)

// CounterKey names one counter: its spec and the args that build its key.
type CounterKey struct {
	Spec registry.Spec
	Args []string
}

// mget reads several keys in one MGET: nil when Redis is unavailable, or
// there are no keys.
func mget(ctx context.Context, op string, keys []CounterKey) ([]interface{}, error) {
	if !IsAvailable() || len(keys) == 0 {
		return nil, nil
	}
	built := make([]string, len(keys))
	for i, k := range keys {
		built[i] = k.Spec.Build(k.Args...)
	}
	res, err := redisInit.RedisClient.MGet(ctx, built...).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		helpers.LogErrorWithContext(ctx, "redis store: %s failed err=%+v", op, err)
		return nil, err
	}
	return res, nil
}

// GetInt64Many is GetInt64 for several counters in one MGET: each value,
// and whether it was there. All misses when Redis is unavailable.
func GetInt64Many(ctx context.Context, keys []CounterKey) ([]int64, []bool, error) {
	vals, found := make([]int64, len(keys)), make([]bool, len(keys))
	res, err := mget(ctx, "GetInt64Many", keys)
	if err != nil {
		return vals, found, err
	}
	for i, r := range res {
		s, ok := r.(string)
		if !ok {
			continue
		}
		var n int64
		if err := redis.NewStringResult(s, nil).Scan(&n); err == nil {
			vals[i], found[i] = n, true
		}
	}
	return vals, found, nil
}

// GetJSONMany is GetJSON for several keys in one MGET: keys[i]'s value is
// decoded into dests[i] (each a non-nil pointer), and found[i] says whether
// it was there. A miss, or a value that won't decode, is not found: the
// caller loads that key its own way, as after a GetJSON miss. All misses when
// Redis is unavailable.
func GetJSONMany(ctx context.Context, keys []CounterKey, dests []interface{}) ([]bool, error) {
	found := make([]bool, len(keys))
	if len(dests) != len(keys) {
		return found, fmt.Errorf("redis store: GetJSONMany has %d keys and %d targets", len(keys), len(dests))
	}
	res, err := mget(ctx, "GetJSONMany", keys)
	if err != nil {
		return found, err
	}
	for i, r := range res {
		s, ok := r.(string)
		if !ok {
			continue
		}
		if err := json.Unmarshal([]byte(s), dests[i]); err != nil {
			helpers.LogErrorWithContext(ctx, "redis store: GetJSONMany unmarshal failed key=%s err=%+v", keys[i].Spec.Build(keys[i].Args...), err)
			continue
		}
		found[i] = true
	}
	return found, nil
}

// GetStringMany is GetString for several keys in one MGET: each value, and
// whether it was there. All misses when Redis is unavailable.
func GetStringMany(ctx context.Context, keys []CounterKey) ([]string, []bool, error) {
	vals, found := make([]string, len(keys)), make([]bool, len(keys))
	res, err := mget(ctx, "GetStringMany", keys)
	if err != nil {
		return vals, found, err
	}
	for i, r := range res {
		if s, ok := r.(string); ok {
			vals[i], found[i] = s, true
		}
	}
	return vals, found, nil
}

// CounterIncr is one IncrByWithTTL; ScoreIncr is one ZIncrBy.
type CounterIncr struct {
	Key   CounterKey
	Delta int64
}

type ScoreIncr struct {
	Key    CounterKey
	Member string
	Delta  float64
}

// IncrMany is IncrByWithTTL and ZIncrBy for several counters and sorted sets
// in one pipeline, with the same TTLs. Best-effort and fail-open, as they are.
func IncrMany(ctx context.Context, counters []CounterIncr, scores []ScoreIncr) {
	if !IsAvailable() || len(counters)+len(scores) == 0 {
		return
	}
	pipe := redisInit.RedisClient.Pipeline()
	for _, c := range counters {
		if c.Delta == 0 {
			continue
		}
		key := c.Key.Spec.Build(c.Key.Args...)
		pipe.IncrBy(ctx, key, c.Delta)
		pipe.ExpireNX(ctx, key, c.Key.Spec.TTL)
	}
	for _, s := range scores {
		if s.Delta == 0 || s.Member == "" {
			continue
		}
		key := s.Key.Spec.Build(s.Key.Args...)
		pipe.ZIncrBy(ctx, key, s.Delta, s.Member)
		if s.Key.Spec.TTL > 0 {
			pipe.Expire(ctx, key, s.Key.Spec.TTL)
		}
	}
	if _, err := pipe.Exec(ctx); err != nil {
		helpers.LogErrorWithContext(ctx, "redis store: IncrMany failed err=%+v", err)
	}
}

// StringSet is one SetString: the key its spec and args build, its value, and
// how long it lasts (zero: its spec's TTL).
type StringSet struct {
	Key   CounterKey
	Value string
	TTL   time.Duration
}

// SetStringMany is SetString for several keys in one pipeline, each with its
// spec's TTL or its own.
func SetStringMany(ctx context.Context, sets []StringSet) error {
	return WriteStringsMany(ctx, sets, nil)
}

// WriteStringsMany is SetStringMany, and deletes each of drop, all in one
// pipeline.
func WriteStringsMany(ctx context.Context, sets []StringSet, drop []CounterKey) error {
	if !IsAvailable() || len(sets)+len(drop) == 0 {
		return nil
	}
	pipe := redisInit.RedisClient.Pipeline()
	for _, s := range sets {
		ttl := s.TTL
		if ttl == 0 {
			ttl = s.Key.Spec.TTL
		}
		pipe.Set(ctx, s.Key.Spec.Build(s.Key.Args...), s.Value, ttl)
	}
	for _, k := range drop {
		pipe.Del(ctx, k.Spec.Build(k.Args...))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		helpers.LogErrorWithContext(ctx, "redis store: %d sets and %d deletes failed err=%+v", len(sets), len(drop), err)
		return err
	}
	return nil
}

// SetStringIfAbsentMany is SetStringIfAbsent for several keys in one
// pipeline: each key is given value, with ttl, where it holds nothing (SET
// NX), and read back, so set[i] says this call stored keys[i], and was[i] is
// what it holds when it didn't ("" when it lapsed in between). Without Redis
// every key is set, so a caller that guards a duplicate fails open; when the
// pipeline fails (a dial error leaves its commands without one of their
// own), or a key's SET NX does, that key is set too, and the error says so.
func SetStringIfAbsentMany(ctx context.Context, keys []CounterKey, value string, ttl time.Duration) (set []bool, was []string, err error) {
	set, was = make([]bool, len(keys)), make([]string, len(keys))
	if !IsAvailable() || len(keys) == 0 {
		for i := range set {
			set[i] = true
		}
		return set, was, nil
	}
	pipe := redisInit.RedisClient.Pipeline()
	nx := make([]*redis.BoolCmd, len(keys))
	get := make([]*redis.StringCmd, len(keys))
	for i, k := range keys {
		key := k.Spec.Build(k.Args...)
		nx[i] = pipe.SetNX(ctx, key, value, ttl)
		get[i] = pipe.Get(ctx, key)
	}
	if _, err = pipe.Exec(ctx); errors.Is(err, redis.Nil) {
		err = nil // a key that lapsed between its SET NX and its GET
	}
	failed := err
	for i := range keys {
		if e := nx[i].Err(); e != nil || failed != nil {
			set[i] = true
			if err == nil {
				err = e
			}
			continue
		}
		set[i], was[i] = nx[i].Val(), get[i].Val()
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "redis store: SetStringIfAbsentMany of %d keys failed err=%+v", len(keys), err)
	}
	return set, was, err
}
