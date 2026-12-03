package leaf

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/waldman/twig/internal/pathparse"
)

// reservedVars — none may appear as var names.
var reservedVars = map[string]bool{
	"cloud":       true,
	"profile":     true,
	"region":      true,
	"environment": true,
	"class":       true,
	"component":   true,
	"module":      true,
}

// reservedKeys — none may be used as module instance keys or remotes aliases
// (they are ref namespaces in the ${ns.key.field} syntax).
var reservedKeys = map[string]bool{
	"modules": true,
	"remotes": true,
	"vars":    true,
}

// hclIdentRe matches the identifier charset of twig's ${...} reference
// syntax (refRe in internal/generate). Module instance keys and remotes
// aliases must satisfy it: a key outside it could never be referenced,
// because refRe would not match the reference and the raw "${...}" text
// would be emitted as a literal string. HCL itself accepts hyphens in
// identifiers; twig's references do not.
var hclIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

type Module struct {
	Source string                 `yaml:"source"`
	Vars   map[string]interface{} `yaml:"vars"`

	// Providers maps a module-side provider key (e.g. "aws", "aws.peer") to
	// a leaf-declared alias name (e.g. "waldman_us_west_2"). Emitted as a
	// providers = { ... } block on the module. Empty map means no override.
	Providers map[string]string `yaml:"providers"`
}

// ProviderAlias declares an additional provider block aliased to a specific
// (account, region) target under the same cloud. Both fields are required.
// Alias name is auto-derived as "<account>_<region>" (dashes → underscores).
type ProviderAlias struct {
	Account string `yaml:"account"`
	Region  string `yaml:"region"`
}

// Inherited holds the merged result of every vars.yaml file in the leaf's
// hierarchy, plus per-key origin tracking for provenance.
type Inherited struct {
	Vars        map[string]interface{}
	VarsOrigins map[string]string // var name → source vars.yaml path

	RemoteState        map[string]string // alias → leaf path
	RemoteStateOrigins map[string]string // alias → source vars.yaml path

	ModuleDefaults        map[string]map[string]interface{} // source → var → value
	ModuleDefaultsOrigins map[string]map[string]string      // source → var → source vars.yaml path

	EnvFiles []string // accumulated from all vars.yaml levels, shallowest first

	ProviderVersions        map[string]string // provider → version constraint
	ProviderVersionsOrigins map[string]string // provider → source vars.yaml path
}

// Leaf is the parsed leaf file. Declaration order is preserved for both
// remotes aliases and module instance keys.
type Leaf struct {
	Inherited *Inherited // populated by the caller after Load, via LoadInherited

	RemoteStateKeys []string
	RemoteState     map[string]string // alias → leaf path relative to project root

	ModuleKeys []string
	Modules    map[string]*Module

	// ProviderAliases maps cloud → ordered list of alias entries. Declaration
	// order is preserved for deterministic generator output.
	ProviderAliasClouds []string
	ProviderAliases     map[string][]ProviderAlias

	EnvFiles []string // raw paths declared in this leaf file's env_files: key

	ProviderVersions map[string]string // provider → version constraint, leaf overrides
}

type rawLeaf struct {
	RemoteState      yaml.Node `yaml:"remotes"`
	Modules          yaml.Node `yaml:"modules"`
	ProviderAliases  yaml.Node `yaml:"provider_aliases"`
	ProviderVersions yaml.Node `yaml:"provider_versions"`
	EnvFiles         []string  `yaml:"env_files"`
}

// Accepted keys at each fixed level of a leaf file. Keys inside vars values
// are free-form and never checked.
var (
	leafTopLevelKeys       = []string{"modules", "remotes", "provider_aliases", "provider_versions", "env_files"}
	moduleEntryKeys        = []string{"source", "providers", "vars"}
	providerAliasEntryKeys = []string{"account", "region"}
)

// checkKeys rejects any key of a YAML mapping node that is not in allowed.
// Non-mapping nodes (absent or null sections) pass; their shape is checked
// where they are decoded.
func checkKeys(node *yaml.Node, allowed []string) error {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i].Value
		ok := false
		for _, a := range allowed {
			if key == a {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("unknown key %q (accepted: %s)", key, strings.Join(allowed, ", "))
		}
	}
	return nil
}

// parseProviderVersions decodes a provider_versions mapping. Each value must
// be a non-empty YAML string: an unquoted number such as 5.0 would reach
// Terraform as 5, so it is rejected with a hint to quote it.
func parseProviderVersions(node *yaml.Node) (map[string]string, error) {
	out := make(map[string]string)
	if node.Kind == 0 || node.Tag == "!!null" {
		return out, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("provider_versions must be a map of provider to version")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		name, val := node.Content[i].Value, node.Content[i+1]
		if val.Kind != yaml.ScalarNode || val.Tag != "!!str" || val.Value == "" {
			return nil, fmt.Errorf("provider_versions[%q]: value must be a non-empty quoted string, e.g. \"5.82.2\"", name)
		}
		out[name] = val.Value
	}
	return out, nil
}

