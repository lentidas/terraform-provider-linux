<h1 align="center" style="margin-top: 0px;">terraform-provider-linux</h1>

<div align="center">

![Release](https://img.shields.io/github/v/release/lentidas/terraform-provider-linux?style=for-the-badge) ![License](https://img.shields.io/github/license/lentidas/terraform-provider-linux?style=for-the-badge)
![Tests](https://img.shields.io/github/actions/workflow/status/lentidas/terraform-provider-linux/tests.yaml?style=for-the-badge&label=Tests)

</div>

OpenTofu/Terraform provider for managing Linux machines via SSH. It allows you to create and manage files, directories, and do anything else you have in mind through scripting.

## About this fork

While using the original `telkomindonesia/linux` provider to manage my Linux machines, I ran into a bug that led me down a rabbit hole of fixes: the provider panicked on refresh when a file it managed had been deleted from the host. The original code also seemed to be a bit unmaintained, and thinking about it, I realized that I could bring more improvements and maintenance to it, so I decided to create this fork.

Keeping in time with the current tides, I heavily used AI tools to assist in the review of the original code and in the first fixes of the provider. However, I made a conscious effort to aim for a reasonable balance between hardcore handmade code and full-on blind vibe-coded code.

The code inherited from the upstream project went through an independent review, also assisted by AI, and its findings are being fixed in small, tested releases (see the [changelog](CHANGELOG.md) and the pull requests). I use this provider in my own infrastructure, but I do not exclude the possibility of remaining issues, so **use it at your own risk**.

## But, why?!

In case you are wondering, yes, I'm aware OpenTofu/Terraform might not be the most usual choice for managing Linux machines. I've used Ansible before, quite extensively actually, but I always felt it lacked some stateful capabilities that I wanted. I'm also aware I could have simply used OpenTofu with the Ansible provider. Heck, for the stateful capabilities I could have also looked at OpenVox/Puppet.

Those are all valid remarks :slightly_smiling_face:

I decided to go down this path because:

1. I'm more used to OpenTofu and already manage most of my infrastructure with it
2. I felt that the `linux_script` resource of this provider is capable of everything I need, now that the code (for the `create`, `read`, `update` and `delete` operations) is cheaper to produce using AI tools.

In the end, as with everything else in a homelab, sometimes it is more of a personal choice rather than a strictly technical one.

## Supported systems

The provider manages Linux hosts over SSH. The commands it runs only rely on POSIX shell features and on the GNU-style `stat`, `cp`, `mv` and `scp`, so it is expected to work against any mainstream Linux distribution. It is only tested against Debian, which is what the maintainer uses, through the acceptance tests in `build/docker`. Other distributions, including BusyBox-based ones such as Alpine, are untested, and systems that are not Linux are not supported, because the provider reads ownership and modes with `stat -c`. Reports and fixes for other distributions are welcome.

## Installation

The provider is published on the [OpenTofu registry](https://github.com/opentofu/registry) as `lentidas/linux`. While the version is below 1.0, a minor release can contain breaking changes, so allow only patch updates and read the [changelog](CHANGELOG.md) before raising the minor version.

### OpenTofu

```hcl
terraform {
  required_providers {
    linux = {
      source  = "lentidas/linux"
      version = "~> 0.9.1"
    }
  }
}
```

`tofu init` downloads the provider and verifies its signature.

### Terraform

The provider is not published on the Terraform registry, because that registry does not accept the EdDSA key that signs the releases, only RSA and DSA keys. Terraform can still install it from the OpenTofu registry if you use the full address as the `source`:

```hcl
terraform {
  required_providers {
    linux = {
      source  = "registry.opentofu.org/lentidas/linux"
      version = "~> 0.9.1"
    }
  }
}
```

`terraform init` then downloads the provider from the OpenTofu registry and verifies its signature.

### From a GitHub release

You can also install a release archive by hand, for example on a machine without access to the registry. Replace `<version>`, `<os>` and `<arch>` below, for example with `0.9.1`, `linux` and `amd64`.

1. Download `terraform-provider-linux_<version>_<os>_<arch>.zip`, `terraform-provider-linux_<version>_SHA256SUMS` and `terraform-provider-linux_<version>_SHA256SUMS.sig` from the [releases page](https://github.com/lentidas/terraform-provider-linux/releases).

2. Check the archive against the checksums (use `shasum -a 256 -c -` on macOS):

    ```sh
    grep "_<os>_<arch>.zip" terraform-provider-linux_<version>_SHA256SUMS | sha256sum -c -
    ```

3. Check the signature of the checksums file. The public key is served by the OpenTofu registry, and its key ID is `96C32B2BF6538B65`:

    ```sh
    curl -s https://registry.opentofu.org/v1/providers/lentidas/linux/<version>/download/<os>/<arch> \
      | jq -r '.signing_keys.gpg_public_keys[0].ascii_armor' | gpg --import
    gpg --verify terraform-provider-linux_<version>_SHA256SUMS.sig terraform-provider-linux_<version>_SHA256SUMS
    ```

4. Put the archive, without extracting it, in a plugin directory laid out by registry address, and point `init` at it:

    ```sh
    mkdir -p plugins/registry.opentofu.org/lentidas/linux
    cp terraform-provider-linux_<version>_<os>_<arch>.zip plugins/registry.opentofu.org/lentidas/linux/
    tofu init -plugin-dir=plugins        # or: terraform init -plugin-dir=plugins
    ```

> [!NOTE]
> OpenTofu and Terraform do not verify signatures of providers installed from a plugin directory, and report them as unauthenticated, so the checks in steps 2 and 3 are the only verification. Use the `registry.opentofu.org/lentidas/linux` address in the `source` for Terraform, as above.

## Usage

```hcl
provider "linux" {
    host = "127.0.0.1"
    port = 22
    host_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleEx"
    user = "root"
    password = "root"
}

resource "linux_directory" "directory" {
    path = "/tmp/linux/dir"
    owner = 1000
    group = 1000
    mode = "755"
    overwrite = true
    recycle_path = "/tmp/recycle"
}

resource "linux_file" "file" {
    path = "/tmp/linux/file"
    content = <<-EOF
        hello world
    EOF
    owner = 1000
    group = 1000
    mode = "644"
    overwrite = true
    recycle_path = "/tmp/recycle"
}

locals {
    package_name = "apache2"
}

resource "linux_script" "install_package" {
    lifecycle_commands {
        create = "apt update && apt install -y $PACKAGE_NAME=$PACKAGE_VERSION"
        read = "apt-cache policy $PACKAGE_NAME | grep 'Installed:' | grep -v '(none)' | awk '{ print $2 }' | xargs | tr -d '\n'"
        update = "apt update && apt install -y $PACKAGE_NAME=$PACKAGE_VERSION"
        delete = "apt remove -y $PACKAGE_NAME"
    }
    environment = {
        PACKAGE_NAME = local.package_name
        PACKAGE_VERSION = "2.4.71-1~deb13u1"
    }
    triggers = {
        PACKAGE_NAME = local.package_name
    }
}
```

### Host key verification

The provider only connects to a host whose key it can verify, so a connection needs `host_key`: the public key of the host, or of the certificate authority that signed it, without the host name. It also applies to a bastion host, which uses `bastion_host_key` and otherwise the same `host_key`. This works in a `provider_override` block too. The key of a host is printed by:

```shell
ssh-keyscan -t ed25519 <host> | cut -d' ' -f2-
```

Compare it with a key you trust, for example the fingerprint that the console of a new machine shows, before putting it in the configuration. Setting `skip_host_key_verification = true` instead accepts any key, which lets whoever can intercept the connection impersonate the host. It cannot be combined with `host_key` or `bastion_host_key`. A `provider_override` block that has neither fails at plan time, before anything is changed, and names the two settings.

Earlier versions accepted any host key when `host_key` was not set. After upgrading, a configuration without it fails to connect and the error names the missing setting; add the key, or the `skip_host_key_verification` argument if you accept the risk.

### SSH connection timeout

Set `timeout = "30s"` on the provider or a `provider_override` to limit the time spent establishing an SSH connection, including local Unix SSH-agent setup, retries, reconnects and any bastion hop. The default is `5m`. Cancelling an operation also interrupts a reconnect. This does not limit the runtime of remote commands.

On Windows, the timeout cannot interrupt a blocked operation in an SSH agent that does not expose a closable socket.

### Migrating from the upstream provider

This fork is published as `lentidas/linux`. To move a configuration that used `telkomindonesia/linux`, change the `source` in `required_providers`, then replace the provider in the existing state before running `tofu init`, with no other operation running on that state. OpenTofu locks the state and keeps a backup. If your state is encrypted, pass the same variables or key configuration that you normally use.

```sh
tofu state replace-provider \
  registry.opentofu.org/telkomindonesia/linux registry.opentofu.org/lentidas/linux
```

## Developing The Provider

### Building and testing locally

Development tasks are defined in `mise.toml`, which also pins the Go version used locally and in CI. Install [mise](https://mise.jdx.dev/) and run `mise tasks` to list them. The first `mise run` asks you to trust the file (`mise trust`).

```sh
mise run build   # builds the provider binary into the current directory
mise run test    # runs the unit tests
```

The unit tests need neither an SSH server nor a Linux machine: they use a loopback-only SSH server that replies to commands without running them, and the tests of the directory move run their commands under real shells inside a temporary directory.

### Trying a local build with OpenTofu

There are two ways to make OpenTofu use your build instead of the published provider. Neither needs changes to your global OpenTofu configuration, because both use a separate CLI configuration file that you select with `TF_CLI_CONFIG_FILE`.

The quickest is a development override, which makes OpenTofu run the binary from a directory and skips installation and version checks (OpenTofu prints a warning for that). Run `mise run build`, then point the override at this checkout:

```hcl
provider_installation {
  dev_overrides {
    "registry.opentofu.org/lentidas/linux" = "/absolute/path/to/terraform-provider-linux"
  }
  direct {}
}
```

```sh
TF_CLI_CONFIG_FILE=/path/to/dev.tfrc tofu plan
```

To go through a normal `tofu init`, with a version and a lock file, build into a filesystem mirror instead. By default the task builds the last release with `+local.1` as semver build metadata, for example `0.9.1+local.1`, and prints the version it built. Pass a version to choose another one, such as `0.9.1+local.2` for a second build.

```sh
mise run build-local
```

```hcl
provider_installation {
  filesystem_mirror {
    path    = "/absolute/path/to/terraform-provider-linux/build/providers"
    include = ["registry.opentofu.org/lentidas/linux"]
  }
  direct {
    exclude = ["registry.opentofu.org/lentidas/linux"]
  }
}
```

Then require that version in your configuration (`version = "0.9.1+local.1"` or a range such as `>= 0.9.1`; a requirement for the plain `0.9.1` does not match a build) and run `TF_CLI_CONFIG_FILE=/path/to/mirror.tfrc tofu init`. Only this provider is restricted to the mirror; other providers are installed as usual.

### Tasks

| Task | Purpose |
| --- | --- |
| `mise run build` | Builds the provider binary into the current directory |
| `mise run build-local [version]` | Builds into the local OpenTofu filesystem mirror described above, by default as the last release plus `+local.1` |
| `mise run vet` | Runs `go vet` |
| `mise run test` | Runs the unit tests, including the nested SSH communicator module; extra `go test` arguments go after `--`, for example `mise run test -- -race -run TestLinuxFileRead` |
| `mise run testacc` | Starts the SSH server for the acceptance tests if needed, then runs them with OpenTofu |
| `mise run ssh-key` | Generates the throwaway SSH key pair of the acceptance tests unless it exists (also done by `ssh-up`) |
| `mise run ssh-up` / `mise run ssh-down` | Starts or removes the SSH server on its own |
| `mise run docs` | Regenerates `docs/` from the schema, templates and examples, then validates it |

### Acceptance tests

The acceptance tests need an SSH server that root can log in to. [`build/docker`](build/docker) defines a disposable SSH server: it is based on Debian running OpenSSH, built locally without a third-party image, and with `/bin/sh` left as dash like on a stock Debian host. It authorizes a throwaway ed25519 key and the password `root`.

`mise run ssh-key` generates the key pair into the git-ignored `build/ssh` directory when it does not exist, so no private key is committed; the tests read it from there, or from `TEST_ACC_LINUX_PROVIDER_PRIVATE_KEY_FILE`, and fall back to the password without it. The server listens on `127.0.0.1:2222` only, and `testacc` points the tests there through `TEST_ACC_LINUX_PROVIDER_HOST` and `TEST_ACC_LINUX_PROVIDER_PORT` (see `mise.toml`). Docker and Docker Compose are required, and mise installs the OpenTofu CLI that the tests drive at the version pinned in `mise.toml`.

The acceptance tests do not verify the host key of the server, because the disposable server generates it when it starts; the unit tests cover the verification.

The tests refuse to run with `TF_ACC` set unless `TEST_ACC_LINUX_PROVIDER_HOST` names the server, so they cannot fall back to a real SSH server by accident. To run them against another machine, set the `TEST_ACC_LINUX_PROVIDER_*` variables [read by the test code](linux/linux_test.go) yourself and call `go test` directly with `TF_ACC=1`.

> [!WARNING]
> **Never point the acceptance tests at a machine that matters**, because they create, change and delete files as root.

### Documentation

The pages in `docs/` are generated by [tfplugindocs](https://github.com/hashicorp/terraform-plugin-docs) and must not be edited by hand. The reference sections come from the `Description` of every resource, data source and attribute in the Go schema, so a behavior change and its documentation belong in the same commit. The prose and examples around them live in `templates/` and `examples/`, in the paths tfplugindocs expects (see its [conventional paths](https://github.com/hashicorp/terraform-plugin-docs#conventional-paths)).

Run `mise run docs` after changing any of them and commit the result. The `docs` workflow runs the same task and fails when the committed pages differ from the generated ones.

> [!IMPORTANT]
> The OpenTofu registry reads the documentation from the repository at the release tag, preferring `docs/` in this layout, **so the pages have to be committed before a release is tagged**.

### Continuous integration

The `tests`, `docs` and `goreleaser-check` workflows run on pull requests and on pushes to `main`, but their jobs only run when a file they depend on changed. The mapping lives in `.github/path-filters.yaml` and is evaluated by the reusable `changes-filter` workflow. The filtering is done with job-level conditions instead of `on.<event>.paths`, because a workflow that is not triggered never reports its checks, which would leave the required checks of the `main` ruleset pending forever, whereas a skipped job counts as passed. Add the path to the filter file when a workflow starts depending on a new file. The `commits-checks` workflow always runs, and a release pull request, which only touches the changelog and the version manifest, skips everything else.

### Releases and versioning

Versions follow [Semantic Versioning](https://semver.org/) and are derived by [release-please](https://github.com/googleapis/release-please) from the [Conventional Commits](https://www.conventionalcommits.org/) merged into `main` (for example `fix: ...` or `feat: ...`), which the `commits-checks` workflow verifies on pull requests. Release-please keeps a `chore: release <version>` pull request open with the changelog. Merging it creates the `v<version>` tag and GitHub release, and the tag triggers GoReleaser to build, sign and attach the provider archives. While the major version is 0, a breaking change bumps the minor version and a feature bumps the patch version. The version history before the fork is excluded through `bootstrap-sha` in `.release-please-config.json`, which can be removed once the first release pull request is merged.

The workflows read their credentials from repository secrets (for example `REPOSITORY_BOT_APP_ID` for the GitHub App and `GPG_PRIVATE_KEY` for signing); see `.github/workflows/` for the complete list. A GitHub App token is used instead of `GITHUB_TOKEN` because tags created with the latter do not trigger the release workflow. Dependency updates come from Renovate, configured in `.renovaterc.json`.
