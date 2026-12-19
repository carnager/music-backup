package main

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetup(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, dir)
	}
	for _, key := range []string{"RESTIC_PASSWORD", "RESTIC_PASSWORD_COMMAND", "RESTIC_REPOSITORY_FILE", "RESTIC_PASSWORD_FILE", "NTFY_TOKEN_FILE"} {
		t.Setenv(key, "")
	}
	library := filepath.Join(dir, "My Music")
	if err := os.Mkdir(library, 0700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "password")
	if err := os.WriteFile(key, []byte("top-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		nil,
		{"--music", library, "--repository", library + "/repo", "--password-file", key},
		{"--music", library, "--repository", "/repo\nOTHER=1", "--password-file", key},
		{"--music", library, "--repository", "/repo", "--no-password", "--create-repository"},
	} {
		if err := cmdInit(args, strings.NewReader(""), io.Discard); err == nil {
			t.Fatalf("invalid setup accepted %v", args)
		}
		if _, err := os.Stat(configPath()); !os.IsNotExist(err) {
			t.Fatal("config created on incomplete setup")
		}
	}
	var out bytes.Buffer
	answers := strings.Join([]string{library, dir + "/repo", key, "albums", "", "n", ""}, "\n")
	if err := cmdInit(nil, strings.NewReader(answers), &out); err != nil {
		t.Fatal(err)
	}
	c := loadConfig()
	if c.Music != library || c.Instance != "albums" || c.Schedule != "builtin" || c.ResticEnv["RESTIC_PASSWORD_FILE"] != key {
		t.Fatal("wizard values did not round trip")
	}
	info, err := os.Stat(configPath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("config file must be private")
	}
	if err := cmdInit([]string{"--music", library, "--repository", "/other", "--no-password"}, nil, &out); err == nil {
		t.Fatal("overwrote existing config")
	}
	data, err := os.ReadFile(configPath())
	if err != nil || strings.Contains(string(data)+out.String(), "top-secret") || loadConfig().Instance != "albums" {
		t.Fatal("unsafe config write")
	}
	if _, err := os.Stat(dir + "/repo"); !os.IsNotExist(err) {
		t.Fatal("wizard created an unrequested repository")
	}
}

func TestSetupFlags(t *testing.T) {
	c := testConfig(t, "")
	if err := os.Remove(configPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(c.Music, 0700); err != nil {
		t.Fatal(err)
	}
	if err := cmdInit([]string{"--music", c.Music, "--repository", "/backup", "--no-password", "--schedule", "external"}, nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if c := loadConfig(); c.Schedule != "external" || !c.passwordless() {
		t.Fatal("unexpected flag configuration")
	}
}

func TestSettingsRedaction(t *testing.T) {
	c := testConfig(t, "SCHEDULE=builtin\nRESTIC_REPOSITORY=rest:https://user:secret@example.com/repo\nRESTIC_PASSWORD_COMMAND=secret-command\nNTFY=https://notify.example.com/secret")
	c.NtfyToken = "secret-token"
	s := &server{c: c, ctx: t.Context(), versions: map[string]string{"app": "test"}}
	w := httptest.NewRecorder()
	s.status(w, httptest.NewRequest("GET", "/api/status", nil))
	data := w.Body.String()
	if strings.Contains(data, "secret") || !strings.Contains(data, "Password command") || !strings.Contains(data, "REST repository") || !strings.Contains(data, `"notifications":true`) {
		t.Fatal("settings missing or private data exposed")
	}
}

func TestEnsureRepositoryFailures(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	stub := `#!/bin/sh
if [ "$1" = init ]; then
  echo init > "$MARKER"
  exit 1
fi
echo "private backend details" >&2
exit "$PROBE_STATUS"
`
	if err := os.WriteFile(filepath.Join(dir, "restic"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "called")
	t.Setenv("MARKER", marker)
	for _, tc := range []struct {
		status, password string
		init             bool
	}{
		{"1", "secret", false}, {"12", "secret", false}, {"10", "", false}, {"10", "secret", true},
	} {
		t.Setenv("PROBE_STATUS", tc.status)
		c := Config{ResticEnv: map[string]string{"RESTIC_PASSWORD": tc.password}}
		if err := c.ensureRepository(t.Context()); err == nil || strings.Contains(err.Error(), "private backend details") {
			t.Fatalf("probe %s: %v", tc.status, err)
		}
		if _, err := os.Stat(marker); (err == nil) != tc.init {
			t.Fatalf("probe %s: expected init=%t", tc.status, tc.init)
		}
	}
}
