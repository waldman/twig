package generate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/waldman/twig/internal/config"
	"github.com/waldman/twig/internal/leaf"
	"github.com/waldman/twig/internal/pathparse"
)

var testSeg = &pathparse.Segments{
	Cloud:       "aws",
	Profile:     "waldman",
	Region:      "us-east-1",
	Environment: "production",
	Class:       "services",
	Component:   "my-app",
}

var testCfg *config.Config

func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "twig-generate-test-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(root)

	// providers.yaml for the aws cloud context used by most tests
	awsDir := filepath.Join(root, "infra", "aws")
	if err := os.MkdirAll(awsDir, 0o755); err != nil {
		panic(err)
	}
	awsProviders := `aws:
  source: hashicorp/aws
  config:
    profile: "${profile}"
    region: "${region}"
datadog:
  source: datadog/datadog
  config:
    api_key: "test-key"
`
	if err := os.WriteFile(filepath.Join(awsDir, "providers.yaml"), []byte(awsProviders), 0o644); err != nil {
		panic(err)
	}

	// providers.yaml for the gcp cloud context
	gcpDir := filepath.Join(root, "infra", "gcp")
	if err := os.MkdirAll(gcpDir, 0o755); err != nil {
		panic(err)
	}
	gcpProviders := `gcp:
  source: hashicorp/google
  config:
    project: "${profile}"
    region: "${region}"
`
	if err := os.WriteFile(filepath.Join(gcpDir, "providers.yaml"), []byte(gcpProviders), 0o644); err != nil {
		panic(err)
	}

	testCfg = &config.Config{
		ModulesPath: "/modules",
		Backend:     config.Backend{"bucket": "my-state", "region": "us-east-1"},
		Root:        root,
	}

	os.Exit(m.Run())
}

func makeLeaf(keys []string, modules map[string]*leaf.Module) *leaf.Leaf {
	return &leaf.Leaf{ModuleKeys: keys, Modules: modules}
}

func TestGenerate_pathVarsInjected(t *testing.T) {
	l := makeLeaf([]string{"s3_bucket"}, map[string]*leaf.Module{
		"s3_bucket": {Source: "aws/5/s3-bucket"},
	})

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`cloud       = "aws"`,
		`profile     = "waldman"`,
		`region      = "us-east-1"`,
		`environment = "production"`,
		`class       = "services"`,
		`component   = "my-app"`,
		`module      = "s3_bucket"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
}

func TestGenerate_moduleVarIsInstanceKey(t *testing.T) {
	l := makeLeaf([]string{"iam_cicd", "iam_infra"}, map[string]*leaf.Module{
		"iam_cicd":  {Source: "aws/5/iam-user"},
		"iam_infra": {Source: "aws/5/iam-user"},
	})

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, `module      = "iam_cicd"`) {
		t.Error("missing module = iam_cicd")
	}
	if !strings.Contains(out, `module      = "iam_infra"`) {
		t.Error("missing module = iam_infra")
	}
}

func TestGenerate_crossRefPure(t *testing.T) {
	l := makeLeaf([]string{"bucket", "policy"}, map[string]*leaf.Module{
		"bucket": {Source: "aws/5/s3-bucket"},
		"policy": {Source: "aws/5/iam-policy", Vars: map[string]interface{}{
			"target_arn": "${modules.bucket.bucket_arn}",
		}},
	})

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	// pure ref → unquoted
	if !strings.Contains(out, "target_arn = module.bucket.bucket_arn") {
		t.Errorf("expected unquoted cross-ref, got:\n%s", out)
	}
}

func TestGenerate_crossRefMixed(t *testing.T) {
	l := makeLeaf([]string{"bucket", "policy"}, map[string]*leaf.Module{
		"bucket": {Source: "aws/5/s3-bucket"},
		"policy": {Source: "aws/5/iam-policy", Vars: map[string]interface{}{
			"wildcard_arn": "${modules.bucket.bucket_arn}/*",
		}},
	})

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	// mixed → interpolated string
	if !strings.Contains(out, `wildcard_arn = "${module.bucket.bucket_arn}/*"`) {
		t.Errorf("expected interpolated cross-ref, got:\n%s", out)
	}
}

func TestGenerate_crossRefUndeclared(t *testing.T) {
	l := makeLeaf([]string{"policy"}, map[string]*leaf.Module{
		"policy": {Source: "aws/5/iam-policy", Vars: map[string]interface{}{
			"arn": "${modules.nonexistent.arn}",
		}},
	})

	_, err := Generate(testCfg, testSeg, l)
	if err == nil {
		t.Fatal("expected error for undeclared cross-ref, got nil")
	}
	if !strings.Contains(err.Error(), "nonexistent") {
		t.Errorf("error should mention undeclared instance, got: %v", err)
	}
}

func TestGenerate_backendKey(t *testing.T) {
	l := makeLeaf([]string{"s3_bucket"}, map[string]*leaf.Module{
		"s3_bucket": {Source: "aws/5/s3-bucket"},
	})

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	want := `"infra/aws/waldman/us-east-1/production/services/my-app/terraform.tfstate"`
	if !strings.Contains(out, want) {
		t.Errorf("backend key missing %s in:\n%s", want, out)
	}
}

func TestGenerate_declarationOrder(t *testing.T) {
	l := makeLeaf([]string{"zzz", "aaa"}, map[string]*leaf.Module{
		"zzz": {Source: "aws/5/s3-bucket"},
		"aaa": {Source: "aws/5/dynamodb"},
	})

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	zIdx := strings.Index(out, `module "zzz"`)
	aIdx := strings.Index(out, `module "aaa"`)
	if zIdx == -1 || aIdx == -1 {
		t.Fatal("module blocks not found")
	}
	if zIdx > aIdx {
		t.Error("declaration order not preserved: zzz should appear before aaa")
	}
}

func TestGenerate_gitModuleSource(t *testing.T) {
	gitCfg := &config.Config{
		ModulesPath: "github.com/waldman/terraform//modules",
		ModulesRef:  "v1.0.0",
		Backend:     config.Backend{"bucket": "my-state", "region": "us-east-1"},
		Root:        testCfg.Root,
	}
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{
		"vpc": {Source: "aws/5/vpc"},
	})

	out, err := Generate(gitCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	want := `source = "git::https://github.com/waldman/terraform.git//modules/aws/5/vpc?ref=v1.0.0"`
	if !strings.Contains(out, want) {
		t.Errorf("expected git source URL, got:\n%s", out)
	}
}

func TestStringToHCL(t *testing.T) {
	resolve := func(ns, key, field string) string { return "module." + key + "." + field }
	inherited := map[string]interface{}{"vpn_cidr": "10.30.0.0/16"}

	cases := []struct {
		input string
		want  string
	}{
		{"plain string", `"plain string"`},
		{"${modules.x.arn}", "module.x.arn"},
		{"${modules.x.arn}/*", `"${module.x.arn}/*"`},
		{"prefix-${modules.x.arn}-suffix", `"prefix-${module.x.arn}-suffix"`},
		{"${vars.vpn_cidr}", `"10.30.0.0/16"`},
		{"cidr:${vars.vpn_cidr}/32", `"cidr:10.30.0.0/16/32"`},
		// path variables from module_defaults must expand to literal values
		{"${class}", `"services"`},
		{"rg-${class}", `"rg-services"`},
	}

	for _, tc := range cases {
		got, err := stringToHCL(tc.input, resolve, inherited, testSeg)
		if err != nil || got != tc.want {
			t.Errorf("stringToHCL(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestGenerate_remoteStateBlocks(t *testing.T) {
	// The alias must be referenced somewhere for the data block to be emitted
	// (lazy emission — see specs/04_generation.md).
	l := &leaf.Leaf{
		ModuleKeys: []string{"ec2"},
		Modules: map[string]*leaf.Module{
			"ec2": {
				Source: "aws/5/ec2",
				Vars:   map[string]interface{}{"ec2_vpc_id": "${remotes.vpc.main.vpc_id}"},
			},
		},
		RemoteStateKeys: []string{"vpc"},
		RemoteState:     map[string]string{"vpc": "infra/aws/waldman/us-east-1/base/vpc/test.yaml"},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`data "terraform_remote_state" "vpc"`,
		`backend = "s3"`,
		`key         = "infra/aws/waldman/us-east-1/base/vpc/test/terraform.tfstate"`,
		`bucket      = "my-state"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\ngot:\n%s", want, out)
		}
	}
}

