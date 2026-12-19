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

`hindsight_bank_config` has `bank_id` and `overrides`, a map from a key in Hindsight's `_CONFIGURABLE_FIELDS` (`retain_mission`, `observations_mission`, `reflect_mission`, `retain_custom_instructions`, `entity_labels`, `enable_observations` and the rest) to its value written with `jsonencode()`. Behaviour:

- Every key in the map is sent on each apply. A key removed from the map is sent as null, which clears it back to the server default.
- Keys outside the map are never written. They appear in the computed `unmanaged_overrides`, so you can see them (a key another tool owns, such as `retain_chunk_size`, can stay out of the map).
- Read compares values as JSON, so `1` and `1.0` or reordered object keys make no diff. A value changed in the control panel comes back from Read, and the plan shows the change back to the configuration.
- The bank must exist; a PATCH to a missing bank would create it, so the resource refuses instead.
- Destroying the resource clears only its own keys. It never calls `DELETE .../config`, which drops every override.
- Hindsight validates keys and value types; an unknown key fails at apply with its 400 answer.

Directives and mental models are not covered yet.

## Provider configuration

```hcl
provider "hindsight" {
  endpoint     = "http://hindsight.example.internal:8888" # or HINDSIGHT_ENDPOINT
  api_key_file = pathexpand("~/.config/example/hindsight-api-key")
  # or api_key = var.hindsight_api_key (sensitive), or HINDSIGHT_API_KEY
}
```

The key is sent only as a Bearer header. It is a sensitive attribute and never appears in logs or error messages.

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

Build the binary:

```sh
go build -o /Users/you/go/bin/terraform-provider-hindsight .
```

Point tofu at it with `dev_overrides` in a CLI config file, such as `~/.tofurc` or a file named by `TF_CLI_CONFIG_FILE`:

```hcl
provider_installation {
  dev_overrides {
    "registry.opentofu.org/theseus/hindsight" = "/Users/you/go/bin"
  }
  direct {}
}
```

With an override in place, skip `tofu init` for this provider; tofu prints a warning on each run that the override is active.

## Importing an existing bank

```sh
tofu import hindsight_bank.helper example-helper
tofu import hindsight_bank_config.helper example-helper
```

The config import takes every override stored on the bank as managed. The next plan then shows exactly the keys where the configuration and the bank disagree, and any key the configuration leaves out is planned for clearing. Add keys you want left alone (such as `retain_chunk_size`) to the map with their current value, or `tofu state rm` and re-import after narrowing.

## Development

`go build ./...`, `go vet ./...` and `go test ./...`. Tests run against an `httptest` fake of the endpoints above; nothing calls a live Hindsight.
