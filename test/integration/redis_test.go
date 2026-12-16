package integration

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// TestRedisRealIntegration exercises connection, basic reads/writes, Lua,
// atomic sequence increments, and reconnect recovery against a real Redis.
func TestRedisRealIntegration(t *testing.T) {
	addr := requireEnv(t, "AIM_REDIS_ADDR")
	password := envOr("AIM_REDIS_PASSWORD", "")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	newClient := func() *redis.Client {
		return redis.NewClient(&redis.Options{
			Addr:        addr,
			Password:    password,
			DB:          0,
			DialTimeout: 5 * time.Second,
			MaxRetries:  2,
		})
	}

	client := newClient()
	defer client.Close()

	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping: %v", err)
	}

	key := "aim:ci:redis:" + time.Now().UTC().Format("20060102150405.000000000")
	seqKey := key + ":seq"
	defer client.Del(context.Background(), key, seqKey)

	if err := client.Set(ctx, key, "v1", 10*time.Minute).Err(); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got, err := client.Get(ctx, key).Result(); err != nil || got != "v1" {
		t.Fatalf("get = %q, %v", got, err)
	}

	lua := redis.NewScript(`return redis.call("SET", KEYS[1], ARGV[1])`)
	if err := lua.Run(ctx, client, []string{key}, "v2").Err(); err != nil {
		t.Fatalf("lua set: %v", err)
	}
	if got, _ := client.Get(ctx, key).Result(); got != "v2" {
		t.Fatalf("lua get = %q, want v2", got)
	}

	if err := client.Set(ctx, seqKey, 41, 0).Err(); err != nil {
		t.Fatalf("set seq: %v", err)
	}
	incrScript := redis.NewScript(`return redis.call("INCR", KEYS[1])`)
	next, err := incrScript.Run(ctx, client, []string{seqKey}).Int64()
	if err != nil || next != 42 {
		t.Fatalf("seq incr = %d, %v; want 42", next, err)
	}

	// Reconnect and confirm the value survived, covering basic recovery.
	if err := client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	client = newClient()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("reconnect ping: %v", err)
	}
	if got, err := client.Get(ctx, key).Result(); err != nil || got != "v2" {
		t.Fatalf("reconnect get = %q, %v", got, err)
	}
}
