# Providers

The `providers.yaml` files that live under `infra/<cloud>/` — one per cloud your leaves use. They tell twig how to render the Terraform `required_providers` and `provider` blocks.

## Location

```
infra/
  aws/providers.yaml       ← required if any leaf below uses aws/*/... modules
  gcp/providers.yaml       ← required if any leaf below uses gcp/*/... modules
  ...
```

If a leaf uses modules from a cloud with no matching `providers.yaml`, twig errors at generate time.

## Format

```yaml
<cloud>:
  source: <terraform-registry-source>
  config:
    <provider-config-key>: <value>
```

The top-level key matches the `<cloud>` segment in module source paths (e.g. `aws` matches modules with source `aws/5/vpc`). Each entry accepts only `source` and `config`; any other key is a fatal error. Provider versions are not set here — see [Pinning provider versions](#pinning-provider-versions).

`config` values are strings, numbers, booleans, lists, or maps. A map becomes a nested block (`assume_role: {role_arn: ...}` → `assume_role { role_arn = ... }`); a list becomes an HCL list, and its items must be strings, numbers, or booleans (`allowed_account_ids: ["123456789012"]` → `allowed_account_ids = ["123456789012"]`). Anything else — `null`, a list of maps, an unquoted date — is a fatal error naming the key.

### Example — single provider

```yaml
# infra/aws/providers.yaml
aws:
  source: hashicorp/aws
  config:
    profile: "${profile}"
    region:  "${region}"
```

Generates:

```hcl
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
  ...
}

provider "aws" {
  profile = "waldman"
  region  = "us-east-1"
}
```

The version constraint (`~> 5.0`) is derived from the `<major>` segment of the leaf's module sources — `aws/5/vpc` yields `~> 5.0`. All modules for a given cloud within one leaf must agree on the major version.

The HCL provider name (`aws`) is derived from the last segment of `source:` — `hashicorp/aws` → `aws`, `hashicorp/google` → `google`, `datadog/datadog` → `datadog`.

## Path-variable substitution

String values inside `config:` can reference any of the six path variables:

`${cloud}`, `${profile}`, `${region}`, `${environment}`, `${class}`, `${component}`

They are substituted at generate time for the leaf being generated. The example above uses `${profile}` and `${region}` to make one `providers.yaml` work across every profile and region without duplication.

Only strings are substituted. Numeric and boolean values pass through unchanged.

## Multi-cloud in a single file

A single `providers.yaml` can declare multiple clouds. Twig emits one `required_providers` entry and one `provider {}` block per distinct cloud actually used by the leaf:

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

A leaf that mixes `aws/5/ec2` and `datadog/1/monitor` modules gets both `provider "aws" {}` and `provider "datadog" {}` blocks.

Note: the file lives at `infra/<cloud>/providers.yaml` where `<cloud>` matches the leaf's first path segment. If a leaf at `infra/aws/...` uses a `datadog/1/monitor` module, twig reads its `providers.yaml` from `infra/aws/providers.yaml` — not from `infra/datadog/`. Declare all providers a given `infra/<cloud>/` subtree needs in that subtree's `providers.yaml`.

## Provider aliases (cross-account / cross-region)

A leaf can declare additional aliased provider blocks — useful for
cross-region workloads (e.g. a VPN hub peering with spokes across regions
in the same account) or cross-account modules. Declare them at the leaf
level with `provider_aliases:`:

```yaml
# leaf.yaml
provider_aliases:
  aws:
    - {account: waldman, region: us-west-2}
    - {account: waldman, region: eu-north-1}
    - {account: shared, region: us-east-1}

modules:
  ...
```

Both `account` and `region` are required in every entry. The alias name
is auto-derived as `<account>_<region>` (dashes become underscores).
Given the example above and a leaf at `infra/aws/waldman/us-east-1/...`,
twig generates:

```hcl
provider "aws" {                    # default, from path
  profile = "waldman"
  region  = "us-east-1"
}

provider "aws" {
  alias   = "waldman_us_west_2"
  profile = "waldman"
  region  = "us-west-2"
}

provider "aws" {
  alias   = "waldman_eu_north_1"
  profile = "waldman"
  region  = "eu-north-1"
}

provider "aws" {
  alias   = "shared_us_east_1"
  profile = "shared"
  region  = "us-east-1"
}
```

Validation:

- Both `account` and `region` are required non-empty strings.
- The directory `infra/<cloud>/<account>/<region>/` must exist.
- An entry equal to the leaf's own `(profile, region)` is rejected —
  that is the default provider.
- Duplicate `(account, region)` tuples are rejected.
- The cloud must be declared in `providers.yaml`.

The alias block reuses the primary provider's `source:` and version
constraint. Its `config:` inherits from the template, then overrides
`profile` and `region` with the entry's literal values. Other config
keys (e.g. `default_tags`) are still substituted using the leaf's
own path variables.

Aliases are opt-in per leaf. Unreferenced alias blocks are lazy in
Terraform (no API calls until a resource references them), so declaring
aliases you don't yet consume costs only lines of HCL.

### Routing aliases into modules

Declaring aliases at the leaf level makes provider blocks exist, but does
not by itself route them into modules. To wire an alias into a specific
module instance, use `providers:` on the module:

```yaml
provider_aliases:
  aws:
    - {account: waldman, region: us-west-2}

modules:
  peering:
    source: aws/5/vpc-peering-cross-region
    providers:
      aws.peer: waldman_us_west_2       # module's aws.peer slot ← leaf's alias
    vars: {...}
```

Generates:

```hcl
module "peering" {
  source = "..."

  providers = {
    aws.peer = aws.waldman_us_west_2
  }
  ...
}
```

Rules:

- LHS is the module-side provider key (e.g. `aws`, `aws.peer`) — must
  match the module's own `configuration_aliases` for aliased slots.
  Twig does not parse the module's `versions.tf`; mismatches surface
  at `terraform plan` time.
- LHS cloud (part before the dot, or the whole string if no dot) must
  have a primary provider block being emitted.
- RHS is a bare alias name from `provider_aliases:` — twig prefixes it
  with the cloud (`aws.<name>`) in the generated HCL.
- Overriding the module's default provider is done with a bare cloud
  key: `providers: {aws: <alias>}` renders `providers = {aws = aws.<alias>}`.

## Pinning provider versions

By default the constraint is `~> <major>.0` from the module source path, and twig runs `terraform init -upgrade` on every invocation. Terraform therefore installs the newest matching release each time, and leaves on the same cloud can drift apart. Pin the version with `provider_versions:`:

```yaml
# infra/aws/vars.yaml — applies to every AWS leaf
provider_versions:
  aws: "5.82.2"
```

```hcl
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0, 5.82.2"  # from: infra/aws/vars.yaml: provider_versions
    }
```

- Set it in `infra/<cloud>/vars.yaml` or any deeper `vars.yaml`, or in a leaf. Closest wins per provider; the leaf wins over every `vars.yaml`. Not accepted in `infra/vars.yaml`, which spans all clouds.
- To roll a new version out in stages, override the pin in a deeper `vars.yaml` (for example one environment's) first, then move the shared pin.
- The key is a provider declared in `providers.yaml`; a typo is a fatal error. A pin for a declared provider the leaf does not use has no effect.
- The value must be a quoted string. It is passed to Terraform as-is; use an exact version, the only form that gives every run the same provider.
- The pin narrows the path constraint instead of replacing it. A pin outside the path major (`"6.1.0"` with `aws/5/*` modules) fails at `terraform init`. Modules' own version constraints still apply.
- Aliased provider blocks share the pin. A leaf with no modules emits the pin alone.

When introducing a pin across existing leaves, use the newest version any of them already runs: a leaf whose state was written by a newer provider can fail to plan on an older one.

## See also

- [`specs/08_providers.md`](../specs/08_providers.md) — formal reference
