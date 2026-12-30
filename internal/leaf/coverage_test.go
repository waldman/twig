package leaf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_malformedInput(t *testing.T) {
	for name, c := range map[string]struct{ yaml, want string }{
		"invalid yaml":               {"modules: [\n", "parse "},
		"document is a list":         {"- a\n- b\n", "parse "},
		"module entry not a map":     {"modules:\n  web: aws/5/ec2\n", `module "web": `},
		"provider_aliases not list":  {"provider_aliases:\n  aws: {account: a, region: r}\n", `provider_aliases["aws"]: `},
		"provider_aliases item text": {"provider_aliases:\n  aws: [a]\n", `provider_aliases["aws"]: `},
		"provider_versions not map":  {"provider_versions: \"5.0\"\n", "provider_versions must be a map of provider to version"},
		"reserved remotes alias":     {"remotes:\n  vars: infra/aws/p/r/e/c/x.yaml\n", `remotes alias "vars" is a reserved ref namespace`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeLeaf(t, c.yaml))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("expected error containing %q, got: %v", c.want, err)
			}
		})
	}
}

func TestLoad_emptyProviderAliasListIgnored(t *testing.T) {
	l, err := Load(writeLeaf(t, "provider_aliases:\n  aws: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(l.ProviderAliasClouds) != 0 || len(l.ProviderAliases) != 0 {
		t.Errorf("an empty alias list must declare nothing, got %v %v", l.ProviderAliasClouds, l.ProviderAliases)
	}
}

func TestLoadInherited_unreadableVarsYAML(t *testing.T) {
	t.Run("not a file", func(t *testing.T) {
		root, seg := makeInfraTree(t)
		if err := os.MkdirAll(filepath.Join(root, "infra", "aws", "vars.yaml"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := LoadInherited(root, seg)
		if err == nil || !strings.Contains(err.Error(), "read ") {
			t.Errorf("got: %v", err)
		}
	})
	t.Run("invalid yaml", func(t *testing.T) {
		root, seg := makeInfraTree(t)
		writeVarsYAML(t, filepath.Join(root, "infra", "aws"), "vars: [\n")
		_, err := LoadInherited(root, seg)
		if err == nil || !strings.Contains(err.Error(), "parse ") {
			t.Errorf("got: %v", err)
		}
	})
}
