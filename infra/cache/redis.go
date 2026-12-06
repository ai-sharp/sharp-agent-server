package cache

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

const commandTimeout = 150 * time.Millisecond

type Redis struct {
	client *redis.Client
}

func NewRedis(address string) (*Redis, error) {
	options, err := redis.ParseURL(address)
	if err != nil {
		return nil, errors.New("invalid SHARP_REDIS_URL")
	}
	options.PoolSize = 4
	options.MaxActiveConns = 4
	options.PoolTimeout = commandTimeout
	options.DialTimeout = commandTimeout
	options.ReadTimeout = commandTimeout
	options.WriteTimeout = commandTimeout
	options.ContextTimeoutEnabled = true
	options.MaxRetries = -1
	options.DialerRetries = 1
	return &Redis{client: redis.NewClient(options)}, nil
}

func (c *Redis) Close() error { return c.client.Close() }

func (c *Redis) Get(ctx context.Context, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return c.client.Get(ctx, key).Bytes()
}

func (c *Redis) Set(ctx context.Context, key string, data []byte, ttl time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return c.client.Set(ctx, key, data, ttl).Err()
}
