package common

import (
	"os"
	"testing"
)

func TestEnvOrDefault(t *testing.T) {
	os.Unsetenv("WHEREIS_TEST_VAR")
	if got := EnvOrDefault("WHEREIS_TEST_VAR", "default"); got != "default" {
		t.Fatalf("expected default, got %q", got)
	}
	_ = os.Setenv("WHEREIS_TEST_VAR", "set")
	defer os.Unsetenv("WHEREIS_TEST_VAR")
	if got := EnvOrDefault("WHEREIS_TEST_VAR", "default"); got != "set" {
		t.Fatalf("expected set, got %q", got)
	}
}

func TestEnvOrDefaultBool(t *testing.T) {
	os.Unsetenv("WHEREIS_TEST_BOOL")
	if got := EnvOrDefaultBool("WHEREIS_TEST_BOOL", true); !got {
		t.Fatal("expected true default")
	}
	_ = os.Setenv("WHEREIS_TEST_BOOL", "false")
	defer os.Unsetenv("WHEREIS_TEST_BOOL")
	if got := EnvOrDefaultBool("WHEREIS_TEST_BOOL", true); got {
		t.Fatal("expected false from env")
	}
}

func TestGeneratePassword(t *testing.T) {
	pw, err := GeneratePassword(32)
	if err != nil {
		t.Fatalf("generate password: %v", err)
	}
	if len(pw) != 32 {
		t.Fatalf("expected length 32, got %d", len(pw))
	}
	pw2, err := GeneratePassword(32)
	if err != nil {
		t.Fatalf("generate password 2: %v", err)
	}
	if pw == pw2 {
		t.Fatal("expected different passwords")
	}
}

func TestGenerateSecret(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("generate secret: %v", err)
	}
	if len(secret) != 64 {
		t.Fatalf("expected hex length 64, got %d", len(secret))
	}
}
