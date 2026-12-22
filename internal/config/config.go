package config

import (
	"fmt"
	"math"
	"os"
	"strconv"
)

type Config struct {
	GeminiKey, GeminiModel                   string
	RadiusKM                                 float64
	JWTSecret, WebhookSecret                 string
	Mode, Address, DatabaseURL, RedisAddress string
	Eval                                     bool
}

func Load() (Config, error) {
	c := Config{Mode: os.Getenv("RUN_MODE"), Address: os.Getenv("HTTP_ADDR"), DatabaseURL: os.Getenv("DATABASE_URL"), RedisAddress: os.Getenv("REDIS_ADDR")}
	if c.Mode == "" {
		c.Mode = "all"
	}
	switch c.Mode {
	case "all", "api", "worker":
	default:
		return Config{}, fmt.Errorf("invalid RUN_MODE")
	}
	if c.Address == "" {
		c.Address = ":8080"
	}
	if c.DatabaseURL == "" || c.RedisAddress == "" {
		return Config{}, fmt.Errorf("DATABASE_URL and REDIS_ADDR are required")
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
