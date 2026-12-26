package storage

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Siddhesh-source/seki/internal/algorithm"
	"github.com/Siddhesh-source/seki/internal/policy"
)

// RedisOptions say where Redis is. One address is a single server. With
// Master, the addresses are those of Sentinel. With Cluster, they are some
// nodes of a cluster.
type RedisOptions struct {
	Addrs    []string
	Master   string
	Cluster  bool
	Username string
	Password string
	TLS      *tls.Config
	Pool     int           // connections to each server
	Timeout  time.Duration // for one answer
}

// Redis offers the standard profile.
type Redis struct {
	client  redis.UniversalClient
	scripts *algorithm.Scripts
	cluster bool
}

// OpenRedis returns a Redis that has passed its check.
func OpenRedis(ctx context.Context, o RedisOptions) (*Redis, error) {
	r, err := NewRedis(o)
	if err != nil {
		return nil, err
	}
	if err := r.Check(ctx); err != nil {
		return nil, errors.Join(err, r.Close())
	}
	return r, nil
}

// NewRedis connects when it is used first.
func NewRedis(o RedisOptions) (*Redis, error) {
	if len(o.Addrs) == 0 || o.Pool < 1 || o.Timeout <= 0 {
		return nil, errors.New("redis needs an address, a pool size and a timeout")
	}
	if o.Cluster && o.Master != "" {
		return nil, errors.New("redis is a cluster or has a Sentinel, not both")
	}
	all := &redis.UniversalOptions{
		Addrs: o.Addrs, MasterName: o.Master, IsClusterMode: o.Cluster,
		Username: o.Username, Password: o.Password, TLSConfig: o.TLS,
		PoolSize: o.Pool, DialTimeout: o.Timeout, ReadTimeout: o.Timeout, WriteTimeout: o.Timeout, PoolTimeout: o.Timeout,
		ContextTimeoutEnabled: true,
		MaxRetries:            -1, // see algorithm.Scripts.Decide
	}
	return &Redis{client: redis.NewUniversalClient(all), scripts: algorithm.NewScripts(""), cluster: o.Cluster}, nil
}

// Check implements Backend. Redis must never evict state: that would hand out
// fresh limits.
//
// It also opens all connections, one after the other. A first burst of
// requests that has to open them would take its own delay for that of Redis.
func (r *Redis) Check(ctx context.Context) error {
	one := func(ctx context.Context, c *redis.Client) error {
		info, err := c.Info(ctx, "memory").Result()
		if err != nil {
			return fmt.Errorf("redis: %w", err)
		}
		for line := range strings.Lines(info) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "maxmemory_policy:"); ok {
				if v != "noeviction" {
					return fmt.Errorf("%w: maxmemory-policy is %s, so Redis may forget limits; set it to noeviction", ErrUnsafe, v)
				}
				return connect(ctx, c)
			}
		}
		return fmt.Errorf("%w: Redis does not tell its maxmemory-policy", ErrUnsafe)
	}
	switch c := r.client.(type) {
	case *redis.ClusterClient:
		var mu sync.Mutex
		checked := 0
		err := c.ForEachMaster(ctx, func(ctx context.Context, c *redis.Client) error {
			mu.Lock()
			checked++
			mu.Unlock()
			return one(ctx, c)
		})
		if err == nil && checked == 0 {
			err = errors.New("redis: the cluster has no primaries")
		}
		return err
	case *redis.Client:
		return one(ctx, c)
	}
	return fmt.Errorf("redis: unexpected client %T", r.client)
}

// connect fills the pool of a client.
func connect(ctx context.Context, c *redis.Client) error {
	for range c.Options().PoolSize {
		conn := c.Conn()
		defer conn.Close() // back to the pool, but only when all are open
		if err := conn.Ping(ctx).Err(); err != nil {
			return fmt.Errorf("redis: open all connections: %w", err)
		}
	}
	return nil
}

// Client is the connection itself, for places.
func (r *Redis) Client() redis.Scripter { return r.client }

// Decide implements Backend.
func (r *Redis) Decide(ctx context.Context, q algorithm.Request) (algorithm.Answer, error) {
	return r.scripts.Decide(ctx, r.client, q)
}

// GiveBack implements Backend.
func (r *Redis) GiveBack(ctx context.Context, q algorithm.Request, a algorithm.Answer) (bool, error) {
	return r.scripts.GiveBack(ctx, r.client, q, a)
}

// Profile implements Backend.
func (r *Redis) Profile() policy.Profile { return policy.Standard }

// OnePartition implements Backend.
func (r *Redis) OnePartition() bool { return r.cluster }

// Close implements Backend.
func (r *Redis) Close() error { return r.client.Close() }
