package generate

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/waldman/twig/internal/config"
	"github.com/waldman/twig/internal/leaf"
)

// awsProject returns a config whose root holds only infra/aws/providers.yaml
// with the given content; testSeg's cloud is aws.
func awsProject(t *testing.T, providersYAML string) *config.Config {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "infra", "aws")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte(providersYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	return &config.Config{
		ModulesPath: "/modules",
		Backend:     config.Backend{"bucket": "my-state", "region": "us-east-1"},
		Root:        root,
	}
}

func ec2Leaf() *leaf.Leaf {
	return makeLeaf([]string{"web"}, map[string]*leaf.Module{"web": {Source: "aws/5/ec2"}})
}

func TestGenerate_providersYAMLErrors(t *testing.T) {
	for name, c := range map[string]struct{ yaml, want string }{
		"invalid yaml":    {"aws: [\n", "parse "},
		"env_files":       {"env_files: [a]\naws:\n  source: hashicorp/aws\n", "env_files: is not supported here"},
		"entry not a map": {"aws: hashicorp/aws\n", "parse "},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Generate(awsProject(t, c.yaml), testSeg, ec2Leaf())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("expected error containing %q, got: %v", c.want, err)
			}
		})
	}
}

func TestGenerate_providerConfigValues(t *testing.T) {
	cfg := awsProject(t, `aws:
  source: hashicorp/aws
  config:
    region: "${region}"
    skip_credentials_validation: true
    skip_metadata_api_check: false
    max_retries: 5
    retry_ratio: 0.5
    assume_role:
      role_arn: arn:aws:iam::123456789012:role/deploy
    ignore_tags: {}
`)
	out, err := Generate(cfg, testSeg, ec2Leaf())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  region = \"us-east-1\"\n",
		"  skip_credentials_validation = true\n",
		"  skip_metadata_api_check = false\n",
		"  max_retries = 5\n",
		"  retry_ratio = 0.5\n",
		"  assume_role {\n    role_arn = \"arn:aws:iam::123456789012:role/deploy\"\n  }\n",
		"  ignore_tags {}\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestGenerate_backendBooleansUnquoted(t *testing.T) {
	cfg := *testCfg
	cfg.Backend = config.Backend{"bucket": "my-state", "region": "us-east-1", "encrypt": "true", "use_path_style": "false"}
	out, err := Generate(&cfg, testSeg, ec2Leaf())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`(?m)^\s+encrypt\s+= true$`, `(?m)^\s+use_path_style\s+= false$`, `(?m)^\s+bucket\s+= "my-state"$`} {
		if !regexp.MustCompile(want).MatchString(out) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
}

func TestGenerate_moduleSourceWithoutMajor(t *testing.T) {
	l := makeLeaf([]string{"web"}, map[string]*leaf.Module{"web": {Source: "ec2"}})
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), `source "ec2" does not match <cloud>/<major>/... format`) {
		t.Errorf("got: %v", err)
	}
}

func TestGenerate_aliasNameErrors(t *testing.T) {
	t.Run("not an identifier", func(t *testing.T) {
		mkAcctRegionDir(t, "aws", "team.prod", "us-west-2")
		l := ec2Leaf()
		l.ProviderAliasClouds = []string{"aws"}
		l.ProviderAliases = map[string][]leaf.ProviderAlias{"aws": {{Account: "team.prod", Region: "us-west-2"}}}
		_, err := Generate(testCfg, testSeg, l)
		if err == nil || !strings.Contains(err.Error(), `derived alias name "team.prod_us_west_2" is not a valid HCL identifier`) {
			t.Errorf("got: %v", err)
		}
	})
	t.Run("duplicate", func(t *testing.T) {
		mkAcctRegionDir(t, "aws", "team-a", "us-west-2")
		mkAcctRegionDir(t, "aws", "team_a", "us-west-2")
		l := ec2Leaf()
		l.ProviderAliasClouds = []string{"aws"}
		l.ProviderAliases = map[string][]leaf.ProviderAlias{"aws": {
			{Account: "team-a", Region: "us-west-2"},
			{Account: "team_a", Region: "us-west-2"},
		}}
		_, err := Generate(testCfg, testSeg, l)
		if err == nil || !strings.Contains(err.Error(), `duplicate alias name "team_a_us_west_2"`) {
			t.Errorf("got: %v", err)
		}
	})
}

