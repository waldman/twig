package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testLeaf = "infra/lab/p1/r1/dev/app/main.yaml"

// project writes a minimal twig project into a temp dir: one cloud ("lab",
// provider hashicorp/random), one local module and one leaf. files overrides
// or adds paths relative to the project root. It returns the root and sets
// HOME to a fresh temp dir so cache writes stay inside the test.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TWIG_MODULES_PATH", "")
	all := map[string]string{
		"twig.yaml":                         "modules_path: modules\nbackend:\n  bucket: example-state\n  region: us-east-1\n",
		"infra/lab/providers.yaml":          "lab:\n  source: hashicorp/random\n",
		"modules/lab/3/pet/main.tf":         "resource \"random_pet\" \"p\" {}\n",
		"infra/lab/p1/r1/dev/app/main.yaml": "modules:\n  pet:\n    source: lab/3/pet\n",
	}
	for p, c := range files {
		all[p] = c
	}
	for p, c := range all {
		if c == "" {
			continue // an empty value removes a default file
		}
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// fakeTerraform puts a "terraform" script first on PATH that appends its
// working directory, arguments and $TWIG_TEST_VAR to the returned log, and
// exits 3 when its first argument equals $TWIG_FAKE_FAIL.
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
	t.Setenv("TWIG_TEST_VAR", "")
	return log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// captureStdout returns what fn wrote to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	w.Close()
	return <-done
}

func cacheDirFor(leafAbs string) string {
	return filepath.Join(os.Getenv("HOME"), ".twig-cache", fmt.Sprintf("%x", sha256.Sum256([]byte(leafAbs))))
}

func TestRun_version(t *testing.T) {
	for _, cmd := range []string{"version", "--version"} {
		out := captureStdout(t, func() {
			if err := run([]string{cmd}); err != nil {
				t.Errorf("%s: %v", cmd, err)
			}
		})
		if out != "twig dev\n" {
			t.Errorf("%s printed %q, want %q", cmd, out, "twig dev\n")
		}
	}
}

func TestRun_usageWithoutLeaf(t *testing.T) {
	for _, args := range [][]string{nil, {"plan"}} {
		out := captureStdout(t, func() {
			if err := run(args); err != nil {
				t.Errorf("%v: %v", args, err)
			}
		})
		if out != usage {
			t.Errorf("%v: expected usage text, got %q", args, out)
		}
	}
}

func TestRun_leafMustBeYAML(t *testing.T) {
	err := run([]string{"show", "leaf.yml"})
	if err == nil || !strings.Contains(err.Error(), "must have .yaml extension") {
		t.Errorf("got: %v", err)
	}
}

func TestRun_relativeLeafWithoutWorkingDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"show", "leaf.yaml"})
	if err == nil || !strings.Contains(err.Error(), `resolve path "leaf.yaml"`) {
		t.Errorf("got: %v", err)
	}
}

