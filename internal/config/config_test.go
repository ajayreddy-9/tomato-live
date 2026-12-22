package config

import "testing"

func TestLoad(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	t.Setenv("PORT", "")
	t.Setenv("HTTP_ADDR", "")
	t.Setenv("RUN_MODE", "")
	t.Setenv("ENABLE_EVAL_HOOKS", "")
	t.Setenv("DATABASE_URL", "postgres://localhost/db")
	t.Setenv("REDIS_ADDR", "localhost:6379")
	t.Setenv("JWT_SECRET", "01234567890123456789012345678901")
	t.Setenv("WEBHOOK_SECRET", "test")
	c, err := Load()
	if err != nil || c.Mode != "all" || c.Eval {
		t.Fatal("unexpected defaults")
	}
	for _, key := range []string{"RUN_MODE", "ENABLE_EVAL_HOOKS", "DATABASE_URL", "REDIS_ADDR", "JWT_SECRET", "WEBHOOK_SECRET"} {
		t.Run(key, func(t *testing.T) {
			v := ""
			if key == "RUN_MODE" || key == "ENABLE_EVAL_HOOKS" {
				v = "invalid"
			}
			t.Setenv(key, v)
			if _, err := Load(); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestHostedConfig(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://localhost/db")
	t.Setenv("JWT_SECRET", "01234567890123456789012345678901")
	t.Setenv("WEBHOOK_SECRET", "test")
	t.Setenv("REDIS_ADDR", "")
	t.Setenv("REDIS_URL", "rediss://default:example@cache.internal:6380/2")
	t.Setenv("HTTP_ADDR", "")
	t.Setenv("PORT", "9001")
	c, err := Load()
	if err != nil || c.Address != ":9001" || c.Redis.DB != 2 || c.Redis.TLSConfig == nil || c.Redis.Password != "example" {
		t.Fatal("hosted configuration failed")
	}
	t.Setenv("PORT", "65536")
	if _, err := Load(); err == nil {
		t.Fatal("invalid port accepted")
	}
	t.Setenv("HTTP_ADDR", ":8080")
	t.Setenv("REDIS_URL", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("invalid URL accepted")
	}
}