func TestGenerate_requiredProviders(t *testing.T) {
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`required_version = ">= 1.10"`,
		`required_providers`,
		`aws = {`,
		`source  = "hashicorp/aws"`,
		`version = "~> 5.0"`,
		`provider "aws"`,
		`profile = "waldman"`,
		`region = "us-east-1"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\ngot:\n%s", want, out)
		}
	}
}

func TestGenerate_gcpProviderHCLName(t *testing.T) {
	gcpSeg := &pathparse.Segments{
		Cloud: "gcp", Profile: "my-project", Region: "us-central1",
		Environment: "dev", Class: "compute", Component: "web",
	}
	gcpCfg := &config.Config{
		ModulesPath: "/modules",
		Backend:     config.Backend{"bucket": "my-state", "region": "us-east-1"},
		Root:        testCfg.Root,
	}
	l := makeLeaf([]string{"vm"}, map[string]*leaf.Module{"vm": {Source: "gcp/5/compute-instance"}})
	out, err := Generate(gcpCfg, gcpSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	// providers.yaml key is "gcp" but source is hashicorp/google → HCL name is "google"
	if !strings.Contains(out, `google = {`) {
		t.Errorf("HCL provider name should be 'google' (last segment of hashicorp/google)\ngot:\n%s", out)
	}
	if !strings.Contains(out, `provider "google"`) {
		t.Errorf("missing provider google block\ngot:\n%s", out)
	}
	if !strings.Contains(out, `project = "my-project"`) {
		t.Errorf("missing project substitution\ngot:\n%s", out)
	}
}

func TestGenerate_missingProviderEntry(t *testing.T) {
	// providers.yaml for aws exists but has no "nonexistent" entry
	l := makeLeaf([]string{"x"}, map[string]*leaf.Module{"x": {Source: "nonexistent/5/thing"}})
	_, err := Generate(testCfg, testSeg, l)
	if err == nil {
		t.Fatal("expected error when cloud missing from providers.yaml, got nil")
	}
	if !strings.Contains(err.Error(), "nonexistent") {
		t.Errorf("error should mention missing cloud, got: %v", err)
	}
}

func TestGenerate_missingProvidersFile(t *testing.T) {
	// cloud path has no providers.yaml
	noProvSeg := &pathparse.Segments{
		Cloud: "noproviders", Profile: "p", Region: "r",
		Environment: "e", Class: "c", Component: "x",
	}
	l := makeLeaf([]string{"x"}, map[string]*leaf.Module{"x": {Source: "noproviders/1/thing"}})
	_, err := Generate(testCfg, noProvSeg, l)
	if err == nil {
		t.Fatal("expected error for missing providers.yaml, got nil")
	}
	if !strings.Contains(err.Error(), "providers.yaml") {
		t.Errorf("error should mention providers.yaml, got: %v", err)
	}
}

func TestGenerate_conflictingMajors(t *testing.T) {
	l := makeLeaf([]string{"vpc", "ec2"}, map[string]*leaf.Module{
		"vpc": {Source: "aws/5/vpc"},
		"ec2": {Source: "aws/4/ec2"},
	})
	_, err := Generate(testCfg, testSeg, l)
	if err == nil {
		t.Fatal("expected error for conflicting major versions, got nil")
	}
	if !strings.Contains(err.Error(), "aws") {
		t.Errorf("error should mention cloud, got: %v", err)
	}
}

func TestGenerate_multiProvider(t *testing.T) {
	// aws + datadog both declared in infra/aws/providers.yaml
	l := makeLeaf([]string{"ec2", "monitor"}, map[string]*leaf.Module{
		"ec2":     {Source: "aws/5/ec2"},
		"monitor": {Source: "datadog/1/monitor"},
	})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`provider "aws"`,
		`provider "datadog"`,
		`aws = {`,
		`datadog = {`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\ngot:\n%s", want, out)
		}
	}
}

func TestGenerate_remoteStateRef(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys: []string{"ec2"},
		Modules: map[string]*leaf.Module{
			"ec2": {
				Source: "aws/5/ec2",
				Vars:   map[string]interface{}{"ec2_vpc_id": "${remotes.vpc.main.vpc_id}"},
			},
		},
		RemoteStateKeys: []string{"vpc"},
		RemoteState:     map[string]string{"vpc": "infra/aws/waldman/us-east-1/base/vpc/test.yaml"},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "ec2_vpc_id = data.terraform_remote_state.vpc.outputs.main.vpc_id") {
		t.Errorf("expected remote state ref, got:\n%s", out)
	}
}

func TestGenerate_remoteStateRefMixed(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys: []string{"ec2"},
		Modules: map[string]*leaf.Module{
			"ec2": {
				Source: "aws/5/ec2",
				Vars:   map[string]interface{}{"ec2_tag": "${remotes.vpc.main.name}/ec2"},
			},
		},
		RemoteStateKeys: []string{"vpc"},
		RemoteState:     map[string]string{"vpc": "infra/aws/waldman/us-east-1/base/vpc/test.yaml"},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, `ec2_tag = "${data.terraform_remote_state.vpc.outputs.main.name}/ec2"`) {
		t.Errorf("expected interpolated remote state ref, got:\n%s", out)
	}
}

func TestGenerate_inheritedVarsNotAutoInjected(t *testing.T) {
	// Inherited vars must NOT be auto-injected into module blocks. They are
	// available only through explicit ${vars.x} references in module vars.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	l.Inherited = &leaf.Inherited{Vars: map[string]interface{}{"cost_center": "engineering"}}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "cost_center") {
		t.Errorf("inherited var must not be auto-injected without explicit ${vars.x} reference:\n%s", out)
	}
}

func TestGenerate_varsRefResolvesToInherited(t *testing.T) {
	// ${vars.x} in a leaf's module vars resolves to the inherited value.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{
		"ec2": {Source: "aws/5/ec2", Vars: map[string]interface{}{
			"ec2_cost_center": "${vars.cost_center}",
		}},
	})
	l.Inherited = &leaf.Inherited{Vars: map[string]interface{}{"cost_center": "engineering"}}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `ec2_cost_center = "engineering"`) {
		t.Errorf("${vars.cost_center} did not resolve to inherited value:\n%s", out)
	}
}

func TestGenerate_varsRefUndeclared(t *testing.T) {
	// ${vars.x} where x is not in the merged vars: section is a fatal error.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{
		"ec2": {Source: "aws/5/ec2", Vars: map[string]interface{}{
			"ec2_tag": "${vars.nonexistent}",
		}},
	})
	l.Inherited = &leaf.Inherited{Vars: map[string]interface{}{}}

	_, err := Generate(testCfg, testSeg, l)
	if err == nil {
		t.Fatal("expected error for undeclared vars ref, got nil")
	}
	if !strings.Contains(err.Error(), "nonexistent") {
		t.Errorf("error should mention undeclared var name, got: %v", err)
	}
}

func TestGenerate_inheritedVarsCrossRefRejected(t *testing.T) {
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	l.Inherited = &leaf.Inherited{Vars: map[string]interface{}{"bad": "${modules.ec2.output}"}}

	_, err := Generate(testCfg, testSeg, l)
	if err == nil {
		t.Fatal("expected error for cross-ref in inherited vars, got nil")
	}
	if !strings.Contains(err.Error(), "vars.yaml") {
		t.Errorf("error should mention vars.yaml, got: %v", err)
	}
}

func TestGenerate_remoteStateBlocksBeforeModules(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys: []string{"ec2"},
		Modules: map[string]*leaf.Module{
			"ec2": {
				Source: "aws/5/ec2",
				Vars:   map[string]interface{}{"ec2_vpc_id": "${remotes.vpc.main.vpc_id}"},
			},
		},
		RemoteStateKeys: []string{"vpc"},
		RemoteState:     map[string]string{"vpc": "infra/aws/waldman/us-east-1/base/vpc/test.yaml"},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	dataIdx := strings.Index(out, `data "terraform_remote_state"`)
	modIdx := strings.Index(out, `module "ec2"`)
	if dataIdx == -1 || modIdx == -1 {
		t.Fatal("expected both data and module blocks")
	}
	if dataIdx > modIdx {
		t.Error("remote state blocks must appear before module blocks")
	}
}

// -----------------------------------------------------------------------------
// module_defaults injection
// -----------------------------------------------------------------------------

func TestGenerate_moduleDefaultsInjectedForMatchingSource(t *testing.T) {
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
	l.Inherited = &leaf.Inherited{
		ModuleDefaults: map[string]map[string]interface{}{
			"aws/5/vpc": {"vpc_cidr_block": "10.0.0.0/16"},
		},
		ModuleDefaultsOrigins: map[string]map[string]string{
			"aws/5/vpc": {"vpc_cidr_block": "infra/aws/vars.yaml"},
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `vpc_cidr_block = "10.0.0.0/16"`) {
		t.Errorf("expected inherited module_default injected:\n%s", out)
	}
	if !strings.Contains(out, `# from: infra/aws/vars.yaml: module_defaults."aws/5/vpc"`) {
		t.Errorf("expected provenance comment for module_defaults var:\n%s", out)
	}
}

func TestGenerate_moduleDefaultsNotInjectedForDifferentSource(t *testing.T) {
	// module_defaults keyed on aws/5/vpc must NOT apply to an ec2 module.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	l.Inherited = &leaf.Inherited{
		ModuleDefaults: map[string]map[string]interface{}{
			"aws/5/vpc": {"vpc_cidr_block": "10.0.0.0/16"},
		},
		ModuleDefaultsOrigins: map[string]map[string]string{
			"aws/5/vpc": {"vpc_cidr_block": "infra/aws/vars.yaml"},
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "vpc_cidr_block") {
		t.Errorf("vpc default leaked into ec2 module block:\n%s", out)
	}
}

func TestGenerate_moduleDefaultsLeafOverrides(t *testing.T) {
	// Leaf's own module.vars wins per-key over module_defaults for same key.
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{
		"vpc": {Source: "aws/5/vpc", Vars: map[string]interface{}{"vpc_cidr_block": "10.99.0.0/16"}},
	})
	l.Inherited = &leaf.Inherited{
		ModuleDefaults: map[string]map[string]interface{}{
			"aws/5/vpc": {"vpc_cidr_block": "10.0.0.0/16"},
		},
		ModuleDefaultsOrigins: map[string]map[string]string{
			"aws/5/vpc": {"vpc_cidr_block": "infra/aws/vars.yaml"},
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `vpc_cidr_block = "10.99.0.0/16"`) {
		t.Errorf("leaf should override inherited default:\n%s", out)
	}
	if strings.Contains(out, `"10.0.0.0/16"`) {
		t.Errorf("inherited default should be overridden, not present in output:\n%s", out)
	}
	if !strings.Contains(out, `# from: leaf: modules.vpc.vars`) {
		t.Errorf("expected leaf provenance on overriding value:\n%s", out)
	}
}

func TestGenerate_moduleDefaultsVarsRefResolves(t *testing.T) {
	// A ${vars.x} reference inside a module_defaults value resolves against
	// the merged inherited vars: for the consuming leaf.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	l.Inherited = &leaf.Inherited{
		Vars: map[string]interface{}{"cost_center": "engineering"},
		ModuleDefaults: map[string]map[string]interface{}{
			"aws/5/ec2": {"ec2_cost_center": "${vars.cost_center}"},
		},
		ModuleDefaultsOrigins: map[string]map[string]string{
			"aws/5/ec2": {"ec2_cost_center": "infra/aws/vars.yaml"},
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `ec2_cost_center = "engineering"`) {
		t.Errorf("expected ${vars.cost_center} in module_defaults to resolve:\n%s", out)
	}
}

// -----------------------------------------------------------------------------
// remote_state in vars.yaml + lazy emission
// -----------------------------------------------------------------------------

func TestGenerate_inheritedRemoteStateEmittedWhenReferenced(t *testing.T) {
	// Alias declared only in inherited remote_state; leaf references it via ${remote.x.y}.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{
		"ec2": {
			Source: "aws/5/ec2",
			Vars:   map[string]interface{}{"ec2_subnet_id": "${remotes.network.vpc.first_public_subnet_id}"},
		},
	})
	l.Inherited = &leaf.Inherited{
		RemoteState: map[string]string{
			"network": "infra/aws/waldman/us-east-1/base/network/main.yaml",
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `data "terraform_remote_state" "network"`) {
		t.Errorf("expected data block for inherited remote alias:\n%s", out)
	}
	if !strings.Contains(out, `ec2_subnet_id = data.terraform_remote_state.network.outputs.vpc.first_public_subnet_id`) {
		t.Errorf("expected ${remote.network.x} to resolve to data source:\n%s", out)
	}
}

func TestGenerate_inheritedRemoteStateNotEmittedWhenUnreferenced(t *testing.T) {
	// Alias declared in inherited remote_state but never referenced ⇒ no data block.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	l.Inherited = &leaf.Inherited{
		RemoteState: map[string]string{
			"network": "infra/aws/waldman/us-east-1/base/network/main.yaml",
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "terraform_remote_state") {
		t.Errorf("unreferenced inherited remote_state should NOT produce a data block:\n%s", out)
	}
}

func TestGenerate_leafRemoteStateOverridesInherited(t *testing.T) {
	// Same alias in both inherited remote_state and leaf remote_state: leaf wins.
	l := &leaf.Leaf{
		ModuleKeys: []string{"ec2"},
		Modules: map[string]*leaf.Module{
			"ec2": {
				Source: "aws/5/ec2",
				Vars:   map[string]interface{}{"ec2_vpc_id": "${remotes.network.vpc.vpc_id}"},
			},
		},
		RemoteStateKeys: []string{"network"},
		RemoteState: map[string]string{
			"network": "infra/aws/waldman/us-east-1/base/leaf-wins/main.yaml",
		},
		Inherited: &leaf.Inherited{
			RemoteState: map[string]string{
				"network": "infra/aws/waldman/us-east-1/base/inherited-loses/main.yaml",
			},
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "leaf-wins/main/terraform.tfstate") {
		t.Errorf("expected leaf remote_state to override inherited:\n%s", out)
	}
	if strings.Contains(out, "inherited-loses") {
		t.Errorf("inherited remote_state should not appear:\n%s", out)
	}
}

func TestGenerate_moduleDefaultsRemoteRefEmitsDataBlock(t *testing.T) {
	// A ${remote.x.y} reference inside a module_defaults value triggers
	// emission of the data block for that alias (lazy emission includes
	// module_defaults refs, not just leaf refs).
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	l.Inherited = &leaf.Inherited{
		RemoteState: map[string]string{
			"network": "infra/aws/waldman/us-east-1/base/network/main.yaml",
		},
		ModuleDefaults: map[string]map[string]interface{}{
			"aws/5/ec2": {"ec2_subnet_id": "${remotes.network.vpc.first_public_subnet_id}"},
		},
		ModuleDefaultsOrigins: map[string]map[string]string{
			"aws/5/ec2": {"ec2_subnet_id": "infra/aws/vars.yaml"},
		},
	}

	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `data "terraform_remote_state" "network"`) {
		t.Errorf("expected data block for alias referenced from module_defaults:\n%s", out)
	}
}

// -----------------------------------------------------------------------------
// Provenance comments
// -----------------------------------------------------------------------------

func TestGenerate_provenancePathVars(t *testing.T) {
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`cloud       = "aws"  # from: path`,
		`profile     = "waldman"  # from: path`,
		`module      = "ec2"  # from: path`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected path provenance %q\ngot:\n%s", want, out)
		}
	}
}

