package generate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/waldman/twig/internal/config"
	"github.com/waldman/twig/internal/leaf"
	"github.com/waldman/twig/internal/pathparse"
)

// refRe matches ${<ns>.<key>[.<segment>...][[<n>]]}. The third group holds
// every segment after the key, joined with dots; the fourth holds the
// optional index digits. validateRefs enforces the single shape each
// namespace accepts:
//
//	${modules.ec2.vpc_id}          → ns=modules, key=ec2,      field=vpc_id
//	${remotes.vpc.network.vpc_id}  → ns=remotes, key=vpc,      field=network.vpc_id
//	${modules.vpc.subnet_ids[1]}   → ns=modules, key=vpc,      field=subnet_ids, index=1
//	${vars.vpn_cidr}               → ns=vars,    key=vpn_cidr, field=""
var refRe = regexp.MustCompile(`\$\{(modules|remotes|vars)\.([a-zA-Z_][a-zA-Z0-9_]*)(?:\.([a-zA-Z_][a-zA-Z0-9_]*(?:\.[a-zA-Z_][a-zA-Z0-9_]*)*))?(?:\[([0-9]+)\])?\}`)

// refFullRe matches a string that is exactly one reference.
var refFullRe = regexp.MustCompile(`^` + refRe.String() + `$`)

// refLikeRe matches text that starts like a reference, up to the next "}" or
// the end of the string. Any match that is not a valid reference is an error,
// so malformed references never reach main.tf as literal text.
var refLikeRe = regexp.MustCompile(`\$\{(?:modules|remotes|vars)\.[^}]*\}?`)

const refForms = "accepted: ${modules.<instance>.<output>}, ${remotes.<alias>.<instance>.<output>}, ${vars.<name>}; a modules or remotes reference may end in one non-negative integer index, e.g. [0]"

// indexSuffix renders a reference's captured index digits as HCL ("" if none).
func indexSuffix(index string) string {
	if index == "" {
		return ""
	}
	return "[" + index + "]"
}

// outputBlockRe captures the body of each top-level output block, up to its
// closing brace in column 0 (terraform fmt layout), so braces nested in the
// value expression do not end the match early.
var outputBlockRe = regexp.MustCompile(`(?ms)^output\s+"[^"]+"\s*\{(.*?)^\}`)

// sensitiveRe detects sensitive = true within an output block body.
var sensitiveRe = regexp.MustCompile(`\bsensitive\s*=\s*true\b`)

type providerEntry struct {
	Source string                 `yaml:"source"`
	Config map[string]interface{} `yaml:"config"`
}

type providerReq struct {
	hclName       string
	source        string
	version       string
	versionOrigin string // provenance of a provider_versions pin; empty when unpinned
	alias         string // empty for the default provider block
	config        map[string]interface{}
}

// hclIdentRe matches valid HCL identifiers used for provider alias names.
var hclIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// aliasName derives the alias name from (account, region). Dashes become
// underscores so the result is a valid HCL identifier.
func aliasName(account, region string) string {
	r := strings.NewReplacer("-", "_")
	return r.Replace(account) + "_" + r.Replace(region)
}

// deepCopyMap returns a deep copy of a config map so callers can mutate keys
// without affecting the shared providers.yaml template.
func deepCopyMap(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		if nested, ok := v.(map[string]interface{}); ok {
			out[k] = deepCopyMap(nested)
		} else {
			out[k] = v
		}
	}
	return out
}

// providerHCLName derives the HCL provider name from a registry source URL.
// "hashicorp/aws" → "aws", "hashicorp/google" → "google", "digitalocean/digitalocean" → "digitalocean"
func providerHCLName(source string) string {
	parts := strings.Split(source, "/")
	return strings.ToLower(parts[len(parts)-1])
}

// loadProvidersFile reads infra/<cloud>/providers.yaml relative to the project root.
func loadProvidersFile(root, cloud string) (map[string]providerEntry, error) {
	path := filepath.Join(root, "infra", cloud, "providers.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("providers.yaml not found for cloud %q (expected at infra/%s/providers.yaml): %w", cloud, cloud, err)
	}
	var raw map[string]interface{}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if _, ok := raw["env_files"]; ok {
		return nil, fmt.Errorf("%s: env_files: is not supported here — declare it in infra/%s/vars.yaml instead", path, cloud)
	}
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry, ok := raw[name].(map[string]interface{})
		if !ok {
			continue // shape errors are reported by the typed decode below
		}
		for k := range entry {
			if k != "source" && k != "config" {
				return nil, fmt.Errorf("%s: %s: unknown key %q (accepted: source, config)", path, name, k)
			}
		}
	}
	var entries map[string]providerEntry
	if err := yaml.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return entries, nil
}

