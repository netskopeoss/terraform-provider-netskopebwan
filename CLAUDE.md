# Working in this repository

A Terraform provider whose resources, data sources, schemas, registry, docs and
examples are all generated from the BWAN v2 OpenAPI document. [`README.md`](README.md)
explains the pipeline; this file is what to know before changing anything.

Everything runs inside the project shell. `devenv shell` supplies Go, Terraform,
`golangci-lint`, the HashiCorp generators, `mockgen` and `tfplugindocs`; outside
it, `make tools` says what is missing.

## The rule everything else follows

**Nothing is written per object.** A resource or data source is an entry in
[`generator_config.yml`](generator_config.yml) and nothing else. If a change
seems to need a hand-written resource, the generator is what needs the change —
say so rather than writing the resource.

The same applies downstream: `docs/`, `examples/`, `internal/gen/`,
`internal/registry/registry_gen.go` and `internal/bwanclient/mock/` are outputs.
Never edit them by hand. `docs/` and `examples/` are committed anyway, because
the registry serves docs straight from the tagged tree and the docs are built
from the examples.

## Before anything compiles

A fresh checkout does not build: `main.go` imports packages that do not exist
until they are generated.

```bash
devenv shell
make generate        # spec download → schemas → registry → mocks
```

`make generate` downloads the spec every time, from `OPENAPI_SPEC_URL`
(defaulting to the tenant the Makefile names). It is not pinned, so two runs a
day apart can generate different providers.

## The spec moves under you

Treat generation failures as spec drift first, your change second. The failure
looks like this:

```
error finding resource(s): failed to extract 'served_tenant.create':
  path '/served-tenants' not found in OpenAPI spec
```

That is `generator_config.yml` naming a path the spec no longer has. Diagnose it
by comparing the two — `/spec-drift` does this — and expect renames as well as
removals: `/tags` became `/overlay-tags`, with its `type` discriminator moved
into a nested `config`, and then went back to `/tags` with `type` on the tag
again. Do not "fix" it by deleting the entry until you have
checked whether the endpoint was renamed.

Prep warnings are load-bearing. `tfgen: prep: generator_config claims a variant
of /tags, which the spec does not have` is the same problem one step earlier.
So is a path that is "neither exposed nor declined": the spec gained an endpoint.
Expose it, or list it in `x_terraform_declined` with the reason it stays out.

## What the generators guarantee, and what they cannot

Derived from the configuration, so there is no second place to update: a read
path without `{id}` is refreshed by walking its collection; a resource with no
update forces replacement; a path placeholder other than `{id}` becomes a
required attribute that forces replacement; a data source gains `filter` where
the collection is filterable; a resource's identity is its path placeholders
and `id` — the parts its import ID joins with `/` — plus `operating_tenant_id`.
That identity is built from state and never from a response, which is what
keeps it from changing during the object's life; the framework fails a read or
update whose identity moves. Read sets one even when the object is gone,
because state written before identities existed has none to fall back on.
A resource whose collection (its read path less `/{id}`) has a GET in the spec
gets a list resource of the same name for `terraform query`; it maps each
element through the resource's own model, so a listed object comes out exactly
as an imported one would.

Two of those are about collections, and both are `tfgen prep` rewriting the spec
rather than runtime behaviour to be found in the schema:

- **A list data source takes `filter` and `sort`, and answers with `data` and
  `total_count`.** `prep` drops the `first`/`after` parameters and lifts
  `total_count` out of `page_info`, because the runtime walks every page: a
  cursor argument could only ask for a slice of a list already read in full, and
  `end_cursor`/`has_next` describe a walk that is over before state is written.
  The count is the API's own, plucked out of the last page's envelope.
- **A data source can stand for one element of the collection it reads.**
  `x_terraform.element: true` on a data source whose read is a collection says
  so, which is what gives `app_category`, `audit_record` and the rest a data
  source at all — the API serves no single-object read for any of them. `prep`
  lifts the collection's element schema onto a path of its own for the generator
  to map (`/app-categories@element`, the same trick and separator as a variant's
  path), and the runtime finds the object by walking the collection, the way a
  resource without a single-object read is refreshed. Every path in
  `generator_config.yml` stays a path the API serves; the entry says what the
  provider makes of it. `tfgen registry` refuses a claim on a read that already
  addresses one object, and prep warns when the claimed collection is missing,
  does not list, or has elements with no `id` to address one by.

Two things the runtime cannot derive, and which have rules:

- **Variants.** One endpoint serving several kinds of object becomes several
  Terraform types via `x_terraform.variant`. The kind is recognised on read
  through `Variant.Discriminator`, which may be a dotted path (`config.type`).
  A variant with no discriminator and no distinctive fields cannot be told apart
  from its siblings — that is a bug, not a shrug.
- **Opaque documents.** An object whose configuration the API declares no shape
  for is named `*_raw` and gated behind `enable_raw_<feature>`. `tfgen registry`
  fails the build if a raw object is ungated or unsuffixed, so the plain name
  stays free for a typed replacement.
- **Secrets.** A field the spec marks `writeOnly` is a secret; so is an
  attribute a resource lists in `x_terraform.secrets` by its Terraform path
  (`config.aws.secret_access_key`), for the fields whose description only says
  "never returned". Each is `Sensitive` and gains a write-only `<name>_wo`, which
  Terraform 1.11+ never stores, and a `<name>_wo_version` whose change resends
  it; examples show only that form. Responses refer to `<component>@read` copies
  without the secret, so no data source shows one. Nothing else spots a secret:
  when a new field reads like one and the spec does not mark it, list it on its
  resource.

## The one attribute that is not in the documentation

Every resource and data source carries `operating_tenant_id`: the tenant to
manage that one object in, reached by replacing the tenant domain of the
provider's `endpoint` with `tid-<id>`. It is for tooling administering many
tenants through one provider configuration, and it appears in no published
documentation.

It is in the schema, because Terraform validates a configuration against the
schema and an argument that is not in it cannot be written at all. It is kept
out of the pages instead, by `undocumented` in [`tools/tfdocs`](tools/tfdocs) —
which is what generates both the schema tfplugindocs renders and the examples
those pages embed, so leaving an attribute out there leaves it out of `docs/`,
out of `examples/` and out of the registry.

Before touching any of this:

- It is undocumented, not secret. The language server asks the provider for the
  same schema Terraform does, so an editor completes and validates
  `operating_tenant_id` like any other argument. Nothing in the plugin protocol
  marks an attribute internal — `SchemaAttribute` has `Sensitive`, `Deprecated`
  and `WriteOnly`, and nothing between present and absent.
- Do not "fix" the missing documentation. A test in `tools/tfdocs` fails if a
  name in `undocumented` reaches a generated page.
- Import reaches another tenant only through the import ID: `tid-42/<id>`, or
  `tid-42/<group_id>/<id>` for a nested object. `ImportState` is given the ID
  and not the configuration, so `operating_tenant_id` in the resource block is
  not seen, and the read after an import goes wherever the imported state says.
  The form is undocumented with the attribute — not on the pages, not in the
  invalid-ID error — and is recognised by its `tid-` prefix, not by its length
  alone, so a mistyped `group_id/id` never becomes a tenant's host.
- The value is spliced into the endpoint's host unchecked, so whoever sets it
  decides which host the provider's bearer token is sent to. It is an escape
  hatch for tooling, and it trusts its caller.
- `internal/tenanturl` is a trimmed copy of the shared package of that name.
  Fixes to how a tenant domain is found belong upstream first.

## Checks

`make ci` is exactly what CI runs, in order: `generate`, `fmt-check`,
`terraform-check`, `vet`, `lint`, `test`, `provider`, `docs-check`. Run it
before pushing — `/preflight` does.

`docs-check` fails when the committed docs differ from generated ones, which
also catches drift in `examples/`, since the docs embed them. It compares
against git, so regenerated docs must be committed for it to pass.

Tests state the API calls they expect through a mock of `bwanclient.API`; a
request the test did not ask for fails it. That is the property worth keeping
when the engine works out its requests from a schema.

## Releasing

`make release VERSION=v1.2.3` tags and pushes; the tag is what triggers the
release workflow. It is irreversible once the registry ingests the version, so
the target checks everything it can first and makes you type the tag.

Two things learned the hard way:

- A tag push runs the workflow **from the tagged commit**. Fixing a broken
  release workflow on the branch does nothing for a tag that already exists —
  move the tag or cut a new version.
- Prereleases publish as ordinary GitHub releases. Marking one as a GitHub
  "pre-release" stops the Terraform registry ingesting it at all. `.goreleaser.yml`
  says so where someone would otherwise re-add the flag.

A prerelease build refuses to configure until the practitioner acknowledges its
exact version with `enable_pre_release` — see `internal/provider/provider.go`.

## Commits

Explain why, not what; the diff covers what. `git log` is the house style — the
reason a change exists, and the failure it prevents, in prose.

## Standard flows

`/add-object`, `/regen`, `/spec-drift`, `/preflight`, `/cut-release` in
[`.claude/commands`](.claude/commands). They are readable as documentation as
well as runnable.