func TestGenerate_provenanceLeafVar(t *testing.T) {
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{
		"ec2": {Source: "aws/5/ec2", Vars: map[string]interface{}{"ec2_ami": "ami-abc"}},
	})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `ec2_ami = "ami-abc"  # from: leaf: modules.ec2.vars`) {
		t.Errorf("expected leaf provenance:\n%s", out)
	}
}

func TestGenerate_provenanceModuleDefault(t *testing.T) {
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}})
	l.Inherited = &leaf.Inherited{
		ModuleDefaults: map[string]map[string]interface{}{
			"aws/5/ec2": {"ec2_instance_type": "t3.small"},
		},
		ModuleDefaultsOrigins: map[string]map[string]string{
			"aws/5/ec2": {"ec2_instance_type": filepath.Join(testCfg.Root, "infra", "aws", "vars.yaml")},
		},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `ec2_instance_type = "t3.small"  # from: infra/aws/vars.yaml: module_defaults."aws/5/ec2"`) {
		t.Errorf("expected module_defaults provenance relative to the project root:\n%s", out)
	}
	if strings.Contains(out, "# from: "+testCfg.Root) {
		t.Errorf("provenance comment must not contain the absolute project root:\n%s", out)
	}
}

// -----------------------------------------------------------------------------
// Reference validation with effective merged state
// -----------------------------------------------------------------------------