// versionConstraint builds a required_providers version string from the
// module source major and an optional provider_versions pin. The pin narrows
// the path-derived constraint rather than replacing it.
func versionConstraint(major, pin string) string {
	switch {
	case major == "":
		return pin
	case pin == "":
		return fmt.Sprintf("~> %s.0", major)
	default:
		return fmt.Sprintf("~> %s.0, %s", major, pin)
	}
}

// effectiveProviderVersions merges inherited provider_versions with the
// leaf's own (leaf wins per provider), checks every key against the
// providers declared in providers.yaml, and returns the pins with their
// provenance strings.
func effectiveProviderVersions(root, cloud string, l *leaf.Leaf, inh *leaf.Inherited, entries map[string]providerEntry) (map[string]string, map[string]string, error) {
	pins := make(map[string]string)
	origins := make(map[string]string)
	for _, name := range sortedKeys(inh.ProviderVersions) {
		origin := relOrigin(root, inh.ProviderVersionsOrigins[name])
		if _, ok := entries[name]; !ok {
			return nil, nil, fmt.Errorf("%s: provider_versions[%q]: provider not declared in infra/%s/providers.yaml", origin, name, cloud)
		}
		pins[name] = inh.ProviderVersions[name]
		origins[name] = origin + ": provider_versions"
	}
	for _, name := range sortedKeys(l.ProviderVersions) {
		if _, ok := entries[name]; !ok {
			return nil, nil, fmt.Errorf("provider_versions[%q]: provider not declared in infra/%s/providers.yaml", name, cloud)
		}
		pins[name] = l.ProviderVersions[name]
		origins[name] = "leaf: provider_versions"
	}
	return pins, origins, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// collectProviders scans module sources to derive cloud→major version, loads
// infra/<cloud>/providers.yaml, and builds one providerReq per distinct cloud.
func collectProviders(cfg *config.Config, seg *pathparse.Segments, l *leaf.Leaf, inh *leaf.Inherited) ([]providerReq, error) {
	majors := make(map[string]string)
	for _, key := range l.ModuleKeys {
		src := l.Modules[key].Source
		parts := strings.SplitN(src, "/", 3)
		if len(parts) < 2 {
			return nil, fmt.Errorf("module %q: source %q does not match <cloud>/<major>/... format", key, src)
		}
		cloud, major := parts[0], parts[1]
		if prev, ok := majors[cloud]; ok && prev != major {
			return nil, fmt.Errorf("module %q: conflicting provider major versions for %q: %s and %s", key, cloud, prev, major)
		}
		majors[cloud] = major
	}

	entries, err := loadProvidersFile(cfg.Root, seg.Cloud)
	if err != nil {
		return nil, err
	}

	pins, pinOrigins, err := effectiveProviderVersions(cfg.Root, seg.Cloud, l, inh, entries)
	if err != nil {
		return nil, err
	}

	// Build primary reqs. When no modules are declared, emit all providers
	// from providers.yaml (so Terraform can plan destruction of state
	// resources) with only their provider_versions pin, if any. Otherwise
	// emit one primary block per cloud used by a module, with version
	// constraints derived from the module source majors, narrowed by pins.
	var (
		clouds []string
		reqs   []providerReq
	)
	if len(majors) == 0 {
		for cloud := range entries {
			clouds = append(clouds, cloud)
		}
		sort.Strings(clouds)
		for _, cloud := range clouds {
			entry := entries[cloud]
			reqs = append(reqs, providerReq{
				hclName:       providerHCLName(entry.Source),
				source:        entry.Source,
				version:       pins[cloud],
				versionOrigin: pinOrigins[cloud],
				config:        entry.Config,
			})
		}
	} else {
		for cloud := range majors {
			clouds = append(clouds, cloud)
		}
		sort.Strings(clouds)
		for _, cloud := range clouds {
			entry, ok := entries[cloud]
			if !ok {
				return nil, fmt.Errorf("module uses cloud %q but %q is not declared in infra/%s/providers.yaml", cloud, cloud, seg.Cloud)
			}
			reqs = append(reqs, providerReq{
				hclName:       providerHCLName(entry.Source),
				source:        entry.Source,
				version:       versionConstraint(majors[cloud], pins[cloud]),
				versionOrigin: pinOrigins[cloud],
				config:        entry.Config,
			})
		}
	}

	// Append aliased provider blocks declared in the leaf. Each entry becomes
	// an additional provider block with the same source but a distinct
	// (account, region) target. Preserves declaration order.
	seenAliases := make(map[string]bool) // "<cloud>.<aliasName>" → true
	for _, cloud := range l.ProviderAliasClouds {
		entry, ok := entries[cloud]
		if !ok {
			return nil, fmt.Errorf("provider_aliases[%q]: cloud not declared in infra/%s/providers.yaml", cloud, seg.Cloud)
		}
		for _, a := range l.ProviderAliases[cloud] {
			if a.Account == seg.Profile && a.Region == seg.Region {
				return nil, fmt.Errorf("provider_aliases[%q]: entry {account: %s, region: %s} matches the leaf's default provider; remove it", cloud, a.Account, a.Region)
			}
			dir := filepath.Join(cfg.Root, "infra", cloud, a.Account, a.Region)
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() {
				return nil, fmt.Errorf("provider_aliases[%q]: {account: %s, region: %s}: no such directory %s", cloud, a.Account, a.Region, dir)
			}
			name := aliasName(a.Account, a.Region)
			if !hclIdentRe.MatchString(name) {
				return nil, fmt.Errorf("provider_aliases[%q]: derived alias name %q is not a valid HCL identifier", cloud, name)
			}
			key := cloud + "." + name
			if seenAliases[key] {
				return nil, fmt.Errorf("provider_aliases[%q]: duplicate alias name %q", cloud, name)
			}
			seenAliases[key] = true

			cfgCopy := deepCopyMap(entry.Config)
			cfgCopy["profile"] = a.Account
			cfgCopy["region"] = a.Region

			// Version constraint on the alias mirrors the primary's (same
			// required_providers row): path major narrowed by any pin.
			reqs = append(reqs, providerReq{
				hclName:       providerHCLName(entry.Source),
				source:        entry.Source,
				version:       versionConstraint(majors[cloud], pins[cloud]),
				versionOrigin: pinOrigins[cloud],
				alias:         name,
				config:        cfgCopy,
			})
		}
	}

	return reqs, nil
}

func writeProviderBlocks(b *strings.Builder, providers []providerReq, seg *pathparse.Segments) error {
	for _, p := range providers {
		b.WriteString(fmt.Sprintf("provider %q {\n", p.hclName))
		if p.alias != "" {
			b.WriteString(fmt.Sprintf("  alias = %q\n", p.alias))
		}
		if err := writeProviderConfigEntries(b, p.config, seg, "  ", ""); err != nil {
			return fmt.Errorf("provider %q: %w", p.hclName, err)
		}
		b.WriteString("}\n\n")
	}
	return nil
}

// writeProviderConfigEntries writes one provider config map: nested maps as
// blocks, other values as attributes. path is the dotted key path of cfg
// within the provider's config, for error messages.
func writeProviderConfigEntries(b *strings.Builder, cfg map[string]interface{}, seg *pathparse.Segments, indent, path string) error {
	keys := make([]string, 0, len(cfg))
	for k := range cfg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := cfg[k]
		keyPath := path + k
		if m, ok := v.(map[string]interface{}); ok {
			if len(m) == 0 {
				b.WriteString(fmt.Sprintf("%s%s {}\n", indent, k))
				continue
			}
			b.WriteString(fmt.Sprintf("%s%s {\n", indent, k))
			if err := writeProviderConfigEntries(b, m, seg, indent+"  ", keyPath+"."); err != nil {
				return err
			}
			b.WriteString(fmt.Sprintf("%s}\n", indent))
			continue
		}
		hcl, err := providerValToHCL(v, seg)
		if err != nil {
			return fmt.Errorf("config %q: %w", keyPath, err)
		}
		b.WriteString(fmt.Sprintf("%s%s = %s\n", indent, k, hcl))
	}
	return nil
}

