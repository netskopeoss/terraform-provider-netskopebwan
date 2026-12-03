---
description: Expose a new resource or data source by adding it to generator_config.yml
argument-hint: [object or endpoint, e.g. "radius servers" or /radius-servers]
---

Expose `$ARGUMENTS` through the provider. It is a configuration change, not a
new Go file — if it seems to need hand-written code, say what the generator
cannot do rather than writing around it.

## 1. Find what the API offers

The spec is `openapi.json` after `make generate` (or `openapi_tf_gen.yaml` for
the normalised form the generators see). Establish, for the object:

- which of POST / GET / PATCH / DELETE exist, and on which paths;
- whether a single object can be fetched at all — some collections have no
  `GET /things/{id}`. Both kinds of object then read the collection: a resource
  refreshes by walking it, and a data source reads it with
  `x_terraform.element: true`, which makes the entry stand for one element of it;
- whether the create body branches (`oneOf`), and whether the response does;
- whether any field is declared without a type, which forces the `_raw`
  treatment described in CLAUDE.md.

## 2. Write the entry

Add it to `generator_config.yml` in alphabetical position, under `resources:` for
something manageable and `data_sources:` for something readable. Follow the
neighbours: paths use `_` in placeholders (prep renames the API's `-`), and a
comment above the entry earns its place when the object is odd — no update, no
single-object GET, a variant, a gate.

Conventions that are enforced elsewhere, so getting them wrong fails the build
rather than shipping:

- an object with an opaque configuration document is named `<name>_raw` and
  carries `x_terraform.raw_feature: <name>`;
- one endpoint serving several kinds of object gets one entry per kind, each
  with `x_terraform.variant: <kind>`;
- a collection data source is the plural name; the singular addresses one object,
  reading `.../{id}` where the API serves one and the collection with
  `x_terraform.element: true` where it does not.

## 3. Generate and look at what came out

```bash
make generate
```

Read the generated schema for the new object rather than assuming: `make docs`
then the page in `docs/`. Check that required arguments are the ones the API
actually requires, that nothing landed as a bare `_raw` string unexpectedly, and
that a variant's kind is recognised (`Variant` in
`internal/registry/registry_gen.go` should carry a discriminator and value, or
distinctive fields).

## 4. Example and docs

`make examples` writes a minimal example, an import block and an import command for
the new object, and rewrites the existing ones so they follow the schema. Read what it produced.
Every example in the repository is generated, and opens with a one-line marker
saying so — which `make docs` takes back out of the code block it embeds the
example into, so the block a practitioner copies is configuration alone. If an
example needs to say more than the generator can, either teach the generator the
rule — a block that requires nothing shows what it accepts instead, for example —
or delete that marker line, which takes the file out of the generator's hands for
good.

Then `make docs` and commit `docs/` and `examples/` with the change.

## 5. Verify

```bash
make ci
```

Report what the object exposes, anything the API forced (no update, no single-object
GET, a gate) and anything you could not model.