func TestGenerate_remoteRefValidatesAgainstInherited(t *testing.T) {
	// A leaf can reference an alias that only exists in inherited remote_state.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{
		"ec2": {
			Source: "aws/5/ec2",
			Vars:   map[string]interface{}{"ec2_vpc_id": "${remotes.network.vpc.vpc_id}"},
		},
	})
	l.Inherited = &leaf.Inherited{
		RemoteState: map[string]string{
			"network": "infra/aws/waldman/us-east-1/base/network/main.yaml",
		},
	}

	_, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatalf("inherited alias should satisfy leaf ref, got: %v", err)
	}
}

func TestGenerate_remoteRefUnknownFailsWithInherited(t *testing.T) {
	// If neither leaf nor inherited has the alias, fail.
	l := makeLeaf([]string{"ec2"}, map[string]*leaf.Module{
		"ec2": {
			Source: "aws/5/ec2",
			Vars:   map[string]interface{}{"ec2_vpc_id": "${remotes.nowhere.vpc.vpc_id}"},
		},
	})
	l.Inherited = &leaf.Inherited{
		RemoteState: map[string]string{"other": "infra/aws/waldman/us-east-1/base/other/main.yaml"},
	}

	_, err := Generate(testCfg, testSeg, l)
	if err == nil {
		t.Fatal("expected error for unknown remote alias, got nil")
	}
	if !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("error should mention undeclared alias, got: %v", err)
	}
}

// -----------------------------------------------------------------------------
// Root-level output block generation
// -----------------------------------------------------------------------------

func localModuleCfg(t *testing.T, modulesDir string) *config.Config {
	t.Helper()
	return &config.Config{
		ModulesPath: modulesDir,
		Backend:     config.Backend{"bucket": "my-state", "region": "us-east-1"},
		Root:        testCfg.Root,
	}
}

