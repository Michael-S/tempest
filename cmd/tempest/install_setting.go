package main

import (
	"os"
	"path/filepath"
	"strings"

	"zenhack.net/go/tempest/internal/server/database"
)

// installSetting resolves a setting the way the server does for the CLI's
// update checks (M17-26): process env, then the systemd env file, then the
// stored database setting. A missing or unreadable database/file is treated
// as unset; this helper never creates a database.
func installSetting(name, sandstormDir, envFile string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	if envFile != "" {
		if v := strings.TrimSpace(readEnvFile(envFile)[name]); v != "" {
			return v
		}
	}
	dbPath := filepath.Join(sandstormDir, "sandstorm.sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		return ""
	}
	sqlDB, err := database.OpenSQL(dbPath)
	if err != nil {
		return ""
	}
	defer func() { _ = sqlDB.Close() }()
	db := database.OpenExistingSQL(sqlDB)
	v, ok, err := db.SettingValue(name)
	if err != nil || !ok {
		return ""
	}
	return strings.TrimSpace(v)
}