// providerValToHCL renders a non-map provider config value: a scalar, or a
// list of scalars.
func providerValToHCL(v interface{}, seg *pathparse.Segments) (string, error) {
	switch val := v.(type) {
	case string:
		return fmt.Sprintf("%q", pathparse.SubstitutePathVars(val, seg)), nil
	case bool:
		if val {
			return "true", nil
		}
		return "false", nil
	case int:
		return fmt.Sprintf("%d", val), nil
	case float64:
		return fmt.Sprintf("%g", val), nil
	case time.Time:
		return "", unquotedDateError(val)
	case []interface{}:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			switch item.(type) {
			case []interface{}, map[string]interface{}:
				return "", errors.New("list items must be strings, numbers, or booleans")
			}
			h, err := providerValToHCL(item, seg)
			if err != nil {
				return "", err
			}
			parts = append(parts, h)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case nil:
		return "", errors.New("null is not a supported value; remove the key")
	default:
		return "", fmt.Errorf("unsupported type %T", v)
	}
}

// unquotedDateError reports a YAML value that decoded as a date or timestamp
// because it was not quoted, and shows the quoted form to use instead.
func unquotedDateError(t time.Time) error {
	text := t.Format(time.RFC3339Nano)
	if t.Equal(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)) {
		text = t.Format("2006-01-02")
	}
	return fmt.Errorf("unquoted date %s; quote it: %q", text, text)
}

