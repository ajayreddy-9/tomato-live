package config

import "testing"

func TestLoad(t *testing.T) {
	t.Setenv("RUN_MODE", "")
	t.Setenv("ENABLE_EVAL_HOOKS", "")
	t.Setenv("DATABASE_URL", "postgres://localhost/db")
	t.Setenv("REDIS_ADDR", "localhost:6379")
	c, err := Load()
	if err != nil || c.Mode != "all" || c.Eval {
		t.Fatal("unexpected defaults")
	}
	for _, key := range []string{"RUN_MODE", "ENABLE_EVAL_HOOKS", "DATABASE_URL", "REDIS_ADDR"} {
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