func writeModuleFile(t *testing.T, modulesDir, source, name, content string) {
	t.Helper()
	dir := filepath.Join(modulesDir, source)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeOutputsTF(t *testing.T, modulesDir, source, content string) {
	t.Helper()
	writeModuleFile(t, modulesDir, source, "outputs.tf", content)
}

// rootOutputBlock returns the generated root output block named name, or ""
// when there is none.
func rootOutputBlock(out, name string) string {
	start := strings.Index(out, "output \""+name+"\" {\n")
	if start == -1 {
		return ""
	}
	end := strings.Index(out[start:], "\n}\n")
	return out[start : start+end+3]
}

func TestGenerate_rootOutputPerInstance(t *testing.T) {
	modulesDir := t.TempDir()
	writeOutputsTF(t, modulesDir, "aws/5/vpc", `
output "vpc_id" {
  value = aws_vpc.main.id
}

output "first_private_subnet_id" {
  value = aws_subnet.private[0].id
}
`)
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rootOutputBlock(out, "vpc"), "output \"vpc\" {\n  value = module.vpc\n}\n"; got != want {
		t.Errorf("root output block = %q, want %q\ngot:\n%s", got, want, out)
	}
	for _, flat := range []string{`output "vpc_id"`, `output "first_private_subnet_id"`} {
		if strings.Contains(out, flat) {
			t.Errorf("flat root output %s must not be emitted:\n%s", flat, out)
		}
	}
}

func TestGenerate_rootOutputsSameSourceTwice(t *testing.T) {
	// Two instances of one module source get two distinct root outputs, not
	// duplicate definitions of the module's output names.
	modulesDir := t.TempDir()
	writeOutputsTF(t, modulesDir, "aws/5/iam-user", `
output "user_name" {
  value = aws_iam_user.this.name
}
`)
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"deploy_user", "audit_user"}, map[string]*leaf.Module{
		"deploy_user": {Source: "aws/5/iam-user"},
		"audit_user":  {Source: "aws/5/iam-user"},
	})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, "\noutput \""); n != 2 {
		t.Errorf("want 2 root outputs, got %d:\n%s", n, out)
	}
	for _, key := range []string{"deploy_user", "audit_user"} {
		if rootOutputBlock(out, key) == "" {
			t.Errorf("missing root output %q:\n%s", key, out)
		}
	}
}

func TestGenerate_rootOutputsAfterModuleBlocks(t *testing.T) {
	modulesDir := t.TempDir()
	writeOutputsTF(t, modulesDir, "aws/5/vpc", `output "vpc_id" { value = aws_vpc.main.id }`)
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	modIdx := strings.Index(out, `module "vpc"`)
	outIdx := strings.Index(out, `output "vpc"`)
	if modIdx == -1 || outIdx == -1 {
		t.Fatal("expected both module and output blocks")
	}
	if outIdx < modIdx {
		t.Error("root output blocks must appear after module blocks")
	}
}

func TestGenerate_rootOutputsModuleWithoutOutputs(t *testing.T) {
	// A module that declares no outputs still gets a root output (value {}).
	modulesDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(modulesDir, "aws/5/no-outputs"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"x"}, map[string]*leaf.Module{"x": {Source: "aws/5/no-outputs"}})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatalf("a module without outputs must not be an error: %v", err)
	}
	if got, want := rootOutputBlock(out, "x"), "output \"x\" {\n  value = module.x\n}\n"; got != want {
		t.Errorf("root output block = %q, want %q", got, want)
	}
}

func TestGenerate_rootOutputsGitSourceAlwaysSensitive(t *testing.T) {
	// Git-sourced module files are not readable at generate time, so the
	// object output is always marked sensitive.
	gitCfg := &config.Config{
		ModulesPath: "github.com/waldman/terraform//modules",
		ModulesRef:  "v1.0.0",
		Backend:     config.Backend{"bucket": "my-state", "region": "us-east-1"},
		Root:        testCfg.Root,
	}
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})

	out, err := Generate(gitCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rootOutputBlock(out, "vpc"), "output \"vpc\" {\n  value = module.vpc\n  sensitive = true\n}\n"; got != want {
		t.Errorf("root output block = %q, want %q", got, want)
	}
}

func TestGenerate_rootOutputsMultiModule(t *testing.T) {
	modulesDir := t.TempDir()
	writeOutputsTF(t, modulesDir, "aws/5/vpc", `output "vpc_id" { value = aws_vpc.main.id }`)
	writeOutputsTF(t, modulesDir, "aws/5/s3-bucket", `output "bucket_arn" { value = aws_s3_bucket.main.arn }`)
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"vpc", "bucket"}, map[string]*leaf.Module{
		"vpc":    {Source: "aws/5/vpc"},
		"bucket": {Source: "aws/5/s3-bucket"},
	})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"vpc", "bucket"} {
		if want := "output \"" + key + "\" {\n  value = module." + key + "\n}\n"; rootOutputBlock(out, key) != want {
			t.Errorf("missing or wrong root output %q:\n%s", key, out)
		}
	}
	if strings.Index(out, `output "vpc"`) > strings.Index(out, `output "bucket"`) {
		t.Errorf("root outputs must follow module declaration order:\n%s", out)
	}
}

func TestGenerate_rootOutputsSensitiveObject(t *testing.T) {
	// One sensitive output marks the whole instance object sensitive.
	modulesDir := t.TempDir()
	writeOutputsTF(t, modulesDir, "aws/5/vm", `
output "public_ip" {
  value = aws_instance.main.public_ip
}
output "admin_password" {
  value     = random_password.admin.result
  sensitive = true
}
`)
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"vm"}, map[string]*leaf.Module{"vm": {Source: "aws/5/vm"}})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rootOutputBlock(out, "vm"), "output \"vm\" {\n  value = module.vm\n  sensitive = true\n}\n"; got != want {
		t.Errorf("root output block = %q, want %q", got, want)
	}
}

func TestGenerate_rootOutputsSensitiveAfterNestedBraces(t *testing.T) {
	// sensitive = true after an object-valued expression must still be found.
	modulesDir := t.TempDir()
	writeOutputsTF(t, modulesDir, "aws/5/iam-user", `
output "credentials" {
  value = {
    access_key_id = aws_iam_access_key.this.id
  }
  sensitive = true
}
`)
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"user"}, map[string]*leaf.Module{"user": {Source: "aws/5/iam-user"}})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rootOutputBlock(out, "user"), "sensitive = true") {
		t.Errorf("sensitive output with nested braces not detected:\n%s", out)
	}
}

func TestGenerate_rootOutputsSensitiveOutsideOutputsTF(t *testing.T) {
	// The module object includes outputs from every .tf file, so detection
	// scans every .tf file too.
	modulesDir := t.TempDir()
	writeOutputsTF(t, modulesDir, "aws/5/vm", `output "public_ip" { value = aws_instance.main.public_ip }`)
	writeModuleFile(t, modulesDir, "aws/5/vm", "main.tf", `
output "admin_password" {
  value     = random_password.admin.result
  sensitive = true
}
`)
	cfg := localModuleCfg(t, modulesDir)
	l := makeLeaf([]string{"vm"}, map[string]*leaf.Module{"vm": {Source: "aws/5/vm"}})

	out, err := Generate(cfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rootOutputBlock(out, "vm"), "sensitive = true") {
		t.Errorf("sensitive output declared outside outputs.tf not detected:\n%s", out)
	}
}

