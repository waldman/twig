package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_invalidYAML(t *testing.T) {
	root := t.TempDir()
	writeConfig(t, root, "modules_path: [\n")
	_, err := Load(root)
	if err == nil || !strings.Contains(err.Error(), "parse ") {
		t.Errorf("got: %v", err)
	}
}

func TestModulesRoot_relative(t *testing.T) {
	t.Setenv("TWIG_MODULES_PATH", "")
	c := &Config{Root: "/project", ModulesPath: "./modules/../modules"}
	if got := c.ModulesRoot(); got != "/project/modules" {
		t.Errorf("ModulesRoot = %q, want /project/modules", got)
	}
	t.Setenv("TWIG_MODULES_PATH", "local-modules")
	if got := c.ModulesRoot(); got != filepath.Join("/project", "local-modules") {
		t.Errorf("relative TWIG_MODULES_PATH: ModulesRoot = %q", got)
	}
}

// TWIG_MODULES_PATH overrides modules_path for source resolution too.
func TestModulesPathOverrideSwitchesSourceKind(t *testing.T) {
	local := &Config{Root: "/project", ModulesPath: "./modules"}
	t.Setenv("TWIG_MODULES_PATH", "github.com/example/modules//modules")
	if !local.IsGitSource() {
		t.Error("a git TWIG_MODULES_PATH must make the source git")
	}
	if got := local.ModuleSource("aws/5/vpc"); !strings.HasPrefix(got, "git::") || !strings.Contains(got, "aws/5/vpc") {
		t.Errorf("ModuleSource = %q, want a git:: source for aws/5/vpc", got)
	}

	git := &Config{Root: "/project", ModulesPath: "github.com/example/modules//modules"}
	t.Setenv("TWIG_MODULES_PATH", "/opt/modules")
	if git.IsGitSource() {
		t.Error("a local TWIG_MODULES_PATH must make the source local")
	}
	if got := git.ModuleSource("aws/5/vpc"); got != "/opt/modules/aws/5/vpc" {
		t.Errorf("ModuleSource = %q, want /opt/modules/aws/5/vpc", got)
	}
}