func TestGenerate_aliasForCloudWithoutModulesUsesPinAlone(t *testing.T) {
	cfg := awsProject(t, `aws:
  source: hashicorp/aws
datadog:
  source: datadog/datadog
  config:
    api_url: https://api.example.com
`)
	if err := os.MkdirAll(filepath.Join(cfg.Root, "infra", "datadog", "monitoring", "eu"), 0o755); err != nil {
		t.Fatal(err)
	}
	l := ec2Leaf()
	l.ProviderAliasClouds = []string{"datadog"}
	l.ProviderAliases = map[string][]leaf.ProviderAlias{"datadog": {{Account: "monitoring", Region: "eu"}}}
	l.ProviderVersions = map[string]string{"datadog": "3.40.0"}
	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`version = "3.40.0"  # from: leaf: provider_versions`,
		`alias = "monitoring_eu"`,
		`api_url = "https://api.example.com"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestGenerate_aliasConfigIsACopy(t *testing.T) {
	cfg := awsProject(t, `aws:
  source: hashicorp/aws
  config:
    profile: "${profile}"
    region: "${region}"
    assume_role:
      role_arn: arn:aws:iam::123456789012:role/deploy
`)
	if err := os.MkdirAll(filepath.Join(cfg.Root, "infra", "aws", "audit", "eu-west-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	l := ec2Leaf()
	l.ProviderAliasClouds = []string{"aws"}
	l.ProviderAliases = map[string][]leaf.ProviderAlias{"aws": {{Account: "audit", Region: "eu-west-1"}}}
	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	// Both blocks carry the nested block; only the alias gets the alias target.
	if got := strings.Count(out, "  assume_role {\n"); got != 2 {
		t.Errorf("assume_role blocks = %d, want 2:\n%s", got, out)
	}
	if !strings.Contains(out, `profile = "waldman"`) || !strings.Contains(out, `profile = "audit"`) {
		t.Errorf("default and alias profiles must differ:\n%s", out)
	}
}

func TestGenerate_moduleVarScalarTypes(t *testing.T) {
	l := makeLeaf([]string{"web"}, map[string]*leaf.Module{"web": {Source: "aws/5/ec2", Vars: map[string]interface{}{
		"ec2_monitoring": true,
		"ec2_public_ip":  false,
		"ec2_count":      3,
		"ec2_ratio":      0.25,
		"ec2_key_name":   nil,
	}}})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ec2_monitoring = true", "ec2_public_ip = false", "ec2_count = 3", "ec2_ratio = 0.25", "ec2_key_name = null",
	} {
		if !strings.Contains(out, want+"  # from:") {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// YAML decodes an unquoted date into a time.Time. Wherever it sits in a
// module var, the error names the module and var and says to quote it.
func TestGenerate_moduleVarUnquotedDate(t *testing.T) {
	date := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	stamp := time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		v    interface{}
		want string
	}{
		"scalar":    {date, `unquoted date 2026-01-01; quote it: "2026-01-01"`},
		"timestamp": {stamp, `unquoted date 2026-01-01T10:30:00Z; quote it: "2026-01-01T10:30:00Z"`},
		"in list":   {[]interface{}{"a", date}, `unquoted date 2026-01-01`},
		"in map":    {map[string]interface{}{"expires": date}, `unquoted date 2026-01-01`},
		"deep map":  {map[string]interface{}{"a": []interface{}{date}}, `unquoted date 2026-01-01`},
	} {
		t.Run(name, func(t *testing.T) {
			l := makeLeaf([]string{"web"}, map[string]*leaf.Module{"web": {Source: "aws/5/ec2", Vars: map[string]interface{}{"ec2_expiry": c.v}}})
			_, err := Generate(testCfg, testSeg, l)
			if err == nil || !strings.Contains(err.Error(), `module "web" var "ec2_expiry": `+c.want) {
				t.Errorf("got: %v", err)
			}
		})
	}
}

func TestGenerate_unsupportedVarType(t *testing.T) {
	l := makeLeaf([]string{"web"}, map[string]*leaf.Module{"web": {Source: "aws/5/ec2", Vars: map[string]interface{}{"ec2_x": struct{}{}}}})
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), `module "web" var "ec2_x": unsupported type struct {}`) {
		t.Errorf("got: %v", err)
	}
}

// The same date reached through ${vars.<name>} — whole value or inline —
// is the same error, not a silently stringified time.
func TestGenerate_varsRefUnquotedDate(t *testing.T) {
	for _, ref := range []string{"${vars.expires}", "until ${vars.expires}"} {
		l := makeLeaf([]string{"web"}, map[string]*leaf.Module{"web": {Source: "aws/5/ec2", Vars: map[string]interface{}{"ec2_expiry": ref}}})
		l.Inherited = emptyInherited()
		l.Inherited.Vars["expires"] = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		_, err := Generate(testCfg, testSeg, l)
		if err == nil || !strings.Contains(err.Error(), `module "web" var "ec2_expiry": unquoted date 2026-01-01; quote it: "2026-01-01"`) {
			t.Errorf("%s: got: %v", ref, err)
		}
	}
}

func TestGenerate_providerConfigLists(t *testing.T) {
	cfg := awsProject(t, `aws:
  source: hashicorp/aws
  config:
    allowed_account_ids: ["123456789012", "${profile}"]
    ports: [80, 443]
    flags: [true, false]
    empty: []
    assume_role:
      transitive_tag_keys: [Team]
`)
	out, err := Generate(cfg, testSeg, ec2Leaf())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  allowed_account_ids = [\"123456789012\", \"waldman\"]\n",
		"  ports = [80, 443]\n",
		"  flags = [true, false]\n",
		"  empty = []\n",
		"    transitive_tag_keys = [\"Team\"]\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestGenerate_providerConfigUnsupportedValues(t *testing.T) {
	for name, c := range map[string]struct{ config, want string }{
		"map in list":  {"    bad: [{a: 1}]\n", `provider "aws": config "bad": list items must be strings, numbers, or booleans`},
		"list in list": {"    bad: [[1]]\n", `provider "aws": config "bad": list items must be strings, numbers, or booleans`},
		"date":         {"    bad: 2026-01-01\n", `provider "aws": config "bad": unquoted date 2026-01-01; quote it: "2026-01-01"`},
		"date in list": {"    bad: [2026-01-01]\n", `provider "aws": config "bad": unquoted date 2026-01-01`},
		"null":         {"    bad: null\n", `provider "aws": config "bad": null is not a supported value; remove the key`},
		"nested":       {"    assume_role:\n      bad: 2026-01-01\n", `provider "aws": config "assume_role.bad": unquoted date 2026-01-01`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := awsProject(t, "aws:\n  source: hashicorp/aws\n  config:\n"+c.config)
			_, err := Generate(cfg, testSeg, ec2Leaf())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("expected error containing %q, got: %v", c.want, err)
			}
		})
	}
}

func TestGenerate_inheritedRemoteOffConventionRejectedWhenReferenced(t *testing.T) {
	l := makeLeaf([]string{"web"}, map[string]*leaf.Module{"web": {Source: "aws/5/ec2", Vars: map[string]interface{}{
		"ec2_vpc_id": "${remotes.net.vpc.vpc_id}",
	}}})
	l.Inherited = emptyInherited()
	l.Inherited.RemoteState["net"] = "infra/aws/net.yaml"
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), `remote_state "net": invalid leaf path "infra/aws/net.yaml"`) {
		t.Errorf("got: %v", err)
	}
}

func TestGenerate_moduleOutputsUnreadable(t *testing.T) {
	t.Run("module path is a file", func(t *testing.T) {
		modules := t.TempDir()
		os.MkdirAll(filepath.Join(modules, "aws", "5"), 0o755)
		os.WriteFile(filepath.Join(modules, "aws", "5", "ec2"), nil, 0o644)
		_, err := Generate(localModuleCfg(t, modules), testSeg, ec2Leaf())
		if err == nil || !strings.Contains(err.Error(), `module "web": reading module outputs`) {
			t.Errorf("got: %v", err)
		}
	})
	t.Run("tf file unreadable", func(t *testing.T) {
		modules := t.TempDir()
		dir := filepath.Join(modules, "aws", "5", "ec2")
		os.MkdirAll(dir, 0o755)
		os.Symlink(filepath.Join(dir, "absent"), filepath.Join(dir, "outputs.tf"))
		_, err := Generate(localModuleCfg(t, modules), testSeg, ec2Leaf())
		if err == nil || !strings.Contains(err.Error(), `module "web": reading module outputs`) {
			t.Errorf("got: %v", err)
		}
	})
}

func TestGenerate_moduleOutputsSkipNonTF(t *testing.T) {
	modules := t.TempDir()
	writeModuleFile(t, modules, "aws/5/ec2", "README.md", "output \"x\" {\n  sensitive = true\n}\n")
	writeModuleFile(t, modules, "aws/5/ec2/examples", "main.tf", "output \"x\" {\n  sensitive = true\n}\n")
	writeOutputsTF(t, modules, "aws/5/ec2", "output \"id\" {\n  value = 1\n}\n")
	out, err := Generate(localModuleCfg(t, modules), testSeg, ec2Leaf())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rootOutputBlock(out, "web"), "sensitive") {
		t.Errorf("only top-level .tf files count; got:\n%s", rootOutputBlock(out, "web"))
	}
}

func TestProviderValToHCL_unsupportedType(t *testing.T) {
	_, err := providerValToHCL(struct{}{}, testSeg)
	if err == nil || err.Error() != "unsupported type struct {}" {
		t.Errorf("got: %v", err)
	}
}
