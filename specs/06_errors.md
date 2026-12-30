# TWIG - ERRORS SPEC

## Error conditions

All errors below are fatal — twig exits non-zero without invoking Terraform.

### Project layout

| Condition | Error |
|---|---|
| `<leaf-file>` does not exist or is not a `.yaml` file | fatal |
| `twig.yaml` not found walking up from `<leaf-file>` | fatal |
| Leaf file not exactly at `infra/<p>/<p>/<p>/<p>/<p>/<name>.yaml` below project root | fatal |

### twig.yaml

| Condition | Error |
|---|---|
| `modules_path` missing or empty | fatal |
| `backend` block missing or empty | fatal |
| `backend.key` set (twig derives it from the leaf path) | fatal |

### Modules

| Condition | Error |
|---|---|
| `source` module directory does not exist (local `modules_path` only; git sources are validated by Terraform at init time) | fatal |
| Module `source` does not match the `<cloud>/<major>/...` format | fatal |
| Module var value of an unsupported type — in practice an unquoted date or timestamp — whether set in the leaf, in `module_defaults`, or reached through `${vars.<name>}`; the error names the module and var and says to quote the value | fatal |
| Two modules in the same leaf use the same cloud with conflicting `<major>` versions | fatal |

### Providers

| Condition | Error |
|---|---|
| `infra/<cloud>/providers.yaml` missing for a cloud used by the leaf | fatal |
| `providers.yaml` present but missing an entry for a cloud used by the leaf | fatal |
| `env_files:` key present in `providers.yaml` (use `vars.yaml` at the same level) | fatal |
| Key other than `source` or `config` in a `providers.yaml` entry (e.g. `version:`) | fatal |
| `providers.yaml` `config` value of an unsupported type (e.g. an unquoted date), or a list item that is a list or map; the error names the provider and key | fatal |
| `provider_versions` key that is not a provider declared in `infra/<cloud>/providers.yaml`, whether set in the leaf or in any `vars.yaml` | fatal |
| `provider_versions` value that is not a non-empty string | fatal |
| `provider_aliases` entry missing `account` or `region` | fatal |
| Duplicate `(account, region)` entry, or duplicate derived alias name, in one cloud's `provider_aliases` list | fatal |
| `provider_aliases` cloud not declared in `providers.yaml` | fatal |
| `provider_aliases` entry whose `infra/<cloud>/<account>/<region>/` directory does not exist | fatal |
| `provider_aliases` entry equal to the leaf's own `(profile, region)`, which is the default provider | fatal |
| Derived alias name `<account>_<region>` does not match `[a-zA-Z_][a-zA-Z0-9_]*` | fatal |
| `modules.<instance>.providers` key whose cloud has no default provider block in this leaf | fatal |
| `modules.<instance>.providers` value that is not an alias declared in `provider_aliases` for that cloud | fatal |

### Leaf syntax

| Condition | Error |
|---|---|
| Reserved path variable (`cloud`, `profile`, `region`, `environment`, `class`, `component`, `module`) used as a key in `vars` | fatal |
| Reserved ref namespace (`modules`, `remotes`, `vars`) used as a module instance key | fatal |
| Reserved ref namespace used as a `remotes` alias | fatal |
| Module instance key does not match `[a-zA-Z_][a-zA-Z0-9_]*` | fatal |
| `remotes` alias does not match `[a-zA-Z_][a-zA-Z0-9_]*` | fatal |
| `remotes` alias conflicts with a module instance key in the same leaf | fatal |
| `remotes` leaf path does not match the path convention | fatal |
| Module `source` missing for a declared module instance | fatal |
| Unknown key at the leaf's top level, in a module entry, or in a `provider_aliases` entry (see `specs/02_leaf_file.md`, Rules) | fatal |

### References

Applied against the **effective** context — leaf modules, effective merged
`remotes:` (inherited + leaf), and effective merged `vars:` (inherited).

| Condition | Error |
|---|---|
| `${modules.<instance>.<output>}` where `<instance>` is not a declared module instance in this leaf | fatal |
| `${remotes.<alias>.<instance>.<output>}` where `<alias>` is not present in the effective merged `remotes:` for this leaf | fatal |
| `${vars.<name>}` where `<name>` is not present in the effective merged `vars:` for this leaf | fatal |
| Flat cross-leaf form `${remotes.<alias>.<output>}` — the error names the namespaced form `${remotes.<alias>.<instance>.<output>}` | fatal |
| Any other reference whose segment count does not match its namespace's form — e.g. `${modules.x}`, `${modules.x.y.z}`, `${remotes.x}`, `${remotes.a.b.c.d}`, `${vars.x.y}` | fatal |
| Index on a `vars` reference — e.g. `${vars.x[0]}` | fatal |
| `${modules.`, `${remotes.` or `${vars.` text that is not a valid reference — e.g. `${modules.x.ids[x]}`, `${modules.x.ids[-1]}`, `${modules.x.ids[1}`, `${modules.x.ids[0][1]}`, `${modules.x.m["k"]}`, `${remotes.a.b[0].c}`, `${modules.my-vpc.id}`; the error names the text and the accepted forms | fatal |

### Inherited (vars.yaml)

| Condition | Error |
|---|---|
| Unknown top-level key in a `vars.yaml` file (only `vars:`, `remotes:`, `module_defaults:`, `env_files:`, and `provider_versions:` are accepted) | fatal |
| `provider_versions:` in `infra/vars.yaml` (it is accepted from `infra/<cloud>/vars.yaml` down) | fatal |
| Reserved path variable used as a key inside a `vars.yaml` file's `vars:` block | fatal |
| Reserved path variable used as a key inside any `module_defaults.<source>` map | fatal |
| Reserved ref namespace (`modules`, `remotes`, `vars`) used as a `remotes` alias in `vars.yaml` | fatal |
| `remotes` alias in `vars.yaml` does not match `[a-zA-Z_][a-zA-Z0-9_]*` | fatal |
| Reference (`${modules.x.y}`, `${remotes.x.y.z}`, `${vars.x}`), or `${modules.`/`${remotes.`/`${vars.` text that is not a valid reference, appears inside a `vars:` value in `vars.yaml` (references are permitted only inside `module_defaults.<source>.<var>` values) | fatal |
| `remotes` alias in `vars.yaml` maps to a leaf path that does not match the path convention (checked lazily — only when the alias is actually referenced and the data block is emitted) | fatal |

### env_files

| Condition | Error |
|---|---|
| A path listed in `env_files:` does not exist on the filesystem | fatal |
| A line in an env file does not match `[export] KEY=value` format | fatal |
| A key in an env file does not match `[A-Za-z_][A-Za-z0-9_]*` | fatal |