// backendValToHCL renders a backend string value as HCL. Boolean-like values
// ("true"/"false") are emitted as unquoted literals; everything else is quoted.
func backendValToHCL(v string) string {
	if v == "true" || v == "false" {
		return v
	}
	return fmt.Sprintf("%q", v)
}

// emptyInherited is used when a Leaf has no Inherited populated (e.g. in tests).
func emptyInherited() *leaf.Inherited {
	return &leaf.Inherited{
		Vars:                  map[string]interface{}{},
		VarsOrigins:           map[string]string{},
		RemoteState:           map[string]string{},
		RemoteStateOrigins:    map[string]string{},
		ModuleDefaults:        map[string]map[string]interface{}{},
		ModuleDefaultsOrigins: map[string]map[string]string{},
	}
}

// effectiveRemoteState merges inherited remote_state overlaid by the leaf's
// own remote_state block. Leaf wins per alias.
func effectiveRemoteState(l *leaf.Leaf, inh *leaf.Inherited) map[string]string {
	m := make(map[string]string, len(inh.RemoteState)+len(l.RemoteState))
	for k, v := range inh.RemoteState {
		m[k] = v
	}
	for k, v := range l.RemoteState {
		m[k] = v
	}
	return m
}

// effectiveModuleVars merges inherited module_defaults[mod.Source] overlaid by
// the leaf's own modules.<instance>.vars. Leaf wins per key.
func effectiveModuleVars(mod *leaf.Module, inh *leaf.Inherited) map[string]interface{} {
	result := make(map[string]interface{})
	if defaults, ok := inh.ModuleDefaults[mod.Source]; ok {
		for k, v := range defaults {
			result[k] = v
		}
	}
	for k, v := range mod.Vars {
		result[k] = v
	}
	return result
}

