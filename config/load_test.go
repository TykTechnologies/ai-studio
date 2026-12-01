package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadReadsEnvFileWithoutExportingIt(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "test.env")
	if err := os.WriteFile(envFile, []byte("LOAD_TEST_ONLY_IN_FILE=from-file\nSERVER_PORT=7000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SERVER_PORT", "7001")
	os.Unsetenv("LOAD_TEST_ONLY_IN_FILE")

	conf := Load(envFile)

	if conf.ServerPort != "7001" {
		t.Errorf("environment should take precedence over the file: got ServerPort %q", conf.ServerPort)
	}
	if _, set := os.LookupEnv("LOAD_TEST_ONLY_IN_FILE"); set {
		t.Error("Load wrote a file variable into the process environment")
	}
}

func TestLoadFromUsesOnlyTheLookup(t *testing.T) {
	t.Setenv("SERVER_PORT", "7001")
	vals := map[string]string{"SITE_URL": "https://studio.example.com", "DATABASE_TYPE": "postgres"}

	conf := LoadFrom(func(k string) string { return vals[k] })

	if conf.SiteURL != "https://studio.example.com" || conf.DatabaseType != "postgres" {
		t.Errorf("lookup values not applied: SiteURL %q DatabaseType %q", conf.SiteURL, conf.DatabaseType)
	}
	if conf.ServerPort != "8080" {
		t.Errorf("expected default ServerPort 8080 ignoring the environment, got %q", conf.ServerPort)
	}
}

func TestSetOverridesGet(t *testing.T) {
	t.Cleanup(ResetGlobalConfig)
	conf := LoadFrom(func(string) string { return "" })
	conf.SiteURL = "https://host.example.com/ai-studio"

	Set(conf)

	if got := Get(""); got != conf {
		t.Fatalf("Get returned %p, want the configuration passed to Set (%p)", got, conf)
	}
}

func TestNormalizeBasePath(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "/": "", " / ": "", "ai-studio": "/ai-studio", "/ai-studio/": "/ai-studio", "/a/b/": "/a/b",
	} {
		if got := NormalizeBasePath(in); got != want {
			t.Errorf("NormalizeBasePath(%q) = %q, want %q", in, got, want)
		}
	}
	conf := LoadFrom(func(k string) string { return map[string]string{"BASE_PATH": "ai-studio/"}[k] })
	if conf.BasePath != "/ai-studio" || conf.PublicPath("/admin") != "/ai-studio/admin" {
		t.Errorf("BasePath %q, PublicPath %q", conf.BasePath, conf.PublicPath("/admin"))
	}
}

// A process started outside the repository still has the documentation links.
// The working directory is / rather than a fresh temporary directory, whose
// name would change go test's result cache key on every run.
func TestDocsLinksAreEmbedded(t *testing.T) {
	t.Chdir("/")
	conf := LoadFrom(func(string) string { return "" })
	if len(conf.DocsLinks) == 0 {
		t.Fatal("no documentation links without config/docs_links.json on disk")
	}
}

// The standalone binary (Get) exports its env file, so OTEL_* variables
// written there reach the OpenTelemetry SDK, which reads only the process
// environment; a variable already set in the environment wins.
func TestExportEnvFileExportsOTELVariables(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "test.env")
	content := "OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318\nOTEL_SERVICE_NAME=from-file\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	os.Unsetenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	t.Setenv("OTEL_SERVICE_NAME", "from-env")

	ExportEnvFile(envFile)

	if got := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); got != "http://collector:4318" {
		t.Errorf("OTEL_EXPORTER_OTLP_ENDPOINT = %q, want the file's value", got)
	}
	if got := os.Getenv("OTEL_SERVICE_NAME"); got != "from-env" {
		t.Errorf("OTEL_SERVICE_NAME = %q, want the environment's value to win", got)
	}
}
