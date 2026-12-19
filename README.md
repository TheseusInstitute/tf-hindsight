# tf-hindsight

An OpenTofu provider for [Hindsight](https://github.com/vectorize-io/hindsight) memory banks. It talks to Hindsight's HTTP API directly, so bank settings get plan diffs, and edits made in the control panel show up in the next plan.

The module path is `github.com/TheseusInstitute/tf-hindsight`. The provider address is `registry.opentofu.org/theseus/hindsight`, served only through a local override (below).

## What it manages

| resource | Hindsight endpoints |
|---|---|
| `hindsight_bank` | `GET /v1/default/banks/{id}/config` to read (404 means gone), `PUT /v1/default/banks/{id}` to create, `DELETE /v1/default/banks/{id}` to destroy |
| `hindsight_bank_config` | `GET` and `PATCH /v1/default/banks/{id}/config` |

`hindsight_bank` has `bank_id`, `enable_observations_on_create` (default true, sent in the creating PUT only) and `allow_destroy` (default false). Create refuses a bank that already exists; import it instead.

Destroying a bank deletes every memory in it. A destroy, or a replacement after `bank_id` changes, fails with an error unless `allow_destroy = true` has already been applied to state. To stop managing a bank without deleting it, use `tofu state rm`.

`hindsight_bank_config` has `bank_id` and `overrides`, a map from a key in Hindsight's `HindsightConfig._CONFIGURABLE_FIELDS` to its value written with `jsonencode()`. The keys that shape what a bank remembers and how it answers are `retain_mission`, `retain_custom_instructions`, `retain_extraction_mode`, `retain_strategies`, `observations_mission`, `reflect_mission`, `entity_labels`, `entities_allow_free_form`, `enable_observations`, `default_observation_scopes`, `consolidation_strategies`, `page_default_trigger`, `reflect_default_options`, `mcp_server_instructions` and the `disposition_*` traits; the rest tune chunking, recall and budgets. Behaviour, checked against Hindsight v1.3.1:

- Every key in the map is sent on each apply. A key removed from the map is sent as null, which clears it back to the server default.
- Keys outside the map are never written. They appear in the computed `unmanaged_overrides`, so you can see them (a key another tool owns, such as `retain_chunk_size`, can stay out of the map).
- Read compares values as JSON, so `1` and `1.0` or reordered object keys make no diff. A value changed in the control panel comes back from Read, and the plan shows the change back to the configuration.
- A key removed from the map is cleared with a JSON null. Hindsight stores the null as a tombstone and leaves it out of the `overrides` it reports, so the key falls back to the tenant or server default.
- The bank must exist; a PATCH to a missing bank would create it, so the resource refuses instead.
- Destroying the resource clears only its own keys, and does nothing when the bank is already gone. It never calls `DELETE .../config`, which drops every override.
- Writes need `HINDSIGHT_API_ENABLE_BANK_CONFIG_API` left on in Hindsight. With it off, the PATCH answers 404 and the apply fails with that answer; reads still work.
- Hindsight validates keys and value types; an unknown key or a value of the wrong type fails at apply with its 400 answer.
- Keys must be written the way Hindsight stores them: lowercase field names, without the `HINDSIGHT_API_` prefix, and `page_default_trigger` rather than its old name `knowledge_page_default_trigger`. Hindsight accepts the other spellings and stores the normalized name, which would plan a change on every run, so the provider refuses them at validation.
- Hindsight stores each value as sent, so what Read gets back equals what was written. The one rewrite on read is for values stored before Hindsight checked types (v1.3.1's `_coerce_stored_bank_overrides`): a non-string in a string field reads back as its JSON text, and another wrong-typed value is dropped. Such a value shows as drift and the next apply rewrites it in the right type.

Directives and mental models are not covered yet.

## Provider configuration

```hcl
provider "hindsight" {
  endpoint     = "http://hindsight.example.internal:8888" # or HINDSIGHT_ENDPOINT
  api_key_file = pathexpand("~/.config/example/hindsight-api-key")
  # or api_key = var.hindsight_api_key (sensitive), or HINDSIGHT_API_KEY
}
```

The key is sent only as an `Authorization: Bearer <key>` header, which is the form Hindsight's `get_request_context` reads. It is a sensitive attribute and never appears in logs or error messages.

## Example: one agent bank

Invented values for a bank holding one assistant's memories.

```hcl
terraform {
  required_providers {
    hindsight = { source = "registry.opentofu.org/theseus/hindsight" }
  }
}

resource "hindsight_bank" "helper" {
  bank_id = "example-helper"
}

resource "hindsight_bank_config" "helper" {
  bank_id = hindsight_bank.helper.bank_id
  overrides = {
    enable_observations        = jsonencode(true)
    retain_mission             = jsonencode(templatefile("${path.module}/retain_mission.txt", { agent = "Helper" }))
    observations_mission       = jsonencode("Observations are stable facts about the people Helper talks with.")
    reflect_mission            = jsonencode("Answer as Helper, from what Helper has seen.")
    retain_custom_instructions = jsonencode("Name the speaker of every fact.")
    entity_labels = jsonencode(yamldecode(templatefile("${path.module}/entity_labels.yaml", {
      agent  = "Helper"
      agents = ["Helper", "Scout"]
    })))
    disposition_empathy = jsonencode(4)
  }
}
```

## Installing locally for tofu 1.13

No version is tagged yet. Versions get tagged only after a period of local use against a real Hindsight; until then, use the provider from a checkout:

```sh
scripts/dev-install.sh
```

It builds the binary into `./bin` and writes `./dev.tofurc`, a CLI config whose `dev_overrides` point tofu at `./bin` (both are gitignored). It prints the line to run:

```sh
export TF_CLI_CONFIG_FILE=<checkout>/dev.tofurc
```

With the override in place, skip `tofu init` for this provider; tofu prints a warning on each run that the override is active. Rerun the script after pulling changes.

## Importing an existing bank

```sh
tofu import hindsight_bank.helper example-helper
tofu import hindsight_bank_config.helper example-helper
```

The config import manages no keys. Every override already on the bank lands in `unmanaged_overrides`, and the first plan adds the keys the configuration names, including ones whose value already matches. Nothing is planned for clearing. After that apply, the configured keys are managed: removing one from the map clears it, and keys the configuration never named stay unmanaged and untouched.

## Development

`go build ./...`, `go vet ./...` and `go test ./...`. Unit tests run against an `httptest` fake of the endpoints above, whose shapes follow Hindsight v1.3.1's source (the comment on `fake` in `internal/provider/provider_test.go` names each function). Nothing calls a live Hindsight.

`TF_HINDSIGHT_E2E=1 go test ./...` also runs the end-to-end tests in `internal/provider/e2e_test.go`. They build the provider, point the `tofu` on `PATH` at it through `dev_overrides` and drive plan, apply, import and destroy against the fake: no changes after apply, a control-panel edit showing as exactly that drift, import adding only configured keys, a removed key cleared, destroy refused until `allow_destroy` is applied, and unmanaged keys left alone throughout. They skip when `tofu` is missing.