// relOrigin shows a vars.yaml path relative to the project root, so generated
// output and errors never expose the local directory layout.
func relOrigin(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

// effectiveModuleVarsWithOrigins is like effectiveModuleVars but also returns
// per-key origin strings for provenance comments. vars.yaml origins are shown
// relative to root so generated output never exposes the local directory layout.
func effectiveModuleVarsWithOrigins(root, instanceKey string, mod *leaf.Module, inh *leaf.Inherited) (map[string]interface{}, map[string]string) {
	values := make(map[string]interface{})
	origins := make(map[string]string)
	if defaults, ok := inh.ModuleDefaults[mod.Source]; ok {
		defaultsOrigins := inh.ModuleDefaultsOrigins[mod.Source]
		for k, v := range defaults {
			values[k] = v
			origins[k] = fmt.Sprintf("%s: module_defaults.%q", relOrigin(root, defaultsOrigins[k]), mod.Source)
		}
	}
	leafOrigin := fmt.Sprintf("leaf: modules.%s.vars", instanceKey)
	for k, v := range mod.Vars {
		values[k] = v
		origins[k] = leafOrigin
	}
	return values, origins
}

// validateModuleProviders checks that every module's `providers:` map
// references a cloud with a primary provider block being emitted and an
// alias declared in the leaf's `provider_aliases:` section.
func validateModuleProviders(providers []providerReq, l *leaf.Leaf) error {
	primaryClouds := make(map[string]bool)
	for _, p := range providers {
		if p.alias == "" {
			primaryClouds[p.hclName] = true
		}
	}
	aliasByCloud := make(map[string]map[string]bool)
	for cloud, aliases := range l.ProviderAliases {
		aliasByCloud[cloud] = make(map[string]bool, len(aliases))
		for _, a := range aliases {
			aliasByCloud[cloud][aliasName(a.Account, a.Region)] = true
		}
	}
	for _, key := range l.ModuleKeys {
		mod := l.Modules[key]
		for lhs, rhs := range mod.Providers {
			cloud := strings.SplitN(lhs, ".", 2)[0]
			if !primaryClouds[cloud] {
				return fmt.Errorf("module %q providers: %q references cloud %q, which has no primary provider block (no module uses %q and it is not declared in providers.yaml usage)", key, lhs, cloud, cloud)
			}
			if !aliasByCloud[cloud][rhs] {
				return fmt.Errorf("module %q providers: %q → %q references undeclared alias %q for cloud %q (declare it in provider_aliases:)", key, lhs, rhs, rhs, cloud)
			}
		}
	}
	return nil
}

// collectReferencedRemoteAliases walks the effective vars of every module in
// the leaf and returns the set of remote_state aliases actually referenced.
// Only referenced aliases produce data blocks in the generated main.tf.
func collectReferencedRemoteAliases(l *leaf.Leaf, inh *leaf.Inherited) map[string]bool {
	referenced := make(map[string]bool)
	for _, key := range l.ModuleKeys {
		effVars := effectiveModuleVars(l.Modules[key], inh)
		_ = walkRefs(effVars, func(ns, alias, field, index string) error {
			if ns == "remotes" {
				referenced[alias] = true
			}
			return nil
		})
	}
	return referenced
}

// Generate produces the content of main.tf for the given leaf.
func Generate(cfg *config.Config, seg *pathparse.Segments, l *leaf.Leaf) (string, error) {
	inh := l.Inherited
	if inh == nil {
		inh = emptyInherited()
	}

	if err := validateInheritedVars(inh.Vars); err != nil {
		return "", err
	}

	effRemote := effectiveRemoteState(l, inh)
	resolve := makeResolver(l.Modules, effRemote)

	// Validate refs in every module's effective vars (defaults + leaf).
	for _, key := range l.ModuleKeys {
		effVars := effectiveModuleVars(l.Modules[key], inh)
		if err := validateRefs(key, effVars, l.Modules, effRemote, inh.Vars); err != nil {
			return "", err
		}
	}

	providers, err := collectProviders(cfg, seg, l, inh)
	if err != nil {
		return "", err
	}

	if err := validateModuleProviders(providers, l); err != nil {
		return "", err
	}

	referencedRemotes := collectReferencedRemoteAliases(l, inh)

	var b strings.Builder

	writeTerraformBlock(&b, cfg, seg, providers)
	if err := writeProviderBlocks(&b, providers, seg); err != nil {
		return "", err
	}

	if err := writeReferencedRemoteStateBlocks(&b, cfg, effRemote, referencedRemotes); err != nil {
		return "", err
	}

	for _, key := range l.ModuleKeys {
		if err := writeModuleBlock(&b, key, l.Modules[key], inh, seg, cfg, resolve); err != nil {
			return "", err
		}
	}

	if err := writeRootOutputBlocks(&b, cfg, l); err != nil {
		return "", err
	}

	return b.String(), nil
}

// validateInheritedVars enforces that ${...} references do not appear inside
// vars.yaml `vars:` values. References ARE permitted inside `module_defaults`
// values (which are validated per-consuming-leaf via validateRefs).
func validateInheritedVars(vars map[string]interface{}) error {
	if bad := findMalformedRef(vars); bad != "" {
		return fmt.Errorf("inherited vars: references (%s) are not supported in vars.yaml `vars:` section", bad)
	}
	return walkRefs(vars, func(ns, key, field, index string) error {
		return fmt.Errorf("inherited vars: references (${%s.%s...}) are not supported in vars.yaml `vars:` section", ns, key)
	})
}

// makeResolver returns a function that maps (ns, key, field) to the correct HCL
// expression for module and remote namespaces.
func makeResolver(modules map[string]*leaf.Module, remoteState map[string]string) func(string, string, string) string {
	return func(ns, key, field string) string {
		switch ns {
		case "remotes":
			return "data.terraform_remote_state." + key + ".outputs." + field
		default: // "modules"
			return "module." + key + "." + field
		}
	}
}

func writeTerraformBlock(b *strings.Builder, cfg *config.Config, seg *pathparse.Segments, providers []providerReq) {
	b.WriteString("terraform {\n")
	b.WriteString("  required_version = \">= 1.10\"\n")

	if len(providers) > 0 {
		// required_providers is one row per cloud; alias blocks reuse the
		// primary row's source and version constraint.
		seen := make(map[string]bool, len(providers))
		b.WriteString("  required_providers {\n")
		for _, p := range providers {
			if seen[p.hclName] {
				continue
			}
			seen[p.hclName] = true
			b.WriteString(fmt.Sprintf("    %s = {\n", p.hclName))
			b.WriteString(fmt.Sprintf("      source  = %q\n", p.source))
			switch {
			case p.versionOrigin != "":
				b.WriteString(fmt.Sprintf("      version = %q  # from: %s\n", p.version, p.versionOrigin))
			case p.version != "":
				b.WriteString(fmt.Sprintf("      version = %q\n", p.version))
			}
			b.WriteString("    }\n")
		}
		b.WriteString("  }\n")
	}

	b.WriteString("  backend \"s3\" {\n")

	keys := make([]string, 0, len(cfg.Backend))
	for k := range cfg.Backend {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(fmt.Sprintf("    %-16s= %s\n", k, backendValToHCL(cfg.Backend[k])))
	}
	b.WriteString(fmt.Sprintf("    %-16s= %q\n", "key", seg.StateKey()))
	b.WriteString("  }\n")
	b.WriteString("}\n\n")
}

// writeReferencedRemoteStateBlocks emits one data "terraform_remote_state" block
// per alias in `referenced`, resolving each alias against the effective merged
// remote_state map. Emission order is alphabetical among referenced aliases.
// Every alias in `referenced` is in `effRemote`: validateRefs has already
// rejected references to undeclared aliases.
func writeReferencedRemoteStateBlocks(b *strings.Builder, cfg *config.Config, effRemote map[string]string, referenced map[string]bool) error {
	aliases := make([]string, 0, len(referenced))
	for a := range referenced {
		aliases = append(aliases, a)
	}
	sort.Strings(aliases)

	for _, alias := range aliases {
		leafPath := effRemote[alias]
		absLeaf := filepath.Join(cfg.Root, leafPath)
		remoteSeg, err := pathparse.Parse(cfg.Root, absLeaf)
		if err != nil {
			return fmt.Errorf("remote_state %q: invalid leaf path %q: %w", alias, leafPath, err)
		}

		b.WriteString(fmt.Sprintf("data \"terraform_remote_state\" %q {\n", alias))
		b.WriteString("  backend = \"s3\"\n")
		b.WriteString("  config = {\n")

		bkeys := make([]string, 0, len(cfg.Backend))
		for k := range cfg.Backend {
			if k != "dynamodb_table" && k != "key" {
				bkeys = append(bkeys, k)
			}
		}
		sort.Strings(bkeys)
		for _, k := range bkeys {
			b.WriteString(fmt.Sprintf("    %-12s= %q\n", k, cfg.Backend[k]))
		}
		b.WriteString(fmt.Sprintf("    %-12s= %q\n", "key", remoteSeg.StateKey()))
		b.WriteString("  }\n")
		b.WriteString("}\n\n")
	}
	return nil
}

// moduleHasSensitiveOutput reports whether any output block in the .tf files
// of a local module directory sets sensitive = true. A missing directory has
// no outputs.
func moduleHasSensitiveOutput(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".tf" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return false, err
		}
		for _, m := range outputBlockRe.FindAllSubmatch(data, -1) {
			if sensitiveRe.Match(m[1]) {
				return true, nil
			}
		}
	}
	return false, nil
}

