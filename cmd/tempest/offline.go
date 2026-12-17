package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"zenhack.net/go/tempest/internal/server/database"
)

// offlineModeActive reports whether OFFLINE_MODE is enabled for the installed
// server. It follows the server's layering: process env, then the systemd env
// file, then the stored database setting. Missing files are simply "not set";
// this check must never create a database.
func offlineModeActive(sandstormDir, envFile string) bool {
	if v := strings.TrimSpace(os.Getenv("OFFLINE_MODE")); v != "" {
		b, err := strconv.ParseBool(v)
		return err == nil && b
	}
	if envFile != "" {
		if v := strings.TrimSpace(readEnvFile(envFile)["OFFLINE_MODE"]); v != "" {
			b, err := strconv.ParseBool(v)
			return err == nil && b
		}
	}
	dbPath := filepath.Join(sandstormDir, "sandstorm.sqlite3")
	if _, err := os.Stat(dbPath); err != nil {
		return false
	}
	sqlDB, err := database.OpenSQL(dbPath)
	if err != nil {
		return false
	}
	defer func() { _ = sqlDB.Close() }()
	db := database.OpenExistingSQL(sqlDB)
	v, ok, err := db.SettingValue("OFFLINE_MODE")
	if err != nil || !ok {
		return false
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}