func TestRun_loadErrorsPropagate(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		leaf  string
		want  string
	}{
		"no twig.yaml":        {map[string]string{"twig.yaml": ""}, testLeaf, "twig.yaml not found"},
		"leaf off convention": {map[string]string{"infra/lab/p1/app.yaml": "modules: {}\n"}, "infra/lab/p1/app.yaml", "infra/lab/p1/app.yaml"},
		"invalid leaf":        {map[string]string{testLeaf: "bogus: 1\n"}, testLeaf, `unknown top-level key "bogus"`},
		"invalid vars.yaml":   {map[string]string{"infra/lab/vars.yaml": "bogus: 1\n"}, testLeaf, `unknown top-level key "bogus"`},
		"missing module":      {map[string]string{testLeaf: "modules:\n  pet:\n    source: lab/3/absent\n"}, testLeaf, `module "pet": source path does not exist`},
		"generate error":      {map[string]string{testLeaf: "modules:\n  pet:\n    source: lab/3/pet\n    vars:\n      x: ${modules.nope.id}\n"}, testLeaf, `undeclared module "nope"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := project(t, c.files)
			err := run([]string{"show", filepath.Join(root, c.leaf)})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("expected error containing %q, got: %v", c.want, err)
			}
		})
	}
}

func TestRun_show(t *testing.T) {
	root := project(t, nil)
	var err error
	out := captureStdout(t, func() { err = run([]string{"show", filepath.Join(root, testLeaf)}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `module "pet" {`) {
		t.Errorf("show did not print main.tf:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".twig-cache")); !os.IsNotExist(err) {
		t.Errorf("show must not write the cache, stat: %v", err)
	}
}

func TestRun_showGitSourceSkipsLocalCheck(t *testing.T) {
	root := project(t, map[string]string{
		"twig.yaml": "modules_path: github.com/example/modules//modules\nmodules_ref: v1.0.0\nbackend:\n  bucket: example-state\n  region: us-east-1\n",
		testLeaf:    "modules:\n  pet:\n    source: lab/3/not-local\n",
	})
	var err error
	out := captureStdout(t, func() { err = run([]string{"show", filepath.Join(root, testLeaf)}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "git::") {
		t.Errorf("expected a git module source:\n%s", out)
	}
}

func TestRun_init(t *testing.T) {
	log := fakeTerraform(t)
	root := project(t, map[string]string{".terraform-version": "1.15.8\n"})
	leafAbs := filepath.Join(root, testLeaf)
	if err := run([]string{"init", leafAbs, "--", "-backend=false"}); err != nil {
		t.Fatal(err)
	}
	cache := cacheDirFor(leafAbs)
	want := []string{"dir=" + cache + " args=init -reconfigure -upgrade -backend=false var="}
	if got := calls(t, log); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if main, err := os.ReadFile(filepath.Join(cache, "main.tf")); err != nil || !strings.Contains(string(main), `module "pet"`) {
		t.Errorf("main.tf not written to cache: %v", err)
	}
	if v, err := os.ReadFile(filepath.Join(cache, ".terraform-version")); err != nil || string(v) != "1.15.8\n" {
		t.Errorf(".terraform-version not copied: %q, %v", v, err)
	}
}

func TestRun_commandsInitThenRun(t *testing.T) {
	for _, cmd := range []string{"plan", "apply", "destroy", "output", "state"} {
		t.Run(cmd, func(t *testing.T) {
			log := fakeTerraform(t)
			root := project(t, nil)
			leafAbs := filepath.Join(root, testLeaf)
			if err := run([]string{cmd, leafAbs, "--", "-x", "y"}); err != nil {
				t.Fatal(err)
			}
			cache := cacheDirFor(leafAbs)
			want := []string{
				"dir=" + cache + " args=init -reconfigure -upgrade var=",
				"dir=" + cache + " args=" + cmd + " -x y var=",
			}
			if got := calls(t, log); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("calls = %q, want %q", got, want)
			}
		})
	}
}

func TestRun_autoInitFailureStops(t *testing.T) {
	for _, cmd := range []string{"plan", "state"} {
		t.Run(cmd, func(t *testing.T) {
			log := fakeTerraform(t)
			t.Setenv("TWIG_FAKE_FAIL", "init")
			root := project(t, nil)
			err := run([]string{cmd, filepath.Join(root, testLeaf)})
			if err == nil || !strings.Contains(err.Error(), "init failed") {
				t.Errorf("expected init failed, got: %v", err)
			}
			if got := calls(t, log); len(got) != 1 {
				t.Errorf("%s must not run after a failed init, calls: %q", cmd, got)
			}
		})
	}
}

func TestRun_unknownCommand(t *testing.T) {
	root := project(t, nil)
	err := run([]string{"bogus", filepath.Join(root, testLeaf)})
	if err == nil || !strings.Contains(err.Error(), `unknown command "bogus"`) {
		t.Errorf("got: %v", err)
	}
}

func TestRun_cacheNotWritable(t *testing.T) {
	root := project(t, nil)
	home := filepath.Join(t.TempDir(), "file")
	os.WriteFile(home, nil, 0644)
	t.Setenv("HOME", home)
	err := run([]string{"plan", filepath.Join(root, testLeaf)})
	if err == nil || !strings.Contains(err.Error(), "create cache dir") {
		t.Errorf("got: %v", err)
	}
}

func TestRun_versionFileUnreadable(t *testing.T) {
	root := project(t, nil)
	os.Mkdir(filepath.Join(root, ".terraform-version"), 0755)
	err := run([]string{"plan", filepath.Join(root, testLeaf)})
	if err == nil || !strings.Contains(err.Error(), "read .terraform-version") {
		t.Errorf("got: %v", err)
	}
}

func TestRun_envFilesReachTerraform(t *testing.T) {
	log := fakeTerraform(t)
	root := project(t, map[string]string{
		"infra/lab/vars.yaml": "env_files:\n  - ~/creds/${profile}.env\n",
	})
	os.MkdirAll(filepath.Join(os.Getenv("HOME"), "creds"), 0755)
	os.WriteFile(filepath.Join(os.Getenv("HOME"), "creds", "p1.env"), []byte("TWIG_TEST_VAR=from-p1\n"), 0644)
	if err := run([]string{"plan", filepath.Join(root, testLeaf)}); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls(t, log) {
		if !strings.HasSuffix(c, "var=from-p1") {
			t.Errorf("env_files value not passed to terraform: %q", c)
		}
	}
}

func TestRun_envFileErrors(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		root := project(t, map[string]string{"infra/lab/vars.yaml": "env_files:\n  - ~/absent.env\n"})
		err := run([]string{"show", filepath.Join(root, testLeaf)})
		if err == nil || !strings.Contains(err.Error(), "env_files:") {
			t.Errorf("got: %v", err)
		}
	})
	t.Run("no home directory", func(t *testing.T) {
		root := project(t, map[string]string{"infra/lab/vars.yaml": "env_files:\n  - ~/creds.env\n"})
		t.Setenv("HOME", "")
		err := run([]string{"show", filepath.Join(root, testLeaf)})
		if err == nil || !strings.Contains(err.Error(), "cannot determine home directory") {
			t.Errorf("got: %v", err)
		}
	})
}

func TestMain_exitCodes(t *testing.T) {
	var code = -1
	origExit, origArgs := exit, os.Args
	exit = func(c int) { code = c }
	t.Cleanup(func() { exit, os.Args = origExit, origArgs })

	os.Args = []string{"twig", "version"}
	captureStdout(t, main)
	if code != -1 {
		t.Errorf("success must not exit, got exit(%d)", code)
	}

	os.Args = []string{"twig", "show", "leaf.yml"}
	main()
	if code != 1 {
		t.Errorf("failure must exit(1), got %d", code)
	}
}
