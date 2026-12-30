# TWIG - PROVIDERS SPEC

## providers.yaml

Each cloud used in a leaf's modules must have a `providers.yaml` file
alongside its subtree:

```
infra/<cloud>/providers.yaml
```

This file declares the Terraform provider source and configuration for that
cloud. Versions are not set here: the constraint comes from the module
source path, optionally narrowed by `provider_versions` (see "Provider
versions" below). twig reads it during generation and emits the corresponding
`required_providers` entries and `provider {}` blocks.

### Format

```yaml
<cloud>:
  source: <registry-source>
  config:
    <provider-config-key>: <value>
```

- The top-level key must match the `<cloud>` segment used in module source
  paths (e.g. `aws` for a module sourced from `aws/5/vpc`).
- `source` is a Terraform registry source (`hashicorp/aws`,
  `datadog/datadog`, etc.). The HCL provider name is derived from the last
  segment of the source (`hashicorp/aws` → `aws`).
- `config` values may be strings, numbers, booleans, lists, or maps. String
  values may reference path variables via `${cloud}`, `${profile}`,
  `${region}`, `${environment}`, `${class}`, `${component}` and are
  substituted at generation time. Map values are rendered as nested HCL
  blocks (e.g. `features: {}` becomes `features {}`). Nesting is recursive.
- A list is rendered as an HCL list of its items, which must be strings
  (path variables substituted, as above), numbers, or booleans:
  `allowed_account_ids: ["123456789012"]` becomes
  `allowed_account_ids = ["123456789012"]`. A list item that is a list or
  map, or any value of another type (such as an unquoted date), is a fatal
  error naming the provider and key.
- `env_files:` is **not** valid in `providers.yaml` — use `vars.yaml` at the
  same level instead. twig will error if `env_files:` is present.
- Each entry accepts only `source` and `config`. Any other key (for example
  `version:`) is a fatal error, so a setting twig does not support is never
  silently ignored.

### Multi-cloud

A single `providers.yaml` may declare multiple clouds:

```yaml
# infra/aws/providers.yaml
aws:
  source: hashicorp/aws
  config:
    profile: "${profile}"
    region:  "${region}"

datadog:
  source: datadog/datadog
  config:
    api_key: "my-api-key"
```

If a leaf uses modules from more than one cloud (e.g. `aws/5/vpc` and
`datadog/1/monitor`), twig emits one `provider` block and one
`required_providers` entry per distinct cloud. The version constraint for
each provider is derived from the `<major>` segment of that cloud's module
sources — `aws/5/vpc` yields `version = "~> 5.0"`. All modules for a given
cloud within one leaf must agree on the major version.

### Example (single cloud)

```yaml
# infra/aws/providers.yaml
aws:
  source: hashicorp/aws
  config:
    profile: "${profile}"
    region:  "${region}"
```

For a leaf at `infra/aws/waldman/us-east-1/production/services/app.yaml`
with modules using `aws/5/*`, this generates:

```hcl
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
  # ...
}

provider "aws" {
  profile = "waldman"
  region  = "us-east-1"
}
```

## Provider aliases

A leaf can declare additional, aliased provider blocks for cross-region or
cross-account modules, with a top-level `provider_aliases:` key:

```yaml
provider_aliases:
  aws:
    - {account: waldman, region: us-west-2}
    - {account: shared,  region: us-east-1}
```

- Each entry is a strict `{account, region}` map; both keys are required.
- The alias name is derived as `<account>_<region>`, with dashes replaced by
  underscores: `waldman_us_west_2`, `shared_us_east_1`.
- `infra/<cloud>/<account>/<region>/` must exist below the project root.
- An entry equal to the leaf's own `(profile, region)` is rejected, because
  that is the default provider.
- `(account, region)` pairs and derived alias names must be unique per cloud.
- The cloud must be declared in `providers.yaml`.

Each entry renders as one more `provider` block for that cloud, after the
default blocks and in declaration order. Its config is the cloud's
`providers.yaml` template with `profile` set to `<account>` and `region` set
to `<region>`; every other key is substituted with the leaf's own path
variables. The block shares the cloud's `required_providers` entry.

```hcl
provider "aws" {
  alias   = "waldman_us_west_2"
  profile = "waldman"
  region  = "us-west-2"
}
```

### Routing aliases into modules

An aliased provider block is used only where a module is told to use it.
`modules.<instance>.providers:` maps a module-side provider key to an alias
name:

```yaml
modules:
  peering:
    source: aws/5/vpc-peering
    providers:
      aws.peer: waldman_us_west_2
```

renders as

```hcl
module "peering" {
  source = "..."

  providers = {
    aws.peer = aws.waldman_us_west_2
  }
  # path variables and vars follow
}
```

- The key is the module's provider key: `aws` replaces the module's default
  provider, and `aws.<name>` fills one of the module's
  `configuration_aliases`. twig does not read the module's
  `required_providers`; Terraform reports a mismatch at plan time.
- The key's cloud (the part before the first dot) must have a default
  provider block in this leaf.
- The value must be an alias name declared in `provider_aliases` for that
  cloud.

## Provider versions

By default each provider's constraint is `~> <major>.0`, from the module
source path. Terraform installs the newest version that satisfies it, and
twig runs `terraform init -upgrade` on every invocation (see
`specs/05_cli.md`), so the installed version moves whenever a new provider
release appears, and leaves on the same cloud can resolve different
versions. `provider_versions:` pins it:

```yaml
provider_versions:
  aws: "5.82.2"
```

### Where it may be set

- In any `vars.yaml` from `infra/<cloud>/vars.yaml` downwards (see
  `specs/07_inherited_vars.md`). Not in `infra/vars.yaml`: that file applies
  to every cloud, and its keys could not be checked against one
  `providers.yaml`.
- In the leaf, as an override.

Merge is per provider key; the closest file wins, and the leaf wins over
every `vars.yaml`. The typical setup is one entry per provider in
`infra/<cloud>/vars.yaml`, overridden in a deeper `vars.yaml` (for example
one environment's) to roll a new version out in stages.

### Rules

- The key is a provider entry key from `infra/<cloud>/providers.yaml` (the
  same name as the first segment of module source paths, e.g. `aws`,
  `datadog`). A key not declared there is a fatal error, wherever in the
  hierarchy it is set.
- A declared provider that the leaf does not use is not an error: the entry
  has no effect on that leaf.
- The value is a non-empty string, passed through to Terraform unchanged.
  twig does not parse it. An exact version (`"5.82.2"`) is recommended: it
  is the only form that gives every run the same provider.

### Generated constraint

The pin narrows the path-derived constraint instead of replacing it:

| Leaf | `version` in `required_providers` |
|---|---|
| modules using `aws/5/*`, no pin | `"~> 5.0"` |
| modules using `aws/5/*`, pin `"5.82.2"` | `"~> 5.0, 5.82.2"` |
| no modules, pin `"5.82.2"` | `"5.82.2"` |
| no modules, no pin | omitted |

The source path stays the contract for the major version. A pin outside it
(`"6.1.0"` with `aws/5/*` modules) is not checked by twig; Terraform rejects
it at `init` because no version satisfies both constraints. Constraints in
the modules' own `required_providers` still apply, and Terraform combines
them with the root constraint in the same way.

Aliased provider blocks share the provider's `required_providers` entry, so
they use the same pinned version.

The `version` line carries a provenance comment naming where the pin came
from, in the same form as module arguments (`specs/04_generation.md`):

```hcl
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0, 5.82.2"  # from: infra/aws/vars.yaml: provider_versions
    }
```

A pin set in the leaf shows `# from: leaf: provider_versions`. An unpinned
`version` line has no comment.

### Changing a pin

Pinning a leaf to a version older than the one that last wrote its state can
fail when a resource's schema changed between the two versions. When
introducing a pin across existing leaves, use the newest version any of them
already runs, then move all of them forward together.
