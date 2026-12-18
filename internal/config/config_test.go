package config

import (
	"os"
	"testing"
	"time"
)

func TestLoad_MissingURL(t *testing.T) {
	t.Setenv("PGADMIN_URL", "")
	t.Setenv("PGADMIN_EMAIL", "admin@example.com")
	t.Setenv("PGADMIN_PASSWORD", "secret")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when PGADMIN_URL is empty")
	}
}

func TestLoad_MissingEmail(t *testing.T) {
	t.Setenv("PGADMIN_URL", "https://pgadmin.example.com")
	t.Setenv("PGADMIN_EMAIL", "")
	t.Setenv("PGADMIN_PASSWORD", "secret")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when PGADMIN_EMAIL is empty")
	}
}

func TestLoad_MissingPassword(t *testing.T) {
	t.Setenv("PGADMIN_URL", "https://pgadmin.example.com")
	t.Setenv("PGADMIN_EMAIL", "admin@example.com")
	t.Setenv("PGADMIN_PASSWORD", "")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error when PGADMIN_PASSWORD is empty")
	}
}

func TestLoad_TrimsTrailingSlashFromURL(t *testing.T) {
	t.Setenv("PGADMIN_URL", "https://pgadmin.example.com/")
	t.Setenv("PGADMIN_EMAIL", "admin@example.com")
	t.Setenv("PGADMIN_PASSWORD", "secret")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.PgAdminURL != "https://pgadmin.example.com" {
		t.Errorf("URL: got %q, want %q", cfg.PgAdminURL, "https://pgadmin.example.com")
	}
}

func TestLoad_Defaults(t *testing.T) {
	t.Setenv("PGADMIN_URL", "https://pgadmin.example.com")
	t.Setenv("PGADMIN_EMAIL", "admin@example.com")
	t.Setenv("PGADMIN_PASSWORD", "secret")
	if err := os.Unsetenv("DELETE_ON_STOP"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("LOG_LEVEL"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("PGADMIN_DEFAULT_GROUP"); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel default: got %q, want %q", cfg.LogLevel, "info")
	}
	if cfg.DeleteOnStop {
		t.Error("DeleteOnStop: expected false by default")
	}
	if cfg.DefaultGroup != "Servers" {
		t.Errorf("DefaultGroup: got %q, want %q", cfg.DefaultGroup, "Servers")
	}
	if cfg.ReconcileInterval != 5*time.Minute {
		t.Errorf("ReconcileInterval: got %v, want 5m", cfg.ReconcileInterval)
	}
}

func TestLoad_DeleteOnStopTrue(t *testing.T) {
	t.Setenv("PGADMIN_URL", "https://pgadmin.example.com")
	t.Setenv("PGADMIN_EMAIL", "admin@example.com")
	t.Setenv("PGADMIN_PASSWORD", "secret")
	t.Setenv("DELETE_ON_STOP", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.DeleteOnStop {
		t.Error("DeleteOnStop: expected true")
	}
}

func TestLoad_DeleteOnStopInvalidValueUsesDefault(t *testing.T) {
	t.Setenv("PGADMIN_URL", "https://pgadmin.example.com")
	t.Setenv("PGADMIN_EMAIL", "admin@example.com")
	t.Setenv("PGADMIN_PASSWORD", "secret")
	t.Setenv("DELETE_ON_STOP", "notabool")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DeleteOnStop {
		t.Error("DeleteOnStop: invalid value should fall back to false")
	}
}

func TestLoad_CustomReconcileInterval(t *testing.T) {
	t.Setenv("PGADMIN_URL", "https://pgadmin.example.com")
	t.Setenv("PGADMIN_EMAIL", "admin@example.com")
	t.Setenv("PGADMIN_PASSWORD", "secret")
	t.Setenv("RECONCILE_INTERVAL", "10m")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ReconcileInterval != 10*time.Minute {
		t.Errorf("ReconcileInterval: got %v, want 10m", cfg.ReconcileInterval)
	}
}
