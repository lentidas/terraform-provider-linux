---
page_title: "Migrate from the upstream provider"
description: |-
  How to move a configuration and its state from telkomindonesia/linux to lentidas/linux.
---

# Migrate from the upstream provider

This fork is published as `lentidas/linux`. To move a configuration that used `telkomindonesia/linux`, change the `source` in `required_providers`, then replace the provider in the existing state before running `tofu init`, with no other operation running on that state. OpenTofu locks the state and keeps a backup. If your state is encrypted, pass the same variables or key configuration that you normally use.

```sh
tofu state replace-provider \
  registry.opentofu.org/telkomindonesia/linux registry.opentofu.org/lentidas/linux
```