func TestGenerate_emptyLeafEmitsProviders(t *testing.T) {
	// A leaf with no modules (all commented out) must still emit provider and
	// required_providers blocks so Terraform can plan destruction of state resources.
	// Version constraint is omitted; the lock file governs.
	l := makeLeaf([]string{}, map[string]*leaf.Module{})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`required_providers`,
		`aws = {`,
		`source  = "hashicorp/aws"`,
		`provider "aws"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("empty-leaf output missing %q\ngot:\n%s", want, out)
		}
	}
	if strings.Contains(out, `version = "~>`) {
		t.Errorf("empty-leaf provider must not emit version constraint\ngot:\n%s", out)
	}
}

// mkAcctRegionDir creates infra/<cloud>/<account>/<region>/ under testCfg.Root
// so provider_aliases validation passes.
func mkAcctRegionDir(t *testing.T, cloud, account, region string) {
	t.Helper()
	dir := filepath.Join(testCfg.Root, "infra", cloud, account, region)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestGenerate_providerAliasHappyPath(t *testing.T) {
	mkAcctRegionDir(t, "aws", "waldman", "us-west-2")
	mkAcctRegionDir(t, "aws", "shared", "us-east-1")

	l := &leaf.Leaf{
		ModuleKeys:          []string{"ec2"},
		Modules:             map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}},
		ProviderAliasClouds: []string{"aws"},
		ProviderAliases: map[string][]leaf.ProviderAlias{
			"aws": {
				{Account: "waldman", Region: "us-west-2"},
				{Account: "shared", Region: "us-east-1"},
			},
		},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}

	// Default provider block still present (no alias line).
	if !strings.Contains(out, "provider \"aws\" {\n  profile = \"waldman\"\n  region = \"us-east-1\"\n}") {
		t.Errorf("default provider missing or malformed\ngot:\n%s", out)
	}
	// Aliased blocks present with correct profile/region overrides.
	for _, want := range []string{
		`alias = "waldman_us_west_2"`,
		`alias = "shared_us_east_1"`,
		"  profile = \"waldman\"\n  region = \"us-west-2\"",
		"  profile = \"shared\"\n  region = \"us-east-1\"",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("alias output missing %q\ngot:\n%s", want, out)
		}
	}
	// required_providers must contain exactly one aws row.
	if strings.Count(out, "aws = {") != 1 {
		t.Errorf("required_providers should have exactly one aws row, got:\n%s", out)
	}
}

func TestGenerate_providerAliasMissingDir(t *testing.T) {
	l := &leaf.Leaf{
		ProviderAliasClouds: []string{"aws"},
		ProviderAliases: map[string][]leaf.ProviderAlias{
			"aws": {{Account: "nonexistent", Region: "us-west-2"}},
		},
	}
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), "no such directory") {
		t.Errorf("expected missing-directory error, got: %v", err)
	}
}

func TestGenerate_providerAliasMatchesDefault(t *testing.T) {
	mkAcctRegionDir(t, "aws", "waldman", "us-east-1")

	l := &leaf.Leaf{
		ProviderAliasClouds: []string{"aws"},
		ProviderAliases: map[string][]leaf.ProviderAlias{
			"aws": {{Account: "waldman", Region: "us-east-1"}},
		},
	}
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), "matches the leaf's default provider") {
		t.Errorf("expected matches-default error, got: %v", err)
	}
}

func TestGenerate_providerAliasCloudNotDeclared(t *testing.T) {
	l := &leaf.Leaf{
		ProviderAliasClouds: []string{"azure"},
		ProviderAliases: map[string][]leaf.ProviderAlias{
			"azure": {{Account: "shared", Region: "us-west-2"}},
		},
	}
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), "cloud not declared") {
		t.Errorf("expected cloud-not-declared error, got: %v", err)
	}
}

func TestGenerate_providerAliasEmptyMapNoop(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys:      []string{"ec2"},
		Modules:         map[string]*leaf.Module{"ec2": {Source: "aws/5/ec2"}},
		ProviderAliases: map[string][]leaf.ProviderAlias{},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "alias =") {
		t.Errorf("empty provider_aliases must not emit alias blocks\ngot:\n%s", out)
	}
}

func TestGenerate_moduleProvidersHappyPath(t *testing.T) {
	mkAcctRegionDir(t, "aws", "waldman", "us-west-2")

	l := &leaf.Leaf{
		ModuleKeys: []string{"peering"},
		Modules: map[string]*leaf.Module{
			"peering": {
				Source: "aws/5/vpc-peering",
				Providers: map[string]string{
					"aws.peer": "waldman_us_west_2",
				},
			},
		},
		ProviderAliasClouds: []string{"aws"},
		ProviderAliases: map[string][]leaf.ProviderAlias{
			"aws": {{Account: "waldman", Region: "us-west-2"}},
		},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"providers = {\n    aws.peer = aws.waldman_us_west_2\n  }",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\ngot:\n%s", want, out)
		}
	}
}

func TestGenerate_moduleProvidersDefaultOverride(t *testing.T) {
	mkAcctRegionDir(t, "aws", "waldman", "us-west-2")

	l := &leaf.Leaf{
		ModuleKeys: []string{"registration"},
		Modules: map[string]*leaf.Module{
			"registration": {
				Source: "aws/5/argocd-registration",
				Providers: map[string]string{
					"aws": "waldman_us_west_2",
				},
			},
		},
		ProviderAliasClouds: []string{"aws"},
		ProviderAliases: map[string][]leaf.ProviderAlias{
			"aws": {{Account: "waldman", Region: "us-west-2"}},
		},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "aws = aws.waldman_us_west_2") {
		t.Errorf("default provider override missing\ngot:\n%s", out)
	}
}

func TestGenerate_moduleProvidersMultipleSorted(t *testing.T) {
	mkAcctRegionDir(t, "aws", "waldman", "us-west-2")
	mkAcctRegionDir(t, "aws", "shared", "us-east-1")

	l := &leaf.Leaf{
		ModuleKeys: []string{"tgw"},
		Modules: map[string]*leaf.Module{
			"tgw": {
				Source: "aws/5/tgw-peering",
				Providers: map[string]string{
					"aws.right": "shared_us_east_1",
					"aws.left":  "waldman_us_west_2",
				},
			},
		},
		ProviderAliasClouds: []string{"aws"},
		ProviderAliases: map[string][]leaf.ProviderAlias{
			"aws": {
				{Account: "waldman", Region: "us-west-2"},
				{Account: "shared", Region: "us-east-1"},
			},
		},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	// Deterministic: LHS keys sorted alphabetically → aws.left before aws.right.
	want := "providers = {\n    aws.left = aws.waldman_us_west_2\n    aws.right = aws.shared_us_east_1\n  }"
	if !strings.Contains(out, want) {
		t.Errorf("expected sorted providers block\nwant:\n%s\ngot:\n%s", want, out)
	}
}

func TestGenerate_moduleProvidersUnknownAlias(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys: []string{"peering"},
		Modules: map[string]*leaf.Module{
			"peering": {
				Source: "aws/5/vpc-peering",
				Providers: map[string]string{
					"aws.peer": "nonexistent_alias",
				},
			},
		},
	}
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), "undeclared alias") {
		t.Errorf("expected undeclared-alias error, got: %v", err)
	}
}

