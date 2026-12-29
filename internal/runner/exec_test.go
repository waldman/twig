package runner

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeTerraform puts a "terraform" script first on PATH. Each call appends
// its working directory, arguments and $TWIG_TEST_VAR to the returned log
// file. It exits 3 when its first argument equals $TWIG_FAKE_FAIL.
func fakeTerraform(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls.log")
	script := `#!/bin/sh
printf 'dir=%s args=%s var=%s\n' "$(pwd)" "$*" "$TWIG_TEST_VAR" >> "` + log + `"
[ "$1" = "$TWIG_FAKE_FAIL" ] && exit 3
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "terraform"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TWIG_FAKE_FAIL", "")
	return log
}

func readLog(t *testing.T, log string) string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCacheDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	want := filepath.Join(home, ".twig-cache", fmt.Sprintf("%x", sha256.Sum256([]byte("/p/leaf.yaml"))))
	if got := CacheDir("/p/leaf.yaml"); got != want {
		t.Errorf("CacheDir = %q, want %q", got, want)
	}
	if CacheDir("/p/other.yaml") == want {
		t.Error("different leaves must get different cache dirs")
	}
}

func TestWriteMain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	if err := WriteMain(dir, "terraform {}\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil || string(data) != "terraform {}\n" {
		t.Errorf("main.tf = %q, %v", data, err)
	}
}

func TestWriteMain_cacheDirNotCreatable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0644)
	err := WriteMain(filepath.Join(file, "cache"), "x")
	if err == nil || !strings.Contains(err.Error(), "create cache dir") {
		t.Errorf("expected create cache dir error, got: %v", err)
	}
}

func TestWriteVersionFile(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	if err := WriteVersionFile(cache, root); err != nil {
		t.Fatalf("missing .terraform-version must be a no-op, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, ".terraform-version")); !os.IsNotExist(err) {
		t.Errorf("no file expected in cache dir, stat: %v", err)
	}

	os.WriteFile(filepath.Join(root, ".terraform-version"), []byte("1.15.8\n"), 0644)
	if err := WriteVersionFile(cache, root); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(cache, ".terraform-version"))
	if string(data) != "1.15.8\n" {
		t.Errorf("copied .terraform-version = %q", data)
	}
}

func TestWriteVersionFile_unreadable(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, ".terraform-version"), 0755)
	err := WriteVersionFile(t.TempDir(), root)
	if err == nil || !strings.Contains(err.Error(), "read .terraform-version") {
		t.Errorf("expected read error, got: %v", err)
	}
}

func TestLoadEnvFiles_parseError(t *testing.T) {
	f := filepath.Join(t.TempDir(), "bad.env")
	os.WriteFile(f, []byte("NO_EQUALS\n"), 0644)
	_, err := LoadEnvFiles([]string{f})
	if err == nil || !strings.Contains(err.Error(), "expected KEY=value") {
		t.Errorf("expected parse error, got: %v", err)
	}
}

func TestTerraform_runsInCacheDirWithArgs(t *testing.T) {
	log := fakeTerraform(t)
	t.Setenv("TWIG_TEST_VAR", "inherited")
	dir := t.TempDir()
	if err := Terraform(dir, "plan", []string{"-out=x"}, nil); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("dir=%s args=plan -out=x var=inherited\n", dir)
	if got := readLog(t, log); got != want {
		t.Errorf("call = %q, want %q", got, want)
	}
}

func TestTerraform_extraEnvOverrides(t *testing.T) {
	log := fakeTerraform(t)
	t.Setenv("TWIG_TEST_VAR", "inherited")
	if err := Terraform(t.TempDir(), "plan", nil, []string{"TWIG_TEST_VAR=from-env-file"}); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, log); !strings.HasSuffix(got, "var=from-env-file\n") {
		t.Errorf("env file value must win, got %q", got)
	}
}

func TestTerraform_failureReturned(t *testing.T) {
	fakeTerraform(t)
	t.Setenv("TWIG_FAKE_FAIL", "plan")
	if err := Terraform(t.TempDir(), "plan", nil, nil); err == nil {
		t.Error("expected terraform's non-zero exit as an error")
	}
}

func TestInit_flagsThenExtraArgs(t *testing.T) {
	log := fakeTerraform(t)
	if err := Init(t.TempDir(), []string{"-backend=false"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := readLog(t, log); !strings.Contains(got, "args=init -reconfigure -upgrade -backend=false var=") {
		t.Errorf("init call = %q", got)
	}
}
