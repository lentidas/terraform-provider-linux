---
page_title: "Upgrade from version 0.10 to 0.11"
description: |-
  What changes when you upgrade from version 0.10 to 0.11, how existing state is upgraded, and what to change in the configuration.
---

# Upgrade from version 0.10 to 0.11

~> **Back up your state before you upgrade.** The upgrade changes the stored state of every `linux_file`, `linux_directory` and `linux_script` and raises its schema version. A provider from before the upgrade refuses a state with the new version and fails with `Resource instance managed by newer provider version`, so there is no way back without the backup. Any apply with the new provider writes the new state, including `apply -refresh-only`, while `plan` does not.

Version 0.11 has two breaking changes, a required host key and a forward that only listens on the local machine, and it changes how objects that exist in your state connect. Use version 0.11.1 or later: 0.11.0 cannot refresh objects that were created without a host key, as described under [Existing state](#existing-state).

## Host keys are required

Earlier versions connected to a host without verifying its SSH host key when `host_key` was not set. The provider now only connects to a host whose key it can verify, so every connection needs either `host_key` or `skip_host_key_verification = true`, in the `provider` block and in each `provider_override` block. A plan fails before anything is changed when neither is set, and the error names both settings.

- `host_key` is the public key of the host, or of the certificate authority that signed it, without the host name. It comes from:

  ```shell
  ssh-keyscan -t ed25519 <host> | cut -d' ' -f2-
  ```

  Compare it with a key you trust, for example the fingerprint that the console of a new machine shows, before putting it in the configuration.
- `skip_host_key_verification = true` accepts any key, which lets whoever can intercept the connection impersonate the host. It suits disposable hosts whose key changes every time they are cloned. It cannot be combined with `host_key` or `bastion_host_key`.

## Local forwards listen on loopback

The `local_host` argument of the `linux_local_forward` data source now defaults to `127.0.0.1`, where it was `0.0.0.0`. Set `local_host = "0.0.0.0"` to keep accepting connections on every network interface.

## Existing state

A `linux_file`, `linux_directory` or `linux_script` keeps the `provider_override` block it was created with in the state. A refresh or a destroy connects with that stored block, not with your configuration, so the configuration cannot change how an existing object connects until an apply updates the stored block.

When the state is upgraded, the stored block of each of these resources gets `skip_host_key_verification = true` if it has neither `host_key` nor `bastion_host_key`, which is what the earlier versions did. The stored block of a resource that has a `host_key` is left alone, and nothing else in the state changes. Resources that use the settings of the `provider` block are not affected, because they read those from the configuration.

What happens next depends on the configuration:

- With `skip_host_key_verification = true`, the stored blocks already match, so there is nothing to migrate and the plan has no changes.
- With a `host_key`, the next apply updates the stored block of every object. A `linux_file` or `linux_directory` is updated with the values it already has, and a `linux_script` runs its `update` command once, so check that yours can safely run again.

Until the stored blocks are updated, refreshing and destroying the upgraded objects still accepts any host key.

### Limits

- A stored block that has a `bastion_host_key` but no `host_key` is not upgraded. The earlier versions verified the bastion host there, and the new setting cannot be combined with `bastion_host_key`. Such an object cannot connect until its stored block has a `host_key`.
- The upgrade raises the schema version of these resources in the state when the state is next written, which any apply does. A provider from before the upgrade then refuses the state with `Resource instance managed by newer provider version`, so back up the state before upgrading.
- Version 0.11.0 does not upgrade the state. Refreshing an object that was created by an earlier version fails there with `the host key of <host> is not set`, whatever the configuration says.

## Changing connection settings later

Changing the settings of a `provider_override` block, for example the port, or the `host_key` after a host was rebuilt, works in a single apply, also when an object is replaced in the same apply. Objects with the same `id` take turns when they run commands, and the old and the new settings use separate connections.
