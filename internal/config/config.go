// Package config validates runtime settings before opening network connections.
package config

import (
	"fmt"
	"github.com/redis/go-redis/v9"
	"math"
	"os"
	"strconv"
)

// Config holds private credentials and runtime settings and must never be logged.
type Config struct {
	GeminiKey, GeminiModel     string
	RadiusKM                   float64
	JWTSecret, WebhookSecret   string
	Mode, Address, DatabaseURL string
	Redis                      *redis.Options
	Eval                       bool
}

// Load reads environment variables, preferring HTTP_ADDR over PORT and REDIS_URL over REDIS_ADDR.
func Load() (Config, error) {
	c := Config{Mode: os.Getenv("RUN_MODE"), Address: os.Getenv("HTTP_ADDR"), DatabaseURL: os.Getenv("DATABASE_URL")}
	if c.Mode == "" {
		c.Mode = "all"
	}
	switch c.Mode {
	case "all", "api", "worker":
	default:
		return Config{}, fmt.Errorf("invalid RUN_MODE")
	}
	if c.Address == "" {
		port := os.Getenv("PORT")
		if port == "" {
			port = "8080"
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return Config{}, fmt.Errorf("invalid PORT")
		}
		c.Address = ":" + port
	}
	if c.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL required")
	}
	if raw := os.Getenv("REDIS_URL"); raw != "" {
		opts, err := redis.ParseURL(raw)
		if err != nil || opts.Network != "tcp" {
			return Config{}, fmt.Errorf("invalid REDIS_URL")
		}
		c.Redis = opts
	} else if addr := os.Getenv("REDIS_ADDR"); addr != "" {
		c.Redis = &redis.Options{Addr: addr}
	} else {
		return Config{}, fmt.Errorf("REDIS_URL or REDIS_ADDR required")
	}
	if v := os.Getenv("ENABLE_EVAL_HOOKS"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid ENABLE_EVAL_HOOKS")
		}
		c.Eval = b
	}
	c.JWTSecret = os.Getenv("JWT_SECRET")
	c.WebhookSecret = os.Getenv("WEBHOOK_SECRET")
	if len(c.JWTSecret) < 32 || c.WebhookSecret == "" || c.JWTSecret == c.WebhookSecret {
		return Config{}, fmt.Errorf("require distinct JWT_SECRET (32+ bytes) and WEBHOOK_SECRET")
	}
	c.RadiusKM = 5
	if raw := os.Getenv("DISPATCH_RADIUS_KM"); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(value > 0) || math.IsInf(value, 0) {
			return Config{}, fmt.Errorf("invalid DISPATCH_RADIUS_KM")
		}
		c.RadiusKM = value
	}
	c.GeminiKey = os.Getenv("GEMINI_API_KEY")
	c.GeminiModel = os.Getenv("GEMINI_MODEL")
	if c.GeminiModel == "" {
		c.GeminiModel = "gemini-3.1-flash-lite"
	}
	return c, nil
}
