package queue

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

var Client *redis.Client // public

// InitRedis connects the package-level Client. An empty dsn falls back to
// REDIS_DSN and then localhost — callers that resolve configuration through
// internal/config pass the resolved value explicitly.
func InitRedis(dsn string) error {
	if strings.TrimSpace(dsn) == "" {
		dsn = os.Getenv("REDIS_DSN")
	}
	if strings.TrimSpace(dsn) == "" {
		dsn = "redis://localhost:6379"
	}

	opt, err := redis.ParseURL(dsn)
	if err != nil {
		return err
	}

	Client = redis.NewClient(opt)

	for i := 0; i < 5; i++ {
		_, err = Client.Ping(context.Background()).Result()
		if err == nil {
			fmt.Println("✅ Connected to Redis")
			return nil // Success!
		}

		fmt.Printf("⏳ Redis not ready yet... retrying (%d/5)\n", i+1)
		time.Sleep(2 * time.Second)
	}

	// Test connection

	return fmt.Errorf("Failed to connect to redis: %v", err)
}
