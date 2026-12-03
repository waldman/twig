# TWIG - GENERATION SPEC

## Generated main.tf structure

Blocks are emitted in this order: `terraform`, `provider` (one per cloud,
alphabetical, then one per `provider_aliases` entry, declaration order),
`data "terraform_remote_state"` (referenced aliases only, alphabetical),
`module` (one per `modules:` entry, declaration order),
`output` (one per module instance, declaration order).

### 1. terraform block

```hcl
terraform {
  required_version = ">= 1.10"
  required_providers {
    # one entry per distinct cloud used by the leaf's modules
    <provider-hcl-name> = {
      source  = "<registry-source>"
      version = "~> <major>.0[, <pin>]"  # from: <origin of the pin, if pinned>
    }
  }
  backend "s3" {
    # all fields from twig.yaml backend block, plus:
    key = "infra/<cloud>/<profile>/<region>/<environment>/<class>/<component>/terraform.tfstate"
  }
}
```

`required_providers` is populated from `infra/<cloud>/providers.yaml` for
each cloud used by the leaf (see `specs/08_providers.md`) — one entry per
cloud, shared by that cloud's aliased provider blocks. The `<major>`
segment in the version constraint comes from the module source path — e.g.
a module sourced from `aws/5/vpc` yields `version = "~> 5.0"`. An effective
`provider_versions` entry for the provider appends `, <pin>` and adds a
provenance comment (rules in `specs/08_providers.md`, "Provider versions").

### 2. provider blocks

One block per distinct cloud used by the leaf's modules. A leaf with no
modules emits one block per cloud declared in `providers.yaml` instead, with
`required_providers` entries that carry no version constraint unless a
`provider_versions` pin applies (then the pin alone), so Terraform can still
plan the destruction of resources left in state. Config values are
taken from `infra/<cloud>/providers.yaml`, with `${cloud|profile|region|environment|class|component}`
path-variable substitutions applied.

```hcl
provider "<provider-hcl-name>" {
  <key> = <value>
}
```

These are followed by one aliased block per `provider_aliases` entry, in
declaration order (rules in `specs/08_providers.md`):

```hcl
provider "<provider-hcl-name>" {
  alias   = "<account>_<region>"
  profile = "<account>"
  region  = "<region>"
  # other keys from providers.yaml
}
```

### 3. remote state blocks — lazy emission

Emitted only for aliases actually referenced in the leaf's resolved module
vars. The effective remote-state map for a leaf is the merge of the
`remotes:` sections in the inherited `vars.yaml` hierarchy overlaid with
the leaf's own `remotes:` block (see `specs/07_inherited_vars.md` — merge
order). Aliases that exist in the effective map but are not referenced by
any module var produce no data block.

Referenced-alias collection: after `module_defaults` injection and leaf
`vars:` overlay, twig walks every module's resolved var values and
collects every `${remotes.<alias>.<instance>.<output>}` token. That set
is the emit set.

Aliases in the emit set that are missing from the effective remotes map
fail generation with an unresolved-reference error.

Emit order: alphabetical among referenced aliases.

```hcl
data "terraform_remote_state" "<alias>" {
  backend = "s3"
  config = {
    # all backend fields from twig.yaml except dynamodb_table and key, plus derived key:
    bucket  = "<bucket>"
    region  = "<region>"
    key     = "infra/<cloud>/.../<component>/terraform.tfstate"
  }
}
```

### 4. module blocks

One block per module entry in the leaf, in declaration order.

For each module instance, the emitted arguments are, in this order:

1. `providers = { ... }`, only when the instance declares `providers:` —
   one `<module-provider-key> = <cloud>.<alias-name>` line per entry,
   sorted by key.
2. The seven path variables (`cloud`, `profile`, `region`, `environment`,
   `class`, `component`, `module`), always present.
3. The effective vars for this instance — the merge of
   `module_defaults[<mod.source>]` from the inherited hierarchy overlaid
   by `modules.<instance>.vars` from the leaf. Leaf wins per-key.
   Emitted in alphabetical order.

```hcl
module "<instance_key>" {
  source = "<module-source>"        # absolute filesystem path or git:: URL

  cloud       = "<cloud>"                  # from: path
  profile     = "<profile>"                # from: path
  region      = "<region>"                 # from: path
  environment = "<environment>"            # from: path
  class       = "<class>"                  # from: path
  component   = "<component>"              # from: path
  module      = "<instance_key>"           # from: path

  <var_from_leaf>     = <value>            # from: leaf: modules.<instance>.vars
  <var_from_defaults> = <value>            # from: <path/to/vars.yaml>: module_defaults."<source>"
}
```

### 5. root-level output blocks

One root-level `output` block per module instance, named after the
instance key, whose value is the whole module object. These blocks expose
the leaf's outputs so that other leaves can consume them via
`data "terraform_remote_state"` as `${remotes.<alias>.<instance>.<output>}`.
Without them, a state file has no outputs for remote consumers to read.

Emitted after all module blocks, in module declaration order. Every
instance gets one, including instances whose module declares no outputs
(value `{}`).

```hcl
output "<instance_key>" {
  value     = module.<instance_key>
  sensitive = true    # only when the sensitivity rule below applies
}
```

**Sensitivity.** Terraform rejects a root output whose value contains a
sensitive value unless the output is marked `sensitive = true`. A module
object contains every output of the module, so twig marks the instance's
root output sensitive when:

- `modules_path` is local and any `output` block in any of the module's
  `.tf` files sets `sensitive = true`, or
- `modules_path` is a git source — the module's files are not readable at
  generate time, so twig marks every instance sensitive.

Marking is per instance: one sensitive output marks the whole object. It
affects only the producing leaf's display — `terraform output` lists the
instance as `<sensitive>`; querying it by name or with `-json` prints the
values. `terraform_remote_state` does not carry sensitivity to consuming
leaves (verified on Terraform 1.15): consumers receive plain values for
every field, including fields declared sensitive in the module.

## Provenance comments

Every emitted argument in a module block carries a trailing
`# from: <origin>` comment identifying where the value came from. Three
origin forms:

| Origin | Meaning |
|---|---|
| `path` | one of the seven path variables derived from the leaf's file path |
| `leaf: modules.<instance>.vars` | declared directly in the leaf's `modules.<instance>.vars` block |
| `<path/to/vars.yaml>: module_defaults."<source>"` | inherited from a `module_defaults` entry in the named `vars.yaml` file; the path is relative to the project root (the directory holding `twig.yaml`), e.g. `infra/aws/vars.yaml` |

Provenance comments never contain absolute paths, so `twig show` output
can be shared without exposing the local directory layout. (Module `source`
paths stay absolute: Terraform resolves them from the cache dir.)

Reference resolution does not affect provenance: a value that started as
`${vars.x}` in the leaf's vars still shows `# from: leaf: modules.<instance>.vars`
— origin tracks where the key-value pair was declared, not what the value
resolves to.

For multi-line values (lists, maps), the provenance comment appears at
the end of the closing bracket line:

```hcl
  ec2_security_group_ids = [
    module.sg.security_group_id,
  ]  # from: leaf: modules.ec2.vars
```
