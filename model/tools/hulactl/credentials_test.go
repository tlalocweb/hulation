package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tlalocweb/hulation/pkg/team/pki"
	"gopkg.in/yaml.v3"
)

func TestSaveServerCredentialsPersistsManagedProfilePrivately(t *testing.T) {
	directory := t.TempDir()
	filename := filepath.Join(directory, "hulactl.yaml")
	original := "servers:\n  external.example:\n    url: https://external.example\n    token: external\n"
	if err := os.WriteFile(filename, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	ca, err := pki.GeneratePostQuantumCA("admin", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(directory, "admin-ca.pem")
	if err := os.WriteFile(caPath, ca.CertPEM, 0600); err != nil {
		t.Fatal(err)
	}
	entry := ServerEntry{
		URL:           "https://admin.example",
		Token:         "fixture-token",
		PostQuantumCA: caPath,
	}
	if err := saveServerCredentials(filename, "admin.example", entry); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filename)
	if err != nil {
		t.Fatal(err)
	}
	if actual := info.Mode().Perm(); actual != 0600 {
		t.Fatalf("unexpected credential file permissions: %04o", actual)
	}
	content, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	var config HulactlConfig
	if err := yaml.Unmarshal(content, &config); err != nil {
		t.Fatal(err)
	}
	if external := config.Servers["external.example"]; external == nil || external.Token != "external" {
		t.Fatal("the external server entry was lost")
	}
	config.Host = "admin.example"
	selected, err := resolveServer(&config)
	if err != nil || selected != entry {
		t.Fatalf("could not resolve the saved managed profile: %v", err)
	}
	if _, err := config.serverClient(selected); err != nil {
		t.Fatal(err)
	}
	selected.Insecure = true
	if cl, err := config.serverClient(selected); err == nil || cl != nil {
		t.Fatal("insecure certificate verification accepted for a managed profile")
	}
}

func TestSaveServerCredentialsPreservesOriginalOnFailure(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "hulactl.yaml")
	original := "servers: [\n"
	if err := os.WriteFile(filename, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveServerCredentials(filename, "admin.example", ServerEntry{URL: "https://admin.example"}); err == nil {
		t.Fatal("invalid original configuration replaced")
	}
	data, err := os.ReadFile(filename)
	if err != nil || string(data) != original {
		t.Fatalf("the previous configuration was lost: %v", err)
	}
}
