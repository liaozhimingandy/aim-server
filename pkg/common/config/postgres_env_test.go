package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestPostgresEnvOverride 验证 AIMENV_POSTGRES_* 能覆盖 postgres.yml，
// 且 yml 中缺失的键（如 sslMode、maxOpenConns）同样可被环境变量注入。
func TestPostgresEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "postgres.yml")
	content := "enable: true\nhost: file-host\nport: 1111\n"
	assert.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	t.Setenv("AIMENV_POSTGRES_HOST", "env-host")
	t.Setenv("AIMENV_POSTGRES_PORT", "15432")
	t.Setenv("AIMENV_POSTGRES_SSL_MODE", "require")
	t.Setenv("AIMENV_POSTGRES_MAX_OPEN_CONNS", "42")
	t.Setenv("AIMENV_POSTGRES_DATABASE", "aim_env")
	t.Setenv("AIMENV_POSTGRES_PASSWORD", "test-password")

	var pg Postgres
	assert.NoError(t, LoadConfig(path, "AIMENV_POSTGRES", &pg))

	assert.Equal(t, "env-host", pg.Host)
	assert.Equal(t, 15432, pg.Port)
	assert.Equal(t, "require", pg.SSLMode)
	assert.Equal(t, 42, pg.MaxOpenConns)
	assert.Equal(t, "aim_env", pg.Database)
	assert.True(t, pg.Enable)
}