// writeRootOutputBlocks emits one root-level output per module instance, named
// after the instance key, whose value is the whole module object. Other leaves
// read it as ${remotes.<alias>.<instance>.<output>}. Instance keys are unique
// within a leaf, so the names never collide.
//
// Terraform rejects a root output that contains a sensitive value unless it is
// marked sensitive, so the object is marked when any of the module's outputs
// is. Git-sourced modules cannot be read at generate time and are always
// marked.
func writeRootOutputBlocks(b *strings.Builder, cfg *config.Config, l *leaf.Leaf) error {
	for _, key := range l.ModuleKeys {
		sensitive := cfg.IsGitSource()
		if !sensitive {
			var err error
			sensitive, err = moduleHasSensitiveOutput(filepath.Join(cfg.ModulesRoot(), l.Modules[key].Source))
			if err != nil {
				return fmt.Errorf("module %q: reading module outputs: %w", key, err)
			}
		}
		b.WriteString(fmt.Sprintf("output %q {\n", key))
		b.WriteString(fmt.Sprintf("  value = module.%s\n", key))
		if sensitive {
			b.WriteString("  sensitive = true\n")
		}
		b.WriteString("}\n\n")
	}
	return nil
}

func writeModuleBlock(b *strings.Builder, key string, mod *leaf.Module, inh *leaf.Inherited, seg *pathparse.Segments, cfg *config.Config, resolve func(string, string, string) string) error {
	srcPath := cfg.ModuleSource(mod.Source)

	b.WriteString(fmt.Sprintf("module %q {\n", key))
	b.WriteString(fmt.Sprintf("  source = %q\n", srcPath))

	// providers = { ... } — routes leaf-declared aliases into module-side
	// provider slots. LHS is the module's provider key (e.g. "aws.peer");
	// RHS is a bare alias name that twig prefixes with the cloud.
	if len(mod.Providers) > 0 {
		lhsKeys := make([]string, 0, len(mod.Providers))
		for k := range mod.Providers {
			lhsKeys = append(lhsKeys, k)
		}
		sort.Strings(lhsKeys)
		b.WriteString("\n  providers = {\n")
		for _, lhs := range lhsKeys {
			rhs := mod.Providers[lhs]
			cloud := strings.SplitN(lhs, ".", 2)[0]
			b.WriteString(fmt.Sprintf("    %s = %s.%s\n", lhs, cloud, rhs))
		}
		b.WriteString("  }\n")
	}
	b.WriteString("\n")

	// Seven path variables, always present, always origin "path".
	b.WriteString(fmt.Sprintf("  cloud       = %q  # from: path\n", seg.Cloud))
	b.WriteString(fmt.Sprintf("  profile     = %q  # from: path\n", seg.Profile))
	b.WriteString(fmt.Sprintf("  region      = %q  # from: path\n", seg.Region))
	b.WriteString(fmt.Sprintf("  environment = %q  # from: path\n", seg.Environment))
	b.WriteString(fmt.Sprintf("  class       = %q  # from: path\n", seg.Class))
	b.WriteString(fmt.Sprintf("  component   = %q  # from: path\n", seg.Component))
	b.WriteString(fmt.Sprintf("  module      = %q  # from: path\n", key))

	// Effective vars: inherited module_defaults[mod.Source] overlaid by the
	// leaf's own modules.<key>.vars. Leaf wins per key.
	values, origins := effectiveModuleVarsWithOrigins(cfg.Root, key, mod, inh)

	if len(values) > 0 {
		b.WriteString("\n")
		keys := make([]string, 0, len(values))
		for k := range values {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			hcl, err := toHCL(values[k], resolve, inh.Vars, seg)
			if err != nil {
				return fmt.Errorf("module %q var %q: %w", key, k, err)
			}
			b.WriteString(fmt.Sprintf("  %s = %s  # from: %s\n", k, hcl, origins[k]))
		}
	}

	b.WriteString("}\n\n")
	return nil
}

