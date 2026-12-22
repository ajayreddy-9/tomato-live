package config

import (
	"fmt"
	"os"
	"strconv"
)

type Config struct {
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
	return c, nil
}