func Load(leafFile string) (*Leaf, error) {
	data, err := os.ReadFile(leafFile)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", leafFile, err)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", leafFile, err)
	}
	if len(doc.Content) > 0 {
		if err := checkKeys(doc.Content[0], leafTopLevelKeys); err != nil {
			return nil, fmt.Errorf("%s: %s", leafFile, strings.Replace(err.Error(), "unknown key", "unknown top-level key", 1))
		}
	}

	var raw rawLeaf
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", leafFile, err)
	}

	providerVersions, err := parseProviderVersions(&raw.ProviderVersions)
	if err != nil {
		return nil, err
	}

	l := &Leaf{
		RemoteState:      make(map[string]string),
		Modules:          make(map[string]*Module),
		ProviderAliases:  make(map[string][]ProviderAlias),
		ProviderVersions: providerVersions,
		EnvFiles:         raw.EnvFiles,
	}

	// parse remotes first — needed for alias conflict check below
	nodes := raw.RemoteState.Content
	for i := 0; i+1 < len(nodes); i += 2 {
		alias := nodes[i].Value
		if reservedKeys[alias] {
			return nil, fmt.Errorf("remotes alias %q is a reserved ref namespace and cannot be used as an alias", alias)
		}
		if !hclIdentRe.MatchString(alias) {
			return nil, fmt.Errorf("remotes alias %q is not a valid HCL identifier (must match [a-zA-Z_][a-zA-Z0-9_]*); rename using underscores", alias)
		}
		path := nodes[i+1].Value
		l.RemoteStateKeys = append(l.RemoteStateKeys, alias)
		l.RemoteState[alias] = path
	}

	// parse modules
	nodes = raw.Modules.Content
	for i := 0; i+1 < len(nodes); i += 2 {
		key := nodes[i].Value
		if reservedKeys[key] {
			return nil, fmt.Errorf("module key %q is a reserved ref namespace and cannot be used as an instance key", key)
		}
		if !hclIdentRe.MatchString(key) {
			return nil, fmt.Errorf("module key %q is not a valid HCL identifier (must match [a-zA-Z_][a-zA-Z0-9_]*); rename using underscores", key)
		}
		if _, conflict := l.RemoteState[key]; conflict {
			return nil, fmt.Errorf("module key %q conflicts with remotes alias of the same name", key)
		}
		if err := checkKeys(nodes[i+1], moduleEntryKeys); err != nil {
			return nil, fmt.Errorf("module %q: %w", key, err)
		}
		var mod Module
		if err := nodes[i+1].Decode(&mod); err != nil {
			return nil, fmt.Errorf("module %q: %w", key, err)
		}
		if mod.Source == "" {
			return nil, fmt.Errorf("module %q: source is required", key)
		}
		for varName := range mod.Vars {
			if reservedVars[varName] {
				return nil, fmt.Errorf("module %q: %q is a reserved path variable and cannot appear in vars", key, varName)
			}
		}
		l.ModuleKeys = append(l.ModuleKeys, key)
		l.Modules[key] = &mod
	}

	// parse provider_aliases: map<cloud, []ProviderAlias>
	nodes = raw.ProviderAliases.Content
	for i := 0; i+1 < len(nodes); i += 2 {
		cloud := nodes[i].Value
		for _, entry := range nodes[i+1].Content {
			if err := checkKeys(entry, providerAliasEntryKeys); err != nil {
				return nil, fmt.Errorf("provider_aliases[%q]: %w", cloud, err)
			}
		}
		var aliases []ProviderAlias
		if err := nodes[i+1].Decode(&aliases); err != nil {
			return nil, fmt.Errorf("provider_aliases[%q]: %w", cloud, err)
		}
		seen := make(map[string]bool, len(aliases))
		for _, a := range aliases {
			if a.Account == "" || a.Region == "" {
				return nil, fmt.Errorf("provider_aliases[%q]: each entry must set both `account` and `region`", cloud)
			}
			tuple := a.Account + "/" + a.Region
			if seen[tuple] {
				return nil, fmt.Errorf("provider_aliases[%q]: duplicate entry {account: %s, region: %s}", cloud, a.Account, a.Region)
			}
			seen[tuple] = true
		}
		if len(aliases) == 0 {
			continue
		}
		l.ProviderAliasClouds = append(l.ProviderAliasClouds, cloud)
		l.ProviderAliases[cloud] = aliases
	}

	return l, nil
}

