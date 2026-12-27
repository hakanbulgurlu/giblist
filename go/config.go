package main

import (
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr            string
	DatabaseURL     string
	PkURL, GbURL    string
	DataDir         string
	SyncInterval    time.Duration
	ChangeRetention int     // gün
	ArchiveDays     int     // gün
	MaxRemovalPct   float64 // güvenli silme eşiği
	MaxStaleness    time.Duration
	AuthEnabled     bool
	AuthClients     map[string]authClient
	SlackURL        string
	HookURL         string
	HookSecret      string
}

type authClient struct{ Secret, Name string }

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}

func loadConfig() Config {
	const base = "https://merkeztest.gib.gov.tr/EFaturaMerkez/"
	c := Config{
		Addr:            env("ADDR", "127.0.0.1:8080"),
		DatabaseURL:     env("DATABASE_URL", "postgres://localhost:5432/giblist_go?sslmode=disable"),
		PkURL:           env("GIB_PK_URL", base+"newUserPkListxml.zip"),
		GbURL:           env("GIB_GB_URL", base+"newUserGbListxml.zip"),
		DataDir:         env("DATA_DIR", "data"),
		SyncInterval:    time.Duration(envInt("SYNC_INTERVAL_HOURS", 6)) * time.Hour,
		ChangeRetention: envInt("CHANGE_RETENTION_DAYS", 30),
		ArchiveDays:     envInt("ARCHIVE_RETENTION_DAYS", 7),
		MaxRemovalPct:   float64(envInt("MAX_REMOVAL_PERCENT", 10)),
		MaxStaleness:    time.Duration(envInt("MAX_SYNC_STALENESS_HOURS", 24)) * time.Hour,
		AuthEnabled:     env("AUTH_ENABLED", "false") == "true",
		AuthClients:     map[string]authClient{},
		SlackURL:        os.Getenv("SLACK_WEBHOOK_URL"),
		HookURL:         os.Getenv("HTTP_WEBHOOK_URL"),
		HookSecret:      os.Getenv("HTTP_WEBHOOK_SECRET"),
	}
	// AUTH_CLIENTS="accessKey:secretKey:ad,accessKey2:secretKey2:ad2"
	for _, item := range strings.Split(os.Getenv("AUTH_CLIENTS"), ",") {
		p := strings.SplitN(strings.TrimSpace(item), ":", 3)
		if len(p) >= 2 && p[0] != "" && p[1] != "" {
			name := p[0]
			if len(p) == 3 {
				name = p[2]
			}
			c.AuthClients[p[0]] = authClient{Secret: p[1], Name: name}
		}
	}
	return c
}
