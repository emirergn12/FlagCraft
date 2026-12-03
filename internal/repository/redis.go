package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"flagcraft/internal/domain"

	"github.com/redis/go-redis/v9"
)

// RedisStore implements CacheStore and PubSubBroker backed by Redis
type RedisStore struct {
	client *redis.Client
}

// NewRedisStore initializes a new Redis client store
func NewRedisStore(addr, password string, db int) *RedisStore {
	rdb := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: password,
		DB:       db,
	})
	return &RedisStore{client: rdb}
}

// Close closes the underlying Redis connection
func (r *RedisStore) Close() error {
	return r.client.Close()
}

// Ping checks if Redis is reachable
func (r *RedisStore) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

func flagCacheKey(tenantID, envID, key string) string {
	return fmt.Sprintf("flagcraft:cache:%s:%s:flag:%s", tenantID, envID, key)
}

func flagListCacheKey(tenantID, envID string) string {
	return fmt.Sprintf("flagcraft:cache:%s:%s:flags", tenantID, envID)
}

func (r *RedisStore) GetFlag(ctx context.Context, tenantID, envID, key string) (*domain.Flag, error) {
	val, err := r.client.Get(ctx, flagCacheKey(tenantID, envID, key)).Bytes()
	if err != nil {
		if err == redis.Nil {
			return nil, ErrFlagNotFound
		}
		return nil, err
	}

	var flag domain.Flag
	if err := json.Unmarshal(val, &flag); err != nil {
		return nil, err
	}
	return &flag, nil
}

func (r *RedisStore) SetFlag(ctx context.Context, tenantID, envID string, flag *domain.Flag, ttl time.Duration) error {
	data, err := json.Marshal(flag)
	if err != nil {
		return err
	}

	pipe := r.client.Pipeline()
	pipe.Set(ctx, flagCacheKey(tenantID, envID, flag.Key), data, ttl)
	// Invalidate the full list cache
	pipe.Del(ctx, flagListCacheKey(tenantID, envID))
	_, err = pipe.Exec(ctx)
	return err
}

func (r *RedisStore) DeleteFlag(ctx context.Context, tenantID, envID, key string) error {
	pipe := r.client.Pipeline()
	pipe.Del(ctx, flagCacheKey(tenantID, envID, key))
	pipe.Del(ctx, flagListCacheKey(tenantID, envID))
	_, err := pipe.Exec(ctx)
	return err
}

func (r *RedisStore) GetAllFlags(ctx context.Context, tenantID, envID string) ([]*domain.Flag, error) {
	val, err := r.client.Get(ctx, flagListCacheKey(tenantID, envID)).Bytes()
	if err != nil {
		if err == redis.Nil {
			return nil, ErrFlagNotFound
		}
		return nil, err
	}

	var flags []*domain.Flag
	if err := json.Unmarshal(val, &flags); err != nil {
		return nil, err
	}
	return flags, nil
}

func (r *RedisStore) SetAllFlags(ctx context.Context, tenantID, envID string, flags []*domain.Flag, ttl time.Duration) error {
	data, err := json.Marshal(flags)
	if err != nil {
		return err
	}

	pipe := r.client.Pipeline()
	pipe.Set(ctx, flagListCacheKey(tenantID, envID), data, ttl)
	for _, f := range flags {
		fData, _ := json.Marshal(f)
		pipe.Set(ctx, flagCacheKey(tenantID, envID, f.Key), fData, ttl)
	}
	_, err = pipe.Exec(ctx)
	return err
}

func (r *RedisStore) Invalidate(ctx context.Context, tenantID, envID string) error {
	pattern := fmt.Sprintf("flagcraft:cache:%s:%s:*", tenantID, envID)
	var cursor uint64
	for {
		keys, nextCursor, err := r.client.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := r.client.Del(ctx, keys...).Err(); err != nil {
				return err
			}
		}
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}
	return nil
}

func (r *RedisStore) Publish(ctx context.Context, channel string, message any) error {
	var payload []byte
	switch v := message.(type) {
	case []byte:
		payload = v
	case string:
		payload = []byte(v)
	default:
		data, err := json.Marshal(message)
		if err != nil {
			return err
		}
		payload = data
	}

	return r.client.Publish(ctx, channel, payload).Err()
}

func (r *RedisStore) Subscribe(ctx context.Context, channels ...string) (<-chan []byte, func(), error) {
	pubsub := r.client.Subscribe(ctx, channels...)
	out := make(chan []byte, 100)

	stopCh := make(chan struct{})

	go func() {
		ch := pubsub.Channel()
		for {
			select {
			case <-stopCh:
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				select {
				case out <- []byte(msg.Payload):
				default:
					// Drop if consumer is blocked
				}
			}
		}
	}()

	cleanup := func() {
		close(stopCh)
		_ = pubsub.Close()
		close(out)
	}

	return out, cleanup, nil
}