func TestGenerate_moduleProvidersUnknownCloud(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys: []string{"peering"},
		Modules: map[string]*leaf.Module{
			"peering": {
				Source: "aws/5/vpc-peering",
				Providers: map[string]string{
					"azure.peer": "some_alias",
				},
			},
		},
	}
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), "no primary provider block") {
		t.Errorf("expected no-primary-provider error, got: %v", err)
	}
}

func TestGenerate_moduleProvidersEmptyNoop(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys: []string{"ec2"},
		Modules: map[string]*leaf.Module{
			"ec2": {
				Source:    "aws/5/ec2",
				Providers: map[string]string{},
			},
		},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "providers = {") {
		t.Errorf("empty providers must not emit providers block\ngot:\n%s", out)
	}
}

func TestGenerate_remoteRefFlatFormRejected(t *testing.T) {
	l := &leaf.Leaf{
		ModuleKeys: []string{"ec2"},
		Modules: map[string]*leaf.Module{
			"ec2": {Source: "aws/5/ec2", Vars: map[string]interface{}{"ec2_vpc_id": "${remotes.vpc.vpc_id}"}},
		},
		RemoteStateKeys: []string{"vpc"},
		RemoteState:     map[string]string{"vpc": "infra/aws/waldman/us-east-1/base/vpc/test.yaml"},
	}
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), "${remotes.vpc.<instance>.vpc_id}") {
		t.Errorf("expected flat-form error naming ${remotes.vpc.<instance>.vpc_id}, got: %v", err)
	}
}

func TestGenerate_refShapeMalformed(t *testing.T) {
	for _, ref := range []string{
		"${modules.bucket}",
		"${modules.bucket.bucket_arn.extra}",
		"${remotes.vpc}",
		"${remotes.vpc.main.vpc_id.extra}",
		"${vars.vpn_cidr.extra}",
		"arn:${remotes.vpc}/*", // embedded references are checked too
	} {
		l := &leaf.Leaf{
			ModuleKeys: []string{"bucket", "app"},
			Modules: map[string]*leaf.Module{
				"bucket": {Source: "aws/5/s3-bucket"},
				"app":    {Source: "aws/5/ec2", Vars: map[string]interface{}{"ec2_ref": ref}},
			},
			RemoteStateKeys: []string{"vpc"},
			RemoteState:     map[string]string{"vpc": "infra/aws/waldman/us-east-1/base/vpc/test.yaml"},
			Inherited:       &leaf.Inherited{Vars: map[string]interface{}{"vpn_cidr": "10.30.0.0/16"}},
		}
		_, err := Generate(testCfg, testSeg, l)
		if err == nil || !strings.Contains(err.Error(), "is malformed") {
			t.Errorf("%s: expected malformed-reference error, got: %v", ref, err)
		}
	}
}

// -----------------------------------------------------------------------------
// provider_versions
// -----------------------------------------------------------------------------

func TestGenerate_providerVersionUnpinned(t *testing.T) {
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "      version = \"~> 5.0\"\n") {
		t.Errorf("unpinned provider should keep the path-derived constraint with no comment:\n%s", out)
	}
}

func TestGenerate_providerVersionLeafPinNarrows(t *testing.T) {
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
	l.ProviderVersions = map[string]string{"aws": "5.82.2"}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `version = "~> 5.0, 5.82.2"  # from: leaf: provider_versions`) {
		t.Errorf("expected narrowed constraint with leaf provenance:\n%s", out)
	}
}

func TestGenerate_providerVersionInheritedPin(t *testing.T) {
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
	l.Inherited = &leaf.Inherited{
		ProviderVersions:        map[string]string{"aws": "5.80.0"},
		ProviderVersionsOrigins: map[string]string{"aws": filepath.Join(testCfg.Root, "infra", "aws", "vars.yaml")},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `version = "~> 5.0, 5.80.0"  # from: infra/aws/vars.yaml: provider_versions`) {
		t.Errorf("expected inherited pin with relative provenance:\n%s", out)
	}
}

func TestGenerate_providerVersionLeafOverridesInherited(t *testing.T) {
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
	l.ProviderVersions = map[string]string{"aws": "5.82.2"}
	l.Inherited = &leaf.Inherited{
		ProviderVersions:        map[string]string{"aws": "5.80.0"},
		ProviderVersionsOrigins: map[string]string{"aws": filepath.Join(testCfg.Root, "infra", "aws", "vars.yaml")},
	}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `version = "~> 5.0, 5.82.2"  # from: leaf: provider_versions`) {
		t.Errorf("leaf pin should win over inherited:\n%s", out)
	}
}

func TestGenerate_providerVersionNoModules(t *testing.T) {
	l := makeLeaf(nil, map[string]*leaf.Module{})
	l.ProviderVersions = map[string]string{"aws": "5.82.2"}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `version = "5.82.2"  # from: leaf: provider_versions`) {
		t.Errorf("leaf without modules should emit the pin alone:\n%s", out)
	}
	if strings.Count(out, "      version =") != 1 {
		t.Errorf("unpinned providers on a leaf without modules must carry no version:\n%s", out)
	}
}

func TestGenerate_providerVersionDeclaredButUnused(t *testing.T) {
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
	l.ProviderVersions = map[string]string{"datadog": "3.40.0"}
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatalf("a pin for a declared but unused provider must not fail: %v", err)
	}
	if strings.Contains(out, "datadog") {
		t.Errorf("unused provider must not be emitted:\n%s", out)
	}
}

func TestGenerate_providerVersionUndeclaredRejected(t *testing.T) {
	t.Run("leaf", func(t *testing.T) {
		l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
		l.ProviderVersions = map[string]string{"awss": "5.82.2"}
		_, err := Generate(testCfg, testSeg, l)
		if err == nil || !strings.Contains(err.Error(), `provider_versions["awss"]`) || !strings.Contains(err.Error(), "infra/aws/providers.yaml") {
			t.Fatalf("expected undeclared-provider error, got %v", err)
		}
	})
	t.Run("inherited", func(t *testing.T) {
		l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "aws/5/vpc"}})
		l.Inherited = &leaf.Inherited{
			ProviderVersions:        map[string]string{"awss": "5.82.2"},
			ProviderVersionsOrigins: map[string]string{"awss": filepath.Join(testCfg.Root, "infra", "aws", "vars.yaml")},
		}
		_, err := Generate(testCfg, testSeg, l)
		if err == nil || !strings.Contains(err.Error(), "infra/aws/vars.yaml") || strings.Contains(err.Error(), testCfg.Root) {
			t.Fatalf("expected error naming the vars.yaml relative to the root, got %v", err)
		}
	})
}