func toHCL(v interface{}, resolve func(string, string, string) string, inherited map[string]interface{}, seg *pathparse.Segments) (string, error) {
	switch val := v.(type) {
	case string:
		return stringToHCL(val, resolve, inherited, seg)
	case time.Time:
		return "", unquotedDateError(val)
	case bool:
		if val {
			return "true", nil
		}
		return "false", nil
	case int:
		return fmt.Sprintf("%d", val), nil
	case float64:
		return fmt.Sprintf("%g", val), nil
	case []interface{}:
		return sliceToHCL(val, resolve, inherited, seg)
	case map[string]interface{}:
		return mapToHCL(val, resolve, inherited, seg)
	case nil:
		return "null", nil
	default:
		return "", fmt.Errorf("unsupported type %T", v)
	}
}

func stringToHCL(s string, resolve func(string, string, string) string, inherited map[string]interface{}, seg *pathparse.Segments) (string, error) {
	// Expand path variables (${cloud}, ${profile}, ${region}, ${environment},
	// ${class}, ${component}) before ref processing. These come from module_defaults
	// in vars.yaml and must be resolved to literal values here, not passed to HCL
	// where Terraform would misinterpret them as resource references.
	s = pathparse.SubstitutePathVars(s, seg)

	// pure reference: entire string is exactly one ref token
	if m := refFullRe.FindStringSubmatch(s); m != nil {
		ns, key, field, index := m[1], m[2], m[3], m[4]
		if ns == "vars" {
			return toHCL(inherited[key], resolve, inherited, seg)
		}
		return resolve(ns, key, field) + indexSuffix(index), nil
	}

	// mixed or plain string — substitute refs inline and emit as quoted HCL
	var err error
	result := refRe.ReplaceAllStringFunc(s, func(match string) string {
		sub := refRe.FindStringSubmatch(match)
		ns, key, field, index := sub[1], sub[2], sub[3], sub[4]
		if ns == "vars" {
			if t, ok := inherited[key].(time.Time); ok && err == nil {
				err = unquotedDateError(t)
			}
			return fmt.Sprintf("%v", inherited[key])
		}
		return "${" + resolve(ns, key, field) + indexSuffix(index) + "}"
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%q", result), nil
}

func sliceToHCL(items []interface{}, resolve func(string, string, string) string, inherited map[string]interface{}, seg *pathparse.Segments) (string, error) {
	var parts []string
	for _, item := range items {
		h, err := toHCL(item, resolve, inherited, seg)
		if err != nil {
			return "", err
		}
		parts = append(parts, h)
	}
	return "[\n    " + strings.Join(parts, ",\n    ") + ",\n  ]", nil
}

// hclKeyRe matches an HCL identifier, which may be written as a bare object
// key. HCL identifiers allow "-", unlike twig's reference syntax.
var hclKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// hclKey renders a map key for an HCL object: bare when it is an identifier
// other than "for" (which would start a for expression), quoted otherwise.
func hclKey(k string) string {
	if hclKeyRe.MatchString(k) && k != "for" {
		return k
	}
	return fmt.Sprintf("%q", k)
}

func mapToHCL(m map[string]interface{}, resolve func(string, string, string) string, inherited map[string]interface{}, seg *pathparse.Segments) (string, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var lines []string
	for _, k := range keys {
		h, err := toHCL(m[k], resolve, inherited, seg)
		if err != nil {
			return "", err
		}
		lines = append(lines, fmt.Sprintf("      %s = %s", hclKey(k), h))
	}
	return "{\n" + strings.Join(lines, "\n") + "\n    }", nil
}

// validateRefs checks every reference in a module's effective vars: that it
// parses, its shape (segments after the key) and that its target is declared.
// Shapes: ${modules.<instance>.<output>}, ${remotes.<alias>.<instance>.<output>},
// ${vars.<name>}; the first two may end in one [<n>] index.
func validateRefs(moduleKey string, vars map[string]interface{}, modules map[string]*leaf.Module, remoteState map[string]string, inherited map[string]interface{}) error {
	if bad := findMalformedRef(vars); bad != "" {
		return fmt.Errorf("module %q: %s is not a valid reference (%s)", moduleKey, bad, refForms)
	}
	return walkRefs(vars, func(ns, key, field, index string) error {
		ref := "${" + ns + "." + key
		segments := 0
		if field != "" {
			ref += "." + field
			segments = strings.Count(field, ".") + 1
		}
		ref += indexSuffix(index) + "}"
		if ns == "vars" && index != "" {
			return fmt.Errorf("module %q: %s: vars references cannot be indexed; declare the element you need in vars: instead", moduleKey, ref)
		}
		switch ns {
		case "modules":
			if segments != 1 {
				return fmt.Errorf("module %q: %s is malformed; expected ${modules.<instance>.<output>}", moduleKey, ref)
			}
			if _, ok := modules[key]; !ok {
				return fmt.Errorf("module %q: %s references undeclared module %q", moduleKey, ref, key)
			}
		case "remotes":
			if segments == 1 {
				return fmt.Errorf("module %q: %s uses the flat form; remote outputs are namespaced by module instance, write ${remotes.%s.<instance>.%s} where <instance> is the module key in the remote leaf", moduleKey, ref, key, field)
			}
			if segments != 2 {
				return fmt.Errorf("module %q: %s is malformed; expected ${remotes.<alias>.<instance>.<output>}", moduleKey, ref)
			}
			if _, ok := remoteState[key]; !ok {
				return fmt.Errorf("module %q: %s references undeclared remotes alias %q", moduleKey, ref, key)
			}
		case "vars":
			if segments != 0 {
				return fmt.Errorf("module %q: %s is malformed; expected ${vars.<name>}", moduleKey, ref)
			}
			if _, ok := inherited[key]; !ok {
				return fmt.Errorf("module %q: %s references undeclared inherited variable %q", moduleKey, ref, key)
			}
		}
		return nil
	})
}

func walkRefs(v interface{}, fn func(ns, key, field, index string) error) error {
	return walkStrings(v, func(s string) error {
		for _, m := range refRe.FindAllStringSubmatch(s, -1) {
			if err := fn(m[1], m[2], m[3], m[4]); err != nil {
				return err
			}
		}
		return nil
	})
}

// findMalformedRef returns the first text in v that starts like a reference
// but is not a valid one, or "" if there is none.
func findMalformedRef(v interface{}) string {
	var bad string
	_ = walkStrings(v, func(s string) error {
		for _, m := range refLikeRe.FindAllString(s, -1) {
			if !refFullRe.MatchString(m) {
				bad = m
				return errStop
			}
		}
		return nil
	})
	return bad
}

var errStop = errors.New("stop")

func walkStrings(v interface{}, fn func(string) error) error {
	switch val := v.(type) {
	case string:
		return fn(val)
	case []interface{}:
		for _, item := range val {
			if err := walkStrings(item, fn); err != nil {
				return err
			}
		}
	case map[string]interface{}:
		for _, item := range val {
			if err := walkStrings(item, fn); err != nil {
				return err
			}
		}
	}
	return nil
}