// varsYamlAllowedTopLevel — accepted top-level keys in a vars.yaml file.
var varsYamlAllowedTopLevel = map[string]bool{
	"vars":              true,
	"remotes":           true,
	"module_defaults":   true,
	"env_files":         true,
	"provider_versions": true,
}

type varsYamlFile struct {
	Vars           map[string]interface{}            `yaml:"vars"`
	RemoteState    map[string]string                 `yaml:"remotes"`
	ModuleDefaults map[string]map[string]interface{} `yaml:"module_defaults"`
	EnvFiles       []string                          `yaml:"env_files"`
	Extra          map[string]yaml.Node              `yaml:",inline"`

	ProviderVersions yaml.Node `yaml:"provider_versions"`
}

// LoadInherited walks from infra/ down through each path segment, merging
// every vars.yaml file's `vars:`, `remotes:`, and `module_defaults:`
// sections. Lower levels (closer to the leaf) override higher ones per key.
// Missing files are silently skipped. The returned Inherited also carries
// per-key origin tracking (which vars.yaml supplied each value) for the
// generator's provenance comments.
func LoadInherited(root string, seg *pathparse.Segments) (*Inherited, error) {
	dirs := []string{
		filepath.Join(root, "infra"),
		filepath.Join(root, "infra", seg.Cloud),
		filepath.Join(root, "infra", seg.Cloud, seg.Profile),
		filepath.Join(root, "infra", seg.Cloud, seg.Profile, seg.Region),
		filepath.Join(root, "infra", seg.Cloud, seg.Profile, seg.Region, seg.Environment),
		filepath.Join(root, "infra", seg.Cloud, seg.Profile, seg.Region, seg.Environment, seg.Class),
	}

	inh := &Inherited{
		Vars:                  make(map[string]interface{}),
		VarsOrigins:           make(map[string]string),
		RemoteState:           make(map[string]string),
		RemoteStateOrigins:    make(map[string]string),
		ModuleDefaults:        make(map[string]map[string]interface{}),
		ModuleDefaultsOrigins: make(map[string]map[string]string),

		ProviderVersions:        make(map[string]string),
		ProviderVersionsOrigins: make(map[string]string),
	}

	for i, dir := range dirs {
		path := filepath.Join(dir, "vars.yaml")
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		var file varsYamlFile
		if err := yaml.Unmarshal(data, &file); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		for k := range file.Extra {
			if !varsYamlAllowedTopLevel[k] {
				return nil, fmt.Errorf("%s: unknown top-level key %q (accepted: vars, remotes, module_defaults, env_files, provider_versions)", path, k)
			}
		}

		// provider_versions — per provider, closer wins. Not accepted in
		// infra/vars.yaml: it applies to every cloud, so its keys could not
		// be checked against a single providers.yaml.
		if i == 0 && file.ProviderVersions.Kind != 0 {
			return nil, fmt.Errorf("%s: provider_versions is not accepted here; set it in infra/<cloud>/vars.yaml or below", path)
		}
		versions, err := parseProviderVersions(&file.ProviderVersions)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for name, v := range versions {
			inh.ProviderVersions[name] = v
			inh.ProviderVersionsOrigins[name] = path
		}

		// vars
		for k, v := range file.Vars {
			if reservedVars[k] {
				return nil, fmt.Errorf("%s: %q is a reserved path variable and cannot be used inside vars:", path, k)
			}
			inh.Vars[k] = v
			inh.VarsOrigins[k] = path
		}

		// remotes
		for alias, leafPath := range file.RemoteState {
			if reservedKeys[alias] {
				return nil, fmt.Errorf("%s: remotes alias %q is a reserved ref namespace", path, alias)
			}
			if !hclIdentRe.MatchString(alias) {
				return nil, fmt.Errorf("%s: remotes alias %q is not a valid HCL identifier (must match [a-zA-Z_][a-zA-Z0-9_]*); rename using underscores", path, alias)
			}
			inh.RemoteState[alias] = leafPath
			inh.RemoteStateOrigins[alias] = path
		}

		// env_files — concatenate; deeper levels append (later entries override duplicates)
		inh.EnvFiles = append(inh.EnvFiles, file.EnvFiles...)

		// module_defaults
		for source, vars := range file.ModuleDefaults {
			if inh.ModuleDefaults[source] == nil {
				inh.ModuleDefaults[source] = make(map[string]interface{})
				inh.ModuleDefaultsOrigins[source] = make(map[string]string)
			}
			for k, v := range vars {
				if reservedVars[k] {
					return nil, fmt.Errorf("%s: %q is a reserved path variable and cannot appear in module_defaults[%q]", path, k, source)
				}
				inh.ModuleDefaults[source][k] = v
				inh.ModuleDefaultsOrigins[source][k] = path
			}
		}
	}
	return inh, nil
}