func TestGenerate_providersYAMLUnknownKeyRejected(t *testing.T) {
	dir := filepath.Join(testCfg.Root, "infra", "strict")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "strict:\n  source: hashicorp/aws\n  version: \"5.82.2\"\n"
	if err := os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	seg := *testSeg
	seg.Cloud = "strict"
	l := makeLeaf([]string{"vpc"}, map[string]*leaf.Module{"vpc": {Source: "strict/5/vpc"}})
	_, err := Generate(testCfg, &seg, l)
	if err == nil || !strings.Contains(err.Error(), `unknown key "version"`) {
		t.Fatalf("expected unknown-key error for providers.yaml, got %v", err)
	}
}

func indexLeaf(vars map[string]interface{}) *leaf.Leaf {
	return &leaf.Leaf{
		ModuleKeys: []string{"vpc", "app"},
		Modules: map[string]*leaf.Module{
			"vpc": {Source: "aws/5/vpc"},
			"app": {Source: "aws/5/ec2", Vars: vars},
		},
		RemoteStateKeys: []string{"net"},
		RemoteState:     map[string]string{"net": "infra/aws/example/us-east-1/base/vpc/main.yaml"},
		Inherited:       &leaf.Inherited{Vars: map[string]interface{}{"subnets": []interface{}{"a", "b"}}},
	}
}

func TestGenerate_refIndex(t *testing.T) {
	out, err := Generate(testCfg, testSeg, indexLeaf(map[string]interface{}{
		"ec2_module_subnet": "${modules.vpc.private_subnet_ids[1]}",
		"ec2_remote_subnet": "${remotes.net.vpc.private_subnet_ids[1]}",
		"ec2_inline":        "subnet ${modules.vpc.ids[0]}",
		"ec2_list":          []interface{}{"${remotes.net.vpc.ids[12]}"},
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ec2_module_subnet = module.vpc.private_subnet_ids[1]",
		"ec2_remote_subnet = data.terraform_remote_state.net.outputs.vpc.private_subnet_ids[1]",
		`ec2_inline = "subnet ${module.vpc.ids[0]}"`,
		"data.terraform_remote_state.net.outputs.vpc.ids[12],",
		`data "terraform_remote_state" "net"`, // an indexed reference still counts as using the alias
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestGenerate_refIndexTargetStillValidated(t *testing.T) {
	for ref, want := range map[string]string{
		"${modules.nope.ids[0]}":     `undeclared module "nope"`,
		"${remotes.nope.vpc.ids[0]}": `undeclared remotes alias "nope"`,
		"${modules.vpc[0]}":          "is malformed",
	} {
		_, err := Generate(testCfg, testSeg, indexLeaf(map[string]interface{}{"ec2_ref": ref}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: expected error containing %q, got: %v", ref, want, err)
		}
	}
}

func TestGenerate_varsRefIndexRejected(t *testing.T) {
	_, err := Generate(testCfg, testSeg, indexLeaf(map[string]interface{}{"ec2_ref": "${vars.subnets[0]}"}))
	if err == nil || !strings.Contains(err.Error(), "${vars.subnets[0]}: vars references cannot be indexed") {
		t.Errorf("expected vars-index error, got: %v", err)
	}
}

func TestGenerate_notAReferenceRejected(t *testing.T) {
	for _, ref := range []string{
		"${modules.vpc.ids[x]}",
		"${modules.vpc.ids[-1]}",
		"${modules.vpc.ids[1}",
		"${modules.vpc.ids[1]",
		"${modules.vpc.ids[0][1]}",
		`${modules.vpc.by_az["a"]}`,
		"${remotes.net.vpc[0].ids}",
		"${modules.my-vpc.id}",
		"prefix ${modules.vpc.ids[x]} suffix",
	} {
		_, err := Generate(testCfg, testSeg, indexLeaf(map[string]interface{}{"ec2_ref": ref}))
		if err == nil || !strings.Contains(err.Error(), "is not a valid reference") {
			t.Errorf("%s: expected not-a-reference error, got: %v", ref, err)
		}
	}
}

func TestGenerate_notAReferenceInInheritedVarsRejected(t *testing.T) {
	l := indexLeaf(nil)
	l.Inherited.Vars["bad"] = "${modules.vpc.ids[x]}"
	_, err := Generate(testCfg, testSeg, l)
	if err == nil || !strings.Contains(err.Error(), "${modules.vpc.ids[x]}") || !strings.Contains(err.Error(), "vars.yaml") {
		t.Errorf("expected vars.yaml rejection naming the text, got: %v", err)
	}
}

// References inside lists are validated like any other value: both the
// not-a-reference check and the declared-target check must see list items.
func TestGenerate_refInListValidated(t *testing.T) {
	for ref, want := range map[string]string{
		"${modules.vpc.ids[x]}":  "${modules.vpc.ids[x]} is not a valid reference",
		"${modules.nope.ids[0]}": `undeclared module "nope"`,
	} {
		_, err := Generate(testCfg, testSeg, indexLeaf(map[string]interface{}{
			"ec2_ids": []interface{}{"${modules.vpc.ids[0]}", ref},
		}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s in a list: expected error containing %q, got: %v", ref, want, err)
		}
	}
}

func TestGenerate_mapKeysQuotedWhenNotIdentifiers(t *testing.T) {
	l := makeLeaf([]string{"web"}, map[string]*leaf.Module{
		"web": {Source: "aws/5/ec2", Vars: map[string]interface{}{
			"ec2_tags": map[string]interface{}{
				"Name":                          "web",
				"cost-center":                   "42",
				"_internal":                     "x",
				"null":                          "kept bare",
				"for":                           "keyword",
				"kubernetes.io/role":            "node",
				"aws:cloudformation:stack-name": "net",
				"1a":                            "zone",
				"has space":                     "s",
				"nested": map[string]interface{}{
					"app.kubernetes.io/name": "web",
				},
			},
		}},
	})
	out, err := Generate(testCfg, testSeg, l)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`      Name = "web"`,
		`      cost-center = "42"`,
		`      _internal = "x"`,
		`      null = "kept bare"`,
		`      "for" = "keyword"`,
		`      "kubernetes.io/role" = "node"`,
		`      "aws:cloudformation:stack-name" = "net"`,
		`      "1a" = "zone"`,
		`      "has space" = "s"`,
		`      "app.kubernetes.io/name" = "web"`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing line %q in:\n%s", want, out)
		}
	}
}
